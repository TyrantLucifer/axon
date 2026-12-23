package engine

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
)

// IndexSessionTimeline replays a session's event log and updates its FTS5 timeline index rows.
func (m *Manager) IndexSessionTimeline(ctx context.Context, sessionID string) {
	if m.store == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	slot, err := m.getOrCreateSlot(sessionID)
	if err != nil {
		return
	}
	events, err := slot.log.Replay(0)
	if err != nil {
		return
	}
	msgs := collapseEventsForTimeline(sessionID, events)
	_ = m.store.ReplaceSessionTimeline(ctx, sessionID, msgs)
}

// BackfillTimelineIndex indexes any existing sessions that have not yet been indexed into session_messages.
func (m *Manager) BackfillTimelineIndex(ctx context.Context) {
	if m.store == nil {
		return
	}
	sessions, err := m.store.ListSessions(ctx, 500)
	if err != nil || len(sessions) == 0 {
		return
	}
	indexed, _ := m.store.IndexedSessionCounts(ctx)
	for _, sess := range sessions {
		if ctx.Err() != nil {
			return
		}
		if indexed[sess.ID] > 0 {
			continue
		}
		m.IndexSessionTimeline(ctx, sess.ID)
	}
}

// SearchTimeline queries the SQLite FTS5 personal timeline index (auto-backfilling on first use if empty).
func (m *Manager) SearchTimeline(ctx context.Context, query, scope, sessionID string, limit, offset int) (core.TimelineSearchResult, error) {
	if m.store == nil {
		return core.TimelineSearchResult{Query: query, Scope: scope, Hits: []core.TimelineSearchHit{}}, nil
	}
	counts, err := m.store.IndexedSessionCounts(ctx)
	if err == nil && len(counts) == 0 {
		m.BackfillTimelineIndex(ctx)
	}
	return m.store.SearchTimeline(ctx, query, scope, sessionID, limit, offset)
}

// GetNotebookSnapshot aggregates live active tasks, pending alerts, and recent deliverables.
func (m *Manager) GetNotebookSnapshot(ctx context.Context) core.NotebookSnapshot {
	snap := core.NotebookSnapshot{
		GeneratedAt:        time.Now().UTC(),
		ActiveSessions:     []core.NotebookActiveSession{},
		RecentSessions:     []core.NotebookActiveSession{},
		PendingAlerts:      []core.InboxItem{},
		StalledAlerts:      m.ListStalledAlerts(),
		RecentDeliverables: []core.DeliverableItem{},
		UpcomingSchedules:  []core.NotebookScheduleItem{},
	}
	if m.store == nil {
		return snap
	}

	projNames := map[string]string{}
	if projs, err := m.store.ListProjects(ctx); err == nil {
		for _, p := range projs {
			projNames[p.ID] = p.Name
		}
	}

	if sessions, err := m.store.ListSessions(ctx, 100); err == nil {
		for _, sess := range sessions {
			rt := m.GetSessionRuntime(ctx, sess.ID)
			item := core.NotebookActiveSession{
				SessionID:   sess.ID,
				Title:       sess.Title,
				ProjectID:   sess.ProjectID,
				ProjectName: projNames[sess.ProjectID],
				Worker:      sess.ActiveWorker.AdapterName,
				Model:       sess.ActiveWorker.Model,
				Status:      string(sess.Status),
				Phase:       rt.Phase,
				ActiveTool:  rt.ActiveTool,
				StartedAt:   rt.StartedAt,
				QueueCount:  len(rt.Queue),
				UpdatedAt:   sess.UpdatedAt,
			}
			if rt.Running || sess.Status == core.SessionRunning {
				item.Status = "running"
				snap.ActiveSessions = append(snap.ActiveSessions, item)
			} else if len(snap.RecentSessions) < 6 {
				snap.RecentSessions = append(snap.RecentSessions, item)
			}
		}
	}

	if inbox, err := m.store.ListInboxItems(ctx, 20); err == nil {
		for _, it := range inbox {
			if it.Level == core.TriageP0 || it.Level == core.TriageP1 {
				snap.PendingAlerts = append(snap.PendingAlerts, it)
				if len(snap.PendingAlerts) >= 6 {
					break
				}
			}
		}
	}

	since := time.Now().UTC().Add(-72 * time.Hour)
	if deliv, err := m.store.ListRecentDeliverables(ctx, since, 10); err == nil {
		snap.RecentDeliverables = deliv
	}
	snap.ActiveDelegations = m.ListActiveDelegations(ctx)
	snap.PendingDecisions = m.ListAllPendingDecisions(ctx)
	if openTodos, err := m.store.ListTodos(ctx, "open", ""); err == nil {
		if len(openTodos) > 12 {
			openTodos = openTodos[:12]
		}
		snap.PendingTodos = openTodos
	}

	return snap
}

func collapseEventsForTimeline(sessionID string, events []core.CanonicalEvent) []store.TimelineMessage {
	var out []store.TimelineMessage
	var curAgent *store.TimelineMessage
	var curAgentBuf strings.Builder

	flushAgent := func() {
		if curAgent == nil {
			return
		}
		text := strings.TrimSpace(curAgentBuf.String())
		if text != "" {
			curAgent.Content = text
			out = append(out, *curAgent)
		}
		curAgent = nil
		curAgentBuf.Reset()
	}

	for _, ev := range events {
		switch ev.Type {
		case core.EventWorkerDelta:
			var p map[string]any
			if json.Unmarshal(ev.Payload, &p) != nil {
				continue
			}
			delta, _ := p["delta"].(string)
			if delta == "" {
				continue
			}
			w := ev.Worker
			if w == "" {
				w = "agent"
			}
			if curAgent != nil && curAgent.Worker == w {
				curAgentBuf.WriteString(delta)
				continue
			}
			flushAgent()
			curAgent = &store.TimelineMessage{
				SessionID: sessionID,
				Seq:       ev.Seq,
				Role:      "assistant",
				Worker:    w,
				Surface:   ev.SourceSurface,
				CreatedAt: ev.Timestamp,
			}
			curAgentBuf.WriteString(delta)

		case core.EventUserMessage:
			flushAgent()
			var p map[string]any
			if json.Unmarshal(ev.Payload, &p) != nil {
				continue
			}
			text, _ := p["text"].(string)
			text = strings.TrimSpace(text)
			if text == "" {
				if atts, ok := p["attachments"].([]any); ok && len(atts) > 0 {
					text = "[附件消息]"
				}
			}
			if text == "" {
				continue
			}
			out = append(out, store.TimelineMessage{
				SessionID: sessionID,
				Seq:       ev.Seq,
				Role:      "user",
				Worker:    ev.Worker,
				Surface:   ev.SourceSurface,
				Content:   text,
				CreatedAt: ev.Timestamp,
			})

		case core.EventWorkerMedia:
			flushAgent()
			var p map[string]any
			if json.Unmarshal(ev.Payload, &p) != nil {
				continue
			}
			mPath, _ := p["path"].(string)
			if strings.TrimSpace(mPath) == "" {
				continue
			}
			mKind, _ := p["kind"].(string)
			title, _ := p["title"].(string)
			out = append(out, store.TimelineMessage{
				SessionID: sessionID,
				Seq:       ev.Seq,
				Role:      "media",
				Worker:    ev.Worker,
				Surface:   ev.SourceSurface,
				Content:   title,
				MediaPath: strings.TrimSpace(mPath),
				MediaKind: strings.TrimSpace(mKind),
				CreatedAt: ev.Timestamp,
			})

		case core.EventWorkerSwitched:
			flushAgent()
		}
	}
	flushAgent()
	return out
}
