package onecontext

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/TyrantLucifer/axon/internal/store"
)

const (
	// Memory visibility scopes stored in Markdown frontmatter.
	ScopeGeneral = "general"
	ScopeCorp    = "corp"

	// Semantic long-term memory kinds (included in JIT index & semantic consolidation).
	KindConcept    = "concept"
	KindWorkflow   = "workflow"
	KindRule       = "rule"
	KindDecision   = "decision"
	KindPitfall    = "pitfall"
	KindPreference = "preference"
	KindNote       = "note"

	// System / operational memory kinds (excluded from semantic consolidation & JIT index by default).
	KindProject  = "project"
	KindHandover = "handover"

	// Memory lifecycle statuses.
	StatusActive   = "active"
	StatusArchived = "archived"

	// DefaultIndexBudgetBytes caps the Progressive Disclosure JIT memory index injected into prompts.
	DefaultIndexBudgetBytes = 1400
	archiveDirName          = ".archive"
)

// NoteMeta holds structured frontmatter metadata for a OneContext Markdown note.
type NoteMeta struct {
	Scope         string   `json:"scope"`
	Kind          string   `json:"kind"`
	Aliases       []string `json:"aliases,omitempty"`
	Injection     string   `json:"injection,omitempty"`
	Audience      string   `json:"audience,omitempty"`
	SourceSession string   `json:"source_session,omitempty"`
	Pinned        bool     `json:"pinned,omitempty"`
	ExpiresAt     string   `json:"expires_at,omitempty"`
	Supersedes    []string `json:"supersedes,omitempty"`
	ArchivedAt    string   `json:"archived_at,omitempty"`
	ArchiveReason string   `json:"archive_reason,omitempty"`
	SupersededBy  string   `json:"superseded_by,omitempty"`
}

// Note represents a parsed OneContext memory note (active or archived).
type Note struct {
	Topic     string    `json:"topic"`
	Content   string    `json:"content"`
	Body      string    `json:"body"`
	Meta      NoteMeta  `json:"meta"`
	Status    string    `json:"status"` // "active" | "archived"
	UpdatedAt time.Time `json:"updated_at"`
}

// IndexEntry is a lightweight JIT memory pointer used to inject a compact (<1.4KB)
// catalog into agent prompts instead of loading full note bodies upfront.
type IndexEntry struct {
	Topic          string    `json:"topic"`
	Scope          string    `json:"scope"`
	Kind           string    `json:"kind"`
	Pinned         bool      `json:"pinned,omitempty"`
	ExpiresAt      string    `json:"expires_at,omitempty"`
	SourceSession  string    `json:"source_session,omitempty"`
	OneLineSummary string    `json:"one_line_summary"`
	UpdatedAt      time.Time `json:"updated_at"`
}

var safeTopicRe = regexp.MustCompile(`[^a-zA-Z0-9_\-\p{Han}]+`)

// Vault manages human-readable Markdown memory files mirrored into SQLite FTS5,
// with reversible archival (.archive/) and Progressive Disclosure JIT indexing.
type Vault struct {
	mu    sync.Mutex
	dir   string
	zone  string
	store *store.Store
}

func NewVault(dir, zone string, st *store.Store) (*Vault, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create vault dir: %w", err)
	}
	if zone == "" {
		zone = "default"
	}
	v := &Vault{dir: dir, zone: zone, store: st}
	_ = v.SyncFromDisk(context.Background())
	return v, nil
}

// Dir returns the root directory of the Markdown vault on disk.
func (v *Vault) Dir() string {
	return v.dir
}

// SanitizeTopic normalizes a memory topic into a safe filename slug.
func SanitizeTopic(topic string) string {
	return sanitizeTopic(topic)
}

// NormalizeScope canonicalizes a memory scope ("corp" | "general").
// Untagged or unknown notes always default to "general" for 100% backward compatibility.
func NormalizeScope(scope string) string {
	if strings.EqualFold(strings.TrimSpace(scope), ScopeCorp) {
		return ScopeCorp
	}
	return ScopeGeneral
}

// NormalizeKind canonicalizes a memory note kind, defaulting to "note".
func NormalizeKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case KindConcept:
		return KindConcept
	case KindWorkflow:
		return KindWorkflow
	case KindRule:
		return KindRule
	case KindDecision:
		return KindDecision
	case KindPitfall:
		return KindPitfall
	case KindPreference:
		return KindPreference
	case KindProject:
		return KindProject
	case KindHandover:
		return KindHandover
	default:
		return KindNote
	}
}

// IsSystemKind reports whether a memory kind represents operational system state
// (project mirrors or super-router handovers) rather than durable semantic memory.
func IsSystemKind(kind string) bool {
	k := NormalizeKind(kind)
	return k == KindProject || k == KindHandover
}

// InferEffectiveKind determines the effective kind of a note, automatically recognizing
// legacy system topics (`project-*`, `super_handover_latest`) even if they lack frontmatter.
func InferEffectiveKind(topic, declaredKind string) string {
	k := NormalizeKind(declaredKind)
	if k != KindNote {
		return k
	}
	t := strings.ToLower(strings.TrimSpace(topic))
	if strings.HasPrefix(t, "project-") {
		return KindProject
	}
	if t == "super_handover_latest" || strings.HasPrefix(t, "super_handover_") {
		return KindHandover
	}
	return k
}

// IsExpired reports whether a non-pinned note's optional expires_at timestamp is strictly before now.
func (m NoteMeta) IsExpired(now time.Time) bool {
	if m.Pinned {
		return false
	}
	exp := strings.TrimSpace(m.ExpiresAt)
	if exp == "" {
		return false
	}
	t, ok := parseExpiryTime(exp)
	if !ok {
		return false
	}
	return now.After(t)
}

func parseExpiryTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		// Date-only expiry expires at the end of that UTC day.
		return t.Add(24*time.Hour - time.Second), true
	}
	return time.Time{}, false
}

// AllowedScopesForZone maps a session/worker compliance zone to readable memory scopes.
// "personal" and "general" zones are restricted to ["general"]; explicit "corp" or trusted
// local default user contexts may read ["corp", "general"].
func AllowedScopesForZone(zone string) []string {
	switch strings.ToLower(strings.TrimSpace(zone)) {
	case "personal", ScopeGeneral:
		return []string{ScopeGeneral}
	default:
		return []string{ScopeCorp, ScopeGeneral}
	}
}

func normalizeInjection(value string) string {
	switch v := strings.ToLower(strings.TrimSpace(value)); v {
	case "always", "manual":
		return v
	default:
		return "on_match"
	}
}

func normalizeAudience(value string) string {
	if strings.EqualFold(strings.TrimSpace(value), "group") {
		return "group"
	}
	return "private"
}

func parseAliases(value string) []string {
	var aliases []string
	if strings.HasPrefix(value, "[") && yaml.Unmarshal([]byte(value), &aliases) == nil {
		return dedupeStrings(aliases)
	}
	return parseCSVList(value)
}

// ParseFrontmatter extracts optional YAML frontmatter from a Markdown note and returns (meta, body).
// Plain Markdown files without frontmatter are 100% supported and default to scope="general", kind="note".
func ParseFrontmatter(raw string) (NoteMeta, string) {
	meta, body, _ := ParseFrontmatterDetailed(raw)
	return meta, body
}

// ParseFrontmatterDetailed also returns the set of frontmatter keys explicitly present in the header.
func ParseFrontmatterDetailed(raw string) (NoteMeta, string, map[string]bool) {
	meta := NoteMeta{
		Scope:     ScopeGeneral,
		Kind:      KindNote,
		Injection: "on_match",
		Audience:  "private",
	}
	explicit := map[string]bool{}
	s := strings.TrimPrefix(raw, "\uFEFF")
	normalized := strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return meta, raw, explicit
	}

	endIdx := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			endIdx = i
			break
		}
	}
	if endIdx < 0 {
		return meta, raw, explicit
	}

	for _, line := range lines[1:endIdx] {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:colon]))
		val := strings.TrimSpace(line[colon+1:])
		val = strings.Trim(val, `"'`)
		explicit[key] = true
		switch key {
		case "scope":
			meta.Scope = NormalizeScope(val)
		case "kind":
			meta.Kind = NormalizeKind(val)
		case "aliases":
			meta.Aliases = parseAliases(val)
		case "injection":
			meta.Injection = normalizeInjection(val)
		case "audience":
			meta.Audience = normalizeAudience(val)
		case "source_session":
			meta.SourceSession = strings.TrimSpace(val)
		case "pinned":
			meta.Pinned = strings.EqualFold(val, "true") || val == "1" || strings.EqualFold(val, "yes")
		case "expires_at":
			meta.ExpiresAt = strings.TrimSpace(val)
		case "supersedes":
			meta.Supersedes = parseCSVList(val)
		case "archived_at":
			meta.ArchivedAt = strings.TrimSpace(val)
		case "archive_reason":
			meta.ArchiveReason = strings.TrimSpace(val)
		case "superseded_by":
			meta.SupersededBy = strings.TrimSpace(val)
		}
	}

	body := strings.Join(lines[endIdx+1:], "\n")
	body = strings.TrimLeft(body, "\n")
	return meta, body, explicit
}

// FormatWithFrontmatter prepends (or merges into) clean YAML frontmatter for a Markdown note.
func FormatWithFrontmatter(meta NoteMeta, content string) string {
	existing, body := ParseFrontmatter(content)

	merged := existing
	if strings.TrimSpace(meta.Scope) != "" {
		merged.Scope = NormalizeScope(meta.Scope)
	}
	if strings.TrimSpace(meta.Kind) != "" {
		merged.Kind = NormalizeKind(meta.Kind)
	}
	if meta.Aliases != nil {
		merged.Aliases = meta.Aliases
	}
	if strings.TrimSpace(meta.Injection) != "" {
		merged.Injection = meta.Injection
	}
	if strings.TrimSpace(meta.Audience) != "" {
		merged.Audience = meta.Audience
	}
	if strings.TrimSpace(meta.SourceSession) != "" {
		merged.SourceSession = strings.TrimSpace(meta.SourceSession)
	}
	if meta.Pinned {
		merged.Pinned = true
	}
	if strings.TrimSpace(meta.ExpiresAt) != "" {
		merged.ExpiresAt = strings.TrimSpace(meta.ExpiresAt)
	}
	if len(meta.Supersedes) > 0 {
		merged.Supersedes = dedupeStrings(append(merged.Supersedes, meta.Supersedes...))
	}
	if strings.TrimSpace(meta.ArchivedAt) != "" {
		merged.ArchivedAt = strings.TrimSpace(meta.ArchivedAt)
	}
	if strings.TrimSpace(meta.ArchiveReason) != "" {
		merged.ArchiveReason = strings.TrimSpace(meta.ArchiveReason)
	}
	if strings.TrimSpace(meta.SupersededBy) != "" {
		merged.SupersededBy = strings.TrimSpace(meta.SupersededBy)
	}

	return FormatFrontmatter(merged, body)
}

// FormatFrontmatter writes the exact metadata and a headerless Markdown body.
func FormatFrontmatter(meta NoteMeta, body string) string {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "scope: %s\n", NormalizeScope(meta.Scope))
	fmt.Fprintf(&b, "kind: %s\n", NormalizeKind(meta.Kind))
	if aliases := dedupeStrings(meta.Aliases); len(aliases) > 0 {
		// JSON strings are also valid YAML flow scalars, including embedded commas.
		data, _ := json.Marshal(aliases)
		fmt.Fprintf(&b, "aliases: %s\n", data)
	}
	if meta.Injection != "" {
		fmt.Fprintf(&b, "injection: %s\n", normalizeInjection(meta.Injection))
	}
	if meta.Audience != "" {
		fmt.Fprintf(&b, "audience: %s\n", normalizeAudience(meta.Audience))
	}
	if meta.Pinned {
		b.WriteString("pinned: true\n")
	}
	if strings.TrimSpace(meta.ExpiresAt) != "" {
		fmt.Fprintf(&b, "expires_at: %s\n", sanitizeSingleLine(meta.ExpiresAt))
	}
	if strings.TrimSpace(meta.SourceSession) != "" {
		fmt.Fprintf(&b, "source_session: %s\n", sanitizeSingleLine(meta.SourceSession))
	}
	if len(meta.Supersedes) > 0 {
		cleanSup := make([]string, 0, len(meta.Supersedes))
		for _, s := range dedupeStrings(meta.Supersedes) {
			if cs := sanitizeSingleLine(s); cs != "" {
				cleanSup = append(cleanSup, cs)
			}
		}
		if len(cleanSup) > 0 {
			fmt.Fprintf(&b, "supersedes: %s\n", strings.Join(cleanSup, ", "))
		}
	}
	if strings.TrimSpace(meta.ArchivedAt) != "" {
		fmt.Fprintf(&b, "archived_at: %s\n", sanitizeSingleLine(meta.ArchivedAt))
	}
	if strings.TrimSpace(meta.ArchiveReason) != "" {
		fmt.Fprintf(&b, "archive_reason: %s\n", sanitizeSingleLine(meta.ArchiveReason))
	}
	if strings.TrimSpace(meta.SupersededBy) != "" {
		fmt.Fprintf(&b, "superseded_by: %s\n", sanitizeSingleLine(meta.SupersededBy))
	}
	b.WriteString("---\n")
	trimmedBody := strings.TrimSpace(body)
	if trimmedBody != "" {
		b.WriteString("\n")
		b.WriteString(trimmedBody)
		b.WriteString("\n")
	}
	return b.String()
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".vault-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func (v *Vault) Upsert(ctx context.Context, topic, content string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.upsertLocked(ctx, topic, content)
}

func (v *Vault) upsertLocked(ctx context.Context, topic, content string) (string, error) {
	clean := sanitizeTopic(topic)
	if clean == "" {
		return "", fmt.Errorf("invalid memory topic %q", topic)
	}
	path := filepath.Join(v.dir, clean+".md")
	if err := writeFileAtomic(path, []byte(content), 0o600); err != nil {
		return "", fmt.Errorf("write vault file: %w", err)
	}
	if v.store != nil {
		if err := v.store.UpsertMemory(ctx, clean, v.zone, content); err != nil {
			return "", err
		}
	}
	return path, nil
}

// UpsertWithMeta writes a Markdown memory note with normalized YAML frontmatter metadata.
func (v *Vault) UpsertWithMeta(ctx context.Context, topic, content string, meta NoteMeta) (string, error) {
	formatted := FormatWithFrontmatter(meta, content)
	return v.Upsert(ctx, topic, formatted)
}

// AppendNote atomically appends appendBlock to an existing topic (or creates it if absent)
// under v.mu so concurrent writers never lose updates and read failures never overwrite files.
// When the topic already exists:
//   - existing scope and kind are preserved;
//   - if explicitScope is non-empty and differs from the existing scope, AppendNote fails closed
//     so an append can never downgrade a corp memory note into general.
func (v *Vault) AppendNote(ctx context.Context, topic, appendBlock, explicitScope, explicitKind, sourceSession string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()

	clean := sanitizeTopic(topic)
	if clean == "" {
		return "", fmt.Errorf("invalid memory topic %q", topic)
	}
	block := strings.TrimSpace(appendBlock)
	if block == "" {
		return "", fmt.Errorf("append content must not be empty")
	}

	path := filepath.Join(v.dir, clean+".md")
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("read existing memory topic %q: %w", clean, err)
	}

	var (
		meta NoteMeta
		body string
	)
	if err == nil {
		var existingBody string
		meta, existingBody = ParseFrontmatter(string(raw))
		existingScope := NormalizeScope(meta.Scope)
		meta.Scope = existingScope
		meta.Kind = InferEffectiveKind(clean, meta.Kind)
		if strings.TrimSpace(explicitScope) != "" {
			wantScope := NormalizeScope(explicitScope)
			if wantScope != existingScope {
				return "", fmt.Errorf("主题 %q 已存在于 %s 分区，追加操作禁止变更为 %s 分区", clean, existingScope, wantScope)
			}
		}
		if strings.TrimSpace(meta.SourceSession) == "" && strings.TrimSpace(sourceSession) != "" {
			meta.SourceSession = strings.TrimSpace(sourceSession)
		}
		trimmedExisting := strings.TrimRight(existingBody, "\n")
		if trimmedExisting != "" {
			body = trimmedExisting + "\n" + block
		} else {
			body = block
		}
	} else {
		scope := ScopeCorp
		if strings.TrimSpace(explicitScope) != "" {
			scope = NormalizeScope(explicitScope)
		}
		meta = NoteMeta{
			Scope:         scope,
			Kind:          InferEffectiveKind(clean, explicitKind),
			SourceSession: strings.TrimSpace(sourceSession),
		}
		body = block
	}

	formatted := FormatFrontmatter(meta, body)
	return v.upsertLocked(ctx, clean, formatted)
}

// UpsertExact writes a Markdown memory note replacing frontmatter fields explicitly (allowing unpinning/clearing expires_at).
func (v *Vault) UpsertExact(ctx context.Context, topic, body string, meta NoteMeta) (string, error) {
	clean := sanitizeTopic(topic)
	if clean == "" {
		return "", fmt.Errorf("invalid memory topic %q", topic)
	}
	meta.Scope = NormalizeScope(meta.Scope)
	meta.Kind = InferEffectiveKind(clean, meta.Kind)
	formatted := FormatFrontmatter(meta, body)
	return v.Upsert(ctx, clean, formatted)
}

// Get retrieves a single active memory note by topic.
func (v *Vault) Get(_ context.Context, topic string) (Note, bool, error) {
	clean := sanitizeTopic(topic)
	if clean == "" {
		return Note{}, false, nil
	}
	path := filepath.Join(v.dir, clean+".md")
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Note{}, false, nil
		}
		return Note{}, false, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Note{}, false, err
	}
	content := string(raw)
	meta, body := ParseFrontmatter(content)
	meta.Kind = InferEffectiveKind(clean, meta.Kind)
	return Note{
		Topic:     clean,
		Content:   content,
		Body:      body,
		Meta:      meta,
		Status:    StatusActive,
		UpdatedAt: info.ModTime().UTC(),
	}, true, nil
}

// GetTopicMeta returns the stored frontmatter metadata for an existing topic on disk,
// or (NoteMeta{}, false, nil) if the topic does not exist yet.
func (v *Vault) GetTopicMeta(ctx context.Context, topic string) (NoteMeta, bool, error) {
	note, ok, err := v.Get(ctx, topic)
	if !ok || err != nil {
		return NoteMeta{}, ok, err
	}
	return note.Meta, true, nil
}

// SnapshotRevision preserves a recoverable backup copy of an active note in .archive/
// before an automated merge/rewrite replaces it, ensuring zero permanent data loss.
func (v *Vault) SnapshotRevision(_ context.Context, topic, reason string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()

	clean := sanitizeTopic(topic)
	if clean == "" {
		return "", fmt.Errorf("invalid memory topic %q", topic)
	}
	srcPath := filepath.Join(v.dir, clean+".md")
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	meta, body := ParseFrontmatter(string(raw))
	meta.Kind = InferEffectiveKind(clean, meta.Kind)
	now := time.Now().UTC()
	meta.ArchivedAt = now.Format(time.RFC3339)
	if strings.TrimSpace(reason) == "" {
		reason = "合并重写前自动备份"
	}
	meta.ArchiveReason = strings.TrimSpace(reason)
	meta.SupersededBy = clean

	snapTopic := v.uniqueArchiveTopicLocked(clean + "-prev-" + now.Format("20060102-150405"))
	snapPath := filepath.Join(v.dir, archiveDirName, snapTopic+".md")
	if err := writeFileAtomic(snapPath, []byte(FormatFrontmatter(meta, body)), 0o600); err != nil {
		return "", fmt.Errorf("write snapshot revision: %w", err)
	}
	return snapTopic, nil
}

func (v *Vault) uniqueArchiveTopicLocked(base string) string {
	archDir := filepath.Join(v.dir, archiveDirName)
	cand := base
	for i := 1; i <= 99; i++ {
		if _, err := os.Stat(filepath.Join(archDir, cand+".md")); os.IsNotExist(err) {
			return cand
		}
		cand = fmt.Sprintf("%s-%d", base, i)
	}
	return fmt.Sprintf("%s-%d", base, time.Now().UTC().UnixNano())
}

// Archive moves an active note into .archive/<topic>.md (reversible) and removes it from active FTS5 search.
// If an older archive with the same slug already exists, it is rotated to a timestamped archive filename
// instead of being overwritten.
func (v *Vault) Archive(ctx context.Context, topic, reason, supersededBy string) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	clean := sanitizeTopic(topic)
	if clean == "" {
		return fmt.Errorf("invalid memory topic %q", topic)
	}
	srcPath := filepath.Join(v.dir, clean+".md")
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		if os.IsNotExist(err) {
			if v.store != nil {
				_ = v.store.DeleteMemory(ctx, clean)
			}
			archivePath := filepath.Join(v.dir, archiveDirName, clean+".md")
			if _, aErr := os.Stat(archivePath); aErr == nil {
				return nil
			}
			return fmt.Errorf("memory topic %q not found", clean)
		}
		return err
	}

	meta, body := ParseFrontmatter(string(raw))
	meta.Kind = InferEffectiveKind(clean, meta.Kind)
	now := time.Now().UTC()
	meta.ArchivedAt = now.Format(time.RFC3339)
	if strings.TrimSpace(reason) != "" {
		meta.ArchiveReason = strings.TrimSpace(reason)
	}
	if strings.TrimSpace(supersededBy) != "" {
		meta.SupersededBy = sanitizeTopic(supersededBy)
	}
	archivedContent := FormatFrontmatter(meta, body)

	archivePath := filepath.Join(v.dir, archiveDirName, clean+".md")
	// Preserve any pre-existing archive under a timestamped backup name rather than overwriting it.
	if _, statErr := os.Stat(archivePath); statErr == nil {
		rotatedTopic := v.uniqueArchiveTopicLocked(clean + "-old-" + now.Format("20060102-150405"))
		rotatedPath := filepath.Join(v.dir, archiveDirName, rotatedTopic+".md")
		_ = os.Rename(archivePath, rotatedPath)
	}
	if err := writeFileAtomic(archivePath, []byte(archivedContent), 0o600); err != nil {
		return fmt.Errorf("write archived memory: %w", err)
	}
	if err := os.Remove(srcPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove active memory after archive: %w", err)
	}
	if v.store != nil {
		if err := v.store.DeleteMemory(ctx, clean); err != nil {
			return err
		}
	}
	return nil
}

// Restore moves an archived note from .archive/<topic>.md back into active vault and re-indexes it in FTS5.
// Refuses to silently overwrite an existing active note with the same topic.
func (v *Vault) Restore(ctx context.Context, topic string) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	clean := sanitizeTopic(topic)
	if clean == "" {
		return fmt.Errorf("invalid memory topic %q", topic)
	}
	activePath := filepath.Join(v.dir, clean+".md")
	if _, err := os.Stat(activePath); err == nil {
		return fmt.Errorf("active memory topic %q already exists; archive or delete it before restoring", clean)
	}
	archivePath := filepath.Join(v.dir, archiveDirName, clean+".md")
	raw, err := os.ReadFile(archivePath)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("archived memory topic %q not found", clean)
		}
		return err
	}

	meta, body := ParseFrontmatter(string(raw))
	meta.Kind = InferEffectiveKind(clean, meta.Kind)
	meta.ArchivedAt = ""
	meta.ArchiveReason = ""
	meta.SupersededBy = ""
	if meta.IsExpired(time.Now().UTC()) {
		meta.ExpiresAt = ""
	}
	restoredContent := FormatFrontmatter(meta, body)

	if _, err := v.upsertLocked(ctx, clean, restoredContent); err != nil {
		return err
	}
	_ = os.Remove(archivePath)
	return nil
}

// Delete removes the targeted memory revision ("active", "archived", or "" for active-first fallback).
func (v *Vault) Delete(ctx context.Context, topic string) error {
	return v.DeleteWithStatus(ctx, topic, "")
}

// DeleteWithStatus deletes strictly the specified representation ("active" or "archived")
// so deleting an archived revision never destroys a live active note with the same slug.
func (v *Vault) DeleteWithStatus(ctx context.Context, topic, status string) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	clean := sanitizeTopic(topic)
	if clean == "" {
		return fmt.Errorf("invalid memory topic %q", topic)
	}
	activePath := filepath.Join(v.dir, clean+".md")
	archivePath := filepath.Join(v.dir, archiveDirName, clean+".md")
	mode := strings.ToLower(strings.TrimSpace(status))

	switch mode {
	case StatusArchived:
		if err := os.Remove(archivePath); err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("archived memory topic %q not found", clean)
			}
			return err
		}
		return nil

	case StatusActive:
		if err := os.Remove(activePath); err != nil {
			if os.IsNotExist(err) {
				if v.store != nil {
					_ = v.store.DeleteMemory(ctx, clean)
				}
				return fmt.Errorf("active memory topic %q not found", clean)
			}
			return err
		}
		if v.store != nil {
			if err := v.store.DeleteMemory(ctx, clean); err != nil {
				return err
			}
		}
		return nil

	default:
		// Legacy default: delete active revision if present; otherwise delete archived revision.
		if err := os.Remove(activePath); err == nil {
			if v.store != nil {
				if dErr := v.store.DeleteMemory(ctx, clean); dErr != nil {
					return dErr
				}
			}
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
		if err := os.Remove(archivePath); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
		if v.store != nil {
			_ = v.store.DeleteMemory(ctx, clean)
		}
		return fmt.Errorf("memory topic %q not found", clean)
	}
}

// SweepExpired archives all non-pinned active semantic notes whose expires_at is before now.
func (v *Vault) SweepExpired(ctx context.Context, now time.Time) ([]string, error) {
	notes, err := v.ListActiveNotes(ctx, 500, false)
	if err != nil {
		return nil, err
	}
	var archived []string
	for _, n := range notes {
		if n.Meta.IsExpired(now) {
			if err := v.Archive(ctx, n.Topic, "TTL expired ("+n.Meta.ExpiresAt+")", ""); err == nil {
				archived = append(archived, n.Topic)
			}
		}
	}
	return archived, nil
}

// ListActiveNotes returns parsed active notes from the Vault, optionally including system kinds.
func (v *Vault) ListActiveNotes(ctx context.Context, limit int, includeSystem bool) ([]Note, error) {
	if limit <= 0 {
		limit = 200
	}
	var hits []store.MemoryHit
	var err error
	if v.store != nil {
		hits, err = v.store.ListMemory(ctx, 500)
	}
	if err != nil || v.store == nil {
		return v.listActiveNotesFromDisk(limit, includeSystem)
	}
	out := make([]Note, 0, min(limit, len(hits)))
	for _, h := range hits {
		meta, body := ParseFrontmatter(h.Content)
		meta.Kind = InferEffectiveKind(h.Topic, meta.Kind)
		if !includeSystem && IsSystemKind(meta.Kind) {
			continue
		}
		out = append(out, Note{
			Topic:     h.Topic,
			Content:   h.Content,
			Body:      body,
			Meta:      meta,
			Status:    StatusActive,
			UpdatedAt: h.UpdatedAt,
		})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (v *Vault) listActiveNotesFromDisk(limit int, includeSystem bool) ([]Note, error) {
	entries, err := os.ReadDir(v.dir)
	if err != nil {
		return nil, err
	}
	var out []Note
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".md") {
			continue
		}
		topic := strings.TrimSuffix(ent.Name(), ".md")
		full := filepath.Join(v.dir, ent.Name())
		raw, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		info, _ := ent.Info()
		upd := time.Now().UTC()
		if info != nil {
			upd = info.ModTime().UTC()
		}
		content := string(raw)
		meta, body := ParseFrontmatter(content)
		meta.Kind = InferEffectiveKind(topic, meta.Kind)
		if !includeSystem && IsSystemKind(meta.Kind) {
			continue
		}
		out = append(out, Note{
			Topic:     topic,
			Content:   content,
			Body:      body,
			Meta:      meta,
			Status:    StatusActive,
			UpdatedAt: upd,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ListArchivedNotes reads archived notes from .archive/ sorted most-recently-archived first.
func (v *Vault) ListArchivedNotes(_ context.Context, limit int) ([]Note, error) {
	if limit <= 0 {
		limit = 200
	}
	archDir := filepath.Join(v.dir, archiveDirName)
	entries, err := os.ReadDir(archDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []Note{}, nil
		}
		return nil, err
	}
	out := make([]Note, 0, len(entries))
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".md") {
			continue
		}
		topic := strings.TrimSuffix(ent.Name(), ".md")
		raw, err := os.ReadFile(filepath.Join(archDir, ent.Name()))
		if err != nil {
			continue
		}
		info, _ := ent.Info()
		upd := time.Now().UTC()
		if info != nil {
			upd = info.ModTime().UTC()
		}
		content := string(raw)
		meta, body := ParseFrontmatter(content)
		meta.Kind = InferEffectiveKind(topic, meta.Kind)
		if meta.ArchivedAt != "" {
			if t, tErr := time.Parse(time.RFC3339, meta.ArchivedAt); tErr == nil {
				upd = t
			}
		}
		out = append(out, Note{
			Topic:     topic,
			Content:   content,
			Body:      body,
			Meta:      meta,
			Status:    StatusArchived,
			UpdatedAt: upd,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (v *Vault) Search(ctx context.Context, query string, limit int) ([]store.MemoryHit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return v.store.ListMemory(ctx, limit)
	}
	hits, err := v.store.SearchMemory(ctx, sanitizeFTSQuery(query), limit)
	if err != nil {
		// Graceful fallback to substring match if FTS syntax is unusual.
		return v.substringSearchFallback(ctx, query, limit)
	}
	if len(hits) == 0 {
		return v.substringSearchFallback(ctx, query, limit)
	}
	return hits, nil
}

func (v *Vault) substringSearchFallback(ctx context.Context, query string, limit int) ([]store.MemoryHit, error) {
	if limit <= 0 {
		limit = 10
	}
	all, err := v.store.ListMemory(ctx, 500)
	if err != nil {
		return nil, err
	}
	terms := tokenizeForMatch(query)
	if len(terms) == 0 {
		return nil, nil
	}
	type scored struct {
		hit   store.MemoryHit
		score int
	}
	var matched []scored
	for _, h := range all {
		hay := strings.ToLower(h.Topic + "\n" + h.Content)
		sc := 0
		for _, term := range terms {
			if strings.Contains(hay, term) {
				sc++
			}
		}
		if sc > 0 {
			matched = append(matched, scored{hit: h, score: sc})
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].score != matched[j].score {
			return matched[i].score > matched[j].score
		}
		return matched[i].hit.UpdatedAt.After(matched[j].hit.UpdatedAt)
	})
	out := make([]store.MemoryHit, 0, min(limit, len(matched)))
	for _, m := range matched {
		out = append(out, m.hit)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// SearchScoped searches the Vault while enforcing visibility scope filtering.
// Corp workers pass ["corp", "general"] (or nil); personal workers pass ["general"] to skip corp notes.
func (v *Vault) SearchScoped(ctx context.Context, query string, limit int, allowedScopes []string) ([]store.MemoryHit, error) {
	if limit <= 0 {
		limit = 10
	}
	query = strings.TrimSpace(query)
	if len(allowedScopes) == 0 || (scopeAllowed(ScopeCorp, allowedScopes) && scopeAllowed(ScopeGeneral, allowedScopes)) {
		return v.Search(ctx, query, limit)
	}

	fetchLimit := limit * 5
	if fetchLimit < 50 {
		fetchLimit = 50
	}
	if fetchLimit > 500 {
		fetchLimit = 500
	}

	raw, err := v.Search(ctx, query, fetchLimit)
	if err != nil {
		return nil, err
	}

	out := make([]store.MemoryHit, 0, min(limit, len(raw)))
	for _, hit := range raw {
		meta, _ := ParseFrontmatter(hit.Content)
		if !scopeAllowed(meta.Scope, allowedScopes) {
			continue
		}
		out = append(out, hit)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// FindRelatedNotes retrieves top-K active semantic notes most relevant to queryText
// (combining FTS5 hits and lexical/CJK bigram overlap) so Dream/Consolidator can read
// full existing note bodies before deciding CREATE vs MERGE_REWRITE vs ARCHIVE.
func (v *Vault) FindRelatedNotes(ctx context.Context, queryText string, allowedScopes []string, limit int) ([]Note, error) {
	if limit <= 0 {
		limit = 10
	}
	all, err := v.ListActiveNotes(ctx, 500, false)
	if err != nil {
		return nil, err
	}
	queryTokens := tokenizeForMatch(queryText)
	queryBigrams := extractCJKAndWordTokens(queryText)

	type scored struct {
		note  Note
		score float64
	}
	var candidates []scored
	for _, n := range all {
		if !scopeAllowed(n.Meta.Scope, allowedScopes) {
			continue
		}
		sc := 0.0
		hayLower := strings.ToLower(n.Topic + " " + n.Body)
		for _, tok := range queryTokens {
			if strings.Contains(hayLower, tok) {
				sc += 2.0
				if strings.Contains(strings.ToLower(n.Topic), tok) {
					sc += 3.0
				}
			}
		}
		if len(queryBigrams) > 0 {
			noteBigrams := extractCJKAndWordTokens(n.Topic + " " + truncateStrRunes(n.Body, 400))
			overlap := 0
			for bg := range noteBigrams {
				if queryBigrams[bg] {
					overlap++
				}
			}
			sc += float64(overlap) * 0.5
		}
		if sc > 0 {
			candidates = append(candidates, scored{note: n, score: sc})
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		return candidates[i].note.UpdatedAt.After(candidates[j].note.UpdatedAt)
	})
	out := make([]Note, 0, min(limit, len(candidates)))
	for _, c := range candidates {
		out = append(out, c.note)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// ListIndex returns lightweight JIT memory index entries filtered by allowedScopes.
// By default this excludes system notes (project/handover); use ListIndexOptions for full control.
func (v *Vault) ListIndex(ctx context.Context, allowedScopes []string) ([]IndexEntry, error) {
	return v.ListIndexFiltered(ctx, allowedScopes, false)
}

// ListIndexFiltered returns prioritized JIT memory index entries filtered by allowedScopes
// and optionally including operational system notes (`project`, `handover`).
func (v *Vault) ListIndexFiltered(ctx context.Context, allowedScopes []string, includeSystem bool) ([]IndexEntry, error) {
	notes, err := v.ListActiveNotes(ctx, 500, includeSystem)
	if err != nil {
		return nil, err
	}
	out := make([]IndexEntry, 0, len(notes))
	for _, n := range notes {
		if !scopeAllowed(n.Meta.Scope, allowedScopes) {
			continue
		}
		out = append(out, IndexEntry{
			Topic:          n.Topic,
			Scope:          n.Meta.Scope,
			Kind:           n.Meta.Kind,
			Pinned:         n.Meta.Pinned,
			ExpiresAt:      n.Meta.ExpiresAt,
			SourceSession:  n.Meta.SourceSession,
			OneLineSummary: extractOneLineSummary(n.Body),
			UpdatedAt:      n.UpdatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		pi, pj := kindPriority(out[i].Kind), kindPriority(out[j].Kind)
		if pi != pj {
			return pi < pj
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out, nil
}

func kindPriority(kind string) int {
	switch NormalizeKind(kind) {
	case KindRule:
		return 0
	case KindPreference:
		return 1
	case KindPitfall:
		return 2
	case KindDecision:
		return 3
	case KindNote, KindConcept, KindWorkflow:
		return 4
	default:
		return 5
	}
}

// RenderIndexMarkdown formats IndexEntry items into a compact Markdown pointer list
// bounded by maxBytes (default DefaultIndexBudgetBytes = 1400).
func RenderIndexMarkdown(entries []IndexEntry, maxBytes int) string {
	if len(entries) == 0 {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = DefaultIndexBudgetBytes
	}
	var b strings.Builder
	for _, e := range entries {
		pin := ""
		if e.Pinned {
			pin = "📌 "
		}
		line := fmt.Sprintf("- %s`%s` [%s/%s]: %s\n", pin, e.Topic, e.Scope, e.Kind, e.OneLineSummary)
		if b.Len()+len(line) > maxBytes {
			break
		}
		b.WriteString(line)
	}
	return strings.TrimSpace(b.String())
}

func (v *Vault) List(ctx context.Context, limit int) ([]store.MemoryHit, error) {
	return v.store.ListMemory(ctx, limit)
}

// SyncFromDisk reconciles disk Markdown files with the SQLite FTS5 mirror:
// upserts all active .md files and prunes ghost SQLite rows removed from disk.
func (v *Vault) SyncFromDisk(ctx context.Context) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	entries, err := os.ReadDir(v.dir)
	if err != nil {
		return err
	}
	present := make(map[string]bool, len(entries))
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(v.dir, ent.Name()))
		if err != nil {
			continue
		}
		topic := strings.TrimSuffix(ent.Name(), ".md")
		present[topic] = true
		if v.store != nil {
			_ = v.store.UpsertMemory(ctx, topic, v.zone, string(raw))
		}
	}
	if v.store != nil {
		if existing, err := v.store.ListMemoryTopics(ctx); err == nil {
			for _, topic := range existing {
				if !present[topic] {
					_ = v.store.DeleteMemory(ctx, topic)
				}
			}
		}
	}
	return nil
}

func scopeAllowed(noteScope string, allowedScopes []string) bool {
	if len(allowedScopes) == 0 {
		return true
	}
	want := NormalizeScope(noteScope)
	for _, s := range allowedScopes {
		trimmed := strings.TrimSpace(s)
		if trimmed == "*" || strings.EqualFold(trimmed, "all") || strings.EqualFold(trimmed, want) {
			return true
		}
	}
	return false
}

func extractOneLineSummary(body string) string {
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	for _, line := range strings.Split(normalized, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "```") || s == "---" || s == "***" || s == "===" {
			continue
		}
		s = strings.TrimLeft(s, "#> ")
		for _, prefix := range []string{"- ", "* ", "• "} {
			if strings.HasPrefix(s, prefix) {
				s = strings.TrimSpace(strings.TrimPrefix(s, prefix))
				break
			}
		}
		s = strings.Join(strings.Fields(s), " ")
		if s == "" {
			continue
		}
		r := []rune(s)
		if len(r) > 96 {
			return string(r[:96]) + "..."
		}
		return s
	}
	return ""
}

func sanitizeTopic(topic string) string {
	s := strings.TrimSpace(topic)
	s = strings.TrimSuffix(s, ".md")
	s = safeTopicRe.ReplaceAllString(s, "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	return strings.Trim(s, "-_")
}

func sanitizeSingleLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func parseCSVList(raw string) []string {
	raw = strings.Trim(strings.TrimSpace(raw), "[]")
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.Trim(strings.TrimSpace(p), `"'`)
		if p != "" {
			out = append(out, p)
		}
	}
	return dedupeStrings(out)
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func sanitizeFTSQuery(q string) string {
	tokens := tokenizeForMatch(q)
	if len(tokens) == 0 {
		return `""`
	}
	quoted := make([]string, 0, len(tokens))
	for _, t := range tokens {
		t = strings.ReplaceAll(t, `"`, "")
		if t != "" {
			quoted = append(quoted, `"`+t+`"`)
		}
	}
	if len(quoted) == 0 {
		return `""`
	}
	return strings.Join(quoted, " OR ")
}

func tokenizeForMatch(s string) []string {
	var out []string
	seen := map[string]bool{}
	var cur strings.Builder
	flush := func() {
		tok := strings.ToLower(strings.TrimSpace(cur.String()))
		cur.Reset()
		if len([]rune(tok)) >= 2 && !seen[tok] {
			seen[tok] = true
			out = append(out, tok)
		}
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	if len(out) > 24 {
		out = out[:24]
	}
	return out
}

func extractCJKAndWordTokens(s string) map[string]bool {
	res := make(map[string]bool)
	for _, tok := range tokenizeForMatch(s) {
		res[tok] = true
	}
	var han []rune
	flushHan := func() {
		for i := 0; i+1 < len(han); i++ {
			res[string(han[i:i+2])] = true
		}
		han = han[:0]
	}
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			han = append(han, r)
		} else if len(han) > 0 {
			flushHan()
		}
	}
	flushHan()
	return res
}

func truncateStrRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}
