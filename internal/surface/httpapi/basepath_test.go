package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestWrapBasePathMiddlewareAndStaticRewrite(t *testing.T) {
	dist := fstest.MapFS{
		"index.html": {Data: []byte(`<!doctype html>
<html lang="zh-CN">
  <head>
    <meta charset="UTF-8" />
    <link rel="manifest" href="/manifest.webmanifest" />
    <link rel="icon" type="image/svg+xml" href="/favicon.svg" />
    <link rel="apple-touch-icon" sizes="180x180" href="/apple-touch-icon.png" />
    <script type="module" crossorigin src="/assets/index-abc.js"></script>
    <link rel="stylesheet" crossorigin href="/assets/index-def.css" />
  </head>
  <body><div id="root"></div></body>
</html>`)},
		"offline.html": {Data: []byte(`<!doctype html><html><head><title>Offline</title></head><body>offline</body></html>`)},
		"manifest.webmanifest": {Data: []byte(`{
  "id": "/",
  "name": "Axon",
  "start_url": "/",
  "scope": "/",
  "display": "standalone",
  "icons": [
    {"src": "/icon-192.png", "sizes": "192x192", "type": "image/png", "purpose": "any"},
    {"src": "/icon-512-maskable.png", "sizes": "512x512", "type": "image/png", "purpose": "maskable"}
  ],
  "shortcuts": [
    {"name": "工作台", "url": "/", "icons": [{"src": "/icon-192.png", "sizes": "192x192"}]},
    {"name": "收件箱", "url": "/inbox", "icons": [{"src": "/icon-192.png", "sizes": "192x192"}]}
  ]
}`)},
		"sw.js":               {Data: []byte("const CACHE_NAME = 'axon-shell-v4';")},
		"assets/index-abc.js": {Data: []byte("console.log('axon');")},
		"icon-192.png":        {Data: []byte("\x89PNG\r\n\x1a\nfake")},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/ping", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{
			"path":      r.URL.Path,
			"base_path": BasePathFromContext(r.Context()),
			"oauth_cb":  buildOAuthCallbackURL(r, "feishu"),
			"cookie_p":  sessionCookiePath(r),
		})
	})
	mux.Handle("/", NewStaticHandler(dist))

	handler := WrapBasePathMiddleware(func() string { return "/axon" }, mux)

	t.Run("redirects bare /axon to /axon/ preserving query", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/axon?session=s1", nil))
		if rec.Code != http.StatusFound {
			t.Fatalf("expected 302, got %d", rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "/axon/?session=s1" {
			t.Fatalf("expected Location=/axon/?session=s1, got %q", loc)
		}
	})

	t.Run("rewrites index.html for /axon/ and SPA route /axon/inbox", func(t *testing.T) {
		for _, target := range []string{"/axon/", "/axon/inbox"} {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: expected 200, got %d", target, rec.Code)
			}
			body := rec.Body.String()
			for _, want := range []string{
				`<meta name="axon-base-path" content="/axon" />`,
				`window.__AXON_BASE_PATH__="/axon";`,
				`href="/axon/manifest.webmanifest"`,
				`href="/axon/favicon.svg"`,
				`href="/axon/apple-touch-icon.png"`,
				`src="/axon/assets/index-abc.js"`,
				`href="/axon/assets/index-def.css"`,
			} {
				if !strings.Contains(body, want) {
					t.Fatalf("%s: expected body to contain %q, got:\n%s", target, want, body)
				}
			}
		}
	})

	t.Run("rewrites manifest.webmanifest scope, icons, and shortcuts under /axon", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/axon/manifest.webmanifest", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		var m map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatalf("unmarshal manifest: %v", err)
		}
		for _, k := range []string{"id", "start_url", "scope"} {
			if m[k] != "/axon/" {
				t.Fatalf("expected manifest.%s=/axon/, got %v", k, m[k])
			}
		}
		icons := m["icons"].([]any)
		if icons[0].(map[string]any)["src"] != "/axon/icon-192.png" {
			t.Fatalf("unexpected icon[0].src: %v", icons[0])
		}
		shortcuts := m["shortcuts"].([]any)
		if shortcuts[0].(map[string]any)["url"] != "/axon/" {
			t.Fatalf("unexpected shortcut[0].url: %v", shortcuts[0])
		}
		if shortcuts[1].(map[string]any)["url"] != "/axon/inbox" {
			t.Fatalf("unexpected shortcut[1].url: %v", shortcuts[1])
		}
	})

	t.Run("sets Service-Worker-Allowed to /axon/ and injects base meta in offline.html", func(t *testing.T) {
		recSW := httptest.NewRecorder()
		handler.ServeHTTP(recSW, httptest.NewRequest(http.MethodGet, "/axon/sw.js", nil))
		if recSW.Code != http.StatusOK {
			t.Fatalf("sw.js expected 200, got %d", recSW.Code)
		}
		if got := recSW.Header().Get("Service-Worker-Allowed"); got != "/axon/" {
			t.Fatalf("expected Service-Worker-Allowed=/axon/, got %q", got)
		}

		recOff := httptest.NewRecorder()
		handler.ServeHTTP(recOff, httptest.NewRequest(http.MethodGet, "/axon/offline.html", nil))
		if recOff.Code != http.StatusOK {
			t.Fatalf("offline.html expected 200, got %d", recOff.Code)
		}
		if !strings.Contains(recOff.Body.String(), `<meta name="axon-base-path" content="/axon" />`) {
			t.Fatalf("offline.html missing base path meta: %s", recOff.Body.String())
		}
	})

	t.Run("strips /axon on API routes and prefixes OAuth callback and cookie paths", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://axon.example.com/axon/api/v1/ping", nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		var out map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if out["path"] != "/api/v1/ping" || out["base_path"] != "/axon" {
			t.Fatalf("unexpected api routing payload: %+v", out)
		}
		if out["oauth_cb"] != "https://axon.example.com/axon/api/v1/auth/oauth/feishu/callback" {
			t.Fatalf("unexpected oauth callback URL: %q", out["oauth_cb"])
		}
		if out["cookie_p"] != "/axon/" {
			t.Fatalf("unexpected session cookie path: %q", out["cookie_p"])
		}
	})

	t.Run("preserves direct root access without polluting cache with /axon", func(t *testing.T) {
		recHTML := httptest.NewRecorder()
		handler.ServeHTTP(recHTML, httptest.NewRequest(http.MethodGet, "/", nil))
		if recHTML.Code != http.StatusOK {
			t.Fatalf("root index expected 200, got %d", recHTML.Code)
		}
		if strings.Contains(recHTML.Body.String(), "__AXON_BASE_PATH__") {
			t.Fatalf("root index should not contain /axon base path injection")
		}

		recManifest := httptest.NewRecorder()
		handler.ServeHTTP(recManifest, httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil))
		var m map[string]any
		_ = json.Unmarshal(recManifest.Body.Bytes(), &m)
		if m["scope"] != "/" {
			t.Fatalf("expected root manifest scope=/, got %v", m["scope"])
		}
	})

	t.Run("honors matching X-Forwarded-Prefix and ignores spoofed header", func(t *testing.T) {
		reqGood := httptest.NewRequest(http.MethodGet, "/api/v1/ping", nil)
		reqGood.Header.Set("X-Forwarded-Prefix", "/axon")
		recGood := httptest.NewRecorder()
		handler.ServeHTTP(recGood, reqGood)
		var outGood map[string]string
		_ = json.Unmarshal(recGood.Body.Bytes(), &outGood)
		if outGood["base_path"] != "/axon" {
			t.Fatalf("expected matching X-Forwarded-Prefix honored, got %+v", outGood)
		}

		reqEvil := httptest.NewRequest(http.MethodGet, "/api/v1/ping", nil)
		reqEvil.Header.Set("X-Forwarded-Prefix", "/evil")
		recEvil := httptest.NewRecorder()
		handler.ServeHTTP(recEvil, reqEvil)
		var outEvil map[string]string
		_ = json.Unmarshal(recEvil.Body.Bytes(), &outEvil)
		if outEvil["base_path"] != "" {
			t.Fatalf("expected spoofed X-Forwarded-Prefix ignored, got %+v", outEvil)
		}
	})

	t.Run("does not strip partial prefix collisions like /axond", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/axond", nil))
		// Falls through to root SPA handler without basePath injection.
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if strings.Contains(rec.Body.String(), `content="/axon"`) {
			t.Fatalf("/axond should not match /axon base path")
		}
	})
}
