package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/TyrantLucifer/axon/internal/backup"
)

func (s *Server) SetBackup(svc *backup.Service) {
	s.backup = svc
}

func requireBackupAdmin(w http.ResponseWriter, r *http.Request) bool {
	if !isOwnerOrAdminRequest(r) {
		writeErr(w, http.StatusForbidden, "backup and migration APIs require owner/admin privileges")
		return false
	}
	return true
}

func (s *Server) handleBackupOverview(w http.ResponseWriter, r *http.Request) {
	if !requireBackupAdmin(w, r) {
		return
	}
	if s.backup == nil {
		writeErr(w, http.StatusServiceUnavailable, "backup service not initialized")
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ov, err := s.backup.Overview(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleBackupTargets(w http.ResponseWriter, r *http.Request) {
	if !requireBackupAdmin(w, r) {
		return
	}
	if s.backup == nil {
		writeErr(w, http.StatusServiceUnavailable, "backup service not initialized")
		return
	}
	switch r.Method {
	case http.MethodGet:
		ov, err := s.backup.Overview(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"targets": ov.Targets})
	case http.MethodPost:
		var req struct {
			Target    backup.TargetConfig `json:"target"`
			Overwrite bool                `json:"overwrite"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		saved, err := s.backup.UpsertTarget(req.Target, req.Overwrite)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, backup.ErrTargetExists) {
				status = http.StatusConflict
			}
			writeErr(w, status, err.Error())
			return
		}
		ov, _ := s.backup.Overview(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{
			"target":   saved,
			"overview": ov,
		})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleBackupTestDraft(w http.ResponseWriter, r *http.Request) {
	if !requireBackupAdmin(w, r) {
		return
	}
	if s.backup == nil {
		writeErr(w, http.StatusServiceUnavailable, "backup service not initialized")
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var payload struct {
		Target          *backup.TargetConfig `json:"target"`
		EditingExisting bool                 `json:"editing_existing"`
		backup.TargetConfig
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	cfg := payload.TargetConfig
	if payload.Target != nil {
		cfg = *payload.Target
	}
	if err := s.backup.TestDraftTarget(r.Context(), cfg, payload.EditingExisting); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "连通性测试通过（Put / Stat / Get / List / Delete 全部正常）",
	})
}

func (s *Server) handleBackupTargetSubroutes(w http.ResponseWriter, r *http.Request) {
	if !requireBackupAdmin(w, r) {
		return
	}
	if s.backup == nil {
		writeErr(w, http.StatusServiceUnavailable, "backup service not initialized")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/backup/targets/"), "/")
	if rest == "" {
		writeErr(w, http.StatusNotFound, "missing target name")
		return
	}
	parts := strings.Split(rest, "/")
	name, err := url.PathUnescape(parts[0])
	if err != nil || strings.TrimSpace(name) == "" {
		writeErr(w, http.StatusBadRequest, "invalid target name")
		return
	}

	if len(parts) == 1 {
		if r.Method != http.MethodDelete {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if err := s.backup.DeleteTarget(name); err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, backup.ErrTargetNotFound) {
				status = http.StatusNotFound
			}
			writeErr(w, status, err.Error())
			return
		}
		ov, _ := s.backup.Overview(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{"deleted": name, "overview": ov})
		return
	}

	if len(parts) == 3 && parts[1] == "restore" {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req backup.WebSnapshotRestoreRequest
		if err := decodeOptionalJSON(r.Body, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.Passphrase == "" {
			req.Passphrase = r.Header.Get("X-Axon-Backup-Passphrase")
		}
		switch parts[2] {
		case "preview":
			rep, err := s.backup.PreviewSnapshotRestore(r.Context(), name, req)
			if err != nil {
				writeErr(w, backupErrStatus(err), err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"report": rep})
		case "apply":
			res, err := s.backup.ApplySnapshotRestore(r.Context(), name, req)
			if err != nil {
				writeErr(w, backupErrStatus(err), err.Error())
				return
			}
			writeJSON(w, http.StatusAccepted, res)
		default:
			writeErr(w, http.StatusNotFound, "unknown backup restore action")
		}
		return
	}

	if len(parts) != 2 {
		writeErr(w, http.StatusNotFound, "unknown backup target route")
		return
	}
	action := parts[1]
	headerPass := r.Header.Get("X-Axon-Backup-Passphrase")

	switch action {
	case "test":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if err := s.backup.TestTarget(r.Context(), name); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":    false,
				"error": err.Error(),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"message": "连通性测试通过（Put / Stat / Get / List / Delete 全部正常）",
		})

	case "push":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Passphrase      string `json:"passphrase"`
			Async           *bool  `json:"async"`
			ExcludeImported bool   `json:"exclude_imported"`
			ExcludeSecrets  bool   `json:"exclude_secrets"`
		}
		if err := decodeOptionalJSON(r.Body, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		pass := req.Passphrase
		if pass == "" {
			pass = headerPass
		}
		runAsync := true
		if req.Async != nil {
			runAsync = *req.Async
		}
		if runAsync {
			job, err := s.backup.StartPushAsync(name, pass, req.ExcludeImported, req.ExcludeSecrets)
			if err != nil {
				writeErr(w, backupErrStatus(err), err.Error())
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"job": job})
			return
		}
		rep, err := s.backup.PushTarget(r.Context(), name, pass, "manual", req.ExcludeImported, req.ExcludeSecrets)
		if err != nil {
			writeErr(w, backupErrStatus(err), err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"report": rep})

	case "snapshots":
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		pass := headerPass
		if r.Method == http.MethodPost {
			var req struct {
				Passphrase string `json:"passphrase"`
			}
			if err := decodeOptionalJSON(r.Body, &req); err != nil {
				writeErr(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			if req.Passphrase != "" {
				pass = req.Passphrase
			}
		}
		snaps, err := s.backup.ListSnapshots(r.Context(), name, pass)
		if err != nil {
			if errors.Is(err, backup.ErrNotFound) {
				// Empty uninitialized target has 0 snapshots.
				writeJSON(w, http.StatusOK, map[string]any{"snapshots": []backup.SnapshotSummary{}})
				return
			}
			writeErr(w, backupErrStatus(err), err.Error())
			return
		}
		if snaps == nil {
			snaps = []backup.SnapshotSummary{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"snapshots": snaps})

	case "verify":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Passphrase string `json:"passphrase"`
			ReadData   bool   `json:"read_data"`
		}
		if err := decodeOptionalJSON(r.Body, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		pass := req.Passphrase
		if pass == "" {
			pass = headerPass
		}
		rep, err := s.backup.VerifyTarget(r.Context(), name, pass, req.ReadData)
		if err != nil {
			writeErr(w, backupErrStatus(err), err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"report": rep})

	case "prune":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Passphrase string `json:"passphrase"`
			KeepLast   int    `json:"keep_last"`
			KeepDaily  int    `json:"keep_daily"`
			KeepWeekly int    `json:"keep_weekly"`
			DryRun     bool   `json:"dry_run"`
		}
		if err := decodeOptionalJSON(r.Body, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		pass := req.Passphrase
		if pass == "" {
			pass = headerPass
		}
		rep, err := s.backup.PruneTarget(r.Context(), name, pass, backup.PrunePolicy{
			KeepLast:   req.KeepLast,
			KeepDaily:  req.KeepDaily,
			KeepWeekly: req.KeepWeekly,
			DryRun:     req.DryRun,
		})
		if err != nil {
			writeErr(w, backupErrStatus(err), err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"report": rep})

	default:
		writeErr(w, http.StatusNotFound, "unknown backup target action")
	}
}

func (s *Server) handleBackupSchedule(w http.ResponseWriter, r *http.Request) {
	if !requireBackupAdmin(w, r) {
		return
	}
	if s.backup == nil {
		writeErr(w, http.StatusServiceUnavailable, "backup service not initialized")
		return
	}
	switch r.Method {
	case http.MethodGet:
		sched := s.backup.GetSchedule()
		writeJSON(w, http.StatusOK, map[string]any{
			"schedule": sched,
		})
	case http.MethodPut, http.MethodPost:
		var req backup.SchedulePolicy
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		saved, err := s.backup.SaveSchedule(req)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		ov, _ := s.backup.Overview(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{
			"schedule": saved,
			"overview": ov,
		})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleBackupRuns(w http.ResponseWriter, r *http.Request) {
	if !requireBackupAdmin(w, r) {
		return
	}
	if s.backup == nil {
		writeErr(w, http.StatusServiceUnavailable, "backup service not initialized")
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	limit := 30
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			limit = v
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"runs": s.backup.ListRuns(limit),
	})
}

func (s *Server) handleBackupExport(w http.ResponseWriter, r *http.Request) {
	if !requireBackupAdmin(w, r) {
		return
	}
	if s.backup == nil {
		writeErr(w, http.StatusServiceUnavailable, "backup service not initialized")
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req backup.StagedExportRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Passphrase == "" {
		req.Passphrase = r.Header.Get("X-Axon-Backup-Passphrase")
	}
	info, err := s.backup.CreateStagedExport(r.Context(), req)
	if err != nil {
		writeErr(w, backupErrStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleBackupExportSubroutes(w http.ResponseWriter, r *http.Request) {
	if !requireBackupAdmin(w, r) {
		return
	}
	if s.backup == nil {
		writeErr(w, http.StatusServiceUnavailable, "backup service not initialized")
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/backup/export/"), "/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[1] != "download" {
		writeErr(w, http.StatusNotFound, "unknown backup export route")
		return
	}
	filePath, filename, err := s.backup.ResolveStagedExport(parts[0])
	if err != nil {
		writeErr(w, http.StatusNotFound, "export archive expired or not found")
		return
	}
	f, err := os.Open(filePath)
	if err != nil {
		writeErr(w, http.StatusNotFound, "export archive not found")
		return
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, filename, stat.ModTime(), f)
}

func (s *Server) handleBackupImportUpload(w http.ResponseWriter, r *http.Request) {
	if !requireBackupAdmin(w, r) {
		return
	}
	if s.backup == nil {
		writeErr(w, http.StatusServiceUnavailable, "backup service not initialized")
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "multipart/form-data") {
		mr, err := r.MultipartReader()
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid multipart upload: "+err.Error())
			return
		}
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				writeErr(w, http.StatusBadRequest, "missing file field in multipart upload")
				return
			}
			if err != nil {
				writeErr(w, http.StatusBadRequest, "read multipart upload: "+err.Error())
				return
			}
			if part.FormName() == "file" || part.FileName() != "" {
				info, saveErr := s.backup.SaveUploadedImport(part.FileName(), part)
				_ = part.Close()
				if saveErr != nil {
					writeErr(w, backupErrStatus(saveErr), saveErr.Error())
					return
				}
				writeJSON(w, http.StatusOK, info)
				return
			}
			_ = part.Close()
		}
	}

	filename := r.Header.Get("X-Axon-Filename")
	if filename == "" {
		filename = "axon-upload.tar.zst"
	}
	info, err := s.backup.SaveUploadedImport(filename, r.Body)
	if err != nil {
		writeErr(w, backupErrStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleBackupImportPreview(w http.ResponseWriter, r *http.Request) {
	if !requireBackupAdmin(w, r) {
		return
	}
	if s.backup == nil {
		writeErr(w, http.StatusServiceUnavailable, "backup service not initialized")
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req backup.WebImportRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Passphrase == "" {
		req.Passphrase = r.Header.Get("X-Axon-Backup-Passphrase")
	}
	rep, err := s.backup.PreviewImport(r.Context(), req)
	if err != nil {
		writeErr(w, backupErrStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"report": rep})
}

func (s *Server) handleBackupImportApply(w http.ResponseWriter, r *http.Request) {
	if !requireBackupAdmin(w, r) {
		return
	}
	if s.backup == nil {
		writeErr(w, http.StatusServiceUnavailable, "backup service not initialized")
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req backup.WebImportRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Passphrase == "" {
		req.Passphrase = r.Header.Get("X-Axon-Backup-Passphrase")
	}
	res, err := s.backup.ApplyImport(r.Context(), req)
	if err != nil {
		writeErr(w, backupErrStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

func (s *Server) handleBackupRestoreStatus(w http.ResponseWriter, r *http.Request) {
	if !requireBackupAdmin(w, r) {
		return
	}
	if s.backup == nil {
		writeErr(w, http.StatusServiceUnavailable, "backup service not initialized")
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	st, err := s.backup.RestoreStatus()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": st})
}

func backupErrStatus(err error) int {
	switch {
	case errors.Is(err, backup.ErrTargetNotFound), errors.Is(err, backup.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, backup.ErrTargetExists), errors.Is(err, backup.ErrRepoLocked):
		return http.StatusConflict
	case errors.Is(err, backup.ErrPassphraseRequired), errors.Is(err, backup.ErrInvalidPassphrase), errors.Is(err, backup.ErrEncryptionMismatch):
		return http.StatusBadRequest
	default:
		if strings.Contains(strings.ToLower(err.Error()), "already running") {
			return http.StatusConflict
		}
		return http.StatusBadRequest
	}
}
