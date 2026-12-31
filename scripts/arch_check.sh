#!/usr/bin/env bash
set -euo pipefail

if [ -z "${GO_BIN:-}" ]; then
  if [ -x "$HOME/.local/bin/mise" ]; then
    GO_BIN="$HOME/.local/bin/mise exec -- go"
  else
    GO_BIN="go"
  fi
fi
read -r -a GO_CMD <<< "$GO_BIN"
if [[ "${GO_CMD[0]}" == "~/"* ]]; then
  GO_CMD[0]="$HOME/${GO_CMD[0]#"~/"}"
fi

MOD="github.com/TyrantLucifer/axon"
MOD_RE="github\\.com/TyrantLucifer/axon"
FAIL=0

check_forbid_mode() {
  local mode="$1"
  local pkg_pattern="$2"
  local forbidden_regex="$3"
  local invariant_name="$4"

  local fmt='{{.ImportPath}} {{range .Imports}}{{.}} {{end}}{{range .Deps}}{{.}} {{end}}'
  if [ "$mode" = "direct" ]; then
    fmt='{{.ImportPath}} {{range .Imports}}{{.}} {{end}}'
  fi

  local output
  if ! output=$("${GO_CMD[@]}" list -f "$fmt" "$pkg_pattern"); then
    echo "ARCH CHECK ERROR [$invariant_name]: go list failed for '$pkg_pattern'" >&2
    FAIL=1
    return 0
  fi

  if [ -z "${output//[[:space:]]/}" ]; then
    echo "ARCH CHECK ERROR [$invariant_name]: go list returned empty output for '$pkg_pattern'" >&2
    FAIL=1
    return 0
  fi

  local line
  while IFS= read -r line; do
    [ -z "$line" ] && continue
    local tokens=()
    read -r -a tokens <<< "$line"
    local pkg="${tokens[0]}"
    local seen=" "
    local idx
    for (( idx=1; idx<${#tokens[@]}; idx++ )); do
      local dep="${tokens[$idx]}"
      if [[ "$dep" =~ $forbidden_regex ]]; then
        if [[ "$seen" != *" $dep "* ]]; then
          seen+="$dep "
          echo "ARCH VIOLATION [$invariant_name]: $pkg has forbidden $mode dependency $dep (pattern: $forbidden_regex)" >&2
          FAIL=1
        fi
      fi
    done
  done <<< "$output"
}

check_forbid() {
  check_forbid_mode "transitive" "$1" "$2" "$3"
}

check_forbid_direct() {
  check_forbid_mode "direct" "$1" "$2" "$3"
}

check_entrypoint_lines() {
  local dir="$1"
  local max_lines="$2"
  local invariant_name="$3"

  local total=0
  local found=0
  local detail=""
  local f
  for f in "$dir"/*.go; do
    [ -e "$f" ] || continue
    case "$f" in
      *_test.go) continue ;;
    esac
    found=1
    local n
    n=$(wc -l < "$f" | tr -d '[:space:]')
    total=$((total + n))
    detail+="  - $f: ${n} lines"$'\n'
  done

  if [ "$found" -eq 0 ]; then
    echo "ARCH CHECK ERROR [$invariant_name]: no non-test .go files found in '$dir'" >&2
    FAIL=1
    return 0
  fi

  if [ "$total" -gt "$max_lines" ]; then
    echo "ARCH VIOLATION [$invariant_name]: $dir/*.go has $total lines (limit: <= $max_lines). Keep entrypoints thin and move logic into internal/ packages." >&2
    printf "%s" "$detail" >&2
    FAIL=1
  fi
}

check_stdlib_only() {
  local pkg_pattern="$1"
  local invariant_name="$2"
  local output
  if ! output=$("${GO_CMD[@]}" list -deps -f '{{if not .Standard}}{{.ImportPath}}{{end}}' "$pkg_pattern"); then
    echo "ARCH CHECK ERROR [$invariant_name]: go list -deps failed for '$pkg_pattern'" >&2
    FAIL=1
    return 0
  fi
  if [ -z "$output" ]; then
    echo "ARCH CHECK ERROR [$invariant_name]: go list -deps returned empty output for '$pkg_pattern'" >&2
    FAIL=1
    return 0
  fi

  local dep
  while IFS= read -r dep; do
    [ -z "$dep" ] && continue
    if [[ ! "$dep" =~ ^${MOD_RE}/internal/core(/|$) ]]; then
      echo "ARCH VIOLATION [$invariant_name]: $pkg_pattern depends on non-stdlib package '$dep'" >&2
      FAIL=1
    fi
  done <<< "$output"
}

# A1 (Pure Domain Core): internal/core must depend ONLY on Go stdlib (no other internal/* or third-party packages).
check_stdlib_only "./internal/core/..." "A1:Pure-Domain-Core"

# A2 (Surface Decoupling): internal/surface/... must NOT directly import internal/engine, internal/store, or internal/worker.
# (Transitive deps via narrow service packages like internal/usage, internal/scheduler, internal/engines are allowed.)
check_forbid_direct "./internal/surface/..." \
  "^${MOD_RE}/internal/(engine|store|worker)(/|$)" \
  "A2:Surface-Decoupling"

# A3 (Vendor-Neutral Core Capabilities): auth, routing, upgrade, agentlog must NOT depend transitively on feishu, engine, or surface.
check_forbid "./internal/auth/..." \
  "^${MOD_RE}/internal/(feishu|feishubridge|engine|surface)(/|$)" \
  "A3:Vendor-Neutral-Core-Capabilities"
check_forbid "./internal/routing/..." \
  "^${MOD_RE}/internal/(feishu|feishubridge|engine|surface)(/|$)" \
  "A3:Vendor-Neutral-Core-Capabilities"
check_forbid "./internal/upgrade/..." \
  "^${MOD_RE}/internal/(feishu|feishubridge|engine|surface)(/|$)" \
  "A3:Vendor-Neutral-Core-Capabilities"
check_forbid "./internal/agentlog/..." \
  "^${MOD_RE}/internal/(feishu|feishubridge|engine|surface)(/|$)" \
  "A3:Vendor-Neutral-Core-Capabilities"
check_forbid "./internal/providers/..." \
  "^${MOD_RE}/internal/(feishu|feishubridge|engine|surface|store|worker)(/|$)" \
  "A3:Vendor-Neutral-Core-Capabilities"
check_forbid "./internal/backup/..." \
  "^${MOD_RE}/internal/(feishu|feishubridge|engine|surface|store|worker)(/|$)" \
  "A3:Vendor-Neutral-Core-Capabilities"

# A4 (Worker Isolation): internal/worker/... must NOT depend transitively on engine, store, surface, or ingestor;
# and internal/ingestor/... must NOT depend transitively on worker, engine, store, or surface.
check_forbid "./internal/worker/..." \
  "^${MOD_RE}/internal/(engine|store|surface|ingestor)(/|$)" \
  "A4:Worker-Isolation"
check_forbid "./internal/ingestor/..." \
  "^${MOD_RE}/internal/(worker|engine|store|surface)(/|$)" \
  "A4:Worker-Isolation"

# A5 (NodeMesh Isolation): internal/nodemesh must NOT depend transitively on engine, store, or surface.
check_forbid "./internal/nodemesh/..." \
  "^${MOD_RE}/internal/(engine|store|surface)(/|$)" \
  "A5:NodeMesh-Isolation"

# A6 (Thin Entrypoints): cmd/axond stays a thin composition root (no concrete worker drivers or deep feishu subpackages, <= 650 lines).
check_forbid_direct "./cmd/axond" \
  "^${MOD_RE}/internal/(worker/cli|worker/mock|feishu/.+)$" \
  "A6:Thin-Entrypoints"
check_entrypoint_lines "cmd/axond" 650 "A6:Thin-Entrypoints"

if [ "$FAIL" -ne 0 ]; then
  echo "Architecture boundary check FAILED (module: $MOD)." >&2
  exit 1
fi

echo "Architecture boundary check PASSED (A1-A6 verified)."
