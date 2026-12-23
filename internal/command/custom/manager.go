package custom

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/core"
)

const ViewKindCustomDispatched = "command.custom_dispatched"

// DispatchRequest is the structured prompt dispatch request emitted by custom commands.
// The expanded prompt is sent directly to the target session/worker and NEVER re-enters command.Registry.
type DispatchRequest struct {
	CommandName string
	Target      string // "" | "super" | "preset:<id>" | "worker:<name>"
	SessionID   string
	Prompt      string
	Title       string
	Delivery    string // "private" | "thread_confirm" | "thread_auto" | "bot_card"
	Audience    core.Audience
}

// DispatchResult returns correlation IDs from dispatching a custom command's expanded prompt.
type DispatchResult struct {
	SessionID    string `json:"session_id,omitempty"`
	DelegationID string `json:"delegation_id,omitempty"`
	Summary      string `json:"summary,omitempty"`
}

// Runner executes the expanded prompt of a custom command against Axon's session/delegation layer.
type Runner interface {
	DispatchCustomCommand(ctx context.Context, req command.Request, d DispatchRequest) (DispatchResult, error)
}

// EntityReservedProvider optionally supplies dynamic preset/worker names so custom shortcuts
// never shadow active entities.
type EntityReservedProvider func() []string

// Manager loads, validates, persists, and hot-reloads ~/.axon/commands/*.md into command.Registry.
type Manager struct {
	dir        string
	reg        *command.Registry
	runner     Runner
	reservedFn EntityReservedProvider

	mu        sync.RWMutex
	manifests map[string]Manifest
	warnings  []string
}

// NewManager creates a custom command manager backed by dir (e.g. ~/.axon/commands).
func NewManager(dir string, reg *command.Registry, runner Runner, reservedFn EntityReservedProvider) *Manager {
	return &Manager{
		dir:        dir,
		reg:        reg,
		runner:     runner,
		reservedFn: reservedFn,
		manifests:  make(map[string]Manifest),
	}
}

// RegisterRunAndReload registers the permanent `/run <name> [args]` (and `/axon run <name>`)
// entrypoint and loads all ~/.axon/commands/*.md files into the registry.
func (m *Manager) RegisterRunAndReload() error {
	if err := m.registerRunCommand(); err != nil {
		return err
	}
	_, err := m.Reload()
	return err
}

func (m *Manager) registerRunCommand() error {
	spec := command.Spec{
		Name:              "run",
		Group:             "custom",
		Summary:           "执行 ~/.axon/commands/*.md 中定义的个人自定义命令",
		Usage:             "/run <命令名> [参数]",
		Examples:          []string{"/run postmortem 排查登录超时", "/axon run standup"},
		AllowInAxonPrefix: true,
		Auth:              command.AuthVerifiedOwner,
		Visibility:        command.VisibilityWorkspaceOrDM,
	}
	return m.reg.RegisterPlanner(spec,
		func(req command.Request, inv command.Invocation) (command.Plan, command.MatchStatus, string, string) {
			raw := strings.TrimSpace(inv.Args)
			if raw == "" {
				if inv.ViaAxonPrefix {
					return command.Plan{}, command.MatchNoMatch, "", ""
				}
				return command.Plan{}, command.MatchInvalid, "MISSING_CUSTOM_COMMAND", "用法：`/run <自定义命令名> [参数]`"
			}
			fields := strings.SplitN(raw, " ", 2)
			name := strings.ToLower(strings.TrimSpace(fields[0]))
			rest := ""
			if len(fields) > 1 {
				rest = strings.TrimSpace(fields[1])
			}
			mf, ok := m.Get(name)
			if !ok {
				// Natural language protection inside `/axon run ...`: e.g. "/axon run 一下测试" falls through!
				if inv.ViaAxonPrefix {
					return command.Plan{}, command.MatchNoMatch, "", ""
				}
				return command.Plan{}, command.MatchInvalid, "CUSTOM_COMMAND_NOT_FOUND", fmt.Sprintf("未找到自定义命令 `%s`（配置文件位于 `~/.axon/commands/%s.md`）", name, name)
			}
			return m.buildPlan(mf, req, inv, rest), command.MatchMatched, "", ""
		},
		func(ctx context.Context, req command.Request, inv command.Invocation, plan command.Plan) (command.Result, error) {
			pd, _ := plan.Data.(customPlanData)
			return m.executeManifest(ctx, req, inv, pd.Manifest, pd.Args, plan)
		},
	)
}

type customPlanData struct {
	Manifest Manifest
	Args     string
}

func (m *Manager) buildPlan(mf Manifest, req command.Request, inv command.Invocation, args string) command.Plan {
	return command.Plan{
		Mode:              command.ModeAsyncOrchestrated,
		Command:           mf.Name,
		Action:            "custom." + mf.Name,
		TargetAudience:    targetAudienceFor(mf, req, inv),
		NeedsGroupContext: mf.NeedsGroupContext && req.Meta.Principal.Origin.IsSharedGroup(),
		ProgressHint:      fmt.Sprintf("正在执行自定义命令 /%s...", mf.Name),
		Summary:           mf.Summary,
		Data: customPlanData{
			Manifest: mf,
			Args:     args,
		},
	}
}

func (m *Manager) executeManifest(ctx context.Context, req command.Request, inv command.Invocation, mf Manifest, args string, plan command.Plan) (command.Result, error) {
	if m.runner == nil {
		return command.Result{}, fmt.Errorf("自定义命令执行器未就绪")
	}
	quoted := strings.TrimSpace(req.QuotedText)
	groupCtx := ""
	source := strings.TrimSpace(req.SourceLabel)
	if source == "" {
		source = string(req.Meta.Principal.Origin)
	}
	if plan.NeedsGroupContext && req.GroupContextLoader != nil {
		if gc, err := req.GroupContextLoader(ctx); err == nil {
			if gc.QuotedText != "" {
				quoted = gc.QuotedText
			}
			groupCtx = gc.Context
			if gc.ChatName != "" {
				source = "飞书 · " + gc.ChatName
			}
		}
	}

	delivery := mf.Delivery
	if delivery == "" {
		delivery = DeliveryPrivate
	}
	if isPrivateDelivery(mf) || inv.ReplyOverride == "private" {
		delivery = DeliveryPrivate
	} else {
		if inv.ConfirmReply {
			delivery = DeliveryThreadConfirm
		} else if inv.ReplyIdentity == "bot" && delivery != DeliveryThreadConfirm {
			// Confirmation policy takes strict precedence over identity overrides (never let @Axon bypass thread_confirm).
			delivery = DeliveryBotCard
		} else if inv.ReplyIdentity == "user" && delivery == DeliveryBotCard {
			delivery = DeliveryThreadAuto
		}
	}

	prompt := mf.RenderPrompt(args, quoted, groupCtx, source)
	res, err := m.runner.DispatchCustomCommand(ctx, req, DispatchRequest{
		CommandName: mf.Name,
		Target:      mf.Target,
		SessionID:   req.SessionID,
		Prompt:      prompt,
		Title:       fmt.Sprintf("[/%s] %s", mf.Name, mf.Summary),
		Delivery:    delivery,
		Audience:    plan.TargetAudience,
	})
	if err != nil {
		return command.Result{}, err
	}
	text := res.Summary
	if strings.TrimSpace(text) == "" {
		if res.SessionID != "" {
			text = fmt.Sprintf("⚡ 已触发自定义命令 `/%s`（会话 `%s`）。", mf.Name, res.SessionID)
		} else {
			text = fmt.Sprintf("⚡ 已触发自定义命令 `/%s`。", mf.Name)
		}
	}
	return command.Result{
		Status:         command.MatchMatched,
		Command:        mf.Name,
		Plan:           &plan,
		OutputAudience: plan.TargetAudience,
		ViewKind:       ViewKindCustomDispatched,
		ViewData:       res,
		Text:           text,
		Receipt: &command.Receipt{
			RequestID:    req.Meta.RequestID,
			Status:       "accepted",
			SessionID:    res.SessionID,
			DelegationID: res.DelegationID,
		},
	}, nil
}

// Reload scans ~/.axon/commands/*.md and atomically swaps custom entries into command.Registry.
func (m *Manager) Reload() ([]string, error) {
	if strings.TrimSpace(m.dir) == "" {
		return nil, nil
	}
	dirEntries, err := os.ReadDir(m.dir)
	if err != nil {
		if os.IsNotExist(err) {
			m.mu.Lock()
			m.manifests = make(map[string]Manifest)
			m.warnings = nil
			m.mu.Unlock()
			m.reg.ReplaceCustomEntries(nil, m.buildReservedSet())
			return nil, nil
		}
		return nil, err
	}

	loaded := make(map[string]Manifest)
	var warnings []string
	var entries []command.Entry

	for _, de := range dirEntries {
		if de.IsDir() || !strings.HasSuffix(strings.ToLower(de.Name()), ".md") {
			continue
		}
		fp := filepath.Join(m.dir, de.Name())
		raw, rErr := os.ReadFile(fp)
		if rErr != nil {
			warnings = append(warnings, fmt.Sprintf("读取 %s 失败: %v", de.Name(), rErr))
			continue
		}
		fallbackName := strings.TrimSuffix(de.Name(), filepath.Ext(de.Name()))
		mf, pErr := ParseMarkdown(fallbackName, string(raw))
		if pErr != nil {
			warnings = append(warnings, fmt.Sprintf("解析 %s 失败: %v", de.Name(), pErr))
			continue
		}
		mf.FilePath = fp
		if info, sErr := de.Info(); sErr == nil {
			mf.UpdatedAt = info.ModTime().UTC()
		}
		mf.TopLevelActive = true
		loaded[mf.Name] = mf

		mfCopy := mf
		entries = append(entries, command.Entry{
			IsCustom: true,
			Spec: command.Spec{
				Name:              mfCopy.Name,
				Aliases:           append([]string(nil), mfCopy.Aliases...),
				Group:             "custom",
				Summary:           mfCopy.Summary,
				Usage:             fmt.Sprintf("/%s [参数]", mfCopy.Name),
				AllowInAxonPrefix: true, // In coworker groups, invoke directly via `/a <name> [args]`.
				Auth:              command.AuthVerifiedOwner,
				Visibility:        mfCopy.visibilityPolicy(),
				NeedsGroupContext: mfCopy.NeedsGroupContext,
			},
			Plan: func(req command.Request, inv command.Invocation) (command.Plan, command.MatchStatus, string, string) {
				return m.buildPlan(mfCopy, req, inv, inv.Args), command.MatchMatched, "", ""
			},
			Execute: func(ctx context.Context, req command.Request, inv command.Invocation, plan command.Plan) (command.Result, error) {
				return m.executeManifest(ctx, req, inv, mfCopy, inv.Args, plan)
			},
		})
	}

	regWarnings := m.reg.ReplaceCustomEntries(entries, m.buildReservedSet())
	warnings = append(warnings, regWarnings...)

	// Mark manifests whose top-level shortcut or alias encountered conflict warnings.
	for _, w := range regWarnings {
		for name, mf := range loaded {
			if strings.Contains(w, "/"+name+" ") {
				if strings.Contains(w, "已禁用顶层快捷方式") {
					mf.TopLevelActive = false
				}
				if mf.ConflictWarning == "" {
					mf.ConflictWarning = w
				} else {
					mf.ConflictWarning += "；" + w
				}
				loaded[name] = mf
			}
		}
	}

	m.mu.Lock()
	m.manifests = loaded
	m.warnings = warnings
	m.mu.Unlock()
	return warnings, nil
}

func (m *Manager) buildReservedSet() map[string]bool {
	set := make(map[string]bool, len(ReservedTopLevelNames)+16)
	for k := range ReservedTopLevelNames {
		set[k] = true
	}
	if m.reservedFn != nil {
		for _, n := range m.reservedFn() {
			n = strings.ToLower(strings.TrimSpace(strings.TrimLeft(n, "@/")))
			if n != "" {
				set[n] = true
			}
		}
	}
	return set
}

// Get returns a loaded custom command manifest by canonical name.
func (m *Manager) Get(name string) (Manifest, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	mf, ok := m.manifests[strings.ToLower(strings.TrimSpace(name))]
	return mf, ok
}

// List returns all loaded custom commands sorted by name along with any load/conflict warnings.
func (m *Manager) List() ([]Manifest, []string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Manifest, 0, len(m.manifests))
	for _, mf := range m.manifests {
		out = append(out, mf)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, append([]string(nil), m.warnings...)
}

// Save validates, atomically writes ~/.axon/commands/<name>.md, and hot-reloads the registry.
func (m *Manager) Save(mf Manifest) (Manifest, []string, error) {
	if err := mf.Validate(); err != nil {
		return Manifest{}, nil, err
	}
	if err := os.MkdirAll(m.dir, 0o755); err != nil {
		return Manifest{}, nil, fmt.Errorf("create commands dir: %w", err)
	}
	fp := filepath.Join(m.dir, mf.Name+".md")
	tmp := fp + ".tmp"
	if err := os.WriteFile(tmp, []byte(FormatMarkdown(mf)), 0o644); err != nil {
		return Manifest{}, nil, err
	}
	if err := os.Rename(tmp, fp); err != nil {
		return Manifest{}, nil, err
	}
	warnings, err := m.Reload()
	if err != nil {
		return Manifest{}, warnings, err
	}
	saved, _ := m.Get(mf.Name)
	return saved, warnings, nil
}

// Delete removes ~/.axon/commands/<name>.md and hot-reloads the registry.
func (m *Manager) Delete(name string) error {
	name = strings.ToLower(strings.TrimSpace(name))
	if !slugRe.MatchString(name) {
		return fmt.Errorf("非法命令名 %q", name)
	}
	fp := filepath.Join(m.dir, name+".md")
	if err := os.Remove(fp); err != nil && !os.IsNotExist(err) {
		return err
	}
	_, err := m.Reload()
	return err
}
