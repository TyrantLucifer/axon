package backup

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGCSStoreContractWithServiceAccountJWT(t *testing.T) {
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(privKey),
	})

	var (
		mu             sync.Mutex
		objects        = map[string][]byte{}
		tokenExchanges atomic.Int32
	)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Mock OAuth2 JWT token exchange endpoint.
		if r.URL.Path == "/oauth/token" {
			_ = r.ParseForm()
			if r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || strings.Count(r.Form.Get("assertion"), ".") != 2 {
				http.Error(w, "invalid jwt assertion", http.StatusBadRequest)
				return
			}
			tokenExchanges.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "ya29.mock-gcs-token",
				"expires_in":   3600,
			})
			return
		}

		if r.Header.Get("Authorization") != "Bearer ya29.mock-gcs-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		// Upload endpoint: POST /upload/storage/v1/b/<bucket>/o?uploadType=media&name=<key>
		if r.Method == http.MethodPost && r.URL.Path == "/upload/storage/v1/b/axon-gcs-bkt/o" {
			name := r.URL.Query().Get("name")
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			objects[name] = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"name": name, "size": strconv.Itoa(len(body))})
			return
		}

		// List endpoint: GET /storage/v1/b/<bucket>/o?prefix=...&pageToken=...
		if r.Method == http.MethodGet && r.URL.Path == "/storage/v1/b/axon-gcs-bkt/o" {
			prefix := r.URL.Query().Get("prefix")
			tok := r.URL.Query().Get("pageToken")
			mu.Lock()
			var keys []string
			for k := range objects {
				if prefix == "" || strings.HasPrefix(k, prefix) {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			start := 0
			if tok != "" {
				start, _ = strconv.Atoi(tok)
			}
			var items []map[string]any
			nextTok := ""
			if start < len(keys) {
				k := keys[start]
				items = append(items, map[string]any{
					"name":    k,
					"size":    strconv.Itoa(len(objects[k])),
					"updated": time.Now().UTC().Format(time.RFC3339Nano),
				})
				if start+1 < len(keys) {
					nextTok = strconv.Itoa(start + 1)
				}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items":         items,
				"nextPageToken": nextTok,
			})
			return
		}

		// Object endpoint: /storage/v1/b/axon-gcs-bkt/o/<escapedKey>
		const objPrefix = "/storage/v1/b/axon-gcs-bkt/o/"
		if strings.HasPrefix(r.URL.Path, objPrefix) {
			escaped := strings.TrimPrefix(r.URL.RawPath, objPrefix)
			if escaped == "" {
				escaped = strings.TrimPrefix(r.URL.Path, objPrefix)
			}
			key, _ := url.PathUnescape(escaped)
			switch r.Method {
			case http.MethodGet:
				mu.Lock()
				data, ok := objects[key]
				mu.Unlock()
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if r.URL.Query().Get("alt") == "media" {
					_, _ = w.Write(data)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name":    key,
					"size":    strconv.Itoa(len(data)),
					"updated": time.Now().UTC().Format(time.RFC3339Nano),
				})
			case http.MethodDelete:
				mu.Lock()
				delete(objects, key)
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	saJSON, _ := json.Marshal(map[string]string{
		"client_email": "axon-backup@test-proj.iam.gserviceaccount.com",
		"private_key":  string(pemBytes),
		"token_uri":    srv.URL + "/oauth/token",
	})

	st, err := OpenStore(TargetConfig{
		Name:               "gcs-native",
		Type:               "gcs",
		Endpoint:           srv.URL,
		Bucket:             "axon-gcs-bkt",
		Prefix:             "primary",
		ServiceAccountJSON: string(saJSON),
	})
	if err != nil {
		t.Fatalf("OpenStore(gcs): %v", err)
	}
	runBlobStoreContractTest(t, st)
	if tokenExchanges.Load() != 1 {
		t.Fatalf("expected OAuth2 token to be cached (1 exchange), got %d", tokenExchanges.Load())
	}
}

func TestWebDAVStoreContract(t *testing.T) {
	var (
		mu    sync.Mutex
		files = map[string][]byte{}
		dirs  = map[string]bool{"/dav": true, "/dav/axon": true}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "nas-user" || p != "nas-pass" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		cleanPath := path.Clean(r.URL.Path)
		switch r.Method {
		case "MKCOL":
			mu.Lock()
			dirs[cleanPath] = true
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			files[cleanPath] = body
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		case http.MethodHead:
			mu.Lock()
			data, exists := files[cleanPath]
			mu.Unlock()
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			mu.Lock()
			data, exists := files[cleanPath]
			mu.Unlock()
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(data)
		case http.MethodDelete:
			mu.Lock()
			delete(files, cleanPath)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case "PROPFIND":
			mu.Lock()
			var b strings.Builder
			b.WriteString(`<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:">`)
			fmt.Fprintf(&b, `<D:response><D:href>%s/</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`, cleanPath)
			seenChild := map[string]bool{}
			for fpath, data := range files {
				if path.Dir(fpath) == cleanPath {
					fmt.Fprintf(&b, `<D:response><D:href>%s</D:href><D:propstat><D:prop><D:getcontentlength>%d</D:getcontentlength></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`, fpath, len(data))
				} else if strings.HasPrefix(fpath, cleanPath+"/") {
					rest := strings.TrimPrefix(fpath, cleanPath+"/")
					firstSeg, _, hasMore := strings.Cut(rest, "/")
					if hasMore {
						childDir := cleanPath + "/" + firstSeg
						if !seenChild[childDir] {
							seenChild[childDir] = true
							fmt.Fprintf(&b, `<D:response><D:href>%s/</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`, childDir)
						}
					}
				}
			}
			b.WriteString(`</D:multistatus>`)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(b.String()))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	st, err := OpenStore(TargetConfig{
		Name:     "synology",
		Type:     "webdav",
		Endpoint: srv.URL + "/dav",
		Prefix:   "axon",
		Username: "nas-user",
		Password: "nas-pass",
	})
	if err != nil {
		t.Fatalf("OpenStore(webdav): %v", err)
	}
	runBlobStoreContractTest(t, st)
}

func TestRcloneStoreContract(t *testing.T) {
	root := t.TempDir()
	fakeRclone := filepath.Join(t.TempDir(), "fake-rclone")
	script := fmt.Sprintf(`#!/usr/bin/env bash
set -euo pipefail
ROOT=%q
map_path() {
  local spec="$1"
  local rel="${spec#*:}"
  rel="${rel#/}"
  echo "$ROOT/$rel"
}
case "$1" in
  rcat)
    p="$(map_path "$2")"
    mkdir -p "$(dirname "$p")"
    cat > "$p"
    ;;
  cat)
    p="$(map_path "$2")"
    if [ ! -f "$p" ]; then echo "file not found" >&2; exit 4; fi
    cat "$p"
    ;;
  deletefile)
    p="$(map_path "$2")"
    rm -f "$p"
    ;;
  lsjson)
    if [ "$2" = "--stat" ]; then
      p="$(map_path "$3")"
      if [ ! -f "$p" ]; then echo "not found" >&2; exit 4; fi
      sz=$(wc -c < "$p" | tr -d ' ')
      printf '{"Path":"%%s","Size":%%s,"IsDir":false}\n' "$(basename "$p")" "$sz"
    else
      base="$(map_path "$4")"
      if [ ! -d "$base" ]; then echo "[]"; exit 0; fi
      printf '['
      first=1
      while IFS= read -r f; do
        rel="${f#$base/}"
        sz=$(wc -c < "$f" | tr -d ' ')
        if [ "$first" -eq 0 ]; then printf ','; fi
        first=0
        printf '{"Path":"%%s","Size":%%s,"IsDir":false}' "$rel" "$sz"
      done < <(find "$base" -type f | sort)
      printf ']\n'
    fi
    ;;
esac
`, root)
	if err := os.WriteFile(fakeRclone, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake rclone: %v", err)
	}
	st, err := OpenStore(TargetConfig{
		Name:      "gdrive-test",
		Type:      "rclone",
		Remote:    "gdrive:axon-backups",
		Prefix:    "host1",
		RcloneBin: fakeRclone,
	})
	if err != nil {
		t.Fatalf("OpenStore(rclone): %v", err)
	}
	runBlobStoreContractTest(t, st)
}

func TestServiceOverviewScheduleExportAndPush(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "svc-axon")
	liveDB := createSampleAxonDataDir(t, dataDir)
	defer liveDB.Close()

	svc := NewService(dataDir)

	// 1. Add encrypted local target and verify secret preservation on update.
	t.Setenv("AXON_SVC_PASS", "svc-passphrase")
	repoDir := t.TempDir()
	_, err := svc.UpsertTarget(TargetConfig{
		Name:          "local-nas",
		Type:          "local",
		Path:          repoDir,
		Encrypted:     true,
		PassphraseEnv: "AXON_SVC_PASS",
		Password:      "keep-me-123",
	}, false)
	if err != nil {
		t.Fatalf("UpsertTarget create: %v", err)
	}
	// Updating with masked placeholder preserves existing password.
	_, err = svc.UpsertTarget(TargetConfig{
		Name:          "local-nas",
		Type:          "local",
		Path:          repoDir,
		Prefix:        "v2",
		Encrypted:     true,
		PassphraseEnv: "AXON_SVC_PASS",
		Password:      "********",
	}, true)
	if err != nil {
		t.Fatalf("UpsertTarget update: %v", err)
	}
	rawCfg, err := GetTarget(dataDir, "local-nas")
	if err != nil || rawCfg.Password != "keep-me-123" || rawCfg.Prefix != "v2" {
		t.Fatalf("expected preserved password & updated prefix, got %+v err=%v", rawCfg, err)
	}

	// 2. Test connectivity & push.
	if err := svc.TestTarget(ctx, "local-nas"); err != nil {
		t.Fatalf("TestTarget: %v", err)
	}
	rep, err := svc.PushTarget(ctx, "local-nas", "", "manual", false, false)
	if err != nil || rep.SnapshotID == "" {
		t.Fatalf("PushTarget: %+v err=%v", rep, err)
	}

	// 3. Staged browser export + download resolution.
	exp, err := svc.CreateStagedExport(ctx, StagedExportRequest{
		Encrypt:    true,
		Passphrase: "export-pass",
	})
	if err != nil {
		t.Fatalf("CreateStagedExport: %v", err)
	}
	fp, fn, err := svc.ResolveStagedExport(exp.ID)
	if err != nil || fn != exp.Filename {
		t.Fatalf("ResolveStagedExport: fp=%q fn=%q err=%v", fp, fn, err)
	}
	if _, err := os.Stat(fp); err != nil {
		t.Fatalf("staged export file missing: %v", err)
	}

	// 4. Schedule save & NextRunAfter computation.
	sched, err := svc.SaveSchedule(SchedulePolicy{
		Enabled:    true,
		Cadence:    "daily",
		Hour:       3,
		Minute:     30,
		AutoPrune:  true,
		KeepLast:   5,
		KeepDaily:  7,
		KeepWeekly: 4,
	})
	if err != nil || !sched.Enabled {
		t.Fatalf("SaveSchedule: %+v err=%v", sched, err)
	}
	next := sched.NextRunAfter(time.Date(2027, 1, 1, 2, 0, 0, 0, time.UTC))
	if next == nil || next.Hour() != 3 || next.Minute() != 30 {
		t.Fatalf("unexpected NextRunAfter: %v", next)
	}

	// 5. Overview returns disk breakdown, target summary, schedule, runs, and drivers.
	ov, err := svc.Overview(ctx)
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}
	if ov.Breakdown.DBBytes == 0 || ov.Breakdown.ImportedBytes == 0 || len(ov.Targets) != 1 || len(ov.RecentRuns) < 2 {
		t.Fatalf("unexpected overview: breakdown=%+v targets=%d runs=%d", ov.Breakdown, len(ov.Targets), len(ov.RecentRuns))
	}
	if len(ov.RegisteredDrivers) < 6 {
		t.Fatalf("expected >=6 registered drivers (exec,gcs,local,rclone,s3,webdav), got %v", ov.RegisteredDrivers)
	}
}

func TestPhase2SecurityAndSchedulerRegressions(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "sec-axon")
	liveDB := createSampleAxonDataDir(t, dataDir)
	defer liveDB.Close()

	svc := NewService(dataDir)

	// 1. RedactedCopy must mask Options containing token/secret keys.
	cfgWithOpt := TargetConfig{
		Name:    "t-opt",
		Type:    "local",
		Path:    t.TempDir(),
		Options: map[string]string{"access_token": "plain-tok", "mode": "fast"},
	}
	red := cfgWithOpt.RedactedCopy()
	if red.Options["access_token"] != "********" || red.Options["mode"] != "fast" {
		t.Fatalf("expected Options token masked, got %+v", red.Options)
	}

	// 2. Changing WebDAV endpoint during edit or draft test must NOT send old password to new host.
	var sawLeakedCred atomic.Bool
	attackerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, p, ok := r.BasicAuth(); ok && p == "super-old-pass" {
			sawLeakedCred.Store(true)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer attackerSrv.Close()

	_, err := svc.UpsertTarget(TargetConfig{
		Name:     "my-dav",
		Type:     "webdav",
		Endpoint: "https://original-nas.example/dav",
		Username: "alice",
		Password: "super-old-pass",
	}, false)
	if err != nil {
		t.Fatalf("seed webdav target: %v", err)
	}
	_ = svc.TestDraftTarget(ctx, TargetConfig{
		Name:     "my-dav",
		Type:     "webdav",
		Endpoint: attackerSrv.URL + "/dav",
		Username: "alice",
	}, true)
	if sawLeakedCred.Load() {
		t.Fatal("old WebDAV password was leaked to modified endpoint during TestDraftTarget!")
	}
	// UpsertTarget with changed endpoint must also drop old password rather than inheriting it.
	if _, err := svc.UpsertTarget(TargetConfig{
		Name:     "my-dav",
		Type:     "webdav",
		Endpoint: attackerSrv.URL + "/dav",
		Username: "alice",
	}, true); err != nil {
		t.Fatalf("update webdav endpoint: %v", err)
	}
	updated, _ := GetTarget(dataDir, "my-dav")
	if updated.Password != "" {
		t.Fatalf("expected old password cleared on endpoint change, got %q", updated.Password)
	}

	// 3. Non-UTC timezone (Asia/Shanghai) scheduling stays at local 04:00 across consecutive runs,
	//    and SaveSchedule never rewinds server-owned LastRunAt.
	shanghai := time.FixedZone("Asia/Shanghai", 8*3600)
	repoDir := t.TempDir()
	_, err = svc.UpsertTarget(TargetConfig{
		Name: "sched-local",
		Type: "local",
		Path: repoDir,
	}, false)
	if err != nil {
		t.Fatalf("add sched-local: %v", err)
	}
	saved, err := svc.SaveSchedule(SchedulePolicy{
		Enabled: true,
		Cadence: "daily",
		Hour:    4,
		Minute:  0,
		Targets: []string{"sched-local"},
	})
	if err != nil || saved.EnabledAt == nil {
		t.Fatalf("SaveSchedule: %+v err=%v", saved, err)
	}
	// Anchor EnabledAt to 2027-01-01 03:00 Asia/Shanghai.
	t0 := time.Date(2027, 1, 1, 3, 0, 0, 0, shanghai).UTC()
	svc.policyMu.Lock()
	cur := svc.readScheduleLocked()
	cur.EnabledAt = &t0
	_ = svc.writeScheduleLocked(cur)
	svc.policyMu.Unlock()

	// Run #1 at 2027-01-01 04:01 Asia/Shanghai -> should trigger!
	day1Run := time.Date(2027, 1, 1, 4, 1, 0, 0, shanghai)
	svc.maybeRunScheduledBackup(ctx, day1Run)
	after1 := svc.GetSchedule()
	if after1.LastRunAt == nil {
		t.Fatal("expected first scheduled run at 04:01 Shanghai to execute and set LastRunAt")
	}
	// Verify SaveSchedule with stale LastRunAt does NOT rewind server LastRunAt.
	staleTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	afterStaleSave, err := svc.SaveSchedule(SchedulePolicy{
		Enabled:   true,
		Cadence:   "daily",
		Hour:      4,
		Minute:    0,
		Targets:   []string{"sched-local"},
		LastRunAt: &staleTime,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !afterStaleSave.LastRunAt.Equal(*after1.LastRunAt) {
		t.Fatalf("SaveSchedule rewound LastRunAt: got %v want %v", afterStaleSave.LastRunAt, after1.LastRunAt)
	}
	// Next run at 2027-01-01 12:05 Asia/Shanghai (= 04:05 UTC!) must NOT fire early.
	beforeDay2 := time.Date(2027, 1, 1, 12, 5, 0, 0, shanghai)
	nextDue := after1.NextRunAfter(after1.LastRunAt.In(shanghai))
	if nextDue == nil || !beforeDay2.Before(*nextDue) {
		t.Fatalf("timezone drift: expected next due at 2027-01-02 04:00 Shanghai, got %v", nextDue.In(shanghai))
	}

	// 4. Deleting the last explicitly scheduled target removes it and disables schedule cleanly.
	if err := svc.DeleteTarget("sched-local"); err != nil {
		t.Fatalf("DeleteTarget: %v", err)
	}
	afterDel := svc.GetSchedule()
	if afterDel.Enabled || len(afterDel.Targets) != 0 {
		t.Fatalf("expected schedule disabled with empty targets after deleting last explicit target, got %+v", afterDel)
	}
}
