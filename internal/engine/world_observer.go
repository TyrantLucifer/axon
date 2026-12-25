package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/store"
)

const (
	worldObserverDebounce          = 30 * time.Second
	worldObserverSweepInterval     = 15 * time.Second
	worldObserverMaxVersionRetries = 3
)

const worldObserverSystemPrompt = `你是 Axon World Model 的后台语义观察员（SemanticObserver）。
根据给定的会话进展与同分区候选事项列表，提炼并归并结构化 Case 状态。
必须遵守以下铁律：
1. 严禁虚构不存在的 case_id，target_case_id 和 relations 中的 target_case_id 必须来自给定候选列表或留空。
2. 明确区分关系类型：
   - same_incident / same_root_cause：确认属于同一故障/同根因时可 merge_into 或建关系；
   - risk_cluster：同负责人/同资源组连续失败时，保持独立 Case 并建 risk_cluster 关系；
   - follow_up_of：话题群修复或衍生跟进任务指向原故障 Case。
3. 严格只输出一行合法 JSON，不要输出任何额外解释或代码块标记：
{"action":"update_existing|create_new|merge_into","target_case_id":"","kind":"incident|coding|rsi|group_topic|research|general","priority":"P0|P1|P2|P3","status":"open|investigating|waiting_user|resolved","title":"...","summary":"...","next_action":"...","entities":["..."],"fact":"...","relations":[{"target_case_id":"...","relation":"same_incident|same_root_cause|risk_cluster|follow_up_of|blocks|related","confidence":0.85,"evidence":"..."}]}`

// StartWorldModel idempotently backfills legacy history into the Canonical World Model
// and launches the asynchronous SemanticObserver loop.
func (m *Manager) StartWorldModel(ctx context.Context) {
	if m.store != nil {
		if n, err := m.store.BackfillWorldModel(ctx); err != nil {
			log.Printf("world model backfill failed: %v", err)
		} else if n > 0 {
			log.Printf("world model backfilled %d historical case(s)", n)
		}
	}

	m.worldObsMu.Lock()
	if m.closed.Load() || m.worldObsCancel != nil {
		m.worldObsMu.Unlock()
		return
	}
	if m.worldObsDirty == nil {
		m.worldObsDirty = make(map[string]time.Time)
	}
	if m.worldObsWake == nil {
		m.worldObsWake = make(chan struct{}, 1)
	}
	if m.worldObsSem == nil {
		m.worldObsSem = make(chan struct{}, 2)
	}
	if m.worldObsRunning == nil {
		m.worldObsRunning = make(map[string]bool)
	}
	obsCtx, cancel := context.WithCancel(ctx)
	m.worldObsCancel = cancel
	m.worldObsWg.Add(1)
	m.worldObsMu.Unlock()

	go m.worldObserverLoop(obsCtx)
	go func() {
		syncCtx, cancel := context.WithTimeout(obsCtx, 30*time.Second)
		defer cancel()
		_, _, _ = m.SyncKnowledgeIndex(syncCtx)
	}()
}

func (m *Manager) stopWorldObserver() {
	m.worldObsMu.Lock()
	cancel := m.worldObsCancel
	m.worldObsCancel = nil
	m.worldObsMu.Unlock()
	if cancel != nil {
		cancel()
	}
	done := make(chan struct{})
	go func() {
		m.worldObsWg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}

func (m *Manager) wakeWorldObserver() {
	m.worldObsMu.Lock()
	ch := m.worldObsWake
	m.worldObsMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

// NotifySessionObserved non-blockingly marks sessionID for asynchronous SemanticObserver processing.
// urgent=true schedules immediate observation; urgent=false coalesces updates with a 30s debounce.
func (m *Manager) NotifySessionObserved(sessionID string, urgent bool) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || m.closed.Load() {
		return
	}
	now := time.Now().UTC()
	dueAt := now
	if !urgent {
		dueAt = now.Add(worldObserverDebounce)
	}

	m.worldObsMu.Lock()
	if m.worldObsDirty == nil {
		m.worldObsDirty = make(map[string]time.Time)
	}
	if m.worldObsWake == nil {
		m.worldObsWake = make(chan struct{}, 1)
	}
	if existing, ok := m.worldObsDirty[sessionID]; !ok || dueAt.Before(existing) {
		m.worldObsDirty[sessionID] = dueAt
	}
	ch := m.worldObsWake
	m.worldObsMu.Unlock()

	select {
	case ch <- struct{}{}:
	default:
	}
}

// NotifyWorldSignal durably persists a non-JSONL domain signal (alert, decision outcome, external trigger)
// into world_pending_events and wakes the SemanticObserver immediately so zero events are lost.
func (m *Manager) NotifyWorldSignal(ctx context.Context, ev core.WorldPendingEvent) {
	if m.store == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ev.Zone = core.NormalizeWorldZone(ev.Zone)
	ev.Audience = core.NormalizeWorldAudience(ev.Audience)
	if strings.TrimSpace(ev.DedupeKey) == "" {
		ev.DedupeKey = fmt.Sprintf("sig:%s:%s:%d", strings.TrimSpace(ev.Kind), strings.TrimSpace(ev.SessionID), time.Now().UTC().UnixNano())
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	if _, err := m.store.EnqueueWorldPendingEvent(ctx, ev); err != nil {
		log.Printf("world signal enqueue (%s) failed: %v", ev.DedupeKey, err)
		return
	}
	m.wakeWorldObserver()
}

func (m *Manager) worldObserverLoop(ctx context.Context) {
	defer m.worldObsWg.Done()

	// Sweep any durable pending signals persisted prior to restart immediately on startup.
	m.drainWorldPendingEvents(ctx)

	timer := time.NewTimer(worldObserverSweepInterval)
	defer timer.Stop()

	resetTimer := func(d time.Duration) {
		if d < 10*time.Millisecond {
			d = 10 * time.Millisecond
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(d)
	}

	for {
		now := time.Now().UTC()
		ready, nextDelay := m.popReadyObservedSessions(now)
		for _, sid := range ready {
			select {
			case m.worldObsSem <- struct{}{}:
			case <-ctx.Done():
				m.unmarkObserverRunning(sid, true)
				return
			}
			m.worldObsWg.Add(1)
			go func(sessionID string) {
				defer m.worldObsWg.Done()
				defer func() { <-m.worldObsSem }()
				defer m.unmarkObserverRunning(sessionID, false)

				obsCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
				defer cancel()
				if err := m.observeSession(obsCtx, sessionID); err != nil && !errors.Is(err, context.Canceled) {
					log.Printf("world observer session %s: %v", sessionID, err)
				}
			}(sid)
		}

		// Drain durable non-JSONL pending events serially inside the loop.
		m.drainWorldPendingEvents(ctx)

		resetTimer(nextDelay)

		select {
		case <-ctx.Done():
			return
		case <-m.worldObsWake:
		case <-timer.C:
		}
	}
}

func (m *Manager) popReadyObservedSessions(now time.Time) ([]string, time.Duration) {
	m.worldObsMu.Lock()
	defer m.worldObsMu.Unlock()

	var ready []string
	nextDelay := worldObserverSweepInterval
	for sid, dueAt := range m.worldObsDirty {
		if m.worldObsRunning[sid] {
			continue
		}
		if !dueAt.After(now) {
			delete(m.worldObsDirty, sid)
			m.worldObsRunning[sid] = true
			ready = append(ready, sid)
			continue
		}
		wait := dueAt.Sub(now)
		if wait < nextDelay {
			nextDelay = wait
		}
	}
	return ready, nextDelay
}

func (m *Manager) unmarkObserverRunning(sessionID string, requeue bool) {
	m.worldObsMu.Lock()
	delete(m.worldObsRunning, sessionID)
	if requeue {
		if m.worldObsDirty == nil {
			m.worldObsDirty = make(map[string]time.Time)
		}
		m.worldObsDirty[sessionID] = time.Now().UTC()
	}
	_, hasMore := m.worldObsDirty[sessionID]
	m.worldObsMu.Unlock()
	if hasMore && !requeue {
		m.wakeWorldObserver()
	}
}

// canUseObserverUtilityLLM enforces Anti-Ban & Compliance Gate (P0-1):
// Background 24/7 SemanticObserver may ONLY invoke compliant pay-as-you-go / API channels
// (e.g. pi, HTTP API) and must NEVER invoke consumer subscription CLIs (codex/gemini/claude).
func (m *Manager) canUseObserverUtilityLLM(cfg core.UtilityConfig) bool {
	eng := strings.ToLower(strings.TrimSpace(cfg.Engine))
	if eng == "" {
		return false
	}
	// Anti-Ban hard blocklist for consumer subscription interactive CLIs.
	switch eng {
	case "codex", "claude", "gemini":
		return false
	}
	if m.GetRoutingPolicy().EngineTrustTier(eng) == routing.TrustTierPersonal {
		return false
	}

	m.mu.RLock()
	adapter, hasAdapter := m.adapters[eng]
	hasCustomRunner := m.utilityRunner != nil
	m.mu.RUnlock()

	if hasAdapter && !adapter.Capabilities().AllowBackground {
		return false
	}
	isPayAsYouGo := eng == "pi" ||
		eng == "http" || eng == "openai" || eng == "api" ||
		strings.HasPrefix(eng, "http://") || strings.HasPrefix(eng, "https://")
	if !isPayAsYouGo && !(hasAdapter && adapter.Capabilities().AllowBackground) {
		return false
	}
	// When no custom runner is injected (e.g. offline tests with only mock worker),
	// only invoke real CLI when the compliant engine is actually mounted.
	if !hasCustomRunner && !hasAdapter && !strings.HasPrefix(eng, "http://") && !strings.HasPrefix(eng, "https://") {
		return false
	}
	return true
}

func (m *Manager) resolveSessionAudience(ctx context.Context, sess core.Session, fallbackSurface string) (audience, sourceChatID, sourceSurface string) {
	audience = core.WorldAudiencePrivate
	sourceSurface = strings.TrimSpace(fallbackSurface)
	if sess.FeishuBinding != nil && strings.TrimSpace(sess.FeishuBinding.ChatID) != "" {
		sourceChatID = strings.TrimSpace(sess.FeishuBinding.ChatID)
		if sourceSurface == "" {
			sourceSurface = "feishu"
		}
		if strings.HasPrefix(strings.TrimSpace(sess.Title), "[群·") {
			audience = core.WorldAudiencePublicGroup
			return audience, sourceChatID, sourceSurface
		}
		if m.store != nil {
			if ws, ok, err := m.store.GetFeishuWorkspace(ctx, sourceChatID); err == nil && ok {
				if strings.EqualFold(ws.ChatMode, "group") {
					audience = core.WorldAudiencePublicGroup
				}
			}
		}
	}
	if audience == core.WorldAudiencePrivate && strings.HasPrefix(strings.TrimSpace(sess.Title), "[群·") {
		audience = core.WorldAudiencePublicGroup
	}
	if sourceSurface == "" {
		sourceSurface = "session"
	}
	return audience, sourceChatID, sourceSurface
}

type observerLLMRelation struct {
	TargetCaseID string  `json:"target_case_id"`
	Relation     string  `json:"relation"`
	Confidence   float64 `json:"confidence"`
	Evidence     string  `json:"evidence"`
}

type observerLLMOutput struct {
	Action       string                `json:"action"` // update_existing | create_new | merge_into
	TargetCaseID string                `json:"target_case_id"`
	Kind         string                `json:"kind"`
	Priority     string                `json:"priority"`
	Status       string                `json:"status"`
	Title        string                `json:"title"`
	Summary      string                `json:"summary"`
	NextAction   string                `json:"next_action"`
	Entities     []string              `json:"entities"`
	Fact         string                `json:"fact"`
	Relations    []observerLLMRelation `json:"relations"`
}

func parseObserverLLMJSON(raw string) (observerLLMOutput, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return observerLLMOutput{}, false
	}
	if idx := strings.Index(s, "{"); idx >= 0 {
		if end := strings.LastIndex(s, "}"); end > idx {
			s = s[idx : end+1]
		}
	}
	var out observerLLMOutput
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return observerLLMOutput{}, false
	}
	out.Action = strings.ToLower(strings.TrimSpace(out.Action))
	out.TargetCaseID = strings.TrimSpace(out.TargetCaseID)
	out.Title = strings.TrimSpace(out.Title)
	out.Summary = strings.TrimSpace(out.Summary)
	out.NextAction = strings.TrimSpace(out.NextAction)
	out.Fact = strings.TrimSpace(out.Fact)
	if out.Title == "" && out.Summary == "" && out.Fact == "" {
		return observerLLMOutput{}, false
	}
	return out, true
}

func (m *Manager) observeSession(ctx context.Context, sessionID string) error {
	if m.store == nil || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	sess, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	// Never turn the SuperBrain itself or imported read-only archive history into a World Case.
	if sess.IsSuper || strings.TrimSpace(sess.ExternalKey) != "" {
		return nil
	}

	cursor, err := m.store.GetObserverCursor(ctx, sessionID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		cursor = core.ObserverCursor{SessionID: sessionID, LastEventSeq: 0}
	}

	slot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return err
	}
	newEvents, err := slot.log.Replay(cursor.LastEventSeq)
	if err != nil || len(newEvents) == 0 {
		return err
	}

	var (
		maxSeq        = cursor.LastEventSeq
		lastUserText  string
		lastSurface   string
		lastOutcome   TurnOutcome
		lastEventTime time.Time
		hasSignal     bool
	)
	for _, ev := range newEvents {
		if ev.Seq > maxSeq {
			maxSeq = ev.Seq
		}
		if !ev.Timestamp.IsZero() && ev.Timestamp.After(lastEventTime) {
			lastEventTime = ev.Timestamp
		}
		switch ev.Type {
		case core.EventUserMessage:
			hasSignal = true
			if ev.SourceSurface != "" {
				lastSurface = ev.SourceSurface
			}
			var p map[string]any
			if json.Unmarshal(ev.Payload, &p) == nil {
				if txt := strings.TrimSpace(stringField(p, "text")); txt != "" {
					lastUserText = txt
				}
			}
		case core.EventWorkerDelta:
			hasSignal = true
		case core.EventSystemNotice:
			if out, _ := parseNoticeTurnOutcome(ev.Payload); out != TurnOutcomeNone {
				lastOutcome = out
				hasSignal = true
			}
		}
	}
	if maxSeq <= cursor.LastEventSeq || !hasSignal {
		return nil
	}
	if lastEventTime.IsZero() {
		lastEventTime = time.Now().UTC()
	}

	conclusion := extractFinalAssistantConclusion(newEvents, 800)
	// Prefer the deterministic sealed TurnOutcome when available so DecisionCard summaries,
	// delegation conclusions, and stripped intents flow directly into World Model without noise.
	if m.store != nil {
		if outs, oErr := m.store.ListTurnOutcomesForSession(ctx, sessionID, 1); oErr == nil && len(outs) > 0 {
			latestOut := outs[0]
			if latestOut.TerminalSeq > cursor.LastEventSeq {
				if latestOut.Empty {
					// Low-signal chitchat with no entities/deliverables: advance cursor without creating a zombie Case.
					if cursor.CaseID != "" {
						_ = m.store.UpsertObserverCursor(ctx, core.ObserverCursor{
							SessionID:    sessionID,
							LastEventSeq: maxSeq,
							CaseID:       cursor.CaseID,
							UpdatedAt:    time.Now().UTC(),
						})
					} else {
						_ = m.store.UpsertObserverCursor(ctx, core.ObserverCursor{
							SessionID:    sessionID,
							LastEventSeq: maxSeq,
							UpdatedAt:    time.Now().UTC(),
						})
					}
					return nil
				}
				if strings.TrimSpace(latestOut.Deliverable) != "" {
					conclusion = truncateRunes(latestOut.Deliverable, 800)
				}
				if strings.TrimSpace(latestOut.UserIntent) != "" {
					lastUserText = latestOut.UserIntent
				}
			}
		}
	}
	if conclusion == "" && lastUserText == "" && lastOutcome == TurnOutcomeNone {
		return nil
	}

	zone := core.NormalizeWorldZone(sess.Zone)
	audience, sourceChatID, sourceSurface := m.resolveSessionAudience(ctx, sess, lastSurface)

	// Strictly isolate candidate lookup by zone and audience (plus sourceChatID for public_group).
	candidates, _ := m.store.ListCases(ctx, core.CaseFilter{
		Zone:           zone,
		Audience:       audience,
		SourceChatID:   sourceChatID,
		IncludeClosed:  true,
		ClosedSinceHrs: 72,
		Limit:          20,
	})
	candByID := make(map[string]core.Case, len(candidates))
	for _, c := range candidates {
		candByID[c.ID] = c
	}

	// Resolve existing Case bound to this session (respecting zone & audience boundaries).
	var (
		existingCase core.Case
		hasExisting  bool
	)
	tryBindExisting := func(c core.Case) {
		if hasExisting {
			return
		}
		if c.Zone != zone || c.Audience != audience {
			return
		}
		if audience == core.WorldAudiencePublicGroup && (sourceChatID == "" || c.SourceChatID != sourceChatID) {
			return
		}
		existingCase = c
		hasExisting = true
	}
	if cursor.CaseID != "" {
		if c, gErr := m.store.GetCase(ctx, cursor.CaseID); gErr == nil {
			tryBindExisting(c)
		}
	}
	if !hasExisting {
		if c, gErr := m.store.GetCaseBySession(ctx, sessionID); gErr == nil {
			tryBindExisting(c)
		}
	}
	if !hasExisting {
		if c, gErr := m.store.GetCaseByFingerprint(ctx, zone, audience, sourceChatID, "session:"+sessionID); gErr == nil {
			tryBindExisting(c)
		}
	}

	// Attempt compliant Utility LLM semantic refinement, seamlessly degrading to deterministic rules.
	var (
		llmOut   observerLLMOutput
		usedLLM  bool
		mergeDst string
	)
	cfg := m.GetUtilityConfig()
	if m.canUseObserverUtilityLLM(cfg) {
		llmCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		runner := m.utilityRunner
		if runner == nil {
			runner = runEphemeralUtilityPrompt
		}
		raw, rErr := runner(llmCtx, cfg, worldObserverSystemPrompt, buildObserverUserPrompt(sess, zone, lastUserText, conclusion, lastOutcome, candidates))
		cancel()
		if rErr == nil {
			if parsed, ok := parseObserverLLMJSON(raw); ok {
				llmOut = parsed
				usedLLM = true
			}
		}
	}

	// Decide target Case ID and merge target strictly inside same-zone / same-audience candidate set.
	targetCaseID := ""
	if hasExisting {
		targetCaseID = existingCase.ID
	}
	if usedLLM && llmOut.TargetCaseID != "" {
		if cand, ok := candByID[llmOut.TargetCaseID]; ok {
			switch llmOut.Action {
			case "merge_into":
				if hasExisting && cand.ID != existingCase.ID {
					mergeDst = cand.ID
				} else {
					targetCaseID = cand.ID
					existingCase = cand
					hasExisting = true
				}
			case "update_existing":
				targetCaseID = cand.ID
				existingCase = cand
				hasExisting = true
			}
		}
	}

	factText := firstNonEmptyObserver(llmOut.Fact, conclusion, lastUserText, sess.Title)
	factText = truncateRunes(compactSpaces(factText), 400)
	if factText == "" {
		factText = "会话进展更新"
	}

	evKind := "progress"
	if !hasExisting {
		evKind = "created"
	} else if usedLLM && core.NormalizeCaseStatus(llmOut.Status) == core.CaseStatusResolved {
		evKind = "resolved"
	}

	var savedCase core.Case
	for attempt := 0; attempt < worldObserverMaxVersionRetries; attempt++ {
		var (
			target core.Case
			isNew  bool
		)
		if targetCaseID != "" {
			cur, gErr := m.store.GetCase(ctx, targetCaseID)
			if gErr == nil && cur.Zone == zone && cur.Audience == audience &&
				(audience != core.WorldAudiencePublicGroup || (sourceChatID != "" && cur.SourceChatID == sourceChatID)) {
				target = cur
				isNew = false
			} else if gErr != nil && !errors.Is(gErr, store.ErrNotFound) {
				return gErr
			} else {
				targetCaseID = ""
			}
		}
		if targetCaseID == "" {
			isNew = true
			target = core.Case{
				Zone:             zone,
				Kind:             inferSessionCaseKind(sess),
				Status:           inferSessionCaseStatus(sess, lastOutcome, core.CaseStatusOpen),
				Priority:         inferSessionPriority(sess),
				Title:            cleanSessionCaseTitle(sess, lastUserText),
				Summary:          truncateRunes(firstNonEmptyObserver(conclusion, lastUserText, sess.Title), 400),
				Fingerprint:      "session:" + sessionID,
				Entities:         inferSessionEntities(sess),
				PrimarySessionID: sessionID,
				SourceSurface:    sourceSurface,
				SourceChatID:     sourceChatID,
				Audience:         audience,
				CreatedAt:        lastEventTime,
				UpdatedAt:        lastEventTime,
				LastEventAt:      lastEventTime,
			}
		} else {
			target.LastEventAt = lastEventTime
			if target.PrimarySessionID == "" {
				target.PrimarySessionID = sessionID
			}
			if conclusion != "" {
				target.Summary = truncateRunes(compactSpaces(conclusion), 400)
			} else if target.Summary == "" && lastUserText != "" {
				target.Summary = truncateRunes(compactSpaces(lastUserText), 400)
			}
			target.Status = inferSessionCaseStatus(sess, lastOutcome, target.Status)
		}

		// Apply validated LLM refinements when available.
		// Never allow LLM to directly mint or lock waiting_user — waiting_user is derived strictly
		// from real pending DecisionCards so cases never become stuck in an absorbing state.
		if usedLLM {
			if llmOut.Kind != "" {
				target.Kind = core.NormalizeCaseKind(llmOut.Kind)
			}
			if llmOut.Priority != "" {
				target.Priority = core.NormalizePriority(llmOut.Priority)
			}
			if llmOut.Status != "" {
				proposed := core.NormalizeCaseStatus(llmOut.Status)
				if proposed == core.CaseStatusWaitingUser {
					proposed = core.CaseStatusOpen
				}
				// Preserve waiting_user ONLY if the case actually has pending decision cards right now.
				hasPending := false
				if target.ID != "" {
					if cnt, cErr := m.store.CountPendingDecisionsForCase(ctx, target.ID); cErr == nil && cnt > 0 {
						hasPending = true
					}
				}
				if !hasPending {
					target.Status = proposed
				}
			}
			if llmOut.Title != "" {
				target.Title = truncateRunes(llmOut.Title, 90)
			}
			if llmOut.Summary != "" {
				target.Summary = truncateRunes(llmOut.Summary, 400)
			}
			if llmOut.NextAction != "" {
				target.NextAction = truncateRunes(llmOut.NextAction, 200)
			}
			if len(llmOut.Entities) > 0 {
				target.Entities = append(append([]string(nil), target.Entities...), llmOut.Entities...)
			}
		}
		if target.Title == "" {
			target.Title = cleanSessionCaseTitle(sess, lastUserText)
		}
		// Authoritatively derive waiting_user strictly from real pending DecisionCards regardless of
		// whether LLM refinement ran, so active pending cards never lose waiting_user and zero-card
		// cases never get stuck in waiting_user.
		if target.ID != "" {
			if cnt, cErr := m.store.CountPendingDecisionsForCase(ctx, target.ID); cErr == nil && cnt > 0 {
				target.Status = core.CaseStatusWaitingUser
			} else if target.Status == core.CaseStatusWaitingUser {
				target.Status = core.CaseStatusOpen
			}
		}

		caseEv := core.CaseEvent{
			SessionID:  sessionID,
			EventSeq:   maxSeq,
			Source:     "semantic_observer",
			Kind:       evKind,
			Fact:       factText,
			OccurredAt: lastEventTime,
		}
		nextCursor := core.ObserverCursor{
			SessionID:    sessionID,
			LastEventSeq: maxSeq,
			CaseID:       target.ID,
			UpdatedAt:    time.Now().UTC(),
		}

		committed, txErr := m.store.ApplySessionObservationTx(ctx, target, isNew, []core.CaseEvent{caseEv}, nextCursor)
		if errors.Is(txErr, store.ErrVersionConflict) {
			if target.ID != "" {
				targetCaseID = target.ID
			}
			continue
		}
		if txErr != nil {
			return txErr
		}
		savedCase = committed
		break
	}
	if savedCase.ID == "" {
		return store.ErrVersionConflict
	}

	// Create any LLM-proposed relations strictly within validated same-zone / same-audience candidates.
	if usedLLM && len(llmOut.Relations) > 0 {
		for _, r := range llmOut.Relations {
			dstID := strings.TrimSpace(r.TargetCaseID)
			if dstID == "" || dstID == savedCase.ID {
				continue
			}
			if _, ok := candByID[dstID]; !ok {
				continue
			}
			conf := r.Confidence
			if conf <= 0 {
				conf = 0.8
			}
			_, _ = m.store.UpsertCaseRelation(ctx, core.CaseRelation{
				CaseID:       savedCase.ID,
				TargetCaseID: dstID,
				Relation:     core.NormalizeCaseRelationType(r.Relation),
				Confidence:   conf,
				Evidence:     truncateRunes(strings.TrimSpace(r.Evidence), 240),
				Confirmed:    false,
			})
		}
	}

	// Apply reversible merge if LLM requested merge_into another validated candidate.
	if mergeDst != "" && mergeDst != savedCase.ID {
		_ = m.store.MergeCases(ctx, savedCase.ID, mergeDst, core.CaseRelSameIncident, factText)
	}

	m.publishWorldUpdated(savedCase.Zone, savedCase.ID, "observed")
	return nil
}

func (m *Manager) drainWorldPendingEvents(ctx context.Context) {
	if m.store == nil {
		return
	}
	for batch := 0; batch < 5; batch++ {
		select {
		case <-ctx.Done():
			return
		default:
		}
		items, err := m.store.ListWorldPendingEvents(ctx, 20)
		if err != nil || len(items) == 0 {
			return
		}
		for _, item := range items {
			if err := m.processWorldPendingEvent(ctx, item); err != nil {
				log.Printf("world pending event %s (%s) retry later: %v", item.ID, item.DedupeKey, err)
				return
			}
			_ = m.store.DeleteWorldPendingEvent(ctx, item.ID)
		}
		if len(items) < 20 {
			return
		}
	}
}

type worldSignalPayload struct {
	CaseID        string   `json:"case_id"`
	Title         string   `json:"title"`
	Summary       string   `json:"summary"`
	Fact          string   `json:"fact"`
	NextAction    string   `json:"next_action"`
	Fingerprint   string   `json:"fingerprint"`
	Priority      string   `json:"priority"`
	Kind          string   `json:"kind"`
	Status        string   `json:"status"`
	Entities      []string `json:"entities"`
	SourceSurface string   `json:"source_surface"`
	PickedOption  string   `json:"picked_option"`
	PickedNote    string   `json:"picked_note"`
	Effect        string   `json:"effect"`
}

func (m *Manager) processWorldPendingEvent(ctx context.Context, ev core.WorldPendingEvent) error {
	var p worldSignalPayload
	if strings.TrimSpace(ev.PayloadJSON) != "" {
		_ = json.Unmarshal([]byte(ev.PayloadJSON), &p)
	}
	zone := core.NormalizeWorldZone(ev.Zone)
	audience := core.NormalizeWorldAudience(ev.Audience)
	chatID := strings.TrimSpace(ev.SourceChatID)
	if audience == core.WorldAudiencePublicGroup && chatID == "" {
		// Fail-closed: drop malformed public_group signal without chat_id rather than mixing into private cases.
		return nil
	}

	matchesBoundary := func(c core.Case) bool {
		if c.Zone != zone || c.Audience != audience {
			return false
		}
		if audience == core.WorldAudiencePublicGroup && c.SourceChatID != chatID {
			return false
		}
		return true
	}

	targetID := ""
	if strings.TrimSpace(p.CaseID) != "" {
		if c, err := m.store.GetCase(ctx, p.CaseID); err == nil && matchesBoundary(c) {
			targetID = c.ID
		}
	}
	if targetID == "" && strings.TrimSpace(ev.SessionID) != "" {
		if c, err := m.store.GetCaseBySession(ctx, ev.SessionID); err == nil && matchesBoundary(c) {
			targetID = c.ID
		}
	}
	if targetID == "" && strings.TrimSpace(p.Fingerprint) != "" {
		if c, err := m.store.GetCaseByFingerprint(ctx, zone, audience, chatID, p.Fingerprint); err == nil && matchesBoundary(c) {
			targetID = c.ID
		}
	}

	now := ev.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	fact := truncateRunes(compactSpaces(firstNonEmptyObserver(p.Fact, p.Summary, p.Title, ev.Kind)), 400)
	if ev.Kind == "decision_resolved" && (strings.TrimSpace(p.PickedOption) != "" || strings.TrimSpace(p.PickedNote) != "") {
		choice := strings.TrimSpace(p.PickedOption)
		note := strings.TrimSpace(p.PickedNote)
		fact = truncateRunes(compactSpaces(fmt.Sprintf("决策「%s」已选择：%s %s", strings.TrimSpace(p.Title), choice, note)), 400)
	}
	if fact == "" {
		fact = "收到世界模型事件"
	}
	evKind := strings.TrimSpace(ev.Kind)
	if evKind == "" {
		evKind = "progress"
	}

	var saved core.Case
	for attempt := 0; attempt < worldObserverMaxVersionRetries; attempt++ {
		var (
			target core.Case
			isNew  bool
		)
		if targetID != "" {
			cur, err := m.store.GetCase(ctx, targetID)
			if err == nil && matchesBoundary(cur) {
				target = cur
				isNew = false
			} else if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			} else {
				targetID = ""
			}
		}
		if targetID == "" {
			isNew = true
			caseKind := core.NormalizeCaseKind(p.Kind)
			if p.Kind == "" && evKind == "alert" {
				caseKind = core.CaseKindIncident
			}
			status := core.CaseStatusOpen
			if p.Status != "" {
				status = core.NormalizeCaseStatus(p.Status)
			} else if evKind == "decision_created" {
				status = core.CaseStatusWaitingUser
			}
			title := truncateRunes(firstNonEmptyObserver(p.Title, p.Summary, fact), 90)
			target = core.Case{
				Zone:             zone,
				Kind:             caseKind,
				Status:           status,
				Priority:         core.NormalizePriority(p.Priority),
				Title:            title,
				Summary:          truncateRunes(firstNonEmptyObserver(p.Summary, fact), 400),
				NextAction:       truncateRunes(p.NextAction, 200),
				Fingerprint:      strings.TrimSpace(p.Fingerprint),
				Entities:         p.Entities,
				PrimarySessionID: strings.TrimSpace(ev.SessionID),
				SourceSurface:    firstNonEmptyObserver(p.SourceSurface, ev.Source),
				SourceChatID:     chatID,
				Audience:         audience,
				CreatedAt:        now,
				UpdatedAt:        now,
				LastEventAt:      now,
			}
		} else {
			target.LastEventAt = now
			if p.Summary != "" {
				target.Summary = truncateRunes(p.Summary, 400)
			}
			if p.NextAction != "" {
				target.NextAction = truncateRunes(p.NextAction, 200)
			}
			if len(p.Entities) > 0 {
				target.Entities = append(append([]string(nil), target.Entities...), p.Entities...)
			}
			if p.Priority != "" && priorityRank(core.NormalizePriority(p.Priority)) < priorityRank(target.Priority) {
				target.Priority = core.NormalizePriority(p.Priority)
			}
			if p.Status != "" && !(evKind == "decision_created" && core.NormalizeCaseStatus(p.Status) == core.CaseStatusWaitingUser) {
				target.Status = core.NormalizeCaseStatus(p.Status)
			} else if evKind == "decision_created" {
				// Only flip to waiting_user if the Case still has pending decision cards (prevents out-of-order
				// decision_created from overwriting an already-acked/resolved Case).
				if pendingCnt, cErr := m.store.CountPendingDecisionsForCase(ctx, target.ID); cErr == nil && pendingCnt > 0 {
					target.Status = core.CaseStatusWaitingUser
				}
			} else if evKind == "decision_resolved" {
				// Exit waiting_user deterministically once no pending decision cards remain on this Case.
				if pendingCnt, cErr := m.store.CountPendingDecisionsForCase(ctx, target.ID); cErr == nil && pendingCnt == 0 {
					if strings.EqualFold(strings.TrimSpace(p.Effect), core.DecisionEffectExecute) {
						target.Status = core.CaseStatusInvestigating
					} else if target.Status == core.CaseStatusWaitingUser {
						target.Status = core.CaseStatusOpen
					}
				}
			}
		}

		caseEv := core.CaseEvent{
			SessionID:  strings.TrimSpace(ev.SessionID),
			DedupeKey:  ev.DedupeKey,
			Source:     firstNonEmptyObserver(ev.Source, "world_signal"),
			Kind:       evKind,
			Fact:       fact,
			OccurredAt: now,
		}
		committed, txErr := m.store.ApplySessionObservationTx(ctx, target, isNew, []core.CaseEvent{caseEv}, core.ObserverCursor{})
		if errors.Is(txErr, store.ErrVersionConflict) {
			if target.ID != "" {
				targetID = target.ID
			}
			continue
		}
		if txErr != nil {
			return txErr
		}
		saved = committed
		break
	}
	if saved.ID == "" {
		return store.ErrVersionConflict
	}
	m.publishWorldUpdated(saved.Zone, saved.ID, evKind)
	return nil
}

func (m *Manager) publishWorldUpdated(zone, caseID, action string) {
	if m.bus == nil {
		return
	}
	payload, _ := json.Marshal(map[string]any{
		"zone":    core.NormalizeWorldZone(zone),
		"case_id": caseID,
		"action":  action,
	})
	m.bus.Publish(core.CanonicalEvent{
		SessionID:     core.WildcardSession,
		Type:          core.EventWorldUpdated,
		SourceSurface: "world_model",
		Timestamp:     time.Now().UTC(),
		Payload:       payload,
	})
}

// enforceWorldReadZone verifies that an agent session calling World Model read APIs
// (identified via X-Axon-Session-ID) cannot cross its own compliance zone or TrustTier boundary.
func (m *Manager) enforceWorldReadZone(ctx context.Context, requestedZone string) (string, error) {
	callerSID := core.CallerSessionIDFromContext(ctx)
	if callerSID == "" || m.store == nil {
		return core.NormalizeWorldZone(requestedZone), nil
	}
	sess, err := m.store.GetSession(ctx, callerSID)
	if err != nil {
		return core.NormalizeWorldZone(requestedZone), nil
	}
	callerZone := core.NormalizeWorldZone(sess.Zone)
	targetZone := callerZone
	if strings.TrimSpace(requestedZone) != "" {
		targetZone = core.NormalizeWorldZone(requestedZone)
	}
	if callerZone == core.WorldZonePersonal && targetZone == core.WorldZoneCorp {
		return "", fmt.Errorf("personal session %q cannot read corp world cases", callerSID)
	}
	if targetZone == core.WorldZoneCorp && strings.TrimSpace(sess.ActiveWorker.AdapterName) != "" {
		pol := m.GetRoutingPolicy()
		if pol.GuardrailMode == routing.GuardrailStrict && pol.EngineTrustTier(sess.ActiveWorker.AdapterName) == routing.TrustTierPersonal {
			return "", fmt.Errorf("strict compliance: personal-tier worker %q cannot read corp world cases", sess.ActiveWorker.AdapterName)
		}
	}
	return targetZone, nil
}

// GetWorldOverview builds the Live World Board overview for the specified compliance zone.
func (m *Manager) GetWorldOverview(ctx context.Context, zone string) (core.WorldOverview, error) {
	if m.store == nil {
		return core.WorldOverview{}, fmt.Errorf("store not initialized")
	}
	normZone, err := m.enforceWorldReadZone(ctx, zone)
	if err != nil {
		return core.WorldOverview{}, err
	}
	cases, err := m.store.ListCases(ctx, core.CaseFilter{
		Zone:           normZone,
		IncludeClosed:  true,
		ClosedSinceHrs: 24,
		Limit:          100,
	})
	if err != nil {
		return core.WorldOverview{}, err
	}
	if cases == nil {
		cases = []core.Case{}
	}
	rels, err := m.store.ListZoneRelations(ctx, normZone, 80)
	if err != nil {
		return core.WorldOverview{}, err
	}
	if rels == nil {
		rels = []core.CaseRelation{}
	}

	var counts core.WorldCounts
	counts.Relations = len(rels)
	for _, c := range cases {
		switch c.Status {
		case core.CaseStatusWaitingUser:
			counts.Active++
			counts.WaitingUser++
		case core.CaseStatusInvestigating:
			counts.Active++
			counts.Investigating++
		case core.CaseStatusOpen:
			counts.Active++
			counts.Open++
		case core.CaseStatusResolved, core.CaseStatusArchived:
			counts.Resolved24h++
		}
	}

	pendingDecisions := []core.DecisionCard{}
	var recentRollovers []core.SuperRolloverSnapshot
	if superSess, sErr := m.store.FindSuperSessionByZone(ctx, normZone); sErr == nil {
		if decs, dErr := m.store.ListDecisionCards(ctx, superSess.ID, true, 30); dErr == nil && decs != nil {
			pendingDecisions = decs
		}
		if rovs, rErr := m.store.ListSuperRollovers(ctx, superSess.ID, 5); rErr == nil {
			recentRollovers = rovs
		}
	}

	return core.WorldOverview{
		Zone:             normZone,
		Counts:           counts,
		Cases:            cases,
		Relations:        rels,
		PendingDecisions: pendingDecisions,
		RecentRollovers:  recentRollovers,
		GeneratedAt:      time.Now().UTC(),
	}, nil
}

// ListWorldCases lists or searches World Cases under strict zone and audience filtering.
func (m *Manager) ListWorldCases(ctx context.Context, filter core.CaseFilter) ([]core.Case, error) {
	if m.store == nil {
		return nil, fmt.Errorf("store not initialized")
	}
	normZone, err := m.enforceWorldReadZone(ctx, filter.Zone)
	if err != nil {
		return nil, err
	}
	filter.Zone = normZone
	if strings.TrimSpace(filter.Query) == "" {
		return m.store.ListCases(ctx, filter)
	}
	hits, err := m.store.SearchCasesFTS(ctx, filter)
	if err != nil {
		return nil, err
	}
	if filter.Kind == "" && len(filter.Statuses) == 0 {
		return hits, nil
	}
	statusAllow := make(map[core.CaseStatus]bool, len(filter.Statuses))
	for _, st := range filter.Statuses {
		statusAllow[core.NormalizeCaseStatus(st)] = true
	}
	wantKind := core.NormalizeCaseKind(string(filter.Kind))
	filtered := make([]core.Case, 0, len(hits))
	for _, c := range hits {
		if filter.Kind != "" && c.Kind != wantKind {
			continue
		}
		if len(statusAllow) > 0 && !statusAllow[c.Status] {
			continue
		}
		filtered = append(filtered, c)
	}
	return filtered, nil
}

// GetWorldCaseDetail retrieves a single Case with its event timeline and relations.
func (m *Manager) GetWorldCaseDetail(ctx context.Context, caseID string) (core.CaseDetail, error) {
	if m.store == nil {
		return core.CaseDetail{}, fmt.Errorf("store not initialized")
	}
	detail, err := m.store.GetCaseDetail(ctx, caseID)
	if err != nil {
		return core.CaseDetail{}, err
	}
	if _, err := m.enforceWorldReadZone(ctx, detail.Case.Zone); err != nil {
		return core.CaseDetail{}, err
	}
	return detail, nil
}

// CreateWorldCase creates a new Case in the Canonical World Model and broadcasts an update.
func (m *Manager) CreateWorldCase(ctx context.Context, c core.Case) (core.Case, error) {
	if m.store == nil {
		return core.Case{}, fmt.Errorf("store not initialized")
	}
	c.Zone = core.NormalizeWorldZone(c.Zone)
	c.Audience = core.NormalizeWorldAudience(c.Audience)
	if c.Audience == core.WorldAudiencePublicGroup && strings.TrimSpace(c.SourceChatID) == "" {
		return core.Case{}, fmt.Errorf("public_group case requires source_chat_id")
	}
	if strings.TrimSpace(c.Title) == "" {
		c.Title = truncateRunes(strings.TrimSpace(c.Summary), 90)
	}
	if strings.TrimSpace(c.Title) == "" {
		return core.Case{}, fmt.Errorf("case title is required")
	}
	created, err := m.store.CreateCase(ctx, c)
	if err != nil {
		return core.Case{}, err
	}
	if fact := firstNonEmptyObserver(created.Summary, created.Title); fact != "" {
		_, _ = m.store.AppendCaseEvent(ctx, core.CaseEvent{
			CaseID:     created.ID,
			SessionID:  created.PrimarySessionID,
			DedupeKey:  "create:" + created.ID,
			Source:     firstNonEmptyObserver(created.SourceSurface, "world_api"),
			Kind:       "created",
			Fact:       truncateRunes(fact, 320),
			OccurredAt: created.CreatedAt,
		})
	}
	m.publishWorldUpdated(created.Zone, created.ID, "created")
	return created, nil
}

// ResolveWorldCase transitions a Case's status (defaulting to resolved) with optimistic-lock retry.
func (m *Manager) ResolveWorldCase(ctx context.Context, caseID string, status core.CaseStatus, note string) (core.Case, error) {
	if m.store == nil {
		return core.Case{}, fmt.Errorf("store not initialized")
	}
	if strings.TrimSpace(string(status)) == "" {
		status = core.CaseStatusResolved
	}
	normStatus := core.NormalizeCaseStatus(string(status))
	note = strings.TrimSpace(note)

	var updated core.Case
	var err error
	for attempt := 0; attempt < worldObserverMaxVersionRetries; attempt++ {
		cur, gErr := m.store.GetCase(ctx, caseID)
		if gErr != nil {
			return core.Case{}, gErr
		}
		now := time.Now().UTC()
		cur.Status = normStatus
		cur.LastEventAt = now
		if normStatus == core.CaseStatusResolved || normStatus == core.CaseStatusArchived {
			cur.ResolvedAt = &now
		} else {
			cur.ResolvedAt = nil
		}
		if note != "" && normStatus.IsActive() {
			cur.NextAction = truncateRunes(note, 200)
		}
		updated, err = m.store.UpdateCase(ctx, cur)
		if errors.Is(err, store.ErrVersionConflict) {
			continue
		}
		if err != nil {
			return core.Case{}, err
		}
		break
	}
	if err != nil {
		return core.Case{}, err
	}

	evKind := "progress"
	if normStatus == core.CaseStatusResolved || normStatus == core.CaseStatusArchived {
		evKind = "resolved"
	}
	fact := fmt.Sprintf("状态更新为 %s", normStatus)
	if note != "" {
		fact = fmt.Sprintf("状态更新为 %s：%s", normStatus, truncateRunes(note, 280))
	}
	_, _ = m.store.AppendCaseEvent(ctx, core.CaseEvent{
		CaseID:     updated.ID,
		Source:     "world_resolve",
		Kind:       evKind,
		Fact:       fact,
		OccurredAt: time.Now().UTC(),
	})
	m.publishWorldUpdated(updated.Zone, updated.ID, string(updated.Status))
	return updated, nil
}

// LinkWorldCases establishes a typed relation between two Cases in the same zone and compatible audience.
func (m *Manager) LinkWorldCases(ctx context.Context, caseID, targetCaseID string, rel core.CaseRelationType, evidence string) (core.CaseRelation, error) {
	if m.store == nil {
		return core.CaseRelation{}, fmt.Errorf("store not initialized")
	}
	created, err := m.store.UpsertCaseRelation(ctx, core.CaseRelation{
		CaseID:       caseID,
		TargetCaseID: targetCaseID,
		Relation:     rel,
		Confidence:   1.0,
		Evidence:     strings.TrimSpace(evidence),
		Confirmed:    true,
	})
	if err != nil {
		return core.CaseRelation{}, err
	}
	zone := core.WorldZoneCorp
	if src, gErr := m.store.GetCase(ctx, caseID); gErr == nil {
		zone = src.Zone
	}
	m.publishWorldUpdated(zone, caseID, "linked")
	return created, nil
}

// MergeWorldCases reversibly merges sourceCaseID into targetCaseID inside the same zone and audience.
func (m *Manager) MergeWorldCases(ctx context.Context, sourceCaseID, targetCaseID string, rel core.CaseRelationType, evidence string) error {
	if m.store == nil {
		return fmt.Errorf("store not initialized")
	}
	zone := core.WorldZoneCorp
	if dst, gErr := m.store.GetCase(ctx, targetCaseID); gErr == nil {
		zone = dst.Zone
	}
	if err := m.store.MergeCases(ctx, sourceCaseID, targetCaseID, rel, evidence); err != nil {
		return err
	}
	m.publishWorldUpdated(zone, targetCaseID, "merged")
	return nil
}

// AskWorldSession dispatches a follow-up question or nudge from the World control plane into any active session.
func (m *Manager) AskWorldSession(ctx context.Context, sessionID, question string) error {
	sessionID = strings.TrimSpace(sessionID)
	question = strings.TrimSpace(question)
	if sessionID == "" {
		return fmt.Errorf("session_id is required")
	}
	if question == "" {
		return fmt.Errorf("question must not be empty")
	}
	_, err := m.SendPromptWithMode(ctx, sessionID, "world_ask", question, "auto")
	return err
}

func buildObserverUserPrompt(sess core.Session, zone, lastUserText, conclusion string, outcome TurnOutcome, candidates []core.Case) string {
	var b strings.Builder
	fmt.Fprintf(&b, "会话 ID：%s\n分区：%s\n标题：%s\n预设：%s\n状态：%s（终态：%s）\n",
		sess.ID, zone, truncateRunes(sess.Title, 80), sess.AgentPresetID, sess.Status, outcome)
	if lastUserText != "" {
		fmt.Fprintf(&b, "\n【最新用户诉求】\n%s\n", truncateRunes(compactSpaces(lastUserText), 400))
	}
	if conclusion != "" {
		fmt.Fprintf(&b, "\n【最新助手结论】\n%s\n", truncateRunes(compactSpaces(conclusion), 800))
	}
	if len(candidates) > 0 {
		b.WriteString("\n【同分区候选 Case 列表】\n")
		for _, c := range candidates {
			fmt.Fprintf(&b, "- %s [%s|%s|%s] %s — %s\n",
				c.ID, c.Kind, c.Status, c.Priority,
				truncateRunes(c.Title, 70), truncateRunes(c.Summary, 120))
		}
	}
	return b.String()
}

func inferSessionCaseKind(sess core.Session) core.CaseKind {
	p := strings.ToLower(strings.TrimSpace(sess.AgentPresetID))
	c := strings.ToLower(strings.TrimSpace(string(sess.Category)))
	t := strings.ToLower(strings.TrimSpace(sess.Title))
	switch {
	case p == "rsi" || strings.Contains(t, "rsi"):
		return core.CaseKindRSI
	case p == "incident-triage" || c == "ops" || strings.Contains(t, "告警") || strings.Contains(t, "[p0") || strings.Contains(t, "[p1"):
		return core.CaseKindIncident
	case strings.HasPrefix(strings.TrimSpace(sess.Title), "[群·"):
		return core.CaseKindGroupTopic
	case c == "coding" || c == "debug" || p == "mr-reviewer" || sess.RepoPath != "" || sess.ProjectID != "":
		return core.CaseKindCoding
	case c == "research" || p == "architect":
		return core.CaseKindResearch
	default:
		return core.CaseKindGeneral
	}
}

func inferSessionPriority(sess core.Session) string {
	t := strings.ToUpper(strings.TrimSpace(sess.Title))
	switch {
	case strings.Contains(t, "[P0]"):
		return "P0"
	case strings.Contains(t, "[P1]"):
		return "P1"
	case strings.Contains(t, "[P3]"):
		return "P3"
	default:
		return "P2"
	}
}

func inferSessionCaseStatus(sess core.Session, outcome TurnOutcome, current core.CaseStatus) core.CaseStatus {
	if sess.Status == core.SessionArchived {
		return core.CaseStatusArchived
	}
	if sess.Status == core.SessionRunning {
		return core.CaseStatusInvestigating
	}
	if outcome == TurnOutcomeFailed {
		return core.CaseStatusInvestigating
	}
	if current == "" || current == core.CaseStatusWaitingUser {
		return core.CaseStatusOpen
	}
	return current
}

func cleanSessionCaseTitle(sess core.Session, lastUserText string) string {
	t := strings.TrimSpace(sess.Title)
	if t == "" || t == sess.ID || t == "新对话" || t == "未命名会话" {
		t = strings.TrimSpace(lastUserText)
	}
	if t == "" {
		t = sess.ID
	}
	return truncateRunes(compactSpaces(t), 90)
}

func inferSessionEntities(sess core.Session) []string {
	var out []string
	if sess.ProjectID != "" {
		out = append(out, sess.ProjectID)
	}
	if sess.AgentPresetID != "" {
		out = append(out, sess.AgentPresetID)
	}
	if len(sess.Tags) > 0 {
		out = append(out, sess.Tags...)
	}
	return out
}

func priorityRank(p string) int {
	switch strings.ToUpper(strings.TrimSpace(p)) {
	case "P0":
		return 0
	case "P1":
		return 1
	case "P2":
		return 2
	default:
		return 3
	}
}

func firstNonEmptyObserver(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
