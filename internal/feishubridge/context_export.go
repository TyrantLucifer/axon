package feishubridge

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
)

type feishuImageRef struct {
	MessageID string
	FileKey   string
	FileName  string
}

type feishuContextReq struct {
	ChatID             string
	ChatName           string
	MessageID          string
	RootID             string
	ParentID           string
	ThreadID           string
	Task               string
	OwnerOpenID        string
	OwnerName          string
	MaxChatMessages    int
	SinceCreateMs      int64 // >0 on follow-up turns to fetch incremental new thread messages
	TriggerAttachments []lark.MessageAttachment
}

type feishuContextBundle struct {
	RootID          string
	ParentID        string
	ThreadID        string
	ScopeLabel      string
	QuotedLine      string
	Lines           []string
	BackgroundLines []string
	TranscriptPath  string
	ImageRefs       []feishuImageRef
	MessageCount    int
	LatestCreateMs  int64
}

// buildFeishuContextBundle is the single unified context collector for ALL Feishu group triggers
// (Bot WS /axon, Global Search /axon, @Axon mentions, /super, /review, and in-thread follow-ups).
// It accurately pulls Feishu thread messages (`container_id_type=thread`), root/quoted messages,
// expands merge_forward bundles, resolves known human names, and gathers image attachments.
func (b *Bridge) buildFeishuContextBundle(ctx context.Context, req feishuContextReq) feishuContextBundle {
	if req.OwnerOpenID != "" && req.OwnerName != "" {
		b.client.RememberUserName(req.OwnerOpenID, req.OwnerName)
	}
	b.client.WarmChatMemberNames(ctx, req.ChatID)

	rootID := strings.TrimSpace(req.RootID)
	parentID := strings.TrimSpace(req.ParentID)
	threadID := strings.TrimSpace(req.ThreadID)
	triggerAtts := append([]lark.MessageAttachment(nil), req.TriggerAttachments...)

	// Non-bot group messages discovered via search/v2/message don't include root_id/parent_id/thread_id;
	// resolve the trigger message directly so we NEVER miss that the user was inside a thread!
	var triggerCreateMs int64
	if req.MessageID != "" && (rootID == "" && threadID == "" && parentID == "") {
		if orig, err := b.client.GetMessageByID(ctx, "user", req.MessageID); err == nil {
			rootID = strings.TrimSpace(orig.RootID)
			parentID = strings.TrimSpace(orig.ParentID)
			threadID = strings.TrimSpace(orig.ThreadID)
			triggerCreateMs = parseCreateMsInt64(orig.CreateTime)
			if len(triggerAtts) == 0 && len(orig.Attachments) > 0 {
				triggerAtts = append(triggerAtts, orig.Attachments...)
			}
		}
	}

	out := feishuContextBundle{
		RootID:         rootID,
		ParentID:       parentID,
		ThreadID:       threadID,
		LatestCreateMs: triggerCreateMs,
	}

	seenImg := make(map[string]bool)
	addImage := func(msgID string, att lark.MessageAttachment) {
		if att.Type != "image" || msgID == "" || att.FileKey == "" || len(out.ImageRefs) >= 6 {
			return
		}
		k := msgID + ":" + att.FileKey
		if seenImg[k] {
			return
		}
		seenImg[k] = true
		out.ImageRefs = append(out.ImageRefs, feishuImageRef{
			MessageID: msgID,
			FileKey:   att.FileKey,
			FileName:  att.FileName,
		})
	}

	// Priority 1 images: attached directly to the trigger message itself.
	for _, att := range triggerAtts {
		addImage(req.MessageID, att)
	}

	formatMsgLine := func(m lark.ChatMessage, expandForwardBudget *int) string {
		content := strings.TrimSpace(m.Content)
		if m.MsgType == "merge_forward" && m.MessageID != "" && expandForwardBudget != nil && *expandForwardBudget > 0 {
			if expanded, cnt, err := b.client.ExpandMergeForward(ctx, m.MessageID); err == nil && cnt > 0 {
				*expandForwardBudget--
				content = expanded
			}
		}
		who := b.resolveFeishuSpeakerLabel(m, req.OwnerOpenID, req.OwnerName)
		ts := ""
		if t := parseCreateTimeMs(m.CreateTime); !t.IsZero() {
			ts = t.Local().Format("01-02 15:04") + " "
		}
		imgTag := ""
		imgCount := 0
		for _, att := range m.Attachments {
			if att.Type == "image" {
				imgCount++
			}
		}
		if imgCount > 0 && !strings.Contains(content, "[图片]") {
			imgTag = fmt.Sprintf(" [含 %d 张图片]", imgCount)
		}
		maxLen := 600
		if m.MsgType == "merge_forward" {
			maxLen = 2000
		}
		return fmt.Sprintf("- [%s%s] %s%s", ts, who, trimSnippet(content, maxLen), imgTag)
	}

	expandBudget := 3
	inThread := threadID != "" || rootID != ""
	var quotedMsg *lark.ChatMessage

	// If replying/quoting a specific message (either outside a thread or a specific reply inside a thread), fetch it.
	if parentID != "" && parentID != req.MessageID && parentID != rootID {
		if qm, err := b.client.GetMessageByID(ctx, "user", parentID); err == nil {
			quotedMsg = &qm
		} else if qm, err := b.client.GetMessageByID(ctx, "bot", parentID); err == nil {
			quotedMsg = &qm
		}
		if quotedMsg != nil {
			for _, att := range quotedMsg.Attachments {
				addImage(quotedMsg.MessageID, att)
			}
			out.QuotedLine = formatMsgLine(*quotedMsg, &expandBudget)
		}
	}

	if inThread {
		threadMsgs, err := b.client.ListThreadMessages(ctx, threadID, rootID, 120)
		if err != nil {
			// Feishu OpenAPI `container_id_type=thread` rejects non-Bot groups with 230002 even on user_access_token.
			// Fall back to user-authenticated chat timeline filtered to this thread + root message.
			if fallback := b.listThreadMessagesViaRecentChat(ctx, req.ChatID, threadID, rootID); len(fallback) > 0 {
				threadMsgs = fallback
				err = nil
			} else {
				log.Printf("warning: feishu ListThreadMessages failed (thread=%s root=%s): %v", threadID, rootID, err)
			}
		}

		// Warm user names from group recent mentions too if thread had unknown sender IDs.
		seenMsgIDs := make(map[string]bool, len(threadMsgs))
		var kept []lark.ChatMessage
		for _, m := range threadMsgs {
			if m.MessageID == req.MessageID {
				if ms := parseCreateMsInt64(m.CreateTime); ms > out.LatestCreateMs {
					out.LatestCreateMs = ms
				}
				continue
			}
			if ms := parseCreateMsInt64(m.CreateTime); ms > out.LatestCreateMs {
				out.LatestCreateMs = ms
			}
			if req.SinceCreateMs > 0 {
				if ms := parseCreateMsInt64(m.CreateTime); ms > 0 && ms <= req.SinceCreateMs {
					continue
				}
			}
			seenMsgIDs[m.MessageID] = true
			kept = append(kept, m)
		}

		// Collect images from thread root first, then newest thread messages.
		if len(kept) > 0 {
			for _, att := range kept[0].Attachments {
				addImage(kept[0].MessageID, att)
			}
			for i := len(kept) - 1; i >= 1 && len(out.ImageRefs) < 6; i-- {
				for _, att := range kept[i].Attachments {
					addImage(kept[i].MessageID, att)
				}
			}
		}

		for _, m := range kept {
			out.Lines = append(out.Lines, formatMsgLine(m, &expandBudget))
		}
		if req.SinceCreateMs > 0 {
			out.ScopeLabel = "当前话题新增回复"
		} else {
			out.ScopeLabel = "当前话题"
		}
		out.MessageCount = len(out.Lines)

		// On first turn: if user asked for full group history (>50) OR thread is very short (<=4 msgs),
		// also pull group timeline context so short 1-message threads & full-group summaries never miss context!
		if req.SinceCreateMs == 0 && (req.MaxChatMessages > 50 || len(kept) <= 4) {
			bgLimit := 12
			if req.MaxChatMessages > 50 {
				bgLimit = req.MaxChatMessages
			}
			chatMsgs, cErr := b.client.ListRecentChatMessages(ctx, req.ChatID, bgLimit+4)
			if cErr == nil && len(chatMsgs) > 0 {
				// Re-resolve speaker names in thread lines now that recent group mentions have populated client.userNames!
				out.Lines = out.Lines[:0]
				for _, m := range kept {
					out.Lines = append(out.Lines, formatMsgLine(m, &expandBudget))
				}
				// Reverse newest-first -> chronological order, skipping duplicates already in thread.
				for i := len(chatMsgs) - 1; i >= 0; i-- {
					m := chatMsgs[i]
					if m.MessageID == req.MessageID || seenMsgIDs[m.MessageID] {
						continue
					}
					out.BackgroundLines = append(out.BackgroundLines, formatMsgLine(m, &expandBudget))
				}
				if len(out.BackgroundLines) > 80 {
					if p, wErr := b.writeGroupTranscriptFile(req.ChatID, req.ChatName, out.BackgroundLines); wErr == nil {
						out.TranscriptPath = p
					}
				}
			}
		}
	} else {
		// Top-level group message (not inside a thread)
		limit := req.MaxChatMessages
		if limit <= 0 {
			limit = 30
		}
		chatMsgs, err := b.client.ListRecentChatMessages(ctx, req.ChatID, limit+4)
		if err != nil {
			log.Printf("warning: feishu ListRecentChatMessages failed (chat=%s): %v", req.ChatID, err)
		}
		var picked []lark.ChatMessage
		for _, m := range chatMsgs {
			if m.MessageID == req.MessageID {
				if ms := parseCreateMsInt64(m.CreateTime); ms > out.LatestCreateMs {
					out.LatestCreateMs = ms
				}
				continue
			}
			picked = append(picked, m)
			if len(picked) >= limit {
				break
			}
		}
		// Pick images from the most recent messages (picked is newest-first).
		for i := 0; i < len(picked) && i < 10 && len(out.ImageRefs) < 6; i++ {
			for _, att := range picked[i].Attachments {
				addImage(picked[i].MessageID, att)
			}
		}
		// Reverse to chronological order.
		for i := len(picked) - 1; i >= 0; i-- {
			m := picked[i]
			if ms := parseCreateMsInt64(m.CreateTime); ms > out.LatestCreateMs {
				out.LatestCreateMs = ms
			}
			out.Lines = append(out.Lines, formatMsgLine(m, &expandBudget))
		}
		if len(out.Lines) > 80 {
			if p, wErr := b.writeGroupTranscriptFile(req.ChatID, req.ChatName, out.Lines); wErr == nil {
				out.TranscriptPath = p
			}
		}
		if out.QuotedLine != "" {
			out.ScopeLabel = "被引用消息 + 群近期消息"
		} else {
			out.ScopeLabel = "群近期消息"
		}
		out.MessageCount = len(out.Lines)
	}

	if out.LatestCreateMs == 0 {
		out.LatestCreateMs = time.Now().UTC().UnixMilli()
	}
	return out
}

func (b *Bridge) resolveFeishuSpeakerLabel(m lark.ChatMessage, ownerOpenID, ownerName string) string {
	sid := strings.TrimSpace(m.SenderID)
	if sid != "" && ownerOpenID != "" && sid == ownerOpenID {
		if ownerName != "" {
			return ownerName + "（我）"
		}
		return "我"
	}
	if name := strings.TrimSpace(m.SenderName); name != "" {
		return name
	}
	if resolved := b.client.ResolveUserName(sid); resolved != "" {
		return resolved
	}
	if m.SenderType == "app" {
		return "机器人通知"
	}
	if sid != "" {
		short := sid
		if len(short) > 10 {
			short = short[len(short)-6:]
		}
		return "成员(" + short + ")"
	}
	return "群成员"
}

func (b *Bridge) downloadAndSaveFeishuImages(ctx context.Context, sessionID string, refs []feishuImageRef) []core.Attachment {
	if sessionID == "" || len(refs) == 0 {
		return nil
	}
	var saved []core.Attachment
	for idx, ref := range refs {
		data, dlName, err := b.client.DownloadMessageResource(ctx, ref.MessageID, ref.FileKey, "image")
		if err != nil || len(data) == 0 {
			log.Printf("warning: feishu context image download failed (msg=%s key=%s): %v", ref.MessageID, ref.FileKey, err)
			continue
		}
		name := strings.TrimSpace(ref.FileName)
		if name == "" || name == "image.png" || strings.HasPrefix(name, "post_image_") {
			if dlName != "" {
				name = fmt.Sprintf("feishu_ctx_%d_%s", idx+1, dlName)
			} else {
				name = fmt.Sprintf("feishu_ctx_%d.png", idx+1)
			}
		}
		if att, saveErr := b.mgr.SaveSessionAttachment(ctx, sessionID, name, data); saveErr == nil {
			saved = append(saved, att)
		}
	}
	return saved
}

func (b *Bridge) fetchRecentGroupContext(ctx context.Context, chatID, excludeMsgID string, maxCount int) []string {
	if strings.TrimSpace(chatID) == "" || maxCount <= 0 {
		return nil
	}
	msgs, err := b.client.ListRecentChatMessages(ctx, chatID, maxCount+4)
	if err != nil || len(msgs) == 0 {
		return nil
	}
	// ListRecentChatMessages returns newest-first; take preceding messages excluding the trigger message, then reverse chronologically.
	var picked []lark.ChatMessage
	for _, m := range msgs {
		if m.MessageID == excludeMsgID {
			continue
		}
		if strings.TrimSpace(m.Content) == "" {
			continue
		}
		picked = append(picked, m)
		if len(picked) >= maxCount {
			break
		}
	}
	lines := make([]string, 0, len(picked))
	for i := len(picked) - 1; i >= 0; i-- {
		m := picked[i]
		who := strings.TrimSpace(m.SenderName)
		if who == "" {
			if m.SenderType == "app" {
				who = "系统机器人"
			} else if m.SenderID != "" {
				short := m.SenderID
				if len(short) > 10 {
					short = short[len(short)-6:]
				}
				who = "成员(" + short + ")"
			} else {
				who = "群成员"
			}
		}
		ts := ""
		if t := parseCreateTimeMs(m.CreateTime); !t.IsZero() {
			ts = t.Local().Format("01-02 15:04") + " "
		}
		lines = append(lines, fmt.Sprintf("- [%s%s] %s", ts, who, trimSnippet(m.Content, 400)))
	}
	return lines
}

func (b *Bridge) writeGroupTranscriptFile(chatID, chatName string, lines []string) (string, error) {
	dir := filepath.Join(b.dataDir, "feishu_exports")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	safeChat := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, chatID)
	if safeChat == "" {
		safeChat = "chat"
	}
	filePath := filepath.Join(dir, fmt.Sprintf("%s_%s.txt", safeChat, time.Now().Format("20060102_150405")))
	var buf strings.Builder
	fmt.Fprintf(&buf, "# 飞书群聊天记录导出\n# 群名称：%s\n# 群 ID：%s\n# 消息总数：%d 条（按时间正序）\n\n",
		chatName, chatID, len(lines))
	for _, line := range lines {
		buf.WriteString(line + "\n")
	}
	if err := os.WriteFile(filePath, []byte(buf.String()), 0o600); err != nil {
		return "", err
	}
	return filePath, nil
}

func parseCreateMsInt64(raw string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	if n < 1e11 {
		return n * 1000
	}
	return n
}

func parseCreateTimeMs(raw string) time.Time {
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}
	}
	if n > 1e11 {
		return time.UnixMilli(n).UTC()
	}
	return time.Unix(n, 0).UTC()
}

func trimSnippet(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "..."
}

func buildUnifiedGroupPrompt(chatID, chatName, triggerLabel, task string, bundle feishuContextBundle, isSuperTarget, isFollowup, isPrivateReply bool) string {
	var b strings.Builder
	if isFollowup {
		fmt.Fprintf(&b, "【来源：飞书群「%s」（chat_id: `%s`）· 话题内续聊追问】\n", chatName, chatID)
	} else {
		fmt.Fprintf(&b, "【来源：飞书群「%s」（chat_id: `%s`）· 指令 `%s`】\n", chatName, chatID, triggerLabel)
	}
	fmt.Fprintf(&b, "我的需求：%s\n", task)

	if bundle.QuotedLine != "" {
		fmt.Fprintf(&b, "\n【被直接引用的原消息】\n%s\n", bundle.QuotedLine)
	}

	if len(bundle.Lines) > 0 {
		if bundle.TranscriptPath != "" && len(bundle.BackgroundLines) == 0 {
			fmt.Fprintf(&b, "\n%s已完整拉取（共 **%d** 条，按时间正序）并落盘至：`%s`\n", bundle.ScopeLabel, len(bundle.Lines), bundle.TranscriptPath)
			previewStart := len(bundle.Lines) - 25
			if previewStart < 0 {
				previewStart = 0
			}
			fmt.Fprintf(&b, "\n最新 %d 条预览（完整 %d 条请直接读取上述文件，切勿只看预览）：\n", len(bundle.Lines)-previewStart, len(bundle.Lines))
			for _, line := range bundle.Lines[previewStart:] {
				b.WriteString(line + "\n")
			}
		} else {
			fmt.Fprintf(&b, "\n【%s（共 %d 条，按时间正序）】\n", bundle.ScopeLabel, len(bundle.Lines))
			for _, line := range bundle.Lines {
				b.WriteString(line + "\n")
			}
		}
	} else if isFollowup {
		b.WriteString("\n（自上一轮回复以来，本话题暂无其他新发言，请基于当前对话上下文直接回答。）\n")
	}

	if len(bundle.BackgroundLines) > 0 {
		if bundle.TranscriptPath != "" {
			fmt.Fprintf(&b, "\n【附：该群完整历史记录（共 %d 条，已落盘至 `%s`）】\n", len(bundle.BackgroundLines), bundle.TranscriptPath)
			previewStart := len(bundle.BackgroundLines) - 15
			if previewStart < 0 {
				previewStart = 0
			}
			for _, line := range bundle.BackgroundLines[previewStart:] {
				b.WriteString(line + "\n")
			}
		} else {
			fmt.Fprintf(&b, "\n【附：该群近期背景消息（共 %d 条，按时间正序）】\n", len(bundle.BackgroundLines))
			for _, line := range bundle.BackgroundLines {
				b.WriteString(line + "\n")
			}
		}
	}

	if isSuperTarget {
		b.WriteString("\n请由你（Axon Core 中枢主脑）自主判断如何处理：\n" +
			"- 若为讨论总结、点评或问答，请紧扣当前话题内容（及附带的图片/引用记录）给出精准简明结论；\n" +
			"- 若涉及排查故障、审查 MR、改代码或深入调研，可调用 `axon super spawn` 派后台专家并发执行，并汇总汇报与决策卡；\n" +
			"- 严禁调用外部工具往原飞书群另发消息，当前通道会自动将你的回复渲染至卡片。")
	} else if isPrivateReply {
		b.WriteString("\n请紧扣上方当前话题内容（如有附带图片请务必仔细查看图片内容）直接、精准地完成我的需求；本轮为私密模式（--private），回复仅私密展示在个人 Workspace/私聊中，严禁调用外部工具往原飞书群或私聊发送消息。")
	} else {
		b.WriteString("\n请紧扣上方当前话题内容（如有附带图片请务必仔细查看图片内容）直接、精准地完成我的需求；严禁调用外部工具往原飞书群另发消息，当前通道会自动将你的回复实时渲染至原话题卡片。")
	}
	return b.String()
}

// listThreadMessagesViaRecentChat reconstructs thread messages in chronological order using
// user-authenticated ListRecentChatMessages when Feishu OpenAPI rejects `container_id_type=thread`
// with 230002 ("Bot/User can NOT be out of the chat") in non-Bot groups.
func (b *Bridge) listThreadMessagesViaRecentChat(ctx context.Context, chatID, threadID, rootID string) []lark.ChatMessage {
	chatID = strings.TrimSpace(chatID)
	threadID = strings.TrimSpace(threadID)
	rootID = strings.TrimSpace(rootID)
	if b.client == nil || chatID == "" || (threadID == "" && rootID == "") {
		return nil
	}
	recent, err := b.client.ListRecentChatMessages(ctx, chatID, 50)
	if err != nil {
		return nil
	}
	var matched []lark.ChatMessage
	hasRoot := false
	for i := len(recent) - 1; i >= 0; i-- {
		m := recent[i]
		mThread := strings.TrimSpace(m.ThreadID)
		mRoot := strings.TrimSpace(m.RootID)
		mID := strings.TrimSpace(m.MessageID)
		if (threadID != "" && mThread == threadID) || (rootID != "" && (mRoot == rootID || mID == rootID)) {
			matched = append(matched, m)
			if rootID != "" && mID == rootID {
				hasRoot = true
			}
		}
	}
	if rootID != "" && !hasRoot {
		if rm, gErr := b.client.GetMessageByID(ctx, "user", rootID); gErr == nil && strings.TrimSpace(rm.MessageID) != "" {
			matched = append([]lark.ChatMessage{rm}, matched...)
		}
	}
	return matched
}
