package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

type fakeTodoNotifier struct {
	mu        sync.Mutex
	reminders []core.TodoItem
	digests   []struct {
		slot  string
		count int
	}
}

func (f *fakeTodoNotifier) NotifyTodoReminder(_ context.Context, item core.TodoItem) error {
	f.mu.Lock()
	f.reminders = append(f.reminders, item)
	f.mu.Unlock()
	return nil
}

func (f *fakeTodoNotifier) NotifyTodoDigest(_ context.Context, slotLabel string, items []core.TodoItem) error {
	f.mu.Lock()
	f.digests = append(f.digests, struct {
		slot  string
		count int
	}{slot: slotLabel, count: len(items)})
	f.mu.Unlock()
	return nil
}

func TestTodosExtractCRUDAndReminderSchedule(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: tmp,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
		Todos:   core.DefaultTodoReminderConfig(),
	})

	proj, err := mgr.CreateProject(ctx, core.Project{
		Name:        "数据基建",
		Description: "数据管道清洗与注册",
		RepoPath:    filepath.Join(tmp, "data-pipeline"),
	})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}

	// 1. LLM Judge extraction with project matching and reminder time.
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, _, _ string) (string, error) {
		payload := []map[string]any{
			{
				"title":      "跟运维确认 HDFS 队列扩容",
				"notes":      "飞书群聊提到晚高峰队列积压",
				"project_id": proj.ID,
				"priority":   "high",
				"remind_at":  "2026-12-21T10:30:00+08:00",
				"due_at":     "2026-12-21T18:00:00+08:00",
			},
		}
		b, _ := json.Marshal(payload)
		return string(b), nil
	}

	created, err := mgr.ExtractAndCreateTodos(ctx, core.TodoExtractRequest{
		Text:        "周一上午10点半跟运维确认数据基建 HDFS 队列扩容",
		SourceType:  "feishu",
		SourceLabel: "飞书 · 研发群",
	})
	if err != nil {
		t.Fatalf("ExtractAndCreateTodos: %v", err)
	}
	if len(created) != 1 {
		t.Fatalf("expected 1 created todo, got %d", len(created))
	}
	if created[0].ProjectID != proj.ID || created[0].ProjectName != "数据基建" || created[0].Priority != core.TodoPriorityHigh {
		t.Fatalf("unexpected extracted todo: %+v", created[0])
	}

	// 2. Fallback rule extraction when LLM fails.
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, _, _ string) (string, error) {
		return "", errors.New("utility unavailable")
	}
	fbItems, err := mgr.ExtractAndCreateTodos(ctx, core.TodoExtractRequest{
		Text:       "提醒我2小时后给数据基建发周报",
		SourceType: "feishu",
	})
	if err != nil || len(fbItems) != 1 {
		t.Fatalf("fallback extract failed: %v items=%+v", err, fbItems)
	}
	if fbItems[0].ProjectID != proj.ID || fbItems[0].RemindAt == nil {
		t.Fatalf("expected fallback project + remind_at, got %+v", fbItems[0])
	}

	// 3. Reminder loop: weekday 10:00 digest fires once, weekend 10:00 does NOT fire when workdays_only=true,
	//    and per-item due reminder fires once.
	notifier := &fakeTodoNotifier{}
	mgr.SetTodoReminderNotifier(notifier)

	loc, _ := time.LoadLocation("Asia/Shanghai")

	// Saturday 2026-12-19 10:00 -> workdays_only=true should NOT fire digest!
	sat10 := time.Date(2026, 12, 19, 10, 0, 0, 0, loc)
	mgr.TickTodoReminders(ctx, sat10)
	if len(notifier.digests) != 0 {
		t.Fatalf("weekend digest should be skipped when workdays_only=true, got %+v", notifier.digests)
	}

	// Monday 2026-12-21 10:02 -> 10:00 digest slot should fire ONCE.
	mon1002 := time.Date(2026, 12, 21, 10, 2, 0, 0, loc)
	mgr.TickTodoReminders(ctx, mon1002)
	mgr.TickTodoReminders(ctx, mon1002.Add(30*time.Second)) // duplicate tick must not double-send!
	if len(notifier.digests) != 1 || notifier.digests[0].slot != "10:00" || notifier.digests[0].count != 2 {
		t.Fatalf("expected exactly one 10:00 digest with 2 items, got %+v", notifier.digests)
	}

	// Monday 2026-12-21 10:31 -> per-item reminder at 10:30 should fire ONCE.
	mon1031 := time.Date(2026, 12, 21, 10, 31, 0, 0, loc)
	mgr.TickTodoReminders(ctx, mon1031)
	mgr.TickTodoReminders(ctx, mon1031.Add(30*time.Second))
	foundMain := 0
	for _, r := range notifier.reminders {
		if r.ID == created[0].ID {
			foundMain++
		}
	}
	if foundMain != 1 {
		t.Fatalf("expected per-item reminder to fire once, fired %d times", foundMain)
	}

	// Monday 2026-12-21 14:00 & 19:00 -> 14:00 and 19:00 slots should each fire once.
	mgr.TickTodoReminders(ctx, time.Date(2026, 12, 21, 14, 0, 0, 0, loc))
	mgr.TickTodoReminders(ctx, time.Date(2026, 12, 21, 19, 1, 0, 0, loc))
	if len(notifier.digests) != 3 || notifier.digests[1].slot != "14:00" || notifier.digests[2].slot != "19:00" {
		t.Fatalf("expected 10:00, 14:00, 19:00 digests, got %+v", notifier.digests)
	}

	// 4. Custom digest slot configuration (e.g., 09:15 and 16:30, every day).
	everyDay := false
	enabled := true
	updatedCfg, err := mgr.UpdateTodoReminderConfig(core.TodoReminderConfig{
		Enabled:      &enabled,
		WorkdaysOnly: &everyDay,
		DigestTimes:  []string{"16:30", "9:15"},
		Timezone:     "Asia/Shanghai",
	})
	if err != nil {
		t.Fatalf("UpdateTodoReminderConfig: %v", err)
	}
	if len(updatedCfg.DigestTimes) != 2 || updatedCfg.DigestTimes[0] != "09:15" || updatedCfg.DigestTimes[1] != "16:30" {
		t.Fatalf("unexpected normalized digest times: %+v", updatedCfg.DigestTimes)
	}

	// Sunday 2026-12-20 09:15 should fire now that workdays_only=false.
	mgr.TickTodoReminders(ctx, time.Date(2026, 12, 20, 9, 15, 0, 0, loc))
	if len(notifier.digests) != 4 || notifier.digests[3].slot != "09:15" {
		t.Fatalf("expected custom 09:15 Sunday digest, got %+v", notifier.digests)
	}

	// 5. Status transition & DeleteProject safety.
	done := string(core.TodoStatusDone)
	doneItem, err := mgr.UpdateTodo(ctx, created[0].ID, core.TodoPatch{Status: &done})
	if err != nil || doneItem.Status != core.TodoStatusDone || doneItem.CompletedAt == nil {
		t.Fatalf("expected completed todo, got %+v err=%v", doneItem, err)
	}
	if err := mgr.DeleteProject(ctx, proj.ID); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	afterDel, err := mgr.GetTodo(ctx, created[0].ID)
	if err != nil || afterDel.ProjectID != "" {
		t.Fatalf("expected todo project_id cleared on project delete, got %+v err=%v", afterDel, err)
	}
}

type flakyTodoNotifier struct {
	failOnce bool
	digests  int
}

func (f *flakyTodoNotifier) NotifyTodoReminder(_ context.Context, _ core.TodoItem) error { return nil }
func (f *flakyTodoNotifier) NotifyTodoDigest(_ context.Context, _ string, _ []core.TodoItem) error {
	if f.failOnce {
		f.failOnce = false
		return errors.New("temporary feishu error")
	}
	f.digests++
	return nil
}

func TestTodoDigestSlotRetriesAfterDeliveryFailure(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		DataDir: tmp,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
		Todos:   core.DefaultTodoReminderConfig(),
	})
	_, err = mgr.CreateTodo(ctx, core.TodoCreateRequest{Title: "确认发布排期"})
	if err != nil {
		t.Fatalf("CreateTodo: %v", err)
	}

	flaky := &flakyTodoNotifier{failOnce: true}
	mgr.SetTodoReminderNotifier(flaky)

	loc, _ := time.LoadLocation("Asia/Shanghai")
	mon10 := time.Date(2026, 12, 21, 10, 1, 0, 0, loc)
	// First tick fails -> slot claim must be released so second tick succeeds.
	mgr.TickTodoReminders(ctx, mon10)
	if flaky.digests != 0 {
		t.Fatalf("expected 0 successful digests on failed tick, got %d", flaky.digests)
	}
	mgr.TickTodoReminders(ctx, mon10.Add(time.Minute))
	if flaky.digests != 1 {
		t.Fatalf("expected retry to succeed with 1 digest, got %d", flaky.digests)
	}
	// Third tick must NOT duplicate once succeeded.
	mgr.TickTodoReminders(ctx, mon10.Add(2*time.Minute))
	if flaky.digests != 1 {
		t.Fatalf("expected no duplicate digest after success, got %d", flaky.digests)
	}
}

func TestParseFallbackTodoStripsPunctuationPrefixes(t *testing.T) {
	now := time.Date(2026, 12, 19, 22, 55, 0, 0, time.FixedZone("CST", 8*3600))
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"待办，替换 gateway 接口", "替换 gateway 接口"},
		{"记待办，整理接口清单", "整理接口清单"},
		{"todo, check logs", "check logs"},
		{"待办任务排查", "待办任务排查"},
	} {
		title, _, _ := parseFallbackTodo(tc.raw, "", now)
		if title != tc.want {
			t.Fatalf("parseFallbackTodo(%q) title=%q, want %q", tc.raw, title, tc.want)
		}
	}
}
