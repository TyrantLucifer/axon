package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/surface"
)

type memoryLifecycleController interface {
	ListMemoryDetailed(ctx context.Context, query, view string) ([]surface.MemoryNote, core.MemoryStats, error)
	UpsertMemoryDetailed(ctx context.Context, req surface.UpsertMemoryRequest) error
	ArchiveMemory(ctx context.Context, topic, reason string) error
	RestoreMemory(ctx context.Context, topic string) error
	DeleteMemory(ctx context.Context, topic, status string) error
	ConsolidateMemory(ctx context.Context, trigger string, dryRun bool) (core.MemoryConsolidationResult, error)
}

func (s *Server) handleMemory(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query().Get("q")
		view := r.URL.Query().Get("view")
		if mc, ok := s.ctrl.(memoryLifecycleController); ok {
			notes, stats, err := mc.ListMemoryDetailed(r.Context(), q, view)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"notes": notes, "stats": stats})
			return
		}
		notes, err := s.ctrl.ListMemory(r.Context(), q)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"notes": notes})
	case http.MethodPost:
		var req surface.UpsertMemoryRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if mc, ok := s.ctrl.(memoryLifecycleController); ok {
			if err := mc.UpsertMemoryDetailed(r.Context(), req); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
		} else {
			if err := s.ctrl.UpsertMemory(r.Context(), req.Topic, req.Content); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "saved", "topic": req.Topic})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleMemorySubroutes(w http.ResponseWriter, r *http.Request) {
	mc, ok := s.ctrl.(memoryLifecycleController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "memory lifecycle operations not supported")
		return
	}
	rawSub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/memory/"), "/")
	if rawSub == "" {
		writeErr(w, http.StatusNotFound, "unknown memory subroute")
		return
	}

	switch rawSub {
	case "consolidate":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			DryRun bool `json:"dry_run"`
		}
		if r.Body != nil {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
				writeErr(w, http.StatusBadRequest, "invalid JSON body: dry_run must be a boolean")
				return
			}
		}
		trigger := "manual"
		if req.DryRun {
			trigger = "dry_run"
		}
		res, err := mc.ConsolidateMemory(r.Context(), trigger, req.DryRun)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "result": res})
			return
		}
		writeJSON(w, http.StatusOK, res)
		return

	case "archive":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Topic  string `json:"topic"`
			Reason string `json:"reason"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if err := mc.ArchiveMemory(r.Context(), req.Topic, req.Reason); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "archived", "topic": req.Topic})
		return

	case "restore":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Topic string `json:"topic"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if err := mc.RestoreMemory(r.Context(), req.Topic); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "restored", "topic": req.Topic})
		return
	}

	if r.Method == http.MethodDelete && !strings.Contains(rawSub, "/") {
		topic, err := url.PathUnescape(rawSub)
		if err != nil {
			topic = rawSub
		}
		status := strings.TrimSpace(r.URL.Query().Get("status"))
		if err := mc.DeleteMemory(r.Context(), topic, status); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "topic": topic})
		return
	}

	writeErr(w, http.StatusNotFound, "unknown memory subroute")
}

func (s *Server) handleInbox(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	items, err := s.ctrl.ListInbox(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleInboxSubroutes(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/inbox/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 1 && parts[0] == "poll" && r.Method == http.MethodPost {
		if s.feishuAdmin == nil {
			writeErr(w, http.StatusServiceUnavailable, "飞书监听未初始化")
			return
		}
		res, err := s.feishuAdmin.PollWatchlistNow(r.Context())
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		items, _ := s.ctrl.ListInbox(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{
			"poll":  res,
			"items": items,
		})
		return
	}
	if len(parts) == 1 && parts[0] == "dismiss-batch" {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			IDs []string `json:"ids"`
			All bool     `json:"all"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if !req.All {
			clean := make([]string, 0, len(req.IDs))
			for _, id := range req.IDs {
				if trimmed := strings.TrimSpace(id); trimmed != "" {
					clean = append(clean, trimmed)
				}
			}
			req.IDs = clean
			if len(req.IDs) == 0 {
				writeErr(w, http.StatusBadRequest, "ids or all=true is required")
				return
			}
		}
		if bd, ok := s.ctrl.(inboxBatchDismisser); ok {
			count, err := bd.DismissInboxBatch(r.Context(), req.IDs, req.All)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":    "dismissed",
				"dismissed": count,
			})
			return
		}
		targetIDs := req.IDs
		if req.All {
			items, err := s.ctrl.ListInbox(r.Context())
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			targetIDs = make([]string, 0, len(items))
			for _, it := range items {
				targetIDs = append(targetIDs, it.ID)
			}
		}
		count := 0
		for _, id := range targetIDs {
			if err := s.ctrl.DismissInbox(r.Context(), id); err == nil {
				count++
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":    "dismissed",
			"dismissed": count,
		})
		return
	}
	if len(parts) == 1 && parts[0] == "summarize-batch" {
		isum, ok := s.ctrl.(inboxBatchSummarizer)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "inbox summarization not supported")
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, isum.GetBatchInboxSummarizeStatus())
		case http.MethodPost:
			var req struct {
				Force bool `json:"force"`
				Limit int  `json:"limit"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			st, err := isum.StartBatchSummarizeInbox(r.Context(), req.Force, req.Limit)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusAccepted, st)
		default:
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}
	if len(parts) == 2 && parts[1] == "summarize" && r.Method == http.MethodPost {
		isum, ok := s.ctrl.(inboxItemSummarizer)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "inbox summarization not supported")
			return
		}
		updated, err := isum.SummarizeInboxItem(r.Context(), parts[0], true)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, updated)
		return
	}
	if len(parts) == 1 && parts[0] != "" && r.Method == http.MethodDelete {
		if err := s.ctrl.DismissInbox(r.Context(), parts[0]); err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "dismissed", "id": parts[0]})
		return
	}
	if len(parts) == 2 && parts[1] == "dispatch" && r.Method == http.MethodPost {
		var req struct {
			Worker   string `json:"worker"`
			RepoPath string `json:"repo_path"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		sess, err := s.ctrl.DispatchInbox(r.Context(), parts[0], req.Worker, req.RepoPath)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, sess)
		return
	}
	writeErr(w, http.StatusNotFound, "unknown inbox subroute")
}
