package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// PostMention represents an explicit @mention tag rendered in a Feishu rich-text post.
type PostMention struct {
	OpenID  string
	UnionID string
	Name    string
}

func buildPostContentJSON(title, markdown string, mentions []PostMention) (string, error) {
	lines := make([][]map[string]any, 0, 2)
	if len(mentions) > 0 {
		atLine := make([]map[string]any, 0, len(mentions)*2)
		for idx, m := range mentions {
			userID := strings.TrimSpace(m.OpenID)
			if userID == "" {
				userID = strings.TrimSpace(m.UnionID)
			}
			if userID == "" {
				continue
			}
			tag := map[string]any{
				"tag":     "at",
				"user_id": userID,
			}
			if name := strings.TrimSpace(m.Name); name != "" {
				tag["user_name"] = name
			}
			if idx > 0 {
				atLine = append(atLine, map[string]any{"tag": "text", "text": " "})
			}
			atLine = append(atLine, tag)
		}
		if len(atLine) > 0 {
			lines = append(lines, atLine)
		}
	}
	lines = append(lines, []map[string]any{
		{
			"tag":  "md",
			"text": markdown,
		},
	})

	payload := map[string]any{
		"zh_cn": map[string]any{
			"title":   strings.TrimSpace(title),
			"content": lines,
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal post content: %w", err)
	}
	return string(raw), nil
}

// SendPost sends a Feishu rich-text post message (`msg_type = "post"`) supporting Markdown
// and explicit real @mentions via official IM OpenAPI.
func (c *Client) SendPost(ctx context.Context, identity, receiveIDType, receiveID, title, markdown string, mentions []PostMention) (string, error) {
	token, err := c.tokenForIdentity(ctx, identity)
	if err != nil {
		return "", err
	}
	if receiveIDType == "" {
		receiveIDType = "chat_id"
	}
	contentJSON, err := buildPostContentJSON(title, markdown, mentions)
	if err != nil {
		return "", err
	}
	reqBody := map[string]string{
		"receive_id": receiveID,
		"msg_type":   "post",
		"content":    contentJSON,
	}
	var resp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			MessageID string `json:"message_id"`
		} `json:"data"`
	}
	path := "/open-apis/im/v1/messages?receive_id_type=" + url.QueryEscape(receiveIDType)
	if err := c.doJSON(ctx, http.MethodPost, path, token, reqBody, &resp); err != nil {
		return "", err
	}
	if resp.Code != 0 {
		return "", fmt.Errorf("feishu send post error %d: %s", resp.Code, resp.Msg)
	}
	return resp.Data.MessageID, nil
}

// ReplyPost replies to an existing Feishu message with a rich-text post (`msg_type = "post"`).
func (c *Client) ReplyPost(ctx context.Context, identity, messageID, title, markdown string, mentions []PostMention, inThread bool) (string, error) {
	token, err := c.tokenForIdentity(ctx, identity)
	if err != nil {
		return "", err
	}
	contentJSON, err := buildPostContentJSON(title, markdown, mentions)
	if err != nil {
		return "", err
	}
	reqBody := map[string]any{
		"msg_type":        "post",
		"content":         contentJSON,
		"reply_in_thread": inThread,
	}
	var resp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			MessageID string `json:"message_id"`
		} `json:"data"`
	}
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/reply"
	if err := c.doJSON(ctx, http.MethodPost, path, token, reqBody, &resp); err != nil {
		return "", err
	}
	if resp.Code != 0 {
		return "", fmt.Errorf("feishu reply post error %d: %s", resp.Code, resp.Msg)
	}
	return resp.Data.MessageID, nil
}
