package core

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

type RouteRequest struct {
	SessionID  string
	Zone       string
	WorkerName string
	Background bool
}

type RouteDecision struct {
	WorkerName string
}

type RouteFunc func(ctx context.Context, req RouteRequest) (RouteDecision, error)

// RouterMiddleware provides the extension point for Phase 2 zone/DLP policy guards.
type RouterMiddleware func(next RouteFunc) RouteFunc

type Router struct {
	mu                 sync.RWMutex
	defaultInteractive string
	defaultBackground  string
	middlewares        []RouterMiddleware
}

func NewRouter(defaultInteractive, defaultBackground string, mws ...RouterMiddleware) *Router {
	return &Router{
		defaultInteractive: defaultInteractive,
		defaultBackground:  defaultBackground,
		middlewares:        mws,
	}
}

func (r *Router) DefaultInteractive() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.defaultInteractive
}

func (r *Router) SetDefaultInteractive(name string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	r.mu.Lock()
	r.defaultInteractive = name
	r.mu.Unlock()
}

func (r *Router) DefaultBackground() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.defaultBackground
}

func (r *Router) SetDefaultBackground(name string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	r.mu.Lock()
	r.defaultBackground = name
	r.mu.Unlock()
}

func (r *Router) Resolve(ctx context.Context, req RouteRequest) (RouteDecision, error) {
	base := func(_ context.Context, in RouteRequest) (RouteDecision, error) {
		target := in.WorkerName
		if target == "" {
			r.mu.RLock()
			if in.Background {
				target = r.defaultBackground
			} else {
				target = r.defaultInteractive
			}
			r.mu.RUnlock()
		}
		if target == "" {
			return RouteDecision{}, fmt.Errorf("no worker resolved for session %q", in.SessionID)
		}
		return RouteDecision{WorkerName: target}, nil
	}

	chain := base
	for i := len(r.middlewares) - 1; i >= 0; i-- {
		chain = r.middlewares[i](chain)
	}
	return chain(ctx, req)
}
