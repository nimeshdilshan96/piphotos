#!/usr/bin/env bash
set -euo pipefail

# PiPhotos interactive & non-interactive installer.
# - Detects Pi architecture (arm64 / armv7)
# - Verifies source readability, path separation, free disk space, and SHA-256
# - Never formats drives or changes ownership/contents of original photos
# - Preserves existing custom keys in /etc/default/piphotos on repeat runs

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

REPO="nimeshdilshan96/piphotos"
VERSION="latest"
ROOT_PREFIX=""
BINARY_PATH=""
CHECKSUMS_PATH=""
SERVICE_PATH=""
NON_INTERACTIVE=0
DRY_RUN=0
NO_SYSTEMD=0

PHOTOS_DIR=""
CACHE_DIR=""
STATE_DIR=""
BACKUP_DIR=""
TIME_ZONE=""
ADDR=""
ENABLE_PROCESSING=""
ENABLE_MAP=""
ENABLE_BACKFILL=""

MIN_STATE_MB="${PIPHOTOS_MIN_STATE_MB:-200}"
MIN_CACHE_MB="${PIPHOTOS_MIN_CACHE_MB:-500}"

TMP_DIR=""
cleanup() {
  if [[ -n "$TMP_DIR" && -d "$TMP_DIR" ]]; then
    rm -rf "$TMP_DIR"
  fi
}
trap cleanup EXIT

usage() {
  cat <<'EOF'
Usage: deploy/install.sh [options]

Options:
  --non-interactive       Do not prompt; use flags/defaults/existing config
  --dry-run               Validate and print planned changes without modifying disk
  --root <dir>            Install prefix for isolated testing (default: /)
  --binary <path>         Install from a local binary instead of downloading
  --checksums <path>      Verify binary SHA-256 against this SHA256SUMS file
  --service <path>        Path to piphotos.service template
  --version <tag|latest>  Release version to download (default: latest)
  --repo <owner/repo>     GitHub repository for releases (default: nimeshdilshan96/piphotos)
  --photos <dir>          Existing photo library directory (read-only allowed)
  --cache <dir>           Thumbnail cache directory (regenerable)
  --state <dir>           Private SQLite state directory (mode 0700)
  --backup <dir>          Optional external directory for nightly state backups
  --timezone <tz>         IANA time zone for overnight processing (e.g. Europe/Oslo)
  --addr <addr>           HTTP listen address (default: :8080)
  --processing            Enable durable background processing
  --no-processing         Disable durable background processing
  --map                   Enable public city/country map sharing
  --no-map                Disable public city/country map sharing
  --backfill              Run an initial backfill immediately once
  --no-backfill           Do not run an immediate initial backfill
  --no-systemd            Skip user creation and systemctl commands
  --help                  Show this help and exit
EOF
}

die() {
  echo "error: $*" >&2
  exit 1
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --non-interactive) NON_INTERACTIVE=1 ;;
    --dry-run) DRY_RUN=1 ;;
    --no-systemd) NO_SYSTEMD=1 ;;
    --root) shift; [[ $# -gt 0 ]] || die "--root requires a value"; ROOT_PREFIX="$1" ;;
    --binary) shift; [[ $# -gt 0 ]] || die "--binary requires a value"; BINARY_PATH="$1" ;;
    --checksums) shift; [[ $# -gt 0 ]] || die "--checksums requires a value"; CHECKSUMS_PATH="$1" ;;
    --service) shift; [[ $# -gt 0 ]] || die "--service requires a value"; SERVICE_PATH="$1" ;;
    --version) shift; [[ $# -gt 0 ]] || die "--version requires a value"; VERSION="$1" ;;
    --repo) shift; [[ $# -gt 0 ]] || die "--repo requires a value"; REPO="$1" ;;
    --photos) shift; [[ $# -gt 0 ]] || die "--photos requires a value"; PHOTOS_DIR="$1" ;;
    --cache) shift; [[ $# -gt 0 ]] || die "--cache requires a value"; CACHE_DIR="$1" ;;
    --state) shift; [[ $# -gt 0 ]] || die "--state requires a value"; STATE_DIR="$1" ;;
    --backup) shift; [[ $# -gt 0 ]] || die "--backup requires a value"; BACKUP_DIR="$1" ;;
    --timezone) shift; [[ $# -gt 0 ]] || die "--timezone requires a value"; TIME_ZONE="$1" ;;
    --addr) shift; [[ $# -gt 0 ]] || die "--addr requires a value"; ADDR="$1" ;;
    --processing) ENABLE_PROCESSING="true" ;;
    --no-processing) ENABLE_PROCESSING="false" ;;
    --map) ENABLE_MAP="true" ;;
    --no-map) ENABLE_MAP="false" ;;
    --backfill) ENABLE_BACKFILL="true" ;;
    --no-backfill) ENABLE_BACKFILL="false" ;;
    --help|-h) usage; exit 0 ;;
    *) die "unknown option: $1 (try --help)" ;;
  esac
  shift
done

# Normalize root prefix (empty means real /).
ROOT_PREFIX="${ROOT_PREFIX%/}"
ENV_FILE="${ROOT_PREFIX}/etc/default/piphotos"
SERVICE_DEST="${ROOT_PREFIX}/etc/systemd/system/piphotos.service"
BIN_DEST="${ROOT_PREFIX}/usr/local/bin/piphotos"

detect_arch() {
  local raw="${PIPHOTOS_INSTALL_ARCH:-$(uname -m)}"
  case "$raw" in
    aarch64|arm64) echo "arm64" ;;
    armv7l|armv7|armhf|arm) echo "arm" ;;
    *)
      if [[ -n "$BINARY_PATH" ]]; then
        echo "$raw"
      else
        die "unsupported architecture '$raw' (expected arm64 or armv7; pass --binary to override)"
      fi
      ;;
  esac
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print tolower($1)}'
  else
    shasum -a 256 "$1" | awk '{print tolower($1)}'
  fi
}

verify_checksum() {
  local file="$1"
  local sums_file="$2"
  local expected_name="${3:-$(basename "$file")}"
  [[ -f "$sums_file" ]] || die "checksums file not found: $sums_file"
  local expected
  expected="$(awk -v name="$expected_name" '$2 == name || $2 == ("*" name) || $2 == ("./" name) { print tolower($1); exit }' "$sums_file")"
  if [[ -z "$expected" ]]; then
    expected="$(awk -v name="$(basename "$file")" '$2 == name || $2 == ("*" name) || $2 == ("./" name) { print tolower($1); exit }' "$sums_file")"
  fi
  [[ -n "$expected" ]] || die "no SHA-256 entry found for '$expected_name' in $sums_file"
  local actual
  actual="$(sha256_file "$file")"
  [[ "$actual" == "$expected" ]] || die "SHA-256 mismatch for '$file': expected $expected, got $actual"
  echo "Verified SHA-256 for $(basename "$file"): $actual"
}

existing_env_value() {
  local key="$1"
  if [[ -r "$ENV_FILE" ]]; then
    awk -F= -v k="$key" '$1 == k { sub(/^[^=]*=/, ""); val=$0 } END { print val }' "$ENV_FILE"
  fi
}

nearest_existing_dir() {
  local d="$1"
  while [[ ! -e "$d" && "$d" != "/" && "$d" != "." ]]; do
    d="$(dirname "$d")"
  done
  echo "$d"
}

free_mb_for() {
  local d
  d="$(nearest_existing_dir "$1")"
  df -kP "$d" | awk 'NR==2 { print int($4 / 1024) }'
}

abs_path() {
  local p="$1"
  if [[ "$p" == /* ]]; then
    echo "$p"
  else
    echo "$(pwd)/$p"
  fi
}

# Remove trailing slash (except root /).
trim_slash() {
  local p="$1"
  if [[ "$p" != "/" ]]; then
    p="${p%/}"
  fi
  echo "$p"
}

paths_overlap() {
  local a b
  a="$(trim_slash "$1")"
  b="$(trim_slash "$2")"
  [[ "$a" == "$b" || "$a" == "$b/"* || "$b" == "$a/"* ]]
}

detect_mount_root() {
  local p="$1"
  case "$p" in
    /mnt/*)
      local rest="${p#/mnt/}"
      echo "/mnt/${rest%%/*}"
      ;;
    /media/*)
      local rest="${p#/media/}"
      echo "/media/${rest%%/*}"
      ;;
    *)
      echo ""
      ;;
  esac
}

list_mounted_drives() {
  echo "Detected mounted storage:"
  df -hP | awk 'NR==1 || ($6 ~ /^\/mnt\// || $6 ~ /^\/media\// || $6 == "/") { print "  " $0 }'
  echo ""
}

prompt_default() {
  local prompt="$1"
  local default="$2"
  local reply=""
  if [[ -n "$default" ]]; then
    read -r -p "$prompt [$default]: " reply
    echo "${reply:-$default}"
  else
    read -r -p "$prompt: " reply
    echo "$reply"
  fi
}

prompt_bool() {
  local prompt="$1"
  local default="$2"
  local hint="[y/N]"
  [[ "$default" == "true" ]] && hint="[Y/n]"
  local reply=""
  read -r -p "$prompt $hint: " reply
  case "${reply}" in
    [Yy]|[Yy][Ee][Ss]) echo "true" ;;
    [Nn]|[Nn][Oo]) echo "false" ;;
    "") echo "$default" ;;
    *) echo "$default" ;;
  esac
}

ARCH="$(detect_arch)"
ASSET_NAME="piphotos-linux-${ARCH}"

# Load defaults from existing env file when present.
DEF_PHOTOS="${PHOTOS_DIR:-$(existing_env_value PIPHOTOS_DIR)}"
DEF_PHOTOS="${DEF_PHOTOS:-${ROOT_PREFIX}/var/lib/piphotos/photos}"
DEF_CACHE="${CACHE_DIR:-$(existing_env_value PIPHOTOS_CACHE)}"
DEF_CACHE="${DEF_CACHE:-${ROOT_PREFIX}/var/lib/piphotos/cache}"
DEF_STATE="${STATE_DIR:-$(existing_env_value PIPHOTOS_STATE)}"
DEF_STATE="${DEF_STATE:-${ROOT_PREFIX}/var/lib/piphotos/state}"
DEF_BACKUP="${BACKUP_DIR:-$(existing_env_value PIPHOTOS_STATE_BACKUP)}"
DEF_TZ="${TIME_ZONE:-$(existing_env_value PIPHOTOS_TIME_ZONE)}"
DEF_TZ="${DEF_TZ:-UTC}"
DEF_ADDR="${ADDR:-$(existing_env_value PIPHOTOS_ADDR)}"
DEF_ADDR="${DEF_ADDR:-:8080}"
DEF_PROC="${ENABLE_PROCESSING:-$(existing_env_value PIPHOTOS_PROCESSING)}"
DEF_PROC="${DEF_PROC:-true}"
DEF_MAP="${ENABLE_MAP:-$(existing_env_value PIPHOTOS_MAP)}"
DEF_MAP="${DEF_MAP:-false}"
DEF_BACKFILL="${ENABLE_BACKFILL:-$(existing_env_value PIPHOTOS_INITIAL_BACKFILL)}"
DEF_BACKFILL="${DEF_BACKFILL:-false}"

if [[ "$NON_INTERACTIVE" -eq 0 ]]; then
  echo "PiPhotos Installer (detected arch: $ARCH)"
  echo ""
  list_mounted_drives
  PHOTOS_DIR="$(prompt_default "Photo library directory (originals stay untouched)" "$DEF_PHOTOS")"
  CACHE_DIR="$(prompt_default "Thumbnail cache directory (safe to regenerate)" "$DEF_CACHE")"
  STATE_DIR="$(prompt_default "Private SQLite state directory (mode 0700)" "$DEF_STATE")"
  BACKUP_DIR="$(prompt_default "Optional external backup directory (blank to skip)" "$DEF_BACKUP")"
  TIME_ZONE="$(prompt_default "IANA time zone for overnight jobs" "$DEF_TZ")"
  ADDR="$(prompt_default "HTTP listen address" "$DEF_ADDR")"
  ENABLE_PROCESSING="$(prompt_bool "Enable durable background processing?" "$DEF_PROC")"
  if [[ "$ENABLE_PROCESSING" == "true" ]]; then
    ENABLE_MAP="$(prompt_bool "Enable public city/country map sharing?" "$DEF_MAP")"
    ENABLE_BACKFILL="$(prompt_bool "Start initial backfill immediately (pauses for browsing)?" "$DEF_BACKFILL")"
  else
    ENABLE_MAP="false"
    ENABLE_BACKFILL="false"
  fi
else
  PHOTOS_DIR="$DEF_PHOTOS"
  CACHE_DIR="$DEF_CACHE"
  STATE_DIR="$DEF_STATE"
  BACKUP_DIR="$DEF_BACKUP"
  TIME_ZONE="$DEF_TZ"
  ADDR="$DEF_ADDR"
  ENABLE_PROCESSING="$DEF_PROC"
  ENABLE_MAP="$DEF_MAP"
  ENABLE_BACKFILL="$DEF_BACKFILL"
fi

PHOTOS_DIR="$(trim_slash "$(abs_path "$PHOTOS_DIR")")"
CACHE_DIR="$(trim_slash "$(abs_path "$CACHE_DIR")")"
STATE_DIR="$(trim_slash "$(abs_path "$STATE_DIR")")"
if [[ -n "$BACKUP_DIR" ]]; then
  BACKUP_DIR="$(trim_slash "$(abs_path "$BACKUP_DIR")")"
fi

# Validate source photo directory (never create/format/chown originals).
[[ -d "$PHOTOS_DIR" ]] || die "photo directory does not exist: $PHOTOS_DIR"
[[ -r "$PHOTOS_DIR" ]] || die "photo directory is not readable: $PHOTOS_DIR"

# Validate path separation.
if paths_overlap "$STATE_DIR" "$PHOTOS_DIR"; then
  die "state directory ($STATE_DIR) must not overlap photo directory ($PHOTOS_DIR)"
fi
if paths_overlap "$STATE_DIR" "$CACHE_DIR"; then
  die "state directory ($STATE_DIR) must not overlap cache directory ($CACHE_DIR)"
fi
if [[ -n "$BACKUP_DIR" ]]; then
  if paths_overlap "$BACKUP_DIR" "$PHOTOS_DIR" || paths_overlap "$BACKUP_DIR" "$STATE_DIR"; then
    die "backup directory ($BACKUP_DIR) must not overlap photos or state directory"
  fi
fi

# Validate free disk space.
STATE_FREE_MB="$(free_mb_for "$STATE_DIR")"
CACHE_FREE_MB="$(free_mb_for "$CACHE_DIR")"
[[ -n "$STATE_FREE_MB" && "$STATE_FREE_MB" -ge "$MIN_STATE_MB" ]] || \
  die "insufficient free space for state dir '$STATE_DIR': ${STATE_FREE_MB:-0} MiB free, need >= ${MIN_STATE_MB} MiB"
[[ -n "$CACHE_FREE_MB" && "$CACHE_FREE_MB" -ge "$MIN_CACHE_MB" ]] || \
  die "insufficient free space for cache dir '$CACHE_DIR': ${CACHE_FREE_MB:-0} MiB free, need >= ${MIN_CACHE_MB} MiB"

# Resolve service template path.
if [[ -z "$SERVICE_PATH" ]]; then
  if [[ -f "${SCRIPT_DIR}/piphotos.service" ]]; then
    SERVICE_PATH="${SCRIPT_DIR}/piphotos.service"
  fi
fi

# Resolve source mount guard.
SOURCE_MOUNT="$(detect_mount_root "$PHOTOS_DIR")"
if [[ -z "$SOURCE_MOUNT" ]]; then
  SOURCE_MOUNT="$(existing_env_value PIPHOTOS_SOURCE_MOUNT)"
fi

# Resolve binary (local --binary or GitHub release download).
RESOLVED_BINARY=""
if [[ -n "$BINARY_PATH" ]]; then
  [[ -f "$BINARY_PATH" ]] || die "binary not found: $BINARY_PATH"
  RESOLVED_BINARY="$BINARY_PATH"
  if [[ -n "$CHECKSUMS_PATH" ]]; then
    verify_checksum "$RESOLVED_BINARY" "$CHECKSUMS_PATH" "$ASSET_NAME"
  fi
elif [[ "$DRY_RUN" -eq 0 ]]; then
  command -v curl >/dev/null 2>&1 || die "curl is required to download release binaries (or pass --binary)"
  TMP_DIR="$(mktemp -d)"
  BASE_URL="https://github.com/${REPO}/releases/latest/download"
  if [[ "$VERSION" != "latest" ]]; then
    BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
  fi
  echo "Downloading ${ASSET_NAME} and SHA256SUMS from ${BASE_URL} ..."
  curl -fsSL "${BASE_URL}/${ASSET_NAME}" -o "${TMP_DIR}/${ASSET_NAME}"
  curl -fsSL "${BASE_URL}/SHA256SUMS" -o "${TMP_DIR}/SHA256SUMS"
  verify_checksum "${TMP_DIR}/${ASSET_NAME}" "${TMP_DIR}/SHA256SUMS" "$ASSET_NAME"
  RESOLVED_BINARY="${TMP_DIR}/${ASSET_NAME}"
  if [[ -z "$SERVICE_PATH" ]]; then
    curl -fsSL "${BASE_URL}/piphotos.service" -o "${TMP_DIR}/piphotos.service"
    SERVICE_PATH="${TMP_DIR}/piphotos.service"
  fi
fi

[[ -n "$SERVICE_PATH" && -f "$SERVICE_PATH" ]] || die "service template not found (pass --service)"

echo ""
echo "Planned PiPhotos installation:"
echo "  Architecture:      $ARCH ($ASSET_NAME)"
echo "  Binary source:     ${RESOLVED_BINARY:-download from ${REPO} (${VERSION})}"
echo "  Install prefix:    ${ROOT_PREFIX:-/}"
echo "  Binary dest:       $BIN_DEST"
echo "  Service dest:      $SERVICE_DEST"
echo "  Env file:          $ENV_FILE (existing custom keys preserved)"
echo "  Photos dir:        $PHOTOS_DIR (untouched, read-only ok)"
echo "  Cache dir:         $CACHE_DIR (${CACHE_FREE_MB} MiB free)"
echo "  State dir:         $STATE_DIR (mode 0700, ${STATE_FREE_MB} MiB free)"
echo "  Backup dir:        ${BACKUP_DIR:-none}"
echo "  Source mount:      ${SOURCE_MOUNT:-none}"
echo "  Time zone:         $TIME_ZONE"
echo "  Listen addr:       $ADDR"
echo "  Processing:        $ENABLE_PROCESSING"
echo "  Map sharing:       $ENABLE_MAP"
echo "  Initial backfill:  $ENABLE_BACKFILL"
echo "  Systemd:           $([[ "$NO_SYSTEMD" -eq 1 ]] && echo "skipped (--no-systemd)" || echo "enable & restart piphotos")"
echo ""

if [[ "$DRY_RUN" -eq 1 ]]; then
  echo "Dry run complete. No files or services were modified."
  exit 0
fi

if [[ "$NON_INTERACTIVE" -eq 0 ]]; then
  PROCEED=""
  read -r -p "Proceed with installation? [y/N]: " PROCEED
  case "$PROCEED" in
    [Yy]|[Yy][Ee][Ss]) ;;
    *) echo "Aborted."; exit 0 ;;
  esac
fi

run_priv() {
  if [[ "$NO_SYSTEMD" -eq 1 || "$(id -u)" -eq 0 ]]; then
    "$@"
  else
    sudo "$@"
  fi
}

# Create system user if managing systemd.
if [[ "$NO_SYSTEMD" -eq 0 ]]; then
  if ! id -u piphotos >/dev/null 2>&1; then
    run_priv useradd --system --home-dir /var/lib/piphotos --shell /usr/sbin/nologin piphotos
  fi
fi

# Create install directories (NEVER touch or chown PHOTOS_DIR).
run_priv mkdir -p "$(dirname "$BIN_DEST")" "$(dirname "$SERVICE_DEST")" "$(dirname "$ENV_FILE")"
run_priv mkdir -p "$CACHE_DIR" "$STATE_DIR"
run_priv chmod 0755 "$CACHE_DIR"
run_priv chmod 0700 "$STATE_DIR"
if [[ -n "$BACKUP_DIR" ]]; then
  run_priv mkdir -p "$BACKUP_DIR"
fi
if [[ "$NO_SYSTEMD" -eq 0 ]]; then
  run_priv chown piphotos:piphotos "$CACHE_DIR" "$STATE_DIR"
  if [[ -n "$BACKUP_DIR" ]]; then
    run_priv chown piphotos:piphotos "$BACKUP_DIR"
  fi
fi

# Install binary and systemd unit.
run_priv install -m 0755 "$RESOLVED_BINARY" "$BIN_DEST"
run_priv install -m 0644 "$SERVICE_PATH" "$SERVICE_DEST"

# Merge env file preserving any existing custom keys.
TMP_ENV="$(mktemp)"
cleanup_env() { rm -f "$TMP_ENV"; }
if [[ -r "$ENV_FILE" ]]; then
  cp "$ENV_FILE" "$TMP_ENV"
else
  cat <<'EOF' > "$TMP_ENV"
# PiPhotos configuration (managed by deploy/install.sh)
EOF
fi

set_env_key() {
  local key="$1"
  local val="$2"
  local out="${TMP_ENV}.next"
  awk -F= -v k="$key" -v v="$val" '
    BEGIN { found=0 }
    $1 == k { print k "=" v; found=1; next }
    { print }
    END { if (!found) print k "=" v }
  ' "$TMP_ENV" > "$out"
  mv "$out" "$TMP_ENV"
}

remove_env_key() {
  local key="$1"
  local out="${TMP_ENV}.next"
  awk -F= -v k="$key" '$1 != k { print }' "$TMP_ENV" > "$out"
  mv "$out" "$TMP_ENV"
}

set_env_key PIPHOTOS_DIR "$PHOTOS_DIR"
set_env_key PIPHOTOS_CACHE "$CACHE_DIR"
set_env_key PIPHOTOS_STATE "$STATE_DIR"
set_env_key PIPHOTOS_ADDR "$ADDR"
set_env_key PIPHOTOS_TIME_ZONE "$TIME_ZONE"
set_env_key PIPHOTOS_PROCESSING "$ENABLE_PROCESSING"
set_env_key PIPHOTOS_MAP "$ENABLE_MAP"
set_env_key PIPHOTOS_INITIAL_BACKFILL "$ENABLE_BACKFILL"
if [[ -n "$BACKUP_DIR" ]]; then
  set_env_key PIPHOTOS_STATE_BACKUP "$BACKUP_DIR"
else
  remove_env_key PIPHOTOS_STATE_BACKUP
fi
if [[ -n "$SOURCE_MOUNT" ]]; then
  set_env_key PIPHOTOS_SOURCE_MOUNT "$SOURCE_MOUNT"
fi

run_priv install -m 0644 "$TMP_ENV" "$ENV_FILE"
cleanup_env

if [[ "$NO_SYSTEMD" -eq 0 ]]; then
  run_priv systemctl daemon-reload
  run_priv systemctl enable piphotos >/dev/null
  run_priv systemctl restart piphotos
  PORT="${ADDR##*:}"
  [[ -n "$PORT" ]] || PORT=8080
  echo "Waiting for http://127.0.0.1:${PORT}/healthz ..."
  for _ in $(seq 1 30); do
    if curl -fsS "http://127.0.0.1:${PORT}/healthz" >/dev/null 2>&1; then
      echo "PiPhotos is up!"
      exit 0
    fi
    sleep 1
  done
  die "PiPhotos did not answer /healthz within 30s"
fi

echo "PiPhotos installed successfully."
