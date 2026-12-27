package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
	"github.com/TyrantLucifer/axon/internal/surface"
)

type Messenger interface {
	SendText(ctx context.Context, identity, receiveIDType, receiveID, text string) (string, error)
	ReplyText(ctx context.Context, identity, messageID, text string, inThread bool) (string, error)
	ConsumeIMMessages(ctx context.Context, identity string, handler func(lark.MessageEvent)) error
}

// InteractiveMessenger extends Messenger with native Feishu Card 2.0 send/patch and unified WS event handling.
type InteractiveMessenger interface {
	Messenger
	SendCard(ctx context.Context, identity, receiveIDType, receiveID string, card map[string]any) (string, error)
	ReplyCard(ctx context.Context, identity, messageID string, card map[string]any, inThread bool) (string, error)
	PatchCard(ctx context.Context, messageID string, card map[string]any) error
	ConsumeBotEvents(ctx context.Context, handlers lark.BotEventHandlers) error
}

// MediaMessenger is an optional extension allowing downloading user-sent images/files
// and uploading Agent-generated images to Feishu IM for inline Card 2.0 display.
type MediaMessenger interface {
	DownloadMessageResource(ctx context.Context, messageID, fileKey, resType string) ([]byte, string, error)
	UploadImage(ctx context.Context, imagePath string) (string, error)
}

// WorkspaceMessenger is an optional extension for creating & inspecting Feishu Topic Groups.
type WorkspaceMessenger interface {
	CreateTopicChat(ctx context.Context, name, description, ownerOpenID string) (lark.ChatSummary, error)
	GetChatInfo(ctx context.Context, chatID string) (lark.ChatSummary, error)
}

// WorkspaceBindingStore persists Feishu Topic Group workspaces and message/thread <-> session mappings in SQLite.
type WorkspaceBindingStore interface {
	UpsertFeishuWorkspace(ctx context.Context, ws core.FeishuWorkspace) (core.FeishuWorkspace, error)
	ListFeishuWorkspaces(ctx context.Context) ([]core.FeishuWorkspace, error)
	GetFeishuWorkspace(ctx context.Context, chatID string) (core.FeishuWorkspace, bool, error)
	GetFeishuWorkspaceByProject(ctx context.Context, projectID string) (core.FeishuWorkspace, bool, error)
	DeleteFeishuWorkspace(ctx context.Context, chatID string) error
	UpsertFeishuThreadBinding(ctx context.Context, b core.FeishuThreadBinding) error
	GetFeishuThreadBinding(ctx context.Context, bindKey string) (core.FeishuThreadBinding, bool, error)
}

// SessionBindingStore is an optional extension (implemented by *store.Store) that persists
// Feishu chat/user/root/thread session bindings and public-group flags atomically in SQLite.
type SessionBindingStore interface {
	SaveFeishuSessionBinding(ctx context.Context, kind, bindingKey, sessionID string, publicMode bool) error
	ListFeishuSessionBindings(ctx context.Context, fn func(kind, bindingKey, sessionID string, publicMode bool)) error
	DeleteFeishuSessionBindingsBySession(ctx context.Context, sessionID string) error
}

type attachmentController interface {
	SaveSessionAttachment(ctx context.Context, sessionID, filename string, data []byte) (core.Attachment, error)
	SendPromptWithAttachments(ctx context.Context, sessionID, surfaceName, text, mode string, attachments []core.Attachment) (bool, error)
}

// ScheduleController is an optional hook allowing Feishu Bot `/cron` commands & cards to manage scheduled tasks.
type ScheduleController interface {
	Overview(ctx context.Context) (core.ScheduleOverview, error)
	RunNow(ctx context.Context, id string, trigger string) (core.ScheduledTaskRun, error)
	ToggleTask(ctx context.Context, id string, enabled bool) (core.ScheduledTask, error)
}

type pendingQueuedCard struct {
	RequestID  string
	QueueID    string
	CardMsgID  string
	PromptText string
	ChatID     string
	ReplyTo    string
	ThreadID   string
	InTopic    bool
	PublicMode bool
	IsDM       bool
}

type feishuSessionReplyCtx struct {
	ChatID     string
	ReplyTo    string
	ThreadID   string
	InTopic    bool
	PublicMode bool
	IsDM       bool
}

type decisionCardTarget struct {
	SessionID string
	CardMsgID string
	ChatID    string
	InTopic   bool
	IsDM      bool
}

type autoReplyTarget struct {
	RequestID          string
	SessionID          string
	WorkspaceCardMsgID string
	WorkspaceChatID    string
	SourceChatID       string
	SourceMessageID    string
	SourceRootMsgID    string
	SourceCardMsgID    string
	SourceChatName     string
	ReplyAsUser        bool
	ReplyIdentity      string // "" | "auto" | "user" | "bot"
	ReplyMode          string // "" | "private" | "thread_auto" | "thread_confirm"
	ReplyFormat        string // "" (default: card) | "text" (--text/-t) | "card" (--card/-c)
	WarningNote        string
	Trigger            string
}

// SourceThreadReplyReq asks the host bridge to deliver a command reply into its source Feishu
// thread via outbound.Gateway.
type SourceThreadReplyReq struct {
	ChatID          string
	MessageID       string
	RootMessageID   string
	Trigger         string
	Text            string
	Identity        string // "" | "auto" | "user" | "bot"
	Mode            string // "" | "thread_auto" | "thread_confirm"
	Format          string // "" | "text" | "card"
	WorkspaceChatID string
	CleanCardMsgID  string
	SessionID       string
	RequestID       string
}

// SourceThreadReplyResult reports the outcome of delivering a reply into the source thread.
type SourceThreadReplyResult struct {
	Status     string // "sent" | "pending_approval" | "blocked" | "failed"
	Identity   string // "user" | "bot"
	MessageID  string
	ApprovalID string
	Reason     string
}

// SourceThreadReplier decouples internal/surface/feishu from internal/outbound (A2).
type SourceThreadReplier interface {
	ReplyToSourceThread(ctx context.Context, req SourceThreadReplyReq) (SourceThreadReplyResult, error)
	UserThreadReplyReady() bool
}

type cumulativeUsageSnapshot struct {
	Adapter string
	Usage   core.TokenUsage
}

// axonGroupThread tracks a non-workspace group thread started or joined via `/axon`
// so the owner can seamlessly continue multi-turn follow-ups right inside that thread:
//   - OwnerInitiated=true  (top-level `/axon` started the thread): owner's direct replies continue seamlessly.
//   - OwnerInitiated=false (`/axon` inside an existing discussion thread): owner's `@Axon ...` (or `/axon ...`) continues seamlessly.
//
// Coworkers' replies are strictly ignored so private Axon Core context is never leaked or hijacked.
type axonGroupThread struct {
	ChatID           string   `json:"chat_id"`
	ChatName         string   `json:"chat_name"`
	RootMsgID        string   `json:"root_msg_id"`
	ThreadID         string   `json:"thread_id,omitempty"`
	SessionID        string   `json:"session_id"`
	OwnerInitiated   bool     `json:"owner_initiated"`
	CardMsgIDs       []string `json:"card_msg_ids,omitempty"`
	LastSeenCreateMs int64    `json:"last_seen_create_ms,omitempty"`
}

type batchCardBinding struct {
	MessageID string    `json:"message_id"`
	CreatedAt time.Time `json:"created_at"`
}

type persistedBindings struct {
	BatchCards       map[string]batchCardBinding `json:"batch_cards,omitempty"`
	ChatToSession    map[string]string           `json:"chat_to_session"`
	UserToSession    map[string]string           `json:"user_to_session"`
	AxonGroupThreads map[string]axonGroupThread  `json:"axon_group_threads,omitempty"`
}

// Surface implements surface.SurfaceAdapter as a full Feishu Master Control Plane
// supporting Interactive Card 2.0, Bot Custom Menus, live thinking/tool streaming, and session management.
type Surface struct {
	client               Messenger
	ownerOpenID          string
	ctrl                 surface.SessionController
	scheduler            ScheduleController
	outboundApprover     OutboundApprovalHandler
	sourceThreadReplier  SourceThreadReplier
	bindingStore         WorkspaceBindingStore
	sessionBindingStore  SessionBindingStore
	selfCommandHandler   func(ctx context.Context, ev lark.MessageEvent) bool
	groupFollowupHandler func(ctx context.Context, ev lark.MessageEvent, sessID, chatName, rootID string, lastSeenMs int64)
	bus                  *core.EventBus

	mu                     sync.RWMutex
	inFlightOps            atomic.Int64
	busBusy                atomic.Bool
	reqSeq                 atomic.Uint64
	patcher                *cardPatchCoalescer
	busCh                  <-chan core.CanonicalEvent
	publicGroupTraceMode   string // "conclusion_only" (default) | "phase_only"
	publicBaseURL          string
	brand                  string
	notifyPolicy           NotificationPolicy
	bindingsFileMu         sync.Mutex
	bindingsWriteMu        sync.Mutex
	bindingsFile           string
	bindingsGen            uint64
	lastWrittenBindingsGen uint64
	sessionBindingsLoaded  bool
	rootToSession          map[string]string // feishu root/message_id -> session_id
	chatToSession          map[string]string // feishu chat_id -> active session_id (P2P DM only)
	userToSession          map[string]string // feishu operator open_id -> active session_id (P2P DM only)
	chatModes              map[string]string // chat_id -> "topic" | "group" | "p2p" cache
	registeredWorkspaces   map[string]core.FeishuWorkspace
	threadPublic           map[string]bool   // root/msg/thread key -> true if public group thread
	sessionToMsg           map[string]string // session_id -> reply target message_id
	sessionReply           map[string]feishuSessionReplyCtx
	pendingQueued          map[string][]pendingQueuedCard
	deltaBuf               map[string]*strings.Builder
	activeTurns            map[string]*liveTurnState          // session_id -> currently streaming Feishu Card 2.0
	decisionCardMsg        map[string]string                  // decision_id -> feishu card message_id
	decisionCardTargets    map[string]decisionCardTarget      // decision_id -> exact feishu reply target for this decision card
	msgToDecision          map[string]string                  // feishu card message_id -> decision_id
	batchCardMsg           map[string]batchCardBinding        // batch_id -> live in-place progress card message_id
	autoReplyQueue         map[string][]autoReplyTarget       // session_id -> FIFO kickoff targets for /axon & auto-alert turns
	pendingSourceReply     map[string]autoReplyTarget         // session_id -> carried user-thread reply target while batch runs
	axonGroupThreads       map[string]axonGroupThread         // root_id / thread_id / card_msg_id -> group /axon thread binding
	lastCumulativeUsage    map[string]cumulativeUsageSnapshot // session_id -> last cumulative usage watermark for agy/codex
	externalTurns          map[string]*externalTurnState      // session_id -> non-Feishu (Web/CLI) active turns tracked for DM completion receipts
	recentFinished         []completedTaskRecord              // most recent completed/errored/interrupted turns for Task Board
	answeredAskCards       map[string]time.Time               // feishu card message_id -> answered timestamp (double-click guard)
	cmdReg                 *command.Registry
}

func NewSurface(client Messenger, ownerOpenID string) *Surface {
	return &Surface{
		client:               client,
		ownerOpenID:          ownerOpenID,
		publicGroupTraceMode: PublicTraceConclusionOnly,
		brand:                "feishu",
		notifyPolicy:         DefaultNotificationPolicy(),
		rootToSession:        make(map[string]string),
		chatToSession:        make(map[string]string),
		userToSession:        make(map[string]string),
		chatModes:            make(map[string]string),
		registeredWorkspaces: make(map[string]core.FeishuWorkspace),
		threadPublic:         make(map[string]bool),
		sessionToMsg:         make(map[string]string),
		sessionReply:         make(map[string]feishuSessionReplyCtx),
		pendingQueued:        make(map[string][]pendingQueuedCard),
		deltaBuf:             make(map[string]*strings.Builder),
		answeredAskCards:     make(map[string]time.Time),
		activeTurns:          make(map[string]*liveTurnState),
		decisionCardMsg:      make(map[string]string),
		decisionCardTargets:  make(map[string]decisionCardTarget),
		msgToDecision:        make(map[string]string),
		batchCardMsg:         make(map[string]batchCardBinding),
		autoReplyQueue:       make(map[string][]autoReplyTarget),
		pendingSourceReply:   make(map[string]autoReplyTarget),
		axonGroupThreads:     make(map[string]axonGroupThread),
		lastCumulativeUsage:  make(map[string]cumulativeUsageSnapshot),
		externalTurns:        make(map[string]*externalTurnState),
	}
}

func (s *Surface) Name() string { return "feishu" }

func (s *Surface) nextRequestID() string {
	return fmt.Sprintf("req_%d_%d", time.Now().UnixNano(), s.reqSeq.Add(1))
}

func (s *Surface) queueDecisionReplyTarget(sessionID, reqID, cardMsgID, chatID, threadID string, inTopic, isDM bool) {
	sessionID = strings.TrimSpace(sessionID)
	reqID = strings.TrimSpace(reqID)
	cardMsgID = strings.TrimSpace(cardMsgID)
	if sessionID == "" || reqID == "" || cardMsgID == "" {
		return
	}
	s.mu.Lock()
	q := s.pendingQueued[sessionID]
	if len(q) >= 32 {
		q = q[len(q)-31:]
	}
	s.pendingQueued[sessionID] = append(q, pendingQueuedCard{
		RequestID: reqID,
		ChatID:    strings.TrimSpace(chatID),
		ReplyTo:   cardMsgID,
		ThreadID:  strings.TrimSpace(threadID),
		InTopic:   inTopic,
		IsDM:      isDM,
	})
	s.mu.Unlock()
}

func (s *Surface) removePendingQueuedByRequestID(sessionID, reqID string) {
	sessionID = strings.TrimSpace(sessionID)
	reqID = strings.TrimSpace(reqID)
	if sessionID == "" || reqID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.pendingQueued[sessionID]
	for i := range list {
		if list[i].RequestID == reqID {
			if len(list) == 1 {
				delete(s.pendingQueued, sessionID)
			} else {
				s.pendingQueued[sessionID] = append(list[:i], list[i+1:]...)
			}
			return
		}
	}
}

// InFlightDeliveries reports the number of in-flight Feishu card patches,
// deliverable file/image uploads, thread replies, and buffered bus events currently draining.
func (s *Surface) InFlightDeliveries() int {
	if s == nil {
		return 0
	}
	n := int(s.inFlightOps.Load())
	if s.busBusy.Load() {
		n++
	}
	s.mu.RLock()
	p := s.patcher
	ch := s.busCh
	s.mu.RUnlock()
	if p != nil {
		n += p.PendingCount()
	}
	if ch != nil {
		n += len(ch)
	}
	if n < 0 {
		return 0
	}
	return n
}

// SetPublicGroupTraceMode configures how public/shared Feishu group cards render
// while a turn is running: "conclusion_only" (default) or "phase_only".
func (s *Surface) SetPublicGroupTraceMode(mode string) {
	s.mu.Lock()
	s.publicGroupTraceMode = normalizePublicGroupTraceMode(mode)
	s.mu.Unlock()
}

// PublicGroupTraceMode returns the active public-group trace redaction mode.
func (s *Surface) PublicGroupTraceMode() string {
	s.mu.RLock()
	mode := s.publicGroupTraceMode
	s.mu.RUnlock()
	return normalizePublicGroupTraceMode(mode)
}

// SetPublicBaseURL configures the externally reachable Web base URL used to rewrite
// local file:// links in Feishu cards into clickable mobile-friendly HTML viewer links.
func (s *Surface) SetPublicBaseURL(baseURL string) {
	s.mu.Lock()
	s.publicBaseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	s.mu.Unlock()
}

// PublicBaseURL returns the configured external Web base URL (trimmed of trailing slash).
func (s *Surface) PublicBaseURL() string {
	s.mu.RLock()
	u := s.publicBaseURL
	s.mu.RUnlock()
	return u
}

// isOwnerActor verifies whether actorOpenID matches the configured ownerOpenID.
// Fail-closed: whenever ownerOpenID is configured (non-empty), an empty or mismatched
// actorOpenID is strictly rejected.
func (s *Surface) isOwnerActor(actorOpenID string) bool {
	owner := strings.TrimSpace(s.ownerOpenID)
	if owner == "" {
		return true
	}
	actor := strings.TrimSpace(actorOpenID)
	return actor != "" && actor == owner
}

func (s *Surface) isRemoteNodeSession(ctx context.Context, sessionID string) bool {
	if s.ctrl == nil || strings.TrimSpace(sessionID) == "" {
		return false
	}
	sess, err := s.ctrl.GetSession(ctx, sessionID)
	if err != nil {
		return false
	}
	nodeID := strings.TrimSpace(sess.NodeID)
	return nodeID != "" && !strings.EqualFold(nodeID, "local")
}

func (s *Surface) interactive() (InteractiveMessenger, bool) {
	im, ok := s.client.(InteractiveMessenger)
	return im, ok
}

func (s *Surface) mediaClient() (MediaMessenger, bool) {
	mm, ok := s.client.(MediaMessenger)
	return mm, ok
}

func (s *Surface) workspaceClient() (WorkspaceMessenger, bool) {
	wm, ok := s.client.(WorkspaceMessenger)
	return wm, ok
}

func (s *Surface) SetBindingStore(st WorkspaceBindingStore) {
	var sbs SessionBindingStore
	if st != nil {
		sbs, _ = st.(SessionBindingStore)
	}
	s.mu.Lock()
	s.bindingStore = st
	s.sessionBindingStore = sbs
	s.mu.Unlock()
	if sbs != nil {
		s.loadOrMigrateSessionBindings(context.Background(), sbs)
	}
}

func (s *Surface) getBindingStore() WorkspaceBindingStore {
	s.mu.RLock()
	st := s.bindingStore
	s.mu.RUnlock()
	return st
}

func (s *Surface) getSessionBindingStore() SessionBindingStore {
	s.mu.RLock()
	sbs := s.sessionBindingStore
	s.mu.RUnlock()
	return sbs
}

func (s *Surface) loadOrMigrateSessionBindings(ctx context.Context, sbs SessionBindingStore) {
	type bindingRow struct {
		kind       string
		key        string
		sessionID  string
		publicMode bool
	}
	var rows []bindingRow
	if err := sbs.ListFeishuSessionBindings(ctx, func(kind, key, sid string, pub bool) {
		rows = append(rows, bindingRow{kind: kind, key: key, sessionID: sid, publicMode: pub})
	}); err != nil {
		return
	}

	if len(rows) > 0 {
		s.mu.Lock()
		for _, r := range rows {
			switch r.kind {
			case "chat":
				if r.key != "" && r.sessionID != "" {
					s.chatToSession[r.key] = r.sessionID
				}
			case "user":
				if r.key != "" && r.sessionID != "" {
					s.userToSession[r.key] = r.sessionID
				}
			case "root":
				if r.key != "" {
					if r.sessionID != "" {
						s.rootToSession[r.key] = r.sessionID
						s.sessionToMsg[r.sessionID] = r.key
						existing := s.sessionReply[r.sessionID]
						// Rows arrive ordered oldest -> newest; always advance ReplyTo to the latest binding
						// so restarted persistent sessions (like Super) never get stuck on an ancient thread.
						existing.ReplyTo = r.key
						if r.publicMode {
							existing.PublicMode = true
							existing.InTopic = true
						}
						s.sessionReply[r.sessionID] = existing
					}
					if r.publicMode {
						s.threadPublic[r.key] = true
					}
				}
			case "thread":
				if r.key != "" {
					if r.sessionID != "" {
						s.rootToSession["thread:"+r.key] = r.sessionID
					}
					if r.publicMode {
						s.threadPublic["thread:"+r.key] = true
					}
				}
			}
		}
		s.sessionBindingsLoaded = true
		s.mu.Unlock()
		return
	}

	// SQLite table is empty: auto-import any legacy in-memory / JSON-loaded bindings into SQLite.
	var toMigrate []bindingRow
	s.mu.RLock()
	for k, sid := range s.chatToSession {
		if k != "" && sid != "" {
			toMigrate = append(toMigrate, bindingRow{kind: "chat", key: k, sessionID: sid})
		}
	}
	for k, sid := range s.userToSession {
		if k != "" && sid != "" {
			toMigrate = append(toMigrate, bindingRow{kind: "user", key: k, sessionID: sid})
		}
	}
	for k, sid := range s.rootToSession {
		if k == "" || sid == "" {
			continue
		}
		if strings.HasPrefix(k, "thread:") {
			rawKey := strings.TrimPrefix(k, "thread:")
			toMigrate = append(toMigrate, bindingRow{kind: "thread", key: rawKey, sessionID: sid, publicMode: s.threadPublic[k]})
		} else {
			toMigrate = append(toMigrate, bindingRow{kind: "root", key: k, sessionID: sid, publicMode: s.threadPublic[k]})
		}
	}
	s.mu.RUnlock()

	migrated := false
	for _, r := range toMigrate {
		if err := sbs.SaveFeishuSessionBinding(ctx, r.kind, r.key, r.sessionID, r.publicMode); err == nil {
			migrated = true
		}
	}
	if migrated {
		s.mu.Lock()
		s.sessionBindingsLoaded = true
		s.mu.Unlock()
	}
}

// SetBindingsFile enables persisting active chat/user session bindings across axond restarts.
// When a SQLite SessionBindingStore is also attached, legacy JSON entries are auto-imported once
// if the SQLite table is empty, while SQLite remains the authoritative source once populated.
func (s *Surface) SetBindingsFile(path string) {
	path = strings.TrimSpace(path)
	s.mu.Lock()
	s.bindingsFile = path
	sbs := s.sessionBindingStore
	alreadyLoaded := s.sessionBindingsLoaded
	s.mu.Unlock()
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var pb persistedBindings
	if json.Unmarshal(raw, &pb) != nil {
		return
	}

	var toMigrate []struct{ kind, key, sid string }
	s.mu.Lock()
	for k, v := range pb.BatchCards {
		if k != "" && v.MessageID != "" {
			s.batchCardMsg[k] = v
		}
	}
	for k, v := range pb.AxonGroupThreads {
		if k != "" && v.SessionID != "" {
			s.axonGroupThreads[k] = v
		}
	}
	if !alreadyLoaded {
		for k, v := range pb.ChatToSession {
			if k != "" && v != "" {
				s.chatToSession[k] = v
				if sbs != nil {
					toMigrate = append(toMigrate, struct{ kind, key, sid string }{"chat", k, v})
				}
			}
		}
		for k, v := range pb.UserToSession {
			if k != "" && v != "" {
				s.userToSession[k] = v
				if sbs != nil {
					toMigrate = append(toMigrate, struct{ kind, key, sid string }{"user", k, v})
				}
			}
		}
	}
	s.mu.Unlock()

	if sbs != nil && len(toMigrate) > 0 {
		bgCtx := context.Background()
		migrated := false
		for _, item := range toMigrate {
			if err := sbs.SaveFeishuSessionBinding(bgCtx, item.kind, item.key, item.sid, false); err == nil {
				migrated = true
			}
		}
		if migrated {
			s.mu.Lock()
			s.sessionBindingsLoaded = true
			s.mu.Unlock()
		}
	}
}

func (s *Surface) snapshotBindingsLocked() (string, []byte, uint64) {
	if s.bindingsFile == "" {
		return "", nil, 0
	}
	pb := persistedBindings{
		BatchCards:       s.batchCardMsg,
		ChatToSession:    make(map[string]string, len(s.chatToSession)),
		UserToSession:    make(map[string]string, len(s.userToSession)),
		AxonGroupThreads: make(map[string]axonGroupThread, len(s.axonGroupThreads)),
	}
	for k, v := range s.chatToSession {
		pb.ChatToSession[k] = v
	}
	for k, v := range s.userToSession {
		pb.UserToSession[k] = v
	}
	for k, v := range s.axonGroupThreads {
		pb.AxonGroupThreads[k] = v
	}
	data, err := json.MarshalIndent(pb, "", "  ")
	if err != nil {
		return "", nil, 0
	}
	s.bindingsGen++
	return s.bindingsFile, data, s.bindingsGen
}

func (s *Surface) writeBindingsFile(path string, data []byte, gen uint64) {
	if path == "" || len(data) == 0 {
		return
	}
	s.bindingsFileMu.Lock()
	defer s.bindingsFileMu.Unlock()
	if gen > 0 && gen < s.lastWrittenBindingsGen {
		return
	}

	defer func() {
		if gen > s.lastWrittenBindingsGen {
			log.Printf("warning: failed to persist Feishu bindings generation %d", gen)
		}
	}()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	f, err := os.CreateTemp(dir, ".feishu-bindings-*")
	if err != nil {
		return
	}
	tmpName := f.Name()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpName)
		return
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if gen > s.lastWrittenBindingsGen {
		s.lastWrittenBindingsGen = gen
	}
}

func (s *Surface) SetScheduler(sc ScheduleController) {
	s.mu.Lock()
	s.scheduler = sc
	s.mu.Unlock()
}

func (s *Surface) getScheduler() ScheduleController {
	s.mu.RLock()
	sc := s.scheduler
	s.mu.RUnlock()
	return sc
}

// SetSelfCommandHandler wires a real-time handler for owner slash commands (e.g. /axon, /axon!)
// received directly via the Feishu Bot WebSocket in non-workspace groups so they dispatch in ~0.1s
// without falling through to P2P DM session bindings.
func (s *Surface) SetSelfCommandHandler(fn func(ctx context.Context, ev lark.MessageEvent) bool) {
	s.mu.Lock()
	s.selfCommandHandler = fn
	s.mu.Unlock()
}

// SetSourceThreadReplier injects a narrow host-side deliverer for replying to source Feishu
// group threads under the owner's personal identity through outbound.Gateway (A2).
func (s *Surface) SetSourceThreadReplier(r SourceThreadReplier) {
	s.mu.Lock()
	s.sourceThreadReplier = r
	s.mu.Unlock()
}

func (s *Surface) getSelfCommandHandler() func(ctx context.Context, ev lark.MessageEvent) bool {
	s.mu.RLock()
	fn := s.selfCommandHandler
	s.mu.RUnlock()
	return fn
}

// SetGroupFollowupHandler wires the unified incremental-context follow-up handler for
// non-workspace group threads so follow-ups pull new thread replies & images automatically.
func (s *Surface) SetGroupFollowupHandler(fn func(ctx context.Context, ev lark.MessageEvent, sessID, chatName, rootID string, lastSeenMs int64)) {
	s.mu.Lock()
	s.groupFollowupHandler = fn
	s.mu.Unlock()
}

func (s *Surface) getGroupFollowupHandler() func(ctx context.Context, ev lark.MessageEvent, sessID, chatName, rootID string, lastSeenMs int64) {
	s.mu.RLock()
	fn := s.groupFollowupHandler
	s.mu.RUnlock()
	return fn
}

func (s *Surface) Start(ctx context.Context, bus *core.EventBus, ctrl surface.SessionController) error {
	s.bus = bus
	s.ctrl = ctrl

	// Listen to all canonical session events and stream thinking/tool steps + replies to Feishu Cards.
	subCh, cancel := bus.Subscribe(core.WildcardSession, 256)
	go func() {
		defer cancel()
		s.forwardBusEvents(ctx, subCh)
	}()

	// Consume Feishu Bot IM messages, Bot Custom Menu clicks, and Interactive Card callbacks over WebSocket.
	go func() {
		for {
			if ctx.Err() != nil {
				return
			}
			if im, ok := s.interactive(); ok {
				_ = im.ConsumeBotEvents(ctx, lark.BotEventHandlers{
					OnMessage: func(ev lark.MessageEvent) {
						go s.HandleIncomingMessage(ctx, ev)
					},
					OnBotMenu: func(ev lark.BotMenuEvent) {
						go s.HandleBotMenu(ctx, ev)
					},
					OnCardAction: func(cbCtx context.Context, ev lark.CardActionEvent) *lark.CardActionResult {
						return s.HandleCardAction(cbCtx, ev)
					},
				})
			} else {
				_ = s.client.ConsumeIMMessages(ctx, "bot", func(ev lark.MessageEvent) {
					s.HandleIncomingMessage(ctx, ev)
				})
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
		}
	}()

	return nil
}

// LookupAxonGroupThread returns an existing group-thread-bound session and its last seen message cursor.
func (s *Surface) LookupAxonGroupThread(rootID, threadID string) (sessionID string, lastSeenMs int64, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, key := range []string{strings.TrimSpace(threadID), strings.TrimSpace(rootID)} {
		if key == "" {
			continue
		}
		if agt, exists := s.axonGroupThreads[key]; exists && agt.SessionID != "" {
			return agt.SessionID, agt.LastSeenCreateMs, true
		}
	}
	return "", 0, false
}

// UpdateAxonGroupThreadCursor advances the latest-seen message timestamp for a group thread.
func (s *Surface) UpdateAxonGroupThreadCursor(rootID, threadID string, lastSeenMs int64) {
	if lastSeenMs <= 0 {
		return
	}
	s.mu.Lock()
	changed := false
	for _, key := range []string{strings.TrimSpace(rootID), strings.TrimSpace(threadID)} {
		if key == "" {
			continue
		}
		if agt, ok := s.axonGroupThreads[key]; ok && lastSeenMs > agt.LastSeenCreateMs {
			agt.LastSeenCreateMs = lastSeenMs
			s.axonGroupThreads[key] = agt
			for _, cid := range agt.CardMsgIDs {
				if cAgt, ok2 := s.axonGroupThreads[cid]; ok2 {
					cAgt.LastSeenCreateMs = lastSeenMs
					s.axonGroupThreads[cid] = cAgt
				}
			}
			changed = true
		}
	}
	var (
		savePath string
		saveData []byte
		saveGen  uint64
	)
	if changed {
		savePath, saveData, saveGen = s.snapshotBindingsLocked()
	}
	s.mu.Unlock()
	if len(saveData) > 0 {
		s.writeBindingsFile(savePath, saveData, saveGen)
	}
}

func (s *Surface) registerAxonGroupThread(rec core.AutoDispatchRecord, sourceCardMsgID string) {
	if !rec.ReplyAsUser || strings.TrimSpace(rec.SessionID) == "" || strings.TrimSpace(rec.MessageID) == "" {
		return
	}
	rootID := strings.TrimSpace(rec.RootMessageID)
	ownerInitiated := rootID == ""
	if rootID == "" {
		rootID = strings.TrimSpace(rec.MessageID)
	}
	agt := axonGroupThread{
		ChatID:         strings.TrimSpace(rec.ChatID),
		ChatName:       strings.TrimSpace(rec.ChatName),
		RootMsgID:      rootID,
		ThreadID:       strings.TrimSpace(rec.ThreadID),
		SessionID:      strings.TrimSpace(rec.SessionID),
		OwnerInitiated: ownerInitiated,
	}
	s.mu.Lock()
	if existing, ok := s.axonGroupThreads[rootID]; ok {
		if existing.OwnerInitiated {
			agt.OwnerInitiated = true
		}
		if existing.LastSeenCreateMs > agt.LastSeenCreateMs {
			agt.LastSeenCreateMs = existing.LastSeenCreateMs
		}
		agt.CardMsgIDs = append(agt.CardMsgIDs, existing.CardMsgIDs...)
	}
	if sourceCardMsgID != "" {
		found := false
		for _, id := range agt.CardMsgIDs {
			if id == sourceCardMsgID {
				found = true
				break
			}
		}
		if !found {
			agt.CardMsgIDs = append(agt.CardMsgIDs, sourceCardMsgID)
			if len(agt.CardMsgIDs) > 20 {
				agt.CardMsgIDs = agt.CardMsgIDs[len(agt.CardMsgIDs)-20:]
			}
		}
	}
	s.axonGroupThreads[rootID] = agt
	if agt.ThreadID != "" {
		s.axonGroupThreads[agt.ThreadID] = agt
	}
	if sourceCardMsgID != "" {
		s.axonGroupThreads[sourceCardMsgID] = agt
	}
	savePath, saveData, saveGen := s.snapshotBindingsLocked()
	s.mu.Unlock()
	if len(saveData) > 0 {
		s.writeBindingsFile(savePath, saveData, saveGen)
	}
}

func (agt axonGroupThread) isReplyToAxonCard(parentID string) bool {
	parentID = strings.TrimSpace(parentID)
	if parentID == "" {
		return false
	}
	for _, id := range agt.CardMsgIDs {
		if id == parentID {
			return true
		}
	}
	return false
}

func (s *Surface) lookupAxonGroupThread(ev lark.MessageEvent) (axonGroupThread, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, key := range []string{ev.RootID, ev.ThreadID, ev.ParentID} {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if agt, ok := s.axonGroupThreads[key]; ok && agt.SessionID != "" {
			return agt, true
		}
	}
	return axonGroupThread{}, false
}

func (s *Surface) bind(chatID, rootMsgID, userOpenID, sessionID string) {
	s.mu.Lock()
	if rootMsgID != "" {
		s.rootToSession[rootMsgID] = sessionID
		s.sessionToMsg[sessionID] = rootMsgID
	}
	changed := false
	if chatID != "" && s.chatToSession[chatID] != sessionID {
		s.chatToSession[chatID] = sessionID
		changed = true
	}
	if userOpenID != "" && s.userToSession[userOpenID] != sessionID {
		s.userToSession[userOpenID] = sessionID
		changed = true
	}
	var (
		savePath string
		saveData []byte
		saveGen  uint64
	)
	if changed {
		savePath, saveData, saveGen = s.snapshotBindingsLocked()
	}
	sbs := s.sessionBindingStore
	s.mu.Unlock()

	if sbs != nil && sessionID != "" {
		s.persistSessionBindingsOrdered(context.Background(), sbs, []struct{ kind, key string }{
			{kind: "root", key: rootMsgID},
			{kind: "chat", key: chatID},
			{kind: "user", key: userOpenID},
		})
	}
	if len(saveData) > 0 {
		s.writeBindingsFile(savePath, saveData, saveGen)
	}
}

// persistSessionBindingsOrdered serializes SQLite binding writes under bindingsWriteMu and reads
// the latest authoritative in-memory state for each key so out-of-order goroutines cannot revert newer bindings.
func (s *Surface) persistSessionBindingsOrdered(ctx context.Context, sbs SessionBindingStore, targets []struct{ kind, key string }) {
	if sbs == nil || len(targets) == 0 {
		return
	}
	s.bindingsWriteMu.Lock()
	defer s.bindingsWriteMu.Unlock()
	for _, t := range targets {
		if t.key == "" {
			continue
		}
		var (
			sid string
			pub bool
		)
		s.mu.RLock()
		switch t.kind {
		case "chat":
			sid = s.chatToSession[t.key]
		case "user":
			sid = s.userToSession[t.key]
		case "root":
			sid = s.rootToSession[t.key]
			pub = s.threadPublic[t.key]
		case "thread":
			sid = s.rootToSession["thread:"+t.key]
			pub = s.threadPublic["thread:"+t.key]
		}
		s.mu.RUnlock()
		if sid != "" || pub {
			_ = sbs.SaveFeishuSessionBinding(ctx, t.kind, t.key, sid, pub)
		}
	}
}

func (s *Surface) resolveBoundSession(chatID, rootMsgID, userOpenID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if rootMsgID != "" {
		if sid, ok := s.rootToSession[rootMsgID]; ok {
			return sid
		}
	}
	if chatID != "" {
		if sid, ok := s.chatToSession[chatID]; ok {
			return sid
		}
	}
	if userOpenID != "" {
		if sid, ok := s.userToSession[userOpenID]; ok {
			return sid
		}
	}
	return ""
}

func (s *Surface) resolveUserSession(userOpenID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.userToSession[userOpenID]
}

func (s *Surface) bindThread(ctx context.Context, chatID, rootMsgID, threadID, msgID, sessionID, inboxID string) {
	s.bindThreadMode(ctx, chatID, rootMsgID, threadID, msgID, sessionID, inboxID, false)
}

func (s *Surface) bindThreadMode(ctx context.Context, chatID, rootMsgID, threadID, msgID, sessionID, inboxID string, publicMode bool) {
	s.mu.Lock()
	if publicMode {
		if rootMsgID != "" {
			s.threadPublic[rootMsgID] = true
		}
		if msgID != "" {
			s.threadPublic[msgID] = true
		}
		if threadID != "" {
			s.threadPublic["thread:"+threadID] = true
		}
	}
	if sessionID != "" {
		if rootMsgID != "" {
			s.rootToSession[rootMsgID] = sessionID
			s.sessionToMsg[sessionID] = rootMsgID
		}
		if msgID != "" {
			s.rootToSession[msgID] = sessionID
		}
		if threadID != "" {
			s.rootToSession["thread:"+threadID] = sessionID
		}
		if rootMsgID != "" {
			if existing, exists := s.sessionReply[sessionID]; !exists {
				s.sessionReply[sessionID] = feishuSessionReplyCtx{
					ChatID:     chatID,
					ReplyTo:    rootMsgID,
					ThreadID:   threadID,
					InTopic:    threadID != "" || s.chatModes[chatID] == "topic" || publicMode,
					PublicMode: publicMode,
				}
			} else if publicMode && !existing.PublicMode {
				// Never downgrade a public group thread binding to private mode (Codex #25).
				existing.PublicMode = true
				s.sessionReply[sessionID] = existing
			}
		}
	}
	sbs := s.sessionBindingStore
	s.mu.Unlock()

	if sbs != nil && (sessionID != "" || publicMode) {
		targets := []struct{ kind, key string }{
			{kind: "thread", key: threadID},
			{kind: "root", key: rootMsgID},
		}
		if msgID != "" && msgID != rootMsgID {
			targets = append(targets, struct{ kind, key string }{kind: "root", key: msgID})
		}
		s.persistSessionBindingsOrdered(ctx, sbs, targets)
	}

	st := s.getBindingStore()
	if st == nil {
		return
	}
	now := time.Now().UTC()
	saveKey := func(k string) {
		if k == "" {
			return
		}
		_ = st.UpsertFeishuThreadBinding(ctx, core.FeishuThreadBinding{
			BindKey:   k,
			SessionID: sessionID,
			ChatID:    chatID,
			RootMsgID: rootMsgID,
			ThreadID:  threadID,
			InboxID:   inboxID,
			UpdatedAt: now,
		})
	}
	if threadID != "" {
		saveKey("thread:" + threadID)
	}
	if rootMsgID != "" {
		saveKey("msg:" + rootMsgID)
	}
	if msgID != "" && msgID != rootMsgID {
		saveKey("msg:" + msgID)
	}
}

func (s *Surface) bindDM(ctx context.Context, chatID, rootMsgID, userOpenID, sessionID string) {
	s.bind(chatID, rootMsgID, userOpenID, sessionID)
	if rootMsgID != "" {
		s.bindThread(ctx, chatID, rootMsgID, "", rootMsgID, sessionID, "")
	}
}

func (s *Surface) resolveThreadBinding(ctx context.Context, ev lark.MessageEvent) (core.FeishuThreadBinding, bool) {
	keys := make([]string, 0, 3)
	if ev.ThreadID != "" {
		keys = append(keys, "thread:"+ev.ThreadID)
	}
	if ev.RootID != "" {
		keys = append(keys, "msg:"+ev.RootID)
	}
	if ev.ParentID != "" && ev.ParentID != ev.RootID {
		keys = append(keys, "msg:"+ev.ParentID)
	}
	if len(keys) == 0 {
		return core.FeishuThreadBinding{}, false
	}

	if st := s.getBindingStore(); st != nil {
		for _, k := range keys {
			if b, ok, err := st.GetFeishuThreadBinding(ctx, k); err == nil && ok {
				return b, true
			}
		}
	}
	// Fallback to in-memory map for unit tests without SQLite store.
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, rawKey := range []string{"thread:" + ev.ThreadID, ev.RootID, ev.ParentID} {
		if rawKey == "" || rawKey == "thread:" {
			continue
		}
		if sid, ok := s.rootToSession[rawKey]; ok && sid != "" {
			return core.FeishuThreadBinding{
				BindKey:   rawKey,
				SessionID: sid,
				ChatID:    ev.ChatID,
				RootMsgID: ev.RootID,
				ThreadID:  ev.ThreadID,
			}, true
		}
	}
	return core.FeishuThreadBinding{}, false
}

func (s *Surface) listWorkspacesSafe(ctx context.Context) []core.FeishuWorkspace {
	st := s.getBindingStore()
	if st == nil {
		return nil
	}
	list, err := st.ListFeishuWorkspaces(ctx)
	if err != nil {
		return nil
	}
	return list
}

// detectWorkspace checks whether chatID is explicitly registered as a trusted Axon Workspace
// in feishu_workspaces. It NEVER trusts an arbitrary Feishu group merely because its chat_mode
// happens to be "topic" (Codex #25).
func (s *Surface) detectWorkspace(ctx context.Context, chatID, chatType string) (core.FeishuWorkspace, bool) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" || chatType == "p2p" {
		return core.FeishuWorkspace{}, false
	}
	if st := s.getBindingStore(); st != nil {
		if ws, ok, err := st.GetFeishuWorkspace(ctx, chatID); err == nil && ok {
			return ws, true
		}
		return core.FeishuWorkspace{}, false
	}
	s.mu.RLock()
	ws, ok := s.registeredWorkspaces[chatID]
	s.mu.RUnlock()
	if ok {
		return ws, true
	}
	return core.FeishuWorkspace{}, false
}

func (s *Surface) isThreadPublic(ev lark.MessageEvent) bool {
	return s.isThreadPublicKeys(ev.RootID, ev.ThreadID, ev.ParentID)
}

func (s *Surface) isThreadPublicKeys(keys ...string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if s.threadPublic[k] || s.threadPublic["thread:"+k] {
			return true
		}
	}
	return false
}

func (s *Surface) pickNotificationTarget(ctx context.Context, projectID, explicitChatID string) (receiveType, receiveID string) {
	if c := strings.TrimSpace(explicitChatID); c != "" {
		return "chat_id", c
	}
	if st := s.getBindingStore(); st != nil {
		if strings.TrimSpace(projectID) != "" {
			if ws, ok, err := st.GetFeishuWorkspaceByProject(ctx, projectID); err == nil && ok && ws.ChatID != "" {
				return "chat_id", ws.ChatID
			}
		}
		if ws, ok, err := st.GetFeishuWorkspaceByProject(ctx, ""); err == nil && ok && ws.ChatID != "" {
			return "chat_id", ws.ChatID
		}
	}
	if owner := strings.TrimSpace(s.ownerOpenID); owner != "" {
		return "open_id", owner
	}
	return "", ""
}

func sessionHasRepo(sess core.Session) bool {
	if strings.TrimSpace(sess.RepoPath) != "" || strings.TrimSpace(sess.WorktreePath) != "" {
		return true
	}
	return len(sess.EffectiveMounts()) > 0
}

func extractEventText(ev core.CanonicalEvent) string {
	var m map[string]any
	if json.Unmarshal(ev.Payload, &m) != nil {
		return ""
	}
	for _, key := range []string{"text", "delta", "message"} {
		if v, ok := m[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func intFromAny(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	default:
		return 0
	}
}
