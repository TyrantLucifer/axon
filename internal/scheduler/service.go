package scheduler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

// SessionRunner is the minimal subset of engine.Manager needed by the Scheduler.
type SessionRunner interface {
	CreateSessionInProject(ctx context.Context, projectID, title, repoPath, workerName string) (core.Session, error)
	UpdateSessionWorkerConfig(ctx context.Context, sessionID, model, thinking string) (core.Session, error)
	SendPrompt(ctx context.Context, sessionID, surfaceName, text string) error
	CancelTurn(ctx context.Context, sessionID string) error
	ListProjects(ctx context.Context) ([]core.Project, error)
}

// RunNotifier is invoked asynchronously when a scheduled task run completes.
type RunNotifier func(ctx context.Context, task core.ScheduledTask, run core.ScheduledTaskRun)

// Service persists, schedules, and executes recurring/one-shot Agent tasks.
type Service struct {
	store  *store.Store
	bus    *core.EventBus
	runner SessionRunner

	mu       sync.Mutex
	running  map[string]string // taskID -> active runID
	notifier RunNotifier
	nowFunc  func() time.Time
}

func NewService(st *store.Store, bus *core.EventBus, runner SessionRunner) *Service {
	return &Service{
		store:   st,
		bus:     bus,
		runner:  runner,
		running: make(map[string]string),
		nowFunc: time.Now,
	}
}

func (s *Service) SetNotifier(fn RunNotifier) {
	s.mu.Lock()
	s.notifier = fn
	s.mu.Unlock()
}

func (s *Service) now() time.Time {
	if s.nowFunc != nil {
		return s.nowFunc()
	}
	return time.Now()
}

// Start runs the background scheduler loop until ctx is canceled.
func (s *Service) Start(ctx context.Context) {
	_ = s.store.ResetStaleRunningScheduleRuns(ctx)
	// Refresh any missing next_run_at timestamps on startup.
	s.reconcileNextRuns(ctx)

	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.Tick(ctx)
			}
		}
	}()
}

func (s *Service) reconcileNextRuns(ctx context.Context) {
	tasks, err := s.store.ListScheduledTasks(ctx)
	if err != nil {
		return
	}
	now := s.now()
	for _, t := range tasks {
		if !t.Enabled {
			continue
		}
		if t.NextRunAt != nil && !t.NextRunAt.IsZero() {
			continue
		}
		next, err := ComputeNextRun(t.Kind, t.CronExpr, t.RunAt, t.Timezone, now)
		if err != nil {
			continue
		}
		t.NextRunAt = next
		_ = s.store.UpsertScheduledTask(ctx, t)
	}
}

// Tick evaluates all enabled tasks and launches any due ones.
func (s *Service) Tick(ctx context.Context) {
	tasks, err := s.store.ListScheduledTasks(ctx)
	if err != nil {
		log.Printf("scheduler tick list error: %v", err)
		return
	}
	now := s.now().UTC()
	for _, t := range tasks {
		if !t.Enabled || t.NextRunAt == nil || t.NextRunAt.IsZero() {
			continue
		}
		if t.NextRunAt.After(now) {
			continue
		}
		// Advance next_run_at immediately BEFORE launching so the next 15s tick never double-fires.
		if t.Kind == core.ScheduleKindOnce {
			t.Enabled = false
			t.NextRunAt = nil
		} else {
			next, err := ComputeNextRun(t.Kind, t.CronExpr, t.RunAt, t.Timezone, now)
			if err != nil {
				log.Printf("scheduler compute next_run failed for %s: %v", t.ID, err)
				t.Enabled = false
				t.NextRunAt = nil
			} else {
				t.NextRunAt = next
			}
		}
		_ = s.store.UpsertScheduledTask(ctx, t)

		trigger := string(t.Kind)
		if trigger == "" {
			trigger = "cron"
		}
		s.launchRun(ctx, t, trigger)
	}
}

// Overview returns all scheduled tasks plus dashboard counts and recent runs.
func (s *Service) Overview(ctx context.Context) (core.ScheduleOverview, error) {
	tasks, err := s.store.ListScheduledTasks(ctx)
	if err != nil {
		return core.ScheduleOverview{}, err
	}
	projNames := s.projectNameMap(ctx)
	s.mu.Lock()
	runningCopy := make(map[string]bool, len(s.running))
	for k := range s.running {
		runningCopy[k] = true
	}
	s.mu.Unlock()

	ov := core.ScheduleOverview{
		TotalCount: len(tasks),
		Timezone:   DefaultTimezone,
		Tasks:      make([]core.ScheduledTask, 0, len(tasks)),
	}
	for _, t := range tasks {
		t.ProjectName = projNames[t.ProjectID]
		t.ScheduleDesc = DescribeSchedule(t.Kind, t.CronExpr, t.RunAt, t.Timezone)
		t.Running = runningCopy[t.ID]
		if t.Enabled {
			ov.EnabledCount++
		}
		if t.Running {
			ov.RunningCount++
		}
		ov.Tasks = append(ov.Tasks, t)
	}

	loc := LoadLocation(DefaultTimezone)
	localNow := s.now().In(loc)
	todayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	if total, failed, err := s.store.CountScheduleRunsSince(ctx, todayStart); err == nil {
		ov.TodayRuns = total
		ov.TodayErrors = failed
	}
	if recent, err := s.store.ListScheduledTaskRuns(ctx, "", 20); err == nil {
		ov.RecentRuns = recent
	}
	return ov, nil
}

func (s *Service) GetTask(ctx context.Context, id string) (core.ScheduledTask, error) {
	t, err := s.store.GetScheduledTask(ctx, id)
	if err != nil {
		return core.ScheduledTask{}, err
	}
	projNames := s.projectNameMap(ctx)
	t.ProjectName = projNames[t.ProjectID]
	t.ScheduleDesc = DescribeSchedule(t.Kind, t.CronExpr, t.RunAt, t.Timezone)
	s.mu.Lock()
	_, t.Running = s.running[t.ID]
	s.mu.Unlock()
	return t, nil
}

func (s *Service) CreateTask(ctx context.Context, req core.ScheduledTask) (core.ScheduledTask, error) {
	t, err := s.normalizeAndValidate(req, true)
	if err != nil {
		return core.ScheduledTask{}, err
	}
	if err := s.store.UpsertScheduledTask(ctx, t); err != nil {
		return core.ScheduledTask{}, err
	}
	return s.GetTask(ctx, t.ID)
}

func (s *Service) UpdateTask(ctx context.Context, id string, req core.ScheduledTask) (core.ScheduledTask, error) {
	existing, err := s.store.GetScheduledTask(ctx, id)
	if err != nil {
		return core.ScheduledTask{}, err
	}
	req.ID = existing.ID
	req.CreatedAt = existing.CreatedAt
	req.LastRunAt = existing.LastRunAt
	req.LastStatus = existing.LastStatus
	req.LastSessionID = existing.LastSessionID
	req.LastError = existing.LastError
	req.RunCount = existing.RunCount

	t, err := s.normalizeAndValidate(req, false)
	if err != nil {
		return core.ScheduledTask{}, err
	}
	if err := s.store.UpsertScheduledTask(ctx, t); err != nil {
		return core.ScheduledTask{}, err
	}
	return s.GetTask(ctx, t.ID)
}

func (s *Service) ToggleTask(ctx context.Context, id string, enabled bool) (core.ScheduledTask, error) {
	t, err := s.store.GetScheduledTask(ctx, id)
	if err != nil {
		return core.ScheduledTask{}, err
	}
	t.Enabled = enabled
	if enabled {
		next, err := ComputeNextRun(t.Kind, t.CronExpr, t.RunAt, t.Timezone, s.now())
		if err != nil {
			return core.ScheduledTask{}, err
		}
		if t.Kind == core.ScheduleKindOnce && next == nil {
			return core.ScheduledTask{}, fmt.Errorf("一次性任务的计划时间已过期，请先修改执行时间后再启用")
		}
		t.NextRunAt = next
	} else {
		t.NextRunAt = nil
	}
	if err := s.store.UpsertScheduledTask(ctx, t); err != nil {
		return core.ScheduledTask{}, err
	}
	return s.GetTask(ctx, t.ID)
}

func (s *Service) DeleteTask(ctx context.Context, id string) error {
	return s.store.DeleteScheduledTask(ctx, id)
}

func (s *Service) ListRuns(ctx context.Context, taskID string, limit int) ([]core.ScheduledTaskRun, error) {
	return s.store.ListScheduledTaskRuns(ctx, taskID, limit)
}

func (s *Service) Preview(kind core.ScheduleKind, cronExpr string, runAt *time.Time, tz string) core.SchedulePreview {
	if tz == "" {
		tz = DefaultTimezone
	}
	loc := LoadLocation(tz)
	now := s.now().In(loc)
	if kind == "" {
		kind = core.ScheduleKindCron
	}
	if kind == core.ScheduleKindOnce {
		if runAt == nil || runAt.IsZero() {
			return core.SchedulePreview{Valid: false, Timezone: tz, Error: "请指定一次性执行时间"}
		}
		target := runAt.In(loc)
		if !target.After(now) {
			return core.SchedulePreview{Valid: false, Timezone: tz, Error: "执行时间必须晚于当前时间"}
		}
		return core.SchedulePreview{
			Valid:       true,
			Timezone:    tz,
			Description: DescribeSchedule(kind, cronExpr, runAt, tz),
			NextRuns:    []time.Time{target.UTC()},
		}
	}
	spec, err := ParseCron(cronExpr)
	if err != nil {
		return core.SchedulePreview{Valid: false, Timezone: tz, Error: err.Error()}
	}
	times, err := spec.NextN(now, 5)
	if err != nil {
		return core.SchedulePreview{Valid: false, Timezone: tz, Error: err.Error()}
	}
	utcTimes := make([]time.Time, len(times))
	for i, ts := range times {
		utcTimes[i] = ts.UTC()
	}
	return core.SchedulePreview{
		Valid:       true,
		Timezone:    tz,
		Description: DescribeSchedule(kind, cronExpr, runAt, tz),
		NextRuns:    utcTimes,
	}
}

// RunNow triggers an immediate execution of the given task in the background and returns the queued run record.
func (s *Service) RunNow(ctx context.Context, id string, trigger string) (core.ScheduledTaskRun, error) {
	t, err := s.store.GetScheduledTask(ctx, id)
	if err != nil {
		return core.ScheduledTaskRun{}, err
	}
	if trigger == "" {
		trigger = "manual"
	}
	run, err := s.launchRun(context.Background(), t, trigger)
	return run, err
}

func (s *Service) launchRun(ctx context.Context, t core.ScheduledTask, trigger string) (core.ScheduledTaskRun, error) {
	started := s.now().UTC()
	runID := newScheduleRunID()

	s.mu.Lock()
	if _, active := s.running[t.ID]; active && t.SkipIfRunning {
		s.mu.Unlock()
		fin := s.now().UTC()
		skipped := core.ScheduledTaskRun{
			ID:         runID,
			TaskID:     t.ID,
			TaskName:   t.Name,
			Trigger:    trigger,
			Status:     core.ScheduleRunSkipped,
			Worker:     t.Worker,
			Summary:    "上次执行尚未结束，已按防重叠策略跳过本次触发",
			StartedAt:  started,
			FinishedAt: &fin,
		}
		_ = s.store.InsertScheduledTaskRun(ctx, skipped)
		return skipped, nil
	}
	s.running[t.ID] = runID
	s.mu.Unlock()

	run := core.ScheduledTaskRun{
		ID:        runID,
		TaskID:    t.ID,
		TaskName:  t.Name,
		Trigger:   trigger,
		Status:    core.ScheduleRunRunning,
		Worker:    t.Worker,
		StartedAt: started,
	}
	_ = s.store.InsertScheduledTaskRun(ctx, run)

	go s.executeRun(t, run)
	return run, nil
}

func (s *Service) executeRun(t core.ScheduledTask, run core.ScheduledTaskRun) {
	defer func() {
		s.mu.Lock()
		if cur, ok := s.running[t.ID]; ok && cur == run.ID {
			delete(s.running, t.ID)
		}
		s.mu.Unlock()
	}()

	timeoutSec := t.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 900
	}
	runCtx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSec)*time.Second)
	defer cancel()

	loc := LoadLocation(t.Timezone)
	sessionTitle := fmt.Sprintf("[定时] %s · %s", t.Name, run.StartedAt.In(loc).Format("01-02 15:04"))

	// Always create a clean isolated session for each scheduled trigger.
	sess, err := s.runner.CreateSessionInProject(runCtx, t.ProjectID, sessionTitle, "", t.Worker)
	if err != nil {
		s.finishRun(t, run, core.ScheduleRunFailed, "", "", "创建会话失败: "+err.Error())
		return
	}
	run.SessionID = sess.ID
	if sess.ActiveWorker.AdapterName != "" {
		run.Worker = sess.ActiveWorker.AdapterName
	}
	_ = s.store.InsertScheduledTaskRun(context.Background(), run)

	if strings.TrimSpace(t.Model) != "" || strings.TrimSpace(t.Thinking) != "" {
		if _, err := s.runner.UpdateSessionWorkerConfig(runCtx, sess.ID, t.Model, t.Thinking); err != nil {
			log.Printf("scheduler %s update worker config warning: %v", t.ID, err)
		}
	}

	sub, unsub := s.bus.Subscribe(sess.ID, 128)
	defer unsub()

	if err := s.runner.SendPrompt(runCtx, sess.ID, "scheduler", t.Prompt); err != nil {
		s.finishRun(t, run, core.ScheduleRunFailed, sess.ID, "", "派发任务失败: "+err.Error())
		return
	}

	var (
		replyBuf strings.Builder
		finalErr string
		status   = core.ScheduleRunSucceeded
	)

loop:
	for {
		select {
		case <-runCtx.Done():
			_ = s.runner.CancelTurn(context.Background(), sess.ID)
			status = core.ScheduleRunFailed
			finalErr = fmt.Sprintf("执行超时（超过 %d 秒）", timeoutSec)
			break loop
		case ev, ok := <-sub:
			if !ok {
				break loop
			}
			switch ev.Type {
			case core.EventWorkerDelta:
				var p struct {
					Delta string `json:"delta"`
				}
				if json.Unmarshal(ev.Payload, &p) == nil && p.Delta != "" {
					replyBuf.WriteString(p.Delta)
				}
			case core.EventSystemNotice:
				var p struct {
					Message string `json:"message"`
				}
				if json.Unmarshal(ev.Payload, &p) == nil {
					msg := strings.TrimSpace(p.Message)
					if strings.Contains(msg, "turn completed") {
						status = core.ScheduleRunSucceeded
						break loop
					}
					if strings.Contains(msg, "turn interrupted") ||
						strings.Contains(msg, "exited with error") ||
						strings.Contains(msg, "failed") {
						status = core.ScheduleRunFailed
						finalErr = msg
						break loop
					}
				}
			}
		}
	}

	summary := strings.TrimSpace(replyBuf.String())
	if len([]rune(summary)) > 1500 {
		summary = string([]rune(summary)[:1500]) + "..."
	}
	s.finishRun(t, run, status, sess.ID, summary, finalErr)
}

func (s *Service) finishRun(t core.ScheduledTask, run core.ScheduledTaskRun, status core.ScheduleRunStatus, sessionID, summary, errMsg string) {
	fin := s.now().UTC()
	run.Status = status
	run.SessionID = sessionID
	run.Summary = summary
	run.Error = errMsg
	run.FinishedAt = &fin
	run.DurationMs = fin.Sub(run.StartedAt).Milliseconds()
	if run.DurationMs < 0 {
		run.DurationMs = 0
	}
	_ = s.store.InsertScheduledTaskRun(context.Background(), run)

	// Reload latest task state so we don't overwrite concurrent config edits.
	latest, err := s.store.GetScheduledTask(context.Background(), t.ID)
	if err == nil {
		latest.LastRunAt = &fin
		latest.LastStatus = status
		latest.LastSessionID = sessionID
		latest.LastError = errMsg
		latest.RunCount++
		_ = s.store.UpsertScheduledTask(context.Background(), latest)
		t = latest
	}

	s.mu.Lock()
	notifier := s.notifier
	s.mu.Unlock()
	if notifier == nil {
		return
	}
	shouldNotify := t.NotifyMode == core.NotifyAlways ||
		(t.NotifyMode == core.NotifyOnError && status == core.ScheduleRunFailed)
	if shouldNotify {
		go notifier(context.Background(), t, run)
	}
}

func (s *Service) normalizeAndValidate(req core.ScheduledTask, isCreate bool) (core.ScheduledTask, error) {
	req.Name = strings.TrimSpace(req.Name)
	req.Prompt = strings.TrimSpace(req.Prompt)
	req.ProjectID = strings.TrimSpace(req.ProjectID)
	req.Worker = strings.TrimSpace(req.Worker)
	req.Model = strings.TrimSpace(req.Model)
	req.Thinking = strings.TrimSpace(req.Thinking)
	req.CronExpr = strings.TrimSpace(req.CronExpr)
	req.Timezone = strings.TrimSpace(req.Timezone)
	req.NotifyChatID = strings.TrimSpace(req.NotifyChatID)
	req.NotifyTarget = strings.TrimSpace(req.NotifyTarget)

	if req.Name == "" {
		return core.ScheduledTask{}, fmt.Errorf("任务名称不能为空")
	}
	if req.Prompt == "" {
		return core.ScheduledTask{}, fmt.Errorf("任务指令（Prompt）不能为空")
	}
	if req.Worker == "" {
		req.Worker = "pi"
	}
	if req.Timezone == "" {
		req.Timezone = DefaultTimezone
	}
	if req.Kind == "" {
		req.Kind = core.ScheduleKindCron
	}
	if req.Kind != core.ScheduleKindCron && req.Kind != core.ScheduleKindOnce {
		return core.ScheduledTask{}, fmt.Errorf("不支持的调度类型: %s", req.Kind)
	}
	if req.NotifyMode == "" {
		req.NotifyMode = core.NotifyAlways
	}
	if req.TimeoutSec <= 0 {
		req.TimeoutSec = 900
	}
	if isCreate {
		if req.ID == "" {
			req.ID = newScheduleTaskID()
		}
		req.CreatedAt = s.now().UTC()
	}

	// Validate expression and compute next_run_at.
	if req.Kind == core.ScheduleKindCron {
		if _, err := ParseCron(req.CronExpr); err != nil {
			return core.ScheduledTask{}, err
		}
	} else {
		if req.RunAt == nil || req.RunAt.IsZero() {
			return core.ScheduledTask{}, fmt.Errorf("一次性定时任务必须指定执行时间")
		}
	}
	if req.Enabled {
		next, err := ComputeNextRun(req.Kind, req.CronExpr, req.RunAt, req.Timezone, s.now())
		if err != nil {
			return core.ScheduledTask{}, err
		}
		if req.Kind == core.ScheduleKindOnce && next == nil {
			return core.ScheduledTask{}, fmt.Errorf("一次性任务的计划时间必须晚于当前时间")
		}
		req.NextRunAt = next
	} else {
		req.NextRunAt = nil
	}
	return req, nil
}

func (s *Service) projectNameMap(ctx context.Context) map[string]string {
	out := make(map[string]string)
	if s.runner == nil {
		return out
	}
	projs, err := s.runner.ListProjects(ctx)
	if err != nil {
		return out
	}
	for _, p := range projs {
		out[p.ID] = p.Name
	}
	return out
}

func newScheduleTaskID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "cron_" + hex.EncodeToString(b[:])
}

func newScheduleRunID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "run_" + hex.EncodeToString(b[:])
}
