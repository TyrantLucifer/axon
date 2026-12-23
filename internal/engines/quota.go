package engines

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

const (
	defaultQuotaCacheTTL  = 60 * time.Second
	errorQuotaCacheTTL    = 10 * time.Second
	defaultQuotaFetchWait = 15 * time.Second
)

type cachedQuotaEntry struct {
	snap      core.SubscriptionQuotaSnapshot
	fetchedAt time.Time
	isError   bool
}

type quotaFlight struct {
	done chan struct{}
	snap core.SubscriptionQuotaSnapshot
}

type quotaTarget struct {
	name     string
	label    string
	provider worker.QuotaProvider
}

// QuotaOverview fetches subscription quota / rate-limit snapshots strictly on-demand
// across all mounted engines that implement worker.QuotaProvider (e.g. Codex via
// `codex app-server` and Antigravity CLI via `agy usage --json`).
//
// Results are cached in-memory for 60s (10s for errors) and deduplicated via
// per-adapter single-flight to avoid hammering upstream subscription endpoints.
// There is intentionally NO background polling loop (Anti-Ban compliance).
func (m *Manager) QuotaOverview(ctx context.Context, refresh bool) core.SubscriptionQuotaOverview {
	targets := m.collectQuotaTargets()
	now := time.Now().UTC()
	if len(targets) == 0 {
		return core.SubscriptionQuotaOverview{
			Items:     []core.SubscriptionQuotaSnapshot{},
			FetchedAt: now,
			Cached:    false,
		}
	}

	items := make([]core.SubscriptionQuotaSnapshot, len(targets))
	cachedFlags := make([]bool, len(targets))

	var wg sync.WaitGroup
	for i, tgt := range targets {
		wg.Add(1)
		go func(idx int, t quotaTarget) {
			defer wg.Done()
			snap, cached := m.fetchAdapterQuota(ctx, t, refresh)
			items[idx] = snap
			cachedFlags[idx] = cached
		}(i, tgt)
	}
	wg.Wait()

	allCached := true
	latest := time.Time{}
	for i, it := range items {
		if !cachedFlags[i] {
			allCached = false
		}
		if it.FetchedAt.After(latest) {
			latest = it.FetchedAt
		}
	}
	if latest.IsZero() {
		latest = now
	}

	return core.SubscriptionQuotaOverview{
		Items:     items,
		FetchedAt: latest,
		Cached:    allCached,
	}
}

func (m *Manager) collectQuotaTargets() []quotaTarget {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var targets []quotaTarget
	for _, sp := range m.specs {
		entry, ok := m.mountedAdapters[sp.Name]
		if !ok || entry.adapter == nil {
			continue
		}
		if !entry.adapter.Capabilities().SupportsQuota {
			continue
		}
		qp, ok := entry.adapter.(worker.QuotaProvider)
		if !ok {
			continue
		}
		label := strings.TrimSpace(sp.Label)
		if label == "" {
			label = sp.Name
		}
		targets = append(targets, quotaTarget{
			name:     sp.Name,
			label:    label,
			provider: qp,
		})
	}
	return targets
}

func (m *Manager) effectiveQuotaTTL() time.Duration {
	if m.quotaCacheTTL > 0 {
		return m.quotaCacheTTL
	}
	return defaultQuotaCacheTTL
}

func (m *Manager) fetchAdapterQuota(ctx context.Context, tgt quotaTarget, refresh bool) (core.SubscriptionQuotaSnapshot, bool) {
	ttl := m.effectiveQuotaTTL()

	m.quotaMu.Lock()
	if m.quotaCache == nil {
		m.quotaCache = make(map[string]cachedQuotaEntry)
	}
	if m.quotaInFlight == nil {
		m.quotaInFlight = make(map[string]*quotaFlight)
	}

	if !refresh {
		if entry, ok := m.quotaCache[tgt.name]; ok {
			entryTTL := ttl
			if entry.isError && errorQuotaCacheTTL < entryTTL {
				entryTTL = errorQuotaCacheTTL
			}
			if time.Since(entry.fetchedAt) < entryTTL {
				snap := entry.snap
				m.quotaMu.Unlock()
				return snap, true
			}
		}
	}

	if flight, ok := m.quotaInFlight[tgt.name]; ok {
		m.quotaMu.Unlock()
		select {
		case <-flight.done:
			return flight.snap, false
		case <-ctx.Done():
			return core.SubscriptionQuotaSnapshot{
				Adapter:   tgt.name,
				Label:     tgt.label,
				Available: false,
				FetchedAt: time.Now().UTC(),
				Error:     sanitizeManagerQuotaError(ctx.Err()),
			}, false
		}
	}

	flight := &quotaFlight{done: make(chan struct{})}
	m.quotaInFlight[tgt.name] = flight
	m.quotaMu.Unlock()

	go func() {
		fetchCtx, cancel := context.WithTimeout(context.Background(), defaultQuotaFetchWait)
		defer cancel()

		snap, err := tgt.provider.FetchQuota(fetchCtx)
		now := time.Now().UTC()
		if snap.Adapter == "" {
			snap.Adapter = tgt.name
		}
		if snap.Label == "" {
			snap.Label = tgt.label
		}
		if snap.FetchedAt.IsZero() {
			snap.FetchedAt = now
		}
		isErr := err != nil || !snap.Available
		if err != nil && strings.TrimSpace(snap.Error) == "" {
			snap.Error = sanitizeManagerQuotaError(err)
		}

		flight.snap = snap

		m.quotaMu.Lock()
		m.quotaCache[tgt.name] = cachedQuotaEntry{
			snap:      snap,
			fetchedAt: now,
			isError:   isErr,
		}
		if cur, ok := m.quotaInFlight[tgt.name]; ok && cur == flight {
			delete(m.quotaInFlight, tgt.name)
		}
		m.quotaMu.Unlock()

		close(flight.done)
	}()

	select {
	case <-flight.done:
		return flight.snap, false
	case <-ctx.Done():
		return core.SubscriptionQuotaSnapshot{
			Adapter:   tgt.name,
			Label:     tgt.label,
			Available: false,
			FetchedAt: time.Now().UTC(),
			Error:     sanitizeManagerQuotaError(ctx.Err()),
		}, false
	}
}

func sanitizeManagerQuotaError(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "查询超时，请稍后重试"
	case errors.Is(err, context.Canceled):
		return "查询已取消"
	default:
		return "查询订阅额度失败，请检查 CLI 状态与网络连接"
	}
}
