package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

const codexQuotaFetchTimeout = 12 * time.Second

type codexRateLimitWindow struct {
	UsedPercent        float64 `json:"usedPercent"`
	WindowDurationMins int     `json:"windowDurationMins"`
	ResetsAt           int64   `json:"resetsAt"`
}

type codexCreditsSnapshot struct {
	HasCredits bool    `json:"hasCredits"`
	Unlimited  bool    `json:"unlimited"`
	Balance    *string `json:"balance"`
}

type codexRateLimitSnapshot struct {
	LimitID   string                `json:"limitId"`
	LimitName *string               `json:"limitName"`
	Primary   *codexRateLimitWindow `json:"primary"`
	Secondary *codexRateLimitWindow `json:"secondary"`
	Credits   *codexCreditsSnapshot `json:"credits"`
	PlanType  *string               `json:"planType"`
}

type codexRateLimitsReadResult struct {
	OrdinaryUsageAllowed  *bool                              `json:"ordinaryUsageAllowed"`
	RateLimits            *codexRateLimitSnapshot            `json:"rateLimits"`
	RateLimitsByLimitID   map[string]*codexRateLimitSnapshot `json:"rateLimitsByLimitId"`
	RateLimitResetCredits *struct {
		AvailableCount int `json:"availableCount"`
	} `json:"rateLimitResetCredits"`
}

// codexAccountReadResult deliberately omits PII fields (email, userId, accountId).
type codexAccountReadResult struct {
	Account *struct {
		Type     string `json:"type"`
		PlanType string `json:"planType"`
	} `json:"account"`
}

// codexQuotaCache stores passively observed account/updated and account/rateLimits/updated
// notifications from the shared codex app-server daemon. All operations are strictly in-memory
// and non-blocking so they are safe to invoke from codexAppServerConn.readLoop.
type codexQuotaCache struct {
	mu           sync.Mutex
	authMode     string
	planType     string
	byLimitID    map[string]*codexRateLimitSnapshot
	fallback     *codexRateLimitSnapshot
	lastPushTime time.Time
}

func newCodexQuotaCache() *codexQuotaCache {
	return &codexQuotaCache{
		byLimitID: make(map[string]*codexRateLimitSnapshot),
	}
}

func (c *codexQuotaCache) handleAccountNotification(method string, params json.RawMessage) {
	if c == nil || len(params) == 0 {
		return
	}
	switch method {
	case "account/updated":
		var payload struct {
			AuthMode string `json:"authMode"`
			PlanType string `json:"planType"`
		}
		if json.Unmarshal(params, &payload) != nil {
			return
		}
		c.mu.Lock()
		if v := strings.TrimSpace(payload.AuthMode); v != "" {
			c.authMode = v
		}
		if v := strings.TrimSpace(payload.PlanType); v != "" {
			c.planType = v
		}
		c.mu.Unlock()
	case "account/rateLimits/updated":
		var payload struct {
			RateLimits *codexRateLimitSnapshot `json:"rateLimits"`
		}
		if json.Unmarshal(params, &payload) != nil || payload.RateLimits == nil {
			return
		}
		c.mu.Lock()
		c.mergeRateLimitLocked(payload.RateLimits)
		c.lastPushTime = time.Now().UTC()
		c.mu.Unlock()
	}
}

func (c *codexQuotaCache) mergeRateLimitLocked(incoming *codexRateLimitSnapshot) {
	if incoming == nil {
		return
	}
	if incoming.PlanType != nil && strings.TrimSpace(*incoming.PlanType) != "" {
		c.planType = strings.TrimSpace(*incoming.PlanType)
	}
	lid := strings.TrimSpace(incoming.LimitID)
	if lid == "" {
		c.fallback = mergeCodexRateLimitSnapshot(c.fallback, incoming)
		return
	}
	c.byLimitID[lid] = mergeCodexRateLimitSnapshot(c.byLimitID[lid], incoming)
}

func (c *codexQuotaCache) recordReadResult(res *codexRateLimitsReadResult, authMode, planType string) (string, string) {
	if c == nil {
		return authMode, planType
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if strings.TrimSpace(authMode) != "" {
		c.authMode = strings.TrimSpace(authMode)
	}
	if strings.TrimSpace(planType) != "" {
		c.planType = strings.TrimSpace(planType)
	}
	if res != nil {
		if len(res.RateLimitsByLimitID) > 0 {
			for k, snap := range res.RateLimitsByLimitID {
				if snap == nil {
					continue
				}
				clone := cloneCodexRateLimitSnapshot(snap)
				if strings.TrimSpace(clone.LimitID) == "" {
					clone.LimitID = k
				}
				c.byLimitID[clone.LimitID] = clone
				if clone.PlanType != nil && strings.TrimSpace(*clone.PlanType) != "" {
					c.planType = strings.TrimSpace(*clone.PlanType)
				}
			}
		} else if res.RateLimits != nil {
			c.mergeRateLimitLocked(cloneCodexRateLimitSnapshot(res.RateLimits))
		}
	}
	return c.authMode, c.planType
}

func (c *codexQuotaCache) accountMeta() (authMode, planType string) {
	if c == nil {
		return "", ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.authMode, c.planType
}

func mergeCodexRateLimitSnapshot(base, delta *codexRateLimitSnapshot) *codexRateLimitSnapshot {
	if delta == nil {
		return cloneCodexRateLimitSnapshot(base)
	}
	out := cloneCodexRateLimitSnapshot(base)
	if out == nil {
		out = &codexRateLimitSnapshot{}
	}
	if strings.TrimSpace(delta.LimitID) != "" {
		out.LimitID = strings.TrimSpace(delta.LimitID)
	}
	if delta.LimitName != nil && strings.TrimSpace(*delta.LimitName) != "" {
		v := strings.TrimSpace(*delta.LimitName)
		out.LimitName = &v
	}
	if delta.Primary != nil {
		w := *delta.Primary
		out.Primary = &w
	}
	if delta.Secondary != nil {
		w := *delta.Secondary
		out.Secondary = &w
	}
	if delta.Credits != nil {
		cr := *delta.Credits
		if delta.Credits.Balance != nil {
			b := *delta.Credits.Balance
			cr.Balance = &b
		}
		out.Credits = &cr
	}
	if delta.PlanType != nil && strings.TrimSpace(*delta.PlanType) != "" {
		v := strings.TrimSpace(*delta.PlanType)
		out.PlanType = &v
	}
	return out
}

func cloneCodexRateLimitSnapshot(src *codexRateLimitSnapshot) *codexRateLimitSnapshot {
	if src == nil {
		return nil
	}
	out := &codexRateLimitSnapshot{LimitID: src.LimitID}
	if src.LimitName != nil {
		v := *src.LimitName
		out.LimitName = &v
	}
	if src.Primary != nil {
		w := *src.Primary
		out.Primary = &w
	}
	if src.Secondary != nil {
		w := *src.Secondary
		out.Secondary = &w
	}
	if src.Credits != nil {
		cr := *src.Credits
		if src.Credits.Balance != nil {
			b := *src.Credits.Balance
			cr.Balance = &b
		}
		out.Credits = &cr
	}
	if src.PlanType != nil {
		v := *src.PlanType
		out.PlanType = &v
	}
	return out
}

// FetchQuota queries Codex's live subscription quota and rate-limit windows over
// OpenAI's official `codex app-server` JSON-RPC protocol (`account/rateLimits/read`),
// reusing the adapter's shared persistent daemon when available.
func (d *CodexDriver) FetchQuota(ctx context.Context, adapter *Adapter) (core.SubscriptionQuotaSnapshot, error) {
	now := time.Now().UTC()
	snap := core.SubscriptionQuotaSnapshot{
		Adapter:   d.Name(),
		Protocol:  "codex-app-server",
		Source:    "rpc",
		FetchedAt: now,
	}

	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, codexQuotaFetchTimeout)
		defer cancel()
	}

	cfg := d.BuildAppServerConfig(worker.StartWorkerReq{})
	var (
		conn      *codexAppServerConn
		temporary bool
		err       error
		cache     *codexQuotaCache
	)
	if adapter != nil && adapter.codexPool != nil {
		cache = adapter.codexPool.quotaCache
		conn, err = adapter.codexPool.EnsureConn(ctx, cfg)
	} else {
		temporary = true
		conn, err = startCodexAppServerConn(ctx, d.Name(), cfg)
	}
	if err != nil {
		snap.Error = classifyQuotaError(err, err.Error())
		return snap, err
	}
	if temporary {
		defer func() { _ = conn.Close() }()
	}

	var rlRes codexRateLimitsReadResult
	if err := conn.Call(ctx, "account/rateLimits/read", map[string]any{}, &rlRes); err != nil {
		snap.Error = classifyQuotaError(err, err.Error())
		return snap, fmt.Errorf("codex account/rateLimits/read: %w", err)
	}

	authMode, planType := cache.accountMeta()
	if rlRes.RateLimits != nil && rlRes.RateLimits.PlanType != nil && strings.TrimSpace(*rlRes.RateLimits.PlanType) != "" {
		planType = strings.TrimSpace(*rlRes.RateLimits.PlanType)
	}
	if authMode == "" || planType == "" {
		// Best-effort account metadata lookup (only non-PII type/planType are decoded).
		var acctRes codexAccountReadResult
		if err := conn.Call(ctx, "account/read", map[string]any{}, &acctRes); err == nil && acctRes.Account != nil {
			if authMode == "" {
				authMode = strings.TrimSpace(acctRes.Account.Type)
			}
			if planType == "" {
				planType = strings.TrimSpace(acctRes.Account.PlanType)
			}
		}
	}
	authMode, planType = cache.recordReadResult(&rlRes, authMode, planType)

	return buildCodexQuotaSnapshot(&rlRes, authMode, planType, time.Now().UTC()), nil
}

func buildCodexQuotaSnapshot(res *codexRateLimitsReadResult, authMode, planType string, now time.Time) core.SubscriptionQuotaSnapshot {
	snap := core.SubscriptionQuotaSnapshot{
		Adapter:   "codex",
		Available: true,
		Protocol:  "codex-app-server",
		Source:    "rpc",
		AuthMode:  strings.TrimSpace(authMode),
		PlanType:  strings.TrimSpace(planType),
		FetchedAt: now,
		Note:      "经由官方 codex app-server (account/rateLimits/read) 实时获取",
	}
	if res == nil {
		snap.Available = false
		return snap
	}
	if res.OrdinaryUsageAllowed != nil {
		v := *res.OrdinaryUsageAllowed
		snap.UsageAllowed = &v
	}
	if res.RateLimitResetCredits != nil && res.RateLimitResetCredits.AvailableCount > 0 {
		snap.ResetCredits = res.RateLimitResetCredits.AvailableCount
	}

	var entries []*codexRateLimitSnapshot
	if len(res.RateLimitsByLimitID) > 0 {
		keys := make([]string, 0, len(res.RateLimitsByLimitID))
		for k, v := range res.RateLimitsByLimitID {
			if v != nil {
				keys = append(keys, k)
			}
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i] == "codex" && keys[j] != "codex" {
				return true
			}
			if keys[j] == "codex" && keys[i] != "codex" {
				return false
			}
			return keys[i] < keys[j]
		})
		for _, k := range keys {
			entry := cloneCodexRateLimitSnapshot(res.RateLimitsByLimitID[k])
			if strings.TrimSpace(entry.LimitID) == "" {
				entry.LimitID = k
			}
			entries = append(entries, entry)
		}
	} else if res.RateLimits != nil {
		entries = append(entries, res.RateLimits)
	}

	for _, entry := range entries {
		if entry == nil {
			continue
		}
		if snap.PlanType == "" && entry.PlanType != nil {
			snap.PlanType = strings.TrimSpace(*entry.PlanType)
		}
		if snap.Credits == nil && entry.Credits != nil && (entry.Credits.HasCredits || entry.Credits.Unlimited) {
			bal := ""
			if entry.Credits.Balance != nil {
				bal = formatCodexCreditsBalance(*entry.Credits.Balance)
			}
			snap.Credits = &core.QuotaCredits{
				HasCredits: entry.Credits.HasCredits,
				Unlimited:  entry.Credits.Unlimited,
				Balance:    bal,
			}
		}
		groupName := strings.TrimSpace(entry.LimitID)
		if entry.LimitName != nil && strings.TrimSpace(*entry.LimitName) != "" {
			groupName = strings.TrimSpace(*entry.LimitName)
		}
		if groupName == "" || strings.EqualFold(groupName, "codex") {
			groupName = "Codex"
		}
		if entry.Primary != nil {
			snap.Windows = append(snap.Windows, normalizeCodexWindow(entry.LimitID, groupName, "primary", entry.Primary))
		}
		if entry.Secondary != nil {
			snap.Windows = append(snap.Windows, normalizeCodexWindow(entry.LimitID, groupName, "secondary", entry.Secondary))
		}
	}

	return snap
}

func normalizeCodexWindow(limitID, group, slot string, w *codexRateLimitWindow) core.QuotaWindow {
	used := clampPercent(w.UsedPercent)
	remaining := math.Round((100.0-used)*10) / 10
	used = math.Round(used*10) / 10
	winKey, winLabel := describeWindowMinutes(w.WindowDurationMins, slot)
	id := strings.TrimSpace(limitID)
	if id == "" {
		id = "codex"
	}
	id = id + "-" + slot
	var resetsAt *time.Time
	if w.ResetsAt > 0 {
		t := time.Unix(w.ResetsAt, 0).UTC()
		resetsAt = &t
	}
	return core.QuotaWindow{
		ID:           id,
		Group:        group,
		Label:        winLabel,
		Window:       winKey,
		WindowMins:   w.WindowDurationMins,
		UsedPercent:  used,
		RemainingPct: remaining,
		ResetsAt:     resetsAt,
	}
}

func describeWindowMinutes(mins int, slot string) (key string, label string) {
	switch {
	case mins == 300:
		return "5h", "5 小时窗口"
	case mins == 10080:
		return "weekly", "周额度窗口"
	case mins > 0 && mins%1440 == 0:
		days := mins / 1440
		return fmt.Sprintf("%dd", days), fmt.Sprintf("%d 天窗口", days)
	case mins > 0 && mins%60 == 0:
		hours := mins / 60
		return fmt.Sprintf("%dh", hours), fmt.Sprintf("%d 小时窗口", hours)
	case mins > 0:
		return fmt.Sprintf("%dm", mins), fmt.Sprintf("%d 分钟窗口", mins)
	default:
		if slot == "secondary" {
			return "secondary", "次级额度窗口"
		}
		return "primary", "主额度窗口"
	}
}

func clampPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func formatCodexCreditsBalance(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, ".") {
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
	}
	return s
}

// classifyQuotaError maps raw CLI/RPC errors into fixed, PII-free user-facing categories
// so raw stderr/stdout, account IDs, emails, tokens, or local paths are never exposed over HTTP.
func classifyQuotaError(err error, rawDetail string) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "查询超时，请稍后重试"
	}
	if errors.Is(err, context.Canceled) {
		return "查询已取消"
	}
	if errors.Is(err, exec.ErrNotFound) {
		return "未找到对应的 CLI 可执行文件"
	}
	lower := strings.ToLower(rawDetail)
	if err != nil {
		lower += " " + strings.ToLower(err.Error())
	}
	switch {
	case strings.Contains(lower, "deadline exceeded") || strings.Contains(lower, "timed out") || strings.Contains(lower, "timeout"):
		return "查询超时，请稍后重试"
	case strings.Contains(lower, "not logged in") ||
		strings.Contains(lower, "login") ||
		strings.Contains(lower, "sign in") ||
		strings.Contains(lower, "unauthenticated") ||
		strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "authentication") ||
		strings.Contains(lower, "credential") ||
		strings.Contains(lower, "-32000"):
		return "未登录或登录已过期，请先完成 CLI 登录"
	case strings.Contains(lower, "429") || strings.Contains(lower, "rate limit") || strings.Contains(lower, "too many requests"):
		return "请求过于频繁，请稍后重试"
	case strings.Contains(lower, "no such file") || strings.Contains(lower, "executable file not found"):
		return "未找到对应的 CLI 可执行文件"
	default:
		return "查询订阅额度失败，请检查 CLI 状态与网络连接"
	}
}
