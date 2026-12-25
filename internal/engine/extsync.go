package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/store"
	"github.com/TyrantLucifer/axon/internal/surface"
	"github.com/TyrantLucifer/axon/internal/worker"
	"github.com/TyrantLucifer/axon/internal/worker/importer"
)

func (m *Manager) ListExternalSessions(ctx context.Context, limit int, query string) ([]surface.ExternalSession, error) {
	res, err := m.ListExternalSessionsFiltered(ctx, limit, 0, query, "", "")
	if err != nil {
		return nil, err
	}
	return res.Sessions, nil
}

func (m *Manager) ListExternalSessionsFiltered(ctx context.Context, limit, offset int, query, adapterFilter, sourceHostFilter string) (surface.ExternalSessionListResult, error) {
	if offset < 0 {
		offset = 0
	}
	query = strings.TrimSpace(query)
	adapterFilter = strings.ToLower(strings.TrimSpace(adapterFilter))
	if adapterFilter == "all" {
		adapterFilter = ""
	}
	sourceHostFilter = strings.ToLower(strings.TrimSpace(sourceHostFilter))
	if sourceHostFilter == "all" {
		sourceHostFilter = ""
	}

	// Discover the full corpus (stat-only, fast) so per-device counts are exact and
	// filtering by device/adapter never starves behind another machine's recent logs.
	metas, err := m.importers.DiscoverAll(ctx, 0)
	if err != nil {
		return surface.ExternalSessionListResult{}, err
	}

	type hostIdentity struct {
		label   string
		nodeID  string
		isLocal bool
	}
	hostIdentities := map[string]hostIdentity{
		"cloud": {label: "云端本机", nodeID: "local", isLocal: true},
	}
	if nodes, nErr := m.ListNodes(ctx); nErr == nil {
		for _, n := range nodes {
			if n.IsLocal {
				lbl := strings.TrimSpace(n.Name)
				if lbl == "" {
					lbl = "云端本机"
				}
				hostIdentities["cloud"] = hostIdentity{label: lbl, nodeID: n.ID, isLocal: true}
				continue
			}
			ident := hostIdentity{label: strings.TrimSpace(n.Name), nodeID: n.ID}
			if ident.label == "" {
				ident.label = n.Hostname
			}
			if ident.label == "" {
				ident.label = n.ID
			}
			candidates := []string{
				strings.ToLower(strings.TrimSpace(n.ID)),
				sanitizeSegment(n.Name, ""),
				sanitizeSegment(n.Hostname, ""),
			}
			if n.SyncStatus != nil && strings.TrimSpace(n.SyncStatus.SourceHost) != "" {
				candidates = append(candidates, sanitizeSegment(n.SyncStatus.SourceHost, ""))
			}
			for _, c := range candidates {
				if c != "" && c != "cloud" {
					hostIdentities[c] = ident
				}
			}
		}
	}
	resolveHost := func(raw string) (host string, ident hostIdentity) {
		host = strings.ToLower(strings.TrimSpace(raw))
		if host == "" {
			host = "cloud"
		}
		if id, ok := hostIdentities[host]; ok {
			return host, id
		}
		if host == "mac" {
			return host, hostIdentity{label: "mac (历史迁移)"}
		}
		return host, hostIdentity{label: host}
	}

	// Aggregate exact per-device counts across the full corpus before applying device/adapter/limit filters.
	sourceCounts := make(map[string]int)
	for _, meta := range metas {
		h, _ := resolveHost(meta.SourceHost)
		sourceCounts[h]++
	}
	sources := make([]surface.ExternalSessionSource, 0, len(sourceCounts))
	for h, cnt := range sourceCounts {
		_, ident := resolveHost(h)
		sources = append(sources, surface.ExternalSessionSource{
			Host:    h,
			Label:   ident.label,
			NodeID:  ident.nodeID,
			IsLocal: ident.isLocal,
			Count:   cnt,
		})
	}
	sort.Slice(sources, func(i, j int) bool {
		if sources[i].IsLocal != sources[j].IsLocal {
			return sources[i].IsLocal
		}
		iHasNode := sources[i].NodeID != ""
		jHasNode := sources[j].NodeID != ""
		if iHasNode != jHasNode {
			return iHasNode
		}
		if sources[i].Count != sources[j].Count {
			return sources[i].Count > sources[j].Count
		}
		return sources[i].Label < sources[j].Label
	})

	if len(metas) == 0 {
		return surface.ExternalSessionListResult{
			Sessions: []surface.ExternalSession{},
			Sources:  sources,
			Total:    0,
		}, nil
	}

	// Pre-filter by adapter & source_host so summary lookup and limit apply strictly to the selected slice.
	filteredMetas := make([]worker.ExternalSessionMeta, 0, len(metas))
	for _, meta := range metas {
		if adapterFilter != "" && strings.ToLower(meta.AdapterName) != adapterFilter {
			continue
		}
		h, _ := resolveHost(meta.SourceHost)
		if sourceHostFilter != "" {
			if sourceHostFilter == "local" {
				if h == "cloud" {
					continue
				}
			} else if h != sourceHostFilter {
				continue
			}
		}
		filteredMetas = append(filteredMetas, meta)
	}
	if len(filteredMetas) == 0 {
		return surface.ExternalSessionListResult{
			Sessions: []surface.ExternalSession{},
			Sources:  sources,
			Total:    0,
		}, nil
	}

	// When no text query is given, filteredMetas is already sorted newest-first so we can
	// slice the requested [offset : offset+limit] window directly (limit <= 0 means ALL).
	activeMetas := filteredMetas
	if query == "" {
		if offset >= len(filteredMetas) {
			return surface.ExternalSessionListResult{
				Sessions: []surface.ExternalSession{},
				Sources:  sources,
				Total:    len(filteredMetas),
			}, nil
		}
		end := len(filteredMetas)
		if limit > 0 && offset+limit < end {
			end = offset + limit
		}
		activeMetas = filteredMetas[offset:end]
	}

	keys := make([]string, len(activeMetas))
	for i, meta := range activeMetas {
		keys[i] = fmt.Sprintf("ext:%s:%s", meta.AdapterName, meta.ExternalID)
	}
	indexedMap, _ := m.store.GetSummariesByIDs(ctx, keys)
	projects, _ := m.store.ListProjects(ctx)
	normProjects := precomputeNormalizedProjects(projects)
	workdirMatchCache := make(map[string]*core.Project, 64)

	// Mark already-adopted sessions (both cloud native IDs and local-migrated external_key)
	// so history UI shows "已认领" and re-importing upserts cleanly in place.
	adoptedExtKeys, adoptedNative, sErr := m.store.ListAdoptedExternalKeys(ctx)
	if sErr != nil {
		adoptedExtKeys = make(map[string]bool)
		adoptedNative = make(map[string]bool)
	}

	queryTerms := strings.Fields(strings.ToLower(query))
	outCap := len(activeMetas)
	if limit > 0 && limit < outCap {
		outCap = limit
	}
	out := make([]surface.ExternalSession, 0, outCap)
	lazyParsed := 0
	const maxLazyParsePerRequest = 25
	totalMatched := 0

	for i, meta := range activeMetas {
		key := keys[i]
		hit, ok := indexedMap[key]
		if !ok && lazyParsed < maxLazyParsePerRequest {
			lazyParsed++
			parsedTitle, parsedSummary, parsedWorkdir, parseErr := importer.ParseSummaryFast(meta.AdapterName, meta.SourcePath)
			if parseErr == nil {
				hit = store.SummaryHit{
					SessionID: key,
					Title:     parsedTitle,
					Summary:   parsedSummary,
					Workdir:   parsedWorkdir,
				}
				_ = m.store.UpsertSummaryWithWorkdir(ctx, key, parsedTitle, m.defaultZone, parsedSummary, parsedWorkdir)
				ok = true
			}
		}

		title := meta.Title
		rawSummary := ""
		workdir := ""
		if ok {
			if strings.TrimSpace(hit.Title) != "" {
				title = hit.Title
			}
			rawSummary = hit.Summary
			workdir = hit.Workdir
		}
		if workdir == "" {
			workdir = importer.InferWorkdirFromPath(meta.AdapterName, meta.SourcePath)
		}
		projectHint := importer.ProjectHintFromWorkdir(workdir)
		var matchedProj *core.Project
		if workdir != "" {
			var cached bool
			if matchedProj, cached = workdirMatchCache[workdir]; !cached {
				matchedProj = matchProjectByWorkdirFast(normProjects, workdir)
				workdirMatchCache[workdir] = matchedProj
			}
		}
		matchedID, matchedName := "", ""
		if matchedProj != nil {
			matchedID = matchedProj.ID
			matchedName = matchedProj.Name
		}

		sourceHost, ident := resolveHost(meta.SourceHost)

		if len(queryTerms) > 0 {
			projectFields := []string{matchedName, projectHint, workdir, meta.SourcePath}
			allFields := []string{
				meta.AdapterName,
				meta.ExternalID,
				sourceHost,
				ident.label,
				title,
				rawSummary,
				workdir,
				projectHint,
				matchedName,
				meta.SourcePath,
			}
			matched := true
			for _, term := range queryTerms {
				if !matchesAnyField(allFields, projectFields, term) {
					matched = false
					break
				}
			}
			if !matched {
				continue
			}
		}

		matchIdx := totalMatched
		totalMatched++
		if query != "" && matchIdx < offset {
			continue
		}
		if limit > 0 && len(out) >= limit {
			if query == "" {
				break
			}
			continue
		}
		out = append(out, surface.ExternalSession{
			AdapterName:        meta.AdapterName,
			ExternalID:         meta.ExternalID,
			Title:              title,
			Summary:            compactSummary(rawSummary, title, 180),
			Workdir:            workdir,
			ProjectHint:        projectHint,
			MatchedProjectID:   matchedID,
			MatchedProjectName: matchedName,
			SourceHost:         sourceHost,
			SourceLabel:        ident.label,
			SourceNodeID:       ident.nodeID,
			AlreadyAdopted:     adoptedExtKeys[meta.AdapterName+":"+meta.ExternalID] || adoptedNative[meta.ExternalID],
			SourcePath:         meta.SourcePath,
			UpdatedAt:          meta.UpdatedAt.Format(time.RFC3339),
		})
	}
	if query == "" {
		totalMatched = len(filteredMetas)
	}
	return surface.ExternalSessionListResult{
		Sessions: out,
		Sources:  sources,
		Total:    totalMatched,
	}, nil
}

// AdoptExternalSession converts an existing Codex/Claude/Pi/Gemini history file into a live CanonicalSession.
func (m *Manager) AdoptExternalSession(ctx context.Context, adapterName, externalID, sourcePath string) (core.Session, error) {
	sess, _, err := m.adoptExternalSessionInternal(ctx, adapterName, externalID, sourcePath, "", true)
	return sess, err
}

func (m *Manager) adoptExternalSessionInternal(ctx context.Context, adapterName, externalID, sourcePath, sourceHost string, clearDismissal bool) (core.Session, bool, error) {
	if sourcePath == "" {
		metas, err := m.importers.DiscoverAll(ctx, 500)
		if err != nil {
			return core.Session{}, false, err
		}
		for _, meta := range metas {
			if meta.AdapterName == adapterName && meta.ExternalID == externalID {
				sourcePath = meta.SourcePath
				if sourceHost == "" {
					sourceHost = meta.SourceHost
				}
				break
			}
		}
	}
	if sourcePath == "" {
		return core.Session{}, false, fmt.Errorf("external session %s/%s not found", adapterName, externalID)
	}
	if strings.TrimSpace(sourceHost) == "" {
		sourceHost = m.inferOriginHostFromPath(sourcePath)
	} else {
		sourceHost = strings.ToLower(strings.TrimSpace(sourceHost))
	}

	events, title, summary, workdir, firstTS, lastTS, err := importer.ParseFileWithTimes(adapterName, sourcePath, 2000)
	if err != nil {
		return core.Session{}, false, err
	}

	// Derive true conversation timestamps from the imported log (falling back to file mtime,
	// and only to now if neither is available) so adopting or re-syncing historical sessions
	// never stamps them with upload time and pushes active/running sessions down the sidebar.
	now := time.Now().UTC()
	var fileModTime time.Time
	if fi, statErr := os.Stat(sourcePath); statErr == nil && !fi.ModTime().IsZero() {
		fileModTime = fi.ModTime().UTC()
	}
	importedUpdatedAt := lastTS
	if importedUpdatedAt.IsZero() {
		importedUpdatedAt = firstTS
	}
	if importedUpdatedAt.IsZero() {
		importedUpdatedAt = fileModTime
	}
	importedCreatedAt := firstTS
	if importedCreatedAt.IsZero() || (!importedUpdatedAt.IsZero() && importedCreatedAt.After(importedUpdatedAt)) {
		importedCreatedAt = importedUpdatedAt
	}

	// If the file came from a local machine migration (`<dataDir>/imported/...`), map Mac repo path
	// to its cloud counterpart if present, and ALWAYS seed handoff context (NativeSessionID = "")
	// so cloud workers can seamlessly continue the conversation without "session not found".
	importedRoot := filepath.Clean(filepath.Join(m.dataDir, "imported"))
	isLocalMigrated := strings.HasPrefix(filepath.Clean(sourcePath), importedRoot+string(filepath.Separator))
	if isLocalMigrated {
		workdir = mapLocalWorkdirToCloud(workdir)
	}

	// If the original adapter isn't registered (e.g. claude), fall back cleanly to default interactive worker.
	targetWorker := adapterName
	nativeID := externalID
	if _, err := m.getAdapter(targetWorker); err != nil {
		dec, rErr := m.router.Resolve(ctx, core.RouteRequest{Zone: m.defaultZone})
		if rErr != nil {
			return core.Session{}, false, rErr
		}
		targetWorker = dec.WorkerName
		nativeID = ""
	}
	if isLocalMigrated {
		nativeID = ""
	}

	extKey := ""
	if adapterName != "" && externalID != "" {
		extKey = adapterName + ":" + externalID
	}
	if clearDismissal && extKey != "" {
		_ = m.store.ClearDismissedExternalKey(ctx, extKey)
	}

	firstUserMsg := resolveFirstUserMessage(events)
	msgCount := len(events)

	// Idempotent Upsert: if this external session was already adopted, update it in place
	// (refreshing imported turns while preserving project assignment and Axon-native follow-ups).
	if extKey != "" || externalID != "" {
		if existing, findErr := m.store.FindSessionByExternal(ctx, extKey, externalID); findErr == nil {
			// If matched ONLY via native_session_id on an Axon-native session (ExternalKey == ""),
			// Axon already owns its canonical events.jsonl natively: never inject duplicate imported:* events.
			if existing.ExternalKey == "" {
				return existing, false, nil
			}
			slot, sErr := m.getOrCreateSlot(existing.ID)
			if sErr != nil {
				return core.Session{}, false, sErr
			}
			prevEvents, _ := slot.log.Replay(0)
			for i := range events {
				events[i].SessionID = existing.ID
			}
			combined, rErr := slot.log.ReplaceImportedEvents(events)
			if rErr != nil {
				return core.Session{}, false, rErr
			}
			if existing.OriginHost == "" && sourceHost != "" {
				existing.OriginHost = sourceHost
			}
			if !existing.TitleLocked && title != "" && (existing.Title == "" || strings.HasPrefix(existing.Title, adapterName+" 会话")) {
				existing.Title = title
			}
			if existing.RepoPath == "" && workdir != "" {
				existing.RepoPath = workdir
			}
			if existing.WorktreePath == "" && workdir != "" {
				existing.WorktreePath = workdir
			}
			// Preserve the true latest activity time across imported turns and any Axon-native
			// follow-up turns; never bump updated_at to upload time.
			bestUpdated := importedUpdatedAt
			for _, ev := range combined {
				if !strings.HasPrefix(ev.SourceSurface, "imported:") && !ev.Timestamp.IsZero() {
					if bestUpdated.IsZero() || ev.Timestamp.After(bestUpdated) {
						bestUpdated = ev.Timestamp.UTC()
					}
				}
			}
			if bestUpdated.IsZero() {
				bestUpdated = existing.UpdatedAt
			}
			if bestUpdated.IsZero() {
				bestUpdated = now
			}
			bestCreated := existing.CreatedAt
			if !importedCreatedAt.IsZero() && (bestCreated.IsZero() || importedCreatedAt.Before(bestCreated)) {
				bestCreated = importedCreatedAt
			}
			if bestCreated.IsZero() || bestCreated.After(bestUpdated) {
				bestCreated = bestUpdated
			}
			existing.CreatedAt = bestCreated
			existing.UpdatedAt = bestUpdated
			// If a previously auto-marked noise session grew with new turns, reset its unlocked
			// noise classification & auto-archive state so it can be re-evaluated properly.
			grew := len(combined) > len(prevEvents)
			if grew && !existing.CategoryLocked && existing.Category == core.SessionCategoryNoise {
				existing.Category = ""
				existing.Tags = nil
				if existing.Status == core.SessionArchived {
					existing.Status = core.SessionIdle
				}
			}
			if err := m.store.UpdateSessionPreservingTimes(ctx, existing); err != nil {
				return core.Session{}, false, err
			}
			if summary != "" {
				_ = m.store.UpsertSummaryWithWorkdir(ctx, existing.ID, existing.Title, existing.Zone, summary, existing.RepoPath)
			}
			if existing.ActiveWorker.NativeSessionID == "" && len(combined) > 0 {
				slot.mu.Lock()
				slot.handoff = core.CompileHandoff(existing, combined, core.DiffSnapshot{}, adapterName, existing.ActiveWorker.AdapterName)
				slot.mu.Unlock()
			}
			// If new events arrived or session is still unclassified, run Stage 1 & enqueue Stage 2.
			if grew || existing.Category == "" {
				go m.IndexSessionTimeline(context.Background(), existing.ID)
				if existing.Summary == "" {
					existing.Summary = summary
				}
				needsAI, _ := m.applyStage1RulesAndProject(ctx, existing, len(combined), firstUserMsg)
				if needsAI {
					m.EnqueueSessionEnrich(existing.ID)
				}
			}
			updatedSess, gErr := m.GetSession(ctx, existing.ID)
			return updatedSess, false, gErr
		}
	}

	// Never auto-adopt a brand-new cloud-local CLI log spawned inside Axon's own managed
	// worktree or router directories (e.g. an Axon session shelling out to another CLI).
	// Explicit manual user adoption (clearDismissal=true) remains allowed.
	if !clearDismissal && !isLocalMigrated && m.isAxonManagedWorkdir(workdir) {
		return core.Session{}, false, nil
	}

	// Precision-only matching: attach to an existing Project only if workdir matches its repo_path;
	// otherwise place cleanly into temporary/scratch sessions (never auto-creating noisy projects).
	// Inherit the matched project's compliance zone (e.g. corp) so internal sessions never leak.
	matchedProjectID := ""
	sessZone := m.defaultZone
	if projects, pErr := m.store.ListProjects(ctx); pErr == nil {
		if mp := matchProjectByWorkdir(projects, workdir); mp != nil {
			matchedProjectID = mp.ID
			if strings.TrimSpace(mp.Zone) != "" {
				sessZone = strings.TrimSpace(mp.Zone)
			}
		}
	}

	id := newSessionID()
	createdAt := importedCreatedAt
	updatedAt := importedUpdatedAt
	if updatedAt.IsZero() {
		updatedAt = now
	}
	if createdAt.IsZero() || createdAt.After(updatedAt) {
		createdAt = updatedAt
	}
	sess := core.Session{
		ID:           id,
		ProjectID:    matchedProjectID,
		ExternalKey:  extKey,
		OriginHost:   sourceHost,
		Title:        title,
		Status:       core.SessionIdle,
		Zone:         sessZone,
		RepoPath:     workdir,
		WorktreePath: workdir,
		ActiveWorker: core.WorkerBinding{
			AdapterName:     targetWorker,
			NativeSessionID: nativeID,
		},
		CreatedAt: createdAt,
		UpdatedAt: updatedAt,
	}
	if err := m.store.CreateSession(ctx, sess); err != nil {
		return core.Session{}, false, err
	}

	slot, err := m.getOrCreateSlot(id)
	if err != nil {
		return core.Session{}, false, err
	}
	for i := range events {
		events[i].SessionID = id
	}
	if _, err := slot.log.AppendBatch(events); err != nil {
		return core.Session{}, false, err
	}
	if summary != "" {
		sess.Summary = summary
		_ = m.store.UpsertSummaryWithWorkdir(ctx, id, title, sess.Zone, summary, workdir)
	}
	go m.IndexSessionTimeline(context.Background(), id)
	if nativeID == "" && len(events) > 0 {
		// Seed handoff context so cloud workers start with full awareness of the imported session.
		slot.mu.Lock()
		slot.handoff = core.CompileHandoff(sess, events, core.DiffSnapshot{}, adapterName, targetWorker)
		slot.mu.Unlock()
	}

	// Stage 1: instant 0-token rule classification, L1 project match, and noise auto-archive.
	needsAI, _ := m.applyStage1RulesAndProject(ctx, sess, msgCount, firstUserMsg)
	if needsAI {
		m.EnqueueSessionEnrich(id)
	}
	if refreshed, gErr := m.GetSession(ctx, id); gErr == nil {
		return refreshed, true, nil
	}
	return sess, true, nil
}

// UploadExternalSessions stores uploaded local session logs into `<dataDir>/imported/<host>/<adapter>/`,
// immediately indexes their title/summary/workdir, and optionally adopts them into live Axon sessions.
func (m *Manager) UploadExternalSessions(ctx context.Context, sourceHost, adapterHint string, files []surface.UploadedExternalFile, autoAdopt bool, targetProjectID string) (surface.UploadExternalResult, error) {
	sourceHost = sanitizeSegment(sourceHost, "mac")
	adapterHint = strings.ToLower(strings.TrimSpace(adapterHint))
	targetProjectID = strings.TrimSpace(targetProjectID)
	if autoAdopt && targetProjectID != "" {
		if _, err := m.store.GetProject(ctx, targetProjectID); err != nil {
			return surface.UploadExternalResult{}, fmt.Errorf("target project %q not found: %w", targetProjectID, err)
		}
	}

	res := surface.UploadExternalResult{}
	for _, f := range files {
		if f.TempPath == "" && len(f.Data) == 0 {
			continue
		}
		base := filepath.Base(strings.ReplaceAll(f.FileName, "\\", "/"))
		if base == "" || base == "." || base == "/" {
			continue
		}
		if !(strings.HasSuffix(base, ".jsonl") || strings.HasSuffix(base, ".jsonl.zst") || strings.HasSuffix(base, ".jsonl.zstd")) {
			continue
		}

		adapter := adapterHint
		if adapter == "" || adapter == "auto" {
			var sample []byte
			if f.TempPath != "" {
				if tf, err := os.Open(f.TempPath); err == nil {
					buf := make([]byte, 4096)
					n, _ := tf.Read(buf)
					sample = buf[:n]
					_ = tf.Close()
				}
			} else {
				sample = f.Data[:min(len(f.Data), 4096)]
			}
			adapter = importer.DetectAdapter(f.FileName, sample)
		}
		adapter = sanitizeSegment(adapter, "codex")

		// Preserve conversation folder name for transcript.jsonl / session.v4.jsonl.zstd so files don't collide.
		safeName := canonicalUploadFileName(f.FileName)

		destDir := filepath.Join(m.dataDir, "imported", sourceHost, adapter)
		if err := os.MkdirAll(destDir, 0o755); err != nil {
			res.Failed = append(res.Failed, fmt.Sprintf("%s: %v", base, err))
			continue
		}
		destPath := filepath.Join(destDir, safeName)
		if f.TempPath != "" {
			if err := moveOrCopyFile(f.TempPath, destPath); err != nil {
				res.Failed = append(res.Failed, fmt.Sprintf("%s: %v", base, err))
				continue
			}
		} else {
			if err := os.WriteFile(destPath, f.Data, 0o644); err != nil {
				res.Failed = append(res.Failed, fmt.Sprintf("%s: %v", base, err))
				continue
			}
		}
		if f.ModTimeUnix > 0 {
			mt := time.Unix(f.ModTimeUnix, 0).UTC()
			_ = os.Chtimes(destPath, mt, mt)
		} else if lastTS := importer.ExtractLastTimestamp(destPath); !lastTS.IsZero() {
			_ = os.Chtimes(destPath, lastTS, lastTS)
		}
		res.Uploaded++

		title, summary, workdir, pErr := importer.ParseSummaryFast(adapter, destPath)
		if pErr == nil && (title != "" || summary != "") {
			extID := importer.CanonicalExternalID(adapter, destPath)
			summaryKey := fmt.Sprintf("ext:%s:%s", adapter, extID)
			externalKey := fmt.Sprintf("%s:%s", adapter, extID)
			if err := m.store.UpsertSummaryWithWorkdir(ctx, summaryKey, title, m.defaultZone, summary, workdir); err == nil {
				res.Indexed++
			}
			if existing, fErr := m.store.FindSessionByExternal(ctx, externalKey, extID); fErr == nil && existing.ID != "" {
				// Already adopted into live Axon sessions: refresh timeline in-place automatically on incremental sync.
				if updated, _, aErr := m.adoptExternalSessionInternal(ctx, adapter, extID, destPath, sourceHost, false); aErr == nil {
					if autoAdopt && targetProjectID != "" && updated.ProjectID != targetProjectID {
						if moved, mErr := m.AssignSessionProject(ctx, updated.ID, targetProjectID); mErr == nil {
							updated = moved
						}
					}
					res.Adopted = append(res.Adopted, updated)
				}
			} else if autoAdopt {
				// Respect user-deleted tombstone and skip non-external logs across all engines
				// (Axon-originated, codex_exec, agy/claude/codex internal subagent threads).
				if m.store.IsExternalKeyDismissed(ctx, externalKey) {
					continue
				}
				if importer.IsNonExternalSession(adapter, destPath) {
					continue
				}
				sess, isNew, aErr := m.adoptExternalSessionInternal(ctx, adapter, extID, destPath, sourceHost, false)
				if aErr != nil {
					res.Failed = append(res.Failed, fmt.Sprintf("%s adopt: %v", base, aErr))
					continue
				}
				if sess.ID == "" {
					continue
				}
				if isNew {
					m.ingestMu.Lock()
					m.ingestStatus.AutoAdoptedTotal++
					m.ingestMu.Unlock()
				}
				if targetProjectID != "" && sess.ProjectID != targetProjectID {
					if moved, mErr := m.AssignSessionProject(ctx, sess.ID, targetProjectID); mErr == nil {
						sess = moved
					}
				}
				res.Adopted = append(res.Adopted, sess)
			}
		}
	}
	return res, nil
}

// ExternalManifest returns a map of "<adapter>/<canonical_name> -> byte_size" for files already
// stored under `<dataDir>/imported/<sourceHost>/` so CLI clients can perform fast incremental uploads.
func (m *Manager) ExternalManifest(_ context.Context, sourceHost string) (map[string]int64, error) {
	sourceHost = sanitizeSegment(sourceHost, "mac")
	hostRoot := filepath.Join(m.dataDir, "imported", sourceHost)
	manifest := make(map[string]int64)
	entries, err := os.ReadDir(hostRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return manifest, nil
		}
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		adapter := sanitizeSegment(entry.Name(), "")
		if adapter == "" {
			continue
		}
		adapterRoot := filepath.Join(hostRoot, entry.Name())
		_ = filepath.WalkDir(adapterRoot, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return nil
			}
			base := d.Name()
			if !(strings.HasSuffix(base, ".jsonl") || strings.HasSuffix(base, ".jsonl.zst") || strings.HasSuffix(base, ".jsonl.zstd")) {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			rel, err := filepath.Rel(adapterRoot, path)
			if err != nil {
				rel = base
			}
			canon := canonicalUploadFileName(rel)
			manifest[adapter+"/"+canon] = info.Size()
			return nil
		})
	}
	return manifest, nil
}

func moveOrCopyFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return os.Chmod(dst, 0o644)
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.CreateTemp(filepath.Dir(dst), ".axon-move-*")
	if err != nil {
		return err
	}
	tmpDst := out.Name()
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmpDst)
		return err
	}
	if err := out.Chmod(0o644); err != nil {
		_ = out.Close()
		_ = os.Remove(tmpDst)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpDst)
		return err
	}
	return os.Rename(tmpDst, dst)
}

func canonicalUploadFileName(fileName string) string {
	norm := strings.ReplaceAll(fileName, "\\", "/")
	base := filepath.Base(norm)
	if base == "transcript_full.jsonl" || base == "transcript.jsonl" || strings.HasPrefix(base, "session.") {
		parts := strings.Split(strings.Trim(norm, "/"), "/")
		prefix := ""
		for i := len(parts) - 2; i >= 0; i-- {
			seg := parts[i]
			if seg != "logs" && seg != ".system_generated" && seg != "" {
				prefix = sanitizeSegment(seg, "")
				break
			}
		}
		if prefix != "" {
			return prefix + "__" + base
		}
	}
	return base
}

// AdoptExternalSessionsBatch imports multiple historical sessions in one request,
// optionally placing them directly into targetProjectID (or falling back to precision matching / scratch).
func (m *Manager) AdoptExternalSessionsBatch(ctx context.Context, items []surface.AdoptExternalItem, targetProjectID string) (surface.BatchAdoptResult, error) {
	targetProjectID = strings.TrimSpace(targetProjectID)
	if targetProjectID != "" {
		if _, err := m.store.GetProject(ctx, targetProjectID); err != nil {
			return surface.BatchAdoptResult{}, fmt.Errorf("target project %q not found: %w", targetProjectID, err)
		}
	}
	res := surface.BatchAdoptResult{
		Adopted: make([]core.Session, 0, len(items)),
	}
	for _, item := range items {
		sess, err := m.AdoptExternalSession(ctx, item.AdapterName, item.ExternalID, item.SourcePath)
		if err != nil {
			res.Failed = append(res.Failed, fmt.Sprintf("%s/%s: %v", item.AdapterName, item.ExternalID, err))
			continue
		}
		if targetProjectID != "" && sess.ProjectID != targetProjectID {
			if moved, mErr := m.AssignSessionProject(ctx, sess.ID, targetProjectID); mErr == nil {
				sess = moved
			}
		}
		res.Adopted = append(res.Adopted, sess)
	}
	return res, nil
}

// IndexExternalHistory indexes external CLI sessions into SQLite FTS5 for OneContext recall.
// Pass limit <= 0 to index all discovered sessions without truncation.
func (m *Manager) IndexExternalHistory(ctx context.Context, limit int) (int, error) {
	if limit < 0 {
		limit = 0
	}
	metas, err := m.importers.DiscoverAll(ctx, limit)
	if err != nil {
		return 0, err
	}
	indexed := 0
	for _, meta := range metas {
		title, summary, workdir, err := importer.ParseSummaryFast(meta.AdapterName, meta.SourcePath)
		if err != nil || (summary == "" && title == "") {
			continue
		}
		key := fmt.Sprintf("ext:%s:%s", meta.AdapterName, meta.ExternalID)
		if err := m.store.UpsertSummaryWithWorkdir(ctx, key, title, m.defaultZone, summary, workdir); err == nil {
			indexed++
		}
	}
	return indexed, nil
}

// BackfillExternalSessionTimestamps repairs previously adopted external sessions whose DB
// created_at/updated_at were stamped with upload/adopt time instead of their actual conversation
// event timestamps. When the raw source file is available it is consulted so trailing non-display
// records (e.g. tool/turn-end records >1m after the last display message) are preserved and never
// rolled back on restart.
//
// It is idempotent and uses a compare-and-swap guard so concurrent active turns are never overwritten.
func (m *Manager) BackfillExternalSessionTimestamps(ctx context.Context) int {
	sessions, err := m.store.ListSessions(ctx, 0)
	if err != nil {
		return 0
	}

	// Build a lightweight lookup from external_key (including legacy filename-based keys) to source path.
	sourceByKey := make(map[string]string)
	if m.importers != nil {
		if metas, dErr := m.importers.DiscoverAll(ctx, 0); dErr == nil {
			for _, meta := range metas {
				canonKey := meta.AdapterName + ":" + meta.ExternalID
				if _, exists := sourceByKey[canonKey]; !exists {
					sourceByKey[canonKey] = meta.SourcePath
				}
				base := filepath.Base(meta.SourcePath)
				base = strings.TrimSuffix(base, ".jsonl.zstd")
				base = strings.TrimSuffix(base, ".jsonl.zst")
				base = strings.TrimSuffix(base, ".jsonl")
				if base != "" && base != meta.ExternalID {
					legacyBaseKey := meta.AdapterName + ":" + base
					if _, exists := sourceByKey[legacyBaseKey]; !exists {
						sourceByKey[legacyBaseKey] = meta.SourcePath
					}
				}
			}
		}
	}

	repaired := 0
	for _, s := range sessions {
		if ctx.Err() != nil {
			break
		}
		if s.ExternalKey == "" || s.Status == core.SessionRunning {
			continue
		}
		evFirst, evLast, nativeLast := scanSessionEventLogTimeRange(filepath.Join(m.dataDir, "sessions", s.ID, "events.jsonl"))
		srcPath := sourceByKey[s.ExternalKey]

		var candFirst, candLast time.Time
		if !evLast.IsZero() && evLast.Before(s.UpdatedAt.Add(-time.Minute)) {
			// Candidate from events.jsonl: verify against the raw source file if present so
			// trailing non-display records (e.g. turn/end after last message) are not rolled back.
			candFirst, candLast = evFirst, evLast
			if srcPath != "" {
				srcFirst, srcLast := importer.ExtractTimeRange(srcPath)
				if !srcLast.IsZero() {
					candLast = srcLast
					if !nativeLast.IsZero() && nativeLast.After(candLast) {
						candLast = nativeLast
					}
				}
				if !srcFirst.IsZero() && (candFirst.IsZero() || srcFirst.Before(candFirst)) {
					candFirst = srcFirst
				}
			}
		} else {
			continue
		}

		if candLast.IsZero() || !candLast.Before(s.UpdatedAt.Add(-time.Minute)) {
			continue
		}
		newCreated := s.CreatedAt
		if !candFirst.IsZero() && (newCreated.IsZero() || candFirst.Before(newCreated)) {
			newCreated = candFirst
		}
		if newCreated.IsZero() || newCreated.After(candLast) {
			newCreated = candLast
		}
		changed, rErr := m.store.RepairSessionTimestampsIfUnchanged(ctx, s.ID, s.UpdatedAt, newCreated, candLast)
		if rErr == nil && changed {
			repaired++
		}
	}
	if repaired > 0 {
		log.Printf("repaired timestamps for %d previously adopted external sessions", repaired)
	}
	return repaired
}

func scanSessionEventLogTimeRange(path string) (firstTS time.Time, lastTS time.Time, nativeLastTS time.Time) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, time.Time{}, time.Time{}
	}
	defer f.Close()

	br := bufio.NewReaderSize(f, 64*1024)
	for {
		raw, readErr := br.ReadBytes('\n')
		if len(raw) > 0 {
			var header struct {
				SourceSurface string    `json:"source_surface"`
				Timestamp     time.Time `json:"timestamp"`
			}
			if json.Unmarshal(raw, &header) == nil && !header.Timestamp.IsZero() {
				ts := header.Timestamp.UTC()
				if firstTS.IsZero() || ts.Before(firstTS) {
					firstTS = ts
				}
				if lastTS.IsZero() || ts.After(lastTS) {
					lastTS = ts
				}
				if !strings.HasPrefix(header.SourceSurface, "imported:") {
					if nativeLastTS.IsZero() || ts.After(nativeLastTS) {
						nativeLastTS = ts
					}
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	return firstTS, lastTS, nativeLastTS
}
