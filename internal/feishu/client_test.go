package feishu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExtractPlainMessageText(t *testing.T) {
	got := extractPlainMessageText("text", `{"text":"@_user_1 /new 排查构建超时"}`)
	if got != "/new 排查构建超时" {
		t.Fatalf("expected stripped mention text, got %q", got)
	}

	post := `{"title":"告警","content":[[{"tag":"text","text":"服务延迟升高"}]]}`
	gotPost := extractPlainMessageText("post", post)
	if !strings.Contains(gotPost, "告警") || !strings.Contains(gotPost, "服务延迟升高") {
		t.Fatalf("unexpected post extraction: %q", gotPost)
	}

	card := `{"title":"线上告警通知","elements":[[{"tag":"text","text":"任务 clean23 执行失败，请排查"}]]}`
	gotCard := extractPlainMessageText("interactive", card)
	if !strings.Contains(gotCard, "线上告警通知") || !strings.Contains(gotCard, "clean23") {
		t.Fatalf("unexpected interactive card extraction: %q", gotCard)
	}

	stubOnly := `{"title":null,"elements":[[{"tag":"text","text":"请升级至最新版本客户端，以查看内容"}]]}`
	if got := extractPlainMessageText("interactive", stubOnly); got != "" {
		t.Fatalf("expected upgrade-stub-only card to return empty, got %q", got)
	}
	cardWithStub := `{"title":"合规清洗任务执行失败","elements":[[{"tag":"text","text":"请升级至最新版本客户端，以查看内容"}]]}`
	if got := extractPlainMessageText("interactive", cardWithStub); got != "合规清洗任务执行失败" {
		t.Fatalf("expected clean card title without upgrade stub, got %q", got)
	}
}

func TestNativeClientStatusSendChatsAndUserOAuth(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/open-apis/auth/v3/tenant_access_token/internal", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":                0,
			"tenant_access_token": "t-token-123",
			"expire":              7200,
		})
	})
	mux.HandleFunc("/open-apis/bot/v3/info", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer t-token-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"bot": map[string]any{
				"app_name":   "Axon 测试机器人",
				"avatar_url": "https://example.com/bot.png",
				"open_id":    "ou_bot_1",
			},
		})
	})
	mux.HandleFunc("/open-apis/im/v1/chats", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"items": []map[string]any{
					{"chat_id": "oc_1", "name": "研发讨论群", "chat_mode": "group"},
				},
			},
		})
	})
	mux.HandleFunc("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"message_id": "om_sent_1"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"items": []map[string]any{
					{
						"message_id": "om_1",
						"msg_type":   "text",
						"sender":     map[string]any{"id": "ou_u1", "sender_type": "user"},
						"body":       map[string]any{"content": `{"text":"P0 故障请看下"}`},
					},
				},
			},
		})
	})
	mux.HandleFunc("/open-apis/authen/v2/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":          0,
			"access_token":  "u-token-1",
			"refresh_token": "r-token-1",
			"expires_in":    7200,
		})
	})
	mux.HandleFunc("/open-apis/authen/v1/user_info", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{"name": "Alice", "open_id": "ou_owner_1"},
		})
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	dataDir := t.TempDir()
	cli := NewClient(Credentials{
		AppID:     "cli_test_1",
		AppSecret: "sec_test_1",
		Brand:     "feishu",
		DataDir:   dataDir,
		BaseURL:   ts.URL,
	}, 10, 10)

	ctx := context.Background()
	st := cli.GetAuthAndBotStatus(ctx)
	if !st.BotReady || st.BotName != "Axon 测试机器人" || st.BotOpenID != "ou_bot_1" || st.UserReady {
		t.Fatalf("unexpected bot status: %+v", st)
	}

	msgID, err := cli.SendText(ctx, "bot", "open_id", "ou_owner_1", "hello")
	if err != nil || msgID != "om_sent_1" {
		t.Fatalf("SendText failed: id=%q err=%v", msgID, err)
	}

	authURL, state, err := cli.StartUserOAuth("http://127.0.0.1:7788/api/v1/feishu/oauth/callback")
	if err != nil || !strings.Contains(authURL, "client_id=cli_test_1") || state == "" {
		t.Fatalf("StartUserOAuth failed: url=%q state=%q err=%v", authURL, state, err)
	}

	uInfo, err := cli.CompleteUserOAuth(ctx, "auth_code_1", state)
	if err != nil || uInfo.OpenID != "ou_owner_1" || uInfo.UserName != "Alice" {
		t.Fatalf("CompleteUserOAuth failed: %+v err=%v", uInfo, err)
	}

	st2 := cli.GetAuthAndBotStatus(ctx)
	if !st2.UserReady || st2.UserName != "Alice" {
		t.Fatalf("expected user_ready=true after OAuth, got %+v", st2)
	}

	chats, identity, err := cli.SearchChats(ctx, "", true)
	if err != nil || identity != "user" || len(chats) != 1 || chats[0].ChatID != "oc_1" {
		t.Fatalf("SearchChats failed: chats=%+v id=%s err=%v", chats, identity, err)
	}

	msgs, err := cli.ListRecentChatMessages(ctx, "oc_1", 10)
	if err != nil || len(msgs) != 1 || msgs[0].Content != "P0 故障请看下" {
		t.Fatalf("ListRecentChatMessages failed: %+v err=%v", msgs, err)
	}
}

func TestDownloadMessageResourceSniffsImageFormat(t *testing.T) {
	jpegBytes := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0xFF, 0xD9}

	mux := http.NewServeMux()
	mux.HandleFunc("/open-apis/auth/v3/tenant_access_token/internal", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "t-bot-1", "expire": 7200})
	})
	mux.HandleFunc("/open-apis/im/v1/messages/om_1/resources/img_raw", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(jpegBytes)
	})
	mux.HandleFunc("/open-apis/im/v1/messages/om_1/resources/img_cd", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Disposition", `attachment; filename="post_image_1.png"`)
		_, _ = w.Write(jpegBytes)
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	cli := NewClient(Credentials{
		AppID:     "cli_test_dl",
		AppSecret: "sec_test_dl",
		Brand:     "feishu",
		DataDir:   t.TempDir(),
		BaseURL:   ts.URL,
	}, 10, 10)

	ctx := context.Background()
	data1, name1, err := cli.DownloadMessageResource(ctx, "om_1", "img_raw", "image")
	if err != nil || len(data1) != len(jpegBytes) || name1 != "feishu_image.jpg" {
		t.Fatalf("expected sniffed feishu_image.jpg, got name=%q len=%d err=%v", name1, len(data1), err)
	}

	data2, name2, err := cli.DownloadMessageResource(ctx, "om_1", "img_cd", "image")
	if err != nil || len(data2) != len(jpegBytes) || name2 != "post_image_1.jpg" {
		t.Fatalf("expected corrected post_image_1.jpg, got name=%q len=%d err=%v", name2, len(data2), err)
	}
}
