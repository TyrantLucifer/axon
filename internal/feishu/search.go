package feishu

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrSearchScopeMissing indicates the user OAuth token lacks the `search:message` scope.
var ErrSearchScopeMissing = errors.New("feishu search:message scope missing")

// SearchMyRecentMessageIDs queries Feishu's user-scoped global message search
// (`POST /open-apis/search/v2/message`) across ALL chats the owner belongs to (no whitelist needed)
// and returns raw message_ids in newest-first order so callers can deduplicate before hydrating.
// An empty query matches all recent text/post messages sent by ownerOpenID since `since`.
func (c *Client) SearchMyRecentMessageIDs(ctx context.Context, ownerOpenID, query string, since time.Time, limit int) ([]string, error) {
	ownerOpenID = strings.TrimSpace(ownerOpenID)
	if ownerOpenID == "" {
		return nil, errors.New("owner_open_id is required for global message search")
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > 30 {
		limit = 30
	}
	token, err := c.getUserAccessToken(ctx)
	if err != nil || token == "" {
		return nil, errors.New("user oauth token not ready")
	}
	if err := c.Limiter.Wait(ctx); err != nil {
		return nil, err
	}

	reqBody := map[string]any{
		"query":         strings.TrimSpace(query),
		"from_ids":      []string{ownerOpenID},
		"from_types":    []string{"user"},
		"message_types": []string{"text", "post"},
	}
	if !since.IsZero() {
		reqBody["start_time"] = strconv.FormatInt(since.Unix(), 10)
	}

	path := fmt.Sprintf("/open-apis/search/v2/message?user_id_type=open_id&page_size=%d", limit)
	var rawResp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Items []any `json:"items"`
		} `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodPost, path, token, reqBody, &rawResp); err != nil {
		return nil, err
	}
	if rawResp.Code != 0 {
		if isMissingScopeCode(rawResp.Code, rawResp.Msg) {
			return nil, fmt.Errorf("%w (code=%d: %s)", ErrSearchScopeMissing, rawResp.Code, rawResp.Msg)
		}
		return nil, fmt.Errorf("feishu search/v2/message error %d: %s", rawResp.Code, rawResp.Msg)
	}

	var msgIDs []string
	for _, item := range rawResp.Data.Items {
		switch v := item.(type) {
		case string:
			if id := strings.TrimSpace(v); id != "" {
				msgIDs = append(msgIDs, id)
			}
		case map[string]any:
			if id, _ := v["message_id"].(string); strings.TrimSpace(id) != "" {
				msgIDs = append(msgIDs, strings.TrimSpace(id))
			}
		}
	}
	return msgIDs, nil
}

// SearchMyRecentMessages queries Feishu's user-scoped global message search and hydrates each hit
// via GetMessageByID so callers receive full content, chat_id, and chat_name.
func (c *Client) SearchMyRecentMessages(ctx context.Context, ownerOpenID, query string, since time.Time, limit int) ([]ChatMessage, error) {
	msgIDs, err := c.SearchMyRecentMessageIDs(ctx, ownerOpenID, query, since, limit)
	if err != nil || len(msgIDs) == 0 {
		return nil, err
	}

	out := make([]ChatMessage, 0, len(msgIDs))
	for _, mid := range msgIDs {
		msg, err := c.GetMessageByID(ctx, "user", mid)
		if err != nil {
			continue
		}
		if strings.TrimSpace(msg.Content) == "" {
			continue
		}
		out = append(out, msg)
	}
	return out, nil
}

// AddReaction adds an emoji reaction (e.g. "EYES", "OnIt", "DONE") to a Feishu message.
// Returns the created reaction_id so callers can remove it once processing finishes.
func (c *Client) AddReaction(ctx context.Context, identity, messageID, emojiType string) (string, error) {
	messageID = strings.TrimSpace(messageID)
	emojiType = strings.TrimSpace(emojiType)
	if messageID == "" || emojiType == "" {
		return "", errors.New("message_id and emoji_type are required")
	}
	if err := c.Limiter.Wait(ctx); err != nil {
		return "", err
	}
	token, err := c.tokenForIdentity(ctx, identity)
	if err != nil || token == "" {
		return "", fmt.Errorf("feishu token unavailable for reaction (%s): %v", identity, err)
	}
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/reactions"
	reqBody := map[string]any{
		"reaction_type": map[string]string{
			"emoji_type": emojiType,
		},
	}
	var resp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			ReactionID string `json:"reaction_id"`
		} `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodPost, path, token, reqBody, &resp); err != nil {
		return "", err
	}
	if resp.Code != 0 {
		return "", fmt.Errorf("feishu add reaction error %d: %s", resp.Code, resp.Msg)
	}
	return strings.TrimSpace(resp.Data.ReactionID), nil
}

// DeleteReaction removes a previously added emoji reaction from a Feishu message.
func (c *Client) DeleteReaction(ctx context.Context, identity, messageID, reactionID string) error {
	messageID = strings.TrimSpace(messageID)
	reactionID = strings.TrimSpace(reactionID)
	if messageID == "" || reactionID == "" {
		return nil
	}
	if err := c.Limiter.Wait(ctx); err != nil {
		return err
	}
	token, err := c.tokenForIdentity(ctx, identity)
	if err != nil || token == "" {
		return fmt.Errorf("feishu token unavailable for delete reaction (%s): %v", identity, err)
	}
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/reactions/" + url.PathEscape(reactionID)
	var resp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := c.doJSON(ctx, http.MethodDelete, path, token, nil, &resp); err != nil {
		return err
	}
	if resp.Code != 0 {
		return fmt.Errorf("feishu delete reaction error %d: %s", resp.Code, resp.Msg)
	}
	return nil
}

// GetMessageByID fetches a single message's full details via GET /open-apis/im/v1/messages/{message_id}.
func (c *Client) GetMessageByID(ctx context.Context, identity, messageID string) (ChatMessage, error) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return ChatMessage{}, errors.New("message_id is required")
	}
	if err := c.Limiter.Wait(ctx); err != nil {
		return ChatMessage{}, err
	}
	token, err := c.tokenForIdentity(ctx, identity)
	if err != nil || token == "" {
		if identity == "user" {
			token, err = c.getTenantAccessToken(ctx)
		}
		if err != nil || token == "" {
			return ChatMessage{}, err
		}
	}

	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "?user_id_type=open_id"
	var resp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Items []imMessageItem `json:"items"`
		} `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, token, nil, &resp); err != nil {
		return ChatMessage{}, err
	}
	if resp.Code != 0 {
		return ChatMessage{}, fmt.Errorf("feishu get message error %d: %s", resp.Code, resp.Msg)
	}
	for _, it := range resp.Data.Items {
		if it.MessageID == messageID || len(resp.Data.Items) == 1 {
			if it.Deleted {
				return ChatMessage{}, errors.New("message deleted")
			}
			for _, m := range it.Mentions {
				c.RememberUserName(m.ID, m.Name)
			}
			atts := extractMessageAttachments(it.MsgType, it.Body.Content)
			text, mentionedIDs := decodeMessageItem(it)
			isCard := strings.EqualFold(strings.TrimSpace(it.MsgType), "interactive")
			if (!isCard && text == "" && len(atts) == 0) || isRecalledPlaceholder(text) {
				return ChatMessage{}, errors.New("empty or recalled message")
			}
			if text == "" && len(atts) > 0 {
				text = "[图片]"
			}
			chatName := ""
			if it.ChatID != "" {
				chatName = c.ResolveChatName(ctx, it.ChatID)
			}
			senderName := c.ResolveUserName(it.Sender.ID)
			if senderName == "" && it.Sender.SenderType == "app" {
				senderName = "机器人通知"
			}
			return ChatMessage{
				MessageID:        it.MessageID,
				ChatID:           it.ChatID,
				ChatName:         chatName,
				RootID:           it.RootID,
				ParentID:         it.ParentID,
				ThreadID:         it.ThreadID,
				SenderName:       senderName,
				SenderID:         it.Sender.ID,
				SenderType:       it.Sender.SenderType,
				MsgType:          it.MsgType,
				Content:          text,
				Attachments:      atts,
				MentionedOpenIDs: mentionedIDs,
				CreateTime:       it.CreateTime,
			}, nil
		}
	}
	return ChatMessage{}, errors.New("message not found")
}

// ListThreadMessages fetches all messages inside a Feishu thread (`container_id_type=thread`) in chronological order.
// It tries bot token first (which includes the root message) and falls back to user token (for non-bot groups),
// always prepending rootMsgID via GetMessageByID when omitted by the user endpoint.
func (c *Client) ListThreadMessages(ctx context.Context, threadID, rootMsgID string, limit int) ([]ChatMessage, error) {
	threadID = strings.TrimSpace(threadID)
	rootMsgID = strings.TrimSpace(rootMsgID)
	if threadID == "" && rootMsgID == "" {
		return nil, errors.New("thread_id or root_msg_id is required")
	}
	if limit <= 0 {
		limit = 100
	}
	creds := c.Credentials()

	fetchPage := func(token, pageToken string, pageSize int) ([]imMessageItem, bool, string, error) {
		if err := c.Limiter.Wait(ctx); err != nil {
			return nil, false, "", err
		}
		path := fmt.Sprintf("/open-apis/im/v1/messages?container_id_type=thread&container_id=%s&sort_type=ByCreateTimeAsc&page_size=%d",
			url.QueryEscape(threadID), pageSize)
		if pageToken != "" {
			path += "&page_token=" + url.QueryEscape(pageToken)
		}
		var resp struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				HasMore   bool            `json:"has_more"`
				PageToken string          `json:"page_token"`
				Items     []imMessageItem `json:"items"`
			} `json:"data"`
		}
		if err := c.doJSON(ctx, http.MethodGet, path, token, nil, &resp); err != nil {
			return nil, false, "", err
		}
		if resp.Code != 0 {
			return nil, false, "", fmt.Errorf("feishu list thread messages error %d: %s", resp.Code, resp.Msg)
		}
		return resp.Data.Items, resp.Data.HasMore, strings.TrimSpace(resp.Data.PageToken), nil
	}

	var rawItems []imMessageItem
	if threadID != "" {
		btok, _ := c.getTenantAccessToken(ctx)
		utok, _ := c.getUserAccessToken(ctx)
		tokens := []string{}
		if btok != "" {
			tokens = append(tokens, btok)
		}
		if utok != "" {
			tokens = append(tokens, utok)
		}
		var lastErr error
		for _, tok := range tokens {
			var collected []imMessageItem
			pageToken := ""
			ok := true
			for len(collected) < limit {
				ps := limit - len(collected)
				if ps > 50 {
					ps = 50
				}
				items, hasMore, nextTok, err := fetchPage(tok, pageToken, ps)
				if err != nil {
					lastErr = err
					ok = len(collected) > 0
					break
				}
				collected = append(collected, items...)
				if !hasMore || nextTok == "" || len(items) == 0 {
					break
				}
				pageToken = nextTok
			}
			if ok && (len(collected) > 0 || lastErr == nil) {
				rawItems = collected
				lastErr = nil
				break
			}
		}
		if len(rawItems) == 0 && lastErr != nil && rootMsgID == "" {
			return nil, lastErr
		}
	}

	out := make([]ChatMessage, 0, len(rawItems)+1)
	seen := make(map[string]bool, len(rawItems)+1)
	hasRoot := false
	for _, it := range rawItems {
		if it.Deleted {
			continue
		}
		if it.MessageID != "" {
			if seen[it.MessageID] {
				continue
			}
			seen[it.MessageID] = true
			if rootMsgID != "" && it.MessageID == rootMsgID {
				hasRoot = true
			}
		}
		// Skip Axon's own bot cards in thread history so we don't bloat context with card JSON.
		if it.Sender.SenderType == "app" && creds.AppID != "" && it.Sender.ID == creds.AppID {
			continue
		}
		for _, m := range it.Mentions {
			c.RememberUserName(m.ID, m.Name)
		}
		atts := extractMessageAttachments(it.MsgType, it.Body.Content)
		text, mentionedIDs := decodeMessageItem(it)
		if (text == "" && len(atts) == 0) || isRecalledPlaceholder(text) {
			continue
		}
		if text == "" && len(atts) > 0 {
			text = "[图片]"
		}
		senderName := c.ResolveUserName(it.Sender.ID)
		if senderName == "" && it.Sender.SenderType == "app" {
			senderName = "机器人通知"
		}
		out = append(out, ChatMessage{
			MessageID:        it.MessageID,
			ChatID:           it.ChatID,
			RootID:           it.RootID,
			ParentID:         it.ParentID,
			ThreadID:         it.ThreadID,
			SenderName:       senderName,
			SenderID:         it.Sender.ID,
			SenderType:       it.Sender.SenderType,
			MsgType:          it.MsgType,
			Content:          text,
			Attachments:      atts,
			MentionedOpenIDs: mentionedIDs,
			CreateTime:       it.CreateTime,
		})
	}

	// Feishu's user-scoped thread list omits the root message; always fetch & prepend it when missing!
	if rootMsgID != "" && !hasRoot {
		if rootMsg, err := c.GetMessageByID(ctx, "user", rootMsgID); err == nil {
			out = append([]ChatMessage{rootMsg}, out...)
		} else if rootMsg, err := c.GetMessageByID(ctx, "bot", rootMsgID); err == nil {
			out = append([]ChatMessage{rootMsg}, out...)
		}
	}
	return out, nil
}

// ExpandMergeForward unpacks a Feishu `merge_forward` message bundle via GET /open-apis/im/v1/messages/{message_id}
// into a clean chronological transcript of all forwarded child messages.
func (c *Client) ExpandMergeForward(ctx context.Context, messageID string) (string, int, error) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return "", 0, errors.New("message_id is required")
	}
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "?user_id_type=open_id"
	var resp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Items []imMessageItem `json:"items"`
		} `json:"data"`
	}
	fetched := false
	if btok, err := c.getTenantAccessToken(ctx); err == nil && btok != "" {
		if err := c.doJSON(ctx, http.MethodGet, path, btok, nil, &resp); err == nil && resp.Code == 0 {
			fetched = true
		}
	}
	if !fetched {
		utok, err := c.getUserAccessToken(ctx)
		if err != nil || utok == "" {
			return "", 0, fmt.Errorf("feishu expand merge_forward failed: no valid bot or user token")
		}
		if err := c.doJSON(ctx, http.MethodGet, path, utok, nil, &resp); err != nil {
			return "", 0, err
		}
		if resp.Code != 0 {
			return "", 0, fmt.Errorf("feishu expand merge_forward error %d: %s", resp.Code, resp.Msg)
		}
	}

	var lines []string
	for _, it := range resp.Data.Items {
		// Skip the outer merge_forward container itself; keep all forwarded child messages.
		if it.MessageID == messageID && it.MsgType == "merge_forward" {
			continue
		}
		if it.Deleted {
			continue
		}
		for _, m := range it.Mentions {
			c.RememberUserName(m.ID, m.Name)
		}
		text, _ := decodeMessageItem(it)
		if text == "" || isRecalledPlaceholder(text) {
			continue
		}
		who := c.ResolveUserName(it.Sender.ID)
		if who == "" {
			if it.Sender.SenderType == "app" {
				who = "机器人"
			} else if it.Sender.ID != "" {
				short := it.Sender.ID
				if len(short) > 10 {
					short = short[len(short)-6:]
				}
				who = "成员(" + short + ")"
			} else {
				who = "群成员"
			}
		}
		ts := formatMillisClock(it.CreateTime)
		if ts != "" {
			lines = append(lines, fmt.Sprintf("- [%s %s] %s", ts, who, text))
		} else {
			lines = append(lines, fmt.Sprintf("- [%s] %s", who, text))
		}
	}
	if len(lines) == 0 {
		return "", 0, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "【合并转发的聊天记录（共 %d 条）】\n", len(lines))
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	return strings.TrimSpace(b.String()), len(lines), nil
}

type imMessageItem struct {
	MessageID      string `json:"message_id"`
	UpperMessageID string `json:"upper_message_id"`
	RootID         string `json:"root_id"`
	ParentID       string `json:"parent_id"`
	ThreadID       string `json:"thread_id"`
	ChatID         string `json:"chat_id"`
	MsgType        string `json:"msg_type"`
	CreateTime     string `json:"create_time"`
	Deleted        bool   `json:"deleted"`
	Sender         struct {
		ID         string `json:"id"`
		SenderType string `json:"sender_type"`
	} `json:"sender"`
	Body struct {
		Content string `json:"content"`
	} `json:"body"`
	Mentions []struct {
		Key  string `json:"key"`
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"mentions"`
}

func decodeMessageItem(it imMessageItem) (string, []string) {
	rawContent := it.Body.Content
	var mentionedIDs []string
	for _, m := range it.Mentions {
		if m.ID != "" {
			mentionedIDs = append(mentionedIDs, m.ID)
		}
		if m.Key != "" && m.Name != "" {
			rawContent = strings.ReplaceAll(rawContent, m.Key, "@"+m.Name)
		}
	}
	return extractPlainMessageText(it.MsgType, rawContent), mentionedIDs
}

func formatMillisClock(msStr string) string {
	n, err := strconv.ParseInt(strings.TrimSpace(msStr), 10, 64)
	if err != nil || n <= 0 {
		return ""
	}
	if n > 1e11 {
		return time.UnixMilli(n).Local().Format("01-02 15:04")
	}
	return time.Unix(n, 0).Local().Format("01-02 15:04")
}

func isMissingScopeCode(code int, msg string) bool {
	if code == 99991672 || code == 99991679 {
		return true
	}
	low := strings.ToLower(msg)
	return strings.Contains(low, "search:message") || strings.Contains(low, "no permission") || strings.Contains(low, "access denied")
}
