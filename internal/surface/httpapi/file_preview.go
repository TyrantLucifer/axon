package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	maxPreviewBytes   = 512 * 1024 // 512 KiB
	maxDirPreviewList = 200
	maxSuffixWalk     = 8000
)

type fileDirEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size"`
}

type filePreviewResponse struct {
	Path         string         `json:"path"`
	RelativePath string         `json:"relative_path"`
	Name         string         `json:"name"`
	Root         string         `json:"root,omitempty"`
	Language     string         `json:"language"`
	Size         int64          `json:"size"`
	TotalLines   int            `json:"total_lines"`
	Truncated    bool           `json:"truncated,omitempty"`
	IsBinary     bool           `json:"is_binary,omitempty"`
	IsDir        bool           `json:"is_dir,omitempty"`
	Content      string         `json:"content,omitempty"`
	Entries      []fileDirEntry `json:"entries,omitempty"`
	Line         int            `json:"line,omitempty"`
	EndLine      int            `json:"end_line,omitempty"`
}

var (
	hashLineRangeRe  = regexp.MustCompile(`#L(\d+)(?:-L?(\d+))?$`)
	colonLineRangeRe = regexp.MustCompile(`:(\d+)(?:(?::\d+)?|-(\d+))$`)
)

// parseFileRef splits a raw reference such as "dataclean/main.py:276",
// "file:///abs/a.go#L10-L25", or "pkg/x.go:42:8" into clean path + optional line range.
func parseFileRef(raw string) (string, int, int) {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, "`'\"")
	if strings.HasPrefix(s, "file://") {
		if u, err := url.Parse(s); err == nil && u.Path != "" {
			if unesc, err := url.PathUnescape(u.Path); err == nil {
				s = unesc
			} else {
				s = u.Path
			}
			if u.Fragment != "" {
				s += "#" + u.Fragment
			}
		} else {
			s = strings.TrimPrefix(s, "file://")
		}
	}

	var line, endLine int
	if m := hashLineRangeRe.FindStringSubmatchIndex(s); m != nil {
		line, _ = strconv.Atoi(s[m[2]:m[3]])
		if m[4] >= 0 && m[5] >= 0 {
			endLine, _ = strconv.Atoi(s[m[4]:m[5]])
		}
		s = s[:m[0]]
	} else if m := colonLineRangeRe.FindStringSubmatchIndex(s); m != nil {
		line, _ = strconv.Atoi(s[m[2]:m[3]])
		if m[4] >= 0 && m[5] >= 0 {
			endLine, _ = strconv.Atoi(s[m[4]:m[5]])
		}
		s = s[:m[0]]
	}

	if endLine > 0 && endLine < line {
		endLine = line
	}
	if line > 0 && endLine == 0 {
		endLine = line
	}
	return strings.TrimSpace(s), line, endLine
}

func (s *Server) handleSessionFilePreview(w http.ResponseWriter, r *http.Request, sessionID string) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if rawPath == "" {
		writeErr(w, http.StatusBadRequest, "missing path query parameter")
		return
	}

	cleanRef, parsedLine, parsedEnd := parseFileRef(rawPath)
	if qLine, err := strconv.Atoi(r.URL.Query().Get("line")); err == nil && qLine > 0 {
		parsedLine = qLine
		if parsedEnd < parsedLine {
			parsedEnd = parsedLine
		}
	}
	if qEnd, err := strconv.Atoi(r.URL.Query().Get("end_line")); err == nil && qEnd > 0 {
		parsedEnd = qEnd
	}

	sess, err := s.ctrl.GetSession(r.Context(), sessionID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "session not found")
		return
	}

	var roots []string
	addRoot := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return
		}
		if st, err := os.Stat(abs); err != nil || !st.IsDir() {
			return
		}
		for _, existing := range roots {
			if existing == abs {
				return
			}
		}
		roots = append(roots, abs)
	}

	addRoot(sess.WorktreePath)
	addRoot(sess.RepoPath)
	for _, mt := range sess.EffectiveMounts() {
		addRoot(mt.WorktreePath)
		addRoot(mt.Path)
	}
	if sess.ProjectID != "" {
		if proj, err := s.ctrl.GetProject(r.Context(), sess.ProjectID); err == nil {
			addRoot(proj.RepoPath)
			for _, mt := range proj.EffectiveMounts() {
				addRoot(mt.Path)
			}
		}
	}

	homeDir, _ := os.UserHomeDir()
	resp, status, err := buildFilePreview(r.Context(), cleanRef, parsedLine, parsedEnd, roots, homeDir)
	if err != nil {
		writeErr(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

var allowedMediaMIME = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
	".svg":  "image/svg+xml",
	".avif": "image/avif",
	".bmp":  "image/bmp",
	".mp4":  "video/mp4",
	".webm": "video/webm",
	".mov":  "video/quicktime",
	".m4v":  "video/mp4",
	".ogv":  "video/ogg",
	".mp3":  "audio/mpeg",
	".wav":  "audio/wav",
	".ogg":  "audio/ogg",
	".m4a":  "audio/mp4",
	".flac": "audio/flac",
}

// handleSessionMedia streams generated or referenced images, videos, and audio files
// using http.ServeContent (with full HTTP Range support for video scrubbing).
func (s *Server) handleSessionMedia(w http.ResponseWriter, r *http.Request, sessionID string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if rawPath == "" {
		writeErr(w, http.StatusBadRequest, "missing path query parameter")
		return
	}
	cleanRef, _, _ := parseFileRef(rawPath)
	if cleanRef == "" {
		writeErr(w, http.StatusBadRequest, "empty media path")
		return
	}

	sess, err := s.ctrl.GetSession(r.Context(), sessionID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "session not found")
		return
	}

	var roots []string
	addRoot := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if abs, err := filepath.Abs(p); err == nil {
			if st, err := os.Stat(abs); err == nil && st.IsDir() {
				roots = append(roots, abs)
			}
		}
	}
	addRoot(sess.WorktreePath)
	addRoot(sess.RepoPath)
	for _, mt := range sess.EffectiveMounts() {
		addRoot(mt.WorktreePath)
		addRoot(mt.Path)
	}
	if sess.ProjectID != "" {
		if proj, err := s.ctrl.GetProject(r.Context(), sess.ProjectID); err == nil {
			addRoot(proj.RepoPath)
			for _, mt := range proj.EffectiveMounts() {
				addRoot(mt.Path)
			}
		}
	}

	homeDir, _ := os.UserHomeDir()
	if strings.HasPrefix(cleanRef, "~/") && homeDir != "" {
		cleanRef = filepath.Join(homeDir, cleanRef[2:])
	}
	if filepath.IsAbs(cleanRef) && isSensitiveDeniedPath(cleanRef, homeDir) {
		writeErr(w, http.StatusForbidden, "access denied: sensitive path is restricted")
		return
	}
	resolved, _, err := resolvePreviewPath(r.Context(), cleanRef, roots, homeDir)
	if err != nil {
		writeErr(w, http.StatusNotFound, "media file not found")
		return
	}

	// Build allowed boundary bases (include real symlink target of homeDir & /tmp).
	allowedBases := append([]string{}, roots...)
	if homeDir != "" {
		allowedBases = append(allowedBases, homeDir)
		if realHome, err := filepath.EvalSymlinks(homeDir); err == nil && realHome != "" {
			allowedBases = append(allowedBases, realHome)
		}
	}
	allowedBases = append(allowedBases, os.TempDir(), "/tmp")
	if realTmp, err := filepath.EvalSymlinks("/tmp"); err == nil && realTmp != "" {
		allowedBases = append(allowedBases, realTmp)
	}

	checkPath := resolved
	if realTarget, err := filepath.EvalSymlinks(resolved); err == nil && realTarget != "" {
		checkPath = realTarget
	}
	if !isPathWithinAny(resolved, allowedBases) && !isPathWithinAny(checkPath, allowedBases) {
		writeErr(w, http.StatusForbidden, "access denied: media outside allowed directories")
		return
	}
	if isSensitiveDeniedPath(resolved, homeDir) || isSensitiveDeniedPath(checkPath, homeDir) {
		writeErr(w, http.StatusForbidden, "access denied: sensitive path is restricted")
		return
	}

	ext := strings.ToLower(filepath.Ext(resolved))
	contentType, ok := allowedMediaMIME[ext]
	if !ok {
		writeErr(w, http.StatusUnsupportedMediaType, "unsupported media type: "+ext)
		return
	}

	f, err := os.Open(resolved)
	if err != nil {
		writeErr(w, http.StatusNotFound, "cannot open media file")
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		writeErr(w, http.StatusBadRequest, "path is not a regular file")
		return
	}

	if contentType == "" {
		contentType = mime.TypeByExtension(ext)
	}
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	isSVG := ext == ".svg" || strings.HasPrefix(strings.ToLower(contentType), "image/svg+xml")
	if isSVG {
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(resolved)))
	} else if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(resolved)))
	}
	http.ServeContent(w, r, filepath.Base(resolved), info.ModTime(), f)
}

func buildFilePreview(ctx context.Context, cleanRef string, line, endLine int, roots []string, homeDir string) (filePreviewResponse, int, error) {
	if cleanRef == "" {
		return filePreviewResponse{}, http.StatusBadRequest, errors.New("empty file path")
	}

	if strings.HasPrefix(cleanRef, "~/") && homeDir != "" {
		cleanRef = filepath.Join(homeDir, cleanRef[2:])
	}

	if filepath.IsAbs(cleanRef) && isSensitiveDeniedPath(cleanRef, homeDir) {
		return filePreviewResponse{}, http.StatusForbidden, errors.New("access denied: sensitive path is restricted")
	}

	resolved, matchedRoot, err := resolvePreviewPath(ctx, cleanRef, roots, homeDir)
	if err != nil {
		return filePreviewResponse{}, http.StatusNotFound, err
	}

	// Security boundary: resolved target must lie under one of the session roots or user's homeDir.
	allowedBases := append([]string{}, roots...)
	if homeDir != "" {
		allowedBases = append(allowedBases, homeDir)
	}
	if !isPathWithinAny(resolved, allowedBases) {
		return filePreviewResponse{}, http.StatusForbidden, errors.New("access denied: path outside allowed workspace")
	}
	if isSensitiveDeniedPath(resolved, homeDir) {
		return filePreviewResponse{}, http.StatusForbidden, errors.New("access denied: sensitive path is restricted")
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return filePreviewResponse{}, http.StatusNotFound, err
	}

	relPath := resolved
	if matchedRoot != "" {
		if r, err := filepath.Rel(matchedRoot, resolved); err == nil && !strings.HasPrefix(r, "..") {
			relPath = filepath.ToSlash(r)
		}
	} else if homeDir != "" {
		if r, err := filepath.Rel(homeDir, resolved); err == nil && !strings.HasPrefix(r, "..") {
			relPath = "~/" + filepath.ToSlash(r)
		}
	}

	resp := filePreviewResponse{
		Path:         resolved,
		RelativePath: relPath,
		Name:         filepath.Base(resolved),
		Root:         matchedRoot,
		Size:         info.Size(),
		Line:         line,
		EndLine:      endLine,
	}

	if info.IsDir() {
		resp.IsDir = true
		resp.Language = "directory"
		dirEntries, err := os.ReadDir(resolved)
		if err != nil {
			return filePreviewResponse{}, http.StatusInternalServerError, err
		}
		entries := make([]fileDirEntry, 0, len(dirEntries))
		for _, de := range dirEntries {
			name := de.Name()
			if name == ".git" || name == ".DS_Store" {
				continue
			}
			full := filepath.Join(resolved, name)
			if isSensitiveDeniedPath(full, homeDir) {
				continue
			}
			childRel := full
			if matchedRoot != "" {
				if r, err := filepath.Rel(matchedRoot, full); err == nil && !strings.HasPrefix(r, "..") {
					childRel = filepath.ToSlash(r)
				}
			}
			var sz int64
			if fi, err := de.Info(); err == nil {
				sz = fi.Size()
			}
			entries = append(entries, fileDirEntry{
				Name:  name,
				Path:  childRel,
				IsDir: de.IsDir(),
				Size:  sz,
			})
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].IsDir != entries[j].IsDir {
				return entries[i].IsDir
			}
			return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
		})
		if len(entries) > maxDirPreviewList {
			entries = entries[:maxDirPreviewList]
			resp.Truncated = true
		}
		resp.Entries = entries
		return resp, http.StatusOK, nil
	}

	f, err := os.Open(resolved)
	if err != nil {
		return filePreviewResponse{}, http.StatusInternalServerError, err
	}
	defer func() { _ = f.Close() }()

	buf, err := io.ReadAll(io.LimitReader(f, maxPreviewBytes+1))
	if err != nil {
		return filePreviewResponse{}, http.StatusInternalServerError, err
	}
	if len(buf) > maxPreviewBytes {
		resp.Truncated = true
		buf = buf[:maxPreviewBytes]
	}

	// Detect binary payload (NUL byte in first 8KiB).
	probeLen := len(buf)
	if probeLen > 8192 {
		probeLen = 8192
	}
	if bytes.IndexByte(buf[:probeLen], 0) >= 0 {
		resp.IsBinary = true
		resp.Language = "binary"
		return resp, http.StatusOK, nil
	}

	content := string(buf)
	resp.Content = content
	resp.Language = detectCodeLanguage(resolved)
	if content == "" {
		resp.TotalLines = 0
	} else {
		resp.TotalLines = strings.Count(content, "\n") + 1
		if strings.HasSuffix(content, "\n") {
			resp.TotalLines--
		}
	}
	return resp, http.StatusOK, nil
}

func resolvePreviewPath(ctx context.Context, cleanRef string, roots []string, homeDir string) (string, string, error) {
	if filepath.IsAbs(cleanRef) {
		abs := filepath.Clean(cleanRef)
		if _, err := os.Stat(abs); err == nil {
			for _, root := range roots {
				if isPathWithinAny(abs, []string{root}) {
					return abs, root, nil
				}
			}
			return abs, "", nil
		}
		return "", "", errors.New("file not found: " + cleanRef)
	}

	rel := filepath.Clean(strings.TrimPrefix(cleanRef, "./"))
	if rel == "." || strings.HasPrefix(rel, "..") {
		return "", "", errors.New("invalid relative file path")
	}

	// 1. Direct join against each search root (worktree -> repo -> all mounted dirs).
	for _, root := range roots {
		cand := filepath.Join(root, rel)
		if !isPathWithinAny(cand, []string{root}) {
			continue
		}
		if _, err := os.Stat(cand); err == nil {
			return cand, root, nil
		}
	}

	// 1b. Support `<mount_dir_name>/<subpath>` references (e.g. `frontend-app/src/App.tsx`) across mounted dirs.
	slashRel := filepath.ToSlash(rel)
	if idx := strings.IndexByte(slashRel, '/'); idx > 0 {
		prefix := slashRel[:idx]
		rest := slashRel[idx+1:]
		for _, root := range roots {
			if strings.EqualFold(filepath.Base(root), prefix) {
				cand := filepath.Join(root, filepath.FromSlash(rest))
				if isPathWithinAny(cand, []string{root}) {
					if _, err := os.Stat(cand); err == nil {
						return cand, root, nil
					}
				}
			}
		}
	}

	// 2. Bounded suffix fallback search in the primary workspace root so citations
	// like `utils/magnus_ops.py` or `schema.py` still open cleanly.
	if len(roots) > 0 {
		wantSlash := "/" + filepath.ToSlash(rel)
		wantBase := filepath.Base(rel)
		hasSlash := strings.Contains(filepath.ToSlash(rel), "/")

		for _, root := range roots {
			found := findBySuffix(ctx, root, wantSlash, wantBase, hasSlash)
			if found != "" {
				return found, root, nil
			}
		}
	}

	// 3. Fallback: try under homeDir if caller omitted ~/ prefix.
	if homeDir != "" {
		cand := filepath.Join(homeDir, rel)
		if isPathWithinAny(cand, []string{homeDir}) {
			if _, err := os.Stat(cand); err == nil {
				return cand, "", nil
			}
		}
	}

	return "", "", errors.New("file not found in workspace: " + cleanRef)
}

var skipWalkDirs = map[string]bool{
	".git":         true,
	".ssh":         true,
	".axon":        true,
	".aws":         true,
	".gnupg":       true,
	".kube":        true,
	"node_modules": true,
	"target":       true,
	"dist":         true,
	"build":        true,
	".venv":        true,
	"venv":         true,
	"__pycache__":  true,
	"vendor":       true,
	".next":        true,
	".idea":        true,
	".vscode":      true,
}

func findBySuffix(ctx context.Context, root, wantSlash, wantBase string, hasSlash bool) string {
	deadline := time.Now().Add(400 * time.Millisecond)
	visited := 0
	best := ""
	bestLen := 1 << 30

	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil || time.Now().After(deadline) || visited >= maxSuffixWalk {
			return fs.SkipAll
		}
		visited++
		if d.IsDir() {
			if p != root && skipWalkDirs[d.Name()] {
				return filepath.SkipDir
			}
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		slash := "/" + filepath.ToSlash(rel)
		matched := false
		if hasSlash {
			matched = strings.HasSuffix(slash, wantSlash)
		} else {
			matched = d.Name() == wantBase
		}
		if matched && len(slash) < bestLen {
			best = p
			bestLen = len(slash)
		}
		return nil
	})
	return best
}

func isPathWithinAny(target string, bases []string) bool {
	evalTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		evalTarget = filepath.Clean(target)
	}
	for _, b := range bases {
		if b == "" {
			continue
		}
		evalBase, err := filepath.EvalSymlinks(b)
		if err != nil {
			evalBase = filepath.Clean(b)
		}
		if evalTarget == evalBase {
			return true
		}
		if strings.HasPrefix(evalTarget, evalBase+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

var sensitiveHomeDirs = []string{
	".ssh",
	".aws",
	".gnupg",
	".kube",
}

var sensitiveAxonFiles = map[string]bool{
	"config.json":            true,
	"axon.db":                true,
	"axon.db-wal":            true,
	"axon.db-shm":            true,
	"feishu_user_token.json": true,
	"feishu_bindings.json":   true,
	"node_state.json":        true,
	"node_daemon.pid":        true,
	"client.json":            true,
}

var sensitiveKeyExts = map[string]bool{
	".key": true,
	".pem": true,
	".p12": true,
}

var sensitiveKeyPrefixes = []string{
	"id_rsa",
	"id_ed25519",
	"id_ecdsa",
	"id_dsa",
}

// IsSensitivePreviewPath reports whether target falls inside a sensitive credential/key
// path that must never be exposed by file preview or media endpoints.
func IsSensitivePreviewPath(target, homeDir string) bool {
	return isSensitiveDeniedPath(target, homeDir)
}

func isSensitiveDeniedPath(target, homeDir string) bool {
	if strings.TrimSpace(target) == "" {
		return false
	}

	candidates := []string{filepath.Clean(target)}
	if evalTarget, err := filepath.EvalSymlinks(target); err == nil && evalTarget != "" {
		evalTarget = filepath.Clean(evalTarget)
		if evalTarget != candidates[0] {
			candidates = append(candidates, evalTarget)
		}
	}

	var deniedHomeDirs []string
	var deniedHomeFiles []string
	if homeDir = strings.TrimSpace(homeDir); homeDir != "" {
		homes := []string{filepath.Clean(homeDir)}
		if evalHome, err := filepath.EvalSymlinks(homeDir); err == nil && evalHome != "" {
			evalHome = filepath.Clean(evalHome)
			if evalHome != homes[0] {
				homes = append(homes, evalHome)
			}
		}
		for _, h := range homes {
			for _, d := range sensitiveHomeDirs {
				deniedHomeDirs = append(deniedHomeDirs, filepath.Join(h, d))
			}
			deniedHomeFiles = append(deniedHomeFiles, filepath.Join(h, ".codex", "auth.json"))
			for name := range sensitiveAxonFiles {
				deniedHomeFiles = append(deniedHomeFiles, filepath.Join(h, ".axon", name))
			}
		}
	}

	for _, cand := range candidates {
		base := strings.ToLower(filepath.Base(cand))
		if strings.HasPrefix(base, ".env") {
			return true
		}
		if sensitiveKeyExts[strings.ToLower(filepath.Ext(base))] {
			return true
		}
		for _, prefix := range sensitiveKeyPrefixes {
			if strings.HasPrefix(base, prefix) {
				return true
			}
		}
		if len(deniedHomeDirs) > 0 && isPathWithinAny(cand, deniedHomeDirs) {
			return true
		}
		for _, df := range deniedHomeFiles {
			if cand == df {
				return true
			}
		}

		// Segment-level fallback catches sensitive dotfiles regardless of homeDir resolution.
		segs := strings.Split(filepath.ToSlash(cand), "/")
		for i, seg := range segs {
			lower := strings.ToLower(seg)
			switch lower {
			case ".ssh", ".aws", ".gnupg", ".kube":
				return true
			case ".codex":
				if i+1 < len(segs) && strings.EqualFold(segs[i+1], "auth.json") {
					return true
				}
			case ".axon":
				if i+1 < len(segs) && sensitiveAxonFiles[strings.ToLower(segs[i+1])] {
					return true
				}
			}
		}
	}
	return false
}

func detectCodeLanguage(path string) string {
	base := strings.ToLower(filepath.Base(path))
	switch base {
	case "makefile", "gnumakefile":
		return "makefile"
	case "dockerfile":
		return "dockerfile"
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go":
		return "go"
	case ".py", ".pyi":
		return "python"
	case ".ts":
		return "typescript"
	case ".tsx":
		return "tsx"
	case ".js", ".mjs", ".cjs":
		return "javascript"
	case ".jsx":
		return "jsx"
	case ".rs":
		return "rust"
	case ".java":
		return "java"
	case ".kt":
		return "kotlin"
	case ".c", ".h":
		return "c"
	case ".cc", ".cpp", ".hpp":
		return "cpp"
	case ".json", ".jsonl":
		return "json"
	case ".yaml", ".yml":
		return "yaml"
	case ".toml":
		return "toml"
	case ".md", ".mdx", ".markdown":
		return "markdown"
	case ".sh", ".bash", ".zsh":
		return "bash"
	case ".sql":
		return "sql"
	case ".css", ".scss":
		return "css"
	case ".html", ".htm":
		return "html"
	case ".xml", ".svg":
		return "xml"
	case ".proto":
		return "protobuf"
	default:
		return "text"
	}
}
