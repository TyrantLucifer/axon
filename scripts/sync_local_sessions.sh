#!/usr/bin/env bash
# Sync local Claude Code / Codex / Pi / Gemini CLI / Antigravity CLI / DeepSeek Harness session history to a remote Axon host.
set -euo pipefail

REMOTE_HOST="${AXON_REMOTE_HOST:-}"
if [[ -z "${REMOTE_HOST}" ]]; then
  echo "Usage: AXON_REMOTE_HOST=<ssh-host> bash scripts/sync_local_sessions.sh" >&2
  exit 2
fi
SOURCE_HOST="${AXON_SOURCE_HOST:-local}"
REMOTE_BASE="~/.axon/imported/${SOURCE_HOST}"
AXON_API="${AXON_API:-http://127.0.0.1:7788}"
INDEX_LIMIT="${AXON_INDEX_LIMIT:-1500}"

echo "▶ Syncing local agent history -> ${REMOTE_HOST}:${REMOTE_BASE}"
ssh "$REMOTE_HOST" "mkdir -p ${REMOTE_BASE}/{claude,codex,pi,gemini,agy,deepseek}"

sync_if_exists() {
  local label="$1"
  local local_dir="$2"
  local remote_sub="$3"
  shift 3
  if [ ! -d "$local_dir" ]; then
    echo "  - [${label}] directory not found (${local_dir}), skipping"
    return 0
  fi
  echo "  - [${label}] syncing ${local_dir} ..."
  rsync -az --prune-empty-dirs "$@" "${local_dir}/" "${REMOTE_HOST}:${REMOTE_BASE}/${remote_sub}/"
}

sync_if_exists "claude" "$HOME/.claude/projects" "claude" \
  --include='*/' --include='*.jsonl' --exclude='*'

sync_if_exists "codex" "$HOME/.codex/sessions" "codex" \
  --include='*/' --include='*.jsonl' --include='*.jsonl.zst' --exclude='*'

sync_if_exists "pi" "$HOME/.pi/agent/sessions" "pi" \
  --include='*/' --include='*.jsonl' --exclude='*'

sync_if_exists "gemini" "$HOME/.gemini/tmp" "gemini" \
  --include='*/' --include='chats/***' --include='*.json' --exclude='*'

sync_if_exists "agy" "$HOME/.gemini/antigravity/brain" "agy" \
  --include='*/' --include='.system_generated/' --include='.system_generated/logs/' \
  --include='transcript_full.jsonl' --include='transcript.jsonl' --exclude='*'

sync_if_exists "agy-cli" "$HOME/.gemini/antigravity-cli/brain" "agy" \
  --include='*/' --include='.system_generated/' --include='.system_generated/logs/' \
  --include='transcript_full.jsonl' --include='transcript.jsonl' --exclude='*'

sync_if_exists "deepseek" "$HOME/.dsh/sessions" "deepseek" \
  --include='*/' --include='*.jsonl' --include='*.jsonl.zstd' --exclude='*'

echo "▶ Triggering remote session index refresh..."
ssh "$REMOTE_HOST" "curl -fsS -X POST '${AXON_API}/api/v1/external-sessions/sync?limit=${INDEX_LIMIT}'" || true
echo ""
echo "✅ Sync complete."
