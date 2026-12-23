import { useCallback, useEffect, useMemo, useState, type DragEvent } from "react";
import { useQueryClient } from "@tanstack/react-query";
import {
  Bell,
  BellOff,
  Calendar,
  Check,
  CheckCircle2,
  Circle,
  Clock,
  Columns3,
  Edit3,
  Folder,
  LayoutList,
  Loader2,
  MessageSquare,
  Play,
  Plus,
  RefreshCw,
  Send,
  Sparkles,
  Star,
  Trash2,
  X,
} from "lucide-react";
import { api, apiFetch } from "../../api/client";
import { SelectMenu } from "../../components/SelectMenu";
import type { Project, TodoItem, TodoPriority, TodoReminderConfig, TodoStatus } from "../../types";

interface TodosViewProps {
  onOpenSession: (sessionId: string) => void;
}

type ViewMode = "board" | "list";

const STATUS_COLUMNS: { key: TodoStatus; label: string; emptyHint: string }[] = [
  { key: "todo", label: "待处理", emptyHint: "暂无待处理事项" },
  { key: "doing", label: "进行中", emptyHint: "拖入或点击「开始」推进" },
  { key: "done", label: "已完成", emptyHint: "勾选完成的事项会显示在这里" },
];

function formatLocalDateTime(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const now = new Date();
  const pad = (n: number) => String(n).padStart(2, "0");
  const sameDay = (a: Date, b: Date) =>
    a.getFullYear() === b.getFullYear() &&
    a.getMonth() === b.getMonth() &&
    a.getDate() === b.getDate();
  if (sameDay(d, now)) {
    return `今天 ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }
  const tmr = new Date(now.getTime() + 86_400_000);
  if (sameDay(d, tmr)) {
    return `明天 ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function toLocalInputValue(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function fromLocalInputValue(val: string): string | undefined {
  const trimmed = val.trim();
  if (!trimmed) return undefined;
  const d = new Date(trimmed);
  if (Number.isNaN(d.getTime())) return undefined;
  return d.toISOString();
}

function computePresetReminderISO(preset: string): string | undefined {
  const now = new Date();
  switch (preset) {
    case "1h":
      return new Date(now.getTime() + 3_600_000).toISOString();
    case "today_18": {
      const target = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 18, 0, 0);
      if (target.getTime() <= now.getTime()) {
        target.setDate(target.getDate() + 1);
      }
      return target.toISOString();
    }
    case "tomorrow_10": {
      const target = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1, 10, 0, 0);
      return target.toISOString();
    }
    default:
      return undefined;
  }
}

export function TodosView({ onOpenSession }: TodosViewProps) {
  const queryClient = useQueryClient();

  const [items, setItems] = useState<TodoItem[]>([]);
  const [projects, setProjects] = useState<Project[]>([]);
  const [config, setConfig] = useState<TodoReminderConfig>({
    enabled: true,
    digest_times: ["10:00", "14:00", "19:00"],
    workdays_only: true,
    timezone: "Asia/Shanghai",
  });

  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [notice, setNotice] = useState("");
  const [errorMsg, setErrorMsg] = useState("");

  // Filters & view mode
  const [viewMode, setViewMode] = useState<ViewMode>("board");
  const [projectFilter, setProjectFilter] = useState("");
  const [searchQuery, setSearchQuery] = useState("");
  const [showAllDone, setShowAllDone] = useState(false);

  // Quick-capture bar
  const [quickText, setQuickText] = useState("");
  const [smartParse, setSmartParse] = useState(true);
  const [quickProjectId, setQuickProjectId] = useState("");
  const [quickPriority, setQuickPriority] = useState<TodoPriority>("normal");
  const [quickReminderPreset, setQuickReminderPreset] = useState("");
  const [creating, setCreating] = useState(false);

  // Reminder settings panel
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [draftConfig, setDraftConfig] = useState<TodoReminderConfig>(config);
  const [newTimeInput, setNewTimeInput] = useState("16:00");
  const [savingConfig, setSavingConfig] = useState(false);
  const [sendingDigest, setSendingDigest] = useState(false);

  // Drag-and-drop & per-item busy state
  const [dragTodoId, setDragTodoId] = useState<string | null>(null);
  const [dragOverCol, setDragOverCol] = useState<TodoStatus | null>(null);
  const [busyId, setBusyId] = useState("");

  // Edit modal
  const [editingItem, setEditingItem] = useState<TodoItem | null>(null);
  const [editTitle, setEditTitle] = useState("");
  const [editNotes, setEditNotes] = useState("");
  const [editProjectId, setEditProjectId] = useState("");
  const [editPriority, setEditPriority] = useState<TodoPriority>("normal");
  const [editStatus, setEditStatus] = useState<TodoStatus>("todo");
  const [editRemindLocal, setEditRemindLocal] = useState("");
  const [editDueLocal, setEditDueLocal] = useState("");
  const [savingEdit, setSavingEdit] = useState(false);

  const flashNotice = useCallback((msg: string) => {
    setErrorMsg("");
    setNotice(msg);
  }, []);

  const syncNotebookCache = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: ["notebook"] });
  }, [queryClient]);

  const loadAll = useCallback(async (silent = false) => {
    if (!silent) setLoading(true);
    else setRefreshing(true);
    setErrorMsg("");
    try {
      const [todoRes, projRes] = await Promise.all([
        api.listTodos(),
        apiFetch<{ projects?: Project[] }>("/api/v1/projects").catch(() => ({ projects: [] })),
      ]);
      setItems(Array.isArray(todoRes.items) ? todoRes.items : []);
      if (todoRes.config) {
        setConfig(todoRes.config);
        setDraftConfig(todoRes.config);
      }
      setProjects(Array.isArray(projRes.projects) ? projRes.projects : []);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "加载待办失败");
    } finally {
      setLoading(false);
      setRefreshing(false);
    }
  }, []);

  useEffect(() => {
    void loadAll(false);
  }, [loadAll]);

  useEffect(() => {
    if (!notice) return;
    const tid = window.setTimeout(() => setNotice(""), 4500);
    return () => window.clearTimeout(tid);
  }, [notice]);

  const projectOptions = useMemo(
    () => [
      { value: "", label: "全部项目", desc: "显示全部个人待办" },
      { value: "__unassigned__", label: "未归属项目", desc: "临时/个人通用待办" },
      ...projects.map((p) => ({
        value: p.id,
        label: p.name,
        desc: p.description || p.repo_path || "项目空间",
      })),
    ],
    [projects]
  );

  const assignProjectOptions = useMemo(
    () => [
      { value: "", label: "不绑定项目", desc: "通用个人待办" },
      ...projects.map((p) => ({
        value: p.id,
        label: p.name,
        desc: p.description || p.repo_path || "项目空间",
      })),
    ],
    [projects]
  );

  const filteredItems = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    return items.filter((it) => {
      if (projectFilter === "__unassigned__" && it.project_id) return false;
      if (projectFilter && projectFilter !== "__unassigned__" && it.project_id !== projectFilter) {
        return false;
      }
      if (!q) return true;
      return (
        it.title.toLowerCase().includes(q) ||
        (it.notes || "").toLowerCase().includes(q) ||
        (it.project_name || "").toLowerCase().includes(q) ||
        (it.source_label || "").toLowerCase().includes(q)
      );
    });
  }, [items, projectFilter, searchQuery]);

  const grouped = useMemo(() => {
    const map: Record<TodoStatus, TodoItem[]> = { todo: [], doing: [], done: [] };
    for (const it of filteredItems) {
      map[it.status]?.push(it);
    }
    return map;
  }, [filteredItems]);

  const openCount = grouped.todo.length + grouped.doing.length;
  const overdueCount = useMemo(() => {
    const nowMs = Date.now();
    return [...grouped.todo, ...grouped.doing].filter((it) => {
      const ts = it.due_at || it.remind_at;
      return ts ? Date.parse(ts) < nowMs : false;
    }).length;
  }, [grouped.doing, grouped.todo]);

  const handleQuickCreate = async (e: React.FormEvent) => {
    e.preventDefault();
    const text = quickText.trim();
    if (!text || creating) return;
    setCreating(true);
    setErrorMsg("");
    try {
      const remindISO = computePresetReminderISO(quickReminderPreset);
      const res = await api.createTodo({
        title: text,
        project_id: quickProjectId || undefined,
        priority: quickPriority,
        remind_at: remindISO,
        due_at: remindISO,
        source_type: "web",
        smart_parse: smartParse && !remindISO,
      });
      const added = "items" in res && Array.isArray(res.items) ? res.items : [res as TodoItem];
      setQuickText("");
      setQuickReminderPreset("");
      setQuickPriority("normal");
      await loadAll(true);
      syncNotebookCache();
      flashNotice(
        added.length > 1
          ? `✨ 已智能拆解并加入 ${added.length} 条待办`
          : `✅ 已加入待办「${added[0].title}」`
      );
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "添加待办失败");
    } finally {
      setCreating(false);
    }
  };

  const handleMoveStatus = async (item: TodoItem, nextStatus: TodoStatus) => {
    if (item.status === nextStatus) return;
    setBusyId(item.id);
    setItems((prev) =>
      prev.map((x) => (x.id === item.id ? { ...x, status: nextStatus } : x))
    );
    try {
      const updated = await api.updateTodo(item.id, { status: nextStatus });
      setItems((prev) => prev.map((x) => (x.id === item.id ? updated : x)));
      syncNotebookCache();
    } catch (err) {
      await loadAll(true);
      setErrorMsg(err instanceof Error ? err.message : "更新状态失败");
    } finally {
      setBusyId("");
    }
  };

  const handleTogglePriority = async (item: TodoItem) => {
    const next: TodoPriority = item.priority === "high" ? "normal" : "high";
    setBusyId(item.id);
    try {
      const updated = await api.updateTodo(item.id, { priority: next });
      setItems((prev) => prev.map((x) => (x.id === item.id ? updated : x)));
      syncNotebookCache();
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "更新重要标记失败");
    } finally {
      setBusyId("");
    }
  };

  const handleSnooze = async (item: TodoItem, preset: "1h" | "tomorrow_10") => {
    setBusyId(item.id);
    try {
      const updated = await api.snoozeTodo(item.id, { preset });
      setItems((prev) => prev.map((x) => (x.id === item.id ? updated : x)));
      syncNotebookCache();
      flashNotice(preset === "1h" ? "⏰ 已设置为 1 小时后飞书提醒" : "📅 已设置为明早 10:00 飞书提醒");
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "设置提醒失败");
    } finally {
      setBusyId("");
    }
  };

  const handleDelete = async (item: TodoItem) => {
    setBusyId(item.id);
    try {
      await api.deleteTodo(item.id);
      setItems((prev) => prev.filter((x) => x.id !== item.id));
      syncNotebookCache();
      flashNotice(`已删除「${item.title}」`);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "删除失败");
    } finally {
      setBusyId("");
    }
  };

  const handleStartSession = async (item: TodoItem) => {
    setBusyId(item.id);
    try {
      const res = await api.startSessionFromTodo(item.id);
      setItems((prev) => prev.map((x) => (x.id === item.id ? res.todo : x)));
      syncNotebookCache();
      onOpenSession(res.session.id);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "创建 AI 辅助会话失败");
    } finally {
      setBusyId("");
    }
  };

  const openEditModal = (item: TodoItem) => {
    setEditingItem(item);
    setEditTitle(item.title);
    setEditNotes(item.notes || "");
    setEditProjectId(item.project_id || "");
    setEditPriority(item.priority);
    setEditStatus(item.status);
    setEditRemindLocal(toLocalInputValue(item.remind_at));
    setEditDueLocal(toLocalInputValue(item.due_at));
  };

  const handleSaveEdit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!editingItem || savingEdit) return;
    setSavingEdit(true);
    setErrorMsg("");
    try {
      const remindISO = fromLocalInputValue(editRemindLocal);
      const dueISO = fromLocalInputValue(editDueLocal);
      const updated = await api.updateTodo(editingItem.id, {
        title: editTitle.trim(),
        notes: editNotes.trim(),
        project_id: editProjectId,
        priority: editPriority,
        status: editStatus,
        remind_at: remindISO,
        clear_remind_at: !remindISO,
        due_at: dueISO,
        clear_due_at: !dueISO,
      });
      setItems((prev) => prev.map((x) => (x.id === updated.id ? updated : x)));
      setEditingItem(null);
      syncNotebookCache();
      flashNotice("已保存待办修改");
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "保存修改失败");
    } finally {
      setSavingEdit(false);
    }
  };

  // Drag & drop handlers
  const onDragStart = (id: string) => {
    setDragTodoId(id);
  };
  const onDragOverCol = (e: DragEvent, col: TodoStatus) => {
    e.preventDefault();
    if (dragOverCol !== col) setDragOverCol(col);
  };
  const onDropCol = (e: DragEvent, col: TodoStatus) => {
    e.preventDefault();
    setDragOverCol(null);
    if (!dragTodoId) return;
    const item = items.find((x) => x.id === dragTodoId);
    setDragTodoId(null);
    if (item && item.status !== col) {
      void handleMoveStatus(item, col);
    }
  };

  // Reminder config actions
  const handleAddDigestTime = () => {
    const t = newTimeInput.trim();
    if (!/^\d{2}:\d{2}$/.test(t)) return;
    const cur = draftConfig.digest_times ?? [];
    if (cur.includes(t)) return;
    setDraftConfig({ ...draftConfig, digest_times: [...cur, t].sort() });
  };

  const handleRemoveDigestTime = (slot: string) => {
    const cur = draftConfig.digest_times ?? [];
    setDraftConfig({ ...draftConfig, digest_times: cur.filter((x) => x !== slot) });
  };

  const handleSaveConfig = async () => {
    setSavingConfig(true);
    setErrorMsg("");
    try {
      const saved = await api.updateTodoConfig({
        enabled: draftConfig.enabled ?? true,
        workdays_only: draftConfig.workdays_only ?? true,
        digest_times: draftConfig.digest_times ?? [],
        timezone: draftConfig.timezone || "Asia/Shanghai",
        quiet_start: draftConfig.quiet_start || "",
        quiet_end: draftConfig.quiet_end || "",
      });
      setConfig(saved);
      setDraftConfig(saved);
      flashNotice("飞书提醒计划已保存");
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "保存提醒配置失败");
    } finally {
      setSavingConfig(false);
    }
  };

  const handleSendDigestNow = async () => {
    setSendingDigest(true);
    setErrorMsg("");
    try {
      const res = await api.sendTodoDigestNow();
      flashNotice(`📨 已向飞书私聊推送待办汇总卡片（共 ${res.count} 条未完成）`);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "推送失败");
    } finally {
      setSendingDigest(false);
    }
  };

  const scheduleSummaryText = useMemo(() => {
    if (config.enabled === false) return "提醒已暂停";
    const slots = config.digest_times ?? [];
    if (slots.length === 0) return "仅单条准点提醒";
    const freq = config.workdays_only !== false ? "工作日" : "每天";
    return `${freq} ${slots.join(" · ")}`;
  }, [config]);

  const renderCard = (item: TodoItem) => {
    const isBusy = busyId === item.id;
    const isDone = item.status === "done";
    const timeISO = item.remind_at || item.due_at;
    const isOverdue = !isDone && Boolean(timeISO) && Date.parse(timeISO!) < Date.now();

    return (
      <article
        key={item.id}
        className={`ax-todo-card ${isDone ? "is-done" : ""} ${
          item.priority === "high" ? "is-high" : ""
        }`}
        draggable
        onDragStart={() => onDragStart(item.id)}
        onDragEnd={() => {
          setDragTodoId(null);
          setDragOverCol(null);
        }}
      >
        <div className="ax-todo-card-top">
          <button
            type="button"
            className={`ax-todo-check ${isDone ? "is-checked" : ""}`}
            disabled={isBusy}
            title={isDone ? "重新打开" : "标记已完成"}
            aria-label={isDone ? "重新打开" : "标记已完成"}
            onClick={() => void handleMoveStatus(item, isDone ? "todo" : "done")}
          >
            {isDone ? <CheckCircle2 size={16} /> : <Circle size={16} />}
          </button>

          <button
            type="button"
            className="ax-todo-title-btn"
            onClick={() => openEditModal(item)}
            title="点击查看详情或编辑"
          >
            {item.title}
          </button>

          <button
            type="button"
            className={`ax-todo-star ${item.priority === "high" ? "is-on" : ""}`}
            disabled={isBusy}
            title={item.priority === "high" ? "取消重要标记" : "标记为重要"}
            onClick={() => void handleTogglePriority(item)}
          >
            <Star size={14} fill={item.priority === "high" ? "currentColor" : "none"} />
          </button>
        </div>

        {item.notes && <p className="ax-todo-notes">{item.notes}</p>}

        <div className="ax-todo-meta">
          {item.project_name && (
            <span className="ax-todo-chip is-project">
              <Folder size={11} />
              <span>{item.project_name}</span>
            </span>
          )}
          {timeISO && (
            <span className={`ax-todo-chip ${isOverdue ? "is-overdue" : "is-time"}`}>
              <Clock size={11} />
              <span>
                {isOverdue ? "逾期 · " : ""}
                {formatLocalDateTime(timeISO)}
              </span>
            </span>
          )}
          {item.source_label && (
            <span className="ax-todo-chip is-source">{item.source_label}</span>
          )}
          {item.linked_session_id && (
            <button
              type="button"
              className="ax-todo-chip is-link"
              onClick={() => onOpenSession(item.linked_session_id!)}
              title="跳转到关联的 AI 会话"
            >
              <MessageSquare size={11} />
              <span>关联会话</span>
            </button>
          )}
        </div>

        <div className="ax-todo-actions">
          {item.status === "todo" && (
            <button
              type="button"
              className="ax-todo-act-btn"
              disabled={isBusy}
              onClick={() => void handleMoveStatus(item, "doing")}
              title="移入「进行中」"
            >
              <Play size={11} />
              <span>开始</span>
            </button>
          )}
          {item.status === "doing" && (
            <button
              type="button"
              className="ax-todo-act-btn is-primary"
              disabled={isBusy}
              onClick={() => void handleMoveStatus(item, "done")}
            >
              <Check size={11} />
              <span>完成</span>
            </button>
          )}
          {!isDone && (
            <>
              <button
                type="button"
                className="ax-todo-act-btn"
                disabled={isBusy}
                onClick={() => void handleSnooze(item, "1h")}
                title="1 小时后飞书机器人提醒我"
              >
                <Bell size={11} />
                <span>+1h</span>
              </button>
              <button
                type="button"
                className="ax-todo-act-btn"
                disabled={isBusy}
                onClick={() => void handleSnooze(item, "tomorrow_10")}
                title="明天 10:00 飞书机器人提醒我"
              >
                <Calendar size={11} />
                <span>明早10点</span>
              </button>
            </>
          )}

          <div style={{ flex: 1 }} />

          {!isDone && !item.linked_session_id && (
            <button
              type="button"
              className="ax-todo-act-btn"
              disabled={isBusy}
              onClick={() => void handleStartSession(item)}
              title="按需开启一条带待办上下文的 AI 对话（默认绝不自动执行）"
            >
              <MessageSquare size={11} />
              <span>交给 AI</span>
            </button>
          )}
          <button
            type="button"
            className="ax-todo-icon-act"
            onClick={() => openEditModal(item)}
            title="编辑"
            aria-label="编辑待办"
          >
            <Edit3 size={12} />
          </button>
          <button
            type="button"
            className="ax-todo-icon-act is-danger"
            disabled={isBusy}
            onClick={() => void handleDelete(item)}
            title="删除"
            aria-label="删除待办"
          >
            <Trash2 size={12} />
          </button>
        </div>
      </article>
    );
  };

  return (
    <div className="ax-page ax-todos-page">
      {/* Header */}
      <header className="ax-todos-header">
        <div className="ax-todos-title-group">
          <div className="ax-todos-heading">
            <h1>我的待办</h1>
            <span className="ax-todos-stat-pill">待办 {openCount}</span>
            {overdueCount > 0 && (
              <span className="ax-todos-stat-pill is-warn">逾期 {overdueCount}</span>
            )}
            <span className="ax-todos-stat-pill is-muted">已完成 {grouped.done.length}</span>
          </div>
          <p className="ax-todos-sub">
            个人轻量看板 · 在飞书任意群发送 <code>/axon 待办 ...</code> 或私聊发送 <code>待办：...</code> 即可由 LLM 提炼直入清单
          </p>
        </div>

        <div className="ax-todos-header-actions">
          <div style={{ minWidth: 150 }}>
            <SelectMenu
              value={projectFilter}
              variant="compact"
              ariaLabel="按项目筛选待办"
              menuTitle="按项目筛选"
              options={projectOptions}
              onChange={setProjectFilter}
            />
          </div>

          <input
            type="text"
            className="ax-input ax-todos-search"
            placeholder="搜索待办…"
            value={searchQuery}
            onChange={(e) => setSearchQuery(e.target.value)}
          />

          <div className="ax-todos-seg" role="group" aria-label="切换视图">
            <button
              type="button"
              className={`ax-todos-seg-btn ${viewMode === "board" ? "is-active" : ""}`}
              onClick={() => setViewMode("board")}
              title="三列看板视图"
            >
              <Columns3 size={14} />
              <span>看板</span>
            </button>
            <button
              type="button"
              className={`ax-todos-seg-btn ${viewMode === "list" ? "is-active" : ""}`}
              onClick={() => setViewMode("list")}
              title="聚焦清单视图"
            >
              <LayoutList size={14} />
              <span>清单</span>
            </button>
          </div>

          <button
            type="button"
            className={`ax-btn ax-btn-sm ${settingsOpen ? "ax-btn-primary" : ""}`}
            onClick={() => {
              setDraftConfig(config);
              setSettingsOpen((v) => !v);
            }}
            title="配置飞书机器人主动提醒时间点"
          >
            {config.enabled === false ? <BellOff size={14} /> : <Bell size={14} />}
            <span>{scheduleSummaryText}</span>
          </button>

          <button
            type="button"
            className="ax-icon-btn"
            onClick={() => void loadAll(true)}
            title="刷新待办"
            aria-label="刷新待办"
          >
            <RefreshCw size={15} className={refreshing ? "spin" : ""} />
          </button>
        </div>
      </header>

      {/* Collapsible Reminder Schedule Settings */}
      {settingsOpen && (
        <section className="ax-todos-settings-card" aria-label="飞书待办提醒设置">
          <div className="ax-todos-settings-head">
            <div>
              <strong>飞书机器人待办提醒计划</strong>
              <p>零 Token 纯定时卡片推送 · 支持自定义每日汇总时间点及单条待办准点提醒</p>
            </div>
            <button
              type="button"
              className="ax-icon-btn"
              onClick={() => setSettingsOpen(false)}
              aria-label="收起提醒设置"
            >
              <X size={15} />
            </button>
          </div>

          <div className="ax-todos-settings-grid">
            <label className="ax-todos-toggle-row">
              <input
                type="checkbox"
                checked={draftConfig.enabled !== false}
                onChange={(e) => setDraftConfig({ ...draftConfig, enabled: e.target.checked })}
              />
              <span>开启飞书待办提醒（单条准点 + 定时汇总）</span>
            </label>

            <label className="ax-todos-toggle-row">
              <input
                type="checkbox"
                checked={draftConfig.workdays_only !== false}
                onChange={(e) =>
                  setDraftConfig({ ...draftConfig, workdays_only: e.target.checked })
                }
              />
              <span>汇总提醒仅限工作日（周一至周五）</span>
            </label>

            <div className="ax-todos-slots-box">
              <span className="ax-todos-field-label">每日定时汇总时间点（{draftConfig.timezone || "Asia/Shanghai"}）</span>
              <div className="ax-todos-slot-chips">
                {(draftConfig.digest_times ?? []).map((slot) => (
                  <span key={slot} className="ax-todos-slot-chip">
                    <Clock size={12} />
                    <span>{slot}</span>
                    <button
                      type="button"
                      onClick={() => handleRemoveDigestTime(slot)}
                      aria-label={`移除 ${slot}`}
                    >
                      <X size={11} />
                    </button>
                  </span>
                ))}
                {(draftConfig.digest_times ?? []).length === 0 && (
                  <span className="ax-todos-slot-empty">未设定时汇总（仅单条提醒生效）</span>
                )}
              </div>
              <div className="ax-todos-slot-add">
                <input
                  type="time"
                  className="ax-input"
                  style={{ width: 118 }}
                  value={newTimeInput}
                  onChange={(e) => setNewTimeInput(e.target.value)}
                />
                <button type="button" className="ax-btn ax-btn-sm" onClick={handleAddDigestTime}>
                  <Plus size={13} />
                  <span>添加时间点</span>
                </button>
                <button
                  type="button"
                  className="ax-btn ax-btn-sm"
                  onClick={() =>
                    setDraftConfig({
                      ...draftConfig,
                      digest_times: ["10:00", "14:00", "19:00"],
                      workdays_only: true,
                    })
                  }
                >
                  恢复默认 (10/14/19点)
                </button>
              </div>
            </div>

            <div className="ax-todos-quiet-box">
              <span className="ax-todos-field-label">单条提醒静默免打扰时段（可选）</span>
              <div className="ax-todos-slot-add">
                <input
                  type="time"
                  className="ax-input"
                  style={{ width: 112 }}
                  value={draftConfig.quiet_start || ""}
                  onChange={(e) =>
                    setDraftConfig({ ...draftConfig, quiet_start: e.target.value })
                  }
                />
                <span style={{ color: "var(--muted)", fontSize: 12 }}>至</span>
                <input
                  type="time"
                  className="ax-input"
                  style={{ width: 112 }}
                  value={draftConfig.quiet_end || ""}
                  onChange={(e) =>
                    setDraftConfig({ ...draftConfig, quiet_end: e.target.value })
                  }
                />
                {(draftConfig.quiet_start || draftConfig.quiet_end) && (
                  <button
                    type="button"
                    className="ax-btn ax-btn-sm"
                    onClick={() =>
                      setDraftConfig({ ...draftConfig, quiet_start: "", quiet_end: "" })
                    }
                  >
                    清除
                  </button>
                )}
              </div>
            </div>
          </div>

          <div className="ax-todos-settings-foot">
            <button
              type="button"
              className="ax-btn ax-btn-sm"
              disabled={sendingDigest}
              onClick={() => void handleSendDigestNow()}
            >
              {sendingDigest ? <Loader2 size={13} className="spin" /> : <Send size={13} />}
              <span>立即推一次汇总到飞书</span>
            </button>
            <div style={{ flex: 1 }} />
            <button
              type="button"
              className="ax-btn ax-btn-primary ax-btn-sm"
              disabled={savingConfig}
              onClick={() => void handleSaveConfig()}
            >
              {savingConfig ? <Loader2 size={13} className="spin" /> : <Check size={13} />}
              <span>保存提醒配置</span>
            </button>
          </div>
        </section>
      )}

      {/* Quick Capture Bar */}
      <form className="ax-todos-composer" onSubmit={(e) => void handleQuickCreate(e)}>
        <div className="ax-todos-composer-main">
          <Plus size={16} style={{ color: "var(--muted)", flexShrink: 0 }} />
          <input
            type="text"
            className="ax-todos-composer-input"
            placeholder="快速记一条待办… 例如：明天10点跟运维确认数据基建队列扩容（回车即建）"
            value={quickText}
            onChange={(e) => setQuickText(e.target.value)}
            disabled={creating}
          />
          <button
            type="submit"
            className="ax-btn ax-btn-primary ax-btn-sm"
            disabled={creating || !quickText.trim()}
          >
            {creating ? <Loader2 size={14} className="spin" /> : <Plus size={14} />}
            <span>{creating ? "解析中…" : "加入待办"}</span>
          </button>
        </div>

        <div className="ax-todos-composer-opts">
          <button
            type="button"
            className={`ax-todos-opt-pill ${smartParse ? "is-on" : ""}`}
            onClick={() => setSmartParse((v) => !v)}
            title="开启后由辅助模型自动识别时间、项目归属和重要度；关闭则毫秒直写"
          >
            <Sparkles size={12} />
            <span>{smartParse ? "AI 自动解析时间与项目" : "纯文本直写"}</span>
          </button>

          <button
            type="button"
            className={`ax-todos-opt-pill ${quickPriority === "high" ? "is-star" : ""}`}
            onClick={() =>
              setQuickPriority((p) => (p === "high" ? "normal" : "high"))
            }
          >
            <Star size={12} fill={quickPriority === "high" ? "currentColor" : "none"} />
            <span>重要</span>
          </button>

          <div style={{ minWidth: 136 }}>
            <SelectMenu
              value={quickProjectId}
              variant="compact"
              ariaLabel="选择待办所属项目"
              menuTitle="所属项目（可选）"
              options={assignProjectOptions}
              onChange={setQuickProjectId}
            />
          </div>

          <div className="ax-todos-preset-group">
            {[
              { k: "", label: "不定时" },
              { k: "1h", label: "1小时后" },
              { k: "today_18", label: "今日18:00" },
              { k: "tomorrow_10", label: "明早10:00" },
            ].map((p) => (
              <button
                key={p.k || "none"}
                type="button"
                className={`ax-todos-opt-pill ${quickReminderPreset === p.k ? "is-on" : ""}`}
                onClick={() => setQuickReminderPreset(p.k)}
              >
                {p.k && <Clock size={11} />}
                <span>{p.label}</span>
              </button>
            ))}
          </div>
        </div>
      </form>

      {/* Banners */}
      {notice && <div className="ax-todos-banner is-ok">{notice}</div>}
      {errorMsg && <div className="ax-todos-banner is-err">{errorMsg}</div>}

      {/* Main Content */}
      <div className="ax-todos-body">
        {loading ? (
          <div className="ax-todos-empty">
            <Loader2 size={18} className="spin" />
            <span>正在加载待办清单…</span>
          </div>
        ) : viewMode === "board" ? (
          <div className="ax-todos-board">
            {STATUS_COLUMNS.map((col) => {
              const colItems = grouped[col.key];
              const visibleItems =
                col.key === "done" && !showAllDone ? colItems.slice(0, 8) : colItems;
              return (
                <section
                  key={col.key}
                  className={`ax-todos-col ${dragOverCol === col.key ? "is-dragover" : ""}`}
                  onDragOver={(e) => onDragOverCol(e, col.key)}
                  onDragLeave={() => {
                    if (dragOverCol === col.key) setDragOverCol(null);
                  }}
                  onDrop={(e) => onDropCol(e, col.key)}
                >
                  <div className="ax-todos-col-head">
                    <span className={`ax-todos-col-dot is-${col.key}`} />
                    <h2>{col.label}</h2>
                    <span className="ax-todos-col-count">{colItems.length}</span>
                  </div>

                  <div className="ax-todos-col-list">
                    {visibleItems.length === 0 ? (
                      <div className="ax-todos-col-empty">{col.emptyHint}</div>
                    ) : (
                      visibleItems.map(renderCard)
                    )}
                    {col.key === "done" && colItems.length > 8 && (
                      <button
                        type="button"
                        className="ax-btn ax-btn-sm"
                        style={{ width: "100%" }}
                        onClick={() => setShowAllDone((v) => !v)}
                      >
                        {showAllDone
                          ? "收起已完成"
                          : `展开全部已完成（还有 ${colItems.length - 8} 条）`}
                      </button>
                    )}
                  </div>
                </section>
              );
            })}
          </div>
        ) : (
          <div className="ax-todos-list-view">
            {STATUS_COLUMNS.map((col) => {
              const colItems = grouped[col.key];
              if (colItems.length === 0) return null;
              const visibleItems =
                col.key === "done" && !showAllDone ? colItems.slice(0, 8) : colItems;
              return (
                <section key={col.key} className="ax-todos-list-group">
                  <div className="ax-todos-col-head">
                    <span className={`ax-todos-col-dot is-${col.key}`} />
                    <h2>{col.label}</h2>
                    <span className="ax-todos-col-count">{colItems.length}</span>
                  </div>
                  <div className="ax-todos-col-list">{visibleItems.map(renderCard)}</div>
                </section>
              );
            })}
            {filteredItems.length === 0 && (
              <div className="ax-todos-empty">
                <CheckCircle2 size={20} />
                <span>当前筛选下暂无待办事项</span>
              </div>
            )}
          </div>
        )}
      </div>

      {/* Edit Modal */}
      {editingItem && (
        <div
          className="ax-modal-backdrop"
          onClick={() => setEditingItem(null)}
          role="dialog"
          aria-modal="true"
          aria-label="编辑待办"
        >
          <form
            className="ax-card ax-todos-edit-modal"
            onClick={(e) => e.stopPropagation()}
            onSubmit={(e) => void handleSaveEdit(e)}
          >
            <div className="ax-todos-settings-head">
              <strong>编辑待办</strong>
              <button
                type="button"
                className="ax-icon-btn"
                onClick={() => setEditingItem(null)}
                aria-label="关闭"
              >
                <X size={15} />
              </button>
            </div>

            <label className="ax-todos-form-field">
              <span>标题</span>
              <input
                type="text"
                className="ax-input"
                value={editTitle}
                onChange={(e) => setEditTitle(e.target.value)}
                required
              />
            </label>

            <label className="ax-todos-form-field">
              <span>备注 / 上下文摘录</span>
              <textarea
                className="ax-input"
                rows={4}
                value={editNotes}
                onChange={(e) => setEditNotes(e.target.value)}
                placeholder="补充联系人、背景、链接或关键结论…"
              />
            </label>

            <div className="ax-todos-form-row">
              <label className="ax-todos-form-field" style={{ flex: 1 }}>
                <span>状态</span>
                <select
                  className="ax-input"
                  value={editStatus}
                  onChange={(e) => setEditStatus(e.target.value as TodoStatus)}
                >
                  <option value="todo">待处理</option>
                  <option value="doing">进行中</option>
                  <option value="done">已完成</option>
                </select>
              </label>

              <label className="ax-todos-form-field" style={{ flex: 1 }}>
                <span>重要度</span>
                <select
                  className="ax-input"
                  value={editPriority}
                  onChange={(e) => setEditPriority(e.target.value as TodoPriority)}
                >
                  <option value="normal">普通</option>
                  <option value="high">⭐ 重要</option>
                </select>
              </label>
            </div>

            <div className="ax-todos-form-field">
              <span>所属项目</span>
              <SelectMenu
                value={editProjectId}
                fullWidth
                ariaLabel="选择所属项目"
                menuTitle="所属项目"
                options={assignProjectOptions}
                onChange={setEditProjectId}
              />
            </div>

            <div className="ax-todos-form-row">
              <label className="ax-todos-form-field" style={{ flex: 1 }}>
                <span>飞书提醒时间</span>
                <input
                  type="datetime-local"
                  className="ax-input"
                  value={editRemindLocal}
                  onChange={(e) => setEditRemindLocal(e.target.value)}
                />
              </label>
              <label className="ax-todos-form-field" style={{ flex: 1 }}>
                <span>截止时间（可选）</span>
                <input
                  type="datetime-local"
                  className="ax-input"
                  value={editDueLocal}
                  onChange={(e) => setEditDueLocal(e.target.value)}
                />
              </label>
            </div>

            <div className="ax-todos-settings-foot">
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                onClick={() => setEditingItem(null)}
              >
                取消
              </button>
              <button
                type="submit"
                className="ax-btn ax-btn-primary ax-btn-sm"
                disabled={savingEdit || !editTitle.trim()}
              >
                {savingEdit ? <Loader2 size={13} className="spin" /> : <Check size={13} />}
                <span>保存</span>
              </button>
            </div>
          </form>
        </div>
      )}
    </div>
  );
}
