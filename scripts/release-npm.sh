#!/usr/bin/env bash
# Build Web UI + cross-compile axon & axond (darwin/arm64, linux/amd64, linux/arm64),
# stage, smoke-test, and optionally publish `@tyrantlucifer/axon-cli` to npm.
#
# Auth (in --publish mode):
#   - NPM_TOKEN environment variable, OR
#   - existing ~/.npmrc login session
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
cd "${REPO_ROOT}"

MODE="pack"
if [[ "${1:-}" == "--publish" ]]; then
  MODE="publish"
elif [[ "${1:-}" == "--pack" || -z "${1:-}" ]]; then
  MODE="pack"
else
  echo "Usage: scripts/release-npm.sh [--pack | --publish]" >&2
  exit 2
fi

REGISTRY="${NPM_REGISTRY:-https://registry.npmjs.org}"
REQUIRED_GO_VERSION="${AXON_GO_VERSION:-go1.23.10}"

ensure_go_toolchain() {
  if [[ -n "${GO_BIN:-}" ]]; then
    GO_BIN="${GO_BIN/#\~/${HOME}}"
    return 0
  fi
  if command -v go >/dev/null 2>&1; then
    local cur
    cur="$(GOTOOLCHAIN=local go env GOVERSION 2>/dev/null || true)"
    if [[ "${cur}" =~ ^go1\.(2[3-9]|[3-9][0-9]) ]]; then
      GO_BIN="go"
      return 0
    fi
  fi
  if [[ -x "${HOME}/.local/bin/mise" ]]; then
    GO_BIN="${HOME}/.local/bin/mise exec -- go"
    return 0
  fi

  local host_os host_arch archive install_root install_dir tmp_dir url
  case "$(uname -s)" in
    Linux) host_os="linux" ;;
    Darwin) host_os="darwin" ;;
    *) echo "unsupported build host OS: $(uname -s)" >&2; exit 1 ;;
  esac
  case "$(uname -m)" in
    x86_64|amd64) host_arch="amd64" ;;
    arm64|aarch64) host_arch="arm64" ;;
    *) echo "unsupported build host arch: $(uname -m)" >&2; exit 1 ;;
  esac

  install_root="${TMPDIR:-/tmp}/axon-go-toolchain"
  install_dir="${install_root}/${REQUIRED_GO_VERSION}-${host_os}-${host_arch}"
  if [[ ! -x "${install_dir}/bin/go" ]]; then
    archive="${REQUIRED_GO_VERSION}.${host_os}-${host_arch}.tar.gz"
    tmp_dir="$(mktemp -d "${TMPDIR:-/tmp}/axon-go-dl.XXXXXX")"
    mkdir -p "${install_root}"
    local downloaded=0
    for base in "https://go.dev/dl" "https://dl.google.com/go"; do
      url="${base}/${archive}"
      echo "▶ Downloading ${archive} from ${url}..."
      if curl -fsSL --retry 3 --connect-timeout 15 --max-time 300 -o "${tmp_dir}/${archive}" "${url}"; then
        downloaded=1
        break
      fi
    done
    if ((downloaded == 0)); then
      rm -rf "${tmp_dir}"
      echo "failed to download ${archive}" >&2
      exit 1
    fi
    tar -C "${tmp_dir}" -xzf "${tmp_dir}/${archive}"
    rm -rf "${install_dir}"
    mv "${tmp_dir}/go" "${install_dir}"
    rm -rf "${tmp_dir}"
  fi
  export GOROOT="${install_dir}"
  export PATH="${GOROOT}/bin:${PATH}"
  export GOTOOLCHAIN=local
  GO_BIN="${install_dir}/bin/go"
  echo "▶ Using $(${GO_BIN} version)"
}

resolve_version() {
  if [[ -n "${AXON_VERSION:-}" ]]; then
    echo "${AXON_VERSION#v}"
    return
  fi
  local tag=""
  tag="$(git describe --tags --exact-match HEAD 2>/dev/null || true)"
  if [[ -n "${tag}" ]]; then
    if [[ ! "${tag}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+ ]]; then
      echo "Git tag must be a v-prefixed SemVer (e.g. v0.1.0), got: ${tag}" >&2
      exit 1
    fi
    echo "${tag#v}"
    return
  fi
  node -p 'require("./npm/package.json").version'
}

ensure_go_toolchain
VERSION="$(resolve_version)"
PKG_NAME="$(node -p 'require("./npm/package.json").name')"
PKG_SCOPE="${PKG_NAME%%/*}"
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo dev)"
BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

echo "▶ Building embedded Web UI (web/dist)..."
(
  cd "${REPO_ROOT}/web"
  npm install --no-audit --no-fund --registry="${REGISTRY}"
  npm run build
)

STAGE_DIR="${REPO_ROOT}/dist/npm-stage"
rm -rf "${STAGE_DIR}"
mkdir -p "${STAGE_DIR}/bin" "${STAGE_DIR}/binaries"

cp "${REPO_ROOT}/npm/package.json" "${STAGE_DIR}/package.json"
cp "${REPO_ROOT}/npm/platform.js" "${STAGE_DIR}/platform.js"
cp "${REPO_ROOT}/npm/install.js" "${STAGE_DIR}/install.js"
cp "${REPO_ROOT}/scripts/install.sh" "${STAGE_DIR}/install.sh"
cp "${REPO_ROOT}/npm/bin/cli.js" "${STAGE_DIR}/bin/cli.js"
cp "${REPO_ROOT}/npm/bin/axond.js" "${STAGE_DIR}/bin/axond.js"
cp "${REPO_ROOT}/LICENSE" "${STAGE_DIR}/LICENSE"
cp "${REPO_ROOT}/README.md" "${STAGE_DIR}/README.md"
chmod 0755 "${STAGE_DIR}/bin/cli.js" "${STAGE_DIR}/bin/axond.js" "${STAGE_DIR}/install.js" "${STAGE_DIR}/install.sh"

node - "${STAGE_DIR}/package.json" "${VERSION}" "${COMMIT}" <<'NODE'
const fs = require("node:fs");
const [pkgPath, version, commit] = process.argv.slice(2);
const pkg = JSON.parse(fs.readFileSync(pkgPath, "utf8"));
pkg.version = version.replace(/^v/, "");
pkg.axonSourceCommit = commit;
fs.writeFileSync(pkgPath, JSON.stringify(pkg, null, 2) + "\n", { mode: 0o644 });
NODE

LDFLAGS="-s -w"
LDFLAGS+=" -X github.com/TyrantLucifer/axon/internal/version.Version=${VERSION}"
LDFLAGS+=" -X github.com/TyrantLucifer/axon/internal/version.Commit=${COMMIT}"
LDFLAGS+=" -X github.com/TyrantLucifer/axon/internal/version.BuildTime=${BUILD_TIME}"

TARGETS=(
  "darwin arm64 darwin-arm64"
  "linux amd64 linux-amd64"
  "linux arm64 linux-arm64"
)

for target in "${TARGETS[@]}"; do
  read -r target_os target_arch suffix <<<"${target}"
  echo "▶ Building axon & axond (${target_os}/${target_arch})..."
  CGO_ENABLED=0 GOOS="${target_os}" GOARCH="${target_arch}" \
    ${GO_BIN} build -trimpath -buildvcs=false -ldflags "${LDFLAGS}" \
    -o "${STAGE_DIR}/binaries/axon-${suffix}" ./cmd/axon
  CGO_ENABLED=0 GOOS="${target_os}" GOARCH="${target_arch}" \
    ${GO_BIN} build -trimpath -buildvcs=false -ldflags "${LDFLAGS}" \
    -o "${STAGE_DIR}/binaries/axond-${suffix}" ./cmd/axond
  chmod 0755 "${STAGE_DIR}/binaries/axon-${suffix}" "${STAGE_DIR}/binaries/axond-${suffix}"
done

echo "▶ Running npm wrapper unit tests..."
(cd "${REPO_ROOT}/npm" && npm test)

echo "▶ Smoke-testing staged CLI & Daemon wrappers..."
(cd "${STAGE_DIR}" && node bin/cli.js version && node bin/axond.js --version)

TARBALL="$(cd "${STAGE_DIR}" && npm pack --ignore-scripts --pack-destination "${REPO_ROOT}/dist" | tail -n 1)"
echo "▶ Packed tarball: dist/${TARBALL}"
ls -lh "${REPO_ROOT}/dist/${TARBALL}"

SMOKE_DIR="$(mktemp -d "${TMPDIR:-/tmp}/axon-npm-smoke.XXXXXX")"
NPMRC=""
cleanup() {
  rm -rf -- "${SMOKE_DIR}"
  if [[ -n "${NPMRC}" ]]; then
    rm -f -- "${NPMRC}"
  fi
}
trap cleanup EXIT

npm install --prefix "${SMOKE_DIR}" "${REPO_ROOT}/dist/${TARBALL}" >/dev/null
"${SMOKE_DIR}/node_modules/.bin/axon" version
"${SMOKE_DIR}/node_modules/.bin/axond" --version
echo "✅ Isolated npm install smoke test passed (axon + axond)!"

if [[ "${MODE}" != "publish" ]]; then
  exit 0
fi

if [[ -n "${NPM_TOKEN:-}" ]]; then
  NPMRC="$(mktemp "${TMPDIR:-/tmp}/axon-npmrc.XXXXXX")"
  chmod 0600 "${NPMRC}"
  node - "${NPMRC}" "${REGISTRY}" "${PKG_SCOPE}" <<'NODE'
const fs = require("node:fs");
const [outPath, registry, scope] = process.argv.slice(2);
const host = new URL(registry).host;
const lines = [`registry=${registry}`];
if (scope && scope.startsWith("@")) {
  lines.push(`${scope}:registry=${registry}`);
}
lines.push(`//${host}/:_authToken=${process.env.NPM_TOKEN}`);
fs.writeFileSync(outPath, lines.join("\n") + "\n", { mode: 0o644 });
NODE
  chmod 0600 "${NPMRC}"
  export NPM_CONFIG_USERCONFIG="${NPMRC}"
  unset NPM_TOKEN
fi

echo "▶ Verifying npm auth on ${REGISTRY}..."
npm whoami --registry="${REGISTRY}"

if npm view "${PKG_NAME}@${VERSION}" version --registry="${REGISTRY}" >/dev/null 2>&1; then
  echo "⚠ ${PKG_NAME}@${VERSION} is already published on ${REGISTRY}; skipping duplicate publish."
  exit 0
fi

echo "▶ Publishing ${PKG_NAME}@${VERSION} to ${REGISTRY}..."
(cd "${STAGE_DIR}" && npm publish --access public --registry="${REGISTRY}")

PUBLISHED_VER="$(npm view "${PKG_NAME}@latest" version --registry="${REGISTRY}" || true)"
echo "✅ Published ${PKG_NAME}@${VERSION} to ${REGISTRY} (latest=${PUBLISHED_VER})"
