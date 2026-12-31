package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
	"time"
)

func init() {
	RegisterDriver("rclone", newRcloneStore)
}

// RcloneStore wraps the `rclone` CLI directly as a first-class BlobStore driver,
// instantly unlocking 70+ cloud/NAS/SFTP/Google Drive/OneDrive/Dropbox/B2 backends
// without any custom adapter glue script.
type RcloneStore struct {
	bin    string
	remote string // e.g. "gdrive:axon-backup" or "sftp-nas:/backups/axon"
	prefix string
}

func newRcloneStore(cfg TargetConfig) (BlobStore, error) {
	remote := strings.TrimRight(strings.TrimSpace(cfg.Remote), "/")
	if remote == "" {
		return nil, errors.New("rclone backup store requires remote (e.g. 'gdrive:axon-backup' or 'sftp:/backups/axon')")
	}
	if !strings.Contains(remote, ":") {
		return nil, fmt.Errorf("invalid rclone remote %q (expected '<remote>:<path>')", remote)
	}
	bin := strings.TrimSpace(cfg.RcloneBin)
	if bin == "" {
		bin = "rclone"
	}
	pref := strings.Trim(strings.ReplaceAll(strings.TrimSpace(cfg.Prefix), "\\", "/"), "/")
	if pref != "" {
		normPref, err := normalizeStoreKey(pref)
		if err != nil {
			return nil, fmt.Errorf("invalid rclone prefix %q: %w", cfg.Prefix, err)
		}
		pref = normPref
	}
	return &RcloneStore{
		bin:    bin,
		remote: remote,
		prefix: pref,
	}, nil
}

func (r *RcloneStore) Type() string { return "rclone" }

func (r *RcloneStore) baseRemote() string {
	if r.prefix == "" {
		return r.remote
	}
	if strings.HasSuffix(r.remote, ":") {
		return r.remote + r.prefix
	}
	return r.remote + "/" + r.prefix
}

func (r *RcloneStore) fullRemoteKey(key string) (string, error) {
	clean, err := normalizeStoreKey(key)
	if err != nil {
		return "", err
	}
	base := r.baseRemote()
	if strings.HasSuffix(base, ":") {
		return base + clean, nil
	}
	return base + "/" + clean, nil
}

func (r *RcloneStore) Put(ctx context.Context, key string, body io.Reader, _ int64) error {
	target, err := r.fullRemoteKey(key)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, r.bin, "rcat", target)
	cmd.Stdin = body
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("rclone rcat %q: %w (%s)", key, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (r *RcloneStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	target, err := r.fullRemoteKey(key)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, r.bin, "cat", target)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if isRcloneNotFound(err, stderr.String()) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
		}
		return nil, fmt.Errorf("rclone cat %q: %w (%s)", key, err, strings.TrimSpace(stderr.String()))
	}
	return io.NopCloser(bytes.NewReader(stdout.Bytes())), nil
}

type rcloneLSItem struct {
	Path    string `json:"Path"`
	Size    int64  `json:"Size"`
	ModTime string `json:"ModTime"`
	IsDir   bool   `json:"IsDir"`
}

func (r *RcloneStore) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	cleanKey, err := normalizeStoreKey(key)
	if err != nil {
		return ObjectInfo{}, err
	}
	target, err := r.fullRemoteKey(cleanKey)
	if err != nil {
		return ObjectInfo{}, err
	}
	cmd := exec.CommandContext(ctx, r.bin, "lsjson", "--stat", target)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if isRcloneNotFound(err, stderr.String()) {
			return ObjectInfo{}, fmt.Errorf("%w: %s", ErrNotFound, cleanKey)
		}
		return ObjectInfo{}, fmt.Errorf("rclone lsjson --stat %q: %w (%s)", cleanKey, err, strings.TrimSpace(stderr.String()))
	}
	var item rcloneLSItem
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &item); err != nil {
		return ObjectInfo{}, fmt.Errorf("parse rclone stat json: %w", err)
	}
	if item.IsDir {
		return ObjectInfo{}, fmt.Errorf("%w: %s", ErrNotFound, cleanKey)
	}
	var mod time.Time
	if item.ModTime != "" {
		if t, tErr := time.Parse(time.RFC3339Nano, item.ModTime); tErr == nil {
			mod = t.UTC()
		}
	}
	return ObjectInfo{Key: cleanKey, Size: item.Size, ModTime: mod}, nil
}

func (r *RcloneStore) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	normPrefix := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(prefix), "\\", "/"), "/")
	target := r.baseRemote()
	cmd := exec.CommandContext(ctx, r.bin, "lsjson", "-R", "--files-only", target)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if isRcloneNotFound(err, stderr.String()) {
			return nil, nil
		}
		return nil, fmt.Errorf("rclone lsjson %q: %w (%s)", prefix, err, strings.TrimSpace(stderr.String()))
	}
	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return nil, nil
	}
	var items []rcloneLSItem
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("parse rclone lsjson: %w", err)
	}
	out := make([]ObjectInfo, 0, len(items))
	for _, it := range items {
		if it.IsDir {
			continue
		}
		key := strings.TrimPrefix(strings.ReplaceAll(it.Path, "\\", "/"), "/")
		if normPrefix != "" && !strings.HasPrefix(key, normPrefix) {
			continue
		}
		var mod time.Time
		if it.ModTime != "" {
			if t, tErr := time.Parse(time.RFC3339Nano, it.ModTime); tErr == nil {
				mod = t.UTC()
			}
		}
		out = append(out, ObjectInfo{Key: key, Size: it.Size, ModTime: mod})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (r *RcloneStore) Delete(ctx context.Context, key string) error {
	target, err := r.fullRemoteKey(key)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, r.bin, "deletefile", target)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if isRcloneNotFound(err, stderr.String()) {
			return nil
		}
		return fmt.Errorf("rclone deletefile %q: %w (%s)", key, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func isRcloneNotFound(err error, stderr string) bool {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		// rclone exit codes 3 (directory not found) and 4 (file not found)
		if exitErr.ExitCode() == 3 || exitErr.ExitCode() == 4 {
			return true
		}
	}
	low := strings.ToLower(stderr)
	return strings.Contains(low, "not found") ||
		strings.Contains(low, "doesn't exist") ||
		strings.Contains(low, "no such file")
}
