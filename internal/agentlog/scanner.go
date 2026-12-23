package agentlog

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// SessionFile describes a discovered local CLI agent session log file.
type SessionFile struct {
	Adapter   string
	AbsPath   string
	RelPath   string
	CanonName string
	Size      int64
	ModTime   time.Time
}

// SanitizeSegment normalizes a host or path segment to lowercase [a-z0-9-_], returning fallback if empty.
func SanitizeSegment(s, fallback string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return fallback
	}
	return b.String()
}

// ParseAgentFilter parses a comma-separated agent filter string ("all", "codex,gemini,agy", aliases like "dsh",
// "antigravity", "agy-desktop", "gemini-cli", "claude-code") into an allow-map keyed by canonical adapter name
// ("claude", "codex", "pi", "gemini", "agy", "deepseek").
func ParseAgentFilter(raw string) map[string]bool {
	all := map[string]bool{
		"claude":   true,
		"codex":    true,
		"pi":       true,
		"gemini":   true,
		"agy":      true,
		"deepseek": true,
	}
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" || raw == "all" {
		return all
	}
	out := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		switch p {
		case "gemini-cli":
			p = "gemini"
		case "claude-code":
			p = "claude"
		case "dsh":
			p = "deepseek"
		case "antigravity", "agy-desktop":
			p = "agy"
		}
		if all[p] {
			out[p] = true
		}
	}
	if len(out) == 0 {
		return all
	}
	return out
}

// CanonicalUploadName produces a flat, collision-free upload filename for a discovered session file.
// Generic filenames like transcript_full.jsonl, transcript.jsonl, session.*.jsonl, or session-*.json
// are prefixed with their nearest meaningful parent directory segment.
func CanonicalUploadName(relPath string) string {
	norm := strings.ReplaceAll(relPath, "\\", "/")
	base := filepath.Base(norm)
	if base == "transcript_full.jsonl" || base == "transcript.jsonl" || strings.HasPrefix(base, "session.") {
		parts := strings.Split(strings.Trim(norm, "/"), "/")
		prefix := ""
		for i := len(parts) - 2; i >= 0; i-- {
			seg := parts[i]
			if seg != "logs" && seg != ".system_generated" && seg != "" {
				prefix = SanitizeSegment(seg, "")
				break
			}
		}
		if prefix != "" {
			return prefix + "__" + base
		}
	}
	if strings.HasPrefix(base, "session-") && strings.HasSuffix(base, ".json") {
		parts := strings.Split(strings.Trim(norm, "/"), "/")
		prefix := ""
		for i := len(parts) - 2; i >= 0; i-- {
			seg := parts[i]
			if seg != "chats" && seg != "tmp" && seg != "" {
				prefix = SanitizeSegment(seg, "")
				break
			}
		}
		if prefix != "" {
			return prefix + "__" + base
		}
	}
	return base
}

// ScanLocalSessions discovers local CLI agent session logs under home across Codex, Claude, Pi,
// Gemini CLI, Antigravity (agy), and DeepSeek Harness. Symlinks are resolved to real target size/mtime,
// zero-byte files are skipped, results older than cutoff (when non-zero) are excluded, and duplicate
// adapter/canonical-name entries keep the newest (or largest on equal mtime) file.
func ScanLocalSessions(home string, allowed map[string]bool, cutoff time.Time) []SessionFile {
	if strings.TrimSpace(home) == "" {
		return nil
	}
	if allowed == nil {
		allowed = ParseAgentFilter("all")
	}

	type sourceSpec struct {
		adapter  string
		authRoot string
		root     string
		match    func(relPath string) bool
	}
	specs := []sourceSpec{
		{
			adapter:  "codex",
			authRoot: filepath.Join(home, ".codex"),
			root:     filepath.Join(home, ".codex", "sessions"),
			match: func(rel string) bool {
				return strings.HasSuffix(rel, ".jsonl") || strings.HasSuffix(rel, ".jsonl.zst")
			},
		},
		{
			adapter:  "codex",
			authRoot: filepath.Join(home, ".codex"),
			root:     filepath.Join(home, ".codex", "archived_sessions"),
			match: func(rel string) bool {
				return strings.HasSuffix(rel, ".jsonl") || strings.HasSuffix(rel, ".jsonl.zst")
			},
		},
		{
			adapter:  "claude",
			authRoot: filepath.Join(home, ".claude"),
			root:     filepath.Join(home, ".claude", "projects"),
			match: func(rel string) bool {
				norm := filepath.ToSlash(rel)
				if strings.Contains(norm, "/subagents/") || strings.HasPrefix(norm, "subagents/") {
					return false
				}
				return strings.HasSuffix(norm, ".jsonl")
			},
		},
		{
			adapter:  "pi",
			authRoot: filepath.Join(home, ".pi"),
			root:     filepath.Join(home, ".pi", "agent", "sessions"),
			match: func(rel string) bool {
				return strings.HasSuffix(rel, ".jsonl")
			},
		},
		{
			adapter:  "gemini",
			authRoot: filepath.Join(home, ".gemini"),
			root:     filepath.Join(home, ".gemini", "tmp"),
			match: func(rel string) bool {
				norm := filepath.ToSlash(rel)
				base := filepath.Base(norm)
				return strings.Contains(norm, "/chats/") && strings.HasPrefix(base, "session-") && strings.HasSuffix(base, ".json")
			},
		},
		{
			adapter:  "deepseek",
			authRoot: filepath.Join(home, ".dsh"),
			root:     filepath.Join(home, ".dsh", "sessions"),
			match: func(rel string) bool {
				return strings.HasSuffix(rel, ".jsonl") || strings.HasSuffix(rel, ".jsonl.zstd")
			},
		},
	}

	var results []SessionFile
	seen := make(map[string]int) // adapter+"/"+canonName -> index in results
	addResult := func(item SessionFile) {
		if item.Size <= 0 {
			return
		}
		if !cutoff.IsZero() && item.ModTime.Before(cutoff) {
			return
		}
		key := item.Adapter + "/" + item.CanonName
		if idx, exists := seen[key]; exists {
			if item.ModTime.After(results[idx].ModTime) || (item.ModTime.Equal(results[idx].ModTime) && item.Size > results[idx].Size) {
				results[idx] = item
			}
			return
		}
		seen[key] = len(results)
		results = append(results, item)
	}

	for _, spec := range specs {
		if !allowed[spec.adapter] {
			continue
		}
		authRoot, ok := resolveAuthRoot(spec.authRoot)
		if !ok {
			continue
		}
		walkRoot, err := filepath.EvalSymlinks(spec.root)
		if err != nil || walkRoot == "" {
			continue
		}
		walkRoot = filepath.Clean(walkRoot)
		if !isWithinRoot(authRoot, walkRoot) {
			continue
		}
		if info, err := os.Stat(walkRoot); err != nil || !info.IsDir() {
			continue
		}
		_ = filepath.WalkDir(walkRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.IsDir() {
				if spec.adapter == "claude" && d.Name() == "subagents" {
					return filepath.SkipDir
				}
				return nil
			}
			rel, err := filepath.Rel(walkRoot, path)
			if err != nil {
				return nil
			}
			if !spec.match(rel) {
				return nil
			}
			info, ok := validRegularFileInRoot(path, authRoot)
			if !ok {
				return nil
			}
			slashRel := filepath.ToSlash(rel)
			addResult(SessionFile{
				Adapter:   spec.adapter,
				AbsPath:   path,
				RelPath:   slashRel,
				CanonName: CanonicalUploadName(slashRel),
				Size:      info.Size(),
				ModTime:   info.ModTime(),
			})
			return nil
		})
	}

	// Fast direct probe for Antigravity (agy) brain directories: avoids recursively walking
	// scratch/node_modules/, .system_generated/steps/, and thousands of unrelated artifacts.
	if allowed["agy"] {
		for _, agyDirName := range []string{"antigravity", "antigravity-cli"} {
			agyAuthRoot, ok := resolveAuthRoot(filepath.Join(home, ".gemini", agyDirName))
			brainRoot, bErr := filepath.EvalSymlinks(filepath.Join(home, ".gemini", agyDirName, "brain"))
			if !ok || bErr != nil || !isWithinRoot(agyAuthRoot, brainRoot) {
				continue
			}
			brainRoot = filepath.Clean(brainRoot)
			entries, err := os.ReadDir(brainRoot)
			if err != nil {
				continue
			}
			for _, ent := range entries {
				name := ent.Name()
				if strings.HasPrefix(name, ".") {
					continue
				}
				convDir := filepath.Join(brainRoot, name)
				if !ent.IsDir() {
					if fi, sErr := os.Stat(convDir); sErr != nil || !fi.IsDir() {
						continue
					}
				}
				logsDir := filepath.Join(convDir, ".system_generated", "logs")
				fullPath := filepath.Join(logsDir, "transcript_full.jsonl")
				compactPath := filepath.Join(logsDir, "transcript.jsonl")
				chosenPath := ""
				var chosenInfo os.FileInfo
				if fi, ok := validRegularFileInRoot(fullPath, agyAuthRoot); ok {
					chosenPath = fullPath
					chosenInfo = fi
				} else if fi, ok := validRegularFileInRoot(compactPath, agyAuthRoot); ok {
					chosenPath = compactPath
					chosenInfo = fi
				}
				if chosenPath == "" {
					continue
				}
				rel, err := filepath.Rel(brainRoot, chosenPath)
				if err != nil {
					continue
				}
				slashRel := filepath.ToSlash(rel)
				addResult(SessionFile{
					Adapter:   "agy",
					AbsPath:   chosenPath,
					RelPath:   slashRel,
					CanonName: CanonicalUploadName(slashRel),
					Size:      chosenInfo.Size(),
					ModTime:   chosenInfo.ModTime(),
				})
			}
		}
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].Adapter != results[j].Adapter {
			return results[i].Adapter < results[j].Adapter
		}
		if !results[i].ModTime.Equal(results[j].ModTime) {
			return results[i].ModTime.After(results[j].ModTime)
		}
		return results[i].CanonName < results[j].CanonName
	})
	return results
}

func resolveAuthRoot(authRoot string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(authRoot)
	if err != nil || resolved == "" {
		return "", false
	}
	return filepath.Clean(resolved), true
}

func isWithinRoot(root, target string) bool {
	if root == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}

func validRegularFileInRoot(path, authRoot string) (os.FileInfo, bool) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || !isWithinRoot(authRoot, resolved) {
		return nil, false
	}
	fi, err := os.Stat(resolved)
	if err != nil || fi.IsDir() || fi.Size() <= 0 {
		return nil, false
	}
	return fi, true
}
