package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

type todoController interface {
	ListTodos(ctx context.Context, statusFilter, projectID string) ([]core.TodoItem, error)
	GetTodo(ctx context.Context, id string) (core.TodoItem, error)
	CreateTodo(ctx context.Context, req core.TodoCreateRequest) (core.TodoItem, error)
	UpdateTodo(ctx context.Context, id string, patch core.TodoPatch) (core.TodoItem, error)
	DeleteTodo(ctx context.Context, id string) error
	SnoozeTodo(ctx context.Context, id string, nextAt time.Time) (core.TodoItem, error)
	StartSessionFromTodo(ctx context.Context, todoID, workerName string) (core.Session, core.TodoItem, error)
	ExtractAndCreateTodos(ctx context.Context, req core.TodoExtractRequest) ([]core.TodoItem, error)
	GetTodoReminderConfig() core.TodoReminderConfig
	UpdateTodoReminderConfig(next core.TodoReminderConfig) (core.TodoReminderConfig, error)
	SendTodoDigestNow(ctx context.Context) (int, error)
}

func (s *Server) handleTodos(w http.ResponseWriter, r *http.Request) {
	tc, ok := s.ctrl.(todoController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "todos not supported")
		return
	}
	switch r.Method {
	case http.MethodGet:
		statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
		projectID := strings.TrimSpace(r.URL.Query().Get("project_id"))
		items, err := tc.ListTodos(r.Context(), statusFilter, projectID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items":  items,
			"config": tc.GetTodoReminderConfig(),
		})

	case http.MethodPost:
		var req struct {
			Title           string            `json:"title"`
			Notes           string            `json:"notes,omitempty"`
			Status          core.TodoStatus   `json:"status,omitempty"`
			Priority        core.TodoPriority `json:"priority,omitempty"`
			ProjectID       string            `json:"project_id,omitempty"`
			DueAt           *time.Time        `json:"due_at,omitempty"`
			RemindAt        *time.Time        `json:"remind_at,omitempty"`
			SourceType      string            `json:"source_type,omitempty"`
			SourceRef       string            `json:"source_ref,omitempty"`
			SourceLabel     string            `json:"source_label,omitempty"`
			LinkedSessionID string            `json:"linked_session_id,omitempty"`
			SmartParse      bool              `json:"smart_parse,omitempty"`
			Context         string            `json:"context,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.SmartParse {
			created, err := tc.ExtractAndCreateTodos(r.Context(), core.TodoExtractRequest{
				Text:        req.Title,
				Context:     req.Context,
				SourceType:  req.SourceType,
				SourceRef:   req.SourceRef,
				SourceLabel: req.SourceLabel,
				ProjectID:   req.ProjectID,
			})
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{
				"items": created,
				"item":  created[0],
			})
			return
		}
		item, err := tc.CreateTodo(r.Context(), core.TodoCreateRequest{
			Title:           req.Title,
			Notes:           req.Notes,
			Status:          req.Status,
			Priority:        req.Priority,
			ProjectID:       req.ProjectID,
			DueAt:           req.DueAt,
			RemindAt:        req.RemindAt,
			SourceType:      req.SourceType,
			SourceRef:       req.SourceRef,
			SourceLabel:     req.SourceLabel,
			LinkedSessionID: req.LinkedSessionID,
		})
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, item)

	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleTodoConfig(w http.ResponseWriter, r *http.Request) {
	tc, ok := s.ctrl.(todoController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "todos not supported")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, tc.GetTodoReminderConfig())
	case http.MethodPut, http.MethodPost:
		var cfg core.TodoReminderConfig
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		updated, err := tc.UpdateTodoReminderConfig(cfg)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, updated)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleTodoDigestSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tc, ok := s.ctrl.(todoController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "todos not supported")
		return
	}
	count, err := tc.SendTodoDigestNow(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sent":  true,
		"count": count,
	})
}

func (s *Server) handleTodoSubroutes(w http.ResponseWriter, r *http.Request) {
	tc, ok := s.ctrl.(todoController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "todos not supported")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/todos/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeErr(w, http.StatusNotFound, "missing todo id")
		return
	}
	todoID := parts[0]

	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			item, err := tc.GetTodo(r.Context(), todoID)
			if err != nil {
				writeErr(w, http.StatusNotFound, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, item)
		case http.MethodPatch, http.MethodPut:
			var patch core.TodoPatch
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
				writeErr(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			updated, err := tc.UpdateTodo(r.Context(), todoID, patch)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, updated)
		case http.MethodDelete:
			if err := tc.DeleteTodo(r.Context(), todoID); err != nil {
				writeErr(w, http.StatusNotFound, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "id": todoID})
		default:
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}

	switch parts[1] {
	case "snooze":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Minutes  int        `json:"minutes,omitempty"`
			Preset   string     `json:"preset,omitempty"` // "1h" | "3h" | "tomorrow_10"
			RemindAt *time.Time `json:"remind_at,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		cfg := tc.GetTodoReminderConfig()
		loc, err := time.LoadLocation(cfg.EffectiveTimezone())
		if err != nil {
			loc = time.FixedZone("CST", 8*3600)
		}
		nowLocal := time.Now().In(loc)
		var target time.Time
		switch {
		case req.RemindAt != nil && !req.RemindAt.IsZero():
			target = req.RemindAt.UTC()
		case req.Minutes > 0:
			target = time.Now().UTC().Add(time.Duration(req.Minutes) * time.Minute)
		case req.Preset == "3h":
			target = time.Now().UTC().Add(3 * time.Hour)
		case req.Preset == "tomorrow_10":
			tmr := nowLocal.AddDate(0, 0, 1)
			target = time.Date(tmr.Year(), tmr.Month(), tmr.Day(), 10, 0, 0, 0, loc).UTC()
		default:
			target = time.Now().UTC().Add(1 * time.Hour)
		}
		updated, err := tc.SnoozeTodo(r.Context(), todoID, target)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, updated)

	case "start-session":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Worker string `json:"worker,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		sess, todo, err := tc.StartSessionFromTodo(r.Context(), todoID, req.Worker)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"session": sess,
			"todo":    todo,
		})

	default:
		writeErr(w, http.StatusNotFound, "unknown todo subroute")
	}
}
