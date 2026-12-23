package feishu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestGetChatInfoParsesCountsAndFallsBackToUserToken(t *testing.T) {
	botFail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "t-bot", "expire": 3600})
		case "/open-apis/im/v1/chats/oc_topic_1":
			auth := r.Header.Get("Authorization")
			if botFail && auth == "Bearer t-bot" {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 232003, "msg": "bot not in chat"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"name":        "Acme Code Review",
					"description": "",
					"chat_mode":   "topic",
					"chat_type":   "private",
					"avatar":      "https://s3-imfile.feishucdn.com/static-resource/v1/v3_0017j_e6a24e0b-f4c2-4f91-9833-c6107cd603bg~?image_size=100x100",
					"owner_id":    "ou_owner_1",
					"user_count":  "8",
					"bot_count":   "3",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cli := NewClient(Credentials{
		AppID:     "cli_test",
		AppSecret: "sec_test",
		BaseURL:   srv.URL,
	}, 10, 10)
	cli.userToken = &storedUserToken{
		AppID:       "cli_test",
		AccessToken: "u-user",
		ExpiresAt:   time.Now().Add(time.Hour),
	}

	info, err := cli.GetChatInfo(context.Background(), "oc_topic_1")
	if err != nil {
		t.Fatalf("GetChatInfo bot token: %v", err)
	}
	if info.Name != "Acme Code Review" || info.ChatMode != "topic" || info.UserCount != 8 || info.BotCount != 3 || info.OwnerID != "ou_owner_1" {
		t.Fatalf("unexpected ChatSummary: %+v", info)
	}

	// When bot is not in the chat, GetChatInfo falls back cleanly to user token.
	botFail = true
	info2, err := cli.GetChatInfo(context.Background(), "oc_topic_1")
	if err != nil {
		t.Fatalf("GetChatInfo user fallback: %v", err)
	}
	if info2.UserCount != 8 || info2.BotCount != 3 {
		t.Fatalf("unexpected fallback ChatSummary: %+v", info2)
	}
}
