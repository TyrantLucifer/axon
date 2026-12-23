package engine

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

const inboxSummarySystemPrompt = `你是资深研发中枢 Axon 的飞书监控消息提炼助手。
根据给定的飞书群监控消息，提炼：
1. title：10~22个中文字符（可含必要英文系统名、任务ID或模块名），一眼看清“谁/什么系统 + 发生了什么/需要什么动作”。若原标题开头带有 [群名] 标签，请保留该 [群名] 前缀并精炼后续部分；禁止照抄长 URL、时间戳、JSON 原文或“机器人通知”等无意义字样。
2. summary：28~95个中文字符，用 1~2 句精炼中文交代核心事实（具体报错/任务编号/影响面/需要跟进的动作），去掉冗余模板寒暄与格式噪音。

必须严格只输出一行合法 JSON，不要输出任何额外解释或代码块标记：
{"title":"...","summary":"..."}`

var inboxGroupPrefixRe = regexp.MustCompile(`^(\[[^\]]{1,24}\])\s*`)

func preserveInboxGroupPrefix(origTitle, genTitle string) string {
	genTitle = strings.TrimSpace(genTitle)
	if genTitle == "" {
		return ""
	}
	m := inboxGroupPrefixRe.FindStringSubmatch(strings.TrimSpace(origTitle))
	if len(m) != 2 {
		return genTitle
	}
	prefix := m[1]
	// Ignore generic level prefixes like [P0]/[P1]; only preserve actual group-name tags.
	switch strings.ToUpper(prefix) {
	case "[P0]", "[P1]", "[P2]":
		return genTitle
	}
	if strings.HasPrefix(genTitle, prefix) {
		return genTitle
	}
	return prefix + " " + genTitle
}

// maybeAutoSummarizeInboxAsync runs lightweight LLM title+summary refinement in the background
// whenever a new Feishu monitored inbox item is stored, never blocking polling.
func (m *Manager) maybeAutoSummarizeInboxAsync(inboxID string) {
	cfg := m.GetUtilityConfig()
	if !cfg.AutoSummarize {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		if _, err := m.SummarizeInboxItem(ctx, inboxID, false); err != nil {
			log.Printf("auto-summarize inbox %s skipped/failed: %v", inboxID, err)
		}
	}()
}

// SummarizeInboxItem uses the configured fast Utility LLM to refine a Feishu monitored Inbox item's
// title and summary while preserving RawContent intact.
func (m *Manager) SummarizeInboxItem(ctx context.Context, inboxID string, force bool) (core.InboxItem, error) {
	item, err := m.store.GetInboxItem(ctx, inboxID)
	if err != nil {
		return core.InboxItem{}, err
	}
	if item.AISummarized && !force {
		return item, nil
	}

	rawText := strings.TrimSpace(item.RawContent)
	if rawText == "" {
		rawText = strings.TrimSpace(item.Summary)
	}
	if rawText == "" && strings.TrimSpace(item.Title) == "" {
		return item, fmt.Errorf("消息内容为空，无法提炼摘要")
	}

	inFlightKey := "inbox:" + inboxID
	m.sumMu.Lock()
	if m.sumInFlight == nil {
		m.sumInFlight = map[string]bool{}
	}
	if m.sumInFlight[inFlightKey] {
		m.sumMu.Unlock()
		return item, fmt.Errorf("inbox item %s is already being summarized", inboxID)
	}
	m.sumInFlight[inFlightKey] = true
	m.sumMu.Unlock()
	defer func() {
		m.sumMu.Lock()
		delete(m.sumInFlight, inFlightKey)
		m.sumMu.Unlock()
	}()

	select {
	case m.sumSem <- struct{}{}:
		defer func() { <-m.sumSem }()
	case <-ctx.Done():
		return item, ctx.Err()
	}

	var digest strings.Builder
	fmt.Fprintf(&digest, "告警级别：%s\n原标题：%s\n原始消息内容：\n%s",
		item.Level, strings.TrimSpace(item.Title), truncateRunes(rawText, 1800))

	cfg := m.GetUtilityConfig()
	runner := m.utilityRunner
	if runner == nil {
		runner = runEphemeralUtilityPrompt
	}

	raw, err := runner(ctx, cfg, inboxSummarySystemPrompt, digest.String())
	if err != nil {
		return item, fmt.Errorf("辅助模型提炼飞书消息失败（%s）: %w", cfg.Engine, err)
	}
	genTitle, genSummary, ok := parseSummaryJSON(raw)
	if !ok {
		return item, fmt.Errorf("辅助模型返回格式无法解析: %s", truncateRunes(strings.TrimSpace(raw), 120))
	}

	genTitle = preserveInboxGroupPrefix(item.Title, genTitle)
	genTitle = truncateRunes(strings.TrimSpace(genTitle), 56)
	genSummary = truncateRunes(strings.TrimSpace(genSummary), 180)
	if genTitle == "" {
		genTitle = item.Title
	}
	if genSummary == "" {
		genSummary = item.Summary
	}

	if err := m.store.UpdateInboxSummary(ctx, inboxID, genTitle, genSummary); err != nil {
		return item, err
	}
	return m.store.GetInboxItem(ctx, inboxID)
}

// GetBatchInboxSummarizeStatus returns live progress of batch inbox summarization.
func (m *Manager) GetBatchInboxSummarizeStatus() core.BatchSummarizeStatus {
	m.sumMu.Lock()
	defer m.sumMu.Unlock()
	return m.inboxBatchSum
}

// StartBatchSummarizeInbox launches a background job to polish existing Feishu Inbox items
// with sharp Chinese titles & summaries using the configured fast Utility LLM.
func (m *Manager) StartBatchSummarizeInbox(ctx context.Context, force bool, limit int) (core.BatchSummarizeStatus, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	m.sumMu.Lock()
	if m.inboxBatchSum.Running {
		st := m.inboxBatchSum
		m.sumMu.Unlock()
		return st, nil
	}
	m.sumMu.Unlock()

	items, err := m.store.ListInboxItems(ctx, limit)
	if err != nil {
		return core.BatchSummarizeStatus{}, err
	}
	var targets []core.InboxItem
	for _, it := range items {
		if !force && it.AISummarized {
			continue
		}
		targets = append(targets, it)
	}

	now := time.Now().UTC()
	st := core.BatchSummarizeStatus{
		Running:   len(targets) > 0,
		Total:     len(targets),
		StartedAt: &now,
	}
	if len(targets) == 0 {
		fin := time.Now().UTC()
		st.FinishedAt = &fin
		m.sumMu.Lock()
		m.inboxBatchSum = st
		m.sumMu.Unlock()
		return st, nil
	}

	m.sumMu.Lock()
	m.inboxBatchSum = st
	m.sumMu.Unlock()

	go func(list []core.InboxItem) {
		for _, it := range list {
			m.sumMu.Lock()
			m.inboxBatchSum.CurrentTitle = it.Title
			m.sumMu.Unlock()

			itemCtx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
			_, sErr := m.SummarizeInboxItem(itemCtx, it.ID, force)
			cancel()

			m.sumMu.Lock()
			m.inboxBatchSum.Done++
			if sErr != nil {
				m.inboxBatchSum.Failed++
				m.inboxBatchSum.LastError = sErr.Error()
			} else {
				m.inboxBatchSum.Updated++
			}
			m.sumMu.Unlock()
		}
		fin := time.Now().UTC()
		m.sumMu.Lock()
		m.inboxBatchSum.Running = false
		m.inboxBatchSum.CurrentTitle = ""
		m.inboxBatchSum.FinishedAt = &fin
		m.sumMu.Unlock()
	}(targets)

	return st, nil
}
