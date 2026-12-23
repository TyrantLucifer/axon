# Personal Super Agent Hub — v1 架构与协议设计文档（RFC）

> [!NOTE]
> **目标定位**：部署在云端开发机 24/7 常驻的个人 Agent 控制面（Control Plane）。统一纳管异构 Coding Agent（Claude Code / Codex / Pi / Gemini CLI / Antigravity CLI / DeepSeek Harness），实现 **飞书主动旁听与决策 → Web / 终端无缝接管同一 Session → 跨模型 OneContext 记忆互通**。

---

## 1. 设计原则与范围边界

### 核心原则
1. **Session、Surface、Worker 三者彻底解耦**：Session 归云端 Daemon 持久化所有；飞书、Web、终端 TUI 只是平等接入的视图客户端；各家 Agent CLI / API 只是可热插拔的执行器。
2. **协议优先，不重复造 Agent 循环**：通过 **ACP（Agent Client Protocol）** 接入未修改的官方订阅 CLI（Codex / Gemini），通过 **MCP（Model Context Protocol）** 向所有 Worker 注入统一的 OneContext 记忆与工具。
3. **合规与防封内置**：
   - 订阅制 CLI 仅用于「人机交互触发」的会话，绝不抽取/反代 OAuth Token，绝不用于 24/7 无人值守后台巡检；
   - 后台自动分诊、摘要、定时巡检统一走按量付费 API / 合规网关；
   - 飞书免拉群旁听采用「事件优先 + 白名单低频轮询 + 令牌桶限速 + 429 退避 + 单锁刷新 Token」。
4. **演进留口子**：在 Session / Repo / Signal / Memory 元数据与 Router 中间件预留 `zone`（如 `default` / `corp` / `personal`）和 `PolicyGuard` 钩子，**一期不做硬隔离拦截，二期可零重构开启**。

### 技术栈
- **后端 Daemon & 终端 CLI/TUI**：**Go**（单静态二进制 `hubd` + `hub`，内嵌 `bubbletea` TUI 与 `go:embed` Web 产物；常驻空载内存约 20–30 MB）。
- **Web 控制台**：**TypeScript + React + Vite**（轻量 SPA，通过 REST + WebSocket 与 `hubd` 通信）。
- **本地存储**：**Append-Only JSONL**（会话事件流）+ **SQLite (WAL + FTS5)**（元数据、Inbox、全文检索索引）+ **纯 Markdown**（个人长期记忆库，人类可直接读写）。

---

## 2. 系统总体拓扑

```mermaid
flowchart TB
    subgraph Surfaces["多端平等入口 (Surfaces)"]
        S_Feishu["飞书 Bot 私聊 / 交互卡片"]
        S_Web["Web 工作台 (TS + React)"]
        S_TUI["终端 TUI (hub attach / Unix Socket)"]
    end

    subgraph Daemon["Personal Agent Daemon (hubd · Go · 云端 24/7)"]
        Bus["Session Event Bus (Pub/Sub)"]
        Core["CanonicalSession 状态机 & Worktree 管理器"]
        Store["Event Store (JSONL) + SQLite (WAL/FTS5)"]
        Handoff["Handoff Compiler (跨引擎交接压缩)"]
        Router["Worker Router (+ 二期 PolicyGuard Hook)"]
        Triage["飞书旁听分诊引擎 (L1 规则 -> L2 廉价 API)"]
        MCP["OneContext MCP Server (本地 Stdio/SSE)"]
    end

    subgraph Workers["可插拔执行层 (WorkerAdapter)"]
        W_ACP["ACP / Stream 通用驱动 (Codex / Gemini CLI / Antigravity CLI)"]
        W_CLI["Claude Code / Pi CLI Adapter"]
        W_DSH["DeepSeek Harness (dsh Headless JSON)"]
    end

    subgraph External["外部信号与持久化知识"]
        E_LarkBot["飞书 Bot WS 长连接 (实时指令/卡片回调)"]
        E_LarkUser["飞书 User OAuth (白名单低频增量 + 用户态事件)"]
        E_Vault["Markdown Memory Vault + 统一 Skills 目录"]
        E_Git["云端 Git 仓库 & Worktrees"]
    end

    S_Feishu <--> E_LarkBot
    E_LarkBot <--> Bus
    S_Web <--> Bus
    S_TUI <--> Bus

    Bus <--> Core
    Core <--> Store
    Core <--> Handoff
    Core <--> Router
    Core <--> E_Git

    E_LarkUser --> Triage
    Triage -->|"P0/P1 推决策卡片"| S_Feishu
    Triage -->|"点击按钮转 Session"| Core

    Router --> W_ACP
    Router --> W_CLI
    Router --> W_DSH

    W_ACP <--> MCP
    W_CLI <--> MCP
    W_DSH <--> MCP
    MCP <--> E_Vault
    MCP <--> Store
```

---

## 3. 核心领域模型与存储设计

### 3.1 CanonicalSession 数据模型
一个任务无论在飞书发起、在 Web 细调、还是在终端接管，亦或中途从 DeepSeek 切换到 Codex，始终对应同一个 `CanonicalSession`：

```go
type Session struct {
    ID              string            // 如 sess_20261207_a1b2c3
    Title           string
    Status          SessionStatus     // idle | running | waiting_approval | paused | archived
    Zone            string            // 预留扩展位，一期默认 "default"，二期支持 "corp" | "personal"
    RepoPath        string            // 目标仓库路径（纯问答/非编码任务可为空）
    WorktreePath    string            // 隔离的 git worktree 目录
    Branch          string            // 自动创建的分支名，如 hub/sess_a1b2c3
    ActiveWorker    WorkerBinding     // 当前绑定的引擎与原生 session ID
    FeishuBinding   *FeishuBinding    // 绑定的飞书 chat_id / root_message_id / card_id
    CreatedAt       time.Time
    UpdatedAt       time.Time
}

type WorkerBinding struct {
    AdapterName     string            // "claude" | "codex" | "pi" | "gemini" | "agy" | "deepseek"
    Model           string            // 可选模型覆盖
    NativeSessionID string            // 用于 resume 或 `hub native` 逃生舱
    PID             int               // 当前运行子进程 PID（休眠时为 0）
}
```

### 3.2 统一 Append-Only 事件流（`~/.agent-hub/sessions/<id>/events.jsonl`）
基于事件溯源设计，所有端（飞书/Web/TUI）仅消费同一套强类型事件：

| `type` | 方向 | 说明 |
| :--- | :--- | :--- |
| `user.message` | Surface → Core | 用户输入，携带 `source_surface`（`feishu`/`web`/`tui`） |
| `worker.delta` | Worker → Surface | 流式思考/正文输出片段 |
| `worker.tool_call` | Worker → Surface | 工具调用摘要（命令、文件读写、MCP 查询） |
| `worker.tool_result` | Worker → Surface | 工具执行结果与耗时 |
| `approval.requested` | Worker → Surface | 权限审批请求（如执行高危命令、写入敏感路径） |
| `approval.resolved` | Surface → Worker | 任意端点击允许/拒绝，同步广播取消其他端弹窗 |
| `worker.switched` | Core → Surface | 跨引擎切换分割线，附带生成的 Handoff 摘要引用 |
| `git.diff_snapshot` | Core → Surface | 回合结束后的变更文件与统计（供 Web DiffView 渲染） |

### 3.3 SQLite 核心表结构（`~/.agent-hub/hub.db`，启用 WAL + FTS5）
- `sessions`：Session 元数据、状态、`zone`、飞书线程映射（支持快速按 `root_message_id` 反查 Session）。
- `inbox_items`：飞书主动旁听抓取的信号记录（`source_chat_id`、`message_id` 去重、`triage_level`、`summary`、`status`、`linked_session_id`）。
- `session_summaries` + `session_summaries_fts`（FTS5 虚拟表）：每次 Session 暂停/结束自动沉淀的结论卡，支持跨 Agent 全文检索。
- `memory_chunks` + `memory_chunks_fts`（FTS5 虚拟表）：同步索引 `~/.agent-hub/vault/**/*.md` 的个人记忆切片。
- `oauth_tokens`：加密/受限权限（`0600`）保存的飞书 User Token 与过期时间。

---

## 4. 四大可扩展插件接口（Go Interfaces）

所有扩展能力严格收敛在以下 4 个接口 + 1 个路由钩子内：

```go
// 1. 异构 Agent 执行器接口（Claude Code / Codex / Pi / Gemini CLI / Antigravity CLI / DeepSeek Harness 均实现此接口）
type WorkerAdapter interface {
    Name() string
    Capabilities() WorkerCaps // 支持 ACP / Resume / MCP / NativeHandoff / HistoryImport 等声明
    Start(ctx context.Context, req StartWorkerReq) (WorkerHandle, error)
}

// 1b. 可选扩展接口：外部历史会话发现与导入（Claude Code / Codex / Pi / Gemini CLI / Antigravity CLI / DeepSeek Harness 等）
type SessionImporter interface {
    Discover(ctx context.Context) ([]ExternalSessionMeta, error)        // 增量扫描各家本地会话目录
    Parse(ctx context.Context, extID string) ([]CanonicalEvent, error)  // 映射为统一事件流
}

type WorkerHandle interface {
    Prompt(ctx context.Context, input PromptInput) error
    RespondApproval(ctx context.Context, approvalID string, decision ApprovalDecision) error
    Cancel(ctx context.Context) error
    NativeSessionID() string
    Events() <-chan CanonicalEvent
    Close() error
}

// 2. 多端视图接口（飞书 / Web / Terminal TUI 平等实现）
type SurfaceAdapter interface {
    Name() string
    Start(ctx context.Context, bus EventBus, ctrl SessionController) error
    NotifyInbox(ctx context.Context, item InboxItem) error // 推送主动分诊决策卡片
}

// 3. 主动旁听信号源接口（飞书 User 轮询 / 飞书事件 / 后续可扩展告警 Webhook / Cron）
type SignalIngestor interface {
    Name() string
    Start(ctx context.Context, emit func(Signal) error) error
}

// 4. OneContext 知识源接口（Memory Vault / Session Recall / Feishu Context）
type ContextProvider interface {
    Name() string
    Tools() []mcp.Tool // 直接注册进内置 OneContext MCP Server
}

// 5. 路由中间件钩子（一期默认直通，二期插入 Zone / DLP 硬隔离策略）
type RouterMiddleware func(next RouteFunc) RouteFunc
```

---

## 5. 关键流程协议设计

### 5.1 「飞书开个头 → Web / 终端无缝接管 → 中途切模型」时序

```mermaid
sequenceDiagram
    participant F as 飞书 (手机端)
    participant D as hubd (云端 Daemon)
    participant W1 as Worker A (DeepSeek)
    participant W2 as Worker B (codex-acp)
    participant T as Web / 终端 TUI (电脑端)

    F->>D: 点击分诊卡片「派 DeepSeek 查日志」
    D->>D: 创建 CanonicalSession + git worktree
    D->>W1: Start + Prompt (注入 OneContext MCP)
    W1-->>D: 流式事件 (worker.delta / tool_call)
    D-->>F: 节流更新飞书卡片 (每 1.5s patch 一次)
    W1-->>D: 定位根因完成，等待下一步

    Note over T: 用户回到电脑，打开 Web 或执行 `hub attach sess_xxx`
    T->>D: Subscribe(sess_xxx, from_seq=0)
    D-->>T: 回放完整 events.jsonl + git diff
    T->>D: 发送 `/switch codex 请按上述根因写修复代码并跑单测`
    D->>W1: 挂起/关闭 Worker A
    D->>D: Handoff Compiler 生成 `.hub/handoff.md`
    D->>W2: Start(同一 worktree) + 注入 Handoff 上下文
    W2-->>D: 流式改代码 + approval.requested
    D-->>T: 实时渲染 Diff 与审批栏
    D-->>F: 同步精简进度回原飞书话题
    T->>D: 点击允许 -> W2 完成单测
```

### 5.2 终端「原生逃生舱」机制（`hub native <session_id>`）
当某次复杂排障你非常想用原汁原味的 `codex` 或 `gemini` 终端界面时：
1. `hub native sess_xxx` 向 `hubd` 发 `PauseForNative(sess_xxx)`；
2. `hubd` 优雅关闭托管的 ACP 子进程（确保原生 session 文件落盘）并锁住该 Session，返回 `worktree_path` + `native_resume_cmd`（如 `codex resume <id>`）；
3. `hub` CLI 直接 `exec` 进入原生 CLI 交互；
4. 你退出原生 CLI 后，`hub` 通知 `hubd` 解除锁定并采集最新 `git diff` 记入事件流，飞书和 Web 端继续可用。

### 5.3 历史会话加载与外部存量会话认领（Resume & Adopt）
系统同时支持「加载 Hub 自己的历史会话」和「纳管之前散落在各家 CLI 里的存量历史会话」：

1. **Hub 自身历史会话恢复（随时重连、跨重启持久化）**
   - 所有会话事件持久化在 `events.jsonl` 与 SQLite 中，重启 `hubd` 或开发机后零丢失。
   - 再次打开旧会话时：
     - **原引擎续聊**：优先通过 ACP `session/load` 或 CLI `--resume <native_session_id>` 唤醒底层原始上下文；
     - **兜底 / 换引擎续聊**：若底层原生会话已过期或用户切换了引擎，自动走 Handoff Compiler 从 `events.jsonl` 编译交接包无缝续接。
2. **外部存量历史会话索引与认领（Claude Code / Codex / Pi / Gemini CLI / Antigravity CLI / DeepSeek Harness）**
   - 各主流 CLI 的历史会话本质均为本地结构化文件（如 `~/.claude/projects/**/*.jsonl`、`~/.codex/sessions/**/*.jsonl`、`~/.pi/agent/sessions/**/*.jsonl`、`~/.gemini/tmp/*/chats/*.json`、`~/.gemini/antigravity*/brain/**/transcript.jsonl` 及 `~/.dsh/sessions/**/*.jsonl`）。
   - **增量索引入 OneContext**：后台 `history_indexer` 按文件 `mtime` 增量解析并写入 `session_summaries_fts`，部署第一天即可通过 Web / `onecontext-mcp` 检索过去散落在所有工具里的历史对话。
   - **一键认领接管（`hub adopt` / Web 点击接管）**：将外部历史映射成标准 `CanonicalSession` 并绑定原 `native_session_id` 与工作目录，既可用原引擎直接 `resume` 续聊，也能直接 `/switch` 切其他模型接着干。
   - **Mac 端旧历史归档**：Mac 本地存量会话目录一次性 `rsync` 到云端 `~/.agent-hub/imported_archives/mac/` 后即可自动纳入只读检索与 Handoff 续聊。

---

## 6. 飞书双身份旁听与防风控设计

> [!IMPORTANT]
> **防风控硬约束**：绝不遍历全量群聊做高频轮询；所有轮询仅限用户明确配置的**白名单**，且内置全局限速与退避。

### 6.1 配置文件驱动的白名单与频率控制（`~/.agent-hub/config.yaml`）
```yaml
feishu:
  bot:
    app_id: "cli_xxx"
    app_secret_env: "FEISHU_APP_SECRET"
    mode: "websocket"                  # 官方长连接，无需公网域名
  user_ingestor:
    enabled: true
    token_refresh_lock: "singleflight" # 严格单锁刷新一次性 refresh_token
    rate_limit:
      qps: 2                           # 本地令牌桶严格控速
      burst: 5
      respect_retry_after: true        # 遇 429/99991400 严格按 x-ogw-ratelimit-reset 休眠
    watchlist:
      include_feed_shortcuts: true     # 自动纳入飞书置顶会话（上限 15 个）
      extra_chat_ids: []               # 手动补充的关键群/私聊白名单
      max_total_chats: 20              # 硬上限，防误配导致全量扫群
      poll_interval_sec: 90            # 白名单增量检查间隔（+15% 随机抖动）
      only_unread: true                # 结合 read_status，已读消息直接跳过
    digest_schedule:
      enabled: true
      cron: "0 12,18 * * 1-5"          # 工作日午/晚汇总其余非静音群
```

### 6.2 三段式分诊漏斗（Triage Engine）
1. **L0 实时事件（0 轮询）**：Bot 私聊指令、`card.action.trigger`、用户态实时事件（文档 `@你` 评论、审批任务、会议纪要生成）。
2. **L1 规则预筛（0 Token）**：白名单增量拉到新未读消息后，按「VIP 发信人 / `@你` / 故障关键词 / 同群短时爆发消息数」先过滤；纯闲聊/表情直接静默存档。
3. **L2 廉价 API 模型研判（如 DeepSeek / Flash）**：按群做 **30 秒防抖聚合**，结合 OneContext 检索近期项目背景，输出结构化 JSON（`P0/P1/P2/ignore` + 1 句摘要 + 推荐动作按钮）：
   - `P0 / P1`：立即向你的 Bot 私聊发交互卡片（含 `[派 DeepSeek 排查]` `[派 Codex 修复]` `[草拟回复]` `[Web 接管]` `[忽略]`）。
   - `P2`：写入 `inbox_items`，合并进午/晚 Digest 卡片。

---

## 7. OneContext 共享层设计

通过 `axond` 内置的 **`onecontext-mcp`**，自动注入到 Claude Code / Codex / Pi / Gemini CLI / Antigravity CLI / DeepSeek Harness 的 MCP 配置中：

| MCP Tool | 能力 | 底层实现 |
| :--- | :--- | :--- |
| `memory_search(query, scope)` | 检索你的长期偏好、项目架构笔记、常用排障手册、人物职责 | `~/.agent-hub/vault/*.md` + SQLite FTS5（二期可加 Embedding 向量混合检索） |
| `memory_upsert(topic, content)` | 沉淀新结论/踩坑记录（自动带时间戳与来源 Session） | 原子写入 Markdown 文件并增量刷新 FTS5 |
| `session_recall(query)` | 跨 Agent 检索历史任意会话的结论与修改记录 | 查询 `session_summaries_fts` + 按需读取对应 `events.jsonl` |
| `feishu_context_fetch(ref)` | 按需读取关联的飞书文档 / 群聊近期上下文 | 复用飞书 User OAuth 客户端（带缓存与限流） |

**统一 Skills 同步（`hub sync-skills`）**：
维护唯一真源 `~/.agent-hub/skills/`，一键软链/生成配置同步至 Claude Code / Codex / Pi / Gemini CLI / Antigravity CLI / DeepSeek Harness 各自识别的目录，确保换引擎不丢工作习惯。

---

## 8. 工程目录与三阶段落地路线

### 8.1 代码仓库结构
```text
agent-hub/
├── cmd/
│   ├── hubd/                 # 常驻守护进程（HTTP/WS + Unix Socket + MCP + embed Web）
│   └── hub/                  # 终端 CLI + Bubbletea TUI（ls/new/attach/native/switch）
├── internal/
│   ├── core/                 # Session / EventLog / EventBus / Worktree / Handoff / Router
│   ├── worker/               # WorkerAdapter + cli/ (claude / codex / pi / gemini / agy / dsh)
│   ├── surface/              # SurfaceAdapter + feishu/ + web/ + tui/
│   ├── ingestor/             # SignalIngestor + feishu_user/ + triage/ + cron/
│   └── onecontext/           # MCP Server + Vault + FTS5 Recall + Skills Sync
├── web/                      # TypeScript + React + Vite
└── docs/                     # RFC 与协议 Schema
```

### 8.2 开工前 30 分钟 Spike 验证清单（建议先做）
1. **ACP 实测**：在云端开发机验证 `codex-acp`（或 `codex` CLI）与 `gemini --acp` 的实际启动参数、JSON-RPC 握手及 MCP 注入方式。
2. **飞书 User Token 权限核验**：验证自建应用在当前飞书租户下申请 `im:chat:readonly`、`im:message:readonly`、`im:message.group_msg` 等用户态 scope 的审批流程与实际返回字段。
3. **Web 访问通道确认**：确认从本机浏览器访问云端 `axond` 端口的首选方式（如 `ssh -L` 固定本地端口、Tailscale 或反向代理）。

### 8.3 三阶段开发计划
- **Phase 1（核心引擎 + Web/终端接管 + 切模型）**：
  - 搭建 `hubd` 微内核（Session + JSONL Event Store + SQLite + `git worktree` + Event Bus）；
  - 实现通用 `acp` WorkerAdapter（打通 Codex + Gemini）及 OpenAI-Compat/DeepSeek Adapter；
  - 交付基础版 Web UI（Session 列表、实时对话、Diff 视图、`/switch` 切换、审批弹窗）与终端 `hub attach` / `hub native`。
- **Phase 2（飞书双向闭环 + 白名单主动旁听）**：
  - 接入飞书 Bot WebSocket 长连接与交互卡片（飞书发起 ↔ Web/终端无缝接管）；
  - 上线飞书 User 身份白名单增量旁听 + 限流退避 + L1/L2 三段式分诊引擎。
- **Phase 3（OneContext 闭环 + 二期隔离能力）**：
  - 上线 `onecontext-mcp`（Vault + 跨 Session 检索 + 飞书文档按需读）与 `hub sync-skills`；
  - 按需开启预留的 `zone` 路由策略钩子，实现企业/个人双域硬隔离。
