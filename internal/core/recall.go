package core

import "time"

// KnowledgeChunk is one searchable section of a memory note or project.
type KnowledgeChunk struct {
	ID           string    `json:"id"`
	SourceKind   string    `json:"source_kind"` // memory | project
	SourceKey    string    `json:"source_key"`
	SectionTitle string    `json:"section_title"`
	Scope        string    `json:"scope"`    // general | corp
	Audience     string    `json:"audience"` // private | group
	Aliases      []string  `json:"aliases,omitempty"`
	Body         string    `json:"body"`
	ContentHash  string    `json:"content_hash"`
	Embedding    []float32 `json:"embedding,omitempty"`
	EmbedModel   string    `json:"embed_model,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type RecallMatch struct {
	Kind         string  `json:"kind"` // memory | project | outcome
	Key          string  `json:"key"`
	SectionTitle string  `json:"section_title,omitempty"`
	Score        float64 `json:"score"`
	Reason       string  `json:"reason"`
	Snippet      string  `json:"snippet"`
	FullPointer  string  `json:"full_pointer"`
}

type RecallResult struct {
	MatchedProjectID  string        `json:"matched_project_id,omitempty"`
	ProjectConfidence string        `json:"project_confidence"` // high | medium | low
	AutoBindProject   bool          `json:"auto_bind_project"`
	InjectedText      string        `json:"injected_text"`
	InjectedKeys      []string      `json:"injected_keys"`
	Matches           []RecallMatch `json:"matches"`
	TierUsed          string        `json:"tier_used"` // L0 | L1 | L2 | none
	LatencyMs         int64         `json:"latency_ms"`
}

// EmbeddingConfig is opt-in. APIKeyEnv holds the variable name, never its value.
type EmbeddingConfig struct {
	Enabled    bool   `json:"enabled" yaml:"enabled"`
	BaseURL    string `json:"base_url" yaml:"base_url"`
	APIKeyEnv  string `json:"api_key_env" yaml:"api_key_env"`
	Model      string `json:"model" yaml:"model"`
	TimeoutMs  int    `json:"timeout_ms" yaml:"timeout_ms"`
	Dimensions int    `json:"dimensions" yaml:"dimensions"`
}
