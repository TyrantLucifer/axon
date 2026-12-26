package core

import "time"

// FeishuAutoDispatchConfig controls autonomous command recognition and alert dispatching
// on monitored Feishu groups (WhitelistPoller).
// All dispatched work runs privately in Axon Web / Super Chat / owner's private Feishu Bot
// workspace — Axon NEVER posts replies back into monitored coworker groups.
type FeishuAutoDispatchConfig struct {
	// SelfCommandEnabled recognizes slash commands sent by the owner in monitored groups
	// (e.g. /super, /review, /triage, /codex, /pi) and silently dispatches them with recent
	// group chat context.
	SelfCommandEnabled bool `json:"self_command_enabled"`

	// SelfCommandReplyInThread, when enabled, replies directly under the owner's original /axon
	// message in-thread using the owner's own Feishu user_access_token (requires im:message.send_as_user + im:message).
	// Can also be overridden per-message with `/axon!` / `--reply` or `--private`.
	SelfCommandReplyInThread bool `json:"self_command_reply_in_thread"`

	// SelfCommandReplyIdentity optionally prefers "bot" (Axon Bot interactive card),
	// or "" / "auto" (adaptive) when replying in-thread.
	SelfCommandReplyIdentity string `json:"self_command_reply_identity,omitempty"`

	// AutoAlertEnabled automatically dispatches newly arriving monitored-group alerts
	// matching AutoAlertMinLevel (+ optional AutoAlertKeywords) to AutoAlertTarget.
	AutoAlertEnabled bool `json:"auto_alert_enabled"`

	// AutoAlertMinLevel: "P0" (urgent only, default) or "P1" (P0 + P1 important).
	AutoAlertMinLevel string `json:"auto_alert_min_level"`

	// AutoAlertTarget: "super" (Super Chat Chief-of-Staff, default),
	// "preset:<id>" (e.g. "preset:incident-triage"), or "worker:<name>" (e.g. "worker:pi").
	AutoAlertTarget string `json:"auto_alert_target"`

	// AutoAlertKeywords: optional case-insensitive keyword filter. Empty = all alerts meeting MinLevel.
	AutoAlertKeywords []string `json:"auto_alert_keywords,omitempty"`

	// MaxPerHour caps total autonomous dispatches per rolling hour to prevent alert-storm token burn.
	MaxPerHour int `json:"max_per_hour"`

	// NotifyFeishu sends a private Feishu Bot notification card to the owner's workspace/DM
	// whenever an auto-dispatch fires.
	NotifyFeishu bool `json:"notify_feishu"`
}

// AutoDispatchRecord records a single autonomous dispatch triggered by Feishu watchlist monitoring.
type AutoDispatchRecord struct {
	ID            string    `json:"id"`
	Kind          string    `json:"kind"` // "self_command" | "auto_alert"
	ChatID        string    `json:"chat_id"`
	ChatName      string    `json:"chat_name"`
	MessageID     string    `json:"message_id"`
	RootMessageID string    `json:"root_message_id,omitempty"`
	ThreadID      string    `json:"thread_id,omitempty"`
	Trigger       string    `json:"trigger"` // e.g. "/triage" or "P0"
	Target        string    `json:"target"`  // e.g. "super", "preset:incident-triage", "worker:codex"
	SessionID     string    `json:"session_id"`
	Snippet       string    `json:"snippet"`
	ReplyAsUser   bool      `json:"reply_as_user,omitempty"`
	ReplyIdentity string    `json:"reply_identity,omitempty"` // "" | "auto" | "user" | "bot"
	ReplyMode     string    `json:"reply_mode,omitempty"`     // "" | "private" | "thread_auto" | "thread_confirm"
	ReplyFormat   string    `json:"reply_format,omitempty"`   // "" | "text" | "card"
	WarningNote   string    `json:"warning_note,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

// FeishuAutoDispatchStatus is returned by GET /api/v1/feishu/autodispatch.
type FeishuAutoDispatchStatus struct {
	Config             FeishuAutoDispatchConfig `json:"config"`
	DispatchedThisHour int                      `json:"dispatched_this_hour"`
	OwnerOpenID        string                   `json:"owner_open_id,omitempty"`
	OwnerName          string                   `json:"owner_name,omitempty"`
	PollerRunning      bool                     `json:"poller_running"`
	GlobalSearchStatus string                   `json:"global_search_status,omitempty"` // "ready" | "missing_scope" | "user_not_ready" | "idle"
	GlobalSearchHint   string                   `json:"global_search_hint,omitempty"`
	Recent             []AutoDispatchRecord     `json:"recent"`
}
