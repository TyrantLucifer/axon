package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/TyrantLucifer/axon/internal/backup"
	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/engines"
	"github.com/TyrantLucifer/axon/internal/onecontext"
	"github.com/TyrantLucifer/axon/internal/providers"
	"github.com/TyrantLucifer/axon/internal/scheduler"
	"github.com/TyrantLucifer/axon/internal/surface"
	"github.com/TyrantLucifer/axon/internal/upgrade"
	"github.com/TyrantLucifer/axon/internal/usage"
)

type Server struct {
	bus            *core.EventBus
	ctrl           surface.SessionController
	feishuAdmin    FeishuAdmin
	feishuOutbound FeishuOutboundService
	cmdReg         *command.Registry
	customCmds     CustomCommandStore
	ext            *onecontext.ExtensionManager
	engines        *engines.Manager
	providers      *providers.Manager
	usage          *usage.Service
	scheduler      *scheduler.Service
	upgrader       *upgrade.Manager
	backup         *backup.Service
	terms          *terminalHub
}

// Optional controller capability interfaces progressively implemented by *engine.Manager.
// Keeping these named interfaces consolidated here avoids scattered inline type assertions
// while preserving backward compatibility with lightweight test doubles (e.g. fakeController).

type attachmentController interface {
	SaveSessionAttachment(ctx context.Context, sessionID, filename string, data []byte) (core.Attachment, error)
	SendPromptWithAttachments(ctx context.Context, sessionID, surfaceName, text, mode string, attachments []core.Attachment) (bool, error)
}

type externalSessionQueryController interface {
	ListExternalSessionsFiltered(ctx context.Context, limit, offset int, query, adapter, sourceHost string) (surface.ExternalSessionListResult, error)
}

type eventEditController interface {
	EditSessionEvent(ctx context.Context, sessionID string, seq uint64, mergeSeqs []uint64, newText string) (core.CanonicalEvent, error)
}

type detailedDelegationController interface {
	DelegateSubtaskDetailed(ctx context.Context, parentSessionID, presetID, workerName, model, thinking, nodeID, workdir, routingReason, task string, requestID ...string) (core.DelegationTask, error)
}

type optionDelegationController interface {
	DelegateSubtaskWithOptions(ctx context.Context, parentSessionID, presetID, workerName, nodeID, workdir, task string) (core.DelegationTask, error)
}

type inboxBatchSummarizer interface {
	GetBatchInboxSummarizeStatus() core.BatchSummarizeStatus
	StartBatchSummarizeInbox(ctx context.Context, force bool, limit int) (core.BatchSummarizeStatus, error)
}

type inboxItemSummarizer interface {
	SummarizeInboxItem(ctx context.Context, inboxID string, force bool) (core.InboxItem, error)
}

type inboxBatchDismisser interface {
	DismissInboxBatch(ctx context.Context, ids []string, all bool) (int, error)
}

type sessionOrganizationController interface {
	PatchSession(ctx context.Context, sessionID string, patch core.SessionPatch) (core.Session, error)
	BatchManageSessions(ctx context.Context, action string, sessionIDs []string, category string, projectID string) (int, []string, error)
	StartBatchClassify(ctx context.Context, mode string, force bool, limit int) (core.BatchClassifyStatus, error)
	GetBatchClassifyStatus() core.BatchClassifyStatus
}

type sessionProjectAutoAssignController interface {
	StartBatchClassifyWithOptions(ctx context.Context, opts core.BatchClassifyOptions) (core.BatchClassifyStatus, error)
	UndoLastAutoProjectAssign(ctx context.Context) (int, error)
}

type sessionTagConsolidationController interface {
	UndoLastTagConsolidation(ctx context.Context) (int, error)
}

type sessionForkController interface {
	ForkSession(ctx context.Context, sessionID string, opts core.ForkSessionOptions) (core.Session, error)
}

type sessionListCompactController interface {
	ListSessionsCompact(ctx context.Context, limit int, includeID string) ([]core.Session, int, error)
}

func NewServer(bus *core.EventBus, ctrl surface.SessionController) *Server {
	return &Server{bus: bus, ctrl: ctrl, terms: newTerminalHub()}
}

func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/v1/commands", s.handleCommandsCatalog)
	mux.HandleFunc("/api/v1/commands/execute", s.handleCommandsExecute)
	mux.HandleFunc("/api/v1/commands/explain", s.handleCommandsExplain)
	mux.HandleFunc("/api/v1/commands/custom", s.handleCustomCommands)
	mux.HandleFunc("/api/v1/commands/custom/", s.handleCustomCommandSubroutes)
	mux.HandleFunc("/api/v1/workers", s.handleWorkers)
	mux.HandleFunc("/api/v1/engines", s.handleEngines)
	mux.HandleFunc("/api/v1/engines/", s.handleEngineSubroutes)
	mux.HandleFunc("/api/v1/providers", s.handleProviders)
	mux.HandleFunc("/api/v1/providers/", s.handleProviderSubroutes)
	mux.HandleFunc("/api/v1/usage", s.handleUsage)
	mux.HandleFunc("/api/v1/usage/", s.handleUsageSubroutes)
	mux.HandleFunc("/api/v1/schedules", s.handleSchedules)
	mux.HandleFunc("/api/v1/schedules/", s.handleScheduleSubroutes)
	mux.HandleFunc("/api/v1/projects", s.handleProjects)
	mux.HandleFunc("/api/v1/projects/", s.handleProjectSubroutes)
	mux.HandleFunc("/api/v1/sessions", s.handleSessions)
	mux.HandleFunc("/api/v1/sessions/batch", s.handleSessionsBatch)
	mux.HandleFunc("/api/v1/sessions/classify-batch", s.handleSessionsClassifyBatch)
	mux.HandleFunc("/api/v1/sessions/classify-batch/undo-projects", s.handleSessionsClassifyUndoProjects)
	mux.HandleFunc("/api/v1/sessions/classify-batch/undo-tags", s.handleSessionsClassifyUndoTags)
	mux.HandleFunc("/api/v1/sessions/", s.handleSessionSubroutes)
	mux.HandleFunc("/api/v1/inbox", s.handleInbox)
	mux.HandleFunc("/api/v1/inbox/", s.handleInboxSubroutes)
	mux.HandleFunc("/api/v1/todos", s.handleTodos)
	mux.HandleFunc("/api/v1/todos/config", s.handleTodoConfig)
	mux.HandleFunc("/api/v1/todos/digest/send", s.handleTodoDigestSend)
	mux.HandleFunc("/api/v1/todos/", s.handleTodoSubroutes)
	mux.HandleFunc("/api/v1/external-sessions", s.handleExternalSessions)
	mux.HandleFunc("/api/v1/external-sessions/adopt", s.handleAdoptExternal)
	mux.HandleFunc("/api/v1/external-sessions/adopt-batch", s.handleAdoptExternalBatch)
	mux.HandleFunc("/api/v1/external-sessions/upload", s.handleUploadExternal)
	mux.HandleFunc("/api/v1/external-sessions/manifest", s.handleExternalManifest)
	mux.HandleFunc("/api/v1/external-sessions/index", s.handleIndexExternal)
	mux.HandleFunc("/api/v1/external-sessions/pipeline", s.handleExternalPipelineStatus)
	mux.HandleFunc("/api/v1/external-sessions/sync-all", s.handleExternalSyncAll)
	mux.HandleFunc("/api/v1/memory", s.handleMemory)
	mux.HandleFunc("/api/v1/memory/", s.handleMemorySubroutes)
	mux.HandleFunc("/api/v1/feishu/status", s.handleFeishuStatus)
	mux.HandleFunc("/api/v1/feishu/config", s.handleFeishuConfig)
	mux.HandleFunc("/api/v1/feishu/register/start", s.handleFeishuRegisterStart)
	mux.HandleFunc("/api/v1/feishu/register/status", s.handleFeishuRegisterStatus)
	mux.HandleFunc("/api/v1/feishu/register/cancel", s.handleFeishuRegisterCancel)
	mux.HandleFunc("/api/v1/feishu/test", s.handleFeishuTest)
	mux.HandleFunc("/api/v1/feishu/oauth/start", s.handleFeishuOAuthStart)
	mux.HandleFunc("/api/v1/feishu/oauth/callback", s.handleFeishuOAuthCallback)
	mux.HandleFunc("/api/v1/feishu/oauth/logout", s.handleFeishuOAuthLogout)
	mux.HandleFunc("/api/v1/feishu/chats", s.handleFeishuChats)
	mux.HandleFunc("/api/v1/feishu/watchlist", s.handleFeishuWatchlist)
	mux.HandleFunc("/api/v1/feishu/workspaces", s.handleFeishuWorkspaces)
	mux.HandleFunc("/api/v1/feishu/autodispatch", s.handleFeishuAutoDispatch)
	mux.HandleFunc("/api/v1/feishu/messages/send", s.handleFeishuMessagesSend)
	mux.HandleFunc("/api/v1/feishu/messages/reply", s.handleFeishuMessagesReply)
	mux.HandleFunc("/api/v1/feishu/messages/", s.handleFeishuMessagesSubroutes)
	mux.HandleFunc("/api/v1/feishu/outbound/status", s.handleFeishuOutboundStatus)
	mux.HandleFunc("/api/v1/feishu/outbound/config", s.handleFeishuOutboundConfig)
	mux.HandleFunc("/api/v1/feishu/outbound/approvals", s.handleFeishuOutboundApprovals)
	mux.HandleFunc("/api/v1/feishu/outbound/approvals/", s.handleFeishuOutboundApprovalSubroutes)
	mux.HandleFunc("/api/v1/feishu/outbound/audit", s.handleFeishuOutboundAudit)
	mux.HandleFunc("/api/v1/feishu/outbound/chats", s.handleFeishuOutboundChats)
	mux.HandleFunc("/api/v1/feishu/outbound/user/", s.handleFeishuOutboundUserSubroutes)
	mux.HandleFunc("/api/v1/extensions/skills", s.handleSkills)
	mux.HandleFunc("/api/v1/extensions/skills/", s.handleSkillSubroutes)
	mux.HandleFunc("/api/v1/extensions/mcp", s.handleMCP)
	mux.HandleFunc("/api/v1/extensions/mcp/", s.handleMCPSubroutes)
	mux.HandleFunc("/api/v1/fs/dirs", s.handleFSDirs)
	mux.HandleFunc("/api/v1/search", s.handleSearch)
	mux.HandleFunc("/api/v1/notebook", s.handleNotebook)
	mux.HandleFunc("/api/v1/utility/config", s.handleUtilityConfig)
	mux.HandleFunc("/api/v1/utility/prompts", s.handleUtilityPrompts)
	mux.HandleFunc("/api/v1/utility/summarize-batch", s.handleUtilitySummarizeBatch)
	mux.HandleFunc("/api/v1/dream", s.handleDream)
	mux.HandleFunc("/api/v1/dream/", s.handleDreamSubroutes)
	mux.HandleFunc("/api/v1/watchdog/config", s.handleWatchdogConfig)
	mux.HandleFunc("/api/v1/agents", s.handleAgents)
	mux.HandleFunc("/api/v1/agents/", s.handleAgentSubroutes)
	mux.HandleFunc("/api/v1/nodes", s.handleNodes)
	mux.HandleFunc("/api/v1/nodes/", s.handleNodeSubroutes)
	mux.HandleFunc("/api/v1/backup/overview", s.handleBackupOverview)
	mux.HandleFunc("/api/v1/backup/targets", s.handleBackupTargets)
	mux.HandleFunc("/api/v1/backup/targets/test", s.handleBackupTestDraft)
	mux.HandleFunc("/api/v1/backup/targets/", s.handleBackupTargetSubroutes)
	mux.HandleFunc("/api/v1/backup/schedule", s.handleBackupSchedule)
	mux.HandleFunc("/api/v1/backup/runs", s.handleBackupRuns)
	mux.HandleFunc("/api/v1/backup/export", s.handleBackupExport)
	mux.HandleFunc("/api/v1/backup/export/", s.handleBackupExportSubroutes)
	mux.HandleFunc("/api/v1/backup/import/upload", s.handleBackupImportUpload)
	mux.HandleFunc("/api/v1/backup/import/preview", s.handleBackupImportPreview)
	mux.HandleFunc("/api/v1/backup/import/apply", s.handleBackupImportApply)
	mux.HandleFunc("/api/v1/backup/restore/status", s.handleBackupRestoreStatus)
	mux.HandleFunc("/api/v1/super/", s.handleSuperSubroutes)
	mux.HandleFunc("/api/v1/world/", s.handleWorldSubroutes)
	mux.HandleFunc("/api/v1/decisions/", s.handleDecisionSubroutes)
	mux.HandleFunc("/api/v1/routing/policy", s.handleRoutingPolicy)
	mux.HandleFunc("/api/v1/routing/evaluate", s.handleRoutingEvaluate)
	mux.HandleFunc("/api/v1/system/upgrade", s.handleSystemUpgrade)
	mux.HandleFunc("/api/v1/files/view", s.handleFileView)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	if errors.Is(errors.New(msg), nil) {
		msg = "error"
	}
	writeJSON(w, status, map[string]string{"error": msg})
}
