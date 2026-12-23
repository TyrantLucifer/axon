package feishu

import (
	"context"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
)

type fakeTodoSurfaceCtrl struct {
	*fakeCtrl
	todos map[string]core.TodoItem
}

func (f *fakeTodoSurfaceCtrl) ListTodos(_ context.Context, _, _ string) ([]core.TodoItem, error) {
	out := make([]core.TodoItem, 0, len(f.todos))
	for _, it := range f.todos {
		if it.Status != core.TodoStatusDone {
			out = append(out, it)
		}
	}
	return out, nil
}
func (f *fakeTodoSurfaceCtrl) GetTodo(_ context.Context, id string) (core.TodoItem, error) {
	return f.todos[id], nil
}
func (f *fakeTodoSurfaceCtrl) CreateTodo(_ context.Context, req core.TodoCreateRequest) (core.TodoItem, error) {
	it := core.TodoItem{ID: "todo_fs_1", Title: req.Title, Status: core.TodoStatusTodo}
	f.todos[it.ID] = it
	return it, nil
}
func (f *fakeTodoSurfaceCtrl) UpdateTodo(_ context.Context, id string, patch core.TodoPatch) (core.TodoItem, error) {
	it := f.todos[id]
	if patch.Status != nil {
		it.Status = core.NormalizeTodoStatus(*patch.Status)
	}
	f.todos[id] = it
	return it, nil
}
func (f *fakeTodoSurfaceCtrl) DeleteTodo(_ context.Context, id string) error {
	delete(f.todos, id)
	return nil
}
func (f *fakeTodoSurfaceCtrl) SnoozeTodo(_ context.Context, id string, nextAt time.Time) (core.TodoItem, error) {
	it := f.todos[id]
	it.RemindAt = &nextAt
	f.todos[id] = it
	return it, nil
}
func (f *fakeTodoSurfaceCtrl) StartSessionFromTodo(_ context.Context, id, _ string) (core.Session, core.TodoItem, error) {
	return core.Session{ID: "sess_todo_1", Title: "AI 协助"}, f.todos[id], nil
}
func (f *fakeTodoSurfaceCtrl) ExtractAndCreateTodos(_ context.Context, req core.TodoExtractRequest) ([]core.TodoItem, error) {
	it := core.TodoItem{
		ID:          "todo_fs_1",
		Title:       req.Text,
		Status:      core.TodoStatusTodo,
		SourceLabel: req.SourceLabel,
	}
	f.todos[it.ID] = it
	return []core.TodoItem{it}, nil
}
func (f *fakeTodoSurfaceCtrl) GetTodoReminderConfig() core.TodoReminderConfig {
	return core.DefaultTodoReminderConfig()
}

func TestFeishuTodoCommandsAndCardActions(t *testing.T) {
	fc := &fakeTodoSurfaceCtrl{
		fakeCtrl: &fakeCtrl{},
		todos:    map[string]core.TodoItem{},
	}
	msgr := &fakeInteractiveMessenger{}
	surf := NewSurface(msgr, "ou_owner")
	surf.ctrl = fc

	// 1. DM `/axon 待办 ...` extracts todo and replies with confirmation card.
	surf.HandleIncomingMessage(context.Background(), lark.MessageEvent{
		MessageID: "om_1",
		ChatID:    "oc_dm",
		ChatType:  "p2p",
		SenderID:  "ou_owner",
		Content:   "/axon 待办 明天10点确认灰度名单",
	})
	if len(fc.todos) != 1 {
		t.Fatalf("expected 1 todo created from /axon 待办, got %d", len(fc.todos))
	}

	// 2. Card action `todo_snooze_1h` updates remind_at.
	res := surf.HandleCardAction(context.Background(), lark.CardActionEvent{
		OperatorOpenID: "ou_owner",
		Value:          map[string]any{"action": "todo_snooze_1h", "todo_id": "todo_fs_1"},
	})
	if res == nil || res.ToastType != "success" || fc.todos["todo_fs_1"].RemindAt == nil {
		t.Fatalf("expected successful snooze action, got res=%+v todo=%+v", res, fc.todos["todo_fs_1"])
	}

	// 3. Card action `todo_complete` marks done.
	res = surf.HandleCardAction(context.Background(), lark.CardActionEvent{
		OperatorOpenID: "ou_owner",
		Value:          map[string]any{"action": "todo_complete", "todo_id": "todo_fs_1", "view": "digest"},
	})
	if res == nil || res.ToastType != "success" || fc.todos["todo_fs_1"].Status != core.TodoStatusDone {
		t.Fatalf("expected completed todo, got res=%+v todo=%+v", res, fc.todos["todo_fs_1"])
	}

	// 4. Fail-closed when ownerOpenID is empty: no unauthorized access & Notify returns error (never silently consumed).
	unownedSurf := NewSurface(&fakeInteractiveMessenger{}, "")
	unownedSurf.ctrl = fc
	unownedSurf.HandleIncomingMessage(context.Background(), lark.MessageEvent{
		MessageID: "om_2",
		ChatID:    "oc_dm",
		ChatType:  "p2p",
		SenderID:  "ou_stranger",
		Content:   "/axon 待办 未授权测试",
	})
	if len(fc.todos) != 1 {
		t.Fatalf("expected unowned surface to fail closed and reject todo creation, got %d todos", len(fc.todos))
	}
	unauthAct := unownedSurf.HandleCardAction(context.Background(), lark.CardActionEvent{
		OperatorOpenID: "ou_stranger",
		Value:          map[string]any{"action": "todo_delete", "todo_id": "todo_fs_1"},
	})
	if unauthAct == nil || unauthAct.ToastType != "warning" {
		t.Fatalf("expected fail-closed warning on unowned card action, got %+v", unauthAct)
	}
	if err := unownedSurf.NotifyTodoReminder(context.Background(), fc.todos["todo_fs_1"]); err == nil {
		t.Fatalf("expected NotifyTodoReminder to return error when ownerOpenID is empty")
	}
}

func TestParseDirectTodoInputPunctuation(t *testing.T) {
	wantMatch := []struct {
		in   string
		want string
	}{
		{"/axon 待办，替换 legacy 接口", "替换 legacy 接口"},
		{"/axon 待办, 替换 legacy 接口", "替换 legacy 接口"},
		{"/axon 待办、替换 legacy 接口", "替换 legacy 接口"},
		{"/axon，待办，替换 legacy 接口", "替换 legacy 接口"},
		{"/a 待办：确认排期", "确认排期"},
		{"/a 待办，确认排期", "确认排期"},
		{"/待办，替换 legacy 接口", "替换 legacy 接口"},
		{"/todo, review PR #42", "review PR #42"},
		{"待办，替换 legacy 接口", "替换 legacy 接口"},
		{"待办\n替换 legacy 接口", "替换 legacy 接口"},
	}
	for _, tc := range wantMatch {
		got, ok := parseDirectTodoInput(tc.in)
		if !ok || got != tc.want {
			t.Fatalf("parseDirectTodoInput(%q) = (%q, %v), want (%q, true)", tc.in, got, ok, tc.want)
		}
	}

	wantNoMatch := []string{
		"待办任务为什么没有触发",
		"/axon 待办任务为什么没有触发",
		"/todo/list",
		"普通消息",
	}
	for _, in := range wantNoMatch {
		if got, ok := parseDirectTodoInput(in); ok {
			t.Fatalf("parseDirectTodoInput(%q) unexpectedly matched: %q", in, got)
		}
	}
}
