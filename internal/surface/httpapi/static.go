package httpapi

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"html"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

type cachedAsset struct {
	contentType string
	raw         []byte
	gzipped     []byte
}

// NewStaticHandler serves an embedded Vite dist filesystem with:
//   - Immutable 1-year browser caching for content-hashed /assets/* files
//   - no-cache for index.html so new deployments appear immediately
//   - In-memory gzip pre-compression for compressible text/JS/CSS/SVG assets
func NewStaticHandler(distFS fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(distFS))
	var cache sync.Map // cleanPath -> *cachedAsset

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			fileServer.ServeHTTP(w, r)
			return
		}

		reqPath := path.Clean("/" + r.URL.Path)
		relPath := strings.TrimPrefix(reqPath, "/")
		if relPath == "" {
			relPath = "index.html"
		} else if !isReservedBackendPath(reqPath) && path.Ext(relPath) == "" {
			// SPA client-side route fallback (e.g. /inbox, /memory, /settings):
			// if the requested path does not exist as a static file, serve index.html.
			if _, err := fs.Stat(distFS, relPath); err != nil {
				relPath = "index.html"
				reqPath = "/"
			}
		}

		// Verify asset existence before setting long-lived cache headers so missing
		// chunks (e.g. stale hashes after an axond upgrade) never receive immutable
		// caching and explicitly reply with Cache-Control: no-store.
		basePath := BasePathFromContext(r.Context())
		isHashedAsset := strings.HasPrefix(reqPath, "/assets/")
		setCacheControl := func() {
			if isHashedAsset {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else if relPath == "index.html" || strings.HasSuffix(relPath, ".html") || relPath == "sw.js" || relPath == "manifest.webmanifest" {
				w.Header().Set("Cache-Control", "no-cache")
				if relPath == "sw.js" {
					w.Header().Set("Service-Worker-Allowed", basePath+"/")
				}
			} else {
				w.Header().Set("Cache-Control", "public, max-age=3600")
			}
		}

		if !isCompressibleExt(path.Ext(relPath)) {
			info, err := fs.Stat(distFS, relPath)
			if err != nil {
				w.Header().Set("Cache-Control", "no-store")
				http.NotFound(w, r)
				return
			}
			if !info.IsDir() {
				setCacheControl()
			}
			fileServer.ServeHTTP(w, r)
			return
		}

		asset := loadCachedAsset(&cache, distFS, relPath, basePath)
		if asset == nil {
			w.Header().Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}

		setCacheControl()

		w.Header().Add("Vary", "Accept-Encoding")
		if asset.contentType != "" {
			w.Header().Set("Content-Type", asset.contentType)
		}

		if len(asset.gzipped) > 0 && acceptsGzip(r) {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Length", strconv.Itoa(len(asset.gzipped)))
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			_, _ = w.Write(asset.gzipped)
			return
		}

		w.Header().Set("Content-Length", strconv.Itoa(len(asset.raw)))
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = w.Write(asset.raw)
	})
}

func loadCachedAsset(cache *sync.Map, distFS fs.FS, relPath, basePath string) *cachedAsset {
	needsBaseRewrite := basePath != "" && (relPath == "index.html" || relPath == "offline.html" || relPath == "manifest.webmanifest")
	cacheKey := relPath
	if needsBaseRewrite {
		cacheKey = basePath + "\x00" + relPath
	}
	if v, ok := cache.Load(cacheKey); ok {
		return v.(*cachedAsset)
	}
	raw, err := fs.ReadFile(distFS, relPath)
	if err != nil {
		return nil
	}
	if needsBaseRewrite {
		switch relPath {
		case "index.html":
			raw = rewriteIndexHTMLForBasePath(raw, basePath)
		case "offline.html":
			raw = rewriteOfflineHTMLForBasePath(raw, basePath)
		case "manifest.webmanifest":
			raw = rewriteManifestForBasePath(raw, basePath)
		}
	}
	ext := strings.ToLower(path.Ext(relPath))
	ct := mime.TypeByExtension(ext)
	if ct == "" {
		switch ext {
		case ".js", ".mjs":
			ct = "application/javascript; charset=utf-8"
		case ".css":
			ct = "text/css; charset=utf-8"
		case ".html":
			ct = "text/html; charset=utf-8"
		case ".svg":
			ct = "image/svg+xml"
		case ".json":
			ct = "application/json; charset=utf-8"
		case ".webmanifest":
			ct = "application/manifest+json; charset=utf-8"
		}
	}
	var gzBytes []byte
	if len(raw) >= 256 {
		var buf bytes.Buffer
		if zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression); err == nil {
			if _, err := zw.Write(raw); err == nil && zw.Close() == nil {
				if buf.Len() < len(raw) {
					gzBytes = buf.Bytes()
				}
			}
		}
	}
	asset := &cachedAsset{
		contentType: ct,
		raw:         raw,
		gzipped:     gzBytes,
	}
	actual, _ := cache.LoadOrStore(cacheKey, asset)
	return actual.(*cachedAsset)
}

func rewriteIndexHTMLForBasePath(raw []byte, basePath string) []byte {
	s := string(raw)
	jsBase, _ := json.Marshal(basePath)
	inject := `<meta name="axon-base-path" content="` + html.EscapeString(basePath) + `" /><script>window.__AXON_BASE_PATH__=` + string(jsBase) + `;</script>`
	if idx := strings.Index(strings.ToLower(s), "<head>"); idx >= 0 {
		insertAt := idx + len("<head>")
		s = s[:insertAt] + "\n    " + inject + s[insertAt:]
	}
	replacer := strings.NewReplacer(
		`href="/manifest.webmanifest"`, `href="`+basePath+`/manifest.webmanifest"`,
		`href="/favicon.svg"`, `href="`+basePath+`/favicon.svg"`,
		`href="/apple-touch-icon.png"`, `href="`+basePath+`/apple-touch-icon.png"`,
		`src="/assets/`, `src="`+basePath+`/assets/`,
		`href="/assets/`, `href="`+basePath+`/assets/`,
	)
	return []byte(replacer.Replace(s))
}

func rewriteOfflineHTMLForBasePath(raw []byte, basePath string) []byte {
	s := string(raw)
	inject := `<meta name="axon-base-path" content="` + html.EscapeString(basePath) + `" />`
	if idx := strings.Index(strings.ToLower(s), "<head>"); idx >= 0 {
		insertAt := idx + len("<head>")
		s = s[:insertAt] + "\n    " + inject + s[insertAt:]
	}
	return []byte(s)
}

func prefixManifestPath(basePath, p string) string {
	if !strings.HasPrefix(p, "/") {
		return p
	}
	if p == "/" {
		return basePath + "/"
	}
	if strings.HasPrefix(p, basePath+"/") || p == basePath {
		return p
	}
	return basePath + p
}

func rewriteManifestForBasePath(raw []byte, basePath string) []byte {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return raw
	}
	for _, key := range []string{"id", "start_url", "scope"} {
		if val, ok := doc[key].(string); ok {
			doc[key] = prefixManifestPath(basePath, val)
		}
	}
	if icons, ok := doc["icons"].([]any); ok {
		for _, item := range icons {
			if m, ok := item.(map[string]any); ok {
				if src, ok := m["src"].(string); ok {
					m["src"] = prefixManifestPath(basePath, src)
				}
			}
		}
	}
	if shortcuts, ok := doc["shortcuts"].([]any); ok {
		for _, item := range shortcuts {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if u, ok := m["url"].(string); ok {
				m["url"] = prefixManifestPath(basePath, u)
			}
			if sIcons, ok := m["icons"].([]any); ok {
				for _, si := range sIcons {
					if sm, ok := si.(map[string]any); ok {
						if src, ok := sm["src"].(string); ok {
							sm["src"] = prefixManifestPath(basePath, src)
						}
					}
				}
			}
		}
	}
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return raw
	}
	return append(encoded, '\n')
}

func isReservedBackendPath(reqPath string) bool {
	for _, prefix := range []string{"/api", "/assets", "/ws", "/mcp", "/healthz"} {
		if reqPath == prefix || strings.HasPrefix(reqPath, prefix+"/") {
			return true
		}
	}
	return false
}

func isCompressibleExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".js", ".mjs", ".css", ".html", ".svg", ".json", ".webmanifest", ".txt", ".xml", ".map":
		return true
	default:
		return false
	}
}

func acceptsGzip(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip")
}

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		return w
	},
}

// WrapGzipMiddleware compresses JSON/text API responses on the fly while bypassing
// WebSocket upgrades, SSE streams, and already-compressed binary media routes.
func WrapGzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !acceptsGzip(r) ||
			!strings.HasPrefix(r.URL.Path, "/api/") ||
			strings.HasSuffix(r.URL.Path, "/stream") ||
			strings.HasSuffix(r.URL.Path, "/media") ||
			strings.Contains(r.URL.Path, "/terminal") ||
			strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			next.ServeHTTP(w, r)
			return
		}

		gzw := &gzipResponseWriter{ResponseWriter: w}
		defer gzw.Close()
		next.ServeHTTP(gzw, r)
	})
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gz          *gzip.Writer
	wroteHeader bool
	passthrough bool
}

func (w *gzipResponseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	ct := strings.ToLower(w.Header().Get("Content-Type"))
	if code == http.StatusNoContent ||
		code == http.StatusNotModified ||
		w.Header().Get("Content-Encoding") != "" ||
		strings.HasPrefix(ct, "text/event-stream") ||
		strings.HasPrefix(ct, "image/") ||
		strings.HasPrefix(ct, "video/") ||
		strings.HasPrefix(ct, "audio/") {
		w.passthrough = true
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.Header().Del("Content-Length")
	w.Header().Add("Vary", "Accept-Encoding")
	w.Header().Set("Content-Encoding", "gzip")
	gz := gzipWriterPool.Get().(*gzip.Writer)
	gz.Reset(w.ResponseWriter)
	w.gz = gz
	w.ResponseWriter.WriteHeader(code)
}

func (w *gzipResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.passthrough || w.gz == nil {
		return w.ResponseWriter.Write(p)
	}
	return w.gz.Write(p)
}

func (w *gzipResponseWriter) Flush() {
	if w.gz != nil {
		_ = w.gz.Flush()
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *gzipResponseWriter) Close() {
	if w.gz != nil {
		_ = w.gz.Close()
		w.gz.Reset(io.Discard)
		gzipWriterPool.Put(w.gz)
		w.gz = nil
	}
}

var _ io.Writer = (*gzipResponseWriter)(nil)
