package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/worker/mock"
)

func TestParseSummaryJSONAndAlertPrefix(t *testing.T) {
	title, summary, ok := parseSummaryJSON("```json\n{\"title\":\"WebDev19K 分片超限排查\",\"summary\":\"确认1.79GB分片触发单批上限重试8次失败，建议拆分补跑。\"}\n```")
	if !ok || title != "WebDev19K 分片超限排查" || !strings.Contains(summary, "1.79GB") {
		t.Fatalf("unexpected parse result: ok=%v title=%q summary=%q", ok, title, summary)
	}

	preserved := preserveAlertPrefix("[P1] 线上排障群 · 机器人通知", title)
	if preserved != "[P1] WebDev19K 分片超限排查" {
		t.Fatalf("expected [P1] prefix preserved, got %q", preserved)
	}
}

func TestSummarizeSessionRespectsTitleLockAndUpdatesStore(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: tmp,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
		Utility: core.UtilityConfig{AutoSummarize: true, Engine: "pi", Thinking: "off"},
	})
	mgr.RegisterWorker(mock.New())
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, _, _ string) (string, error) {
		return `{"title":"任务1001212 WebDev分片超限排查","summary":"定位到WebDev19K因1.79GB分片触发单批上限导致失败，建议拆分补跑。"}`, nil
	}

	sess, err := mgr.CreateSession(ctx, "[P1] 线上排障群 · 机器人通知", "", "mock")
	if err != nil {
		t.Fatal(err)
	}
	slot, err := mgr.getOrCreateSlot(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = slot.log.Append(core.CanonicalEvent{
		SessionID: sess.ID, Type: core.EventUserMessage,
		Payload: json.RawMessage(`{"text":"排查任务1001212失败原因"}`),
	})
	_, _ = slot.log.Append(core.CanonicalEvent{
		SessionID: sess.ID, Type: core.EventWorkerDelta, Worker: "pi",
		Payload: json.RawMessage(`{"delta":"确认WebDev19K触发单批上限失败。"}`),
	})

	// 1. Auto summarize updates title (preserving [P1]) and summary.
	updated, err := mgr.SummarizeSession(ctx, sess.ID, false)
	if err != nil {
		t.Fatalf("SummarizeSession failed: %v", err)
	}
	if updated.Title != "[P1] 任务1001212 WebDev分片超限排查" {
		t.Fatalf("unexpected auto title: %q", updated.Title)
	}
	if !strings.Contains(updated.Summary, "WebDev19K") || updated.SummaryTurnCount != 1 {
		t.Fatalf("unexpected summary/count: %+v", updated)
	}

	// 2. Manual rename locks title; non-forced re-summarize keeps user title.
	renamed, err := mgr.RenameSession(ctx, sess.ID, "我的自定义标题")
	if err != nil || !renamed.TitleLocked || renamed.Title != "我的自定义标题" {
		t.Fatalf("RenameSession failed: %+v err=%v", renamed, err)
	}
	afterAuto, err := mgr.SummarizeSession(ctx, sess.ID, false)
	if err != nil {
		t.Fatalf("second SummarizeSession failed: %v", err)
	}
	if afterAuto.Title != "我的自定义标题" {
		t.Fatalf("expected locked title preserved, got %q", afterAuto.Title)
	}
}
