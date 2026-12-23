package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/routing"
)

// ForkSession creates an independent new session branched from sourceSessionID (optionally
// truncated at opts.UpToSeq). The forked session gets its own isolated git worktree, copied
// event history and attachments, a fresh native worker thread (never mutating the source's
// native thread), and a durable turn-coalesced handoff briefing so the next turn continues
// seamlessly even across daemon restarts.
func (m *Manager) ForkSession(ctx context.Context, sourceSessionID string, opts core.ForkSessionOptions) (core.Session, error) {
	sourceSessionID = strings.TrimSpace(sourceSessionID)
	if sourceSessionID == "" {
		return core.Session{}, fmt.Errorf("source session id must not be empty")
	}

	source, err := m.store.GetSession(ctx, sourceSessionID)
	if err != nil {
		return core.Session{}, err
	}

	forkID := newSessionID()
	targetWorker := strings.TrimSpace(opts.WorkerName)
	workerChanged := false
	if targetWorker == "" {
		targetWorker = strings.TrimSpace(source.ActiveWorker.AdapterName)
	} else if targetWorker != strings.TrimSpace(source.ActiveWorker.AdapterName) {
		workerChanged = true
	}

	sessionZone := strings.TrimSpace(source.Zone)
	if sessionZone == "" {
		sessionZone = m.defaultZone
	}

	decision, err := m.router.Resolve(ctx, core.RouteRequest{
		SessionID:  forkID,
		Zone:       sessionZone,
		WorkerName: targetWorker,
	})
	if err != nil {
		return core.Session{}, err
	}
	if decision.WorkerName != strings.TrimSpace(source.ActiveWorker.AdapterName) {
		workerChanged = true
	}

	// Read source events up to the requested fork point BEFORE mutating disk/DB so
	// strict compliance keyword checks also evaluate the actual history injected via HandoffContext.
	srcEvents, err := m.ReplayEvents(ctx, source.ID, 0)
	if err != nil {
		return core.Session{}, fmt.Errorf("replay source events: %w", err)
	}
	var (
		selectedEvents []core.CanonicalEvent
		actualForkSeq  uint64
	)
	for _, ev := range srcEvents {
		if opts.UpToSeq > 0 && ev.Seq > opts.UpToSeq {
			break
		}
		actualForkSeq = ev.Seq
		if ev.Type == core.EventApprovalRequested || ev.Type == core.EventApprovalResolved {
			continue
		}
		selectedEvents = append(selectedEvents, ev)
	}

	previewHistory := core.CompileForkContext(source, core.Session{ID: forkID}, selectedEvents, "", actualForkSeq, 24, 16000)

	evalProjZone := ""
	if strings.EqualFold(sessionZone, routing.ZoneCorp) {
		evalProjZone = routing.ZoneCorp
	}
	if evalRes := m.EvaluateRouting(ctx, routing.EvalRequest{
		ProjectID:      source.ProjectID,
		ProjectZone:    evalProjZone,
		CurrentZone:    sessionZone,
		ExplicitEngine: decision.WorkerName,
		PromptText:     previewHistory,
	}); evalRes.GuardAction == routing.GuardBlock {
		return core.Session{}, fmt.Errorf("%s", evalRes.GuardMessage)
	}

	nodeID := strings.TrimSpace(source.NodeID)
	isRemoteNode := nodeID != "" && nodeID != "local"
	if !isRemoteNode {
		if _, err := m.getAdapter(decision.WorkerName); err != nil {
			return core.Session{}, err
		}
	}

	model := strings.TrimSpace(opts.Model)
	thinking := strings.TrimSpace(opts.ThinkingLevel)
	if !workerChanged {
		if model == "" {
			model = source.ActiveWorker.Model
		}
		if thinking == "" {
			thinking = source.ActiveWorker.ThinkingLevel
		}
	}

	title := strings.TrimSpace(opts.Title)
	titleLocked := title != ""
	if title == "" {
		title = buildDefaultForkTitle(source.Title, source.ID)
	}

	// Provision isolated workspace / worktree(s) so edits in the fork never collide with source.
	wtBase := filepath.Join(m.dataDir, "worktrees")
	var (
		sessionMounts []core.WorkspaceMount
		repoPath      = source.RepoPath
		wtPath        string
		branch        string
	)
	var proj *core.Project
	if source.ProjectID != "" {
		if p, pErr := m.store.GetProject(ctx, source.ProjectID); pErr == nil {
			proj = &p
		}
	}

	if proj != nil && len(proj.EffectiveMounts()) > 0 {
		baseMounts := proj.EffectiveMounts()
		wtMode := proj.EffectiveWorktreeMode()
		sessionMounts, err = provisionForkMounts(ctx, baseMounts, wtBase, forkID, isRemoteNode || wtMode == "direct")
		if err != nil {
			return core.Session{}, err
		}
		repoPath = sessionMounts[0].Path
		wtPath = sessionMounts[0].EffectivePath()
		branch = sessionMounts[0].Branch
	} else if baseMounts := source.EffectiveMounts(); len(baseMounts) > 0 {
		sessionMounts, err = provisionForkMounts(ctx, baseMounts, wtBase, forkID, isRemoteNode)
		if err != nil {
			return core.Session{}, err
		}
		repoPath = sessionMounts[0].Path
		wtPath = sessionMounts[0].EffectivePath()
		branch = sessionMounts[0].Branch
	}

	srcAttachDir := filepath.Join(m.sessionDir(source.ID), "attachments")
	dstAttachDir := filepath.Join(m.sessionDir(forkID), "attachments")

	var (
		clonedEvents   = make([]core.CanonicalEvent, 0, len(selectedEvents))
		copiedUserMsgs int
	)
	for _, ev := range selectedEvents {
		cloned := cloneEventForFork(ev, forkID, srcAttachDir, dstAttachDir)
		if cloned.Type == core.EventUserMessage {
			copiedUserMsgs++
		}
		clonedEvents = append(clonedEvents, cloned)
	}

	sessNodeID := ""
	if isRemoteNode {
		sessNodeID = nodeID
	}

	now := time.Now().UTC()
	sess := core.Session{
		ID:                  forkID,
		ProjectID:           source.ProjectID,
		ProjectLocked:       source.ProjectLocked || source.ProjectID != "",
		NodeID:              sessNodeID,
		AgentPresetID:       source.AgentPresetID,
		ForkedFromSessionID: source.ID,
		ForkedAtSeq:         actualForkSeq,
		IsSuper:             false,
		Title:               title,
		TitleLocked:         titleLocked,
		SummaryTurnCount:    copiedUserMsgs,
		Category:            source.Category,
		Tags:                append([]string(nil), source.Tags...),
		CategoryLocked:      source.CategoryLocked,
		Pinned:              false,
		Status:              core.SessionIdle,
		Zone:                sessionZone,
		RepoPath:            repoPath,
		WorktreePath:        wtPath,
		Branch:              branch,
		Mounts:              sessionMounts,
		ActiveWorker: core.WorkerBinding{
			AdapterName:   decision.WorkerName,
			Model:         model,
			ThinkingLevel: thinking,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}

	if err := m.store.CreateSession(ctx, sess); err != nil {
		return core.Session{}, err
	}

	slot, err := m.getOrCreateSlot(forkID)
	if err != nil {
		return core.Session{}, err
	}

	if len(clonedEvents) > 0 {
		if _, err := slot.log.AppendBatch(clonedEvents); err != nil {
			return core.Session{}, fmt.Errorf("write forked events: %w", err)
		}
	}

	sourceLabel := strings.TrimSpace(source.Title)
	if sourceLabel == "" {
		sourceLabel = source.ID
	}
	noticeMsg := fmt.Sprintf("已从对话「%s」(%s) 分叉创建本会话", sourceLabel, source.ID)
	if opts.UpToSeq > 0 && actualForkSeq > 0 {
		noticeMsg = fmt.Sprintf("已从对话「%s」(%s) 第 #%d 条事件处分叉创建本会话", sourceLabel, source.ID, actualForkSeq)
	}
	noticePayload, _ := json.Marshal(map[string]any{
		"message":                noticeMsg,
		"forked_from_session_id": source.ID,
		"forked_at_seq":          actualForkSeq,
	})
	_, _ = m.appendAndPublish(slot, core.CanonicalEvent{
		SessionID: forkID,
		Type:      core.EventSystemNotice,
		Worker:    decision.WorkerName,
		Payload:   noticePayload,
	})

	// Build turn-coalesced fork handoff context and persist it for restart safety.
	resolvedMounts := m.resolveSessionMounts(ctx, sess)
	sessForHandoff := sess
	sessForHandoff.Mounts = resolvedMounts
	forkLogPath := filepath.Join(m.sessionDir(forkID), "events.jsonl")
	handoffMD := core.CompileForkContext(source, sessForHandoff, clonedEvents, forkLogPath, actualForkSeq, 24, 16000)
	if baseCtx := m.buildSessionBaseContext(ctx, sess, resolvedMounts); baseCtx != "" {
		handoffMD = baseCtx + "\n\n---\n\n" + handoffMD
	}
	_, _ = core.WriteHandoffFile(m.sessionDir(forkID), handoffMD)
	_, _ = core.WritePendingHandoffFile(m.sessionDir(forkID), handoffMD)

	slot.mu.Lock()
	slot.handoff = handoffMD
	slot.mu.Unlock()

	if copiedUserMsgs > 0 {
		sess.MessageCount = copiedUserMsgs
	}
	go m.IndexSessionTimeline(context.Background(), forkID)

	return sess, nil
}

func buildDefaultForkTitle(sourceTitle, sourceID string) string {
	base := strings.TrimSpace(sourceTitle)
	if base == "" {
		base = strings.TrimSpace(sourceID)
	}
	base = strings.TrimSuffix(base, " (Fork)")
	base = strings.TrimSpace(base)
	if base == "" {
		base = "新对话"
	}
	return truncateRunes(base, 42) + " (Fork)"
}

func provisionForkMounts(ctx context.Context, baseMounts []core.WorkspaceMount, wtBase, forkID string, direct bool) ([]core.WorkspaceMount, error) {
	mounts := make([]core.WorkspaceMount, 0, len(baseMounts))
	for i, mt := range baseMounts {
		sm := mt
		sm.WorktreePath = ""
		sm.Branch = ""
		if direct {
			sm.WorktreePath = mt.Path
		} else if len(baseMounts) == 1 {
			w, br, wErr := core.CreateWorktree(ctx, mt.Path, wtBase, forkID)
			if wErr != nil {
				return nil, wErr
			}
			sm.WorktreePath = w
			sm.Branch = br
		} else {
			slug := fmt.Sprintf("%02d-%s", i+1, sanitizeSegment(mt.Name, "repo"))
			w, br, wErr := core.CreateWorktreeInDir(ctx, mt.Path, filepath.Join(wtBase, forkID, slug), forkID+"-"+sanitizeSegment(mt.Name, fmt.Sprintf("m%d", i+1)))
			if wErr != nil {
				return nil, wErr
			}
			sm.WorktreePath = w
			sm.Branch = br
		}
		mounts = append(mounts, sm)
	}
	return mounts, nil
}

func cloneEventForFork(ev core.CanonicalEvent, forkID, srcAttachDir, dstAttachDir string) core.CanonicalEvent {
	cloned := core.CanonicalEvent{
		SessionID:     forkID,
		Type:          ev.Type,
		SourceSurface: ev.SourceSurface,
		Worker:        ev.Worker,
		Timestamp:     ev.Timestamp,
	}
	if len(ev.Payload) == 0 {
		return cloned
	}

	cp := make(json.RawMessage, len(ev.Payload))
	copy(cp, ev.Payload)
	cloned.Payload = cp

	switch ev.Type {
	case core.EventUserMessage:
		var m map[string]any
		if json.Unmarshal(cp, &m) == nil && m != nil {
			mutated := false
			if _, ok := m["delivery_id"]; ok {
				delete(m, "delivery_id")
				mutated = true
			}
			if rawAtts, ok := m["attachments"]; ok && rawAtts != nil {
				if attBytes, err := json.Marshal(rawAtts); err == nil {
					var atts []core.Attachment
					if json.Unmarshal(attBytes, &atts) == nil && len(atts) > 0 {
						attMutated := false
						for i := range atts {
							if newPath, copied := copyAttachmentForFork(atts[i].Path, srcAttachDir, dstAttachDir); copied {
								atts[i].Path = newPath
								attMutated = true
							}
						}
						if attMutated {
							m["attachments"] = atts
							mutated = true
						}
					}
				}
			}
			if mutated {
				if encoded, err := json.Marshal(m); err == nil {
					cloned.Payload = encoded
				}
			}
		}

	case core.EventDecisionCard:
		// Mark copied decision cards as non-pending so clicking options in a fork cannot mutate the original session's decision record.
		var m map[string]any
		if json.Unmarshal(cp, &m) == nil && m != nil {
			if st, _ := m["status"].(string); st == "" || st == "pending" {
				m["status"] = "dismissed"
				if encoded, err := json.Marshal(m); err == nil {
					cloned.Payload = encoded
				}
			}
		}

	case core.EventSubagentLifecycle:
		// Mark copied subagent lifecycle cards read-only so a forked session cannot act on the source session's child runs.
		var m map[string]any
		if json.Unmarshal(cp, &m) == nil && m != nil {
			m["read_only"] = true
			if encoded, err := json.Marshal(m); err == nil {
				cloned.Payload = encoded
			}
		}
	}

	return cloned
}

func copyAttachmentForFork(srcPath, srcAttachDir, dstAttachDir string) (string, bool) {
	srcPath = strings.TrimSpace(srcPath)
	if srcPath == "" || srcAttachDir == "" || dstAttachDir == "" {
		return srcPath, false
	}
	cleanSrc := filepath.Clean(srcPath)
	cleanDir := filepath.Clean(srcAttachDir)
	rel, err := filepath.Rel(cleanDir, cleanSrc)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return srcPath, false
	}
	dstPath := filepath.Join(dstAttachDir, rel)
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return srcPath, false
	}
	if _, err := os.Stat(dstPath); err == nil {
		return dstPath, true
	}
	// Prefer hardlink for O(1) zero-copy isolation; fall back to regular copy across filesystems.
	if err := os.Link(cleanSrc, dstPath); err == nil {
		return dstPath, true
	}
	in, err := os.Open(cleanSrc)
	if err != nil {
		return srcPath, false
	}
	defer in.Close()
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return srcPath, false
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dstPath)
		return srcPath, false
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dstPath)
		return srcPath, false
	}
	return dstPath, true
}
