package usage

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

type SummaryTotals struct {
	TotalTokens      int64   `json:"total_tokens"`
	UncachedInput    int64   `json:"uncached_input"`
	CacheRead        int64   `json:"cache_read"`
	CacheWrite       int64   `json:"cache_write"`
	OutputTokens     int64   `json:"output_tokens"`
	ReasoningTokens  int64   `json:"reasoning_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	CacheHitRate     float64 `json:"cache_hit_rate"`
	SessionCount     int     `json:"session_count"`
	TurnCount        int     `json:"turn_count"`
	ExternalSessions int     `json:"external_sessions"`
	AxonSessions     int     `json:"axon_sessions"`
}

type DailyPoint struct {
	Date         string  `json:"date"`
	TotalTokens  int64   `json:"total_tokens"`
	InputTokens  int64   `json:"input_tokens"`
	CacheRead    int64   `json:"cache_read"`
	OutputTokens int64   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	Turns        int     `json:"turns"`
}

type AdapterBreakdown struct {
	Adapter       string  `json:"adapter"`
	TotalTokens   int64   `json:"total_tokens"`
	UncachedInput int64   `json:"uncached_input"`
	CacheRead     int64   `json:"cache_read"`
	CacheWrite    int64   `json:"cache_write"`
	OutputTokens  int64   `json:"output_tokens"`
	CostUSD       float64 `json:"cost_usd"`
	CacheHitRate  float64 `json:"cache_hit_rate"`
	Sessions      int     `json:"sessions"`
	Turns         int     `json:"turns"`
}

type ModelBreakdown struct {
	Model        string  `json:"model"`
	Adapter      string  `json:"adapter"`
	TotalTokens  int64   `json:"total_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	CacheHitRate float64 `json:"cache_hit_rate"`
	Turns        int     `json:"turns"`
}

type ProjectBreakdown struct {
	ProjectID   string  `json:"project_id"`
	ProjectName string  `json:"project_name"`
	TotalTokens int64   `json:"total_tokens"`
	CostUSD     float64 `json:"cost_usd"`
	Sessions    int     `json:"sessions"`
	Turns       int     `json:"turns"`
}

type TopSessionItem struct {
	Key           string  `json:"key"`
	SessionID     string  `json:"session_id,omitempty"`
	ExternalKey   string  `json:"external_key,omitempty"`
	Title         string  `json:"title"`
	Adapter       string  `json:"adapter"`
	Model         string  `json:"model,omitempty"`
	ProjectName   string  `json:"project_name,omitempty"`
	TotalTokens   int64   `json:"total_tokens"`
	CostUSD       float64 `json:"cost_usd"`
	CacheHitRate  float64 `json:"cache_hit_rate"`
	ContextTokens int64   `json:"context_tokens,omitempty"`
	ContextWindow int64   `json:"context_window,omitempty"`
	Turns         int     `json:"turns"`
	LastAt        string  `json:"last_at"`
	Adopted       bool    `json:"adopted"`
}

type EngineSpeedStat struct {
	Adapter           string  `json:"adapter"`
	Model             string  `json:"model"`
	TrustTier         string  `json:"trust_tier"`
	TurnCount         int     `json:"turn_count"`
	AvgTPS            float64 `json:"avg_tps"`
	P50TTFTMs         int64   `json:"p50_ttft_ms"`
	P95TTFTMs         int64   `json:"p95_ttft_ms"`
	AvgDurationMs     int64   `json:"avg_duration_ms"`
	TotalOutputTokens int64   `json:"total_output_tokens"`
}

type UsageBucket struct {
	Key           string  `json:"key"`
	Label         string  `json:"label,omitempty"`
	TotalTokens   int64   `json:"total_tokens"`
	UncachedInput int64   `json:"uncached_input"`
	CacheRead     int64   `json:"cache_read"`
	CacheWrite    int64   `json:"cache_write"`
	OutputTokens  int64   `json:"output_tokens"`
	CostUSD       float64 `json:"cost_usd"`
	CacheHitRate  float64 `json:"cache_hit_rate"`
	Sessions      int     `json:"sessions"`
	Turns         int     `json:"turns"`
}

type GlobalOverview struct {
	Range            string             `json:"range"`
	Scope            string             `json:"scope"`
	Summary          SummaryTotals      `json:"summary"`
	Daily            []DailyPoint       `json:"daily"`
	ByAdapter        []AdapterBreakdown `json:"by_adapter"`
	ByModel          []ModelBreakdown   `json:"by_model"`
	ByProject        []ProjectBreakdown `json:"by_project"`
	ByTier           []UsageBucket      `json:"by_tier"`
	SpeedLeaderboard []EngineSpeedStat  `json:"speed_leaderboard"`
	TopSessions      []TopSessionItem   `json:"top_sessions"`
	Scanning         bool               `json:"scanning"`
	ScannedFiles     int                `json:"scanned_files"`
	LastScannedAt    string             `json:"last_scanned_at,omitempty"`
}

// CompactionInfo summarizes context compaction / checkpoint events recorded by the underlying agent.
type CompactionInfo struct {
	Count        int    `json:"count"`
	LastAt       string `json:"last_at,omitempty"`
	TokensBefore int64  `json:"tokens_before,omitempty"`
	TokensAfter  int64  `json:"tokens_after,omitempty"`
}

type SessionUsageView struct {
	SessionID      string             `json:"session_id"`
	Adapter        string             `json:"adapter"`
	Model          string             `json:"model,omitempty"`
	ContextTokens  int64              `json:"context_tokens"`
	ContextWindow  int64              `json:"context_window"`
	ContextPercent float64            `json:"context_percent"`
	Total          core.TokenUsage    `json:"total"`
	CacheHitRate   float64            `json:"cache_hit_rate"`
	Turns          int                `json:"turns"`
	AvgTPS         float64            `json:"avg_tps,omitempty"`
	AvgTTFTMs      int64              `json:"avg_ttft_ms,omitempty"`
	LastTPS        float64            `json:"last_tps,omitempty"`
	LastTTFTMs     int64              `json:"last_ttft_ms,omitempty"`
	Compaction     *CompactionInfo    `json:"compaction,omitempty"`
	ByAdapter      []AdapterBreakdown `json:"by_adapter,omitempty"`
}

type Service struct {
	store   *store.Store
	homeDir string
	dataDir string

	mu            sync.RWMutex
	scanning      bool
	scannedFiles  int
	lastScannedAt time.Time
}

func NewService(st *store.Store, homeDir, dataDir string) *Service {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	return &Service{
		store:   st,
		homeDir: homeDir,
		dataDir: dataDir,
	}
}

// StartPeriodicScan runs an initial incremental background scan on startup and repeats every interval.
func (s *Service) StartPeriodicScan(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	go func() {
		_, _ = s.ScanAll(ctx)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = s.ScanAll(ctx)
			}
		}
	}()
}

// ScanAll incrementally scans all external CLI session logs (Codex, Pi, Gemini, Claude, plus uploaded local logs)
// and backfills any pre-existing Axon events.jsonl usage records.
func (s *Service) ScanAll(ctx context.Context) (int, error) {
	s.mu.Lock()
	if s.scanning {
		s.mu.Unlock()
		return 0, nil
	}
	s.scanning = true
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		s.scanning = false
		s.lastScannedAt = time.Now().UTC()
		s.mu.Unlock()
	}()

	states, err := s.store.GetUsageScanStates(ctx)
	if err != nil {
		return 0, err
	}

	type scanJob struct {
		adapter string
		extID   string
		path    string
		modNs   int64
		size    int64
	}
	var jobs []scanJob
	seenExt := make(map[string]scanJob)

	addJob := func(adapter, extID, path string, info os.FileInfo) {
		if extID == "" || info == nil || info.IsDir() || info.Size() == 0 {
			return
		}
		key := adapter + ":" + extID
		job := scanJob{
			adapter: adapter,
			extID:   extID,
			path:    path,
			modNs:   info.ModTime().UnixNano(),
			size:    info.Size(),
		}
		if prev, ok := seenExt[key]; ok {
			// For agy, prefer compact transcript.jsonl over huge transcript_full.jsonl (same token metadata, 50x faster).
			if adapter == "agy" && strings.HasSuffix(prev.path, "transcript.jsonl") && strings.Contains(path, "transcript_full.jsonl") {
				return
			}
			if adapter == "agy" && strings.Contains(prev.path, "transcript_full.jsonl") && strings.HasSuffix(path, "transcript.jsonl") {
				seenExt[key] = job
				return
			}
			if job.modNs > prev.modNs {
				seenExt[key] = job
			}
			return
		}
		seenExt[key] = job
	}

	walkLogs := func(root, adapter string) {
		if root == "" {
			return
		}
		if _, err := os.Stat(root); err != nil {
			return
		}
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d == nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.IsDir() {
				return nil
			}
			lower := strings.ToLower(d.Name())
			if adapter == "gemini" {
				if !strings.HasSuffix(lower, ".json") {
					return nil
				}
			} else if !strings.HasSuffix(lower, ".jsonl") {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			switch adapter {
			case "codex":
				if !strings.HasPrefix(d.Name(), "rollout-") {
					return nil
				}
				extID := codexExternalID(d.Name())
				addJob("codex", extID, p, info)
			case "pi":
				extID := piExternalID(d.Name())
				addJob("pi", extID, p, info)
			case "gemini":
				if !strings.HasPrefix(lower, "session-") && !strings.Contains(filepath.ToSlash(p), "/chats/") {
					return nil
				}
				extID := geminiExternalID(p)
				addJob("gemini", extID, p, info)
			case "agy":
				if !strings.Contains(lower, "transcript") {
					return nil
				}
				extID := agyExternalID(p)
				addJob("agy", extID, p, info)
			case "claude":
				extID := strings.TrimSuffix(d.Name(), ".jsonl")
				addJob("claude", extID, p, info)
			}
			return nil
		})
	}

	// 1. Native CLI directories (Codex, Pi, Gemini CLI, Antigravity, Claude Code).
	walkLogs(filepath.Join(s.homeDir, ".codex", "sessions"), "codex")
	walkLogs(filepath.Join(s.homeDir, ".pi", "agent", "sessions"), "pi")
	walkLogs(filepath.Join(s.homeDir, ".gemini", "tmp"), "gemini")
	walkLogs(filepath.Join(s.homeDir, ".gemini", "antigravity", "brain"), "agy")
	walkLogs(filepath.Join(s.homeDir, ".gemini", "antigravity-cli", "brain"), "agy")
	walkLogs(filepath.Join(s.homeDir, ".claude", "projects"), "claude")

	// 2. Uploaded local Mac/other-host session logs under ~/.axon/imported/<host>/<adapter>/
	importedRoot := filepath.Join(s.dataDir, "imported")
	if hostDirs, err := os.ReadDir(importedRoot); err == nil {
		for _, hd := range hostDirs {
			if !hd.IsDir() {
				continue
			}
			hPath := filepath.Join(importedRoot, hd.Name())
			walkLogs(filepath.Join(hPath, "codex"), "codex")
			walkLogs(filepath.Join(hPath, "pi"), "pi")
			walkLogs(filepath.Join(hPath, "gemini"), "gemini")
			walkLogs(filepath.Join(hPath, "agy"), "agy")
			walkLogs(filepath.Join(hPath, "claude"), "claude")
		}
	}

	for _, j := range seenExt {
		jobs = append(jobs, j)
	}

	parsedCount := 0
	for _, job := range jobs {
		if ctx.Err() != nil {
			break
		}
		stateKey := "v3:" + job.path
		if prev, ok := states[stateKey]; ok && prev.ModTimeNs == job.modNs && prev.FileSize == job.size {
			continue
		}
		var recs []core.UsageRecord
		switch job.adapter {
		case "codex":
			recs = parseCodexUsageFile(job.path, job.extID)
		case "pi":
			recs = parsePiUsageFile(job.path, job.extID)
		case "gemini":
			recs = parseGeminiUsageFile(job.path, job.extID)
		case "agy":
			recs = parseAgyUsageFile(job.path, job.extID)
		case "claude":
			recs = parseClaudeUsageFile(job.path, job.extID)
		}
		extKey := job.adapter + ":" + job.extID
		_ = s.store.ReplaceExternalUsageRecords(ctx, extKey, recs)
		_ = s.store.UpsertUsageScanState(ctx, stateKey, job.modNs, job.size)
		parsedCount++
	}

	// 3. Backfill any historical Axon events.jsonl files that have legacy turn-completed usage.
	sessionsRoot := filepath.Join(s.dataDir, "sessions")
	if sDirs, err := os.ReadDir(sessionsRoot); err == nil {
		for _, sd := range sDirs {
			if !sd.IsDir() || ctx.Err() != nil {
				continue
			}
			evPath := filepath.Join(sessionsRoot, sd.Name(), "events.jsonl")
			info, err := os.Stat(evPath)
			if err != nil || info.IsDir() || info.Size() == 0 {
				continue
			}
			if prev, ok := states[evPath]; ok && prev.ModTimeNs == info.ModTime().UnixNano() && prev.FileSize == info.Size() {
				continue
			}
			recs := s.parseAxonEventsUsage(ctx, sd.Name(), evPath)
			if len(recs) > 0 {
				_ = s.store.UpsertUsageRecordsBatch(ctx, recs)
			}
			_ = s.store.UpsertUsageScanState(ctx, evPath, info.ModTime().UnixNano(), info.Size())
			parsedCount++
		}
	}

	s.mu.Lock()
	s.scannedFiles = len(jobs)
	s.mu.Unlock()
	return parsedCount, nil
}

// SessionUsage returns exact current context occupancy and cumulative token/cost stats for one Axon session.
func (s *Service) SessionUsage(ctx context.Context, sessionID string) (SessionUsageView, error) {
	sess, err := s.store.GetSession(ctx, sessionID)
	if err != nil {
		return SessionUsageView{}, err
	}
	adapter := sess.ActiveWorker.AdapterName
	model := sess.ActiveWorker.Model
	extKey := strings.TrimSpace(sess.ExternalKey)
	if extKey == "" && sess.ActiveWorker.NativeSessionID != "" && adapter != "" {
		extKey = adapter + ":" + sess.ActiveWorker.NativeSessionID
	}

	// Opportunistically refresh external file for this session if it's a live Codex/Pi/Gemini/Claude session
	// so context occupancy reflects the very latest API call & compaction immediately!
	logPath := s.refreshSingleSessionExternal(ctx, adapter, sess.ActiveWorker.NativeSessionID, extKey)

	rawRecs, err := s.store.ListUsageRecordsForSession(ctx, sessionID, extKey)
	if err != nil {
		return SessionUsageView{}, err
	}
	recs := deduplicateRecordsForSession(rawRecs, adapter, extKey)

	view := SessionUsageView{
		SessionID:     sessionID,
		Adapter:       adapter,
		Model:         model,
		ContextWindow: core.ResolveContextWindow(adapter, model),
	}

	byAdapterMap := make(map[string]*AdapterBreakdown)
	var latestActiveCtx, latestActiveWin int64
	var latestAnyCtx, latestAnyWin int64
	var latestModel string
	var tpsSum, lastTPS float64
	var tpsCount int
	var ttftSum, lastTTFTMs int64
	var ttftCount int

	for _, r := range recs {
		view.Turns++
		view.Total.UncachedInput += r.UncachedInput
		view.Total.CacheRead += r.CacheRead
		view.Total.CacheWrite += r.CacheWrite
		view.Total.Output += r.OutputTokens
		view.Total.Reasoning += r.Reasoning
		view.Total.TotalTokens += r.TotalTokens
		view.Total.CostUSD += r.CostUSD

		if effTPS := effectiveRecordTPS(r); effTPS > 0 {
			tpsSum += effTPS
			tpsCount++
			lastTPS = effTPS
		}
		if r.TTFTMs > 0 {
			ttftSum += r.TTFTMs
			ttftCount++
			lastTTFTMs = r.TTFTMs
		}

		if r.ContextTokens > 0 {
			latestAnyCtx = r.ContextTokens
			if r.ContextWindow > 0 {
				latestAnyWin = r.ContextWindow
			}
			if r.Adapter == adapter {
				latestActiveCtx = r.ContextTokens
				if r.ContextWindow > 0 {
					latestActiveWin = r.ContextWindow
				}
			}
		}
		if r.Adapter == adapter && r.Model != "" {
			latestModel = r.Model
		}

		ab, ok := byAdapterMap[r.Adapter]
		if !ok {
			ab = &AdapterBreakdown{Adapter: r.Adapter, Sessions: 1}
			byAdapterMap[r.Adapter] = ab
		}
		ab.TotalTokens += r.TotalTokens
		ab.UncachedInput += r.UncachedInput
		ab.CacheRead += r.CacheRead
		ab.CacheWrite += r.CacheWrite
		ab.OutputTokens += r.OutputTokens
		ab.CostUSD += r.CostUSD
		ab.Turns++
	}

	if view.Model == "" && latestModel != "" {
		view.Model = latestModel
	}
	if latestActiveCtx > 0 {
		view.ContextTokens = latestActiveCtx
		if latestActiveWin > 0 {
			view.ContextWindow = latestActiveWin
		}
	} else if latestAnyCtx > 0 {
		view.ContextTokens = latestAnyCtx
		if latestAnyWin > 0 {
			view.ContextWindow = latestAnyWin
		}
	}
	if view.ContextWindow <= 0 {
		view.ContextWindow = core.ResolveContextWindow(view.Adapter, view.Model)
	}
	// For adapters that don't emit native runtime context_window (pi/deepseek), prefer
	// explicitly configured model context_window over legacy fallback values stored in SQLite.
	switch strings.ToLower(strings.TrimSpace(view.Adapter)) {
	case "pi", "deepseek", "dsh":
		if cfgWin := core.LookupConfiguredContextWindow(view.Adapter, view.Model); cfgWin > 0 {
			view.ContextWindow = cfgWin
		}
	}
	if view.ContextWindow > 0 && view.ContextTokens > 0 {
		pct := (float64(view.ContextTokens) / float64(view.ContextWindow)) * 100.0
		if pct > 100 {
			pct = 100
		}
		view.ContextPercent = math.Round(pct*10) / 10
	}
	view.Total.CostUSD = roundUSD(view.Total.CostUSD)
	view.Total.ContextTokens = view.ContextTokens
	view.Total.ContextWindow = view.ContextWindow
	view.CacheHitRate = roundRate(view.Total.CacheHitRate())
	if tpsCount > 0 {
		view.AvgTPS = roundMetric(tpsSum / float64(tpsCount))
		view.LastTPS = roundMetric(lastTPS)
	}
	if ttftCount > 0 {
		view.AvgTTFTMs = int64(math.Round(float64(ttftSum) / float64(ttftCount)))
		view.LastTTFTMs = lastTTFTMs
	}

	for _, ab := range byAdapterMap {
		ab.CostUSD = roundUSD(ab.CostUSD)
		totIn := ab.UncachedInput + ab.CacheRead + ab.CacheWrite
		if totIn > 0 {
			ab.CacheHitRate = roundRate(float64(ab.CacheRead) / float64(totIn))
		}
		view.ByAdapter = append(view.ByAdapter, *ab)
	}
	if logPath != "" {
		if comp := inspectSessionCompactions(logPath, adapter); comp != nil && comp.Count > 0 {
			view.Compaction = comp
		}
	}
	sort.Slice(view.ByAdapter, func(i, j int) bool {
		return view.ByAdapter[i].TotalTokens > view.ByAdapter[j].TotalTokens
	})
	return view, nil
}

// GlobalOverview aggregates total token consumption and standard API cost across ALL sessions
// (Axon live + adopted + unadopted external CLI logs) with zero double-counting.
func (s *Service) GlobalOverview(ctx context.Context, rangeKey, scope string) (GlobalOverview, error) {
	rangeKey = strings.ToLower(strings.TrimSpace(rangeKey))
	if rangeKey == "" {
		rangeKey = "30d"
	}
	scope = strings.ToLower(strings.TrimSpace(scope))
	if scope == "" {
		scope = "all"
	}

	nowLocal := time.Now()
	var since time.Time
	daysBack := 0
	switch rangeKey {
	case "today":
		since = time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, nowLocal.Location())
		daysBack = 1
	case "7d":
		since = time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, nowLocal.Location()).AddDate(0, 0, -6)
		daysBack = 7
	case "30d":
		since = time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, nowLocal.Location()).AddDate(0, 0, -29)
		daysBack = 30
	default:
		rangeKey = "all"
	}

	rawRecs, err := s.store.ListUsageRecords(ctx, since)
	if err != nil {
		return GlobalOverview{}, err
	}
	recs := deduplicateRecords(rawRecs)

	projects, _ := s.store.ListProjects(ctx)
	projNameByID := make(map[string]string, len(projects))
	for _, p := range projects {
		projNameByID[p.ID] = p.Name
	}

	sessions, _ := s.store.ListSessions(ctx, 0)
	sessByID := make(map[string]core.Session, len(sessions))
	sessByExtKey := make(map[string]core.Session, len(sessions))
	for _, se := range sessions {
		sessByID[se.ID] = se
		if se.ExternalKey != "" {
			sessByExtKey[se.ExternalKey] = se
		}
		if se.ActiveWorker.NativeSessionID != "" && se.ActiveWorker.AdapterName != "" {
			k := se.ActiveWorker.AdapterName + ":" + se.ActiveWorker.NativeSessionID
			if _, exists := sessByExtKey[k]; !exists {
				sessByExtKey[k] = se
			}
		}
	}

	var summary SummaryTotals
	dailyMap := make(map[string]*DailyPoint)
	if daysBack > 0 {
		for i := 0; i < daysBack; i++ {
			d := since.AddDate(0, 0, i).Format("2006-01-02")
			dailyMap[d] = &DailyPoint{Date: d}
		}
	}

	adapterMap := make(map[string]*AdapterBreakdown)
	adapterSessions := make(map[string]map[string]bool)
	modelMap := make(map[string]*ModelBreakdown)
	modelCacheIn := make(map[string]int64)
	modelCacheRead := make(map[string]int64)
	projMap := make(map[string]*ProjectBreakdown)
	projSessions := make(map[string]map[string]bool)
	tierMap := make(map[string]*UsageBucket)
	tierSessions := make(map[string]map[string]bool)
	type speedAcc struct {
		stat     EngineSpeedStat
		tpsSum   float64
		tpsCount int
		ttfts    []int64
		durSum   int64
		durCount int
	}
	speedMap := make(map[string]*speedAcc)
	sessAgg := make(map[string]*TopSessionItem)
	sessCacheIn := make(map[string]int64)
	sessCacheRead := make(map[string]int64)
	allSessKeys := make(map[string]bool)
	axonSessKeys := make(map[string]bool)
	extOnlySessKeys := make(map[string]bool)

	for _, r := range recs {
		linkedSess, isAxon := sessByID[r.SessionID]
		if !isAxon && r.ExternalKey != "" {
			linkedSess, isAxon = sessByExtKey[r.ExternalKey]
		}
		if scope == "axon" && !isAxon {
			continue
		}
		if scope == "external" && isAxon {
			continue
		}

		sKey := r.ExternalKey
		if isAxon {
			sKey = linkedSess.ID
		} else if sKey == "" {
			sKey = r.SessionID
		}
		if sKey == "" {
			sKey = r.RecordKey
		}

		allSessKeys[sKey] = true
		if isAxon {
			axonSessKeys[sKey] = true
		} else {
			extOnlySessKeys[sKey] = true
		}

		// Resolve project attribution (session project -> workdir prefix match -> unassigned).
		projID := r.ProjectID
		if isAxon && linkedSess.ProjectID != "" {
			projID = linkedSess.ProjectID
		}
		if projID == "" && r.Workdir != "" {
			if mp := matchProjectPath(projects, r.Workdir); mp != nil {
				projID = mp.ID
			}
		}
		projName := "未归属 / 临时会话"
		if projID != "" {
			if pn, ok := projNameByID[projID]; ok && pn != "" {
				projName = pn
			} else {
				projID = ""
			}
		}

		// Summary totals
		summary.TotalTokens += r.TotalTokens
		summary.UncachedInput += r.UncachedInput
		summary.CacheRead += r.CacheRead
		summary.CacheWrite += r.CacheWrite
		summary.OutputTokens += r.OutputTokens
		summary.ReasoningTokens += r.Reasoning
		summary.CostUSD += r.CostUSD
		summary.TurnCount++

		// Daily bucket (local timezone)
		day := r.RecordedAt.In(nowLocal.Location()).Format("2006-01-02")
		dp, ok := dailyMap[day]
		if !ok {
			dp = &DailyPoint{Date: day}
			dailyMap[day] = dp
		}
		dp.TotalTokens += r.TotalTokens
		dp.InputTokens += r.UncachedInput + r.CacheWrite
		dp.CacheRead += r.CacheRead
		dp.OutputTokens += r.OutputTokens
		dp.CostUSD += r.CostUSD
		dp.Turns++

		// Adapter breakdown
		ad := r.Adapter
		if ad == "" {
			ad = "unknown"
		}
		ab, ok := adapterMap[ad]
		if !ok {
			ab = &AdapterBreakdown{Adapter: ad}
			adapterMap[ad] = ab
			adapterSessions[ad] = make(map[string]bool)
		}
		ab.TotalTokens += r.TotalTokens
		ab.UncachedInput += r.UncachedInput
		ab.CacheRead += r.CacheRead
		ab.CacheWrite += r.CacheWrite
		ab.OutputTokens += r.OutputTokens
		ab.CostUSD += r.CostUSD
		ab.Turns++
		adapterSessions[ad][sKey] = true

		// Model breakdown
		mod := strings.TrimSpace(r.Model)
		if mod == "" {
			mod = ad + " (default)"
		}
		mKey := ad + "::" + mod
		mb, ok := modelMap[mKey]
		if !ok {
			mb = &ModelBreakdown{Model: mod, Adapter: ad}
			modelMap[mKey] = mb
		}
		mb.TotalTokens += r.TotalTokens
		mb.CostUSD += r.CostUSD
		mb.Turns++
		modelCacheIn[mKey] += r.UncachedInput + r.CacheRead + r.CacheWrite
		modelCacheRead[mKey] += r.CacheRead

		// Project breakdown
		pKey := projID
		if pKey == "" {
			pKey = "__unassigned__"
		}
		pb, ok := projMap[pKey]
		if !ok {
			pb = &ProjectBreakdown{ProjectID: projID, ProjectName: projName}
			projMap[pKey] = pb
			projSessions[pKey] = make(map[string]bool)
		}
		pb.TotalTokens += r.TotalTokens
		pb.CostUSD += r.CostUSD
		pb.Turns++
		projSessions[pKey][sKey] = true

		// Trust-tier breakdown (corp vs personal vs unclassified)
		normTier := normalizeTrustTier(r.TrustTier)
		tierKey := normTier
		if tierKey == "" {
			tierKey = "unclassified"
		}
		tb, ok := tierMap[tierKey]
		if !ok {
			tb = &UsageBucket{Key: tierKey, Label: trustTierLabel(tierKey)}
			tierMap[tierKey] = tb
			tierSessions[tierKey] = make(map[string]bool)
		}
		tb.TotalTokens += r.TotalTokens
		tb.UncachedInput += r.UncachedInput
		tb.CacheRead += r.CacheRead
		tb.CacheWrite += r.CacheWrite
		tb.OutputTokens += r.OutputTokens
		tb.CostUSD += r.CostUSD
		tb.Turns++
		tierSessions[tierKey][sKey] = true

		// Engine speed leaderboard aggregation (TTFT / TPS / Duration)
		effTPS := effectiveRecordTPS(r)
		if effTPS > 0 || r.TTFTMs > 0 || r.DurationMs > 0 {
			spKey := ad + "::" + mod + "::" + normTier
			sa, ok := speedMap[spKey]
			if !ok {
				sa = &speedAcc{
					stat: EngineSpeedStat{
						Adapter:   ad,
						Model:     mod,
						TrustTier: normTier,
					},
				}
				speedMap[spKey] = sa
			}
			sa.stat.TurnCount++
			sa.stat.TotalOutputTokens += r.OutputTokens
			if effTPS > 0 {
				sa.tpsSum += effTPS
				sa.tpsCount++
			}
			if r.TTFTMs > 0 {
				sa.ttfts = append(sa.ttfts, r.TTFTMs)
			}
			if r.DurationMs > 0 {
				sa.durSum += r.DurationMs
				sa.durCount++
			}
		}

		// Top session item
		ti, ok := sessAgg[sKey]
		if !ok {
			title := r.Title
			if isAxon && linkedSess.Title != "" {
				title = linkedSess.Title
			}
			if title == "" {
				title = r.ExternalKey
			}
			if title == "" {
				title = sKey
			}
			ti = &TopSessionItem{
				Key:         sKey,
				ExternalKey: r.ExternalKey,
				Title:       title,
				Adapter:     ad,
				Model:       r.Model,
				ProjectName: projName,
				Adopted:     isAxon,
			}
			if isAxon {
				ti.SessionID = linkedSess.ID
			}
			sessAgg[sKey] = ti
		}
		ti.TotalTokens += r.TotalTokens
		ti.CostUSD += r.CostUSD
		ti.Turns++
		if r.Model != "" {
			ti.Model = r.Model
		}
		if r.ContextTokens > 0 {
			ti.ContextTokens = r.ContextTokens
		}
		if r.ContextWindow > 0 {
			ti.ContextWindow = r.ContextWindow
		}
		tsStr := r.RecordedAt.UTC().Format(time.RFC3339)
		if tsStr > ti.LastAt {
			ti.LastAt = tsStr
		}
		sessCacheIn[sKey] += r.UncachedInput + r.CacheRead + r.CacheWrite
		sessCacheRead[sKey] += r.CacheRead
	}

	summary.SessionCount = len(allSessKeys)
	summary.AxonSessions = len(axonSessKeys)
	summary.ExternalSessions = len(extOnlySessKeys)
	summary.CostUSD = roundUSD(summary.CostUSD)
	totIn := summary.UncachedInput + summary.CacheRead + summary.CacheWrite
	if totIn > 0 {
		summary.CacheHitRate = roundRate(float64(summary.CacheRead) / float64(totIn))
	}

	daily := make([]DailyPoint, 0, len(dailyMap))
	for _, dp := range dailyMap {
		dp.CostUSD = roundUSD(dp.CostUSD)
		daily = append(daily, *dp)
	}
	sort.Slice(daily, func(i, j int) bool { return daily[i].Date < daily[j].Date })

	byAdapter := make([]AdapterBreakdown, 0, len(adapterMap))
	for ad, ab := range adapterMap {
		ab.Sessions = len(adapterSessions[ad])
		ab.CostUSD = roundUSD(ab.CostUSD)
		in := ab.UncachedInput + ab.CacheRead + ab.CacheWrite
		if in > 0 {
			ab.CacheHitRate = roundRate(float64(ab.CacheRead) / float64(in))
		}
		byAdapter = append(byAdapter, *ab)
	}
	sort.Slice(byAdapter, func(i, j int) bool { return byAdapter[i].TotalTokens > byAdapter[j].TotalTokens })

	byModel := make([]ModelBreakdown, 0, len(modelMap))
	for k, mb := range modelMap {
		mb.CostUSD = roundUSD(mb.CostUSD)
		if modelCacheIn[k] > 0 {
			mb.CacheHitRate = roundRate(float64(modelCacheRead[k]) / float64(modelCacheIn[k]))
		}
		byModel = append(byModel, *mb)
	}
	sort.Slice(byModel, func(i, j int) bool { return byModel[i].TotalTokens > byModel[j].TotalTokens })
	if len(byModel) > 15 {
		byModel = byModel[:15]
	}

	byProject := make([]ProjectBreakdown, 0, len(projMap))
	for k, pb := range projMap {
		pb.Sessions = len(projSessions[k])
		pb.CostUSD = roundUSD(pb.CostUSD)
		byProject = append(byProject, *pb)
	}
	sort.Slice(byProject, func(i, j int) bool { return byProject[i].TotalTokens > byProject[j].TotalTokens })

	byTier := make([]UsageBucket, 0, len(tierMap))
	for k, tb := range tierMap {
		tb.Sessions = len(tierSessions[k])
		tb.CostUSD = roundUSD(tb.CostUSD)
		in := tb.UncachedInput + tb.CacheRead + tb.CacheWrite
		if in > 0 {
			tb.CacheHitRate = roundRate(float64(tb.CacheRead) / float64(in))
		}
		byTier = append(byTier, *tb)
	}
	sort.Slice(byTier, func(i, j int) bool {
		if byTier[i].TotalTokens != byTier[j].TotalTokens {
			return byTier[i].TotalTokens > byTier[j].TotalTokens
		}
		return byTier[i].Key < byTier[j].Key
	})

	speedLeaderboard := make([]EngineSpeedStat, 0, len(speedMap))
	for _, sa := range speedMap {
		st := sa.stat
		if sa.tpsCount > 0 {
			st.AvgTPS = roundMetric(sa.tpsSum / float64(sa.tpsCount))
		}
		if len(sa.ttfts) > 0 {
			sort.Slice(sa.ttfts, func(i, j int) bool { return sa.ttfts[i] < sa.ttfts[j] })
			st.P50TTFTMs = percentileInt64(sa.ttfts, 0.50)
			st.P95TTFTMs = percentileInt64(sa.ttfts, 0.95)
		}
		if sa.durCount > 0 {
			st.AvgDurationMs = int64(math.Round(float64(sa.durSum) / float64(sa.durCount)))
		}
		speedLeaderboard = append(speedLeaderboard, st)
	}
	sort.Slice(speedLeaderboard, func(i, j int) bool {
		if speedLeaderboard[i].AvgTPS != speedLeaderboard[j].AvgTPS {
			return speedLeaderboard[i].AvgTPS > speedLeaderboard[j].AvgTPS
		}
		if speedLeaderboard[i].TurnCount != speedLeaderboard[j].TurnCount {
			return speedLeaderboard[i].TurnCount > speedLeaderboard[j].TurnCount
		}
		if speedLeaderboard[i].Adapter != speedLeaderboard[j].Adapter {
			return speedLeaderboard[i].Adapter < speedLeaderboard[j].Adapter
		}
		if speedLeaderboard[i].Model != speedLeaderboard[j].Model {
			return speedLeaderboard[i].Model < speedLeaderboard[j].Model
		}
		return speedLeaderboard[i].TrustTier < speedLeaderboard[j].TrustTier
	})

	topSessions := make([]TopSessionItem, 0, len(sessAgg))
	for k, ti := range sessAgg {
		ti.CostUSD = roundUSD(ti.CostUSD)
		if sessCacheIn[k] > 0 {
			ti.CacheHitRate = roundRate(float64(sessCacheRead[k]) / float64(sessCacheIn[k]))
		}
		topSessions = append(topSessions, *ti)
	}
	sort.Slice(topSessions, func(i, j int) bool { return topSessions[i].TotalTokens > topSessions[j].TotalTokens })
	if len(topSessions) > 20 {
		topSessions = topSessions[:20]
	}

	s.mu.RLock()
	scanning := s.scanning
	scannedFiles := s.scannedFiles
	lastAt := s.lastScannedAt
	s.mu.RUnlock()

	ov := GlobalOverview{
		Range:            rangeKey,
		Scope:            scope,
		Summary:          summary,
		Daily:            daily,
		ByAdapter:        byAdapter,
		ByModel:          byModel,
		ByProject:        byProject,
		ByTier:           byTier,
		SpeedLeaderboard: speedLeaderboard,
		TopSessions:      topSessions,
		Scanning:         scanning,
		ScannedFiles:     scannedFiles,
	}
	if !lastAt.IsZero() {
		ov.LastScannedAt = lastAt.Format(time.RFC3339)
	}
	return ov, nil
}

// deduplicateRecords prevents double-counting when the same external_key has both `live` and `external` ledger rows.
// External native logs (Codex token_count, Pi message usage, Gemini session JSON) are authoritative per-call records;
// live rows are retained whenever no external rows cover that external_key.
func deduplicateRecords(recs []core.UsageRecord) []core.UsageRecord {
	extCovered := make(map[string]bool)
	for _, r := range recs {
		if r.Source == "external" && r.ExternalKey != "" {
			extCovered[r.ExternalKey] = true
		}
	}
	out := make([]core.UsageRecord, 0, len(recs))
	for _, r := range recs {
		if r.Source == "live" && r.ExternalKey != "" && extCovered[r.ExternalKey] {
			continue
		}
		out = append(out, r)
	}
	return out
}

func deduplicateRecordsForSession(recs []core.UsageRecord, activeAdapter, activeExtKey string) []core.UsageRecord {
	deduped := deduplicateRecords(recs)
	if activeExtKey == "" {
		return deduped
	}
	hasExt := false
	for _, r := range deduped {
		if r.Source == "external" && r.ExternalKey == activeExtKey {
			hasExt = true
			break
		}
	}
	if !hasExt {
		return deduped
	}
	// Also drop any early turn-1 live rows recorded before NativeSessionID populated ExternalKey.
	out := make([]core.UsageRecord, 0, len(deduped))
	for _, r := range deduped {
		if r.Source == "live" && r.ExternalKey == "" && r.Adapter == activeAdapter {
			continue
		}
		out = append(out, r)
	}
	return out
}

func (s *Service) resolveNativeLogPath(adapter, extID string) string {
	if adapter == "" || extID == "" {
		return ""
	}
	switch adapter {
	case "codex":
		root := filepath.Join(s.homeDir, ".codex", "sessions")
		var targetPath string
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d == nil || d.IsDir() {
				return nil
			}
			if strings.Contains(d.Name(), extID) && strings.HasSuffix(d.Name(), ".jsonl") {
				targetPath = p
				return io.EOF
			}
			return nil
		})
		return targetPath
	case "pi":
		root := filepath.Join(s.homeDir, ".pi", "agent", "sessions")
		var targetPath string
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d == nil || d.IsDir() {
				return nil
			}
			if strings.Contains(d.Name(), extID) && strings.HasSuffix(d.Name(), ".jsonl") {
				targetPath = p
				return io.EOF
			}
			return nil
		})
		return targetPath
	case "gemini":
		root := filepath.Join(s.homeDir, ".gemini", "tmp")
		var targetPath string
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d == nil || d.IsDir() {
				return nil
			}
			if strings.HasSuffix(strings.ToLower(d.Name()), ".json") && strings.Contains(d.Name(), extID) {
				targetPath = p
				return io.EOF
			}
			return nil
		})
		return targetPath
	case "agy":
		candidates := []string{
			filepath.Join(s.homeDir, ".gemini", "antigravity-cli", "brain", extID, ".system_generated", "logs", "transcript.jsonl"),
			filepath.Join(s.homeDir, ".gemini", "antigravity", "brain", extID, ".system_generated", "logs", "transcript.jsonl"),
		}
		var bestPath string
		var bestMod int64
		for _, cand := range candidates {
			if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Size() > 0 {
				if bestPath == "" || info.ModTime().UnixNano() > bestMod {
					bestPath = cand
					bestMod = info.ModTime().UnixNano()
				}
			}
		}
		return bestPath
	case "claude":
		root := filepath.Join(s.homeDir, ".claude", "projects")
		var targetPath string
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d == nil || d.IsDir() {
				return nil
			}
			if strings.TrimSuffix(d.Name(), ".jsonl") == extID && strings.HasSuffix(d.Name(), ".jsonl") {
				targetPath = p
				return io.EOF
			}
			return nil
		})
		return targetPath
	}
	return ""
}

func (s *Service) refreshSingleSessionExternal(ctx context.Context, adapter, nativeID, extKey string) string {
	if adapter == "" || (nativeID == "" && extKey == "") {
		return ""
	}
	extID := nativeID
	if extID == "" && strings.Contains(extKey, ":") {
		parts := strings.SplitN(extKey, ":", 2)
		extID = parts[1]
	}
	if extID == "" {
		return ""
	}
	targetPath := s.resolveNativeLogPath(adapter, extID)
	if targetPath == "" {
		return ""
	}
	info, err := os.Stat(targetPath)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return targetPath
	}
	stateKey := "v3:" + targetPath
	if prev, ok, err := s.store.GetUsageScanState(ctx, stateKey); err == nil && ok && prev.ModTimeNs == info.ModTime().UnixNano() && prev.FileSize == info.Size() {
		return targetPath
	}
	var recs []core.UsageRecord
	switch adapter {
	case "codex":
		recs = parseCodexUsageFile(targetPath, extID)
	case "pi":
		recs = parsePiUsageFile(targetPath, extID)
	case "gemini":
		recs = parseGeminiUsageFile(targetPath, extID)
	case "agy":
		recs = parseAgyUsageFile(targetPath, extID)
	case "claude":
		recs = parseClaudeUsageFile(targetPath, extID)
	}
	_ = s.store.ReplaceExternalUsageRecords(ctx, adapter+":"+extID, recs)
	_ = s.store.UpsertUsageScanState(ctx, stateKey, info.ModTime().UnixNano(), info.Size())
	return targetPath
}

// ---------------- Native Log Parsers ----------------

func parseCodexUsageFile(path, extID string) []core.UsageRecord {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	stat, _ := f.Stat()
	fallbackTS := time.Now().UTC()
	if stat != nil {
		fallbackTS = stat.ModTime().UTC()
	}

	var (
		model   string
		workdir string
		title   string
		prevIn  int64
		prevCR  int64
		prevCW  int64
		prevOut int64
		prevRea int64
		prevTot int64
		out     []core.UsageRecord
		seq     int
	)

	reader := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && trimmed[0] == '{' {
				// Fast byte pre-filter so huge tool-output lines skip json.Unmarshal completely.
				if bytes.Contains(trimmed, []byte(`"session_meta"`)) ||
					bytes.Contains(trimmed, []byte(`"turn_context"`)) ||
					bytes.Contains(trimmed, []byte(`"token_count"`)) ||
					(title == "" && bytes.Contains(trimmed, []byte(`"user_message"`))) {
					var env struct {
						Timestamp string          `json:"timestamp"`
						Type      string          `json:"type"`
						Payload   json.RawMessage `json:"payload"`
					}
					if json.Unmarshal(trimmed, &env) == nil {
						switch env.Type {
						case "session_meta":
							var p struct {
								Cwd   string `json:"cwd"`
								Model string `json:"model"`
							}
							if json.Unmarshal(env.Payload, &p) == nil {
								if p.Cwd != "" {
									workdir = p.Cwd
								}
								if p.Model != "" {
									model = p.Model
								}
							}
						case "turn_context":
							var p struct {
								Model string `json:"model"`
								Cwd   string `json:"cwd"`
							}
							if json.Unmarshal(env.Payload, &p) == nil {
								if p.Model != "" {
									model = p.Model
								}
								if workdir == "" && p.Cwd != "" {
									workdir = p.Cwd
								}
							}
						case "event_msg":
							var ev struct {
								Type    string `json:"type"`
								Message string `json:"message"`
								Info    *struct {
									TotalTokenUsage *struct {
										InputTokens           int64 `json:"input_tokens"`
										CachedInputTokens     int64 `json:"cached_input_tokens"`
										CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
										OutputTokens          int64 `json:"output_tokens"`
										ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
										TotalTokens           int64 `json:"total_tokens"`
									} `json:"total_token_usage"`
									LastTokenUsage *struct {
										InputTokens int64 `json:"input_tokens"`
									} `json:"last_token_usage"`
									ModelContextWindow int64 `json:"model_context_window"`
								} `json:"info"`
							}
							if json.Unmarshal(env.Payload, &ev) == nil {
								if ev.Type == "user_message" && title == "" && strings.TrimSpace(ev.Message) != "" {
									title = compactTitle(ev.Message, 80)
								}
								if ev.Type == "token_count" && ev.Info != nil && ev.Info.TotalTokenUsage != nil {
									tu := ev.Info.TotalTokenUsage
									// Deduplicate repeated heartbeat token_count snapshots by requiring total_tokens to advance.
									if tu.TotalTokens > prevTot {
										dIn := max64(0, tu.InputTokens-prevIn)
										dCR := max64(0, tu.CachedInputTokens-prevCR)
										dCW := max64(0, tu.CacheWriteInputTokens-prevCW)
										dOut := max64(0, tu.OutputTokens-prevOut)
										dRea := max64(0, tu.ReasoningOutputTokens-prevRea)
										prevIn, prevCR, prevCW, prevOut, prevRea, prevTot =
											tu.InputTokens, tu.CachedInputTokens, tu.CacheWriteInputTokens,
											tu.OutputTokens, tu.ReasoningOutputTokens, tu.TotalTokens

										dUncached := dIn - dCR - dCW
										if dUncached < 0 {
											dUncached = dIn
										}
										var ctxTok int64
										if ev.Info.LastTokenUsage != nil {
											ctxTok = ev.Info.LastTokenUsage.InputTokens
										}
										u := core.TokenUsage{
											UncachedInput: dUncached,
											CacheRead:     dCR,
											CacheWrite:    dCW,
											Output:        dOut,
											Reasoning:     dRea,
											ContextTokens: ctxTok,
											ContextWindow: ev.Info.ModelContextWindow,
										}
										u.Normalize("codex", model)
										if u.TotalTokens > 0 {
											seq++
											ts := parseTS(env.Timestamp, fallbackTS)
											out = append(out, core.UsageRecord{
												RecordKey:     fmt.Sprintf("ext:codex:%s:%d", extID, seq),
												ExternalKey:   "codex:" + extID,
												Source:        "external",
												Adapter:       "codex",
												Model:         model,
												Title:         title,
												Workdir:       workdir,
												UncachedInput: u.UncachedInput,
												CacheRead:     u.CacheRead,
												CacheWrite:    u.CacheWrite,
												OutputTokens:  u.Output,
												Reasoning:     u.Reasoning,
												TotalTokens:   u.TotalTokens,
												ContextTokens: u.ContextTokens,
												ContextWindow: u.ContextWindow,
												CostUSD:       u.CostUSD,
												RecordedAt:    ts,
											})
										}
									}
								}
							}
						}
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			break
		}
	}
	if title != "" {
		for i := range out {
			if out[i].Title == "" {
				out[i].Title = title
			}
		}
	}
	return out
}

func parsePiUsageFile(path, extID string) []core.UsageRecord {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	stat, _ := f.Stat()
	fallbackTS := time.Now().UTC()
	if stat != nil {
		fallbackTS = stat.ModTime().UTC()
	}

	var (
		workdir string
		title   string
		out     []core.UsageRecord
		seq     int
	)
	reader := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && trimmed[0] == '{' {
				if bytes.Contains(trimmed, []byte(`"session"`)) ||
					bytes.Contains(trimmed, []byte(`"usage"`)) ||
					(title == "" && bytes.Contains(trimmed, []byte(`"user"`))) {
					var row struct {
						Type      string `json:"type"`
						ID        string `json:"id"`
						Cwd       string `json:"cwd"`
						Timestamp string `json:"timestamp"`
						Message   struct {
							Role     string `json:"role"`
							Provider string `json:"provider"`
							Model    string `json:"model"`
							Content  any    `json:"content"`
							Usage    *struct {
								Input       int64 `json:"input"`
								Output      int64 `json:"output"`
								CacheRead   int64 `json:"cacheRead"`
								CacheWrite  int64 `json:"cacheWrite"`
								TotalTokens int64 `json:"totalTokens"`
								Cost        struct {
									Total float64 `json:"total"`
								} `json:"cost"`
							} `json:"usage"`
						} `json:"message"`
					}
					if json.Unmarshal(trimmed, &row) == nil {
						if row.Type == "session" && row.Cwd != "" {
							workdir = row.Cwd
						}
						if row.Type == "message" && row.Message.Role == "user" && title == "" {
							title = compactTitle(extractSimpleText(row.Message.Content), 80)
						}
						if row.Type == "message" && row.Message.Role == "assistant" && row.Message.Usage != nil {
							uRaw := row.Message.Usage
							model := row.Message.Model
							if row.Message.Provider != "" && model != "" && !strings.Contains(model, "/") {
								model = row.Message.Provider + "/" + model
							}
							u := core.TokenUsage{
								UncachedInput: uRaw.Input,
								CacheRead:     uRaw.CacheRead,
								CacheWrite:    uRaw.CacheWrite,
								Output:        uRaw.Output,
								TotalTokens:   uRaw.TotalTokens,
								ContextTokens: uRaw.Input + uRaw.CacheRead + uRaw.CacheWrite,
								CostUSD:       uRaw.Cost.Total,
							}
							u.Normalize("pi", model)
							if u.TotalTokens > 0 {
								seq++
								recID := row.ID
								if recID == "" {
									recID = fmt.Sprintf("%d", seq)
								}
								out = append(out, core.UsageRecord{
									RecordKey:     fmt.Sprintf("ext:pi:%s:%s", extID, recID),
									ExternalKey:   "pi:" + extID,
									Source:        "external",
									Adapter:       "pi",
									Model:         model,
									Title:         title,
									Workdir:       workdir,
									UncachedInput: u.UncachedInput,
									CacheRead:     u.CacheRead,
									CacheWrite:    u.CacheWrite,
									OutputTokens:  u.Output,
									TotalTokens:   u.TotalTokens,
									ContextTokens: u.ContextTokens,
									ContextWindow: u.ContextWindow,
									CostUSD:       u.CostUSD,
									RecordedAt:    parseTS(row.Timestamp, fallbackTS),
								})
							}
						}
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			break
		}
	}
	return out
}

func parseAgyUsageFile(path, extID string) []core.UsageRecord {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	stat, _ := f.Stat()
	fallbackTS := time.Now().UTC()
	if stat != nil {
		fallbackTS = stat.ModTime().UTC()
	}

	var (
		title   string
		workdir string
		out     []core.UsageRecord
		seq     int
	)
	reader := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && trimmed[0] == '{' {
				if bytes.Contains(trimmed, []byte(`"input_tokens"`)) ||
					bytes.Contains(trimmed, []byte(`"output_tokens"`)) ||
					(title == "" && bytes.Contains(trimmed, []byte(`"USER_INPUT"`))) {
					var row struct {
						Type            string `json:"type"`
						Index           int    `json:"index"`
						StepIndex       int    `json:"step_index"`
						Timestamp       string `json:"timestamp"`
						CreatedAt       string `json:"created_at"`
						Model           string `json:"model"`
						Content         string `json:"content"`
						UserInput       string `json:"user_input"`
						WorkspacePath   string `json:"workspace_path"`
						InputTokens     int64  `json:"input_tokens"`
						CacheReadTokens int64  `json:"cache_read_tokens"`
						CacheWrite      int64  `json:"cache_creation_input_tokens"`
						OutputTokens    int64  `json:"output_tokens"`
						ThinkingTokens  int64  `json:"thinking_output_tokens"`
					}
					if json.Unmarshal(trimmed, &row) == nil {
						if row.WorkspacePath != "" && workdir == "" {
							workdir = row.WorkspacePath
						}
						if row.Type == "USER_INPUT" && title == "" {
							rawText := row.Content
							if rawText == "" {
								rawText = row.UserInput
							}
							rawText = cleanAgyUserPrompt(rawText)
							if rawText != "" {
								title = compactTitle(rawText, 80)
							}
						}
						if row.InputTokens > 0 || row.OutputTokens > 0 || row.CacheReadTokens > 0 {
							ctxTok := row.InputTokens + row.CacheReadTokens + row.CacheWrite
							if row.Type == "CHECKPOINT" && row.OutputTokens > 0 {
								ctxTok = row.OutputTokens
							}
							u := core.TokenUsage{
								UncachedInput: row.InputTokens,
								CacheRead:     row.CacheReadTokens,
								CacheWrite:    row.CacheWrite,
								Output:        row.OutputTokens,
								Reasoning:     row.ThinkingTokens,
								ContextTokens: ctxTok,
							}
							u.Normalize("agy", row.Model)
							if u.TotalTokens > 0 {
								seq++
								idxKey := row.StepIndex
								if idxKey == 0 {
									idxKey = row.Index
								}
								if idxKey == 0 {
									idxKey = seq
								}
								tsRaw := row.CreatedAt
								if tsRaw == "" {
									tsRaw = row.Timestamp
								}
								out = append(out, core.UsageRecord{
									RecordKey:     fmt.Sprintf("ext:agy:%s:%d:%d", extID, idxKey, seq),
									ExternalKey:   "agy:" + extID,
									Source:        "external",
									Adapter:       "agy",
									Model:         row.Model,
									Title:         title,
									Workdir:       workdir,
									UncachedInput: u.UncachedInput,
									CacheRead:     u.CacheRead,
									CacheWrite:    u.CacheWrite,
									OutputTokens:  u.Output,
									Reasoning:     u.Reasoning,
									TotalTokens:   u.TotalTokens,
									ContextTokens: u.ContextTokens,
									ContextWindow: u.ContextWindow,
									CostUSD:       u.CostUSD,
									RecordedAt:    parseTS(tsRaw, fallbackTS),
								})
							}
						}
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			break
		}
	}
	return out
}

func parseGeminiUsageFile(path, extID string) []core.UsageRecord {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return nil
	}
	stat, _ := os.Stat(path)
	fallbackTS := time.Now().UTC()
	if stat != nil {
		fallbackTS = stat.ModTime().UTC()
	}

	var doc struct {
		SessionID   string `json:"sessionId"`
		StartTime   string `json:"startTime"`
		LastUpdated string `json:"lastUpdated"`
		Messages    []struct {
			ID        string `json:"id"`
			Timestamp string `json:"timestamp"`
			Type      string `json:"type"`
			Content   any    `json:"content"`
			Model     string `json:"model"`
			Tokens    *struct {
				Input    int64 `json:"input"`
				Output   int64 `json:"output"`
				Cached   int64 `json:"cached"`
				Thoughts int64 `json:"thoughts"`
				Tool     int64 `json:"tool"`
				Total    int64 `json:"total"`
			} `json:"tokens"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	if strings.TrimSpace(doc.SessionID) != "" {
		extID = strings.TrimSpace(doc.SessionID)
	}

	var (
		title string
		out   []core.UsageRecord
		seq   int
	)
	for _, msg := range doc.Messages {
		if msg.Type == "user" && title == "" {
			if txt := extractSimpleText(msg.Content); txt != "" {
				title = compactTitle(txt, 80)
			}
		}
		if msg.Tokens == nil {
			continue
		}
		tk := msg.Tokens
		uncached := tk.Input
		if tk.Cached > 0 && tk.Input >= tk.Cached {
			uncached = tk.Input - tk.Cached
		}
		u := core.TokenUsage{
			UncachedInput: uncached,
			CacheRead:     tk.Cached,
			Output:        tk.Output + tk.Tool,
			Reasoning:     tk.Thoughts,
			TotalTokens:   tk.Total,
			ContextTokens: uncached + tk.Cached,
		}
		u.Normalize("gemini", msg.Model)
		if u.TotalTokens > 0 {
			seq++
			msgKey := strings.TrimSpace(msg.ID)
			if msgKey == "" {
				msgKey = fmt.Sprintf("%d", seq)
			}
			tsRaw := msg.Timestamp
			if tsRaw == "" {
				tsRaw = doc.LastUpdated
			}
			out = append(out, core.UsageRecord{
				RecordKey:     fmt.Sprintf("ext:gemini:%s:%s", extID, msgKey),
				ExternalKey:   "gemini:" + extID,
				Source:        "external",
				Adapter:       "gemini",
				Model:         msg.Model,
				Title:         title,
				UncachedInput: u.UncachedInput,
				CacheRead:     u.CacheRead,
				CacheWrite:    u.CacheWrite,
				OutputTokens:  u.Output,
				Reasoning:     u.Reasoning,
				TotalTokens:   u.TotalTokens,
				ContextTokens: u.ContextTokens,
				ContextWindow: u.ContextWindow,
				CostUSD:       u.CostUSD,
				RecordedAt:    parseTS(tsRaw, fallbackTS),
			})
		}
	}
	return out
}

func parseClaudeUsageFile(path, extID string) []core.UsageRecord {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	stat, _ := f.Stat()
	fallbackTS := time.Now().UTC()
	if stat != nil {
		fallbackTS = stat.ModTime().UTC()
	}

	var (
		workdir string
		title   string
		byMsgID = make(map[string]core.UsageRecord)
		order   []string
		seq     int
	)
	reader := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && trimmed[0] == '{' &&
				(bytes.Contains(trimmed, []byte(`"usage"`)) || (title == "" && bytes.Contains(trimmed, []byte(`"user"`)))) {
				var row struct {
					Type      string `json:"type"`
					Cwd       string `json:"cwd"`
					Timestamp string `json:"timestamp"`
					Message   struct {
						ID      string `json:"id"`
						Role    string `json:"role"`
						Model   string `json:"model"`
						Content any    `json:"content"`
						Usage   *struct {
							InputTokens              int64 `json:"input_tokens"`
							CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
							CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
							OutputTokens             int64 `json:"output_tokens"`
						} `json:"usage"`
					} `json:"message"`
				}
				if json.Unmarshal(trimmed, &row) == nil {
					if row.Cwd != "" && workdir == "" {
						workdir = row.Cwd
					}
					if row.Message.Role == "user" && title == "" {
						title = compactTitle(extractSimpleText(row.Message.Content), 80)
					}
					if row.Message.Usage != nil {
						uRaw := row.Message.Usage
						u := core.TokenUsage{
							UncachedInput: uRaw.InputTokens,
							CacheRead:     uRaw.CacheReadInputTokens,
							CacheWrite:    uRaw.CacheCreationInputTokens,
							Output:        uRaw.OutputTokens,
							ContextTokens: uRaw.InputTokens + uRaw.CacheReadInputTokens + uRaw.CacheCreationInputTokens,
						}
						u.Normalize("claude", row.Message.Model)
						if u.TotalTokens > 0 {
							seq++
							msgID := row.Message.ID
							if msgID == "" {
								msgID = fmt.Sprintf("m%d", seq)
							}
							rec := core.UsageRecord{
								RecordKey:     fmt.Sprintf("ext:claude:%s:%s", extID, msgID),
								ExternalKey:   "claude:" + extID,
								Source:        "external",
								Adapter:       "claude",
								Model:         row.Message.Model,
								Title:         title,
								Workdir:       workdir,
								UncachedInput: u.UncachedInput,
								CacheRead:     u.CacheRead,
								CacheWrite:    u.CacheWrite,
								OutputTokens:  u.Output,
								TotalTokens:   u.TotalTokens,
								ContextTokens: u.ContextTokens,
								ContextWindow: u.ContextWindow,
								CostUSD:       u.CostUSD,
								RecordedAt:    parseTS(row.Timestamp, fallbackTS),
							}
							if prev, exists := byMsgID[msgID]; exists {
								if rec.OutputTokens >= prev.OutputTokens {
									byMsgID[msgID] = rec
								}
							} else {
								byMsgID[msgID] = rec
								order = append(order, msgID)
							}
						}
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			break
		}
	}
	out := make([]core.UsageRecord, 0, len(order))
	for _, id := range order {
		out = append(out, byMsgID[id])
	}
	return out
}

func (s *Service) parseAxonEventsUsage(ctx context.Context, sessionID, evPath string) []core.UsageRecord {
	f, err := os.Open(evPath)
	if err != nil {
		return nil
	}
	defer f.Close()

	sess, _ := s.store.GetSession(ctx, sessionID)
	extKey := strings.TrimSpace(sess.ExternalKey)
	if extKey == "" && sess.ActiveWorker.NativeSessionID != "" && sess.ActiveWorker.AdapterName != "" {
		extKey = sess.ActiveWorker.AdapterName + ":" + sess.ActiveWorker.NativeSessionID
	}

	var out []core.UsageRecord
	reader := bufio.NewReaderSize(f, 128*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && trimmed[0] == '{' &&
				(bytes.Contains(trimmed, []byte(`"worker.usage"`)) || bytes.Contains(trimmed, []byte(`"usage"`))) {
				var ev core.CanonicalEvent
				if json.Unmarshal(trimmed, &ev) == nil {
					adapter := ev.Worker
					if adapter == "" {
						adapter = sess.ActiveWorker.AdapterName
					}
					if ev.Type == core.EventWorkerUsage {
						var p struct {
							Model         string  `json:"model"`
							UncachedInput int64   `json:"uncached_input"`
							CacheRead     int64   `json:"cache_read"`
							CacheWrite    int64   `json:"cache_write"`
							Output        int64   `json:"output"`
							Reasoning     int64   `json:"reasoning"`
							TotalTokens   int64   `json:"total_tokens"`
							ContextTokens int64   `json:"context_tokens"`
							ContextWindow int64   `json:"context_window"`
							CostUSD       float64 `json:"cost_usd"`
							TTFTMs        int64   `json:"ttft_ms"`
							DurationMs    int64   `json:"duration_ms"`
							TPS           float64 `json:"tps"`
							TrustTier     string  `json:"trust_tier"`
						}
						if json.Unmarshal(ev.Payload, &p) == nil {
							model := p.Model
							if model == "" {
								model = sess.ActiveWorker.Model
							}
							u := core.TokenUsage{
								UncachedInput: p.UncachedInput,
								CacheRead:     p.CacheRead,
								CacheWrite:    p.CacheWrite,
								Output:        p.Output,
								Reasoning:     p.Reasoning,
								TotalTokens:   p.TotalTokens,
								ContextTokens: p.ContextTokens,
								ContextWindow: p.ContextWindow,
								CostUSD:       p.CostUSD,
							}
							u.Normalize(adapter, model)
							if u.TotalTokens > 0 {
								out = append(out, core.UsageRecord{
									RecordKey:     fmt.Sprintf("live:%s:%d", sessionID, ev.Seq),
									SessionID:     sessionID,
									ExternalKey:   extKey,
									ProjectID:     sess.ProjectID,
									Source:        "live",
									Adapter:       adapter,
									Model:         model,
									Title:         sess.Title,
									Workdir:       sess.RepoPath,
									UncachedInput: u.UncachedInput,
									CacheRead:     u.CacheRead,
									CacheWrite:    u.CacheWrite,
									OutputTokens:  u.Output,
									Reasoning:     u.Reasoning,
									TotalTokens:   u.TotalTokens,
									ContextTokens: u.ContextTokens,
									ContextWindow: u.ContextWindow,
									CostUSD:       u.CostUSD,
									TTFTMs:        p.TTFTMs,
									DurationMs:    p.DurationMs,
									TPS:           p.TPS,
									TrustTier:     p.TrustTier,
									RecordedAt:    ev.Timestamp,
								})
							}
						}
					} else if ev.Type == core.EventSystemNotice {
						// Backfill legacy system.notice {"message":"turn completed","usage":{...}}
						var p struct {
							Usage map[string]any `json:"usage"`
						}
						if json.Unmarshal(ev.Payload, &p) == nil && len(p.Usage) > 0 {
							inTot := mapInt64(p.Usage, "input_tokens", "input")
							cr := mapInt64(p.Usage, "cached_input_tokens", "cache_read_tokens", "cacheRead")
							cw := mapInt64(p.Usage, "cache_write_input_tokens", "cacheWrite")
							outTok := mapInt64(p.Usage, "output_tokens", "output")
							reas := mapInt64(p.Usage, "reasoning_output_tokens", "thinking_output_tokens")
							uncached := inTot
							if adapter == "codex" {
								uncached = inTot - cr - cw
								if uncached < 0 {
									uncached = inTot
								}
							}
							u := core.TokenUsage{
								UncachedInput: uncached,
								CacheRead:     cr,
								CacheWrite:    cw,
								Output:        outTok,
								Reasoning:     reas,
							}
							u.Normalize(adapter, sess.ActiveWorker.Model)
							if u.TotalTokens > 0 {
								out = append(out, core.UsageRecord{
									RecordKey:     fmt.Sprintf("live:%s:legacy:%d", sessionID, ev.Seq),
									SessionID:     sessionID,
									ExternalKey:   extKey,
									ProjectID:     sess.ProjectID,
									Source:        "live",
									Adapter:       adapter,
									Model:         sess.ActiveWorker.Model,
									Title:         sess.Title,
									Workdir:       sess.RepoPath,
									UncachedInput: u.UncachedInput,
									CacheRead:     u.CacheRead,
									CacheWrite:    u.CacheWrite,
									OutputTokens:  u.Output,
									Reasoning:     u.Reasoning,
									TotalTokens:   u.TotalTokens,
									ContextWindow: u.ContextWindow,
									CostUSD:       u.CostUSD,
									RecordedAt:    ev.Timestamp,
								})
							}
						}
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			break
		}
	}
	return out
}

// ---------------- Helpers ----------------

func codexExternalID(filename string) string {
	// rollout-2026-12-14T19-07-10-01a2743c-2c44-73a0-8c3f-4e9a7ad2c016.jsonl -> 01a2743c-2c44-73a0-8c3f-4e9a7ad2c016
	base := strings.TrimSuffix(filename, ".jsonl")
	if len(base) >= 36 {
		cand := base[len(base)-36:]
		if strings.Count(cand, "-") == 4 {
			return cand
		}
	}
	return base
}

func piExternalID(filename string) string {
	base := strings.TrimSuffix(filename, ".jsonl")
	if idx := strings.LastIndex(base, "_"); idx >= 0 && idx+1 < len(base) {
		return base[idx+1:]
	}
	return base
}

func agyExternalID(fullPath string) string {
	base := filepath.Base(fullPath)
	if idx := strings.Index(base, "__"); idx > 0 {
		return base[:idx]
	}
	parts := strings.Split(filepath.ToSlash(fullPath), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] == ".system_generated" && i > 0 {
			return parts[i-1]
		}
	}
	return strings.TrimSuffix(base, ".jsonl")
}

func cleanAgyUserPrompt(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "<USER_REQUEST>"); idx >= 0 {
		s = s[idx+len("<USER_REQUEST>"):]
	}
	if idx := strings.Index(s, "</USER_REQUEST>"); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

func geminiExternalID(fullPath string) string {
	base := strings.TrimSuffix(filepath.Base(fullPath), ".json")
	if idx := strings.Index(base, "__"); idx > 0 {
		base = base[idx+2:]
	}
	base = strings.TrimPrefix(base, "session-")
	return base
}

func matchProjectPath(projects []core.Project, workdir string) *core.Project {
	target := filepath.Clean(strings.TrimSpace(workdir))
	if target == "" || target == "." {
		return nil
	}
	var (
		best    *core.Project
		bestLen int
	)
	for i := range projects {
		for _, mt := range projects[i].EffectiveMounts() {
			repo := filepath.Clean(strings.TrimSpace(mt.Path))
			if repo == "" || repo == "/" || repo == "." {
				continue
			}
			if target == repo || strings.HasPrefix(target, repo+string(filepath.Separator)) {
				if len(repo) > bestLen {
					best = &projects[i]
					bestLen = len(repo)
				}
			}
		}
	}
	return best
}

func parseTS(raw string, fallback time.Time) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC()
	}
	return fallback
}

func extractSimpleText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		for _, item := range x {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok && strings.TrimSpace(t) != "" {
					return t
				}
			}
		}
	}
	return ""
}

func compactTitle(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	for strings.Contains(s, "  ") {
		s = strings.ReplaceAll(s, "  ", " ")
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "..."
}

func mapInt64(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			switch x := v.(type) {
			case float64:
				return int64(x)
			case int64:
				return x
			case int:
				return int64(x)
			}
		}
	}
	return 0
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func roundUSD(v float64) float64 {
	return math.Round(v*1_000_000) / 1_000_000
}

func roundRate(r float64) float64 {
	return math.Round(r*1000) / 10 // percentage 0..100 with 1 decimal place
}

func roundMetric(v float64) float64 {
	return math.Round(v*100) / 100
}

func effectiveRecordTPS(r core.UsageRecord) float64 {
	if r.TPS > 0 {
		return r.TPS
	}
	if r.OutputTokens > 0 && r.DurationMs > 0 {
		genMs := r.DurationMs
		if r.TTFTMs > 0 && r.DurationMs > r.TTFTMs {
			genMs = r.DurationMs - r.TTFTMs
		}
		if genMs > 0 {
			return float64(r.OutputTokens) / (float64(genMs) / 1000.0)
		}
	}
	return 0
}

func normalizeTrustTier(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "corp", "corporate", "enterprise":
		return "corp"
	case "personal", "private":
		return "personal"
	case "":
		return ""
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func trustTierLabel(key string) string {
	switch key {
	case "corp":
		return "企业 (Corp)"
	case "personal":
		return "个人 (Personal)"
	case "unclassified":
		return "未分类"
	default:
		return key
	}
}

func percentileInt64(sorted []int64, p float64) int64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	idx := int(math.Ceil(p*float64(n))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	return sorted[idx]
}
