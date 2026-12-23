package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/TyrantLucifer/axon/internal/onecontext"
)

func (s *Server) SetExtensions(ext *onecontext.ExtensionManager) {
	s.ext = ext
}

func (s *Server) handleSkills(w http.ResponseWriter, r *http.Request) {
	if s.ext == nil {
		writeErr(w, http.StatusServiceUnavailable, "extensions manager not initialized")
		return
	}
	switch r.Method {
	case http.MethodGet:
		ov, err := s.ext.ListSkills()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, ov)

	case http.MethodPost:
		var req struct {
			Name        string   `json:"name"`
			Description string   `json:"description"`
			Content     string   `json:"content"`
			Targets     []string `json:"targets"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		det, err := s.ext.SaveSkill(req.Name, req.Description, req.Content, req.Targets)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, det)

	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleSkillSubroutes(w http.ResponseWriter, r *http.Request) {
	if s.ext == nil {
		writeErr(w, http.StatusServiceUnavailable, "extensions manager not initialized")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/extensions/skills/"), "/")
	if rest == "" {
		writeErr(w, http.StatusNotFound, "missing skill name")
		return
	}

	switch rest {
	case "toggle":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Name    string `json:"name"`
			Target  string `json:"target"`
			Enabled bool   `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		ov, err := s.ext.ToggleSkillTarget(req.Name, req.Target, req.Enabled)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, ov)
		return

	case "sync":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Targets []string `json:"targets"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		results, err := s.ext.SyncAllSkills(req.Targets)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		ov, _ := s.ext.ListSkills()
		writeJSON(w, http.StatusOK, map[string]any{
			"results":  results,
			"overview": ov,
		})
		return

	case "inspect":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Source string `json:"source"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		res, err := s.ext.InspectSkillSource(r.Context(), req.Source)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
		return

	case "install":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Source  string   `json:"source"`
			Skills  []string `json:"skills"`
			Targets []string `json:"targets"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		res, err := s.ext.InstallSkillsFromSource(r.Context(), req.Source, req.Skills, req.Targets)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
		return

	case "upload":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		ct := r.Header.Get("Content-Type")
		if strings.HasPrefix(ct, "multipart/form-data") {
			if err := r.ParseMultipartForm(30 << 20); err != nil {
				writeErr(w, http.StatusBadRequest, "解析上传表单失败: "+err.Error())
				return
			}
			f, hdr, err := r.FormFile("file")
			if err != nil {
				writeErr(w, http.StatusBadRequest, "请选择要上传的 .zip 或 .md 文件")
				return
			}
			defer f.Close()
			data, err := io.ReadAll(io.LimitReader(f, 26<<20))
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			var targets []string
			if rawT := strings.TrimSpace(r.FormValue("targets")); rawT != "" {
				for _, t := range strings.Split(rawT, ",") {
					if s := strings.TrimSpace(t); s != "" {
						targets = append(targets, s)
					}
				}
			}
			res, err := s.ext.InstallSkillsFromUpload(hdr.Filename, data, targets)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, res)
			return
		}
		var req struct {
			Filename      string   `json:"filename"`
			ContentBase64 string   `json:"content_base64"`
			Targets       []string `json:"targets"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		data, err := base64.StdEncoding.DecodeString(req.ContentBase64)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid base64 payload")
			return
		}
		res, err := s.ext.InstallSkillsFromUpload(req.Filename, data, req.Targets)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	switch r.Method {
	case http.MethodGet:
		det, err := s.ext.GetSkill(rest)
		if err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, det)
	case http.MethodDelete:
		ov, err := s.ext.DeleteSkill(rest)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, ov)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if s.ext == nil {
		writeErr(w, http.StatusServiceUnavailable, "extensions manager not initialized")
		return
	}
	switch r.Method {
	case http.MethodGet:
		ov, err := s.ext.ListMCPServers()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, ov)

	case http.MethodPost:
		var item onecontext.MCPServerItem
		if err := json.NewDecoder(r.Body).Decode(&item); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		ov, err := s.ext.UpsertMCPServer(item)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, ov)

	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleMCPSubroutes(w http.ResponseWriter, r *http.Request) {
	if s.ext == nil {
		writeErr(w, http.StatusServiceUnavailable, "extensions manager not initialized")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/extensions/mcp/"), "/")
	if rest == "install-onecontext" && r.Method == http.MethodPost {
		var req struct {
			Targets []string `json:"targets"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		ov, err := s.ext.InstallOneContextMCP(req.Targets)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, ov)
		return
	}

	if rest == "parse" && r.Method == http.MethodPost {
		var req struct {
			Input string `json:"input"`
			Name  string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		res, err := onecontext.ParseMCPImportInput(req.Input, req.Name)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	if rest == "import" && r.Method == http.MethodPost {
		var req struct {
			Servers []onecontext.MCPServerItem `json:"servers"`
			Input   string                     `json:"input"`
			Name    string                     `json:"name"`
			Targets []string                   `json:"targets"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		servers := req.Servers
		if len(servers) == 0 && strings.TrimSpace(req.Input) != "" {
			parsed, err := onecontext.ParseMCPImportInput(req.Input, req.Name)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			servers = parsed.Servers
		}
		res, err := s.ext.ImportMCPServers(servers, req.Targets)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	if r.Method == http.MethodDelete && rest != "" {
		ov, err := s.ext.DeleteMCPServer(rest)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, ov)
		return
	}
	writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
}
