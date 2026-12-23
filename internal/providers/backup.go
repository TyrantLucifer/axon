package providers

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const maxBackupsPerTarget = 20

// writeFileAtomic writes data to a temporary sibling file with perm and atomically renames it.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create dir %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, ".axon-provider-*")
	if err != nil {
		return fmt.Errorf("create temp file for %s: %w", path, err)
	}
	tmpPath := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}
	if err := f.Chmod(perm); err != nil {
		cleanup()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename temp file to %s: %w", path, err)
	}
	return nil
}

// backupTargetFiles snapshots existing files before mutation into
// `<dataDir>/providers/backups/<target>/<timestamp>/` (0700/0600).
// Returns the backup directory path (empty if none of the source files existed).
func backupTargetFiles(dataDir, target string, paths []string) (string, error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", nil
	}
	var existing []string
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			existing = append(existing, p)
		}
	}
	if len(existing) == 0 {
		return "", nil
	}
	ts := time.Now().UTC().Format("20060102T150405.000Z")
	targetRoot := filepath.Join(dataDir, "providers", "backups", target)
	snapDir := filepath.Join(targetRoot, ts)
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		return "", fmt.Errorf("create backup dir: %w", err)
	}
	for _, src := range existing {
		raw, err := os.ReadFile(src)
		if err != nil {
			return "", fmt.Errorf("read %s for backup: %w", src, err)
		}
		dst := filepath.Join(snapDir, filepath.Base(src))
		if err := os.WriteFile(dst, raw, 0o600); err != nil {
			return "", fmt.Errorf("write backup %s: %w", dst, err)
		}
	}
	pruneOldBackups(targetRoot, maxBackupsPerTarget)
	return snapDir, nil
}

func pruneOldBackups(targetRoot string, keep int) {
	entries, err := os.ReadDir(targetRoot)
	if err != nil || len(entries) <= keep {
		return
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	sort.Strings(dirs)
	for i := 0; i < len(dirs)-keep; i++ {
		_ = os.RemoveAll(filepath.Join(targetRoot, dirs[i]))
	}
}

func hasTargetBackup(dataDir, target string) bool {
	if strings.TrimSpace(dataDir) == "" {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, "providers", "backups", target))
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			return true
		}
	}
	return false
}
