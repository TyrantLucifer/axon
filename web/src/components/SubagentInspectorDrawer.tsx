import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  AlertCircle,
  AlertTriangle,
  Bot,
  ChevronDown,
  ExternalLink,
  Layers,
  Loader2,
  Lock,
  Maximize2,
  Minimize2,
  RefreshCw,
  X,
} from "lucide-react";
import { api } from "../api/client";
import type { CanonicalEvent, FileRefTarget, SubagentRun } from "../types";
import {
  SUBAGENT_STATUS_LABELS,
  canOpenChildSession,
  formatSubagentDuration,
  getEngineDisplayName,
  getSubagentDisplayTitle,
  isSubagentActive,
  isSubagentReadOnly,
  isSubagentTerminal,
  normalizeEngineKey,
  shortSubagentModel,
} from "../utils/subagent";
import {
  buildTimelineIncremental,
  type TimelineBuildState,
} from "../utils/timeline";
import { AskQuestionCard } from "./AskQuestionCard";
import { MarkdownBody } from "./MarkdownBody";
import { MediaBlock } from "./MediaBlock";
import {
  SubagentStatusIcon,
  SubagentStepCard,
  subagentStatusTone,
} from "./SubagentStepCard";
import { ToolCallGroup } from "./ToolCallGroup";

const DRAWER_POLL_INTERVAL_MS = 1500;
const DRAWER_PAGE_LIMIT = 100;

export interface SubagentInspectorDrawerProps {
  sessionId: string;
  run: SubagentRun;
  onClose: () => void;
  onSelectSubagent?: (run: SubagentRun) => void;
  onOpenChildSession?: (childSessionId: string) => void;
  onOpenFile?: (ref: FileRefTarget) => void;
  onRunCommand?: (cmd: string) => void;
}

export function SubagentInspectorDrawer({
  sessionId,
  run,
  onClose,
  onSelectSubagent,
  onOpenChildSession,
  onOpenFile,
  onRunCommand,
}: SubagentInspectorDrawerProps) {
  const [wide, setWide] = useState(false);
  const [events, setEvents] = useState<CanonicalEvent[]>([]);
  const [loadingInitial, setLoadingInitial] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState("");
  const [hasMore, setHasMore] = useState(false);
  const [latestSeq, setLatestSeq] = useState(0);
  const [truncated, setTruncated] = useState(Boolean(run.truncated));
  const [pageVisible, setPageVisible] = useState(() =>
    typeof document === "undefined" ? true : !document.hidden
  );

  const nextAfterSeqRef = useRef(0);
  const seenSeqsRef = useRef<Set<number>>(new Set());
  const timelineStateRef = useRef<TimelineBuildState | null>(null);
  const terminalCatchUpDoneRef = useRef(false);
  const activeFetchRef = useRef<AbortController | null>(null);
  const manualLoadRef = useRef(false);

  const isTerminal = isSubagentTerminal(run.status);
  const isActive = isSubagentActive(run.status);
  const readOnly = isSubagentReadOnly(run);
  const showChildJump = canOpenChildSession(run) && Boolean(onOpenChildSession);
  const engineKey = normalizeEngineKey(run.engine);
  const engineLabel = getEngineDisplayName(run.engine);
  const modelShort = shortSubagentModel(run.model);
  const statusLabel = SUBAGENT_STATUS_LABELS[run.status] || run.status;
  const statusTone = subagentStatusTone(run.status);
  const durationLabel = formatSubagentDuration(run.duration_ms);
  const displayTitle = getSubagentDisplayTitle(run);
  const effectiveSessionId = run.child_session_id || sessionId;

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);

  useEffect(() => {
    if (typeof document === "undefined") return;
    const onVis = () => setPageVisible(!document.hidden);
    document.addEventListener("visibilitychange", onVis);
    return () => document.removeEventListener("visibilitychange", onVis);
  }, []);

  // Reset timeline state when switching session or target subagent run
  useEffect(() => {
    activeFetchRef.current?.abort();
    activeFetchRef.current = null;
    nextAfterSeqRef.current = 0;
    seenSeqsRef.current = new Set();
    timelineStateRef.current = null;
    terminalCatchUpDoneRef.current = false;
    manualLoadRef.current = false;
    setEvents([]);
    setLoadingInitial(true);
    setLoadingMore(false);
    setError("");
    setHasMore(false);
    setLatestSeq(0);
    setTruncated(Boolean(run.truncated));
  }, [sessionId, run.run_id]);

  useEffect(() => {
    if (!isTerminal) {
      terminalCatchUpDoneRef.current = false;
    }
  }, [isTerminal]);

  const fetchNextPage = useCallback(
    async (signal: AbortSignal, isInitial: boolean) => {
      const res = await api.getSubagentEvents(
        sessionId,
        run.run_id,
        nextAfterSeqRef.current,
        DRAWER_PAGE_LIMIT,
        signal
      );
      if (signal.aborted) return res;

      const incoming = Array.isArray(res.events) ? res.events : [];
      if (incoming.length > 0) {
        const fresh: CanonicalEvent[] = [];
        for (const ev of incoming) {
          if (!seenSeqsRef.current.has(ev.seq)) {
            seenSeqsRef.current.add(ev.seq);
            fresh.push(ev);
          }
        }
        if (fresh.length > 0) {
          setEvents((prev) => [...prev, ...fresh]);
        }
      }

      if (
        typeof res.next_after_seq === "number" &&
        res.next_after_seq > nextAfterSeqRef.current
      ) {
        nextAfterSeqRef.current = res.next_after_seq;
      }
      if (typeof res.latest_seq === "number") {
        setLatestSeq((prev) => Math.max(prev, res.latest_seq));
      }
      setHasMore(Boolean(res.has_more));
      if (res.truncated) setTruncated(true);
      setError("");
      if (isInitial) setLoadingInitial(false);
      return res;
    },
    [sessionId, run.run_id]
  );

  // Initial load + incremental polling while active (pauses when hidden or waiting for manual pagination)
  useEffect(() => {
    if (hasMore) return;
    if (isTerminal && terminalCatchUpDoneRef.current) return;
    if (!isTerminal && !pageVisible) return;

    let cancelled = false;
    let timer: ReturnType<typeof setTimeout> | null = null;
    let localController: AbortController | null = null;

    const tick = async () => {
      if (cancelled || manualLoadRef.current) return;
      if (!isTerminal && typeof document !== "undefined" && document.hidden) {
        return;
      }

      const controller = new AbortController();
      localController = controller;
      activeFetchRef.current = controller;
      const isInitial = nextAfterSeqRef.current === 0 && seenSeqsRef.current.size === 0;

      try {
        const res = await fetchNextPage(controller.signal, isInitial);
        if (cancelled || controller.signal.aborted) return;

        if (isTerminal) {
          terminalCatchUpDoneRef.current = true;
          return;
        }
        if (res.has_more) {
          // Stop automatic polling when pagination buffer is available; user can click "加载更多".
          return;
        }
      } catch (err: unknown) {
        if (cancelled || controller.signal.aborted) return;
        setError(err instanceof Error ? err.message : "加载子 Agent 执行过程失败");
        setLoadingInitial(false);
        if (isTerminal) {
          terminalCatchUpDoneRef.current = true;
          return;
        }
      } finally {
        if (activeFetchRef.current === controller) {
          activeFetchRef.current = null;
        }
        if (localController === controller) {
          localController = null;
        }
      }

      if (!cancelled && !isTerminal) {
        timer = setTimeout(() => void tick(), DRAWER_POLL_INTERVAL_MS);
      }
    };

    void tick();

    return () => {
      cancelled = true;
      if (localController) localController.abort();
      if (timer) clearTimeout(timer);
    };
  }, [
    sessionId,
    run.run_id,
    isTerminal,
    pageVisible,
    hasMore,
    fetchNextPage,
  ]);

  const handleLoadMore = useCallback(async () => {
    if (loadingMore) return;
    manualLoadRef.current = true;
    activeFetchRef.current?.abort();
    const controller = new AbortController();
    activeFetchRef.current = controller;
    setLoadingMore(true);
    try {
      await fetchNextPage(controller.signal, false);
    } catch (err: unknown) {
      if (!controller.signal.aborted) {
        setError(err instanceof Error ? err.message : "加载更多步骤失败");
      }
    } finally {
      if (activeFetchRef.current === controller) {
        activeFetchRef.current = null;
      }
      manualLoadRef.current = false;
      setLoadingMore(false);
    }
  }, [loadingMore, fetchNextPage]);

  const handleManualRefresh = useCallback(async () => {
    if (loadingMore) return;
    manualLoadRef.current = true;
    activeFetchRef.current?.abort();
    const controller = new AbortController();
    activeFetchRef.current = controller;
    setLoadingMore(true);
    try {
      await fetchNextPage(controller.signal, false);
    } catch (err: unknown) {
      if (!controller.signal.aborted) {
        setError(err instanceof Error ? err.message : "刷新子 Agent 步骤失败");
      }
    } finally {
      if (activeFetchRef.current === controller) {
        activeFetchRef.current = null;
      }
      manualLoadRef.current = false;
      setLoadingMore(false);
    }
  }, [loadingMore, fetchNextPage]);

  const childTimeline = useMemo(() => {
    const nextState = buildTimelineIncremental(timelineStateRef.current, events);
    timelineStateRef.current = nextState;
    return nextState.blocks;
  }, [events]);

  const showTruncated = truncated || Boolean(run.truncated);
  const kindLabel =
    run.kind === "managed_session" ? "受控子会话" : "原生子 Agent";

  return (
    <aside
      className={`subagent-drawer ${wide ? "is-wide" : ""}`}
      aria-label="子 Agent 执行过程"
    >
      <div className="subagent-drawer-head">
        <div className="subagent-drawer-title-col">
          <div className="subagent-drawer-badges">
            <span className={`subagent-engine-badge engine-${engineKey}`}>
              <Bot size={11} />
              <span>{engineLabel}</span>
            </span>
            {modelShort && (
              <span className="subagent-model-tag" title={run.model}>
                {modelShort}
              </span>
            )}
            <span className={`subagent-status-pill tone-${statusTone}`}>
              <SubagentStatusIcon status={run.status} size={11} />
              <span>{statusLabel}</span>
            </span>
            <span className="subagent-meta-chip">{kindLabel}</span>
            {typeof run.depth === "number" && run.depth > 0 && (
              <span className="subagent-meta-chip">
                <Layers size={10} />
                <span>L{run.depth}</span>
              </span>
            )}
            {readOnly && (
              <span className="subagent-readonly-badge" title="只读观测模式">
                <Lock size={10} />
                <span>只读</span>
              </span>
            )}
            {durationLabel && (
              <span className="subagent-meta-chip mono">{durationLabel}</span>
            )}
          </div>

          <strong className="subagent-drawer-title" title={displayTitle}>
            {displayTitle}
          </strong>

          <div className="subagent-drawer-submeta">
            <code>{run.run_id}</code>
            {typeof run.step_count === "number" && run.step_count > 0 && (
              <span>· {run.step_count} 步</span>
            )}
            {latestSeq > 0 && <span>· 最新 #{latestSeq}</span>}
          </div>
        </div>

        <div className="subagent-drawer-actions">
          {showChildJump && run.child_session_id && (
            <button
              type="button"
              className="subagent-action-btn is-primary"
              onClick={() => onOpenChildSession?.(run.child_session_id!)}
              title={`进入子会话 ${run.child_session_id}`}
            >
              <ExternalLink size={12} />
              <span>进入子会话</span>
            </button>
          )}
          <button
            type="button"
            className="icon-btn"
            onClick={() => void handleManualRefresh()}
            disabled={loadingMore}
            title="拉取最新步骤"
          >
            <RefreshCw size={14} className={loadingMore ? "spin" : ""} />
          </button>
          <button
            type="button"
            className="icon-btn"
            onClick={() => setWide((v) => !v)}
            title={wide ? "还原抽屉宽度" : "加宽抽屉"}
          >
            {wide ? <Minimize2 size={14} /> : <Maximize2 size={14} />}
          </button>
          <button
            type="button"
            className="icon-btn"
            onClick={onClose}
            title="关闭子 Agent 检视器 (Esc)"
          >
            <X size={15} />
          </button>
        </div>
      </div>

      {run.task && run.task !== run.title && (
        <div className="subagent-drawer-task">
          <span className="subagent-drawer-task-label">任务目标</span>
          <p>{run.task}</p>
        </div>
      )}

      {showTruncated && (
        <div className="subagent-drawer-banner is-warn">
          <AlertTriangle size={14} />
          <span>
            子 Agent 日志已达容量上限，部分中间步骤已截断，终态摘要已完整保留。
          </span>
        </div>
      )}

      {run.error && (
        <div className="subagent-drawer-banner is-err">
          <AlertCircle size={14} />
          <span>{run.error}</span>
        </div>
      )}

      {error && (
        <div className="subagent-drawer-banner is-err">
          <AlertCircle size={14} />
          <span>拉取子事件失败：{error}</span>
        </div>
      )}

      <div className="subagent-drawer-body">
        {loadingInitial && events.length === 0 ? (
          <div className="subagent-drawer-state">
            <Loader2 size={20} className="spin" />
            <span>正在加载子 Agent 执行过程...</span>
          </div>
        ) : childTimeline.length === 0 ? (
          <div className="subagent-drawer-state">
            {isActive ? (
              <>
                <Loader2 size={18} className="spin" />
                <strong>{run.latest_step || "子 Agent 正在运行中"}</strong>
                <p>正在自动跟踪子步骤输出…</p>
              </>
            ) : run.summary ? (
              <div className="subagent-drawer-summary-only">
                <div className="subagent-drawer-section-label">执行结论</div>
                <MarkdownBody
                  content={run.summary}
                  sessionId={effectiveSessionId}
                  onOpenFile={onOpenFile}
                  onRunCommand={onRunCommand}
                />
              </div>
            ) : (
              <>
                <Bot size={22} />
                <strong>暂无详细事件记录</strong>
                <p>该子 Agent 未产出可回放的明细事件。</p>
              </>
            )}
          </div>
        ) : (
          <div className="subagent-drawer-timeline">
            {childTimeline.map((block, idx) => {
              if (block.kind === "user") {
                return (
                  <div key={block.key} className="subagent-drawer-user-block">
                    <div className="subagent-drawer-block-meta">
                      派发指令 · {block.surface}
                    </div>
                    <div className="subagent-drawer-user-text">{block.text}</div>
                  </div>
                );
              }
              if (block.kind === "tools") {
                return (
                  <div key={block.key} className="subagent-drawer-tools-block">
                    <ToolCallGroup
                      items={block.items}
                      isLiveGroup={isActive && idx === childTimeline.length - 1}
                      onOpenFile={onOpenFile}
                      onRunCommand={onRunCommand}
                      renderSubagent={(nestedRun) => (
                        <SubagentStepCard
                          sessionId={effectiveSessionId}
                          run={nestedRun}
                          compact
                          onOpenInspector={onSelectSubagent}
                          onOpenChildSession={onOpenChildSession}
                          onOpenFile={onOpenFile}
                          onRunCommand={onRunCommand}
                        />
                      )}
                    />
                  </div>
                );
              }
              if (block.kind === "agent") {
                return (
                  <div key={block.key} className="subagent-drawer-agent-block">
                    <div className="subagent-drawer-block-meta">
                      {getEngineDisplayName(block.worker)}
                    </div>
                    <MarkdownBody
                      content={block.markdown}
                      sessionId={effectiveSessionId}
                      onOpenFile={onOpenFile}
                      onRunCommand={onRunCommand}
                    />
                  </div>
                );
              }
              if (block.kind === "subagent") {
                return (
                  <div key={block.key} className="subagent-drawer-nested-subagent">
                    <SubagentStepCard
                      sessionId={effectiveSessionId}
                      run={block.run}
                      compact
                      onOpenInspector={onSelectSubagent}
                      onOpenChildSession={onOpenChildSession}
                      onOpenFile={onOpenFile}
                      onRunCommand={onRunCommand}
                    />
                  </div>
                );
              }
              if (block.kind === "media") {
                return (
                  <div key={block.key} className="subagent-drawer-media-block">
                    <MediaBlock
                      sessionId={effectiveSessionId}
                      kind={block.mediaKind}
                      path={block.path}
                      title={block.title}
                      prompt={block.prompt}
                      worker={block.worker}
                    />
                  </div>
                );
              }
              if (block.kind === "question") {
                return (
                  <div key={block.key} className="subagent-drawer-tools-block">
                    <AskQuestionCard
                      questions={block.questions}
                      answered={block.answered}
                      answerText={block.answerText}
                      readOnly
                    />
                  </div>
                );
              }
              if (block.kind === "switch") {
                return (
                  <div key={block.key} className="subagent-drawer-notice">
                    切换引擎：{getEngineDisplayName(block.from)} →{" "}
                    {getEngineDisplayName(block.to)}
                  </div>
                );
              }
              if (block.kind === "notice") {
                return (
                  <div key={block.key} className="subagent-drawer-notice">
                    {block.text}
                  </div>
                );
              }
              return null;
            })}

            {hasMore && (
              <div className="subagent-drawer-load-more">
                <button
                  type="button"
                  className="subagent-load-more-btn"
                  disabled={loadingMore}
                  onClick={() => void handleLoadMore()}
                >
                  {loadingMore ? (
                    <>
                      <Loader2 size={13} className="spin" />
                      <span>正在加载更多...</span>
                    </>
                  ) : (
                    <>
                      <ChevronDown size={13} />
                      <span>
                        加载更多（已加载 {events.length} 条
                        {latestSeq > 0 ? ` / 最新 #${latestSeq}` : ""}）
                      </span>
                    </>
                  )}
                </button>
              </div>
            )}

            {isTerminal && run.summary && (
              <div className="subagent-drawer-summary-footer">
                <div className="subagent-drawer-section-label">终态结论摘要</div>
                <MarkdownBody
                  content={run.summary}
                  sessionId={effectiveSessionId}
                  onOpenFile={onOpenFile}
                  onRunCommand={onRunCommand}
                />
              </div>
            )}
          </div>
        )}
      </div>
    </aside>
  );
}
