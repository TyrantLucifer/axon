package core

import (
	"context"
	"errors"
	"testing"
)

func TestRouterDefaultAndMiddlewareHook(t *testing.T) {
	// Phase 1 default passthrough.
	r := NewRouter("codex", "deepseek")
	dec, err := r.Resolve(context.Background(), RouteRequest{SessionID: "s1", Zone: "default"})
	if err != nil || dec.WorkerName != "codex" {
		t.Fatalf("expected codex, got %+v, err=%v", dec, err)
	}
	bgDec, err := r.Resolve(context.Background(), RouteRequest{SessionID: "s2", Background: true})
	if err != nil || bgDec.WorkerName != "deepseek" {
		t.Fatalf("expected deepseek for background, got %+v, err=%v", bgDec, err)
	}

	// Phase 2 hook example: block personal worker in corp zone.
	zoneGuard := func(next RouteFunc) RouteFunc {
		return func(ctx context.Context, req RouteRequest) (RouteDecision, error) {
			dec, err := next(ctx, req)
			if err != nil {
				return dec, err
			}
			if req.Zone == "corp" && dec.WorkerName == "codex" {
				return RouteDecision{}, errors.New("worker blocked by zone policy")
			}
			return dec, nil
		}
	}

	rGuarded := NewRouter("codex", "deepseek", zoneGuard)
	if _, err := rGuarded.Resolve(context.Background(), RouteRequest{SessionID: "s3", Zone: "corp"}); err == nil {
		t.Fatalf("expected zone policy middleware to block codex in corp zone")
	}
}
