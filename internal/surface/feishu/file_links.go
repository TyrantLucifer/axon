package feishu

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// replyToSourceThread replies directly inside the thread under the owner's original command message.
// When a host SourceThreadReplier (backed by outbound.Gateway) is configured, it delivers via the
// unified outbound control plane (enforcing blacklist, @all rejection, rate limits, idempotency,
// and optional approval cards). Falls back to Bot Card 2.0 only when allowed (never bypassing
// explicit user-only requests or blacklist blocks).
func (s *Surface) replyToSourceThread(ctx context.Context, tgt autoReplyTarget, rawText string, im InteractiveMessenger, hasInteractive bool) (SourceThreadReplyResult, error) {
	if s.client == nil || tgt.SourceMessageID == "" {
		return SourceThreadReplyResult{}, fmt.Errorf("missing source message_id")
	}
	clean := strings.TrimSpace(rewriteCardFileLinks(rawText, s.PublicBaseURL(), ""))
	clean = truncateStr(clean, 3600)
	if clean == "" {
		return SourceThreadReplyResult{}, nil
	}

	s.mu.RLock()
	replier := s.sourceThreadReplier
	s.mu.RUnlock()

	wantIdentity := strings.ToLower(strings.TrimSpace(tgt.ReplyIdentity))
	isConfirm := strings.EqualFold(strings.TrimSpace(tgt.ReplyMode), "thread_confirm")
	if isConfirm {
		// P0-1: thread_confirm MUST unconditionally route through Gateway approval and never fall back
		// to direct unapproved Bot/User replies in the group.
		if replier == nil {
			return SourceThreadReplyResult{Status: "blocked", Identity: wantIdentity, Reason: "approval gateway unavailable for thread_confirm"}, fmt.Errorf("approval gateway unavailable for thread_confirm")
		}
		res, err := replier.ReplyToSourceThread(ctx, SourceThreadReplyReq{
			ChatID:        tgt.SourceChatID,
			MessageID:     tgt.SourceMessageID,
			RootMessageID: tgt.SourceRootMsgID,
			Trigger:       tgt.Trigger,
			Text:          clean,
			Identity:      wantIdentity,
			Mode:          "thread_confirm",
			SessionID:     tgt.SessionID,
			RequestID:     tgt.RequestID,
		})
		if err == nil && (res.Status == "sent" || res.Status == "pending_approval") {
			return res, nil
		}
		if err != nil {
			return res, err
		}
		return res, fmt.Errorf("%s", res.Reason)
	}
	if replier != nil && wantIdentity != "bot" && (wantIdentity == "user" || replier.UserThreadReplyReady()) {
		res, err := replier.ReplyToSourceThread(ctx, SourceThreadReplyReq{
			ChatID:        tgt.SourceChatID,
			MessageID:     tgt.SourceMessageID,
			RootMessageID: tgt.SourceRootMsgID,
			Trigger:       tgt.Trigger,
			Text:          clean,
			Identity:      wantIdentity,
			Mode:          tgt.ReplyMode,
			SessionID:     tgt.SessionID,
			RequestID:     tgt.RequestID,
		})
		if err == nil && (res.Status == "sent" || res.Status == "pending_approval") {
			if res.Identity == "" {
				res.Identity = "user"
			}
			return res, nil
		}
		// Never bypass blacklist/policy blocks or explicit --as-user requests via Bot fallback.
		if res.Status == "blocked" || wantIdentity == "user" {
			if err != nil {
				return res, err
			}
			reason := strings.TrimSpace(res.Reason)
			if reason == "" {
				reason = "user-identity reply rejected (" + res.Status + ")"
			}
			return res, fmt.Errorf("%s", reason)
		}
	}

	replyTarget := strings.TrimSpace(tgt.SourceRootMsgID)
	if replyTarget == "" {
		replyTarget = tgt.SourceMessageID
	}
	// Legacy direct OpenAPI user fallback ONLY when no Gateway SourceThreadReplier is attached.
	if replier == nil && wantIdentity != "bot" {
		if msgID, err := s.client.ReplyText(ctx, "user", replyTarget, clean, true); err == nil {
			return SourceThreadReplyResult{Status: "sent", Identity: "user", MessageID: msgID}, nil
		}
	}
	// Fallback: reply in-thread as Axon Bot (works whenever Axon Bot is in the target group).
	if hasInteractive && im != nil {
		card := cardRoot(
			"indigo",
			"Axon · 回复结论",
			fmt.Sprintf("响应 %s 指令", tgt.Trigger),
			"已完成",
			"green",
			markdownToCardElements(truncateStr(clean, 3200)),
		)
		if msgID, err := im.ReplyCard(ctx, "bot", replyTarget, card, true); err == nil {
			return SourceThreadReplyResult{Status: "sent", Identity: "bot", MessageID: msgID}, nil
		} else if replyTarget != tgt.SourceMessageID {
			if msgID2, err2 := im.ReplyCard(ctx, "bot", tgt.SourceMessageID, card, true); err2 == nil {
				return SourceThreadReplyResult{Status: "sent", Identity: "bot", MessageID: msgID2}, nil
			}
			return SourceThreadReplyResult{Status: "failed", Identity: "bot", Reason: err.Error()}, err
		} else {
			return SourceThreadReplyResult{Status: "failed", Identity: "bot", Reason: err.Error()}, err
		}
	}
	msgID, err := s.client.ReplyText(ctx, "bot", replyTarget, clean, true)
	if err != nil {
		return SourceThreadReplyResult{Status: "failed", Identity: "bot", Reason: err.Error()}, err
	}
	return SourceThreadReplyResult{Status: "sent", Identity: "bot", MessageID: msgID}, nil
}

// isSensitiveFeishuFilePath reports whether p points to a sensitive credential, key, or internal
// database/config file that must NEVER be uploaded to Feishu IM.
func isSensitiveFeishuFilePath(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" {
		return true
	}
	candidates := []string{filepath.Clean(p)}
	if eval, err := filepath.EvalSymlinks(p); err == nil && eval != "" {
		eval = filepath.Clean(eval)
		if eval != candidates[0] {
			candidates = append(candidates, eval)
		}
	}

	for _, cand := range candidates {
		slash := filepath.ToSlash(cand)
		lowerSlash := strings.ToLower(slash)
		base := strings.ToLower(filepath.Base(cand))
		ext := strings.ToLower(filepath.Ext(base))

		// Block sensitive private keys, certs, env files, and internal DB/token files by basename/ext.
		if base == ".env" || strings.HasPrefix(base, ".env.") ||
			base == "axon.db" || base == "axon.db-wal" || base == "axon.db-shm" ||
			base == "feishu_user_token.json" || base == "feishu_bindings.json" ||
			base == ".netrc" || base == ".npmrc" || base == ".pypirc" ||
			strings.HasPrefix(base, "id_rsa") || strings.HasPrefix(base, "id_ed25519") ||
			strings.HasPrefix(base, "id_ecdsa") || strings.HasPrefix(base, "id_dsa") ||
			ext == ".pem" || ext == ".key" || ext == ".p12" || ext == ".pfx" {
			return true
		}

		// Block sensitive system files.
		if lowerSlash == "/etc/shadow" || lowerSlash == "/etc/passwd" {
			return true
		}

		// Segment-level checks for credential directories & specific app configs.
		segs := strings.Split(slash, "/")
		for i, seg := range segs {
			lower := strings.ToLower(seg)
			switch lower {
			case ".ssh", ".aws", ".gnupg", ".kube":
				return true
			case ".axon":
				if i+1 < len(segs) {
					next := strings.ToLower(segs[i+1])
					if next == "config.json" || next == "axon.db" || next == "feishu_user_token.json" || next == "feishu_bindings.json" {
						return true
					}
				}
			case ".codex":
				if i+1 < len(segs) && strings.EqualFold(segs[i+1], "auth.json") {
					return true
				}
			}
		}
	}
	return false
}
