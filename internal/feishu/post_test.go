package feishu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSendPostAndReplyPost(t *testing.T) {
	var capturedSend map[string]any
	var capturedReply map[string]any
	var capturedReceiveIDType string

	mux := http.NewServeMux()
	mux.HandleFunc("/open-apis/auth/v3/tenant_access_token/internal", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":                0,
			"tenant_access_token": "t-post-token",
			"expire":              7200,
		})
	})
	mux.HandleFunc("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		capturedReceiveIDType = r.URL.Query().Get("receive_id_type")
		_ = json.NewDecoder(r.Body).Decode(&capturedSend)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{"message_id": "om_post_sent_1"},
		})
	})
	mux.HandleFunc("/open-apis/im/v1/messages/om_root_1/reply", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&capturedReply)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{"message_id": "om_post_reply_1"},
		})
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	cli := NewClient(Credentials{
		AppID:     "cli_post_1",
		AppSecret: "sec_post_1",
		Brand:     "feishu",
		DataDir:   t.TempDir(),
		BaseURL:   ts.URL,
	}, 20, 20)

	msgID, err := cli.SendPost(context.Background(), "bot", "chat_id", "oc_group_1", "MR Review", "**MR !74** ready", []PostMention{
		{OpenID: "ou_alice_1", Name: "Alice"},
	})
	if err != nil {
		t.Fatalf("SendPost failed: %v", err)
	}
	if msgID != "om_post_sent_1" {
		t.Fatalf("unexpected msgID: %s", msgID)
	}
	if capturedReceiveIDType != "chat_id" {
		t.Fatalf("unexpected receive_id_type: %s", capturedReceiveIDType)
	}
	if capturedSend["msg_type"] != "post" {
		t.Fatalf("expected msg_type=post, got %v", capturedSend["msg_type"])
	}
	var parsedContent map[string]any
	if err := json.Unmarshal([]byte(capturedSend["content"].(string)), &parsedContent); err != nil {
		t.Fatalf("invalid post content json: %v", err)
	}
	zh := parsedContent["zh_cn"].(map[string]any)
	if zh["title"] != "MR Review" {
		t.Fatalf("expected title MR Review, got %v", zh["title"])
	}
	lines := zh["content"].([]any)
	if len(lines) != 2 {
		t.Fatalf("expected 2 post lines (mentions + md), got %d", len(lines))
	}
	atElem := lines[0].([]any)[0].(map[string]any)
	if atElem["tag"] != "at" || atElem["user_id"] != "ou_alice_1" {
		t.Fatalf("unexpected mention tag: %#v", atElem)
	}
	mdElem := lines[1].([]any)[0].(map[string]any)
	if mdElem["tag"] != "md" || mdElem["text"] != "**MR !74** ready" {
		t.Fatalf("unexpected md tag: %#v", mdElem)
	}

	replyID, err := cli.ReplyPost(context.Background(), "bot", "om_root_1", "", "已修复", nil, true)
	if err != nil {
		t.Fatalf("ReplyPost failed: %v", err)
	}
	if replyID != "om_post_reply_1" {
		t.Fatalf("unexpected replyID: %s", replyID)
	}
	if capturedReply["msg_type"] != "post" || capturedReply["reply_in_thread"] != true {
		t.Fatalf("unexpected reply body: %#v", capturedReply)
	}
}
