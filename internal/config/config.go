package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/routing"
)

const (
	MaxAllowedWatchlistChats = 20
	MinPollIntervalSec       = 60
	MaxAllowedPollerQPS      = 5
)

type Config struct {
	Daemon       DaemonConfig            `json:"daemon"`
	Feishu       FeishuConfig            `json:"feishu"`
	Workers      WorkersConfig           `json:"workers"`
	OneContext   OneContextConfig        `json:"onecontext"`
	Utility      core.UtilityConfig      `json:"utility"`
	Dream        core.DreamConfig        `json:"dream"`
	Watchdog     core.WatchdogConfig     `json:"watchdog"`
	SuperRouting core.SuperRoutingConfig `json:"super_routing"`
	Todos        core.TodoReminderConfig `json:"todos,omitempty"`
	Auth         AuthConfig              `json:"auth,omitempty"`
	Routing      routing.Policy          `json:"routing,omitempty"`
}

type AuthConfig struct {
	Mode                 string   `json:"mode,omitempty"` // "none" (default) | "token" | "feishu_sso" | "multi"
	AdminToken           string   `json:"admin_token,omitempty"`
	AdminTokenEnv        string   `json:"admin_token_env,omitempty"`
	AllowedOrigins       []string `json:"allowed_origins,omitempty"`
	FeishuSSOEnabled     bool     `json:"feishu_sso_enabled,omitempty"`
	FeishuAllowedOpenIDs []string `json:"feishu_allowed_open_ids,omitempty"`
}

func (a AuthConfig) EffectiveAdminToken() string {
	if a.AdminToken != "" {
		return a.AdminToken
	}
	if a.AdminTokenEnv != "" {
		return os.Getenv(a.AdminTokenEnv)
	}
	return os.Getenv("AXON_ADMIN_TOKEN")
}

type DaemonConfig struct {
	ListenAddr  string `json:"listen_addr"`
	SocketPath  string `json:"socket_path"`
	DataDir     string `json:"data_dir"`
	DefaultZone string `json:"default_zone"`
	SSHHost     string `json:"ssh_host,omitempty"`
	PublicURL   string `json:"public_url,omitempty"`
	BasePath    string `json:"base_path,omitempty"`
}

// NormalizeBasePath normalizes an optional reverse-proxy subpath prefix such as "/axon"
// or "/tools/axon". Empty string or "/" normalizes to "" (root mount).
func NormalizeBasePath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "/" {
		return "", nil
	}
	if strings.ContainsAny(trimmed, " \t\r\n?#\\") {
		return "", fmt.Errorf("invalid daemon.base_path %q: must not contain whitespace, query, fragment, or backslash", raw)
	}
	trimmed = "/" + strings.Trim(trimmed, "/")
	if trimmed == "/" {
		return "", nil
	}
	segments := strings.Split(trimmed[1:], "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid daemon.base_path %q: invalid path segment %q", raw, seg)
		}
		for i := 0; i < len(seg); i++ {
			c := seg[i]
			ok := (c >= 'a' && c <= 'z') ||
				(c >= 'A' && c <= 'Z') ||
				(c >= '0' && c <= '9') ||
				c == '-' || c == '_' || c == '.'
			if !ok {
				return "", fmt.Errorf("invalid daemon.base_path %q: unsupported character %q", raw, string(c))
			}
		}
	}
	first := "/" + strings.ToLower(segments[0])
	switch first {
	case "/api", "/ws", "/mcp", "/assets", "/healthz":
		return "", fmt.Errorf("invalid daemon.base_path %q: cannot use reserved Axon namespace %q", raw, first)
	}
	return trimmed, nil
}

// BasePathFromURL extracts and normalizes any subpath prefix from a public URL
// (e.g. "https://host/axon" -> "/axon", "https://host" -> "").
func BasePathFromURL(rawURL string) string {
	normURL, err := NormalizePublicURL(rawURL)
	if err != nil || normURL == "" {
		return ""
	}
	u, err := url.Parse(normURL)
	if err != nil {
		return ""
	}
	bp, err := NormalizeBasePath(u.Path)
	if err != nil {
		return ""
	}
	return bp
}

// EffectiveBasePath resolves the subpath mount prefix in precedence order:
// explicit daemon.base_path > AXON_BASE_PATH env var > subpath from daemon.public_url / AXON_PUBLIC_URL.
func (d DaemonConfig) EffectiveBasePath() string {
	for _, cand := range []string{d.BasePath, os.Getenv("AXON_BASE_PATH")} {
		if strings.TrimSpace(cand) == "" {
			continue
		}
		if norm, err := NormalizeBasePath(cand); err == nil {
			return norm
		}
	}
	for _, urlCand := range []string{d.PublicURL, os.Getenv("AXON_PUBLIC_URL")} {
		if bp := BasePathFromURL(urlCand); bp != "" {
			return bp
		}
	}
	return ""
}

// NormalizePublicURL trims whitespace/trailing slashes and validates that a non-empty external
// Web base URL uses http:// or https:// with a valid host and no query/fragment.
func NormalizePublicURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid daemon.public_url %q: %w", raw, err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("daemon.public_url must start with http:// or https://, got %q", raw)
	}
	if strings.TrimSpace(u.Host) == "" || strings.ContainsAny(u.Host, " \t\r\n") {
		return "", fmt.Errorf("daemon.public_url must include a valid host, got %q", raw)
	}
	if u.User != nil {
		return "", fmt.Errorf("daemon.public_url must not contain userinfo/credentials")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("daemon.public_url must not contain query parameters or fragment, got %q", raw)
	}
	u.Scheme = scheme
	u.Path = strings.TrimRight(u.Path, "/")
	return strings.TrimRight(u.String(), "/"), nil
}

// ApplyBasePathToURL appends basePath to rawURL when rawURL has no subpath yet
// (e.g. "https://host" + "/axon" -> "https://host/axon"), leaving URLs that
// already carry a subpath unchanged.
func ApplyBasePathToURL(rawURL, basePath string) string {
	normURL, err := NormalizePublicURL(rawURL)
	if err != nil || normURL == "" {
		return strings.TrimRight(strings.TrimSpace(rawURL), "/")
	}
	bp, err := NormalizeBasePath(basePath)
	if err != nil || bp == "" {
		return normURL
	}
	u, err := url.Parse(normURL)
	if err != nil {
		return normURL
	}
	if strings.Trim(u.Path, "/") == "" {
		return normURL + bp
	}
	return normURL
}

// EffectivePublicURL resolves the external Web base URL in precedence order:
// explicit daemon.public_url > AXON_PUBLIC_URL env var > fallback.
// When an explicit base_path is configured and the resolved URL has an empty path,
// the base_path suffix is appended automatically.
func (d DaemonConfig) EffectivePublicURL(fallback string) string {
	bp := d.EffectiveBasePath()
	for _, cand := range []string{d.PublicURL, os.Getenv("AXON_PUBLIC_URL"), fallback} {
		if norm, err := NormalizePublicURL(cand); err == nil && norm != "" {
			return ApplyBasePathToURL(norm, bp)
		}
	}
	return ApplyBasePathToURL(strings.TrimRight(strings.TrimSpace(fallback), "/"), bp)
}

type FeishuConfig struct {
	Bot                  FeishuBotConfig           `json:"bot"`
	UserIngestor         FeishuUserIngestorConfig  `json:"user_ingestor"`
	PublicGroupTraceMode string                    `json:"public_group_trace_mode,omitempty"` // "conclusion_only" (default) | "phase_only"
	Notifications        FeishuNotificationConfig  `json:"notifications,omitempty"`
	Outbound             core.FeishuOutboundConfig `json:"outbound,omitempty"`
}

// FeishuNotificationConfig controls task-completion @mention reminders and centralized DM receipts.
// Pointer fields preserve backward-compatible enabled defaults when absent from legacy config files.
type FeishuNotificationConfig struct {
	MentionOnComplete   *bool `json:"mention_on_complete,omitempty"`    // default: true
	DMReceiptOnComplete *bool `json:"dm_receipt_on_complete,omitempty"` // default: true
	MinDurationSec      *int  `json:"min_duration_sec,omitempty"`       // default: 15 (0 = always)
	PublicGroupMention  *bool `json:"public_group_mention,omitempty"`   // default: false
}

func (n FeishuNotificationConfig) EffectiveMentionOnComplete() bool {
	if n.MentionOnComplete == nil {
		return true
	}
	return *n.MentionOnComplete
}

func (n FeishuNotificationConfig) EffectiveDMReceiptOnComplete() bool {
	if n.DMReceiptOnComplete == nil {
		return true
	}
	return *n.DMReceiptOnComplete
}

func (n FeishuNotificationConfig) EffectiveMinDurationSec() int {
	if n.MinDurationSec == nil {
		return 15
	}
	if *n.MinDurationSec < 0 {
		return 0
	}
	return *n.MinDurationSec
}

func (n FeishuNotificationConfig) EffectivePublicGroupMention() bool {
	if n.PublicGroupMention == nil {
		return false
	}
	return *n.PublicGroupMention
}

type FeishuBotConfig struct {
	Enabled      bool   `json:"enabled"`
	AppID        string `json:"app_id"`
	AppSecret    string `json:"app_secret,omitempty"`
	AppSecretEnv string `json:"app_secret_env,omitempty"`
	Brand        string `json:"brand,omitempty"`
	OwnerOpenID  string `json:"owner_open_id,omitempty"`
	Mode         string `json:"mode"`
}

func (b FeishuBotConfig) EffectiveAppSecret() string {
	if b.AppSecret != "" {
		return b.AppSecret
	}
	if b.AppSecretEnv != "" {
		return os.Getenv(b.AppSecretEnv)
	}
	return os.Getenv("FEISHU_APP_SECRET")
}

func (b FeishuBotConfig) EffectiveBrand() string {
	if b.Brand == "lark" {
		return "lark"
	}
	return "feishu"
}

type FeishuUserIngestorConfig struct {
	Enabled          bool                          `json:"enabled"`
	TokenRefreshLock string                        `json:"token_refresh_lock"`
	RateLimit        RateLimitConfig               `json:"rate_limit"`
	Watchlist        FeishuWatchlist               `json:"watchlist"`
	DigestCron       string                        `json:"digest_cron"`
	AutoDispatch     core.FeishuAutoDispatchConfig `json:"auto_dispatch"`
}

type RateLimitConfig struct {
	QPS               float64 `json:"qps"`
	Burst             int     `json:"burst"`
	RespectRetryAfter bool    `json:"respect_retry_after"`
}

type FeishuWatchlist struct {
	IncludeFeedShortcuts bool     `json:"include_feed_shortcuts"`
	ExtraChatIDs         []string `json:"extra_chat_ids"`
	MaxTotalChats        int      `json:"max_total_chats"`
	PollIntervalSec      int      `json:"poll_interval_sec"`
	OnlyUnread           bool     `json:"only_unread"`
}

type WorkersConfig struct {
	DefaultInteractive string                       `json:"default_interactive"`
	DefaultBackground  string                       `json:"default_background"`
	Entries            map[string]WorkerEntryConfig `json:"entries"`
}

type WorkerEntryConfig struct {
	Type            string   `json:"type"`
	Command         string   `json:"command,omitempty"`
	Args            []string `json:"args,omitempty"`
	AllowBackground bool     `json:"allow_background"`
}

type OneContextConfig struct {
	VaultDir             string `json:"vault_dir"`
	SkillsDir            string `json:"skills_dir"`
	EnableHistoryIndexer bool   `json:"enable_history_indexer"`
}

func Default() Config {
	return Config{
		Daemon: DaemonConfig{
			ListenAddr:  "127.0.0.1:7788",
			SocketPath:  "~/.axon/axond.sock",
			DataDir:     "~/.axon",
			DefaultZone: "default",
		},
		Feishu: FeishuConfig{
			Bot: FeishuBotConfig{
				Enabled:      false,
				AppSecretEnv: "FEISHU_APP_SECRET",
				Brand:        "feishu",
				Mode:         "websocket",
			},
			UserIngestor: FeishuUserIngestorConfig{
				Enabled:          false,
				TokenRefreshLock: "singleflight",
				RateLimit: RateLimitConfig{
					QPS:               2,
					Burst:             5,
					RespectRetryAfter: true,
				},
				Watchlist: FeishuWatchlist{
					IncludeFeedShortcuts: true,
					MaxTotalChats:        20,
					PollIntervalSec:      90,
					OnlyUnread:           true,
				},
				DigestCron: "0 12,18 * * 1-5",
				AutoDispatch: core.FeishuAutoDispatchConfig{
					SelfCommandEnabled: true,
					AutoAlertEnabled:   false,
					AutoAlertMinLevel:  "P0",
					AutoAlertTarget:    "super",
					MaxPerHour:         12,
					NotifyFeishu:       true,
				},
			},
			Outbound: core.FeishuOutboundConfig{
				Enabled:         boolPtr(true),
				BotPolicyMode:   core.OutboundPolicyWhitelistOrApproval,
				RateLimitPerMin: core.DefaultOutboundRateLimitPerMin,
			},
		},
		Workers: WorkersConfig{
			DefaultInteractive: "pi",
			DefaultBackground:  "pi",
			Entries: map[string]WorkerEntryConfig{
				"claude": {
					Type:            "cli",
					Command:         "claude",
					AllowBackground: false,
				},
				"codex": {
					Type:            "cli",
					Command:         "codex",
					AllowBackground: false,
				},
				"pi": {
					Type:            "cli",
					Command:         "pi",
					AllowBackground: true,
				},
				"gemini": {
					Type:            "cli",
					Command:         "gemini",
					AllowBackground: false,
				},
				"agy": {
					Type:            "cli",
					Command:         "agy",
					AllowBackground: false,
				},
				"deepseek": {
					Type:            "dsh",
					Command:         "dsh",
					AllowBackground: true,
				},
			},
		},
		OneContext: OneContextConfig{
			VaultDir:             "~/.axon/vault",
			SkillsDir:            "~/.axon/skills",
			EnableHistoryIndexer: true,
		},
		Utility: core.UtilityConfig{
			AutoSummarize:       true,
			Engine:              "pi",
			Model:               "",
			Thinking:            "off",
			AutoAdoptUploads:    boolPtr(true),
			AutoAdoptCloudLocal: boolPtr(true),
			AutoClassifyAdopted: boolPtr(true),
			AutoArchiveNoise:    boolPtr(true),
			AutoConsolidateTags: boolPtr(true),
			TagMergeThreshold:   15,
		},
		Dream: core.DreamConfig{
			Enabled:                  true,
			Hour:                     3,
			Minute:                   30,
			LookbackHrs:              24,
			NotifyFeishu:             true,
			ConsolidateEveryDays:     7,
			AutoConsolidateThreshold: 24,
		},
		Watchdog: core.WatchdogConfig{
			Enabled:      true,
			StallMinutes: 12,
			NotifyFeishu: true,
		},
		SuperRouting: core.DefaultSuperRoutingConfig(),
		Todos:        core.DefaultTodoReminderConfig(),
		Auth: AuthConfig{
			Mode:          "none",
			AdminTokenEnv: "AXON_ADMIN_TOKEN",
		},
		Routing: routing.DefaultPolicy(),
	}
}

func LoadFile(path string) (Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config %q: %w", path, err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config %q: %w", path, err)
	}
	// Migrate away from legacy mock test engine automatically if present in old config files.
	delete(cfg.Workers.Entries, "mock")
	if cfg.Workers.DefaultInteractive == "mock" {
		cfg.Workers.DefaultInteractive = "pi"
	}
	if cfg.Workers.DefaultBackground == "mock" {
		cfg.Workers.DefaultBackground = "pi"
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func SaveFile(path string, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	raw = append(raw, '\n')
	f, err := os.CreateTemp(dir, ".axon-cfg-*")
	if err != nil {
		return fmt.Errorf("create config tmp: %w", err)
	}
	tmpName := f.Name()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("chmod config tmp: %w", err)
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write config tmp: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close config tmp: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("rename config tmp: %w", err)
	}
	return nil
}

// Validate enforces Axon's compliance and anti-ban safety boundaries.
func (c Config) Validate() error {
	if c.Daemon.ListenAddr == "" {
		return errors.New("daemon.listen_addr must not be empty")
	}
	if c.Daemon.DefaultZone == "" {
		return errors.New("daemon.default_zone must not be empty")
	}
	if strings.TrimSpace(c.Daemon.PublicURL) != "" {
		if _, err := NormalizePublicURL(c.Daemon.PublicURL); err != nil {
			return err
		}
	}
	if strings.TrimSpace(c.Daemon.BasePath) != "" {
		if _, err := NormalizeBasePath(c.Daemon.BasePath); err != nil {
			return err
		}
	}

	ui := c.Feishu.UserIngestor
	if ui.Enabled {
		if ui.Watchlist.MaxTotalChats <= 0 || ui.Watchlist.MaxTotalChats > MaxAllowedWatchlistChats {
			return fmt.Errorf("feishu.user_ingestor.watchlist.max_total_chats must be in 1..%d, got %d",
				MaxAllowedWatchlistChats, ui.Watchlist.MaxTotalChats)
		}
		if ui.Watchlist.PollIntervalSec < MinPollIntervalSec {
			return fmt.Errorf("feishu.user_ingestor.watchlist.poll_interval_sec must be >= %d to prevent rate-limit risk, got %d",
				MinPollIntervalSec, ui.Watchlist.PollIntervalSec)
		}
		if ui.RateLimit.QPS <= 0 || ui.RateLimit.QPS > MaxAllowedPollerQPS {
			return fmt.Errorf("feishu.user_ingestor.rate_limit.qps must be in (0, %d], got %.2f",
				MaxAllowedPollerQPS, ui.RateLimit.QPS)
		}
		if !ui.RateLimit.RespectRetryAfter {
			return errors.New("feishu.user_ingestor.rate_limit.respect_retry_after must be true")
		}
	}

	if bg := c.Workers.DefaultBackground; bg != "" {
		entry, ok := c.Workers.Entries[bg]
		if !ok {
			return fmt.Errorf("workers.default_background %q not found in workers.entries", bg)
		}
		if !entry.AllowBackground {
			return fmt.Errorf("workers.default_background %q is not permitted for background automation (allow_background=false)", bg)
		}
	}

	return nil
}

func boolPtr(v bool) *bool { return &v }
