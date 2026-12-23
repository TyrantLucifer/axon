import { useEffect, useMemo, useRef, useState } from "react";
import { useLocation } from "wouter";
import QRCode from "qrcode";
import {
  BookOpen,
  Bot,
  CheckCircle2,
  KeyRound,
  LayoutGrid,
  Power,
  QrCode,
  Radio,
  RefreshCw,
  Send,
  Settings2,
  ShieldAlert,
  X,
} from "lucide-react";
import type {
  AgentPreset,
  FeishuAutoDispatchConfig,
  FeishuAutoDispatchStatus,
  FeishuChatItem,
  FeishuRegisterStateView,
  FeishuStatusView,
  FeishuWorkspace,
  Project,
  WorkerInfo,
} from "../types";
import { withBasePath } from "../utils/basePath";
import { FeishuConnectionTab } from "./feishu/FeishuConnectionTab";
import { FeishuSetupPanel } from "./feishu/FeishuSetupPanel";
import { FeishuWatchlistTab } from "./feishu/FeishuWatchlistTab";
import { FeishuWorkspaceTab } from "./feishu/FeishuWorkspaceTab";
import {
  DEFAULT_AUTODISPATCH_CONFIG,
  buildFeishuSummaryMetrics,
  formatKeywordsInput,
  getOpenConsoleBase,
  isAutoDispatchDirty,
  isWatchlistDirty,
  needsConnectionAttention,
  parseKeywordsInput,
  type FeishuTabId,
} from "./feishu/feishuHelpers";

interface FeishuPanelProps {
  onOpenSession?: (sessionID: string) => void;
}

export function FeishuPanel({ onOpenSession }: FeishuPanelProps = {}) {
  const [, setLocation] = useLocation();
  const [activeTab, setActiveTab] = useState<FeishuTabId>("connection");

  const [status, setStatus] = useState<FeishuStatusView | null>(null);
  const [query, setQuery] = useState("");
  const queryRef = useRef("");
  const [chats, setChats] = useState<FeishuChatItem[]>([]);
  const [searchIdentity, setSearchIdentity] = useState<string>("");
  const [searchHint, setSearchHint] = useState<string>("");
  const [loadingChats, setLoadingChats] = useState(false);

  const [selectedIDs, setSelectedIDs] = useState<string[]>([]);
  const [includeShortcuts, setIncludeShortcuts] = useState(true);
  const [ingestorEnabled, setIngestorEnabled] = useState(false);
  const [savingWatchlist, setSavingWatchlist] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [toast, setToast] = useState<string>("");
  const [errorMsg, setErrorMsg] = useState<string>("");

  // Native Bot setup / QR one-click registration state
  const [setupOpen, setSetupOpen] = useState(false);
  const [setupTab, setSetupTab] = useState<"qr" | "manual">("qr");
  const [brand, setBrand] = useState("feishu");
  const [qrAppName, setQrAppName] = useState("{user}的 Axon 助手");
  const [regState, setRegState] = useState<FeishuRegisterStateView | null>(null);
  const [qrDataUrl, setQrDataUrl] = useState("");
  const [startingReg, setStartingReg] = useState(false);

  // Manual bind & general config state
  const [appIdInput, setAppIdInput] = useState("");
  const [appSecretInput, setAppSecretInput] = useState("");
  const [ownerOpenIdInput, setOwnerOpenIdInput] = useState("");
  const [savingConfig, setSavingConfig] = useState(false);
  const [savingTraceMode, setSavingTraceMode] = useState(false);
  const [publicUrlInput, setPublicUrlInput] = useState("");
  const [savingPublicUrl, setSavingPublicUrl] = useState(false);
  const [testingMsg, setTestingMsg] = useState(false);

  // OAuth helper state
  const [oauthLoading, setOauthLoading] = useState(false);
  const pollTimerRef = useRef<number | null>(null);
  const overviewRef = useRef<HTMLElement | null>(null);

  // Concurrent Topic Group Workspaces state
  const [workspaces, setWorkspaces] = useState<FeishuWorkspace[]>([]);
  const [projects, setProjects] = useState<Project[]>([]);
  const [creatingWorkspace, setCreatingWorkspace] = useState(false);

  // Self-command recognition & autonomous alert auto-dispatch state
  const [adStatus, setAdStatus] = useState<FeishuAutoDispatchStatus | null>(null);
  const [adConfig, setAdConfig] = useState<FeishuAutoDispatchConfig>(DEFAULT_AUTODISPATCH_CONFIG);
  const [adKeywordsInput, setAdKeywordsInput] = useState("");
  const [savingAutoDispatch, setSavingAutoDispatch] = useState(false);
  const [presets, setPresets] = useState<AgentPreset[]>([]);
  const [workers, setWorkers] = useState<WorkerInfo[]>([]);

  const updateQuery = (next: string) => {
    queryRef.current = next;
    setQuery(next);
  };

  const showToast = (msg: string) => {
    setErrorMsg("");
    setToast(msg);
    window.setTimeout(() => setToast((cur) => (cur === msg ? "" : cur)), 3600);
  };

  const loadAutoDispatch = async () => {
    try {
      const [adRes, presetRes, workerRes] = await Promise.all([
        fetch("/api/v1/feishu/autodispatch"),
        fetch("/api/v1/agents"),
        fetch("/api/v1/workers"),
      ]);
      if (adRes.ok) {
        const d = (await adRes.json()) as FeishuAutoDispatchStatus;
        setAdStatus(d);
        if (d.config) {
          setAdConfig(d.config);
          setAdKeywordsInput(formatKeywordsInput(d.config.auto_alert_keywords));
        }
      }
      if (presetRes.ok) {
        const p = (await presetRes.json()) as { presets?: AgentPreset[] };
        setPresets(p.presets ?? []);
      }
      if (workerRes.ok) {
        const w = (await workerRes.json()) as { workers?: WorkerInfo[] };
        setWorkers(w.workers ?? []);
      }
    } catch {
      // ignore transient error
    }
  };

  const loadWorkspaces = async () => {
    try {
      const [wsRes, projRes] = await Promise.all([
        fetch("/api/v1/feishu/workspaces"),
        fetch("/api/v1/projects"),
      ]);
      if (wsRes.ok) {
        const d = (await wsRes.json()) as { workspaces?: FeishuWorkspace[] };
        setWorkspaces(d.workspaces ?? []);
      }
      if (projRes.ok) {
        const p = (await projRes.json()) as { projects?: Project[] };
        setProjects(p.projects ?? []);
      }
    } catch {
      // ignore transient error
    }
  };

  const loadStatus = async (autoExpandIfUnconfigured = false) => {
    const res = await fetch("/api/v1/feishu/status");
    if (!res.ok) return;
    const data = (await res.json()) as FeishuStatusView;
    setStatus(data);
    setSelectedIDs(data.watchlist_chat_ids ?? []);
    setIncludeShortcuts(data.include_feed_shortcuts);
    setIngestorEnabled(data.user_ingestor_enabled);
    setBrand(data.brand === "lark" ? "lark" : "feishu");
    setAppIdInput(data.app_id || "");
    setOwnerOpenIdInput(data.owner_open_id || "");
    setPublicUrlInput(data.public_url || "");
    if (autoExpandIfUnconfigured && (!data.app_id || !data.has_app_secret)) {
      setSetupOpen(true);
    }
    return data;
  };

  const searchChats = async (q: string) => {
    setLoadingChats(true);
    try {
      const res = await fetch(`/api/v1/feishu/chats?q=${encodeURIComponent(q)}`);
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setSearchHint(err.error || "拉取群聊列表失败");
        setChats([]);
        return;
      }
      const data = (await res.json()) as {
        identity: string;
        chats: FeishuChatItem[];
        hint?: string;
      };
      setSearchIdentity(data.identity || "");
      setChats(data.chats ?? []);
      setSearchHint(data.hint ?? "");
    } finally {
      setLoadingChats(false);
    }
  };

  const handleRefreshAll = async () => {
    setRefreshing(true);
    try {
      const st = await loadStatus(false);
      await Promise.all([loadWorkspaces(), loadAutoDispatch()]);
      if (st?.bot_ready || st?.user_ready) {
        await searchChats(queryRef.current);
      }
    } finally {
      setRefreshing(false);
    }
  };

  useEffect(() => {
    void (async () => {
      const st = await loadStatus(true);
      await Promise.all([loadWorkspaces(), loadAutoDispatch()]);
      if (st?.bot_ready || st?.user_ready) {
        await searchChats("");
      }
    })();

    const onMessage = (ev: MessageEvent) => {
      if (
        ev.data &&
        typeof ev.data === "object" &&
        (ev.data as { type?: string }).type === "axon_feishu_oauth_ok"
      ) {
        showToast("飞书个人 OAuth 授权成功，正在刷新全量群聊列表...");
        void loadStatus(false).then(() => searchChats(queryRef.current));
      }
    };
    window.addEventListener("message", onMessage);
    return () => {
      window.removeEventListener("message", onMessage);
      if (pollTimerRef.current) {
        window.clearInterval(pollTimerRef.current);
      }
    };
  }, []);

  // Render QR code PNG data URL whenever registration qr_url updates
  useEffect(() => {
    if (!regState?.qr_url) {
      setQrDataUrl("");
      return;
    }
    void QRCode.toDataURL(regState.qr_url, {
      width: 220,
      margin: 2,
      color: { dark: "#1c1917", light: "#ffffff" },
    })
      .then(setQrDataUrl)
      .catch(() => setQrDataUrl(""));
  }, [regState?.qr_url]);

  // Poll registration status while waiting for Feishu scan
  useEffect(() => {
    if (pollTimerRef.current) {
      window.clearInterval(pollTimerRef.current);
      pollTimerRef.current = null;
    }
    if (
      !regState?.id ||
      (regState.status !== "starting" && regState.status !== "waiting_scan")
    ) {
      return;
    }
    const id = regState.id;
    pollTimerRef.current = window.setInterval(() => {
      void (async () => {
        const res = await fetch(`/api/v1/feishu/register/status?id=${encodeURIComponent(id)}`);
        if (!res.ok) return;
        const next = (await res.json()) as FeishuRegisterStateView;
        setRegState(next);
        if (next.status === "succeeded") {
          if (pollTimerRef.current) {
            window.clearInterval(pollTimerRef.current);
            pollTimerRef.current = null;
          }
          setSetupOpen(false);
          showToast("飞书机器人创建成功并已热启动长连接，可点击「发送测试消息」验证！");
          await loadStatus(false);
          await searchChats(queryRef.current);
        } else if (
          next.status === "failed" ||
          next.status === "expired" ||
          next.status === "cancelled"
        ) {
          if (pollTimerRef.current) {
            window.clearInterval(pollTimerRef.current);
            pollTimerRef.current = null;
          }
        }
      })();
    }, 2000);
    return () => {
      if (pollTimerRef.current) {
        window.clearInterval(pollTimerRef.current);
        pollTimerRef.current = null;
      }
    };
  }, [regState?.id, regState?.status]);

  const handleStartQR = async (existingAppID = "") => {
    setStartingReg(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/feishu/register/start", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          brand,
          app_id: existingAppID,
          app_name: qrAppName.trim() || "{user}的 Axon 助手",
        }),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(err.error || "生成扫码二维码失败");
        return;
      }
      const data = (await res.json()) as FeishuRegisterStateView;
      setRegState(data);
      setSetupOpen(true);
      setSetupTab("qr");
      overviewRef.current?.scrollIntoView({ behavior: "smooth", block: "nearest" });
    } finally {
      setStartingReg(false);
    }
  };

  const handleCancelQR = async () => {
    if (regState?.id) {
      await fetch("/api/v1/feishu/register/cancel", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ id: regState.id }),
      });
    }
    setRegState(null);
    setQrDataUrl("");
  };

  const handleSaveManualConfig = async () => {
    if (!appIdInput.trim()) {
      setErrorMsg("请填写飞书应用的 App ID（以 cli_ 开头）");
      return;
    }
    if (!appSecretInput.trim() && !status?.has_app_secret) {
      setErrorMsg("请填写飞书应用的 App Secret");
      return;
    }
    setSavingConfig(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/feishu/config", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          app_id: appIdInput.trim(),
          app_secret: appSecretInput.trim(),
          brand,
          owner_open_id: ownerOpenIdInput.trim(),
          bot_enabled: true,
        }),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(err.error || "保存配置失败");
        return;
      }
      const updated = (await res.json()) as FeishuStatusView;
      setStatus(updated);
      setAppSecretInput("");
      setSetupOpen(false);
      showToast(
        updated.bot_ready ? "飞书机器人已保存并热启动成功" : "配置已保存，请检查上方连接状态提示"
      );
      if (updated.bot_ready) {
        await searchChats(queryRef.current);
      }
    } finally {
      setSavingConfig(false);
    }
  };

  const handleToggleBotEnabled = async () => {
    if (!status) return;
    setSavingConfig(true);
    setErrorMsg("");
    try {
      const nextEnabled = !status.bot_enabled;
      const res = await fetch("/api/v1/feishu/config", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ bot_enabled: nextEnabled }),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(err.error || "切换状态失败");
        return;
      }
      const updated = (await res.json()) as FeishuStatusView;
      setStatus(updated);
      showToast(nextEnabled ? "Bot 长连接已启动" : "Bot 长连接已暂停");
    } finally {
      setSavingConfig(false);
    }
  };

  const handleSaveTraceMode = async (mode: "conclusion_only" | "phase_only") => {
    if (savingTraceMode) return;
    setSavingTraceMode(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/feishu/config", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ public_group_trace_mode: mode }),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(err.error || "保存群聊隐私模式失败");
        return;
      }
      const updated = (await res.json()) as FeishuStatusView;
      setStatus(updated);
      showToast(
        mode === "phase_only"
          ? "已切换为「仅展示脱敏阶段」：同事群仅展示抽象执行阶段"
          : "已切换为「仅展示最终结论」：同事群将隐藏全部中间过程与工具调用"
      );
    } finally {
      setSavingTraceMode(false);
    }
  };

  const handleSavePublicUrl = async (overrideUrl?: string) => {
    if (savingPublicUrl) return;
    const raw = (overrideUrl !== undefined ? overrideUrl : publicUrlInput).trim();
    setSavingPublicUrl(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/feishu/config", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ public_url: raw }),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(err.error || "保存外部访问域名失败");
        return;
      }
      const updated = (await res.json()) as FeishuStatusView;
      setStatus(updated);
      setPublicUrlInput(updated.public_url || "");
      showToast(
        updated.public_url
          ? `卡片外部访问域名已更新为 ${updated.public_url}（即时生效）`
          : `已恢复自动推断域名（当前生效：${updated.effective_public_url || "本地地址"}）`
      );
    } finally {
      setSavingPublicUrl(false);
    }
  };

  const handleClearConfig = async () => {
    setSavingConfig(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/feishu/config", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ clear_config: true }),
      });
      if (!res.ok) return;
      const updated = (await res.json()) as FeishuStatusView;
      setStatus(updated);
      setAppIdInput("");
      setAppSecretInput("");
      setOwnerOpenIdInput("");
      setChats([]);
      setSetupOpen(true);
      showToast("已解除当前飞书机器人绑定");
    } finally {
      setSavingConfig(false);
    }
  };

  const handleSendTest = async () => {
    setTestingMsg(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/feishu/test", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ receive_id: ownerOpenIdInput.trim() }),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(err.error || "发送测试消息失败");
        return;
      }
      showToast("测试消息已发出，请查看飞书私聊！");
    } finally {
      setTestingMsg(false);
    }
  };

  const handleStartOAuth = async () => {
    setOauthLoading(true);
    setErrorMsg("");
    try {
      const redirectURI = `${window.location.origin}${withBasePath("/api/v1/feishu/oauth/callback")}`;
      const res = await fetch("/api/v1/feishu/oauth/start", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ redirect_uri: redirectURI }),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(err.error || "发起飞书 OAuth 授权失败");
        return;
      }
      const data = (await res.json()) as { auth_url: string };
      window.open(data.auth_url, "_blank", "noopener,noreferrer,width=560,height=720");
    } finally {
      setOauthLoading(false);
    }
  };

  const handleLogoutOAuth = async () => {
    const res = await fetch("/api/v1/feishu/oauth/logout", { method: "POST" });
    if (!res.ok) return;
    const updated = (await res.json()) as FeishuStatusView;
    setStatus(updated);
    showToast("已断开个人飞书 OAuth 授权");
    await searchChats(queryRef.current);
  };

  const handleCreateOrBindWorkspace = async (projectID: string, existingChatID = "") => {
    setCreatingWorkspace(true);
    setErrorMsg("");
    try {
      const proj = projectID ? projects.find((p) => p.id === projectID) : undefined;
      const name = proj ? `Axon · ${proj.name}` : "Axon · 并发工作台";
      const res = await fetch("/api/v1/feishu/workspaces", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          name,
          project_id: projectID,
          chat_id: existingChatID || undefined,
        }),
      });
      const data = (await res.json().catch(() => ({}))) as FeishuWorkspace & { error?: string };
      if (!res.ok) {
        setErrorMsg(data.error || "创建/绑定话题工作台失败");
        return;
      }
      showToast(
        existingChatID
          ? `已绑定话题工作台：${data.name}`
          : `已一键创建话题群「${data.name}」，快去飞书打开体验！`
      );
      await loadWorkspaces();
    } finally {
      setCreatingWorkspace(false);
    }
  };

  const handleDeleteWorkspace = async (chatID: string) => {
    setErrorMsg("");
    const res = await fetch(
      `/api/v1/feishu/workspaces?chat_id=${encodeURIComponent(chatID)}`,
      { method: "DELETE" }
    );
    if (!res.ok) {
      const data = (await res.json().catch(() => ({}))) as { error?: string };
      setErrorMsg(data.error || "解绑失败");
      return;
    }
    showToast("已解除该话题群绑定（不会解散飞书原群）");
    await loadWorkspaces();
  };

  const toggleChat = (chatID: string) => {
    setSelectedIDs((prev) => {
      if (prev.includes(chatID)) {
        return prev.filter((id) => id !== chatID);
      }
      const max = status?.max_total_chats || 20;
      if (prev.length >= max) {
        setErrorMsg(`最多勾选 ${max} 个群聊（防风控上限）`);
        return prev;
      }
      setErrorMsg("");
      return [...prev, chatID];
    });
  };

  const handleSaveWatchlist = async () => {
    setSavingWatchlist(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/feishu/watchlist", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          chat_ids: selectedIDs,
          include_feed_shortcuts: includeShortcuts,
          user_ingestor_enabled: ingestorEnabled,
        }),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setErrorMsg(`保存失败：${err.error || res.statusText}`);
        return;
      }
      const updated = (await res.json()) as FeishuStatusView;
      setStatus(updated);
      showToast("白名单配置已保存并热更新生效");
    } finally {
      setSavingWatchlist(false);
    }
  };

  const handleSaveAutoDispatch = async () => {
    setSavingAutoDispatch(true);
    setErrorMsg("");
    try {
      const payload: FeishuAutoDispatchConfig = {
        ...adConfig,
        auto_alert_keywords: parseKeywordsInput(adKeywordsInput),
      };
      const res = await fetch("/api/v1/feishu/autodispatch", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      const data = (await res.json().catch(() => ({}))) as FeishuAutoDispatchStatus & {
        error?: string;
      };
      if (!res.ok) {
        setErrorMsg(data.error || "保存自动派活规则失败");
        return;
      }
      setAdStatus(data);
      if (data.config) {
        setAdConfig(data.config);
        setAdKeywordsInput(formatKeywordsInput(data.config.auto_alert_keywords));
      }
      showToast("已保存群指令自识别与全自动值班派活规则（立即热生效）");
    } finally {
      setSavingAutoDispatch(false);
    }
  };

  const redirectURI =
    typeof window !== "undefined"
      ? `${window.location.origin}${withBasePath("/api/v1/feishu/oauth/callback")}`
      : "";
  const openConsoleBase = getOpenConsoleBase(brand);
  const isConfigured = Boolean(status?.app_id);

  const summaryMetrics = useMemo(
    () => buildFeishuSummaryMetrics(status, workspaces, adStatus, adConfig),
    [status, workspaces, adStatus, adConfig]
  );
  const connectionAlert = useMemo(
    () => needsConnectionAttention(status, adStatus),
    [status, adStatus]
  );
  const watchlistDirty = useMemo(
    () => isWatchlistDirty(status, selectedIDs, ingestorEnabled, includeShortcuts),
    [status, selectedIDs, ingestorEnabled, includeShortcuts]
  );
  const autoDispatchDirty = useMemo(
    () => isAutoDispatchDirty(adStatus?.config, adConfig, adKeywordsInput),
    [adStatus?.config, adConfig, adKeywordsInput]
  );

  return (
    <div className="feishu-page">
      <div className="feishu-container">
        {/* 页头 */}
        <header className="feishu-header">
          <div>
            <h2 className="ax-page-title">飞书机器人与旁听配置</h2>
            <p className="ax-page-subtitle">
              集中管理飞书机器人长连接、个人 OAuth 授权、并发话题工作台、同事群隐私与主动旁听派活。
            </p>
          </div>
          <div className="feishu-actions-bar">
            <button
              type="button"
              className="btn ghost sm"
              onClick={() => setLocation("/guide")}
            >
              <BookOpen size={13} />
              <span>使用指南</span>
            </button>
            <button
              type="button"
              className="btn ghost sm"
              disabled={refreshing}
              onClick={() => void handleRefreshAll()}
            >
              <RefreshCw size={13} className={refreshing ? "spin" : ""} />
              <span>刷新状态</span>
            </button>
            <button
              type="button"
              className="btn primary sm"
              onClick={() => setSetupOpen((v) => !v)}
            >
              <Settings2 size={13} />
              <span>
                {isConfigured ? (setupOpen ? "收起配置" : "更换 / 配置机器人") : "初始化机器人"}
              </span>
            </button>
          </div>
        </header>

        {/* 统一状态提示条 */}
        {toast && (
          <div className="feishu-toast feishu-feedback-bar">
            <CheckCircle2 size={14} />
            <span>{toast}</span>
          </div>
        )}
        {errorMsg && (
          <div className="feishu-error-bar" role="alert">
            <ShieldAlert size={14} />
            <span style={{ flex: 1 }}>{errorMsg}</span>
            <button
              type="button"
              className="btn ghost xs"
              onClick={() => setErrorMsg("")}
              aria-label="关闭错误提示"
            >
              <X size={12} />
            </button>
          </div>
        )}

        {/* 顶部常驻状态总览卡片 */}
        <section ref={overviewRef} className="ax-card feishu-overview-card">
          <div className="feishu-overview-top">
            <div className="bot-profile-row">
              {status?.bot_avatar ? (
                <img
                  className="bot-avatar"
                  src={status.bot_avatar}
                  alt={status.bot_name || "Bot"}
                />
              ) : (
                <div className="bot-avatar placeholder">
                  <Bot size={20} />
                </div>
              )}
              <div className="bot-profile-info">
                <div className="bot-name-line">
                  <strong>
                    {status?.bot_name ||
                      (isConfigured ? "飞书应用（未启用机器人）" : "尚未绑定飞书机器人")}
                  </strong>
                  <span
                    className={`status-tag ${
                      status?.bot_ready && status?.bot_running ? "ok" : "warn"
                    }`}
                  >
                    {status?.bot_ready
                      ? status?.bot_running
                        ? "长连接运行中"
                        : "已暂停"
                      : isConfigured
                      ? "凭据或能力异常"
                      : "待初始化"}
                  </span>
                </div>
                <div className="bot-meta">
                  App ID：<code>{status?.app_id || "-"}</code>
                  {status?.owner_open_id ? (
                    <>
                      {" · "}Owner：<code>{status.owner_open_id}</code>
                    </>
                  ) : null}
                </div>
              </div>
            </div>

            {isConfigured && (
              <div className="feishu-actions-bar">
                <button
                  type="button"
                  className="btn ghost sm"
                  disabled={testingMsg || !status?.bot_ready}
                  onClick={() => void handleSendTest()}
                >
                  <Send size={13} />
                  <span>{testingMsg ? "发送中..." : "发送测试消息"}</span>
                </button>
                <button
                  type="button"
                  className="btn ghost sm"
                  disabled={savingConfig}
                  onClick={() => void handleToggleBotEnabled()}
                >
                  <Power size={13} />
                  <span>{status?.bot_enabled ? "暂停长连接" : "启动长连接"}</span>
                </button>
                {status?.app_id && (
                  <button
                    type="button"
                    className="btn ghost sm"
                    disabled={startingReg}
                    onClick={() => void handleStartQR(status.app_id)}
                  >
                    <QrCode size={13} />
                    <span>扫码补权限</span>
                  </button>
                )}
              </div>
            )}
          </div>

          {/* 4 格紧凑状态速览条（点击切换对应分组 Tab） */}
          <div className="feishu-summary-strip">
            {summaryMetrics.map((metric) => {
              const isCurrentTab = activeTab === metric.tab;
              return (
                <button
                  key={metric.id}
                  type="button"
                  className={`feishu-summary-tile ${isCurrentTab ? "is-tab-active" : ""}`}
                  onClick={() => setActiveTab(metric.tab)}
                >
                  <div className="feishu-summary-head">
                    <span className="feishu-summary-label">{metric.label}</span>
                    <span className={`feishu-summary-dot is-${metric.tone}`} />
                  </div>
                  <div className="feishu-summary-value">{metric.value}</div>
                  <div className="feishu-summary-detail" title={metric.detail}>
                    {metric.detail}
                  </div>
                </button>
              );
            })}
          </div>

          {/* 展开式机器人初始化 / 更换面板 */}
          {setupOpen && (
            <FeishuSetupPanel
              status={status}
              isConfigured={isConfigured}
              setupTab={setupTab}
              onChangeSetupTab={setSetupTab}
              brand={brand}
              onChangeBrand={setBrand}
              qrAppName={qrAppName}
              onChangeQrAppName={setQrAppName}
              regState={regState}
              qrDataUrl={qrDataUrl}
              startingReg={startingReg}
              onStartQR={(id) => void handleStartQR(id)}
              onCancelQR={() => void handleCancelQR()}
              appIdInput={appIdInput}
              onChangeAppId={setAppIdInput}
              appSecretInput={appSecretInput}
              onChangeAppSecret={setAppSecretInput}
              ownerOpenIdInput={ownerOpenIdInput}
              onChangeOwnerOpenId={setOwnerOpenIdInput}
              savingConfig={savingConfig}
              onSaveManualConfig={() => void handleSaveManualConfig()}
              onClearConfig={() => void handleClearConfig()}
              openConsoleBase={openConsoleBase}
              onClose={() => setSetupOpen(false)}
            />
          )}
        </section>

        {/* 3 个高内聚分组导航 */}
        <div className="feishu-tabs-bar">
          <div
            className="ax-segmented ax-segmented-scroll"
            role="tablist"
            aria-label="飞书配置分组"
          >
            <button
              type="button"
              role="tab"
              aria-selected={activeTab === "connection"}
              className={`ax-segmented-btn feishu-tab-btn ${
                activeTab === "connection" ? "is-active" : ""
              }`}
              onClick={() => setActiveTab("connection")}
            >
              <KeyRound size={13} />
              <span>机器人与授权</span>
              {connectionAlert && <span className="feishu-tab-dot is-warn" />}
            </button>

            <button
              type="button"
              role="tab"
              aria-selected={activeTab === "workspace"}
              className={`ax-segmented-btn feishu-tab-btn ${
                activeTab === "workspace" ? "is-active" : ""
              }`}
              onClick={() => setActiveTab("workspace")}
            >
              <LayoutGrid size={13} />
              <span>工作台与卡片</span>
              {workspaces.length > 0 && (
                <span className="feishu-tab-count">{workspaces.length}</span>
              )}
            </button>

            <button
              type="button"
              role="tab"
              aria-selected={activeTab === "watchlist"}
              className={`ax-segmented-btn feishu-tab-btn ${
                activeTab === "watchlist" ? "is-active" : ""
              }`}
              onClick={() => setActiveTab("watchlist")}
            >
              <Radio size={13} />
              <span>旁听与自动派活</span>
              {(watchlistDirty || autoDispatchDirty) ? (
                <span className="feishu-tab-dot is-accent" title="有未保存修改" />
              ) : selectedIDs.length > 0 ? (
                <span className="feishu-tab-count">{selectedIDs.length}</span>
              ) : null}
            </button>
          </div>
        </div>

        {/* 当前分组内容 */}
        {activeTab === "connection" && (
          <FeishuConnectionTab
            status={status}
            adStatus={adStatus}
            isConfigured={isConfigured}
            redirectURI={redirectURI}
            openConsoleBase={openConsoleBase}
            startingReg={startingReg}
            oauthLoading={oauthLoading}
            onOpenSetup={() => {
              setSetupOpen(true);
              overviewRef.current?.scrollIntoView({ behavior: "smooth", block: "nearest" });
            }}
            onStartQR={(id) => void handleStartQR(id)}
            onStartOAuth={() => void handleStartOAuth()}
            onLogoutOAuth={() => void handleLogoutOAuth()}
          />
        )}

        {activeTab === "workspace" && (
          <FeishuWorkspaceTab
            status={status}
            isConfigured={isConfigured}
            workspaces={workspaces}
            projects={projects}
            chats={chats}
            creatingWorkspace={creatingWorkspace}
            savingTraceMode={savingTraceMode}
            publicUrlInput={publicUrlInput}
            onChangePublicUrl={setPublicUrlInput}
            savingPublicUrl={savingPublicUrl}
            startingReg={startingReg}
            openConsoleBase={openConsoleBase}
            onCreateOrBindWorkspace={handleCreateOrBindWorkspace}
            onDeleteWorkspace={handleDeleteWorkspace}
            onSaveTraceMode={handleSaveTraceMode}
            onSavePublicUrl={handleSavePublicUrl}
            onStartQR={(id) => void handleStartQR(id)}
          />
        )}

        {activeTab === "watchlist" && (
          <FeishuWatchlistTab
            status={status}
            isConfigured={isConfigured}
            query={query}
            onChangeQuery={updateQuery}
            chats={chats}
            searchIdentity={searchIdentity}
            searchHint={searchHint}
            loadingChats={loadingChats}
            selectedIDs={selectedIDs}
            ingestorEnabled={ingestorEnabled}
            onChangeIngestorEnabled={setIngestorEnabled}
            watchlistDirty={watchlistDirty}
            savingWatchlist={savingWatchlist}
            onSearchChats={searchChats}
            onToggleChat={toggleChat}
            onSaveWatchlist={handleSaveWatchlist}
            adStatus={adStatus}
            adConfig={adConfig}
            onChangeAdConfig={setAdConfig}
            adKeywordsInput={adKeywordsInput}
            onChangeAdKeywordsInput={setAdKeywordsInput}
            autoDispatchDirty={autoDispatchDirty}
            savingAutoDispatch={savingAutoDispatch}
            onSaveAutoDispatch={handleSaveAutoDispatch}
            presets={presets}
            workers={workers}
            startingReg={startingReg}
            onStartQR={(id) => void handleStartQR(id)}
            onGoToConnection={() => setActiveTab("connection")}
            onOpenSession={onOpenSession}
          />
        )}
      </div>
    </div>
  );
}
