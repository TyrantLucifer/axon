package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/surface"
	"github.com/TyrantLucifer/axon/internal/worker"
)

func (m *Manager) ListSessions(ctx context.Context) ([]core.Session, error) {
	sessions, err := m.store.ListSessions(ctx, 0)
	if err != nil || len(sessions) == 0 {
		return sessions, err
	}
	m.hydrateSessionListMeta(ctx, sessions, false)
	return sessions, nil
}

// ListSessionsCompact returns a lightweight, optionally windowed session list for fast Web UI
// bootstrap & background refresh (omitting heavy Mounts arrays and bounding summary queries).
func (m *Manager) ListSessionsCompact(ctx context.Context, limit int, includeID string) ([]core.Session, int, error) {
	sessions, total, err := m.store.ListSessionsWindow(ctx, limit, includeID)
	if err != nil || len(sessions) == 0 {
		return sessions, total, err
	}
	m.hydrateSessionListMeta(ctx, sessions, true)
	return sessions, total, nil
}

func (m *Manager) hydrateSessionListMeta(ctx context.Context, sessions []core.Session, compact bool) {
	ids := make([]string, len(sessions))
	for i, s := range sessions {
		ids[i] = s.ID
	}
	if summaries, err := m.store.GetSummariesByIDs(ctx, ids); err == nil {
		for i := range sessions {
			if hit, ok := summaries[sessions[i].ID]; ok {
				sessions[i].Summary = compactSummary(hit.Summary, sessions[i].Title, 140)
			}
		}
	}
	msgCounts, idxErr := m.store.IndexedSessionCounts(ctx)
	indexOK := idxErr == nil
	now := time.Now().UTC()
	for i := range sessions {
		effCnt := m.resolveEffectiveMessageCount(sessions[i], msgCounts, indexOK)
		if effCnt > 0 {
			sessions[i].MessageCount = effCnt
		}
		if sessions[i].Category == "" && !sessions[i].IsSuper {
			cat, tags, _ := ClassifySessionByRules(sessions[i], effCnt, "", now, true)
			if cat != "" {
				sessions[i].Category = cat
			}
			if len(sessions[i].Tags) == 0 && len(tags) > 0 {
				sessions[i].Tags = tags
			}
		}
		if compact {
			// Sidebar never renders per-session mount lists; stripping them saves ~330 KB+ per payload.
			sessions[i].Mounts = nil
		}
	}
}

func (m *Manager) GetSession(ctx context.Context, sessionID string) (core.Session, error) {
	sess, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return sess, err
	}
	if summaries, err := m.store.GetSummariesByIDs(ctx, []string{sessionID}); err == nil {
		if hit, ok := summaries[sessionID]; ok {
			sess.Summary = compactSummary(hit.Summary, sess.Title, 140)
		}
	}
	if counts, err := m.store.IndexedSessionCounts(ctx); err == nil {
		if cnt := counts[sessionID]; cnt > 0 {
			sess.MessageCount = cnt
		}
	}
	return sess, nil
}

func (m *Manager) DeleteSession(ctx context.Context, sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || strings.ContainsAny(sessionID, `/\`) || strings.Contains(sessionID, "..") {
		return fmt.Errorf("invalid session id %q", sessionID)
	}

	m.mu.Lock()
	slot, hadSlot := m.slots[sessionID]
	delete(m.slots, sessionID)
	m.mu.Unlock()

	if hadSlot && slot != nil {
		slot.mu.Lock()
		h := slot.handle
		slot.handle = nil
		slot.adapter = ""
		slot.running = false
		slot.dispatching = false
		evLog := slot.log
		slot.mu.Unlock()
		if h != nil {
			_ = h.Close()
		}
		if evLog != nil {
			_ = evLog.Close()
		}
	}

	if err := m.store.DeleteSession(ctx, sessionID); err != nil {
		return err
	}
	m.RevokeSessionWorkerGrants(sessionID)
	if m.nativeSubLogs != nil {
		_ = m.nativeSubLogs.CloseSession(m.sessionDir(sessionID))
	}
	_ = m.store.DeleteSessionTimeline(ctx, sessionID)
	_ = os.RemoveAll(m.sessionDir(sessionID))
	return nil
}

func (m *Manager) CreateSession(ctx context.Context, title, repoPath, workerName string) (core.Session, error) {
	return m.CreateSessionInProject(ctx, "", title, repoPath, workerName)
}

func (m *Manager) CreateSessionInProject(ctx context.Context, projectID, title, repoPath, workerName string) (core.Session, error) {
	return m.createSessionInProjectWithZone(ctx, projectID, title, repoPath, workerName, "")
}

func (m *Manager) createSessionInProjectWithZone(ctx context.Context, projectID, title, repoPath, workerName, overrideZone string) (core.Session, error) {
	projectID = strings.TrimSpace(projectID)
	repoPath = expandUserPath(strings.TrimSpace(repoPath))
	workerName = strings.TrimSpace(workerName)
	overrideZone = strings.ToLower(strings.TrimSpace(overrideZone))

	var proj *core.Project
	if projectID != "" {
		p, err := m.store.GetProject(ctx, projectID)
		if err != nil {
			return core.Session{}, fmt.Errorf("project %q not found: %w", projectID, err)
		}
		proj = &p
		if repoPath == "" {
			repoPath = p.RepoPath
		}
		if workerName == "" {
			workerName = p.DefaultWorker
		}
	}

	sessionZone := m.defaultZone
	projZone := ""
	if proj != nil && strings.TrimSpace(proj.Zone) != "" {
		projZone = strings.TrimSpace(proj.Zone)
		sessionZone = projZone
	}
	// Preserve stricter inherited zone (e.g. corp parent delegating context to a preset).
	if overrideZone == "corp" || (overrideZone != "" && sessionZone != "corp") {
		sessionZone = overrideZone
	}

	id := newSessionID()
	if strings.TrimSpace(title) == "" {
		title = "新对话"
	}

	decision, err := m.router.Resolve(ctx, core.RouteRequest{
		SessionID:  id,
		Zone:       sessionZone,
		WorkerName: workerName,
	})
	if err != nil {
		return core.Session{}, err
	}
	evalProjZone := projZone
	if strings.EqualFold(sessionZone, routing.ZoneCorp) {
		evalProjZone = routing.ZoneCorp
	}
	if evalRes := m.EvaluateRouting(ctx, routing.EvalRequest{
		ProjectID:      projectID,
		ProjectZone:    evalProjZone,
		CurrentZone:    sessionZone,
		ExplicitEngine: decision.WorkerName,
	}); evalRes.GuardAction == routing.GuardBlock {
		return core.Session{}, fmt.Errorf("%s", evalRes.GuardMessage)
	}
	nodeID := ""
	if proj != nil {
		nodeID = strings.TrimSpace(proj.NodeID)
	}
	isRemoteNode := nodeID != "" && nodeID != "local"

	if !isRemoteNode {
		if _, err := m.getAdapter(decision.WorkerName); err != nil {
			return core.Session{}, err
		}
	}

	wtBase := filepath.Join(m.dataDir, "worktrees")
	var (
		sessionMounts []core.WorkspaceMount
		wtPath        string
		branch        string
	)
	if proj != nil && len(proj.EffectiveMounts()) > 0 {
		baseMounts := proj.EffectiveMounts()
		wtMode := proj.EffectiveWorktreeMode()
		sessionMounts = make([]core.WorkspaceMount, 0, len(baseMounts))
		for i, mt := range baseMounts {
			sm := mt
			if isRemoteNode || wtMode == "direct" {
				sm.WorktreePath = mt.Path
				sm.Branch = ""
			} else if len(baseMounts) == 1 {
				w, br, wErr := core.CreateWorktree(ctx, mt.Path, wtBase, id)
				if wErr != nil {
					return core.Session{}, wErr
				}
				sm.WorktreePath = w
				sm.Branch = br
			} else {
				slug := fmt.Sprintf("%02d-%s", i+1, sanitizeSegment(mt.Name, "repo"))
				w, br, wErr := core.CreateWorktreeInDir(ctx, mt.Path, filepath.Join(wtBase, id, slug), id+"-"+sanitizeSegment(mt.Name, fmt.Sprintf("m%d", i+1)))
				if wErr != nil {
					return core.Session{}, wErr
				}
				sm.WorktreePath = w
				sm.Branch = br
			}
			sessionMounts = append(sessionMounts, sm)
		}
		repoPath = sessionMounts[0].Path
		wtPath = sessionMounts[0].EffectivePath()
		branch = sessionMounts[0].Branch
	} else if repoPath != "" {
		if isRemoteNode {
			wtPath = repoPath
			branch = ""
		} else {
			var wErr error
			wtPath, branch, wErr = core.CreateWorktree(ctx, repoPath, wtBase, id)
			if wErr != nil {
				return core.Session{}, wErr
			}
		}
		sessionMounts = core.NormalizeMounts([]core.WorkspaceMount{{
			Path:         repoPath,
			WorktreePath: wtPath,
			Branch:       branch,
			Primary:      true,
		}}, repoPath)
	}

	sessNodeID := ""
	if isRemoteNode {
		sessNodeID = nodeID
	}

	now := time.Now().UTC()
	sess := core.Session{
		ID:            id,
		ProjectID:     projectID,
		ProjectLocked: projectID != "",
		NodeID:        sessNodeID,
		Title:         title,
		Status:        core.SessionIdle,
		Zone:          sessionZone,
		RepoPath:      repoPath,
		WorktreePath:  wtPath,
		Branch:        branch,
		Mounts:        sessionMounts,
		ActiveWorker: core.WorkerBinding{
			AdapterName: decision.WorkerName,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := m.store.CreateSession(ctx, sess); err != nil {
		return core.Session{}, err
	}

	slot, err := m.getOrCreateSlot(id)
	if err != nil {
		return core.Session{}, err
	}
	// Do not pre-populate slot.handoff here: CreateSessionWithOptions may attach AgentPresetID
	// immediately after this helper returns, and ensureWorkerRunning builds the unified
	// [Super, Preset, Project] base context on first worker start when handoff is empty.

	payload, _ := json.Marshal(map[string]string{
		"message": fmt.Sprintf("session created (worker=%s, zone=%s)", decision.WorkerName, sess.Zone),
	})
	_, _ = m.appendAndPublish(slot, core.CanonicalEvent{
		SessionID: id,
		Type:      core.EventSystemNotice,
		Worker:    decision.WorkerName,
		Payload:   payload,
	})
	return sess, nil
}

func (m *Manager) UpdateSessionWorkerConfig(ctx context.Context, sessionID, model, thinkingLevel string) (core.Session, error) {
	sess, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return core.Session{}, err
	}
	sess.ActiveWorker.Model = strings.TrimSpace(model)
	sess.ActiveWorker.ThinkingLevel = strings.TrimSpace(thinkingLevel)

	// If an idle worker handle is already open, close it (preserving NativeSessionID!)
	// so the very next turn starts with the newly selected model and thinking level.
	m.mu.RLock()
	slot := m.slots[sessionID]
	m.mu.RUnlock()
	if slot != nil {
		slot.mu.Lock()
		if slot.handle != nil && !slot.running {
			if nid := slot.handle.NativeSessionID(); nid != "" {
				sess.ActiveWorker.NativeSessionID = nid
			}
			_ = slot.handle.Close()
			slot.handle = nil
			slot.adapter = ""
			m.RevokeSessionWorkerGrants(sessionID)
		}
		slot.mu.Unlock()
	}

	if err := m.store.UpdateSession(ctx, sess); err != nil {
		return core.Session{}, err
	}
	return m.GetSession(ctx, sessionID)
}

func (m *Manager) SwitchWorker(ctx context.Context, sessionID, targetWorker string) error {
	sess, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}

	decision, err := m.router.Resolve(ctx, core.RouteRequest{
		SessionID:  sessionID,
		Zone:       sess.Zone,
		WorkerName: strings.TrimSpace(targetWorker),
	})
	if err != nil {
		return err
	}
	if evalRes := m.EvaluateRouting(ctx, routing.EvalRequest{
		ProjectID:      sess.ProjectID,
		CurrentZone:    sess.Zone,
		ExplicitEngine: decision.WorkerName,
	}); evalRes.GuardAction == routing.GuardBlock {
		return fmt.Errorf("%s", evalRes.GuardMessage)
	}
	if _, err := m.getAdapter(decision.WorkerName); err != nil {
		return err
	}

	slot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return err
	}

	fromWorker := strings.TrimSpace(sess.ActiveWorker.AdapterName)
	prevStoredNativeID := strings.TrimSpace(sess.ActiveWorker.NativeSessionID)
	prevHandleNativeID := ""

	slot.mu.Lock()
	if slot.handle != nil {
		prevHandleNativeID = strings.TrimSpace(slot.handle.NativeSessionID())
		_ = slot.handle.Close()
		slot.handle = nil
		slot.adapter = ""
	}
	slot.running = false
	slot.phase = ""
	slot.activeTool = ""
	slot.mu.Unlock()
	m.RevokeSessionWorkerGrants(sessionID)

	events, err := slot.log.Replay(0)
	if err != nil {
		return err
	}
	resolvedMounts := m.resolveSessionMounts(ctx, sess)
	diff, _ := core.CaptureMultiDiffSnapshot(ctx, resolvedMounts)
	sessForHandoff := sess
	sessForHandoff.Mounts = resolvedMounts
	// Evaluate base context (OneMemory catalog / World View) strictly under the TARGET worker's
	// trust tier so switching from a corp engine to a personal engine never leaks corp titles.
	sessForHandoff.ActiveWorker = core.WorkerBinding{
		AdapterName: decision.WorkerName,
	}
	handoffMD := core.CompileHandoff(sessForHandoff, events, diff, fromWorker, decision.WorkerName)
	if baseCtx := m.buildSessionBaseContext(ctx, sessForHandoff, resolvedMounts); baseCtx != "" {
		handoffMD = baseCtx + "\n\n---\n\n" + handoffMD
	}
	handoffPath, _ := core.WriteHandoffFile(m.sessionDir(sessionID), handoffMD)
	core.ClearPendingHandoffFile(m.sessionDir(sessionID))

	slot.mu.Lock()
	slot.handoff = handoffMD
	slot.mu.Unlock()

	sess.ActiveWorker = core.WorkerBinding{
		AdapterName: decision.WorkerName,
	}
	sess.Status = core.SessionIdle
	if err := m.store.UpdateSession(ctx, sess); err != nil {
		return err
	}
	// Tombstone the previous engine's native_session_id so background external session scans
	// never re-import the pre-switch portion of this Axon session as an incomplete duplicate.
	// Skip when the key equals sess.ExternalKey so already-adopted external sessions continue
	// receiving in-place incremental refreshes cleanly.
	if fromWorker != "" {
		ownExtKey := strings.TrimSpace(sess.ExternalKey)
		if prevStoredNativeID != "" {
			if key := fromWorker + ":" + prevStoredNativeID; key != ownExtKey {
				_ = m.store.DismissExternalKey(ctx, key)
			}
		}
		if prevHandleNativeID != "" && prevHandleNativeID != prevStoredNativeID {
			if key := fromWorker + ":" + prevHandleNativeID; key != ownExtKey {
				_ = m.store.DismissExternalKey(ctx, key)
			}
		}
	}

	payload, _ := json.Marshal(map[string]string{
		"from":         fromWorker,
		"to":           decision.WorkerName,
		"handoff_path": handoffPath,
	})
	_, err = m.appendAndPublish(slot, core.CanonicalEvent{
		SessionID: sessionID,
		Type:      core.EventWorkerSwitched,
		Worker:    decision.WorkerName,
		Payload:   payload,
	})
	return err
}

func (m *Manager) GetDiff(ctx context.Context, sessionID string) (core.DiffSnapshot, error) {
	sess, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return core.DiffSnapshot{}, err
	}
	mounts := m.resolveSessionMounts(ctx, sess)
	if len(mounts) == 0 {
		return core.CaptureDiffSnapshot(ctx, sess.WorktreePath)
	}
	return core.CaptureMultiDiffSnapshot(ctx, mounts)
}

// PrepareNativeHandoff pauses the daemon-managed worker handle and returns the exact native CLI resume command.
func (m *Manager) PrepareNativeHandoff(ctx context.Context, sessionID string) (surface.NativeHandoff, error) {
	sess, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return surface.NativeHandoff{}, err
	}
	adapter, err := m.getAdapter(sess.ActiveWorker.AdapterName)
	if err != nil {
		return surface.NativeHandoff{}, err
	}
	resumer, ok := adapter.(worker.NativeResumer)
	if !ok {
		return surface.NativeHandoff{}, fmt.Errorf("worker %q does not support native terminal handoff", adapter.Name())
	}

	slot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return surface.NativeHandoff{}, err
	}
	nativeID := sess.ActiveWorker.NativeSessionID
	slot.mu.Lock()
	if slot.handle != nil {
		if id := slot.handle.NativeSessionID(); id != "" {
			nativeID = id
		}
		_ = slot.handle.Close()
		slot.handle = nil
		slot.adapter = ""
	}
	slot.mu.Unlock()
	m.RevokeSessionWorkerGrants(sessionID)

	cmdSpec, err := resumer.NativeResumeCommand(sess.WorktreePath, nativeID)
	if err != nil {
		return surface.NativeHandoff{}, err
	}

	sess.Status = core.SessionPaused
	sess.ActiveWorker.NativeSessionID = nativeID
	_ = m.store.UpdateSession(ctx, sess)

	return surface.NativeHandoff{
		Workdir:         cmdSpec.Workdir,
		Adapter:         cmdSpec.Adapter,
		NativeSessionID: cmdSpec.NativeSessionID,
		Command:         cmdSpec.Command,
		Args:            cmdSpec.Args,
	}, nil
}

func newSessionID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("sess_%s_%s", time.Now().UTC().Format("20060102"), hex.EncodeToString(b[:]))
}
