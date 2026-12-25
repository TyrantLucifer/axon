package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/TyrantLucifer/axon/internal/core"
)

func TestEmbedderOpenAI(t *testing.T) {
	t.Setenv("TEST_EMBED_KEY", "test-secret")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test-secret" {
			t.Errorf("bad request %s %s", r.Method, r.URL)
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload["input"] != "召回" || payload["dimensions"] != float64(2) || payload["model"] != "test" {
			t.Errorf("payload %v, %v", payload, err)
		}
		fmt.Fprint(w, `{"data":[{"index":0,"embedding":[0.5,-1]}]}`)
	}))
	defer server.Close()
	cfg := core.EmbeddingConfig{Enabled: true, Model: "test", APIKeyEnv: "TEST_EMBED_KEY", Dimensions: 2, TimeoutMs: 2000}
	for _, path := range []string{"", "/v1/", "/v1/embeddings"} {
		cfg.BaseURL = server.URL + path
		vec, err := NewEmbedder(cfg).Embed(context.Background(), "召回")
		if err != nil || !reflect.DeepEqual(vec, []float32{0.5, -1}) {
			t.Fatal(vec, err)
		}
	}
}

func TestEmbedderFallback(t *testing.T) {
	ctx := context.Background()
	t.Setenv("AXON_TEST_MISSING_EMBED_KEY", "")
	for _, cfg := range []core.EmbeddingConfig{{}, {Enabled: true}, {Enabled: true, APIKeyEnv: "AXON_TEST_MISSING_EMBED_KEY", Model: "demo", BaseURL: "http://localhost"}} {
		if _, err := NewEmbedder(cfg).Embed(ctx, "test"); !errors.Is(err, ErrEmbedderDisabled) {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow/v1/embeddings":
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
			}
		case "/bad/v1/embeddings":
			http.Error(w, "sensitive input", http.StatusForbidden)
		case "/dim/v1/embeddings":
			fmt.Fprint(w, `{"data":[{"embedding":[1]}]}`)
		default:
			fmt.Fprint(w, `{"data":[]}`)
		}
	}))
	defer server.Close()
	cfg := core.EmbeddingConfig{Enabled: true, Model: "demo", Dimensions: 2}
	for _, path := range []string{"/bad", "/dim", "/empty"} {
		cfg.BaseURL = server.URL + path
		if vec, err := NewEmbedder(cfg).Embed(ctx, "test"); err == nil || vec != nil || strings.Contains(err.Error(), "sensitive") {
			t.Fatal(vec, err)
		}
	}
	cfg.BaseURL = server.URL + "/slow"
	for _, ms := range []int{0, 25} {
		cfg.TimeoutMs = ms
		if _, err := NewEmbedder(cfg).Embed(ctx, "test"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	}
}

func TestCosineAndReciprocalRankFusion(t *testing.T) {
	a := []float32{1, 0}
	for _, tc := range []struct {
		b    []float32
		want float64
	}{{a, 1}, {nil, 0}, {[]float32{1}, 0}, {[]float32{0, 0}, 0}, {[]float32{0, 1}, 0}, {[]float32{-1, 0}, -1}, {[]float32{1, 1}, math.Sqrt(0.5)}} {
		if got := CosineSimilarity(a, tc.b); math.Abs(got-tc.want) > 1e-9 || math.IsNaN(got) {
			t.Fatal(tc, got)
		}
	}
	got := ReciprocalRankFusion([]string{"b", "a", "b"}, []string{"c", "a"}, 1)
	if !reflect.DeepEqual(got, []RRFScore{{"a", 2.0 / 3}, {"b", 0.5}, {"c", 0.5}}) {
		t.Fatal(got)
	}
}

func TestGlobalProjectMapBudget(t *testing.T) {
	projects := []core.Project{{Name: "中枢", RepoPath: "/home/axon", Description: "控制面。额外说明", Instructions: "secret"}, {Name: "工具", Mounts: []core.WorkspaceMount{{Path: "/cli"}, {Path: "/lib"}}}}
	got := BuildGlobalProjectMap(projects, 600)
	for _, s := range []string{"中枢", "/home/axon", "控制面", "工具", "/cli", "/lib"} {
		if !strings.Contains(got, s) {
			t.Fatal(got)
		}
	}
	if strings.Contains(got, "额外") || strings.Contains(got, "secret") {
		t.Fatal(got)
	}
	for len(projects) < 100 {
		projects = append(projects, projects...)
	}
	for _, n := range []int{-1, 0, 1, 30, 900} {
		got = BuildGlobalProjectMap(projects, n)
		if !utf8.ValidString(got) || utf8.RuneCountInString(got) > max(0, min(600, n)) {
			t.Fatal(n, got)
		}
	}
}
