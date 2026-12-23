package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSearchMyRecentMessagesAndMissingScope(t *testing.T) {
	mode := "ok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/open-apis/search/v2/message":
			if mode == "missing_scope" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 99991672,
					"msg":  "Access denied. One of the following scopes is required: [search:message]",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"items": []any{"om_test_1"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/open-apis/im/v1/messages/om_test_1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"items": []map[string]any{
						{
							"message_id":  "om_test_1",
							"chat_id":     "oc_any_group_999",
							"msg_type":    "text",
							"create_time": "1765936000000",
							"sender":      map[string]any{"id": "ou_owner_1", "sender_type": "user"},
							"body":        map[string]any{"content": `{"text":"/axon 总结今天这个群讨论"}`},
						},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/open-apis/im/v1/chats/oc_any_group_999":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"name": "临时排障群"},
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
		AccessToken: "u-test-token",
		ExpiresAt:   time.Now().Add(1 * time.Hour),
		OpenID:      "ou_owner_1",
		UserName:    "Alice",
	}

	msgs, err := cli.SearchMyRecentMessages(context.Background(), "ou_owner_1", "axon", time.Now().Add(-5*time.Minute), 10)
	if err != nil {
		t.Fatalf("SearchMyRecentMessages unexpected err: %v", err)
	}
	if len(msgs) != 1 || msgs[0].ChatID != "oc_any_group_999" || msgs[0].ChatName != "临时排障群" {
		t.Fatalf("unexpected msgs: %+v", msgs)
	}
	if msgs[0].Content != "/axon 总结今天这个群讨论" {
		t.Fatalf("unexpected content: %q", msgs[0].Content)
	}

	mode = "missing_scope"
	_, err = cli.SearchMyRecentMessages(context.Background(), "ou_owner_1", "axon", time.Now().Add(-5*time.Minute), 10)
	if !errors.Is(err, ErrSearchScopeMissing) {
		t.Fatalf("expected ErrSearchScopeMissing, got %v", err)
	}
}

func TestExpandMergeForward(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "t-test", "expire": 3600})
		case r.URL.Path == "/open-apis/im/v1/messages/om_mf_1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"items": []map[string]any{
						{
							"message_id": "om_mf_1",
							"msg_type":   "merge_forward",
							"body":       map[string]any{"content": "Merged and Forwarded Message"},
						},
						{
							"message_id":       "om_child_1",
							"upper_message_id": "om_mf_1",
							"msg_type":         "text",
							"create_time":      "1765936000000",
							"sender":           map[string]any{"id": "ou_alice_123456", "sender_type": "user"},
							"body":             map[string]any{"content": `{"text":"任务 1000990 报 OOM 了"}`},
						},
						{
							"message_id":       "om_child_2",
							"upper_message_id": "om_mf_1",
							"msg_type":         "text",
							"create_time":      "1765936060000",
							"sender":           map[string]any{"id": "ou_bob_654321", "sender_type": "user"},
							"body":             map[string]any{"content": `{"text":"日志在 /data/logs/1000990.log"}`},
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cli := NewClient(Credentials{AppID: "cli_test", AppSecret: "sec_test", BaseURL: srv.URL}, 10, 10)
	expanded, count, err := cli.ExpandMergeForward(context.Background(), "om_mf_1")
	if err != nil {
		t.Fatalf("ExpandMergeForward err: %v", err)
	}
	if count != 2 {
		t.Fatalf("count=%d, want 2", count)
	}
	if expanded == "" || !containsAll(expanded, "合并转发的聊天记录（共 2 条）", "任务 1000990 报 OOM 了", "/data/logs/1000990.log") {
		t.Fatalf("unexpected expanded text: %s", expanded)
	}
}

func TestListRecentChatMessagesPagination(t *testing.T) {
	pagesCalled := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/im/v1/chats/oc_big":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"name": "大群"}})
		case r.URL.Path == "/open-apis/im/v1/messages":
			pagesCalled++
			pt := r.URL.Query().Get("page_token")
			var items []map[string]any
			hasMore := false
			nextToken := ""
			if pt == "" {
				for i := 1; i <= 50; i++ {
					items = append(items, map[string]any{
						"message_id":  "om_p1_" + string(rune('a'+i%26)) + "_" + time.Now().Format("150405") + "_" + string(rune('0'+i/10)) + string(rune('0'+i%10)),
						"msg_type":    "text",
						"create_time": "1765936000000",
						"sender":      map[string]any{"id": "ou_u1", "sender_type": "user"},
						"body":        map[string]any{"content": `{"text":"msg page1"}`},
					})
				}
				hasMore = true
				nextToken = "tok_page_2"
			} else if pt == "tok_page_2" {
				for i := 1; i <= 30; i++ {
					items = append(items, map[string]any{
						"message_id":  "om_p2_" + string(rune('0'+i/10)) + string(rune('0'+i%10)),
						"msg_type":    "text",
						"create_time": "1765935000000",
						"sender":      map[string]any{"id": "ou_u2", "sender_type": "user"},
						"body":        map[string]any{"content": `{"text":"msg page2"}`},
					})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"has_more":   hasMore,
					"page_token": nextToken,
					"items":      items,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cli := NewClient(Credentials{AppID: "cli_test", AppSecret: "sec_test", BaseURL: srv.URL}, 100, 100)
	cli.userToken = &storedUserToken{
		AppID:       "cli_test",
		AccessToken: "u-test",
		ExpiresAt:   time.Now().Add(time.Hour),
		OpenID:      "ou_owner",
	}

	msgs, err := cli.ListRecentChatMessages(context.Background(), "oc_big", 75)
	if err != nil {
		t.Fatalf("ListRecentChatMessages paginated err: %v", err)
	}
	if pagesCalled != 2 {
		t.Fatalf("pagesCalled=%d, want 2", pagesCalled)
	}
	if len(msgs) != 75 {
		t.Fatalf("len(msgs)=%d, want 75", len(msgs))
	}
}

func TestListThreadMessagesPrependsRootImageAndHarvestsNames(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "t-bot", "expire": 3600})
		case r.URL.Path == "/open-apis/im/v1/messages" && r.URL.Query().Get("container_id_type") == "thread":
			// Simulate user-scoped thread list returning replies WITHOUT root message (matches real Feishu behavior).
			if r.Header.Get("Authorization") == "Bearer t-bot" {
				// Simulate bot not in chat -> force user fallback
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 230027, "msg": "bot not in chat"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"has_more": false,
					"items": []map[string]any{
						{
							"message_id":  "om_reply_1",
							"root_id":     "om_root_img",
							"thread_id":   "omt_1",
							"msg_type":    "text",
							"create_time": "1765936100000",
							"sender":      map[string]any{"id": "ou_alice", "sender_type": "user"},
							"body":        map[string]any{"content": `{"text":"@_user_1 马上给你调倍率"}`},
							"mentions": []map[string]any{
								{"key": "@_user_1", "id": "ou_bob", "name": "Bob"},
							},
						},
					},
				},
			})
		case r.URL.Path == "/open-apis/im/v1/messages/om_root_img":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"items": []map[string]any{
						{
							"message_id":  "om_root_img",
							"thread_id":   "omt_1",
							"msg_type":    "post",
							"create_time": "1765936000000",
							"sender":      map[string]any{"id": "ou_bob", "sender_type": "user"},
							"body":        map[string]any{"content": `{"title":"","content":[[{"tag":"img","image_key":"img_root_123"}],[{"tag":"text","text":"不是人类（）"}]]}`},
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cli := NewClient(Credentials{AppID: "cli_test", AppSecret: "sec_test", BaseURL: srv.URL}, 100, 100)
	cli.userToken = &storedUserToken{
		AppID:       "cli_test",
		AccessToken: "u-test",
		ExpiresAt:   time.Now().Add(time.Hour),
		OpenID:      "ou_owner",
	}

	msgs, err := cli.ListThreadMessages(context.Background(), "omt_1", "om_root_img", 50)
	if err != nil {
		t.Fatalf("ListThreadMessages err: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("expected root + reply (2 msgs), got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].MessageID != "om_root_img" || len(msgs[0].Attachments) != 1 || msgs[0].Attachments[0].FileKey != "img_root_123" {
		t.Fatalf("expected prepended root post message with image attachment, got %+v", msgs[0])
	}
	if msgs[0].SenderName != "Bob" {
		t.Fatalf("expected root sender name harvested from mentions (Bob), got %q", msgs[0].SenderName)
	}
	if !containsSub(msgs[1].Content, "@Bob") {
		t.Fatalf("expected mention replaced in reply text, got %q", msgs[1].Content)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if len(sub) > 0 && !containsSub(s, sub) {
			return false
		}
	}
	return true
}

func containsSub(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestSearchMyRecentMessageIDsEmptyQueryAndReactions(t *testing.T) {
	var gotQuery string
	var addEmoji, deletedReactionID string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "t-bot", "expire": 3600})
		case r.URL.Path == "/open-apis/search/v2/message" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotQuery, _ = body["query"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"items": []string{"om_new_1", "om_new_2"},
				},
			})
		case r.URL.Path == "/open-apis/im/v1/messages/om_new_1/reactions" && r.Method == http.MethodPost:
			var body struct {
				ReactionType struct {
					EmojiType string `json:"emoji_type"`
				} `json:"reaction_type"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			addEmoji = body.ReactionType.EmojiType
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"reaction_id": "react_eyes_1"},
			})
		case r.URL.Path == "/open-apis/im/v1/messages/om_new_1/reactions/react_eyes_1" && r.Method == http.MethodDelete:
			deletedReactionID = "react_eyes_1"
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cli := NewClient(Credentials{AppID: "cli_test", AppSecret: "sec_test", BaseURL: srv.URL}, 100, 100)
	cli.userToken = &storedUserToken{
		AppID:       "cli_test",
		AccessToken: "u-test",
		ExpiresAt:   time.Now().Add(time.Hour),
		OpenID:      "ou_owner",
	}

	ids, err := cli.SearchMyRecentMessageIDs(context.Background(), "ou_owner", "", time.Now().Add(-5*time.Minute), 10)
	if err != nil {
		t.Fatalf("SearchMyRecentMessageIDs err: %v", err)
	}
	if gotQuery != "" || len(ids) != 2 || ids[0] != "om_new_1" {
		t.Fatalf("unexpected search result: query=%q ids=%v", gotQuery, ids)
	}

	rid, err := cli.AddReaction(context.Background(), "bot", "om_new_1", "EYES")
	if err != nil || rid != "react_eyes_1" || addEmoji != "EYES" {
		t.Fatalf("AddReaction failed: rid=%q emoji=%q err=%v", rid, addEmoji, err)
	}
	if err := cli.DeleteReaction(context.Background(), "bot", "om_new_1", rid); err != nil || deletedReactionID != "react_eyes_1" {
		t.Fatalf("DeleteReaction failed: deleted=%q err=%v", deletedReactionID, err)
	}
}
