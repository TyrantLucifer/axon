package command

import (
	"context"

	"github.com/TyrantLucifer/axon/internal/core"
)

// MatchStatus distinguishes unmatched normal prompts from matched, invalid, or denied commands.
// Only MatchNoMatch is permitted to fall through to normal LLM prompt execution.
type MatchStatus uint8

const (
	MatchNoMatch MatchStatus = iota
	MatchMatched
	MatchInvalid
	MatchDenied
)

func (s MatchStatus) String() string {
	switch s {
	case MatchMatched:
		return "matched"
	case MatchInvalid:
		return "invalid"
	case MatchDenied:
		return "denied"
	default:
		return "no_match"
	}
}

// ExecutionMode indicates whether a planned command completes synchronously or orchestrates
// an asynchronous turn/approval/delivery lifecycle.
type ExecutionMode uint8

const (
	ModeSync ExecutionMode = iota
	ModeAsyncOrchestrated
)

func (m ExecutionMode) String() string {
	switch m {
	case ModeAsyncOrchestrated:
		return "async_orchestrated"
	default:
		return "sync"
	}
}

// AuthRequirement declares the minimum verified identity level needed to invoke a command.
type AuthRequirement uint8

const (
	AuthAny AuthRequirement = iota
	AuthVerifiedOwner
)

func (a AuthRequirement) String() string {
	switch a {
	case AuthVerifiedOwner:
		return "verified_owner"
	default:
		return "any"
	}
}

// VisibilityPolicy controls the maximum output audience allowed for a command's result.
type VisibilityPolicy uint8

const (
	VisibilityInPlace VisibilityPolicy = iota
	VisibilityDMOnly
	VisibilityWorkspaceOrDM
	VisibilityConfigurable
)

func (v VisibilityPolicy) String() string {
	switch v {
	case VisibilityDMOnly:
		return "dm_only"
	case VisibilityWorkspaceOrDM:
		return "workspace_or_dm"
	case VisibilityConfigurable:
		return "configurable"
	default:
		return "in_place"
	}
}

// FlagType describes a typed command flag.
type FlagType string

const (
	FlagBool   FlagType = "bool"
	FlagString FlagType = "string"
)

// FlagSpec declares a supported CLI-style flag for a command.
type FlagSpec struct {
	Name        string   `json:"name"`
	Short       string   `json:"short,omitempty"`
	Type        FlagType `json:"type"`
	Enum        []string `json:"enum,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Description string   `json:"description,omitempty"`
}

// Spec declaratively defines a command's syntax, origins, security policy, and discoverability.
type Spec struct {
	Name                string           `json:"name"`
	Aliases             []string         `json:"aliases,omitempty"`
	BareAliases         []string         `json:"bare_aliases,omitempty"`
	Subcommands         []string         `json:"subcommands,omitempty"`
	Group               string           `json:"group"`
	Summary             string           `json:"summary"`
	Usage               string           `json:"usage,omitempty"`
	Examples            []string         `json:"examples,omitempty"`
	AllowedOrigins      []core.Origin    `json:"allowed_origins,omitempty"`
	AllowInAxonPrefix   bool             `json:"allow_in_axon_prefix,omitempty"`
	RequireStructInAxon bool             `json:"require_struct_in_axon,omitempty"`
	AllowPunctuationSep bool             `json:"allow_punctuation_sep,omitempty"`
	Auth                AuthRequirement  `json:"auth"`
	Visibility          VisibilityPolicy `json:"visibility"`
	NeedsGroupContext   bool             `json:"needs_group_context,omitempty"`
	Flags               []FlagSpec       `json:"flags,omitempty"`
	Hidden              bool             `json:"hidden,omitempty"`
}

// Invocation holds the lexed and normalized command invocation.
type Invocation struct {
	Raw           string
	CommandName   string
	RawToken      string
	ViaAxonPrefix bool
	BareTrigger   bool
	ReplyOverride string // "" | "thread" | "private"
	ReplyIdentity string // "" | "user" | "bot"
	ConfirmReply  bool
	Flags         map[string]string
	Subcommand    string
	Args          string
	Escaped       bool
	CleanText     string
}

// BoolFlag returns true if a boolean flag was explicitly passed.
func (inv Invocation) BoolFlag(name string) bool {
	if inv.Flags == nil {
		return false
	}
	v, ok := inv.Flags[name]
	return ok && (v == "" || v == "true" || v == "1")
}

// StringFlag returns the value of a string flag.
func (inv Invocation) StringFlag(name string) string {
	if inv.Flags == nil {
		return ""
	}
	return inv.Flags[name]
}

// GroupContext carries lazily-fetched chat/thread/quote context for group commands.
type GroupContext struct {
	ChatID     string
	ChatName   string
	QuotedText string
	Context    string
	SourceRef  string
	ProjectID  string
}

// Request carries immutable execution context supplied by the calling surface.
type Request struct {
	Meta               core.ExecutionMeta
	SessionID          string
	SourceLabel        string
	SourceRef          string
	ProjectID          string
	HasQuote           bool
	QuotedText         string
	GroupContextLoader func(ctx context.Context) (GroupContext, error)
}

// Plan represents the pure, side-effect-free execution plan produced before running a command.
type Plan struct {
	Mode              ExecutionMode `json:"mode"`
	Command           string        `json:"command"`
	Action            string        `json:"action"`
	TargetAudience    core.Audience `json:"target_audience"`
	NeedsGroupContext bool          `json:"needs_group_context"`
	ProgressHint      string        `json:"progress_hint,omitempty"`
	Summary           string        `json:"summary,omitempty"`
	RuntimeChecks     []string      `json:"runtime_checks,omitempty"`
	Data              any           `json:"-"`
}

// Receipt records correlation IDs and status returned by command execution.
type Receipt struct {
	RequestID    string `json:"request_id,omitempty"`
	Status       string `json:"status,omitempty"`
	SessionID    string `json:"session_id,omitempty"`
	QueueID      string `json:"queue_id,omitempty"`
	ApprovalID   string `json:"approval_id,omitempty"`
	DelegationID string `json:"delegation_id,omitempty"`
	MessageID    string `json:"message_id,omitempty"`
}

// Result is the structured, surface-agnostic output of executing a command.
type Result struct {
	Status         MatchStatus   `json:"status"`
	Command        string        `json:"command,omitempty"`
	Plan           *Plan         `json:"plan,omitempty"`
	OutputAudience core.Audience `json:"output_audience,omitempty"`
	Text           string        `json:"text,omitempty"`
	ViewKind       string        `json:"view_kind,omitempty"`
	ViewData       any           `json:"view_data,omitempty"`
	Receipt        *Receipt      `json:"receipt,omitempty"`
	ErrorCode      string        `json:"error_code,omitempty"`
	Message        string        `json:"message,omitempty"`
	Escaped        bool          `json:"escaped,omitempty"`
	CleanText      string        `json:"clean_text,omitempty"`
}

// Resolution captures the pure pre-execution outcome of Resolve (used by Execute and /explain).
type Resolution struct {
	Status     MatchStatus `json:"status"`
	Spec       *Spec       `json:"spec,omitempty"`
	Invocation Invocation  `json:"invocation"`
	Plan       *Plan       `json:"plan,omitempty"`
	ErrorCode  string      `json:"error_code,omitempty"`
	Message    string      `json:"message,omitempty"`
}

// QueryHandler handles synchronous query/lightweight commands registered via RegisterQuery.
type QueryHandler func(ctx context.Context, req Request, inv Invocation) (Result, error)

// Planner builds a side-effect-free Plan for commands whose execution mode or validation depends on arguments.
type Planner func(req Request, inv Invocation) (Plan, MatchStatus, string, string)

// Executor runs a previously planned command.
type Executor func(ctx context.Context, req Request, inv Invocation, plan Plan) (Result, error)

// Entry binds a declarative Spec to its Planner and Executor.
type Entry struct {
	Spec     Spec
	Plan     Planner
	Execute  Executor
	IsCustom bool
}
