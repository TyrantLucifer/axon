package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type fsDirEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsGit   bool   `json:"is_git"`
	HasDocs bool   `json:"has_docs"`
}

type fsRootBookmark struct {
	Label string `json:"label"`
	Path  string `json:"path"`
}

func (s *Server) handleFSDirs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if nodeID := strings.TrimSpace(r.URL.Query().Get("node_id")); nodeID != "" && nodeID != "local" {
		if nc, ok := s.ctrl.(nodeMeshController); ok {
			res, err := nc.ListNodeDirs(r.Context(), nodeID, r.URL.Query().Get("path"), r.URL.Query().Get("q"))
			if err != nil {
				writeErr(w, http.StatusBadGateway, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, res)
			return
		}
	}

	home, _ := os.UserHomeDir()
	projectsDir := filepath.Join(home, "projects")

	var roots []fsRootBookmark
	if info, err := os.Stat(projectsDir); err == nil && info.IsDir() {
		roots = append(roots, fsRootBookmark{Label: "projects", Path: projectsDir})
	}
	if home != "" {
		roots = append(roots, fsRootBookmark{Label: "主目录 (~)", Path: home})
	}

	reqPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if reqPath == "" {
		if len(roots) > 0 {
			reqPath = roots[0].Path
		} else {
			reqPath = "/"
		}
	} else if reqPath == "~" {
		reqPath = home
	} else if strings.HasPrefix(reqPath, "~/") && home != "" {
		reqPath = filepath.Join(home, reqPath[2:])
	}
	current := filepath.Clean(reqPath)

	info, err := os.Stat(current)
	if err != nil || !info.IsDir() {
		writeErr(w, http.StatusBadRequest, "directory not found: "+current)
		return
	}

	rawEntries, err := os.ReadDir(current)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	showHidden := strings.HasPrefix(q, ".")
	entries := make([]fsDirEntry, 0, len(rawEntries))
	for _, de := range rawEntries {
		name := de.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		if name == "node_modules" || name == "__pycache__" {
			continue
		}
		full := filepath.Join(current, name)
		isDir := de.IsDir()
		if !isDir && (de.Type()&os.ModeSymlink != 0) {
			if st, err := os.Stat(full); err == nil && st.IsDir() {
				isDir = true
			}
		}
		if !isDir {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(name), q) {
			continue
		}
		entries = append(entries, fsDirEntry{
			Name:    name,
			Path:    full,
			IsGit:   pathExists(filepath.Join(full, ".git")),
			HasDocs: pathExists(filepath.Join(full, "AGENTS.md")) || pathExists(filepath.Join(full, "CLAUDE.md")) || pathExists(filepath.Join(full, "README.md")),
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsGit != entries[j].IsGit {
			return entries[i].IsGit
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	parent := ""
	if current != "/" {
		p := filepath.Dir(current)
		if p != current {
			parent = p
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"current": current,
		"parent":  parent,
		"roots":   roots,
		"entries": entries,
	})
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
