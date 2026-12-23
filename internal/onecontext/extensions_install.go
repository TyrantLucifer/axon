package onecontext

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// DiscoveredExternalSkill represents one skill found inside an external Git repo, URL, local dir, or ZIP archive.
type DiscoveredExternalSkill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	RelPath     string `json:"rel_path"`
	FileCount   int    `json:"file_count"`
	Exists      bool   `json:"exists"`
}

// SkillInspectResult is returned by InspectSkillSource so the UI can preview before installing.
type SkillInspectResult struct {
	SourceType string                    `json:"source_type"` // "git" | "url" | "local"
	Normalized string                    `json:"normalized"`
	Branch     string                    `json:"branch,omitempty"`
	Subpath    string                    `json:"subpath,omitempty"`
	SkillHint  string                    `json:"skill_hint,omitempty"`
	Skills     []DiscoveredExternalSkill `json:"skills"`
	Warning    string                    `json:"warning,omitempty"`
}

// SkillInstallResult summarizes an external skill installation.
type SkillInstallResult struct {
	Installed []string       `json:"installed"`
	Skipped   []string       `json:"skipped,omitempty"`
	Overview  SkillsOverview `json:"overview"`
}

type parsedSkillSource struct {
	SourceType string // "git" | "url" | "local"
	RepoURL    string
	RawURL     string
	LocalPath  string
	Branch     string
	Subpath    string
	SkillHint  string
}

var githubSlugRe = regexp.MustCompile(`^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+(?:/.*)?$`)
var unsafeNameCharsRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// ParseSkillSource normalizes Git URLs, GitHub tree URLs, `npx skills add ...`, raw SKILL.md URLs, and local paths.
func ParseSkillSource(raw string) (parsedSkillSource, error) {
	input := strings.TrimSpace(raw)
	if input == "" {
		return parsedSkillSource{}, fmt.Errorf("请输入 Git 仓库地址、技能 URL 或 npx skills add 命令")
	}

	// Support pasting full CLI commands like:
	// `npx skills add owner/repo --skill my-skill` or `npx -y skills add https://github.com/...`
	skillHint := ""
	low := strings.ToLower(input)
	if strings.HasPrefix(low, "npx ") || strings.HasPrefix(low, "pnpx ") || strings.HasPrefix(low, "bunx ") || strings.HasPrefix(low, "skills ") {
		tokens := splitShellWords(input)
		var candidate string
		for i := 0; i < len(tokens); i++ {
			tok := tokens[i]
			if tok == "--skill" || tok == "-s" {
				if i+1 < len(tokens) {
					skillHint = strings.TrimSpace(tokens[i+1])
					i++
				}
				continue
			}
			if strings.HasPrefix(tok, "--skill=") {
				skillHint = strings.TrimSpace(strings.TrimPrefix(tok, "--skill="))
				continue
			}
			if strings.HasPrefix(tok, "-") {
				continue
			}
			lt := strings.ToLower(tok)
			if lt == "npx" || lt == "pnpx" || lt == "bunx" || lt == "skills" || lt == "add" || lt == "install" || lt == "@vercel/skills" {
				continue
			}
			if candidate == "" {
				candidate = tok
			}
		}
		if candidate == "" {
			return parsedSkillSource{}, fmt.Errorf("未能从命令中识别出技能仓库地址")
		}
		input = candidate
	}

	// Local directory path on the devbox
	if strings.HasPrefix(input, "/") || strings.HasPrefix(input, "~/") || strings.HasPrefix(input, "./") {
		p := input
		if strings.HasPrefix(p, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				p = filepath.Join(home, p[2:])
			}
		}
		return parsedSkillSource{
			SourceType: "local",
			LocalPath:  filepath.Clean(p),
			SkillHint:  skillHint,
		}, nil
	}

	// SSH git URL: git@host:group/repo.git
	if strings.HasPrefix(input, "git@") || strings.HasPrefix(input, "ssh://") {
		return parsedSkillSource{
			SourceType: "git",
			RepoURL:    input,
			SkillHint:  skillHint,
		}, nil
	}

	// HTTP(S) URL
	if strings.HasPrefix(input, "http://") || strings.HasPrefix(input, "https://") {
		u, err := url.Parse(input)
		if err != nil || u.Host == "" {
			return parsedSkillSource{}, fmt.Errorf("无法解析 URL: %s", input)
		}
		hostLow := strings.ToLower(u.Host)
		p := strings.Trim(u.Path, "/")

		// Direct raw markdown / SKILL.md URL
		if strings.HasSuffix(strings.ToLower(p), ".md") && !strings.Contains(p, "/blob/") {
			return parsedSkillSource{
				SourceType: "url",
				RawURL:     input,
				SkillHint:  skillHint,
			}, nil
		}
		// GitHub blob URL pointing to a SKILL.md -> convert to raw.githubusercontent.com
		if hostLow == "github.com" {
			segs := strings.Split(p, "/")
			if len(segs) >= 5 && segs[2] == "blob" && strings.HasSuffix(strings.ToLower(p), ".md") {
				rawURL := fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/%s", segs[0], segs[1], segs[3], strings.Join(segs[4:], "/"))
				return parsedSkillSource{
					SourceType: "url",
					RawURL:     rawURL,
					SkillHint:  skillHint,
				}, nil
			}
			if len(segs) >= 4 && segs[2] == "tree" {
				repoURL := fmt.Sprintf("https://github.com/%s/%s.git", segs[0], segs[1])
				branch := segs[3]
				subpath := ""
				if len(segs) > 4 {
					subpath = strings.Join(segs[4:], "/")
				}
				return parsedSkillSource{
					SourceType: "git",
					RepoURL:    repoURL,
					Branch:     branch,
					Subpath:    subpath,
					SkillHint:  skillHint,
				}, nil
			}
			if len(segs) >= 2 {
				repoName := strings.TrimSuffix(segs[1], ".git")
				return parsedSkillSource{
					SourceType: "git",
					RepoURL:    fmt.Sprintf("https://github.com/%s/%s.git", segs[0], repoName),
					SkillHint:  skillHint,
				}, nil
			}
		}

		// GitLab / self-hosted Git `/-/tree/<branch>/<subpath>`
		if idx := strings.Index(p, "/-/tree/"); idx > 0 {
			repoPart := p[:idx]
			rest := p[idx+len("/-/tree/"):]
			restSegs := strings.SplitN(rest, "/", 2)
			branch := restSegs[0]
			subpath := ""
			if len(restSegs) > 1 {
				subpath = restSegs[1]
			}
			return parsedSkillSource{
				SourceType: "git",
				RepoURL:    fmt.Sprintf("%s://%s/%s.git", u.Scheme, u.Host, strings.TrimSuffix(repoPart, ".git")),
				Branch:     branch,
				Subpath:    subpath,
				SkillHint:  skillHint,
			}, nil
		}

		return parsedSkillSource{
			SourceType: "git",
			RepoURL:    input,
			SkillHint:  skillHint,
		}, nil
	}

	// GitHub short slug: owner/repo or owner/repo/subpath
	if githubSlugRe.MatchString(input) {
		segs := strings.Split(input, "/")
		subpath := ""
		if len(segs) > 2 {
			subpath = strings.Join(segs[2:], "/")
		}
		return parsedSkillSource{
			SourceType: "git",
			RepoURL:    fmt.Sprintf("https://github.com/%s/%s.git", segs[0], strings.TrimSuffix(segs[1], ".git")),
			Subpath:    subpath,
			SkillHint:  skillHint,
		}, nil
	}

	return parsedSkillSource{}, fmt.Errorf("无法识别技能来源 %q（支持 GitHub/Codebase 仓库地址、owner/repo、npx skills add 命令、SKILL.md 链接或云端本地目录）", input)
}

// InspectSkillSource fetches or scans an external source and lists all discoverable SKILL.md skills without installing yet.
func (e *ExtensionManager) InspectSkillSource(ctx context.Context, rawSource string) (SkillInspectResult, error) {
	parsed, err := ParseSkillSource(rawSource)
	if err != nil {
		return SkillInspectResult{}, err
	}
	res := SkillInspectResult{
		SourceType: parsed.SourceType,
		Branch:     parsed.Branch,
		Subpath:    parsed.Subpath,
		SkillHint:  parsed.SkillHint,
	}

	switch parsed.SourceType {
	case "url":
		res.Normalized = parsed.RawURL
		rawMD, err := fetchRemoteText(ctx, parsed.RawURL, 2*1024*1024)
		if err != nil {
			return res, err
		}
		name, desc := parseSkillFrontmatter(rawMD, deriveNameFromURL(parsed.RawURL))
		res.Skills = []DiscoveredExternalSkill{{
			Name:        name,
			Description: desc,
			RelPath:     "SKILL.md",
			FileCount:   1,
			Exists:      e.managedSkillExists(name),
		}}
		return res, nil

	case "local":
		res.Normalized = parsed.LocalPath
		found, err := discoverSkillsInDir(parsed.LocalPath, e)
		if err != nil {
			return res, err
		}
		res.Skills = found
		return res, nil

	case "git":
		res.Normalized = parsed.RepoURL
		tmpDir, err := os.MkdirTemp("", "axon-skill-inspect-*")
		if err != nil {
			return res, err
		}
		defer os.RemoveAll(tmpDir)

		if err := shallowCloneRepo(ctx, parsed.RepoURL, parsed.Branch, tmpDir); err != nil {
			return res, err
		}
		scanRoot := tmpDir
		if parsed.Subpath != "" {
			candidate := filepath.Join(tmpDir, filepath.FromSlash(parsed.Subpath))
			if st, err := os.Stat(candidate); err == nil && st.IsDir() {
				scanRoot = candidate
			}
		}
		found, err := discoverSkillsInDir(scanRoot, e)
		if err != nil {
			return res, err
		}
		if len(found) == 0 {
			return res, fmt.Errorf("未在该仓库中发现包含 SKILL.md 的技能目录")
		}
		res.Skills = found
		return res, nil
	}
	return res, fmt.Errorf("unsupported source type: %s", parsed.SourceType)
}

// InstallSkillsFromSource installs selected (or all, when selectedNames is empty) skills from a Git repo, URL, or local directory.
func (e *ExtensionManager) InstallSkillsFromSource(ctx context.Context, rawSource string, selectedNames []string, targetKeys []string) (SkillInstallResult, error) {
	parsed, err := ParseSkillSource(rawSource)
	if err != nil {
		return SkillInstallResult{}, err
	}
	if len(targetKeys) == 0 {
		targetKeys = []string{"codex", "claude", "pi", "gemini", "agy"}
	}
	if len(selectedNames) == 0 && parsed.SkillHint != "" {
		selectedNames = []string{parsed.SkillHint}
	}
	wantSet := make(map[string]bool, len(selectedNames))
	for _, n := range selectedNames {
		if s := strings.TrimSpace(n); s != "" {
			wantSet[strings.ToLower(s)] = true
		}
	}

	switch parsed.SourceType {
	case "url":
		rawMD, err := fetchRemoteText(ctx, parsed.RawURL, 2*1024*1024)
		if err != nil {
			return SkillInstallResult{}, err
		}
		name, desc := parseSkillFrontmatter(rawMD, deriveNameFromURL(parsed.RawURL))
		if _, err := e.SaveSkill(name, desc, rawMD, targetKeys); err != nil {
			return SkillInstallResult{}, err
		}
		ov, _ := e.ListSkills()
		return SkillInstallResult{Installed: []string{name}, Overview: ov}, nil

	case "local":
		return e.installFromDirectory(parsed.LocalPath, wantSet, targetKeys)

	case "git":
		tmpDir, err := os.MkdirTemp("", "axon-skill-install-*")
		if err != nil {
			return SkillInstallResult{}, err
		}
		defer os.RemoveAll(tmpDir)

		if err := shallowCloneRepo(ctx, parsed.RepoURL, parsed.Branch, tmpDir); err != nil {
			return SkillInstallResult{}, err
		}
		scanRoot := tmpDir
		if parsed.Subpath != "" {
			candidate := filepath.Join(tmpDir, filepath.FromSlash(parsed.Subpath))
			if st, err := os.Stat(candidate); err == nil && st.IsDir() {
				scanRoot = candidate
			}
		}
		return e.installFromDirectory(scanRoot, wantSet, targetKeys)
	}
	return SkillInstallResult{}, fmt.Errorf("unsupported source type: %s", parsed.SourceType)
}

// InstallSkillsFromUpload installs skills from an uploaded `.md` file or `.zip` archive (with Zip Slip protection).
func (e *ExtensionManager) InstallSkillsFromUpload(filename string, data []byte, targetKeys []string) (SkillInstallResult, error) {
	if len(data) == 0 {
		return SkillInstallResult{}, fmt.Errorf("上传内容为空")
	}
	if len(data) > 25*1024*1024 {
		return SkillInstallResult{}, fmt.Errorf("上传文件过大（上限 25MB）")
	}
	if len(targetKeys) == 0 {
		targetKeys = []string{"codex", "claude", "pi", "gemini", "agy"}
	}

	ext := strings.ToLower(filepath.Ext(filename))
	if ext == ".md" || ext == ".markdown" {
		fallback := strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename))
		if strings.EqualFold(fallback, "skill") {
			fallback = "custom-skill"
		}
		name, desc := parseSkillFrontmatter(string(data), fallback)
		if _, err := e.SaveSkill(name, desc, string(data), targetKeys); err != nil {
			return SkillInstallResult{}, err
		}
		ov, _ := e.ListSkills()
		return SkillInstallResult{Installed: []string{name}, Overview: ov}, nil
	}

	if ext == ".zip" {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return SkillInstallResult{}, fmt.Errorf("ZIP 文件损坏或格式无效: %w", err)
		}
		tmpDir, err := os.MkdirTemp("", "axon-skill-zip-*")
		if err != nil {
			return SkillInstallResult{}, err
		}
		defer os.RemoveAll(tmpDir)

		cleanTmp := filepath.Clean(tmpDir) + string(os.PathSeparator)
		var totalBytes int64
		for _, f := range zr.File {
			if strings.HasPrefix(f.Name, "__MACOSX/") || strings.Contains(f.Name, "/.DS_Store") {
				continue
			}
			targetPath := filepath.Join(tmpDir, filepath.FromSlash(f.Name))
			if !strings.HasPrefix(filepath.Clean(targetPath)+string(os.PathSeparator), cleanTmp) && filepath.Clean(targetPath) != filepath.Clean(tmpDir) {
				return SkillInstallResult{}, fmt.Errorf("ZIP 包含非法路径: %s", f.Name)
			}
			if f.FileInfo().IsDir() {
				_ = os.MkdirAll(targetPath, 0o755)
				continue
			}
			if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
				return SkillInstallResult{}, err
			}
			rc, err := f.Open()
			if err != nil {
				return SkillInstallResult{}, err
			}
			out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				_ = rc.Close()
				return SkillInstallResult{}, err
			}
			n, copyErr := io.Copy(out, io.LimitReader(rc, 20*1024*1024))
			_ = out.Close()
			_ = rc.Close()
			if copyErr != nil {
				return SkillInstallResult{}, copyErr
			}
			totalBytes += n
			if totalBytes > 60*1024*1024 {
				return SkillInstallResult{}, fmt.Errorf("ZIP 解压体积超过安全上限（60MB）")
			}
		}
		return e.installFromDirectory(tmpDir, nil, targetKeys)
	}

	return SkillInstallResult{}, fmt.Errorf("仅支持上传 .zip 技能包或 .md（SKILL.md）文件")
}

func (e *ExtensionManager) installFromDirectory(rootDir string, wantSet map[string]bool, targetKeys []string) (SkillInstallResult, error) {
	candidates, err := findSkillDirs(rootDir)
	if err != nil {
		return SkillInstallResult{}, err
	}
	if len(candidates) == 0 {
		return SkillInstallResult{}, fmt.Errorf("未在目录中发现包含 SKILL.md 的技能")
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	var installed, skipped []string
	for _, cand := range candidates {
		if len(wantSet) > 0 && !wantSet[strings.ToLower(cand.Name)] && !wantSet[strings.ToLower(filepath.Base(cand.AbsDir))] {
			skipped = append(skipped, cand.Name)
			continue
		}
		dstDir := filepath.Join(e.dataDir, "skills", cand.Name)
		_ = os.RemoveAll(dstDir)
		if err := copySkillDir(cand.AbsDir, dstDir); err != nil {
			return SkillInstallResult{}, fmt.Errorf("安装技能 %s 失败: %w", cand.Name, err)
		}
		// Ensure canonical uppercase SKILL.md exists even if source used skill.md.
		if _, err := os.Stat(filepath.Join(dstDir, "SKILL.md")); err != nil {
			if raw, rErr := os.ReadFile(filepath.Join(dstDir, "skill.md")); rErr == nil {
				_ = os.WriteFile(filepath.Join(dstDir, "SKILL.md"), raw, 0o644)
			}
		}
		for _, tk := range targetKeys {
			if tk == "axon" {
				continue
			}
			if dir, ok := e.skillTargetDir(tk); ok {
				_ = linkSkillLocked(dstDir, dir, cand.Name)
			}
		}
		installed = append(installed, cand.Name)
	}
	if len(installed) == 0 {
		return SkillInstallResult{}, fmt.Errorf("未匹配到任何要安装的技能（请检查技能名称）")
	}
	e.mu.Unlock()
	ov, _ := e.ListSkills()
	e.mu.Lock()
	return SkillInstallResult{
		Installed: installed,
		Skipped:   skipped,
		Overview:  ov,
	}, nil
}

type foundSkillDir struct {
	Name        string
	Description string
	RelPath     string
	AbsDir      string
	FileCount   int
}

func discoverSkillsInDir(rootDir string, e *ExtensionManager) ([]DiscoveredExternalSkill, error) {
	cands, err := findSkillDirs(rootDir)
	if err != nil {
		return nil, err
	}
	out := make([]DiscoveredExternalSkill, 0, len(cands))
	for _, c := range cands {
		out = append(out, DiscoveredExternalSkill{
			Name:        c.Name,
			Description: c.Description,
			RelPath:     c.RelPath,
			FileCount:   c.FileCount,
			Exists:      e.managedSkillExists(c.Name),
		})
	}
	return out, nil
}

func findSkillDirs(rootDir string) ([]foundSkillDir, error) {
	info, err := os.Stat(rootDir)
	if err != nil {
		return nil, fmt.Errorf("目录不存在或无法访问: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("路径不是目录: %s", rootDir)
	}

	var out []foundSkillDir
	seenNames := make(map[string]bool)

	err = filepath.WalkDir(rootDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			base := d.Name()
			if base == ".git" || base == "node_modules" || base == ".venv" || base == "dist" || base == "target" || base == "__MACOSX" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(d.Name(), "SKILL.md") {
			return nil
		}
		dir := filepath.Dir(p)
		raw, rErr := os.ReadFile(p)
		if rErr != nil {
			return nil
		}
		fallback := filepath.Base(dir)
		if filepath.Clean(dir) == filepath.Clean(rootDir) {
			fallback = "imported-skill"
		}
		name, desc := parseSkillFrontmatter(string(raw), fallback)
		if seenNames[name] {
			return nil
		}
		seenNames[name] = true
		rel, _ := filepath.Rel(rootDir, dir)
		if rel == "." || rel == "" {
			rel = "SKILL.md"
		}
		out = append(out, foundSkillDir{
			Name:        name,
			Description: desc,
			RelPath:     filepath.ToSlash(rel),
			AbsDir:      dir,
			FileCount:   countFilesInDir(dir),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func countFilesInDir(dir string) int {
	n := 0
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		n++
		return nil
	})
	return n
}

func copySkillDir(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			rel, _ := filepath.Rel(src, p)
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if info, sErr := d.Info(); sErr == nil && info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		return os.WriteFile(target, raw, mode)
	})
}

func shallowCloneRepo(ctx context.Context, repoURL, branch, dst string) error {
	cloneCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	args := []string{"clone", "--depth", "1"}
	if strings.TrimSpace(branch) != "" {
		args = append(args, "--branch", strings.TrimSpace(branch))
	}
	args = append(args, repoURL, dst)

	cmd := exec.CommandContext(cloneCtx, "git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 400 {
			msg = msg[len(msg)-400:]
		}
		return fmt.Errorf("克隆仓库失败: %s (%v)", msg, err)
	}
	return nil
}

func fetchRemoteText(ctx context.Context, rawURL string, maxBytes int64) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Axon-Skill-Installer/1.0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("拉取远程文件失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("拉取远程文件失败: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (e *ExtensionManager) managedSkillExists(name string) bool {
	_, err := os.Stat(filepath.Join(e.dataDir, "skills", name))
	return err == nil
}

func parseSkillFrontmatter(content, fallbackName string) (name, desc string) {
	trimmed := strings.TrimSpace(content)
	if strings.HasPrefix(trimmed, "---") {
		lines := strings.Split(trimmed, "\n")
		for i := 1; i < len(lines); i++ {
			line := strings.TrimSpace(lines[i])
			if line == "---" {
				break
			}
			if strings.HasPrefix(line, "name:") && name == "" {
				name = strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "name:")), `"'`)
			} else if strings.HasPrefix(line, "description:") && desc == "" {
				desc = strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "description:")), `"'`)
			}
		}
	}
	name = sanitizeExtName(name)
	if name == "" {
		name = sanitizeExtName(fallbackName)
	}
	if name == "" {
		name = "external-skill"
	}
	return name, desc
}

func deriveNameFromURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "external-skill"
	}
	p := strings.Trim(u.Path, "/")
	base := path.Base(p)
	if strings.EqualFold(base, "skill.md") {
		parent := path.Base(path.Dir(p))
		if parent != "" && parent != "." && parent != "/" {
			return parent
		}
	}
	return strings.TrimSuffix(base, path.Ext(base))
}

func sanitizeExtName(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	s = unsafeNameCharsRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-._")
	if len(s) > 64 {
		s = strings.TrimRight(s[:64], "-._")
	}
	if s == "" || !validExtNameRe.MatchString(s) {
		return ""
	}
	return s
}

// ======================== External MCP Importer ========================

// MCPParseResult previews MCP servers parsed from pasted JSON, CLI commands, npm packages, or URLs.
type MCPParseResult struct {
	Format  string          `json:"format"` // "json" | "command" | "package" | "url"
	Servers []MCPServerItem `json:"servers"`
	Warning string          `json:"warning,omitempty"`
}

// MCPImportResult summarizes a batch external MCP import.
type MCPImportResult struct {
	Imported []string    `json:"imported"`
	Overview MCPOverview `json:"overview"`
}

// ParseMCPImportInput accepts:
// 1. Standard MCP JSON (`{"mcpServers": {...}}`, bare map `{"name": {...}}`, or single server object `{...}`)
// 2. One-line command (`npx -y @upstash/context7-mcp`, `uvx mcp-server-git ...`)
// 3. Bare npm package (`@modelcontextprotocol/server-filesystem`)
// 4. Remote HTTP/SSE MCP URL (`https://mcp.example.com/sse`)
func ParseMCPImportInput(raw string, preferredName string) (MCPParseResult, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return MCPParseResult{}, fmt.Errorf("请粘贴 MCP JSON 配置、npx/uvx 启动命令、npm 包名或远程 URL")
	}

	// Strip markdown ```json ... ``` fences if user copied straight from a README.
	if strings.HasPrefix(text, "```") {
		lines := strings.Split(text, "\n")
		if len(lines) >= 2 {
			lines = lines[1:]
			if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "```" {
				lines = lines[:len(lines)-1]
			}
			text = strings.TrimSpace(strings.Join(lines, "\n"))
		}
	}

	// 1. JSON mode
	if strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") {
		servers, err := parseMCPJSON(text, preferredName)
		if err != nil {
			return MCPParseResult{}, err
		}
		return MCPParseResult{Format: "json", Servers: servers}, nil
	}

	// 2. Direct HTTP/HTTPS URL
	if strings.HasPrefix(text, "http://") || strings.HasPrefix(text, "https://") {
		u, err := url.Parse(text)
		if err != nil || u.Host == "" {
			return MCPParseResult{}, fmt.Errorf("无效的远程 MCP URL: %s", text)
		}
		name := sanitizeExtName(preferredName)
		if name == "" {
			hostPart := strings.Split(u.Hostname(), ".")[0]
			if hostPart == "mcp" || hostPart == "api" || hostPart == "www" {
				parts := strings.Split(u.Hostname(), ".")
				if len(parts) >= 2 {
					hostPart = parts[1]
				}
			}
			name = sanitizeExtName(hostPart)
			if name == "" {
				name = "remote-mcp"
			}
		}
		return MCPParseResult{
			Format: "url",
			Servers: []MCPServerItem{{
				Name:      name,
				Transport: "http",
				URL:       text,
				Enabled:   true,
			}},
		}, nil
	}

	// 3. Command line or bare package name
	tokens := splitShellWords(text)
	if len(tokens) == 0 {
		return MCPParseResult{}, fmt.Errorf("无法解析输入内容")
	}
	if len(tokens) == 1 && !strings.HasPrefix(tokens[0], "/") && !strings.HasPrefix(tokens[0], ".") {
		// Bare npm package name like `@upstash/context7-mcp` or `mcp-server-fetch`
		pkg := tokens[0]
		name := sanitizeExtName(preferredName)
		if name == "" {
			name = deriveMCPNameFromPackage(pkg)
		}
		return MCPParseResult{
			Format: "package",
			Servers: []MCPServerItem{{
				Name:      name,
				Transport: "stdio",
				Command:   "npx",
				Args:      []string{"-y", pkg},
				Enabled:   true,
			}},
		}, nil
	}

	// Shell command like `npx -y @modelcontextprotocol/server-filesystem /tmp` or `uvx mcp-server-git`
	cmd := tokens[0]
	args := tokens[1:]
	name := sanitizeExtName(preferredName)
	if name == "" {
		name = deriveMCPNameFromCommand(cmd, args)
	}
	return MCPParseResult{
		Format: "command",
		Servers: []MCPServerItem{{
			Name:      name,
			Transport: "stdio",
			Command:   cmd,
			Args:      args,
			Enabled:   true,
		}},
	}, nil
}

func parseMCPJSON(text, preferredName string) ([]MCPServerItem, error) {
	var rawMap map[string]any
	if err := json.Unmarshal([]byte(text), &rawMap); err != nil {
		return nil, fmt.Errorf("JSON 格式有误: %w", err)
	}

	// Check wrapper keys: mcpServers / mcp_servers / servers
	for _, key := range []string{"mcpServers", "mcp_servers", "servers"} {
		if sub, ok := rawMap[key].(map[string]any); ok {
			return parseMCPServerMap(sub)
		}
	}

	// Check if rawMap itself is a single server definition (has command or url/httpUrl/serverUrl)
	if isSingleMCPDef(rawMap) {
		name := sanitizeExtName(preferredName)
		if n, _ := rawMap["name"].(string); name == "" && n != "" {
			name = sanitizeExtName(n)
		}
		if name == "" {
			name = "custom-mcp"
		}
		item, err := decodeMCPServerObj(name, rawMap)
		if err != nil {
			return nil, err
		}
		return []MCPServerItem{item}, nil
	}

	// Otherwise treat top-level keys as server names: { "context7": { "command": "npx", ... } }
	return parseMCPServerMap(rawMap)
}

func parseMCPServerMap(m map[string]any) ([]MCPServerItem, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var out []MCPServerItem
	for _, k := range keys {
		sub, ok := m[k].(map[string]any)
		if !ok {
			continue
		}
		name := sanitizeExtName(k)
		if name == "" {
			continue
		}
		item, err := decodeMCPServerObj(name, sub)
		if err != nil {
			return nil, fmt.Errorf("服务 %q 配置无效: %w", k, err)
		}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("未在 JSON 中识别出有效的 MCP 服务（需包含 command 或 url 字段）")
	}
	return out, nil
}

func isSingleMCPDef(m map[string]any) bool {
	for _, k := range []string{"command", "url", "httpUrl", "serverUrl", "sseUrl"} {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

func decodeMCPServerObj(name string, obj map[string]any) (MCPServerItem, error) {
	item := MCPServerItem{
		Name:    name,
		Enabled: true,
	}
	if disabled, ok := obj["disabled"].(bool); ok && disabled {
		item.Enabled = false
	}
	if enabled, ok := obj["enabled"].(bool); ok {
		item.Enabled = enabled
	}

	// URL-based HTTP/SSE transport
	for _, k := range []string{"url", "httpUrl", "serverUrl", "sseUrl"} {
		if u, ok := obj[k].(string); ok && strings.TrimSpace(u) != "" {
			item.URL = strings.TrimSpace(u)
			item.Transport = "http"
			break
		}
	}

	if cmd, ok := obj["command"].(string); ok && strings.TrimSpace(cmd) != "" {
		item.Command = strings.TrimSpace(cmd)
		if item.Transport == "" {
			item.Transport = "stdio"
		}
	}
	if rawArgs, ok := obj["args"].([]any); ok {
		for _, a := range rawArgs {
			if s, ok := a.(string); ok {
				item.Args = append(item.Args, s)
			}
		}
	}
	if rawEnv, ok := obj["env"].(map[string]any); ok && len(rawEnv) > 0 {
		item.Env = make(map[string]string, len(rawEnv))
		for k, v := range rawEnv {
			item.Env[k] = fmt.Sprint(v)
		}
	}

	if item.Transport == "http" && item.URL == "" {
		return item, fmt.Errorf("HTTP MCP 缺少 url")
	}
	if item.Transport == "stdio" && item.Command == "" {
		return item, fmt.Errorf("STDIO MCP 缺少 command")
	}
	if item.Transport == "" {
		return item, fmt.Errorf("需提供 command 或 url")
	}
	return item, nil
}

// ImportMCPServers batch-installs parsed MCP servers into Axon and syncs them to all selected engine targets.
func (e *ExtensionManager) ImportMCPServers(servers []MCPServerItem, targetKeys []string) (MCPImportResult, error) {
	if len(servers) == 0 {
		return MCPImportResult{}, fmt.Errorf("至少需要导入 1 个 MCP 服务")
	}
	targetsMap := make(map[string]bool)
	if len(targetKeys) == 0 {
		targetKeys = []string{"codex", "claude", "gemini", "agy"}
	}
	for _, k := range targetKeys {
		targetsMap[k] = true
	}

	imported := make([]string, 0, len(servers))
	var lastOverview MCPOverview
	for _, srv := range servers {
		srv.Name = sanitizeExtName(srv.Name)
		if srv.Name == "" {
			return MCPImportResult{}, fmt.Errorf("存在无效的 MCP 服务名称")
		}
		if len(srv.Targets) == 0 {
			srv.Targets = make(map[string]bool, len(targetsMap))
			for k, v := range targetsMap {
				srv.Targets[k] = v
			}
		}
		ov, err := e.UpsertMCPServer(srv)
		if err != nil {
			return MCPImportResult{}, fmt.Errorf("导入 %s 失败: %w", srv.Name, err)
		}
		lastOverview = ov
		imported = append(imported, srv.Name)
	}
	return MCPImportResult{
		Imported: imported,
		Overview: lastOverview,
	}, nil
}

func deriveMCPNameFromPackage(pkg string) string {
	// Strip version suffix like `@upstash/context7-mcp@latest`
	p := pkg
	if idx := strings.LastIndex(p, "@"); idx > 0 {
		p = p[:idx]
	}
	if slash := strings.LastIndex(p, "/"); slash >= 0 {
		p = p[slash+1:]
	}
	p = strings.TrimPrefix(p, "mcp-server-")
	p = strings.TrimPrefix(p, "server-")
	p = strings.TrimSuffix(p, "-mcp")
	if s := sanitizeExtName(p); s != "" {
		return s
	}
	return "mcp-server"
}

func deriveMCPNameFromCommand(cmd string, args []string) string {
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		if strings.HasPrefix(a, "@") || strings.Contains(a, "mcp") || strings.Contains(a, "server") {
			return deriveMCPNameFromPackage(a)
		}
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return deriveMCPNameFromPackage(args[0])
	}
	if s := sanitizeExtName(filepath.Base(cmd)); s != "" {
		return s
	}
	return "custom-mcp"
}

func splitShellWords(input string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	for _, ch := range input {
		if quote != 0 {
			if ch == quote {
				quote = 0
			} else {
				cur.WriteRune(ch)
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteRune(ch)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}
