package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TyrantLucifer/axon/internal/auth"
	"github.com/TyrantLucifer/axon/internal/backup"
	"github.com/TyrantLucifer/axon/internal/core"
)

func TestBackupHTTPAPIEndToEnd(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "axon-data")
	if err := os.MkdirAll(filepath.Join(dataDir, "imported/mac/codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "config.json"), []byte(`{"daemon":{"listen_addr":"127.0.0.1:7788"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "imported/mac/codex/s1.jsonl"), []byte(`{"hello":"world"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(core.NewEventBus(), nil)
	svc := backup.NewService(dataDir)
	srv.SetBackup(svc)
	mux := http.NewServeMux()
	srv.Register(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// 1. Overview
	resp, err := http.Get(ts.URL + "/api/v1/backup/overview")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET overview: err=%v status=%v", err, resp)
	}
	var ov backup.OverviewResponse
	_ = json.NewDecoder(resp.Body).Decode(&ov)
	_ = resp.Body.Close()
	if ov.Breakdown.ImportedBytes == 0 || len(ov.RegisteredDrivers) < 6 {
		t.Fatalf("unexpected overview: %+v", ov)
	}

	// 2. Test draft + create target
	repoDir := t.TempDir()
	draftBody, _ := json.Marshal(backup.TargetConfig{
		Name: "nas-test",
		Type: "local",
		Path: repoDir,
	})
	resp, err = http.Post(ts.URL+"/api/v1/backup/targets/test", "application/json", bytes.NewReader(draftBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST test draft: %v", err)
	}
	var testRes struct {
		OK bool `json:"ok"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&testRes)
	_ = resp.Body.Close()
	if !testRes.OK {
		t.Fatal("expected draft target test ok=true")
	}

	addBody, _ := json.Marshal(map[string]any{
		"target": backup.TargetConfig{
			Name:      "nas-test",
			Type:      "local",
			Path:      repoDir,
			Encrypted: true,
		},
		"overwrite": false,
	})
	resp, err = http.Post(ts.URL+"/api/v1/backup/targets", "application/json", bytes.NewReader(addBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST targets: err=%v status=%d", err, resp.StatusCode)
	}
	_ = resp.Body.Close()

	// 3. Sync push with Unicode/Chinese passphrase -> list snapshots via JSON POST (UTF-8 safe)
	pushBody := `{"passphrase":"中文主密码🔐","async":false}`
	resp, err = http.Post(ts.URL+"/api/v1/backup/targets/nas-test/push", "application/json", strings.NewReader(pushBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST push: err=%v status=%d", err, resp.StatusCode)
	}
	_ = resp.Body.Close()

	resp, err = http.Post(ts.URL+"/api/v1/backup/targets/nas-test/snapshots", "application/json", strings.NewReader(`{"passphrase":"中文主密码🔐"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST snapshots: err=%v status=%d", err, resp.StatusCode)
	}
	var snapsRes struct {
		Snapshots []backup.SnapshotSummary `json:"snapshots"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&snapsRes)
	_ = resp.Body.Close()
	if len(snapsRes.Snapshots) != 1 {
		t.Fatalf("expected 1 snapshot, got %d", len(snapsRes.Snapshots))
	}

	// 4. Schedule PUT & GET
	schedReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/backup/schedule",
		strings.NewReader(`{"enabled":true,"cadence":"daily","hour":4,"minute":15,"auto_prune":true,"keep_last":5}`))
	schedReq.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(schedReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT schedule: err=%v status=%d", err, resp.StatusCode)
	}
	_ = resp.Body.Close()

	// 5. Staged offline export + streaming download
	resp, err = http.Post(ts.URL+"/api/v1/backup/export", "application/json",
		strings.NewReader(`{"encrypt":true,"passphrase":"exp-pass"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST export: err=%v status=%d", err, resp.StatusCode)
	}
	var expInfo backup.StagedExportInfo
	_ = json.NewDecoder(resp.Body).Decode(&expInfo)
	_ = resp.Body.Close()
	if expInfo.DownloadURL == "" || !strings.HasSuffix(expInfo.Filename, ".tar.zst.enc") {
		t.Fatalf("unexpected export info: %+v", expInfo)
	}

	dlResp, err := http.Get(ts.URL + expInfo.DownloadURL)
	if err != nil || dlResp.StatusCode != http.StatusOK {
		t.Fatalf("GET download: err=%v status=%d", err, dlResp.StatusCode)
	}
	dlBytes, _ := io.ReadAll(dlResp.Body)
	_ = dlResp.Body.Close()
	if !strings.Contains(dlResp.Header.Get("Content-Disposition"), expInfo.Filename) {
		t.Fatalf("missing Content-Disposition attachment header: %q", dlResp.Header.Get("Content-Disposition"))
	}

	// 5b. Upload archive via multipart/form-data -> preview import (dry-run) + preview cloud snapshot restore.
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	part, err := mw.CreateFormFile("file", expInfo.Filename)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(dlBytes)
	_ = mw.Close()

	upResp, err := http.Post(ts.URL+"/api/v1/backup/import/upload", mw.FormDataContentType(), &mpBuf)
	if err != nil || upResp.StatusCode != http.StatusOK {
		t.Fatalf("POST import/upload: err=%v status=%d", err, upResp.StatusCode)
	}
	var upInfo backup.UploadedImportInfo
	_ = json.NewDecoder(upResp.Body).Decode(&upInfo)
	_ = upResp.Body.Close()
	if upInfo.ID == "" || upInfo.Size != int64(len(dlBytes)) {
		t.Fatalf("unexpected upload info: %+v", upInfo)
	}

	prevBody, _ := json.Marshal(backup.WebImportRequest{
		UploadID:   upInfo.ID,
		Passphrase: "exp-pass",
		PathRemaps: []backup.PathRemap{{OldPrefix: "/old", NewPrefix: "/new"}},
	})
	prevResp, err := http.Post(ts.URL+"/api/v1/backup/import/preview", "application/json", bytes.NewReader(prevBody))
	if err != nil || prevResp.StatusCode != http.StatusOK {
		t.Fatalf("POST import/preview: err=%v status=%d", err, prevResp.StatusCode)
	}
	var prevRes struct {
		Report backup.RestoreReport `json:"report"`
	}
	_ = json.NewDecoder(prevResp.Body).Decode(&prevRes)
	_ = prevResp.Body.Close()
	if !prevRes.Report.DryRun || prevRes.Report.FilesRestored < 2 {
		t.Fatalf("unexpected import preview report: %+v", prevRes.Report)
	}

	// Snapshot restore preview via API.
	snapPrevResp, err := http.Post(ts.URL+"/api/v1/backup/targets/nas-test/restore/preview", "application/json",
		strings.NewReader(`{"snapshot_id":"latest","passphrase":"中文主密码🔐"}`))
	if err != nil || snapPrevResp.StatusCode != http.StatusOK {
		t.Fatalf("POST targets/nas-test/restore/preview: err=%v status=%d", err, snapPrevResp.StatusCode)
	}
	_ = snapPrevResp.Body.Close()

	// Restore cutover status endpoint returns 200 OK for admin.
	stResp, err := http.Get(ts.URL + "/api/v1/backup/restore/status")
	if err != nil || stResp.StatusCode != http.StatusOK {
		t.Fatalf("GET restore/status: err=%v status=%d", err, stResp.StatusCode)
	}
	_ = stResp.Body.Close()

	// 6. Non-admin/member SSO principal must receive 403 Forbidden across all backup endpoints.
	memberPrincipal := auth.Principal{Subject: "ou_member", Roles: []string{"member"}}
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/backup/overview", ""},
		{http.MethodPost, "/api/v1/backup/targets/test", `{"type":"exec","command":"/bin/true"}`},
		{http.MethodPost, "/api/v1/backup/export", `{}`},
		{http.MethodGet, expInfo.DownloadURL, ""},
		{http.MethodPost, "/api/v1/backup/import/upload", "raw"},
		{http.MethodPost, "/api/v1/backup/import/preview", `{}`},
		{http.MethodPost, "/api/v1/backup/import/apply", `{}`},
		{http.MethodPost, "/api/v1/backup/targets/nas-test/restore/preview", `{}`},
		{http.MethodPost, "/api/v1/backup/targets/nas-test/restore/apply", `{}`},
		{http.MethodGet, "/api/v1/backup/restore/status", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req = req.WithContext(auth.WithPrincipal(req.Context(), memberPrincipal))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden for member on %s %s, got %d (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}
