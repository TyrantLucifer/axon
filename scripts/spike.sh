#!/usr/bin/env bash
set -euo pipefail

echo "=== 1. Toolchains ==="
echo -n "Go:   " && (go version 2>/dev/null || echo "missing")
echo -n "Node: " && (node -v 2>/dev/null || echo "missing")
echo -n "npm:  " && (npm -v 2>/dev/null || echo "missing")
echo -n "git:  " && (git --version 2>/dev/null || echo "missing")

echo ""
echo "=== 2. Installed Coding Agent CLIs ==="
for bin in claude codex pi gemini agy dsh; do
  if p=$(command -v "$bin" 2>/dev/null); then
    ver=$("$bin" --version 2>/dev/null | head -n 1 || true)
    printf "  [OK]   %-10s -> %s (%s)\n" "$bin" "$p" "${ver:-no --version}"
  else
    printf "  [MISS] %-10s\n" "$bin"
  fi
done

echo ""
echo "=== 3. Local Agent Session History Directories ==="
for dir in \
  "$HOME/.claude/projects" \
  "$HOME/.codex/sessions" \
  "$HOME/.pi" \
  "$HOME/.gemini" \
  "$HOME/.gemini/antigravity/brain" \
  "$HOME/.gemini/antigravity-cli/brain" \
  "$HOME/.dsh/sessions"; do
  if [ -d "$dir" ]; then
    cnt=$(find "$dir" -maxdepth 4 -type f 2>/dev/null | wc -l | tr -d ' ')
    printf "  [FOUND] %-40s (%s files)\n" "$dir" "$cnt"
  else
    printf "  [NONE]  %-40s\n" "$dir"
  fi
done
