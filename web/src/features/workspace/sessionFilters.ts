import type { Session } from "../../types";

export type CategoryFilterKey = string;

export interface CategoryMeta {
  label: string;
  shortLabel: string;
  className: string;
}

export interface CategoryTabOption {
  key: CategoryFilterKey;
  label: string;
  count: number;
  isNoise?: boolean;
}

export type SidebarSectionId = "super_children" | "parents" | "detached_children";

export type SidebarVirtualRow =
  | {
      kind: "section";
      key: string;
      sectionId: SidebarSectionId;
      label: string;
      count: number;
      collapsible?: boolean;
      expanded?: boolean;
      runningCount?: number;
    }
  | {
      kind: "session";
      key: string;
      session: Session;
      depth: number;
      isLastChild: boolean;
      childCount: number;
      runningChildCount: number;
      expanded: boolean;
      parentTitle?: string;
    };

export interface SuperChildSummary {
  totalCount: number;
  runningCount: number;
}

export interface SessionHierarchyInput {
  sessions: Session[];
  allSessionsById?: ReadonlyMap<string, Session>;
  category: CategoryFilterKey;
  tag: string;
  hideNoise: boolean;
  selectedId: string;
  activeTurnRunning?: boolean;
  knownSubstantiveCategories?: string[];
  superSessionId?: string;
  expandedParentIds?: ReadonlySet<string>;
  superExpanded?: boolean;
  detachedExpanded?: boolean;
  autoExpandMatches?: boolean;
}

export interface SessionHierarchyResult {
  categoryCounts: Record<string, number>;
  categoryTabs: CategoryTabOption[];
  availableCategories: string[];
  hiddenByHygieneCount: number;
  noiseSessionIds: string[];
  filteredSessions: Session[];
  tagOptions: Array<{ value: string; label: string; badge: number }>;
  rows: SidebarVirtualRow[];
  visibleSessions: Session[];
  parentSessionCount: number;
  attachedChildCount: number;
  detachedChildCount: number;
  superChildSummary: SuperChildSummary;
  detachedChildIdSet: Set<string>;
}

export const BUILTIN_CATEGORY_META: Record<string, CategoryMeta> = {
  coding: { label: "研发编码", shortLabel: "编码", className: "cat-coding" },
  debug: { label: "排障值班", shortLabel: "排障", className: "cat-debug" },
  research: { label: "调研问答", shortLabel: "调研", className: "cat-research" },
  ops: { label: "数据运维", shortLabel: "运维", className: "cat-ops" },
  delegation: { label: "专家委派", shortLabel: "委派", className: "cat-delegation" },
  noise: { label: "无效会话", shortLabel: "无效", className: "cat-noise" },
};

const DEFAULT_SUBSTANTIVE_KEYS = ["coding", "debug", "research", "ops"];
const DYNAMIC_CHIP_PALETTE = ["cat-coding", "cat-ops", "cat-research", "cat-debug"] as const;

export function isStructuralCategory(cat: string): boolean {
  return cat === "delegation" || cat === "noise";
}

export function isChildSession(s: Pick<Session, "id" | "parent_session_id">): boolean {
  const pid = (s.parent_session_id ?? "").trim();
  return pid !== "" && pid !== s.id;
}

export function getAncestorChain(
  sessionId: string,
  byId: ReadonlyMap<string, Session>
): string[] {
  const chain: string[] = [];
  const visited = new Set<string>([sessionId]);
  let cur = byId.get(sessionId);
  while (cur) {
    const pid = (cur.parent_session_id ?? "").trim();
    if (!pid || visited.has(pid)) break;
    visited.add(pid);
    chain.push(pid);
    cur = byId.get(pid);
  }
  return chain;
}

function resolveDynamicCategoryClass(cat: string): string {
  if (/排障|故障|报错|值班|bug|修复|告警|异常/i.test(cat)) return "cat-debug";
  if (/数据|运维|清洗|部署|脚本|配置|工具|调度|sql|spark|airflow/i.test(cat)) return "cat-ops";
  if (/调研|架构|评审|审计|方案|文档|设计|review/i.test(cat)) return "cat-research";
  if (/研发|开发|编码|前端|后端|ui|重构|实现|工程/i.test(cat)) return "cat-coding";
  let hash = 0;
  for (let i = 0; i < cat.length; i++) {
    hash = (hash * 31 + cat.charCodeAt(i)) >>> 0;
  }
  return DYNAMIC_CHIP_PALETTE[hash % DYNAMIC_CHIP_PALETTE.length];
}

export function getSessionCategoryMeta(cat?: string): CategoryMeta | null {
  const key = (cat ?? "").trim();
  if (!key) return null;
  if (key in BUILTIN_CATEGORY_META) {
    return BUILTIN_CATEGORY_META[key];
  }
  return {
    label: key,
    shortLabel: key,
    className: resolveDynamicCategoryClass(key),
  };
}

const compareTag = new Intl.Collator("zh-CN").compare;

function sortPinnedFirst(list: Session[]): Session[] {
  const pinned: Session[] = [];
  const regular: Session[] = [];
  for (const s of list) {
    if (s.pinned) pinned.push(s);
    else regular.push(s);
  }
  return pinned.concat(regular);
}

// Builds full parent-child separated & collapsible sidebar model while keeping
// category facets, tags, hygiene counts, and batch-selection consistent.
export function buildSessionHierarchy(input: SessionHierarchyInput): SessionHierarchyResult {
  const {
    sessions,
    allSessionsById,
    category,
    tag,
    hideNoise,
    selectedId,
    activeTurnRunning = false,
    knownSubstantiveCategories,
    superSessionId = "",
    expandedParentIds = new Set<string>(),
    superExpanded = false,
    detachedExpanded = false,
    autoExpandMatches = false,
  } = input;

  const cleanSuperId = superSessionId.trim();
  const isTreeMode =
    category !== "delegation" && category !== "noise" && category !== "archived";

  const scopedById = new Map<string, Session>();
  const activeScopedById = new Map<string, Session>();
  for (const s of sessions) {
    scopedById.set(s.id, s);
    if (s.status !== "archived") {
      activeScopedById.set(s.id, s);
    }
  }

  const lookupSession = (id: string): Session | undefined =>
    scopedById.get(id) ?? allSessionsById?.get(id);

  const resolveParentTitle = (s: Session): string | undefined => {
    const pid = (s.parent_session_id ?? "").trim();
    if (!pid || pid === s.id) return undefined;
    const p = lookupSession(pid);
    if (p) return p.title || p.id;
    return pid;
  };

  const isRunning = (s: Session): boolean =>
    s.status === "running" || (s.id === selectedId && activeTurnRunning);

  // Determine which active sessions are visible as top-level nodes in "all"
  // so we can accurately identify which children attach to a visible parent or superSession.
  const isTopLevelVisibleInAll = (s: Session): boolean => {
    if (s.status === "archived") return false;
    if (tag && !s.tags?.includes(tag)) return false;
    const cat = (s.category ?? "").trim();
    const noisy = cat === "noise" || cat === "delegation";
    const hideable = noisy && !s.pinned && s.id !== selectedId;
    return !(hideNoise && hideable);
  };

  // Resolve acyclic owner of an active child session relative to a given set of valid roots.
  // Returns:
  // - { rootId, attachToId } when the child has an acyclic path to superId or a valid root.
  // - null when the child is top-level, pinned (user pinned it to top), orphaned, or cyclic.
  const resolveAttachment = (
    s: Session,
    validRootIds: ReadonlySet<string>,
    allowSuper: boolean
  ): { rootId: string; attachToId: string } | null => {
    if (s.status === "archived") return null;
    if (s.pinned) return null;
    const directPid = (s.parent_session_id ?? "").trim();
    if (!directPid || directPid === s.id) return null;

    const visited = new Set<string>([s.id]);
    let curId = directPid;
    let firstAttachableId = "";

    while (curId) {
      if (visited.has(curId)) {
        // Cycle detected: do not attach.
        return null;
      }
      visited.add(curId);

      if (allowSuper && cleanSuperId && curId === cleanSuperId) {
        return {
          rootId: cleanSuperId,
          attachToId: firstAttachableId || cleanSuperId,
        };
      }

      const ancestor = activeScopedById.get(curId);
      if (ancestor) {
        const ancestorMatchesTag = !tag || Boolean(ancestor.tags?.includes(tag));
        if (validRootIds.has(curId)) {
          return {
            rootId: curId,
            attachToId: firstAttachableId || curId,
          };
        }
        // An intermediate active child can host grandchildren if it is not archived/noise-hidden
        // and matches any active tag filter.
        if (!firstAttachableId && ancestorMatchesTag && !ancestor.pinned) {
          const ancCat = (ancestor.category ?? "").trim();
          const ancNoiseHidden =
            hideNoise && ancCat === "noise" && ancestor.id !== selectedId;
          if (!ancNoiseHidden) {
            firstAttachableId = curId;
          }
        }
        curId = (ancestor.parent_session_id ?? "").trim();
        continue;
      }

      // Ancestor is not in activeScopedById; continue walking via global lookup
      // (e.g., an intermediate parent was filtered out by search, while superSession is still root).
      const globalAnc = allSessionsById?.get(curId);
      if (globalAnc && globalAnc.status !== "archived") {
        curId = (globalAnc.parent_session_id ?? "").trim();
        continue;
      }
      break;
    }
    return null;
  };

  // Precompute valid top-level roots for "all" (non-child or pinned sessions visible in "all").
  const allModeRootIds = new Set<string>();
  for (const s of sessions) {
    if (s.status === "archived") continue;
    if (isChildSession(s) && !s.pinned) continue;
    if (isTopLevelVisibleInAll(s)) {
      allModeRootIds.add(s.id);
    }
  }

  // Also detect cycle-only groups (no external root) so cyclic sessions remain visible as roots.
  const cyclicRootIds = new Set<string>();
  for (const s of sessions) {
    if (s.status === "archived" || !isChildSession(s) || s.pinned) continue;
    const visited = new Set<string>([s.id]);
    let cur = (s.parent_session_id ?? "").trim();
    while (cur && !visited.has(cur)) {
      visited.add(cur);
      const next = activeScopedById.get(cur) ?? allSessionsById?.get(cur);
      cur = next ? (next.parent_session_id ?? "").trim() : "";
    }
    if (cur && visited.has(cur)) {
      cyclicRootIds.add(s.id);
      if (isTopLevelVisibleInAll(s)) {
        allModeRootIds.add(s.id);
      }
    }
  }

  // Identify attached children in "all" mode so category counts & hygiene counts
  // separate parent conversations from folded child sessions.
  const allModeAttachment = new Map<string, { rootId: string; attachToId: string }>();
  const allModeDetachedChildIds = new Set<string>();
  for (const s of sessions) {
    if (s.status === "archived") continue;
    if (!isChildSession(s) || s.pinned || cyclicRootIds.has(s.id)) continue;
    const att = resolveAttachment(s, allModeRootIds, true);
    if (att) {
      allModeAttachment.set(s.id, att);
    } else {
      allModeDetachedChildIds.add(s.id);
    }
  }

  // Compute facet counts, tags, noiseSessionIds, and flat filtered list.
  const counts: Record<string, number> = {
    all: 0,
    coding: 0,
    debug: 0,
    research: 0,
    ops: 0,
    delegation: 0,
    noise: 0,
    archived: 0,
  };
  const globalCategoryTotals = new Map<string, number>();
  const tags = new Map<string, number>();
  const pinned: Session[] = [];
  const recent: Session[] = [];
  const noiseSessionIds: string[] = [];
  let hiddenCount = 0;

  for (const s of sessions) {
    const archived = s.status === "archived";
    const cat = (s.category ?? "").trim();
    const isAttachedInAll = allModeAttachment.has(s.id);
    const isDetachedInAll = allModeDetachedChildIds.has(s.id);
    const isExplicitChildInAll = isAttachedInAll || isDetachedInAll;
    const noisy = cat === "noise" || (!isExplicitChildInAll && cat === "delegation");
    const hideable = noisy && !s.pinned && s.id !== selectedId;
    const inAllTopLevel = !archived && !isExplicitChildInAll && !(hideNoise && hideable);
    const inCategory =
      category === "all"
        ? inAllTopLevel
        : category === "archived"
        ? archived
        : !archived && cat === category;

    if (!archived && cat && !isStructuralCategory(cat)) {
      globalCategoryTotals.set(cat, (globalCategoryTotals.get(cat) ?? 0) + 1);
    }

    if (inCategory || (category === "all" && isExplicitChildInAll && !archived && !(hideNoise && cat === "noise"))) {
      for (const name of s.tags ?? []) tags.set(name, (tags.get(name) ?? 0) + 1);
    }

    if (tag && !s.tags?.includes(tag)) continue;

    if (archived) {
      counts.archived++;
    } else {
      if (cat) counts[cat] = (counts[cat] ?? 0) + 1;
      if (inAllTopLevel) counts.all++;
      if (hideable) hiddenCount++;
      if (cat === "noise" && !s.pinned && s.status !== "running") {
        noiseSessionIds.push(s.id);
      }
    }
    if (inCategory) (s.pinned ? pinned : recent).push(s);
  }

  // Build dynamic substantive category list anchored to workspace taxonomy when provided.
  const discoveredSubstantive = Array.from(globalCategoryTotals.keys()).sort((a, b) => {
    const diff = (globalCategoryTotals.get(b) ?? 0) - (globalCategoryTotals.get(a) ?? 0);
    if (diff !== 0) return diff;
    const la = getSessionCategoryMeta(a)?.shortLabel ?? a;
    const lb = getSessionCategoryMeta(b)?.shortLabel ?? b;
    return compareTag(la, lb);
  });
  let substantiveKeys: string[];
  if (knownSubstantiveCategories && knownSubstantiveCategories.length > 0) {
    const seen = new Set<string>();
    substantiveKeys = [];
    for (const key of knownSubstantiveCategories) {
      const clean = key.trim();
      if (!clean || isStructuralCategory(clean) || seen.has(clean)) continue;
      seen.add(clean);
      substantiveKeys.push(clean);
    }
    for (const key of discoveredSubstantive) {
      if (!seen.has(key)) {
        seen.add(key);
        substantiveKeys.push(key);
      }
    }
  } else {
    substantiveKeys =
      discoveredSubstantive.length > 0 ? discoveredSubstantive : DEFAULT_SUBSTANTIVE_KEYS;
  }

  const categoryTabs: CategoryTabOption[] = [
    { key: "all", label: "全部", count: counts.all },
  ];
  for (const key of substantiveKeys) {
    const meta = getSessionCategoryMeta(key);
    categoryTabs.push({
      key,
      label: meta?.shortLabel ?? key,
      count: counts[key] ?? 0,
    });
  }
  if (
    category !== "all" &&
    category !== "archived" &&
    !isStructuralCategory(category) &&
    !substantiveKeys.includes(category)
  ) {
    const meta = getSessionCategoryMeta(category);
    categoryTabs.push({
      key: category,
      label: meta?.shortLabel ?? category,
      count: counts[category] ?? 0,
    });
  }
  categoryTabs.push(
    { key: "delegation", label: "委派", count: counts.delegation ?? 0 },
    { key: "noise", label: "无效", count: counts.noise ?? 0, isNoise: true },
    { key: "archived", label: "归档", count: counts.archived ?? 0 }
  );

  const availableCategories = [...substantiveKeys, "delegation", "noise"];
  const filteredSessions = pinned.concat(recent);
  const tagOptions = Array.from(tags, ([value, badge]) => ({ value, label: value, badge }))
    .sort((a, b) => b.badge - a.badge || compareTag(a.label, b.label));

  // Build rows for Flat Mode (delegation / noise / archived).
  if (!isTreeMode) {
    const rows: SidebarVirtualRow[] = filteredSessions.map((s) => ({
      kind: "session",
      key: `sess:${s.id}`,
      session: s,
      depth: 0,
      isLastChild: false,
      childCount: 0,
      runningChildCount: 0,
      expanded: false,
      parentTitle: resolveParentTitle(s),
    }));
    return {
      categoryCounts: counts,
      categoryTabs,
      availableCategories,
      hiddenByHygieneCount: hiddenCount,
      noiseSessionIds,
      filteredSessions,
      tagOptions,
      rows,
      visibleSessions: filteredSessions,
      parentSessionCount: filteredSessions.length,
      attachedChildCount: 0,
      detachedChildCount: 0,
      superChildSummary: { totalCount: 0, runningCount: 0 },
      detachedChildIdSet: new Set<string>(),
    };
  }

  // Build Tree Mode (category === "all" or a substantive category tab).
  const rootSessions: Session[] = [];
  const rootIdSet = new Set<string>();
  const childrenByParent = new Map<string, Session[]>();
  const detachedChildren: Session[] = [];
  const detachedChildIdSet = new Set<string>();

  if (category === "all") {
    for (const s of filteredSessions) {
      rootSessions.push(s);
      rootIdSet.add(s.id);
    }

    for (const s of sessions) {
      if (s.status === "archived") continue;
      if (tag && !s.tags?.includes(tag)) continue;
      if (rootIdSet.has(s.id)) continue;
      if (!isChildSession(s) || s.pinned || cyclicRootIds.has(s.id)) continue;

      const cat = (s.category ?? "").trim();
      if (hideNoise && cat === "noise" && s.id !== selectedId) continue;

      const att = allModeAttachment.get(s.id);
      if (att && (att.rootId === cleanSuperId || rootIdSet.has(att.rootId))) {
        const list = childrenByParent.get(att.attachToId) ?? [];
        list.push(s);
        childrenByParent.set(att.attachToId, list);
      } else {
        detachedChildren.push(s);
        detachedChildIdSet.add(s.id);
      }
    }
  } else {
    // Substantive category tab (e.g. coding / debug / 代码评审):
    // 1. Roots are sessions matching this category, except children whose parent is ALSO in this category.
    const matchingSet = new Set(filteredSessions.map((s) => s.id));
    for (const s of filteredSessions) {
      const att = resolveAttachment(s, matchingSet, false);
      if (att && matchingSet.has(att.rootId)) {
        // Defer to parent in the same category.
        continue;
      }
      rootSessions.push(s);
      rootIdSet.add(s.id);
    }

    // 2. Attach all matching-tag, non-archived children of visible roots so users can expand
    // a parent's child sessions even while filtering by a substantive category tab.
    for (const s of sessions) {
      if (s.status === "archived") continue;
      if (tag && !s.tags?.includes(tag)) continue;
      if (rootIdSet.has(s.id)) continue;
      if (!isChildSession(s) || s.pinned || cyclicRootIds.has(s.id)) continue;

      const cat = (s.category ?? "").trim();
      if (hideNoise && cat === "noise" && s.id !== selectedId) continue;

      const att = resolveAttachment(s, rootIdSet, false);
      if (att && rootIdSet.has(att.rootId)) {
        const list = childrenByParent.get(att.attachToId) ?? [];
        list.push(s);
        childrenByParent.set(att.attachToId, list);
      }
    }
  }

  // Order each parent's children (pinned first, then recency order).
  for (const [pid, list] of childrenByParent) {
    childrenByParent.set(pid, sortPinnedFirst(list));
  }
  const orderedDetached = sortPinnedFirst(detachedChildren);

  // Precompute descendant counts (safe: attachment graph is acyclic by construction).
  const statsCache = new Map<string, { childCount: number; runningChildCount: number }>();
  const getDescendantStats = (
    nodeId: string,
    guard = new Set<string>()
  ): { childCount: number; runningChildCount: number } => {
    const cached = statsCache.get(nodeId);
    if (cached) return cached;
    if (guard.has(nodeId)) return { childCount: 0, runningChildCount: 0 };
    guard.add(nodeId);
    const direct = childrenByParent.get(nodeId) ?? [];
    let childCount = 0;
    let runningChildCount = 0;
    for (const child of direct) {
      childCount += 1;
      if (isRunning(child)) runningChildCount += 1;
      const sub = getDescendantStats(child.id, guard);
      childCount += sub.childCount;
      runningChildCount += sub.runningChildCount;
    }
    guard.delete(nodeId);
    const result = { childCount, runningChildCount };
    statsCache.set(nodeId, result);
    return result;
  };

  const superDirectChildren = cleanSuperId ? childrenByParent.get(cleanSuperId) ?? [] : [];
  const superStats = cleanSuperId
    ? getDescendantStats(cleanSuperId)
    : { childCount: 0, runningChildCount: 0 };

  let attachedChildCount = superStats.childCount;
  for (const root of rootSessions) {
    attachedChildCount += getDescendantStats(root.id).childCount;
  }

  // Flatten into virtualized rows.
  const rows: SidebarVirtualRow[] = [];
  const visibleSessions: Session[] = [];

  const emitChildren = (parentId: string, depth: number, guard = new Set<string>()) => {
    const children = childrenByParent.get(parentId) ?? [];
    for (let i = 0; i < children.length; i++) {
      const child = children[i];
      if (guard.has(child.id)) continue;
      guard.add(child.id);
      const stats = getDescendantStats(child.id);
      const isExpanded =
        stats.childCount > 0 && (expandedParentIds.has(child.id) || autoExpandMatches);
      rows.push({
        kind: "session",
        key: `sess:${child.id}`,
        session: child,
        depth: Math.min(depth, 2),
        isLastChild: i === children.length - 1 && !isExpanded,
        childCount: stats.childCount,
        runningChildCount: stats.runningChildCount,
        expanded: isExpanded,
      });
      visibleSessions.push(child);
      if (isExpanded) {
        emitChildren(child.id, depth + 1, guard);
      }
      guard.delete(child.id);
    }
  };

  // 1. Expanded Axon Core (Super) children at top of virtualized list.
  const effectiveSuperExpanded =
    superDirectChildren.length > 0 && (superExpanded || autoExpandMatches);
  if (effectiveSuperExpanded) {
    rows.push({
      kind: "section",
      key: "sec:super_children",
      sectionId: "super_children",
      label: "中枢主脑子会话",
      count: superStats.childCount,
      runningCount: superStats.runningChildCount,
      collapsible: true,
      expanded: true,
    });
    emitChildren(cleanSuperId, 1);
    if (rootSessions.length > 0) {
      rows.push({
        kind: "section",
        key: "sec:parents",
        sectionId: "parents",
        label: "主会话",
        count: rootSessions.length,
      });
    }
  }

  // 2. Top-level parent sessions (+ any expanded child subtrees).
  for (const root of rootSessions) {
    const stats = getDescendantStats(root.id);
    const isExpanded =
      stats.childCount > 0 && (expandedParentIds.has(root.id) || autoExpandMatches);
    rows.push({
      kind: "session",
      key: `sess:${root.id}`,
      session: root,
      depth: 0,
      isLastChild: false,
      childCount: stats.childCount,
      runningChildCount: stats.runningChildCount,
      expanded: isExpanded,
      // Show subtle parent breadcrumb if a pinned or substantive-tab child was promoted to root.
      parentTitle: isChildSession(root) ? resolveParentTitle(root) : undefined,
    });
    visibleSessions.push(root);
    if (isExpanded) {
      emitChildren(root.id, 1);
    }
  }

  // 3. Detached / orphan children (parent deleted, archived, or outside current project scope).
  if (orderedDetached.length > 0) {
    const detachedRunningCount = orderedDetached.filter(isRunning).length;
    const effectiveDetachedExpanded = detachedExpanded || autoExpandMatches;
    rows.push({
      kind: "section",
      key: "sec:detached_children",
      sectionId: "detached_children",
      label: "其他子会话",
      count: orderedDetached.length,
      runningCount: detachedRunningCount,
      collapsible: true,
      expanded: effectiveDetachedExpanded,
    });
    if (effectiveDetachedExpanded) {
      for (let i = 0; i < orderedDetached.length; i++) {
        const child = orderedDetached[i];
        rows.push({
          kind: "session",
          key: `sess:${child.id}`,
          session: child,
          depth: 1,
          isLastChild: i === orderedDetached.length - 1,
          childCount: 0,
          runningChildCount: 0,
          expanded: false,
          parentTitle: resolveParentTitle(child),
        });
        visibleSessions.push(child);
      }
    }
  }

  return {
    categoryCounts: counts,
    categoryTabs,
    availableCategories,
    hiddenByHygieneCount: hiddenCount,
    noiseSessionIds,
    filteredSessions: rootSessions,
    tagOptions,
    rows,
    visibleSessions,
    parentSessionCount: rootSessions.length,
    attachedChildCount,
    detachedChildCount: orderedDetached.length,
    superChildSummary: {
      totalCount: superStats.childCount,
      runningCount: superStats.runningChildCount,
    },
    detachedChildIdSet,
  };
}

// Backward-compatible wrapper preserving the existing filterSessions signature & contract.
export function filterSessions(
  sessions: Session[],
  category: CategoryFilterKey,
  tag: string,
  hideNoise: boolean,
  selectedId: string,
  knownSubstantiveCategories?: string[],
  superSessionId?: string
) {
  const res = buildSessionHierarchy({
    sessions,
    category,
    tag,
    hideNoise,
    selectedId,
    knownSubstantiveCategories,
    superSessionId,
  });
  return {
    categoryCounts: res.categoryCounts,
    categoryTabs: res.categoryTabs,
    availableCategories: res.availableCategories,
    hiddenByHygieneCount: res.hiddenByHygieneCount,
    noiseSessionIds: res.noiseSessionIds,
    filteredSessions: res.filteredSessions,
    tagOptions: res.tagOptions,
  };
}
