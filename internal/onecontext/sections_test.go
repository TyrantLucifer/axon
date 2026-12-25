package onecontext

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestKnowledgeFrontmatter(t *testing.T) {
	for _, raw := range []string{"legacy", "---\nkind: rule\n---\nlegacy"} {
		meta, _, keys := ParseFrontmatterDetailed(raw)
		if meta.Injection != "on_match" || meta.Audience != "private" || keys["injection"] || keys["audience"] {
			t.Fatal(meta, keys)
		}
	}
	for _, kind := range []string{KindWorkflow, KindConcept} {
		raw := "---\nkind: " + kind + "\naliases: [CI, '编译, 发布', CI]\ninjection: manual\naudience: group\n---\n正文"
		meta, body, keys := ParseFrontmatterDetailed(raw)
		if meta.Kind != kind || IsSystemKind(kind) || !keys["aliases"] || !reflect.DeepEqual(meta.Aliases, []string{"CI", "编译, 发布"}) || meta.Injection != "manual" || meta.Audience != "group" || body != "正文" {
			t.Fatal(meta, body, keys)
		}
		got, text := ParseFrontmatter(FormatFrontmatter(meta, body))
		if !reflect.DeepEqual(meta, got) || strings.TrimSpace(text) != body {
			t.Fatal(got, text)
		}
		got, _ = ParseFrontmatter(FormatWithFrontmatter(NoteMeta{Pinned: true, Injection: "always"}, raw))
		if !got.Pinned || got.Injection != "always" || got.Audience != "group" || !reflect.DeepEqual(meta.Aliases, got.Aliases) {
			t.Fatal(got)
		}
	}
	meta, _ := ParseFrontmatter("---\naliases: code, 代码, code\naudience: bogus\ninjection: invalid\n---")
	if !reflect.DeepEqual(meta.Aliases, []string{"code", "代码"}) || meta.Audience != "private" || meta.Injection != "on_match" {
		t.Fatal(meta)
	}
}

func TestSplitMarkdownSections(t *testing.T) {
	raw := "---\nscope: corp\nkind: workflow\n---\n# 指南\n前言\n## 发布\n步骤\n~~~md\n## 示例\n~~~\n### 回滚\n复原\n## 诊断\n### 日志\n检查"
	chunks := SplitMarkdownSections("ops", raw, NoteMeta{})
	if len(chunks) != 4 || chunks[0].Body != "前言" || !strings.Contains(chunks[1].Body, "## 示例") || chunks[2].SectionTitle != "指南 / 发布 / 回滚" || chunks[3].SectionTitle != "指南 / 诊断 / 日志" || chunks[3].Meta.Scope != "corp" {
		t.Fatal(chunks)
	}
	changed := SplitMarkdownSections("ops", strings.Replace(raw, "复原", "恢复", 1), NoteMeta{})
	for i, c := range chunks {
		if len(c.ContentHash) != 64 || (c.ContentHash != changed[i].ContentHash) != (i == 2) {
			t.Fatal(i, c)
		}
	}
	long := strings.Repeat("🚀", sectionBodyRunes+10)
	flat := SplitMarkdownSections("flat", long, NoteMeta{})
	if len(flat) != 1 || flat[0].Body != long {
		t.Fatal("flat document split")
	}
	parts := SplitMarkdownSections("ops", "## 发布\n"+long, NoteMeta{})
	if len(parts) != 2 || parts[0].Body+parts[1].Body != long || utf8.RuneCountInString(parts[0].Body) > sectionBodyRunes || parts[1].SectionTitle != "发布" {
		t.Fatal("continuation lost")
	}
	for budget := -1; budget <= 80; budget++ {
		out := RenderCompactSection(parts[0], budget)
		if utf8.RuneCountInString(out) > max(0, budget) || !utf8.ValidString(out) || (budget >= len("memory_get(topic=ops)") && !strings.HasSuffix(out, "memory_get(topic=ops)")) {
			t.Fatal(budget, out)
		}
	}
}
