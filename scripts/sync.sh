#!/usr/bin/env bash
# Sync local Axon repository changes to a remote dev machine via rsync.
set -euo pipefail

REMOTE_HOST="${1:-${AXON_REMOTE_HOST:-}}"
REMOTE_DIR="${2:-${AXON_REMOTE_DIR:-~/projects/axon}}"

if [[ -z "${REMOTE_HOST}" ]]; then
  echo "Usage: scripts/sync.sh <remote-ssh-host> [remote-dir]" >&2
  echo "   or: AXON_REMOTE_HOST=<host> scripts/sync.sh" >&2
  exit 2
fi

ssh "$REMOTE_HOST" "mkdir -p $REMOTE_DIR"
rsync -az --delete \
  --exclude='.git' \
  --exclude='.worktrees' \
  --exclude='node_modules' \
  --exclude='/bin' \
  --exclude='/dist' \
  --exclude='/output' \
  --exclude='.axon' \
  --exclude='.DS_Store' \
  ./ "${REMOTE_HOST}:${REMOTE_DIR}/"
