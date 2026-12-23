package command

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const punctuationSeparators = " \t\r\n:：,，、;；—"

func hasPunctSepPrefix(s string) bool {
	r, size := utf8.DecodeRuneInString(s)
	return size > 0 && strings.ContainsRune(punctuationSeparators, r)
}

func hasWhitespacePrefix(s string) bool {
	r, size := utf8.DecodeRuneInString(s)
	return size > 0 && unicode.IsSpace(r)
}

// NormalizeLeadingSlash replaces a full-width Chinese slash '／' with ASCII '/'.
func NormalizeLeadingSlash(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "／") {
		return "/" + strings.TrimPrefix(trimmed, "／")
	}
	return trimmed
}

// CheckEscape detects explicit slash-command escaping (`\/...`) so users can discuss
// command text literally without triggering execution. Leading `\@...` is preserved
// intact for the inline preset directive parser (`core.ParseInlinePresetDirective`).
func CheckEscape(raw string) (clean string, escaped bool) {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, `\/`) {
		return trimmed[1:], true
	}
	return trimmed, false
}

// TransportFlags captures leading reply-routing flags parsed from a command invocation.
type TransportFlags struct {
	ReplyOverride string // "" | "thread" | "private"
	ReplyIdentity string // "" | "user" | "bot"
	ConfirmReply  bool
}

func (a TransportFlags) merge(b TransportFlags) TransportFlags {
	out := a
	if b.ReplyOverride != "" {
		out.ReplyOverride = b.ReplyOverride
	}
	if b.ReplyIdentity != "" {
		out.ReplyIdentity = b.ReplyIdentity
	}
	if b.ConfirmReply {
		out.ConfirmReply = true
	}
	return out
}

// UnwrapAxonEnvelope reports whether raw text starts with `/axon` (or `/a`) followed by whitespace,
// punctuation separator, or `!`/`！`, and returns the unwrapped inner body and reply override.
func UnwrapAxonEnvelope(raw string) (inner string, replyOverride string, matched bool) {
	body, tf, ok := unwrapAxonEnvelopeWithFlags(raw)
	return body, tf.ReplyOverride, ok
}

func unwrapAxonEnvelopeWithFlags(raw string) (inner string, tf TransportFlags, matched bool) {
	norm := NormalizeLeadingSlash(raw)
	if !strings.HasPrefix(norm, "/") {
		return "", TransportFlags{}, false
	}
	rest := norm[1:]
	if rest == "" {
		return "", TransportFlags{}, false
	}
	lower := strings.ToLower(rest)

	for _, root := range []string{"a", "axon"} {
		if !strings.HasPrefix(lower, root) {
			continue
		}
		after := rest[len(root):]
		var flags TransportFlags
		if strings.HasPrefix(after, "!") {
			flags.ReplyOverride = "thread"
			after = after[1:]
		} else if strings.HasPrefix(after, "！") {
			flags.ReplyOverride = "thread"
			after = strings.TrimPrefix(after, "！")
		} else if strings.HasPrefix(after, "?") {
			flags.ReplyOverride = "private"
			after = after[1:]
		} else if strings.HasPrefix(after, "？") {
			flags.ReplyOverride = "private"
			after = strings.TrimPrefix(after, "？")
		}
		if after == "" {
			return "", flags, true
		}
		if !hasPunctSepPrefix(after) {
			continue
		}
		body := strings.TrimSpace(strings.TrimLeft(after, punctuationSeparators))
		body, parsed := stripLeadingTransportFlagsFull(body)
		return body, flags.merge(parsed), true
	}
	return "", TransportFlags{}, false
}

// stripLeadingTransportFlags consumes leading whole-token `--reply`, `--thread`, `--private`,
// `--as-user`, `--as-bot`, or `--confirm` flags.
// It strictly checks token boundaries so words like "--replying" are never misparsed.
// stripLeadingTransportFlags consumes leading whole-token transport flags and returns the reply override.
func stripLeadingTransportFlags(s string) (string, string) {
	rest, tf := stripLeadingTransportFlagsFull(s)
	return rest, tf.ReplyOverride
}

func stripLeadingTransportFlagsFull(s string) (string, TransportFlags) {
	var tf TransportFlags
	for {
		s = strings.TrimSpace(s)
		if !strings.HasPrefix(s, "--") {
			return s, tf
		}
		tok, tail := splitFirstWhitespaceToken(s)
		switch strings.ToLower(tok) {
		case "--reply", "--thread":
			tf.ReplyOverride = "thread"
			s = tail
		case "--private":
			tf.ReplyOverride = "private"
			s = tail
		case "--as-user":
			tf.ReplyOverride = "thread"
			tf.ReplyIdentity = "user"
			s = tail
		case "--as-bot":
			tf.ReplyOverride = "thread"
			tf.ReplyIdentity = "bot"
			s = tail
		case "--confirm":
			tf.ReplyOverride = "thread"
			tf.ConfirmReply = true
			s = tail
		default:
			return s, tf
		}
	}
}

func splitFirstWhitespaceToken(s string) (tok, rest string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	for i, r := range s {
		if unicode.IsSpace(r) {
			return s[:i], strings.TrimSpace(s[i:])
		}
	}
	return s, ""
}

// matchLeadingAlias checks if text begins with alias using either whitespace or punctuation separation.
func matchLeadingAlias(text, alias string, allowPunctSep bool) (rest string, replyOverride string, matched bool) {
	if text == "" || alias == "" {
		return "", "", false
	}
	lowerText := strings.ToLower(text)
	lowerAlias := strings.ToLower(alias)
	if !strings.HasPrefix(lowerText, lowerAlias) {
		return "", "", false
	}
	after := text[len(alias):]
	override := ""
	if strings.HasPrefix(after, "!") {
		override = "thread"
		after = after[1:]
	} else if strings.HasPrefix(after, "！") {
		override = "thread"
		after = strings.TrimPrefix(after, "！")
	}
	if after == "" {
		return "", override, true
	}
	if allowPunctSep {
		if hasPunctSepPrefix(after) {
			return strings.TrimSpace(strings.TrimLeft(after, punctuationSeparators)), override, true
		}
		return "", "", false
	}
	if hasWhitespacePrefix(after) {
		return strings.TrimSpace(after), override, true
	}
	return "", "", false
}

// ParseFlags parses declared CLI-style flags and optional leading subcommand from rawArgs.
// Supports `--flag value`, `--flag=value`, quoted strings, boolean flags, and `--` end-of-flags.
func ParseFlags(spec Spec, rawArgs string) (subcmd string, flags map[string]string, positional string, err error) {
	flags = make(map[string]string)
	s := strings.TrimSpace(rawArgs)
	if s == "" {
		return "", flags, "", validateRequiredFlags(spec, flags)
	}

	byLong := make(map[string]FlagSpec, len(spec.Flags))
	byShort := make(map[string]FlagSpec, len(spec.Flags))
	for _, f := range spec.Flags {
		byLong[strings.ToLower(f.Name)] = f
		if f.Short != "" {
			byShort[f.Short] = f
		}
	}
	subMap := make(map[string]string, len(spec.Subcommands))
	for _, sc := range spec.Subcommands {
		subMap[strings.ToLower(sc)] = sc
	}

	var posParts []string
	stopFlags := false

	for len(s) > 0 {
		s = strings.TrimLeftFunc(s, unicode.IsSpace)
		if s == "" {
			break
		}
		if stopFlags {
			posParts = append(posParts, s)
			break
		}

		// End-of-flags delimiter `--` preserves the remainder verbatim.
		if s == "--" {
			break
		}
		if strings.HasPrefix(s, "--") && len(s) > 2 && hasWhitespacePrefix(s[2:]) {
			rem := strings.TrimSpace(s[2:])
			if rem != "" {
				posParts = append(posParts, rem)
			}
			break
		}

		if strings.HasPrefix(s, "-") && len(s) > 1 && !unicode.IsSpace(rune(s[1])) && len(posParts) == 0 {
			tok, next := scanOneToken(s)
			var (
				fs       FlagSpec
				ok       bool
				inlineV  string
				hasEqual bool
			)
			if strings.HasPrefix(tok, "--") {
				namePart := tok[2:]
				if eq := strings.IndexByte(namePart, '='); eq >= 0 {
					inlineV = namePart[eq+1:]
					namePart = namePart[:eq]
					hasEqual = true
				}
				fs, ok = byLong[strings.ToLower(namePart)]
			} else {
				shortName := tok[1:]
				fs, ok = byShort[shortName]
			}
			if !ok {
				return "", nil, "", fmt.Errorf("未知参数 %s", tok)
			}
			if fs.Type == FlagBool {
				if hasEqual {
					normBool := strings.ToLower(strings.TrimSpace(unquoteToken(inlineV)))
					switch normBool {
					case "true", "1":
						flags[fs.Name] = "true"
					case "false", "0":
						flags[fs.Name] = "false"
					default:
						return "", nil, "", fmt.Errorf("布尔参数 --%s 取值 %q 不合法（仅支持 true/false/1/0）", fs.Name, inlineV)
					}
				} else {
					flags[fs.Name] = "true"
				}
				s = next
				continue
			}
			// FlagString
			var val string
			if hasEqual {
				val = unquoteToken(inlineV)
				s = next
			} else {
				next = strings.TrimLeftFunc(next, unicode.IsSpace)
				if next == "" {
					return "", nil, "", fmt.Errorf("参数 --%s 缺少取值", fs.Name)
				}
				valTok, afterVal := scanOneToken(next)
				val = unquoteToken(valTok)
				s = afterVal
			}
			if len(fs.Enum) > 0 && !containsFold(fs.Enum, val) {
				return "", nil, "", fmt.Errorf("参数 --%s 取值 %q 不合法（可选：%s）", fs.Name, val, strings.Join(fs.Enum, ", "))
			}
			flags[fs.Name] = val
			continue
		}

		// Optional subcommand check on first non-flag token.
		if subcmd == "" && len(posParts) == 0 && len(subMap) > 0 {
			tok, next := splitFirstWhitespaceToken(s)
			if canonical, ok := subMap[strings.ToLower(tok)]; ok {
				subcmd = canonical
				s = next
				continue
			}
		}

		// Once positional text starts, preserve the rest verbatim (retaining newlines, punctuation, URLs).
		posParts = append(posParts, s)
		break
	}

	positional = strings.TrimSpace(strings.Join(posParts, " "))
	if err := validateRequiredFlags(spec, flags); err != nil {
		return subcmd, flags, positional, err
	}
	return subcmd, flags, positional, nil
}

func validateRequiredFlags(spec Spec, flags map[string]string) error {
	for _, f := range spec.Flags {
		if f.Required && strings.TrimSpace(flags[f.Name]) == "" {
			return fmt.Errorf("缺少必填参数 --%s", f.Name)
		}
	}
	return nil
}

// scanOneToken reads a single whitespace-delimited or quoted token from the start of s.
func scanOneToken(s string) (tok, rest string) {
	s = strings.TrimLeftFunc(s, unicode.IsSpace)
	if s == "" {
		return "", ""
	}
	quote := byte(0)
	if s[0] == '"' || s[0] == '\'' {
		quote = s[0]
		for i := 1; i < len(s); i++ {
			if s[i] == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if s[i] == quote {
				return s[:i+1], strings.TrimLeftFunc(s[i+1:], unicode.IsSpace)
			}
		}
		return s, ""
	}
	for i, r := range s {
		if unicode.IsSpace(r) {
			return s[:i], strings.TrimLeftFunc(s[i:], unicode.IsSpace)
		}
	}
	return s, ""
}

func unquoteToken(s string) string {
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		inner := s[1 : len(s)-1]
		inner = strings.ReplaceAll(inner, `\"`, `"`)
		inner = strings.ReplaceAll(inner, `\'`, `'`)
		return inner
	}
	return s
}

func containsFold(list []string, target string) bool {
	for _, item := range list {
		if strings.EqualFold(item, target) {
			return true
		}
	}
	return false
}
