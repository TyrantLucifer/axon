import { useEffect, useMemo, useRef, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useLocation } from "wouter";
import {
  BookOpen,
  CheckSquare,
  Download,
  HelpCircle,
  Inbox,
  MessageSquare,
  Moon,
  RefreshCw,
  Search,
  Settings,
  Sun,
  WifiOff,
  X,
} from "lucide-react";
import { api, apiFetch } from "../api/client";
import { AxonLogo } from "../components/AxonLogo";
import { applyDocumentTheme, isDarkTheme, normalizeThemeId } from "../components/ThemeMenu";
import { usePwaStore } from "../stores/pwaStore";
import { useUIStore, type Pillar } from "../stores/uiStore";
import type { HealthzInfo, InboxItem, NotebookSnapshot } from "../types";
import { syncAppBadge } from "../utils/pwa";
import { CommandPalette } from "./CommandPalette";

export interface AppShellProps {
  children: ReactNode;
  onOpenSession: (sessionId: string) => void;
}

interface PillarNavItem {
  id: Pillar;
  path: string;
  label: string;
  title: string;
  icon: (size: number) => ReactNode;
}

const PILLAR_ITEMS: PillarNavItem[] = [
  {
    id: "workspace",
    path: "/",
    label: "工作台",
    title: "工作台 · 会话与代码协同",
    icon: (size) => <MessageSquare size={size} />,
  },
  {
    id: "inbox",
    path: "/inbox",
    label: "收件箱",
    title: "收件箱 · 待处理告警与审批决策",
    icon: (size) => <Inbox size={size} />,
  },
  {
    id: "todos",
    path: "/todos",
    label: "待办",
    title: "我的待办 · 个人轻看板与飞书提醒",
    icon: (size) => <CheckSquare size={size} />,
  },
  {
    id: "memory",
    path: "/memory",
    label: "记忆",
    title: "记忆中心 · 长期记忆、历史会话与定时巡检",
    icon: (size) => <BookOpen size={size} />,
  },
  {
    id: "settings",
    path: "/settings",
    label: "设置",
    title: "设置 · 路由合规、用量、节点与系统管理",
    icon: (size) => <Settings size={size} />,
  },
];

function resolveActivePillar(pathname: string): Pillar {
  if (pathname === "/inbox" || pathname.startsWith("/inbox/")) return "inbox";
  if (pathname === "/todos" || pathname.startsWith("/todos/")) return "todos";
  if (pathname === "/memory" || pathname.startsWith("/memory/")) return "memory";
  if (pathname === "/settings" || pathname.startsWith("/settings/")) return "settings";
  return "workspace";
}

function formatHealthTooltip(health: HealthzInfo | undefined, isError: boolean): string {
  if (isError) {
    return "Axon 服务连接异常 · 点击查看系统状态";
  }
  if (!health) {
    return "正在检查 Axon 服务状态…";
  }
  const parts: string[] = [
    `Axon ${health.version ? `v${health.version}` : "运行中"}`,
    health.draining ? "优雅排空中" : health.status === "ok" ? "运行正常" : health.status,
  ];
  if (health.zone) {
    parts.push(`区域: ${health.zone}`);
  }
  if (typeof health.running_sessions === "number" && health.running_sessions > 0) {
    parts.push(`活跃会话: ${health.running_sessions}`);
  }
  if (health.hostname) {
    parts.push(health.hostname);
  }
  return parts.join(" · ");
}

export function AppShell({ children, onOpenSession }: AppShellProps) {
  const queryClient = useQueryClient();
  const [location, setLocation] = useLocation();
  const theme = useUIStore((s) => s.theme);
  const setTheme = useUIStore((s) => s.setTheme);
  const toggleCommandPalette = useUIStore((s) => s.toggleCommandPalette);
  const setSettingsSection = useUIStore((s) => s.setSettingsSection);

  const isStandalone = usePwaStore((s) => s.isStandalone);
  const isOnline = usePwaStore((s) => s.isOnline);
  const canPromptInstall = usePwaStore((s) => s.canPromptInstall);
  const bannerDismissed = usePwaStore((s) => s.bannerDismissed);
  const updateAvailable = usePwaStore((s) => s.updateAvailable);
  const updateDismissed = usePwaStore((s) => s.updateDismissed);
  const promptInstall = usePwaStore((s) => s.promptInstall);
  const dismissBanner = usePwaStore((s) => s.dismissBanner);
  const dismissUpdateNotice = usePwaStore((s) => s.dismissUpdateNotice);
  const applyUpdate = usePwaStore((s) => s.applyUpdate);
  const markDaemonVersionChanged = usePwaStore((s) => s.markDaemonVersionChanged);

  const prevOnlineRef = useRef(isOnline);
  const initialDaemonVersionRef = useRef<string>("");

  const normalizedTheme = normalizeThemeId(theme);
  const dark = isDarkTheme(normalizedTheme);
  const isGuidePage = location === "/guide" || location.startsWith("/guide/");
  const activePillar = isGuidePage ? null : resolveActivePillar(location);

  // Keep document root data-theme, data-theme-mode and color-scheme synchronized
  useEffect(() => {
    applyDocumentTheme(normalizedTheme);
  }, [normalizedTheme]);

  // Live unread count: pending inbox items + pending decision cards
  const inboxQuery = useQuery({
    queryKey: ["inbox"],
    queryFn: async () => {
      const data = await apiFetch<{ items?: InboxItem[] }>("/api/v1/inbox");
      return Array.isArray(data.items) ? data.items : [];
    },
    refetchInterval: 20_000,
    staleTime: 10_000,
  });

  const notebookQuery = useQuery({
    queryKey: ["notebook"],
    queryFn: () => apiFetch<NotebookSnapshot>("/api/v1/notebook"),
    refetchInterval: 20_000,
    staleTime: 10_000,
  });

  const healthQuery = useQuery({
    queryKey: ["healthz"],
    queryFn: () => api.healthz(),
    refetchInterval: 30_000,
    staleTime: 15_000,
  });

  const unreadCount = useMemo(() => {
    const pendingInbox = (inboxQuery.data ?? []).filter(
      (item) => item.level !== "ignore" && !item.linked_session_id
    ).length;
    const pendingDecisions = (notebookQuery.data?.pending_decisions ?? []).filter(
      (card) => card.state === "pending"
    ).length;
    return pendingInbox + pendingDecisions;
  }, [inboxQuery.data, notebookQuery.data]);

  const openTodoCount = useMemo(() => {
    return (notebookQuery.data?.pending_todos ?? []).filter((t) => t.status !== "done").length;
  }, [notebookQuery.data]);

  const todoBadgeText = openTodoCount > 99 ? "99+" : openTodoCount > 0 ? String(openTodoCount) : "";

  const badgeText = unreadCount > 99 ? "99+" : unreadCount > 0 ? String(unreadCount) : "";

  useEffect(() => {
    document.title = unreadCount > 0 ? `(${unreadCount}) Axon` : "Axon";
    syncAppBadge(unreadCount);
  }, [unreadCount]);

  // Refresh queries automatically when device recovers from offline mode
  useEffect(() => {
    if (!prevOnlineRef.current && isOnline) {
      void queryClient.invalidateQueries();
    }
    prevOnlineRef.current = isOnline;
  }, [isOnline, queryClient]);

  // Detect live axond zero-loss upgrades so open PWA tabs offer a clean refresh pill
  const daemonVersion = healthQuery.data?.version?.trim() || "";
  useEffect(() => {
    if (!daemonVersion || daemonVersion === "dev") return;
    if (!initialDaemonVersionRef.current) {
      initialDaemonVersionRef.current = daemonVersion;
      return;
    }
    if (initialDaemonVersionRef.current !== daemonVersion) {
      markDaemonVersionChanged();
    }
  }, [daemonVersion, markDaemonVersionChanged]);

  const health = healthQuery.data;
  const healthDotColor = healthQuery.isError
    ? "var(--red)"
    : health?.draining
    ? "var(--amber)"
    : health
    ? "var(--emerald)"
    : "var(--muted)";
  const healthTooltip = formatHealthTooltip(health, healthQuery.isError);

  const handleToggleTheme = () => {
    setTheme(dark ? "agy-light" : "agy-dark");
  };

  return (
    <div className="ax-shell">
      <aside className="ax-nav-rail" aria-label="主导航">
        <button
          type="button"
          className="ax-nav-brand"
          onClick={() => setLocation("/")}
          title="Axon 个人超级智能体中枢"
          aria-label="返回工作台首页"
        >
          <AxonLogo size={26} />
        </button>

        <nav className="ax-nav-items" aria-label="核心视图">
          {PILLAR_ITEMS.map((item) => {
            const active = activePillar === item.id;
            const showInboxBadge = item.id === "inbox" && Boolean(badgeText);
            const showTodoBadge = item.id === "todos" && Boolean(todoBadgeText);
            return (
              <button
                key={item.id}
                type="button"
                className={`ax-nav-btn ${active ? "is-active" : ""}`}
                onClick={() => setLocation(item.path)}
                title={item.title}
                aria-label={item.label}
                aria-current={active ? "page" : undefined}
              >
                {item.icon(19)}
                <span>{item.label}</span>
                {showInboxBadge && (
                  <span className="ax-nav-badge" aria-label={`${unreadCount} 条待处理`}>
                    {badgeText}
                  </span>
                )}
                {showTodoBadge && (
                  <span className="ax-nav-badge is-soft" aria-label={`${openTodoCount} 条未完成待办`}>
                    {todoBadgeText}
                  </span>
                )}
              </button>
            );
          })}
        </nav>

        <div className="ax-nav-footer">
          {!isStandalone && canPromptInstall && (
            <button
              type="button"
              className="ax-icon-btn ax-pwa-install-rail-btn"
              onClick={() => void promptInstall()}
              title="安装 Axon 桌面应用 (PWA)"
              aria-label="安装 Axon 桌面应用"
            >
              <Download size={16} />
            </button>
          )}

          <button
            type="button"
            className={`ax-icon-btn ${isGuidePage ? "is-active" : ""}`}
            onClick={() => setLocation("/guide")}
            title="使用指南与飞书指令速查"
            aria-label="使用指南与飞书指令速查"
            aria-current={isGuidePage ? "page" : undefined}
          >
            <HelpCircle size={17} />
          </button>

          <button
            type="button"
            className="ax-icon-btn"
            onClick={toggleCommandPalette}
            title="命令面板与快速跳转 (⌘K)"
            aria-label="打开命令面板"
          >
            <Search size={17} />
          </button>

          <button
            type="button"
            className="ax-icon-btn"
            onClick={handleToggleTheme}
            title={dark ? "切换为浅色模式" : "切换为深色模式"}
            aria-label={dark ? "切换为浅色模式" : "切换为深色模式"}
          >
            {dark ? <Sun size={17} /> : <Moon size={17} />}
          </button>

          <button
            type="button"
            className="ax-icon-btn"
            style={{ width: 28, height: 28 }}
            onClick={() => {
              setSettingsSection("system");
              setLocation("/settings");
            }}
            title={healthTooltip}
            aria-label={healthTooltip}
          >
            <span
              style={{
                width: 8,
                height: 8,
                borderRadius: 999,
                background: healthDotColor,
                boxShadow: health && !health.draining ? "0 0 0 3px var(--emerald-soft)" : undefined,
              }}
            />
          </button>
        </div>
      </aside>

      <main className="ax-shell-main">
        {!isOnline && (
          <div className="ax-pwa-banner is-offline" role="status" aria-live="polite">
            <span className="ax-pwa-banner-text">
              <WifiOff size={14} />
              <span>当前网络已断开 · 恢复连接后将自动同步</span>
            </span>
          </div>
        )}

        {isOnline && updateAvailable && !updateDismissed && (
          <div className="ax-pwa-banner is-update" role="status" aria-live="polite">
            <span className="ax-pwa-banner-text">
              <RefreshCw size={14} />
              <span>Axon 已发布新版本，刷新即可加载最新体验</span>
            </span>
            <span className="ax-pwa-banner-actions">
              <button
                type="button"
                className="ax-btn ax-btn-sm ax-btn-primary"
                onClick={() => void applyUpdate()}
              >
                立即刷新
              </button>
              <button
                type="button"
                className="ax-icon-btn"
                style={{ width: 24, height: 24 }}
                onClick={dismissUpdateNotice}
                aria-label="稍后提醒"
                title="稍后提醒"
              >
                <X size={13} />
              </button>
            </span>
          </div>
        )}

        {isOnline && !isStandalone && canPromptInstall && !bannerDismissed && (
          <div className="ax-pwa-banner is-install" role="region" aria-label="安装 Axon 应用">
            <span className="ax-pwa-banner-text">
              <Download size={14} />
              <span>将 Axon 安装到主屏幕，获得全屏独立应用体验</span>
            </span>
            <span className="ax-pwa-banner-actions">
              <button
                type="button"
                className="ax-btn ax-btn-sm ax-btn-primary"
                onClick={() => void promptInstall()}
              >
                安装应用
              </button>
              <button
                type="button"
                className="ax-icon-btn"
                style={{ width: 24, height: 24 }}
                onClick={dismissBanner}
                aria-label="暂不安装"
                title="暂不安装"
              >
                <X size={13} />
              </button>
            </span>
          </div>
        )}

        {children}
      </main>

      <nav className="ax-mobile-tabbar" aria-label="底部导航">
        {PILLAR_ITEMS.map((item) => {
          const active = activePillar === item.id;
          const showBadge = item.id === "inbox" && Boolean(badgeText);
          return (
            <button
              key={item.id}
              type="button"
              className={`ax-mobile-tab ${active ? "is-active" : ""}`}
              onClick={() => setLocation(item.path)}
              aria-label={item.label}
              aria-current={active ? "page" : undefined}
            >
              {item.icon(20)}
              <span>{item.label}</span>
              {showBadge && (
                <span className="ax-nav-badge" aria-label={`${unreadCount} 条待处理`}>
                  {badgeText}
                </span>
              )}
            </button>
          );
        })}
      </nav>

      <CommandPalette onOpenSession={onOpenSession} />
    </div>
  );
}
