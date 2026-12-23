package web

import "embed"

// DistFS embeds the built TypeScript Web UI (or the Phase 0 placeholder before `make build-web`).
//
//go:embed dist
var DistFS embed.FS
