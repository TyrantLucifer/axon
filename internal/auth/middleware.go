package auth

import (
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// Middleware enforces CSRF Origin validation on unsafe HTTP methods and authentication
// according to the Manager's active mode.
//
//   - CSRF Origin protection: rejects POST/PUT/DELETE/PATCH carrying an untrusted browser Origin
//     with 403 JSON across all modes (including ModeNone).
//   - ModeNone ("none"): passes through as LocalOwnerPrincipal.
//   - Public bypass paths: /healthz, /api/v1/auth/*, /api/v1/nodes/tunnel, static frontend assets.
//   - Node-token paths (/api/v1/external-sessions/upload, /api/v1/external-sessions/manifest,
//     /api/v1/nodes/{id}/sync-status): accept either an authenticated user or a valid node Bearer token.
//   - Protected API paths return 401 JSON: {"error":"authentication required","auth_mode":...}.
func (m *Manager) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isUnsafeHTTPMethod(r.Method) && strings.TrimSpace(r.Header.Get("Origin")) != "" {
			if !IsAllowedWSOrigin(r, m.AllowedWSOrigins()...) {
				writeForbiddenOrigin(w)
				return
			}
		}

		if m == nil || m.Mode() == ModeNone {
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), LocalOwnerPrincipal())))
			return
		}

		path := r.URL.Path

		if isPublicBypassPath(r.Method, path) {
			if p, ok := m.AuthenticateRequest(r.Context(), r); ok {
				r = r.WithContext(WithPrincipal(r.Context(), p))
			}
			next.ServeHTTP(w, r)
			return
		}

		// Try user session cookie or user Bearer token first.
		if p, ok := m.AuthenticateRequest(r.Context(), r); ok {
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
			return
		}

		// Node-token paths also accept a valid node mesh Bearer token.
		if isNodeTokenPath(path) {
			if bearer := ExtractBearerToken(r); bearer != "" {
				if tokenID, ok := m.ValidateNodeToken(r.Context(), bearer); ok {
					nodePrincipal := Principal{
						Subject:     "node:" + tokenID,
						DisplayName: "Node " + tokenID,
						Provider:    "node_token",
						Roles:       []string{"node"},
					}
					next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), nodePrincipal)))
					return
				}
			}
		}

		writeAuthUnauthorized(w, m.Mode())
	})
}

func isUnsafeHTTPMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch:
		return true
	default:
		return false
	}
}

func writeForbiddenOrigin(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error": "forbidden cross-origin request",
	})
}

func writeAuthUnauthorized(w http.ResponseWriter, mode string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":     ErrUnauthenticated.Error(),
		"auth_mode": mode,
	})
}

func isPublicBypassPath(method, path string) bool {
	if path == "/healthz" {
		return true
	}
	if path == "/api/v1/auth" || strings.HasPrefix(path, "/api/v1/auth/") {
		return true
	}
	if path == "/api/v1/nodes/tunnel" {
		return true
	}
	// Static frontend assets and SPA shell routes (never expose /api/* or /mcp*).
	if method == http.MethodGet || method == http.MethodHead {
		if path == "/" || strings.HasPrefix(path, "/assets/") || strings.HasPrefix(path, "/favicon") {
			return true
		}
		if !isProtectedNamespace(path) {
			return true
		}
	}
	return false
}

func isProtectedNamespace(path string) bool {
	return path == "/api" ||
		strings.HasPrefix(path, "/api/") ||
		path == "/mcp" ||
		strings.HasPrefix(path, "/mcp/")
}

func isNodeTokenPath(path string) bool {
	if path == "/api/v1/external-sessions/upload" || path == "/api/v1/external-sessions/manifest" {
		return true
	}
	if rest, ok := strings.CutPrefix(path, "/api/v1/nodes/"); ok {
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		if len(parts) == 2 && parts[0] != "" && parts[1] == "sync-status" {
			return true
		}
	}
	return false
}

// ExtractBearerToken parses the token from an "Authorization: Bearer <token>" header.
func ExtractBearerToken(r *http.Request) string {
	if r == nil {
		return ""
	}
	raw := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(raw) < 7 || !strings.EqualFold(raw[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(raw[7:])
}

// SanitizeReturnTo ensures an OAuth return_to redirect target is strictly a safe local
// relative path (e.g. "/sessions/123?tab=files") and never an open redirect.
func SanitizeReturnTo(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "/"
	}
	// Reject control chars and backslashes (browsers normalize `\` to `/` in URLs).
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c < 0x20 || c == 0x7f || c == '\\' {
			return "/"
		}
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return "/"
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "/"
	}
	if u.Scheme != "" || u.Host != "" || u.Opaque != "" || u.User != nil {
		return "/"
	}
	if !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return "/"
	}
	return raw
}

// IsAllowedWSOrigin enforces strict WebSocket Origin validation against CSWSH.
// Non-browser clients without an Origin header are allowed; browser Origins must match
// same-host, loopback-to-loopback, or an explicitly configured origin (argument or AXON_ALLOWED_ORIGINS).
func IsAllowedWSOrigin(r *http.Request, configuredOrigins ...string) bool {
	if r == nil {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}

	if sameOriginHost(u.Host, r.Host, scheme) {
		return true
	}
	if isLoopbackHost(u.Host) && isLoopbackHost(r.Host) {
		return true
	}

	for _, allowed := range configuredOrigins {
		if matchesAllowedOrigin(u, allowed) {
			return true
		}
	}
	if envOrigins := strings.TrimSpace(os.Getenv("AXON_ALLOWED_ORIGINS")); envOrigins != "" {
		for _, allowed := range strings.Split(envOrigins, ",") {
			if matchesAllowedOrigin(u, allowed) {
				return true
			}
		}
	}
	return false
}

func matchesAllowedOrigin(originURL *url.URL, allowed string) bool {
	allowed = strings.TrimRight(strings.TrimSpace(allowed), "/")
	if allowed == "" {
		return false
	}
	if strings.Contains(allowed, "://") {
		au, err := url.Parse(allowed)
		if err != nil || au.Host == "" {
			return false
		}
		return strings.EqualFold(au.Scheme, originURL.Scheme) &&
			sameOriginHost(originURL.Host, au.Host, strings.ToLower(au.Scheme))
	}
	return strings.EqualFold(originURL.Host, allowed)
}

func sameOriginHost(originHost, reqHost, scheme string) bool {
	if strings.EqualFold(originHost, reqHost) {
		return true
	}
	return strings.EqualFold(normalizeHostPort(originHost, scheme), normalizeHostPort(reqHost, scheme))
}

func normalizeHostPort(hostPort, scheme string) string {
	hostPort = strings.TrimSpace(hostPort)
	if hostPort == "" {
		return ""
	}
	h, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		h = strings.Trim(hostPort, "[]")
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return strings.ToLower(h) + ":" + port
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if h == "" {
		return false
	}
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		h = parsedHost
	}
	h = strings.Trim(strings.ToLower(strings.TrimSpace(h)), "[]")
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}
