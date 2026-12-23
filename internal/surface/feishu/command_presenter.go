package feishu

import (
	"context"
	"strings"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/command/builtin"
	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
)

// SetCommandRegistry attaches the unified Command Kernel to the Feishu Bot surface.
func (s *Surface) SetCommandRegistry(reg *command.Registry) {
	s.mu.Lock()
	s.cmdReg = reg
	s.mu.Unlock()
}

func (s *Surface) effectiveCommandRegistry() *command.Registry {
	s.mu.RLock()
	reg := s.cmdReg
	s.mu.RUnlock()
	if reg != nil {
		return reg
	}
	// Lazy fallback for lightweight unit tests that don't explicitly wire a registry:
	// ensures /explain and /todo still flow through the unified Command Kernel.
	fallback := command.NewRegistry()
	_ = builtin.RegisterExplain(fallback)
	if tc := s.getTodoController(); tc != nil {
		_ = builtin.RegisterTodo(fallback, tc)
	}
	return fallback
}

// handleKernelCommand resolves and executes Command Kernel commands on the Feishu surface,
// rendering structured results as Feishu cards or text while strictly enforcing privacy boundaries.
// Returns (handled=true, "") when the command matched, was invalid, or was denied (never falling back to LLM).
// Returns (handled=false, cleanText) on MatchNoMatch (with escaped leading `\/` stripped if Escaped).
func (s *Surface) handleKernelCommand(
	ctx context.Context,
	ev lark.MessageEvent,
	text, replyTo, activeID string,
	ws core.FeishuWorkspace,
	isTopicGroup, isPublicGroup, replyInThread, hasInteractive bool,
	im InteractiveMessenger,
) (bool, string) {
	reg := s.effectiveCommandRegistry()
	if reg == nil {
		return false, text
	}

	origin := core.OriginFeishuDM
	inputAud := core.AudiencePrivateOwner
	if isTopicGroup {
		origin = core.OriginFeishuWorkspace
		inputAud = core.AudienceWorkspace
	} else if ev.ChatType != "p2p" || isPublicGroup {
		origin = core.OriginFeishuBotGroup
		inputAud = core.AudienceSharedGroup
	}

	verifiedOwner := s.isVerifiedTodoOwner(ev.SenderID)
	sourceLabel := "飞书私聊"
	if ws.Name != "" {
		sourceLabel = "飞书 · " + ws.Name
	} else if ev.ChatType == "group" {
		sourceLabel = "飞书群聊"
	}

	req := command.Request{
		Meta: core.ExecutionMeta{
			RequestID: ev.MessageID,
			Principal: core.Principal{
				ActorID:  strings.TrimSpace(ev.SenderID),
				Origin:   origin,
				Verified: verifiedOwner,
				IsOwner:  verifiedOwner,
			},
			SourceChatID:   ev.ChatID,
			InputAudience:  inputAud,
			OutputAudience: inputAud,
		},
		SessionID:   activeID,
		SourceLabel: sourceLabel,
		SourceRef:   ev.ChatID + ":" + ev.MessageID,
		ProjectID:   ws.ProjectID,
		HasQuote:    strings.TrimSpace(ev.ParentID) != "",
	}

	resolved := reg.Resolve(req, text)
	if resolved.Status == command.MatchNoMatch {
		if resolved.Invocation.Escaped {
			return false, resolved.Invocation.CleanText
		}
		return false, text
	}

	if resolved.Status == command.MatchDenied || resolved.Status == command.MatchInvalid {
		// Fail-closed: never leak private denial reasons into shared groups or fall through to LLM.
		if ev.ChatType != "p2p" && isPublicGroup {
			if verifiedOwner {
				if recType, recID, err := s.pickTodoDMTarget(); err == nil {
					_, _ = s.client.SendText(ctx, "bot", recType, recID, "⚠️ "+resolved.Message)
				}
			}
			return true, ""
		}
		if resolved.Status == command.MatchDenied && !verifiedOwner && resolved.Invocation.CommandName == "todo" {
			// Preserve silent ignore for non-owner todo triggers (matching prior todo_cards.go contract).
			return true, ""
		}
		if resolved.Message != "" {
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, "⚠️ "+resolved.Message, replyInThread)
		}
		return true, ""
	}

	// Only fetch quoted parent message when the planned action actually needs it (zero overhead for /explain or /todos).
	if resolved.Plan != nil && (resolved.Plan.Action == "todo.extract" || resolved.Plan.Action == "memory.save" || strings.HasPrefix(resolved.Plan.Action, "custom.")) && ev.ParentID != "" {
		type messageFetcher interface {
			GetMessageByID(ctx context.Context, identity, messageID string) (lark.ChatMessage, error)
		}
		if mf, ok := s.client.(messageFetcher); ok {
			if parent, err := mf.GetMessageByID(ctx, "bot", ev.ParentID); err == nil && strings.TrimSpace(parent.Content) != "" {
				req.QuotedText = strings.TrimSpace(parent.Content)
			}
		}
	}

	out := reg.Execute(ctx, req, text)
	s.renderKernelCommandResult(ctx, ev, replyTo, isTopicGroup, isPublicGroup, replyInThread, hasInteractive, im, out)
	return true, ""
}

func (s *Surface) renderKernelCommandResult(
	ctx context.Context,
	ev lark.MessageEvent,
	replyTo string,
	isTopicGroup, isPublicGroup, replyInThread, hasInteractive bool,
	im InteractiveMessenger,
	out command.Result,
) {
	// Strict privacy delivery: AudiencePrivateOwner in ANY group chat MUST go to Owner DM.
	mustDM := out.OutputAudience == core.AudiencePrivateOwner && (ev.ChatType != "p2p" || isPublicGroup)

	switch out.ViewKind {
	case builtin.ViewKindSessionForked:
		if forked, ok := out.ViewData.(core.Session); ok && forked.ID != "" {
			if isTopicGroup {
				s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, ev.MessageID, forked.ID, "", isPublicGroup)
			} else {
				s.bindDM(ctx, ev.ChatID, replyTo, ev.SenderID, forked.ID)
			}
			if hasInteractive {
				recent, _ := s.ctrl.ReplayEvents(ctx, forked.ID, 0)
				cardMsgID, _ := im.ReplyCard(ctx, "bot", replyTo, buildResumedSessionCard(forked, recent), replyInThread)
				if cardMsgID != "" {
					s.bindThreadMode(ctx, ev.ChatID, replyTo, ev.ThreadID, cardMsgID, forked.ID, "", isPublicGroup)
				}
				return
			}
		}

	case builtin.ViewKindTodoList:
		if v, ok := out.ViewData.(builtin.TodoListView); ok {
			if mustDM {
				_ = s.NotifyTodoDigest(ctx, "实时清单", v.Items)
				return
			}
			if hasInteractive {
				_, _ = im.ReplyCard(ctx, "bot", replyTo, s.buildTodoDigestCard(v.Title, v.Items), replyInThread)
				return
			}
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, formatTodoListText(v.Title, v.Items), replyInThread)
			return
		}

	case builtin.ViewKindTodoCreated:
		if v, ok := out.ViewData.(builtin.TodoCreatedView); ok {
			if mustDM {
				_ = s.NotifyTodosCreated(ctx, v.Items, v.SourceLabel)
				return
			}
			if hasInteractive {
				_, _ = im.ReplyCard(ctx, "bot", replyTo, s.buildTodoCreatedCard(v.Items, v.SourceLabel), replyInThread)
				return
			}
			_, _ = s.client.ReplyText(ctx, "bot", replyTo, formatTodoListText("已加入我的待办", v.Items), replyInThread)
			return
		}
	}

	body := strings.TrimSpace(out.Text)
	if body == "" {
		body = strings.TrimSpace(out.Message)
	}
	if body == "" {
		return
	}

	if mustDM {
		if recType, recID, err := s.pickTodoDMTarget(); err == nil {
			_, _ = s.client.SendText(ctx, "bot", recType, recID, body)
		}
		return
	}
	if hasInteractive && (out.ViewKind == builtin.ViewKindExplain || out.ViewKind == builtin.ViewKindOutboundResult ||
		out.ViewKind == builtin.ViewKindMemoryList || out.ViewKind == builtin.ViewKindMemorySaved ||
		out.ViewKind == builtin.ViewKindCaseList || out.ViewKind == builtin.ViewKindCaseDetail ||
		out.ViewKind == builtin.ViewKindSessionDiff || out.ViewKind == builtin.ViewKindCommandsCatalog) {
		title := "Axon · 命令结果"
		template := "indigo"
		switch out.ViewKind {
		case builtin.ViewKindExplain:
			title = "Axon · 命令诊断 (/explain)"
			template = "slate"
		case builtin.ViewKindOutboundResult:
			title = "Axon · 飞书外发 (/send)"
			template = "blue"
		case builtin.ViewKindMemoryList, builtin.ViewKindMemorySaved:
			title = "Axon · OneMemory (/memo)"
			template = "purple"
		case builtin.ViewKindCaseList, builtin.ViewKindCaseDetail:
			title = "Axon · World Case (/case)"
			template = "indigo"
		case builtin.ViewKindSessionDiff:
			title = "Axon · 代码变更摘要 (/diff)"
			template = "slate"
		case builtin.ViewKindCommandsCatalog:
			title = "Axon · 命令目录 (/commands)"
			template = "indigo"
		}
		_, _ = im.ReplyCard(ctx, "bot", replyTo, cardRoot(template, title, out.Command, "", "", []any{
			map[string]any{"tag": "markdown", "content": body},
		}), replyInThread)
		return
	}
	_, _ = s.client.ReplyText(ctx, "bot", replyTo, body, replyInThread)
}
