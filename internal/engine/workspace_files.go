package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/routing"
	"github.com/TyrantLucifer/axon/internal/surface"
	"github.com/TyrantLucifer/axon/internal/worker/cli"
)

// SaveSessionAttachment persists an uploaded chat attachment under `<dataDir>/sessions/<sessionID>/attachments/`.
func (m *Manager) SaveSessionAttachment(ctx context.Context, sessionID, filename string, data []byte) (core.Attachment, error) {
	if _, err := m.store.GetSession(ctx, sessionID); err != nil {
		return core.Attachment{}, err
	}
	if len(data) == 0 {
		return core.Attachment{}, fmt.Errorf("上传文件为空")
	}
	if len(data) > 50*1024*1024 {
		return core.Attachment{}, fmt.Errorf("单个附件不能超过 50 MB")
	}
	origName := filepath.Base(strings.TrimSpace(filename))
	if origName == "" || origName == "." || origName == "/" {
		origName = "attachment.bin"
	}
	kind, mimeType := cli.DetectMediaFromBytes(origName, data)
	if sniffed := cli.SniffImageMimeType(data); sniffed != "" {
		if wantExt := cli.CanonicalImageExt(sniffed); wantExt != "" {
			if extKind, extMime := cli.DetectMediaKind(origName); extMime != sniffed {
				curExt := filepath.Ext(origName)
				if curExt != "" && (extKind != "" || strings.EqualFold(curExt, ".bin")) {
					origName = strings.TrimSuffix(origName, curExt) + wantExt
				} else {
					origName += wantExt
				}
			}
		}
	}
	safeName := sanitizeAttachmentName(origName)
	var b [4]byte
	_, _ = rand.Read(b[:])
	attID := "att_" + hex.EncodeToString(b[:])
	storedName := fmt.Sprintf("%s_%s_%s", time.Now().UTC().Format("20060102_150405"), attID, safeName)

	dir := filepath.Join(m.dataDir, "sessions", sessionID, "attachments")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return core.Attachment{}, fmt.Errorf("create attachments dir: %w", err)
	}
	fullPath := filepath.Join(dir, storedName)
	if err := os.WriteFile(fullPath, data, 0o644); err != nil {
		return core.Attachment{}, fmt.Errorf("write attachment: %w", err)
	}
	if kind == "" {
		kind = "file"
	}
	return core.Attachment{
		ID:       attID,
		Name:     origName,
		Path:     fullPath,
		Kind:     kind,
		MimeType: mimeType,
		Size:     int64(len(data)),
	}, nil
}

func formatPromptWithAttachments(text string, attachments []core.Attachment) string {
	if len(attachments) == 0 {
		return text
	}
	var b strings.Builder
	if strings.TrimSpace(text) != "" {
		b.WriteString(text)
	} else {
		b.WriteString("请查看并分析我上传的附件。")
	}
	b.WriteString("\n\n[用户上传的附件（已保存在云端磁盘，可直接用 read_file / 视觉工具查看）]\n")
	for _, a := range attachments {
		kindLabel := a.Kind
		if kindLabel == "" {
			kindLabel = "file"
		}
		fmt.Fprintf(&b, "- %s (%s, %d bytes): %s\n", a.Name, kindLabel, a.Size, a.Path)
	}
	return b.String()
}

func sanitizeAttachmentName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_', r > 127:
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "._")
	if out == "" {
		return "file"
	}
	if len([]rune(out)) > 80 {
		ext := filepath.Ext(out)
		base := strings.TrimSuffix(out, ext)
		rs := []rune(base)
		if len(rs) > 64 {
			rs = rs[:64]
		}
		out = string(rs) + ext
	}
	return out
}

func (m *Manager) RecordInboxItem(ctx context.Context, item core.InboxItem) error {
	inserted, err := m.store.InsertInboxItemIfNew(ctx, item)
	if err != nil {
		return err
	}
	if inserted && !item.AISummarized {
		m.maybeAutoSummarizeInboxAsync(item.ID)
	}
	// Only true external monitoring alerts auto-create P0/P1 incident cases;
	// owner self-commands (e.g. `[群自发指令 ...]` / `selfcmd:*`) are normal work requests, never P1 incidents.
	isSelfCmd := strings.HasPrefix(strings.TrimSpace(item.ID), "selfcmd:") ||
		strings.HasPrefix(strings.TrimSpace(item.Title), "[群自发指令")
	if inserted && !isSelfCmd && (item.Level == core.TriageP0 || item.Level == core.TriageP1) {
		payload, _ := json.Marshal(worldSignalPayload{
			Title:         item.Title,
			Summary:       item.Summary,
			Fact:          strings.TrimSpace(item.Title + " — " + item.Summary),
			Fingerprint:   "inbox:" + item.ID,
			Priority:      core.NormalizePriority(string(item.Level)),
			Kind:          string(core.CaseKindIncident),
			Status:        string(core.CaseStatusOpen),
			SourceSurface: "inbox",
		})
		m.NotifyWorldSignal(ctx, core.WorldPendingEvent{
			DedupeKey:   "inbox:" + item.ID,
			Zone:        core.NormalizeWorldZone(item.Zone),
			Audience:    core.WorldAudiencePrivate,
			SessionID:   strings.TrimSpace(item.LinkedSessionID),
			Source:      "inbox",
			Kind:        "alert",
			PayloadJSON: string(payload),
		})
	}
	return nil
}

func (m *Manager) ListInbox(ctx context.Context) ([]core.InboxItem, error) {
	return m.store.ListInboxItems(ctx, 100)
}

func (m *Manager) DismissInbox(ctx context.Context, inboxID string) error {
	return m.store.DismissInboxItem(ctx, strings.TrimSpace(inboxID))
}

func (m *Manager) DismissInboxBatch(ctx context.Context, ids []string, all bool) (int, error) {
	if all {
		return m.store.DismissAllInboxItems(ctx)
	}
	return m.store.DismissInboxItems(ctx, ids)
}

func (m *Manager) LinkInboxSession(ctx context.Context, inboxID, sessionID string) error {
	return m.store.LinkInboxSession(ctx, strings.TrimSpace(inboxID), strings.TrimSpace(sessionID))
}

func (m *Manager) DispatchInbox(ctx context.Context, inboxID, workerName, repoPath string) (core.Session, error) {
	item, err := m.store.GetInboxItem(ctx, inboxID)
	if err != nil {
		return core.Session{}, err
	}
	if item.LinkedSessionID != "" {
		if existing, err := m.store.GetSession(ctx, item.LinkedSessionID); err == nil {
			return existing, nil
		}
	}
	evalRes := m.EvaluateRouting(ctx, routing.EvalRequest{
		Surface:        "feishu_alert",
		ExplicitEngine: strings.TrimSpace(workerName),
		PromptText:     item.Title + "\n" + item.Summary + "\n" + item.RawContent,
	})
	if evalRes.GuardAction == routing.GuardBlock {
		return core.Session{}, fmt.Errorf("%s", evalRes.GuardMessage)
	}
	if strings.TrimSpace(workerName) == "" && evalRes.RecommendedEngine != "" {
		workerName = evalRes.RecommendedEngine
	}
	sess, err := m.CreateSession(ctx, fmt.Sprintf("[%s] %s", item.Level, item.Title), repoPath, workerName)
	if err != nil {
		return core.Session{}, err
	}
	if evalRes.EffectiveZone != "" && sess.Zone != evalRes.EffectiveZone {
		sess.Zone = evalRes.EffectiveZone
		_ = m.store.UpdateSession(ctx, sess)
	}
	_ = m.store.LinkInboxSession(ctx, inboxID, sess.ID)
	body := item.Summary
	if strings.TrimSpace(item.RawContent) != "" && strings.TrimSpace(item.RawContent) != strings.TrimSpace(item.Summary) {
		body = fmt.Sprintf("AI 提炼摘要：%s\n\n原始飞书消息：\n%s", item.Summary, item.RawContent)
	}
	initialPrompt := fmt.Sprintf("收到飞书重要消息 [%s] %s:\n\n%s\n\n请先分析问题背景并给出排查思路或下一步建议。", item.Level, item.Title, body)
	if err := m.SendPrompt(ctx, sess.ID, "feishu-inbox", initialPrompt); err != nil {
		if errors.Is(err, core.ErrDeferredForUpgrade) {
			if slot, sErr := m.getOrCreateSlot(sess.ID); sErr == nil {
				noticePayload, _ := json.Marshal(map[string]any{
					"message": "⏳ Axon 正在升级排空，该告警派发已安全暂存，服务重启后将自动开始排查",
				})
				_, _ = m.appendAndPublish(slot, core.CanonicalEvent{
					SessionID:     sess.ID,
					Type:          core.EventSystemNotice,
					SourceSurface: "feishu-inbox",
					Worker:        sess.ActiveWorker.AdapterName,
					Payload:       noticePayload,
				})
			}
			return sess, nil
		}
		return sess, err
	}
	return sess, nil
}

func (m *Manager) ListMemory(ctx context.Context, query string) ([]surface.MemoryNote, error) {
	notes, _, err := m.ListMemoryDetailed(ctx, query, "all")
	return notes, err
}

func (m *Manager) UpsertMemory(ctx context.Context, topic, content string) error {
	if m.vault == nil {
		return fmt.Errorf("onecontext vault not initialized")
	}
	_, err := m.vault.Upsert(ctx, topic, content)
	return err
}

func expandUserPath(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func normalizeMatchPath(p string) string {
	p = expandUserPath(strings.TrimSpace(p))
	if p == "" {
		return ""
	}
	cleaned := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && resolved != "" {
		cleaned = resolved
	}
	return cleaned
}

func sanitizeSegment(s, fallback string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return fallback
	}
	return b.String()
}

// matchesAnyField supports both substring matching across all fields AND fuzzy subsequence/separator-agnostic
// matching on project names & directory paths (e.g. "as" or "acme-svc" matching "acme-service").
func matchesAnyField(allFields, projectFields []string, term string) bool {
	if term == "" {
		return true
	}
	for _, f := range allFields {
		if f != "" && strings.Contains(strings.ToLower(f), term) {
			return true
		}
	}
	normTerm := normalizeFuzzy(term)
	if normTerm == "" {
		return false
	}
	for _, pf := range projectFields {
		if pf == "" {
			continue
		}
		normField := normalizeFuzzy(pf)
		if strings.Contains(normField, normTerm) || isSubsequence(normTerm, normField) {
			return true
		}
	}
	return false
}

func normalizeFuzzy(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r == '-' || r == '_' || r == '/' || r == '\\' || r == '.' || r == ' ' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isSubsequence(needle, haystack string) bool {
	nr := []rune(needle)
	hr := []rune(haystack)
	if len(nr) == 0 || len(nr) > len(hr) {
		return false
	}
	// Require at least 2 chars for fuzzy subsequence so 1-letter searches stay precise.
	if len(nr) < 2 {
		return false
	}
	j := 0
	for _, r := range hr {
		if r == nr[j] {
			j++
			if j == len(nr) {
				return true
			}
		}
	}
	return false
}

func compactSummary(raw, title string, maxRunes int) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	titlePrefix := strings.TrimSpace(strings.TrimSuffix(title, "..."))
	var parts []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		line = strings.TrimPrefix(line, "[user]")
		line = strings.TrimPrefix(line, "[assistant]")
		line = strings.TrimSpace(line)
		if line != "" {
			parts = append(parts, line)
		}
		if len(parts) >= 4 {
			break
		}
	}
	// If the first snippet just repeats the title and we have follow-up context, lead with the follow-up.
	if len(parts) > 1 && titlePrefix != "" && strings.HasPrefix(strings.ReplaceAll(parts[0], "\n", " "), titlePrefix) {
		parts = parts[1:]
	}
	joined := strings.Join(parts, " · ")
	return truncateRunes(joined, maxRunes)
}

func truncateRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}
