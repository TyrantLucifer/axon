import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useLocation } from "wouter";
import { useVirtualizer } from "@tanstack/react-virtual";
import {
  Archive,
  ArchiveRestore,
  BookOpen,
  CalendarClock,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Cloud,
  ExternalLink,
  Folder,
  History,
  Laptop,
  Loader2,
  Moon,
  Pencil,
  Pin,
  Plus,
  RefreshCw,
  Save,
  Search,
  Settings2,
  Sparkles,
  Trash2,
  Upload,
  X,
} from "lucide-react";
import { api, apiFetch } from "../../api/client";
import { DreamPanel } from "../../components/DreamPanel";
import { LocalImportModal } from "../../components/LocalImportModal";
import { MarkdownBody } from "../../components/MarkdownBody";
import { SchedulesPanel } from "../../components/SchedulesPanel";
import { SelectMenu } from "../../components/SelectMenu";
import { ComplianceBadge } from "../../design/ComplianceBadge";
import { DeviceBadge } from "../../design/DeviceBadge";
import { useUIStore, type MemoryTab } from "../../stores/uiStore";
import type {
  ExternalSession,
  ExternalSessionSource,
  IngestPipelineStatus,
  MemoryConsolidationResult,
  MemoryNote,
  MemoryStats,
  NodeInfo,
  Project,
  Session,
  WorkerInfo,
} from "../../types";

interface MemoryViewProps {
  onOpenSession: (sessionId: string) => void;
}

type MemoryScope = "corp" | "general";
type MemoryScopeFilter = "all" | MemoryScope;
type MemoryVaultView = "semantic" | "system" | "archived";

const SEMANTIC_KIND_OPTIONS = [
  { value: "rule", label: "rule · 规范红线" },
  { value: "pitfall", label: "pitfall · 排障避坑" },
  { value: "preference", label: "preference · 个人偏好" },
  { value: "decision", label: "decision · 架构决策" },
  { value: "note", label: "note · 通用笔记" },
] as const;

interface ParsedMemoryNote {
  raw: MemoryNote;
  scope: MemoryScope;
  kind: string;
  pinned: boolean;
  expiresAt: string;
  status: string;
  archiveReason: string;
  supersededBy: string;
  sourceSession: string;
  body: string;
}

interface ExternalSessionListResponse {
  sessions?: ExternalSession[];
  sources?: ExternalSessionSource[];
  source_hosts?: ExternalSessionSource[];
  total?: number;
}

const ADAPTER_CHIPS = ["all", "claude", "codex", "gemini", "agy", "deepseek", "pi"] as const;
const HISTORY_PAGE_SIZE = 100;

function formatShortTime(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const now = new Date();
  const diffMs = now.getTime() - d.getTime();
  if (diffMs >= 0 && diffMs < 60_000) return "刚刚";
  if (diffMs >= 0 && diffMs < 3_600_000) return `${Math.floor(diffMs / 60_000)} 分钟前`;
  const pad = (n: number) => String(n).padStart(2, "0");
  if (
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate()
  ) {
    return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function normalizeScope(val?: string): MemoryScope {
  return (val || "").trim().toLowerCase() === "corp" ? "corp" : "general";
}

function parseMemoryNote(note: MemoryNote): ParsedMemoryNote {
  const noteWithZone = note as MemoryNote & { zone?: string; scope?: string };
  let scope: MemoryScope = normalizeScope(noteWithZone.scope || noteWithZone.zone);
  let kind = (note.kind || "note").toLowerCase();
  let pinned = Boolean(note.pinned);
  let expiresAt = note.expires_at || "";
  let sourceSession = note.source_session || "";
  let body = note.body !== undefined ? note.body : note.content || "";

  if (note.body === undefined) {
    const cleaned = (note.content || "").replace(/^\uFEFF/, "").replace(/\r\n/g, "\n");
    const lines = cleaned.split("\n");
    if (lines.length >= 3 && lines[0].trim() === "---") {
      let endIdx = -1;
      for (let i = 1; i < lines.length; i++) {
        if (lines[i].trim() === "---") {
          endIdx = i;
          break;
        }
      }
      if (endIdx > 0) {
        for (const rawLine of lines.slice(1, endIdx)) {
          const line = rawLine.trim();
          if (!line || line.startsWith("#")) continue;
          const colon = line.indexOf(":");
          if (colon <= 0) continue;
          const key = line.slice(0, colon).trim().toLowerCase();
          const val = line
            .slice(colon + 1)
            .trim()
            .replace(/^["']|["']$/g, "");
          if (key === "scope" || key === "zone") {
            scope = normalizeScope(val);
          } else if (key === "kind" && val) {
            kind = val.toLowerCase();
          } else if (key === "pinned") {
            pinned = val.toLowerCase() === "true" || val === "1";
          } else if (key === "expires_at" && val) {
            expiresAt = val;
          } else if (key === "source_session" && val) {
            sourceSession = val;
          }
        }
        body = lines.slice(endIdx + 1).join("\n").replace(/^\n+/, "");
      }
    }
  }

  return {
    raw: note,
    scope,
    kind,
    pinned,
    expiresAt,
    status: note.status || "active",
    archiveReason: note.archive_reason || "",
    supersededBy: note.superseded_by || "",
    sourceSession,
    body,
  };
}

export function MemoryView({ onOpenSession }: MemoryViewProps) {
  const [, setLocation] = useLocation();
  const memoryTab = useUIStore((s) => s.memoryTab);
  const setMemoryTab = useUIStore((s) => s.setMemoryTab);
  const setSettingsSection = useUIStore((s) => s.setSettingsSection);

  // Shared metadata (used by History LocalImportModal / Batch Adopt & SchedulesPanel)
  const [projects, setProjects] = useState<Project[]>([]);
  const [workers, setWorkers] = useState<WorkerInfo[]>([]);
  const [nodes, setNodes] = useState<NodeInfo[]>([]);
  const [pipelineStatus, setPipelineStatus] = useState<IngestPipelineStatus | null>(null);
  const [syncingCloud, setSyncingCloud] = useState(false);
  const [syncingNodeId, setSyncingNodeId] = useState("");

  // ---------------- Tab 1: OneMemory Vault ----------------
  const [memoryNotes, setMemoryNotes] = useState<MemoryNote[]>([]);
  const [memoryStats, setMemoryStats] = useState<MemoryStats | null>(null);
  const [memoryLoading, setMemoryLoading] = useState(true);
  const [memoryQuery, setMemoryQuery] = useState("");
  const [vaultView, setVaultView] = useState<MemoryVaultView>("semantic");
  const [scopeFilter, setScopeFilter] = useState<MemoryScopeFilter>("all");
  const [expandedTopics, setExpandedTopics] = useState<Record<string, boolean>>({});
  const [showDreamSection, setShowDreamSection] = useState(true);
  const [consolidating, setConsolidating] = useState(false);
  const [busyTopic, setBusyTopic] = useState<string | null>(null);

  // Create memory modal
  const [createOpen, setCreateOpen] = useState(false);
  const [newTopic, setNewTopic] = useState("");
  const [newScope, setNewScope] = useState<MemoryScope>("general");
  const [newKind, setNewKind] = useState("rule");
  const [newPinned, setNewPinned] = useState(false);
  const [newExpiresAt, setNewExpiresAt] = useState("");
  const [newContent, setNewContent] = useState("");
  const [savingNew, setSavingNew] = useState(false);

  // Inline edit memory state
  const [editingTopic, setEditingTopic] = useState<string | null>(null);
  const [editScope, setEditScope] = useState<MemoryScope>("general");
  const [editKind, setEditKind] = useState("note");
  const [editPinned, setEditPinned] = useState(false);
  const [editExpiresAt, setEditExpiresAt] = useState("");
  const [editSourceSession, setEditSourceSession] = useState("");
  const [editBody, setEditBody] = useState("");
  const [savingEdit, setSavingEdit] = useState(false);

  const [vaultNotice, setVaultNotice] = useState("");
  const [vaultError, setVaultError] = useState("");

  // ---------------- Tab 2: Cross-Device External History ----------------
  const [externalSessions, setExternalSessions] = useState<ExternalSession[]>([]);
  const [externalSources, setExternalSources] = useState<ExternalSessionSource[]>([]);
  const [externalTotal, setExternalTotal] = useState(0);
  const [historyLoading, setHistoryLoading] = useState(false);
  const [historyQuery, setHistoryQuery] = useState("");
  const [historyAdapter, setHistoryAdapter] = useState("all");
  const [historySourceHost, setHistorySourceHost] = useState("all");
  const [indexingHistory, setIndexingHistory] = useState(false);
  const [showLocalImport, setShowLocalImport] = useState(false);

  // Adoption & Multi-select batch adopt
  const [adoptingKey, setAdoptingKey] = useState("");
  const [selectedKeys, setSelectedKeys] = useState<string[]>([]);
  const [lastClickIdx, setLastClickIdx] = useState<number | null>(null);
  const [batchProjectID, setBatchProjectID] = useState("");
  const [batchAdopting, setBatchAdopting] = useState(false);
  const [historyNotice, setHistoryNotice] = useState("");
  const [historyError, setHistoryError] = useState("");
  const [lastBatchFirstSessionID, setLastBatchFirstSessionID] = useState("");

  const historyScrollRef = useRef<HTMLDivElement | null>(null);
  const historyLoadedOnceRef = useRef(false);

  // Fetch projects, workers & nodes once for Tab 2 & Tab 3
  const loadSharedMeta = useCallback(async () => {
    try {
      const [projRes, workRes, nodeRes] = await Promise.all([
        apiFetch<{ projects?: Project[] }>("/api/v1/projects").catch(() => ({ projects: [] })),
        apiFetch<{ workers?: WorkerInfo[] }>("/api/v1/workers").catch(() => ({ workers: [] })),
        apiFetch<{ nodes?: NodeInfo[] }>("/api/v1/nodes").catch(() => ({ nodes: [] })),
      ]);
      setProjects(projRes.projects ?? []);
      setWorkers(workRes.workers ?? []);
      setNodes(nodeRes.nodes ?? []);
    } catch {
      // ignore transient errors
    }
  }, []);

  useEffect(() => {
    void loadSharedMeta();
  }, [loadSharedMeta]);

  // ---------------- Vault API ----------------
  const fetchMemory = useCallback(async (q: string, view: MemoryVaultView = vaultView) => {
    setMemoryLoading(true);
    setVaultError("");
    try {
      const params = new URLSearchParams({ view });
      if (q.trim()) params.set("q", q.trim());
      const data = await apiFetch<{ notes?: MemoryNote[]; stats?: MemoryStats }>(
        `/api/v1/memory?${params.toString()}`
      );
      setMemoryNotes(data.notes ?? []);
      if (data.stats) setMemoryStats(data.stats);
    } catch (err) {
      setVaultError(err instanceof Error ? err.message : "加载记忆库失败");
    } finally {
      setMemoryLoading(false);
    }
  }, [vaultView]);

  useEffect(() => {
    if (memoryTab !== "vault") return;
    const tid = window.setTimeout(() => {
      void fetchMemory(memoryQuery, vaultView);
    }, 180);
    return () => window.clearTimeout(tid);
  }, [memoryTab, memoryQuery, vaultView, fetchMemory]);

  const parsedNotes = useMemo(() => memoryNotes.map(parseMemoryNote), [memoryNotes]);

  const scopeCounts = useMemo(() => {
    let corp = 0;
    let general = 0;
    for (const n of parsedNotes) {
      if (n.scope === "corp") corp++;
      else general++;
    }
    return { all: parsedNotes.length, corp, general };
  }, [parsedNotes]);

  const filteredNotes = useMemo(() => {
    if (scopeFilter === "all") return parsedNotes;
    return parsedNotes.filter((n) => n.scope === scopeFilter);
  }, [parsedNotes, scopeFilter]);

  const handleCreateMemory = async () => {
    if (!newTopic.trim() || !newContent.trim() || savingNew) return;
    setSavingNew(true);
    setVaultError("");
    try {
      await apiFetch("/api/v1/memory", {
        method: "POST",
        body: JSON.stringify({
          topic: newTopic.trim(),
          scope: newScope,
          kind: newKind,
          pinned: newPinned,
          expires_at: newExpiresAt.trim(),
          content: newContent.trim(),
        }),
      });
      setVaultNotice(`已保存记忆「${newTopic.trim()}」`);
      setNewTopic("");
      setNewContent("");
      setNewScope("general");
      setNewKind("rule");
      setNewPinned(false);
      setNewExpiresAt("");
      setCreateOpen(false);
      await fetchMemory(memoryQuery, vaultView);
    } catch (err) {
      setVaultError(err instanceof Error ? err.message : "保存记忆失败");
    } finally {
      setSavingNew(false);
    }
  };

  const beginEditNote = (item: ParsedMemoryNote) => {
    setEditingTopic(item.raw.topic);
    setEditScope(item.scope);
    setEditKind(item.kind);
    setEditPinned(item.pinned);
    setEditExpiresAt(item.expiresAt);
    setEditSourceSession(item.sourceSession);
    setEditBody(item.body);
    setExpandedTopics((prev) => ({ ...prev, [item.raw.topic]: true }));
  };

  const handleSaveEdit = async () => {
    if (!editingTopic || !editBody.trim() || savingEdit) return;
    setSavingEdit(true);
    setVaultError("");
    try {
      await apiFetch("/api/v1/memory", {
        method: "POST",
        body: JSON.stringify({
          topic: editingTopic,
          scope: editScope,
          kind: editKind,
          pinned: editPinned,
          expires_at: editExpiresAt.trim(),
          clear_expiry: !editExpiresAt.trim(),
          source_session: editSourceSession,
          content: editBody.trim(),
        }),
      });
      setVaultNotice(`已更新记忆「${editingTopic}」`);
      setEditingTopic(null);
      await fetchMemory(memoryQuery, vaultView);
    } catch (err) {
      setVaultError(err instanceof Error ? err.message : "更新记忆失败");
    } finally {
      setSavingEdit(false);
    }
  };

  const handleTogglePin = async (item: ParsedMemoryNote) => {
    const topic = item.raw.topic;
    setBusyTopic(topic);
    setVaultError("");
    try {
      const nextPinned = !item.pinned;
      await apiFetch("/api/v1/memory", {
        method: "POST",
        body: JSON.stringify({
          topic,
          scope: item.scope,
          kind: item.kind,
          pinned: nextPinned,
          expires_at: item.expiresAt,
          source_session: item.sourceSession,
          content: item.body,
        }),
      });
      setVaultNotice(nextPinned ? `已置顶保护「${topic}」（自动整理不会覆盖或归档）` : `已取消置顶「${topic}」`);
      await fetchMemory(memoryQuery, vaultView);
    } catch (err) {
      setVaultError(err instanceof Error ? err.message : "更新置顶状态失败");
    } finally {
      setBusyTopic(null);
    }
  };

  const handleArchiveMemory = async (topic: string) => {
    setBusyTopic(topic);
    setVaultError("");
    try {
      await apiFetch("/api/v1/memory/archive", {
        method: "POST",
        body: JSON.stringify({ topic, reason: "手动归档" }),
      });
      setVaultNotice(`已归档「${topic}」（可在「已归档」视图随时恢复）`);
      await fetchMemory(memoryQuery, vaultView);
    } catch (err) {
      setVaultError(err instanceof Error ? err.message : "归档失败");
    } finally {
      setBusyTopic(null);
    }
  };

  const handleRestoreMemory = async (topic: string) => {
    setBusyTopic(topic);
    setVaultError("");
    try {
      await apiFetch("/api/v1/memory/restore", {
        method: "POST",
        body: JSON.stringify({ topic }),
      });
      setVaultNotice(`已恢复记忆「${topic}」到活跃知识库`);
      await fetchMemory(memoryQuery, vaultView);
    } catch (err) {
      setVaultError(err instanceof Error ? err.message : "恢复失败");
    } finally {
      setBusyTopic(null);
    }
  };

  const handleDeleteMemory = async (topic: string) => {
    if (!window.confirm(`确定要永久删除记忆「${topic}」吗？此操作不可撤销。`)) return;
    setBusyTopic(topic);
    setVaultError("");
    try {
      const targetStatus = vaultView === "archived" ? "archived" : "active";
      await apiFetch(`/api/v1/memory/${encodeURIComponent(topic)}?status=${targetStatus}`, {
        method: "DELETE",
      });
      setVaultNotice(`已永久删除「${topic}」`);
      await fetchMemory(memoryQuery, vaultView);
    } catch (err) {
      setVaultError(err instanceof Error ? err.message : "删除失败");
    } finally {
      setBusyTopic(null);
    }
  };

  const handleConsolidateMemory = async () => {
    if (consolidating) return;
    setConsolidating(true);
    setVaultError("");
    try {
      const res = await apiFetch<MemoryConsolidationResult>("/api/v1/memory/consolidate", {
        method: "POST",
        body: JSON.stringify({ dry_run: false }),
      });
      if (res.status === "skipped") {
        setVaultNotice(res.summary || "当前记忆已足够精简，无需合并");
      } else {
        setVaultNotice(
          `语义整理完成：扫描 ${res.scanned_count} 条 · 合并 ${res.merged_count} 项 · 归档 ${res.archived_count} 项（${res.summary || "被合并旧条目已移入归档，随时可恢复"}）`
        );
      }
      await fetchMemory(memoryQuery, vaultView);
    } catch (err) {
      setVaultError(err instanceof Error ? err.message : "语义整理失败");
    } finally {
      setConsolidating(false);
    }
  };

  // ---------------- External History API ----------------
  const fetchExternalSessions = useCallback(
    async (opts?: {
      q?: string;
      adapter?: string;
      sourceHost?: string;
      limit?: number;
      offset?: number;
      append?: boolean;
    }) => {
      setHistoryLoading(true);
      setHistoryError("");
      try {
        const q = opts?.q !== undefined ? opts.q : historyQuery;
        const adapter = opts?.adapter !== undefined ? opts.adapter : historyAdapter;
        const sourceHost = opts?.sourceHost !== undefined ? opts.sourceHost : historySourceHost;
        const limit = opts?.limit !== undefined ? opts.limit : HISTORY_PAGE_SIZE;
        const offset = opts?.offset ?? 0;

        const qs = new URLSearchParams({ limit: String(limit) });
        if (offset > 0) qs.set("offset", String(offset));
        if (q.trim()) qs.set("q", q.trim());
        if (adapter && adapter !== "all") qs.set("adapter", adapter);
        if (sourceHost && sourceHost !== "all") qs.set("source_host", sourceHost);

        const data = await apiFetch<ExternalSessionListResponse>(
          `/api/v1/external-sessions?${qs.toString()}`
        );
        const incoming = data.sessions ?? [];
        const srcList = data.sources ?? data.source_hosts;

        setExternalSessions((prev) => {
          if (!opts?.append) return incoming;
          const seen = new Set(prev.map((x) => `${x.adapter_name}:${x.external_id}`));
          return [
            ...prev,
            ...incoming.filter((x) => !seen.has(`${x.adapter_name}:${x.external_id}`)),
          ];
        });
        if (Array.isArray(srcList)) {
          setExternalSources(srcList);
        }
        setExternalTotal(typeof data.total === "number" ? data.total : incoming.length);
        historyLoadedOnceRef.current = true;
      } catch (err) {
        setHistoryError(err instanceof Error ? err.message : "加载全设备历史会话失败");
      } finally {
        setHistoryLoading(false);
      }
    },
    [historyAdapter, historyQuery, historySourceHost]
  );

  useEffect(() => {
    if (memoryTab !== "history") return;
    const delay = historyLoadedOnceRef.current ? 220 : 0;
    const tid = window.setTimeout(() => {
      setSelectedKeys([]);
      setLastClickIdx(null);
      void fetchExternalSessions({
        q: historyQuery,
        adapter: historyAdapter,
        sourceHost: historySourceHost,
        limit: HISTORY_PAGE_SIZE,
        offset: 0,
        append: false,
      });
    }, delay);
    return () => window.clearTimeout(tid);
  }, [memoryTab, historyQuery, historyAdapter, historySourceHost, fetchExternalSessions]);

  useEffect(() => {
    if (memoryTab !== "history") return;
    let cancelled = false;
    const pollPipeline = () => {
      void api
        .getIngestPipelineStatus()
        .then((st) => {
          if (!cancelled) setPipelineStatus(st);
        })
        .catch(() => {});
    };
    pollPipeline();
    const id = window.setInterval(() => {
      if (!document.hidden) pollPipeline();
    }, 3500);
    return () => {
      cancelled = true;
      window.clearInterval(id);
    };
  }, [memoryTab]);

  const handleSyncAllCloud = async (force: boolean) => {
    if (syncingCloud) return;
    setSyncingCloud(true);
    setHistoryError("");
    setHistoryNotice("");
    try {
      const res = await api.syncCloudExternalSessions(force);
      setHistoryNotice(
        `全量扫描完成：共扫描 ${res.scanned} 条，新增自动认领 ${res.adopted} 条，更新 ${res.updated} 条，已入队 AI 自动打标 ${res.enqueued_ai} 条`
      );
      await fetchExternalSessions({ limit: HISTORY_PAGE_SIZE, offset: 0, append: false });
      const st = await api.getIngestPipelineStatus().catch(() => null);
      if (st) setPipelineStatus(st);
    } catch (err) {
      setHistoryError(err instanceof Error ? err.message : "云端全量同步失败");
    } finally {
      setSyncingCloud(false);
    }
  };

  const handleForceNodeResync = async (node: NodeInfo) => {
    if (syncingNodeId) return;
    setSyncingNodeId(node.id);
    setHistoryError("");
    setHistoryNotice("");
    try {
      await api.triggerNodeSync(node.id, true);
      setHistoryNotice(
        `已向节点「${node.name}」下发强制全量重传指令，上传后将自动认领并打标分类`
      );
    } catch (err) {
      setHistoryError(err instanceof Error ? err.message : `节点「${node.name}」强制重传失败`);
    } finally {
      setSyncingNodeId("");
    }
  };

  const handleOpenOrganizerSettings = () => {
    setSettingsSection("infra");
    setLocation("/settings");
  };

  const selectedKeySet = useMemo(() => new Set(selectedKeys), [selectedKeys]);

  const toggleRowSelect = (key: string, idx: number, shiftKey: boolean) => {
    setSelectedKeys((prev) => {
      const next = new Set(prev);
      if (shiftKey && lastClickIdx !== null && lastClickIdx !== idx) {
        const start = Math.min(lastClickIdx, idx);
        const end = Math.max(lastClickIdx, idx);
        const shouldSelect = !next.has(key);
        for (let i = start; i <= end; i++) {
          const item = externalSessions[i];
          if (!item) continue;
          const k = `${item.adapter_name}:${item.external_id}`;
          if (shouldSelect) next.add(k);
          else next.delete(k);
        }
      } else {
        if (next.has(key)) next.delete(key);
        else next.add(key);
      }
      return Array.from(next);
    });
    setLastClickIdx(idx);
  };

  const toggleSelectAllLoaded = () => {
    const allKeys = externalSessions.map((x) => `${x.adapter_name}:${x.external_id}`);
    if (allKeys.length === 0) return;
    const allSelected = allKeys.every((k) => selectedKeySet.has(k));
    setSelectedKeys(allSelected ? [] : allKeys);
  };

  const selectUnadoptedLoaded = () => {
    const keys = externalSessions
      .filter((x) => !x.already_adopted)
      .map((x) => `${x.adapter_name}:${x.external_id}`);
    setSelectedKeys(keys);
  };

  const handleAdoptSingle = async (ext: ExternalSession) => {
    const key = `${ext.adapter_name}:${ext.external_id}`;
    if (adoptingKey) return;
    setAdoptingKey(key);
    setHistoryError("");
    try {
      const adopted = await apiFetch<Session>("/api/v1/external-sessions/adopt", {
        method: "POST",
        body: JSON.stringify({
          adapter_name: ext.adapter_name,
          external_id: ext.external_id,
          source_path: ext.source_path,
        }),
      });
      setExternalSessions((prev) =>
        prev.map((it) =>
          it.adapter_name === ext.adapter_name && it.external_id === ext.external_id
            ? { ...it, already_adopted: true }
            : it
        )
      );
      onOpenSession(adopted.id);
    } catch (err) {
      setHistoryError(err instanceof Error ? err.message : "认领会话失败");
    } finally {
      setAdoptingKey("");
    }
  };

  const handleBatchAdopt = async () => {
    const targets = externalSessions.filter((x) =>
      selectedKeySet.has(`${x.adapter_name}:${x.external_id}`)
    );
    if (targets.length === 0 || batchAdopting) return;
    setBatchAdopting(true);
    setHistoryError("");
    setHistoryNotice("");
    setLastBatchFirstSessionID("");
    try {
      const result = await apiFetch<{ adopted?: Session[]; failed?: string[] }>(
        "/api/v1/external-sessions/adopt-batch",
        {
          method: "POST",
          body: JSON.stringify({
            project_id: batchProjectID,
            items: targets.map((x) => ({
              adapter_name: x.adapter_name,
              external_id: x.external_id,
              source_path: x.source_path,
            })),
          }),
        }
      );
      const adopted = result.adopted ?? [];
      const failed = result.failed ?? [];
      setSelectedKeys([]);
      if (adopted.length > 0) {
        setLastBatchFirstSessionID(adopted[0].id);
        setHistoryNotice(
          `已批量认领 ${adopted.length} 条历史会话` +
            (failed.length > 0 ? `（${failed.length} 条失败）` : "")
        );
      } else if (failed.length > 0) {
        setHistoryError(`批量认领失败：${failed[0]}`);
      }
      await fetchExternalSessions({
        limit: Math.max(HISTORY_PAGE_SIZE, externalSessions.length),
        offset: 0,
        append: false,
      });
    } catch (err) {
      setHistoryError(err instanceof Error ? err.message : "批量认领请求失败");
    } finally {
      setBatchAdopting(false);
    }
  };

  const handleReindexHistory = async () => {
    if (indexingHistory) return;
    setIndexingHistory(true);
    setHistoryError("");
    setHistoryNotice("");
    try {
      const data = await apiFetch<{ indexed?: number }>(
        "/api/v1/external-sessions/index?limit=0",
        { method: "POST" }
      );
      setHistoryNotice(`已完成全量标题与摘要索引（共更新 ${data.indexed ?? 0} 条）`);
      await fetchExternalSessions({ limit: HISTORY_PAGE_SIZE, offset: 0, append: false });
    } catch (err) {
      setHistoryError(err instanceof Error ? err.message : "重建索引失败");
    } finally {
      setIndexingHistory(false);
    }
  };

  // Virtualizer for 2,050+ cross-device sessions at 60fps
  const rowVirtualizer = useVirtualizer({
    count: externalSessions.length,
    getScrollElement: () => historyScrollRef.current,
    estimateSize: () => 92,
    overscan: 10,
  });

  const totalAcrossSources = useMemo(
    () => externalSources.reduce((acc, s) => acc + (s.count || 0), 0),
    [externalSources]
  );

  const visibleSelectedCount = useMemo(
    () =>
      externalSessions.reduce(
        (acc, x) => acc + (selectedKeySet.has(`${x.adapter_name}:${x.external_id}`) ? 1 : 0),
        0
      ),
    [externalSessions, selectedKeySet]
  );

  return (
    <div className="ax-page">
      {/* Unified Header with 3-Tab Switcher synced to useUIStore.memoryTab */}
      <header className="ax-page-header">
        <div style={{ minWidth: 0 }}>
          <h2 className="ax-page-title">记忆与自动化中心</h2>
          <p className="ax-page-subtitle">
            OneMemory 跨引擎共享知识库、多设备自动同步与导入审计，以及云端定时自动化任务。
          </p>
        </div>

        <div className="ax-segmented ax-segmented-scroll">
          {(
            [
              ["vault", "OneMemory 知识库", BookOpen],
              ["history", "设备同步与导入", History],
              ["schedules", "定时自动化", CalendarClock],
            ] as Array<[MemoryTab, string, typeof BookOpen]>
          ).map(([tabKey, label, Icon]) => (
            <button
              key={tabKey}
              type="button"
              className={`ax-segmented-btn ${memoryTab === tabKey ? "is-active" : ""}`}
              onClick={() => setMemoryTab(tabKey)}
              style={{ display: "inline-flex", alignItems: "center", gap: 6 }}
            >
              <Icon size={13} />
              <span>{label}</span>
            </button>
          ))}
        </div>
      </header>

      {/* ==================== TAB 1: OneMemory 知识库 ==================== */}
      {memoryTab === "vault" && (
        <div className="ax-page-scroll">
          <div
            style={{
              maxWidth: 1020,
              margin: "0 auto",
              display: "flex",
              flexDirection: "column",
              gap: 16,
              minWidth: 0,
            }}
          >
            {/* Tier Switcher + Health Strip + One-Click Semantic Consolidation */}
            <div
              className="ax-card"
              style={{
                marginTop: 0,
                padding: "10px 14px",
                display: "flex",
                alignItems: "center",
                justifyContent: "space-between",
                gap: 12,
                flexWrap: "wrap",
              }}
            >
              <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                {(
                  [
                    [
                      "semantic",
                      `长期记忆 (${memoryStats?.active_semantic_count ?? (vaultView === "semantic" ? memoryNotes.length : "·")})`,
                    ],
                    [
                      "system",
                      `系统镜像 (${memoryStats?.system_count ?? (vaultView === "system" ? memoryNotes.length : "·")})`,
                    ],
                    [
                      "archived",
                      `已归档 (${memoryStats?.archived_count ?? (vaultView === "archived" ? memoryNotes.length : "·")})`,
                    ],
                  ] as const
                ).map(([vKey, label]) => (
                  <button
                    key={vKey}
                    type="button"
                    className={`ax-btn ax-btn-sm ${vaultView === vKey ? "ax-btn-primary" : ""}`}
                    onClick={() => {
                      setVaultView(vKey);
                      setEditingTopic(null);
                    }}
                  >
                    {label}
                  </button>
                ))}
              </div>

              <div
                style={{
                  display: "flex",
                  alignItems: "center",
                  gap: 10,
                  flexWrap: "wrap",
                  fontSize: 12,
                  color: "var(--muted)",
                }}
              >
                {memoryStats && (
                  <span title="每次会话启动自动按合规分区注入的 Progressive Disclosure 轻量目录体积">
                    JIT 索引：{memoryStats.index_bytes}B / {memoryStats.index_budget_bytes}B（
                    {memoryStats.index_entry_count} 条）
                    {memoryStats.last_consolidated_at
                      ? ` · 上次整理 ${formatShortTime(memoryStats.last_consolidated_at)}`
                      : ""}
                  </span>
                )}
                <button
                  type="button"
                  className="ax-btn ax-btn-sm"
                  disabled={consolidating}
                  onClick={() => void handleConsolidateMemory()}
                  title="扫描活跃长期记忆：语义聚类合并重复主题、消解冲突、浓缩版本战报为活规范，并将冗余/过期条目安全移入归档（随时可恢复）"
                >
                  {consolidating ? (
                    <Loader2 size={13} className="spin" />
                  ) : (
                    <Sparkles size={13} />
                  )}
                  <span>{consolidating ? "语义整理中..." : "一键语义整理合并"}</span>
                </button>
              </div>
            </div>

            {/* Toolbar: Scope Pills + Search + New Memory */}
            <div
              style={{
                display: "flex",
                alignItems: "center",
                justifyContent: "space-between",
                gap: 10,
                flexWrap: "wrap",
              }}
            >
              <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                {(
                  [
                    ["all", `全部 (${scopeCounts.all})`],
                    ["corp", `🏢 企业 corp (${scopeCounts.corp})`],
                    ["general", `✨ 通用 general (${scopeCounts.general})`],
                  ] as const
                ).map(([scopeKey, label]) => (
                  <button
                    key={scopeKey}
                    type="button"
                    className={`ax-btn ax-btn-sm ${
                      scopeFilter === scopeKey ? "ax-btn-primary" : ""
                    }`}
                    onClick={() => setScopeFilter(scopeKey)}
                  >
                    {label}
                  </button>
                ))}
              </div>

              <div
                style={{
                  display: "flex",
                  alignItems: "center",
                  gap: 8,
                  flexWrap: "wrap",
                  flex: "1 1 280px",
                  justifyContent: "flex-end",
                }}
              >
                <div
                  className="search-input-wrap"
                  style={{ flex: "1 1 200px", maxWidth: 320, minWidth: 160 }}
                >
                  <Search size={14} className="search-icon" />
                  <input
                    className="input search-input sm"
                    placeholder="全文检索记忆主题或内容..."
                    value={memoryQuery}
                    onChange={(e) => setMemoryQuery(e.target.value)}
                  />
                  {memoryQuery && (
                    <button
                      type="button"
                      className="search-clear-btn"
                      onClick={() => setMemoryQuery("")}
                      aria-label="清空搜索"
                    >
                      <X size={13} />
                    </button>
                  )}
                </div>

                <button
                  type="button"
                  className="ax-btn ax-btn-primary ax-btn-sm"
                  onClick={() => setCreateOpen(true)}
                >
                  <Plus size={13} />
                  <span>新建记忆</span>
                </button>
              </div>
            </div>

            {vaultNotice && (
              <div className="feishu-toast" style={{ justifyContent: "space-between" }}>
                <span style={{ display: "inline-flex", alignItems: "center", gap: 6 }}>
                  <CheckCircle2 size={14} />
                  <span>{vaultNotice}</span>
                </span>
                <button
                  type="button"
                  className="ax-icon-btn"
                  style={{ width: 24, height: 24 }}
                  onClick={() => setVaultNotice("")}
                >
                  <X size={12} />
                </button>
              </div>
            )}

            {vaultError && (
              <div
                className="ax-card"
                style={{
                  padding: "10px 14px",
                  borderColor: "rgba(220, 38, 38, 0.35)",
                  background: "var(--red-soft)",
                  color: "var(--red)",
                  fontSize: 13,
                }}
              >
                {vaultError}
              </div>
            )}

            {/* Memory Note Cards */}
            {memoryLoading && memoryNotes.length === 0 ? (
              <div className="empty-card">
                <Loader2 size={22} className="spin" />
                <p>正在加载 OneMemory 知识库...</p>
              </div>
            ) : filteredNotes.length === 0 ? (
              <div className="empty-card">
                <BookOpen size={26} />
                <h3>
                  {memoryNotes.length === 0 ? "记忆库暂无条目" : "当前筛选条件下暂无匹配记忆"}
                </h3>
                <p>
                  {memoryNotes.length === 0
                    ? "新建第一条项目规范、排障套路或个人偏好，所有接入 MCP 的 Agent 均可实时检索。"
                    : "可以切换分区筛选或缩短检索关键词。"}
                </p>
                <button
                  type="button"
                  className="ax-btn ax-btn-primary ax-btn-sm"
                  onClick={() => setCreateOpen(true)}
                >
                  <Plus size={13} />
                  <span>新建记忆</span>
                </button>
              </div>
            ) : (
              <div className="ax-grid-2">
                {filteredNotes.map((item) => {
                  const topic = item.raw.topic;
                  const isEditing = editingTopic === topic;
                  const isLong = item.body.length > 360 || item.body.split("\n").length > 7;
                  const isExpanded = Boolean(expandedTopics[topic]) || !isLong || isEditing;

                  return (
                    <article
                      key={topic}
                      className="ax-card"
                      style={{
                        marginTop: 0,
                        display: "flex",
                        flexDirection: "column",
                        gap: 10,
                        minWidth: 0,
                      }}
                    >
                      <div
                        style={{
                          display: "flex",
                          alignItems: "center",
                          gap: 8,
                          flexWrap: "wrap",
                          paddingBottom: 8,
                          borderBottom: "1px solid var(--border)",
                        }}
                      >
                        <strong
                          style={{
                            flex: "1 1 120px",
                            minWidth: 0,
                            fontSize: 14,
                            color: "var(--text-strong)",
                            overflow: "hidden",
                            textOverflow: "ellipsis",
                            whiteSpace: "nowrap",
                            display: "inline-flex",
                            alignItems: "center",
                            gap: 5,
                          }}
                          title={topic}
                        >
                          {item.pinned && <Pin size={12} style={{ flexShrink: 0, color: "var(--accent)" }} />}
                          <span style={{ overflow: "hidden", textOverflow: "ellipsis" }}>{topic}</span>
                        </strong>

                        <ComplianceBadge tier={item.scope} compact />

                        {item.kind && item.kind !== "note" && (
                          <span className="ax-badge ax-badge-general">{item.kind}</span>
                        )}

                        {item.expiresAt && (
                          <span
                            className="ax-badge"
                            style={{ fontSize: 11 }}
                            title="到期后由 Dream 自动归档"
                          >
                            TTL {item.expiresAt.slice(0, 10)}
                          </span>
                        )}

                        <span
                          style={{
                            fontSize: 11.5,
                            color: "var(--muted)",
                            whiteSpace: "nowrap",
                          }}
                        >
                          {formatShortTime(item.raw.updated_at)}
                        </span>

                        {vaultView === "archived" ? (
                          <div style={{ display: "inline-flex", gap: 4 }}>
                            <button
                              type="button"
                              className="ax-icon-btn"
                              style={{ width: 26, height: 26 }}
                              disabled={busyTopic === topic}
                              title="恢复到活跃知识库"
                              onClick={() => void handleRestoreMemory(topic)}
                            >
                              <ArchiveRestore size={12} />
                            </button>
                            <button
                              type="button"
                              className="ax-icon-btn"
                              style={{ width: 26, height: 26 }}
                              disabled={busyTopic === topic}
                              title="永久删除"
                              onClick={() => void handleDeleteMemory(topic)}
                            >
                              <Trash2 size={12} />
                            </button>
                          </div>
                        ) : !isEditing ? (
                          <div style={{ display: "inline-flex", gap: 4 }}>
                            {vaultView === "semantic" && (
                              <button
                                type="button"
                                className="ax-icon-btn"
                                style={{
                                  width: 26,
                                  height: 26,
                                  color: item.pinned ? "var(--accent)" : undefined,
                                }}
                                disabled={busyTopic === topic}
                                title={item.pinned ? "取消置顶保护" : "置顶保护（防止自动合并或归档）"}
                                onClick={() => void handleTogglePin(item)}
                              >
                                <Pin size={12} />
                              </button>
                            )}
                            <button
                              type="button"
                              className="ax-icon-btn"
                              style={{ width: 26, height: 26 }}
                              title="编辑此记忆"
                              onClick={() => beginEditNote(item)}
                            >
                              <Pencil size={12} />
                            </button>
                            {vaultView === "semantic" && (
                              <button
                                type="button"
                                className="ax-icon-btn"
                                style={{ width: 26, height: 26 }}
                                disabled={busyTopic === topic}
                                title="移入归档（可随时恢复）"
                                onClick={() => void handleArchiveMemory(topic)}
                              >
                                <Archive size={12} />
                              </button>
                            )}
                          </div>
                        ) : null}
                      </div>

                      {vaultView === "archived" && (item.archiveReason || item.supersededBy) && (
                        <div
                          style={{
                            fontSize: 12,
                            color: "var(--muted)",
                            background: "var(--surface-2)",
                            padding: "6px 10px",
                            borderRadius: 6,
                          }}
                        >
                          {item.archiveReason && <span>归档原因：{item.archiveReason}</span>}
                          {item.supersededBy && (
                            <span style={{ marginLeft: item.archiveReason ? 10 : 0 }}>
                              已合并至：<code>{item.supersededBy}</code>
                            </span>
                          )}
                        </div>
                      )}

                      {isEditing ? (
                        <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
                          <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                            <span style={{ fontSize: 12, color: "var(--muted)" }}>分区：</span>
                            {(["general", "corp"] as const).map((sc) => (
                              <button
                                key={sc}
                                type="button"
                                className={`ax-btn ax-btn-sm ${
                                  editScope === sc ? "ax-btn-primary" : ""
                                }`}
                                onClick={() => setEditScope(sc)}
                              >
                                {sc === "corp" ? "🏢 corp" : "✨ general"}
                              </button>
                            ))}

                            <select
                              className="ax-input"
                              style={{ width: "auto", padding: "4px 8px", fontSize: 12 }}
                              value={editKind}
                              onChange={(e) => setEditKind(e.target.value)}
                            >
                              {SEMANTIC_KIND_OPTIONS.map((opt) => (
                                <option key={opt.value} value={opt.value}>
                                  {opt.label}
                                </option>
                              ))}
                            </select>

                            <input
                              type="date"
                              className="ax-input"
                              style={{ width: "auto", padding: "3px 8px", fontSize: 12 }}
                              value={editExpiresAt ? editExpiresAt.slice(0, 10) : ""}
                              onChange={(e) => setEditExpiresAt(e.target.value)}
                              title="可选过期日期（到期自动归档，留空为长期记忆）"
                            />

                            <label style={{ display: "inline-flex", alignItems: "center", gap: 4, fontSize: 12 }}>
                              <input
                                type="checkbox"
                                checked={editPinned}
                                onChange={(e) => setEditPinned(e.target.checked)}
                              />
                              <span>置顶保护</span>
                            </label>
                          </div>

                          <textarea
                            className="ax-textarea ax-mono"
                            rows={8}
                            value={editBody}
                            onChange={(e) => setEditBody(e.target.value)}
                          />

                          <div style={{ display: "flex", justifyContent: "flex-end", gap: 6 }}>
                            <button
                              type="button"
                              className="ax-btn ax-btn-sm"
                              disabled={savingEdit}
                              onClick={() => setEditingTopic(null)}
                            >
                              取消
                            </button>
                            <button
                              type="button"
                              className="ax-btn ax-btn-primary ax-btn-sm"
                              disabled={!editBody.trim() || savingEdit}
                              onClick={() => void handleSaveEdit()}
                            >
                              {savingEdit ? (
                                <Loader2 size={12} className="spin" />
                              ) : (
                                <Save size={12} />
                              )}
                              <span>{savingEdit ? "保存中..." : "保存修改"}</span>
                            </button>
                          </div>
                        </div>
                      ) : (
                        <>
                          <div
                            style={{
                              maxHeight: isExpanded ? "none" : 168,
                              overflow: "hidden",
                              position: "relative",
                              fontSize: 13,
                              minWidth: 0,
                            }}
                          >
                            <MarkdownBody content={item.body || "（空内容）"} />
                          </div>

                          {isLong && (
                            <div style={{ display: "flex", justifyContent: "flex-start" }}>
                              <button
                                type="button"
                                className="ax-btn ax-btn-sm"
                                onClick={() =>
                                  setExpandedTopics((prev) => ({
                                    ...prev,
                                    [topic]: !prev[topic],
                                  }))
                                }
                              >
                                {expandedTopics[topic] ? (
                                  <>
                                    <ChevronDown size={12} />
                                    <span>收起全文</span>
                                  </>
                                ) : (
                                  <>
                                    <ChevronRight size={12} />
                                    <span>展开完整内容</span>
                                  </>
                                )}
                              </button>
                            </div>
                          )}
                        </>
                      )}
                    </article>
                  );
                })}
              </div>
            )}

            {/* Lower Collapsible Section: Nightly Dream & Skill Evolution */}
            <div style={{ marginTop: 8, display: "flex", flexDirection: "column", gap: 10 }}>
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                style={{ alignSelf: "flex-start" }}
                onClick={() => setShowDreamSection((v) => !v)}
              >
                <Moon size={13} />
                <span>夜间记忆复盘 &amp; Skill 自主进化</span>
                {showDreamSection ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
              </button>

              {showDreamSection && (
                <DreamPanel onMemoryUpdated={() => void fetchMemory(memoryQuery, vaultView)} />
              )}
            </div>
          </div>

          {/* Create Memory Modal */}
          {createOpen && (
            <div
              className="modal-backdrop"
              onClick={() => {
                if (!savingNew) setCreateOpen(false);
              }}
            >
              <div
                className="modal-card"
                style={{ maxWidth: 560, width: "100%" }}
                onClick={(e) => e.stopPropagation()}
              >
                <div className="modal-header">
                  <div style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
                    <BookOpen size={16} />
                    <h3>新建 OneMemory 共享记忆</h3>
                  </div>
                  <button
                    type="button"
                    className="icon-btn"
                    onClick={() => {
                      if (!savingNew) setCreateOpen(false);
                    }}
                    aria-label="关闭"
                  >
                    <X size={16} />
                  </button>
                </div>

                <div className="modal-form" style={{ display: "flex", flexDirection: "column", gap: 12 }}>
                  <label className="field">
                    <span>主题标识 *</span>
                    <input
                      className="ax-input"
                      placeholder="例如：开发机构建规范、线上排障套路、项目架构约定"
                      value={newTopic}
                      onChange={(e) => setNewTopic(e.target.value)}
                    />
                  </label>

                  <div className="field">
                    <span>可见合规分区</span>
                    <div style={{ display: "flex", gap: 8, flexWrap: "wrap", marginTop: 4 }}>
                      <button
                        type="button"
                        className={`ax-btn ax-btn-sm ${
                          newScope === "general" ? "ax-btn-primary" : ""
                        }`}
                        onClick={() => setNewScope("general")}
                      >
                        ✨ 通用 general（所有引擎可读）
                      </button>
                      <button
                        type="button"
                        className={`ax-btn ax-btn-sm ${
                          newScope === "corp" ? "ax-btn-primary" : ""
                        }`}
                        onClick={() => setNewScope("corp")}
                      >
                        🏢 企业 corp（仅企业合规引擎可读）
                      </button>
                    </div>
                  </div>

                  <div className="field">
                    <span>类型与生命周期</span>
                    <div style={{ display: "flex", gap: 8, flexWrap: "wrap", alignItems: "center", marginTop: 4 }}>
                      <select
                        className="ax-input"
                        style={{ width: "auto", padding: "5px 10px", fontSize: 12.5 }}
                        value={newKind}
                        onChange={(e) => setNewKind(e.target.value)}
                      >
                        {SEMANTIC_KIND_OPTIONS.map((opt) => (
                          <option key={opt.value} value={opt.value}>
                            {opt.label}
                          </option>
                        ))}
                      </select>
                      <input
                        type="date"
                        className="ax-input"
                        style={{ width: "auto", padding: "4px 8px", fontSize: 12.5 }}
                        value={newExpiresAt}
                        onChange={(e) => setNewExpiresAt(e.target.value)}
                        title="可选到期日期（临时事实到期自动归档，长期规则请留空）"
                      />
                      <label style={{ display: "inline-flex", alignItems: "center", gap: 5, fontSize: 12.5 }}>
                        <input
                          type="checkbox"
                          checked={newPinned}
                          onChange={(e) => setNewPinned(e.target.checked)}
                        />
                        <span>置顶保护</span>
                      </label>
                    </div>
                  </div>

                  <label className="field">
                    <span>记忆正文（支持 Markdown）*</span>
                    <textarea
                      className="ax-textarea"
                      rows={6}
                      placeholder="写入长期有效的上下文、规则或踩坑总结..."
                      value={newContent}
                      onChange={(e) => setNewContent(e.target.value)}
                    />
                  </label>
                </div>

                <div className="modal-actions">
                  <button
                    type="button"
                    className="ax-btn"
                    disabled={savingNew}
                    onClick={() => setCreateOpen(false)}
                  >
                    取消
                  </button>
                  <button
                    type="button"
                    className="ax-btn ax-btn-primary"
                    disabled={!newTopic.trim() || !newContent.trim() || savingNew}
                    onClick={() => void handleCreateMemory()}
                  >
                    {savingNew ? <Loader2 size={13} className="spin" /> : <Save size={13} />}
                    <span>{savingNew ? "保存中..." : "保存到知识库"}</span>
                  </button>
                </div>
              </div>
            </div>
          )}
        </div>
      )}

      {/* ==================== TAB 2: 全设备历史会话 (Virtualized) ==================== */}
      {memoryTab === "history" && (
        <div
          style={{
            flex: 1,
            minHeight: 0,
            display: "flex",
            flexDirection: "column",
            overflow: "hidden",
            padding: "16px 24px 16px",
          }}
        >
          <div
            style={{
              maxWidth: 1080,
              width: "100%",
              margin: "0 auto",
              flex: 1,
              minHeight: 0,
              display: "flex",
              flexDirection: "column",
              gap: 10,
            }}
          >
            {/* Auto-Ingest & AI Tagging Pipeline Status Banner */}
            <div
              className="ax-card"
              style={{
                padding: "10px 14px",
                display: "flex",
                alignItems: "center",
                justifyContent: "space-between",
                gap: 10,
                flexWrap: "wrap",
                flexShrink: 0,
              }}
            >
              <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap", fontSize: 12 }}>
                {pipelineStatus?.running || pipelineStatus?.cloud_scan_running ? (
                  <Loader2 size={14} className="spin" style={{ color: "var(--accent)" }} />
                ) : (
                  <Sparkles size={14} style={{ color: "var(--accent)" }} />
                )}
                <strong>
                  {pipelineStatus?.running
                    ? pipelineStatus.current_batch || "后台自动打标与整理运行中..."
                    : "已开启自动认领 + 全量 AI 打标 + 无效自动归档"}
                </strong>
                {pipelineStatus && (
                  <span style={{ color: "var(--muted)" }}>
                    待打标 {pipelineStatus.pending_count} · 自动认领 {pipelineStatus.auto_adopted_total} · AI 打标{" "}
                    {pipelineStatus.ai_classified_total} · 自动归档无效 {pipelineStatus.noise_archived_total}
                  </span>
                )}
              </div>

              <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                <button
                  type="button"
                  className="ax-btn ax-btn-primary ax-btn-sm"
                  disabled={syncingCloud}
                  onClick={() => void handleSyncAllCloud(true)}
                  title="扫描云端本机与全部已上传日志，一键补认领所有未认领会话并触发后台 AI 自动打标"
                >
                  {syncingCloud ? <Loader2 size={13} className="spin" /> : <RefreshCw size={13} />}
                  <span>{syncingCloud ? "全量同步中..." : "全量扫描并补认领"}</span>
                </button>
                {nodes
                  .filter((n) => !n.is_local && n.status === "online")
                  .map((n) => (
                    <button
                      key={n.id}
                      type="button"
                      className="ax-btn ax-btn-sm"
                      disabled={syncingNodeId === n.id}
                      onClick={() => void handleForceNodeResync(n)}
                      title={`指令在线节点「${n.name}」忽略增量缓存，强制全量重传本地全部历史会话`}
                    >
                      {syncingNodeId === n.id ? (
                        <Loader2 size={12} className="spin" />
                      ) : (
                        <Laptop size={12} />
                      )}
                      <span>强制重传 · {n.name}</span>
                    </button>
                  ))}
                <button
                  type="button"
                  className="ax-btn ax-btn-sm"
                  onClick={handleOpenOrganizerSettings}
                  title="查看和定制自动打标/合并使用的模型、策略与 Prompt"
                >
                  <Settings2 size={13} />
                  <span>模型与 Prompt 设置</span>
                </button>
              </div>
            </div>

            {/* Top Search + Upload + Reindex Bar */}
            <div
              style={{
                display: "flex",
                alignItems: "center",
                gap: 8,
                flexWrap: "wrap",
                flexShrink: 0,
              }}
            >
              <div className="search-input-wrap" style={{ flex: "1 1 240px", minWidth: 180 }}>
                <Search size={14} className="search-icon" />
                <input
                  className="input search-input sm"
                  placeholder="搜索项目名、标题、摘要、路径或会话 ID..."
                  value={historyQuery}
                  onChange={(e) => setHistoryQuery(e.target.value)}
                />
                {historyQuery && (
                  <button
                    type="button"
                    className="search-clear-btn"
                    onClick={() => setHistoryQuery("")}
                    aria-label="清空搜索"
                  >
                    <X size={13} />
                  </button>
                )}
              </div>

              <button
                type="button"
                className="ax-btn ax-btn-primary ax-btn-sm"
                onClick={() => setShowLocalImport(true)}
              >
                <Upload size={13} />
                <span>+ 手动上传本地日志</span>
              </button>

              <button
                type="button"
                className="ax-btn ax-btn-sm"
                disabled={indexingHistory}
                onClick={() => void handleReindexHistory()}
                title="扫描并刷新全部历史对话的标题与摘要索引"
              >
                <RefreshCw size={13} className={indexingHistory ? "spin" : ""} />
                <span>{indexingHistory ? "索引中..." : "重建索引"}</span>
              </button>
            </div>

            {/* Adapter Chips + Per-Device source_host Chips + Total Count Pill */}
            <div
              style={{
                display: "flex",
                alignItems: "center",
                gap: 6,
                flexWrap: "wrap",
                flexShrink: 0,
              }}
            >
              {ADAPTER_CHIPS.map((adp) => (
                <button
                  key={adp}
                  type="button"
                  className={`ax-btn ax-btn-sm ${
                    historyAdapter === adp ? "ax-btn-primary" : ""
                  }`}
                  style={{ padding: "4px 10px", fontSize: 12 }}
                  onClick={() => setHistoryAdapter(adp)}
                >
                  {adp === "all" ? "全部引擎" : adp}
                </button>
              ))}

              <span
                style={{
                  width: 1,
                  height: 16,
                  background: "var(--border-strong)",
                  margin: "0 2px",
                }}
              />

              <button
                type="button"
                className={`ax-btn ax-btn-sm ${
                  historySourceHost === "all" ? "ax-btn-primary" : ""
                }`}
                style={{ padding: "4px 10px", fontSize: 12 }}
                onClick={() => setHistorySourceHost("all")}
              >
                <span>全部设备</span>
                {totalAcrossSources > 0 && (
                  <span style={{ opacity: 0.75 }}>({totalAcrossSources})</span>
                )}
              </button>

              {externalSources.map((src) => (
                <button
                  key={src.host}
                  type="button"
                  className={`ax-btn ax-btn-sm ${
                    historySourceHost === src.host ? "ax-btn-primary" : ""
                  }`}
                  style={{ padding: "4px 10px", fontSize: 12 }}
                  onClick={() => setHistorySourceHost(src.host)}
                  title={src.node_id ? `节点 ${src.node_id} (${src.host})` : src.host}
                >
                  {src.is_local ? <Cloud size={11} /> : <Laptop size={11} />}
                  <span>{src.label || src.host}</span>
                  {src.count > 0 && <span style={{ opacity: 0.75 }}>({src.count})</span>}
                </button>
              ))}

              <span
                className="ax-badge ax-badge-general ax-mono"
                style={{ marginLeft: "auto" }}
              >
                {historyLoading
                  ? "加载中..."
                  : externalTotal > externalSessions.length
                  ? `已加载 ${externalSessions.length} / 共 ${externalTotal} 条`
                  : `共 ${externalTotal} 条`}
              </span>
            </div>

            {/* Batch Adopt Toolbar */}
            <div
              className="ax-card"
              style={{
                padding: "8px 12px",
                display: "flex",
                alignItems: "center",
                justifyContent: "space-between",
                gap: 8,
                flexWrap: "wrap",
                flexShrink: 0,
              }}
            >
              <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                <label
                  style={{
                    display: "inline-flex",
                    alignItems: "center",
                    gap: 6,
                    fontSize: 12,
                    cursor: "pointer",
                    color: "var(--text-strong)",
                  }}
                >
                  <input
                    type="checkbox"
                    checked={
                      externalSessions.length > 0 &&
                      visibleSelectedCount === externalSessions.length
                    }
                    onChange={toggleSelectAllLoaded}
                  />
                  <span>
                    {selectedKeys.length > 0 ? `已选 ${selectedKeys.length} 条` : "全选已加载"}
                  </span>
                </label>

                <button
                  type="button"
                  className="ax-btn ax-btn-sm"
                  style={{ padding: "3px 8px", fontSize: 11.5 }}
                  disabled={externalSessions.every((x) => x.already_adopted)}
                  onClick={selectUnadoptedLoaded}
                >
                  仅选未认领
                </button>

                {selectedKeys.length > 0 && (
                  <button
                    type="button"
                    className="ax-btn ax-btn-sm"
                    style={{ padding: "3px 8px", fontSize: 11.5 }}
                    onClick={() => setSelectedKeys([])}
                  >
                    清空勾选
                  </button>
                )}

                <span style={{ fontSize: 11.5, color: "var(--muted)" }}>支持 Shift 范围勾选</span>
              </div>

              <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                {projects.length > 0 && (
                  <SelectMenu
                    value={batchProjectID}
                    variant="compact"
                    align="right"
                    placeholder="自动匹配 / 临时会话"
                    menuTitle="批量认领目标项目"
                    leadingIcon={<Folder size={12} />}
                    options={[
                      { value: "", label: "自动匹配 / 临时会话" },
                      ...projects.map((p) => ({
                        value: p.id,
                        label: p.name,
                        desc: p.repo_path || "项目空间",
                        icon: <Folder size={12} />,
                      })),
                    ]}
                    onChange={setBatchProjectID}
                  />
                )}

                <button
                  type="button"
                  className="ax-btn ax-btn-primary ax-btn-sm"
                  disabled={selectedKeys.length === 0 || batchAdopting}
                  onClick={() => void handleBatchAdopt()}
                >
                  {batchAdopting && <Loader2 size={12} className="spin" />}
                  <span>
                    {batchAdopting
                      ? "批量认领中..."
                      : selectedKeys.length > 0
                      ? `批量认领 (${selectedKeys.length})`
                      : "批量认领"}
                  </span>
                </button>
              </div>
            </div>

            {historyNotice && (
              <div
                className="feishu-toast"
                style={{ justifyContent: "space-between", flexShrink: 0 }}
              >
                <span>{historyNotice}</span>
                <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                  {lastBatchFirstSessionID && (
                    <button
                      type="button"
                      className="ax-btn ax-btn-sm"
                      onClick={() => onOpenSession(lastBatchFirstSessionID)}
                    >
                      <ExternalLink size={12} />
                      <span>打开首条会话</span>
                    </button>
                  )}
                  <button
                    type="button"
                    className="ax-icon-btn"
                    style={{ width: 24, height: 24 }}
                    onClick={() => setHistoryNotice("")}
                  >
                    <X size={12} />
                  </button>
                </div>
              </div>
            )}

            {historyError && (
              <div
                className="ax-card"
                style={{
                  padding: "8px 12px",
                  borderColor: "rgba(220, 38, 38, 0.35)",
                  background: "var(--red-soft)",
                  color: "var(--red)",
                  fontSize: 12.5,
                  flexShrink: 0,
                }}
              >
                {historyError}
              </div>
            )}

            {/* Virtualized Session List (container always mounted for reliable virtualizer init) */}
            <div
              ref={historyScrollRef}
              style={{
                flex: 1,
                minHeight: 280,
                overflowY: "auto",
                overflowX: "hidden",
                paddingRight: 2,
              }}
            >
              {!historyLoading && externalSessions.length === 0 ? (
                <div className="empty-card" style={{ marginTop: 8 }}>
                  <History size={26} />
                  <h3>未找到匹配的跨设备历史会话</h3>
                  <p>
                    可以调整关键词、引擎或设备筛选，或点击「手动上传本地日志」将本机 Mac/Linux 会话迁移上云。
                  </p>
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
                    const ext = externalSessions[virtualRow.index];
                    if (!ext) return null;
                    const key = `${ext.adapter_name}:${ext.external_id}`;
                    const checked = selectedKeySet.has(key);
                    const isCloud = !ext.source_host || ext.source_host === "cloud";
                    const devLabel = ext.source_label || (isCloud ? "云端" : ext.source_host);
                    const displayTitle = ext.title || ext.external_id;
                    const projectDisplay =
                      ext.matched_project_name || ext.project_hint || ext.workdir;
                    const isAdopting = adoptingKey === key;

                    return (
                      <div
                        key={key}
                        data-index={virtualRow.index}
                        ref={(el) => {
                          if (el) rowVirtualizer.measureElement(el);
                        }}
                        style={{
                          position: "absolute",
                          top: 0,
                          left: 0,
                          width: "100%",
                          transform: `translateY(${virtualRow.start}px)`,
                          paddingBottom: 6,
                        }}
                      >
                        <div
                          className={`history-row selectable ${checked ? "selected" : ""}`}
                          onClick={(e) => toggleRowSelect(key, virtualRow.index, e.shiftKey)}
                          style={{ margin: 0, alignItems: "center", flexWrap: "wrap", rowGap: 8 }}
                        >
                          <label
                            className="history-check-wrap"
                            onClick={(e) => e.stopPropagation()}
                          >
                            <input
                              type="checkbox"
                              checked={checked}
                              onChange={(e) =>
                                toggleRowSelect(
                                  key,
                                  virtualRow.index,
                                  (e.nativeEvent as MouseEvent).shiftKey
                                )
                              }
                            />
                          </label>

                          <div className="history-main" style={{ minWidth: 0 }}>
                            <div
                              className="history-head"
                              style={{ flexWrap: "wrap", rowGap: 4 }}
                            >
                              <span className={`worker-chip w-${ext.adapter_name}`}>
                                {ext.adapter_name}
                              </span>

                              <DeviceBadge
                                nodeId={isCloud ? "cloud" : ext.source_node_id || ext.source_host}
                                label={devLabel}
                              />

                              {projectDisplay && (
                                <span
                                  className={`history-proj-chip ${
                                    ext.matched_project_name ? "matched" : ""
                                  }`}
                                  title={ext.workdir || ext.source_path}
                                >
                                  <Folder size={11} />
                                  <span>{projectDisplay}</span>
                                </span>
                              )}

                              {ext.already_adopted && (
                                <span className="history-adopted-chip">已认领</span>
                              )}

                              <div
                                className="history-title"
                                style={{ flex: "1 1 180px", minWidth: 0 }}
                                title={displayTitle}
                              >
                                {displayTitle}
                              </div>
                            </div>

                            {ext.summary && (
                              <div className="history-summary" title={ext.summary}>
                                {ext.summary}
                              </div>
                            )}
                          </div>

                          <div
                            className="history-right"
                            onClick={(e) => e.stopPropagation()}
                            style={{ flexShrink: 0, marginLeft: "auto" }}
                          >
                            <span className="session-time">{formatShortTime(ext.updated_at)}</span>
                            <button
                              type="button"
                              className={`ax-btn ax-btn-sm ${
                                ext.already_adopted ? "" : "ax-btn-primary"
                              }`}
                              disabled={Boolean(adoptingKey)}
                              onClick={() => void handleAdoptSingle(ext)}
                            >
                              {isAdopting ? (
                                <Loader2 size={12} className="spin" />
                              ) : (
                                <ExternalLink size={12} />
                              )}
                              <span>
                                {isAdopting
                                  ? "打开中..."
                                  : ext.already_adopted
                                  ? "同步并打开"
                                  : "认领并打开"}
                              </span>
                            </button>
                          </div>
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}
            </div>

            {/* Unlimited Pagination Footer: Load More (+100) & Load All (limit=0) */}
            {externalSessions.length < externalTotal && (
              <div
                style={{
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "center",
                  gap: 10,
                  paddingTop: 8,
                  borderTop: "1px solid var(--border)",
                  flexWrap: "wrap",
                  flexShrink: 0,
                }}
              >
                <span style={{ fontSize: 12, color: "var(--muted)" }}>
                  已加载 {externalSessions.length} / 共 {externalTotal} 条（虚拟列表 60fps 渲染）
                </span>
                <button
                  type="button"
                  className="ax-btn ax-btn-sm"
                  disabled={historyLoading}
                  onClick={() =>
                    void fetchExternalSessions({
                      limit: HISTORY_PAGE_SIZE,
                      offset: externalSessions.length,
                      append: true,
                    })
                  }
                >
                  {historyLoading && <Loader2 size={12} className="spin" />}
                  <span>继续加载 +{HISTORY_PAGE_SIZE} 条</span>
                </button>
                <button
                  type="button"
                  className="ax-btn ax-btn-primary ax-btn-sm"
                  disabled={historyLoading}
                  onClick={() =>
                    void fetchExternalSessions({
                      limit: 0,
                      offset: 0,
                      append: false,
                    })
                  }
                >
                  <span>加载全部 ({externalTotal} 条)</span>
                </button>
              </div>
            )}
          </div>

          {showLocalImport && (
            <LocalImportModal
              projects={projects}
              onClose={() => setShowLocalImport(false)}
              onCompleted={(summary) => {
                setHistoryNotice(
                  `本地日志上传完成：上传 ${summary.uploaded} 个文件，建立 ${summary.indexed} 条索引` +
                    (summary.adopted > 0 ? `，已直接认领 ${summary.adopted} 条` : "")
                );
                void fetchExternalSessions({ limit: HISTORY_PAGE_SIZE, offset: 0, append: false });
              }}
            />
          )}
        </div>
      )}

      {/* ==================== TAB 3: 定时自动化 ==================== */}
      {memoryTab === "schedules" && (
        <div
          style={{
            flex: 1,
            minHeight: 0,
            display: "flex",
            flexDirection: "column",
            overflow: "hidden",
          }}
        >
          <SchedulesPanel
            projects={projects}
            workers={workers}
            onOpenSession={onOpenSession}
          />
        </div>
      )}
    </div>
  );
}
