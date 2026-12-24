/* ==========================================================================
   Axon Showcase — Interactive Mission Control, Bilingual i18n & Blueprint
   ========================================================================== */

(() => {
  'use strict';

  /* ------------------------------------------------------------------------
     1. Bilingual Translation Dictionary (EN / 中文)
     ------------------------------------------------------------------------ */
  const I18N = {
    en: {
      pageTitle: 'Axon — Your 24/7 Personal Super Agent Control Plane',
      'nav.film': 'Launch Film',
      'nav.demo': 'Live Demo',
      'nav.arch': 'Architecture',
      'nav.engines': 'Engines',
      'nav.features': 'Features',
      'nav.quickstart': 'Quickstart',
      'nav.github': 'GitHub',
      'nav.githubRepo': 'GitHub Repository',

      'hero.status': 'v0.1.0 · Open Source · Apache-2.0',
      'hero.headline': 'Axon — Your 24/7 Personal Super Agent Control Plane',
      'hero.subtitle':
        'Unify <strong>Claude Code</strong>, <strong>Codex</strong>, <strong>Pi</strong>, <strong>Gemini CLI</strong>, <strong>Antigravity CLI</strong>, and <strong>DeepSeek Harness</strong> into one event-driven Go microkernel — orchestrate seamlessly from <strong>Web Console</strong>, <strong>Terminal TUI</strong> (<code>axon attach</code>), and <strong>Feishu / Lark</strong>.',
      'hero.cta.start': 'Get Started',
      'hero.cta.film': 'Watch Launch Film',
      'hero.cta.github': 'GitHub Repo',
      'hero.cta.arch': 'Architecture',

      'install.tab.curl': 'Quick Install',
      'install.tab.npm': 'npm',
      'install.tab.docker': 'Docker',
      'install.tab.source': 'From Source',

      'common.copy': 'Copy',
      'common.copied': 'Copied!',
      'toast.copied': 'Command copied to clipboard',

      'demo.tab.switch': 'Multi-Engine /switch',
      'demo.tab.delegate': 'Parallel Delegation',
      'demo.tab.feishu': 'Feishu → Terminal Attach',
      'demo.tab.memory': 'OneMemory MCP',
      'demo.replay': 'Replay',
      'demo.windowTitle': 'Mission Control · :7788',
      'demo.sidebar.title': 'Canonical Sessions',
      'demo.sess.switch': 'fix-mutex-race',
      'demo.sess.delegate': 'pr-482-audit',
      'demo.sess.feishu': 'canary-rollout',
      'demo.sess.memory': 'wal-compaction',
      'demo.footer.live': 'Microkernel Live',
      'demo.footer.antiban': 'Official CLI Binaries · Zero OAuth Scraping',

      'metric.binary': 'Go Daemon + Embedded React UI',
      'metric.engines': 'Claude · Codex · Pi · Gemini · Agy · DeepSeek',
      'metric.surfaces': 'Web Console · Terminal TUI · Feishu',
      'metric.invariants': 'CI-Verified Architecture Invariants',

      'arch.eyebrow': 'Architecture Blueprint',
      'arch.title': 'Three-Way Decoupled Microkernel',
      'arch.subtitle':
        'Surfaces, canonical session state, and execution workers are cleanly isolated behind narrow Go contracts. Click any layer or invariant below to inspect connections and guarantees.',
      'arch.node.surfaces': 'Surfaces',
      'arch.surfaces.web': 'Web Console SPA',
      'arch.surfaces.tui': 'Terminal CLI / TUI',
      'arch.surfaces.feishu': 'Feishu / Lark Bot',
      'arch.node.kernel': 'Axon Microkernel (axond)',
      'arch.kernel.router': 'Compliance Router',
      'arch.kernel.orch': 'Super Orchestrator',
      'arch.kernel.upgrader': 'Zero-Loss Upgrader',
      'arch.node.workers': 'Workers',
      'arch.node.onememory': 'OneMemory MCP Vault',
      'arch.node.nodemesh': 'NodeMesh (Yamux Multi-Node)',
      'arch.invariants.label': 'Invariants:',

      'engines.eyebrow': 'Universal Workers',
      'engines.title': '6 Leading Coding Engines, One Canonical Protocol',
      'engines.subtitle':
        'Mix and match engines per task, switch mid-conversation without losing context, and invoke unmodified official CLIs with full contract parity.',
      'engine.claude.desc':
        "Deep codebase reasoning and multi-file refactoring via Anthropic's official streaming JSON interface.",
      'engine.codex.desc':
        "Surgical patch synthesis, sandboxed verification, and fast code reviews over OpenAI's app-server & ACP protocol.",
      'engine.pi.desc':
        'Lightweight, extensible coding harness bridged cleanly over structured bidirectional RPC streams.',
      'engine.gemini.desc':
        'Massive-context repository exploration and multimodal analysis driven via official Gemini CLI streaming & ACP.',
      'engine.agy.desc':
        'Persistent ACP & stream-json orchestration with native quota telemetry and live subagent transcript tailing via official agy CLI.',
      'engine.deepseek.desc':
        'API-backed headless JSON execution with native subagent bridge and 24/7 background automation via official dsh (@deepseek-ai/dsh).',
      'cap.resume': 'Native Session Resume',
      'cap.mcp': 'OneMemory MCP Injection',
      'cap.handoff': 'Structured Context Handoff',
      'cap.bg': 'Background & Subagent Tasks',
      'cap.quota': 'Native Quota Telemetry',
      'cap.subagent': 'Subagent Bridge & Background',
      'antiban.title': 'Anti-Ban Guarantee — Zero OAuth Token Scraping',
      'antiban.desc':
        'Axon always launches unmodified official CLI binaries via their documented streaming, RPC, or ACP interfaces. It never extracts, copies, proxies, or reuses subscription OAuth tokens, and never runs unattended 24/7 cron loops against consumer subscriptions.',

      'features.eyebrow': 'Capabilities',
      'features.title': 'Built for Always-On Engineering Workflows',
      'features.subtitle':
        'Every subsystem is engineered for reliability, zero session loss, and pragmatic control across local laptops, cloud devboxes, and mobile chat.',
      'feat.1.title': 'Seamless Multi-Surface Handoff',
      'feat.1.desc':
        'Kick off a task from a Feishu / Lark card on your phone, attach live in your terminal with axon attach, and inspect full diffs in the embedded Web Console — all backed by one append-only JSONL stream.',
      'feat.2.title': 'OneMemory Shared MCP Vault',
      'feat.2.desc':
        'Expose persistent knowledge and cross-session recall over /mcp to every connected engine. Strict corp and general zone partitioning ensures internal context never leaks into personal sessions.',
      'feat.3.title': 'Super Agent & Parallel Delegation',
      'feat.3.desc':
        'Route complex requests through reusable Agent Presets. Fan out specialized subagents (@review on Codex, @arch on Gemini CLI) concurrently and synthesize their findings automatically.',
      'feat.4.title': 'Multi-Node Yamux Mesh',
      'feat.4.desc':
        'Connect cloud devboxes, GPU rigs, and home servers into one unified mesh with axon node join. Multiplexed Yamux/WebSocket tunnels relay remote workers and interactive PTY sessions transparently.',
      'feat.5.title': 'Pragmatic Compliance Routing',
      'feat.5.desc':
        'User-sovereign policies default to warn-first so workflows never break silently. Combine natural-language rules, quick repo/domain guards, and opt-in strict blocking whenever hard isolation is required.',
      'feat.6.title': 'Zero-Loss Self-Upgrade',
      'feat.6.desc':
        'Upgrade the live daemon safely without dropping active turns: graceful session drain, candidate binary canary health check, atomic swap, and instant automatic rollback if anything degrades.',

      'qs.eyebrow': 'Quickstart',
      'qs.title': 'Up and Running in Under 60 Seconds',
      'qs.subtitle':
        'Ship a single self-contained Go binary with an embedded Web UI — zero external database servers required.',
      'qs.step1.title': 'Install & Start the Daemon',
      'qs.step1.desc':
        'Install axond and axon CLI with one command, or via npm / Docker, and boot the local control plane.',
      'qs.step2.title': 'Auto-Discover Official CLIs',
      'qs.step2.desc':
        'Axon detects Claude Code, Codex, Pi, Gemini CLI, Antigravity CLI, and DeepSeek Harness already authenticated on your machine — zero credential copying.',
      'qs.step3.title': 'Orchestrate Anywhere',
      'qs.step3.desc':
        'Attach interactively in your terminal, open Mission Control at localhost:7788, or bind your Feishu / Lark bot.',

      'cta.title': 'Own Your Multi-Engine AI Control Plane',
      'cta.desc':
        'Open-source, Apache-2.0 licensed, and engineered as a clean single-binary Go microkernel for builders who live in the terminal and ship 24/7.',
      'cta.star': 'Star on GitHub',
      'cta.releases': 'View Releases',

      'footer.tagline': '24/7 Personal Super Agent Control Plane · Apache-2.0 License',
      'footer.releases': 'Releases',
      'footer.issues': 'Issues',
      'footer.license': 'Apache-2.0 License',
    },

    zh: {
      pageTitle: 'Axon — 你的 24/7 个人 Super Agent 控制面',
      'nav.film': '宣传片',
      'nav.demo': '交互演示',
      'nav.arch': '系统架构',
      'nav.engines': '引擎矩阵',
      'nav.features': '核心特性',
      'nav.quickstart': '快速开始',
      'nav.github': 'GitHub',
      'nav.githubRepo': 'GitHub 仓库',

      'hero.status': 'v0.1.0 · 开源发布 · Apache-2.0',
      'hero.headline': 'Axon — 你的 24/7 个人 Super Agent 控制面',
      'hero.subtitle':
        '将 <strong>Claude Code</strong>、<strong>Codex</strong>、<strong>Pi</strong>、<strong>Gemini CLI</strong>、<strong>Antigravity CLI</strong> 与 <strong>DeepSeek Harness</strong> 统一进单一事件驱动的 Go 微内核 —— 从 <strong>Web 控制台</strong>、<strong>终端 TUI</strong>（<code>axon attach</code>）与 <strong>飞书 / Lark</strong> 无缝编排。',
      'hero.cta.start': '快速开始',
      'hero.cta.film': '观看开源宣传片',
      'hero.cta.github': 'GitHub 仓库',
      'hero.cta.arch': '查看架构',

      'install.tab.curl': '一键安装',
      'install.tab.npm': 'npm',
      'install.tab.docker': 'Docker',
      'install.tab.source': '源码构建',

      'common.copy': '复制',
      'common.copied': '已复制！',
      'toast.copied': '安装命令已复制到剪贴板',

      'demo.tab.switch': '多引擎 /switch 切换',
      'demo.tab.delegate': '并行子 Agent 委派',
      'demo.tab.feishu': '飞书 → 终端无缝接管',
      'demo.tab.memory': 'OneMemory 跨引擎记忆',
      'demo.replay': '重播',
      'demo.windowTitle': '任务控制中心 · :7788',
      'demo.sidebar.title': '标准会话列表',
      'demo.sess.switch': '修复互斥锁竞态',
      'demo.sess.delegate': 'PR #482 深度审计',
      'demo.sess.feishu': '灰度发布巡检',
      'demo.sess.memory': 'WAL 压缩治理',
      'demo.footer.live': '微内核运行中',
      'demo.footer.antiban': '官方原版 CLI 进程 · 零 OAuth 抓取',

      'metric.binary': '单二进制 Go 守护进程 + 内嵌 React UI',
      'metric.engines': 'Claude · Codex · Pi · Gemini · Agy · DeepSeek',
      'metric.surfaces': 'Web 控制台 · 终端 TUI · 飞书 / Lark',
      'metric.invariants': 'CI 机械校验的架构不变量',

      'arch.eyebrow': '架构蓝图',
      'arch.title': '三向解耦的 Go 微内核架构',
      'arch.subtitle':
        '交互端（Surfaces）、标准会话状态（Microkernel）与执行引擎（Workers）通过窄接口严格解耦。点击下方任意模块或架构不变量，查看数据流与工程保障。',
      'arch.node.surfaces': '交互端 Surfaces',
      'arch.surfaces.web': 'Web 控制台 SPA',
      'arch.surfaces.tui': '终端 CLI / TUI',
      'arch.surfaces.feishu': '飞书 / Lark 官方机器人',
      'arch.node.kernel': 'Axon 微内核 (axond)',
      'arch.kernel.router': '合规路由引擎',
      'arch.kernel.orch': 'Super 编排器',
      'arch.kernel.upgrader': '零丢会话热升级器',
      'arch.node.workers': '执行引擎 Workers',
      'arch.node.onememory': 'OneMemory MCP 记忆库',
      'arch.node.nodemesh': 'NodeMesh (Yamux 多节点网格)',
      'arch.invariants.label': '架构不变量：',

      'engines.eyebrow': '通用引擎矩阵',
      'engines.title': '6 大主流编码引擎，统一标准协议',
      'engines.subtitle':
        '按任务特性自由组合引擎，对话中途无缝切换不丢上下文，全链路运行官方原版 CLI，契约级行为一致。',
      'engine.claude.desc':
        '依托 Anthropic 官方流式 JSON 接口，胜任复杂代码库深度推理与跨文件重构。',
      'engine.codex.desc':
        '通过 OpenAI 官方 app-server 与 ACP 协议，提供精准补丁合成、沙箱校验与高速代码评审。',
      'engine.pi.desc':
        '轻量可扩展的编码工作流引擎，通过结构化双向 RPC 协议稳定接入微内核。',
      'engine.gemini.desc':
        '基于 Gemini CLI 官方流式 JSON / ACP 接口，充分发挥超大上下文仓库探索与多模态能力。',
      'engine.agy.desc':
        '通过官方 agy CLI 的持久 ACP / stream-json 接口接入，内建原生额度遥测与子智能体实时追踪。',
      'engine.deepseek.desc':
        '基于官方 dsh（@deepseek-ai/dsh）无头 JSON 与子智能体桥接协议，支持按量 API 24/7 后台自治任务。',
      'cap.resume': '原生会话续跑 (Resume)',
      'cap.mcp': 'OneMemory MCP 自动注入',
      'cap.handoff': '结构化上下文跨引擎交接',
      'cap.bg': '后台任务与子 Agent 委派',
      'cap.quota': '原生额度与用量遥测',
      'cap.subagent': '子智能体桥接与后台自治',
      'antiban.title': '防封号合规铁律 —— 绝不抓取或代理 OAuth Token',
      'antiban.desc':
        'Axon 始终通过官方文档化的流式、RPC 或 ACP 接口直接启动未修改的官方原版 CLI。绝不提取、复制、代理或复用个人订阅 OAuth 凭据，也绝不对消费级订阅账号运行 24/7 无人值守轮询。',

      'features.eyebrow': '核心能力',
      'features.title': '为全天候工程协作而生',
      'features.subtitle':
        '从跨终端无缝接管到零丢会话升级，每个子系统都针对真实研发场景的稳定性与可控性打磨。',
      'feat.1.title': '跨端无缝会话接管',
      'feat.1.desc':
        '在手机飞书交互卡片上发起任务，回到工位用 axon attach 直接在终端接管实时流，或在 Web 控制台审查完整变更 —— 全部共享同一份仅追加 JSONL 事件流。',
      'feat.2.title': 'OneMemory 共享 MCP 记忆库',
      'feat.2.desc':
        '通过标准 /mcp 协议为所有引擎提供持久化记忆与跨会话检索。严格的 corp 与 general 域隔离确保内部研发知识绝不泄露至个人外部引擎会话。',
      'feat.3.title': 'Super Agent 与并行子任务委派',
      'feat.3.desc':
        '通过可复用 Agent 预设自动分流复杂需求：并行扇出 @review（Codex）与 @arch（Gemini CLI）等专项子 Agent，并自动汇聚结构化结论。',
      'feat.4.title': '多节点 Yamux 分布式网格',
      'feat.4.desc':
        '一条 axon node join 命令即可将云端开发机、GPU 工作站与家用服务器连入统一网格。基于 Yamux/WebSocket 多路复用隧道透明中继远程 Worker 与 PTY。',
      'feat.5.title': '务实的合规路由控制',
      'feat.5.desc':
        '用户主权优先、默认 warn 友好提示而非静默中断。自由组合自然语言规则、一键仓库/域名快规则，以及按需开启的 strict 强阻断模式。',
      'feat.6.title': '零丢会话热升级',
      'feat.6.desc':
        '在线升级守护进程绝不中断活跃对话：优雅排空活跃轮次 → 新版本金丝雀健康探针 → 原子切换 → 异常自动回滚，全程无感自愈。',

      'qs.eyebrow': '快速开始',
      'qs.title': '60 秒启动你的个人控制面',
      'qs.subtitle':
        '单一自包含 Go 二进制文件内嵌完整 React Web 控制台，零外部数据库依赖。',
      'qs.step1.title': '安装并启动守护进程',
      'qs.step1.desc':
        '通过一键脚本、npm 或 Docker 安装 axond 与 axon CLI，立即拉起本地控制面。',
      'qs.step2.title': '自动发现已安装官方 CLI',
      'qs.step2.desc':
        '自动识别本机已登录的 Claude Code、Codex、Pi、Gemini CLI、Antigravity CLI 与 DeepSeek Harness，无需迁移或复制凭据。',
      'qs.step3.title': '多端无缝开始编排',
      'qs.step3.desc':
        '在终端执行 axon attach、访问 localhost:7788 打开 Web 任务台，或绑定你的飞书机器人。',

      'cta.title': '掌控你的多引擎 AI Agent 控制面',
      'cta.desc':
        '基于 Apache-2.0 协议开源，以极简高效的单二进制 Go 微内核架构，服务于全天候交付代码的开发者。',
      'cta.star': '去 GitHub 点 Star',
      'cta.releases': '查看 Release 版本',

      'footer.tagline': '24/7 个人 Super Agent 控制面 · Apache-2.0 开源协议',
      'footer.releases': '版本发布',
      'footer.issues': '问题反馈',
      'footer.license': 'Apache-2.0 许可证',
    },
  };

  /* ------------------------------------------------------------------------
     2. Install Commands
     ------------------------------------------------------------------------ */
  const INSTALL_COMMANDS = {
    curl: 'curl -fsSL https://raw.githubusercontent.com/TyrantLucifer/axon/main/scripts/install.sh | bash',
    npm: 'npm i -g @tyrantlucifer/axon-cli && axond &',
    docker: 'docker run -d -p 7788:7788 -v axon-data:/home/axon/.axon ghcr.io/tyrantlucifer/axon:latest',
    source: 'git clone https://github.com/TyrantLucifer/axon.git && cd axon && make build-all',
  };

  /* ------------------------------------------------------------------------
     3. Interactive Mission Control Scenarios (EN + ZH)
     ------------------------------------------------------------------------ */
  const SCENARIOS = {
    switch: {
      surface: { en: 'Web Console', zh: 'Web 控制台' },
      initialEngine: { label: 'Claude Code', cls: 'engine-claude' },
      events: [
        {
          type: 'user',
          sender: { en: 'You · Web Console', zh: '你 · Web 控制台' },
          chip: 'sess_41a · corp',
          text: {
            en: 'Investigate the intermittent deadlock in internal/engine/manager.go during concurrent session handoff.',
            zh: '排查 internal/engine/manager.go 在并发会话交接时偶发的死锁问题。',
          },
          tokens: 184,
        },
        {
          type: 'routing',
          text: {
            en: 'Compliance Router: zone=corp · mode=warn · approved for Claude Code (official stream-json)',
            zh: '合规路由校验通过：zone=corp · mode=warn · 已放行 Claude Code (官方 stream-json)',
          },
          tokens: 210,
        },
        {
          type: 'tool',
          name: 'read_file',
          args: 'internal/engine/manager.go:240-318',
          status: { en: 'ok · 42ms', zh: '完成 · 42ms' },
          tokens: 640,
        },
        {
          type: 'assistant',
          engine: 'Claude Code',
          engineCls: 'engine-claude',
          text: {
            en: 'Root cause isolated: Handoff() holds m.mu.Lock() while calling worker.Close(), which waits on an EventBus callback attempting to re-acquire m.mu.RLock().',
            zh: '已定位根因：Handoff() 持有 m.mu.Lock() 期间同步调用 worker.Close()，而底层 EventBus 回调会再次尝试获取 m.mu.RLock() 导致锁重入死锁。',
          },
          tokens: 1120,
        },
        {
          type: 'handoff',
          newEngine: { label: 'Codex', cls: 'engine-codex' },
          text: {
            en: '/switch codex  →  CanonicalSession snapshot (14 events) + structured handoff injected',
            zh: '/switch codex  →  已注入 CanonicalSession 快照（14 条事件）与结构化上下文交接包',
          },
          tokens: 1290,
        },
        {
          type: 'tool',
          name: 'apply_patch + go test -race',
          args: './internal/engine/...',
          status: { en: 'PASS · 1.8s', zh: '通过 · 1.8s' },
          tokens: 1840,
        },
        {
          type: 'assistant',
          engine: 'Codex',
          engineCls: 'engine-codex',
          text: {
            en: 'Detached worker.Close() outside the mutex critical section and added a deterministic race regression test. Zero races across 50 runs.',
            zh: '已将 worker.Close() 移出互斥锁临界区，并补充了确定性竞态回归测试。连续 50 轮 -race 验证全部通过。',
          },
          code: '--- PASS: TestManagerConcurrentHandoffNoDeadlock (0.14s)\nPASS  ok  axon/internal/engine  1.82s',
          tokens: 2310,
        },
      ],
    },

    delegate: {
      surface: { en: 'Super Agent · Web', zh: 'Super Agent · Web' },
      initialEngine: { label: 'Super Router', cls: 'engine-pi' },
      events: [
        {
          type: 'user',
          sender: { en: 'You · Web Console', zh: '你 · Web 控制台' },
          chip: 'sess_92c · corp',
          text: {
            en: 'Audit PR #482 before release: check concurrency safety and verify A1–A6 architecture boundaries in parallel.',
            zh: '发布前并行审计 PR #482：同时核查并发安全性与 A1–A6 架构边界。',
          },
          tokens: 220,
        },
        {
          type: 'tool',
          name: 'delegate_parallel',
          args: '[@review -> Codex]  +  [@arch -> Gemini CLI]',
          status: { en: '2 workers running', zh: '2 路引擎并发中' },
          tokens: 490,
        },
        {
          type: 'parallel',
          newEngine: { label: 'Codex + Gemini CLI', cls: 'engine-gemini' },
          workers: [
            {
              title: '@review · Codex',
              badgeCls: 'engine-codex',
              status: { en: 'DONE · 4.2s', zh: '完成 · 4.2s' },
              body: {
                en: 'Found 1 P1: upgrade drain channel closed twice on rapid SIGTERM. Suggested sync.Once guard.',
                zh: '发现 1 个 P1：快速 SIGTERM 时 drain channel 可能重复关闭，建议增加 sync.Once 保护。',
              },
            },
            {
              title: '@arch · Gemini CLI',
              badgeCls: 'engine-gemini',
              status: { en: 'DONE · 3.9s', zh: '完成 · 3.9s' },
              body: {
                en: 'A1–A6 boundaries 100% green. internal/core stays stdlib-only; cmd/axond at 418 LOC.',
                zh: 'A1–A6 架构边界 100% 通过：internal/core 零内部依赖，cmd/axond 保持 418 行。',
              },
            },
          ],
          tokens: 1960,
        },
        {
          type: 'assistant',
          engine: 'Super Orchestrator',
          engineCls: 'engine-pi',
          text: {
            en: 'Fan-in synthesis complete: Architecture gates pass cleanly; 1 actionable P1 concurrency fix queued for PR #482 before tag v0.1.0.',
            zh: '并行汇聚完成：所有架构门禁通过；已生成 1 项可落地的 P1 并发修复建议，修复后即可打标发布 v0.1.0。',
          },
          tokens: 2480,
        },
      ],
    },

    feishu: {
      surface: { en: 'Feishu Card → TUI', zh: '飞书卡片 → 终端 TUI' },
      initialEngine: { label: 'Claude Code', cls: 'engine-claude' },
      events: [
        {
          type: 'user',
          sender: { en: 'Mobile · Feishu Bot', zh: '手机端 · 飞书机器人' },
          chip: 'sess_8f2 · general',
          text: {
            en: 'Run canary health verification on staging node-eu-02 and tail the daemon logs.',
            zh: '对预发节点 node-eu-02 执行金丝雀健康检查，并实时跟踪守护进程日志。',
          },
          tokens: 160,
        },
        {
          type: 'tool',
          name: 'nodemesh.exec',
          args: 'node-eu-02 · axon system status --canary',
          status: { en: 'streaming · Yamux', zh: '流式回传 · Yamux' },
          tokens: 520,
        },
        {
          type: 'assistant',
          engine: 'Claude Code',
          engineCls: 'engine-claude',
          text: {
            en: 'Feishu interactive card updated: node-eu-02 canary passed /healthz (p99=11ms), 0 dropped WebSockets.',
            zh: '飞书交互卡片已流式更新：node-eu-02 金丝雀探针通过 /healthz（p99=11ms），WebSocket 零断连。',
          },
          tokens: 940,
        },
        {
          type: 'handoff',
          newSurface: { en: 'Terminal TUI (attached)', zh: '终端 TUI（已接管）' },
          text: {
            en: '$ axon attach sess_8f2  →  Live surface takeover from Feishu to Terminal TUI (0 missed frames)',
            zh: '$ axon attach sess_8f2  →  已从飞书无缝接管至终端 TUI（零帧丢失）',
          },
          tokens: 1080,
        },
        {
          type: 'assistant',
          engine: 'Claude Code',
          engineCls: 'engine-claude',
          text: {
            en: 'Terminal attached. Interactive PTY relay to node-eu-02 is ready — press Ctrl+B to detach back to Feishu anytime.',
            zh: '终端已接管 live 事件流，node-eu-02 交互式 PTY 通道就绪 —— 随时按 Ctrl+B 切回飞书后台托管。',
          },
          code: '[node-eu-02] drain=0ms  canary=OK  atomic_swap=v0.1.0  uptime=14d 06h',
          tokens: 1410,
        },
      ],
    },

    memory: {
      surface: { en: 'Terminal TUI', zh: '终端 TUI' },
      initialEngine: { label: 'Pi', cls: 'engine-pi' },
      events: [
        {
          type: 'user',
          sender: { en: 'You · Terminal TUI', zh: '你 · 终端 TUI' },
          chip: 'sess_7b4 · corp',
          text: {
            en: 'SQLite WAL file grew past 400MB after burst ingest. Have we fixed this pattern before?',
            zh: '突发写入后 SQLite WAL 文件涨到 400MB 以上，我们之前踩过这个坑吗？',
          },
          tokens: 195,
        },
        {
          type: 'tool',
          name: 'mcp://axon/memory_search',
          args: 'query="SQLite WAL checkpoint" scope="corp"',
          status: { en: '2 matches · 9ms', zh: '命中 2 条 · 9ms' },
          tokens: 610,
        },
        {
          type: 'routing',
          text: {
            en: 'OneMemory Vault: recalled pitfall saved by Claude Code 3 days ago · corp scope isolated',
            zh: 'OneMemory 记忆库：召回 3 天前由 Claude Code 沉淀的排坑记录 · corp 域严格隔离',
          },
          tokens: 820,
        },
        {
          type: 'assistant',
          engine: 'Pi',
          engineCls: 'engine-pi',
          text: {
            en: 'Yes — OneMemory note [pitfall/sqlite-wal-starvation] shows long-lived read transactions block PASSIVE checkpoints. Applying PRAGMA wal_autocheckpoint=1000 + periodic TRUNCATE checkpoint.',
            zh: '是的 —— OneMemory 记录 [pitfall/sqlite-wal-starvation] 指出长读事务会阻塞 PASSIVE checkpoint。正在应用 PRAGMA wal_autocheckpoint=1000 与周期性 TRUNCATE 策略。',
          },
          code: 'OneMemory MCP Recall:\n  source: Claude Code (sess_19e, 3d ago)\n  scope:  corp (blocked from general zone)\n  result: WAL size reduced 418MB -> 4.2MB',
          tokens: 1620,
        },
      ],
    },
  };

  /* ------------------------------------------------------------------------
     4. Architecture Blueprint Inspector Data (Nodes + Invariants A1-A6)
     ------------------------------------------------------------------------ */
  const ARCH_DETAILS = {
    surfaces: {
      edges: ['surfaces-kernel'],
      edgeClass: 'active',
      tag: { en: 'Invariant A2 · Surface Decoupling', zh: '不变量 A2 · 交互端解耦' },
      title: { en: 'Multi-Surface Adapters (Web · TUI · Feishu / Lark)', zh: '多端交互适配层（Web · TUI · 飞书 / Lark）' },
      desc: {
        en: 'Every UI surface renders the exact same CanonicalEvent stream through a narrow SessionController contract. Surfaces never reach into workers, SQLite storage, or orchestration internals.',
        zh: '所有交互界面通过极窄的 SessionController 契约订阅同一份 CanonicalEvent 流，绝不直接耦合底层 Worker 进程、SQLite 存储或编排引擎。',
      },
      bullets: {
        en: [
          'Embedded React Web Console served directly from the single axond Go binary over HTTP/WS/SSE',
          'Terminal TUI (axon attach) attaches live to any running session and detaches cleanly without killing turns',
          'Official Feishu / Lark Bot surface with streaming interactive cards and rate-limited event bridge',
          'Zero cross-surface drift: switch mid-turn from mobile chat to terminal with zero missed events',
        ],
        zh: [
          '内嵌 React Web 控制台，直接由单二进制 axond 通过 HTTP/WS/SSE 托管',
          '终端 TUI（axon attach）可随时接管任意活跃会话，断开时不中断执行轮次',
          '官方飞书 / Lark 机器人适配层，支持流式交互卡片与限流安全的事件桥接',
          '多端零状态漂移：手机飞书发起、终端接管、Web 复盘全程共享同一事件时间线',
        ],
      },
    },

    kernel: {
      edges: ['surfaces-kernel', 'kernel-workers', 'kernel-onememory', 'kernel-nodemesh'],
      edgeClass: 'active-indigo',
      tag: { en: 'Invariants A1 · A3 · A6', zh: '不变量 A1 · A3 · A6' },
      title: { en: 'Axon Microkernel (axond)', zh: 'Axon 事件驱动微内核 (axond)' },
      desc: {
        en: 'A single-binary Go daemon built around a pure stdlib-only domain core (internal/core). Persists every turn to append-only JSONL + SQLite WAL while coordinating compliance routing, multi-engine handoff, and zero-loss upgrades.',
        zh: '围绕零内部依赖的纯领域核心（internal/core）构建的单二进制 Go 守护进程。通过仅追加 JSONL + SQLite WAL 持久化所有会话事件，统筹合规路由、多引擎交接与零丢热升级。',
      },
      bullets: {
        en: [
          'Append-only events.jsonl + SQLite WAL ensures crash-safe, immutable session replay',
          'Compliance Router enforces warn-first natural-language rules and opt-in strict corp isolation',
          'Super Orchestrator handles /switch context snapshots, Agent Presets, and parallel subagent fan-in',
          'Zero-Loss Upgrader runs drain → canary probe → atomic swap → automatic rollback',
        ],
        zh: [
          '仅追加 events.jsonl + SQLite WAL，保证崩溃安全与历史事件不可篡改回放',
          '合规路由器提供默认 warn 提示、自然语言规则与按需 strict 隔离保护',
          'Super 编排器统一负责 /switch 上下文快照交接、Agent 预设与并行子任务汇聚',
          '零丢热升级器执行 优雅排空 → 金丝雀探针 → 原子切换 → 异常自动回滚',
        ],
      },
    },

    workers: {
      edges: ['kernel-workers', 'workers-onememory', 'workers-nodemesh'],
      edgeClass: 'active-emerald',
      tag: { en: 'Invariant A4 · Worker Isolation', zh: '不变量 A4 · 引擎严格隔离' },
      title: { en: 'Universal Worker Drivers (Claude · Codex · Pi · Gemini · Agy · DeepSeek)', zh: '通用执行引擎驱动（Claude · Codex · Pi · Gemini · Agy · DeepSeek）' },
      desc: {
        en: 'Each coding engine runs as an unmodified official CLI child process managed via a verified WorkerAdapter contract — guaranteeing deterministic delta streaming, idempotent Cancel/Close, and structured terminal outcomes.',
        zh: '每个编码引擎均以未修改的官方原版 CLI 子进程运行，通过契约测试验证的 WorkerAdapter 接口接入 —— 保证确定性流式输出、幂等取消/关闭与结构化终态。',
      },
      bullets: {
        en: [
          'Strictly isolated from engine, store, and surfaces (verified mechanically by scripts/arch_check.sh)',
          'Zero OAuth token scraping: uses native stream-json, app-server, RPC, ACP, and headless JSON protocols only',
          'Guaranteed terminal EventSystemNotice outcome (completed / interrupted / failed) for every turn',
          'Contract test suite enforces uniform streaming, resume, quota telemetry, and prompt-after-close semantics',
        ],
        zh: [
          '与编排层、存储层、交互层严格隔离（由 scripts/arch_check.sh 在 CI 中自动校验）',
          '零 OAuth 凭据抓取：仅通过官方 stream-json、app-server、RPC、ACP 与 headless JSON 接口通信',
          '每一轮执行都保证产出结构化终态事件（completed / interrupted / failed）',
          '统一的契约测试套件确保所有引擎在续跑、额度遥测、取消与异常处理上行为一致',
        ],
      },
    },

    onememory: {
      edges: ['kernel-onememory', 'workers-onememory'],
      edgeClass: 'active-emerald',
      tag: { en: 'Shared Context · /mcp', zh: '共享上下文 · /mcp' },
      title: { en: 'OneMemory Shared MCP Vault', zh: 'OneMemory 跨引擎共享 MCP 记忆库' },
      desc: {
        en: 'A built-in Model Context Protocol (/mcp) server that gives Claude Code, Codex, Pi, Gemini CLI, Antigravity CLI, and DeepSeek Harness unified access to durable team knowledge and historical session recall — with hard zone scoping.',
        zh: '内置标准 Model Context Protocol（/mcp）服务，让 Claude Code、Codex、Pi、Gemini CLI、Antigravity CLI 与 DeepSeek Harness 共享持久化工程知识与跨会话检索能力，同时强制执行域隔离边界。',
      },
      bullets: {
        en: [
          'Dual-zone partitioning (corp vs general) prevents internal knowledge leaking to personal tools',
          'Tools: memory_search, memory_get, memory_upsert, and cross-session session_recall',
          'Knowledge saved by one engine is immediately discoverable by any other authorized engine',
          'Zero external vector DB required — runs locally with lightweight indexed storage',
        ],
        zh: [
          'corp 与 general 双域分区，防止企业内部知识泄漏至个人外部会话',
          '提供 memory_search、memory_get、memory_upsert 与跨会话 session_recall 工具',
          '任意引擎沉淀的排坑规则，其他授权引擎可在下一秒直接检索复用',
          '零外部向量数据库部署成本，轻量本地索引即开即用',
        ],
      },
    },

    nodemesh: {
      edges: ['kernel-nodemesh', 'workers-nodemesh'],
      edgeClass: 'active',
      tag: { en: 'Invariant A5 · Multi-Node Mesh', zh: '不变量 A5 · 多节点网络隔离' },
      title: { en: 'NodeMesh — Yamux Multi-Node Transport', zh: 'NodeMesh —— Yamux 多节点传输网格' },
      desc: {
        en: 'Stretch your single control plane across laptops, cloud devboxes, and remote GPU hosts using multiplexed Yamux-over-WebSocket tunnels. Completely decoupled from orchestration and storage.',
        zh: '通过基于 WebSocket 的 Yamux 多路复用隧道，将单一控制面无缝延伸至笔记本、云端开发机与远程 GPU 主机，且与核心编排及存储完全隔离。',
      },
      bullets: {
        en: [
          'Join any Linux/macOS host in seconds via axon node join with token authentication',
          'Multiplexes worker NDJSON streams, file operations, and interactive PTY relays on one tunnel',
          'Isolated package (internal/nodemesh) never imports engine, store, or surfaces (Invariant A5)',
          'Automatic reconnect and heartbeat tracking for resilient 24/7 distributed execution',
        ],
        zh: [
          '通过 axon node join 配合 Token 鉴权，数秒即可接入任意 Linux/macOS 主机',
          '单条隧道同时多路复用 Worker 流、文件操作与交互式远程 PTY 终端',
          '独立传输层（internal/nodemesh）遵循不变量 A5，绝不依赖编排、存储或交互层',
          '内建心跳检测与断线自动重连，保障 24/7 跨主机稳定运行',
        ],
      },
    },

    A1: {
      edges: ['surfaces-kernel', 'kernel-workers'],
      edgeClass: 'active-indigo',
      tag: { en: 'Invariant A1 · Enforced in CI', zh: '不变量 A1 · CI 强制校验' },
      title: { en: 'A1 — Pure Domain Core (Zero Internal Imports)', zh: 'A1 —— 纯净领域核心（仅依赖 Go 标准库）' },
      desc: {
        en: 'internal/core depends strictly on the Go standard library. It defines CanonicalSession, CanonicalEvent, AgentPreset, EventBus, and RouterMiddleware without importing any other internal package.',
        zh: 'internal/core 仅允许依赖 Go 标准库，定义 CanonicalSession、CanonicalEvent、EventBus 与路由中间件契约，绝不引入任何其他内部包。',
      },
      bullets: {
        en: [
          '100% deterministic unit tests run with go test -race',
          'Prevents circular dependencies across the entire control plane',
        ],
        zh: [
          '100% 确定性单元测试，全量通过 go test -race 竞态检查',
          '从根源上杜绝整个控制面的循环依赖与概念膨胀',
        ],
      },
    },

    A2: {
      edges: ['surfaces-kernel'],
      edgeClass: 'active',
      tag: { en: 'Invariant A2 · Enforced in CI', zh: '不变量 A2 · CI 强制校验' },
      title: { en: 'A2 — Surface Decoupling', zh: 'A2 —— 交互端彻底解耦' },
      desc: {
        en: 'internal/surface/... (Web HTTP/WS API and Feishu surface) may never import internal/engine, internal/store, or internal/worker directly — all calls flow through surface.SessionController.',
        zh: 'internal/surface/...（Web API 与飞书交互层）禁止直接导入 internal/engine、internal/store 或 internal/worker，所有操作统一经由 surface.SessionController 路由。',
      },
      bullets: {
        en: [
          'Adding a new surface (Slack, Discord, IDE plugin) requires zero engine changes',
          'Every surface ships with offline-safe mock unit tests',
        ],
        zh: [
          '扩展全新交互端（如 Slack、Discord、IDE 插件）无需改动微内核一行代码',
          '每个交互端均配套离线可跑的确定性单元测试',
        ],
      },
    },

    A3: {
      edges: ['kernel-onememory'],
      edgeClass: 'active-indigo',
      tag: { en: 'Invariant A3 · Enforced in CI', zh: '不变量 A3 · CI 强制校验' },
      title: { en: 'A3 — Vendor-Neutral Core Capabilities', zh: 'A3 —— 厂商中立的核心能力层' },
      desc: {
        en: 'Authentication (internal/auth), compliance routing (internal/routing), zero-loss upgrader (internal/upgrade), and agent logs (internal/agentlog) never depend on specific IM platforms or surfaces.',
        zh: '鉴权（auth）、合规路由（routing）、热升级（upgrade）与结构化日志（agentlog）保持完全中立，绝不传递依赖特定 IM 平台或上层交互。',
      },
      bullets: {
        en: [
          'Keeps compliance & upgrade safety auditable in complete isolation',
          'Enables clean open-source reuse across any deployment topology',
        ],
        zh: [
          '让合规路由与升级安全机制可在完全隔离的状态下独立审计与测试',
          '支持在任意私有或开源部署拓扑中干净复用',
        ],
      },
    },

    A4: {
      edges: ['kernel-workers'],
      edgeClass: 'active-emerald',
      tag: { en: 'Invariant A4 · Enforced in CI', zh: '不变量 A4 · CI 强制校验' },
      title: { en: 'A4 — Worker Isolation', zh: 'A4 —— 执行引擎沙箱隔离' },
      desc: {
        en: 'internal/worker/... never transitively imports engine, store, surfaces, or ingestors — and ingestors never import workers. Every CLI driver speaks only canonical events.',
        zh: 'internal/worker/... 绝不传递依赖编排、存储、交互层或信号采集层；所有 CLI 驱动只面向标准事件流契约编程。',
      },
      bullets: {
        en: [
          'Plug in new coding CLIs without touching session persistence or UI code',
          'Verified mechanically by internal/worker/contract_test.go',
        ],
        zh: [
          '接入新的编码 CLI 无需修改会话持久化或前端代码',
          '由 internal/worker/contract_test.go 强制校验协议一致性',
        ],
      },
    },

    A5: {
      edges: ['kernel-nodemesh', 'workers-nodemesh'],
      edgeClass: 'active',
      tag: { en: 'Invariant A5 · Enforced in CI', zh: '不变量 A5 · CI 强制校验' },
      title: { en: 'A5 — NodeMesh Transport Isolation', zh: 'A5 —— NodeMesh 传输层隔离' },
      desc: {
        en: 'internal/nodemesh encapsulates Yamux/WebSocket multiplexing and remote PTY relay with zero dependencies on internal/engine, internal/store, or internal/surface/...',
        zh: 'internal/nodemesh 专注 Yamux/WebSocket 多路复用与远程 PTY 中继，对编排层、存储层与交互层零依赖。',
      },
      bullets: {
        en: [
          'Clean transport boundary simplifies security auditing and latency tuning',
          'Remote workers behave identically to local CLI processes',
        ],
        zh: [
          '清晰的传输边界让安全审计与低延迟调优更可控',
          '远程节点上的 Worker 与本地进程拥有完全一致的调用体验',
        ],
      },
    },

    A6: {
      edges: ['surfaces-kernel', 'kernel-workers', 'kernel-onememory', 'kernel-nodemesh'],
      edgeClass: 'active-indigo',
      tag: { en: 'Invariant A6 · Enforced in CI', zh: '不变量 A6 · CI 强制校验' },
      title: { en: 'A6 — Thin Composition Root (cmd/axond <= 650 LOC)', zh: 'A6 —— 极简装配入口（cmd/axond <= 650 行）' },
      desc: {
        en: 'cmd/axond is strictly a thin wiring composition root capped at 650 non-test Go lines. Concrete worker drivers and platform bridges stay encapsulated in dedicated packages.',
        zh: 'cmd/axond 严格限定为不超过 650 行非测试代码的装配入口，所有具体驱动与平台桥接逻辑均下沉至独立子包。',
      },
      bullets: {
        en: [
          'Startup sequence and dependency graph stay readable in a single glance',
          'Prevents god-file drift as new engines and surfaces are added',
        ],
        zh: [
          '守护进程启动链路与依赖关系一目了然',
          '在持续演进中有效防止入口文件演变为难以维护的巨型文件',
        ],
      },
    },
  };

  /* ------------------------------------------------------------------------
     5. Application State
     ------------------------------------------------------------------------ */
  function detectInitialLang() {
    try {
      const saved = window.localStorage.getItem('axon-lang');
      if (saved === 'en' || saved === 'zh') return saved;
    } catch (_) {
      // ignore storage errors
    }
    const navLang = (navigator.language || '').toLowerCase();
    return navLang.startsWith('zh') ? 'zh' : 'en';
  }

  let currentLang = detectInitialLang();
  let currentInstallTab = 'curl';
  let currentScenario = 'switch';
  let currentArchSelection = 'kernel';
  let demoRunId = 0;
  let toastTimer = null;

  /* ------------------------------------------------------------------------
     6. Utility Helpers
     ------------------------------------------------------------------------ */
  function t(key) {
    return (I18N[currentLang] && I18N[currentLang][key]) || I18N.en[key] || key;
  }

  function pickLang(obj) {
    if (!obj) return '';
    if (typeof obj === 'string') return obj;
    return obj[currentLang] || obj.en || '';
  }

  function showToast(msg) {
    const toast = document.getElementById('toast');
    if (!toast) return;
    toast.textContent = msg;
    toast.classList.add('show');
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      toast.classList.remove('show');
    }, 2200);
  }

  async function copyTextToClipboard(text) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      try {
        await navigator.clipboard.writeText(text);
        return true;
      } catch (_) {
        // fall through to textarea fallback
      }
    }
    try {
      const ta = document.createElement('textarea');
      ta.value = text;
      ta.setAttribute('readonly', '');
      ta.style.position = 'fixed';
      ta.style.opacity = '0';
      document.body.appendChild(ta);
      ta.select();
      const ok = document.execCommand('copy');
      document.body.removeChild(ta);
      return ok;
    } catch (_) {
      return false;
    }
  }

  function escapeHtml(str) {
    return String(str)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  /* ------------------------------------------------------------------------
     7. Bilingual Rendering
     ------------------------------------------------------------------------ */
  function applyLanguage(lang) {
    currentLang = lang === 'zh' ? 'zh' : 'en';
    try {
      window.localStorage.setItem('axon-lang', currentLang);
    } catch (_) {
      // ignore storage errors
    }

    document.documentElement.lang = currentLang === 'zh' ? 'zh-CN' : 'en';
    document.title = t('pageTitle');

    document.querySelectorAll('[data-i18n]').forEach((el) => {
      const key = el.getAttribute('data-i18n');
      if (key) el.textContent = t(key);
    });

    document.querySelectorAll('[data-i18n-html]').forEach((el) => {
      const key = el.getAttribute('data-i18n-html');
      if (key) el.innerHTML = t(key);
    });

    document.querySelectorAll('[data-lang-option]').forEach((pill) => {
      const opt = pill.getAttribute('data-lang-option');
      pill.classList.toggle('active', opt === currentLang);
    });

    document.querySelectorAll('[data-promo-link]').forEach((a) => {
      a.setAttribute('href', `promo.html?lang=${currentLang}`);
    });

    renderArchSelection(currentArchSelection);
    runDemoScenario(currentScenario);
  }

  /* ------------------------------------------------------------------------
     8. Install Bar Controller
     ------------------------------------------------------------------------ */
  function initInstallBar() {
    const tabs = document.querySelectorAll('[data-install-tab]');
    const cmdEl = document.getElementById('install-command');
    const copyBtn = document.getElementById('install-copy-btn');

    function setTab(tabKey) {
      if (!INSTALL_COMMANDS[tabKey]) return;
      currentInstallTab = tabKey;
      if (cmdEl) cmdEl.textContent = INSTALL_COMMANDS[tabKey];
      tabs.forEach((btn) => {
        const isActive = btn.getAttribute('data-install-tab') === tabKey;
        btn.classList.toggle('active', isActive);
        btn.setAttribute('aria-selected', String(isActive));
      });
    }

    tabs.forEach((btn) => {
      btn.addEventListener('click', () => {
        setTab(btn.getAttribute('data-install-tab'));
      });
    });

    if (copyBtn) {
      copyBtn.addEventListener('click', async () => {
        const ok = await copyTextToClipboard(INSTALL_COMMANDS[currentInstallTab]);
        if (!ok) return;
        const label = copyBtn.querySelector('span');
        copyBtn.classList.add('copied');
        if (label) label.textContent = t('common.copied');
        showToast(t('toast.copied'));
        setTimeout(() => {
          copyBtn.classList.remove('copied');
          if (label) label.textContent = t('common.copy');
        }, 1800);
      });
    }

    // Also wire all Quickstart mini-copy buttons
    document.querySelectorAll('[data-copy-cmd]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const cmd = btn.getAttribute('data-copy-cmd');
        if (!cmd) return;
        const ok = await copyTextToClipboard(cmd);
        if (!ok) return;
        btn.classList.add('copied');
        btn.textContent = t('common.copied');
        showToast(t('toast.copied'));
        setTimeout(() => {
          btn.classList.remove('copied');
          btn.textContent = t('common.copy');
        }, 1800);
      });
    });
  }

  /* ------------------------------------------------------------------------
     9. Live Mission Control Demo Player
     ------------------------------------------------------------------------ */
  function createEventCard(ev) {
    const wrap = document.createElement('div');

    if (ev.type === 'user') {
      wrap.className = 'ev-card ev-user';
      wrap.innerHTML = `
        <div class="ev-header">
          <span class="ev-sender">${escapeHtml(pickLang(ev.sender))}</span>
          <span class="ev-chip">${escapeHtml(ev.chip || '')}</span>
        </div>
        <div>${escapeHtml(pickLang(ev.text))}</div>
      `;
      return wrap;
    }

    if (ev.type === 'routing') {
      wrap.className = 'ev-card ev-routing';
      wrap.innerHTML = `<span>🛡️</span><span>${escapeHtml(pickLang(ev.text))}</span>`;
      return wrap;
    }

    if (ev.type === 'tool') {
      wrap.className = 'ev-card ev-tool';
      wrap.innerHTML = `
        <div><span class="ev-tool-name">⚡ ${escapeHtml(ev.name)}</span> <span>${escapeHtml(ev.args || '')}</span></div>
        <span class="ev-tool-status">✓ ${escapeHtml(pickLang(ev.status))}</span>
      `;
      return wrap;
    }

    if (ev.type === 'handoff') {
      wrap.className = 'ev-card ev-handoff';
      wrap.innerHTML = `<span>⇄</span><span>${escapeHtml(pickLang(ev.text))}</span>`;
      return wrap;
    }

    if (ev.type === 'parallel') {
      wrap.className = 'ev-card ev-parallel';
      wrap.style.padding = '0';
      wrap.innerHTML = ev.workers
        .map(
          (w) => `
          <div class="ev-worker-card">
            <div class="ev-worker-top">
              <span class="mc-badge ${escapeHtml(w.badgeCls)}" style="padding:2px 8px;">${escapeHtml(w.title)}</span>
              <span class="ev-tool-status">✓ ${escapeHtml(pickLang(w.status))}</span>
            </div>
            <div style="color: var(--text-secondary);">${escapeHtml(pickLang(w.body))}</div>
          </div>
        `
        )
        .join('');
      return wrap;
    }

    // assistant card (supports animated typing stream)
    wrap.className = 'ev-card ev-assistant';
    wrap.innerHTML = `
      <div class="ev-header">
        <span class="mc-badge ${escapeHtml(ev.engineCls || 'engine-claude')}" style="padding:2px 9px;">${escapeHtml(ev.engine || 'Axon')}</span>
        <span class="ev-chip">stream</span>
      </div>
      <div class="ev-stream-text"></div>
      ${ev.code ? `<pre class="ev-code">${escapeHtml(ev.code)}</pre>` : ''}
    `;
    return wrap;
  }

  function updateEngineBadge(el, engineInfo) {
    if (!el || !engineInfo) return;
    el.className = `mc-badge ${engineInfo.cls}`;
    el.textContent = engineInfo.label;
  }

  function wait(ms) {
    return new Promise((resolve) => setTimeout(resolve, ms));
  }

  async function typeTextInto(el, fullText, runId) {
    const prefersReduced = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    if (prefersReduced) {
      el.textContent = fullText;
      return;
    }
    el.textContent = '';
    const cursor = document.createElement('span');
    cursor.className = 'typing-cursor';
    const textNode = document.createTextNode('');
    el.appendChild(textNode);
    el.appendChild(cursor);

    const step = fullText.length > 100 ? 4 : 2;
    for (let i = 0; i < fullText.length; i += step) {
      if (runId !== demoRunId) return;
      textNode.textContent = fullText.slice(0, i + step);
      await wait(16);
    }
    if (runId !== demoRunId) return;
    textNode.textContent = fullText;
    cursor.remove();
  }

  async function runDemoScenario(scenarioKey) {
    const scenario = SCENARIOS[scenarioKey];
    if (!scenario) return;

    currentScenario = scenarioKey;
    const runId = ++demoRunId;

    // Update active pill & sidebar item states
    document.querySelectorAll('.scenario-pill').forEach((btn) => {
      const active = btn.getAttribute('data-scenario') === scenarioKey;
      btn.classList.toggle('active', active);
      btn.setAttribute('aria-selected', String(active));
    });
    document.querySelectorAll('.mc-session-item').forEach((btn) => {
      btn.classList.toggle('active', btn.getAttribute('data-scenario') === scenarioKey);
    });

    const streamEl = document.getElementById('demo-stream');
    const surfaceEl = document.getElementById('demo-active-surface');
    const engineEl = document.getElementById('demo-active-engine');
    const tokenEl = document.getElementById('demo-token-pill');

    if (!streamEl) return;
    streamEl.innerHTML = '';

    if (surfaceEl) surfaceEl.textContent = pickLang(scenario.surface);
    updateEngineBadge(engineEl, scenario.initialEngine);
    if (tokenEl) tokenEl.textContent = '0 tok';

    for (const ev of scenario.events) {
      if (runId !== demoRunId) return;

      if (ev.newEngine) updateEngineBadge(engineEl, ev.newEngine);
      if (ev.newSurface && surfaceEl) surfaceEl.textContent = pickLang(ev.newSurface);

      const card = createEventCard(ev);
      streamEl.appendChild(card);
      streamEl.scrollTop = streamEl.scrollHeight;

      if (tokenEl && ev.tokens) {
        tokenEl.textContent = `${ev.tokens.toLocaleString()} tok`;
      }

      if (ev.type === 'assistant') {
        const textEl = card.querySelector('.ev-stream-text');
        if (textEl) {
          await typeTextInto(textEl, pickLang(ev.text), runId);
          streamEl.scrollTop = streamEl.scrollHeight;
        }
      }

      if (runId !== demoRunId) return;
      await wait(ev.type === 'tool' || ev.type === 'routing' ? 380 : 520);
    }
  }

  function initDemoWidget() {
    document.querySelectorAll('.scenario-pill, .mc-session-item').forEach((btn) => {
      btn.addEventListener('click', () => {
        const key = btn.getAttribute('data-scenario');
        if (key) runDemoScenario(key);
      });
    });

    const replayBtn = document.getElementById('demo-replay-btn');
    if (replayBtn) {
      replayBtn.addEventListener('click', () => {
        runDemoScenario(currentScenario);
      });
    }
  }

  /* ------------------------------------------------------------------------
     10. Interactive Architecture Blueprint
     ------------------------------------------------------------------------ */
  function renderArchSelection(key) {
    const detail = ARCH_DETAILS[key];
    if (!detail) return;
    currentArchSelection = key;

    // Highlight selected diagram node(s)
    document.querySelectorAll('[data-arch-node]').forEach((node) => {
      node.classList.toggle('selected', node.getAttribute('data-arch-node') === key);
    });

    // Highlight selected invariant pill
    document.querySelectorAll('[data-invariant]').forEach((pill) => {
      pill.classList.toggle('active', pill.getAttribute('data-invariant') === key);
    });

    // Highlight active SVG edges & dim inactive ones
    const activeEdges = new Set(detail.edges || []);
    document.querySelectorAll('.arch-edge').forEach((edge) => {
      const edgeKey = edge.getAttribute('data-edge');
      edge.classList.remove('active', 'active-indigo', 'active-emerald', 'dimmed');
      if (activeEdges.has(edgeKey)) {
        edge.classList.add(detail.edgeClass || 'active');
      } else {
        edge.classList.add('dimmed');
      }
    });

    // Populate inspector panel
    const titleEl = document.getElementById('inspector-title');
    const badgeEl = document.getElementById('inspector-badge');
    const descEl = document.getElementById('inspector-desc');
    const bulletsEl = document.getElementById('inspector-bullets');

    if (titleEl) titleEl.textContent = pickLang(detail.title);
    if (badgeEl) badgeEl.textContent = pickLang(detail.tag);
    if (descEl) descEl.textContent = pickLang(detail.desc);
    if (bulletsEl) {
      const list = pickLang(detail.bullets) || [];
      bulletsEl.innerHTML = list.map((item) => `<li>${escapeHtml(item)}</li>`).join('');
    }
  }

  function initArchitectureBlueprint() {
    document.querySelectorAll('[data-arch-node]').forEach((node) => {
      node.addEventListener('click', () => {
        renderArchSelection(node.getAttribute('data-arch-node'));
      });
    });

    document.querySelectorAll('[data-invariant]').forEach((pill) => {
      pill.addEventListener('click', () => {
        renderArchSelection(pill.getAttribute('data-invariant'));
      });
    });
  }

  /* ------------------------------------------------------------------------
     11. Micro-interactions: Bento Spotlight, Mobile Drawer, Scroll Reveal
     ------------------------------------------------------------------------ */
  function initBentoSpotlight() {
    document.querySelectorAll('.bento-card').forEach((card) => {
      card.addEventListener('pointermove', (e) => {
        const rect = card.getBoundingClientRect();
        card.style.setProperty('--mx', `${e.clientX - rect.left}px`);
        card.style.setProperty('--my', `${e.clientY - rect.top}px`);
      });
    });
  }

  function initMobileNav() {
    const menuBtn = document.getElementById('menu-btn');
    const drawer = document.getElementById('mobile-drawer');
    if (!menuBtn || !drawer) return;

    function setOpen(open) {
      drawer.classList.toggle('open', open);
      drawer.setAttribute('aria-hidden', String(!open));
      menuBtn.setAttribute('aria-expanded', String(open));
    }

    menuBtn.addEventListener('click', () => {
      setOpen(!drawer.classList.contains('open'));
    });

    drawer.querySelectorAll('a').forEach((link) => {
      link.addEventListener('click', () => setOpen(false));
    });

    document.addEventListener('keydown', (e) => {
      if (e.key === 'Escape' && drawer.classList.contains('open')) {
        setOpen(false);
      }
    });
  }

  function initScrollReveal() {
    const targets = document.querySelectorAll('.reveal');
    if (!targets.length) return;

    const prefersReduced = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    if (prefersReduced || !('IntersectionObserver' in window)) {
      targets.forEach((el) => el.classList.add('is-visible'));
      return;
    }

    const observer = new IntersectionObserver(
      (entries) => {
        entries.forEach((entry) => {
          if (entry.isIntersecting) {
            entry.target.classList.add('is-visible');
            observer.unobserve(entry.target);
          }
        });
      },
      { threshold: 0.12, rootMargin: '0px 0px -30px 0px' }
    );

    targets.forEach((el) => observer.observe(el));
  }

  function initLangToggle() {
    const btn = document.getElementById('lang-toggle');
    if (!btn) return;
    btn.addEventListener('click', () => {
      applyLanguage(currentLang === 'en' ? 'zh' : 'en');
    });
  }

  /* ------------------------------------------------------------------------
     12. Boot
     ------------------------------------------------------------------------ */
  document.addEventListener('DOMContentLoaded', () => {
    initLangToggle();
    initInstallBar();
    initDemoWidget();
    initArchitectureBlueprint();
    initBentoSpotlight();
    initMobileNav();
    initScrollReveal();

    // Hydrate initial language, architecture inspector, and live demo
    applyLanguage(currentLang);
  });
})();
