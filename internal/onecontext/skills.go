package onecontext

import (
	"fmt"
	"os"
	"path/filepath"
)

type SyncResult struct {
	TargetDir string   `json:"target_dir"`
	Linked    []string `json:"linked"`
	Skipped   []string `json:"skipped"`
}

// SyncSkills symlinks every skill directory inside sourceDir into each targetDir.
// Existing non-symlink files or directories are preserved and reported in Skipped.
func SyncSkills(sourceDir string, targetDirs []string) ([]SyncResult, error) {
	if err := os.MkdirAll(sourceDir, 0o755); err != nil {
		return nil, fmt.Errorf("create skills source dir: %w", err)
	}
	entries, err := os.ReadDir(sourceDir)
	if err != nil {
		return nil, fmt.Errorf("read skills source dir: %w", err)
	}

	var results []SyncResult
	for _, targetDir := range targetDirs {
		if err := os.MkdirAll(targetDir, 0o755); err != nil {
			return nil, fmt.Errorf("create target skills dir %q: %w", targetDir, err)
		}
		res := SyncResult{TargetDir: targetDir}
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			src := filepath.Join(sourceDir, ent.Name())
			dst := filepath.Join(targetDir, ent.Name())

			if info, err := os.Lstat(dst); err == nil {
				if info.Mode()&os.ModeSymlink != 0 {
					_ = os.Remove(dst)
				} else {
					res.Skipped = append(res.Skipped, ent.Name())
					continue
				}
			}
			if err := os.Symlink(src, dst); err != nil {
				return nil, fmt.Errorf("symlink %s -> %s: %w", dst, src, err)
			}
			res.Linked = append(res.Linked, ent.Name())
		}
		results = append(results, res)
	}
	return results, nil
}
