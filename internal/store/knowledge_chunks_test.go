package store

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func TestFloat32Blob(t *testing.T) {
	vec := []float32{1, -2.5}
	want := []byte{0, 0, 128, 63, 0, 0, 32, 192}
	if !bytes.Equal(EncodeFloat32s(vec), want) || !reflect.DeepEqual(DecodeFloat32s(want), vec) || DecodeFloat32s(want[:7]) != nil || DecodeFloat32s(nil) != nil {
		t.Fatal("bad little-endian encoding or partial decode")
	}
}

func TestKnowledgeChunksVisibilityAndEmbedding(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	at := time.Now().UTC()
	chunks := []core.KnowledgeChunk{
		{ID: "private", Body: "alert alert alert", UpdatedAt: at, Aliases: []string{"错误", "log,check"}},
		{ID: "shared", Body: "alert", Audience: "group", SectionTitle: "debug"},
		{ID: "corp", Body: "alert", Audience: "group", Scope: "corp"},
	}
	if err = st.ReplaceKnowledgeChunks(ctx, "memory", "topic", chunks); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		scopes []string
		aud    string
		count  int
	}{
		{[]string{"general"}, "private", 2}, {[]string{"general"}, "group", 1}, {[]string{"general", "corp"}, "public_group", 2},
		{[]string{"corp"}, "private", 1}, {nil, "private", 0}, {[]string{"general"}, "typo", 0},
	} {
		all, err := st.ListKnowledgeChunks(ctx, KnowledgeChunkFilter{Scopes: tc.scopes, Audience: tc.aud})
		if err != nil || len(all) != tc.count {
			t.Fatalf("%+v list: %v %v", tc, all, err)
		}
		hits, err := st.SearchKnowledgeChunksFTS(ctx, "alert", tc.scopes, tc.aud, 10)
		if err != nil || len(hits) != tc.count {
			t.Fatalf("%+v search: %v %v", tc, hits, err)
		}
		for _, c := range append(all, hits...) {
			if tc.aud != "private" && c.Audience == "private" {
				t.Fatal("leaked private chunk")
			}
		}
	}
	scopes := []string{"general"}
	hits, err := st.SearchKnowledgeChunksFTS(ctx, "alert", scopes, "group", 1)
	if err != nil || len(hits) != 1 || hits[0].ID != "shared" {
		t.Fatal(hits, err)
	}
	vec := []float32{1, 2, 3}
	if err = st.UpdateChunkEmbedding(ctx, "private", vec, "demo"); err != nil {
		t.Fatal(err)
	}
	hits, err = st.SearchKnowledgeChunksFTS(ctx, "错误", scopes, "private", 1)
	if err != nil || len(hits) != 1 {
		t.Fatal(hits, err)
	}
	c := hits[0]
	if !reflect.DeepEqual(c.Aliases, chunks[0].Aliases) || !reflect.DeepEqual(c.Embedding, vec) || c.EmbedModel != "demo" || !c.UpdatedAt.Equal(at) || c.SourceKey != "topic" || c.SourceKind != "memory" {
		t.Fatal(c)
	}
	if err = st.UpdateChunkEmbedding(ctx, "missing", vec, "demo"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestKnowledgeChunksAtomicReplacement(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	save := func(kind string, chunks ...core.KnowledgeChunk) {
		t.Helper()
		if err := st.ReplaceKnowledgeChunks(ctx, kind, "same-key", chunks); err != nil {
			t.Fatal(err)
		}
	}
	check := func(query string, n int) {
		t.Helper()
		hits, err := st.SearchKnowledgeChunksFTS(ctx, query, []string{"general"}, "private", 10)
		if err != nil || len(hits) != n {
			t.Fatalf("%s: %v %v", query, hits, err)
		}
	}
	save("project", core.KnowledgeChunk{ID: "project", Body: "repo"})
	save("memory", core.KnowledgeChunk{ID: "one", Body: "old"})
	if err = st.ReplaceKnowledgeChunks(ctx, "memory", "same-key", []core.KnowledgeChunk{{ID: "one", Body: "aborted"}, {ID: "project"}}); err == nil {
		t.Fatal("expected duplicate ID to roll back")
	}
	check("old", 1)
	check("aborted", 0)
	save("memory", core.KnowledgeChunk{ID: "one", Body: "new"}, core.KnowledgeChunk{Body: "new"})
	check("old", 0)
	check("new", 2)
	check("same-key", 3)
	check(" ", 0)
	check(`" OR *`, 0)
	got, err := st.ListKnowledgeChunks(ctx, KnowledgeChunkFilter{SourceKind: "memory", SourceKey: "same-key", Audience: "private", Scopes: []string{"general"}})
	if err != nil || len(got) != 2 || got[1].ID == "" || got[1].ContentHash == "" {
		t.Fatal(got, err)
	}
	save("memory")
	check("new", 0)
	check("repo", 1)
	var n int
	if err = st.db.QueryRow("SELECT count(*) FROM knowledge_chunks_fts").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
