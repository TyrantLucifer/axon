package core

import "time"

type ScheduleKind string

const (
	ScheduleKindCron ScheduleKind = "cron"
	ScheduleKindOnce ScheduleKind = "once"
)

type ScheduleNotifyMode string

const (
	NotifyAlways  ScheduleNotifyMode = "always"
	NotifyOnError ScheduleNotifyMode = "on_error"
	NotifyNone    ScheduleNotifyMode = "none"
)

type ScheduleRunStatus string

const (
	ScheduleRunRunning   ScheduleRunStatus = "running"
	ScheduleRunSucceeded ScheduleRunStatus = "succeeded"
	ScheduleRunFailed    ScheduleRunStatus = "failed"
	ScheduleRunSkipped   ScheduleRunStatus = "skipped"
)

// ScheduledTask defines an automated recurring (cron) or one-shot Agent task.
type ScheduledTask struct {
	ID            string             `json:"id"`
	Name          string             `json:"name"`
	Prompt        string             `json:"prompt"`
	ProjectID     string             `json:"project_id,omitempty"`
	ProjectName   string             `json:"project_name,omitempty"`
	Worker        string             `json:"worker"`
	Model         string             `json:"model,omitempty"`
	Thinking      string             `json:"thinking,omitempty"`
	Kind          ScheduleKind       `json:"kind"`             // "cron" | "once"
	CronExpr      string             `json:"cron_expr"`        // standard 5-field cron (min hour dom month dow)
	RunAt         *time.Time         `json:"run_at,omitempty"` // for kind=="once"
	Timezone      string             `json:"timezone"`         // default "Asia/Shanghai"
	Enabled       bool               `json:"enabled"`
	SkipIfRunning bool               `json:"skip_if_running"`
	TimeoutSec    int                `json:"timeout_sec"` // 0 -> default 900s (15 min)
	NotifyMode    ScheduleNotifyMode `json:"notify_mode"` // "always" | "on_error" | "none"
	NotifyChatID  string             `json:"notify_chat_id,omitempty"`
	NotifyTarget  string             `json:"notify_target,omitempty"` // optional display label (e.g. group name)
	ScheduleDesc  string             `json:"schedule_desc,omitempty"` // computed human-readable description
	NextRunAt     *time.Time         `json:"next_run_at,omitempty"`
	LastRunAt     *time.Time         `json:"last_run_at,omitempty"`
	LastStatus    ScheduleRunStatus  `json:"last_status,omitempty"`
	LastSessionID string             `json:"last_session_id,omitempty"`
	LastError     string             `json:"last_error,omitempty"`
	RunCount      int                `json:"run_count"`
	Running       bool               `json:"running,omitempty"`
	CreatedAt     time.Time          `json:"created_at"`
	UpdatedAt     time.Time          `json:"updated_at"`
}

// ScheduledTaskRun records one execution instance of a ScheduledTask.
type ScheduledTaskRun struct {
	ID         string            `json:"id"`
	TaskID     string            `json:"task_id"`
	TaskName   string            `json:"task_name,omitempty"`
	Trigger    string            `json:"trigger"` // "cron" | "once" | "manual" | "feishu" | "cli"
	Status     ScheduleRunStatus `json:"status"`
	SessionID  string            `json:"session_id,omitempty"`
	Worker     string            `json:"worker,omitempty"`
	Summary    string            `json:"summary,omitempty"`
	Error      string            `json:"error,omitempty"`
	DurationMs int64             `json:"duration_ms"`
	StartedAt  time.Time         `json:"started_at"`
	FinishedAt *time.Time        `json:"finished_at,omitempty"`
}

// ScheduleOverview aggregates tasks and quick dashboard stats.
type ScheduleOverview struct {
	TotalCount   int                `json:"total_count"`
	EnabledCount int                `json:"enabled_count"`
	RunningCount int                `json:"running_count"`
	TodayRuns    int                `json:"today_runs"`
	TodayErrors  int                `json:"today_errors"`
	Timezone     string             `json:"timezone"`
	Tasks        []ScheduledTask    `json:"tasks"`
	RecentRuns   []ScheduledTaskRun `json:"recent_runs,omitempty"`
}

// SchedulePreview is returned by /api/v1/schedules/preview to validate expressions live.
type SchedulePreview struct {
	Valid       bool        `json:"valid"`
	Description string      `json:"description,omitempty"`
	Timezone    string      `json:"timezone"`
	NextRuns    []time.Time `json:"next_runs,omitempty"`
	Error       string      `json:"error,omitempty"`
}
