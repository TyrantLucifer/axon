package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/providers"
)

func (s *Server) SetProviders(mgr *providers.Manager) {
	s.providers = mgr
}

func (s *Server) handleProviders(w http.ResponseWriter, r *http.Request) {
	if s.providers == nil {
		writeErr(w, http.StatusServiceUnavailable, "providers manager not initialized")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.providers.Overview(r.Context()))
	case http.MethodPost:
		var req core.ModelProvider
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		p, ov, err := s.providers.UpsertProvider(r.Context(), req)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"provider": p,
			"overview": ov,
		})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleProviderSubroutes(w http.ResponseWriter, r *http.Request) {
	if s.providers == nil {
		writeErr(w, http.StatusServiceUnavailable, "providers manager not initialized")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/providers/"), "/")
	if rest == "" {
		writeErr(w, http.StatusNotFound, "missing provider action")
		return
	}

	switch rest {
	case "import":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		res, ov, err := s.providers.ImportFromLocal(r.Context())
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"result":   res,
			"overview": ov,
		})
		return

	case "test":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var draft core.ModelProvider
		if err := json.NewDecoder(r.Body).Decode(&draft); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		writeJSON(w, http.StatusOK, s.providers.TestUnsavedProvider(r.Context(), draft))
		return

	case "sync/preview":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req providers.SyncRequest
		if err := decodeOptionalJSON(r.Body, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		plans, err := s.providers.PlanSync(r.Context(), req)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"plans": plans,
		})
		return

	case "sync":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req providers.SyncRequest
		if err := decodeOptionalJSON(r.Body, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		results, ov, err := s.providers.ApplySync(r.Context(), req)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"results":  results,
			"overview": ov,
		})
		return
	}

	parts := strings.Split(rest, "/")
	// /api/v1/providers/targets/{target}/binding | /api/v1/providers/targets/{target}/restore
	if len(parts) == 3 && parts[0] == "targets" {
		targetName, _ := url.PathUnescape(parts[1])
		action := parts[2]
		switch action {
		case "binding":
			if r.Method != http.MethodPut {
				writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			var binding core.TargetBinding
			if err := json.NewDecoder(r.Body).Decode(&binding); err != nil {
				writeErr(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			ov, err := s.providers.UpdateTargetBinding(r.Context(), targetName, binding)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, ov)
			return
		case "restore":
			if r.Method != http.MethodPost {
				writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			res, ov, err := s.providers.RestoreTarget(r.Context(), targetName)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"result":   res,
				"overview": ov,
			})
			return
		default:
			writeErr(w, http.StatusNotFound, "unknown target action")
			return
		}
	}

	// /api/v1/providers/{id}/test
	if len(parts) == 2 && parts[1] == "test" {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		id, _ := url.PathUnescape(parts[0])
		res, err := s.providers.TestProvider(r.Context(), id)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	// /api/v1/providers/{id}
	if len(parts) == 1 {
		id, _ := url.PathUnescape(parts[0])
		switch r.Method {
		case http.MethodPut:
			var req core.ModelProvider
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeErr(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			if req.ID == "" {
				req.ID = id
			}
			p, ov, err := s.providers.UpsertProvider(r.Context(), req)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"provider": p,
				"overview": ov,
			})
		case http.MethodDelete:
			ov, err := s.providers.DeleteProvider(r.Context(), id)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, ov)
		default:
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}

	writeErr(w, http.StatusNotFound, "unknown provider route")
}

func decodeOptionalJSON(body io.Reader, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(body, 2*1024*1024))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}
