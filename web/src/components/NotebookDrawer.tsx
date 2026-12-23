import { useCallback, useEffect, useState } from "react";
import { useLocation } from "wouter";
import {
  AlertTriangle,
  BookMarked,
  CalendarClock,
  CheckSquare,
  Circle,
  FileCode2,
  Folder,
  Image as ImageIcon,
  Loader2,
  RefreshCw,
  RotateCcw,
  Search,
  X,
  Zap,
} from "lucide-react";
import { delegationStatusLabel } from "../utils/delegationStatus";
import type { DeliverableItem, InboxItem, NotebookSnapshot } from "../types";

export interface NotebookDrawerProps {
  open: boolean;
  nowMs: number;
  selectedSessionId: string;
  workerNames: Record<string, string>;
  onClose: () => void;
  onOpenSearch: () => void;
  onSelectSession: (sessionId: string) => void;
  onOpenDeliverable: (item: DeliverableItem) => void;
  onOpenInbox: (item?: InboxItem) => void;
  onOpenSchedules: () => void;
}

function formatRelativeElapsed(startedIso: string | undefined, nowMs: number): string {
  if (!startedIso) return "运行中";
  const start = Date.parse(startedIso);
  if (Number.isNaN(start)) return "运行中";
  const sec = Math.max(0, Math.floor((nowMs - start) / 1000));
  if (sec < 60) return `${sec}s`;
  const m = Math.floor(sec / 60);
  const s = sec % 60;
  return `${m}m${String(s).padStart(2, "0")}s`;
}

function formatRelativeNextRun(iso?: string, nowMs = Date.now()): string {
  if (!iso) return "待排期";
  const ts = Date.parse(iso);
  if (Number.isNaN(ts)) return iso;
  const diffMin = Math.round((ts - nowMs) / 60000);
  if (diffMin <= 1) return "即将触发";
  if (diffMin < 60) return `${diffMin} 分钟后`;
  const hrs = Math.floor(diffMin / 60);
  if (hrs < 24) return `${hrs} 小时后`;
  const d = new Date(ts);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function formatShortStamp(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function NotebookDrawer({
  open,
  nowMs,
  selectedSessionId,
  workerNames,
  onClose,
  onOpenSearch,
  onSelectSession,
  onOpenDeliverable,
  onOpenInbox,
  onOpenSchedules,
}: NotebookDrawerProps) {
  const [, setLocation] = useLocation();
  const [snap, setSnap] = useState<NotebookSnapshot | null>(null);
  const [loading, setLoading] = useState(false);
  const [retryingMap, setRetryingMap] = useState<Record<string, boolean>>({});
  const [completingTodoId, setCompletingTodoId] = useState("");

  const loadSnapshot = useCallback(async (silent = false) => {
    if (!silent) setLoading(true);
    try {
      const res = await fetch("/api/v1/notebook");
      if (!res.ok) return;
      const data = (await res.json()) as NotebookSnapshot;
      setSnap(data);
    } finally {
      if (!silent) setLoading(false);
    }
  }, []);

  useEffect(() => {
    if (!open) return;
    void loadSnapshot(false);
    const id = window.setInterval(() => {
      if (!document.hidden) void loadSnapshot(true);
    }, 8000);
    return () => window.clearInterval(id);
  }, [open, loadSnapshot]);

  const handleRetryStalled = async (sessionId: string) => {
    setRetryingMap((prev) => ({ ...prev, [sessionId]: true }));
    try {
      await fetch(`/api/v1/sessions/${encodeURIComponent(sessionId)}/retry-stalled`, {
        method: "POST",
      });
      await loadSnapshot(true);
    } finally {
      setRetryingMap((prev) => {
        const next = { ...prev };
        delete next[sessionId];
        return next;
      });
    }
  };

  const handleCompleteTodo = async (todoId: string) => {
    setCompletingTodoId(todoId);
    try {
      await fetch(`/api/v1/todos/${encodeURIComponent(todoId)}`, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ status: "done" }),
      });
      await loadSnapshot(true);
    } finally {
      setCompletingTodoId("");
    }
  };

  if (!open) return null;

  const stalled = snap?.stalled_alerts ?? [];
  const pendingDecisions = snap?.pending_decisions ?? [];
  const pendingTodos = snap?.pending_todos ?? [];
  const activeDelegations = snap?.active_delegations ?? [];
  const active = snap?.active_sessions ?? [];
  const recent = snap?.recent_sessions ?? [];
  const alerts = snap?.pending_alerts ?? [];
  const deliverables = snap?.recent_deliverables ?? [];
  const schedules = snap?.upcoming_schedules ?? [];

  return (
    <aside className="notebook-drawer" aria-label="全局态势板">
      <div className="notebook-head">
        <div className="notebook-head-title">
          <BookMarked size={15} />
          <span>态势板</span>
          {active.length > 0 && (
            <span className="notebook-live-pill">
              <span className="notebook-live-dot" />
              {active.length} 运行中
            </span>
          )}
        </div>
        <div className="notebook-head-actions">
          <button
            type="button"
            className="icon-btn xs"
            onClick={onOpenSearch}
            title="打开 ⌘K 全局时间线搜索"
          >
            <Search size={13} />
          </button>
          <button
            type="button"
            className="icon-btn xs"
            onClick={() => void loadSnapshot(false)}
            title="刷新态势板"
          >
            <RefreshCw size={13} className={loading ? "spin" : ""} />
          </button>
          <button
            type="button"
            className="icon-btn xs"
            onClick={onClose}
            title="收起态势板"
          >
            <X size={14} />
          </button>
        </div>
      </div>

      <div className="notebook-body">
        {loading && !snap ? (
          <div className="notebook-loading">
            <Loader2 size={15} className="spin" />
            <span>正在聚合工作台状态…</span>
          </div>
        ) : (
          <>
            {/* 0. Watchdog Stalled Alerts */}
            {stalled.length > 0 && (
              <section className="notebook-sec notebook-sec-stalled">
                <div className="notebook-sec-head">
                  <span className="notebook-sec-stalled-title">
                    <AlertTriangle size={12} />
                    疑似卡住（守护巡检）
                  </span>
                  <span className="notebook-sec-count stalled">{stalled.length}</span>
                </div>
                <div className="notebook-list">
                  {stalled.map((st) => {
                    const mins = Math.max(1, Math.floor(st.silent_sec / 60));
                    const retrying = Boolean(retryingMap[st.session_id]);
                    return (
                      <div key={st.session_id} className="notebook-stalled-card">
                        <div className="notebook-stalled-top">
                          <strong
                            className="notebook-stalled-title"
                            onClick={() => onSelectSession(st.session_id)}
                          >
                            {st.session_title || st.session_id}
                          </strong>
                          <span className="notebook-stalled-badge">静默 {mins}m</span>
                        </div>
                        <div className="notebook-stalled-diag">{st.diagnosis}</div>
                        <div className="notebook-stalled-actions">
                          <button
                            type="button"
                            className="btn ghost xs"
                            onClick={() => onSelectSession(st.session_id)}
                          >
                            查看
                          </button>
                          <button
                            type="button"
                            className="btn primary xs"
                            disabled={retrying}
                            onClick={() => void handleRetryStalled(st.session_id)}
                          >
                            {retrying ? (
                              <Loader2 size={11} className="spin" />
                            ) : (
                              <RotateCcw size={11} />
                            )}
                            <span>{retrying ? "续跑中..." : "停止并续跑"}</span>
                          </button>
                        </div>
                      </div>
                    );
                  })}
                </div>
              </section>
            )}

            {/* 0.25 Personal Pending Todos */}
            {pendingTodos.length > 0 && (
              <section className="notebook-sec">
                <div className="notebook-sec-head">
                  <span style={{ display: "inline-flex", alignItems: "center", gap: 5 }}>
                    <CheckSquare size={12} />
                    我的待办
                  </span>
                  <div style={{ display: "inline-flex", alignItems: "center", gap: 6 }}>
                    <span className="notebook-sec-count">{pendingTodos.length}</span>
                    <button
                      type="button"
                      className="btn ghost xs"
                      onClick={() => {
                        onClose();
                        setLocation("/todos");
                      }}
                    >
                      看板
                    </button>
                  </div>
                </div>
                <div className="notebook-list">
                  {pendingTodos.slice(0, 6).map((td) => (
                    <div key={td.id} className="notebook-row" style={{ display: "flex", alignItems: "flex-start", gap: 8 }}>
                      <button
                        type="button"
                        className="icon-btn xs"
                        style={{ marginTop: 1, flexShrink: 0 }}
                        disabled={completingTodoId === td.id}
                        title="标记已完成"
                        onClick={() => void handleCompleteTodo(td.id)}
                      >
                        {completingTodoId === td.id ? (
                          <Loader2 size={12} className="spin" />
                        ) : (
                          <Circle size={12} />
                        )}
                      </button>
                      <button
                        type="button"
                        style={{
                          flex: 1,
                          minWidth: 0,
                          textAlign: "left",
                          background: "none",
                          border: "none",
                          padding: 0,
                          color: "inherit",
                          cursor: "pointer",
                        }}
                        onClick={() => {
                          onClose();
                          setLocation("/todos");
                        }}
                      >
                        <div className="notebook-row-title">{td.title}</div>
                        {(td.project_name || td.remind_at || td.due_at) && (
                          <div className="notebook-row-sub">
                            {td.project_name && (
                              <span className="notebook-chip subtle">{td.project_name}</span>
                            )}
                            {(td.remind_at || td.due_at) && (
                              <span className="notebook-chip subtle">
                                {formatShortStamp(td.remind_at || td.due_at)}
                              </span>
                            )}
                          </div>
                        )}
                      </button>
                    </div>
                  ))}
                </div>
              </section>
            )}

            {/* 0.2 Pending Super Chat Decision Cards */}
            {pendingDecisions.length > 0 && (
              <section className="notebook-sec">
                <div className="notebook-sec-head">
                  <span className="notebook-sec-decision-title">
                    <Zap size={12} />
                    待决事项
                  </span>
                  <span className="notebook-sec-count decision">{pendingDecisions.length}</span>
                </div>
                <div className="notebook-list">
                  {pendingDecisions.map((c) => (
                    <button
                      key={c.id}
                      type="button"
                      className="notebook-row notebook-decision-row"
                      onClick={() => onSelectSession(c.session_id)}
                    >
                      <div className="notebook-row-top">
                        <span className="notebook-decision-kind">
                          {c.kind === "check" ? "必确" : "决策"}
                        </span>
                        <span className="notebook-row-title">{c.title || c.summary}</span>
                      </div>
                      <div className="notebook-row-sub">
                        <span className="notebook-chip subtle">{c.summary}</span>
                      </div>
                    </button>
                  ))}
                </div>
              </section>
            )}

            {/* 0.5 Active Background Delegations */}
            {activeDelegations.length > 0 && (
              <section className="notebook-sec">
                <div className="notebook-sec-head">
                  <span>后台专家委派</span>
                  <span className="notebook-sec-count">{activeDelegations.length}</span>
                </div>
                <div className="notebook-list">
                  {activeDelegations.map((d) => (
                    <button
                      key={d.id}
                      type="button"
                      className={`notebook-row ${d.status === "running" ? "is-running" : ""} ${d.child_session_id === selectedSessionId ? "is-current" : ""}`}
                      onClick={() => onSelectSession(d.child_session_id)}
                    >
                      <div className="notebook-row-top">
                        {d.status === "running" && <span className="notebook-live-dot" />}
                        <span className="notebook-row-title">
                          {d.preset_avatar || "🤖"} {d.preset_name}
                        </span>
                        <span className="notebook-row-meta mono">
                          {formatRelativeElapsed(d.created_at, nowMs)}
                        </span>
                      </div>
                      <div className="notebook-row-sub">
                        <span className="notebook-row-desc">{delegationStatusLabel(d.status)}</span>
                        <span className="notebook-chip subtle">{d.task}</span>
                      </div>
                    </button>
                  ))}
                </div>
              </section>
            )}

            {/* 1. Active / Recent Sessions */}
            <section className="notebook-sec">
              <div className="notebook-sec-head">
                <span>{active.length > 0 ? "正在推进" : "最近活跃会话"}</span>
                <span className="notebook-sec-count">
                  {active.length > 0 ? active.length : recent.length}
                </span>
              </div>

              {active.length > 0 ? (
                <div className="notebook-list">
                  {active.map((s) => (
                    <button
                      key={s.session_id}
                      type="button"
                      className={`notebook-row is-running ${s.session_id === selectedSessionId ? "is-current" : ""}`}
                      onClick={() => onSelectSession(s.session_id)}
                    >
                      <div className="notebook-row-top">
                        <span className="notebook-live-dot" />
                        <span className="notebook-row-title">{s.title || s.session_id}</span>
                        <span className="notebook-row-meta mono">
                          {formatRelativeElapsed(s.started_at, nowMs)}
                        </span>
                      </div>
                      <div className="notebook-row-sub">
                        <span className="notebook-chip">
                          {workerNames[s.worker] || s.worker}
                        </span>
                        {s.project_name && (
                          <span className="notebook-chip subtle">
                            <Folder size={10} />
                            {s.project_name}
                          </span>
                        )}
                        {s.active_tool && (
                          <span className="notebook-tool-tag">{s.active_tool}</span>
                        )}
                        {(s.queue_count ?? 0) > 0 && (
                          <span className="notebook-queue-tag">+{s.queue_count} 排队</span>
                        )}
                      </div>
                    </button>
                  ))}
                </div>
              ) : recent.length > 0 ? (
                <div className="notebook-list">
                  {recent.slice(0, 5).map((s) => (
                    <button
                      key={s.session_id}
                      type="button"
                      className={`notebook-row ${s.session_id === selectedSessionId ? "is-current" : ""}`}
                      onClick={() => onSelectSession(s.session_id)}
                    >
                      <div className="notebook-row-top">
                        <span className="notebook-idle-dot" />
                        <span className="notebook-row-title">{s.title || s.session_id}</span>
                        <span className="notebook-row-meta">{formatShortStamp(s.updated_at)}</span>
                      </div>
                      <div className="notebook-row-sub">
                        <span className="notebook-chip">{workerNames[s.worker] || s.worker}</span>
                        {s.project_name && (
                          <span className="notebook-chip subtle">{s.project_name}</span>
                        )}
                      </div>
                    </button>
                  ))}
                </div>
              ) : (
                <div className="notebook-empty">当前暂无进行中的任务</div>
              )}
            </section>

            {/* 2. Pending P0/P1 Alerts */}
            {alerts.length > 0 && (
              <section className="notebook-sec">
                <div className="notebook-sec-head">
                  <span className="notebook-sec-alert-title">
                    <AlertTriangle size={12} />
                    待处理告警
                  </span>
                  <span className="notebook-sec-count alert">{alerts.length}</span>
                </div>
                <div className="notebook-list">
                  {alerts.map((it) => (
                    <button
                      key={it.id}
                      type="button"
                      className="notebook-row"
                      onClick={() => onOpenInbox(it)}
                    >
                      <div className="notebook-row-top">
                        <span className={`notebook-level ${it.level.toLowerCase()}`}>{it.level}</span>
                        <span className="notebook-row-title">{it.title}</span>
                      </div>
                      {it.summary && (
                        <div className="notebook-row-desc">{it.summary}</div>
                      )}
                    </button>
                  ))}
                </div>
              </section>
            )}

            {/* 3. Recent Deliverables (Media + Key Files) */}
            <section className="notebook-sec">
              <div className="notebook-sec-head">
                <span>近期产物与文件</span>
                <span className="notebook-sec-count">{deliverables.length}</span>
              </div>
              {deliverables.length > 0 ? (
                <div className="notebook-list">
                  {deliverables.slice(0, 8).map((d) => (
                    <button
                      key={d.id}
                      type="button"
                      className="notebook-row"
                      onClick={() => onOpenDeliverable(d)}
                      title={`${d.path}\n来源：${d.session_title}`}
                    >
                      <div className="notebook-row-top">
                        <span className="notebook-deliv-icon">
                          {d.kind === "image" || d.kind === "video" ? (
                            <ImageIcon size={12} />
                          ) : (
                            <FileCode2 size={12} />
                          )}
                        </span>
                        <span className="notebook-row-title mono">{d.title}</span>
                        <span className="notebook-row-meta">{formatShortStamp(d.created_at)}</span>
                      </div>
                      <div className="notebook-row-sub">
                        <span className="notebook-chip subtle">{d.session_title}</span>
                      </div>
                    </button>
                  ))}
                </div>
              ) : (
                <div className="notebook-empty">近 72 小时暂无媒体或文件产物</div>
              )}
            </section>

            {/* 4. Upcoming Schedules */}
            <section className="notebook-sec">
              <div className="notebook-sec-head">
                <span className="notebook-sec-icon-title">
                  <CalendarClock size={12} />
                  下一次定时任务
                </span>
                <button
                  type="button"
                  className="notebook-link-btn"
                  onClick={onOpenSchedules}
                >
                  管理
                </button>
              </div>
              {schedules.length > 0 ? (
                <div className="notebook-list">
                  {schedules.map((t) => (
                    <button
                      key={t.id}
                      type="button"
                      className="notebook-row"
                      onClick={onOpenSchedules}
                    >
                      <div className="notebook-row-top">
                        <span className="notebook-row-title">{t.name}</span>
                        <span className="notebook-row-meta">
                          {formatRelativeNextRun(t.next_run_at, nowMs)}
                        </span>
                      </div>
                      <div className="notebook-row-sub">
                        <span className="notebook-chip">{workerNames[t.worker] || t.worker}</span>
                        <span className="notebook-chip subtle">{t.schedule_desc}</span>
                      </div>
                    </button>
                  ))}
                </div>
              ) : (
                <div className="notebook-empty">暂无启用的定时任务</div>
              )}
            </section>
          </>
        )}
      </div>
    </aside>
  );
}
