#!/usr/bin/env bash
# Integration test for "dbtwin refresh" with source_mode "stream".
#
# It starts a fake production MySQL with private test values, runs the real
# "dbtwin refresh" into main, and checks that:
#   1. the copy is right: same rows, masked columns masked, other columns equal,
#      triggers created but not fired during the load, events created disabled
#   2. no private value is anywhere on main's disk: every file in main's
#      dataset (data files, redo and undo logs, binlog) is searched for it
#   3. a mask rule that makes two rows the same (error 1062) fails the refresh
#      with a clear message, and main is rolled back exactly as it was
#   4. with strict_masking, a column that looks private (phone) but has no
#      mask rule stops the refresh before anything changes; a column with the
#      rule "keep" (products.name) is copied as it is and not reported
#
# Run as root on the dbtwin server, from the repository:
#   sudo scripts/test-stream-refresh.sh
#
# It is safe to run on a main with real data: it only adds the database
# dbtwin_test_stream (and stops if that already exists), leaves every other
# database alone, and puts main back as it found it, including its data date.
# It does briefly stop main's container, to search fully written files.
set -euo pipefail

MAIN_CONTAINER=${DBTWIN_MAIN_CONTAINER:-mysql-main}
MAIN_DATASET=${DBTWIN_MAIN_DATASET:-tank/mysql-main}
TEST_DB=dbtwin_test_stream
PROD=dbtwin_test_prod # the fake production container
PROD_PORT=3309

pass() { echo "PASS: $*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
step() { echo; echo "== $*"; }

# random values: the private token to search for, and passwords
rand() { head -c "$1" /dev/urandom | od -An -tx1 | tr -d ' \n'; }
TOKEN="zq$(rand 6)" # e.g. zq3fa91c0b2d7e: can't be in main by chance
PROD_PW=$(rand 12)
SECRET=$(rand 16)

WORK=$(mktemp -d)
CREATED_DB=no
MAIN_STOPPED=no
OLD_DATE=$(zfs get -H -o value dbtwin:data-from "$MAIN_DATASET")

# sql in main, as root, with the container's own password
main_sql() {
	docker exec "$MAIN_CONTAINER" sh -c \
		'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot -N -B --default-character-set=utf8mb4 -e "$1"' sh "$1"
}
# sql in the fake production
prod_sql() {
	docker exec -i -e MYSQL_PWD="$PROD_PW" "$PROD" mysql -uroot -N -B --default-character-set=utf8mb4 "$@"
}
wait_mysql() { # container, password command
	for _ in $(seq 1 90); do
		if docker exec "$1" sh -c "$2 mysql -uroot -e 'SELECT 1'" >/dev/null 2>&1; then return 0; fi
		sleep 2
	done
	fail "MySQL in $1 did not start"
}

# fingerprint of main: its databases, and a checksum of every table.
# a rollback must give back exactly the same.
main_state() {
	main_sql "SHOW DATABASES"
	local tables
	tables=$(main_sql "SELECT GROUP_CONCAT(CONCAT('\`', TABLE_SCHEMA, '\`.\`', TABLE_NAME, '\`') ORDER BY 1)
		FROM information_schema.TABLES WHERE TABLE_TYPE = 'BASE TABLE'
		AND TABLE_SCHEMA NOT IN ('mysql', 'sys', 'information_schema', 'performance_schema')")
	if [ "$tables" != "NULL" ]; then main_sql "CHECKSUM TABLE $tables"; fi
}

cleanup() {
	set +e
	echo
	echo "== cleaning up"
	if [ "$MAIN_STOPPED" = yes ]; then
		docker start "$MAIN_CONTAINER" >/dev/null
		wait_mysql "$MAIN_CONTAINER" 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD"'
	fi
	docker rm -f "$PROD" >/dev/null 2>&1
	if [ "$CREATED_DB" = yes ]; then main_sql "DROP DATABASE IF EXISTS \`$TEST_DB\`"; fi
	if [ "$OLD_DATE" = "-" ]; then
		zfs inherit dbtwin:data-from "$MAIN_DATASET"
	else
		zfs set dbtwin:data-from="$OLD_DATE" "$MAIN_DATASET"
	fi
	rm -rf "$WORK"
	echo "main is back as it was (only $TEST_DB was added and is now removed)"
}

# BEFORE STARTING: stop if anything could clash with a real setup
step "checks"
[ "$(id -u)" = 0 ] || fail "run as root (refresh needs zfs and docker)"
[ "$(docker inspect -f '{{.State.Running}}' "$MAIN_CONTAINER" 2>/dev/null)" = true ] \
	|| fail "main container $MAIN_CONTAINER is not running"
[ -z "$(main_sql "SHOW DATABASES LIKE '$TEST_DB'")" ] \
	|| fail "$TEST_DB already exists in main; drop it first if it is left over from an old run"
! docker inspect "$PROD" >/dev/null 2>&1 || fail "container $PROD already exists; remove it first"
! zfs list "$MAIN_DATASET@before-refresh" >/dev/null 2>&1 || fail "$MAIN_DATASET@before-refresh exists"
trap cleanup EXIT
pass "nothing clashes"

step "building dbtwin"
go build -o "$WORK/dbtwin" .
pass "built"

# THE FAKE PRODUCTION
step "starting fake production ($PROD on 127.0.0.1:$PROD_PORT)"
docker run -d --name "$PROD" -e MYSQL_ROOT_PASSWORD="$PROD_PW" \
	-p "127.0.0.1:$PROD_PORT:3306" mysql:8.4 >/dev/null
# MySQL restarts once while it sets itself up: wait for the real start
for _ in $(seq 1 90); do
	docker logs "$PROD" 2>&1 | grep -q "ready for connections.*port: 3306" && break
	sleep 2
done
wait_mysql "$PROD" "MYSQL_PWD=$PROD_PW"

prod_sql <<SQL
SET SESSION sql_mode = '';
CREATE DATABASE $TEST_DB;
USE $TEST_DB;
CREATE TABLE customers (
  id INT AUTO_INCREMENT PRIMARY KEY,
  email VARCHAR(100) NOT NULL UNIQUE,
  name VARCHAR(100),
  phone VARCHAR(30),
  profile JSON,
  avatar BLOB,
  note TEXT,
  joined DATE
);
CREATE TABLE orders (
  id INT PRIMARY KEY,
  customer_id INT,
  total DECIMAL(10,2),
  FOREIGN KEY (customer_id) REFERENCES customers(id)
);
CREATE TABLE audit (msg VARCHAR(100));
CREATE TABLE big (id INT PRIMARY KEY, email VARCHAR(100));
CREATE TABLE products (id INT PRIMARY KEY, name VARCHAR(50));
INSERT INTO products VALUES (1, 'Blue T-shirt');
INSERT INTO customers (email, name, phone, profile, avatar, note, joined) VALUES
 ('real.person.$TOKEN@gmail.com', 'Real Person $TOKEN', '+880171$TOKEN',
  JSON_OBJECT('phone', '+880171$TOKEN', 'vip', true), CONCAT(X'0001', '$TOKEN', X'FF'),
  'it''s "fine" 😀', '0000-00-00'),
 ('second.$TOKEN@gmail.com', 'Second $TOKEN', NULL, NULL, NULL, '', '2024-01-31'),
 ('third.$TOKEN@gmail.com', NULL, '', '[]', X'', NULL, NULL);
INSERT INTO orders VALUES (1, 1, 12.50), (2, 1, -3.00), (3, 3, 0);
DELIMITER //
CREATE TRIGGER customers_ai AFTER INSERT ON customers FOR EACH ROW
BEGIN INSERT INTO audit VALUES ('new customer'); INSERT INTO audit VALUES ('second; statement'); END//
DELIMITER ;
CREATE EVENT nightly ON SCHEDULE EVERY 1 DAY DO SET @x = 1;
INSERT INTO customers (email, name) VALUES ('fourth.$TOKEN@gmail.com', 'Fourth $TOKEN');
SET SESSION cte_max_recursion_depth = 10000;
INSERT INTO big WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 3500)
  SELECT i, CONCAT('user', i, '.$TOKEN@corp.com') FROM n;
SQL
pass "fake production has private values containing $TOKEN"

# the test config: only source and mask settings, main stays the default
# (or DBTWIN_MAIN_*). Mode 0600: it holds passwords.
write_config() { # email rule, [phone rule or "-" for none], [strict_masking]
	local phone=""
	[ "${2:-hash}" = "-" ] || phone=", \"phone\": \"${2:-hash}\""
	(umask 077; cat >"$WORK/config.json" <<JSON
{
  "source_host": "127.0.0.1",
  "source_port": "$PROD_PORT",
  "source_user": "root",
  "source_password": "$PROD_PW",
  "source_databases": "$TEST_DB",
  "source_mode": "stream",
  "batch_size": 1000,
  "mask_secret": "$SECRET",
  "strict_masking": ${3:-false},
  "mask": {
    "$TEST_DB.customers": { "email": "$1", "name": "hash"$phone, "profile": "null", "avatar": "null" },
    "$TEST_DB.big": { "email": "email" },
    "$TEST_DB.products": { "name": "keep" }
  }
}
JSON
	)
}
refresh() { DBTWIN_CONFIG="$WORK/config.json" "$WORK/dbtwin" refresh; }

# TEST 1: a good refresh
step "test 1: refresh"
write_config email
CREATED_DB=yes # from here on, cleanup drops it
refresh | tee "$WORK/refresh1.log"
! grep -q "look private" "$WORK/refresh1.log" || fail "refresh warned about columns that all have a rule"
grep -q "copied $TEST_DB.big: 3500 rows" "$WORK/refresh1.log" || fail "refresh did not copy big"
pass "refresh finished"

step "test 1: the copy is right"
for t in customers orders audit big products; do
	p=$(prod_sql -e "SELECT COUNT(*) FROM $TEST_DB.$t")
	m=$(main_sql "SELECT COUNT(*) FROM $TEST_DB.$t")
	[ "$p" = "$m" ] || fail "$t has $p rows in production but $m in main"
done
pass "same number of rows in every table"

[ "$(main_sql "SELECT COUNT(*) FROM $TEST_DB.customers WHERE email NOT LIKE '%@example.com'")" = 0 ] \
	|| fail "an email in main is not masked"
# a masked value must be what MySQL's own SQL rule gives, so both modes match
p=$(prod_sql -e "SELECT id, CONCAT(LEFT(SHA2(CONCAT('$SECRET', email), 256), 16), '@example.com') FROM $TEST_DB.big ORDER BY id" | md5sum)
m=$(main_sql "SELECT id, email FROM $TEST_DB.big ORDER BY id" | md5sum)
[ "$p" = "$m" ] || fail "masked emails in big are not what the SQL rule gives"
pass "masked columns are masked, the same as the SQL rule"

cols="id, note, joined, note IS NULL"
p=$(prod_sql -e "SELECT $cols FROM $TEST_DB.customers ORDER BY id" | md5sum)
m=$(main_sql "SELECT $cols FROM $TEST_DB.customers ORDER BY id" | md5sum)
[ "$p" = "$m" ] || fail "unmasked columns of customers differ"
p=$(prod_sql -e "SELECT * FROM $TEST_DB.orders ORDER BY id" | md5sum)
m=$(main_sql "SELECT * FROM $TEST_DB.orders ORDER BY id" | md5sum)
[ "$p" = "$m" ] || fail "orders differ"
[ "$(main_sql "SELECT name FROM $TEST_DB.products")" = "Blue T-shirt" ] || fail "products.name (keep) was changed"
pass "unmasked columns are equal (text with quotes and emoji, '' vs NULL, zero date, decimals)"

[ "$(main_sql "SELECT COUNT(*) FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA = '$TEST_DB'")" = 1 ] \
	|| fail "the trigger was not created in main"
pass "trigger created, and it did not fire during the load (audit has the same rows)"
[ "$(main_sql "SELECT STATUS FROM information_schema.EVENTS WHERE EVENT_SCHEMA = '$TEST_DB' AND EVENT_NAME = 'nightly'")" = DISABLED ] \
	|| fail "the event is not in main, or it is not disabled"
pass "event created in main, disabled"

# TEST 2: no private value on main's disk
step "test 2: searching main's disk for $TOKEN"
MNT=$(zfs get -H -o value mountpoint "$MAIN_DATASET")
HEX_TOKEN=$(printf '%s' "$TOKEN" | od -An -tx1 | tr -d ' \n')
# a clean stop writes everything from memory to the files first
MAIN_STOPPED=yes
docker stop "$MAIN_CONTAINER" >/dev/null
ls "$MNT"/binlog.0* "$MNT"/undo_0* "$MNT/#innodb_redo" >/dev/null || fail "binlog, undo or redo files not found in $MNT"
if grep -rlaF "$TOKEN" "$MNT" >"$WORK/found"; then
	cat "$WORK/found" >&2
	fail "a private value is on main's disk, in the files above"
fi
if grep -rlaiF "$HEX_TOKEN" "$MNT" >"$WORK/found"; then
	cat "$WORK/found" >&2
	fail "a private value (in hex) is on main's disk, in the files above"
fi
docker start "$MAIN_CONTAINER" >/dev/null
wait_mysql "$MAIN_CONTAINER" 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD"'
MAIN_STOPPED=no
pass "$TOKEN is in no file of $MNT (data files, redo, undo, binlog)"

# the same search on production must find it, or the search proves nothing
docker stop "$PROD" >/dev/null
docker run --rm --volumes-from "$PROD" --entrypoint grep mysql:8.4 -rlaF "$TOKEN" /var/lib/mysql >/dev/null \
	|| fail "the search can't even find $TOKEN in production: the test is broken"
docker start "$PROD" >/dev/null
wait_mysql "$PROD" "MYSQL_PWD=$PROD_PW"
pass "control: the same search does find $TOKEN in production"

# TEST 3: a collision (1062) fails the refresh and rolls main back
step "test 3: a mask rule that makes two rows the same"
write_config "fixed:same@example.com" # every email the same, on a UNIQUE column
main_state >"$WORK/before"
if refresh >"$WORK/refresh3.log" 2>&1; then
	fail "refresh succeeded, but two emails were the same in a unique column"
fi
grep -q "masking made two rows of table customers the same in unique key email" "$WORK/refresh3.log" \
	|| { cat "$WORK/refresh3.log" >&2; fail "no clear message about the collision"; }
grep -q "main was rolled back" "$WORK/refresh3.log" || fail "main was not rolled back"
! grep -q "$TOKEN" "$WORK/refresh3.log" || fail "the error output shows a private value"
pass "refresh failed with a clear message, and printed no private value"

main_state >"$WORK/after"
diff "$WORK/before" "$WORK/after" >/dev/null || fail "main is not the same as before the failed refresh"
! zfs list "$MAIN_DATASET@before-refresh" >/dev/null 2>&1 || fail "the backup snapshot was left behind"
pass "main is exactly as before (same databases, same checksums), backup snapshot removed"

# TEST 4: strict_masking stops a refresh when a private-looking column has no rule
step "test 4: strict_masking, phone has no rule"
write_config email - true
main_state >"$WORK/before"
if refresh >"$WORK/refresh4.log" 2>&1; then
	fail "refresh succeeded, but phone has no mask rule and strict_masking is on"
fi
grep -q "strict_masking is on and 1 columns look private" "$WORK/refresh4.log" \
	&& grep -q "^  $TEST_DB.customers.phone$" "$WORK/refresh4.log" \
	|| { cat "$WORK/refresh4.log" >&2; fail "no clear message naming customers.phone"; }
! grep -q "products.name" "$WORK/refresh4.log" || fail "products.name has the rule keep but was reported"
pass "refresh refused, naming only customers.phone (products.name is keep)"
main_state >"$WORK/after"
diff "$WORK/before" "$WORK/after" >/dev/null || fail "main changed, but the refresh was refused"
! zfs list "$MAIN_DATASET@before-refresh" >/dev/null 2>&1 || fail "a backup snapshot was made"
pass "main is unchanged, and no backup snapshot was even made"

echo
echo "ALL TESTS PASSED"
