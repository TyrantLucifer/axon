package command

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/TyrantLucifer/axon/internal/core"
)

var canonicalSlugRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

type snapshot struct {
	entries      []*Entry
	byName       map[string]*Entry
	bySlashAlias map[string]*Entry
	byBareAlias  map[string]*Entry
	slashAliases []string // sorted longest-first for deterministic prefix matching
	bareAliases  []string // sorted longest-first
}

// Registry is an immutable-snapshot command registry & dispatcher.
type Registry struct {
	mu   sync.RWMutex
	snap *snapshot
}

// NewRegistry creates an empty command registry.
func NewRegistry() *Registry {
	return &Registry{
		snap: &snapshot{
			byName:       make(map[string]*Entry),
			bySlashAlias: make(map[string]*Entry),
			byBareAlias:  make(map[string]*Entry),
		},
	}
}

// RegisterQuery registers a synchronous query/lightweight command with a single handler function.
func (r *Registry) RegisterQuery(spec Spec, fn QueryHandler) error {
	return r.Register(Entry{
		Spec: spec,
		Plan: func(req Request, inv Invocation) (Plan, MatchStatus, string, string) {
			return Plan{
				Mode:              ModeSync,
				Command:           spec.Name,
				Action:            spec.Name + ".query",
				TargetAudience:    ComputeOutputAudience(spec, req, inv),
				NeedsGroupContext: spec.NeedsGroupContext && req.Meta.Principal.Origin.IsSharedGroup(),
				Summary:           spec.Summary,
			}, MatchMatched, "", ""
		},
		Execute: func(ctx context.Context, req Request, inv Invocation, _ Plan) (Result, error) {
			return fn(ctx, req, inv)
		},
	})
}

// RegisterPlanner registers a command whose execution mode, validation, or runtime checks depend on arguments.
func (r *Registry) RegisterPlanner(spec Spec, planFn Planner, execFn Executor) error {
	return r.Register(Entry{
		Spec:    spec,
		Plan:    planFn,
		Execute: execFn,
	})
}

// Register adds a command entry into a new immutable snapshot, rejecting invalid slugs or collisions.
func (r *Registry) Register(entry Entry) error {
	name := strings.ToLower(strings.TrimSpace(entry.Spec.Name))
	if !canonicalSlugRe.MatchString(name) {
		return fmt.Errorf("invalid command name %q: must match %s", entry.Spec.Name, canonicalSlugRe.String())
	}
	if entry.Plan == nil || entry.Execute == nil {
		return fmt.Errorf("command %q requires both Plan and Execute handlers", name)
	}
	entry.Spec.Name = name

	r.mu.Lock()
	defer r.mu.Unlock()

	cur := r.snap
	next := &snapshot{
		entries:      append([]*Entry(nil), cur.entries...),
		byName:       make(map[string]*Entry, len(cur.byName)+1),
		bySlashAlias: make(map[string]*Entry, len(cur.bySlashAlias)+len(entry.Spec.Aliases)+1),
		byBareAlias:  make(map[string]*Entry, len(cur.byBareAlias)+len(entry.Spec.BareAliases)),
	}
	for k, v := range cur.byName {
		next.byName[k] = v
	}
	for k, v := range cur.bySlashAlias {
		next.bySlashAlias[k] = v
	}
	for k, v := range cur.byBareAlias {
		next.byBareAlias[k] = v
	}

	if _, exists := next.byName[name]; exists {
		return fmt.Errorf("duplicate command name %q", name)
	}

	eCopy := entry
	ePtr := &eCopy

	slashKeys := append([]string{name}, entry.Spec.Aliases...)
	for _, alias := range slashKeys {
		key := strings.ToLower(strings.TrimSpace(strings.TrimLeft(alias, "/")))
		if key == "" {
			continue
		}
		if prev, exists := next.bySlashAlias[key]; exists && prev.Spec.Name != name {
			return fmt.Errorf("slash alias %q conflicts with existing command %q", key, prev.Spec.Name)
		}
		next.bySlashAlias[key] = ePtr
	}

	for _, bare := range entry.Spec.BareAliases {
		key := strings.ToLower(strings.TrimSpace(bare))
		if key == "" {
			continue
		}
		if prev, exists := next.byBareAlias[key]; exists && prev.Spec.Name != name {
			return fmt.Errorf("bare alias %q conflicts with existing command %q", key, prev.Spec.Name)
		}
		next.byBareAlias[key] = ePtr
	}

	next.byName[name] = ePtr
	next.entries = append(next.entries, ePtr)
	next.slashAliases = sortedByLenDesc(next.bySlashAlias)
	next.bareAliases = sortedByLenDesc(next.byBareAlias)
	r.snap = next
	return nil
}

// ReplaceCustomEntries atomically swaps all IsCustom=true entries in a brand-new immutable
// snapshot while strictly preserving built-in commands and rejecting collisions against
// built-ins or dynamic reserved names (presets/workers). Returns human-readable conflict warnings.
func (r *Registry) ReplaceCustomEntries(customEntries []Entry, reservedNames map[string]bool) []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	cur := r.snap
	next := &snapshot{
		byName:       make(map[string]*Entry, len(cur.byName)+len(customEntries)),
		bySlashAlias: make(map[string]*Entry, len(cur.bySlashAlias)+len(customEntries)*2),
		byBareAlias:  make(map[string]*Entry, len(cur.byBareAlias)),
	}

	// 1. Copy all non-custom built-in entries verbatim (highest priority).
	for _, e := range cur.entries {
		if e.IsCustom {
			continue
		}
		next.entries = append(next.entries, e)
		next.byName[e.Spec.Name] = e
		for _, alias := range append([]string{e.Spec.Name}, e.Spec.Aliases...) {
			key := strings.ToLower(strings.TrimSpace(strings.TrimLeft(alias, "/")))
			if key != "" {
				next.bySlashAlias[key] = e
			}
		}
		for _, bare := range e.Spec.BareAliases {
			key := strings.ToLower(strings.TrimSpace(bare))
			if key != "" {
				next.byBareAlias[key] = e
			}
		}
	}

	// 2. Attach conflict-free custom entries; colliding top-level shortcuts are skipped with a warning
	//    while remaining callable via `/run <name>` and `/axon run <name>`.
	var warnings []string
	for _, raw := range customEntries {
		name := strings.ToLower(strings.TrimSpace(raw.Spec.Name))
		if !canonicalSlugRe.MatchString(name) || raw.Plan == nil || raw.Execute == nil {
			warnings = append(warnings, fmt.Sprintf("跳过非法自定义命令 %q", raw.Spec.Name))
			continue
		}
		raw.Spec.Name = name
		raw.IsCustom = true
		if _, exists := next.byName[name]; exists || reservedNames[name] {
			warnings = append(warnings, fmt.Sprintf("自定义命令 /%s 与内置命令或实体冲突，已禁用顶层快捷方式（仍可用 /run %s 调用）", name, name))
			continue
		}
		if prev, exists := next.bySlashAlias[name]; exists {
			warnings = append(warnings, fmt.Sprintf("自定义命令 /%s 与 /%s 别名冲突，已禁用顶层快捷方式（仍可用 /run %s 调用）", name, prev.Spec.Name, name))
			continue
		}
		eCopy := raw
		ePtr := &eCopy
		next.byName[name] = ePtr
		next.bySlashAlias[name] = ePtr
		for _, alias := range raw.Spec.Aliases {
			key := strings.ToLower(strings.TrimSpace(strings.TrimLeft(alias, "/")))
			if key == "" || key == name {
				continue
			}
			if _, exists := next.bySlashAlias[key]; exists || reservedNames[key] {
				warnings = append(warnings, fmt.Sprintf("自定义命令 /%s 的别名 /%s 冲突，已忽略该别名", name, key))
				continue
			}
			next.bySlashAlias[key] = ePtr
		}
		next.entries = append(next.entries, ePtr)
	}

	next.slashAliases = sortedByLenDesc(next.bySlashAlias)
	next.bareAliases = sortedByLenDesc(next.byBareAlias)
	r.snap = next
	return warnings
}

func sortedByLenDesc(m map[string]*Entry) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	return keys
}

func (r *Registry) currentSnapshot() *snapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.snap
}

// Resolve parses rawText against the immutable registry snapshot, evaluates policy/flags,
// and produces a side-effect-free Resolution (never performing network/DB/context-fetch I/O).
func (r *Registry) Resolve(req Request, rawText string) Resolution {
	clean, escaped := CheckEscape(rawText)
	if escaped {
		return Resolution{
			Status: MatchNoMatch,
			Invocation: Invocation{
				Raw:       rawText,
				Escaped:   true,
				CleanText: clean,
			},
		}
	}
	if clean == "" {
		return Resolution{Status: MatchNoMatch}
	}

	snap := r.currentSnapshot()
	entry, inv, matched := r.matchEntry(snap, req, clean)
	if !matched || entry == nil {
		return Resolution{Status: MatchNoMatch}
	}
	inv.Raw = rawText

	// Enforce structural guard for /axon <subcmd> commands that require a subcommand or flag
	// so natural language like "/axon case 分析一下刚才的问题" cleanly falls through as NoMatch.
	if inv.ViaAxonPrefix && entry.Spec.RequireStructInAxon {
		if !hasValidSubcommandOrFlagLead(entry.Spec, inv.Args) {
			return Resolution{Status: MatchNoMatch}
		}
	}

	specCopy := entry.Spec

	// Policy & authorization check (fail-closed -> MatchDenied, never falls back to Prompt).
	if ok, code, reason := EvaluateAccess(entry.Spec, req, inv); !ok {
		return Resolution{
			Status:     MatchDenied,
			Spec:       &specCopy,
			Invocation: inv,
			ErrorCode:  code,
			Message:    reason,
		}
	}

	// Parse typed flags and optional subcommand (syntax errors -> MatchInvalid, never falls back to Prompt).
	if len(entry.Spec.Flags) > 0 || len(entry.Spec.Subcommands) > 0 {
		subcmd, flags, pos, err := ParseFlags(entry.Spec, inv.Args)
		if err != nil {
			return Resolution{
				Status:     MatchInvalid,
				Spec:       &specCopy,
				Invocation: inv,
				ErrorCode:  "INVALID_ARGS",
				Message:    err.Error(),
			}
		}
		inv.Subcommand = subcmd
		inv.Flags = flags
		inv.Args = pos
	}

	plan, status, code, msg := entry.Plan(req, inv)
	if status == MatchNoMatch {
		return Resolution{Status: MatchNoMatch}
	}
	if status != MatchMatched {
		return Resolution{
			Status:     status,
			Spec:       &specCopy,
			Invocation: inv,
			ErrorCode:  code,
			Message:    msg,
		}
	}
	// Guarantee output audience is always narrowed to policy bounds.
	policyAud := ComputeOutputAudience(entry.Spec, req, inv)
	plan.TargetAudience = core.NarrowAudience(plan.TargetAudience, policyAud)
	if plan.Command == "" {
		plan.Command = entry.Spec.Name
	}

	return Resolution{
		Status:     MatchMatched,
		Spec:       &specCopy,
		Invocation: inv,
		Plan:       &plan,
	}
}

// Execute resolves and runs a command, returning a structured Result.
// Only Status == MatchNoMatch should be treated by callers as normal LLM prompt text.
func (r *Registry) Execute(ctx context.Context, req Request, rawText string) Result {
	res := r.Resolve(req, rawText)
	if res.Status == MatchNoMatch {
		return Result{
			Status:    MatchNoMatch,
			Escaped:   res.Invocation.Escaped,
			CleanText: res.Invocation.CleanText,
		}
	}
	if res.Status != MatchMatched || res.Spec == nil || res.Plan == nil {
		return Result{
			Status:    res.Status,
			Command:   res.Invocation.CommandName,
			ErrorCode: res.ErrorCode,
			Message:   res.Message,
			Text:      res.Message,
		}
	}

	snap := r.currentSnapshot()
	entry := snap.byName[res.Spec.Name]
	if entry == nil {
		return Result{
			Status:    MatchInvalid,
			Command:   res.Spec.Name,
			ErrorCode: "COMMAND_UNAVAILABLE",
			Message:   "命令暂不可用",
			Text:      "命令暂不可用",
		}
	}

	out, err := entry.Execute(ctx, req, res.Invocation, *res.Plan)
	if err != nil {
		return Result{
			Status:         MatchInvalid,
			Command:        res.Spec.Name,
			Plan:           res.Plan,
			OutputAudience: res.Plan.TargetAudience,
			ErrorCode:      "EXECUTION_ERROR",
			Message:        err.Error(),
			Text:           err.Error(),
		}
	}
	if out.Status == MatchNoMatch {
		out.Status = MatchMatched
	}
	out.Command = res.Spec.Name
	if out.Plan == nil {
		out.Plan = res.Plan
	}
	out.OutputAudience = core.NarrowAudience(out.OutputAudience, res.Plan.TargetAudience)
	return out
}

func (r *Registry) matchEntry(snap *snapshot, req Request, clean string) (*Entry, Invocation, bool) {
	norm := NormalizeLeadingSlash(clean)

	// 1. Check `/axon <subcmd> ...` envelope first.
	if inner, envFlags, isAxon := unwrapAxonEnvelopeWithFlags(norm); isAxon && inner != "" {
		// Never steal `/axon @target` (reserved for preset/worker/super targeting).
		if !strings.HasPrefix(inner, "@") {
			// Try slash-registered aliases (without leading slash inside `/axon <subcmd>`).
			if e, inv, ok := matchSlashCandidate(snap, inner, true); ok {
				inv.ViaAxonPrefix = true
				if inv.ReplyOverride == "" {
					inv.ReplyOverride = envFlags.ReplyOverride
				}
				if inv.ReplyIdentity == "" {
					inv.ReplyIdentity = envFlags.ReplyIdentity
				}
				if envFlags.ConfirmReply {
					inv.ConfirmReply = true
				}
				return e, inv, true
			}
		}
		return nil, Invocation{}, false
	}

	// 2. Direct `/<cmd>` invocation.
	if strings.HasPrefix(norm, "/") {
		body := norm[1:]
		if body == "" {
			return nil, Invocation{}, false
		}
		// Reject filesystem paths like `/usr/local/bin` or `/api/v1/sessions`
		// unless a registered punctuation-separated command matches before any path slash (e.g. `/todo:https://...`).
		firstTok, _ := splitFirstWhitespaceToken(body)
		if e, inv, ok := matchSlashCandidate(snap, body, false); ok {
			return e, inv, true
		}
		if strings.ContainsAny(firstTok, `/\`) {
			return nil, Invocation{}, false
		}
		return nil, Invocation{}, false
	}

	// 3. Bare non-slash aliases (e.g. `待办：xxx`, `我的待办`) are restricted to DM/workspace/web/cli
	//    and never fire in shared coworker groups to avoid hijacking casual chat.
	if req.Meta.Principal.Origin.IsSharedGroup() {
		return nil, Invocation{}, false
	}
	for _, alias := range snap.bareAliases {
		entry := snap.byBareAlias[alias]
		if entry == nil {
			continue
		}
		if rest, override, ok := matchLeadingAlias(clean, alias, entry.Spec.AllowPunctuationSep); ok {
			return entry, Invocation{
				CommandName:   entry.Spec.Name,
				RawToken:      alias,
				BareTrigger:   true,
				ReplyOverride: override,
				Args:          rest,
			}, true
		}
	}
	return nil, Invocation{}, false
}

func matchSlashCandidate(snap *snapshot, body string, viaAxon bool) (*Entry, Invocation, bool) {
	for _, alias := range snap.slashAliases {
		entry := snap.bySlashAlias[alias]
		if entry == nil {
			continue
		}
		if viaAxon && !entry.Spec.AllowInAxonPrefix {
			continue
		}
		rest, override, ok := matchLeadingAlias(body, alias, entry.Spec.AllowPunctuationSep)
		if !ok {
			continue
		}
		// Guard against paths like "/todo/foo" unless the separator was an explicit punctuation sep (e.g. "/todo:https://...").
		if len(body) > len(alias) && (body[len(alias)] == '/' || body[len(alias)] == '\\') {
			continue
		}
		rest, flagTF := stripLeadingTransportFlagsFull(rest)
		if flagTF.ReplyOverride != "" {
			override = flagTF.ReplyOverride
		}
		return entry, Invocation{
			CommandName:   entry.Spec.Name,
			RawToken:      "/" + alias,
			ReplyOverride: override,
			ReplyIdentity: flagTF.ReplyIdentity,
			ConfirmReply:  flagTF.ConfirmReply,
			Args:          rest,
		}, true
	}
	return nil, Invocation{}, false
}

func hasValidSubcommandOrFlagLead(spec Spec, rawArgs string) bool {
	s := strings.TrimSpace(rawArgs)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "-") {
		return true
	}
	tok, _ := splitFirstWhitespaceToken(s)
	for _, sc := range spec.Subcommands {
		if strings.EqualFold(tok, sc) {
			return true
		}
	}
	return false
}
