#!/usr/bin/env bash
# Integration test for max_branches, with the real dbtwin, zfs and docker.
#
# It checks that:
#   1. a negative max_branches is a config error
#   2. at the limit, an existing name still gives "already exists", not the limit
#   3. at the limit, a new name gives the limit message and exits non-zero,
#      and leaves no snapshot, clone or container behind
#   4. "dbtwin list" shows "N of N branches"
#
# Run as root on the dbtwin server, from the repository:
#   sudo scripts/test-max-branches.sh
#
# It is safe to run on a main with real data: it only makes the branch
# dbtwin_test_exists (and stops if it, or dbtwin_test_limit, already exists),
# deletes it at the end, and never changes main. Making a branch takes a
# snapshot of main, which only reads it.
set -euo pipefail

EXISTS=dbtwin_test_exists # made by this test, deleted at the end
LIMIT=dbtwin_test_limit   # must never be made

pass() { echo "PASS: $*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
step() { echo; echo "== $*"; }

[ "$(id -u)" = 0 ] || fail "run as root: sudo $0"
for tool in go zfs docker jq; do
	command -v "$tool" >/dev/null || fail "$tool is not installed"
done

WORK=$(mktemp -d)
CREATED=no

# dbtwin with a test config: the real config plus the given max_branches
dbtwin_with() { # max_branches, dbtwin args...
	local max=$1
	shift
	jq --argjson m "$max" '. + {max_branches: $m}' "$WORK/base.json" >"$WORK/config.json"
	DBTWIN_CONFIG="$WORK/config.json" "$WORK/dbtwin" "$@"
}

cleanup() {
	if [ "$CREATED" = yes ]; then
		echo "cleanup: deleting $EXISTS"
		dbtwin_with 0 delete "$EXISTS" || echo "cleanup: could not delete $EXISTS, run: dbtwin delete $EXISTS" >&2
	fi
	rm -rf "$WORK"
}
trap cleanup EXIT

step "setup"
go build -o "$WORK/dbtwin" .

# start from the real config (or none), so pool, names and ports match this server
if [ -f /etc/dbtwin/config.json ]; then
	cp /etc/dbtwin/config.json "$WORK/base.json"
else
	echo '{}' >"$WORK/base.json"
fi
chmod 600 "$WORK/base.json"

cfg=$(dbtwin_with 0 config 2>/dev/null)
POOL=$(jq -r .pool <<<"$cfg")
MAIN_DATASET=$(jq -r .main_dataset <<<"$cfg")
BRANCH_PREFIX=$(jq -r .branch_prefix <<<"$cfg")
CONTAINER_PREFIX=$(jq -r .container_prefix <<<"$cfg")

# exists NAME: true if any part of branch NAME is there
exists() {
	zfs list -H "$BRANCH_PREFIX$1" >/dev/null 2>&1 ||
		zfs list -H -t snapshot "$MAIN_DATASET@$1" >/dev/null 2>&1 ||
		docker container inspect "$CONTAINER_PREFIX$1" >/dev/null 2>&1
}
for name in "$EXISTS" "$LIMIT"; do
	if exists "$name"; then
		fail "$name already exists: delete it first (dbtwin delete $name)"
	fi
done

# the branch count, counted here without dbtwin: datasets with the prefix, not main
count() {
	zfs list -H -o name -r "$POOL" |
		awk -v p="$BRANCH_PREFIX" -v m="$MAIN_DATASET" 'index($0, p) == 1 && $0 != m' | wc -l
}

# with no limit, so the test works even on a full server
dbtwin_with 0 create "$EXISTS" >/dev/null
CREATED=yes # from here on, cleanup deletes it
N=$(count)
echo "branches now: $N (with $EXISTS)"

step "1. a negative max_branches is a config error"
if out=$(dbtwin_with -1 config 2>&1); then
	fail "max_branches -1 was accepted"
fi
grep -qF 'config setting "max_branches" is -1' <<<"$out" || fail "unexpected message: $out"
pass "max_branches -1 is refused: $out"

step "2. at the limit, an existing name gives \"already exists\""
if out=$(dbtwin_with "$N" create "$EXISTS" 2>&1); then
	fail "create $EXISTS worked a second time"
fi
grep -qF "already exists" <<<"$out" || fail "want \"already exists\", got: $out"
if grep -qF "limit" <<<"$out"; then
	fail "existing name reported the limit: $out"
fi
pass "existing name: $out"

step "3. at the limit, a new name gives the limit message and leaves nothing"
status=0
out=$(dbtwin_with "$N" create "$LIMIT" 2>&1) || status=$?
[ "$status" != 0 ] || fail "create $LIMIT worked at the limit"
want="branch limit reached ($N of $N). Delete a branch with \`dbtwin delete <name>\` or raise max_branches in the config."
[ "$out" = "$want" ] || fail "message is: $out
want:       $want"
pass "exit $status, message: $out"
if exists "$LIMIT"; then
	fail "the refused create left something behind for $LIMIT"
fi
pass "no snapshot, clone or container for $LIMIT"
[ "$(count)" = "$N" ] || fail "branch count changed from $N to $(count)"
pass "branch count is still $N"

step "4. dbtwin list shows the count"
last=$(dbtwin_with "$N" list | tail -1)
[ "$last" = "$N of $N branches" ] || fail "last line of list is \"$last\", want \"$N of $N branches\""
pass "list ends with: $last"
last=$(dbtwin_with 0 list | tail -1)
[ "$last" = "$N branches (no limit)" ] || fail "last line of list is \"$last\", want \"$N branches (no limit)\""
pass "with max_branches 0, list ends with: $last"

echo
echo "all max_branches checks passed"
