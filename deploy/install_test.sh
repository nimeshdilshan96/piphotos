#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
INSTALLER="${REPO_ROOT}/deploy/install.sh"
LOCAL_BIN="${REPO_ROOT}/bin/piphotos"

if [[ ! -x "$LOCAL_BIN" ]]; then
  echo "building local bin/piphotos for installer tests..."
  (cd "$REPO_ROOT" && go build -o bin/piphotos .)
fi

WORK="$(mktemp -d)"
cleanup() {
  chmod -R u+w "$WORK" 2>/dev/null || true
  rm -rf "$WORK"
}
trap cleanup EXIT

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

assert_eq() {
  local got="$1" want="$2" msg="$3"
  if [[ "$got" != "$want" ]]; then
    echo "FAIL: $msg (got='$got', want='$want')" >&2
    exit 1
  fi
}

assert_contains() {
  local file="$1" needle="$2" msg="$3"
  if ! grep -Fq "$needle" "$file"; then
    echo "FAIL: $msg (missing '$needle' in $file)" >&2
    exit 1
  fi
}

echo "[1/7] Fresh install & photo integrity"
S1="${WORK}/fresh"
PHOTOS="${S1}/photos"
ROOT1="${S1}/root"
mkdir -p "$PHOTOS"
printf 'hello-photo' > "${PHOTOS}/sample.jpg"
HASH_BEFORE="$(sha256_file "${PHOTOS}/sample.jpg")"

bash "$INSTALLER" --non-interactive --no-systemd \
  --root "$ROOT1" \
  --binary "$LOCAL_BIN" \
  --photos "$PHOTOS" \
  --cache "${S1}/cache" \
  --state "${S1}/state" \
  --backup "${S1}/backup" \
  --timezone "Europe/Oslo" \
  --addr "127.0.0.1:18080" \
  --processing --no-map --backfill >/dev/null

HASH_AFTER="$(sha256_file "${PHOTOS}/sample.jpg")"
assert_eq "$HASH_AFTER" "$HASH_BEFORE" "original photo hash unchanged"
[[ -x "${ROOT1}/usr/local/bin/piphotos" ]] || { echo "FAIL: binary not executable" >&2; exit 1; }
[[ -f "${ROOT1}/etc/systemd/system/piphotos.service" ]] || { echo "FAIL: service file missing" >&2; exit 1; }
if stat -c '%a' "${S1}/state" >/dev/null 2>&1; then
  STATE_MODE="$(stat -c '%a' "${S1}/state")"
else
  STATE_MODE="$(stat -f '%Lp' "${S1}/state")"
fi
assert_eq "$STATE_MODE" "700" "state dir mode must be 0700"
assert_contains "${ROOT1}/etc/default/piphotos" "PIPHOTOS_MAP=false" "map disabled"
assert_contains "${ROOT1}/etc/default/piphotos" "PIPHOTOS_INITIAL_BACKFILL=true" "backfill enabled"

echo "[2/7] Repeat install preserves custom keys"
printf 'PIPHOTOS_TAGS=true\nPIPHOTOS_PEOPLE=true\nPIPHOTOS_FACE_MATCH_THRESHOLD=0.40\n' >> "${ROOT1}/etc/default/piphotos"
bash "$INSTALLER" --non-interactive --no-systemd \
  --root "$ROOT1" \
  --binary "$LOCAL_BIN" \
  --photos "$PHOTOS" \
  --cache "${S1}/cache" \
  --state "${S1}/state" \
  --backup "${S1}/backup" \
  --timezone "UTC" \
  --processing --no-map --no-backfill >/dev/null
assert_contains "${ROOT1}/etc/default/piphotos" "PIPHOTOS_TAGS=true" "preserved PIPHOTOS_TAGS"
assert_contains "${ROOT1}/etc/default/piphotos" "PIPHOTOS_PEOPLE=true" "preserved PIPHOTOS_PEOPLE"
assert_contains "${ROOT1}/etc/default/piphotos" "PIPHOTOS_FACE_MATCH_THRESHOLD=0.40" "preserved custom threshold"
assert_contains "${ROOT1}/etc/default/piphotos" "PIPHOTOS_TIME_ZONE=UTC" "updated timezone"
assert_contains "${ROOT1}/etc/default/piphotos" "PIPHOTOS_INITIAL_BACKFILL=false" "updated backfill"

echo "[3/7] Missing photo directory rejected"
S3="${WORK}/missing"
if bash "$INSTALLER" --non-interactive --no-systemd --root "$S3/root" --binary "$LOCAL_BIN" \
     --photos "${S3}/does-not-exist" --cache "${S3}/cache" --state "${S3}/state" >/dev/null 2>&1; then
  echo "FAIL: expected missing photos dir to fail" >&2
  exit 1
fi
[[ ! -e "${S3}/root" ]] || { echo "FAIL: missing photos dir should create no files" >&2; exit 1; }

echo "[4/7] Read-only photo library succeeds without touching originals"
S4="${WORK}/ro"
mkdir -p "${S4}/photos"
printf 'ro-photo' > "${S4}/photos/ro.jpg"
RO_HASH_BEFORE="$(sha256_file "${S4}/photos/ro.jpg")"
chmod 555 "${S4}/photos"
bash "$INSTALLER" --non-interactive --no-systemd \
  --root "${S4}/root" --binary "$LOCAL_BIN" \
  --photos "${S4}/photos" --cache "${S4}/cache" --state "${S4}/state" \
  --no-processing --no-map >/dev/null
RO_HASH_AFTER="$(sha256_file "${S4}/photos/ro.jpg")"
assert_eq "$RO_HASH_AFTER" "$RO_HASH_BEFORE" "read-only photo hash unchanged"

echo "[5/7] Low disk space rejected before writing"
S5="${WORK}/lowspace"
mkdir -p "${S5}/photos"
if PIPHOTOS_MIN_STATE_MB=999999999 bash "$INSTALLER" --non-interactive --no-systemd \
     --root "${S5}/root" --binary "$LOCAL_BIN" \
     --photos "${S5}/photos" --cache "${S5}/cache" --state "${S5}/state" >/dev/null 2>&1; then
  echo "FAIL: expected low disk space to fail" >&2
  exit 1
fi
[[ ! -e "${S5}/root" ]] || { echo "FAIL: low disk space should create no files" >&2; exit 1; }

echo "[6/7] Dry-run prints plan and modifies nothing"
S6="${WORK}/dryrun"
mkdir -p "${S6}/photos"
OUT6="$(bash "$INSTALLER" --non-interactive --dry-run --no-systemd \
  --root "${S6}/root" --binary "$LOCAL_BIN" \
  --photos "${S6}/photos" --cache "${S6}/cache" --state "${S6}/state")"
echo "$OUT6" | grep -q "Dry run complete." || { echo "FAIL: dry-run message missing" >&2; exit 1; }
[[ ! -e "${S6}/root" ]] || { echo "FAIL: dry-run created files" >&2; exit 1; }

echo "[7/7] Checksum verification (valid & tampered) + map disabled API check"
S7="${WORK}/checksum"
mkdir -p "${S7}/photos"
GOOD_SUM="$(sha256_file "$LOCAL_BIN")"
printf '%s  %s\n' "$GOOD_SUM" "piphotos-linux-arm64" > "${S7}/SHA256SUMS"
PIPHOTOS_INSTALL_ARCH=arm64 bash "$INSTALLER" --non-interactive --no-systemd \
  --root "${S7}/root" --binary "$LOCAL_BIN" --checksums "${S7}/SHA256SUMS" \
  --photos "${S7}/photos" --cache "${S7}/cache" --state "${S7}/state" \
  --addr "127.0.0.1:18089" --processing --no-map >/dev/null

printf '%s  %s\n' "0000000000000000000000000000000000000000000000000000000000000000" "piphotos-linux-arm64" > "${S7}/BADSUMS"
if PIPHOTOS_INSTALL_ARCH=arm64 bash "$INSTALLER" --non-interactive --no-systemd \
     --root "${S7}/badroot" --binary "$LOCAL_BIN" --checksums "${S7}/BADSUMS" \
     --photos "${S7}/photos" --cache "${S7}/cache" --state "${S7}/state2" >/dev/null 2>&1; then
  echo "FAIL: tampered checksum should fail" >&2
  exit 1
fi

# Start installed binary briefly with PIPHOTOS_MAP=false and confirm /api/map exposes no places.
(
  set -a
  # shellcheck disable=SC1090
  . "${S7}/root/etc/default/piphotos"
  set +a
  "${S7}/root/usr/local/bin/piphotos" >/dev/null 2>&1
) &
SRV_PID=$!
trap 'kill "$SRV_PID" 2>/dev/null || true; wait "$SRV_PID" 2>/dev/null || true; cleanup' EXIT
for _ in $(seq 1 30); do
  if curl -fsS http://127.0.0.1:18089/healthz >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done
MAP_BODY="$(curl -fsS http://127.0.0.1:18089/api/map)"
echo "$MAP_BODY" | grep -q '"state":"disabled"' || { echo "FAIL: expected /api/map disabled, got: $MAP_BODY" >&2; exit 1; }
kill "$SRV_PID" 2>/dev/null || true
wait "$SRV_PID" 2>/dev/null || true
SRV_PID=""
trap cleanup EXIT

echo "All 7 installer tests passed."
