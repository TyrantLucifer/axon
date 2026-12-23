package feishubridge

import (
	"regexp"
	"strings"
	"sync"
	"time"
)

const outboundEchoTTL = 2 * time.Minute

type outboundEchoEntry struct {
	chatID    string
	msgID     string
	normText  string
	canonText string
	expiresAt time.Time
}

// outboundEchoGuard suppresses self-command echo loops when Axon sends an outbound message
// that may be re-ingested via Bot WS, watchlist poller, or global message search.
type outboundEchoGuard struct {
	mu      sync.Mutex
	entries []outboundEchoEntry
}

func newOutboundEchoGuard() *outboundEchoGuard {
	return &outboundEchoGuard{}
}

var (
	echoMarkdownLinkRe = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^\s)]+)\)`)
	echoMentionRe      = regexp.MustCompile(`@_user_\d+\s*`)
)

func normalizeEchoText(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

// normalizeEchoCanonical strips Markdown link URLs and OpenAPI @_user_N mention placeholders
// so a rich-text message still matches the plain text read back via OpenAPI.
func normalizeEchoCanonical(s string) string {
	s = echoMarkdownLinkRe.ReplaceAllString(s, "$1")
	s = echoMentionRe.ReplaceAllString(s, "")
	return normalizeEchoText(s)
}

// Record registers a freshly sent outbound message for short-lived echo suppression.
func (g *outboundEchoGuard) Record(chatID, msgID, text string, now time.Time) {
	if g == nil {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	chatID = strings.TrimSpace(chatID)
	msgID = strings.TrimSpace(msgID)
	norm := normalizeEchoText(text)
	canon := normalizeEchoCanonical(text)
	if msgID == "" && (chatID == "" || norm == "") {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneLocked(now)
	g.entries = append(g.entries, outboundEchoEntry{
		chatID:    chatID,
		msgID:     msgID,
		normText:  norm,
		canonText: canon,
		expiresAt: now.Add(outboundEchoTTL),
	})
	if len(g.entries) > 256 {
		g.entries = g.entries[len(g.entries)-256:]
	}
}

// ConsumeIfEcho checks whether an inbound owner message matches a recently sent outbound message
// (either by exact message ID or by same chat + normalized/canonical content within the short TTL window).
// Matching consumes one recorded entry so subsequent manual repeats by the owner are not swallowed.
func (g *outboundEchoGuard) ConsumeIfEcho(chatID, msgID, text string, now time.Time) bool {
	if g == nil {
		return false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	chatID = strings.TrimSpace(chatID)
	msgID = strings.TrimSpace(msgID)
	norm := normalizeEchoText(text)
	canon := normalizeEchoCanonical(text)

	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneLocked(now)

	for i, e := range g.entries {
		idMatch := msgID != "" && e.msgID != "" && e.msgID == msgID
		contentMatch := chatID != "" && e.chatID == chatID &&
			((norm != "" && e.normText == norm) || (canon != "" && e.canonText != "" && e.canonText == canon))
		if idMatch || contentMatch {
			g.entries = append(g.entries[:i], g.entries[i+1:]...)
			return true
		}
	}
	return false
}

func (g *outboundEchoGuard) pruneLocked(now time.Time) {
	kept := g.entries[:0]
	for _, e := range g.entries {
		if e.expiresAt.After(now) {
			kept = append(kept, e)
		}
	}
	g.entries = kept
}
