package main

import (
	"context"

	"github.com/TyrantLucifer/axon/internal/config"
	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/engine"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
	"github.com/TyrantLucifer/axon/internal/feishubridge"
	feishuIngestor "github.com/TyrantLucifer/axon/internal/ingestor/feishu"
)

func newFeishuAdminBridge(
	rootCtx context.Context,
	bus *core.EventBus,
	mgr *engine.Manager,
	client *lark.Client,
	poller *feishuIngestor.WhitelistPoller,
	cfg *config.Config,
	configPath string,
	dataDir string,
) *feishubridge.Bridge {
	return feishubridge.NewBridge(rootCtx, bus, mgr, client, poller, cfg, configPath, dataDir)
}
