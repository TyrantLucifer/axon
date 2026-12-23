import { useEffect, useMemo, useRef, useState } from "react";
import { ArrowDownToLine, ArrowUpToLine, Search, X } from "lucide-react";
import { BottomSheet } from "../design/BottomSheet";

export interface TurnNavItem {
  key: string;
  seq: number;
  index: number; // 1-based
  text: string;
  timestamp?: string;
}

export interface TurnSegment {
  id: string;
  title: string;
  subtitle: string;
  turns: TurnNavItem[];
}

interface Props {
  sessionTitle: string;
  turns: TurnNavItem[];
  activeTurnKey: string;
  onJumpToTurn: (key: string, seq: number) => void;
  onJumpToLatest?: () => void;
}

interface MobileSheetProps {
  open: boolean;
  onClose: () => void;
  sessionTitle: string;
  turns: TurnNavItem[];
  activeTurnKey: string;
  hasMoreAfter?: boolean;
  onJumpToTurn: (key: string, seq: number) => void;
  onJumpToLatest: () => void;
}

const WEEKDAYS_CN = ["周日", "周一", "周二", "周三", "周四", "周五", "周六"];

function parseDate(iso?: string): Date | null {
  if (!iso) return null;
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? null : d;
}

export function formatTurnHM(iso?: string): string {
  const d = parseDate(iso);
  if (!d) return "--:--";
  const hh = String(d.getHours()).padStart(2, "0");
  const mm = String(d.getMinutes()).padStart(2, "0");
  return `${hh}:${mm}`;
}

function formatDateHeading(d: Date): string {
  return `${d.getMonth() + 1}月${d.getDate()}日${WEEKDAYS_CN[d.getDay()]}`;
}

function sameCalendarDay(a: Date, b: Date): boolean {
  return (
    a.getFullYear() === b.getFullYear() &&
    a.getMonth() === b.getMonth() &&
    a.getDate() === b.getDate()
  );
}

export function compactTurnPrompt(raw: string, max = 64): string {
  const oneLine = raw.replace(/\s+/g, " ").trim();
  if (!oneLine) return "(空消息)";
  if (oneLine.length <= max) return oneLine;
  return oneLine.slice(0, max) + "…";
}

export function buildTurnSegments(turns: TurnNavItem[], sessionTitle: string): TurnSegment[] {
  if (turns.length === 0) return [];

  const GAP_MS = 90 * 60 * 1000; // 90 minutes starts a new time cluster
  const MAX_PER_SEGMENT = 18;

  const groups: TurnNavItem[][] = [];
  let cur: TurnNavItem[] = [];
  let prevDate: Date | null = null;

  for (const t of turns) {
    const d = parseDate(t.timestamp);
    const shouldSplit =
      cur.length > 0 &&
      (cur.length >= MAX_PER_SEGMENT ||
        (d && prevDate && (!sameCalendarDay(d, prevDate) || d.getTime() - prevDate.getTime() > GAP_MS)));
    if (shouldSplit) {
      groups.push(cur);
      cur = [];
    }
    cur.push(t);
    if (d) prevDate = d;
  }
  if (cur.length > 0) groups.push(cur);

  return groups.map((g, idx) => {
    const first = g[0];
    const last = g[g.length - 1];
    const d1 = parseDate(first.timestamp);
    const d2 = parseDate(last.timestamp);

    let timeRange = "";
    if (d1 && d2) {
      const hm1 = formatTurnHM(first.timestamp);
      const hm2 = formatTurnHM(last.timestamp);
      timeRange =
        hm1 === hm2
          ? `${formatDateHeading(d1)}, ${hm1}`
          : sameCalendarDay(d1, d2)
          ? `${formatDateHeading(d1)}, ${hm1} – ${hm2}`
          : `${formatDateHeading(d1)} ${hm1} – ${formatDateHeading(d2)} ${hm2}`;
    } else {
      timeRange = `第 ${first.index} – ${last.index} 轮`;
    }

    const segTitle =
      groups.length === 1
        ? sessionTitle || compactTurnPrompt(first.text, 44)
        : compactTurnPrompt(first.text, 44);

    return {
      id: `seg-${idx}`,
      title: segTitle,
      subtitle: `${timeRange} · ${g.length} 轮`,
      turns: g,
    };
  });
}

export function ConversationTurnRail({
  sessionTitle,
  turns,
  activeTurnKey,
  onJumpToTurn,
  onJumpToLatest,
}: Props) {
  const [open, setOpen] = useState(false);
  const [hoveredDotIdx, setHoveredDotIdx] = useState<number | null>(null);
  const [showAllTurns, setShowAllTurns] = useState(false);
  const [query, setQuery] = useState("");
  const closeTimerRef = useRef<number | null>(null);

  const segments = useMemo(() => buildTurnSegments(turns, sessionTitle), [turns, sessionTitle]);

  // When conversation is short/medium (<= 24 turns), each rail dot = 1 turn.
  // When long (> 24 turns), each rail dot = 1 time/day cluster so the rail stays compact and scannable.
  const dotMode: "turn" | "segment" = turns.length <= 24 ? "turn" : "segment";

  const activeTurnIndex = useMemo(() => {
    const idx = turns.findIndex((t) => t.key === activeTurnKey);
    return idx >= 0 ? idx : Math.max(0, turns.length - 1);
  }, [turns, activeTurnKey]);

  const activeSegmentIndex = useMemo(() => {
    const idx = segments.findIndex((seg) => seg.turns.some((t) => t.key === activeTurnKey));
    return idx >= 0 ? idx : Math.max(0, segments.length - 1);
  }, [segments, activeTurnKey]);

  const dotCount = dotMode === "turn" ? turns.length : segments.length;
  const activeDotIndex = dotMode === "turn" ? activeTurnIndex : activeSegmentIndex;
  const focusDotIndex = hoveredDotIdx !== null ? hoveredDotIdx : activeDotIndex;

  // Determine which segment is shown in the floating popover.
  const displayedSegment = useMemo(() => {
    if (segments.length === 0) return null;
    if (dotMode === "segment") {
      return segments[Math.min(focusDotIndex, segments.length - 1)] || segments[0];
    }
    const focusedTurn = turns[Math.min(focusDotIndex, turns.length - 1)];
    if (!focusedTurn) return segments[0];
    return segments.find((seg) => seg.turns.some((t) => t.key === focusedTurn.key)) || segments[0];
  }, [dotMode, focusDotIndex, segments, turns]);

  const visibleTurns = useMemo(() => {
    const base = showAllTurns || query.trim() ? turns : displayedSegment?.turns ?? turns;
    const q = query.trim().toLowerCase();
    if (!q) return base;
    return base.filter(
      (t) =>
        t.text.toLowerCase().includes(q) ||
        formatTurnHM(t.timestamp).includes(q) ||
        `#${t.index}`.includes(q)
    );
  }, [showAllTurns, query, turns, displayedSegment]);

  useEffect(() => {
    return () => {
      if (closeTimerRef.current) window.clearTimeout(closeTimerRef.current);
    };
  }, []);

  // Reset search when switching sessions.
  useEffect(() => {
    setQuery("");
    setShowAllTurns(false);
    setHoveredDotIdx(null);
    setOpen(false);
  }, [sessionTitle, turns.length === 0]);

  if (turns.length < 2) {
    return null;
  }

  const cancelClose = () => {
    if (closeTimerRef.current) {
      window.clearTimeout(closeTimerRef.current);
      closeTimerRef.current = null;
    }
  };

  const scheduleClose = () => {
    cancelClose();
    closeTimerRef.current = window.setTimeout(() => {
      setOpen(false);
      setHoveredDotIdx(null);
    }, 180);
  };

  const handleDotClick = (dotIdx: number) => {
    if (dotMode === "turn") {
      const target = turns[dotIdx];
      if (target) onJumpToTurn(target.key, target.seq);
    } else {
      const seg = segments[dotIdx];
      if (seg && seg.turns[0]) onJumpToTurn(seg.turns[0].key, seg.turns[0].seq);
    }
  };

  return (
    <div
      className={`turn-rail-wrap ${open ? "is-open" : ""}`}
      onMouseEnter={() => {
        cancelClose();
        setOpen(true);
      }}
      onMouseLeave={scheduleClose}
      aria-label="对话轮次快速导航"
    >
      {/* 左侧竖向圆点 / 胶囊轨道 */}
      <div className="turn-rail-track" role="navigation" aria-label="轮次时间轴">
        {Array.from({ length: dotCount }).map((_, idx) => {
          const dist = Math.abs(idx - focusDotIndex);
          const isFocus = dist === 0;
          const isNear = dist === 1;
          const isLast = idx === dotCount - 1;
          const titleHint =
            dotMode === "turn"
              ? `${formatTurnHM(turns[idx].timestamp)} · ${compactTurnPrompt(turns[idx].text, 40)}`
              : `${segments[idx].subtitle} · ${segments[idx].title}`;
          return (
            <button
              key={idx}
              type="button"
              className={`turn-rail-dot-hit ${isFocus ? "is-focus" : isNear ? "is-near" : ""} ${
                isLast ? "is-last" : ""
              }`}
              title={titleHint}
              aria-label={titleHint}
              onMouseEnter={() => {
                cancelClose();
                setHoveredDotIdx(idx);
                setOpen(true);
              }}
              onClick={() => handleDotClick(idx)}
            >
              <span className="turn-rail-dot" />
            </button>
          );
        })}
      </div>

      {/* 悬停展开的浮动轮次卡片 */}
      {open && (
        <div
          className="turn-popover"
          onMouseEnter={cancelClose}
          onMouseLeave={scheduleClose}
        >
          <div className="turn-popover-head">
            <div className="turn-popover-title-row">
              <div className="turn-popover-title" title={showAllTurns ? sessionTitle : displayedSegment?.title || sessionTitle}>
                {showAllTurns ? sessionTitle || "全部对话轮次" : displayedSegment?.title || sessionTitle}
              </div>
              <div className="turn-popover-head-actions">
                {segments.length > 1 && (
                  <button
                    type="button"
                    className={`turn-popover-mode-btn ${showAllTurns ? "active" : ""}`}
                    onClick={() => setShowAllTurns((v) => !v)}
                    title={showAllTurns ? "切换回当前时间分段" : `展开查看全部 ${turns.length} 轮`}
                  >
                    {showAllTurns ? "分段" : `全部 ${turns.length}`}
                  </button>
                )}
                <button
                  type="button"
                  className="turn-popover-mode-btn"
                  onClick={() => {
                    const first = turns[0];
                    if (first) onJumpToTurn(first.key, first.seq);
                    setOpen(false);
                    setHoveredDotIdx(null);
                  }}
                  title="跳到第 1 轮"
                >
                  开头
                </button>
                <button
                  type="button"
                  className="turn-popover-mode-btn"
                  onClick={() => {
                    if (onJumpToLatest) {
                      onJumpToLatest();
                    } else {
                      const last = turns[turns.length - 1];
                      if (last) onJumpToTurn(last.key, last.seq);
                    }
                    setOpen(false);
                    setHoveredDotIdx(null);
                  }}
                  title="直达会话尾部最新消息"
                >
                  最新
                </button>
              </div>
            </div>
            <div className="turn-popover-sub">
              {showAllTurns
                ? `共 ${turns.length} 轮对话 · ${segments.length} 个时段`
                : displayedSegment?.subtitle || `共 ${turns.length} 轮`}
            </div>

            {turns.length >= 10 && (
              <div className="turn-popover-search">
                <Search size={12} className="turn-popover-search-icon" />
                <input
                  type="text"
                  className="turn-popover-search-input"
                  placeholder={`筛选轮次（共 ${turns.length} 轮）...`}
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                />
                {query && (
                  <button
                    type="button"
                    className="turn-popover-search-clear"
                    onClick={() => setQuery("")}
                    aria-label="清空筛选"
                  >
                    <X size={11} />
                  </button>
                )}
              </div>
            )}
          </div>

          <div className="turn-popover-list">
            {visibleTurns.length === 0 ? (
              <div className="turn-popover-empty">未找到匹配的对话轮次</div>
            ) : (
              visibleTurns.map((t) => {
                const isActive = t.key === activeTurnKey;
                const isHoveredTurn = dotMode === "turn" && hoveredDotIdx !== null && turns[hoveredDotIdx]?.key === t.key;
                return (
                  <button
                    key={t.key}
                    type="button"
                    className={`turn-popover-item ${isActive ? "is-active" : ""} ${
                      isHoveredTurn ? "is-hovered" : ""
                    }`}
                    onClick={() => {
                      onJumpToTurn(t.key, t.seq);
                      setOpen(false);
                      setHoveredDotIdx(null);
                    }}
                    title={t.text}
                  >
                    <span className="turn-popover-time">{formatTurnHM(t.timestamp)}</span>
                    <span className="turn-popover-text">{compactTurnPrompt(t.text, 56)}</span>
                  </button>
                );
              })
            )}
          </div>
        </div>
      )}
    </div>
  );
}

/**
 * Mobile & compact-viewport Time Capsule Sheet.
 * Replaces hover-only desktop TurnRail with a single-hand BottomSheet featuring:
 *   - Quick jump buttons (First turn / Latest tail)
 *   - Live search across all turns in the session (powered by lightweight turn_index)
 *   - Time-clustered segments with active-turn auto-focus
 */
export function MobileTurnCapsuleSheet({
  open,
  onClose,
  sessionTitle,
  turns,
  activeTurnKey,
  hasMoreAfter = false,
  onJumpToTurn,
  onJumpToLatest,
}: MobileSheetProps) {
  const [query, setQuery] = useState("");
  const activeItemRef = useRef<HTMLButtonElement | null>(null);

  const segments = useMemo(() => buildTurnSegments(turns, sessionTitle), [turns, sessionTitle]);

  const filteredTurns = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return null;
    return turns.filter(
      (t) =>
        t.text.toLowerCase().includes(q) ||
        formatTurnHM(t.timestamp).includes(q) ||
        `#${t.index}`.includes(q) ||
        `第${t.index}轮`.includes(q)
    );
  }, [query, turns]);

  useEffect(() => {
    if (!open) {
      setQuery("");
      return;
    }
    const raf = requestAnimationFrame(() => {
      activeItemRef.current?.scrollIntoView({ block: "center" });
    });
    return () => cancelAnimationFrame(raf);
  }, [open]);

  const activeTurnIndex = useMemo(() => {
    const idx = turns.findIndex((t) => t.key === activeTurnKey);
    return idx >= 0 ? idx + 1 : turns.length;
  }, [turns, activeTurnKey]);

  return (
    <BottomSheet
      open={open}
      onClose={onClose}
      title="时间胶囊 · 轮次目录"
      subtitle={`第 ${activeTurnIndex} / ${turns.length} 轮${segments.length > 1 ? ` · ${segments.length} 个时段` : ""}`}
    >
      <div className="mobile-capsule-sheet">
        <div className="mobile-capsule-quick-row">
          <button
            type="button"
            className="mobile-capsule-quick-btn"
            disabled={turns.length === 0}
            onClick={() => {
              const first = turns[0];
              if (first) onJumpToTurn(first.key, first.seq);
              onClose();
            }}
          >
            <ArrowUpToLine size={14} />
            <span>回到开头</span>
          </button>
          <button
            type="button"
            className="mobile-capsule-quick-btn is-primary"
            onClick={() => {
              onJumpToLatest();
              onClose();
            }}
          >
            <ArrowDownToLine size={14} />
            <span>{hasMoreAfter ? "回到最新尾部" : "直达最新"}</span>
          </button>
        </div>

        {turns.length >= 6 && (
          <div className="mobile-capsule-search">
            <Search size={14} className="turn-popover-search-icon" />
            <input
              type="text"
              className="mobile-capsule-search-input"
              placeholder={`搜索本会话全部 ${turns.length} 轮（关键词 / #轮次 / 时间）…`}
              value={query}
              onChange={(e) => setQuery(e.target.value)}
            />
            {query && (
              <button
                type="button"
                className="turn-popover-search-clear"
                onClick={() => setQuery("")}
                aria-label="清空搜索"
              >
                <X size={13} />
              </button>
            )}
          </div>
        )}

        <div className="mobile-capsule-list">
          {filteredTurns ? (
            filteredTurns.length === 0 ? (
              <div className="turn-popover-empty">未找到匹配的对话轮次</div>
            ) : (
              filteredTurns.map((t) => {
                const isActive = t.key === activeTurnKey;
                return (
                  <button
                    key={t.key}
                    ref={isActive ? activeItemRef : undefined}
                    type="button"
                    className={`mobile-capsule-item ${isActive ? "is-active" : ""}`}
                    onClick={() => {
                      onJumpToTurn(t.key, t.seq);
                      onClose();
                    }}
                  >
                    <span className="mobile-capsule-idx">#{t.index}</span>
                    <span className="mobile-capsule-text">
                      {compactTurnPrompt(t.text, 72)}
                    </span>
                    <span className="mobile-capsule-time">{formatTurnHM(t.timestamp)}</span>
                  </button>
                );
              })
            )
          ) : (
            segments.map((seg) => (
              <div key={seg.id} className="mobile-capsule-group">
                {segments.length > 1 && (
                  <div className="mobile-capsule-group-head">{seg.subtitle}</div>
                )}
                {seg.turns.map((t) => {
                  const isActive = t.key === activeTurnKey;
                  return (
                    <button
                      key={t.key}
                      ref={isActive ? activeItemRef : undefined}
                      type="button"
                      className={`mobile-capsule-item ${isActive ? "is-active" : ""}`}
                      onClick={() => {
                        onJumpToTurn(t.key, t.seq);
                        onClose();
                      }}
                    >
                      <span className="mobile-capsule-idx">#{t.index}</span>
                      <span className="mobile-capsule-text">
                        {compactTurnPrompt(t.text, 72)}
                      </span>
                      <span className="mobile-capsule-time">{formatTurnHM(t.timestamp)}</span>
                    </button>
                  );
                })}
              </div>
            ))
          )}
        </div>
      </div>
    </BottomSheet>
  );
}
