import { useCallback, useEffect, useRef, useState } from "react";
import {
  Bot,
  CornerDownLeft,
  Folder,
  Loader2,
  MessageSquare,
  Search,
  User,
  X,
} from "lucide-react";
import type { TimelineSearchHit, TimelineSearchResult } from "../types";

export type SearchScope = "all" | "mine" | "sessions";

export interface TimelineSearchModalProps {
  open: boolean;
  currentSessionId: string;
  currentSessionTitle?: string;
  workerNames: Record<string, string>;
  onClose: () => void;
  onSelectHit: (hit: TimelineSearchHit) => void;
}

function formatHitTime(iso: string): string {
  if (!iso) return "";
  try {
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return "";
    const now = new Date();
    const pad = (n: number) => String(n).padStart(2, "0");
    const sameDay =
      d.getFullYear() === now.getFullYear() &&
      d.getMonth() === now.getMonth() &&
      d.getDate() === now.getDate();
    if (sameDay) {
      return `今天 ${pad(d.getHours())}:${pad(d.getMinutes())}`;
    }
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  } catch {
    return "";
  }
}

function highlightSnippet(text: string, query: string): React.ReactNode {
  const q = query.trim();
  if (!q || !text) return text;
  const terms = q
    .split(/\s+/)
    .filter((t) => t.length > 0)
    .map((t) => t.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
  if (terms.length === 0) return text;
  const re = new RegExp(`(${terms.join("|")})`, "gi");
  const parts = text.split(re);
  return parts.map((part, idx) =>
    idx % 2 === 1 ? (
      <mark key={idx} className="cmdk-highlight">
        {part}
      </mark>
    ) : (
      part
    )
  );
}

export function TimelineSearchModal({
  open,
  currentSessionId,
  currentSessionTitle,
  workerNames,
  onClose,
  onSelectHit,
}: TimelineSearchModalProps) {
  const [query, setQuery] = useState("");
  const [scope, setScope] = useState<SearchScope>("mine");
  const [onlyCurrentSession, setOnlyCurrentSession] = useState(false);
  const [hits, setHits] = useState<TimelineSearchHit[]>([]);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const [activeIdx, setActiveIdx] = useState(0);

  const inputRef = useRef<HTMLInputElement | null>(null);
  const listRef = useRef<HTMLDivElement | null>(null);
  const reqSeqRef = useRef(0);

  const fetchResults = useCallback(
    async (q: string, sc: SearchScope, curOnly: boolean, offset: number, append: boolean) => {
      const reqId = ++reqSeqRef.current;
      if (append) {
        setLoadingMore(true);
      } else {
        setLoading(true);
      }
      try {
        const params = new URLSearchParams();
        if (q.trim()) params.set("q", q.trim());
        params.set("scope", sc);
        if (curOnly && currentSessionId && sc !== "sessions") {
          params.set("session_id", currentSessionId);
        }
        params.set("limit", "25");
        params.set("offset", String(offset));

        const res = await fetch(`/api/v1/search?${params.toString()}`);
        if (!res.ok) return;
        const data = (await res.json()) as TimelineSearchResult;
        if (reqId !== reqSeqRef.current) return;
        const nextHits = Array.isArray(data.hits) ? data.hits : [];
        setHits((prev) => (append ? [...prev, ...nextHits] : nextHits));
        setHasMore(Boolean(data.has_more));
        if (!append) setActiveIdx(0);
      } finally {
        if (reqId === reqSeqRef.current) {
          setLoading(false);
          setLoadingMore(false);
        }
      }
    },
    [currentSessionId]
  );

  // Reset to calm empty-state "我最近发过的" when opening.
  useEffect(() => {
    if (!open) return;
    setQuery("");
    setScope("mine");
    setOnlyCurrentSession(false);
    setActiveIdx(0);
    window.setTimeout(() => inputRef.current?.focus(), 20);
  }, [open]);

  // Auto-switch from "mine" to "all" when user starts typing if they haven't explicitly picked sessions.
  const handleQueryChange = (val: string) => {
    const wasEmpty = query.trim() === "";
    const nowEmpty = val.trim() === "";
    setQuery(val);
    if (wasEmpty && !nowEmpty && scope === "mine") {
      setScope("all");
    } else if (!wasEmpty && nowEmpty && scope === "all") {
      setScope("mine");
    }
  };

  useEffect(() => {
    if (!open) return;
    const timer = window.setTimeout(() => {
      void fetchResults(query, scope, onlyCurrentSession, 0, false);
    }, query.trim() ? 150 : 0);
    return () => window.clearTimeout(timer);
  }, [open, query, scope, onlyCurrentSession, fetchResults]);

  // Keyboard navigation inside modal.
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        onClose();
        return;
      }
      if (e.key === "ArrowDown") {
        e.preventDefault();
        setActiveIdx((i) => Math.min(Math.max(0, hits.length - 1), i + 1));
        return;
      }
      if (e.key === "ArrowUp") {
        e.preventDefault();
        setActiveIdx((i) => Math.max(0, i - 1));
        return;
      }
      if (e.key === "Enter" && hits[activeIdx]) {
        e.preventDefault();
        onSelectHit(hits[activeIdx]);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, hits, activeIdx, onClose, onSelectHit]);

  // Keep active row visible when arrowing.
  useEffect(() => {
    if (!open || !listRef.current) return;
    const node = listRef.current.querySelector<HTMLElement>(`[data-hit-idx="${activeIdx}"]`);
    node?.scrollIntoView({ block: "nearest" });
  }, [activeIdx, open]);

  if (!open) return null;

  const isEmptyQuery = query.trim() === "";
  const sectionLabel = isEmptyQuery
    ? scope === "mine"
      ? "我最近发过的 · 个人时间线目录"
      : scope === "sessions"
      ? "最近活跃会话"
      : "最近对话时间线"
    : `搜索结果（${hits.length}${hasMore ? "+" : ""}）`;

  return (
    <div
      className="cmdk-backdrop"
      role="dialog"
      aria-modal="true"
      aria-label="全局时间线搜索"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div className="cmdk-panel">
        <div className="cmdk-input-row">
          <Search size={16} className="cmdk-search-icon" />
          <input
            ref={inputRef}
            type="text"
            className="cmdk-input"
            value={query}
            onChange={(e) => handleQueryChange(e.target.value)}
            placeholder="搜索任意历史提问、模型结论、文件名或会话标题…"
            autoComplete="off"
            spellCheck={false}
          />
          {query && (
            <button
              type="button"
              className="cmdk-clear-btn"
              onClick={() => handleQueryChange("")}
              title="清空"
            >
              <X size={14} />
            </button>
          )}
          <kbd className="cmdk-esc-kbd">Esc</kbd>
        </div>

        <div className="cmdk-toolbar">
          <div className="cmdk-scope-group" role="tablist" aria-label="搜索范围">
            {(
              [
                { id: "all", label: "全部" },
                { id: "mine", label: "我发的" },
                { id: "sessions", label: "会话" },
              ] as const
            ).map((tab) => (
              <button
                key={tab.id}
                type="button"
                role="tab"
                aria-selected={scope === tab.id}
                className={`cmdk-scope-btn ${scope === tab.id ? "active" : ""}`}
                onClick={() => setScope(tab.id)}
              >
                {tab.label}
              </button>
            ))}
          </div>

          {currentSessionId && scope !== "sessions" && (
            <button
              type="button"
              className={`cmdk-session-filter ${onlyCurrentSession ? "active" : ""}`}
              onClick={() => setOnlyCurrentSession((v) => !v)}
              title={currentSessionTitle ? `仅在「${currentSessionTitle}」中搜索` : "仅搜索当前会话"}
            >
              仅当前会话
            </button>
          )}

          <span className="cmdk-section-label">{sectionLabel}</span>
        </div>

        <div
          ref={listRef}
          className="cmdk-results"
          onScroll={(e) => {
            const el = e.currentTarget;
            if (hasMore && !loadingMore && !loading && el.scrollHeight - el.scrollTop - el.clientHeight < 120) {
              void fetchResults(query, scope, onlyCurrentSession, hits.length, true);
            }
          }}
        >
          {loading && hits.length === 0 ? (
            <div className="cmdk-empty">
              <Loader2 size={16} className="spin" />
              <span>正在检索时间线…</span>
            </div>
          ) : hits.length === 0 ? (
            <div className="cmdk-empty">
              <span>{isEmptyQuery ? "暂无可检索的历史记录" : `未找到与「${query.trim()}」匹配的记录`}</span>
            </div>
          ) : (
            <>
              {hits.map((hit, idx) => {
                const isActive = idx === activeIdx;
                const workerLabel = hit.worker ? workerNames[hit.worker] || hit.worker : "";
                return (
                  <button
                    key={`${hit.kind}-${hit.session_id}-${hit.seq ?? 0}-${idx}`}
                    type="button"
                    data-hit-idx={idx}
                    className={`cmdk-hit ${isActive ? "is-active" : ""}`}
                    onMouseEnter={() => setActiveIdx(idx)}
                    onClick={() => onSelectHit(hit)}
                  >
                    <div className="cmdk-hit-icon">
                      {hit.kind === "session" ? (
                        <MessageSquare size={14} />
                      ) : hit.role === "user" ? (
                        <User size={14} />
                      ) : (
                        <Bot size={14} />
                      )}
                    </div>
                    <div className="cmdk-hit-body">
                      <div className="cmdk-hit-line">
                        <span className="cmdk-hit-snippet">
                          {hit.kind === "session"
                            ? highlightSnippet(hit.session_title, query)
                            : highlightSnippet(hit.snippet || hit.session_title, query)}
                        </span>
                        <span className="cmdk-hit-time">{formatHitTime(hit.created_at)}</span>
                      </div>
                      <div className="cmdk-hit-meta">
                        {hit.project_name && (
                          <span className="cmdk-pill project">
                            <Folder size={10} />
                            {hit.project_name}
                          </span>
                        )}
                        <span className="cmdk-pill topic">
                          {hit.kind === "session"
                            ? hit.snippet || hit.session_id
                            : hit.session_title || hit.session_id}
                        </span>
                        {workerLabel && <span className="cmdk-pill subtle">{workerLabel}</span>}
                        {hit.seq ? <span className="cmdk-pill seq">#{hit.seq}</span> : null}
                      </div>
                    </div>
                    {isActive && (
                      <span className="cmdk-enter-hint" aria-hidden="true">
                        <CornerDownLeft size={13} />
                      </span>
                    )}
                  </button>
                );
              })}

              {hasMore && (
                <div className="cmdk-more-wrap">
                  <button
                    type="button"
                    className="btn ghost xs"
                    disabled={loadingMore}
                    onClick={() => void fetchResults(query, scope, onlyCurrentSession, hits.length, true)}
                  >
                    {loadingMore ? <Loader2 size={12} className="spin" /> : null}
                    {loadingMore ? "加载中…" : "加载更早记录"}
                  </button>
                </div>
              )}
            </>
          )}
        </div>

        <div className="cmdk-footer">
          <span>↑↓ 选择</span>
          <span>↵ 直达楼层（支持一键回到刚才位置）</span>
          <span>⌘K 随时呼出</span>
        </div>
      </div>
    </div>
  );
}
