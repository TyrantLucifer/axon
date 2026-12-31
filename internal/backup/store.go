package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ErrNotFound          = errors.New("backup object not found")
	ErrUnknownDriver     = errors.New("unknown backup storage driver")
	ErrTargetNotFound    = errors.New("backup target not found")
	ErrTargetExists      = errors.New("backup target already exists")
	ErrInvalidTargetName = errors.New("invalid backup target name")
)

// ObjectInfo describes a single stored object inside a BlobStore backend.
type ObjectInfo struct {
	Key     string    `json:"key"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time,omitempty"`
}

// BlobStore is the minimal vendor-neutral storage SPI that decouples Axon's
// backup/snapshot/incremental engine from any concrete storage provider.
// Any storage supporting these 5 primitives (local FS, S3/Qiniu/GCS/OSS/COS/R2/TOS/MinIO,
// WebDAV, SFTP, rclone, or custom exec plugins) plugs in transparently.
type BlobStore interface {
	Type() string
	Put(ctx context.Context, key string, r io.Reader, size int64) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Stat(ctx context.Context, key string) (ObjectInfo, error)
	List(ctx context.Context, prefix string) ([]ObjectInfo, error)
	Delete(ctx context.Context, key string) error
}

// TargetConfig persists connection parameters for a named backup target in backup_targets.json.
// Secrets can be provided either directly or via *_env references (recommended).
type TargetConfig struct {
	Name   string `json:"name"`
	Type   string `json:"type"`             // "local" | "s3" | "exec" (extensible via RegisterDriver)
	Preset string `json:"preset,omitempty"` // optional provider preset, e.g. "qiniu", "gcs-s3", "oss", "cos", "r2", "tos", "minio"

	// Common prefix inside the target store (e.g. "devbox-main").
	Prefix string `json:"prefix,omitempty"`

	// Local driver options.
	Path string `json:"path,omitempty"`

	// S3-compatible driver options (covers Qiniu Kodo S3, GCS S3 Interop, AWS S3, OSS, COS, R2, TOS, MinIO).
	Endpoint     string `json:"endpoint,omitempty"`
	Region       string `json:"region,omitempty"`
	Bucket       string `json:"bucket,omitempty"`
	PathStyle    *bool  `json:"path_style,omitempty"`
	AccessKey    string `json:"access_key,omitempty"`
	AccessKeyEnv string `json:"access_key_env,omitempty"`
	SecretKey    string `json:"secret_key,omitempty"`
	SecretKeyEnv string `json:"secret_key_env,omitempty"`

	// Native Google Cloud Storage (type="gcs") options.
	ServiceAccountFile    string `json:"service_account_file,omitempty"`
	ServiceAccountJSON    string `json:"service_account_json,omitempty"`
	ServiceAccountJSONEnv string `json:"service_account_json_env,omitempty"`
	AccessTokenEnv        string `json:"access_token_env,omitempty"`

	// WebDAV (type="webdav") options (Synology/NAS/Nextcloud/Alist).
	Username    string `json:"username,omitempty"`
	Password    string `json:"password,omitempty"`
	PasswordEnv string `json:"password_env,omitempty"`

	// First-class rclone (type="rclone") options (Google Drive, OneDrive, Dropbox, SFTP, B2, etc.).
	Remote    string `json:"remote,omitempty"`
	RcloneBin string `json:"rclone_bin,omitempty"`

	// Exec/plugin driver options (generic adapter for arbitrary custom storage backends).
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`

	// Client-side encryption preferences for this target.
	Encrypted      bool   `json:"encrypted"`
	PassphraseEnv  string `json:"passphrase_env,omitempty"`
	PassphraseFile string `json:"passphrase_file,omitempty"`

	// Extensible driver-specific options for future plugins.
	Options map[string]string `json:"options,omitempty"`

	CreatedAt time.Time `json:"created_at,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

// EffectiveAccessKey resolves the access key from direct value or environment variable.
func (t TargetConfig) EffectiveAccessKey() string {
	if s := strings.TrimSpace(t.AccessKey); s != "" {
		return s
	}
	if env := strings.TrimSpace(t.AccessKeyEnv); env != "" {
		return strings.TrimSpace(os.Getenv(env))
	}
	return ""
}

// EffectiveSecretKey resolves the secret key from direct value or environment variable.
func (t TargetConfig) EffectiveSecretKey() string {
	if s := strings.TrimSpace(t.SecretKey); s != "" {
		return s
	}
	if env := strings.TrimSpace(t.SecretKeyEnv); env != "" {
		return strings.TrimSpace(os.Getenv(env))
	}
	return ""
}

// ResolvePassphrase resolves the target's passphrase in priority order:
// explicit override > PassphraseEnv > PassphraseFile > AXON_BACKUP_PASSPHRASE.
func (t TargetConfig) ResolvePassphrase(override string) (string, error) {
	if override != "" {
		return override, nil
	}
	if env := strings.TrimSpace(t.PassphraseEnv); env != "" {
		if v := os.Getenv(env); v != "" {
			return v, nil
		}
	}
	if fp := strings.TrimSpace(t.PassphraseFile); fp != "" {
		raw, err := os.ReadFile(expandHomePath(fp))
		if err != nil {
			return "", fmt.Errorf("read passphrase file %q: %w", fp, err)
		}
		if v := strings.TrimRight(string(raw), "\r\n"); v != "" {
			return v, nil
		}
	}
	if v := os.Getenv("AXON_BACKUP_PASSPHRASE"); v != "" {
		return v, nil
	}
	return "", nil
}

// EffectivePassword resolves the WebDAV password from direct value or environment variable.
func (t TargetConfig) EffectivePassword() string {
	if s := strings.TrimSpace(t.Password); s != "" {
		return s
	}
	if env := strings.TrimSpace(t.PasswordEnv); env != "" {
		return os.Getenv(env)
	}
	return ""
}

// EffectiveServiceAccountJSON resolves raw GCS service account JSON bytes from inline config,
// env var, file path, or GOOGLE_APPLICATION_CREDENTIALS.
func (t TargetConfig) EffectiveServiceAccountJSON() ([]byte, error) {
	if s := strings.TrimSpace(t.ServiceAccountJSON); s != "" {
		return []byte(s), nil
	}
	if env := strings.TrimSpace(t.ServiceAccountJSONEnv); env != "" {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return []byte(v), nil
		}
	}
	if fp := strings.TrimSpace(t.ServiceAccountFile); fp != "" {
		raw, err := os.ReadFile(expandHomePath(fp))
		if err != nil {
			return nil, fmt.Errorf("read gcs service account file %q: %w", fp, err)
		}
		return raw, nil
	}
	if gac := strings.TrimSpace(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")); gac != "" {
		raw, err := os.ReadFile(expandHomePath(gac))
		if err != nil {
			return nil, fmt.Errorf("read GOOGLE_APPLICATION_CREDENTIALS %q: %w", gac, err)
		}
		return raw, nil
	}
	return nil, nil
}

// RedactedCopy returns a display-safe copy with raw secrets masked.
func (t TargetConfig) RedactedCopy() TargetConfig {
	cp := t
	if cp.AccessKey != "" {
		cp.AccessKey = maskSecret(cp.AccessKey)
	}
	if cp.SecretKey != "" {
		cp.SecretKey = "********"
	}
	if cp.Password != "" {
		cp.Password = "********"
	}
	if cp.ServiceAccountJSON != "" {
		cp.ServiceAccountJSON = "********"
	}
	if len(t.Env) > 0 {
		cp.Env = make(map[string]string, len(t.Env))
		for k, v := range t.Env {
			up := strings.ToUpper(k)
			if strings.Contains(up, "KEY") || strings.Contains(up, "SECRET") || strings.Contains(up, "TOKEN") || strings.Contains(up, "PASS") {
				cp.Env[k] = "********"
			} else {
				cp.Env[k] = v
			}
		}
	}
	if len(t.Options) > 0 {
		cp.Options = make(map[string]string, len(t.Options))
		for k, v := range t.Options {
			up := strings.ToUpper(k)
			if strings.Contains(up, "KEY") || strings.Contains(up, "SECRET") || strings.Contains(up, "TOKEN") || strings.Contains(up, "PASS") {
				cp.Options[k] = "********"
			} else {
				cp.Options[k] = v
			}
		}
	}
	return cp
}

func maskSecret(s string) string {
	if len(s) <= 6 {
		return "******"
	}
	return s[:3] + "..." + s[len(s)-3:]
}

// DriverFactory constructs a BlobStore from a TargetConfig.
type DriverFactory func(cfg TargetConfig) (BlobStore, error)

var (
	driversMu sync.RWMutex
	drivers   = map[string]DriverFactory{}
)

// RegisterDriver registers a named BlobStore driver (e.g. "local", "s3", "exec", "gcs", "sftp").
func RegisterDriver(name string, factory DriverFactory) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || factory == nil {
		return
	}
	driversMu.Lock()
	defer driversMu.Unlock()
	drivers[name] = factory
}

// RegisteredDrivers returns the sorted list of available storage driver names.
func RegisteredDrivers() []string {
	driversMu.RLock()
	defer driversMu.RUnlock()
	out := make([]string, 0, len(drivers))
	for k := range drivers {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// OpenStore instantiates a BlobStore for the given TargetConfig using the registered driver.
func OpenStore(cfg TargetConfig) (BlobStore, error) {
	typ := strings.ToLower(strings.TrimSpace(cfg.Type))
	if typ == "" {
		return nil, fmt.Errorf("%w: empty driver type", ErrUnknownDriver)
	}
	driversMu.RLock()
	factory, ok := drivers[typ]
	driversMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %q (registered: %s)", ErrUnknownDriver, typ, strings.Join(RegisteredDrivers(), ", "))
	}
	return factory(cfg)
}

// ValidateTargetName enforces clean filesystem/CLI-safe target names.
func ValidateTargetName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		return fmt.Errorf("%w: %q (must be 1..64 chars)", ErrInvalidTargetName, name)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.'
		if !ok {
			return fmt.Errorf("%w: %q contains unsupported character %q", ErrInvalidTargetName, name, string(c))
		}
	}
	return nil
}

// TargetsFilePath returns the canonical path for saved backup targets inside dataDir.
func TargetsFilePath(dataDir string) string {
	return filepath.Join(expandHomePath(dataDir), "backup_targets.json")
}

type targetStoreFile struct {
	Version int                     `json:"version"`
	Targets map[string]TargetConfig `json:"targets"`
}

// LoadTargets loads all configured backup targets from <dataDir>/backup_targets.json.
func LoadTargets(dataDir string) (map[string]TargetConfig, error) {
	p := TargetsFilePath(dataDir)
	raw, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]TargetConfig{}, nil
		}
		return nil, fmt.Errorf("read backup targets: %w", err)
	}
	var f targetStoreFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("parse backup targets %q: %w", p, err)
	}
	if f.Targets == nil {
		f.Targets = map[string]TargetConfig{}
	}
	return f.Targets, nil
}

// SaveTarget inserts or updates a named backup target atomically with 0600 permissions.
func SaveTarget(dataDir string, cfg TargetConfig, overwrite bool) error {
	if err := ValidateTargetName(cfg.Name); err != nil {
		return err
	}
	cfg.Type = strings.ToLower(strings.TrimSpace(cfg.Type))
	if _, err := OpenStore(cfg); err != nil {
		return fmt.Errorf("validate target %q: %w", cfg.Name, err)
	}
	targets, err := LoadTargets(dataDir)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if existing, exists := targets[cfg.Name]; exists {
		if !overwrite {
			return fmt.Errorf("%w: %q", ErrTargetExists, cfg.Name)
		}
		cfg.CreatedAt = existing.CreatedAt
	}
	if cfg.CreatedAt.IsZero() {
		cfg.CreatedAt = now
	}
	cfg.UpdatedAt = now
	targets[cfg.Name] = cfg
	return writeTargetsFile(dataDir, targets)
}

// GetTarget retrieves a single named backup target.
func GetTarget(dataDir, name string) (TargetConfig, error) {
	targets, err := LoadTargets(dataDir)
	if err != nil {
		return TargetConfig{}, err
	}
	t, ok := targets[strings.TrimSpace(name)]
	if !ok {
		return TargetConfig{}, fmt.Errorf("%w: %q", ErrTargetNotFound, name)
	}
	return t, nil
}

// RemoveTarget deletes a named backup target.
func RemoveTarget(dataDir, name string) error {
	targets, err := LoadTargets(dataDir)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if _, ok := targets[name]; !ok {
		return fmt.Errorf("%w: %q", ErrTargetNotFound, name)
	}
	delete(targets, name)
	return writeTargetsFile(dataDir, targets)
}

// TestStore verifies read/write/stat/list/delete connectivity on a BlobStore
// using a temporary probe object under ".axon-probe/".
func TestStore(ctx context.Context, st BlobStore) error {
	probeKey := fmt.Sprintf(".axon-probe/probe-%d.txt", time.Now().UTC().UnixNano())
	payload := []byte("axon-backup-connectivity-probe\n")
	if err := st.Put(ctx, probeKey, strings.NewReader(string(payload)), int64(len(payload))); err != nil {
		return fmt.Errorf("put probe: %w", err)
	}
	defer func() {
		_ = st.Delete(ctx, probeKey)
	}()
	info, err := st.Stat(ctx, probeKey)
	if err != nil {
		return fmt.Errorf("stat probe: %w", err)
	}
	if info.Size != int64(len(payload)) {
		return fmt.Errorf("stat probe size mismatch: got %d want %d", info.Size, len(payload))
	}
	rc, err := st.Get(ctx, probeKey)
	if err != nil {
		return fmt.Errorf("get probe: %w", err)
	}
	got, readErr := io.ReadAll(rc)
	_ = rc.Close()
	if readErr != nil {
		return fmt.Errorf("read probe: %w", readErr)
	}
	if string(got) != string(payload) {
		return fmt.Errorf("probe content mismatch")
	}
	objs, err := st.List(ctx, ".axon-probe/")
	if err != nil {
		return fmt.Errorf("list probe: %w", err)
	}
	found := false
	for _, o := range objs {
		if o.Key == probeKey {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("list probe did not return uploaded object %q", probeKey)
	}
	if err := st.Delete(ctx, probeKey); err != nil {
		return fmt.Errorf("delete probe: %w", err)
	}
	return nil
}

func writeTargetsFile(dataDir string, targets map[string]TargetConfig) error {
	p := TargetsFilePath(dataDir)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(targetStoreFile{
		Version: 1,
		Targets: targets,
	}, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeFileAtomic(p, raw, 0o600)
}

func normalizeStoreKey(key string) (string, error) {
	key = strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(key), "\\", "/"), "/")
	if key == "" {
		return "", errors.New("empty object key")
	}
	parts := strings.Split(key, "/")
	clean := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." || strings.ContainsRune(p, '\x00') {
			return "", fmt.Errorf("invalid object key %q", key)
		}
		clean = append(clean, p)
	}
	if len(clean) == 0 {
		return "", fmt.Errorf("invalid object key %q", key)
	}
	return strings.Join(clean, "/"), nil
}

func expandHomePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "~" {
		if h, err := os.UserHomeDir(); err == nil && h != "" {
			return h
		}
	}
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil && h != "" {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".axon-backup-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
