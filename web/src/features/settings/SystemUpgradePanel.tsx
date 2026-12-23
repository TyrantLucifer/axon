import { useCallback, useEffect, useState, type FormEvent } from "react";
import {
  Activity,
  ArrowUpCircle,
  CheckCircle2,
  Clock,
  Cpu,
  Download,
  KeyRound,
  Loader2,
  LogOut,
  Palette,
  RefreshCw,
  Server,
  ShieldAlert,
  ShieldCheck,
  Smartphone,
  Terminal,
  Trash2,
  Wifi,
  WifiOff,
} from "lucide-react";
import { api } from "../../api/client";
import {
  THEME_PRESETS,
  ThemeMenu,
  normalizeThemeId,
} from "../../components/ThemeMenu";
import { ComplianceBadge } from "../../design/ComplianceBadge";
import { usePwaStore, type ServiceWorkerState } from "../../stores/pwaStore";
import { useUIStore } from "../../stores/uiStore";
import type { AuthMeResponse, HealthzInfo, UpgradeStatus } from "../../types";

const PIPELINE_STEPS = [
  { key: "validate", label: "1. 校验二进制", desc: "检查权限与可执行性" },
  { key: "draining", label: "2. 排空会话", desc: "等待运行中会话安全收尾" },
  { key: "backup", label: "3. 备份 .prev", desc: "保留上一稳定版本快照" },
  { key: "swapping", label: "4. 原子替换", desc: "原位替换二进制并重启" },
  { key: "verifying", label: "5. 3x Canary", desc: "连续 3 次 /healthz HTTP 200" },
  { key: "rollback", label: "6. 自动回滚", desc: "任一探针失败即刻恢复 .prev" },
] as const;

function formatDateTime(iso?: string): string {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

function formatUptime(iso?: string): string {
  if (!iso) return "";
  const ms = Date.now() - new Date(iso).getTime();
  if (!Number.isFinite(ms) || ms < 0) return "";
  const sec = Math.floor(ms / 1000);
  const days = Math.floor(sec / 86400);
  const hours = Math.floor((sec % 86400) / 3600);
  const mins = Math.floor((sec % 3600) / 60);
  if (days > 0) return `${days}d ${hours}h`;
  if (hours > 0) return `${hours}h ${mins}m`;
  return `${Math.max(1, mins)}m`;
}

function phaseBadgeInfo(phase?: string): { label: string; color: string; bg: string } {
  switch (phase) {
    case "draining":
      return { label: "排空会话中 (draining)", color: "var(--amber)", bg: "var(--amber-banner-bg)" };
    case "swapping":
      return { label: "原子替换中 (swapping)", color: "var(--accent)", bg: "var(--accent-soft)" };
    case "verifying":
      return { label: "金丝雀探测中 (verifying)", color: "var(--accent)", bg: "var(--accent-soft)" };
    case "completed":
      return { label: "升级完成 (completed)", color: "var(--ax-corp-fg)", bg: "var(--ax-corp-bg)" };
    case "rolled_back":
      return { label: "已自动回滚 (rolled_back)", color: "var(--red)", bg: "var(--red-soft)" };
    default:
      return { label: "空闲待命 (idle)", color: "var(--text-secondary)", bg: "var(--surface-elev)" };
  }
}

function swStateLabel(state: ServiceWorkerState): { label: string; color: string; bg: string } {
  switch (state) {
    case "active":
      return { label: "Service Worker 已激活", color: "var(--ax-corp-fg)", bg: "var(--ax-corp-bg)" };
    case "waiting":
      return { label: "有新版本待刷新", color: "var(--amber)", bg: "var(--amber-banner-bg)" };
    case "registering":
      return { label: "注册中…", color: "var(--accent)", bg: "var(--accent-soft)" };
    case "insecure":
      return { label: "需 HTTPS 或 localhost", color: "var(--amber)", bg: "var(--amber-banner-bg)" };
    case "error":
      return { label: "注册异常", color: "var(--red)", bg: "var(--red-soft)" };
    case "unsupported":
      return { label: "浏览器不支持", color: "var(--muted)", bg: "var(--surface-elev)" };
    default:
      return { label: "初始化中", color: "var(--text-secondary)", bg: "var(--surface-elev)" };
  }
}

export function SystemUpgradePanel() {
  const theme = useUIStore((s) => s.theme);
  const setTheme = useUIStore((s) => s.setTheme);

  const isStandalone = usePwaStore((s) => s.isStandalone);
  const isSecureContext = usePwaStore((s) => s.isSecureContext);
  const isOnline = usePwaStore((s) => s.isOnline);
  const platform = usePwaStore((s) => s.platform);
  const canPromptInstall = usePwaStore((s) => s.canPromptInstall);
  const installed = usePwaStore((s) => s.installed);
  const swState = usePwaStore((s) => s.swState);
  const swError = usePwaStore((s) => s.swError);
  const updateAvailable = usePwaStore((s) => s.updateAvailable);
  const checkingUpdate = usePwaStore((s) => s.checkingUpdate);
  const clearingCache = usePwaStore((s) => s.clearingCache);
  const promptInstall = usePwaStore((s) => s.promptInstall);
  const checkForUpdates = usePwaStore((s) => s.checkForUpdates);
  const applyUpdate = usePwaStore((s) => s.applyUpdate);
  const clearAppCaches = usePwaStore((s) => s.clearAppCaches);

  const [health, setHealth] = useState<HealthzInfo | null>(null);
  const [upgrade, setUpgrade] = useState<UpgradeStatus | null>(null);
  const [auth, setAuth] = useState<AuthMeResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);

  const [targetBinary, setTargetBinary] = useState("");
  const [targetVersion, setTargetVersion] = useState("");
  const [drainTimeoutSec, setDrainTimeoutSec] = useState(120);
  const [triggering, setTriggering] = useState(false);
  const [loggingOut, setLoggingOut] = useState(false);
  const [toast, setToast] = useState("");
  const [errorMsg, setErrorMsg] = useState("");

  const notify = (msg: string) => {
    setErrorMsg("");
    setToast(msg);
    window.setTimeout(() => setToast((cur) => (cur === msg ? "" : cur)), 4500);
  };

  const loadStatus = useCallback(async (silent = false) => {
    if (!silent) setRefreshing(true);
    try {
      const [h, u, a] = await Promise.all([
        api.healthz().catch(() => null),
        api.getUpgradeStatus().catch(() => null),
        api.authMe().catch(() => null),
      ]);
      if (h) setHealth(h);
      if (u) setUpgrade(u);
      if (a) setAuth(a);
    } finally {
      setLoading(false);
      if (!silent) setRefreshing(false);
    }
  }, []);

  useEffect(() => {
    void loadStatus(false);
  }, [loadStatus]);

  const isUpgrading =
    upgrade?.phase === "draining" ||
    upgrade?.phase === "swapping" ||
    upgrade?.phase === "verifying";

  // Poll automatically while draining / swapping / verifying
  useEffect(() => {
    if (!isUpgrading) return;
    const id = window.setInterval(() => {
      void loadStatus(true);
    }, 1500);
    return () => window.clearInterval(id);
  }, [isUpgrading, loadStatus]);

  const handleTriggerUpgrade = async (e: FormEvent) => {
    e.preventDefault();
    const bin = targetBinary.trim();
    if (!bin) {
      setErrorMsg("请填写新版本二进制路径（target_binary）");
      return;
    }
    setTriggering(true);
    setErrorMsg("");
    try {
      const st = await api.triggerUpgrade({
        target_binary: bin,
        target_version: targetVersion.trim() || undefined,
        drain_timeout_sec: drainTimeoutSec > 0 ? drainTimeoutSec : 120,
      });
      setUpgrade(st);
      notify("已启动 RSI 零损自升级流水线，正在实时轮询排空与金丝雀校验状态...");
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "触发零损自升级失败");
    } finally {
      setTriggering(false);
    }
  };

  const handleLogout = async () => {
    setLoggingOut(true);
    setErrorMsg("");
    try {
      await api.authLogout();
      notify("已退出登录，正在刷新鉴权状态...");
      await loadStatus(false);
      window.location.reload();
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "退出登录失败");
    } finally {
      setLoggingOut(false);
    }
  };

  const handleInstallPwa = async () => {
    const outcome = await promptInstall();
    if (outcome === "accepted") {
      notify("已触发 Axon 应用安装，稍后即可从桌面或主屏幕独立打开。");
    } else if (outcome === "dismissed") {
      notify("已取消本次安装，随时可在本页重新触发安装。");
    } else {
      notify("当前浏览器未触发自动安装弹窗，请参考下方平台手动安装步骤。");
    }
  };

  const handleCheckPwaUpdate = async () => {
    const result = await checkForUpdates();
    if (result === "updated") {
      notify("检测到新版应用资源，点击「立即刷新」即可生效。");
    } else if (result === "up-to-date") {
      notify("当前已是最新前端与 Service Worker 版本。");
    } else {
      notify("当前环境未启用 Service Worker（需 HTTPS 或 localhost）。");
    }
  };

  const handleClearPwaCache = async () => {
    const ok = await clearAppCaches();
    if (ok) {
      notify("已清空 Axon 静态资源缓存，下次打开将重新拉取最新资源。");
    } else {
      notify("当前没有可清理的 PWA 静态缓存。");
    }
  };

  const normalizedTheme = normalizeThemeId(theme);
  const currentThemePreset =
    THEME_PRESETS.find((t) => t.id === normalizedTheme) ?? THEME_PRESETS[0];
  const phaseBadge = phaseBadgeInfo(upgrade?.phase);
  const swBadge = swStateLabel(swState);
  const activeSessions = health?.running_sessions ?? upgrade?.running_sessions ?? 0;

  if (loading && !health) {
    return (
      <div className="empty-card">
        <Loader2 size={20} className="spin" />
        <p>正在读取 Daemon 健康状态与鉴权信息...</p>
      </div>
    );
  }

  return (
    <div style={{ maxWidth: 960, display: "flex", flexDirection: "column", gap: 16 }}>
      <div
        style={{
          display: "flex",
          alignItems: "flex-start",
          justifyContent: "space-between",
          gap: 12,
          flexWrap: "wrap",
        }}
      >
        <div>
          <h2 className="ax-page-title">系统运行态与 RSI 零损自升级</h2>
          <p className="ax-page-subtitle">
            查看 Axon Daemon 健康度、会话排空状态、无停机自升级流水线，以及身份鉴权与外观主题设置。
          </p>
        </div>
        <button
          type="button"
          className="ax-btn ax-btn-sm"
          disabled={refreshing}
          onClick={() => void loadStatus(false)}
        >
          <RefreshCw size={13} className={refreshing ? "spin" : ""} />
          <span>刷新状态</span>
        </button>
      </div>

      {toast && (
        <div className="feishu-toast" style={{ display: "flex", alignItems: "center", gap: 8 }}>
          <CheckCircle2 size={14} />
          <span>{toast}</span>
        </div>
      )}
      {errorMsg && (
        <div className="ax-guard-banner is-block" style={{ margin: 0 }} role="alert">
          <ShieldAlert size={16} />
          <div className="ax-guard-banner-body">
            <div className="ax-guard-banner-msg">{errorMsg}</div>
          </div>
        </div>
      )}

      {/* 1. Daemon Health & Drain Status Card */}
      <section className="ax-card">
        <div
          style={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            gap: 10,
            flexWrap: "wrap",
          }}
        >
          <div className="ax-card-title">
            <Server size={16} />
            <span>Daemon 健康状态与会话排空</span>
          </div>
          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            <ComplianceBadge tier={health?.zone || "general"} />
            <span
              className="ax-badge"
              style={
                health?.draining
                  ? {
                      color: "var(--amber)",
                      background: "var(--amber-banner-bg)",
                      borderColor: "var(--amber-banner-border)",
                    }
                  : {
                      color: "var(--ax-corp-fg)",
                      background: "var(--ax-corp-bg)",
                      borderColor: "var(--ax-corp-bd)",
                    }
              }
            >
              <Activity size={11} />
              <span>{health?.draining ? "排空中 (draining)" : "健康运行中"}</span>
            </span>
          </div>
        </div>

        <div className="ax-grid-3" style={{ marginTop: 14 }}>
          <div
            style={{
              padding: "11px 13px",
              borderRadius: 10,
              border: "1px solid var(--border)",
              background: "var(--rail-bg)",
            }}
          >
            <div style={{ fontSize: 11.5, color: "var(--muted)" }}>Daemon 版本</div>
            <div className="ax-mono" style={{ fontSize: 15, fontWeight: 700, marginTop: 4, color: "var(--text-strong)" }}>
              {health?.version || "dev"}
            </div>
            <div style={{ fontSize: 11.5, color: "var(--muted)", marginTop: 2 }}>
              状态：{health?.status || "ok"}
            </div>
          </div>

          <div
            style={{
              padding: "11px 13px",
              borderRadius: 10,
              border: "1px solid var(--border)",
              background: "var(--rail-bg)",
            }}
          >
            <div style={{ fontSize: 11.5, color: "var(--muted)" }}>宿主机 / SSH Host</div>
            <div
              className="ax-mono"
              style={{
                fontSize: 14,
                fontWeight: 600,
                marginTop: 4,
                color: "var(--text-strong)",
                overflow: "hidden",
                textOverflow: "ellipsis",
                whiteSpace: "nowrap",
              }}
              title={health?.ssh_host || health?.hostname || "localhost"}
            >
              {health?.ssh_host || health?.hostname || "localhost"}
            </div>
            <div style={{ fontSize: 11.5, color: "var(--muted)", marginTop: 2 }}>
              {health?.hostname && health?.ssh_host && health.hostname !== health.ssh_host
                ? `hostname: ${health.hostname}`
                : "控制面单机主控"}
            </div>
          </div>

          <div
            style={{
              padding: "11px 13px",
              borderRadius: 10,
              border: "1px solid var(--border)",
              background: "var(--rail-bg)",
            }}
          >
            <div style={{ fontSize: 11.5, color: "var(--muted)", display: "flex", alignItems: "center", gap: 4 }}>
              <Cpu size={12} />
              <span>运行中会话 / 启动时间</span>
            </div>
            <div style={{ fontSize: 15, fontWeight: 700, marginTop: 4, color: "var(--text-strong)" }}>
              {activeSessions} 个活跃会话
              {health?.started_at ? (
                <span style={{ fontSize: 12, fontWeight: 500, color: "var(--muted)", marginLeft: 8 }}>
                  已运行 {formatUptime(health.started_at)}
                </span>
              ) : null}
            </div>
            <div style={{ fontSize: 11.5, color: "var(--muted)", marginTop: 2, display: "flex", alignItems: "center", gap: 4 }}>
              <Clock size={11} />
              <span>{formatDateTime(health?.started_at)}</span>
            </div>
          </div>
        </div>
      </section>

      {/* 2. RSI Zero-Loss Self-Upgrade Card */}
      <section className="ax-card">
        <div
          style={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            gap: 10,
            flexWrap: "wrap",
          }}
        >
          <div>
            <div className="ax-card-title">
              <ArrowUpCircle size={16} />
              <span>RSI 零损自升级 (Zero-Loss Self-Upgrade)</span>
            </div>
            <p className="ax-card-desc">
              6 步安全流水线确保在不打断当前运行中会话的前提下完成平滑升级，异常时自动回滚至{" "}
              <code className="ax-mono">.prev</code>。
            </p>
          </div>
          <span
            className="ax-badge"
            style={{
              color: phaseBadge.color,
              background: phaseBadge.bg,
              borderColor: "var(--border)",
            }}
          >
            {isUpgrading && <Loader2 size={11} className="spin" />}
            <span>{phaseBadge.label}</span>
          </span>
        </div>

        {/* 6-step safety pipeline */}
        <div
          style={{
            display: "grid",
            gridTemplateColumns: "repeat(auto-fit, minmax(132px, 1fr))",
            gap: 8,
            marginTop: 14,
          }}
        >
          {PIPELINE_STEPS.map((st) => {
            const highlighted =
              upgrade?.phase === st.key ||
              (upgrade?.phase === "rolled_back" && st.key === "rollback");
            return (
              <div
                key={st.key}
                style={{
                  padding: "8px 10px",
                  borderRadius: 9,
                  border: `1px solid ${highlighted ? "var(--accent)" : "var(--border)"}`,
                  background: highlighted ? "var(--surface-elev)" : "var(--rail-bg)",
                }}
              >
                <div style={{ fontSize: 12, fontWeight: 600, color: "var(--text-strong)" }}>
                  {st.label}
                </div>
                <div style={{ fontSize: 11, color: "var(--muted)", marginTop: 2 }}>
                  {st.desc}
                </div>
              </div>
            );
          })}
        </div>

        {upgrade?.message && (
          <div
            style={{
              marginTop: 12,
              padding: "9px 12px",
              borderRadius: 9,
              border: "1px solid var(--border)",
              background: "var(--surface-elev)",
              fontSize: 12.5,
              color: "var(--text)",
              display: "flex",
              alignItems: "center",
              justifyContent: "space-between",
              gap: 10,
              flexWrap: "wrap",
            }}
          >
            <span>
              <strong>流水线状态：</strong>
              {upgrade.message}
              {upgrade.target_version ? `（目标版本：${upgrade.target_version}）` : ""}
            </span>
            {upgrade.updated_at && (
              <span style={{ fontSize: 11.5, color: "var(--muted)" }}>
                更新于 {formatDateTime(upgrade.updated_at)}
              </span>
            )}
          </div>
        )}

        <form onSubmit={(e) => void handleTriggerUpgrade(e)} style={{ marginTop: 14, display: "flex", flexDirection: "column", gap: 10 }}>
          <div className="ax-grid-3">
            <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
              <label style={{ fontSize: 12, fontWeight: 600, color: "var(--text-secondary)" }}>
                新二进制绝对路径 (target_binary) *
              </label>
              <input
                className="ax-input ax-mono"
                placeholder={`${health?.data_dir || "~/.axon"}/upgrades/axond-v1.0.14`}
                value={targetBinary}
                disabled={triggering || isUpgrading}
                onChange={(e) => setTargetBinary(e.target.value)}
              />
            </div>
            <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
              <label style={{ fontSize: 12, fontWeight: 600, color: "var(--text-secondary)" }}>
                目标版本号（可选）
              </label>
              <input
                className="ax-input ax-mono"
                placeholder="v1.0.1"
                value={targetVersion}
                disabled={triggering || isUpgrading}
                onChange={(e) => setTargetVersion(e.target.value)}
              />
            </div>
            <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
              <label style={{ fontSize: 12, fontWeight: 600, color: "var(--text-secondary)" }}>
                排空超时（秒）
              </label>
              <input
                className="ax-input ax-mono"
                type="number"
                min={10}
                max={1800}
                value={drainTimeoutSec}
                disabled={triggering || isUpgrading}
                onChange={(e) => setDrainTimeoutSec(Number(e.target.value) || 120)}
              />
            </div>
          </div>

          <div
            style={{
              display: "flex",
              alignItems: "center",
              justifyContent: "space-between",
              gap: 10,
              flexWrap: "wrap",
            }}
          >
            <div
              style={{
                display: "inline-flex",
                alignItems: "center",
                gap: 6,
                fontSize: 12,
                color: "var(--muted)",
              }}
            >
              <Terminal size={13} />
              <span>
                提示：也可直接召唤内置专家 <strong>🔄 RSI 自进化工程师</strong>（
                <code className="ax-mono">axon super spawn --preset rsi &quot;...&quot;</code>
                ）自动编码、编译并触发零损升级。
              </span>
            </div>
            <button
              type="submit"
              className="ax-btn ax-btn-primary"
              disabled={triggering || isUpgrading || !targetBinary.trim()}
            >
              {triggering || isUpgrading ? (
                <Loader2 size={14} className="spin" />
              ) : (
                <ArrowUpCircle size={14} />
              )}
              <span>{isUpgrading ? "升级进行中..." : triggering ? "提交中..." : "触发零损自升级"}</span>
            </button>
          </div>
        </form>
      </section>

      {/* 3. Auth & Appearance Card */}
      <section className="ax-card">
        <div className="ax-card-title">
          <KeyRound size={16} />
          <span>身份鉴权与外观主题</span>
        </div>

        <div className="ax-grid-2" style={{ marginTop: 14 }}>
          {/* Auth block */}
          <div
            style={{
              padding: "13px 14px",
              borderRadius: 10,
              border: "1px solid var(--border)",
              background: "var(--rail-bg)",
              display: "flex",
              flexDirection: "column",
              justifyContent: "space-between",
              gap: 10,
            }}
          >
            <div>
              <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
                <span style={{ fontSize: 12.5, fontWeight: 600, color: "var(--text-strong)", display: "inline-flex", alignItems: "center", gap: 6 }}>
                  <ShieldCheck size={14} />
                  <span>鉴权模式</span>
                </span>
                <code className="ax-badge ax-badge-general ax-mono">
                  {auth?.auth_mode || "none"}
                </code>
              </div>

              <div style={{ fontSize: 12.5, color: "var(--text-secondary)", marginTop: 8 }}>
                {auth?.principal ? (
                  <>
                    当前登录：<strong>{auth.principal.display_name || auth.principal.subject}</strong>
                    <span style={{ color: "var(--muted)" }}>
                      {" "}
                      ({auth.principal.provider}
                      {auth.principal.roles && auth.principal.roles.length > 0
                        ? ` · ${auth.principal.roles.join(", ")}`
                        : ""}
                      )
                    </span>
                  </>
                ) : auth?.auth_mode && auth.auth_mode !== "none" ? (
                  "未登录会话（仅受限只读访问）"
                ) : (
                  "本机单用户直连模式（未开启强制鉴权）"
                )}
              </div>
            </div>

            {auth && auth.auth_mode !== "none" && auth.authenticated && (
              <div>
                <button
                  type="button"
                  className="ax-btn ax-btn-sm ax-btn-danger"
                  disabled={loggingOut}
                  onClick={() => void handleLogout()}
                >
                  {loggingOut ? <Loader2 size={13} className="spin" /> : <LogOut size={13} />}
                  <span>退出当前登录</span>
                </button>
              </div>
            )}
          </div>

          {/* Theme block */}
          <div
            style={{
              padding: "13px 14px",
              borderRadius: 10,
              border: "1px solid var(--border)",
              background: "var(--rail-bg)",
              display: "flex",
              alignItems: "center",
              justifyContent: "space-between",
              gap: 12,
            }}
          >
            <div>
              <div style={{ fontSize: 12.5, fontWeight: 600, color: "var(--text-strong)", display: "inline-flex", alignItems: "center", gap: 6 }}>
                <Palette size={14} />
                <span>控制台外观主题</span>
              </div>
              <div style={{ fontSize: 12.5, color: "var(--text-secondary)", marginTop: 6 }}>
                当前主题：<strong>{currentThemePreset.name}</strong>
              </div>
              <div style={{ fontSize: 11.5, color: "var(--muted)", marginTop: 2 }}>
                {currentThemePreset.desc}
              </div>
            </div>

            <ThemeMenu
              value={normalizedTheme}
              onChange={(next) => setTheme(next)}
            />
          </div>
        </div>
      </section>
      {/* 4. PWA Desktop & Mobile App Card */}
      <section className="ax-card">
        <div
          style={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            gap: 10,
            flexWrap: "wrap",
          }}
        >
          <div>
            <div className="ax-card-title">
              <Smartphone size={16} />
              <span>桌面与移动端应用 (PWA)</span>
            </div>
            <p className="ax-card-desc">
              将 Axon 安装为独立桌面/移动应用，支持无浏览器地址栏沉浸窗口、快捷方式入口、系统未读角标与断网自动重连页。
            </p>
          </div>
          <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
            <span
              className="ax-badge"
              style={{
                color: swBadge.color,
                background: swBadge.bg,
                borderColor: "var(--border)",
              }}
            >
              <span>{swBadge.label}</span>
            </span>
            <span
              className="ax-badge"
              style={
                isOnline
                  ? {
                      color: "var(--ax-corp-fg)",
                      background: "var(--ax-corp-bg)",
                      borderColor: "var(--ax-corp-bd)",
                    }
                  : {
                      color: "var(--red)",
                      background: "var(--red-soft)",
                      borderColor: "var(--border)",
                    }
              }
            >
              {isOnline ? <Wifi size={11} /> : <WifiOff size={11} />}
              <span>{isOnline ? "在线" : "离线"}</span>
            </span>
          </div>
        </div>

        <div className="ax-grid-2" style={{ marginTop: 14 }}>
          <div
            style={{
              padding: "13px 14px",
              borderRadius: 10,
              border: "1px solid var(--border)",
              background: "var(--rail-bg)",
              display: "flex",
              flexDirection: "column",
              justifyContent: "space-between",
              gap: 10,
            }}
          >
            <div>
              <div style={{ fontSize: 12.5, fontWeight: 600, color: "var(--text-strong)" }}>
                运行模式：{isStandalone ? "独立应用窗口 (Standalone PWA)" : installed ? "已安装（当前在浏览器标签页打开）" : "浏览器标签页"}
              </div>
              <div style={{ fontSize: 12, color: "var(--text-secondary)", marginTop: 6, lineHeight: 1.55 }}>
                {isStandalone ? (
                  "你当前正以独立 PWA 应用运行 Axon，主题色、系统角标与快捷方式已自动启用。"
                ) : !isSecureContext ? (
                  <>
                    当前访问地址非安全上下文（HTTP 非 localhost），浏览器限制注册 Service Worker 与安装 PWA。建议使用 HTTPS 反向代理，或在本地通过{" "}
                    <code className="ax-mono">ssh -L 7788:127.0.0.1:7788</code> 转发后访问{" "}
                    <code className="ax-mono">http://localhost:7788</code>。
                  </>
                ) : canPromptInstall ? (
                  "当前浏览器已就绪，点击下方按钮即可一键将 Axon 安装为系统应用。"
                ) : platform === "ios-safari" ? (
                  "iOS / iPadOS 安装方式：点击 Safari 底部「分享」图标 → 选择「添加到主屏幕」→ 点击「添加」。"
                ) : platform === "macos-safari" ? (
                  "macOS Safari 安装方式：点击顶部菜单栏「文件」→「添加到程序坞…」，即可独立运行。"
                ) : (
                  "Chrome / Edge 安装方式：点击地址栏右侧的「安装 Axon」图标，或在浏览器菜单中选择「投射、保存和分享」→「将网页作为应用安装」。"
                )}
              </div>
              {swError && (
                <div style={{ fontSize: 11.5, color: "var(--red)", marginTop: 6 }}>
                  Service Worker 注册详情：{swError}
                </div>
              )}
            </div>

            <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
              {!isStandalone && canPromptInstall && (
                <button
                  type="button"
                  className="ax-btn ax-btn-sm ax-btn-primary"
                  onClick={() => void handleInstallPwa()}
                >
                  <Download size={13} />
                  <span>安装 Axon 应用</span>
                </button>
              )}
              {updateAvailable && (
                <button
                  type="button"
                  className="ax-btn ax-btn-sm ax-btn-primary"
                  onClick={() => void applyUpdate()}
                >
                  <RefreshCw size={13} />
                  <span>立即刷新至新版</span>
                </button>
              )}
            </div>
          </div>

          <div
            style={{
              padding: "13px 14px",
              borderRadius: 10,
              border: "1px solid var(--border)",
              background: "var(--rail-bg)",
              display: "flex",
              flexDirection: "column",
              justifyContent: "space-between",
              gap: 10,
            }}
          >
            <div>
              <div style={{ fontSize: 12.5, fontWeight: 600, color: "var(--text-strong)" }}>
                离线缓存与更新维护
              </div>
              <div style={{ fontSize: 12, color: "var(--text-secondary)", marginTop: 6, lineHeight: 1.55 }}>
                静态分包（<code className="ax-mono">/assets/*</code>）自动缓存以加速冷启动，HTML 入口始终网络优先以确保升级后永不加载旧分包；断网或重启时自动展示重连页。
              </div>
            </div>

            <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                disabled={checkingUpdate || swState === "unsupported" || swState === "insecure"}
                onClick={() => void handleCheckPwaUpdate()}
              >
                <RefreshCw size={13} className={checkingUpdate ? "spin" : ""} />
                <span>检查应用更新</span>
              </button>
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                disabled={clearingCache}
                onClick={() => void handleClearPwaCache()}
              >
                <Trash2 size={13} />
                <span>{clearingCache ? "清理中..." : "清除静态缓存"}</span>
              </button>
            </div>
          </div>
        </div>
      </section>
    </div>
  );
}
