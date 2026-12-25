package feishubridge

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/command"
	"github.com/TyrantLucifer/axon/internal/command/custom"
	"github.com/TyrantLucifer/axon/internal/config"
	"github.com/TyrantLucifer/axon/internal/configstore"
	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/engine"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
	feishuIngestor "github.com/TyrantLucifer/axon/internal/ingestor/feishu"
	"github.com/TyrantLucifer/axon/internal/outbound"
	feishuSurface "github.com/TyrantLucifer/axon/internal/surface/feishu"
	"github.com/TyrantLucifer/axon/internal/surface/httpapi"
)

// Bridge coordinates the native Feishu Bot WebSocket surface, user watchlist poller,
// global /axon self-command watcher, OAuth/registration flows, and workspace bindings.
type Bridge struct {
	mu         sync.Mutex
	rootCtx    context.Context
	bus        *core.EventBus
	mgr        *engine.Manager
	client     *lark.Client
	poller     *feishuIngestor.WhitelistPoller
	cfg        *config.Config
	configPath string
	dataDir    string

	botSurface            *feishuSurface.Surface
	publicBaseURL         string
	cliPublicBaseURL      string
	cliBasePath           string
	fallbackPublicBaseURL string
	scheduler             feishuSurface.ScheduleController
	bindingStore          feishuSurface.WorkspaceBindingStore
	outboundGateway       *outbound.Gateway
	ownerDMChats          map[string]bool
	triggerReactions      map[string]string // message_id -> reaction_id for 👀 progress indicator
	autoGuard             *feishuIngestor.AutoDispatchGuard
	alertCoalescer        *AlertCoalescer
	alertChatNames        map[string]string
	echoGuard             *outboundEchoGuard
	cmdReg                *command.Registry
	customCmds            *custom.Manager
	botCancel             context.CancelFunc
	botRunning            bool
	pollerCancel          context.CancelFunc
	pollerRun             bool
	globalSearchCancel    context.CancelFunc
	globalSearchRun       bool
	globalSearchStatus    string
	globalSearchHint      string
}

func NewBridge(
	rootCtx context.Context,
	bus *core.EventBus,
	mgr *engine.Manager,
	client *lark.Client,
	poller *feishuIngestor.WhitelistPoller,
	cfg *config.Config,
	configPath string,
	dataDir string,
) *Bridge {
	b := &Bridge{
		rootCtx:          rootCtx,
		bus:              bus,
		mgr:              mgr,
		client:           client,
		poller:           poller,
		cfg:              cfg,
		configPath:       configPath,
		dataDir:          dataDir,
		publicBaseURL:    cfg.Daemon.EffectivePublicURL(""),
		autoGuard:        feishuIngestor.NewAutoDispatchGuard(),
		alertChatNames:   make(map[string]string),
		echoGuard:        newOutboundEchoGuard(),
		ownerDMChats:     make(map[string]bool),
		triggerReactions: make(map[string]string),
	}
	b.alertCoalescer = NewAlertCoalescer(25*time.Second, 10, func(chatID string, items []CoalescedAlertItem) {
		b.deliverCoalescedAlertsToSuper(chatID, items)
	})
	b.reconcileRuntimeLocked(false)
	return b
}

// Close synchronously drains pending micro-batched alerts before Manager and Store shut down.
func (b *Bridge) Close() {
	if b == nil {
		return
	}
	if b.alertCoalescer != nil {
		b.alertCoalescer.Close()
	}
}

// reconcileRuntimeLocked hot-starts, restarts, or stops the native Feishu WebSocket Bot and
// background WhitelistPoller according to the latest in-memory config.
func (b *Bridge) reconcileRuntimeLocked(forceRestartBot bool) {
	cfg := *b.cfg
	hasCreds := strings.TrimSpace(cfg.Feishu.Bot.AppID) != "" && strings.TrimSpace(cfg.Feishu.Bot.EffectiveAppSecret()) != ""
	wantBot := cfg.Feishu.Bot.Enabled && hasCreds

	if (!wantBot || forceRestartBot) && b.botCancel != nil {
		b.botCancel()
		b.botCancel = nil
		b.botSurface = nil
		b.botRunning = false
	}
	if wantBot && !b.botRunning {
		botCtx, cancel := context.WithCancel(b.rootCtx)
		surf := feishuSurface.NewSurface(b.client, cfg.Feishu.Bot.OwnerOpenID)
		surf.SetBrand(cfg.Feishu.Bot.EffectiveBrand())
		surf.SetPublicGroupTraceMode(cfg.Feishu.PublicGroupTraceMode)
		surf.SetNotificationPolicy(feishuSurface.NotificationPolicy{
			MentionOnComplete:   cfg.Feishu.Notifications.EffectiveMentionOnComplete(),
			DMReceiptOnComplete: cfg.Feishu.Notifications.EffectiveDMReceiptOnComplete(),
			MinDurationSec:      cfg.Feishu.Notifications.EffectiveMinDurationSec(),
			PublicGroupMention:  cfg.Feishu.Notifications.EffectivePublicGroupMention(),
		})
		surf.SetPublicBaseURL(b.publicBaseURL)
		surf.SetBindingsFile(filepath.Join(b.dataDir, "feishu_bindings.json"))
		if b.bindingStore != nil {
			surf.SetBindingStore(b.bindingStore)
		}
		if b.scheduler != nil {
			surf.SetScheduler(b.scheduler)
		}
		if b.outboundGateway != nil {
			surf.SetOutboundApprover(b)
			surf.SetSourceThreadReplier(b)
		}
		if b.cmdReg != nil {
			surf.SetCommandRegistry(b.cmdReg)
		}
		surf.SetSelfCommandHandler(b.handleBotSelfCommand)
		surf.SetGroupFollowupHandler(b.handleBotGroupFollowup)
		if err := surf.Start(botCtx, b.bus, b.mgr); err != nil {
			log.Printf("warning: feishu bot surface failed to start: %v", err)
			cancel()
		} else {
			b.botSurface = surf
			b.botCancel = cancel
			b.botRunning = true
			log.Printf("feishu native WS bot active (app_id=%s, brand=%s)", cfg.Feishu.Bot.AppID, cfg.Feishu.Bot.EffectiveBrand())
		}
	}

	wantPoller := cfg.Feishu.UserIngestor.Enabled && hasCreds
	if !wantPoller && b.pollerCancel != nil {
		b.pollerCancel()
		b.pollerCancel = nil
		b.pollerRun = false
	}
	if wantPoller && !b.pollerRun && b.poller != nil {
		pCtx, cancel := context.WithCancel(b.rootCtx)
		b.pollerCancel = cancel
		b.pollerRun = true
		go func() {
			log.Printf("feishu user watchlist poller active (max_chats=%d, interval=%ds)",
				cfg.Feishu.UserIngestor.Watchlist.MaxTotalChats, cfg.Feishu.UserIngestor.Watchlist.PollIntervalSec)
			_ = b.poller.Start(pCtx, func(sigCtx context.Context, sig core.Signal) error {
				return b.handlePolledSignal(sigCtx, sig, false)
			})
		}()
	}

	adCfg := feishuIngestor.NormalizeAutoDispatchConfig(cfg.Feishu.UserIngestor.AutoDispatch)
	wantGlobalSearch := hasCreds && adCfg.SelfCommandEnabled
	if (!wantGlobalSearch || forceRestartBot) && b.globalSearchCancel != nil {
		b.globalSearchCancel()
		b.globalSearchCancel = nil
		b.globalSearchRun = false
	}
	if !wantGlobalSearch {
		b.globalSearchStatus = "idle"
		b.globalSearchHint = "已关闭群指令识别"
	} else if !b.globalSearchRun {
		gCtx, cancel := context.WithCancel(b.rootCtx)
		b.globalSearchCancel = cancel
		b.globalSearchRun = true
		go b.runGlobalSelfCommandWatcher(gCtx)
	}
}

func (b *Bridge) buildTriageEngine(ctx context.Context) *feishuIngestor.TriageEngine {
	triage := feishuIngestor.NewDefaultTriageEngine()
	b.mu.Lock()
	ownerID := strings.TrimSpace(b.cfg.Feishu.Bot.OwnerOpenID)
	b.mu.Unlock()
	if st := b.client.GetAuthAndBotStatus(ctx); st.UserReady {
		if ownerID == "" {
			ownerID = st.UserOpenID
		}
		if st.UserName != "" {
			triage.OwnerMentions = append(triage.OwnerMentions, "@"+st.UserName, st.UserName)
		}
	}
	triage.OwnerOpenID = ownerID
	return triage
}

func (b *Bridge) resolvePublicBaseURLLocked() string {
	base := b.cliPublicBaseURL
	if base == "" {
		base = b.cfg.Daemon.EffectivePublicURL(b.fallbackPublicBaseURL)
	}
	bp := b.cliBasePath
	if bp == "" {
		bp = b.cfg.Daemon.EffectiveBasePath()
	}
	return config.ApplyBasePathToURL(base, bp)
}

func (b *Bridge) SetCLIBasePath(basePath string) {
	norm, err := config.NormalizeBasePath(basePath)
	if err != nil {
		return
	}
	b.mu.Lock()
	b.cliBasePath = norm
	eff := b.resolvePublicBaseURLLocked()
	b.publicBaseURL = eff
	surf := b.botSurface
	b.mu.Unlock()
	if surf != nil {
		surf.SetPublicBaseURL(eff)
	}
}

func (b *Bridge) SetCLIPublicBaseURL(baseURL string) {
	norm, err := config.NormalizePublicURL(baseURL)
	if err != nil {
		return
	}
	b.mu.Lock()
	b.cliPublicBaseURL = norm
	eff := b.resolvePublicBaseURLLocked()
	b.publicBaseURL = eff
	surf := b.botSurface
	b.mu.Unlock()
	if surf != nil {
		surf.SetPublicBaseURL(eff)
	}
}

func (b *Bridge) SetFallbackPublicBaseURL(baseURL string) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	b.mu.Lock()
	b.fallbackPublicBaseURL = baseURL
	eff := b.resolvePublicBaseURLLocked()
	b.publicBaseURL = eff
	surf := b.botSurface
	b.mu.Unlock()
	if surf != nil {
		surf.SetPublicBaseURL(eff)
	}
}

func (b *Bridge) SetPublicBaseURL(baseURL string) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	b.mu.Lock()
	b.publicBaseURL = baseURL
	if strings.TrimSpace(b.cfg.Daemon.PublicURL) == "" {
		b.fallbackPublicBaseURL = baseURL
	}
	surf := b.botSurface
	b.mu.Unlock()
	if surf != nil {
		surf.SetPublicBaseURL(baseURL)
	}
}

func (b *Bridge) EffectivePublicBaseURL() string {
	b.mu.Lock()
	u := b.publicBaseURL
	if u == "" {
		u = b.resolvePublicBaseURLLocked()
	}
	b.mu.Unlock()
	return u
}

func (b *Bridge) SetScheduler(sc feishuSurface.ScheduleController) {
	b.mu.Lock()
	b.scheduler = sc
	surf := b.botSurface
	b.mu.Unlock()
	if surf != nil {
		surf.SetScheduler(sc)
	}
}

func (b *Bridge) NotifyScheduleRun(ctx context.Context, task core.ScheduledTask, run core.ScheduledTaskRun) {
	b.mu.Lock()
	surf := b.botSurface
	b.mu.Unlock()
	if surf == nil {
		return
	}
	if err := surf.NotifyScheduleRun(ctx, task, run); err != nil {
		log.Printf("warning: feishu schedule notify failed for %s: %v", task.ID, err)
	}
}

func (b *Bridge) NotifyDreamRun(ctx context.Context, run core.DreamRun, proposals []core.SkillProposal) {
	b.mu.Lock()
	surf := b.botSurface
	b.mu.Unlock()
	if surf == nil {
		return
	}
	if err := surf.NotifyDreamRun(ctx, run, proposals); err != nil {
		log.Printf("warning: feishu dream notify failed for %s: %v", run.ID, err)
	}
}

func (b *Bridge) InFlightDeliveries() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	surf := b.botSurface
	b.mu.Unlock()
	if surf == nil {
		return 0
	}
	return surf.InFlightDeliveries()
}

func (b *Bridge) NotifyWatchdogStall(ctx context.Context, alert core.StalledSessionAlert) {
	b.mu.Lock()
	surf := b.botSurface
	b.mu.Unlock()
	if surf == nil {
		return
	}
	if err := surf.NotifyWatchdogStall(ctx, alert); err != nil {
		log.Printf("warning: feishu watchdog notify failed for %s: %v", alert.SessionID, err)
	}
}

func (b *Bridge) NotifyTodoReminder(ctx context.Context, item core.TodoItem) error {
	b.mu.Lock()
	surf := b.botSurface
	b.mu.Unlock()
	if surf == nil {
		return fmt.Errorf("feishu bot surface not ready")
	}
	return surf.NotifyTodoReminder(ctx, item)
}

func (b *Bridge) NotifyTodoDigest(ctx context.Context, slotLabel string, items []core.TodoItem) error {
	b.mu.Lock()
	surf := b.botSurface
	b.mu.Unlock()
	if surf == nil {
		return fmt.Errorf("feishu bot surface not ready")
	}
	return surf.NotifyTodoDigest(ctx, slotLabel, items)
}

func (b *Bridge) PollWatchlistNow(ctx context.Context) (httpapi.FeishuPollResult, error) {
	if b.poller == nil {
		return httpapi.FeishuPollResult{}, fmt.Errorf("飞书旁听轮询器未初始化")
	}
	triage := b.buildTriageEngine(ctx)
	recorded := 0
	stats := b.poller.PollNow(ctx, func(sigCtx context.Context, sig core.Signal) error {
		// On manual pull, still allow fresh owner self-commands (guarded by message_id idempotency)
		// without triggering historical auto-alerts.
		if handled := b.tryHandleSelfCommand(sigCtx, sig, 10*time.Minute); handled {
			recorded++
			return nil
		}
		item, keep := triage.Evaluate(sigCtx, sig)
		if !keep {
			return nil
		}
		if err := b.mgr.RecordInboxItem(sigCtx, item); err == nil {
			recorded++
		}
		return nil
	})
	return httpapi.FeishuPollResult{
		ChatsScanned: stats.ChatsScanned,
		Fetched:      stats.Fetched,
		Evaluated:    stats.Emitted,
		Recorded:     recorded,
		Errors:       stats.Errors,
	}, nil
}

func (b *Bridge) Status(ctx context.Context) httpapi.FeishuStatusView {
	b.mu.Lock()
	cfgCopy := *b.cfg
	botRunning := b.botRunning
	pollerRunning := b.pollerRun
	effectivePublicURL := b.publicBaseURL
	if effectivePublicURL == "" {
		effectivePublicURL = b.resolvePublicBaseURLLocked()
	}
	b.mu.Unlock()

	st := b.client.GetAuthAndBotStatus(ctx)
	appID := st.AppID
	if appID == "" {
		appID = cfgCopy.Feishu.Bot.AppID
	}
	ownerOpenID := cfgCopy.Feishu.Bot.OwnerOpenID
	if ownerOpenID == "" {
		ownerOpenID = st.UserOpenID
	}
	chatIDs := append([]string(nil), cfgCopy.Feishu.UserIngestor.Watchlist.ExtraChatIDs...)
	if chatIDs == nil {
		chatIDs = []string{}
	}

	return httpapi.FeishuStatusView{
		AppID:                appID,
		HasAppSecret:         st.HasAppSecret || cfgCopy.Feishu.Bot.EffectiveAppSecret() != "",
		Brand:                cfgCopy.Feishu.Bot.EffectiveBrand(),
		BotName:              st.BotName,
		BotAvatar:            st.BotAvatar,
		BotOpenID:            st.BotOpenID,
		OwnerOpenID:          ownerOpenID,
		BotReady:             st.BotReady,
		BotEnabled:           cfgCopy.Feishu.Bot.Enabled,
		BotRunning:           botRunning,
		UserReady:            st.UserReady,
		UserName:             st.UserName,
		UserOpenID:           st.UserOpenID,
		UserIngestorEnabled:  cfgCopy.Feishu.UserIngestor.Enabled,
		PollerRunning:        pollerRunning,
		IncludeFeedShortcuts: cfgCopy.Feishu.UserIngestor.Watchlist.IncludeFeedShortcuts,
		WatchlistChatIDs:     chatIDs,
		MaxTotalChats:        cfgCopy.Feishu.UserIngestor.Watchlist.MaxTotalChats,
		PollIntervalSec:      cfgCopy.Feishu.UserIngestor.Watchlist.PollIntervalSec,
		PublicGroupTraceMode: cfgCopy.Feishu.PublicGroupTraceMode,
		PublicURL:            strings.TrimRight(strings.TrimSpace(cfgCopy.Daemon.PublicURL), "/"),
		EffectivePublicURL:   effectivePublicURL,
		Hint:                 st.Hint,
	}
}

func (b *Bridge) updateConfigLocked(fn func(*config.Config) error) (config.Config, error) {
	if b.configPath != "" {
		var saved config.Config
		if err := configstore.Update(b.configPath, func(cfg *config.Config) error {
			if err := fn(cfg); err != nil {
				return err
			}
			saved = *cfg
			return nil
		}); err != nil {
			return config.Config{}, err
		}
		return saved, nil
	}
	next := *b.cfg
	if err := fn(&next); err != nil {
		return config.Config{}, err
	}
	if err := next.Validate(); err != nil {
		return config.Config{}, err
	}
	return next, nil
}

func (b *Bridge) UpdateConfig(ctx context.Context, upd httpapi.FeishuConfigUpdate) (httpapi.FeishuStatusView, error) {
	b.mu.Lock()
	next, err := b.updateConfigLocked(func(cfg *config.Config) error {
		if upd.ClearConfig {
			cfg.Feishu.Bot.AppID = ""
			cfg.Feishu.Bot.AppSecret = ""
			cfg.Feishu.Bot.OwnerOpenID = ""
			cfg.Feishu.Bot.Enabled = false
			cfg.Feishu.UserIngestor.Enabled = false
		} else {
			if appID := strings.TrimSpace(upd.AppID); appID != "" {
				cfg.Feishu.Bot.AppID = appID
			}
			if secret := strings.TrimSpace(upd.AppSecret); secret != "" {
				cfg.Feishu.Bot.AppSecret = secret
			}
			if brand := strings.TrimSpace(upd.Brand); brand == "feishu" || brand == "lark" {
				cfg.Feishu.Bot.Brand = brand
			}
			if upd.OwnerOpenID != "" || strings.TrimSpace(upd.AppID) != "" {
				cfg.Feishu.Bot.OwnerOpenID = strings.TrimSpace(upd.OwnerOpenID)
			}
			if upd.BotEnabled != nil {
				cfg.Feishu.Bot.Enabled = *upd.BotEnabled
			} else if strings.TrimSpace(upd.AppID) != "" && cfg.Feishu.Bot.EffectiveAppSecret() != "" {
				cfg.Feishu.Bot.Enabled = true
			}
			if mode := strings.TrimSpace(upd.PublicGroupTraceMode); mode == "conclusion_only" || mode == "phase_only" {
				cfg.Feishu.PublicGroupTraceMode = mode
			}
			if upd.PublicURL != nil {
				norm, normErr := config.NormalizePublicURL(*upd.PublicURL)
				if normErr != nil {
					return normErr
				}
				cfg.Daemon.PublicURL = norm
			}
		}
		return nil
	})
	if err != nil {
		b.mu.Unlock()
		return httpapi.FeishuStatusView{}, err
	}

	credsChanged := b.cfg.Feishu.Bot.AppID != next.Feishu.Bot.AppID ||
		b.cfg.Feishu.Bot.EffectiveAppSecret() != next.Feishu.Bot.EffectiveAppSecret() ||
		b.cfg.Feishu.Bot.EffectiveBrand() != next.Feishu.Bot.EffectiveBrand() ||
		b.cfg.Feishu.Bot.OwnerOpenID != next.Feishu.Bot.OwnerOpenID

	*b.cfg = next
	if !upd.ClearConfig && upd.PublicURL != nil {
		b.cliPublicBaseURL = ""
	}
	b.publicBaseURL = b.resolvePublicBaseURLLocked()
	if b.botSurface != nil {
		b.botSurface.SetPublicGroupTraceMode(next.Feishu.PublicGroupTraceMode)
		b.botSurface.SetPublicBaseURL(b.publicBaseURL)
	}
	b.client.Configure(lark.Credentials{
		AppID:     next.Feishu.Bot.AppID,
		AppSecret: next.Feishu.Bot.EffectiveAppSecret(),
		Brand:     next.Feishu.Bot.EffectiveBrand(),
		DataDir:   b.dataDir,
	})
	if upd.ClearConfig {
		_ = b.client.LogoutUser()
	}
	b.reconcileRuntimeLocked(credsChanged)
	b.mu.Unlock()

	return b.Status(ctx), nil
}

func (b *Bridge) StartRegistration(_ context.Context, req httpapi.FeishuRegisterStartReq) (httpapi.FeishuRegisterStateView, error) {
	st, err := b.client.StartRegistration(lark.RegistrationRequest{
		Brand:   req.Brand,
		AppID:   req.AppID,
		AppName: req.AppName,
		AppDesc: req.AppDesc,
	}, func(completed lark.RegistrationCompleted) error {
		b.mu.Lock()
		defer b.mu.Unlock()

		next, err := b.updateConfigLocked(func(cfg *config.Config) error {
			cfg.Feishu.Bot.AppID = completed.AppID
			cfg.Feishu.Bot.AppSecret = completed.AppSecret
			cfg.Feishu.Bot.Brand = completed.Brand
			if completed.OwnerOpenID != "" {
				cfg.Feishu.Bot.OwnerOpenID = completed.OwnerOpenID
			}
			cfg.Feishu.Bot.Enabled = true
			return nil
		})
		if err != nil {
			return err
		}
		*b.cfg = next
		b.client.Configure(lark.Credentials{
			AppID:     next.Feishu.Bot.AppID,
			AppSecret: next.Feishu.Bot.EffectiveAppSecret(),
			Brand:     next.Feishu.Bot.EffectiveBrand(),
			DataDir:   b.dataDir,
		})
		b.reconcileRuntimeLocked(true)
		return nil
	})
	if err != nil {
		return httpapi.FeishuRegisterStateView{}, err
	}
	return toRegisterView(st), nil
}

func (b *Bridge) RegistrationStatus(id string) (httpapi.FeishuRegisterStateView, error) {
	st, err := b.client.GetRegistrationStatus(id)
	if err != nil {
		return httpapi.FeishuRegisterStateView{}, err
	}
	return toRegisterView(st), nil
}

func (b *Bridge) CancelRegistration(id string) {
	b.client.CancelRegistration(id)
}

func (b *Bridge) SendTestMessage(ctx context.Context, receiveID string) (string, error) {
	target := strings.TrimSpace(receiveID)
	if target == "" {
		b.mu.Lock()
		target = strings.TrimSpace(b.cfg.Feishu.Bot.OwnerOpenID)
		b.mu.Unlock()
	}
	if target == "" {
		st := b.client.GetAuthAndBotStatus(ctx)
		target = strings.TrimSpace(st.UserOpenID)
	}
	if target == "" {
		return "", fmt.Errorf("未配置接收测试消息的 Owner OpenID（使用扫码一键创建机器人或完成个人授权后会自动填充，也可手动填入）")
	}
	idType := "open_id"
	if strings.HasPrefix(target, "oc_") {
		idType = "chat_id"
	}
	welcomeCard := map[string]any{
		"schema": "2.0",
		"config": map[string]any{"update_multi": true, "width_mode": "default"},
		"header": map[string]any{
			"title":    map[string]any{"tag": "plain_text", "content": "Axon 飞书主控台已连通"},
			"subtitle": map[string]any{"tag": "plain_text", "content": "支持卡片选会话续聊、实时查看思考与工具执行、随时切换引擎/模型"},
			"template": "green",
		},
		"body": map[string]any{
			"direction":        "vertical",
			"padding":          "12px 14px 16px 14px",
			"vertical_spacing": "10px",
			"elements": []any{
				map[string]any{
					"tag":     "markdown",
					"content": "点击下方按钮即可直接找回任意会话继续聊，或发送 `/menu`、`菜单`、`/history 关键词` 随时唤出控制卡片。",
				},
				map[string]any{
					"tag":                "column_set",
					"flex_mode":          "none",
					"horizontal_spacing": "8px",
					"columns": []any{
						map[string]any{
							"tag": "column", "width": "auto",
							"elements": []any{map[string]any{
								"tag": "button", "type": "primary_filled", "size": "small",
								"text":      map[string]any{"tag": "plain_text", "content": "📋 我的会话"},
								"behaviors": []any{map[string]any{"type": "callback", "value": map[string]any{"action": "open_sessions"}}},
							}},
						},
						map[string]any{
							"tag": "column", "width": "auto",
							"elements": []any{map[string]any{
								"tag": "button", "type": "default", "size": "small",
								"text":      map[string]any{"tag": "plain_text", "content": "➕ 新建会话"},
								"behaviors": []any{map[string]any{"type": "callback", "value": map[string]any{"action": "open_new"}}},
							}},
						},
						map[string]any{
							"tag": "column", "width": "auto",
							"elements": []any{map[string]any{
								"tag": "button", "type": "default", "size": "small",
								"text":      map[string]any{"tag": "plain_text", "content": "🕘 历史认领"},
								"behaviors": []any{map[string]any{"type": "callback", "value": map[string]any{"action": "open_history"}}},
							}},
						},
					},
				},
			},
		},
	}
	return b.client.SendCard(ctx, "bot", idType, target, welcomeCard)
}

func (b *Bridge) StartUserOAuth(redirectURI string) (string, error) {
	authURL, _, err := b.client.StartUserOAuth(redirectURI)
	return authURL, err
}

func (b *Bridge) CompleteUserOAuth(ctx context.Context, code, state string) (string, error) {
	info, err := b.client.CompleteUserOAuth(ctx, code, state)
	if err != nil {
		return "", err
	}
	if info.OpenID != "" {
		b.mu.Lock()
		if strings.TrimSpace(b.cfg.Feishu.Bot.OwnerOpenID) == "" {
			if next, err := b.updateConfigLocked(func(cfg *config.Config) error {
				cfg.Feishu.Bot.OwnerOpenID = info.OpenID
				return nil
			}); err == nil {
				*b.cfg = next
			} else {
				b.cfg.Feishu.Bot.OwnerOpenID = info.OpenID
			}
			b.reconcileRuntimeLocked(true)
		} else {
			// Immediately restart global /axon search watcher so newly granted search:message scope activates right away.
			if b.globalSearchCancel != nil {
				b.globalSearchCancel()
				b.globalSearchCancel = nil
				b.globalSearchRun = false
			}
			b.reconcileRuntimeLocked(false)
		}
		b.mu.Unlock()
	}
	if info.UserName != "" {
		return info.UserName, nil
	}
	return info.OpenID, nil
}

func (b *Bridge) LogoutUser(ctx context.Context) (httpapi.FeishuStatusView, error) {
	if err := b.client.LogoutUser(); err != nil {
		return httpapi.FeishuStatusView{}, err
	}
	return b.Status(ctx), nil
}

func (b *Bridge) SearchChats(ctx context.Context, query string) (httpapi.FeishuChatSearchResult, error) {
	st := b.Status(ctx)
	watched := make(map[string]bool, len(st.WatchlistChatIDs))
	for _, id := range st.WatchlistChatIDs {
		watched[id] = true
	}

	chats, identity, err := b.client.SearchChats(ctx, query, st.UserReady)
	if err != nil {
		return httpapi.FeishuChatSearchResult{}, err
	}

	items := make([]httpapi.FeishuChatItem, 0, len(chats))
	for _, c := range chats {
		name := c.Name
		if name == "" {
			name = c.ChatID
		}
		items = append(items, httpapi.FeishuChatItem{
			ChatID:      c.ChatID,
			Name:        name,
			ChatType:    c.ChatType,
			ChatMode:    c.ChatMode,
			Description: c.Description,
			Avatar:      c.Avatar,
			Watched:     watched[c.ChatID],
		})
	}

	hint := ""
	if identity == "bot" && !st.UserReady {
		hint = "当前为 Bot 视角（仅显示已拉入「" + st.BotName + "」的群）。完成下方「飞书个人 OAuth 授权」后，无需拉 Bot 即可搜出你的全部群聊。"
	}
	return httpapi.FeishuChatSearchResult{
		Identity: identity,
		Chats:    items,
		Hint:     hint,
	}, nil
}

func (b *Bridge) UpdateWatchlist(ctx context.Context, upd httpapi.FeishuWatchlistUpdate) (httpapi.FeishuStatusView, error) {
	b.mu.Lock()
	if len(upd.ChatIDs) > config.MaxAllowedWatchlistChats {
		b.mu.Unlock()
		return httpapi.FeishuStatusView{}, fmt.Errorf("白名单群聊数量不能超过 %d 个（防风控上限）", config.MaxAllowedWatchlistChats)
	}

	next, err := b.updateConfigLocked(func(cfg *config.Config) error {
		cfg.Feishu.UserIngestor.Watchlist.ExtraChatIDs = append([]string(nil), upd.ChatIDs...)
		cfg.Feishu.UserIngestor.Watchlist.IncludeFeedShortcuts = upd.IncludeFeedShortcuts
		cfg.Feishu.UserIngestor.Enabled = upd.UserIngestorEnabled
		return nil
	})
	if err != nil {
		b.mu.Unlock()
		return httpapi.FeishuStatusView{}, err
	}
	*b.cfg = next
	if b.poller != nil {
		b.poller.UpdateWatchlist(next.Feishu.UserIngestor.Watchlist.ExtraChatIDs, next.Feishu.UserIngestor.Watchlist.IncludeFeedShortcuts)
	}
	b.reconcileRuntimeLocked(false)
	b.mu.Unlock()

	return b.Status(ctx), nil
}

func (b *Bridge) SetBindingStore(st feishuSurface.WorkspaceBindingStore) {
	b.mu.Lock()
	b.bindingStore = st
	surf := b.botSurface
	b.mu.Unlock()
	if surf != nil {
		surf.SetBindingStore(st)
	}
}

func (b *Bridge) ListWorkspaces(ctx context.Context) ([]core.FeishuWorkspace, error) {
	b.mu.Lock()
	st := b.bindingStore
	b.mu.Unlock()
	if st == nil {
		return []core.FeishuWorkspace{}, nil
	}
	return st.ListFeishuWorkspaces(ctx)
}

func (b *Bridge) CreateOrBindWorkspace(ctx context.Context, req httpapi.FeishuWorkspaceCreateReq) (core.FeishuWorkspace, error) {
	b.mu.Lock()
	st := b.bindingStore
	ownerOpenID := strings.TrimSpace(b.cfg.Feishu.Bot.OwnerOpenID)
	b.mu.Unlock()
	if st == nil {
		return core.FeishuWorkspace{}, fmt.Errorf("binding store not initialized")
	}

	projID := strings.TrimSpace(req.ProjectID)
	name := strings.TrimSpace(req.Name)
	desc := "1 话题 = 1 独立并发 Agent 会话：发新话题自动开新会话，话题内直接回复续聊。"
	if projID != "" {
		if p, err := b.mgr.GetProject(ctx, projID); err == nil && p.Name != "" {
			if name == "" {
				name = "Axon · " + p.Name
			}
			desc = fmt.Sprintf("项目「%s」专属并发话题工作台：每个新话题自动继承该项目代码目录与背景知识。", p.Name)
		}
	}
	if name == "" {
		name = "Axon · 并发工作台"
	}

	if ownerOpenID == "" {
		if stView := b.client.GetAuthAndBotStatus(ctx); stView.UserOpenID != "" {
			ownerOpenID = stView.UserOpenID
		}
	}

	chatID := strings.TrimSpace(req.ChatID)
	chatMode := "topic"
	if chatID == "" {
		chat, err := b.client.CreateTopicChat(ctx, name, desc, ownerOpenID)
		if err != nil {
			return core.FeishuWorkspace{}, err
		}
		chatID = chat.ChatID
		if chat.Name != "" {
			name = chat.Name
		}
		if chat.ChatMode != "" {
			chatMode = chat.ChatMode
		}
		// Send a crisp welcome topic card inside the newly created Topic Group.
		_, _ = b.client.SendCard(ctx, "bot", "chat_id", chatID, map[string]any{
			"schema": "2.0",
			"header": map[string]any{
				"title":    map[string]any{"tag": "plain_text", "content": "🎉 " + name + " 已就绪"},
				"subtitle": map[string]any{"tag": "plain_text", "content": "1 话题 = 1 独立并发会话"},
				"template": "wathet",
			},
			"body": map[string]any{
				"direction":        "vertical",
				"vertical_spacing": "8px",
				"elements": []any{
					map[string]any{
						"tag": "markdown",
						"content": "**使用方式：**\n" +
							"1. 直接在本群发 **新话题** = 开启 1 个独立并发会话（首句可加 `@claude` / `@codex` / `@pi` / `@gemini` / `@agy` / `@deepseek` 指定引擎）\n" +
							"2. 点进任意话题 **直接回复** = 无缝续聊该会话（无需 `@机器人`，不串台）\n" +
							"3. 定时任务结果与 P0/P1 告警会自动新开独立话题，点进去即可继续追问",
					},
				},
			},
		})
	} else {
		if info, err := b.client.GetChatInfo(ctx, chatID); err == nil {
			if info.Name != "" && strings.TrimSpace(req.Name) == "" {
				name = info.Name
			}
			if info.ChatMode != "" {
				chatMode = info.ChatMode
			}
		}
	}

	return st.UpsertFeishuWorkspace(ctx, core.FeishuWorkspace{
		ChatID:      chatID,
		Name:        name,
		ProjectID:   projID,
		ChatMode:    chatMode,
		OwnerOpenID: ownerOpenID,
		CreatedAt:   time.Now().UTC(),
	})
}

func (b *Bridge) DeleteWorkspace(ctx context.Context, chatID string) error {
	b.mu.Lock()
	st := b.bindingStore
	b.mu.Unlock()
	if st == nil {
		return nil
	}
	return st.DeleteFeishuWorkspace(ctx, chatID)
}

func (b *Bridge) resolveOwnerIdentity(ctx context.Context) (openID, name string) {
	b.mu.Lock()
	openID = strings.TrimSpace(b.cfg.Feishu.Bot.OwnerOpenID)
	b.mu.Unlock()
	if st := b.client.GetAuthAndBotStatus(ctx); st.UserReady {
		if openID == "" {
			openID = strings.TrimSpace(st.UserOpenID)
		}
		name = strings.TrimSpace(st.UserName)
	}
	return openID, name
}

func (b *Bridge) isOwnWorkspaceChat(ctx context.Context, chatID string) bool {
	b.mu.Lock()
	st := b.bindingStore
	b.mu.Unlock()
	if st == nil {
		return false
	}
	list, err := st.ListFeishuWorkspaces(ctx)
	if err != nil {
		return false
	}
	for _, ws := range list {
		if ws.ChatID == chatID {
			return true
		}
	}
	return false
}

func (b *Bridge) AutoDispatchStatus(ctx context.Context) core.FeishuAutoDispatchStatus {
	b.mu.Lock()
	adCfg := feishuIngestor.NormalizeAutoDispatchConfig(b.cfg.Feishu.UserIngestor.AutoDispatch)
	pollerRunning := b.pollerRun
	gsStatus := b.globalSearchStatus
	gsHint := b.globalSearchHint
	b.mu.Unlock()

	ownerID, ownerName := b.resolveOwnerIdentity(ctx)
	recent := []core.AutoDispatchRecord{}
	count := 0
	if b.autoGuard != nil {
		recent = b.autoGuard.Recent()
		count = b.autoGuard.CountLastHour(time.Now().UTC())
	}
	return core.FeishuAutoDispatchStatus{
		Config:             adCfg,
		DispatchedThisHour: count,
		OwnerOpenID:        ownerID,
		OwnerName:          ownerName,
		PollerRunning:      pollerRunning,
		GlobalSearchStatus: gsStatus,
		GlobalSearchHint:   gsHint,
		Recent:             recent,
	}
}

func (b *Bridge) UpdateAutoDispatchConfig(ctx context.Context, nextCfg core.FeishuAutoDispatchConfig) (core.FeishuAutoDispatchStatus, error) {
	clean := feishuIngestor.NormalizeAutoDispatchConfig(nextCfg)
	b.mu.Lock()
	next, err := b.updateConfigLocked(func(cfg *config.Config) error {
		cfg.Feishu.UserIngestor.AutoDispatch = clean
		return nil
	})
	if err != nil {
		b.mu.Unlock()
		return core.FeishuAutoDispatchStatus{}, err
	}
	*b.cfg = next
	b.reconcileRuntimeLocked(false)
	b.mu.Unlock()
	return b.AutoDispatchStatus(ctx), nil
}

func toRegisterView(st lark.RegistrationState) httpapi.FeishuRegisterStateView {
	return httpapi.FeishuRegisterStateView{
		ID:          st.ID,
		Status:      st.Status,
		Brand:       st.Brand,
		QRURL:       st.QRURL,
		ExpireIn:    st.ExpireIn,
		AppID:       st.AppID,
		OwnerOpenID: st.OwnerOpenID,
		Error:       st.Error,
		StartedAt:   st.StartedAt,
		UpdatedAt:   st.UpdatedAt,
	}
}
