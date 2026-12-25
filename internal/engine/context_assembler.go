package engine

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/routing"
)

// ContextAssembler builds clean, compliance-scoped cognitive views from the Canonical World Model.
type ContextAssembler interface {
	AssembleBrainContext(ctx context.Context, zone, workerName string) (string, []string, error)
	HydrateSessionContext(ctx context.Context, sess core.Session, initialPrompt string, isPublicGroup bool) (string, error)
}

type defaultContextAssembler struct {
	m *Manager
}

// AssembleBrainWorldView returns the structured live World View for the SuperBrain in the given zone
// along with the list of active Case IDs included in the view.
func (m *Manager) AssembleBrainWorldView(ctx context.Context, zone, workerName string) (string, []string, error) {
	if m.contextAssembler == nil {
		return "", nil, nil
	}
	return m.contextAssembler.AssembleBrainContext(ctx, zone, workerName)
}

// HydrateNewSessionPrompt enriches an initial prompt for a new non-super session with relevant
// same-zone / same-audience World Model background when appropriate.
// On error, no relevant match, or public_group fail-closed, it returns initialPrompt unchanged.
func (m *Manager) HydrateNewSessionPrompt(ctx context.Context, sess core.Session, initialPrompt string, isPublicGroup bool) string {
	if strings.TrimSpace(initialPrompt) == "" || m.contextAssembler == nil {
		return initialPrompt
	}
	if strings.Contains(initialPrompt, "[关联全局背景") {
		return initialPrompt
	}
	bg, err := m.contextAssembler.HydrateSessionContext(ctx, sess, initialPrompt, isPublicGroup)
	if err != nil || strings.TrimSpace(bg) == "" {
		return initialPrompt
	}
	return strings.TrimSpace(bg) + "\n\n" + initialPrompt
}

// AssembleBrainContext constructs the declarative World Model cognitive view for the SuperBrain,
// enforcing strict corp/personal zone isolation and routing compliance guardrails (P0-1).
func (a *defaultContextAssembler) AssembleBrainContext(ctx context.Context, zone, workerName string) (string, []string, error) {
	if a.m == nil || a.m.store == nil {
		return "", nil, nil
	}
	normZone := core.NormalizeWorldZone(zone)
	workerName = strings.TrimSpace(workerName)
	policy := a.m.GetRoutingPolicy()
	trustTier := policy.EngineTrustTier(workerName)

	// P0-1 Compliance Gate:
	// Under strict mode, NEVER inject corp World Cases into a personal-tier engine!
	if normZone == core.WorldZoneCorp && trustTier == routing.TrustTierPersonal {
		if policy.GuardrailMode == routing.GuardrailStrict {
			notice := fmt.Sprintf("[合规隔离 · strict 模式] 引擎 `%s` 为个人订阅级别，已拦截注入企业（corp）世界模型活态势；请切换至企业合规引擎以获取完整企业态势。", workerName)
			return notice, nil, nil
		}
	}

	now := time.Now().UTC()
	cutoff72h := now.Add(-72 * time.Hour)
	cutoff24h := now.Add(-24 * time.Hour)

	allCases, err := a.m.store.ListCases(ctx, core.CaseFilter{
		Zone:           normZone,
		IncludeClosed:  true,
		ClosedSinceHrs: 72,
		Limit:          120,
	})
	if err != nil {
		return "", nil, err
	}
	rels, _ := a.m.store.ListZoneRelations(ctx, normZone, 100)
	relsByCase := make(map[string][]core.CaseRelation)
	for _, r := range rels {
		relsByCase[r.CaseID] = append(relsByCase[r.CaseID], r)
		relsByCase[r.TargetCaseID] = append(relsByCase[r.TargetCaseID], r)
	}

	var (
		urgentCases []core.Case
		otherActive []core.Case
		closed24h   []core.Case
	)
	const (
		maxUrgentCases = 12
		maxOtherActive = 10
		maxClosed24h   = 6
	)
	for _, c := range allCases {
		if c.Status.IsActive() {
			// Apply recency attention decay for non-waiting items; waiting_user and recent P0/P1 get priority,
			// capped strictly so WorldSnapshot stays compact (< 6KB) instead of ballooning to 25KB+.
			isFresh72h := c.LastEventAt.IsZero() || !c.LastEventAt.Before(cutoff72h)
			if c.Status == core.CaseStatusWaitingUser || ((c.Priority == "P0" || c.Priority == "P1") && isFresh72h) {
				if len(urgentCases) < maxUrgentCases {
					urgentCases = append(urgentCases, c)
				}
			} else if isFresh72h {
				if len(otherActive) < maxOtherActive {
					otherActive = append(otherActive, c)
				}
			}
			continue
		}
		if len(closed24h) < maxClosed24h && !c.LastEventAt.Before(cutoff24h) {
			closed24h = append(closed24h, c)
		}
	}

	activeIDs := make([]string, 0, len(urgentCases)+len(otherActive))
	for _, c := range urgentCases {
		activeIDs = append(activeIDs, c.ID)
	}
	for _, c := range otherActive {
		activeIDs = append(activeIDs, c.ID)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "【当前世界模型活态势板 · zone=%s】\n", normZone)
	if normZone == core.WorldZoneCorp && trustTier == routing.TrustTierPersonal && policy.GuardrailMode == routing.GuardrailWarn {
		fmt.Fprintf(&b, "[合规提醒] 当前主脑引擎 `%s` 属于个人订阅通道，正在查看企业（corp）分区态势，请避免外泄敏感凭证或内部源码。\n", workerName)
	}

	if len(urgentCases) == 0 && len(otherActive) == 0 && len(closed24h) == 0 {
		b.WriteString("（当前分区暂无活跃或近期事项）\n")
		return truncateRunes(strings.TrimSpace(b.String()), 5500), activeIDs, nil
	}

	formatCaseLine := func(c core.Case) string {
		var parts []string
		parts = append(parts, fmt.Sprintf("- `[%s]` [%s|%s|%s] %s", c.ID, c.Kind, c.Status, c.Priority, truncateRunes(c.Title, 80)))
		if sum := strings.TrimSpace(c.Summary); sum != "" && sum != c.Title {
			parts = append(parts, "摘要："+truncateRunes(compactSpaces(sum), 140))
		}
		if na := strings.TrimSpace(c.NextAction); na != "" {
			parts = append(parts, "下一步："+truncateRunes(compactSpaces(na), 90))
		}
		if c.PrimarySessionID != "" {
			parts = append(parts, "关联会话："+c.PrimarySessionID)
		}
		if list := relsByCase[c.ID]; len(list) > 0 {
			var relStrs []string
			for i, r := range list {
				if i >= 3 {
					break
				}
				peer := r.TargetCaseID
				if peer == c.ID {
					peer = r.CaseID
				}
				entry := fmt.Sprintf("%s->%s", r.Relation, peer)
				if ev := strings.TrimSpace(r.Evidence); ev != "" {
					entry += "(" + truncateRunes(compactSpaces(ev), 40) + ")"
				}
				relStrs = append(relStrs, entry)
			}
			if len(relStrs) > 0 {
				parts = append(parts, "关系："+strings.Join(relStrs, ", "))
			}
		}
		return strings.Join(parts, " · ")
	}

	if len(urgentCases) > 0 {
		b.WriteString("\n### A. 待决事项与高优进行中 Case（P0/P1/待拍板）\n")
		for _, c := range urgentCases {
			b.WriteString(formatCaseLine(c))
			b.WriteByte('\n')
		}
	}
	if len(otherActive) > 0 {
		b.WriteString("\n### B. 其他活跃 Case（话题群 / 编码 / 群指令）\n")
		for _, c := range otherActive {
			b.WriteString(formatCaseLine(c))
			b.WriteByte('\n')
		}
	}
	if len(closed24h) > 0 {
		b.WriteString("\n### C. 最近 24h 已闭环 Case 速览\n")
		for _, c := range closed24h {
			b.WriteString(formatCaseLine(c))
			b.WriteByte('\n')
		}
	}

	return truncateRunes(strings.TrimSpace(b.String()), 5500), activeIDs, nil
}

// HydrateSessionContext recalls 1-2 highly relevant active Cases for a newly started non-super session.
// Strict P0-2 Public Group Isolation:
//   - If isPublicGroup == true, Audience is forced to "public_group" and SourceChatID MUST be non-empty;
//     if SourceChatID is empty, it fails closed and returns "", nil immediately.
//   - Private Cases are NEVER leaked into shared colleague groups.
func (a *defaultContextAssembler) HydrateSessionContext(ctx context.Context, sess core.Session, initialPrompt string, isPublicGroup bool) (string, error) {
	if a.m == nil || a.m.store == nil || sess.IsSuper {
		return "", nil
	}
	prompt := strings.TrimSpace(initialPrompt)
	if prompt == "" {
		return "", nil
	}

	normZone := core.NormalizeWorldZone(sess.Zone)
	policy := a.m.GetRoutingPolicy()
	if normZone == core.WorldZoneCorp &&
		policy.GuardrailMode == routing.GuardrailStrict &&
		policy.EngineTrustTier(sess.ActiveWorker.AdapterName) == routing.TrustTierPersonal {
		return "", nil
	}

	filter := core.CaseFilter{
		Zone:           normZone,
		IncludeClosed:  true,
		ClosedSinceHrs: 72,
		Limit:          20,
	}
	if isPublicGroup {
		chatID := ""
		if sess.FeishuBinding != nil {
			chatID = strings.TrimSpace(sess.FeishuBinding.ChatID)
		}
		// P0-2 Fail-Closed: without a verified shared group chat_id, never hydrate anything.
		if chatID == "" {
			return "", nil
		}
		filter.Audience = core.WorldAudiencePublicGroup
		filter.SourceChatID = chatID
	}

	// Gather candidates via FTS (with extracted keywords) + recent scoped cases.
	ftsHits := make(map[string]bool)
	candMap := make(map[string]core.Case)

	if ftsQuery := extractHydrationQueryTerms(prompt); ftsQuery != "" {
		ftsFilter := filter
		ftsFilter.Query = ftsQuery
		ftsFilter.Limit = 8
		if hits, err := a.m.store.SearchCasesFTS(ctx, ftsFilter); err == nil {
			for _, c := range hits {
				if isPublicGroup && (c.Audience != core.WorldAudiencePublicGroup || c.SourceChatID != filter.SourceChatID) {
					continue
				}
				if c.PrimarySessionID == sess.ID {
					continue
				}
				ftsHits[c.ID] = true
				candMap[c.ID] = c
			}
		}
	}

	if recent, err := a.m.store.ListCases(ctx, filter); err == nil {
		for _, c := range recent {
			if isPublicGroup && (c.Audience != core.WorldAudiencePublicGroup || c.SourceChatID != filter.SourceChatID) {
				continue
			}
			if c.PrimarySessionID == sess.ID {
				continue
			}
			if _, exists := candMap[c.ID]; !exists {
				candMap[c.ID] = c
			}
		}
	}
	if len(candMap) == 0 {
		return "", nil
	}

	type scoredCase struct {
		c     core.Case
		score int
	}
	promptLower := strings.ToLower(prompt)
	promptTokens := extractPromptTokens(promptLower)
	scored := make([]scoredCase, 0, len(candMap))
	for _, c := range candMap {
		sc := scoreHydrationCandidate(c, promptLower, promptTokens, ftsHits[c.ID])
		if sc >= 3 {
			scored = append(scored, scoredCase{c: c, score: sc})
		}
	}
	if len(scored) == 0 {
		return "", nil
	}

	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].c.LastEventAt.After(scored[j].c.LastEventAt)
	})
	if len(scored) > 2 {
		scored = scored[:2]
	}

	var b strings.Builder
	b.WriteString("[关联全局背景 · 供参考]\n")
	for _, item := range scored {
		c := item.c
		fmt.Fprintf(&b, "- [%s] [%s|%s|%s] %s", c.ID, c.Kind, c.Status, c.Priority, truncateRunes(c.Title, 80))
		if sum := strings.TrimSpace(c.Summary); sum != "" && sum != c.Title {
			fmt.Fprintf(&b, "：%s", truncateRunes(compactSpaces(sum), 160))
		}
		var meta []string
		if c.PrimarySessionID != "" {
			meta = append(meta, "关联会话："+c.PrimarySessionID)
		}
		if na := strings.TrimSpace(c.NextAction); na != "" {
			meta = append(meta, "下一步："+truncateRunes(compactSpaces(na), 80))
		}
		if len(meta) > 0 {
			fmt.Fprintf(&b, "（%s）", strings.Join(meta, "；"))
		}
		b.WriteByte('\n')
	}
	return truncateRunes(strings.TrimSpace(b.String()), 1200), nil
}

func extractHydrationQueryTerms(prompt string) string {
	tokens := extractPromptTokens(strings.ToLower(prompt))
	if len(tokens) == 0 {
		return ""
	}
	if len(tokens) > 8 {
		tokens = tokens[:8]
	}
	return strings.Join(tokens, " ")
}

func extractPromptTokens(lower string) []string {
	seen := make(map[string]bool)
	var out []string
	var cur strings.Builder
	flushASCII := func() {
		if cur.Len() >= 2 {
			tok := cur.String()
			if !seen[tok] && !isStopwordToken(tok) {
				seen[tok] = true
				out = append(out, tok)
			}
		}
		cur.Reset()
	}

	var cjkRun []rune
	flushCJK := func() {
		if len(cjkRun) >= 2 {
			for i := 0; i < len(cjkRun)-1; i++ {
				bg := string(cjkRun[i : i+2])
				if !seen[bg] && !isStopwordToken(bg) {
					seen[bg] = true
					out = append(out, bg)
				}
			}
		}
		cjkRun = cjkRun[:0]
	}

	for _, r := range lower {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
			flushCJK()
			cur.WriteRune(r)
		case unicode.Is(unicode.Han, r):
			flushASCII()
			cjkRun = append(cjkRun, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return out
}

func isStopwordToken(tok string) bool {
	switch tok {
	case "the", "and", "for", "with", "that", "this", "from", "have", "please", "help",
		"一下", "帮我", "帮忙", "那个", "这个", "刚才", "顺手", "继续", "处理", "问题", "看看", "查下":
		return true
	default:
		return false
	}
}

func scoreHydrationCandidate(c core.Case, promptLower string, promptTokens []string, isFTSHit bool) int {
	score := 0
	if isFTSHit {
		score += 3
	}
	for _, ent := range c.Entities {
		e := strings.ToLower(strings.TrimSpace(ent))
		if len([]rune(e)) < 2 {
			continue
		}
		if strings.Contains(promptLower, e) {
			score += 5
		}
	}
	haystack := strings.ToLower(c.Title + " " + c.Summary + " " + c.Fingerprint)
	matchedTokens := 0
	for _, tok := range promptTokens {
		if strings.Contains(haystack, tok) {
			matchedTokens++
			if len(tok) >= 3 && isASCIIWord(tok) {
				score += 3
			} else {
				score += 2
			}
			if matchedTokens >= 5 {
				break
			}
		}
	}
	if score > 0 && c.Status.IsActive() {
		score++
	}
	return score
}

func isASCIIWord(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] > 127 {
			return false
		}
	}
	return true
}
