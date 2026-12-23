#!/usr/bin/env bash
set -euo pipefail

if [[ -f /etc/default/piphotos ]]; then
  set -a
  # shellcheck disable=SC1091
  source /etc/default/piphotos
  set +a
fi

SRC_MOUNT="${PIPHOTOS_SOURCE_MOUNT:-/mnt/nas_disk1}"
DST_MOUNT="${PIPHOTOS_BACKUP_MOUNT:-/mnt/nas_disk2}"
STATE_DIR="${PIPHOTOS_STATE:-/var/lib/piphotos/state}"
MAX_DELETE="${PIPHOTOS_MIRROR_MAX_DELETE:-500}"
STATUS_FILE="${STATE_DIR}/mirror-status.json"
LOCK_FILE="/run/lock/piphotos-mirror.lock"

exec 9>"${LOCK_FILE}"
if ! flock -n 9; then
  echo "piphotos-mirror: another run is already in progress" >&2
  exit 0
fi

mkdir -p "${STATE_DIR}"

json_escape() {
  local s="${1//\\/\\\\}"
  s="${s//\"/\\\"}"
  s="${s//$'\n'/ }"
  s="${s//$'\r'/ }"
  printf '%s' "${s}"
}

write_status() {
  local tmp
  tmp="$(mktemp "${STATE_DIR}/.mirror-status.XXXXXX")"
  printf '%s\n' "$1" > "${tmp}"
  chmod 0644 "${tmp}"
  chown piphotos:piphotos "${tmp}" 2>/dev/null || true
  mv -f "${tmp}" "${STATUS_FILE}"
}

now_iso() {
  date -u +"%Y-%m-%dT%H:%M:%SZ"
}

started_at="$(now_iso)"
started_epoch="$(date +%s)"

if ! mountpoint -q "${SRC_MOUNT}"; then
  msg="source drive not mounted (${SRC_MOUNT})"
  echo "piphotos-mirror: ${msg}" >&2
  write_status "{\"status\":\"failed\",\"startedAt\":\"${started_at}\",\"completedAt\":\"$(now_iso)\",\"error\":\"$(json_escape "${msg}")\"}"
  exit 1
fi

if ! mountpoint -q "${DST_MOUNT}"; then
  msg="backup drive not mounted (${DST_MOUNT})"
  echo "piphotos-mirror: ${msg}" >&2
  write_status "{\"status\":\"failed\",\"startedAt\":\"${started_at}\",\"completedAt\":\"$(now_iso)\",\"error\":\"$(json_escape "${msg}")\"}"
  exit 1
fi

write_status "{\"status\":\"running\",\"startedAt\":\"${started_at}\"}"

total_files=0
total_bytes=0

run_rsync() {
  local src="$1"
  local dst="$2"
  mkdir -p "${dst}"
  local out rc=0
  out="$(LC_ALL=C rsync -aH --numeric-ids --delete-delay --max-delete="${MAX_DELETE}" --stats "${src}" "${dst}" 2>&1)" || rc=$?
  echo "${out}"
  if [[ "${rc}" -ne 0 ]]; then
    local err_msg="rsync exited with status ${rc}"
    if [[ "${rc}" -eq 25 ]]; then
      err_msg="max-delete safety limit (${MAX_DELETE}) reached"
    fi
    local dur=$(( $(date +%s) - started_epoch ))
    write_status "{\"status\":\"failed\",\"startedAt\":\"${started_at}\",\"completedAt\":\"$(now_iso)\",\"filesTransferred\":${total_files},\"bytesTransferred\":${total_bytes},\"durationSec\":${dur},\"error\":\"$(json_escape "${err_msg}")\"}"
    exit "${rc}"
  fi

  local f b
  f="$(printf '%s\n' "${out}" | awk -F': ' '/^Number of regular files transferred:/ {gsub(/[^0-9]/,"",$2); print $2}' | tail -n1)"
  b="$(printf '%s\n' "${out}" | awk -F': ' '/^Total transferred file size:/ {gsub(/,/,"",$2); sub(/ .*/,"",$2); print $2}' | tail -n1)"
  total_files=$(( total_files + ${f:-0} ))
  total_bytes=$(( total_bytes + ${b:-0} ))
}

if [[ -d "${SRC_MOUNT}/photos" ]]; then
  run_rsync "${SRC_MOUNT}/photos/" "${DST_MOUNT}/photos/"
fi

if [[ -d "${SRC_MOUNT}/piphotos-backup" ]]; then
  run_rsync "${SRC_MOUNT}/piphotos-backup/" "${DST_MOUNT}/piphotos-backup/"
fi

dur=$(( $(date +%s) - started_epoch ))
write_status "{\"status\":\"ok\",\"startedAt\":\"${started_at}\",\"completedAt\":\"$(now_iso)\",\"filesTransferred\":${total_files},\"bytesTransferred\":${total_bytes},\"durationSec\":${dur}}"
echo "piphotos-mirror: ok files=${total_files} bytes=${total_bytes} duration=${dur}s"
