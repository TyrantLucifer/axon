package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/core"
)

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		compact := q.Get("compact") == "1" || strings.EqualFold(q.Get("compact"), "true")
		limit, _ := strconv.Atoi(q.Get("limit"))
		includeID := strings.TrimSpace(q.Get("include_id"))
		if (compact || limit > 0) && s.ctrl != nil {
			if cc, ok := s.ctrl.(sessionListCompactController); ok {
				sessions, total, err := cc.ListSessionsCompact(r.Context(), limit, includeID)
				if err != nil {
					writeErr(w, http.StatusInternalServerError, err.Error())
					return
				}
				if sessions == nil {
					sessions = []core.Session{}
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"sessions":    sessions,
					"total_count": total,
					"has_more":    len(sessions) < total,
				})
				return
			}
		}
		sessions, err := s.ctrl.ListSessions(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})

	case http.MethodPost:
		var req struct {
			ProjectID       string `json:"project_id"`
			NodeID          string `json:"node_id"`
			Title           string `json:"title"`
			RepoPath        string `json:"repo_path"`
			Worker          string `json:"worker"`
			Model           string `json:"model"`
			ThinkingLevel   string `json:"thinking_level"`
			AgentPresetID   string `json:"agent_preset_id"`
			ParentSessionID string `json:"parent_session_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		var (
			sess core.Session
			err  error
		)
		if ac, ok := s.ctrl.(agentPresetController); ok && (req.NodeID != "" || req.AgentPresetID != "" || req.Model != "" || req.ThinkingLevel != "" || req.ParentSessionID != "") {
			sess, err = ac.CreateSessionWithOptions(r.Context(), core.CreateSessionOptions{
				ProjectID:       req.ProjectID,
				NodeID:          req.NodeID,
				Title:           req.Title,
				RepoPath:        req.RepoPath,
				WorkerName:      req.Worker,
				Model:           req.Model,
				ThinkingLevel:   req.ThinkingLevel,
				AgentPresetID:   req.AgentPresetID,
				ParentSessionID: req.ParentSessionID,
			})
		} else {
			sess, err = s.ctrl.CreateSessionInProject(r.Context(), req.ProjectID, req.Title, req.RepoPath, req.Worker)
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, sess)

	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleSessionsBatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	oc, ok := s.ctrl.(sessionOrganizationController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "batch session management not supported")
		return
	}
	var req struct {
		Action     string   `json:"action"` // "archive" | "unarchive" | "delete" | "set_category" | "set_project"
		SessionIDs []string `json:"session_ids"`
		Category   string   `json:"category,omitempty"`
		ProjectID  string   `json:"project_id,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if len(req.SessionIDs) == 0 {
		writeErr(w, http.StatusBadRequest, "session_ids must not be empty")
		return
	}
	affected, deletedIDs, err := oc.BatchManageSessions(r.Context(), req.Action, req.SessionIDs, req.Category, req.ProjectID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.terms != nil {
		for _, id := range deletedIDs {
			s.terms.closeSession(id)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"action":   req.Action,
		"affected": affected,
	})
}

func (s *Server) handleSessionsClassifyBatch(w http.ResponseWriter, r *http.Request) {
	oc, ok := s.ctrl.(sessionOrganizationController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "session classification not supported")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, oc.GetBatchClassifyStatus())
	case http.MethodPost:
		var req struct {
			Mode               string `json:"mode,omitempty"` // "rules" | "ai" | "tags" | "categories"
			Force              bool   `json:"force,omitempty"`
			Limit              int    `json:"limit,omitempty"`
			AutoAssignProject  *bool  `json:"auto_assign_project,omitempty"`
			ConsolidateTags    *bool  `json:"consolidate_tags,omitempty"`
			ReinduceCategories *bool  `json:"reinduce_categories,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		autoAssign := true
		if req.AutoAssignProject != nil {
			autoAssign = *req.AutoAssignProject
		}
		consolidateTags := true
		if req.ConsolidateTags != nil {
			consolidateTags = *req.ConsolidateTags
		}
		reinduceCategories := false
		if req.ReinduceCategories != nil {
			reinduceCategories = *req.ReinduceCategories
		}
		var (
			st  core.BatchClassifyStatus
			err error
		)
		if pac, ok := s.ctrl.(sessionProjectAutoAssignController); ok {
			st, err = pac.StartBatchClassifyWithOptions(r.Context(), core.BatchClassifyOptions{
				Mode:               req.Mode,
				Force:              req.Force,
				Limit:              req.Limit,
				AutoAssignProject:  autoAssign,
				ConsolidateTags:    consolidateTags,
				ReinduceCategories: reinduceCategories,
			})
		} else {
			st, err = oc.StartBatchClassify(r.Context(), req.Mode, req.Force, req.Limit)
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		code := http.StatusOK
		if st.Running {
			code = http.StatusAccepted
		}
		writeJSON(w, code, st)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleSessionsClassifyUndoProjects(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	pac, ok := s.ctrl.(sessionProjectAutoAssignController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "undo auto project assignment not supported")
		return
	}
	reverted, err := pac.UndoLastAutoProjectAssign(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"reverted": reverted,
	})
}

func (s *Server) handleSessionsClassifyUndoTags(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tc, ok := s.ctrl.(sessionTagConsolidationController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "undo tag consolidation not supported")
		return
	}
	reverted, err := tc.UndoLastTagConsolidation(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"reverted": reverted,
	})
}

func (s *Server) handleSessionSubroutes(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/sessions/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeErr(w, http.StatusNotFound, "missing session id")
		return
	}
	sessionID := parts[0]

	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			sess, err := s.ctrl.GetSession(r.Context(), sessionID)
			if err != nil {
				writeErr(w, http.StatusNotFound, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, sess)
		case http.MethodPatch:
			var patch core.SessionPatch
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
				writeErr(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			if oc, ok := s.ctrl.(sessionOrganizationController); ok {
				updated, err := oc.PatchSession(r.Context(), sessionID, patch)
				if err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				writeJSON(w, http.StatusOK, updated)
				return
			}
			uc, ok := s.ctrl.(utilityController)
			if !ok || patch.Title == nil {
				writeErr(w, http.StatusNotImplemented, "session update not supported")
				return
			}
			updated, err := uc.RenameSession(r.Context(), sessionID, *patch.Title)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, updated)
		case http.MethodDelete:
			if s.terms != nil {
				s.terms.closeSession(sessionID)
			}
			if err := s.ctrl.DeleteSession(r.Context(), sessionID); err != nil {
				writeErr(w, http.StatusNotFound, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "id": sessionID})
		default:
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}

	switch parts[1] {
	case "events":
		if len(parts) == 3 && (r.Method == http.MethodPatch || r.Method == http.MethodPut) {
			ec, ok := s.ctrl.(eventEditController)
			if !ok {
				writeErr(w, http.StatusNotImplemented, "event editing not supported")
				return
			}
			seq, err := strconv.ParseUint(parts[2], 10, 64)
			if err != nil || seq == 0 {
				writeErr(w, http.StatusBadRequest, "invalid event seq")
				return
			}
			var req struct {
				Text      string   `json:"text"`
				MergeSeqs []uint64 `json:"merge_seqs,omitempty"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeErr(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			updated, err := ec.EditSessionEvent(r.Context(), sessionID, seq, req.MergeSeqs, req.Text)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"event": updated})
			return
		}
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		q := r.URL.Query()
		afterSeq, _ := strconv.ParseUint(q.Get("after_seq"), 10, 64)
		beforeSeq, _ := strconv.ParseUint(q.Get("before_seq"), 10, 64)
		aroundSeq, _ := strconv.ParseUint(q.Get("around_seq"), 10, 64)
		tail, _ := strconv.Atoi(q.Get("tail"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		compact := q.Get("compact") == "1" || strings.EqualFold(q.Get("compact"), "true")
		includeTurnIndex := q.Get("include_turn_index") == "1" || strings.EqualFold(q.Get("include_turn_index"), "true")

		events, err := s.ctrl.ReplayEvents(r.Context(), sessionID, afterSeq)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		runtimeState := s.ctrl.GetSessionRuntime(r.Context(), sessionID)

		useProjection := compact || tail > 0 || beforeSeq > 0 || aroundSeq > 0 || includeTurnIndex
		if !useProjection {
			writeJSON(w, http.StatusOK, map[string]any{
				"events":  events,
				"runtime": runtimeState,
			})
			return
		}

		if afterSeq > 0 {
			latestSeq := afterSeq
			if len(events) > 0 {
				latestSeq = events[len(events)-1].Seq
			}
			out := events
			if compact {
				out = core.CompactEvents(events)
			} else if out == nil {
				out = []core.CanonicalEvent{}
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"events":           out,
				"runtime":          runtimeState,
				"latest_seq":       latestSeq,
				"total_events":     len(events),
				"compacted_events": len(out),
			})
			return
		}

		window := core.ProjectEventWindow(events, core.EventWindowOptions{
			Compact:          compact,
			Tail:             tail,
			BeforeSeq:        beforeSeq,
			AroundSeq:        aroundSeq,
			Limit:            limit,
			IncludeTurnIndex: includeTurnIndex,
		})
		resp := map[string]any{
			"events":           window.Events,
			"runtime":          runtimeState,
			"latest_seq":       window.LatestSeq,
			"oldest_seq":       window.OldestSeq,
			"has_more_before":  window.HasMoreBefore,
			"has_more_after":   window.HasMoreAfter,
			"total_events":     window.TotalEvents,
			"compacted_events": window.CompactedEvents,
		}
		if includeTurnIndex {
			if window.TurnIndex == nil {
				resp["turn_index"] = []core.TurnIndexItem{}
			} else {
				resp["turn_index"] = window.TurnIndex
			}
		}
		writeJSON(w, http.StatusOK, resp)

	case "retry-stalled":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		dc, ok := s.ctrl.(dreamWatchdogController)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "watchdog retry not supported")
			return
		}
		if err := dc.RetryStalledSession(r.Context(), sessionID, "web"); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "retrying", "session_id": sessionID})

	case "summarize":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		uc, ok := s.ctrl.(utilityController)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "session summarize not supported")
			return
		}
		updated, err := uc.SummarizeSession(r.Context(), sessionID, true)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, updated)

	case "fork":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		fc, ok := s.ctrl.(sessionForkController)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "session fork not supported")
			return
		}
		var opts core.ForkSessionOptions
		if r.Body != nil {
			if err := json.NewDecoder(r.Body).Decode(&opts); err != nil && !errors.Is(err, io.EOF) {
				writeErr(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
		}
		forked, err := fc.ForkSession(r.Context(), sessionID, opts)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, forked)

	case "usage":
		s.handleSessionUsage(w, r, sessionID)

	case "stream":
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleSSEStream(w, r, sessionID)

	case "prompt":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Text            string            `json:"text"`
			Surface         string            `json:"surface"`
			Mode            string            `json:"mode"` // "auto" | "queue" | "interrupt"
			QuoteDecisionID string            `json:"quote_decision_id,omitempty"`
			Attachments     []core.Attachment `json:"attachments,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.Surface == "" {
			req.Surface = "web"
		}
		// Command Kernel interception using server-verified principal (never trusting client req.Surface).
		commandEscaped := false
		if strings.HasPrefix(strings.TrimSpace(req.Text), `\/`) {
			req.Text = strings.TrimSpace(req.Text)[1:]
			commandEscaped = true
		} else if s.cmdReg != nil && strings.TrimSpace(req.Text) != "" {
			cmdReq := s.buildHTTPCommandRequest(r, sessionID)
			cmdRes := s.cmdReg.Execute(r.Context(), cmdReq, req.Text)
			switch cmdRes.Status {
			case command.MatchMatched:
				writeJSON(w, http.StatusOK, map[string]any{
					"status":  "command_executed",
					"command": cmdRes,
				})
				return
			case command.MatchDenied:
				writeErr(w, http.StatusForbidden, cmdRes.Message)
				return
			case command.MatchInvalid:
				writeErr(w, http.StatusBadRequest, cmdRes.Message)
				return
			}
		}
		// Unified inline preset mention (`@rsi [task]`, `@review [task]`, ...) & `/delegate @preset [task]`.
		if !commandEscaped {
			if idg, ok := s.ctrl.(inlinePresetDelegator); ok {
				dlg, handled, cleanText, dErr := idg.TryInlinePresetDelegate(r.Context(), sessionID, req.Surface, req.Text, req.Attachments, "")
				if handled {
					if dErr != nil {
						writeErr(w, http.StatusBadRequest, dErr.Error())
						return
					}
					writeJSON(w, http.StatusAccepted, map[string]any{"status": "delegated", "delegation": dlg})
					return
				}
				req.Text = cleanText
			} else if trimmed := strings.TrimSpace(req.Text); strings.HasPrefix(strings.ToLower(trimmed), "/delegate ") {
				// Legacy fallback for mock controllers that do not implement inlinePresetDelegator.
				if ac, ok := s.ctrl.(agentPresetController); ok {
					rest := strings.TrimSpace(trimmed[len("/delegate "):])
					parts := strings.SplitN(rest, " ", 2)
					if len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
						target := strings.TrimLeft(strings.TrimSpace(parts[0]), "@/")
						taskText := strings.TrimSpace(parts[1])
						presetID := target
						workerName := ""
						if _, pErr := ac.GetAgentPreset(target); pErr != nil {
							presetID = ""
							workerName = target
						}
						dlg, dErr := ac.DelegateSubtask(r.Context(), sessionID, presetID, workerName, taskText)
						if dErr != nil {
							writeErr(w, http.StatusBadRequest, dErr.Error())
							return
						}
						writeJSON(w, http.StatusAccepted, map[string]any{"status": "delegated", "delegation": dlg})
						return
					}
				}
			}
		}
		var (
			queued bool
			err    error
		)
		if sc, ok := s.ctrl.(superChatController); ok {
			queued, err = sc.SendPromptWithQuote(r.Context(), sessionID, req.Surface, req.Text, req.Mode, req.QuoteDecisionID, req.Attachments)
		} else if len(req.Attachments) > 0 {
			if ac, ok := s.ctrl.(attachmentController); ok {
				queued, err = ac.SendPromptWithAttachments(r.Context(), sessionID, req.Surface, req.Text, req.Mode, req.Attachments)
			} else {
				queued, err = s.ctrl.SendPromptWithMode(r.Context(), sessionID, req.Surface, req.Text, req.Mode)
			}
		} else {
			queued, err = s.ctrl.SendPromptWithMode(r.Context(), sessionID, req.Surface, req.Text, req.Mode)
		}
		if err != nil {
			if errors.Is(err, core.ErrDeferredForUpgrade) {
				writeJSON(w, http.StatusAccepted, map[string]any{
					"status":  "deferred_for_upgrade",
					"queued":  true,
					"message": "Axon 正在升级排空，消息已安全暂存，服务重启后将自动继续执行",
				})
				return
			}
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		statusStr := "accepted"
		if queued {
			statusStr = "queued"
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": statusStr, "queued": queued})

	case "delegate":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		ac, ok := s.ctrl.(agentPresetController)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "delegation not supported")
			return
		}
		var req struct {
			PresetID      string `json:"preset_id"`
			Worker        string `json:"worker"`
			Model         string `json:"model"`
			ThinkingLevel string `json:"thinking_level"`
			RoutingReason string `json:"routing_reason"`
			RequestID     string `json:"request_id"`
			NodeID        string `json:"node_id"`
			Workdir       string `json:"workdir"`
			Task          string `json:"task"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		var (
			dlg core.DelegationTask
			err error
		)
		if rd, ok := s.ctrl.(detailedDelegationController); ok {
			dlg, err = rd.DelegateSubtaskDetailed(r.Context(), sessionID, req.PresetID, req.Worker, req.Model, req.ThinkingLevel, req.NodeID, req.Workdir, req.RoutingReason, req.Task, strings.TrimSpace(req.RequestID))
		} else if strings.TrimSpace(req.RequestID) != "" {
			writeErr(w, http.StatusNotImplemented, "delegation request IDs not supported")
			return
		} else if od, ok := s.ctrl.(optionDelegationController); ok && (req.NodeID != "" || req.Workdir != "") {
			dlg, err = od.DelegateSubtaskWithOptions(r.Context(), sessionID, req.PresetID, req.Worker, req.NodeID, req.Workdir, req.Task)
		} else {
			dlg, err = ac.DelegateSubtask(r.Context(), sessionID, req.PresetID, req.Worker, req.Task)
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if dlg.Status == "deferred" {
			writeJSON(w, http.StatusAccepted, struct {
				core.DelegationTask
				Message string `json:"message"`
			}{dlg, "委派已受理，升级结束后自动执行，请勿重复派发"})
			return
		}
		writeJSON(w, http.StatusAccepted, dlg)

	case "decisions":
		sc, ok := s.ctrl.(superChatController)
		if !ok {
			writeJSON(w, http.StatusOK, map[string]any{"decisions": []any{}})
			return
		}
		if len(parts) == 3 && parts[2] == "dismiss-all" && r.Method == http.MethodPost {
			n, err := sc.DismissAllPendingDecisions(r.Context(), sessionID)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"dismissed": n})
			return
		}
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		onlyPending := r.URL.Query().Get("pending") == "1" || strings.EqualFold(r.URL.Query().Get("pending"), "true")
		items, err := sc.ListSessionDecisions(r.Context(), sessionID, onlyPending)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"decisions": items})

	case "delegations":
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		ac, ok := s.ctrl.(agentPresetController)
		if !ok {
			writeJSON(w, http.StatusOK, map[string]any{"delegations": []any{}})
			return
		}
		items, err := ac.ListSessionDelegations(r.Context(), sessionID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"delegations": items})

	case "subagents":
		s.handleSessionSubagents(w, r, sessionID, parts[2:])

	case "attachments":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		ac, ok := s.ctrl.(attachmentController)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "attachments not supported")
			return
		}
		if err := r.ParseMultipartForm(52 << 20); err != nil {
			writeErr(w, http.StatusBadRequest, "解析附件表单失败: "+err.Error())
			return
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			writeErr(w, http.StatusBadRequest, "缺少上传文件字段 file")
			return
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, 51<<20))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "读取上传文件失败: "+err.Error())
			return
		}
		att, err := ac.SaveSessionAttachment(r.Context(), sessionID, hdr.Filename, data)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, att)

	case "cancel":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if err := s.ctrl.CancelTurn(r.Context(), sessionID); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})

	case "queue":
		if len(parts) < 3 {
			writeErr(w, http.StatusBadRequest, "expected /queue/{queue_id}")
			return
		}
		queueID := parts[2]
		if len(parts) == 3 && r.Method == http.MethodDelete {
			if err := s.ctrl.RemoveQueuedPrompt(r.Context(), sessionID, queueID); err != nil {
				writeErr(w, http.StatusNotFound, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
			return
		}
		if len(parts) == 4 && parts[3] == "promote" && r.Method == http.MethodPost {
			if err := s.ctrl.PromoteQueuedPrompt(r.Context(), sessionID, queueID); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]string{"status": "promoted"})
			return
		}
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")

	case "config":
		if r.Method != http.MethodPatch && r.Method != http.MethodPut && r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Model         string `json:"model"`
			ThinkingLevel string `json:"thinking_level"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		sess, err := s.ctrl.UpdateSessionWorkerConfig(r.Context(), sessionID, req.Model, req.ThinkingLevel)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, sess)

	case "switch":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Worker string `json:"worker"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if err := s.ctrl.SwitchWorker(r.Context(), sessionID, req.Worker); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "switched", "worker": req.Worker})

	case "project":
		if r.Method != http.MethodPatch && r.Method != http.MethodPut && r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			ProjectID string `json:"project_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		sess, err := s.ctrl.AssignSessionProject(r.Context(), sessionID, req.ProjectID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, sess)

	case "diff":
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		snap, err := s.ctrl.GetDiff(r.Context(), sessionID)
		if err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, snap)

	case "file":
		s.handleSessionFilePreview(w, r, sessionID)

	case "media":
		s.handleSessionMedia(w, r, sessionID)

	case "terminal":
		s.handleSessionTerminal(w, r, sessionID, parts[2:])

	case "native-handoff":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		handoff, err := s.ctrl.PrepareNativeHandoff(r.Context(), sessionID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, handoff)

	case "approvals":
		if len(parts) < 3 || r.Method != http.MethodPost {
			writeErr(w, http.StatusBadRequest, "expected POST /approvals/{approval_id}")
			return
		}
		var decision core.ApprovalDecision
		if err := json.NewDecoder(r.Body).Decode(&decision); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if err := s.ctrl.ResolveApproval(r.Context(), sessionID, parts[2], decision); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "resolved"})

	default:
		writeErr(w, http.StatusNotFound, "unknown session subroute")
	}
}

func (s *Server) handleSSEStream(w http.ResponseWriter, r *http.Request, sessionID string) {
	// Browsers hitting HTTP/1.1 6-connection-per-origin limits can deadlock if multiple tabs hold
	// open EventSource streams. Web UI uses incremental /events?after_seq= polling instead; returning
	// 204 tells any stale browser EventSource tabs to stop reconnecting per the W3C spec.
	if strings.Contains(r.Header.Get("User-Agent"), "Mozilla/") && r.URL.Query().Get("client") != "cli" {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	afterSeq, _ := strconv.ParseUint(r.URL.Query().Get("after_seq"), 10, 64)

	// Subscribe BEFORE replaying so no live events are missed in the gap.
	subCh, cancel := s.bus.Subscribe(sessionID, 128)
	defer cancel()

	replayed, err := s.ctrl.ReplayEvents(r.Context(), sessionID, afterSeq)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	var lastSeq = afterSeq
	sendEvent := func(ev core.CanonicalEvent) error {
		if ev.Seq <= lastSeq {
			return nil
		}
		raw, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Type, raw); err != nil {
			return err
		}
		lastSeq = ev.Seq
		flusher.Flush()
		return nil
	}

	for _, ev := range replayed {
		if err := sendEvent(ev); err != nil {
			return
		}
	}

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, open := <-subCh:
			if !open {
				return
			}
			if err := sendEvent(ev); err != nil {
				return
			}
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
