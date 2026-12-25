package onecontext

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"unicode/utf8"
)

const sectionBodyRunes = 1200

type SectionChunk struct {
	Topic        string
	SectionTitle string
	Meta         NoteMeta
	Body         string
	ContentHash  string
}

// SplitMarkdownSections accepts a note's content or its already parsed body.
// Keep heading ancestry on continuation chunks and don't index frontmatter as prose.
func SplitMarkdownSections(topic, content string, meta NoteMeta) []SectionChunk {
	header, body, keys := ParseFrontmatterDetailed(content)
	if meta.Scope == "" && keys["scope"] {
		meta.Scope = header.Scope
	}
	if meta.Aliases == nil && keys["aliases"] {
		meta.Aliases = header.Aliases
	}
	if meta.Audience == "" && keys["audience"] {
		meta.Audience = header.Audience
	}
	if meta.Injection == "" && keys["injection"] {
		meta.Injection = header.Injection
	}
	if meta.Kind == "" && keys["kind"] {
		meta.Kind = header.Kind
	}
	meta.Scope = NormalizeScope(meta.Scope)
	meta.Audience = normalizeAudience(meta.Audience)
	meta.Injection = normalizeInjection(meta.Injection)

	var chunks []SectionChunk
	var root, parent, title, fence string
	lines := strings.Split(strings.TrimLeft(strings.ReplaceAll(body, "\r\n", "\n"), "\n"), "\n")
	start := 0
	flush := func(end int, split bool) {
		text := strings.TrimSpace(strings.Join(lines[start:end], "\n"))
		for text != "" {
			part := text
			if split {
				// Scan only the current slice, even for very large documents.
				n := 0
				for offset := range text {
					if n == sectionBodyRunes {
						part = text[:offset]
						break
					}
					n++
				}
			}
			if len(part) < len(text) {
				if i := strings.LastIndexByte(part, '\n'); i >= len(part)/2 {
					part = part[:i]
				}
			}
			chunks = append(chunks, SectionChunk{
				Topic: topic, Meta: meta, SectionTitle: title, Body: part,
				ContentHash: fmt.Sprintf("%x", sha256.Sum256([]byte(title+"\x00"+part))),
			})
			text = strings.TrimSpace(text[len(part):])
		}
	}
	hasSections := false
	for i, line := range lines {
		line = strings.TrimRight(line, " \t")
		if strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") {
			continue
		}
		line = strings.TrimLeft(line, " ")
		if fence != "" {
			if strings.HasPrefix(line, fence) && strings.Trim(line, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fence = line[:len(line)-len(strings.TrimLeft(line, line[:1]))]
			continue
		}
		level := len(line) - len(strings.TrimLeft(line, "#"))
		if level < 1 || level > 3 || level == len(line) || (line[level] != ' ' && line[level] != '\t') {
			continue
		}
		heading := strings.TrimSpace(line[level:])
		if level == 1 && i != 0 {
			continue
		}
		flush(i, true)
		start = i + 1
		switch level {
		case 1:
			root = heading
			parent = root
			title = root
		case 2:
			hasSections = true
			parent = sectionPath(root, heading)
			title = parent
		case 3:
			hasSections = true
			title = sectionPath(parent, heading)
		}
	}
	// A flat document stays a single searchable unit. Injection has a separate hard limit.
	flush(len(lines), hasSections)
	return chunks
}

func sectionPath(parent, title string) string {
	if parent == "" {
		return title
	}
	return parent + " / " + title
}

// RenderCompactSection reserves the pointer first. Never emit a broken tool call.
func RenderCompactSection(chunk SectionChunk, maxRunes int) string {
	pointer := fmt.Sprintf("memory_get(topic=%s)", chunk.Topic)
	remaining := maxRunes - utf8.RuneCountInString(pointer)
	if maxRunes <= 0 || remaining < 0 {
		return ""
	}
	if remaining <= 1 {
		return pointer
	}
	text := chunk.Body
	if chunk.SectionTitle != "" {
		text = chunk.SectionTitle + "\n" + text
	}
	remaining-- // newline before the pointer
	if utf8.RuneCountInString(text) > remaining {
		text = truncateStrRunes(text, remaining-1) + "…"
	}
	return text + "\n" + pointer
}
