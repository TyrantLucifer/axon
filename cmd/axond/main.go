package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/TyrantLucifer/axon/internal/auth"
	"github.com/TyrantLucifer/axon/internal/backup"
	"github.com/TyrantLucifer/axon/internal/config"
	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/engine"
	"github.com/TyrantLucifer/axon/internal/engines"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
	feishuIngestor "github.com/TyrantLucifer/axon/internal/ingestor/feishu"
	"github.com/TyrantLucifer/axon/internal/nodemesh"
	"github.com/TyrantLucifer/axon/internal/onecontext"
	"github.com/TyrantLucifer/axon/internal/providers"
	"github.com/TyrantLucifer/axon/internal/scheduler"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/surface/httpapi"
	"github.com/TyrantLucifer/axon/internal/upgrade"
	"github.com/TyrantLucifer/axon/internal/usage"
	"github.com/TyrantLucifer/axon/internal/version"
	"github.com/TyrantLucifer/axon/internal/worker/importer"
	"github.com/TyrantLucifer/axon/web"
)

func main() {
	var (
		showVersion   bool
		configPath    string
		listenAddr    string
		dataDirFlag   string
		sshHostFlag   string
		publicURLFlag string
		basePathFlag  string
	)
	flag.BoolVar(&showVersion, "version", false, "print axond version and exit")
	flag.StringVar(&configPath, "config", "", "path to JSON config file")
	flag.StringVar(&listenAddr, "listen", "", "override HTTP listen address")
	flag.StringVar(&dataDirFlag, "data-dir", "", "override runtime data directory")
	flag.StringVar(&sshHostFlag, "ssh-host", "", "optional SSH host alias shown in Web UI helper commands")
	flag.StringVar(&publicURLFlag, "public-url", "", "override external Web base URL used in Feishu card links")
	flag.StringVar(&basePathFlag, "base-path", "", "optional subpath mount prefix for reverse proxy (e.g. /axon)")
	flag.Parse()

	if showVersion {
		fmt.Println(version.String())
		return
	}

	cfg := config.Default()
	resolvedDataDir := expandHome(cfg.Daemon.DataDir)
	if dataDirFlag != "" {
		resolvedDataDir = expandHome(dataDirFlag)
	}
	if configPath == "" {
		defaultCfgPath := filepath.Join(resolvedDataDir, "config.json")
		configPath = defaultCfgPath
		if _, err := os.Stat(defaultCfgPath); err == nil {
			loaded, lErr := config.LoadFile(defaultCfgPath)
			if lErr != nil {
				log.Fatalf("load config %s: %v", defaultCfgPath, lErr)
			}
			cfg = loaded
		} else if !errors.Is(err, os.ErrNotExist) {
			log.Fatalf("stat config %s: %v", defaultCfgPath, err)
		}
	} else {
		var err error
		cfg, err = config.LoadFile(configPath)
		if err != nil {
			log.Fatalf("load config: %v", err)
		}
	}
	if listenAddr != "" {
		cfg.Daemon.ListenAddr = listenAddr
	}
	if dataDirFlag != "" {
		cfg.Daemon.DataDir = dataDirFlag
	}
	if sshHostFlag != "" {
		cfg.Daemon.SSHHost = sshHostFlag
	} else if envHost := strings.TrimSpace(os.Getenv("AXON_SSH_HOST")); envHost != "" {
		cfg.Daemon.SSHHost = envHost
	}
	var cliPublicURL string
	if publicURLFlag != "" {
		norm, normErr := config.NormalizePublicURL(publicURLFlag)
		if normErr != nil {
			log.Fatalf("invalid --public-url: %v", normErr)
		}
		cliPublicURL = norm
	}
	var cliBasePath string
	if basePathFlag != "" {
		norm, normErr := config.NormalizeBasePath(basePathFlag)
		if normErr != nil {
			log.Fatalf("invalid --base-path: %v", normErr)
		}
		cliBasePath = norm
	}
	if err := cfg.Validate(); err != nil {
		log.Fatalf("invalid config: %v", err)
	}

	dataDir := expandHome(cfg.Daemon.DataDir)
	if lockHandle, lErr := backup.AcquireDaemonLock(dataDir); lErr != nil {
		log.Printf("warning: data dir advisory lock not acquired: %v", lErr)
	} else {
		defer lockHandle.Close()
	}
	st, err := store.Open(filepath.Join(dataDir, "axon.db"))
	if err != nil {
		log.Fatalf("open sqlite store: %v", err)
	}
	defer st.Close()
	_ = st.ResetStaleRunningSessions(context.Background())

	vaultDir := expandHome(cfg.OneContext.VaultDir)
	if vaultDir == "" {
		vaultDir = filepath.Join(dataDir, "vault")
	}
	vault, err := onecontext.NewVault(vaultDir, cfg.Daemon.DefaultZone, st)
	if err != nil {
		log.Fatalf("init onecontext vault: %v", err)
	}
	mcpServer := onecontext.NewMCPServer(vault, st)

	bus := core.NewEventBus()
	router := core.NewRouter(cfg.Workers.DefaultInteractive, cfg.Workers.DefaultBackground)

	roots := importer.DefaultSourceRoots()
	roots.ImportedDir = filepath.Join(dataDir, "imported")

	mgr := engine.NewManager(engine.Options{
		DataDir:       dataDir,
		DefaultZone:   cfg.Daemon.DefaultZone,
		ConfigPath:    configPath,
		Utility:       cfg.Utility,
		Dream:         cfg.Dream,
		Watchdog:      cfg.Watchdog,
		SuperRouting:  cfg.SuperRouting,
		Todos:         cfg.Todos,
		RoutingPolicy: cfg.Routing,
		Store:         st,
		Bus:           bus,
		Router:        router,
		Vault:         vault,
		Importers:     importer.NewRegistry(roots),
	})
	mgr.SetNodeHub(nodemesh.NewHub())
	localPort := "7788"
	if _, port, err := net.SplitHostPort(cfg.Daemon.ListenAddr); err == nil && port != "" {
		localPort = port
	} else if _, port, ok := strings.Cut(cfg.Daemon.ListenAddr, ":"); ok && port != "" {
		localPort = port
	}
	localHTTP := "http://127.0.0.1:" + localPort
	mgr.SetLocalServerAddr(localHTTP)
	_, _ = mgr.EnsureRouterManual()
	defer mgr.Close()
	go mgr.BackfillTimelineIndex(context.Background())
	go mgr.BackfillExternalSessionTimestamps(context.Background())

	homeDir, _ := os.UserHomeDir()
	// Auto-discover and dynamically host installed CLI engines (claude, codex, pi, gemini, agy, deepseek).
	engineHub := engines.NewManager(mgr, homeDir, dataDir)
	initialScan := engineHub.Scan(context.Background(), false)
	log.Printf("engine hub scanned %d installed, %d mounted (default=%s)", initialScan.InstalledCount, initialScan.MountedCount, initialScan.DefaultEngine)

	installPath := ""
	if exe, err := os.Executable(); err == nil && exe != "" {
		if resolved, symErr := filepath.EvalSymlinks(exe); symErr == nil && resolved != "" {
			exe = resolved
		}
		installPath = exe
	}
	upgrader := upgrade.NewManager(upgrade.ManagerOptions{
		DataDir:           dataDir,
		CurrentVersion:    version.Version,
		TargetInstallPath: installPath,
		HealthURL:         localHTTP + "/healthz",
		SessionsURL:       localHTTP + "/api/v1/sessions",
		RunningSessionsFn: mgr.RunningSessionCount,
	})
	mgr.SetDrainCheck(upgrader.IsDraining)

	defaultZone := cfg.Daemon.DefaultZone
	listenAddrResolved := cfg.Daemon.ListenAddr

	mux := http.NewServeMux()
	startedAt := time.Now().UTC()
	osHostname, _ := os.Hostname()
	effectiveSSHHost := strings.TrimSpace(cfg.Daemon.SSHHost)
	if effectiveSSHHost == "" {
		effectiveSSHHost = osHostname
	}
	fallbackPublicURL := localHTTP
	if effectiveSSHHost != "" {
		fallbackPublicURL = "http://" + effectiveSSHHost + ":" + localPort
	}
	inFlightDeliveriesFn := func() int { return 0 }
	effectivePublicURLFn := func() string {
		base := cliPublicURL
		if base == "" {
			base = cfg.Daemon.EffectivePublicURL(fallbackPublicURL)
		}
		if cliBasePath != "" {
			return config.ApplyBasePathToURL(base, cliBasePath)
		}
		return base
	}
	effectiveBasePathFn := func() string {
		if cliBasePath != "" {
			return cliBasePath
		}
		if bp := cfg.Daemon.EffectiveBasePath(); bp != "" {
			return bp
		}
		return config.BasePathFromURL(effectivePublicURLFn())
	}
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":               "ok",
			"version":              version.Version,
			"zone":                 defaultZone,
			"data_dir":             dataDir,
			"hostname":             osHostname,
			"ssh_host":             effectiveSSHHost,
			"public_url":           effectivePublicURLFn(),
			"base_path":            effectiveBasePathFn(),
			"started_at":           startedAt.Format(time.RFC3339),
			"running_sessions":     mgr.RunningSessionCount(),
			"in_flight_deliveries": inFlightDeliveriesFn(),
			"draining":             upgrader.IsDraining(),
		})
	})

	usageSvc := usage.NewService(st, homeDir, dataDir)
	schedSvc := scheduler.NewService(st, bus, mgr)
	backupSvc := backup.NewService(dataDir)
	backupSvc.SetHealthURL(localHTTP + "/healthz")

	extMgr := onecontext.NewExtensionManager(homeDir, dataDir)
	mgr.SetSkillWriter(&extSkillWriterAdapter{ext: extMgr})
	providerMgr := providers.NewManager(homeDir, dataDir)
	core.SetContextWindowLookup(providerMgr.LookupModelContextWindow)
	providerMgr.SetOnSynced(func() {
		go func() {
			scanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			engineHub.Scan(scanCtx, false)
		}()
	})

	// Always initialize native Go Feishu client & hot-reloadable admin bridge (zero lark-cli dependency).
	larkClient := lark.NewClient(lark.Credentials{
		AppID:     cfg.Feishu.Bot.AppID,
		AppSecret: cfg.Feishu.Bot.EffectiveAppSecret(),
		Brand:     cfg.Feishu.Bot.EffectiveBrand(),
		DataDir:   dataDir,
	}, cfg.Feishu.UserIngestor.RateLimit.QPS, cfg.Feishu.UserIngestor.RateLimit.Burst)

	authMgr := auth.NewManager(auth.ManagerConfig{
		Mode:               cfg.Auth.Mode,
		Store:              st,
		NodeTokenValidator: mgr.ValidateNodeToken,
		AllowedWSOrigins:   cfg.Auth.AllowedOrigins,
	})
	httpapi.SetAllowedWSOrigins(authMgr.AllowedWSOrigins())
	switch authMgr.Mode() {
	case auth.ModeToken:
		if tok := strings.TrimSpace(cfg.Auth.EffectiveAdminToken()); tok != "" {
			authMgr.RegisterProvider(auth.NewAdminTokenProvider(tok))
		}
	case auth.ModeFeishuSSO:
		authMgr.RegisterProvider(auth.NewFeishuSSOProvider(
			&feishuSSOBridge{client: larkClient},
			auth.WithFeishuOwnerOpenID(cfg.Feishu.Bot.OwnerOpenID),
			auth.WithFeishuAllowedOpenIDs(cfg.Auth.FeishuAllowedOpenIDs),
		))
	case auth.ModeMulti:
		if tok := strings.TrimSpace(cfg.Auth.EffectiveAdminToken()); tok != "" {
			authMgr.RegisterProvider(auth.NewAdminTokenProvider(tok))
		}
		authMgr.RegisterProvider(auth.NewFeishuSSOProvider(
			&feishuSSOBridge{client: larkClient},
			auth.WithFeishuOwnerOpenID(cfg.Feishu.Bot.OwnerOpenID),
			auth.WithFeishuAllowedOpenIDs(cfg.Auth.FeishuAllowedOpenIDs),
		))
	case auth.ModeNone:
		// No auth providers registered in local none mode.
	}

	apiSrv := httpapi.NewServer(bus, mgr)
	apiSrv.SetExtensions(extMgr)
	apiSrv.SetEngines(engineHub)
	apiSrv.SetProviders(providerMgr)
	apiSrv.SetUsage(usageSvc)
	apiSrv.SetScheduler(schedSvc)
	apiSrv.SetUpgrader(upgrader)
	apiSrv.SetBackup(backupSvc)
	apiSrv.Register(mux)
	apiSrv.RegisterAuthRoutes(mux, authMgr)
	mux.Handle("/mcp", mcpServer)
	workerMCPServer := onecontext.NewWorkerMCPServer(vault, st, mgr)
	workerMCPHandler := httpapi.NewWorkerMCPHandler(mgr, workerMCPServer)

	distFS, err := fs.Sub(web.DistFS, "dist")
	if err != nil {
		log.Fatalf("embed web dist: %v", err)
	}
	mux.Handle("/", httpapi.NewStaticHandler(distFS))

	appHandler := httpapi.WrapWorkerMCPDispatch("/api/v1/worker-mcp", workerMCPHandler, authMgr.Middleware(mux))
	srv := &http.Server{
		Addr:              cfg.Daemon.ListenAddr,
		Handler:           httpapi.WrapBasePathMiddleware(effectiveBasePathFn, httpapi.WrapGzipMiddleware(appHandler)),
		ReadHeaderTimeout: 5 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Periodically check upstream engine versions in the background (immediate initial check + every 30m).
	engineHub.StartPeriodicCheck(ctx, 30*time.Minute)

	// Incrementally scan all CLI logs for token & cost analytics (immediate initial scan + every 5m).
	usageSvc.StartPeriodicScan(ctx, 5*time.Minute)

	if cfg.OneContext.EnableHistoryIndexer {
		go func() {
			if n, err := mgr.IndexExternalHistory(ctx, 300); err == nil && n > 0 {
				log.Printf("onecontext indexed %d historical external CLI sessions", n)
			}
		}()
	}

	poller := feishuIngestor.NewWhitelistPoller(larkClient, cfg.Feishu.UserIngestor, defaultZone)
	feishuBridge := newFeishuAdminBridge(ctx, bus, mgr, larkClient, poller, &cfg, configPath, dataDir)
	feishuBridge.SetFallbackPublicBaseURL(fallbackPublicURL)
	if cliPublicURL != "" {
		feishuBridge.SetCLIPublicBaseURL(cliPublicURL)
	}
	if cliBasePath != "" {
		feishuBridge.SetCLIBasePath(cliBasePath)
	}
	inFlightDeliveriesFn = feishuBridge.InFlightDeliveries
	effectivePublicURLFn = feishuBridge.EffectivePublicBaseURL
	upgrader.SetRunningSessionsFn(mgr.RunningSessionCount)
	upgrader.SetInFlightDeliveriesFn(feishuBridge.InFlightDeliveries)
	upgrader.SetActiveSessionsFn(func() []upgrade.ActiveSessionInfo {
		snaps := mgr.ActiveSessionSnapshots()
		if len(snaps) == 0 {
			return nil
		}
		out := make([]upgrade.ActiveSessionInfo, len(snaps))
		for i, s := range snaps {
			out[i] = upgrade.ActiveSessionInfo{
				ID:         s.ID,
				Title:      s.Title,
				Adapter:    s.Adapter,
				ElapsedSec: s.ElapsedSec,
			}
		}
		return out
	})
	feishuBridge.SetBindingStore(st)
	feishuBridge.SetScheduler(schedSvc)
	feishuBridge.InitOutbound(st)
	apiSrv.SetCommandRegistry(feishuBridge.InitCommandRegistry())
	apiSrv.SetCustomCommandStore(feishuBridge.CustomCommandManager())
	schedSvc.SetNotifier(feishuBridge.NotifyScheduleRun)
	schedSvc.Start(ctx)
	backupSvc.Start(ctx)
	mgr.SetDreamNotifier(feishuBridge.NotifyDreamRun)
	mgr.SetWatchdogNotifier(feishuBridge.NotifyWatchdogStall)
	mgr.SetTodoReminderNotifier(feishuBridge)
	mgr.StartDreamLoop(ctx)
	mgr.StartWatchdog(ctx)
	mgr.StartWorldModel(ctx)
	mgr.StartTodoReminderLoop(ctx)
	mgr.StartIngestPipeline(ctx)
	apiSrv.SetFeishuAdmin(feishuBridge)
	apiSrv.SetFeishuOutbound(feishuBridge)
	mcpServer.SetOutboundMessenger(feishuBridge)
	workerMCPServer.SetOutboundMessenger(feishuBridge)

	mgr.SetCanaryBusyCheck(upgrader.IsApplyLockHeld)
	upgrader.SetOnDrainClearedFn(func() {
		mgr.ScheduleDeferredReplay(0)
	})

	go func() {
		log.Printf("axond listening on http://%s (data=%s, %s)", listenAddrResolved, dataDir, version.String())
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("http server: %v", err)
		}
	}()

	// Automatically replay any user prompts durably deferred during a preceding upgrade drain.
	mgr.ScheduleDeferredReplay(2 * time.Second)

	<-ctx.Done()
	log.Println("axond shutting down...")
	feishuBridge.Close()
	upgrader.Close()
	apiSrv.Close()
	_ = mgr.Close()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

type extSkillWriterAdapter struct {
	ext *onecontext.ExtensionManager
}

func (a *extSkillWriterAdapter) ListSkillNames() []string {
	ov, err := a.ext.ListSkills()
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(ov.Skills))
	for _, sk := range ov.Skills {
		names = append(names, sk.Name)
	}
	return names
}

func (a *extSkillWriterAdapter) SaveSkillContent(name, description, content string) error {
	_, err := a.ext.SaveSkill(name, description, content, nil)
	return err
}

type feishuSSOBridge struct {
	client *lark.Client
}

func (b *feishuSSOBridge) BuildAuthURL(_ context.Context, state, redirectURI string) (string, error) {
	return b.client.BuildSSOAuthorizeURL(state, redirectURI)
}

func (b *feishuSSOBridge) ExchangeCodeForUser(ctx context.Context, code, redirectURI string) (auth.FeishuSSOUser, error) {
	u, err := b.client.ExchangeSSOCode(ctx, code, redirectURI)
	if err != nil {
		return auth.FeishuSSOUser{}, err
	}
	return auth.FeishuSSOUser{
		OpenID:      u.OpenID,
		UnionID:     u.UnionID,
		DisplayName: u.DisplayName,
		AvatarURL:   u.AvatarURL,
		Email:       u.Email,
	}, nil
}
