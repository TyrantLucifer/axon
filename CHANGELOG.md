# Changelog

All notable changes to **Axon** are documented in this file.

## [v0.1.17] - 2027-01-01

- Add safe Web UI offline migration archive import and one-click cloud snapshot restore (`internal/backup`, `internal/surface/httpapi`, `cmd/axon`, `web`):
  - **Web UI (`Settings → 备份与迁移` / `BackupPanel.tsx`)**: Added prominent **导入迁移包** workflow alongside one-click export supporting streaming browser file upload (`multipart/form-data`) or server-local archive paths for multi-GB bundles, passphrase decryption, multi-row `--remap-path` prefixes, local network config preservation, stale worktree cleanup, and a mandatory 2-step dry-run preview → confirmed apply flow. Added **一键恢复** on every cloud snapshot row with isolated options and live cutover polling (`GET /api/v1/backup/restore/status`) that distinguishes `succeeded` vs automatic `rolled_back` / `failed`.
  - **Safe detached atomic cutover & canary rollback (`internal/backup/restore_apply.go`, `axon backup _apply-restore`)**: Extracts, decrypts, verifies, and applies SQLite path remapping in an isolated sibling staging directory while `axond` remains online; acquires cross-process restore lock (`.axon-restore-cutover.lock`) and rejects concurrent self-upgrades (`upgrade_apply.lock`); gracefully stops old `axond` via `SIGTERM` (never `kill -9`), atomically swaps directories (preserving `.pre-restore-*`), restarts `axond`, verifies loopback `/healthz` (`status=ok` + canonical `data_dir` match), and automatically rolls back to `.pre-restore-*` on canary failure while persisting durable cutover status outside the swapped directory.
  - **RBAC-protected REST API (`/api/v1/backup/import/*`, `/api/v1/backup/targets/{name}/restore/*`, `/api/v1/backup/restore/status`)**: All new endpoints enforce Owner/Admin authorization with unit and end-to-end cutover/rollback/lock-conflict tests.

## [v0.1.16] - 2027-01-01

- Deliver Backup & Host Migration Phase 2 (Web UI control plane, native cloud/NAS drivers, automated scheduling, and security hardening):
  - **Web UI (`Settings → 备份与迁移` / `BackupPanel.tsx`)**: Live primary data asset breakdown (`axon.db`, `vault/`, `sessions/`, `imported/`), one-click browser-downloadable offline migration bundle export with `--remap-path` helper command generator, pluggable storage target manager with quick-pick provider templates & pre-save connectivity testing, snapshot browser with Unicode passphrase support, integrity verification, retention dry-run/prune GC, automated schedule editor, and incremental run history.
  - **New pluggable `BlobStore` drivers (`internal/backup`)**: Native Google Cloud Storage JSON API (`gcs` with pure-Go RS256 Service Account JWT OAuth2 token caching), `webdav` (Synology NAS / Nextcloud / Alist), and first-class `rclone` driver (`gdrive` / `onedrive` / `sftp` / `b2` etc.), alongside `local`, `s3`, and `exec`.
  - **Automated Backup Service & REST API (`backup.Service`, `/api/v1/backup/*`, `axon backup schedule`)**: Timezone-safe periodic incremental backup & auto-prune scheduler with single-flight locking, server-owned `LastRunAt` protection, Owner/Admin RBAC enforcement on all backup endpoints, and destination-checked secret inheritance.

## [v0.1.15] - 2026-12-31

- Add decoupled full primary host migration & incremental cloud/local backup system (`internal/backup`, `axon backup`, `docs/backup.md`):
  - **Three-layer decoupled architecture (A3-verified)**: Separates asset collection/restoration, snapshot/incremental CAS + client-side encryption, and a minimal 5-operation pluggable `BlobStore` SPI (`Put / Get / Stat / List / Delete`) with zero new third-party dependencies.
  - **Full primary migration (`axon backup export` / `import`)**: Online SQLite `VACUUM INTO` hot snapshots, full state including `imported/` (preserving byte sizes & mtimes for zero-resync NodeMesh continuity), `sessions/`, `vault/`, configs, and secrets while excluding ephemeral host artifacts (`worktrees/`, `upgrades/`, `router/scratch/`, locks, logs); supports streaming `AES-256-GCM` (`PBKDF2-HMAC-SHA256`) encryption, `--remap-path old=new`, `--keep-local-network-config`, `--dry-run`, running-daemon guards (`axond.lock` advisory flock + PID/socket + `/healthz` probe), and automatic `.pre-restore-<ts>` rollback.
  - **Incremental CAS snapshots (`axon backup target|push|snapshots|restore|verify|prune`)**: Content-addressed chunk deduplication with local stat-cache acceleration, strict encryption anti-downgrade enforcement, cooperative `push`/`prune` repository locking, and built-in drivers for `local`, pure-Go SigV4 `s3` (presets for Qiniu Kodo, Google Cloud Storage S3 Interop, AWS S3, Aliyun OSS, Tencent COS, Cloudflare R2, Volcengine TOS, MinIO), and generic `exec` external storage adapters.

## [v0.1.14] - 2026-12-28

- Harden cross-engine subagent keepalive, silence heartbeat denoising, and `agy` tailer reliability:
  - **All engines (`internal/engine`)**: Refresh parent `slot.lastActivity` & `slot.lastSubagentActivity` on both native (`EventSubagentEvent` / `EventSubagentLifecycle`) and managed (`emitManagedSubagentLifecycle` / `emitFollowUpLifecycle`) subagent progress, eliminating false Watchdog stall alerts and suppressing redundant CLI silence heartbeats while active subagents are reporting progress.
  - **Codex (`internal/worker/cli/codex_appserver.go`)**: Refresh `lastEventUnixNs` when `fetchCodexChildThreadRead` fallback polling emits child progress events.
  - **ACP & `agy` tailer (`internal/worker/cli/acp_handle.go`, `agy_tailer.go`)**: Keep retryable transient `ERROR_MESSAGE` events (such as `API error (attempt N): ... EOF` / `timeout` / `429` / `5xx`) in a `3m` retry grace window cleared only upon actual model recovery (`PLANNER_RESPONSE`) instead of immediately freezing healthy children as permanently `failed`; remove only the specific `task-<N>` step index on `SYSTEM_MESSAGE` instead of clearing all concurrent background tasks; refresh `lastEventUnixNs` on tailer events and guard ACP idle reaping via `agyTailer.HasActiveChildren()`.

## [v0.1.13] - 2026-12-28

- Fix Web UI Markdown bare URL autolink parsing (`remarkGfmSafeAutolinks` in `web/src/utils/markdown.ts` & `MarkdownBody.tsx`):
  - Stop bare `http(s)://` and `www.` autolinks cleanly before CJK punctuation, prose attached directly to ASCII domains/IDs, backtick inline code spans, quotes, and unclosed opening delimiters (`(`, `[`, `{`) instead of swallowing following text and breaking inline code/emphasis.
  - Preserve valid Unicode URL path/query/fragment segments (after `/`, `=`, `#`), balanced URL delimiters (e.g. Wikipedia `Rust_(programming_language)`), bracketed bare URLs/emails (`[https://example.com]`, `[dev@example.com]`), explicit Markdown links, and linear-time parsing on repeated punctuation runs.

## [v0.1.12] - 2026-12-27

- Adapt structured interactive question tools (`ask_question` / `AskUserQuestion` / `request_user_input`) end-to-end across CLI workers, Web UI, and Feishu:
  - **Worker tool normalization (`internal/worker/cli`)**: Classify interactive question tools under category `question` (`向用户确认`) with concise multi-question summaries while preserving full `args.questions` payloads.
  - **Web UI interactive `AskQuestionCard`**: Render single-select, multi-select, `(Recommended)` pills with one-click "Select Recommended" (supporting multiple recommended options on multi-select), per-question custom "Other" inputs, duplicate-submit guard while queued, contiguous chunk-safe deduplication of ACP plain-text fallback output without touching assistant prose, and automatic resolution on terminal success or user reply (retroactively works on existing sessions too).
  - **Feishu quick-reply cards**: Render clickable option buttons on single-select questions and a one-click "Adopt All Recommended" button on multi-question/multi-select cards (strictly private/owner-only, never leaked in `PublicMode`), mark dangling `question` steps completed on turn end, and roll back double-click locks with user feedback if dispatch fails.

## [v0.1.11] - 2026-12-26

- Harden Feishu `/a` auto-dispatch privacy flags, shareable conclusion cards, and rich-text formatting:
  - Add fail-closed unknown leading flag protection (`--privte`, single-dash typos like `-private`) that automatically downgrades to `private` mode with a Workspace warning, add `-p` alias for `--private`, prevent later `--reply`/`--thread` flags from overriding `private`, disable `WithPromptPublicGroup` on private rounds, and avoid duplicate Workspace kickoff cards or silent reply drops on multi-round `--private` continuations.
  - Add `-t`/`--text` and `-c`/`--card` reply format flags, emit a privacy-redacted, button-free shareable conclusion card (`Axon · 结论卡片`) at the end of `/a` Workspace turns, and upgrade `PrepareFeishuReplyText` with improved Markdown-to-Feishu formatting and paragraph-aware multi-chunk splitting (`SplitFeishuTextChunks`).
  - Fix `GetMessageByID` so Card 2.0 (`msg_type == "interactive"`) messages with empty plain-text decode are no longer misclassified as empty or recalled messages.

## [v0.1.10] - 2026-12-26

- Harden ACP unhydrated model-catalog recovery under flaky proxy/network conditions:
  - Add `ACPConfig.RequireModelCatalog` (enabled in `AgyDriver.BuildACPConfig`) so `applyACPSessionConfig` detects an empty/placeholder model catalog pre-prompt even when no explicit model is requested, evicting poisoned processes before sending `session/prompt` or persisting a broken `native_session_id`.
  - Proactively bind the first valid advertised model in `applyACPSessionConfig` whenever `currentModelId` is empty so conversations created during a prior outage recover immediately on the first healthy turn.
  - Expand poisoned-catalog rebuild budget to 4 attempts (`acpMaxPoisonRebuildTries = 4`) with bounded exponential backoff (`500ms -> 1s -> 2s`) while keeping healthy-catalog executor failures capped at 1 retry, and surface actionable proxy/upstream network timeout (EOF) guidance when all attempts fail.

## [v0.1.9] - 2026-12-25

- SuperAgent v3 memory, recall, and autonomous triage architecture:
  - **Structured Turn Outcomes (`turn_outcomes` + FTS5)**: Deterministic sealed-turn extraction strips delegation/callback boilerplate while preserving `EventDecisionCard` summaries, `EventDecisionUpdated` picks, crisp short conclusions, and deterministic entities; powers field-level session summarization (`UpdateSessionSummaryMeta`), SuperBrain incremental delta pulses, and public-group-isolated `session_recall`.
  - **Unified Recall Funnel & Auto-Project Binding (`L0` -> `L1` -> `L2`)**: Splits OneMemory notes by Markdown `##`/`###` headings and projects into SQLite `knowledge_chunks` + FTS5 (with optional BLOB vector & OpenAI-compatible `/v1/embeddings` slot); supports `concept`/`workflow` note kinds, `aliases`/`injection`/`audience` frontmatter, Tier 1 standing map (`<=1.5K`), Tier 2 precision recall (`<=2K`), automatic worktree-safe project binding on first turn, mid-turn topic-shift recall, and unified `axon_recall` MCP tool with strict public-group isolation.
  - **SuperBrain Autonomy & Alert Coalescing**: Control-plane 25s micro-batching (`AlertCoalescer`) and consecutive queued alert coalescing feed full burst visibility to SuperBrain without hardcoded business merge rules; lowers rollover soft cap to 200k tokens, preserves OneMemory index across hot rollovers, adds 24h sliding worker grant renewal, eliminates `waiting_user` absorbing-state locks, adds `POST /api/v1/world/reprocess`, and routes Dream mutations against existing authoritative notes to owner-approved `memory_proposals` (`/api/v1/dream/memory-proposals`).

## [v0.1.8] - 2026-12-25

- Fix SuperBrain direct-answer decision execution and Feishu/Web conclusion delivery:
  - Instruct SuperBrain (`ROUTER.md` and `PickDecisionCard`) to emit a final conclusion delivery card via `axon super reply --title "..." --ack-opt "确认知悉并归档" "<body...>"` when completing a picked decision directly without spawning background workers, and render pure-ack delivery cards distinctly (`结论交付` / `已归档`).
  - Pin Feishu decision button clicks (`resolve_decision`), decision-card thread replies, and cross-surface Web picks (`dec_pick:<card_id>`) directly to the exact decision card message/chat/topic, advance `loadOrMigrateSessionBindings` to the latest root binding instead of sticking to the oldest historical thread, hydrate cold-restart `ChatID`/`InTopic` from thread bindings, clear terminal `msgToDecision` entries so follow-up messages never get swallowed, and clean up pre-queued targets on ack/duplicate/stale clicks.
  - Surface post-decision direct assistant deliverables in `BuildSuperMissionTimeline` (`Conclusion` and chronological `reply` step) when a subsequent non-decision turn finishes after a resolved decision card.

## [v0.1.7] - 2026-12-25

- Prevent newly created empty interactive sessions from being prematurely classified as `noise` or auto-archived before the user sends their first message: inspect small `events.jsonl` files for real conversation events in `resolveEffectiveMessageCount`, skip fresh unstarted drafts and running sessions in periodic/batch classification, enforce a uniform freshness grace window + `category = 'noise'` SQL guard on auto-archive, discard stale mid-flight LLM classification results when session state advances, and clear unlocked auto-noise tags when a real user prompt arrives.

## [v0.1.6] - 2026-12-25

- Unify non-external session filtering across all 6 engines (`codex`, `agy`, `claude`, `pi`, `deepseek`, `gemini`) via `importer.IsNonExternalSession` with `(adapter, path, size, mtime)` memoization: skip Antigravity (`agy`) system-only subagent transcripts (fail-open on truncated preamble scans), Claude Code `/subagents/`, flat-uploaded `agent-*.jsonl`, and `isSidechain: true` sidechains, as well as Axon-originated sessions detected strictly on the first decoded user turn (`core.HandoffHeading`, OneMemory index, or preset header) so reviewing Axon source code never triggers false positives.

## [v0.1.5] - 2026-12-25

- Prevent duplicate/incomplete external session imports when Axon sessions spawn Codex or switch engines: skip Axon-originated (`originator="axon"`), one-shot `codex exec` (`originator="codex_exec"` / `source="exec"`), and internal Codex subagent (`source.subagent`) rollouts during discovery/auto-adopt; tombstone prior engine `NativeSessionID` on `/switch` (preserving adopted external session incremental refreshes); include rolled-over Super `prev_native_session_id` and live in-memory worker handles in dedup; and skip auto-adopting CLI logs spawned inside Axon-managed `worktrees/` or `router/` directories.

## [v0.1.4] - 2026-12-25

- Restore Axon design system styles in Settings -> Extensions -> Commands Center (`CommandsPanel`), replacing undefined CSS classes with `ax-*`/`cmd-*` design tokens, adding responsive cheat-sheet and quick-template card styles, and adding a CSS class regression test.

## [v0.1.3] - 2026-12-25

- Separate parent and delegated child sessions in the Web UI conversation sidebar with collapsible child subtrees (collapsed by default) for both Axon Core and regular parent sessions, indented tree connectors, live running child counts, one-click collapse-all, detached child grouping, and automatic ancestor expansion on search or active child selection.
- Enhance SQLite `ListSessionsWindow` with a cycle-safe recursive CTE so compact session loads always include ancestor parent sessions of windowed/selected children.

## [v0.1.2] - 2026-12-24

- Fix ACP executor failure self-healing to recognize `plan model not specified` (including `⚠️` emoji variant) when an ACP server starts with an unhydrated model catalog, evicting/rebuilding the poisoned process and retrying cleanly instead of misreporting `completed`.

## [v0.1.1] - 2026-12-24

- Switch public npm package scope to `@tyrantlucifer/axon-cli` across CLI self-upgrade (`axon upgrade`), installer, release workflow, docs, and GitHub Pages showcase.
- Fix deterministic test teardown race in `internal/upgrade` (`TestManagerCoalesceRecoversWhenHelperJustAbortedByTimeout`).

## [v0.1.0] - 2026-12-24

Initial open-source release of **Axon** under the Apache License 2.0.

### Highlights
- **Core Control Plane (`axond` + `axon`)**: Event-driven Go microkernel with `CanonicalSession`, append-only JSONL event logs, SQLite WAL persistence, and embedded React + TypeScript Web Console.
- **6 Universal Coding Agent Engines**: First-class unmodified CLI support for **Claude Code** (`claude`), **Codex** (`codex`), **Pi** (`pi`), **Gemini CLI** (`gemini`), **Antigravity CLI** (`agy`), and **DeepSeek Harness** (`dsh`), including cross-engine `/switch` handoff, dynamic model catalogs, native quota telemetry, and local session history discovery.
- **Super Agent & Subagent Delegation**: Built-in specialist presets (`@mr-reviewer`, `@incident-triage`, `@architect`, `@tech-writer`, `@rsi`), parallel delegation fan-in, and extensible Command Kernel (`/explain`, `/todo`, `/send`, `/memo`, `/case`, custom `~/.axon/commands/*.md`).
- **OneMemory Shared MCP Vault**: Built-in `/mcp` endpoint exposing `corp`/`general` zone-scoped long-term memory, semantic/FTS recall, and shared Skills & MCP extension management.
- **Multi-Node Yamux Mesh**: Join remote macOS/Linux hosts via `axon node join` with live PTY terminal streaming and remote workspace delegation.
- **Official Feishu / Lark Bot Integration**: Zero-config OAuth 2.0 Device Flow QR app registration (`axon feishu setup --qr`), official WebSocket bot interactive cards, rate-limited whitelist signal ingestion, and guarded outbound messaging.
- **Pragmatic Compliance Routing & Model Providers**: User-sovereign `warn`/`strict` routing rules and centralized BYO API provider sync with `0600` credential isolation.
- **Zero-Loss Self-Upgrade & Easy Deployment**: Graceful session drain → canary health probe → atomic swap → automatic rollback, plus zero-dependency `scripts/install.sh`, `axon-cli` npm package, and multi-stage Docker image.
