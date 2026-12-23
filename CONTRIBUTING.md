# Contributing to Axon

Thank you for your interest in contributing to **Axon**! Whether you are fixing a bug, adding a new coding agent driver, building a new surface adapter, or improving documentation, we welcome your PRs.

## Development Setup

### Prerequisites
- **Go 1.23+**
- **Node.js 20+** and **npm 10+**
- Optional: One or more supported coding agent CLIs (`claude`, `codex`, `pi`, `gemini`, `agy`, `dsh`)

### Local Workflow

```bash
# Clone the repository
git clone https://github.com/TyrantLucifer/axon.git
cd axon

# Run the full verification gate (architecture invariants + go vet + go test -race + web build)
make verify

# Build binaries with embedded Web UI
make build-all

# Run the daemon locally
./bin/axond --listen 127.0.0.1:7788
```

For frontend hot reload while developing the Web UI:
```bash
cd web
npm install
npm run dev
```

## Architecture Invariants (A1–A6)

Axon enforces six strict dependency boundaries mechanically via `scripts/arch_check.sh` on every PR:

| ID | Invariant | Rule |
| :--- | :--- | :--- |
| **A1** | Pure Domain Core | `internal/core` depends only on the Go standard library. |
| **A2** | Surface Decoupling | `internal/surface/...` never imports `internal/engine`, `internal/store`, or `internal/worker`. |
| **A3** | Vendor-Neutral Core Capabilities | `internal/auth`, `internal/routing`, `internal/upgrade`, and `internal/agentlog` never depend on vendor IM or engine packages. |
| **A4** | Worker Isolation | `internal/worker/...` never depends on `internal/engine`, `internal/store`, `internal/surface/...`, or `internal/ingestor/...`. |
| **A5** | NodeMesh Isolation | `internal/nodemesh` never depends on `internal/engine`, `internal/store`, or `internal/surface/...`. |
| **A6** | Thin Entrypoints | `cmd/axond` stays strictly a thin composition root (`<= 650` non-test Go lines). |

## Adding a New Coding Agent Engine

1. Implement `worker.WorkerAdapter` (and optional `NativeResumer`, `ModelCatalogProvider`, `SessionImporter`) in `internal/worker/cli/`.
2. Ensure your adapter satisfies `internal/worker/contract_test.go` (deterministic streaming deltas + guaranteed terminal `EventSystemNotice` with structured `outcome`).
3. Register its `EngineSpec` in `internal/engines/manager.go` and optional `ProviderTarget` in `internal/providers/`.
4. Always invoke unmodified official binaries; never extract or proxy consumer subscription OAuth tokens.

## Pull Request Checklist

- [ ] `make verify` passes cleanly (`arch_check` + `go vet` + `go test -race` + Web UI build)
- [ ] `cd web && npm test` and `npm test --prefix npm` pass
- [ ] New behavior includes deterministic offline-safe unit tests
- [ ] Documentation updated when adding user-facing flags, APIs, or commands

## License

By contributing to Axon, you agree that your contributions will be licensed under the [Apache License 2.0](LICENSE).
