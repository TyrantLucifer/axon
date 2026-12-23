package scheduler

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

type fakeRunner struct {
	bus      *core.EventBus
	mu       sync.Mutex
	created  int
	prompts  []string
	failNext bool
}

func (f *fakeRunner) CreateSessionInProject(_ context.Context, projectID, title, _, workerName string) (core.Session, error) {
	f.mu.Lock()
	f.created++
	id := "sess_sched_" + string(rune('0'+f.created))
	f.mu.Unlock()
	return core.Session{
		ID:           id,
		ProjectID:    projectID,
		Title:        title,
		Status:       core.SessionIdle,
		ActiveWorker: core.WorkerBinding{AdapterName: workerName},
	}, nil
}

func (f *fakeRunner) UpdateSessionWorkerConfig(_ context.Context, _ string, _, _ string) (core.Session, error) {
	return core.Session{}, nil
}

func (f *fakeRunner) SendPrompt(_ context.Context, sessionID, _, text string) error {
	f.mu.Lock()
	f.prompts = append(f.prompts, text)
	fail := f.failNext
	f.mu.Unlock()
	go func() {
		time.Sleep(15 * time.Millisecond)
		if fail {
			f.bus.Publish(core.CanonicalEvent{
				SessionID: sessionID,
				Type:      core.EventSystemNotice,
				Payload:   json.RawMessage(`{"message":"worker exited with error: boom"}`),
			})
			return
		}
		f.bus.Publish(core.CanonicalEvent{
			SessionID: sessionID,
			Type:      core.EventWorkerDelta,
			Payload:   json.RawMessage(`{"delta":"巡检正常，共检查 4 个服务，无异常。"}`),
		})
		f.bus.Publish(core.CanonicalEvent{
			SessionID: sessionID,
			Type:      core.EventSystemNotice,
			Payload:   json.RawMessage(`{"message":"turn completed"}`),
		})
	}()
	return nil
}

func (f *fakeRunner) CancelTurn(_ context.Context, _ string) error           { return nil }
func (f *fakeRunner) ListProjects(_ context.Context) ([]core.Project, error) { return nil, nil }

func TestSchedulerCreateRunNowAndNotify(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	bus := core.NewEventBus()
	runner := &fakeRunner{bus: bus}
	svc := NewService(st, bus, runner)

	notified := make(chan core.ScheduledTaskRun, 1)
	svc.SetNotifier(func(_ context.Context, _ core.ScheduledTask, run core.ScheduledTaskRun) {
		notified <- run
	})

	ctx := context.Background()
	task, err := svc.CreateTask(ctx, core.ScheduledTask{
		Name:          "每日早检",
		Prompt:        "检查线上服务健康状态并输出日报",
		Worker:        "pi",
		Kind:          core.ScheduleKindCron,
		CronExpr:      "0 9 * * 1-5",
		Timezone:      DefaultTimezone,
		Enabled:       true,
		SkipIfRunning: true,
		NotifyMode:    core.NotifyAlways,
	})
	if err != nil {
		t.Fatalf("CreateTask failed: %v", err)
	}
	if task.NextRunAt == nil || task.ScheduleDesc != "工作日 09:00" {
		t.Fatalf("unexpected task: %+v", task)
	}

	if _, err := svc.RunNow(ctx, task.ID, "manual"); err != nil {
		t.Fatalf("RunNow failed: %v", err)
	}

	select {
	case run := <-notified:
		if run.Status != core.ScheduleRunSucceeded {
			t.Fatalf("expected succeeded run, got %+v", run)
		}
		if run.SessionID == "" || run.Summary != "巡检正常，共检查 4 个服务，无异常。" {
			t.Fatalf("unexpected run summary/session: %+v", run)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for scheduled run notification")
	}

	updated, err := svc.GetTask(ctx, task.ID)
	if err != nil || updated.RunCount != 1 || updated.LastStatus != core.ScheduleRunSucceeded {
		t.Fatalf("unexpected updated task: %+v err=%v", updated, err)
	}

	runs, err := svc.ListRuns(ctx, task.ID, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("expected 1 run record, got %+v err=%v", runs, err)
	}
}
