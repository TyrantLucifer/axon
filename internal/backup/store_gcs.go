package backup

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

func init() {
	RegisterDriver("gcs", newGCSStore)
}

const (
	defaultGCSEndpoint = "https://storage.googleapis.com"
	defaultGCSTokenURI = "https://oauth2.googleapis.com/token"
	gcsStorageScope    = "https://www.googleapis.com/auth/devstorage.read_write"
)

type gcsServiceAccount struct {
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
	TokenURI    string `json:"token_uri"`
}

// GCSStore implements BlobStore over the native Google Cloud Storage JSON API v1
// using pure Go stdlib (RS256 Service Account JWT OAuth2 token exchange or bearer token).
type GCSStore struct {
	endpoint       string
	bucket         string
	prefix         string
	accessTokenEnv string
	sa             *gcsServiceAccount
	rsaKey         *rsa.PrivateKey
	client         *http.Client
	nowFn          func() time.Time

	tokenMu     sync.Mutex
	cachedToken string
	tokenExpiry time.Time
}

func newGCSStore(cfg TargetConfig) (BlobStore, error) {
	bucket := strings.TrimSpace(cfg.Bucket)
	if bucket == "" {
		return nil, errors.New("gcs backup store requires bucket")
	}
	endpoint := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	if endpoint == "" {
		endpoint = defaultGCSEndpoint
	}
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	if u, err := url.Parse(endpoint); err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid gcs endpoint %q", cfg.Endpoint)
	}

	pref := strings.Trim(strings.ReplaceAll(strings.TrimSpace(cfg.Prefix), "\\", "/"), "/")
	if pref != "" {
		normPref, err := normalizeStoreKey(pref)
		if err != nil {
			return nil, fmt.Errorf("invalid gcs prefix %q: %w", cfg.Prefix, err)
		}
		pref = normPref
	}

	store := &GCSStore{
		endpoint:       endpoint,
		bucket:         bucket,
		prefix:         pref,
		accessTokenEnv: strings.TrimSpace(cfg.AccessTokenEnv),
		client:         &http.Client{Timeout: 5 * time.Minute},
		nowFn:          time.Now,
	}

	// Parse service account credentials if provided (inline, env, file, or GOOGLE_APPLICATION_CREDENTIALS).
	saRaw, err := cfg.EffectiveServiceAccountJSON()
	if err != nil {
		return nil, err
	}
	if len(saRaw) > 0 {
		var sa gcsServiceAccount
		if err := json.Unmarshal(saRaw, &sa); err != nil {
			return nil, fmt.Errorf("parse gcs service account json: %w", err)
		}
		if strings.TrimSpace(sa.ClientEmail) == "" || strings.TrimSpace(sa.PrivateKey) == "" {
			return nil, errors.New("gcs service account json missing client_email or private_key")
		}
		if strings.TrimSpace(sa.TokenURI) == "" {
			sa.TokenURI = defaultGCSTokenURI
		}
		key, err := parseRSAPrivateKeyPEM([]byte(sa.PrivateKey))
		if err != nil {
			return nil, fmt.Errorf("parse gcs service account private_key: %w", err)
		}
		store.sa = &sa
		store.rsaKey = key
	}

	return store, nil
}

func (g *GCSStore) Type() string { return "gcs" }

func (g *GCSStore) fullKey(key string) (string, error) {
	clean, err := normalizeStoreKey(key)
	if err != nil {
		return "", err
	}
	if g.prefix == "" {
		return clean, nil
	}
	return g.prefix + "/" + clean, nil
}

func (g *GCSStore) stripPrefix(full string) (string, bool) {
	if g.prefix == "" {
		return full, true
	}
	p := g.prefix + "/"
	if !strings.HasPrefix(full, p) {
		return "", false
	}
	return strings.TrimPrefix(full, p), true
}

func (g *GCSStore) bearerToken(ctx context.Context) (string, error) {
	if g.accessTokenEnv != "" {
		if tok := strings.TrimSpace(os.Getenv(g.accessTokenEnv)); tok != "" {
			return tok, nil
		}
	}
	if g.sa == nil || g.rsaKey == nil {
		return "", nil
	}

	g.tokenMu.Lock()
	defer g.tokenMu.Unlock()
	now := g.nowFn().UTC()
	if g.cachedToken != "" && now.Add(2*time.Minute).Before(g.tokenExpiry) {
		return g.cachedToken, nil
	}

	assertion, err := buildServiceAccountJWT(g.sa, g.rsaKey, now)
	if err != nil {
		return "", fmt.Errorf("sign gcs jwt assertion: %w", err)
	}
	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer")
	form.Set("assertion", assertion)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.sa.TokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := g.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("gcs token exchange: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("gcs token exchange failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var tokResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tokResp); err != nil || tokResp.AccessToken == "" {
		return "", fmt.Errorf("invalid gcs token response")
	}
	ttl := time.Duration(tokResp.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 55 * time.Minute
	}
	g.cachedToken = tokResp.AccessToken
	g.tokenExpiry = now.Add(ttl)
	return g.cachedToken, nil
}

func (g *GCSStore) Put(ctx context.Context, key string, r io.Reader, _ int64) error {
	fk, err := g.fullKey(key)
	if err != nil {
		return err
	}
	payload, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("read gcs put body %q: %w", key, err)
	}
	uploadURL := fmt.Sprintf("%s/upload/storage/v1/b/%s/o?uploadType=media&name=%s",
		g.endpoint, url.PathEscape(g.bucket), url.QueryEscape(fk))

	return g.doWithRetry(ctx, func() error {
		resp, err := g.doAuthReq(ctx, http.MethodPost, uploadURL, bytes.NewReader(payload), int64(len(payload)), "application/octet-stream")
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			_, _ = io.Copy(io.Discard, resp.Body)
			return nil
		}
		return gcsStatusError("PUT", fk, resp)
	})
}

func (g *GCSStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	fk, err := g.fullKey(key)
	if err != nil {
		return nil, err
	}
	getURL := fmt.Sprintf("%s/storage/v1/b/%s/o/%s?alt=media",
		g.endpoint, url.PathEscape(g.bucket), url.PathEscape(fk))

	var rc io.ReadCloser
	err = g.doWithRetry(ctx, func() error {
		resp, err := g.doAuthReq(ctx, http.MethodGet, getURL, nil, 0, "")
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
		return gcsStatusError("GET", fk, resp)
	})
	if err != nil {
		return nil, err
	}
	return rc, nil
}

func (g *GCSStore) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	cleanKey, err := normalizeStoreKey(key)
	if err != nil {
		return ObjectInfo{}, err
	}
	fk, err := g.fullKey(cleanKey)
	if err != nil {
		return ObjectInfo{}, err
	}
	statURL := fmt.Sprintf("%s/storage/v1/b/%s/o/%s",
		g.endpoint, url.PathEscape(g.bucket), url.PathEscape(fk))

	var info ObjectInfo
	err = g.doWithRetry(ctx, func() error {
		resp, err := g.doAuthReq(ctx, http.MethodGet, statURL, nil, 0, "")
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			_, _ = io.Copy(io.Discard, resp.Body)
			return fmt.Errorf("%w: %s", ErrNotFound, cleanKey)
		}
		if resp.StatusCode != http.StatusOK {
			return gcsStatusError("STAT", fk, resp)
		}
		var meta struct {
			Name    string `json:"name"`
			Size    string `json:"size"`
			Updated string `json:"updated"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&meta); err != nil {
			return fmt.Errorf("parse gcs object metadata: %w", err)
		}
		sz, _ := strconv.ParseInt(meta.Size, 10, 64)
		var mod time.Time
		if meta.Updated != "" {
			if t, tErr := time.Parse(time.RFC3339Nano, meta.Updated); tErr == nil {
				mod = t.UTC()
			}
		}
		info = ObjectInfo{Key: cleanKey, Size: sz, ModTime: mod}
		return nil
	})
	return info, err
}

func (g *GCSStore) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	normPrefix := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(prefix), "\\", "/"), "/")
	fullPrefix := normPrefix
	if g.prefix != "" {
		if normPrefix == "" {
			fullPrefix = g.prefix + "/"
		} else {
			fullPrefix = g.prefix + "/" + normPrefix
		}
	}

	var (
		out       []ObjectInfo
		pageToken string
	)
	for {
		q := url.Values{}
		if fullPrefix != "" {
			q.Set("prefix", fullPrefix)
		}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		listURL := fmt.Sprintf("%s/storage/v1/b/%s/o", g.endpoint, url.PathEscape(g.bucket))
		if len(q) > 0 {
			listURL += "?" + q.Encode()
		}

		var page struct {
			NextPageToken string `json:"nextPageToken"`
			Items         []struct {
				Name    string `json:"name"`
				Size    string `json:"size"`
				Updated string `json:"updated"`
			} `json:"items"`
		}
		err := g.doWithRetry(ctx, func() error {
			resp, err := g.doAuthReq(ctx, http.MethodGet, listURL, nil, 0, "")
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return gcsStatusError("LIST", fullPrefix, resp)
			}
			return json.NewDecoder(resp.Body).Decode(&page)
		})
		if err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			rel, ok := g.stripPrefix(item.Name)
			if !ok || rel == "" {
				continue
			}
			if normPrefix != "" && !strings.HasPrefix(rel, normPrefix) {
				continue
			}
			sz, _ := strconv.ParseInt(item.Size, 10, 64)
			var mod time.Time
			if item.Updated != "" {
				if t, tErr := time.Parse(time.RFC3339Nano, item.Updated); tErr == nil {
					mod = t.UTC()
				}
			}
			out = append(out, ObjectInfo{Key: rel, Size: sz, ModTime: mod})
		}
		if page.NextPageToken == "" {
			break
		}
		pageToken = page.NextPageToken
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (g *GCSStore) Delete(ctx context.Context, key string) error {
	fk, err := g.fullKey(key)
	if err != nil {
		return err
	}
	delURL := fmt.Sprintf("%s/storage/v1/b/%s/o/%s",
		g.endpoint, url.PathEscape(g.bucket), url.PathEscape(fk))

	return g.doWithRetry(ctx, func() error {
		resp, err := g.doAuthReq(ctx, http.MethodDelete, delURL, nil, 0, "")
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound {
			return nil
		}
		return gcsStatusError("DELETE", fk, resp)
	})
}

func (g *GCSStore) doAuthReq(ctx context.Context, method, rawURL string, body io.Reader, contentLen int64, contentType string) (*http.Response, error) {
	tok, err := g.bearerToken(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	if contentLen > 0 {
		req.ContentLength = contentLen
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return g.client.Do(req)
}

func gcsStatusError(op, key string, resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	base := fmt.Errorf("gcs %s %q failed (HTTP %d): %s", op, key, resp.StatusCode, strings.TrimSpace(string(raw)))
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return retryableS3Error{err: base}
	}
	return base
}

func (g *GCSStore) doWithRetry(ctx context.Context, fn func() error) error {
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

func parseRSAPrivateKeyPEM(pemBytes []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("invalid PEM block")
	}
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rsaKey, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("PKCS8 key is not RSA")
		}
		return rsaKey, nil
	}
	return x509.ParsePKCS1PrivateKey(block.Bytes)
}

func buildServiceAccountJWT(sa *gcsServiceAccount, key *rsa.PrivateKey, now time.Time) (string, error) {
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{
		"iss":   sa.ClientEmail,
		"scope": gcsStorageScope,
		"aud":   sa.TokenURI,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	})
	enc := base64.RawURLEncoding
	signingInput := enc.EncodeToString(header) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + enc.EncodeToString(sig), nil
}
