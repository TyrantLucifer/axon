# Axon One-Click Installation & Feishu/Lark Setup Guide

> This guide is designed for both:
> 1. **Human Developers**: Get Axon running with its embedded Web UI in under 60 seconds.
> 2. **AI Coding Agents** (Claude Code / Codex / Pi / Gemini CLI / Antigravity CLI / DeepSeek Harness): Follow the non-interactive `--yes --json` contract for zero-blocking automated deployment.

---

## 1. Quick Start for Humans

### Option A: Zero-Dependency One-Line Install (Recommended — No Node.js or Go Required)

Works on **macOS (Apple Silicon & Intel)** and **Linux (`amd64` & `arm64`)**:

```bash
curl -fsSL https://raw.githubusercontent.com/TyrantLucifer/axon/main/scripts/install.sh | bash
```

What the installer automatically handles:
1. Detects OS/architecture and downloads prebuilt `axon` + `axond` binaries (with embedded Web UI) from [GitHub Releases](https://github.com/TyrantLucifer/axon/releases) (falling back to `@tyrantlucifer/axon-cli` on npm if needed);
2. Adds `~/.local/bin` to `~/.bashrc` / `~/.zshrc` / `~/.profile` idempotently;
3. Initializes `~/.axon/config.json` (`0600`, preserving existing settings & secrets on re-runs);
4. Starts `axond` via `systemd --user` on Linux (or a managed detached background daemon on macOS/Docker);
5. Verifies `/healthz` and scans locally installed Coding Agent CLIs (`claude`, `codex`, `pi`, `gemini`, `agy`, `dsh`);
6. Optionally launches the **30-second Official Feishu / Lark Bot QR Setup Wizard**.

### Option B: npm (`@tyrantlucifer/axon-cli`)

```bash
npm install -g @tyrantlucifer/axon-cli
axond &
axon status
```

### Option C: Build from Source

```bash
git clone https://github.com/TyrantLucifer/axon.git
cd axon
bash scripts/install.sh --from-source
```

---

## 2. Official Feishu / Lark Bot Setup (Optional)

Axon integrates Feishu Open Platform's official **OAuth 2.0 Device Flow One-Click QR App Registration** via `github.com/larksuite/oapi-sdk-go/v3`:

### Method A: Scan QR Code (Easiest)

```bash
axon feishu setup --qr --send-test
```

Scan the QR code in Feishu or Lark (`--brand lark` for international Lark). Axon automatically receives credentials, saves them with `0600` permissions, hot-starts the official WebSocket long-connection bot, and sends a welcome test card.

### Method B: Bind Existing Feishu / Lark App Credentials

```bash
FEISHU_APP_SECRET="your_app_secret" \
  axon feishu setup \
  --app-id cli_xxxxxxxxxxxx \
  --brand feishu \
  --owner-open-id ou_xxxxxxxx \
  --send-test
```

### Method C: Configure Later via Web UI

Open `http://127.0.0.1:7788` → **Settings → Feishu Integration** → click **One-Click QR Setup**.

### Useful Feishu Commands

```bash
axon feishu status                  # Check bot readiness, app ID, and OAuth state
axon feishu status --json           # Machine-readable JSON status
axon feishu test                    # Send a test card to the owner
axon feishu outbound status         # Inspect outbound messaging policy & guardrails
axon feishu chats --query "Dev"     # Search visible chats
axon feishu send --chat oc_xxx --markdown "Deployment verified" --dry-run
```

---

## 3. Agent-Friendly Automated Deployment Contract

AI agents can deploy Axon cleanly without blocking on TTY prompts:

```bash
# 1. Dry-run inspection (no files modified)
bash scripts/install.sh --yes --dry-run --json

# 2. Non-interactive install (progress logs go to stderr; single JSON object on stdout)
bash scripts/install.sh --yes --json

# 3. Non-blocking Feishu QR registration (immediately returns qr_url + registration_id)
axon feishu setup --qr --no-wait --json
axon feishu register-status --id <registration_id> --json
```

### Key Flags & Environment Variables

| Flag | Environment Variable | Default | Description |
| :--- | :--- | :--- | :--- |
| `--version <ver>` | `AXON_VERSION` | `latest` | Target version (e.g. `v0.1.0`) |
| `--method <mode>` | `AXON_INSTALL_METHOD` | `auto` | `github-release` / `npm-bin` / `npm` / `local` / `tarball` / `source` |
| `--registry <url>` | `AXON_NPM_REGISTRY` | `https://registry.npmjs.org` | npm registry URL |
| `--from-local <dir>` | `AXON_FROM_LOCAL` | — | Install prebuilt `axon`/`axond` from a local directory |
| `--from-source` | — | — | Build & install from current Git checkout |
| `--bin-dir <dir>` | `AXON_BIN_DIR` | `~/.local/bin` | Binary installation directory |
| `--data-dir <dir>` | `AXON_DATA_DIR` | `~/.axon` | Runtime data directory (SQLite, logs, OneMemory) |
| `--listen <addr>` | `AXON_LISTEN_ADDR` | `127.0.0.1:7788` | HTTP listen address (`0.0.0.0:7788` for Docker/LAN) |
| `--auth-mode <mode>` | `AXON_AUTH_MODE` | `none` | `none` / `token` / `feishu_sso` / `multi` |
| `--service <mode>` | `AXON_SERVICE_MODE` | `auto` | `auto` / `systemd` / `background` / `none` |
| `--feishu <mode>` | `AXON_FEISHU_MODE` | `auto` | `auto` / `qr` / `credentials` / `skip` |
| `--feishu-brand <b\>` | `FEISHU_BRAND` | `feishu` | `feishu` or `lark` |
| `--feishu-no-wait` | `FEISHU_NO_WAIT=1` | `0` | Return `qr_url` immediately without blocking |
| `-y` / `--yes` | — | Auto on non-TTY | Non-interactive execution |
| `--json` | — | `0` | Strict single-object JSON output on `stdout` |
| `--uninstall` | — | `0` | Stop daemon and remove binaries (keeps `~/.axon` by default) |
| `--purge-data` | — | `0` | Combine with `--uninstall` to also remove `--data-dir` |

---

## 4. Docker Deployment

```bash
# Build production image (multi-stage, self-contained)
docker build -f deploy/docker/Dockerfile -t axon:latest .

# Run container with persistent data volume
docker run -d --name axon \
  -p 7788:7788 \
  -v axon-data:/home/axon/.axon \
  axon:latest

# Verify health
curl -fsS http://127.0.0.1:7788/healthz

# Optional: initialize official Feishu/Lark bot inside the container
docker exec -it axon axon feishu setup --qr --send-test
```

Run the automated Docker E2E verification suite:

```bash
bash scripts/verify_install_docker.sh
```

---

## 5. Upgrades & Uninstall

```bash
# Upgrade CLI via npm (@tyrantlucifer/axon-cli)
axon upgrade

# Check daemon upgrade/health status
axon system status

# Tail daemon logs
tail -f ~/.axon/axond.log

# Uninstall (preserves ~/.axon history & OneMemory vault)
bash scripts/install.sh --uninstall
```
