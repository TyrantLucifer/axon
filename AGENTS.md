# Axon — AI Agent & Developer Harness Guide

> **Axon** (`axond` + `axon`) is a 24/7 cloud-resident Personal Super Agent Control Plane (Go Daemon & TUI + TypeScript Web UI).
> This file is the single source of truth for any AI coding agent (Claude Code, Codex, Pi, Gemini CLI, Antigravity CLI, DeepSeek Harness) or human working on this repository.

## 1. Architecture Invariants (A1–A6 — MUST NEVER BREAK)

All six architecture boundaries below are enforced mechanically by `scripts/arch_check.sh` and run on every `make lint` and `make verify`. Violations fail CI loudly.

| ID | Invariant | Enforced Rule |
| :--- | :--- | :--- |
| **A1** | **Pure Domain Core** | `internal/core` depends **only** on Go stdlib; it must never import any other `internal/...` or `web` package (direct or transitive). |
| **A2** | **Surface Decoupling** | `internal/surface/...` must never directly import `internal/engine`, `internal/store`, or `internal/worker`. Surfaces route through `surface.SessionController` and narrow domain service interfaces. |
| **A3** | **Vendor-Neutral Core Capabilities** | `internal/auth`, `internal/routing`, `internal/upgrade`, and `internal/agentlog` must never transitively depend on `internal/feishu`, `internal/feishubridge`, `internal/engine`, or `internal/surface/...`. |
| **A4** | **Worker Isolation** | `internal/worker/...` must never transitively depend on `internal/engine`, `internal/store`, `internal/surface/...`, or `internal/ingestor/...`. Conversely, `internal/ingestor/...` must never depend on `internal/worker/...`. |
| **A5** | **NodeMesh Isolation** | `internal/nodemesh` must never transitively depend on `internal/engine`, `internal/store`, or `internal/surface/...`. |
| **A6** | **Thin Entrypoints** | `cmd/axond` is strictly a composition root (`<= 650` non-test Go lines total). It must not directly import concrete worker drivers (`internal/worker/cli`, `internal/worker/mock`) or deep `internal/feishu/*` internals; Feishu bridge/admin logic belongs in `internal/feishubridge`. |

### Core Extension Contracts
- `worker.WorkerAdapter` (+ optional `worker.NativeResumer`, `worker.ModelCatalogProvider`, `worker.SessionImporter`) — verified by `internal/worker/contract_test.go`.
- `surface.SurfaceAdapter` & `surface.SessionController` — three-way decoupling between `CanonicalSession` (`internal/core`), UI surfaces, and execution workers.
- `ingestor.SignalIngestor` — passive external signal ingestion (e.g., official Feishu/Lark whitelist poller).
- `onecontext.ContextProvider` — unified memory & context retrieval (`vault` + `MCP`).
- `core.RouterMiddleware` — zone / compliance routing middleware hook.

## 2. Package Responsibility Map

| Package | Responsibility |
| :--- | :--- |
| `internal/core` | Pure domain types (`Session`, `CanonicalEvent`, `AgentPreset`, `Project`, `ApprovalDecision`), `EventBus`, and base `Router`. Zero internal dependencies (A1). |
| `internal/store` | SQLite WAL metadata persistence (sessions, projects, mounts, delegations, auth/feishu bindings, schedules, usage) and append-only JSONL event log helpers. |
| `internal/auth` | Vendor-neutral authentication & session token verification (`none`, `token`, `feishu_sso`, `multi`), WebSocket origin checks, and node token validation hooks (A3). |
| `internal/routing` | User-sovereign compliance & zone routing engine (natural-language rules, quick rules, `warn`/`strict` evaluation, `corp`/`general` scope hints) (A3). |
| `internal/onecontext` | OneMemory Vault (`corp` / `general` scoped notes & recall), extension/skill manager, external CLI history indexing, and `/mcp` server. |
| `internal/engine` | Session orchestration `Manager`, worker lifecycle/handoff, agent presets & delegation fan-in, super-router, dream & watchdog background loops. |
| `internal/nodemesh` | Yamux/WebSocket multi-node mesh (`Hub` & remote node agent), PTY relay, and remote worker transport (A5). |
| `internal/upgrade` | Zero-loss self-upgrade manager: session drain gate, candidate binary canary health check, atomic swap, and automatic rollback (A3). |
| `internal/feishubridge` | Composition-side official Feishu/Lark bot & OAuth bridge, chat-to-session bindings, card callbacks, and schedule/dream/watchdog notifications (keeps `cmd/axond` thin per A6). |
| `internal/surface/httpapi` | HTTP REST + WebSocket + SSE API server and embedded Web UI static handler (A2). |
| `internal/surface/feishu` | Official Feishu/Lark IM surface adapter (message rendering, interactive cards, streaming updates) (A2). |
| `internal/worker/cli` | Streaming NDJSON/RPC/ACP CLI runner and concrete official CLI drivers (`claude`, `codex`, `pi`, `gemini`, `agy`, `dsh`) with guaranteed terminal outcomes (`completed`/`interrupted`/`failed`) (A4). |
| `internal/agentlog` | Structured agent execution log formatting and diagnostic helpers (A3). |

Supporting packages: `internal/engines` (CLI discovery & dynamic mounting), `internal/providers` (BYO LLM provider management & safe target sync), `internal/scheduler` (cron/interval jobs), `internal/usage` (token & cost analytics), `internal/ingestor/feishu` (rate-limited whitelist poller), `internal/config` & `internal/configstore` (typed config & atomic persistence).

## 3. Compliance Routing Philosophy & Anti-Ban Rules

- **User-sovereign, `warn`-default**: Routing policies default to **`warn`** (surface clear risk warnings and let the user confirm or reroute) with explicit **`strict` opt-in** when strict corporate isolation is desired.
- **`corp | general` OneMemory Scoping**: Separate corporate/internal knowledge (`corp`) from general personal memory (`general`) so cross-zone handoffs never leak internal code, credentials, or context into external consumer workers.
- **Zero subscription OAuth extraction**: Never extract, copy, proxy, or reuse subscription OAuth tokens from Claude Code, Codex, Gemini CLI, or Antigravity CLI. Always invoke unmodified official binaries.
- **No unattended consumer-subscription cron loops**: Background triage/summarization must only run on pay-as-you-go API / compliant gateways.
- **Official Feishu/Lark Poller safety**: Enforce whitelist cap (`max_total_chats <= 20`), minimum interval (`poll_interval_sec >= 60`), local token bucket rate-limiting, `Retry-After` / rate-limit backoff, and single-flight `refresh_token` locking.

## 4. Mandatory Verification Gate (Before Marking Any Task Done)

Always run the unified verification harness after making edits:

```bash
make verify   # arch_check (A1-A6) + oss_audit + go vet ./... + go test -race -count=1 ./... + web tests & build + npm tests
```

Other handy commands:
- `make lint` — run `gofmt` check, `go vet ./...`, and `scripts/arch_check.sh`
- `make audit` — run `scripts/oss_audit.sh`
- `make test` — run `go test -race -count=1 ./...`
- `make build-all` — build Web UI (`web/dist`) and compile `bin/axond` + `bin/axon`
- `make spike` — inspect local Go/Node versions and installed Agent CLIs

## 5. Coding Conventions

- Keep `internal/core` stdlib-only and 100% unit-tested with `-race`.
- Every `WorkerAdapter` / `WorkerHandle` implementation must satisfy `internal/worker/contract_test.go` (deterministic delta + terminal `EventSystemNotice` with structured `outcome`, idempotent `Cancel` & `Close`, prompt-after-close error).
- Every `SurfaceAdapter` must ship with deterministic offline-safe unit tests (mock stdio/socket/HTTP).
- Persist session state as append-only JSONL (`events.jsonl`) + SQLite WAL metadata; never mutate historical event lines in place.
- Read `docs/architecture_rfc.md` before designing new subsystems and `docs/harness.md` for workflow details.
