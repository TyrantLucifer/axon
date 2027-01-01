package backup

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/TyrantLucifer/axon/internal/version"
)

const archiveManifestName = "manifest.json"

// ArchiveManifest is written as the first entry of a single-file `.axon-backup.tar.zst[.enc]` archive.
type ArchiveManifest struct {
	FormatVersion       int          `json:"format_version"`
	CreatedAt           time.Time    `json:"created_at"`
	Hostname            string       `json:"hostname"`
	SourceDataDir       string       `json:"source_data_dir"`
	AxonVersion         string       `json:"axon_version"`
	SQLiteSchemaVersion int          `json:"sqlite_schema_version"`
	FileCount           int          `json:"file_count"`
	SymlinkCount        int          `json:"symlink_count"`
	TotalBytes          int64        `json:"total_bytes"`
	Entries             []AssetEntry `json:"entries"`
}

// AssetEntry records an asset's metadata and SHA-256 checksum inside a manifest.
type AssetEntry struct {
	AssetMeta
	SHA256 string `json:"sha256,omitempty"`
}

// ExportOptions configures single-file offline migration archive creation.
type ExportOptions struct {
	DataDir    string
	OutputPath string
	Encrypt    bool
	Passphrase string
	Collect    CollectOptions
}

// ExportReport summarizes a completed offline archive export.
type ExportReport struct {
	OutputPath          string `json:"output_path"`
	Encrypted           bool   `json:"encrypted"`
	FileCount           int    `json:"file_count"`
	SymlinkCount        int    `json:"symlink_count"`
	UncompressedBytes   int64  `json:"uncompressed_bytes"`
	ArchiveBytes        int64  `json:"archive_bytes"`
	ExcludedCount       int    `json:"excluded_count"`
	SQLiteSchemaVersion int    `json:"sqlite_schema_version"`
}

// ExportArchive creates a self-contained `.axon-backup.tar.zst` (or encrypted `.enc`)
// migration bundle from opts.DataDir using streaming zstd compression and optional streaming AEAD.
func ExportArchive(ctx context.Context, opts ExportOptions) (*ExportReport, error) {
	if strings.TrimSpace(opts.OutputPath) == "" {
		return nil, errors.New("output path is required")
	}
	if opts.Encrypt && opts.Passphrase == "" {
		return nil, ErrPassphraseRequired
	}

	bundle, err := CollectAssets(ctx, opts.DataDir, opts.Collect)
	if err != nil {
		return nil, err
	}
	defer bundle.Close()

	// Precompute SHA-256 checksums for manifest integrity verification.
	manifest := ArchiveManifest{
		FormatVersion:       ManifestFormatVersion,
		CreatedAt:           time.Now().UTC(),
		Hostname:            bundle.Hostname,
		SourceDataDir:       bundle.DataDir,
		AxonVersion:         version.Version,
		SQLiteSchemaVersion: bundle.SQLiteSchemaVersion,
		Entries:             make([]AssetEntry, 0, len(bundle.Assets)),
	}
	for _, a := range bundle.Assets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entry := AssetEntry{AssetMeta: a.Meta}
		if a.Meta.Kind == AssetFile {
			hash, sz, err := hashAsset(a)
			if err != nil {
				return nil, fmt.Errorf("hash asset %q: %w", a.Meta.RelPath, err)
			}
			entry.SHA256 = hash
			entry.Size = sz
			manifest.FileCount++
			manifest.TotalBytes += sz
		} else if a.Meta.Kind == AssetSymlink {
			manifest.SymlinkCount++
		}
		manifest.Entries = append(manifest.Entries, entry)
	}

	outPath := expandHomePath(opts.OutputPath)
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return nil, fmt.Errorf("create output dir: %w", err)
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(outPath), ".axon-export-*.tmp")
	if err != nil {
		return nil, fmt.Errorf("create export temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	success := false
	defer func() {
		if !success {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmpFile.Chmod(0o600); err != nil {
		return nil, err
	}

	var destWriter io.Writer = tmpFile
	var encCloser io.Closer
	if opts.Encrypt {
		ew, err := NewEncryptedStreamWriter(tmpFile, opts.Passphrase)
		if err != nil {
			return nil, err
		}
		destWriter = ew
		encCloser = ew
	}

	zw, err := zstd.NewWriter(destWriter, zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		return nil, fmt.Errorf("init zstd writer: %w", err)
	}
	tw := tar.NewWriter(zw)

	// 1. Write manifest.json first.
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	manifestBytes = append(manifestBytes, '\n')
	if err := tw.WriteHeader(&tar.Header{
		Name:     archiveManifestName,
		Typeflag: tar.TypeReg,
		Mode:     0o600,
		Size:     int64(len(manifestBytes)),
		ModTime:  manifest.CreatedAt,
	}); err != nil {
		return nil, err
	}
	if _, err := tw.Write(manifestBytes); err != nil {
		return nil, err
	}

	// 2. Stream every asset under "data/<relPath>".
	for i, a := range bundle.Assets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entry := manifest.Entries[i]
		tarName := "data/" + a.Meta.RelPath
		modTime := time.Unix(0, a.Meta.ModTimeNS).UTC()
		if a.Meta.Kind == AssetSymlink {
			if err := tw.WriteHeader(&tar.Header{
				Name:     tarName,
				Typeflag: tar.TypeSymlink,
				Linkname: a.Meta.LinkTarget,
				Mode:     int64(a.Meta.Mode),
				ModTime:  modTime,
			}); err != nil {
				return nil, fmt.Errorf("write symlink header %q: %w", a.Meta.RelPath, err)
			}
			continue
		}

		mode := int64(a.Meta.Mode)
		if mode == 0 {
			mode = 0o600
		}
		if err := tw.WriteHeader(&tar.Header{
			Name:     tarName,
			Typeflag: tar.TypeReg,
			Mode:     mode,
			Size:     entry.Size,
			ModTime:  modTime,
		}); err != nil {
			return nil, fmt.Errorf("write file header %q: %w", a.Meta.RelPath, err)
		}
		if len(a.InlineData) > 0 {
			if _, err := tw.Write(a.InlineData); err != nil {
				return nil, err
			}
			continue
		}
		f, err := os.Open(a.SourcePath)
		if err != nil {
			return nil, fmt.Errorf("open asset %q: %w", a.Meta.RelPath, err)
		}
		writeHasher := sha256.New()
		written, copyErr := io.CopyN(tw, io.TeeReader(f, writeHasher), entry.Size)
		_ = f.Close()
		if copyErr != nil && !errors.Is(copyErr, io.EOF) {
			return nil, fmt.Errorf("archive asset %q: %w", a.Meta.RelPath, copyErr)
		}
		if written != entry.Size {
			return nil, fmt.Errorf("asset %q size changed during export (expected %d, wrote %d)", a.Meta.RelPath, entry.Size, written)
		}
		if gotHash := hex.EncodeToString(writeHasher.Sum(nil)); entry.SHA256 != "" && gotHash != entry.SHA256 {
			return nil, fmt.Errorf("asset %q modified concurrently during export (checksum changed); retry export", a.Meta.RelPath)
		}
	}

	if err := tw.Close(); err != nil {
		return nil, fmt.Errorf("close tar writer: %w", err)
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("close zstd writer: %w", err)
	}
	if encCloser != nil {
		if err := encCloser.Close(); err != nil {
			return nil, fmt.Errorf("close encrypted stream: %w", err)
		}
	}
	if err := tmpFile.Sync(); err != nil {
		return nil, err
	}
	stat, err := tmpFile.Stat()
	if err != nil {
		return nil, err
	}
	if err := tmpFile.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		return nil, fmt.Errorf("commit export archive %q: %w", outPath, err)
	}
	success = true

	return &ExportReport{
		OutputPath:          outPath,
		Encrypted:           opts.Encrypt,
		FileCount:           manifest.FileCount,
		SymlinkCount:        manifest.SymlinkCount,
		UncompressedBytes:   manifest.TotalBytes,
		ArchiveBytes:        stat.Size(),
		ExcludedCount:       bundle.ExcludedCount,
		SQLiteSchemaVersion: bundle.SQLiteSchemaVersion,
	}, nil
}

// ImportArchive verifies and restores a single-file `.axon-backup.tar.zst[.enc]` archive
// into opts.TargetDataDir with staging, SHA-256 verification, path remapping, and rollback safety.
func ImportArchive(ctx context.Context, archivePath string, opts RestoreOptions) (*RestoreReport, error) {
	stagingDir, targetDir, report, err := extractAndStageArchive(ctx, archivePath, opts, !opts.DryRun && !opts.Force)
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

// StageArchiveForCutover verifies, extracts, and prepares an archive inside a sibling staging
// directory WITHOUT stopping the live daemon or swapping TargetDataDir yet. Used by Web UI
// one-click import so multi-GB extraction completes safely before triggering detached cutover.
func StageArchiveForCutover(ctx context.Context, archivePath string, opts RestoreOptions) (string, *RestoreReport, error) {
	opts.DryRun = false
	stagingDir, _, report, err := extractAndStageArchive(ctx, archivePath, opts, false)
	if err != nil {
		return "", nil, err
	}
	return stagingDir, report, nil
}

func extractAndStageArchive(ctx context.Context, archivePath string, opts RestoreOptions, checkDaemon bool) (string, string, *RestoreReport, error) {
	inPath := expandHomePath(archivePath)
	f, err := os.Open(inPath)
	if err != nil {
		return "", "", nil, fmt.Errorf("open archive %q: %w", inPath, err)
	}
	defer f.Close()

	br := bufio.NewReaderSize(f, 64*1024)
	magic, err := br.Peek(len(encStreamMagic))
	if err != nil && !errors.Is(err, io.EOF) {
		return "", "", nil, fmt.Errorf("peek archive header: %w", err)
	}
	var compressedReader io.Reader = br
	if IsEncryptedStreamHeader(magic) {
		er, err := NewEncryptedStreamReader(br, opts.Passphrase)
		if err != nil {
			return "", "", nil, err
		}
		compressedReader = er
	}

	zr, err := zstd.NewReader(compressedReader)
	if err != nil {
		return "", "", nil, fmt.Errorf("open zstd archive: %w", err)
	}
	defer zr.Close()

	tr := tar.NewReader(zr)

	// 1. Read manifest.json.
	hdr, err := tr.Next()
	if err != nil {
		return "", "", nil, fmt.Errorf("read archive manifest header: %w", err)
	}
	if hdr.Name != archiveManifestName {
		return "", "", nil, fmt.Errorf("invalid axon backup archive: expected %q as first entry, got %q", archiveManifestName, hdr.Name)
	}
	manifestRaw, err := io.ReadAll(io.LimitReader(tr, 64<<20))
	if err != nil {
		return "", "", nil, fmt.Errorf("read archive manifest: %w", err)
	}
	var manifest ArchiveManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return "", "", nil, fmt.Errorf("parse archive manifest: %w", err)
	}
	if manifest.FormatVersion != ManifestFormatVersion {
		return "", "", nil, fmt.Errorf("unsupported backup archive format version %d", manifest.FormatVersion)
	}

	expectedByPath := make(map[string]AssetEntry, len(manifest.Entries))
	for _, e := range manifest.Entries {
		cleanRel, err := validateRestoreRelPath(e.RelPath)
		if err != nil {
			return "", "", nil, fmt.Errorf("invalid manifest entry %q: %w", e.RelPath, err)
		}
		if _, dup := expectedByPath[cleanRel]; dup {
			return "", "", nil, fmt.Errorf("duplicate manifest entry %q", cleanRel)
		}
		e.RelPath = cleanRel
		expectedByPath[cleanRel] = e
	}

	report := &RestoreReport{
		TargetDataDir:  expandHomePath(opts.TargetDataDir),
		SourceHostname: manifest.Hostname,
		DryRun:         opts.DryRun,
	}

	var (
		stagingDir string
		keepStage  bool
	)
	if !opts.DryRun {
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
		stagingDir, err = os.MkdirTemp(filepath.Dir(targetAbs), ".axon-restore-staging-*")
		if err != nil {
			return "", "", nil, fmt.Errorf("create restore staging dir: %w", err)
		}
		defer func() {
			if !keepStage && stagingDir != "" {
				_ = os.RemoveAll(stagingDir)
			}
		}()
	}

	seen := make(map[string]bool, len(expectedByPath))
	var deferredLinks []deferredSymlink
	for {
		if err := ctx.Err(); err != nil {
			return "", "", nil, err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", "", nil, fmt.Errorf("read tar entry: %w", err)
		}
		if !strings.HasPrefix(h.Name, "data/") {
			continue
		}
		rel, err := validateRestoreRelPath(strings.TrimPrefix(h.Name, "data/"))
		if err != nil {
			return "", "", nil, err
		}
		expected, ok := expectedByPath[rel]
		if !ok {
			return "", "", nil, fmt.Errorf("unexpected archive entry %q not declared in manifest", rel)
		}
		if seen[rel] {
			return "", "", nil, fmt.Errorf("duplicate archive entry %q", rel)
		}
		seen[rel] = true

		switch h.Typeflag {
		case tar.TypeSymlink:
			if expected.Kind != AssetSymlink || !isSafeSymlinkTarget(rel, h.Linkname) {
				return "", "", nil, fmt.Errorf("unsafe or mismatched symlink %q -> %q", rel, h.Linkname)
			}
			deferredLinks = append(deferredLinks, deferredSymlink{
				RelPath:    rel,
				LinkTarget: h.Linkname,
			})
			report.SymlinksRestored++

		case tar.TypeReg, tar.TypeRegA:
			if expected.Kind != AssetFile {
				return "", "", nil, fmt.Errorf("mismatched file type for %q", rel)
			}
			hasher := sha256.New()
			tee := io.TeeReader(tr, hasher)
			var written int64
			if opts.DryRun {
				written, err = io.Copy(io.Discard, tee)
			} else {
				if err := verifyNoSymlinkAncestors(stagingDir, rel); err != nil {
					return "", "", nil, err
				}
				dst := filepath.Join(stagingDir, filepath.FromSlash(rel))
				modNS := expected.ModTimeNS
				if modNS == 0 && !h.ModTime.IsZero() {
					modNS = h.ModTime.UTC().UnixNano()
				}
				written, err = writeRestoredFile(dst, tee, fs.FileMode(expected.Mode).Perm(), modNS)
			}
			if err != nil {
				return "", "", nil, fmt.Errorf("restore file %q: %w", rel, err)
			}
			gotHash := hex.EncodeToString(hasher.Sum(nil))
			if expected.SHA256 != "" && gotHash != expected.SHA256 {
				return "", "", nil, fmt.Errorf("checksum mismatch for %q (got %s, expected %s)", rel, gotHash, expected.SHA256)
			}
			report.FilesRestored++
			report.BytesRestored += written
		}
	}

	if len(seen) != len(expectedByPath) {
		return "", "", nil, fmt.Errorf("incomplete archive: restored %d of %d manifest entries", len(seen), len(expectedByPath))
	}

	if opts.DryRun {
		linkMap := make(map[string]string, len(deferredLinks))
		for _, l := range deferredLinks {
			linkMap[l.RelPath] = filepath.ToSlash(l.LinkTarget)
		}
		for _, l := range deferredLinks {
			if err := verifySymlinkGraphSafe(l.RelPath, linkMap); err != nil {
				return "", "", nil, err
			}
		}
		return "", "", report, nil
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

func hashAsset(a CollectedAsset) (string, int64, error) {
	h := sha256.New()
	if len(a.InlineData) > 0 {
		h.Write(a.InlineData)
		return hex.EncodeToString(h.Sum(nil)), int64(len(a.InlineData)), nil
	}
	f, err := os.Open(a.SourcePath)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// Helper for reading an inline or disk file in a uniform way.
func openAssetReader(a CollectedAsset) (io.ReadCloser, error) {
	if len(a.InlineData) > 0 {
		return io.NopCloser(bytes.NewReader(a.InlineData)), nil
	}
	return os.Open(a.SourcePath)
}
