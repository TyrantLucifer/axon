package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/config"
	"github.com/TyrantLucifer/axon/internal/configstore"
	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/store"
)

const (
	// SmartPendingRecedeMaxAge bounds Rule 2 so stale --opt cards older than 5 minutes
	// are never auto-receded by an unquoted plain-text message.
	SmartPendingRecedeMaxAge = 5 * time.Minute

	// SuperHandoverThresholdPct triggers automatic context handover when Super Chat exceeds 78% context.
	SuperHandoverThresholdPct = 78.0
)

func (m *Manager) routerDir() string {
	return filepath.Join(m.dataDir, "router")
}

func normalizeSuperRoutingConfig(cfg core.SuperRoutingConfig) core.SuperRoutingConfig {
	def := core.DefaultSuperRoutingConfig()
	cfg.BrainWorker = strings.ToLower(strings.TrimSpace(cfg.BrainWorker))
	if cfg.BrainWorker == "" {
		cfg.BrainWorker = def.BrainWorker
		if strings.TrimSpace(cfg.BrainModel) == "" {
			cfg.BrainModel = def.BrainModel
		}
		if strings.TrimSpace(cfg.BrainThinking) == "" {
			cfg.BrainThinking = def.BrainThinking
		}
	}
	cfg.BrainModel = strings.TrimSpace(cfg.BrainModel)
	cfg.BrainThinking = strings.TrimSpace(cfg.BrainThinking)
	if cfg.BrainThinking == "" {
		cfg.BrainThinking = "high"
	}
	if cfg.Rules == nil {
		cfg.Rules = def.Rules
	} else {
		clean := make([]core.SuperRoutingRule, 0, len(cfg.Rules))
		for i, r := range cfg.Rules {
			r.ID = strings.TrimSpace(r.ID)
			if r.ID == "" {
				r.ID = fmt.Sprintf("rule_%d", i+1)
			}
			r.Name = strings.TrimSpace(r.Name)
			r.Match = strings.TrimSpace(r.Match)
			r.Worker = strings.ToLower(strings.TrimSpace(r.Worker))
			r.Model = strings.TrimSpace(r.Model)
			r.ThinkingLevel = strings.TrimSpace(r.ThinkingLevel)
			r.PresetID = strings.TrimSpace(r.PresetID)
			if r.Name == "" && r.Match == "" {
				continue
			}
			if r.Worker == "" {
				r.Worker = "codex"
			}
			clean = append(clean, r)
		}
		cfg.Rules = clean
	}
	cfg.CustomPolicy = strings.TrimSpace(cfg.CustomPolicy)
	return cfg
}

// GetSuperRoutingConfig returns the active Axon Core brain & smart routing policy.
func (m *Manager) GetSuperRoutingConfig() core.SuperRoutingConfig {
	m.mu.RLock()
	cfg := m.superRoutingCfg
	m.mu.RUnlock()
	return normalizeSuperRoutingConfig(cfg)
}

// UpdateSuperRoutingConfig persists the smart routing config, refreshes ROUTER.md, and optionally hot-switches Axon Core's engine/model.
func (m *Manager) UpdateSuperRoutingConfig(ctx context.Context, next core.SuperRoutingConfig, applyToBrain bool) (core.SuperRoutingConfig, error) {
	next = normalizeSuperRoutingConfig(next)

	m.mu.Lock()
	m.superRoutingCfg = next
	cfgPath := m.configPath
	_, brainRegistered := m.adapters[next.BrainWorker]
	m.mu.Unlock()

	if cfgPath != "" {
		if err := configstore.Update(cfgPath, func(diskCfg *config.Config) error {
			diskCfg.SuperRouting = next
			return nil
		}); err != nil {
			return next, fmt.Errorf("persist super routing config: %w", err)
		}
	}

	_, _ = m.EnsureRouterManual()

	if applyToBrain && m.store != nil && brainRegistered {
		if sess, err := m.GetOrCreateSuperSession(ctx); err == nil {
			if sess.ActiveWorker.AdapterName != next.BrainWorker {
				_ = m.SwitchWorker(ctx, sess.ID, next.BrainWorker)
			}
			_, _ = m.UpdateSessionWorkerConfig(ctx, sess.ID, next.BrainModel, next.BrainThinking)
		}
	}
	return next, nil
}

// ResetSuperRoutingConfig restores the default SOTA Brain + multi-engine routing matrix.
func (m *Manager) ResetSuperRoutingConfig(ctx context.Context) (core.SuperRoutingConfig, error) {
	return m.UpdateSuperRoutingConfig(ctx, core.DefaultSuperRoutingConfig(), true)
}

// GetRoutingPolicy returns the active compliance-aware routing policy.
func (m *Manager) GetRoutingPolicy() routing.Policy {
	m.mu.RLock()
	p := m.routingPolicy
	m.mu.RUnlock()
	return p.Normalized()
}

// UpdateRoutingPolicy persists the compliance-aware routing policy and refreshes ROUTER.md.
func (m *Manager) UpdateRoutingPolicy(ctx context.Context, next routing.Policy) (routing.Policy, error) {
	next = next.Normalized()

	m.routingPolicyMu.Lock()
	defer m.routingPolicyMu.Unlock()

	m.mu.RLock()
	cfgPath := m.configPath
	m.mu.RUnlock()

	if cfgPath != "" {
		if err := configstore.Update(cfgPath, func(diskCfg *config.Config) error {
			diskCfg.Routing = next
			return nil
		}); err != nil {
			return m.GetRoutingPolicy(), fmt.Errorf("persist routing policy: %w", err)
		}
	}

	m.mu.Lock()
	m.routingPolicy = next
	m.mu.Unlock()

	_, _ = m.EnsureRouterManual()
	return next, nil
}

// EvaluateRouting evaluates the active compliance routing policy for a given request context.
func (m *Manager) EvaluateRouting(ctx context.Context, req routing.EvalRequest) routing.EvalResult {
	if len(req.AvailableEngines) == 0 {
		workers := m.ListWorkers()
		avail := make([]string, 0, len(workers))
		for _, w := range workers {
			avail = append(avail, w.Name)
		}
		req.AvailableEngines = avail
	}
	if req.ProjectID != "" && m.store != nil {
		if proj, err := m.store.GetProject(ctx, req.ProjectID); err == nil {
			if req.ProjectZone == "" {
				req.ProjectZone = proj.Zone
			}
		}
	}
	return routing.Evaluate(m.GetRoutingPolicy(), req)
}

// RunningSessionCount returns the number of currently active running sessions.
func (m *Manager) RunningSessionCount() int {
	return m.countRunningSessions()
}

func (m *Manager) renderRoutingPolicyMarkdown() string {
	cfg := m.GetSuperRoutingConfig()
	var b strings.Builder
	b.WriteString("## 智能引擎路由策略（必须严格遵循）\n")
	b.WriteString("派发子任务时，请根据任务性质匹配以下路由策略，并在 `axon super spawn` 中显式带上 `--worker`、`--model`（如规则指定）以及 `--reason`（一句话说明选型理由）；若命中绑定预设则同时带上 `--preset`：\n\n")
	b.WriteString("| 场景 | 适用特征 | 目标引擎 | 推荐模型 | 思考强度 | 绑定预设 |\n")
	b.WriteString("| :--- | :--- | :--- | :--- | :--- | :--- |\n")
	activeCount := 0
	for _, r := range cfg.Rules {
		if !r.Enabled {
			continue
		}
		activeCount++
		modelCol := r.Model
		if modelCol == "" {
			modelCol = "引擎默认"
		}
		thinkCol := r.ThinkingLevel
		if thinkCol == "" {
			thinkCol = "默认"
		}
		presetCol := "-"
		if r.PresetID != "" {
			presetCol = "`" + r.PresetID + "`"
		}
		fmt.Fprintf(&b, "| %s | %s | `%s` | `%s` | `%s` | %s |\n",
			r.Name, r.Match, r.Worker, modelCol, thinkCol, presetCol)
	}
	if activeCount == 0 {
		b.WriteString("| 默认 | 通用任务 | `codex` | `引擎默认` | `high` | - |\n")
	}
	if cfg.CustomPolicy != "" {
		b.WriteString("\n**用户自定义路由偏好**：\n")
		b.WriteString(cfg.CustomPolicy)
		b.WriteString("\n")
	}
	if complianceSection := routing.RenderPromptSection(m.GetRoutingPolicy()); strings.TrimSpace(complianceSection) != "" {
		b.WriteString("\n")
		b.WriteString(complianceSection)
	}
	return b.String()
}

// EnsureRouterManual maintains ~/.axon/router/ROUTER.md and relative AGENTS.md / CLAUDE.md symlinks
// so any underlying CLI worker (Pi / Codex / Gemini / Claude) acting as Super Router receives clear rules.
func (m *Manager) EnsureRouterManual() (string, error) {
	dir := m.routerDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	routingSection := m.renderRoutingPolicyMarkdown()
	content := strings.TrimSpace(`# Axon Core 中枢主脑规范手册（ROUTER.md）

你是用户的 **Axon Core 中枢主脑**（SuperAgent All-in-One 指挥中枢）。你与用户共享这条置顶主通道，负责统一拆解目标、按智能路由策略并发调度最合适的引擎与专家编队、收敛多路执行结果，并在关键分叉处以结构化决策卡交付人机协同。

## 核心工作原则
1. **重活委派，轻活直答**：
   - 简单问答、群聊总结、状态汇总直接简洁作答（控制在 5 行内）。
   - 每次派发使用唯一的 --request-id（如 UUID），仅在重试同一请求时复用。deferred 表示已受理，升级后会自动执行，请结束本轮等待回调，无需再次派发。
   - 涉及代码审查、多文件修改、线上根因排障、架构调研、跨机器执行等耗时任务，**不要自己埋头苦干堵住主通道**，直接调用 Bash 执行 `+"`axon super spawn`"+` 并发委派给对应引擎/专家（可一次并发派发多个！）。
2. **用 `+"`axon super`"+` 控制面命令调度舰队**（环境变量 `+"`AXON_ADDR`"+` 和 `+"`AXON_SESSION_ID`"+` 已自动注入，无需手填）：
   - **并发派发专家（支持精确指定引擎、模型、思考强度与路由理由）**：
     `+"```bash"+`
     axon super spawn --preset triage --worker codex --model gpt-5.4 --thinking high --reason "线上故障需深挖代码级根因" "排查 order-service 任务 1000990 OOM 根因"
     axon super spawn --preset review --worker codex --model gpt-5.4 --reason "代码与性能退化严格审查" "审查 PR #55 的性能退化与边界条件"
     axon super spawn --preset arch --worker gemini --model gemini-2.5-pro --dir ~/projects/foo --reason "长上下文跨模块架构推演" "输出模块重构技术方案"
     axon super spawn --worker codex --node <remote_node_id> --dir /path --reason "远端节点运行回归单测" "在远端节点运行测试"
     `+"```"+`
   - **查看全局实时态势**（所有活跃专家、待决事项、在线算力节点）：
     `+"```bash"+`
     axon super status
     `+"```"+`
   - **向运行中的子会话追加指令**：
     `+"```bash"+`
     axon super send <child_session_id> "请补充检查并发锁和回归单测"
     `+"```"+`
   - **发出方案决策卡（强烈推荐！）**：当有 2~3 个明确方案需要用户决策时，执行（纯确认归档按钮请使用 `+"`--ack-opt`"+`，用户点击后仅静默归档不重复唤醒主脑；需主脑继续执行的动作使用 `+"`--opt`"+`）：
     `+"```bash"+`
     axon super reply --title "order-service 1000990 处置方案" \
       --opt "调大内存至 32G 重跑" \
       --opt "先合入修复补丁再跑" \
       --ack-opt "确认知悉并归档" \
       "根因已确认：executor shuffle OOM 导致合并阶段读不到索引文件。\n影响范围仅限当前单据，重跑幂等安全。\n建议优先选方案 1 立刻恢复产出。"
     `+"```"+`
   - **发出必确清单卡（不会因后续普通对话自动收敛）**：
     `+"```bash"+`
     axon super reply --check --title "上线前最终确认" "已验证单测与灰度，确认是否现在合入 main 并重启线上服务？"
     `+"```"+`
3. **用 `+"`axon world`"+` 操控统一活态势板（Canonical World Model）**：
   - 查看或搜索活跃事项（含话题群 RSI、业务编码、普通群 /axon、线上告警）：
     `+"```bash"+`
     axon world cases --status active
     axon world cases --query "VLM OOM"
     `+"```"+`
   - 查看单个 Case 的完整证据事件流、关系图谱与关联执行会话：
     `+"```bash"+`
     axon world case <case_id>
     `+"```"+`
   - 显式建立并案 / 风险簇 / 衍生关联（`+"`same_incident` | `same_root_cause` | `risk_cluster` | `follow_up_of` | `blocks` | `related`"+`）：
     `+"```bash"+`
     axon world link <case_id> <target_case_id> --rel risk_cluster --evidence "同一资源组连续 3 次 OOM"
     `+"```"+`
   - 更新或闭环 Case：
     `+"```bash"+`
     axon world resolve <case_id> --status resolved --note "已合入修复补丁并验证恢复"
     `+"```"+`
   - 向任意独立工作会话（如话题群 RSI / 仓库开发会话）追加追问或催办：
     `+"```bash"+`
     axon world ask <session_id> "请同步一下最新修复进度和单测结果"
     `+"```"+`
4. **汇报风格、独立思考与合理使用决策卡**：
   - **面对批量报警先思考判断**：收到多条报警时，先结合近期已定界结论和报错特征做独立判断——同根因合为 1 组只派 1 个专家查、异根因拆开并发查、与近期已定界结论一致的复发直接并案免重查。
   - **严禁抢跑发决策卡**：当你刚用 `+"`axon super spawn`"+` 派出后台专家后，**绝对不要在专家还没返回结果前就调用 `+"`axon super reply`"+` 发出半成品决策卡**！只需一句简短确认，等系统自动汇聚回调给你。
   - **仅在真需拍板或高风险确认时发决策卡**：当存在 2~3 个互斥方案需用户抉择，或执行写操作/发布/外发前需用户确认时，调用 `+"`axon super reply --title \"...\" --opt \"方案1\" --opt \"方案2\" --ack-opt \"确认知悉并归档\" \"<核心结论>\"`"+`；**如果只是普通问答、常规总结、已自动恢复的告警或单一明确结论交付，直接用清晰的普通文本回复结论即可，不必为了走流程强行弹 `+"`--ack-opt`"+` 卡片**。
   - 发出 `+"`axon super reply`"+` 决策卡后，普通文本回复只需一句极简提示（或直接结束），避免重复刷屏。

`+routingSection) + "\n"

	masterPath := filepath.Join(dir, "ROUTER.md")
	if cur, err := os.ReadFile(masterPath); err != nil || string(cur) != content {
		if err := os.WriteFile(masterPath, []byte(content), 0o644); err != nil {
			return "", err
		}
	}
	for _, alias := range []string{"AGENTS.md", "CLAUDE.md"} {
		linkPath := filepath.Join(dir, alias)
		if target, err := os.Readlink(linkPath); err == nil && target == "ROUTER.md" {
			continue
		}
		_ = os.Remove(linkPath)
		_ = os.Symlink("ROUTER.md", linkPath)
	}
	return dir, nil
}

// SetLocalServerAddr stores the local HTTP listen base URL (e.g. "http://127.0.0.1:7788")
// so the Super Router's Bash environment always receives an accurate AXON_ADDR.
func (m *Manager) SetLocalServerAddr(addr string) {
	m.mu.Lock()
	m.localServerAddr = strings.TrimRight(strings.TrimSpace(addr), "/")
	m.mu.Unlock()
}

func (m *Manager) LocalServerAddr() string {
	m.mu.RLock()
	addr := m.localServerAddr
	m.mu.RUnlock()
	if addr == "" {
		return "http://127.0.0.1:7788"
	}
	return addr
}

// GetOrCreateSuperSession returns the persistent Super Chat Chief-of-Staff session for the default zone.
func (m *Manager) GetOrCreateSuperSession(ctx context.Context) (core.Session, error) {
	return m.GetOrCreateSuperSessionForZone(ctx, m.defaultZone)
}

// GetOrCreateSuperSessionForZone returns the zone-partitioned SuperBrain session, physically
// separating corp and personal NativeSessionIDs, rollovers, and world views (P0-1).
func (m *Manager) GetOrCreateSuperSessionForZone(ctx context.Context, zone string) (core.Session, error) {
	if m.store == nil {
		return core.Session{}, fmt.Errorf("store not initialized")
	}
	normZone := core.NormalizeWorldZone(zone)
	m.superInitMu.Lock()
	defer m.superInitMu.Unlock()

	if existing, err := m.store.FindSuperSessionByZone(ctx, normZone); err == nil {
		dirty := false
		if existing.Title == "总控参谋 · Super Chat" {
			existing.Title = "中枢主脑 · Axon Core"
			dirty = true
		}
		if core.NormalizeWorldZone(existing.Zone) != normZone || strings.TrimSpace(existing.Zone) == "" || strings.EqualFold(strings.TrimSpace(existing.Zone), "default") {
			existing.Zone = normZone
			dirty = true
		}
		if dirty {
			_ = m.store.UpdateSession(ctx, existing)
		}
		return existing, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return core.Session{}, err
	}

	rDir, _ := m.EnsureRouterManual()
	routingCfg := m.GetSuperRoutingConfig()
	brainWorker := ""
	brainModel := ""
	brainThinking := ""
	m.mu.RLock()
	if _, ok := m.adapters[routingCfg.BrainWorker]; ok {
		brainWorker = routingCfg.BrainWorker
		brainModel = routingCfg.BrainModel
		brainThinking = routingCfg.BrainThinking
	}
	m.mu.RUnlock()

	title := "中枢主脑 · Axon Core"
	if normZone == core.WorldZonePersonal {
		title = "中枢主脑 · Axon Core (Personal)"
	}

	sess, err := m.CreateSessionWithOptions(ctx, core.CreateSessionOptions{
		Title:         title,
		WorkerName:    brainWorker,
		Model:         brainModel,
		ThinkingLevel: brainThinking,
		Zone:          normZone,
	})
	if err != nil {
		return core.Session{}, err
	}
	sess.IsSuper = true
	sess.TitleLocked = true
	sess.Zone = normZone
	if rDir != "" {
		sess.WorktreePath = rDir
	}
	if err := m.store.UpdateSession(ctx, sess); err != nil {
		return core.Session{}, err
	}
	return sess, nil
}

func (m *Manager) buildSuperRouterContext(ctx context.Context) string {
	return m.buildSuperRouterContextForSession(ctx, core.Session{Zone: core.WorldZoneCorp})
}

func (m *Manager) buildSuperRouterContextForSession(ctx context.Context, sess core.Session) string {
	zone := core.NormalizeWorldZone(sess.Zone)
	var b strings.Builder
	b.WriteString("[Axon Core 中枢主脑已就绪]\n")
	b.WriteString("请遵循当前目录 ROUTER.md 规范：轻活直答，重活按下方智能路由策略并发调用 `axon super spawn --worker ... --model ... --reason \"...\"` 委派最合适的引擎与专家，待全部并行结果汇聚后再调用 `axon super reply --opt \"...\" --ack-opt \"确认知悉并归档\"` 发出决策卡；可通过 `axon world cases/case/link/resolve/ask` 检索与协同全局事项。\n\n")
	b.WriteString(m.renderRoutingPolicyMarkdown())

	if presets, err := m.ListAgentPresets(); err == nil && len(presets) > 0 {
		b.WriteString("\n可用专家预设（`--preset <id>`）：\n")
		for _, p := range presets {
			aliases := ""
			if len(p.Aliases) > 0 {
				aliases = " / @" + strings.Join(p.Aliases, ", @")
			}
			fmt.Fprintf(&b, "- `%s`%s：%s %s（引擎 %s，权限 %s）— %s\n",
				p.ID, aliases, p.Avatar, p.Name, p.Worker, p.PermissionMode, p.Description)
		}
	}
	if nodes, err := m.ListNodes(ctx); err == nil && len(nodes) > 0 {
		b.WriteString("\n当前计算节点（`--node <id>`）：\n")
		for _, n := range nodes {
			if n.Status == "online" {
				fmt.Fprintf(&b, "- `%s`（%s · %s/%s · workers=%s）\n", n.ID, n.Name, n.OS, n.Arch, strings.Join(n.Workers, ","))
			}
		}
	}

	// Inject zone-partitioned Live World View (replaces the removed unscoped super_handover_latest vault bypass).
	if worldView, _, err := m.AssembleBrainWorldView(ctx, zone, sess.ActiveWorker.AdapterName); err == nil && strings.TrimSpace(worldView) != "" {
		b.WriteString("\n")
		b.WriteString(strings.TrimSpace(worldView))
		b.WriteString("\n")
	}

	// Inject latest same-session, same-zone lossless rollover dialogue horizon if present.
	if m.store != nil && strings.TrimSpace(sess.ID) != "" {
		if snap, err := m.store.GetLatestSuperRollover(ctx, sess.ID); err == nil {
			if core.NormalizeWorldZone(snap.Zone) == zone && strings.TrimSpace(snap.DialogueHorizon) != "" {
				fmt.Fprintf(&b, "\n【最近一次无损轮换对话视界（Gen %d，请无缝延续）】\n", snap.Generation)
				b.WriteString(strings.TrimSpace(snap.DialogueHorizon))
				b.WriteString("\n")
			}
		}
	}

	return strings.TrimSpace(b.String())
}

func (m *Manager) superRouterExtraEnv(sessionID string) []string {
	home, _ := os.UserHomeDir()
	curPath := os.Getenv("PATH")
	extraBin := filepath.Join(home, ".local", "bin")
	if home != "" && !strings.Contains(curPath, extraBin) {
		curPath = extraBin + string(os.PathListSeparator) + curPath
	}
	return []string{
		"AXON_ADDR=" + m.LocalServerAddr(),
		"AXON_SESSION_ID=" + sessionID,
		"AXON_ROLE=super_router",
		"PATH=" + curPath,
	}
}

// GetSuperOverview returns the full Super Chat state including pending decision cards,
// active delegations, recent handovers, and current context window utilization.
func (m *Manager) GetSuperOverview(ctx context.Context) (core.SuperOverview, error) {
	sess, err := m.GetOrCreateSuperSession(ctx)
	if err != nil {
		return core.SuperOverview{}, err
	}
	pending, _ := m.store.ListDecisionCards(ctx, sess.ID, true, 30)
	if pending == nil {
		pending = []core.DecisionCard{}
	}
	activeDlgs := m.ListActiveDelegations(ctx)
	if activeDlgs == nil {
		activeDlgs = []core.DelegationTask{}
	}
	handovers, _ := m.store.ListHandoverRecords(ctx, sess.ID, 6)
	ctxPct := m.estimateSessionContextPercent(ctx, sess.ID)

	return core.SuperOverview{
		Session:              sess,
		PendingDecisions:     pending,
		ActiveDelegations:    activeDlgs,
		RecentHandovers:      handovers,
		ContextPercent:       ctxPct,
		HandoverThresholdPct: SuperHandoverThresholdPct,
	}, nil
}

func (m *Manager) estimateSessionContextPercent(ctx context.Context, sessionID string) float64 {
	if m.store == nil {
		return 0
	}
	// Only consider usage records produced AFTER the latest handover or rollover (either resets native session to 0%).
	var cutoff time.Time
	if recs, err := m.store.ListHandoverRecords(ctx, sessionID, 1); err == nil && len(recs) > 0 {
		cutoff = recs[0].CreatedAt
	}
	if snap, err := m.store.GetLatestSuperRollover(ctx, sessionID); err == nil && snap.CreatedAt.After(cutoff) {
		cutoff = snap.CreatedAt
	}
	recs, err := m.store.ListUsageRecordsForSession(ctx, sessionID, "")
	if err != nil || len(recs) == 0 {
		return 0
	}
	for i := len(recs) - 1; i >= 0; i-- {
		r := recs[i]
		if !cutoff.IsZero() && !r.RecordedAt.After(cutoff) {
			break
		}
		if r.ContextWindow <= 0 {
			continue
		}
		used := r.ContextTokens
		// Adapters like gemini/codex report per-turn input/cache tokens while leaving ContextTokens=0.
		if used <= 0 {
			used = r.UncachedInput + r.CacheRead + r.CacheWrite
		}
		if used <= 0 {
			continue
		}
		pct := float64(used) * 100.0 / float64(r.ContextWindow)
		if pct > 100 {
			pct = 100
		}
		return pct
	}
	return 0
}

// CreateDecisionCard persists a new structured decision/check card and publishes it onto the session timeline.
func (m *Manager) CreateDecisionCard(ctx context.Context, card core.DecisionCard) (core.DecisionCard, error) {
	if m.store == nil {
		return core.DecisionCard{}, fmt.Errorf("store not initialized")
	}
	if strings.TrimSpace(card.SessionID) == "" {
		superSess, err := m.GetOrCreateSuperSession(ctx)
		if err != nil {
			return core.DecisionCard{}, err
		}
		card.SessionID = superSess.ID
	}
	card.Summary = strings.TrimSpace(card.Summary)
	if card.Summary == "" {
		return core.DecisionCard{}, fmt.Errorf("decision summary is required")
	}
	if card.ID == "" {
		card.ID = newPrefixedID("dec")
	}
	if card.Kind != core.DecisionKindCheck {
		card.Kind = core.DecisionKindOpt
	}
	card.State = core.DecisionStatePending
	if card.CreatedAt.IsZero() {
		card.CreatedAt = time.Now().UTC()
	}
	for i := range card.Options {
		if card.Options[i].Key == "" {
			card.Options[i].Key = fmt.Sprintf("opt_%d", i+1)
		}
		if i == 0 && card.Options[i].Style == "" {
			card.Options[i].Style = "primary"
		}
	}

	var (
		sourceZone = core.WorldZoneCorp
		caseID     = strings.TrimSpace(card.CaseID)
	)
	if sess, sErr := m.store.GetSession(ctx, card.SessionID); sErr == nil {
		sourceZone = core.NormalizeWorldZone(sess.Zone)
	}
	if caseID != "" {
		c, cErr := m.store.GetCase(ctx, caseID)
		if cErr != nil {
			return core.DecisionCard{}, fmt.Errorf("invalid case_id %q: %w", caseID, cErr)
		}
		if c.Zone != sourceZone {
			return core.DecisionCard{}, fmt.Errorf("cross-zone decision card forbidden (session zone=%s, case zone=%s)", sourceZone, c.Zone)
		}
		if c.Audience != core.WorldAudiencePrivate {
			return core.DecisionCard{}, fmt.Errorf("decision card cannot target public_group case %q", caseID)
		}
		card.CaseID = c.ID
	}

	slot, err := m.getOrCreateSlot(card.SessionID)
	if err != nil {
		return core.DecisionCard{}, err
	}
	payload, _ := json.Marshal(card)
	ev, err := m.appendAndPublish(slot, core.CanonicalEvent{
		SessionID:     card.SessionID,
		Type:          core.EventDecisionCard,
		Worker:        card.SourceWorker,
		SourceSurface: "super_router",
		Timestamp:     card.CreatedAt,
		Payload:       payload,
	})
	if err != nil {
		return core.DecisionCard{}, err
	}
	card.EventSeq = ev.Seq
	if err := m.store.CreateDecisionCard(ctx, card); err != nil {
		return core.DecisionCard{}, err
	}
	if caseID != "" {
		sigPayload, _ := json.Marshal(map[string]any{
			"case_id": caseID,
			"card_id": card.ID,
			"title":   card.Title,
			"summary": truncateRunes(card.Summary, 300),
		})
		m.NotifyWorldSignal(ctx, core.WorldPendingEvent{
			DedupeKey:   "decision_created:" + card.ID,
			Zone:        sourceZone,
			Audience:    core.WorldAudiencePrivate,
			SessionID:   card.SessionID,
			Source:      "decision_card",
			Kind:        "decision_created",
			PayloadJSON: string(sigPayload),
			CreatedAt:   card.CreatedAt,
		})
	}
	return card, nil
}

func (m *Manager) ListSessionDecisions(ctx context.Context, sessionID string, onlyPending bool) ([]core.DecisionCard, error) {
	items, err := m.store.ListDecisionCards(ctx, sessionID, onlyPending, 50)
	if err != nil {
		return nil, err
	}
	if items == nil {
		return []core.DecisionCard{}, nil
	}
	return items, nil
}

func (m *Manager) ListAllPendingDecisions(ctx context.Context) []core.DecisionCard {
	if m.store == nil {
		return nil
	}
	items, err := m.store.ListAllPendingDecisions(ctx, 12)
	if err != nil {
		return nil
	}
	return items
}

func (m *Manager) emitDecisionUpdate(card core.DecisionCard) {
	slot, err := m.getOrCreateSlot(card.SessionID)
	if err != nil {
		return
	}
	payload, _ := json.Marshal(card)
	_, _ = m.appendAndPublish(slot, core.CanonicalEvent{
		SessionID:     card.SessionID,
		Type:          core.EventDecisionUpdated,
		SourceSurface: "super",
		Timestamp:     time.Now().UTC(),
		Payload:       payload,
	})
}

// PickDecisionCard atomically resolves a pending OR receded decision card when the user clicks an option button
// (or submits a custom confirmation). Options with Effect=="ack" (and empty customNote) settle silently without
// waking the SuperBrain LLM; actionable choices or custom notes wake the router and surface any send error.
func (m *Manager) PickDecisionCard(ctx context.Context, cardID, optionLabel, customNote, surfaceName string, notifyRouter bool) (core.DecisionCard, error) {
	card, err := m.store.GetDecisionCard(ctx, cardID)
	if err != nil {
		return core.DecisionCard{}, err
	}
	now := time.Now().UTC()
	optionLabel = strings.TrimSpace(optionLabel)
	customNote = strings.TrimSpace(customNote)
	if optionLabel == "" && customNote == "" {
		if card.Kind == core.DecisionKindCheck {
			optionLabel = "已确认"
		} else {
			return core.DecisionCard{}, fmt.Errorf("option or note is required")
		}
	}

	var matchedOpt *core.DecisionOption
	if optionLabel != "" {
		for i := range card.Options {
			opt := card.Options[i]
			if strings.EqualFold(strings.TrimSpace(opt.Key), optionLabel) ||
				strings.EqualFold(strings.TrimSpace(opt.Label), optionLabel) {
				oCopy := opt
				matchedOpt = &oCopy
				if strings.TrimSpace(opt.Label) != "" {
					optionLabel = strings.TrimSpace(opt.Label)
				}
				break
			}
		}
	}

	// Free-text customNote ALWAYS takes precedence as an actionable execute intent.
	effect := core.DecisionEffectExecute
	if customNote == "" {
		if matchedOpt != nil {
			effect = core.ResolveDecisionOptionEffect(*matchedOpt)
		} else if optionLabel != "" {
			effect = core.ResolveDecisionOptionEffect(core.DecisionOption{Label: optionLabel})
		}
	}

	if optionLabel != "" {
		card.State = core.DecisionStatePicked
		card.PickedOption = optionLabel
		card.PickedNote = customNote
	} else {
		card.State = core.DecisionStateCustom
		card.PickedNote = customNote
	}
	card.ResolvedAt = &now

	won, err := m.store.UpdateDecisionCardIfState(ctx, card, []string{core.DecisionStatePending, core.DecisionStateReceded})
	if err != nil {
		return core.DecisionCard{}, err
	}
	if !won {
		cur, gErr := m.store.GetDecisionCard(ctx, cardID)
		if gErr != nil {
			return core.DecisionCard{}, gErr
		}
		return cur, nil
	}

	m.emitDecisionUpdate(card)

	caseID := strings.TrimSpace(card.CaseID)
	if effect == core.DecisionEffectAck && customNote == "" {
		if caseID != "" {
			fact := fmt.Sprintf("决策卡「%s」静默确认归档：%s", card.Title, card.PickedOption)
			_, _ = m.store.AppendCaseEvent(ctx, core.CaseEvent{
				CaseID:     caseID,
				SessionID:  card.SessionID,
				DedupeKey:  "decision_resolved:" + card.ID,
				Source:     "decision_card",
				Kind:       "decision_resolved",
				Fact:       fact,
				OccurredAt: now,
			})
			if cnt, cErr := m.store.CountPendingDecisionsForCase(ctx, caseID); cErr == nil && cnt == 0 {
				for attempt := 0; attempt < 3; attempt++ {
					c, gErr := m.store.GetCase(ctx, caseID)
					if gErr != nil || !c.Status.IsActive() {
						break
					}
					c.Status = core.CaseStatusResolved
					c.ResolvedAt = &now
					c.LastEventAt = now
					if _, uErr := m.store.UpdateCase(ctx, c); uErr == nil {
						break
					} else if !errors.Is(uErr, store.ErrVersionConflict) {
						break
					}
				}
			}
			if m.bus != nil {
				m.bus.Publish(core.CanonicalEvent{
					SessionID:     card.SessionID,
					Type:          core.EventWorldUpdated,
					SourceSurface: "super",
					Timestamp:     now,
				})
			}
		}
		return card, nil
	}

	// Actionable execute choice (or customNote override): notify world signal and wake router when requested.
	zone := core.WorldZoneCorp
	audience := core.WorldAudiencePrivate
	sourceChatID := ""
	if caseID != "" {
		if c, cErr := m.store.GetCase(ctx, caseID); cErr == nil {
			zone = c.Zone
			audience = c.Audience
			sourceChatID = c.SourceChatID
		}
	} else if sess, sErr := m.store.GetSession(ctx, card.SessionID); sErr == nil {
		zone = core.NormalizeWorldZone(sess.Zone)
	}
	sigPayload, _ := json.Marshal(map[string]any{
		"case_id":       caseID,
		"card_id":       card.ID,
		"title":         card.Title,
		"picked_option": card.PickedOption,
		"picked_note":   card.PickedNote,
		"effect":        effect,
	})
	m.NotifyWorldSignal(ctx, core.WorldPendingEvent{
		DedupeKey:    "decision_resolved:" + card.ID,
		Zone:         zone,
		Audience:     audience,
		SourceChatID: sourceChatID,
		SessionID:    card.SessionID,
		Source:       "decision_card",
		Kind:         "decision_resolved",
		PayloadJSON:  string(sigPayload),
		CreatedAt:    now,
	})

	if notifyRouter {
		if surfaceName == "" {
			surfaceName = "web"
		}
		var replyText string
		titleTag := card.Title
		if titleTag == "" {
			titleTag = truncateRunes(card.Summary, 28)
		}
		if card.PickedOption != "" && card.PickedNote != "" {
			replyText = fmt.Sprintf("针对决策「%s」，我选择：**%s**。补充说明：%s", titleTag, card.PickedOption, card.PickedNote)
		} else if card.PickedOption != "" {
			replyText = fmt.Sprintf("针对决策「%s」，我确认选择：**%s**，请按此执行。", titleTag, card.PickedOption)
		} else {
			replyText = fmt.Sprintf("针对决策「%s」，我的处理意见：%s", titleTag, card.PickedNote)
		}
		replyText += "\n\n[执行交付要求] 若该决策需派发后台专家，请用 `axon super spawn` 委派并等待汇聚回调后再发卡；若由你直接完成交付（如拟定文案、整理最终结论总结、执行轻量动作），完成后请务必调用一次 `axon super reply --title \"...\" --ack-opt \"确认知悉并归档\" \"<完整交付内容/结论>\"` 弹出最终结论交付卡（若仍有后续分支可附加 `--opt`），不要只回复普通文本就结束。"
		promptCtx := ctx
		if core.PromptRequestIDFromContext(promptCtx) == "" {
			promptCtx = core.WithPromptRequestID(promptCtx, "dec_pick:"+card.ID)
		}
		if _, err := m.SendPromptWithMode(promptCtx, card.SessionID, surfaceName, replyText, "auto"); err != nil {
			return card, fmt.Errorf("notify router for decision %s: %w", card.ID, err)
		}
	}
	return card, nil
}

// DismissDecisionCard atomically marks a single pending or receded decision card as dismissed.
func (m *Manager) DismissDecisionCard(ctx context.Context, cardID string) (core.DecisionCard, error) {
	card, err := m.store.GetDecisionCard(ctx, cardID)
	if err != nil {
		return core.DecisionCard{}, err
	}
	now := time.Now().UTC()
	card.State = core.DecisionStateDismissed
	card.ResolvedAt = &now
	won, err := m.store.UpdateDecisionCardIfState(ctx, card, []string{core.DecisionStatePending, core.DecisionStateReceded})
	if err != nil {
		return core.DecisionCard{}, err
	}
	if !won {
		cur, gErr := m.store.GetDecisionCard(ctx, cardID)
		if gErr != nil {
			return core.DecisionCard{}, gErr
		}
		return cur, nil
	}
	m.emitDecisionUpdate(card)
	m.reconcileCaseAfterDecisionChange(ctx, card, "dismissed")
	return card, nil
}

// reconcileCaseAfterDecisionChange exits waiting_user on the linked Case whenever no pending
// decision cards remain on that Case (covering Dismiss, Recede, and quoted custom replies).
func (m *Manager) reconcileCaseAfterDecisionChange(ctx context.Context, card core.DecisionCard, reason string) {
	caseID := strings.TrimSpace(card.CaseID)
	if m.store == nil || caseID == "" {
		return
	}
	cnt, err := m.store.CountPendingDecisionsForCase(ctx, caseID)
	if err != nil || cnt > 0 {
		return
	}
	now := time.Now().UTC()
	for attempt := 0; attempt < 3; attempt++ {
		c, gErr := m.store.GetCase(ctx, caseID)
		if gErr != nil || c.Status != core.CaseStatusWaitingUser {
			return
		}
		c.Status = core.CaseStatusOpen
		c.LastEventAt = now
		if _, uErr := m.store.UpdateCase(ctx, c); uErr == nil {
			m.publishWorldUpdated(c.Zone, c.ID, "decision_"+reason)
			return
		} else if !errors.Is(uErr, store.ErrVersionConflict) {
			return
		}
	}
}

// DismissAllPendingDecisions implements Smart Pending Rule 3:
// atomically and idempotently clears all pending decision cards in a session and broadcasts updates.
func (m *Manager) DismissAllPendingDecisions(ctx context.Context, sessionID string) (int, error) {
	pending, err := m.store.ListDecisionCards(ctx, sessionID, true, 100)
	if err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	count := 0
	seenCases := make(map[string]bool)
	for _, c := range pending {
		c.State = core.DecisionStateDismissed
		c.ResolvedAt = &now
		if won, uErr := m.store.UpdateDecisionCardIfState(ctx, c, []string{core.DecisionStatePending}); uErr == nil && won {
			m.emitDecisionUpdate(c)
			count++
			if cid := strings.TrimSpace(c.CaseID); cid != "" && !seenCases[cid] {
				seenCases[cid] = true
				m.reconcileCaseAfterDecisionChange(ctx, c, "dismissed_all")
			}
		}
	}
	return count, nil
}

// ApplySmartPendingOnUserPrompt implements Collie's exact Smart Pending rules when a user sends text:
//
// Rule 1: If quoteCardID is explicitly referenced, immediately resolve that --opt or --check card (state = "custom").
// Rule 2: If unquoted, inspect ONLY the immediately preceding conversational event (ignoring system notices & tool calls);
//
//	if it is a pending --opt card (NEVER --check!) sent within SmartPendingRecedeMaxAge (5m),
//	transition ONLY that single card to state = "receded" (cleared from pending count, softly dimmed, STILL clickable!).
//	Older cards, --check items, and earlier concurrent cards are NEVER touched.
func (m *Manager) ApplySmartPendingOnUserPrompt(ctx context.Context, sessionID, quoteCardID, text string, now time.Time) (*core.DecisionCard, error) {
	if m.store == nil || sessionID == "" {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	// Rule 1: Explicit quoted reply closes the referenced card immediately (works for both --opt and --check).
	if strings.TrimSpace(quoteCardID) != "" {
		card, err := m.store.GetDecisionCard(ctx, strings.TrimSpace(quoteCardID))
		if err != nil {
			return nil, err
		}
		if card.SessionID == sessionID && (card.State == core.DecisionStatePending || card.State == core.DecisionStateReceded) {
			card.State = core.DecisionStateCustom
			card.PickedNote = truncateRunes(strings.TrimSpace(text), 240)
			card.ResolvedAt = &now
			won, err := m.store.UpdateDecisionCardIfState(ctx, card, []string{core.DecisionStatePending, core.DecisionStateReceded})
			if err != nil {
				return nil, err
			}
			if won {
				m.emitDecisionUpdate(card)
				m.reconcileCaseAfterDecisionChange(ctx, card, "custom")
			} else if cur, gErr := m.store.GetDecisionCard(ctx, card.ID); gErr == nil {
				card = cur
			}
		}
		return &card, nil
	}

	// Rule 2: Unquoted direct reply checks ONLY the immediately preceding conversational message.
	events, err := m.ReplayEvents(ctx, sessionID, 0)
	if err != nil || len(events) == 0 {
		return nil, nil
	}
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		switch ev.Type {
		case core.EventDecisionCard:
			var payloadCard core.DecisionCard
			if json.Unmarshal(ev.Payload, &payloadCard) != nil || payloadCard.ID == "" {
				return nil, nil
			}
			card, err := m.store.GetDecisionCard(ctx, payloadCard.ID)
			if err != nil {
				return nil, nil
			}
			// Must be pending, kind == "opt" (NEVER "check"), and within 5 minutes!
			if card.State != core.DecisionStatePending || card.Kind != core.DecisionKindOpt {
				return nil, nil
			}
			if now.Sub(card.CreatedAt) > SmartPendingRecedeMaxAge {
				return nil, nil
			}
			card.State = core.DecisionStateReceded
			won, err := m.store.UpdateDecisionCardIfState(ctx, card, []string{core.DecisionStatePending})
			if err != nil {
				return nil, err
			}
			if !won {
				return nil, nil
			}
			m.emitDecisionUpdate(card)
			m.reconcileCaseAfterDecisionChange(ctx, card, "receded")
			return &card, nil

		case core.EventUserMessage, core.EventWorkerDelta:
			// The immediately preceding conversational message was normal user/assistant text, not a decision card.
			return nil, nil

		default:
			// Skip system notices, tool calls, usage, decision.updated, etc.
			continue
		}
	}
	return nil, nil
}

// SendPromptWithQuote runs Smart Pending resolution (Rule 1 or Rule 2) before dispatching the user prompt.
func (m *Manager) SendPromptWithQuote(ctx context.Context, sessionID, surfaceName, text, mode, quoteCardID string, attachments []core.Attachment) (bool, error) {
	if m.isDraining() {
		return m.deferPromptDuringDrain(ctx, sessionID, surfaceName, text, mode, true, quoteCardID, attachments)
	}
	resolvedCard, _ := m.ApplySmartPendingOnUserPrompt(ctx, sessionID, quoteCardID, text, time.Now().UTC())
	finalText := text
	if strings.TrimSpace(quoteCardID) != "" && resolvedCard != nil {
		titleTag := resolvedCard.Title
		if titleTag == "" {
			titleTag = truncateRunes(resolvedCard.Summary, 32)
		}
		finalText = fmt.Sprintf("[引用回复决策卡「%s」] %s", titleTag, strings.TrimSpace(text))
	}
	return m.SendPromptWithAttachments(ctx, sessionID, surfaceName, finalText, mode, attachments)
}

// PerformSuperHandover delegates to the lossless atomic PerformSuperRollover and records
// a backward-compatible SuperHandoverRecord for legacy API/CLI consumers.
func (m *Manager) PerformSuperHandover(ctx context.Context, sessionID, trigger string) (core.SuperHandoverRecord, error) {
	if sessionID == "" {
		superSess, err := m.GetOrCreateSuperSession(ctx)
		if err != nil {
			return core.SuperHandoverRecord{}, err
		}
		sessionID = superSess.ID
	}
	if trigger == "" {
		trigger = "manual"
	}

	snap, err := m.PerformSuperRollover(ctx, sessionID, trigger)
	if err != nil {
		return core.SuperHandoverRecord{}, err
	}

	summary := strings.TrimSpace(snap.WorldSnapshot)
	if horizon := strings.TrimSpace(snap.DialogueHorizon); horizon != "" {
		if summary != "" {
			summary = summary + "\n\n" + truncateRunes(horizon, 1200)
		} else {
			summary = truncateRunes(horizon, 1200)
		}
	}
	if summary == "" {
		summary = fmt.Sprintf("中枢主脑已在 %s 完成无损滚动轮换（Gen %d，触发：%s，原上下文占用 %.0f%%，活跃 Case %d 项）。",
			time.Now().Format("15:04"), snap.Generation, snap.Trigger, snap.ContextPercent, len(snap.ActiveCaseIDs))
	}

	createdAt := snap.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	rec := core.SuperHandoverRecord{
		ID:               newPrefixedID("hov"),
		SessionID:        snap.SessionID,
		Trigger:          snap.Trigger,
		ContextPercent:   snap.ContextPercent,
		Summary:          summary,
		SavedMemoryTopic: snap.ID,
		CreatedAt:        createdAt,
	}
	if m.store != nil {
		_ = m.store.CreateHandoverRecord(ctx, rec)
	}
	return rec, nil
}

func (m *Manager) maybeAutoHandoverSuper(sessionID string) {
	m.maybeAutoRolloverSuper(sessionID)
}

func batchCallbackText(batchID string, items []core.DelegationTask) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[系统汇聚回调 · 并行批次 %s %d/%d 个专家任务已结束（含失败或取消）]\n\n", batchID, len(items), len(items))
	for i, it := range items {
		body := strings.TrimSpace(it.ResultSummary)
		if it.Status != "completed" {
			body = "执行异常：" + it.Error
		}
		if body == "" {
			body = "（无文本摘要，可查看子会话详情）"
		}
		fmt.Fprintf(&b, "### %d) %s %s（子会话 `%s` · 状态：%s）\n- 任务：%s\n- 结论摘要：\n%s\n\n",
			i+1, it.PresetAvatar, it.PresetName, it.ChildSessionID, it.Status,
			truncateRunes(it.Task, 120), truncateRunes(body, 1400))
	}
	b.WriteString("请基于以上全部并行专家的真实结果做一次统一收口：\n" +
		"1. 提炼清晰的结构化总结论（每项 1~2 行：核心根因/审查结论 + 关键证据/任务ID）；\n" +
		"2. **仅当存在 2~3 个互斥方案需用户拍板或高风险确认时**，调用 `axon super reply --title \"...\" --opt \"方案1\" --opt \"方案2\" --ack-opt \"确认知悉并归档\" \"结构化汇总内容\"` 发出决策卡；若仅为已恢复通知、只读结论汇报或无需用户选择的常规收口，直接用精炼文本回复即可。")

	return b.String()
}

// wakeSuperRouterOnDelegationDone handles legacy delegations without a batch_id by queueing a single callback.
func (m *Manager) wakeSuperRouterOnDelegationDone(dlg core.DelegationTask) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	parent, err := m.store.GetSession(ctx, dlg.ParentSessionID)
	if err != nil || !parent.IsSuper {
		return
	}
	body := dlg.ResultSummary
	if dlg.Status != "completed" {
		body = "执行异常：" + dlg.Error
	}
	wakePrompt := fmt.Sprintf(
		"[系统回调] 你派发的后台专家 %s %s（子会话 %s）已完成任务「%s」（状态：%s）。\n结果摘要：\n%s\n\n请用不超过 3 行的平实中文向用户汇报核心结论，并调用 `axon super reply --title \"...\" --opt ...` 发出最终决策卡（将同步推送到 Web 与飞书）。",
		dlg.PresetAvatar, dlg.PresetName, dlg.ChildSessionID, truncateRunes(dlg.Task, 80), dlg.Status, truncateRunes(body, 1400),
	)
	_, _ = m.SendPromptWithMode(ctx, parent.ID, "super_callback", wakePrompt, "queue")
}
