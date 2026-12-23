#!/usr/bin/env bash
set -euo pipefail

if [[ -f /etc/default/piphotos ]]; then
  set -a
  # shellcheck disable=SC1091
  source /etc/default/piphotos
  set +a
fi

STATE_DIR="${PIPHOTOS_STATE:-/var/lib/piphotos/state}"
STATUS_FILE="${STATE_DIR}/drive-power.json"
INTERVAL="${PIPHOTOS_DRIVE_POLL_SEC:-5}"

DRIVES=()
SRC_MOUNT="${PIPHOTOS_SOURCE_MOUNT:-/mnt/nas_disk1}"
if [[ -n "${SRC_MOUNT}" ]]; then
  DRIVES+=("${SRC_MOUNT}")
fi
if [[ -n "${PIPHOTOS_BACKUP_MOUNT:-}" && "${PIPHOTOS_BACKUP_MOUNT}" != "${SRC_MOUNT}" ]]; then
  DRIVES+=("${PIPHOTOS_BACKUP_MOUNT}")
fi

mkdir -p "${STATE_DIR}"

resolve_disk() {
  local mount="$1"
  if ! mountpoint -q "${mount}"; then
    return 1
  fi
  local src pk
  src="$(findmnt -n -o SOURCE --target "${mount}" 2>/dev/null || true)"
  if [[ -z "${src}" ]]; then
    return 1
  fi
  pk="$(lsblk -no PKNAME "${src}" 2>/dev/null | head -n1 || true)"
  if [[ -n "${pk}" && -b "/dev/${pk}" ]]; then
    printf '/dev/%s' "${pk}"
    return 0
  fi
  if [[ -b "${src}" ]]; then
    printf '%s' "${src}"
    return 0
  fi
  return 1
}

check_state() {
  local dev="$1"
  local rc=0
  smartctl -n standby "${dev}" >/dev/null 2>&1 || rc=$?
  # smartctl bitmask: bit 1 (value 2) indicates low-power / STANDBY mode.
  if (( (rc & 2) != 0 )); then
    printf 'sleeping'
  elif (( rc == 0 )); then
    printf 'awake'
  else
    printf 'awake'
  fi
}

write_status() {
  local tmp
  tmp="$(mktemp "${STATE_DIR}/.drive-power.XXXXXX")"
  printf '%s\n' "$1" > "${tmp}"
  chmod 0644 "${tmp}"
  chown piphotos:piphotos "${tmp}" 2>/dev/null || true
  mv -f "${tmp}" "${STATUS_FILE}"
}

while true; do
  ts="$(date -u +"%Y-%m-%dT%H:%M:%SZ")"
  entries=""
  for mount in "${DRIVES[@]}"; do
    name="$(basename "${mount}")"
    if dev="$(resolve_disk "${mount}")"; then
      state="$(check_state "${dev}")"
    else
      state="offline"
    fi
    item="{\"name\":\"${name}\",\"state\":\"${state}\"}"
    if [[ -n "${entries}" ]]; then
      entries="${entries},${item}"
    else
      entries="${item}"
    fi
  done
  write_status "{\"updatedAt\":\"${ts}\",\"drives\":[${entries}]}"
  sleep "${INTERVAL}"
done
