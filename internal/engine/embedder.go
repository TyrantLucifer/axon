package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TyrantLucifer/axon/internal/core"
)

var ErrEmbedderDisabled = errors.New("embeddings disabled or not configured")

// Embedder is optional. On any error recall can continue with lexical results alone.
type Embedder interface {
	Embed(ctx context.Context, text string) ([]float32, error)
}

type openAIEmbedder struct {
	cfg    core.EmbeddingConfig
	client http.Client
}

func NewEmbedder(cfg core.EmbeddingConfig) Embedder {
	if cfg.TimeoutMs <= 0 {
		cfg.TimeoutMs = 150
	}
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.Model = strings.TrimSpace(cfg.Model)
	return &openAIEmbedder{cfg: cfg, client: http.Client{
		Timeout: time.Duration(cfg.TimeoutMs) * time.Millisecond,
		// Never forward knowledge or credentials to a redirect target.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (e *openAIEmbedder) Embed(ctx context.Context, text string) ([]float32, error) {
	cfg := e.cfg
	if !cfg.Enabled || cfg.BaseURL == "" || cfg.Model == "" {
		return nil, ErrEmbedderDisabled
	}
	var key string
	if cfg.APIKeyEnv != "" {
		key = strings.TrimSpace(os.Getenv(cfg.APIKeyEnv))
		if key == "" {
			return nil, ErrEmbedderDisabled
		}
	}
	endpoint := cfg.BaseURL
	if !strings.HasSuffix(endpoint, "/embeddings") {
		if !strings.HasSuffix(endpoint, "/v1") {
			endpoint += "/v1"
		}
		endpoint += "/embeddings"
	}
	payload := struct {
		Model      string `json:"model"`
		Input      string `json:"input"`
		Dimensions int    `json:"dimensions,omitempty"`
	}{cfg.Model, text, cfg.Dimensions}
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embedding HTTP status %d", resp.StatusCode)
	}
	var out struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, err
	}
	if len(out.Data) != 1 || len(out.Data[0].Embedding) == 0 {
		return nil, errors.New("expected one non-empty embedding")
	}
	vec := out.Data[0].Embedding
	if cfg.Dimensions > 0 && len(vec) != cfg.Dimensions {
		return nil, fmt.Errorf("embedding dimensions: got %d, want %d", len(vec), cfg.Dimensions)
	}
	return vec, nil
}

func CosineSimilarity(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0
	}
	var dot, aa, bb float64
	for i, v := range a {
		x, y := float64(v), float64(b[i])
		dot += x * y
		aa += x * x
		bb += y * y
	}
	if aa == 0 || bb == 0 {
		return 0
	}
	score := dot / math.Sqrt(aa*bb)
	if math.IsNaN(score) {
		return 0
	}
	return min(1, max(-1, score))
}

type RRFScore struct {
	ID    string
	Score float64
}

// ReciprocalRankFusion sums 1/(k+rank) with one-based ranks. First occurrence
// wins within a list. Equal scores retain lexical then vector insertion order.
func ReciprocalRankFusion(lexicalIDs, vectorIDs []string, k float64) []RRFScore {
	if k <= 0 {
		k = 60
	}
	var out []RRFScore
	index := make(map[string]int)
	for _, ids := range [][]string{lexicalIDs, vectorIDs} {
		seen := make(map[string]bool)
		for i, id := range ids {
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			if _, ok := index[id]; !ok {
				index[id] = len(out)
				out = append(out, RRFScore{ID: id})
			}
			out[index[id]].Score += 1 / (k + float64(i+1))
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out
}

// BuildGlobalProjectMap renders projects already authorized by the caller.
// Avoid project instructions or file contents in the always-present directory.
func BuildGlobalProjectMap(projects []core.Project, maxRunes int) string {
	remaining := min(maxRunes, 600)
	var lines []string
	for _, p := range projects {
		if remaining <= 0 {
			break
		}
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = p.ID
		}
		fields := []string{name}
		var paths []string
		for _, m := range p.EffectiveMounts() {
			paths = append(paths, m.Path)
		}
		if len(paths) > 0 {
			fields = append(fields, strings.Join(paths, ", "))
		}
		desc := strings.TrimSpace(p.Description)
		if i := strings.IndexAny(desc, "\n。！？"); i >= 0 {
			desc = desc[:i]
		}
		if desc != "" {
			fields = append(fields, truncateRunes(desc, 48))
		}
		line := strings.Join(strings.Fields(strings.Join(fields, " · ")), " ")
		if line == "" {
			continue
		}
		if utf8.RuneCountInString(line) > remaining {
			if len(lines) > 0 {
				break
			}
			line = string([]rune(line)[:remaining])
		}
		lines = append(lines, line)
		remaining -= utf8.RuneCountInString(line) + 1
	}
	return strings.Join(lines, "\n")
}
