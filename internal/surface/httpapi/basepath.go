package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

type basePathContextKey struct{}

// WithBasePath attaches the normalized subpath prefix (e.g. "/axon", or "" for root)
// to ctx so downstream static/auth/OAuth handlers emit prefix-aware links and cookies.
func WithBasePath(ctx context.Context, basePath string) context.Context {
	norm := normalizeHTTPBasePath(basePath)
	if norm == "" {
		return ctx
	}
	return context.WithValue(ctx, basePathContextKey{}, norm)
}

// BasePathFromContext returns the active subpath prefix for the current HTTP request
// (e.g. "/axon"), or "" when served from the origin root.
func BasePathFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(basePathContextKey{}).(string); ok {
		return v
	}
	return ""
}

// WrapBasePathMiddleware enables serving Axon under an optional reverse-proxy subpath
// (such as "/axon") while keeping root "/" access fully operational for local CLI,
// health probes, and direct-port connections.
//
// Supported reverse-proxy patterns when basePathFn() returns "/axon":
//  1. Pass-through prefix (recommended Caddy `handle /axon* { reverse_proxy ... }`):
//     - GET/HEAD /axon      -> 302 redirect to /axon/ (preserving query string)
//     - /axon/...           -> strips /axon, attaches "/axon" to request context
//  2. Stripped prefix with trusted `X-Forwarded-Prefix: /axon`:
//     - Only honored when the header matches the server's configured basePathFn()
//     so untrusted clients cannot spoof arbitrary prefixes.
//  3. Direct root requests without prefix (e.g. http://127.0.0.1:7788/healthz):
//     - Passed through unchanged with empty basePath.
func WrapBasePathMiddleware(basePathFn func() string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		configured := ""
		if basePathFn != nil {
			configured = normalizeHTTPBasePath(basePathFn())
		}
		if configured == "" {
			next.ServeHTTP(w, r)
			return
		}

		reqPath := r.URL.Path

		// Exact match without trailing slash (e.g. GET /axon -> /axon/).
		if reqPath == configured {
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				target := configured + "/"
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, target, http.StatusFound)
				return
			}
			r2 := cloneRequestWithBasePath(r, configured, "/", "")
			next.ServeHTTP(w, r2)
			return
		}

		// Prefixed subpath request (e.g. /axon/...).
		if strings.HasPrefix(reqPath, configured+"/") {
			strippedPath := strings.TrimPrefix(reqPath, configured)
			if strippedPath == "" {
				strippedPath = "/"
			}
			strippedRaw := ""
			if r.URL.RawPath != "" && strings.HasPrefix(r.URL.RawPath, configured+"/") {
				strippedRaw = strings.TrimPrefix(r.URL.RawPath, configured)
				if strippedRaw == "" {
					strippedRaw = "/"
				}
			}
			r2 := cloneRequestWithBasePath(r, configured, strippedPath, strippedRaw)
			next.ServeHTTP(w, r2)
			return
		}

		// Reverse proxy already stripped prefix and sent X-Forwarded-Prefix matching configured basePath.
		if fwd := normalizeHTTPBasePath(firstForwardedValue(r.Header.Get("X-Forwarded-Prefix"))); fwd != "" && fwd == configured {
			r2 := r.WithContext(WithBasePath(r.Context(), configured))
			next.ServeHTTP(w, r2)
			return
		}

		// Direct root request (e.g. localhost CLI / upgrader): pass through cleanly.
		next.ServeHTTP(w, r)
	})
}

func cloneRequestWithBasePath(r *http.Request, basePath, newPath, newRawPath string) *http.Request {
	r2 := r.Clone(WithBasePath(r.Context(), basePath))
	u := new(url.URL)
	*u = *r.URL
	u.Path = newPath
	u.RawPath = newRawPath
	r2.URL = u
	return r2
}

func firstForwardedValue(raw string) string {
	if idx := strings.IndexByte(raw, ','); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.TrimSpace(raw)
}

func normalizeHTTPBasePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "/" {
		return ""
	}
	if strings.ContainsAny(trimmed, " \t\r\n?#\\") {
		return ""
	}
	trimmed = "/" + strings.Trim(trimmed, "/")
	if trimmed == "/" {
		return ""
	}
	return trimmed
}
