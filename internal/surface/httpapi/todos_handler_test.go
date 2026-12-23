package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

type fakeTodoCtrl struct {
	*fakeController
	todos         map[string]core.TodoItem
	cfg           core.TodoReminderConfig
	reverted      int
	revertedTags  int
	lastBatchOpts core.BatchClassifyOptions
}

func (f *fakeTodoCtrl) StartBatchClassifyWithOptions(_ context.Context, opts core.BatchClassifyOptions) (core.BatchClassifyStatus, error) {
	f.lastBatchOpts = opts
	f.classifyStatus = core.BatchClassifyStatus{
		Running:                 false,
		Mode:                    opts.Mode,
		AutoAssignProject:       opts.AutoAssignProject,
		ConsolidateTags:         opts.ConsolidateTags,
		Total:                   2,
		Done:                    2,
		ProjectAssigned:         1,
		TagsMerged:              3,
		TagSessionsUpdated:      2,
		UniqueTagsBefore:        10,
		UniqueTagsAfter:         7,
		CanUndoProjectAssign:    true,
		CanUndoTagConsolidation: true,
	}
	return f.classifyStatus, nil
}

func (f *fakeTodoCtrl) UndoLastAutoProjectAssign(_ context.Context) (int, error) {
	f.reverted++
	return 1, nil
}

func (f *fakeTodoCtrl) UndoLastTagConsolidation(_ context.Context) (int, error) {
	f.revertedTags++
	return 2, nil
}

func (f *fakeTodoCtrl) ListTodos(_ context.Context, _, _ string) ([]core.TodoItem, error) {
	out := make([]core.TodoItem, 0, len(f.todos))
	for _, it := range f.todos {
		out = append(out, it)
	}
	return out, nil
}

func (f *fakeTodoCtrl) GetTodo(_ context.Context, id string) (core.TodoItem, error) {
	return f.todos[id], nil
}

func (f *fakeTodoCtrl) CreateTodo(_ context.Context, req core.TodoCreateRequest) (core.TodoItem, error) {
	it := core.TodoItem{
		ID:        "todo_1",
		Title:     req.Title,
		Status:    core.TodoStatusTodo,
		Priority:  core.NormalizeTodoPriority(string(req.Priority)),
		ProjectID: req.ProjectID,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	f.todos[it.ID] = it
	return it, nil
}

func (f *fakeTodoCtrl) UpdateTodo(_ context.Context, id string, patch core.TodoPatch) (core.TodoItem, error) {
	it := f.todos[id]
	if patch.Status != nil {
		it.Status = core.NormalizeTodoStatus(*patch.Status)
	}
	if patch.Title != nil {
		it.Title = *patch.Title
	}
	f.todos[id] = it
	return it, nil
}

func (f *fakeTodoCtrl) DeleteTodo(_ context.Context, id string) error {
	delete(f.todos, id)
	return nil
}

func (f *fakeTodoCtrl) SnoozeTodo(_ context.Context, id string, nextAt time.Time) (core.TodoItem, error) {
	it := f.todos[id]
	it.RemindAt = &nextAt
	f.todos[id] = it
	return it, nil
}

func (f *fakeTodoCtrl) StartSessionFromTodo(_ context.Context, todoID, _ string) (core.Session, core.TodoItem, error) {
	return core.Session{ID: "sess_from_todo"}, f.todos[todoID], nil
}

func (f *fakeTodoCtrl) ExtractAndCreateTodos(_ context.Context, req core.TodoExtractRequest) ([]core.TodoItem, error) {
	it, _ := f.CreateTodo(context.Background(), core.TodoCreateRequest{Title: req.Text})
	return []core.TodoItem{it}, nil
}

func (f *fakeTodoCtrl) GetTodoReminderConfig() core.TodoReminderConfig { return f.cfg }

func (f *fakeTodoCtrl) UpdateTodoReminderConfig(next core.TodoReminderConfig) (core.TodoReminderConfig, error) {
	norm, err := core.NormalizeTodoReminderConfig(next)
	if err != nil {
		return core.TodoReminderConfig{}, err
	}
	f.cfg = norm
	return norm, nil
}

func (f *fakeTodoCtrl) SendTodoDigestNow(_ context.Context) (int, error) {
	return len(f.todos), nil
}

func TestTodosAndUndoProjectAssignHTTPAPI(t *testing.T) {
	ctrl := &fakeTodoCtrl{
		fakeController: &fakeController{},
		todos:          map[string]core.TodoItem{},
		cfg:            core.DefaultTodoReminderConfig(),
	}
	mux := http.NewServeMux()
	NewServer(core.NewEventBus(), ctrl).Register(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// 1. Create todo
	res, err := http.Post(ts.URL+"/api/v1/todos", "application/json",
		bytes.NewBufferString(`{"title":"确认灰度名单","priority":"high"}`))
	if err != nil || res.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/todos failed: status=%v err=%v", res.StatusCode, err)
	}
	res.Body.Close()

	// 2. List todos + default 10:00/14:00/19:00 config
	res, err = http.Get(ts.URL + "/api/v1/todos")
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/todos failed: %v", err)
	}
	var listResp struct {
		Items  []core.TodoItem         `json:"items"`
		Config core.TodoReminderConfig `json:"config"`
	}
	_ = json.NewDecoder(res.Body).Decode(&listResp)
	res.Body.Close()
	if len(listResp.Items) != 1 || len(listResp.Config.DigestTimes) != 3 {
		t.Fatalf("unexpected GET /api/v1/todos payload: %+v", listResp)
	}

	// 3. Update reminder config
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/todos/config",
		bytes.NewBufferString(`{"enabled":true,"workdays_only":false,"digest_times":["09:30","15:00"]}`))
	req.Header.Set("Content-Type", "application/json")
	res, err = http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/todos/config failed: status=%v err=%v", res.StatusCode, err)
	}
	res.Body.Close()

	// 4. Snooze todo
	res, err = http.Post(ts.URL+"/api/v1/todos/todo_1/snooze", "application/json",
		bytes.NewBufferString(`{"preset":"1h"}`))
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("POST snooze failed: status=%v err=%v", res.StatusCode, err)
	}
	res.Body.Close()

	// 5. Undo auto project assign
	res, err = http.Post(ts.URL+"/api/v1/sessions/classify-batch/undo-projects", "application/json", nil)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("POST undo-projects failed: status=%v err=%v", res.StatusCode, err)
	}
	res.Body.Close()
	if ctrl.reverted != 1 {
		t.Fatalf("expected UndoLastAutoProjectAssign called once, got %d", ctrl.reverted)
	}

	// 6. Trigger tag consolidation via classify-batch & undo-tags
	res, err = http.Post(ts.URL+"/api/v1/sessions/classify-batch", "application/json",
		bytes.NewBufferString(`{"mode":"tags"}`))
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("POST classify-batch (tags) failed: status=%v err=%v", res.StatusCode, err)
	}
	var tagSt core.BatchClassifyStatus
	_ = json.NewDecoder(res.Body).Decode(&tagSt)
	res.Body.Close()
	if ctrl.lastBatchOpts.Mode != "tags" || !ctrl.lastBatchOpts.ConsolidateTags || tagSt.TagsMerged != 3 || !tagSt.CanUndoTagConsolidation {
		t.Fatalf("unexpected classify-batch(tags) opts=%+v resp=%+v", ctrl.lastBatchOpts, tagSt)
	}

	res, err = http.Post(ts.URL+"/api/v1/sessions/classify-batch/undo-tags", "application/json", nil)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("POST undo-tags failed: status=%v err=%v", res.StatusCode, err)
	}
	var undoTagsResp struct {
		Reverted int `json:"reverted"`
	}
	_ = json.NewDecoder(res.Body).Decode(&undoTagsResp)
	res.Body.Close()
	if ctrl.revertedTags != 1 || undoTagsResp.Reverted != 2 {
		t.Fatalf("unexpected undo-tags result: calls=%d resp=%+v", ctrl.revertedTags, undoTagsResp)
	}
}
