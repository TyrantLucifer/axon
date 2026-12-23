package onecontext

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

var validExtNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

type SkillTargetInfo struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Dir   string `json:"dir"`
	Count int    `json:"count"`
}

type SkillItem struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	SourceTarget string          `json:"source_target"`
	SourcePath   string          `json:"source_path"`
	Managed      bool            `json:"managed"`
	Targets      map[string]bool `json:"targets"`
}

type SkillDetail struct {
	SkillItem
	Content string `json:"content"`
}

type SkillsOverview struct {
	Targets []SkillTargetInfo `json:"targets"`
	Skills  []SkillItem       `json:"skills"`
}

type MCPTargetInfo struct {
	Key        string `json:"key"`
	Label      string `json:"label"`
	ConfigPath string `json:"config_path"`
	Count      int    `json:"count"`
}

type MCPServerItem struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport"` // "stdio" | "http"
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	URL       string            `json:"url,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Enabled   bool              `json:"enabled"`
	Managed   bool              `json:"managed"`
	Targets   map[string]bool   `json:"targets"`
}

type MCPOverview struct {
	Targets          []MCPTargetInfo `json:"targets"`
	Servers          []MCPServerItem `json:"servers"`
	OneContextBinary string          `json:"onecontext_binary"`
}

// ExtensionManager manages Skills and MCP Servers across Axon and all cloud CLI engines
// (Codex, Claude, Pi, Antigravity/Gemini, and shared ~/.agents/skills).
type ExtensionManager struct {
	mu      sync.Mutex
	homeDir string
	dataDir string
}

func NewExtensionManager(homeDir, dataDir string) *ExtensionManager {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	if dataDir == "" {
		dataDir = filepath.Join(homeDir, ".axon")
	}
	return &ExtensionManager{
		homeDir: homeDir,
		dataDir: dataDir,
	}
}

func (e *ExtensionManager) skillTargets() []SkillTargetInfo {
	return []SkillTargetInfo{
		{Key: "axon", Label: "Axon 统一库", Dir: filepath.Join(e.dataDir, "skills")},
		{Key: "agents", Label: "Agents 共享", Dir: filepath.Join(e.homeDir, ".agents", "skills")},
		{Key: "codex", Label: "Codex", Dir: filepath.Join(e.homeDir, ".codex", "skills")},
		{Key: "claude", Label: "Claude", Dir: filepath.Join(e.homeDir, ".claude", "skills")},
		{Key: "pi", Label: "Pi", Dir: filepath.Join(e.homeDir, ".pi", "agent", "skills")},
		{Key: "gemini", Label: "Gemini CLI", Dir: filepath.Join(e.homeDir, ".gemini", "skills")},
		{Key: "agy", Label: "Antigravity", Dir: filepath.Join(e.homeDir, ".gemini", "config", "skills")},
	}
}

func (e *ExtensionManager) mcpTargets() []MCPTargetInfo {
	return []MCPTargetInfo{
		{Key: "codex", Label: "Codex", ConfigPath: filepath.Join(e.homeDir, ".codex", "config.toml")},
		{Key: "claude", Label: "Claude", ConfigPath: filepath.Join(e.homeDir, ".claude.json")},
		{Key: "gemini", Label: "Gemini CLI", ConfigPath: filepath.Join(e.homeDir, ".gemini", "settings.json")},
		{Key: "agy", Label: "Antigravity", ConfigPath: filepath.Join(e.homeDir, ".gemini", "config", "mcp_config.json")},
		{Key: "pi", Label: "Pi", ConfigPath: filepath.Join(e.homeDir, ".pi", "agent", "mcp.json")},
		{Key: "dsh", Label: "DeepSeek", ConfigPath: filepath.Join(e.homeDir, ".dsh", "mcp.json")},
	}
}

func (e *ExtensionManager) skillTargetDir(key string) (string, bool) {
	for _, t := range e.skillTargets() {
		if t.Key == key {
			return t.Dir, true
		}
	}
	return "", false
}

// ListSkills scans all skill directories and returns a deduplicated unified skill matrix.
func (e *ExtensionManager) ListSkills() (SkillsOverview, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	targets := e.skillTargets()
	byName := make(map[string]*SkillItem)

	for i := range targets {
		t := &targets[i]
		entries, err := os.ReadDir(t.Dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			name := ent.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			fullPath := filepath.Join(t.Dir, name)
			info, err := os.Stat(fullPath) // follows symlinks
			if err != nil || !info.IsDir() {
				continue
			}
			t.Count++

			item, exists := byName[name]
			if !exists {
				desc := readSkillDescription(filepath.Join(fullPath, "SKILL.md"))
				item = &SkillItem{
					Name:         name,
					Description:  desc,
					SourceTarget: t.Key,
					SourcePath:   fullPath,
					Managed:      t.Key == "axon",
					Targets:      map[string]bool{},
				}
				byName[name] = item
			} else {
				if t.Key == "axon" {
					item.Managed = true
					item.SourceTarget = "axon"
					item.SourcePath = fullPath
				}
				if item.Description == "" {
					item.Description = readSkillDescription(filepath.Join(fullPath, "SKILL.md"))
				}
			}
			item.Targets[t.Key] = true
		}
	}

	skills := make([]SkillItem, 0, len(byName))
	for _, item := range byName {
		skills = append(skills, *item)
	}
	sort.Slice(skills, func(i, j int) bool {
		if skills[i].Managed != skills[j].Managed {
			return skills[i].Managed
		}
		return strings.ToLower(skills[i].Name) < strings.ToLower(skills[j].Name)
	})

	return SkillsOverview{
		Targets: targets,
		Skills:  skills,
	}, nil
}

func (e *ExtensionManager) GetSkill(name string) (SkillDetail, error) {
	if !validExtNameRe.MatchString(name) {
		return SkillDetail{}, fmt.Errorf("invalid skill name %q", name)
	}
	ov, err := e.ListSkills()
	if err != nil {
		return SkillDetail{}, err
	}
	for _, item := range ov.Skills {
		if item.Name == name {
			raw, _ := os.ReadFile(filepath.Join(item.SourcePath, "SKILL.md"))
			return SkillDetail{
				SkillItem: item,
				Content:   string(raw),
			}, nil
		}
	}
	return SkillDetail{}, fmt.Errorf("skill %q not found", name)
}

// SaveSkill writes `<dataDir>/skills/<name>/SKILL.md` and optionally mounts symlinks into target engines.
func (e *ExtensionManager) SaveSkill(name, description, content string, targets []string) (SkillDetail, error) {
	name = strings.TrimSpace(name)
	if !validExtNameRe.MatchString(name) {
		return SkillDetail{}, fmt.Errorf("技能名称仅支持字母、数字、点、短横线和下划线（如 my-skill）")
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return SkillDetail{}, fmt.Errorf("SKILL.md 内容不能为空")
	}
	if !strings.HasPrefix(content, "---") {
		desc := strings.TrimSpace(description)
		if desc == "" {
			desc = "Axon managed skill: " + name
		}
		content = fmt.Sprintf("---\nname: %s\ndescription: %q\n---\n\n%s\n", name, desc, content)
	} else {
		content += "\n"
	}

	e.mu.Lock()
	srcDir := filepath.Join(e.dataDir, "skills", name)
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		e.mu.Unlock()
		return SkillDetail{}, err
	}
	if err := os.WriteFile(filepath.Join(srcDir, "SKILL.md"), []byte(content), 0o644); err != nil {
		e.mu.Unlock()
		return SkillDetail{}, err
	}
	for _, tk := range targets {
		if tk == "axon" {
			continue
		}
		if dir, ok := e.skillTargetDir(tk); ok {
			_ = linkSkillLocked(srcDir, dir, name)
		}
	}
	e.mu.Unlock()

	return e.GetSkill(name)
}

// ToggleSkillTarget mounts (symlinks) or unmounts a skill in a target engine directory.
func (e *ExtensionManager) ToggleSkillTarget(name, targetKey string, enabled bool) (SkillsOverview, error) {
	if !validExtNameRe.MatchString(name) {
		return SkillsOverview{}, fmt.Errorf("invalid skill name %q", name)
	}
	targetDir, ok := e.skillTargetDir(targetKey)
	if !ok {
		return SkillsOverview{}, fmt.Errorf("unknown target %q", targetKey)
	}

	ov, err := e.ListSkills()
	if err != nil {
		return SkillsOverview{}, err
	}
	var srcPath string
	for _, s := range ov.Skills {
		if s.Name == name {
			srcPath = s.SourcePath
			break
		}
	}

	e.mu.Lock()
	dst := filepath.Join(targetDir, name)
	if enabled {
		if srcPath == "" {
			e.mu.Unlock()
			return SkillsOverview{}, fmt.Errorf("skill %q not found", name)
		}
		// Resolve real target so we don't chain symlinks unnecessarily.
		if realSrc, err := filepath.EvalSymlinks(srcPath); err == nil && realSrc != "" {
			srcPath = realSrc
		}
		if err := linkSkillLocked(srcPath, targetDir, name); err != nil {
			e.mu.Unlock()
			return SkillsOverview{}, err
		}
	} else {
		if info, err := os.Lstat(dst); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				_ = os.Remove(dst)
			} else if targetKey == "axon" {
				_ = os.RemoveAll(dst)
			} else {
				e.mu.Unlock()
				return SkillsOverview{}, fmt.Errorf("%s 中的 %q 是原生目录而非软链，为避免误删原生技能请手动处理", targetKey, name)
			}
		}
	}
	e.mu.Unlock()

	return e.ListSkills()
}

func (e *ExtensionManager) DeleteSkill(name string) (SkillsOverview, error) {
	if !validExtNameRe.MatchString(name) {
		return SkillsOverview{}, fmt.Errorf("invalid skill name %q", name)
	}
	e.mu.Lock()
	managedPath := filepath.Join(e.dataDir, "skills", name)
	if _, err := os.Stat(managedPath); err != nil {
		e.mu.Unlock()
		return SkillsOverview{}, fmt.Errorf("仅支持删除由 Axon 统一库（~/.axon/skills）托管的技能")
	}
	for _, t := range e.skillTargets() {
		if t.Key == "axon" {
			continue
		}
		dst := filepath.Join(t.Dir, name)
		if info, err := os.Lstat(dst); err == nil && info.Mode()&os.ModeSymlink != 0 {
			if target, err := os.Readlink(dst); err == nil && filepath.Clean(target) == filepath.Clean(managedPath) {
				_ = os.Remove(dst)
			}
		}
	}
	_ = os.RemoveAll(managedPath)
	e.mu.Unlock()
	return e.ListSkills()
}

// SyncAllSkills symlinks all skills from `~/.axon/skills` and `~/.agents/skills` into the selected engine targets.
func (e *ExtensionManager) SyncAllSkills(targetKeys []string) ([]SyncResult, error) {
	if len(targetKeys) == 0 {
		targetKeys = []string{"codex", "claude", "pi", "agy"}
	}
	var targetDirs []string
	for _, k := range targetKeys {
		if k == "axon" {
			continue
		}
		if dir, ok := e.skillTargetDir(k); ok {
			targetDirs = append(targetDirs, dir)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	var allResults []SyncResult
	sources := []string{
		filepath.Join(e.dataDir, "skills"),
		filepath.Join(e.homeDir, ".agents", "skills"),
	}
	for _, src := range sources {
		if info, err := os.Stat(src); err != nil || !info.IsDir() {
			continue
		}
		res, err := SyncSkills(src, targetDirs)
		if err != nil {
			return allResults, err
		}
		allResults = append(allResults, res...)
	}
	return allResults, nil
}

func linkSkillLocked(srcDir, targetDir, name string) error {
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return err
	}
	dst := filepath.Join(targetDir, name)
	if filepath.Clean(dst) == filepath.Clean(srcDir) {
		return nil
	}
	if info, err := os.Lstat(dst); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			_ = os.Remove(dst)
		} else {
			// Preserve existing non-symlink directory
			return nil
		}
	}
	return os.Symlink(srcDir, dst)
}

func readSkillDescription(skillMDPath string) string {
	f, err := os.Open(skillMDPath)
	if err != nil {
		return ""
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16*1024), 256*1024)
	inFrontmatter := false
	lineNo := 0
	var fallback string
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if lineNo == 1 && line == "---" {
			inFrontmatter = true
			continue
		}
		if inFrontmatter {
			if line == "---" {
				inFrontmatter = false
				continue
			}
			if strings.HasPrefix(line, "description:") {
				val := strings.TrimSpace(strings.TrimPrefix(line, "description:"))
				val = strings.Trim(val, `"'`)
				if val != "" && val != "|" && val != ">" {
					return val
				}
			}
			continue
		}
		if fallback == "" && line != "" && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "---") {
			fallback = line
		}
		if lineNo > 60 {
			break
		}
	}
	return fallback
}

// =========================================================================
// MCP Servers Registry + Multi-Engine Config Sync (Codex TOML, Claude/Agy JSON)
// =========================================================================

type managedMCPStore struct {
	Servers map[string]MCPServerItem `json:"servers"`
}

func (e *ExtensionManager) mcpStorePath() string {
	return filepath.Join(e.dataDir, "mcp_servers.json")
}

func (e *ExtensionManager) resolveAxonBinary() string {
	localBin := filepath.Join(e.homeDir, ".local", "bin", "axon")
	if _, err := os.Stat(localBin); err == nil {
		return localBin
	}
	if exe, err := os.Executable(); err == nil {
		sib := filepath.Join(filepath.Dir(exe), "axon")
		if _, err := os.Stat(sib); err == nil {
			return sib
		}
	}
	return "axon"
}

func (e *ExtensionManager) ListMCPServers() (MCPOverview, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	targets := e.mcpTargets()
	byName := make(map[string]*MCPServerItem)

	// 1. Load Axon managed registry first
	managed := e.loadManagedMCPLocked()
	for name, srv := range managed.Servers {
		cp := srv
		cp.Name = name
		cp.Managed = true
		cp.Targets = map[string]bool{}
		byName[name] = &cp
	}

	mergeEngineMap := func(targetIdx int, targetKey string, found map[string]MCPServerItem) {
		targets[targetIdx].Count = len(found)
		for name, srv := range found {
			item, ok := byName[name]
			if !ok {
				cp := srv
				cp.Name = name
				cp.Enabled = true
				cp.Targets = map[string]bool{}
				byName[name] = &cp
				item = &cp
			} else {
				if item.Command == "" && srv.Command != "" {
					item.Command = srv.Command
				}
				if len(item.Args) == 0 && len(srv.Args) > 0 {
					item.Args = srv.Args
				}
				if item.URL == "" && srv.URL != "" {
					item.URL = srv.URL
				}
				if item.Transport == "" {
					item.Transport = srv.Transport
				}
			}
			item.Targets[targetKey] = true
		}
	}

	// 2. Discover real Codex / Claude / Agy / Pi / DSH MCP configs
	for idx, target := range targets {
		if target.Key == "codex" {
			mergeEngineMap(idx, target.Key, readCodexMCPServers(target.ConfigPath))
		} else {
			mergeEngineMap(idx, target.Key, readJSONMCPServers(target.ConfigPath))
		}
	}

	servers := make([]MCPServerItem, 0, len(byName))
	for _, s := range byName {
		if s.Transport == "" {
			if s.URL != "" {
				s.Transport = "http"
			} else {
				s.Transport = "stdio"
			}
		}
		servers = append(servers, *s)
	}
	sort.Slice(servers, func(i, j int) bool {
		return strings.ToLower(servers[i].Name) < strings.ToLower(servers[j].Name)
	})

	return MCPOverview{
		Targets:          targets,
		Servers:          servers,
		OneContextBinary: e.resolveAxonBinary(),
	}, nil
}

func (e *ExtensionManager) UpsertMCPServer(item MCPServerItem) (MCPOverview, error) {
	item.Name = strings.TrimSpace(item.Name)
	if !validExtNameRe.MatchString(item.Name) {
		return MCPOverview{}, fmt.Errorf("MCP 名称仅支持字母、数字、点、短横线和下划线")
	}
	item.Command = strings.TrimSpace(item.Command)
	item.URL = strings.TrimSpace(item.URL)
	if item.Transport == "" {
		if item.URL != "" {
			item.Transport = "http"
		} else {
			item.Transport = "stdio"
		}
	}
	if item.Transport == "stdio" && item.Command == "" {
		return MCPOverview{}, fmt.Errorf("stdio 类型必须填写启动命令（command）")
	}
	if item.Transport == "http" && item.URL == "" {
		return MCPOverview{}, fmt.Errorf("http 类型必须填写服务端 URL")
	}
	if item.Targets == nil {
		item.Targets = map[string]bool{}
	}
	item.Managed = true

	e.mu.Lock()
	managed := e.loadManagedMCPLocked()
	managed.Servers[item.Name] = item
	if err := e.saveManagedMCPLocked(managed); err != nil {
		e.mu.Unlock()
		return MCPOverview{}, err
	}

	targets := e.mcpTargets()
	for _, target := range targets {
		if target.Key == "codex" {
			if item.Enabled && item.Targets[target.Key] {
				if err := upsertCodexMCPServer(target.ConfigPath, item); err != nil {
					e.mu.Unlock()
					return MCPOverview{}, fmt.Errorf("sync %s MCP: %w", target.Key, err)
				}
			} else {
				_ = removeCodexMCPServer(target.ConfigPath, item.Name)
			}
			continue
		}
		if item.Enabled && item.Targets[target.Key] {
			if err := upsertJSONMCPServer(target.ConfigPath, item); err != nil {
				e.mu.Unlock()
				return MCPOverview{}, fmt.Errorf("sync %s MCP: %w", target.Key, err)
			}
		} else {
			_ = removeJSONMCPServer(target.ConfigPath, item.Name)
		}
	}
	e.mu.Unlock()

	return e.ListMCPServers()
}

func (e *ExtensionManager) DeleteMCPServer(name string) (MCPOverview, error) {
	name = strings.TrimSpace(name)
	if !validExtNameRe.MatchString(name) {
		return MCPOverview{}, fmt.Errorf("invalid MCP server name %q", name)
	}
	e.mu.Lock()
	managed := e.loadManagedMCPLocked()
	delete(managed.Servers, name)
	_ = e.saveManagedMCPLocked(managed)

	targets := e.mcpTargets()
	for _, target := range targets {
		if target.Key == "codex" {
			_ = removeCodexMCPServer(target.ConfigPath, name)
		} else {
			_ = removeJSONMCPServer(target.ConfigPath, name)
		}
	}
	e.mu.Unlock()

	return e.ListMCPServers()
}

func (e *ExtensionManager) InstallOneContextMCP(targetKeys []string) (MCPOverview, error) {
	if len(targetKeys) == 0 {
		targetKeys = []string{"codex", "claude", "agy", "pi", "dsh"}
	}
	tMap := map[string]bool{}
	for _, k := range targetKeys {
		tMap[k] = true
	}
	return e.UpsertMCPServer(MCPServerItem{
		Name:      "axon-onecontext",
		Transport: "stdio",
		Command:   e.resolveAxonBinary(),
		Args:      []string{"mcp-serve", "--data-dir", e.dataDir},
		Enabled:   true,
		Managed:   true,
		Targets:   tMap,
	})
}

func (e *ExtensionManager) loadManagedMCPLocked() managedMCPStore {
	st := managedMCPStore{Servers: map[string]MCPServerItem{}}
	raw, err := os.ReadFile(e.mcpStorePath())
	if err != nil {
		return st
	}
	_ = json.Unmarshal(raw, &st)
	if st.Servers == nil {
		st.Servers = map[string]MCPServerItem{}
	}
	return st
}

func (e *ExtensionManager) saveManagedMCPLocked(st managedMCPStore) error {
	p := e.mcpStorePath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// --- JSON MCP helpers (~/.claude.json, ~/.gemini/config/mcp_config.json) ---

func readJSONMCPServers(path string) map[string]MCPServerItem {
	out := map[string]MCPServerItem{}
	raw, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return out
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return out
	}
	rawServers, ok := doc["mcpServers"].(map[string]any)
	if !ok {
		return out
	}
	for name, val := range rawServers {
		m, ok := val.(map[string]any)
		if !ok {
			continue
		}
		item := MCPServerItem{Name: name, Enabled: true}
		if cmd, ok := m["command"].(string); ok {
			item.Command = cmd
			item.Transport = "stdio"
		}
		if u, ok := m["url"].(string); ok && u != "" {
			item.URL = u
			item.Transport = "http"
		} else if u, ok := m["serverUrl"].(string); ok && u != "" {
			item.URL = u
			item.Transport = "http"
		}
		if args, ok := m["args"].([]any); ok {
			for _, a := range args {
				if s, ok := a.(string); ok {
					item.Args = append(item.Args, s)
				}
			}
		}
		if envMap, ok := m["env"].(map[string]any); ok && len(envMap) > 0 {
			item.Env = map[string]string{}
			for k, v := range envMap {
				if s, ok := v.(string); ok {
					item.Env[k] = s
				}
			}
		}
		out[name] = item
	}
	return out
}

func upsertJSONMCPServer(path string, item MCPServerItem) error {
	doc := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
	}
	servers, ok := doc["mcpServers"].(map[string]any)
	if !ok || servers == nil {
		servers = map[string]any{}
	}
	entry := map[string]any{}
	if item.Transport == "http" {
		entry["url"] = item.URL
	} else {
		entry["command"] = item.Command
		if len(item.Args) > 0 {
			entry["args"] = item.Args
		}
	}
	if len(item.Env) > 0 {
		entry["env"] = item.Env
	}
	servers[item.Name] = entry
	doc["mcpServers"] = servers

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	tmp := path + ".axon.tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func removeJSONMCPServer(path, name string) error {
	raw, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	servers, ok := doc["mcpServers"].(map[string]any)
	if !ok {
		return nil
	}
	if _, exists := servers[name]; !exists {
		return nil
	}
	delete(servers, name)
	doc["mcpServers"] = servers
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	tmp := path + ".axon.tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// --- Codex TOML MCP helpers (~/.codex/config.toml) ---

func parseCodexMCPHeader(line string) (name string, isEnv bool, ok bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "[mcp_servers.") || !strings.HasSuffix(trimmed, "]") {
		return "", false, false
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(trimmed, "[mcp_servers."), "]")
	inner = strings.TrimSpace(inner)
	if strings.HasSuffix(inner, ".env") {
		base := strings.TrimSuffix(inner, ".env")
		return strings.Trim(base, `"'`), true, true
	}
	return strings.Trim(inner, `"'`), false, true
}

func readCodexMCPServers(path string) map[string]MCPServerItem {
	out := map[string]MCPServerItem{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	var curName string
	var curIsEnv bool
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if name, isEnv, ok := parseCodexMCPHeader(line); ok {
				curName = name
				curIsEnv = isEnv
				if _, exists := out[name]; !exists {
					out[name] = MCPServerItem{Name: name, Enabled: true}
				}
			} else {
				curName = ""
				curIsEnv = false
			}
			continue
		}
		if curName == "" {
			continue
		}
		idx := strings.Index(line, "=")
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.TrimSpace(line[idx+1:])
		item := out[curName]
		if curIsEnv {
			if item.Env == nil {
				item.Env = map[string]string{}
			}
			item.Env[strings.Trim(k, `"'`)] = unquoteTomlScalar(v)
			out[curName] = item
			continue
		}
		switch k {
		case "command":
			item.Command = unquoteTomlScalar(v)
			item.Transport = "stdio"
		case "url":
			item.URL = unquoteTomlScalar(v)
			item.Transport = "http"
		case "args":
			var arr []string
			if json.Unmarshal([]byte(v), &arr) == nil {
				item.Args = arr
			}
		}
		out[curName] = item
	}
	return out
}

func formatCodexMCPBlock(item MCPServerItem) string {
	key := item.Name
	if strings.ContainsAny(key, ". ") {
		key = fmt.Sprintf("%q", key)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[mcp_servers.%s]\n", key)
	if item.Transport == "http" {
		fmt.Fprintf(&b, "url = %q\n", item.URL)
	} else {
		fmt.Fprintf(&b, "command = %q\n", item.Command)
		if len(item.Args) > 0 {
			encoded, _ := json.Marshal(item.Args)
			fmt.Fprintf(&b, "args = %s\n", string(encoded))
		}
	}
	if len(item.Env) > 0 {
		fmt.Fprintf(&b, "\n[mcp_servers.%s.env]\n", key)
		keys := make([]string, 0, len(item.Env))
		for k := range item.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s = %q\n", k, item.Env[k])
		}
	}
	return b.String()
}

func stripCodexMCPSection(content, targetName string) string {
	lines := strings.Split(content, "\n")
	var kept []string
	skipping := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			if name, _, ok := parseCodexMCPHeader(trimmed); ok && name == targetName {
				skipping = true
				continue
			}
			skipping = false
		}
		if !skipping {
			kept = append(kept, line)
		}
	}
	return strings.TrimRight(strings.Join(kept, "\n"), "\n")
}

func upsertCodexMCPServer(path string, item MCPServerItem) error {
	existing := ""
	if raw, err := os.ReadFile(path); err == nil {
		existing = string(raw)
	}
	cleaned := stripCodexMCPSection(existing, item.Name)
	var b strings.Builder
	if cleaned != "" {
		b.WriteString(cleaned)
		b.WriteString("\n\n")
	}
	b.WriteString(formatCodexMCPBlock(item))

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".axon.tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func removeCodexMCPServer(path, name string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	existing := string(raw)
	cleaned := stripCodexMCPSection(existing, name)
	if cleaned == strings.TrimRight(existing, "\n") {
		return nil
	}
	tmp := path + ".axon.tmp"
	if err := os.WriteFile(tmp, []byte(cleaned+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func unquoteTomlScalar(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		return v[1 : len(v)-1]
	}
	return v
}
