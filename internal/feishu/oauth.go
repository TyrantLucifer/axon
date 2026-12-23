package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type storedUserToken struct {
	AppID        string    `json:"app_id"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ExpiresAt    time.Time `json:"expires_at"`
	OpenID       string    `json:"open_id"`
	UserName     string    `json:"user_name"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type oauthStateEntry struct {
	RedirectURI string
	CreatedAt   time.Time
}

type UserTokenInfo struct {
	OpenID   string `json:"open_id"`
	UserName string `json:"user_name"`
}

// Note: im:message.send_as_user is a restricted allowlist-only scope on enterprise Feishu tenants
// and causes OAuth error 20027 if requested by standard self-built apps. Keep defaultUserOAuthScope
// strictly within universally grantable read/search scopes so user login always succeeds.
const defaultUserOAuthScope = "im:chat:read im:message:readonly im:message.group_msg:get_as_user im:message.p2p_msg:get_as_user search:message offline_access"

// StartUserOAuth builds a Feishu OAuth 2.0 Authorization Code URL with CSRF state.
func (c *Client) StartUserOAuth(redirectURI string) (authURL string, state string, err error) {
	creds := c.Credentials()
	if creds.AppID == "" || creds.AppSecret == "" {
		return "", "", errors.New("请先创建或绑定飞书机器人应用（App ID / App Secret）")
	}
	redirectURI = strings.TrimSpace(redirectURI)
	if redirectURI == "" {
		return "", "", errors.New("redirect_uri 不能为空")
	}

	state = randomHex(12)
	c.userMu.Lock()
	// Prune expired CSRF states (>15m).
	now := time.Now()
	for k, v := range c.oauthStates {
		if now.Sub(v.CreatedAt) > 15*time.Minute {
			delete(c.oauthStates, k)
		}
	}
	c.oauthStates[state] = oauthStateEntry{
		RedirectURI: redirectURI,
		CreatedAt:   now,
	}
	c.userMu.Unlock()

	q := url.Values{}
	q.Set("client_id", creds.AppID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("scope", defaultUserOAuthScope)
	q.Set("state", state)

	authURL = c.accountsBaseURL() + "/open-apis/authen/v1/authorize?" + q.Encode()
	return authURL, state, nil
}

// CompleteUserOAuth exchanges the OAuth authorization code for a user_access_token + refresh_token,
// fetches the user's name & open_id, and persists the token to `<dataDir>/feishu_user_token.json` (0600).
func (c *Client) CompleteUserOAuth(ctx context.Context, code, state string) (UserTokenInfo, error) {
	creds := c.Credentials()
	if creds.AppID == "" || creds.AppSecret == "" {
		return UserTokenInfo{}, errors.New("feishu app credentials not configured")
	}
	code = strings.TrimSpace(code)
	state = strings.TrimSpace(state)
	if code == "" || state == "" {
		return UserTokenInfo{}, errors.New("missing OAuth code or state")
	}

	c.userMu.Lock()
	entry, ok := c.oauthStates[state]
	delete(c.oauthStates, state)
	c.userMu.Unlock()
	if !ok || time.Since(entry.CreatedAt) > 15*time.Minute {
		return UserTokenInfo{}, errors.New("授权链接已过期或无效，请重新点击「飞书个人 OAuth 授权」")
	}

	reqBody := map[string]string{
		"grant_type":    "authorization_code",
		"client_id":     creds.AppID,
		"client_secret": creds.AppSecret,
		"code":          code,
		"redirect_uri":  entry.RedirectURI,
	}
	var tokenResp struct {
		Code             int    `json:"code"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
		AccessToken      string `json:"access_token"`
		RefreshToken     string `json:"refresh_token"`
		ExpiresIn        int    `json:"expires_in"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/open-apis/authen/v2/oauth/token", "", reqBody, &tokenResp); err != nil {
		return UserTokenInfo{}, fmt.Errorf("exchange user OAuth token: %w", err)
	}
	if tokenResp.Code != 0 || tokenResp.AccessToken == "" {
		msg := tokenResp.ErrorDescription
		if msg == "" {
			msg = tokenResp.Error
		}
		return UserTokenInfo{}, fmt.Errorf("飞书换取用户 Token 失败 (code=%d): %s", tokenResp.Code, msg)
	}

	ttl := time.Duration(tokenResp.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 2 * time.Hour
	}

	ut := &storedUserToken{
		AppID:        creds.AppID,
		AccessToken:  tokenResp.AccessToken,
		RefreshToken: tokenResp.RefreshToken,
		ExpiresAt:    time.Now().Add(ttl),
		UpdatedAt:    time.Now().UTC(),
	}

	// Best-effort fetch user display name and open_id.
	var userResp struct {
		Code int `json:"code"`
		Data struct {
			Name   string `json:"name"`
			OpenID string `json:"open_id"`
		} `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/open-apis/authen/v1/user_info", ut.AccessToken, nil, &userResp); err == nil && userResp.Code == 0 {
		ut.UserName = userResp.Data.Name
		ut.OpenID = userResp.Data.OpenID
	}

	c.userMu.Lock()
	c.userToken = ut
	_ = c.saveUserTokenLocked()
	c.userMu.Unlock()

	return UserTokenInfo{
		OpenID:   ut.OpenID,
		UserName: ut.UserName,
	}, nil
}

// SSOUserInfo contains user profile details returned by a stateless Feishu/Lark SSO OAuth login.
type SSOUserInfo struct {
	OpenID      string
	UnionID     string
	DisplayName string
	AvatarURL   string
	Email       string
}

// BuildSSOAuthorizeURL builds a stateless Feishu/Lark OAuth 2.0 login URL for Web UI SSO.
// Unlike StartUserOAuth, this requests minimal identity scopes and does not persist ingestor tokens.
func (c *Client) BuildSSOAuthorizeURL(state, redirectURI string) (string, error) {
	creds := c.Credentials()
	if creds.AppID == "" || creds.AppSecret == "" {
		return "", errors.New("feishu app credentials not configured")
	}
	q := url.Values{}
	q.Set("client_id", creds.AppID)
	q.Set("redirect_uri", strings.TrimSpace(redirectURI))
	q.Set("response_type", "code")
	q.Set("state", strings.TrimSpace(state))
	return c.accountsBaseURL() + "/open-apis/authen/v1/authorize?" + q.Encode(), nil
}

// ExchangeSSOCode exchanges a Feishu SSO authorization code for user profile identity without
// mutating the personal ingestor OAuth token store.
func (c *Client) ExchangeSSOCode(ctx context.Context, code, redirectURI string) (SSOUserInfo, error) {
	creds := c.Credentials()
	if creds.AppID == "" || creds.AppSecret == "" {
		return SSOUserInfo{}, errors.New("feishu app credentials not configured")
	}
	reqBody := map[string]string{
		"grant_type":    "authorization_code",
		"client_id":     creds.AppID,
		"client_secret": creds.AppSecret,
		"code":          strings.TrimSpace(code),
		"redirect_uri":  strings.TrimSpace(redirectURI),
	}
	var tokenResp struct {
		Code             int    `json:"code"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
		AccessToken      string `json:"access_token"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/open-apis/authen/v2/oauth/token", "", reqBody, &tokenResp); err != nil {
		return SSOUserInfo{}, fmt.Errorf("exchange feishu SSO token: %w", err)
	}
	if tokenResp.Code != 0 || tokenResp.AccessToken == "" {
		msg := tokenResp.ErrorDescription
		if msg == "" {
			msg = tokenResp.Error
		}
		return SSOUserInfo{}, fmt.Errorf("feishu SSO token exchange failed (code=%d): %s", tokenResp.Code, msg)
	}

	var userResp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Name      string `json:"name"`
			OpenID    string `json:"open_id"`
			UnionID   string `json:"union_id"`
			AvatarURL string `json:"avatar_url"`
			Email     string `json:"email"`
		} `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/open-apis/authen/v1/user_info", tokenResp.AccessToken, nil, &userResp); err != nil {
		return SSOUserInfo{}, fmt.Errorf("fetch feishu SSO user_info: %w", err)
	}
	if userResp.Code != 0 {
		return SSOUserInfo{}, fmt.Errorf("feishu SSO user_info failed (code=%d): %s", userResp.Code, userResp.Msg)
	}
	return SSOUserInfo{
		OpenID:      userResp.Data.OpenID,
		UnionID:     userResp.Data.UnionID,
		DisplayName: userResp.Data.Name,
		AvatarURL:   userResp.Data.AvatarURL,
		Email:       userResp.Data.Email,
	}, nil
}

// LogoutUser clears the cached and persisted personal OAuth token.
func (c *Client) LogoutUser() error {
	c.userMu.Lock()
	defer c.userMu.Unlock()
	c.userToken = nil
	p := c.userTokenPath()
	if p == "" {
		return nil
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (c *Client) getUserAccessToken(ctx context.Context) (string, error) {
	creds := c.Credentials()
	if creds.AppID == "" || creds.AppSecret == "" {
		return "", errors.New("feishu app credentials not configured")
	}

	// Fast path: read cached token under userMu without holding the lock across HTTP I/O.
	c.userMu.Lock()
	if c.userToken == nil {
		c.loadUserTokenLocked()
	}
	if c.userToken == nil || c.userToken.AppID != creds.AppID {
		c.userMu.Unlock()
		return "", errors.New("user OAuth token not authorized")
	}
	if c.userToken.AccessToken != "" && time.Now().Add(2*time.Minute).Before(c.userToken.ExpiresAt) {
		tok := c.userToken.AccessToken
		c.userMu.Unlock()
		return tok, nil
	}
	c.userMu.Unlock()

	// Slow path: serialize token refresh via dedicated userRefreshMu while leaving userMu free.
	c.userRefreshMu.Lock()
	defer c.userRefreshMu.Unlock()

	creds = c.Credentials()
	if creds.AppID == "" || creds.AppSecret == "" {
		return "", errors.New("feishu app credentials not configured")
	}

	c.userMu.Lock()
	if c.userToken == nil {
		c.loadUserTokenLocked()
	}
	if c.userToken == nil || c.userToken.AppID != creds.AppID {
		c.userMu.Unlock()
		return "", errors.New("user OAuth token not authorized")
	}
	if c.userToken.AccessToken != "" && time.Now().Add(2*time.Minute).Before(c.userToken.ExpiresAt) {
		tok := c.userToken.AccessToken
		c.userMu.Unlock()
		return tok, nil
	}
	refreshToken := c.userToken.RefreshToken
	c.userMu.Unlock()

	if refreshToken == "" {
		return "", errors.New("user OAuth token expired; please re-authorize")
	}

	reqBody := map[string]string{
		"grant_type":    "refresh_token",
		"client_id":     creds.AppID,
		"client_secret": creds.AppSecret,
		"refresh_token": refreshToken,
	}
	var resp struct {
		Code             int    `json:"code"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
		AccessToken      string `json:"access_token"`
		RefreshToken     string `json:"refresh_token"`
		ExpiresIn        int    `json:"expires_in"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/open-apis/authen/v2/oauth/token", "", reqBody, &resp); err != nil {
		return "", fmt.Errorf("refresh user token: %w", err)
	}
	if resp.Code != 0 || resp.AccessToken == "" {
		return "", fmt.Errorf("refresh user token failed (code=%d): %s", resp.Code, resp.ErrorDescription)
	}
	ttl := time.Duration(resp.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 2 * time.Hour
	}

	c.userMu.Lock()
	// Guard against overwriting a newer user authorization that landed while refresh was in flight.
	if c.userToken != nil && c.userToken.AppID == creds.AppID && c.userToken.RefreshToken == refreshToken {
		c.userToken.AccessToken = resp.AccessToken
		if resp.RefreshToken != "" {
			c.userToken.RefreshToken = resp.RefreshToken
		}
		c.userToken.ExpiresAt = time.Now().Add(ttl)
		c.userToken.UpdatedAt = time.Now().UTC()
		_ = c.saveUserTokenLocked()
		tok := c.userToken.AccessToken
		c.userMu.Unlock()
		return tok, nil
	}
	if c.userToken != nil && c.userToken.AppID == creds.AppID && c.userToken.AccessToken != "" {
		tok := c.userToken.AccessToken
		c.userMu.Unlock()
		return tok, nil
	}
	c.userMu.Unlock()
	return "", errors.New("user OAuth credentials changed during refresh")
}

func (c *Client) userTokenPath() string {
	creds := c.Credentials()
	if strings.TrimSpace(creds.DataDir) == "" {
		return ""
	}
	return filepath.Join(creds.DataDir, "feishu_user_token.json")
}

func (c *Client) loadUserTokenLocked() {
	p := c.userTokenPath()
	if p == "" {
		return
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var ut storedUserToken
	if json.Unmarshal(raw, &ut) == nil && ut.AppID != "" {
		if creds := c.Credentials(); creds.AppID == "" || ut.AppID == creds.AppID {
			c.userToken = &ut
		}
	}
}

func (c *Client) saveUserTokenLocked() error {
	p := c.userTokenPath()
	if p == "" || c.userToken == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(c.userToken, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
