package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/agentlog"
)

const (
	// Soft batching threshold for small files; files larger than this are streamed individually
	// with zero size limit (never skipped).
	maxUploadBatchBytes = 32 << 20
)

type localSessionFile = agentlog.SessionFile

func defaultLocalHostTag() string {
	if env := sanitizeHostSegment(os.Getenv("AXON_HOST"), ""); env != "" {
		return env
	}
	if cfg := loadClientConfig(); cfg.Host != "" {
		return sanitizeHostSegment(cfg.Host, runtime.GOOS)
	}
	if runtime.GOOS == "darwin" {
		return "mac"
	}
	if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
		short := strings.SplitN(h, ".", 2)[0]
		return sanitizeHostSegment(short, runtime.GOOS)
	}
	return runtime.GOOS
}

func sanitizeHostSegment(s, fallback string) string {
	return agentlog.SanitizeSegment(s, fallback)
}

func parseAgentFilter(raw string) map[string]bool {
	return agentlog.ParseAgentFilter(raw)
}

func scanLocalAgentSessions(home string, allowed map[string]bool, cutoff time.Time) []localSessionFile {
	return agentlog.ScanLocalSessions(home, allowed, cutoff)
}

func buildUploadBatches(files []localSessionFile, maxFiles int, maxBytes int64) [][]localSessionFile {
	var batches [][]localSessionFile
	var cur []localSessionFile
	var curBytes int64
	curAdapter := ""

	flush := func() {
		if len(cur) > 0 {
			batches = append(batches, cur)
			cur = nil
			curBytes = 0
		}
	}

	for _, f := range files {
		if curAdapter != "" && f.Adapter != curAdapter {
			flush()
		}
		if len(cur) >= maxFiles || (len(cur) > 0 && curBytes+f.Size > maxBytes) {
			flush()
		}
		curAdapter = f.Adapter
		cur = append(cur, f)
		curBytes += f.Size
	}
	flush()
	return batches
}

func fetchRemoteManifestWithToken(ctx context.Context, serverURL, sourceHost, bearerToken string) (map[string]int64, error) {
	client := &http.Client{Timeout: 15 * time.Second}
	endpoint := serverURL + "/api/v1/external-sessions/manifest?source_host=" + url.QueryEscape(sourceHost)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if tok := strings.TrimSpace(bearerToken); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// Older axond without manifest endpoint: degrade gracefully to full upload.
		return map[string]int64{}, nil
	}
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var payload struct {
		Files map[string]int64 `json:"files"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}
	if payload.Files == nil {
		return map[string]int64{}, nil
	}
	return payload.Files, nil
}

type uploadBatchResponse struct {
	Uploaded int               `json:"uploaded"`
	Indexed  int               `json:"indexed"`
	Adopted  []json.RawMessage `json:"adopted"`
	Failed   []string          `json:"failed"`
}

func uploadBatchWithToken(ctx context.Context, client *http.Client, serverURL, sourceHost, adapter string, batch []localSessionFile, autoAdoptMode string, projectID, bearerToken string) (uploadBatchResponse, error) {
	mtimes := make(map[string]int64, len(batch))
	for _, f := range batch {
		if !f.ModTime.IsZero() {
			mtimes[f.CanonName] = f.ModTime.Unix()
		}
	}
	mtimesJSON, _ := json.Marshal(mtimes)

	var localOpenFailed []string
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	contentType := mw.FormDataContentType()

	go func() {
		var writeErr error
		defer func() {
			if closeErr := mw.Close(); closeErr != nil && writeErr == nil {
				writeErr = closeErr
			}
			_ = pw.CloseWithError(writeErr)
		}()

		if writeErr = mw.WriteField("source_host", sourceHost); writeErr != nil {
			return
		}
		if writeErr = mw.WriteField("adapter", adapter); writeErr != nil {
			return
		}
		if len(mtimes) > 0 {
			if writeErr = mw.WriteField("file_mtimes", string(mtimesJSON)); writeErr != nil {
				return
			}
		}
		mode := strings.ToLower(strings.TrimSpace(autoAdoptMode))
		if mode == "true" || mode == "false" || mode == "auto" {
			if writeErr = mw.WriteField("auto_adopt", mode); writeErr != nil {
				return
			}
		}
		if mode != "false" && strings.TrimSpace(projectID) != "" {
			if writeErr = mw.WriteField("project_id", strings.TrimSpace(projectID)); writeErr != nil {
				return
			}
		}

		for _, f := range batch {
			src, err := os.Open(f.AbsPath)
			if err != nil {
				localOpenFailed = append(localOpenFailed, fmt.Sprintf("%s: open failed: %v", f.CanonName, err))
				continue
			}
			// Always send f.CanonName (no path separators) because Go's mime/multipart Part.FileName()
			// strips directory prefixes via filepath.Base on the server side.
			part, err := mw.CreateFormFile("files", f.CanonName)
			if err != nil {
				_ = src.Close()
				writeErr = err
				return
			}
			if _, err := io.Copy(part, src); err != nil {
				_ = src.Close()
				writeErr = err
				return
			}
			_ = src.Close()
		}
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL+"/api/v1/external-sessions/upload", pr)
	if err != nil {
		_ = pr.Close()
		return uploadBatchResponse{}, err
	}
	req.Header.Set("Content-Type", contentType)
	if tok := strings.TrimSpace(bearerToken); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := client.Do(req)
	if err != nil {
		_ = pr.Close()
		return uploadBatchResponse{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return uploadBatchResponse{}, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out uploadBatchResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return uploadBatchResponse{}, err
	}
	if len(localOpenFailed) > 0 {
		out.Failed = append(localOpenFailed, out.Failed...)
	}
	return out, nil
}
