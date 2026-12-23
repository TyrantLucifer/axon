package httpapi

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxFileViewBytes       = 10 << 20 // 10 MiB
	maxInlineImageViewSize = 5 << 20  // 5 MiB
)

var fileViewLineParamRe = regexp.MustCompile(`^[Ll]?(\d+)(?:-[Ll]?(\d+))?$`)

// handleFileView serves a mobile-friendly rendered HTML viewer (or safe raw download when
// ?download=1) for local files referenced in Feishu cards. Works seamlessly inside Feishu
// iOS/Android/Desktop built-in webviews with zero external CDN dependencies.
func (s *Server) handleFileView(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if rawPath == "" {
		http.Error(w, "missing path query parameter", http.StatusBadRequest)
		return
	}

	cleanRef, startLine, endLine := parseFileRef(rawPath)
	homeDir, _ := os.UserHomeDir()
	if strings.HasPrefix(cleanRef, "~/") && homeDir != "" {
		cleanRef = filepath.Join(homeDir, cleanRef[2:])
	}
	if !filepath.IsAbs(cleanRef) {
		http.Error(w, "path must be an absolute path", http.StatusBadRequest)
		return
	}
	absPath := filepath.Clean(cleanRef)

	if IsSensitivePreviewPath(absPath, homeDir) || isExtraSensitiveFileViewPath(absPath) {
		http.Error(w, "forbidden: sensitive path cannot be viewed", http.StatusForbidden)
		return
	}

	if qLine := strings.TrimSpace(r.URL.Query().Get("line")); qLine != "" {
		if l1, l2 := parseFileViewLineParam(qLine); l1 > 0 {
			startLine, endLine = l1, l2
		}
	}

	info, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			renderFileViewError(w, http.StatusNotFound, "文件不存在", absPath)
			return
		}
		renderFileViewError(w, http.StatusForbidden, "无法读取该文件", absPath)
		return
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		renderFileViewError(w, http.StatusBadRequest, "仅支持查看普通文件（不支持目录）", absPath)
		return
	}
	if info.Size() > maxFileViewBytes {
		renderFileViewError(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("文件大小 %s 超过在线预览上限（10 MB）", formatFileViewSize(info.Size())), absPath)
		return
	}

	download := r.URL.Query().Get("download")
	if download == "1" || strings.EqualFold(download, "true") {
		f, err := os.Open(absPath)
		if err != nil {
			http.Error(w, "failed to open file", http.StatusInternalServerError)
			return
		}
		defer f.Close()

		fileName := filepath.Base(absPath)
		cd := mime.FormatMediaType("attachment", map[string]string{"filename": fileName})
		if cd == "" {
			cd = "attachment"
		}
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Disposition", cd)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = io.Copy(w, io.LimitReader(f, maxFileViewBytes))
		}
		return
	}

	raw, err := os.ReadFile(absPath)
	if err != nil {
		renderFileViewError(w, http.StatusInternalServerError, "读取文件内容失败", absPath)
		return
	}
	if int64(len(raw)) > maxFileViewBytes {
		raw = raw[:maxFileViewBytes]
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; script-src 'unsafe-inline'")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}

	fileName := filepath.Base(absPath)
	ext := strings.ToLower(filepath.Ext(fileName))
	downloadURL := "?path=" + url.QueryEscape(absPath) + "&download=1"
	lang := detectCodeLanguage(absPath)

	var bodyHTML strings.Builder
	if isRasterImageExt(ext) && len(raw) <= maxInlineImageViewSize {
		mimeType := rasterImageMIME(ext)
		b64 := base64.StdEncoding.EncodeToString(raw)
		fmt.Fprintf(&bodyHTML, `<div class="binary-box"><img class="preview-img" src="data:%s;base64,%s" alt="%s"></div>`,
			mimeType, b64, html.EscapeString(fileName))
	} else if isLikelyBinaryContent(raw) {
		fmt.Fprintf(&bodyHTML,
			`<div class="binary-box"><div class="binary-icon">📦</div><div class="binary-title">%s</div><div class="binary-sub">二进制文件（%s），请点击下方按钮下载查看</div><a class="dl-btn dl-btn-lg" href="%s">⬇ 下载原文件</a></div>`,
			html.EscapeString(fileName), html.EscapeString(formatFileViewSize(info.Size())), html.EscapeString(downloadURL))
	} else {
		isProse := ext == ".md" || ext == ".markdown" || ext == ".mdx" || ext == ".txt"
		tableClass := "code-table"
		if isProse {
			tableClass = "code-table prose-mode"
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		lines := strings.Split(text, "\n")
		fmt.Fprintf(&bodyHTML, `<div class="code-wrap"><table class="%s"><tbody>`, tableClass)
		for i, line := range lines {
			lineNo := i + 1
			rowClass := ""
			if startLine > 0 && lineNo >= startLine && lineNo <= endLine {
				rowClass = ` class="hl"`
			}
			escapedLine := html.EscapeString(line)
			if escapedLine == "" {
				escapedLine = " "
			}
			fmt.Fprintf(&bodyHTML, `<tr id="L%d"%s><td class="ln"><a href="#L%d">%d</a></td><td class="lc">%s</td></tr>`,
				lineNo, rowClass, lineNo, lineNo, escapedLine)
		}
		bodyHTML.WriteString(`</tbody></table></div>`)
	}

	scrollScript := ""
	if startLine > 0 {
		scrollScript = fmt.Sprintf(`<script>(function(){var el=document.getElementById("L%d");if(el){el.scrollIntoView({block:"center"});}})();</script>`, startLine)
	}

	var page strings.Builder
	page.Grow(len(bodyHTML.String()) + 4096)
	fmt.Fprintf(&page, `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<title>%s - Axon File Viewer</title>
<style>
:root{color-scheme:light dark;--bg:#ffffff;--bg-subtle:#f6f8fa;--border:#d8dee4;--fg:#1f2328;--fg-muted:#59636e;--accent:#2563eb;--accent-fg:#ffffff;--hl-bg:#fff8c5;--hl-border:#eab308;--ln-fg:#8c959f}
@media (prefers-color-scheme:dark){:root{--bg:#0d1117;--bg-subtle:#161b22;--border:#30363d;--fg:#e6edf3;--fg-muted:#8b949e;--accent:#3b82f6;--accent-fg:#ffffff;--hl-bg:rgba(234,179,8,0.18);--hl-border:#eab308;--ln-fg:#6e7681}}
*{box-sizing:border-box}
html,body{margin:0;padding:0;background:var(--bg);color:var(--fg);font-family:-apple-system,BlinkMacSystemFont,"PingFang SC","Helvetica Neue","Segoe UI",Roboto,sans-serif;-webkit-text-size-adjust:100%%}
.topbar{position:sticky;top:0;z-index:10;background:var(--bg-subtle);border-bottom:1px solid var(--border);padding:12px 14px;display:flex;flex-direction:column;gap:8px}
.top-row{display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap}
.title-group{display:flex;align-items:center;gap:8px;min-width:0;flex:1}
.fname{font-size:16px;font-weight:600;word-break:break-all;line-height:1.3}
.badge{font-size:12px;color:var(--fg-muted);background:var(--bg);border:1px solid var(--border);border-radius:999px;padding:2px 8px;white-space:nowrap}
.dl-btn{display:inline-flex;align-items:center;gap:4px;background:var(--accent);color:var(--accent-fg);text-decoration:none;font-size:13px;font-weight:500;padding:6px 12px;border-radius:8px;white-space:nowrap}
.dl-btn:active{opacity:.85}
.dl-btn-lg{padding:10px 18px;font-size:14px;margin-top:12px}
.breadcrumb{font-size:12px;color:var(--fg-muted);font-family:ui-monospace,SFMono-Regular,Menlo,Monaco,Consolas,monospace;word-break:break-all;line-height:1.4}
.code-wrap{width:100%%;overflow-x:auto;-webkit-overflow-scrolling:touch;padding:8px 0 32px}
.code-table{border-collapse:collapse;width:100%%;font-family:ui-monospace,SFMono-Regular,Menlo,Monaco,Consolas,"Liberation Mono",monospace;font-size:13px;line-height:1.55}
.code-table.prose-mode{font-family:-apple-system,BlinkMacSystemFont,"PingFang SC","Helvetica Neue","Segoe UI",Roboto,sans-serif;font-size:15px;line-height:1.7}
.code-table td{padding:0 10px;vertical-align:top}
.code-table td.ln{width:1%%;min-width:44px;text-align:right;color:var(--ln-fg);user-select:none;-webkit-user-select:none;border-right:1px solid var(--border);padding-right:10px;font-family:ui-monospace,SFMono-Regular,Menlo,Monaco,Consolas,monospace;font-size:12px}
.code-table td.ln a{color:inherit;text-decoration:none}
.code-table td.lc{white-space:pre;padding-left:12px;padding-right:16px}
.code-table.prose-mode td.lc{white-space:pre-wrap;word-break:break-word}
.code-table tr.hl td{background:var(--hl-bg)}
.code-table tr.hl td.ln{border-left:3px solid var(--hl-border);font-weight:600;color:var(--fg)}
.binary-box{padding:36px 20px;text-align:center;display:flex;flex-direction:column;align-items:center;gap:8px}
.binary-icon{font-size:44px}
.binary-title{font-size:16px;font-weight:600;word-break:break-all}
.binary-sub{font-size:13px;color:var(--fg-muted)}
.preview-img{max-width:100%%;height:auto;border-radius:8px;border:1px solid var(--border)}
</style>
</head>
<body>
<header class="topbar">
  <div class="top-row">
    <div class="title-group">
      <span class="fname">📄 %s</span>
      <span class="badge">%s · %s</span>
    </div>
    <a class="dl-btn" href="%s">⬇ 下载原文件</a>
  </div>
  <div class="breadcrumb">%s</div>
</header>
<main>%s</main>
%s
</body>
</html>`,
		html.EscapeString(fileName),
		html.EscapeString(fileName),
		html.EscapeString(lang),
		html.EscapeString(formatFileViewSize(info.Size())),
		html.EscapeString(downloadURL),
		html.EscapeString(absPath),
		bodyHTML.String(),
		scrollScript,
	)

	_, _ = io.WriteString(w, page.String())
}

func renderFileViewError(w http.ResponseWriter, status int, msg, path string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!DOCTYPE html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Axon File Viewer</title><style>body{font-family:-apple-system,BlinkMacSystemFont,"PingFang SC",sans-serif;padding:32px 20px;text-align:center;color:#1f2328}h2{font-size:18px;margin-bottom:8px}p{font-size:13px;color:#59636e;word-break:break-all}</style></head><body><h2>%s</h2><p>%s</p></body></html>`,
		html.EscapeString(msg), html.EscapeString(path))
}

func parseFileViewLineParam(raw string) (int, int) {
	m := fileViewLineParamRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) < 2 {
		return 0, 0
	}
	l1, _ := strconv.Atoi(m[1])
	l2 := l1
	if len(m) >= 3 && m[2] != "" {
		if parsed, err := strconv.Atoi(m[2]); err == nil && parsed >= l1 {
			l2 = parsed
		}
	}
	if l1 <= 0 {
		return 0, 0
	}
	return l1, l2
}

func isExtraSensitiveFileViewPath(target string) bool {
	candidates := []string{filepath.Clean(target)}
	if eval, err := filepath.EvalSymlinks(target); err == nil && eval != "" {
		eval = filepath.Clean(eval)
		if eval != candidates[0] {
			candidates = append(candidates, eval)
		}
	}
	for _, cand := range candidates {
		base := strings.ToLower(filepath.Base(cand))
		ext := strings.ToLower(filepath.Ext(base))
		lowerSlash := strings.ToLower(filepath.ToSlash(cand))
		if base == ".env" || strings.HasPrefix(base, ".env.") ||
			base == "axon.db" || base == "axon.db-wal" || base == "axon.db-shm" ||
			base == "feishu_user_token.json" || base == "feishu_bindings.json" ||
			base == ".netrc" || base == ".npmrc" || base == ".pypirc" ||
			strings.HasPrefix(base, "id_rsa") || strings.HasPrefix(base, "id_ed25519") ||
			strings.HasPrefix(base, "id_ecdsa") || strings.HasPrefix(base, "id_dsa") ||
			ext == ".pem" || ext == ".key" || ext == ".p12" || ext == ".pfx" ||
			lowerSlash == "/etc/shadow" || lowerSlash == "/etc/passwd" {
			return true
		}
	}
	return false
}

func isRasterImageExt(ext string) bool {
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	default:
		return false
	}
}

func rasterImageMIME(ext string) string {
	switch ext {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	default:
		return "image/png"
	}
}

func isLikelyBinaryContent(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	sample := data
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	return !utf8.Valid(sample)
}

func formatFileViewSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
