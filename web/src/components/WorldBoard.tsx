import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
  ArrowRight,
  ArrowUpRight,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  GitBranch,
  Globe,
  History,
  Layers,
  Link2,
  Loader2,
  RefreshCw,
  Search,
  Sparkles,
  Tag,
  X,
  Zap,
} from "lucide-react";
import {
  getWorldCaseDetail,
  getWorldOverview,
  listWorldCases,
  resolveWorldCase,
} from "../api/client";
import type {
  CaseKind,
  CaseRelationType,
  CaseStatus,
  WorldCase,
  WorldCaseDetail,
  WorldCaseRelation,
  WorldOverview,
} from "../types";

export interface WorldBoardProps {
  zone?: string;
  refreshTick?: number;
  onOpenSession: (sessionId: string) => void;
}

type QuickFilter =
  | "all_active"
  | "waiting_user"
  | "incident"
  | "rsi"
  | "coding"
  | "group_topic";

const KIND_META: Record<CaseKind | string, { label: string; cls: string }> = {
  incident: { label: "线上告警", cls: "incident" },
  rsi: { label: "RSI", cls: "rsi" },
  coding: { label: "研发编码", cls: "coding" },
  group_topic: { label: "群话题", cls: "group_topic" },
  research: { label: "调研", cls: "research" },
  general: { label: "通用", cls: "general" },
};

const STATUS_META: Record<CaseStatus | string, { label: string; cls: string }> = {
  waiting_user: { label: "待拍板", cls: "waiting" },
  investigating: { label: "排查中", cls: "investigating" },
  open: { label: "进行中", cls: "open" },
  resolved: { label: "已闭环", cls: "resolved" },
  archived: { label: "已归档", cls: "archived" },
};

const RELATION_META: Record<
  CaseRelationType | string,
  { icon: string; label: string; cls: string }
> = {
  risk_cluster: { icon: "⚠️", label: "风险簇", cls: "risk" },
  same_root_cause: { icon: "🔗", label: "同根因并案", cls: "root" },
  same_incident: { icon: "📌", label: "同事故", cls: "incident" },
  follow_up_of: { icon: "↳", label: "衍生自", cls: "followup" },
  blocks: { icon: "🚫", label: "阻塞", cls: "blocks" },
  related: { icon: "📎", label: "关联", cls: "related" },
};

const EVENT_KIND_LABEL: Record<string, string> = {
  created: "创建",
  progress: "进展",
  alert: "告警",
  delegation_done: "专家完成",
  decision_created: "待决卡",
  decision_resolved: "已拍板",
  merged: "并案",
  resolved: "闭环",
};

const PRIORITY_RANK: Record<string, number> = {
  P0: 0,
  P1: 1,
  P2: 2,
  P3: 3,
};

function isClosedStatus(status: string): boolean {
  return status === "resolved" || status === "archived";
}

function formatRelativeOrClock(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  const diffSec = Math.floor((Date.now() - d.getTime()) / 1000);
  if (diffSec >= 0 && diffSec < 60) return "刚刚";
  if (diffSec >= 60 && diffSec < 3600) return `${Math.floor(diffSec / 60)}m 前`;
  const now = new Date();
  const sameDay =
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate();
  const hhmm = d.toLocaleTimeString("zh-CN", {
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
  });
  if (sameDay) return hhmm;
  return `${d.getMonth() + 1}/${d.getDate()} ${hhmm}`;
}

function formatClockSec(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleTimeString("zh-CN", {
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hour12: false,
  });
}

function priorityClass(priority?: string): string {
  const p = (priority || "P2").toUpperCase();
  if (p === "P0") return "p0";
  if (p === "P1") return "p1";
  if (p === "P3") return "p3";
  return "p2";
}

function sortCases(list: WorldCase[]): WorldCase[] {
  return [...list].sort((a, b) => {
    const aClosed = isClosedStatus(a.status) ? 1 : 0;
    const bClosed = isClosedStatus(b.status) ? 1 : 0;
    if (aClosed !== bClosed) return aClosed - bClosed;

    const aWait = a.status === "waiting_user" ? 0 : 1;
    const bWait = b.status === "waiting_user" ? 0 : 1;
    if (aWait !== bWait) return aWait - bWait;

    const ap = PRIORITY_RANK[(a.priority || "P2").toUpperCase()] ?? 2;
    const bp = PRIORITY_RANK[(b.priority || "P2").toUpperCase()] ?? 2;
    if (ap !== bp) return ap - bp;

    const at = Date.parse(a.last_event_at || a.updated_at || "") || 0;
    const bt = Date.parse(b.last_event_at || b.updated_at || "") || 0;
    return bt - at;
  });
}

export function WorldBoard({ zone, refreshTick = 0, onOpenSession }: WorldBoardProps) {
  const [overview, setOverview] = useState<WorldOverview | null>(null);
  const [closedCases, setClosedCases] = useState<WorldCase[] | null>(null);
  const [loading, setLoading] = useState<boolean>(true);
  const [refreshing, setRefreshing] = useState<boolean>(false);
  const [error, setError] = useState<string>("");

  const [quickFilter, setQuickFilter] = useState<QuickFilter>("all_active");
  const [includeClosed, setIncludeClosed] = useState<boolean>(false);
  const [searchQuery, setSearchQuery] = useState<string>("");

  const [expandedIds, setExpandedIds] = useState<Record<string, boolean>>({});
  const [detailsById, setDetailsById] = useState<Record<string, WorldCaseDetail>>({});
  const [detailLoadingIds, setDetailLoadingIds] = useState<Record<string, boolean>>({});
  const [detailErrors, setDetailErrors] = useState<Record<string, string>>({});
  const [resolvingIds, setResolvingIds] = useState<Record<string, boolean>>({});
  const [flashCaseId, setFlashCaseId] = useState<string>("");

  const cardRefs = useRef<Record<string, HTMLElement | null>>({});
  const pendingFocusIdRef = useRef<string>("");
  const overviewLoadedRef = useRef<boolean>(false);
  const expandedIdsRef = useRef(expandedIds);
  expandedIdsRef.current = expandedIds;

  const loadCaseDetail = useCallback(async (caseId: string, silent = false) => {
    if (!silent) {
      setDetailLoadingIds((prev) => ({ ...prev, [caseId]: true }));
    }
    setDetailErrors((prev) => {
      if (!prev[caseId]) return prev;
      const next = { ...prev };
      delete next[caseId];
      return next;
    });
    try {
      const detail = await getWorldCaseDetail(caseId);
      setDetailsById((prev) => ({ ...prev, [caseId]: detail }));
    } catch (err) {
      const msg = err instanceof Error ? err.message : "加载事件时间线失败";
      setDetailErrors((prev) => ({ ...prev, [caseId]: msg }));
    } finally {
      if (!silent) {
        setDetailLoadingIds((prev) => ({ ...prev, [caseId]: false }));
      }
    }
  }, []);

  const fetchBoard = useCallback(
    async (opts?: { silent?: boolean; forceClosed?: boolean }) => {
      const silent = Boolean(opts?.silent);
      const wantClosed = opts?.forceClosed ?? includeClosed;
      if (silent) {
        setRefreshing(true);
      } else {
        setLoading((prev) => prev || !overviewLoadedRef.current);
        setRefreshing(true);
      }
      try {
        const [ov, extraCases] = await Promise.all([
          getWorldOverview(zone),
          wantClosed
            ? listWorldCases({ zone, include_closed: true, limit: 120 })
            : Promise.resolve<WorldCase[] | null>(null),
        ]);
        overviewLoadedRef.current = true;
        setOverview(ov);
        if (wantClosed) {
          setClosedCases(extraCases ?? []);
        }
        setError("");

        // Silently keep already-expanded timelines fresh
        const openIds = Object.keys(expandedIdsRef.current).filter(
          (id) => expandedIdsRef.current[id]
        );
        if (openIds.length > 0) {
          void Promise.all(openIds.map((id) => loadCaseDetail(id, true)));
        }
      } catch (err) {
        const msg = err instanceof Error ? err.message : "加载活态势板失败";
        setError(msg);
      } finally {
        setLoading(false);
        setRefreshing(false);
      }
    },
    [zone, includeClosed, loadCaseDetail]
  );

  // Clear cached closed cases and details when switching compliance zone
  useEffect(() => {
    setClosedCases(null);
    setDetailsById({});
  }, [zone]);

  // Initial load + reload on zone / includeClosed / external refreshTick (world.updated)
  useEffect(() => {
    void fetchBoard({ silent: overviewLoadedRef.current });
  }, [fetchBoard, refreshTick]);

  // Gentle periodic background refresh while tab is visible so external sessions stay live
  useEffect(() => {
    const id = window.setInterval(() => {
      if (typeof document !== "undefined" && document.hidden) return;
      void fetchBoard({ silent: true });
    }, 20_000);
    return () => window.clearInterval(id);
  }, [fetchBoard]);

  // Merge overview cases with closed cases (when includeClosed is enabled)
  const allCases = useMemo(() => {
    const byId = new Map<string, WorldCase>();
    for (const c of overview?.cases ?? []) {
      byId.set(c.id, c);
    }
    if (includeClosed && closedCases) {
      for (const c of closedCases) {
        if (!byId.has(c.id)) {
          byId.set(c.id, c);
        }
      }
    }
    return sortCases(Array.from(byId.values()));
  }, [overview?.cases, closedCases, includeClosed]);

  const caseTitleMap = useMemo(() => {
    const map = new Map<string, WorldCase>();
    for (const c of allCases) {
      map.set(c.id, c);
    }
    for (const d of Object.values(detailsById)) {
      if (d?.case?.id && !map.has(d.case.id)) {
        map.set(d.case.id, d.case);
      }
    }
    return map;
  }, [allCases, detailsById]);

  // Build deduplicated relation index per case (combining overview + loaded details)
  const relationsByCase = useMemo(() => {
    const seenEdge = new Set<string>();
    const map = new Map<
      string,
      Array<{ rel: WorldCaseRelation; peerId: string; isReverse: boolean }>
    >();

    const addEdge = (rel: WorldCaseRelation) => {
      const edgeKey = rel.id || `${rel.case_id}|${rel.target_case_id}|${rel.relation}`;
      if (seenEdge.has(edgeKey)) return;
      seenEdge.add(edgeKey);

      const fwd = map.get(rel.case_id) ?? [];
      fwd.push({ rel, peerId: rel.target_case_id, isReverse: false });
      map.set(rel.case_id, fwd);

      if (rel.target_case_id && rel.target_case_id !== rel.case_id) {
        const rev = map.get(rel.target_case_id) ?? [];
        rev.push({ rel, peerId: rel.case_id, isReverse: true });
        map.set(rel.target_case_id, rev);
      }
    };

    for (const r of overview?.relations ?? []) {
      addEdge(r);
    }
    for (const d of Object.values(detailsById)) {
      for (const r of d?.relations ?? []) {
        addEdge(r);
      }
    }
    return map;
  }, [overview?.relations, detailsById]);

  // Apply quick filters + includeClosed + real-time search
  const filteredCases = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    return allCases.filter((c) => {
      const closed = isClosedStatus(c.status);
      if (!includeClosed && closed) return false;

      if (quickFilter === "waiting_user" && c.status !== "waiting_user") {
        return false;
      }
      if (
        quickFilter === "incident" ||
        quickFilter === "rsi" ||
        quickFilter === "coding" ||
        quickFilter === "group_topic"
      ) {
        if (c.kind !== quickFilter) return false;
      }

      if (q) {
        const haystack = [
          c.id,
          c.title,
          c.summary,
          c.next_action || "",
          c.primary_session_id || "",
          c.source_surface || "",
          ...(c.entities ?? []),
        ]
          .join(" ")
          .toLowerCase();
        if (!haystack.includes(q)) return false;
      }
      return true;
    });
  }, [allCases, includeClosed, quickFilter, searchQuery]);

  // Execute deferred scroll+highlight after filter change reveals a target Case
  useEffect(() => {
    const targetId = pendingFocusIdRef.current;
    if (!targetId) return;
    const el = cardRefs.current[targetId];
    if (!el) return;
    pendingFocusIdRef.current = "";
    el.scrollIntoView({ behavior: "smooth", block: "center" });
    setFlashCaseId(targetId);
    const t = window.setTimeout(() => {
      setFlashCaseId((cur) => (cur === targetId ? "" : cur));
    }, 1600);
    return () => window.clearTimeout(t);
  }, [filteredCases]);

  const toggleExpandCase = useCallback(
    (caseId: string) => {
      setExpandedIds((prev) => {
        const nextOpen = !prev[caseId];
        if (nextOpen && !detailsById[caseId] && !detailLoadingIds[caseId]) {
          void loadCaseDetail(caseId);
        }
        return { ...prev, [caseId]: nextOpen };
      });
    },
    [detailsById, detailLoadingIds, loadCaseDetail]
  );

  const handleJumpToRelatedCase = useCallback(
    (targetCaseId: string) => {
      if (!targetCaseId) return;
      const target = caseTitleMap.get(targetCaseId);
      const isVisible = filteredCases.some((c) => c.id === targetCaseId);

      // Expand target case timeline immediately
      setExpandedIds((prev) => ({ ...prev, [targetCaseId]: true }));
      if (!detailsById[targetCaseId]) {
        void loadCaseDetail(targetCaseId);
      }

      if (isVisible) {
        const el = cardRefs.current[targetCaseId];
        if (el) {
          el.scrollIntoView({ behavior: "smooth", block: "center" });
          setFlashCaseId(targetCaseId);
          window.setTimeout(() => {
            setFlashCaseId((cur) => (cur === targetCaseId ? "" : cur));
          }, 1600);
        }
        return;
      }

      // Reveal hidden target case by clearing conflicting filters / loading closed cases
      pendingFocusIdRef.current = targetCaseId;
      setQuickFilter("all_active");
      setSearchQuery("");
      if (!target || isClosedStatus(target.status)) {
        setIncludeClosed(true);
      }
    },
    [caseTitleMap, filteredCases, detailsById, loadCaseDetail]
  );

  const handleResolveCase = useCallback(
    async (c: WorldCase) => {
      if (resolvingIds[c.id]) return;
      setResolvingIds((prev) => ({ ...prev, [c.id]: true }));
      try {
        await resolveWorldCase(c.id, "resolved");
        await fetchBoard({ silent: true });
      } catch (err) {
        const msg = err instanceof Error ? err.message : "归档闭环失败";
        setError(msg);
      } finally {
        setResolvingIds((prev) => ({ ...prev, [c.id]: false }));
      }
    },
    [resolvingIds, fetchBoard]
  );

  const counts = overview?.counts ?? {
    active: 0,
    waiting_user: 0,
    investigating: 0,
    open: 0,
    resolved_24h: 0,
    relations: 0,
  };
  const inProgressCount = counts.investigating + counts.open;
  const effectiveZone = overview?.zone || zone || "";

  const kindCounts = useMemo(() => {
    const c = { incident: 0, rsi: 0, coding: 0, group_topic: 0 };
    for (const item of allCases) {
      if (!includeClosed && isClosedStatus(item.status)) continue;
      if (item.kind === "incident") c.incident += 1;
      else if (item.kind === "rsi") c.rsi += 1;
      else if (item.kind === "coding") c.coding += 1;
      else if (item.kind === "group_topic") c.group_topic += 1;
    }
    return c;
  }, [allCases, includeClosed]);

  return (
    <div className="wb-shell">
      <style>{WORLD_BOARD_CSS}</style>

      {/* Top Summary Capsule Bar */}
      <header className="wb-header">
        <div className="wb-summary-strip" role="region" aria-label="活态势统计">
          <button
            type="button"
            className={`wb-stat-pill is-waiting ${
              quickFilter === "waiting_user" ? "is-selected" : ""
            }`}
            onClick={() =>
              setQuickFilter((cur) =>
                cur === "waiting_user" ? "all_active" : "waiting_user"
              )
            }
            title="点击筛选待你拍板的事项"
          >
            <Zap size={13} />
            <span className="wb-stat-label">待你拍板</span>
            <strong className="wb-stat-num">{counts.waiting_user}</strong>
          </button>

          <button
            type="button"
            className={`wb-stat-pill is-active-run ${
              quickFilter === "all_active" && !includeClosed ? "is-selected" : ""
            }`}
            onClick={() => {
              setQuickFilter("all_active");
              setIncludeClosed(false);
            }}
            title="点击查看全部进行中事项"
          >
            <Layers size={13} />
            <span className="wb-stat-label">进行中</span>
            <strong className="wb-stat-num">{inProgressCount}</strong>
          </button>

          <button
            type="button"
            className={`wb-stat-pill is-resolved ${
              includeClosed ? "is-selected" : ""
            }`}
            onClick={() => setIncludeClosed((v) => !v)}
            title="点击切换是否包含已闭环事项"
          >
            <CheckCircle2 size={13} />
            <span className="wb-stat-label">24h 已闭环</span>
            <strong className="wb-stat-num">{counts.resolved_24h}</strong>
          </button>

          <div
            className="wb-stat-pill is-relations"
            title="世界模型中已建立的因果关联与风险簇边数"
          >
            <Link2 size={13} />
            <span className="wb-stat-label">因果关联</span>
            <strong className="wb-stat-num">{counts.relations}</strong>
          </div>
        </div>

        <div className="wb-header-right">
          {effectiveZone && (
            <span
              className={`wb-zone-pill is-${
                effectiveZone === "personal" ? "personal" : "corp"
              }`}
              title={`当前合规分区：${effectiveZone}`}
            >
              <Globe size={11} />
              <span>{effectiveZone === "personal" ? "personal" : "corp"}</span>
            </span>
          )}
          {overview?.generated_at && (
            <span className="wb-updated-at" title="上次刷新时间">
              {formatClockSec(overview.generated_at)}
            </span>
          )}
          <button
            type="button"
            className="wb-refresh-btn"
            onClick={() => void fetchBoard({ silent: true })}
            disabled={refreshing}
            title="手动刷新活态势板"
          >
            <RefreshCw size={13} className={refreshing ? "spin" : ""} />
            <span>刷新</span>
          </button>
        </div>
      </header>

      {/* Filter Pills + Real-time Search */}
      <div className="wb-toolbar">
        <div className="wb-filter-pills" role="tablist" aria-label="事项筛选">
          <button
            type="button"
            className={`wb-filter-pill ${
              quickFilter === "all_active" ? "is-active" : ""
            }`}
            onClick={() => setQuickFilter("all_active")}
          >
            全部活跃
            <span className="wb-pill-cnt">{counts.active}</span>
          </button>
          <button
            type="button"
            className={`wb-filter-pill ${
              quickFilter === "waiting_user" ? "is-active" : ""
            }`}
            onClick={() => setQuickFilter("waiting_user")}
          >
            待拍板
            {counts.waiting_user > 0 && (
              <span className="wb-pill-cnt is-warn">{counts.waiting_user}</span>
            )}
          </button>
          <button
            type="button"
            className={`wb-filter-pill ${
              quickFilter === "incident" ? "is-active" : ""
            }`}
            onClick={() => setQuickFilter("incident")}
          >
            线上告警
            {kindCounts.incident > 0 && (
              <span className="wb-pill-cnt">{kindCounts.incident}</span>
            )}
          </button>
          <button
            type="button"
            className={`wb-filter-pill ${
              quickFilter === "rsi" ? "is-active" : ""
            }`}
            onClick={() => setQuickFilter("rsi")}
          >
            RSI
            {kindCounts.rsi > 0 && (
              <span className="wb-pill-cnt">{kindCounts.rsi}</span>
            )}
          </button>
          <button
            type="button"
            className={`wb-filter-pill ${
              quickFilter === "coding" ? "is-active" : ""
            }`}
            onClick={() => setQuickFilter("coding")}
          >
            研发编码
            {kindCounts.coding > 0 && (
              <span className="wb-pill-cnt">{kindCounts.coding}</span>
            )}
          </button>
          <button
            type="button"
            className={`wb-filter-pill ${
              quickFilter === "group_topic" ? "is-active" : ""
            }`}
            onClick={() => setQuickFilter("group_topic")}
          >
            群话题
            {kindCounts.group_topic > 0 && (
              <span className="wb-pill-cnt">{kindCounts.group_topic}</span>
            )}
          </button>
          <button
            type="button"
            className={`wb-filter-pill wb-closed-toggle ${
              includeClosed ? "is-active" : ""
            }`}
            onClick={() => setIncludeClosed((v) => !v)}
            aria-pressed={includeClosed}
          >
            含已闭环
          </button>
        </div>

        <div className="wb-search-box">
          <Search size={13} className="wb-search-icon" />
          <input
            type="text"
            className="wb-search-input"
            value={searchQuery}
            onChange={(e) => setSearchQuery(e.target.value)}
            placeholder="搜索标题、摘要、实体、会话 ID..."
            aria-label="搜索活态势事项"
          />
          {searchQuery && (
            <button
              type="button"
              className="wb-search-clear"
              onClick={() => setSearchQuery("")}
              aria-label="清空搜索"
            >
              <X size={12} />
            </button>
          )}
        </div>
      </div>

      {/* Inline Error Banner */}
      {error && (
        <div className="wb-error-banner" role="alert">
          <AlertTriangle size={14} />
          <span>{error}</span>
          <button
            type="button"
            className="wb-error-retry"
            onClick={() => void fetchBoard({ silent: false })}
          >
            重试
          </button>
        </div>
      )}

      {/* Case List Viewport */}
      <div className="wb-scroll">
        <div className="wb-list">
          {loading && !overview ? (
            <div className="wb-empty-state">
              <Loader2 size={20} className="spin" />
              <p>正在同步全局活态势板与因果图谱...</p>
            </div>
          ) : filteredCases.length === 0 ? (
            <div className="wb-empty-state">
              <Sparkles size={20} />
              <p>
                {allCases.length === 0
                  ? "当前分区暂无活事项。你在话题群、普通群 /axon、告警监控或主脑下达的进展都会自动沉淀到这里。"
                  : "当前筛选条件下没有匹配的事项。"}
              </p>
              {(quickFilter !== "all_active" || searchQuery || !includeClosed) &&
                allCases.length > 0 && (
                  <button
                    type="button"
                    className="wb-reset-btn"
                    onClick={() => {
                      setQuickFilter("all_active");
                      setSearchQuery("");
                      setIncludeClosed(true);
                    }}
                  >
                    重置筛选并包含已闭环
                  </button>
                )}
            </div>
          ) : (
            filteredCases.map((c) => {
              const pCls = priorityClass(c.priority);
              const kindInfo = KIND_META[c.kind] || KIND_META.general;
              const statusInfo = STATUS_META[c.status] || STATUS_META.open;
              const closed = isClosedStatus(c.status);
              const rels = relationsByCase.get(c.id) ?? [];
              const isExpanded = Boolean(expandedIds[c.id]);
              const detail = detailsById[c.id];
              const isDetailLoading = Boolean(detailLoadingIds[c.id]);
              const detailErr = detailErrors[c.id];
              const isResolving = Boolean(resolvingIds[c.id]);

              return (
                <article
                  key={c.id}
                  ref={(el) => {
                    cardRefs.current[c.id] = el;
                  }}
                  className={`wb-card is-status-${statusInfo.cls} ${
                    closed ? "is-closed" : ""
                  } ${flashCaseId === c.id ? "is-flash" : ""}`}
                >
                  {/* Card Top Row */}
                  <div className="wb-card-top">
                    <div className="wb-card-badges">
                      <span className={`wb-prio-badge is-${pCls}`}>
                        {(c.priority || "P2").toUpperCase()}
                      </span>
                      <span className={`wb-kind-badge is-${kindInfo.cls}`}>
                        {kindInfo.label}
                      </span>
                      <span className={`wb-status-badge is-${statusInfo.cls}`}>
                        {c.status === "waiting_user" && <Zap size={10} />}
                        {closed && <CheckCircle2 size={10} />}
                        <span>{statusInfo.label}</span>
                      </span>
                      {c.audience === "public_group" && (
                        <span className="wb-audience-badge" title="共享群可见">
                          共享群
                        </span>
                      )}
                    </div>

                    <div className="wb-card-meta">
                      <span
                        className="wb-time"
                        title={`更新于 ${c.last_event_at || c.updated_at}`}
                      >
                        <Clock size={11} />
                        <span>
                          {formatRelativeOrClock(c.last_event_at || c.updated_at)}
                        </span>
                      </span>
                      <span className="wb-case-id" title={c.id}>
                        {c.id}
                      </span>
                    </div>
                  </div>

                  {/* Title & Summary */}
                  <h3 className="wb-card-title">{c.title || c.id}</h3>
                  {c.summary && <p className="wb-card-summary">{c.summary}</p>}

                  {/* Next Action Strip */}
                  {c.next_action && !closed && (
                    <div className="wb-next-action">
                      <ArrowRight size={12} className="wb-next-icon" />
                      <span className="wb-next-label">下一步</span>
                      <span className="wb-next-text">{c.next_action}</span>
                    </div>
                  )}

                  {/* Entities Tags */}
                  {c.entities && c.entities.length > 0 && (
                    <div className="wb-entities-row" aria-label="关联实体">
                      <Tag size={11} className="wb-entities-icon" />
                      {c.entities.map((ent, idx) => (
                        <button
                          key={`${c.id}_ent_${idx}`}
                          type="button"
                          className="wb-entity-chip"
                          onClick={() => setSearchQuery(ent)}
                          title={`点击按「${ent}」筛选相关事项`}
                        >
                          {ent}
                        </button>
                      ))}
                    </div>
                  )}

                  {/* Relation Graph Badges */}
                  {rels.length > 0 && (
                    <div className="wb-relations-row" aria-label="因果关联">
                      {rels.map(({ rel, peerId, isReverse }) => {
                        const meta =
                          RELATION_META[rel.relation] || RELATION_META.related;
                        const peer = caseTitleMap.get(peerId);
                        const peerLabel = peer?.title
                          ? peer.title.length > 28
                            ? `${peer.title.slice(0, 28)}…`
                            : peer.title
                          : peerId;
                        const dirLabel =
                          rel.relation === "follow_up_of" && isReverse
                            ? "衍生出"
                            : meta.label;
                        const tipParts = [
                          `${meta.icon} ${dirLabel} → ${peer?.title || peerId}`,
                        ];
                        if (rel.evidence) tipParts.push(`依据：${rel.evidence}`);
                        if (rel.confidence > 0) {
                          tipParts.push(
                            `置信度：${Math.round(rel.confidence * 100)}%`
                          );
                        }
                        return (
                          <button
                            key={`${rel.id}_${peerId}`}
                            type="button"
                            className={`wb-rel-badge is-${meta.cls}`}
                            onClick={() => handleJumpToRelatedCase(peerId)}
                            title={tipParts.join("\n")}
                          >
                            <span className="wb-rel-kind">
                              {meta.icon} {dirLabel}
                            </span>
                            <span className="wb-rel-peer">{peerLabel}</span>
                          </button>
                        );
                      })}
                    </div>
                  )}

                  {/* Card Action Footer */}
                  <footer className="wb-card-footer">
                    <button
                      type="button"
                      className="wb-timeline-toggle"
                      onClick={() => toggleExpandCase(c.id)}
                      aria-expanded={isExpanded}
                    >
                      {isExpanded ? (
                        <ChevronDown size={13} />
                      ) : (
                        <ChevronRight size={13} />
                      )}
                      <History size={12} />
                      <span>
                        {isExpanded
                          ? "收起时间线"
                          : detail?.events
                          ? `完整时间线（${detail.events.length}）`
                          : "查看完整时间线"}
                      </span>
                    </button>

                    <div className="wb-card-actions">
                      {c.primary_session_id && (
                        <button
                          type="button"
                          className="wb-action-btn is-session"
                          onClick={() => onOpenSession(c.primary_session_id!)}
                          title={`跳转到关联会话 ${c.primary_session_id}`}
                        >
                          <GitBranch size={12} />
                          <span>打开关联会话</span>
                          <ArrowUpRight size={12} />
                        </button>
                      )}
                      {!closed && (
                        <button
                          type="button"
                          className="wb-action-btn is-resolve"
                          disabled={isResolving}
                          onClick={() => void handleResolveCase(c)}
                          title="将此事项标记为已闭环归档"
                        >
                          {isResolving ? (
                            <Loader2 size={12} className="spin" />
                          ) : (
                            <CheckCircle2 size={12} />
                          )}
                          <span>归档闭环</span>
                        </button>
                      )}
                    </div>
                  </footer>

                  {/* Expandable Chronological Timeline */}
                  {isExpanded && (
                    <div className="wb-timeline-panel">
                      {isDetailLoading && !detail ? (
                        <div className="wb-timeline-loading">
                          <Loader2 size={13} className="spin" />
                          <span>加载事件时间线...</span>
                        </div>
                      ) : detailErr ? (
                        <div className="wb-timeline-err">
                          <AlertTriangle size={12} />
                          <span>{detailErr}</span>
                          <button
                            type="button"
                            className="wb-inline-link"
                            onClick={() => void loadCaseDetail(c.id)}
                          >
                            重试
                          </button>
                        </div>
                      ) : !detail?.events || detail.events.length === 0 ? (
                        <div className="wb-timeline-empty">暂无历史事件记录</div>
                      ) : (
                        <ol className="wb-events-list">
                          {detail.events.map((ev) => (
                            <li key={ev.id} className={`wb-event-item kind-${ev.kind}`}>
                              <span className="wb-event-time">
                                {formatRelativeOrClock(ev.occurred_at)}
                              </span>
                              <span className="wb-event-dot" />
                              <div className="wb-event-body">
                                <div className="wb-event-head">
                                  <span className="wb-event-kind">
                                    {EVENT_KIND_LABEL[ev.kind] || ev.kind}
                                  </span>
                                  {ev.source && (
                                    <span className="wb-event-source">
                                      {ev.source}
                                    </span>
                                  )}
                                  {ev.session_id &&
                                    ev.session_id !== c.primary_session_id && (
                                      <button
                                        type="button"
                                        className="wb-inline-link"
                                        onClick={() => onOpenSession(ev.session_id!)}
                                      >
                                        查看会话
                                      </button>
                                    )}
                                </div>
                                <div className="wb-event-fact">{ev.fact}</div>
                              </div>
                            </li>
                          ))}
                        </ol>
                      )}
                    </div>
                  )}
                </article>
              );
            })
          )}
        </div>
      </div>
    </div>
  );
}

const WORLD_BOARD_CSS = `
.wb-shell {
  display: flex;
  flex-direction: column;
  flex: 1;
  min-height: 0;
  width: 100%;
  background: var(--bg);
  color: var(--text);
  overflow: hidden;
}

.wb-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 18px;
  border-bottom: 1px solid var(--border);
  background: var(--surface);
  flex-shrink: 0;
  flex-wrap: wrap;
}

.wb-summary-strip {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.wb-stat-pill {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 5px 11px;
  border-radius: 999px;
  border: 1px solid var(--border);
  background: var(--surface-elev);
  color: var(--text-secondary);
  font-size: 12px;
  line-height: 1.2;
  transition: border-color 0.14s ease, background 0.14s ease, transform 0.12s ease;
}

button.wb-stat-pill {
  cursor: pointer;
}

button.wb-stat-pill:hover {
  border-color: var(--border-strong);
  background: var(--surface-hover);
}

.wb-stat-pill.is-selected {
  border-color: var(--accent-border);
  background: var(--accent-soft);
  color: var(--text-strong);
}

.wb-stat-pill.is-waiting {
  color: var(--amber);
}

.wb-stat-pill.is-waiting.is-selected {
  border-color: color-mix(in srgb, var(--amber) 45%, var(--border));
  background: var(--amber-soft);
}

.wb-stat-pill.is-resolved.is-selected {
  border-color: color-mix(in srgb, var(--emerald) 40%, var(--border));
  background: var(--emerald-soft);
  color: var(--emerald);
}

.wb-stat-label {
  font-weight: 500;
}

.wb-stat-num {
  font-family: var(--mono);
  font-size: 12.5px;
  font-weight: 700;
  color: var(--text-strong);
}

.wb-stat-pill.is-waiting .wb-stat-num {
  color: var(--amber);
}

.wb-header-right {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-left: auto;
}

.wb-zone-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 8px;
  border-radius: 999px;
  font-family: var(--mono);
  font-size: 11px;
  font-weight: 600;
  border: 1px solid var(--ax-corp-bd, var(--border));
  background: var(--ax-corp-bg, var(--surface-elev));
  color: var(--ax-corp-fg, var(--text-secondary));
}

.wb-zone-pill.is-personal {
  border-color: var(--ax-personal-bd, var(--border));
  background: var(--ax-personal-bg, var(--amber-soft));
  color: var(--ax-personal-fg, var(--amber));
}

.wb-updated-at {
  font-family: var(--mono);
  font-size: 11px;
  color: var(--muted);
}

.wb-refresh-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 5px 10px;
  border-radius: 8px;
  border: 1px solid var(--border);
  background: var(--surface);
  color: var(--text-secondary);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: border-color 0.14s ease, color 0.14s ease, background 0.14s ease;
}

.wb-refresh-btn:hover:not(:disabled) {
  border-color: var(--border-strong);
  background: var(--surface-hover);
  color: var(--text-strong);
}

.wb-refresh-btn:disabled {
  opacity: 0.6;
  cursor: not-allowed;
}

.wb-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 9px 18px;
  border-bottom: 1px solid var(--border);
  background: var(--rail-bg);
  flex-shrink: 0;
  flex-wrap: wrap;
}

.wb-filter-pills {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.wb-filter-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 4px 10px;
  border-radius: 999px;
  border: 1px solid var(--border);
  background: var(--surface);
  color: var(--text-secondary);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: all 0.14s ease;
  white-space: nowrap;
}

.wb-filter-pill:hover {
  border-color: var(--border-strong);
  color: var(--text-strong);
}

.wb-filter-pill.is-active {
  border-color: var(--accent);
  background: var(--accent);
  color: var(--accent-fg);
}

.wb-filter-pill.wb-closed-toggle.is-active {
  border-color: color-mix(in srgb, var(--emerald) 55%, var(--border));
  background: var(--emerald-soft);
  color: var(--emerald);
}

.wb-pill-cnt {
  font-family: var(--mono);
  font-size: 10.5px;
  padding: 0 5px;
  border-radius: 999px;
  background: var(--surface-elev);
  color: var(--text-secondary);
}

.wb-filter-pill.is-active .wb-pill-cnt {
  background: rgba(255, 255, 255, 0.22);
  color: inherit;
}

.wb-pill-cnt.is-warn {
  background: var(--amber-soft);
  color: var(--amber);
}

.wb-search-box {
  position: relative;
  display: flex;
  align-items: center;
  min-width: 220px;
  flex: 0 1 280px;
}

.wb-search-icon {
  position: absolute;
  left: 9px;
  color: var(--muted);
  pointer-events: none;
}

.wb-search-input {
  width: 100%;
  height: 30px;
  padding: 0 26px 0 28px;
  border-radius: 8px;
  border: 1px solid var(--border);
  background: var(--surface);
  color: var(--text);
  font-size: 12.5px;
  outline: none;
  transition: border-color 0.14s ease, box-shadow 0.14s ease;
}

.wb-search-input::placeholder {
  color: var(--muted);
}

.wb-search-input:focus {
  border-color: var(--accent-border);
  box-shadow: 0 0 0 2px var(--accent-soft);
}

.wb-search-clear {
  position: absolute;
  right: 6px;
  width: 18px;
  height: 18px;
  border: none;
  border-radius: 999px;
  background: transparent;
  color: var(--muted);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
}

.wb-search-clear:hover {
  background: var(--surface-hover);
  color: var(--text-strong);
}

.wb-error-banner {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 18px;
  background: var(--red-soft);
  color: var(--red);
  border-bottom: 1px solid color-mix(in srgb, var(--red) 28%, var(--border));
  font-size: 12.5px;
  flex-shrink: 0;
}

.wb-error-retry {
  margin-left: auto;
  padding: 2px 9px;
  border-radius: 6px;
  border: 1px solid color-mix(in srgb, var(--red) 40%, var(--border));
  background: var(--surface);
  color: var(--red);
  font-size: 11.5px;
  cursor: pointer;
}

.wb-scroll {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: 14px 18px 28px;
}

.wb-list {
  max-width: 960px;
  margin: 0 auto;
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.wb-empty-state {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 10px;
  padding: 56px 20px;
  text-align: center;
  color: var(--muted);
  font-size: 13px;
}

.wb-empty-state p {
  margin: 0;
  max-width: 440px;
  line-height: 1.6;
}

.wb-reset-btn {
  padding: 6px 12px;
  border-radius: 8px;
  border: 1px solid var(--border-strong);
  background: var(--surface);
  color: var(--text);
  font-size: 12px;
  cursor: pointer;
}

.wb-reset-btn:hover {
  background: var(--surface-hover);
}

.wb-card {
  border: 1px solid var(--border);
  border-radius: 12px;
  background: var(--surface);
  padding: 13px 15px;
  display: flex;
  flex-direction: column;
  gap: 8px;
  box-shadow: var(--shadow-sm);
  transition: border-color 0.16s ease, box-shadow 0.16s ease, opacity 0.16s ease;
}

.wb-card:hover {
  border-color: var(--border-strong);
}

.wb-card.is-status-waiting {
  border-left: 3px solid var(--amber);
}

.wb-card.is-closed {
  opacity: 0.78;
  background: var(--surface-elev);
}

.wb-card.is-closed:hover {
  opacity: 1;
}

.wb-card.is-flash {
  border-color: var(--accent);
  box-shadow: 0 0 0 3px var(--accent-soft), var(--shadow-md);
}

.wb-card-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
}

.wb-card-badges {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.wb-prio-badge {
  font-family: var(--mono);
  font-size: 10.5px;
  font-weight: 700;
  padding: 1.5px 6px;
  border-radius: 5px;
  letter-spacing: 0.02em;
}

.wb-prio-badge.is-p0 {
  background: var(--red-soft);
  color: var(--red);
  border: 1px solid color-mix(in srgb, var(--red) 35%, transparent);
}

.wb-prio-badge.is-p1 {
  background: var(--amber-soft);
  color: var(--amber);
  border: 1px solid color-mix(in srgb, var(--amber) 35%, transparent);
}

.wb-prio-badge.is-p2 {
  background: var(--surface-elev);
  color: var(--text-secondary);
  border: 1px solid var(--border);
}

.wb-prio-badge.is-p3 {
  background: transparent;
  color: var(--muted);
  border: 1px solid var(--border);
}

.wb-kind-badge {
  font-size: 11px;
  font-weight: 600;
  padding: 1.5px 7px;
  border-radius: 5px;
  background: var(--surface-elev);
  color: var(--text-secondary);
  border: 1px solid var(--border);
}

.wb-kind-badge.is-incident {
  background: var(--red-soft);
  color: var(--red);
  border-color: transparent;
}

.wb-kind-badge.is-rsi {
  background: var(--accent-soft);
  color: var(--accent-text);
  border-color: transparent;
}

.wb-kind-badge.is-coding {
  background: var(--ax-corp-bg, var(--surface-elev));
  color: var(--ax-corp-fg, var(--text-secondary));
  border-color: transparent;
}

.wb-status-badge {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  font-size: 11px;
  font-weight: 600;
  padding: 1.5px 7px;
  border-radius: 999px;
}

.wb-status-badge.is-waiting {
  background: var(--amber-soft);
  color: var(--amber);
}

.wb-status-badge.is-investigating {
  background: var(--accent-soft);
  color: var(--accent-text);
}

.wb-status-badge.is-open {
  background: var(--surface-elev);
  color: var(--text-secondary);
}

.wb-status-badge.is-resolved {
  background: var(--emerald-soft);
  color: var(--emerald);
}

.wb-status-badge.is-archived {
  background: var(--surface-elev);
  color: var(--muted);
}

.wb-audience-badge {
  font-size: 10.5px;
  padding: 1px 6px;
  border-radius: 5px;
  border: 1px dashed var(--border-strong);
  color: var(--muted);
}

.wb-card-meta {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  font-size: 11.5px;
  color: var(--muted);
}

.wb-time {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.wb-case-id {
  font-family: var(--mono);
  font-size: 10.5px;
  opacity: 0.72;
}

.wb-card-title {
  margin: 0;
  font-size: 14.5px;
  font-weight: 650;
  line-height: 1.4;
  color: var(--text-strong);
}

.wb-card-summary {
  margin: 0;
  font-size: 12.8px;
  line-height: 1.55;
  color: var(--text-secondary);
  white-space: pre-wrap;
  word-break: break-word;
}

.wb-next-action {
  display: flex;
  align-items: baseline;
  gap: 6px;
  padding: 6px 10px;
  border-radius: 8px;
  background: var(--surface-elev);
  border: 1px solid var(--border);
  font-size: 12px;
  line-height: 1.45;
}

.wb-next-icon {
  flex-shrink: 0;
  color: var(--accent-text);
  transform: translateY(1px);
}

.wb-next-label {
  flex-shrink: 0;
  font-weight: 600;
  color: var(--text-strong);
}

.wb-next-text {
  color: var(--text-secondary);
  word-break: break-word;
}

.wb-entities-row {
  display: flex;
  align-items: center;
  gap: 5px;
  flex-wrap: wrap;
}

.wb-entities-icon {
  color: var(--muted);
  flex-shrink: 0;
}

.wb-entity-chip {
  font-family: var(--mono);
  font-size: 11px;
  padding: 1.5px 7px;
  border-radius: 6px;
  border: 1px solid var(--border);
  background: var(--surface-elev);
  color: var(--text-secondary);
  cursor: pointer;
  transition: border-color 0.14s ease, color 0.14s ease;
}

.wb-entity-chip:hover {
  border-color: var(--border-strong);
  color: var(--text-strong);
}

.wb-relations-row {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.wb-rel-badge {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 3px 9px;
  border-radius: 999px;
  border: 1px solid var(--border);
  background: var(--surface-elev);
  color: var(--text);
  font-size: 11.5px;
  cursor: pointer;
  max-width: 100%;
  transition: border-color 0.14s ease, background 0.14s ease;
}

.wb-rel-badge:hover {
  border-color: var(--accent-border);
  background: var(--surface-hover);
}

.wb-rel-badge.is-risk {
  border-color: color-mix(in srgb, var(--amber) 40%, var(--border));
  background: var(--amber-soft);
}

.wb-rel-badge.is-blocks {
  border-color: color-mix(in srgb, var(--red) 40%, var(--border));
  background: var(--red-soft);
}

.wb-rel-kind {
  font-weight: 600;
  white-space: nowrap;
}

.wb-rel-peer {
  color: var(--text-secondary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.wb-card-footer {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding-top: 6px;
  border-top: 1px dashed var(--border);
  flex-wrap: wrap;
}

.wb-timeline-toggle {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 4px 8px;
  border-radius: 7px;
  border: none;
  background: transparent;
  color: var(--text-secondary);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
}

.wb-timeline-toggle:hover {
  background: var(--surface-hover);
  color: var(--text-strong);
}

.wb-card-actions {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.wb-action-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 4px 10px;
  border-radius: 7px;
  border: 1px solid var(--border);
  background: var(--surface);
  color: var(--text);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: all 0.14s ease;
}

.wb-action-btn:hover:not(:disabled) {
  border-color: var(--border-strong);
  background: var(--surface-hover);
  color: var(--text-strong);
}

.wb-action-btn.is-resolve:hover:not(:disabled) {
  border-color: color-mix(in srgb, var(--emerald) 50%, var(--border));
  background: var(--emerald-soft);
  color: var(--emerald);
}

.wb-action-btn:disabled {
  opacity: 0.55;
  cursor: not-allowed;
}

.wb-timeline-panel {
  margin-top: 2px;
  padding: 10px 12px;
  border-radius: 9px;
  background: var(--surface-elev);
  border: 1px solid var(--border);
}

.wb-timeline-loading,
.wb-timeline-empty,
.wb-timeline-err {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: var(--muted);
}

.wb-timeline-err {
  color: var(--red);
}

.wb-inline-link {
  border: none;
  background: transparent;
  color: var(--accent-text);
  font-size: 11.5px;
  font-weight: 600;
  cursor: pointer;
  padding: 0 4px;
  text-decoration: underline;
  text-underline-offset: 2px;
}

.wb-events-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.wb-event-item {
  display: grid;
  grid-template-columns: 74px 10px minmax(0, 1fr);
  gap: 8px;
  align-items: start;
  font-size: 12px;
}

.wb-event-time {
  font-family: var(--mono);
  font-size: 11px;
  color: var(--muted);
  text-align: right;
  padding-top: 2px;
}

.wb-event-dot {
  width: 7px;
  height: 7px;
  border-radius: 999px;
  background: var(--border-strong);
  margin-top: 6px;
  justify-self: center;
}

.wb-event-item.kind-alert .wb-event-dot {
  background: var(--red);
}

.wb-event-item.kind-decision_created .wb-event-dot {
  background: var(--amber);
}

.wb-event-item.kind-resolved .wb-event-dot,
.wb-event-item.kind-decision_resolved .wb-event-dot {
  background: var(--emerald);
}

.wb-event-body {
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.wb-event-head {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.wb-event-kind {
  font-size: 10.5px;
  font-weight: 600;
  padding: 0.5px 6px;
  border-radius: 4px;
  background: var(--surface);
  border: 1px solid var(--border);
  color: var(--text-secondary);
}

.wb-event-source {
  font-family: var(--mono);
  font-size: 10.5px;
  color: var(--muted);
}

.wb-event-fact {
  color: var(--text);
  line-height: 1.5;
  word-break: break-word;
  white-space: pre-wrap;
}

@media (max-width: 768px) {
  .wb-header {
    padding: 10px 12px;
    gap: 8px;
  }

  .wb-summary-strip {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    width: 100%;
    gap: 6px;
  }

  .wb-stat-pill {
    justify-content: space-between;
    padding: 6px 10px;
  }

  .wb-header-right {
    width: 100%;
    justify-content: flex-end;
  }

  .wb-toolbar {
    padding: 8px 12px;
    flex-direction: column;
    align-items: stretch;
  }

  .wb-filter-pills {
    flex-wrap: nowrap;
    overflow-x: auto;
    padding-bottom: 2px;
    -webkit-overflow-scrolling: touch;
  }

  .wb-search-box {
    min-width: 0;
    flex: 1 1 auto;
    width: 100%;
  }

  .wb-scroll {
    padding: 10px 12px 24px;
  }

  .wb-card {
    padding: 11px 12px;
  }

  .wb-card-footer {
    flex-direction: column;
    align-items: stretch;
  }

  .wb-card-actions {
    justify-content: flex-end;
  }

  .wb-event-item {
    grid-template-columns: 58px 8px minmax(0, 1fr);
    gap: 6px;
  }
}
`;
