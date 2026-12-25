package onecontext

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

const (
	stdioMaxConcurrency = 8
	stdioMaxPending     = 64
	stdioEOFDrainGrace  = 100 * time.Millisecond
)

type sessionZoneCtxKey struct{}
type workerSessionCtxKey struct{}

// WithSessionZone attaches a compliance session zone ("corp" | "personal" | "general")
// to a context for per-request MCP scope filtering.
func WithSessionZone(ctx context.Context, zone string) context.Context {
	return context.WithValue(ctx, sessionZoneCtxKey{}, strings.TrimSpace(zone))
}

// WithWorkerContext attaches a server-verified WorkerSessionContext (derived from WorkerGrant)
// to a request context for the restricted /api/v1/worker-mcp endpoint.
func WithWorkerContext(ctx context.Context, wctx core.WorkerSessionContext) context.Context {
	return context.WithValue(ctx, workerSessionCtxKey{}, wctx)
}

// WorkerContextFromContext retrieves the server-verified WorkerSessionContext if present.
func WorkerContextFromContext(ctx context.Context) (core.WorkerSessionContext, bool) {
	if ctx == nil {
		return core.WorkerSessionContext{}, false
	}
	wctx, ok := ctx.Value(workerSessionCtxKey{}).(core.WorkerSessionContext)
	if !ok || strings.TrimSpace(wctx.SessionID) == "" {
		return core.WorkerSessionContext{}, false
	}
	return wctx, true
}

// AgentDelegator is the narrow orchestration contract injected by internal/engine
// into the restricted Worker MCP server.
type AgentDelegator interface {
	InvokeAgent(ctx context.Context, caller core.WorkerSessionContext, req core.InvokeAgentReq) (core.InvokeAgentResult, error)
	GetAgentStatus(ctx context.Context, caller core.WorkerSessionContext, childSessionID string) (core.AgentStatusResult, error)
	SendAgentMessage(ctx context.Context, caller core.WorkerSessionContext, req core.SendAgentReq) (core.SendAgentResult, error)
	CancelAgent(ctx context.Context, caller core.WorkerSessionContext, childSessionID string) (core.CancelAgentResult, error)
}

// OutboundMessenger is the narrow outbound messaging contract injected into MCPServer
// so Agents can search visible Feishu chats and submit guarded outbound send requests.
type OutboundMessenger interface {
	ListOutboundChats(ctx context.Context, query string) ([]core.OutboundChatOption, string, error)
	SendOutbound(ctx context.Context, caller core.OutboundCaller, req core.OutboundSendReq) (core.OutboundSendResult, error)
	GetOutboundApproval(ctx context.Context, approvalID string) (core.OutboundApproval, error)
}

func effectiveSessionZone(ctx context.Context) string {
	if ctx != nil {
		if z, ok := ctx.Value(sessionZoneCtxKey{}).(string); ok && strings.TrimSpace(z) != "" {
			return strings.TrimSpace(z)
		}
	}
	return strings.TrimSpace(os.Getenv("AXON_SESSION_ZONE"))
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// MCPServer exposes Axon's OneContext (Memory Vault + Cross-Agent Session Recall)
// over standard JSON-RPC 2.0 MCP (both stdio for `axon mcp-serve` and HTTP POST /mcp).
// When constructed via NewWorkerMCPServer, it additionally exposes restricted
// cross-engine agent orchestration tools bound strictly to WorkerSessionContext.
type MCPServer struct {
	vault      *Vault
	store      *store.Store
	delegator  AgentDelegator
	outbound   OutboundMessenger
	workerMode bool
}

func NewMCPServer(vault *Vault, st *store.Store) *MCPServer {
	return &MCPServer{vault: vault, store: st}
}

// NewWorkerMCPServer constructs a restricted MCP server for the loopback-only
// /api/v1/worker-mcp endpoint, exposing axon_invoke_agent and axon_agent_status
// alongside strictly zone/trust-tier-scoped OneContext memory tools.
func NewWorkerMCPServer(vault *Vault, st *store.Store, delegator AgentDelegator) *MCPServer {
	return &MCPServer{
		vault:      vault,
		store:      st,
		delegator:  delegator,
		workerMode: true,
	}
}

// SetAgentDelegator attaches an AgentDelegator to an MCPServer.
func (s *MCPServer) SetAgentDelegator(delegator AgentDelegator) {
	s.delegator = delegator
}

// SetOutboundMessenger attaches a guarded Feishu outbound messenger to an MCPServer.
func (s *MCPServer) SetOutboundMessenger(messenger OutboundMessenger) {
	s.outbound = messenger
}

func canonicalRPCID(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err == nil {
		if norm, mErr := json.Marshal(v); mErr == nil {
			return string(norm)
		}
	}
	return trimmed
}

func (s *MCPServer) ServeStdio(ctx context.Context, r io.Reader, w io.Writer) error {
	serveCtx, serveCancel := context.WithCancel(ctx)
	defer serveCancel()

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(w)

	type inflightEntry struct {
		seq    uint64
		cancel context.CancelFunc
	}

	var (
		writeMu    sync.Mutex
		writeErrMu sync.Mutex
		writeErr   error
		inflightMu sync.Mutex
		inflight   = make(map[string]inflightEntry)
		reqSeq     uint64
		wg         sync.WaitGroup
		sem        = make(chan struct{}, stdioMaxConcurrency)
		admitSem   = make(chan struct{}, stdioMaxConcurrency+stdioMaxPending)
	)

	getWriteErr := func() error {
		writeErrMu.Lock()
		defer writeErrMu.Unlock()
		return writeErr
	}

	writeResp := func(resp rpcResponse) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if err := enc.Encode(resp); err != nil {
			writeErrMu.Lock()
			if writeErr == nil {
				writeErr = err
			}
			writeErrMu.Unlock()
			serveCancel()
			return err
		}
		return nil
	}

	for sc.Scan() {
		if serveCtx.Err() != nil {
			break
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		raw := []byte(line)
		var req rpcRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			if err := writeResp(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}}); err != nil {
				break
			}
			continue
		}

		if req.Method == "notifications/cancelled" {
			var p struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			if json.Unmarshal(req.Params, &p) == nil {
				if key := canonicalRPCID(p.RequestID); key != "" {
					inflightMu.Lock()
					ent, ok := inflight[key]
					inflightMu.Unlock()
					if ok && ent.cancel != nil {
						ent.cancel()
					}
				}
			}
			continue
		}

		if strings.HasPrefix(req.Method, "notifications/") {
			continue
		}

		// Keep initialize strictly synchronous before concurrent tool dispatch.
		if req.Method == "initialize" {
			resp, send := s.HandleRaw(serveCtx, raw)
			if send {
				if err := writeResp(resp); err != nil {
					break
				}
			}
			continue
		}

		// Bound total admitted in-flight + pending requests without blocking the reader loop
		// so notifications/cancelled is always processed promptly even under saturation.
		select {
		case admitSem <- struct{}{}:
		default:
			if err := writeResp(rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32000, Message: "server busy: too many concurrent requests"},
			}); err != nil {
				break
			}
			continue
		}

		reqCtx, reqCancel := context.WithCancel(serveCtx)
		key := canonicalRPCID(req.ID)
		reqSeq++
		seq := reqSeq
		if key != "" {
			inflightMu.Lock()
			inflight[key] = inflightEntry{seq: seq, cancel: reqCancel}
			inflightMu.Unlock()
		}

		wg.Add(1)
		go func(payload []byte, idKey string, mySeq uint64, rCtx context.Context, rCancel context.CancelFunc) {
			defer func() { <-admitSem }()
			defer wg.Done()
			defer func() {
				rCancel()
				if idKey != "" {
					inflightMu.Lock()
					if cur, ok := inflight[idKey]; ok && cur.seq == mySeq {
						delete(inflight, idKey)
					}
					inflightMu.Unlock()
				}
			}()

			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-rCtx.Done():
				return
			}
			if rCtx.Err() != nil {
				return
			}
			resp, send := s.HandleRaw(rCtx, payload)
			if send && rCtx.Err() == nil {
				_ = writeResp(resp)
			}
		}(raw, key, seq, reqCtx, reqCancel)
	}

	doneCh := make(chan struct{})
	go func() {
		wg.Wait()
		close(doneCh)
	}()

	scanErr := sc.Err()
	if scanErr != nil || ctx.Err() != nil || getWriteErr() != nil {
		serveCancel()
		<-doneCh
	} else {
		// On clean EOF, allow briefly in-flight fast requests (e.g. piped batch input) to finish,
		// then unconditionally cancel all remaining blocking requests and drain wg.
		timer := time.NewTimer(stdioEOFDrainGrace)
		select {
		case <-doneCh:
			timer.Stop()
		case <-timer.C:
			serveCancel()
			<-doneCh
		}
	}

	if err := getWriteErr(); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return scanErr
}

func (s *MCPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024))
	if err != nil {
		http.Error(w, "read body failed", http.StatusBadRequest)
		return
	}
	reqCtx := r.Context()
	if !s.workerMode {
		if hdrZone := strings.TrimSpace(r.Header.Get("X-Axon-Session-Zone")); hdrZone != "" {
			reqCtx = WithSessionZone(reqCtx, hdrZone)
		}
	}
	resp, send := s.HandleRaw(reqCtx, raw)
	if !send {
		// MCP Streamable HTTP (2025-03-26) expects 202 Accepted for JSON-RPC notifications.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *MCPServer) HandleRaw(ctx context.Context, raw []byte) (rpcResponse, bool) {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}}, true
	}
	if strings.HasPrefix(req.Method, "notifications/") {
		return rpcResponse{}, false
	}

	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "axon-onecontext",
					"version": "0.1.0",
				},
			},
		}, true

	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": s.toolDefs()},
		}, true

	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params"}}, true
		}
		text, err := s.callTool(ctx, params.Name, params.Arguments)
		if err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]string{{"type": "text", "text": err.Error()}},
				},
			}, true
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]string{{"type": "text", "text": text}},
			},
		}, true

	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}, true
	}
}

func (s *MCPServer) toolDefs() []mcpToolDef {
	defs := make([]mcpToolDef, 0, 8)
	if s.workerMode || s.delegator != nil {
		defs = append(defs,
			mcpToolDef{
				Name:        "axon_invoke_agent",
				Description: "Spawn a managed Axon child agent session (e.g. claude, codex, pi, gemini, agy, deepseek, or an Agent preset) so the user can observe live steps, expand progress cards, and jump into the child session. Defaults to async (wait=false); set wait=true to synchronously wait for completion (automatically unblocks on deferred/retry_wait, upgrade drain, timeout, or parent /stop). Always binds to your current authenticated parent session.",
				InputSchema: map[string]any{
					"type":     "object",
					"required": []string{"task"},
					"properties": map[string]any{
						"worker":      map[string]any{"type": "string", "description": "Target engine name (e.g. claude, codex, pi, gemini, agy, deepseek)"},
						"model":       map[string]any{"type": "string", "description": "Optional target model override"},
						"thinking":    map[string]any{"type": "string", "description": "Optional thinking/effort level (low, medium, high)"},
						"preset":      map[string]any{"type": "string", "description": "Optional Axon AgentPreset ID (e.g. mr-reviewer, incident-triage, architect)"},
						"workdir":     map[string]any{"type": "string", "description": "Optional working directory override"},
						"task":        map[string]any{"type": "string", "description": "Clear, self-contained task description for the child agent"},
						"request_id":  map[string]any{"type": "string", "description": "Optional idempotency key to prevent duplicate spawns on retry"},
						"wait":        map[string]any{"type": "boolean", "description": "Whether to wait synchronously for child completion (default false)"},
						"timeout_sec": map[string]any{"type": "integer", "description": "Optional sync wait timeout in seconds when wait=true (default 600, max 1800)"},
					},
				},
			},
			mcpToolDef{
				Name:        "axon_agent_status",
				Description: "Check real-time status, recent execution steps, duration, and final summary of a direct child agent session spawned via axon_invoke_agent.",
				InputSchema: map[string]any{
					"type":     "object",
					"required": []string{"child_session_id"},
					"properties": map[string]any{
						"child_session_id": map[string]any{"type": "string", "description": "Child session ID returned by axon_invoke_agent"},
					},
				},
			},
			mcpToolDef{
				Name:        "axon_agent_send",
				Description: "Send a follow-up message to an existing direct child agent session. Generates a brand-new run_id, blocks slash control commands (/switch, /stop, etc.), and optionally waits synchronously for the follow-up turn to finish.",
				InputSchema: map[string]any{
					"type":     "object",
					"required": []string{"child_session_id", "message"},
					"properties": map[string]any{
						"child_session_id": map[string]any{"type": "string", "description": "Direct child session ID returned by axon_invoke_agent"},
						"message":          map[string]any{"type": "string", "description": "Follow-up prompt text for the child agent (slash commands are prohibited)"},
						"wait":             map[string]any{"type": "boolean", "description": "Whether to wait synchronously for this follow-up turn to finish (default false)"},
						"timeout_sec":      map[string]any{"type": "integer", "description": "Optional sync wait timeout in seconds when wait=true (default 600, max 1800)"},
					},
				},
			},
			mcpToolDef{
				Name:        "axon_agent_cancel",
				Description: "Cancel a pending, deferred, retry_wait, or running direct child agent session without overwriting already completed/failed results.",
				InputSchema: map[string]any{
					"type":     "object",
					"required": []string{"child_session_id"},
					"properties": map[string]any{
						"child_session_id": map[string]any{"type": "string", "description": "Direct child session ID returned by axon_invoke_agent"},
					},
				},
			},
		)
	}

	defs = append(defs,
		mcpToolDef{
			Name:        "memory_index",
			Description: "List a lightweight JIT index of OneContext semantic memory notes (topic, scope, kind, pinned, one-line summary) without loading full bodies. Automatically scoped to current session zone and excludes operational system notes by default.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"limit":          map[string]any{"type": "integer", "description": "Max index entries (default 30)"},
					"include_system": map[string]any{"type": "boolean", "description": "Include project/handover operational notes (default false)"},
				},
			},
		},
		mcpToolDef{
			Name:        "memory_get",
			Description: "Read the full Markdown body and metadata of a single OneContext memory topic by slug (Progressive Disclosure pair for memory_index). Automatically scoped to current session zone.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"topic"},
				"properties": map[string]any{
					"topic": map[string]any{"type": "string", "description": "Topic slug returned by memory_index or memory_search"},
				},
			},
		},
		mcpToolDef{
			Name:        "memory_search",
			Description: "Search OneContext Markdown memory vault across projects, preferences, and troubleshooting notes (automatically scoped to current session zone).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "FTS5 search query (empty lists recent notes)"},
					"limit": map[string]any{"type": "integer", "description": "Max results (default 10)"},
				},
			},
		},
		mcpToolDef{
			Name:        "memory_upsert",
			Description: "Save or update a durable Markdown memory note in Axon OneContext vault so Agents share it. Prefer updating existing topic-based living documents over creating per-version changelogs.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"topic", "content"},
				"properties": map[string]any{
					"topic":          map[string]any{"type": "string", "description": "Short reusable topic slug (e.g. devbox-setup, axon-runtime-pitfalls)"},
					"content":        map[string]any{"type": "string", "description": "Concise structured Markdown content"},
					"scope":          map[string]any{"type": "string", "enum": []string{ScopeGeneral, ScopeCorp}, "description": "Visibility scope: corp (enterprise-only) or general (shared, default)"},
					"kind":           map[string]any{"type": "string", "enum": []string{KindRule, KindDecision, KindPitfall, KindPreference, KindNote}, "description": "Note kind (default note)"},
					"pinned":         map[string]any{"type": "boolean", "description": "Pin note to protect from automatic archival/consolidation"},
					"expires_at":     map[string]any{"type": "string", "description": "Optional TTL date (YYYY-MM-DD or RFC3339) for temporary operational facts"},
					"source_session": map[string]any{"type": "string", "description": "Optional originating session ID"},
				},
			},
		},
	)
	if !s.workerMode {
		defs = append(defs, mcpToolDef{
			Name:        "memory_archive",
			Description: "Reversibly archive an obsolete or superseded memory note into .archive/ so it no longer pollutes active search or JIT index.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"topic"},
				"properties": map[string]any{
					"topic":         map[string]any{"type": "string", "description": "Topic slug to archive"},
					"reason":        map[string]any{"type": "string", "description": "Short rationale for archiving"},
					"superseded_by": map[string]any{"type": "string", "description": "Optional replacement topic slug"},
				},
			},
		})
	}
	defs = append(defs, mcpToolDef{
		Name:        "session_recall",
		Description: "Search past Axon sessions and imported external CLI history (Claude Code, Codex, Pi, Gemini, Antigravity, DeepSeek Harness) by keyword.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"query"},
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "Keywords to search across historical agent sessions"},
				"limit": map[string]any{"type": "integer", "description": "Max hits (default 10)"},
			},
		},
	}, mcpToolDef{
		Name:        "axon_recall",
		Description: "Fast unified local recall across OneMemory knowledge/concepts/workflows (section chunks), Project repo maps, and verified TurnOutcomes. Automatically enforces zone and group audience boundaries.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"query"},
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "Concept, workflow, task ID, MR number, repo, or keyword to recall"},
				"scope": map[string]any{"type": "string", "enum": []string{"auto", "knowledge", "project", "history"}, "description": "Recall scope (default auto)"},
				"limit": map[string]any{"type": "integer", "description": "Max hits per category (default 6)"},
			},
		},
	})
	if s.outbound != nil {
		defs = append(defs,
			mcpToolDef{
				Name:        "axon_feishu_chats",
				Description: "Search visible Feishu chats (read-only) with chat_id, name, workspace, allowlist, and blacklist annotations. Always look up exact chat_id before sending.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"query": map[string]any{"type": "string", "description": "Optional keyword to filter chats by name"},
					},
				},
			},
			mcpToolDef{
				Name:        "axon_feishu_send",
				Description: "Send or reply to a Feishu message through Axon's guarded Outbound Gateway. Supports text, markdown (post with real @mentions), and interactive cards (bot identity only). Non-whitelisted targets trigger an owner confirmation card in Feishu; delegated/read-only background sessions are strictly blocked.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"identity":        map[string]any{"type": "string", "enum": []string{"bot"}, "description": "Sender identity: bot (default)"},
						"target_type":     map[string]any{"type": "string", "enum": []string{"chat_id", "open_id"}, "description": "Target ID type (inferred automatically from oc_ / ou_ prefix if omitted)"},
						"target_id":       map[string]any{"type": "string", "description": "Target Feishu chat_id (oc_...) or open_id (ou_...)"},
						"reply_to":        map[string]any{"type": "string", "description": "Optional Feishu message_id (om_...) to reply to"},
						"reply_in_thread": map[string]any{"type": "boolean", "description": "When replying, reply inside the message thread"},
						"format":          map[string]any{"type": "string", "enum": []string{"text", "markdown", "card"}, "description": "Message format: text, markdown (Feishu post), or card (interactive 2.0, bot only)"},
						"title":           map[string]any{"type": "string", "description": "Optional title for markdown post messages"},
						"text":            map[string]any{"type": "string", "description": "Message body for text or markdown formats"},
						"card":            map[string]any{"type": "object", "description": "Feishu Card JSON 2.0 object when format=card"},
						"mentions": map[string]any{
							"type":        "array",
							"description": "Explicit @mentions (open_id ou_... or union_id on_...; @all is prohibited)",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"open_id":  map[string]any{"type": "string"},
									"union_id": map[string]any{"type": "string"},
									"name":     map[string]any{"type": "string"},
								},
							},
						},
						"idempotency_key": map[string]any{"type": "string", "description": "Optional idempotency key (1h deduplication window)"},
						"dry_run":         map[string]any{"type": "boolean", "description": "Preview target resolution and policy decision without sending"},
						"reason":          map[string]any{"type": "string", "description": "Short reason shown on the owner approval card"},
					},
				},
			},
			mcpToolDef{
				Name:        "axon_feishu_send_status",
				Description: "Check the current approval and delivery receipt status of a pending outbound Feishu message by approval_id.",
				InputSchema: map[string]any{
					"type":     "object",
					"required": []string{"approval_id"},
					"properties": map[string]any{
						"approval_id": map[string]any{"type": "string", "description": "Approval ID returned by axon_feishu_send when status=pending_approval"},
					},
				},
			},
		)
	}
	return defs
}

func (s *MCPServer) callTool(ctx context.Context, name string, args map[string]any) (string, error) {
	getString := func(k string) string {
		if v, ok := args[k]; ok && v != nil {
			return fmt.Sprintf("%v", v)
		}
		return ""
	}
	getBool := func(k string) bool {
		if v, ok := args[k]; ok && v != nil {
			if b, ok := v.(bool); ok {
				return b
			}
			return strings.EqualFold(fmt.Sprintf("%v", v), "true")
		}
		return false
	}
	getInt := func(k string, def int) int {
		if v, ok := args[k]; ok {
			switch n := v.(type) {
			case float64:
				return int(n)
			case int:
				return n
			}
		}
		return def
	}

	workerCtx, hasWorkerCtx := WorkerContextFromContext(ctx)
	var (
		isPersonalZone bool
		allowedScopes  []string
	)
	if s.workerMode || hasWorkerCtx {
		// In Worker MCP mode, strictly derive memory visibility from server-verified
		// WorkerSessionContext (TrustTier + Zone). Personal/general or untrusted tiers
		// are strictly locked to [ScopeGeneral] so corp notes can never leak.
		tier := strings.ToLower(strings.TrimSpace(workerCtx.TrustTier))
		zone := strings.ToLower(strings.TrimSpace(workerCtx.Zone))
		if tier == "personal" || zone == "personal" || zone == ScopeGeneral {
			isPersonalZone = true
			allowedScopes = []string{ScopeGeneral}
		} else if tier == ScopeCorp || zone == ScopeCorp {
			isPersonalZone = false
			allowedScopes = []string{ScopeCorp, ScopeGeneral}
		} else {
			isPersonalZone = true
			allowedScopes = []string{ScopeGeneral}
		}
	} else {
		sessionZone := effectiveSessionZone(ctx)
		zLower := strings.ToLower(strings.TrimSpace(sessionZone))
		isPersonalZone = zLower == "personal" || zLower == ScopeGeneral
		allowedScopes = AllowedScopesForZone(sessionZone)
	}

	switch name {
	case "axon_invoke_agent":
		if s.delegator == nil {
			return "", fmt.Errorf("agent delegation is not enabled on this MCP server")
		}
		if !hasWorkerCtx {
			return "", fmt.Errorf("axon_invoke_agent requires a verified worker session context")
		}
		if !workerCtx.HasScope("agent:invoke") {
			return "", fmt.Errorf("worker grant does not permit agent:invoke")
		}
		task := strings.TrimSpace(getString("task"))
		if task == "" {
			return "", fmt.Errorf("task is required")
		}
		// Security: explicitly ignore any caller-supplied parent_session_id; server-bound workerCtx.SessionID is always authoritative.
		res, err := s.delegator.InvokeAgent(ctx, workerCtx, core.InvokeAgentReq{
			Worker:        strings.TrimSpace(getString("worker")),
			Model:         strings.TrimSpace(getString("model")),
			ThinkingLevel: strings.TrimSpace(getString("thinking")),
			Preset:        strings.TrimSpace(getString("preset")),
			Workdir:       strings.TrimSpace(getString("workdir")),
			Task:          task,
			RequestID:     strings.TrimSpace(getString("request_id")),
			Wait:          getBool("wait"),
			TimeoutSec:    getInt("timeout_sec", 0),
		})
		if err != nil {
			return "", err
		}
		raw, _ := json.MarshalIndent(res, "", "  ")
		return string(raw), nil

	case "axon_agent_status":
		if s.delegator == nil {
			return "", fmt.Errorf("agent delegation is not enabled on this MCP server")
		}
		if !hasWorkerCtx {
			return "", fmt.Errorf("axon_agent_status requires a verified worker session context")
		}
		if !workerCtx.HasScope("agent:read") {
			return "", fmt.Errorf("worker grant does not permit agent:read")
		}
		childSessionID := strings.TrimSpace(getString("child_session_id"))
		if childSessionID == "" {
			return "", fmt.Errorf("child_session_id is required")
		}
		res, err := s.delegator.GetAgentStatus(ctx, workerCtx, childSessionID)
		if err != nil {
			return "", err
		}
		raw, _ := json.MarshalIndent(res, "", "  ")
		return string(raw), nil

	case "axon_agent_send":
		if s.delegator == nil {
			return "", fmt.Errorf("agent delegation is not enabled on this MCP server")
		}
		if !hasWorkerCtx {
			return "", fmt.Errorf("axon_agent_send requires a verified worker session context")
		}
		if !workerCtx.HasScope("agent:invoke") {
			return "", fmt.Errorf("worker grant does not permit agent:invoke")
		}
		childSessionID := strings.TrimSpace(getString("child_session_id"))
		if childSessionID == "" {
			return "", fmt.Errorf("child_session_id is required")
		}
		message := strings.TrimSpace(getString("message"))
		if message == "" {
			return "", fmt.Errorf("message is required")
		}
		res, err := s.delegator.SendAgentMessage(ctx, workerCtx, core.SendAgentReq{
			ChildSessionID: childSessionID,
			Message:        message,
			Wait:           getBool("wait"),
			TimeoutSec:     getInt("timeout_sec", 0),
		})
		if err != nil {
			return "", err
		}
		raw, _ := json.MarshalIndent(res, "", "  ")
		return string(raw), nil

	case "axon_agent_cancel":
		if s.delegator == nil {
			return "", fmt.Errorf("agent delegation is not enabled on this MCP server")
		}
		if !hasWorkerCtx {
			return "", fmt.Errorf("axon_agent_cancel requires a verified worker session context")
		}
		if !workerCtx.HasScope("agent:invoke") {
			return "", fmt.Errorf("worker grant does not permit agent:invoke")
		}
		childSessionID := strings.TrimSpace(getString("child_session_id"))
		if childSessionID == "" {
			return "", fmt.Errorf("child_session_id is required")
		}
		res, err := s.delegator.CancelAgent(ctx, workerCtx, childSessionID)
		if err != nil {
			return "", err
		}
		raw, _ := json.MarshalIndent(res, "", "  ")
		return string(raw), nil

	case "axon_feishu_chats":
		if s.outbound == nil {
			return "", fmt.Errorf("feishu outbound messaging is not enabled on this MCP server")
		}
		chats, identity, err := s.outbound.ListOutboundChats(ctx, strings.TrimSpace(getString("query")))
		if err != nil {
			return "", err
		}
		raw, _ := json.MarshalIndent(map[string]any{
			"identity": identity,
			"chats":    chats,
		}, "", "  ")
		return string(raw), nil

	case "axon_feishu_send":
		if s.outbound == nil {
			return "", fmt.Errorf("feishu outbound messaging is not enabled on this MCP server")
		}
		if s.workerMode && !hasWorkerCtx {
			return "", fmt.Errorf("axon_feishu_send requires a verified worker session context on worker-mcp")
		}
		req := core.OutboundSendReq{
			Identity:       core.OutboundIdentity(strings.TrimSpace(getString("identity"))),
			TargetType:     strings.TrimSpace(getString("target_type")),
			TargetID:       strings.TrimSpace(getString("target_id")),
			ReplyToMsgID:   strings.TrimSpace(getString("reply_to")),
			ReplyInThread:  getBool("reply_in_thread"),
			Format:         core.OutboundFormat(strings.TrimSpace(getString("format"))),
			Title:          strings.TrimSpace(getString("title")),
			Text:           getString("text"),
			IdempotencyKey: strings.TrimSpace(getString("idempotency_key")),
			DryRun:         getBool("dry_run"),
			Reason:         strings.TrimSpace(getString("reason")),
		}
		if cardRaw, ok := args["card"].(map[string]any); ok {
			req.Card = cardRaw
		}
		if mentionsRaw, ok := args["mentions"].([]any); ok {
			for _, item := range mentionsRaw {
				if m, ok := item.(map[string]any); ok {
					mention := core.OutboundMention{}
					if v, ok := m["open_id"].(string); ok {
						mention.OpenID = strings.TrimSpace(v)
					}
					if v, ok := m["union_id"].(string); ok {
						mention.UnionID = strings.TrimSpace(v)
					}
					if v, ok := m["name"].(string); ok {
						mention.Name = strings.TrimSpace(v)
					}
					req.Mentions = append(req.Mentions, mention)
				}
			}
		}
		caller := core.OutboundCaller{
			Type:           core.OutboundCallerMCP,
			SessionID:      workerCtx.SessionID,
			HasWorkerCtx:   hasWorkerCtx,
			BypassApproval: false, // MCP callers can never bypass approval cards
		}
		res, err := s.outbound.SendOutbound(ctx, caller, req)
		if err != nil {
			return "", err
		}
		raw, _ := json.MarshalIndent(res, "", "  ")
		return string(raw), nil

	case "axon_feishu_send_status":
		if s.outbound == nil {
			return "", fmt.Errorf("feishu outbound messaging is not enabled on this MCP server")
		}
		approvalID := strings.TrimSpace(getString("approval_id"))
		if approvalID == "" {
			return "", fmt.Errorf("approval_id is required")
		}
		apv, err := s.outbound.GetOutboundApproval(ctx, approvalID)
		if err != nil {
			return "", err
		}
		raw, _ := json.MarshalIndent(apv, "", "  ")
		return string(raw), nil

	case "memory_index":
		if hasWorkerCtx && !workerCtx.HasScope("memory:read") {
			return "", fmt.Errorf("worker grant does not permit memory:read")
		}
		entries, err := s.vault.ListIndexFiltered(ctx, allowedScopes, getBool("include_system"))
		if err != nil {
			return "", err
		}
		limit := getInt("limit", 30)
		if limit > 0 && len(entries) > limit {
			entries = entries[:limit]
		}
		raw, _ := json.MarshalIndent(entries, "", "  ")
		return string(raw), nil

	case "memory_get":
		if hasWorkerCtx && !workerCtx.HasScope("memory:read") {
			return "", fmt.Errorf("worker grant does not permit memory:read")
		}
		topic := strings.TrimSpace(getString("topic"))
		if topic == "" {
			return "", fmt.Errorf("topic is required")
		}
		note, ok, err := s.vault.Get(ctx, topic)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", fmt.Errorf("memory topic %q not found", topic)
		}
		if isPersonalZone && NormalizeScope(note.Meta.Scope) == ScopeCorp {
			return "", fmt.Errorf("personal zone cannot read corp-scoped memory topic %q", topic)
		}
		raw, _ := json.MarshalIndent(note, "", "  ")
		return string(raw), nil

	case "memory_search":
		if hasWorkerCtx && !workerCtx.HasScope("memory:read") {
			return "", fmt.Errorf("worker grant does not permit memory:read")
		}
		hits, err := s.vault.SearchScoped(ctx, getString("query"), getInt("limit", 10), allowedScopes)
		if err != nil {
			return "", err
		}
		raw, _ := json.MarshalIndent(hits, "", "  ")
		return string(raw), nil

	case "memory_upsert":
		if hasWorkerCtx && !workerCtx.HasScope("memory:write") {
			return "", fmt.Errorf("worker grant does not permit memory:write")
		}
		topic := getString("topic")
		content := getString("content")
		scope := strings.TrimSpace(getString("scope"))
		kind := strings.TrimSpace(getString("kind"))
		pinned := getBool("pinned")
		expiresAt := strings.TrimSpace(getString("expires_at"))
		sourceSession := strings.TrimSpace(getString("source_session"))
		if strings.ContainsAny(expiresAt, "\r\n") || strings.ContainsAny(sourceSession, "\r\n") || strings.ContainsAny(scope, "\r\n") || strings.ContainsAny(kind, "\r\n") {
			return "", fmt.Errorf("frontmatter metadata fields must be single-line strings")
		}
		if hasWorkerCtx {
			// Bind worker provenance exclusively to the server-verified session ID.
			sourceSession = workerCtx.SessionID
		}

		if isPersonalZone {
			contentMeta, _ := ParseFrontmatter(content)
			if strings.EqualFold(scope, ScopeCorp) || contentMeta.Scope == ScopeCorp {
				return "", fmt.Errorf("personal zone cannot write corp-scoped memory")
			}
			existingMeta, exists, metaErr := s.vault.GetTopicMeta(ctx, topic)
			if metaErr != nil {
				return "", metaErr
			}
			if exists && existingMeta.Scope == ScopeCorp {
				return "", fmt.Errorf("personal zone cannot overwrite corp-scoped memory topic %q", topic)
			}
		}

		var (
			path string
			err  error
		)
		if scope != "" || kind != "" || sourceSession != "" || pinned || expiresAt != "" {
			path, err = s.vault.UpsertWithMeta(ctx, topic, content, NoteMeta{
				Scope:         scope,
				Kind:          kind,
				Pinned:        pinned,
				ExpiresAt:     expiresAt,
				SourceSession: sourceSession,
			})
		} else {
			path, err = s.vault.Upsert(ctx, topic, content)
		}
		if err != nil {
			return "", err
		}
		if s.store != nil {
			if saved, ok, gErr := s.vault.Get(ctx, topic); gErr == nil && ok {
				sections := SplitMarkdownSections(saved.Topic, saved.Content, saved.Meta)
				chunks := make([]core.KnowledgeChunk, 0, len(sections))
				for _, sec := range sections {
					aud := sec.Meta.Audience
					if aud == "" {
						aud = core.WorldAudiencePrivate
					}
					chunks = append(chunks, core.KnowledgeChunk{
						SourceKind:   "memory",
						SourceKey:    saved.Topic,
						SectionTitle: sec.SectionTitle,
						Scope:        NormalizeScope(sec.Meta.Scope),
						Audience:     aud,
						Aliases:      sec.Meta.Aliases,
						Body:         sec.Body,
						ContentHash:  sec.ContentHash,
						UpdatedAt:    saved.UpdatedAt,
					})
				}
				_ = s.store.ReplaceKnowledgeChunks(ctx, "memory", saved.Topic, chunks)
			}
		}
		return fmt.Sprintf("Saved memory topic %q -> %s", topic, path), nil

	case "memory_archive":
		if s.workerMode {
			return "", fmt.Errorf("memory_archive is not permitted in worker MCP mode")
		}
		topic := strings.TrimSpace(getString("topic"))
		if topic == "" {
			return "", fmt.Errorf("topic is required")
		}
		existingMeta, exists, metaErr := s.vault.GetTopicMeta(ctx, topic)
		if metaErr != nil {
			return "", metaErr
		}
		if !exists {
			return "", fmt.Errorf("memory topic %q not found", topic)
		}
		if isPersonalZone && NormalizeScope(existingMeta.Scope) == ScopeCorp {
			return "", fmt.Errorf("personal zone cannot archive corp-scoped memory topic %q", topic)
		}
		if existingMeta.Pinned {
			return "", fmt.Errorf("memory topic %q is pinned and cannot be archived automatically", topic)
		}
		if err := s.vault.Archive(ctx, topic, getString("reason"), getString("superseded_by")); err != nil {
			return "", err
		}
		if s.store != nil {
			_ = s.store.ReplaceKnowledgeChunks(ctx, "memory", SanitizeTopic(topic), nil)
		}
		return fmt.Sprintf("Archived memory topic %q", topic), nil

	case "session_recall":
		if hasWorkerCtx && !workerCtx.HasScope("memory:read") {
			return "", fmt.Errorf("worker grant does not permit memory:read")
		}
		query := strings.TrimSpace(getString("query"))
		if query == "" {
			return "", fmt.Errorf("query is required")
		}
		limit := getInt("limit", 10)
		if limit <= 0 {
			limit = 10
		}
		fetchLimit := limit
		if isPersonalZone {
			fetchLimit = limit * 5
			if fetchLimit < 50 {
				fetchLimit = 50
			}
			if fetchLimit > 200 {
				fetchLimit = 200
			}
		}

		// Resolve caller audience strictly from server-persisted session metadata and
		// feishu_session_bindings.public_mode so shared groups can NEVER recall private data.
		callerIsPublicGroup := false
		callerChatID := ""
		if hasWorkerCtx {
			isPub, cid, cErr := s.store.ResolveSessionPublicGroup(ctx, workerCtx.SessionID)
			if cErr != nil {
				raw, _ := json.MarshalIndent([]store.SummaryHit{}, "", "  ")
				return string(raw), nil
			}
			callerIsPublicGroup = isPub
			callerChatID = cid
			if callerIsPublicGroup && callerChatID == "" {
				raw, _ := json.MarshalIndent([]store.SummaryHit{}, "", "  ")
				return string(raw), nil
			}
		}

		// Prioritize deterministic TurnOutcomes (which preserve task IDs, DecisionCard summaries,
		// and delegation deliverables) before falling back to legacy session_summaries.
		outcomeZone := ""
		if isPersonalZone {
			outcomeZone = "personal"
		}
		outcomeAud := ""
		if callerIsPublicGroup {
			outcomeAud = core.WorldAudiencePublicGroup
		}
		seenSess := make(map[string]bool)
		merged := make([]store.SummaryHit, 0, limit)
		if outHits, oErr := s.store.SearchTurnOutcomesScoped(ctx, query, outcomeZone, outcomeAud, callerChatID, fetchLimit); oErr == nil {
			for _, o := range outHits {
				if isPersonalZone && !strings.EqualFold(strings.TrimSpace(o.Zone), "personal") {
					continue
				}
				if callerIsPublicGroup && (o.Audience != core.WorldAudiencePublicGroup || strings.TrimSpace(o.SourceChatID) != callerChatID) {
					continue
				}
				if seenSess[o.SessionID] {
					continue
				}
				// Skip deleted sessions (never surface orphaned outcomes).
				sess, sErr := s.store.GetSession(ctx, o.SessionID)
				if sErr != nil {
					continue
				}
				seenSess[o.SessionID] = true
				title := o.SessionID
				if strings.TrimSpace(sess.Title) != "" {
					title = sess.Title
				}
				body := strings.TrimSpace(o.Deliverable)
				if len(o.Entities) > 0 {
					body = "[" + strings.Join(o.Entities, ", ") + "] " + body
				}
				if body == "" {
					body = o.UserIntent
				}
				merged = append(merged, store.SummaryHit{
					SessionID: o.SessionID,
					Title:     title,
					Summary:   body,
					Workdir:   sess.RepoPath,
					Zone:      o.Zone,
				})
				if len(merged) >= limit {
					break
				}
			}
		}

		if len(merged) < limit {
			hits, err := s.store.SearchSummaries(ctx, query, fetchLimit)
			if err != nil && len(merged) == 0 {
				return "", err
			}
			for _, h := range hits {
				if seenSess[h.SessionID] {
					continue
				}
				if isPersonalZone {
					zone := strings.ToLower(strings.TrimSpace(summaryHitZone(ctx, s.store, h)))
					// Fail closed for personal workers: never expose corp or unknown-zone summaries.
					if zone == "" || zone == ScopeCorp {
						continue
					}
				}
				if callerIsPublicGroup {
					hSess, hErr := s.store.GetSession(ctx, h.SessionID)
					if hErr != nil || hSess.FeishuBinding == nil || strings.TrimSpace(hSess.FeishuBinding.ChatID) != callerChatID {
						continue
					}
				}
				seenSess[h.SessionID] = true
				merged = append(merged, h)
				if len(merged) >= limit {
					break
				}
			}
		}
		raw, _ := json.MarshalIndent(merged, "", "  ")
		return string(raw), nil

	case "axon_recall":
		if hasWorkerCtx && !workerCtx.HasScope("memory:read") {
			return "", fmt.Errorf("worker grant does not permit memory:read")
		}
		query := strings.TrimSpace(getString("query"))
		if query == "" {
			return "", fmt.Errorf("query is required")
		}
		scopeMode := strings.ToLower(strings.TrimSpace(getString("scope")))
		if scopeMode == "" {
			scopeMode = "auto"
		}
		limit := getInt("limit", 6)
		if limit <= 0 || limit > 20 {
			limit = 6
		}
		callerAud := core.WorldAudiencePrivate
		callerChatID := ""
		if hasWorkerCtx {
			isPub, cid, cErr := s.store.ResolveSessionPublicGroup(ctx, workerCtx.SessionID)
			if cErr != nil {
				return `{"knowledge":[],"projects":[],"history":[]}`, nil
			}
			callerChatID = cid
			if isPub {
				callerAud = "group"
				if callerChatID == "" {
					return `{"knowledge":[],"projects":[],"history":[]}`, nil
				}
			}
		}
		allowedScopeSet := make(map[string]bool, len(allowedScopes))
		for _, sc := range allowedScopes {
			allowedScopeSet[sc] = true
		}
		respObj := map[string]any{
			"knowledge": []map[string]any{},
			"projects":  []map[string]any{},
			"history":   []map[string]any{},
		}
		if scopeMode == "auto" || scopeMode == "knowledge" || scopeMode == "project" {
			if chunks, cErr := s.store.SearchKnowledgeChunksFTS(ctx, query, allowedScopes, callerAud, limit*2); cErr == nil {
				var kn, pr []map[string]any
				for _, ch := range chunks {
					if ch.SourceKind == "memory" {
						// Live-verify active note status and current scope/audience before returning.
						live, ok, lErr := s.vault.Get(ctx, ch.SourceKey)
						if lErr != nil || !ok || !allowedScopeSet[NormalizeScope(live.Meta.Scope)] {
							continue
						}
						if callerAud == "group" && !strings.EqualFold(strings.TrimSpace(live.Meta.Audience), "group") {
							continue
						}
					}
					entry := map[string]any{
						"key":           ch.SourceKey,
						"section_title": ch.SectionTitle,
						"scope":         ch.Scope,
						"aliases":       ch.Aliases,
						"snippet":       ch.Body,
					}
					if ch.SourceKind == "project" && (scopeMode == "auto" || scopeMode == "project") && len(pr) < limit {
						if _, pErr := s.store.GetProject(ctx, ch.SourceKey); pErr != nil {
							continue
						}
						pr = append(pr, entry)
					} else if ch.SourceKind == "memory" && (scopeMode == "auto" || scopeMode == "knowledge") && len(kn) < limit {
						entry["full_pointer"] = fmt.Sprintf("memory_get(topic=%s)", ch.SourceKey)
						kn = append(kn, entry)
					}
				}
				if kn != nil {
					respObj["knowledge"] = kn
				}
				if pr != nil {
					respObj["projects"] = pr
				}
			}
		}
		if scopeMode == "auto" || scopeMode == "history" {
			outZone := ""
			if isPersonalZone {
				outZone = "personal"
			}
			outAud := ""
			if callerAud == "group" {
				outAud = core.WorldAudiencePublicGroup
			}
			if outs, oErr := s.store.SearchTurnOutcomesScoped(ctx, query, outZone, outAud, callerChatID, limit); oErr == nil {
				var hist []map[string]any
				for _, o := range outs {
					if _, sErr := s.store.GetSession(ctx, o.SessionID); sErr != nil {
						continue
					}
					hist = append(hist, map[string]any{
						"session_id":  o.SessionID,
						"entities":    o.Entities,
						"user_intent": o.UserIntent,
						"deliverable": o.Deliverable,
						"created_at":  o.CreatedAt.Format(time.RFC3339),
					})
				}
				if hist != nil {
					respObj["history"] = hist
				}
			}
		}
		raw, _ := json.MarshalIndent(respObj, "", "  ")
		return string(raw), nil

	default:
		return "", fmt.Errorf("unknown tool: %s", name)
	}
}

func summaryHitZone(ctx context.Context, st *store.Store, hit store.SummaryHit) string {
	rv := reflect.ValueOf(hit)
	if f := rv.FieldByName("Zone"); f.IsValid() && f.Kind() == reflect.String {
		if z := strings.TrimSpace(f.String()); z != "" {
			return z
		}
	}
	if st == nil || strings.TrimSpace(hit.SessionID) == "" {
		return ""
	}
	if sess, err := st.GetSession(ctx, hit.SessionID); err == nil && strings.TrimSpace(sess.Zone) != "" {
		return strings.TrimSpace(sess.Zone)
	}
	if strings.HasPrefix(hit.SessionID, "ext:") {
		extKey := strings.TrimPrefix(hit.SessionID, "ext:")
		extID := ""
		if idx := strings.IndexByte(extKey, ':'); idx >= 0 {
			extID = extKey[idx+1:]
		}
		if sess, err := st.FindSessionByExternal(ctx, extKey, extID); err == nil && strings.TrimSpace(sess.Zone) != "" {
			return strings.TrimSpace(sess.Zone)
		}
	}
	return ""
}
