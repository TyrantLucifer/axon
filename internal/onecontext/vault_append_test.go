package onecontext

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestVaultAppendNoteAtomicAndScopeProtected(t *testing.T) {
	ctx := context.Background()
	v, err := NewVault(t.TempDir(), "default", nil)
	if err != nil {
		t.Fatalf("NewVault: %v", err)
	}

	// 1. Seed a corp note.
	if _, err := v.UpsertExact(ctx, "quick-notes", "- initial corp line", NoteMeta{
		Scope: ScopeCorp,
		Kind:  KindRule,
	}); err != nil {
		t.Fatalf("UpsertExact: %v", err)
	}

	// 2. P0-2: Attempting to append with mismatched explicit scope ("general") MUST fail closed
	//    and leave original corp metadata intact.
	if _, err := v.AppendNote(ctx, "quick-notes", "- leak attempt", ScopeGeneral, "", ""); err == nil {
		t.Fatal("expected AppendNote with mismatched scope to fail closed")
	}
	got, ok, err := v.Get(ctx, "quick-notes")
	if err != nil || !ok {
		t.Fatalf("Get: ok=%v err=%v", ok, err)
	}
	if got.Meta.Scope != ScopeCorp || got.Meta.Kind != KindRule {
		t.Fatalf("expected original corp/rule preserved, got %+v", got.Meta)
	}

	// 3. P0-1: Concurrent appends without explicit scope preserve corp/rule and lose zero lines.
	const workers = 10
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, aErr := v.AppendNote(ctx, "quick-notes", fmt.Sprintf("- line-%d", n), "", "", "sess_1")
			if aErr != nil {
				errs <- aErr
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent AppendNote error: %v", e)
	}

	finalNote, ok, err := v.Get(ctx, "quick-notes")
	if err != nil || !ok {
		t.Fatalf("final Get: ok=%v err=%v", ok, err)
	}
	if finalNote.Meta.Scope != ScopeCorp || finalNote.Meta.Kind != KindRule {
		t.Fatalf("expected corp/rule preserved after concurrent appends, got %+v", finalNote.Meta)
	}
	if !strings.Contains(finalNote.Body, "- initial corp line") {
		t.Fatalf("lost initial line: %s", finalNote.Body)
	}
	for i := 0; i < workers; i++ {
		want := fmt.Sprintf("- line-%d", i)
		if !strings.Contains(finalNote.Body, want) {
			t.Fatalf("lost concurrent appended line %q in body:\n%s", want, finalNote.Body)
		}
	}
}
