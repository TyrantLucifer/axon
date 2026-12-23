import { useCallback, useEffect, useLayoutEffect, useRef, useState, type CSSProperties } from "react";
import { createPortal } from "react-dom";
import { ArrowUpRight, Minimize2, RefreshCw } from "lucide-react";
import { apiFetch } from "../api/client";
import type { SessionUsageView } from "../types";

interface Props {
  sessionId: string;
  refreshTrigger: number;
  isRunning?: boolean;
  compact?: boolean;
  direction?: "up" | "down";
  align?: "left" | "right";
  onOpenGlobalUsage?: () => void;
}

const ADAPTER_LABEL: Record<string, string> = {
  claude: "Claude Code",
  codex: "Codex",
  gemini: "Gemini CLI",
  agy: "Antigravity",
  deepseek: "DeepSeek Harness",
  pi: "Pi",
};

export function formatTokensCompact(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "0";
  if (n >= 1_000_000_000) return `${(n / 1_000_000_000).toFixed(2)}B`;
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(n >= 100_000_000 ? 1 : 2)}M`;
  if (n >= 10_000) return `${(n / 1_000).toFixed(1)}K`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(2)}K`;
  return String(Math.round(n));
}

export function formatUSD(v: number): string {
  if (!Number.isFinite(v) || v <= 0) return "$0.00";
  if (v < 0.01) return `$${v.toFixed(4)}`;
  if (v < 10) return `$${v.toFixed(3)}`;
  return `$${v.toFixed(2)}`;
}

function formatTtftCompact(ms?: number): string {
  if (!ms || !Number.isFinite(ms) || ms <= 0) return "";
  if (ms < 1000) return `${Math.round(ms)}ms`;
  return `${(ms / 1000).toFixed(1)}s`;
}

export function SessionUsagePill({
  sessionId,
  refreshTrigger,
  isRunning,
  compact = false,
  direction = "up",
  align = "right",
  onOpenGlobalUsage,
}: Props) {
  const [data, setData] = useState<SessionUsageView | null>(null);
  const [open, setOpen] = useState(false);
  const [loading, setLoading] = useState(false);
  const [popoverStyle, setPopoverStyle] = useState<CSSProperties | null>(null);
  const wrapRef = useRef<HTMLDivElement | null>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const popoverRef = useRef<HTMLDivElement | null>(null);
  const activeSessionRef = useRef(sessionId);
  activeSessionRef.current = sessionId;

  const load = useCallback(async () => {
    const sid = sessionId;
    if (!sid) return;
    setLoading(true);
    try {
      const res = await apiFetch<SessionUsageView>(
        `/api/v1/sessions/${encodeURIComponent(sid)}/usage`
      );
      if (activeSessionRef.current === sid) {
        setData(res);
      }
    } catch {
      // ignore transient error
    } finally {
      if (activeSessionRef.current === sid) {
        setLoading(false);
      }
    }
  }, [sessionId]);

  useEffect(() => {
    setData(null);
    setOpen(false);
    void load();
  }, [load]);

  useEffect(() => {
    if (refreshTrigger > 0) {
      void load();
    }
  }, [refreshTrigger, load]);

  // Periodically refresh real per-step context & compaction stats while the agent is actively running.
  useEffect(() => {
    if (!isRunning || !sessionId) return;
    const timer = window.setInterval(() => {
      void load();
    }, 8000);
    return () => window.clearInterval(timer);
  }, [isRunning, sessionId, load]);

  const updatePosition = useCallback(() => {
    const trigger = triggerRef.current;
    if (!trigger) return;
    const rect = trigger.getBoundingClientRect();
    const viewportW = window.innerWidth;
    const viewportH = window.innerHeight;
    if (rect.bottom < 0 || rect.top > viewportH || rect.right < 0 || rect.left > viewportW) {
      setOpen(false);
      return;
    }

    const gap = 8;
    const pad = 8;
    const width = Math.min(312, viewportW - pad * 2);

    let left = align === "right" ? rect.right - width : rect.left;
    left = Math.max(pad, Math.min(left, viewportW - width - pad));

    const spaceAbove = rect.top - gap - pad;
    const spaceBelow = viewportH - rect.bottom - gap - pad;
    const estHeight = popoverRef.current?.offsetHeight || 320;

    let openUp = direction === "up";
    if (openUp && spaceAbove < Math.min(estHeight, 240) && spaceBelow > spaceAbove) {
      openUp = false;
    } else if (!openUp && spaceBelow < Math.min(estHeight, 240) && spaceAbove > spaceBelow) {
      openUp = true;
    }

    const maxHeight = Math.max(180, Math.min(viewportH - pad * 2, openUp ? spaceAbove : spaceBelow));
    if (openUp) {
      setPopoverStyle({
        position: "fixed",
        left,
        bottom: Math.max(pad, viewportH - rect.top + gap),
        width,
        maxHeight,
        zIndex: 1200,
      });
    } else {
      setPopoverStyle({
        position: "fixed",
        left,
        top: Math.max(pad, rect.bottom + gap),
        width,
        maxHeight,
        zIndex: 1200,
      });
    }
  }, [align, direction]);

  useLayoutEffect(() => {
    if (!open) return;
    updatePosition();
  }, [open, updatePosition, data]);

  useEffect(() => {
    if (!open) return;
    const onDoc = (e: MouseEvent) => {
      const target = e.target as Node;
      if (
        wrapRef.current?.contains(target) ||
        popoverRef.current?.contains(target)
      ) {
        return;
      }
      setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        setOpen(false);
        triggerRef.current?.focus();
      }
    };
    const onRelayout = () => updatePosition();
    const onScroll = (e: Event) => {
      if (e.target instanceof Node && popoverRef.current?.contains(e.target)) {
        return;
      }
      updatePosition();
    };
    document.addEventListener("mousedown", onDoc);
    document.addEventListener("keydown", onKey);
    window.addEventListener("resize", onRelayout);
    window.addEventListener("scroll", onScroll, true);
    return () => {
      document.removeEventListener("mousedown", onDoc);
      document.removeEventListener("keydown", onKey);
      window.removeEventListener("resize", onRelayout);
      window.removeEventListener("scroll", onScroll, true);
    };
  }, [open, updatePosition]);

  const pct = data?.context_percent ?? 0;
  const clampedPct = Math.min(100, Math.max(0, pct));
  const hasUsage = Boolean(data && (data.total.total_tokens > 0 || data.context_tokens > 0));
  const tone = pct >= 90 ? "danger" : pct >= 75 ? "warn" : "normal";

  const displayTps =
    data?.last_tps && data.last_tps > 0
      ? data.last_tps
      : data?.avg_tps && data.avg_tps > 0
      ? data.avg_tps
      : 0;
  const displayTtftMs =
    data?.last_ttft_ms && data.last_ttft_ms > 0
      ? data.last_ttft_ms
      : data?.avg_ttft_ms && data.avg_ttft_ms > 0
      ? data.avg_ttft_ms
      : 0;
  const speedParts: string[] = [];
  if (displayTps > 0) speedParts.push(`${Math.round(displayTps)} tok/s`);
  if (displayTtftMs > 0) speedParts.push(`TTFT ${formatTtftCompact(displayTtftMs)}`);
  const speedText = speedParts.join(" · ");

  const svgSize = compact ? 18 : 15;
  const center = svgSize / 2;
  const radius = compact ? 6.8 : 5.5;
  const circ = 2 * Math.PI * radius;
  const visualPct = clampedPct > 0 ? Math.max(3, clampedPct) : 0;
  const dashOffset = circ * (1 - visualPct / 100);

  const tooltipText =
    data && data.context_tokens > 0
      ? `上下文 ${Math.round(pct)}% (${formatTokensCompact(data.context_tokens)}/${formatTokensCompact(data.context_window)})${speedText ? ` · ${speedText}` : ""} · 点击查看详情`
      : hasUsage && data
      ? `累计 ${formatTokensCompact(data.total.total_tokens)} tok · ${formatUSD(data.total.cost_usd)} · 点击查看上下文详情`
      : "上下文占用 0% · 点击查看详情";

  const popoverNode =
    open && popoverStyle
      ? createPortal(
          <div
            ref={popoverRef}
            className="usage-popover is-portal"
            style={popoverStyle}
            role="dialog"
            aria-label="会话上下文与 Token 统计"
          >
            <div className="usage-popover-head">
              <span>会话上下文与 Token 用量</span>
              <button
                type="button"
                className="icon-btn xs"
                onClick={() => void load()}
                title="刷新统计"
              >
                <RefreshCw size={12} className={loading ? "spin" : ""} />
              </button>
            </div>

            <div className="usage-pop-section">
              <div className="usage-pop-row">
                <span className="usage-pop-label">当前上下文占用</span>
                <strong className={`usage-pop-val ${tone}`}>
                  {data && data.context_tokens > 0
                    ? `${formatTokensCompact(data.context_tokens)} / ${formatTokensCompact(data.context_window)} (${pct.toFixed(1)}%)`
                    : `0 / ${formatTokensCompact(data?.context_window || 200_000)}`}
                </strong>
              </div>
              <div className="usage-bar-track">
                <div
                  className={`usage-bar-fill ${tone}`}
                  style={{ width: `${Math.min(100, Math.max(pct > 0 ? 2 : 0, pct))}%` }}
                />
              </div>
              {data?.model && (
                <div className="usage-pop-sub">
                  {ADAPTER_LABEL[data.adapter] || data.adapter} · <code>{data.model}</code>
                </div>
              )}
              {data?.compaction && data.compaction.count > 0 && (
                <div className="usage-compact-note">
                  <Minimize2 size={11} />
                  <span>
                    已自动压缩 <strong>{data.compaction.count}</strong> 次
                    {data.compaction.tokens_before && data.compaction.tokens_after
                      ? `（上次 ${formatTokensCompact(data.compaction.tokens_before)} → ${formatTokensCompact(data.compaction.tokens_after)}）`
                      : data.compaction.tokens_before
                      ? `（压缩前 ${formatTokensCompact(data.compaction.tokens_before)}）`
                      : ""}
                  </span>
                </div>
              )}
            </div>

            <div className="usage-pop-divider" />

            <div className="usage-pop-section">
              <div className="usage-pop-kpis">
                <div className="usage-pop-kpi">
                  <span>累计 Token</span>
                  <strong>{formatTokensCompact(data?.total.total_tokens || 0)}</strong>
                </div>
                <div className="usage-pop-kpi">
                  <span>标准 API 折合</span>
                  <strong>{formatUSD(data?.total.cost_usd || 0)}</strong>
                </div>
                <div className="usage-pop-kpi">
                  <span>缓存命中率</span>
                  <strong>{data ? `${data.cache_hit_rate.toFixed(1)}%` : "0%"}</strong>
                </div>
              </div>

              <div className="usage-pop-breakdown">
                <div className="usage-pop-line">
                  <span>未缓存输入</span>
                  <code>{formatTokensCompact(data?.total.uncached_input || 0)}</code>
                </div>
                <div className="usage-pop-line">
                  <span>缓存命中读取</span>
                  <code>{formatTokensCompact(data?.total.cache_read || 0)}</code>
                </div>
                {(data?.total.cache_write || 0) > 0 && (
                  <div className="usage-pop-line">
                    <span>缓存写入</span>
                    <code>{formatTokensCompact(data?.total.cache_write || 0)}</code>
                  </div>
                )}
                <div className="usage-pop-line">
                  <span>
                    模型输出
                    {(data?.total.reasoning || 0) > 0
                      ? `（含思考 ${formatTokensCompact(data?.total.reasoning || 0)}）`
                      : ""}
                  </span>
                  <code>{formatTokensCompact(data?.total.output || 0)}</code>
                </div>
                <div className="usage-pop-line">
                  <span>计费调用次数</span>
                  <code>{data?.turns || 0} 次</code>
                </div>
                {(displayTps > 0 || displayTtftMs > 0) && (
                  <>
                    {displayTps > 0 && (
                      <div className="usage-pop-line">
                        <span>吐字速度（最近 / 平均）</span>
                        <code>
                          {data?.last_tps && data.last_tps > 0 ? `${data.last_tps.toFixed(1)}` : "—"} /{" "}
                          {data?.avg_tps && data.avg_tps > 0 ? `${data.avg_tps.toFixed(1)}` : "—"} tok/s
                        </code>
                      </div>
                    )}
                    {displayTtftMs > 0 && (
                      <div className="usage-pop-line">
                        <span>首字延迟 TTFT（最近 / 平均）</span>
                        <code>
                          {formatTtftCompact(data?.last_ttft_ms) || "—"} /{" "}
                          {formatTtftCompact(data?.avg_ttft_ms) || "—"}
                        </code>
                      </div>
                    )}
                  </>
                )}
              </div>
            </div>

            {data?.by_adapter && data.by_adapter.length > 1 && (
              <>
                <div className="usage-pop-divider" />
                <div className="usage-pop-section">
                  <div className="usage-pop-label" style={{ marginBottom: 4 }}>
                    分引擎消耗
                  </div>
                  {data.by_adapter.map((ab) => (
                    <div key={ab.adapter} className="usage-pop-line">
                      <span>{ADAPTER_LABEL[ab.adapter] || ab.adapter}</span>
                      <code>
                        {formatTokensCompact(ab.total_tokens)} · {formatUSD(ab.cost_usd)}
                      </code>
                    </div>
                  ))}
                </div>
              </>
            )}

            {onOpenGlobalUsage && (
              <button
                type="button"
                className="usage-pop-footer-btn"
                onClick={() => {
                  setOpen(false);
                  onOpenGlobalUsage();
                }}
              >
                <span>查看全局 Token 与费用统计</span>
                <ArrowUpRight size={13} />
              </button>
            )}
          </div>,
          document.body
        )
      : null;

  return (
    <div className="usage-pill-wrap" ref={wrapRef}>
      <button
        ref={triggerRef}
        type="button"
        className={`usage-pill-trigger ${compact ? "is-compact" : ""} ${tone} ${open ? "open" : ""}`}
        onClick={() => {
          const next = !open;
          setOpen(next);
          if (next) void load();
        }}
        title={tooltipText}
        aria-label={tooltipText}
        aria-expanded={open}
      >
        <svg
          className="usage-ring"
          width={svgSize}
          height={svgSize}
          viewBox={`0 0 ${svgSize} ${svgSize}`}
          aria-hidden="true"
        >
          <circle className="usage-ring-bg" cx={center} cy={center} r={radius} />
          <circle
            className={`usage-ring-fg ${tone}`}
            cx={center}
            cy={center}
            r={radius}
            strokeDasharray={circ}
            strokeDashoffset={dashOffset}
          />
        </svg>

        {compact ? (
          data?.compaction && data.compaction.count > 0 ? (
            <span className="usage-compact-dot" aria-hidden="true" />
          ) : null
        ) : (
          <>
            <span className="usage-pill-text">
              {data && data.context_tokens > 0 ? (
                <>
                  <span className="usage-pill-pct">{Math.round(pct)}%</span>
                  <span className="usage-pill-detail">
                    {" "}
                    · {formatTokensCompact(data.context_tokens)}/{formatTokensCompact(data.context_window)}
                  </span>
                </>
              ) : hasUsage && data ? (
                <>
                  <span className="usage-pill-pct">{formatTokensCompact(data.total.total_tokens)}</span>
                  <span className="usage-pill-detail"> tok · {formatUSD(data.total.cost_usd)}</span>
                </>
              ) : (
                <>
                  <span className="usage-pill-pct">0%</span>
                  <span className="usage-pill-detail"> 上下文</span>
                </>
              )}
            </span>
            {speedText && (
              <span
                className="usage-pill-speed ax-mono"
                style={{
                  fontSize: 11,
                  color: "var(--muted)",
                  paddingLeft: 6,
                  marginLeft: 2,
                  borderLeft: "1px solid var(--border)",
                  whiteSpace: "nowrap",
                }}
              >
                {speedText}
              </span>
            )}
            {data?.compaction && data.compaction.count > 0 && (
              <span
                className="usage-compact-tag"
                title={`已自动压缩上下文 ${data.compaction.count} 次`}
              >
                <Minimize2 size={10} />
                <span>{data.compaction.count}</span>
              </span>
            )}
          </>
        )}
      </button>

      {popoverNode}
    </div>
  );
}
