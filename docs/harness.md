# Axon Development Harness

This guide documents **Axon**'s local verification harness, architecture guardrails, and extension patterns.

## 1. Harness Components

To keep multi-agent development fast and safe across **Claude Code**, **Codex**, **Pi**, **Gemini CLI**, **Antigravity CLI**, and **DeepSeek Harness**, Axon enforces four mechanical guardrails:

- `AGENTS.md` / `CLAUDE.md` — Canonical architecture invariants (A1–A6), compliance rules, and coding conventions.
- `scripts/arch_check.sh` — Static dependency graph check preventing package boundary violations.
- `scripts/oss_audit.sh` — Automated leak & hygiene audit preventing internal/proprietary tokens from entering the repository.
- `internal/worker/mock` — Deterministic offline mock worker for end-to-end testing of `EventBus`, `EventLog`, approvals, and Web UI without spending LLM tokens.

## 2. Common Commands

| Command | Description |
| :--- | :--- |
| `make lint` | Check `gofmt`, run `go vet ./...`, and verify architecture invariants A1–A6 |
| `make audit` | Run `scripts/oss_audit.sh` leak & hygiene check |
| `make test` | Run `go test -race -count=1 ./...` |
| `make test-web` | Run Web UI TypeScript typecheck and unit tests |
| `make test-npm` | Run `axon-cli` npm wrapper tests |
| `make build-all` | Build embedded Web UI (`web/dist`) and compile `bin/axond` & `bin/axon` |
| `make verify` | Complete CI gate (`arch_check` + `oss_audit` + `go vet` + `go test -race` + Web tests/build + npm tests) |
| `make spike` | Inspect local Go/Node toolchains and installed Coding Agent CLIs |

## 3. Extension Contracts

- **New Agent Engine**: Implement `worker.WorkerAdapter` (plus optional `NativeResumer`, `ModelCatalogProvider`, `SessionImporter`) in `internal/worker/cli/`, pass `internal/worker/contract_test.go`, and register in `internal/engines/manager.go`.
- **New Interaction Surface**: Implement `surface.SurfaceAdapter` in `internal/surface/<name>/`, routing strictly through `core.EventBus` and `surface.SessionController` (Invariant A2).
- **New Signal Ingestor**: Implement `ingestor.SignalIngestor` in `internal/ingestor/<name>/`.
- **New OneContext Provider**: Implement `onecontext.ContextProvider` in `internal/onecontext/`.
