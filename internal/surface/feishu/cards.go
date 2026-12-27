package feishu

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/surface"
)

type turnToolStep struct {
	CallID     string
	Category   string
	Title      string
	Summary    string
	Status     string // running | completed | error
	ExitCode   int
	DurationMs int64
}

type turnMediaImage struct {
	ImageKey string
	Title    string
	Path     string
}

const (
	// PublicTraceConclusionOnly shows only "⏳ 正在处理中..." while running in public groups,
	// and shows only the clean final reply on completion.
	PublicTraceConclusionOnly = "conclusion_only"
	// PublicTracePhaseOnly shows high-level sanitized phase labels (no tool args/paths/commands/SQL)
	// while running in public groups, and shows only the clean final reply on completion.
	PublicTracePhaseOnly = "phase_only"
)

func normalizePublicGroupTraceMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case PublicTracePhaseOnly:
		return PublicTracePhaseOnly
	default:
		return PublicTraceConclusionOnly
	}
}

type liveTurnState struct {
	SessionID         string
	SessionTitle      string
	WorkerName        string
	ModelName         string
	CardMsgID         string
	MirrorCardMsgID   string
	PublicMode        bool
	PublicTraceMode   string
	PublicBaseURL     string
	ChatID            string
	ReplyToMsgID      string
	InTopic           bool
	IsDM              bool
	HasRepo           bool
	StartedAt         time.Time
	FinishedAt        time.Time
	Status            string // running | completed | interrupted | error
	PhaseText         string
	Steps             []turnToolStep
	Images            []turnMediaImage
	AskQuestions      []askQuestionItem
	AskQuestionCallID string
	AnswerBuf         strings.Builder
	NoticeText        string
	AutoTarget        *autoReplyTarget
	SpawnedBatch      bool
	Notified          bool
	Dirty             bool
	LastPatchAt       time.Time
	LastActivityAt    time.Time
	TurnUsage         core.TokenUsage
}

// formatHumanDuration formats a duration with automatic unit scaling:
// < 60s -> s (e.g. "12.3s"), >= 60s -> min (e.g. "2min 15s"), >= 60min -> hour (e.g. "1hour 12min").
func formatHumanDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	// Avoid displaying "60.0s" due to 0.1s rounding near 60s.
	if d < 59950*time.Millisecond {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	totalSec := int64(d.Round(time.Second) / time.Second)
	if totalSec < 60 {
		totalSec = 60
	}
	if totalSec < 3600 {
		mins := totalSec / 60
		secs := totalSec % 60
		if secs == 0 {
			return fmt.Sprintf("%dmin", mins)
		}
		return fmt.Sprintf("%dmin %ds", mins, secs)
	}
	hrs := totalSec / 3600
	mins := (totalSec % 3600) / 60
	if mins == 0 {
		return fmt.Sprintf("%dhour", hrs)
	}
	return fmt.Sprintf("%dhour %dmin", hrs, mins)
}

func formatStepDurationMs(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return formatHumanDuration(time.Duration(ms) * time.Millisecond)
}

func formatTokensCompact(n int64) string {
	if n <= 0 {
		return "0"
	}
	f := float64(n)
	switch {
	case n >= 999_950_000:
		return fmt.Sprintf("%.2fB", f/1_000_000_000)
	case n >= 100_000_000:
		return fmt.Sprintf("%.1fM", f/1_000_000)
	case n >= 999_950:
		return fmt.Sprintf("%.2fM", f/1_000_000)
	case n >= 10_000:
		return fmt.Sprintf("%.1fK", f/1_000)
	case n >= 1_000:
		return fmt.Sprintf("%.2fK", f/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func formatCostUSD(v float64) string {
	if v <= 0 {
		return "$0.00"
	}
	switch {
	case v < 0.01:
		return fmt.Sprintf("$%.4f", v)
	case v < 10:
		return fmt.Sprintf("$%.3f", v)
	default:
		return fmt.Sprintf("$%.2f", v)
	}
}

func formatTurnUsageLine(u core.TokenUsage, elapsedStr string) string {
	if u.TotalTokens <= 0 {
		return ""
	}
	totalInput := u.UncachedInput + u.CacheRead + u.CacheWrite
	var detail []string
	if totalInput > 0 {
		detail = append(detail, "输入 "+formatTokensCompact(totalInput))
	}
	if u.CacheRead > 0 {
		detail = append(detail, "缓存命中 "+formatTokensCompact(u.CacheRead))
	}
	if u.Output > 0 {
		detail = append(detail, "输出 "+formatTokensCompact(u.Output))
	}
	tokenPart := formatTokensCompact(u.TotalTokens) + " tokens"
	if len(detail) > 0 {
		tokenPart += "（" + strings.Join(detail, " · ") + "）"
	}
	parts := []string{tokenPart}
	if u.CostUSD > 0 {
		parts = append(parts, "预估 "+formatCostUSD(u.CostUSD))
	}
	parts = append(parts, "耗时 "+elapsedStr)
	return "📊 本轮消耗：" + strings.Join(parts, " · ")
}

func engineLabel(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "codex":
		return "Codex"
	case "pi":
		return "Pi"
	case "agy":
		return "Antigravity"
	case "deepseek", "dsh":
		return "DeepSeek"
	case "claude":
		return "Claude"
	default:
		if name == "" {
			return "Agent"
		}
		return name
	}
}

func cardRoot(template, title, subtitle, tagText, tagColor string, elements []any) map[string]any {
	header := map[string]any{
		"title":    map[string]any{"tag": "plain_text", "content": title},
		"template": template,
	}
	if subtitle != "" {
		header["subtitle"] = map[string]any{"tag": "plain_text", "content": subtitle}
	}
	if tagText != "" {
		header["text_tag_list"] = []any{
			map[string]any{
				"tag":   "text_tag",
				"text":  map[string]any{"tag": "plain_text", "content": tagText},
				"color": tagColor,
			},
		}
	}
	return map[string]any{
		"schema": "2.0",
		"config": map[string]any{
			"update_multi":   true,
			"width_mode":     "default",
			"enable_forward": true,
		},
		"header": header,
		"body": map[string]any{
			"direction":        "vertical",
			"padding":          "12px 14px 16px 14px",
			"vertical_spacing": "10px",
			"elements":         elements,
		},
	}
}

func cardButton(label, btnType string, value map[string]any) map[string]any {
	return map[string]any{
		"tag":  "button",
		"text": map[string]any{"tag": "plain_text", "content": label},
		"type": btnType,
		"size": "small",
		"behaviors": []any{
			map[string]any{
				"type":  "callback",
				"value": value,
			},
		},
	}
}

func cardButtonRow(buttons ...map[string]any) map[string]any {
	cols := make([]any, 0, len(buttons))
	for _, btn := range buttons {
		cols = append(cols, map[string]any{
			"tag":            "column",
			"width":          "auto",
			"vertical_align": "center",
			"elements":       []any{btn},
		})
	}
	return map[string]any{
		"tag":                "column_set",
		"flex_mode":          "flow",
		"horizontal_spacing": "8px",
		"columns":            cols,
	}
}

// buildLiveTurnCard renders the real-time streaming answer card with collapsible Thinking & Tool Execution panel.
// When st.PublicMode is true (shared/public group threads), it delegates to buildPublicTurnCard which
// redacts all raw tool traces, paths, shell commands, SQL, and private control buttons.
func buildLiveTurnCard(st *liveTurnState) map[string]any {
	if st.PublicMode {
		return buildPublicTurnCard(st)
	}
	elapsed := time.Since(st.StartedAt)
	if !st.FinishedAt.IsZero() {
		elapsed = st.FinishedAt.Sub(st.StartedAt)
	}
	if elapsed < 0 {
		elapsed = 0
	}
	elapsedStr := formatHumanDuration(elapsed)

	template := "blue"
	tagText := "运行中"
	tagColor := "blue"
	switch st.Status {
	case "completed":
		template = "green"
		tagText = "已完成"
		tagColor = "green"
	case "interrupted":
		template = "orange"
		tagText = "已停止"
		tagColor = "orange"
	case "error":
		template = "red"
		tagText = "执行异常"
		tagColor = "red"
	}

	eng := engineLabel(st.WorkerName)
	if st.ModelName != "" {
		eng += " · " + st.ModelName
	}
	title := "Axon · " + eng
	subtitle := truncateStr(st.SessionTitle, 44)
	if subtitle == "" {
		subtitle = st.SessionID
	}
	subtitle += " · 耗时 " + elapsedStr

	elements := make([]any, 0, 5)

	// 1. Live thinking / tool execution collapsible panel
	if len(st.Steps) > 0 || st.Status == "running" {
		silentDur := time.Duration(0)
		if st.Status == "running" {
			lastAct := st.LastActivityAt
			if lastAct.IsZero() {
				lastAct = st.StartedAt
			}
			if !lastAct.IsZero() {
				if d := time.Since(lastAct); d > 0 {
					silentDur = d
				}
			}
		}
		panelTitle := fmt.Sprintf("🧠 思考与执行过程（%d 步 · %s）", len(st.Steps), elapsedStr)
		if st.Status == "running" {
			phase := st.PhaseText
			if phase == "" {
				phase = "正在思考中..."
			}
			if silentDur >= 20*time.Second {
				panelTitle = fmt.Sprintf("🔄 %s（%d 步 · %s · 后台运行中）", truncateStr(phase, 28), len(st.Steps), elapsedStr)
			} else {
				panelTitle = fmt.Sprintf("🔄 %s（%d 步 · %s）", truncateStr(phase, 36), len(st.Steps), elapsedStr)
			}
		}

		var lines []string
		maxSteps := 12
		if st.Status == "running" {
			maxSteps = 8
		}
		startIdx := 0
		if len(st.Steps) > maxSteps {
			startIdx = len(st.Steps) - maxSteps
			lines = append(lines, fmt.Sprintf("*(已折叠较早的 %d 个步骤)*", startIdx))
		}
		for i := startIdx; i < len(st.Steps); i++ {
			step := st.Steps[i]
			icon := stepCategoryIcon(step.Category)
			badge := "⏳"
			if step.Status == "completed" {
				if step.DurationMs > 0 {
					badge = fmt.Sprintf("✓ %s", formatStepDurationMs(step.DurationMs))
				} else {
					badge = "✓"
				}
			} else if step.Status == "error" {
				if step.ExitCode != 0 {
					badge = fmt.Sprintf("⚠ exit %d", step.ExitCode)
				} else {
					badge = "⚠ 异常"
				}
			}
			desc := step.Summary
			if desc == "" {
				desc = step.Title
			}
			lines = append(lines, fmt.Sprintf("%s **%s** `%s`  %s", icon, truncateStr(step.Title, 18), truncateStr(desc, 48), badge))
		}
		if len(lines) == 0 {
			lines = append(lines, "正在分析上下文与规划执行步骤...")
		}
		if st.Status == "running" && silentDur >= 20*time.Second {
			lines = append(lines, fmt.Sprintf("⏳ *后台任务持续执行中（已静默 %s，如正在运行构建/单测/子审查，请稍候；无需重复催促）*", formatHumanDuration(silentDur)))
		}

		elements = append(elements, map[string]any{
			"tag":              "collapsible_panel",
			"expanded":         st.Status == "running",
			"background_color": "grey-100",
			"border":           map[string]any{"color": "grey-300", "corner_radius": "8px"},
			"padding":          "8px 10px",
			"header": map[string]any{
				"title": map[string]any{"tag": "plain_text", "content": panelTitle},
				"icon": map[string]any{
					"tag":   "standard_icon",
					"token": "down-small-ccm_outlined",
					"size":  "14px 14px",
				},
				"icon_position":       "right",
				"icon_expanded_angle": -180,
			},
			"elements": []any{
				map[string]any{
					"tag":     "markdown",
					"content": strings.Join(lines, "\n"),
				},
			},
		})
	}

	// 2. Main streaming / final Markdown response (with GFM tables converted to native Card 2.0 table elements)
	answer := strings.TrimSpace(st.AnswerBuf.String())
	if answer == "" && st.Status == "completed" && len(st.AskQuestions) > 0 {
		answer = renderFeishuAskQuestionsMarkdown(st.AskQuestions)
	}
	if answer == "" {
		if st.Status == "running" {
			answer = "*正在思考并生成回复，请稍候...*"
		} else if st.NoticeText != "" {
			answer = st.NoticeText
		} else {
			answer = "*（本轮执行已结束，无文本输出）*"
		}
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": answer,
		})
	} else {
		answer = rewriteCardFileLinks(answer, st.PublicBaseURL, st.SessionID)
		answer = truncateStr(answer, 12000)
		elements = append(elements, markdownToCardElements(answer)...)
	}

	// 2b. Inline generated images uploaded to Feishu IM
	for _, img := range st.Images {
		if img.ImageKey == "" {
			continue
		}
		alt := img.Title
		if alt == "" {
			alt = "AI 生成图片"
		}
		elements = append(elements, map[string]any{
			"tag":        "img",
			"img_key":    img.ImageKey,
			"preview":    true,
			"scale_type": "fit_horizontal",
			"alt":        map[string]any{"tag": "plain_text", "content": truncateStr(alt, 40)},
		})
	}

	if st.NoticeText != "" && strings.TrimSpace(st.AnswerBuf.String()) != "" {
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": fmt.Sprintf("<font color='grey'>%s</font>", st.NoticeText),
		})
	}

	if !st.PublicMode && st.TurnUsage.TotalTokens > 0 {
		if usageLine := formatTurnUsageLine(st.TurnUsage, elapsedStr); usageLine != "" {
			elements = append(elements, map[string]any{
				"tag":     "markdown",
				"content": fmt.Sprintf("<font color='grey'>%s</font>", usageLine),
			})
		}
	}

	if !st.PublicMode {
		// 2c. Quick interactive reply buttons for structured `ask_question` prompts (completed turns only).
		if st.Status == "completed" && len(st.AskQuestions) > 0 {
			if qBtns, qHint := buildAskQuestionQuickButtons(st.SessionID, st.AskQuestions); len(qBtns) > 0 || qHint != "" {
				if len(qBtns) > 0 {
					elements = append(elements, cardButtonRow(qBtns...))
				}
				if qHint != "" {
					elements = append(elements, map[string]any{
						"tag":     "markdown",
						"content": fmt.Sprintf("<font color='grey'>%s</font>", qHint),
					})
				}
			}
		}

		elements = append(elements, map[string]any{"tag": "hr"})

		// 3. Slim, action-oriented controls (Topic mode eliminates repetitive session-switch clutter)
		if st.Status == "running" {
			if st.InTopic {
				elements = append(elements, cardButtonRow(
					cardButton("⏹ 停止", "danger", map[string]any{"action": "stop_turn", "session_id": st.SessionID}),
				))
			} else {
				elements = append(elements, cardButtonRow(
					cardButton("⏹ 停止", "danger", map[string]any{"action": "stop_turn", "session_id": st.SessionID}),
					cardButton("📋 切换会话", "default", map[string]any{"action": "open_sessions"}),
				))
			}
		} else {
			var btns []map[string]any
			btns = append(btns, cardButton("⚙️ 引擎/模型", "default", map[string]any{"action": "open_engine", "session_id": st.SessionID, "preserve_card": true}))
			if st.HasRepo {
				btns = append(btns, cardButton("📝 代码变更", "default", map[string]any{"action": "show_diff", "session_id": st.SessionID}))
			}
			if !st.InTopic {
				btns = append(btns, cardButton("📋 会话列表", "primary", map[string]any{"action": "open_sessions"}))
			}
			elements = append(elements, cardButtonRow(btns...))
		}
	}

	return cardRoot(template, title, subtitle, tagText, tagColor, elements)
}

// buildPublicLiveTurnCard renders a privacy-redacted, button-free mirror of liveTurnState suitable for
// replying directly inside shared/public group threads without exposing tool traces or private workspace controls.
func buildPublicLiveTurnCard(st *liveTurnState) map[string]any {
	pub := liveTurnState{
		PublicMode:      true,
		PublicTraceMode: st.PublicTraceMode,
		StartedAt:       st.StartedAt,
		FinishedAt:      st.FinishedAt,
		Status:          st.Status,
		PhaseText:       st.PhaseText,
		Steps:           st.Steps,
		Images:          st.Images,
	}
	pub.AnswerBuf.WriteString(st.AnswerBuf.String())
	return buildPublicTurnCard(&pub)
}

// buildPublicTurnCard renders a strictly redacted Card 2.0 for public/shared Feishu groups:
//   - NEVER includes raw tool call arguments, file paths, shell commands, SQL, session IDs, or private buttons.
//   - "conclusion_only" (default): while running shows only "⏳ 正在处理中...", on completion shows clean final reply.
//   - "phase_only": while running shows only high-level safe phase labels (e.g. "⏳ 正在分析与排查..."), on completion shows clean final reply.
func buildPublicTurnCard(st *liveTurnState) map[string]any {
	elapsed := time.Since(st.StartedAt)
	if !st.FinishedAt.IsZero() {
		elapsed = st.FinishedAt.Sub(st.StartedAt)
	}
	if elapsed < 0 {
		elapsed = 0
	}
	elapsedStr := formatHumanDuration(elapsed)

	template := "blue"
	tagText := "处理中"
	tagColor := "blue"
	subtitle := ""
	switch st.Status {
	case "completed":
		template = "green"
		tagText = "已完成"
		tagColor = "green"
		subtitle = "耗时 " + elapsedStr
	case "interrupted":
		template = "orange"
		tagText = "已停止"
		tagColor = "orange"
		subtitle = "耗时 " + elapsedStr
	case "error":
		template = "red"
		tagText = "执行异常"
		tagColor = "red"
		subtitle = "耗时 " + elapsedStr
	}

	elements := make([]any, 0, 4)
	traceMode := normalizePublicGroupTraceMode(st.PublicTraceMode)

	switch st.Status {
	case "running":
		statusLine := "⏳ 正在处理中..."
		if traceMode == PublicTracePhaseOnly {
			statusLine = publicSafePhaseLabel(st)
		}
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": statusLine,
		})

	case "interrupted":
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": "任务已中止",
		})

	case "error":
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": "处理未完成，请稍后重试",
		})

	default: // completed
		clean := strings.TrimSpace(rewriteCardFileLinks(st.AnswerBuf.String(), "", ""))
		if clean == "" {
			elements = append(elements, map[string]any{
				"tag":     "markdown",
				"content": "*（处理已完成）*",
			})
		} else {
			elements = append(elements, markdownToCardElements(truncateStr(clean, 12000))...)
		}
		for _, img := range st.Images {
			if img.ImageKey == "" {
				continue
			}
			elements = append(elements, map[string]any{
				"tag":        "img",
				"img_key":    img.ImageKey,
				"preview":    true,
				"scale_type": "fit_horizontal",
				"alt":        map[string]any{"tag": "plain_text", "content": "图片"},
			})
		}
	}

	return cardRoot(template, "Axon", subtitle, tagText, tagColor, elements)
}

// buildShareableConclusionCard renders a clean, strictly privacy-redacted, button-free Card 2.0
// conclusion card (`enable_forward: true`) posted at the end of a Workspace topic so it can be
// forwarded into shared groups or threads without leaking tool traces, file paths, or private buttons.
func buildShareableConclusionCard(st *liveTurnState, rawAnswer string) map[string]any {
	elapsed := time.Since(st.StartedAt)
	if !st.FinishedAt.IsZero() {
		elapsed = st.FinishedAt.Sub(st.StartedAt)
	}
	if elapsed < 0 {
		elapsed = 0
	}
	subtitle := ""
	if elapsed > 0 {
		subtitle = "耗时 " + formatHumanDuration(elapsed)
	}
	clean := strings.TrimSpace(rewriteCardFileLinks(rawAnswer, "", ""))
	elements := make([]any, 0, 6)
	if clean == "" {
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": "*（处理已完成）*",
		})
	} else {
		elements = append(elements, markdownToCardElements(truncateStr(clean, 12000))...)
	}
	for _, img := range st.Images {
		if img.ImageKey == "" {
			continue
		}
		elements = append(elements, map[string]any{
			"tag":        "img",
			"img_key":    img.ImageKey,
			"preview":    true,
			"scale_type": "fit_horizontal",
			"alt":        map[string]any{"tag": "plain_text", "content": "图片"},
		})
	}
	return cardRoot("indigo", "Axon · 结论卡片", subtitle, "纯净可转发", "green", elements)
}

// publicSafePhaseLabel maps live turn state to a curated, high-level Chinese phase label
// without ever interpolating tool names, commands, file paths, or SQL statements.
func publicSafePhaseLabel(st *liveTurnState) string {
	if st == nil {
		return "⏳ 正在分析与排查..."
	}
	if st.AnswerBuf.Len() > 0 || strings.Contains(st.PhaseText, "生成回复") {
		return "⏳ 正在整理并生成回复..."
	}
	if len(st.Steps) > 0 {
		last := st.Steps[len(st.Steps)-1]
		switch strings.ToLower(strings.TrimSpace(last.Category)) {
		case "search", "web_search":
			return "⏳ 正在检索相关资料..."
		case "read", "file_read":
			return "⏳ 正在查阅上下文资料..."
		case "edit", "write", "file_change":
			return "⏳ 正在整理输出内容..."
		default:
			return "⏳ 正在分析与排查..."
		}
	}
	if strings.Contains(st.PhaseText, "上下文") || strings.Contains(st.PhaseText, "话题") || strings.Contains(st.PhaseText, "拉取") {
		return "⏳ 正在读取上下文..."
	}
	return "⏳ 正在分析与排查..."
}

// buildSessionsCard builds the interactive Session Hub card with Project filter & 1-click resume.
// buildControlPanelCard renders the unified `/menu` / `/help` Feishu control panel card
// giving 1-tap access to sessions, tasks, engine switching, schedules, workspaces, and history.
func buildControlPanelCard(sessions []core.Session, activeSessionID string) map[string]any {
	runningCount := 0
	activeTitle := "未绑定（直接发消息将自动创建）"
	for _, s := range sessions {
		if s.Status == core.SessionRunning {
			runningCount++
		}
		if s.ID == activeSessionID && activeSessionID != "" {
			activeTitle = fmt.Sprintf("%s [%s]", truncateStr(s.Title, 26), engineLabel(s.ActiveWorker.AdapterName))
		}
	}
	subtitle := fmt.Sprintf("会话 %d · 运行中 %d · 当前：%s", len(sessions), runningCount, activeTitle)

	elements := []any{
		cardButtonRow(
			cardButton("💬 切换会话", "primary", map[string]any{"action": "open_sessions"}),
			cardButton("➕ 新建会话", "default", map[string]any{"action": "open_new"}),
			cardButton("📋 任务看板", "default", map[string]any{"action": "open_tasks"}),
			cardButton("⚙️ 切引擎/模型", "default", map[string]any{"action": "open_engine"}),
		),
		cardButtonRow(
			cardButton("🗂 工作台群", "default", map[string]any{"action": "open_workspaces"}),
			cardButton("⏰ 定时任务", "default", map[string]any{"action": "open_schedules"}),
			cardButton("📜 历史认领", "default", map[string]any{"action": "open_history"}),
		),
		map[string]any{"tag": "hr"},
		map[string]any{
			"tag": "markdown",
			"content": "**常用指令**\n" +
				"- 私聊/工作台：`/super`（中央主脑） · `/new` · `/fork` · `/stop` · `/engine` · `/todo` · `/memo` · `/send`\n" +
				"- 更多管理：`/tasks` · `/diff` · `/cron` · `/workspace` · `/history` · `/case` · `@专家` · `!插话`\n" +
				"- 同事群：`@Axon`（无按钮隐私卡片） · `/a`（本人身份回原话题） · `/super` 或 `/a?`（私密交给主脑）",
		},
	}
	return cardRoot("indigo", "🧭 Axon 飞书控制台", subtitle, fmt.Sprintf("%d 运行中", runningCount), "blue", elements)
}

func buildSessionsCard(sessions []core.Session, projects []core.Project, activeSessionID, filterProjectID string, page int) map[string]any {
	projNames := map[string]string{}
	for _, p := range projects {
		projNames[p.ID] = p.Name
	}

	filtered := make([]core.Session, 0, len(sessions))
	for _, s := range sessions {
		switch filterProjectID {
		case "", "all":
			filtered = append(filtered, s)
		case "__scratch__":
			if s.ProjectID == "" {
				filtered = append(filtered, s)
			}
		default:
			if s.ProjectID == filterProjectID {
				filtered = append(filtered, s)
			}
		}
	}

	const pageSize = 6
	totalPages := (len(filtered) + pageSize - 1) / pageSize
	if totalPages == 0 {
		totalPages = 1
	}
	if page < 0 {
		page = 0
	}
	if page >= totalPages {
		page = totalPages - 1
	}

	subtitle := fmt.Sprintf("共 %d 个会话 · 点击「继续」即可把本聊天无缝绑定到该会话", len(filtered))
	if activeSessionID != "" {
		for _, s := range sessions {
			if s.ID == activeSessionID {
				subtitle = fmt.Sprintf("当前绑定：%s [%s]", truncateStr(s.Title, 26), engineLabel(s.ActiveWorker.AdapterName))
				break
			}
		}
	}

	elements := make([]any, 0, 12)

	// Project filter dropdown
	filterOpts := []any{
		map[string]any{"text": map[string]any{"tag": "plain_text", "content": fmt.Sprintf("全部项目（%d）", len(sessions))}, "value": "all"},
		map[string]any{"text": map[string]any{"tag": "plain_text", "content": "临时会话"}, "value": "__scratch__"},
	}
	for _, p := range projects {
		filterOpts = append(filterOpts, map[string]any{
			"text":  map[string]any{"tag": "plain_text", "content": fmt.Sprintf("📁 %s（%d）", truncateStr(p.Name, 20), p.SessionCount)},
			"value": p.ID,
		})
	}
	initVal := filterProjectID
	if initVal == "" {
		initVal = "all"
	}
	elements = append(elements, map[string]any{
		"tag":            "select_static",
		"placeholder":    map[string]any{"tag": "plain_text", "content": "按项目空间筛选"},
		"initial_option": initVal,
		"width":          "fill",
		"options":        filterOpts,
		"behaviors": []any{
			map[string]any{
				"type":  "callback",
				"value": map[string]any{"action": "filter_sessions_project"},
			},
		},
	})

	start := page * pageSize
	end := start + pageSize
	if end > len(filtered) {
		end = len(filtered)
	}

	if len(filtered) == 0 {
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": "*当前筛选下暂无会话，点击下方「新建会话」或「历史认领」开始。*",
		})
	} else {
		for _, s := range filtered[start:end] {
			isActive := s.ID == activeSessionID
			dot := "⚪"
			if s.Status == core.SessionRunning {
				dot = "🔵"
			} else if isActive {
				dot = "🟢"
			}
			projLabel := "临时会话"
			if s.ProjectID != "" {
				if name, ok := projNames[s.ProjectID]; ok {
					projLabel = name
				}
			}
			meta := fmt.Sprintf("%s · %s · %s", engineLabel(s.ActiveWorker.AdapterName), projLabel, s.UpdatedAt.Local().Format("01-02 15:04"))
			btnLabel := "继续"
			btnType := "default"
			if isActive {
				btnLabel = "当前会话"
				btnType = "primary"
			}
			elements = append(elements, map[string]any{
				"tag":                "column_set",
				"flex_mode":          "bisect",
				"horizontal_spacing": "8px",
				"columns": []any{
					map[string]any{
						"tag":            "column",
						"width":          "weighted",
						"weight":         5,
						"vertical_align": "center",
						"elements": []any{
							map[string]any{
								"tag":     "markdown",
								"content": fmt.Sprintf("%s **%s**\n<font color='grey'>%s</font>", dot, truncateStr(s.Title, 34), meta),
							},
						},
					},
					map[string]any{
						"tag":            "column",
						"width":          "auto",
						"vertical_align": "center",
						"elements": []any{
							cardButton(btnLabel, btnType, map[string]any{"action": "resume_session", "session_id": s.ID}),
						},
					},
				},
			})
		}
	}

	elements = append(elements, map[string]any{"tag": "hr"})

	// Pagination + quick navigation row
	var navBtns []map[string]any
	if page > 0 {
		navBtns = append(navBtns, cardButton("◀ 上一页", "default", map[string]any{"action": "sessions_page", "project_id": initVal, "page": page - 1}))
	}
	if page+1 < totalPages {
		navBtns = append(navBtns, cardButton("下一页 ▶", "default", map[string]any{"action": "sessions_page", "project_id": initVal, "page": page + 1}))
	}
	navBtns = append(navBtns,
		cardButton("🗂 话题工作台", "primary_filled", map[string]any{"action": "open_workspaces"}),
		cardButton("➕ 新建会话", "default", map[string]any{"action": "open_new"}),
		cardButton("🕘 历史认领", "default", map[string]any{"action": "open_history"}),
		cardButton("⚙️ 引擎/模型", "default", map[string]any{"action": "open_engine", "session_id": activeSessionID}),
	)
	elements = append(elements, cardButtonRow(navBtns...))

	return cardRoot("indigo", "Axon 主控台 · 我的会话", subtitle, fmt.Sprintf("%d/%d 页", page+1, totalPages), "indigo", elements)
}

// buildEngineCard renders the interactive Engine / Model / Thinking switcher card for the active session.
func buildEngineCard(sess *core.Session, workers []surface.WorkerInfo) map[string]any {
	if sess == nil {
		return cardRoot("blue", "Axon · 引擎与模型", "当前尚未绑定会话", "", "", []any{
			map[string]any{"tag": "markdown", "content": "请先选择或新建一个会话后再切换引擎与模型。"},
			cardButtonRow(
				cardButton("📋 选择会话", "primary_filled", map[string]any{"action": "open_sessions"}),
				cardButton("➕ 新建会话", "default", map[string]any{"action": "open_new"}),
			),
		})
	}

	curWorker := sess.ActiveWorker.AdapterName
	var activeInfo *surface.WorkerInfo
	engineOpts := make([]any, 0, len(workers))
	for i := range workers {
		w := workers[i]
		if w.Name == curWorker {
			activeInfo = &workers[i]
		}
		engineOpts = append(engineOpts, map[string]any{
			"text":  map[string]any{"tag": "plain_text", "content": engineLabel(w.Name)},
			"value": w.Name,
		})
	}
	if len(engineOpts) == 0 {
		engineOpts = append(engineOpts, map[string]any{
			"text":  map[string]any{"tag": "plain_text", "content": engineLabel(curWorker)},
			"value": curWorker,
		})
	}

	elements := []any{
		map[string]any{
			"tag": "markdown",
			"content": fmt.Sprintf("**当前会话**：%s\n<font color='grey'>ID: `%s` · 状态: %s</font>",
				truncateStr(sess.Title, 40), sess.ID, sess.Status),
		},
		map[string]any{
			"tag":            "select_static",
			"placeholder":    map[string]any{"tag": "plain_text", "content": "切换智能体引擎"},
			"initial_option": curWorker,
			"width":          "fill",
			"options":        engineOpts,
			"behaviors": []any{
				map[string]any{
					"type":  "callback",
					"value": map[string]any{"action": "switch_engine", "session_id": sess.ID},
				},
			},
		},
	}

	if activeInfo != nil && len(activeInfo.Models) > 0 {
		modelOpts := make([]any, 0, len(activeInfo.Models))
		curModel := sess.ActiveWorker.Model
		if curModel == "" {
			curModel = activeInfo.DefaultModel
		}
		for _, m := range activeInfo.Models {
			label := m.Label
			if label == "" {
				label = m.ID
			}
			modelOpts = append(modelOpts, map[string]any{
				"text":  map[string]any{"tag": "plain_text", "content": truncateStr(label, 42)},
				"value": m.ID,
			})
		}
		elements = append(elements, map[string]any{
			"tag":            "select_static",
			"placeholder":    map[string]any{"tag": "plain_text", "content": "选择模型"},
			"initial_option": curModel,
			"width":          "fill",
			"options":        modelOpts,
			"behaviors": []any{
				map[string]any{
					"type":  "callback",
					"value": map[string]any{"action": "switch_model", "session_id": sess.ID},
				},
			},
		})
	}

	if activeInfo != nil && len(activeInfo.ThinkingLevels) > 0 {
		thinkOpts := make([]any, 0, len(activeInfo.ThinkingLevels))
		curThink := sess.ActiveWorker.ThinkingLevel
		if curThink == "" {
			curThink = activeInfo.DefaultThinking
		}
		for _, lv := range activeInfo.ThinkingLevels {
			thinkOpts = append(thinkOpts, map[string]any{
				"text":  map[string]any{"tag": "plain_text", "content": "思考强度 · " + lv},
				"value": lv,
			})
		}
		elements = append(elements, map[string]any{
			"tag":            "select_static",
			"placeholder":    map[string]any{"tag": "plain_text", "content": "选择思考强度"},
			"initial_option": curThink,
			"width":          "fill",
			"options":        thinkOpts,
			"behaviors": []any{
				map[string]any{
					"type":  "callback",
					"value": map[string]any{"action": "switch_thinking", "session_id": sess.ID},
				},
			},
		})
	}

	elements = append(elements,
		map[string]any{"tag": "hr"},
		cardButtonRow(
			cardButton("📋 切换会话", "primary", map[string]any{"action": "open_sessions"}),
			cardButton("📝 代码变更", "default", map[string]any{"action": "show_diff", "session_id": sess.ID}),
			cardButton("⏹ 停止运行", "danger", map[string]any{"action": "stop_turn", "session_id": sess.ID}),
		),
	)

	return cardRoot("blue", "Axon · 引擎与模型控制", "切换后下一条消息立即生效，上下文通过 OneContext 无损衔接", engineLabel(curWorker), "blue", elements)
}

// buildNewSessionCard lets the user create a new session in any Project Space with 1 tap.
func buildNewSessionCard(projects []core.Project, workers []surface.WorkerInfo) map[string]any {
	elements := []any{
		map[string]any{
			"tag":     "markdown",
			"content": "选择下方项目空间快速创建并绑定新会话（创建后直接发消息即可对话）：",
		},
	}

	rowBtns := []map[string]any{
		cardButton("⚡ 临时会话", "primary_filled", map[string]any{"action": "create_session", "project_id": ""}),
	}
	for i, p := range projects {
		if i >= 5 {
			break
		}
		rowBtns = append(rowBtns, cardButton("📁 "+truncateStr(p.Name, 14), "default", map[string]any{
			"action":     "create_session",
			"project_id": p.ID,
		}))
	}
	// Lay out buttons in rows of 3
	for i := 0; i < len(rowBtns); i += 3 {
		end := i + 3
		if end > len(rowBtns) {
			end = len(rowBtns)
		}
		elements = append(elements, cardButtonRow(rowBtns[i:end]...))
	}

	var avail []string
	for _, w := range workers {
		avail = append(avail, engineLabel(w.Name))
	}
	if len(avail) > 0 {
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": fmt.Sprintf("<font color='grey'>可用引擎：%s · 创建后可随时点「引擎/模型」切换</font>", strings.Join(avail, " / ")),
		})
	}
	elements = append(elements,
		map[string]any{"tag": "hr"},
		cardButtonRow(
			cardButton("📋 返回会话列表", "default", map[string]any{"action": "open_sessions"}),
			cardButton("🕘 认领历史会话", "default", map[string]any{"action": "open_history"}),
		),
	)
	return cardRoot("turquoise", "Axon · 新建会话", "选择项目空间一键开聊", "", "", elements)
}

// buildHistoryCard renders recent cloud + Mac external sessions with 1-tap Adopt & Resume.
func buildHistoryCard(items []surface.ExternalSession, query string) map[string]any {
	subtitle := "展示云端与本机迁移的历史会话，支持发送 `/history 关键词` 精确检索"
	if strings.TrimSpace(query) != "" {
		subtitle = fmt.Sprintf("搜索关键词「%s」共命中 %d 条", query, len(items))
	}
	elements := make([]any, 0, 10)
	if len(items) == 0 {
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": "*未找到匹配的历史会话。可发送 `/history 关键词` 检索，或在目标机器运行 `axon node join` 自动同步本机会话。*",
		})
	} else {
		limit := len(items)
		if limit > 6 {
			limit = 6
		}
		for _, it := range items[:limit] {
			hostTag := "云端"
			if it.SourceHost != "" && it.SourceHost != "cloud" {
				hostTag = "本机·" + it.SourceHost
			}
			title := it.Title
			if title == "" {
				title = it.ExternalID
			}
			meta := fmt.Sprintf("%s · %s", engineLabel(it.AdapterName), hostTag)
			if it.ProjectHint != "" {
				meta += " · " + truncateStr(it.ProjectHint, 18)
			}
			btnLabel := "认领继续"
			btnType := "primary"
			if it.AlreadyAdopted {
				btnLabel = "重新打开"
				btnType = "default"
			}
			elements = append(elements, map[string]any{
				"tag":                "column_set",
				"flex_mode":          "bisect",
				"horizontal_spacing": "8px",
				"columns": []any{
					map[string]any{
						"tag":            "column",
						"width":          "weighted",
						"weight":         5,
						"vertical_align": "center",
						"elements": []any{
							map[string]any{
								"tag":     "markdown",
								"content": fmt.Sprintf("**%s**\n<font color='grey'>%s</font>", truncateStr(title, 34), meta),
							},
						},
					},
					map[string]any{
						"tag":            "column",
						"width":          "auto",
						"vertical_align": "center",
						"elements": []any{
							cardButton(btnLabel, btnType, map[string]any{
								"action":       "adopt_external",
								"adapter_name": it.AdapterName,
								"external_id":  it.ExternalID,
								"source_path":  it.SourcePath,
							}),
						},
					},
				},
			})
		}
	}
	elements = append(elements,
		map[string]any{"tag": "hr"},
		cardButtonRow(
			cardButton("📋 我的会话", "default", map[string]any{"action": "open_sessions"}),
			cardButton("➕ 新建会话", "default", map[string]any{"action": "open_new"}),
		),
	)
	return cardRoot("purple", "Axon · 历史会话认领", subtitle, fmt.Sprintf("%d 条", len(items)), "purple", elements)
}

// buildResumedSessionCard shows a compact context recap after binding/resuming a session in Feishu.
func buildResumedSessionCard(sess core.Session, recent []core.CanonicalEvent) map[string]any {
	var recapLines []string
	for i := len(recent) - 1; i >= 0 && len(recapLines) < 4; i-- {
		ev := recent[i]
		if ev.Type != core.EventUserMessage && ev.Type != core.EventWorkerDelta {
			continue
		}
		txt := extractEventText(ev)
		if txt == "" {
			continue
		}
		role := "🤖"
		if ev.Type == core.EventUserMessage {
			role = "👤"
		}
		recapLines = append([]string{fmt.Sprintf("%s %s", role, truncateStr(txt, 140))}, recapLines...)
	}

	elements := []any{
		map[string]any{
			"tag": "markdown",
			"content": fmt.Sprintf("已将当前对话绑定到 **%s**\n<font color='grey'>引擎：%s · ID：`%s` · 直接发送消息即可继续</font>",
				truncateStr(sess.Title, 44), engineLabel(sess.ActiveWorker.AdapterName), sess.ID),
		},
	}
	if len(recapLines) > 0 {
		elements = append(elements, map[string]any{
			"tag":              "collapsible_panel",
			"expanded":         true,
			"background_color": "grey-100",
			"border":           map[string]any{"color": "grey-300", "corner_radius": "8px"},
			"padding":          "8px 10px",
			"header": map[string]any{
				"title": map[string]any{"tag": "plain_text", "content": "最近上下文摘要"},
			},
			"elements": []any{
				map[string]any{"tag": "markdown", "content": strings.Join(recapLines, "\n\n")},
			},
		})
	}
	elements = append(elements,
		map[string]any{"tag": "hr"},
		cardButtonRow(
			cardButton("⚙️ 切换引擎/模型", "primary", map[string]any{"action": "open_engine", "session_id": sess.ID}),
			cardButton("📋 切换其他会话", "default", map[string]any{"action": "open_sessions"}),
			cardButton("📝 代码变更", "default", map[string]any{"action": "show_diff", "session_id": sess.ID}),
		),
	)
	return cardRoot("green", "已接管会话 · 可直接继续聊", truncateStr(sess.Title, 40), engineLabel(sess.ActiveWorker.AdapterName), "green", elements)
}

// buildInboxCard renders a P0/P1 triage alert card with 1-click Agent dispatch buttons.
func buildInboxCard(item core.InboxItem) map[string]any {
	template := "orange"
	if item.Level == core.TriageP0 {
		template = "red"
	}
	var md strings.Builder
	fmt.Fprintf(&md, "**%s**\n\n%s", item.Title, item.Summary)
	if len(item.SuggestedActions) > 0 {
		fmt.Fprintf(&md, "\n\n<font color='grey'>建议动作：%s</font>", strings.Join(item.SuggestedActions, " · "))
	}
	elements := []any{
		map[string]any{"tag": "markdown", "content": md.String()},
		map[string]any{"tag": "hr"},
		cardButtonRow(
			cardButton("🚀 派给 Pi", "primary_filled", map[string]any{"action": "dispatch_inbox", "inbox_id": item.ID, "worker": "pi"}),
			cardButton("⚡ 派给 Codex", "default", map[string]any{"action": "dispatch_inbox", "inbox_id": item.ID, "worker": "codex"}),
			cardButton("🧠 派给 Agy", "default", map[string]any{"action": "dispatch_inbox", "inbox_id": item.ID, "worker": "agy"}),
		),
	}
	return cardRoot(template, "Axon 重要消息提醒", "直接在本话题回复也可自动派单追问", string(item.Level), template, elements)
}

// buildWorkspacesCard renders the Topic Group Workspace setup & management card.
func buildWorkspacesCard(workspaces []core.FeishuWorkspace, projects []core.Project) map[string]any {
	projNames := map[string]string{}
	for _, p := range projects {
		projNames[p.ID] = p.Name
	}

	hasMain := false
	boundProj := map[string]bool{}
	elements := []any{
		map[string]any{
			"tag": "markdown",
			"content": "**1 话题 = 1 独立并发会话**（彻底告别单聊切来切去）：\n" +
				"• 在工作台话题群发 **新话题** → 自动开启新会话（支持首句 `@codex` / `@agy` / `@pi` 指定引擎）\n" +
				"• 在任意话题内 **直接回复** → 自动续聊该会话，并发推进多件事零串台\n" +
				"• 定时任务完成与 P0/P1 告警会自动新开独立话题，点进去即可继续追问",
		},
		map[string]any{"tag": "hr"},
	}

	if len(workspaces) == 0 {
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": "*尚未创建并发话题工作台。点击下方按钮一键建群，或在任意已有话题群中发送 `/workspace bind` 绑定。*",
		})
	} else {
		var lines []string
		for _, ws := range workspaces {
			if ws.ProjectID == "" {
				hasMain = true
				lines = append(lines, fmt.Sprintf("🏠 **%s**（总工作台） · `%s`", ws.Name, ws.ChatID))
			} else {
				boundProj[ws.ProjectID] = true
				pName := projNames[ws.ProjectID]
				if pName == "" {
					pName = ws.ProjectID
				}
				lines = append(lines, fmt.Sprintf("📁 **%s**（绑定项目：%s） · `%s`", ws.Name, pName, ws.ChatID))
			}
		}
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": "**已绑定的话题工作台：**\n" + strings.Join(lines, "\n"),
		})
	}

	var createBtns []map[string]any
	if !hasMain {
		createBtns = append(createBtns, cardButton(
			"🚀 一键创建「Axon 并发工作台」话题群",
			"primary_filled",
			map[string]any{"action": "create_workspace", "project_id": "", "name": "Axon · 并发工作台"},
		))
	}
	projAdded := 0
	for _, p := range projects {
		if boundProj[p.ID] || projAdded >= 4 {
			continue
		}
		createBtns = append(createBtns, cardButton(
			"📁 建「"+truncateStr(p.Name, 12)+"」话题群",
			"default",
			map[string]any{"action": "create_workspace", "project_id": p.ID, "name": "Axon · " + p.Name},
		))
		projAdded++
	}
	if len(createBtns) > 0 {
		elements = append(elements, map[string]any{"tag": "hr"}, cardButtonRow(createBtns...))
	}

	return cardRoot("wathet", "Axon · 并发话题工作台", "支持总工作台 + 按项目建专属话题群", fmt.Sprintf("%d 个工作台", len(workspaces)), "blue", elements)
}

// buildQueuedPromptCard renders an interactive BTW (Queue / Instant Interrupt) card when the user
// sends a follow-up message while the current topic session is still running.
func buildQueuedPromptCard(sessionID, queueID, promptText string, queuePos int) map[string]any {
	if queuePos < 1 {
		queuePos = 1
	}
	preview := truncateStr(promptText, 240)
	if preview == "" {
		preview = "（附件消息）"
	}
	elements := []any{
		map[string]any{
			"tag":     "markdown",
			"content": fmt.Sprintf("> %s\n\n<font color='grey'>当前话题任务仍在运行，本条补充指令已排在第 **%d** 位；完成后会自动执行，也可点击下方按钮立即打断并插队执行。</font>", strings.ReplaceAll(preview, "\n", "\n> "), queuePos),
		},
		map[string]any{"tag": "hr"},
		cardButtonRow(
			cardButton("⚡ 立即打断并执行", "primary_filled", map[string]any{
				"action":     "promote_queued",
				"session_id": sessionID,
				"queue_id":   queueID,
			}),
			cardButton("🗑 移出队列", "default", map[string]any{
				"action":     "remove_queued",
				"session_id": sessionID,
				"queue_id":   queueID,
			}),
		),
	}
	return cardRoot("orange", "⏳ 已加入待执行队列（BTW）", fmt.Sprintf("排第 %d 位 · 也可直接发 `!指令` 秒打断", queuePos), "排队中", "orange", elements)
}

func buildQueuedCancelledCard(promptText string) map[string]any {
	preview := truncateStr(promptText, 120)
	return cardRoot("grey", "已取消排队指令", preview, "已移出", "grey", []any{
		map[string]any{
			"tag":     "markdown",
			"content": "<font color='grey'>该条补充指令已从待执行队列移除，不会自动触发。</font>",
		},
	})
}

// buildSchedulesCard renders the interactive scheduled-tasks list card for `/cron`.
func buildSchedulesCard(ov core.ScheduleOverview) map[string]any {
	elements := []any{}
	headerMeta := fmt.Sprintf("共 %d 个任务 · 启用 %d · 今日执行 %d 次", ov.TotalCount, ov.EnabledCount, ov.TodayRuns)
	if ov.TodayErrors > 0 {
		headerMeta += fmt.Sprintf("（失败 %d）", ov.TodayErrors)
	}
	elements = append(elements, map[string]any{
		"tag":     "markdown",
		"content": "<font color='grey'>" + headerMeta + "</font>",
	})

	if len(ov.Tasks) == 0 {
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": "*暂无定时任务。可在 Axon Web 控制台的「定时」页面或使用 `axon cron create` 创建。*",
		})
	} else {
		limit := len(ov.Tasks)
		if limit > 8 {
			limit = 8
		}
		for _, t := range ov.Tasks[:limit] {
			dot := "⚪"
			if t.Running {
				dot = "🔵"
			} else if t.Enabled {
				dot = "🟢"
			}
			sched := t.ScheduleDesc
			if sched == "" {
				sched = t.CronExpr
			}
			nextStr := "已暂停"
			if t.NextRunAt != nil && !t.NextRunAt.IsZero() {
				nextStr = "下次 " + t.NextRunAt.Local().Format("01-02 15:04")
			}
			meta := fmt.Sprintf("%s · %s · %s", sched, engineLabel(t.Worker), nextStr)
			toggleLabel := "暂停"
			toggleNext := false
			if !t.Enabled {
				toggleLabel = "启用"
				toggleNext = true
			}
			elements = append(elements, map[string]any{
				"tag":                "column_set",
				"flex_mode":          "bisect",
				"horizontal_spacing": "8px",
				"columns": []any{
					map[string]any{
						"tag":            "column",
						"width":          "weighted",
						"weight":         5,
						"vertical_align": "center",
						"elements": []any{
							map[string]any{
								"tag":     "markdown",
								"content": fmt.Sprintf("%s **%s**\n<font color='grey'>%s · `%s`</font>", dot, truncateStr(t.Name, 30), meta, t.ID),
							},
						},
					},
					map[string]any{
						"tag":            "column",
						"width":          "auto",
						"vertical_align": "center",
						"elements": []any{
							cardButton("立即跑", "primary", map[string]any{"action": "run_schedule", "task_id": t.ID}),
						},
					},
					map[string]any{
						"tag":            "column",
						"width":          "auto",
						"vertical_align": "center",
						"elements": []any{
							cardButton(toggleLabel, "default", map[string]any{"action": "toggle_schedule", "task_id": t.ID, "enabled": toggleNext}),
						},
					},
				},
			})
		}
	}

	elements = append(elements,
		map[string]any{"tag": "hr"},
		cardButtonRow(
			cardButton("🔄 刷新列表", "default", map[string]any{"action": "open_schedules"}),
			cardButton("📋 会话列表", "default", map[string]any{"action": "open_sessions"}),
		),
	)
	return cardRoot("indigo", "Axon 定时任务", "命令：/cron run <id> · /cron pause <id> · /cron resume <id>", fmt.Sprintf("%d 启用", ov.EnabledCount), "blue", elements)
}

// buildScheduleRunCard renders a push notification card when a scheduled task finishes.
func buildScheduleRunCard(task core.ScheduledTask, run core.ScheduledTaskRun) map[string]any {
	template := "green"
	badge := "执行成功"
	title := "定时任务完成 · " + truncateStr(task.Name, 32)
	if run.Status == core.ScheduleRunFailed {
		template = "red"
		badge = "执行失败"
		title = "定时任务失败 · " + truncateStr(task.Name, 32)
	} else if run.Status == core.ScheduleRunSkipped {
		template = "orange"
		badge = "已跳过"
		title = "定时任务跳过 · " + truncateStr(task.Name, 32)
	}

	dur := formatHumanDuration(time.Duration(run.DurationMs) * time.Millisecond)
	sub := fmt.Sprintf("%s · 耗时 %s · 触发：%s", engineLabel(run.Worker), dur, run.Trigger)

	var body strings.Builder
	if run.Error != "" {
		fmt.Fprintf(&body, "**错误信息：**\n`%s`", truncateStr(run.Error, 600))
	}
	if run.Summary != "" {
		if body.Len() > 0 {
			body.WriteString("\n\n")
		}
		body.WriteString(truncateStr(run.Summary, 1400))
	}
	if body.Len() == 0 {
		body.WriteString("*本次执行未产生文本输出。*")
	}

	elements := markdownToCardElements(body.String())
	elements = append(elements, map[string]any{"tag": "hr"})
	var btns []map[string]any
	if run.SessionID != "" {
		btns = append(btns, cardButton("💬 在飞书继续此会话", "primary_filled", map[string]any{"action": "resume_session", "session_id": run.SessionID}))
	}
	btns = append(btns,
		cardButton("▶️ 再次运行", "default", map[string]any{"action": "run_schedule", "task_id": task.ID}),
		cardButton("⏰ 所有定时任务", "default", map[string]any{"action": "open_schedules"}),
	)
	elements = append(elements, cardButtonRow(btns...))
	return cardRoot(template, title, sub, badge, template, elements)
}

func buildAutoDispatchCard(rec core.AutoDispatchRecord) map[string]any {
	template := "indigo"
	title := "🤖 群自发指令已静默派活"
	badge := rec.Trigger
	if rec.Kind == "auto_alert" {
		template = "orange"
		title = "🚨 监控群告警已全自动派活"
	}
	chatLabel := strings.TrimSpace(rec.ChatName)
	if chatLabel == "" {
		chatLabel = rec.ChatID
	}
	sub := fmt.Sprintf("来源群：%s · 目标：%s（仅私密回流，未在原群发言）", chatLabel, rec.Target)

	var body strings.Builder
	fmt.Fprintf(&body, "**触发来源**：`%s`（%s）\n", rec.Trigger, chatLabel)
	fmt.Fprintf(&body, "**执行目标**：`%s`\n", rec.Target)
	if rec.SessionID != "" {
		fmt.Fprintf(&body, "**关联会话**：`%s`\n", rec.SessionID)
	}
	if strings.TrimSpace(rec.Snippet) != "" {
		body.WriteString("\n**消息摘要**：\n> " + strings.ReplaceAll(truncateStr(rec.Snippet, 420), "\n", "\n> "))
	}

	elements := markdownToCardElements(body.String())
	if rec.SessionID != "" {
		elements = append(elements, map[string]any{"tag": "hr"})
		elements = append(elements, cardButtonRow(
			cardButton("💬 在飞书继续此会话", "primary_filled", map[string]any{
				"action":     "resume_session",
				"session_id": rec.SessionID,
			}),
		))
	}
	return cardRoot(template, title, sub, badge, template, elements)
}

type batchProgressItemView struct {
	ID             string
	ChildSessionID string
	PresetName     string
	PresetAvatar   string
	Worker         string
	Model          string
	RoutingReason  string
	Status         string
	Task           string
	Summary        string
}

func buildBatchProgressCard(batchID string, done, total, failed int, items []batchProgressItemView) map[string]any {
	allDone := total > 0 && done >= total
	template := "blue"
	title := fmt.Sprintf("⏳ 并行专家执行中（%d/%d）", done, total)
	sub := "所有并行任务完成后将自动汇聚结果并弹出最终决策卡"
	badge := fmt.Sprintf("%d/%d", done, total)
	if allDone {
		if failed > 0 && failed == total {
			template = "red"
			title = fmt.Sprintf("⚠️ 并行批次执行异常（%d/%d）", done, total)
		} else if failed > 0 {
			template = "orange"
			title = fmt.Sprintf("⚠️ 并行批次已结束（%d/%d，%d 项异常）", done, total, failed)
		} else {
			template = "green"
			title = fmt.Sprintf("✅ 并行专家全部完成（%d/%d）", done, total)
		}
		sub = "中枢主脑正在汇聚全部子任务结论并生成最终决策卡..."
		badge = "汇聚中"
	}

	var body strings.Builder
	for i, it := range items {
		icon := "⏳"
		stText := "执行中"
		switch it.Status {
		case "deferred":
			stText = "升级中，已受理，升级结束后自动执行，请勿重复派发"
			title = fmt.Sprintf("⏳ 并行批次等待升级结束（%d/%d）", done, total)
		case "pending":
			stText = "等待派发"
		case "dispatching":
			stText = "正在派发"
		case "retry_wait":
			stText = "等待自动重试"
		case "completed":
			icon = "✅"
			stText = "已完成"
		case "failed", "cancelled":
			icon = "⚠️"
			stText = "异常"
		}
		avatar := strings.TrimSpace(it.PresetAvatar)
		if avatar != "" {
			avatar += " "
		}
		engineLabel := it.Worker
		if it.Model != "" {
			engineLabel += "/" + it.Model
		}
		reasonPart := ""
		if it.RoutingReason != "" {
			reasonPart = " · " + truncateStr(it.RoutingReason, 36)
		}
		fmt.Fprintf(&body, "%d. %s **%s%s**（`%s` · %s%s）\n   %s\n",
			i+1, icon, avatar, it.PresetName, engineLabel, stText, reasonPart, truncateStr(it.Task, 76))
	}
	if body.Len() == 0 {
		body.WriteString("正在初始化并行专家任务...")
	}

	elements := markdownToCardElements(body.String())
	elements = append(elements, map[string]any{
		"tag":     "markdown",
		"content": fmt.Sprintf("<font color='grey'>批次 `%s` · 本卡原地自动刷新，无需重复刷屏</font>", batchID),
	})
	return cardRoot(template, title, sub, badge, template, elements)
}

func buildDecisionCard(card core.DecisionCard) map[string]any {
	isCheck := card.Kind == core.DecisionKindCheck
	isDeliveryCard := !isCheck && len(card.Options) > 0
	if isDeliveryCard {
		for _, opt := range card.Options {
			if core.ResolveDecisionOptionEffect(opt) != core.DecisionEffectAck {
				isDeliveryCard = false
				break
			}
		}
	}

	template := "indigo"
	badge := "待决"
	titlePrefix := "⚡ 待决事项："
	sub := "中枢主脑 · Axon Core 汇总交付 — 直接点击下方按钮或在本卡话题回复补充意见"
	if isCheck {
		template = "orange"
		badge = "必确"
		titlePrefix = "☑️ 必确清单："
	} else if isDeliveryCard {
		template = "wathet"
		badge = "结论交付"
		titlePrefix = "📋 结论交付："
		sub = "中枢主脑 · Axon Core 执行交付 — 查阅后可点击下方按钮一键归档，或直接在此卡片话题追问"
	}

	switch card.State {
	case core.DecisionStatePicked, core.DecisionStateCustom:
		template = "green"
		badge = "已确认"
		titlePrefix = "✅ 已确认决策："
		pickedAck := false
		if card.PickedOption != "" && strings.TrimSpace(card.PickedNote) == "" {
			matched := core.DecisionOption{Label: card.PickedOption}
			for _, opt := range card.Options {
				if strings.EqualFold(strings.TrimSpace(opt.Label), strings.TrimSpace(card.PickedOption)) ||
					(opt.Key != "" && strings.EqualFold(strings.TrimSpace(opt.Key), strings.TrimSpace(card.PickedOption))) {
					matched = opt
					break
				}
			}
			pickedAck = core.ResolveDecisionOptionEffect(matched) == core.DecisionEffectAck
		}
		if pickedAck {
			badge = "已归档"
			if isDeliveryCard {
				titlePrefix = "✅ 已归档结论："
			}
			sub = "已确认归档「" + card.PickedOption + "」"
		} else if card.PickedOption != "" {
			sub = "已选择「" + card.PickedOption + "」，中枢主脑已继续推进"
		} else {
			sub = "已收到你的补充处理意见，中枢主脑已继续推进"
		}
	case core.DecisionStateDismissed:
		template = "grey"
		badge = "已忽略"
		titlePrefix = "已忽略："
		sub = "该待决事项已归档忽略"
	case core.DecisionStateReceded:
		template = "wathet"
		badge = "已收敛"
		sub = "已自动收敛出待决提醒，按钮仍可随时点击生效"
	}

	cardTitle := strings.TrimSpace(card.Title)
	if cardTitle == "" {
		cardTitle = truncateStr(card.Summary, 28)
	}
	elements := markdownToCardElements(truncateStr(card.Summary, 2600))

	clickable := card.State == core.DecisionStatePending || card.State == core.DecisionStateReceded
	if clickable {
		var optBtns []map[string]any
		for i, opt := range card.Options {
			btnType := "default"
			if opt.Style == "primary" || (opt.Style == "" && i == 0) {
				btnType = "primary_filled"
			} else if opt.Style == "danger" {
				btnType = "danger"
			}
			optBtns = append(optBtns, cardButton(opt.Label, btnType, map[string]any{
				"action":      "resolve_decision",
				"decision_id": card.ID,
				"option":      opt.Label,
				"session_id":  card.SessionID,
			}))
		}
		optBtns = append(optBtns, cardButton("忽略归档", "default", map[string]any{
			"action":      "dismiss_decision",
			"decision_id": card.ID,
		}))
		elements = append(elements, map[string]any{"tag": "hr"})
		elements = append(elements, cardButtonRow(optBtns...))
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": fmt.Sprintf("<font color='grey'>💬 也可直接在此卡片话题回复文字，精确绑定至本决策卡（`%s`），绝不与其他任务串台。</font>", card.ID),
		})
	} else if card.State == core.DecisionStatePicked || card.State == core.DecisionStateCustom {
		foot := "✅ 已确认"
		if card.PickedOption != "" {
			foot += "：**" + card.PickedOption + "**"
		}
		if card.PickedNote != "" {
			foot += " · 补充：" + truncateStr(card.PickedNote, 180)
		}
		elements = append(elements, map[string]any{"tag": "hr"})
		elements = append(elements, map[string]any{"tag": "markdown", "content": foot})
	}

	return cardRoot(template, titlePrefix+cardTitle, sub, badge, template, elements)
}

func stepCategoryIcon(cat string) string {
	switch strings.ToLower(cat) {
	case "command", "shell", "bash":
		return "💻"
	case "read", "file_read":
		return "📖"
	case "edit", "write", "file_change":
		return "✏️"
	case "search", "web_search":
		return "🔍"
	case "mcp":
		return "🔌"
	case "question":
		return "❓"
	default:
		return "🔧"
	}
}

type askQuestionOption struct {
	Label       string
	Recommended bool
}

type askQuestionItem struct {
	Question    string
	Options     []askQuestionOption
	MultiSelect bool
}

func isFeishuAskQuestionTool(tool string) bool {
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "ask_question", "ask_user_question", "askuserquestion", "request_user_input":
		return true
	default:
		return false
	}
}

func stripRecommendedMarker(raw string) (label string, recommended bool) {
	s := strings.TrimSpace(raw)
	for _, prefix := range []string{"(Recommended)", "(recommended)", "[Recommended]", "[recommended]", "（推荐）", "(推荐)"} {
		if strings.HasPrefix(s, prefix) {
			s = strings.TrimSpace(strings.TrimPrefix(s, prefix))
			recommended = true
			break
		}
	}
	for _, suffix := range []string{"(Recommended)", "(recommended)", "[Recommended]", "[recommended]", "（推荐）", "(推荐)"} {
		if strings.HasSuffix(s, suffix) {
			s = strings.TrimSpace(strings.TrimSuffix(s, suffix))
			recommended = true
			break
		}
	}
	if s == "" {
		s = strings.TrimSpace(raw)
	}
	return s, recommended
}

func parseFeishuAskQuestions(tool string, args map[string]any) []askQuestionItem {
	if !isFeishuAskQuestionTool(tool) || args == nil {
		return nil
	}
	rawQs, ok := args["questions"].([]any)
	if !ok || len(rawQs) == 0 {
		return nil
	}
	var out []askQuestionItem
	for _, rawItem := range rawQs {
		m, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		qText := ""
		for _, k := range []string{"question", "prompt", "text", "title"} {
			if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
				qText = strings.TrimSpace(s)
				break
			}
		}
		if qText == "" {
			continue
		}
		rawOpts, ok := m["options"].([]any)
		if !ok {
			rawOpts, _ = m["choices"].([]any)
		}
		var opts []askQuestionOption
		for _, ro := range rawOpts {
			switch v := ro.(type) {
			case string:
				if lbl, rec := stripRecommendedMarker(v); lbl != "" {
					opts = append(opts, askQuestionOption{Label: lbl, Recommended: rec})
				}
			case map[string]any:
				rawLbl := ""
				for _, k := range []string{"label", "text", "title", "value", "name"} {
					if s, ok := v[k].(string); ok && strings.TrimSpace(s) != "" {
						rawLbl = strings.TrimSpace(s)
						break
					}
				}
				if rawLbl == "" {
					continue
				}
				lbl, rec := stripRecommendedMarker(rawLbl)
				if b, ok := v["recommended"].(bool); ok && b {
					rec = true
				}
				if b, ok := v["is_recommended"].(bool); ok && b {
					rec = true
				}
				opts = append(opts, askQuestionOption{Label: lbl, Recommended: rec})
			}
		}
		if len(opts) == 0 {
			continue
		}
		multi := false
		for _, k := range []string{"is_multi_select", "multiSelect", "multi_select"} {
			if b, ok := m[k].(bool); ok && b {
				multi = true
				break
			}
		}
		out = append(out, askQuestionItem{
			Question:    qText,
			Options:     opts,
			MultiSelect: multi,
		})
	}
	return out
}

func renderFeishuAskQuestionsMarkdown(questions []askQuestionItem) string {
	var b strings.Builder
	for i, q := range questions {
		if i > 0 {
			b.WriteString("\n\n")
		}
		if len(questions) > 1 {
			fmt.Fprintf(&b, "**%d. %s**", i+1, q.Question)
		} else {
			fmt.Fprintf(&b, "**%s**", q.Question)
		}
		if q.MultiSelect {
			b.WriteString("（多选）")
		}
		for oi, opt := range q.Options {
			rec := ""
			if opt.Recommended {
				rec = " *(推荐)*"
			}
			fmt.Fprintf(&b, "\n- [%d] %s%s", oi+1, opt.Label, rec)
		}
	}
	return b.String()
}

func buildAskQuestionQuickButtons(sessionID string, questions []askQuestionItem) ([]map[string]any, string) {
	if len(questions) == 0 {
		return nil, ""
	}
	if len(questions) == 1 && !questions[0].MultiSelect && len(questions[0].Options) > 0 && len(questions[0].Options) <= 4 {
		q := questions[0]
		btns := make([]map[string]any, 0, len(q.Options))
		for i, opt := range q.Options {
			btnType := "default"
			if opt.Recommended {
				btnType = "primary"
			}
			btnLabel := fmt.Sprintf("[%d] %s", i+1, truncateStr(opt.Label, 20))
			answer := fmt.Sprintf("[%d] %s", i+1, truncateStr(opt.Label, 180))
			btns = append(btns, cardButton(btnLabel, btnType, map[string]any{
				"action":     "ask_question_reply",
				"session_id": sessionID,
				"answer":     answer,
			}))
		}
		return btns, "💡 点击上方按钮直接选择，或直接回复自定义内容"
	}

	// For multi-question prompts (or multi-select single question), offer a one-click "Adopt All Recommended"
	// button when every question has at least one recommended option.
	var recLines []string
	allHaveRec := true
	for i, q := range questions {
		var recChoices []string
		for oi, opt := range q.Options {
			if !opt.Recommended {
				continue
			}
			recChoices = append(recChoices, fmt.Sprintf("[%d] %s", oi+1, truncateStr(opt.Label, 80)))
			if !q.MultiSelect {
				break
			}
		}
		if len(recChoices) == 0 {
			allHaveRec = false
			break
		}
		if len(questions) == 1 {
			recLines = append(recLines, strings.Join(recChoices, "；"))
		} else {
			recLines = append(recLines, fmt.Sprintf("%d. %s → %s", i+1, truncateStr(q.Question, 48), strings.Join(recChoices, "；")))
		}
	}
	if allHaveRec && len(recLines) > 0 {
		answer := truncateStr(strings.Join(recLines, "\n"), 600)
		btnLabel := "✅ 全部采用推荐方案"
		if len(questions) == 1 {
			btnLabel = "✅ 采用推荐选项"
		}
		return []map[string]any{
			cardButton(btnLabel, "primary", map[string]any{
				"action":     "ask_question_reply",
				"session_id": sessionID,
				"answer":     answer,
			}),
		}, "💡 可一键采用推荐项，或直接回复序号/自定义内容"
	}
	return nil, "💡 请直接回复你的选择（如：1选1，2选2）或自定义内容"
}

func truncateStr(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "..."
}

const maxFeishuCardTables = 5

// markdownToCardElements splits Markdown into interleaved Feishu Card JSON 2.0
// `markdown` and native `table` elements. Feishu's Card 2.0 markdown component
// does not render GFM pipe tables natively, so converting them into `tag: "table"`
// components (up to Feishu's 5-table limit per card) gives crisp native rendering.
func markdownToCardElements(md string) []any {
	md = strings.ReplaceAll(md, "\r\n", "\n")
	lines := strings.Split(md, "\n")

	var elements []any
	var mdBuf []string
	tableCount := 0
	inCodeFence := false
	fenceChar := byte(0)

	flushMarkdown := func() {
		if len(mdBuf) == 0 {
			return
		}
		chunk := normalizeFeishuMarkdown(strings.Join(mdBuf, "\n"))
		mdBuf = nil
		if chunk != "" {
			elements = append(elements, map[string]any{
				"tag":     "markdown",
				"content": chunk,
			})
		}
	}

	for i := 0; i < len(lines); {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			ch := trimmed[0]
			if !inCodeFence {
				inCodeFence = true
				fenceChar = ch
			} else if ch == fenceChar {
				inCodeFence = false
				fenceChar = 0
			}
			mdBuf = append(mdBuf, lines[i])
			i++
			continue
		}

		if !inCodeFence && tableCount < maxFeishuCardTables {
			if tbl, nextIdx, ok := parseGFMTableAt(lines, i); ok {
				flushMarkdown()
				elements = append(elements, tbl)
				tableCount++
				i = nextIdx
				continue
			}
		}

		mdBuf = append(mdBuf, lines[i])
		i++
	}
	flushMarkdown()

	if len(elements) == 0 {
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": strings.TrimSpace(md),
		})
	}
	return elements
}

func parseGFMTableAt(lines []string, start int) (map[string]any, int, bool) {
	if start+2 >= len(lines) {
		return nil, start, false
	}
	headerLine := strings.TrimSpace(lines[start])
	sepLine := strings.TrimSpace(lines[start+1])
	if !strings.Contains(headerLine, "|") || !strings.Contains(sepLine, "|") {
		return nil, start, false
	}
	headers := splitGFMTableRow(headerLine)
	if len(headers) < 2 || len(headers) > 50 {
		return nil, start, false
	}
	aligns, ok := parseGFMTableSeparator(sepLine, len(headers))
	if !ok {
		return nil, start, false
	}

	var rows []map[string]any
	j := start + 2
	for j < len(lines) {
		line := strings.TrimSpace(lines[j])
		if line == "" || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") || !strings.Contains(line, "|") {
			break
		}
		cells := splitGFMTableRow(line)
		if len(cells) == 0 {
			break
		}
		row := make(map[string]any, len(headers))
		for colIdx := range headers {
			val := ""
			if colIdx < len(cells) {
				val = normalizeFeishuTableCell(cells[colIdx])
			}
			row[fmt.Sprintf("c%d", colIdx)] = val
		}
		rows = append(rows, row)
		j++
	}
	if len(rows) == 0 {
		return nil, start, false
	}

	columns := make([]any, 0, len(headers))
	for idx, h := range headers {
		display := cleanTableHeaderText(h)
		if display == "" {
			display = fmt.Sprintf("列 %d", idx+1)
		}
		columns = append(columns, map[string]any{
			"name":             fmt.Sprintf("c%d", idx),
			"display_name":     display,
			"width":            "auto",
			"data_type":        "lark_md",
			"horizontal_align": aligns[idx],
		})
	}

	pageSize := len(rows)
	if pageSize > 10 {
		pageSize = 10
	}
	if pageSize < 1 {
		pageSize = 1
	}

	tbl := map[string]any{
		"tag":        "table",
		"page_size":  pageSize,
		"row_height": "low",
		"header_style": map[string]any{
			"text_align":       "left",
			"text_size":        "normal",
			"background_style": "grey",
			"bold":             true,
			"lines":            1,
		},
		"columns": columns,
		"rows":    rows,
	}
	return tbl, j, true
}

func splitGFMTableRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")
	var cells []string
	var cur strings.Builder
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && i+1 < len(s) && s[i+1] == '|' {
			escaped = true
			continue
		}
		if ch == '|' {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	cells = append(cells, strings.TrimSpace(cur.String()))
	return cells
}

func parseGFMTableSeparator(line string, expectedCols int) ([]string, bool) {
	parts := splitGFMTableRow(line)
	if len(parts) != expectedCols {
		return nil, false
	}
	aligns := make([]string, len(parts))
	for i, p := range parts {
		cell := strings.TrimSpace(p)
		if cell == "" {
			return nil, false
		}
		leftColon := strings.HasPrefix(cell, ":")
		rightColon := strings.HasSuffix(cell, ":")
		coreStr := strings.Trim(cell, ":")
		if len(coreStr) == 0 {
			return nil, false
		}
		for k := 0; k < len(coreStr); k++ {
			if coreStr[k] != '-' {
				return nil, false
			}
		}
		switch {
		case leftColon && rightColon:
			aligns[i] = "center"
		case rightColon:
			aligns[i] = "right"
		default:
			aligns[i] = "left"
		}
	}
	return aligns, true
}

var feishuHTMLBreakRe = regexp.MustCompile(`(?i)[ \t]*<br\s*/?>[ \t]*`)

func cleanTableHeaderText(s string) string {
	s = strings.TrimSpace(s)
	s = feishuHTMLBreakRe.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "`", "")
	return strings.TrimSpace(s)
}

func normalizeFeishuTableCell(cell string) string {
	return fixCJKBoldFlanking(replaceHTMLBreaksOutsideCode(cell))
}

// replaceHTMLBreaksOutsideCode converts raw HTML <br> / <br/> / <br /> tags into
// newlines outside CommonMark inline code spans so Feishu Card 2.0 markdown and
// lark_md table cells render clean line breaks instead of literal "<br>" text.
func replaceHTMLBreaksOutsideCode(line string) string {
	if !strings.Contains(line, "<") {
		return line
	}
	var b strings.Builder
	b.Grow(len(line))
	segStart := 0
	for i := 0; i < len(line); {
		if line[i] != '`' {
			i++
			continue
		}
		tickLen := 1
		for i+tickLen < len(line) && line[i+tickLen] == '`' {
			tickLen++
		}
		// Find matching closing backtick run of exact length tickLen.
		closeIdx := -1
		for j := i + tickLen; j < len(line); {
			if line[j] != '`' {
				j++
				continue
			}
			run := 1
			for j+run < len(line) && line[j+run] == '`' {
				run++
			}
			if run == tickLen {
				closeIdx = j
				break
			}
			j += run
		}
		if closeIdx >= 0 {
			if i > segStart {
				b.WriteString(feishuHTMLBreakRe.ReplaceAllString(line[segStart:i], "\n"))
			}
			b.WriteString(line[i : closeIdx+tickLen])
			i = closeIdx + tickLen
			segStart = i
		} else {
			i += tickLen
		}
	}
	if segStart < len(line) {
		b.WriteString(feishuHTMLBreakRe.ReplaceAllString(line[segStart:], "\n"))
	}
	return b.String()
}

// normalizeFeishuMarkdown fixes CommonMark / Feishu Card 2.0 markdown rendering quirks
// (such as CJK punctuation inside `**...**` without surrounding whitespace and raw HTML
// `<br>` line breaks) while leaving fenced code blocks and inline code spans untouched.
func normalizeFeishuMarkdown(md string) string {
	lines := strings.Split(md, "\n")
	out := make([]string, 0, len(lines))
	inFence := false
	fenceChar := byte(0)

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			ch := trimmed[0]
			if !inFence {
				inFence = true
				fenceChar = ch
			} else if ch == fenceChar {
				inFence = false
				fenceChar = 0
			}
			out = append(out, line)
			continue
		}
		if inFence {
			out = append(out, line)
			continue
		}
		out = append(out, fixCJKBoldFlanking(replaceHTMLBreaksOutsideCode(line)))
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func isCommonMarkPunct(r rune) bool {
	return unicode.IsPunct(r) || unicode.IsSymbol(r)
}

func fixCJKBoldFlanking(line string) string {
	if !strings.Contains(line, "**") {
		return line
	}
	var b strings.Builder
	b.Grow(len(line) + 8)
	inCode := false
	inBold := false

	for i := 0; i < len(line); {
		if line[i] == '`' {
			inCode = !inCode
			b.WriteByte('`')
			i++
			continue
		}
		if !inCode && i+1 < len(line) && line[i] == '*' && line[i+1] == '*' {
			// Skip runs of 3+ asterisks (e.g. ***bold-italic*** or horizontal rules)
			if (i > 0 && line[i-1] == '*') || (i+2 < len(line) && line[i+2] == '*') {
				b.WriteByte(line[i])
				i++
				continue
			}
			var prevRune rune
			if i > 0 {
				prevRune, _ = utf8.DecodeLastRuneInString(line[:i])
			}
			var nextRune rune
			if i+2 < len(line) {
				nextRune, _ = utf8.DecodeRuneInString(line[i+2:])
			}
			if !inBold {
				if prevRune != 0 && !unicode.IsSpace(prevRune) && !isCommonMarkPunct(prevRune) &&
					nextRune != 0 && isCommonMarkPunct(nextRune) {
					b.WriteByte(' ')
				}
				b.WriteString("**")
				inBold = true
				i += 2
				continue
			}
			b.WriteString("**")
			inBold = false
			if prevRune != 0 && isCommonMarkPunct(prevRune) &&
				nextRune != 0 && !unicode.IsSpace(nextRune) && !isCommonMarkPunct(nextRune) {
				b.WriteByte(' ')
			}
			i += 2
			continue
		}
		r, sz := utf8.DecodeRuneInString(line[i:])
		b.WriteRune(r)
		i += sz
	}
	return b.String()
}

func buildDreamReportCard(run core.DreamRun, proposals []core.SkillProposal) map[string]any {
	var body strings.Builder
	if run.Summary != "" {
		body.WriteString(run.Summary)
		body.WriteString("\n\n")
	}
	fmt.Fprintf(&body, "- 回顾会话：**%d 条**（近 %dh）\n- 沉淀记忆：**%d 条**\n- Skill 建议：**%d 条**",
		run.SessionsReviewed, run.LookbackHrs, run.MemoriesWritten, run.ProposalsCreated)
	if len(run.Highlights) > 0 {
		body.WriteString("\n\n**关键收获：**\n")
		for _, h := range run.Highlights {
			fmt.Fprintf(&body, "- %s\n", h)
		}
	}

	elements := []any{
		map[string]any{"tag": "markdown", "content": body.String()},
	}
	for _, p := range proposals {
		elements = append(elements, map[string]any{"tag": "hr"})
		actionTag := "新建"
		if p.Action == "update" {
			actionTag = "更新"
		}
		pText := fmt.Sprintf("✨ **Skill 演进建议（%s）**：`%s`\n%s\n<font color='grey'>理由：%s</font>",
			actionTag, p.SkillName, p.Title, truncateStr(p.Rationale, 160))
		elements = append(elements,
			map[string]any{"tag": "markdown", "content": pText},
			cardButtonRow(
				cardButton("✨ 一键采纳写入 Skill", "primary_filled", map[string]any{"action": "accept_skill_proposal", "proposal_id": p.ID}),
				cardButton("忽略", "default", map[string]any{"action": "dismiss_skill_proposal", "proposal_id": p.ID}),
			),
		)
	}
	return cardRoot("indigo", "🌙 Axon 记忆复盘简报", "记忆已沉淀至共享记忆库 · Skill 进化提案待确认", "记忆复盘", "indigo", elements)
}

func buildWatchdogStallCard(alert core.StalledSessionAlert) map[string]any {
	silentMin := alert.SilentSec / 60
	if silentMin < 1 {
		silentMin = 1
	}
	content := fmt.Sprintf(
		"**会话**：%s (`%s`)\n**引擎**：%s\n**诊断**：%s\n\n<font color='grey'>这是第 %d 次静默提醒（后续将按指数退避降低频率），你可以直接停止或一键停止并续跑。</font>",
		truncateStr(alert.SessionTitle, 44), alert.SessionID, engineLabel(alert.Worker), alert.Diagnosis, alert.AlertCount,
	)
	elements := []any{
		map[string]any{"tag": "markdown", "content": content},
		map[string]any{"tag": "hr"},
		cardButtonRow(
			cardButton("🔄 停止并续跑", "primary_filled", map[string]any{"action": "watchdog_retry", "session_id": alert.SessionID}),
			cardButton("⏹ 仅停止任务", "danger", map[string]any{"action": "stop_turn", "session_id": alert.SessionID}),
		),
	}
	return cardRoot("orange", fmt.Sprintf("⚠️ 守护巡检：任务疑似卡住（静默 %d 分钟）", silentMin), truncateStr(alert.SessionTitle, 44), "守护巡检", "orange", elements)
}

var (
	cardMDLinkRe         = regexp.MustCompile(`(!?)\[([^\]]+)\]\(([^)]+)\)`)
	cardColonLineRangeRe = regexp.MustCompile(`:(\d+)(?:-(\d+))?$`)
)

// rewriteCardFileLinks rewrites local file:// links, absolute-path Markdown links, and loopback
// http://127.0.0.1 / http://localhost links inside Card 2.0 Markdown so they open cleanly on
// Feishu mobile & desktop. When publicBaseURL is empty, local file links are downgraded to clean
// inline code spans so Feishu never receives unclickable file:// URLs.
func rewriteCardFileLinks(md, publicBaseURL, sessionID string) string {
	if md == "" {
		return md
	}
	base := strings.TrimRight(strings.TrimSpace(publicBaseURL), "/")
	sessionID = strings.TrimSpace(sessionID)

	lines := strings.Split(md, "\n")
	out := make([]string, 0, len(lines))
	inFence := false
	fenceChar := byte(0)

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			ch := trimmed[0]
			if !inFence {
				inFence = true
				fenceChar = ch
			} else if ch == fenceChar {
				inFence = false
				fenceChar = 0
			}
			out = append(out, line)
			continue
		}
		if inFence {
			out = append(out, line)
			continue
		}
		out = append(out, rewriteCardFileLinksLine(line, base, sessionID))
	}
	return strings.Join(out, "\n")
}

func rewriteCardFileLinksLine(line, base, sessionID string) string {
	if !strings.Contains(line, "](") {
		return line
	}
	var b strings.Builder
	b.Grow(len(line) + 32)
	inCode := false
	segStart := 0

	flushSeg := func(end int) {
		if end <= segStart {
			return
		}
		b.WriteString(rewriteCardFileLinksSegment(line[segStart:end], base, sessionID))
	}

	for i := 0; i < len(line); i++ {
		if line[i] == '`' {
			if !inCode {
				flushSeg(i)
				segStart = i
				inCode = true
			} else {
				b.WriteString(line[segStart : i+1])
				segStart = i + 1
				inCode = false
			}
		}
	}
	if inCode {
		b.WriteString(line[segStart:])
	} else {
		flushSeg(len(line))
	}
	return b.String()
}

func rewriteCardFileLinksSegment(seg, base, sessionID string) string {
	return cardMDLinkRe.ReplaceAllStringFunc(seg, func(full string) string {
		m := cardMDLinkRe.FindStringSubmatch(full)
		if len(m) != 4 {
			return full
		}
		bang, label, target := m[1], m[2], strings.TrimSpace(m[3])
		if bang == "!" {
			return full
		}

		// 1. file:// or local absolute path (/abs/path/to/file)
		if strings.HasPrefix(target, "file://") || (strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "//")) {
			if strings.HasPrefix(target, "/api/") {
				if base != "" {
					return fmt.Sprintf("[%s](%s%s)", label, base, target)
				}
				return inlineCodeLabel(label)
			}
			absPath, anchor := parseLocalLinkTarget(target)
			if absPath == "" {
				return full
			}
			if base == "" {
				return inlineCodeLabel(label)
			}
			viewerURL := buildFileViewerURL(base, absPath, anchor, sessionID)
			displayLabel := label
			if !strings.HasPrefix(strings.TrimSpace(displayLabel), "📄") {
				displayLabel = "📄 " + displayLabel
			}
			return fmt.Sprintf("[%s](%s)", displayLabel, viewerURL)
		}

		// 2. http(s)://127.0.0.1:PORT/... or http(s)://localhost:PORT/...
		if base != "" && (strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://")) {
			if u, err := url.Parse(target); err == nil {
				host := strings.ToLower(u.Hostname())
				if host == "127.0.0.1" || host == "localhost" {
					rewritten := base + u.EscapedPath()
					if u.RawQuery != "" {
						rewritten += "?" + u.RawQuery
					}
					if u.Fragment != "" {
						rewritten += "#" + u.Fragment
					}
					return fmt.Sprintf("[%s](%s)", label, rewritten)
				}
			}
		}

		return full
	})
}

func inlineCodeLabel(label string) string {
	clean := strings.TrimSpace(strings.Trim(strings.TrimSpace(label), "`"))
	if clean == "" {
		return ""
	}
	return "`" + clean + "`"
}

func parseLocalLinkTarget(raw string) (absPath, anchor string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	if idx := strings.IndexByte(s, '#'); idx >= 0 {
		anchor = strings.TrimSpace(s[idx+1:])
		s = s[:idx]
	}
	if strings.HasPrefix(s, "file://") {
		rest := strings.TrimPrefix(s, "file://")
		if strings.HasPrefix(rest, "localhost/") {
			rest = strings.TrimPrefix(rest, "localhost")
		}
		if unesc, err := url.PathUnescape(rest); err == nil {
			s = unesc
		} else {
			s = rest
		}
	}
	if anchor == "" {
		if m := cardColonLineRangeRe.FindStringSubmatchIndex(s); m != nil {
			startLine := s[m[2]:m[3]]
			if m[4] >= 0 && m[5] >= 0 {
				anchor = "L" + startLine + "-L" + s[m[4]:m[5]]
			} else {
				anchor = "L" + startLine
			}
			s = s[:m[0]]
		}
	}
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "/") {
		return "", ""
	}
	return s, anchor
}

func buildFileViewerURL(base, absPath, anchor, sessionID string) string {
	var b strings.Builder
	b.WriteString(base)
	b.WriteString("/api/v1/files/view?path=")
	b.WriteString(url.QueryEscape(absPath))
	if anchor != "" {
		b.WriteString("&line=")
		b.WriteString(url.QueryEscape(anchor))
	}
	if sessionID != "" {
		b.WriteString("&session=")
		b.WriteString(url.QueryEscape(sessionID))
	}
	return b.String()
}
