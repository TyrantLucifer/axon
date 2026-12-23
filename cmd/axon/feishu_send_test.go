package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TyrantLucifer/axon/internal/core"
)

func TestFeishuCLISendReplyPatchAndOutboundSubcommands(t *testing.T) {
	var lastSendPayload map[string]any
	var lastCallerHeader string
	var patchedPath string

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/feishu/outbound/chats", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"identity": "bot",
			"chats": []core.OutboundChatOption{
				{ChatID: "oc_review_1", Name: "Acme Code Review", InAllowlist: true},
			},
		})
	})
	mux.HandleFunc("/api/v1/feishu/messages/send", func(w http.ResponseWriter, r *http.Request) {
		lastCallerHeader = r.Header.Get("X-Axon-Caller")
		_ = json.NewDecoder(r.Body).Decode(&lastSendPayload)
		_ = json.NewEncoder(w).Encode(core.OutboundSendResult{
			Status:     core.OutboundStatusSent,
			MessageID:  "om_cli_sent_1",
			Identity:   core.OutboundIdentityBot,
			Adapter:    "feishu_bot",
			TargetID:   "oc_review_1",
			TargetName: "Acme Code Review",
		})
	})
	mux.HandleFunc("/api/v1/feishu/messages/reply", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&lastSendPayload)
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(core.OutboundSendResult{
			Status:     core.OutboundStatusPendingApproval,
			ApprovalID: "apv_cli_1",
			Identity:   core.OutboundIdentityBot,
			Adapter:    "feishu_bot",
		})
	})
	mux.HandleFunc("/api/v1/feishu/messages/om_card_1/card", func(w http.ResponseWriter, r *http.Request) {
		patchedPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(core.OutboundSendResult{
			Status:    core.OutboundStatusPatched,
			MessageID: "om_card_1",
		})
	})
	mux.HandleFunc("/api/v1/feishu/outbound/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(core.OutboundStatusView{
			Enabled:         true,
			BotPolicyMode:   core.OutboundPolicyWhitelistOrApproval,
			RateLimitPerMin: 10,
			PendingCount:    1,
		})
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	run := func(args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		err := executeFeishuCommand(context.Background(), args, feishuCLIOptions{
			BaseURL:    ts.URL,
			HTTPClient: ts.Client(),
			Stdout:     &out,
			Stderr:     &errBuf,
		})
		return out.String(), err
	}

	// 1. chats
	out, err := run("chats", "--query", "Review")
	if err != nil || !strings.Contains(out, "oc_review_1") || !strings.Contains(out, "allowlist") {
		t.Fatalf("chats failed: err=%v out=%s", err, out)
	}

	// 2. send markdown from @file with --yes and --mention
	mdFile := filepath.Join(t.TempDir(), "body.md")
	_ = os.WriteFile(mdFile, []byte("**MR !74** ready"), 0o600)
	out, err = run("send", "--chat", "oc_review_1", "--markdown", "@"+mdFile, "--mention", "ou_alice_1", "--yes")
	if err != nil || !strings.Contains(out, "om_cli_sent_1") {
		t.Fatalf("send failed: err=%v out=%s", err, out)
	}
	if lastCallerHeader != "cli" || lastSendPayload["bypass_approval"] != true || lastSendPayload["text"] != "**MR !74** ready" {
		t.Fatalf("unexpected send payload/header: header=%q payload=%#v", lastCallerHeader, lastSendPayload)
	}

	// 2b. send text starting with @mention (must NOT be misread as @filepath)
	out, err = run("send", "--chat", "oc_review_1", "--text", "@Alice 请帮忙 review MR !74", "--yes")
	if err != nil || !strings.Contains(out, "om_cli_sent_1") {
		t.Fatalf("send leading @mention failed: err=%v out=%s", err, out)
	}
	if lastSendPayload["text"] != "@Alice 请帮忙 review MR !74" {
		t.Fatalf("expected literal @Alice text, got %#v", lastSendPayload["text"])
	}

	// 3. reply pending approval
	out, err = run("reply", "--message", "om_root_1", "--in-thread", "--text", "排查完成")
	if err != nil || !strings.Contains(out, "apv_cli_1") {
		t.Fatalf("reply failed: err=%v out=%s", err, out)
	}

	// 4. patch card
	out, err = run("patch", "--message", "om_card_1", "--card", `{"schema":"2.0"}`)
	if err != nil || patchedPath != "/api/v1/feishu/messages/om_card_1/card" || !strings.Contains(out, "om_card_1") {
		t.Fatalf("patch failed: err=%v path=%q out=%s", err, patchedPath, out)
	}

	// 5. outbound status
	out, err = run("outbound", "status")
	if err != nil || !strings.Contains(out, "pending=1") {
		t.Fatalf("outbound status failed: err=%v out=%s", err, out)
	}
}
