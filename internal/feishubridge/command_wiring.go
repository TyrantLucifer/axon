package feishubridge

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/command/builtin"
	"github.com/TyrantLucifer/axon/internal/command/custom"
	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
	"github.com/TyrantLucifer/axon/internal/surface"
	feishuSurface "github.com/TyrantLucifer/axon/internal/surface/feishu"
)

type groupCommandSourceKey struct{}

type groupCommandSource struct {
	ChatID        string
	ChatName      string
	MessageID     string
	RootMessageID string
	ThreadID      string
	BotInChat     bool
	Trigger       string
}

func withGroupCommandSource(ctx context.Context, src groupCommandSource) context.Context {
	return context.WithValue(ctx, groupCommandSourceKey{}, src)
}

func groupCommandSourceFrom(ctx context.Context) (groupCommandSource, bool) {
	if ctx == nil {
		return groupCommandSource{}, false
	}
	v, ok := ctx.Value(groupCommandSourceKey{}).(groupCommandSource)
	return v, ok && v.ChatID != "" && v.MessageID != ""
}

func (b *Bridge) isExcludedOutboundChat(chatID string) bool {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return false
	}
	cfg := b.OutboundConfig()
	for _, ex := range cfg.ExcludeChats {
		if strings.TrimSpace(ex) == chatID {
			return true
		}
	}
	return false
}

type bridgeMemoryAdapter struct {
	bridge *Bridge
}

func (a *bridgeMemoryAdapter) ListMemory(ctx context.Context, query string) ([]builtin.MemoryEntry, error) {
	if a.bridge == nil || a.bridge.mgr == nil {
		return nil, fmt.Errorf("engine manager not initialized")
	}
	notes, err := a.bridge.mgr.ListMemory(ctx, query)
	if err != nil {
		return nil, err
	}
	out := make([]builtin.MemoryEntry, 0, len(notes))
	for _, n := range notes {
		content := strings.TrimSpace(n.Body)
		if content == "" {
			content = strings.TrimSpace(n.Content)
		}
		out = append(out, builtin.MemoryEntry{
			Topic:     n.Topic,
			Scope:     n.Scope,
			Kind:      n.Kind,
			Content:   content,
			UpdatedAt: n.UpdatedAt,
		})
	}
	return out, nil
}

func (a *bridgeMemoryAdapter) UpsertMemory(ctx context.Context, req builtin.MemoryUpsertInput) error {
	if a.bridge == nil || a.bridge.mgr == nil {
		return fmt.Errorf("engine manager not initialized")
	}
	uReq := surface.UpsertMemoryRequest{
		Topic:         req.Topic,
		Content:       strings.TrimSpace(req.Content),
		Scope:         req.Scope,
		Kind:          req.Kind,
		SourceSession: req.SourceSession,
	}
	if req.Append {
		return a.bridge.mgr.AppendMemory(ctx, uReq)
	}
	return a.bridge.mgr.UpsertMemoryDetailed(ctx, uReq)
}

type bridgeCustomRunner struct {
	bridge *Bridge
}

func (r *bridgeCustomRunner) DispatchCustomCommand(ctx context.Context, req command.Request, d custom.DispatchRequest) (custom.DispatchResult, error) {
	b := r.bridge
	if b == nil || b.mgr == nil {
		return custom.DispatchResult{}, fmt.Errorf("engine manager not initialized")
	}

	// Enforce narrowed OutputAudience in ExecutionMeta before dispatching worker execution.
	execMeta := req.Meta
	execMeta.OutputAudience = core.NarrowAudience(execMeta.OutputAudience, d.Audience)
	promptCtx := core.WithExecutionMeta(ctx, execMeta)

	// P0-3 privacy guard: when a private custom command is triggered from a Feishu group
	// or workspace topic whose sessionReply points to that group thread, NEVER dispatch into the
	// group-bound session — run inside an isolated private session so Worker streaming replies cannot
	// leak back into the group thread!
	isPrivateOnly := execMeta.OutputAudience == core.AudiencePrivateOwner || d.Delivery == "" || d.Delivery == custom.DeliveryPrivate
	cameFromGroup := req.Meta.Principal.Origin.IsSharedGroup() || req.Meta.Principal.Origin == core.OriginFeishuWorkspace
	safeSessionID := strings.TrimSpace(d.SessionID)
	if isPrivateOnly && cameFromGroup {
		safeSessionID = ""
		promptCtx = core.WithPromptPublicGroup(promptCtx, false)
	}

	// Direct prompt dispatch into the target session/worker/preset/super — NEVER re-enters command.Registry.
	target := strings.TrimSpace(d.Target)

	// Group thread reply path: when a non-private custom command triggered from a coworker group
	// specifies thread_auto, thread_confirm, or bot_card, run inside an isolated non-super session
	// and register an AutoReplyTarget so the answer lands directly in the originating Feishu thread.
	if src, hasSrc := groupCommandSourceFrom(ctx); hasSrc &&
		!isPrivateOnly &&
		!strings.EqualFold(target, "super") &&
		!b.isExcludedOutboundChat(src.ChatID) &&
		(d.Delivery == custom.DeliveryThreadAuto || d.Delivery == custom.DeliveryThreadConfirm || d.Delivery == custom.DeliveryBotCard) {

		b.mu.Lock()
		surf := b.botSurface
		adCfg := b.cfg.Feishu.UserIngestor.AutoDispatch
		b.mu.Unlock()

		var (
			sessID      string
			targetLabel string
			cErr        error
		)
		switch {
		case strings.HasPrefix(strings.ToLower(target), "preset:"):
			presetID := strings.TrimSpace(target[len("preset:"):])
			var created core.Session
			created, cErr = b.mgr.CreateSessionWithOptions(promptCtx, core.CreateSessionOptions{
				Title:         d.Title,
				AgentPresetID: presetID,
			})
			if cErr == nil {
				sessID = created.ID
				targetLabel = "专家 · " + presetID
				if p, pErr := b.mgr.GetAgentPreset(presetID); pErr == nil {
					targetLabel = strings.TrimSpace(p.Avatar + " " + p.Name)
				}
			}
		case strings.HasPrefix(strings.ToLower(target), "worker:"):
			workerName := strings.TrimSpace(target[len("worker:"):])
			var created core.Session
			created, cErr = b.mgr.CreateSessionWithOptions(promptCtx, core.CreateSessionOptions{
				Title:      d.Title,
				WorkerName: workerName,
			})
			if cErr == nil {
				sessID = created.ID
				targetLabel = "引擎 · " + created.ActiveWorker.AdapterName
			}
		default:
			var created core.Session
			created, cErr = b.createGroupThreadSession(promptCtx, src.ChatName, d.Title)
			if cErr == nil {
				sessID = created.ID
				targetLabel = fmt.Sprintf("群话题 · %s", trimSnippet(src.ChatName, 18))
			}
		}
		if cErr != nil {
			return custom.DispatchResult{}, cErr
		}

		replyMode := "thread_auto"
		replyIdentity := "user"
		switch d.Delivery {
		case custom.DeliveryThreadConfirm:
			replyMode = "thread_confirm"
			replyIdentity = "user"
		case custom.DeliveryBotCard:
			replyMode = "thread_auto"
			replyIdentity = "bot"
		}
		rec := core.AutoDispatchRecord{
			ID:            fmt.Sprintf("cmd_%d", time.Now().UnixNano()),
			Kind:          "self_command",
			ChatID:        src.ChatID,
			ChatName:      src.ChatName,
			MessageID:     src.MessageID,
			RootMessageID: src.RootMessageID,
			ThreadID:      src.ThreadID,
			Trigger:       firstNonEmptyStr(src.Trigger, "/"+d.CommandName),
			Target:        targetLabel,
			SessionID:     sessID,
			Snippet:       trimSnippet(d.Title, 200),
			ReplyAsUser:   true,
			ReplyIdentity: replyIdentity,
			ReplyMode:     replyMode,
			CreatedAt:     time.Now().UTC(),
		}
		if replyIdentity == "user" && src.MessageID != "" {
			b.addTriggerReaction(promptCtx, src.MessageID)
		}
		if surf != nil {
			if adCfg.NotifyFeishu {
				_ = surf.NotifyAutoDispatch(promptCtx, rec)
			} else {
				surf.RegisterAutoReplyTarget(promptCtx, rec)
			}
		}
		runCtx := core.WithPromptPublicGroup(core.WithPromptRequestID(promptCtx, rec.ID), true)
		if _, err := b.mgr.SendPromptWithMode(runCtx, sessID, "custom-command", d.Prompt, "auto"); err != nil {
			b.clearTriggerReaction(promptCtx, src.MessageID)
			if surf != nil {
				surf.FailAutoReplyTarget(promptCtx, sessID, rec.ID, err.Error())
			}
			return custom.DispatchResult{}, err
		}
		return custom.DispatchResult{
			SessionID: sessID,
			Summary:   fmt.Sprintf("⚡ 已启动群话题命令 `/%s`（会话 `%s`，完成后将自动回复至原话题）。", d.CommandName, sessID),
		}, nil
	}

	switch {
	case target == "" && safeSessionID != "":
		if _, err := b.mgr.SendPromptWithMode(promptCtx, safeSessionID, "custom-command", d.Prompt, "auto"); err != nil {
			return custom.DispatchResult{}, err
		}
		return custom.DispatchResult{
			SessionID: safeSessionID,
			Summary:   fmt.Sprintf("⚡ 已在当前会话 `%s` 执行自定义命令 `/%s`。", safeSessionID, d.CommandName),
		}, nil

	case target == "" || strings.EqualFold(target, "super"):
		sessID, label, err := b.dispatchToTarget(promptCtx, "super", d.Title, d.Prompt, "custom-command")
		if err != nil {
			return custom.DispatchResult{}, err
		}
		return custom.DispatchResult{
			SessionID: sessID,
			Summary:   fmt.Sprintf("⚡ 已将自定义命令 `/%s` 派发至 %s（私密会话 `%s`）。", d.CommandName, label, sessID),
		}, nil

	case strings.HasPrefix(strings.ToLower(target), "preset:"):
		presetID := strings.TrimSpace(target[len("preset:"):])
		if safeSessionID != "" {
			dlg, err := b.mgr.DelegateSubtask(promptCtx, safeSessionID, presetID, "", d.Prompt)
			if err != nil {
				return custom.DispatchResult{}, err
			}
			return custom.DispatchResult{
				SessionID:    dlg.ChildSessionID,
				DelegationID: dlg.ID,
				Summary:      fmt.Sprintf("🤖 已携带上下文委派专家 `%s` 执行 `/%s`（子会话 `%s`）。", presetID, d.CommandName, dlg.ChildSessionID),
			}, nil
		}
		sessID, label, err := b.dispatchToTarget(promptCtx, target, d.Title, d.Prompt, "custom-command")
		if err != nil {
			return custom.DispatchResult{}, err
		}
		return custom.DispatchResult{
			SessionID: sessID,
			Summary:   fmt.Sprintf("🤖 已通过 %s 启动自定义命令 `/%s`（私密会话 `%s`）。", label, d.CommandName, sessID),
		}, nil

	default:
		sessID, label, err := b.dispatchToTarget(promptCtx, target, d.Title, d.Prompt, "custom-command")
		if err != nil {
			return custom.DispatchResult{}, err
		}
		return custom.DispatchResult{
			SessionID: sessID,
			Summary:   fmt.Sprintf("⚡ 已通过 %s 启动自定义命令 `/%s`（会话 `%s`）。", label, d.CommandName, sessID),
		}, nil
	}
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// InitCommandRegistry composes the unified Command Kernel with narrow domain interfaces
// (keeping cmd/axond thin per A6 and surfaces decoupled per A2).
func (b *Bridge) InitCommandRegistry() *command.Registry {
	reg := command.NewRegistry()
	memAdapter := &bridgeMemoryAdapter{bridge: b}

	for _, err := range []error{
		builtin.RegisterExplain(reg),
		builtin.RegisterTodo(reg, b.mgr),
		builtin.RegisterSend(reg, b),
		builtin.RegisterMemo(reg, memAdapter),
		builtin.RegisterCase(reg, b.mgr),
		builtin.RegisterSessionOps(reg, b.mgr),
	} {
		if err != nil {
			log.Printf("warning: register builtin command failed: %v", err)
		}
	}

	cmdDir := filepath.Join(b.dataDir, "commands")
	customMgr := custom.NewManager(cmdDir, reg, &bridgeCustomRunner{bridge: b}, func() []string {
		var names []string
		if b.mgr != nil {
			if presets, err := b.mgr.ListAgentPresets(); err == nil {
				for _, p := range presets {
					names = append(names, p.ID)
					names = append(names, p.Aliases...)
				}
			}
			for _, w := range b.mgr.ListWorkers() {
				names = append(names, w.Name)
			}
		}
		return names
	})
	if err := customMgr.RegisterRunAndReload(); err != nil {
		log.Printf("warning: init custom command manager failed: %v", err)
	}

	b.mu.Lock()
	b.cmdReg = reg
	b.customCmds = customMgr
	surf := b.botSurface
	b.mu.Unlock()
	if surf != nil {
		surf.SetCommandRegistry(reg)
	}
	return reg
}

// CommandRegistry returns the initialized unified command registry (nil if not initialized).
func (b *Bridge) CommandRegistry() *command.Registry {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cmdReg
}

// CustomCommandManager returns the ~/.axon/commands/*.md manager.
func (b *Bridge) CustomCommandManager() *custom.Manager {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.customCmds
}

func (b *Bridge) recordOutboundEcho(chatID, msgID, text string) {
	b.mu.Lock()
	guard := b.echoGuard
	b.mu.Unlock()
	if guard != nil {
		guard.Record(chatID, msgID, text, time.Now().UTC())
	}
}

func (b *Bridge) isOutboundEcho(chatID, msgID, text string) bool {
	b.mu.Lock()
	guard := b.echoGuard
	b.mu.Unlock()
	if guard == nil {
		return false
	}
	return guard.ConsumeIfEcho(chatID, msgID, text, time.Now().UTC())
}

func signalOrigin(source string) core.Origin {
	switch source {
	case "feishu_bot_ws":
		return core.OriginFeishuBotGroup
	case "feishu_global_search":
		return core.OriginFeishuGlobalSearch
	default:
		return core.OriginFeishuWatchlist
	}
}

// tryHandleGroupKernelCommand resolves and executes Command Kernel commands
// arriving from non-workspace Feishu groups.
// Returns handled=true when the message matched, was invalid, or was denied (never falling back to LLM).
func (b *Bridge) tryHandleGroupKernelCommand(
	ctx context.Context,
	sig core.Signal,
	ownerID, ownerName string,
	verifiedOwner bool,
	triggerAtts []lark.MessageAttachment,
) bool {
	reg := b.CommandRegistry()
	if reg == nil {
		return false
	}
	origin := signalOrigin(sig.Source)
	msgID := strings.TrimSpace(sig.Metadata["message_id"])
	chatName := strings.TrimSpace(sig.Metadata["chat_name"])
	if chatName == "" {
		chatName = sig.ChatID
	}

	req := command.Request{
		Meta: core.ExecutionMeta{
			RequestID: msgID,
			Principal: core.Principal{
				ActorID:  strings.TrimSpace(sig.Metadata["sender_id"]),
				Origin:   origin,
				Verified: verifiedOwner,
				IsOwner:  verifiedOwner,
			},
			Zone:           sig.Zone,
			SourceChatID:   sig.ChatID,
			InputAudience:  core.AudienceSharedGroup,
			OutputAudience: core.AudienceSharedGroup,
		},
		SourceLabel: "飞书 · " + chatName,
		SourceRef:   sig.ChatID + ":" + msgID,
	}

	res := reg.Resolve(req, sig.Content)
	if res.Status == command.MatchNoMatch {
		return false
	}

	b.mu.Lock()
	surf := b.botSurface
	adCfg := b.cfg.Feishu.UserIngestor.AutoDispatch
	b.mu.Unlock()

	if res.Status == command.MatchInvalid || res.Status == command.MatchDenied {
		// Explicitly terminate invalid/denied group commands without falling back to LLM.
		if verifiedOwner && ownerID != "" && b.client != nil && res.Message != "" {
			_, _ = b.client.SendText(ctx, "bot", "open_id", ownerID, "⚠️ "+res.Message)
		}
		return true
	}

	// Idempotency & rate-limit guard before running matched group kernel commands.
	maxPerHour := adCfg.MaxPerHour
	if maxPerHour <= 0 {
		maxPerHour = 12
	}
	if b.autoGuard != nil {
		if allowed, reason := b.autoGuard.TryAcquire(msgID, maxPerHour, time.Now().UTC()); !allowed {
			if reason == "rate_limited" {
				log.Printf("feishu group kernel command rate-limited: cmd=%s msg=%s", res.Invocation.CommandName, msgID)
			}
			return true
		}
	}

	// Attach lazy group context loader ONLY for execution (never called during Resolve / /explain).
	req.GroupContextLoader = func(loadCtx context.Context) (command.GroupContext, error) {
		rootID := strings.TrimSpace(sig.Metadata["root_message_id"])
		parentID := strings.TrimSpace(sig.Metadata["parent_id"])
		threadID := strings.TrimSpace(sig.Metadata["thread_id"])
		if msgID != "" && rootID == "" && threadID == "" && parentID == "" && b.client != nil {
			if orig, mErr := b.client.GetMessageByID(loadCtx, "user", msgID); mErr == nil {
				rootID = strings.TrimSpace(orig.RootID)
				parentID = strings.TrimSpace(orig.ParentID)
				threadID = strings.TrimSpace(orig.ThreadID)
			}
		}
		bundle := b.buildFeishuContextBundle(loadCtx, feishuContextReq{
			ChatID:             sig.ChatID,
			ChatName:           chatName,
			MessageID:          msgID,
			RootID:             rootID,
			ParentID:           parentID,
			ThreadID:           threadID,
			Task:               res.Invocation.Args,
			OwnerOpenID:        ownerID,
			OwnerName:          ownerName,
			MaxChatMessages:    12,
			TriggerAttachments: triggerAtts,
		})
		var lines []string
		if len(bundle.Lines) > 0 {
			lines = append(lines, strings.Join(bundle.Lines, "\n"))
		}
		if len(lines) == 0 && len(bundle.BackgroundLines) > 0 {
			lines = append(lines, strings.Join(bundle.BackgroundLines, "\n"))
		}
		return command.GroupContext{
			ChatID:     sig.ChatID,
			ChatName:   chatName,
			QuotedText: strings.TrimSpace(bundle.QuotedLine),
			Context:    strings.Join(lines, "\n"),
			SourceRef:  sig.ChatID + ":" + msgID,
		}, nil
	}

	go func() {
		workCtx, cancel := context.WithTimeout(b.rootCtx, 2*time.Minute)
		defer cancel()

		rootID := strings.TrimSpace(sig.Metadata["root_message_id"])
		parentID := strings.TrimSpace(sig.Metadata["parent_id"])
		threadID := strings.TrimSpace(sig.Metadata["thread_id"])
		if msgID != "" && rootID == "" && threadID == "" && parentID == "" && b.client != nil {
			if orig, mErr := b.client.GetMessageByID(workCtx, "user", msgID); mErr == nil {
				rootID = strings.TrimSpace(orig.RootID)
				parentID = strings.TrimSpace(orig.ParentID)
				threadID = strings.TrimSpace(orig.ThreadID)
			}
		}
		if rootID == "" && parentID != "" {
			rootID = parentID
		}
		workCtx = withGroupCommandSource(workCtx, groupCommandSource{
			ChatID:        sig.ChatID,
			ChatName:      chatName,
			MessageID:     msgID,
			RootMessageID: rootID,
			ThreadID:      threadID,
			BotInChat:     sig.Metadata["bot_in_chat"] == "true",
			Trigger:       firstNonEmptyStr(res.Invocation.RawToken, "/"+res.Invocation.CommandName),
		})

		out := reg.Execute(workCtx, req, sig.Content)
		switch out.ViewKind {
		case builtin.ViewKindTodoCreated:
			if v, ok := out.ViewData.(builtin.TodoCreatedView); ok && surf != nil {
				_ = surf.NotifyTodosCreated(workCtx, v.Items, v.SourceLabel)
				return
			}
		case builtin.ViewKindTodoList:
			if v, ok := out.ViewData.(builtin.TodoListView); ok && surf != nil {
				_ = surf.NotifyTodoDigest(workCtx, "实时清单", v.Items)
				return
			}
		case custom.ViewKindCustomDispatched:
			// Async custom command already registered its AutoReplyTarget / Workspace card if in-thread;
			// only DM a brief receipt when private-only.
			if out.OutputAudience == core.AudienceSharedGroup {
				return
			}
		}

		// For synchronous commands targeting the shared group thread, deliver directly via SourceThreadReplier.
		// P0-3: explicit --private must ALWAYS keep output private even when global SelfCommandReplyInThread is on.
		// P0-2: respect explicit --as-bot / --as-user identity cleanly without forcing user identity on bot requests.
		wantThreadReply := out.OutputAudience == core.AudienceSharedGroup &&
			res.Invocation.ReplyOverride != "private" &&
			!b.isExcludedOutboundChat(sig.ChatID) &&
			(res.Invocation.ReplyOverride == "thread" || res.Invocation.ReplyIdentity != "" || res.Invocation.ConfirmReply || adCfg.SelfCommandReplyInThread)
		canDeliver := res.Invocation.ReplyIdentity == "bot" || b.UserThreadReplyReady() || res.Invocation.ConfirmReply
		if wantThreadReply && canDeliver && strings.TrimSpace(out.Text) != "" && msgID != "" {
			mode := "thread_auto"
			if res.Invocation.ConfirmReply {
				mode = "thread_confirm"
			}
			replyID := res.Invocation.ReplyIdentity
			if replyID == "" {
				replyID = strings.ToLower(strings.TrimSpace(adCfg.SelfCommandReplyIdentity))
			}
			rRes, rErr := b.ReplyToSourceThread(workCtx, feishuSurface.SourceThreadReplyReq{
				ChatID:        sig.ChatID,
				MessageID:     msgID,
				RootMessageID: rootID,
				Trigger:       firstNonEmptyStr(res.Invocation.RawToken, "/"+res.Invocation.CommandName),
				Text:          out.Text,
				Identity:      replyID,
				Mode:          mode,
				RequestID:     msgID,
			})
			if rErr == nil && rRes.Status == "sent" {
				return
			}
			if rErr == nil && rRes.Status == "pending_approval" {
				if ownerID != "" && b.client != nil {
					_, _ = b.client.SendText(workCtx, "bot", "open_id", ownerID,
						fmt.Sprintf("📝 已生成原话题回复确认卡（`%s`），请在私聊确认发送。", rRes.ApprovalID))
				}
				return
			}
		}

		if strings.TrimSpace(out.Text) != "" && ownerID != "" && b.client != nil {
			_, _ = b.client.SendText(workCtx, "bot", "open_id", ownerID, out.Text)
		}
	}()
	return true
}
