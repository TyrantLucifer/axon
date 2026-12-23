import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  AlertCircle,
  Bell,
  BellOff,
  Brain,
  CalendarClock,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  ExternalLink,
  Folder,
  Loader2,
  Pause,
  Pencil,
  Play,
  Plus,
  RefreshCw,
  SlidersHorizontal,
  Trash2,
  X,
} from "lucide-react";
import { SelectMenu } from "./SelectMenu";
import type {
  FeishuChatItem,
  Project,
  ScheduleKind,
  ScheduleNotifyMode,
  ScheduleOverview,
  SchedulePreview,
  ScheduledTask,
  ScheduledTaskRun,
  WorkerInfo,
} from "../types";

interface SchedulesPanelProps {
  projects: Project[];
  workers: WorkerInfo[];
  onOpenSession: (sessionID: string) => void;
  onChanged?: (overview: ScheduleOverview) => void;
}

const CRON_PRESETS: Array<{ label: string; expr: string; hint: string }> = [
  { label: "每 30 分钟", expr: "*/30 * * * *", hint: "高频巡检" },
  { label: "每小时整点", expr: "0 * * * *", hint: "整点检查" },
  { label: "每天 09:00", expr: "0 9 * * *", hint: "每日早报" },
  { label: "工作日 09:00", expr: "0 9 * * 1-5", hint: "周一至周五" },
  { label: "工作日 09:00 & 18:00", expr: "0 9,18 * * 1-5", hint: "早晚两次" },
  { label: "每周一 10:00", expr: "0 10 * * 1", hint: "周报汇总" },
];

function formatDateTime(iso?: string): string {
  if (!iso) return "-";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const mm = String(d.getMonth() + 1).padStart(2, "0");
  const dd = String(d.getDate()).padStart(2, "0");
  const hh = String(d.getHours()).padStart(2, "0");
  const mi = String(d.getMinutes()).padStart(2, "0");
  return `${mm}-${dd} ${hh}:${mi}`;
}

function formatDuration(ms: number): string {
  if (!ms || ms < 0) return "0.0s";
  if (ms < 59_950) return `${(ms / 1000).toFixed(1)}s`;
  const totalSec = Math.max(60, Math.round(ms / 1000));
  if (totalSec < 3600) {
    const m = Math.floor(totalSec / 60);
    const s = totalSec % 60;
    return s === 0 ? `${m}min` : `${m}min ${s}s`;
  }
  const h = Math.floor(totalSec / 3600);
  const m = Math.floor((totalSec % 3600) / 60);
  return m === 0 ? `${h}hour` : `${h}hour ${m}min`;
}

function toDatetimeLocalValue(iso?: string): string {
  const d = iso ? new Date(iso) : new Date(Date.now() + 30 * 60 * 1000);
  if (Number.isNaN(d.getTime())) return "";
  const y = d.getFullYear();
  const m = String(d.getMonth() + 1).padStart(2, "0");
  const day = String(d.getDate()).padStart(2, "0");
  const h = String(d.getHours()).padStart(2, "0");
  const min = String(d.getMinutes()).padStart(2, "0");
  return `${y}-${m}-${day}T${h}:${min}`;
}

function notifyLabel(mode: ScheduleNotifyMode, target?: string): string {
  if (mode === "none") return "不推送飞书";
  const prefix = mode === "on_error" ? "失败推飞书" : "完成推飞书";
  return target ? `${prefix} · ${target}` : `${prefix} · 私聊`;
}

function statusLabel(status?: string): string {
  switch (status) {
    case "running":
      return "执行中";
    case "succeeded":
      return "成功";
    case "failed":
      return "失败";
    case "skipped":
      return "已跳过";
    default:
      return "未执行";
  }
}

export function SchedulesPanel({
  projects,
  workers,
  onOpenSession,
  onChanged,
}: SchedulesPanelProps) {
  const [overview, setOverview] = useState<ScheduleOverview | null>(null);
  const [loading, setLoading] = useState(true);
  const [filter, setFilter] = useState<"all" | "enabled" | "paused">("all");
  const [notice, setNotice] = useState("");
  const [errorMsg, setErrorMsg] = useState("");

  const [expandedTaskID, setExpandedTaskID] = useState<string | null>(null);
  const [runsByTask, setRunsByTask] = useState<Record<string, ScheduledTaskRun[]>>({});
  const [loadingRunsID, setLoadingRunsID] = useState<string | null>(null);
  const [busyTaskID, setBusyTaskID] = useState<string | null>(null);
  const [confirmDeleteID, setConfirmDeleteID] = useState<string | null>(null);

  // Create / Edit modal state
  const [modalOpen, setModalOpen] = useState(false);
  const [editingID, setEditingID] = useState<string | null>(null);
  const [formName, setFormName] = useState("");
  const [formPrompt, setFormPrompt] = useState("");
  const [formProjectID, setFormProjectID] = useState("");
  const [formWorker, setFormWorker] = useState("pi");
  const [formModel, setFormModel] = useState("");
  const [formThinking, setFormThinking] = useState("");
  const [formKind, setFormKind] = useState<ScheduleKind>("cron");
  const [formCron, setFormCron] = useState("0 9 * * 1-5");
  const [formRunAt, setFormRunAt] = useState(() => toDatetimeLocalValue());
  const [formEnabled, setFormEnabled] = useState(true);
  const [formSkipOverlap, setFormSkipOverlap] = useState(true);
  const [formNotifyMode, setFormNotifyMode] = useState<ScheduleNotifyMode>("always");
  const [formNotifyChatID, setFormNotifyChatID] = useState("");
  const [formNotifyTarget, setFormNotifyTarget] = useState("");
  const [saving, setSaving] = useState(false);
  const [formError, setFormError] = useState("");

  const [preview, setPreview] = useState<SchedulePreview | null>(null);
  const [feishuChats, setFeishuChats] = useState<FeishuChatItem[]>([]);
  const onChangedRef = useRef(onChanged);
  onChangedRef.current = onChanged;

  const loadOverview = useCallback(async () => {
    try {
      const res = await fetch("/api/v1/schedules");
      if (!res.ok) return;
      const data = (await res.json()) as ScheduleOverview;
      setOverview(data);
      onChangedRef.current?.(data);
    } finally {
      setLoading(false);
    }
  }, []);

  const loadTaskRuns = useCallback(async (taskID: string) => {
    setLoadingRunsID(taskID);
    try {
      const res = await fetch(`/api/v1/schedules/${encodeURIComponent(taskID)}/runs?limit=20`);
      if (!res.ok) return;
      const data = (await res.json()) as { runs?: ScheduledTaskRun[] };
      setRunsByTask((prev) => ({ ...prev, [taskID]: data.runs ?? [] }));
    } finally {
      setLoadingRunsID(null);
    }
  }, []);

  useEffect(() => {
    void loadOverview();
  }, [loadOverview]);

  // Auto-refresh while any task is actively running (keyed on primitive boolean so poll responses never reset the timer).
  const hasRunningSchedule = (overview?.running_count ?? 0) > 0;
  useEffect(() => {
    if (!hasRunningSchedule) return;
    const timer = setInterval(() => {
      void loadOverview();
      if (expandedTaskID) {
        void loadTaskRuns(expandedTaskID);
      }
    }, 3500);
    return () => clearInterval(timer);
  }, [hasRunningSchedule, expandedTaskID, loadOverview, loadTaskRuns]);

  // Live Cron / Once preview inside the modal.
  useEffect(() => {
    if (!modalOpen) return;
    const timer = setTimeout(() => {
      const body: Record<string, unknown> = {
        kind: formKind,
        cron_expr: formCron,
        timezone: "Asia/Shanghai",
      };
      if (formKind === "once" && formRunAt) {
        const parsed = new Date(formRunAt);
        if (!Number.isNaN(parsed.getTime())) {
          body.run_at = parsed.toISOString();
        }
      }
      fetch("/api/v1/schedules/preview", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      })
        .then((r) => r.json() as Promise<SchedulePreview>)
        .then(setPreview)
        .catch(() => setPreview(null));
    }, 180);
    return () => clearTimeout(timer);
  }, [modalOpen, formKind, formCron, formRunAt]);

  // Load Feishu chats once when modal opens so user can optionally pick a target group.
  useEffect(() => {
    if (!modalOpen || feishuChats.length > 0) return;
    fetch("/api/v1/feishu/chats")
      .then((r) => (r.ok ? (r.json() as Promise<{ chats?: FeishuChatItem[] }>) : null))
      .then((d) => {
        if (d?.chats) setFeishuChats(d.chats);
      })
      .catch(() => {});
  }, [modalOpen, feishuChats.length]);

  const selectedWorkerInfo = useMemo(
    () => workers.find((w) => w.name === formWorker) || workers[0],
    [workers, formWorker]
  );

  const openCreateModal = () => {
    setEditingID(null);
    setFormName("");
    setFormPrompt("");
    setFormProjectID("");
    setFormWorker(workers[0]?.name || "pi");
    setFormModel("");
    setFormThinking("");
    setFormKind("cron");
    setFormCron("0 9 * * 1-5");
    setFormRunAt(toDatetimeLocalValue());
    setFormEnabled(true);
    setFormSkipOverlap(true);
    setFormNotifyMode("always");
    setFormNotifyChatID("");
    setFormNotifyTarget("");
    setFormError("");
    setModalOpen(true);
  };

  const openEditModal = (t: ScheduledTask) => {
    setEditingID(t.id);
    setFormName(t.name);
    setFormPrompt(t.prompt);
    setFormProjectID(t.project_id || "");
    setFormWorker(t.worker || "pi");
    setFormModel(t.model || "");
    setFormThinking(t.thinking || "");
    setFormKind(t.kind || "cron");
    setFormCron(t.cron_expr || "0 9 * * 1-5");
    setFormRunAt(toDatetimeLocalValue(t.run_at));
    setFormEnabled(t.enabled);
    setFormSkipOverlap(t.skip_if_running);
    setFormNotifyMode(t.notify_mode || "always");
    setFormNotifyChatID(t.notify_chat_id || "");
    setFormNotifyTarget(t.notify_target || "");
    setFormError("");
    setModalOpen(true);
  };

  const handleSaveTask = async () => {
    if (!formName.trim()) {
      setFormError("请填写任务名称");
      return;
    }
    if (!formPrompt.trim()) {
      setFormError("请填写 Agent 执行指令（Prompt）");
      return;
    }
    setSaving(true);
    setFormError("");
    try {
      const payload: Record<string, unknown> = {
        name: formName.trim(),
        prompt: formPrompt.trim(),
        project_id: formProjectID,
        worker: formWorker,
        model: formModel,
        thinking: formThinking,
        kind: formKind,
        cron_expr: formKind === "cron" ? formCron.trim() : "",
        timezone: "Asia/Shanghai",
        enabled: formEnabled,
        skip_if_running: formSkipOverlap,
        notify_mode: formNotifyMode,
        notify_chat_id: formNotifyChatID,
        notify_target: formNotifyTarget,
      };
      if (formKind === "once") {
        const dt = new Date(formRunAt);
        if (Number.isNaN(dt.getTime())) {
          setFormError("请选择有效的执行时间");
          return;
        }
        payload.run_at = dt.toISOString();
      }
      const url = editingID
        ? `/api/v1/schedules/${encodeURIComponent(editingID)}`
        : "/api/v1/schedules";
      const res = await fetch(url, {
        method: editingID ? "PUT" : "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setFormError(err.error || `保存失败（HTTP ${res.status}）`);
        return;
      }
      setModalOpen(false);
      setNotice(editingID ? `已更新定时任务「${formName.trim()}」` : `已创建定时任务「${formName.trim()}」`);
      await loadOverview();
    } finally {
      setSaving(false);
    }
  };

  const handleToggle = async (t: ScheduledTask) => {
    setBusyTaskID(t.id);
    setErrorMsg("");
    try {
      const res = await fetch(`/api/v1/schedules/${encodeURIComponent(t.id)}/toggle`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ enabled: !t.enabled }),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(err.error || "切换状态失败");
        return;
      }
      setNotice(!t.enabled ? `已启用「${t.name}」` : `已暂停「${t.name}」`);
      await loadOverview();
    } finally {
      setBusyTaskID(null);
    }
  };

  const handleRunNow = async (t: ScheduledTask) => {
    setBusyTaskID(t.id);
    setErrorMsg("");
    try {
      const res = await fetch(`/api/v1/schedules/${encodeURIComponent(t.id)}/run`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ trigger: "manual" }),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(err.error || "触发执行失败");
        return;
      }
      setNotice(`已触发「${t.name}」立即试跑（自动新建独立会话）`);
      setExpandedTaskID(t.id);
      await Promise.all([loadOverview(), loadTaskRuns(t.id)]);
    } finally {
      setBusyTaskID(null);
    }
  };

  const handleDelete = async (t: ScheduledTask) => {
    setBusyTaskID(t.id);
    try {
      const res = await fetch(`/api/v1/schedules/${encodeURIComponent(t.id)}`, {
        method: "DELETE",
      });
      if (!res.ok) return;
      setConfirmDeleteID(null);
      if (expandedTaskID === t.id) setExpandedTaskID(null);
      setNotice(`已删除定时任务「${t.name}」`);
      await loadOverview();
    } finally {
      setBusyTaskID(null);
    }
  };

  const toggleExpandRuns = (taskID: string) => {
    if (expandedTaskID === taskID) {
      setExpandedTaskID(null);
      return;
    }
    setExpandedTaskID(taskID);
    void loadTaskRuns(taskID);
  };

  const tasks = overview?.tasks ?? [];
  const filteredTasks = tasks.filter((t) => {
    if (filter === "enabled") return t.enabled;
    if (filter === "paused") return !t.enabled;
    return true;
  });

  return (
    <div className="page-scroll">
      <div className="page-container">
        <header className="feishu-header">
          <div>
            <h2>定时任务</h2>
            <p>
              云端 24 小时自动调度 Agent 执行巡检、日报或定时研发任务，每次触发新建干净会话，完成后支持飞书卡片直达接管。
            </p>
          </div>
          <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
            <button type="button" className="btn primary" onClick={openCreateModal}>
              <Plus size={14} />
              <span>新建定时任务</span>
            </button>
            <button type="button" className="btn ghost" onClick={() => void loadOverview()}>
              <RefreshCw size={14} className={loading ? "spin" : ""} />
              <span>刷新</span>
            </button>
          </div>
        </header>

        {/* KPI 概览 */}
        <div className="usage-kpi-grid">
          <div className="usage-kpi-card">
            <span className="usage-kpi-label">全部任务</span>
            <strong className="usage-kpi-value">{overview?.total_count ?? 0}</strong>
            <span className="usage-kpi-sub">时区：{overview?.timezone || "Asia/Shanghai"}</span>
          </div>
          <div className="usage-kpi-card">
            <span className="usage-kpi-label">启用中</span>
            <strong className="usage-kpi-value">{overview?.enabled_count ?? 0}</strong>
            <span className="usage-kpi-sub">
              {overview?.running_count ? `${overview.running_count} 个正在运行` : "空闲待命中"}
            </span>
          </div>
          <div className="usage-kpi-card">
            <span className="usage-kpi-label">今日执行</span>
            <strong className="usage-kpi-value">{overview?.today_runs ?? 0}</strong>
            <span className="usage-kpi-sub">每次触发独立干净会话</span>
          </div>
          <div className="usage-kpi-card">
            <span className="usage-kpi-label">今日异常</span>
            <strong
              className="usage-kpi-value"
              style={{ color: (overview?.today_errors ?? 0) > 0 ? "var(--red)" : undefined }}
            >
              {overview?.today_errors ?? 0}
            </strong>
            <span className="usage-kpi-sub">支持飞书 /cron 与 CLI 管理</span>
          </div>
        </div>

        {notice && (
          <div className="feishu-toast" style={{ justifyContent: "space-between" }}>
            <span>{notice}</span>
            <button type="button" className="btn ghost xs" onClick={() => setNotice("")}>
              <X size={12} />
            </button>
          </div>
        )}
        {errorMsg && (
          <div className="feishu-hint" style={{ color: "var(--red)" }}>
            {errorMsg}
          </div>
        )}

        {tasks.length > 0 && (
          <div className="inbox-toolbar">
            <div className="usage-seg-group sm">
              {(
                [
                  ["all", `全部 (${tasks.length})`],
                  ["enabled", `启用中 (${tasks.filter((x) => x.enabled).length})`],
                  ["paused", `已暂停 (${tasks.filter((x) => !x.enabled).length})`],
                ] as const
              ).map(([k, label]) => (
                <button
                  key={k}
                  type="button"
                  className={`usage-seg-btn ${filter === k ? "active" : ""}`}
                  onClick={() => setFilter(k)}
                >
                  {label}
                </button>
              ))}
            </div>
          </div>
        )}

        {!loading && tasks.length === 0 ? (
          <div className="empty-card">
            <CalendarClock size={28} />
            <h3>暂无定时任务</h3>
            <p>
              创建第一个定时任务，让 Agent 按计划自动巡检服务、汇总飞书消息或定时跑测试；也可通过{" "}
              <code>axon cron create</code> 或飞书 <code>/cron</code> 管理。
            </p>
            <button type="button" className="btn primary" onClick={openCreateModal}>
              <Plus size={14} />
              <span>立即创建定时任务</span>
            </button>
          </div>
        ) : filteredTasks.length === 0 ? (
          <div className="empty-card">
            <Clock size={24} />
            <h3>当前筛选下暂无任务</h3>
            <button type="button" className="btn ghost sm" onClick={() => setFilter("all")}>
              查看全部任务
            </button>
          </div>
        ) : (
          <div className="cards-grid">
            {filteredTasks.map((t) => {
              const isExpanded = expandedTaskID === t.id;
              const taskRuns = runsByTask[t.id] ?? [];
              const isBusy = busyTaskID === t.id;
              const confirming = confirmDeleteID === t.id;

              return (
                <article key={t.id} className={`feishu-card sched-card ${!t.enabled ? "is-paused" : ""}`}>
                  <div className="sched-card-top">
                    <div className="sched-title-group">
                      <span
                        className={`sched-status-dot ${
                          t.running ? "running" : t.enabled ? "enabled" : "paused"
                        }`}
                        title={t.running ? "运行中" : t.enabled ? "已启用" : "已暂停"}
                      />
                      <strong className="sched-name">{t.name}</strong>
                      <span className="sched-pill schedule">
                        <Clock size={11} />
                        <span>{t.schedule_desc || t.cron_expr}</span>
                      </span>
                      {t.kind === "cron" && t.cron_expr && (
                        <code className="sched-cron-code">{t.cron_expr}</code>
                      )}
                    </div>
                    <div className="sched-badges">
                      <span className={`worker-chip w-${t.worker}`}>
                        {t.worker}
                        {t.model ? ` · ${t.model}` : ""}
                      </span>
                      {t.project_name && (
                        <span className="sched-pill">
                          <Folder size={11} />
                          <span>{t.project_name}</span>
                        </span>
                      )}
                      <span className="sched-pill">
                        {t.notify_mode === "none" ? <BellOff size={11} /> : <Bell size={11} />}
                        <span>{notifyLabel(t.notify_mode, t.notify_target)}</span>
                      </span>
                    </div>
                  </div>

                  <p className="sched-prompt-preview">{t.prompt}</p>

                  <div className="sched-meta-row">
                    <span>
                      下次触发：<strong>{t.enabled ? formatDateTime(t.next_run_at) : "已暂停"}</strong>
                    </span>
                    <span>·</span>
                    <span>
                      上次执行：
                      {t.last_run_at ? (
                        <strong className={`sched-run-text ${t.last_status || ""}`}>
                          {statusLabel(t.last_status)} ({formatDateTime(t.last_run_at)})
                        </strong>
                      ) : (
                        "尚未执行"
                      )}
                    </span>
                    <span>·</span>
                    <span>累计 {t.run_count} 次</span>
                    {t.last_session_id && (
                      <>
                        <span>·</span>
                        <button
                          type="button"
                          className="sched-link-btn"
                          onClick={() => onOpenSession(t.last_session_id!)}
                        >
                          <span>打开上次会话</span>
                          <ExternalLink size={11} />
                        </button>
                      </>
                    )}
                  </div>

                  <div className="sched-actions">
                    <button
                      type="button"
                      className="btn primary sm"
                      disabled={isBusy || t.running}
                      onClick={() => void handleRunNow(t)}
                    >
                      {t.running ? (
                        <Loader2 size={13} className="spin" />
                      ) : (
                        <Play size={13} />
                      )}
                      <span>{t.running ? "运行中..." : "立即试跑"}</span>
                    </button>

                    <button
                      type="button"
                      className="btn ghost sm"
                      disabled={isBusy}
                      onClick={() => void handleToggle(t)}
                    >
                      {t.enabled ? <Pause size={13} /> : <Play size={13} />}
                      <span>{t.enabled ? "暂停" : "启用"}</span>
                    </button>

                    <button
                      type="button"
                      className="btn ghost sm"
                      onClick={() => toggleExpandRuns(t.id)}
                    >
                      {isExpanded ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
                      <span>运行记录 ({t.run_count})</span>
                    </button>

                    <div className="sched-actions-right">
                      <button
                        type="button"
                        className="btn ghost sm"
                        onClick={() => openEditModal(t)}
                      >
                        <Pencil size={13} />
                        <span>编辑</span>
                      </button>

                      {confirming ? (
                        <div className="sched-confirm-inline">
                          <span>确认删除？</span>
                          <button
                            type="button"
                            className="btn danger xs"
                            disabled={isBusy}
                            onClick={() => void handleDelete(t)}
                          >
                            删除
                          </button>
                          <button
                            type="button"
                            className="btn ghost xs"
                            onClick={() => setConfirmDeleteID(null)}
                          >
                            取消
                          </button>
                        </div>
                      ) : (
                        <button
                          type="button"
                          className="btn ghost sm"
                          title="删除此定时任务"
                          onClick={() => setConfirmDeleteID(t.id)}
                        >
                          <Trash2 size={13} />
                        </button>
                      )}
                    </div>
                  </div>

                  {isExpanded && (
                    <div className="sched-runs-box">
                      {loadingRunsID === t.id ? (
                        <div className="sched-runs-empty">
                          <Loader2 size={13} className="spin" />
                          <span>加载运行历史...</span>
                        </div>
                      ) : taskRuns.length === 0 ? (
                        <div className="sched-runs-empty">暂无运行记录，可点击上方「立即试跑」验证。</div>
                      ) : (
                        <div className="sched-runs-list">
                          {taskRuns.map((r) => (
                            <div key={r.id} className="sched-run-row">
                              <div className="sched-run-head">
                                <span className={`sched-run-badge ${r.status}`}>
                                  {r.status === "succeeded" && <CheckCircle2 size={11} />}
                                  {r.status === "failed" && <AlertCircle size={11} />}
                                  {r.status === "running" && <Loader2 size={11} className="spin" />}
                                  <span>{statusLabel(r.status)}</span>
                                </span>
                                <span className="sched-run-meta">
                                  {formatDateTime(r.started_at)} · 耗时 {formatDuration(r.duration_ms)} · 触发：{r.trigger}
                                </span>
                                {r.session_id && (
                                  <button
                                    type="button"
                                    className="btn ghost xs"
                                    style={{ marginLeft: "auto" }}
                                    onClick={() => onOpenSession(r.session_id!)}
                                  >
                                    <span>查看会话</span>
                                    <ExternalLink size={11} />
                                  </button>
                                )}
                              </div>
                              {r.error && <div className="sched-run-err">{r.error}</div>}
                              {r.summary && <div className="sched-run-summary">{r.summary}</div>}
                            </div>
                          ))}
                        </div>
                      )}
                    </div>
                  )}
                </article>
              );
            })}
          </div>
        )}

        {/* 新建 / 编辑弹窗 */}
        {modalOpen && (
          <div className="modal-backdrop" onClick={() => !saving && setModalOpen(false)}>
            <div className="modal-card sched-modal" onClick={(e) => e.stopPropagation()}>
              <div className="modal-header">
                <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
                  <CalendarClock size={17} />
                  <h3>{editingID ? "编辑定时任务" : "新建定时任务"}</h3>
                </div>
                <button
                  type="button"
                  className="icon-btn"
                  onClick={() => !saving && setModalOpen(false)}
                >
                  <X size={16} />
                </button>
              </div>

              <div className="modal-form sched-form">
                <div className="sched-form-row two-col">
                  <label className="field">
                    <span>任务名称 *</span>
                    <input
                      className="input"
                      placeholder="例如：每日清洗链路巡检、每周代码变更周报"
                      value={formName}
                      onChange={(e) => setFormName(e.target.value)}
                    />
                  </label>
                  <div className="field">
                    <span>项目空间（可选）</span>
                    <SelectMenu
                      value={formProjectID}
                      placeholder="不绑定项目（临时工作区）"
                      menuTitle="选择项目空间"
                      leadingIcon={<Folder size={13} />}
                      options={[
                        { value: "", label: "不绑定项目（临时工作区）", desc: "在默认目录独立运行" },
                        ...projects.map((p) => ({
                          value: p.id,
                          label: p.name,
                          desc: p.repo_path || "项目空间",
                          icon: <Folder size={13} />,
                        })),
                      ]}
                      onChange={setFormProjectID}
                    />
                  </div>
                </div>

                <label className="field">
                  <span>执行指令（Prompt）*</span>
                  <textarea
                    className="textarea"
                    rows={4}
                    placeholder="描述 Agent 每次触发时要自动完成的任务，例如：检查过去 24 小时流水线失败任务并整理排查建议..."
                    value={formPrompt}
                    onChange={(e) => setFormPrompt(e.target.value)}
                  />
                </label>

                <div className="sched-form-row three-col">
                  <div className="field">
                    <span>执行引擎</span>
                    <SelectMenu
                      value={formWorker}
                      menuTitle="选择执行引擎"
                      options={workers.map((w) => ({
                        value: w.name,
                        label: w.name,
                        desc: w.default_model || w.name,
                      }))}
                      onChange={(nextW) => {
                        setFormWorker(nextW);
                        setFormModel("");
                        setFormThinking("");
                      }}
                    />
                  </div>
                  <div className="field">
                    <span>模型（可选）</span>
                    <SelectMenu
                      value={formModel}
                      placeholder="引擎默认模型"
                      menuTitle="选择模型"
                      leadingIcon={<SlidersHorizontal size={12} />}
                      options={[
                        {
                          value: "",
                          label: selectedWorkerInfo?.default_model
                            ? `默认 (${selectedWorkerInfo.default_model})`
                            : "引擎默认模型",
                        },
                        ...(selectedWorkerInfo?.models ?? []).map((m) => ({
                          value: m.id,
                          label: m.label || m.id,
                          desc: m.provider ? `${m.provider} · ${m.id}` : m.id,
                        })),
                      ]}
                      onChange={setFormModel}
                    />
                  </div>
                  <div className="field">
                    <span>思考强度</span>
                    <SelectMenu
                      value={formThinking}
                      placeholder="默认"
                      menuTitle="选择思考强度"
                      leadingIcon={<Brain size={12} />}
                      options={[
                        { value: "", label: "默认" },
                        ...(selectedWorkerInfo?.thinking_levels ?? []).map((lv) => ({
                          value: lv,
                          label: lv,
                        })),
                      ]}
                      onChange={setFormThinking}
                    />
                  </div>
                </div>

                <div className="field">
                  <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
                    <span>调度规则（Asia/Shanghai）</span>
                    <div className="usage-seg-group sm">
                      <button
                        type="button"
                        className={`usage-seg-btn ${formKind === "cron" ? "active" : ""}`}
                        onClick={() => setFormKind("cron")}
                      >
                        周期重复 (Cron)
                      </button>
                      <button
                        type="button"
                        className={`usage-seg-btn ${formKind === "once" ? "active" : ""}`}
                        onClick={() => setFormKind("once")}
                      >
                        一次性定时
                      </button>
                    </div>
                  </div>

                  {formKind === "cron" ? (
                    <>
                      <div className="sched-preset-row">
                        {CRON_PRESETS.map((p) => (
                          <button
                            key={p.expr}
                            type="button"
                            className={`btn xs ${formCron.trim() === p.expr ? "primary" : "ghost"}`}
                            onClick={() => setFormCron(p.expr)}
                            title={`${p.hint} · ${p.expr}`}
                          >
                            {p.label}
                          </button>
                        ))}
                      </div>
                      <input
                        className="input mono"
                        placeholder="分 时 日 月 周，例如：0 9 * * 1-5"
                        value={formCron}
                        onChange={(e) => setFormCron(e.target.value)}
                      />
                    </>
                  ) : (
                    <input
                      type="datetime-local"
                      className="input"
                      value={formRunAt}
                      onChange={(e) => setFormRunAt(e.target.value)}
                    />
                  )}

                  {preview && (
                    <div className={`sched-preview-box ${preview.valid ? "valid" : "invalid"}`}>
                      {preview.valid ? (
                        <>
                          <div className="sched-preview-head">
                            <CheckCircle2 size={13} />
                            <strong>{preview.description}</strong>
                          </div>
                          {preview.next_runs && preview.next_runs.length > 0 && (
                            <div className="sched-preview-times">
                              即将触发：
                              {preview.next_runs.slice(0, 3).map((ts) => formatDateTime(ts)).join("  ·  ")}
                            </div>
                          )}
                        </>
                      ) : (
                        <div className="sched-preview-head">
                          <AlertCircle size={13} />
                          <span>{preview.error || "表达式格式无效"}</span>
                        </div>
                      )}
                    </div>
                  )}
                </div>

                <div className="sched-form-row two-col">
                  <div className="field">
                    <span>飞书结果推送</span>
                    <SelectMenu
                      value={formNotifyMode}
                      direction="up"
                      menuTitle="飞书通知策略"
                      leadingIcon={<Bell size={13} />}
                      options={[
                        { value: "always", label: "每次完成都推送卡片", desc: "带摘要与「在飞书继续对话」按钮" },
                        { value: "on_error", label: "仅执行失败时推送", desc: "静默成功，出错才告警" },
                        { value: "none", label: "不推送飞书", desc: "仅在 Web 端查看运行历史" },
                      ]}
                      onChange={(v) => setFormNotifyMode(v as ScheduleNotifyMode)}
                    />
                  </div>
                  <div className="field">
                    <span>推送目标</span>
                    <SelectMenu
                      value={formNotifyChatID}
                      direction="up"
                      placeholder="私聊发给我（默认）"
                      menuTitle="选择飞书推送目标"
                      options={[
                        { value: "", label: "私聊发给我（默认）", desc: "通过 Axon 机器人直发私聊卡片" },
                        ...feishuChats.map((c) => ({
                          value: c.chat_id,
                          label: c.name || c.chat_id,
                          desc: c.chat_id,
                        })),
                      ]}
                      onChange={(cid) => {
                        setFormNotifyChatID(cid);
                        const found = feishuChats.find((c) => c.chat_id === cid);
                        setFormNotifyTarget(found?.name || "");
                      }}
                    />
                  </div>
                </div>

                <div className="sched-checkbox-row">
                  <label className="sched-checkbox">
                    <input
                      type="checkbox"
                      checked={formSkipOverlap}
                      onChange={(e) => setFormSkipOverlap(e.target.checked)}
                    />
                    <span>防重叠保护（上次未跑完时跳过本次触发）</span>
                  </label>
                  <label className="sched-checkbox">
                    <input
                      type="checkbox"
                      checked={formEnabled}
                      onChange={(e) => setFormEnabled(e.target.checked)}
                    />
                    <span>保存后立即启用</span>
                  </label>
                </div>

                {formError && (
                  <div className="feishu-hint" style={{ color: "var(--red)" }}>
                    {formError}
                  </div>
                )}

                <div className="modal-actions">
                  <button
                    type="button"
                    className="btn ghost"
                    disabled={saving}
                    onClick={() => setModalOpen(false)}
                  >
                    取消
                  </button>
                  <button
                    type="button"
                    className="btn primary"
                    disabled={saving || (preview !== null && !preview.valid)}
                    onClick={() => void handleSaveTask()}
                  >
                    {saving ? "保存中..." : editingID ? "保存修改" : "创建任务"}
                  </button>
                </div>
              </div>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
