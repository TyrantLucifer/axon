# Axon Official Feishu / Lark Bot Command Guide

> Covers Axon's official Feishu/Lark Open Platform Bot WebSocket & User OAuth integration (`github.com/larksuite/oapi-sdk-go/v3`).

---

## 1. Security First: Owner-Only Triggering

In all private chats and group chats, **only messages sent by the configured owner (`OwnerOpenID`) are processed**. Messages from other group members mentioning `@Axon` or invoking slash commands are silently ignored (fail-closed verification).

---

## 2. Trigger Patterns

| Context | Trigger | Reply Surface |
| :--- | :--- | :--- |
| **Bot DM / Personal Workspace Topic Group** | Direct message or `/menu` | Full interactive Bot Card (with action buttons) |
| **Team Group (with Bot)** | `@Axon <prompt>` | Privacy-preserving Bot streaming card (hides private control buttons) |
| **Any Chat → Central Orchestrator** | `/super <prompt>` | Private DM / Web Console only (never leaks to team group) |

---

## 3. Bot Control Commands

### Session & Control Panel
- `/menu` or `/help` — Open the unified interactive control card (switch sessions, create new session, switch engine, todos, schedules)
- `/new [title]` — Start a new independent session
- `/fork [title]` — Fork a new session branch from the current timeline
- `/stop` — Cancel the active turn immediately
- `/status` — Show active session, engine, model, and workspace status
- `/bind` — Bind or switch the session attached to the current chat/topic

### Engine & Model Switching
- `/engine` — Interactive engine/model/thinking switcher (`claude`, `codex`, `pi`, `gemini`, `agy`, `deepseek`)

### Productivity & Guarded Outbound
- `/todo [text]` — View, add, or organize personal todos
- `/memo [text]` — Save durable notes into the OneMemory vault
- `/send [target] [text]` — Send a bot message via the guarded outbound gateway (with confirmation card guardrails)

### Super Agent & DevOps
- `/super [prompt]` — Message Axon Core (Super Agent orchestrator) privately
- `/agents` — Inspect and manage specialist presets (`@mr-reviewer`, `@incident-triage`, `@architect`, `@tech-writer`, `@rsi`)
- `/delegate <task>` — Spawn a background subagent task
- `/tasks` — Global view of active & pending tasks
- `/diff` — Inspect git diff summary for the current session workspace
- `/cron [run|pause|resume <id>]` — Manage scheduled background jobs
- `/workspace [bind|unbind]` — Bind/unbind a Feishu topic-group multi-session workspace
- `/history [keyword]` — Search and claim local external CLI session histories
- `/case` — Track cross-session cases

---

## 4. Custom Commands

Create reusable commands in `~/.axon/commands/*.md` or via **Web Console → Settings → Commands Center**, with configurable `delivery` modes:

- `private` (default): delivers results strictly to your private DM / Web Console.
- `bot_card`: replies in the group with a privacy-preserving Bot streaming card.
