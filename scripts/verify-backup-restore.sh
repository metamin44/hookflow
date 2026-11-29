#!/usr/bin/env bash
# HookFlow Local Logical Backup/Restore Verification Script (Phase 14 — Batch 6A)
#
# IMPORTANT SCOPE DISTINCTION:
# This script verifies LOGICAL PostgreSQL backup and restore via pg_dump/pg_restore
# (schema integrity, migration version, foreign-key constraints, row counts).
# It is NOT physical base-backup (pg_basebackup), WAL archiving, Point-in-Time
# Recovery (PITR), RPO/RTO validation, or multi-node HA failover proof (Batch 6B).
#
# Required environment variables (never sourced from .env automatically):
#   PGHOST, PGPORT, PGUSER, PGPASSWORD
#   SOURCE_DB   (migrated database containing data to back up)
#   TARGET_DB   (fresh empty database to restore into)

set -euo pipefail

for var in PGHOST PGPORT PGUSER PGPASSWORD SOURCE_DB TARGET_DB; do
  if [[ -z "${!var:-}" ]]; then
    echo "ERROR: ${var} is required" >&2
    exit 1
  fi
done

if [[ "${SOURCE_DB}" == "${TARGET_DB}" ]]; then
  echo "ERROR: SOURCE_DB and TARGET_DB must be distinct databases" >&2
  exit 1
fi

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT
DUMP_FILE="${TMP_DIR}/hookflow-logical.dump"

echo "[1/4] Dumping logical archive from ${SOURCE_DB}..."
pg_dump \
  --format=custom \
  --no-owner \
  --no-privileges \
  --file="${DUMP_FILE}" \
  --dbname="${SOURCE_DB}"

echo "[2/4] Restoring logical archive into ${TARGET_DB}..."
pg_restore \
  --exit-on-error \
  --no-owner \
  --no-privileges \
  --dbname="${TARGET_DB}" \
  "${DUMP_FILE}"

echo "[3/4] Verifying schema_migrations state..."
SRC_MIG="$(psql -v ON_ERROR_STOP=1 -tA -d "${SOURCE_DB}" -c "SELECT version || ':' || dirty FROM schema_migrations;")"
DST_MIG="$(psql -v ON_ERROR_STOP=1 -tA -d "${TARGET_DB}" -c "SELECT version || ':' || dirty FROM schema_migrations;")"
if [[ "${SRC_MIG}" != "${DST_MIG}" ]]; then
  echo "ERROR: schema_migrations mismatch: source=${SRC_MIG} target=${DST_MIG}" >&2
  exit 1
fi
echo "  schema_migrations match: ${DST_MIG}"

echo "[4/4] Verifying all public table row counts and foreign-key validity..."
mapfile -t TABLES < <(psql -v ON_ERROR_STOP=1 -tA -d "${SOURCE_DB}" -c "SELECT tablename FROM pg_tables WHERE schemaname = 'public' ORDER BY tablename;")
if [[ "${#TABLES[@]}" -lt 10 ]]; then
  echo "ERROR: expected at least 10 public tables, found ${#TABLES[@]}" >&2
  exit 1
fi

for tbl in "${TABLES[@]}"; do
  SRC_CNT="$(psql -v ON_ERROR_STOP=1 -tA -d "${SOURCE_DB}" -c "SELECT count(*) FROM \"${tbl}\";")"
  DST_CNT="$(psql -v ON_ERROR_STOP=1 -tA -d "${TARGET_DB}" -c "SELECT count(*) FROM \"${tbl}\";")"
  if [[ "${SRC_CNT}" != "${DST_CNT}" ]]; then
    echo "ERROR: row count mismatch on ${tbl}: source=${SRC_CNT} target=${DST_CNT}" >&2
    exit 1
  fi
  echo "  ${tbl}: ${DST_CNT} rows"
done

INVALID_FK="$(psql -v ON_ERROR_STOP=1 -tA -d "${TARGET_DB}" -c "SELECT count(*) FROM pg_constraint WHERE contype = 'f' AND NOT convalidated;")"
if [[ "${INVALID_FK}" != "0" ]]; then
  echo "ERROR: found ${INVALID_FK} unvalidated foreign-key constraints in ${TARGET_DB}" >&2
  exit 1
fi

echo "LOGICAL_BACKUP_RESTORE_VERIFIED_OK (logical pg_dump/pg_restore only; NOT WAL/PITR/HA)"
