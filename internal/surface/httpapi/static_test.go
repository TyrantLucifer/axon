package httpapi

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestStaticHandlerGzipAndImmutableCache(t *testing.T) {
	bigJS := strings.Repeat("console.log('axon');\n", 100)
	dist := fstest.MapFS{
		"index.html":          {Data: []byte("<!doctype html><html><body>hi</body></html>")},
		"assets/index-123.js": {Data: []byte(bigJS)},
	}
	h := NewStaticHandler(dist)

	// 1. Hashed JS asset with Accept-Encoding: gzip
	req := httptest.NewRequest(http.MethodGet, "/assets/index-123.js", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("expected gzip Content-Encoding, got %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, "immutable") {
		t.Fatalf("expected immutable Cache-Control on /assets/, got %q", got)
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	plain, _ := io.ReadAll(zr)
	_ = zr.Close()
	if string(plain) != bigJS {
		t.Fatalf("decoded gzip payload mismatch")
	}

	// 2. index.html should be no-cache
	reqHTML := httptest.NewRequest(http.MethodGet, "/", nil)
	recHTML := httptest.NewRecorder()
	h.ServeHTTP(recHTML, reqHTML)
	if got := recHTML.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("expected no-cache on /, got %q", got)
	}

	// 3. SPA client-side routes (/inbox, /memory, /settings) fall back to index.html with no-cache
	for _, route := range []string{"/inbox", "/memory", "/settings", "/settings/routing"} {
		reqSPA := httptest.NewRequest(http.MethodGet, route, nil)
		recSPA := httptest.NewRecorder()
		h.ServeHTTP(recSPA, reqSPA)
		if recSPA.Code != http.StatusOK {
			t.Fatalf("expected 200 for SPA route %s, got %d", route, recSPA.Code)
		}
		if got := recSPA.Header().Get("Cache-Control"); got != "no-cache" {
			t.Fatalf("expected no-cache on SPA route %s, got %q", route, got)
		}
		if !strings.Contains(recSPA.Body.String(), "<!doctype html>") {
			t.Fatalf("expected index.html body on SPA route %s, got %q", route, recSPA.Body.String())
		}
	}

	// 3b. HEAD on SPA route returns 200 with empty body and no-cache
	reqHeadSPA := httptest.NewRequest(http.MethodHead, "/inbox", nil)
	recHeadSPA := httptest.NewRecorder()
	h.ServeHTTP(recHeadSPA, reqHeadSPA)
	if recHeadSPA.Code != http.StatusOK {
		t.Fatalf("expected 200 for HEAD /inbox, got %d", recHeadSPA.Code)
	}
	if recHeadSPA.Body.Len() != 0 {
		t.Fatalf("expected empty body for HEAD /inbox, got %d bytes", recHeadSPA.Body.Len())
	}

	// 4. Missing static asset, file extension, or reserved backend namespaces still return 404
	// and never carry long-lived immutable Cache-Control headers.
	for _, missing := range []string{
		"/assets/does-not-exist.js",
		"/missing.png",
		"/api",
		"/api/v1/unknown",
		"/ws",
		"/ws/unknown",
		"/mcp",
		"/mcp/unknown",
		"/healthz",
	} {
		reqMiss := httptest.NewRequest(http.MethodGet, missing, nil)
		recMiss := httptest.NewRecorder()
		h.ServeHTTP(recMiss, reqMiss)
		if recMiss.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for missing/reserved path %s, got %d", missing, recMiss.Code)
		}
		if got := recMiss.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("expected Cache-Control=no-store on 404 path %s, got %q", missing, got)
		}
	}
}

func TestWrapGzipMiddlewareSkipsMediaAndSSE(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(strings.Repeat(`{"ok":true}`, 30)))
	})
	mux.HandleFunc("/api/v1/sessions/s1/media", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("raw-png-bytes"))
	})
	h := WrapGzipMiddleware(mux)

	// JSON API gets gzipped
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip on /api/v1/sessions, got %q", rec.Header().Get("Content-Encoding"))
	}

	// Media binary route is bypassed
	reqM := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/s1/media", nil)
	reqM.Header.Set("Accept-Encoding", "gzip")
	recM := httptest.NewRecorder()
	h.ServeHTTP(recM, reqM)
	if recM.Header().Get("Content-Encoding") != "" {
		t.Fatalf("expected no gzip on /media, got %q", recM.Header().Get("Content-Encoding"))
	}
}

func TestStaticHandlerPWAAssetHeaders(t *testing.T) {
	dist := fstest.MapFS{
		"index.html":            {Data: []byte("<!doctype html><html><body>axon</body></html>")},
		"offline.html":          {Data: []byte("<!doctype html><html><body>offline</body></html>")},
		"manifest.webmanifest":  {Data: []byte(`{"id":"/","name":"Axon","display":"standalone"}`)},
		"sw.js":                 {Data: []byte("self.addEventListener('fetch', () => {});")},
		"icon-192-maskable.png": {Data: []byte("\x89PNG\r\n\x1a\nfake")},
	}
	h := NewStaticHandler(dist)

	t.Run("manifest.webmanifest", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Fatalf("expected Cache-Control=no-cache, got %q", got)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "manifest+json") {
			t.Fatalf("expected manifest+json Content-Type, got %q", ct)
		}
	})

	t.Run("sw.js", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sw.js", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Fatalf("expected Cache-Control=no-cache, got %q", got)
		}
		if got := rec.Header().Get("Service-Worker-Allowed"); got != "/" {
			t.Fatalf("expected Service-Worker-Allowed=/, got %q", got)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
			t.Fatalf("expected javascript Content-Type, got %q", ct)
		}
	})

	t.Run("offline.html", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/offline.html", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Fatalf("expected Cache-Control=no-cache, got %q", got)
		}
	})

	t.Run("maskable icon png", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/icon-192-maskable.png", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "public, max-age=3600" {
			t.Fatalf("expected public max-age=3600, got %q", got)
		}
	})
}
