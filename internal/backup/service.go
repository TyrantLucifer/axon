package backup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	backupPolicyFileName = "backup_policy.json"
	backupRunsFileName   = "backup_runs.json"
	backupExportsDirName = ".backup-exports"
	backupImportsDirName = ".backup-imports"
	maxStoredRunRecords  = 50
	stagedExportTTL      = time.Hour
	diskStatsCacheTTL    = 20 * time.Second
)

// SchedulePolicy configures automated periodic incremental backups managed by axond.
type SchedulePolicy struct {
	Enabled         bool       `json:"enabled"`
	Cadence         string     `json:"cadence"`                    // "hourly" | "every_6h" | "every_12h" | "daily" | "weekly"
	Hour            int        `json:"hour"`                       // 0..23 local time (for daily/weekly)
	Minute          int        `json:"minute"`                     // 0..59 (for daily/weekly)
	Weekday         int        `json:"weekday"`                    // 0=Sun .. 6=Sat (for weekly)
	Targets         []string   `json:"targets,omitempty"`          // empty = all configured targets
	AutoPrune       bool       `json:"auto_prune"`                 // run retention prune after successful scheduled push
	KeepLast        int        `json:"keep_last"`                  // default 10
	KeepDaily       int        `json:"keep_daily"`                 // default 7
	KeepWeekly      int        `json:"keep_weekly"`                // default 4
	ExcludeImported bool       `json:"exclude_imported,omitempty"` // default false (full primary backup)
	ExcludeSecrets  bool       `json:"exclude_secrets,omitempty"`  // default false (full primary backup)
	EnabledAt       *time.Time `json:"enabled_at,omitempty"`
	LastRunAt       *time.Time `json:"last_run_at,omitempty"`
}

// DefaultSchedulePolicy returns a safe disabled schedule with sensible retention defaults.
func DefaultSchedulePolicy() SchedulePolicy {
	return SchedulePolicy{
		Enabled:    false,
		Cadence:    "daily",
		Hour:       4,
		Minute:     0,
		Weekday:    0,
		AutoPrune:  true,
		KeepLast:   10,
		KeepDaily:  7,
		KeepWeekly: 4,
	}
}

// Normalize validates and clamps SchedulePolicy fields.
func (p *SchedulePolicy) Normalize() error {
	switch strings.ToLower(strings.TrimSpace(p.Cadence)) {
	case "", "daily":
		p.Cadence = "daily"
	case "hourly", "every_6h", "every_12h", "weekly":
		p.Cadence = strings.ToLower(strings.TrimSpace(p.Cadence))
	default:
		return fmt.Errorf("unsupported backup cadence %q (expected hourly, every_6h, every_12h, daily, weekly)", p.Cadence)
	}
	if p.Hour < 0 || p.Hour > 23 {
		return fmt.Errorf("backup schedule hour must be 0..23, got %d", p.Hour)
	}
	if p.Minute < 0 || p.Minute > 59 {
		return fmt.Errorf("backup schedule minute must be 0..59, got %d", p.Minute)
	}
	if p.Weekday < 0 || p.Weekday > 6 {
		return fmt.Errorf("backup schedule weekday must be 0..6, got %d", p.Weekday)
	}
	if p.AutoPrune && p.KeepLast <= 0 && p.KeepDaily <= 0 && p.KeepWeekly <= 0 {
		p.KeepLast = 10
		p.KeepDaily = 7
		p.KeepWeekly = 4
	}
	return nil
}

// NextRunAfter computes the next scheduled run time strictly after ref.
func (p SchedulePolicy) NextRunAfter(ref time.Time) *time.Time {
	if !p.Enabled {
		return nil
	}
	loc := ref.Location()
	base := ref.In(loc)
	var next time.Time
	switch p.Cadence {
	case "hourly":
		next = base.Truncate(time.Hour).Add(time.Hour)
		if p.Minute > 0 {
			cand := time.Date(base.Year(), base.Month(), base.Day(), base.Hour(), p.Minute, 0, 0, loc)
			if !cand.After(base) {
				cand = cand.Add(time.Hour)
			}
			next = cand
		}
	case "every_6h":
		slot := ((base.Hour() / 6) + 1) * 6
		next = time.Date(base.Year(), base.Month(), base.Day(), 0, p.Minute, 0, 0, loc).Add(time.Duration(slot) * time.Hour)
	case "every_12h":
		slot := ((base.Hour() / 12) + 1) * 12
		next = time.Date(base.Year(), base.Month(), base.Day(), 0, p.Minute, 0, 0, loc).Add(time.Duration(slot) * time.Hour)
	case "weekly":
		daysAhead := (p.Weekday - int(base.Weekday()) + 7) % 7
		cand := time.Date(base.Year(), base.Month(), base.Day()+daysAhead, p.Hour, p.Minute, 0, 0, loc)
		if !cand.After(base) {
			cand = cand.AddDate(0, 0, 7)
		}
		next = cand
	default: // daily
		cand := time.Date(base.Year(), base.Month(), base.Day(), p.Hour, p.Minute, 0, 0, loc)
		if !cand.After(base) {
			cand = cand.AddDate(0, 0, 1)
		}
		next = cand
	}
	u := next.UTC()
	return &u
}

// RunRecord captures one completed (or failed) push/prune/export job for UI observability.
type RunRecord struct {
	ID              string    `json:"id"`
	Target          string    `json:"target"`
	Op              string    `json:"op"`      // "push" | "prune" | "export"
	Trigger         string    `json:"trigger"` // "manual" | "scheduled"
	Status          string    `json:"status"`  // "success" | "failed"
	SnapshotID      string    `json:"snapshot_id,omitempty"`
	FileCount       int       `json:"file_count,omitempty"`
	ChunksUploaded  int       `json:"chunks_uploaded,omitempty"`
	ChunksReused    int       `json:"chunks_reused,omitempty"`
	BytesUploaded   int64     `json:"bytes_uploaded,omitempty"`
	TotalBytes      int64     `json:"total_bytes,omitempty"`
	DeletedChunks   int       `json:"deleted_chunks,omitempty"`
	ReclaimedBytes  int64     `json:"reclaimed_bytes,omitempty"`
	DurationSeconds float64   `json:"duration_seconds"`
	Error           string    `json:"error,omitempty"`
	StartedAt       time.Time `json:"started_at"`
	FinishedAt      time.Time `json:"finished_at"`
}

// ActiveJob describes a currently executing background backup operation.
type ActiveJob struct {
	ID        string    `json:"id"`
	Op        string    `json:"op"`
	Target    string    `json:"target,omitempty"`
	Trigger   string    `json:"trigger"`
	Message   string    `json:"message"`
	StartedAt time.Time `json:"started_at"`
}

// DataDirBreakdown reports live disk usage across migratable vs excluded directories.
type DataDirBreakdown struct {
	DataDir              string    `json:"data_dir"`
	Hostname             string    `json:"hostname"`
	DBBytes              int64     `json:"db_bytes"`
	VaultBytes           int64     `json:"vault_bytes"`
	SessionsBytes        int64     `json:"sessions_bytes"`
	ImportedBytes        int64     `json:"imported_bytes"`
	OtherCoreBytes       int64     `json:"other_core_bytes"`
	TotalMigratableBytes int64     `json:"total_migratable_bytes"`
	ExcludedBytes        int64     `json:"excluded_bytes"`
	ComputedAt           time.Time `json:"computed_at"`
}

// TargetSummary wraps a redacted TargetConfig with secret-presence flags and last run info.
type TargetSummary struct {
	Config                TargetConfig `json:"config"`
	HasAccessKey          bool         `json:"has_access_key"`
	HasSecretKey          bool         `json:"has_secret_key"`
	HasPassword           bool         `json:"has_password"`
	HasServiceAccountJSON bool         `json:"has_service_account_json"`
	PassphraseConfigured  bool         `json:"passphrase_configured"`
	LastRun               *RunRecord   `json:"last_run,omitempty"`
}

// S3PresetInfo exposes S3 provider preset metadata for Web UI & CLI discovery.
type S3PresetInfo struct {
	Name            string `json:"name"`
	Description     string `json:"description"`
	DefaultRegion   string `json:"default_region"`
	DefaultEndpoint string `json:"default_endpoint"`
	PathStyle       bool   `json:"path_style"`
}

// OverviewResponse is returned by GET /api/v1/backup/overview.
type OverviewResponse struct {
	Breakdown         DataDirBreakdown `json:"breakdown"`
	Targets           []TargetSummary  `json:"targets"`
	Schedule          SchedulePolicy   `json:"schedule"`
	NextRunAt         *time.Time       `json:"next_run_at,omitempty"`
	ActiveJob         *ActiveJob       `json:"active_job,omitempty"`
	RecentRuns        []RunRecord      `json:"recent_runs"`
	RegisteredDrivers []string         `json:"registered_drivers"`
	S3Presets         []S3PresetInfo   `json:"s3_presets"`
}

// StagedExportRequest configures an on-demand browser-downloadable archive export.
type StagedExportRequest struct {
	Encrypt         bool   `json:"encrypt"`
	Passphrase      string `json:"passphrase,omitempty"`
	ExcludeImported bool   `json:"exclude_imported,omitempty"`
	ExcludeSecrets  bool   `json:"exclude_secrets,omitempty"`
}

// StagedExportInfo describes a ready-to-download staged migration archive.
type StagedExportInfo struct {
	ID          string        `json:"id"`
	Filename    string        `json:"filename"`
	DownloadURL string        `json:"download_url"`
	ExpiresAt   time.Time     `json:"expires_at"`
	Report      *ExportReport `json:"report"`
}

// UploadedImportInfo describes an archive file uploaded via browser and ready for preview/apply.
type UploadedImportInfo struct {
	ID        string    `json:"id"`
	Filename  string    `json:"filename"`
	Size      int64     `json:"size"`
	ExpiresAt time.Time `json:"expires_at"`
}

// WebImportRequest configures archive import preview or live cutover from Web UI.
type WebImportRequest struct {
	UploadID               string      `json:"upload_id,omitempty"`
	ServerPath             string      `json:"server_path,omitempty"`
	Passphrase             string      `json:"passphrase,omitempty"`
	PathRemaps             []PathRemap `json:"path_remaps,omitempty"`
	KeepLocalNetworkConfig *bool       `json:"keep_local_network_config,omitempty"`
	ClearStaleWorktrees    *bool       `json:"clear_stale_worktrees,omitempty"`
}

// WebSnapshotRestoreRequest configures cloud/local CAS snapshot preview or live cutover from Web UI.
type WebSnapshotRestoreRequest struct {
	SnapshotID             string      `json:"snapshot_id,omitempty"`
	Passphrase             string      `json:"passphrase,omitempty"`
	PathRemaps             []PathRemap `json:"path_remaps,omitempty"`
	KeepLocalNetworkConfig *bool       `json:"keep_local_network_config,omitempty"`
	ClearStaleWorktrees    *bool       `json:"clear_stale_worktrees,omitempty"`
}

// RestoreCutoverResponse is returned with HTTP 202 when detached restore cutover has been launched.
type RestoreCutoverResponse struct {
	RestoreID string         `json:"restore_id"`
	Status    string         `json:"status"` // "restarting"
	Message   string         `json:"message"`
	Report    *RestoreReport `json:"report"`
}

// Service coordinates backup targets, scheduled incremental pushes, run history,
// live data-dir analytics, and downloadable offline migration exports for axond/HTTP API.
type Service struct {
	dataDir   string
	healthURL string
	helperBin string

	mu             sync.Mutex
	policyMu       sync.Mutex
	activeJob      *ActiveJob
	cutoverPending bool
	runs           []RunRecord
	runsLoaded     bool
	statsCache     *DataDirBreakdown
	staged         map[string]stagedExportEntry
	uploads        map[string]stagedExportEntry
	lastSchedAt    time.Time
}

type stagedExportEntry struct {
	ID        string
	Filename  string
	FilePath  string
	ExpiresAt time.Time
}

// NewService constructs a vendor-neutral backup Service bound to dataDir.
func NewService(dataDir string) *Service {
	absDir := expandHomePath(dataDir)
	if a, err := filepath.Abs(absDir); err == nil {
		absDir = a
	}
	return &Service{
		dataDir:   absDir,
		healthURL: "http://127.0.0.1:7788/healthz",
		staged:    map[string]stagedExportEntry{},
		uploads:   map[string]stagedExportEntry{},
	}
}

// SetHealthURL sets the loopback /healthz endpoint used by detached restore canary verification.
func (s *Service) SetHealthURL(raw string) {
	if strings.TrimSpace(raw) != "" {
		s.healthURL = strings.TrimSpace(raw)
	}
}

// SetHelperBinary overrides the `axon` CLI binary used for detached restore cutover (useful in tests).
func (s *Service) SetHelperBinary(bin string) {
	s.helperBin = strings.TrimSpace(bin)
}

// DataDir returns the resolved Axon data directory managed by this service.
func (s *Service) DataDir() string { return s.dataDir }

// Start runs the background automated incremental backup loop and cleans expired staged exports.
func (s *Service) Start(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				s.cleanupExpiredExports(now)
				s.maybeRunScheduledBackup(ctx, now)
			}
		}
	}()
}

// Overview returns live disk breakdown, targets, schedule, active job, recent runs, and driver metadata.
func (s *Service) Overview(ctx context.Context) (OverviewResponse, error) {
	breakdown := s.getDataDirBreakdown(ctx)
	targets, err := LoadTargets(s.dataDir)
	if err != nil {
		return OverviewResponse{}, err
	}
	runs := s.ListRuns(maxStoredRunRecords)
	lastByTarget := map[string]RunRecord{}
	for _, r := range runs {
		if r.Target == "" {
			continue
		}
		if _, exists := lastByTarget[r.Target]; !exists {
			lastByTarget[r.Target] = r
		}
	}

	names := make([]string, 0, len(targets))
	for n := range targets {
		names = append(names, n)
	}
	sort.Strings(names)

	summaries := make([]TargetSummary, 0, len(names))
	for _, n := range names {
		t := targets[n]
		passResolved, _ := t.ResolvePassphrase("")
		item := TargetSummary{
			Config:                t.RedactedCopy(),
			HasAccessKey:          t.EffectiveAccessKey() != "",
			HasSecretKey:          t.EffectiveSecretKey() != "",
			HasPassword:           t.EffectivePassword() != "",
			HasServiceAccountJSON: strings.TrimSpace(t.ServiceAccountJSON) != "" || strings.TrimSpace(t.ServiceAccountFile) != "" || strings.TrimSpace(t.ServiceAccountJSONEnv) != "",
			PassphraseConfigured:  passResolved != "",
		}
		if lr, ok := lastByTarget[n]; ok {
			cp := lr
			item.LastRun = &cp
		}
		summaries = append(summaries, item)
	}

	sched := s.GetSchedule()
	nextRun := sched.NextRunAfter(time.Now())

	s.mu.Lock()
	var activeCopy *ActiveJob
	if s.activeJob != nil {
		cp := *s.activeJob
		activeCopy = &cp
	}
	s.mu.Unlock()

	return OverviewResponse{
		Breakdown:         breakdown,
		Targets:           summaries,
		Schedule:          sched,
		NextRunAt:         nextRun,
		ActiveJob:         activeCopy,
		RecentRuns:        runs,
		RegisteredDrivers: RegisteredDrivers(),
		S3Presets:         ListS3Presets(),
	}, nil
}

// ListS3Presets returns a deterministic sorted list of supported S3 provider presets.
func ListS3Presets() []S3PresetInfo {
	order := []string{"qiniu", "gcs-s3", "oss", "cos", "r2", "tos", "s3", "minio"}
	out := make([]S3PresetInfo, 0, len(order))
	for _, k := range order {
		if p, ok := LookupS3Preset(k); ok {
			out = append(out, S3PresetInfo{
				Name:            p.Name,
				Description:     p.Description,
				DefaultRegion:   p.DefaultRegion,
				DefaultEndpoint: p.DefaultEndpoint,
				PathStyle:       p.PathStyle,
			})
		}
	}
	return out
}

// UpsertTarget creates or updates a target, preserving previously saved inline secrets
// ONLY when overwrite is true AND the driver type and target destination endpoint match
// (preventing accidental credential exfiltration when changing endpoint/host).
func (s *Service) UpsertTarget(cfg TargetConfig, overwrite bool) (TargetConfig, error) {
	if existing, err := GetTarget(s.dataDir, cfg.Name); err == nil {
		if !overwrite {
			return TargetConfig{}, fmt.Errorf("%w: %q", ErrTargetExists, cfg.Name)
		}
		if sameSecretDestination(cfg, existing) {
			cfg = inheritUnchangedSecrets(cfg, existing)
		}
	}
	if err := SaveTarget(s.dataDir, cfg, overwrite); err != nil {
		return TargetConfig{}, err
	}
	saved, err := GetTarget(s.dataDir, cfg.Name)
	if err != nil {
		return TargetConfig{}, err
	}
	return saved.RedactedCopy(), nil
}

// DeleteTarget removes a configured backup target by name and cleans up schedule references.
// If the deleted target was the last explicitly selected schedule target, the schedule is disabled
// rather than silently expanding scope to all other targets or stalling with a dangling name.
func (s *Service) DeleteTarget(name string) error {
	if err := RemoveTarget(s.dataDir, name); err != nil {
		return err
	}
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	sched := s.readScheduleLocked()
	if len(sched.Targets) > 0 {
		var remaining []string
		removed := false
		for _, t := range sched.Targets {
			if t == name {
				removed = true
				continue
			}
			remaining = append(remaining, t)
		}
		if removed {
			sched.Targets = remaining
			if len(remaining) == 0 {
				sched.Enabled = false
			}
			_ = s.writeScheduleLocked(sched)
		}
	}
	return nil
}

// TestTarget runs a live Put/Stat/Get/List/Delete probe against a saved target.
func (s *Service) TestTarget(ctx context.Context, name string) error {
	cfg, err := GetTarget(s.dataDir, name)
	if err != nil {
		return err
	}
	st, err := OpenStore(cfg)
	if err != nil {
		return err
	}
	return TestStore(ctx, st)
}

// TestDraftTarget tests an unsaved TargetConfig. Only inherits saved inline secrets when
// editingExisting is true AND the driver type and destination endpoint match the saved target.
func (s *Service) TestDraftTarget(ctx context.Context, cfg TargetConfig, editingExisting bool) error {
	if editingExisting && cfg.Name != "" {
		if existing, err := GetTarget(s.dataDir, cfg.Name); err == nil {
			if sameSecretDestination(cfg, existing) {
				cfg = inheritUnchangedSecrets(cfg, existing)
			}
		}
	}
	st, err := OpenStore(cfg)
	if err != nil {
		return err
	}
	return TestStore(ctx, st)
}

func sameSecretDestination(a, b TargetConfig) bool {
	if !strings.EqualFold(strings.TrimSpace(a.Type), strings.TrimSpace(b.Type)) {
		return false
	}
	normURL := func(raw string) string {
		return strings.ToLower(strings.TrimRight(strings.TrimSpace(raw), "/"))
	}
	switch strings.ToLower(strings.TrimSpace(a.Type)) {
	case "s3":
		return normURL(a.Endpoint) == normURL(b.Endpoint) &&
			strings.EqualFold(strings.TrimSpace(a.Preset), strings.TrimSpace(b.Preset)) &&
			strings.TrimSpace(a.Region) == strings.TrimSpace(b.Region)
	case "gcs":
		return normURL(a.Endpoint) == normURL(b.Endpoint)
	case "webdav":
		return normURL(a.Endpoint) == normURL(b.Endpoint)
	case "local":
		return strings.TrimSpace(a.Path) == strings.TrimSpace(b.Path)
	case "rclone":
		return strings.TrimSpace(a.Remote) == strings.TrimSpace(b.Remote)
	default:
		return strings.TrimSpace(a.Command) == strings.TrimSpace(b.Command)
	}
}

func inheritUnchangedSecrets(cfg, existing TargetConfig) TargetConfig {
	if isUnchangedSecret(cfg.AccessKey, existing.AccessKey) && strings.TrimSpace(cfg.AccessKeyEnv) == "" {
		cfg.AccessKey = existing.AccessKey
	}
	if isUnchangedSecret(cfg.SecretKey, existing.SecretKey) && strings.TrimSpace(cfg.SecretKeyEnv) == "" {
		cfg.SecretKey = existing.SecretKey
	}
	if isUnchangedSecret(cfg.Password, existing.Password) && strings.TrimSpace(cfg.PasswordEnv) == "" {
		cfg.Password = existing.Password
	}
	if isUnchangedSecret(cfg.ServiceAccountJSON, existing.ServiceAccountJSON) &&
		strings.TrimSpace(cfg.ServiceAccountFile) == "" &&
		strings.TrimSpace(cfg.ServiceAccountJSONEnv) == "" {
		cfg.ServiceAccountJSON = existing.ServiceAccountJSON
	}
	return cfg
}

// PushTarget runs an incremental CAS push against a named target under single-flight job locking
// and appends a RunRecord to history.
func (s *Service) PushTarget(ctx context.Context, targetName, passphraseOverride, trigger string, excludeImported, excludeSecrets bool) (*PushReport, error) {
	if trigger == "" {
		trigger = "manual"
	}
	cfg, err := GetTarget(s.dataDir, targetName)
	if err != nil {
		return nil, err
	}
	st, err := OpenStore(cfg)
	if err != nil {
		return nil, err
	}
	pass, err := cfg.ResolvePassphrase(passphraseOverride)
	if err != nil {
		return nil, err
	}
	if cfg.Encrypted && pass == "" {
		return nil, fmt.Errorf("%w: target %q requires a passphrase (set AXON_BACKUP_PASSPHRASE or supply passphrase)", ErrPassphraseRequired, cfg.Name)
	}

	jobID, err := s.beginJob("push", cfg.Name, trigger, fmt.Sprintf("正在增量备份到 %s...", cfg.Name))
	if err != nil {
		return nil, err
	}
	started := time.Now().UTC()
	defer s.endJob(jobID)

	report, pushErr := PushSnapshot(ctx, st, PushOptions{
		DataDir:    s.dataDir,
		TargetName: cfg.Name,
		Encrypt:    cfg.Encrypted,
		Passphrase: pass,
		Collect: CollectOptions{
			ExcludeImported: excludeImported,
			ExcludeSecrets:  excludeSecrets,
		},
	})
	finished := time.Now().UTC()

	rec := RunRecord{
		ID:              jobID,
		Target:          cfg.Name,
		Op:              "push",
		Trigger:         trigger,
		StartedAt:       started,
		FinishedAt:      finished,
		DurationSeconds: finished.Sub(started).Seconds(),
	}
	if pushErr != nil {
		rec.Status = "failed"
		rec.Error = pushErr.Error()
		s.appendRun(rec)
		return nil, pushErr
	}
	rec.Status = "success"
	rec.SnapshotID = report.SnapshotID
	rec.FileCount = report.FileCount
	rec.ChunksUploaded = report.ChunksUploaded
	rec.ChunksReused = report.ChunksReused
	rec.BytesUploaded = report.BytesUploaded
	rec.TotalBytes = report.TotalBytes
	s.appendRun(rec)
	return report, nil
}

// StartPushAsync launches PushTarget in the background and returns immediately with ActiveJob.
func (s *Service) StartPushAsync(targetName, passphraseOverride string, excludeImported, excludeSecrets bool) (*ActiveJob, error) {
	cfg, err := GetTarget(s.dataDir, targetName)
	if err != nil {
		return nil, err
	}
	st, err := OpenStore(cfg)
	if err != nil {
		return nil, err
	}
	pass, err := cfg.ResolvePassphrase(passphraseOverride)
	if err != nil {
		return nil, err
	}
	if cfg.Encrypted && pass == "" {
		return nil, fmt.Errorf("%w: target %q requires a passphrase (set AXON_BACKUP_PASSPHRASE or supply passphrase)", ErrPassphraseRequired, cfg.Name)
	}

	jobID, err := s.beginJob("push", cfg.Name, "manual", fmt.Sprintf("正在增量备份到 %s...", cfg.Name))
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	jobCopy := *s.activeJob
	s.mu.Unlock()

	go func() {
		defer s.endJob(jobID)
		started := time.Now().UTC()
		bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
		defer cancel()
		report, pushErr := PushSnapshot(bgCtx, st, PushOptions{
			DataDir:    s.dataDir,
			TargetName: cfg.Name,
			Encrypt:    cfg.Encrypted,
			Passphrase: pass,
			Collect: CollectOptions{
				ExcludeImported: excludeImported,
				ExcludeSecrets:  excludeSecrets,
			},
		})
		finished := time.Now().UTC()
		rec := RunRecord{
			ID:              jobID,
			Target:          cfg.Name,
			Op:              "push",
			Trigger:         "manual",
			StartedAt:       started,
			FinishedAt:      finished,
			DurationSeconds: finished.Sub(started).Seconds(),
		}
		if pushErr != nil {
			rec.Status = "failed"
			rec.Error = pushErr.Error()
		} else {
			rec.Status = "success"
			rec.SnapshotID = report.SnapshotID
			rec.FileCount = report.FileCount
			rec.ChunksUploaded = report.ChunksUploaded
			rec.ChunksReused = report.ChunksReused
			rec.BytesUploaded = report.BytesUploaded
			rec.TotalBytes = report.TotalBytes
		}
		s.appendRun(rec)
	}()

	return &jobCopy, nil
}

// ListSnapshots lists snapshots stored in a named target, enforcing encryption policy.
func (s *Service) ListSnapshots(ctx context.Context, targetName, passphraseOverride string) ([]SnapshotSummary, error) {
	cfg, err := GetTarget(s.dataDir, targetName)
	if err != nil {
		return nil, err
	}
	st, err := OpenStore(cfg)
	if err != nil {
		return nil, err
	}
	pass, err := cfg.ResolvePassphrase(passphraseOverride)
	if err != nil {
		return nil, err
	}
	return ListSnapshotsChecked(ctx, st, pass, cfg.Encrypted)
}

// VerifyTarget validates snapshot metadata (and optionally all chunk hashes) on a named target.
func (s *Service) VerifyTarget(ctx context.Context, targetName, passphraseOverride string, readData bool) (*VerifyReport, error) {
	cfg, err := GetTarget(s.dataDir, targetName)
	if err != nil {
		return nil, err
	}
	st, err := OpenStore(cfg)
	if err != nil {
		return nil, err
	}
	pass, err := cfg.ResolvePassphrase(passphraseOverride)
	if err != nil {
		return nil, err
	}
	return VerifyRepoChecked(ctx, st, pass, readData, cfg.Encrypted)
}

// PruneTarget applies retention pruning + orphan GC to a named target and records a RunRecord if !DryRun.
func (s *Service) PruneTarget(ctx context.Context, targetName, passphraseOverride string, policy PrunePolicy) (*PruneReport, error) {
	cfg, err := GetTarget(s.dataDir, targetName)
	if err != nil {
		return nil, err
	}
	st, err := OpenStore(cfg)
	if err != nil {
		return nil, err
	}
	pass, err := cfg.ResolvePassphrase(passphraseOverride)
	if err != nil {
		return nil, err
	}
	policy.RequireEncrypted = cfg.Encrypted

	if !policy.DryRun {
		jobID, err := s.beginJob("prune", cfg.Name, "manual", fmt.Sprintf("正在清理 %s 的过期快照与孤立块...", cfg.Name))
		if err != nil {
			return nil, err
		}
		defer s.endJob(jobID)
		started := time.Now().UTC()
		rep, pErr := PruneRepo(ctx, st, pass, policy)
		finished := time.Now().UTC()
		rec := RunRecord{
			ID:              jobID,
			Target:          cfg.Name,
			Op:              "prune",
			Trigger:         "manual",
			StartedAt:       started,
			FinishedAt:      finished,
			DurationSeconds: finished.Sub(started).Seconds(),
		}
		if pErr != nil {
			rec.Status = "failed"
			rec.Error = pErr.Error()
			s.appendRun(rec)
			return nil, pErr
		}
		rec.Status = "success"
		rec.DeletedChunks = rep.DeletedChunks
		rec.ReclaimedBytes = rep.ReclaimedBytes
		s.appendRun(rec)
		return rep, nil
	}

	return PruneRepo(ctx, st, pass, policy)
}

// CreateStagedExport generates an offline migration archive inside <DataDir>/.backup-exports/
// and registers a short-lived download ID for browser download.
func (s *Service) CreateStagedExport(ctx context.Context, req StagedExportRequest) (*StagedExportInfo, error) {
	if req.Encrypt && req.Passphrase == "" {
		if envPass := os.Getenv("AXON_BACKUP_PASSPHRASE"); envPass != "" {
			req.Passphrase = envPass
		} else {
			return nil, ErrPassphraseRequired
		}
	}
	jobID, err := s.beginJob("export", "local-archive", "manual", "正在生成全量迁移归档包...")
	if err != nil {
		return nil, err
	}
	defer s.endJob(jobID)
	started := time.Now().UTC()

	s.cleanupExpiredExports(started)

	var idBytes [16]byte
	_, _ = rand.Read(idBytes[:])
	exportID := hex.EncodeToString(idBytes[:])

	ts := started.Format("20060102-150405")
	filename := fmt.Sprintf("axon-backup-%s.tar.zst", ts)
	if req.Encrypt {
		filename += ".enc"
	}
	exportDir := filepath.Join(s.dataDir, backupExportsDirName, exportID)
	outPath := filepath.Join(exportDir, filename)

	rep, expErr := ExportArchive(ctx, ExportOptions{
		DataDir:    s.dataDir,
		OutputPath: outPath,
		Encrypt:    req.Encrypt,
		Passphrase: req.Passphrase,
		Collect: CollectOptions{
			ExcludeImported: req.ExcludeImported,
			ExcludeSecrets:  req.ExcludeSecrets,
		},
	})
	finished := time.Now().UTC()
	rec := RunRecord{
		ID:              jobID,
		Target:          filename,
		Op:              "export",
		Trigger:         "manual",
		StartedAt:       started,
		FinishedAt:      finished,
		DurationSeconds: finished.Sub(started).Seconds(),
	}
	if expErr != nil {
		_ = os.RemoveAll(exportDir)
		rec.Status = "failed"
		rec.Error = expErr.Error()
		s.appendRun(rec)
		return nil, expErr
	}
	rec.Status = "success"
	rec.FileCount = rep.FileCount
	rec.BytesUploaded = rep.ArchiveBytes
	rec.TotalBytes = rep.UncompressedBytes
	s.appendRun(rec)

	expiresAt := finished.Add(stagedExportTTL)
	s.mu.Lock()
	s.staged[exportID] = stagedExportEntry{
		ID:        exportID,
		Filename:  filename,
		FilePath:  outPath,
		ExpiresAt: expiresAt,
	}
	s.mu.Unlock()

	return &StagedExportInfo{
		ID:          exportID,
		Filename:    filename,
		DownloadURL: "/api/v1/backup/export/" + exportID + "/download",
		ExpiresAt:   expiresAt,
		Report:      rep,
	}, nil
}

// ResolveStagedExport validates a download token and returns (filePath, filename) if still valid.
func (s *Service) ResolveStagedExport(id string) (string, string, error) {
	id = strings.TrimSpace(id)
	if len(id) != 32 {
		return "", "", ErrNotFound
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", "", ErrNotFound
		}
	}
	s.mu.Lock()
	entry, ok := s.staged[id]
	s.mu.Unlock()
	if !ok || time.Now().UTC().After(entry.ExpiresAt) {
		return "", "", ErrNotFound
	}
	if _, err := os.Stat(entry.FilePath); err != nil {
		return "", "", ErrNotFound
	}
	return entry.FilePath, entry.Filename, nil
}

func (s *Service) cleanupExpiredExports(now time.Time) {
	s.mu.Lock()
	for id, e := range s.staged {
		if now.After(e.ExpiresAt) {
			_ = os.RemoveAll(filepath.Dir(e.FilePath))
			delete(s.staged, id)
		}
	}
	s.mu.Unlock()

	s.mu.Lock()
	for id, e := range s.uploads {
		if now.After(e.ExpiresAt) {
			_ = os.RemoveAll(filepath.Dir(e.FilePath))
			delete(s.uploads, id)
		}
	}
	s.mu.Unlock()

	for _, dirName := range []string{backupExportsDirName, backupImportsDirName} {
		root := filepath.Join(s.dataDir, dirName)
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			info, err := ent.Info()
			if err != nil {
				continue
			}
			if now.Sub(info.ModTime()) > stagedExportTTL {
				_ = os.RemoveAll(filepath.Join(root, ent.Name()))
			}
		}
	}
}

// SaveUploadedImport streams an uploaded `.tar.zst[.enc]` migration archive into <DataDir>/.backup-imports/
// with constant memory and returns an upload ID valid for 1 hour.
func (s *Service) SaveUploadedImport(filename string, r io.Reader) (*UploadedImportInfo, error) {
	cleanName := filepath.Base(strings.TrimSpace(strings.ReplaceAll(filename, "\\", "/")))
	if cleanName == "" || cleanName == "." || cleanName == ".." || strings.ContainsRune(cleanName, '\x00') {
		cleanName = "axon-upload.tar.zst"
	}
	now := time.Now().UTC()
	s.cleanupExpiredExports(now)

	var idBytes [16]byte
	_, _ = rand.Read(idBytes[:])
	id := hex.EncodeToString(idBytes[:])

	dir := filepath.Join(s.dataDir, backupImportsDirName, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create import staging dir: %w", err)
	}
	dstPath := filepath.Join(dir, cleanName)
	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("create upload file: %w", err)
	}
	n, copyErr := io.Copy(f, r)
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.RemoveAll(dir)
		if copyErr != nil {
			return nil, fmt.Errorf("save uploaded archive: %w", copyErr)
		}
		return nil, closeErr
	}
	if n == 0 {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("uploaded archive is empty")
	}

	expiresAt := now.Add(stagedExportTTL)
	s.mu.Lock()
	s.uploads[id] = stagedExportEntry{
		ID:        id,
		Filename:  cleanName,
		FilePath:  dstPath,
		ExpiresAt: expiresAt,
	}
	s.mu.Unlock()

	return &UploadedImportInfo{
		ID:        id,
		Filename:  cleanName,
		Size:      n,
		ExpiresAt: expiresAt,
	}, nil
}

func (s *Service) resolveImportSourcePath(req WebImportRequest) (string, error) {
	if id := strings.TrimSpace(req.UploadID); id != "" {
		if len(id) != 32 {
			return "", fmt.Errorf("%w: invalid upload_id", ErrNotFound)
		}
		for i := 0; i < len(id); i++ {
			c := id[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
				return "", fmt.Errorf("%w: invalid upload_id", ErrNotFound)
			}
		}
		s.mu.Lock()
		entry, ok := s.uploads[id]
		s.mu.Unlock()
		if !ok || time.Now().UTC().After(entry.ExpiresAt) {
			return "", fmt.Errorf("%w: uploaded archive expired or not found", ErrNotFound)
		}
		if _, err := os.Stat(entry.FilePath); err != nil {
			return "", fmt.Errorf("%w: uploaded archive missing", ErrNotFound)
		}
		return entry.FilePath, nil
	}
	sp := strings.TrimSpace(req.ServerPath)
	if sp == "" {
		return "", fmt.Errorf("either upload_id or server_path is required")
	}
	absPath, err := filepath.Abs(expandHomePath(sp))
	if err != nil {
		return "", fmt.Errorf("invalid server_path: %w", err)
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return "", fmt.Errorf("stat server_path %q: %w", absPath, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("server_path %q must be a regular file", absPath)
	}
	return absPath, nil
}

func (s *Service) buildRestoreOptionsFromWeb(passphrase string, remaps []PathRemap, keepNet, clearWT *bool, requireEncrypted, dryRun bool) RestoreOptions {
	keep := true
	if keepNet != nil {
		keep = *keepNet
	}
	clearW := true
	if clearWT != nil {
		clearW = *clearWT
	}
	var cleaned []PathRemap
	for _, r := range remaps {
		oldP := strings.TrimRight(strings.TrimSpace(r.OldPrefix), "/")
		newP := strings.TrimRight(strings.TrimSpace(r.NewPrefix), "/")
		if oldP != "" && newP != "" {
			cleaned = append(cleaned, PathRemap{OldPrefix: oldP, NewPrefix: newP})
		}
	}
	sort.Slice(cleaned, func(i, j int) bool {
		return len(cleaned[i].OldPrefix) > len(cleaned[j].OldPrefix)
	})
	return RestoreOptions{
		TargetDataDir:          s.dataDir,
		Passphrase:             passphrase,
		RequireEncrypted:       requireEncrypted,
		PathRemaps:             cleaned,
		KeepLocalNetworkConfig: keep,
		ClearStaleWorktrees:    clearW,
		DryRun:                 dryRun,
	}
}

// PreviewImport performs a read-only dry-run verification of an uploaded or server-local archive.
func (s *Service) PreviewImport(ctx context.Context, req WebImportRequest) (*RestoreReport, error) {
	srcPath, err := s.resolveImportSourcePath(req)
	if err != nil {
		return nil, err
	}
	opts := s.buildRestoreOptionsFromWeb(req.Passphrase, req.PathRemaps, req.KeepLocalNetworkConfig, req.ClearStaleWorktrees, false, true)
	return ImportArchive(ctx, srcPath, opts)
}

// RestoreStatus returns the latest detached restore cutover status persisted outside DataDir.
func (s *Service) RestoreStatus() (*RestoreCutoverStatus, error) {
	return ReadRestoreCutoverStatus(s.dataDir)
}

// ApplyImport stages an archive restore while axond stays online, then spawns a detached
// `axon backup _apply-restore` helper to stop axond, swap directories, and restart with canary rollback.
func (s *Service) ApplyImport(ctx context.Context, req WebImportRequest) (*RestoreCutoverResponse, error) {
	srcPath, err := s.resolveImportSourcePath(req)
	if err != nil {
		return nil, err
	}
	helperBin, daemonBin, err := s.resolveCutoverBinaries()
	if err != nil {
		return nil, err
	}
	if err := s.checkNoActiveUpgradeOrCutover(); err != nil {
		return nil, err
	}
	jobID, err := s.beginJob("restore", filepath.Base(srcPath), "manual", "正在解包并校验迁移归档，完成后自动切换并重启服务...")
	if err != nil {
		return nil, err
	}
	cutoverLaunched := false
	defer func() {
		if !cutoverLaunched {
			s.endJob(jobID)
		}
	}()

	opts := s.buildRestoreOptionsFromWeb(req.Passphrase, req.PathRemaps, req.KeepLocalNetworkConfig, req.ClearStaleWorktrees, false, false)
	stagingDir, report, err := StageArchiveForCutover(ctx, srcPath, opts)
	if err != nil {
		return nil, err
	}
	restoreID, err := s.spawnDetachedRestoreCutover(helperBin, daemonBin, stagingDir)
	if err != nil {
		_ = os.RemoveAll(stagingDir)
		return nil, err
	}
	cutoverLaunched = true
	return &RestoreCutoverResponse{
		RestoreID: restoreID,
		Status:    "restarting",
		Message:   "迁移包已解包并校验通过，正在安全停止旧服务、原子切换数据目录并重启 axond（旧目录自动保留为 .pre-restore-*）...",
		Report:    report,
	}, nil
}

// PreviewSnapshotRestore performs a read-only dry-run verification of a remote/local CAS snapshot.
func (s *Service) PreviewSnapshotRestore(ctx context.Context, targetName string, req WebSnapshotRestoreRequest) (*RestoreReport, error) {
	cfg, err := GetTarget(s.dataDir, targetName)
	if err != nil {
		return nil, err
	}
	st, err := OpenStore(cfg)
	if err != nil {
		return nil, err
	}
	pass, err := cfg.ResolvePassphrase(req.Passphrase)
	if err != nil {
		return nil, err
	}
	snapRef := strings.TrimSpace(req.SnapshotID)
	if snapRef == "" {
		snapRef = "latest"
	}
	opts := s.buildRestoreOptionsFromWeb(pass, req.PathRemaps, req.KeepLocalNetworkConfig, req.ClearStaleWorktrees, cfg.Encrypted, true)
	return RestoreSnapshot(ctx, st, snapRef, opts)
}

// ApplySnapshotRestore downloads and stages a CAS snapshot while axond stays online, then spawns
// the detached restore cutover helper to stop axond, swap directories, and restart with canary rollback.
func (s *Service) ApplySnapshotRestore(ctx context.Context, targetName string, req WebSnapshotRestoreRequest) (*RestoreCutoverResponse, error) {
	cfg, err := GetTarget(s.dataDir, targetName)
	if err != nil {
		return nil, err
	}
	st, err := OpenStore(cfg)
	if err != nil {
		return nil, err
	}
	pass, err := cfg.ResolvePassphrase(req.Passphrase)
	if err != nil {
		return nil, err
	}
	helperBin, daemonBin, err := s.resolveCutoverBinaries()
	if err != nil {
		return nil, err
	}
	if err := s.checkNoActiveUpgradeOrCutover(); err != nil {
		return nil, err
	}
	snapRef := strings.TrimSpace(req.SnapshotID)
	if snapRef == "" {
		snapRef = "latest"
	}

	jobID, err := s.beginJob("restore", cfg.Name, "manual", fmt.Sprintf("正在从 %s 下载并校验快照 %s...", cfg.Name, snapRef))
	if err != nil {
		return nil, err
	}
	cutoverLaunched := false
	defer func() {
		if !cutoverLaunched {
			s.endJob(jobID)
		}
	}()

	opts := s.buildRestoreOptionsFromWeb(pass, req.PathRemaps, req.KeepLocalNetworkConfig, req.ClearStaleWorktrees, cfg.Encrypted, false)
	stagingDir, report, err := StageSnapshotForCutover(ctx, st, snapRef, opts)
	if err != nil {
		return nil, err
	}
	restoreID, err := s.spawnDetachedRestoreCutover(helperBin, daemonBin, stagingDir)
	if err != nil {
		_ = os.RemoveAll(stagingDir)
		return nil, err
	}
	cutoverLaunched = true
	return &RestoreCutoverResponse{
		RestoreID: restoreID,
		Status:    "restarting",
		Message:   fmt.Sprintf("快照 %s 已下载并校验通过，正在安全停止旧服务、原子切换数据目录并重启 axond（旧目录自动保留为 .pre-restore-*）...", snapRef),
		Report:    report,
	}, nil
}

func (s *Service) checkNoActiveUpgradeOrCutover() error {
	s.mu.Lock()
	pending := s.cutoverPending
	s.mu.Unlock()
	if pending || isAdvisoryLockHeld(RestoreCutoverLockPath(s.dataDir)) {
		return fmt.Errorf("another restore cutover is already running")
	}
	if isAdvisoryLockHeld(filepath.Join(s.dataDir, "upgrade_apply.lock")) {
		return fmt.Errorf("cannot restore while a daemon self-upgrade is already running")
	}
	return nil
}

func (s *Service) resolveCutoverBinaries() (helperBin, daemonBin string, err error) {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return "", "", fmt.Errorf("cannot resolve current axond executable: %w", err)
	}
	if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && resolved != "" {
		exe = resolved
	}
	daemonBin = exe

	if s.helperBin != "" {
		return s.helperBin, daemonBin, nil
	}
	// Prefer sibling `axon` binary next to `axond`, then PATH.
	sibling := filepath.Join(filepath.Dir(daemonBin), "axon")
	if info, stErr := os.Stat(sibling); stErr == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
		return sibling, daemonBin, nil
	}
	if lp, lpErr := exec.LookPath("axon"); lpErr == nil && lp != "" {
		return lp, daemonBin, nil
	}
	return "", "", fmt.Errorf("cannot locate `axon` CLI helper binary required for safe live restore (looked in %s and PATH)", filepath.Dir(daemonBin))
}

func (s *Service) spawnDetachedRestoreCutover(helperBin, daemonBin, stagingDir string) (string, error) {
	s.mu.Lock()
	if s.cutoverPending {
		s.mu.Unlock()
		return "", fmt.Errorf("another restore cutover is already running")
	}
	s.cutoverPending = true
	s.mu.Unlock()

	clearPending := true
	defer func() {
		if clearPending {
			s.mu.Lock()
			s.cutoverPending = false
			s.mu.Unlock()
		}
	}()

	restoreID := newSnapshotID()
	statusPath := RestoreStatusFilePath(s.dataDir)
	lockPath := RestoreCutoverLockPath(s.dataDir)
	daemonArgs := ensureDataDirArg(append([]string(nil), os.Args[1:]...), s.dataDir)
	effectiveHealthURL := deriveEffectiveHealthURL(stagingDir, s.healthURL, daemonArgs)

	writeRestoreCutoverStatus(statusPath, RestoreCutoverStatus{
		RestoreID: restoreID,
		Phase:     "restarting",
		Message:   "正在停止旧服务、原子切换数据目录并重启 axond...",
	})

	spec := RestoreCutoverSpec{
		RestoreID:     restoreID,
		OldPID:        os.Getpid(),
		DaemonBin:     daemonBin,
		DaemonArgs:    daemonArgs,
		TargetDataDir: s.dataDir,
		StagingDir:    stagingDir,
		HealthURL:     effectiveHealthURL,
		StatusFile:    statusPath,
		LockFile:      lockPath,
		StopTimeout:   20,
		CanaryTimeout: 30,
		CreatedAt:     time.Now().UTC(),
	}
	raw, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return "", err
	}
	specFile, err := os.CreateTemp(filepath.Dir(s.dataDir), ".axon-restore-spec-*.json")
	if err != nil {
		return "", fmt.Errorf("create restore spec file: %w", err)
	}
	specPath := specFile.Name()
	if err := specFile.Chmod(0o600); err != nil {
		_ = specFile.Close()
		_ = os.Remove(specPath)
		return "", err
	}
	if _, err := specFile.Write(raw); err != nil {
		_ = specFile.Close()
		_ = os.Remove(specPath)
		return "", err
	}
	if err := specFile.Close(); err != nil {
		_ = os.Remove(specPath)
		return "", err
	}

	logPath := filepath.Join(filepath.Dir(s.dataDir), ".axon-restore-cutover.log")
	logFile, _ := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)

	cmd := exec.Command(helperBin, "backup", "_apply-restore", "--spec", specPath)
	if logFile != nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		if logFile != nil {
			_ = logFile.Close()
		}
		_ = os.Remove(specPath)
		return "", fmt.Errorf("spawn detached restore helper: %w", err)
	}
	if logFile != nil {
		_ = logFile.Close()
	}
	_ = cmd.Process.Release()
	clearPending = false
	return restoreID, nil
}

// GetSchedule loads the persisted automated backup schedule policy (or defaults).
func (s *Service) GetSchedule() SchedulePolicy {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	return s.readScheduleLocked()
}

func (s *Service) readScheduleLocked() SchedulePolicy {
	p := DefaultSchedulePolicy()
	raw, err := os.ReadFile(filepath.Join(s.dataDir, backupPolicyFileName))
	if err != nil {
		return p
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return DefaultSchedulePolicy()
	}
	_ = p.Normalize()
	return p
}

func (s *Service) writeScheduleLocked(p SchedulePolicy) error {
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeFileAtomic(filepath.Join(s.dataDir, backupPolicyFileName), raw, 0o600)
}

// SaveSchedule validates and persists the automated backup schedule policy atomically.
// Server-managed LastRunAt is always preserved so stale UI drafts can never rewind it.
func (s *Service) SaveSchedule(p SchedulePolicy) (SchedulePolicy, error) {
	if err := p.Normalize(); err != nil {
		return SchedulePolicy{}, err
	}
	s.policyMu.Lock()
	defer s.policyMu.Unlock()

	existing := s.readScheduleLocked()
	// LastRunAt is strictly scheduler-owned; ignore any client-supplied value.
	p.LastRunAt = existing.LastRunAt
	if p.Enabled {
		if !existing.Enabled || existing.EnabledAt == nil {
			nowUTC := time.Now().UTC()
			p.EnabledAt = &nowUTC
		} else {
			p.EnabledAt = existing.EnabledAt
		}
	} else {
		p.EnabledAt = nil
	}
	if err := s.writeScheduleLocked(p); err != nil {
		return SchedulePolicy{}, err
	}
	return p, nil
}

func (s *Service) markScheduleLastRun(runTime time.Time) {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	cur := s.readScheduleLocked()
	u := runTime.UTC()
	cur.LastRunAt = &u
	_ = s.writeScheduleLocked(cur)
}

// ListRuns returns recent backup run records newest-first.
func (s *Service) ListRuns(limit int) []RunRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.runsLoaded {
		s.runs = loadRunsFile(s.dataDir)
		s.runsLoaded = true
	}
	if limit <= 0 || limit > len(s.runs) {
		limit = len(s.runs)
	}
	out := make([]RunRecord, limit)
	copy(out, s.runs[:limit])
	return out
}

func (s *Service) appendRun(rec RunRecord) {
	s.mu.Lock()
	if !s.runsLoaded {
		s.runs = loadRunsFile(s.dataDir)
		s.runsLoaded = true
	}
	s.runs = append([]RunRecord{rec}, s.runs...)
	if len(s.runs) > maxStoredRunRecords {
		s.runs = s.runs[:maxStoredRunRecords]
	}
	snapshot := make([]RunRecord, len(s.runs))
	copy(snapshot, s.runs)
	s.mu.Unlock()

	raw, err := json.MarshalIndent(snapshot, "", "  ")
	if err == nil {
		_ = writeFileAtomic(filepath.Join(s.dataDir, backupRunsFileName), append(raw, '\n'), 0o600)
	}
}

func loadRunsFile(dataDir string) []RunRecord {
	raw, err := os.ReadFile(filepath.Join(dataDir, backupRunsFileName))
	if err != nil {
		return nil
	}
	var out []RunRecord
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func (s *Service) beginJob(op, target, trigger, msg string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeJob != nil {
		return "", fmt.Errorf("another backup job is already running (%s on %s)", s.activeJob.Op, s.activeJob.Target)
	}
	id := newSnapshotID()
	s.activeJob = &ActiveJob{
		ID:        id,
		Op:        op,
		Target:    target,
		Trigger:   trigger,
		Message:   msg,
		StartedAt: time.Now().UTC(),
	}
	return id, nil
}

func (s *Service) endJob(id string) {
	s.mu.Lock()
	if s.activeJob != nil && s.activeJob.ID == id {
		s.activeJob = nil
	}
	s.mu.Unlock()
}

func (s *Service) maybeRunScheduledBackup(ctx context.Context, now time.Time) {
	sched := s.GetSchedule()
	if !sched.Enabled {
		return
	}
	// Always anchor NextRunAfter in now.Location() (local host timezone) so persisted UTC
	// LastRunAt / EnabledAt timestamps never drift scheduled hours from local time to UTC.
	var anchor time.Time
	switch {
	case sched.LastRunAt != nil:
		anchor = sched.LastRunAt.In(now.Location())
	case sched.EnabledAt != nil:
		anchor = sched.EnabledAt.In(now.Location())
	default:
		// Legacy enabled schedule without EnabledAt: persist EnabledAt now and wait for next slot.
		s.policyMu.Lock()
		cur := s.readScheduleLocked()
		if cur.Enabled && cur.EnabledAt == nil {
			u := now.UTC()
			cur.EnabledAt = &u
			_ = s.writeScheduleLocked(cur)
		}
		s.policyMu.Unlock()
		return
	}
	due := sched.NextRunAfter(anchor)
	if due == nil || now.Before(*due) {
		return
	}

	s.mu.Lock()
	if now.Sub(s.lastSchedAt) < time.Minute || s.activeJob != nil {
		s.mu.Unlock()
		return
	}
	s.lastSchedAt = now
	s.mu.Unlock()

	targets, err := LoadTargets(s.dataDir)
	if err != nil || len(targets) == 0 {
		return
	}
	var selected []string
	if len(sched.Targets) > 0 {
		for _, name := range sched.Targets {
			if _, ok := targets[name]; ok {
				selected = append(selected, name)
			}
		}
	} else {
		for name := range targets {
			selected = append(selected, name)
		}
		sort.Strings(selected)
	}
	if len(selected) == 0 {
		return
	}

	// Atomically advance only LastRunAt under policyMu so concurrent user edits are never overwritten.
	s.markScheduleLastRun(now)

	for _, name := range selected {
		if ctx.Err() != nil {
			return
		}
		if _, err := s.PushTarget(ctx, name, "", "scheduled", sched.ExcludeImported, sched.ExcludeSecrets); err != nil {
			log.Printf("backup scheduler: push target %q failed: %v", name, err)
			continue
		}
		if sched.AutoPrune {
			if _, err := s.PruneTarget(ctx, name, "", PrunePolicy{
				KeepLast:   sched.KeepLast,
				KeepDaily:  sched.KeepDaily,
				KeepWeekly: sched.KeepWeekly,
			}); err != nil {
				log.Printf("backup scheduler: auto-prune target %q failed: %v", name, err)
			}
		}
	}
}

func (s *Service) getDataDirBreakdown(ctx context.Context) DataDirBreakdown {
	s.mu.Lock()
	if s.statsCache != nil && time.Since(s.statsCache.ComputedAt) < diskStatsCacheTTL {
		cp := *s.statsCache
		s.mu.Unlock()
		return cp
	}
	s.mu.Unlock()

	host, _ := os.Hostname()
	b := DataDirBreakdown{
		DataDir:    s.dataDir,
		Hostname:   host,
		ComputedAt: time.Now().UTC(),
	}
	walkRoot := s.dataDir
	if resolved, err := filepath.EvalSymlinks(s.dataDir); err == nil {
		walkRoot = resolved
	}
	_ = filepath.WalkDir(walkRoot, func(fullPath string, d fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil || fullPath == walkRoot {
			return nil
		}
		relFS, err := filepath.Rel(walkRoot, fullPath)
		if err != nil {
			return nil
		}
		rel := filepath.ToSlash(relFS)
		if d.IsDir() {
			// Skip walking giant git worktree directories (tens of thousands of files) so Overview stays <20ms.
			if rel == "worktrees" || rel == ".backup-exports" || rel == ".backup-imports" || strings.HasPrefix(path.Base(rel), ".pre-restore-") {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		sz := info.Size()
		if rel == "axon.db" {
			b.DBBytes += sz
			return nil
		}
		if isAlwaysExcluded(rel, false) {
			b.ExcludedBytes += sz
			return nil
		}
		switch {
		case strings.HasPrefix(rel, "vault/"):
			b.VaultBytes += sz
		case strings.HasPrefix(rel, "sessions/"):
			b.SessionsBytes += sz
		case strings.HasPrefix(rel, "imported/"):
			b.ImportedBytes += sz
		default:
			b.OtherCoreBytes += sz
		}
		return nil
	})
	b.TotalMigratableBytes = b.DBBytes + b.VaultBytes + b.SessionsBytes + b.ImportedBytes + b.OtherCoreBytes

	s.mu.Lock()
	cp := b
	s.statsCache = &cp
	s.mu.Unlock()
	return b
}

func isUnchangedSecret(incoming, existing string) bool {
	t := strings.TrimSpace(incoming)
	if t == "" || t == "********" || t == "******" {
		return true
	}
	if existing != "" && t == maskSecret(existing) {
		return true
	}
	return false
}
