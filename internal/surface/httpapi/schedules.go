package httpapi

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/scheduler"
)

func (s *Server) SetScheduler(svc *scheduler.Service) {
	s.scheduler = svc
}

func (s *Server) handleSchedules(w http.ResponseWriter, r *http.Request) {
	if s.scheduler == nil {
		writeErr(w, http.StatusServiceUnavailable, "定时任务服务未初始化")
		return
	}
	switch r.Method {
	case http.MethodGet:
		ov, err := s.scheduler.Overview(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, ov)
	case http.MethodPost:
		var req core.ScheduledTask
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		created, err := s.scheduler.CreateTask(r.Context(), req)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, created)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleScheduleSubroutes(w http.ResponseWriter, r *http.Request) {
	if s.scheduler == nil {
		writeErr(w, http.StatusServiceUnavailable, "定时任务服务未初始化")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/schedules/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}

	// POST /api/v1/schedules/preview
	if len(parts) == 1 && parts[0] == "preview" {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Kind     core.ScheduleKind `json:"kind"`
			CronExpr string            `json:"cron_expr"`
			RunAt    *time.Time        `json:"run_at"`
			Timezone string            `json:"timezone"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		writeJSON(w, http.StatusOK, s.scheduler.Preview(req.Kind, req.CronExpr, req.RunAt, req.Timezone))
		return
	}

	taskID := parts[0]

	// /api/v1/schedules/{id}
	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			task, err := s.scheduler.GetTask(r.Context(), taskID)
			if err != nil {
				writeErr(w, http.StatusNotFound, err.Error())
				return
			}
			runs, _ := s.scheduler.ListRuns(r.Context(), taskID, 30)
			writeJSON(w, http.StatusOK, map[string]any{
				"task": task,
				"runs": runs,
			})
		case http.MethodPut:
			var req core.ScheduledTask
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeErr(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			updated, err := s.scheduler.UpdateTask(r.Context(), taskID, req)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, updated)
		case http.MethodDelete:
			if err := s.scheduler.DeleteTask(r.Context(), taskID); err != nil {
				writeErr(w, http.StatusNotFound, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "id": taskID})
		default:
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}

	// /api/v1/schedules/{id}/{action}
	action := parts[1]
	switch action {
	case "toggle":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		updated, err := s.scheduler.ToggleTask(r.Context(), taskID, req.Enabled)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, updated)

	case "run":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Trigger string `json:"trigger"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if strings.TrimSpace(req.Trigger) == "" {
			req.Trigger = "manual"
		}
		run, err := s.scheduler.RunNow(r.Context(), taskID, req.Trigger)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, run)

	case "runs":
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 {
			limit = 30
		}
		runs, err := s.scheduler.ListRuns(r.Context(), taskID, limit)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"runs": runs})

	default:
		writeErr(w, http.StatusNotFound, "not found")
	}
}
