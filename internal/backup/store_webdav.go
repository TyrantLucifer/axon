package backup

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

func init() {
	RegisterDriver("webdav", newWebDAVStore)
}

// WebDAVStore implements BlobStore over standard WebDAV (Synology NAS, Nextcloud, Alist, ownCloud).
type WebDAVStore struct {
	baseURL  *url.URL
	prefix   string
	username string
	password string
	client   *http.Client
}

func newWebDAVStore(cfg TargetConfig) (BlobStore, error) {
	rawURL := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	if rawURL == "" {
		return nil, errors.New("webdav backup store requires endpoint URL")
	}
	if !strings.Contains(rawURL, "://") {
		rawURL = "https://" + rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid webdav endpoint %q", cfg.Endpoint)
	}
	u.Path = strings.TrimRight(u.Path, "/")

	pref := strings.Trim(strings.ReplaceAll(strings.TrimSpace(cfg.Prefix), "\\", "/"), "/")
	if pref != "" {
		normPref, err := normalizeStoreKey(pref)
		if err != nil {
			return nil, fmt.Errorf("invalid webdav prefix %q: %w", cfg.Prefix, err)
		}
		pref = normPref
	}

	return &WebDAVStore{
		baseURL:  u,
		prefix:   pref,
		username: strings.TrimSpace(cfg.Username),
		password: cfg.EffectivePassword(),
		client:   &http.Client{Timeout: 5 * time.Minute},
	}, nil
}

func (w *WebDAVStore) Type() string { return "webdav" }

func (w *WebDAVStore) fullKey(key string) (string, error) {
	clean, err := normalizeStoreKey(key)
	if err != nil {
		return "", err
	}
	if w.prefix == "" {
		return clean, nil
	}
	return w.prefix + "/" + clean, nil
}

func (w *WebDAVStore) rootPath() string {
	base := strings.TrimRight(w.baseURL.Path, "/")
	if w.prefix == "" {
		return base
	}
	return base + "/" + w.prefix
}

func (w *WebDAVStore) urlForRelPath(rel string) string {
	u := *w.baseURL
	var segs []string
	if bp := strings.Trim(u.Path, "/"); bp != "" {
		for _, s := range strings.Split(bp, "/") {
			segs = append(segs, url.PathEscape(s))
		}
	}
	if rel != "" {
		for _, s := range strings.Split(strings.Trim(rel, "/"), "/") {
			if s != "" {
				segs = append(segs, url.PathEscape(s))
			}
		}
	}
	u.Path = ""
	u.RawPath = ""
	return u.Scheme + "://" + u.Host + "/" + strings.Join(segs, "/")
}

func (w *WebDAVStore) doReq(ctx context.Context, method, rawURL string, body io.Reader, contentLen int64, headers map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	if contentLen > 0 {
		req.ContentLength = contentLen
	}
	if w.username != "" || w.password != "" {
		req.SetBasicAuth(w.username, w.password)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return w.client.Do(req)
}

func (w *WebDAVStore) ensureParentDirs(ctx context.Context, fk string) error {
	dir := path.Dir(fk)
	if dir == "." || dir == "/" || dir == "" {
		return nil
	}
	parts := strings.Split(dir, "/")
	cur := ""
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		if cur == "" {
			cur = seg
		} else {
			cur += "/" + seg
		}
		resp, err := w.doReq(ctx, "MKCOL", w.urlForRelPath(cur), nil, 0, nil)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		// 201 Created, 405 Method Not Allowed (already exists), 301/302/409 (exists) are acceptable.
		if resp.StatusCode != http.StatusCreated &&
			resp.StatusCode != http.StatusMethodNotAllowed &&
			resp.StatusCode != http.StatusOK &&
			resp.StatusCode != http.StatusNoContent &&
			resp.StatusCode != http.StatusMovedPermanently &&
			resp.StatusCode != http.StatusConflict {
			return fmt.Errorf("webdav MKCOL %q failed (HTTP %d)", cur, resp.StatusCode)
		}
	}
	return nil
}

func (w *WebDAVStore) Put(ctx context.Context, key string, r io.Reader, _ int64) error {
	fk, err := w.fullKey(key)
	if err != nil {
		return err
	}
	payload, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("read webdav body %q: %w", key, err)
	}
	if err := w.ensureParentDirs(ctx, fk); err != nil {
		return err
	}
	resp, err := w.doReq(ctx, http.MethodPut, w.urlForRelPath(fk), bytes.NewReader(payload), int64(len(payload)), map[string]string{
		"Content-Type": "application/octet-stream",
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	return fmt.Errorf("webdav PUT %q failed (HTTP %d): %s", fk, resp.StatusCode, strings.TrimSpace(string(raw)))
}

func (w *WebDAVStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	fk, err := w.fullKey(key)
	if err != nil {
		return nil, err
	}
	resp, err := w.doReq(ctx, http.MethodGet, w.urlForRelPath(fk), nil, 0, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		return resp.Body, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	return nil, fmt.Errorf("webdav GET %q failed (HTTP %d): %s", fk, resp.StatusCode, strings.TrimSpace(string(raw)))
}

func (w *WebDAVStore) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	cleanKey, err := normalizeStoreKey(key)
	if err != nil {
		return ObjectInfo{}, err
	}
	fk, err := w.fullKey(cleanKey)
	if err != nil {
		return ObjectInfo{}, err
	}
	resp, err := w.doReq(ctx, http.MethodHead, w.urlForRelPath(fk), nil, 0, nil)
	if err != nil {
		return ObjectInfo{}, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode == http.StatusNotFound {
		return ObjectInfo{}, fmt.Errorf("%w: %s", ErrNotFound, cleanKey)
	}
	if resp.StatusCode != http.StatusOK {
		return ObjectInfo{}, fmt.Errorf("webdav HEAD %q failed (HTTP %d)", fk, resp.StatusCode)
	}
	sz := resp.ContentLength
	if sz < 0 {
		if v, pErr := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64); pErr == nil {
			sz = v
		}
	}
	var mod time.Time
	if lm := resp.Header.Get("Last-Modified"); lm != "" {
		if t, tErr := http.ParseTime(lm); tErr == nil {
			mod = t.UTC()
		}
	}
	return ObjectInfo{Key: cleanKey, Size: sz, ModTime: mod}, nil
}

type davMultistatus struct {
	Responses []davResponse `xml:"response"`
}

type davResponse struct {
	Href      string        `xml:"href"`
	PropStats []davPropStat `xml:"propstat"`
}

type davPropStat struct {
	Prop   davProp `xml:"prop"`
	Status string  `xml:"status"`
}

type davProp struct {
	ContentLength string `xml:"getcontentlength"`
	LastModified  string `xml:"getlastmodified"`
	ResourceType  struct {
		Collection *struct{} `xml:"collection"`
	} `xml:"resourcetype"`
}

func (w *WebDAVStore) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	normPrefix := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(prefix), "\\", "/"), "/")
	searchRel := w.prefix
	if normPrefix != "" {
		// Walk the directory prefix of normPrefix so PROPFIND targets a collection.
		dirPart := strings.TrimRight(normPrefix, "/")
		if !strings.HasSuffix(normPrefix, "/") && strings.Contains(normPrefix, "/") {
			dirPart = path.Dir(normPrefix)
		}
		if dirPart != "" && dirPart != "." {
			if searchRel == "" {
				searchRel = dirPart
			} else {
				searchRel = searchRel + "/" + dirPart
			}
		}
	}

	var out []ObjectInfo
	seen := map[string]bool{}
	if err := w.walkPropfind(ctx, searchRel, normPrefix, seen, &out); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (w *WebDAVStore) walkPropfind(ctx context.Context, relDir, normPrefix string, seen map[string]bool, out *[]ObjectInfo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	reqURL := w.urlForRelPath(relDir)
	if !strings.HasSuffix(reqURL, "/") {
		reqURL += "/"
	}
	resp, err := w.doReq(ctx, "PROPFIND", reqURL, nil, 0, map[string]string{
		"Depth": "1",
	})
	if err != nil {
		return err
	}
	body, rErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if rErr != nil {
		return rErr
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode != http.StatusMultiStatus && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("webdav PROPFIND %q failed (HTTP %d): %s", relDir, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var ms davMultistatus
	if err := xml.Unmarshal(body, &ms); err != nil {
		return fmt.Errorf("parse webdav multistatus XML: %w", err)
	}

	rootBase := strings.TrimRight(w.rootPath(), "/")
	curFull := strings.TrimRight(strings.TrimRight(w.baseURL.Path, "/")+"/"+strings.Trim(relDir, "/"), "/")
	if relDir == "" {
		curFull = strings.TrimRight(w.baseURL.Path, "/")
	}

	var subDirs []string
	for _, r := range ms.Responses {
		hrefPath := r.Href
		if parsed, pErr := url.Parse(r.Href); pErr == nil && parsed.Path != "" {
			hrefPath = parsed.Path
		}
		if unesc, uErr := url.PathUnescape(hrefPath); uErr == nil {
			hrefPath = unesc
		}
		trimmedHref := strings.TrimRight(hrefPath, "/")
		if trimmedHref == curFull {
			continue // skip self collection entry
		}

		isDir := strings.HasSuffix(hrefPath, "/")
		var size int64
		var mod time.Time
		for _, ps := range r.PropStats {
			if ps.Prop.ResourceType.Collection != nil {
				isDir = true
			}
			if ps.Prop.ContentLength != "" {
				if sz, err := strconv.ParseInt(strings.TrimSpace(ps.Prop.ContentLength), 10, 64); err == nil {
					size = sz
				}
			}
			if ps.Prop.LastModified != "" {
				if t, err := http.ParseTime(strings.TrimSpace(ps.Prop.LastModified)); err == nil {
					mod = t.UTC()
				}
			}
		}

		// Compute key relative to store root (baseURL.Path + prefix).
		relToRoot := strings.TrimPrefix(trimmedHref, rootBase)
		relToRoot = strings.TrimPrefix(relToRoot, "/")
		if relToRoot == "" {
			continue
		}
		if isDir {
			nextRel := relToRoot
			if w.prefix != "" {
				nextRel = w.prefix + "/" + relToRoot
			}
			if !seen["dir:"+nextRel] {
				seen["dir:"+nextRel] = true
				subDirs = append(subDirs, nextRel)
			}
			continue
		}
		if normPrefix != "" && !strings.HasPrefix(relToRoot, normPrefix) {
			continue
		}
		if seen["file:"+relToRoot] {
			continue
		}
		seen["file:"+relToRoot] = true
		*out = append(*out, ObjectInfo{Key: relToRoot, Size: size, ModTime: mod})
	}

	for _, sd := range subDirs {
		if err := w.walkPropfind(ctx, sd, normPrefix, seen, out); err != nil {
			return err
		}
	}
	return nil
}

func (w *WebDAVStore) Delete(ctx context.Context, key string) error {
	fk, err := w.fullKey(key)
	if err != nil {
		return err
	}
	resp, err := w.doReq(ctx, http.MethodDelete, w.urlForRelPath(fk), nil, 0, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("webdav DELETE %q failed (HTTP %d)", fk, resp.StatusCode)
}
