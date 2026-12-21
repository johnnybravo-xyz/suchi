#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Exercise a stopped-directory restore of document bytes and sealed credentials.
# Requires a built SUCHI_BIN, curl, jq, and sqlite3. All state stays under the
# system temporary directory.
set -euo pipefail

# Do not inherit a real credential key, API key, proxy, or integration.
if [[ "${1:-}" != --isolated ]]; then
    exec env -i PATH="$PATH" TMPDIR="${TMPDIR:-/tmp}" SUCHI_BIN="${SUCHI_BIN:-}" \
        SUCHI_PORT="${SUCHI_PORT:-${PORT:-8765}}" bash "$0" --isolated
fi

# shellcheck source=hack/bench/lib.sh
source "$(dirname "$0")/bench/lib.sh"
WORK_DIR="$(mktemp -d "$BENCH_TMPDIR/suchi-restore.XXXXXX")"
BENCH_TMPDIR="$WORK_DIR"
cleanup() {
    bench_teardown
    rm -rf -- "$WORK_DIR"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
# Bypass config file discovery, including any checkout-local suchi.toml.
export HOME="$WORK_DIR" TMPDIR="$WORK_DIR" SUCHI_CONFIG="$WORK_DIR/config.toml"
: > "$SUCHI_CONFIG"
export BACKUP_INTERVAL=1s BACKUP_KEEP=1
bench_boot_suchi
bench_bootstrap_admin
BASE="http://127.0.0.1:$SUCHI_PORT"

# Store a synthetic key through the real settings API. No model or endpoint
# is configured, and classification stays disabled throughout the drill.
curl -fsS "$BASE/api/admin/settings/llm" --cookie "$ADMIN_COOKIES" \
    -H "Origin: $BASE" -H 'Sec-Fetch-Site: same-origin' -H 'Content-Type: application/json' \
    -d '{"enabled":false,"api_key":"restore-drill-only"}' \
    | jq -e '.saved and .active == false' >/dev/null

printf '%s\n' 'RESTOREMARKER verifies original bytes and searchable archive content.' > "$DATA_DIR/restore.txt"
DOC_ID="$(curl -fsS "$BASE/api/documents/" \
    -H "Authorization: Token $ADMIN_TOKEN" \
    -F "document=@$DATA_DIR/restore.txt" | jq -er '.id')"
bench_wait_job_done "$DOC_ID" 30

# Preserve the database-only snapshot check alongside the full archive drill.
for ((attempt = 0; attempt < 30; attempt++)); do
    snapshots=("$DATA_DIR"/backups/suchi-*.db)
    SNAPSHOT="${snapshots[0]}"
    if [ -f "$SNAPSHOT" ] && [ "$(sqlite3 "$SNAPSHOT" "SELECT count(*) FROM documents WHERE id=$DOC_ID AND content LIKE '%RESTOREMARKER%'")" = 1 ]; then
        break
    fi
    sleep 0.25
done
kill -TERM "$SUCHI_PID"
wait "$SUCHI_PID"
SUCHI_PID=""
snapshots=("$DATA_DIR"/backups/suchi-*.db)
SNAPSHOT="${snapshots[0]}"
test "$(sqlite3 "$SNAPSHOT" 'PRAGMA integrity_check')" = ok
test "$(sqlite3 "$SNAPSHOT" "SELECT count(*) FROM documents WHERE id=$DOC_ID AND content LIKE '%RESTOREMARKER%'")" = 1
test "$(sqlite3 "$SNAPSHOT" 'PRAGMA user_version')" = "$(sqlite3 "$DATA_DIR/suchi.db" 'PRAGMA user_version')"
test "$(sqlite3 "$SNAPSHOT" "SELECT count(*) FROM settings WHERE key='llm.api_key_sealed'
    AND length(json_extract(value_json, '$.ciphertext')) > 0 AND instr(value_json, 'restore-drill-only') = 0")" = 1

SOURCE_DIR="$DATA_DIR"
export PUBLIC_URL="$BASE"
# Exercise both recovery paths: a stopped-directory copy as the source,
# then a full dump with an interrupted clone and a normal restore.
DATA_DIR="$WORK_DIR/suchi-copy"
cp -a "$SOURCE_DIR" "$DATA_DIR"
mkdir "$WORK_DIR/dumps"
DUMP="$WORK_DIR/dumps/full"
"$SUCHI_BIN" backup create --out "$WORK_DIR/dumps/older"
"$SUCHI_BIN" backup create --out "$DUMP"
"$SUCHI_BIN" backup verify --from "$DUMP"
"$SUCHI_BIN" backup test-restore --from "$DUMP" --scratch "$WORK_DIR"
"$SUCHI_BIN" backup prune --older-than 7d
"$SUCHI_BIN" backup prune --dir "$WORK_DIR/dumps" --older-than 1ns
test -s "$WORK_DIR/dumps/older/manifest.json"
"$SUCHI_BIN" backup prune --dir "$WORK_DIR/dumps" --older-than 1ns --apply
test ! -e "$WORK_DIR/dumps/older"
test -s "$DUMP/manifest.json"
hash="$(sqlite3 "$SOURCE_DIR/suchi.db" "SELECT original_blob FROM documents WHERE id=$DOC_ID")"
mv "$DUMP/blobs/$hash" "$WORK_DIR/held"
if "$SUCHI_BIN" restore --clone --from "$DUMP" --to "$WORK_DIR/clone"; then
    echo 'restore accepted an incomplete dump' >&2
    exit 1
fi
test ! -e "$WORK_DIR/clone"
mv "$WORK_DIR/held" "$DUMP/blobs/$hash"
"$SUCHI_BIN" restore --clone --resume --from "$DUMP" --to "$WORK_DIR/clone"
DATA_DIR="$WORK_DIR/clone" "$SUCHI_BIN" doctor --verify-restore
DATA_DIR="$WORK_DIR/suchi-restored"
"$SUCHI_BIN" restore --from "$DUMP" --to "$DATA_DIR"
"$SUCHI_BIN" doctor --verify-restore
cmp "$SOURCE_DIR/.decrypt-key" "$DATA_DIR/.decrypt-key"
test "$(sqlite3 "$DATA_DIR/suchi.db" 'PRAGMA integrity_check')" = ok
test -z "$(sqlite3 "$DATA_DIR/suchi.db" 'PRAGMA foreign_key_check')"
SUCHI_LOG="$DATA_DIR/suchi.log"
# The client cookie jar lives outside Suchi's managed archive.
bench_start_suchi
for ((attempt = 0; attempt < 60; attempt++)); do
    if curl -fsS "$BASE/readyz" >/dev/null 2>&1; then break; fi
    if ! kill -0 "$SUCHI_PID" 2>/dev/null; then break; fi
    sleep 0.25
done
curl -fsS "$BASE/readyz" >/dev/null
# This masked status resolves and opens the persisted secret with the
# restored key. A missing, empty or unauthentic ciphertext must fail here.
curl -fsS "$BASE/api/admin/settings/llm" --cookie "$ADMIN_COOKIES" \
    | jq -e '.has_api_key == true and .enabled == false and .active == false' >/dev/null
curl -fsS "$BASE/api/documents/$DOC_ID" \
    -H "Authorization: Token $ADMIN_TOKEN" | jq -e '.content | contains("RESTOREMARKER")' >/dev/null
curl -fsS "$BASE/download/$DOC_ID?raw=1" \
    --cookie "$ADMIN_COOKIES" -o "$DATA_DIR/download.txt"
cmp "$SOURCE_DIR/restore.txt" "$DATA_DIR/download.txt"
curl -fsS "$BASE/api/search/?q=RESTOREMARKER" \
    -H "Authorization: Token $ADMIN_TOKEN" | jq -e --argjson id "$DOC_ID" '.results | any(.id == $id)' >/dev/null
echo 'restore: snapshot integrity, archive integrity, sealed credential recovery, original download, and search passed'
