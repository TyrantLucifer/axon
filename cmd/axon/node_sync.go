package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

type nodeSyncConfig struct {
	ServerURL     string
	Token         string
	NodeID        string
	SourceHost    string
	HomeDir       string
	Agents        string
	Days          int
	Interval      time.Duration
	AutoAdopt     bool
	AutoAdoptMode string // ""|"auto" (follow server policy) | "true" | "false"
	ProjectID     string
	Quiet         bool
}

func (c nodeSyncConfig) effectiveAutoAdoptMode() string {
	switch strings.ToLower(strings.TrimSpace(c.AutoAdoptMode)) {
	case "true", "false", "auto":
		return strings.ToLower(strings.TrimSpace(c.AutoAdoptMode))
	}
	if c.AutoAdopt {
		return "true"
	}
	return "auto"
}

type nodeSyncStats struct {
	Scanned   int
	Uploaded  int
	Indexed   int
	Adopted   int
	Unchanged int
	Failed    int
}

type nodeSessionSyncer struct {
	cfg           nodeSyncConfig
	allowedAgents map[string]bool
	client        *http.Client
	reportClient  *http.Client
	syncMu        sync.Mutex
	triggerCh     chan bool
	manifestReady bool
	lastSynced    map[string]int64
}

func newNodeSessionSyncer(cfg nodeSyncConfig) *nodeSessionSyncer {
	if cfg.Interval <= 0 {
		cfg.Interval = 60 * time.Second
	}
	if cfg.Interval < 15*time.Second {
		cfg.Interval = 15 * time.Second
	}
	cfg.ServerURL = normalizeServerAddr(cfg.ServerURL)
	cfg.SourceHost = sanitizeHostSegment(cfg.SourceHost, defaultLocalHostTag())
	if strings.TrimSpace(cfg.HomeDir) == "" {
		if h, err := os.UserHomeDir(); err == nil {
			cfg.HomeDir = h
		}
	}
	return &nodeSessionSyncer{
		cfg:           cfg,
		allowedAgents: parseAgentFilter(cfg.Agents),
		client:        &http.Client{Timeout: 10 * time.Minute},
		reportClient:  &http.Client{Timeout: 2 * time.Second},
		triggerCh:     make(chan bool, 4),
		lastSynced:    make(map[string]int64),
	}
}

// TriggerSync enqueues an immediate out-of-band sync pass (force=true re-uploads all local sessions).
func (s *nodeSessionSyncer) TriggerSync(force bool) {
	if s == nil {
		return
	}
	select {
	case s.triggerCh <- force:
	default:
		// If a non-force trigger is pending and caller requests force, upgrade it.
		if force {
			select {
			case <-s.triggerCh:
			default:
			}
			select {
			case s.triggerCh <- true:
			default:
			}
		}
	}
}

func (s *nodeSessionSyncer) reportProgress(ctx context.Context, st core.NodeSyncStatus) {
	st.SourceHost = s.cfg.SourceHost
	st.UpdatedAt = time.Now().UTC()
	if !s.cfg.Quiet {
		writeLocalNodeSyncState(st)
	}
	if s.cfg.NodeID == "" || s.cfg.ServerURL == "" || ctx.Err() != nil {
		return
	}
	body, err := json.Marshal(st)
	if err != nil {
		return
	}
	endpoint := strings.TrimRight(s.cfg.ServerURL, "/") + "/api/v1/nodes/" + url.PathEscape(s.cfg.NodeID) + "/sync-status"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(s.cfg.Token); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := s.reportClient.Do(req)
	if err == nil && resp != nil {
		_ = resp.Body.Close()
	}
}

func formatAdapterSummary(byAdapter map[string]int) string {
	var parts []string
	for _, k := range []string{"codex", "agy", "claude", "pi", "deepseek"} {
		if c := byAdapter[k]; c > 0 {
			parts = append(parts, fmt.Sprintf("%s: %d", k, c))
		}
	}
	return strings.Join(parts, ", ")
}

func (s *nodeSessionSyncer) Run(ctx context.Context) {
	if s.cfg.HomeDir == "" || s.cfg.ServerURL == "" {
		return
	}
	// Let the yamux tunnel finish initial registration before starting the first sync pass.
	select {
	case <-ctx.Done():
		return
	case <-time.After(2 * time.Second):
	}

	s.runPass(ctx, true, false)

	ticker := time.NewTicker(s.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case force := <-s.triggerCh:
			if !s.cfg.Quiet {
				if force {
					fmt.Printf("[node-sync] 🔄 收到主控端强制全量重传指令，开始重新上传全部本地会话...\n")
				} else {
					fmt.Printf("[node-sync] 🔄 收到主控端立即同步指令，开始增量同步...\n")
				}
			}
			s.runPass(ctx, false, force)
		case <-ticker.C:
			s.runPass(ctx, false, false)
		}
	}
}

func (s *nodeSessionSyncer) runPass(ctx context.Context, initial, force bool) {
	started := time.Now()
	st, err := s.SyncOnceWithOptions(ctx, force)
	if err != nil {
		if ctx.Err() == nil && !s.cfg.Quiet {
			fmt.Fprintf(os.Stderr, "[node-sync] ⚠️ 同步暂失败（下轮自动重试）: %v\n", err)
		}
		return
	}
	if s.cfg.Quiet {
		return
	}
	if st.Uploaded > 0 {
		extra := ""
		if st.Adopted > 0 {
			extra = fmt.Sprintf("，自动认领 %d 条", st.Adopted)
		}
		prefix := "同步完成"
		if force {
			prefix = "强制全量重传完成"
		}
		fmt.Printf("[node-sync] ✅ %s：本次上传 %d 条（索引 %d，跳过 %d，失败 %d%s），耗时 %.1fs（每 %ds 自动增量检测）\n",
			prefix, st.Uploaded, st.Indexed, st.Unchanged, st.Failed, extra, time.Since(started).Seconds(), int(s.cfg.Interval.Seconds()))
	} else if initial && st.Scanned > 0 {
		fmt.Printf("[node-sync] ✓ 本机 %d 条 Agent 会话均已与主控同步（每 %ds 自动增量检测）\n",
			st.Scanned, int(s.cfg.Interval.Seconds()))
	} else if initial {
		fmt.Printf("[node-sync] ✓ 本机未检测到历史 Agent 会话目录，将每 %ds 持续监听新增会话\n",
			int(s.cfg.Interval.Seconds()))
	}
}

// SyncOnce performs a single incremental local-to-cloud session sync pass with live progress updates.
// When no files changed since the last sync, it makes zero HTTP upload requests.
func (s *nodeSessionSyncer) SyncOnce(ctx context.Context) (nodeSyncStats, error) {
	return s.SyncOnceWithOptions(ctx, false)
}

// SyncOnceWithOptions performs a single local-to-cloud session sync pass.
// When force==true, ignores remote manifest byte sizes and re-uploads every scanned local session file.
func (s *nodeSessionSyncer) SyncOnceWithOptions(ctx context.Context, force bool) (nodeSyncStats, error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	var stats nodeSyncStats
	if ctx.Err() != nil {
		return stats, ctx.Err()
	}
	if s.cfg.HomeDir == "" {
		return stats, fmt.Errorf("home directory not available")
	}

	scanMsg := "正在扫描本机历史会话..."
	if force {
		scanMsg = "正在扫描本机全部会话（强制全量重传）..."
	}
	s.reportProgress(ctx, core.NodeSyncStatus{
		Phase:   "scanning",
		Message: scanMsg,
	})

	var cutoff time.Time
	if s.cfg.Days > 0 {
		cutoff = time.Now().AddDate(0, 0, -s.cfg.Days)
	}
	allFiles := scanLocalAgentSessions(s.cfg.HomeDir, s.allowedAgents, cutoff)
	stats.Scanned = len(allFiles)
	byAdapter := make(map[string]int)
	for _, f := range allFiles {
		byAdapter[f.Adapter]++
	}
	if len(allFiles) == 0 {
		s.reportProgress(ctx, core.NodeSyncStatus{
			Phase:   "idle",
			Scanned: 0,
			Message: "本机暂无历史会话",
		})
		return stats, nil
	}

	if force {
		s.lastSynced = make(map[string]int64, len(allFiles))
		s.manifestReady = true
	} else if !s.manifestReady {
		if !s.cfg.Quiet {
			fmt.Printf("[node-sync] 🔍 已扫描本机 %d 条会话 (%s)，正在比对云端清单...\n",
				stats.Scanned, formatAdapterSummary(byAdapter))
		}
		manifest, err := fetchRemoteManifestWithToken(ctx, s.cfg.ServerURL, s.cfg.SourceHost, s.cfg.Token)
		if err != nil {
			s.reportProgress(ctx, core.NodeSyncStatus{
				Phase:     "error",
				Scanned:   stats.Scanned,
				ByAdapter: byAdapter,
				LastError: err.Error(),
				Message:   "获取云端会话清单失败",
			})
			return stats, err
		}
		// Replace local cache completely so files pruned on the server are re-uploaded cleanly.
		s.lastSynced = make(map[string]int64, len(manifest))
		for k, sz := range manifest {
			s.lastSynced[k] = sz
		}
		s.manifestReady = true
	}

	var delta []localSessionFile
	for _, f := range allFiles {
		if f.Size <= 0 {
			continue
		}
		key := f.Adapter + "/" + f.CanonName
		if !force {
			if existingSize, ok := s.lastSynced[key]; ok && existingSize == f.Size {
				stats.Unchanged++
				continue
			}
		}
		delta = append(delta, f)
	}
	if len(delta) == 0 {
		s.reportProgress(ctx, core.NodeSyncStatus{
			Phase:     "idle",
			Scanned:   stats.Scanned,
			Unchanged: stats.Unchanged,
			ByAdapter: byAdapter,
			Message:   fmt.Sprintf("已全部同步（共 %d 条）", stats.Scanned),
		})
		return stats, nil
	}

	batches := buildUploadBatches(delta, 15, maxUploadBatchBytes)
	if !s.cfg.Quiet {
		fmt.Printf("[node-sync] 📤 发现 %d 条新增/变更会话（%d 条无变化跳过），共 %d 批开始上传...\n",
			len(delta), stats.Unchanged, len(batches))
	}

	var (
		firstErr                 error
		partialErrors            []string
		processed                int
		consecutiveTransportErrs int
	)
	for i, batch := range batches {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		adapter := batch[0].Adapter
		s.reportProgress(ctx, core.NodeSyncStatus{
			Phase:          "uploading",
			Scanned:        stats.Scanned,
			TotalDelta:     len(delta),
			Uploaded:       stats.Uploaded,
			Indexed:        stats.Indexed,
			Adopted:        stats.Adopted,
			Unchanged:      stats.Unchanged,
			Failed:         stats.Failed,
			CurrentBatch:   i + 1,
			TotalBatches:   len(batches),
			CurrentAdapter: adapter,
			ByAdapter:      byAdapter,
			Message:        fmt.Sprintf("正在上传第 %d/%d 批 (%s)...", i+1, len(batches), adapter),
		})

		res, err := uploadBatchWithToken(ctx, s.client, s.cfg.ServerURL, s.cfg.SourceHost, adapter, batch, s.cfg.effectiveAutoAdoptMode(), s.cfg.ProjectID, s.cfg.Token)
		if err != nil {
			s.manifestReady = false // re-fetch manifest on next tick after transient network issue
			stats.Failed += len(batch)
			processed += len(batch)
			consecutiveTransportErrs++
			if firstErr == nil {
				firstErr = err
			}
			if !s.cfg.Quiet {
				fmt.Fprintf(os.Stderr, "[node-sync] ⚠️ 第 %d/%d 批 (%s) 上传失败: %v\n", i+1, len(batches), adapter, err)
			}
			if consecutiveTransportErrs >= 3 {
				if !s.cfg.Quiet {
					fmt.Fprintf(os.Stderr, "[node-sync] ⛔ 连续 %d 批上传失败，中止本轮剩余批次，等待下轮自动重试\n", consecutiveTransportErrs)
				}
				break
			}
			continue
		}
		consecutiveTransportErrs = 0
		stats.Uploaded += res.Uploaded
		stats.Indexed += res.Indexed
		stats.Adopted += len(res.Adopted)
		stats.Failed += len(res.Failed)
		processed += len(batch)

		failedFiles := extractFailedFileNames(batch, res.Failed)
		for _, f := range batch {
			if failedFiles[f.CanonName] {
				continue
			}
			s.lastSynced[f.Adapter+"/"+f.CanonName] = f.Size
		}
		if len(res.Failed) > 0 {
			partialErrors = append(partialErrors, res.Failed...)
			if !s.cfg.Quiet {
				fmt.Fprintf(os.Stderr, "[node-sync] ⚠️ 第 %d/%d 批 (%s) 有 %d 条异常（示例：%s）\n",
					i+1, len(batches), adapter, len(res.Failed), res.Failed[0])
			}
		}

		pct := processed * 100 / len(delta)
		if pct > 100 {
			pct = 100
		}
		if !s.cfg.Quiet {
			fmt.Printf("[node-sync] ⏳ 进度 [%d/%d 批 · %d%%] 已上传 %d/%d 条 (%s +%d, 索引 +%d)\n",
				i+1, len(batches), pct, stats.Uploaded, len(delta), adapter, res.Uploaded, res.Indexed)
		}
		s.reportProgress(ctx, core.NodeSyncStatus{
			Phase:          "uploading",
			Scanned:        stats.Scanned,
			TotalDelta:     len(delta),
			Uploaded:       stats.Uploaded,
			Indexed:        stats.Indexed,
			Adopted:        stats.Adopted,
			Unchanged:      stats.Unchanged,
			Failed:         stats.Failed,
			CurrentBatch:   i + 1,
			TotalBatches:   len(batches),
			CurrentAdapter: adapter,
			ByAdapter:      byAdapter,
			Message:        fmt.Sprintf("已上传 %d/%d 条 (%d%%)", stats.Uploaded, len(delta), pct),
		})
	}

	finalPhase := "idle"
	lastErr := ""
	msg := fmt.Sprintf("已同步 %d 条（本轮 +%d，跳过 %d）", stats.Scanned, stats.Uploaded, stats.Unchanged)
	if firstErr != nil {
		finalPhase = "error"
		lastErr = firstErr.Error()
		msg = fmt.Sprintf("部分批次失败（成功 %d / 失败 %d）", stats.Uploaded, stats.Failed)
	} else if len(partialErrors) > 0 {
		finalPhase = "error"
		lastErr = partialErrors[0]
		msg = fmt.Sprintf("本轮完成但有 %d 条异常（成功 %d，跳过 %d）", stats.Failed, stats.Uploaded, stats.Unchanged)
		if stats.Uploaded == 0 {
			firstErr = fmt.Errorf("%s", partialErrors[0])
		}
	}
	s.reportProgress(ctx, core.NodeSyncStatus{
		Phase:        finalPhase,
		Scanned:      stats.Scanned,
		TotalDelta:   len(delta),
		Uploaded:     stats.Uploaded,
		Indexed:      stats.Indexed,
		Adopted:      stats.Adopted,
		Unchanged:    stats.Unchanged,
		Failed:       stats.Failed,
		CurrentBatch: len(batches),
		TotalBatches: len(batches),
		ByAdapter:    byAdapter,
		Message:      msg,
		LastError:    lastErr,
	})
	return stats, firstErr
}

func extractFailedFileNames(batch []localSessionFile, failures []string) map[string]bool {
	failed := make(map[string]bool)
	if len(failures) == 0 {
		return failed
	}
	for _, f := range batch {
		base := filepath.Base(f.AbsPath)
		for _, msg := range failures {
			if strings.HasPrefix(msg, f.CanonName+":") ||
				strings.HasPrefix(msg, f.CanonName+" ") ||
				strings.HasPrefix(msg, base+":") ||
				strings.HasPrefix(msg, base+" ") {
				failed[f.CanonName] = true
				break
			}
		}
	}
	return failed
}
