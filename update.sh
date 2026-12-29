#!/usr/bin/env bash
set -uo pipefail

REPO_OWNER_SLASH="VahidDashtbani/fastasiapanel"
REPO_URL="https://github.com/${REPO_OWNER_SLASH}.git"
API_COMMIT_URL="https://api.github.com/repos/${REPO_OWNER_SLASH}/commits/main"
API_LATEST_REL="https://api.github.com/repos/${REPO_OWNER_SLASH}/releases/latest"
API_RELEASES_LIST="https://api.github.com/repos/${REPO_OWNER_SLASH}/releases?per_page=10"

APP_NAME="fastasiapanel"
CLI_NAME="fastasian"
APP_DIR="/usr/local/${APP_NAME}"
DATA_DIR="${APP_DIR}/data"
INSTALL_DIR="/usr/local/bin"
CONFIG_DIR="/etc/${APP_NAME}"
ENV_FILE="${CONFIG_DIR}/${APP_NAME}.env"
STATE_FILE="${CONFIG_DIR}/update_state.env"
SERVICE_NAME="${APP_NAME}.service"
SERVICE_FILE="/etc/systemd/system/${SERVICE_NAME}"

UPDATE_RUN_ID="${FAP_UPDATE_RUN_ID:-0}"
[[ "${UPDATE_RUN_ID}" =~ ^[0-9]+$ ]] || UPDATE_RUN_ID="0"
UPDATE_STATUS_FILE="${FAP_UPDATE_STATUS_FILE:-${CONFIG_DIR}/update-status.json}"

log_info() { echo "[INF] $*"; }
log_ok()   { echo "[OK]  $*"; }
log_warn() { echo "[WRN] $*" >&2; }
log_err()  { echo "[ERR] $*" >&2; }

_write_status() {
  local state="$1"
  local exit_code="$2"
  local dir
  dir="$(dirname "${UPDATE_STATUS_FILE}")"
  mkdir -p "${dir}" >/dev/null 2>&1 || true
  local tmp_file="${UPDATE_STATUS_FILE}.tmp.$$"
  printf '{"runId":"%s","state":"%s","exitCode":%s,"finishedAt":%s}\n' \
    "${UPDATE_RUN_ID}" "${state}" "${exit_code}" "$(date +%s)" > "${tmp_file}" 2>/dev/null || return 0
  mv -f "${tmp_file}" "${UPDATE_STATUS_FILE}" >/dev/null 2>&1 || true
}

_on_exit() {
  local code=$?
  if [[ "${code}" -eq 0 ]]; then
    _write_status "success" "0"
  else
    _write_status "failed" "${code}"
  fi
}

trap '_on_exit' EXIT
trap 'exit 143' TERM
trap 'exit 130' INT

if [[ "${EUID}" -ne 0 ]]; then
  log_err "Please run as root."
  exit 1
fi

if ! command -v curl >/dev/null 2>&1 || ! command -v tar >/dev/null 2>&1; then
  log_err "Required commands 'curl' and 'tar' are not available."
  exit 1
fi

# ۱. بررسی قابلیت نوشتن در مسیرهای نصب و کانفیگ پیش از شروع تغییرات
require_writable_paths() {
  local d probe
  for d in "${INSTALL_DIR}" "${CONFIG_DIR}"; do
    mkdir -p "${d}" 2>/dev/null || true
    probe="${d}/.fap-write-test.$$"
    if ! : > "${probe}" 2>/dev/null; then
      log_err "Directory '${d}' is not writable (read-only mount or sandbox)."
      return 1
    fi
    rm -f "${probe}"
  done
  return 0
}

if ! require_writable_paths; then
  exit 1
fi

# ۲. خواندن تنظیمات فعلی دیتابیس و محیط برای حفظ کامل پس از آپدیت
PREV_DB_TYPE=""
PREV_DB_DSN=""

read_db_from_file() {
  local f="$1"
  [[ -f "$f" ]] || { return 0; }
  local t d
  t=$(grep -E '^(FAP_DB_TYPE|DB_TYPE)=' "$f" 2>/dev/null | head -n1 | cut -d= -f2- | tr -d '"' | tr -d "'" || true)
  d=$(grep -E '^(FAP_DB_DSN|DB_DSN)=' "$f" 2>/dev/null | head -n1 | cut -d= -f2- | tr -d '"' | tr -d "'" || true)
  [[ -n "$t" && -z "$PREV_DB_TYPE" ]] && PREV_DB_TYPE="$t"
  [[ -n "$d" && -z "$PREV_DB_DSN" ]] && PREV_DB_DSN="$d"
  return 0
}

read_db_from_file "${ENV_FILE}"
read_db_from_file "${SERVICE_FILE}"

if [[ "${PREV_DB_DSN}" == postgres://* || "${PREV_DB_DSN}" == postgresql://* ]]; then
  PREV_DB_TYPE="postgres"
elif [[ -z "${PREV_DB_TYPE}" ]] && command -v psql >/dev/null 2>&1 && runuser -u postgres -- psql -tAc "SELECT 1 FROM pg_database WHERE datname='fastasiapanel'" 2>/dev/null | grep -q 1; then
  PREV_DB_TYPE="postgres"
fi

# ۳. بکاپ امن از فایل env، دیتابیس محلی و باینری فعلی
BACKUP_DIR="/var/backups/${APP_NAME}/pre_update_$(date +%Y%m%d_%H%M%S)"
mkdir -p "${BACKUP_DIR}"
[[ -f "${ENV_FILE}" ]] && cp -af "${ENV_FILE}" "${BACKUP_DIR}/"
for _bf in \
  "${CONFIG_DIR}/${APP_NAME}.db" "${CONFIG_DIR}/${APP_NAME}.db-wal" "${CONFIG_DIR}/${APP_NAME}.db-shm" "${CONFIG_DIR}/xray.json" \
  "${DATA_DIR}/${APP_NAME}.db" "${DATA_DIR}/${APP_NAME}.db-wal" "${DATA_DIR}/${APP_NAME}.db-shm" "${DATA_DIR}/xray.json"; do
  [[ -f "${_bf}" ]] && cp -af "${_bf}" "${BACKUP_DIR}/"
done
[[ -f "${INSTALL_DIR}/${APP_NAME}" ]] && cp -af "${INSTALL_DIR}/${APP_NAME}" "${BACKUP_DIR}/${APP_NAME}.bin.bak"

# ۴. تشخیص معماری سیستم
ARCH_RAW="$(uname -m)"
case "${ARCH_RAW}" in
  x86_64|amd64) ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *)
    log_err "Unsupported architecture: ${ARCH_RAW}"
    exit 1
    ;;
esac

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"; _on_exit' EXIT

# ۵. دریافت اطلاعات آخرین کامیت و لیست ریلیزهای معتبر از GitHub (به ترتیب جدید به قدیم)
REL_JSON="$(curl -fsSL --connect-timeout 15 --max-time 30 -H "Accept: application/vnd.github+json" "${API_LATEST_REL}" 2>/dev/null || true)"
RELS_LIST_JSON="$(curl -fsSL --connect-timeout 15 --max-time 30 -H "Accept: application/vnd.github+json" "${API_RELEASES_LIST}" 2>/dev/null || true)"
REL_TAG="$(printf '%s' "${REL_JSON}" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n1 || true)"
REMOTE_SHA="$(curl -fsSL --connect-timeout 15 --max-time 30 -H "Accept: application/vnd.github+json" "${API_COMMIT_URL}" 2>/dev/null \
  | sed -n 's/.*"sha"[[:space:]]*:[[:space:]]*"\([0-9a-f]\{40\}\)".*/\1/p' | head -n1 || true)"

ASSET_URLS=()
add_asset_url() {
  local candidate="$1"
  [[ -z "${candidate}" ]] && return 0
  local existing
  for existing in "${ASSET_URLS[@]:-}"; do
    [[ "${existing}" == "${candidate}" ]] && return 0
  done
  ASSET_URLS+=("${candidate}")
}

if [[ -n "${REL_JSON}" ]]; then
  while IFS= read -r u; do
    add_asset_url "$u"
  done < <(printf '%s' "${REL_JSON}" \
    | grep -oE 'https://github\.com/[^"]+/releases/download/[^"]+' \
    | grep -i "linux-${ARCH}\.tar\.gz$" || true)
fi

if [[ -n "${REL_TAG}" ]]; then
  add_asset_url "https://github.com/${REPO_OWNER_SLASH}/releases/download/${REL_TAG}/${APP_NAME}-linux-${ARCH}.tar.gz"
fi

if [[ -n "${RELS_LIST_JSON}" ]]; then
  while IFS= read -r u; do
    add_asset_url "$u"
  done < <(printf '%s' "${RELS_LIST_JSON}" \
    | grep -oE 'https://github\.com/[^"]+/releases/download/[^"]+' \
    | grep -i "linux-${ARCH}\.tar\.gz$" || true)

  while IFS= read -r t; do
    [[ -n "$t" ]] && add_asset_url "https://github.com/${REPO_OWNER_SLASH}/releases/download/${t}/${APP_NAME}-linux-${ARCH}.tar.gz"
  done < <(printf '%s' "${RELS_LIST_JSON}" \
    | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' || true)
fi

add_asset_url "https://github.com/${REPO_OWNER_SLASH}/releases/latest/download/${APP_NAME}-linux-${ARCH}.tar.gz"
INSTALLED_REL_TAG="${REL_TAG}" 

# ۶. دانلود امن آرشیو و بررسی sha256 در صورت وجود
verify_sha256_if_present() {
  local archive_path="$1"
  local asset_url="$2"
  local sha_url="${asset_url}.sha256"
  local sha_file="${WORK_DIR}/release.sha256"
  local http_code

  rm -f "${sha_file}"
  http_code="$(curl -sL --retry 2 --connect-timeout 10 --max-time 30 -o "${sha_file}" -w '%{http_code}' "${sha_url}" 2>/dev/null || echo "000")"
  if [[ "${http_code}" == "200" && -s "${sha_file}" ]]; then
    local expected actual
    expected="$(awk 'NR==1 {print $1}' "${sha_file}" | tr '[:upper:]' '[:lower:]')"
    actual="$(sha256sum "${archive_path}" 2>/dev/null | awk '{print $1}' | tr '[:upper:]' '[:lower:]')"
    if [[ ! "${expected}" =~ ^[0-9a-f]{64}$ || "${expected}" != "${actual}" ]]; then
      log_err "SHA256 mismatch for $(basename "${archive_path}"): expected ${expected:-none}, got ${actual:-none}"
      return 1
    fi
    log_ok "SHA256 verified: ${actual}"
  else
    log_err "No .sha256 asset found (HTTP ${http_code}); refusing unverified archive."
    return 1
  fi
  return 0
}

NEW_BIN_READY=0
for url in "${ASSET_URLS[@]}"; do
  archive_file="${WORK_DIR}/release.tar.gz"
  extract_dir="${WORK_DIR}/unpack"
  rm -rf "${archive_file}" "${extract_dir}"
  mkdir -p "${extract_dir}"

  log_info "Downloading release archive: ${url}"
  if ! curl -fSL --retry 2 --connect-timeout 15 --max-time 120 "${url}" -o "${archive_file}" 2>/dev/null; then
    log_warn "Download failed from ${url}"
    continue
  fi
  if [[ ! -s "${archive_file}" ]]; then
    log_warn "Downloaded archive is empty from ${url}"
    continue
  fi
  if ! verify_sha256_if_present "${archive_file}" "${url}"; then
    continue
  fi
  if ! tar -xzf "${archive_file}" -C "${extract_dir}" 2>/dev/null; then
    log_warn "Failed to extract ${archive_file}"
    continue
  fi

  found_mt="$(find "${extract_dir}" -type f -name "fastamt" 2>/dev/null | head -n1 || true)"
  if [[ -n "${found_mt}" ]]; then
    install -m 0755 "${found_mt}" /usr/local/bin/fastamt
  fi

  found_bin="$(find "${extract_dir}" -type f -name "${APP_NAME}" 2>/dev/null | head -n1 || true)"
  if [[ -n "${found_bin}" && -s "${found_bin}" ]]; then
    cp -f "${found_bin}" "${WORK_DIR}/${APP_NAME}.new"
    chmod 755 "${WORK_DIR}/${APP_NAME}.new"
    matched_tag="$(printf '%s' "${url}" | sed -n 's#.*/releases/download/\([^/]*\)/.*#\1#p')"
    [[ -n "${matched_tag}" ]] && INSTALLED_REL_TAG="${matched_tag}"
    NEW_BIN_READY=1
    break
  fi
done

# ۷. فالبک به بیلد از سورس فقط در صورت عدم موفقیت دانلود باینری آماده
if [[ "${NEW_BIN_READY}" -ne 1 ]]; then
  log_warn "Release asset unavailable; trying Go source build..."
  if command -v go >/dev/null 2>&1 && command -v git >/dev/null 2>&1; then
    if git clone --depth 1 --branch main "${REPO_URL}" "${WORK_DIR}/repo" >/dev/null 2>&1; then
      if (cd "${WORK_DIR}/repo" && GOTOOLCHAIN=local go build --buildvcs=false -ldflags "-X fastasiapanel/internal/web.BuildVersion=${INSTALLED_REL_TAG:-source-main}" -o "${WORK_DIR}/${APP_NAME}.new" ./cmd/panel 2>/dev/null); then
        chmod 755 "${WORK_DIR}/${APP_NAME}.new"
        NEW_BIN_READY=1
      fi
    fi
  fi
fi

if [[ "${NEW_BIN_READY}" -ne 1 || ! -s "${WORK_DIR}/${APP_NAME}.new" ]]; then
  log_err "Update failed: could not obtain a valid ${APP_NAME} binary."
  exit 1
fi

# ۸. جایگزینی اتمی باینری، به‌روزرسانی CLI و حفظ کامل دیتابیس و تنظیمات
systemctl stop "${SERVICE_NAME}" 2>/dev/null || true

staged_bin="${INSTALL_DIR}/.${APP_NAME}.new.$$"
cp -f "${WORK_DIR}/${APP_NAME}.new" "${staged_bin}"
chmod 755 "${staged_bin}"
mv -f "${staged_bin}" "${INSTALL_DIR}/${APP_NAME}"

staged_cli="${INSTALL_DIR}/.${CLI_NAME}.new.$$"
if curl -fsSL --connect-timeout 15 --max-time 30 \
     "https://raw.githubusercontent.com/${REPO_OWNER_SLASH}/main/scripts/fastasian.sh?v=$(date +%s)" \
     -o "${staged_cli}" 2>/dev/null && [[ -s "${staged_cli}" ]]; then
  chmod 755 "${staged_cli}"
  mv -f "${staged_cli}" "${INSTALL_DIR}/${CLI_NAME}"
else
  rm -f "${staged_cli}"
fi

if [[ -n "${PREV_DB_TYPE}" ]]; then
  touch "${ENV_FILE}"
  python3 - "$ENV_FILE" "$PREV_DB_TYPE" "$PREV_DB_DSN" <<'PYEOF'
import sys
from pathlib import Path

env_path = Path(sys.argv[1])
db_type = sys.argv[2]
db_dsn = sys.argv[3]

lines = env_path.read_text(encoding="utf-8").splitlines() if env_path.exists() else []
keys_to_replace = {"DB_TYPE", "FAP_DB_TYPE", "DB_DSN", "FAP_DB_DSN"}
filtered = [ln for ln in lines if ln.split("=", 1)[0].strip() not in keys_to_replace]

filtered.append(f"DB_TYPE={db_type}")
filtered.append(f"FAP_DB_TYPE={db_type}")
if db_dsn:
    filtered.append(f"DB_DSN={db_dsn}")
    filtered.append(f"FAP_DB_DSN={db_dsn}")

env_path.write_text("\n".join(filtered).rstrip() + "\n", encoding="utf-8")
PYEOF
  log_info "Preserved database settings (${PREV_DB_TYPE})."
fi

cat <<STATEEOF > "${STATE_FILE}"
INSTALLED_COMMIT="${REMOTE_SHA}"
INSTALLED_TAG="${INSTALLED_REL_TAG:-source-main}"
UPDATED_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
STATEEOF

migrate_service_hardening() {
  if [[ ! -f "${SERVICE_FILE}" ]]; then
    log_err "Systemd service file not found: ${SERVICE_FILE}"
    exit 1
  fi
  if ! id -u "${APP_NAME}" >/dev/null 2>&1; then
    if ! useradd --system --no-create-home --shell /usr/sbin/nologin "${APP_NAME}"; then
      log_err "Failed to create service user ${APP_NAME}"
      exit 1
    fi
  fi
  if ! mkdir -p "${DATA_DIR}/geo" "${CONFIG_DIR}"; then
    log_err "Failed to create data/config directories"
    exit 1
  fi
  for gf in geoip.dat geosite.dat; do
    for src in "${APP_DIR}/bin/${gf}" "/usr/local/share/xray/${gf}"; do
      if [[ -f "${src}" && ! -f "${DATA_DIR}/geo/${gf}" ]]; then
        cp -f "${src}" "${DATA_DIR}/geo/${gf}" || { log_err "Failed to migrate ${gf} from ${src}"; exit 1; }
      fi
    done
    if [[ ! -s "${DATA_DIR}/geo/${gf}" ]]; then
      log_warn "${gf} not found in ${DATA_DIR}/geo after migration"
    fi
  done
  if ! chown -R "${APP_NAME}:${APP_NAME}" "${DATA_DIR}" || ! chown root:"${APP_NAME}" "${CONFIG_DIR}" || ! chmod 0750 "${CONFIG_DIR}"; then
    log_err "Failed to set ownership on data/config directories"
    exit 1
  fi
  if [[ -f "${ENV_FILE}" ]]; then chown root:"${APP_NAME}" "${ENV_FILE}" && chmod 0640 "${ENV_FILE}" || { log_err "Failed to secure env file"; exit 1; }; fi
  # Migrate mutable runtime files (xray.json, SQLite db) from root-owned CONFIG_DIR to DATA_DIR
  if [[ -f "${CONFIG_DIR}/xray.json" && ! -f "${DATA_DIR}/xray.json" ]]; then
    cp -a "${CONFIG_DIR}/xray.json" "${DATA_DIR}/xray.json" || { log_err "Failed to migrate xray.json to ${DATA_DIR}"; exit 1; }
    chown "${APP_NAME}:${APP_NAME}" "${DATA_DIR}/xray.json"
    log_ok "Migrated xray.json to ${DATA_DIR}/xray.json"
  fi
  for _dbf in "${APP_NAME}.db" "${APP_NAME}.db-wal" "${APP_NAME}.db-shm"; do
    if [[ -f "${CONFIG_DIR}/${_dbf}" && ! -f "${DATA_DIR}/${_dbf}" ]]; then
      cp -a "${CONFIG_DIR}/${_dbf}" "${DATA_DIR}/${_dbf}" || { log_err "Failed to migrate ${_dbf} to ${DATA_DIR}"; exit 1; }
      chown "${APP_NAME}:${APP_NAME}" "${DATA_DIR}/${_dbf}"
      log_ok "Migrated ${_dbf} to ${DATA_DIR}/${_dbf}"
    fi
  done
  if [[ -f "${ENV_FILE}" ]]; then
    if grep -q "^FAP_XRAY_CONFIG=${CONFIG_DIR}/xray.json$" "${ENV_FILE}"; then
      sed -i "s|^FAP_XRAY_CONFIG=${CONFIG_DIR}/xray.json$|FAP_XRAY_CONFIG=${DATA_DIR}/xray.json|" "${ENV_FILE}"
      log_ok "Updated FAP_XRAY_CONFIG in ${ENV_FILE} to ${DATA_DIR}/xray.json"
    fi
    if grep -q "^FAP_DB_PATH=${CONFIG_DIR}/${APP_NAME}.db$" "${ENV_FILE}"; then
      sed -i "s|^FAP_DB_PATH=${CONFIG_DIR}/${APP_NAME}.db$|FAP_DB_PATH=${DATA_DIR}/${APP_NAME}.db|" "${ENV_FILE}"
      log_ok "Updated FAP_DB_PATH in ${ENV_FILE} to ${DATA_DIR}/${APP_NAME}.db"
    fi
    chown root:"${APP_NAME}" "${ENV_FILE}" && chmod 0640 "${ENV_FILE}" || { log_err "Failed to restore ownership/mode on ${ENV_FILE}"; exit 1; }
  fi
  for _rf in "${CONFIG_DIR}/${APP_NAME}.db" "${CONFIG_DIR}/${APP_NAME}.db-wal" "${CONFIG_DIR}/${APP_NAME}.db-shm" "${CONFIG_DIR}/xray.json" "${CONFIG_DIR}/update-status.json"; do
    if [[ -e "${_rf}" ]]; then chown "${APP_NAME}:${APP_NAME}" "${_rf}" || { log_err "Failed to chown ${_rf}"; exit 1; }; fi
  done
  if [[ -d "${CONFIG_DIR}/cert" ]]; then chown -R "${APP_NAME}:${APP_NAME}" "${CONFIG_DIR}/cert" || { log_err "Failed to chown cert dir"; exit 1; }; fi
  if [[ -d "${APP_DIR}" ]] && ! chown root:root "${APP_DIR}"; then
    log_err "Failed to set root ownership on ${APP_DIR}"
    exit 1
  fi
  if [[ -f "${INSTALL_DIR}/${APP_NAME}" ]]; then
    chown root:root "${INSTALL_DIR}/${APP_NAME}" || { log_err "Failed to chown ${INSTALL_DIR}/${APP_NAME}"; exit 1; }
    chmod 0755 "${INSTALL_DIR}/${APP_NAME}" || { log_err "Failed to chmod ${INSTALL_DIR}/${APP_NAME}"; exit 1; }
  fi
  if [[ -f "${APP_DIR}/bin/xray" ]]; then
    chown root:root "${APP_DIR}/bin" "${APP_DIR}/bin/xray" || { log_err "Failed to chown xray binary"; exit 1; }
    chmod 0755 "${APP_DIR}/bin/xray" || { log_err "Failed to chmod xray binary"; exit 1; }
  fi
  local dropin_dir="/etc/systemd/system/${SERVICE_NAME}.d"
  mkdir -p "${dropin_dir}" || { log_err "Failed to create drop-in directory"; exit 1; }
  cat <<DROPIN > "${dropin_dir}/hardening.conf"
[Service]
User=${APP_NAME}
Group=${APP_NAME}
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
Environment=XRAY_LOCATION_ASSET=${DATA_DIR}/geo
ReadWritePaths=
ReadWritePaths=${CONFIG_DIR} ${DATA_DIR}
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
AmbientCapabilities=CAP_NET_BIND_SERVICE
DROPIN
  chmod 0644 "${dropin_dir}/hardening.conf" || { log_err "Failed to chmod hardening.conf"; exit 1; }
}

verify_service_hardening() {
  local eff_user eff_group eff_nnp eff_pt eff_ps eff_ph eff_rw
  eff_user="$(systemctl show -p User --value "${SERVICE_NAME}")"
  eff_group="$(systemctl show -p Group --value "${SERVICE_NAME}")"
  eff_nnp="$(systemctl show -p NoNewPrivileges --value "${SERVICE_NAME}")"
  eff_pt="$(systemctl show -p PrivateTmp --value "${SERVICE_NAME}")"
  eff_ps="$(systemctl show -p ProtectSystem --value "${SERVICE_NAME}")"
  eff_ph="$(systemctl show -p ProtectHome --value "${SERVICE_NAME}")"
  eff_rw="$(systemctl show -p ReadWritePaths --value "${SERVICE_NAME}")"
  if [[ "${eff_user}" != "${APP_NAME}" || "${eff_group}" != "${APP_NAME}" || "${eff_nnp}" != "yes" || "${eff_pt}" != "yes" || "${eff_ps}" != "strict" || "${eff_ph}" != "yes" ]]; then
    log_err "Hardening verification failed (User=${eff_user}, Group=${eff_group}, NoNewPrivileges=${eff_nnp}, PrivateTmp=${eff_pt}, ProtectSystem=${eff_ps}, ProtectHome=${eff_ph})"
    exit 1
  fi
  if [[ "${eff_rw}" != *"${CONFIG_DIR}"* || "${eff_rw}" != *"${DATA_DIR}"* ]]; then
    log_err "ReadWritePaths verification failed: ${eff_rw}"
    exit 1
  fi
}

migrate_service_hardening
if ! systemctl daemon-reload; then
  log_err "systemctl daemon-reload failed"
  exit 1
fi
if ! systemctl enable "${SERVICE_NAME}" >/dev/null 2>&1; then
  log_err "Failed to enable ${SERVICE_NAME}"
  exit 1
fi
systemctl start "${SERVICE_NAME}"

if ! systemctl is-active --quiet "${SERVICE_NAME}"; then
  log_err "Service ${SERVICE_NAME} failed to start; restoring backup binary."
  if [[ -s "${BACKUP_DIR}/${APP_NAME}.bin.bak" ]]; then
    install -m 755 "${BACKUP_DIR}/${APP_NAME}.bin.bak" "${INSTALL_DIR}/${APP_NAME}"
    systemctl start "${SERVICE_NAME}" || true
  fi
  exit 1
fi

verify_service_hardening

log_ok "FastAsiaPanel updated successfully (${INSTALLED_REL_TAG:-source-main}, commit ${REMOTE_SHA:0:7})."
