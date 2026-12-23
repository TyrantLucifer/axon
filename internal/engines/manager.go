package engines

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/worker"
	"github.com/TyrantLucifer/axon/internal/worker/cli"
)

// WorkerHost is the narrow runtime interface satisfied by *engine.Manager for live mounting/unmounting workers.
type WorkerHost interface {
	RegisterWorker(a worker.WorkerAdapter)
	UnregisterWorker(name string)
	HasWorker(name string) bool
	DefaultWorkerName() string
	SetDefaultWorker(name string, allowBackground bool)
	RunningSessionsForWorker(workerName string) int
}

type EngineSpec struct {
	Name            string
	Label           string
	Description     string
	Binary          string
	PackageName     string
	SourceType      string // "npm" or "self"
	AllowBackground bool
	VersionArgs     []string
	ConfigHints     []string
	BuildAdapter    func(binary string) worker.WorkerAdapter
}

type EngineInfo struct {
	Name              string `json:"name"`
	Label             string `json:"label"`
	Description       string `json:"description"`
	Binary            string `json:"binary"`
	Installed         bool   `json:"installed"`
	Managed           bool   `json:"managed"`
	Mounted           bool   `json:"mounted"`
	IsDefault         bool   `json:"is_default"`
	AllowBackground   bool   `json:"allow_background"`
	Configured        bool   `json:"configured"`
	BinaryPath        string `json:"binary_path,omitempty"`
	RealPath          string `json:"real_path,omitempty"`
	InstallSource     string `json:"install_source"`
	PackageName       string `json:"package_name,omitempty"`
	InstalledVersion  string `json:"installed_version,omitempty"`
	LatestVersion     string `json:"latest_version,omitempty"`
	UpdateAvailable   bool   `json:"update_available"`
	CanCheckRemote    bool   `json:"can_check_remote"`
	CanUpgrade        bool   `json:"can_upgrade"`
	CanInstall        bool   `json:"can_install"`
	UpgradeCommand    string `json:"upgrade_command,omitempty"`
	RunningSessions   int    `json:"running_sessions"`
	Upgrading         bool   `json:"upgrading"`
	ModelCount        int    `json:"model_count"`
	CheckError        string `json:"check_error,omitempty"`
	LastCheckedAt     string `json:"last_checked_at,omitempty"`
	LastUpgradeAt     string `json:"last_upgrade_at,omitempty"`
	LastUpgradeStatus string `json:"last_upgrade_status,omitempty"`
	LastUpgradeLog    string `json:"last_upgrade_log,omitempty"`
	PreviousVersion   string `json:"previous_version,omitempty"`
}

type EnginesOverview struct {
	Engines          []EngineInfo `json:"engines"`
	Registry         string       `json:"registry,omitempty"`
	NPMPath          string       `json:"npm_path,omitempty"`
	DefaultEngine    string       `json:"default_engine,omitempty"`
	InstalledCount   int          `json:"installed_count"`
	MountedCount     int          `json:"mounted_count"`
	UpdatesAvailable int          `json:"updates_available"`
	Scanning         bool         `json:"scanning"`
	LastScannedAt    string       `json:"last_scanned_at,omitempty"`
}

type UpgradeResult struct {
	Engine          string `json:"engine"`
	Action          string `json:"action"` // "upgrade" | "install" | "self_update"
	Status          string `json:"status"` // "upgraded" | "installed" | "up_to_date" | "failed"
	PreviousVersion string `json:"previous_version,omitempty"`
	CurrentVersion  string `json:"current_version,omitempty"`
	Command         string `json:"command"`
	Output          string `json:"output,omitempty"`
	Error           string `json:"error,omitempty"`
	DurationMs      int64  `json:"duration_ms"`
}

type persistedState struct {
	Disabled      map[string]bool `json:"disabled,omitempty"`
	DefaultEngine string          `json:"default_engine,omitempty"`
}

type cmdRunFunc func(ctx context.Context, env []string, name string, args ...string) ([]byte, error)
type lookPathFunc func(file string, searchPath string) (string, error)

type mountedAdapterEntry struct {
	binaryPath       string
	realPath         string
	installedVersion string
	adapter          worker.WorkerAdapter
}

// Manager discovers, hosts, monitors versions for, and upgrades local CLI agent engines.
type Manager struct {
	host    WorkerHost
	homeDir string
	dataDir string
	specs   []EngineSpec

	runCmd   cmdRunFunc
	lookPath lookPathFunc

	mu              sync.RWMutex
	disabled        map[string]bool
	defaultEngine   string
	items           map[string]*EngineInfo
	mountedAdapters map[string]mountedAdapterEntry
	upgrading       map[string]bool
	registry        string
	npmPath         string
	scanning        bool
	lastScannedAt   time.Time

	quotaMu       sync.Mutex
	quotaCache    map[string]cachedQuotaEntry
	quotaInFlight map[string]*quotaFlight
	quotaCacheTTL time.Duration
}

func DefaultSpecs() []EngineSpec {
	return []EngineSpec{
		{
			Name:            "claude",
			Label:           "Claude Code",
			Description:     "Anthropic official CLI coding agent",
			Binary:          "claude",
			PackageName:     "@anthropic-ai/claude-code",
			SourceType:      "npm",
			AllowBackground: false,
			VersionArgs:     []string{"--version"},
			ConfigHints:     []string{".claude", ".claude.json"},
			BuildAdapter: func(binary string) worker.WorkerAdapter {
				return cli.NewClaudeAdapter(binary)
			},
		},
		{
			Name:            "codex",
			Label:           "Codex",
			Description:     "OpenAI official CLI coding agent",
			Binary:          "codex",
			PackageName:     "@openai/codex",
			SourceType:      "npm",
			AllowBackground: false,
			VersionArgs:     []string{"--version"},
			ConfigHints:     []string{".codex/auth.json", ".codex/config.toml"},
			BuildAdapter: func(binary string) worker.WorkerAdapter {
				return cli.NewCodexAdapter(binary)
			},
		},
		{
			Name:            "pi",
			Label:           "Pi",
			Description:     "Multi-provider API-first coding agent (supports background tasks)",
			Binary:          "pi",
			PackageName:     "@earendil-works/pi-coding-agent",
			SourceType:      "npm",
			AllowBackground: true,
			VersionArgs:     []string{"--version"},
			ConfigHints:     []string{".pi/agent/settings.json", ".pi/agent/models.json"},
			BuildAdapter: func(binary string) worker.WorkerAdapter {
				return cli.NewPiAdapter(binary)
			},
		},
		{
			Name:            "gemini",
			Label:           "Gemini CLI",
			Description:     "Google official CLI coding agent (@google/gemini-cli)",
			Binary:          "gemini",
			PackageName:     "@google/gemini-cli",
			SourceType:      "npm",
			AllowBackground: false,
			VersionArgs:     []string{"--version"},
			ConfigHints:     []string{".gemini/settings.json", ".gemini"},
			BuildAdapter: func(binary string) worker.WorkerAdapter {
				return cli.NewGeminiAdapter(binary)
			},
		},
		{
			Name:            "agy",
			Label:           "Antigravity CLI",
			Description:     "Google Antigravity terminal agent (supports self-update)",
			Binary:          "agy",
			SourceType:      "self",
			AllowBackground: false,
			VersionArgs:     []string{"--version"},
			ConfigHints:     []string{".gemini/antigravity", ".gemini/antigravity-cli", ".gemini"},
			BuildAdapter: func(binary string) worker.WorkerAdapter {
				return cli.NewAgyAdapter(binary)
			},
		},
		{
			Name:            "deepseek",
			Label:           "DeepSeek Harness",
			Description:     "DeepSeek headless CLI coding agent (@deepseek-ai/dsh)",
			Binary:          "dsh",
			PackageName:     "@deepseek-ai/dsh",
			SourceType:      "npm",
			AllowBackground: true,
			VersionArgs:     []string{"--version"},
			ConfigHints:     []string{".dsh", ".config/dsh"},
			BuildAdapter: func(binary string) worker.WorkerAdapter {
				return cli.NewDSHAdapter(binary)
			},
		},
	}
}

func NewManager(host WorkerHost, homeDir, dataDir string) *Manager {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	m := &Manager{
		host:            host,
		homeDir:         homeDir,
		dataDir:         dataDir,
		specs:           DefaultSpecs(),
		runCmd:          defaultRunCmd,
		lookPath:        defaultLookPath,
		disabled:        make(map[string]bool),
		items:           make(map[string]*EngineInfo),
		mountedAdapters: make(map[string]mountedAdapterEntry),
		upgrading:       make(map[string]bool),
	}
	if host != nil {
		m.defaultEngine = host.DefaultWorkerName()
	}
	m.loadState()
	return m
}

func (m *Manager) statePath() string {
	if m.dataDir == "" {
		return ""
	}
	return filepath.Join(m.dataDir, "engines.json")
}

func (m *Manager) loadState() {
	p := m.statePath()
	if p == "" {
		return
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var st persistedState
	if err := json.Unmarshal(raw, &st); err != nil {
		return
	}
	for k, v := range st.Disabled {
		if v {
			m.disabled[k] = true
		}
	}
	if strings.TrimSpace(st.DefaultEngine) != "" && st.DefaultEngine != "mock" {
		m.defaultEngine = strings.TrimSpace(st.DefaultEngine)
	}
}

func (m *Manager) saveStateLocked() {
	p := m.statePath()
	if p == "" {
		return
	}
	st := persistedState{
		Disabled:      make(map[string]bool),
		DefaultEngine: m.defaultEngine,
	}
	for k, v := range m.disabled {
		if v {
			st.Disabled[k] = true
		}
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err == nil {
		_ = os.Rename(tmp, p)
	}
}

func (m *Manager) specByName(name string) (EngineSpec, bool) {
	for _, sp := range m.specs {
		if sp.Name == name {
			return sp, true
		}
	}
	return EngineSpec{}, false
}

// Scan probes all known engines locally, optionally checks upstream latest versions,
// and dynamically mounts/unmounts adapters on the WorkerHost.
func (m *Manager) Scan(ctx context.Context, checkRemote bool) EnginesOverview {
	m.mu.Lock()
	m.scanning = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.scanning = false
		m.lastScannedAt = time.Now().UTC()
		m.mu.Unlock()
	}()

	searchPath := m.augmentedPath()
	env := withPathEnv(os.Environ(), searchPath)

	npmPath, _ := m.lookPath("npm", searchPath)
	registry := m.getRegistryCached()
	if npmPath != "" && (registry == "" || checkRemote) {
		rCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		if out, err := m.runCmd(rCtx, env, npmPath, "config", "get", "registry"); err == nil {
			if reg := strings.TrimSpace(string(out)); reg != "" && reg != "undefined" {
				registry = strings.TrimRight(reg, "/")
			}
		}
		cancel()
	}

	m.mu.Lock()
	m.npmPath = npmPath
	if registry != "" {
		m.registry = registry
	}
	m.mu.Unlock()

	type probeRes struct {
		spec       EngineSpec
		info       *EngineInfo
		binaryPath string
	}
	results := make([]probeRes, len(m.specs))
	var wg sync.WaitGroup
	for i, sp := range m.specs {
		wg.Add(1)
		go func(idx int, spec EngineSpec) {
			defer wg.Done()
			info := m.probeSpec(ctx, spec, searchPath, env, npmPath, checkRemote)
			results[idx] = probeRes{spec: spec, info: info, binaryPath: info.BinaryPath}
		}(i, sp)
	}
	wg.Wait()

	m.mu.Lock()
	for _, r := range results {
		prev := m.items[r.spec.Name]
		if prev != nil {
			if !checkRemote && r.info.LatestVersion == "" && prev.LatestVersion != "" {
				r.info.LatestVersion = prev.LatestVersion
				r.info.LastCheckedAt = prev.LastCheckedAt
				r.info.UpdateAvailable = computeUpdateAvailable(r.info.Installed, r.info.InstalledVersion, r.info.LatestVersion)
			}
			r.info.LastUpgradeAt = prev.LastUpgradeAt
			r.info.LastUpgradeStatus = prev.LastUpgradeStatus
			r.info.LastUpgradeLog = prev.LastUpgradeLog
			r.info.PreviousVersion = prev.PreviousVersion
		}
		m.items[r.spec.Name] = r.info
	}
	m.syncWorkersLocked()
	m.mu.Unlock()

	return m.Overview()
}

func (m *Manager) probeSpec(ctx context.Context, sp EngineSpec, searchPath string, env []string, npmPath string, checkRemote bool) *EngineInfo {
	info := &EngineInfo{
		Name:            sp.Name,
		Label:           sp.Label,
		Description:     sp.Description,
		Binary:          sp.Binary,
		AllowBackground: sp.AllowBackground,
		InstallSource:   sp.SourceType,
		PackageName:     sp.PackageName,
		CanCheckRemote:  sp.SourceType == "npm" && sp.PackageName != "" && npmPath != "",
	}

	if sp.SourceType == "npm" && sp.PackageName != "" {
		info.UpgradeCommand = fmt.Sprintf("npm install -g %s@latest", sp.PackageName)
	} else if sp.SourceType == "self" {
		info.UpgradeCommand = sp.Binary + " update"
	}

	if binPath, err := m.lookPath(sp.Binary, searchPath); err == nil && binPath != "" {
		info.Installed = true
		info.BinaryPath = binPath
		if realPath, err := filepath.EvalSymlinks(binPath); err == nil {
			info.RealPath = realPath
		} else {
			info.RealPath = binPath
		}
		vArgs := sp.VersionArgs
		if len(vArgs) == 0 {
			vArgs = []string{"--version"}
		}
		vCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		out, vErr := m.runCmd(vCtx, env, binPath, vArgs...)
		cancel()
		if vErr == nil || len(out) > 0 {
			if ver := ExtractSemver(string(out)); ver != "" {
				info.InstalledVersion = ver
			}
		}
	}

	info.Configured = m.hasConfigHint(sp.ConfigHints)
	info.CanUpgrade = (sp.SourceType == "npm" && npmPath != "" && info.Installed) || (sp.SourceType == "self" && info.Installed)
	info.CanInstall = sp.SourceType == "npm" && npmPath != "" && !info.Installed

	if checkRemote && sp.SourceType == "npm" && sp.PackageName != "" && npmPath != "" {
		rCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		out, err := m.runCmd(rCtx, env, npmPath, "view", sp.PackageName, "version")
		cancel()
		now := time.Now().UTC().Format(time.RFC3339)
		info.LastCheckedAt = now
		if err != nil {
			info.CheckError = truncateOutput(stripANSI(strings.TrimSpace(string(out))), 180)
			if info.CheckError == "" {
				info.CheckError = err.Error()
			}
		} else {
			if latest := ExtractSemver(string(out)); latest != "" {
				info.LatestVersion = latest
				info.UpdateAvailable = computeUpdateAvailable(info.Installed, info.InstalledVersion, latest)
			}
		}
	}

	return info
}

func (m *Manager) syncWorkersLocked() {
	if m.host == nil {
		return
	}
	var mountedOrder []EngineSpec
	for _, sp := range m.specs {
		info := m.items[sp.Name]
		if info == nil {
			continue
		}
		managed := !m.disabled[sp.Name]
		info.Managed = managed
		shouldMount := info.Installed && managed && sp.BuildAdapter != nil
		if shouldMount {
			bin := info.BinaryPath
			if bin == "" {
				bin = sp.Binary
			}
			var adapter worker.WorkerAdapter
			if prev, ok := m.mountedAdapters[sp.Name]; ok &&
				prev.adapter != nil &&
				prev.binaryPath == bin &&
				prev.realPath == info.RealPath &&
				prev.installedVersion == info.InstalledVersion &&
				m.host.HasWorker(sp.Name) {
				// Preserve live adapter identity & shared persistent daemons across unchanged scans.
				adapter = prev.adapter
			} else {
				adapter = sp.BuildAdapter(bin)
				m.mountedAdapters[sp.Name] = mountedAdapterEntry{
					binaryPath:       bin,
					realPath:         info.RealPath,
					installedVersion: info.InstalledVersion,
					adapter:          adapter,
				}
				m.host.RegisterWorker(adapter)
			}
			info.Mounted = true
			if provider, ok := adapter.(worker.ModelCatalogProvider); ok {
				info.ModelCount = len(provider.ModelCatalog().Models)
			}
			mountedOrder = append(mountedOrder, sp)
		} else {
			delete(m.mountedAdapters, sp.Name)
			m.host.UnregisterWorker(sp.Name)
			info.Mounted = false
			info.ModelCount = 0
		}
	}

	// Ensure default engine points to an actually mounted engine whenever possible.
	chosen := m.defaultEngine
	chosenOK := false
	for _, sp := range mountedOrder {
		if sp.Name == chosen {
			chosenOK = true
			break
		}
	}
	if !chosenOK && len(mountedOrder) > 0 {
		chosen = mountedOrder[0].Name
		m.defaultEngine = chosen
	}
	if chosen != "" {
		allowBg := false
		if sp, ok := m.specByName(chosen); ok {
			allowBg = sp.AllowBackground
		}
		m.host.SetDefaultWorker(chosen, allowBg)
	}
	for _, sp := range m.specs {
		if info := m.items[sp.Name]; info != nil {
			info.IsDefault = info.Mounted && sp.Name == chosen
		}
	}
}

// Overview returns the latest cached snapshot of all known engines (fast, zero subprocesses).
func (m *Manager) Overview() EnginesOverview {
	m.mu.RLock()
	defer m.mu.RUnlock()

	ov := EnginesOverview{
		Engines:       make([]EngineInfo, 0, len(m.specs)),
		Registry:      m.registry,
		NPMPath:       m.npmPath,
		DefaultEngine: m.defaultEngine,
		Scanning:      m.scanning,
	}
	if !m.lastScannedAt.IsZero() {
		ov.LastScannedAt = m.lastScannedAt.Format(time.RFC3339)
	}

	for _, sp := range m.specs {
		var cp EngineInfo
		if cur, ok := m.items[sp.Name]; ok && cur != nil {
			cp = *cur
		} else {
			cp = EngineInfo{
				Name:            sp.Name,
				Label:           sp.Label,
				Description:     sp.Description,
				Binary:          sp.Binary,
				AllowBackground: sp.AllowBackground,
				InstallSource:   sp.SourceType,
				PackageName:     sp.PackageName,
				Managed:         !m.disabled[sp.Name],
			}
		}
		cp.Upgrading = m.upgrading[sp.Name]
		if m.host != nil {
			cp.RunningSessions = m.host.RunningSessionsForWorker(sp.Name)
			cp.Mounted = m.host.HasWorker(sp.Name)
			cp.IsDefault = cp.Mounted && sp.Name == m.defaultEngine
		}
		if cp.Installed {
			ov.InstalledCount++
		}
		if cp.Mounted {
			ov.MountedCount++
		}
		if cp.UpdateAvailable {
			ov.UpdatesAvailable++
		}
		ov.Engines = append(ov.Engines, cp)
	}
	return ov
}

// VersionSummary returns quick metadata for enriching /api/v1/workers.
func (m *Manager) VersionSummary(name string) (installedVer, latestVer string, updateAvail, isDefault bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if cur, ok := m.items[name]; ok && cur != nil {
		return cur.InstalledVersion, cur.LatestVersion, cur.UpdateAvailable, cur.Mounted && name == m.defaultEngine
	}
	return "", "", false, false
}

// ToggleManaged enables or pauses hosting of a specific engine without restarting axond.
func (m *Manager) ToggleManaged(name string, enabled bool) (EnginesOverview, error) {
	if _, ok := m.specByName(name); !ok {
		return EnginesOverview{}, fmt.Errorf("unknown engine %q", name)
	}
	m.mu.Lock()
	if !enabled {
		// Prevent disabling the last remaining mounted engine.
		otherMounted := 0
		for _, sp := range m.specs {
			if sp.Name == name {
				continue
			}
			if info := m.items[sp.Name]; info != nil && info.Installed && !m.disabled[sp.Name] {
				otherMounted++
			}
		}
		if otherMounted == 0 {
			m.mu.Unlock()
			return EnginesOverview{}, fmt.Errorf("至少保留一个已托管引擎，无法停用最后一个可用引擎")
		}
		m.disabled[name] = true
	} else {
		delete(m.disabled, name)
	}
	m.syncWorkersLocked()
	m.saveStateLocked()
	m.mu.Unlock()
	return m.Overview(), nil
}

// SetDefault switches the default interactive engine live and persists the preference.
func (m *Manager) SetDefault(name string) (EnginesOverview, error) {
	if _, ok := m.specByName(name); !ok {
		return EnginesOverview{}, fmt.Errorf("unknown engine %q", name)
	}
	m.mu.Lock()
	info := m.items[name]
	if info == nil || !info.Installed {
		m.mu.Unlock()
		return EnginesOverview{}, fmt.Errorf("引擎 %q 尚未安装，无法设为默认", name)
	}
	delete(m.disabled, name)
	m.defaultEngine = name
	m.syncWorkersLocked()
	m.saveStateLocked()
	m.mu.Unlock()
	return m.Overview(), nil
}

// Upgrade upgrades (or installs if absent) a single engine CLI and immediately re-scans & hot-mounts it.
func (m *Manager) Upgrade(ctx context.Context, name string) (UpgradeResult, EnginesOverview, error) {
	sp, ok := m.specByName(name)
	if !ok {
		return UpgradeResult{}, EnginesOverview{}, fmt.Errorf("unknown engine %q", name)
	}
	if m.host != nil {
		if running := m.host.RunningSessionsForWorker(name); running > 0 {
			return UpgradeResult{}, m.Overview(), fmt.Errorf("当前有 %d 个会话正在运行 %s，请等待完成或中断后再更新", running, sp.Label)
		}
	}

	m.mu.Lock()
	if m.upgrading[name] {
		m.mu.Unlock()
		return UpgradeResult{}, m.Overview(), fmt.Errorf("%s 正在更新中，请稍候", sp.Label)
	}
	m.upgrading[name] = true
	var prevVer string
	var wasInstalled bool
	if cur := m.items[name]; cur != nil {
		prevVer = cur.InstalledVersion
		wasInstalled = cur.Installed
	}
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.upgrading, name)
		m.mu.Unlock()
	}()

	searchPath := m.augmentedPath()
	env := withPathEnv(os.Environ(), searchPath)

	var (
		cmdBin  string
		cmdArgs []string
		cmdStr  string
		action  string
	)
	switch sp.SourceType {
	case "npm":
		npmPath, err := m.lookPath("npm", searchPath)
		if err != nil || npmPath == "" {
			return UpgradeResult{}, m.Overview(), fmt.Errorf("未找到 npm，无法安装或更新 %s", sp.Label)
		}
		cmdBin = npmPath
		cmdArgs = []string{"install", "-g", sp.PackageName + "@latest"}
		cmdStr = fmt.Sprintf("npm install -g %s@latest", sp.PackageName)
		if wasInstalled {
			action = "upgrade"
		} else {
			action = "install"
		}
	case "self":
		binPath, err := m.lookPath(sp.Binary, searchPath)
		if err != nil || binPath == "" {
			return UpgradeResult{}, m.Overview(), fmt.Errorf("未找到 %s 可执行文件，无法执行自更新", sp.Binary)
		}
		cmdBin = binPath
		cmdArgs = []string{"update"}
		cmdStr = sp.Binary + " update"
		action = "self_update"
	default:
		return UpgradeResult{}, m.Overview(), fmt.Errorf("引擎 %q 暂不支持自动更新", sp.Name)
	}

	started := time.Now()
	uCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	outBytes, runErr := m.runCmd(uCtx, env, cmdBin, cmdArgs...)
	cancel()

	cleanOut := truncateOutput(stripANSI(strings.TrimSpace(string(outBytes))), 12000)
	res := UpgradeResult{
		Engine:          sp.Name,
		Action:          action,
		PreviousVersion: prevVer,
		Command:         cmdStr,
		Output:          cleanOut,
		DurationMs:      time.Since(started).Milliseconds(),
	}

	// Re-probe the engine immediately after upgrade/install.
	npmPath, _ := m.lookPath("npm", searchPath)
	fresh := m.probeSpec(ctx, sp, searchPath, env, npmPath, sp.SourceType == "npm")
	res.CurrentVersion = fresh.InstalledVersion

	if runErr != nil {
		res.Status = "failed"
		res.Error = runErr.Error()
	} else if !wasInstalled && fresh.Installed {
		res.Status = "installed"
	} else if prevVer != "" && fresh.InstalledVersion != "" && CompareSemver(fresh.InstalledVersion, prevVer) > 0 {
		res.Status = "upgraded"
	} else if prevVer == "" && fresh.InstalledVersion != "" {
		res.Status = "upgraded"
	} else {
		res.Status = "up_to_date"
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	m.mu.Lock()
	if !wasInstalled && fresh.Installed {
		// Newly installed engine automatically joins managed pool.
		delete(m.disabled, sp.Name)
		m.saveStateLocked()
	}
	fresh.LastUpgradeAt = nowStr
	fresh.LastUpgradeStatus = res.Status
	fresh.LastUpgradeLog = cleanOut
	fresh.PreviousVersion = prevVer
	if res.Error != "" && fresh.LastUpgradeLog == "" {
		fresh.LastUpgradeLog = res.Error
	}
	m.items[sp.Name] = fresh
	m.syncWorkersLocked()
	m.mu.Unlock()

	if runErr != nil {
		return res, m.Overview(), fmt.Errorf("%s 更新失败: %w", sp.Label, runErr)
	}
	return res, m.Overview(), nil
}

// UpgradeAll upgrades every installed engine that currently reports UpdateAvailable == true.
func (m *Manager) UpgradeAll(ctx context.Context) ([]UpgradeResult, EnginesOverview) {
	ov := m.Overview()
	var targets []string
	for _, e := range ov.Engines {
		if e.Installed && e.UpdateAvailable {
			targets = append(targets, e.Name)
		}
	}
	results := make([]UpgradeResult, 0, len(targets))
	for _, name := range targets {
		res, _, err := m.Upgrade(ctx, name)
		if err != nil && res.Engine == "" {
			res = UpgradeResult{
				Engine: name,
				Action: "upgrade",
				Status: "failed",
				Error:  err.Error(),
			}
		}
		results = append(results, res)
	}
	return results, m.Overview()
}

// StartPeriodicCheck launches a background loop that checks upstream versions on startup and every interval.
func (m *Manager) StartPeriodicCheck(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Minute
	}
	go func() {
		// Immediate background remote check after startup so updates show up within seconds.
		m.Scan(ctx, true)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.Scan(ctx, true)
			}
		}
	}()
}

func (m *Manager) getRegistryCached() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.registry
}

func (m *Manager) hasConfigHint(relPaths []string) bool {
	if m.homeDir == "" {
		return false
	}
	for _, rel := range relPaths {
		if _, err := os.Stat(filepath.Join(m.homeDir, rel)); err == nil {
			return true
		}
	}
	return false
}

func (m *Manager) augmentedPath() string {
	seen := make(map[string]bool)
	var parts []string
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" || seen[dir] {
			return
		}
		seen[dir] = true
		parts = append(parts, dir)
	}

	if m.homeDir != "" {
		add(filepath.Join(m.homeDir, ".local", "bin"))
		add(filepath.Join(m.homeDir, ".bun", "bin"))
		// Include latest nvm node bin directory if present.
		nvmDir := filepath.Join(m.homeDir, ".nvm", "versions", "node")
		if entries, err := os.ReadDir(nvmDir); err == nil && len(entries) > 0 {
			var vers []string
			for _, e := range entries {
				if e.IsDir() {
					vers = append(vers, e.Name())
				}
			}
			sort.Slice(vers, func(i, j int) bool {
				return CompareSemver(vers[i], vers[j]) > 0
			})
			for _, v := range vers {
				add(filepath.Join(nvmDir, v, "bin"))
			}
		}
	}
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		add(p)
	}
	add("/usr/local/bin")
	add("/usr/bin")
	add("/bin")
	return strings.Join(parts, string(os.PathListSeparator))
}

func withPathEnv(base []string, pathVal string) []string {
	out := make([]string, 0, len(base)+1)
	replaced := false
	for _, kv := range base {
		if strings.HasPrefix(kv, "PATH=") {
			out = append(out, "PATH="+pathVal)
			replaced = true
		} else {
			out = append(out, kv)
		}
	}
	if !replaced {
		out = append(out, "PATH="+pathVal)
	}
	return out
}

func defaultRunCmd(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.Bytes(), err
}

func defaultLookPath(file string, searchPath string) (string, error) {
	if strings.ContainsRune(file, os.PathSeparator) {
		if st, err := os.Stat(file); err == nil && !st.IsDir() {
			return file, nil
		}
		return "", exec.ErrNotFound
	}
	for _, dir := range filepath.SplitList(searchPath) {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, file)
		st, err := os.Stat(cand)
		if err != nil || st.IsDir() {
			continue
		}
		if st.Mode()&0o111 != 0 {
			return cand, nil
		}
	}
	return "", exec.ErrNotFound
}

var (
	semverRe = regexp.MustCompile(`v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z][0-9A-Za-z.-]*)?)`)
	ansiRe   = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
)

// ExtractSemver extracts the first semantic version (including optional prerelease tag) from CLI output.
func ExtractSemver(raw string) string {
	m := semverRe.FindStringSubmatch(raw)
	if len(m) < 2 {
		return ""
	}
	return strings.TrimSpace(m[1])
}

func computeUpdateAvailable(installed bool, installedVer, latestVer string) bool {
	if !installed || installedVer == "" || latestVer == "" {
		return false
	}
	return CompareSemver(latestVer, installedVer) > 0
}

// CompareSemver compares two semver strings (with optional v prefix and prerelease suffix).
// Returns >0 if a > b, <0 if a < b, 0 if equal.
func CompareSemver(a, b string) int {
	aCore, aPre := splitSemver(a)
	bCore, bPre := splitSemver(b)
	for i := 0; i < 3; i++ {
		if aCore[i] != bCore[i] {
			if aCore[i] > bCore[i] {
				return 1
			}
			return -1
		}
	}
	if aPre == bPre {
		return 0
	}
	if aPre == "" {
		return 1 // stable > prerelease
	}
	if bPre == "" {
		return -1
	}
	ap := strings.Split(aPre, ".")
	bp := strings.Split(bPre, ".")
	n := len(ap)
	if len(bp) < n {
		n = len(bp)
	}
	for i := 0; i < n; i++ {
		if ap[i] == bp[i] {
			continue
		}
		ai, aErr := strconv.Atoi(ap[i])
		bi, bErr := strconv.Atoi(bp[i])
		if aErr == nil && bErr == nil {
			if ai > bi {
				return 1
			}
			return -1
		}
		if ap[i] > bp[i] {
			return 1
		}
		return -1
	}
	if len(ap) > len(bp) {
		return 1
	}
	return -1
}

func splitSemver(v string) ([3]int, string) {
	var core [3]int
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if idx := strings.IndexByte(v, '+'); idx >= 0 {
		v = v[:idx]
	}
	pre := ""
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		pre = v[idx+1:]
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	for i := 0; i < len(parts) && i < 3; i++ {
		core[i], _ = strconv.Atoi(parts[i])
	}
	return core, pre
}

func stripANSI(s string) string {
	return ansiRe.ReplaceAllString(s, "")
}

func truncateOutput(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return "...(truncated)\n" + s[len(s)-maxBytes:]
}
