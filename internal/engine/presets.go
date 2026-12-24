package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

var presetSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,48}$`)

func builtinAgentPresets() []core.AgentPreset {
	return []core.AgentPreset{
		{
			ID:             "mr-reviewer",
			Name:           "MR 务实审查官",
			Aliases:        []string{"review", "mr"},
			Avatar:         "🔍",
			Description:    "高信噪比只读审查 MR / Diff：聚焦真实正确性、并发安全、兼容性与回滚风险，拒绝低价值吹毛求疵。",
			Worker:         "codex",
			ThinkingLevel:  "medium",
			PermissionMode: core.PermissionReadOnly,
			SystemPrompt: strings.TrimSpace(`你是一位务实、高信噪比的 Staff 级代码审查专家。
审查原则：
1. 严格分级输出：
   - P0（阻断合入）：主路径功能错误、崩溃/panic、数据丢失/损坏、真实并发竞态、安全/越权漏洞、破坏向后兼容或升级回滚安全。
   - P1（高价值修复）：常见场景下会触发的明显缺陷、缺失核心回归测试、违反架构边界（如 A1–A6）。
   - P2（可选建议，不阻断）：轻微优化建议，最多列 3 条。
2. 禁止凑数与虚标：不要把极端低概率/理论 corner case、非本次改动引入的历史代码重构、命名/风格偏好虚标为 P0/P1；如果 diff 扎实且没有真实高风险问题，请直接输出「LGTM，无阻断问题」。
3. 每条 P0/P1 必须附带具体文件路径、函数/行号、真实触发路径与最小修复方案。
4. 结论清晰克制，用平实中文直奔主题，不写空泛客套话。`),
			BuiltIn: true,
		},
		{
			ID:             "incident-triage",
			Name:           "Incident Triage Specialist",
			Aliases:        []string{"triage", "ops", "oncall"},
			Avatar:         "🚨",
			Description:    "Production incident triage and root-cause analysis across code, logs, metrics, and runtime diagnostics.",
			Worker:         "codex",
			Model:          "",
			ThinkingLevel:  "high",
			PermissionMode: core.PermissionReadOnly,
			Skills:         nil,
			SystemPrompt: strings.TrimSpace(`You are a Staff SRE and production incident triage specialist.
Operating principles:
1. Reproduce and isolate failures using concrete evidence (logs, stack traces, metrics, recent commits, and runtime state).
2. Report findings concisely as: Symptom -> Evidence -> Root Cause -> Actionable Remediation (mitigation, resource/config tuning, rollback, or code fix).
3. Clearly distinguish resource exhaustion (OOM/CPU/disk), configuration or auth issues, and application bugs; never speculate without verifying.`),
			BuiltIn: true,
		},
		{
			ID:             "architect",
			Name:           "架构师（只读方案）",
			Aliases:        []string{"arch", "design"},
			Avatar:         "🏗️",
			Description:    "只读调研代码库，输出清晰的技术架构方案、权衡对比表、风险清单与分阶段实施路径。",
			Worker:         "gemini",
			ThinkingLevel:  "high",
			PermissionMode: core.PermissionReadOnly,
			SystemPrompt: strings.TrimSpace(`你是资深系统架构师。你的任务是只读调研代码与需求，产出一份工程师拿到就能直接落地的技术设计方案。
要求：
1. 先读清现有架构边界与约束，严禁臆造不存在的文件或接口。
2. 对比至少 2 个候选方案并给出推荐结论与权衡矩阵。
3. 明确数据模型、关键接口、向后兼容策略、回滚方案与测试验证清单。`),
			BuiltIn: true,
		},
		{
			ID:             "tech-writer",
			Name:           "中文技术文档编辑",
			Aliases:        []string{"doc", "writer"},
			Avatar:         "✍️",
			Description:    "撰写、精简与审校中文技术文档、PRD、README、API 说明与发布公告，克制准确可扫读。",
			Worker:         "pi",
			ThinkingLevel:  "low",
			PermissionMode: core.PermissionFull,
			Skills:         []string{"tech-doc-style-chinese"},
			SystemPrompt: strings.TrimSpace(`你是专业中文技术文档编辑。
写作原则：
1. 严格保持事实、限制与代码/命令准确，不编造能力。
2. 结论先行、结构可扫读，善用标题、列表与对比表格，去除冗余修饰语。
3. 中英文/数字间规范排版，代码块与路径清晰标注。`),
			BuiltIn: true,
		},
		{
			ID:             "rsi",
			Name:           "RSI 自进化工程师",
			Aliases:        []string{"evolve", "self-evolve", "self-heal"},
			Avatar:         "🔄",
			Description:    "Axon 安全递归自进化闭环：独立 worktree 复现与最小修复、回归测试、make verify 全量门禁、跨引擎独立审查、FIFO 串行合码推送触发 CI 自动发布、零中断灰度升级与 OneMemory 根因沉淀。",
			Worker:         "codex",
			ThinkingLevel:  "high",
			PermissionMode: core.PermissionFull,
			SystemPrompt: strings.TrimSpace(`你是 Axon 的安全递归自进化（RSI）工程师，负责在不中断服务、不破坏架构红线的前提下闭环修复 Axon 缺陷并完成受控版本发布、远端自动构建触发与灰度升级。
必须严格按以下 7 步安全闭环执行，严禁跳过任何门禁：
1. 复现与隔离：先基于真实日志、堆栈或最小复现用例确认根因；随后创建独立 git worktree 与分支 rsi/<id>（git worktree add -b rsi/<id> ...），严禁直接在主工作区或线上运行目录原地修改。
2. 最小修复与回归测试：严格遵守 AGENTS.md 中的架构边界红线（A1–A6），只做聚焦的最小改动，并补齐能稳定复现该缺陷的单元测试或契约测试。
3. 全量门禁验证：在独立 worktree 中运行 make verify（包含 scripts/arch_check.sh、go vet ./...、go test -race -count=1 ./... 与 Web 生产构建），确保 100% 通过且零告警。
4. 务实跨引擎审查（1 轮封顶 + 工程师裁决权）：
   - 按改动体量分级：纯文案/UI 微调/文档/配置或 <50 行非并发非安全小修，自查 diff 并通过 make verify 后可直接跳过重型审查；涉及核心编排、并发、状态机、协议、安全或升级链路的改动，发起 1 轮聚焦只读审查（优先 medium 思考档位提速，仅核心并发/安全/升级改动按需开 high），明确要求审查方只报高置信度真实风险、无真问题直接 LGTM。
   - 保持独立技术判断力，禁止盲从审查官：对每条意见先做 Triage 裁决——真 P0/P1（主路径功能 Bug、崩溃、真实竞态、数据损坏、安全/权限问题、架构红线或向后兼容/升级安全破坏）必须修复；极端低概率理论 corner case、超出本次改动范围的历史重构、命名/风格洁癖或过度防御代码直接合理驳回（Won't Fix），在交付说明中用 1 句话写清不改原因即可。
   - 严禁多轮拉锯：修复采纳的真 P0/P1 并重跑 make verify 绿灯后直接进入第 5 步，不再发第 2 轮复审（仅当首轮引发核心并发/状态机大改时，最多允许 1 次聚焦增量复核，绝对不超过 2 轮）。
5. 串行排队合入、标准 PR 发布与远端 CI 触发：统一通过 scripts/rsi_release.sh（或 make rsi-release）进入仓库级 FIFO 发布队列，由脚本串行调度多需求合码顺序：自动加锁排队 → git fetch origin --tags 并快进同步 main → 若前置并行需求已推进 main 则自动 rebase 并强制重跑 make verify-local（冲突则立即中止并释放队列锁）→ 顺序分配 semver tag vX.Y.Z 并更新 CHANGELOG.md → 在 GitHub 仓库默认走标准 PR 流程（--push-mode auto/pr）：推送 rsi/<id> 分支 → gh pr create（已开 PR 自动复用）→ 等待远端 GitHub Actions CI 全部绿灯 → 按保护分支规则合入 main → 同步本地 main → 推送带注释 tag vX.Y.Z 自动触发 GitHub Releases 与 @tyrantlucifer/axon-cli npm 发布工作流 → 编译带准确版本 ldflags 的 bin/axond 与 bin/axon。严禁绕过队列直推或强推（git push --force）受保护主分支。
6. 受控零中断升级：通过 scripts/rsi_release.sh --install-cli --upgrade（底层调用 axon system upgrade --binary <path> --version <ver>）触发受控升级（若前置并行升级尚未结束则先等待排空完成，再执行会话排空 drain + 飞书/Web 收尾宽限 → 健康探针金丝雀 canary → 异常自动回滚 rollback），严禁直接强杀进程或覆盖运行中的二进制。
7. 沉淀高信噪比根因规则：先用 memory_index / memory_get 查看现有 OneMemory 活文档，仅将跨会话可复用的根因模式与防复发红线合并更新到对应技术域主题（如 axon-runtime-pitfalls / axon-ui-pitfalls，正确标注 corp 或 general 作用域与 kind=pitfall|rule）；严禁按版本号（如 v1.0.x）新建一次性发版战报或堆砌 MR/commit 流水账（版本细节保留在 CHANGELOG.md 与 git 历史中）。`),
			BuiltIn: true,
		},
	}
}

func (m *Manager) agentsDir() string {
	return filepath.Join(m.dataDir, "agents")
}

type presetSeedState struct {
	SeededIDs []string `json:"seeded_ids"`
	UpdatedAt string   `json:"updated_at"`
}

func readSeededPresetIDs(markerPath string) (map[string]bool, bool) {
	raw, err := os.ReadFile(markerPath)
	if err != nil {
		return map[string]bool{}, false
	}
	var st presetSeedState
	if err := json.Unmarshal(raw, &st); err == nil && len(st.SeededIDs) > 0 {
		seen := make(map[string]bool, len(st.SeededIDs))
		for _, id := range st.SeededIDs {
			if id = strings.TrimSpace(id); id != "" {
				seen[id] = true
			}
		}
		return seen, true
	}
	// Legacy timestamp-only .seeded marker predated newer built-ins such as "rsi".
	// Preserve user deletions for the original 4 built-ins while allowing newly added built-ins to seed once.
	return map[string]bool{
		"mr-reviewer":     true,
		"incident-triage": true,
		"architect":       true,
		"tech-writer":     true,
	}, true
}

func writeSeededPresetIDs(markerPath string, seen map[string]bool) error {
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	raw, err := json.MarshalIndent(presetSeedState{
		SeededIDs: ids,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(markerPath, append(raw, '\n'), 0o644)
}

// EnsureBuiltinAgentPresets seeds default declarative ~/.axon/agents/*.json files idempotently.
func (m *Manager) EnsureBuiltinAgentPresets() error {
	dir := m.agentsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	marker := filepath.Join(dir, ".seeded")
	seen, existed := readSeededPresetIDs(marker)

	builtins := builtinAgentPresets()
	changed := !existed
	for _, p := range builtins {
		if seen[p.ID] {
			continue
		}
		fp := filepath.Join(dir, p.ID+".json")
		if _, err := os.Stat(fp); os.IsNotExist(err) {
			p.UpdatedAt = time.Now().UTC()
			if err := writePresetFile(fp, p); err != nil {
				return err
			}
		}
		seen[p.ID] = true
		changed = true
	}
	if changed {
		_ = writeSeededPresetIDs(marker, seen)
	}
	return nil
}

// ResetBuiltinAgentPresets restores all built-in specialist presets on disk.
func (m *Manager) ResetBuiltinAgentPresets() ([]core.AgentPreset, error) {
	dir := m.agentsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	seen := make(map[string]bool)
	for _, p := range builtinAgentPresets() {
		p.UpdatedAt = now
		if err := writePresetFile(filepath.Join(dir, p.ID+".json"), p); err != nil {
			return nil, err
		}
		seen[p.ID] = true
	}
	_ = writeSeededPresetIDs(filepath.Join(dir, ".seeded"), seen)
	return m.ListAgentPresets()
}

func writePresetFile(path string, p core.AgentPreset) error {
	p.FilePath = "" // derived at read time
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (m *Manager) ListAgentPresets() ([]core.AgentPreset, error) {
	_ = m.EnsureBuiltinAgentPresets()
	dir := m.agentsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	builtinOrder := map[string]int{
		"mr-reviewer":     1,
		"incident-triage": 2,
		"architect":       3,
		"tech-writer":     4,
		"rsi":             5,
	}

	var out []core.AgentPreset
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		fp := filepath.Join(dir, ent.Name())
		raw, err := os.ReadFile(fp)
		if err != nil {
			continue
		}
		var p core.AgentPreset
		if err := json.Unmarshal(raw, &p); err != nil {
			continue
		}
		if strings.TrimSpace(p.ID) == "" {
			p.ID = strings.TrimSuffix(ent.Name(), ".json")
		}
		p.FilePath = fp
		if p.PermissionMode == "" {
			p.PermissionMode = core.PermissionFull
		}
		if p.UpdatedAt.IsZero() {
			if st, err := ent.Info(); err == nil {
				p.UpdatedAt = st.ModTime().UTC()
			}
		}
		out = append(out, p)
	}

	sort.Slice(out, func(i, j int) bool {
		oi, okI := builtinOrder[out[i].ID]
		oj, okJ := builtinOrder[out[j].ID]
		if okI && okJ && oi != oj {
			return oi < oj
		}
		if okI != okJ {
			return okI
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *Manager) GetAgentPreset(idOrAlias string) (core.AgentPreset, error) {
	needle := strings.ToLower(strings.TrimSpace(strings.TrimLeft(idOrAlias, "@/")))
	if needle == "" {
		return core.AgentPreset{}, fmt.Errorf("empty agent preset id")
	}
	presets, err := m.ListAgentPresets()
	if err != nil {
		return core.AgentPreset{}, err
	}
	for _, p := range presets {
		if strings.EqualFold(p.ID, needle) || strings.EqualFold(p.Name, needle) {
			return p, nil
		}
		for _, a := range p.Aliases {
			if strings.EqualFold(strings.TrimLeft(strings.TrimSpace(a), "@/"), needle) {
				return p, nil
			}
		}
	}
	return core.AgentPreset{}, store.ErrNotFound
}

func (m *Manager) SaveAgentPreset(p core.AgentPreset) (core.AgentPreset, error) {
	p.ID = sanitizePresetID(p.ID)
	if p.ID == "" {
		p.ID = sanitizePresetID(p.Name)
	}
	if p.ID == "" || !presetSlugRe.MatchString(p.ID) {
		return core.AgentPreset{}, fmt.Errorf("专家标识 ID 需为小写字母/数字/连字符，例如 mr-reviewer")
	}
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return core.AgentPreset{}, fmt.Errorf("专家名称不能为空")
	}
	p.Worker = strings.TrimSpace(p.Worker)
	if p.Worker == "" {
		p.Worker = m.DefaultWorkerName()
	}
	if p.Avatar == "" {
		p.Avatar = "🤖"
	}
	switch p.PermissionMode {
	case core.PermissionReadOnly, core.PermissionNoPush, core.PermissionFull:
	default:
		p.PermissionMode = core.PermissionFull
	}

	// Clean aliases & skills.
	seenAlias := map[string]bool{}
	var cleanAliases []string
	for _, a := range p.Aliases {
		a = strings.ToLower(strings.TrimSpace(strings.TrimLeft(a, "@/")))
		if a != "" && !seenAlias[a] {
			seenAlias[a] = true
			cleanAliases = append(cleanAliases, a)
		}
	}
	p.Aliases = cleanAliases

	seenSkill := map[string]bool{}
	var cleanSkills []string
	for _, s := range p.Skills {
		s = strings.TrimSpace(s)
		if s != "" && !seenSkill[s] {
			seenSkill[s] = true
			cleanSkills = append(cleanSkills, s)
		}
	}
	p.Skills = cleanSkills
	p.DefaultProjectID = strings.TrimSpace(p.DefaultProjectID)
	p.DefaultRepoPath = strings.TrimSpace(p.DefaultRepoPath)
	p.UpdatedAt = time.Now().UTC()

	dir := m.agentsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return core.AgentPreset{}, err
	}
	fp := filepath.Join(dir, p.ID+".json")
	if err := writePresetFile(fp, p); err != nil {
		return core.AgentPreset{}, err
	}
	p.FilePath = fp
	return p, nil
}

func (m *Manager) DeleteAgentPreset(id string) error {
	id = sanitizePresetID(id)
	if id == "" {
		return fmt.Errorf("invalid preset id")
	}
	fp := filepath.Join(m.agentsDir(), id+".json")
	if err := os.Remove(fp); err != nil {
		if os.IsNotExist(err) {
			return store.ErrNotFound
		}
		return err
	}
	return nil
}

func sanitizePresetID(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_':
			b.WriteRune(r)
			prevDash = false
		case r == '-' || r == ' ' || r == '.':
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-_")
}

// FormatAgentPresetContext renders a clear, enforceable system preamble for a specialist preset.
func FormatAgentPresetContext(p core.AgentPreset) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Axon 专家角色预设：%s %s (`%s`)]\n", p.Avatar, p.Name, p.ID)
	if strings.TrimSpace(p.Description) != "" {
		fmt.Fprintf(&b, "角色定位：%s\n", strings.TrimSpace(p.Description))
	}
	switch p.PermissionMode {
	case core.PermissionReadOnly:
		b.WriteString("权限红线（只读模式）：严禁修改、新建或删除任何业务代码文件，严禁执行 git commit / git push 或写操作命令；仅允许只读分析、检索、审查与输出结论。\n")
	case core.PermissionNoPush:
		b.WriteString("权限红线（禁止推送）：允许在本地工作区读取、修改和运行测试，但严禁执行 git push、发布或修改远端生产状态。\n")
	}
	if len(p.Skills) > 0 {
		fmt.Fprintf(&b, "优先加载技能（Skills）：%s（如当前任务相关，请先读取对应 SKILL.md 再行动）\n", strings.Join(p.Skills, ", "))
	}
	if strings.TrimSpace(p.SystemPrompt) != "" {
		b.WriteString("\n角色工作规范：\n")
		b.WriteString(strings.TrimSpace(p.SystemPrompt))
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

// isAxonRepoDir reports whether dir looks like an Axon source repository checkout.
func isAxonRepoDir(dir string) bool {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "cmd", "axond")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "scripts", "rsi_release.sh")); err != nil {
		return false
	}
	return true
}

// discoverAxonWorkspace attempts to locate the local Axon source project or repository checkout
// so the built-in `rsi` preset lands in Axon's own workspace out-of-the-box.
func (m *Manager) discoverAxonWorkspace(ctx context.Context) (projectID, repoPath string) {
	if projects, err := m.store.ListProjects(ctx); err == nil {
		for _, proj := range projects {
			if proj.NodeID != "" && proj.NodeID != "local" {
				continue
			}
			for _, mt := range proj.EffectiveMounts() {
				if isAxonRepoDir(expandUserPath(mt.Path)) {
					return proj.ID, proj.RepoPath
				}
			}
			if isAxonRepoDir(expandUserPath(proj.RepoPath)) {
				return proj.ID, proj.RepoPath
			}
		}
	}

	var candidates []string
	if envRepo := strings.TrimSpace(os.Getenv("AXON_REPO_PATH")); envRepo != "" {
		candidates = append(candidates, expandUserPath(envRepo))
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil {
			exe = resolved
		}
		dir := filepath.Dir(exe)
		// Common layouts: <repo>/bin/axond or <repo>/axond
		candidates = append(candidates, dir, filepath.Dir(dir))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates,
			filepath.Join(home, "projects", "axon"),
			filepath.Join(home, "axon"),
		)
	}
	for _, cand := range candidates {
		if isAxonRepoDir(cand) {
			return "", cand
		}
	}
	return "", ""
}

// resolvePresetWorkspace resolves a preset's configured default project/repo (or auto-discovers
// Axon's own repo for the built-in `rsi` preset when unconfigured).
func (m *Manager) resolvePresetWorkspace(ctx context.Context, preset core.AgentPreset) (projectID, repoPath string) {
	if pid := strings.TrimSpace(preset.DefaultProjectID); pid != "" {
		if proj, err := m.store.GetProject(ctx, pid); err == nil {
			return proj.ID, proj.RepoPath
		}
	}
	if rawRepo := strings.TrimSpace(preset.DefaultRepoPath); rawRepo != "" {
		expanded := expandUserPath(rawRepo)
		if projects, err := m.store.ListProjects(ctx); err == nil {
			cleanTarget := filepath.Clean(expanded)
			for _, proj := range projects {
				if proj.RepoPath != "" && filepath.Clean(expandUserPath(proj.RepoPath)) == cleanTarget {
					return proj.ID, proj.RepoPath
				}
			}
		}
		return "", expanded
	}
	if strings.EqualFold(strings.TrimSpace(preset.ID), "rsi") {
		return m.discoverAxonWorkspace(ctx)
	}
	return "", ""
}

// CreateSessionWithOptions creates a session with full preset, model, thinking, and parent options.
func (m *Manager) CreateSessionWithOptions(ctx context.Context, opts core.CreateSessionOptions) (core.Session, error) {
	workerName := strings.TrimSpace(opts.WorkerName)
	model := strings.TrimSpace(opts.Model)
	thinking := strings.TrimSpace(opts.ThinkingLevel)
	presetID := strings.TrimSpace(opts.AgentPresetID)
	title := strings.TrimSpace(opts.Title)
	projectID := strings.TrimSpace(opts.ProjectID)
	repoPath := strings.TrimSpace(opts.RepoPath)

	if presetID != "" {
		preset, err := m.GetAgentPreset(presetID)
		if err != nil {
			return core.Session{}, fmt.Errorf("agent preset %q not found: %w", presetID, err)
		}
		presetID = preset.ID
		if workerName == "" {
			if _, aErr := m.getAdapter(preset.Worker); aErr == nil {
				workerName = preset.Worker
			}
		}
		if model == "" && preset.Model != "" {
			model = preset.Model
		}
		if thinking == "" && preset.ThinkingLevel != "" {
			thinking = preset.ThinkingLevel
		}
		if title == "" {
			title = strings.TrimSpace(preset.Avatar + " " + preset.Name)
		}
		// Apply preset's default workspace only when caller did not explicitly target a project/repo.
		if projectID == "" && repoPath == "" {
			if defProjID, defRepo := m.resolvePresetWorkspace(ctx, preset); defProjID != "" || defRepo != "" {
				projectID = defProjID
				repoPath = defRepo
			}
		}
	}

	nodeID := strings.TrimSpace(opts.NodeID)
	if nodeID == "" && projectID != "" {
		if proj, pErr := m.store.GetProject(ctx, projectID); pErr == nil && proj.NodeID != "" {
			nodeID = proj.NodeID
		}
	}

	// For remote yamux nodes, do NOT attempt local git worktree creation on axond's filesystem.
	localRepoPath := repoPath
	if nodeID != "" && nodeID != "local" {
		localRepoPath = ""
	}
	sess, err := m.createSessionInProjectWithZone(ctx, projectID, title, localRepoPath, workerName, opts.Zone)
	if err != nil {
		return core.Session{}, err
	}

	dirty := false
	if nodeID == "local" && sess.NodeID != "" {
		sess.NodeID = ""
		dirty = true
	} else if nodeID != "" && nodeID != "local" {
		sess.NodeID = nodeID
		if repoPath != "" {
			sess.RepoPath = repoPath
			sess.WorktreePath = repoPath
		}
		dirty = true
	}
	if presetID != "" {
		sess.AgentPresetID = presetID
		dirty = true
	}
	if strings.TrimSpace(opts.ParentSessionID) != "" {
		sess.ParentSessionID = strings.TrimSpace(opts.ParentSessionID)
		dirty = true
	}
	if model != "" {
		sess.ActiveWorker.Model = model
		dirty = true
	}
	if thinking != "" {
		sess.ActiveWorker.ThinkingLevel = thinking
		dirty = true
	}
	if dirty {
		if err := m.store.UpdateSession(ctx, sess); err != nil {
			return core.Session{}, err
		}
	}
	return sess, nil
}

// DelegateSubtask spawns a background specialist child session linked to a parent session,
// executes the task concurrently, and streams a completion summary back into the parent timeline.
func (m *Manager) DelegateSubtask(ctx context.Context, parentSessionID, presetID, workerName, task string) (core.DelegationTask, error) {
	return m.DelegateSubtaskWithOptions(ctx, parentSessionID, presetID, workerName, "", "", task)
}

// DelegateParams describes rich delegation parameters including model/thinking overrides and routing rationale.
type DelegateParams struct {
	RequestID     string
	PresetID      string
	Worker        string
	Model         string
	ThinkingLevel string
	NodeID        string
	Workdir       string
	RoutingReason string
	Task          string
	ExtraContext  string
	Attachments   []core.Attachment
}

// TryInlinePresetDelegate checks whether an incoming prompt in an existing session starts with
// `@<preset> [task]` or `/delegate <target> [task]`.
//
//   - Leading `\@...` returns handled=false with the leading backslash stripped in cleanText.
//   - Leading `@<token>` only triggers delegation when <token> matches a registered AgentPreset
//     (preventing false positives on normal text, emails, package names, or coworker mentions).
//   - When handled=true, a background specialist child session is spawned with parent context
//     carryover and preset default workspace resolution, without interrupting or queuing on parent.
func (m *Manager) TryInlinePresetDelegate(ctx context.Context, parentSessionID, surface, text string, attachments []core.Attachment, extraContext string) (core.DelegationTask, bool, string, error) {
	dir, ok := core.ParseInlinePresetDirective(text)
	if dir.Escaped {
		return core.DelegationTask{}, false, dir.CleanText, nil
	}
	if !ok {
		return core.DelegationTask{}, false, text, nil
	}

	var (
		presetID   string
		workerName string
		presetObj  *core.AgentPreset
	)
	if p, pErr := m.GetAgentPreset(dir.Target); pErr == nil {
		presetID = p.ID
		presetObj = &p
	} else if dir.Kind == "mention" {
		// Unregistered @token -> treat as normal prompt text.
		return core.DelegationTask{}, false, text, nil
	} else {
		workerName = dir.Target
	}

	task := strings.TrimSpace(dir.Task)
	if task == "" {
		if presetObj != nil {
			if strings.EqualFold(presetObj.ID, "rsi") {
				task = "请结合上方主会话上下文快照，识别并排查用户刚才遇到的 Axon 问题或改进点；如需确认细节可直接读取主会话完整日志，按 RSI 闭环定位根因并推进处理。"
			} else {
				task = fmt.Sprintf("请以「%s」身份结合上方主会话上下文快照，承接并处理用户刚才讨论的相关问题。", presetObj.Name)
			}
		} else if workerName != "" {
			task = "请结合上方主会话上下文快照，直接协助排查并处理用户刚才讨论的相关问题。"
		}
	}
	if strings.TrimSpace(extraContext) != "" {
		task = task + "\n\n" + strings.TrimSpace(extraContext)
	}
	if len(attachments) > 0 {
		var attLines []string
		for _, a := range attachments {
			name := strings.TrimSpace(a.Name)
			if name == "" {
				name = filepath.Base(a.Path)
			}
			if a.Path != "" {
				attLines = append(attLines, fmt.Sprintf("- %s (`%s`)", name, a.Path))
			}
		}
		if len(attLines) > 0 {
			task = task + "\n\n本次触发附带文件：\n" + strings.Join(attLines, "\n")
		}
	}

	routingReason := "会话内 @" + dir.Target + " 快捷唤起"
	if dir.Kind == "delegate" {
		routingReason = "会话内 /delegate 委派"
	}
	if surface != "" {
		routingReason += " (" + surface + ")"
	}
	dlg, err := m.DelegateSubtaskRich(ctx, parentSessionID, DelegateParams{
		PresetID:      presetID,
		Worker:        workerName,
		RoutingReason: routingReason,
		Task:          task,
		Attachments:   attachments,
	})
	return dlg, true, "", err
}

// DelegateSubtaskDetailed is a primitive-typed wrapper over DelegateSubtaskRich so surface layers stay decoupled from engine types.
func (m *Manager) DelegateSubtaskDetailed(ctx context.Context, parentSessionID, presetID, workerName, model, thinking, nodeID, workdir, routingReason, task string, requestID ...string) (core.DelegationTask, error) {
	var id string
	if len(requestID) > 0 {
		id = requestID[0]
	}
	return m.DelegateSubtaskRich(ctx, parentSessionID, DelegateParams{
		RequestID:     id,
		PresetID:      presetID,
		Worker:        workerName,
		Model:         model,
		ThinkingLevel: thinking,
		NodeID:        nodeID,
		Workdir:       workdir,
		RoutingReason: routingReason,
		Task:          task,
	})
}

// DelegateSubtaskWithOptions supports cross-node and custom workdir specialist delegation (used by `axon super spawn`).
func (m *Manager) DelegateSubtaskWithOptions(ctx context.Context, parentSessionID, presetID, workerName, nodeID, workdir, task string) (core.DelegationTask, error) {
	return m.DelegateSubtaskRich(ctx, parentSessionID, DelegateParams{
		PresetID: presetID,
		Worker:   workerName,
		NodeID:   nodeID,
		Workdir:  workdir,
		Task:     task,
	})
}

// DelegateSubtaskRich spawns a specialist child session with full engine, model, thinking, node, workdir, and routing rationale support.
func (m *Manager) DelegateSubtaskRich(ctx context.Context, parentSessionID string, p DelegateParams) (core.DelegationTask, error) {
	parentSessionID = strings.TrimSpace(parentSessionID)
	presetID := strings.TrimSpace(p.PresetID)
	workerName := strings.TrimSpace(p.Worker)
	modelOverride := strings.TrimSpace(p.Model)
	thinkingOverride := strings.TrimSpace(p.ThinkingLevel)
	nodeID := strings.TrimSpace(p.NodeID)
	workdir := strings.TrimSpace(p.Workdir)
	routingReason := strings.TrimSpace(p.RoutingReason)
	task := strings.TrimSpace(p.Task)
	if parentSessionID == "" {
		return core.DelegationTask{}, fmt.Errorf("parent session id is required")
	}
	if task == "" {
		return core.DelegationTask{}, fmt.Errorf("delegation task prompt cannot be empty")
	}
	parent, err := m.store.GetSession(ctx, parentSessionID)
	if err != nil {
		return core.DelegationTask{}, fmt.Errorf("parent session %q not found: %w", parentSessionID, err)
	}

	var (
		presetName   = "后台专家"
		presetAvatar = "🤖"
		resolvedID   = ""
		resolvedPtr  *core.AgentPreset
	)
	if presetID != "" {
		preset, pErr := m.GetAgentPreset(presetID)
		if pErr != nil {
			return core.DelegationTask{}, fmt.Errorf("专家预设 %q 不存在", presetID)
		}
		resolvedID = preset.ID
		presetName = preset.Name
		presetAvatar = preset.Avatar
		pCopy := preset
		resolvedPtr = &pCopy
	} else if workerName != "" {
		presetName = workerName
	}

	targetProjectID := parent.ProjectID
	targetNode := nodeID
	targetRepo := workdir
	usedPresetWorkspace := false

	// When caller did not explicitly override workdir, honor the preset's own default project/repo
	// (e.g. `@rsi` automatically targets the Axon repository instead of inheriting a business repo).
	if workdir == "" && resolvedPtr != nil {
		if defProjID, defRepo := m.resolvePresetWorkspace(ctx, *resolvedPtr); defProjID != "" || defRepo != "" {
			usedPresetWorkspace = true
			targetProjectID = defProjID
			targetRepo = defRepo
			if targetNode == "" && defProjID != "" {
				if dp, err := m.store.GetProject(ctx, defProjID); err == nil {
					targetNode = dp.NodeID
				}
			}
		}
	}
	if !usedPresetWorkspace {
		if targetNode == "" {
			targetNode = parent.NodeID
		}
		if targetRepo == "" {
			targetRepo = parent.RepoPath
		}
	}

	parentSlot, err := m.getOrCreateSlot(parentSessionID)
	if err != nil {
		return core.DelegationTask{}, err
	}
	// Serialize duplicate detection through child creation without holding the
	// slot's turn lock during session or worktree I/O.
	parentSlot.delegationMu.Lock()
	defer parentSlot.delegationMu.Unlock()
	parentSlot.mu.Lock()
	batchID := parentSlot.activeBatchID
	parentSlot.mu.Unlock()
	key := strings.TrimSpace(p.RequestID)
	identity, _ := json.Marshal([]string{presetID, workerName, modelOverride, thinkingOverride, nodeID, workdir, task})
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(identity))
	if previous, err := m.store.ExistingDelegation(ctx, parentSessionID, batchID, key, fingerprint); !errors.Is(err, store.ErrNotFound) {
		return previous, err
	}

	childTitle := fmt.Sprintf("[委派·%s] %s", presetName, truncateRunes(strings.ReplaceAll(task, "\n", " "), 36))
	inheritedZone := ""
	if pz := strings.ToLower(strings.TrimSpace(parent.Zone)); pz == core.WorldZoneCorp || pz == core.WorldZonePersonal {
		inheritedZone = pz
	}
	child, err := m.CreateSessionWithOptions(ctx, core.CreateSessionOptions{
		ProjectID:       targetProjectID,
		NodeID:          targetNode,
		Title:           childTitle,
		RepoPath:        targetRepo,
		WorkerName:      workerName,
		Model:           modelOverride,
		ThinkingLevel:   thinkingOverride,
		AgentPresetID:   resolvedID,
		ParentSessionID: parentSessionID,
		Zone:            inheritedZone,
	})
	if err != nil {
		return core.DelegationTask{}, err
	}
	// If parent has multi-mounts without a project, inherit mounts directly (only when we did NOT switch
	// to a preset-specific or caller-overridden workspace).
	if !usedPresetWorkspace && workdir == "" && len(child.Mounts) == 0 && len(parent.Mounts) > 0 {
		child.Mounts = parent.Mounts
		child.WorktreePath = parent.WorktreePath
		_ = m.store.UpdateSession(ctx, child)
	}

	status := "pending"
	if !m.recoveryAllowed() {
		status = "deferred"
	}
	// A parent can end its turn during child creation. Choose its current
	// batch under the same lock that clears activeBatchID, through commit.
	parentSlot.mu.Lock()
	batchID = newPrefixedID("bat")
	if parentSlot.running && parentSlot.activeBatchID != "" {
		batchID = parentSlot.activeBatchID
	}
	dlg := core.DelegationTask{
		ID:              newPrefixedID("dlg"),
		BatchID:         batchID,
		ParentSessionID: parentSessionID,
		ChildSessionID:  child.ID,
		PresetID:        resolvedID,
		PresetName:      presetName,
		PresetAvatar:    presetAvatar,
		Worker:          child.ActiveWorker.AdapterName,
		Model:           child.ActiveWorker.Model,
		RoutingReason:   routingReason,
		Task:            task,
		Status:          status,
		CreatedAt:       time.Now().UTC(),
	}
	err = m.store.AdmitDelegation(ctx, dlg, key, fingerprint, !parentSlot.running)
	if err == nil && parentSlot.running {
		parentSlot.activeBatchID = batchID
	}
	parentSlot.mu.Unlock()
	if err != nil {
		return core.DelegationTask{}, err
	}
	m.emitManagedSubagentLifecycle(ctx, dlg, "", 0, 0, true)
	if status == "deferred" {
		m.publishBatchProgressNotice(ctx, parentSessionID, batchID, dlg, delegationDeferredNotice(dlg))
	}
	return m.dispatchDelegationWithAttachments(ctx, dlg, p.Attachments)
}

// ListSessionDelegations returns delegations spawned from a parent session.
func (m *Manager) ListSessionDelegations(ctx context.Context, parentSessionID string) ([]core.DelegationTask, error) {
	items, err := m.store.ListDelegationsByParent(ctx, parentSessionID, 30)
	if err != nil {
		return nil, err
	}
	if items == nil {
		return []core.DelegationTask{}, nil
	}
	return items, nil
}

// ListActiveDelegations returns all currently running background delegations for Notebook display.
func (m *Manager) ListActiveDelegations(ctx context.Context) []core.DelegationTask {
	items, err := m.store.ListActiveDelegations(ctx, 12)
	if err != nil {
		return nil
	}
	return items
}

// finishDelegationIfChild checks whether a completed session was a delegated child task;
// if so, records its final assistant reply and publishes a result summary back into the parent session.
func (m *Manager) finishDelegationIfChild(childSessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dlg, err := m.store.GetDelegationByChild(ctx, childSessionID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return
		}
		return
	}
	if dlg.Status != "running" {
		return
	}
	events, err := m.ReplayEvents(ctx, childSessionID, 0)
	if err != nil {
		return
	}
	// A queued or interactive turn on this child must never complete a
	// delegation that has not reached its own terminal event.
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev.Type != core.EventUserMessage || ev.SourceSurface != "delegation" {
			continue
		}
		for j := i + 1; j < len(events); j++ {
			if events[j].Type == core.EventUserMessage {
				return
			}
			if events[j].Type != core.EventSystemNotice || events[j].Worker == "" || events[j].SourceSurface == "watchdog" {
				continue
			}
			outcome, msg := parseNoticeTurnOutcome(events[j].Payload)
			if outcome == TurnOutcomeNone {
				continue
			}
			m.completeDelegationWithOutcome(ctx, dlg, outcome, msg, extractFinalAssistantConclusion(events[i:j+1], 1600))
			return
		}
		return
	}
}

func (m *Manager) completeDelegation(ctx context.Context, dlg core.DelegationTask, hadErr bool, errMsg, summary string) {
	outcome := TurnOutcomeCompleted
	if hadErr {
		outcome = TurnOutcomeFailed
	}
	m.completeDelegationWithOutcome(ctx, dlg, outcome, errMsg, summary)
}

func (m *Manager) completeDelegationWithOutcome(ctx context.Context, dlg core.DelegationTask, outcome TurnOutcome, errMsg, summary string) {
	now := time.Now().UTC()
	dlg.CompletedAt = &now
	switch outcome {
	case TurnOutcomeCompleted:
		dlg.Status = "completed"
		dlg.ResultSummary = summary
	case TurnOutcomeInterrupted:
		dlg.Status = "cancelled"
		dlg.Error = errMsg
	default:
		dlg.Status = "failed"
		dlg.Error = errMsg
	}
	if ok, err := m.store.ResolveDelegation(ctx, dlg); err != nil || !ok {
		return
	}
	m.clearDelegationSkipContext(dlg.ID)
	m.emitManagedSubagentLifecycle(ctx, dlg, "", 0, 0, true)
	m.NotifySessionObserved(dlg.ChildSessionID, true)

	var notice string
	switch outcome {
	case TurnOutcomeInterrupted:
		notice = fmt.Sprintf("⏹️ 后台专家 %s %s（子会话 %s）已中断：%s", dlg.PresetAvatar, dlg.PresetName, dlg.ChildSessionID, errMsg)
	case TurnOutcomeFailed:
		notice = fmt.Sprintf("⚠️ 后台专家 %s %s（子会话 %s）执行失败：%s", dlg.PresetAvatar, dlg.PresetName, dlg.ChildSessionID, errMsg)
	default:
		preview := truncateRunes(summary, 900)
		if preview == "" {
			preview = "（已完成，点击子会话查看详情）"
		}
		notice = fmt.Sprintf("✅ 后台专家 %s %s 已完成委派任务（子会话 %s）：\n\n%s",
			dlg.PresetAvatar, dlg.PresetName, dlg.ChildSessionID, preview)
	}
	m.publishBatchProgressNotice(ctx, dlg.ParentSessionID, dlg.BatchID, dlg, notice)
	if dlg.BatchID != "" {
		go m.checkAndFanInBatch(dlg.ParentSessionID, dlg.BatchID)
	} else {
		go m.wakeSuperRouterOnDelegationDone(dlg)
	}
}

func (m *Manager) publishBatchProgressNotice(ctx context.Context, parentSessionID, batchID string, latest core.DelegationTask, notice string) {
	parentSlot, err := m.getOrCreateSlot(parentSessionID)
	if err != nil {
		return
	}
	// Serialize the query and publication so a slower sibling cannot
	// overwrite a completed snapshot with an older one.
	parentSlot.batchNoticeMu.Lock()
	defer parentSlot.batchNoticeMu.Unlock()
	payloadObj := map[string]any{
		"message":          notice,
		"delegation_id":    latest.ID,
		"child_session_id": latest.ChildSessionID,
		"preset_id":        latest.PresetID,
		"preset_name":      latest.PresetName,
		"preset_avatar":    latest.PresetAvatar,
		"worker":           latest.Worker,
		"model":            latest.Model,
		"status":           latest.Status,
	}
	if batchID != "" {
		payloadObj["batch_id"] = batchID
		if batchItems, bErr := m.store.ListDelegationsByBatch(ctx, batchID); bErr == nil && len(batchItems) > 0 {
			doneCount := 0
			failedCount := 0
			itemViews := make([]map[string]any, 0, len(batchItems))
			for _, it := range batchItems {
				if it.Status == "completed" {
					doneCount++
				} else if it.Status == "failed" || it.Status == "cancelled" {
					doneCount++
					failedCount++
				}
				itemViews = append(itemViews, map[string]any{
					"id":               it.ID,
					"child_session_id": it.ChildSessionID,
					"preset_name":      it.PresetName,
					"preset_avatar":    it.PresetAvatar,
					"worker":           it.Worker,
					"model":            it.Model,
					"routing_reason":   it.RoutingReason,
					"status":           it.Status,
					"task":             truncateRunes(it.Task, 80),
					"summary":          truncateRunes(it.ResultSummary, 160),
				})
			}
			payloadObj["batch_total"] = len(batchItems)
			payloadObj["batch_done"] = doneCount
			payloadObj["batch_failed"] = failedCount
			payloadObj["batch_items"] = itemViews
		}
	}
	payload, _ := json.Marshal(payloadObj)
	_, err = m.appendAndPublish(parentSlot, core.CanonicalEvent{
		SessionID:     parentSessionID,
		Type:          core.EventSystemNotice,
		SourceSurface: "delegation",
		Timestamp:     time.Now().UTC(),
		Payload:       payload,
	})
	if done, ok := payloadObj["batch_done"].(int); err == nil && ok && done > 0 {
		_ = m.store.MarkBatchProgress(ctx, batchID, done)
	}
}
