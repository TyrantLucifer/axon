import React, { useEffect, useMemo, useRef, useState } from "react";
import {
  AlertCircle,
  AlertTriangle,
  Ban,
  Bot,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  ExternalLink,
  Eye,
  HelpCircle,
  Loader2,
  Lock,
} from "lucide-react";
import { api } from "../api/client";
import type { CanonicalEvent, FileRefTarget, SubagentRun, SubagentStatus } from "../types";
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
import { buildTimeline } from "../utils/timeline";
import { AskQuestionCard } from "./AskQuestionCard";
import { MarkdownBody } from "./MarkdownBody";
import { ToolCallGroup } from "./ToolCallGroup";

const INLINE_POLL_INTERVAL_MS = 1500;
const INLINE_EVENTS_LIMIT = 100;

export interface SubagentStepCardProps {
  sessionId: string;
  run: SubagentRun;
  compact?: boolean;
  onOpenInspector?: (run: SubagentRun) => void;
  onOpenChildSession?: (childSessionId: string) => void;
  onOpenFile?: (ref: FileRefTarget) => void;
  onRunCommand?: (cmd: string) => void;
}

export function SubagentStatusIcon({
  status,
  size = 12,
}: {
  status: SubagentStatus;
  size?: number;
}) {
  switch (status) {
    case "starting":
    case "running":
      return <Loader2 size={size} className="spin" />;
    case "deferred":
    case "retry_wait":
      return <Clock size={size} />;
    case "requires_action":
      return <AlertTriangle size={size} />;
    case "completed":
      return <CheckCircle2 size={size} />;
    case "failed":
      return <AlertCircle size={size} />;
    case "cancelled":
      return <Ban size={size} />;
    default:
      return <HelpCircle size={size} />;
  }
}

export function subagentStatusTone(status: SubagentStatus): string {
  switch (status) {
    case "starting":
    case "running":
      return "running";
    case "deferred":
    case "retry_wait":
    case "requires_action":
      return "waiting";
    case "completed":
      return "completed";
    case "failed":
      return "failed";
    case "cancelled":
    case "unknown":
    default:
      return "muted";
  }
}

export const SubagentStepCard = React.memo(function SubagentStepCard({
  sessionId,
  run,
  compact = false,
  onOpenInspector,
  onOpenChildSession,
  onOpenFile,
  onRunCommand,
}: SubagentStepCardProps) {
  const [expanded, setExpanded] = useState(false);
  const [childEvents, setChildEvents] = useState<CanonicalEvent[]>([]);
  const [loading, setLoading] = useState(false);
  const [fetchError, setFetchError] = useState("");
  const [hasMore, setHasMore] = useState(false);
  const [truncated, setTruncated] = useState(Boolean(run.truncated));
  const [pageVisible, setPageVisible] = useState(() =>
    typeof document === "undefined" ? true : !document.hidden
  );

  const afterSeqRef = useRef(0);
  const seenSeqsRef = useRef<Set<number>>(new Set());
  const terminalCatchUpDoneRef = useRef(false);
  const loadedCountRef = useRef(0);

  const isTerminal = isSubagentTerminal(run.status);
  const isActive = isSubagentActive(run.status);
  const readOnly = isSubagentReadOnly(run);
  const showChildJump = canOpenChildSession(run) && Boolean(onOpenChildSession);
  const engineKey = normalizeEngineKey(run.engine);
  const engineLabel = getEngineDisplayName(run.engine);
  const modelShort = shortSubagentModel(run.model);
  const statusLabel = SUBAGENT_STATUS_LABELS[run.status] || run.status;
  const statusTone = subagentStatusTone(run.status);
  const displayTitle = getSubagentDisplayTitle(run);
  const durationLabel = formatSubagentDuration(run.duration_ms);
  const effectiveSessionId = run.child_session_id || sessionId;

  useEffect(() => {
    if (typeof document === "undefined") return;
    const handleVisibility = () => setPageVisible(!document.hidden);
    document.addEventListener("visibilitychange", handleVisibility);
    return () => document.removeEventListener("visibilitychange", handleVisibility);
  }, []);

  // Reset inline state when switching session or run identity
  useEffect(() => {
    afterSeqRef.current = 0;
    seenSeqsRef.current = new Set();
    terminalCatchUpDoneRef.current = false;
    loadedCountRef.current = 0;
    setExpanded(false);
    setChildEvents([]);
    setLoading(false);
    setFetchError("");
    setHasMore(false);
    setTruncated(Boolean(run.truncated));
  }, [sessionId, run.run_id]);

  // If status moves back to active (e.g. retried), allow final catch-up again later
  useEffect(() => {
    if (!isTerminal) {
      terminalCatchUpDoneRef.current = false;
    }
  }, [isTerminal]);

  // On-demand REST polling ONLY while expanded
  useEffect(() => {
    if (!expanded) return;
    if (isTerminal && terminalCatchUpDoneRef.current) return;
    if (!isTerminal && !pageVisible) return;

    let cancelled = false;
    let timer: ReturnType<typeof setTimeout> | null = null;
    let activeController: AbortController | null = null;

    const poll = async () => {
      if (cancelled) return;
      if (!isTerminal && typeof document !== "undefined" && document.hidden) return;

      const controller = new AbortController();
      activeController = controller;
      if (loadedCountRef.current === 0) {
        setLoading(true);
      }

      try {
        const res = await api.getSubagentEvents(
          sessionId,
          run.run_id,
          afterSeqRef.current,
          INLINE_EVENTS_LIMIT,
          controller.signal
        );
        if (cancelled) return;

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
            loadedCountRef.current += fresh.length;
            setChildEvents((prev) => [...prev, ...fresh]);
          }
        }
        if (typeof res.next_after_seq === "number" && res.next_after_seq > afterSeqRef.current) {
          afterSeqRef.current = res.next_after_seq;
        }
        setHasMore(Boolean(res.has_more));
        if (res.truncated) setTruncated(true);
        setFetchError("");

        if (isTerminal) {
          terminalCatchUpDoneRef.current = true;
          return;
        }
      } catch (err: unknown) {
        if (cancelled || controller.signal.aborted) return;
        const msg = err instanceof Error ? err.message : "加载子 Agent 步骤失败";
        setFetchError(msg);
        if (isTerminal) {
          terminalCatchUpDoneRef.current = true;
          return;
        }
      } finally {
        if (activeController === controller) {
          activeController = null;
        }
        if (!cancelled) {
          setLoading(false);
        }
      }

      if (!cancelled && !isTerminal) {
        timer = setTimeout(() => void poll(), INLINE_POLL_INTERVAL_MS);
      }
    };

    void poll();

    return () => {
      cancelled = true;
      if (activeController) activeController.abort();
      if (timer) clearTimeout(timer);
    };
  }, [expanded, sessionId, run.run_id, isTerminal, pageVisible]);

  const childTimeline = useMemo(
    () => (expanded && childEvents.length > 0 ? buildTimeline(childEvents) : []),
    [expanded, childEvents]
  );

  // Extract tool blocks and latest markdown blocks for clean compact inline display
  const inlineBlocks = useMemo(() => {
    if (childTimeline.length === 0) return [];
    // Show up to the latest 6 blocks inline so very long runs stay compact; full view is in drawer.
    return childTimeline.length > 6 ? childTimeline.slice(-6) : childTimeline;
  }, [childTimeline]);

  const hiddenEarlierCount = Math.max(0, childTimeline.length - inlineBlocks.length);
  const showTruncated = truncated || Boolean(run.truncated);

  return (
    <div
      className={`subagent-card tone-${statusTone} ${expanded ? "open" : ""} ${
        compact ? "is-compact" : ""
      }`}
    >
      <div
        className="subagent-card-head"
        role="button"
        tabIndex={0}
        aria-expanded={expanded}
        onClick={() => setExpanded((v) => !v)}
        onKeyDown={(e) => {
          if (e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            setExpanded((v) => !v);
          }
        }}
      >
        <div className="subagent-card-main">
          <div className="subagent-card-top">
            <span className={`subagent-engine-badge engine-${engineKey}`}>
              <Bot size={11} />
              <span>{engineLabel}</span>
            </span>
            {modelShort && (
              <span className="subagent-model-tag" title={run.model}>
                {modelShort}
              </span>
            )}
            <span
              className={`subagent-status-pill tone-${statusTone}`}
              title={run.status === "retry_wait" ? "重试等待" : statusLabel}
            >
              <SubagentStatusIcon status={run.status} size={11} />
              <span>{statusLabel}</span>
            </span>
            {readOnly && (
              <span className="subagent-readonly-badge" title="只读观测模式">
                <Lock size={10} />
                <span>只读</span>
              </span>
            )}
            {typeof run.step_count === "number" && run.step_count > 0 && (
              <span className="subagent-meta-chip">{run.step_count} 步</span>
            )}
            {durationLabel && (
              <span className="subagent-meta-chip mono">{durationLabel}</span>
            )}
          </div>

          <div className="subagent-card-title" title={run.title || run.task || run.run_id}>
            {displayTitle}
          </div>

          {isActive && run.latest_step && (
            <div className="subagent-latest-step" title={run.latest_step}>
              <span className="subagent-step-dot" />
              <span>{run.latest_step}</span>
            </div>
          )}

          {!expanded && !isActive && run.error && (
            <div className="subagent-preview-line is-err" title={run.error}>
              {run.error}
            </div>
          )}

          {!expanded && !isActive && !run.error && run.summary && (
            <div className="subagent-preview-line" title={run.summary}>
              {run.summary}
            </div>
          )}
        </div>

        <div
          className="subagent-card-actions"
          onClick={(e) => e.stopPropagation()}
        >
          {onOpenInspector && (
            <button
              type="button"
              className="subagent-action-btn"
              onClick={() => onOpenInspector(run)}
              title="在右侧抽屉查看完整子 Agent 执行过程"
            >
              <Eye size={12} />
              <span>查看完整过程</span>
            </button>
          )}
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
            className="subagent-expand-btn"
            onClick={() => setExpanded((v) => !v)}
            aria-label={expanded ? "收起步骤预览" : "展开步骤预览"}
            title={expanded ? "收起步骤预览" : "展开步骤预览"}
          >
            {expanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
          </button>
        </div>
      </div>

      {expanded && (
        <div className="subagent-card-body">
          {showTruncated && (
            <div className="subagent-inline-banner is-warn">
              <AlertTriangle size={13} />
              <span>子日志已达容量上限，部分中间步骤已截断，终态摘要已保留。</span>
            </div>
          )}

          {run.error && (
            <div className="subagent-inline-banner is-err">
              <AlertCircle size={13} />
              <span>{run.error}</span>
            </div>
          )}

          {fetchError && (
            <div className="subagent-inline-banner is-err">
              <AlertCircle size={13} />
              <span>获取子步骤失败：{fetchError}</span>
            </div>
          )}

          {loading && childEvents.length === 0 ? (
            <div className="subagent-inline-empty">
              <Loader2 size={13} className="spin" />
              <span>正在加载子 Agent 执行过程...</span>
            </div>
          ) : inlineBlocks.length > 0 ? (
            <div className="subagent-inline-timeline">
              {hiddenEarlierCount > 0 && onOpenInspector && (
                <button
                  type="button"
                  className="subagent-more-link"
                  onClick={() => onOpenInspector(run)}
                >
                  已省略较早的 {hiddenEarlierCount} 个片段 · 点击查看完整过程
                </button>
              )}

              {inlineBlocks.map((block, idx) => {
                if (block.kind === "tools") {
                  return (
                    <ToolCallGroup
                      key={block.key}
                      items={block.items}
                      isLiveGroup={isActive && idx === inlineBlocks.length - 1}
                      onOpenFile={onOpenFile}
                      onRunCommand={onRunCommand}
                    />
                  );
                }
                if (block.kind === "agent") {
                  return (
                    <div key={block.key} className="subagent-inline-md">
                      <MarkdownBody
                        content={block.markdown}
                        sessionId={effectiveSessionId}
                        onOpenFile={onOpenFile}
                        onRunCommand={onRunCommand}
                      />
                    </div>
                  );
                }
                if (block.kind === "question") {
                  return (
                    <AskQuestionCard
                      key={block.key}
                      questions={block.questions}
                      answered={block.answered}
                      answerText={block.answerText}
                      readOnly
                    />
                  );
                }
                if (block.kind === "notice") {
                  return (
                    <div key={block.key} className="subagent-inline-notice">
                      {block.text}
                    </div>
                  );
                }
                if (block.kind === "subagent") {
                  return (
                    <SubagentStepCard
                      key={block.key}
                      sessionId={effectiveSessionId}
                      run={block.run}
                      compact
                      onOpenInspector={onOpenInspector}
                      onOpenChildSession={onOpenChildSession}
                      onOpenFile={onOpenFile}
                      onRunCommand={onRunCommand}
                    />
                  );
                }
                return null;
              })}

              {hasMore && onOpenInspector && (
                <button
                  type="button"
                  className="subagent-more-link"
                  onClick={() => onOpenInspector(run)}
                >
                  还有更多子步骤 · 点击查看完整过程
                </button>
              )}
            </div>
          ) : run.summary ? (
            <div className="subagent-inline-md">
              <MarkdownBody
                content={run.summary}
                sessionId={effectiveSessionId}
                onOpenFile={onOpenFile}
                onRunCommand={onRunCommand}
              />
            </div>
          ) : (
            <div className="subagent-inline-empty">
              {isActive ? (
                <>
                  <Loader2 size={13} className="spin" />
                  <span>{run.latest_step || "子 Agent 正在执行，等待步骤输出..."}</span>
                </>
              ) : (
                <span>暂无明细步骤记录</span>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  );
});
