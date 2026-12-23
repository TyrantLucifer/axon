package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/surface"
)

type memoryLifecycleFakeCtrl struct {
	fakeController
	notes       map[string]surface.MemoryNote
	archived    map[string]surface.MemoryNote
	consolidate core.MemoryConsolidationResult
}

func (f *memoryLifecycleFakeCtrl) ListMemoryDetailed(_ context.Context, _, view string) ([]surface.MemoryNote, core.MemoryStats, error) {
	var out []surface.MemoryNote
	if view == "archived" {
		for _, n := range f.archived {
			out = append(out, n)
		}
	} else {
		for _, n := range f.notes {
			out = append(out, n)
		}
	}
	return out, core.MemoryStats{
		ActiveSemanticCount: len(f.notes),
		ArchivedCount:       len(f.archived),
		IndexBudgetBytes:    1400,
	}, nil
}

func (f *memoryLifecycleFakeCtrl) UpsertMemoryDetailed(_ context.Context, req surface.UpsertMemoryRequest) error {
	if f.notes == nil {
		f.notes = map[string]surface.MemoryNote{}
	}
	pinned := req.Pinned != nil && *req.Pinned
	f.notes[req.Topic] = surface.MemoryNote{
		Topic:  req.Topic,
		Body:   req.Content,
		Scope:  req.Scope,
		Kind:   req.Kind,
		Pinned: pinned,
		Status: "active",
	}
	return nil
}

func (f *memoryLifecycleFakeCtrl) ArchiveMemory(_ context.Context, topic, reason string) error {
	if f.archived == nil {
		f.archived = map[string]surface.MemoryNote{}
	}
	n := f.notes[topic]
	delete(f.notes, topic)
	n.Status = "archived"
	n.ArchiveReason = reason
	f.archived[topic] = n
	return nil
}

func (f *memoryLifecycleFakeCtrl) RestoreMemory(_ context.Context, topic string) error {
	n := f.archived[topic]
	delete(f.archived, topic)
	n.Status = "active"
	n.ArchiveReason = ""
	f.notes[topic] = n
	return nil
}

func (f *memoryLifecycleFakeCtrl) DeleteMemory(_ context.Context, topic, status string) error {
	switch status {
	case "archived":
		delete(f.archived, topic)
	case "active":
		delete(f.notes, topic)
	default:
		delete(f.notes, topic)
		delete(f.archived, topic)
	}
	return nil
}

func (f *memoryLifecycleFakeCtrl) ConsolidateMemory(_ context.Context, trigger string, dryRun bool) (core.MemoryConsolidationResult, error) {
	res := f.consolidate
	res.Trigger = trigger
	res.DryRun = dryRun
	return res, nil
}

func TestMemoryLifecycleHTTPRoutes(t *testing.T) {
	ctrl := &memoryLifecycleFakeCtrl{
		notes:    map[string]surface.MemoryNote{},
		archived: map[string]surface.MemoryNote{},
		consolidate: core.MemoryConsolidationResult{
			RunID:         "cns_test",
			Status:        "completed",
			ScannedCount:  5,
			MergedCount:   2,
			ArchivedCount: 3,
		},
	}
	srv := NewServer(core.NewEventBus(), ctrl)
	mux := http.NewServeMux()
	srv.Register(mux)

	// 1. POST /api/v1/memory (structured upsert)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/memory", bytes.NewBufferString(`{"topic":"test-rule","scope":"corp","kind":"rule","pinned":true,"content":"hello"}`))
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/memory status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. GET /api/v1/memory?view=semantic returns notes + stats
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/memory?view=semantic", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/memory status=%d", rec.Code)
	}
	var listResp struct {
		Notes []surface.MemoryNote `json:"notes"`
		Stats core.MemoryStats     `json:"stats"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	if len(listResp.Notes) != 1 || !listResp.Notes[0].Pinned || listResp.Stats.ActiveSemanticCount != 1 {
		t.Fatalf("unexpected list response: %+v", listResp)
	}

	// 3. POST /api/v1/memory/archive -> restore -> consolidate -> delete
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/memory/archive", bytes.NewBufferString(`{"topic":"test-rule","reason":"obsolete"}`)))
	if rec.Code != http.StatusOK || len(ctrl.archived) != 1 {
		t.Fatalf("archive failed: code=%d archived=%+v", rec.Code, ctrl.archived)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/memory/restore", bytes.NewBufferString(`{"topic":"test-rule"}`)))
	if rec.Code != http.StatusOK || len(ctrl.notes) != 1 {
		t.Fatalf("restore failed: code=%d notes=%+v", rec.Code, ctrl.notes)
	}

	// Malformed JSON dry_run must return 400 instead of silently running live consolidation!
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/memory/consolidate", bytes.NewBufferString(`{"dry_run":"true"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 on invalid dry_run JSON, got %d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/memory/consolidate", bytes.NewBufferString(`{"dry_run":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("consolidate failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var cRes core.MemoryConsolidationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &cRes)
	if !cRes.DryRun || cRes.MergedCount != 2 {
		t.Fatalf("unexpected consolidate response: %+v", cRes)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/memory/test-rule?status=active", nil))
	if rec.Code != http.StatusOK || len(ctrl.notes) != 0 {
		t.Fatalf("delete failed: code=%d notes=%+v", rec.Code, ctrl.notes)
	}
}
