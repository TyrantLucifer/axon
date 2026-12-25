import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useLocation } from "wouter";
import { useVirtualizer } from "@tanstack/react-virtual";
import {
  Archive,
  ArchiveRestore,
  CheckSquare,
  ChevronDown,
  ChevronRight,
  ChevronsDownUp,
  CornerDownRight,
  Eye,
  EyeOff,
  Folder,
  FolderPlus,
  GitFork,
  Layers,
  Loader2,
  Plus,
  Pin,
  RefreshCw,
  Ellipsis,
  Search,
  Settings2,
  SlidersHorizontal,
  Sparkles,
  Tag,
  Trash2,
  Wand2,
  X,
  Zap,
} from "lucide-react";
import {
  BUILTIN_CATEGORY_META,
  buildSessionHierarchy,
  getAncestorChain,
  getSessionCategoryMeta,
  isChildSession,
  isStructuralCategory,
  type CategoryFilterKey,
} from "./sessionFilters";
import { api } from "../../api/client";
import { SelectMenu, type SelectOption } from "../../components/SelectMenu";
import { DeviceBadge } from "../../design/DeviceBadge";
import { useUIStore } from "../../stores/uiStore";
import type {
  BatchClassifyStatus,
  IngestPipelineStatus,
  NodeInfo,
  Project,
  Session,
  SessionPatch,
  SuperOverview,
  UtilityConfig,
} from "../../types";

export interface SessionSidebarProps {
  sessions: Session[];
  totalSessionsCount?: number;
  hasMoreSessions?: boolean;
  loadingAllSessions?: boolean;
  onLoadAllSessions?: () => void;
  projects: Project[];
  nodes: NodeInfo[];
  superOverview: SuperOverview | null;
  selectedSessionId: string;
  selectedProjectId: string;
  activeTurnRunning?: boolean;
  creatingSession?: boolean;
  inSheet?: boolean;
  onSelectSession: (id: string) => void;
  onSelectProject: (projectId: string) => void;
  onOpenSuper: () => void;
  onNewSession: (projectId: string) => void;
  onNewProject: () => void;
  onEditProject?: (projectId: string) => void;
  onDeleteSession: (id: string) => Promise<void>;
  onForkSession?: (id: string) => Promise<void>;
  onPatchSession?: (id: string, patch: SessionPatch) => Promise<void>;
  onRefreshSessions?: (opts?: { notify?: boolean }) => Promise<void>;
}

const SCRATCH_FILTER = "__scratch__";
const HIDE_NOISE_STORAGE_KEY = "axon-sidebar-hide-noise-v1";

export const SESSION_CATEGORY_META = BUILTIN_CATEGORY_META;

function formatRelativeTime(iso?: string): string {
  if (!iso) return "";
  const ts = Date.parse(iso);
  if (Number.isNaN(ts)) return "";
  const diffSec = Math.max(0, Math.floor((Date.now() - ts) / 1000));
  if (diffSec < 60) return "刚刚";
  const mins = Math.floor(diffSec / 60);
  if (mins < 60) return `${mins}m`;
  const hrs = Math.floor(mins / 60);
  if (hrs < 24) return `${hrs}h`;
  const days = Math.floor(hrs / 24);
  if (days < 7) return `${days}d`;
  const d = new Date(ts);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

export function SessionSidebar({
  sessions,
  totalSessionsCount = 0,
  hasMoreSessions = false,
  loadingAllSessions = false,
  onLoadAllSessions,
  projects,
  nodes,
  superOverview,
  selectedSessionId,
  selectedProjectId,
  activeTurnRunning = false,
  creatingSession = false,
  inSheet = false,
  onSelectSession,
  onSelectProject,
  onOpenSuper,
  onNewSession,
  onNewProject,
  onEditProject,
  onDeleteSession,
  onForkSession,
  onPatchSession,
  onRefreshSessions,
}: SessionSidebarProps) {
  const [query, setQuery] = useState("");
  const [categoryFilter, setCategoryFilter] = useState<CategoryFilterKey>("all");
  const [hideNoise, setHideNoise] = useState<boolean>(() => {
    if (typeof window === "undefined") return true;
    const saved = localStorage.getItem(HIDE_NOISE_STORAGE_KEY);
    return saved === null ? true : saved === "1";
  });

  const [tagFilter, setTagFilter] = useState("");
  const [actionsId, setActionsId] = useState<string | null>(null);
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null);
  const [editingCatId, setEditingCatId] = useState<string | null>(null);
  const [deletingId, setDeletingId] = useState<string | null>(null);
  const [mutatingId, setMutatingId] = useState<string | null>(null);
  const [refreshing, setRefreshing] = useState(false);
  const refreshingRef = useRef(false);

  const [, setLocation] = useLocation();
  const setSettingsSection = useUIStore((s) => s.setSettingsSection);

  // Organize & AI Classification state
  const [organizeOpen, setOrganizeOpen] = useState(false);
  const [autoAssignProject, setAutoAssignProject] = useState(true);
  const [consolidateTags, setConsolidateTags] = useState(true);
  const [classifyStatus, setClassifyStatus] = useState<BatchClassifyStatus | null>(null);
  const [ingestStatus, setIngestStatus] = useState<IngestPipelineStatus | null>(null);
  const [utilityCfg, setUtilityCfg] = useState<UtilityConfig | null>(null);
  const [classifyBusy, setClassifyBusy] = useState(false);
  const [undoProjBusy, setUndoProjBusy] = useState(false);
  const [undoTagsBusy, setUndoTagsBusy] = useState(false);
  const [organizeNotice, setOrganizeNotice] = useState("");

  // Multi-select batch mode
  const [selectMode, setSelectMode] = useState(false);
  const [selectedIds, setSelectedIds] = useState<string[]>([]);
  const [batchBusy, setBatchBusy] = useState(false);
  const [batchCategory, setBatchCategory] = useState<string>("coding");
  const [confirmBatchDelete, setConfirmBatchDelete] = useState(false);

  // Parent-child collapse/expand state (all child sessions collapsed by default)
  const [expandedParentIds, setExpandedParentIds] = useState<Set<string>>(() => new Set());
  const [superChildrenExpanded, setSuperChildrenExpanded] = useState(false);
  const [detachedExpanded, setDetachedExpanded] = useState(false);
  const lastAutoExpandedRef = useRef<string>("");

  const scrollParentRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (typeof window !== "undefined") {
      localStorage.setItem(HIDE_NOISE_STORAGE_KEY, hideNoise ? "1" : "0");
    }
  }, [hideNoise]);

  // Automatically load full session history when user searches or filters archived sessions.
  useEffect(() => {
    if ((query.trim() || categoryFilter === "archived") && hasMoreSessions && !loadingAllSessions && onLoadAllSessions) {
      onLoadAllSessions();
    }
  }, [query, categoryFilter, hasMoreSessions, loadingAllSessions, onLoadAllSessions]);

  // Poll live AI classification progress while running
  const pollClassifyStatus = useCallback(async () => {
    try {
      const st = await api.getBatchClassifyStatus();
      setClassifyStatus(st);
      if (!st.running && onRefreshSessions) {
        await onRefreshSessions();
      }
      return st;
    } catch {
      return null;
    }
  }, [onRefreshSessions]);

  useEffect(() => {
    if (!classifyStatus?.running) return;
    const timer = window.setInterval(() => {
      void pollClassifyStatus();
    }, 1800);
    return () => window.clearInterval(timer);
  }, [classifyStatus?.running, pollClassifyStatus]);

  // Detect already-running background classification/consolidation on mount so refresh always fires on completion.
  useEffect(() => {
    void api
      .getBatchClassifyStatus()
      .then((st) => {
        if (st.running) {
          setClassifyStatus(st);
        }
      })
      .catch(() => {});
  }, []);

  useEffect(() => {
    if (!organizeOpen) return;
    void api
      .getBatchClassifyStatus()
      .then((st) => {
        if (
          st.running ||
          st.total > 0 ||
          (st.tags_merged ?? 0) > 0 ||
          (st.categories_consolidated ?? 0) > 0 ||
          st.can_undo_project_assign ||
          st.can_undo_tag_consolidation
        ) {
          setClassifyStatus(st);
        }
      })
      .catch(() => {});
    void api.getUtilityConfig().then((cfg) => setUtilityCfg(cfg)).catch(() => {});
    void api.getIngestPipelineStatus().then((st) => setIngestStatus(st)).catch(() => {});
  }, [organizeOpen]);

  useEffect(() => {
    if (!organizeOpen && !ingestStatus?.running && (ingestStatus?.pending_count ?? 0) === 0) {
      return;
    }
    const timer = window.setInterval(() => {
      if (document.hidden) return;
      void api
        .getIngestPipelineStatus()
        .then((st) => {
          setIngestStatus((prev) => {
            if (prev?.running && !st.running) {
              void onRefreshSessions?.();
            }
            return st;
          });
        })
        .catch(() => {});
    }, 3500);
    return () => window.clearInterval(timer);
  }, [organizeOpen, ingestStatus?.running, ingestStatus?.pending_count, onRefreshSessions]);

  const nodeLabelMap = useMemo(() => {
    const map = new Map<string, string>();
    for (const n of nodes) {
      map.set(n.id, n.name || n.hostname || n.id);
    }
    return map;
  }, [nodes]);

  const projectNameMap = useMemo(() => {
    const map = new Map<string, string>();
    for (const p of projects) {
      map.set(p.id, p.name);
    }
    return map;
  }, [projects]);

  const superSession = useMemo(
    () => superOverview?.session || sessions.find((s) => s.is_super) || null,
    [superOverview, sessions]
  );

  const allSessionsById = useMemo(() => {
    const map = new Map<string, Session>();
    for (const s of sessions) {
      map.set(s.id, s);
    }
    if (superSession && !map.has(superSession.id)) {
      map.set(superSession.id, superSession);
    }
    return map;
  }, [sessions, superSession]);

  const regularSessions = useMemo(
    () => sessions.filter((s) => !s.is_super),
    [sessions]
  );

  const allWorkspaceTagSet = useMemo(() => {
    const set = new Set<string>();
    for (const s of regularSessions) {
      for (const t of s.tags ?? []) {
        if (t) set.add(t);
      }
    }
    return set;
  }, [regularSessions]);

  const totalUniqueTagCount = allWorkspaceTagSet.size;

  const workspaceSubstantiveCategories = useMemo(() => {
    const counts = new Map<string, number>();
    for (const s of regularSessions) {
      if (s.status === "archived") continue;
      const cat = (s.category ?? "").trim();
      if (!cat || isStructuralCategory(cat)) continue;
      counts.set(cat, (counts.get(cat) ?? 0) + 1);
    }
    return Array.from(counts.keys()).sort((a, b) => {
      const diff = (counts.get(b) ?? 0) - (counts.get(a) ?? 0);
      if (diff !== 0) return diff;
      const la = getSessionCategoryMeta(a)?.shortLabel ?? a;
      const lb = getSessionCategoryMeta(b)?.shortLabel ?? b;
      return la.localeCompare(lb, "zh-CN");
    });
  }, [regularSessions]);

  // Project-scoped sessions (used for category counts so numbers stay accurate under active project)
  const projectScopedSessions = useMemo(() => {
    return regularSessions.filter((s) => {
      if (selectedProjectId === SCRATCH_FILTER) {
        return !s.project_id;
      }
      if (selectedProjectId) {
        return s.project_id === selectedProjectId;
      }
      return true;
    });
  }, [regularSessions, selectedProjectId]);

  const projectCounts = useMemo(() => {
    const counts = new Map<string, number>();
    let scratch = 0;
    let totalActive = 0;
    for (const s of regularSessions) {
      if (s.status === "archived" || isChildSession(s)) continue;
      totalActive += 1;
      if (s.project_id) {
        counts.set(s.project_id, (counts.get(s.project_id) ?? 0) + 1);
      } else {
        scratch += 1;
      }
    }
    return { counts, scratch, total: totalActive };
  }, [regularSessions]);

  const searchedSessions = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return projectScopedSessions;
    return projectScopedSessions.filter((s) => {
      const projName = s.project_id ? projectNameMap.get(s.project_id) || "" : "";
      const nodeLabel = s.node_id ? nodeLabelMap.get(s.node_id) || s.node_id : "";
      const catLabel = getSessionCategoryMeta(s.category)?.label ?? "";
      const tagsStr = Array.isArray(s.tags) ? s.tags.join(" ") : "";
      const hay = `${s.title} ${s.summary || ""} ${s.id} ${s.active_worker?.adapter_name || ""} ${s.branch || ""} ${s.repo_path || ""} ${projName} ${nodeLabel} ${catLabel} ${tagsStr}`.toLowerCase();
      return hay.includes(q);
    });
  }, [projectScopedSessions, query, projectNameMap, nodeLabelMap]);

  const autoExpandMatches = Boolean(query.trim() || tagFilter);

  const {
    categoryTabs,
    availableCategories,
    hiddenByHygieneCount,
    noiseSessionIds,
    tagOptions,
    rows,
    visibleSessions,
    parentSessionCount,
    attachedChildCount,
    detachedChildCount,
    superChildSummary,
    detachedChildIdSet,
  } = useMemo(
    () =>
      buildSessionHierarchy({
        sessions: searchedSessions,
        allSessionsById,
        category: categoryFilter,
        tag: tagFilter,
        hideNoise,
        selectedId: selectedSessionId,
        activeTurnRunning,
        knownSubstantiveCategories: workspaceSubstantiveCategories,
        superSessionId: superSession?.id ?? "",
        expandedParentIds,
        superExpanded: superChildrenExpanded,
        detachedExpanded,
        autoExpandMatches,
      }),
    [
      searchedSessions,
      allSessionsById,
      categoryFilter,
      tagFilter,
      hideNoise,
      selectedSessionId,
      activeTurnRunning,
      workspaceSubstantiveCategories,
      superSession?.id,
      expandedParentIds,
      superChildrenExpanded,
      detachedExpanded,
      autoExpandMatches,
    ]
  );

  // Auto-expand ancestor chain once whenever the selected session switches to a child session
  // (or transitions into the detached-children bucket after switching category/project filters),
  // without overriding manual collapses on subsequent background refreshes.
  const selectedIsDetached = Boolean(
    selectedSessionId && detachedChildIdSet.has(selectedSessionId)
  );
  useEffect(() => {
    if (!selectedSessionId) {
      lastAutoExpandedRef.current = "";
      return;
    }
    const autoExpandKey = `${selectedSessionId}|${selectedIsDetached ? "detached" : "tree"}`;
    if (lastAutoExpandedRef.current === autoExpandKey) return;
    if (!allSessionsById.has(selectedSessionId)) return;
    lastAutoExpandedRef.current = autoExpandKey;

    if (selectedIsDetached) {
      setDetachedExpanded(true);
      return;
    }

    const ancestors = getAncestorChain(selectedSessionId, allSessionsById);
    if (ancestors.length === 0) return;

    const superId = superSession?.id ?? "";
    if (superId && ancestors.includes(superId)) {
      setSuperChildrenExpanded(true);
    }
    const regularAncestors = ancestors.filter(
      (id) => id !== superId && allSessionsById.has(id)
    );
    if (regularAncestors.length > 0) {
      setExpandedParentIds((prev) => {
        let changed = false;
        const next = new Set(prev);
        for (const id of regularAncestors) {
          if (!next.has(id)) {
            next.add(id);
            changed = true;
          }
        }
        return changed ? next : prev;
      });
    }
  }, [selectedSessionId, selectedIsDetached, allSessionsById, superSession?.id]);

  const toggleExpandParent = useCallback((parentId: string) => {
    setExpandedParentIds((prev) => {
      const next = new Set(prev);
      if (next.has(parentId)) next.delete(parentId);
      else next.add(parentId);
      return next;
    });
  }, []);

  const collapseAllChildren = useCallback(() => {
    setSuperChildrenExpanded(false);
    setDetachedExpanded(false);
    setExpandedParentIds((prev) => (prev.size === 0 ? prev : new Set()));
  }, []);

  const hasAnyExpandedChildren =
    !autoExpandMatches &&
    (superChildrenExpanded || detachedExpanded || expandedParentIds.size > 0);
  const totalFoldableChildren = attachedChildCount + detachedChildCount;
  const effectiveSuperExpanded =
    superChildSummary.totalCount > 0 && (superChildrenExpanded || autoExpandMatches);

  // Auto-clear stale tagFilter or retired dynamic categoryFilter ONLY when genuinely gone from
  // regularSessions (e.g., after consolidation/undo) — never while typing a search query or switching projects.
  useEffect(() => {
    if (tagFilter && regularSessions.length > 0 && !allWorkspaceTagSet.has(tagFilter)) {
      setTagFilter("");
    }
  }, [tagFilter, allWorkspaceTagSet, regularSessions.length]);

  useEffect(() => {
    if (
      categoryFilter !== "all" &&
      categoryFilter !== "archived" &&
      !isStructuralCategory(categoryFilter) &&
      workspaceSubstantiveCategories.length > 0 &&
      !workspaceSubstantiveCategories.includes(categoryFilter)
    ) {
      setCategoryFilter("all");
    }
  }, [categoryFilter, workspaceSubstantiveCategories]);

  useEffect(() => {
    if (availableCategories.length > 0 && !availableCategories.includes(batchCategory)) {
      setBatchCategory(availableCategories[0]);
    }
  }, [availableCategories, batchCategory]);

  const selectedIdSet = useMemo(() => new Set(selectedIds), [selectedIds]);
  const allVisibleSelected =
    visibleSessions.length > 0 &&
    visibleSessions.every((s) => selectedIdSet.has(s.id));

  // Clear hidden stale selection whenever scope filters change
  useEffect(() => {
    setSelectedIds([]);
    setConfirmBatchDelete(false);
    setActionsId(null);
    setEditingCatId(null);
    setConfirmDeleteId(null);
    scrollParentRef.current?.scrollTo(0, 0);
  }, [selectedProjectId, query, categoryFilter, tagFilter, hideNoise]);

  const projectOptions = useMemo<SelectOption[]>(() => {
    const opts: SelectOption[] = [
      {
        value: "",
        label: "全部项目",
        badge: projectCounts.total,
        icon: <Layers size={13} />,
      },
    ];
    for (const p of projects) {
      opts.push({
        value: p.id,
        label: p.name,
        desc: p.repo_path || undefined,
        badge: projectCounts.counts.get(p.id) ?? 0,
        icon: <Folder size={13} />,
      });
    }
    opts.push({
      value: SCRATCH_FILTER,
      label: "临时会话",
      desc: "未归属到具体项目的对话",
      badge: projectCounts.scratch,
      icon: <Folder size={13} />,
    });
    return opts;
  }, [projects, projectCounts]);

  const rowVirtualizer = useVirtualizer({
    count: rows.length,
    getScrollElement: () => scrollParentRef.current,
    getItemKey: useCallback((index: number) => rows[index].key, [rows]),
    estimateSize: useCallback(
      (index: number) => {
        const row = rows[index];
        if (!row) return 64;
        if (row.kind === "section") return 30;
        if (row.depth > 0) return row.childCount > 0 ? 74 : 54;
        return row.childCount > 0 ? 84 : 64;
      },
      [rows]
    ),
    overscan: 10,
  });

  const isSuperActive = Boolean(superSession && selectedSessionId === superSession.id);
  const pendingDecisions =
    superOverview?.pending_decisions?.filter((d) => d.state === "pending").length ?? 0;
  const activeDelegations = superOverview?.active_delegations?.length ?? 0;
  const canEditSelectedProject = Boolean(
    selectedProjectId && selectedProjectId !== SCRATCH_FILTER && onEditProject
  );

  const handleManualRefresh = useCallback(async () => {
    if (!onRefreshSessions || refreshingRef.current) return;
    refreshingRef.current = true;
    setRefreshing(true);
    try {
      await onRefreshSessions({ notify: true });
    } finally {
      refreshingRef.current = false;
      setRefreshing(false);
    }
  }, [onRefreshSessions]);

  const handleConfirmDelete = async (id: string) => {
    if (deletingId) return;
    setDeletingId(id);
    try {
      await onDeleteSession(id);
      setConfirmDeleteId(null);
      setSelectedIds((prev) => prev.filter((x) => x !== id));
    } catch (err) {
      setOrganizeNotice(err instanceof Error ? err.message : "删除会话失败");
    } finally {
      setDeletingId(null);
    }
  };

  const handleQuickPatch = async (id: string, patch: SessionPatch) => {
    if (mutatingId) return;
    setMutatingId(id);
    try {
      if (onPatchSession) {
        await onPatchSession(id, patch);
      } else {
        await api.patchSession(id, patch);
        await onRefreshSessions?.();
      }
      if (patch.pinned) scrollParentRef.current?.scrollTo(0, 0);
      setActionsId(null);
      setEditingCatId(null);
    } catch (err) {
      setOrganizeOpen(true);
      setOrganizeNotice(err instanceof Error ? err.message : "更新会话失败");
    } finally {
      setMutatingId(null);
    }
  };

  const handleTriggerClassify = async (
    mode: "rules" | "ai" | "tags" | "categories",
    force = false
  ) => {
    if (classifyBusy) return;
    setClassifyBusy(true);
    setOrganizeNotice("");
    try {
      const st = await api.startBatchClassify({
        mode,
        force,
        auto_assign_project: mode === "tags" || mode === "categories" ? false : autoAssignProject,
        consolidate_tags: mode === "tags" || mode === "categories" ? true : consolidateTags,
        reinduce_categories: mode === "categories",
      });
      setClassifyStatus(st);
      const projPart =
        (st.project_assigned ?? 0) > 0 ? `，自动归属项目 ${st.project_assigned} 条` : "";
      const tagPart =
        (st.tags_merged ?? 0) > 0
          ? `，合并相似标签 ${st.tags_merged} 项（${st.unique_tags_before ?? 0}→${st.unique_tags_after ?? 0}）`
          : "";
      const catPart =
        (st.categories_consolidated ?? 0) > 0
          ? `，动态归并 ${st.categories_consolidated} 个主题分类`
          : "";
      if (mode === "tags" || mode === "categories") {
        if (!st.running) {
          await onRefreshSessions?.();
          setOrganizeNotice(
            (st.tags_merged ?? 0) > 0 || (st.categories_consolidated ?? 0) > 0
              ? `语义归并完成${tagPart}${catPart}`
              : "当前分类与标签已较为规整，暂无需要归并的项目"
          );
        } else {
          setOrganizeNotice(
            mode === "categories"
              ? `已启动动态主题分类重塑（当前 ${st.unique_tags_before ?? st.total} 个标签），后台处理中...`
              : `已启动相似标签语义归并（保持现有大类稳定，当前 ${st.unique_tags_before ?? st.total} 个标签）...`
          );
        }
      } else if (mode === "rules") {
        await onRefreshSessions?.();
        setOrganizeNotice(
          st.total === 0 && (st.tags_merged ?? 0) === 0
            ? "所有未锁定会话均已整理完成"
            : `规则整理完成：分类 ${st.rule_classified} 条（无效 ${st.noise_detected} 条${projPart}${tagPart}）`
        );
      } else if (!st.running) {
        await onRefreshSessions?.();
        setOrganizeNotice(
          st.total === 0 && (st.tags_merged ?? 0) === 0
            ? "所有未锁定会话均已整理完成"
            : `整理完成：规则 ${st.rule_classified} 条${projPart}${tagPart}${catPart}`
        );
      } else {
        setOrganizeNotice(
          `已启动 AI 语义分类${autoAssignProject ? "与项目归属" : ""}${consolidateTags ? "（含动态分类与相似标签归并）" : ""}，共 ${st.total} 项，后台分批处理中...`
        );
      }
    } catch (err) {
      setOrganizeNotice(err instanceof Error ? err.message : "启动智能分类失败");
    } finally {
      setClassifyBusy(false);
    }
  };

  const handleUndoAutoProjectAssign = async () => {
    if (undoProjBusy) return;
    setUndoProjBusy(true);
    setOrganizeNotice("");
    try {
      const res = await api.undoAutoProjectAssign();
      setClassifyStatus((prev) =>
        prev ? { ...prev, can_undo_project_assign: false } : prev
      );
      await onRefreshSessions?.();
      setOrganizeNotice(`已撤销上次自动项目归属（共恢复 ${res.reverted} 条会话）`);
    } catch (err) {
      setOrganizeNotice(err instanceof Error ? err.message : "撤销自动归属失败");
    } finally {
      setUndoProjBusy(false);
    }
  };

  const handleUndoTagConsolidation = async () => {
    if (undoTagsBusy) return;
    setUndoTagsBusy(true);
    setOrganizeNotice("");
    try {
      const res = await api.undoTagConsolidation();
      setClassifyStatus((prev) =>
        prev ? { ...prev, can_undo_tag_consolidation: false } : prev
      );
      await onRefreshSessions?.();
      setOrganizeNotice(`已撤销上次分类与标签归并（共恢复 ${res.reverted} 条会话）`);
    } catch (err) {
      setOrganizeNotice(err instanceof Error ? err.message : "撤销分类与标签归并失败");
    } finally {
      setUndoTagsBusy(false);
    }
  };

  const handleArchiveAllNoise = async () => {
    if (batchBusy || noiseSessionIds.length === 0) return;
    setBatchBusy(true);
    setOrganizeNotice("");
    try {
      const res = await api.batchManageSessions({
        action: "archive",
        session_ids: noiseSessionIds,
      });
      await onRefreshSessions?.();
      setOrganizeNotice(`已安全归档 ${res.affected} 条无效会话（可随时在「已归档」中恢复）`);
    } catch (err) {
      setOrganizeNotice(err instanceof Error ? err.message : "批量归档失败");
    } finally {
      setBatchBusy(false);
    }
  };

  const handleBatchAction = async (
    action: "archive" | "unarchive" | "delete" | "set_category"
  ) => {
    if (batchBusy || selectedIds.length === 0) return;
    setBatchBusy(true);
    setOrganizeNotice("");
    try {
      const res = await api.batchManageSessions({
        action,
        session_ids: selectedIds,
        category: action === "set_category" ? batchCategory : undefined,
      });
      await onRefreshSessions?.();
      setSelectedIds([]);
      setConfirmBatchDelete(false);
      const labelMap = {
        archive: "归档",
        unarchive: "恢复",
        delete: "删除",
        set_category: "修改分类",
      };
      setOrganizeNotice(`已批量${labelMap[action]} ${res.affected} 条会话`);
    } catch (err) {
      setOrganizeNotice(err instanceof Error ? err.message : "批量操作失败");
    } finally {
      setBatchBusy(false);
    }
  };

  const toggleSelectOne = (id: string) => {
    setSelectedIds((prev) =>
      prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]
    );
  };

  const classifyPercent =
    classifyStatus && classifyStatus.total > 0
      ? Math.min(100, Math.round((classifyStatus.done / classifyStatus.total) * 100))
      : 0;

  const innerContent = (
    <>
      <div
        className="ax-sidebar-head"
        style={inSheet ? { padding: "0 0 10px" } : undefined}
      >
        <div className="ax-sidebar-row">
          <button
            type="button"
            className="ax-btn ax-btn-primary ax-btn-sm"
            style={{ flex: 1 }}
            disabled={creatingSession}
            onClick={() =>
              onNewSession(selectedProjectId === SCRATCH_FILTER ? "" : selectedProjectId)
            }
          >
            {creatingSession ? <Loader2 size={14} className="spin" /> : <Plus size={14} />}
            <span>新建对话</span>
          </button>
          <button
            type="button"
            className="ax-btn ax-btn-sm"
            onClick={onNewProject}
            title="新建项目空间"
          >
            <FolderPlus size={14} />
            <span>项目</span>
          </button>
          {onRefreshSessions && (
            <button
              type="button"
              className="ax-icon-btn"
              style={{ width: 30, height: 30 }}
              disabled={refreshing}
              title={refreshing ? "正在刷新会话列表…" : "刷新会话列表"}
              aria-label="刷新会话列表"
              onClick={() => void handleManualRefresh()}
            >
              <RefreshCw size={14} className={refreshing ? "spin" : ""} />
            </button>
          )}
        </div>

        <div className="ax-sidebar-row">
          <div style={{ flex: 1, minWidth: 0 }}>
            <SelectMenu
              value={selectedProjectId}
              variant="compact"
              fullWidth
              ariaLabel="按项目筛选会话"
              menuTitle="切换项目空间"
              options={projectOptions}
              onChange={onSelectProject}
            />
          </div>
          {canEditSelectedProject && (
            <button
              type="button"
              className="ax-icon-btn"
              style={{ width: 30, height: 30 }}
              title="编辑当前项目配置与背景"
              aria-label="编辑当前项目配置"
              onClick={() => onEditProject?.(selectedProjectId)}
            >
              <SlidersHorizontal size={14} />
            </button>
          )}
        </div>

        <div className="ax-sidebar-row">
          <div style={{ position: "relative", display: "flex", alignItems: "center", flex: 1, minWidth: 0 }}>
            <Search
              size={13}
              style={{
                position: "absolute",
                left: 9,
                color: "var(--muted)",
                pointerEvents: "none",
              }}
            />
            <input
              type="text"
              className="ax-input ax-sidebar-search-input"
              style={{ paddingLeft: 28, paddingRight: query ? 26 : 10 }}
              placeholder="搜索对话…"
              aria-label="搜索对话、标签或仓库"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
            />
            {query && (
              <button
                type="button"
                className="ax-icon-btn"
                style={{ position: "absolute", right: 2, width: 24, height: 24 }}
                aria-label="清空搜索"
                onClick={() => setQuery("")}
              >
                <X size={12} />
              </button>
            )}
          </div>
          <div className="ax-tag-filter">
            <SelectMenu
              value={tagFilter}
              variant="compact"
              align="right"
              minMenuWidth={252}
              ariaLabel="按标签筛选"
              triggerLabel="标签"
              leadingIcon={<Tag size={13} />}
              searchPlaceholder="搜索当前分类的标签"
              options={tagOptions}
              onChange={setTagFilter}
            />
          </div>
          <button
            type="button"
            className={`ax-icon-btn ${organizeOpen || classifyStatus?.running ? "is-active" : ""}`}
            style={{ width: 30, height: 30 }}
            title="AI 智能分类与无效会话治理"
            aria-label="智能分类与整理"
            onClick={() => setOrganizeOpen((v) => !v)}
          >
            {classifyStatus?.running ? (
              <Loader2 size={14} className="spin" />
            ) : (
              <Sparkles size={14} />
            )}
          </button>
        </div>

        {tagFilter && (
          <button type="button" className="ax-tag-clear" onClick={() => setTagFilter("")}
            title={`清除标签筛选：${tagFilter}`} aria-label={`清除标签筛选：${tagFilter}`}>
            <Tag size={12} /><span>{tagFilter}</span><X size={12} />
          </button>
        )}
        <div className="ax-cat-strip" role="tablist" aria-label="按内容分类筛选">
          {categoryTabs.map((tab) => {
            const active = categoryFilter === tab.key;
            return (
              <button
                key={tab.key}
                type="button"
                role="tab"
                aria-selected={active}
                className={`ax-cat-pill ${active ? "is-active" : ""} ${
                  tab.isNoise ? "is-noise" : ""
                }`}
                onClick={() => {
                  setCategoryFilter(tab.key);
                  setSelectedIds([]);
                  setConfirmBatchDelete(false);
                }}
              >
                <span>{tab.label}</span>
                <span className="ax-cat-count">{tab.count}</span>
              </button>
            );
          })}
        </div>

        {/* Compact Hygiene & Batch Toolbar */}
        <div className="ax-hygiene-bar">
          {categoryFilter === "all" && hiddenByHygieneCount > 0 ? (
            <button
              type="button"
              className={`ax-hygiene-toggle ${hideNoise ? "is-on" : ""}`}
              onClick={() => setHideNoise((v) => !v)}
              title={
                hideNoise
                  ? "已隐藏无效与未关联父会话的外部委派记录，点击显示"
                  : "当前已显示无效与外部委派记录，点击隐藏"
              }
            >
              {hideNoise ? <EyeOff size={11} /> : <Eye size={11} />}
              <span>
                {hideNoise
                  ? `已隐藏无效/委派 (${hiddenByHygieneCount})`
                  : `隐藏无效/委派 (${hiddenByHygieneCount})`}
              </span>
            </button>
          ) : categoryFilter === "noise" && noiseSessionIds.length > 0 ? (
            <button
              type="button"
              className="ax-hygiene-toggle is-action"
              disabled={batchBusy}
              onClick={() => void handleArchiveAllNoise()}
              title="将筛选到的未置顶无效会话移入「已归档」（可随时恢复）"
            >
              {batchBusy ? <Loader2 size={11} className="spin" /> : <Archive size={11} />}
              <span>一键归档无效 ({noiseSessionIds.length})</span>
            </button>
          ) : totalFoldableChildren > 0 ? (
            <span className="ax-hygiene-meta">
              主 {parentSessionCount} · 子 {totalFoldableChildren}
            </span>
          ) : (
            <span className="ax-hygiene-meta">共 {visibleSessions.length} 条</span>
          )}

          <div style={{ display: "inline-flex", alignItems: "center", gap: 4 }}>
            {hasAnyExpandedChildren && (
              <button
                type="button"
                className="ax-hygiene-toggle"
                onClick={collapseAllChildren}
                title="一键折叠所有已展开的子会话"
              >
                <ChevronsDownUp size={11} />
                <span>折叠子会话</span>
              </button>
            )}
            <button
              type="button"
              className={`ax-hygiene-toggle ${selectMode ? "is-on" : ""}`}
              onClick={() => {
                setActionsId(null);
                setConfirmDeleteId(null);
                setEditingCatId(null);
                setSelectMode((v) => !v);
                setSelectedIds([]);
                setConfirmBatchDelete(false);
              }}
              title="开启多选批量分类、归档或删除"
            >
              <CheckSquare size={11} />
              <span>{selectMode ? "退出批量" : "批量"}</span>
            </button>
          </div>
        </div>

        {/* Collapsible Smart Organize & AI Classification Panel */}
        {(organizeOpen || classifyStatus?.running) && (
          <div className="ax-organize-card">
            <div className="ax-organize-head">
              <span className="ax-organize-title">
                <Wand2 size={12} />
                <span>历史会话分类与项目归属</span>
              </span>
              <div style={{ display: "inline-flex", alignItems: "center", gap: 4 }}>
                <button
                  type="button"
                  className="ax-icon-btn"
                  style={{ width: 22, height: 22 }}
                  title="配置自动打标/合并使用的模型与 Prompt"
                  aria-label="模型与 Prompt 设置"
                  onClick={() => {
                    setSettingsSection("infra");
                    setLocation("/settings");
                  }}
                >
                  <Settings2 size={12} />
                </button>
                <button
                  type="button"
                  className="ax-icon-btn"
                  style={{ width: 22, height: 22 }}
                  aria-label="收起整理面板"
                  onClick={() => setOrganizeOpen(false)}
                >
                  <X size={12} />
                </button>
              </div>
            </div>

            {utilityCfg && (
              <div
                style={{
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "space-between",
                  gap: 6,
                  fontSize: 11,
                  color: "var(--muted)",
                  padding: "3px 6px",
                  borderRadius: 6,
                  background: "var(--bg-subtle, rgba(0,0,0,0.03))",
                }}
              >
                <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                  模型：<code>{utilityCfg.engine}{utilityCfg.model ? `/${utilityCfg.model}` : ""}</code>
                </span>
                <button
                  type="button"
                  style={{
                    border: "none",
                    background: "transparent",
                    color: "var(--accent-text)",
                    cursor: "pointer",
                    fontSize: 11,
                    padding: 0,
                    flexShrink: 0,
                  }}
                  onClick={() => {
                    setSettingsSection("infra");
                    setLocation("/settings");
                  }}
                >
                  调整 Prompt
                </button>
              </div>
            )}

            {ingestStatus && (ingestStatus.running || ingestStatus.pending_count > 0) && (
              <div
                style={{
                  display: "flex",
                  alignItems: "center",
                  gap: 6,
                  fontSize: 11,
                  color: "var(--accent-text)",
                  padding: "4px 6px",
                  borderRadius: 6,
                  background: "var(--accent-soft)",
                }}
              >
                <Loader2 size={11} className="spin" />
                <span>
                  {ingestStatus.running
                    ? ingestStatus.current_batch || "新同步会话自动打标中..."
                    : `后台自动打标队列：${ingestStatus.pending_count} 条待处理`}
                </span>
              </div>
            )}

            <label
              className="ax-organize-toggle"
              title="结合项目目录与 OneMemory 全局项目记忆，把未归属的临时会话自动归入对应项目（绝不覆盖手动已归属会话）"
            >
              <input
                type="checkbox"
                checked={autoAssignProject}
                disabled={classifyBusy || classifyStatus?.running}
                onChange={(e) => setAutoAssignProject(e.target.checked)}
              />
              <span>同时自动归属到已有项目（全局记忆）</span>
            </label>

            <label
              className="ax-organize-toggle"
              title="AI 分类时自动复用高频规范标签、归并语义相似标签，并基于真实会话分布动态归纳侧边栏主题分类（支持一键撤销）"
            >
              <input
                type="checkbox"
                checked={consolidateTags}
                disabled={classifyBusy || classifyStatus?.running}
                onChange={(e) => setConsolidateTags(e.target.checked)}
              />
              <span>自动归并相似标签与动态主题分类</span>
            </label>

            <div className="ax-organize-actions">
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                style={{ flex: 1, fontSize: 11.5, padding: "4px 8px" }}
                disabled={classifyBusy || classifyStatus?.running}
                onClick={() => void handleTriggerClassify("rules", false)}
                title="基于消息数、目录与标题关键词毫秒级持久化分类，并合并大小写/符号重复标签（0 Token）"
              >
                <span>规则快速整理</span>
              </button>
              <button
                type="button"
                className="ax-btn ax-btn-primary ax-btn-sm"
                style={{ flex: 1, fontSize: 11.5, padding: "4px 8px" }}
                disabled={classifyBusy || classifyStatus?.running}
                onClick={() => void handleTriggerClassify("ai", true)}
                title="先用规则过滤明显噪声，再用辅助模型按会话内容批量语义分类并动态归并分类与标签"
              >
                {classifyStatus?.running && classifyStatus.mode !== "tags" ? (
                  <Loader2 size={12} className="spin" />
                ) : (
                  <Sparkles size={12} />
                )}
                <span>
                  {classifyStatus?.running && classifyStatus.mode !== "tags"
                    ? "AI 分类中..."
                    : "AI 语义分类"}
                </span>
              </button>
            </div>

            <div className="ax-organize-actions">
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                style={{ flex: 1, fontSize: 11.5, padding: "4px 8px" }}
                disabled={classifyBusy || classifyStatus?.running}
                onClick={() => void handleTriggerClassify("tags", false)}
                title="只归并零散相似标签并保持现有侧边栏大类稳定（支持一键撤销）"
              >
                {classifyStatus?.running && classifyStatus.mode === "tags" ? (
                  <Loader2 size={12} className="spin" />
                ) : (
                  <Tag size={12} />
                )}
                <span>
                  {classifyStatus?.running && classifyStatus.mode === "tags"
                    ? "标签归并中..."
                    : totalUniqueTagCount > 0
                    ? `合并标签 (${totalUniqueTagCount})`
                    : "合并相似标签"}
                </span>
              </button>
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                style={{ flex: 1, fontSize: 11.5, padding: "4px 8px" }}
                disabled={classifyBusy || classifyStatus?.running}
                onClick={() => void handleTriggerClassify("categories", false)}
                title="按当前真实会话与标签分布重新归纳 5~8 个动态主题分类（支持一键撤销）"
              >
                {classifyStatus?.running && classifyStatus.mode === "categories" ? (
                  <Loader2 size={12} className="spin" />
                ) : (
                  <Layers size={12} />
                )}
                <span>
                  {classifyStatus?.running && classifyStatus.mode === "categories"
                    ? "重塑分类中..."
                    : "重塑主题分类"}
                </span>
              </button>
            </div>

            {noiseSessionIds.length > 0 && (
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                style={{ width: "100%", fontSize: 11.5, padding: "4px 8px" }}
                disabled={batchBusy}
                onClick={() => void handleArchiveAllNoise()}
              >
                {batchBusy ? <Loader2 size={12} className="spin" /> : <Archive size={12} />}
                <span>归档筛选到的无效会话（{noiseSessionIds.length} 条）</span>
              </button>
            )}

            {classifyStatus &&
              (classifyStatus.running ||
                classifyStatus.total > 0 ||
                (classifyStatus.tags_merged ?? 0) > 0 ||
                (classifyStatus.categories_consolidated ?? 0) > 0 ||
                classifyStatus.can_undo_project_assign ||
                classifyStatus.can_undo_tag_consolidation) && (
              <div className="ax-organize-progress">
                <div className="ax-organize-progress-meta">
                  <span>
                    {classifyStatus.running
                      ? classifyStatus.current_batch ||
                        (classifyStatus.mode === "tags"
                          ? "正在归并分类与相似标签..."
                          : "正在分析会话内容...")
                      : classifyStatus.mode === "tags"
                      ? "最近一次分类与标签归并完成"
                      : "最近一次分类完成"}
                  </span>
                  {classifyStatus.total > 0 && (
                    <span>
                      {classifyStatus.done}/{classifyStatus.total} ({classifyPercent}%)
                    </span>
                  )}
                </div>
                {classifyStatus.total > 0 && (
                  <div className="ax-organize-bar-track">
                    <div
                      className="ax-organize-bar-fill"
                      style={{ width: `${classifyPercent}%` }}
                    />
                  </div>
                )}
                <div className="ax-organize-stats">
                  {classifyStatus.mode !== "tags" && (
                    <>
                      <span>规则 {classifyStatus.rule_classified}</span>
                      <span>AI {classifyStatus.ai_classified}</span>
                      <span>无效 {classifyStatus.noise_detected}</span>
                    </>
                  )}
                  {(classifyStatus.project_assigned ?? 0) > 0 && (
                    <span style={{ color: "var(--emerald)" }}>
                      归属项目 {classifyStatus.project_assigned}
                    </span>
                  )}
                  {(classifyStatus.categories_consolidated ?? 0) > 0 && (
                    <span style={{ color: "var(--accent-text)" }}>
                      动态分类 {classifyStatus.categories_consolidated} 项
                    </span>
                  )}
                  {(classifyStatus.tags_merged ?? 0) > 0 && (
                    <span style={{ color: "var(--accent-text)" }}>
                      合并标签 {classifyStatus.tags_merged}
                      {(classifyStatus.unique_tags_before ?? 0) > 0
                        ? ` (${classifyStatus.unique_tags_before}→${classifyStatus.unique_tags_after ?? 0})`
                        : ""}
                    </span>
                  )}
                  {((classifyStatus.category_sessions_updated ?? 0) > 0 ||
                    (classifyStatus.tag_sessions_updated ?? 0) > 0) && (
                    <span>
                      更新会话{" "}
                      {Math.max(
                        classifyStatus.category_sessions_updated ?? 0,
                        classifyStatus.tag_sessions_updated ?? 0
                      )}
                    </span>
                  )}
                  {classifyStatus.failed > 0 && (
                    <span style={{ color: "var(--red)" }}>失败 {classifyStatus.failed}</span>
                  )}
                </div>
                {classifyStatus.can_undo_project_assign && !classifyStatus.running && (
                  <button
                    type="button"
                    className="ax-btn ax-btn-sm"
                    style={{ width: "100%", fontSize: 11, padding: "3px 8px", marginTop: 4 }}
                    disabled={undoProjBusy}
                    onClick={() => void handleUndoAutoProjectAssign()}
                  >
                    {undoProjBusy ? <Loader2 size={11} className="spin" /> : null}
                    <span>撤销本次自动项目归属</span>
                  </button>
                )}
                {classifyStatus.can_undo_tag_consolidation && !classifyStatus.running && (
                  <button
                    type="button"
                    className="ax-btn ax-btn-sm"
                    style={{ width: "100%", fontSize: 11, padding: "3px 8px", marginTop: 4 }}
                    disabled={undoTagsBusy}
                    onClick={() => void handleUndoTagConsolidation()}
                  >
                    {undoTagsBusy ? <Loader2 size={11} className="spin" /> : null}
                    <span>撤销本次分类与标签归并</span>
                  </button>
                )}
              </div>
            )}

            {organizeNotice && <div className="ax-organize-notice">{organizeNotice}</div>}
          </div>
        )}
      </div>

      {/* Pinned Axon Core Super Channel */}
      <div
        className={`ax-super-pin ${isSuperActive ? "is-active" : ""} ${
          superChildSummary.totalCount > 0 ? "has-children" : ""
        }`}
        style={inSheet ? { margin: "10px 0 6px" } : undefined}
      >
        <button
          type="button"
          className="ax-super-pin-main"
          onClick={onOpenSuper}
          title="中枢主脑（Axon Core）：统一主控通道，自主拆解目标、并发委派专家编队并输出决策卡"
        >
          <span
            style={{
              width: 30,
              height: 30,
              borderRadius: 9,
              background: "var(--accent-soft)",
              color: "var(--accent-text)",
              display: "inline-flex",
              alignItems: "center",
              justifyContent: "center",
              flexShrink: 0,
            }}
          >
            <Zap size={15} />
          </span>
          <div style={{ flex: 1, minWidth: 0 }}>
            <div
              style={{
                display: "flex",
                alignItems: "center",
                gap: 6,
                fontSize: 13,
                fontWeight: 600,
                color: "var(--text-strong)",
              }}
            >
              <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                中枢主脑 · Axon Core
              </span>
              {superSession?.status === "running" && <span className="ax-pulse-dot" />}
            </div>
            {(pendingDecisions > 0 || activeDelegations > 0) && (
              <div
                style={{
                  display: "flex",
                  alignItems: "center",
                  gap: 6,
                  marginTop: 2,
                  fontSize: 11,
                  color: "var(--muted)",
                  flexWrap: "wrap",
                }}
              >
                {pendingDecisions > 0 ? (
                  <span style={{ color: "var(--amber)", fontWeight: 600 }}>
                    {pendingDecisions} 项待决
                  </span>
                ) : activeDelegations > 0 ? (
                  <span style={{ color: "var(--emerald)", fontWeight: 600 }}>
                    {activeDelegations} 项专家任务
                  </span>
                ) : null}
              </div>
            )}
          </div>
        </button>

        {superChildSummary.totalCount > 0 && (
          <button
            type="button"
            className={`ax-super-children-bar ${effectiveSuperExpanded ? "is-expanded" : ""}`}
            aria-expanded={effectiveSuperExpanded}
            aria-label={
              effectiveSuperExpanded
                ? `收起中枢主脑的 ${superChildSummary.totalCount} 个子会话`
                : `展开中枢主脑的 ${superChildSummary.totalCount} 个子会话`
            }
            disabled={autoExpandMatches}
            title={
              autoExpandMatches
                ? `当前筛选命中 ${superChildSummary.totalCount} 个中枢主脑子会话`
                : effectiveSuperExpanded
                ? "点击折叠中枢主脑子会话"
                : "点击展开中枢主脑子会话"
            }
            onClick={() => setSuperChildrenExpanded((v) => !v)}
          >
            {effectiveSuperExpanded ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
            <CornerDownRight size={11} />
            <span>
              {autoExpandMatches
                ? `命中 ${superChildSummary.totalCount} 个子会话`
                : effectiveSuperExpanded
                ? `收起 ${superChildSummary.totalCount} 个子会话`
                : `${superChildSummary.totalCount} 个子会话`}
            </span>
            {superChildSummary.runningCount > 0 && (
              <span className="ax-child-running-pill">
                <span className="ax-pulse-dot" />
                <span>{superChildSummary.runningCount} 运行中</span>
              </span>
            )}
          </button>
        )}
      </div>

      {/* Virtualized Session List (60fps for 1,750+ sessions) */}
      <div
        ref={scrollParentRef}
        className="ax-session-list-scroll"
        style={inSheet ? { padding: "4px 0 12px" } : undefined}
      >
        {rows.length === 0 ? (
          <div
            style={{
              padding: "28px 14px",
              textAlign: "center",
              fontSize: 12.5,
              color: "var(--muted)",
            }}
          >
            {tagFilter || query.trim()
              ? "没有匹配的会话"
              : categoryFilter !== "all"
              ? "当前分类下暂无会话"
              : "暂无会话，点击上方「新建对话」开始"}
          </div>
        ) : (
          <div
            style={{
              height: `${rowVirtualizer.getTotalSize()}px`,
              width: "100%",
              position: "relative",
            }}
          >
            {rowVirtualizer.getVirtualItems().map((virtualRow) => {
              const row = rows[virtualRow.index];
              if (!row) return null;

              if (row.kind === "section") {
                const isClickable = Boolean(row.collapsible) && !autoExpandMatches;
                return (
                  <div
                    key={row.key}
                    data-index={virtualRow.index}
                    ref={rowVirtualizer.measureElement}
                    style={{
                      position: "absolute",
                      top: 0,
                      left: 0,
                      width: "100%",
                      transform: `translateY(${virtualRow.start}px)`,
                      paddingBottom: 3,
                    }}
                  >
                    {isClickable ? (
                      <button
                        type="button"
                        className={`ax-session-section-row is-collapsible ${
                          row.expanded ? "is-expanded" : ""
                        }`}
                        aria-expanded={row.expanded}
                        onClick={() => {
                          if (row.sectionId === "super_children") {
                            setSuperChildrenExpanded((v) => !v);
                          } else if (row.sectionId === "detached_children") {
                            setDetachedExpanded((v) => !v);
                          }
                        }}
                      >
                        {row.expanded ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
                        <span>{row.label}</span>
                        <span className="ax-session-section-count">{row.count}</span>
                        {(row.runningCount ?? 0) > 0 && (
                          <span className="ax-child-running-pill">
                            <span className="ax-pulse-dot" />
                            <span>{row.runningCount} 运行中</span>
                          </span>
                        )}
                        <span className="ax-session-section-action">
                          {row.expanded ? "收起" : "展开"}
                        </span>
                      </button>
                    ) : (
                      <div className="ax-session-section-row">
                        <span>{row.label}</span>
                        <span className="ax-session-section-count">{row.count}</span>
                        {(row.runningCount ?? 0) > 0 && (
                          <span className="ax-child-running-pill">
                            <span className="ax-pulse-dot" />
                            <span>{row.runningCount} 运行中</span>
                          </span>
                        )}
                      </div>
                    )}
                  </div>
                );
              }

              const s = row.session;
              const isActive = s.id === selectedSessionId;
              const isRunning =
                s.status === "running" || (isActive && activeTurnRunning);
              const isArchived = s.status === "archived";
              const isConfirming = confirmDeleteId === s.id;
              const isEditingCat = editingCatId === s.id;
              const isChecked = selectedIdSet.has(s.id);
              const nodeLabel = s.node_id ? nodeLabelMap.get(s.node_id) : undefined;
              const adapter = s.active_worker?.adapter_name || "pi";
              const catMeta = getSessionCategoryMeta(s.category);
              const firstTag = tagFilter || s.tags?.[0];
              const showActions = actionsId === s.id && !selectMode && !isConfirming && !isEditingCat;
              const isChildRow = row.depth > 0;

              return (
                <div
                  key={row.key}
                  data-index={virtualRow.index}
                  ref={rowVirtualizer.measureElement}
                  className={
                    isChildRow
                      ? `ax-session-tree-slot is-depth-${row.depth} ${
                          row.isLastChild ? "is-last-child" : ""
                        }`
                      : undefined
                  }
                  style={{
                    position: "absolute",
                    top: 0,
                    left: 0,
                    width: "100%",
                    transform: `translateY(${virtualRow.start}px)`,
                    paddingBottom: 3,
                  }}
                >
                  <div
                    role="button"
                    tabIndex={0}
                    className={`ax-session-item ${isActive ? "is-active" : ""} ${
                      isChecked ? "is-selected" : ""
                    } ${isChildRow ? "is-child" : ""} ${
                      row.childCount > 0 ? "has-children" : ""
                    }`}
                    style={{ position: "relative" }}
                    onBlur={(e) => {
                      if (showActions && e.relatedTarget && !e.currentTarget.contains(e.relatedTarget)) setActionsId(null);
                    }}
                    onClick={() => {
                      if (selectMode) {
                        toggleSelectOne(s.id);
                        return;
                      }
                      if (!isConfirming && !isEditingCat) onSelectSession(s.id);
                    }}
                    onKeyDown={(e) => {
                      if (e.key === "Escape") setActionsId(null);
                      if (e.target !== e.currentTarget) return;
                      if (e.key === "Enter" || e.key === " ") {
                        e.preventDefault();
                        if (selectMode) {
                          toggleSelectOne(s.id);
                        } else if (!isConfirming && !isEditingCat) {
                          onSelectSession(s.id);
                        }
                      }
                    }}
                  >
                    <div
                      style={{
                        display: "flex",
                        alignItems: "center",
                        gap: 6,
                        minWidth: 0,
                        width: "100%",
                      }}
                    >
                      {selectMode && (
                        <input
                          type="checkbox"
                          checked={isChecked}
                          aria-label={`选择会话 ${s.title || s.id}`}
                          onClick={(e) => e.stopPropagation()}
                          onChange={() => toggleSelectOne(s.id)}
                          style={{ accentColor: "var(--accent)", margin: 0, flexShrink: 0 }}
                        />
                      )}
                      {isChildRow && (
                        <CornerDownRight
                          size={11}
                          className="ax-session-child-icon"
                          aria-hidden="true"
                        />
                      )}
                      {isRunning && (
                        <span className="ax-pulse-dot" title="智能体正在运行中" />
                      )}
                      <span
                        className="ax-session-title"
                        style={{ flex: 1 }}
                        title={
                          s.summary
                            ? `${s.title}\nID: ${s.id}\n${s.summary}`
                            : `${s.title || s.id}\nID: ${s.id}`
                        }
                      >
                        {s.title || s.id}
                      </span>
                      {!isConfirming && !selectMode && !isEditingCat && (
                        <div className={`ax-session-controls ${inSheet || showActions ? "is-visible" : ""}`}>
                          <button
                            type="button"
                            className={`ax-icon-btn ${s.pinned ? "is-pinned" : ""}`}
                            disabled={mutatingId !== null}
                            title={s.pinned ? "取消置顶" : "置顶对话"}
                            aria-label={s.pinned ? "取消置顶" : "置顶对话"}
                            onClick={(e) => {
                              e.stopPropagation();
                              void handleQuickPatch(s.id, { pinned: !s.pinned });
                            }}
                          >
                            <Pin size={13} fill={s.pinned ? "currentColor" : "none"} />
                          </button>
                          <button
                            type="button"
                            className="ax-icon-btn"
                            title="更多操作"
                            aria-label="更多操作"
                            aria-expanded={showActions}
                            onClick={(e) => {
                              e.stopPropagation();
                              setActionsId(showActions ? null : s.id);
                            }}
                          >
                            <Ellipsis size={15} />
                          </button>
                        </div>
                      )}
                    </div>

                    {row.parentTitle && !showActions && !isEditingCat && !isConfirming && (
                      <div
                        className="ax-session-parent-hint"
                        title={`所属父会话：${row.parentTitle}`}
                      >
                        <CornerDownRight size={10} aria-hidden="true" />
                        <span>{row.parentTitle}</span>
                      </div>
                    )}

                    {showActions ? (
                      <div className="ax-session-actions" onClick={(e) => e.stopPropagation()}>
                        {onForkSession && (
                          <button
                            type="button"
                            disabled={mutatingId !== null}
                            onClick={async () => {
                              setMutatingId(s.id);
                              try {
                                await onForkSession(s.id);
                                setActionsId(null);
                              } finally {
                                setMutatingId(null);
                              }
                            }}
                          >
                            <GitFork size={12} /> 分叉
                          </button>
                        )}
                        <button type="button" onClick={() => {
                          setActionsId(null);
                          setEditingCatId(s.id);
                        }}>
                          <Tag size={12} /> 修改分类
                        </button>
                        <button type="button" disabled={mutatingId !== null || isRunning}
                          onClick={() => void handleQuickPatch(s.id, { archived: !isArchived })}>
                          {isArchived ? <ArchiveRestore size={12} /> : <Archive size={12} />}
                          {isArchived ? "恢复" : "归档"}
                        </button>
                        <button type="button" onClick={() => {
                          setActionsId(null);
                          setConfirmDeleteId(s.id);
                        }}>
                          <Trash2 size={12} /> 删除
                        </button>
                      </div>
                    ) : isEditingCat ? (
                      <div
                        className="ax-inline-cat-picker"
                        onClick={(e) => e.stopPropagation()}
                      >
                        {availableCategories.map((key) => {
                          const meta = getSessionCategoryMeta(key);
                          if (!meta) return null;
                          const selected = s.category === key;
                          return (
                            <button
                              key={key}
                              type="button"
                              disabled={mutatingId === s.id}
                              className={`ax-cat-chip ${meta.className} ${
                                selected ? "is-picked" : ""
                              }`}
                              onClick={() =>
                                void handleQuickPatch(s.id, { category: key })
                              }
                            >
                              {meta.shortLabel}
                            </button>
                          );
                        })}
                        <button
                          type="button"
                          className="ax-icon-btn"
                          style={{ width: 20, height: 20, marginLeft: "auto" }}
                          aria-label="取消分类编辑"
                          onClick={() => setEditingCatId(null)}
                        >
                          <X size={11} />
                        </button>
                      </div>
                    ) : isConfirming ? (
                      <div
                        className="session-confirm-row"
                        style={{ marginTop: 2 }}
                        onClick={(e) => e.stopPropagation()}
                      >
                        <span style={{ fontSize: 11.5 }}>确认删除？</span>
                        <div className="session-confirm-actions">
                          <button
                            type="button"
                            className="ax-btn ax-btn-danger ax-btn-sm"
                            style={{ padding: "2px 8px", fontSize: 11 }}
                            disabled={deletingId === s.id}
                            onClick={() => void handleConfirmDelete(s.id)}
                          >
                            {deletingId === s.id ? "删除中" : "删除"}
                          </button>
                          <button
                            type="button"
                            className="ax-btn ax-btn-sm"
                            style={{ padding: "2px 8px", fontSize: 11 }}
                            disabled={deletingId === s.id}
                            onClick={() => setConfirmDeleteId(null)}
                          >
                            取消
                          </button>
                        </div>
                      </div>
                    ) : (
                      <div className="ax-session-meta" style={{ minWidth: 0 }}>
                        {catMeta && (
                          <span
                            className={`ax-cat-chip ${catMeta.className}`}
                            title={`分类：${catMeta.label}`}
                          >
                            {catMeta.shortLabel}
                          </span>
                        )}
                        <span className={`worker-chip micro w-${adapter}`}>
                          {adapter}
                        </span>
                        {firstTag ? (
                          <button type="button" className="ax-session-tag"
                            title={s.tags?.join(" · ")} disabled={selectMode}
                            aria-pressed={tagFilter === firstTag}
                            onClick={(e) => {
                              e.stopPropagation();
                              setTagFilter(tagFilter ? "" : firstTag);
                            }}>
                            {firstTag}
                          </button>
                        ) : (
                          <DeviceBadge
                            nodeId={s.node_id}
                            label={
                              nodeLabel ||
                              (s.origin_host && s.origin_host !== "cloud" ? s.origin_host : undefined)
                            }
                          />
                        )}
                        {s.branch && !firstTag && (
                          <span
                            style={{
                              overflow: "hidden",
                              textOverflow: "ellipsis",
                              whiteSpace: "nowrap",
                              fontSize: 10.5,
                              opacity: 0.85,
                            }}
                            title={`分支：${s.branch}`}
                          >
                            {s.branch}
                          </span>
                        )}
                        <span className="ax-session-time">{formatRelativeTime(s.updated_at)}</span>
                      </div>
                    )}

                    {row.childCount > 0 && !showActions && !isEditingCat && !isConfirming && (
                      <button
                        type="button"
                        className={`ax-session-children-toggle ${row.expanded ? "is-expanded" : ""}`}
                        aria-expanded={row.expanded}
                        aria-label={
                          row.expanded
                            ? `折叠 ${s.title || s.id} 的 ${row.childCount} 个子会话`
                            : `展开 ${s.title || s.id} 的 ${row.childCount} 个子会话`
                        }
                        disabled={autoExpandMatches}
                        onClick={(e) => {
                          e.stopPropagation();
                          toggleExpandParent(s.id);
                        }}
                      >
                        {row.expanded ? <ChevronDown size={11} /> : <ChevronRight size={11} />}
                        <CornerDownRight size={10} />
                        <span>
                          {autoExpandMatches
                            ? `命中 ${row.childCount} 个子会话`
                            : row.expanded
                            ? `收起 ${row.childCount} 个子会话`
                            : `${row.childCount} 个子会话`}
                        </span>
                        {row.runningChildCount > 0 && (
                          <span className="ax-child-running-pill">
                            <span className="ax-pulse-dot" />
                            <span>{row.runningChildCount} 运行中</span>
                          </span>
                        )}
                      </button>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        )}
        {hasMoreSessions && onLoadAllSessions && (
          <div style={{ padding: "8px 10px 12px", textAlign: "center" }}>
            <button
              type="button"
              className="btn ghost xs"
              style={{ width: "100%", justifyContent: "center" }}
              disabled={loadingAllSessions}
              onClick={onLoadAllSessions}
            >
              {loadingAllSessions
                ? "正在加载全部历史..."
                : `加载全部历史会话（当前 ${sessions.length} / 共 ${totalSessionsCount} 条）`}
            </button>
          </div>
        )}
      </div>

      {/* Multi-select Batch Action Footer */}
      {selectMode && (
        <div className="ax-batch-footer">
          <div className="ax-batch-footer-top">
            <span style={{ fontSize: 11.5, fontWeight: 600, color: "var(--text-strong)" }}>
              已选 {selectedIds.length} 条
            </span>
            <div style={{ display: "flex", gap: 6 }}>
              <button
                type="button"
                className="ax-hygiene-toggle"
                disabled={visibleSessions.length === 0}
                onClick={() =>
                  setSelectedIds(
                    allVisibleSelected ? [] : visibleSessions.map((s) => s.id)
                  )
                }
              >
                {allVisibleSelected ? "全不选" : "全选当前"}
              </button>
            </div>
          </div>

          <div className="ax-batch-footer-row">
            <div style={{ flex: 1, minWidth: 0 }}>
              <SelectMenu
                value={batchCategory}
                variant="compact"
                direction="up"
                fullWidth
                ariaLabel="批量设置分类"
                menuTitle="批量归类为"
                options={availableCategories.map((k) => ({
                  value: k,
                  label: getSessionCategoryMeta(k)?.label ?? k,
                }))}
                onChange={setBatchCategory}
              />
            </div>
            <button
              type="button"
              className="ax-btn ax-btn-sm"
              disabled={batchBusy || selectedIds.length === 0}
              onClick={() => void handleBatchAction("set_category")}
            >
              归类
            </button>
          </div>

          <div className="ax-batch-footer-row">
            <button
              type="button"
              className="ax-btn ax-btn-sm"
              style={{ flex: 1 }}
              disabled={batchBusy || selectedIds.length === 0}
              onClick={() =>
                void handleBatchAction(
                  categoryFilter === "archived" ? "unarchive" : "archive"
                )
              }
            >
              {categoryFilter === "archived" ? (
                <>
                  <ArchiveRestore size={12} />
                  <span>批量恢复</span>
                </>
              ) : (
                <>
                  <Archive size={12} />
                  <span>批量归档</span>
                </>
              )}
            </button>
            {confirmBatchDelete ? (
              <button
                type="button"
                className="ax-btn ax-btn-danger ax-btn-sm"
                style={{ flex: 1 }}
                disabled={batchBusy || selectedIds.length === 0}
                onClick={() => void handleBatchAction("delete")}
              >
                <Trash2 size={12} />
                <span>确认删除 ({selectedIds.length})</span>
              </button>
            ) : (
              <button
                type="button"
                className="ax-btn ax-btn-danger ax-btn-sm"
                style={{ flex: 1 }}
                disabled={batchBusy || selectedIds.length === 0}
                onClick={() => setConfirmBatchDelete(true)}
              >
                <Trash2 size={12} />
                <span>批量删除</span>
              </button>
            )}
          </div>
        </div>
      )}
    </>
  );

  if (inSheet) {
    return (
      <div className="ax-session-sheet">
        {innerContent}
      </div>
    );
  }

  return (
    <aside className="ax-session-sidebar" aria-label="会话列表">
      {innerContent}
    </aside>
  );
}
