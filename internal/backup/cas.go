package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/TyrantLucifer/axon/internal/version"
)

const (
	CASRepoFormatVersion = 1
	DefaultChunkSize     = 2 << 20 // 2 MiB chunks: great dedup for axon.db pages & append-only events.jsonl
	repoConfigKey        = "repo.json"
	latestPointerKey     = "latest.json"
	snapshotsPrefix      = "snapshots/"
	objectsPrefix        = "objects/"
	locksPrefix          = "locks/"
	defaultRepoLockTTL   = 2 * time.Hour
)

var (
	ErrEncryptionMismatch = errors.New("backup target encryption policy does not match remote repo.json")
	ErrRepoLocked         = errors.New("backup repository is locked by a concurrent push or prune operation")
)

type repoLockMarker struct {
	ID        string    `json:"id"`
	Op        string    `json:"op"` // "push" | "prune"
	Hostname  string    `json:"hostname"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// RepoConfig is persisted at `repo.json` inside any BlobStore target.
type RepoConfig struct {
	FormatVersion int        `json:"format_version"`
	CreatedAt     time.Time  `json:"created_at"`
	ChunkSize     int        `json:"chunk_size"`
	Encrypted     bool       `json:"encrypted"`
	KDF           *KDFParams `json:"kdf,omitempty"`
	KeyCheck      []byte     `json:"key_check,omitempty"`
}

// LatestPointer is persisted at `latest.json` for fast snapshot discovery.
type LatestPointer struct {
	SnapshotID  string    `json:"snapshot_id"`
	CreatedAt   time.Time `json:"created_at"`
	Hostname    string    `json:"hostname"`
	AxonVersion string    `json:"axon_version"`
	FileCount   int       `json:"file_count"`
	TotalBytes  int64     `json:"total_bytes"`
}

// ChunkRef references one content-addressed chunk in `objects/<sha[:2]>/<sha>`.
type ChunkRef struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// SnapshotFileEntry describes a file or symlink stored inside a CAS snapshot.
type SnapshotFileEntry struct {
	AssetMeta
	SHA256 string     `json:"sha256,omitempty"`
	Chunks []ChunkRef `json:"chunks,omitempty"`
}

// SnapshotManifest is stored at `snapshots/<id>.json` (encrypted if repo.Encrypted is true).
type SnapshotManifest struct {
	FormatVersion       int                 `json:"format_version"`
	ID                  string              `json:"id"`
	ParentID            string              `json:"parent_id,omitempty"`
	CreatedAt           time.Time           `json:"created_at"`
	Hostname            string              `json:"hostname"`
	SourceDataDir       string              `json:"source_data_dir"`
	AxonVersion         string              `json:"axon_version"`
	SQLiteSchemaVersion int                 `json:"sqlite_schema_version"`
	FileCount           int                 `json:"file_count"`
	SymlinkCount        int                 `json:"symlink_count"`
	TotalBytes          int64               `json:"total_bytes"`
	Entries             []SnapshotFileEntry `json:"entries"`
}

// SnapshotSummary is a lightweight summary returned by ListSnapshots.
type SnapshotSummary struct {
	ID           string    `json:"id"`
	ParentID     string    `json:"parent_id,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	Hostname     string    `json:"hostname"`
	AxonVersion  string    `json:"axon_version"`
	FileCount    int       `json:"file_count"`
	SymlinkCount int       `json:"symlink_count"`
	TotalBytes   int64     `json:"total_bytes"`
}

// PushOptions configures an incremental CAS push to a BlobStore.
type PushOptions struct {
	DataDir     string
	TargetName  string // used as namespace key in local stat-cache
	Encrypt     bool   // used only when initializing a brand-new repo
	Passphrase  string
	ChunkSize   int
	Concurrency int
	Collect     CollectOptions
}

// PushReport summarizes an incremental CAS push.
type PushReport struct {
	SnapshotID      string  `json:"snapshot_id"`
	ParentID        string  `json:"parent_id,omitempty"`
	Encrypted       bool    `json:"encrypted"`
	FileCount       int     `json:"file_count"`
	SymlinkCount    int     `json:"symlink_count"`
	TotalBytes      int64   `json:"total_bytes"`
	CacheHitFiles   int     `json:"cache_hit_files"`
	ChunksTotal     int     `json:"chunks_total"`
	ChunksUploaded  int     `json:"chunks_uploaded"`
	ChunksReused    int     `json:"chunks_reused"`
	BytesUploaded   int64   `json:"bytes_uploaded"`
	ExcludedCount   int     `json:"excluded_count"`
	DurationSeconds float64 `json:"duration_seconds"`
}

// localCacheFile speeds up incremental scans over multi-GB imported/ and sessions/ directories.
type localCacheFile struct {
	Version int                                   `json:"version"`
	Targets map[string]map[string]cachedFileEntry `json:"targets"`
}

type cachedFileEntry struct {
	Size      int64      `json:"size"`
	ModTimeNS int64      `json:"mod_time_ns"`
	SHA256    string     `json:"sha256"`
	Chunks    []ChunkRef `json:"chunks"`
}

// PushSnapshot performs an incremental, content-addressed, optionally encrypted snapshot
// from opts.DataDir into store.
func PushSnapshot(ctx context.Context, st BlobStore, opts PushOptions) (*PushReport, error) {
	started := time.Now()
	if opts.ChunkSize <= 0 {
		opts.ChunkSize = DefaultChunkSize
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = 4
	}

	// Fail fast if a prune operation holds an active write lease on this repository.
	if err := ensureNoConflictingLocks(ctx, st, "prune"); err != nil {
		return nil, err
	}
	snapID := newSnapshotID()
	releaseLock, err := acquireRepoLock(ctx, st, "push", snapID)
	if err != nil {
		return nil, err
	}
	defer releaseLock()
	// Re-check after posting our push lease to narrow the cooperative race window.
	if err := ensureNoConflictingLocks(ctx, st, "prune"); err != nil {
		return nil, err
	}

	repo, km, err := openOrInitRepo(ctx, st, opts.Encrypt, opts.Passphrase, opts.ChunkSize)
	if err != nil {
		return nil, err
	}
	chunkSize := repo.ChunkSize
	if chunkSize <= 0 {
		chunkSize = DefaultChunkSize
	}

	// Read previous latest snapshot ID (optional parent pointer).
	parentID := ""
	if latest, err := readLatestPointer(ctx, st); err == nil {
		parentID = latest.SnapshotID
	}

	// Fetch existing object inventory in one prefix list call to avoid O(N) HEAD requests.
	existingObjs, err := st.List(ctx, objectsPrefix)
	if err != nil {
		return nil, fmt.Errorf("list remote objects: %w", err)
	}
	remoteObjects := make(map[string]struct{}, len(existingObjs))
	for _, o := range existingObjs {
		if hash, ok := objectKeyToHash(o.Key); ok {
			remoteObjects[hash] = struct{}{}
		}
	}

	bundle, err := CollectAssets(ctx, opts.DataDir, opts.Collect)
	if err != nil {
		return nil, err
	}
	defer bundle.Close()

	cacheTargetKey := opts.TargetName
	if cacheTargetKey == "" {
		cacheTargetKey = st.Type()
	}
	cache := loadLocalCache(bundle.DataDir)
	prevTargetCache := cache.Targets[cacheTargetKey]
	if prevTargetCache == nil {
		prevTargetCache = map[string]cachedFileEntry{}
	}
	nextTargetCache := make(map[string]cachedFileEntry, len(bundle.Assets))

	manifest := SnapshotManifest{
		FormatVersion:       ManifestFormatVersion,
		ID:                  snapID,
		ParentID:            parentID,
		CreatedAt:           time.Now().UTC(),
		Hostname:            bundle.Hostname,
		SourceDataDir:       bundle.DataDir,
		AxonVersion:         version.Version,
		SQLiteSchemaVersion: bundle.SQLiteSchemaVersion,
		Entries:             make([]SnapshotFileEntry, 0, len(bundle.Assets)),
	}

	report := &PushReport{
		SnapshotID:    snapID,
		ParentID:      parentID,
		Encrypted:     repo.Encrypted,
		ExcludedCount: bundle.ExcludedCount,
	}

	// Bounded concurrent upload worker pool for new chunks.
	type uploadJob struct {
		hash  string
		plain []byte
	}
	uploadCtx, cancelUpload := context.WithCancel(ctx)
	defer cancelUpload()

	jobsCh := make(chan uploadJob, opts.Concurrency*2)
	var (
		wg             sync.WaitGroup
		uploadErrMu    sync.Mutex
		firstUploadErr error
		bytesMu        sync.Mutex
	)
	recordErr := func(e error) {
		uploadErrMu.Lock()
		if firstUploadErr == nil {
			firstUploadErr = e
			cancelUpload()
		}
		uploadErrMu.Unlock()
	}

	var encKey []byte
	if repo.Encrypted && km != nil {
		encKey = km.Key
	}

	for w := 0; w < opts.Concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			zw, zErr := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
			if zErr != nil {
				recordErr(zErr)
				return
			}
			defer zw.Close()

			for job := range jobsCh {
				if uploadCtx.Err() != nil {
					continue
				}
				payload := zw.EncodeAll(job.plain, nil)
				if len(encKey) > 0 {
					sealed, sErr := SealObject(encKey, payload, []byte("object:"+job.hash))
					if sErr != nil {
						recordErr(fmt.Errorf("encrypt chunk %s: %w", job.hash, sErr))
						continue
					}
					payload = sealed
				}
				key := hashToObjectKey(job.hash)
				if pErr := st.Put(uploadCtx, key, bytes.NewReader(payload), int64(len(payload))); pErr != nil {
					recordErr(fmt.Errorf("upload chunk %s: %w", job.hash, pErr))
					continue
				}
				bytesMu.Lock()
				report.BytesUploaded += int64(len(payload))
				bytesMu.Unlock()
			}
		}()
	}

	var walkErr error
	buf := make([]byte, chunkSize)
	for _, a := range bundle.Assets {
		if uploadCtx.Err() != nil {
			break
		}
		if a.Meta.Kind == AssetSymlink {
			manifest.SymlinkCount++
			manifest.Entries = append(manifest.Entries, SnapshotFileEntry{AssetMeta: a.Meta})
			continue
		}

		// Fast path: check local stat-cache (skipped for fresh snapshots like axon.db).
		if !a.IsSnapshot {
			if cached, ok := prevTargetCache[a.Meta.RelPath]; ok &&
				cached.Size == a.Meta.Size &&
				cached.ModTimeNS == a.Meta.ModTimeNS &&
				allChunksPresent(cached.Chunks, remoteObjects) {
				manifest.FileCount++
				manifest.TotalBytes += cached.Size
				manifest.Entries = append(manifest.Entries, SnapshotFileEntry{
					AssetMeta: a.Meta,
					SHA256:    cached.SHA256,
					Chunks:    cached.Chunks,
				})
				nextTargetCache[a.Meta.RelPath] = cached
				report.CacheHitFiles++
				report.ChunksTotal += len(cached.Chunks)
				report.ChunksReused += len(cached.Chunks)
				continue
			}
		}

		// Stream file into fixed-size chunks, deduplicating against remoteObjects.
		rc, err := openAssetReader(a)
		if err != nil {
			walkErr = fmt.Errorf("open %q: %w", a.Meta.RelPath, err)
			cancelUpload()
			break
		}
		fileHasher := sha256.New()
		var (
			chunks    []ChunkRef
			totalSize int64
		)
		for {
			n, rErr := io.ReadFull(rc, buf)
			if n > 0 {
				chunkData := make([]byte, n)
				copy(chunkData, buf[:n])
				fileHasher.Write(chunkData)
				cSum := sha256.Sum256(chunkData)
				cHash := hex.EncodeToString(cSum[:])
				chunks = append(chunks, ChunkRef{SHA256: cHash, Size: int64(n)})
				totalSize += int64(n)
				report.ChunksTotal++

				if _, exists := remoteObjects[cHash]; exists {
					report.ChunksReused++
				} else {
					remoteObjects[cHash] = struct{}{}
					report.ChunksUploaded++
					select {
					case jobsCh <- uploadJob{hash: cHash, plain: chunkData}:
					case <-uploadCtx.Done():
					}
				}
			}
			if errors.Is(rErr, io.EOF) || errors.Is(rErr, io.ErrUnexpectedEOF) {
				break
			}
			if rErr != nil {
				walkErr = fmt.Errorf("read %q: %w", a.Meta.RelPath, rErr)
				cancelUpload()
				break
			}
		}
		_ = rc.Close()
		if walkErr != nil {
			break
		}

		fileHash := hex.EncodeToString(fileHasher.Sum(nil))
		meta := a.Meta
		meta.Size = totalSize
		manifest.FileCount++
		manifest.TotalBytes += totalSize
		manifest.Entries = append(manifest.Entries, SnapshotFileEntry{
			AssetMeta: meta,
			SHA256:    fileHash,
			Chunks:    chunks,
		})
		if !a.IsSnapshot {
			nextTargetCache[meta.RelPath] = cachedFileEntry{
				Size:      totalSize,
				ModTimeNS: meta.ModTimeNS,
				SHA256:    fileHash,
				Chunks:    chunks,
			}
		}
	}

	close(jobsCh)
	wg.Wait()

	if walkErr != nil {
		return nil, walkErr
	}
	if firstUploadErr != nil {
		return nil, firstUploadErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Re-verify no prune lease started mid-push before committing the snapshot manifest.
	if err := ensureNoConflictingLocks(ctx, st, "prune"); err != nil {
		return nil, err
	}

	// Commit snapshot manifest only after every chunk upload succeeded.
	manifestRaw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	manifestPayload := manifestRaw
	if repo.Encrypted && len(encKey) > 0 {
		manifestPayload, err = SealObject(encKey, manifestRaw, []byte("snapshot:"+snapID))
		if err != nil {
			return nil, fmt.Errorf("encrypt snapshot manifest: %w", err)
		}
	}
	snapKey := snapshotsPrefix + snapID + ".json"
	if err := st.Put(ctx, snapKey, bytes.NewReader(manifestPayload), int64(len(manifestPayload))); err != nil {
		return nil, fmt.Errorf("commit snapshot %q: %w", snapID, err)
	}
	report.BytesUploaded += int64(len(manifestPayload))

	// Update latest.json pointer.
	latest := LatestPointer{
		SnapshotID:  snapID,
		CreatedAt:   manifest.CreatedAt,
		Hostname:    manifest.Hostname,
		AxonVersion: manifest.AxonVersion,
		FileCount:   manifest.FileCount,
		TotalBytes:  manifest.TotalBytes,
	}
	latestRaw, _ := json.MarshalIndent(latest, "", "  ")
	if err := st.Put(ctx, latestPointerKey, bytes.NewReader(latestRaw), int64(len(latestRaw))); err != nil {
		return nil, fmt.Errorf("update latest.json: %w", err)
	}

	// Persist local stat-cache best-effort.
	cache.Targets[cacheTargetKey] = nextTargetCache
	_ = saveLocalCache(bundle.DataDir, cache)

	report.FileCount = manifest.FileCount
	report.SymlinkCount = manifest.SymlinkCount
	report.TotalBytes = manifest.TotalBytes
	report.DurationSeconds = time.Since(started).Seconds()
	return report, nil
}

// ListSnapshots returns all snapshots in st ordered newest-first.
func ListSnapshots(ctx context.Context, st BlobStore, passphrase string) ([]SnapshotSummary, error) {
	return ListSnapshotsChecked(ctx, st, passphrase, false)
}

// ListSnapshotsChecked returns all snapshots ordered newest-first, enforcing requireEncrypted when true.
func ListSnapshotsChecked(ctx context.Context, st BlobStore, passphrase string, requireEncrypted bool) ([]SnapshotSummary, error) {
	repo, km, err := openExistingRepo(ctx, st, passphrase, requireEncrypted)
	if err != nil {
		return nil, err
	}
	objs, err := st.List(ctx, snapshotsPrefix)
	if err != nil {
		return nil, err
	}
	var out []SnapshotSummary
	for _, o := range objs {
		if !strings.HasSuffix(o.Key, ".json") {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(o.Key, snapshotsPrefix), ".json")
		m, err := loadSnapshotManifest(ctx, st, repo, km, id)
		if err != nil {
			return nil, fmt.Errorf("load snapshot %q: %w", id, err)
		}
		out = append(out, SnapshotSummary{
			ID:           m.ID,
			ParentID:     m.ParentID,
			CreatedAt:    m.CreatedAt,
			Hostname:     m.Hostname,
			AxonVersion:  m.AxonVersion,
			FileCount:    m.FileCount,
			SymlinkCount: m.SymlinkCount,
			TotalBytes:   m.TotalBytes,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

// RestoreSnapshot downloads, verifies, decrypts, and atomically restores a CAS snapshot
// ("latest", exact ID, or unique ID prefix) into opts.TargetDataDir.
func RestoreSnapshot(ctx context.Context, st BlobStore, snapshotRef string, opts RestoreOptions) (*RestoreReport, error) {
	stagingDir, targetDir, report, err := downloadAndStageSnapshot(ctx, st, snapshotRef, opts, !opts.DryRun && !opts.Force)
	if err != nil {
		return nil, err
	}
	if opts.DryRun {
		return report, nil
	}
	preRestoreDir, err := swapStagedRestore(stagingDir, targetDir, opts.Force)
	if err != nil {
		_ = os.RemoveAll(stagingDir)
		return nil, err
	}
	report.PreviousBackupDir = preRestoreDir
	return report, nil
}

// StageSnapshotForCutover downloads, verifies, decrypts, and prepares a CAS snapshot into a sibling
// staging directory WITHOUT stopping the live daemon yet.
func StageSnapshotForCutover(ctx context.Context, st BlobStore, snapshotRef string, opts RestoreOptions) (string, *RestoreReport, error) {
	opts.DryRun = false
	stagingDir, _, report, err := downloadAndStageSnapshot(ctx, st, snapshotRef, opts, false)
	if err != nil {
		return "", nil, err
	}
	return stagingDir, report, nil
}

func downloadAndStageSnapshot(ctx context.Context, st BlobStore, snapshotRef string, opts RestoreOptions, checkDaemon bool) (string, string, *RestoreReport, error) {
	repo, km, err := openExistingRepo(ctx, st, opts.Passphrase, opts.RequireEncrypted)
	if err != nil {
		return "", "", nil, err
	}
	snapID, err := resolveSnapshotID(ctx, st, snapshotRef)
	if err != nil {
		return "", "", nil, err
	}
	manifest, err := loadSnapshotManifest(ctx, st, repo, km, snapID)
	if err != nil {
		return "", "", nil, err
	}

	report := &RestoreReport{
		TargetDataDir:  expandHomePath(opts.TargetDataDir),
		SourceHostname: manifest.Hostname,
		DryRun:         opts.DryRun,
	}

	seenPaths := make(map[string]bool, len(manifest.Entries))
	var dryLinks []deferredSymlink
	for _, e := range manifest.Entries {
		cleanRel, err := validateRestoreRelPath(e.RelPath)
		if err != nil {
			return "", "", nil, err
		}
		if seenPaths[cleanRel] {
			return "", "", nil, fmt.Errorf("duplicate snapshot entry %q", cleanRel)
		}
		seenPaths[cleanRel] = true
		if e.Kind == AssetSymlink {
			if !isSafeSymlinkTarget(cleanRel, e.LinkTarget) {
				return "", "", nil, fmt.Errorf("unsafe symlink %q -> %q", cleanRel, e.LinkTarget)
			}
			dryLinks = append(dryLinks, deferredSymlink{RelPath: cleanRel, LinkTarget: e.LinkTarget})
		}
	}
	if opts.DryRun {
		linkMap := make(map[string]string, len(dryLinks))
		for _, l := range dryLinks {
			linkMap[l.RelPath] = filepath.ToSlash(l.LinkTarget)
		}
		for _, l := range dryLinks {
			if err := verifySymlinkGraphSafe(l.RelPath, linkMap); err != nil {
				return "", "", nil, err
			}
		}
		for _, e := range manifest.Entries {
			if e.Kind == AssetSymlink {
				report.SymlinksRestored++
			} else {
				report.FilesRestored++
				report.BytesRestored += e.Size
			}
		}
		return "", "", report, nil
	}

	targetAbs, err := filepath.Abs(expandHomePath(opts.TargetDataDir))
	if err != nil {
		return "", "", nil, fmt.Errorf("resolve target data dir: %w", err)
	}
	if checkDaemon {
		if err := CheckDaemonNotRunning(targetAbs); err != nil {
			return "", "", nil, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(targetAbs), 0o755); err != nil {
		return "", "", nil, fmt.Errorf("create target parent dir: %w", err)
	}
	stagingDir, err := os.MkdirTemp(filepath.Dir(targetAbs), ".axon-restore-staging-*")
	if err != nil {
		return "", "", nil, fmt.Errorf("create restore staging dir: %w", err)
	}
	keepStage := false
	defer func() {
		if !keepStage {
			_ = os.RemoveAll(stagingDir)
		}
	}()

	var encKey []byte
	if repo.Encrypted && km != nil {
		encKey = km.Key
	}

	zr, err := zstd.NewReader(nil)
	if err != nil {
		return "", "", nil, err
	}
	defer zr.Close()

	var deferredLinks []deferredSymlink
	for _, e := range manifest.Entries {
		if err := ctx.Err(); err != nil {
			return "", "", nil, err
		}
		rel, err := validateRestoreRelPath(e.RelPath)
		if err != nil {
			return "", "", nil, err
		}

		if e.Kind == AssetSymlink {
			deferredLinks = append(deferredLinks, deferredSymlink{
				RelPath:    rel,
				LinkTarget: e.LinkTarget,
			})
			report.SymlinksRestored++
			continue
		}

		if err := verifyNoSymlinkAncestors(stagingDir, rel); err != nil {
			return "", "", nil, err
		}
		dst := filepath.Join(stagingDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", "", nil, err
		}
		mode := fs.FileMode(e.Mode).Perm()
		if mode == 0 {
			mode = 0o600
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			return "", "", nil, fmt.Errorf("create %q: %w", rel, err)
		}
		fileHasher := sha256.New()
		var written int64
		for _, cref := range e.Chunks {
			plain, err := fetchAndVerifyChunk(ctx, st, zr, encKey, cref.SHA256)
			if err != nil {
				_ = f.Close()
				return "", "", nil, fmt.Errorf("restore %q chunk %s: %w", rel, cref.SHA256, err)
			}
			if _, err := f.Write(plain); err != nil {
				_ = f.Close()
				return "", "", nil, fmt.Errorf("write %q: %w", rel, err)
			}
			fileHasher.Write(plain)
			written += int64(len(plain))
		}
		if err := f.Close(); err != nil {
			return "", "", nil, err
		}
		_ = os.Chmod(dst, mode)
		if e.ModTimeNS > 0 {
			t := time.Unix(0, e.ModTimeNS).UTC()
			_ = os.Chtimes(dst, t, t)
		}
		gotFileHash := hex.EncodeToString(fileHasher.Sum(nil))
		if e.SHA256 != "" && gotFileHash != e.SHA256 {
			return "", "", nil, fmt.Errorf("file checksum mismatch for %q (got %s, want %s)", rel, gotFileHash, e.SHA256)
		}
		report.FilesRestored++
		report.BytesRestored += written
	}

	if err := restoreDeferredSymlinks(stagingDir, deferredLinks); err != nil {
		return "", "", nil, err
	}

	targetDir, err := prepareStagedRestore(ctx, stagingDir, manifest.SourceDataDir, opts, report)
	if err != nil {
		return "", "", nil, err
	}
	keepStage = true
	return stagingDir, targetDir, report, nil
}

// VerifyReport summarizes integrity verification across a CAS repository.
type VerifyReport struct {
	SnapshotsChecked int      `json:"snapshots_checked"`
	ChunksReferenced int      `json:"chunks_referenced"`
	ChunksPresent    int      `json:"chunks_present"`
	ChunksVerified   int      `json:"chunks_verified"`
	MissingChunks    []string `json:"missing_chunks,omitempty"`
	CorruptChunks    []string `json:"corrupt_chunks,omitempty"`
	OK               bool     `json:"ok"`
}

// VerifyRepo validates all snapshots and verifies that every referenced chunk exists
// (and, when readData is true, downloads, decrypts, decompresses, and SHA-256 verifies every chunk).
func VerifyRepo(ctx context.Context, st BlobStore, passphrase string, readData bool) (*VerifyReport, error) {
	return VerifyRepoChecked(ctx, st, passphrase, readData, false)
}

// VerifyRepoChecked validates a CAS repo while optionally enforcing requireEncrypted.
func VerifyRepoChecked(ctx context.Context, st BlobStore, passphrase string, readData, requireEncrypted bool) (*VerifyReport, error) {
	repo, km, err := openExistingRepo(ctx, st, passphrase, requireEncrypted)
	if err != nil {
		return nil, err
	}
	snapObjs, err := st.List(ctx, snapshotsPrefix)
	if err != nil {
		return nil, err
	}
	existingObjs, err := st.List(ctx, objectsPrefix)
	if err != nil {
		return nil, err
	}
	presentSet := make(map[string]struct{}, len(existingObjs))
	for _, o := range existingObjs {
		if h, ok := objectKeyToHash(o.Key); ok {
			presentSet[h] = struct{}{}
		}
	}

	referenced := map[string]struct{}{}
	report := &VerifyReport{
		ChunksPresent: len(presentSet),
	}
	for _, o := range snapObjs {
		if !strings.HasSuffix(o.Key, ".json") {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(o.Key, snapshotsPrefix), ".json")
		m, err := loadSnapshotManifest(ctx, st, repo, km, id)
		if err != nil {
			return nil, fmt.Errorf("verify snapshot %q: %w", id, err)
		}
		report.SnapshotsChecked++
		for _, e := range m.Entries {
			for _, c := range e.Chunks {
				referenced[c.SHA256] = struct{}{}
			}
		}
	}
	report.ChunksReferenced = len(referenced)

	var encKey []byte
	if repo.Encrypted && km != nil {
		encKey = km.Key
	}
	var zr *zstd.Decoder
	if readData {
		zr, err = zstd.NewReader(nil)
		if err != nil {
			return nil, err
		}
		defer zr.Close()
	}

	for hash := range referenced {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if _, ok := presentSet[hash]; !ok {
			report.MissingChunks = append(report.MissingChunks, hash)
			continue
		}
		if readData {
			if _, err := fetchAndVerifyChunk(ctx, st, zr, encKey, hash); err != nil {
				report.CorruptChunks = append(report.CorruptChunks, fmt.Sprintf("%s: %v", hash, err))
				continue
			}
			report.ChunksVerified++
		}
	}
	sort.Strings(report.MissingChunks)
	sort.Strings(report.CorruptChunks)
	report.OK = len(report.MissingChunks) == 0 && len(report.CorruptChunks) == 0
	return report, nil
}

// PrunePolicy configures snapshot retention before orphan chunk garbage collection.
type PrunePolicy struct {
	KeepLast         int  // Always keep the N most recent snapshots
	KeepDaily        int  // Keep the newest snapshot for each of the last N distinct UTC days
	KeepWeekly       int  // Keep the newest snapshot for each of the last N distinct ISO weeks
	DryRun           bool // Compute plan without deleting anything
	RequireEncrypted bool // Refuse unencrypted repo when target expects encryption
}

// PruneReport summarizes snapshot retention pruning and unreferenced chunk GC.
type PruneReport struct {
	KeptSnapshots    []string `json:"kept_snapshots"`
	DeletedSnapshots []string `json:"deleted_snapshots"`
	DeletedChunks    int      `json:"deleted_chunks"`
	ReclaimedBytes   int64    `json:"reclaimed_bytes"`
	DryRun           bool     `json:"dry_run"`
}

// PruneRepo applies policy to snapshots in st and garbage-collects unreferenced chunks.
// Cooperatively locks against concurrent push/prune runs so in-flight uncommitted chunks are never deleted.
func PruneRepo(ctx context.Context, st BlobStore, passphrase string, policy PrunePolicy) (*PruneReport, error) {
	if policy.KeepLast <= 0 && policy.KeepDaily <= 0 && policy.KeepWeekly <= 0 {
		return nil, errors.New("prune requires at least one positive retention rule (--keep-last, --keep-daily, or --keep-weekly)")
	}
	if !policy.DryRun {
		if err := ensureNoConflictingLocks(ctx, st, "push"); err != nil {
			return nil, err
		}
		if err := ensureNoConflictingLocks(ctx, st, "prune"); err != nil {
			return nil, err
		}
		pruneLockID := newSnapshotID()
		releaseLock, err := acquireRepoLock(ctx, st, "prune", pruneLockID)
		if err != nil {
			return nil, err
		}
		defer releaseLock()
		if err := ensureNoConflictingLocks(ctx, st, "push"); err != nil {
			return nil, err
		}
	}
	repo, km, err := openExistingRepo(ctx, st, passphrase, policy.RequireEncrypted)
	if err != nil {
		return nil, err
	}
	snaps, err := ListSnapshotsChecked(ctx, st, passphrase, policy.RequireEncrypted)
	if err != nil {
		return nil, err
	}
	keepSet := selectSnapshotsToKeep(snaps, policy)

	report := &PruneReport{DryRun: policy.DryRun}
	liveChunks := map[string]struct{}{}
	var newestKept *SnapshotSummary
	for i := range snaps {
		s := snaps[i]
		if keepSet[s.ID] {
			report.KeptSnapshots = append(report.KeptSnapshots, s.ID)
			if newestKept == nil {
				cp := s
				newestKept = &cp
			}
			m, err := loadSnapshotManifest(ctx, st, repo, km, s.ID)
			if err != nil {
				return nil, fmt.Errorf("load kept snapshot %q: %w", s.ID, err)
			}
			for _, e := range m.Entries {
				for _, c := range e.Chunks {
					liveChunks[c.SHA256] = struct{}{}
				}
			}
		} else {
			report.DeletedSnapshots = append(report.DeletedSnapshots, s.ID)
		}
	}

	if !policy.DryRun {
		// Re-check for any push lease right before deleting snapshots or orphan chunks.
		if err := ensureNoConflictingLocks(ctx, st, "push"); err != nil {
			return nil, err
		}
		for _, id := range report.DeletedSnapshots {
			if err := st.Delete(ctx, snapshotsPrefix+id+".json"); err != nil {
				return nil, fmt.Errorf("delete snapshot %q: %w", id, err)
			}
		}
		// Keep latest.json pointing to the newest retained snapshot if any.
		if newestKept != nil {
			latestRaw, _ := json.MarshalIndent(LatestPointer{
				SnapshotID:  newestKept.ID,
				CreatedAt:   newestKept.CreatedAt,
				Hostname:    newestKept.Hostname,
				AxonVersion: newestKept.AxonVersion,
				FileCount:   newestKept.FileCount,
				TotalBytes:  newestKept.TotalBytes,
			}, "", "  ")
			_ = st.Put(ctx, latestPointerKey, bytes.NewReader(latestRaw), int64(len(latestRaw)))
		}
	}

	allObjs, err := st.List(ctx, objectsPrefix)
	if err != nil {
		return nil, err
	}
	for _, o := range allObjs {
		hash, ok := objectKeyToHash(o.Key)
		if !ok {
			continue
		}
		if _, live := liveChunks[hash]; live {
			continue
		}
		report.DeletedChunks++
		report.ReclaimedBytes += o.Size
		if !policy.DryRun {
			if err := st.Delete(ctx, o.Key); err != nil {
				return nil, fmt.Errorf("gc orphan chunk %s: %w", hash, err)
			}
		}
	}
	return report, nil
}

func selectSnapshotsToKeep(snaps []SnapshotSummary, p PrunePolicy) map[string]bool {
	keep := map[string]bool{}
	dailySeen := map[string]bool{}
	weeklySeen := map[string]bool{}
	for i, s := range snaps {
		if p.KeepLast > 0 && i < p.KeepLast {
			keep[s.ID] = true
		}
		dayKey := s.CreatedAt.UTC().Format("2006-01-02")
		if p.KeepDaily > 0 && !dailySeen[dayKey] && len(dailySeen) < p.KeepDaily {
			dailySeen[dayKey] = true
			keep[s.ID] = true
		}
		yr, wk := s.CreatedAt.UTC().ISOWeek()
		weekKey := fmt.Sprintf("%04d-W%02d", yr, wk)
		if p.KeepWeekly > 0 && !weeklySeen[weekKey] && len(weeklySeen) < p.KeepWeekly {
			weeklySeen[weekKey] = true
			keep[s.ID] = true
		}
	}
	return keep
}

func openOrInitRepo(ctx context.Context, st BlobStore, encrypt bool, passphrase string, chunkSize int) (RepoConfig, *KeyMaterial, error) {
	repo, km, err := openExistingRepo(ctx, st, passphrase, encrypt)
	if err == nil {
		// Also refuse silently pushing to an encrypted repo when target expects unencrypted (explicit config mismatch).
		if repo.Encrypted != encrypt {
			return RepoConfig{}, nil, fmt.Errorf("%w: target encrypted=%v, remote repo.json encrypted=%v", ErrEncryptionMismatch, encrypt, repo.Encrypted)
		}
		return repo, km, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return RepoConfig{}, nil, err
	}
	// Initialize new CAS repository.
	if chunkSize <= 0 {
		chunkSize = DefaultChunkSize
	}
	newRepo := RepoConfig{
		FormatVersion: CASRepoFormatVersion,
		CreatedAt:     time.Now().UTC(),
		ChunkSize:     chunkSize,
		Encrypted:     encrypt,
	}
	var newKM *KeyMaterial
	if encrypt {
		newKM, err = NewKeyMaterial(passphrase)
		if err != nil {
			return RepoConfig{}, nil, err
		}
		kdfCopy := newKM.KDF
		newRepo.KDF = &kdfCopy
		newRepo.KeyCheck = newKM.Check
	}
	raw, err := json.MarshalIndent(newRepo, "", "  ")
	if err != nil {
		return RepoConfig{}, nil, err
	}
	if err := st.Put(ctx, repoConfigKey, bytes.NewReader(raw), int64(len(raw))); err != nil {
		return RepoConfig{}, nil, fmt.Errorf("initialize repo.json: %w", err)
	}
	return newRepo, newKM, nil
}

func openExistingRepo(ctx context.Context, st BlobStore, passphrase string, requireEncrypted bool) (RepoConfig, *KeyMaterial, error) {
	rc, err := st.Get(ctx, repoConfigKey)
	if err != nil {
		return RepoConfig{}, nil, err
	}
	raw, rErr := io.ReadAll(rc)
	_ = rc.Close()
	if rErr != nil {
		return RepoConfig{}, nil, fmt.Errorf("read repo.json: %w", rErr)
	}
	var repo RepoConfig
	if err := json.Unmarshal(raw, &repo); err != nil {
		return RepoConfig{}, nil, fmt.Errorf("parse repo.json: %w", err)
	}
	if repo.FormatVersion != CASRepoFormatVersion {
		return RepoConfig{}, nil, fmt.Errorf("unsupported backup repo format version %d", repo.FormatVersion)
	}
	if requireEncrypted && !repo.Encrypted {
		return RepoConfig{}, nil, fmt.Errorf("%w: target requires encryption, but remote repo.json is unencrypted (refusing silent downgrade)", ErrEncryptionMismatch)
	}
	if !repo.Encrypted {
		return repo, nil, nil
	}
	if repo.KDF == nil {
		return RepoConfig{}, nil, errors.New("encrypted repo.json missing KDF parameters")
	}
	km, err := DeriveKeyMaterial(passphrase, *repo.KDF)
	if err != nil {
		return RepoConfig{}, nil, err
	}
	if !km.VerifyCheck(repo.KeyCheck) {
		return RepoConfig{}, nil, ErrInvalidPassphrase
	}
	return repo, km, nil
}

func acquireRepoLock(ctx context.Context, st BlobStore, op, id string) (func(), error) {
	now := time.Now().UTC()
	host, _ := os.Hostname()
	marker := repoLockMarker{
		ID:        id,
		Op:        op,
		Hostname:  host,
		CreatedAt: now,
		ExpiresAt: now.Add(defaultRepoLockTTL),
	}
	raw, err := json.Marshal(marker)
	if err != nil {
		return nil, err
	}
	key := fmt.Sprintf("%s%s-%s.lock", locksPrefix, op, id)
	if err := st.Put(ctx, key, bytes.NewReader(raw), int64(len(raw))); err != nil {
		return nil, fmt.Errorf("acquire repo %s lock: %w", op, err)
	}
	return func() {
		relCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = st.Delete(relCtx, key)
	}, nil
}

func ensureNoConflictingLocks(ctx context.Context, st BlobStore, conflictOp string) error {
	prefix := locksPrefix + conflictOp + "-"
	objs, err := st.List(ctx, prefix)
	if err != nil {
		return fmt.Errorf("check repo locks (%s): %w", conflictOp, err)
	}
	now := time.Now().UTC()
	for _, o := range objs {
		if !strings.HasSuffix(o.Key, ".lock") {
			continue
		}
		rc, gErr := st.Get(ctx, o.Key)
		if gErr != nil {
			if errors.Is(gErr, ErrNotFound) {
				continue
			}
			return fmt.Errorf("read repo lock %q: %w", o.Key, gErr)
		}
		raw, rErr := io.ReadAll(io.LimitReader(rc, 64*1024))
		_ = rc.Close()
		if rErr != nil {
			return fmt.Errorf("read repo lock %q: %w", o.Key, rErr)
		}
		var m repoLockMarker
		if err := json.Unmarshal(raw, &m); err != nil {
			// Unparseable lock file: fail closed if recently modified.
			if o.ModTime.IsZero() || now.Sub(o.ModTime) < defaultRepoLockTTL {
				return fmt.Errorf("%w: unreadable lock %q", ErrRepoLocked, o.Key)
			}
			continue
		}
		if m.ExpiresAt.IsZero() || now.Before(m.ExpiresAt) {
			return fmt.Errorf("%w: active %s lock %q (host=%s, expires=%s)",
				ErrRepoLocked, m.Op, o.Key, m.Hostname, m.ExpiresAt.Format(time.RFC3339))
		}
	}
	return nil
}

func readLatestPointer(ctx context.Context, st BlobStore) (LatestPointer, error) {
	rc, err := st.Get(ctx, latestPointerKey)
	if err != nil {
		return LatestPointer{}, err
	}
	raw, rErr := io.ReadAll(rc)
	_ = rc.Close()
	if rErr != nil {
		return LatestPointer{}, rErr
	}
	var lp LatestPointer
	if err := json.Unmarshal(raw, &lp); err != nil {
		return LatestPointer{}, err
	}
	return lp, nil
}

func resolveSnapshotID(ctx context.Context, st BlobStore, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.EqualFold(ref, "latest") {
		if lp, err := readLatestPointer(ctx, st); err == nil && lp.SnapshotID != "" {
			return lp.SnapshotID, nil
		}
		objs, err := st.List(ctx, snapshotsPrefix)
		if err != nil {
			return "", err
		}
		var ids []string
		for _, o := range objs {
			if strings.HasSuffix(o.Key, ".json") {
				ids = append(ids, strings.TrimSuffix(strings.TrimPrefix(o.Key, snapshotsPrefix), ".json"))
			}
		}
		if len(ids) == 0 {
			return "", fmt.Errorf("%w: no snapshots found in target", ErrNotFound)
		}
		sort.Strings(ids)
		return ids[len(ids)-1], nil
	}
	// Exact or unique prefix match.
	objs, err := st.List(ctx, snapshotsPrefix)
	if err != nil {
		return "", err
	}
	var matches []string
	for _, o := range objs {
		if !strings.HasSuffix(o.Key, ".json") {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(o.Key, snapshotsPrefix), ".json")
		if id == ref {
			return id, nil
		}
		if strings.HasPrefix(id, ref) {
			matches = append(matches, id)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("ambiguous snapshot prefix %q matches %d snapshots (%s)", ref, len(matches), strings.Join(matches, ", "))
	}
	return "", fmt.Errorf("%w: snapshot %q", ErrNotFound, ref)
}

func loadSnapshotManifest(ctx context.Context, st BlobStore, repo RepoConfig, km *KeyMaterial, id string) (*SnapshotManifest, error) {
	rc, err := st.Get(ctx, snapshotsPrefix+id+".json")
	if err != nil {
		return nil, err
	}
	raw, rErr := io.ReadAll(rc)
	_ = rc.Close()
	if rErr != nil {
		return nil, rErr
	}
	if repo.Encrypted {
		if km == nil {
			return nil, ErrPassphraseRequired
		}
		raw, err = OpenObject(km.Key, raw, []byte("snapshot:"+id))
		if err != nil {
			return nil, err
		}
	}
	var m SnapshotManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse snapshot %q: %w", id, err)
	}
	return &m, nil
}

func fetchAndVerifyChunk(ctx context.Context, st BlobStore, zr *zstd.Decoder, encKey []byte, hash string) ([]byte, error) {
	rc, err := st.Get(ctx, hashToObjectKey(hash))
	if err != nil {
		return nil, err
	}
	raw, rErr := io.ReadAll(rc)
	_ = rc.Close()
	if rErr != nil {
		return nil, rErr
	}
	if len(encKey) > 0 {
		raw, err = OpenObject(encKey, raw, []byte("object:"+hash))
		if err != nil {
			return nil, err
		}
	}
	plain, err := zr.DecodeAll(raw, nil)
	if err != nil {
		return nil, fmt.Errorf("zstd decode chunk %s: %w", hash, err)
	}
	gotSum := sha256.Sum256(plain)
	gotHash := hex.EncodeToString(gotSum[:])
	if gotHash != hash {
		return nil, fmt.Errorf("chunk hash mismatch: got %s want %s", gotHash, hash)
	}
	return plain, nil
}

func hashToObjectKey(hash string) string {
	if len(hash) < 2 {
		return objectsPrefix + hash
	}
	return objectsPrefix + hash[:2] + "/" + hash
}

func objectKeyToHash(key string) (string, bool) {
	if !strings.HasPrefix(key, objectsPrefix) {
		return "", false
	}
	rest := strings.TrimPrefix(key, objectsPrefix)
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || len(parts[1]) != 64 {
		return "", false
	}
	return parts[1], true
}

func newSnapshotID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s", time.Now().UTC().Format("20060102T150405Z"), hex.EncodeToString(b[:]))
}

func allChunksPresent(chunks []ChunkRef, remote map[string]struct{}) bool {
	for _, c := range chunks {
		if _, ok := remote[c.SHA256]; !ok {
			return false
		}
	}
	return true
}

func loadLocalCache(dataDir string) localCacheFile {
	out := localCacheFile{
		Version: 1,
		Targets: map[string]map[string]cachedFileEntry{},
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, "backup_cache.json"))
	if err != nil {
		return out
	}
	var parsed localCacheFile
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Targets == nil {
		return out
	}
	return parsed
}

func saveLocalCache(dataDir string, cache localCacheFile) error {
	cache.Version = 1
	raw, err := json.Marshal(cache)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dataDir, "backup_cache.json"), raw, 0o600)
}
