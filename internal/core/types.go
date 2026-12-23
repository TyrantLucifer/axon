package core

import (
	"encoding/json"
	"errors"
	"time"
)

// ErrDeferredForUpgrade indicates that axond is draining for a self-upgrade and the
// incoming prompt was durably persisted for automatic replay after the new daemon starts.
var ErrDeferredForUpgrade = errors.New("axond is draining for upgrade; prompt saved and will auto-resume after restart")

// DeferredPrompt represents a user prompt received while axond was draining for upgrade.
type DeferredPrompt struct {
	ID              string       `json:"id"`
	RequestID       string       `json:"request_id,omitempty"`
	PublicGroup     bool         `json:"public_group,omitempty"`
	SessionID       string       `json:"session_id"`
	Surface         string       `json:"surface"`
	Text            string       `json:"text"`
	Mode            string       `json:"mode,omitempty"`
	UseQuote        bool         `json:"use_quote,omitempty"`
	QuoteDecisionID string       `json:"quote_decision_id,omitempty"`
	Attachments     []Attachment `json:"attachments,omitempty"`
	CreatedAt       time.Time    `json:"created_at"`
}

// ActiveSessionSnapshot captures lightweight live metadata for a session currently blocking upgrade drain.
type ActiveSessionSnapshot struct {
	ID         string `json:"id"`
	Title      string `json:"title,omitempty"`
	Adapter    string `json:"adapter,omitempty"`
	ElapsedSec int64  `json:"elapsed_sec,omitempty"`
}

type SessionStatus string

const (
	SessionIdle            SessionStatus = "idle"
	SessionRunning         SessionStatus = "running"
	SessionWaitingApproval SessionStatus = "waiting_approval"
	SessionPaused          SessionStatus = "paused"
	SessionArchived        SessionStatus = "archived"
)

// SessionCategory classifies a session by its primary intent/content so long histories remain scannable.
type SessionCategory string

const (
	SessionCategoryCoding     SessionCategory = "coding"
	SessionCategoryDebug      SessionCategory = "debug"
	SessionCategoryResearch   SessionCategory = "research"
	SessionCategoryOps        SessionCategory = "ops"
	SessionCategoryDelegation SessionCategory = "delegation"
	SessionCategoryNoise      SessionCategory = "noise"
)

// IsStructuralSessionCategory reports whether cat is a structural/hygiene category
// ("delegation" or "noise") that is kept separate from AI-induced substantive topic categories.
func IsStructuralSessionCategory(cat SessionCategory) bool {
	return cat == SessionCategoryDelegation || cat == SessionCategoryNoise
}

// NormalizeSessionCategory normalizes either one of the 6 built-in category keys
// (coding, debug, research, ops, delegation, noise) or any clean dynamic/AI-induced
// topic category label (<= 16 runes, excluding reserved virtual tab names).
func NormalizeSessionCategory(raw string) SessionCategory {
	s := trimSpaceSimple(raw)
	if s == "" {
		return ""
	}
	lower := asciiLowerSimple(s)
	switch SessionCategory(lower) {
	case SessionCategoryCoding,
		SessionCategoryDebug,
		SessionCategoryResearch,
		SessionCategoryOps,
		SessionCategoryDelegation,
		SessionCategoryNoise:
		return SessionCategory(lower)
	}
	switch lower {
	case "all", "archived", "全部", "归档", "已归档":
		return ""
	case "委派", "专家委派":
		return SessionCategoryDelegation
	case "无效", "无效会话":
		return SessionCategoryNoise
	}
	// Strip control chars and collapse internal whitespace into a single space.
	var runes []rune
	prevSpace := false
	for _, r := range s {
		if r < 32 || r == 127 {
			if r == '\n' || r == '\r' || r == '\t' {
				if !prevSpace && len(runes) > 0 {
					runes = append(runes, ' ')
					prevSpace = true
				}
			}
			continue
		}
		if r == ' ' {
			if !prevSpace && len(runes) > 0 {
				runes = append(runes, ' ')
				prevSpace = true
			}
			continue
		}
		runes = append(runes, r)
		prevSpace = false
		if len(runes) >= 16 {
			break
		}
	}
	out := trimSpaceSimple(string(runes))
	if out == "" {
		return ""
	}
	return SessionCategory(out)
}

// NormalizeSessionTags trims, deduplicates (ASCII case-insensitive), and bounds session tags (at most 4 tags, <= 20 runes each).
func NormalizeSessionTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(tags))
	out := make([]string, 0, len(tags))
	for _, raw := range tags {
		t := trimSpaceSimple(raw)
		if t == "" {
			continue
		}
		runes := []rune(t)
		if len(runes) > 20 {
			t = string(runes[:20])
		}
		key := asciiLowerSimple(t)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, t)
		if len(out) >= 4 {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func asciiLowerSimple(s string) string {
	buf := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		buf[i] = c
	}
	return string(buf)
}

type EventType string

const (
	EventUserMessage       EventType = "user.message"
	EventWorkerDelta       EventType = "worker.delta"
	EventWorkerToolCall    EventType = "worker.tool_call"
	EventWorkerToolResult  EventType = "worker.tool_result"
	EventWorkerMedia       EventType = "worker.media"
	EventWorkerUsage       EventType = "worker.usage"
	EventApprovalRequested EventType = "approval.requested"
	EventApprovalResolved  EventType = "approval.resolved"
	EventWorkerSwitched    EventType = "worker.switched"
	EventGitDiffSnapshot   EventType = "git.diff_snapshot"
	EventSystemNotice      EventType = "system.notice"
	EventDecisionCard      EventType = "decision.card"
	EventDecisionUpdated   EventType = "decision.updated"
	EventWorldUpdated      EventType = "world.updated"
	EventSubagentLifecycle EventType = "subagent.lifecycle"
	EventSubagentEvent     EventType = "subagent.event"
)

// Attachment represents a user-uploaded file (image, video, audio, PDF, code, log) attached to a chat message.
type Attachment struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Path     string `json:"path"`
	Kind     string `json:"kind"` // "image" | "video" | "audio" | "file"
	MimeType string `json:"mime_type,omitempty"`
	Size     int64  `json:"size"`
}

// FeishuWorkspace represents a Feishu Topic Group bound as an Axon concurrent workspace
// (1 topic = 1 isolated Axon session). ProjectID == "" denotes the main general workspace.
type FeishuWorkspace struct {
	ChatID      string    `json:"chat_id"`
	Name        string    `json:"name"`
	ProjectID   string    `json:"project_id,omitempty"`
	ChatMode    string    `json:"chat_mode"` // "topic" | "group"
	OwnerOpenID string    `json:"owner_open_id,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// FeishuThreadBinding permanently maps a Feishu thread_id / message_id / card_id to an Axon session_id.
type FeishuThreadBinding struct {
	BindKey   string    `json:"bind_key"`
	SessionID string    `json:"session_id"`
	ChatID    string    `json:"chat_id,omitempty"`
	RootMsgID string    `json:"root_msg_id,omitempty"`
	ThreadID  string    `json:"thread_id,omitempty"`
	InboxID   string    `json:"inbox_id,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// WorkspaceMount represents one cloud repository or directory mounted into a Project or Session.
type WorkspaceMount struct {
	Name         string `json:"name,omitempty"`
	Role         string `json:"role,omitempty"`
	Path         string `json:"path"`
	WorktreePath string `json:"worktree_path,omitempty"`
	Branch       string `json:"branch,omitempty"`
	Primary      bool   `json:"primary,omitempty"`
}

// EffectivePath returns the active working path for this mount (WorktreePath if present, otherwise Path).
func (m WorkspaceMount) EffectivePath() string {
	if m.WorktreePath != "" {
		return m.WorktreePath
	}
	return m.Path
}

// Project groups related sessions, one or more mounted cloud directories, default worker, and persistent background context.
type Project struct {
	ID            string           `json:"id"`
	Name          string           `json:"name"`
	Description   string           `json:"description,omitempty"`
	NodeID        string           `json:"node_id,omitempty"`
	RepoPath      string           `json:"repo_path,omitempty"`
	Mounts        []WorkspaceMount `json:"mounts,omitempty"`
	WorktreeMode  string           `json:"worktree_mode,omitempty"` // ""|"auto" | "direct" | "worktree"
	DefaultWorker string           `json:"default_worker,omitempty"`
	Instructions  string           `json:"instructions,omitempty"`
	Zone          string           `json:"zone"`
	SessionCount  int              `json:"session_count"`
	CreatedAt     time.Time        `json:"created_at"`
	UpdatedAt     time.Time        `json:"updated_at"`
}

// EffectiveMounts returns the normalized mount list, falling back to legacy RepoPath if Mounts is empty.
func (p Project) EffectiveMounts() []WorkspaceMount {
	return NormalizeMounts(p.Mounts, p.RepoPath)
}

// PrimaryPath returns the primary mounted directory path (or empty string if none).
func (p Project) PrimaryPath() string {
	mounts := p.EffectiveMounts()
	if len(mounts) == 0 {
		return ""
	}
	return mounts[0].Path
}

// EffectiveWorktreeMode resolves "auto" -> "direct" for multi-mount projects and "worktree" for single-repo projects.
func (p Project) EffectiveWorktreeMode() string {
	switch p.WorktreeMode {
	case "direct", "worktree":
		return p.WorktreeMode
	default:
		if len(p.EffectiveMounts()) > 1 {
			return "direct"
		}
		return "worktree"
	}
}

// Session represents a durable, surface-agnostic, worker-agnostic task session.
type Session struct {
	ID                  string           `json:"id"`
	ProjectID           string           `json:"project_id,omitempty"`
	ProjectLocked       bool             `json:"project_locked,omitempty"`
	NodeID              string           `json:"node_id,omitempty"`
	AgentPresetID       string           `json:"agent_preset_id,omitempty"`
	ParentSessionID     string           `json:"parent_session_id,omitempty"`
	ForkedFromSessionID string           `json:"forked_from_session_id,omitempty"`
	ForkedAtSeq         uint64           `json:"forked_at_seq,omitempty"`
	IsSuper             bool             `json:"is_super,omitempty"`
	ExternalKey         string           `json:"external_key,omitempty"`
	OriginHost          string           `json:"origin_host,omitempty"`
	Title               string           `json:"title"`
	TitleLocked         bool             `json:"title_locked,omitempty"`
	Summary             string           `json:"summary,omitempty"`
	SummaryTurnCount    int              `json:"summary_turn_count,omitempty"`
	Category            SessionCategory  `json:"category,omitempty"`
	Tags                []string         `json:"tags,omitempty"`
	Pinned              bool             `json:"pinned"`
	CategoryLocked      bool             `json:"category_locked,omitempty"`
	MessageCount        int              `json:"message_count,omitempty"`
	Status              SessionStatus    `json:"status"`
	Zone                string           `json:"zone"`
	RepoPath            string           `json:"repo_path,omitempty"`
	WorktreePath        string           `json:"worktree_path,omitempty"`
	Branch              string           `json:"branch,omitempty"`
	Mounts              []WorkspaceMount `json:"mounts,omitempty"`
	ActiveWorker        WorkerBinding    `json:"active_worker"`
	FeishuBinding       *FeishuBinding   `json:"feishu_binding,omitempty"`
	CreatedAt           time.Time        `json:"created_at"`
	UpdatedAt           time.Time        `json:"updated_at"`
}

// EffectiveMounts returns the session's mounted directories, synthesizing a primary entry from WorktreePath/RepoPath if needed.
func (s Session) EffectiveMounts() []WorkspaceMount {
	if len(s.Mounts) > 0 {
		return NormalizeMounts(s.Mounts, s.RepoPath)
	}
	basePath := s.RepoPath
	if basePath == "" {
		basePath = s.WorktreePath
	}
	mounts := NormalizeMounts(nil, basePath)
	if len(mounts) == 1 {
		if s.WorktreePath != "" {
			mounts[0].WorktreePath = s.WorktreePath
		}
		if s.Branch != "" {
			mounts[0].Branch = s.Branch
		}
	}
	return mounts
}

// ExtraWorkdirs returns all active non-primary mounted directory paths (for CLI `--add-dir`).
func (s Session) ExtraWorkdirs() []string {
	mounts := s.EffectiveMounts()
	if len(mounts) <= 1 {
		return nil
	}
	primary := mounts[0].EffectivePath()
	seen := map[string]bool{primary: true}
	var out []string
	for _, m := range mounts[1:] {
		p := m.EffectivePath()
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// NormalizeMounts cleans, deduplicates, ensures a single primary mount at index 0, and preserves backward compatibility with fallbackPath.
func NormalizeMounts(mounts []WorkspaceMount, fallbackPath string) []WorkspaceMount {
	var cleaned []WorkspaceMount
	seen := make(map[string]bool)
	add := func(m WorkspaceMount) {
		p := trimMountPath(m.Path)
		if p == "" {
			return
		}
		if seen[p] {
			return
		}
		seen[p] = true
		name := trimSpaceSimple(m.Name)
		if name == "" {
			name = baseNameFromPath(p)
		}
		cleaned = append(cleaned, WorkspaceMount{
			Name:         name,
			Role:         trimSpaceSimple(m.Role),
			Path:         p,
			WorktreePath: trimMountPath(m.WorktreePath),
			Branch:       trimSpaceSimple(m.Branch),
			Primary:      m.Primary,
		})
	}
	for _, m := range mounts {
		add(m)
	}
	if len(cleaned) == 0 && trimMountPath(fallbackPath) != "" {
		add(WorkspaceMount{Path: fallbackPath, Primary: true})
	}
	if len(cleaned) == 0 {
		return nil
	}
	primaryIdx := 0
	for i, m := range cleaned {
		if m.Primary {
			primaryIdx = i
			break
		}
	}
	if primaryIdx != 0 {
		p := cleaned[primaryIdx]
		copy(cleaned[1:primaryIdx+1], cleaned[0:primaryIdx])
		cleaned[0] = p
	}
	for i := range cleaned {
		cleaned[i].Primary = (i == 0)
	}
	return cleaned
}

func trimSpaceSimple(s string) string {
	start := 0
	for start < len(s) && (s[start] == ' ' || s[start] == '\t' || s[start] == '\n' || s[start] == '\r') {
		start++
	}
	end := len(s)
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t' || s[end-1] == '\n' || s[end-1] == '\r') {
		end--
	}
	return s[start:end]
}

func trimMountPath(p string) string {
	p = trimSpaceSimple(p)
	for len(p) > 1 && p[len(p)-1] == '/' {
		p = p[:len(p)-1]
	}
	return p
}

func baseNameFromPath(p string) string {
	p = trimMountPath(p)
	if p == "" || p == "/" {
		return p
	}
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[i+1:]
		}
	}
	return p
}

type WorkerBinding struct {
	AdapterName     string `json:"adapter_name"`
	Model           string `json:"model,omitempty"`
	ThinkingLevel   string `json:"thinking_level,omitempty"`
	NativeSessionID string `json:"native_session_id,omitempty"`
	PID             int    `json:"pid,omitempty"`
}

type ModelOption struct {
	ID             string   `json:"id"`
	Label          string   `json:"label"`
	Provider       string   `json:"provider,omitempty"`
	ThinkingLevels []string `json:"thinking_levels,omitempty"`
}

type WorkerModelCatalog struct {
	DefaultModel    string        `json:"default_model,omitempty"`
	DefaultThinking string        `json:"default_thinking,omitempty"`
	Models          []ModelOption `json:"models,omitempty"`
	ThinkingLevels  []string      `json:"thinking_levels,omitempty"`
}

type FeishuBinding struct {
	ChatID        string `json:"chat_id"`
	RootMessageID string `json:"root_message_id"`
	CardMessageID string `json:"card_message_id,omitempty"`
}

// ForkSessionOptions configures how an existing session is forked into a new independent branch.
type ForkSessionOptions struct {
	UpToSeq       uint64 `json:"up_to_seq,omitempty"`
	Title         string `json:"title,omitempty"`
	WorkerName    string `json:"worker,omitempty"`
	Model         string `json:"model,omitempty"`
	ThinkingLevel string `json:"thinking_level,omitempty"`
}

// CanonicalEvent is the single append-only event envelope shared across all surfaces and workers.
type CanonicalEvent struct {
	Seq           uint64          `json:"seq"`
	SessionID     string          `json:"session_id"`
	Type          EventType       `json:"type"`
	SourceSurface string          `json:"source_surface,omitempty"`
	Worker        string          `json:"worker,omitempty"`
	Timestamp     time.Time       `json:"timestamp"`
	Payload       json.RawMessage `json:"payload,omitempty"`
}

type ApprovalDecision struct {
	Approved bool   `json:"approved"`
	Reason   string `json:"reason,omitempty"`
	Actor    string `json:"actor,omitempty"`
}

type TriageLevel string

const (
	TriageP0     TriageLevel = "P0"
	TriageP1     TriageLevel = "P1"
	TriageP2     TriageLevel = "P2"
	TriageIgnore TriageLevel = "ignore"
)

// Signal represents an inbound raw event emitted by a SignalIngestor (e.g. Feishu user poller).
type Signal struct {
	ID        string            `json:"id"`
	Source    string            `json:"source"`
	Zone      string            `json:"zone"`
	ChatID    string            `json:"chat_id,omitempty"`
	Sender    string            `json:"sender,omitempty"`
	Content   string            `json:"content"`
	Metadata  map[string]string `json:"metadata,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
}

// InboxItem is a triaged signal presented to the user via Feishu card or Web Inbox.
type InboxItem struct {
	ID               string      `json:"id"`
	SignalID         string      `json:"signal_id"`
	Zone             string      `json:"zone"`
	Level            TriageLevel `json:"level"`
	Title            string      `json:"title"`
	Summary          string      `json:"summary"`
	RawContent       string      `json:"raw_content,omitempty"`
	AISummarized     bool        `json:"ai_summarized,omitempty"`
	SuggestedActions []string    `json:"suggested_actions,omitempty"`
	LinkedSessionID  string      `json:"linked_session_id,omitempty"`
	CreatedAt        time.Time   `json:"created_at"`
}
