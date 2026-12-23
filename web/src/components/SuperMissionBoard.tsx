import { useEffect, useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
  ArrowLeft,
  ArrowUpRight,
  CheckCircle2,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  ChevronUp,
  Clock,
  GitBranch,
  History,
  LayoutList,
  Loader2,
  Maximize2,
  MessageSquareReply,
  Minimize2,
  PanelLeft,
  PanelLeftClose,
  PanelLeftOpen,
  RefreshCw,
  Sparkles,
  Zap,
} from "lucide-react";
import { delegationStatusLabel } from "../utils/delegationStatus";
import { MarkdownBody } from "./MarkdownBody";
import type {
  DecisionCard,
  FileRefTarget,
  SuperMission,
  SuperMissionTimeline,
} from "../types";

interface Props {
  timeline: SuperMissionTimeline | null;
  loading: boolean;
  sessionId: string;
  onRefresh: () => void;
  onOpenChildSession: (childSessionId: string) => void;
  onFollowUpMission: (mission: SuperMission) => void;
  onPickDecision: (card: DecisionCard, optionLabel: string) => void;
  onDismissDecision: (card: DecisionCard) => void;
  onQuoteDecision: (card: DecisionCard) => void;
  onOpenFile?: (ref: FileRefTarget) => void;
  onRunCommand?: (cmd: string) => void;
}

type FilterBucket = "all" | "running" | "pending_decision" | "resolved";
type DetailLayoutMode = "focus" | "all";
type StackedPaneState = "list_only" | "split" | "detail_only";

const STATUS_META: Record<string, { label: string; cls: string }> = {
  running: { label: "进行中", cls: "running" },
  pending_decision: { label: "待决策", cls: "pending" },
  resolved: { label: "已闭环", cls: "resolved" },
  completed: { label: "已完成", cls: "resolved" },
  failed: { label: "异常", cls: "failed" },
};

function formatHHMM(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleTimeString("zh-CN", { hour: "2-digit", minute: "2-digit", hour12: false });
}

function formatDayBucket(iso?: string): string {
  if (!iso) return "近期";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "近期";
  const now = new Date();
  const sameDay = (a: Date, b: Date) =>
    a.getFullYear() === b.getFullYear() &&
    a.getMonth() === b.getMonth() &&
    a.getDate() === b.getDate();
  if (sameDay(d, now)) {
    return `今天 · ${d.getMonth() + 1}月${d.getDate()}日`;
  }
  const yest = new Date(now.getTime() - 86400_000);
  if (sameDay(d, yest)) {
    return `昨天 · ${d.getMonth() + 1}月${d.getDate()}日`;
  }
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;
}

function formatDuration(sec?: number): string {
  if (!sec || sec < 2) return "";
  if (sec < 60) return `${sec}s`;
  const m = Math.floor(sec / 60);
  const s = sec % 60;
  if (m < 60) return s > 0 ? `${m}m${s}s` : `${m}m`;
  const h = Math.floor(m / 60);
  const remM = m % 60;
  return remM > 0 ? `${h}h${remM}m` : `${h}h`;
}

export function SuperMissionBoard({
  timeline,
  loading,
  sessionId,
  onRefresh,
  onOpenChildSession,
  onFollowUpMission,
  onPickDecision,
  onDismissDecision,
  onQuoteDecision,
  onOpenFile,
  onRunCommand,
}: Props) {
  const [filter, setFilter] = useState<FilterBucket>("all");
  const [layoutMode, setLayoutMode] = useState<DetailLayoutMode>("focus");
  const [paneState, setPaneState] = useState<StackedPaneState>("split");
  const [railCollapsed, setRailCollapsed] = useState(false);
  const [activeMissionID, setActiveMissionID] = useState<string>("");
  const [flashMissionID, setFlashMissionID] = useState<string>("");
  const [expandedSteps, setExpandedSteps] = useState<Record<string, boolean>>({});
  const [expandedHistDec, setExpandedHistDec] = useState<Record<string, boolean>>({});
  const [expandedExpConclusion, setExpandedExpConclusion] = useState<Record<string, boolean>>({});
  const detailPaneRef = useRef<HTMLDivElement | null>(null);
  const cardRefs = useRef<Record<string, HTMLElement | null>>({});

  const missions = timeline?.missions ?? [];
  const counts = timeline?.counts ?? { all: 0, running: 0, pending_decision: 0, resolved: 0 };

  const filteredMissions = useMemo(() => {
    if (filter === "all") return missions;
    if (filter === "running") return missions.filter((m) => m.status === "running");
    if (filter === "pending_decision") return missions.filter((m) => m.status === "pending_decision");
    return missions.filter((m) => m.status !== "running" && m.status !== "pending_decision");
  }, [missions, filter]);

  // Keep a valid selected mission whenever the filtered list changes.
  useEffect(() => {
    if (filteredMissions.length === 0) {
      setActiveMissionID("");
      return;
    }
    if (!filteredMissions.some((m) => m.id === activeMissionID)) {
      setActiveMissionID(filteredMissions[0].id);
    }
  }, [filteredMissions, activeMissionID]);

  const dayGroups = useMemo(() => {
    const groups: { day: string; items: SuperMission[] }[] = [];
    const byDay = new Map<string, SuperMission[]>();
    for (const m of filteredMissions) {
      const day = formatDayBucket(m.updated_at || m.started_at);
      let arr = byDay.get(day);
      if (!arr) {
        arr = [];
        byDay.set(day, arr);
        groups.push({ day, items: arr });
      }
      arr.push(m);
    }
    return groups;
  }, [filteredMissions]);

  const selectedMission = useMemo(
    () => filteredMissions.find((m) => m.id === activeMissionID) || filteredMissions[0] || null,
    [filteredMissions, activeMissionID]
  );

  const selectedIndex = useMemo(
    () => (selectedMission ? filteredMissions.findIndex((m) => m.id === selectedMission.id) : -1),
    [filteredMissions, selectedMission]
  );

  const handleSelectNavMission = (missionID: string) => {
    setActiveMissionID(missionID);
    if (paneState === "list_only") {
      setPaneState("split");
    }
    if (layoutMode === "focus") {
      detailPaneRef.current?.scrollTo({ top: 0, behavior: "smooth" });
    } else {
      const el = cardRefs.current[missionID];
      if (el) {
        el.scrollIntoView({ behavior: "smooth", block: "start" });
        setFlashMissionID(missionID);
        window.setTimeout(() => {
          setFlashMissionID((cur) => (cur === missionID ? "" : cur));
        }, 1200);
      }
    }
  };

  const handleStepMission = (delta: -1 | 1) => {
    if (filteredMissions.length === 0 || selectedIndex < 0) return;
    const nextIdx = selectedIndex + delta;
    if (nextIdx >= 0 && nextIdx < filteredMissions.length) {
      setActiveMissionID(filteredMissions[nextIdx].id);
      detailPaneRef.current?.scrollTo({ top: 0, behavior: "smooth" });
    }
  };

  const toggleMap = (setter: React.Dispatch<React.SetStateAction<Record<string, boolean>>>, key: string) => {
    setter((prev) => ({ ...prev, [key]: !prev[key] }));
  };

  const renderMissionCard = (m: SuperMission, isFocusMode: boolean) => {
    const st = STATUS_META[m.status] || STATUS_META.completed;
    const startClock = formatHHMM(m.started_at);
    const endClock = formatHHMM(m.updated_at);
    const timeSpan =
      startClock && endClock && startClock !== endClock
        ? `${startClock} → ${endClock}`
        : startClock || endClock;
    const durText = formatDuration(m.duration_sec);
    const pendingDecs = m.decisions.filter((d) => d.state === "pending");
    const nonPendingDecs = m.decisions.filter((d) => d.state !== "pending");
    const latestResolved =
      pendingDecs.length === 0 && nonPendingDecs.length > 0
        ? nonPendingDecs[nonPendingDecs.length - 1]
        : null;
    const historyDecs = latestResolved ? nonPendingDecs.slice(0, -1) : nonPendingDecs;
    // In Focus mode, default steps open so the user sees the full timeline immediately without extra clicks.
    const stepsOpen = isFocusMode ? expandedSteps[m.id] !== false : Boolean(expandedSteps[m.id]);
    const histDecOpen = Boolean(expandedHistDec[m.id]);

    return (
      <article
        key={m.id}
        ref={(el) => {
          cardRefs.current[m.id] = el;
        }}
        className={`mission-card is-${st.cls} ${isFocusMode ? "is-focused-view" : ""} ${
          flashMissionID === m.id ? "is-jump-flash" : ""
        }`}
      >
        <header className="mission-card-head">
          <div className="mission-head-main">
            <span className={`mission-status-badge is-${st.cls}`}>
              {m.status === "running" && <Loader2 size={11} className="spin" />}
              {m.status === "pending_decision" && <Zap size={11} />}
              {(m.status === "resolved" || m.status === "completed") && <CheckCircle2 size={11} />}
              {m.status === "failed" && <AlertTriangle size={11} />}
              <span>{st.label}</span>
            </span>
            <h3 className="mission-title">{m.title}</h3>
          </div>
          <div className="mission-head-right">
            <button
              type="button"
              className="btn ghost xs mission-followup-btn"
              onClick={() => onFollowUpMission(m)}
              title="带着本事务的完整血缘继续向中枢主脑追问或追加指令"
            >
              <MessageSquareReply size={12} />
              <span>针对此事追问</span>
            </button>
          </div>
        </header>

        <div className="mission-meta-strip">
          <span className="mission-source-pill">{m.source_label || "中枢指令"}</span>
          {timeSpan && (
            <span className="mission-time-pill">
              <Clock size={11} />
              <span>{formatDayBucket(m.started_at)} · {timeSpan}</span>
              {durText && <span className="mission-dur">（历时 {durText}）</span>}
            </span>
          )}
          {m.delegations.length > 0 && (
            <span className="mission-source-pill">
              <GitBranch size={11} />
              <span>{m.delegations.length} 路专家</span>
            </span>
          )}
          {(m.follow_up_count ?? 0) > 0 && (
            <span className="mission-followup-pill">追问 {m.follow_up_count} 次</span>
          )}
        </div>

        {/* 1. Trigger Origin */}
        {m.trigger_text && (
          <div className="mission-trigger-line">
            <span className="mission-node-label">触发指令</span>
            <span className="mission-trigger-text">{m.trigger_text}</span>
          </div>
        )}

        {/* 2. Executive Conclusion (Front & Center!) */}
        {m.conclusion && (
          <div className="mission-conclusion-box">
            <div className="mission-conclusion-head">
              <span>💡 核心结论</span>
            </div>
            <div className="mission-conclusion-body">
              <MarkdownBody
                content={m.conclusion}
                sessionId={sessionId}
                onOpenFile={onOpenFile}
                onRunCommand={onRunCommand}
              />
            </div>
          </div>
        )}

        {/* 3. Pending / Latest Decision directly actionable */}
        {(pendingDecs.length > 0 || latestResolved) && (
          <div className="mission-decisions-block">
            {pendingDecs.map((card) => (
              <div key={card.id} className="mission-decision-inline is-pending">
                <div className="mission-decision-head">
                  <span className="mission-decision-badge pending">
                    {card.kind === "check" ? "☑️ 必确清单" : "⚡ 待决决策"}
                  </span>
                  <strong>{card.title || "待你确认"}</strong>
                  <span className="mission-decision-time">{formatHHMM(card.created_at)}</span>
                </div>
                {card.summary && card.summary !== m.conclusion && (
                  <p className="mission-decision-summary">{card.summary}</p>
                )}
                <div className="mission-decision-actions">
                  {(card.options ?? []).map((opt, oi) => (
                    <button
                      key={opt.key || `${card.id}_${oi}`}
                      type="button"
                      className={`btn sm ${opt.style === "primary" || oi === 0 ? "primary" : "ghost"}`}
                      onClick={() => onPickDecision(card, opt.label)}
                    >
                      {opt.label}
                    </button>
                  ))}
                  <button type="button" className="btn ghost sm" onClick={() => onQuoteDecision(card)}>
                    补充意见
                  </button>
                  <button type="button" className="btn ghost sm" onClick={() => onDismissDecision(card)}>
                    忽略
                  </button>
                </div>
              </div>
            ))}

            {latestResolved && (
              <div className="mission-decision-inline is-resolved">
                <div className="mission-decision-head">
                  <span className="mission-decision-badge resolved">
                    {latestResolved.state === "dismissed" ? "已忽略" : "✅ 已确认"}
                  </span>
                  <strong>{latestResolved.title}</strong>
                  <span className="mission-decision-picked">
                    {latestResolved.picked_option || latestResolved.picked_note || "已归档"}
                  </span>
                  <span className="mission-decision-time">
                    {formatHHMM(latestResolved.resolved_at || latestResolved.created_at)}
                  </span>
                </div>
              </div>
            )}
          </div>
        )}

        {/* 4. Lineage Tree of Spawned Specialist Delegations */}
        {m.delegations.length > 0 && (
          <div className="mission-lineage-block">
            <div className="mission-section-head">
              <GitBranch size={13} />
              <span>
                后台专家（{m.delegations.filter((d) => ["completed", "failed", "cancelled"].includes(d.status)).length}/
                {m.delegations.length} 已结束）
              </span>
            </div>
            <div className="mission-lineage-tree">
              {m.delegations.map((d) => {
                const dDur = formatDuration(d.duration_sec);
                const expOpen = Boolean(expandedExpConclusion[d.id]);
                const verdict = d.conclusion || (d.status === "failed" || d.status === "cancelled" ? d.error : "") || "";
                const isLongVerdict = verdict.length > 180;
                return (
                  <div key={d.id} className={`mission-expert-node is-${d.status}`}>
                    <div className="mission-expert-top">
                      <div className="mission-expert-ident">
                        {d.status === "running" ? (
                          <Loader2 size={12} className="spin" />
                        ) : (
                          <span className={`mission-expert-dot is-${d.status}`} />
                        )}
                        <span className="mission-expert-name">
                          {d.preset_avatar || "🤖"} {d.preset_name}
                        </span>
                        <span className="mission-expert-engine" title={d.routing_reason || ""}>
                          {d.worker}
                          {d.model ? `/${d.model}` : ""}
                        </span>
                        <span className="mission-expert-reason">{delegationStatusLabel(d.status)}</span>
                        <span className="mission-expert-clock">
                          {formatHHMM(d.created_at)}
                          {dDur ? ` · ${dDur}` : ""}
                        </span>
                      </div>
                      <button
                        type="button"
                        className="mission-jump-btn"
                        onClick={() => onOpenChildSession(d.child_session_id)}
                        title="进入该子专家完整对话与工具轨迹"
                      >
                        <span>查看子会话</span>
                        <ArrowUpRight size={12} />
                      </button>
                    </div>

                    <div className="mission-expert-task">
                      <strong>任务：</strong>
                      {d.task}
                    </div>

                    {d.routing_reason && (
                      <div className="mission-expert-reason">路由理由：{d.routing_reason}</div>
                    )}

                    {verdict && (
                      <div className="mission-expert-verdict">
                        <strong>
                          {d.status === "failed" || d.status === "cancelled" ? "异常：" : "结论："}
                        </strong>
                        <span>
                          {isLongVerdict && !expOpen ? verdict.slice(0, 180) + "…" : verdict}
                        </span>
                        {isLongVerdict && (
                          <button
                            type="button"
                            className="mission-inline-toggle"
                            onClick={() => toggleMap(setExpandedExpConclusion, d.id)}
                          >
                            {expOpen ? "收起" : "展开全文"}
                          </button>
                        )}
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          </div>
        )}

        {historyDecs.length > 0 && (
          <div className="mission-hist-decisions">
            <button
              type="button"
              className="mission-collapse-btn"
              onClick={() => toggleMap(setExpandedHistDec, m.id)}
            >
              {histDecOpen ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
              <span>关联历史决策记录（{historyDecs.length} 条）</span>
            </button>
            {histDecOpen && (
              <div className="mission-hist-list">
                {historyDecs.map((hc) => (
                  <div key={hc.id} className="mission-hist-item">
                    <span className="mission-hist-time">{formatHHMM(hc.created_at)}</span>
                    <strong>{hc.title}</strong>
                    <span className="mission-hist-state">
                      {hc.state === "picked"
                        ? `已选：${hc.picked_option}`
                        : hc.state === "custom"
                          ? `已回复：${hc.picked_note}`
                          : hc.state === "dismissed"
                            ? "已忽略"
                            : "已收敛"}
                    </span>
                  </div>
                ))}
              </div>
            )}
          </div>
        )}

        {/* 5. Chronological Steps */}
        <footer className="mission-card-footer">
          <button
            type="button"
            className="mission-collapse-btn"
            onClick={() =>
              setExpandedSteps((prev) => ({ ...prev, [m.id]: !stepsOpen }))
            }
          >
            <History size={12} />
            <span>
              {stepsOpen ? "收起完整时间线" : `展开完整时间线（${m.steps.length} 个节点）`}
            </span>
          </button>
        </footer>

        {stepsOpen && (
          <ol className="mission-steps-list">
            {m.steps.map((step, si) => (
              <li key={`${m.id}_s_${si}`} className={`mission-step-item kind-${step.kind}`}>
                <span className="mission-step-time">{formatHHMM(step.time)}</span>
                <span className="mission-step-dot" />
                <div className="mission-step-body">
                  <div className="mission-step-label">
                    <span>{step.label}</span>
                    {step.ref_id && step.kind === "dispatch" && (
                      <button
                        type="button"
                        className="mission-inline-toggle"
                        onClick={() => onOpenChildSession(step.ref_id!)}
                      >
                        查看轨迹
                      </button>
                    )}
                  </div>
                  {step.detail && <div className="mission-step-detail">{step.detail}</div>}
                </div>
              </li>
            ))}
          </ol>
        )}
      </article>
    );
  };

  const selectedStatus = selectedMission
    ? STATUS_META[selectedMission.status] || STATUS_META.completed
    : null;

  return (
    <div
      className={`mission-shell is-pane-${paneState} ${
        railCollapsed ? "is-rail-collapsed" : ""
      }`}
    >
      {/* Left / Top Navigation Rail */}
      <aside className="mission-nav-rail" aria-label="主脑事务目录导航">
        <div className="mission-nav-head">
          <span className="mission-nav-title">事务目录 · {counts.all}</span>
          <div className="mission-nav-head-btns">
            <button
              type="button"
              className={`icon-btn xs ${layoutMode === "focus" ? "active-toggle" : ""}`}
              onClick={() => setLayoutMode((m) => (m === "focus" ? "all" : "focus"))}
              title={layoutMode === "focus" ? "当前：单条聚焦（点击切换为全部展开总览）" : "当前：全部展开（点击切换为单条聚焦）"}
            >
              {layoutMode === "focus" ? <PanelLeft size={13} /> : <LayoutList size={13} />}
            </button>
            <button
              type="button"
              className="icon-btn xs mission-desktop-only"
              onClick={() => setRailCollapsed(true)}
              title="收起左侧事务目录，全宽阅读详情"
            >
              <PanelLeftClose size={13} />
            </button>
            <button
              type="button"
              className="icon-btn xs"
              onClick={onRefresh}
              disabled={loading}
              title="刷新事务目录与血缘状态"
            >
              <RefreshCw size={12} className={loading ? "spin" : ""} />
            </button>
          </div>
        </div>

        <div className="mission-nav-filters" role="tablist" aria-label="事务状态筛选">
          <button
            type="button"
            className={`mission-nav-filter ${filter === "all" ? "active" : ""}`}
            onClick={() => setFilter("all")}
          >
            全部 <span>{counts.all}</span>
          </button>
          <button
            type="button"
            className={`mission-nav-filter ${filter === "running" ? "active" : ""}`}
            onClick={() => setFilter("running")}
          >
            进行中 <span>{counts.running}</span>
          </button>
          <button
            type="button"
            className={`mission-nav-filter ${filter === "pending_decision" ? "active" : ""}`}
            onClick={() => setFilter("pending_decision")}
          >
            待决 <span>{counts.pending_decision}</span>
          </button>
          <button
            type="button"
            className={`mission-nav-filter ${filter === "resolved" ? "active" : ""}`}
            onClick={() => setFilter("resolved")}
          >
            已闭环 <span>{counts.resolved}</span>
          </button>
        </div>

        <div className="mission-nav-scroll">
          {loading && missions.length === 0 ? (
            <div className="mission-nav-empty">
              <Loader2 size={14} className="spin" />
              <span>加载事务目录...</span>
            </div>
          ) : filteredMissions.length === 0 ? (
            <div className="mission-nav-empty">暂无匹配事务</div>
          ) : (
            dayGroups.map((grp) => (
              <div key={grp.day} className="mission-nav-day">
                <div className="mission-nav-day-label">
                  <span>{grp.day}</span>
                  <span>{grp.items.length}</span>
                </div>
                <div className="mission-nav-items">
                  {grp.items.map((m) => {
                    const st = STATUS_META[m.status] || STATUS_META.completed;
                    const isActive = m.id === selectedMission?.id;
                    const pendingCnt = m.decisions.filter((d) => d.state === "pending").length;
                    return (
                      <button
                        key={m.id}
                        type="button"
                        className={`mission-nav-item is-${st.cls} ${isActive ? "active" : ""}`}
                        onClick={() => handleSelectNavMission(m.id)}
                        title={m.title}
                      >
                        <div className="mission-nav-item-top">
                          <span className={`mission-nav-dot is-${st.cls}`} />
                          <span className="mission-nav-item-title">{m.title}</span>
                          <span className="mission-nav-item-time">{formatHHMM(m.updated_at || m.started_at)}</span>
                        </div>
                        <div className="mission-nav-item-sub">
                          <span className="mission-nav-item-src">{m.source_label || "中枢指令"}</span>
                          {m.delegations.length > 0 && (
                            <span className="mission-nav-item-chip">{m.delegations.length} 专家</span>
                          )}
                          {pendingCnt > 0 && (
                            <span className="mission-nav-item-chip is-pending">{pendingCnt} 待决</span>
                          )}
                        </div>
                      </button>
                    );
                  })}
                </div>
              </div>
            ))
          )}
        </div>
      </aside>

      {/* Right / Bottom Detail Stage with Collapsible Drawer Bar */}
      <section className="mission-detail-stage" aria-label="事务详情与事件流">
        {/* Desktop uncollapse bar when left rail is collapsed */}
        {railCollapsed && (
          <div className="mission-desktop-rail-bar">
            <button
              type="button"
              className="mission-bar-btn"
              onClick={() => setRailCollapsed(false)}
            >
              <PanelLeftOpen size={13} />
              <span>展开事务目录 ({filteredMissions.length})</span>
            </button>
            {selectedMission && filteredMissions.length > 1 && (
              <div className="mission-bar-nav-group">
                <button
                  type="button"
                  className="mission-bar-btn"
                  disabled={selectedIndex <= 0}
                  onClick={() => handleStepMission(-1)}
                  title="上一条事务"
                >
                  <ChevronLeft size={13} />
                </button>
                <span className="mission-bar-counter">
                  {selectedIndex + 1} / {filteredMissions.length}
                </span>
                <button
                  type="button"
                  className="mission-bar-btn"
                  disabled={selectedIndex < 0 || selectedIndex >= filteredMissions.length - 1}
                  onClick={() => handleStepMission(1)}
                  title="下一条事务"
                >
                  <ChevronRight size={13} />
                </button>
              </div>
            )}
          </div>
        )}

        {/* Stacked / Tablet Drawer Handle Bar (visible <= 1280px) */}
        <div
          className="mission-drawer-bar"
          onClick={
            paneState === "list_only" ? () => setPaneState("split") : undefined
          }
          role={paneState === "list_only" ? "button" : undefined}
          tabIndex={paneState === "list_only" ? 0 : undefined}
        >
          <div className="mission-drawer-bar-left">
            {paneState === "detail_only" ? (
              <button
                type="button"
                className="mission-bar-btn is-primary"
                onClick={(e) => {
                  e.stopPropagation();
                  setPaneState("split");
                }}
              >
                <ArrowLeft size={13} />
                <span>返回目录 ({filteredMissions.length})</span>
              </button>
            ) : (
              <>
                {selectedStatus && (
                  <span className={`mission-nav-dot is-${selectedStatus.cls}`} />
                )}
                <span className="mission-drawer-bar-title">
                  {selectedMission
                    ? selectedMission.title
                    : "事务详情与事件流"}
                </span>
              </>
            )}
          </div>

          <div
            className="mission-drawer-bar-actions"
            onClick={(e) => e.stopPropagation()}
          >
            {paneState === "detail_only" && filteredMissions.length > 1 && (
              <div className="mission-bar-nav-group">
                <button
                  type="button"
                  className="mission-bar-btn"
                  disabled={selectedIndex <= 0}
                  onClick={() => handleStepMission(-1)}
                  title="上一条"
                >
                  <ChevronLeft size={13} />
                </button>
                <span className="mission-bar-counter">
                  {selectedIndex + 1}/{filteredMissions.length}
                </span>
                <button
                  type="button"
                  className="mission-bar-btn"
                  disabled={selectedIndex < 0 || selectedIndex >= filteredMissions.length - 1}
                  onClick={() => handleStepMission(1)}
                  title="下一条"
                >
                  <ChevronRight size={13} />
                </button>
              </div>
            )}

            {paneState === "list_only" ? (
              <>
                <button
                  type="button"
                  className="mission-bar-btn is-primary"
                  onClick={() => setPaneState("split")}
                  title="向上展开事务详情"
                >
                  <ChevronUp size={13} />
                  <span>展开详情</span>
                </button>
                <button
                  type="button"
                  className="mission-bar-btn"
                  onClick={() => setPaneState("detail_only")}
                  title="全屏阅读详情"
                >
                  <Maximize2 size={12} />
                </button>
              </>
            ) : paneState === "split" ? (
              <>
                <button
                  type="button"
                  className="mission-bar-btn"
                  onClick={() => setPaneState("detail_only")}
                  title="全屏查看当前事务详情"
                >
                  <Maximize2 size={12} />
                  <span>全屏详情</span>
                </button>
                <button
                  type="button"
                  className="mission-bar-btn"
                  onClick={() => setPaneState("list_only")}
                  title="向下折叠详情，释放上方事务目录空间"
                >
                  <ChevronDown size={13} />
                  <span>向下折叠</span>
                </button>
              </>
            ) : (
              <button
                type="button"
                className="mission-bar-btn"
                onClick={() => setPaneState("list_only")}
                title="收起详情，全屏浏览目录"
              >
                <Minimize2 size={12} />
                <span>收起</span>
              </button>
            )}
          </div>
        </div>

        {/* Scrollable Detail / Overview Body */}
        <div ref={detailPaneRef} className="mission-detail-pane">
          <div className="mission-detail-inner">
            {loading && missions.length === 0 ? (
              <div className="mission-empty">
                <Loader2 size={18} className="spin" />
                <span>正在梳理中枢主脑事务时间线与血缘...</span>
              </div>
            ) : filteredMissions.length === 0 ? (
              <div className="mission-empty">
                <Sparkles size={20} />
                <p>
                  {missions.length === 0
                    ? "暂无事务记录。直接在下方下达目标，或在任意飞书群发送 /axon，所有派发血缘与最终结论都会自动沉淀在这里。"
                    : "当前筛选条件下没有匹配事务。"}
                </p>
              </div>
            ) : layoutMode === "focus" && selectedMission ? (
              renderMissionCard(selectedMission, true)
            ) : (
              <div className="mission-all-list">
                {filteredMissions.map((m) => renderMissionCard(m, false))}
              </div>
            )}
          </div>
        </div>
      </section>
    </div>
  );
}
