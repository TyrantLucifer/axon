import { useEffect, useMemo, useState } from "react";
import {
  ArrowUpRight,
  BarChart3,
  Coins,
  Cpu,
  Folder,
  Gauge,
  Layers,
  Loader2,
  RefreshCw,
  ShieldCheck,
  Zap,
} from "lucide-react";
import { ComplianceBadge } from "../design/ComplianceBadge";
import type {
  QuotaWindow,
  SubscriptionQuotaOverview,
  UsageBucket,
  UsageGlobalOverview,
} from "../types";
import { formatTokensCompact, formatUSD } from "./SessionUsagePill";

interface Props {
  onOpenSession?: (sessionId: string) => void;
}

type RangeKey = "today" | "7d" | "30d" | "all";
type ScopeKey = "all" | "axon" | "external";
type ChartMetric = "tokens" | "cost";

const RANGE_OPTIONS: Array<{ key: RangeKey; label: string }> = [
  { key: "today", label: "今日" },
  { key: "7d", label: "近 7 天" },
  { key: "30d", label: "近 30 天" },
  { key: "all", label: "全部" },
];

const SCOPE_OPTIONS: Array<{ key: ScopeKey; label: string }> = [
  { key: "all", label: "全部来源" },
  { key: "axon", label: "仅 Axon 会话" },
  { key: "external", label: "仅外部日志" },
];

const ADAPTER_LABEL: Record<string, string> = {
  claude: "Claude Code",
  codex: "Codex",
  gemini: "Gemini CLI",
  agy: "Antigravity",
  deepseek: "DeepSeek Harness",
  pi: "Pi",
};

function formatExactTokens(n: number): string {
  return Math.round(n || 0).toLocaleString("en-US");
}

function shortDateLabel(isoDate: string): string {
  if (!isoDate || isoDate.length < 10) return isoDate;
  return isoDate.slice(5); // MM-DD
}

function formatTime(iso?: string): string {
  if (!iso) return "";
  try {
    const d = new Date(iso);
    const pad = (n: number) => String(n).padStart(2, "0");
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  } catch {
    return iso;
  }
}

function formatLatencyMs(ms?: number): string {
  if (!ms || !Number.isFinite(ms) || ms <= 0) return "—";
  if (ms < 1000) return `${Math.round(ms)}ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`;
  return `${(ms / 60_000).toFixed(1)}m`;
}

function formatResetCountdown(iso?: string): string {
  if (!iso) return "";
  const ts = Date.parse(iso);
  if (!Number.isFinite(ts)) return "";
  const diffMs = ts - Date.now();
  const absText = formatTime(iso);
  if (diffMs <= 0) return `已到重置时间 (${absText})`;
  const totalMins = Math.floor(diffMs / 60_000);
  const days = Math.floor(totalMins / 1440);
  const hours = Math.floor((totalMins % 1440) / 60);
  const mins = totalMins % 60;
  let rel = "";
  if (days > 0) {
    rel = hours > 0 ? `${days}天${hours}小时后` : `${days}天后`;
  } else if (hours > 0) {
    rel = mins > 0 ? `${hours}小时${mins}分后` : `${hours}小时后`;
  } else {
    rel = `${Math.max(1, mins)}分钟后`;
  }
  return `重置于 ${absText} · ${rel}`;
}

function formatQuotaPct(v: number): string {
  if (!Number.isFinite(v)) return "0%";
  const rounded = Math.round(v * 10) / 10;
  return Number.isInteger(rounded) ? `${rounded}%` : `${rounded.toFixed(1)}%`;
}

function quotaToneClass(remainingPct: number): string {
  if (remainingPct < 20) return "danger";
  if (remainingPct < 50) return "warn";
  return "ok";
}

function formatPlanLabel(plan?: string, authMode?: string): string {
  const p = (plan || "").trim();
  if (p) {
    if (p.length <= 4) return p.toUpperCase();
    return p;
  }
  if ((authMode || "").trim() === "apiKey") return "API Key";
  return "";
}

function formatCreditBalance(raw?: string): string {
  const s = (raw || "").trim();
  if (!s) return "";
  const num = Number(s);
  if (Number.isFinite(num)) {
    return num.toLocaleString("en-US", { maximumFractionDigits: 2 });
  }
  return s;
}

function groupQuotaWindows(windows: QuotaWindow[]): Array<{ group: string; items: QuotaWindow[] }> {
  const order: string[] = [];
  const map = new Map<string, QuotaWindow[]>();
  for (const w of windows) {
    const g = (w.group || "").trim();
    if (!map.has(g)) {
      order.push(g);
      map.set(g, []);
    }
    map.get(g)!.push(w);
  }
  return order.map((group) => ({ group, items: map.get(group)! }));
}

export function UsagePanel({ onOpenSession }: Props) {
  const [range, setRange] = useState<RangeKey>("30d");
  const [scope, setScope] = useState<ScopeKey>("all");
  const [chartMetric, setChartMetric] = useState<ChartMetric>("tokens");
  const [overview, setOverview] = useState<UsageGlobalOverview | null>(null);
  const [loading, setLoading] = useState(true);
  const [scanning, setScanning] = useState(false);
  const [quotas, setQuotas] = useState<SubscriptionQuotaOverview | null>(null);
  const [quotaLoading, setQuotaLoading] = useState(false);
  const [quotaError, setQuotaError] = useState("");
  const [hoveredDay, setHoveredDay] = useState<string | null>(null);
  const [toast, setToast] = useState("");

  const fetchOverview = async (r = range, sc = scope) => {
    setLoading(true);
    try {
      const res = await fetch(`/api/v1/usage?range=${encodeURIComponent(r)}&scope=${encodeURIComponent(sc)}`);
      if (res.ok) {
        setOverview((await res.json()) as UsageGlobalOverview);
      }
    } finally {
      setLoading(false);
    }
  };

  const fetchQuotas = async (refresh = false) => {
    setQuotaLoading(true);
    setQuotaError("");
    try {
      const url = refresh ? "/api/v1/usage/quotas?refresh=1" : "/api/v1/usage/quotas";
      const res = await fetch(url);
      if (res.ok) {
        setQuotas((await res.json()) as SubscriptionQuotaOverview);
      } else {
        setQuotaError(`查询订阅额度失败 (HTTP ${res.status})`);
      }
    } catch {
      setQuotaError("查询订阅额度失败，请检查守护进程连接");
    } finally {
      setQuotaLoading(false);
    }
  };

  useEffect(() => {
    void fetchOverview(range, scope);
  }, [range, scope]);

  useEffect(() => {
    void fetchQuotas(false);
  }, []);

  const handleScan = async () => {
    setScanning(true);
    setToast("");
    try {
      const res = await fetch(
        `/api/v1/usage/scan?range=${encodeURIComponent(range)}&scope=${encodeURIComponent(scope)}`,
        { method: "POST" }
      );
      if (res.ok) {
        const data = (await res.json()) as { parsed: number; overview: UsageGlobalOverview };
        setOverview(data.overview);
        setToast(
          data.parsed > 0
            ? `增量扫描完成，新解析 ${data.parsed} 个日志文件`
            : `增量扫描完成，共索引 ${data.overview.scanned_files} 个日志文件（均为最新）`
        );
        window.setTimeout(() => setToast(""), 3800);
      }
    } finally {
      setScanning(false);
    }
  };

  const dailyPoints = useMemo(() => {
    const raw = overview?.daily ?? [];
    // If "all" has many days, show last 60 days in chart to keep bars crisp.
    return raw.length > 60 ? raw.slice(raw.length - 60) : raw;
  }, [overview]);

  const maxChartVal = useMemo(() => {
    let m = 0;
    for (const d of dailyPoints) {
      const v = chartMetric === "cost" ? d.cost_usd : d.total_tokens;
      if (v > m) m = v;
    }
    return m || 1;
  }, [dailyPoints, chartMetric]);

  const activeDayPoint = useMemo(() => {
    if (!hoveredDay) return null;
    return dailyPoints.find((d) => d.date === hoveredDay) || null;
  }, [dailyPoints, hoveredDay]);

  const sum = overview?.summary;
  const totalIn = (sum?.uncached_input || 0) + (sum?.cache_read || 0) + (sum?.cache_write || 0);

  const tierCards = useMemo(() => {
    const raw = overview?.by_tier ?? [];
    const byKey = new Map<string, UsageBucket>();
    for (const b of raw) {
      byKey.set((b.key || "").toLowerCase(), b);
    }
    const empty = (key: string, label: string): UsageBucket => ({
      key,
      label,
      total_tokens: 0,
      uncached_input: 0,
      cache_read: 0,
      cache_write: 0,
      output_tokens: 0,
      cost_usd: 0,
      cache_hit_rate: 0,
      sessions: 0,
      turns: 0,
    });
    const list = [
      byKey.get("corp") ?? empty("corp", "企业合规 (corp)"),
      byKey.get("personal") ?? empty("personal", "个人订阅 (personal)"),
    ];
    const unclass = byKey.get("unclassified") ?? byKey.get("");
    if (unclass && unclass.total_tokens > 0) {
      list.push({ ...unclass, key: "unclassified", label: "历史未分层" });
    }
    return list;
  }, [overview?.by_tier]);

  const speedRows = overview?.speed_leaderboard ?? [];

  return (
    <div className="page-scroll">
      <div className="page-container">
        <header className="feishu-header">
          <div>
            <h2>Token 用量与费用统计</h2>
            <p>
              全量聚合云端与迁移的历史会话日志（Claude / Codex / Gemini / Agy / DeepSeek / Pi），按各模型官方标准 API 公开单价自动折算费用。
            </p>
          </div>
          <div className="usage-head-actions">
            <button
              type="button"
              className="btn ghost sm"
              disabled={scanning}
              onClick={() => void handleScan()}
              title="增量扫描云端与已迁移的 CLI 原始日志文件"
            >
              <RefreshCw size={14} className={scanning ? "spin" : ""} />
              <span>{scanning ? "扫描中..." : "刷新扫描"}</span>
            </button>
          </div>
        </header>

        <div className="usage-filter-bar">
          <div className="usage-seg-group" role="tablist" aria-label="时间范围">
            {RANGE_OPTIONS.map((opt) => (
              <button
                key={opt.key}
                type="button"
                role="tab"
                aria-selected={range === opt.key}
                className={`usage-seg-btn ${range === opt.key ? "active" : ""}`}
                onClick={() => setRange(opt.key)}
              >
                {opt.label}
              </button>
            ))}
          </div>

          <div className="usage-seg-group" role="tablist" aria-label="统计范围">
            {SCOPE_OPTIONS.map((opt) => (
              <button
                key={opt.key}
                type="button"
                role="tab"
                aria-selected={scope === opt.key}
                className={`usage-seg-btn ${scope === opt.key ? "active" : ""}`}
                onClick={() => setScope(opt.key)}
              >
                {opt.label}
              </button>
            ))}
          </div>

          {overview && (
            <span className="usage-scan-meta">
              {overview.scanning
                ? "后台扫描中..."
                : `已索引 ${overview.scanned_files} 个日志${overview.last_scanned_at ? ` · ${formatTime(overview.last_scanned_at)}` : ""}`}
            </span>
          )}
        </div>

        {toast && <div className="feishu-toast" style={{ marginBottom: 14 }}>{toast}</div>}

        {loading && !overview ? (
          <div className="empty-card">
            <Loader2 size={20} className="spin" />
            <p>正在聚合 Token 与费用数据...</p>
          </div>
        ) : (
          <>
            {/* 顶部 4 张核心 KPI 卡片 */}
            <section className="usage-kpi-grid">
              <div className="usage-kpi-card">
                <div className="usage-kpi-top">
                  <span>总 Token 消耗</span>
                  <Layers size={14} />
                </div>
                <strong className="usage-kpi-val" title={formatExactTokens(sum?.total_tokens || 0)}>
                  {formatTokensCompact(sum?.total_tokens || 0)}
                </strong>
                <span className="usage-kpi-sub">
                  输入 {formatTokensCompact(totalIn)} · 输出 {formatTokensCompact(sum?.output_tokens || 0)}
                </span>
              </div>

              <div className="usage-kpi-card highlight">
                <div className="usage-kpi-top">
                  <span>标准 API 折合费用</span>
                  <Coins size={14} />
                </div>
                <strong className="usage-kpi-val">{formatUSD(sum?.cost_usd || 0)}</strong>
                <span className="usage-kpi-sub">
                  按各模型官方公开 API 单价（含缓存折扣）核算
                </span>
              </div>

              <div className="usage-kpi-card">
                <div className="usage-kpi-top">
                  <span>Prompt 缓存命中率</span>
                  <Zap size={14} />
                </div>
                <strong className="usage-kpi-val">{(sum?.cache_hit_rate || 0).toFixed(1)}%</strong>
                <span className="usage-kpi-sub">
                  缓存读取 {formatTokensCompact(sum?.cache_read || 0)} · 未缓存 {formatTokensCompact(sum?.uncached_input || 0)}
                </span>
              </div>

              <div className="usage-kpi-card">
                <div className="usage-kpi-top">
                  <span>统计会话与调用</span>
                  <BarChart3 size={14} />
                </div>
                <strong className="usage-kpi-val">{sum?.session_count || 0} 会话</strong>
                <span className="usage-kpi-sub">
                  Axon {sum?.axon_sessions || 0} · 外部 {sum?.external_sessions || 0} · {(sum?.turn_count || 0).toLocaleString()} 次调用
                </span>
              </div>
            </section>

            {/* 订阅额度实时监控（按需拉取，无后台轮询） */}
            <section className="usage-card">
              <div className="usage-card-head">
                <div>
                  <h3 className="usage-card-title-icon">
                    <Gauge size={14} />
                    <span>订阅额度与限流窗口</span>
                  </h3>
                  <span className="usage-card-sub">
                    按需通过官方协议/命令实时查询（Codex app-server / Gemini CLI / Agy CLI），60s 内存缓存，不做后台轮询
                    {quotas?.fetched_at ? ` · 更新于 ${formatTime(quotas.fetched_at)}${quotas.cached ? " (缓存)" : ""}` : ""}
                  </span>
                </div>
                <button
                  type="button"
                  className="btn ghost sm"
                  disabled={quotaLoading}
                  onClick={() => void fetchQuotas(true)}
                  title="跳过 60s 缓存，实时刷新各引擎订阅额度"
                >
                  <RefreshCw size={13} className={quotaLoading ? "spin" : ""} />
                  <span>{quotaLoading ? "查询中..." : "刷新额度"}</span>
                </button>
              </div>

              {quotaError && (
                <div className="quota-error-box" style={{ marginBottom: quotas ? 10 : 0 }}>
                  {quotaError}
                </div>
              )}

              {quotaLoading && !quotas ? (
                <div className="usage-empty-mini">
                  <Loader2 size={14} className="spin" style={{ display: "inline", verticalAlign: "-2px", marginRight: 6 }} />
                  正在按需查询订阅额度...
                </div>
              ) : !quotas || quotas.items.length === 0 ? (
                !quotaError && (
                  <div className="usage-empty-mini">当前未检测到支持订阅额度查询的已挂载引擎（需安装并启用 Codex、Gemini CLI 或 Agy）。</div>
                )
              ) : (
                <div className="quota-engine-grid">
                  {quotas.items.map((item) => {
                    const planText = formatPlanLabel(item.plan_type, item.auth_mode);
                    const grouped = groupQuotaWindows(item.windows ?? []);
                    return (
                      <div key={item.adapter} className="quota-engine-card">
                        <div className="quota-engine-head">
                          <div className="quota-engine-title">
                            <span className={`engine-dot w-${item.adapter}`} />
                            <strong>{item.label || ADAPTER_LABEL[item.adapter] || item.adapter}</strong>
                            {planText && <span className="quota-badge plan">{planText}</span>}
                            {item.protocol && <span className="quota-badge proto">{item.protocol}</span>}
                          </div>
                          <div className="quota-engine-extras">
                            {item.credits?.has_credits && (
                              <span className="quota-badge credit" title="附加 Credits 余额">
                                {item.credits.unlimited
                                  ? "Credits 无限"
                                  : item.credits.balance
                                    ? `Credits ${formatCreditBalance(item.credits.balance)}`
                                    : "Credits 可用"}
                              </span>
                            )}
                            {(item.reset_credits ?? 0) > 0 && (
                              <span className="quota-badge credit" title="可用免费限额重置次数">
                                {item.reset_credits} 次重置券
                              </span>
                            )}
                          </div>
                        </div>

                        {!item.available ? (
                          <div className="quota-error-box">
                            {item.error || "暂未获取到额度数据（请确认对应 CLI 已登录）"}
                          </div>
                        ) : (
                          <div className="quota-groups">
                            {grouped.map((g) => (
                              <div key={g.group || "_default"} className="quota-group-block">
                                {g.group && grouped.length > 1 && (
                                  <div className="quota-group-name">{g.group}</div>
                                )}
                                <div className="quota-window-list">
                                  {g.items.map((w) => {
                                    const tone = quotaToneClass(w.remaining_percent);
                                    const resetHint = formatResetCountdown(w.resets_at);
                                    return (
                                      <div key={w.id || `${g.group}-${w.label}`} className="quota-window-item">
                                        <div className="quota-window-top">
                                          <span className="quota-window-label">{w.label}</span>
                                          <span className={`quota-window-pct ${tone}`}>
                                            剩余 {formatQuotaPct(w.remaining_percent)}
                                            <em className="quota-window-used">（已用 {formatQuotaPct(w.used_percent)}）</em>
                                          </span>
                                        </div>
                                        <div className="quota-bar-track">
                                          <div
                                            className={`quota-bar-fill ${tone}`}
                                            style={{ width: `${Math.max(0, Math.min(100, w.remaining_percent))}%` }}
                                          />
                                        </div>
                                        {resetHint && <div className="quota-window-reset">{resetHint}</div>}
                                      </div>
                                    );
                                  })}
                                </div>
                              </div>
                            ))}
                          </div>
                        )}

                        {item.note && <div className="quota-engine-note">{item.note}</div>}
                      </div>
                    );
                  })}
                </div>
              )}
            </section>

            {/* 每日趋势图 */}
            <section className="usage-card">
              <div className="usage-card-head">
                <div>
                  <h3>每日消耗趋势</h3>
                  <span className="usage-card-sub">
                    {activeDayPoint
                      ? `${activeDayPoint.date}：${formatTokensCompact(activeDayPoint.total_tokens)} tokens · ${formatUSD(activeDayPoint.cost_usd)} · ${activeDayPoint.turns} 次调用`
                      : "悬停柱状查看单日 Token 与折合费用明细"}
                  </span>
                </div>
                <div className="usage-seg-group sm">
                  <button
                    type="button"
                    className={`usage-seg-btn ${chartMetric === "tokens" ? "active" : ""}`}
                    onClick={() => setChartMetric("tokens")}
                  >
                    按 Token
                  </button>
                  <button
                    type="button"
                    className={`usage-seg-btn ${chartMetric === "cost" ? "active" : ""}`}
                    onClick={() => setChartMetric("cost")}
                  >
                    按费用 ($)
                  </button>
                </div>
              </div>

              {dailyPoints.length === 0 ? (
                <div className="usage-empty-mini">所选时间范围内暂无用量记录</div>
              ) : (
                <div className="usage-chart-wrap">
                  <div className="usage-chart-bars" role="img" aria-label="每日 Token 消耗柱状图">
                    {dailyPoints.map((d, idx) => {
                      const val = chartMetric === "cost" ? d.cost_usd : d.total_tokens;
                      const hPct = val > 0 ? Math.max(4, (val / maxChartVal) * 100) : 0;
                      const showLabel =
                        dailyPoints.length <= 10 ||
                        idx === 0 ||
                        idx === dailyPoints.length - 1 ||
                        idx % Math.ceil(dailyPoints.length / 7) === 0;
                      return (
                        <div
                          key={d.date}
                          className={`usage-bar-col ${hoveredDay === d.date ? "hovered" : ""}`}
                          onMouseEnter={() => setHoveredDay(d.date)}
                          onMouseLeave={() => setHoveredDay((cur) => (cur === d.date ? null : cur))}
                          title={`${d.date}\nToken: ${formatExactTokens(d.total_tokens)}\n费用: ${formatUSD(d.cost_usd)}\n调用: ${d.turns} 次`}
                        >
                          <div className="usage-bar-slot">
                            <div className="usage-bar-rect" style={{ height: `${hPct}%` }} />
                          </div>
                          <span className="usage-bar-xlabel">{showLabel ? shortDateLabel(d.date) : ""}</span>
                        </div>
                      );
                    })}
                  </div>
                </div>
              )}
            </section>

            {/* 合规分层用量对比 (corp vs personal) */}
            <section className="usage-card">
              <div className="usage-card-head">
                <div className="usage-card-title-icon">
                  <ShieldCheck size={14} />
                  <h3>合规分层用量对比（企业合规 vs 个人订阅）</h3>
                </div>
                <span className="usage-card-sub">按引擎信任分层实时统计 Token、缓存命中率与折合费用</span>
              </div>
              <div className={tierCards.length >= 3 ? "ax-grid-3" : "ax-grid-2"}>
                {tierCards.map((bucket) => {
                  const totalTok = sum?.total_tokens || 0;
                  const sharePct = totalTok > 0 ? (bucket.total_tokens / totalTok) * 100 : 0;
                  const isCorp = bucket.key === "corp";
                  const isPersonal = bucket.key === "personal";
                  return (
                    <div
                      key={bucket.key}
                      style={{
                        padding: "13px 15px",
                        borderRadius: 10,
                        border: "1px solid var(--border)",
                        background: "var(--rail-bg)",
                        display: "flex",
                        flexDirection: "column",
                        gap: 10,
                      }}
                    >
                      <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
                        {isCorp || isPersonal ? (
                          <ComplianceBadge tier={bucket.key} />
                        ) : (
                          <span className="ax-badge ax-badge-general">{bucket.label || "历史未分层"}</span>
                        )}
                        <span className="ax-mono" style={{ fontSize: 12, color: "var(--muted)" }}>
                          占比 {sharePct.toFixed(1)}%
                        </span>
                      </div>
                      <div style={{ display: "flex", alignItems: "baseline", justifyContent: "space-between", gap: 8 }}>
                        <strong style={{ fontSize: 20, color: "var(--text-strong)" }} title={formatExactTokens(bucket.total_tokens)}>
                          {formatTokensCompact(bucket.total_tokens)} <span style={{ fontSize: 12, fontWeight: 500, color: "var(--muted)" }}>tokens</span>
                        </strong>
                        <strong className="ax-mono" style={{ fontSize: 14, color: "var(--text-strong)" }}>
                          {formatUSD(bucket.cost_usd)}
                        </strong>
                      </div>
                      <div className="usage-rank-bar">
                        <div
                          className="usage-rank-fill"
                          style={{
                            width: `${bucket.total_tokens > 0 ? Math.max(2, sharePct) : 0}%`,
                            background: isCorp
                              ? "var(--ax-corp-fg)"
                              : isPersonal
                              ? "var(--ax-personal-fg)"
                              : "var(--muted)",
                          }}
                        />
                      </div>
                      <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8, fontSize: 12, color: "var(--muted)", flexWrap: "wrap" }}>
                        <span>{bucket.sessions} 会话 · {bucket.turns.toLocaleString()} 次调用</span>
                        <span>缓存命中 {(bucket.cache_hit_rate || 0).toFixed(1)}%</span>
                      </div>
                    </div>
                  );
                })}
              </div>
            </section>

            {/* 引擎速度天梯榜 (Engine Speed Leaderboard) */}
            <section className="usage-card">
              <div className="usage-card-head">
                <div className="usage-card-title-icon">
                  <Gauge size={14} />
                  <h3>引擎速度天梯榜（Engine Speed Leaderboard）</h3>
                </div>
                <span className="usage-card-sub">
                  按真实流式遥测聚合吞吐速率（TPS）与首字延迟（P50 / P95 TTFT）
                </span>
              </div>
              {speedRows.length === 0 ? (
                <div className="usage-empty-mini">
                  所选时间范围内暂无速度遥测样本（新对话完成后自动记录 TTFT 与 TPS）
                </div>
              ) : (
                <div className="ax-table-wrap">
                  <table className="ax-table">
                    <thead>
                      <tr>
                        <th>引擎</th>
                        <th>模型</th>
                        <th>分层</th>
                        <th style={{ textAlign: "right" }}>Avg TPS</th>
                        <th style={{ textAlign: "right" }}>P50 TTFT</th>
                        <th style={{ textAlign: "right" }}>P95 TTFT</th>
                        <th style={{ textAlign: "right" }}>平均耗时</th>
                        <th style={{ textAlign: "right" }}>轮次</th>
                      </tr>
                    </thead>
                    <tbody>
                      {speedRows.map((row) => (
                        <tr key={`${row.adapter}:${row.model}:${row.trust_tier}`}>
                          <td>
                            <span className="usage-sess-engine">
                              <span className={`engine-dot w-${row.adapter}`} />
                              <strong>{ADAPTER_LABEL[row.adapter] || row.adapter}</strong>
                            </span>
                          </td>
                          <td>
                            <code className="usage-model-code">{row.model || "—"}</code>
                          </td>
                          <td>
                            <ComplianceBadge tier={row.trust_tier} compact />
                          </td>
                          <td className="ax-mono" style={{ textAlign: "right", fontWeight: 600 }}>
                            {row.avg_tps > 0 ? `${row.avg_tps.toFixed(1)} tok/s` : "—"}
                          </td>
                          <td className="ax-mono" style={{ textAlign: "right" }}>
                            {formatLatencyMs(row.p50_ttft_ms)}
                          </td>
                          <td className="ax-mono" style={{ textAlign: "right" }}>
                            {formatLatencyMs(row.p95_ttft_ms)}
                          </td>
                          <td className="ax-mono" style={{ textAlign: "right" }}>
                            {formatLatencyMs(row.avg_duration_ms)}
                          </td>
                          <td className="ax-mono" style={{ textAlign: "right" }}>
                            {row.turn_count.toLocaleString()}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </section>

            {/* 引擎分布 + 项目分布 */}
            <div className="usage-grid-2">
              <section className="usage-card">
                <div className="usage-card-head">
                  <div className="usage-card-title-icon">
                    <Cpu size={14} />
                    <h3>按引擎分布</h3>
                  </div>
                </div>
                {(overview?.by_adapter ?? []).length === 0 ? (
                  <div className="usage-empty-mini">暂无数据</div>
                ) : (
                  <div className="usage-rank-list">
                    {(overview?.by_adapter ?? []).map((ab) => {
                      const pct = sum && sum.total_tokens > 0 ? (ab.total_tokens / sum.total_tokens) * 100 : 0;
                      return (
                        <div key={ab.adapter} className="usage-rank-item">
                          <div className="usage-rank-top">
                            <span className="usage-rank-name">
                              <span className={`engine-dot w-${ab.adapter}`} />
                              <strong>{ADAPTER_LABEL[ab.adapter] || ab.adapter}</strong>
                              <span className="usage-rank-meta">{ab.sessions} 会话 · 缓存 {ab.cache_hit_rate.toFixed(0)}%</span>
                            </span>
                            <span className="usage-rank-nums">
                              <strong>{formatTokensCompact(ab.total_tokens)}</strong>
                              <span className="usage-rank-cost">{formatUSD(ab.cost_usd)}</span>
                            </span>
                          </div>
                          <div className="usage-rank-bar">
                            <div className="usage-rank-fill" style={{ width: `${Math.max(2, pct)}%` }} />
                          </div>
                        </div>
                      );
                    })}
                  </div>
                )}
              </section>

              <section className="usage-card">
                <div className="usage-card-head">
                  <div className="usage-card-title-icon">
                    <Folder size={14} />
                    <h3>按项目空间分布</h3>
                  </div>
                </div>
                {(overview?.by_project ?? []).length === 0 ? (
                  <div className="usage-empty-mini">暂无数据</div>
                ) : (
                  <div className="usage-rank-list">
                    {(overview?.by_project ?? []).map((pb) => {
                      const pct = sum && sum.total_tokens > 0 ? (pb.total_tokens / sum.total_tokens) * 100 : 0;
                      return (
                        <div key={pb.project_id || pb.project_name} className="usage-rank-item">
                          <div className="usage-rank-top">
                            <span className="usage-rank-name">
                              <strong>{pb.project_name}</strong>
                              <span className="usage-rank-meta">{pb.sessions} 会话 · {pb.turns} 次调用</span>
                            </span>
                            <span className="usage-rank-nums">
                              <strong>{formatTokensCompact(pb.total_tokens)}</strong>
                              <span className="usage-rank-cost">{formatUSD(pb.cost_usd)}</span>
                            </span>
                          </div>
                          <div className="usage-rank-bar">
                            <div className="usage-rank-fill" style={{ width: `${Math.max(2, pct)}%` }} />
                          </div>
                        </div>
                      );
                    })}
                  </div>
                )}
              </section>
            </div>

            {/* 模型明细 */}
            {(overview?.by_model ?? []).length > 0 && (
              <section className="usage-card">
                <div className="usage-card-head">
                  <h3>按模型统计</h3>
                  <span className="usage-card-sub">Top {(overview?.by_model ?? []).length} 活跃模型</span>
                </div>
                <div className="usage-table-wrap">
                  <table className="usage-table">
                    <thead>
                      <tr>
                        <th>模型</th>
                        <th>引擎</th>
                        <th className="num">调用次数</th>
                        <th className="num">缓存命中率</th>
                        <th className="num">总 Token</th>
                        <th className="num">折合费用</th>
                      </tr>
                    </thead>
                    <tbody>
                      {(overview?.by_model ?? []).map((m) => (
                        <tr key={`${m.adapter}:${m.model}`}>
                          <td><code className="usage-model-code">{m.model}</code></td>
                          <td>{ADAPTER_LABEL[m.adapter] || m.adapter}</td>
                          <td className="num">{m.turns.toLocaleString()}</td>
                          <td className="num">{m.cache_hit_rate.toFixed(1)}%</td>
                          <td className="num"><strong>{formatTokensCompact(m.total_tokens)}</strong></td>
                          <td className="num">{formatUSD(m.cost_usd)}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </section>
            )}

            {/* Top 消耗会话 */}
            <section className="usage-card">
              <div className="usage-card-head">
                <h3>高消耗会话 Top {(overview?.top_sessions ?? []).length}</h3>
                <span className="usage-card-sub">已认领到 Axon 的会话可直接点击进入对话</span>
              </div>
              {(overview?.top_sessions ?? []).length === 0 ? (
                <div className="usage-empty-mini">暂无会话用量记录</div>
              ) : (
                <div className="usage-table-wrap">
                  <table className="usage-table">
                    <thead>
                      <tr>
                        <th>会话</th>
                        <th>引擎 / 模型</th>
                        <th>项目</th>
                        <th className="num">最近上下文</th>
                        <th className="num">总 Token</th>
                        <th className="num">折合费用</th>
                      </tr>
                    </thead>
                    <tbody>
                      {(overview?.top_sessions ?? []).map((item) => {
                        const ctxPct =
                          item.context_tokens && item.context_window
                            ? Math.min(100, (item.context_tokens / item.context_window) * 100)
                            : 0;
                        return (
                          <tr key={item.key}>
                            <td className="usage-sess-cell">
                              {item.adopted && item.session_id && onOpenSession ? (
                                <button
                                  type="button"
                                  className="usage-sess-link"
                                  onClick={() => onOpenSession(item.session_id!)}
                                  title="打开该会话"
                                >
                                  <span>{item.title}</span>
                                  <ArrowUpRight size={12} />
                                </button>
                              ) : (
                                <span className="usage-sess-plain" title={item.title}>
                                  {item.title}
                                  <em className="usage-ext-tag">外部</em>
                                </span>
                              )}
                            </td>
                            <td>
                              <span className="usage-sess-engine">
                                <span className={`engine-dot w-${item.adapter}`} />
                                <span>{ADAPTER_LABEL[item.adapter] || item.adapter}</span>
                                {item.model && <code className="usage-model-mini">{item.model.split("/").pop()}</code>}
                              </span>
                            </td>
                            <td className="usage-proj-cell">{item.project_name || "—"}</td>
                            <td className="num">
                              {item.context_tokens && item.context_window
                                ? `${formatTokensCompact(item.context_tokens)} (${Math.round(ctxPct)}%)`
                                : "—"}
                            </td>
                            <td className="num"><strong>{formatTokensCompact(item.total_tokens)}</strong></td>
                            <td className="num">{formatUSD(item.cost_usd)}</td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </section>
          </>
        )}
      </div>
    </div>
  );
}
