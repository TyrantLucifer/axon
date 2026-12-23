package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
)

type FeishuStatusView struct {
	AppID                string   `json:"app_id"`
	HasAppSecret         bool     `json:"has_app_secret"`
	Brand                string   `json:"brand"`
	BotName              string   `json:"bot_name"`
	BotAvatar            string   `json:"bot_avatar"`
	BotOpenID            string   `json:"bot_open_id"`
	OwnerOpenID          string   `json:"owner_open_id"`
	BotReady             bool     `json:"bot_ready"`
	BotEnabled           bool     `json:"bot_enabled"`
	BotRunning           bool     `json:"bot_running"`
	UserReady            bool     `json:"user_ready"`
	UserName             string   `json:"user_name"`
	UserOpenID           string   `json:"user_open_id"`
	UserIngestorEnabled  bool     `json:"user_ingestor_enabled"`
	PollerRunning        bool     `json:"poller_running"`
	IncludeFeedShortcuts bool     `json:"include_feed_shortcuts"`
	WatchlistChatIDs     []string `json:"watchlist_chat_ids"`
	MaxTotalChats        int      `json:"max_total_chats"`
	PollIntervalSec      int      `json:"poll_interval_sec"`
	PublicGroupTraceMode string   `json:"public_group_trace_mode,omitempty"`
	PublicURL            string   `json:"public_url,omitempty"`
	EffectivePublicURL   string   `json:"effective_public_url,omitempty"`
	Hint                 string   `json:"hint,omitempty"`
}

type FeishuChatItem struct {
	ChatID      string `json:"chat_id"`
	Name        string `json:"name"`
	ChatType    string `json:"chat_type"`
	ChatMode    string `json:"chat_mode,omitempty"`
	Description string `json:"description,omitempty"`
	Avatar      string `json:"avatar,omitempty"`
	Watched     bool   `json:"watched"`
}

type FeishuWorkspaceCreateReq struct {
	Name      string `json:"name"`
	ProjectID string `json:"project_id"`
	ChatID    string `json:"chat_id,omitempty"` // if non-empty, binds an existing topic group instead of creating one
}

type feishuWorkspaceAdmin interface {
	ListWorkspaces(ctx context.Context) ([]core.FeishuWorkspace, error)
	CreateOrBindWorkspace(ctx context.Context, req FeishuWorkspaceCreateReq) (core.FeishuWorkspace, error)
	DeleteWorkspace(ctx context.Context, chatID string) error
}

type feishuAutoDispatchAdmin interface {
	AutoDispatchStatus(ctx context.Context) core.FeishuAutoDispatchStatus
	UpdateAutoDispatchConfig(ctx context.Context, cfg core.FeishuAutoDispatchConfig) (core.FeishuAutoDispatchStatus, error)
}

type FeishuChatSearchResult struct {
	Identity string           `json:"identity"`
	Chats    []FeishuChatItem `json:"chats"`
	Hint     string           `json:"hint,omitempty"`
}

type FeishuWatchlistUpdate struct {
	ChatIDs              []string `json:"chat_ids"`
	IncludeFeedShortcuts bool     `json:"include_feed_shortcuts"`
	UserIngestorEnabled  bool     `json:"user_ingestor_enabled"`
}

type FeishuConfigUpdate struct {
	AppID                string  `json:"app_id"`
	AppSecret            string  `json:"app_secret"`
	Brand                string  `json:"brand"`
	OwnerOpenID          string  `json:"owner_open_id"`
	BotEnabled           *bool   `json:"bot_enabled,omitempty"`
	PublicGroupTraceMode string  `json:"public_group_trace_mode,omitempty"`
	PublicURL            *string `json:"public_url,omitempty"`
	ClearConfig          bool    `json:"clear_config,omitempty"`
}

type FeishuRegisterStartReq struct {
	Brand   string `json:"brand"`
	AppID   string `json:"app_id,omitempty"`
	AppName string `json:"app_name"`
	AppDesc string `json:"app_desc"`
}

type FeishuRegisterStateView struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	Brand       string `json:"brand"`
	QRURL       string `json:"qr_url,omitempty"`
	ExpireIn    int    `json:"expire_in,omitempty"`
	AppID       string `json:"app_id,omitempty"`
	OwnerOpenID string `json:"owner_open_id,omitempty"`
	Error       string `json:"error,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

type FeishuPollResult struct {
	ChatsScanned int      `json:"chats_scanned"`
	Fetched      int      `json:"fetched"`
	Evaluated    int      `json:"evaluated"`
	Recorded     int      `json:"recorded"`
	Errors       []string `json:"errors,omitempty"`
}

// FeishuAdmin exposes native Feishu setup, one-click QR registration, OAuth, chat search, and watchlist controls.
type FeishuAdmin interface {
	Status(ctx context.Context) FeishuStatusView
	UpdateConfig(ctx context.Context, upd FeishuConfigUpdate) (FeishuStatusView, error)
	StartRegistration(ctx context.Context, req FeishuRegisterStartReq) (FeishuRegisterStateView, error)
	RegistrationStatus(id string) (FeishuRegisterStateView, error)
	CancelRegistration(id string)
	SendTestMessage(ctx context.Context, receiveID string) (string, error)
	StartUserOAuth(redirectURI string) (string, error)
	CompleteUserOAuth(ctx context.Context, code, state string) (string, error)
	LogoutUser(ctx context.Context) (FeishuStatusView, error)
	SearchChats(ctx context.Context, query string) (FeishuChatSearchResult, error)
	UpdateWatchlist(ctx context.Context, upd FeishuWatchlistUpdate) (FeishuStatusView, error)
	PollWatchlistNow(ctx context.Context) (FeishuPollResult, error)
}

func (s *Server) SetFeishuAdmin(admin FeishuAdmin) {
	s.feishuAdmin = admin
}

func (s *Server) handleFeishuStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuAdmin == nil {
		writeJSON(w, http.StatusOK, FeishuStatusView{Hint: "未启用飞书客户端"})
		return
	}
	writeJSON(w, http.StatusOK, s.feishuAdmin.Status(r.Context()))
}

func (s *Server) handleFeishuConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuAdmin == nil {
		writeErr(w, http.StatusBadRequest, "飞书管理接口未初始化")
		return
	}
	var upd FeishuConfigUpdate
	if err := json.NewDecoder(r.Body).Decode(&upd); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	st, err := s.feishuAdmin.UpdateConfig(r.Context(), upd)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleFeishuRegisterStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuAdmin == nil {
		writeErr(w, http.StatusBadRequest, "飞书管理接口未初始化")
		return
	}
	var req FeishuRegisterStartReq
	_ = json.NewDecoder(r.Body).Decode(&req)
	st, err := s.feishuAdmin.StartRegistration(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleFeishuRegisterStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuAdmin == nil {
		writeErr(w, http.StatusBadRequest, "飞书管理接口未初始化")
		return
	}
	st, err := s.feishuAdmin.RegistrationStatus(r.URL.Query().Get("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleFeishuRegisterCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuAdmin == nil {
		writeErr(w, http.StatusBadRequest, "飞书管理接口未初始化")
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	s.feishuAdmin.CancelRegistration(req.ID)
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
}

func (s *Server) handleFeishuTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuAdmin == nil {
		writeErr(w, http.StatusBadRequest, "飞书管理接口未初始化")
		return
	}
	var req struct {
		ReceiveID string `json:"receive_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	msgID, err := s.feishuAdmin.SendTestMessage(r.Context(), req.ReceiveID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "sent", "message_id": msgID})
}

func (s *Server) handleFeishuOAuthStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuAdmin == nil {
		writeErr(w, http.StatusBadRequest, "飞书管理接口未初始化")
		return
	}
	var req struct {
		RedirectURI string `json:"redirect_uri"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	redirectURI := strings.TrimSpace(req.RedirectURI)
	if redirectURI == "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		redirectURI = fmt.Sprintf("%s://%s%s/api/v1/feishu/oauth/callback", scheme, r.Host, BasePathFromContext(r.Context()))
	}
	authURL, err := s.feishuAdmin.StartUserOAuth(redirectURI)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"auth_url":     authURL,
		"redirect_uri": redirectURI,
	})
}

func (s *Server) handleFeishuOAuthCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	homeHref := BasePathFromContext(r.Context()) + "/"
	if s.feishuAdmin == nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, "<h3>飞书管理接口未初始化</h3>")
		return
	}
	if errParam := r.URL.Query().Get("error"); errParam != "" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, "<h3>飞书授权已取消或失败：%s</h3><p><a href=\"%s\">返回 Axon</a></p>", html.EscapeString(errParam), html.EscapeString(homeHref))
		return
	}
	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")
	userName, err := s.feishuAdmin.CompleteUserOAuth(r.Context(), code, state)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, "<h3>飞书授权失败</h3><p>%s</p><p><a href=\"%s\">返回 Axon</a></p>", html.EscapeString(err.Error()), html.EscapeString(homeHref))
		return
	}
	jsHome, _ := json.Marshal(homeHref)
	_, _ = fmt.Fprintf(w, `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>飞书授权成功</title></head>
<body style="font-family:system-ui,-apple-system,sans-serif;padding:40px;text-align:center;background:#faf9f6;color:#1c1917;">
<h2>飞书个人授权成功</h2>
<p>已授权账号：%s，正在返回 Axon 控制台...</p>
<script>
try { if (window.opener) { window.opener.postMessage({ type: "axon_feishu_oauth_ok" }, "*"); window.close(); } } catch (e) {}
setTimeout(function(){ window.location.href = %s; }, 900);
</script>
</body></html>`, html.EscapeString(userName), string(jsHome))
}

func (s *Server) handleFeishuOAuthLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuAdmin == nil {
		writeErr(w, http.StatusBadRequest, "飞书管理接口未初始化")
		return
	}
	st, err := s.feishuAdmin.LogoutUser(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleFeishuChats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuAdmin == nil {
		writeJSON(w, http.StatusOK, FeishuChatSearchResult{Chats: []FeishuChatItem{}, Hint: "未启用飞书客户端"})
		return
	}
	res, err := s.feishuAdmin.SearchChats(r.Context(), r.URL.Query().Get("q"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleFeishuWatchlist(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.feishuAdmin == nil {
		writeErr(w, http.StatusBadRequest, "飞书管理接口未初始化")
		return
	}
	var upd FeishuWatchlistUpdate
	if err := json.NewDecoder(r.Body).Decode(&upd); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	st, err := s.feishuAdmin.UpdateWatchlist(r.Context(), upd)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleFeishuWorkspaces(w http.ResponseWriter, r *http.Request) {
	wa, ok := s.feishuAdmin.(feishuWorkspaceAdmin)
	if !ok || wa == nil {
		writeErr(w, http.StatusBadRequest, "飞书话题工作台接口未初始化")
		return
	}
	switch r.Method {
	case http.MethodGet:
		list, err := wa.ListWorkspaces(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if list == nil {
			list = []core.FeishuWorkspace{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"workspaces": list})

	case http.MethodPost:
		var req FeishuWorkspaceCreateReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		ws, err := wa.CreateOrBindWorkspace(r.Context(), req)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, ws)

	case http.MethodDelete:
		chatID := strings.TrimSpace(r.URL.Query().Get("chat_id"))
		if chatID == "" {
			writeErr(w, http.StatusBadRequest, "missing chat_id")
			return
		}
		if err := wa.DeleteWorkspace(r.Context(), chatID); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "chat_id": chatID})

	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleFeishuAutoDispatch(w http.ResponseWriter, r *http.Request) {
	ad, ok := s.feishuAdmin.(feishuAutoDispatchAdmin)
	if !ok || ad == nil {
		writeErr(w, http.StatusBadRequest, "飞书自动派活接口未初始化")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, ad.AutoDispatchStatus(r.Context()))
	case http.MethodPut, http.MethodPost:
		var cfg core.FeishuAutoDispatchConfig
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		st, err := ad.UpdateAutoDispatchConfig(r.Context(), cfg)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
