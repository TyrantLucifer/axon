package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

const (
	ManifestFormatVersion = 1
)

// AssetKind identifies the filesystem entry type stored in a backup manifest.
type AssetKind string

const (
	AssetFile    AssetKind = "file"
	AssetSymlink AssetKind = "symlink"
)

// AssetCategory classifies backed-up files for reporting and optional filtering.
type AssetCategory string

const (
	CategoryCore     AssetCategory = "core"
	CategorySessions AssetCategory = "sessions"
	CategoryImported AssetCategory = "imported"
	CategorySecrets  AssetCategory = "secrets"
)

// AssetMeta describes a single collected asset prior to archiving or chunking.
type AssetMeta struct {
	RelPath    string        `json:"path"`
	Kind       AssetKind     `json:"kind"`
	Category   AssetCategory `json:"category"`
	Mode       uint32        `json:"mode"`
	Size       int64         `json:"size"`
	ModTimeNS  int64         `json:"mod_time_ns"`
	LinkTarget string        `json:"link_target,omitempty"`
}

// AssetFilter is a reserved extension hook allowing callers to filter assets
// (e.g. future compliance scope filtering) while keeping full backup as the default.
type AssetFilter func(meta AssetMeta) bool

// CollectOptions configures what assets are gathered from DataDir.
// Zero value = full primary migration (core + sessions + imported + secrets),
// excluding only ephemeral host/runtime artifacts (worktrees, upgrades, locks, logs, sockets, scratch).
type CollectOptions struct {
	ExcludeImported bool
	ExcludeSecrets  bool
	ScopeFilter     string      // Reserved slot ("" = all, default)
	Filter          AssetFilter // Reserved custom filter hook
}

// CollectedAsset pairs logical AssetMeta with the readable source file path on disk
// (which may be a temporary SQLite VACUUM INTO snapshot or redacted copy).
type CollectedAsset struct {
	Meta       AssetMeta
	SourcePath string
	InlineData []byte // non-nil when content was transformed in-memory (e.g. redacted config)
	IsSnapshot bool   // true for generated snapshots like axon.db (bypasses mtime stat-cache)
}

// AssetBundle holds a consistent point-in-time inventory of Axon assets ready for export or CAS push.
type AssetBundle struct {
	DataDir             string
	Hostname            string
	SQLiteSchemaVersion int
	Assets              []CollectedAsset
	ExcludedCount       int
	cleanupDir          string
}

// Close removes any temporary snapshot files created during CollectAssets.
func (b *AssetBundle) Close() error {
	if b == nil || b.cleanupDir == "" {
		return nil
	}
	err := os.RemoveAll(b.cleanupDir)
	b.cleanupDir = ""
	return err
}

// CollectAssets scans dataDir and prepares a consistent full snapshot of Axon state.
// If axon.db is present, an online SQLite VACUUM INTO snapshot is created in a temporary
// directory so the backup is transactionally consistent even while axond is running.
func CollectAssets(ctx context.Context, dataDir string, opts CollectOptions) (*AssetBundle, error) {
	absDir, err := filepath.Abs(expandHomePath(dataDir))
	if err != nil {
		return nil, fmt.Errorf("resolve data dir: %w", err)
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return nil, fmt.Errorf("stat data dir %q: %w", absDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("data dir %q is not a directory", absDir)
	}
	walkRoot, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		return nil, fmt.Errorf("resolve data dir symlinks %q: %w", absDir, err)
	}

	tmpDir, err := os.MkdirTemp("", "axon-backup-collect-*")
	if err != nil {
		return nil, fmt.Errorf("create temp collect dir: %w", err)
	}
	hostname, _ := os.Hostname()
	bundle := &AssetBundle{
		DataDir:    absDir,
		Hostname:   hostname,
		cleanupDir: tmpDir,
	}
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			_ = bundle.Close()
		}
	}()

	// 1. Capture consistent SQLite hot snapshot of axon.db if present.
	dbPath := filepath.Join(walkRoot, "axon.db")
	if dbStat, statErr := os.Stat(dbPath); statErr == nil && !dbStat.IsDir() {
		snapPath := filepath.Join(tmpDir, "axon.db")
		schemaVer, err := snapshotSQLiteHot(ctx, dbPath, snapPath)
		if err != nil {
			return nil, fmt.Errorf("hot snapshot axon.db: %w", err)
		}
		snapStat, err := os.Stat(snapPath)
		if err != nil {
			return nil, fmt.Errorf("stat axon.db snapshot: %w", err)
		}
		bundle.SQLiteSchemaVersion = schemaVer
		meta := AssetMeta{
			RelPath:   "axon.db",
			Kind:      AssetFile,
			Category:  CategoryCore,
			Mode:      uint32(dbStat.Mode().Perm()),
			Size:      snapStat.Size(),
			ModTimeNS: dbStat.ModTime().UTC().UnixNano(),
		}
		if opts.Filter == nil || opts.Filter(meta) {
			bundle.Assets = append(bundle.Assets, CollectedAsset{
				Meta:       meta,
				SourcePath: snapPath,
				IsSnapshot: true,
			})
		}
	}

	// 2. Walk the rest of DataDir (using symlink-resolved walkRoot while preserving logical absDir).
	err = filepath.WalkDir(walkRoot, func(fullPath string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if fullPath == walkRoot {
			return nil
		}
		relFS, err := filepath.Rel(walkRoot, fullPath)
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(relFS)

		if isAlwaysExcluded(rel, d.IsDir()) {
			bundle.ExcludedCount++
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if opts.ExcludeImported && rel == "imported" {
				bundle.ExcludedCount++
				return filepath.SkipDir
			}
			if opts.ExcludeSecrets && rel == "providers/backups" {
				bundle.ExcludedCount++
				return filepath.SkipDir
			}
			return nil
		}

		// Skip unix domain sockets, FIFOs, device nodes, etc.
		fType := d.Type()
		if !fType.IsRegular() && fType&fs.ModeSymlink == 0 {
			bundle.ExcludedCount++
			return nil
		}

		cat := classifyAsset(rel)
		if opts.ExcludeImported && cat == CategoryImported {
			bundle.ExcludedCount++
			return nil
		}
		if opts.ExcludeSecrets && isSecretOnlyFile(rel) {
			bundle.ExcludedCount++
			return nil
		}

		linfo, err := os.Lstat(fullPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}

		if linfo.Mode()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(fullPath)
			if err != nil {
				return fmt.Errorf("readlink %q: %w", rel, err)
			}
			if !isSafeSymlinkTarget(rel, target) {
				bundle.ExcludedCount++
				return nil
			}
			meta := AssetMeta{
				RelPath:    rel,
				Kind:       AssetSymlink,
				Category:   cat,
				Mode:       uint32(linfo.Mode().Perm()),
				Size:       0,
				ModTimeNS:  linfo.ModTime().UTC().UnixNano(),
				LinkTarget: target,
			}
			if opts.Filter != nil && !opts.Filter(meta) {
				bundle.ExcludedCount++
				return nil
			}
			bundle.Assets = append(bundle.Assets, CollectedAsset{
				Meta:       meta,
				SourcePath: fullPath,
			})
			return nil
		}

		var inline []byte
		size := linfo.Size()
		if opts.ExcludeSecrets && (rel == "config.json" || rel == "providers.json") {
			raw, rErr := os.ReadFile(fullPath)
			if rErr != nil {
				return rErr
			}
			redacted, redErr := redactJSONSecrets(rel, raw)
			if redErr != nil {
				return fmt.Errorf("redact secrets from %q: %w", rel, redErr)
			}
			inline = redacted
			size = int64(len(inline))
		}

		meta := AssetMeta{
			RelPath:   rel,
			Kind:      AssetFile,
			Category:  cat,
			Mode:      uint32(linfo.Mode().Perm()),
			Size:      size,
			ModTimeNS: linfo.ModTime().UTC().UnixNano(),
		}
		if opts.Filter != nil && !opts.Filter(meta) {
			bundle.ExcludedCount++
			return nil
		}
		bundle.Assets = append(bundle.Assets, CollectedAsset{
			Meta:       meta,
			SourcePath: fullPath,
			InlineData: inline,
			IsSnapshot: len(inline) > 0,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(bundle.Assets, func(i, j int) bool {
		return bundle.Assets[i].Meta.RelPath < bundle.Assets[j].Meta.RelPath
	})

	cleanupOnErr = false
	return bundle, nil
}

func snapshotSQLiteHot(ctx context.Context, srcPath, dstPath string) (int, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(15000)", srcPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return 0, fmt.Errorf("open sqlite %q: %w", srcPath, err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	var schemaVer int
	_ = db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&schemaVer)

	escaped := strings.ReplaceAll(dstPath, "'", "''")
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`VACUUM INTO '%s'`, escaped)); err != nil {
		return 0, fmt.Errorf("vacuum into %q: %w", dstPath, err)
	}
	return schemaVer, nil
}

func isAlwaysExcluded(rel string, isDir bool) bool {
	if isDir {
		switch rel {
		case "worktrees", "upgrades", "router/scratch", ".backup-exports", ".backup-imports":
			return true
		}
		base := path.Base(rel)
		if strings.HasPrefix(base, ".pre-restore-") ||
			strings.HasPrefix(base, ".backup-tmp-") ||
			strings.HasPrefix(base, ".restore-staging-") {
			return true
		}
		return false
	}
	switch rel {
	case "axon.db", "axon.db-wal", "axon.db-shm", "axon.db-journal",
		"axond.pid", "axond.sock", "axond.log",
		"upgrade.log", "upgrade_status.json", "upgrade_target.json",
		"backup_cache.json", "backup_runs.json":
		return true
	}
	if strings.HasPrefix(rel, "worktrees/") ||
		strings.HasPrefix(rel, "upgrades/") ||
		strings.HasPrefix(rel, "router/scratch/") ||
		strings.HasPrefix(rel, ".backup-exports/") ||
		strings.HasPrefix(rel, ".backup-imports/") {
		return true
	}
	// Exclude top-level lock files and transient temp files.
	if !strings.Contains(rel, "/") && strings.HasSuffix(rel, ".lock") {
		return true
	}
	base := path.Base(rel)
	if strings.HasPrefix(base, ".axon-backup-") && strings.HasSuffix(base, ".tmp") {
		return true
	}
	if strings.HasPrefix(base, "backup_cache.json.") {
		return true
	}
	return false
}

func classifyAsset(rel string) AssetCategory {
	if rel == "imported" || strings.HasPrefix(rel, "imported/") {
		return CategoryImported
	}
	if rel == "sessions" || strings.HasPrefix(rel, "sessions/") {
		return CategorySessions
	}
	if isSecretOnlyFile(rel) || rel == "providers.json" || rel == "providers_state.json" || strings.HasPrefix(rel, "providers/") {
		return CategorySecrets
	}
	return CategoryCore
}

func isSecretOnlyFile(rel string) bool {
	switch rel {
	case "providers.env", "feishu_user_token.json", "backup_targets.json":
		return true
	}
	return rel == "providers/backups" || strings.HasPrefix(rel, "providers/backups/")
}

func isSafeSymlinkTarget(relPath, target string) bool {
	if target == "" || filepath.IsAbs(target) || strings.HasPrefix(target, "/") || strings.ContainsRune(target, '\x00') {
		return false
	}
	resolved := path.Clean(path.Join(path.Dir(relPath), filepath.ToSlash(target)))
	return resolved != ".." && !strings.HasPrefix(resolved, "../")
}

type deferredSymlink struct {
	RelPath    string
	LinkTarget string
}

// verifyNoSymlinkAncestors ensures none of the parent directory components of rel inside stagingDir
// is a symlink (preventing symlink-directed writes outside stagingDir).
func verifyNoSymlinkAncestors(stagingDir, rel string) error {
	parts := strings.Split(rel, "/")
	cur := stagingDir
	for i := 0; i < len(parts)-1; i++ {
		cur = filepath.Join(cur, parts[i])
		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("restore path %q traverses symlink parent %q", rel, strings.Join(parts[:i+1], "/"))
		}
		if !info.IsDir() {
			return fmt.Errorf("restore path %q conflicts with non-directory parent %q", rel, strings.Join(parts[:i+1], "/"))
		}
	}
	return nil
}

// restoreDeferredSymlinks creates all symlinks AFTER regular files have been restored,
// rejecting symlink chains/cycles that escape stagingDir or collide with regular files/dirs.
func restoreDeferredSymlinks(stagingDir string, links []deferredSymlink) error {
	if len(links) == 0 {
		return nil
	}
	linkMap := make(map[string]string, len(links))
	for _, l := range links {
		if !isSafeSymlinkTarget(l.RelPath, l.LinkTarget) {
			return fmt.Errorf("unsafe symlink %q -> %q", l.RelPath, l.LinkTarget)
		}
		if _, dup := linkMap[l.RelPath]; dup {
			return fmt.Errorf("duplicate symlink path %q", l.RelPath)
		}
		linkMap[l.RelPath] = filepath.ToSlash(l.LinkTarget)
	}
	// Validate multi-hop symlink resolution lexically against the full symlink graph first.
	for _, l := range links {
		if err := verifySymlinkGraphSafe(l.RelPath, linkMap); err != nil {
			return err
		}
	}

	absStage, err := filepath.EvalSymlinks(stagingDir)
	if err != nil {
		absStage, err = filepath.Abs(stagingDir)
		if err != nil {
			return err
		}
	}

	for _, l := range links {
		if err := verifyNoSymlinkAncestors(stagingDir, l.RelPath); err != nil {
			return err
		}
		dst := filepath.Join(stagingDir, filepath.FromSlash(l.RelPath))
		if _, err := os.Lstat(dst); err == nil {
			return fmt.Errorf("symlink %q conflicts with existing restored entry", l.RelPath)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.Symlink(l.LinkTarget, dst); err != nil {
			return fmt.Errorf("restore symlink %q: %w", l.RelPath, err)
		}
	}

	// Post-creation OS-level verification: any symlink whose target resolves must remain strictly inside stagingDir.
	for _, l := range links {
		dst := filepath.Join(stagingDir, filepath.FromSlash(l.RelPath))
		if resolved, err := filepath.EvalSymlinks(dst); err == nil {
			rel, rErr := filepath.Rel(absStage, resolved)
			if rErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("symlink %q resolves outside restore directory (%q)", l.RelPath, resolved)
			}
		}
	}
	return nil
}

// verifySymlinkGraphSafe walks multi-hop relative symlinks to ensure no chain or cycle escapes staging root.
func verifySymlinkGraphSafe(startRel string, linkMap map[string]string) error {
	cur := startRel
	for hop := 0; hop < 32; hop++ {
		target, ok := linkMap[cur]
		if !ok {
			return nil
		}
		if target == "" || strings.HasPrefix(target, "/") {
			return fmt.Errorf("unsafe symlink %q -> %q", cur, target)
		}
		// Resolve component by component so intermediate symlinks are expanded too.
		base := path.Dir(cur)
		if base == "." {
			base = ""
		}
		parts := strings.Split(target, "/")
		var stack []string
		if base != "" {
			stack = append(stack, strings.Split(base, "/")...)
		}
		expanded := false
		for i, seg := range parts {
			if seg == "" || seg == "." {
				continue
			}
			if seg == ".." {
				if len(stack) == 0 {
					return fmt.Errorf("symlink chain from %q escapes backup root", startRel)
				}
				stack = stack[:len(stack)-1]
				continue
			}
			stack = append(stack, seg)
			prefix := strings.Join(stack, "/")
			if nextTarget, isLink := linkMap[prefix]; isLink {
				// Combine nextTarget with remaining suffix and continue outer hop loop.
				rem := strings.Join(parts[i+1:], "/")
				if rem == "" {
					cur = prefix
				} else {
					// Validate intermediate symlink itself, then step into its target + suffix.
					if !isSafeSymlinkTarget(prefix, nextTarget) {
						return fmt.Errorf("symlink chain from %q traverses unsafe link %q -> %q", startRel, prefix, nextTarget)
					}
					nextBase := path.Dir(prefix)
					combined := path.Clean(path.Join(nextBase, nextTarget, rem))
					if combined == ".." || strings.HasPrefix(combined, "../") {
						return fmt.Errorf("symlink chain from %q escapes backup root via %q", startRel, prefix)
					}
					cur = combined
				}
				expanded = true
				break
			}
		}
		if !expanded {
			return nil
		}
	}
	return fmt.Errorf("symlink loop or excessive depth starting at %q", startRel)
}

func validateRestoreRelPath(rel string) (string, error) {
	if strings.ContainsRune(rel, '\x00') {
		return "", fmt.Errorf("invalid path with null byte")
	}
	slash := strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/")
	if slash == "" || strings.HasPrefix(slash, "/") {
		return "", fmt.Errorf("invalid absolute or empty restore path %q", rel)
	}
	if len(slash) >= 2 && slash[1] == ':' {
		return "", fmt.Errorf("invalid drive-qualified restore path %q", rel)
	}
	clean := path.Clean(slash)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("restore path escapes target directory: %q", rel)
	}
	return clean, nil
}

// redactJSONSecrets strips sensitive credentials recursively from config.json / providers.json.
// Fails closed if JSON cannot be parsed so plaintext credentials are never leaked on --exclude-secrets.
func redactJSONSecrets(rel string, raw []byte) ([]byte, error) {
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse %q for secret redaction (refusing to export raw file): %w", rel, err)
	}
	scrubSecretFields(doc)
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func scrubSecretFields(v any) {
	switch node := v.(type) {
	case map[string]any:
		for k, val := range node {
			low := strings.ToLower(k)
			switch low {
			case "api_key", "admin_token", "app_secret", "secret_key", "access_token", "refresh_token", "token":
				if _, isStr := val.(string); isStr {
					delete(node, k)
					continue
				}
			}
			scrubSecretFields(val)
		}
	case []any:
		for _, item := range node {
			scrubSecretFields(item)
		}
	}
}

// PathRemap maps an old host path prefix to a new host path prefix during migration restore.
type PathRemap struct {
	OldPrefix string `json:"old_prefix"`
	NewPrefix string `json:"new_prefix"`
}

// ParsePathRemaps parses CLI `--remap-path old=new` expressions.
func ParsePathRemaps(specs []string) ([]PathRemap, error) {
	var out []PathRemap
	for _, spec := range specs {
		spec = strings.TrimSpace(spec)
		if spec == "" {
			continue
		}
		oldP, newP, ok := strings.Cut(spec, "=")
		if !ok || strings.TrimSpace(oldP) == "" || strings.TrimSpace(newP) == "" {
			return nil, fmt.Errorf("invalid --remap-path %q (expected old_prefix=new_prefix)", spec)
		}
		out = append(out, PathRemap{
			OldPrefix: strings.TrimRight(strings.TrimSpace(oldP), "/"),
			NewPrefix: strings.TrimRight(strings.TrimSpace(newP), "/"),
		})
	}
	// Apply longest prefixes first so specific repo remaps win over broader home dir remaps.
	sort.Slice(out, func(i, j int) bool {
		return len(out[i].OldPrefix) > len(out[j].OldPrefix)
	})
	return out, nil
}

func applyPathRemap(p string, remaps []PathRemap) (string, bool) {
	if p == "" || len(remaps) == 0 {
		return p, false
	}
	for _, r := range remaps {
		if r.OldPrefix == "" {
			continue
		}
		if p == r.OldPrefix {
			return r.NewPrefix, true
		}
		if strings.HasPrefix(p, r.OldPrefix+"/") {
			return r.NewPrefix + p[len(r.OldPrefix):], true
		}
	}
	return p, false
}

// RestoreOptions controls how a snapshot or archive is restored into TargetDataDir.
type RestoreOptions struct {
	TargetDataDir          string
	Passphrase             string
	RequireEncrypted       bool // if true, refuse unencrypted CAS repos (prevents silent downgrade)
	PathRemaps             []PathRemap
	KeepLocalNetworkConfig bool
	ClearStaleWorktrees    bool // default true when migrating (worktrees/ are excluded from backups)
	DryRun                 bool
	Force                  bool // bypass running-daemon safety guard
}

// RestoreReport summarizes what was (or would be, under DryRun) restored.
type RestoreReport struct {
	TargetDataDir         string   `json:"target_data_dir"`
	PreviousBackupDir     string   `json:"previous_backup_dir,omitempty"`
	SourceHostname        string   `json:"source_hostname,omitempty"`
	FilesRestored         int      `json:"files_restored"`
	SymlinksRestored      int      `json:"symlinks_restored"`
	BytesRestored         int64    `json:"bytes_restored"`
	RemappedDBRows        int      `json:"remapped_db_rows,omitempty"`
	ClearedWorktrees      int      `json:"cleared_worktrees,omitempty"`
	ResetRunningSessions  int      `json:"reset_running_sessions,omitempty"`
	PreservedLocalTargets bool     `json:"preserved_local_targets,omitempty"`
	DryRun                bool     `json:"dry_run"`
	Warnings              []string `json:"warnings,omitempty"`
}

// AcquireDaemonLock holds an exclusive advisory flock on <dataDir>/axond.lock while axond runs
// so restore/migration commands reliably detect live daemons regardless of systemd/nohup/direct launch.
func AcquireDaemonLock(dataDir string) (io.Closer, error) {
	absDir := expandHomePath(dataDir)
	if err := os.MkdirAll(absDir, 0o755); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(absDir, "axond.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("axond data dir lock %q already held: %w", lockPath, err)
	}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, 0)
	_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
	return &daemonLockHandle{f: f}, nil
}

type daemonLockHandle struct {
	f *os.File
}

func (h *daemonLockHandle) Close() error {
	if h == nil || h.f == nil {
		return nil
	}
	_ = syscall.Flock(int(h.f.Fd()), syscall.LOCK_UN)
	err := h.f.Close()
	h.f = nil
	return err
}

// CheckDaemonNotRunning verifies no live axond process is actively holding targetDataDir.
// Checks: (1) advisory flock on axond.lock, (2) axond.pid, (3) axond.sock, and
// (4) HTTP /healthz probe against configured daemon.listen_addr matching canonical data_dir.
func CheckDaemonNotRunning(targetDataDir string) error {
	absDir, err := filepath.Abs(expandHomePath(targetDataDir))
	if err != nil {
		absDir = expandHomePath(targetDataDir)
	}
	canonTarget := absDir
	if resolved, rErr := filepath.EvalSymlinks(absDir); rErr == nil {
		canonTarget = resolved
	}

	// 1. Advisory flock check on axond.lock (covers systemd, direct launch, and background daemons).
	lockPath := filepath.Join(absDir, "axond.lock")
	if lf, lErr := os.OpenFile(lockPath, os.O_RDWR, 0o600); lErr == nil {
		flockErr := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if flockErr != nil {
			pidBytes, _ := io.ReadAll(io.LimitReader(lf, 64))
			_ = lf.Close()
			return fmt.Errorf("axond is actively holding data dir lock %q (pid=%s); stop axond before restoring (or pass --force)",
				lockPath, strings.TrimSpace(string(pidBytes)))
		}
		_ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
		_ = lf.Close()
	}

	// 2. PID file check.
	if pidBytes, err := os.ReadFile(filepath.Join(absDir, "axond.pid")); err == nil {
		pidStr := strings.TrimSpace(string(pidBytes))
		if pid, pErr := strconv.Atoi(pidStr); pErr == nil && pid > 0 {
			if err := syscall.Kill(pid, 0); err == nil || errors.Is(err, syscall.EPERM) {
				return fmt.Errorf("axond appears to be running for %q (pid=%d); stop axond before restoring (or pass --force)", absDir, pid)
			}
		}
	}

	// 3. Unix socket check.
	sockPath := filepath.Join(absDir, "axond.sock")
	if _, err := os.Stat(sockPath); err == nil {
		if conn, dErr := net.DialTimeout("unix", sockPath, 200*time.Millisecond); dErr == nil {
			_ = conn.Close()
			return fmt.Errorf("axond socket %q is actively accepting connections; stop axond before restoring (or pass --force)", sockPath)
		}
	}

	// 4. HTTP /healthz probe against configured listen_addr (catches older systemd/direct axond without lockfile).
	if listenAddr := readConfiguredListenAddr(absDir); listenAddr != "" {
		if err := probeHealthzForDataDir(listenAddr, canonTarget); err != nil {
			return err
		}
	}
	return nil
}

func readConfiguredListenAddr(dataDir string) string {
	raw, err := os.ReadFile(filepath.Join(dataDir, "config.json"))
	if err != nil {
		return ""
	}
	var cfg struct {
		Daemon struct {
			ListenAddr string `json:"listen_addr"`
		} `json:"daemon"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return ""
	}
	return strings.TrimSpace(cfg.Daemon.ListenAddr)
}

func probeHealthzForDataDir(listenAddr, canonTarget string) error {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil || port == "" {
		return nil
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	probeURL := fmt.Sprintf("http://%s/healthz", net.JoinHostPort(host, port))
	client := &http.Client{Timeout: 400 * time.Millisecond}
	resp, err := client.Get(probeURL)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var body struct {
		Status  string `json:"status"`
		DataDir string `json:"data_dir"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&body); err != nil {
		return nil
	}
	if body.Status != "ok" || strings.TrimSpace(body.DataDir) == "" {
		return nil
	}
	liveDir, err := filepath.Abs(expandHomePath(body.DataDir))
	if err != nil {
		liveDir = body.DataDir
	}
	if resolved, rErr := filepath.EvalSymlinks(liveDir); rErr == nil {
		liveDir = resolved
	}
	if liveDir == canonTarget {
		return fmt.Errorf("axond is actively serving %q at %s; stop axond before restoring (or pass --force)", canonTarget, probeURL)
	}
	return nil
}

// prepareStagedRestore applies post-restore transforms inside stagingDir BEFORE swapping
// (path remapping, stale worktree cleanup, network config preservation, local backup_targets.json
// preservation, stale running-session reset). Safe to run while axond is still serving.
func prepareStagedRestore(ctx context.Context, stagingDir, sourceDataDir string, opts RestoreOptions, report *RestoreReport) (string, error) {
	targetDir, err := filepath.Abs(expandHomePath(opts.TargetDataDir))
	if err != nil {
		return "", fmt.Errorf("resolve target data dir: %w", err)
	}
	report.TargetDataDir = targetDir

	// Preserve existing target's backup_targets.json if the restored snapshot lacks one,
	// or merge any newly added local target names so `target add -> restore` never loses credentials.
	if preserved, err := mergeLocalTargetsFile(targetDir, stagingDir); err == nil && preserved {
		report.PreservedLocalTargets = true
	}

	// Optionally preserve local machine daemon network config (listen_addr, public_url, ssh_host, etc.).
	if opts.KeepLocalNetworkConfig {
		if err := preserveLocalNetworkConfig(targetDir, stagingDir); err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("preserve local network config: %v", err))
		}
	}

	// Remap paths inside restored config.json if any PathRemaps were supplied.
	if len(opts.PathRemaps) > 0 {
		if err := remapConfigPaths(filepath.Join(stagingDir, "config.json"), opts.PathRemaps); err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("remap config.json paths: %v", err))
		}
	}

	// Apply SQLite post-restore transforms (reset running sessions, remap paths, clear stale worktrees).
	stagedDB := filepath.Join(stagingDir, "axon.db")
	if _, err := os.Stat(stagedDB); err == nil {
		remapped, clearedWT, resetRunning, err := transformRestoredSQLite(ctx, stagedDB, sourceDataDir, opts.PathRemaps, opts.ClearStaleWorktrees)
		if err != nil {
			return "", fmt.Errorf("post-restore sqlite transform: %w", err)
		}
		report.RemappedDBRows = remapped
		report.ClearedWorktrees = clearedWT
		report.ResetRunningSessions = resetRunning
	}
	return targetDir, nil
}

// swapStagedRestore atomically moves targetDir -> targetDir.pre-restore-<ts> and stagingDir -> targetDir,
// rolling back automatically if the activation rename fails.
func swapStagedRestore(stagingDir, targetDir string, force bool) (string, error) {
	if !force {
		if err := CheckDaemonNotRunning(targetDir); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(filepath.Dir(targetDir), 0o755); err != nil {
		return "", fmt.Errorf("create target parent dir: %w", err)
	}
	var preRestoreDir string
	if _, statErr := os.Stat(targetDir); statErr == nil {
		preRestoreDir = fmt.Sprintf("%s.pre-restore-%s", targetDir, time.Now().UTC().Format("20060102-150405"))
		if err := os.Rename(targetDir, preRestoreDir); err != nil {
			return "", fmt.Errorf("move existing data dir to %q: %w", preRestoreDir, err)
		}
	}
	if err := os.Rename(stagingDir, targetDir); err != nil {
		// Automatic rollback if swap fails!
		if preRestoreDir != "" {
			_ = os.Rename(preRestoreDir, targetDir)
		}
		return "", fmt.Errorf("activate restored data dir %q: %w", targetDir, err)
	}
	return preRestoreDir, nil
}

// finalizeStagedRestore applies post-restore transforms and atomically swaps stagingDir into targetDataDir.
func finalizeStagedRestore(ctx context.Context, stagingDir, sourceDataDir string, opts RestoreOptions, report *RestoreReport) error {
	targetDir, err := prepareStagedRestore(ctx, stagingDir, sourceDataDir, opts, report)
	if err != nil {
		return err
	}
	preRestoreDir, err := swapStagedRestore(stagingDir, targetDir, opts.Force)
	if err != nil {
		return err
	}
	report.PreviousBackupDir = preRestoreDir
	return nil
}

func mergeLocalTargetsFile(existingDir, stagingDir string) (bool, error) {
	existingPath := filepath.Join(existingDir, "backup_targets.json")
	existingTargets, err := LoadTargets(existingDir)
	if err != nil || len(existingTargets) == 0 {
		return false, nil
	}
	stagedPath := filepath.Join(stagingDir, "backup_targets.json")
	if _, statErr := os.Stat(stagedPath); errors.Is(statErr, os.ErrNotExist) {
		raw, rErr := os.ReadFile(existingPath)
		if rErr != nil {
			return false, rErr
		}
		return true, writeFileAtomic(stagedPath, raw, 0o600)
	}
	stagedTargets, err := LoadTargets(stagingDir)
	if err != nil {
		return false, err
	}
	changed := false
	for name, cfg := range existingTargets {
		if _, exists := stagedTargets[name]; !exists {
			stagedTargets[name] = cfg
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	return true, writeTargetsFile(stagingDir, stagedTargets)
}

func preserveLocalNetworkConfig(existingDir, stagingDir string) error {
	localRaw, err := os.ReadFile(filepath.Join(existingDir, "config.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	stagedPath := filepath.Join(stagingDir, "config.json")
	stagedRaw, err := os.ReadFile(stagedPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var localDoc, stagedDoc map[string]any
	if err := json.Unmarshal(localRaw, &localDoc); err != nil {
		return err
	}
	if err := json.Unmarshal(stagedRaw, &stagedDoc); err != nil {
		return err
	}
	localDaemon, ok := localDoc["daemon"].(map[string]any)
	if !ok {
		return nil
	}
	stagedDaemon, ok := stagedDoc["daemon"].(map[string]any)
	if !ok {
		stagedDaemon = map[string]any{}
		stagedDoc["daemon"] = stagedDaemon
	}
	for _, key := range []string{"listen_addr", "socket_path", "data_dir", "ssh_host", "public_url", "base_path"} {
		if v, exists := localDaemon[key]; exists {
			stagedDaemon[key] = v
		}
	}
	out, err := json.MarshalIndent(stagedDoc, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(stagedPath, append(out, '\n'), 0o600)
}

func remapConfigPaths(cfgPath string, remaps []PathRemap) error {
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	changed := false
	if oc, ok := doc["onecontext"].(map[string]any); ok {
		for _, k := range []string{"vault_dir", "skills_dir"} {
			if s, ok := oc[k].(string); ok {
				if mapped, hit := applyPathRemap(s, remaps); hit {
					oc[k] = mapped
					changed = true
				}
			}
		}
	}
	if !changed {
		return nil
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(cfgPath, append(out, '\n'), 0o600)
}

func transformRestoredSQLite(ctx context.Context, dbPath, sourceDataDir string, remaps []PathRemap, clearWorktrees bool) (remappedRows, clearedWorktrees, resetRunning int, err error) {
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return 0, 0, 0, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, 0, err
	}
	defer tx.Rollback()

	// 1. Reset any sessions that were mid-turn when the hot snapshot was taken.
	if hasTableColumn(ctx, tx, "sessions", "status") {
		res, execErr := tx.ExecContext(ctx, `UPDATE sessions SET status = 'idle' WHERE status = 'running'`)
		if execErr != nil {
			return 0, 0, 0, execErr
		}
		if n, _ := res.RowsAffected(); n > 0 {
			resetRunning = int(n)
		}
	}

	// 2. Clear stale host worktree paths (worktrees/ are excluded from backups).
	if clearWorktrees && hasTableColumn(ctx, tx, "sessions", "worktree_path") {
		oldWTPrefix := ""
		if strings.TrimSpace(sourceDataDir) != "" {
			oldWTPrefix = strings.TrimRight(sourceDataDir, "/") + "/worktrees/"
		}
		rows, qErr := tx.QueryContext(ctx, `SELECT id, worktree_path FROM sessions WHERE worktree_path != ''`)
		if qErr != nil {
			return 0, 0, 0, qErr
		}
		type wtRow struct{ id, wt string }
		var toClear []wtRow
		var toRemap []wtRow
		for rows.Next() {
			var r wtRow
			if err := rows.Scan(&r.id, &r.wt); err != nil {
				_ = rows.Close()
				return 0, 0, 0, err
			}
			isManagedWT := (oldWTPrefix != "" && strings.HasPrefix(r.wt, oldWTPrefix)) ||
				strings.Contains(r.wt, "/.axon/worktrees/")
			if isManagedWT {
				toClear = append(toClear, r)
			} else if mapped, hit := applyPathRemap(r.wt, remaps); hit {
				toRemap = append(toRemap, wtRow{id: r.id, wt: mapped})
			}
		}
		_ = rows.Close()
		for _, r := range toClear {
			if _, err := tx.ExecContext(ctx, `UPDATE sessions SET worktree_path = '' WHERE id = ?`, r.id); err != nil {
				return 0, 0, 0, err
			}
			clearedWorktrees++
		}
		for _, r := range toRemap {
			if _, err := tx.ExecContext(ctx, `UPDATE sessions SET worktree_path = ? WHERE id = ?`, r.wt, r.id); err != nil {
				return 0, 0, 0, err
			}
			remappedRows++
		}
	}

	// 3. Remap project & session paths if --remap-path was provided.
	if len(remaps) > 0 {
		if n, err := remapTablePaths(ctx, tx, "projects", "id", "repo_path", "mounts_json", remaps); err != nil {
			return 0, 0, 0, err
		} else {
			remappedRows += n
		}
		if n, err := remapTablePaths(ctx, tx, "sessions", "id", "repo_path", "mounts_json", remaps); err != nil {
			return 0, 0, 0, err
		} else {
			remappedRows += n
		}
		if hasTableColumn(ctx, tx, "session_summaries", "workdir") {
			rows, qErr := tx.QueryContext(ctx, `SELECT session_id, workdir FROM session_summaries WHERE workdir != ''`)
			if qErr != nil {
				return 0, 0, 0, qErr
			}
			type sumRow struct{ id, wd string }
			var updates []sumRow
			for rows.Next() {
				var r sumRow
				if err := rows.Scan(&r.id, &r.wd); err != nil {
					_ = rows.Close()
					return 0, 0, 0, err
				}
				if mapped, hit := applyPathRemap(r.wd, remaps); hit {
					updates = append(updates, sumRow{id: r.id, wd: mapped})
				}
			}
			_ = rows.Close()
			for _, u := range updates {
				if _, err := tx.ExecContext(ctx, `UPDATE session_summaries SET workdir = ? WHERE session_id = ?`, u.wd, u.id); err != nil {
					return 0, 0, 0, err
				}
				remappedRows++
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, 0, 0, err
	}
	// Checkpoint WAL so the restored axon.db is self-contained before axond opens it.
	_, _ = db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return remappedRows, clearedWorktrees, resetRunning, nil
}

func remapTablePaths(ctx context.Context, tx *sql.Tx, table, idCol, repoCol, mountsCol string, remaps []PathRemap) (int, error) {
	hasRepo := hasTableColumn(ctx, tx, table, repoCol)
	hasMounts := hasTableColumn(ctx, tx, table, mountsCol)
	if !hasRepo && !hasMounts {
		return 0, nil
	}
	query := fmt.Sprintf(`SELECT %s, %s, %s FROM %s`, idCol,
		colOrEmpty(repoCol, hasRepo), colOrEmpty(mountsCol, hasMounts), table)
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return 0, err
	}
	type rec struct {
		id, repo, mounts string
		changed          bool
	}
	var updates []rec
	for rows.Next() {
		var r rec
		if err := rows.Scan(&r.id, &r.repo, &r.mounts); err != nil {
			_ = rows.Close()
			return 0, err
		}
		if hasRepo {
			if mapped, hit := applyPathRemap(r.repo, remaps); hit {
				r.repo = mapped
				r.changed = true
			}
		}
		if hasMounts && r.mounts != "" && r.mounts != "[]" && r.mounts != "null" {
			if mappedJSON, hit := remapMountsJSON(r.mounts, remaps); hit {
				r.mounts = mappedJSON
				r.changed = true
			}
		}
		if r.changed {
			updates = append(updates, r)
		}
	}
	_ = rows.Close()

	for _, u := range updates {
		switch {
		case hasRepo && hasMounts:
			_, err = tx.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET %s = ?, %s = ? WHERE %s = ?`, table, repoCol, mountsCol, idCol), u.repo, u.mounts, u.id)
		case hasRepo:
			_, err = tx.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET %s = ? WHERE %s = ?`, table, repoCol, idCol), u.repo, u.id)
		case hasMounts:
			_, err = tx.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET %s = ? WHERE %s = ?`, table, mountsCol, idCol), u.mounts, u.id)
		}
		if err != nil {
			return 0, err
		}
	}
	return len(updates), nil
}

func colOrEmpty(col string, present bool) string {
	if present {
		return col
	}
	return "''"
}

func remapMountsJSON(raw string, remaps []PathRemap) (string, bool) {
	var items []map[string]any
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return raw, false
	}
	changed := false
	for _, m := range items {
		if p, ok := m["path"].(string); ok {
			if mapped, hit := applyPathRemap(p, remaps); hit {
				m["path"] = mapped
				changed = true
			}
		}
	}
	if !changed {
		return raw, false
	}
	b, err := json.Marshal(items)
	if err != nil {
		return raw, false
	}
	return string(b), true
}

func hasTableColumn(ctx context.Context, tx *sql.Tx, table, column string) bool {
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid        int
			name, ctyp string
			notnull    int
			dflt       sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &ctyp, &notnull, &dflt, &pk); err == nil && name == column {
			return true
		}
	}
	return false
}

// copyFilePreservingTimes writes r to dstPath atomically with mode and mtime restored.
func writeRestoredFile(dstPath string, r io.Reader, mode fs.FileMode, modTimeNS int64) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return 0, err
	}
	if mode == 0 {
		mode = 0o600
	}
	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return 0, err
	}
	n, copyErr := io.Copy(f, r)
	closeErr := f.Close()
	if copyErr != nil {
		return n, copyErr
	}
	if closeErr != nil {
		return n, closeErr
	}
	_ = os.Chmod(dstPath, mode)
	if modTimeNS > 0 {
		t := time.Unix(0, modTimeNS).UTC()
		_ = os.Chtimes(dstPath, t, t)
	}
	return n, nil
}
