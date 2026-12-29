#!/usr/bin/env bash
# Backup -> delete -> restore proof with a local restic repository and throwaway containers/volumes.
set -euo pipefail
ID="${TEST_ID:-pnbk$$}"
NODE=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
T=$(mktemp -d "/tmp/aitown-$ID.XXXXXX")
BB=docker.io/library/busybox:1.37.0-musl@sha256:ab3c17bffe320906cb217e1ef8d840a2c188a4a133b53216f6f10acb6360981d
PG=docker.io/library/postgres:17-alpine@sha256:84962f84a57fd2e6333de040999ad81cb6497e10bbf428579955fec06c5db325
cleanup() {
  docker rm -f "$ID-db" >/dev/null 2>&1 || true
  docker volume rm "$ID-files" >/dev/null 2>&1 || true
  # restic writes the repository and restore as root: delete from inside a container.
  docker run --rm -v "$T:/t" "$BB" sh -c 'rm -rf /t/repo /t/restore' || true
  rm -rf -- "$T"
}
trap cleanup EXIT

mkdir -p "$T/repo" "$T/restore"
# restic runs as root without DAC_OVERRIDE, so the local test repository must be writable by "others" (prod uses S3).
chmod 0777 "$T/repo" "$T/restore"
printf 'RESTIC_REPOSITORY=/repo\nRESTIC_PASSWORD=test-only\n' >"$T/restic.env"
docker volume create --label aitown.backup=true "$ID-files" >/dev/null
docker run --rm -v "$ID-files:/d" "$BB" sh -c 'echo upload-42 > /d/file && chown -R 1234:1234 /d'
docker run -d --name "$ID-db" --network none -e POSTGRES_PASSWORD=test-only \
  --label com.docker.compose.project="$ID-app" --label com.docker.compose.service=db \
  --label aitown.backup.dump="pg_dumpall -U postgres" "$PG" >/dev/null
for _ in $(seq 60); do docker exec "$ID-db" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1 && break; sleep 1; done
docker exec "$ID-db" psql -U postgres -qc "create table proof(v int); insert into proof values (42)"

run() {
  RESTIC_ENV_FILE="$T/restic.env" STAGING_DIR="$T/staging" TEXTFILE_DIR="$T/textfile" STACK_PREFIX="$ID" \
    RESTIC_DOCKER_ARGS="-v $T/repo:/repo --network none" "$NODE/backup/aitown-products-backup"
}
run >"$T/log" 2>&1 || { cat "$T/log"; exit 1; }
run >"$T/log" 2>&1 || { cat "$T/log"; exit 1; }
grep -q 'last_run_success{backup="products"} 1' "$T/textfile/aitown_backup_products.prom"
docker volume rm "$ID-files" >/dev/null
docker run --rm --network none --env-file "$T/restic.env" -v "$T/repo:/repo" -v "$T/restore:/restore" \
  "$(sed -n 's/^RESTIC_IMAGE=//p' "$NODE/backup/aitown-products-backup")" restore latest --target /restore >/dev/null
docker run --rm -v "$T/restore:/r:ro" "$BB" sh -c \
  "grep -qx upload-42 /r/backup/volumes/$ID-files/file && test \$(stat -c %u /r/backup/volumes/$ID-files/file) = 1234 &&
   grep -q '^CREATE TABLE public.proof' /r/backup/dumps/${ID}-app_db.dump && grep -qx 42 /r/backup/dumps/${ID}-app_db.dump"
echo "PASS: volume file (with ownership) and database dump restored; staging empty: $(find "$T/staging" -type f | wc -l) files"
