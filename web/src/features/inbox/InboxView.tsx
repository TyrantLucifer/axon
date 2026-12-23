import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  CheckSquare,
  ExternalLink,
  Inbox,
  Loader2,
  RefreshCw,
  Send,
  Sparkles,
  Square,
  Trash2,
  X,
  Zap,
} from "lucide-react";
import { api, apiFetch } from "../../api/client";
import { DecisionCardView } from "../../components/DecisionCardView";
import { SelectMenu } from "../../components/SelectMenu";
import { ComplianceBadge } from "../../design/ComplianceBadge";
import type {
  BatchSummarizeStatus,
  DecisionCard,
  InboxItem,
  NotebookSnapshot,
  RoutingEvalResult,
  Session,
  SuperOverview,
  WorkerInfo,
} from "../../types";

type InboxTab = "pending" | "all" | "decisions" | "alerts" | "handled";

interface InboxViewProps {
  onOpenSession: (sessionId: string) => void;
}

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

export function InboxView({ onOpenSession }: InboxViewProps) {
  const queryClient = useQueryClient();
  const [activeTab, setActiveTab] = useState<InboxTab>("all");
  const [superOverview, setSuperOverview] = useState<SuperOverview | null>(null);
  const [resolvedDecisions, setResolvedDecisions] = useState<DecisionCard[]>([]);
  const [workers, setWorkers] = useState<WorkerInfo[]>([]);
  const [dispatchWorker, setDispatchWorker] = useState("pi");

  const [refreshing, setRefreshing] = useState(false);
  const [pollingFeishu, setPollingFeishu] = useState(false);
  const [notice, setNotice] = useState("");
  const [errorMsg, setErrorMsg] = useState("");

  const [dispatchingID, setDispatchingID] = useState("");
  const [summarizingID, setSummarizingID] = useState("");
  const [dismissingID, setDismissingID] = useState("");
  const [savingTodoID, setSavingTodoID] = useState("");
  const [batchStatus, setBatchStatus] = useState<BatchSummarizeStatus | null>(null);
  const [selectedInboxIDs, setSelectedInboxIDs] = useState<Set<string>>(() => new Set());
  const [batchDismissing, setBatchDismissing] = useState(false);
  const [confirmIgnoreAll, setConfirmIgnoreAll] = useState(false);

  // Inline quote-reply state for pending decision cards
  const [quotingCard, setQuotingCard] = useState<DecisionCard | null>(null);
  const [quoteText, setQuoteText] = useState("");
  const [submittingQuote, setSubmittingQuote] = useState(false);

  const pollAbortRef = useRef<AbortController | null>(null);
  const userPickedTabRef = useRef(false);
  const initializedTabRef = useRef(false);

  const inboxQuery = useQuery({
    queryKey: ["inbox"],
    queryFn: async () => {
      const data = await apiFetch<{ items?: InboxItem[] }>("/api/v1/inbox");
      return Array.isArray(data.items) ? data.items : [];
    },
    refetchInterval: 20_000,
    staleTime: 10_000,
  });

  const notebookQuery = useQuery({
    queryKey: ["notebook"],
    queryFn: () => apiFetch<NotebookSnapshot>("/api/v1/notebook"),
    refetchInterval: 20_000,
    staleTime: 10_000,
  });

  const inboxItems = useMemo(() => inboxQuery.data ?? [], [inboxQuery.data]);
  const loading = inboxQuery.isPending && inboxQuery.data === undefined;

  const showNotice = useCallback((msg: string) => {
    setErrorMsg("");
    setNotice(msg);
  }, []);

  const loadInbox = useCallback(async (): Promise<InboxItem[]> => {
    const data = await apiFetch<{ items?: InboxItem[] }>("/api/v1/inbox");
    const items = data.items ?? [];
    queryClient.setQueryData<InboxItem[]>(["inbox"], items);
    return items;
  }, [queryClient]);

  const loadSuperOverview = useCallback(async (): Promise<SuperOverview | null> => {
    try {
      const ov = await apiFetch<SuperOverview>("/api/v1/super/overview");
      setSuperOverview(ov);
      return ov;
    } catch {
      // Super chat overview may be unavailable if super controller is disabled.
      return null;
    }
  }, []);

  const loadWorkers = useCallback(async () => {
    try {
      const data = await apiFetch<{ workers?: WorkerInfo[] }>("/api/v1/workers");
      const list = data.workers ?? [];
      setWorkers(list);
      if (list.length > 0) {
        const def = list.find((w) => w.is_default) ?? list.find((w) => w.name === "pi") ?? list[0];
        setDispatchWorker(def.name);
      }
    } catch {
      // keep default worker fallback
    }
  }, []);

  const startBatchPolling = useCallback(
    (initial: BatchSummarizeStatus) => {
      setBatchStatus(initial);
      if (!initial.running) return;

      pollAbortRef.current?.abort();
      const controller = new AbortController();
      pollAbortRef.current = controller;

      const sleepAbortable = (ms: number, signal: AbortSignal) =>
        new Promise<boolean>((resolve) => {
          if (signal.aborted) {
            resolve(false);
            return;
          }
          const onAbort = () => {
            window.clearTimeout(tid);
            resolve(false);
          };
          const tid = window.setTimeout(() => {
            signal.removeEventListener("abort", onAbort);
            resolve(true);
          }, ms);
          signal.addEventListener("abort", onAbort, { once: true });
        });

      const runPoll = async () => {
        try {
          for (let i = 0; i < 120; i++) {
            const ok = await sleepAbortable(1500, controller.signal);
            if (!ok || controller.signal.aborted) break;
            const cur = await apiFetch<BatchSummarizeStatus>("/api/v1/inbox/summarize-batch", {
              signal: controller.signal,
            });
            if (controller.signal.aborted) break;
            setBatchStatus(cur);
            await loadInbox().catch(() => {});
            if (controller.signal.aborted) break;
            if (!cur.running) {
              showNotice(
                `批量 AI 摘要完成：已更新 ${cur.updated} 条` +
                  (cur.skipped > 0 ? ` · 跳过 ${cur.skipped} 条` : "") +
                  (cur.failed > 0 ? ` · 失败 ${cur.failed} 条` : "")
              );
              break;
            }
          }
        } catch {
          // Aborted on unmount or transient error.
        } finally {
          if (pollAbortRef.current === controller) {
            pollAbortRef.current = null;
          }
        }
      };

      void runPoll();
    },
    [loadInbox, showNotice]
  );

  const loadAll = useCallback(
    async (silent = false) => {
      if (silent) setRefreshing(true);
      setErrorMsg("");
      try {
        await Promise.all([
          loadSuperOverview(),
          loadInbox(),
          queryClient.invalidateQueries({ queryKey: ["notebook"] }),
        ]);
        try {
          const st = await apiFetch<BatchSummarizeStatus>("/api/v1/inbox/summarize-batch");
          if (st.running) {
            startBatchPolling(st);
          } else {
            setBatchStatus(null);
          }
        } catch {
          // ignore if batch summarize is not configured
        }
      } catch (err) {
        setErrorMsg(err instanceof Error ? err.message : "加载收件箱失败");
      } finally {
        setRefreshing(false);
      }
    },
    [loadInbox, loadSuperOverview, queryClient, startBatchPolling]
  );

  useEffect(() => {
    void loadAll(false);
    void loadWorkers();
    return () => {
      pollAbortRef.current?.abort();
      pollAbortRef.current = null;
    };
  }, [loadAll, loadWorkers]);

  const handlePollFeishu = async () => {
    if (pollingFeishu) return;
    setPollingFeishu(true);
    setErrorMsg("");
    setNotice("");
    try {
      const data = await apiFetch<{
        poll?: {
          chats_scanned?: number;
          fetched?: number;
          evaluated?: number;
          recorded?: number;
          errors?: string[];
        };
        items?: InboxItem[];
      }>("/api/v1/inbox/poll", { method: "POST" });
      if (Array.isArray(data.items)) {
        queryClient.setQueryData<InboxItem[]>(["inbox"], data.items);
      } else {
        await loadInbox();
      }
      const p = data.poll;
      if (p) {
        const base = `已扫描 ${p.chats_scanned ?? 0} 个群，拉取 ${p.fetched ?? 0} 条消息，命中入箱 ${p.recorded ?? 0} 条`;
        showNotice(p.errors && p.errors.length > 0 ? `${base}（部分异常：${p.errors[0]}）` : base);
      }
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "拉取飞书消息失败");
    } finally {
      setPollingFeishu(false);
    }
  };

  const handleBatchSummarize = async () => {
    if (batchStatus?.running) return;
    setErrorMsg("");
    setNotice("");
    try {
      const st = await apiFetch<BatchSummarizeStatus>("/api/v1/inbox/summarize-batch", {
        method: "POST",
        body: JSON.stringify({ force: false, limit: 60 }),
      });
      if (!st.running && st.total === 0) {
        showNotice("当前收件箱全部消息均已完成 AI 标题与摘要提炼。");
        setBatchStatus(null);
        return;
      }
      startBatchPolling(st);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "启动批量 AI 提炼失败");
    }
  };

  const handlePickDecision = async (card: DecisionCard, optionLabel: string) => {
    setErrorMsg("");
    try {
      const updated = await apiFetch<DecisionCard>(
        `/api/v1/decisions/${encodeURIComponent(card.id)}/pick`,
        {
          method: "POST",
          body: JSON.stringify({ option: optionLabel, surface: "web" }),
        }
      );
      setResolvedDecisions((prev) => [updated, ...prev.filter((c) => c.id !== updated.id)]);
      queryClient.setQueryData<NotebookSnapshot>(["notebook"], (prev) =>
        prev
          ? {
              ...prev,
              pending_decisions: (prev.pending_decisions ?? []).filter((c) => c.id !== card.id),
            }
          : prev
      );
      if (quotingCard?.id === card.id) {
        setQuotingCard(null);
        setQuoteText("");
      }
      showNotice(`已确认决策「${card.title || "待决事项"}」：${optionLabel}`);
      void queryClient.invalidateQueries({ queryKey: ["notebook"] });
      await loadSuperOverview();
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "提交决策失败");
    }
  };

  const handleDismissDecision = async (card: DecisionCard) => {
    setErrorMsg("");
    try {
      const updated = await apiFetch<DecisionCard>(
        `/api/v1/decisions/${encodeURIComponent(card.id)}/dismiss`,
        { method: "POST" }
      );
      setResolvedDecisions((prev) => [updated, ...prev.filter((c) => c.id !== updated.id)]);
      queryClient.setQueryData<NotebookSnapshot>(["notebook"], (prev) =>
        prev
          ? {
              ...prev,
              pending_decisions: (prev.pending_decisions ?? []).filter((c) => c.id !== card.id),
            }
          : prev
      );
      if (quotingCard?.id === card.id) {
        setQuotingCard(null);
        setQuoteText("");
      }
      showNotice(`已忽略决策卡「${card.title || "待决事项"}」`);
      void queryClient.invalidateQueries({ queryKey: ["notebook"] });
      await loadSuperOverview();
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "忽略决策卡失败");
    }
  };

  const handleSubmitQuoteReply = async () => {
    if (!quotingCard || !quoteText.trim() || submittingQuote) return;
    setSubmittingQuote(true);
    setErrorMsg("");
    try {
      const updated = await apiFetch<DecisionCard>(
        `/api/v1/decisions/${encodeURIComponent(quotingCard.id)}/pick`,
        {
          method: "POST",
          body: JSON.stringify({ option: "", note: quoteText.trim(), surface: "web" }),
        }
      );
      setResolvedDecisions((prev) => [updated, ...prev.filter((c) => c.id !== updated.id)]);
      const quotedID = quotingCard.id;
      queryClient.setQueryData<NotebookSnapshot>(["notebook"], (prev) =>
        prev
          ? {
              ...prev,
              pending_decisions: (prev.pending_decisions ?? []).filter((c) => c.id !== quotedID),
            }
          : prev
      );
      showNotice(`已提交自定义决策指令：「${quotingCard.title || "待决事项"}」`);
      setQuotingCard(null);
      setQuoteText("");
      void queryClient.invalidateQueries({ queryKey: ["notebook"] });
      await loadSuperOverview();
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "提交自定义回复失败");
    } finally {
      setSubmittingQuote(false);
    }
  };

  const handleDispatchInbox = async (item: InboxItem, workerName?: string) => {
    if (dispatchingID) return;
    const requestedWorker = (workerName !== undefined ? workerName : dispatchWorker).trim();
    setDispatchingID(item.id);
    setErrorMsg("");
    try {
      let evalRes: RoutingEvalResult | null = null;
      try {
        evalRes = await api.evaluateRouting({
          surface: "feishu_alert",
          explicit_engine: requestedWorker || undefined,
          prompt_text: `${item.title || ""}\n${item.summary || ""}`,
          available_engines: workers.length > 0 ? workers.map((w) => w.name) : undefined,
        });
      } catch {
        // Proceed if preflight evaluation is transiently unavailable; backend still enforces compliance.
      }
      if (evalRes?.guard_action === "block") {
        setErrorMsg(
          evalRes.guard_message ||
            `合规护栏拦截：无法使用 ${requestedWorker || "当前引擎"} 派发飞书告警，请先切换为企业合规引擎`
        );
        return;
      }
      const chosenWorker =
        requestedWorker || evalRes?.recommended_engine || undefined;
      const created = await apiFetch<Session>(
        `/api/v1/inbox/${encodeURIComponent(item.id)}/dispatch`,
        {
          method: "POST",
          body: JSON.stringify({ worker: chosenWorker }),
        }
      );
      queryClient.setQueryData<InboxItem[]>(["inbox"], (prev) =>
        Array.isArray(prev)
          ? prev.map((it) => (it.id === item.id ? { ...it, linked_session_id: created.id } : it))
          : prev
      );
      void queryClient.invalidateQueries({ queryKey: ["inbox"] });
      onOpenSession(created.id);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "派发处理失败");
    } finally {
      setDispatchingID("");
    }
  };

  const handleSummarizeItem = async (item: InboxItem) => {
    if (summarizingID) return;
    setSummarizingID(item.id);
    setErrorMsg("");
    try {
      const updated = await apiFetch<InboxItem>(
        `/api/v1/inbox/${encodeURIComponent(item.id)}/summarize`,
        { method: "POST" }
      );
      queryClient.setQueryData<InboxItem[]>(["inbox"], (prev) =>
        Array.isArray(prev) ? prev.map((it) => (it.id === item.id ? updated : it)) : prev
      );
      showNotice(`已提炼精准标题与摘要：${updated.title}`);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "AI 摘要提炼失败");
    } finally {
      setSummarizingID("");
    }
  };

  const handleSaveInboxAsTodo = async (it: InboxItem) => {
    if (savingTodoID) return;
    setSavingTodoID(it.id);
    setErrorMsg("");
    try {
      await api.createTodo({
        title: it.title || it.summary || "收件箱待跟进事项",
        notes: it.summary || it.raw_content || "",
        priority: it.level === "P0" || it.level === "P1" ? "high" : "normal",
        source_type: "inbox",
        source_ref: it.id,
        source_label: `收件箱 · ${it.level || "告警"}`,
      });
      void queryClient.invalidateQueries({ queryKey: ["notebook"] });
      showNotice(`✅ 已将「${it.title || "该告警"}」加入「我的待办」`);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "加入待办失败");
    } finally {
      setSavingTodoID("");
    }
  };

  const handleDismissInbox = async (item: InboxItem) => {
    if (dismissingID || batchDismissing) return;
    setDismissingID(item.id);
    setErrorMsg("");
    try {
      await apiFetch(`/api/v1/inbox/${encodeURIComponent(item.id)}`, {
        method: "DELETE",
      });
      queryClient.setQueryData<InboxItem[]>(["inbox"], (prev) =>
        Array.isArray(prev) ? prev.filter((it) => it.id !== item.id) : prev
      );
      void queryClient.invalidateQueries({ queryKey: ["inbox"] });
      setSelectedInboxIDs((prev) => {
        if (!prev.has(item.id)) return prev;
        const next = new Set(prev);
        next.delete(item.id);
        return next;
      });
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "忽略消息失败");
    } finally {
      setDismissingID("");
    }
  };

  // Share exact same pending-decision and pending-inbox definition as AppShell's red badge.
  const pendingDecisions = useMemo(
    () => (notebookQuery.data?.pending_decisions ?? []).filter((d) => d.state === "pending"),
    [notebookQuery.data]
  );

  const pendingInbox = useMemo(
    () => inboxItems.filter((it) => it.level !== "ignore" && !it.linked_session_id),
    [inboxItems]
  );

  useEffect(() => {
    if (initializedTabRef.current || !inboxQuery.isFetched || !notebookQuery.isFetched) {
      return;
    }
    initializedTabRef.current = true;
    if (!userPickedTabRef.current && pendingDecisions.length + pendingInbox.length > 0) {
      setActiveTab("pending");
    }
  }, [
    inboxQuery.isFetched,
    notebookQuery.isFetched,
    pendingDecisions.length,
    pendingInbox.length,
  ]);

  const highUrgencyInbox = useMemo(
    () => inboxItems.filter((it) => it.level === "P0" || it.level === "P1"),
    [inboxItems]
  );

  const handledInbox = useMemo(
    () => inboxItems.filter((it) => Boolean(it.linked_session_id)),
    [inboxItems]
  );

  const visibleInbox = useMemo(() => {
    if (activeTab === "pending") return pendingInbox;
    if (activeTab === "alerts") return highUrgencyInbox;
    if (activeTab === "handled") return handledInbox;
    if (activeTab === "decisions") return [];
    return inboxItems;
  }, [activeTab, handledInbox, highUrgencyInbox, inboxItems, pendingInbox]);

  const visibleInboxIDSet = useMemo(
    () => new Set(visibleInbox.map((it) => it.id)),
    [visibleInbox]
  );

  const selectedVisibleIDs = useMemo(
    () => visibleInbox.filter((it) => selectedInboxIDs.has(it.id)).map((it) => it.id),
    [visibleInbox, selectedInboxIDs]
  );

  const allVisibleSelected =
    visibleInbox.length > 0 && selectedVisibleIDs.length === visibleInbox.length;

  useEffect(() => {
    setConfirmIgnoreAll(false);
    setSelectedInboxIDs((prev) => {
      if (prev.size === 0) return prev;
      let changed = false;
      const next = new Set<string>();
      for (const id of prev) {
        if (visibleInboxIDSet.has(id)) {
          next.add(id);
        } else {
          changed = true;
        }
      }
      return changed ? next : prev;
    });
  }, [activeTab, visibleInboxIDSet]);

  const toggleSelectInboxItem = (id: string) => {
    setConfirmIgnoreAll(false);
    setSelectedInboxIDs((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const handleToggleSelectAll = () => {
    setConfirmIgnoreAll(false);
    if (allVisibleSelected) {
      setSelectedInboxIDs(new Set());
    } else {
      setSelectedInboxIDs(new Set(visibleInbox.map((it) => it.id)));
    }
  };

  const handleDismissSelected = async () => {
    if (batchDismissing || selectedVisibleIDs.length === 0) return;
    setBatchDismissing(true);
    setConfirmIgnoreAll(false);
    setErrorMsg("");
    try {
      const res = await api.dismissInboxBatch({ ids: selectedVisibleIDs });
      const dismissedSet = new Set(selectedVisibleIDs);
      queryClient.setQueryData<InboxItem[]>(["inbox"], (prev) =>
        Array.isArray(prev) ? prev.filter((it) => !dismissedSet.has(it.id)) : prev
      );
      setSelectedInboxIDs(new Set());
      showNotice(`已批量忽略 ${res.dismissed || selectedVisibleIDs.length} 条收件箱消息`);
      await loadInbox().catch(() => {});
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "批量忽略消息失败");
    } finally {
      setBatchDismissing(false);
    }
  };

  const handleDismissAllVisible = async () => {
    if (batchDismissing || visibleInbox.length === 0) return;
    setBatchDismissing(true);
    setConfirmIgnoreAll(false);
    setErrorMsg("");
    try {
      const isAllTab = activeTab === "all";
      const ids = visibleInbox.map((it) => it.id);
      const res = isAllTab
        ? await api.dismissInboxBatch({ all: true })
        : await api.dismissInboxBatch({ ids });
      if (isAllTab) {
        queryClient.setQueryData<InboxItem[]>(["inbox"], []);
      } else {
        const dismissedSet = new Set(ids);
        queryClient.setQueryData<InboxItem[]>(["inbox"], (prev) =>
          Array.isArray(prev) ? prev.filter((it) => !dismissedSet.has(it.id)) : prev
        );
      }
      setSelectedInboxIDs(new Set());
      showNotice(
        isAllTab
          ? `已一键忽略全部 ${res.dismissed || ids.length} 条收件箱消息`
          : `已一键忽略当前分类 ${res.dismissed || ids.length} 条收件箱消息`
      );
      await loadInbox().catch(() => {});
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "一键忽略失败");
    } finally {
      setBatchDismissing(false);
    }
  };

  const showDecisionsSection =
    activeTab === "pending" || activeTab === "all" || activeTab === "decisions";
  const showInboxSection =
    activeTab === "pending" ||
    activeTab === "all" ||
    activeTab === "alerts" ||
    activeTab === "handled";

  const batchProgressPct = useMemo(() => {
    if (!batchStatus || batchStatus.total <= 0) return 0;
    return Math.min(100, Math.round((batchStatus.done / batchStatus.total) * 100));
  }, [batchStatus]);

  const workerNames = useMemo(() => {
    const names = workers.map((w) => w.name);
    return names.length > 0 ? names : ["claude", "codex", "gemini", "agy", "deepseek", "pi"];
  }, [workers]);

  return (
    <div className="ax-page">
      <header className="ax-page-header">
        <div style={{ minWidth: 0 }}>
          <h2 className="ax-page-title">收件箱与分诊中心</h2>
          <p className="ax-page-subtitle">
            聚合 Super 待拍板决策卡与飞书监听群告警（P0 / P1 / P2），一键审批或派发给智能体处理。
          </p>
        </div>

        <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
          <button
            type="button"
            className="ax-btn ax-btn-primary ax-btn-sm"
            disabled={pollingFeishu}
            onClick={() => void handlePollFeishu()}
          >
            <RefreshCw size={13} className={pollingFeishu ? "spin" : ""} />
            <span>{pollingFeishu ? "拉取中..." : "拉取飞书"}</span>
          </button>

          <button
            type="button"
            className="ax-btn ax-btn-sm"
            disabled={Boolean(batchStatus?.running) || inboxItems.length === 0}
            onClick={() => void handleBatchSummarize()}
            title="使用辅助总结模型为收件箱消息批量生成精准标题与摘要"
          >
            {batchStatus?.running ? (
              <Loader2 size={13} className="spin" />
            ) : (
              <Sparkles size={13} />
            )}
            <span>
              {batchStatus?.running
                ? `提炼中 ${batchStatus.done}/${batchStatus.total}`
                : "批量 AI 提炼"}
            </span>
          </button>

          <button
            type="button"
            className="ax-btn ax-btn-sm"
            disabled={refreshing || loading}
            onClick={() => void loadAll(true)}
            title="刷新决策卡与收件箱"
          >
            <RefreshCw size={13} className={refreshing ? "spin" : ""} />
            <span>刷新</span>
          </button>
        </div>
      </header>

      <div className="ax-page-scroll">
        <div
          style={{
            maxWidth: 960,
            margin: "0 auto",
            display: "flex",
            flexDirection: "column",
            gap: 16,
            minWidth: 0,
          }}
        >
          {/* Filter Tabs */}
          <div
            style={{
              display: "flex",
              alignItems: "center",
              justifyContent: "space-between",
              gap: 10,
              flexWrap: "wrap",
            }}
          >
            <div className="ax-segmented ax-segmented-scroll">
              {(
                [
                  ["pending", `待处理 (${pendingDecisions.length + pendingInbox.length})`],
                  ["all", `全部 (${pendingDecisions.length + inboxItems.length})`],
                  ["decisions", `待拍板决策 (${pendingDecisions.length})`],
                  ["alerts", `飞书告警 P0/P1 (${highUrgencyInbox.length})`],
                  ["handled", `已处理 (${handledInbox.length + resolvedDecisions.length})`],
                ] as const
              ).map(([tabKey, label]) => (
                <button
                  key={tabKey}
                  type="button"
                  className={`ax-segmented-btn ${activeTab === tabKey ? "is-active" : ""}`}
                  onClick={() => {
                    userPickedTabRef.current = true;
                    setActiveTab(tabKey);
                  }}
                >
                  {label}
                </button>
              ))}
            </div>

            {workerNames.length > 0 && (
              <div
                style={{
                  display: "inline-flex",
                  alignItems: "center",
                  gap: 6,
                  fontSize: 12,
                  color: "var(--muted)",
                }}
              >
                <span>默认派发引擎：</span>
                <SelectMenu
                  value={dispatchWorker}
                  variant="compact"
                  align="right"
                  ariaLabel="默认派发引擎"
                  menuTitle="选择默认派发引擎"
                  minMenuWidth={180}
                  options={workerNames.map((name) => ({
                    value: name,
                    label: name,
                    dotClass: `w-${name}`,
                  }))}
                  onChange={setDispatchWorker}
                />
              </div>
            )}
          </div>

          {/* Live Progress Bar for Batch AI Summarization */}
          {batchStatus?.running && (
            <div className="ax-card" style={{ padding: "12px 16px" }}>
              <div
                style={{
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "space-between",
                  gap: 8,
                  marginBottom: 8,
                  flexWrap: "wrap",
                }}
              >
                <span
                  style={{
                    display: "inline-flex",
                    alignItems: "center",
                    gap: 6,
                    fontSize: 13,
                    fontWeight: 600,
                    color: "var(--text-strong)",
                  }}
                >
                  <Loader2 size={14} className="spin" />
                  <span>正在批量 AI 提炼标题与摘要</span>
                </span>
                <span className="ax-mono" style={{ fontSize: 12, color: "var(--muted)" }}>
                  {batchStatus.done} / {batchStatus.total} ({batchProgressPct}%) · 更新{" "}
                  {batchStatus.updated}
                  {batchStatus.failed > 0 ? ` · 失败 ${batchStatus.failed}` : ""}
                </span>
              </div>
              <div
                style={{
                  width: "100%",
                  height: 6,
                  borderRadius: 999,
                  background: "var(--surface-elev)",
                  overflow: "hidden",
                }}
              >
                <div
                  style={{
                    width: `${batchProgressPct}%`,
                    height: "100%",
                    borderRadius: 999,
                    background: "var(--accent)",
                    transition: "width 0.25s ease",
                  }}
                />
              </div>
              {batchStatus.current_title && (
                <div
                  style={{
                    marginTop: 6,
                    fontSize: 12,
                    color: "var(--muted)",
                    overflow: "hidden",
                    textOverflow: "ellipsis",
                    whiteSpace: "nowrap",
                  }}
                >
                  正在处理：{batchStatus.current_title}
                </div>
              )}
            </div>
          )}

          {/* Feedback Banners */}
          {notice && (
            <div className="feishu-toast" style={{ justifyContent: "space-between" }}>
              <span style={{ display: "inline-flex", alignItems: "center", gap: 6, minWidth: 0 }}>
                <CheckCircle2 size={14} style={{ flexShrink: 0 }} />
                <span style={{ wordBreak: "break-word" }}>{notice}</span>
              </span>
              <button
                type="button"
                className="ax-icon-btn"
                style={{ width: 24, height: 24 }}
                onClick={() => setNotice("")}
                aria-label="关闭提示"
              >
                <X size={13} />
              </button>
            </div>
          )}

          {errorMsg && (
            <div
              className="ax-card"
              style={{
                padding: "10px 14px",
                borderColor: "rgba(220, 38, 38, 0.35)",
                background: "var(--red-soft)",
                color: "var(--red)",
                fontSize: 13,
                display: "flex",
                alignItems: "center",
                justifyContent: "space-between",
                gap: 8,
              }}
            >
              <span style={{ display: "inline-flex", alignItems: "center", gap: 6 }}>
                <AlertTriangle size={14} style={{ flexShrink: 0 }} />
                <span>{errorMsg}</span>
              </span>
              <button
                type="button"
                className="ax-icon-btn"
                style={{ width: 24, height: 24, color: "var(--red)" }}
                onClick={() => setErrorMsg("")}
                aria-label="关闭错误提示"
              >
                <X size={13} />
              </button>
            </div>
          )}

          {loading ? (
            <div className="empty-card">
              <Loader2 size={22} className="spin" />
              <p>正在加载待拍板决策与飞书收件箱...</p>
            </div>
          ) : (
            <>
              {/* Section 1: Pending Super Decision Cards */}
              {showDecisionsSection && (activeTab === "decisions" || pendingDecisions.length > 0) && (
                <section style={{ display: "flex", flexDirection: "column", gap: 10, minWidth: 0 }}>
                  <div
                    style={{
                      display: "flex",
                      alignItems: "center",
                      justifyContent: "space-between",
                      gap: 8,
                      flexWrap: "wrap",
                    }}
                  >
                    <div
                      style={{
                        display: "inline-flex",
                        alignItems: "center",
                        gap: 8,
                        fontSize: 13.5,
                        fontWeight: 600,
                        color: "var(--text-strong)",
                      }}
                    >
                      <Zap size={14} style={{ color: "var(--amber)" }} />
                      <span>待拍板决策卡</span>
                      <span
                        className="ax-badge ax-badge-general"
                        style={{ fontFamily: "var(--mono)" }}
                      >
                        {pendingDecisions.length}
                      </span>
                    </div>

                    {superOverview?.session?.id && (
                      <button
                        type="button"
                        className="ax-btn ax-btn-sm"
                        onClick={() => onOpenSession(superOverview.session.id)}
                      >
                        <span>打开 Super 主控会话</span>
                        <ExternalLink size={12} />
                      </button>
                    )}
                  </div>

                  {pendingDecisions.length === 0 ? (
                    activeTab === "decisions" ? (
                      <div className="empty-card">
                        <CheckCircle2 size={24} />
                        <h3>当前没有待拍板的决策卡</h3>
                        <p>Super 大脑或子专家遇到需要你确认的方案分叉时，会第一时间呈现在这里。</p>
                      </div>
                    ) : null
                  ) : (
                    <div className="cards-grid">
                      {pendingDecisions.map((card) => (
                        <div
                          key={card.id}
                          style={{ display: "flex", flexDirection: "column", gap: 8, minWidth: 0 }}
                        >
                          <DecisionCardView
                            card={card}
                            onPick={handlePickDecision}
                            onQuote={(c) => {
                              setQuotingCard(c);
                              setQuoteText("");
                            }}
                            onDismiss={handleDismissDecision}
                          />

                          {quotingCard?.id === card.id && (
                            <div
                              className="ax-card"
                              style={{
                                padding: "12px 14px",
                                display: "flex",
                                flexDirection: "column",
                                gap: 8,
                                borderColor: "var(--accent)",
                              }}
                            >
                              <div
                                style={{
                                  display: "flex",
                                  alignItems: "center",
                                  justifyContent: "space-between",
                                  fontSize: 12,
                                  color: "var(--muted)",
                                }}
                              >
                                <span>引用「{card.title || "待决事项"}」补充自定义指令</span>
                                <button
                                  type="button"
                                  className="ax-icon-btn"
                                  style={{ width: 22, height: 22 }}
                                  onClick={() => {
                                    setQuotingCard(null);
                                    setQuoteText("");
                                  }}
                                >
                                  <X size={12} />
                                </button>
                              </div>
                              <textarea
                                className="ax-textarea"
                                rows={2}
                                placeholder="输入你的补充指示或自定义方案..."
                                value={quoteText}
                                onChange={(e) => setQuoteText(e.target.value)}
                              />
                              <div
                                style={{
                                  display: "flex",
                                  alignItems: "center",
                                  justifyContent: "space-between",
                                  gap: 8,
                                  flexWrap: "wrap",
                                }}
                              >
                                {card.session_id && (
                                  <button
                                    type="button"
                                    className="ax-btn ax-btn-sm"
                                    onClick={() => onOpenSession(card.session_id)}
                                  >
                                    <ExternalLink size={12} />
                                    <span>前往所在会话</span>
                                  </button>
                                )}
                                <div style={{ display: "flex", gap: 6, marginLeft: "auto" }}>
                                  <button
                                    type="button"
                                    className="ax-btn ax-btn-sm"
                                    onClick={() => {
                                      setQuotingCard(null);
                                      setQuoteText("");
                                    }}
                                  >
                                    取消
                                  </button>
                                  <button
                                    type="button"
                                    className="ax-btn ax-btn-primary ax-btn-sm"
                                    disabled={!quoteText.trim() || submittingQuote}
                                    onClick={() => void handleSubmitQuoteReply()}
                                  >
                                    {submittingQuote ? (
                                      <Loader2 size={12} className="spin" />
                                    ) : (
                                      <Send size={12} />
                                    )}
                                    <span>提交自定义回复</span>
                                  </button>
                                </div>
                              </div>
                            </div>
                          )}
                        </div>
                      ))}
                    </div>
                  )}
                </section>
              )}

              {/* Handled Decisions in "已处理" tab */}
              {activeTab === "handled" && resolvedDecisions.length > 0 && (
                <section style={{ display: "flex", flexDirection: "column", gap: 10, minWidth: 0 }}>
                  <div
                    style={{
                      display: "inline-flex",
                      alignItems: "center",
                      gap: 8,
                      fontSize: 13.5,
                      fontWeight: 600,
                      color: "var(--text-strong)",
                    }}
                  >
                    <CheckCircle2 size={14} style={{ color: "var(--emerald)" }} />
                    <span>本次已处理决策 ({resolvedDecisions.length})</span>
                  </div>
                  <div className="cards-grid">
                    {resolvedDecisions.map((card) => (
                      <DecisionCardView
                        key={card.id}
                        card={card}
                        onPick={handlePickDecision}
                        onQuote={() => {}}
                        onDismiss={handleDismissDecision}
                      />
                    ))}
                  </div>
                </section>
              )}

              {/* Section 2: Feishu Monitored Inbox Items */}
              {showInboxSection && (
                <section style={{ display: "flex", flexDirection: "column", gap: 10, minWidth: 0 }}>
                  <div
                    style={{
                      display: "flex",
                      alignItems: "center",
                      justifyContent: "space-between",
                      gap: 8,
                      flexWrap: "wrap",
                    }}
                  >
                    <div
                      style={{
                        display: "inline-flex",
                        alignItems: "center",
                        gap: 8,
                        fontSize: 13.5,
                        fontWeight: 600,
                        color: "var(--text-strong)",
                      }}
                    >
                      <Inbox size={14} />
                      <span>
                        {activeTab === "pending"
                          ? "待处理 / 未派发飞书消息"
                          : activeTab === "alerts"
                          ? "飞书高优告警（P0 / P1）"
                          : activeTab === "handled"
                          ? "已派发处理的飞书消息"
                          : "飞书监控收件箱"}
                      </span>
                      <span
                        className="ax-badge ax-badge-general"
                        style={{ fontFamily: "var(--mono)" }}
                      >
                        {visibleInbox.length}
                      </span>
                    </div>

                    <div className="ax-inbox-batch-bar">
                      {visibleInbox.length > 0 && (
                        <>
                          <button
                            type="button"
                            className={`ax-btn ax-btn-sm ${allVisibleSelected ? "ax-btn-subtle-active" : ""}`}
                            disabled={batchDismissing}
                            onClick={handleToggleSelectAll}
                            title={allVisibleSelected ? "取消全选当前列表" : "全选当前列表"}
                          >
                            {allVisibleSelected ? <CheckSquare size={13} /> : <Square size={13} />}
                            <span>
                              {selectedVisibleIDs.length > 0
                                ? `已选 ${selectedVisibleIDs.length}/${visibleInbox.length}`
                                : "全选"}
                            </span>
                          </button>

                          {selectedVisibleIDs.length > 0 && (
                            <>
                              <button
                                type="button"
                                className="ax-btn ax-btn-danger ax-btn-sm"
                                disabled={batchDismissing}
                                onClick={() => void handleDismissSelected()}
                                title="忽略所有已选中的消息（后续轮询不再重复出现）"
                              >
                                {batchDismissing ? (
                                  <Loader2 size={12} className="spin" />
                                ) : (
                                  <Trash2 size={12} />
                                )}
                                <span>忽略选中 ({selectedVisibleIDs.length})</span>
                              </button>

                              <button
                                type="button"
                                className="ax-btn ax-btn-sm"
                                disabled={batchDismissing}
                                onClick={() => setSelectedInboxIDs(new Set())}
                              >
                                <span>取消选择</span>
                              </button>
                            </>
                          )}

                          {confirmIgnoreAll ? (
                            <div className="ax-inbox-confirm-group">
                              <button
                                type="button"
                                className="ax-btn ax-btn-danger ax-btn-sm"
                                disabled={batchDismissing}
                                onClick={() => void handleDismissAllVisible()}
                              >
                                {batchDismissing ? (
                                  <Loader2 size={12} className="spin" />
                                ) : (
                                  <Trash2 size={12} />
                                )}
                                <span>
                                  {activeTab === "all"
                                    ? "确认一键忽略全部"
                                    : `确认忽略当前 ${visibleInbox.length} 条`}
                                </span>
                              </button>
                              <button
                                type="button"
                                className="ax-btn ax-btn-sm"
                                disabled={batchDismissing}
                                onClick={() => setConfirmIgnoreAll(false)}
                              >
                                <span>取消</span>
                              </button>
                            </div>
                          ) : (
                            <button
                              type="button"
                              className="ax-btn ax-btn-sm"
                              style={{ color: "var(--muted)" }}
                              disabled={batchDismissing}
                              onClick={() => setConfirmIgnoreAll(true)}
                              title={
                                activeTab === "all"
                                  ? "一键忽略收件箱全部消息（后续轮询不再重复出现）"
                                  : "一键忽略当前分类下的全部消息"
                              }
                            >
                              <Trash2 size={12} />
                              <span>一键忽略</span>
                            </button>
                          )}
                        </>
                      )}

                      {superOverview?.session?.id && pendingDecisions.length === 0 && (
                        <button
                          type="button"
                          className="ax-btn ax-btn-sm"
                          onClick={() => onOpenSession(superOverview.session.id)}
                        >
                          <span>打开 Super 主控会话</span>
                          <ExternalLink size={12} />
                        </button>
                      )}
                    </div>
                  </div>

                  {visibleInbox.length === 0 ? (
                    (activeTab === "handled" && resolvedDecisions.length > 0) ||
                    (activeTab === "pending" && pendingDecisions.length > 0) ? null : (
                      <div className="empty-card">
                        {activeTab === "pending" ? (
                          <CheckCircle2 size={26} style={{ color: "var(--emerald)" }} />
                        ) : (
                          <Inbox size={26} />
                        )}
                        <h3>
                          {activeTab === "pending"
                            ? "全部待处理事项已清零"
                            : activeTab === "alerts"
                            ? "暂无 P0 / P1 高优告警"
                            : activeTab === "handled"
                            ? "暂无已处理记录"
                            : "暂无待处理的飞书收件箱消息"}
                        </h3>
                        <p>
                          {activeTab === "pending"
                            ? "当前没有未派发的飞书告警或待拍板决策卡，可切换到「全部」或「已处理」查看历史记录。"
                            : activeTab === "alerts"
                            ? "目前监听群中未出现紧急 P0/P1 告警，可切回「全部」查看常规 P2 消息。"
                            : activeTab === "handled"
                            ? "派发处理飞书消息或拍板决策卡后，可在此快速回顾并打开关联会话。"
                            : "点击右上角「拉取飞书」即可立即扫描已配置的监听群消息。"}
                        </p>
                      </div>
                    )
                  ) : (
                    <div className="cards-grid">
                      {visibleInbox.map((it) => {
                        const isDispatching = dispatchingID === it.id;
                        const isSummarizing = summarizingID === it.id;
                        const isDismissing = dismissingID === it.id;
                        const isSelected = selectedInboxIDs.has(it.id);
                        const levelCls = it.level.toLowerCase();

                        return (
                          <article
                            key={it.id}
                            className={`ax-card ax-inbox-card ${isSelected ? "is-selected" : ""}`}
                            style={{
                              display: "flex",
                              flexDirection: "column",
                              gap: 10,
                              minWidth: 0,
                              overflow: "hidden",
                            }}
                          >
                            {/* Top Row: Clean Hierarchy — Select + Priority + Full Title, Meta on Right/Wrap */}
                            <div className="ax-inbox-card-head">
                              <div className="ax-inbox-card-title-row">
                                <button
                                  type="button"
                                  role="checkbox"
                                  aria-checked={isSelected}
                                  aria-label={`选择消息：${it.title || it.id}`}
                                  className={`ax-inbox-checkbox ${isSelected ? "is-checked" : ""}`}
                                  disabled={batchDismissing}
                                  onClick={() => toggleSelectInboxItem(it.id)}
                                  title={isSelected ? "取消勾选" : "勾选用于批量忽略"}
                                >
                                  {isSelected && <Check size={11} strokeWidth={3} />}
                                </button>
                                <span className={`level-badge ${levelCls}`}>{it.level}</span>
                                <strong className="ax-inbox-card-title" title={it.title}>
                                  {it.title}
                                </strong>
                              </div>
                              <div className="ax-inbox-card-meta">
                                {it.zone && <ComplianceBadge tier={it.zone} compact />}
                                {it.ai_summarized && (
                                  <span
                                    className="ax-badge ax-badge-general"
                                    title="已由辅助总结模型提炼精准标题与摘要"
                                  >
                                    <Sparkles size={10} />
                                    <span>AI 摘要</span>
                                  </span>
                                )}
                                {it.linked_session_id && (
                                  <span className="ax-badge ax-badge-corp">
                                    <CheckCircle2 size={10} />
                                    <span>已派发</span>
                                  </span>
                                )}
                                <span className="ax-inbox-card-time">
                                  {formatShortTime(it.created_at)}
                                </span>
                              </div>
                            </div>

                            {/* Summary */}
                            <p className="inbox-body" style={{ margin: 0 }}>
                              {it.summary || it.raw_content || "（无正文摘要）"}
                            </p>

                            {/* Optional Suggested Actions */}
                            {it.suggested_actions && it.suggested_actions.length > 0 && (
                              <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
                                {it.suggested_actions.slice(0, 4).map((act, idx) => (
                                  <span
                                    key={idx}
                                    style={{
                                      fontSize: 11.5,
                                      padding: "2px 8px",
                                      borderRadius: 6,
                                      background: "var(--surface-elev)",
                                      border: "1px solid var(--border)",
                                      color: "var(--text-secondary)",
                                    }}
                                  >
                                    {act}
                                  </span>
                                ))}
                              </div>
                            )}

                            {/* Raw Snippet Toggle */}
                            {it.raw_content && it.raw_content.trim() !== it.summary.trim() && (
                              <details className="inbox-raw-details">
                                <summary>查看原始飞书消息</summary>
                                <pre
                                  className="inbox-raw-pre"
                                  style={{
                                    whiteSpace: "pre-wrap",
                                    wordBreak: "break-word",
                                    overflowX: "auto",
                                  }}
                                >
                                  {it.raw_content}
                                </pre>
                              </details>
                            )}

                            {/* Actions Row */}
                            <div
                              style={{
                                display: "flex",
                                alignItems: "center",
                                gap: 8,
                                flexWrap: "wrap",
                                paddingTop: 4,
                                borderTop: "1px solid var(--border)",
                              }}
                            >
                              {it.linked_session_id ? (
                                <button
                                  type="button"
                                  className="ax-btn ax-btn-primary ax-btn-sm"
                                  onClick={() => onOpenSession(it.linked_session_id!)}
                                >
                                  <ExternalLink size={12} />
                                  <span>打开关联会话</span>
                                </button>
                              ) : (
                                <button
                                  type="button"
                                  className="ax-btn ax-btn-primary ax-btn-sm"
                                  disabled={Boolean(dispatchingID)}
                                  onClick={() => void handleDispatchInbox(it, dispatchWorker)}
                                >
                                  {isDispatching ? (
                                    <Loader2 size={12} className="spin" />
                                  ) : (
                                    <Zap size={12} />
                                  )}
                                  <span>
                                    {isDispatching ? "派发中..." : `⚡ 派发处理 (${dispatchWorker})`}
                                  </span>
                                </button>
                              )}

                              <button
                                type="button"
                                className="ax-btn ax-btn-sm"
                                disabled={Boolean(summarizingID)}
                                onClick={() => void handleSummarizeItem(it)}
                                title="使用辅助总结模型重新提炼标题与摘要"
                              >
                                {isSummarizing ? (
                                  <Loader2 size={12} className="spin" />
                                ) : (
                                  <Sparkles size={12} />
                                )}
                                <span>{isSummarizing ? "提炼中..." : "AI 提炼摘要"}</span>
                              </button>

                              <button
                                type="button"
                                className="ax-btn ax-btn-sm"
                                disabled={Boolean(savingTodoID)}
                                onClick={() => void handleSaveInboxAsTodo(it)}
                                title="记录到「我的待办」轻看板，不启动 AI 自动执行"
                              >
                                {savingTodoID === it.id ? (
                                  <Loader2 size={12} className="spin" />
                                ) : (
                                  <CheckSquare size={12} />
                                )}
                                <span>{savingTodoID === it.id ? "记录中..." : "记为待办"}</span>
                              </button>

                              <button
                                type="button"
                                className="ax-btn ax-btn-sm"
                                style={{ marginLeft: "auto", color: "var(--muted)" }}
                                disabled={isDismissing || batchDismissing}
                                onClick={() => void handleDismissInbox(it)}
                                title="忽略此消息（后续轮询不再重复出现）"
                              >
                                {isDismissing ? (
                                  <Loader2 size={12} className="spin" />
                                ) : (
                                  <Trash2 size={12} />
                                )}
                                <span>{isDismissing ? "处理中..." : "忽略"}</span>
                              </button>
                            </div>
                          </article>
                        );
                      })}
                    </div>
                  )}
                </section>
              )}
            </>
          )}
        </div>
      </div>
    </div>
  );
}
