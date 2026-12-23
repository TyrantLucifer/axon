package core

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// TodoStatus represents the lightweight 3-column kanban state of a personal human todo item.
type TodoStatus string

const (
	TodoStatusTodo  TodoStatus = "todo"
	TodoStatusDoing TodoStatus = "doing"
	TodoStatusDone  TodoStatus = "done"
)

// NormalizeTodoStatus canonicalizes a todo status string, defaulting to "todo".
func NormalizeTodoStatus(raw string) TodoStatus {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(TodoStatusDoing), "in_progress", "progress", "active":
		return TodoStatusDoing
	case string(TodoStatusDone), "completed", "closed", "finished":
		return TodoStatusDone
	default:
		return TodoStatusTodo
	}
}

// TodoPriority represents a lightweight importance flag for a personal todo item.
type TodoPriority string

const (
	TodoPriorityNormal TodoPriority = "normal"
	TodoPriorityHigh   TodoPriority = "high"
)

// NormalizeTodoPriority canonicalizes a todo priority string, defaulting to "normal".
func NormalizeTodoPriority(raw string) TodoPriority {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(TodoPriorityHigh), "urgent", "important", "p0", "p1":
		return TodoPriorityHigh
	default:
		return TodoPriorityNormal
	}
}

// TodoItem represents a lightweight human-tracked action item (never auto-executed by AI).
type TodoItem struct {
	ID              string       `json:"id"`
	Title           string       `json:"title"`
	Notes           string       `json:"notes,omitempty"`
	Status          TodoStatus   `json:"status"`
	Priority        TodoPriority `json:"priority"`
	ProjectID       string       `json:"project_id,omitempty"`
	ProjectName     string       `json:"project_name,omitempty"`
	DueAt           *time.Time   `json:"due_at,omitempty"`
	RemindAt        *time.Time   `json:"remind_at,omitempty"`
	RemindedAt      *time.Time   `json:"reminded_at,omitempty"`
	SourceType      string       `json:"source_type,omitempty"` // "web" | "feishu" | "inbox" | "session"
	SourceRef       string       `json:"source_ref,omitempty"`
	SourceLabel     string       `json:"source_label,omitempty"`
	LinkedSessionID string       `json:"linked_session_id,omitempty"`
	CreatedAt       time.Time    `json:"created_at"`
	UpdatedAt       time.Time    `json:"updated_at"`
	CompletedAt     *time.Time   `json:"completed_at,omitempty"`
}

// TodoCreateRequest describes fields accepted when creating a todo item.
type TodoCreateRequest struct {
	Title           string       `json:"title"`
	Notes           string       `json:"notes,omitempty"`
	Status          TodoStatus   `json:"status,omitempty"`
	Priority        TodoPriority `json:"priority,omitempty"`
	ProjectID       string       `json:"project_id,omitempty"`
	DueAt           *time.Time   `json:"due_at,omitempty"`
	RemindAt        *time.Time   `json:"remind_at,omitempty"`
	SourceType      string       `json:"source_type,omitempty"`
	SourceRef       string       `json:"source_ref,omitempty"`
	SourceLabel     string       `json:"source_label,omitempty"`
	LinkedSessionID string       `json:"linked_session_id,omitempty"`
}

// TodoPatch holds optional partial mutations for an existing todo item.
type TodoPatch struct {
	Title           *string    `json:"title,omitempty"`
	Notes           *string    `json:"notes,omitempty"`
	Status          *string    `json:"status,omitempty"`
	Priority        *string    `json:"priority,omitempty"`
	ProjectID       *string    `json:"project_id,omitempty"`
	DueAt           *time.Time `json:"due_at,omitempty"`
	ClearDueAt      bool       `json:"clear_due_at,omitempty"`
	RemindAt        *time.Time `json:"remind_at,omitempty"`
	ClearRemindAt   bool       `json:"clear_remind_at,omitempty"`
	LinkedSessionID *string    `json:"linked_session_id,omitempty"`
}

// TodoExtractRequest carries free-form text and optional conversation context for LLM todo extraction.
type TodoExtractRequest struct {
	Text        string `json:"text"`
	Context     string `json:"context,omitempty"`
	SourceType  string `json:"source_type,omitempty"`
	SourceRef   string `json:"source_ref,omitempty"`
	SourceLabel string `json:"source_label,omitempty"`
	ProjectID   string `json:"project_id,omitempty"`
}

// TodoReminderConfig configures Feishu bot proactive reminders and daily digest time slots.
// Pointer booleans preserve enabled defaults when omitted from legacy config files.
type TodoReminderConfig struct {
	Enabled      *bool    `json:"enabled,omitempty"`       // default: true
	DigestTimes  []string `json:"digest_times,omitempty"`  // default when nil: ["10:00", "14:00", "19:00"]
	WorkdaysOnly *bool    `json:"workdays_only,omitempty"` // default: true (Mon-Fri)
	Timezone     string   `json:"timezone,omitempty"`      // default: "Asia/Shanghai"
	QuietStart   string   `json:"quiet_start,omitempty"`   // optional HH:MM, e.g. "22:00"
	QuietEnd     string   `json:"quiet_end,omitempty"`     // optional HH:MM, e.g. "08:30"
}

// DefaultTodoDigestTimes returns the default weekday reminder slots (10:00, 14:00, 19:00).
func DefaultTodoDigestTimes() []string {
	return []string{"10:00", "14:00", "19:00"}
}

// DefaultTodoReminderConfig returns the default todo reminder configuration.
func DefaultTodoReminderConfig() TodoReminderConfig {
	enabled := true
	workdaysOnly := true
	return TodoReminderConfig{
		Enabled:      &enabled,
		DigestTimes:  DefaultTodoDigestTimes(),
		WorkdaysOnly: &workdaysOnly,
		Timezone:     "Asia/Shanghai",
	}
}

func (c TodoReminderConfig) EffectiveEnabled() bool {
	if c.Enabled == nil {
		return true
	}
	return *c.Enabled
}

func (c TodoReminderConfig) EffectiveWorkdaysOnly() bool {
	if c.WorkdaysOnly == nil {
		return true
	}
	return *c.WorkdaysOnly
}

func (c TodoReminderConfig) EffectiveTimezone() string {
	tz := strings.TrimSpace(c.Timezone)
	if tz == "" {
		return "Asia/Shanghai"
	}
	return tz
}

// NormalizeTodoReminderConfig validates and normalizes a TodoReminderConfig.
func NormalizeTodoReminderConfig(in TodoReminderConfig) (TodoReminderConfig, error) {
	out := TodoReminderConfig{
		Timezone:   in.EffectiveTimezone(),
		QuietStart: strings.TrimSpace(in.QuietStart),
		QuietEnd:   strings.TrimSpace(in.QuietEnd),
	}
	enabled := in.EffectiveEnabled()
	workdays := in.EffectiveWorkdaysOnly()
	out.Enabled = &enabled
	out.WorkdaysOnly = &workdays

	if _, err := time.LoadLocation(out.Timezone); err != nil {
		return TodoReminderConfig{}, fmt.Errorf("invalid timezone %q: %w", out.Timezone, err)
	}

	if in.DigestTimes == nil {
		out.DigestTimes = DefaultTodoDigestTimes()
	} else {
		seen := make(map[string]bool, len(in.DigestTimes))
		clean := make([]string, 0, len(in.DigestTimes))
		for _, raw := range in.DigestTimes {
			norm, ok := NormalizeHHMM(raw)
			if !ok {
				return TodoReminderConfig{}, fmt.Errorf("invalid digest time %q (expected HH:MM)", raw)
			}
			if !seen[norm] {
				seen[norm] = true
				clean = append(clean, norm)
			}
		}
		sort.Strings(clean)
		out.DigestTimes = clean
	}

	if out.QuietStart != "" || out.QuietEnd != "" {
		ns, okS := NormalizeHHMM(out.QuietStart)
		ne, okE := NormalizeHHMM(out.QuietEnd)
		if !okS || !okE {
			return TodoReminderConfig{}, fmt.Errorf("quiet_start and quiet_end must both be valid HH:MM (got %q, %q)", out.QuietStart, out.QuietEnd)
		}
		out.QuietStart = ns
		out.QuietEnd = ne
	}
	return out, nil
}

// NormalizeHHMM parses and canonicalizes a 24-hour clock string like "9:5" or "14:00" into "HH:MM".
func NormalizeHHMM(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return "", false
	}
	h, errH := strconv.Atoi(strings.TrimSpace(parts[0]))
	m, errM := strconv.Atoi(strings.TrimSpace(parts[1]))
	if errH != nil || errM != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return "", false
	}
	return fmt.Sprintf("%02d:%02d", h, m), true
}

// InQuietWindow reports whether the given local clock time falls inside [quietStart, quietEnd).
func InQuietWindow(localNow time.Time, quietStart, quietEnd string) bool {
	if quietStart == "" || quietEnd == "" || quietStart == quietEnd {
		return false
	}
	sMin, okS := parseHHMMMinutes(quietStart)
	eMin, okE := parseHHMMMinutes(quietEnd)
	if !okS || !okE {
		return false
	}
	cur := localNow.Hour()*60 + localNow.Minute()
	if sMin < eMin {
		return cur >= sMin && cur < eMin
	}
	// Overnight quiet window (e.g. 22:00 -> 08:30).
	return cur >= sMin || cur < eMin
}

func parseHHMMMinutes(hhmm string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(hhmm), ":")
	if len(parts) != 2 {
		return 0, false
	}
	h, errH := strconv.Atoi(parts[0])
	m, errM := strconv.Atoi(parts[1])
	if errH != nil || errM != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}
