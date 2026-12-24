#!/usr/bin/env bash
# dbtwin GitHub Action: creates, resets or deletes a database branch
# through the dbtwin API, then (optionally) runs migrations and posts
# the details as a comment on the pull request.
# Inputs come from action.yml as INPUT_* environment variables.
# Needs only bash, curl and jq, which GitHub's runners have.
set -euo pipefail

fail() {
	echo "::error::$*"
	exit 1
}

api_url="${INPUT_API_URL%/}" # no trailing /
[ -n "$api_url" ] || fail "api-url is empty"
[ -n "${INPUT_API_TOKEN:-}" ] || fail "api-token is empty (put it in a GitHub secret)"
command="${INPUT_COMMAND:-create}"
if_exists="${INPUT_IF_EXISTS:-reset}"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# the token goes in a file that curl reads (-H @file), so it never
# appears on a command line
printf 'Authorization: Bearer %s\n' "$INPUT_API_TOKEN" >"$work/auth"

# the pull request number, if this run is for one (else empty)
pr=""
if [ -n "${GITHUB_EVENT_PATH:-}" ] && [ -f "$GITHUB_EVENT_PATH" ]; then
	pr=$(jq -r '.pull_request.number // empty' "$GITHUB_EVENT_PATH")
fi

# the branch name: given, else pr-<number>, else the git branch name.
# dbtwin allows letters, digits, - and _ (max 40), so anything else becomes -
branch="${INPUT_BRANCH:-}"
if [ -z "$branch" ]; then
	if [ -n "$pr" ]; then
		branch="pr-$pr"
	else
		branch="${GITHUB_HEAD_REF:-${GITHUB_REF_NAME:-}}"
	fi
fi
branch=$(printf '%s' "$branch" | tr -c 'A-Za-z0-9_-' '-' | cut -c1-40)
[ -n "$branch" ] || fail "no branch name: set the \"branch\" input"
echo "branch=$branch" >>"${GITHUB_OUTPUT:-/dev/null}"

# api METHOD PATH [JSON]: calls the dbtwin API once.
# Sets $status (e.g. 201, or 000 if the server couldn't be reached),
# $body (the JSON answer) and $code (the error code, e.g. "busy").
api() {
	local args=(-sS -X "$1" -H @"$work/auth" -o "$work/body" -D "$work/headers"
		-w '%{http_code}' --max-time 180) # create and reset can take up to 2 minutes
	if [ -n "${3:-}" ]; then
		args+=(-H "Content-Type: application/json" --data "$3")
	fi
	status=$(curl "${args[@]}" "$api_url$2" 2>"$work/curl-error") || status=000
	body=$(cat "$work/body" 2>/dev/null || true)
	code=$(jq -r '.error.code // empty' <<<"$body" 2>/dev/null || true)
}

# api_retry: like api, but waits and tries again while dbtwin is busy
# (another create, reset, delete or refresh is running) or not ready,
# for up to about 10 minutes.
api_retry() {
	local try
	for try in $(seq 1 60); do
		api "$@"
		if [ "$code" != busy ] && [ "$code" != not_ready ]; then
			return
		fi
		# the server says how long to wait (Retry-After), else 10 seconds
		local wait
		wait=$(tr -d '\r' <"$work/headers" | awk 'tolower($1) == "retry-after:" {print $2}')
		echo "dbtwin is $code, trying again in ${wait:-10}s (try $try of 60)"
		sleep "${wait:-10}"
	done
}

# explain a failed call and stop
api_failed() {
	if [ "$status" = 000 ]; then
		fail "$1: can't reach $api_url ($(cat "$work/curl-error"))"
	fi
	local message
	message=$(jq -r '.error.message // empty' <<<"$body" 2>/dev/null || true)
	fail "$1: HTTP $status ${code:+($code)} ${message:-$body}"
}

# comment TEXT: posts TEXT on the pull request, or updates the comment
# this action posted before for this branch, so there is only ever one.
# A failing comment only warns: the branch itself is fine.
comment() {
	if [ "${INPUT_COMMENT:-true}" != true ] || [ -z "$pr" ]; then
		return
	fi
	if [ -z "${INPUT_GITHUB_TOKEN:-}" ]; then
		echo "::warning::no github-token, so no comment"
		return
	fi
	local gh="${GITHUB_API_URL:-https://api.github.com}/repos/$GITHUB_REPOSITORY"
	local marker="<!-- dbtwin:$branch -->" # finds our comment again next time
	printf 'Authorization: Bearer %s\n' "$INPUT_GITHUB_TOKEN" >"$work/gh-auth"
	local payload id
	payload=$(jq -n --arg body "$marker"$'\n'"$1" '{body: $body}')

	# look for our earlier comment (first 100 comments)
	id=$(curl -sS -H @"$work/gh-auth" "$gh/issues/$pr/comments?per_page=100" |
		jq -r --arg m "$marker" 'if type == "array" then .[] | select(.body | contains($m)) | .id else empty end' |
		head -1) || id=""

	if [ -n "$id" ]; then
		curl -sS -f -o /dev/null -X PATCH -H @"$work/gh-auth" --data "$payload" "$gh/issues/comments/$id" ||
			echo "::warning::could not update the pull request comment"
	else
		curl -sS -f -o /dev/null -X POST -H @"$work/gh-auth" --data "$payload" "$gh/issues/$pr/comments" ||
			echo "::warning::could not post the pull request comment (does the job have \"pull-requests: write\"?)"
	fi
}

run_link="${GITHUB_SERVER_URL:-https://github.com}/${GITHUB_REPOSITORY:-}/actions/runs/${GITHUB_RUN_ID:-}"

case "$command" in
create)
	api_retry POST /v1/branches "$(jq -nc --arg name "$branch" '{name: $name}')"
	if [ "$code" = already_exists ]; then
		case "$if_exists" in
		reset)
			echo "branch $branch already exists: resetting it (fresh data, new password)"
			api_retry POST "/v1/branches/$branch/reset"
			;;
		fail) fail "branch $branch already exists (if-exists: fail)" ;;
		*) fail "if-exists must be reset or fail, not \"$if_exists\"" ;;
		esac
	fi
	# the server is full: retrying won't help, a person must free a slot
	if [ "$code" = branch_limit ]; then
		message=$(jq -r '.error.message // empty' <<<"$body" 2>/dev/null || true)
		fail "can't create branch $branch: the dbtwin server is full. ${message:-Delete a branch or raise max_branches in the config.}"
	fi
	if [ "$status" != 201 ] && [ "$status" != 200 ]; then
		api_failed "create $branch"
	fi

	# hide the password in the logs before anything can print it
	password=$(jq -r '.password // empty' <<<"$body")
	[ -n "$password" ] || fail "the answer has no password: is the dbtwin server older than this action?"
	echo "::add-mask::$password"
	host=$(jq -r .host <<<"$body")
	port=$(jq -r .port <<<"$body")
	user=$(jq -r .user <<<"$body")
	data_from=$(jq -r '.data_from // "unknown"' <<<"$body")

	# for later steps: outputs, and environment variables
	{
		echo "host=$host"
		echo "port=$port"
		echo "user=$user"
		echo "password=$password"
	} >>"${GITHUB_OUTPUT:-/dev/null}"
	{
		echo "DBTWIN_HOST=$host"
		echo "DBTWIN_PORT=$port"
		echo "DBTWIN_USER=$user"
		echo "DBTWIN_PASSWORD=$password"
	} >>"${GITHUB_ENV:-/dev/null}"
	echo "branch $branch is ready: $user@$host:$port (connect with SSL)"

	# migrations, with the connection details in the environment
	migrations=""
	if [ -n "${INPUT_MIGRATE_COMMAND:-}" ]; then
		echo "running: $INPUT_MIGRATE_COMMAND"
		if DBTWIN_HOST=$host DBTWIN_PORT=$port DBTWIN_USER=$user DBTWIN_PASSWORD=$password \
			bash -c "$INPUT_MIGRATE_COMMAND"; then
			migrations="passed"
		else
			migrations="failed"
		fi
	fi

	text="### Database branch \`$branch\` is ready

| Host | Port | User | Data from |
|------|------|------|-----------|
| \`$host\` | \`$port\` | \`$user\` | $data_from |

The password is in the workflow as \`DBTWIN_PASSWORD\` (not shown here). Connect with SSL."
	if [ -n "$migrations" ]; then
		text+="

Migrations (\`$INPUT_MIGRATE_COMMAND\`): **$migrations**"
	fi
	text+="

<sub>Updated by [this run]($run_link).</sub>"
	comment "$text"

	if [ "$migrations" = failed ]; then
		fail "migrations failed"
	fi
	;;

delete)
	api_retry DELETE "/v1/branches/$branch"
	case "$status" in
	200) echo "branch $branch deleted" ;;
	404) echo "branch $branch was already gone" ;; # the goal is reached either way
	*) api_failed "delete $branch" ;;
	esac
	comment "### Database branch \`$branch\` was deleted

<sub>By [this run]($run_link).</sub>"
	;;

*)
	fail "command must be create or delete, not \"$command\""
	;;
esac
