package auth_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/auth"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/surface/httpapi"
)

type fakeFeishuAdapter struct {
	authURLBase string
	usersByCode map[string]auth.FeishuSSOUser
	lastState   string
	lastRedir   string
}

func (f *fakeFeishuAdapter) BuildAuthURL(_ context.Context, state, redirectURI string) (string, error) {
	f.lastState = state
	f.lastRedir = redirectURI
	q := url.Values{}
	q.Set("state", state)
	q.Set("redirect_uri", redirectURI)
	return f.authURLBase + "?" + q.Encode(), nil
}

func (f *fakeFeishuAdapter) ExchangeCodeForUser(_ context.Context, code, _ string) (auth.FeishuSSOUser, error) {
	u, ok := f.usersByCode[code]
	if !ok {
		return auth.FeishuSSOUser{}, errors.New("invalid code")
	}
	return u, nil
}

func newTestSQLiteStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("store.Open(:memory:): %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.MigrateAuthTables(); err != nil {
		t.Fatalf("MigrateAuthTables: %v", err)
	}
	return st
}

func TestModeNonePassthrough(t *testing.T) {
	mgr := auth.NewManager(auth.ManagerConfig{Mode: auth.ModeNone})
	mux := http.NewServeMux()
	httpapi.NewAuthHandler(mgr).Register(mux)
	mux.HandleFunc("/api/v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		p, ok := auth.PrincipalFromContext(r.Context())
		if !ok {
			http.Error(w, "missing principal", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(p)
	})

	handler := mgr.Middleware(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 in none mode, got %d: %s", rec.Code, rec.Body.String())
	}
	var p auth.Principal
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode principal: %v", err)
	}
	if p.Subject != "local-owner" || p.Provider != auth.ModeNone {
		t.Fatalf("unexpected local owner principal: %+v", p)
	}

	meRec := httptest.NewRecorder()
	handler.ServeHTTP(meRec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil))
	if meRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/v1/auth/me, got %d", meRec.Code)
	}
	var meResp struct {
		Authenticated bool   `json:"authenticated"`
		AuthMode      string `json:"auth_mode"`
	}
	if err := json.Unmarshal(meRec.Body.Bytes(), &meResp); err != nil {
		t.Fatalf("decode /me: %v", err)
	}
	if !meResp.Authenticated || meResp.AuthMode != auth.ModeNone {
		t.Fatalf("unexpected /me response: %+v", meResp)
	}
}

func TestAdminTokenLoginCookieLogoutRevocation(t *testing.T) {
	st := newTestSQLiteStore(t)
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	rawAdminSecret := "axon-super-secret-admin-token-42"
	hashedAdminSecret := auth.HashNodeToken(rawAdminSecret)

	mgr := auth.NewManager(auth.ManagerConfig{
		Mode:       auth.ModeToken,
		SessionTTL: 2 * time.Hour,
		Store:      st,
		Now:        clock,
	})
	mgr.RegisterProvider(auth.NewAdminTokenProvider(hashedAdminSecret))

	mux := http.NewServeMux()
	httpapi.NewAuthHandler(mgr).Register(mux)
	mux.HandleFunc("/api/v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		_ = json.NewEncoder(w).Encode(p)
	})
	handler := mgr.Middleware(mux)

	// 1. Unauthenticated API request -> 401 JSON with auth_mode.
	unauthRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", unauthRec.Code)
	}
	var errResp map[string]string
	if err := json.Unmarshal(unauthRec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("decode 401 JSON: %v", err)
	}
	if errResp["error"] != "authentication required" || errResp["auth_mode"] != auth.ModeToken {
		t.Fatalf("unexpected 401 payload: %+v", errResp)
	}

	// 2. Invalid token login -> 401.
	badLoginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(`{"token":"wrong-token"}`))
	badLoginRec := httptest.NewRecorder()
	handler.ServeHTTP(badLoginRec, badLoginReq)
	if badLoginRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on bad login, got %d", badLoginRec.Code)
	}

	// 3. Invalid Bearer token -> 401.
	badBearerReq := httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil)
	badBearerReq.Header.Set("Authorization", "Bearer nope")
	badBearerRec := httptest.NewRecorder()
	handler.ServeHTTP(badBearerRec, badBearerReq)
	if badBearerRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on invalid bearer, got %d", badBearerRec.Code)
	}

	// 4. Valid Bearer admin token directly -> 200.
	bearerReq := httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil)
	bearerReq.Header.Set("Authorization", "Bearer "+rawAdminSecret)
	bearerRec := httptest.NewRecorder()
	handler.ServeHTTP(bearerRec, bearerReq)
	if bearerRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid admin bearer, got %d: %s", bearerRec.Code, bearerRec.Body.String())
	}

	// 5. Valid login -> sets HttpOnly SameSite=Lax cookie and stores ONLY SHA-256 hash in SQLite.
	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(`{"token":"`+rawAdminSecret+`"}`))
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on login, got %d: %s", loginRec.Code, loginRec.Body.String())
	}

	var sessionCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == auth.SessionCookieName {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatalf("expected %s cookie on login", auth.SessionCookieName)
	}
	if !sessionCookie.HttpOnly || sessionCookie.SameSite != http.SameSiteLaxMode || sessionCookie.Path != "/" {
		t.Fatalf("unexpected cookie attributes: %+v", sessionCookie)
	}

	// Raw session token must NOT exist in SQLite; only its SHA-256 hash should be stored.
	if _, err := st.GetAuthSession(context.Background(), sessionCookie.Value); !errors.Is(err, auth.ErrSessionNotFound) {
		t.Fatalf("expected raw token NOT to be stored in SQLite, got err=%v", err)
	}
	storedSess, err := st.GetAuthSession(context.Background(), auth.HashSessionToken(sessionCookie.Value))
	if err != nil {
		t.Fatalf("expected hashed session in SQLite: %v", err)
	}
	if storedSess.Subject != "admin" || storedSess.Provider != "admin_token" {
		t.Fatalf("unexpected stored session: %+v", storedSess)
	}

	// 6. Access protected API using cookie -> 200.
	cookieReq := httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil)
	cookieReq.AddCookie(sessionCookie)
	cookieRec := httptest.NewRecorder()
	handler.ServeHTTP(cookieRec, cookieReq)
	if cookieRec.Code != http.StatusOK {
		t.Fatalf("expected 200 with session cookie, got %d", cookieRec.Code)
	}

	// 7. Logout revokes server session and clears cookie.
	logoutReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	logoutReq.AddCookie(sessionCookie)
	logoutRec := httptest.NewRecorder()
	handler.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on logout, got %d", logoutRec.Code)
	}
	var clearedCookie *http.Cookie
	for _, c := range logoutRec.Result().Cookies() {
		if c.Name == auth.SessionCookieName {
			clearedCookie = c
			break
		}
	}
	if clearedCookie == nil || clearedCookie.MaxAge >= 0 {
		t.Fatalf("expected logout to expire cookie, got %+v", clearedCookie)
	}

	// 8. Reusing revoked cookie -> 401.
	revokedReq := httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil)
	revokedReq.AddCookie(sessionCookie)
	revokedRec := httptest.NewRecorder()
	handler.ServeHTTP(revokedRec, revokedReq)
	if revokedRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after session revocation, got %d", revokedRec.Code)
	}

	// 9. Prune expired sessions in SQLite.
	_, _, err = mgr.CreateSession(context.Background(), auth.Principal{Subject: "temp", Provider: "admin_token"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	now = now.Add(3 * time.Hour)
	pruned, err := mgr.PruneExpiredSessions(context.Background())
	if err != nil || pruned != 1 {
		t.Fatalf("expected 1 pruned session, got pruned=%d err=%v", pruned, err)
	}
}

func TestNodeTokenPathsAndPublicBypass(t *testing.T) {
	mgr := auth.NewManager(auth.ManagerConfig{
		Mode: auth.ModeToken,
		NodeTokenValidator: func(_ context.Context, token string) (string, bool) {
			if token == "axn_valid_node_secret" {
				return "tok_node_1", true
			}
			return "", false
		},
	})
	mgr.RegisterProvider(auth.NewAdminTokenProvider("admin-secret"))

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/v1/nodes/tunnel", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/assets/main.js", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/v1/external-sessions/upload", func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		_ = json.NewEncoder(w).Encode(p)
	})
	mux.HandleFunc("/api/v1/external-sessions/manifest", func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		_ = json.NewEncoder(w).Encode(p)
	})
	mux.HandleFunc("/api/v1/nodes/node-1/sync-status", func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		_ = json.NewEncoder(w).Encode(p)
	})
	mux.HandleFunc("/api/v1/sessions", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	httpapi.NewAuthHandler(mgr).Register(mux)

	handler := mgr.Middleware(mux)

	// Public bypass paths (including PWA manifest, service worker, offline page, and icons) must work without auth.
	for _, path := range []string{
		"/healthz",
		"/api/v1/auth/providers",
		"/api/v1/nodes/tunnel",
		"/",
		"/assets/main.js",
		"/favicon.ico",
		"/manifest.webmanifest",
		"/sw.js",
		"/offline.html",
		"/icon-192.png",
		"/icon-512-maskable.png",
		"/apple-touch-icon.png",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 on public path %s, got %d", path, rec.Code)
		}
	}

	// Node-token paths reject unauthenticated and invalid tokens, accept valid node token and user token.
	nodeEndpoints := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/external-sessions/upload"},
		{http.MethodGet, "/api/v1/external-sessions/manifest"},
		{http.MethodPost, "/api/v1/nodes/node-1/sync-status"},
	}
	for _, ep := range nodeEndpoints {
		// Unauthenticated -> 401.
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(ep.method, ep.path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 unauthenticated on %s, got %d", ep.path, rec.Code)
		}

		// Valid node Bearer token -> 200 with node principal.
		nodeReq := httptest.NewRequest(ep.method, ep.path, nil)
		nodeReq.Header.Set("Authorization", "Bearer axn_valid_node_secret")
		nodeRec := httptest.NewRecorder()
		handler.ServeHTTP(nodeRec, nodeReq)
		if nodeRec.Code != http.StatusOK {
			t.Fatalf("expected 200 with node token on %s, got %d: %s", ep.path, nodeRec.Code, nodeRec.Body.String())
		}
		var p auth.Principal
		if err := json.Unmarshal(nodeRec.Body.Bytes(), &p); err != nil {
			t.Fatalf("decode node principal on %s: %v", ep.path, err)
		}
		if p.Subject != "node:tok_node_1" || p.Provider != "node_token" {
			t.Fatalf("unexpected node principal on %s: %+v", ep.path, p)
		}

		// Valid user admin token -> also 200.
		userReq := httptest.NewRequest(ep.method, ep.path, nil)
		userReq.Header.Set("Authorization", "Bearer admin-secret")
		userRec := httptest.NewRecorder()
		handler.ServeHTTP(userRec, userReq)
		if userRec.Code != http.StatusOK {
			t.Fatalf("expected 200 with user token on %s, got %d", ep.path, userRec.Code)
		}
	}

	// Privilege separation: node token must NOT grant access to general user API endpoints.
	privReq := httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil)
	privReq.Header.Set("Authorization", "Bearer axn_valid_node_secret")
	privRec := httptest.NewRecorder()
	handler.ServeHTTP(privRec, privReq)
	if privRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when using node token on /api/v1/sessions, got %d", privRec.Code)
	}
}

func TestHashVerifyAndMaskNodeToken(t *testing.T) {
	raw := "axn_9f8e7d6c5b4a3210fedcba9876543210"
	hashed := auth.HashNodeToken(raw)
	if !strings.HasPrefix(hashed, "sha256:") || len(hashed) != len("sha256:")+64 {
		t.Fatalf("unexpected HashNodeToken output: %q", hashed)
	}
	if auth.HashNodeToken("") != "" {
		t.Fatalf("expected empty hash for empty input")
	}

	// Hashed storage verification (including uppercase hex normalization).
	if !auth.VerifyNodeToken(hashed, raw) {
		t.Fatalf("expected VerifyNodeToken to accept matching hashed token")
	}
	if !auth.VerifyNodeToken("sha256:"+strings.ToUpper(strings.TrimPrefix(hashed, "sha256:")), raw) {
		t.Fatalf("expected VerifyNodeToken to accept uppercase hex digest")
	}
	if auth.VerifyNodeToken(hashed, raw+"x") {
		t.Fatalf("expected VerifyNodeToken to reject wrong candidate for hashed token")
	}

	// Legacy plaintext storage verification (zero-downtime migration).
	if !auth.VerifyNodeToken(raw, raw) {
		t.Fatalf("expected VerifyNodeToken to accept matching legacy plaintext token")
	}
	if auth.VerifyNodeToken(raw, "axn_wrong") {
		t.Fatalf("expected VerifyNodeToken to reject wrong candidate for legacy token")
	}
	if auth.VerifyNodeToken("", raw) || auth.VerifyNodeToken(hashed, "") {
		t.Fatalf("expected VerifyNodeToken to reject empty stored/candidate")
	}

	// MaskToken checks.
	if got := auth.MaskToken(raw); got != "axn_9f...3210" {
		t.Fatalf("unexpected MaskToken(%q) = %q", raw, got)
	}
	if got := auth.MaskToken("short"); got != "****" {
		t.Fatalf("unexpected MaskToken(short) = %q", got)
	}
	if got := auth.MaskToken(hashed); !strings.HasPrefix(got, "sha256:") || !strings.Contains(got, "...") {
		t.Fatalf("unexpected MaskToken(hashed) = %q", got)
	}
}

func TestFeishuSSOFlowAndOpenRedirectSanitization(t *testing.T) {
	st := newTestSQLiteStore(t)
	adapter := &fakeFeishuAdapter{
		authURLBase: "https://accounts.feishu.cn/open-apis/authen/v1/authorize",
		usersByCode: map[string]auth.FeishuSSOUser{
			"good-code": {
				OpenID:      "ou_owner_1",
				DisplayName: "Alice",
				AvatarURL:   "https://example.com/alice.png",
			},
			"unlisted-code": {
				OpenID:      "ou_intruder",
				DisplayName: "Mallory",
			},
		},
	}

	mgr := auth.NewManager(auth.ManagerConfig{
		Mode:  auth.ModeFeishuSSO,
		Store: st,
	})
	mgr.RegisterProvider(auth.NewFeishuSSOProvider(
		adapter,
		auth.WithFeishuOwnerOpenID("ou_owner_1"),
		auth.WithFeishuAllowedOpenIDs([]string{"ou_owner_1"}),
	))

	mux := http.NewServeMux()
	httpapi.NewAuthHandler(mgr).Register(mux)
	handler := mgr.Middleware(mux)

	// Start OAuth with an open-redirect attempt -> must be sanitized to "/".
	startReq := httptest.NewRequest(http.MethodGet, "http://axon.local/api/v1/auth/oauth/feishu/start?return_to=https://evil.com/steal", nil)
	startRec := httptest.NewRecorder()
	handler.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusFound {
		t.Fatalf("expected 302 on oauth start, got %d: %s", startRec.Code, startRec.Body.String())
	}
	var stateCookie *http.Cookie
	for _, c := range startRec.Result().Cookies() {
		if c.Name == auth.OAuthStateCookieName {
			stateCookie = c
			break
		}
	}
	if stateCookie == nil || !stateCookie.HttpOnly {
		t.Fatalf("expected HttpOnly %s cookie, got %+v", auth.OAuthStateCookieName, stateCookie)
	}

	// Callback with mismatched state -> 400.
	badStateReq := httptest.NewRequest(http.MethodGet, "http://axon.local/api/v1/auth/oauth/feishu/callback?code=good-code&state=wrong", nil)
	badStateReq.AddCookie(stateCookie)
	badStateRec := httptest.NewRecorder()
	handler.ServeHTTP(badStateRec, badStateReq)
	if badStateRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on state mismatch, got %d", badStateRec.Code)
	}

	// Callback with non-allowlisted user -> 401.
	deniedReq := httptest.NewRequest(http.MethodGet, "http://axon.local/api/v1/auth/oauth/feishu/callback?code=unlisted-code&state="+url.QueryEscape(adapter.lastState), nil)
	deniedReq.AddCookie(stateCookie)
	deniedRec := httptest.NewRecorder()
	handler.ServeHTTP(deniedRec, deniedReq)
	if deniedRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for non-allowlisted user, got %d", deniedRec.Code)
	}

	// Valid callback -> sets axon_session cookie and redirects safely to "/" (NOT evil.com!).
	cbReq := httptest.NewRequest(http.MethodGet, "http://axon.local/api/v1/auth/oauth/feishu/callback?code=good-code&state="+url.QueryEscape(adapter.lastState), nil)
	cbReq.AddCookie(stateCookie)
	cbRec := httptest.NewRecorder()
	handler.ServeHTTP(cbRec, cbReq)
	if cbRec.Code != http.StatusFound {
		t.Fatalf("expected 302 on valid callback, got %d: %s", cbRec.Code, cbRec.Body.String())
	}
	if loc := cbRec.Header().Get("Location"); loc != "/" {
		t.Fatalf("expected open-redirect attempt to be sanitized to '/', got %q", loc)
	}
	var sessCookie *http.Cookie
	for _, c := range cbRec.Result().Cookies() {
		if c.Name == auth.SessionCookieName {
			sessCookie = c
			break
		}
	}
	if sessCookie == nil || sessCookie.Value == "" {
		t.Fatalf("expected session cookie after OAuth callback")
	}

	// SanitizeReturnTo unit cases.
	returnCases := []struct {
		in   string
		want string
	}{
		{"", "/"},
		{"/", "/"},
		{"/sessions/abc?tab=files#L10", "/sessions/abc?tab=files#L10"},
		{"https://evil.com", "/"},
		{"http://evil.com/path", "/"},
		{"//evil.com/path", "/"},
		{"///evil.com", "/"},
		{"/\\evil.com", "/"},
		{"javascript:alert(1)", "/"},
		{"relative/path", "/"},
		{"/ok\r\nLocation: https://evil.com", "/"},
	}
	for _, tc := range returnCases {
		if got := auth.SanitizeReturnTo(tc.in); got != tc.want {
			t.Errorf("SanitizeReturnTo(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestIsAllowedWSOrigin(t *testing.T) {
	httpapi.SetAllowedWSOrigins([]string{"https://ui.corp.example.com"})
	t.Cleanup(func() { httpapi.SetAllowedWSOrigins(nil) })

	makeReq := func(host, origin string, useTLS bool) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "http://"+host+"/api/v1/nodes/n1/pty", nil)
		r.Host = host
		if useTLS {
			r.TLS = &tls.ConnectionState{}
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		return r
	}

	cases := []struct {
		name   string
		host   string
		origin string
		useTLS bool
		want   bool
	}{
		{"empty origin (CLI client)", "127.0.0.1:7788", "", false, true},
		{"exact same host", "axon.example.com:7788", "https://axon.example.com:7788", true, true},
		{"same host default https port", "axon.example.com", "https://axon.example.com:443", true, true},
		{"loopback vite dev to 127.0.0.1", "127.0.0.1:7788", "http://localhost:5173", false, true},
		{"loopback ipv6 to localhost", "localhost:7788", "http://[::1]:3000", false, true},
		{"configured allowed origin", "api.corp.example.com", "https://ui.corp.example.com", true, true},
		{"configured origin wrong scheme", "api.corp.example.com", "http://ui.corp.example.com", false, false},
		{"cross-origin attacker to localhost", "127.0.0.1:7788", "https://evil.com", false, false},
		{"localhost subdomain spoof", "127.0.0.1:7788", "https://localhost.evil.com", false, false},
		{"null origin sandbox iframe", "127.0.0.1:7788", "null", false, false},
		{"non-http scheme", "127.0.0.1:7788", "javascript://localhost:7788", false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := makeReq(tc.host, tc.origin, tc.useTLS)
			if got := httpapi.IsAllowedWSOrigin(req); got != tc.want {
				t.Fatalf("IsAllowedWSOrigin(host=%q, origin=%q) = %v, want %v", tc.host, tc.origin, got, tc.want)
			}
		})
	}
}

func TestSensitivePreviewPathDenylist(t *testing.T) {
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(sshDir, "id_rsa")
	if err := os.WriteFile(keyPath, []byte("PRIVATE KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkToKey := filepath.Join(home, "innocent.txt")
	if err := os.Symlink(keyPath, symlinkToKey); err != nil {
		t.Fatal(err)
	}

	denied := []string{
		filepath.Join(home, ".ssh", "config"),
		filepath.Join(home, ".ssh", "id_rsa"),
		filepath.Join(home, ".axon", "axon.db"),
		filepath.Join(home, ".axon", "config.json"),
		filepath.Join(home, ".aws", "credentials"),
		filepath.Join(home, ".gnupg", "secring.gpg"),
		filepath.Join(home, ".kube", "config"),
		filepath.Join(home, ".codex", "auth.json"),
		filepath.Join(home, "workspace", "id_rsa"),
		filepath.Join(home, "workspace", "id_ed25519"),
		symlinkToKey,
	}
	for _, p := range denied {
		if !httpapi.IsSensitivePreviewPath(p, home) {
			t.Errorf("expected sensitive path %q to be denied", p)
		}
	}

	allowed := []string{
		filepath.Join(home, "projects", "axon", "main.go"),
		filepath.Join(home, ".codex", "config.toml"),
		filepath.Join(home, "README.md"),
	}
	for _, p := range allowed {
		if httpapi.IsSensitivePreviewPath(p, home) {
			t.Errorf("expected normal path %q to be allowed", p)
		}
	}
}

func TestFeishuSSOFailClosedAndRoleAssignment(t *testing.T) {
	adapter := &fakeFeishuAdapter{
		authURLBase: "https://accounts.feishu.cn/open-apis/authen/v1/authorize",
		usersByCode: map[string]auth.FeishuSSOUser{
			"owner-code":  {OpenID: "ou_owner", DisplayName: "Owner"},
			"member-code": {OpenID: "ou_member", DisplayName: "Member"},
			"other-code":  {OpenID: "ou_other", DisplayName: "Other"},
		},
	}

	// 1. Both ownerOpenID and allowedOpenIDs empty -> must fail closed.
	emptyProv := auth.NewFeishuSSOProvider(adapter)
	if _, err := emptyProv.HandleCallback(context.Background(), "owner-code", "http://axon.local/cb"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("expected fail-closed ErrInvalidCredentials when owner and allowlist are empty, got %v", err)
	}

	// 2. ownerOpenID empty, allowedOpenIDs non-empty -> allowlisted user gets member role (never owner/admin).
	allowOnlyProv := auth.NewFeishuSSOProvider(adapter, auth.WithFeishuAllowedOpenIDs([]string{"ou_member"}))
	p, err := allowOnlyProv.HandleCallback(context.Background(), "member-code", "http://axon.local/cb")
	if err != nil {
		t.Fatalf("expected allowlisted member to succeed, got %v", err)
	}
	if len(p.Roles) != 1 || p.Roles[0] != "member" {
		t.Fatalf("expected member role when ownerOpenID is empty, got %v", p.Roles)
	}
	if _, err := allowOnlyProv.HandleCallback(context.Background(), "other-code", "http://axon.local/cb"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("expected non-allowlisted user to fail, got %v", err)
	}

	// 3. ownerOpenID set, allowedOpenIDs empty -> only owner allowed, with owner/admin roles.
	ownerOnlyProv := auth.NewFeishuSSOProvider(adapter, auth.WithFeishuOwnerOpenID("ou_owner"))
	ownerP, err := ownerOnlyProv.HandleCallback(context.Background(), "owner-code", "http://axon.local/cb")
	if err != nil {
		t.Fatalf("expected owner to succeed, got %v", err)
	}
	if len(ownerP.Roles) != 2 || ownerP.Roles[0] != "owner" || ownerP.Roles[1] != "admin" {
		t.Fatalf("expected owner/admin roles for owner, got %v", ownerP.Roles)
	}
	if _, err := ownerOnlyProv.HandleCallback(context.Background(), "other-code", "http://axon.local/cb"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("expected non-owner to be rejected when allowedOpenIDs is empty, got %v", err)
	}

	// 4. Both ownerOpenID and allowedOpenIDs set -> owner gets owner/admin, allowlisted gets member, others rejected.
	bothProv := auth.NewFeishuSSOProvider(
		adapter,
		auth.WithFeishuOwnerOpenID("ou_owner"),
		auth.WithFeishuAllowedOpenIDs([]string{"ou_member"}),
	)
	if pOwner, err := bothProv.HandleCallback(context.Background(), "owner-code", "http://axon.local/cb"); err != nil || len(pOwner.Roles) != 2 || pOwner.Roles[0] != "owner" {
		t.Fatalf("expected owner to succeed with owner/admin, got p=%+v err=%v", pOwner, err)
	}
	if pMember, err := bothProv.HandleCallback(context.Background(), "member-code", "http://axon.local/cb"); err != nil || len(pMember.Roles) != 1 || pMember.Roles[0] != "member" {
		t.Fatalf("expected member to succeed with member role, got p=%+v err=%v", pMember, err)
	}
	if _, err := bothProv.HandleCallback(context.Background(), "other-code", "http://axon.local/cb"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("expected unlisted user to fail, got %v", err)
	}
}

func TestCSRFOriginProtection(t *testing.T) {
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// ModeNone must still block cross-origin state-changing browser requests.
	noneMgr := auth.NewManager(auth.ManagerConfig{Mode: auth.ModeNone})
	noneHandler := noneMgr.Middleware(okHandler)

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req := httptest.NewRequest(method, "http://127.0.0.1:7788/api/v1/sessions", nil)
		req.Host = "127.0.0.1:7788"
		req.Header.Set("Origin", "https://evil.example.com")
		rec := httptest.NewRecorder()
		noneHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s with untrusted Origin in ModeNone: expected 403, got %d (%s)", method, rec.Code, rec.Body.String())
		}
		var payload map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || payload["error"] != "forbidden cross-origin request" {
			t.Fatalf("unexpected 403 payload: %s", rec.Body.String())
		}
	}

	// CLI/curl without Origin header must still pass in ModeNone.
	cliReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7788/api/v1/sessions", nil)
	cliReq.Host = "127.0.0.1:7788"
	cliRec := httptest.NewRecorder()
	noneHandler.ServeHTTP(cliRec, cliReq)
	if cliRec.Code != http.StatusOK {
		t.Fatalf("POST without Origin in ModeNone: expected 200, got %d", cliRec.Code)
	}

	// Safe GET with cross-origin Origin is not blocked by CSRF check.
	getReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7788/api/v1/sessions", nil)
	getReq.Host = "127.0.0.1:7788"
	getReq.Header.Set("Origin", "https://evil.example.com")
	getRec := httptest.NewRecorder()
	noneHandler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET with Origin in ModeNone: expected 200, got %d", getRec.Code)
	}

	// Configured allowed origin passes in token mode when authenticated.
	tokMgr := auth.NewManager(auth.ManagerConfig{
		Mode:             auth.ModeToken,
		AllowedWSOrigins: []string{"https://ui.corp.example.com"},
	})
	tokMgr.RegisterProvider(auth.NewAdminTokenProvider("secret-token"))
	tokHandler := tokMgr.Middleware(okHandler)

	allowedReq := httptest.NewRequest(http.MethodPost, "https://api.corp.example.com/api/v1/sessions", nil)
	allowedReq.Host = "api.corp.example.com"
	allowedReq.Header.Set("Origin", "https://ui.corp.example.com")
	allowedReq.Header.Set("Authorization", "Bearer secret-token")
	allowedRec := httptest.NewRecorder()
	tokHandler.ServeHTTP(allowedRec, allowedReq)
	if allowedRec.Code != http.StatusOK {
		t.Fatalf("POST with allowed Origin + valid bearer: expected 200, got %d (%s)", allowedRec.Code, allowedRec.Body.String())
	}

	nullOriginReq := httptest.NewRequest(http.MethodPost, "https://api.corp.example.com/api/v1/sessions", nil)
	nullOriginReq.Host = "api.corp.example.com"
	nullOriginReq.Header.Set("Origin", "null")
	nullOriginReq.Header.Set("Authorization", "Bearer secret-token")
	nullOriginRec := httptest.NewRecorder()
	tokHandler.ServeHTTP(nullOriginRec, nullOriginReq)
	if nullOriginRec.Code != http.StatusForbidden {
		t.Fatalf("POST with null Origin: expected 403, got %d", nullOriginRec.Code)
	}
}
