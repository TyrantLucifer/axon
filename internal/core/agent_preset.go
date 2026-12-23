package core

import "time"

const (
	PermissionFull     = "full"
	PermissionReadOnly = "readonly"
	PermissionNoPush   = "no_push"
)

// AgentPreset defines a declarative specialist agent role stored as JSON under ~/.axon/agents/<id>.json.
type AgentPreset struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	Aliases          []string  `json:"aliases,omitempty"`
	Avatar           string    `json:"avatar,omitempty"`
	Description      string    `json:"description,omitempty"`
	Worker           string    `json:"worker"`
	Model            string    `json:"model,omitempty"`
	ThinkingLevel    string    `json:"thinking_level,omitempty"`
	PermissionMode   string    `json:"permission_mode,omitempty"` // "full" | "readonly" | "no_push"
	Skills           []string  `json:"skills,omitempty"`
	SystemPrompt     string    `json:"system_prompt,omitempty"`
	DefaultProjectID string    `json:"default_project_id,omitempty"`
	DefaultRepoPath  string    `json:"default_repo_path,omitempty"`
	BuiltIn          bool      `json:"built_in,omitempty"`
	FilePath         string    `json:"file_path,omitempty"`
	UpdatedAt        time.Time `json:"updated_at,omitempty"`
}

// CreateSessionOptions provides rich optional session creation parameters (project, preset, model, parent, node).
type CreateSessionOptions struct {
	ProjectID       string `json:"project_id,omitempty"`
	NodeID          string `json:"node_id,omitempty"`
	Title           string `json:"title,omitempty"`
	RepoPath        string `json:"repo_path,omitempty"`
	WorkerName      string `json:"worker,omitempty"`
	Model           string `json:"model,omitempty"`
	ThinkingLevel   string `json:"thinking_level,omitempty"`
	AgentPresetID   string `json:"agent_preset_id,omitempty"`
	ParentSessionID string `json:"parent_session_id,omitempty"`
	Zone            string `json:"zone,omitempty"`
}

// InlinePresetDirective represents a parsed leading `@preset` or `/delegate @preset` command
// inside an existing session.
type InlinePresetDirective struct {
	Kind      string // "mention" | "delegate"
	Target    string // raw token without leading '@' or '/'
	Task      string // optional task body after target
	Escaped   bool   // true when input started with `\@...` to suppress delegation
	CleanText string // unescaped text when Escaped == true
}

// DelegationTask tracks a Router -> Worker background specialist sub-task spawned from a parent session.
type DelegationTask struct {
	ID              string     `json:"id"`
	BatchID         string     `json:"batch_id,omitempty"`
	ParentSessionID string     `json:"parent_session_id"`
	ChildSessionID  string     `json:"child_session_id"`
	PresetID        string     `json:"preset_id,omitempty"`
	PresetName      string     `json:"preset_name"`
	PresetAvatar    string     `json:"preset_avatar,omitempty"`
	Worker          string     `json:"worker"`
	Model           string     `json:"model,omitempty"`
	RoutingReason   string     `json:"routing_reason,omitempty"`
	Task            string     `json:"task"`
	Status          string     `json:"status"` // "running" | "completed" | "failed" | "cancelled"
	ResultSummary   string     `json:"result_summary,omitempty"`
	Error           string     `json:"error,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	CompletedAt     *time.Time `json:"completed_at,omitempty"`
}

// SuperRoutingRule defines one configurable scenario -> engine/model/preset routing guideline for Axon Core.
type SuperRoutingRule struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Match         string `json:"match"`
	Worker        string `json:"worker"`
	Model         string `json:"model,omitempty"`
	ThinkingLevel string `json:"thinking_level,omitempty"`
	PresetID      string `json:"preset_id,omitempty"`
	Enabled       bool   `json:"enabled"`
}

// SuperRoutingConfig configures the SOTA engine for Axon Core itself plus dynamic specialist routing rules.
type SuperRoutingConfig struct {
	BrainWorker   string             `json:"brain_worker"`
	BrainModel    string             `json:"brain_model,omitempty"`
	BrainThinking string             `json:"brain_thinking,omitempty"`
	Rules         []SuperRoutingRule `json:"rules"`
	CustomPolicy  string             `json:"custom_policy,omitempty"`
}

// DefaultSuperRoutingConfig returns the recommended SOTA Brain + tiered multi-engine routing matrix.
func DefaultSuperRoutingConfig() SuperRoutingConfig {
	return SuperRoutingConfig{
		BrainWorker:   "claude",
		BrainModel:    "claude-sonnet-4-5",
		BrainThinking: "high",
		Rules: []SuperRoutingRule{
			{
				ID:            "triage-rootcause",
				Name:          "Incident Triage & Root-Cause",
				Match:         "Production incidents, error logs, alerts, P0/P1 debugging and root-cause analysis",
				Worker:        "codex",
				Model:         "gpt-5.4",
				ThinkingLevel: "high",
				PresetID:      "incident-triage",
				Enabled:       true,
			},
			{
				ID:            "coding-fix",
				Name:          "编码实现与精准修复",
				Match:         "新功能开发、Bug 修复、多文件重构、补充单测与脚本编写",
				Worker:        "codex",
				Model:         "gpt-5.4",
				ThinkingLevel: "high",
				Enabled:       true,
			},
			{
				ID:            "mr-review",
				Name:          "MR / Diff 严格审查",
				Match:         "Code Review、PR/MR 审查、性能退化与并发安全边界检查",
				Worker:        "codex",
				Model:         "gpt-5.4",
				ThinkingLevel: "high",
				PresetID:      "mr-reviewer",
				Enabled:       true,
			},
			{
				ID:            "arch-research",
				Name:          "架构推演与长文调研",
				Match:         "系统设计、技术方案权衡、跨仓库全景调研、多模态与超长上下文分析",
				Worker:        "gemini",
				Model:         "gemini-2.5-pro",
				ThinkingLevel: "high",
				PresetID:      "architect",
				Enabled:       true,
			},
			{
				ID:            "quick-docs",
				Name:          "轻量速查与文档整理",
				Match:         "中文技术文档撰写、群聊摘要、常规状态速查与低复杂度辅助任务",
				Worker:        "pi",
				ThinkingLevel: "low",
				PresetID:      "tech-writer",
				Enabled:       true,
			},
		},
	}
}
