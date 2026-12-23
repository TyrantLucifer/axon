# Axon SuperAgent v2 — Personal Agent OS（第二管家）技术方案 RFC

> **状态**：Approved（已与 Codex 完成编码前评审并合入全部 3 项 P0 + 5 项 P1 修订，进入 RSI 并行开发）  
> **目标**：彻底重构 Axon 的 SuperAgent 控制面与上下文管理架构，从「单会话硬扛 + 割裂多入口 + 400 字有损交接」演进为 **「四层正交的 Personal Agent OS」**，实现真正全知连贯、并发不阻塞、合规强隔离、高可扩展的 24/7 个人第二管家。

---

## 1. 设计哲学与非目标

### 核心原则
1. **架构优雅优先，Token 治理后置**：第一阶段优先追求**领域模型纯粹、认知质量最高（零 Context Rot）、扩展性最强、无历史包袱**；Token 压缩与 Prompt Cache 精细优化作为第二阶段策略插件，收敛在 `ContextAssembler` 与 `SemanticObserver` 内部，不侵入核心契约。
2. **真相属于控制面，不属于聊天窗口**：所有活事项（Case）、关系图谱、决策承诺、证据索引均以结构化形态持久化在 SQLite（Canonical World Model）中。任何 LLM 对话窗口（包括主脑本身）都是**可随时无损重建的认知视图（Ephemeral Working View）**。
3. **干活隔离，知情汇流**：用户直连工作会话（话题群 RSI、业务仓库编码、普通群 `/axon`、Web 深聊）与委派专家继续在各自隔离上下文与 Worktree 中高吞吐并发执行；后台异步 `SemanticObserver` 将全量进展实时提炼并织入统一世界模型。
4. **严守架构红线与防封红线**：
   - 100% 遵循 `AGENTS.md` 中的 **A1–A6** 架构不变量（`scripts/arch_check.sh` 机械验证）；
   - 后台异步 `SemanticObserver` 仅使用按量付费 Utility LLM / 合规网关（`utilityRunner`），绝不使用消费级订阅 CLI 做 24/7 无人值守轮询；离线/测试环境具备确定性零外部依赖降级路径。
5. **不背历史包袱，数据干净迁移**：不为了旧版 `super_handover_latest` 单文本 hack 或时间戳猜 Mission 的旧逻辑妥协架构；通过幂等的启动期数据迁移与回填（`BackfillWorldModelFromLegacy`），将存量近期活跃会话、告警、委派、决策卡规整导入新世界模型。

---

## 2. 四层正交架构总览

```text
┌────────────────────────────────────────────────────────────────────────────┐
│ Layer 4 · Thin Surfaces & Unified Ingress（薄接入层 + 唯一统一路由器）         │
│   飞书(私聊/普通群/话题工作台/监控群) | Web | CLI | 未来: 邮件/GitHub/Webhook │
│   全部封装为 IngressEnvelope(request_id, surface, zone, actor, content)     │
└────────────────────────────────────┬───────────────────────────────────────┘
                                     ▼
┌────────────────────────────────────────────────────────────────────────────┐
│ Layer 3 · Cognition & Execution Plane（双轨认知与执行层）                     │
│                                                                            │
│  ┌──────────────────────────────┐     ┌──────────────────────────────────┐ │
│  │  Chief of Staff（第二管家）    │     │  Concurrent Executors（执行进程） │ │
│  │  · 声明式 ContextAssembler    │◄───►│  · 话题群 / RSI / 项目编码会话    │ │
│  │  · 并案/预警/统筹/派编队/拍板  │     │  · 普通群 /axon / Web 深度会话    │ │
│  │  · 无损 Soft Rollover 轮换    │     │  · 管家派出的并行专家子会话        │ │
│  └──────────────┬───────────────┘     └────────────────┬─────────────────┘ │
│                 │           Emit DomainEvent           │                   │
└─────────────────┼──────────────────────────────────────┼───────────────────┘
                  ▼                                      ▼
┌────────────────────────────────────────────────────────────────────────────┐
│ Layer 2 · Semantic Observer（异步语义观察与因果建图层 · Utility LLM）         │
│   订阅全量终态事件（60s 防抖 + SQLite 持久游标），不阻塞任何交互，             │
│   持续提纯 Case 状态，并建立 same_incident / risk_cluster / follow_up 关系   │
└────────────────────────────────────┬───────────────────────────────────────┘
                                     ▼
┌────────────────────────────────────────────────────────────────────────────┐
│ Layer 1 · Canonical World Model（系统唯一真相源 · SQLite WAL/FTS5 + Vault）   │
│   · cases / case_events / case_relations / super_rollovers / cases_fts     │
│   · 合规分区物理投影（corp vs personal） + OneMemory + AutoDream            │
└────────────────────────────────────────────────────────────────────────────┘
```

### 包归属与 A1–A6 映射

| 包路径 | 新增/变更职责 | 满足不变量 |
| :--- | :--- | :--- |
| `internal/core` | 纯领域模型：`world.go`（`Case`, `CaseEvent`, `CaseRelation`, `SuperRolloverSnapshot`, `WorldOverview`）、`ingress.go`（`IngressEnvelope`, `IngressDecision`）、扩展 `DecisionOption.Effect`（`ack\|execute`） | **A1**（纯 Go stdlib） |
| `internal/store` | `world.go`：SQLite Schema 迁移、CRUD、FTS5 检索、`observer_cursors`、`super_rollovers`、幂等历史回填 `BackfillWorldModel`、决策卡条件更新 | 仅依赖 `core` |
| `internal/engine` | `world_observer.go`（异步 `SemanticObserver`）、`context_assembler.go`（声明式上下文装配与开局注水）、`super_rollover.go`（原子无损滚动轮换）、`ingress_router.go`（统一入口决策）、`super.go`（静默 `ack` 结算、`ROUTER.md` 升级） | 编排核心 |
| `internal/surface/httpapi` | `world.go`：`/api/v1/world/*`（Cases / Relations / Overview / Rollover）、决策卡 `ack` 透传 | **A2**（仅调窄接口） |
| `internal/surface/feishu` & `internal/feishubridge` | `request_id` 精确回复目标绑定（消除 FIFO 串台）、修复普通群 `/axon` 误导文案、修复私聊合并转发粘滞绑定、补齐私聊/工作台 `/super` 命令、接入 `IngressRouter` | **A2 / A6** |
| `cmd/axon` | `world.go`：`axon world cases/case/link/resolve/ask` 控制面命令；`axon super reply` 新增 `--ack-opt` 标记 | 薄 CLI |
| `web/src` | `WorldBoard` 组件集成进主脑工作区：实时活态势板、关系徽章（并案/风险簇/衍生）、关联会话一键跳转与一键归档 | React SPA |

---

## 3. Layer 1：Canonical World Model 详细设计

### 3.1 核心领域类型（`internal/core/world.go`，纯 stdlib）

```go
type CaseKind string
const (
    CaseKindIncident   CaseKind = "incident"    // 线上报警 / 排障事故
    CaseKindCoding     CaseKind = "coding"      // 仓库开发 / Bug 修复 / MR
    CaseKindRSI        CaseKind = "rsi"         // Axon 自身 RSI 进化
    CaseKindGroupTopic CaseKind = "group_topic" // 普通群 /axon 讨论或随手排查
    CaseKindResearch   CaseKind = "research"    // 架构调研 / 长文分析
    CaseKindGeneral    CaseKind = "general"     // 通用事项
)

type CaseStatus string
const (
    CaseStatusOpen          CaseStatus = "open"
    CaseStatusInvestigating CaseStatus = "investigating"
    CaseStatusWaitingUser   CaseStatus = "waiting_user"
    CaseStatusResolved      CaseStatus = "resolved"
    CaseStatusArchived      CaseStatus = "archived"
)

type CaseRelationType string
const (
    CaseRelSameIncident  CaseRelationType = "same_incident"   // 同实例/同事故并案
    CaseRelSameRootCause CaseRelationType = "same_root_cause" // 同根因归并
    CaseRelRiskCluster   CaseRelationType = "risk_cluster"    // 同负责人/资源组风险簇（保留独立样本，支撑三连挂预警）
    CaseRelFollowUpOf    CaseRelationType = "follow_up_of"    // 衍生任务（如报警 -> 话题群 RSI 修复）
    CaseRelBlocks        CaseRelationType = "blocks"
    CaseRelRelated       CaseRelationType = "related"
)
```

关键结构字段：
- **`Case`**：`ID` (`case_...`), `Zone` (`corp` | `personal`), `Kind`, `Status`, `Priority` (`P0`..`P3`), `Title`, `Summary`, `NextAction`, `Fingerprint`（可选强标识，如报警实例 ID / MR URL / SessionID）, `Entities []string`（仓库、服务、资源组、关键人、群名）, `PrimarySessionID`, `SourceSurface`, `SourceChatID`, `Audience` (`private` | `public_group`), `Version int64`（乐观锁）, `CreatedAt`, `UpdatedAt`, `LastEventAt`, `ResolvedAt *time.Time`。
- **`CaseEvent`**：`ID`, `CaseID`, `SessionID`, `EventSeq`, `Source`, `Kind` (`created` | `progress` | `alert` | `delegation_done` | `decision_created` | `decision_resolved` | `merged` | `resolved`), `Fact`, `OccurredAt`。
- **`CaseRelation`**：`ID`, `CaseID`, `TargetCaseID`, `Relation`, `Confidence float64`, `Evidence`, `Confirmed bool`, `CreatedAt`。
- **`SuperRolloverSnapshot`**：`ID`, `SessionID`, `Zone`, `Generation int`, `Trigger`, `ContextPercent`, `PrevNativeSessionID`, `ActiveCaseIDs []string`, `WorldSnapshot string`, `DialogueHorizon string`, `Status` (`staged` | `active` | `rolled_back`), `CreatedAt`。

### 3.2 SQLite Schema（`internal/store/world.go`）

```sql
CREATE TABLE IF NOT EXISTS cases (
    id TEXT PRIMARY KEY,
    zone TEXT NOT NULL DEFAULT 'corp',
    kind TEXT NOT NULL DEFAULT 'general',
    status TEXT NOT NULL DEFAULT 'open',
    priority TEXT NOT NULL DEFAULT 'P2',
    title TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    next_action TEXT NOT NULL DEFAULT '',
    fingerprint TEXT NOT NULL DEFAULT '',
    entities_json TEXT NOT NULL DEFAULT '[]',
    primary_session_id TEXT NOT NULL DEFAULT '',
    source_surface TEXT NOT NULL DEFAULT '',
    source_chat_id TEXT NOT NULL DEFAULT '',
    audience TEXT NOT NULL DEFAULT 'private',
    version INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    last_event_at TEXT NOT NULL,
    resolved_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_cases_zone_status ON cases(zone, status, last_event_at DESC);
CREATE INDEX IF NOT EXISTS idx_cases_session ON cases(primary_session_id);
CREATE INDEX IF NOT EXISTS idx_cases_fingerprint ON cases(zone, fingerprint) WHERE fingerprint != '';

CREATE TABLE IF NOT EXISTS case_events (
    id TEXT PRIMARY KEY,
    case_id TEXT NOT NULL,
    session_id TEXT NOT NULL DEFAULT '',
    event_seq INTEGER NOT NULL DEFAULT 0,
    dedupe_key TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL DEFAULT 'progress',
    fact TEXT NOT NULL DEFAULT '',
    occurred_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_case_events_session_seq
    ON case_events(session_id, event_seq, kind)
    WHERE session_id != '' AND event_seq > 0;
CREATE UNIQUE INDEX IF NOT EXISTS idx_case_events_dedupe
    ON case_events(dedupe_key)
    WHERE dedupe_key != '';
CREATE INDEX IF NOT EXISTS idx_case_events_case ON case_events(case_id, occurred_at DESC);

CREATE TABLE IF NOT EXISTS world_meta (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS world_pending_events (
    id TEXT PRIMARY KEY,
    dedupe_key TEXT NOT NULL UNIQUE,
    zone TEXT NOT NULL DEFAULT 'corp',
    audience TEXT NOT NULL DEFAULT 'private',
    source_chat_id TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL DEFAULT '',
    payload_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS case_relations (
    id TEXT PRIMARY KEY,
    case_id TEXT NOT NULL,
    target_case_id TEXT NOT NULL,
    relation TEXT NOT NULL,
    confidence REAL NOT NULL DEFAULT 0.8,
    evidence TEXT NOT NULL DEFAULT '',
    confirmed INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    UNIQUE(case_id, target_case_id, relation)
);
CREATE INDEX IF NOT EXISTS idx_case_relations_case ON case_relations(case_id);
CREATE INDEX IF NOT EXISTS idx_case_relations_target ON case_relations(target_case_id);

CREATE TABLE IF NOT EXISTS observer_cursors (
    session_id TEXT PRIMARY KEY,
    last_event_seq INTEGER NOT NULL DEFAULT 0,
    case_id TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS super_rollovers (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL,
    zone TEXT NOT NULL DEFAULT 'corp',
    generation INTEGER NOT NULL DEFAULT 1,
    trigger TEXT NOT NULL DEFAULT 'auto',
    context_percent REAL NOT NULL DEFAULT 0,
    prev_native_session_id TEXT NOT NULL DEFAULT '',
    active_case_ids_json TEXT NOT NULL DEFAULT '[]',
    world_snapshot TEXT NOT NULL DEFAULT '',
    dialogue_horizon TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'active',
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_super_rollovers_sess ON super_rollovers(session_id, generation DESC);

CREATE VIRTUAL TABLE IF NOT EXISTS cases_fts USING fts5(
    case_id UNINDEXED,
    zone UNINDEXED,
    title,
    summary,
    entities,
    facts
);
```

> **FTS5 同步铁律（Codex P1-4）**：FTS5 不支持按非 rowid 列 `REPLACE`，凡 `Case` / `CaseEvent` 增删改合并，一律在**同一 SQLite 事务内**执行 `DELETE FROM cases_fts WHERE case_id = ?` 后重新 `INSERT`。

### 3.3 存量历史数据无痛迁移（`BackfillWorldModel`）
启动时检查 `world_meta(key='backfill_v2_done')`（幂等，只执行一次）：
1. 扫描最近 14 天内原生 Axon 会话（排除 `external_key != ''` 外部导入归档和 `is_super = 1`），按 `agent_preset_id` / `category` / `title` 映射为 `Case`（`rsi` / `coding` / `incident` / `group_topic`），记录 `observer_cursors` 并插入初始 `case_events`（稳定 `dedupe_key`）；
2. 扫描最近 14 天 `inbox_items`（特别是 P0/P1 监控报警），按 `dedupe_key = "inbox:" + item.ID` 归入对应 `Case` 或新建 `incident` Case；
3. 扫描最近 14 天以及**所有历史未决（`state = 'pending'`）** `decision_cards`：按归属会话/主脑挂接到对应 `Case` 上，未决卡置 `Case.Status = waiting_user`；
4. 扫描最近 14 天 `delegations`：同一 `batch_id` 合并挂接，`batch_id == ""` 的旧单条委派按 `delegation.ID` 独立归档；
5. 事务内同步重建 `cases_fts` 索引。整个回填纯 SQLite 事务完成（< 200ms），不依赖外部网络或 LLM，确保上线第一秒大管家就完整“看见”你过去两周全部工作现场。

### 3.4 Codex 联合评审 P0/P1 安全与并发不变量（编码铁律）
1. **主脑按 `zone` 物理隔离（P0-1）**：`FindSuperSessionByZone(ctx, zone)` / `GetOrCreateSuperSessionForZone(ctx, zone)` 严格按 `corp | personal` 物理隔离主脑 `NativeSessionID`、`super_rollovers`、`cases` 与委派回流；所有注入和 `world` 工具同时校验目标引擎 `TrustTier`；`SemanticObserver` 仅允许使用合规付费 Utility 通道，绝不回落消费级订阅 CLI。
2. **共享群严格受众隔离（P0-2）**：普通同事群 `/super` 不将私脑私密上下文直接回显到共享群；`public_group` Case 在候选检索、合并、建关系、开局注水全链路均强制校验 `audience == 'public_group' && source_chat_id != '' && source_chat_id == targetChatID`，绝不把私密事实合入共享群 Case。
3. **`request_id` 全链路闭环（P0-3）**：派发前生成并绑定 `request_id`，贯穿 `queuedPromptEntry`、`DeferredPrompt`、`EventUserMessage`、`FailAutoReplyTarget`、批次回调与 `presenter.go`；`ensureLiveTurn` 严格按 `request_id` 精确匹配单一队列，绝不同时弹两队或猜群，旧 FIFO 仅消费 `request_id == ""` 遗留项。
4. **Observer 零丢事件（P1-5）**：内存队列仅作唤醒信号；JSONL 源按 `session_id` 串行读取 `observer_cursors` 后连续补读并同事务推进游标（遇 `Case.Version` 冲突重试）；非 JSONL 源写入 `world_pending_events` 持久表并支持启动补扫。
5. **Rollover 无死锁与原子恢复（P1-6）**：严禁持 `slot.mu` 时调用 `deferPromptDuringDrain` 或 `handle.Close()`；快照写入 `super_rollovers`（按 `generation` 条件提交）与清空 `sessions.native_session_id` 在**同一 SQLite 事务**内完成；轮换完毕（无论成败）在锁外安全释放旧 handle 并恢复排队请求。
6. **决策卡原子状态机（P1-7）**：`Pick` / `Dismiss` / `SmartPending` 全部采用 SQLite 条件更新（`RowsAffected == 1`）；仅胜者写 `CaseEvent` 与触发动作；自由文本优先于 `ack`；仅当关联 `Case` 无其他 `pending` 卡时才自动置 `resolved`；发送错误显式返回不静默吞掉。

---

## 4. Layer 2：异步 `SemanticObserver`（全量会话语义精炼与因果建图）

挂载点：`internal/engine/world_observer.go`，在 `turn_pipeline.go` 终态处、委派完成处、决策卡创建/结算处、Inbox 告警入库处调用非阻塞 `m.NotifyWorldEvent(evt)`。

### 执行流与安全约束
1. **非阻塞有界队列 + 防抖 + 持久游标**：
   - 每个 `session_id` 防抖合并（普通进展 30s，完成/失败/告警/决策卡立即入队），由固定并发池（`obsSem` 容量 2）异步消费；
   - 消费前读取 `observer_cursors`，跳过已处理的 `event_seq`，消费后与 `Case / CaseEvent` 更新在 SQLite 事务中一并推进游标，确保进程重启不丢不重。
2. **合规分区硬隔离**：
   - `NormalizeWorldZone(sess.Zone)`：`personal` → `personal`；`corp` / `default` / `""` → `corp`（未知非空值保守归 `corp` 且不跨区共享）；
   - Observer 检索候选关联 Case 时**严格加 `WHERE zone = ?`**，绝不跨 `corp / personal` 建立关联或合并！
3. **LLM-First 语义精炼（带确定性兜底）**：
   - 拉取同 `zone` 下最近 20 条活跃或 72h 内闭环的 `Case` 精简清单作为候选集；
   - 调用 `m.utilityRunner`（遵循 Anti-Ban 规则，仅走合规 Utility LLM）输出严格 JSON：
     - `action`: `"update_existing" | "create_new" | "merge_into"`
     - `target_case_id`: 命中已有 Case 时填入
     - `kind / priority / status / title / summary / next_action / entities`
     - `relations`: `[{target_case_id, relation, confidence, evidence}]`（显式指导区分：`same_incident` 合并；同人/同资源组连续失败保持独立 Case 并建 `risk_cluster`；话题群修线上故障建 `follow_up_of`）
   - 若 Utility LLM 未配置、超时或返回非合法 JSON：自动无缝降级为确定性规则路径（按 `session_id` / `fingerprint` 命中已有 Case 或新建，并用 `extractFinalAssistantConclusion` 填充事实），保证离线单测 100% 确定性通过。
4. **永不反向唤醒主脑**：外部独立会话（话题群 / `/axon` / Web）汇流进 World Model 时，**只写数据库、更新 FTS5、推送轻量前端 SSE/WS 刷新事件**，绝不给主脑发 Prompt。

---

## 5. Layer 3：声明式 `ContextAssembler`、管家工具与无损 `Soft Rollover`

### 5.1 声明式 `ContextAssembler`（`internal/engine/context_assembler.go`）
定义清晰接口，为第二阶段 Token 治理预留零侵入替换口：

```go
type ContextAssembler interface {
    AssembleBrainContext(ctx context.Context, zone string, opts AssembleOptions) (string, []string, error)
    HydrateSessionContext(ctx context.Context, sess core.Session, initialPrompt string, isPublicGroup bool) (string, error)
}
```

1. **`AssembleBrainContext`（大管家全景视野）**：
   - 直接从 SQLite World Model 按 `zone` 装配纯净结构化文本：
     - **A. 待决事项与高优进行中 Case（永不截断）**：所有 `waiting_user` 与 `P0/P1` 活跃 Case；
     - **B. 其他活跃 Case（话题群 RSI / 仓库编码 / 群 `/axon`）**：最近 72h 内最多 25 条，每条含 `[case_id] [kind|status|priority] Title · 摘要 · 下一步 · 关联会话 sess_xxx · 关系(risk_cluster/follow_up_of -> case_yyy)`；
     - **C. 最近 24h 已闭环 Case 速览**：最多 10 条（防止刚修完的问题又被重复排查）。
   - 同时把 `BuildSuperRouterContext` 里原先直接调用未过滤 `vault.List(ctx, 50)` 读取 `super_handover_latest` 的合规旁路彻底删除，改为按 `zone` 从 `super_rollovers` 表读取！
2. **`HydrateSessionContext`（话题群 / Web 开新活语义注水）**：
   - 新开非主脑会话、且 `initialPrompt` 不为空时触发；
   - **共享群安全门控**：若 `isPublicGroup == true`（普通同事群 `/axon`），只允许召回 `source_chat_id == currentChatID` 的 Case，**绝不把私密或其它群的 Case 泄漏到共享同事群**！
   - 若为个人私密空间（话题工作台群 / Web / 私聊），在同 `zone` 内通过 `cases_fts` + 实体重叠召回相关性最高的 1–2 个活跃 `Case`，以紧凑的 `[关联全局背景 · 供参考]` 块注入首轮，支持“把刚才监控群那个 VLM Bug 顺手修了”的零复述体验。

### 5.2 无损 `Soft Rollover`（`internal/engine/super_rollover.go`）
彻底替换旧版 78% 400 字 `PerformSuperHandover`：
1. **双触发阈值**：上下文占比 ≥ `75%` **或** 实际上下文 token ≥ `450,000`（即使底层 1M 模型也在进入 Context Rot 区间前优雅轮换）；冷却时间 10 分钟。
2. **严格空闲屏障（修复旧版并发竞态！）**：
   - 在 `slot.mu` 保护下检查 `!slot.running && !slot.dispatching && len(slot.queue) == 0`，并置位 `slot.rolloverInProgress = true` 阻塞新派发（新到达的请求入队等待轮换结束，不丢失）；
   - 如果此时会话非空闲，直接推迟到下一轮彻底空闲时执行，**绝不半路 `handle.Close()` 打断正在跑的回合**！
3. **原子落盘先于切换**：
   - 装配当前完整 `WorldSnapshot`（来自 `AssembleBrainContext`）+ 提取最近 24h 内干净对话原文（`DialogueHorizon`，上限 16,000 runes，剔除系统注入块防嵌套雪球）；
   - 在 SQLite 事务中写入 `super_rollovers`（含 `PrevNativeSessionID`、`Generation+1`、`ActiveCaseIDs`）；
   - **仅当 SQLite 写入成功**后，才关闭旧 handle、清空 `NativeSessionID`、将新代次 `WorldSnapshot + DialogueHorizon` 设为 `slot.handoff`；若任何持久化步骤失败，原 `NativeSessionID` 完好保留，零数据丢失！
4. **旧 API 兼容**：`/api/v1/super/handover` 与 `axon super handover` 内部无缝委托给 `PerformSuperRollover`，同时向后兼容返回 `SuperHandoverRecord`。

### 5.3 大管家原生世界工具（`cmd/axon/world.go` + `ROUTER.md`）
为大管家新增 `axon world` 控制面命令并写入 `ROUTER.md`：
- `axon world cases [--status active|all] [--query "..."]` — 查看/搜索当前活跃活态势板
- `axon world case <case_id>` — 查看单个 Case 的完整证据事件流、关系图谱与关联会话
- `axon world link <case_id> <target_case_id> --rel <relation> --evidence "..."` — 显式建立并案/风险簇/因果关联
- `axon world resolve <case_id> [--status resolved|archived] [--note "..."]` — 更新或闭环 Case
- `axon world ask <session_id> "<follow-up>"` — 向任意独立工作会话（如话题群 RSI）追加追问或催办

---

## 6. Layer 4：统一 `IngressRouter`、静默决策卡与 `request_id` 绑定

### 6.1 语义化决策卡选项（`Effect: "ack" | "execute"`）
- 在 `internal/core/super.go` 的 `DecisionOption` 增加 `Effect string`（`"ack"` | `"execute"`，空值默认按文本启发式或 `"execute"` 兼容旧卡）：
  - 若 `Effect == "ack"`（或无显式 `Effect` 但标签命中纯归档短语如 `确认知悉并归档` / `已知悉` / `归档` 且无自定义 `customNote`）：
    - 在 SQLite 内**条件原子更新** `decision_cards`（`WHERE id = ? AND state IN ('pending','receded')`，防连点并发竞争）；
    - 向关联 `Case` 追加 `decision_resolved` 事件（若为归档意图则顺手将 Case 置 `resolved`）；
    - **不调用 `SendPromptWithMode` 唤醒主脑**，即时返回成功并刷新飞书/Web 卡片！
  - 若 `Effect == "execute"` 或用户提交了自由文本意见：原子更新后正常唤醒主脑继续执行。
- `cmd/axon/super.go` 的 `axon super reply` 新增 `--ack-opt "确认知悉并归档"`，并在 `ROUTER.md` 明确指引主脑对纯归档按钮使用 `--ack-opt`。

### 6.2 `request_id` 全链路回复绑定（消除 `feishu/presenter.go` FIFO 串台）
- 在 `EventUserMessage` payload 中携带可选 `request_id`；
- `feishu/surface.go` 的 `autoReplyQueue` 与 `pendingQueued` 支持按 `RequestID` 精确命中（无 `RequestID` 时退回原 FIFO，保证老事件兼容）；
- 彻底消除未来优先级调度或多群并发触发同一会话时把 A 群答复发到 B 群的隐患。

### 6.3 统一 `IngressRouter` 与飞书心智收口
在 `internal/engine/ingress_router.go` 提供统一的确定性路由决策（A2 友好，Surface 通过 `IngressController` 窄接口调用）：
1. **修复普通群 `/axon` 卡片误导文案**：`router.go:650` 按目标会话类型渲染——独立群话题写 `"正在拉取群聊上下文并分析..."`，仅真正目标为 `IsSuper` 时写 `"正在拉取群聊上下文并调度中枢主脑..."`。
2. **修复私聊合并转发粘滞劫持**：P2P DM 收到 `merge_forward` 时直接路由给主脑处理，并**仅把该条消息和回复卡片绑定到主脑**（通过 `bindThreadMode` 绑定消息/卡片 ID 以便用户引用追问），**不再调用 `bindDM` 覆盖用户私聊原本的默认会话绑定**！
3. **私聊 & 话题工作台群补齐 `/super [任务]` 指令**：在 `internal/surface/feishu/commands.go` 正式实现 `/super`（及 `/boss` / `/core`）分支——带任务文本时直接发送给主脑并实时流式回卡，不带文本时展示主脑当前 World Overview 与待决卡摘要。

---

## 7. Web 控制台最小闭环增强

在 `web/src/components/` 新增精炼的 **`WorldBoard.tsx`**，挂载到主脑视图（与现有对话 / 任务流并列标签页）：
- 展示当前活跃 **活态势板（Active Cases）**：按状态分组（待你拍板 / 进行中 / 近期闭环），支持关键词搜索与类型筛选（`incident` / `rsi` / `coding` / `group_topic`）；
- 每张 Case 卡片展示：优先级/类型标签、摘要、下一步、**关系徽章**（如 `⚠️ 风险簇` / `🔗 同根因并案` / `↳ 衍生自`）、关联执行会话按钮（点击直达对应话题群/RSI/专家会话）以及一键「标记闭环」按钮。

---

## 8. 并行开发切分与验证门禁

待 Codex 评审本 RFC 并达成一致后，按严格无重叠的文件所有权分两阶段并行推进：

- **Stage 1（基础设施层，主线程一次写完并单测绿灯）**：
  - `internal/core/world.go`、`internal/core/ingress.go`、`internal/core/super.go`
  - `internal/store/world.go`、`internal/store/world_test.go`、`internal/store/sqlite.go`（接入迁移与回填）、`internal/store/super.go`（条件原子更新）
- **Stage 2（4 路子 Agent 并行开发，互不冲突）**：
  - **Worker A（Engine · World Observer & Assembler & Rollover）**：`internal/engine/world_observer.go`、`internal/engine/context_assembler.go`、`internal/engine/super_rollover.go`、`internal/engine/world_test.go`
  - **Worker B（Engine · IngressRouter & Super/Turn Hooks）**：`internal/engine/ingress_router.go`、`internal/engine/super.go`、`internal/engine/turn_pipeline.go`、`internal/engine/super_test.go`
  - **Worker C（Surfaces · HTTP API + CLI + Feishu 清理与 `request_id` 绑定）**：`internal/surface/httpapi/world.go`、`internal/surface/httpapi/server.go`、`cmd/axon/world.go`、`cmd/axon/super.go`、`cmd/axon/main.go`、`internal/surface/feishu/{router,commands,presenter,actions}.go`、`internal/feishubridge/autodispatch.go`
  - **Worker D（Web UI · WorldBoard 活态势板）**：`web/src/api.ts`、`web/src/types.ts`、`web/src/components/WorldBoard.tsx`、`web/src/features/workspace/WorkspaceView.tsx`
- **Stage 3（全量门禁 + Codex 跨引擎 Code Review + RSI 自动发布零中断升级）**：
  - `make verify-local`（A1–A6 架构检查 + `go vet` + `go test -race -count=1 ./...` + `cd web && npm run build`）
  - Codex Read-Only Diff Review（1 轮聚焦 P0/P1，修复接受项后复测）
  - `scripts/rsi_release.sh --summary "..." --install-cli --upgrade --mr-bypass-review` 完成 MR 合入、打 Tag、零中断升级！
