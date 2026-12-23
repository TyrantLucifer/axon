#!/usr/bin/env bash
# Open-Source Leak & Hygiene Audit Gate
# Fails loudly if any internal domains, private registries, proprietary protocols,
# personal devbox hosts, real corporate IDs, or unreleased model codenames appear
# in tracked repository files.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${REPO_ROOT}"

# Keep this script excluded from its own regex literals.
EXCLUDE_SELF=':!scripts/oss_audit.sh'

FORBIDDEN_PATTERNS=(
  'code\.byted\.org'
  'code-tx\.byted\.org'
  'bnpm\.byted\.org'
  'mirrors\.byted\.org'
  'bytedance\.net'
  'bytedance\.com'
  'byted\.org'
  '@byted/'
  'bytedcli'
  'dts-dev-112g-cn'
  'tianchao\.thatcher'
  'duxingqiang'
  'n37-079-086'
  'n37\.byted'
  '10\.37\.79\.86'
  '10\.8\.7\.222'
  '10\.8\.15\.209'
  'oc_1312aa106ade790c12a5c913d36d51b3'
  'ou_c13d2406dfc46dcd411cbc281f9bcfbc'
  '7709868467683380239'
  'f8a69f1719916z'
  'internal-api-lark-api'
  'feishuweb'
  'llmbox'
  'super-relay'
  'SUPER_RELAY_API_KEY'
  'LLMBOX_API_KEY'
  'LLMGW_SOURCE'
  'aidp_agent'
  'dataseek'
  'datainfra'
  'dorado'
  'oceanus'
  'merlin'
  'platform-datamanagement-'
  'gpt-6\.3-astra'
  'gpt-6\.2-sol'
  'gpt-6\.2-astra'
  'gemini-4-neon'
  'gemini-4-carbon'
  'gemini-4-hydrogen'
  'seed-serving-dev-test'
  'flux-island-hooks'
  'dsh-llmbox'
)

COMBINED_REGEX="$(IFS='|'; echo "${FORBIDDEN_PATTERNS[*]}")"

if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  HITS="$(git grep -inE "(${COMBINED_REGEX})" -- . "${EXCLUDE_SELF}" ':!bin/**' ':!dist/**' ':!web/dist/**' ':!web/node_modules/**' || true)"
else
  HITS="$(grep -rnIE "(${COMBINED_REGEX})" . --exclude-dir=.git --exclude-dir=node_modules --exclude-dir=bin --exclude-dir=dist --exclude=oss_audit.sh || true)"
fi

if [[ -n "${HITS}" ]]; then
  echo "OSS AUDIT FAILED: forbidden internal/proprietary references detected:" >&2
  echo "${HITS}" >&2
  exit 1
fi

if [[ -d "internal/feishuweb" ]]; then
  echo "OSS AUDIT FAILED: internal/feishuweb directory must not exist in open-source build" >&2
  exit 1
fi

if [[ -d ".codebase" ]]; then
  echo "OSS AUDIT FAILED: .codebase internal pipeline directory must not exist" >&2
  exit 1
fi

echo "OSS AUDIT PASSED: 0 forbidden references found."
