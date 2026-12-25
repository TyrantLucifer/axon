package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
)

type worldController interface {
	GetWorldOverview(ctx context.Context, zone string) (core.WorldOverview, error)
	ListWorldCases(ctx context.Context, filter core.CaseFilter) ([]core.Case, error)
	GetWorldCaseDetail(ctx context.Context, caseID string) (core.CaseDetail, error)
	CreateWorldCase(ctx context.Context, c core.Case) (core.Case, error)
	ResolveWorldCase(ctx context.Context, caseID string, status core.CaseStatus, note string) (core.Case, error)
	LinkWorldCases(ctx context.Context, caseID, targetCaseID string, rel core.CaseRelationType, evidence string) (core.CaseRelation, error)
	MergeWorldCases(ctx context.Context, sourceCaseID, targetCaseID string, rel core.CaseRelationType, evidence string) error
	AskWorldSession(ctx context.Context, sessionID, question string) error
	ListSuperRollovers(ctx context.Context, sessionID string, limit int) ([]core.SuperRolloverSnapshot, error)
	ReprocessSuperAgentV3Data(ctx context.Context, days int, staleDays int) (map[string]any, error)
}

func (s *Server) handleWorldSubroutes(w http.ResponseWriter, r *http.Request) {
	wc, ok := s.ctrl.(worldController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "world model not supported")
		return
	}
	if callerSID := strings.TrimSpace(r.Header.Get("X-Axon-Session-ID")); callerSID != "" {
		r = r.WithContext(core.WithCallerSessionID(r.Context(), callerSID))
	}

	sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/world/"), "/")
	switch sub {
	case "", "overview":
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		zone := strings.TrimSpace(r.URL.Query().Get("zone"))
		ov, err := wc.GetWorldOverview(r.Context(), zone)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, ov)
		return

	case "reprocess":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Days      int `json:"days,omitempty"`
			StaleDays int `json:"stale_days,omitempty"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		res, err := wc.ReprocessSuperAgentV3Data(r.Context(), req.Days, req.StaleDays)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
		return

	case "cases":
		switch r.Method {
		case http.MethodGet:
			q := r.URL.Query()
			filter := core.CaseFilter{
				Zone:  strings.TrimSpace(q.Get("zone")),
				Query: strings.TrimSpace(q.Get("q")),
			}
			if filter.Query == "" {
				filter.Query = strings.TrimSpace(q.Get("query"))
			}
			if kind := strings.TrimSpace(q.Get("kind")); kind != "" {
				filter.Kind = core.NormalizeCaseKind(kind)
			}
			if rawStatus := strings.TrimSpace(q.Get("status")); rawStatus != "" {
				switch strings.ToLower(rawStatus) {
				case "all":
					filter.IncludeClosed = true
				case "active":
					filter.IncludeClosed = false
				default:
					for _, part := range strings.Split(rawStatus, ",") {
						if st := strings.TrimSpace(part); st != "" {
							filter.Statuses = append(filter.Statuses, st)
						}
					}
				}
			}
			if ic := strings.ToLower(strings.TrimSpace(q.Get("include_closed"))); ic == "true" || ic == "1" {
				filter.IncludeClosed = true
			}
			if hrs, err := strconv.Atoi(strings.TrimSpace(q.Get("closed_since_hrs"))); err == nil && hrs > 0 {
				filter.ClosedSinceHrs = hrs
			}
			if lim, err := strconv.Atoi(strings.TrimSpace(q.Get("limit"))); err == nil && lim > 0 {
				filter.Limit = lim
			}
			cases, err := wc.ListWorldCases(r.Context(), filter)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			if cases == nil {
				cases = []core.Case{}
			}
			writeJSON(w, http.StatusOK, map[string]any{"cases": cases})

		case http.MethodPost:
			var req core.Case
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeErr(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			created, err := wc.CreateWorldCase(r.Context(), req)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusCreated, created)

		default:
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return

	case "cases/link":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			CaseID       string `json:"case_id"`
			TargetCaseID string `json:"target_case_id"`
			Relation     string `json:"relation"`
			Evidence     string `json:"evidence"`
		}
		if r.Body != nil {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
				writeErr(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
		}
		if strings.TrimSpace(req.CaseID) == "" || strings.TrimSpace(req.TargetCaseID) == "" {
			writeErr(w, http.StatusBadRequest, "case_id and target_case_id are required")
			return
		}
		rel, err := wc.LinkWorldCases(r.Context(), strings.TrimSpace(req.CaseID), strings.TrimSpace(req.TargetCaseID), core.NormalizeCaseRelationType(req.Relation), strings.TrimSpace(req.Evidence))
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, rel)
		return

	case "cases/merge":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			SourceCaseID string `json:"source_case_id"`
			TargetCaseID string `json:"target_case_id"`
			Relation     string `json:"relation"`
			Evidence     string `json:"evidence"`
		}
		if r.Body != nil {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
				writeErr(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
		}
		if strings.TrimSpace(req.SourceCaseID) == "" || strings.TrimSpace(req.TargetCaseID) == "" {
			writeErr(w, http.StatusBadRequest, "source_case_id and target_case_id are required")
			return
		}
		relType := core.CaseRelSameIncident
		if strings.TrimSpace(req.Relation) != "" {
			relType = core.NormalizeCaseRelationType(req.Relation)
		}
		if err := wc.MergeWorldCases(r.Context(), strings.TrimSpace(req.SourceCaseID), strings.TrimSpace(req.TargetCaseID), relType, strings.TrimSpace(req.Evidence)); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"status":         "merged",
			"source_case_id": strings.TrimSpace(req.SourceCaseID),
			"target_case_id": strings.TrimSpace(req.TargetCaseID),
		})
		return

	case "rollovers":
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		sessionID := strings.TrimSpace(r.URL.Query().Get("session_id"))
		limit := 20
		if lim, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit"))); err == nil && lim > 0 {
			limit = lim
		}
		rollovers, err := wc.ListSuperRollovers(r.Context(), sessionID, limit)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if rollovers == nil {
			rollovers = []core.SuperRolloverSnapshot{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"rollovers": rollovers})
		return
	}

	parts := strings.Split(sub, "/")
	if len(parts) == 2 && parts[0] == "cases" {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		detail, err := wc.GetWorldCaseDetail(r.Context(), parts[1])
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) || strings.Contains(strings.ToLower(err.Error()), "not found") {
				writeErr(w, http.StatusNotFound, err.Error())
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, detail)
		return
	}

	if len(parts) == 3 && parts[0] == "cases" && parts[2] == "resolve" {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Status string `json:"status"`
			Note   string `json:"note"`
		}
		if r.Body != nil {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
				writeErr(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
		}
		status := core.CaseStatusResolved
		if strings.TrimSpace(req.Status) != "" {
			status = core.NormalizeCaseStatus(req.Status)
		}
		updated, err := wc.ResolveWorldCase(r.Context(), parts[1], status, strings.TrimSpace(req.Note))
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) || strings.Contains(strings.ToLower(err.Error()), "not found") {
				writeErr(w, http.StatusNotFound, err.Error())
				return
			}
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, updated)
		return
	}

	if len(parts) == 3 && parts[0] == "sessions" && parts[2] == "ask" {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Question string `json:"question"`
		}
		if r.Body != nil {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
				writeErr(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
		}
		question := strings.TrimSpace(req.Question)
		if question == "" {
			writeErr(w, http.StatusBadRequest, "question is required")
			return
		}
		if err := wc.AskWorldSession(r.Context(), parts[1], question); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"status":     "sent",
			"session_id": parts[1],
		})
		return
	}

	writeErr(w, http.StatusNotFound, "unknown world endpoint")
}
