<div align="center">

# ⚡ Axon

### Your 24/7 Personal Super Agent Control Plane

**Unify Claude Code, Codex, Pi, Gemini CLI, Antigravity CLI, and DeepSeek Harness into one event-driven Go microkernel — orchestrate seamlessly across Web Console, Terminal TUI, and Feishu / Lark.**

[![License](https://img.shields.io/badge/License-Apache_2.0-22d3ee.svg?style=flat-square)](LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.23+-00ADD8?style=flat-square&logo=go&logoColor=white)](go.mod)
[![npm](https://img.shields.io/badge/npm-@tyrantlucifer/axon--cli-CB3837?style=flat-square&logo=npm&logoColor=white)](npm/package.json)
[![Showcase](https://img.shields.io/badge/Live_Showcase-GitHub_Pages-818cf8?style=flat-square&logo=github)](https://tyrantlucifer.github.io/axon/)

**[🌐 Project Showcase](https://tyrantlucifer.github.io/axon/)** · **[🇨🇳 中文文档](README_ZH.md)** · **[📦 Installation Guide](docs/install.md)** · **[🏗️ Architecture RFC](docs/architecture_rfc.md)**

</div>

---

## Why Axon?

Modern developers juggle multiple AI coding agents (**Claude Code**, **OpenAI Codex**, **Pi**, **Gemini CLI**, **Antigravity CLI**, **DeepSeek Harness**) across laptops, cloud devboxes, and mobile chat. Sessions get scattered, context dies when you close your terminal, and switching models means starting over from scratch.

**Axon** (`axond` + `axon`) solves this by giving you a **single-binary, self-hosted 24/7 control plane** with an embedded React Web Console:

- **Seamless Multi-Surface Takeover** — Start a task on your phone via Feishu/Lark or the Web UI, then run `axon attach` in your terminal to take over the exact same `CanonicalSession` with zero context loss.
- **Cross-Engine `/switch` & History Import** — Switch engines mid-session (`Claude Code` → `Codex` → `Gemini CLI` → `Antigravity CLI` → `DeepSeek Harness` → `Pi`) with structured context handoff, or discover & claim existing local CLI session histories.
- **Super Agent & Parallel Subagent Delegation** — Dispatch specialized background subagents (`@review`, `@arch`, `@triage`, `@doc`, `@rsi`) in parallel across repositories and fan results back into your primary timeline.
- **OneMemory Shared MCP Vault** — Built-in `/mcp` server exposes a zone-scoped (`corp` / `general`) long-term Markdown memory vault, cross-session recall, and custom Skills to every agent simultaneously.
- **Multi-Node Yamux Mesh** — Join your MacBook, cloud GPU server, or homelab box into one control plane via `axon node join` with live remote PTY terminal & cross-node agent execution.
- **Pragmatic Compliance Routing** — User-sovereign `warn`-first routing rules + optional `strict` zone isolation so internal repos never accidentally leak into external personal-subscription agents.
- **Zero-Loss Self-Upgrade** — Graceful session drain → canary health probe → atomic cutover → automatic rollback.

---

## Quick Start (60 Seconds)

### Option 1: Zero-Dependency One-Line Install (macOS & Linux)

No Go or Node.js required — downloads prebuilt `axon` + `axond` binaries (with embedded Web UI), initializes `~/.axon/config.json`, starts the daemon, and detects your installed coding agents:

```bash
curl -fsSL https://raw.githubusercontent.com/TyrantLucifer/axon/main/scripts/install.sh | bash
```

### Option 2: npm (`@tyrantlucifer/axon-cli`)

```bash
npm install -g @tyrantlucifer/axon-cli
axond &
axon status
```

### Option 3: Docker

```bash
docker build -f deploy/docker/Dockerfile -t axon:latest .
docker run -d --name axon -p 7788:7788 -v axon-data:/home/axon/.axon axon:latest
```

### Option 4: Build from Source

```bash
git clone https://github.com/TyrantLucifer/axon.git
cd axon
make build-all
./bin/axond --listen 127.0.0.1:7788
```

Then open **`http://127.0.0.1:7788`** in your browser — or launch a session from your terminal:

```bash
axon engines list
axon new --title "Refactor auth middleware"
axon attach
```

---

## Supported Coding Agent Engines

Axon **always invokes unmodified official CLI binaries** — it never extracts, copies, or proxies consumer subscription OAuth tokens.

| Engine | Official CLI / Package | Protocol | Resume | MCP | Native Handoff | Background Safe |
| :--- | :--- | :--- | :---: | :---: | :---: | :---: |
| **Claude Code** | `claude` (`@anthropic-ai/claude-code`) | `stream-json` | ✅ | ✅ | ✅ | API-key mode |
| **Codex** | `codex` (`@openai/codex`) | `app-server` / JSONL | ✅ | ✅ | ✅ | API-key mode |
| **Pi** | `pi` (`@earendil-works/pi-coding-agent`) | Persistent RPC / JSON | ✅ | ✅ | ✅ | ✅ |
| **Gemini CLI** | `gemini` (`@google/gemini-cli`) | `stream-json` / ACP | ✅ | ✅ | ✅ | API-key mode |
| **Antigravity CLI** | `agy` | ACP / `stream-json` + native quota | ✅ | ✅ | ✅ | API-key mode |
| **DeepSeek Harness** | `dsh` (`@deepseek-ai/dsh`) | Headless JSON + subagent bridge | ✅ | ✅ | ✅ | ✅ |

> **BYO API Providers**: Manage OpenAI, Anthropic, DeepSeek, Google Gemini, OpenRouter, or custom OpenAI/Anthropic-compatible endpoints in one place (`Settings → Model Providers`) and sync them losslessly to your local CLI agents without writing plaintext secrets to repo configs.

---

## Architecture

Axon enforces a strict **Three-Way Decoupling** between interactive **Surfaces**, the pure domain **`CanonicalSession`** microkernel, and execution **Workers**, mechanically verified on every commit by `scripts/arch_check.sh` (Invariants **A1–A6**):

```mermaid
flowchart LR
  subgraph Surfaces["Interactive Surfaces (A2)"]
    Web["Web Console SPA\n(React + Vite, embedded)"]
    CLI["Terminal CLI & TUI\n(axon attach / native)"]
    Feishu["Feishu / Lark Bot\n(Official OpenAPI WS)"]
  end

  subgraph Kernel["Axon Control Plane Microkernel (axond)"]
    Core["CanonicalSession & EventBus\n(internal/core — stdlib only · A1)"]
    Store["SQLite WAL + Append-Only JSONL"]
    Router["Compliance & Super Router (A3)"]
    MCP["OneMemory Vault & /mcp Server"]
    Mesh["NodeMesh Yamux Hub (A5)"]
  end

  subgraph Workers["Unmodified Official Agent CLIs (A4)"]
    Claude["Claude Code"]
    Codex["Codex"]
    Pi["Pi"]
    Gemini["Gemini CLI"]
    Agy["Antigravity CLI"]
    DeepSeek["DeepSeek Harness"]
  end

  Surfaces <--> Core
  Core <--> Store
  Core <--> Router
  Core <--> MCP
  Core <--> Mesh
  Core <--> Workers
  MCP -.->|MCP Protocol| Workers
```

---

## Official Feishu / Lark Bot Integration (Optional)

Connect Axon to **Feishu (China)** or **Lark (International)** in 30 seconds using Feishu Open Platform's official **OAuth 2.0 Device Flow QR registration** — no manual console clicking required:

```bash
axon feishu setup --qr --send-test
```

Scan the QR code in Feishu/Lark, confirm app creation, and Axon automatically stores credentials (`0600`), starts the official WebSocket long-connection bot, and sends you a welcome interactive card. See [docs/feishu_command_guide.md](docs/feishu_command_guide.md) for all commands.

---

## Multi-Node Mesh

Connect any macOS or Linux machine to your central `axond` over WebSocket + Yamux multiplexing:

```bash
# On your remote laptop / GPU box:
axon node join -d --server https://axon.example.com --token <node-token> --name "MacBook Pro"
```

Manage remote repositories, stream live PTY terminals, and delegate subagents across nodes directly from the Web UI.

---

## Development & Verification

```bash
# Inspect local Go/Node toolchains and installed agent CLIs
make spike

# Run the complete verification gate:
# arch_check (A1-A6) + oss_audit + go vet + go test -race + web tests & build + npm tests
make verify
```

See [CONTRIBUTING.md](CONTRIBUTING.md) and [AGENTS.md](AGENTS.md) for architecture invariants and contribution guidelines.

---

## License

Axon is open-source software licensed under the [Apache License 2.0](LICENSE).
