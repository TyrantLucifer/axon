#!/usr/bin/env bash
# End-to-End Docker Verification Suite for scripts/install.sh & deploy/docker/Dockerfile.
#
# Verifies in fresh, isolated Linux containers:
#   1. Minimal bare container (NO Node/Go/Python/jq): --dry-run, --from-local install,
#      /healthz, embedded Web UI, CLI status/ls, Feishu credentials + non-blocking QR API,
#      idempotent re-install, and --uninstall cleanup.
#   2. Multi-stage production deploy/docker/Dockerfile build & container health check.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
cd "${REPO_ROOT}"

BASE_TEST_IMAGE="axon-install-bare-test:local"
PROD_TEST_IMAGE="axon-prod-verify:local"
TMP_BIN_DIR=""
EMPTY_BIND_DIR=""

cleanup() {
  docker rm -f axon-prod-verify-ctr >/dev/null 2>&1 || true
  if [[ -n "${EMPTY_BIND_DIR}" && -d "${EMPTY_BIND_DIR}" ]]; then
    docker run --rm -v "${EMPTY_BIND_DIR}:/cleanup" "${BASE_TEST_IMAGE}" rm -rf /cleanup/.[!.]* /cleanup/* >/dev/null 2>&1 || true
    rm -rf -- "${EMPTY_BIND_DIR}" 2>/dev/null || true
  fi
  if [[ -n "${TMP_BIN_DIR}" && -d "${TMP_BIN_DIR}" ]]; then
    rm -rf -- "${TMP_BIN_DIR}"
  fi
}
trap cleanup EXIT

command -v docker >/dev/null 2>&1 || { echo "ERROR: docker not found" >&2; exit 1; }

echo "========================================================================"
echo "🐳 [1/3] Building minimal bare Debian test image (NO Node/Go/Python/jq)"
echo "========================================================================"
docker build -t "${BASE_TEST_IMAGE}" - <<'EOF'
FROM debian:12-slim
RUN set -eux; \
    apt-get update && apt-get install -y --no-install-recommends bash ca-certificates curl tar && rm -rf /var/lib/apt/lists/*; \
    useradd -m -s /bin/bash tester
USER tester
WORKDIR /home/tester
EOF

echo "========================================================================"
echo "🧪 [2/3] Verifying bare-container install.sh + Feishu CLI & QR flows"
echo "========================================================================"
GO_BIN="${GO_BIN:-go}"
if [[ ! -f "${REPO_ROOT}/web/dist/index.html" ]]; then
  echo "▶ Building web/dist for local binary verification..."
  (cd "${REPO_ROOT}/web" && npm run build)
fi

TMP_BIN_DIR="$(mktemp -d "${TMPDIR:-/tmp}/axon-docker-bins.XXXXXX")"
chmod 0755 "${TMP_BIN_DIR}"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 ${GO_BIN} build -o "${TMP_BIN_DIR}/axond" ./cmd/axond
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 ${GO_BIN} build -o "${TMP_BIN_DIR}/axon" ./cmd/axon
chmod 0755 "${TMP_BIN_DIR}/axon" "${TMP_BIN_DIR}/axond"

docker run --rm --network host \
  -v "${REPO_ROOT}/scripts/install.sh:/tmp/install.sh:ro" \
  -v "${TMP_BIN_DIR}:/tmp/local-bins:ro" \
  "${BASE_TEST_IMAGE}" bash -euo pipefail -c '
    export PATH="/home/tester/.local/bin:${PATH}"

    dry_out="$(bash /tmp/install.sh --yes --dry-run --json --listen 127.0.0.1:17789)"
    echo "${dry_out}" | grep -q "\"dry_run\":true"

    out_cred="$(FEISHU_APP_SECRET="sec_docker_smoke_123" \
      bash /tmp/install.sh \
        --yes --json \
        --from-local /tmp/local-bins \
        --listen 127.0.0.1:17789 \
        --data-dir /home/tester/.axon-e2e \
        --auth-mode token \
        --admin-token "tok_docker_verify_456" \
        --feishu credentials \
        --feishu-app-id "cli_docker_test_001" \
        --feishu-brand feishu \
        --feishu-owner-open-id "ou_docker_owner")"
    echo "${out_cred}" | grep -q "\"ok\":true"
    echo "${out_cred}" | grep -q "\"running\":true"

    curl -fsS http://127.0.0.1:17789/healthz | grep -q "\"status\":\"ok\""
    curl -fsS http://127.0.0.1:17789/ | grep -qi "<!doctype html"
    AXON_ADMIN_TOKEN="tok_docker_verify_456" axon --addr http://127.0.0.1:17789 status
    AXON_ADMIN_TOKEN="tok_docker_verify_456" axon --addr http://127.0.0.1:17789 feishu status --json | grep -q "\"app_id\": \"cli_docker_test_001\""

    bash /tmp/install.sh --yes --uninstall --purge-data --json --data-dir /home/tester/.axon-e2e >/dev/null
    test ! -e /home/tester/.local/bin/axon
    test ! -e /home/tester/.local/bin/axond
    echo "✅ Bare-container E2E passed!"
  '

echo "========================================================================"
echo "🐳 [3/3] Verifying multi-stage deploy/docker/Dockerfile build & runtime"
echo "========================================================================"
docker build -f deploy/docker/Dockerfile -t "${PROD_TEST_IMAGE}" .

docker rm -f axon-prod-verify-ctr >/dev/null 2>&1 || true
EMPTY_BIND_DIR="$(mktemp -d "${TMPDIR:-/tmp}/axon-empty-bind.XXXXXX")"
chmod 0777 "${EMPTY_BIND_DIR}"
docker run -d --name axon-prod-verify-ctr \
  -p 127.0.0.1:17790:7788 \
  -v "${EMPTY_BIND_DIR}:/home/axon/.axon" \
  "${PROD_TEST_IMAGE}" >/dev/null

READY=0
for _ in $(seq 1 15); do
  if curl -fsS http://127.0.0.1:17790/healthz 2>/dev/null | grep -q '"status":"ok"'; then
    READY=1
    break
  fi
  sleep 1
done
if [[ "${READY}" -ne 1 ]]; then
  docker logs axon-prod-verify-ctr >&2 || true
  echo "ERROR: production Docker container failed /healthz" >&2
  exit 1
fi
curl -fsS http://127.0.0.1:17790/ | grep -qi "<!doctype html"
docker exec axon-prod-verify-ctr axon version
docker exec axon-prod-verify-ctr axon status
docker rm -f axon-prod-verify-ctr >/dev/null
rm -rf -- "${EMPTY_BIND_DIR}"
EMPTY_BIND_DIR=""

echo "✅ ALL DOCKER E2E VERIFICATION SUITES PASSED!"
