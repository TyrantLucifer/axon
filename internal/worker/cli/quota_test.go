package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeExecScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatalf("write script %s: %v", name, err)
	}
	return p
}

func TestCodexDriverFetchQuotaViaMockAppServer(t *testing.T) {
	dir := t.TempDir()
	spawnCountFile := filepath.Join(dir, "spawns.txt")

	script := writeExecScript(t, dir, "mock-codex", `#!/usr/bin/env python3
import json, os, sys

with open(`+jsonQuote(spawnCountFile)+`, "a") as f:
    f.write("1\n")

for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    method = msg.get("method")
    mid = msg.get("id")
    if method == "initialize":
        print(json.dumps({"id": mid, "result": {"userAgent": "mock-codex/0.179.0"}}), flush=True)
        print(json.dumps({"method": "account/updated", "params": {"authMode": "chatgpt", "planType": "pro"}}), flush=True)
    elif method == "account/rateLimits/read":
        print(json.dumps({
            "id": mid,
            "result": {
                "ordinaryUsageAllowed": True,
                "rateLimits": {
                    "limitId": "codex",
                    "limitName": None,
                    "primary": {"usedPercent": 12.5, "windowDurationMins": 300, "resetsAt": 1798326391},
                    "secondary": {"usedPercent": 4, "windowDurationMins": 10080, "resetsAt": 1798900000},
                    "credits": {"hasCredits": True, "unlimited": False, "balance": "38991.249000"},
                    "planType": "pro"
                },
                "rateLimitsByLimitId": {
                    "codex": {
                        "limitId": "codex",
                        "limitName": None,
                        "primary": {"usedPercent": 12.5, "windowDurationMins": 300, "resetsAt": 1798326391},
                        "secondary": {"usedPercent": 4, "windowDurationMins": 10080, "resetsAt": 1798900000},
                        "credits": {"hasCredits": True, "unlimited": False, "balance": "38991.249000"},
                        "planType": "pro"
                    }
                },
                "rateLimitResetCredits": {"availableCount": 1}
            }
        }), flush=True)
    elif method == "account/read":
        print(json.dumps({
            "id": mid,
            "result": {
                "account": {"type": "chatgpt", "email": "secret-pii@example.com", "planType": "pro"},
                "userId": "user-secret-123"
            }
        }), flush=True)
`)

	adapter := NewCodexAdapter(script)
	defer func() { _ = adapter.Close() }()

	if !adapter.Capabilities().SupportsQuota {
		t.Fatalf("expected Codex Capabilities().SupportsQuota == true")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	snap, err := adapter.FetchQuota(ctx)
	if err != nil {
		t.Fatalf("FetchQuota error: %v", err)
	}
	if !snap.Available {
		t.Fatalf("expected snap.Available == true, got false (err=%q)", snap.Error)
	}
	if snap.Adapter != "codex" || snap.Protocol != "codex-app-server" || snap.Source != "rpc" {
		t.Fatalf("unexpected header: adapter=%q protocol=%q source=%q", snap.Adapter, snap.Protocol, snap.Source)
	}
	if snap.PlanType != "pro" || snap.AuthMode != "chatgpt" {
		t.Fatalf("unexpected plan/auth: plan=%q auth=%q", snap.PlanType, snap.AuthMode)
	}
	if snap.UsageAllowed == nil || !*snap.UsageAllowed {
		t.Fatalf("expected usage_allowed=true")
	}
	if snap.Credits == nil || !snap.Credits.HasCredits || snap.Credits.Balance != "38991.249" {
		t.Fatalf("unexpected credits: %+v", snap.Credits)
	}
	if snap.ResetCredits != 1 {
		t.Fatalf("expected reset_credits=1, got %d", snap.ResetCredits)
	}
	if len(snap.Windows) != 2 {
		t.Fatalf("expected 2 windows, got %d: %+v", len(snap.Windows), snap.Windows)
	}
	if snap.Windows[0].Window != "5h" || snap.Windows[0].UsedPercent != 12.5 || snap.Windows[0].RemainingPct != 87.5 {
		t.Fatalf("unexpected primary window: %+v", snap.Windows[0])
	}
	if snap.Windows[1].Window != "weekly" || snap.Windows[1].UsedPercent != 4 || snap.Windows[1].RemainingPct != 96 {
		t.Fatalf("unexpected secondary window: %+v", snap.Windows[1])
	}

	// Ensure PII from account/read is never serialized into the snapshot.
	rawSnap, _ := json.Marshal(snap)
	if strings.Contains(string(rawSnap), "secret-pii") || strings.Contains(string(rawSnap), "user-secret") {
		t.Fatalf("PII leaked into snapshot: %s", string(rawSnap))
	}

	// Second call must reuse the shared persistent codex app-server daemon (spawn count remains 1).
	if _, err := adapter.FetchQuota(ctx); err != nil {
		t.Fatalf("second FetchQuota error: %v", err)
	}
	spawnsRaw, err := os.ReadFile(spawnCountFile)
	if err != nil {
		t.Fatalf("read spawns file: %v", err)
	}
	if got := len(strings.Fields(string(spawnsRaw))); got != 1 {
		t.Fatalf("expected 1 shared app-server spawn, got %d", got)
	}
}

func TestCodexQuotaCacheSparseRollingMerge(t *testing.T) {
	cache := newCodexQuotaCache()
	cache.handleAccountNotification("account/updated", json.RawMessage(`{"authMode":"chatgpt","planType":"pro"}`))
	cache.handleAccountNotification("account/rateLimits/updated", json.RawMessage(`{"rateLimits":{"limitId":"codex","primary":{"usedPercent":10,"windowDurationMins":300,"resetsAt":1700000000},"planType":"pro"}}`))
	// Sparse update without planType must not clear previously observed planType.
	cache.handleAccountNotification("account/rateLimits/updated", json.RawMessage(`{"rateLimits":{"limitId":"codex","primary":{"usedPercent":25,"windowDurationMins":300,"resetsAt":1700000000}}}`))

	authMode, planType := cache.accountMeta()
	if authMode != "chatgpt" || planType != "pro" {
		t.Fatalf("expected preserved authMode=chatgpt planType=pro, got auth=%q plan=%q", authMode, planType)
	}
	cache.mu.Lock()
	got := cache.byLimitID["codex"]
	cache.mu.Unlock()
	if got == nil || got.Primary == nil || got.Primary.UsedPercent != 25 {
		t.Fatalf("expected merged primary usedPercent=25, got %+v", got)
	}
	if got.PlanType == nil || *got.PlanType != "pro" {
		t.Fatalf("expected preserved snapshot planType=pro, got %+v", got.PlanType)
	}
}

func TestAgyDriverFetchQuotaViaMockCLI(t *testing.T) {
	dir := t.TempDir()
	script := writeExecScript(t, dir, "mock-agy", `#!/bin/sh
if [ "$1" = "usage" ] && [ "$2" = "--json" ]; then
  printf '\rFetching usage...\n' >&2
  cat <<'EOF'
{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","name":"Weekly Limit Remaining","description":"refreshes soon","window":"weekly","remaining_fraction":0.9559,"reset_time":"2026-12-26T21:52:28Z"},{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.9899,"reset_time":"2026-12-20T14:06:04Z"}]},{"name":"Claude and GPT models","buckets":[{"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":1}]}]}}}
EOF
  exit 0
fi
echo "unexpected args: $@" >&2
exit 2
`)

	adapter := NewAgyAdapter(script)
	defer func() { _ = adapter.Close() }()

	if !adapter.Capabilities().SupportsQuota {
		t.Fatalf("expected Agy Capabilities().SupportsQuota == true")
	}

	// Simulate passive ACP session/new tier capture.
	adapter.acpPool.SetTierName("Google AI Ultra")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	snap, err := adapter.FetchQuota(ctx)
	if err != nil {
		t.Fatalf("FetchQuota error: %v", err)
	}
	if !snap.Available {
		t.Fatalf("expected available=true, got err=%q", snap.Error)
	}
	if snap.Adapter != "agy" || snap.Protocol != "agy-cli" || snap.Source != "cli" {
		t.Fatalf("unexpected header: %+v", snap)
	}
	if snap.PlanType != "Google AI Ultra" {
		t.Fatalf("expected PlanType='Google AI Ultra', got %q", snap.PlanType)
	}
	if len(snap.Windows) != 3 {
		t.Fatalf("expected 3 windows, got %d: %+v", len(snap.Windows), snap.Windows)
	}
	w0 := snap.Windows[0]
	if w0.ID != "gemini-weekly" || w0.Group != "Gemini Models" || w0.Window != "weekly" || w0.WindowMins != 10080 {
		t.Fatalf("unexpected w0 metadata: %+v", w0)
	}
	if w0.RemainingPct != 95.6 || w0.UsedPercent != 4.4 {
		t.Fatalf("unexpected w0 percents: rem=%.1f used=%.1f", w0.RemainingPct, w0.UsedPercent)
	}
	if w0.ResetsAt == nil || w0.ResetsAt.Format(time.RFC3339) != "2026-12-26T21:52:28Z" {
		t.Fatalf("unexpected w0 resetsAt: %v", w0.ResetsAt)
	}
}

func TestAgyDriverFetchQuotaErrorSanitization(t *testing.T) {
	dir := t.TempDir()
	script := writeExecScript(t, dir, "mock-agy-fail", `#!/bin/sh
echo "not logged in for user secret-alice@example.com account_id=acct_999 path=/home/alice/.gemini/creds.json" >&2
exit 1
`)
	adapter := NewAgyAdapter(script)
	defer func() { _ = adapter.Close() }()

	snap, err := adapter.FetchQuota(context.Background())
	if err == nil {
		t.Fatalf("expected error on non-zero exit")
	}
	if snap.Available {
		t.Fatalf("expected available=false on error")
	}
	if snap.Error != "未登录或登录已过期，请先完成 CLI 登录" {
		t.Fatalf("expected categorized login error, got %q", snap.Error)
	}
	raw, _ := json.Marshal(snap)
	for _, secret := range []string{"secret-alice@example.com", "acct_999", "/home/alice"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("PII %q leaked into agy error snapshot: %s", secret, string(raw))
		}
	}

	// JSON status=ERROR with PII in error field must also be sanitized.
	jsonErrSnap, err := parseAgyUsageJSON([]byte(`{"status":"ERROR","error":"unauthorized for bob@corp.example account=user-42"}`), "", time.Now().UTC())
	if err == nil {
		t.Fatalf("expected error on status=ERROR")
	}
	if jsonErrSnap.Error != "未登录或登录已过期，请先完成 CLI 登录" {
		t.Fatalf("expected categorized auth error, got %q", jsonErrSnap.Error)
	}
	rawJSONErr, _ := json.Marshal(jsonErrSnap)
	if strings.Contains(string(rawJSONErr), "bob@corp.example") || strings.Contains(string(rawJSONErr), "user-42") {
		t.Fatalf("PII leaked into agy JSON error snapshot: %s", string(rawJSONErr))
	}
}

func TestCodexDriverFetchQuotaErrorSanitization(t *testing.T) {
	dir := t.TempDir()
	script := writeExecScript(t, dir, "mock-codex-fail", `#!/usr/bin/env python3
import json, sys

for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    method = msg.get("method")
    mid = msg.get("id")
    if method == "initialize":
        print(json.dumps({"id": mid, "result": {"userAgent": "mock-codex/0.179.0"}}), flush=True)
    elif method == "account/rateLimits/read":
        print(json.dumps({"id": mid, "error": {"code": -32000, "message": "sign in required for secret-codex@example.com account=acct_777"}}), flush=True)
`)
	adapter := NewCodexAdapter(script)
	defer func() { _ = adapter.Close() }()

	snap, err := adapter.FetchQuota(context.Background())
	if err == nil {
		t.Fatalf("expected RPC error")
	}
	if snap.Available {
		t.Fatalf("expected available=false on RPC error")
	}
	if snap.Error != "未登录或登录已过期，请先完成 CLI 登录" {
		t.Fatalf("expected categorized login error, got %q", snap.Error)
	}
	raw, _ := json.Marshal(snap)
	for _, secret := range []string{"secret-codex@example.com", "acct_777"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("PII %q leaked into codex error snapshot: %s", secret, string(raw))
		}
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
