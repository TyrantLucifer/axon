package backup

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// runBlobStoreContractTest verifies any BlobStore implementation satisfies the SPI contract.
func runBlobStoreContractTest(t *testing.T, st BlobStore) {
	t.Helper()
	ctx := context.Background()

	// Missing object returns ErrNotFound.
	if _, err := st.Stat(ctx, "missing/object.bin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Stat missing: got %v, want ErrNotFound", err)
	}
	if _, err := st.Get(ctx, "missing/object.bin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get missing: got %v, want ErrNotFound", err)
	}

	// Put + Stat + Get round-trip.
	payloadA := []byte("chunk-payload-alpha-1234567890")
	payloadB := []byte("chunk-payload-beta-abcdefghij")
	if err := st.Put(ctx, "objects/aa/alpha", bytes.NewReader(payloadA), int64(len(payloadA))); err != nil {
		t.Fatalf("Put alpha: %v", err)
	}
	if err := st.Put(ctx, "objects/bb/beta", bytes.NewReader(payloadB), int64(len(payloadB))); err != nil {
		t.Fatalf("Put beta: %v", err)
	}
	if err := st.Put(ctx, "snapshots/snap1.json", strings.NewReader(`{"id":"snap1"}`), 14); err != nil {
		t.Fatalf("Put snap1: %v", err)
	}

	info, err := st.Stat(ctx, "objects/aa/alpha")
	if err != nil {
		t.Fatalf("Stat alpha: %v", err)
	}
	if info.Size != int64(len(payloadA)) || info.Key != "objects/aa/alpha" {
		t.Fatalf("Stat alpha mismatch: %+v", info)
	}

	rc, err := st.Get(ctx, "objects/aa/alpha")
	if err != nil {
		t.Fatalf("Get alpha: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, payloadA) {
		t.Fatalf("Get alpha content mismatch: got %q err=%v", got, err)
	}

	// Prefix listing.
	objs, err := st.List(ctx, "objects/")
	if err != nil {
		t.Fatalf("List objects/: %v", err)
	}
	if len(objs) != 2 || objs[0].Key != "objects/aa/alpha" || objs[1].Key != "objects/bb/beta" {
		t.Fatalf("List objects/ mismatch: %+v", objs)
	}

	// TestStore connectivity probe helper.
	if err := TestStore(ctx, st); err != nil {
		t.Fatalf("TestStore failed: %v", err)
	}

	// Delete + idempotent second delete.
	if err := st.Delete(ctx, "objects/aa/alpha"); err != nil {
		t.Fatalf("Delete alpha: %v", err)
	}
	if err := st.Delete(ctx, "objects/aa/alpha"); err != nil {
		t.Fatalf("idempotent Delete alpha: %v", err)
	}
	if _, err := st.Stat(ctx, "objects/aa/alpha"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Stat after delete: got %v, want ErrNotFound", err)
	}
}

func TestLocalStoreContract(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenStore(TargetConfig{
		Name:   "local-test",
		Type:   "local",
		Path:   dir,
		Prefix: "primary/node1",
	})
	if err != nil {
		t.Fatalf("OpenStore(local): %v", err)
	}
	runBlobStoreContractTest(t, st)
}

func TestS3StoreContractAndPaginationAndRetry(t *testing.T) {
	var (
		mu           sync.Mutex
		objects      = map[string][]byte{}
		transient503 atomic.Int32
		sawSigV4     atomic.Bool
	)
	transient503.Store(1) // Fail the very first PUT with 503 to verify retry behavior.

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") {
			sawSigV4.Store(true)
		}
		// Path-style: /<bucket>/<key...>
		trimmed := strings.TrimPrefix(r.URL.Path, "/")
		bucket, key, _ := strings.Cut(trimmed, "/")
		if bucket != "axon-test-bucket" {
			http.Error(w, "wrong bucket", http.StatusNotFound)
			return
		}

		// ListObjectsV2 with page size 1 to force multi-page continuation-token handling.
		if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
			prefix := r.URL.Query().Get("prefix")
			token := r.URL.Query().Get("continuation-token")
			mu.Lock()
			var keys []string
			for k := range objects {
				if prefix == "" || strings.HasPrefix(k, prefix) {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			start := 0
			if token != "" {
				start, _ = strconv.Atoi(token)
			}
			type content struct {
				Key          string `xml:"Key"`
				Size         int64  `xml:"Size"`
				LastModified string `xml:"LastModified"`
			}
			type listResp struct {
				XMLName               xml.Name  `xml:"ListBucketResult"`
				IsTruncated           bool      `xml:"IsTruncated"`
				NextContinuationToken string    `xml:"NextContinuationToken,omitempty"`
				Contents              []content `xml:"Contents"`
			}
			resp := listResp{}
			if start < len(keys) {
				k := keys[start]
				resp.Contents = append(resp.Contents, content{
					Key:          k,
					Size:         int64(len(objects[k])),
					LastModified: time.Now().UTC().Format(time.RFC3339),
				})
				if start+1 < len(keys) {
					resp.IsTruncated = true
					resp.NextContinuationToken = strconv.Itoa(start + 1)
				}
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			_ = xml.NewEncoder(w).Encode(resp)
			return
		}

		switch r.Method {
		case http.MethodPut:
			if transient503.Add(-1) >= 0 {
				http.Error(w, "temporary overload", http.StatusServiceUnavailable)
				return
			}
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			objects[key] = body
			mu.Unlock()
			w.WriteHeader(http.StatusOK)

		case http.MethodHead:
			mu.Lock()
			data, ok := objects[key]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
			w.WriteHeader(http.StatusOK)

		case http.MethodGet:
			mu.Lock()
			data, ok := objects[key]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)

		case http.MethodDelete:
			mu.Lock()
			delete(objects, key)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	pathStyle := true
	st, err := OpenStore(TargetConfig{
		Name:      "s3-mock",
		Type:      "s3",
		Preset:    "qiniu",
		Endpoint:  srv.URL,
		Bucket:    "axon-test-bucket",
		Region:    "cn-east-1",
		Prefix:    "devbox",
		PathStyle: &pathStyle,
		AccessKey: "AKIA_TEST",
		SecretKey: "SECRET_TEST",
	})
	if err != nil {
		t.Fatalf("OpenStore(s3): %v", err)
	}
	runBlobStoreContractTest(t, st)
	if !sawSigV4.Load() {
		t.Fatal("expected SigV4 Authorization header on S3 requests")
	}
}

func TestS3Presets(t *testing.T) {
	for _, tc := range []struct {
		preset   string
		wantHost string
	}{
		{preset: "qiniu", wantHost: "mybkt.s3.cn-east-1.qiniucs.com"},
		{preset: "gcs-s3", wantHost: "storage.googleapis.com"},
		{preset: "oss", wantHost: "mybkt.oss-cn-hangzhou.aliyuncs.com"},
	} {
		st, err := OpenStore(TargetConfig{
			Type:   "s3",
			Preset: tc.preset,
			Bucket: "mybkt",
		})
		if err != nil {
			t.Fatalf("preset %s: %v", tc.preset, err)
		}
		s3st := st.(*S3Store)
		rawURL, _ := s3st.buildURL("repo.json", nil)
		if !strings.Contains(rawURL, tc.wantHost) {
			t.Fatalf("preset %s URL %q does not contain %q", tc.preset, rawURL, tc.wantHost)
		}
	}
}

func TestExecStoreContract(t *testing.T) {
	root := t.TempDir()
	scriptPath := filepath.Join(t.TempDir(), "mock_adapter.sh")
	script := `#!/usr/bin/env bash
set -euo pipefail
ROOT="$AXON_TEST_ROOT"
OP="$1"
KEY="$2"
case "$OP" in
  put)
    mkdir -p "$(dirname "$ROOT/$KEY")"
    cat > "$ROOT/$KEY"
    ;;
  get)
    if [ ! -f "$ROOT/$KEY" ]; then
      echo "NOT_FOUND" >&2
      exit 44
    fi
    cat "$ROOT/$KEY"
    ;;
  stat)
    if [ ! -f "$ROOT/$KEY" ]; then
      echo "NOT_FOUND" >&2
      exit 44
    fi
    SZ=$(wc -c < "$ROOT/$KEY" | tr -d ' ')
    printf '{"key":"%s","size":%s}\n' "$KEY" "$SZ"
    ;;
  list)
    if [ ! -d "$ROOT" ]; then exit 0; fi
    find "$ROOT" -type f | sort | while IFS= read -r f; do
      rel="${f#$ROOT/}"
      if [ -z "$KEY" ] || [[ "$rel" == "$KEY"* ]]; then
        sz=$(wc -c < "$f" | tr -d ' ')
        printf '{"key":"%s","size":%s}\n' "$rel" "$sz"
      fi
    done
    ;;
  delete)
    rm -f "$ROOT/$KEY"
    ;;
esac
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write adapter script: %v", err)
	}
	st, err := OpenStore(TargetConfig{
		Name:    "exec-mock",
		Type:    "exec",
		Command: scriptPath,
		Prefix:  "custom-prefix",
		Env:     map[string]string{"AXON_TEST_ROOT": root},
	})
	if err != nil {
		t.Fatalf("OpenStore(exec): %v", err)
	}
	runBlobStoreContractTest(t, st)
}

func TestTargetConfigStoreAndRedaction(t *testing.T) {
	dataDir := t.TempDir()
	cfg := TargetConfig{
		Name:          "qiniu-prod",
		Type:          "s3",
		Preset:        "qiniu",
		Bucket:        "axon-backups",
		AccessKey:     "AKIA1234567890",
		SecretKey:     "SUPERSECRETVALUE",
		Encrypted:     true,
		PassphraseEnv: "AXON_BACKUP_PASS",
	}
	if err := SaveTarget(dataDir, cfg, false); err != nil {
		t.Fatalf("SaveTarget: %v", err)
	}
	if err := SaveTarget(dataDir, cfg, false); !errors.Is(err, ErrTargetExists) {
		t.Fatalf("expected ErrTargetExists on duplicate save, got %v", err)
	}

	got, err := GetTarget(dataDir, "qiniu-prod")
	if err != nil {
		t.Fatalf("GetTarget: %v", err)
	}
	redacted := got.RedactedCopy()
	if redacted.SecretKey != "********" || strings.Contains(redacted.AccessKey, "1234567") {
		t.Fatalf("expected secrets redacted, got %+v", redacted)
	}

	if err := RemoveTarget(dataDir, "qiniu-prod"); err != nil {
		t.Fatalf("RemoveTarget: %v", err)
	}
	if _, err := GetTarget(dataDir, "qiniu-prod"); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("expected ErrTargetNotFound after remove, got %v", err)
	}
}
