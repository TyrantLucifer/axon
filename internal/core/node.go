package core

import "time"

// NodeSyncStatus tracks real-time local-to-cloud historical session sync progress for a node.
type NodeSyncStatus struct {
	Phase          string         `json:"phase"` // "scanning" | "uploading" | "idle" | "error"
	SourceHost     string         `json:"source_host,omitempty"`
	Scanned        int            `json:"scanned"`
	TotalDelta     int            `json:"total_delta"`
	Uploaded       int            `json:"uploaded"`
	Indexed        int            `json:"indexed"`
	Adopted        int            `json:"adopted"`
	Unchanged      int            `json:"unchanged"`
	Failed         int            `json:"failed"`
	CurrentBatch   int            `json:"current_batch"`
	TotalBatches   int            `json:"total_batches"`
	CurrentAdapter string         `json:"current_adapter,omitempty"`
	ByAdapter      map[string]int `json:"by_adapter,omitempty"`
	Message        string         `json:"message,omitempty"`
	LastError      string         `json:"last_error,omitempty"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

// NodeInfo describes a compute node in the Axon yamux node mesh (either built-in "local" or a remote peer).
type NodeInfo struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Hostname       string          `json:"hostname,omitempty"`
	OS             string          `json:"os,omitempty"`
	Arch           string          `json:"arch,omitempty"`
	HomeDir        string          `json:"home_dir,omitempty"`
	DefaultWorkdir string          `json:"default_workdir,omitempty"`
	Status         string          `json:"status"` // "online" | "offline"
	IsLocal        bool            `json:"is_local,omitempty"`
	Workers        []string        `json:"workers,omitempty"`
	Tags           []string        `json:"tags,omitempty"`
	RemoteAddr     string          `json:"remote_addr,omitempty"`
	LatencyMs      int64           `json:"latency_ms,omitempty"`
	ConnectedAt    *time.Time      `json:"connected_at,omitempty"`
	LastSeenAt     time.Time       `json:"last_seen_at"`
	SyncStatus     *NodeSyncStatus `json:"sync_status,omitempty"`
}

// NodeToken is a revocable join secret used by `axon node join` to authenticate outbound yamux tunnels.
type NodeToken struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Token      string     `json:"token"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

type NodeFSDirEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsGit   bool   `json:"is_git"`
	HasDocs bool   `json:"has_docs"`
}

type NodeFSRootBookmark struct {
	Label string `json:"label"`
	Path  string `json:"path"`
}

type NodeFSDirsResponse struct {
	Current string               `json:"current"`
	Parent  string               `json:"parent"`
	Roots   []NodeFSRootBookmark `json:"roots"`
	Entries []NodeFSDirEntry     `json:"entries"`
}

type NodeFilePreview struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty"`
	IsBinary  bool   `json:"is_binary,omitempty"`
}

type NodeExecRequest struct {
	Command    string   `json:"command"`
	Args       []string `json:"args,omitempty"`
	Workdir    string   `json:"workdir,omitempty"`
	TimeoutSec int      `json:"timeout_sec,omitempty"`
}

type NodeExecResponse struct {
	ExitCode   int    `json:"exit_code"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	DurationMs int64  `json:"duration_ms"`
}
