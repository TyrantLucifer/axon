# Security Policy

## Reporting a Vulnerability

If you discover a security vulnerability in **Axon**, please **do not** open a public GitHub issue.

Instead, report it privately via:
- **GitHub Security Advisories**: [Report a vulnerability](https://github.com/TyrantLucifer/axon/security/advisories/new)
- **Email**: `tyrantlucifer@gmail.com`

Please include:
1. A clear description of the vulnerability and its potential impact.
2. Minimal reproduction steps or proof-of-concept.
3. Affected version(s) and environment details.

We aim to acknowledge reports within 48 hours and work with you on a coordinated fix and disclosure timeline.

## Security Design Principles

- **Local-first by default**: `axond` binds to `127.0.0.1:7788` by default. When exposing Axon over a network, enable authentication (`--auth-mode token`, `feishu_sso`, or `multi`) and terminate TLS via a reverse proxy or VPN (e.g., Tailscale).
- **Zero subscription token scraping**: Axon never reads, copies, or proxies consumer OAuth tokens from Claude Code, Codex, or Gemini CLI. All engines run unmodified official binaries.
- **Least-privilege secrets**: Managed API keys are stored in `0600` files (`~/.axon/providers.env`, `~/.axon/config.json`) and redacted across HTTP APIs, logs, and Web UI previews.
- **Zone-scoped memory**: OneMemory supports `corp` and `general` isolation scopes alongside configurable `warn` / `strict` compliance routing guardrails.
