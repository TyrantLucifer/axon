package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/surface"
)

type ingestPipelineController interface {
	GetIngestPipelineStatus() core.IngestPipelineStatus
	SyncCloudExternalSessions(ctx context.Context, force bool) (core.CloudSyncResult, error)
}

func (s *Server) handleExternalSessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	limitRaw := strings.TrimSpace(r.URL.Query().Get("limit"))
	limit := 0
	if limitRaw != "" {
		limit, _ = strconv.Atoi(limitRaw)
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	query := r.URL.Query().Get("q")
	adapter := strings.TrimSpace(r.URL.Query().Get("adapter"))
	sourceHost := strings.TrimSpace(r.URL.Query().Get("source_host"))
	if qc, ok := s.ctrl.(externalSessionQueryController); ok {
		res, err := qc.ListExternalSessionsFiltered(r.Context(), limit, offset, query, adapter, sourceHost)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	items, err := s.ctrl.ListExternalSessions(r.Context(), limit, query)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": items})
}

func (s *Server) handleAdoptExternal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		AdapterName string `json:"adapter_name"`
		ExternalID  string `json:"external_id"`
		SourcePath  string `json:"source_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	sess, err := s.ctrl.AdoptExternalSession(r.Context(), req.AdapterName, req.ExternalID, req.SourcePath)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, sess)
}

func (s *Server) handleAdoptExternalBatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		ProjectID string                      `json:"project_id"`
		Items     []surface.AdoptExternalItem `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if len(req.Items) == 0 {
		writeErr(w, http.StatusBadRequest, "items must not be empty")
		return
	}
	res, err := s.ctrl.AdoptExternalSessionsBatch(r.Context(), req.Items, req.ProjectID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleUploadExternal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeErr(w, http.StatusBadRequest, "failed to open multipart upload stream: "+err.Error())
		return
	}

	var (
		sourceHost   string
		adapterHint  string
		autoAdopt    bool
		autoAdoptSet bool
		projectID    string
		fileMtimes   map[string]int64
		files        []surface.UploadedExternalFile
		uploadFailed []string
		tempPaths    []string
	)
	defer func() {
		for _, p := range tempPaths {
			_ = os.Remove(p)
		}
	}()

	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, "failed reading multipart stream: "+err.Error())
			return
		}

		fileName := part.FileName()
		if fileName == "" {
			limit := int64(8192)
			if part.FormName() == "file_mtimes" {
				limit = 64 * 1024
			}
			valBytes, _ := io.ReadAll(io.LimitReader(part, limit))
			_ = part.Close()
			val := strings.TrimSpace(string(valBytes))
			switch part.FormName() {
			case "source_host":
				sourceHost = val
			case "adapter":
				adapterHint = val
			case "auto_adopt":
				if val != "" && !strings.EqualFold(val, "auto") {
					autoAdopt = strings.EqualFold(val, "true") || val == "1"
					autoAdoptSet = true
				}
			case "project_id":
				projectID = val
			case "file_mtimes":
				if val != "" {
					var parsed map[string]int64
					if err := json.Unmarshal([]byte(val), &parsed); err == nil {
						fileMtimes = parsed
					}
				}
			}
			continue
		}

		// Stream file directly to a temporary file on disk so large session logs (50MB–500MB+)
		// never spike memory or hit artificial multipart/file-size limits.
		tmp, err := os.CreateTemp("", "axon-upload-*")
		if err != nil {
			_ = part.Close()
			writeErr(w, http.StatusInternalServerError, "failed to allocate upload temp file: "+err.Error())
			return
		}
		tmpPath := tmp.Name()
		tempPaths = append(tempPaths, tmpPath)

		written, copyErr := io.Copy(tmp, part)
		closeErr := tmp.Close()
		_ = part.Close()
		if copyErr != nil {
			uploadFailed = append(uploadFailed, fmt.Sprintf("%s: stream copy failed: %v", fileName, copyErr))
			continue
		}
		if closeErr != nil {
			uploadFailed = append(uploadFailed, fmt.Sprintf("%s: temp file close failed: %v", fileName, closeErr))
			continue
		}
		if written == 0 {
			uploadFailed = append(uploadFailed, fmt.Sprintf("%s: empty upload payload", fileName))
			continue
		}
		files = append(files, surface.UploadedExternalFile{
			FileName: fileName,
			TempPath: tmpPath,
			Size:     written,
		})
	}

	if len(fileMtimes) > 0 {
		for i := range files {
			if ts, ok := fileMtimes[files[i].FileName]; ok && ts > 0 {
				files[i].ModTimeUnix = ts
			}
		}
	}

	if !autoAdoptSet {
		autoAdopt = true
		if uc, ok := s.ctrl.(utilityController); ok {
			autoAdopt = uc.GetUtilityConfig().EffectiveAutoAdoptUploads()
		}
	}
	if len(files) == 0 {
		if len(uploadFailed) > 0 {
			writeJSON(w, http.StatusOK, surface.UploadExternalResult{Failed: uploadFailed})
			return
		}
		writeErr(w, http.StatusBadRequest, "no session files uploaded")
		return
	}
	res, err := s.ctrl.UploadExternalSessions(r.Context(), sourceHost, adapterHint, files, autoAdopt, projectID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(uploadFailed) > 0 {
		res.Failed = append(uploadFailed, res.Failed...)
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleExternalManifest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	sourceHost := r.URL.Query().Get("source_host")
	files, err := s.ctrl.ExternalManifest(r.Context(), sourceHost)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"source_host": sourceHost,
		"files":       files,
	})
}

func (s *Server) handleIndexExternal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	n, err := s.ctrl.IndexExternalHistory(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"indexed": n})
}

func (s *Server) handleExternalPipelineStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	pc, ok := s.ctrl.(ingestPipelineController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "ingest pipeline status not supported")
		return
	}
	writeJSON(w, http.StatusOK, pc.GetIngestPipelineStatus())
}

func (s *Server) handleExternalSyncAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	pc, ok := s.ctrl.(ingestPipelineController)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "cloud external sync not supported")
		return
	}
	var req struct {
		Force bool `json:"force"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	res, err := pc.SyncCloudExternalSessions(r.Context(), req.Force)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
