import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  FileCode2,
  History,
  Loader2,
  Moon,
  Sparkles,
  X,
} from "lucide-react";
import { SelectMenu } from "./SelectMenu";
import type { DreamConfig, DreamOverview, DreamRun, SkillProposal } from "../types";

interface Props {
  onMemoryUpdated?: () => void;
}

function formatRunTime(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function formatDurationMs(ms?: number): string {
  if (!ms || ms <= 0) return "<1s";
  if (ms < 1000) return `${ms}ms`;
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

function runStatusMeta(status: string): { label: string; cls: string } {
  switch (status) {
    case "completed":
      return { label: "已完成", cls: "ok" };
    case "skipped":
      return { label: "无新会话", cls: "muted" };
    case "running":
      return { label: "复盘中", cls: "running" };
    case "failed":
      return { label: "失败", cls: "err" };
    default:
      return { label: status, cls: "muted" };
  }
}

export function DreamPanel({ onMemoryUpdated }: Props) {
  const [overview, setOverview] = useState<DreamOverview | null>(null);
  const [loading, setLoading] = useState(true);
  const [savingCfg, setSavingCfg] = useState(false);
  const [runningManual, setRunningManual] = useState(false);
  const [busyProposal, setBusyProposal] = useState<Record<string, "accept" | "dismiss">>({});
  const [expandedProposal, setExpandedProposal] = useState<Record<string, boolean>>({});
  const [draftContent, setDraftContent] = useState<Record<string, string>>({});
  const [showRuns, setShowRuns] = useState(false);
  const [toast, setToast] = useState("");
  const [errorMsg, setErrorMsg] = useState("");

  const onMemoryUpdatedRef = useRef(onMemoryUpdated);
  onMemoryUpdatedRef.current = onMemoryUpdated;

  const notify = (msg: string) => {
    setErrorMsg("");
    setToast(msg);
    window.setTimeout(() => setToast((cur) => (cur === msg ? "" : cur)), 5000);
  };

  const loadOverview = useCallback(async (silent = false) => {
    if (!silent) setLoading(true);
    try {
      const res = await fetch("/api/v1/dream");
      if (!res.ok) return;
      const data = (await res.json()) as DreamOverview;
      setOverview(data);
    } catch {
      // ignore transient errors
    } finally {
      if (!silent) setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadOverview(false);
  }, [loadOverview]);

  const cfg: DreamConfig = overview?.config ?? {
    enabled: true,
    hour: 3,
    minute: 30,
    lookback_hours: 24,
    notify_feishu: true,
    consolidate_every_days: 7,
    auto_consolidate_threshold: 24,
  };

  const consolidateDaysOptions = useMemo(
    () => [
      { value: "3", label: "每 3 天", desc: "高频整理去重" },
      { value: "7", label: "每 7 天", desc: "默认推荐 · 每周语义合并" },
      { value: "14", label: "每 14 天", desc: "双周整合" },
      { value: "30", label: "每 30 天", desc: "按月整合" },
    ],
    []
  );

  const hourOptions = useMemo(
    () =>
      Array.from({ length: 24 }, (_, h) => ({
        value: String(h),
        label: `${String(h).padStart(2, "0")} 点`,
        desc: h >= 0 && h <= 6 ? "推荐夜间空闲时段" : "本地时间",
      })),
    []
  );

  const minuteOptions = useMemo(
    () => [
      { value: "0", label: "00 分", desc: "整点触发" },
      { value: "15", label: "15 分" },
      { value: "30", label: "30 分", desc: "默认推荐" },
      { value: "45", label: "45 分" },
    ],
    []
  );

  const lookbackOptions = useMemo(
    () => [
      { value: "24", label: "过去 24 小时", desc: "默认 · 复盘今日全量会话" },
      { value: "48", label: "过去 48 小时", desc: "复盘近两天会话" },
      { value: "72", label: "过去 72 小时", desc: "复盘近三天会话" },
    ],
    []
  );

  const saveConfig = async (next: DreamConfig) => {
    setOverview((prev) => (prev ? { ...prev, config: next } : prev));
    setSavingCfg(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/dream/config", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(next),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(err.error || `保存记忆复盘配置失败 (HTTP ${res.status})`);
        return;
      }
      const saved = (await res.json()) as DreamConfig;
      setOverview((prev) => (prev ? { ...prev, config: saved } : prev));
      const pad = (n: number) => String(n).padStart(2, "0");
      notify(
        saved.enabled
          ? `已保存：每天 ${pad(saved.hour)}:${pad(saved.minute)} 空闲时自动复盘过去 ${saved.lookback_hours}h 会话`
          : "已暂停定时记忆复盘（仍可随时手动点击立即复盘）"
      );
    } catch (err) {
      setErrorMsg(`保存异常：${String(err)}`);
    } finally {
      setSavingCfg(false);
    }
  };

  const handleRunDream = async () => {
    setRunningManual(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/dream/run", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ lookback_hours: cfg.lookback_hours }),
      });
      const data = (await res.json().catch(() => ({}))) as DreamRun & {
        error?: string;
        run?: DreamRun;
      };
      await loadOverview(true);
      if (!res.ok || data.error) {
        setErrorMsg(data.error || `记忆复盘失败 (HTTP ${res.status})`);
        return;
      }
      if (data.status === "skipped") {
        notify(data.summary || "近期没有可复盘的新会话，已跳过本轮复盘");
        return;
      }
      if (
        data.memories_written > 0 ||
        (data.memories_merged ?? 0) > 0 ||
        (data.memories_archived ?? 0) > 0
      ) {
        onMemoryUpdatedRef.current?.();
      }
      notify(
        `复盘完成：回顾 ${data.sessions_reviewed} 条增量会话 · 新增 ${data.memories_written} · 合并 ${data.memories_merged ?? 0} · 归档 ${data.memories_archived ?? 0} · Skill 提案 ${data.proposals_created}`
      );
      if (data.proposals_created === 0) {
        setShowRuns(true);
      }
    } catch (err) {
      setErrorMsg(`触发记忆复盘异常：${String(err)}`);
    } finally {
      setRunningManual(false);
    }
  };

  const handleAcceptProposal = async (p: SkillProposal) => {
    setBusyProposal((prev) => ({ ...prev, [p.id]: "accept" }));
    setErrorMsg("");
    try {
      const edited = draftContent[p.id];
      const res = await fetch(`/api/v1/dream/proposals/${encodeURIComponent(p.id)}/accept`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(edited !== undefined ? { content: edited } : {}),
      });
      const data = (await res.json().catch(() => ({}))) as { error?: string };
      if (!res.ok) {
        setErrorMsg(data.error || `采纳 Skill 建议失败 (HTTP ${res.status})`);
        return;
      }
      notify(`已采纳并写入 Skill「${p.skill_name}」，并自动同步到已挂载的 Agent CLI`);
      await loadOverview(true);
    } catch (err) {
      setErrorMsg(`采纳异常：${String(err)}`);
    } finally {
      setBusyProposal((prev) => {
        const next = { ...prev };
        delete next[p.id];
        return next;
      });
    }
  };

  const handleDismissProposal = async (p: SkillProposal) => {
    setBusyProposal((prev) => ({ ...prev, [p.id]: "dismiss" }));
    setErrorMsg("");
    try {
      const res = await fetch(`/api/v1/dream/proposals/${encodeURIComponent(p.id)}/dismiss`, {
        method: "POST",
      });
      if (!res.ok) {
        const data = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(data.error || `忽略失败 (HTTP ${res.status})`);
        return;
      }
      notify(`已忽略 Skill 建议「${p.skill_name}」`);
      await loadOverview(true);
    } catch (err) {
      setErrorMsg(`操作异常：${String(err)}`);
    } finally {
      setBusyProposal((prev) => {
        const next = { ...prev };
        delete next[p.id];
        return next;
      });
    }
  };

  const pendingProposals = overview?.proposals ?? [];
  const runs = overview?.runs ?? [];
  const latestRun = runs[0];
  const isBusy = runningManual || Boolean(overview?.running);

  return (
    <section className="dream-card">
      <div className="dream-card-head">
        <div className="dream-title-wrap">
          <div className="dream-icon-box">
            <Moon size={16} />
          </div>
          <div>
            <div className="dream-title-row">
              <h3>夜间记忆复盘 &amp; Skill 自主进化</h3>
              {pendingProposals.length > 0 && (
                <span className="dream-badge accent">{pendingProposals.length} 条待审批建议</span>
              )}
            </div>
            <p>
              每天空闲时段自动复盘过去 {cfg.lookback_hours}h 会话与纠偏经验：将长期事实沉淀到下方记忆库，并将反复出现的工作流起草为 Skill 建议供你一键采纳。
            </p>
          </div>
        </div>

        <div className="dream-head-actions">
          <label className="utility-toggle">
            <input
              type="checkbox"
              checked={cfg.enabled}
              disabled={savingCfg}
              onChange={(e) => void saveConfig({ ...cfg, enabled: e.target.checked })}
            />
            <span>夜间自动运行</span>
          </label>
          <button
            type="button"
            className="btn primary sm"
            disabled={isBusy}
            onClick={() => void handleRunDream()}
            title="立即使用辅助总结模型复盘近期会话（24h 无会话时自动放宽至 72h）"
          >
            {isBusy ? <Loader2 size={13} className="spin" /> : <Sparkles size={13} />}
            <span>{isBusy ? "正在复盘整理..." : "立即复盘"}</span>
          </button>
        </div>
      </div>

      {(toast || errorMsg) && (
        <div className="dream-banners">
          {toast && (
            <div className="feishu-toast">
              <CheckCircle2 size={14} />
              <span>{toast}</span>
            </div>
          )}
          {errorMsg && <div className="engines-error">{errorMsg}</div>}
        </div>
      )}

      <div className="dream-controls-grid">
        <div className="utility-field">
          <span className="utility-field-label">触发小时</span>
          <SelectMenu
            value={String(cfg.hour)}
            options={hourOptions}
            menuTitle="记忆复盘触发小时（仅在无运行中会话时静默触发）"
            onChange={(v) => void saveConfig({ ...cfg, hour: Number(v) })}
          />
        </div>
        <div className="utility-field">
          <span className="utility-field-label">触发分钟</span>
          <SelectMenu
            value={String(cfg.minute)}
            options={minuteOptions}
            menuTitle="记忆复盘触发分钟"
            onChange={(v) => void saveConfig({ ...cfg, minute: Number(v) })}
          />
        </div>
        <div className="utility-field">
          <span className="utility-field-label">复盘时间窗</span>
          <SelectMenu
            value={String(cfg.lookback_hours)}
            options={lookbackOptions}
            menuTitle="每次记忆复盘回顾的会话时间窗口"
            onChange={(v) => void saveConfig({ ...cfg, lookback_hours: Number(v) })}
          />
        </div>
        <div className="utility-field">
          <span className="utility-field-label">语义合并周期</span>
          <SelectMenu
            value={String(cfg.consolidate_every_days ?? 7)}
            options={consolidateDaysOptions}
            menuTitle="定期全库语义聚类合并与过期归档周期（超过 24 条时也会自动触发）"
            onChange={(v) => void saveConfig({ ...cfg, consolidate_every_days: Number(v) })}
          />
        </div>
        <div className="utility-field dream-notify-field">
          <span className="utility-field-label">飞书通知</span>
          <label className="dream-checkbox-box">
            <input
              type="checkbox"
              checked={cfg.notify_feishu}
              disabled={savingCfg}
              onChange={(e) => void saveConfig({ ...cfg, notify_feishu: e.target.checked })}
            />
            <span>有新沉淀或建议时推送飞书卡片</span>
          </label>
        </div>
      </div>

      {/* Pending Skill Evolution Proposals */}
      {pendingProposals.length > 0 && (
        <div className="dream-proposals-section">
          <div className="dream-subhead">
            <span className="dream-subhead-title">
              <Sparkles size={13} />
              待你审批的 Skill 进化建议（{pendingProposals.length}）
            </span>
            <span className="dream-subhead-hint">
              采纳后将直接写入托管 Skill 并同步到 Claude / Codex / Gemini / Agy / Pi
            </span>
          </div>

          <div className="dream-proposals-list">
            {pendingProposals.map((p) => {
              const busy = busyProposal[p.id];
              const expanded = Boolean(expandedProposal[p.id]);
              const currentContent = draftContent[p.id] ?? p.content;

              return (
                <article key={p.id} className="dream-proposal-card">
                  <div className="dream-proposal-top">
                    <div className="dream-proposal-meta">
                      <span className={`dream-action-pill ${p.action === "update" ? "update" : "create"}`}>
                        {p.action === "update" ? "进化 Skill" : "新建 Skill"}
                      </span>
                      <code className="dream-skill-name">{p.skill_name}</code>
                      <strong className="dream-proposal-title">{p.title}</strong>
                    </div>
                    <span className="dream-proposal-time">{formatRunTime(p.created_at)}</span>
                  </div>

                  {p.rationale && <p className="dream-proposal-rationale">{p.rationale}</p>}

                  <div className="dream-proposal-footer">
                    <button
                      type="button"
                      className="btn ghost xs"
                      onClick={() =>
                        setExpandedProposal((prev) => ({ ...prev, [p.id]: !prev[p.id] }))
                      }
                    >
                      <FileCode2 size={12} />
                      <span>{expanded ? "收起 SKILL.md" : "预览 / 微调 SKILL.md"}</span>
                      {expanded ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
                    </button>

                    <div className="dream-proposal-actions">
                      <button
                        type="button"
                        className="btn ghost xs"
                        disabled={Boolean(busy)}
                        onClick={() => void handleDismissProposal(p)}
                      >
                        <X size={12} />
                        <span>{busy === "dismiss" ? "处理中..." : "忽略"}</span>
                      </button>
                      <button
                        type="button"
                        className="btn primary xs"
                        disabled={Boolean(busy)}
                        onClick={() => void handleAcceptProposal(p)}
                      >
                        {busy === "accept" ? (
                          <Loader2 size={12} className="spin" />
                        ) : (
                          <Sparkles size={12} />
                        )}
                        <span>{busy === "accept" ? "写入中..." : "采纳并写入 Skill"}</span>
                      </button>
                    </div>
                  </div>

                  {expanded && (
                    <div className="dream-proposal-editor">
                      <textarea
                        className="textarea mono dream-skill-textarea"
                        rows={10}
                        value={currentContent}
                        onChange={(e) =>
                          setDraftContent((prev) => ({ ...prev, [p.id]: e.target.value }))
                        }
                      />
                    </div>
                  )}
                </article>
              );
            })}
          </div>
        </div>
      )}

      {/* Recent Dream Run Footer / History */}
      <div className="dream-footer">
        <div className="dream-last-summary">
          {loading && !overview ? (
            <span className="dream-muted">
              <Loader2 size={12} className="spin" /> 正在加载记忆复盘状态...
            </span>
          ) : latestRun ? (
            <span className="dream-last-line">
              <Clock size={12} />
              <span>
                最近一次（{formatRunTime(latestRun.started_at)} ·{" "}
                {latestRun.mode === "consolidate"
                  ? "语义整理"
                  : latestRun.trigger === "nightly"
                    ? "夜间自动"
                    : "手动触发"}{" "}
                · {formatDurationMs(latestRun.duration_ms)}）：
              </span>
              <strong>
                {latestRun.mode === "consolidate"
                  ? `扫描 ${latestRun.sessions_reviewed} 条 · 合并 ${latestRun.memories_merged ?? 0} · 归档 ${latestRun.memories_archived ?? 0}`
                  : `复盘 ${latestRun.sessions_reviewed} 会话 · 新增 ${latestRun.memories_written} · 合并 ${latestRun.memories_merged ?? 0} · 归档 ${latestRun.memories_archived ?? 0} · 建议 +${latestRun.proposals_created}`}
              </strong>
            </span>
          ) : (
            <span className="dream-muted">
              尚未运行过记忆复盘，点击右上角「立即复盘」即可试跑一次。
            </span>
          )}
        </div>

        {runs.length > 0 && (
          <button
            type="button"
            className="btn ghost xs"
            onClick={() => setShowRuns((v) => !v)}
          >
            <History size={12} />
            <span>{showRuns ? "收起记录" : `查看记录 (${runs.length})`}</span>
          </button>
        )}
      </div>

      {showRuns && runs.length > 0 && (
        <div className="dream-runs-list">
          {runs.slice(0, 6).map((r) => {
            const meta = runStatusMeta(r.status);
            return (
              <div key={r.id} className="dream-run-item">
                <div className="dream-run-top">
                  <span className={`dream-run-status ${meta.cls}`}>{meta.label}</span>
                  <span className="dream-run-trigger">
                    {r.mode === "consolidate"
                      ? "全库语义整理"
                      : `${r.trigger === "nightly" ? "夜间自动" : "手动"} · ${r.lookback_hours}h 窗口`}
                  </span>
                  <span className="dream-run-stats">
                    {r.mode === "consolidate"
                      ? `扫描 ${r.sessions_reviewed} · 合并 ${r.memories_merged ?? 0} · 归档 ${r.memories_archived ?? 0}`
                      : `复盘 ${r.sessions_reviewed} · 新增 ${r.memories_written} · 合并 ${r.memories_merged ?? 0} · 归档 ${r.memories_archived ?? 0} · Skill +${r.proposals_created}`}
                  </span>
                  <span className="dream-run-time">
                    {formatRunTime(r.started_at)} ({formatDurationMs(r.duration_ms)})
                  </span>
                </div>
                {r.summary && <div className="dream-run-summary">{r.summary}</div>}
                {r.error && <div className="dream-run-err">错误：{r.error}</div>}
                {r.highlights && r.highlights.length > 0 && (
                  <ul className="dream-run-highlights">
                    {r.highlights.map((h, i) => (
                      <li key={i}>{h}</li>
                    ))}
                  </ul>
                )}
              </div>
            );
          })}
        </div>
      )}
    </section>
  );
}
