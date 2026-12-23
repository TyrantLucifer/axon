package engine

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

func TestSummarizeInboxItemPreservesRawAndGroupPrefix(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "axon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	bus := core.NewEventBus()
	mgr := NewManager(Options{
		Store:   st,
		Bus:     bus,
		Router:  core.NewRouter("mock", "mock"),
		DataDir: dir,
		Utility: core.UtilityConfig{AutoSummarize: false, Engine: "pi"},
	})
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, _ string, _ string) (string, error) {
		return `{"title":"OrderService 任务 1000990 OOM 失败","summary":"批处理任务 1000990 在 executor shuffle 阶段 OOM 中断，需调大内存至 32G 后重跑验证。"}`, nil
	}

	rawMsg := "【报警】2026-12-17 10:00:00 https://internal.example/job/1000990 executor lost due to OOM on shuffle merge"
	item := core.InboxItem{
		ID:        "inb_test_1",
		SignalID:  "feishu:om_test_inbox_1",
		Zone:      "default",
		Level:     core.TriageP0,
		Title:     "[线上值班群] 机器人通知: 【报警】2026-12-17...",
		Summary:   rawMsg,
		CreatedAt: time.Now().UTC(),
	}
	if err := mgr.RecordInboxItem(context.Background(), item); err != nil {
		t.Fatalf("RecordInboxItem err: %v", err)
	}

	updated, err := mgr.SummarizeInboxItem(context.Background(), item.ID, false)
	if err != nil {
		t.Fatalf("SummarizeInboxItem err: %v", err)
	}
	if !updated.AISummarized {
		t.Fatalf("expected AISummarized=true")
	}
	wantTitle := "[线上值班群] OrderService 任务 1000990 OOM 失败"
	if updated.Title != wantTitle {
		t.Fatalf("Title=%q, want %q", updated.Title, wantTitle)
	}
	if updated.RawContent != rawMsg {
		t.Fatalf("RawContent=%q, want preserved original %q", updated.RawContent, rawMsg)
	}
	if updated.Summary != "批处理任务 1000990 在 executor shuffle 阶段 OOM 中断，需调大内存至 32G 后重跑验证。" {
		t.Fatalf("unexpected Summary=%q", updated.Summary)
	}
}
