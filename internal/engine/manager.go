package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/nodemesh"
	"github.com/TyrantLucifer/axon/internal/onecontext"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/surface"
	"github.com/TyrantLucifer/axon/internal/worker"
	"github.com/TyrantLucifer/axon/internal/worker/cli"
	"github.com/TyrantLucifer/axon/internal/worker/importer"
)

type Options struct {
	DataDir       string
	DefaultZone   string
	ConfigPath    string
	Utility       core.UtilityConfig
	Dream         core.DreamConfig
	Watchdog      core.WatchdogConfig
	SuperRouting  core.SuperRoutingConfig
	Todos         core.TodoReminderConfig
	RoutingPolicy routing.Policy
	Store         *store.Store
	Bus           *core.EventBus
	Router        *core.Router
	Vault         *onecontext.Vault
	Importers     *importer.Registry
}

type runtimeSlot struct {
	batchCheckMu           sync.Mutex
	awaitingCallback       bool
	batchNoticeMu          sync.Mutex
	delegationMu           sync.Mutex
	callbackID             string
	mu                     sync.Mutex
	log                    *core.EventLog
	handle                 worker.WorkerHandle
	adapter                string
	handoff                string
	running                bool
	dispatching            bool
	activeRequestID        string
	activeTurnStartSeq     uint64
	activeTurnOrigin       string
	turnGeneration         uint64
	stoppedTurnGeneration  uint64
	syncWaiters            map[uint64][]*syncWaiterEntry
	phase                  string
	activeTool             string
	startedAt              time.Time
	firstTokenAt           time.Time
	lastActivity           time.Time
	lastSubagentActivity   time.Time
	stalled                bool
	stallAlerts            int
	stallAlertAt           time.Time
	stallDiagnosis         string
	stopRequested          bool
	rolloverInProgress     bool
	activeBatchID          string
	injectedKeys           map[string]bool
	lastDeliveredOutcomeAt time.Time
	queue                  []queuedPromptEntry
}

type queuedPromptEntry struct {
	ID          string
	requestID   string
	publicGroup bool
	execMeta    *core.ExecutionMeta
	Text        string
	Surface     string
	Attachments []core.Attachment
	CreatedAt   time.Time
}

func (e queuedPromptEntry) contextFrom(base context.Context) context.Context {
	if base == nil {
		base = context.Background()
	}
	if e.execMeta != nil {
		base = core.WithExecutionMeta(base, *e.execMeta)
	}
	if e.requestID != "" {
		base = core.WithPromptRequestID(base, e.requestID)
	}
	if e.publicGroup {
		base = core.WithPromptPublicGroup(base, true)
	}
	return base
}

// Manager orchestrates CanonicalSessions, durable EventLogs, Worktrees, and pluggable Workers.
type Manager struct {
	dataDir         string
	defaultZone     string
	configPath      string
	utilityCfg      core.UtilityConfig
	dreamCfg        core.DreamConfig
	watchdogCfg     core.WatchdogConfig
	superRoutingCfg core.SuperRoutingConfig
	todoCfg         core.TodoReminderConfig
	routingPolicy   routing.Policy
	store           *store.Store
	bus             *core.EventBus
	router          *core.Router
	vault           *onecontext.Vault
	importers       *importer.Registry

	mu                sync.RWMutex
	adapters          map[string]worker.WorkerAdapter
	slots             map[string]*runtimeSlot
	embedder          Embedder
	recallJudgeRunner func(ctx context.Context, prompt string) (string, error)
	dreamNotifier     DreamNotifier
	watchdogNotifier  WatchdogNotifier
	todoNotifier      TodoReminderNotifier
	skillWriter       SkillWriter
	drainCheck        func() bool
	canaryBusyCheck   func() bool
	nodeHub           *nodemesh.Hub
	nodeSyncStatus    map[string]core.NodeSyncStatus
	localServerAddr   string
	bootID            string
	recovering        atomic.Bool

	routingPolicyMu sync.Mutex
	superInitMu     sync.Mutex

	sumMu                      sync.Mutex
	sumSem                     chan struct{}
	sumInFlight                map[string]bool
	batchSum                   core.BatchSummarizeStatus
	inboxBatchSum              core.BatchSummarizeStatus
	batchClassify              core.BatchClassifyStatus
	lastAutoProjectAssigns     []autoProjectAssignRecord
	lastTagConsolidations      []tagConsolidationRecord
	lastCategoryConsolidations []categoryConsolidationRecord
	utilityRunner              utilityPromptRunner

	ingestMu             sync.Mutex
	ingestPending        map[string]struct{}
	ingestWake           chan struct{}
	ingestCancel         context.CancelFunc
	ingestWg             sync.WaitGroup
	ingestDebounce       time.Duration
	ingestCloudInterval  time.Duration
	ingestStatus         core.IngestPipelineStatus
	ingestKnownTags      map[string]bool
	ingestKnownTagsReady bool
	cloudSeenFiles       map[string]cloudFileSig
	cloudScanMu          sync.Mutex

	dreamMu                sync.Mutex
	dreamRunning           bool
	todoTickMu             sync.Mutex
	replayMu               sync.Mutex
	replayLaunchMu         sync.Mutex
	replayClosed           bool
	replayWg               sync.WaitGroup
	replayCancel           context.CancelFunc
	replayCtx              context.Context
	hasDeferredPrompts     atomic.Bool
	worldObsMu             sync.Mutex
	worldObsDirty          map[string]time.Time
	worldObsWake           chan struct{}
	worldObsSem            chan struct{}
	worldObsRunning        map[string]bool
	worldObsCancel         context.CancelFunc
	worldObsWg             sync.WaitGroup
	contextAssembler       ContextAssembler
	workerGrants           *WorkerGrantManager
	nativeSubLogs          *core.NativeSubLogManager
	subagentMu             sync.Mutex
	nativeRuns             map[string]*nativeRunState
	managedRuns            map[string]*managedRunTrack
	followUpRuns           map[string]*followUpRunInfo
	skipContextDelegations map[string]bool
	nextWaiterID           atomic.Uint64
	subagentCh             chan subagentIngestItem
	subagentStopCh         chan struct{}
	subagentStopOnce       sync.Once
	subagentWg             sync.WaitGroup
	closed                 atomic.Bool
	closeOnce              sync.Once
}

func NewManager(opts Options) *Manager {
	zone := opts.DefaultZone
	if zone == "" {
		zone = "default"
	}
	imp := opts.Importers
	if imp == nil {
		imp = importer.NewRegistry(importer.DefaultSourceRoots())
	}
	utilCfg := opts.Utility
	if strings.TrimSpace(utilCfg.Engine) == "" {
		utilCfg.Engine = "pi"
	}
	if strings.TrimSpace(utilCfg.Thinking) == "" {
		utilCfg.Thinking = "off"
	}
	dreamCfg := opts.Dream
	if dreamCfg.LookbackHrs <= 0 {
		dreamCfg.LookbackHrs = 24
	}
	wdCfg := opts.Watchdog
	if wdCfg.StallMinutes <= 0 {
		wdCfg.StallMinutes = 12
	}
	srCfg := normalizeSuperRoutingConfig(opts.SuperRouting)
	todoCfg, tErr := core.NormalizeTodoReminderConfig(opts.Todos)
	if tErr != nil {
		todoCfg = core.DefaultTodoReminderConfig()
	}
	m := &Manager{
		bootID:                 newPrefixedID("boot"),
		dataDir:                opts.DataDir,
		defaultZone:            zone,
		configPath:             opts.ConfigPath,
		utilityCfg:             utilCfg,
		dreamCfg:               dreamCfg,
		watchdogCfg:            wdCfg,
		superRoutingCfg:        srCfg,
		todoCfg:                todoCfg,
		routingPolicy:          opts.RoutingPolicy.Normalized(),
		store:                  opts.Store,
		bus:                    opts.Bus,
		router:                 opts.Router,
		vault:                  opts.Vault,
		importers:              imp,
		adapters:               make(map[string]worker.WorkerAdapter),
		slots:                  make(map[string]*runtimeSlot),
		sumSem:                 make(chan struct{}, 2),
		sumInFlight:            make(map[string]bool),
		ingestPending:          make(map[string]struct{}),
		ingestWake:             make(chan struct{}, 1),
		ingestDebounce:         12 * time.Second,
		ingestCloudInterval:    2 * time.Minute,
		ingestKnownTags:        make(map[string]bool),
		cloudSeenFiles:         make(map[string]cloudFileSig),
		worldObsDirty:          make(map[string]time.Time),
		worldObsWake:           make(chan struct{}, 1),
		worldObsSem:            make(chan struct{}, 2),
		worldObsRunning:        make(map[string]bool),
		workerGrants:           NewWorkerGrantManager(defaultWorkerGrantTTL),
		nativeSubLogs:          core.NewNativeSubLogManager(core.DefaultNativeSubLogMaxBytes, core.DefaultNativeSubLogMaxOpenHandles),
		nativeRuns:             make(map[string]*nativeRunState),
		managedRuns:            make(map[string]*managedRunTrack),
		followUpRuns:           make(map[string]*followUpRunInfo),
		skipContextDelegations: make(map[string]bool),
		subagentCh:             make(chan subagentIngestItem, subagentIngestQueueSize),
		subagentStopCh:         make(chan struct{}),
	}
	m.contextAssembler = &defaultContextAssembler{m: m}
	m.startSubagentIngestLoop()
	if m.dataDir != "" {
		_ = m.EnsureBuiltinAgentPresets()
	}
	return m
}

func (m *Manager) RegisterWorker(a worker.WorkerAdapter) {
	m.mu.Lock()
	prev := m.adapters[a.Name()]
	m.adapters[a.Name()] = a
	var slots []*runtimeSlot
	if prev != nil && prev != a {
		for _, s := range m.slots {
			slots = append(slots, s)
		}
	}
	m.mu.Unlock()
	if prev != nil && prev != a {
		// Detach all runtime handles bound to the replaced adapter (active or idle) so no
		// session can retain a handle pointing at a closed shared daemon pool.
		for _, s := range slots {
			if s == nil {
				continue
			}
			s.mu.Lock()
			var stale worker.WorkerHandle
			if _, isRemote := s.handle.(*remoteWorkerHandle); !isRemote && s.adapter == a.Name() && s.handle != nil {
				stale = s.handle
				s.handle = nil
			}
			s.mu.Unlock()
			if stale != nil {
				_ = stale.Close()
			}
		}
		if c, ok := prev.(io.Closer); ok {
			go func() { _ = c.Close() }()
		}
	}
}

func (m *Manager) UnregisterWorker(name string) {
	m.mu.Lock()
	prev := m.adapters[name]
	delete(m.adapters, name)
	var slots []*runtimeSlot
	if prev != nil {
		for _, s := range m.slots {
			slots = append(slots, s)
		}
	}
	m.mu.Unlock()
	if prev != nil {
		for _, s := range slots {
			if s == nil {
				continue
			}
			s.mu.Lock()
			var stale worker.WorkerHandle
			if _, isRemote := s.handle.(*remoteWorkerHandle); !isRemote && s.adapter == name && s.handle != nil {
				stale = s.handle
				s.handle = nil
			}
			s.mu.Unlock()
			if stale != nil {
				_ = stale.Close()
			}
		}
		if c, ok := prev.(io.Closer); ok {
			go func() { _ = c.Close() }()
		}
	}
}

func (m *Manager) HasWorker(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.adapters[name]
	return ok
}

func (m *Manager) DefaultWorkerName() string {
	if m.router == nil {
		return ""
	}
	return m.router.DefaultInteractive()
}

func (m *Manager) SetDefaultWorker(name string, allowBackground bool) {
	if m.router == nil {
		return
	}
	m.router.SetDefaultInteractive(name)
	if allowBackground {
		m.router.SetDefaultBackground(name)
	}
}

// SetDrainCheck installs a callback that reports whether axond is draining for self-upgrade.
func (m *Manager) SetDrainCheck(fn func() bool) {
	m.mu.Lock()
	m.drainCheck = fn
	m.mu.Unlock()
}

func (m *Manager) isDraining() bool {
	m.mu.RLock()
	fn := m.drainCheck
	m.mu.RUnlock()
	return fn != nil && fn()
}

// IsDraining reports whether the daemon is currently draining for a zero-loss upgrade.
func (m *Manager) IsDraining() bool {
	return m.isDraining()
}

// RunningSessionsForWorker counts sessions that currently have an active turn running on workerName.
func (m *Manager) RunningSessionsForWorker(workerName string) int {
	m.mu.RLock()
	slots := make([]*runtimeSlot, 0, len(m.slots))
	for _, sl := range m.slots {
		slots = append(slots, sl)
	}
	m.mu.RUnlock()

	count := 0
	for _, sl := range slots {
		sl.mu.Lock()
		if sl.running && sl.adapter == workerName {
			count++
		}
		sl.mu.Unlock()
	}
	return count
}

func (m *Manager) ListWorkers() []surface.WorkerInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]surface.WorkerInfo, 0, len(m.adapters))
	for _, a := range m.adapters {
		caps := a.Capabilities()
		info := surface.WorkerInfo{
			Name:                  a.Name(),
			SupportsACP:           caps.SupportsACP,
			SupportsResume:        caps.SupportsResume,
			SupportsNativeHandoff: caps.SupportsNativeHandoff,
			AllowBackground:       caps.AllowBackground,
		}
		if provider, ok := a.(worker.ModelCatalogProvider); ok {
			cat := provider.ModelCatalog()
			info.DefaultModel = cat.DefaultModel
			info.DefaultThinking = cat.DefaultThinking
			info.Models = cat.Models
			info.ThinkingLevels = cat.ThinkingLevels
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (m *Manager) ReplayEvents(ctx context.Context, sessionID string, afterSeq uint64) ([]core.CanonicalEvent, error) {
	slot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return nil, err
	}
	events, err := slot.log.Replay(afterSeq)
	if err != nil || len(events) == 0 {
		return events, err
	}
	needsEnrich := afterSeq == 0
	if !needsEnrich {
		for _, ev := range events {
			if ev.Type == core.EventSystemNotice {
				if outcome, _ := parseNoticeTurnOutcome(ev.Payload); outcome != TurnOutcomeNone {
					needsEnrich = true
					break
				}
			}
		}
	}
	if !needsEnrich {
		return events, nil
	}
	if sess, gErr := m.store.GetSession(ctx, sessionID); gErr == nil {
		cid := sess.ActiveWorker.NativeSessionID
		if cid == "" && strings.HasPrefix(sess.ExternalKey, "agy:") {
			cid = strings.TrimPrefix(sess.ExternalKey, "agy:")
		}
		if cid != "" {
			events = cli.EnrichAgyReplayedEvents(cid, events)
		}
		codexID := ""
		if sess.ActiveWorker.AdapterName == "codex" && sess.ActiveWorker.NativeSessionID != "" {
			codexID = sess.ActiveWorker.NativeSessionID
		} else if strings.HasPrefix(sess.ExternalKey, "codex:") {
			codexID = strings.TrimPrefix(sess.ExternalKey, "codex:")
		}
		if codexID != "" {
			events = cli.EnrichCodexReplayedMedia(codexID, events)
		}
	}
	return events, nil
}

// EditSessionEvent updates the text/markdown content of a user.message or worker.delta event
// in the session's event log and refreshes the session's updated timestamp.
func (m *Manager) EditSessionEvent(ctx context.Context, sessionID string, seq uint64, mergeSeqs []uint64, newText string) (core.CanonicalEvent, error) {
	sess, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return core.CanonicalEvent{}, err
	}
	slot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return core.CanonicalEvent{}, err
	}
	updated, err := slot.log.UpdateEventContent(seq, mergeSeqs, newText)
	if err != nil {
		return core.CanonicalEvent{}, err
	}
	sess.UpdatedAt = time.Now().UTC()
	_ = m.store.UpdateSession(ctx, sess)
	go m.IndexSessionTimeline(context.Background(), sessionID)
	return updated, nil
}

func (m *Manager) Close() error {
	m.closed.Store(true)
	if m.workerGrants != nil {
		m.workerGrants.RevokeAll()
	}
	m.stopIngestPipeline()
	m.stopWorldObserver()
	m.stopReplayWorkers()
	m.closeOnce.Do(func() {
		m.closeInternal()
	})
	m.stopSubagentIngestLoop()
	return nil
}

func (m *Manager) closeInternal() {
	m.mu.Lock()
	type slotEntry struct {
		id   string
		slot *runtimeSlot
	}
	slots := make([]slotEntry, 0, len(m.slots))
	for id, s := range m.slots {
		slots = append(slots, slotEntry{id: id, slot: s})
	}
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, entry := range slots {
		wg.Add(1)
		go func(entry slotEntry) {
			defer wg.Done()
			slot := entry.slot
			if slot == nil {
				return
			}
			slot.mu.Lock()
			wasRunning := slot.running
			adapterName := slot.adapter
			h := slot.handle
			slot.handle = nil
			slot.running = false
			slot.dispatching = false
			slot.activeRequestID = ""
			slot.phase = ""
			slot.activeTool = ""
			evLog := slot.log
			var pendingWaiters []*syncWaiterEntry
			for _, list := range slot.syncWaiters {
				pendingWaiters = append(pendingWaiters, list...)
			}
			slot.syncWaiters = nil
			slot.mu.Unlock()

			for _, w := range pendingWaiters {
				if w != nil && w.cancel != nil {
					w.cancel()
				}
			}

			if h != nil {
				_ = h.Close()
			}
			if wasRunning && evLog != nil {
				payload, _ := json.Marshal(map[string]string{
					"message": "服务端正在重启，当前执行已中断。发送「继续」即可基于已有上下文接着执行。",
					"outcome": "interrupted",
				})
				_, _ = evLog.Append(core.CanonicalEvent{
					SessionID: entry.id,
					Timestamp: time.Now().UTC(),
					Worker:    adapterName,
					Type:      core.EventSystemNotice,
					Payload:   payload,
				})
				if m.store != nil {
					if sess, err := m.store.GetSession(context.Background(), entry.id); err == nil {
						sess.Status = core.SessionIdle
						_ = m.store.UpdateSession(context.Background(), sess)
					}
				}
			}
			if evLog != nil {
				_ = evLog.Close()
			}
		}(entry)
	}

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
	}

	m.mu.RLock()
	adapters := make([]worker.WorkerAdapter, 0, len(m.adapters))
	for _, a := range m.adapters {
		adapters = append(adapters, a)
	}
	m.mu.RUnlock()

	var adapterWg sync.WaitGroup
	for _, a := range adapters {
		if c, ok := a.(io.Closer); ok {
			adapterWg.Add(1)
			go func(closer io.Closer) {
				defer adapterWg.Done()
				_ = closer.Close()
			}(c)
		}
	}
	adapterDone := make(chan struct{})
	go func() {
		adapterWg.Wait()
		close(adapterDone)
	}()
	select {
	case <-adapterDone:
	case <-time.After(3 * time.Second):
	}
}

func (m *Manager) appendAndPublish(slot *runtimeSlot, ev core.CanonicalEvent) (core.CanonicalEvent, error) {
	persisted, err := slot.log.Append(ev)
	if err != nil {
		return core.CanonicalEvent{}, err
	}
	m.bus.Publish(persisted)
	return persisted, nil
}

func (m *Manager) getAdapter(name string) (worker.WorkerAdapter, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.adapters[name]
	if !ok {
		return nil, fmt.Errorf("worker adapter %q is not registered", name)
	}
	return a, nil
}

func (m *Manager) getOrCreateSlot(sessionID string) (*runtimeSlot, error) {
	m.mu.RLock()
	if slot, ok := m.slots[sessionID]; ok {
		m.mu.RUnlock()
		return slot, nil
	}
	m.mu.RUnlock()

	evLog, err := core.OpenEventLog(filepath.Join(m.sessionDir(sessionID), "events.jsonl"))
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	if slot, ok := m.slots[sessionID]; ok {
		m.mu.Unlock()
		_ = evLog.Close()
		return slot, nil
	}
	slot := &runtimeSlot{
		log:            evLog,
		turnGeneration: 1,
	}
	m.slots[sessionID] = slot
	m.mu.Unlock()
	return slot, nil
}

func (m *Manager) sessionDir(sessionID string) string {
	return filepath.Join(m.dataDir, "sessions", sessionID)
}
