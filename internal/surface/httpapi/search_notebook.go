package httpapi

import (
	"context"
	"net/http"
	"sort"
	"strconv"

	"github.com/TyrantLucifer/axon/internal/core"
)

type timelineSearchController interface {
	SearchTimeline(ctx context.Context, query, scope, sessionID string, limit, offset int) (core.TimelineSearchResult, error)
}

type notebookController interface {
	GetNotebookSnapshot(ctx context.Context) core.NotebookSnapshot
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	sc, ok := s.ctrl.(timelineSearchController)
	if !ok {
		writeJSON(w, http.StatusOK, core.TimelineSearchResult{
			Query: r.URL.Query().Get("q"),
			Scope: r.URL.Query().Get("scope"),
			Hits:  []core.TimelineSearchHit{},
		})
		return
	}
	q := r.URL.Query().Get("q")
	scope := r.URL.Query().Get("scope")
	sessionID := r.URL.Query().Get("session_id")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))

	res, err := sc.SearchTimeline(r.Context(), q, scope, sessionID, limit, offset)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleNotebook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var snap core.NotebookSnapshot
	if nc, ok := s.ctrl.(notebookController); ok {
		snap = nc.GetNotebookSnapshot(r.Context())
	} else {
		snap = core.NotebookSnapshot{
			ActiveSessions:     []core.NotebookActiveSession{},
			RecentSessions:     []core.NotebookActiveSession{},
			PendingAlerts:      []core.InboxItem{},
			RecentDeliverables: []core.DeliverableItem{},
			UpcomingSchedules:  []core.NotebookScheduleItem{},
		}
	}

	if s.scheduler != nil {
		if ov, err := s.scheduler.Overview(r.Context()); err == nil {
			upcoming := make([]core.NotebookScheduleItem, 0, len(ov.Tasks))
			for _, t := range ov.Tasks {
				if !t.Enabled {
					continue
				}
				upcoming = append(upcoming, core.NotebookScheduleItem{
					ID:           t.ID,
					Name:         t.Name,
					Worker:       t.Worker,
					ScheduleDesc: t.ScheduleDesc,
					NextRunAt:    t.NextRunAt,
					LastStatus:   string(t.LastStatus),
				})
			}
			sort.Slice(upcoming, func(i, j int) bool {
				ti, tj := upcoming[i].NextRunAt, upcoming[j].NextRunAt
				if ti == nil && tj == nil {
					return upcoming[i].Name < upcoming[j].Name
				}
				if ti == nil {
					return false
				}
				if tj == nil {
					return true
				}
				return ti.Before(*tj)
			})
			if len(upcoming) > 5 {
				upcoming = upcoming[:5]
			}
			snap.UpcomingSchedules = upcoming
		}
	}

	writeJSON(w, http.StatusOK, snap)
}
