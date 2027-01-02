#!/usr/bin/env bash
# Test aitown-bright-backup and aitown-bright-restore-drill with local test seams (no Docker or restic needed).
set -Eeuo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
BACKUP="$ROOT/ansible/roles/bright_ops/files/aitown-bright-backup"
DRILL="$ROOT/ansible/roles/bright_ops/files/aitown-bright-restore-drill"
RESTORE_YML="$ROOT/nodes/bright/ansible/tasks/restore.yml"

T=$(mktemp -d "${TMPDIR:-/tmp}/aitown-bright-backup-test.XXXXXX")
trap 'rm -rf -- "$T"' EXIT

# Fake restic that mirrors the staging tree into a local directory and restores it back.
mkdir -p "$T/bin"
cat >"$T/bin/restic" <<'EOF'
#!/usr/bin/env bash
set -Eeuo pipefail
repo="$TEST_REPO"
args=()
while [[ $# -gt 0 ]]; do
  if [[ "$1" == "-o" ]]; then shift 2; continue; fi
  args+=("$1")
  shift
done
case "${args[0]}" in
  cat) [[ -f "$repo/.inited" ]] || exit 10 ;;
  init) touch "$repo/.inited" ;;
  backup)
    src="${args[1]}"
    rm -rf "$repo/snap"
    mkdir -p "$repo/snap/staging"
    cp -a "$src/." "$repo/snap/staging/"
    ;;
  forget|check) ;;
  restore)
    dst=""
    i=0
    while [[ $i -lt ${#args[@]} ]]; do
      if [[ "${args[$i]}" == "--target" ]]; then dst="${args[$((i+1))]}"; fi
      i=$((i + 1))
    done
    mkdir -p "$dst"
    cp -a "$repo/snap/staging/." "$dst/staging/"
    ;;
  *) echo "unexpected restic args: ${args[*]}" >&2; exit 2 ;;
esac
EOF
chmod +x "$T/bin/restic"

make_base_volumes() {
  local vdir="$1"
  mkdir -p "$vdir/headscale-data" "$vdir/caddy-data" "$vdir/hermes-home" "$vdir/dispatcher-state"
  sqlite3 "$vdir/headscale-data/db.sqlite" "CREATE TABLE nodes (id INTEGER PRIMARY KEY); INSERT INTO nodes VALUES (1);"
  printf 'fake-noise-key\n' >"$vdir/headscale-data/noise_private.key"
  printf 'fake-derp-key\n' >"$vdir/headscale-data/derp_server_private.key"
}

run_backup() {
  local vdir="$1" state="$2" repo="$3"
  mkdir -p "$state" "$repo"
  AITOWN_VOLUME_ROOT="$vdir" AITOWN_RESTIC_CMD="$T/bin/restic" AITOWN_STATE_ROOT="$state" TEST_REPO="$repo" "$BACKUP"
}

run_drill() {
  local state="$1" repo="$2" keep="${3:-0}"
  AITOWN_RESTIC_CMD="$T/bin/restic" AITOWN_STATE_ROOT="$state" TEST_REPO="$repo" KEEP="$keep" "$DRILL"
}

expect_drill_fail() {
  local label="$1" state="$2" repo="$3" needle="$4" out
  if out=$(run_drill "$state" "$repo" 0 2>&1); then
    echo "FAIL ($label): restore drill unexpectedly succeeded" >&2
    exit 1
  fi
  if [[ "$out" != *"$needle"* ]]; then
    echo "FAIL ($label): expected '$needle', got: $out" >&2
    exit 1
  fi
  echo "ok: restore drill rejected $label"
}

# Extract the Python verification script from restore.yml so the test runs the exact task code.
extract_restore_py() {
  python3 - "$RESTORE_YML" "$1" <<'PY'
import sys
yml_path, out_path = sys.argv[1], sys.argv[2]
lines = open(yml_path, encoding="utf-8").read().splitlines()
start = next(i for i, l in enumerate(lines) if "name: Verify required Headscale keys" in l)
block = next(i for i in range(start, len(lines)) if lines[i].strip() == "- |")
body = []
indent = None
for l in lines[block + 1:]:
    if l.strip() == "":
        body.append("")
        continue
    cur = len(l) - len(l.lstrip(" "))
    if indent is None:
        indent = cur
    if cur < indent:
        break
    body.append(l[indent:])
open(out_path, "w", encoding="utf-8").write("\n".join(body) + "\n")
PY
}

extract_restore_py "$T/verify_restore.py"

# 1. Live backup with a concurrent writer and before-database/. WAL, as Headscale uses, is the harder case; factory.db has
# a rollback journal.
V1="$T/case1/vols"
S1="$T/case1/state"
R1="$T/case1/repo"
make_base_volumes "$V1"
mkdir -p "$V1/dispatcher-state/before-database"
printf '{"moved_to":"factory.db"}\n' >"$V1/dispatcher-state/dispatcher.json"
printf '{"Items":{},"Days":{}}\n' >"$V1/dispatcher-state/before-database/dispatcher.json"
printf '{"version":1}\n' >"$V1/dispatcher-state/before-database/projects.json"
python3 - "$V1/dispatcher-state/factory.db" <<'PY'
import sqlite3, sys
conn = sqlite3.connect(sys.argv[1])
conn.execute("PRAGMA journal_mode=WAL")
conn.execute("PRAGMA synchronous=FULL")
conn.execute("CREATE TABLE meta (name TEXT PRIMARY KEY, value TEXT NOT NULL) STRICT")
conn.execute("INSERT INTO meta VALUES ('imported', '{}')")
conn.execute("CREATE TABLE ticks (id INTEGER PRIMARY KEY AUTOINCREMENT, v TEXT NOT NULL) STRICT")
conn.commit()
conn.close()
PY

# Writer keeps WAL active and commits rows while aitown-bright-backup runs.
python3 - "$V1/dispatcher-state/factory.db" <<'PY' &
import sqlite3, sys, time
conn = sqlite3.connect(sys.argv[1], timeout=30)
conn.execute("PRAGMA journal_mode=WAL")
conn.execute("PRAGMA synchronous=FULL")
for i in range(1, 201):
    conn.execute("INSERT INTO ticks (v) VALUES (?)", (f"row-{i}",))
    conn.commit()
    time.sleep(0.005)
conn.close()
PY
writer=$!
sleep 0.05
run_backup "$V1" "$S1" "$R1" >/dev/null
wait "$writer"

snap_ds="$R1/snap/staging/volumes/dispatcher-state"
grep -q 'aitown_backup_last_run_success{backup="bright"} 1' "$S1/textfile/aitown_backup_bright.prom"
grep -q 'aitown_backup_staged_databases{backup="bright"} 2' "$S1/textfile/aitown_backup_bright.prom"
[[ -f "$snap_ds/factory.db" ]]
[[ -f "$snap_ds/dispatcher.json" ]]
[[ -f "$snap_ds/before-database/dispatcher.json" ]]
[[ -f "$snap_ds/before-database/projects.json" ]]
[[ ! -e "$snap_ds/factory.db-wal" && ! -e "$snap_ds/factory.db-shm" && ! -e "$snap_ds/factory.db-journal" ]]
[[ "$(sqlite3 "file:$snap_ds/factory.db?mode=ro&immutable=1" "PRAGMA integrity_check;")" == "ok" ]]
[[ "$(sqlite3 "file:$snap_ds/factory.db?mode=ro&immutable=1" "SELECT 1 FROM meta WHERE name='imported';")" == "1" ]]
rows=$(sqlite3 "file:$snap_ds/factory.db?mode=ro&immutable=1" "SELECT count(*) FROM ticks;")
[[ "$rows" -ge 1 ]]
echo "ok: live WAL backup with concurrent writer produced healthy factory.db ($rows rows), before-database/, and no wal/shm"

# 2. Restore drill and restore.yml verifier pass on the database snapshot without leaving wal/shm.
run_drill "$S1" "$R1" 1 >/dev/null
restored_ds="$S1/restore-drill/staging/volumes/dispatcher-state"
[[ -f "$restored_ds/factory.db" ]]
[[ ! -e "$restored_ds/factory.db-wal" && ! -e "$restored_ds/factory.db-shm" ]]
grep -q 'aitown_backup_drill_last_success_timestamp_seconds{backup="bright"}' "$S1/textfile/aitown_backup_drill_bright.prom"
python3 -I "$T/verify_restore.py" "$S1/restore-drill" "$S1/restore-drill/staging" >/dev/null
[[ ! -e "$restored_ds/factory.db-wal" && ! -e "$restored_ds/factory.db-shm" ]]
echo "ok: restore drill and restore.yml verifier accepted moved factory.db without creating wal/shm"

# 3. Pre-database snapshot (old JSON files, no factory.db) stays accepted.
V2="$T/case2/vols"
S2="$T/case2/state"
R2="$T/case2/repo"
make_base_volumes "$V2"
printf '{"Items":{},"Days":{}}\n' >"$V2/dispatcher-state/dispatcher.json"
printf '{"version":1,"imported":true,"projects":[]}\n' >"$V2/dispatcher-state/projects.json"
run_backup "$V2" "$S2" "$R2" >/dev/null
run_drill "$S2" "$R2" 1 >/dev/null
python3 -I "$T/verify_restore.py" "$S2/restore-drill" "$S2/restore-drill/staging" >/dev/null
echo "ok: pre-database JSON snapshot accepted by restore drill and restore.yml verifier"

# 4. Moved notice with missing factory.db fails with a clear message.
R3="$T/case3/repo"
S3="$T/case3/state"
mkdir -p "$S3" "$R3"
cp -a "$R1/snap" "$R3/snap"
touch "$R3/.inited"
rm -f "$R3/snap/staging/volumes/dispatcher-state/factory.db"
expect_drill_fail "missing factory.db" "$S3" "$R3" "factory.db is missing or empty"
if python3 -I "$T/verify_restore.py" "$R3/snap" "$R3/snap/staging" >/dev/null 2>&1; then
  echo "FAIL (restore.yml): accepted missing factory.db" >&2
  exit 1
fi
echo "ok: restore.yml verifier rejected missing factory.db"

# 5. Moved notice with damaged factory.db fails integrity check.
R4="$T/case4/repo"
S4="$T/case4/state"
mkdir -p "$S4" "$R4"
cp -a "$R1/snap" "$R4/snap"
touch "$R4/.inited"
dd if=/dev/urandom of="$R4/snap/staging/volumes/dispatcher-state/factory.db" bs=1 count=4096 seek=100 conv=notrunc status=none
expect_drill_fail "damaged factory.db" "$S4" "$R4" "integrity check"
if python3 -I "$T/verify_restore.py" "$R4/snap" "$R4/snap/staging" >/dev/null 2>&1; then
  echo "FAIL (restore.yml): accepted damaged factory.db" >&2
  exit 1
fi
echo "ok: restore.yml verifier rejected damaged factory.db"

# 6. Moved notice with healthy SQLite file missing meta table or imported row fails.
R5="$T/case5/repo"
S5="$T/case5/state"
mkdir -p "$S5" "$R5"
cp -a "$R1/snap" "$R5/snap"
touch "$R5/.inited"
rm -f "$R5/snap/staging/volumes/dispatcher-state/factory.db"
sqlite3 "$R5/snap/staging/volumes/dispatcher-state/factory.db" "CREATE TABLE other (id INTEGER PRIMARY KEY);"
expect_drill_fail "factory.db without meta table" "$S5" "$R5" "meta.imported"
if python3 -I "$T/verify_restore.py" "$R5/snap" "$R5/snap/staging" >/dev/null 2>&1; then
  echo "FAIL (restore.yml): accepted factory.db without meta table" >&2
  exit 1
fi
sqlite3 "$R5/snap/staging/volumes/dispatcher-state/factory.db" "CREATE TABLE meta (name TEXT PRIMARY KEY, value TEXT NOT NULL) STRICT; INSERT INTO meta VALUES ('other', '{}');"
expect_drill_fail "factory.db without meta.imported row" "$S5" "$R5" "meta.imported"
if python3 -I "$T/verify_restore.py" "$R5/snap" "$R5/snap/staging" >/dev/null 2>&1; then
  echo "FAIL (restore.yml): accepted factory.db without meta.imported row" >&2
  exit 1
fi
echo "ok: restore.yml verifier rejected factory.db missing meta.imported"

echo "PASS: all Bright backup and restore drill checks succeeded"
