package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/TyrantLucifer/axon/internal/core"
)

type tagConsolidationRecord struct {
	SessionID string
	OldTags   []string
	NewTags   []string
}

type categoryConsolidationRecord struct {
	SessionID   string
	OldCategory core.SessionCategory
	NewCategory core.SessionCategory
}

type tagConsolidationResult struct {
	UniqueBefore            int
	UniqueAfter             int
	TagsMerged              int
	SessionsUpdated         int
	CategoriesConsolidated  int
	CategorySessionsUpdated int
	ActiveCategories        []string
	Records                 []tagConsolidationRecord
	CategoryRecords         []categoryConsolidationRecord
	LastError               string
}

const (
	tagConsolidateHeadLimit       = 120
	tagConsolidateTailBatchSize   = 120
	tagConsolidateCatalogMaxCount = 100
	classifyPromptCanonicalLimit  = 50
	summarizePromptCanonicalLimit = 40
)

const tagConsolidateHeadSystemPrompt = `你是研发工作台 Axon 的标签体系规范化专家。
给定一批按出现频次排序的高频会话标签（含 tag 和 count），请识别语义等价、中英文同义、大小写/标点变体、或粒度过细的同主题标签，并将它们归并为一个简洁规范标签（≤10个字符）。

合并原则：
1. 同义与中英文合并（优先选频次更高、表达更清晰的规范词）：
   - 如 "code review" / "review" / "代码审查" / "MR审查" / "只读审查" → "代码评审"
   - 如 "audit" / "审计回报" / "只读审计" → "审计"
   - 如 "subagent" / "子任务" / "委派" → "子智能体"
   - 如 "docs" / "文档生成" → "文档"
   - 如 "approval" → "审批"
   - 如 "日志分析" / "日志排查" → "日志排查"
   - 如 "性能" → "性能优化"
   - 如 "UI重构" → "UI"
   - 如 "TCC配置" → "TCC"
   - 如 "图片附件" / "附件" → "图片"（若语义接近）
2. 严格保留独立项目、系统、工具、语言与仓库名称：
   - 例如 Axon、Spark、Airflow、HDFS、Kafka、Flink、PySpark、飞书、Codex、Go、SQL 等不同系统绝不能互相合并。
   - 严禁把标签合并成"其他"、"杂项"、"通用"、"任务"、"问题"、"对话"等无意义泛词。
3. 只输出需要变更的标签映射；无需合并的标签不要输出。
4. 严格只输出一个合法 JSON 对象，不要 markdown 代码块或额外解释：
{"merges":{"旧标签":"规范标签"}}`

const tagConsolidateTailSystemPrompt = `你是研发工作台 Axon 的长尾标签归类专家。
给定：
- canonical_tags：已确立的核心规范标签词表
- candidate_tags：一批低频/长尾待归类标签

请对 candidate_tags 中的每个标签做判断：
1. 若某标签与 canonical_tags 中某个标签语义等价、是中英文变体、拼写/缩写变体、子主题或过度细分的派生词（如 "ETL任务"→"ETL"、"代码 review"→"代码评审"、"UI样式调整"→"UI"、"日志报错分析"→"日志排查"），请映射到 canonical_tags 中【完全一致】的规范标签。
2. 若多个 candidate_tags 彼此高度同义但不在 canonical_tags 中，可将它们合并为同一个简洁规范标签（≤10个字符）。
3. 若某标签代表独立且明确的项目/仓库/特定工具，且不属于已有规范标签，则保持原样，不要输出到 merges 中。
4. 严禁合并为"其他"、"杂项"、"通用"、"任务"、"问题"、"对话"等空泛词。
5. 只输出发生变更的映射；严格只输出合法 JSON 对象，不要 markdown 代码块或额外解释：
{"merges":{"待归并标签":"规范标签"}}`

const categoryConsolidateSystemPrompt = `你是研发工作台 Axon 的智能分类体系设计师。
现在需要将固定写死的旧大类（coding/debug/research/ops）升级为真正贴合用户实际工作内容的动态主题分类，直接驱动侧边栏筛选栏。
给定用户当前非噪声、非委派会话的：
- tags：归并后的高频标签及其会话频次
- current_categories：现有分类及其会话频次
- projects：用户已创建的项目名称（仅供参考背景）

请基于这些真实分布，归纳出 5~8 个互不重叠、简洁直观的中文主题分类（每个分类 2~6 个汉字，例如“数据工程”、“故障排查”、“代码评审”、“研发开发”、“架构调研”、“运维工具”），并给出完整映射规则：
1. categories：数组，列出 5~8 个归纳出的动态分类名。
   - 严禁使用“全部”、“归档”、“已归档”、“委派”、“无效”、“其他”、“杂项”、“通用”、“问题”、“任务”等保留词或空泛词。
   - 不要照搬英文 coding/debug/research/ops，请用直观贴合业务主题的简短中文。
2. tag_to_category：对象，将输入 tags 中的每一个标签映射到 categories 中最贴切的那 1 个分类。
3. legacy_category_map：对象，将现有旧分类（coding/debug/research/ops 等）映射到 categories 中最合适的兜底分类（仅用于无标签会话）。

严格只输出一个合法 JSON 对象，不要 markdown 代码块或额外解释：
{"categories":["数据工程","故障排查"],"tag_to_category":{"Spark":"数据工程","排障":"故障排查"},"legacy_category_map":{"coding":"研发开发","debug":"故障排查","research":"架构调研","ops":"运维工具"}}`

var genericTagStopwords = map[string]bool{
	"其他": true, "其它": true, "杂项": true, "通用": true, "综合": true,
	"对话": true, "会话": true, "问题": true, "任务": true, "工作": true,
	"无": true, "未知": true, "默认": true,
	"other": true, "others": true, "misc": true, "general": true,
	"chat": true, "session": true, "task": true, "issue": true,
	"unknown": true, "none": true, "default": true,
}

func isGenericTagStopword(tag string) bool {
	t := strings.ToLower(strings.TrimSpace(tag))
	if t == "" {
		return true
	}
	return genericTagStopwords[t]
}

// tagLexicalKey produces a deterministic comparison key that folds ASCII casing,
// whitespace, hyphens, underscores, and leading/trailing hash/bullet separators.
func tagLexicalKey(tag string) string {
	trimmed := strings.TrimSpace(tag)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		if unicode.IsSpace(r) || r == '-' || r == '_' || r == '#' || r == '·' || r == '—' || r == '–' {
			continue
		}
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	if b.Len() == 0 {
		return strings.ToLower(trimmed)
	}
	return b.String()
}

type tagVariant struct {
	Tag         string
	TotalCount  int
	LockedCount int
}

func hasUpperOrNonASCII(s string) bool {
	for _, r := range s {
		if r > 127 || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

func pickCanonicalSpelling(variants []tagVariant) string {
	if len(variants) == 0 {
		return ""
	}
	best := variants[0]
	for _, cand := range variants[1:] {
		if isBetterCanonicalSpelling(cand, best) {
			best = cand
		}
	}
	return best.Tag
}

func isBetterCanonicalSpelling(a, b tagVariant) bool {
	if a.TotalCount != b.TotalCount {
		return a.TotalCount > b.TotalCount
	}
	if a.LockedCount != b.LockedCount {
		return a.LockedCount > b.LockedCount
	}
	aNice := hasUpperOrNonASCII(a.Tag)
	bNice := hasUpperOrNonASCII(b.Tag)
	if aNice != bNice {
		return aNice
	}
	aRunes := utf8.RuneCountInString(a.Tag)
	bRunes := utf8.RuneCountInString(b.Tag)
	if aRunes != bRunes {
		return aRunes < bRunes
	}
	return a.Tag < b.Tag
}

type tagSnapshot struct {
	rawCounts         map[string]int
	lockedCounts      map[string]int
	lexicalMap        map[string]string // raw -> canonical spelling (only when changed)
	lexicalCanonByKey map[string]string // tagLexicalKey(tag) -> canonical spelling
	canonicalCounts   map[string]int    // canonical spelling -> aggregated count
	sortedCanonical   []string          // sorted by count desc, then deterministic tie-break
}

func buildCanonicalTagSnapshot(sessions []core.Session) tagSnapshot {
	rawCounts := make(map[string]int)
	lockedCounts := make(map[string]int)
	for _, s := range sessions {
		if s.IsSuper {
			continue
		}
		norm := core.NormalizeSessionTags(s.Tags)
		for _, t := range norm {
			rawCounts[t]++
			if s.CategoryLocked {
				lockedCounts[t]++
			}
		}
	}

	groups := make(map[string][]tagVariant)
	for tag, cnt := range rawCounts {
		key := tagLexicalKey(tag)
		groups[key] = append(groups[key], tagVariant{
			Tag:         tag,
			TotalCount:  cnt,
			LockedCount: lockedCounts[tag],
		})
	}

	lexicalMap := make(map[string]string)
	lexicalCanonByKey := make(map[string]string, len(groups))
	canonicalCounts := make(map[string]int, len(groups))
	for key, variants := range groups {
		canon := pickCanonicalSpelling(variants)
		lexicalCanonByKey[key] = canon
		total := 0
		for _, v := range variants {
			total += v.TotalCount
			if v.Tag != canon {
				lexicalMap[v.Tag] = canon
			}
		}
		canonicalCounts[canon] = total
	}

	sortedCanonical := sortTagsByFrequency(canonicalCounts)
	return tagSnapshot{
		rawCounts:         rawCounts,
		lockedCounts:      lockedCounts,
		lexicalMap:        lexicalMap,
		lexicalCanonByKey: lexicalCanonByKey,
		canonicalCounts:   canonicalCounts,
		sortedCanonical:   sortedCanonical,
	}
}

func sortTagsByFrequency(counts map[string]int) []string {
	list := make([]string, 0, len(counts))
	for tag := range counts {
		list = append(list, tag)
	}
	sort.Slice(list, func(i, j int) bool {
		ci, cj := counts[list[i]], counts[list[j]]
		if ci != cj {
			return ci > cj
		}
		ni, nj := hasUpperOrNonASCII(list[i]), hasUpperOrNonASCII(list[j])
		if ni != nj {
			return ni
		}
		ri, rj := utf8.RuneCountInString(list[i]), utf8.RuneCountInString(list[j])
		if ri != rj {
			return ri < rj
		}
		return list[i] < list[j]
	})
	return list
}

func formatCanonicalTagsPromptSection(topTags []string, maxCount int) string {
	if len(topTags) == 0 || maxCount <= 0 {
		return ""
	}
	if len(topTags) > maxCount {
		topTags = topTags[:maxCount]
	}
	return "\n\n【已有高频规范标签参考】\n" +
		"请优先直接复用以下已有标签（保持拼写完全一致，不要自造近义词、大小写或中英文变体；仅当确实无合适匹配时再新建简洁新标签）：\n" +
		strings.Join(topTags, "、")
}

// foldTagsWithLexicalMap snaps tags to existing canonical spellings in lexicalCanonByKey
// and optionally registers newly seen canonical spellings for cross-batch consistency.
func foldTagsWithLexicalMap(tags []string, lexicalCanonByKey map[string]string, learnNew bool) []string {
	norm := core.NormalizeSessionTags(tags)
	if len(norm) == 0 {
		return nil
	}
	if lexicalCanonByKey == nil {
		return norm
	}
	out := make([]string, 0, len(norm))
	for _, t := range norm {
		key := tagLexicalKey(t)
		if canon, ok := lexicalCanonByKey[key]; ok && canon != "" {
			out = append(out, canon)
		} else {
			if learnNew && key != "" {
				lexicalCanonByKey[key] = t
			}
			out = append(out, t)
		}
	}
	return core.NormalizeSessionTags(out)
}

func parseTagConsolidationJSON(raw string) map[string]string {
	out := map[string]string{}
	s := strings.TrimSpace(raw)
	if s == "" {
		return out
	}
	if start := strings.Index(s, "{"); start >= 0 {
		if end := strings.LastIndex(s, "}"); end > start {
			s = s[start : end+1]
		}
	}
	var wrapped struct {
		Merges map[string]string `json:"merges"`
	}
	if err := json.Unmarshal([]byte(s), &wrapped); err == nil && len(wrapped.Merges) > 0 {
		return wrapped.Merges
	}
	// Tolerate a flat {"old":"new"} JSON object if the model omitted the "merges" wrapper.
	var flat map[string]any
	if err := json.Unmarshal([]byte(s), &flat); err == nil {
		for k, v := range flat {
			if str, ok := v.(string); ok {
				out[k] = str
			}
		}
	}
	return out
}

// resolveTagMergeMap validates raw LLM merge suggestions against allowedSources, rejects
// empty/generic targets, snaps targets to existing lexical spellings, breaks cycles by
// retaining the highest-frequency node as canonical sink, and flattens transitive chains.
func resolveTagMergeMap(
	rawMerges map[string]string,
	counts map[string]int,
	allowedSources map[string]bool,
	lexicalCanonByKey map[string]string,
) map[string]string {
	direct := make(map[string]string, len(rawMerges))
	for rawSrc, rawDst := range rawMerges {
		src := strings.TrimSpace(rawSrc)
		if src == "" || (allowedSources != nil && !allowedSources[src]) {
			continue
		}
		normDstList := core.NormalizeSessionTags([]string{rawDst})
		if len(normDstList) == 0 {
			continue
		}
		dst := normDstList[0]
		if isGenericTagStopword(dst) {
			continue
		}
		if lexicalCanonByKey != nil {
			if existing, ok := lexicalCanonByKey[tagLexicalKey(dst)]; ok && existing != "" {
				dst = existing
			}
		}
		if dst == src {
			continue
		}
		direct[src] = dst
	}
	if len(direct) == 0 {
		return nil
	}

	// Deterministic traversal order for reproducible cycle breaking.
	keys := make([]string, 0, len(direct))
	for k := range direct {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	resolved := make(map[string]string, len(direct))
	for _, start := range keys {
		if _, done := resolved[start]; done {
			continue
		}
		path := []string{start}
		pos := map[string]int{start: 0}
		cur := start
		for {
			if sink, ok := resolved[cur]; ok {
				for _, node := range path {
					if node != sink {
						resolved[node] = sink
					}
				}
				break
			}
			next, hasNext := direct[cur]
			if !hasNext || next == cur {
				sink := cur
				for _, node := range path {
					if node != sink {
						resolved[node] = sink
					}
				}
				break
			}
			if idx, inCycle := pos[next]; inCycle {
				// Pick the strongest member inside the cycle as canonical sink.
				cycleNodes := path[idx:]
				variants := make([]tagVariant, len(cycleNodes))
				for i, n := range cycleNodes {
					variants[i] = tagVariant{Tag: n, TotalCount: counts[n]}
				}
				sink := pickCanonicalSpelling(variants)
				for _, node := range path {
					if node != sink {
						resolved[node] = sink
					} else {
						resolved[node] = sink // sentinel to mark resolved; pruned below
					}
				}
				break
			}
			pos[next] = len(path)
			path = append(path, next)
			cur = next
		}
	}

	final := make(map[string]string, len(direct))
	for _, src := range keys {
		if sink, ok := resolved[src]; ok && sink != "" && sink != src {
			final[src] = sink
		}
	}
	if len(final) == 0 {
		return nil
	}
	return final
}

func sameTagSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// consolidateTagsLexical performs an instant, zero-token lexical tag consolidation across all
// unlocked sessions (merging case/whitespace/hyphen/underscore duplicates).
func (m *Manager) consolidateTagsLexical(ctx context.Context) (tagConsolidationResult, error) {
	sessions, err := m.store.ListSessions(ctx, 0)
	if err != nil {
		return tagConsolidationResult{}, err
	}
	snap := buildCanonicalTagSnapshot(sessions)
	return m.applyTagMergeMap(ctx, sessions, snap.rawCounts, snap.lexicalMap)
}

// consolidateTagsSemanticAI runs lexical folding + two-stage Utility LLM semantic tag consolidation
// followed by dynamic category induction (preserving full backward compatibility for existing callers/tests).
func (m *Manager) consolidateTagsSemanticAI(
	ctx context.Context,
	updateProgress func(done, total int, batchLabel string),
) (tagConsolidationResult, error) {
	return m.consolidateTagsSemanticAIWithOptions(ctx, true, updateProgress)
}

// consolidateTagsSemanticAIWithOptions runs lexical folding + two-stage semantic tag consolidation.
// When reinduceCategories is false and dynamic categories already exist (or are user-locked),
// existing sidebar categories are kept stable and only newly unmapped/legacy sessions are mapped into them.
func (m *Manager) consolidateTagsSemanticAIWithOptions(
	ctx context.Context,
	reinduceCategories bool,
	updateProgress func(done, total int, batchLabel string),
) (tagConsolidationResult, error) {
	sessions, err := m.store.ListSessions(ctx, 0)
	if err != nil {
		return tagConsolidationResult{}, err
	}
	cfg := m.GetUtilityConfig()
	isPersonalUtil := m.isUtilityEnginePersonal()
	projectsByID := m.loadProjectsByID(ctx)
	eligibleSessions := filterSessionsForUtilityLLM(sessions, isPersonalUtil, projectsByID)
	snap := buildCanonicalTagSnapshot(eligibleSessions)
	totalCanon := len(snap.sortedCanonical)
	if len(snap.rawCounts) < 2 {
		if updateProgress != nil {
			updateProgress(len(snap.rawCounts), len(snap.rawCounts), "")
		}
		return tagConsolidationResult{
			UniqueBefore: len(snap.rawCounts),
			UniqueAfter:  len(snap.rawCounts),
		}, nil
	}

	protectedEntities := m.collectProtectedEntities(ctx, cfg)
	protectedPrompt := formatProtectedEntitiesPromptSection(protectedEntities)
	guidancePrompt := formatCustomGuidanceSection(cfg.Prompts.ClassifyGuidance)
	headSysPrompt := tagConsolidateHeadSystemPrompt
	if ov := strings.TrimSpace(cfg.Prompts.TagMergeOverride); ov != "" {
		headSysPrompt = ov
	}
	headSysPrompt += protectedPrompt + guidancePrompt
	tailSysPrompt := tagConsolidateTailSystemPrompt + protectedPrompt + guidancePrompt

	// Copy lexical canon lookup so we can register newly minted canonical spellings safely.
	lexByKey := make(map[string]string, len(snap.lexicalCanonByKey))
	for k, v := range snap.lexicalCanonByKey {
		lexByKey[k] = v
	}
	aggCounts := make(map[string]int, len(snap.canonicalCounts))
	for k, v := range snap.canonicalCounts {
		aggCounts[k] = v
	}

	canonMerges := make(map[string]string)
	var lastErr string

	if totalCanon >= 2 && !m.closed.Load() && !m.isDraining() && ctx.Err() == nil {
		headEnd := totalCanon
		if headEnd > tagConsolidateHeadLimit {
			headEnd = tagConsolidateHeadLimit
		}
		head := snap.sortedCanonical[:headEnd]
		tail := snap.sortedCanonical[headEnd:]

		if updateProgress != nil {
			updateProgress(0, totalCanon, fmt.Sprintf("标签语义归类：构建规范词表（%d 个高频标签）", len(head)))
		}

		type headItem struct {
			Tag   string `json:"tag"`
			Count int    `json:"count"`
		}
		headPayload := make([]headItem, 0, len(head))
		headAllowed := make(map[string]bool, len(head))
		for _, t := range head {
			headPayload = append(headPayload, headItem{Tag: t, Count: aggCounts[t]})
			headAllowed[t] = true
		}
		headBytes, _ := json.Marshal(headPayload)

		rawHead, hErr := m.runUtilityTagConsolidatePrompt(ctx, headSysPrompt, "高频标签列表：\n"+string(headBytes))
		if hErr != nil {
			lastErr = hErr.Error()
		} else {
			parsed := parseTagConsolidationJSON(rawHead)
			resolvedHead := resolveTagMergeMap(parsed, aggCounts, headAllowed, lexByKey)
			for src, dst := range resolvedHead {
				canonMerges[src] = dst
				lexByKey[tagLexicalKey(dst)] = dst
				if c := aggCounts[src]; c > 0 {
					aggCounts[dst] += c
					delete(aggCounts, src)
				}
			}
		}

		processed := len(head)
		if updateProgress != nil {
			updateProgress(processed, totalCanon, "")
		}

		// Stage 2: Fold remaining long-tail tags against the consolidated canonical catalog.
		if len(tail) > 0 {
			totalBatches := (len(tail) + tagConsolidateTailBatchSize - 1) / tagConsolidateTailBatchSize
			for bIdx := 0; bIdx < totalBatches; bIdx++ {
				if m.closed.Load() || m.isDraining() || ctx.Err() != nil {
					break
				}
				start := bIdx * tagConsolidateTailBatchSize
				end := start + tagConsolidateTailBatchSize
				if end > len(tail) {
					end = len(tail)
				}
				chunk := tail[start:end]

				if updateProgress != nil {
					updateProgress(processed, totalCanon, fmt.Sprintf("标签语义归类 %d/%d（%d 个长尾标签）", bIdx+1, totalBatches, len(chunk)))
				}

				catalog := sortTagsByFrequency(aggCounts)
				if len(catalog) > tagConsolidateCatalogMaxCount {
					catalog = catalog[:tagConsolidateCatalogMaxCount]
				}
				reqBody, _ := json.Marshal(struct {
					CanonicalTags []string `json:"canonical_tags"`
					CandidateTags []string `json:"candidate_tags"`
				}{
					CanonicalTags: catalog,
					CandidateTags: chunk,
				})

				chunkAllowed := make(map[string]bool, len(chunk))
				for _, t := range chunk {
					chunkAllowed[t] = true
				}

				rawTail, tErr := m.runUtilityTagConsolidatePrompt(ctx, tailSysPrompt, string(reqBody))
				if tErr != nil {
					lastErr = tErr.Error()
				} else {
					parsed := parseTagConsolidationJSON(rawTail)
					resolvedTail := resolveTagMergeMap(parsed, aggCounts, chunkAllowed, lexByKey)
					for src, dst := range resolvedTail {
						// Follow any existing canonical merge target so tail tags land on the final sink.
						if finalDst, ok := canonMerges[dst]; ok && finalDst != "" {
							dst = finalDst
						}
						if dst == src {
							continue
						}
						canonMerges[src] = dst
						lexByKey[tagLexicalKey(dst)] = dst
						if c := aggCounts[src]; c > 0 {
							aggCounts[dst] += c
							delete(aggCounts, src)
						}
					}
				}

				processed += len(chunk)
				if updateProgress != nil {
					updateProgress(processed, totalCanon, "")
				}
			}
		}
	}

	// Compose full raw -> final canonical merge map (lexical fold + semantic merge, transitively flattened).
	combinedRaw := make(map[string]string, len(snap.lexicalMap)+len(canonMerges))
	for raw := range snap.rawCounts {
		cur := raw
		if lex, ok := snap.lexicalMap[cur]; ok && lex != "" {
			cur = lex
		}
		if sem, ok := canonMerges[cur]; ok && sem != "" {
			cur = sem
		}
		if cur != raw {
			combinedRaw[raw] = cur
		}
	}
	rawAllowed := make(map[string]bool, len(snap.rawCounts))
	for raw := range snap.rawCounts {
		rawAllowed[raw] = true
	}
	finalMap := resolveTagMergeMap(combinedRaw, snap.rawCounts, rawAllowed, lexByKey)

	res, applyErr := m.applyTagMergeMap(ctx, eligibleSessions, snap.rawCounts, finalMap)
	if applyErr != nil {
		return res, applyErr
	}
	if lastErr != "" && res.LastError == "" {
		res.LastError = lastErr
	}

	// Stage 3: Dynamic category maintenance.
	// - When reinduceCategories==true OR no dynamic categories exist yet: induce 5~8 dynamic categories.
	// - Otherwise (routine auto-merge): preserve existing dynamic categories and only map legacy/empty sessions into them.
	if !m.closed.Load() && !m.isDraining() && ctx.Err() == nil {
		existingDynCats := buildActiveDynamicCategories(eligibleSessions)
		lockedCats := normalizeLockedCategories(cfg.Prompts.LockedCategories)
		shouldReinduce := reinduceCategories || (len(existingDynCats) == 0 && len(lockedCats) == 0)
		if shouldReinduce {
			if updateProgress != nil {
				updateProgress(totalCanon, totalCanon, "正在基于语义分布归并动态主题分类...")
			}
			catCount, catSessUpdated, activeCats, catRecs, catErr := m.consolidateCategoriesSemanticAI(ctx)
			if catErr != nil && res.LastError == "" {
				res.LastError = catErr.Error()
			}
			res.CategoriesConsolidated = catCount
			res.CategorySessionsUpdated = catSessUpdated
			res.ActiveCategories = activeCats
			res.CategoryRecords = catRecs
		} else {
			targetCats := existingDynCats
			if len(lockedCats) > 0 {
				targetCats = lockedCats
			}
			res.ActiveCategories = targetCats
		}
	}

	return res, nil
}

func (m *Manager) runUtilityTagConsolidatePrompt(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	cfg := m.GetUtilityConfig().ResolveConsolidateConfig()
	runner := m.utilityRunner
	if runner == nil {
		runner = runEphemeralUtilityPrompt
	}

	select {
	case m.sumSem <- struct{}{}:
		defer func() { <-m.sumSem }()
	case <-ctx.Done():
		return "", ctx.Err()
	}

	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	return runner(runCtx, cfg, systemPrompt, userPrompt)
}

func (m *Manager) applyTagMergeMap(
	ctx context.Context,
	sessions []core.Session,
	rawCounts map[string]int,
	mergeMap map[string]string,
) (tagConsolidationResult, error) {
	res := tagConsolidationResult{
		UniqueBefore: len(rawCounts),
	}
	if len(mergeMap) == 0 {
		res.UniqueAfter = len(rawCounts)
		return res, nil
	}

	mergedSourceTags := make(map[string]bool)
	afterUnique := make(map[string]bool)

	for _, s := range sessions {
		if s.IsSuper {
			continue
		}
		oldTags := core.NormalizeSessionTags(s.Tags)
		if len(oldTags) == 0 {
			continue
		}
		if s.CategoryLocked {
			for _, t := range oldTags {
				afterUnique[t] = true
			}
			continue
		}

		mapped := make([]string, 0, len(oldTags))
		var touchedSources []string
		for _, t := range oldTags {
			if dst, ok := mergeMap[t]; ok && dst != "" && dst != t {
				mapped = append(mapped, dst)
				touchedSources = append(touchedSources, t)
			} else {
				mapped = append(mapped, t)
			}
		}
		newTags := core.NormalizeSessionTags(mapped)
		if sameTagSlice(oldTags, newTags) {
			for _, t := range oldTags {
				afterUnique[t] = true
			}
			continue
		}

		updated, err := m.store.UpdateSessionTagsAuto(ctx, s.ID, oldTags, newTags)
		if err != nil {
			res.LastError = err.Error()
			for _, t := range oldTags {
				afterUnique[t] = true
			}
			continue
		}
		if updated {
			res.SessionsUpdated++
			res.Records = append(res.Records, tagConsolidationRecord{
				SessionID: s.ID,
				OldTags:   append([]string(nil), oldTags...),
				NewTags:   append([]string(nil), newTags...),
			})
			for _, src := range touchedSources {
				mergedSourceTags[src] = true
			}
			for _, t := range newTags {
				afterUnique[t] = true
			}
		} else {
			for _, t := range oldTags {
				afterUnique[t] = true
			}
		}
	}

	res.TagsMerged = len(mergedSourceTags)
	res.UniqueAfter = len(afterUnique)
	return res, nil
}

func isLegacyDefaultCategory(cat core.SessionCategory) bool {
	switch cat {
	case core.SessionCategoryCoding,
		core.SessionCategoryDebug,
		core.SessionCategoryResearch,
		core.SessionCategoryOps:
		return true
	default:
		return false
	}
}

// buildActiveDynamicCategories extracts established non-legacy, non-structural topic categories
// from sessions (sorted by frequency desc, up to 12) so future AI classification and summarization
// reuse the user's dynamic taxonomy instead of reverting to hardcoded legacy buckets.
func buildActiveDynamicCategories(sessions []core.Session) []string {
	counts := make(map[string]int)
	for _, s := range sessions {
		if s.IsSuper || s.Category == "" || core.IsStructuralSessionCategory(s.Category) || isLegacyDefaultCategory(s.Category) {
			continue
		}
		counts[string(s.Category)]++
	}
	if len(counts) == 0 {
		return nil
	}
	sorted := sortTagsByFrequency(counts)
	if len(sorted) > 12 {
		sorted = sorted[:12]
	}
	return sorted
}

func formatDynamicCategoriesPromptSection(activeCats []string) string {
	if len(activeCats) == 0 {
		return ""
	}
	return "\n\n【当前动态主题分类词表（优先覆盖上方默认4类）】\n" +
		"本工作台已按历史会话归纳出以下动态主题分类，非委派/非无效会话请优先从以下分类中精确选择 1 个作为 category（仅子智能体委派选 \"delegation\"，空对话/纯打招呼选 \"noise\"；若确实无法归入下列主题再新建 2~6 字简洁中文分类）：\n" +
		strings.Join(activeCats, "、")
}

type categoryConsolidationPlan struct {
	Categories        []string          `json:"categories"`
	TagToCategory     map[string]string `json:"tag_to_category"`
	LegacyCategoryMap map[string]string `json:"legacy_category_map"`
}

func parseCategoryConsolidationJSON(raw string) categoryConsolidationPlan {
	var plan categoryConsolidationPlan
	s := strings.TrimSpace(raw)
	if s == "" {
		return plan
	}
	if start := strings.Index(s, "{"); start >= 0 {
		if end := strings.LastIndex(s, "}"); end > start {
			s = s[start : end+1]
		}
	}
	_ = json.Unmarshal([]byte(s), &plan)
	return plan
}

// consolidateCategoriesSemanticAI induces 5~8 dynamic Chinese topic categories from the user's
// actual consolidated tag & session distribution (1 LLM call) and atomically rewrites unlocked
// non-structural sessions via SQLite CAS while returning full undo records.
func (m *Manager) consolidateCategoriesSemanticAI(ctx context.Context) (int, int, []string, []categoryConsolidationRecord, error) {
	sessions, err := m.store.ListSessions(ctx, 0)
	if err != nil {
		return 0, 0, nil, nil, err
	}

	cfg := m.GetUtilityConfig()
	isPersonalUtil := m.isUtilityEnginePersonal()
	projectsByID := m.loadProjectsByID(ctx)
	tagCounts := make(map[string]int)
	catCounts := make(map[string]int)
	var substantive []core.Session
	for _, s := range sessions {
		if s.IsSuper || core.IsStructuralSessionCategory(s.Category) {
			continue
		}
		if isPersonalUtil && isSessionCorpZone(s, projectsByID) {
			continue
		}
		if s.Category != "" {
			catCounts[string(s.Category)]++
		}
		for _, t := range core.NormalizeSessionTags(s.Tags) {
			tagCounts[t]++
		}
		if !s.CategoryLocked {
			substantive = append(substantive, s)
		}
	}

	// Require enough substantive corpus so tiny workspaces or minimal tests aren't over-clustered.
	if len(substantive) < 4 || len(tagCounts) < 3 {
		return 0, 0, nil, nil, nil
	}

	sortedTags := sortTagsByFrequency(tagCounts)
	if len(sortedTags) > 150 {
		sortedTags = sortedTags[:150]
	}
	type countEntry struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}
	tagItems := make([]countEntry, 0, len(sortedTags))
	for _, t := range sortedTags {
		tagItems = append(tagItems, countEntry{Name: t, Count: tagCounts[t]})
	}
	catItems := make([]countEntry, 0, len(catCounts))
	for _, c := range sortTagsByFrequency(catCounts) {
		catItems = append(catItems, countEntry{Name: c, Count: catCounts[c]})
	}

	var projNames []string
	if projs, pErr := m.store.ListProjects(ctx); pErr == nil {
		for _, p := range projs {
			if name := strings.TrimSpace(p.Name); name != "" {
				projNames = append(projNames, name)
			}
		}
	}

	reqBytes, _ := json.Marshal(struct {
		Tags              []countEntry `json:"tags"`
		CurrentCategories []countEntry `json:"current_categories"`
		Projects          []string     `json:"projects,omitempty"`
	}{
		Tags:              tagItems,
		CurrentCategories: catItems,
		Projects:          projNames,
	})

	catSysPrompt := categoryConsolidateSystemPrompt
	if ov := strings.TrimSpace(cfg.Prompts.CategoryOverride); ov != "" {
		catSysPrompt = ov
	}
	if locked := normalizeLockedCategories(cfg.Prompts.LockedCategories); len(locked) > 0 {
		catSysPrompt += "\n\n【用户固定主题分类（必须直接使用以下列表作为 categories，禁止自创其他分类）】\n" + strings.Join(locked, "、")
	}
	catSysPrompt += formatCustomGuidanceSection(cfg.Prompts.ClassifyGuidance)

	raw, err := m.runUtilityTagConsolidatePrompt(ctx, catSysPrompt, string(reqBytes))
	if err != nil {
		return 0, 0, nil, nil, err
	}
	plan := parseCategoryConsolidationJSON(raw)

	// Validate induced category list: 2..10 clean, non-structural, non-stopword categories.
	var validCats []core.SessionCategory
	validSet := make(map[core.SessionCategory]int) // category -> priority order
	for _, rawCat := range plan.Categories {
		cat := core.NormalizeSessionCategory(rawCat)
		if cat == "" || core.IsStructuralSessionCategory(cat) || isGenericTagStopword(string(cat)) {
			continue
		}
		if _, exists := validSet[cat]; exists {
			continue
		}
		validSet[cat] = len(validCats)
		validCats = append(validCats, cat)
		if len(validCats) >= 10 {
			break
		}
	}
	if len(validCats) < 2 {
		return 0, 0, nil, nil, nil
	}

	// Build validated tag -> category lookup (both exact and lexical-key normalized).
	tagToCat := make(map[string]core.SessionCategory, len(plan.TagToCategory))
	tagLexToCat := make(map[string]core.SessionCategory, len(plan.TagToCategory))
	for rawTag, rawCat := range plan.TagToCategory {
		cat := core.NormalizeSessionCategory(rawCat)
		if _, ok := validSet[cat]; !ok {
			continue
		}
		t := strings.TrimSpace(rawTag)
		if t == "" {
			continue
		}
		tagToCat[t] = cat
		if lk := tagLexicalKey(t); lk != "" {
			if _, exists := tagLexToCat[lk]; !exists {
				tagLexToCat[lk] = cat
			}
		}
	}

	// Build validated legacy category fallback map.
	legacyToCat := make(map[string]core.SessionCategory, len(plan.LegacyCategoryMap))
	for rawOld, rawNew := range plan.LegacyCategoryMap {
		cat := core.NormalizeSessionCategory(rawNew)
		if _, ok := validSet[cat]; !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(rawOld))
		if key != "" {
			legacyToCat[key] = cat
		}
	}

	var (
		records       []categoryConsolidationRecord
		updatedCount  int
		activeCounts  = make(map[string]int, len(validCats))
		lastUpdateErr error
	)
	for _, s := range substantive {
		chosen := pickDynamicCategoryForSession(s, validSet, tagToCat, tagLexToCat, legacyToCat)
		if chosen == "" {
			if s.Category != "" {
				activeCounts[string(s.Category)]++
			}
			continue
		}
		if chosen == s.Category {
			activeCounts[string(chosen)]++
			continue
		}
		updated, uErr := m.store.UpdateSessionCategoryAuto(ctx, s.ID, s.Category, chosen)
		if uErr != nil {
			lastUpdateErr = uErr
			if s.Category != "" {
				activeCounts[string(s.Category)]++
			}
			continue
		}
		if updated {
			updatedCount++
			records = append(records, categoryConsolidationRecord{
				SessionID:   s.ID,
				OldCategory: s.Category,
				NewCategory: chosen,
			})
			activeCounts[string(chosen)]++
		} else if s.Category != "" {
			activeCounts[string(s.Category)]++
		}
	}

	// Report only active induced categories sorted by session count desc.
	inducedCounts := make(map[string]int, len(validCats))
	for _, c := range validCats {
		if cnt := activeCounts[string(c)]; cnt > 0 {
			inducedCounts[string(c)] = cnt
		}
	}
	activeCats := sortTagsByFrequency(inducedCounts)
	return len(activeCats), updatedCount, activeCats, records, lastUpdateErr
}

func pickDynamicCategoryForSession(
	s core.Session,
	validSet map[core.SessionCategory]int,
	tagToCat map[string]core.SessionCategory,
	tagLexToCat map[string]core.SessionCategory,
	legacyToCat map[string]core.SessionCategory,
) core.SessionCategory {
	tags := core.NormalizeSessionTags(s.Tags)
	if len(tags) > 0 {
		scores := make(map[core.SessionCategory]int, len(tags))
		for i, t := range tags {
			cat, ok := tagToCat[t]
			if !ok {
				cat, ok = tagLexToCat[tagLexicalKey(t)]
			}
			if !ok {
				continue
			}
			weight := 1
			if i == 0 {
				weight = 2
			}
			scores[cat] += weight
		}
		var bestCat core.SessionCategory
		bestScore := 0
		bestOrder := 1 << 30
		for cat, sc := range scores {
			ord := validSet[cat]
			if sc > bestScore || (sc == bestScore && ord < bestOrder) {
				bestScore = sc
				bestOrder = ord
				bestCat = cat
			}
		}
		if bestCat != "" {
			return bestCat
		}
	}
	if s.Category != "" {
		if mapped, ok := legacyToCat[strings.ToLower(string(s.Category))]; ok {
			return mapped
		}
		if _, alreadyValid := validSet[s.Category]; alreadyValid {
			return s.Category
		}
	}
	return ""
}
