package feishu

import (
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func TestParseSelfCommand(t *testing.T) {
	presets := []core.AgentPreset{
		{ID: "mr-reviewer", Name: "MR 严格审查官", Avatar: "🔍", Aliases: []string{"review", "mr"}},
		{ID: "incident-triage", Name: "Acme 排障值班员", Avatar: "🚨", Aliases: []string{"triage", "ops"}},
		{ID: "my-sql-helper", Name: "SQL 专家", Avatar: "🐘", Aliases: []string{"sql"}},
	}
	workers := []string{"pi", "codex", "gemini", "claude"}

	cases := []struct {
		name     string
		input    string
		wantOK   bool
		wantKind string
		wantID   string
		wantTask string
	}{
		{
			name:     "slash a uses isolated per-thread session with user identity",
			input:    "/a 锐评一下这个话题",
			wantOK:   true,
			wantKind: "thread_session",
			wantID:   "thread",
			wantTask: "锐评一下这个话题",
		},
		{
			name:     "slash a inline @codex routes to worker in any group",
			input:    "/a @codex 修一下这个并发 bug",
			wantOK:   true,
			wantKind: "worker",
			wantID:   "codex",
			wantTask: "修一下这个并发 bug",
		},
		{
			name:     "slash a inline @gemini with --private flag",
			input:    "/a @gemini --private 总结这个话题",
			wantOK:   true,
			wantKind: "worker",
			wantID:   "gemini",
			wantTask: "总结这个话题",
		},
		{
			name:     "slash a inline @review routes to preset",
			input:    "/a @review 看看这个 MR",
			wantOK:   true,
			wantKind: "preset",
			wantID:   "mr-reviewer",
			wantTask: "看看这个 MR",
		},
		{
			name:     "slash a inline @super routes privately to Axon Core",
			input:    "/a @super 统筹排查一下",
			wantOK:   true,
			wantKind: "super",
			wantID:   "super",
			wantTask: "统筹排查一下",
		},
		{
			name:     "slash a? routes privately to Axon Core",
			input:    "/a? 帮我私下查下这个报错",
			wantOK:   true,
			wantKind: "super",
			wantID:   "super",
			wantTask: "帮我私下查下这个报错",
		},
		{
			name:     "slash a mentioning coworker keeps normal thread_session",
			input:    "/a @Bob 这句话怎么评价",
			wantOK:   true,
			wantKind: "thread_session",
			wantID:   "thread",
			wantTask: "@Bob 这句话怎么评价",
		},
		{
			name:     "super command routes privately to Axon Core",
			input:    "/super 帮我盯一下上面的 MR 性能回放",
			wantOK:   true,
			wantKind: "super",
			wantID:   "super",
			wantTask: "帮我盯一下上面的 MR 性能回放",
		},
		{
			name:     "fullwidth slash a works",
			input:    "／a 检查下 MR #55 的性能退化",
			wantOK:   true,
			wantKind: "thread_session",
			wantID:   "thread",
			wantTask: "检查下 MR #55 的性能退化",
		},
		{
			name:     "bare /a uses default contextual prompt",
			input:    "/a",
			wantOK:   true,
			wantKind: "thread_session",
			wantID:   "thread",
			wantTask: "请结合上方飞书群聊上下文，快速分析问题并给出排查/处理建议。",
		},
		{
			name:   "legacy top-level preset /review ignored in coworker group",
			input:  "/review 检查下 MR #55",
			wantOK: false,
		},
		{
			name:   "legacy top-level worker /codex ignored in coworker group",
			input:  "/codex 分析一下根因",
			wantOK: false,
		},
		{
			name:   "legacy top-level /boss ignored in coworker group",
			input:  "/boss 查下日志",
			wantOK: false,
		},
		{
			name:   "unix file path must NOT trigger",
			input:  "/usr/local/bin/axon status",
			wantOK: false,
		},
		{
			name:   "api path must NOT trigger",
			input:  "/api/v1/sessions 500 了",
			wantOK: false,
		},
		{
			name:   "unknown slash word must NOT trigger",
			input:  "/unknown 随便聊聊",
			wantOK: false,
		},
		{
			name:   "normal message ignored",
			input:  "好的收到，我稍后看下",
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseSelfCommand(tc.input, presets, workers)
			if ok != tc.wantOK {
				t.Fatalf("ParseSelfCommand(%q) ok=%v, want %v (got=%+v)", tc.input, ok, tc.wantOK, got)
			}
			if !tc.wantOK {
				return
			}
			if got.TargetKind != tc.wantKind || got.TargetID != tc.wantID {
				t.Fatalf("ParseSelfCommand(%q) target=(%s,%s), want (%s,%s)",
					tc.input, got.TargetKind, got.TargetID, tc.wantKind, tc.wantID)
			}
			if got.Task != tc.wantTask {
				t.Fatalf("ParseSelfCommand(%q) task=%q, want %q", tc.input, got.Task, tc.wantTask)
			}
		})
	}
}

func TestIsOwnerSignal(t *testing.T) {
	sigOwner := core.Signal{
		Sender:   "Alice",
		Metadata: map[string]string{"sender_id": "ou_owner_123", "sender_type": "user"},
	}
	if !IsOwnerSignal(sigOwner, "ou_owner_123", "") {
		t.Fatalf("expected owner match by sender_id")
	}

	sigOther := core.Signal{
		Sender:   "张三",
		Metadata: map[string]string{"sender_id": "ou_other_999", "sender_type": "user"},
	}
	if IsOwnerSignal(sigOther, "ou_owner_123", "Alice") {
		t.Fatalf("non-owner message must NOT match as owner signal")
	}

	sigBot := core.Signal{
		Sender:   "Alice",
		Metadata: map[string]string{"sender_id": "ou_owner_123", "sender_type": "app"},
	}
	if IsOwnerSignal(sigBot, "ou_owner_123", "Alice") {
		t.Fatalf("app/bot message must NOT match as owner signal")
	}
}

func TestMatchesAutoAlertRule(t *testing.T) {
	p0Item := core.InboxItem{Level: core.TriageP0, Title: "[报警群] Acme OOM", Summary: "清洗任务 1000990 失败"}
	p1Item := core.InboxItem{Level: core.TriageP1, Title: "[项目群] @Alice 看下 MR", Summary: "需要 code review"}
	p2Item := core.InboxItem{Level: core.TriageP2, Title: "[闲聊群] 午饭", Summary: "吃什么"}

	disabled := core.FeishuAutoDispatchConfig{AutoAlertEnabled: false, AutoAlertMinLevel: "P1"}
	if MatchesAutoAlertRule(disabled, p0Item) {
		t.Fatalf("disabled config must not match")
	}

	p0Only := core.FeishuAutoDispatchConfig{AutoAlertEnabled: true, AutoAlertMinLevel: "P0"}
	if !MatchesAutoAlertRule(p0Only, p0Item) {
		t.Fatalf("P0 config should match P0 item")
	}
	if MatchesAutoAlertRule(p0Only, p1Item) {
		t.Fatalf("P0-only config must not match P1 item")
	}

	p1AndKW := core.FeishuAutoDispatchConfig{
		AutoAlertEnabled:  true,
		AutoAlertMinLevel: "P1",
		AutoAlertKeywords: []string{"Acme", "OOM"},
	}
	if !MatchesAutoAlertRule(p1AndKW, p0Item) {
		t.Fatalf("keyword filter should match Acme OOM")
	}
	if MatchesAutoAlertRule(p1AndKW, p1Item) {
		t.Fatalf("keyword filter should reject unrelated MR message")
	}
	if MatchesAutoAlertRule(p1AndKW, p2Item) {
		t.Fatalf("P2 item must never match P1 threshold")
	}
}

func TestAutoDispatchGuardIdempotencyAndRateLimit(t *testing.T) {
	g := NewAutoDispatchGuard()
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	if ok, reason := g.TryAcquire("om_1", 2, now); !ok || reason != "" {
		t.Fatalf("first acquire failed: ok=%v reason=%s", ok, reason)
	}
	// Duplicate message_id must be rejected.
	if ok, reason := g.TryAcquire("om_1", 2, now.Add(5*time.Second)); ok || reason != "duplicate" {
		t.Fatalf("duplicate acquire should fail with duplicate, got ok=%v reason=%s", ok, reason)
	}
	// Second distinct message succeeds.
	if ok, _ := g.TryAcquire("om_2", 2, now.Add(10*time.Second)); !ok {
		t.Fatalf("second acquire should succeed")
	}
	// Third within same hour hits rate limit.
	if ok, reason := g.TryAcquire("om_3", 2, now.Add(20*time.Second)); ok || reason != "rate_limited" {
		t.Fatalf("third acquire should fail with rate_limited, got ok=%v reason=%s", ok, reason)
	}
	if got := g.CountLastHour(now.Add(30 * time.Second)); got != 2 {
		t.Fatalf("CountLastHour=%d, want 2", got)
	}
	// After 1 hour passes, window slides and allows again.
	if ok, _ := g.TryAcquire("om_4", 2, now.Add(61*time.Minute)); !ok {
		t.Fatalf("acquire after 1h window expiry should succeed")
	}
}

func TestNeedsWideContextAndSlashAUnifiedCommand(t *testing.T) {
	cmd, ok := ParseSelfCommand("/a 总结今天这个群讨论的重点和待办", nil, nil)
	if !ok || cmd.TargetKind != "thread_session" || !NeedsWideContext(cmd.Task) || cmd.ReplyIdentity != "user" || cmd.ReplyOverride != "thread" {
		t.Fatalf("expected /a summary to route to thread_session with user identity, got ok=%v cmd=%+v", ok, cmd)
	}
	cmd2, ok := ParseSelfCommand("/a 查一下上面这个任务为什么失败", nil, nil)
	if !ok || cmd2.TargetKind != "thread_session" || NeedsWideContext(cmd2.Task) {
		t.Fatalf("expected /a triage to route to thread_session with normal context, got ok=%v cmd=%+v", ok, cmd2)
	}
	if got := ResolveContextMessageLimit("总结下最近5000条消息"); got != 5000 {
		t.Fatalf("ResolveContextMessageLimit(5000)=%d, want 5000", got)
	}
	if got := ResolveContextMessageLimit("总结一下今天的讨论"); got != 300 {
		t.Fatalf("ResolveContextMessageLimit(wide)=%d, want 300", got)
	}
	if got := ResolveContextMessageLimit("查一下上面报错"); got != 30 {
		t.Fatalf("ResolveContextMessageLimit(default)=%d, want 30", got)
	}
	cmdBang, ok := ParseSelfCommand("/a! 总结这个群的历史消息", nil, nil)
	if !ok || cmdBang.Command != "/a" || cmdBang.ReplyOverride != "thread" || cmdBang.ReplyIdentity != "user" || cmdBang.Task != "总结这个群的历史消息" {
		t.Fatalf("expected /a! to set ReplyOverride=thread + user identity, got ok=%v cmd=%+v", ok, cmdBang)
	}
	cmdQ, ok := ParseSelfCommand("/a? 私下帮我查一下", nil, nil)
	if !ok || cmdQ.TargetKind != "super" || cmdQ.ReplyOverride != "private" || cmdQ.Task != "私下帮我查一下" {
		t.Fatalf("expected /a? to route privately to super, got ok=%v cmd=%+v", ok, cmdQ)
	}
	cmdPriv, ok := ParseSelfCommand("/a --private 查一下日志", nil, nil)
	if !ok || cmdPriv.ReplyOverride != "private" || cmdPriv.Task != "查一下日志" {
		t.Fatalf("expected --private to set ReplyOverride=private, got ok=%v cmd=%+v", ok, cmdPriv)
	}
	cmdConfirm, ok := ParseSelfCommand("/a --confirm 给群里回复", nil, nil)
	if !ok || cmdConfirm.ReplyIdentity != "user" || !cmdConfirm.ConfirmReply || cmdConfirm.Task != "给群里回复" {
		t.Fatalf("expected /a --confirm parsed, got ok=%v cmd=%+v", ok, cmdConfirm)
	}
	cmdBot, ok := ParseSelfCommand("/a --as-bot 发一张卡片", nil, nil)
	if !ok || cmdBot.ReplyIdentity != "bot" || cmdBot.Task != "发一张卡片" {
		t.Fatalf("expected --as-bot parsed, got ok=%v cmd=%+v", ok, cmdBot)
	}
	cmdShortPriv, ok := ParseSelfCommand("/a -p 那你看看怎么修？", nil, nil)
	if !ok || cmdShortPriv.ReplyOverride != "private" || cmdShortPriv.ReplyIdentity != "" || cmdShortPriv.Task != "那你看看怎么修？" || cmdShortPriv.UnknownFlag != "" {
		t.Fatalf("expected -p to route privately, got ok=%v cmd=%+v", ok, cmdShortPriv)
	}
	cmdTypo, ok := ParseSelfCommand("/a --privte 那你看看怎么修？", nil, nil)
	if !ok || cmdTypo.ReplyOverride != "private" || cmdTypo.ReplyIdentity != "" || cmdTypo.UnknownFlag != "--privte" || cmdTypo.Task != "那你看看怎么修？" {
		t.Fatalf("expected unknown flag --privte to fail-closed to private, got ok=%v cmd=%+v", ok, cmdTypo)
	}
	cmdText, ok := ParseSelfCommand("/a -t 用大白话回一下", nil, nil)
	if !ok || cmdText.ReplyOverride != "thread" || cmdText.ReplyIdentity != "user" || cmdText.ReplyFormat != "text" || cmdText.Task != "用大白话回一下" {
		t.Fatalf("expected -t to set ReplyFormat=text, got ok=%v cmd=%+v", ok, cmdText)
	}
	cmdCard, ok := ParseSelfCommand("/a --card 总结一下", nil, nil)
	if !ok || cmdCard.ReplyOverride != "thread" || cmdCard.ReplyFormat != "card" || cmdCard.Task != "总结一下" {
		t.Fatalf("expected --card to set ReplyFormat=card, got ok=%v cmd=%+v", ok, cmdCard)
	}
	cmdDelim, ok := ParseSelfCommand("/a -- --foo 是什么参数", nil, nil)
	if !ok || cmdDelim.ReplyOverride != "thread" || cmdDelim.UnknownFlag != "" || cmdDelim.Task != "--foo 是什么参数" {
		t.Fatalf("expected -- delimiter to preserve literal flag text, got ok=%v cmd=%+v", ok, cmdDelim)
	}
	cmdBullet, ok := ParseSelfCommand("/a -10 这个报错啥意思", nil, nil)
	if !ok || cmdBullet.ReplyOverride != "thread" || cmdBullet.UnknownFlag != "" || cmdBullet.Task != "-10 这个报错啥意思" {
		t.Fatalf("expected -10 not to be treated as unknown flag, got ok=%v cmd=%+v", ok, cmdBullet)
	}
	cmdSingleDashTypo, ok := ParseSelfCommand("/a -private 查一下内部日志", nil, nil)
	if !ok || cmdSingleDashTypo.ReplyOverride != "private" || cmdSingleDashTypo.UnknownFlag != "-private" {
		t.Fatalf("expected -private to fail-closed to private, got ok=%v cmd=%+v", ok, cmdSingleDashTypo)
	}
	cmdTypoWithReply, ok := ParseSelfCommand("/a --privte --reply 不要发群", nil, nil)
	if !ok || cmdTypoWithReply.ReplyOverride != "private" || cmdTypoWithReply.UnknownFlag != "--privte" {
		t.Fatalf("expected --privte --reply to stay fail-closed private, got ok=%v cmd=%+v", ok, cmdTypoWithReply)
	}
}
