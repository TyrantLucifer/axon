#!/usr/bin/env bash
# Axon One-Click Installer (Human-Friendly & AI-Agent-Friendly)
#
# Full-lifecycle zero-dependency deployment for Axon (axond + axon + embedded Web UI):
#   1. Installs prebuilt Go binaries directly from GitHub Releases (NO Node.js or Go required!),
#      or via npm (`@tyrantlucifer/axon-cli`), local directory, tarball, or source build.
#   2. Initializes ~/.axon/config.json idempotently (preserves existing user secrets/settings).
#   3. Configures PATH and starts axond (systemd user service or detached background daemon for Docker/headless).
#   4. Verifies /healthz & CLI readiness and scans installed Coding Agent CLIs (claude/codex/pi/gemini/agy/dsh).
#   5. Integrates end-to-end official Feishu/Lark Bot initialization:
#      - One-click official Feishu/Lark QR App Creation (blocking or Agent-friendly --feishu-no-wait)
#      - Direct App ID / App Secret binding (--feishu credentials)
#      - Skip / configure later via Web UI or `axon feishu setup`
#   6. Supports --yes / --non-interactive, --json (strict stdout JSON), --dry-run, and --uninstall.
set -euo pipefail

# ============================================================================
# Defaults (all overridable via CLI flags or environment variables)
# ============================================================================
AXON_VERSION="${AXON_VERSION:-latest}"
AXON_GITHUB_REPO="${AXON_GITHUB_REPO:-TyrantLucifer/axon}"
AXON_NPM_PACKAGE="${AXON_NPM_PACKAGE:-@tyrantlucifer/axon-cli}"
AXON_NPM_REGISTRY="${AXON_NPM_REGISTRY:-https://registry.npmjs.org}"
AXON_INSTALL_METHOD="${AXON_INSTALL_METHOD:-auto}" # auto | github-release | npm-bin | npm | local | tarball | source
AXON_FROM_LOCAL="${AXON_FROM_LOCAL:-}"
AXON_TARBALL="${AXON_TARBALL:-}"
AXON_BIN_DIR="${AXON_BIN_DIR:-${HOME}/.local/bin}"
AXON_DATA_DIR="${AXON_DATA_DIR:-${HOME}/.axon}"
AXON_LISTEN_ADDR="${AXON_LISTEN_ADDR:-127.0.0.1:7788}"
AXON_PUBLIC_URL="${AXON_PUBLIC_URL:-}"
AXON_BASE_PATH="${AXON_BASE_PATH:-}"
AXON_SSH_HOST="${AXON_SSH_HOST:-}"
AXON_AUTH_MODE="${AXON_AUTH_MODE:-}"
AXON_ADMIN_TOKEN="${AXON_ADMIN_TOKEN:-}"
AXON_SERVICE_MODE="${AXON_SERVICE_MODE:-auto}" # auto | systemd | background | none
AXON_FEISHU_MODE="${AXON_FEISHU_MODE:-auto}"   # auto | qr | credentials | skip
FEISHU_BRAND="${FEISHU_BRAND:-feishu}"
FEISHU_APP_ID="${FEISHU_APP_ID:-}"
FEISHU_APP_SECRET="${FEISHU_APP_SECRET:-}"
FEISHU_OWNER_OPEN_ID="${FEISHU_OWNER_OPEN_ID:-}"
FEISHU_APP_NAME="${FEISHU_APP_NAME:-}"
FEISHU_APP_DESC="${FEISHU_APP_DESC:-}"
FEISHU_NO_WAIT="${FEISHU_NO_WAIT:-0}"
FEISHU_TIMEOUT="${FEISHU_TIMEOUT:-300}"
FEISHU_SEND_TEST="${FEISHU_SEND_TEST:-0}"

NON_INTERACTIVE=0
JSON_OUTPUT=0
DRY_RUN=0
DO_UNINSTALL=0
PURGE_DATA=0
FORCE_CONFIG=0
NO_PATH_UPDATE=0
EXPLICIT_LISTEN=0
EXPLICIT_PUBLIC_URL=0
EXPLICIT_BASE_PATH=0
EXPLICIT_SSH_HOST=0
EXPLICIT_AUTH_MODE=0

# Tracked runtime results for summary & --json output
RESOLVED_METHOD=""
RESOLVED_VERSION=""
INSTALLED_AXON_BIN=""
INSTALLED_AXOND_BIN=""
CONFIG_PATH=""
DAEMON_RUNNING="false"
DAEMON_SERVICE_MGR="none"
DAEMON_PID=""
DAEMON_LOG_FILE=""
HEALTH_URL=""
WEB_URL=""
FEISHU_RESULT_MODE="skip"
FEISHU_CONFIGURED="false"
FEISHU_BOT_READY="false"
FEISHU_BOT_RUNNING="false"
FEISHU_RESULT_APP_ID=""
FEISHU_RESULT_BOT_NAME=""
FEISHU_RESULT_QR_URL=""
FEISHU_RESULT_REG_ID=""
FEISHU_RESULT_STATUS="skipped"
FEISHU_RESULT_TEST_MSG_ID=""
FEISHU_RESULT_NEXT_ACTION=""
FEISHU_RESULT_ERROR=""
DETECTED_ENGINES=()

TMP_WORK_DIR=""

cleanup() {
  if [[ -n "${TMP_WORK_DIR}" && -d "${TMP_WORK_DIR}" ]]; then
    rm -rf -- "${TMP_WORK_DIR}"
  fi
}
trap cleanup EXIT

# ============================================================================
# Logging & Output Helpers (strict stdout cleanliness when --json is enabled)
# ============================================================================
is_tty() {
  [[ -t 0 && -t 1 ]]
}

log_out() {
  if [[ "${JSON_OUTPUT}" -eq 1 ]]; then
    printf '%s\n' "$*" >&2
  else
    printf '%s\n' "$*"
  fi
}

info() { log_out "▶ $*"; }
ok()   { log_out "✅ $*"; }
warn() { printf '⚠ %s\n' "$*" >&2; }

json_escape() {
  local s="$1"
  s="${s//\\/\\\\}"
  s="${s//\"/\\\"}"
  s="${s//$'\n'/\\n}"
  s="${s//$'\r'/\\r}"
  s="${s//$'\t'/\\t}"
  printf '%s' "${s}"
}

die() {
  local msg="$1"
  local code="${2:-1}"
  if [[ "${JSON_OUTPUT}" -eq 1 ]]; then
    printf '{"ok":false,"error":"%s","exit_code":%d}\n' "$(json_escape "${msg}")" "${code}"
  else
    printf '❌ ERROR: %s\n' "${msg}" >&2
  fi
  exit "${code}"
}

usage() {
  cat <<'EOF'
Axon One-Click Installer (Human & AI-Agent Friendly)

Usage:
  scripts/install.sh [options]

Install Source Options:
  --version <ver>             Version to install (default: latest, e.g. v0.1.0)
  --method <mode>             Install method: auto | github-release | npm-bin | npm | local | tarball | source
                              (default: auto -> github-release with npm-bin fallback, zero Node/Go dependency)
  --registry <url>            npm registry (default: https://registry.npmjs.org)
  --from-local <dir>          Install prebuilt axon & axond binaries from a local directory
  --tarball <file.tgz>        Install from a local release or axon-cli tarball
  --from-source               Build & install from current Axon git repository
  --bin-dir <dir>             Binary install directory (default: ~/.local/bin)
  --no-path                   Do not modify ~/.bashrc / ~/.zshrc / ~/.profile

Daemon & Config Options:
  --data-dir <dir>            Axon runtime data directory (default: ~/.axon)
  --listen <addr>             HTTP listen address (default: 127.0.0.1:7788; use 0.0.0.0:7788 in Docker)
  --public-url <url>          External Web URL embedded in Feishu cards (e.g. https://host/axon)
  --base-path <path>          Optional reverse-proxy subpath mount prefix (e.g. /axon)
  --ssh-host <host>           Optional SSH host alias shown in Web UI helper commands
  --auth-mode <mode>          Auth mode: none | token | feishu_sso | multi
  --admin-token <token>       Admin token (or set AXON_ADMIN_TOKEN env var)
  --force-config              Overwrite existing config.json instead of preserving it
  --service <mode>            Daemon manager: auto | systemd | background | none (default: auto)

Feishu Bot Initialization Options:
  --feishu <mode>             Feishu setup mode: auto | qr | credentials | skip
                              - auto: interactive menu on TTY; skip in --yes/--non-interactive unless app-id set
                              - qr: official Feishu one-click QR app creation (auto creates bot & WebSocket)
                              - credentials: bind existing App ID & App Secret
                              - skip: skip Feishu setup for now
  --feishu-brand <brand>      feishu | lark (default: feishu)
  --feishu-app-id <id>        Existing Feishu App ID (implies --feishu credentials)
  --feishu-app-secret <sec>   Existing Feishu App Secret (prefer FEISHU_APP_SECRET env var)
  --feishu-owner-open-id <id> Optional owner open_id for DM receipts & test message
  --feishu-app-name <name>    Preset bot name for QR creation (default: "{user}的 Axon 助手")
  --feishu-app-desc <desc>    Preset bot description for QR creation
  --feishu-no-wait            In QR mode, return qr_url + registration_id immediately without blocking (Agent-friendly)
  --feishu-timeout <sec>      Max seconds to wait for QR scan (default: 300)
  --feishu-send-test          Send a welcome test card after Feishu bot setup succeeds

Automation & Lifecycle Options:
  -y, --yes, --non-interactive  Never prompt for input (auto-enabled when stdin is not a TTY)
  --json                      Emit a single machine-readable JSON summary to stdout (logs go to stderr)
  --dry-run                   Show planned actions without making any changes
  --uninstall                 Stop axond and remove installed binaries & service unit
  --purge-data                With --uninstall, also delete --data-dir (DESTRUCTIVE)
  -h, --help                  Show this help message

Examples:
  # Human foolproof interactive install (includes Feishu QR wizard):
  bash scripts/install.sh

  # AI Agent non-interactive install with JSON output:
  bash scripts/install.sh --yes --json

  # AI Agent install + non-blocking Feishu QR creation (Agent shows qr_url to human):
  bash scripts/install.sh --yes --json --feishu qr --feishu-no-wait

  # Headless / CI / Docker install with existing Feishu credentials:
  FEISHU_APP_SECRET=xxx bash scripts/install.sh --yes --listen 0.0.0.0:7788 --feishu-app-id cli_xxx --json
EOF
}

require_arg() {
  if [[ "$2" -lt 2 ]]; then
    die "option $1 requires a value" 2
  fi
}

parse_args() {
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --version)              require_arg "$1" "$#"; AXON_VERSION="$2"; shift 2 ;;
      --method)               require_arg "$1" "$#"; AXON_INSTALL_METHOD="$2"; shift 2 ;;
      --registry)             require_arg "$1" "$#"; AXON_NPM_REGISTRY="$2"; shift 2 ;;
      --from-local)           require_arg "$1" "$#"; AXON_FROM_LOCAL="$2"; AXON_INSTALL_METHOD="local"; shift 2 ;;
      --tarball)              require_arg "$1" "$#"; AXON_TARBALL="$2"; AXON_INSTALL_METHOD="tarball"; shift 2 ;;
      --from-source)          AXON_INSTALL_METHOD="source"; shift ;;
      --bin-dir)              require_arg "$1" "$#"; AXON_BIN_DIR="$2"; shift 2 ;;
      --data-dir)             require_arg "$1" "$#"; AXON_DATA_DIR="$2"; shift 2 ;;
      --listen)               require_arg "$1" "$#"; AXON_LISTEN_ADDR="$2"; EXPLICIT_LISTEN=1; shift 2 ;;
      --public-url)           require_arg "$1" "$#"; AXON_PUBLIC_URL="$2"; EXPLICIT_PUBLIC_URL=1; shift 2 ;;
      --base-path)            require_arg "$1" "$#"; AXON_BASE_PATH="$2"; EXPLICIT_BASE_PATH=1; shift 2 ;;
      --ssh-host)             require_arg "$1" "$#"; AXON_SSH_HOST="$2"; EXPLICIT_SSH_HOST=1; shift 2 ;;
      --auth-mode)            require_arg "$1" "$#"; AXON_AUTH_MODE="$2"; EXPLICIT_AUTH_MODE=1; shift 2 ;;
      --admin-token)          require_arg "$1" "$#"; AXON_ADMIN_TOKEN="$2"; shift 2 ;;
      --service)              require_arg "$1" "$#"; AXON_SERVICE_MODE="$2"; shift 2 ;;
      --feishu)               require_arg "$1" "$#"; AXON_FEISHU_MODE="$2"; shift 2 ;;
      --feishu-brand)         require_arg "$1" "$#"; FEISHU_BRAND="$2"; shift 2 ;;
      --feishu-app-id)        require_arg "$1" "$#"; FEISHU_APP_ID="$2"; shift 2 ;;
      --feishu-app-secret)    require_arg "$1" "$#"; FEISHU_APP_SECRET="$2"; shift 2 ;;
      --feishu-owner-open-id) require_arg "$1" "$#"; FEISHU_OWNER_OPEN_ID="$2"; shift 2 ;;
      --feishu-app-name)      require_arg "$1" "$#"; FEISHU_APP_NAME="$2"; shift 2 ;;
      --feishu-app-desc)      require_arg "$1" "$#"; FEISHU_APP_DESC="$2"; shift 2 ;;
      --feishu-no-wait)       FEISHU_NO_WAIT=1; shift ;;
      --feishu-timeout)       require_arg "$1" "$#"; FEISHU_TIMEOUT="$2"; shift 2 ;;
      --feishu-send-test)     FEISHU_SEND_TEST=1; shift ;;
      -y|--yes|--non-interactive) NON_INTERACTIVE=1; shift ;;
      --json)                 JSON_OUTPUT=1; NON_INTERACTIVE=1; shift ;;
      --dry-run)              DRY_RUN=1; shift ;;
      --force-config)         FORCE_CONFIG=1; shift ;;
      --no-path)              NO_PATH_UPDATE=1; shift ;;
      --uninstall)            DO_UNINSTALL=1; shift ;;
      --purge-data)           PURGE_DATA=1; shift ;;
      -h|--help)              usage; exit 0 ;;
      *)                      die "unknown option: $1 (run with --help for usage)" 2 ;;
    esac
  done

  if ! is_tty; then
    NON_INTERACTIVE=1
  fi

  AXON_BIN_DIR="${AXON_BIN_DIR/#\~/${HOME}}"
  AXON_DATA_DIR="${AXON_DATA_DIR/#\~/${HOME}}"
  CONFIG_PATH="${AXON_DATA_DIR}/config.json"
  DAEMON_LOG_FILE="${AXON_DATA_DIR}/axond.log"
}

# ============================================================================
# Platform & JSON Utilities (Zero external dependency required!)
# ============================================================================
detect_platform() {
  local raw_os raw_arch
  raw_os="$(uname -s)"
  raw_arch="$(uname -m)"

  case "${raw_os}" in
    Linux)  TARGET_OS="linux" ;;
    Darwin) TARGET_OS="darwin" ;;
    *)      die "Unsupported OS: ${raw_os} (supported: Linux, macOS)" ;;
  esac

  case "${raw_arch}" in
    x86_64|amd64)   TARGET_ARCH="amd64" ;;
    arm64|aarch64)  TARGET_ARCH="arm64" ;;
    *)              die "Unsupported CPU architecture: ${raw_arch} (supported: amd64, arm64)" ;;
  esac

  PLATFORM_SUFFIX="${TARGET_OS}-${TARGET_ARCH}"
}

require_http_client() {
  if command -v curl >/dev/null 2>&1; then
    return 0
  fi
  die "curl is required but not installed. Please install curl and re-run."
}

# Extract a top-level string/bool/number value from JSON without requiring jq/python/node.
json_get_field() {
  local json_str="$1"
  local field="$2"

  if command -v python3 >/dev/null 2>&1; then
    JSON_INPUT="${json_str}" FIELD_NAME="${field}" python3 - <<'PY' 2>/dev/null || true
import json, os, sys
try:
    obj = json.loads(os.environ["JSON_INPUT"])
except Exception:
    sys.exit(0)
cur = obj
for part in os.environ["FIELD_NAME"].split("."):
    if isinstance(cur, dict) and part in cur:
        cur = cur[part]
    else:
        sys.exit(0)
if isinstance(cur, bool):
    print("true" if cur else "false")
elif cur is None:
    pass
else:
    print(str(cur))
PY
    return 0
  fi

  if command -v node >/dev/null 2>&1; then
    JSON_INPUT="${json_str}" FIELD_NAME="${field}" node -e '
try {
  let cur = JSON.parse(process.env.JSON_INPUT);
  for (const p of process.env.FIELD_NAME.split(".")) {
    if (cur && typeof cur === "object" && p in cur) cur = cur[p];
    else process.exit(0);
  }
  if (cur !== null && cur !== undefined) process.stdout.write(String(cur));
} catch {}
' 2>/dev/null || true
    return 0
  fi

  if command -v jq >/dev/null 2>&1; then
    printf '%s' "${json_str}" | jq -r ".${field} // empty" 2>/dev/null || true
    return 0
  fi

  # Pure POSIX awk fallback for leaf key (last path component)
  local leaf="${field##*.}"
  printf '%s' "${json_str}" | awk -v k="\"${leaf}\"" '
    {
      s = s $0
    }
    END {
      idx = index(s, k)
      if (idx == 0) exit 0
      rest = substr(s, idx + length(k))
      sub(/^[[:space:]]*:[[:space:]]*/, "", rest)
      if (substr(rest, 1, 1) == "\"") {
        rest = substr(rest, 2)
        out = ""
        i = 1
        n = length(rest)
        while (i <= n) {
          c = substr(rest, i, 1)
          if (c == "\\") {
            nxt = substr(rest, i + 1, 1)
            if (nxt == "u" && i + 5 <= n) {
              hex = tolower(substr(rest, i + 2, 4))
              if (hex == "0026")      { out = out "&"; i += 6; continue }
              else if (hex == "003c") { out = out "<"; i += 6; continue }
              else if (hex == "003e") { out = out ">"; i += 6; continue }
              else if (hex == "003d") { out = out "="; i += 6; continue }
              else if (hex == "002f") { out = out "/"; i += 6; continue }
              else if (hex == "002b") { out = out "+"; i += 6; continue }
              else if (hex == "0022") { out = out "\""; i += 6; continue }
              else if (hex == "005c") { out = out "\\"; i += 6; continue }
            }
            if (nxt == "n")      out = out "\n"
            else if (nxt == "r") out = out "\r"
            else if (nxt == "t") out = out "\t"
            else                 out = out nxt
            i += 2
            continue
          }
          if (c == "\"") break
          out = out c
          i++
        }
        print out
      } else {
        match(rest, /^[^,}\]]+/)
        val = substr(rest, RSTART, RLENGTH)
        gsub(/[[:space:]]+$/, "", val)
        if (val != "null") print val
      }
    }
  '
}

extract_listen_port() {
  local addr="$1"
  local port="${addr##*:}"
  if [[ -z "${port}" || "${port}" == "${addr}" ]]; then
    port="7788"
  fi
  printf '%s' "${port}"
}

generate_random_token() {
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -hex 24
  elif [[ -r /dev/urandom ]] && command -v od >/dev/null 2>&1; then
    od -An -N24 -tx1 /dev/urandom | tr -d ' \n'
  else
    date +%s%N | sha256sum 2>/dev/null | awk '{print substr($1,1,48)}' || printf 'axon_%s_%s' "$(date +%s)" "$$"
  fi
}

# ============================================================================
# Uninstall Flow
# ============================================================================
is_managed_axond_pid() {
  local pid="$1"
  [[ "${pid}" =~ ^[1-9][0-9]*$ ]] || return 1
  kill -0 "${pid}" 2>/dev/null || return 1
  local cmdline=""
  if [[ -r "/proc/${pid}/cmdline" ]]; then
    cmdline="$(tr '\0' ' ' < "/proc/${pid}/cmdline" 2>/dev/null || true)"
  else
    cmdline="$(ps -p "${pid}" -o args= 2>/dev/null || true)"
  fi
  [[ "${cmdline}" == *axond* ]]
}

stop_managed_pid_file() {
  local pid_file="$1"
  local label="${2:-axond}"
  [[ -f "${pid_file}" ]] || return 0
  local pid
  pid="$(tr -d '[:space:]' < "${pid_file}" 2>/dev/null || true)"
  if is_managed_axond_pid "${pid}"; then
    info "Stopping managed ${label} (PID ${pid})..."
    kill "${pid}" 2>/dev/null || true
    local _
    for _ in 1 2 3 4 5 6 7 8 9 10; do
      kill -0 "${pid}" 2>/dev/null || break
      sleep 0.5
    done
  fi
  rm -f -- "${pid_file}"
}

run_uninstall() {
  info "Uninstalling Axon..."

  # Stop systemd user service if present
  local unit_file="${HOME}/.config/systemd/user/axond.service"
  if command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; then
    if systemctl --user list-unit-files 2>/dev/null | grep -q '^axond\.service'; then
      info "Stopping systemd user service axond.service..."
      systemctl --user disable --now axond.service >/dev/null 2>&1 || true
    fi
  fi
  if [[ -f "${unit_file}" ]]; then
    rm -f -- "${unit_file}"
    systemctl --user daemon-reload >/dev/null 2>&1 || true
  fi

  # Stop background managed PID if present and verified to be axond
  stop_managed_pid_file "${AXON_DATA_DIR}/axond.pid" "axond process"

  # Remove installed binaries
  rm -f -- "${AXON_BIN_DIR}/axon" "${AXON_BIN_DIR}/axond"

  if [[ "${PURGE_DATA}" -eq 1 && -d "${AXON_DATA_DIR}" ]]; then
    warn "Purging Axon data directory: ${AXON_DATA_DIR}"
    rm -rf -- "${AXON_DATA_DIR}"
  fi

  if [[ "${JSON_OUTPUT}" -eq 1 ]]; then
    printf '{"ok":true,"action":"uninstall","bin_dir":"%s","data_dir":"%s","purged_data":%s}\n' \
      "$(json_escape "${AXON_BIN_DIR}")" \
      "$(json_escape "${AXON_DATA_DIR}")" \
      "$([[ "${PURGE_DATA}" -eq 1 ]] && echo "true" || echo "false")"
  else
    ok "Axon uninstalled from ${AXON_BIN_DIR}."
    if [[ "${PURGE_DATA}" -eq 0 && -d "${AXON_DATA_DIR}" ]]; then
      info "Data directory preserved at ${AXON_DATA_DIR} (pass --purge-data to delete it)."
    fi
  fi
  exit 0
}

# ============================================================================
# Binary Installation Helpers
# ============================================================================
atomic_install_binary() {
  local src="$1"
  local dst="$2"
  mkdir -p "$(dirname "${dst}")"
  local tmp_dst="${dst}.tmp.$$"
  cp -f "${src}" "${tmp_dst}"
  chmod 0755 "${tmp_dst}"
  mv -f "${tmp_dst}" "${dst}"
}

install_from_tarball_file() {
  local tgz_path="$1"
  [[ -f "${tgz_path}" ]] || die "Tarball not found: ${tgz_path}"
  command -v tar >/dev/null 2>&1 || die "tar is required to extract ${tgz_path}"

  TMP_WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/axon-install.XXXXXX")"
  info "Extracting axon & axond (${PLATFORM_SUFFIX}) from tarball..."
  tar -xzf "${tgz_path}" -C "${TMP_WORK_DIR}" \
    "package/binaries/axon-${PLATFORM_SUFFIX}" \
    "package/binaries/axond-${PLATFORM_SUFFIX}" 2>/dev/null \
    || tar -xzf "${tgz_path}" -C "${TMP_WORK_DIR}"

  local src_axon="${TMP_WORK_DIR}/package/binaries/axon-${PLATFORM_SUFFIX}"
  local src_axond="${TMP_WORK_DIR}/package/binaries/axond-${PLATFORM_SUFFIX}"
  [[ -f "${src_axon}" ]]  || die "Binary not found in tarball: package/binaries/axon-${PLATFORM_SUFFIX}"
  [[ -f "${src_axond}" ]] || die "Binary not found in tarball: package/binaries/axond-${PLATFORM_SUFFIX}"

  atomic_install_binary "${src_axon}" "${AXON_BIN_DIR}/axon"
  atomic_install_binary "${src_axond}" "${AXON_BIN_DIR}/axond"
  INSTALLED_AXON_BIN="${AXON_BIN_DIR}/axon"
  INSTALLED_AXOND_BIN="${AXON_BIN_DIR}/axond"
}

install_from_github_release() {
  require_http_client
  command -v tar >/dev/null 2>&1 || die "tar is required for github-release install"
  local tag="${AXON_VERSION}"
  if [[ "${tag}" == "latest" ]]; then
    local api_url="https://api.github.com/repos/${AXON_GITHUB_REPO}/releases/latest"
    info "Checking latest GitHub Release from ${api_url}..."
    local rel_json
    rel_json="$(curl -fsSL --retry 2 --connect-timeout 15 --max-time 30 -H "Accept: application/vnd.github+json" "${api_url}" 2>/dev/null || true)"
    tag="$(json_get_field "${rel_json}" "tag_name")"
    if [[ -z "${tag}" ]]; then
      return 1
    fi
  elif [[ ! "${tag}" =~ ^v ]]; then
    tag="v${tag}"
  fi

  local archive="axon-${tag}-${PLATFORM_SUFFIX}.tar.gz"
  local dl_url="https://github.com/${AXON_GITHUB_REPO}/releases/download/${tag}/${archive}"
  TMP_WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/axon-install.XXXXXX")"
  local tgz_file="${TMP_WORK_DIR}/${archive}"
  info "Downloading ${archive} from GitHub Releases..."
  if ! curl -fsSL --retry 3 --connect-timeout 15 --max-time 300 -o "${tgz_file}" "${dl_url}"; then
    return 1
  fi

  info "Extracting axon & axond binaries to ${AXON_BIN_DIR}..."
  tar -xzf "${tgz_file}" -C "${TMP_WORK_DIR}" || die "Failed to extract ${archive}"
  local src_axon="${TMP_WORK_DIR}/axon"
  local src_axond="${TMP_WORK_DIR}/axond"
  [[ -f "${src_axon}" && -f "${src_axond}" ]] || die "Release archive missing axon/axond binaries"

  RESOLVED_VERSION="${tag#v}"
  atomic_install_binary "${src_axon}" "${AXON_BIN_DIR}/axon"
  atomic_install_binary "${src_axond}" "${AXON_BIN_DIR}/axond"
  INSTALLED_AXON_BIN="${AXON_BIN_DIR}/axon"
  INSTALLED_AXOND_BIN="${AXON_BIN_DIR}/axond"
  return 0
}

install_from_npm_bin() {
  require_http_client
  command -v tar >/dev/null 2>&1 || die "tar is required for npm-bin install"
  local meta_url="${AXON_NPM_REGISTRY%/}/${AXON_NPM_PACKAGE}/${AXON_VERSION#v}"
  info "Fetching package metadata from ${meta_url}..."
  local meta_json
  meta_json="$(curl -fsSL --retry 3 --connect-timeout 15 --max-time 60 "${meta_url}")" \
    || die "Failed to fetch ${meta_url}. Check network access or use --from-source / --from-local."

  local tarball_url pkg_ver
  tarball_url="$(json_get_field "${meta_json}" "dist.tarball")"
  pkg_ver="$(json_get_field "${meta_json}" "version")"
  [[ -n "${tarball_url}" ]] || die "Could not parse dist.tarball from ${meta_url}"
  RESOLVED_VERSION="${pkg_ver}"

  TMP_WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/axon-install.XXXXXX")"
  local tgz_file="${TMP_WORK_DIR}/axon-cli.tgz"
  info "Downloading ${AXON_NPM_PACKAGE}@${pkg_ver:-${AXON_VERSION}} (${PLATFORM_SUFFIX})..."
  curl -fsSL --retry 3 --connect-timeout 15 --max-time 300 -o "${tgz_file}" "${tarball_url}" \
    || die "Failed to download ${tarball_url}"

  info "Extracting axon & axond binaries to ${AXON_BIN_DIR}..."
  tar -xzf "${tgz_file}" -C "${TMP_WORK_DIR}" \
    "package/binaries/axon-${PLATFORM_SUFFIX}" \
    "package/binaries/axond-${PLATFORM_SUFFIX}" \
    || die "Tarball missing binaries for ${PLATFORM_SUFFIX}"

  atomic_install_binary "${TMP_WORK_DIR}/package/binaries/axon-${PLATFORM_SUFFIX}" "${AXON_BIN_DIR}/axon"
  atomic_install_binary "${TMP_WORK_DIR}/package/binaries/axond-${PLATFORM_SUFFIX}" "${AXON_BIN_DIR}/axond"
  INSTALLED_AXON_BIN="${AXON_BIN_DIR}/axon"
  INSTALLED_AXOND_BIN="${AXON_BIN_DIR}/axond"
}

install_binaries() {
  local method="${AXON_INSTALL_METHOD}"
  if [[ "${method}" == "auto" ]]; then
    if install_from_github_release; then
      RESOLVED_METHOD="github-release"
      method="done"
    else
      warn "GitHub Release not available for ${AXON_VERSION}; falling back to npm-bin (${AXON_NPM_PACKAGE})..."
      method="npm-bin"
    fi
  fi
  if [[ "${method}" != "done" ]]; then
    RESOLVED_METHOD="${method}"
  fi

  case "${method}" in
    done)
      ;;

    github-release)
      install_from_github_release || die "Failed to install from GitHub Releases (${AXON_GITHUB_REPO}). Try --method npm-bin or --from-source."
      ;;

    npm-bin)
      install_from_npm_bin
      ;;

    npm)
      command -v npm >/dev/null 2>&1 || die "npm not found in PATH (use --method github-release for zero-Node installation)"
      local spec="${AXON_NPM_PACKAGE}@${AXON_VERSION#v}"
      info "Installing ${spec} via npm (${AXON_NPM_REGISTRY})..."
      if [[ "${JSON_OUTPUT}" -eq 1 ]]; then
        npm install -g "${spec}" --registry="${AXON_NPM_REGISTRY}" --no-audit --no-fund >&2
      else
        npm install -g "${spec}" --registry="${AXON_NPM_REGISTRY}" --no-audit --no-fund
      fi
      INSTALLED_AXON_BIN="$(command -v axon || true)"
      INSTALLED_AXOND_BIN="$(command -v axond || true)"
      [[ -n "${INSTALLED_AXON_BIN}" && -n "${INSTALLED_AXOND_BIN}" ]] \
        || die "npm install succeeded, but axon/axond not found in PATH. Check 'npm prefix -g'/bin."
      AXON_BIN_DIR="$(dirname "${INSTALLED_AXON_BIN}")"
      ;;

    local)
      [[ -n "${AXON_FROM_LOCAL}" ]] || die "--from-local <dir> is required for --method local"
      [[ -d "${AXON_FROM_LOCAL}" ]] || die "Local binary directory not found: ${AXON_FROM_LOCAL}"
      local src_axon="${AXON_FROM_LOCAL}/axon"
      local src_axond="${AXON_FROM_LOCAL}/axond"
      [[ -f "${src_axon}" ]]  || src_axon="${AXON_FROM_LOCAL}/axon-${PLATFORM_SUFFIX}"
      [[ -f "${src_axond}" ]] || src_axond="${AXON_FROM_LOCAL}/axond-${PLATFORM_SUFFIX}"
      [[ -f "${src_axon}" ]]  || die "axon binary not found in ${AXON_FROM_LOCAL}"
      [[ -f "${src_axond}" ]] || die "axond binary not found in ${AXON_FROM_LOCAL}"
      info "Installing prebuilt binaries from ${AXON_FROM_LOCAL} to ${AXON_BIN_DIR}..."
      atomic_install_binary "${src_axon}" "${AXON_BIN_DIR}/axon"
      atomic_install_binary "${src_axond}" "${AXON_BIN_DIR}/axond"
      INSTALLED_AXON_BIN="${AXON_BIN_DIR}/axon"
      INSTALLED_AXOND_BIN="${AXON_BIN_DIR}/axond"
      ;;

    tarball)
      [[ -n "${AXON_TARBALL}" ]] || die "--tarball <file.tgz> is required for --method tarball"
      install_from_tarball_file "${AXON_TARBALL}"
      ;;

    source)
      local script_dir repo_root go_cmd
      script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
      repo_root="$(cd "${script_dir}/.." && pwd)"
      [[ -f "${repo_root}/go.mod" && -d "${repo_root}/cmd/axond" ]] \
        || die "--from-source must be run inside an Axon git checkout"
      if [[ -x "${HOME}/.local/bin/mise" ]]; then
        go_cmd="${HOME}/.local/bin/mise exec -- go"
      elif command -v go >/dev/null 2>&1; then
        go_cmd="go"
      else
        die "Go toolchain not found for --from-source"
      fi
      if [[ ! -f "${repo_root}/web/dist/index.html" ]]; then
        command -v npm >/dev/null 2>&1 || die "npm is required to build web/dist when building from source"
        info "Building embedded Web UI (web/dist)..."
        (cd "${repo_root}/web" && npm install --no-audit --no-fund --registry="${AXON_NPM_REGISTRY}" >&2 && npm run build >&2)
      fi
      info "Compiling axon & axond from source (${repo_root})..."
      mkdir -p "${AXON_BIN_DIR}"
      (
        cd "${repo_root}"
        # shellcheck disable=SC2086
        ${go_cmd} build -o "${AXON_BIN_DIR}/axond.tmp.$$" ./cmd/axond
        # shellcheck disable=SC2086
        ${go_cmd} build -o "${AXON_BIN_DIR}/axon.tmp.$$" ./cmd/axon
      )
      chmod 0755 "${AXON_BIN_DIR}/axond.tmp.$$" "${AXON_BIN_DIR}/axon.tmp.$$"
      mv -f "${AXON_BIN_DIR}/axond.tmp.$$" "${AXON_BIN_DIR}/axond"
      mv -f "${AXON_BIN_DIR}/axon.tmp.$$" "${AXON_BIN_DIR}/axon"
      INSTALLED_AXON_BIN="${AXON_BIN_DIR}/axon"
      INSTALLED_AXOND_BIN="${AXON_BIN_DIR}/axond"
      ;;

    *)
      die "Unsupported --method: ${method} (expected: auto | github-release | npm-bin | npm | local | tarball | source)" 2
      ;;
  esac

  export PATH="${AXON_BIN_DIR}:${PATH}"
  local ver_out
  ver_out="$("${INSTALLED_AXON_BIN}" version 2>/dev/null || true)"
  if [[ -n "${ver_out}" ]]; then
    RESOLVED_VERSION="${ver_out}"
  fi
  ok "Installed binaries: ${INSTALLED_AXON_BIN} & ${INSTALLED_AXOND_BIN} (${RESOLVED_VERSION:-unknown})"
}

# ============================================================================
# PATH & Config Management
# ============================================================================
ensure_path_configured() {
  if [[ "${NO_PATH_UPDATE}" -eq 1 ]]; then
    return 0
  fi
  case ":${PATH}:" in
    *":${AXON_BIN_DIR}:"*) return 0 ;;
  esac

  local export_line="export PATH=\"${AXON_BIN_DIR}:\$PATH\""
  local marker="# Added by Axon installer"
  local rc_files=()
  [[ -n "${ZSH_VERSION:-}" || "${SHELL:-}" == *zsh ]] && rc_files+=("${HOME}/.zshrc")
  rc_files+=("${HOME}/.bashrc" "${HOME}/.profile")

  local updated=0
  local rc
  for rc in "${rc_files[@]}"; do
    if [[ -f "${rc}" ]]; then
      if ! grep -Fq "${AXON_BIN_DIR}" "${rc}" 2>/dev/null; then
        {
          printf '\n%s\n' "${marker}"
          printf '%s\n' "${export_line}"
        } >> "${rc}"
        updated=1
      else
        updated=1
      fi
      break
    fi
  done

  if [[ "${updated}" -eq 0 ]]; then
    {
      printf '%s\n' "${marker}"
      printf '%s\n' "${export_line}"
    } >> "${HOME}/.profile"
  fi
}

write_fresh_config() {
  local listen_addr="$1"
  local data_dir="$2"
  local auth_mode="${AXON_AUTH_MODE:-none}"
  local admin_token="${AXON_ADMIN_TOKEN}"

  if [[ ( "${auth_mode}" == "token" || "${auth_mode}" == "multi" ) && -z "${admin_token}" ]]; then
    admin_token="$(generate_random_token)"
    AXON_ADMIN_TOKEN="${admin_token}"
    info "Generated random AXON_ADMIN_TOKEN for auth.mode=${auth_mode} (saved to ${CONFIG_PATH} with mode 0600)"
  fi

  local tmp_cfg="${CONFIG_PATH}.tmp.$$"
  (
    umask 077
    {
      printf '{\n'
      printf '  "daemon": {\n'
      printf '    "listen_addr": "%s",\n' "$(json_escape "${listen_addr}")"
      printf '    "socket_path": "%s/axond.sock",\n' "$(json_escape "${data_dir}")"
      printf '    "data_dir": "%s",\n' "$(json_escape "${data_dir}")"
      printf '    "default_zone": "default"'
      if [[ -n "${AXON_SSH_HOST}" ]]; then
        printf ',\n    "ssh_host": "%s"' "$(json_escape "${AXON_SSH_HOST}")"
      fi
      if [[ -n "${AXON_PUBLIC_URL}" ]]; then
        printf ',\n    "public_url": "%s"' "$(json_escape "${AXON_PUBLIC_URL}")"
      fi
      if [[ -n "${AXON_BASE_PATH}" ]]; then
        printf ',\n    "base_path": "%s"' "$(json_escape "${AXON_BASE_PATH}")"
      fi
      printf '\n  },\n'
      printf '  "feishu": {\n'
      printf '    "bot": {\n'
      printf '      "enabled": false,\n'
      printf '      "app_id": "",\n'
      printf '      "app_secret_env": "FEISHU_APP_SECRET",\n'
      printf '      "brand": "%s",\n' "$(json_escape "${FEISHU_BRAND}")"
      printf '      "mode": "websocket"\n'
      printf '    }\n'
      printf '  },\n'
      printf '  "onecontext": {\n'
      printf '    "vault_dir": "%s/vault",\n' "$(json_escape "${data_dir}")"
      printf '    "skills_dir": "%s/skills",\n' "$(json_escape "${data_dir}")"
      printf '    "enable_history_indexer": true\n'
      printf '  },\n'
      printf '  "auth": {\n'
      printf '    "mode": "%s",\n' "$(json_escape "${auth_mode}")"
      printf '    "admin_token_env": "AXON_ADMIN_TOKEN"'
      if [[ -n "${admin_token}" ]]; then
        printf ',\n    "admin_token": "%s"' "$(json_escape "${admin_token}")"
      fi
      printf '\n  }\n'
      printf '}\n'
    } > "${tmp_cfg}"
    chmod 0600 "${tmp_cfg}"
  )
  mv -f "${tmp_cfg}" "${CONFIG_PATH}"
}

merge_existing_config_if_needed() {
  local needs_update=0
  if [[ "${EXPLICIT_LISTEN}" -eq 1 || "${EXPLICIT_PUBLIC_URL}" -eq 1 || "${EXPLICIT_BASE_PATH}" -eq 1 || "${EXPLICIT_SSH_HOST}" -eq 1 || "${EXPLICIT_AUTH_MODE}" -eq 1 || -n "${AXON_ADMIN_TOKEN}" ]]; then
    needs_update=1
  fi
  if [[ "${needs_update}" -eq 0 ]]; then
    return 0
  fi

  if command -v python3 >/dev/null 2>&1; then
    CFG_PATH="${CONFIG_PATH}" \
    CFG_EXPLICIT_LISTEN="${EXPLICIT_LISTEN}" CFG_LISTEN="${AXON_LISTEN_ADDR}" \
    CFG_EXPLICIT_PUBLIC_URL="${EXPLICIT_PUBLIC_URL}" CFG_PUBLIC_URL="${AXON_PUBLIC_URL}" \
    CFG_EXPLICIT_BASE_PATH="${EXPLICIT_BASE_PATH}" CFG_BASE_PATH="${AXON_BASE_PATH}" \
    CFG_EXPLICIT_SSH_HOST="${EXPLICIT_SSH_HOST}" CFG_SSH_HOST="${AXON_SSH_HOST}" \
    CFG_EXPLICIT_AUTH_MODE="${EXPLICIT_AUTH_MODE}" CFG_AUTH_MODE="${AXON_AUTH_MODE}" \
    CFG_ADMIN_TOKEN="${AXON_ADMIN_TOKEN}" \
    python3 - <<'PY'
import json, os
path = os.environ["CFG_PATH"]
with open(path, "r", encoding="utf-8") as f:
    cfg = json.load(f)
daemon = cfg.setdefault("daemon", {})
if os.environ["CFG_EXPLICIT_LISTEN"] == "1":
    daemon["listen_addr"] = os.environ["CFG_LISTEN"]
if os.environ["CFG_EXPLICIT_PUBLIC_URL"] == "1":
    daemon["public_url"] = os.environ["CFG_PUBLIC_URL"]
if os.environ["CFG_EXPLICIT_BASE_PATH"] == "1":
    daemon["base_path"] = os.environ["CFG_BASE_PATH"]
if os.environ["CFG_EXPLICIT_SSH_HOST"] == "1":
    daemon["ssh_host"] = os.environ["CFG_SSH_HOST"]
auth = cfg.setdefault("auth", {})
if os.environ["CFG_EXPLICIT_AUTH_MODE"] == "1":
    auth["mode"] = os.environ["CFG_AUTH_MODE"]
if os.environ["CFG_ADMIN_TOKEN"]:
    auth["admin_token"] = os.environ["CFG_ADMIN_TOKEN"]
tmp = f"{path}.tmp.{os.getpid()}"
fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
try:
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        json.dump(cfg, f, indent=2, ensure_ascii=False)
        f.write("\n")
    os.chmod(tmp, 0o600)
    os.replace(tmp, path)
except Exception:
    try:
        os.unlink(tmp)
    except OSError:
        pass
    raise
PY
    ok "Updated existing ${CONFIG_PATH} with explicit overrides."
  elif command -v node >/dev/null 2>&1; then
    CFG_PATH="${CONFIG_PATH}" \
    CFG_EXPLICIT_LISTEN="${EXPLICIT_LISTEN}" CFG_LISTEN="${AXON_LISTEN_ADDR}" \
    CFG_EXPLICIT_PUBLIC_URL="${EXPLICIT_PUBLIC_URL}" CFG_PUBLIC_URL="${AXON_PUBLIC_URL}" \
    CFG_EXPLICIT_BASE_PATH="${EXPLICIT_BASE_PATH}" CFG_BASE_PATH="${AXON_BASE_PATH}" \
    CFG_EXPLICIT_SSH_HOST="${EXPLICIT_SSH_HOST}" CFG_SSH_HOST="${AXON_SSH_HOST}" \
    CFG_EXPLICIT_AUTH_MODE="${EXPLICIT_AUTH_MODE}" CFG_AUTH_MODE="${AXON_AUTH_MODE}" \
    CFG_ADMIN_TOKEN="${AXON_ADMIN_TOKEN}" \
    node -e '
const fs = require("node:fs");
const p = process.env.CFG_PATH;
const cfg = JSON.parse(fs.readFileSync(p, "utf8"));
cfg.daemon = cfg.daemon || {};
if (process.env.CFG_EXPLICIT_LISTEN === "1") cfg.daemon.listen_addr = process.env.CFG_LISTEN;
if (process.env.CFG_EXPLICIT_PUBLIC_URL === "1") cfg.daemon.public_url = process.env.CFG_PUBLIC_URL;
if (process.env.CFG_EXPLICIT_BASE_PATH === "1") cfg.daemon.base_path = process.env.CFG_BASE_PATH;
if (process.env.CFG_EXPLICIT_SSH_HOST === "1") cfg.daemon.ssh_host = process.env.CFG_SSH_HOST;
cfg.auth = cfg.auth || {};
if (process.env.CFG_EXPLICIT_AUTH_MODE === "1") cfg.auth.mode = process.env.CFG_AUTH_MODE;
if (process.env.CFG_ADMIN_TOKEN) cfg.auth.admin_token = process.env.CFG_ADMIN_TOKEN;
const tmp = p + ".tmp." + process.pid;
try { fs.unlinkSync(tmp); } catch {}
const fd = fs.openSync(tmp, "wx", 0o600);
try {
  fs.writeFileSync(fd, JSON.stringify(cfg, null, 2) + "\n", "utf8");
} finally {
  fs.closeSync(fd);
}
fs.chmodSync(tmp, 0o600);
fs.renameSync(tmp, p);
'
    ok "Updated existing ${CONFIG_PATH} with explicit overrides."
  else
    warn "Existing ${CONFIG_PATH} preserved (install python3 or node to merge override flags into existing config, or pass --force-config)."
  fi
}

setup_config() {
  mkdir -p "${AXON_DATA_DIR}"
  if [[ ! -f "${CONFIG_PATH}" || "${FORCE_CONFIG}" -eq 1 ]]; then
    info "Writing initial Axon config to ${CONFIG_PATH}..."
    write_fresh_config "${AXON_LISTEN_ADDR}" "${AXON_DATA_DIR}"
    ok "Initialized ${CONFIG_PATH} (mode 0600)."
  else
    info "Existing config detected at ${CONFIG_PATH} (preserving user settings)."
    merge_existing_config_if_needed
    # Sync AXON_LISTEN_ADDR from existing config if user didn't pass --listen
    if [[ "${EXPLICIT_LISTEN}" -eq 0 ]]; then
      local existing_listen
      existing_listen="$(json_get_field "$(cat "${CONFIG_PATH}")" "daemon.listen_addr")"
      if [[ -n "${existing_listen}" ]]; then
        AXON_LISTEN_ADDR="${existing_listen}"
      fi
    fi
    # Sync admin token if needed for local health/feishu setup calls
    if [[ -z "${AXON_ADMIN_TOKEN}" ]]; then
      AXON_ADMIN_TOKEN="$(json_get_field "$(cat "${CONFIG_PATH}")" "auth.admin_token")"
    fi
  fi

  local port
  port="$(extract_listen_port "${AXON_LISTEN_ADDR}")"
  HEALTH_URL="http://127.0.0.1:${port}/healthz"
  WEB_URL="http://127.0.0.1:${port}${AXON_BASE_PATH}"

  # If using a non-default port, write ~/.axon/client.json so `axon status` works out of the box.
  if [[ "${port}" != "7788" && ! -f "${HOME}/.axon/client.json" ]]; then
    mkdir -p "${HOME}/.axon"
    printf '{\n  "addr": "http://127.0.0.1:%s"\n}\n' "$(json_escape "${port}")" > "${HOME}/.axon/client.json"
    chmod 0600 "${HOME}/.axon/client.json"
  fi
}

# ============================================================================
# Daemon Service Management & Health Check
# ============================================================================
has_systemd_user() {
  command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1
}

wait_for_health() {
  local url="$1"
  local max_wait="${2:-20}"
  local elapsed=0
  while [[ "${elapsed}" -lt "${max_wait}" ]]; do
    local resp
    resp="$(curl -fsS --connect-timeout 2 --max-time 3 "${url}" 2>/dev/null || true)"
    if [[ "${resp}" == *'"status":"ok"'* || "${resp}" == *'"status": "ok"'* ]]; then
      local pub_url
      pub_url="$(json_get_field "${resp}" "public_url")"
      if [[ -n "${pub_url}" ]]; then
        WEB_URL="${pub_url}"
      fi
      return 0
    fi
    sleep 1
    elapsed=$((elapsed + 1))
  done
  return 1
}

start_daemon_systemd() {
  local unit_dir="${HOME}/.config/systemd/user"
  local unit_file="${unit_dir}/axond.service"

  # Never silently hijack or hard-restart an already-active production axond.service
  # (which could drop active sessions or overwrite its config path with a custom --data-dir).
  if systemctl --user is-active --quiet axond.service 2>/dev/null; then
    if [[ -f "${unit_file}" ]] && ! grep -Fq -- "--config ${CONFIG_PATH}" "${unit_file}" 2>/dev/null; then
      warn "Global systemd axond.service is active with a different config; falling back to isolated background daemon for ${CONFIG_PATH}."
      start_daemon_background
      return 0
    fi
    if curl -fsS --connect-timeout 1 --max-time 2 "${HEALTH_URL}" 2>/dev/null | grep -q '"status"'; then
      warn "systemd axond.service is already active and healthy at ${HEALTH_URL}; keeping it untouched (use 'axon system upgrade' for zero-loss binary cutover)."
      DAEMON_SERVICE_MGR="systemd"
      DAEMON_PID="$(systemctl --user show --property MainPID --value axond.service 2>/dev/null || true)"
      DAEMON_RUNNING="true"
      return 0
    fi
  fi

  mkdir -p "${unit_dir}"
  cat > "${unit_file}" <<EOF
[Unit]
Description=Axon Personal Super Agent Control Plane Daemon
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=${INSTALLED_AXOND_BIN} --config ${CONFIG_PATH}
Restart=always
RestartSec=3
Environment=PATH=${AXON_BIN_DIR}:/usr/local/bin:/usr/bin:/bin:${HOME}/.local/bin
StandardOutput=append:${DAEMON_LOG_FILE}
StandardError=append:${DAEMON_LOG_FILE}

[Install]
WantedBy=default.target
EOF

  systemctl --user daemon-reload
  systemctl --user enable axond.service >/dev/null 2>&1 || true
  systemctl --user start axond.service
  DAEMON_SERVICE_MGR="systemd"
  DAEMON_PID="$(systemctl --user show --property MainPID --value axond.service 2>/dev/null || true)"
}

start_daemon_background() {
  local pid_file="${AXON_DATA_DIR}/axond.pid"

  # Gracefully stop prior installer-managed PID if verified to be axond
  stop_managed_pid_file "${pid_file}" "previously managed axond"

  # If an external/unmanaged axond is already healthy on the target port, keep it safe!
  if curl -fsS --connect-timeout 1 --max-time 2 "${HEALTH_URL}" 2>/dev/null | grep -q '"status"'; then
    warn "An existing axond instance is already responding at ${HEALTH_URL}; keeping it untouched (use 'axon system upgrade' for zero-loss upgrades)."
    DAEMON_SERVICE_MGR="existing"
    DAEMON_RUNNING="true"
    return 0
  fi

  mkdir -p "${AXON_DATA_DIR}"
  if command -v setsid >/dev/null 2>&1; then
    setsid "${INSTALLED_AXOND_BIN}" --config "${CONFIG_PATH}" >> "${DAEMON_LOG_FILE}" 2>&1 </dev/null &
  else
    nohup "${INSTALLED_AXOND_BIN}" --config "${CONFIG_PATH}" >> "${DAEMON_LOG_FILE}" 2>&1 </dev/null &
  fi
  DAEMON_PID="$!"
  printf '%s\n' "${DAEMON_PID}" > "${pid_file}"
  DAEMON_SERVICE_MGR="background"
}

start_and_verify_daemon() {
  local svc="${AXON_SERVICE_MODE}"
  if [[ "${svc}" == "auto" ]]; then
    if has_systemd_user; then
      svc="systemd"
    else
      svc="background"
    fi
  fi

  case "${svc}" in
    none)
      DAEMON_SERVICE_MGR="none"
      DAEMON_RUNNING="false"
      info "Skipping daemon startup (--service none). Start manually with: ${INSTALLED_AXOND_BIN} --config ${CONFIG_PATH}"
      return 0
      ;;
    systemd)
      has_systemd_user || die "--service systemd requested, but systemd --user is not available in this environment (use --service background)"
      info "Starting axond via systemd user service..."
      start_daemon_systemd
      ;;
    background)
      info "Starting axond as detached background daemon..."
      start_daemon_background
      ;;
    *)
      die "Unsupported --service mode: ${svc} (expected: auto | systemd | background | none)" 2
      ;;
  esac

  info "Waiting for axond health probe (${HEALTH_URL})..."
  if wait_for_health "${HEALTH_URL}" 20; then
    DAEMON_RUNNING="true"
    ok "axond is healthy at ${HEALTH_URL} (service=${DAEMON_SERVICE_MGR}${DAEMON_PID:+, pid=${DAEMON_PID}})"
  else
    if [[ -f "${DAEMON_LOG_FILE}" ]]; then
      warn "Recent axond logs (${DAEMON_LOG_FILE}):"
      tail -n 30 "${DAEMON_LOG_FILE}" >&2 || true
    fi
    die "axond failed to pass health check at ${HEALTH_URL} within 20s"
  fi
}

# ============================================================================
# Coding Agent CLI Detection
# ============================================================================
detect_coding_engines() {
  local extra_paths="${AXON_BIN_DIR}:${HOME}/.local/bin:/usr/local/bin:/opt/homebrew/bin"
  local search_path="${PATH}:${extra_paths}"
  local pair name bin
  for pair in "claude:claude" "codex:codex" "pi:pi" "gemini:gemini" "agy:agy" "deepseek:dsh"; do
    name="${pair%%:*}"
    bin="${pair##*:}"
    if PATH="${search_path}" command -v "${bin}" >/dev/null 2>&1; then
      DETECTED_ENGINES+=("${name}")
    fi
  done
}

# ============================================================================
# Integrated Feishu Bot Initialization
# ============================================================================
api_curl() {
  local method="$1"
  local path="$2"
  local payload="${3:-}"
  local port
  port="$(extract_listen_port "${AXON_LISTEN_ADDR}")"
  local url="http://127.0.0.1:${port}${path}"

  local -a curl_args=(-sS -w $'\n%{http_code}' -X "${method}" -H "Accept: application/json")
  local auth_cfg=""
  if [[ -n "${AXON_ADMIN_TOKEN}" ]]; then
    auth_cfg="$(mktemp "${TMPDIR:-/tmp}/axon-curl-auth.XXXXXX")"
    chmod 0600 "${auth_cfg}"
    printf 'header = "Authorization: Bearer %s"\n' "$(json_escape "${AXON_ADMIN_TOKEN}")" > "${auth_cfg}"
    curl_args+=(-K "${auth_cfg}")
  fi

  local rc=0
  if [[ -n "${payload}" ]]; then
    curl_args+=(-H "Content-Type: application/json" --data-binary @-)
    printf '%s' "${payload}" | curl "${curl_args[@]}" "${url}" || rc=$?
  else
    curl "${curl_args[@]}" "${url}" || rc=$?
  fi

  if [[ -n "${auth_cfg}" ]]; then
    rm -f -- "${auth_cfg}"
  fi
  return "${rc}"
}

render_qr_terminal() {
  local qr_url="$1"
  if [[ -n "${qr_url}" ]] && command -v qrencode >/dev/null 2>&1; then
    log_out ""
    if [[ "${JSON_OUTPUT}" -eq 1 ]]; then
      qrencode -t ANSIUTF8 -m 2 "${qr_url}" >&2 || true
    else
      qrencode -t ANSIUTF8 -m 2 "${qr_url}" || true
    fi
  fi
}

setup_feishu_qr() {
  FEISHU_RESULT_MODE="qr"
  local brand="${FEISHU_BRAND}"
  [[ "${brand}" == "lark" ]] || brand="feishu"

  local body
  body="{\"brand\":\"$(json_escape "${brand}")\""
  if [[ -n "${FEISHU_APP_NAME}" ]]; then
    body+=",\"app_name\":\"$(json_escape "${FEISHU_APP_NAME}")\""
  fi
  if [[ -n "${FEISHU_APP_DESC}" ]]; then
    body+=",\"app_desc\":\"$(json_escape "${FEISHU_APP_DESC}")\""
  fi
  body+="}"

  info "Starting official Feishu One-Click QR App Registration (brand=${brand})..."
  local raw http_code resp_body
  raw="$(api_curl POST "/api/v1/feishu/register/start" "${body}")" || die "Failed to contact axond Feishu registration API"
  http_code="${raw##*$'\n'}"
  resp_body="${raw%$'\n'*}"

  if [[ "${http_code}" -ge 300 ]]; then
    local err_msg
    err_msg="$(json_get_field "${resp_body}" "error")"
    FEISHU_RESULT_STATUS="failed"
    FEISHU_RESULT_ERROR="${err_msg:-HTTP ${http_code}}"
    die "Feishu QR registration failed: ${FEISHU_RESULT_ERROR}"
  fi

  FEISHU_RESULT_REG_ID="$(json_get_field "${resp_body}" "id")"
  FEISHU_RESULT_QR_URL="$(json_get_field "${resp_body}" "qr_url")"
  FEISHU_RESULT_STATUS="$(json_get_field "${resp_body}" "status")"
  local expire_in
  expire_in="$(json_get_field "${resp_body}" "expire_in")"

  if [[ "${FEISHU_NO_WAIT}" -eq 1 ]]; then
    FEISHU_RESULT_NEXT_ACTION="Scan QR URL in Feishu (${FEISHU_RESULT_QR_URL}) and poll: axon feishu register-status --id ${FEISHU_RESULT_REG_ID} --json"
    ok "Feishu QR registration initiated (id=${FEISHU_RESULT_REG_ID}, status=${FEISHU_RESULT_STATUS})"
    log_out "  QR URL : ${FEISHU_RESULT_QR_URL}"
    render_qr_terminal "${FEISHU_RESULT_QR_URL}"
    return 0
  fi

  log_out ""
  log_out "📱 请用飞书客户端扫描下方二维码，或直接打开授权链接（有效期 ${expire_in:-300}s）："
  log_out "   ${FEISHU_RESULT_QR_URL}"
  render_qr_terminal "${FEISHU_RESULT_QR_URL}"
  log_out "   （也可打开 Axon Web UI -> 飞书设置页扫码：${WEB_URL}）"
  info "Waiting for Feishu scan confirmation (timeout=${FEISHU_TIMEOUT}s)..."

  local elapsed=0
  while [[ "${elapsed}" -lt "${FEISHU_TIMEOUT}" ]]; do
    sleep 2
    elapsed=$((elapsed + 2))
    local poll_raw poll_code poll_body st
    poll_raw="$(api_curl GET "/api/v1/feishu/register/status?id=${FEISHU_RESULT_REG_ID}")" || continue
    poll_code="${poll_raw##*$'\n'}"
    poll_body="${poll_raw%$'\n'*}"
    [[ "${poll_code}" -lt 300 ]] || continue

    st="$(json_get_field "${poll_body}" "status")"
    FEISHU_RESULT_STATUS="${st}"
    case "${st}" in
      succeeded)
        FEISHU_CONFIGURED="true"
        FEISHU_RESULT_APP_ID="$(json_get_field "${poll_body}" "app_id")"
        local owner_id
        owner_id="$(json_get_field "${poll_body}" "owner_open_id")"

        # Fetch full bot status
        local st_raw st_body
        st_raw="$(api_curl GET "/api/v1/feishu/status" || true)"
        st_body="${st_raw%$'\n'*}"
        FEISHU_BOT_READY="$(json_get_field "${st_body}" "bot_ready")"
        FEISHU_BOT_RUNNING="$(json_get_field "${st_body}" "bot_running")"
        FEISHU_RESULT_BOT_NAME="$(json_get_field "${st_body}" "bot_name")"
        [[ "${FEISHU_BOT_READY}" == "true" ]] || FEISHU_BOT_READY="false"
        [[ "${FEISHU_BOT_RUNNING}" == "true" ]] || FEISHU_BOT_RUNNING="false"

        ok "Feishu bot created & connected! (app_id=${FEISHU_RESULT_APP_ID}, bot=${FEISHU_RESULT_BOT_NAME:-Axon})"
        if [[ "${FEISHU_SEND_TEST}" -eq 1 || "${NON_INTERACTIVE}" -eq 0 ]]; then
          send_feishu_test_card "${owner_id}"
        fi
        return 0
        ;;
      failed|expired|cancelled)
        FEISHU_RESULT_ERROR="$(json_get_field "${poll_body}" "error")"
        die "Feishu QR registration ${st}: ${FEISHU_RESULT_ERROR:-${st}}"
        ;;
    esac
  done

  api_curl POST "/api/v1/feishu/register/cancel" "{\"id\":\"$(json_escape "${FEISHU_RESULT_REG_ID}")\"}" >/dev/null 2>&1 || true
  FEISHU_RESULT_STATUS="timeout"
  die "Feishu QR registration timed out after ${FEISHU_TIMEOUT}s"
}

setup_feishu_credentials() {
  FEISHU_RESULT_MODE="credentials"
  local app_id="${FEISHU_APP_ID}"
  local app_secret="${FEISHU_APP_SECRET}"
  local owner_id="${FEISHU_OWNER_OPEN_ID}"
  local brand="${FEISHU_BRAND}"
  [[ "${brand}" == "lark" ]] || brand="feishu"

  if [[ -z "${app_id}" && "${NON_INTERACTIVE}" -eq 0 ]]; then
    printf '请输入飞书 App ID (例如 cli_xxxx): ' >&2
    read -r app_id
  fi
  if [[ -z "${app_secret}" && "${NON_INTERACTIVE}" -eq 0 ]]; then
    printf '请输入飞书 App Secret (输入时不回显): ' >&2
    read -rs app_secret
    printf '\n' >&2
  fi
  if [[ -z "${owner_id}" && "${NON_INTERACTIVE}" -eq 0 ]]; then
    printf '可选: 请输入你的飞书 Owner OpenID (直接回车跳过): ' >&2
    read -r owner_id
  fi

  [[ -n "${app_id}" ]]     || die "Feishu credentials mode requires --feishu-app-id (or FEISHU_APP_ID env)" 2
  [[ -n "${app_secret}" ]] || die "Feishu credentials mode requires --feishu-app-secret (or FEISHU_APP_SECRET env)" 2

  local payload
  payload="{\"app_id\":\"$(json_escape "${app_id}")\",\"app_secret\":\"$(json_escape "${app_secret}")\",\"brand\":\"$(json_escape "${brand}")\",\"bot_enabled\":true"
  if [[ -n "${owner_id}" ]]; then
    payload+=",\"owner_open_id\":\"$(json_escape "${owner_id}")\""
  fi
  if [[ -n "${AXON_PUBLIC_URL}" ]]; then
    payload+=",\"public_url\":\"$(json_escape "${AXON_PUBLIC_URL}")\""
  fi
  payload+="}"

  info "Binding Feishu bot credentials (app_id=${app_id}, brand=${brand})..."
  local raw http_code resp_body
  raw="$(api_curl POST "/api/v1/feishu/config" "${payload}")" || die "Failed to call /api/v1/feishu/config"
  http_code="${raw##*$'\n'}"
  resp_body="${raw%$'\n'*}"

  if [[ "${http_code}" -ge 300 ]]; then
    local err_msg
    err_msg="$(json_get_field "${resp_body}" "error")"
    FEISHU_RESULT_STATUS="failed"
    FEISHU_RESULT_ERROR="${err_msg:-HTTP ${http_code}}"
    die "Failed to configure Feishu bot: ${FEISHU_RESULT_ERROR}"
  fi

  FEISHU_CONFIGURED="true"
  FEISHU_RESULT_STATUS="configured"
  FEISHU_RESULT_APP_ID="$(json_get_field "${resp_body}" "app_id")"
  FEISHU_RESULT_BOT_NAME="$(json_get_field "${resp_body}" "bot_name")"
  FEISHU_BOT_READY="$(json_get_field "${resp_body}" "bot_ready")"
  FEISHU_BOT_RUNNING="$(json_get_field "${resp_body}" "bot_running")"
  [[ "${FEISHU_BOT_READY}" == "true" ]] || FEISHU_BOT_READY="false"
  [[ "${FEISHU_BOT_RUNNING}" == "true" ]] || FEISHU_BOT_RUNNING="false"

  ok "Feishu bot configured (app_id=${FEISHU_RESULT_APP_ID}, ready=${FEISHU_BOT_READY}, running=${FEISHU_BOT_RUNNING})"
  if [[ "${FEISHU_SEND_TEST}" -eq 1 ]]; then
    send_feishu_test_card "${owner_id}"
  fi
}

send_feishu_test_card() {
  local receive_id="${1:-}"
  info "Sending Feishu welcome test card..."
  local body
  body="{\"receive_id\":\"$(json_escape "${receive_id}")\"}"
  local raw http_code resp_body
  raw="$(api_curl POST "/api/v1/feishu/test" "${body}" || true)"
  http_code="${raw##*$'\n'}"
  resp_body="${raw%$'\n'*}"
  if [[ -n "${http_code}" && "${http_code}" -lt 300 ]]; then
    FEISHU_RESULT_TEST_MSG_ID="$(json_get_field "${resp_body}" "message_id")"
    ok "Feishu welcome test card sent (message_id=${FEISHU_RESULT_TEST_MSG_ID})"
  else
    local err_msg
    err_msg="$(json_get_field "${resp_body}" "error")"
    warn "Test card skipped/failed: ${err_msg:-HTTP ${http_code}}"
  fi
}

setup_feishu() {
  if [[ "${DAEMON_RUNNING}" != "true" ]]; then
    FEISHU_RESULT_MODE="skip"
    FEISHU_RESULT_STATUS="skipped_daemon_not_running"
    FEISHU_RESULT_NEXT_ACTION="Start axond and run: axon feishu setup"
    return 0
  fi

  local mode="${AXON_FEISHU_MODE}"
  if [[ "${mode}" == "auto" ]]; then
    if [[ -n "${FEISHU_APP_ID}" ]]; then
      mode="credentials"
    elif [[ "${NON_INTERACTIVE}" -eq 0 ]]; then
      # Check if Feishu is already configured before prompting
      local cur_raw cur_body cur_app
      cur_raw="$(api_curl GET "/api/v1/feishu/status" || true)"
      cur_body="${cur_raw%$'\n'*}"
      cur_app="$(json_get_field "${cur_body}" "app_id")"
      if [[ -n "${cur_app}" && "${cur_app}" != "cli_replace_me" ]]; then
        FEISHU_CONFIGURED="true"
        FEISHU_RESULT_MODE="existing"
        FEISHU_RESULT_STATUS="already_configured"
        FEISHU_RESULT_APP_ID="${cur_app}"
        FEISHU_RESULT_BOT_NAME="$(json_get_field "${cur_body}" "bot_name")"
        FEISHU_BOT_READY="$(json_get_field "${cur_body}" "bot_ready")"
        FEISHU_BOT_RUNNING="$(json_get_field "${cur_body}" "bot_running")"
        [[ "${FEISHU_BOT_READY}" == "true" ]] || FEISHU_BOT_READY="false"
        [[ "${FEISHU_BOT_RUNNING}" == "true" ]] || FEISHU_BOT_RUNNING="false"
        ok "Feishu bot already configured (app_id=${cur_app}, ready=${FEISHU_BOT_READY}). Skipping wizard."
        return 0
      fi

      log_out ""
      log_out "🤖 是否现在初始化飞书机器人？（支持在飞书私聊/群聊里直接指挥 Axon）"
      log_out "  [1] 扫码一键创建飞书机器人（推荐，30 秒自动建应用 + 配权限 + 开长连接）"
      log_out "  [2] 手动输入已有飞书应用 App ID / App Secret"
      log_out "  [3] 稍后配置（随时可运行 \`axon feishu setup\` 或在 Web UI 完成）"
      printf '请选择 [1/2/3] (默认 1): ' >&2
      local choice=""
      read -r choice || choice="3"
      case "${choice:-1}" in
        1) mode="qr" ;;
        2) mode="credentials" ;;
        *) mode="skip" ;;
      esac
    else
      mode="skip"
    fi
  fi

  case "${mode}" in
    qr)
      setup_feishu_qr
      ;;
    credentials)
      setup_feishu_credentials
      ;;
    skip)
      # Inspect existing status so JSON reports accurate state even on skip
      local st_raw st_body st_app
      st_raw="$(api_curl GET "/api/v1/feishu/status" || true)"
      st_body="${st_raw%$'\n'*}"
      st_app="$(json_get_field "${st_body}" "app_id")"
      if [[ -n "${st_app}" && "${st_app}" != "cli_replace_me" ]]; then
        FEISHU_CONFIGURED="true"
        FEISHU_RESULT_MODE="existing"
        FEISHU_RESULT_STATUS="already_configured"
        FEISHU_RESULT_APP_ID="${st_app}"
        FEISHU_RESULT_BOT_NAME="$(json_get_field "${st_body}" "bot_name")"
        FEISHU_BOT_READY="$(json_get_field "${st_body}" "bot_ready")"
        FEISHU_BOT_RUNNING="$(json_get_field "${st_body}" "bot_running")"
        [[ "${FEISHU_BOT_READY}" == "true" ]] || FEISHU_BOT_READY="false"
        [[ "${FEISHU_BOT_RUNNING}" == "true" ]] || FEISHU_BOT_RUNNING="false"
      else
        FEISHU_RESULT_MODE="skip"
        FEISHU_RESULT_STATUS="skipped"
        FEISHU_RESULT_NEXT_ACTION="Run 'axon feishu setup --qr' (or '--qr --no-wait --json' for Agents) or open ${WEB_URL}"
      fi
      ;;
    *)
      die "Unsupported --feishu mode: ${mode} (expected: auto | qr | credentials | skip)" 2
      ;;
  esac
}

# ============================================================================
# Dry-Run & Final Output Rendering
# ============================================================================
run_dry_run() {
  local eff_method="${AXON_INSTALL_METHOD}"
  [[ "${eff_method}" != "auto" ]] || eff_method="github-release"
  local eff_svc="${AXON_SERVICE_MODE}"
  if [[ "${eff_svc}" == "auto" ]]; then
    has_systemd_user && eff_svc="systemd" || eff_svc="background"
  fi
  local eff_feishu="${AXON_FEISHU_MODE}"
  if [[ "${eff_feishu}" == "auto" ]]; then
    if [[ -n "${FEISHU_APP_ID}" ]]; then
      eff_feishu="credentials"
    elif [[ "${NON_INTERACTIVE}" -eq 1 ]]; then
      eff_feishu="skip"
    else
      eff_feishu="interactive_prompt"
    fi
  fi

  if [[ "${JSON_OUTPUT}" -eq 1 ]]; then
    printf '{"ok":true,"dry_run":true,"platform":"%s","method":"%s","version":"%s","registry":"%s","bin_dir":"%s","data_dir":"%s","config_path":"%s","listen_addr":"%s","service":"%s","feishu_mode":"%s"}\n' \
      "$(json_escape "${PLATFORM_SUFFIX}")" \
      "$(json_escape "${eff_method}")" \
      "$(json_escape "${AXON_VERSION}")" \
      "$(json_escape "${AXON_NPM_REGISTRY}")" \
      "$(json_escape "${AXON_BIN_DIR}")" \
      "$(json_escape "${AXON_DATA_DIR}")" \
      "$(json_escape "${CONFIG_PATH}")" \
      "$(json_escape "${AXON_LISTEN_ADDR}")" \
      "$(json_escape "${eff_svc}")" \
      "$(json_escape "${eff_feishu}")"
  else
    cat <<EOF
Axon Installer Dry-Run Plan
  Platform         : ${PLATFORM_SUFFIX}
  Method           : ${eff_method} (version=${AXON_VERSION}, registry=${AXON_NPM_REGISTRY})
  Bin Dir          : ${AXON_BIN_DIR}
  Data Dir         : ${AXON_DATA_DIR}
  Config Path      : ${CONFIG_PATH}
  Listen Addr      : ${AXON_LISTEN_ADDR}
  Service Mgr      : ${eff_svc}
  Feishu Bot Mode  : ${eff_feishu}
No files were modified.
EOF
  fi
  exit 0
}

build_engines_json_array() {
  local out="["
  local first=1
  local e
  for e in "${DETECTED_ENGINES[@]+"${DETECTED_ENGINES[@]}"}"; do
    if [[ "${first}" -eq 0 ]]; then
      out+=","
    fi
    out+="\"$(json_escape "${e}")\""
    first=0
  done
  out+="]"
  printf '%s' "${out}"
}

emit_final_summary() {
  local engines_json
  engines_json="$(build_engines_json_array)"

  if [[ "${JSON_OUTPUT}" -eq 1 ]]; then
    printf '{'
    printf '"ok":true,'
    printf '"version":"%s",' "$(json_escape "${RESOLVED_VERSION}")"
    printf '"platform":"%s",' "$(json_escape "${PLATFORM_SUFFIX}")"
    printf '"install_method":"%s",' "$(json_escape "${RESOLVED_METHOD}")"
    printf '"axon_bin":"%s",' "$(json_escape "${INSTALLED_AXON_BIN}")"
    printf '"axond_bin":"%s",' "$(json_escape "${INSTALLED_AXOND_BIN}")"
    printf '"config_path":"%s",' "$(json_escape "${CONFIG_PATH}")"
    printf '"data_dir":"%s",' "$(json_escape "${AXON_DATA_DIR}")"
    printf '"daemon":{'
    printf '"running":%s,' "${DAEMON_RUNNING}"
    printf '"service_manager":"%s",' "$(json_escape "${DAEMON_SERVICE_MGR}")"
    printf '"pid":"%s",' "$(json_escape "${DAEMON_PID}")"
    printf '"listen_addr":"%s",' "$(json_escape "${AXON_LISTEN_ADDR}")"
    printf '"health_url":"%s",' "$(json_escape "${HEALTH_URL}")"
    printf '"web_url":"%s",' "$(json_escape "${WEB_URL}")"
    printf '"log_file":"%s"' "$(json_escape "${DAEMON_LOG_FILE}")"
    printf '},'
    printf '"feishu":{'
    printf '"mode":"%s",' "$(json_escape "${FEISHU_RESULT_MODE}")"
    printf '"configured":%s,' "${FEISHU_CONFIGURED}"
    printf '"bot_ready":%s,' "${FEISHU_BOT_READY}"
    printf '"bot_running":%s,' "${FEISHU_BOT_RUNNING}"
    printf '"brand":"%s",' "$(json_escape "${FEISHU_BRAND}")"
    printf '"app_id":"%s",' "$(json_escape "${FEISHU_RESULT_APP_ID}")"
    printf '"bot_name":"%s",' "$(json_escape "${FEISHU_RESULT_BOT_NAME}")"
    printf '"status":"%s",' "$(json_escape "${FEISHU_RESULT_STATUS}")"
    printf '"registration_id":"%s",' "$(json_escape "${FEISHU_RESULT_REG_ID}")"
    printf '"qr_url":"%s",' "$(json_escape "${FEISHU_RESULT_QR_URL}")"
    printf '"test_message_id":"%s",' "$(json_escape "${FEISHU_RESULT_TEST_MSG_ID}")"
    printf '"next_action":"%s"' "$(json_escape "${FEISHU_RESULT_NEXT_ACTION}")"
    printf '},'
    printf '"engines":%s,' "${engines_json}"
    printf '"next_steps":['
    printf '"%s status",' "$(json_escape "${INSTALLED_AXON_BIN}")"
    printf '"%s feishu setup --qr --no-wait --json",' "$(json_escape "${INSTALLED_AXON_BIN}")"
    printf '"Open Web UI: %s"' "$(json_escape "${WEB_URL}")"
    printf ']'
    printf '}\n'
    return 0
  fi

  local engines_display="none detected yet (install claude / codex / pi / gemini / agy / dsh anytime)"
  if [[ "${#DETECTED_ENGINES[@]}" -gt 0 ]]; then
    engines_display="${DETECTED_ENGINES[*]}"
  fi

  cat <<EOF

========================================================================
🎉 Axon Installation Complete!
========================================================================
  Version     : ${RESOLVED_VERSION:-unknown} (${PLATFORM_SUFFIX})
  Binaries    : ${INSTALLED_AXON_BIN}
                ${INSTALLED_AXOND_BIN}
  Config      : ${CONFIG_PATH}
  Daemon Log  : ${DAEMON_LOG_FILE}
  Web Console : ${WEB_URL}
  Healthcheck : ${HEALTH_URL} (running=${DAEMON_RUNNING}, mgr=${DAEMON_SERVICE_MGR})
  Engines     : ${engines_display}
  Feishu Bot  : status=${FEISHU_RESULT_STATUS}${FEISHU_RESULT_APP_ID:+ (app_id=${FEISHU_RESULT_APP_ID}, ready=${FEISHU_BOT_READY})}
EOF
  if [[ -n "${FEISHU_RESULT_QR_URL}" && "${FEISHU_RESULT_STATUS}" == "waiting_scan" ]]; then
    printf '  Feishu QR   : %s\n' "${FEISHU_RESULT_QR_URL}"
  fi
  cat <<EOF

Next steps:
  1. Reload PATH (if axon is not yet found in your current shell):
     export PATH="${AXON_BIN_DIR}:\$PATH"
  2. Check daemon status & discovered coding agent engines:
     axon status && axon engines list
  3. Optional — connect official Feishu / Lark Bot in 30 seconds:
     axon feishu setup --qr
  4. Start your first session:
     axon new --title "Hello Axon"
  5. Uninstall (preserves ~/.axon data by default):
     bash scripts/install.sh --uninstall
========================================================================
EOF
}

# ============================================================================
# Main Entrypoint
# ============================================================================
main() {
  parse_args "$@"
  detect_platform

  if [[ "${DO_UNINSTALL}" -eq 1 ]]; then
    run_uninstall
  fi
  if [[ "${DRY_RUN}" -eq 1 ]]; then
    run_dry_run
  fi

  info "Installing Axon (${PLATFORM_SUFFIX})..."
  install_binaries
  ensure_path_configured
  setup_config
  start_and_verify_daemon
  detect_coding_engines
  setup_feishu
  emit_final_summary
}

main "$@"
