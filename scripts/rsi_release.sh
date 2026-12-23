#!/usr/bin/env bash
set -euo pipefail

# Axon Serialized RSI Release & Remote Sync Automation
# Automates:
#   1. Shared-repo FIFO release queue & flock serialization across parallel RSI worktrees
#   2. Canonical remote fetch & main fast-forward sync (`origin` by default)
#   3. Auto-rebase onto latest `main` + mandatory re-verify if another RSI demand landed first
#   4. Sequential semver tag allocation + CHANGELOG.md update
#   5. Local --no-ff merge -> annotated tag -> build versioned binaries -> atomic git push
#      (with automatic rollback on build/push/signal failure) -> optional CLI install & zero-loss upgrade

VERSION=""
SUMMARY=""
MAIN_REPO=""
REMOTE="${RSI_REMOTE:-origin}"
EXPECTED_REMOTE_URL="${RSI_EXPECTED_REMOTE_URL:-}"
DO_PUSH=1
DO_UPGRADE=0
DO_INSTALL_CLI=0
SKIP_CHANGELOG=0
SKIP_FETCH=0
SKIP_BUILD=0
SKIP_REVERIFY=0
VERIFY_CMD="${RSI_VERIFY_CMD:-make verify-local}"
LOCK_TIMEOUT="${RSI_LOCK_TIMEOUT:-900}"
DRAIN_TIMEOUT="${RSI_DRAIN_TIMEOUT:-600}"
UPGRADE_WAIT_TIMEOUT="${RSI_UPGRADE_WAIT_TIMEOUT:-660}"
SHOW_STATUS=0

TMP_CL=""
QUEUE_ROOT=""
META_LOCK=""
RELEASE_LOCK=""
QUEUE_DIR=""
MY_ENTRY=""
LOCK_HELD=0

PRE_MAIN_SHA=""
PRE_BRANCH_SHA=""
MUTATED_MAIN=0
MUTATED_BRANCH=0
MR_BRANCH_PUSHED=0
CREATED_TAG=""
STAGED_AXOND=""
STAGED_AXON=""
PUSH_SUCCEEDED=0
EXIT_CLEAN=0

# Close lock FDs (8, 9) in child processes so backgrounded helpers (e.g. ssh ControlMaster, esbuild)
# can never inherit and keep RELEASE_LOCK / META_LOCK pinned after this script exits.
run_no_lock_fds() {
  "$@" 9>&- 8>&-
}

usage() {
  cat <<'EOF'
Usage: scripts/rsi_release.sh [options]
  --version <vX.Y.Z>            Target semver tag (auto-increments patch from latest local+remote v* tag)
  --summary <text>              One-line release summary for CHANGELOG.md, MR title, and git tag annotation
  --main-repo <path>            Path to primary main checkout (auto-detected from git worktree list)
  --remote <name>               Git remote to sync & push (default: origin)
  --expected-remote-url <url>   Optional guard ensuring <remote> URL matches expected canonical repo
  --push                        Enable remote push release (default; triggers GitHub Actions release)
  --no-push                     Local-only release without pushing to <remote> (for dry-run/offline use)
  --skip-fetch                  Skip `git fetch <remote> --tags` (only allowed with --no-push)
  --skip-build                  Skip Web UI & Go binary build (incompatible with --install-cli/--upgrade)
  --skip-reverify               Skip re-running verify command after auto-rebase when main advanced
  --verify-cmd <cmd>            Command run after auto-rebase (default: "make verify-local")
  --lock-timeout <sec>          Max seconds to wait in FIFO release queue (default: 900)
  --drain-timeout <sec>         Graceful drain timeout for `axon system upgrade` (default: 600)
  --install-cli                 Atomically install rebuilt `axon` CLI to ~/.local/bin/axon
  --upgrade                     Trigger zero-loss `axon system upgrade --binary <staged-axond>` after push
  --skip-changelog              Skip prepending CHANGELOG.md (use when CHANGELOG.md was already updated)
  --status, --queue-status      Show FIFO release queue, active rsi/* worktrees, and remote sync state
EOF
}

require_val() {
  if [ "$2" -lt 2 ]; then
    echo "ERROR: option $1 requires a value" >&2
    usage
    exit 1
  fi
}

while [ $# -gt 0 ]; do
  case "$1" in
    --version)             require_val "$1" "$#"; VERSION="$2"; shift 2 ;;
    --summary)             require_val "$1" "$#"; SUMMARY="$2"; shift 2 ;;
    --main-repo)           require_val "$1" "$#"; MAIN_REPO="$2"; shift 2 ;;
    --remote)              require_val "$1" "$#"; REMOTE="$2"; shift 2 ;;
    --expected-remote-url) require_val "$1" "$#"; EXPECTED_REMOTE_URL="$2"; shift 2 ;;
    --push)                DO_PUSH=1; shift ;;
    --no-push)             DO_PUSH=0; shift ;;
    --skip-fetch)          SKIP_FETCH=1; shift ;;
    --skip-build)          SKIP_BUILD=1; shift ;;
    --skip-reverify)       SKIP_REVERIFY=1; shift ;;
    --verify-cmd)          require_val "$1" "$#"; VERIFY_CMD="$2"; shift 2 ;;
    --lock-timeout)        require_val "$1" "$#"; LOCK_TIMEOUT="$2"; shift 2 ;;
    --drain-timeout)       require_val "$1" "$#"; DRAIN_TIMEOUT="$2"; shift 2 ;;
    --install-cli)         DO_INSTALL_CLI=1; shift ;;
    --upgrade)             DO_UPGRADE=1; shift ;;
    --skip-changelog)      SKIP_CHANGELOG=1; shift ;;
    --status|--queue-status) SHOW_STATUS=1; shift ;;
    -h|--help)             usage; EXIT_CLEAN=1; exit 0 ;;
    *)                     echo "Unknown option: $1" >&2; usage; exit 1 ;;
  esac
done

WORKTREE_DIR="$(git rev-parse --show-toplevel)"
RAW_COMMON_DIR="$(git -C "$WORKTREE_DIR" rev-parse --git-common-dir)"
if [[ "$RAW_COMMON_DIR" = /* ]]; then
  GIT_COMMON_DIR="$(cd "$RAW_COMMON_DIR" && pwd -P)"
else
  GIT_COMMON_DIR="$(cd "$WORKTREE_DIR/$RAW_COMMON_DIR" && pwd -P)"
fi

QUEUE_ROOT="${GIT_COMMON_DIR}/rsi-release"
META_LOCK="${QUEUE_ROOT}/meta.lock"
RELEASE_LOCK="${QUEUE_ROOT}/release.lock"
SEQ_FILE="${QUEUE_ROOT}/seq"
QUEUE_DIR="${QUEUE_ROOT}/queue"
HISTORY_LOG="${QUEUE_ROOT}/history.log"

mkdir -p "$QUEUE_DIR"

# Resolve a Node-ecosystem binary across PATH and nvm/fnm/homebrew standard locations.
resolve_node_tool() {
  local name="$1"
  local found cand
  found="$(command -v "$name" || true)"
  if [ -z "$found" ]; then
    for cand in "$HOME/.nvm/versions/node"/*/bin/"$name" "$HOME/.local/share/fnm/node-versions"/*/installation/bin/"$name" "$HOME/.fnm/node-versions"/*/installation/bin/"$name" "$HOME/.local/bin/$name" "/opt/homebrew/bin/$name" "/usr/local/bin/$name"; do
      if [ -x "$cand" ]; then
        found="$cand"
      fi
    done
  fi
  printf '%s' "$found"
}

resolve_npm_bin() {
  resolve_node_tool "npm"
}

# Reap queue entries belonging to invalid or dead PIDs. Must be called while holding META_LOCK.
reap_stale_queue_entries_locked() {
  local f pid
  shopt -s nullglob
  for f in "$QUEUE_DIR"/*.entry; do
    pid="$(awk -F= '$1=="PID"{print $2; exit}' "$f" 2>/dev/null || true)"
    if [[ ! "$pid" =~ ^[1-9][0-9]*$ ]] || ! kill -0 "$pid" 2>/dev/null; then
      rm -f "$f"
    fi
  done
  shopt -u nullglob
}

# Print current queue, worktrees, and remote sync status.
print_queue_status() {
  local main_dir remote_url ahead behind
  main_dir="${MAIN_REPO:-$(git -C "$WORKTREE_DIR" worktree list --porcelain | awk '/^worktree / && !found {print substr($0, 10); found=1}')}"
  echo "=== Axon RSI Release Queue Status ==="
  echo "Git Common Dir : ${GIT_COMMON_DIR}"
  echo "Main Checkout  : ${main_dir}"
  remote_url="$(git -C "$main_dir" remote get-url "$REMOTE" 2>/dev/null || echo "<missing>")"
  echo "Remote (${REMOTE}) : ${remote_url}"
  echo "Push Mode      : direct"
  if git -C "$main_dir" rev-parse -q --verify "refs/remotes/${REMOTE}/main" >/dev/null 2>&1; then
    read -r behind ahead < <(git -C "$main_dir" rev-list --left-right --count "refs/remotes/${REMOTE}/main...main")
    echo "main vs ${REMOTE}/main : ahead=${ahead}, behind=${behind}"
  else
    echo "main vs ${REMOTE}/main : <remote main ref not fetched>"
  fi

  echo ""
  echo "Queue (${QUEUE_DIR}):"
  (
    exec 8>"$META_LOCK"
    flock 8
    reap_stale_queue_entries_locked
    entries=()
    while IFS= read -r f; do
      [ -n "$f" ] && entries+=("$f")
    done < <(LC_ALL=C find "$QUEUE_DIR" -maxdepth 1 -type f -name '*.entry' | LC_ALL=C sort)
    if [ "${#entries[@]}" -eq 0 ]; then
      echo "  (empty)"
    else
      for f in "${entries[@]}"; do
        ticket="$(awk -F= '$1=="TICKET"{print $2; exit}' "$f")"
        pid="$(awk -F= '$1=="PID"{print $2; exit}' "$f")"
        state="$(awk -F= '$1=="STATE"{print $2; exit}' "$f")"
        br="$(awk -F= '$1=="BRANCH"{print $2; exit}' "$f")"
        ts="$(awk -F= '$1=="ENQUEUED_AT"{print $2; exit}' "$f")"
        echo "  #${ticket} [${state}] pid=${pid} branch=${br} enqueued=${ts}"
      done
    fi
  )

  echo ""
  echo "Active Worktrees:"
  git -C "$main_dir" worktree list | sed 's/^/  /'

  if [ -f "$HISTORY_LOG" ]; then
    echo ""
    echo "Recent Releases (last 5):"
    tail -n 5 "$HISTORY_LOG" | sed 's/^/  /'
  fi
}

if [ "$SHOW_STATUS" -eq 1 ]; then
  print_queue_status
  EXIT_CLEAN=1
  exit 0
fi

rollback_release() {
  if [ "$PUSH_SUCCEEDED" -eq 1 ]; then
    return 0
  fi
  echo "[rsi-release] Rolling back local release state..." >&2
  if [ -n "${WORKTREE_DIR:-}" ]; then
    run_no_lock_fds git -C "$WORKTREE_DIR" rebase --abort >/dev/null 2>&1 || true
  fi
  if [ -n "$MAIN_REPO" ]; then
    run_no_lock_fds git -C "$MAIN_REPO" merge --abort >/dev/null 2>&1 || true
  fi
  if [ -n "$STAGED_AXOND" ] && [ -f "$STAGED_AXOND" ]; then
    rm -f "$STAGED_AXOND"
    STAGED_AXOND=""
  fi
  if [ -n "$STAGED_AXON" ] && [ -f "$STAGED_AXON" ]; then
    rm -f "$STAGED_AXON"
    STAGED_AXON=""
  fi
  if [ -n "$CREATED_TAG" ] && [ -n "$MAIN_REPO" ]; then
    run_no_lock_fds git -C "$MAIN_REPO" tag -d "$CREATED_TAG" >/dev/null 2>&1 || true
    CREATED_TAG=""
  fi
  if [ "$MUTATED_MAIN" -eq 1 ] && [ -n "$PRE_MAIN_SHA" ] && [ -n "$MAIN_REPO" ]; then
    run_no_lock_fds git -C "$MAIN_REPO" reset --hard "$PRE_MAIN_SHA" >/dev/null 2>&1 || true
    MUTATED_MAIN=0
  fi
  # In MR mode once the feature branch is pushed with an open MR, preserve the local commit so retries stay aligned.
  if [ "$MUTATED_BRANCH" -eq 1 ] && [ "$MR_BRANCH_PUSHED" -eq 0 ] && [ -n "$PRE_BRANCH_SHA" ]; then
    run_no_lock_fds git -C "$WORKTREE_DIR" reset --hard "$PRE_BRANCH_SHA" >/dev/null 2>&1 || true
    MUTATED_BRANCH=0
  fi
}

release_queue_lock() {
  if [ -n "${MY_ENTRY:-}" ] && [ -f "$MY_ENTRY" ]; then
    (
      exec 8>"$META_LOCK"
      flock -w 5 8 2>/dev/null || true
      rm -f "$MY_ENTRY"
      flock -u 8 2>/dev/null || true
    ) >/dev/null 2>&1 || rm -f "$MY_ENTRY"
    MY_ENTRY=""
  fi
  if [ "$LOCK_HELD" -eq 1 ]; then
    flock -u 9 2>/dev/null || true
    exec 9>&-
    LOCK_HELD=0
  fi
}

cleanup() {
  local rc=$?
  # Roll back on non-zero exit OR abnormal termination (e.g. SIGTERM/SIGHUP where Bash enters EXIT with rc=0).
  if [ "$PUSH_SUCCEEDED" -eq 0 ] && { [ "$rc" -ne 0 ] || [ "$EXIT_CLEAN" -eq 0 ]; }; then
    rollback_release
  fi
  if [ -n "${TMP_CL:-}" ] && [ -f "$TMP_CL" ]; then
    rm -f "$TMP_CL"
  fi
  release_queue_lock
  exit "$rc"
}
trap cleanup EXIT

if [ "$SKIP_FETCH" -eq 1 ] && [ "$DO_PUSH" -eq 1 ]; then
  echo "ERROR: --skip-fetch cannot be combined with --push (remote sync is required before pushing)." >&2
  exit 1
fi
if [ "$SKIP_BUILD" -eq 1 ] && { [ "$DO_INSTALL_CLI" -eq 1 ] || [ "$DO_UPGRADE" -eq 1 ]; }; then
  echo "ERROR: --skip-build cannot be combined with --install-cli or --upgrade." >&2
  exit 1
fi
if ! [[ "$LOCK_TIMEOUT" =~ ^[0-9]+$ ]] || ! [[ "$DRAIN_TIMEOUT" =~ ^[0-9]+$ ]] || ! [[ "$UPGRADE_WAIT_TIMEOUT" =~ ^[0-9]+$ ]]; then
  echo "ERROR: timeout flags must be non-negative integers." >&2
  exit 1
fi

BRANCH="$(git -C "$WORKTREE_DIR" rev-parse --abbrev-ref HEAD)"
if [[ "$BRANCH" != rsi/* ]]; then
  echo "ERROR: scripts/rsi_release.sh must be run from an isolated rsi/* branch (current: $BRANCH)" >&2
  exit 1
fi

# Preflight 1: Require clean tracked source tree in RSI worktree (ignoring web/dist build output & web/node_modules).
DIRTY="$(git -C "$WORKTREE_DIR" status --porcelain -- . ':!web/dist' ':!web/node_modules')"
if [ -n "$DIRTY" ]; then
  echo "ERROR: RSI worktree has uncommitted source changes. Commit before releasing:" >&2
  echo "$DIRTY" >&2
  exit 1
fi

# Preflight 2: Locate & validate primary main repo BEFORE entering queue.
if [ -z "$MAIN_REPO" ]; then
  MAIN_REPO="$(git -C "$WORKTREE_DIR" worktree list --porcelain | awk '/^worktree / && !found {print substr($0, 10); found=1}')"
fi
if [ -z "$MAIN_REPO" ] || { [ ! -d "$MAIN_REPO/.git" ] && [ ! -f "$MAIN_REPO/.git" ]; }; then
  echo "ERROR: Could not locate primary main repo checkout ($MAIN_REPO)" >&2
  exit 1
fi
if [ "$(cd "$MAIN_REPO" && pwd -P)" = "$(cd "$WORKTREE_DIR" && pwd -P)" ]; then
  echo "ERROR: Main repo path matches RSI worktree; refusing in-place release." >&2
  exit 1
fi

# Preflight 3: Validate canonical remote configuration.
ACTUAL_REMOTE_URL=""
EFFECTIVE_PUSH_MODE="direct"
if [ "$SKIP_FETCH" -eq 0 ] || [ "$DO_PUSH" -eq 1 ]; then
  ACTUAL_REMOTE_URL="$(git -C "$MAIN_REPO" remote get-url "$REMOTE" 2>/dev/null || true)"
  if [ -z "$ACTUAL_REMOTE_URL" ]; then
    echo "ERROR: Git remote '${REMOTE}' is not configured in ${MAIN_REPO}." >&2
    exit 1
  fi
  if [ -n "$EXPECTED_REMOTE_URL" ] && [ "$ACTUAL_REMOTE_URL" != "$EXPECTED_REMOTE_URL" ]; then
    echo "ERROR: Remote '${REMOTE}' URL mismatch: got '${ACTUAL_REMOTE_URL}', expected '${EXPECTED_REMOTE_URL}'." >&2
    exit 1
  fi
fi

# Preflight 4: Enqueue into strict FIFO release queue shared across all worktrees of this repo.
# Re-use run_no_lock_fds for sleep in queue wait & upgrade wait to avoid FD leakage.
enqueue_release() {
  local seq ticket now
  exec 8>"$META_LOCK"
  flock 8
  reap_stale_queue_entries_locked
  seq=0
  if [ -f "$SEQ_FILE" ]; then
    seq="$(cat "$SEQ_FILE" 2>/dev/null || echo 0)"
    if ! [[ "$seq" =~ ^[0-9]+$ ]]; then
      seq=0
    fi
  fi
  seq=$((seq + 1))
  printf '%s\n' "$seq" > "$SEQ_FILE"
  ticket="$(printf '%06d' "$seq")"
  now="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  MY_ENTRY="${QUEUE_DIR}/${ticket}.$$.entry"
  cat > "$MY_ENTRY" <<EOF
TICKET=${ticket}
PID=$$
BRANCH=${BRANCH}
WORKTREE=${WORKTREE_DIR}
STATE=queued
ENQUEUED_AT=${now}
EOF
  flock -u 8
  exec 8>&-
  echo "[rsi-release] Enqueued ticket #${ticket} for branch '${BRANCH}' (pid=$$, push_mode=${EFFECTIVE_PUSH_MODE})"
}

acquire_fifo_release_lock() {
  local deadline last_log now head_file head_branch head_pid head_ticket pos
  deadline=$(( $(date +%s) + LOCK_TIMEOUT ))
  last_log=0

  while true; do
    head_file=""
    pos=0
    exec 8>"$META_LOCK"
    flock 8
    reap_stale_queue_entries_locked
    local entries=()
    while IFS= read -r f; do
      [ -n "$f" ] && entries+=("$f")
    done < <(LC_ALL=C find "$QUEUE_DIR" -maxdepth 1 -type f -name '*.entry' | LC_ALL=C sort)
    local idx=0
    for f in "${entries[@]}"; do
      idx=$((idx + 1))
      if [ -z "$head_file" ]; then
        head_file="$f"
      fi
      if [ "$f" = "$MY_ENTRY" ]; then
        pos=$idx
      fi
    done
    if [ "$head_file" = "$MY_ENTRY" ]; then
      exec 9>"$RELEASE_LOCK"
      if flock -n 9; then
        LOCK_HELD=1
        local tmp_entry="${MY_ENTRY}.tmp.$$"
        awk 'BEGIN{FS=OFS="="} $1=="STATE"{$2="running"} {print}' "$MY_ENTRY" > "$tmp_entry" && mv -f "$tmp_entry" "$MY_ENTRY"
        flock -u 8
        exec 8>&-
        echo "[rsi-release] Acquired release lock for '${BRANCH}' (queue head)"
        return 0
      else
        exec 9>&-
      fi
    fi
    head_branch="$(awk -F= '$1=="BRANCH"{print $2; exit}' "$head_file" 2>/dev/null || echo "unknown")"
    head_pid="$(awk -F= '$1=="PID"{print $2; exit}' "$head_file" 2>/dev/null || echo "?")"
    head_ticket="$(awk -F= '$1=="TICKET"{print $2; exit}' "$head_file" 2>/dev/null || echo "?")"
    flock -u 8
    exec 8>&-

    now="$(date +%s)"
    if [ "$now" -ge "$deadline" ]; then
      echo "ERROR: Timed out after ${LOCK_TIMEOUT}s waiting in RSI release queue (head: #${head_ticket} ${head_branch} pid=${head_pid})." >&2
      exit 1
    fi
    if [ $((now - last_log)) -ge 15 ]; then
      echo "[rsi-release] Waiting in FIFO queue (position=${pos}, active=#${head_ticket} branch=${head_branch} pid=${head_pid})..."
      last_log=$now
    fi
    sleep 1
  done
}

# Build Web UI and staged versioned binaries from MAIN_REPO.
build_versioned_binaries() {
  local ver_tag="$1"
  local commit_sha="$2"
  local ver_no_v="${ver_tag#v}"
  local build_time go_cmd npm_bin npm_dir ldflags
  build_time="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

  if [ -x "$HOME/.local/bin/mise" ]; then
    go_cmd=("$HOME/.local/bin/mise" exec -- go)
  else
    go_cmd=(go)
  fi

  npm_bin="$(resolve_npm_bin)"
  if [ -z "$npm_bin" ]; then
    echo "ERROR: npm not found in PATH or nvm/fnm standard directories." >&2
    exit 1
  fi
  npm_dir="$(dirname "$npm_bin")"

  (cd "$MAIN_REPO/web" && exec 9>&- 8>&- && PATH="${npm_dir}:${PATH}" "$npm_bin" run build)

  # Build into versioned staging filenames so a live axond running from bin/axond is NEVER overwritten in place.
  mkdir -p "$MAIN_REPO/bin"
  STAGED_AXOND="$MAIN_REPO/bin/axond-${ver_tag}"
  STAGED_AXON="$MAIN_REPO/bin/axon-${ver_tag}"
  ldflags="-X github.com/TyrantLucifer/axon/internal/version.Version=${ver_no_v} -X github.com/TyrantLucifer/axon/internal/version.Commit=${commit_sha} -X github.com/TyrantLucifer/axon/internal/version.BuildTime=${build_time}"
  (cd "$MAIN_REPO" && exec 9>&- 8>&- && "${go_cmd[@]}" build -ldflags "$ldflags" -o "$STAGED_AXOND" ./cmd/axond)
  (cd "$MAIN_REPO" && exec 9>&- 8>&- && "${go_cmd[@]}" build -ldflags "$ldflags" -o "$STAGED_AXON" ./cmd/axon)

  echo "Built versioned binaries:"
  run_no_lock_fds "$STAGED_AXOND" --version
  run_no_lock_fds "$STAGED_AXON" version
}

# Re-use run_no_lock_fds for sleep in queue wait & upgrade wait to avoid FD leakage.
enqueue_release
acquire_fifo_release_lock

# Critical section begins here (serialized across all parallel RSI worktrees).

MAIN_BRANCH="$(run_no_lock_fds git -C "$MAIN_REPO" rev-parse --abbrev-ref HEAD)"
if [ "$MAIN_BRANCH" != "main" ]; then
  echo "ERROR: Primary repo $MAIN_REPO is on branch '$MAIN_BRANCH', expected 'main'." >&2
  exit 1
fi
MAIN_DIRTY="$(run_no_lock_fds git -C "$MAIN_REPO" status --porcelain -- . ':!web/dist' ':!web/node_modules')"
if [ -n "$MAIN_DIRTY" ]; then
  echo "ERROR: Primary main repo has uncommitted source changes:" >&2
  echo "$MAIN_DIRTY" >&2
  exit 1
fi

# Step 0: Sync primary main with canonical remote before rebasing/versioning/merging.
if [ "$SKIP_FETCH" -eq 0 ]; then
  echo "[rsi-release] Fetching '${REMOTE}' (refs & tags)..."
  run_no_lock_fds git -C "$MAIN_REPO" fetch "$REMOTE" --tags --prune
  if run_no_lock_fds git -C "$MAIN_REPO" rev-parse -q --verify "refs/remotes/${REMOTE}/main" >/dev/null 2>&1; then
    LOCAL_MAIN_SHA="$(run_no_lock_fds git -C "$MAIN_REPO" rev-parse main)"
    REMOTE_MAIN_SHA="$(run_no_lock_fds git -C "$MAIN_REPO" rev-parse "refs/remotes/${REMOTE}/main")"
    if [ "$LOCAL_MAIN_SHA" != "$REMOTE_MAIN_SHA" ]; then
      if run_no_lock_fds git -C "$MAIN_REPO" merge-base --is-ancestor "$LOCAL_MAIN_SHA" "$REMOTE_MAIN_SHA"; then
        echo "[rsi-release] Fast-forwarding local main (${LOCAL_MAIN_SHA:0:7} -> ${REMOTE_MAIN_SHA:0:7}) from ${REMOTE}/main..."
        run_no_lock_fds git -C "$MAIN_REPO" checkout -- web/dist/index.html 2>/dev/null || true
        run_no_lock_fds git -C "$MAIN_REPO" merge --ff-only "refs/remotes/${REMOTE}/main"
      elif run_no_lock_fds git -C "$MAIN_REPO" merge-base --is-ancestor "$REMOTE_MAIN_SHA" "$LOCAL_MAIN_SHA"; then
        AHEAD_CNT="$(run_no_lock_fds git -C "$MAIN_REPO" rev-list --count "${REMOTE_MAIN_SHA}..${LOCAL_MAIN_SHA}")"
        echo "[rsi-release] Notice: local main is ahead of ${REMOTE}/main by ${AHEAD_CNT} commit(s); will reconcile on remote sync."
      else
        echo "ERROR: Local main (${LOCAL_MAIN_SHA:0:7}) and ${REMOTE}/main (${REMOTE_MAIN_SHA:0:7}) have diverged." >&2
        echo "Resolve divergence manually in ${MAIN_REPO} (e.g. git pull --rebase ${REMOTE} main) before retrying." >&2
        exit 1
      fi
    fi
  fi
fi

# Step 0.5: If main advanced (e.g. an earlier parallel RSI demand landed first), auto-rebase & re-verify!
MAIN_HEAD="$(run_no_lock_fds git -C "$MAIN_REPO" rev-parse main)"
MERGE_BASE="$(run_no_lock_fds git -C "$WORKTREE_DIR" merge-base main HEAD)"
if [ "$MERGE_BASE" != "$MAIN_HEAD" ]; then
  echo "[rsi-release] main advanced (${MERGE_BASE:0:7} -> ${MAIN_HEAD:0:7}); auto-rebasing '${BRANCH}' onto latest main..."
  run_no_lock_fds git -C "$WORKTREE_DIR" checkout -- web/dist/index.html 2>/dev/null || true
  if ! run_no_lock_fds git -C "$WORKTREE_DIR" rebase main; then
    CONFLICTS="$(run_no_lock_fds git -C "$WORKTREE_DIR" diff --name-only --diff-filter=U 2>/dev/null || true)"
    run_no_lock_fds git -C "$WORKTREE_DIR" rebase --abort >/dev/null 2>&1 || true
    echo "ERROR: Auto-rebase of '${BRANCH}' onto latest main (${MAIN_HEAD:0:7}) encountered merge conflicts!" >&2
    if [ -n "$CONFLICTS" ]; then
      echo "Conflicting files:" >&2
      printf '%s\n' "$CONFLICTS" | sed 's/^/  - /' >&2
    fi
    echo "Action required:" >&2
    echo "  1. cd ${WORKTREE_DIR} && git rebase main" >&2
    echo "  2. Resolve conflicts, run 'make verify-local', and re-run scripts/rsi_release.sh" >&2
    exit 42
  fi

  if [ -z "$(run_no_lock_fds git -C "$WORKTREE_DIR" log "main..HEAD" --pretty=format:"%h")" ]; then
    echo "ERROR: After rebasing onto latest main, branch '${BRANCH}' has no remaining commits ahead of main." >&2
    exit 1
  fi

  if [ "$SKIP_REVERIFY" -eq 0 ]; then
    if [ -d "$WORKTREE_DIR/web" ] && [ ! -e "$WORKTREE_DIR/web/node_modules" ] && [ -d "$MAIN_REPO/web/node_modules" ]; then
      ln -sfn "$MAIN_REPO/web/node_modules" "$WORKTREE_DIR/web/node_modules"
    fi
    REVERIFY_PATH="$PATH"
    REVERIFY_NPM="$(resolve_npm_bin)"
    if [ -n "$REVERIFY_NPM" ]; then
      REVERIFY_PATH="$(dirname "$REVERIFY_NPM"):${REVERIFY_PATH}"
    fi
    echo "[rsi-release] Re-running verification gate after rebase: ${VERIFY_CMD}"
    (cd "$WORKTREE_DIR" && exec 9>&- 8>&- && PATH="$REVERIFY_PATH" bash -c "$VERIFY_CMD")
    run_no_lock_fds git -C "$WORKTREE_DIR" checkout -- web/dist/index.html 2>/dev/null || true
  fi
fi

# Step 0.8: Compute & validate semver tag AFTER acquiring lock, fetching remote tags, and rebasing!
if [ -z "$VERSION" ]; then
  LATEST_TAG="$(run_no_lock_fds git -C "$MAIN_REPO" tag -l 'v[0-9]*.[0-9]*.[0-9]*' --sort=-v:refname | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.-]+)?$' | head -n 1 || true)"
  if [ -z "$LATEST_TAG" ]; then
    VERSION="v1.0.1"
  else
    IFS='.' read -r maj min pat <<< "${LATEST_TAG#v}"
    pat="${pat%%[^0-9]*}"
    VERSION="v${maj}.${min}.$((10#$pat + 1))"
  fi
fi
if [[ "$VERSION" != v* ]]; then
  VERSION="v${VERSION}"
fi
if [[ ! "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.-]+)?$ ]]; then
  echo "ERROR: Invalid semver version '$VERSION' (expected vX.Y.Z)." >&2
  exit 1
fi
if run_no_lock_fds git -C "$MAIN_REPO" rev-parse -q --verify "refs/tags/${VERSION}" >/dev/null 2>&1; then
  echo "ERROR: Git tag ${VERSION} already exists." >&2
  exit 1
fi

if [ -z "$SUMMARY" ]; then
  SUMMARY="$(run_no_lock_fds git -C "$WORKTREE_DIR" log -1 --pretty=%s)"
fi

COMMIT_LIST="$(run_no_lock_fds git -C "$WORKTREE_DIR" log "main..HEAD" --pretty=format:"- %s (%h)")"
if [ -z "$COMMIT_LIST" ]; then
  echo "ERROR: Branch $BRANCH has no commits ahead of main." >&2
  exit 1
fi

# Record rollback snapshots right before mutating branches, main, or tags.
PRE_MAIN_SHA="$(run_no_lock_fds git -C "$MAIN_REPO" rev-parse main)"
PRE_BRANCH_SHA="$(run_no_lock_fds git -C "$WORKTREE_DIR" rev-parse HEAD)"

# Step 1: Update CHANGELOG.md on the RSI branch (guarded against duplicate heading; ENVIRON-safe for backslashes & newlines).
if [ "$SKIP_CHANGELOG" -eq 0 ]; then
  if [ -f "$WORKTREE_DIR/CHANGELOG.md" ] && grep -qF "## [${VERSION}]" "$WORKTREE_DIR/CHANGELOG.md"; then
    echo "CHANGELOG.md already contains section '## [${VERSION}]'; skipping duplicate insertion."
  else
    RELEASE_DATE="$(date +%Y-%m-%d)"
    TMP_CL="$(mktemp)"
    export RSI_VER="$VERSION" RSI_DATE="$RELEASE_DATE" RSI_BRANCH="$BRANCH" RSI_SUMMARY="$SUMMARY" RSI_COMMITS="$COMMIT_LIST"
    if [ -f "$WORKTREE_DIR/CHANGELOG.md" ]; then
      awk '
        BEGIN { inserted = 0 }
        !inserted && /^## / {
          print "## [" ENVIRON["RSI_VER"] "] - " ENVIRON["RSI_DATE"]
          print ""
          print "> RSI Branch: `" ENVIRON["RSI_BRANCH"] "` — " ENVIRON["RSI_SUMMARY"]
          print ""
          print ENVIRON["RSI_COMMITS"]
          print ""
          inserted = 1
        }
        { print }
        END {
          if (!inserted) {
            print ""
            print "## [" ENVIRON["RSI_VER"] "] - " ENVIRON["RSI_DATE"]
            print ""
            print "> RSI Branch: `" ENVIRON["RSI_BRANCH"] "` — " ENVIRON["RSI_SUMMARY"]
            print ""
            print ENVIRON["RSI_COMMITS"]
          }
        }
      ' "$WORKTREE_DIR/CHANGELOG.md" > "$TMP_CL"
    else
      awk 'BEGIN {
        print "# Changelog"
        print ""
        print "## [" ENVIRON["RSI_VER"] "] - " ENVIRON["RSI_DATE"]
        print ""
        print "> RSI Branch: `" ENVIRON["RSI_BRANCH"] "` — " ENVIRON["RSI_SUMMARY"]
        print ""
        print ENVIRON["RSI_COMMITS"]
      }' > "$TMP_CL"
    fi
    mv "$TMP_CL" "$WORKTREE_DIR/CHANGELOG.md"
    TMP_CL=""
    run_no_lock_fds git -C "$WORKTREE_DIR" add CHANGELOG.md
    run_no_lock_fds git -C "$WORKTREE_DIR" commit -m "docs(changelog): record ${VERSION} (${BRANCH})"
    MUTATED_BRANCH=1
  fi
fi

COMMIT_SHA=""
VER_NO_V="${VERSION#v}"
MR_URL=""
MR_NUM=""

# Step 2: Merge RSI branch cleanly into local main and create annotated local tag.
run_no_lock_fds git -C "$MAIN_REPO" checkout -- web/dist/index.html 2>/dev/null || true
run_no_lock_fds git -C "$MAIN_REPO" merge --no-ff "$BRANCH" -m "merge(${BRANCH}): release ${VERSION} - ${SUMMARY}"
MUTATED_MAIN=1
run_no_lock_fds git -C "$MAIN_REPO" tag -a "$VERSION" -m "Release ${VERSION}: ${SUMMARY}"
CREATED_TAG="$VERSION"

COMMIT_SHA="$(run_no_lock_fds git -C "$MAIN_REPO" rev-parse --short HEAD)"

# Step 3: Build Web UI + staged versioned binaries BEFORE pushing so broken builds never reach remote.
if [ "$SKIP_BUILD" -eq 0 ]; then
  build_versioned_binaries "$VERSION" "$COMMIT_SHA"
fi

# Step 4: Atomic push of main + annotated tag to canonical remote (triggers GitHub Actions release).
if [ "$DO_PUSH" -eq 1 ]; then
  echo "[rsi-release] Pushing main and tag ${VERSION} to '${REMOTE}' (atomic)..."
  PUSH_ERR=""
  if ! PUSH_ERR="$(run_no_lock_fds git -C "$MAIN_REPO" push --atomic "$REMOTE" "main:main" "refs/tags/${VERSION}" 2>&1)"; then
    if printf '%s' "$PUSH_ERR" | grep -qiE "does not support (--)?atomic( push)?"; then
      echo "[rsi-release] Remote does not support --atomic; falling back to ordered push (main then tag)..." >&2
      run_no_lock_fds git -C "$MAIN_REPO" push "$REMOTE" "main:main"
      PUSH_SUCCEEDED=1
      run_no_lock_fds git -C "$MAIN_REPO" push "$REMOTE" "refs/tags/${VERSION}"
    else
      echo "ERROR: git push to '${REMOTE}' failed:" >&2
      echo "$PUSH_ERR" >&2
      exit 1
    fi
  else
    PUSH_SUCCEEDED=1
  fi
  echo "[rsi-release] Pushed main (${COMMIT_SHA}) and tag ${VERSION} to '${REMOTE}' (CI release pipeline triggered)."
else
  # Local-only mode intentionally succeeds without remote push.
  PUSH_SUCCEEDED=1
fi

printf '%s version=%s commit=%s branch=%s remote=%s mode=%s mr=%s pushed=%s summary=%s\n' \
  "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$VERSION" "$COMMIT_SHA" "$BRANCH" "$REMOTE" "$EFFECTIVE_PUSH_MODE" "${MR_NUM:-none}" "$DO_PUSH" "$SUMMARY" >> "$HISTORY_LOG"

# Step 5: Optional atomic install of `axon` CLI.
if [ "$DO_INSTALL_CLI" -eq 1 ]; then
  mkdir -p "$HOME/.local/bin"
  cp "$STAGED_AXON" "$HOME/.local/bin/axon.tmp.$$"
  chmod 0755 "$HOME/.local/bin/axon.tmp.$$"
  mv -f "$HOME/.local/bin/axon.tmp.$$" "$HOME/.local/bin/axon"
  echo "Installed CLI: $(run_no_lock_fds "$HOME/.local/bin/axon" version)"
fi

# Step 6: Optional controlled zero-loss upgrade of running axond.
# IMPORTANT:
#   - Hold the FIFO release lock across the fast (<50ms) initial `--coalesce` POST so concurrent
#     releases always submit upgrade targets in monotonic FIFO order without older releases
#     overwriting newer targets.
#   - NEVER synchronously block waiting for a prior `draining` phase inside an active Agent session
#     (which would self-deadlock the session). Release the FIFO lock before any short swapping wait
#     or detached legacy fallback.
if [ "$DO_UPGRADE" -eq 1 ]; then
  # Prefer the freshly built staged CLI (guaranteed to support --coalesce & --target-file).
  AXON_CLI="$STAGED_AXON"
  if [ ! -x "$AXON_CLI" ]; then
    AXON_CLI="$HOME/.local/bin/axon"
  fi
  AXON_DATA_HOME="${AXON_DATA_DIR:-$HOME/.axon}"
  UPGRADE_STATUS_JSON="${AXON_DATA_HOME}/upgrade_status.json"
  UPGRADE_LOG_FILE="${AXON_DATA_HOME}/upgrade.log"
  LATEST_VER_FILE="${QUEUE_ROOT}/latest_upgrade_version"

  # Stage the freshly built axond binary inside axond's trusted 0700 upgrades directory so
  # axond never needs to accept arbitrary filesystem paths via POST /api/v1/system/upgrade.
  UPGRADE_STAGE_DIR="${AXON_DATA_HOME}/upgrades"
  mkdir -p "$UPGRADE_STAGE_DIR"
  chmod 0700 "$UPGRADE_STAGE_DIR"
  UPGRADE_STAGED_AXOND="${UPGRADE_STAGE_DIR}/$(basename "$STAGED_AXOND")"
  cp "$STAGED_AXOND" "${UPGRADE_STAGED_AXOND}.tmp.$$"
  chmod 0755 "${UPGRADE_STAGED_AXOND}.tmp.$$"
  mv -f "${UPGRADE_STAGED_AXOND}.tmp.$$" "$UPGRADE_STAGED_AXOND"

  # Record monotonic release version while still holding FIFO flock 9 so any delayed retry or
  # detached watcher from an older release automatically skips if superseded by a newer version.
  printf '%s\n' "$VER_NO_V" > "${LATEST_VER_FILE}.tmp.$$" && mv -f "${LATEST_VER_FILE}.tmp.$$" "$LATEST_VER_FILE"

  query_upgrade_phase() {
    local http_phase file_phase eff
    http_phase="$(run_no_lock_fds "$AXON_CLI" system status 2>/dev/null | awk -F: '/^Phase/{gsub(/^[ \t]+|[ \t]+$/, "", $2); print $2; exit}' || true)"
    file_phase=""
    if [ -f "$UPGRADE_STATUS_JSON" ] && [ -n "$(find "$UPGRADE_STATUS_JSON" -mmin -5 2>/dev/null || true)" ]; then
      file_phase="$(sed -nE 's/.*"phase"[[:space:]]*:[[:space:]]*"([^"]+)".*/\1/p' "$UPGRADE_STATUS_JSON" | head -n 1 || true)"
    fi
    eff="$http_phase"
    if [ -z "$eff" ] || [ "$eff" = "idle" ]; then
      case "$file_phase" in
        draining|swapping|verifying) eff="$file_phase" ;;
      esac
    fi
    printf '%s|%s|%s' "$eff" "${http_phase:-unreachable}" "${file_phase:-none}"
  }

  is_superseded_release() {
    [ -f "$LATEST_VER_FILE" ] && [ "$(cat "$LATEST_VER_FILE" 2>/dev/null || true)" != "$VER_NO_V" ]
  }

  # Guard against ambiguous POST retries (e.g. lost HTTP response / EOF after server accepted)
  # that would otherwise resubmit the same version and overwrite axond.prev with the new binary.
  upgrade_already_applied_or_active() {
    local status_out cur_ver st_phase st_target st_pending file_phase file_bin
    status_out="$(run_no_lock_fds "$AXON_CLI" system status 2>/dev/null || true)"
    if [ -n "$status_out" ]; then
      cur_ver="$(printf '%s\n' "$status_out" | awk -F: '/^Current Version/{gsub(/^[ \t]+|[ \t]+$/, "", $2); print $2; exit}' || true)"
      st_phase="$(printf '%s\n' "$status_out" | awk -F: '/^Phase/{gsub(/^[ \t]+|[ \t]+$/, "", $2); print $2; exit}' || true)"
      st_target="$(printf '%s\n' "$status_out" | awk -F: '/^Target Version/{gsub(/^[ \t]+|[ \t]+$/, "", $2); print $2; exit}' || true)"
      st_pending="$(printf '%s\n' "$status_out" | awk -F: '/^Pending Retry/{gsub(/^[ \t]+|[ \t]+$/, "", $2); print $2; exit}' || true)"
      if [ -n "$cur_ver" ] && [ "${cur_ver#v}" = "$VER_NO_V" ]; then
        echo "[rsi-release] axond is already running ${VERSION}; skipping duplicate upgrade submission."
        return 0
      fi
      if [ "$st_phase" = "draining" ] && [ -n "$st_target" ] && [ "${st_target#v}" = "$VER_NO_V" ]; then
        echo "[rsi-release] Upgrade to ${VERSION} is already active (draining); skipping duplicate submission."
        return 0
      fi
      if [ -n "$st_pending" ] && [ "${st_pending#v}" = "$VER_NO_V" ]; then
        echo "[rsi-release] Upgrade to ${VERSION} is already queued for idle auto-retry; skipping duplicate submission."
        return 0
      fi
    fi
    if [ -f "$UPGRADE_STATUS_JSON" ] && [ -n "$(find "$UPGRADE_STATUS_JSON" -mmin -5 2>/dev/null || true)" ]; then
      file_phase="$(sed -nE 's/.*"phase"[[:space:]]*:[[:space:]]*"([^"]+)".*/\1/p' "$UPGRADE_STATUS_JSON" | head -n 1 || true)"
      file_bin="$(sed -nE 's/.*"target_binary"[[:space:]]*:[[:space:]]*"([^"]+)".*/\1/p' "$UPGRADE_STATUS_JSON" | head -n 1 || true)"
      if [ "$file_phase" = "completed" ] && [ -n "$file_bin" ] && [ "$file_bin" = "$UPGRADE_STAGED_AXOND" ]; then
        echo "[rsi-release] Upgrade status confirms ${VERSION} (${file_bin}) already completed; skipping duplicate submission."
        return 0
      fi
    fi
    return 1
  }

  is_transient_upgrade_err() {
    printf '%s' "$1" | grep -qiE "(409|self-upgrade already in progress|connection refused|connection reset|unexpected EOF|EOF|broken pipe|Client\.Timeout|context deadline exceeded)"
  }

  wait_for_cutover_only() {
    local max_wait="${1:-45}"
    local unreach_grace="${2:-12}"
    local start_ts deadline unreach_deadline saw_cutover
    start_ts="$(date +%s)"
    deadline=$(( start_ts + max_wait ))
    unreach_deadline=$(( start_ts + unreach_grace ))
    saw_cutover=0
    while true; do
      local info eff http_p file_p now_ts
      info="$(query_upgrade_phase)"
      IFS='|' read -r eff http_p file_p <<< "$info"
      now_ts="$(date +%s)"
      if [ "$eff" = "swapping" ] || [ "$eff" = "verifying" ] || [ "$file_p" = "swapping" ] || [ "$file_p" = "verifying" ]; then
        saw_cutover=1
      fi
      if [ "$eff" = "swapping" ] || [ "$eff" = "verifying" ] || { [ "$saw_cutover" -eq 1 ] && [ "$http_p" = "unreachable" ]; }; then
        if [ "$now_ts" -ge "$deadline" ]; then
          echo "ERROR: Timed out waiting for active axond cutover (http=${http_p}, file=${file_p}) to finish." >&2
          return 1
        fi
        echo "[rsi-release] Prior axond cutover is in progress (http=${http_p}, file=${file_p}); waiting..."
        run_no_lock_fds sleep 1
        continue
      fi
      if [ "$http_p" = "unreachable" ] && [ "$now_ts" -lt "$unreach_deadline" ]; then
        echo "[rsi-release] Waiting for axond HTTP endpoint to become reachable after cutover (http=${http_p}, file=${file_p})..."
        run_no_lock_fds sleep 1
        continue
      fi
      return 0
    done
  }

  handoff_legacy_draining_upgrade() {
    echo "[rsi-release] Active draining upgrade rejected coalescing (409 from legacy axond); handing off to detached post-drain trigger to avoid session deadlock."
    mkdir -p "$AXON_DATA_HOME"
    local detached_cmd='
      cli="$1"; bin="$2"; ver="$3"; drain="$4"; wait_to="$5"; status_json="$6"; latest_file="$7"
      deadline=$(( $(date +%s) + wait_to ))
      cleared=0
      while [ "$(date +%s)" -lt "$deadline" ]; do
        if [ -f "$latest_file" ] && [ "$(cat "$latest_file" 2>/dev/null || true)" != "$ver" ]; then
          echo "[rsi-release-detached] Skipping superseded upgrade $ver (latest=$(cat "$latest_file"))."
          exit 0
        fi
        p="$("$cli" system status 2>/dev/null | awk -F: "/^Phase/{gsub(/^[ \t]+|[ \t]+$/, \"\", \$2); print \$2; exit}" || true)"
        fp=""
        if [ -f "$status_json" ] && [ -n "$(find "$status_json" -mmin -5 2>/dev/null || true)" ]; then
          fp="$(sed -nE "s/.*\"phase\"[[:space:]]*:[[:space:]]*\"([^\"]+)\".*/\1/p" "$status_json" | head -n 1 || true)"
        fi
        if [ "$p" = "draining" ] || [ "$p" = "swapping" ] || [ "$p" = "verifying" ] || [ -z "$p" ] || [ "$fp" = "swapping" ] || [ "$fp" = "verifying" ]; then
          sleep 2
          continue
        fi
        cleared=1
        break
      done
      if [ "$cleared" -ne 1 ]; then
        echo "[rsi-release-detached] ERROR: Timed out waiting for prior upgrade before triggering $ver ($bin)" >&2
        exit 1
      fi
      if [ -f "$latest_file" ] && [ "$(cat "$latest_file" 2>/dev/null || true)" != "$ver" ]; then
        echo "[rsi-release-detached] Skipping superseded upgrade $ver (latest=$(cat "$latest_file"))."
        exit 0
      fi
      "$cli" system upgrade --binary "$bin" --version "$ver" --drain-timeout "$drain" --coalesce
    '
    if command -v setsid >/dev/null 2>&1; then
      setsid bash -c "$detached_cmd" _ "$AXON_CLI" "$UPGRADE_STAGED_AXOND" "$VER_NO_V" "$DRAIN_TIMEOUT" "$UPGRADE_WAIT_TIMEOUT" "$UPGRADE_STATUS_JSON" "$LATEST_VER_FILE" </dev/null >>"$UPGRADE_LOG_FILE" 2>&1 &
    else
      nohup bash -c "$detached_cmd" _ "$AXON_CLI" "$UPGRADE_STAGED_AXOND" "$VER_NO_V" "$DRAIN_TIMEOUT" "$UPGRADE_WAIT_TIMEOUT" "$UPGRADE_STATUS_JSON" "$LATEST_VER_FILE" </dev/null >>"$UPGRADE_LOG_FILE" 2>&1 &
    fi
  }

  phase_info="$(query_upgrade_phase)"
  IFS='|' read -r effective_phase cur_phase file_phase <<< "$phase_info"

  upgrade_submitted=0
  upgrade_out=""

  # Fast path while holding FIFO RELEASE_LOCK: submit immediately unless a cutover/restart is already in flight.
  if [ "$effective_phase" != "swapping" ] && [ "$effective_phase" != "verifying" ] && [ "$cur_phase" != "unreachable" ]; then
    if upgrade_out="$(run_no_lock_fds "$AXON_CLI" system upgrade --binary "$UPGRADE_STAGED_AXOND" --version "$VER_NO_V" --drain-timeout "$DRAIN_TIMEOUT" --coalesce 2>&1)"; then
      release_queue_lock
      printf '%s\n' "$upgrade_out"
      upgrade_submitted=1
    else
      release_queue_lock
      if ! is_transient_upgrade_err "$upgrade_out"; then
        printf '%s\n' "$upgrade_out" >&2
        exit 1
      fi
    fi
  else
    release_queue_lock
  fi

  # Retry path (outside FIFO lock) for concurrent cutovers, brief restarts (connection refused), or
  # transient 409s while upgrade_apply.lock / timed-out helper finishes tearing down.
  if [ "$upgrade_submitted" -eq 0 ]; then
    for _up_attempt in 1 2 3 4 5 6; do
      if is_superseded_release; then
        echo "[rsi-release] Skipping upgrade for ${VERSION}: superseded by newer release $(cat "$LATEST_VER_FILE")."
        upgrade_submitted=1
        break
      fi

      phase_info="$(query_upgrade_phase)"
      IFS='|' read -r effective_phase cur_phase file_phase <<< "$phase_info"

      if [ "$effective_phase" = "draining" ] && printf '%s' "$upgrade_out" | grep -qiE "(409|self-upgrade already in progress)"; then
        handoff_legacy_draining_upgrade
        upgrade_submitted=1
        break
      fi

      if [ "$effective_phase" = "swapping" ] || [ "$effective_phase" = "verifying" ] || [ "$cur_phase" = "unreachable" ]; then
        wait_for_cutover_only 45 12
        if is_superseded_release; then
          echo "[rsi-release] Skipping post-cutover upgrade for ${VERSION}: superseded by newer release $(cat "$LATEST_VER_FILE")."
          upgrade_submitted=1
          break
        fi
      fi

      if upgrade_already_applied_or_active; then
        upgrade_submitted=1
        break
      fi

      if upgrade_out="$(run_no_lock_fds "$AXON_CLI" system upgrade --binary "$UPGRADE_STAGED_AXOND" --version "$VER_NO_V" --drain-timeout "$DRAIN_TIMEOUT" --coalesce 2>&1)"; then
        printf '%s\n' "$upgrade_out"
        upgrade_submitted=1
        break
      fi

      if ! is_transient_upgrade_err "$upgrade_out"; then
        printf '%s\n' "$upgrade_out" >&2
        exit 1
      fi

      echo "[rsi-release] Transient upgrade conflict/restart (attempt ${_up_attempt}/6); retrying shortly..."
      run_no_lock_fds sleep 2
    done

    if [ "$upgrade_submitted" -eq 0 ]; then
      printf '%s\n' "$upgrade_out" >&2
      exit 1
    fi
  fi
else
  release_queue_lock
fi

echo ""
echo "RSI release ${VERSION} (${COMMIT_SHA}) complete."
if [ -n "$MR_URL" ]; then
  echo "Merged Codebase MR: #${MR_NUM} (${MR_URL})"
fi
if [ -n "$STAGED_AXOND" ]; then
  echo "Staged daemon binary: ${STAGED_AXOND}"
fi
if [ "$DO_PUSH" -eq 1 ]; then
  echo "Remote synced (${EFFECTIVE_PUSH_MODE}): ${REMOTE} main + tag ${VERSION} (auto-triggers .codebase/pipelines/release.yaml)."
else
  echo "Note: --no-push was set; re-run without --no-push to sync remote & trigger CI."
fi
EXIT_CLEAN=1
