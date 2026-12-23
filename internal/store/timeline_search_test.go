package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func TestTimelineSearchAndDeliverables(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	proj := core.Project{
		ID:        "proj_1",
		Name:      "Acme 平台",
		Zone:      "default",
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	sess := core.Session{
		ID:           "sess_search_1",
		ProjectID:    proj.ID,
		Title:        "排查 TLS 超时与表格渲染",
		Status:       core.SessionIdle,
		Zone:         "default",
		ActiveWorker: core.WorkerBinding{AdapterName: "codex"},
		CreatedAt:    now.Add(-time.Hour),
		UpdatedAt:    now,
	}
	if err := st.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}

	msgs := []TimelineMessage{
		{
			SessionID: sess.ID,
			Seq:       1,
			Role:      "user",
			Surface:   "web",
			Content:   "帮我查一下为什么 TLS 握手超时，是不是走了代理？",
			CreatedAt: now.Add(-10 * time.Minute),
		},
		{
			SessionID: sess.ID,
			Seq:       2,
			Role:      "assistant",
			Worker:    "codex",
			Content:   "排查完成，已修改 `internal/surface/feishu/cards.go` 并确认 NO_PROXY 配置正常。",
			CreatedAt: now.Add(-9 * time.Minute),
		},
		{
			SessionID: sess.ID,
			Seq:       3,
			Role:      "user",
			Surface:   "feishu",
			Content:   "再帮我导出 PDF 报告",
			CreatedAt: now.Add(-5 * time.Minute),
		},
		{
			SessionID: sess.ID,
			Seq:       4,
			Role:      "media",
			Worker:    "gemini",
			Content:   "架构拓扑图",
			MediaPath: "/tmp/arch.png",
			MediaKind: "image",
			CreatedAt: now.Add(-2 * time.Minute),
		},
	}
	if err := st.ReplaceSessionTimeline(ctx, sess.ID, msgs); err != nil {
		t.Fatalf("ReplaceSessionTimeline: %v", err)
	}

	// 1. Empty query defaults to "mine" (reverse chronological user messages).
	emptyRes, err := st.SearchTimeline(ctx, "", "", "", 10, 0)
	if err != nil {
		t.Fatalf("empty search: %v", err)
	}
	if emptyRes.Scope != "mine" || len(emptyRes.Hits) != 2 {
		t.Fatalf("expected 2 user timeline hits, got scope=%s len=%d", emptyRes.Scope, len(emptyRes.Hits))
	}
	if emptyRes.Hits[0].Seq != 3 || emptyRes.Hits[1].Seq != 1 {
		t.Fatalf("expected newest user message first (seq 3 then 1), got %+v", emptyRes.Hits)
	}
	if emptyRes.Hits[0].ProjectName != "Acme 平台" {
		t.Fatalf("expected joined project name, got %q", emptyRes.Hits[0].ProjectName)
	}

	// 2. CJK substring search across all messages.
	cjkRes, err := st.SearchTimeline(ctx, "代理", "all", "", 10, 0)
	if err != nil {
		t.Fatalf("cjk search: %v", err)
	}
	if len(cjkRes.Hits) != 1 || cjkRes.Hits[0].Seq != 1 {
		t.Fatalf("expected 1 hit for CJK query '代理', got %+v", cjkRes.Hits)
	}

	// 3. FTS / keyword search matching assistant message.
	asstRes, err := st.SearchTimeline(ctx, "NO_PROXY", "all", "", 10, 0)
	if err != nil {
		t.Fatalf("assistant search: %v", err)
	}
	if len(asstRes.Hits) != 1 || asstRes.Hits[0].Role != "assistant" || asstRes.Hits[0].Seq != 2 {
		t.Fatalf("expected assistant hit seq 2 for NO_PROXY, got %+v", asstRes.Hits)
	}

	// 4. Sessions scope search.
	sessRes, err := st.SearchTimeline(ctx, "表格", "sessions", "", 10, 0)
	if err != nil {
		t.Fatalf("sessions search: %v", err)
	}
	if len(sessRes.Hits) != 1 || sessRes.Hits[0].Kind != "session" || sessRes.Hits[0].SessionID != sess.ID {
		t.Fatalf("expected 1 session hit, got %+v", sessRes.Hits)
	}

	// 5. Deliverables include both media and backticked file paths.
	delivs, err := st.ListRecentDeliverables(ctx, now.Add(-time.Hour), 10)
	if err != nil {
		t.Fatalf("ListRecentDeliverables: %v", err)
	}
	if len(delivs) < 2 {
		t.Fatalf("expected at least 2 deliverables (media + file), got %+v", delivs)
	}
	hasMedia, hasFile := false, false
	for _, d := range delivs {
		if d.Kind == "image" && d.Path == "/tmp/arch.png" {
			hasMedia = true
		}
		if d.Kind == "file" && strings.HasSuffix(d.Path, "cards.go") {
			hasFile = true
		}
	}
	if !hasMedia || !hasFile {
		t.Fatalf("expected both media and file deliverables, got %+v", delivs)
	}
}
