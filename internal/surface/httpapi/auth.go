package httpapi

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/auth"
)

const oauthStateTTL = 10 * time.Minute

// AuthHandler serves /api/v1/auth/* endpoints for session inspection, token login/logout,
// and pluggable OAuth SSO flows.
type AuthHandler struct {
	mgr *auth.Manager
}

// NewAuthHandler constructs a standalone AuthHandler backed by mgr.
func NewAuthHandler(mgr *auth.Manager) *AuthHandler {
	return &AuthHandler{mgr: mgr}
}

// Register attaches all /api/v1/auth/* routes to mux.
func (h *AuthHandler) Register(mux *http.ServeMux) {
	if mux == nil {
		return
	}
	mux.HandleFunc("/api/v1/auth/me", h.handleMe)
	mux.HandleFunc("/api/v1/auth/providers", h.handleProviders)
	mux.HandleFunc("/api/v1/auth/login", h.handleLogin)
	mux.HandleFunc("/api/v1/auth/logout", h.handleLogout)
	mux.HandleFunc("/api/v1/auth/oauth/", h.handleOAuthSubroutes)
}

// RegisterAuthRoutes registers auth endpoints on mux without modifying Server struct layout.
func (s *Server) RegisterAuthRoutes(mux *http.ServeMux, mgr *auth.Manager) {
	NewAuthHandler(mgr).Register(mux)
}

type oauthStatePayload struct {
	State     string `json:"state"`
	Provider  string `json:"provider"`
	ReturnTo  string `json:"return_to"`
	IssuedAt  int64  `json:"issued_at"`
	ExpiresAt int64  `json:"expires_at"`
}

func (h *AuthHandler) handleMe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")

	if h == nil || h.mgr == nil || h.mgr.Mode() == auth.ModeNone {
		p := auth.LocalOwnerPrincipal()
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated": true,
			"auth_mode":     auth.ModeNone,
			"principal":     p,
			"providers":     []auth.ProviderInfo{},
		})
		return
	}

	providers := h.mgr.Providers()
	if providers == nil {
		providers = []auth.ProviderInfo{}
	}
	p, ok := h.mgr.AuthenticateRequest(r.Context(), r)
	var principal any
	if ok {
		principal = p
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": ok,
		"auth_mode":     h.mgr.Mode(),
		"principal":     principal,
		"providers":     providers,
	})
}

func (h *AuthHandler) handleProviders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")

	mode := auth.ModeNone
	providers := []auth.ProviderInfo{}
	if h != nil && h.mgr != nil {
		mode = h.mgr.Mode()
		if list := h.mgr.Providers(); list != nil {
			providers = list
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"auth_mode": mode,
		"providers": providers,
	})
}

func (h *AuthHandler) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")

	if h == nil || h.mgr == nil {
		writeErr(w, http.StatusServiceUnavailable, "auth manager not initialized")
		return
	}
	if h.mgr.Mode() == auth.ModeNone {
		p := auth.LocalOwnerPrincipal()
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated": true,
			"auth_mode":     auth.ModeNone,
			"principal":     p,
		})
		return
	}

	var req struct {
		Token    string `json:"token"`
		Provider string `json:"provider,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		writeErr(w, http.StatusBadRequest, "missing token")
		return
	}

	var (
		principal auth.Principal
		err       error
	)
	if provName := strings.TrimSpace(req.Provider); provName != "" {
		prov, ok := h.mgr.Provider(provName)
		if !ok {
			writeErr(w, http.StatusNotFound, auth.ErrProviderNotFound.Error())
			return
		}
		principal, err = prov.AuthenticateToken(r.Context(), token)
	} else {
		principal, err = h.mgr.AuthenticateToken(r.Context(), token)
	}
	if err != nil {
		writeErr(w, http.StatusUnauthorized, auth.ErrInvalidCredentials.Error())
		return
	}

	rawSessionToken, sess, err := h.mgr.CreateSession(r.Context(), principal)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to create auth session")
		return
	}

	setSessionCookie(w, r, rawSessionToken, sess.ExpiresAt, h.mgr.SessionTTL())
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"auth_mode":     h.mgr.Mode(),
		"principal":     principal,
		"expires_at":    sess.ExpiresAt,
	})
}

func (h *AuthHandler) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")

	if h != nil && h.mgr != nil {
		if c, err := r.Cookie(auth.SessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
			_ = h.mgr.DeleteSession(r.Context(), c.Value)
		}
		if bearer := auth.ExtractBearerToken(r); bearer != "" {
			_ = h.mgr.DeleteSession(r.Context(), bearer)
		}
	}

	clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
}

func (h *AuthHandler) handleOAuthSubroutes(w http.ResponseWriter, r *http.Request) {
	sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/auth/oauth/"), "/")
	parts := strings.Split(sub, "/")
	if len(parts) != 2 || parts[0] == "" {
		writeErr(w, http.StatusNotFound, "unknown oauth route")
		return
	}
	providerName := parts[0]
	action := parts[1]

	switch action {
	case "start":
		h.handleOAuthStart(w, r, providerName)
	case "callback":
		h.handleOAuthCallback(w, r, providerName)
	default:
		writeErr(w, http.StatusNotFound, "unknown oauth action")
	}
}

func (h *AuthHandler) handleOAuthStart(w http.ResponseWriter, r *http.Request, providerName string) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")

	if h == nil || h.mgr == nil {
		writeErr(w, http.StatusServiceUnavailable, "auth manager not initialized")
		return
	}
	ip, ok := h.mgr.InteractiveProvider(providerName)
	if !ok {
		writeErr(w, http.StatusNotFound, auth.ErrProviderNotFound.Error())
		return
	}

	state, err := randomHexToken(24)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to generate oauth state")
		return
	}

	returnTo := auth.SanitizeReturnTo(r.URL.Query().Get("return_to"))
	redirectURI := buildOAuthCallbackURL(r, providerName)

	authURL, err := ip.BeginLogin(r.Context(), state, redirectURI)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	now := time.Now().UTC()
	payload := oauthStatePayload{
		State:     state,
		Provider:  providerName,
		ReturnTo:  returnTo,
		IssuedAt:  now.Unix(),
		ExpiresAt: now.Add(oauthStateTTL).Unix(),
	}
	encoded, err := encodeOAuthStateCookie(payload)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to encode oauth state")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     auth.OAuthStateCookieName,
		Value:    encoded,
		Path:     oauthStateCookiePath(r),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPSRequest(r),
		MaxAge:   int(oauthStateTTL.Seconds()),
		Expires:  now.Add(oauthStateTTL),
	})

	http.Redirect(w, r, authURL, http.StatusFound)
}

func (h *AuthHandler) handleOAuthCallback(w http.ResponseWriter, r *http.Request, providerName string) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")

	// Always clear one-time CSRF state cookie on callback arrival.
	clearOAuthStateCookie(w, r)

	if h == nil || h.mgr == nil {
		writeErr(w, http.StatusServiceUnavailable, "auth manager not initialized")
		return
	}
	ip, ok := h.mgr.InteractiveProvider(providerName)
	if !ok {
		writeErr(w, http.StatusNotFound, auth.ErrProviderNotFound.Error())
		return
	}

	if errParam := strings.TrimSpace(r.URL.Query().Get("error")); errParam != "" {
		desc := strings.TrimSpace(r.URL.Query().Get("error_description"))
		if desc != "" {
			writeErr(w, http.StatusBadRequest, errParam+": "+desc)
		} else {
			writeErr(w, http.StatusBadRequest, errParam)
		}
		return
	}

	stateParam := strings.TrimSpace(r.URL.Query().Get("state"))
	codeParam := strings.TrimSpace(r.URL.Query().Get("code"))
	if stateParam == "" || codeParam == "" {
		writeErr(w, http.StatusBadRequest, "missing oauth state or code")
		return
	}

	stateCookie, err := r.Cookie(auth.OAuthStateCookieName)
	if err != nil || strings.TrimSpace(stateCookie.Value) == "" {
		writeErr(w, http.StatusBadRequest, "missing or expired oauth state cookie")
		return
	}
	payload, err := decodeOAuthStateCookie(stateCookie.Value)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid oauth state cookie")
		return
	}
	if payload.Provider != providerName {
		writeErr(w, http.StatusBadRequest, "oauth state provider mismatch")
		return
	}
	if time.Now().UTC().Unix() > payload.ExpiresAt {
		writeErr(w, http.StatusBadRequest, "oauth state expired")
		return
	}
	if subtle.ConstantTimeCompare([]byte(payload.State), []byte(stateParam)) != 1 {
		writeErr(w, http.StatusBadRequest, "invalid oauth state")
		return
	}

	redirectURI := buildOAuthCallbackURL(r, providerName)
	principal, err := ip.HandleCallback(r.Context(), codeParam, redirectURI)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}

	rawSessionToken, sess, err := h.mgr.CreateSession(r.Context(), principal)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to create auth session")
		return
	}

	setSessionCookie(w, r, rawSessionToken, sess.ExpiresAt, h.mgr.SessionTTL())

	// Defense-in-depth: sanitize return_to again right before issuing redirect.
	returnTo := auth.SanitizeReturnTo(payload.ReturnTo)
	if bp := BasePathFromContext(r.Context()); bp != "" {
		if returnTo == "/" {
			returnTo = bp + "/"
		} else if returnTo != bp && !strings.HasPrefix(returnTo, bp+"/") {
			returnTo = bp + returnTo
		}
	}
	http.Redirect(w, r, returnTo, http.StatusFound)
}

func sessionCookiePath(r *http.Request) string {
	if r != nil {
		if bp := BasePathFromContext(r.Context()); bp != "" {
			return bp + "/"
		}
	}
	return "/"
}

func oauthStateCookiePath(r *http.Request) string {
	if r != nil {
		if bp := BasePathFromContext(r.Context()); bp != "" {
			return bp + "/api/v1/auth/oauth/"
		}
	}
	return "/api/v1/auth/oauth/"
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, rawToken string, expiresAt time.Time, ttl time.Duration) {
	maxAge := int(ttl.Seconds())
	if maxAge <= 0 {
		maxAge = int(auth.DefaultSessionTTL.Seconds())
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    rawToken,
		Path:     sessionCookiePath(r),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPSRequest(r),
		MaxAge:   maxAge,
		Expires:  expiresAt,
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    "",
		Path:     sessionCookiePath(r),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPSRequest(r),
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
	})
}

func clearOAuthStateCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.OAuthStateCookieName,
		Value:    "",
		Path:     oauthStateCookiePath(r),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPSRequest(r),
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
	})
}

func buildOAuthCallbackURL(r *http.Request, providerName string) string {
	scheme := "http"
	if isHTTPSRequest(r) {
		scheme = "https"
	}
	host := r.Host
	if host == "" {
		host = "127.0.0.1:7788"
	}
	return scheme + "://" + host + BasePathFromContext(r.Context()) + "/api/v1/auth/oauth/" + url.PathEscape(providerName) + "/callback"
}

func isHTTPSRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if idx := strings.IndexByte(proto, ','); idx >= 0 {
		proto = strings.TrimSpace(proto[:idx])
	}
	return strings.EqualFold(proto, "https")
}

func randomHexToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func encodeOAuthStateCookie(p oauthStatePayload) (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeOAuthStateCookie(encoded string) (oauthStatePayload, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return oauthStatePayload{}, err
	}
	var p oauthStatePayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return oauthStatePayload{}, err
	}
	return p, nil
}
