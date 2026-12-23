package feishu

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/config"
	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
)

type PollerClient interface {
	ListFeedShortcutChatIDs(ctx context.Context, maxCount int) ([]string, error)
	ListRecentChatMessages(ctx context.Context, chatID string, limit int) ([]lark.ChatMessage, error)
}

type PollStats struct {
	ChatsScanned int      `json:"chats_scanned"`
	Fetched      int      `json:"fetched"`
	Emitted      int      `json:"emitted"`
	Errors       []string `json:"errors,omitempty"`
}

// WhitelistPoller implements ingestor.SignalIngestor using Feishu user-identity APIs
// strictly bounded by watchlist cap, poll interval >= 60s, jitter, and message deduplication.
type WhitelistPoller struct {
	client PollerClient
	cfg    config.FeishuUserIngestorConfig
	zone   string

	mu   sync.Mutex
	seen map[string]struct{}
}

func NewWhitelistPoller(client PollerClient, cfg config.FeishuUserIngestorConfig, zone string) *WhitelistPoller {
	if zone == "" {
		zone = "default"
	}
	return &WhitelistPoller{
		client: client,
		cfg:    cfg,
		zone:   zone,
		seen:   make(map[string]struct{}),
	}
}

func (p *WhitelistPoller) Name() string { return "feishu-user-watchlist" }

// UpdateWatchlist hot-updates the monitored chat whitelist safely while the poller is running.
func (p *WhitelistPoller) UpdateWatchlist(extraChatIDs []string, includeFeedShortcuts bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	copied := make([]string, len(extraChatIDs))
	copy(copied, extraChatIDs)
	p.cfg.Watchlist.ExtraChatIDs = copied
	p.cfg.Watchlist.IncludeFeedShortcuts = includeFeedShortcuts
}

func (p *WhitelistPoller) Start(ctx context.Context, emit func(context.Context, core.Signal) error) error {
	interval := time.Duration(p.cfg.Watchlist.PollIntervalSec) * time.Second
	if interval < time.Duration(config.MinPollIntervalSec)*time.Second {
		interval = time.Duration(config.MinPollIntervalSec) * time.Second
	}

	// Startup backfill: ingest recent messages into Inbox (tagged startup_backfill=true so downstream
	// saves them to SQLite without spamming Feishu DM alerts on every daemon restart).
	stats := p.pollInternal(ctx, emit, true, false)
	if len(stats.Errors) > 0 {
		log.Printf("feishu poller startup pass: chats=%d fetched=%d emitted=%d errors=%v",
			stats.ChatsScanned, stats.Fetched, stats.Emitted, stats.Errors)
	} else {
		log.Printf("feishu poller startup pass: chats=%d fetched=%d emitted=%d",
			stats.ChatsScanned, stats.Fetched, stats.Emitted)
	}

	for {
		wait := interval + jitterDuration(interval/6)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
			st := p.pollInternal(ctx, emit, false, false)
			if len(st.Errors) > 0 {
				log.Printf("feishu poller tick warning: chats=%d fetched=%d errors=%v",
					st.ChatsScanned, st.Fetched, st.Errors)
			}
		}
	}
}

func (p *WhitelistPoller) PollOnce(ctx context.Context, emit func(context.Context, core.Signal) error) error {
	_ = p.pollInternal(ctx, emit, false, false)
	return nil
}

// PollNow runs an immediate manual poll across all monitored chats.
// ignoreInMemorySeen allows re-checking recent messages even if an earlier startup pass saw them
// (SQLite signal_id UNIQUE constraint still guarantees zero duplicates and respects dismissed items).
func (p *WhitelistPoller) PollNow(ctx context.Context, emit func(context.Context, core.Signal) error) PollStats {
	return p.pollInternal(ctx, emit, true, true)
}

func (p *WhitelistPoller) pollInternal(
	ctx context.Context,
	emit func(context.Context, core.Signal) error,
	backfill bool,
	ignoreSeen bool,
) PollStats {
	chats := p.resolveWatchlist(ctx)
	stats := PollStats{ChatsScanned: len(chats)}

	for _, chatID := range chats {
		msgs, err := p.client.ListRecentChatMessages(ctx, chatID, 15)
		if err != nil {
			stats.Errors = append(stats.Errors, fmt.Sprintf("%s: %v", chatID, err))
			continue
		}
		stats.Fetched += len(msgs)
		for _, m := range msgs {
			if m.MessageID == "" || strings.TrimSpace(m.Content) == "" {
				continue
			}
			alreadySeen := !p.markSeen(m.MessageID)
			if alreadySeen && !ignoreSeen {
				continue
			}
			if emit == nil {
				continue
			}
			meta := map[string]string{
				"message_id":  m.MessageID,
				"msg_type":    m.MsgType,
				"chat_name":   m.ChatName,
				"sender_type": m.SenderType,
				"sender_id":   m.SenderID,
			}
			if len(m.MentionedOpenIDs) > 0 {
				meta["mentioned_open_ids"] = strings.Join(m.MentionedOpenIDs, ",")
			}
			if backfill {
				meta["startup_backfill"] = "true"
			}
			createdAt := parseFeishuCreateTime(m.CreateTime)
			sig := core.Signal{
				ID:        "feishu:" + m.MessageID,
				Source:    p.Name(),
				Zone:      p.zone,
				ChatID:    chatID,
				Sender:    firstNonEmpty(m.SenderName, m.SenderID),
				Content:   m.Content,
				Metadata:  meta,
				CreatedAt: createdAt,
			}
			if err := emit(ctx, sig); err == nil {
				stats.Emitted++
			}
		}
	}
	return stats
}

func (p *WhitelistPoller) resolveWatchlist(ctx context.Context) []string {
	p.mu.Lock()
	maxChats := p.cfg.Watchlist.MaxTotalChats
	extraIDs := append([]string(nil), p.cfg.Watchlist.ExtraChatIDs...)
	includeShortcuts := p.cfg.Watchlist.IncludeFeedShortcuts
	p.mu.Unlock()

	if maxChats <= 0 || maxChats > config.MaxAllowedWatchlistChats {
		maxChats = config.MaxAllowedWatchlistChats
	}

	seen := make(map[string]struct{})
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || len(out) >= maxChats {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}

	for _, id := range extraIDs {
		add(id)
	}
	if includeShortcuts && len(out) < maxChats {
		if shortcuts, err := p.client.ListFeedShortcutChatIDs(ctx, maxChats-len(out)); err == nil {
			for _, id := range shortcuts {
				add(id)
			}
		}
	}
	return out
}

func (p *WhitelistPoller) markSeen(msgID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.seen[msgID]; ok {
		return false
	}
	p.seen[msgID] = struct{}{}
	return true
}

func parseFeishuCreateTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Now().UTC()
	}
	if ms, err := strconv.ParseInt(raw, 10, 64); err == nil && ms > 0 {
		// Feishu im/v1/messages returns Unix milliseconds (13 digits); support seconds (10 digits) too.
		if ms > 1e12 {
			return time.UnixMilli(ms).UTC()
		}
		return time.Unix(ms, 0).UTC()
	}
	return time.Now().UTC()
}

func jitterDuration(maxJitter time.Duration) time.Duration {
	if maxJitter <= 0 {
		return 0
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(maxJitter)))
	if err != nil {
		return 0
	}
	return time.Duration(n.Int64())
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return "unknown"
}

// TriageEngine implements the 3-stage funnel:
// L1 deterministic rules (0 token) -> optional L2 cheap classifier -> structured InboxItem.
type TriageEngine struct {
	OwnerOpenID           string
	OwnerMentions         []string
	VIPSenders            []string
	P0Keywords            []string
	P1Keywords            []string
	DefaultWhitelistLevel core.TriageLevel
	L2Classifier          func(ctx context.Context, sig core.Signal) (core.TriageLevel, string, []string, error)
}

func NewDefaultTriageEngine() *TriageEngine {
	return &TriageEngine{
		P0Keywords: []string{
			"p0", "故障", "线上挂", "告警", "报警", "panic", "oom", "回滚", "紧急",
			"sev0", "sev1", "雪崩", "不可用", "阻断",
		},
		P1Keywords: []string{
			"p1", "报错", "异常", "失败", "超时", "timeout", "上线", "审批", "阻塞",
			"排查", "帮忙", "求助", "问题", "问一下", "请问", "bug", "挂了", "卡住",
			"无法", "error", "failed", "exception", "重跑", "修复",
		},
		DefaultWhitelistLevel: core.TriageP2,
	}
}

func (t *TriageEngine) Evaluate(ctx context.Context, sig core.Signal) (core.InboxItem, bool) {
	text := strings.TrimSpace(sig.Content)
	if text == "" {
		return core.InboxItem{}, false
	}
	lower := strings.ToLower(text)
	level := core.TriageIgnore

	for _, kw := range t.P0Keywords {
		if strings.Contains(lower, strings.ToLower(kw)) {
			level = core.TriageP0
			break
		}
	}
	if level == core.TriageIgnore {
		for _, kw := range t.P1Keywords {
			if strings.Contains(lower, strings.ToLower(kw)) {
				level = core.TriageP1
				break
			}
		}
	}
	if level == core.TriageIgnore && t.OwnerOpenID != "" {
		if mentioned := sig.Metadata["mentioned_open_ids"]; mentioned != "" {
			for _, id := range strings.Split(mentioned, ",") {
				if strings.TrimSpace(id) == t.OwnerOpenID {
					level = core.TriageP1
					break
				}
			}
		}
	}
	if level == core.TriageIgnore {
		for _, m := range t.OwnerMentions {
			if m != "" && strings.Contains(lower, strings.ToLower(m)) {
				level = core.TriageP1
				break
			}
		}
	}
	if level == core.TriageIgnore {
		for _, vip := range t.VIPSenders {
			if vip != "" && strings.EqualFold(sig.Sender, vip) {
				level = core.TriageP2
				break
			}
		}
	}
	// For explicitly whitelisted chats, collect substantive non-trivial messages quietly as P2
	// so important work updates don't vanish just for missing a fixed keyword.
	if level == core.TriageIgnore && t.DefaultWhitelistLevel != "" && t.DefaultWhitelistLevel != core.TriageIgnore {
		if !isShortChitchat(text) {
			level = t.DefaultWhitelistLevel
		}
	}

	summary := text
	if len([]rune(summary)) > 240 {
		summary = string([]rune(summary)[:240]) + "..."
	}
	actions := []string{"派 pi 排查", "派 codex 修复", "忽略"}

	if level != core.TriageIgnore && t.L2Classifier != nil {
		if l2Level, l2Summary, l2Actions, err := t.L2Classifier(ctx, sig); err == nil {
			level = l2Level
			if l2Summary != "" {
				summary = l2Summary
			}
			if len(l2Actions) > 0 {
				actions = l2Actions
			}
		}
	}

	if level == core.TriageIgnore {
		return core.InboxItem{}, false
	}

	chatName := strings.TrimSpace(sig.Metadata["chat_name"])
	title := chatName
	if title == "" {
		title = sig.ChatID
	}
	if sig.Metadata["sender_type"] == "app" && sig.Sender != "" && sig.Sender != "unknown" {
		title = fmt.Sprintf("%s · %s", title, sig.Sender)
	} else if sig.Sender != "" && sig.Sender != "unknown" && !strings.HasPrefix(sig.Sender, "ou_") && !strings.HasPrefix(sig.Sender, "cli_") {
		title = fmt.Sprintf("%s · %s", title, sig.Sender)
	}

	return core.InboxItem{
		ID:               newInboxID(),
		SignalID:         sig.ID,
		Zone:             sig.Zone,
		Level:            level,
		Title:            title,
		Summary:          summary,
		SuggestedActions: actions,
		CreatedAt:        sig.CreatedAt,
	}, true
}

func isShortChitchat(text string) bool {
	trimmed := strings.TrimSpace(text)
	runes := []rune(trimmed)
	if len(runes) < 12 {
		return true
	}
	low := strings.ToLower(trimmed)
	for _, noise := range []string{"中午吃啥", "午饭吃啥", "晚饭吃啥", "收到谢谢", "好的好的", "辛苦啦", "点赞"} {
		if low == noise {
			return true
		}
	}
	return false
}

func newInboxID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "inb_" + hex.EncodeToString(b[:])
}
