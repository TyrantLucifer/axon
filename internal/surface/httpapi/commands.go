package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/auth"
	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/command/custom"
	"github.com/TyrantLucifer/axon/internal/core"
)

func (s *Server) SetCommandRegistry(reg *command.Registry) {
	s.cmdReg = reg
}

// CustomCommandStore is the narrow interface for managing ~/.axon/commands/*.md files over HTTP.
type CustomCommandStore interface {
	List() ([]custom.Manifest, []string)
	Save(mf custom.Manifest) (custom.Manifest, []string, error)
	Delete(name string) error
}

func (s *Server) SetCustomCommandStore(st CustomCommandStore) {
	s.customCmds = st
}

// buildHTTPCommandPrincipal derives a server-verified command.Principal strictly from
// HTTP auth context and loopback CLI transport checks — NEVER trusting client-supplied JSON fields.
func buildHTTPCommandPrincipal(r *http.Request) core.Principal {
	origin := core.OriginWeb
	if isTrustedLocalCLI(r) {
		origin = core.OriginCLI
	}
	p := core.Principal{
		Origin:   origin,
		Verified: true,
		IsOwner:  isOwnerOrAdminRequest(r),
	}
	if ap, ok := auth.PrincipalFromContext(r.Context()); ok {
		p.ActorID = strings.TrimSpace(ap.Subject)
		if p.ActorID == "" {
			p.ActorID = strings.TrimSpace(ap.Provider)
		}
		p.IsOwner = hasOwnerOrAdminRole(ap)
		p.Verified = strings.TrimSpace(ap.Provider) != ""
	}
	return p
}

func (s *Server) buildHTTPCommandRequest(r *http.Request, sessionID string) command.Request {
	principal := buildHTTPCommandPrincipal(r)
	srcLabel := "Web 控制台"
	if principal.Origin == core.OriginCLI {
		srcLabel = "终端 CLI"
	}
	return command.Request{
		Meta: core.ExecutionMeta{
			RequestID:      fmt.Sprintf("cmd_%d", time.Now().UnixNano()),
			Principal:      principal,
			InputAudience:  core.AudiencePrivateOwner,
			OutputAudience: core.AudiencePrivateOwner,
		},
		SessionID:   strings.TrimSpace(sessionID),
		SourceLabel: srcLabel,
	}
}

func (s *Server) handleCommandsCatalog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.cmdReg == nil {
		writeJSON(w, http.StatusOK, map[string]any{"commands": []command.CatalogEntry{}})
		return
	}
	principal := buildHTTPCommandPrincipal(r)
	entries := s.cmdReg.Catalog(principal)
	writeJSON(w, http.StatusOK, map[string]any{
		"origin":   principal.Origin,
		"commands": entries,
	})
}

func (s *Server) handleCommandsExecute(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.cmdReg == nil {
		writeErr(w, http.StatusNotImplemented, "command registry not initialized")
		return
	}
	var body struct {
		Text      string `json:"text"`
		SessionID string `json:"session_id,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req := s.buildHTTPCommandRequest(r, body.SessionID)
	res := s.cmdReg.Execute(r.Context(), req, body.Text)
	switch res.Status {
	case command.MatchDenied:
		writeJSON(w, http.StatusForbidden, res)
	case command.MatchInvalid:
		writeJSON(w, http.StatusBadRequest, res)
	case command.MatchNoMatch:
		writeJSON(w, http.StatusOK, res)
	default:
		writeJSON(w, http.StatusOK, res)
	}
}

func parseExplainOrigin(raw string, fallback core.Origin) (core.Origin, bool) {
	v := core.Origin(strings.TrimSpace(raw))
	if v == "" {
		return fallback, true
	}
	switch v {
	case core.OriginWeb,
		core.OriginCLI,
		core.OriginFeishuDM,
		core.OriginFeishuWorkspace,
		core.OriginFeishuBotGroup,
		core.OriginFeishuWatchlist,
		core.OriginFeishuGlobalSearch:
		return v, true
	default:
		return "", false
	}
}

func defaultAudienceForOrigin(origin core.Origin) core.Audience {
	switch {
	case origin.IsSharedGroup():
		return core.AudienceSharedGroup
	case origin == core.OriginFeishuWorkspace:
		return core.AudienceWorkspace
	default:
		return core.AudiencePrivateOwner
	}
}

// handleCommandsExplain exposes a strictly pure, zero-side-effect diagnostic simulation
// endpoint (`POST /api/v1/commands/explain`) for the Settings Commands Center debugger.
// Security: never executes commands or loads external context, and never allows non-owner
// callers to escalate `verified_owner` during simulation.
func (s *Server) handleCommandsExplain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.cmdReg == nil {
		writeErr(w, http.StatusNotImplemented, "command registry not initialized")
		return
	}
	var body struct {
		Text          string `json:"text"`
		Origin        string `json:"origin,omitempty"`
		VerifiedOwner *bool  `json:"verified_owner,omitempty"`
		SessionID     string `json:"session_id,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	target := strings.TrimSpace(body.Text)
	if target == "" {
		writeErr(w, http.StatusBadRequest, "text is required")
		return
	}
	// Convenience: if user pasted `/explain <cmd>`, unwrap one leading `/explain` prefix.
	lower := strings.ToLower(target)
	if strings.HasPrefix(lower, "/explain ") || strings.HasPrefix(lower, "／explain ") {
		if idx := strings.IndexAny(target, " \t"); idx > 0 {
			if rest := strings.TrimSpace(target[idx+1:]); rest != "" {
				target = rest
			}
		}
	}

	realPrincipal := buildHTTPCommandPrincipal(r)
	simOrigin, ok := parseExplainOrigin(body.Origin, realPrincipal.Origin)
	if !ok {
		writeErr(w, http.StatusBadRequest, "unsupported origin")
		return
	}
	simPrincipal := realPrincipal
	simPrincipal.Origin = simOrigin
	// Only a verified owner may simulate non-owner views; non-owners can never escalate.
	if !realPrincipal.IsVerifiedOwner() {
		simPrincipal.IsOwner = false
	} else if body.VerifiedOwner != nil && !*body.VerifiedOwner {
		simPrincipal.IsOwner = false
	}

	aud := defaultAudienceForOrigin(simOrigin)
	pureReq := command.Request{
		Meta: core.ExecutionMeta{
			RequestID:      fmt.Sprintf("explain_%d", time.Now().UnixNano()),
			Principal:      simPrincipal,
			InputAudience:  aud,
			OutputAudience: aud,
		},
		SessionID:          strings.TrimSpace(body.SessionID),
		SourceLabel:        string(simOrigin),
		GroupContextLoader: nil,
	}
	exp := s.cmdReg.Explain(pureReq, target)
	writeJSON(w, http.StatusOK, map[string]any{
		"explanation": exp,
		"text":        command.FormatExplanation(exp),
	})
}

func (s *Server) handleCustomCommands(w http.ResponseWriter, r *http.Request) {
	if !isOwnerOrAdminRequest(r) {
		writeErr(w, http.StatusForbidden, "only owner/admin can manage custom commands")
		return
	}
	if s.customCmds == nil {
		writeJSON(w, http.StatusOK, map[string]any{"commands": []custom.Manifest{}, "warnings": []string{}})
		return
	}
	switch r.Method {
	case http.MethodGet:
		items, warnings := s.customCmds.List()
		writeJSON(w, http.StatusOK, map[string]any{
			"commands": items,
			"warnings": warnings,
		})
	case http.MethodPost, http.MethodPut:
		var mf custom.Manifest
		if err := json.NewDecoder(r.Body).Decode(&mf); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		saved, warnings, err := s.customCmds.Save(mf)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"command":  saved,
			"warnings": warnings,
		})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleCustomCommandSubroutes(w http.ResponseWriter, r *http.Request) {
	if !isOwnerOrAdminRequest(r) {
		writeErr(w, http.StatusForbidden, "only owner/admin can manage custom commands")
		return
	}
	if s.customCmds == nil {
		writeErr(w, http.StatusNotImplemented, "custom command store not initialized")
		return
	}
	name := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/v1/commands/custom/"))
	if name == "" || strings.Contains(name, "/") {
		writeErr(w, http.StatusBadRequest, "invalid custom command name")
		return
	}
	if r.Method != http.MethodDelete {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err := s.customCmds.Delete(name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": name})
}
