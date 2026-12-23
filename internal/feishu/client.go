package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkapplication "github.com/larksuite/oapi-sdk-go/v3/service/application/v6"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"
)

func init() {
	// Ensure Feishu/Lark API domains bypass local SOCKS/HTTP proxy env vars (e.g. 127.0.0.1:7890)
	// so both oapi-sdk-go's registration.RegisterApp (which uses http.DefaultClient) and ws.NewClient
	// connect directly without spurious TLS/proxy EOF errors.
	if tr, ok := http.DefaultTransport.(*http.Transport); ok {
		prevProxy := tr.Proxy
		if prevProxy == nil {
			prevProxy = http.ProxyFromEnvironment
		}
		tr.Proxy = func(req *http.Request) (*url.URL, error) {
			if req != nil && req.URL != nil && isDirectFeishuHost(req.URL.Hostname()) {
				return nil, nil
			}
			return prevProxy(req)
		}
	}
}

func isDirectFeishuHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "feishu.cn" || strings.HasSuffix(h, ".feishu.cn") ||
		h == "larksuite.com" || strings.HasSuffix(h, ".larksuite.com") ||
		h == "larkoffice.com" || strings.HasSuffix(h, ".larkoffice.com")
}

var mentionPlaceholderRe = regexp.MustCompile(`@_user_\d+\s*`)

// RateLimiter implements a simple token bucket for outbound Feishu user-identity API calls.
type RateLimiter struct {
	mu       sync.Mutex
	qps      float64
	burst    float64
	tokens   float64
	lastTick time.Time
	backoff  time.Time
}

func NewRateLimiter(qps float64, burst int) *RateLimiter {
	if qps <= 0 {
		qps = 2
	}
	if burst <= 0 {
		burst = 5
	}
	return &RateLimiter{
		qps:      qps,
		burst:    float64(burst),
		tokens:   float64(burst),
		lastTick: time.Now(),
	}
}

func (rl *RateLimiter) Wait(ctx context.Context) error {
	for {
		rl.mu.Lock()
		now := time.Now()
		if now.Before(rl.backoff) {
			waitDur := time.Until(rl.backoff)
			rl.mu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(waitDur):
				continue
			}
		}

		elapsed := now.Sub(rl.lastTick).Seconds()
		rl.tokens += elapsed * rl.qps
		if rl.tokens > rl.burst {
			rl.tokens = rl.burst
		}
		rl.lastTick = now

		if rl.tokens >= 1 {
			rl.tokens -= 1
			rl.mu.Unlock()
			return nil
		}
		waitDur := time.Duration(((1 - rl.tokens) / rl.qps) * float64(time.Second))
		if waitDur < 20*time.Millisecond {
			waitDur = 20 * time.Millisecond
		}
		rl.mu.Unlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(waitDur):
		}
	}
}

func (rl *RateLimiter) Backoff(d time.Duration) {
	if d <= 0 {
		return
	}
	rl.mu.Lock()
	until := time.Now().Add(d)
	if until.After(rl.backoff) {
		rl.backoff = until
	}
	rl.mu.Unlock()
}

// Credentials holds the native Feishu/Lark app configuration for Client.
type Credentials struct {
	AppID     string
	AppSecret string
	Brand     string // "feishu" (default) or "lark"
	DataDir   string // where user OAuth tokens are stored (mode 0600)
	BaseURL   string // optional override for testing
}

type cachedBotInfo struct {
	AppID     string
	BotName   string
	BotAvatar string
	BotOpenID string
	BotReady  bool
}

// Client talks directly to Feishu/Lark Open Platform APIs and WebSocket long connections
// using the official oapi-sdk-go/v3 SDK — zero external lark-cli binary dependency.
type Client struct {
	Limiter *RateLimiter

	mu              sync.RWMutex
	creds           Credentials
	httpClient      *http.Client
	tenantRefreshMu sync.Mutex
	tenantToken     string
	tenantExpiry    time.Time
	botInfoCache    *cachedBotInfo
	botInfoExpiry   time.Time
	chatNames       map[string]string
	userNames       map[string]string
	memberDenied    map[string]bool

	userRefreshMu sync.Mutex
	userMu        sync.Mutex
	userToken     *storedUserToken
	oauthStates   map[string]oauthStateEntry

	regMu sync.Mutex
	regs  map[string]*registrationSession
}

func NewClient(creds Credentials, qps float64, burst int) *Client {
	c := &Client{
		Limiter:      NewRateLimiter(qps, burst),
		httpClient:   newDirectHTTPClient(20 * time.Second),
		chatNames:    make(map[string]string),
		userNames:    make(map[string]string),
		memberDenied: make(map[string]bool),
		oauthStates:  make(map[string]oauthStateEntry),
		regs:         make(map[string]*registrationSession),
	}
	c.Configure(creds)
	return c
}

// RememberUserName caches a Feishu open_id -> display name mapping harvested from mentions, OAuth, or chat members.
func (c *Client) RememberUserName(openID, name string) {
	openID = strings.TrimSpace(openID)
	name = strings.TrimSpace(name)
	if openID == "" || name == "" {
		return
	}
	c.mu.Lock()
	c.userNames[openID] = name
	c.mu.Unlock()
}

// ResolveUserName returns a previously learned human display name for a Feishu open_id, or "".
func (c *Client) ResolveUserName(openID string) string {
	openID = strings.TrimSpace(openID)
	if openID == "" {
		return ""
	}
	c.mu.RLock()
	name := c.userNames[openID]
	c.mu.RUnlock()
	return name
}

// WarmChatMemberNames best-effort fetches member names for a chat via GET /im/v1/chats/{chat_id}/members.
// If the app lacks im:chat:readonly / im:chat.members:read, it negatively caches the chat so future calls are zero-cost.
func (c *Client) WarmChatMemberNames(ctx context.Context, chatID string) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return
	}
	c.mu.RLock()
	denied := c.memberDenied[chatID]
	c.mu.RUnlock()
	if denied {
		return
	}
	path := fmt.Sprintf("/open-apis/im/v1/chats/%s/members?member_id_type=open_id&page_size=100", url.PathEscape(chatID))
	tryWith := func(token string) bool {
		if token == "" {
			return false
		}
		if c.Limiter != nil {
			if err := c.Limiter.Wait(ctx); err != nil {
				return false
			}
		}
		var resp struct {
			Code int `json:"code"`
			Data struct {
				Items []struct {
					MemberID string `json:"member_id"`
					Name     string `json:"name"`
				} `json:"items"`
			} `json:"data"`
		}
		if err := c.doJSON(ctx, http.MethodGet, path, token, nil, &resp); err != nil || resp.Code != 0 {
			return false
		}
		for _, m := range resp.Data.Items {
			c.RememberUserName(m.MemberID, m.Name)
		}
		return true
	}
	btok, _ := c.getTenantAccessToken(ctx)
	if tryWith(btok) {
		return
	}
	utok, _ := c.getUserAccessToken(ctx)
	if tryWith(utok) {
		return
	}
	c.mu.Lock()
	c.memberDenied[chatID] = true
	c.mu.Unlock()
}

// Configure atomically updates app credentials and clears cached tenant tokens.
func (c *Client) Configure(creds Credentials) {
	creds.AppID = strings.TrimSpace(creds.AppID)
	creds.AppSecret = strings.TrimSpace(creds.AppSecret)
	if creds.Brand != "lark" {
		creds.Brand = "feishu"
	}
	c.mu.Lock()
	changedApp := c.creds.AppID != creds.AppID || c.creds.AppSecret != creds.AppSecret || c.creds.Brand != creds.Brand
	c.creds = creds
	c.botInfoCache = nil
	c.botInfoExpiry = time.Time{}
	if changedApp {
		c.tenantToken = ""
		c.tenantExpiry = time.Time{}
	}
	c.mu.Unlock()

	c.userMu.Lock()
	if changedApp && c.userToken != nil && c.userToken.AppID != creds.AppID {
		c.userToken = nil
	}
	c.loadUserTokenLocked()
	c.userMu.Unlock()
}

func (c *Client) Credentials() Credentials {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.creds
}

func (c *Client) apiBaseURL() string {
	c.mu.RLock()
	creds := c.creds
	c.mu.RUnlock()
	if strings.TrimSpace(creds.BaseURL) != "" {
		return strings.TrimRight(creds.BaseURL, "/")
	}
	if creds.Brand == "lark" {
		return lark.LarkBaseUrl
	}
	return lark.FeishuBaseUrl
}

func (c *Client) accountsBaseURL() string {
	c.mu.RLock()
	creds := c.creds
	c.mu.RUnlock()
	if strings.TrimSpace(creds.BaseURL) != "" {
		return strings.TrimRight(creds.BaseURL, "/")
	}
	if creds.Brand == "lark" {
		return "https://accounts.larksuite.com"
	}
	return "https://accounts.feishu.cn"
}

type MessageAttachment struct {
	Type     string `json:"type"` // "image" | "file"
	FileKey  string `json:"file_key"`
	FileName string `json:"file_name,omitempty"`
}

type MessageEvent struct {
	ChatID      string              `json:"chat_id"`
	ChatType    string              `json:"chat_type"`
	MessageID   string              `json:"message_id"`
	RootID      string              `json:"root_id"`
	ParentID    string              `json:"parent_id"`
	ThreadID    string              `json:"thread_id"`
	SenderID    string              `json:"sender_id"`
	MessageType string              `json:"message_type"`
	Content     string              `json:"content"`
	Attachments []MessageAttachment `json:"attachments,omitempty"`
	MentionsBot bool                `json:"mentions_bot,omitempty"`
	CreateTime  string              `json:"create_time"`
}

type ChatMessage struct {
	MessageID        string              `json:"message_id"`
	ChatID           string              `json:"chat_id"`
	ChatName         string              `json:"chat_name,omitempty"`
	RootID           string              `json:"root_id,omitempty"`
	ParentID         string              `json:"parent_id,omitempty"`
	ThreadID         string              `json:"thread_id,omitempty"`
	SenderName       string              `json:"name"`
	SenderID         string              `json:"sender_id"`
	SenderType       string              `json:"sender_type,omitempty"`
	MsgType          string              `json:"msg_type"`
	Content          string              `json:"content"`
	Attachments      []MessageAttachment `json:"attachments,omitempty"`
	MentionedOpenIDs []string            `json:"mentioned_open_ids,omitempty"`
	CreateTime       string              `json:"create_time"`
}

type ChatSummary struct {
	ChatID      string `json:"chat_id"`
	Name        string `json:"name"`
	ChatType    string `json:"chat_type"`
	ChatMode    string `json:"chat_mode,omitempty"`
	Description string `json:"description,omitempty"`
	Avatar      string `json:"avatar,omitempty"`
	UserCount   int    `json:"user_count,omitempty"`
	BotCount    int    `json:"bot_count,omitempty"`
	OwnerID     string `json:"owner_id,omitempty"`
}

type AuthBotStatus struct {
	AppID        string `json:"app_id"`
	HasAppSecret bool   `json:"has_app_secret"`
	Brand        string `json:"brand"`
	BotName      string `json:"bot_name"`
	BotAvatar    string `json:"bot_avatar"`
	BotOpenID    string `json:"bot_open_id"`
	BotReady     bool   `json:"bot_ready"`
	UserReady    bool   `json:"user_ready"`
	UserName     string `json:"user_name"`
	UserOpenID   string `json:"user_open_id"`
	Hint         string `json:"hint,omitempty"`
}

func (c *Client) GetAuthAndBotStatus(ctx context.Context) AuthBotStatus {
	creds := c.Credentials()
	st := AuthBotStatus{
		AppID:        creds.AppID,
		HasAppSecret: creds.AppSecret != "",
		Brand:        creds.Brand,
	}

	if creds.AppID == "" || creds.AppSecret == "" {
		st.Hint = "尚未绑定飞书机器人应用。点击「扫码一键创建机器人」或手动填入 App ID / App Secret 即可启用。"
		return st
	}

	c.mu.RLock()
	cached := c.botInfoCache
	cachedValid := cached != nil && cached.AppID == creds.AppID && time.Now().Before(c.botInfoExpiry)
	c.mu.RUnlock()

	if cachedValid {
		st.BotReady = cached.BotReady
		st.BotName = cached.BotName
		st.BotAvatar = cached.BotAvatar
		st.BotOpenID = cached.BotOpenID
	} else {
		token, err := c.getTenantAccessToken(ctx)
		if err != nil {
			st.Hint = fmt.Sprintf("凭据校验失败：%v", err)
			return st
		}

		var botResp struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Bot  struct {
				AppName   string `json:"app_name"`
				AvatarURL string `json:"avatar_url"`
				OpenID    string `json:"open_id"`
			} `json:"bot"`
		}
		if err := c.doJSON(ctx, http.MethodGet, "/open-apis/bot/v3/info", token, nil, &botResp); err == nil && botResp.Code == 0 {
			st.BotReady = true
			st.BotName = botResp.Bot.AppName
			st.BotAvatar = botResp.Bot.AvatarURL
			st.BotOpenID = botResp.Bot.OpenID
			c.mu.Lock()
			if c.creds.AppID == creds.AppID {
				c.botInfoCache = &cachedBotInfo{
					AppID:     creds.AppID,
					BotName:   st.BotName,
					BotAvatar: st.BotAvatar,
					BotOpenID: st.BotOpenID,
					BotReady:  true,
				}
				c.botInfoExpiry = time.Now().Add(10 * time.Minute)
			}
			c.mu.Unlock()
		} else if err != nil {
			st.Hint = fmt.Sprintf("获取机器人信息失败（请确认应用已开启「机器人」能力）：%v", err)
		} else if botResp.Code != 0 {
			st.Hint = fmt.Sprintf("获取机器人信息失败（code=%d: %s），请确认应用已启用「机器人」能力并发布版本。", botResp.Code, botResp.Msg)
		}
	}

	c.userMu.Lock()
	ut := c.userToken
	c.userMu.Unlock()
	if ut != nil && ut.AppID == creds.AppID && (ut.AccessToken != "" || ut.RefreshToken != "") {
		st.UserReady = true
		st.UserName = ut.UserName
		st.UserOpenID = ut.OpenID
	} else if st.BotReady {
		st.Hint = "Bot 已就绪，可直接私聊机器人协作；如需「免拉 Bot」搜索和旁听个人全部群聊，可在下方完成一次飞书 OAuth 个人授权。"
	}
	return st
}

// SearchChats lists or searches Feishu chats via native OpenAPI.
func (c *Client) SearchChats(ctx context.Context, query string, userReady bool) ([]ChatSummary, string, error) {
	identity := "bot"
	var (
		token string
		err   error
	)
	if userReady {
		if t, uErr := c.getUserAccessToken(ctx); uErr == nil && t != "" {
			token = t
			identity = "user"
		}
	}
	if token == "" {
		token, err = c.getTenantAccessToken(ctx)
		if err != nil {
			return nil, identity, err
		}
	}

	if c.Limiter != nil {
		if err := c.Limiter.Wait(ctx); err != nil {
			return nil, identity, err
		}
	}

	query = strings.TrimSpace(query)
	path := "/open-apis/im/v1/chats?page_size=50"
	if query != "" {
		path = "/open-apis/im/v1/chats/search?page_size=50&query=" + url.QueryEscape(query)
	}

	var resp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Items []struct {
				ChatID      string `json:"chat_id"`
				Name        string `json:"name"`
				Avatar      string `json:"avatar"`
				Description string `json:"description"`
				ChatMode    string `json:"chat_mode"`
				ChatType    string `json:"chat_type"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, token, nil, &resp); err != nil {
		return nil, identity, err
	}
	if resp.Code != 0 {
		return nil, identity, fmt.Errorf("feishu chats api error %d: %s", resp.Code, resp.Msg)
	}

	out := make([]ChatSummary, 0, len(resp.Data.Items))
	for _, it := range resp.Data.Items {
		ct := it.ChatType
		if ct == "" {
			if it.ChatMode == "p2p" {
				ct = "p2p"
			} else {
				ct = "group"
			}
		}
		if it.ChatID != "" && strings.TrimSpace(it.Name) != "" {
			c.cacheChatName(it.ChatID, it.Name)
		}
		out = append(out, ChatSummary{
			ChatID:      it.ChatID,
			Name:        it.Name,
			ChatType:    ct,
			ChatMode:    it.ChatMode,
			Description: it.Description,
			Avatar:      it.Avatar,
		})
	}
	return out, identity, nil
}

// CreateTopicChat creates a private Feishu Topic Group (chat_mode="topic") with the bot and owner
// so each top-level topic maps cleanly to an isolated concurrent Axon session.
func (c *Client) CreateTopicChat(ctx context.Context, name, description, ownerOpenID string) (ChatSummary, error) {
	if c.Limiter != nil {
		if err := c.Limiter.Wait(ctx); err != nil {
			return ChatSummary{}, err
		}
	}
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return ChatSummary{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Axon · 并发工作台"
	}
	if strings.TrimSpace(description) == "" {
		description = "1 话题 = 1 独立并发 Agent 会话：直接发新话题开任务，话题内回复续聊，免切换不串台。"
	}
	body := map[string]any{
		"name":        name,
		"description": description,
		"chat_mode":   "topic",
		"chat_type":   "private",
	}
	ownerOpenID = strings.TrimSpace(ownerOpenID)
	if ownerOpenID != "" {
		body["owner_id"] = ownerOpenID
		body["user_id_list"] = []string{ownerOpenID}
	}
	var resp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			ChatID      string `json:"chat_id"`
			Name        string `json:"name"`
			Description string `json:"description"`
			ChatMode    string `json:"chat_mode"`
			ChatType    string `json:"chat_type"`
			Avatar      string `json:"avatar"`
		} `json:"data"`
	}
	endpoint := "/open-apis/im/v1/chats?user_id_type=open_id&set_bot_manager=true"
	if err := c.doJSON(ctx, http.MethodPost, endpoint, token, body, &resp); err != nil {
		return ChatSummary{}, err
	}
	if resp.Code != 0 || resp.Data.ChatID == "" {
		return ChatSummary{}, fmt.Errorf("创建飞书话题群失败 (%d): %s（请确认机器人已开通 im:chat 建群权限，或手动建一个话题群拉入机器人后在群内发 /workspace bind）", resp.Code, resp.Msg)
	}
	if resp.Data.Name != "" {
		c.cacheChatName(resp.Data.ChatID, resp.Data.Name)
	}
	mode := resp.Data.ChatMode
	if mode == "" {
		mode = "topic"
	}
	return ChatSummary{
		ChatID:      resp.Data.ChatID,
		Name:        resp.Data.Name,
		ChatType:    resp.Data.ChatType,
		ChatMode:    mode,
		Description: resp.Data.Description,
		Avatar:      resp.Data.Avatar,
	}, nil
}

// GetChatInfo fetches metadata (name, chat_mode, chat_type, avatar, member counts) for a Feishu chat.
// It tries the bot tenant token first and falls back to the user access token when available
// (e.g. for chats where the user is a member but the bot has not been added).
func (c *Client) GetChatInfo(ctx context.Context, chatID string) (ChatSummary, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return ChatSummary{}, errors.New("chat_id is required")
	}
	fetch := func(token string) (ChatSummary, error) {
		if c.Limiter != nil {
			if err := c.Limiter.Wait(ctx); err != nil {
				return ChatSummary{}, err
			}
		}
		var resp struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				ChatMode    string          `json:"chat_mode"`
				ChatType    string          `json:"chat_type"`
				Avatar      string          `json:"avatar"`
				OwnerID     string          `json:"owner_id"`
				UserCount   json.RawMessage `json:"user_count"`
				BotCount    json.RawMessage `json:"bot_count"`
			} `json:"data"`
		}
		if err := c.doJSON(ctx, http.MethodGet, "/open-apis/im/v1/chats/"+url.PathEscape(chatID), token, nil, &resp); err != nil {
			return ChatSummary{}, err
		}
		if resp.Code != 0 {
			return ChatSummary{}, fmt.Errorf("feishu get chat error %d: %s", resp.Code, resp.Msg)
		}
		if resp.Data.Name != "" {
			c.cacheChatName(chatID, resp.Data.Name)
		}
		return ChatSummary{
			ChatID:      chatID,
			Name:        resp.Data.Name,
			ChatType:    resp.Data.ChatType,
			ChatMode:    resp.Data.ChatMode,
			Description: resp.Data.Description,
			Avatar:      resp.Data.Avatar,
			UserCount:   parseFlexInt(resp.Data.UserCount),
			BotCount:    parseFlexInt(resp.Data.BotCount),
			OwnerID:     strings.TrimSpace(resp.Data.OwnerID),
		}, nil
	}

	var firstErr error
	if token, err := c.getTenantAccessToken(ctx); err == nil && token != "" {
		info, fErr := fetch(token)
		if fErr == nil {
			return info, nil
		}
		firstErr = fErr
	} else {
		firstErr = err
	}
	if userToken, err := c.getUserAccessToken(ctx); err == nil && userToken != "" {
		if info, fErr := fetch(userToken); fErr == nil {
			return info, nil
		} else if firstErr == nil {
			firstErr = fErr
		}
	}
	if firstErr == nil {
		firstErr = errors.New("no feishu access token available")
	}
	return ChatSummary{}, firstErr
}

// ListChatMemberOpenIDs returns human member open_ids (up to page_size=20) for a chat,
// along with whether the list was truncated (hasMore). Used for deterministic P2P owner-DM verification.
func (c *Client) ListChatMemberOpenIDs(ctx context.Context, chatID string) ([]string, bool, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return nil, false, errors.New("chat_id is required")
	}
	token, err := c.getTenantAccessToken(ctx)
	if err != nil || token == "" {
		return nil, false, errors.New("bot tenant access token unavailable")
	}
	if c.Limiter != nil {
		if err := c.Limiter.Wait(ctx); err != nil {
			return nil, false, err
		}
	}
	path := fmt.Sprintf("/open-apis/im/v1/chats/%s/members?member_id_type=open_id&page_size=20", url.PathEscape(chatID))
	var resp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			HasMore bool `json:"has_more"`
			Items   []struct {
				MemberID string `json:"member_id"`
				Name     string `json:"name"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, token, nil, &resp); err != nil {
		return nil, false, err
	}
	if resp.Code != 0 {
		return nil, false, fmt.Errorf("feishu list chat members error %d: %s", resp.Code, resp.Msg)
	}
	out := make([]string, 0, len(resp.Data.Items))
	for _, it := range resp.Data.Items {
		if id := strings.TrimSpace(it.MemberID); id != "" {
			out = append(out, id)
			if strings.TrimSpace(it.Name) != "" {
				c.RememberUserName(id, it.Name)
			}
		}
	}
	return out, resp.Data.HasMore, nil
}

func parseFlexInt(raw json.RawMessage) int {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0
	}
	s = strings.Trim(s, `"`)
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func (c *Client) SendText(ctx context.Context, identity, receiveIDType, receiveID, text string) (string, error) {
	token, err := c.tokenForIdentity(ctx, identity)
	if err != nil {
		return "", err
	}
	if receiveIDType == "" {
		receiveIDType = "chat_id"
	}
	contentJSON, _ := json.Marshal(map[string]string{"text": text})
	reqBody := map[string]string{
		"receive_id": receiveID,
		"msg_type":   "text",
		"content":    string(contentJSON),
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
		return "", fmt.Errorf("feishu send message error %d: %s", resp.Code, resp.Msg)
	}
	return resp.Data.MessageID, nil
}

func (c *Client) ReplyText(ctx context.Context, identity, messageID, text string, inThread bool) (string, error) {
	token, err := c.tokenForIdentity(ctx, identity)
	if err != nil {
		return "", err
	}
	contentJSON, _ := json.Marshal(map[string]string{"text": text})
	reqBody := map[string]any{
		"msg_type":        "text",
		"content":         string(contentJSON),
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
		return "", fmt.Errorf("feishu reply message error %d: %s", resp.Code, resp.Msg)
	}
	return resp.Data.MessageID, nil
}

// SendCard sends a Feishu Interactive Card (Card JSON 2.0) and returns the created message_id.
func (c *Client) SendCard(ctx context.Context, identity, receiveIDType, receiveID string, card map[string]any) (string, error) {
	token, err := c.tokenForIdentity(ctx, identity)
	if err != nil {
		return "", err
	}
	if receiveIDType == "" {
		receiveIDType = "chat_id"
	}
	cardJSON, err := json.Marshal(card)
	if err != nil {
		return "", fmt.Errorf("marshal card: %w", err)
	}
	reqBody := map[string]string{
		"receive_id": receiveID,
		"msg_type":   "interactive",
		"content":    string(cardJSON),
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
		return "", fmt.Errorf("feishu send card error %d: %s", resp.Code, resp.Msg)
	}
	return resp.Data.MessageID, nil
}

// ReplyCard replies to a message with a Feishu Interactive Card (Card JSON 2.0).
func (c *Client) ReplyCard(ctx context.Context, identity, messageID string, card map[string]any, inThread bool) (string, error) {
	token, err := c.tokenForIdentity(ctx, identity)
	if err != nil {
		return "", err
	}
	cardJSON, err := json.Marshal(card)
	if err != nil {
		return "", fmt.Errorf("marshal card: %w", err)
	}
	reqBody := map[string]any{
		"msg_type":        "interactive",
		"content":         string(cardJSON),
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
		return "", fmt.Errorf("feishu reply card error %d: %s", resp.Code, resp.Msg)
	}
	return resp.Data.MessageID, nil
}

// PatchCard updates an existing Interactive Card message in-place (for live thinking/streaming updates).
func (c *Client) PatchCard(ctx context.Context, messageID string, card map[string]any) error {
	if strings.TrimSpace(messageID) == "" {
		return nil
	}
	if c.Limiter != nil {
		if err := c.Limiter.Wait(ctx); err != nil {
			return err
		}
	}
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return err
	}
	cardJSON, err := json.Marshal(card)
	if err != nil {
		return fmt.Errorf("marshal card: %w", err)
	}
	reqBody := map[string]string{
		"content": string(cardJSON),
	}
	var resp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID)
	if err := c.doJSON(ctx, http.MethodPatch, path, token, reqBody, &resp); err != nil {
		return err
	}
	if resp.Code != 0 {
		return fmt.Errorf("feishu patch card error %d: %s", resp.Code, resp.Msg)
	}
	return nil
}

// DownloadMessageResource downloads an image or file attachment sent to the bot.
func (c *Client) DownloadMessageResource(ctx context.Context, messageID, fileKey, resType string) ([]byte, string, error) {
	if strings.TrimSpace(messageID) == "" || strings.TrimSpace(fileKey) == "" {
		return nil, "", errors.New("message_id and file_key are required")
	}
	if resType != "file" {
		resType = "image"
	}
	if err := c.Limiter.Wait(ctx); err != nil {
		return nil, "", err
	}
	endpoint := c.apiBaseURL() + "/open-apis/im/v1/messages/" + url.PathEscape(messageID) +
		"/resources/" + url.PathEscape(fileKey) + "?type=" + url.QueryEscape(resType)

	downloadWith := func(token string) ([]byte, string, error) {
		if token == "" {
			return nil, "", errors.New("empty token")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, "", err
		}
		req.Header.Set("Authorization", "Bearer "+token)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, "", err
		}
		defer resp.Body.Close()

		data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		if err != nil {
			return nil, "", err
		}
		if resp.StatusCode >= 400 {
			return nil, "", fmt.Errorf("feishu download resource HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
		}

		filename := ""
		if cd := resp.Header.Get("Content-Disposition"); cd != "" {
			if _, params, pErr := mime.ParseMediaType(cd); pErr == nil && params["filename"] != "" {
				filename = params["filename"]
			}
		}
		if filename == "" {
			ext := ".bin"
			if resType == "image" {
				ext = sniffFeishuImageExt(data, resp.Header.Get("Content-Type"))
			} else if ct := resp.Header.Get("Content-Type"); ct != "" {
				if exts, _ := mime.ExtensionsByType(ct); len(exts) > 0 {
					ext = exts[0]
				}
			}
			filename = "feishu_" + resType + ext
		} else if resType == "image" {
			if sniffedExt := canonicalImageExtFromBytes(data); sniffedExt != "" {
				curExt := strings.ToLower(filepath.Ext(filename))
				if !imageExtMatchesCanonical(curExt, sniffedExt) {
					if curExt != "" {
						filename = strings.TrimSuffix(filename, filepath.Ext(filename)) + sniffedExt
					} else {
						filename += sniffedExt
					}
				}
			}
		}
		return data, filename, nil
	}

	// Prefer tenant_access_token (bot in chat), seamlessly fall back to user_access_token (non-bot groups).
	btok, bErr := c.getTenantAccessToken(ctx)
	if bErr == nil && btok != "" {
		if data, name, err := downloadWith(btok); err == nil {
			return data, name, nil
		}
	}
	utok, uErr := c.getUserAccessToken(ctx)
	if uErr == nil && utok != "" {
		return downloadWith(utok)
	}
	if bErr != nil {
		return nil, "", bErr
	}
	return nil, "", fmt.Errorf("feishu download resource failed for both bot and user tokens")
}

func canonicalImageExtFromBytes(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	sample := data
	if len(sample) > 512 {
		sample = sample[:512]
	}
	return canonicalImageExtForMIME(http.DetectContentType(sample))
}

func canonicalImageExtForMIME(rawMIME string) string {
	mt, _, err := mime.ParseMediaType(strings.TrimSpace(rawMIME))
	if err != nil {
		mt = strings.ToLower(strings.TrimSpace(rawMIME))
	}
	switch strings.ToLower(mt) {
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "image/bmp":
		return ".bmp"
	case "image/svg+xml":
		return ".svg"
	case "image/avif":
		return ".avif"
	default:
		return ""
	}
}

func imageExtMatchesCanonical(curExt, canonicalExt string) bool {
	if curExt == canonicalExt {
		return true
	}
	return canonicalExt == ".jpg" && curExt == ".jpeg"
}

func sniffFeishuImageExt(data []byte, contentType string) string {
	if ext := canonicalImageExtFromBytes(data); ext != "" {
		return ext
	}
	if ext := canonicalImageExtForMIME(contentType); ext != "" {
		return ext
	}
	return ".png"
}

// UploadImage uploads a local image to Feishu IM and returns its img_key for Card 2.0 embedding.
func (c *Client) UploadImage(ctx context.Context, imagePath string) (string, error) {
	f, err := os.Open(imagePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if info.Size() > 10<<20 {
		return "", fmt.Errorf("image exceeds Feishu 10MB limit (%d bytes)", info.Size())
	}

	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return "", err
	}
	if err := c.Limiter.Wait(ctx); err != nil {
		return "", err
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("image_type", "message"); err != nil {
		return "", err
	}
	part, err := mw.CreateFormFile("image", filepath.Base(imagePath))
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(part, f); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiBaseURL()+"/open-apis/im/v1/images", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			ImageKey string `json:"image_key"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("feishu upload image decode (HTTP %d): %w", resp.StatusCode, err)
	}
	if out.Code != 0 || out.Data.ImageKey == "" {
		return "", fmt.Errorf("feishu upload image error %d: %s", out.Code, out.Msg)
	}
	return out.Data.ImageKey, nil
}

func feishuFileTypeForExt(ext string) string {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".pdf":
		return "pdf"
	case ".doc", ".docx":
		return "doc"
	case ".xls", ".xlsx":
		return "xls"
	case ".ppt", ".pptx":
		return "ppt"
	case ".mp4":
		return "mp4"
	case ".opus":
		return "opus"
	default:
		return "stream"
	}
}

// UploadFile uploads a local file to Feishu IM (`POST /open-apis/im/v1/files`) and returns its file_key.
func (c *Client) UploadFile(ctx context.Context, filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return "", fmt.Errorf("cannot upload non-regular file: %s", filePath)
	}
	if info.Size() == 0 {
		return "", fmt.Errorf("file is empty: %s", filePath)
	}
	if info.Size() > 30<<20 {
		return "", fmt.Errorf("file exceeds Feishu 30MB limit (%d bytes)", info.Size())
	}

	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return "", err
	}
	if c.Limiter != nil {
		if err := c.Limiter.Wait(ctx); err != nil {
			return "", err
		}
	}

	fileName := filepath.Base(filePath)
	fileType := feishuFileTypeForExt(filepath.Ext(fileName))

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("file_type", fileType); err != nil {
		return "", err
	}
	if err := mw.WriteField("file_name", fileName); err != nil {
		return "", err
	}
	part, err := mw.CreateFormFile("file", fileName)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(part, f); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiBaseURL()+"/open-apis/im/v1/files", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			FileKey string `json:"file_key"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("feishu upload file decode (HTTP %d): %w", resp.StatusCode, err)
	}
	if out.Code != 0 || out.Data.FileKey == "" {
		return "", fmt.Errorf("feishu upload file error %d: %s", out.Code, out.Msg)
	}
	return out.Data.FileKey, nil
}

// ReplyFile replies to an existing Feishu message with a native IM file message (`msg_type: "file"`).
func (c *Client) ReplyFile(ctx context.Context, replyToMsgID, fileKey string, replyInThread bool) (string, error) {
	if strings.TrimSpace(replyToMsgID) == "" || strings.TrimSpace(fileKey) == "" {
		return "", errors.New("replyToMsgID and fileKey are required")
	}
	token, err := c.tokenForIdentity(ctx, "bot")
	if err != nil {
		return "", err
	}
	contentJSON, _ := json.Marshal(map[string]string{"file_key": fileKey})
	reqBody := map[string]any{
		"msg_type":        "file",
		"content":         string(contentJSON),
		"reply_in_thread": replyInThread,
	}
	var resp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			MessageID string `json:"message_id"`
		} `json:"data"`
	}
	path := "/open-apis/im/v1/messages/" + url.PathEscape(replyToMsgID) + "/reply"
	if err := c.doJSON(ctx, http.MethodPost, path, token, reqBody, &resp); err != nil {
		return "", err
	}
	if resp.Code != 0 {
		return "", fmt.Errorf("feishu reply file error %d: %s", resp.Code, resp.Msg)
	}
	return resp.Data.MessageID, nil
}

// SendFile sends a native IM file message (`msg_type: "file"`) to a chat or user.
func (c *Client) SendFile(ctx context.Context, receiveIDType, receiveID, fileKey string) (string, error) {
	if strings.TrimSpace(receiveID) == "" || strings.TrimSpace(fileKey) == "" {
		return "", errors.New("receiveID and fileKey are required")
	}
	token, err := c.tokenForIdentity(ctx, "bot")
	if err != nil {
		return "", err
	}
	if receiveIDType == "" {
		receiveIDType = "chat_id"
	}
	contentJSON, _ := json.Marshal(map[string]string{"file_key": fileKey})
	reqBody := map[string]string{
		"receive_id": receiveID,
		"msg_type":   "file",
		"content":    string(contentJSON),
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
		return "", fmt.Errorf("feishu send file error %d: %s", resp.Code, resp.Msg)
	}
	return resp.Data.MessageID, nil
}

func (c *Client) ListFeedShortcutChatIDs(_ context.Context, _ int) ([]string, error) {
	// Native OpenAPI focuses on explicit user-selected watchlist chats to keep permissions minimal.
	return nil, nil
}

func (c *Client) cacheChatName(chatID, name string) {
	chatID = strings.TrimSpace(chatID)
	name = strings.TrimSpace(name)
	if chatID == "" || name == "" {
		return
	}
	c.mu.Lock()
	if c.chatNames == nil {
		c.chatNames = make(map[string]string)
	}
	c.chatNames[chatID] = name
	c.mu.Unlock()
}

func (c *Client) ResolveChatName(ctx context.Context, chatID string) string {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return ""
	}
	c.mu.RLock()
	if name, ok := c.chatNames[chatID]; ok && name != "" {
		c.mu.RUnlock()
		return name
	}
	c.mu.RUnlock()

	token, err := c.getUserAccessToken(ctx)
	if err != nil || token == "" {
		token, err = c.getTenantAccessToken(ctx)
		if err != nil || token == "" {
			return ""
		}
	}
	if c.Limiter != nil {
		if err := c.Limiter.Wait(ctx); err != nil {
			return ""
		}
	}
	var resp struct {
		Code int `json:"code"`
		Data struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/open-apis/im/v1/chats/"+url.PathEscape(chatID), token, nil, &resp); err == nil && resp.Code == 0 && strings.TrimSpace(resp.Data.Name) != "" {
		c.cacheChatName(chatID, resp.Data.Name)
		return strings.TrimSpace(resp.Data.Name)
	}
	return ""
}

func (c *Client) ListRecentChatMessages(ctx context.Context, chatID string, limit int) ([]ChatMessage, error) {
	if limit <= 0 {
		limit = 20
	}
	token, err := c.getUserAccessToken(ctx)
	if err != nil || token == "" {
		// Fall back to bot token if bot is in the chat.
		token, err = c.getTenantAccessToken(ctx)
		if err != nil {
			return nil, err
		}
	}

	creds := c.Credentials()
	chatName := c.ResolveChatName(ctx, chatID)

	const maxPageSize = 50
	out := make([]ChatMessage, 0, min(limit, 256))
	pageToken := ""
	seenMsgID := make(map[string]bool)

	for len(out) < limit {
		if err := c.Limiter.Wait(ctx); err != nil {
			if len(out) > 0 {
				return out, nil
			}
			return nil, err
		}

		pageSize := limit - len(out)
		if pageSize > maxPageSize {
			pageSize = maxPageSize
		}
		path := fmt.Sprintf("/open-apis/im/v1/messages?container_id_type=chat&container_id=%s&sort_type=ByCreateTimeDesc&page_size=%d",
			url.QueryEscape(chatID), pageSize)
		if pageToken != "" {
			path += "&page_token=" + url.QueryEscape(pageToken)
		}

		var resp struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				HasMore   bool   `json:"has_more"`
				PageToken string `json:"page_token"`
				Items     []struct {
					MessageID  string `json:"message_id"`
					ChatID     string `json:"chat_id"`
					RootID     string `json:"root_id"`
					ParentID   string `json:"parent_id"`
					ThreadID   string `json:"thread_id"`
					MsgType    string `json:"msg_type"`
					CreateTime string `json:"create_time"`
					Deleted    bool   `json:"deleted"`
					Sender     struct {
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
				} `json:"items"`
			} `json:"data"`
		}
		if err := c.doJSON(ctx, http.MethodGet, path, token, nil, &resp); err != nil {
			if len(out) > 0 {
				return out, nil
			}
			return nil, err
		}
		if resp.Code != 0 {
			if len(out) > 0 {
				return out, nil
			}
			return nil, fmt.Errorf("feishu list messages error %d: %s", resp.Code, resp.Msg)
		}
		if len(resp.Data.Items) == 0 {
			break
		}

		for _, it := range resp.Data.Items {
			if it.MessageID != "" {
				if seenMsgID[it.MessageID] {
					continue
				}
				seenMsgID[it.MessageID] = true
			}
			if it.Deleted {
				continue
			}
			// Only skip messages sent by Axon's own bot app; allow monitoring/alert/approval bots!
			if it.Sender.SenderType == "app" && creds.AppID != "" && it.Sender.ID == creds.AppID {
				continue
			}
			rawContent := it.Body.Content
			var mentionedIDs []string
			for _, m := range it.Mentions {
				if m.ID != "" {
					mentionedIDs = append(mentionedIDs, m.ID)
					if m.Name != "" {
						c.RememberUserName(m.ID, m.Name)
					}
				}
				if m.Key != "" && m.Name != "" {
					rawContent = strings.ReplaceAll(rawContent, m.Key, "@"+m.Name)
				}
			}
			atts := extractMessageAttachments(it.MsgType, it.Body.Content)
			text := extractPlainMessageText(it.MsgType, rawContent)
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
				ChatID:           chatID,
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
			})
			if len(out) >= limit {
				break
			}
		}

		if !resp.Data.HasMore || strings.TrimSpace(resp.Data.PageToken) == "" {
			break
		}
		pageToken = strings.TrimSpace(resp.Data.PageToken)
	}
	return out, nil
}

func isRecalledPlaceholder(text string) bool {
	low := strings.ToLower(strings.TrimSpace(text))
	return low == "this message was recalled" || low == "该消息已撤回" || low == "此消息已撤回"
}

// BotMenuEvent represents a user clicking a custom Bot Menu item (`application.bot.menu_v6`).
type BotMenuEvent struct {
	EventKey       string
	OperatorOpenID string
	OperatorName   string
}

// CardActionEvent represents a user clicking a button or selecting an option on an Interactive Card (`card.action.trigger`).
type CardActionEvent struct {
	OperatorOpenID string
	ChatID         string
	MessageID      string
	Tag            string
	Name           string
	Option         string
	InputValue     string
	Value          map[string]any
	FormValue      map[string]any
}

// CardActionResult is returned synchronously to Feishu to show a toast and/or replace the card in-place.
type CardActionResult struct {
	ToastType string // info | success | warning | error
	ToastText string
	Card      map[string]any
}

type BotEventHandlers struct {
	OnMessage    func(MessageEvent)
	OnBotMenu    func(BotMenuEvent)
	OnCardAction func(context.Context, CardActionEvent) *CardActionResult
}

// ConsumeIMMessages opens a native Go WebSocket long connection to Feishu Open Platform
// and forwards incoming IM messages to handler.
func (c *Client) ConsumeIMMessages(ctx context.Context, _ string, handler func(MessageEvent)) error {
	return c.ConsumeBotEvents(ctx, BotEventHandlers{OnMessage: handler})
}

// ConsumeBotEvents opens a single native Go WebSocket long connection handling IM messages,
// Bot custom menus (`application.bot.menu_v6`), and Interactive Card callbacks (`card.action.trigger`).
func (c *Client) ConsumeBotEvents(ctx context.Context, handlers BotEventHandlers) error {
	creds := c.Credentials()
	if creds.AppID == "" || creds.AppSecret == "" {
		return errors.New("feishu app credentials not configured")
	}

	botStatus := c.GetAuthAndBotStatus(ctx)
	botOpenID := strings.TrimSpace(botStatus.BotOpenID)
	botName := strings.TrimSpace(botStatus.BotName)

	ed := dispatcher.NewEventDispatcher("", "")
	// Silence noisy SDK "not found handler" errors for non-actionable group lifecycle & emoji reaction events.
	ed.OnP2ChatMemberBotAddedV1(func(_ context.Context, _ *larkim.P2ChatMemberBotAddedV1) error { return nil })
	ed.OnP2ChatMemberBotDeletedV1(func(_ context.Context, _ *larkim.P2ChatMemberBotDeletedV1) error { return nil })
	ed.OnP2MessageReactionCreatedV1(func(_ context.Context, _ *larkim.P2MessageReactionCreatedV1) error { return nil })
	ed.OnP2MessageReactionDeletedV1(func(_ context.Context, _ *larkim.P2MessageReactionDeletedV1) error { return nil })
	if handlers.OnMessage != nil {
		ed.OnP2MessageReceiveV1(func(_ context.Context, event *larkim.P2MessageReceiveV1) error {
			if event == nil || event.Event == nil || event.Event.Message == nil {
				return nil
			}
			msg := event.Event.Message
			msgType := deref(msg.MessageType)
			rawContent := deref(msg.Content)
			msgID := deref(msg.MessageId)
			text := extractPlainMessageText(msgType, rawContent)
			atts := extractMessageAttachments(msgType, rawContent)
			if msgType == "merge_forward" && msgID != "" {
				if expanded, cnt, err := c.ExpandMergeForward(ctx, msgID); err == nil && cnt > 0 {
					text = expanded
				}
			}

			mentionsBot := false
			for _, m := range msg.Mentions {
				if m == nil {
					continue
				}
				mOpenID := ""
				if m.Id != nil {
					mOpenID = strings.TrimSpace(deref(m.Id.OpenId))
				}
				mName := strings.TrimSpace(deref(m.Name))
				isBot := (botOpenID != "" && mOpenID == botOpenID) || (botName != "" && strings.EqualFold(mName, botName))
				if isBot {
					mentionsBot = true
					if key := strings.TrimSpace(deref(m.Key)); key != "" {
						text = strings.TrimSpace(strings.ReplaceAll(text, key, ""))
					}
				}
			}

			if text == "" && len(atts) == 0 {
				return nil
			}

			senderID := ""
			if event.Event.Sender != nil && event.Event.Sender.SenderId != nil {
				senderID = deref(event.Event.Sender.SenderId.OpenId)
				if senderID == "" {
					senderID = deref(event.Event.Sender.SenderId.UserId)
				}
			}

			handlers.OnMessage(MessageEvent{
				ChatID:      deref(msg.ChatId),
				ChatType:    deref(msg.ChatType),
				MessageID:   deref(msg.MessageId),
				RootID:      deref(msg.RootId),
				ParentID:    deref(msg.ParentId),
				ThreadID:    deref(msg.ThreadId),
				SenderID:    senderID,
				MessageType: msgType,
				Content:     text,
				Attachments: atts,
				MentionsBot: mentionsBot,
				CreateTime:  deref(msg.CreateTime),
			})
			return nil
		})
	}
	if handlers.OnBotMenu != nil {
		ed.OnP2BotMenuV6(func(_ context.Context, event *larkapplication.P2BotMenuV6) error {
			if event == nil || event.Event == nil {
				return nil
			}
			ev := BotMenuEvent{
				EventKey: deref(event.Event.EventKey),
			}
			if event.Event.Operator != nil {
				ev.OperatorName = deref(event.Event.Operator.OperatorName)
				if event.Event.Operator.OperatorId != nil {
					ev.OperatorOpenID = deref(event.Event.Operator.OperatorId.OpenId)
				}
			}
			if ev.EventKey != "" && ev.OperatorOpenID != "" {
				handlers.OnBotMenu(ev)
			}
			return nil
		})
	}
	if handlers.OnCardAction != nil {
		ed.OnP2CardActionTrigger(func(cbCtx context.Context, event *callback.CardActionTriggerEvent) (*callback.CardActionTriggerResponse, error) {
			if event == nil || event.Event == nil {
				return &callback.CardActionTriggerResponse{}, nil
			}
			req := event.Event
			ca := CardActionEvent{}
			if req.Operator != nil {
				ca.OperatorOpenID = req.Operator.OpenID
			}
			if req.Context != nil {
				ca.ChatID = req.Context.OpenChatID
				ca.MessageID = req.Context.OpenMessageID
			}
			if req.Action != nil {
				ca.Tag = req.Action.Tag
				ca.Name = req.Action.Name
				ca.Option = req.Action.Option
				ca.InputValue = req.Action.InputValue
				ca.Value = req.Action.Value
				ca.FormValue = req.Action.FormValue
			}
			res := handlers.OnCardAction(cbCtx, ca)
			if res == nil {
				return &callback.CardActionTriggerResponse{}, nil
			}
			out := &callback.CardActionTriggerResponse{}
			if res.ToastText != "" {
				tType := res.ToastType
				if tType == "" {
					tType = "info"
				}
				out.Toast = &callback.Toast{
					Type:    tType,
					Content: res.ToastText,
				}
			}
			if res.Card != nil {
				out.Card = &callback.Card{
					Type: "raw",
					Data: res.Card,
				}
			}
			return out, nil
		})
	}

	wsClient := larkws.NewClient(
		creds.AppID,
		creds.AppSecret,
		larkws.WithEventHandler(ed),
		larkws.WithDomain(c.apiBaseURL()),
		larkws.WithAutoReconnect(true),
		larkws.WithLogLevel(larkcore.LogLevelWarn),
		larkws.WithHttpClient(newDirectHTTPClient(30*time.Second)),
	)
	return wsClient.Start(ctx)
}

func (c *Client) tokenForIdentity(ctx context.Context, identity string) (string, error) {
	if c.Limiter != nil {
		if err := c.Limiter.Wait(ctx); err != nil {
			return "", err
		}
	}
	if identity == "user" {
		return c.getUserAccessToken(ctx)
	}
	return c.getTenantAccessToken(ctx)
}

func (c *Client) getTenantAccessToken(ctx context.Context) (string, error) {
	c.mu.RLock()
	creds := c.creds
	cached := c.tenantToken
	expiry := c.tenantExpiry
	c.mu.RUnlock()

	if creds.AppID == "" || creds.AppSecret == "" {
		return "", errors.New("feishu app_id / app_secret not configured")
	}
	if cached != "" && time.Now().Add(2*time.Minute).Before(expiry) {
		return cached, nil
	}

	c.tenantRefreshMu.Lock()
	defer c.tenantRefreshMu.Unlock()

	c.mu.RLock()
	creds = c.creds
	cached = c.tenantToken
	expiry = c.tenantExpiry
	c.mu.RUnlock()

	if creds.AppID == "" || creds.AppSecret == "" {
		return "", errors.New("feishu app_id / app_secret not configured")
	}
	if cached != "" && time.Now().Add(2*time.Minute).Before(expiry) {
		return cached, nil
	}

	reqBody := map[string]string{
		"app_id":     creds.AppID,
		"app_secret": creds.AppSecret,
	}
	var resp struct {
		Code              int    `json:"code"`
		Msg               string `json:"msg"`
		TenantAccessToken string `json:"tenant_access_token"`
		Expire            int    `json:"expire"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/open-apis/auth/v3/tenant_access_token/internal", "", reqBody, &resp); err != nil {
		return "", err
	}
	if resp.Code != 0 || resp.TenantAccessToken == "" {
		return "", fmt.Errorf("feishu tenant_access_token error %d: %s", resp.Code, resp.Msg)
	}

	ttl := time.Duration(resp.Expire) * time.Second
	if ttl <= 0 {
		ttl = 90 * time.Minute
	}
	c.mu.Lock()
	if c.creds.AppID == creds.AppID && c.creds.AppSecret == creds.AppSecret {
		c.tenantToken = resp.TenantAccessToken
		c.tenantExpiry = time.Now().Add(ttl)
	}
	c.mu.Unlock()
	return resp.TenantAccessToken, nil
}

func (c *Client) doJSON(ctx context.Context, method, path, bearerToken string, reqBody any, out any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
	}

	fullURL := path
	if !strings.HasPrefix(path, "http://") && !strings.HasPrefix(path, "https://") {
		fullURL = c.apiBaseURL() + path
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests {
		backoff := 15 * time.Second
		if ra := resp.Header.Get("Retry-After"); ra != "" {
			if sec, err := strconv.Atoi(strings.TrimSpace(ra)); err == nil && sec > 0 {
				backoff = time.Duration(sec) * time.Second
			}
		}
		c.Limiter.Backoff(backoff)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 && len(raw) == 0 {
		return fmt.Errorf("feishu HTTP %d", resp.StatusCode)
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			if resp.StatusCode >= 400 {
				return fmt.Errorf("feishu HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
			}
			return fmt.Errorf("decode feishu response: %w", err)
		}
	}
	return nil
}

func extractMessageAttachments(msgType, rawContent string) []MessageAttachment {
	rawContent = strings.TrimSpace(rawContent)
	if rawContent == "" {
		return nil
	}
	switch msgType {
	case "image":
		var payload struct {
			ImageKey string `json:"image_key"`
		}
		if json.Unmarshal([]byte(rawContent), &payload) == nil && payload.ImageKey != "" {
			return []MessageAttachment{{Type: "image", FileKey: payload.ImageKey, FileName: "image.png"}}
		}
	case "file":
		var payload struct {
			FileKey  string `json:"file_key"`
			FileName string `json:"file_name"`
		}
		if json.Unmarshal([]byte(rawContent), &payload) == nil && payload.FileKey != "" {
			name := strings.TrimSpace(payload.FileName)
			if name == "" {
				name = "attachment.bin"
			}
			return []MessageAttachment{{Type: "file", FileKey: payload.FileKey, FileName: name}}
		}
	case "post":
		type postAttPayload struct {
			Content [][]struct {
				Tag      string `json:"tag"`
				ImageKey string `json:"image_key"`
			} `json:"content"`
		}
		extractFrom := func(p postAttPayload) []MessageAttachment {
			var out []MessageAttachment
			idx := 0
			for _, para := range p.Content {
				for _, node := range para {
					if node.Tag == "img" && node.ImageKey != "" {
						idx++
						out = append(out, MessageAttachment{
							Type:     "image",
							FileKey:  node.ImageKey,
							FileName: fmt.Sprintf("post_image_%d.png", idx),
						})
					}
				}
			}
			return out
		}
		var payload postAttPayload
		if json.Unmarshal([]byte(rawContent), &payload) == nil && len(payload.Content) > 0 {
			return extractFrom(payload)
		}
		var localized map[string]postAttPayload
		if json.Unmarshal([]byte(rawContent), &localized) == nil {
			for _, lang := range []string{"zh_cn", "en_us", "ja_jp"} {
				if b, ok := localized[lang]; ok && len(b.Content) > 0 {
					return extractFrom(b)
				}
			}
			for _, b := range localized {
				if len(b.Content) > 0 {
					return extractFrom(b)
				}
			}
		}
	}
	return nil
}

func extractPlainMessageText(msgType, rawContent string) string {
	rawContent = strings.TrimSpace(rawContent)
	if rawContent == "" {
		return ""
	}
	switch msgType {
	case "", "text":
		var payload struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(rawContent), &payload) == nil && payload.Text != "" {
			return strings.TrimSpace(mentionPlaceholderRe.ReplaceAllString(payload.Text, ""))
		}
		return strings.TrimSpace(mentionPlaceholderRe.ReplaceAllString(rawContent, ""))
	case "post":
		type postBody struct {
			Title   string              `json:"title"`
			Content [][]postContentNode `json:"content"`
		}
		var payload postBody
		if json.Unmarshal([]byte(rawContent), &payload) == nil && (payload.Title != "" || len(payload.Content) > 0) {
			return formatPostText(payload.Title, payload.Content)
		}
		// Some Feishu endpoints wrap post payloads under locale keys (e.g. {"zh_cn": {...}}).
		var localized map[string]postBody
		if json.Unmarshal([]byte(rawContent), &localized) == nil {
			for _, lang := range []string{"zh_cn", "en_us", "ja_jp"} {
				if b, ok := localized[lang]; ok && (b.Title != "" || len(b.Content) > 0) {
					return formatPostText(b.Title, b.Content)
				}
			}
			for _, b := range localized {
				if b.Title != "" || len(b.Content) > 0 {
					return formatPostText(b.Title, b.Content)
				}
			}
		}
	case "interactive":
		var card any
		if json.Unmarshal([]byte(rawContent), &card) == nil {
			var parts []string
			seen := make(map[string]bool)
			collectInteractiveCardText(card, &parts, seen)
			joined := strings.TrimSpace(strings.Join(parts, "\n"))
			if len([]rune(joined)) > 800 {
				joined = string([]rune(joined)[:800]) + "..."
			}
			return joined
		}
	}
	return ""
}

type postContentNode struct {
	Tag  string `json:"tag"`
	Text string `json:"text"`
	Href string `json:"href"`
}

func formatPostText(title string, content [][]postContentNode) string {
	var parts []string
	if t := strings.TrimSpace(mentionPlaceholderRe.ReplaceAllString(title, "")); t != "" {
		parts = append(parts, t)
	}
	for _, para := range content {
		var line strings.Builder
		for _, node := range para {
			switch node.Tag {
			case "text", "md", "code_block":
				line.WriteString(node.Text)
			case "a":
				txt := strings.TrimSpace(node.Text)
				href := strings.TrimSpace(node.Href)
				if txt != "" && href != "" && txt != href {
					line.WriteString(txt + " (" + href + ")")
				} else if txt != "" {
					line.WriteString(txt)
				} else if href != "" {
					line.WriteString(href)
				}
			}
		}
		if s := strings.TrimSpace(mentionPlaceholderRe.ReplaceAllString(line.String(), "")); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func collectInteractiveCardText(v any, out *[]string, seen map[string]bool) {
	if len(*out) >= 30 {
		return
	}
	switch x := v.(type) {
	case map[string]any:
		// Prefer card header title first if present.
		if title, ok := x["title"].(string); ok {
			appendCardText(title, out, seen)
		}
		if hdr, ok := x["header"].(map[string]any); ok {
			collectInteractiveCardText(hdr, out, seen)
		}
		for _, key := range []string{"content", "text"} {
			if s, ok := x[key].(string); ok {
				appendCardText(s, out, seen)
			}
		}
		for _, key := range []string{"title", "body", "elements", "fields", "columns", "text", "content", "extra"} {
			if sub, ok := x[key]; ok {
				if _, isStr := sub.(string); !isStr {
					collectInteractiveCardText(sub, out, seen)
				}
			}
		}
	case []any:
		for _, item := range x {
			collectInteractiveCardText(item, out, seen)
		}
	}
}

func appendCardText(s string, out *[]string, seen map[string]bool) {
	s = strings.TrimSpace(mentionPlaceholderRe.ReplaceAllString(s, ""))
	if s == "" || len([]rune(s)) < 2 {
		return
	}
	if isCardUpgradePlaceholder(s) {
		return
	}
	if seen[s] {
		return
	}
	seen[s] = true
	*out = append(*out, s)
}

func isCardUpgradePlaceholder(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	return strings.Contains(s, "请升级至最新版本客户端") ||
		strings.Contains(low, "please upgrade to the latest version")
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// newDirectHTTPClient avoids local SOCKS/HTTP proxy env vars that often break open.feishu.cn TLS.
func newDirectHTTPClient(timeout time.Duration) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
	}
}
