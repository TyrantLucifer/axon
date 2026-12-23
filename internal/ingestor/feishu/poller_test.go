package feishu

import (
	"context"
	"testing"

	"github.com/TyrantLucifer/axon/internal/config"
	"github.com/TyrantLucifer/axon/internal/core"
	lark "github.com/TyrantLucifer/axon/internal/feishu"
)

type fakePollerClient struct {
	shortcuts []string
	messages  map[string][]lark.ChatMessage
}

func (f *fakePollerClient) ListFeedShortcutChatIDs(_ context.Context, maxCount int) ([]string, error) {
	if len(f.shortcuts) > maxCount {
		return f.shortcuts[:maxCount], nil
	}
	return f.shortcuts, nil
}

func (f *fakePollerClient) ListRecentChatMessages(_ context.Context, chatID string, _ int) ([]lark.ChatMessage, error) {
	return f.messages[chatID], nil
}

func TestWhitelistPollerCapAndDedupAndTriage(t *testing.T) {
	cfg := config.Default().Feishu.UserIngestor
	cfg.Watchlist.MaxTotalChats = 2
	cfg.Watchlist.ExtraChatIDs = []string{"oc_vip"}

	client := &fakePollerClient{
		shortcuts: []string{"oc_pin1", "oc_pin2", "oc_pin3"},
		messages: map[string][]lark.ChatMessage{
			"oc_vip":  {{MessageID: "om_1", SenderName: "Alice", Content: "线上支付回调 P0 告警，快看下"}},
			"oc_pin1": {{MessageID: "om_2", SenderName: "Bob", Content: "中午吃啥"}},
			"oc_pin2": {{MessageID: "om_3", SenderName: "Carol", Content: "这个不应被扫描（超出上限2）"}},
		},
	}

	poller := NewWhitelistPoller(client, cfg, "default")
	var signals []core.Signal
	emit := func(_ context.Context, s core.Signal) error {
		signals = append(signals, s)
		return nil
	}

	if err := poller.PollOnce(context.Background(), emit); err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}
	// Second poll must deduplicate all messages.
	if err := poller.PollOnce(context.Background(), emit); err != nil {
		t.Fatalf("second PollOnce failed: %v", err)
	}

	if len(signals) != 2 {
		t.Fatalf("expected 2 signals (watchlist cap=2, deduped), got %d: %+v", len(signals), signals)
	}

	triage := NewDefaultTriageEngine()
	item1, keep1 := triage.Evaluate(context.Background(), signals[0])
	_, keep2 := triage.Evaluate(context.Background(), signals[1])

	if !keep1 || item1.Level != core.TriageP0 {
		t.Fatalf("expected P0 triage for alert, got keep=%v item=%+v", keep1, item1)
	}
	if keep2 {
		t.Fatalf("expected casual lunch message to be filtered as noise")
	}
}

func TestTriageOwnerMentionAndWhitelistP2AndPollNow(t *testing.T) {
	cfg := config.Default().Feishu.UserIngestor
	cfg.Watchlist.MaxTotalChats = 5
	cfg.Watchlist.ExtraChatIDs = []string{"oc_team"}

	client := &fakePollerClient{
		messages: map[string][]lark.ChatMessage{
			"oc_team": {
				{
					MessageID:        "om_mention",
					ChatID:           "oc_team",
					ChatName:         "Acme 研发群",
					SenderName:       "ou_peer1",
					Content:          "@Alice 麻烦看一下这个文档内容",
					MentionedOpenIDs: []string{"ou_owner_me"},
				},
				{
					MessageID:  "om_work",
					ChatID:     "oc_team",
					ChatName:   "Acme 研发群",
					SenderName: "ou_peer2",
					Content:    "明天上午十点我们同步一下新清洗架构的排期计划",
				},
				{
					MessageID:  "om_short",
					ChatID:     "oc_team",
					ChatName:   "Acme 研发群",
					SenderName: "ou_peer3",
					Content:    "收到",
				},
			},
		},
	}

	poller := NewWhitelistPoller(client, cfg, "default")
	var firstPass []core.Signal
	if err := poller.PollOnce(context.Background(), func(_ context.Context, s core.Signal) error {
		firstPass = append(firstPass, s)
		return nil
	}); err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}
	if len(firstPass) != 3 {
		t.Fatalf("expected 3 signals on first pass, got %d", len(firstPass))
	}

	// PollNow must re-emit even after PollOnce marked them seen in memory (dedup relies on SQLite).
	var manualPass []core.Signal
	stats := poller.PollNow(context.Background(), func(_ context.Context, s core.Signal) error {
		manualPass = append(manualPass, s)
		return nil
	})
	if len(stats.Errors) > 0 {
		t.Fatalf("PollNow errors: %+v", stats.Errors)
	}
	if stats.ChatsScanned != 1 || stats.Fetched != 3 || len(manualPass) != 3 {
		t.Fatalf("unexpected PollNow stats=%+v emitted=%d", stats, len(manualPass))
	}

	triage := NewDefaultTriageEngine()
	triage.OwnerOpenID = "ou_owner_me"
	triage.OwnerMentions = []string{"Alice"}

	itMention, okMention := triage.Evaluate(context.Background(), firstPass[0])
	if !okMention || itMention.Level != core.TriageP1 {
		t.Fatalf("expected @owner mention to be P1, got ok=%v item=%+v", okMention, itMention)
	}
	if itMention.Title != "Acme 研发群" {
		t.Fatalf("expected readable chat name title, got %q", itMention.Title)
	}

	itWork, okWork := triage.Evaluate(context.Background(), firstPass[1])
	if !okWork || itWork.Level != core.TriageP2 {
		t.Fatalf("expected substantive whitelisted message to be P2, got ok=%v item=%+v", okWork, itWork)
	}

	if _, okShort := triage.Evaluate(context.Background(), firstPass[2]); okShort {
		t.Fatalf("expected short ack '收到' to be ignored")
	}
}
