package backup

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

func init() {
	RegisterDriver("s3", newS3Store)
}

// S3Preset describes default connection parameters for common S3-compatible object storage providers.
type S3Preset struct {
	Name            string
	DefaultRegion   string
	DefaultEndpoint string // may contain %s for region
	PathStyle       bool
	Description     string
}

var s3Presets = map[string]S3Preset{
	"s3": {
		Name:            "s3",
		DefaultRegion:   "us-east-1",
		DefaultEndpoint: "https://s3.%s.amazonaws.com",
		PathStyle:       false,
		Description:     "Amazon S3",
	},
	"aws": {
		Name:            "aws",
		DefaultRegion:   "us-east-1",
		DefaultEndpoint: "https://s3.%s.amazonaws.com",
		PathStyle:       false,
		Description:     "Amazon S3",
	},
	"qiniu": {
		Name:            "qiniu",
		DefaultRegion:   "cn-east-1",
		DefaultEndpoint: "https://s3.%s.qiniucs.com",
		PathStyle:       false,
		Description:     "Qiniu Kodo (S3-compatible endpoint)",
	},
	"gcs": {
		Name:            "gcs",
		DefaultRegion:   "auto",
		DefaultEndpoint: "https://storage.googleapis.com",
		PathStyle:       true,
		Description:     "Google Cloud Storage (S3 Interoperability HMAC)",
	},
	"gcs-s3": {
		Name:            "gcs-s3",
		DefaultRegion:   "auto",
		DefaultEndpoint: "https://storage.googleapis.com",
		PathStyle:       true,
		Description:     "Google Cloud Storage (S3 Interoperability HMAC)",
	},
	"oss": {
		Name:            "oss",
		DefaultRegion:   "oss-cn-hangzhou",
		DefaultEndpoint: "https://%s.aliyuncs.com",
		PathStyle:       false,
		Description:     "Alibaba Cloud OSS (S3-compatible)",
	},
	"cos": {
		Name:            "cos",
		DefaultRegion:   "ap-shanghai",
		DefaultEndpoint: "https://cos.%s.myqcloud.com",
		PathStyle:       false,
		Description:     "Tencent Cloud COS (S3-compatible)",
	},
	"r2": {
		Name:          "r2",
		DefaultRegion: "auto",
		PathStyle:     true,
		Description:   "Cloudflare R2",
	},
	"tos": {
		Name:            "tos",
		DefaultRegion:   "cn-beijing",
		DefaultEndpoint: "https://tos-s3-%s.volces.com",
		PathStyle:       false,
		Description:     "Volcengine TOS (S3-compatible)",
	},
	"minio": {
		Name:          "minio",
		DefaultRegion: "us-east-1",
		PathStyle:     true,
		Description:   "MinIO / Self-hosted S3",
	},
}

// LookupS3Preset returns preset defaults for a provider alias (e.g. "qiniu", "gcs-s3", "r2").
func LookupS3Preset(name string) (S3Preset, bool) {
	p, ok := s3Presets[strings.ToLower(strings.TrimSpace(name))]
	return p, ok
}

// S3Store implements BlobStore over any S3-compatible object storage using pure Go SigV4.
// It keeps Axon free of heavy multi-megabyte cloud SDK dependencies while supporting
// Qiniu Kodo, Google Cloud Storage (HMAC S3 Interop), AWS S3, Aliyun OSS, Tencent COS,
// Cloudflare R2, Volcengine TOS, and MinIO.
type S3Store struct {
	endpoint  *url.URL
	bucket    string
	region    string
	prefix    string
	pathStyle bool
	accessKey string
	secretKey string
	client    *http.Client
	nowFn     func() time.Time
}

func newS3Store(cfg TargetConfig) (BlobStore, error) {
	presetName := strings.ToLower(strings.TrimSpace(cfg.Preset))
	preset, hasPreset := LookupS3Preset(presetName)

	region := strings.TrimSpace(cfg.Region)
	if region == "" && hasPreset {
		region = preset.DefaultRegion
	}
	if region == "" {
		region = "us-east-1"
	}

	rawEndpoint := strings.TrimSpace(cfg.Endpoint)
	if rawEndpoint == "" && hasPreset && preset.DefaultEndpoint != "" {
		if strings.Contains(preset.DefaultEndpoint, "%s") {
			rawEndpoint = fmt.Sprintf(preset.DefaultEndpoint, region)
		} else {
			rawEndpoint = preset.DefaultEndpoint
		}
	}
	if rawEndpoint == "" {
		return nil, errors.New("s3 backup store requires endpoint (or a preset with default endpoint)")
	}
	if !strings.Contains(rawEndpoint, "://") {
		rawEndpoint = "https://" + rawEndpoint
	}
	u, err := url.Parse(rawEndpoint)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid s3 endpoint %q", cfg.Endpoint)
	}
	u.Path = strings.TrimRight(u.Path, "/")

	bucket := strings.TrimSpace(cfg.Bucket)
	if bucket == "" {
		return nil, errors.New("s3 backup store requires bucket")
	}

	pathStyle := false
	if cfg.PathStyle != nil {
		pathStyle = *cfg.PathStyle
	} else if hasPreset {
		pathStyle = preset.PathStyle
	} else if isIPOrLocalhost(u.Hostname()) {
		pathStyle = true
	}

	pref := strings.Trim(strings.ReplaceAll(strings.TrimSpace(cfg.Prefix), "\\", "/"), "/")
	if pref != "" {
		normPref, err := normalizeStoreKey(pref)
		if err != nil {
			return nil, fmt.Errorf("invalid s3 prefix %q: %w", cfg.Prefix, err)
		}
		pref = normPref
	}

	return &S3Store{
		endpoint:  u,
		bucket:    bucket,
		region:    region,
		prefix:    pref,
		pathStyle: pathStyle,
		accessKey: cfg.EffectiveAccessKey(),
		secretKey: cfg.EffectiveSecretKey(),
		client: &http.Client{
			Timeout: 5 * time.Minute,
		},
		nowFn: time.Now,
	}, nil
}

func (s *S3Store) Type() string { return "s3" }

func (s *S3Store) fullKey(key string) (string, error) {
	clean, err := normalizeStoreKey(key)
	if err != nil {
		return "", err
	}
	if s.prefix == "" {
		return clean, nil
	}
	return s.prefix + "/" + clean, nil
}

func (s *S3Store) stripPrefix(fullKey string) (string, bool) {
	if s.prefix == "" {
		return fullKey, true
	}
	p := s.prefix + "/"
	if !strings.HasPrefix(fullKey, p) {
		return "", false
	}
	return strings.TrimPrefix(fullKey, p), true
}

func (s *S3Store) buildURL(objectKey string, query url.Values) (string, string) {
	u := *s.endpoint
	var pathParts []string
	if basePath := strings.Trim(u.Path, "/"); basePath != "" {
		pathParts = append(pathParts, basePath)
	}
	if s.pathStyle {
		pathParts = append(pathParts, s.bucket)
	} else {
		u.Host = s.bucket + "." + u.Host
	}
	if objectKey != "" {
		for _, seg := range strings.Split(objectKey, "/") {
			pathParts = append(pathParts, s3Escape(seg))
		}
	}
	canonicalURI := "/" + strings.Join(pathParts, "/")
	if len(pathParts) == 0 {
		canonicalURI = "/"
	}
	u.Path = ""
	u.RawPath = ""
	rawURL := u.Scheme + "://" + u.Host + canonicalURI
	if len(query) > 0 {
		rawURL += "?" + canonicalQueryString(query)
	}
	return rawURL, canonicalURI
}

func (s *S3Store) Put(ctx context.Context, key string, r io.Reader, _ int64) error {
	fk, err := s.fullKey(key)
	if err != nil {
		return err
	}
	// Buffer chunk/manifest bytes (CAS chunks are bounded to <= 4 MiB) so we can compute exact
	// x-amz-content-sha256 (required by Qiniu/OSS/GCS/MinIO) and retry cleanly on transient 5xx.
	payload, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("read s3 put body for %q: %w", key, err)
	}
	sum := sha256.Sum256(payload)
	payloadHash := hex.EncodeToString(sum[:])

	return s.doWithRetry(ctx, func() error {
		resp, err := s.doRequest(ctx, http.MethodPut, fk, nil, bytes.NewReader(payload), int64(len(payload)), payloadHash)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			_, _ = io.Copy(io.Discard, resp.Body)
			return nil
		}
		return s3StatusError("PUT", fk, resp)
	})
}

func (s *S3Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	fk, err := s.fullKey(key)
	if err != nil {
		return nil, err
	}
	const emptyHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	var rc io.ReadCloser
	err = s.doWithRetry(ctx, func() error {
		resp, err := s.doRequest(ctx, http.MethodGet, fk, nil, nil, 0, emptyHash)
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusOK {
			rc = resp.Body
			return nil
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return fmt.Errorf("%w: %s", ErrNotFound, key)
		}
		return s3StatusError("GET", fk, resp)
	})
	if err != nil {
		return nil, err
	}
	return rc, nil
}

func (s *S3Store) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	cleanKey, err := normalizeStoreKey(key)
	if err != nil {
		return ObjectInfo{}, err
	}
	fk, err := s.fullKey(cleanKey)
	if err != nil {
		return ObjectInfo{}, err
	}
	const emptyHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	var info ObjectInfo
	err = s.doWithRetry(ctx, func() error {
		resp, err := s.doRequest(ctx, http.MethodHead, fk, nil, nil, 0, emptyHash)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.StatusCode == http.StatusOK {
			size := resp.ContentLength
			if size < 0 {
				if v, pErr := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64); pErr == nil {
					size = v
				}
			}
			var modTime time.Time
			if lm := resp.Header.Get("Last-Modified"); lm != "" {
				if t, tErr := http.ParseTime(lm); tErr == nil {
					modTime = t.UTC()
				}
			}
			info = ObjectInfo{Key: cleanKey, Size: size, ModTime: modTime}
			return nil
		}
		if resp.StatusCode == http.StatusNotFound {
			return fmt.Errorf("%w: %s", ErrNotFound, cleanKey)
		}
		return s3StatusError("HEAD", fk, resp)
	})
	return info, err
}

type listBucketResultV2 struct {
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
	Contents              []struct {
		Key          string `xml:"Key"`
		Size         int64  `xml:"Size"`
		LastModified string `xml:"LastModified"`
	} `xml:"Contents"`
}

func (s *S3Store) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	normPrefix := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(prefix), "\\", "/"), "/")
	fullPrefix := normPrefix
	if s.prefix != "" {
		if normPrefix == "" {
			fullPrefix = s.prefix + "/"
		} else {
			fullPrefix = s.prefix + "/" + normPrefix
		}
	}
	const emptyHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	var (
		out   []ObjectInfo
		token string
	)
	for {
		q := url.Values{}
		q.Set("list-type", "2")
		if fullPrefix != "" {
			q.Set("prefix", fullPrefix)
		}
		if token != "" {
			q.Set("continuation-token", token)
		}
		var page listBucketResultV2
		err := s.doWithRetry(ctx, func() error {
			resp, err := s.doRequest(ctx, http.MethodGet, "", q, nil, 0, emptyHash)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return s3StatusError("LIST", fullPrefix, resp)
			}
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				return err
			}
			page = listBucketResultV2{}
			if err := xml.Unmarshal(body, &page); err != nil {
				return fmt.Errorf("parse s3 ListObjectsV2 XML: %w", err)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		for _, item := range page.Contents {
			rel, ok := s.stripPrefix(item.Key)
			if !ok || rel == "" {
				continue
			}
			if normPrefix != "" && !strings.HasPrefix(rel, normPrefix) {
				continue
			}
			var mod time.Time
			if item.LastModified != "" {
				if t, err := time.Parse(time.RFC3339Nano, item.LastModified); err == nil {
					mod = t.UTC()
				} else if t, err := time.Parse(time.RFC3339, item.LastModified); err == nil {
					mod = t.UTC()
				}
			}
			out = append(out, ObjectInfo{
				Key:     rel,
				Size:    item.Size,
				ModTime: mod,
			})
		}
		if !page.IsTruncated || page.NextContinuationToken == "" {
			break
		}
		token = page.NextContinuationToken
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (s *S3Store) Delete(ctx context.Context, key string) error {
	fk, err := s.fullKey(key)
	if err != nil {
		return err
	}
	const emptyHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	return s.doWithRetry(ctx, func() error {
		resp, err := s.doRequest(ctx, http.MethodDelete, fk, nil, nil, 0, emptyHash)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound {
			return nil
		}
		return s3StatusError("DELETE", fk, resp)
	})
}

func (s *S3Store) doRequest(ctx context.Context, method, objectKey string, query url.Values, body io.Reader, contentLen int64, payloadHash string) (*http.Response, error) {
	rawURL, canonicalURI := s.buildURL(objectKey, query)
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	if contentLen > 0 {
		req.ContentLength = contentLen
	}
	now := s.nowFn().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)

	if s.accessKey != "" && s.secretKey != "" {
		s.signV4(req, canonicalURI, query, payloadHash, amzDate, dateStamp)
	}
	return s.client.Do(req)
}

func (s *S3Store) signV4(req *http.Request, canonicalURI string, query url.Values, payloadHash, amzDate, dateStamp string) {
	host := req.URL.Host
	canonicalHeaders := fmt.Sprintf("host:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n", host, payloadHash, amzDate)
	signedHeaders := "host;x-amz-content-sha256;x-amz-date"

	canonicalReq := strings.Join([]string{
		req.Method,
		canonicalURI,
		canonicalQueryString(query),
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	reqHash := sha256.Sum256([]byte(canonicalReq))
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, s.region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hex.EncodeToString(reqHash[:]),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+s.secretKey), []byte(dateStamp))
	kRegion := hmacSHA256(kDate, []byte(s.region))
	kService := hmacSHA256(kRegion, []byte("s3"))
	kSigning := hmacSHA256(kService, []byte("aws4_request"))
	signature := hex.EncodeToString(hmacSHA256(kSigning, []byte(stringToSign)))

	authHeader := fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		s.accessKey, scope, signedHeaders, signature,
	)
	req.Header.Set("Authorization", authHeader)
}

func hmacSHA256(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

func canonicalQueryString(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	type kv struct{ k, v string }
	pairs := make([]kv, 0, len(q))
	for k, vals := range q {
		ek := s3Escape(k)
		if len(vals) == 0 {
			pairs = append(pairs, kv{ek, ""})
			continue
		}
		for _, v := range vals {
			pairs = append(pairs, kv{ek, s3Escape(v)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = p.k + "=" + p.v
	}
	return strings.Join(parts, "&")
}

// s3Escape implements RFC 3986 percent-encoding required by AWS Signature Version 4.
func s3Escape(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	const hexDigits = "0123456789ABCDEF"
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0F])
		}
	}
	return b.String()
}

type retryableS3Error struct {
	err error
}

func (e retryableS3Error) Error() string { return e.err.Error() }
func (e retryableS3Error) Unwrap() error { return e.err }

func s3StatusError(op, key string, resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	msg := strings.TrimSpace(string(raw))
	base := fmt.Errorf("s3 %s %q failed (HTTP %d): %s", op, key, resp.StatusCode, msg)
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return retryableS3Error{err: base}
	}
	return base
}

func (s *S3Store) doWithRetry(ctx context.Context, fn func() error) error {
	const maxAttempts = 3
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		err := fn()
		if err == nil {
			return nil
		}
		lastErr = err
		if errors.Is(err, ErrNotFound) || ctx.Err() != nil {
			return err
		}
		var rErr retryableS3Error
		if !errors.As(err, &rErr) && attempt > 0 {
			return err
		}
		if !errors.As(err, &rErr) && !isTransientNetErr(err) {
			return err
		}
		if attempt == maxAttempts-1 {
			break
		}
		delay := time.Duration(200*(1<<attempt)) * time.Millisecond
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	return lastErr
}

func isTransientNetErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "eof") ||
		strings.Contains(msg, "temporarily unavailable")
}

func isIPOrLocalhost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	if strings.Count(h, ".") == 3 {
		allDigits := true
		for _, part := range strings.Split(h, ".") {
			if _, err := strconv.Atoi(part); err != nil {
				allDigits = false
				break
			}
		}
		if allDigits {
			return true
		}
	}
	return false
}
