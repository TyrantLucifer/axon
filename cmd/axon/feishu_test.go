package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFeishuCLIStatusJSONAndText(t *testing.T) {
	var seenAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/api/v1/feishu/status" || r.Method != http.MethodGet {
			http.Error(w, "unexpected route", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(feishuCLIStatus{
			AppID:        "cli_abc123",
			HasAppSecret: true,
			Brand:        "feishu",
			BotName:      "Axon Helper",
			BotReady:     true,
			BotEnabled:   true,
			BotRunning:   true,
			OwnerOpenID:  "ou_owner",
		})
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	opts := feishuCLIOptions{
		BaseURL:    srv.URL,
		AdminToken: "secret-tok",
		HTTPClient: srv.Client(),
		Stdout:     &stdout,
		Stderr:     &stderr,
	}
	if err := executeFeishuCommand(context.Background(), []string{"status", "--json"}, opts); err != nil {
		t.Fatalf("status --json failed: %v", err)
	}
	if seenAuth != "Bearer secret-tok" {
		t.Fatalf("expected Bearer secret-tok, got %q", seenAuth)
	}
	var got feishuCLIStatus
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("invalid json output: %v\nraw=%s", err, stdout.String())
	}
	if got.AppID != "cli_abc123" || !got.BotReady || got.BotName != "Axon Helper" {
		t.Fatalf("unexpected status payload: %+v", got)
	}

	stdout.Reset()
	if err := executeFeishuCommand(context.Background(), []string{"status"}, opts); err != nil {
		t.Fatalf("status text failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "cli_abc123") || !strings.Contains(stdout.String(), "Axon Helper") {
		t.Fatalf("unexpected text output:\n%s", stdout.String())
	}
}

func TestFeishuCLISetupCredentialsAndTestCard(t *testing.T) {
	var configBody map[string]any
	var testCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/feishu/config":
			_ = json.NewDecoder(r.Body).Decode(&configBody)
			_ = json.NewEncoder(w).Encode(feishuCLIStatus{
				AppID:        "cli_manual_1",
				HasAppSecret: true,
				Brand:        "lark",
				BotName:      "Lark Bot",
				BotReady:     true,
				BotEnabled:   true,
				BotRunning:   true,
				OwnerOpenID:  "ou_123",
			})
		case "/api/v1/feishu/test":
			atomic.AddInt32(&testCalls, 1)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"status":     "sent",
				"message_id": "om_test_999",
			})
		default:
			http.Error(w, "unexpected route "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	opts := feishuCLIOptions{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
		Stdout:     &stdout,
		Stderr:     &stderr,
	}
	err := executeFeishuCommand(context.Background(), []string{
		"setup",
		"--app-id", "cli_manual_1",
		"--app-secret", "sec_xyz",
		"--brand", "lark",
		"--owner-open-id", "ou_123",
		"--public-url", "https://axon.example.com",
		"--send-test",
		"--json",
	}, opts)
	if err != nil {
		t.Fatalf("setup credentials failed: %v", err)
	}
	if configBody["app_id"] != "cli_manual_1" || configBody["app_secret"] != "sec_xyz" || configBody["brand"] != "lark" {
		t.Fatalf("unexpected config body: %+v", configBody)
	}
	if atomic.LoadInt32(&testCalls) != 1 {
		t.Fatalf("expected 1 test message call, got %d", testCalls)
	}
	var res map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatalf("invalid json output: %v\nraw=%s", err, stdout.String())
	}
	if res["mode"] != "credentials" || res["test_message_id"] != "om_test_999" {
		t.Fatalf("unexpected json result: %+v", res)
	}
}

func TestFeishuCLISetupQRNoWaitAndPollSuccess(t *testing.T) {
	var polls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/feishu/register/start":
			_ = json.NewEncoder(w).Encode(feishuCLIRegisterState{
				ID:       "reg_42",
				Status:   "waiting_scan",
				Brand:    "feishu",
				QRURL:    "https://open.feishu.cn/page/launcher?from=sdk&user_code=ABCD-1234",
				ExpireIn: 300,
			})
		case "/api/v1/feishu/register/status":
			n := atomic.AddInt32(&polls, 1)
			st := feishuCLIRegisterState{
				ID:     "reg_42",
				Status: "waiting_scan",
				Brand:  "feishu",
				QRURL:  "https://open.feishu.cn/page/launcher?from=sdk&user_code=ABCD-1234",
			}
			if n >= 2 {
				st.Status = "succeeded"
				st.AppID = "cli_qr_created"
				st.OwnerOpenID = "ou_qr_owner"
			}
			_ = json.NewEncoder(w).Encode(st)
		case "/api/v1/feishu/status":
			_ = json.NewEncoder(w).Encode(feishuCLIStatus{
				AppID:       "cli_qr_created",
				Brand:       "feishu",
				BotName:     "My Axon Bot",
				BotReady:    true,
				BotRunning:  true,
				OwnerOpenID: "ou_qr_owner",
			})
		case "/api/v1/feishu/test":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"status":     "sent",
				"message_id": "om_qr_welcome",
			})
		default:
			http.Error(w, "unexpected route "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Agent-friendly --no-wait mode returns immediately without polling.
	var stdout, stderr bytes.Buffer
	opts := feishuCLIOptions{
		BaseURL:      srv.URL,
		HTTPClient:   srv.Client(),
		Stdout:       &stdout,
		Stderr:       &stderr,
		PollInterval: 5 * time.Millisecond,
	}
	if err := executeFeishuCommand(context.Background(), []string{"setup", "--qr", "--no-wait", "--json"}, opts); err != nil {
		t.Fatalf("setup --qr --no-wait failed: %v", err)
	}
	var noWaitRes map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &noWaitRes); err != nil {
		t.Fatalf("invalid --no-wait json: %v\nraw=%s", err, stdout.String())
	}
	if noWaitRes["waiting_scan"] != true {
		t.Fatalf("expected waiting_scan=true, got %+v", noWaitRes)
	}
	if !strings.Contains(stdout.String(), "from=sdk&user_code=ABCD-1234") || strings.Contains(stdout.String(), `\u0026`) {
		t.Fatalf("expected unescaped ampersand in qr_url JSON, got:\n%s", stdout.String())
	}
	if atomic.LoadInt32(&polls) != 0 {
		t.Fatalf("expected 0 polls in --no-wait mode, got %d", polls)
	}

	// 2. Blocking QR mode polls until succeeded and sends test card.
	stdout.Reset()
	stderr.Reset()
	if err := executeFeishuCommand(context.Background(), []string{"setup", "--qr", "--send-test", "--timeout", "5", "--json"}, opts); err != nil {
		t.Fatalf("setup --qr blocking failed: %v", err)
	}
	var waitRes map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &waitRes); err != nil {
		t.Fatalf("invalid blocking json: %v\nraw=%s", err, stdout.String())
	}
	if waitRes["ok"] != true || waitRes["test_message_id"] != "om_qr_welcome" {
		t.Fatalf("unexpected blocking result: %+v", waitRes)
	}
	if !strings.Contains(stderr.String(), "https://open.feishu.cn/page/launcher?from=sdk&user_code=ABCD-1234") {
		t.Fatalf("expected QR URL on stderr in --json mode, got:\n%s", stderr.String())
	}
}

func TestFeishuCLISetupMissingSecretReturnsError(t *testing.T) {
	t.Setenv("FEISHU_APP_SECRET", "")
	var stdout, stderr bytes.Buffer
	err := executeFeishuCommand(context.Background(), []string{"setup", "--app-id", "cli_only"}, feishuCLIOptions{
		BaseURL: "http://127.0.0.1:1",
		Stdout:  &stdout,
		Stderr:  &stderr,
	})
	if err == nil || !strings.Contains(err.Error(), "FEISHU_APP_SECRET") {
		t.Fatalf("expected missing secret error, got: %v", err)
	}
}
