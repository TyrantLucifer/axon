import { useEffect, useMemo, useState } from "react";
import {
  ArrowUpCircle,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Cpu,
  Download,
  Loader2,
  Package,
  Power,
  RefreshCw,
  ShieldCheck,
  Star,
  Terminal,
} from "lucide-react";
import { OrganizerSettingsCard } from "./OrganizerSettingsCard";
import { SelectMenu } from "./SelectMenu";
import type {
  EngineInfo,
  EnginesOverview,
  EngineUpgradeResult,
  WatchdogConfig,
  WorkerInfo,
} from "../types";

interface Props {
  workers?: WorkerInfo[];
  onChanged?: (overview: EnginesOverview) => void;
  onSessionsUpdated?: () => void;
}

function formatTime(iso?: string): string {
  if (!iso) return "尚未检查";
  try {
    const d = new Date(iso);
    const pad = (n: number) => String(n).padStart(2, "0");
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
  } catch {
    return iso;
  }
}

function shortRegistry(reg?: string): string {
  if (!reg) return "未检测到 npm";
  return reg.replace(/^https?:\/\//, "").replace(/\/$/, "");
}

function upgradeStatusLabel(status?: string): string {
  switch (status) {
    case "upgraded":
      return "已更新";
    case "installed":
      return "已安装";
    case "up_to_date":
      return "已是最新";
    case "failed":
      return "更新失败";
    default:
      return "";
  }
}

export function EnginesPanel({ workers = [], onChanged, onSessionsUpdated }: Props) {
  const [overview, setOverview] = useState<EnginesOverview | null>(null);
  const [loading, setLoading] = useState(true);
  const [scanning, setScanning] = useState(false);
  const [upgradingAll, setUpgradingAll] = useState(false);
  const [busyEngine, setBusyEngine] = useState<Record<string, string>>({});
  const [expandedLogs, setExpandedLogs] = useState<Record<string, boolean>>({});
  const [toast, setToast] = useState("");
  const [errorMsg, setErrorMsg] = useState("");

  const [wdCfg, setWdCfg] = useState<WatchdogConfig>({
    enabled: true,
    stall_minutes: 12,
    notify_feishu: true,
  });
  const [savingWd, setSavingWd] = useState(false);

  const notify = (msg: string) => {
    setErrorMsg("");
    setToast(msg);
    window.setTimeout(() => setToast((cur) => (cur === msg ? "" : cur)), 4200);
  };

  const applyOverview = (ov: EnginesOverview) => {
    setOverview(ov);
    onChanged?.(ov);
  };

  const loadCached = async () => {
    setLoading(true);
    try {
      const res = await fetch("/api/v1/engines");
      if (res.ok) {
        const data = (await res.json()) as EnginesOverview;
        applyOverview(data);
      }
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    void loadCached();
    void (async () => {
      try {
        const wRes = await fetch("/api/v1/watchdog/config");
        if (wRes.ok) {
          const wData = (await wRes.json()) as WatchdogConfig;
          setWdCfg({
            enabled: Boolean(wData.enabled),
            stall_minutes: wData.stall_minutes || 12,
            notify_feishu: Boolean(wData.notify_feishu),
          });
        }
      } catch {
        // ignore transient fetch errors
      }
    })();
  }, []);

  const saveWatchdogConfig = async (next: WatchdogConfig) => {
    setWdCfg(next);
    setSavingWd(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/watchdog/config", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(next),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(err.error || `保存卡死守护配置失败 (HTTP ${res.status})`);
        return;
      }
      const saved = (await res.json()) as WatchdogConfig;
      setWdCfg(saved);
      notify(
        saved.enabled
          ? `卡死守护已开启：静默超过 ${saved.stall_minutes} 分钟触发告警（指数退避防刷屏）`
          : "已关闭 Worker 卡死自动守护"
      );
    } catch (err) {
      setErrorMsg(`保存异常：${String(err)}`);
    } finally {
      setSavingWd(false);
    }
  };

  const handleScan = async () => {
    setScanning(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/engines/scan", { method: "POST" });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(err.error || `扫描失败 (HTTP ${res.status})`);
        return;
      }
      const data = (await res.json()) as EnginesOverview;
      applyOverview(data);
      if (data.updates_available > 0) {
        notify(`扫描完成：已发现 ${data.installed_count} 个已安装引擎，其中 ${data.updates_available} 个有新版本可更新`);
      } else {
        notify(`扫描完成：已托管 ${data.mounted_count} / ${data.installed_count} 个引擎，均已是最新版本`);
      }
    } catch (err) {
      setErrorMsg(`扫描异常：${String(err)}`);
    } finally {
      setScanning(false);
    }
  };

  const handleUpgrade = async (eng: EngineInfo) => {
    setBusyEngine((prev) => ({ ...prev, [eng.name]: eng.installed ? "upgrade" : "install" }));
    setErrorMsg("");
    try {
      const res = await fetch(`/api/v1/engines/${encodeURIComponent(eng.name)}/upgrade`, {
        method: "POST",
      });
      const data = (await res.json().catch(() => ({}))) as {
        error?: string;
        result?: EngineUpgradeResult;
        overview?: EnginesOverview;
      };
      if (data.overview) {
        applyOverview(data.overview);
      }
      if (!res.ok || data.error) {
        setErrorMsg(data.error || `${eng.label} 更新失败 (HTTP ${res.status})`);
        if (data.result?.output) {
          setExpandedLogs((prev) => ({ ...prev, [eng.name]: true }));
        }
        return;
      }
      const r = data.result;
      if (r?.status === "installed") {
        notify(`${eng.label} 安装成功（v${r.current_version || "latest"}），已自动加入托管并可在对话中选用`);
      } else if (r?.status === "upgraded") {
        notify(`${eng.label} 已更新：v${r.previous_version || "?"} → v${r.current_version || "latest"}`);
      } else {
        notify(`${eng.label} 检查完成，当前已是最新版本${r?.current_version ? `（v${r.current_version}）` : ""}`);
      }
      if (r?.output) {
        setExpandedLogs((prev) => ({ ...prev, [eng.name]: true }));
      }
    } catch (err) {
      setErrorMsg(`${eng.label} 更新异常：${String(err)}`);
    } finally {
      setBusyEngine((prev) => {
        const next = { ...prev };
        delete next[eng.name];
        return next;
      });
    }
  };

  const handleUpgradeAll = async () => {
    setUpgradingAll(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/engines/upgrade-all", { method: "POST" });
      const data = (await res.json().catch(() => ({}))) as {
        results?: EngineUpgradeResult[];
        overview?: EnginesOverview;
        error?: string;
      };
      if (data.overview) {
        applyOverview(data.overview);
      }
      if (!res.ok || data.error) {
        setErrorMsg(data.error || `批量更新失败 (HTTP ${res.status})`);
        return;
      }
      const results = data.results ?? [];
      const okCount = results.filter((r) => r.status === "upgraded" || r.status === "installed").length;
      const failCount = results.filter((r) => r.status === "failed").length;
      if (failCount > 0) {
        setErrorMsg(`批量更新完成：成功 ${okCount} 个，失败 ${failCount} 个，可展开对应引擎日志查看详情`);
      } else if (okCount > 0) {
        notify(`已成功更新 ${okCount} 个引擎至最新版本`);
      } else {
        notify("所有已托管引擎均已是最新版本");
      }
    } catch (err) {
      setErrorMsg(`批量更新异常：${String(err)}`);
    } finally {
      setUpgradingAll(false);
    }
  };

  const handleToggleManaged = async (eng: EngineInfo) => {
    setBusyEngine((prev) => ({ ...prev, [eng.name]: "toggle" }));
    setErrorMsg("");
    try {
      const res = await fetch(`/api/v1/engines/${encodeURIComponent(eng.name)}/toggle`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ enabled: !eng.managed }),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(err.error || "切换托管状态失败");
        return;
      }
      const data = (await res.json()) as EnginesOverview;
      applyOverview(data);
      notify(!eng.managed ? `已恢复托管 ${eng.label}，现可在对话中选用` : `已停用托管 ${eng.label}，对话引擎列表已同步移除`);
    } finally {
      setBusyEngine((prev) => {
        const next = { ...prev };
        delete next[eng.name];
        return next;
      });
    }
  };

  const handleSetDefault = async (eng: EngineInfo) => {
    setBusyEngine((prev) => ({ ...prev, [eng.name]: "default" }));
    setErrorMsg("");
    try {
      const res = await fetch(`/api/v1/engines/${encodeURIComponent(eng.name)}/default`, {
        method: "POST",
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(err.error || "设置默认引擎失败");
        return;
      }
      const data = (await res.json()) as EnginesOverview;
      applyOverview(data);
      notify(`已将 ${eng.label} 设为默认对话引擎`);
    } finally {
      setBusyEngine((prev) => {
        const next = { ...prev };
        delete next[eng.name];
        return next;
      });
    }
  };

  const installedEngines = useMemo(
    () => (overview?.engines ?? []).filter((e) => e.installed),
    [overview]
  );
  const availableEngines = useMemo(
    () => (overview?.engines ?? []).filter((e) => !e.installed),
    [overview]
  );

  const defaultLabel = useMemo(() => {
    const found = (overview?.engines ?? []).find((e) => e.name === overview?.default_engine);
    return found?.label || overview?.default_engine || "未设置";
  }, [overview]);

  const renderCard = (eng: EngineInfo) => {
    const busy = busyEngine[eng.name] || (eng.upgrading ? "upgrade" : "");
    const logOpen = Boolean(expandedLogs[eng.name]);
    const hasLog = Boolean(eng.last_upgrade_log);

    return (
      <article
        key={eng.name}
        className={`engine-card ${eng.update_available ? "has-update" : ""} ${!eng.installed ? "not-installed" : ""} ${eng.installed && !eng.managed ? "paused" : ""}`}
      >
        <div className="engine-card-head">
          <div className="engine-card-title-group">
            <span className={`engine-dot w-${eng.name}`} />
            <div className="engine-card-heading">
              <div className="engine-card-name-row">
                <strong>{eng.label}</strong>
                <code className="engine-card-key">{eng.name}</code>
                {eng.is_default && (
                  <span className="engine-pill default">默认</span>
                )}
                {eng.installed ? (
                  <span className={`engine-pill ${eng.mounted ? "mounted" : "paused"}`}>
                    {eng.mounted ? "托管中" : "已停用"}
                  </span>
                ) : (
                  <span className="engine-pill muted">未安装</span>
                )}
                {eng.allow_background && eng.installed && (
                  <span className="engine-pill subtle" title="允许用于后台定时/旁听任务">
                    后台可用
                  </span>
                )}
              </div>
              <p className="engine-card-desc">{eng.description}</p>
            </div>
          </div>

          <div className="engine-card-version-block">
            {eng.installed ? (
              <>
                <div className="engine-version-line">
                  <span className="engine-ver-current">
                    {eng.installed_version ? `v${eng.installed_version}` : "已安装"}
                  </span>
                  {eng.update_available && eng.latest_version && (
                    <>
                      <span className="engine-ver-arrow">→</span>
                      <span className="engine-ver-latest">v{eng.latest_version}</span>
                    </>
                  )}
                </div>
                {eng.update_available ? (
                  <span className="engine-ver-badge update">发现新版本</span>
                ) : eng.latest_version ? (
                  <span className="engine-ver-badge ok">已是最新</span>
                ) : eng.install_source === "self" ? (
                  <span className="engine-ver-badge neutral">原位自更新</span>
                ) : null}
              </>
            ) : (
              <>
                {eng.latest_version && (
                  <div className="engine-version-line">
                    <span className="engine-ver-current">最新 v{eng.latest_version}</span>
                  </div>
                )}
                <span className="engine-ver-badge neutral">可一键安装</span>
              </>
            )}
          </div>
        </div>

        <div className="engine-card-meta">
          {eng.binary_path && (
            <div className="engine-meta-item" title={eng.real_path && eng.real_path !== eng.binary_path ? `${eng.binary_path} → ${eng.real_path}` : eng.binary_path}>
              <Terminal size={12} />
              <span className="engine-meta-mono">{eng.binary_path}</span>
            </div>
          )}
          <div className="engine-meta-item">
            <Package size={12} />
            <span>{eng.package_name ? `npm · ${eng.package_name}` : "独立二进制 · 官方自更新"}</span>
          </div>
          {eng.installed && (
            <div className="engine-meta-item">
              <ShieldCheck size={12} />
              <span>{eng.configured ? "凭证/配置就绪" : "尚未检测到本地配置"}</span>
            </div>
          )}
          {eng.mounted && eng.model_count > 0 && (
            <div className="engine-meta-item">
              <Cpu size={12} />
              <span>{eng.model_count} 个可用模型</span>
            </div>
          )}
          {eng.running_sessions > 0 && (
            <div className="engine-meta-item running">
              <span>当前 {eng.running_sessions} 个会话运行中</span>
            </div>
          )}
        </div>

        {eng.check_error && (
          <div className="engine-inline-warn">版本检查异常：{eng.check_error}</div>
        )}

        <div className="engine-card-actions">
          <div className="engine-actions-left">
            {eng.installed ? (
              <>
                {eng.can_upgrade && (
                  <button
                    type="button"
                    className={`btn sm ${eng.update_available ? "primary" : "ghost"}`}
                    disabled={Boolean(busy) || upgradingAll || eng.running_sessions > 0}
                    onClick={() => void handleUpgrade(eng)}
                    title={
                      eng.running_sessions > 0
                        ? `当前有 ${eng.running_sessions} 个会话正在使用该引擎，完成后可更新`
                        : `执行：${eng.upgrade_command}`
                    }
                  >
                    {busy === "upgrade" ? (
                      <Loader2 size={13} className="spin" />
                    ) : (
                      <ArrowUpCircle size={13} />
                    )}
                    <span>
                      {busy === "upgrade"
                        ? "更新中..."
                        : eng.update_available && eng.latest_version
                        ? `更新到 v${eng.latest_version}`
                        : eng.install_source === "self"
                        ? "检查并更新"
                        : "重新更新"}
                    </span>
                  </button>
                )}

                {eng.mounted && !eng.is_default && (
                  <button
                    type="button"
                    className="btn ghost sm"
                    disabled={Boolean(busy)}
                    onClick={() => void handleSetDefault(eng)}
                  >
                    <Star size={13} />
                    <span>设为默认</span>
                  </button>
                )}
              </>
            ) : (
              <button
                type="button"
                className="btn primary sm"
                disabled={!eng.can_install || Boolean(busy) || upgradingAll}
                onClick={() => void handleUpgrade(eng)}
                title={eng.upgrade_command ? `执行：${eng.upgrade_command}` : "需先在云端环境安装 npm"}
              >
                {busy === "install" ? (
                  <Loader2 size={13} className="spin" />
                ) : (
                  <Download size={13} />
                )}
                <span>{busy === "install" ? "安装中..." : "一键安装并托管"}</span>
              </button>
            )}
          </div>

          <div className="engine-actions-right">
            {hasLog && (
              <button
                type="button"
                className="btn ghost xs"
                onClick={() => setExpandedLogs((prev) => ({ ...prev, [eng.name]: !prev[eng.name] }))}
              >
                {logOpen ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
                <span>更新日志{eng.last_upgrade_status ? ` · ${upgradeStatusLabel(eng.last_upgrade_status)}` : ""}</span>
              </button>
            )}
            {eng.installed && (
              <button
                type="button"
                className="btn ghost xs"
                disabled={Boolean(busy)}
                onClick={() => void handleToggleManaged(eng)}
                title={eng.managed ? "停用托管后将从对话引擎选择器中隐藏，但不会卸载本地 CLI" : "恢复托管并热挂载到对话引擎选择器"}
              >
                <Power size={12} />
                <span>{eng.managed ? "停用托管" : "恢复托管"}</span>
              </button>
            )}
          </div>
        </div>

        {hasLog && logOpen && (
          <div className="engine-log-box">
            <div className="engine-log-head">
              <span>
                最近操作：{upgradeStatusLabel(eng.last_upgrade_status)}
                {eng.previous_version && eng.installed_version && eng.previous_version !== eng.installed_version
                  ? `（v${eng.previous_version} → v${eng.installed_version}）`
                  : ""}
              </span>
              <span>{formatTime(eng.last_upgrade_at)}</span>
            </div>
            <pre className="engine-log-pre">{eng.last_upgrade_log}</pre>
          </div>
        )}
      </article>
    );
  };

  return (
    <div className="page-scroll">
      <div className="page-container">
        <header className="feishu-header">
          <div>
            <h2>引擎托管中心</h2>
            <p>
              自动扫描云端已安装的 Agent CLI 并动态热挂载到对话控制面，后台每 30 分钟检测上游最新版本，支持一键更新与停用托管。
            </p>
          </div>
          <div className="engines-head-actions">
            {overview && overview.updates_available > 0 && (
              <button
                type="button"
                className="btn primary sm"
                disabled={upgradingAll || scanning}
                onClick={() => void handleUpgradeAll()}
              >
                {upgradingAll ? <Loader2 size={14} className="spin" /> : <ArrowUpCircle size={14} />}
                <span>{upgradingAll ? "批量更新中..." : `全部更新 (${overview.updates_available})`}</span>
              </button>
            )}
            <button
              type="button"
              className="btn ghost sm"
              disabled={scanning || upgradingAll}
              onClick={() => void handleScan()}
            >
              <RefreshCw size={14} className={scanning ? "spin" : ""} />
              <span>{scanning ? "扫描检测中..." : "扫描并检查更新"}</span>
            </button>
          </div>
        </header>

        {(toast || errorMsg) && (
          <div className="engines-banners">
            {toast && (
              <div className="feishu-toast">
                <CheckCircle2 size={14} />
                <span>{toast}</span>
              </div>
            )}
            {errorMsg && <div className="engines-error">{errorMsg}</div>}
          </div>
        )}

        <section className="engines-summary-grid">
          <div className="engines-stat-card">
            <span className="engines-stat-label">已托管运行</span>
            <strong className="engines-stat-val">
              {overview ? `${overview.mounted_count} / ${overview.installed_count}` : "—"}
            </strong>
            <span className="engines-stat-sub">对话列表实时热挂载</span>
          </div>
          <div className="engines-stat-card">
            <span className="engines-stat-label">可更新版本</span>
            <strong className={`engines-stat-val ${overview && overview.updates_available > 0 ? "accent" : ""}`}>
              {overview ? overview.updates_available : "—"}
            </strong>
            <span className="engines-stat-sub">
              {overview?.last_scanned_at ? `上次检查 ${formatTime(overview.last_scanned_at)}` : "后台检测中"}
            </span>
          </div>
          <div className="engines-stat-card">
            <span className="engines-stat-label">默认引擎</span>
            <strong className="engines-stat-val sm">{defaultLabel}</strong>
            <span className="engines-stat-sub">新建会话自动选用</span>
          </div>
          <div className="engines-stat-card">
            <span className="engines-stat-label">包镜像源</span>
            <strong className="engines-stat-val mono">{shortRegistry(overview?.registry)}</strong>
            <span className="engines-stat-sub">自动沿用宿主机 npm 配置</span>
          </div>
        </section>

        {/* 智能整理与后台模型中心 (Utility & Auto-Ingest Organizer) */}
        <OrganizerSettingsCard
          workers={workers}
          onNotify={notify}
          onError={setErrorMsg}
          onSessionsUpdated={onSessionsUpdated}
        />

        {/* Worker 卡死守护 (Stall Watchdog) 配置卡片 */}
        <section className="utility-card watchdog-card">
          <div className="utility-card-head">
            <div className="utility-card-title-wrap">
              <div className="utility-icon-box watchdog">
                <ShieldCheck size={16} />
              </div>
              <div>
                <h3>守护巡检（任务卡死监测）</h3>
                <p>
                  每 30 秒巡检运行中的 Agent：若长时间无任何流式输出或工具进展，自动在态势板与飞书发出诊断卡片，支持一键「停止并续跑」。
                </p>
              </div>
            </div>
            <label className="utility-toggle">
              <input
                type="checkbox"
                checked={wdCfg.enabled}
                disabled={savingWd}
                onChange={(e) =>
                  void saveWatchdogConfig({ ...wdCfg, enabled: e.target.checked })
                }
              />
              <span>开启卡死检测</span>
            </label>
          </div>

          <div className="watchdog-controls-grid">
            <div className="utility-field">
              <span className="utility-field-label">首次静默阈值（后续 1x → 2.5x → 5x 退避）</span>
              <SelectMenu
                value={String(wdCfg.stall_minutes)}
                options={[
                  { value: "5", label: "5 分钟", desc: "敏感模式 · 5m → 12.5m → 25m" },
                  { value: "12", label: "12 分钟（推荐）", desc: "默认 · 12m → 30m → 60m" },
                  { value: "20", label: "20 分钟", desc: "宽松模式 · 适合长耗时编译/评测" },
                  { value: "30", label: "30 分钟", desc: "极宽松 · 30m → 75m → 150m" },
                ]}
                menuTitle="选择 Worker 无响应多久后标记疑似卡住"
                onChange={(v) =>
                  void saveWatchdogConfig({ ...wdCfg, stall_minutes: Number(v) })
                }
              />
            </div>

            <div className="utility-field dream-notify-field">
              <span className="utility-field-label">飞书告警与远程自愈</span>
              <label className="dream-checkbox-box">
                <input
                  type="checkbox"
                  checked={wdCfg.notify_feishu}
                  disabled={savingWd}
                  onChange={(e) =>
                    void saveWatchdogConfig({ ...wdCfg, notify_feishu: e.target.checked })
                  }
                />
                <span>检测到卡死时推送飞书卡片（含「停止并续跑」按钮）</span>
              </label>
            </div>
          </div>
        </section>

        {loading && !overview ? (
          <div className="empty-card">
            <Loader2 size={20} className="spin" />
            <p>正在加载云端引擎托管状态...</p>
          </div>
        ) : (
          <>
            <section className="engines-section">
              <div className="engines-section-head">
                <h3>已发现引擎</h3>
                <span className="engines-section-count">{installedEngines.length}</span>
              </div>
              {installedEngines.length === 0 ? (
                <div className="empty-card">
                  <Cpu size={22} />
                  <p>当前未在云端 PATH 扫描到已安装的 Agent CLI，可在下方一键安装或点击右上角重新扫描。</p>
                </div>
              ) : (
                <div className="engines-list">{installedEngines.map(renderCard)}</div>
              )}
            </section>

            {availableEngines.length > 0 && (
              <section className="engines-section">
                <div className="engines-section-head">
                  <h3>可发现并安装</h3>
                  <span className="engines-section-count">{availableEngines.length}</span>
                </div>
                <div className="engines-list">{availableEngines.map(renderCard)}</div>
              </section>
            )}
          </>
        )}
      </div>
    </div>
  );
}
