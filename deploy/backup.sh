#!/usr/bin/env bash
# Daily PostgreSQL backup for the ai-api-hub compose stack (design section 7:
# cron 每日 pg_dump 保留 7 天到对象存储).
#
# Usage (host cron, e.g. 03:30 every day):
#   30 3 * * * cd /opt/ai-api-hub && deploy/backup.sh >> /var/log/ai-api-hub-backup.log 2>&1
#
# Behaviour:
#   1. pg_dump -Fc (custom format, gzip-like, pg_restore-able) from the running
#      postgres container, never exposing the port to the network.
#   2. Keeps BACKUP_KEEP_DAYS days of local dumps, older files pruned.
#   3. Optional off-host upload: set BACKUP_UPLOAD_CMD to a command that takes
#      the dump path, e.g. ossutil cp -f {} oss://bucket/ai-api-hub/  ({} is
#      replaced by the file path), or an rclone copy line. Unset = local only.
#
# Environment overrides (read from deploy/.env when present):
#   POSTGRES_USER / POSTGRES_DB  — target database
#   BACKUP_DIR                   — dump directory (default deploy/backups)
#   BACKUP_KEEP_DAYS             — retention (default 7)
#   BACKUP_UPLOAD_CMD            — optional upload command with {} placeholder
set -euo pipefail

cd "$(dirname "$0")/.."   # repo root, so compose file and .env resolve

# Load deploy/.env without overriding variables already exported by cron.
if [ -f deploy/.env ]; then
  set -a; . ./deploy/.env; set +a
fi

POSTGRES_USER="${POSTGRES_USER:-ai_api_hub}"
POSTGRES_DB="${POSTGRES_DB:-ai_api_hub}"
BACKUP_DIR="${BACKUP_DIR:-deploy/backups}"
BACKUP_KEEP_DAYS="${BACKUP_KEEP_DAYS:-7}"

STAMP="$(date +%Y%m%d-%H%M%S)"
OUT="$BACKUP_DIR/$POSTGRES_DB-$STAMP.dump"

mkdir -p "$BACKUP_DIR"

echo "[$(date -Is)] backup start: db=$POSTGRES_DB user=$POSTGRES_USER -> $OUT"

# -T postgres: never dump the postgres superuser role; the container role is
# created by the image's init scripts and must not be in the dump.
docker compose -f deploy/docker-compose.yml exec -T postgres \
  pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc -T postgres > "$OUT"

SIZE="$(du -h "$OUT" | cut -f1)"
echo "[$(date -Is)] dump written: $OUT ($SIZE)"

# Empty dump (failed pg_dump with set -e would abort, but a 0-byte file from a
# restarted container would pass silently) is a hard error: never prune a good
# backup while a broken one is the only replacement.
if [ ! -s "$OUT" ]; then
  echo "[$(date -Is)] ERROR: $OUT is empty, aborting" >&2
  exit 1
fi

# Optional off-host upload ({} -> dump path).
if [ -n "${BACKUP_UPLOAD_CMD:-}" ]; then
  echo "[$(date -Is)] uploading $OUT"
  # shellcheck disable=SC2016  — the {} placeholder is expanded by the command, not us
  echo "${BACKUP_UPLOAD_CMD//\{\}/$OUT}" | bash
  echo "[$(date -Is)] upload done"
fi

# Retention: prune dumps older than BACKUP_KEEP_DAYS, oldest first, and never
# touch anything outside $BACKUP_DIR/*.dump.
find "$BACKUP_DIR" -name '*.dump' -type f -mtime +"$((BACKUP_KEEP_DAYS - 1))" \
  -print -delete | sed 's/^/pruned: /'

echo "[$(date -Is)] backup done"
