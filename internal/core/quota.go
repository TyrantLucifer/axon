package core

import "time"

// QuotaWindow represents a single rate-limit or subscription allowance window
// (for example, a 5-hour rolling burst window or a 7-day weekly cap).
type QuotaWindow struct {
	ID           string     `json:"id"`
	Group        string     `json:"group,omitempty"`
	Label        string     `json:"label"`
	Window       string     `json:"window,omitempty"`
	WindowMins   int        `json:"window_mins,omitempty"`
	UsedPercent  float64    `json:"used_percent"`
	RemainingPct float64    `json:"remaining_percent"`
	ResetsAt     *time.Time `json:"resets_at,omitempty"`
	Description  string     `json:"description,omitempty"`
}

// QuotaCredits represents optional extra credits attached to an account subscription.
type QuotaCredits struct {
	HasCredits bool   `json:"has_credits"`
	Unlimited  bool   `json:"unlimited,omitempty"`
	Balance    string `json:"balance,omitempty"`
}

// SubscriptionQuotaSnapshot is a normalized, PII-free snapshot of an engine's
// subscription quota and rate-limit windows fetched from official CLI protocols.
type SubscriptionQuotaSnapshot struct {
	Adapter      string        `json:"adapter"`
	Label        string        `json:"label,omitempty"`
	Available    bool          `json:"available"`
	Protocol     string        `json:"protocol,omitempty"`
	PlanType     string        `json:"plan_type,omitempty"`
	AuthMode     string        `json:"auth_mode,omitempty"`
	UsageAllowed *bool         `json:"usage_allowed,omitempty"`
	Windows      []QuotaWindow `json:"windows,omitempty"`
	Credits      *QuotaCredits `json:"credits,omitempty"`
	ResetCredits int           `json:"reset_credits,omitempty"`
	FetchedAt    time.Time     `json:"fetched_at"`
	Source       string        `json:"source,omitempty"`
	Error        string        `json:"error,omitempty"`
	Note         string        `json:"note,omitempty"`
}

// SubscriptionQuotaOverview aggregates on-demand subscription quota snapshots across engines.
type SubscriptionQuotaOverview struct {
	Items     []SubscriptionQuotaSnapshot `json:"items"`
	FetchedAt time.Time                   `json:"fetched_at"`
	Cached    bool                        `json:"cached"`
}
