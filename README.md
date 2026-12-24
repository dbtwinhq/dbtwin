# dbtwin

**Instant, isolated MySQL copies for every pull request, powered by ZFS copy-on-write.**

Testing a migration on a tiny seed database tells you very little. Testing it on production is risky. dbtwin gives each pull request its own full copy of your main database in seconds. Run migrations, break things, throw it away. Your main database is never touched.

## Why ZFS?

ZFS snapshots are instant, and clones share blocks with the original. A new branch copies no data: it uses almost no disk until you start writing to it, and each branch only stores its own changes.

## How it works

The examples in this README use the default settings: pool `tank`, main dataset `tank/mysql-main`, image `mysql:8.4`. You can change all of them (see [Configuration](#configuration)).

```
  tank/mysql-main            (your main MySQL data)
        │
        │  zfs snapshot
        ▼
  tank/mysql-main@pr-42      (read-only point-in-time copy)
        │
        │  zfs clone
        ▼
  tank/mysql-pr-42           (writable copy, shares blocks with main)
        │
        │  docker run mysql:8.4
        ▼
  container mysql-pr-42  →  127.0.0.1:<free port>
```

When you run `dbtwin create pr-42`, it:

1. Snapshots `tank/mysql-main` as `tank/mysql-main@pr-42`
2. Clones the snapshot to `tank/mysql-pr-42`
3. Asks ZFS where the clone is mounted
4. Deletes `auto.cnf` so the branch gets its own MySQL server UUID
5. Starts a `mysql:8.4` container on the clone, using a free local port

If any step fails, dbtwin undoes what it already did (container, clone, snapshot).

`dbtwin delete` runs the same steps in reverse: stop the container, destroy the clone, destroy the snapshot.

## Requirements

- Linux
- ZFS (a pool named `tank` by default; configurable)
- Docker
- Go 1.26+
- Root access (for `zfs` and `docker`)

## Quick start

**1. Create the ZFS dataset for your main database.** These settings work well for InnoDB:

```bash
sudo zfs create -o recordsize=16K -o compression=lz4 -o atime=off tank/mysql-main
```

**2. Run your main MySQL container on that dataset:**

```bash
sudo docker run -d \
  --name mysql-main \
  --restart unless-stopped \
  -e MYSQL_ROOT_PASSWORD=secret \
  -v /tank/mysql-main:/var/lib/mysql \
  -p 127.0.0.1:3306:3306 \
  mysql:8.4
```

Every branch starts as a copy of this database and uses the same users and passwords. Fill it with `dbtwin refresh` (see [Refresh main](#refresh-main)), or load your data into it yourself.

Keep `MYSQL_ROOT_PASSWORD` the same as root's real password: `dbtwin refresh` logs in to main with it.

**3. Install dbtwin:**

```bash
go install github.com/dbtwinhq/dbtwin@latest
```

This puts the binary in `$(go env GOPATH)/bin`. `sudo` usually doesn't search that directory, so copy it somewhere it does:

```bash
sudo cp "$(go env GOPATH)/bin/dbtwin" /usr/local/bin/
```

Or build from source:

```bash
git clone https://github.com/dbtwinhq/dbtwin.git
cd dbtwin
go build -o dbtwin
```

## Configuration

dbtwin works with no configuration. To change a setting, use a config file, environment variables, or both.

Settings are loaded in this order (later wins):

1. Built-in defaults
2. The config file `/etc/dbtwin/config.json`, if it exists (`DBTWIN_CONFIG` can point to another file)
3. Environment variables

| Setting              | Default           | Environment variable        |
|----------------------|-------------------|-----------------------------|
| `pool`               | `tank`            | `DBTWIN_POOL`               |
| `main_dataset`       | `tank/mysql-main` | `DBTWIN_MAIN_DATASET`       |
| `main_container`     | `mysql-main`      | `DBTWIN_MAIN_CONTAINER`     |
| `branch_prefix`      | `tank/mysql-`     | `DBTWIN_BRANCH_PREFIX`      |
| `container_prefix`   | `mysql-`          | `DBTWIN_CONTAINER_PREFIX`   |
| `mysql_image`        | `mysql:8.4`       | `DBTWIN_MYSQL_IMAGE`        |
| `bind_address`       | `127.0.0.1`       | `DBTWIN_BIND_ADDRESS`       |
| `public_host`        | (none)            | `DBTWIN_PUBLIC_HOST`        |
| `branch_port_range`  | (none)            | `DBTWIN_BRANCH_PORT_RANGE`  |
| `branch_memory`      | `512m`            | `DBTWIN_BRANCH_MEMORY`      |
| `branch_buffer_pool` | `128M`            | `DBTWIN_BRANCH_BUFFER_POOL` |
| `max_branches`       | `20`              | (config file only)          |
| `source_host`        | (none)            | `DBTWIN_SOURCE_HOST`        |
| `source_port`        | `3306`            | `DBTWIN_SOURCE_PORT`        |
| `source_user`        | (none)            | `DBTWIN_SOURCE_USER`        |
| `source_password`    | (none)            | `DBTWIN_SOURCE_PASSWORD`    |
| `source_databases`   | (none)            | `DBTWIN_SOURCE_DATABASES`   |
| `source_mode`        | `stream`          | `DBTWIN_SOURCE_MODE`        |
| `source_tls`         | `preferred`       | `DBTWIN_SOURCE_TLS`         |
| `batch_size`         | `1000`            | (config file only)          |
| `mask_secret`        | (none)            | `DBTWIN_MASK_SECRET`        |
| `mask`               | (none)            | (config file only)          |
| `strict_masking`     | `false`           | (config file only)          |
| `api_address`        | `127.0.0.1:8080`  | `DBTWIN_API_ADDRESS`        |
| `api_token`          | (none)            | `DBTWIN_API_TOKEN`          |
| `api_domain`         | (none)            | `DBTWIN_API_DOMAIN`         |

Example `/etc/dbtwin/config.json`:

```json
{
  "pool": "data",
  "main_dataset": "data/mysql-main",
  "branch_prefix": "data/mysql-",
  "mysql_image": "mysql:8.0"
}
```

`bind_address`, `public_host` and `branch_port_range` decide who can reach branches (see [Reach branches from outside](#reach-branches-from-outside)).

`branch_memory` is the Docker memory limit for each branch container (`docker run --memory`). `branch_buffer_pool` is the InnoDB buffer pool size for each branch; keep it well below `branch_memory`. Branch containers also run with the performance schema off to save RAM. These limits apply only to branches, not to your main MySQL container.

`max_branches` is the most branches `create` will make, so nobody (a person, CI or a script) fills the server by mistake. Main doesn't count. `0` means no limit; a negative number is an error. See [Branch limit](#branch-limit).

The `source_*` settings describe the MySQL server that dbtwin copies from. They may stay empty until you use it. The easiest way to set them is `dbtwin connect` (see [Connect your database](#connect-your-database)). `source_databases` is a comma-separated list, e.g. `"shop,blog"`. `dbtwin config` shows `source_password` as `***`.

`source_mode`, `source_tls` and `batch_size` decide how `dbtwin refresh` copies the source (see [How the copy works](#how-the-copy-works)).

`main_container` is the name of your main MySQL container. Only `dbtwin refresh` uses it.

`mask`, `mask_secret` and `strict_masking` hide private data during `dbtwin refresh` (see [Mask private data](#mask-private-data)). `dbtwin config` shows `mask_secret` as `***`.

`api_address`, `api_token` and `api_domain` are for `dbtwin serve` (see [HTTP API](#http-api)). `dbtwin config` shows `api_token` as `***`.

If you change `pool`, also set `main_dataset` and `branch_prefix` to match.

Override one setting for a single command:

```bash
sudo DBTWIN_MYSQL_IMAGE=mysql:9.1 dbtwin create pr-42
```

See the settings in use:

```bash
sudo dbtwin config
```

The output is JSON, so you can save it as a starting config file (put the real `source_password` and `mask_secret` back in). A misspelled key or an empty value stops dbtwin with a clear error.

## Connect your database

Tell dbtwin which MySQL server to copy from, the "source". `dbtwin connect` tests the connection and saves the settings only if the test passes.

```console
$ sudo dbtwin connect --host db.example.com --user dbtwin --databases shop,blog
source password:
connected to db.example.com:3306 as dbtwin
DATABASE                  SIZE (MB)
shop                         812.4
blog                          35.0

saved source settings:
  host:       db.example.com
  port:       3306
  user:       dbtwin
  password:   ***
  databases:  shop,blog
Run "dbtwin connect --test" to test them again later.
```

| Flag          | Required | Default | Meaning                                   |
|---------------|----------|---------|-------------------------------------------|
| `--host`      | yes      |         | host of the source MySQL server           |
| `--port`      | no       | `3306`  | port of the source MySQL server           |
| `--user`      | yes      |         | MySQL user to read the source with        |
| `--databases` | yes      |         | comma-separated list, e.g. `shop,blog`    |

The password is asked for with a hidden prompt, so it never appears on screen or in your shell history. In scripts, set `DBTWIN_SOURCE_PASSWORD` instead and nothing is asked.

If the test fails, nothing is saved and you see why. If it passes, the `source_*` settings are written to `/etc/dbtwin/config.json`:

- your other settings in the file are kept
- `/etc/dbtwin` is created if it doesn't exist
- the file gets permissions `0600`, so only root can read it, because it contains the password
- the file is replaced in one step, so a crash never leaves a half-written config

`connect` saves exactly what you give it: a missing `--port` means `3306`, even if `DBTWIN_SOURCE_PORT` is set. The other `DBTWIN_SOURCE_*` variables are ignored too, except `DBTWIN_SOURCE_PASSWORD`.

### Test the saved source

```console
$ sudo dbtwin connect --test
connected to db.example.com:3306 as dbtwin
DATABASE                  SIZE (MB)
shop                         812.4
blog                          35.0
```

`connect --test` uses the saved settings (the config file, then `DBTWIN_SOURCE_*` environment variables) and changes nothing. Run it any time, for example after the source password changes.

Both commands connect with a throwaway `mysql_image` container (`docker run --rm --network host`), so you don't need a MySQL client on the host. The password is passed only through the `MYSQL_PWD` environment variable, never on a command line. Sizes are data plus indexes, from `information_schema.tables`.

`source_databases` can't include MySQL's own databases (`mysql`, `sys`, `information_schema`, `performance_schema`).

## Refresh main

`dbtwin refresh` replaces the data in main with a fresh copy of the source databases.

```console
$ sudo dbtwin refresh
connected to db.example.com:3306 as dbtwin
DATABASE                  SIZE (MB)
shop                         812.4
blog                          35.0
> zfs [snapshot tank/mysql-main@before-refresh]
dropping the old copies in main: shop, blog
shop: 24 tables, 6 views/triggers/routines/events
blog: 9 tables, 0 views/triggers/routines/events
copied shop.customers: 120412 rows
copied shop.orders: 2004381 rows
...
> zfs [destroy tank/mysql-main@before-refresh]
main now has a fresh copy of: shop, blog
```

What it does:

1. **Checks** the source connection, the main container, the root login to main and the free disk space. If a check fails, nothing is changed.
2. **Takes a backup**: the snapshot `main@before-refresh`.
3. **Drops** each source database in main, so tables that were removed on the source don't stay behind. Other databases in main are not touched.
4. **Copies** the tables and rows, and masks private data on the way if you set up [mask rules](#mask-private-data). Nothing is written to a file on disk.
5. **Deletes the backup** when the copy is complete.

Existing branches don't change. They keep the data they were created with. Branches created after the refresh get the new data.

### How the copy works

`source_mode` picks one of two ways:

- **`stream`** (the default): dbtwin reads the rows from the source itself, masks each row in memory, and only then writes it into main, in batches of `batch_size` rows (one `INSERT` each, at most about 4 MB). Real private values are never written to main, so they can't stay behind in its data files, redo and undo logs or binlog. Tables are created first, then the rows go in, then views, triggers, procedures, functions and events. A trigger never fires on copied rows. Events are copied **disabled**, so a production job (a cleanup, emails, reports) never runs on main or its branches; turn one on with `ALTER EVENT name ENABLE`. The copy is kept out of main's binlog.
- **`dump`**: the older way. `mysqldump` is loaded into main as it is, then the mask rules overwrite the private columns with `UPDATE`. The real values were written first, so copies of them can stay in main's redo and undo logs and binlog. Use it only if `stream` has a problem with your data.

`source_tls` is for `stream`: `preferred` (the default: TLS if the source offers it), `true` (TLS required, certificate checked), `skip-verify` (TLS required, certificate not checked) or `false` (no TLS).

**Run refresh against a read replica if you can.** The copy reads every row of every table, which adds load to the server it reads. A replica keeps that load away from production. Point `source_host` at the replica. Nothing else changes.

### Safety

- **Production is only read.** The copy runs in one consistent, read-only snapshot (`mysqldump --single-transaction` in `dump` mode), so InnoDB tables are copied consistently and without locks, and dbtwin can't change the source. MyISAM tables are not protected by this and can be copied in an inconsistent state.
- **A failed refresh is undone.** If any step after the backup fails, dbtwin stops main's container, rolls main back to the backup with `zfs rollback`, and starts it again. Main is then exactly as it was before the refresh. This covers a failed copy or load, a failed mask rule, and (in `dump` mode) a dump that stopped before its last line (`-- Dump completed`).
- **Ctrl+C is safe.** It stops the copy and rolls main back. Don't press it again while the rollback runs.
- **One command at a time.** While a refresh runs, `create`, `delete` and a second `refresh` stop with "another dbtwin command is running".
- **After a crash** (power loss, `kill -9`), the backup snapshot stays behind and main may be half-loaded. The next refresh stops and shows the commands to roll main back by hand.

### Requirements

- **The main container must be running**, with its data in `main_dataset`. dbtwin checks both.
- **Root's password in main must match `MYSQL_ROOT_PASSWORD`.** dbtwin logs in to main with the container's own `MYSQL_ROOT_PASSWORD`, so it never needs the password itself. MySQL reads that variable only when the container is first set up. If root's password was changed later, the login fails: recreate the container with the current password.
- **Free disk space at least the size of the source databases.** The old data stays in the backup until the copy is complete. dbtwin checks this before it starts. The source size is a careful guess: compression usually makes the copy smaller.
- **The source user needs** `SELECT`, `SHOW VIEW`, `TRIGGER`, `EVENT` and `SHOW_ROUTINE` (MySQL 8.0.20 and later) on the source databases. dbtwin copies tables, views, triggers, events, stored procedures and functions. It doesn't need `PROCESS` or `RELOAD`.
- **`DEFINER` is removed** from views, triggers, procedures, functions and events, because the source's users usually don't exist in main. In main they belong to root.
- Sources with GTID turned on (for example Amazon RDS) work.

### Refresh every night

To have fresh data in main every morning, let cron run the refresh at night.

**1. Install dbtwin where cron can find it:**

```bash
sudo cp dbtwin /usr/local/bin/
```

**2. Create `/etc/cron.d/dbtwin`:**

```
PATH=/usr/sbin:/usr/bin:/bin
0 3 * * * root (date; /usr/local/bin/dbtwin refresh) >> /var/log/dbtwin-refresh.log 2>&1
```

- `PATH` adds `/usr/sbin`, which cron's default leaves out. On some systems `zfs` is only there, and without this line every refresh fails with `executable file not found in $PATH`.
- `root` because refresh needs root for `zfs` and `docker`.
- The log is the only place to see what happened, since cron has no screen. `date` adds the time of each run.
- `0 3 * * *` means 03:00 every day, in the server's time zone.

**3. Check it the next morning:**

```bash
sudo dbtwin list                       # (main) DATA FROM should be from last night
sudo tail -20 /var/log/dbtwin-refresh.log
```

If main's `DATA FROM` is older than last night, the refresh failed. The log says why. Common reasons:

- **Another command was running.** A `create`, `delete` or `refresh` running at 03:00 makes the refresh stop with "another dbtwin command is running". Nothing changes, and it runs again the next night.
- **A backup was left behind by a crash.** Every later refresh stops until you fix main by hand. The log shows the commands (see [Safety](#safety)).
- **The source can't be reached** or its password changed. Test it with `dbtwin connect --test`.

### Mask private data

Refresh can hide private data, such as emails, names and phone numbers, so it never stays in main or in any branch. In `stream` mode (the default) the real values never even reach main's disk. Add rules to `/etc/dbtwin/config.json`:

```json
{
  "mask_secret": "a-long-random-secret",
  "mask": {
    "shop.customers": { "email": "email", "name": "hash", "phone": "null" },
    "shop.orders":    { "note": "fixed:hidden" }
  }
}
```

Each key in `mask` is `database.table`. Inside it, each column gets one rule:

| Rule           | New value                                       | Example                                  |
|----------------|-------------------------------------------------|------------------------------------------|
| `email`        | a fake email, 28 characters                     | `98b37f66a187e6a2@example.com`           |
| `hash`         | 16 random-looking characters                    | `575ad1bb23d81c14`                       |
| `null`         | empty (`NULL`)                                  | `NULL`                                   |
| `fixed:<text>` | the same text in every row                      | `fixed:hidden` gives `hidden`            |
| `keep`         | the real value, unchanged (not private)         | `Blue T-shirt` stays `Blue T-shirt`      |

Columns without a rule are copied as they are.

#### Forgotten columns

Before it copies anything, refresh looks at every column of the source tables. If a column's name looks private (a word like `email`, `phone`, `mobile`, `name`, `address`, `street`, `password`, `token`, `secret`, `ssn`, `passport`, `dob`, `birth`, `card`, `iban` or `ip`) and it has no rule, refresh warns about it:

```console
$ sudo dbtwin refresh
warning: 2 columns look private but have no mask rule:
  shop.customers.phone
  shop.products.name
Mask them, or give them the rule "keep" if they are not private.
```

Whole words count: `billing_email`, `firstName` and `IPAddress` match, `zip` and `shipping` don't. The warning lists 10 columns; `dbtwin refresh --verbose` lists them all.

- **A column that isn't private** (like a product's `name`) gets the rule `keep`: it's copied as it is, and the warning stops. The decision is then written in the config, where the team can see it.
- **`"strict_masking": true`** turns the warning into a stop: refresh refuses to start, and changes nothing, until every such column has a rule. A column someone adds to production later, and forgets to mask, can then never be copied.

```console
$ sudo dbtwin refresh
...
copied shop.customers: 120412 rows
copied shop.orders: 2004381 rows
main now has a fresh copy of: shop
```

- **The same value always gets the same fake value.** `ayesha@gmail.com` becomes the same fake email in every table (with the same rule) and on every refresh, so joins between tables still match. The fake values are made from the real ones and `mask_secret`: without the secret, nobody can work back to the real data.
- **Keep `mask_secret` secret, and don't change it.** A new secret gives every row a new fake value. You can also set it with `DBTWIN_MASK_SECRET` instead of the file.
- **A mistake stops the refresh.** An unknown rule or a table not written as `database.table` stops refresh before anything changes. A table or column that doesn't exist on the source (a typo like `emial`), or a generated column, stops it before any row is copied, and main is rolled back. Main never keeps unmasked data.
- **Unique columns need `hash` or `email`.** `fixed:<text>` gives every row the same value, so on a unique column the second row is refused. Refresh then stops with a message naming the table, the key and its rules, and main is rolled back.
- **Error messages hide row values.** If MySQL quotes a value in an error, dbtwin replaces it with `(hidden)`.
- **Short columns:** `email` needs room for 28 characters and `hash` for 16. For shorter columns, use `null` or `fixed:<text>`. `hash` and `email` are for text columns; use `null` or `fixed:<text>` for number and date columns.
- **The source is never changed.** In `stream` mode, masking runs in dbtwin's memory, between the source and main. In `dump` mode it runs on main after the copy, and rewrites each masked table once more, so very large masked tables take longer.

### Known limitations

- **Row size (`stream` mode):** one row can be at most about 32 MB. Values are sent as hex, which doubles their size, and main's default `max_allowed_packet` is 64 MB. Use `dump` mode for tables with bigger rows.
- **Views across databases:** a view that reads from a view in another database is created only if that database comes first in `source_databases`. Otherwise the refresh fails and main is rolled back. Put that database first.
- **Hidden values in errors:** dbtwin hides row values in the MySQL error messages it knows (duplicate key, wrong value, SQL syntax). A rare other error could still show part of a value.
- **Events in `dump` mode** are copied as they are, not disabled.

## Usage

If you built from source, use `./dbtwin` instead of `dbtwin`.

### Create a branch

```console
$ sudo dbtwin create pr-42
> zfs [snapshot tank/mysql-main@pr-42]
> zfs [clone tank/mysql-main@pr-42 tank/mysql-pr-42]
> docker [run -d --restart unless-stopped --name mysql-pr-42 -v /tank/mysql-pr-42:/var/lib/mysql -p 127.0.0.1:41235:3306 -e MYSQL_ROOT_PASSWORD ...]
waiting for MySQL...
branch pr-42 is ready
  host:     127.0.0.1
  port:     41235
  user:     dbtwin
  password: XW564KRRIDEWMBNJG27UWTQRYS   (shown only now: dbtwin doesn't keep it)
  connect:  mysql -h 127.0.0.1 -P 41235 -u dbtwin -p --ssl-mode=REQUIRED
```

Connect to it like any MySQL server, with the password from above:

```bash
mysql -h 127.0.0.1 -P 41235 -u dbtwin -p --ssl-mode=REQUIRED
```

Every branch gets its own MySQL user, `dbtwin`, with a new random password:

- It can do anything in your app's databases (e.g. `shop`), but can't see MySQL's own databases like `mysql`, where password hashes are kept.
- It only logs in over SSL (encrypted). MySQL makes the certificates itself, so there is nothing to set up.
- The password is shown once, by `create` and `reset`. `list` and the API's `GET` never show it. `reset` gives a new one.
- `root` still works with main's password. dbtwin uses it to make the `dbtwin` user, so main's container must have `MYSQL_ROOT_PASSWORD` set (the official MySQL image needs it anyway).

### List branches

```console
$ sudo dbtwin list
BRANCH       USED     PORT             DATA FROM
(main)       10.9M    127.0.0.1:3306   2026-11-24 02:43
pr-42        1.2M     127.0.0.1:41235  2026-11-24 02:43
pr-43        840K     127.0.0.1:38017  2026-11-20 03:00

2 of 20 branches
```

`USED` for a branch is only the data that changed compared to main.

`DATA FROM` is when the data was copied from the source by `dbtwin refresh`. A branch keeps the date main had when the branch was created, so later refreshes don't change it. `unknown` means it was never refreshed.

The last line counts the branches (not main) against `max_branches`. With `max_branches` set to `0` it says e.g. `2 branches (no limit)`.

### Delete a branch

```console
$ sudo dbtwin delete pr-42
> docker [rm -f mysql-pr-42]
> zfs [destroy tank/mysql-pr-42]
> zfs [destroy tank/mysql-main@pr-42]
```

### Reset a branch

`dbtwin reset` gives a branch main's newest data. It keeps the branch's name and port, so apps connected to it keep working.

```console
$ sudo dbtwin reset pr-42
> docker [rm -f mysql-pr-42]
> zfs [destroy tank/mysql-pr-42]
> zfs [destroy tank/mysql-main@pr-42]
> zfs [snapshot -o dbtwin:data-from=2026-11-24T03:00:00+01:00 tank/mysql-main@pr-42]
> zfs [clone tank/mysql-main@pr-42 tank/mysql-pr-42]
> docker [run -d --restart unless-stopped --name mysql-pr-42 -v /tank/mysql-pr-42:/var/lib/mysql -p 127.0.0.1:41235:3306 ...]
waiting for MySQL...
branch pr-42 is ready
  host:     127.0.0.1
  port:     41235
  ...
```

⚠️ **Everything changed on the branch is lost.** Reset is `delete` followed by `create`, so there is no undo.

- The branch gets main's data as it is now. To get the newest data from the source, run `dbtwin refresh` first.
- If another program took the branch's port in the meantime, reset picks a new port and prints a warning.
- If the branch can't be made again, the old one is already deleted. Run `dbtwin create <name>` to make it again.

### Branch limit

`create` refuses to make more than `max_branches` branches (default `20`; main doesn't count):

```console
$ sudo dbtwin create pr-44
branch limit reached (20 of 20). Delete a branch with `dbtwin delete <name>` or raise max_branches in the config.
```

- It stops before anything is made, so nothing is left behind, and exits with status 1.
- An existing name still gets "already exists" first, and a bad name gets "invalid branch name".
- Two creates at the same time can't both pass the limit: the count runs inside dbtwin's lock.
- `reset` and `delete` are not limited. Reset deletes the branch before making it again, so it never needs a new place.
- Set `"max_branches": 0` for no limit.
- ⚠️ **Upgrading:** a server that already has more than 20 branches can't create new ones until you delete some or raise `max_branches`. Existing branches keep working.

## HTTP API

`dbtwin serve` runs an HTTP API, so CI (for example a GitHub Action) can create, reset and delete branches from another machine. It does the same work as the commands above, with the same checks and the same lock.

### Start the API

Make a secret token and put it in `/etc/dbtwin/config.json`:

```bash
openssl rand -hex 32
```

```json
{
  "api_token": "paste-the-token-here"
}
```

Then start it:

```console
$ sudo dbtwin serve
2026/11/27 19:26:13 dbtwin API listening on 127.0.0.1:8080
```

`dbtwin serve` refuses to start without `api_token`. It listens on `127.0.0.1:8080` (`api_address`), so only this machine can reach it until you add HTTPS (see [Reach the API from outside](#reach-the-api-from-outside)).

### Keep it running

[contrib/dbtwin.service](contrib/dbtwin.service) lets systemd start the API at boot, restart it if it crashes, and stop it safely:

```bash
sudo cp dbtwin /usr/local/bin/
sudo cp contrib/dbtwin.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now dbtwin
journalctl -u dbtwin -f    # see the log
```

When the API stops (`systemctl stop` or Ctrl+C), it takes no new requests and waits up to 2 minutes for a running create, reset or delete to finish. Press Ctrl+C twice to stop at once.

### Reach the API from outside

The token must never travel over plain HTTP, so use HTTPS. Pick one:

| You have                     | Do this                                                                                                          |
|------------------------------|------------------------------------------------------------------------------------------------------------------|
| Nothing on port 443          | Set `"api_domain": "dbtwin.example.com"`. dbtwin serves HTTPS on port 443 with free Let's Encrypt certificates. |
| Caddy                        | Use [contrib/Caddyfile](contrib/Caddyfile).                                                                      |
| nginx                        | Use [contrib/nginx.conf](contrib/nginx.conf) and `certbot --nginx`.                                              |
| CI on this same machine      | Nothing. Call `http://127.0.0.1:8080`.                                                                           |

With `api_domain`, the domain must point to this server and port 443 must be open. Certificates are kept in `/var/lib/dbtwin/certs`. If another program already uses port 443, `dbtwin serve` says so and stops; leave `api_domain` empty and use Caddy or nginx instead.

### Reach branches from outside

The API is only half of it: your tests also connect to the branch's MySQL. By default branches listen on `127.0.0.1`, so only this machine can connect. That's enough if CI runs here (for example a self-hosted GitHub runner). If CI runs somewhere else (for example GitHub's own runners), set:

```json
{
  "bind_address": "0.0.0.0",
  "public_host": "db.example.com",
  "branch_port_range": "40000-40100"
}
```

- `bind_address` `0.0.0.0` lets other machines connect to branch ports.
- `public_host` is the name they connect to. `create`, `list` and the API show it instead of `0.0.0.0`, which nobody can connect to. Empty means `bind_address`.
- `branch_port_range` keeps branch ports in a small range, so your firewall only opens those ports (e.g. `ufw allow 40000:40100/tcp`). Both ports are included. If all are taken, `create` says so. Empty means any free port.

Branches reached this way are protected by their own user and password, and SSL (see [Create a branch](#create-a-branch)).

### Routes

Every `/v1` request needs the header `Authorization: Bearer <token>`.

| Method   | Path                          | Does                                            | Success |
|----------|-------------------------------|-------------------------------------------------|---------|
| `GET`    | `/healthz`                    | Is the API up? (no token needed)                | `200`   |
| `GET`    | `/v1/branches`                | List main and every branch                      | `200`   |
| `GET`    | `/v1/branches/{name}`         | One branch                                      | `200`   |
| `POST`   | `/v1/branches`                | Create a branch, body `{"name":"pr-42"}`        | `201`   |
| `POST`   | `/v1/branches/{name}/reset`   | Reset a branch to main's newest data            | `200`   |
| `DELETE` | `/v1/branches/{name}`         | Delete a branch                                 | `200`   |

Create a branch:

```console
$ curl -s -H "Authorization: Bearer $TOKEN" -d '{"name":"pr-42"}' http://127.0.0.1:8080/v1/branches
{"name":"pr-42","main":false,"host":"127.0.0.1","port":41235,"status":"running","data_from":"2026-11-25T02:57:45+01:00","user":"dbtwin","password":"XW564KRRIDEWMBNJG27UWTQRYS"}
```

`user` and `password` are only in the answer to create and reset. Keep the password from this answer: no other route shows it.

List branches:

```console
$ curl -s -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8080/v1/branches
{"branches":[{"name":"main","main":true,"host":"127.0.0.1","port":3306,"status":"running","used":"11.4M","data_from":"2026-11-25T02:57:45+01:00"},{"name":"pr-42","main":false,"host":"127.0.0.1","port":41235,"status":"running","used":"45K","data_from":"2026-11-25T02:57:45+01:00"}]}
```

Reset and delete:

```bash
curl -s -X POST   -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8080/v1/branches/pr-42/reset
curl -s -X DELETE -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8080/v1/branches/pr-42
```

A create or reset can take a while (MySQL has to start), so give the request at least 2 minutes. If the client gives up or disconnects, the work still finishes, but the password in the answer is lost: call reset to get a new one.

### Errors

Errors look like this:

```json
{"error":{"code":"not_found","message":"branch pr-42 not found (see \"dbtwin list\")"}}
```

| Status | Code             | Means                                                                    |
|--------|------------------|--------------------------------------------------------------------------|
| `400`  | `bad_request`    | The body isn't JSON like `{"name":"pr-42"}`, or is over 1 KB             |
| `400`  | `invalid_name`   | Names use only letters, numbers, `-` and `_` (max 40 characters)         |
| `400`  | `main_protected` | `main` can't be created, reset or deleted                                |
| `401`  | `unauthorized`   | Missing or wrong token                                                   |
| `404`  | `not_found`      | No such branch, or no such route                                         |
| `409`  | `already_exists` | A branch with this name already exists                                   |
| `409`  | `branch_limit`   | `max_branches` branches already exist. Delete one or raise the limit; waiting won't help |
| `409`  | `busy`           | Another create, reset, delete or refresh is running. Try again after `Retry-After` seconds |
| `503`  | `not_ready`      | ZFS, Docker or main is not available on the server                       |
| `500`  | `internal`       | Something else failed; the server log has the details                   |

### Log

The API writes one line per request, without the token:

```
2026/11/27 07:05:41 POST /v1/branches 201 14.2s
2026/11/27 07:05:42 DELETE /v1/branches/main 400 181ms
```

### Tests

The unit tests need no root, ZFS or Docker:

```bash
go test ./...
```

The refresh test runs a real `dbtwin refresh` in `stream` mode from a fake production (a MySQL container on port 3309) into main. It fails if a private test value is in any file of main's dataset (data files, redo, undo, binlog), and checks that a mask collision rolls main back. It only adds the database `dbtwin_test_stream`, briefly stops main's container, and leaves main as it was:

```bash
sudo scripts/test-stream-refresh.sh
```

The branch limit test runs the real `dbtwin create` at the limit. It checks the message and exit status, that a refused create leaves no snapshot, clone or container, and that an existing name still gets "already exists". It only makes the branch `dbtwin_test_exists`, deletes it at the end, and never changes main:

```bash
sudo scripts/test-max-branches.sh
```

## CI

Give every pull request its own copy of your database: CI creates a branch, runs migrations and tests on it, and deletes it when the pull request closes. You need the [HTTP API](#http-api) running and reachable by CI (see [Reach the API from outside](#reach-the-api-from-outside) and [Reach branches from outside](#reach-branches-from-outside)).

### GitHub Action

```yaml
- id: db
  uses: dbtwinhq/dbtwin/action@main # better: pin a tag or commit
  with:
    api-url: ${{ secrets.DBTWIN_API_URL }}
    api-token: ${{ secrets.DBTWIN_API_TOKEN }}
    migrate-command: ./scripts/migrate.sh
```

| Input             | Default                     | Means                                                                    |
|-------------------|-----------------------------|--------------------------------------------------------------------------|
| `api-url`         | (required)                  | Address of your dbtwin API                                               |
| `api-token`       | (required)                  | `api_token`. Keep it in a GitHub secret                                  |
| `command`         | `create`                    | `create` (make or reset the branch) or `delete`                         |
| `branch`          | `pr-<number>`               | Branch name. Outside pull requests: the git branch name                  |
| `if-exists`       | `reset`                     | What `create` does if the branch exists: `reset` (fresh data, new password) or `fail` |
| `migrate-command` | none                        | Command to run after `create`                                            |
| `comment`         | `true`                      | Post the branch details on the pull request                              |
| `github-token`    | `${{ github.token }}`       | Token for the comment. The job needs `pull-requests: write`              |

After `create`, the step's outputs `host`, `port`, `user` and `password`, and the environment variables `DBTWIN_HOST`, `DBTWIN_PORT`, `DBTWIN_USER` and `DBTWIN_PASSWORD`, are ready for `migrate-command` and every later step.

- The password is hidden in the logs (`***`) and never put in the comment.
- The pull request gets one comment that is updated on every push, not a new one each time. It says whether the migrations passed.
- If dbtwin is busy with another branch, the action waits and tries again (up to about 10 minutes).
- If the server is full ([`max_branches`](#branch-limit) reached), the step fails at once with a clear message. A branch that already exists is still reset.
- `delete` succeeds if the branch is already gone.
- Pull requests from forks don't get your secrets, so the action can't run for them.

### Examples

| File                                                         | For                                                   |
|--------------------------------------------------------------|-------------------------------------------------------|
| [examples/github-actions.yml](examples/github-actions.yml)   | GitHub: branch per pull request, deleted on close     |
| [examples/laravel.yml](examples/laravel.yml)                 | GitHub + Laravel: `php artisan migrate` and `test`    |
| [examples/gitlab-ci.yml](examples/gitlab-ci.yml)             | GitLab: branch per merge request, as an environment   |
| [examples/azure-pipelines.yml](examples/azure-pipelines.yml) | Azure Pipelines: branch per run, deleted at the end   |

GitLab and Azure call the API with `curl` and `jq`, so they work on any CI the same way.

### SSL

Branches only accept SSL connections, with MySQL's own certificate. Tools must encrypt but not check that certificate against public authorities:

- `mysql`: `--ssl-mode=REQUIRED` (the default for MySQL 8 clients).
- PHP / Laravel: set `PDO::MYSQL_ATTR_SSL_CA` (turns SSL on) and `PDO::MYSQL_ATTR_SSL_VERIFY_SERVER_CERT => false`. Laravel's default `config/database.php` can't do the second one; [examples/laravel.yml](examples/laravel.yml) shows the one-line change.

## Status

⚠️ **Early prototype. Not production-ready.**

- The snapshot is taken while main MySQL is running, so each branch starts from a crash-consistent copy that InnoDB recovers on startup.
- `dbtwin refresh` copies everything each time. Large databases take a while.
- Expect breaking changes.

## Roadmap

- **GitHub App**: like the [GitHub Action](#github-action), but installed once instead of added to each workflow
- **Production sync**: keep main up to date from the binlog (CDC) instead of full dumps
- **Migration checks**: run migrations on the branch and report problems on the PR
- **Scale-to-zero**: stop idle branch containers and start them again on demand

## License

[Apache 2.0](LICENSE)
