package engines

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/worker"
)

type fakeQuotaAdapter struct {
	name          string
	supportsQuota bool
	calls         atomic.Int32
	delay         time.Duration
	fn            func(ctx context.Context, call int32) (core.SubscriptionQuotaSnapshot, error)
}

func (f *fakeQuotaAdapter) Name() string { return f.name }
func (f *fakeQuotaAdapter) Capabilities() worker.WorkerCaps {
	return worker.WorkerCaps{SupportsQuota: f.supportsQuota}
}
func (f *fakeQuotaAdapter) Start(_ context.Context, _ worker.StartWorkerReq) (worker.WorkerHandle, error) {
	return nil, errors.New("not implemented")
}
func (f *fakeQuotaAdapter) FetchQuota(ctx context.Context) (core.SubscriptionQuotaSnapshot, error) {
	n := f.calls.Add(1)
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return core.SubscriptionQuotaSnapshot{Adapter: f.name, Error: ctx.Err().Error()}, ctx.Err()
		}
	}
	if f.fn != nil {
		return f.fn(ctx, n)
	}
	return core.SubscriptionQuotaSnapshot{
		Adapter:   f.name,
		Available: true,
		Protocol:  "test",
		FetchedAt: time.Now().UTC(),
		Windows: []core.QuotaWindow{{
			ID:           "w1",
			Label:        "5 小时窗口",
			UsedPercent:  10,
			RemainingPct: 90,
		}},
	}, nil
}

func TestQuotaOverviewCacheRefreshSingleFlightAndIsolation(t *testing.T) {
	codexFake := &fakeQuotaAdapter{
		name:          "codex",
		supportsQuota: true,
		delay:         40 * time.Millisecond,
	}
	agyFake := &fakeQuotaAdapter{
		name:          "agy",
		supportsQuota: true,
		fn: func(_ context.Context, call int32) (core.SubscriptionQuotaSnapshot, error) {
			if call == 1 {
				return core.SubscriptionQuotaSnapshot{Adapter: "agy", Available: false}, errors.New("login expired for secret-mgr@example.com acct_123")
			}
			return core.SubscriptionQuotaSnapshot{
				Adapter:   "agy",
				Available: true,
				Protocol:  "agy-cli",
				FetchedAt: time.Now().UTC(),
				Windows:   []core.QuotaWindow{{ID: "g-5h", Label: "5 小时窗口", UsedPercent: 5, RemainingPct: 95}},
			}, nil
		},
	}
	piFake := &fakeQuotaAdapter{name: "pi", supportsQuota: false}

	mgr := &Manager{
		specs: []EngineSpec{
			{Name: "pi", Label: "Pi"},
			{Name: "codex", Label: "Codex"},
			{Name: "agy", Label: "Antigravity CLI"},
		},
		mountedAdapters: map[string]mountedAdapterEntry{
			"pi":    {adapter: piFake},
			"codex": {adapter: codexFake},
			"agy":   {adapter: agyFake},
		},
		quotaCacheTTL: time.Minute,
	}

	// Concurrent callers must coalesce via single-flight (only 1 call per quota-capable adapter).
	var wg sync.WaitGroup
	results := make([]core.SubscriptionQuotaOverview, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = mgr.QuotaOverview(context.Background(), false)
		}(i)
	}
	wg.Wait()

	if got := codexFake.calls.Load(); got != 1 {
		t.Fatalf("expected single-flight codex calls=1, got %d", got)
	}
	if got := agyFake.calls.Load(); got != 1 {
		t.Fatalf("expected single-flight agy calls=1, got %d", got)
	}
	if got := piFake.calls.Load(); got != 0 {
		t.Fatalf("expected non-quota adapter pi calls=0, got %d", got)
	}

	ov := results[0]
	if len(ov.Items) != 2 {
		t.Fatalf("expected 2 quota items, got %d", len(ov.Items))
	}
	if ov.Items[0].Adapter != "codex" || !ov.Items[0].Available || ov.Items[0].Label != "Codex" {
		t.Fatalf("unexpected codex item: %+v", ov.Items[0])
	}
	if ov.Items[1].Adapter != "agy" || ov.Items[1].Available || ov.Items[1].Error != "查询订阅额度失败，请检查 CLI 状态与网络连接" {
		t.Fatalf("expected sanitized isolated agy error snapshot, got %+v", ov.Items[1])
	}

	// Subsequent non-refresh call hits cache with zero new provider invocations.
	cachedOv := mgr.QuotaOverview(context.Background(), false)
	if !cachedOv.Cached {
		t.Fatalf("expected cached=true on second call")
	}
	if codexFake.calls.Load() != 1 || agyFake.calls.Load() != 1 {
		t.Fatalf("expected cached hit without extra calls, got codex=%d agy=%d", codexFake.calls.Load(), agyFake.calls.Load())
	}

	// Explicit refresh=true bypasses cache and recovers agy on call #2.
	refreshedOv := mgr.QuotaOverview(context.Background(), true)
	if refreshedOv.Cached {
		t.Fatalf("expected cached=false on refresh=true")
	}
	if codexFake.calls.Load() != 2 || agyFake.calls.Load() != 2 {
		t.Fatalf("expected refresh to invoke providers again, got codex=%d agy=%d", codexFake.calls.Load(), agyFake.calls.Load())
	}
	if !refreshedOv.Items[1].Available {
		t.Fatalf("expected agy recovered on refresh, got %+v", refreshedOv.Items[1])
	}
}
