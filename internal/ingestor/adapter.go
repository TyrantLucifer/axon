package ingestor

import (
	"context"

	"github.com/TyrantLucifer/axon/internal/core"
)

// SignalIngestor produces inbound signals (e.g. Feishu whitelisted user poller, Feishu events, cron).
type SignalIngestor interface {
	Name() string
	Start(ctx context.Context, emit func(context.Context, core.Signal) error) error
}
