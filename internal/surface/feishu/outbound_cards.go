package feishu

import (
	"context"
	"fmt"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
)

// OutboundApprovalHandler is the narrow surface contract for confirming or rejecting
// pending outbound Feishu messages from interactive approval cards (A2 compliant).
type OutboundApprovalHandler interface {
	ApproveOutbound(ctx context.Context, approvalID, actor string) (core.OutboundSendResult, core.OutboundApproval, error)
	RejectOutbound(ctx context.Context, approvalID, actor, reason string) (core.OutboundApproval, error)
}

// SetOutboundApprover attaches an outbound approval callback handler to the Feishu Surface.
func (s *Surface) SetOutboundApprover(h OutboundApprovalHandler) {
	s.mu.Lock()
	s.outboundApprover = h
	s.mu.Unlock()
}

func (s *Surface) getOutboundApprover() OutboundApprovalHandler {
	s.mu.RLock()
	h := s.outboundApprover
	s.mu.RUnlock()
	return h
}

// NotifyOutboundApproval sends an interactive approval card strictly to the verified owner's DM.
func (s *Surface) NotifyOutboundApproval(ctx context.Context, apv core.OutboundApproval) (string, error) {
	receiveType, receiveID, err := s.pickTodoDMTarget()
	if err != nil {
		return "", err
	}
	card := buildOutboundApprovalCard(apv, "", "")
	if im, ok := s.interactive(); ok {
		return im.SendCard(ctx, "bot", receiveType, receiveID, card)
	}
	preview := core.OutboundContentPreview(apv.Request, 160)
	text := fmt.Sprintf("[Axon 外发审批 %s]\n身份: %s\n目标: %s (%s)\n内容: %s\n请使用 axon feishu outbound approve %s 确认发送。",
		apv.ID, apv.Identity, apv.TargetName, apv.TargetID, preview, apv.ID)
	return s.client.SendText(ctx, "bot", receiveType, receiveID, text)
}

func (s *Surface) handleOutboundCardAction(ctx context.Context, ev lark.CardActionEvent, action string) (*lark.CardActionResult, bool) {
	if action != "outbound_approve" && action != "outbound_reject" {
		return nil, false
	}
	// Strict owner verification (fail-closed if ownerOpenID is empty).
	if !s.isVerifiedTodoOwner(ev.OperatorOpenID) {
		return &lark.CardActionResult{
			ToastType: "warning",
			ToastText: "仅已绑定的 Owner 可审批外发消息",
		}, true
	}
	handler := s.getOutboundApprover()
	if handler == nil {
		return &lark.CardActionResult{
			ToastType: "error",
			ToastText: "外发审批服务未就绪",
		}, true
	}
	approvalID, _ := ev.Value["approval_id"].(string)
	approvalID = strings.TrimSpace(approvalID)
	if approvalID == "" {
		return &lark.CardActionResult{
			ToastType: "error",
			ToastText: "缺少审批单号",
		}, true
	}

	switch action {
	case "outbound_approve":
		res, apv, err := handler.ApproveOutbound(ctx, approvalID, ev.OperatorOpenID)
		if err != nil {
			toast := "审批发送失败：" + err.Error()
			if apv.ID != "" {
				return &lark.CardActionResult{
					ToastType: "warning",
					ToastText: toast,
					Card:      buildOutboundApprovalCard(apv, apv.Status, err.Error()),
				}, true
			}
			return &lark.CardActionResult{ToastType: "error", ToastText: toast}, true
		}
		if res.Status == core.OutboundStatusSent {
			return &lark.CardActionResult{
				ToastType: "success",
				ToastText: "已发送（" + res.MessageID + "）",
				Card:      buildOutboundApprovalCard(apv, core.OutboundStatusSent, ""),
			}, true
		}
		return &lark.CardActionResult{
			ToastType: "warning",
			ToastText: "未发送：" + res.Message,
			Card:      buildOutboundApprovalCard(apv, res.Status, res.Message),
		}, true

	case "outbound_reject":
		apv, err := handler.RejectOutbound(ctx, approvalID, ev.OperatorOpenID, "owner clicked cancel on Feishu card")
		if err != nil {
			if apv.ID != "" {
				return &lark.CardActionResult{
					ToastType: "warning",
					ToastText: "取消失败：" + err.Error(),
					Card:      buildOutboundApprovalCard(apv, apv.Status, err.Error()),
				}, true
			}
			return &lark.CardActionResult{ToastType: "error", ToastText: "取消失败：" + err.Error()}, true
		}
		return &lark.CardActionResult{
			ToastType: "info",
			ToastText: "已取消发送",
			Card:      buildOutboundApprovalCard(apv, core.OutboundStatusRejected, ""),
		}, true
	}
	return nil, false
}

func buildOutboundApprovalCard(apv core.OutboundApproval, stateOverride, errMsg string) map[string]any {
	state := strings.TrimSpace(stateOverride)
	if state == "" {
		state = apv.Status
	}
	if state == "" {
		state = core.OutboundStatusPendingApproval
	}

	isUser := apv.Identity == core.OutboundIdentityUser
	headerTemplate := "blue"
	titleText := "🤖 Axon 机器人代发确认"
	if isUser {
		headerTemplate = "orange"
		titleText = "👤 本人身份外发高危确认"
	}
	subtitle := "请核对目标与正文后点击确认"

	switch state {
	case core.OutboundStatusSent:
		headerTemplate = "green"
		titleText = "✅ 外发消息已发送"
		subtitle = "Message ID: " + apv.SentMessageID
	case core.OutboundStatusRejected:
		headerTemplate = "grey"
		titleText = "🚫 外发消息已取消"
		subtitle = "未发送任何内容"
	case core.OutboundStatusExpired:
		headerTemplate = "grey"
		titleText = "⌛ 外发审批已过期"
		subtitle = "审批已超过 15 分钟有效期"
	case core.OutboundStatusBlocked, core.OutboundStatusFailed:
		headerTemplate = "red"
		titleText = "❌ 外发消息未成功"
		if errMsg != "" {
			subtitle = errMsg
		} else if apv.ErrorMessage != "" {
			subtitle = apv.ErrorMessage
		}
	}

	targetDisplay := apv.TargetID
	if strings.TrimSpace(apv.TargetName) != "" && apv.TargetName != apv.TargetID {
		targetDisplay = fmt.Sprintf("**%s** (`%s`)", apv.TargetName, apv.TargetID)
	} else if targetDisplay != "" {
		targetDisplay = "`" + targetDisplay + "`"
	} else if apv.Request.ReplyToMsgID != "" {
		targetDisplay = "回复消息 `" + apv.Request.ReplyToMsgID + "`"
	}

	identityLabel := "🤖 Axon 机器人 (`bot`)"
	if isUser {
		identityLabel = "👤 **你的本人身份 (`user`)**"
	}

	sourceLabel := apv.CallerType
	if apv.CallerSessionTitle != "" {
		sourceLabel = fmt.Sprintf("%s · %s", apv.CallerType, apv.CallerSessionTitle)
	} else if apv.CallerSessionID != "" {
		sourceLabel = fmt.Sprintf("%s · `%s`", apv.CallerType, apv.CallerSessionID)
	}

	var metaLines []string
	metaLines = append(metaLines,
		fmt.Sprintf("- **发送身份**：%s", identityLabel),
		fmt.Sprintf("- **目标**：%s", targetDisplay),
		fmt.Sprintf("- **格式**：`%s`", apv.Request.Format),
		fmt.Sprintf("- **来源**：%s", sourceLabel),
	)
	if apv.Request.ReplyToMsgID != "" {
		threadHint := ""
		if apv.Request.ReplyInThread {
			threadHint = "（话题内）"
		}
		metaLines = append(metaLines, fmt.Sprintf("- **引用回复**：`%s`%s", apv.Request.ReplyToMsgID, threadHint))
	}
	if strings.TrimSpace(apv.Reason) != "" {
		metaLines = append(metaLines, fmt.Sprintf("- **原因**：%s", apv.Reason))
	}
	shortHash := apv.PayloadSHA256
	if len(shortHash) > 12 {
		shortHash = shortHash[:12]
	}
	metaLines = append(metaLines, fmt.Sprintf("- **审批单号**：`%s`（摘要 `%s`）", apv.ID, shortHash))

	preview := core.OutboundContentPreview(apv.Request, 600)
	elements := []any{
		map[string]any{
			"tag":     "markdown",
			"content": strings.Join(metaLines, "\n"),
		},
		map[string]any{
			"tag": "hr",
		},
		map[string]any{
			"tag":     "markdown",
			"content": "**内容预览**\n" + preview,
		},
	}

	if state == core.OutboundStatusPendingApproval {
		elements = append(elements, map[string]any{
			"tag":                "column_set",
			"flex_mode":          "none",
			"horizontal_spacing": "8px",
			"columns": []any{
				map[string]any{
					"tag":   "column",
					"width": "auto",
					"elements": []any{
						map[string]any{
							"tag":  "button",
							"type": "primary_filled",
							"size": "small",
							"text": map[string]any{"tag": "plain_text", "content": "✅ 确认发送"},
							"behaviors": []any{
								map[string]any{
									"type": "callback",
									"value": map[string]any{
										"action":      "outbound_approve",
										"approval_id": apv.ID,
									},
								},
							},
						},
					},
				},
				map[string]any{
					"tag":   "column",
					"width": "auto",
					"elements": []any{
						map[string]any{
							"tag":  "button",
							"type": "danger",
							"size": "small",
							"text": map[string]any{"tag": "plain_text", "content": "❌ 取消"},
							"behaviors": []any{
								map[string]any{
									"type": "callback",
									"value": map[string]any{
										"action":      "outbound_reject",
										"approval_id": apv.ID,
									},
								},
							},
						},
					},
				},
			},
		})
	} else {
		footer := fmt.Sprintf("终态：`%s`", state)
		if apv.SentMessageID != "" {
			footer += fmt.Sprintf(" · 回执：`%s`", apv.SentMessageID)
		}
		if errMsg != "" {
			footer += "\n原因：" + errMsg
		} else if apv.ErrorMessage != "" && state != core.OutboundStatusSent {
			footer += "\n原因：" + apv.ErrorMessage
		}
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": footer,
		})
	}

	return map[string]any{
		"schema": "2.0",
		"config": map[string]any{"update_multi": true, "width_mode": "default"},
		"header": map[string]any{
			"title":    map[string]any{"tag": "plain_text", "content": titleText},
			"subtitle": map[string]any{"tag": "plain_text", "content": subtitle},
			"template": headerTemplate,
		},
		"body": map[string]any{
			"direction":        "vertical",
			"padding":          "12px 14px 16px 14px",
			"vertical_spacing": "10px",
			"elements":         elements,
		},
	}
}
