package onecontext

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/store"
)

func TestVaultLifecycleArchiveRestoreSweepAndIndex(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	vault, err := NewVault(filepath.Join(tmp, "vault"), "default", st)
	if err != nil {
		t.Fatalf("NewVault failed: %v", err)
	}

	// 1. Write semantic notes + legacy system notes (without frontmatter).
	if _, err := vault.UpsertWithMeta(ctx, "axon-pitfalls", "## Pitfalls\nAlways run make verify.", NoteMeta{
		Scope:  ScopeGeneral,
		Kind:   KindPitfall,
		Pinned: true,
	}); err != nil {
		t.Fatalf("upsert pinned pitfall: %v", err)
	}
	if _, err := vault.UpsertWithMeta(ctx, "corp-secret-rule", "## Internal\nUse internal registry.", NoteMeta{
		Scope: ScopeCorp,
		Kind:  KindRule,
	}); err != nil {
		t.Fatalf("upsert corp rule: %v", err)
	}
	if _, err := vault.UpsertWithMeta(ctx, "temp-queue-outage", "## Outage\nbear-zb queue failing", NoteMeta{
		Scope:     ScopeCorp,
		Kind:      KindNote,
		ExpiresAt: "2020-01-01",
	}); err != nil {
		t.Fatalf("upsert expired note: %v", err)
	}
	if _, err := vault.Upsert(ctx, "project-proj_abc", "# Project Mirror"); err != nil {
		t.Fatalf("upsert legacy project note: %v", err)
	}
	if _, err := vault.Upsert(ctx, "super_handover_latest", "## Handover"); err != nil {
		t.Fatalf("upsert legacy handover note: %v", err)
	}

	// 2. Semantic index excludes project/handover and respects zone filtering.
	corpEntries, err := vault.ListIndex(ctx, AllowedScopesForZone("corp"))
	if err != nil {
		t.Fatalf("ListIndex corp: %v", err)
	}
	if len(corpEntries) != 3 {
		t.Fatalf("expected 3 semantic notes for corp index (excluding project/handover), got %+v", corpEntries)
	}
	if corpEntries[0].Topic != "axon-pitfalls" || !corpEntries[0].Pinned {
		t.Fatalf("expected pinned note prioritized first, got %+v", corpEntries[0])
	}

	personalEntries, err := vault.ListIndex(ctx, AllowedScopesForZone("personal"))
	if err != nil {
		t.Fatalf("ListIndex personal: %v", err)
	}
	if len(personalEntries) != 1 || personalEntries[0].Topic != "axon-pitfalls" {
		t.Fatalf("expected personal index to hide corp notes, got %+v", personalEntries)
	}

	// 3. SweepExpired archives expired non-pinned note and leaves pinned/non-expired intact.
	swept, err := vault.SweepExpired(ctx, time.Now().UTC())
	if err != nil {
		t.Fatalf("SweepExpired: %v", err)
	}
	if len(swept) != 1 || swept[0] != "temp-queue-outage" {
		t.Fatalf("expected temp-queue-outage swept, got %+v", swept)
	}
	if _, ok, _ := vault.Get(ctx, "temp-queue-outage"); ok {
		t.Fatalf("expected expired note removed from active vault")
	}
	archived, err := vault.ListArchivedNotes(ctx, 20)
	if err != nil || len(archived) != 1 || archived[0].Topic != "temp-queue-outage" {
		t.Fatalf("expected 1 archived note, got %+v err=%v", archived, err)
	}

	// 4. Restore moves it back into active vault and clears expired TTL.
	if err := vault.Restore(ctx, "temp-queue-outage"); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	restored, ok, err := vault.Get(ctx, "temp-queue-outage")
	if err != nil || !ok {
		t.Fatalf("expected restored note active, ok=%v err=%v", ok, err)
	}
	if restored.Meta.ExpiresAt != "" {
		t.Fatalf("expected past expiry cleared on restore, got %q", restored.Meta.ExpiresAt)
	}

	// 5. Archive with superseded_by and verify MCP memory_get / memory_archive zone guards.
	srv := NewMCPServer(vault, st)
	personalCtx := WithSessionZone(ctx, "personal")
	resp, _ := srv.HandleRaw(personalCtx, []byte(`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"memory_get","arguments":{"topic":"corp-secret-rule"}}}`))
	rawResp, _ := json.Marshal(resp)
	if !strings.Contains(string(rawResp), "cannot read corp-scoped") {
		t.Fatalf("expected personal zone blocked from memory_get on corp note, got %s", rawResp)
	}

	respPin, _ := srv.HandleRaw(ctx, []byte(`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"memory_archive","arguments":{"topic":"axon-pitfalls"}}}`))
	rawPin, _ := json.Marshal(respPin)
	if !strings.Contains(string(rawPin), "pinned") {
		t.Fatalf("expected pinned note protected from memory_archive, got %s", rawPin)
	}

	// 6. SyncFromDisk prunes ghost SQLite rows if file removed externally.
	if err := os.Remove(filepath.Join(vault.Dir(), "temp-queue-outage.md")); err != nil {
		t.Fatalf("remove file: %v", err)
	}
	if err := vault.SyncFromDisk(ctx); err != nil {
		t.Fatalf("SyncFromDisk: %v", err)
	}
	hits, _ := vault.Search(ctx, "bear-zb", 10)
	if len(hits) != 0 {
		t.Fatalf("expected SyncFromDisk to prune deleted file from FTS5, got %+v", hits)
	}

	// 7. Restore refuses to silently overwrite an existing active topic; DeleteWithStatus isolates active vs archived.
	_, _ = vault.UpsertWithMeta(ctx, "rev-topic", "v1 body", NoteMeta{Scope: ScopeGeneral, Kind: KindNote})
	if err := vault.Archive(ctx, "rev-topic", "archived v1", ""); err != nil {
		t.Fatalf("Archive rev-topic: %v", err)
	}
	_, _ = vault.UpsertWithMeta(ctx, "rev-topic", "v2 active body", NoteMeta{Scope: ScopeGeneral, Kind: KindNote})
	if err := vault.Restore(ctx, "rev-topic"); err == nil {
		t.Fatalf("expected Restore to refuse silently overwriting existing active rev-topic")
	}
	if err := vault.DeleteWithStatus(ctx, "rev-topic", StatusArchived); err != nil {
		t.Fatalf("DeleteWithStatus archived: %v", err)
	}
	stillActive, ok, _ := vault.Get(ctx, "rev-topic")
	if !ok || !strings.Contains(stillActive.Body, "v2 active body") {
		t.Fatalf("expected active rev-topic untouched after deleting archived copy, ok=%v body=%q", ok, stillActive.Body)
	}

	// 8. FindRelatedNotes ranks CJK + English matches accurately.
	_, _ = vault.UpsertWithMeta(ctx, "pipeline-clean-troubleshoot", "判分阶段 executor OOM 导致 shuffle 丢失", NoteMeta{
		Scope: ScopeCorp,
		Kind:  KindPitfall,
	})
	rel, err := vault.FindRelatedNotes(ctx, "Pipeline 判分 OOM shuffle 失败", AllowedScopesForZone("corp"), 5)
	if err != nil || len(rel) == 0 || rel[0].Topic != "pipeline-clean-troubleshoot" {
		t.Fatalf("expected pipeline-clean-troubleshoot ranked first, got %+v err=%v", rel, err)
	}
}
