import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { useLocation } from "wouter";
import {
  Activity,
  ArrowUpCircle,
  BarChart3,
  Blocks,
  BookOpen,
  CheckSquare,
  CornerDownLeft,
  Download,
  HelpCircle,
  History,
  Inbox,
  Loader2,
  MessageSquare,
  Moon,
  RefreshCw,
  Search,
  Server,
  Shield,
  Smartphone,
  Sparkles,
  Sun,
  X,
} from "lucide-react";
import { apiFetch } from "../api/client";
import { isDarkTheme, normalizeThemeId } from "../components/ThemeMenu";
import { TimelineSearchModal } from "../components/TimelineSearchModal";
import { usePwaStore } from "../stores/pwaStore";
import { useUIStore, type SettingsSection } from "../stores/uiStore";
import type { Session, TimelineSearchHit } from "../types";

export interface CommandPaletteProps {
  onOpenSession: (sessionId: string) => void;
}

const WORKER_LABELS: Record<string, string> = {
  claude: "Claude Code",
  codex: "Codex",
  gemini: "Gemini CLI",
  agy: "Antigravity",
  deepseek: "DeepSeek",
  pi: "Pi",
};

interface PaletteItem {
  id: string;
  group: "actions" | "sessions";
  title: string;
  subtitle?: string;
  badge?: string;
  keywords: string;
  icon: ReactNode;
  run: () => void;
}

function fuzzyMatch(haystack: string, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  const target = haystack.toLowerCase();
  const terms = q.split(/\s+/).filter(Boolean);
  if (terms.every((t) => target.includes(t))) {
    return true;
  }
  if (terms.length === 1) {
    let pos = 0;
    const term = terms[0];
    for (let i = 0; i < term.length; i += 1) {
      const found = target.indexOf(term[i], pos);
      if (found === -1) return false;
      pos = found + 1;
    }
    return true;
  }
  return false;
}

function formatShortTime(iso?: string): string {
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
      return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
    }
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
  } catch {
    return "";
  }
}

export function CommandPalette({ onOpenSession }: CommandPaletteProps) {
  const [, setLocation] = useLocation();
  const open = useUIStore((s) => s.commandPaletteOpen);
  const setOpen = useUIStore((s) => s.setCommandPaletteOpen);
  const toggleCommandPalette = useUIStore((s) => s.toggleCommandPalette);
  const setSettingsSection = useUIStore((s) => s.setSettingsSection);
  const selectedSessionId = useUIStore((s) => s.selectedSessionId);
  const theme = useUIStore((s) => s.theme);
  const setTheme = useUIStore((s) => s.setTheme);
  const isStandalone = usePwaStore((s) => s.isStandalone);
  const canPromptInstall = usePwaStore((s) => s.canPromptInstall);
  const updateAvailable = usePwaStore((s) => s.updateAvailable);
  const promptInstall = usePwaStore((s) => s.promptInstall);
  const applyUpdate = usePwaStore((s) => s.applyUpdate);

  const [query, setQuery] = useState("");
  const [selectedIndex, setSelectedIndex] = useState(0);
  const [timelineOpen, setTimelineOpen] = useState(false);

  const inputRef = useRef<HTMLInputElement | null>(null);
  const listRef = useRef<HTMLDivElement | null>(null);

  const normalizedTheme = normalizeThemeId(theme);
  const dark = isDarkTheme(normalizedTheme);

  // Global ⌘K / Ctrl+K shortcut
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.isComposing) return;
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        if (timelineOpen) {
          setTimelineOpen(false);
          setOpen(true);
        } else {
          toggleCommandPalette();
        }
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [timelineOpen, setOpen, toggleCommandPalette]);

  // Fetch recent sessions when palette opens
  const sessionsQuery = useQuery({
    queryKey: ["sessions-palette"],
    queryFn: async () => {
      const data = await apiFetch<{ sessions?: Session[] }>("/api/v1/sessions?compact=1&limit=300");
      return Array.isArray(data.sessions) ? data.sessions : [];
    },
    enabled: open || timelineOpen,
    staleTime: 15_000,
  });

  const sessions = sessionsQuery.data ?? [];

  const currentSessionTitle = useMemo(() => {
    if (!selectedSessionId) return undefined;
    return sessions.find((s) => s.id === selectedSessionId)?.title;
  }, [sessions, selectedSessionId]);

  const navigateSettings = useCallback(
    (section: SettingsSection) => {
      setSettingsSection(section);
      setLocation("/settings");
      setOpen(false);
    },
    [setSettingsSection, setLocation, setOpen]
  );

  const quickActions = useMemo<PaletteItem[]>(() => {
    const jumpPillar = (path: string) => () => {
      setLocation(path);
      setOpen(false);
    };

    return [
      {
        id: "action-timeline-search",
        group: "actions",
        title: "全文搜索历史对话时间线",
        subtitle: "按关键词检索全部历史提问、模型结论与楼层",
        badge: "搜索",
        keywords: "search timeline 全文搜索 时间线 历史 检索 聊天记录",
        icon: <History size={15} />,
        run: () => {
          setOpen(false);
          setTimelineOpen(true);
        },
      },
      {
        id: "pillar-workspace",
        group: "actions",
        title: "工作台",
        subtitle: "多引擎对话、文件与终端协同主界面",
        badge: "主导航",
        keywords: "workspace chat 工作台 会话 对话 /",
        icon: <MessageSquare size={15} />,
        run: jumpPillar("/"),
      },
      {
        id: "pillar-inbox",
        group: "actions",
        title: "收件箱",
        subtitle: "待办审批决策卡、飞书分诊告警与卡顿提醒",
        badge: "主导航",
        keywords: "inbox decisions 收件箱 决策 告警 分诊 /inbox",
        icon: <Inbox size={15} />,
        run: jumpPillar("/inbox"),
      },
      {
        id: "pillar-todos",
        group: "actions",
        title: "我的待办",
        subtitle: "个人轻量看板、飞书 /axon 待办与定时提醒计划",
        badge: "主导航",
        keywords: "todos todo kanban 待办 清单 看板 提醒 /todos",
        icon: <CheckSquare size={15} />,
        run: jumpPillar("/todos"),
      },
      {
        id: "pillar-memory",
        group: "actions",
        title: "记忆中心",
        subtitle: "长期记忆库、历史导入会话与定时巡检任务",
        badge: "主导航",
        keywords: "memory vault history schedules 记忆中心 记忆库 定时任务 /memory",
        icon: <BookOpen size={15} />,
        run: jumpPillar("/memory"),
      },
      {
        id: "open-guide",
        group: "actions",
        title: "使用指南 · 飞书协同与指令速查",
        subtitle: "同事群 /a、@Axon、/super 触发规则、续聊逻辑与全部支持命令",
        badge: "指南",
        keywords: "guide help manual doc 指南 帮助 手册 指令 /a /super 续聊 飞书",
        icon: <HelpCircle size={15} />,
        run: () => {
          setLocation("/guide");
          setOpen(false);
        },
      },
      {
        id: "settings-routing",
        group: "actions",
        title: "设置 → 合规与路由",
        subtitle: "信任域护栏、默认引擎与自然语言路由策略",
        badge: "设置",
        keywords: "settings routing compliance guardrail 合规 路由 策略 护栏 corp personal",
        icon: <Shield size={15} />,
        run: () => navigateSettings("routing"),
      },
      {
        id: "settings-usage",
        group: "actions",
        title: "设置 → 用量与性能",
        subtitle: "Token 消耗、缓存命中率与引擎速率榜单",
        badge: "设置",
        keywords: "settings usage performance token tps ttft cost 用量 性能 统计",
        icon: <BarChart3 size={15} />,
        run: () => navigateSettings("usage"),
      },
      {
        id: "settings-feishu",
        group: "actions",
        title: "设置 → 飞书协同",
        subtitle: "机器人连接、自发指令与群消息自动分诊",
        badge: "设置",
        keywords: "settings feishu lark bot 飞书 协同 机器人",
        icon: <Activity size={15} />,
        run: () => navigateSettings("feishu"),
      },
      {
        id: "settings-infra",
        group: "actions",
        title: "设置 → 算力节点",
        subtitle: "多机算力节点、引擎管理与 Agent 专家配置",
        badge: "设置",
        keywords: "settings infra nodes engines agents 算力 节点 引擎 专家",
        icon: <Server size={15} />,
        run: () => navigateSettings("infra"),
      },
      {
        id: "settings-extensions",
        group: "actions",
        title: "设置 → 扩展与技能",
        subtitle: "Skills、MCP 服务器与夜间梦境提案",
        badge: "设置",
        keywords: "settings extensions skills mcp dream 扩展 技能 插件",
        icon: <Blocks size={15} />,
        run: () => navigateSettings("extensions"),
      },
      {
        id: "settings-system",
        group: "actions",
        title: "设置 → 系统自升级",
        subtitle: "二进制热升级排空、服务状态与登录账户管理",
        badge: "设置",
        keywords: "settings system upgrade auth logout 系统 自升级 升级 登录 退出",
        icon: <ArrowUpCircle size={15} />,
        run: () => navigateSettings("system"),
      },
      {
        id: "action-toggle-theme",
        group: "actions",
        title: dark ? "切换为浅色主题" : "切换为深色主题",
        subtitle: dark ? "当前：暗色外观 → 极简纯白" : "当前：浅色外观 → 极简暗夜",
        badge: "外观",
        keywords: "theme dark light appearance 主题 浅色 深色 暗黑 外观",
        icon: dark ? <Sun size={15} /> : <Moon size={15} />,
        run: () => {
          setTheme(dark ? "agy-light" : "agy-dark");
          setOpen(false);
        },
      },
      ...(!isStandalone
        ? [
            canPromptInstall
              ? {
                  id: "action-pwa-install",
                  group: "actions" as const,
                  title: "安装 Axon 桌面/移动应用 (PWA)",
                  subtitle: "将 Axon 添加为系统独立应用窗口，支持快捷方式与角标",
                  badge: "应用",
                  keywords: "pwa install app desktop mobile 安装 应用 桌面 主屏幕",
                  icon: <Download size={15} />,
                  run: () => {
                    setOpen(false);
                    void promptInstall();
                  },
                }
              : {
                  id: "action-pwa-guide",
                  group: "actions" as const,
                  title: "查看 PWA 应用安装与状态",
                  subtitle: "在系统设置中查看 PWA 离线缓存与各平台安装指引",
                  badge: "应用",
                  keywords: "pwa install app guide ios safari macos 安装 应用 指引 离线",
                  icon: <Smartphone size={15} />,
                  run: () => navigateSettings("system"),
                },
          ]
        : []),
      ...(updateAvailable
        ? [
            {
              id: "action-pwa-update",
              group: "actions" as const,
              title: "刷新加载 Axon 最新版本",
              subtitle: "检测到前端或服务端已升级，立即重新载入最新资源",
              badge: "更新",
              keywords: "pwa update reload refresh 更新 刷新 版本",
              icon: <RefreshCw size={15} />,
              run: () => {
                setOpen(false);
                void applyUpdate();
              },
            },
          ]
        : []),
    ];
  }, [
    applyUpdate,
    canPromptInstall,
    dark,
    isStandalone,
    navigateSettings,
    promptInstall,
    setLocation,
    setOpen,
    setTheme,
    updateAvailable,
  ]);

  const sessionItems = useMemo<PaletteItem[]>(() => {
    const sorted = [...sessions].sort((a, b) => {
      if (a.is_super && !b.is_super) return -1;
      if (!a.is_super && b.is_super) return 1;
      return (b.updated_at || "").localeCompare(a.updated_at || "");
    });

    return sorted.map((sess) => {
      const workerKey = sess.active_worker?.adapter_name || "";
      const workerLabel = WORKER_LABELS[workerKey] || workerKey || "agent";
      const subtitleParts = [
        workerLabel,
        sess.active_worker?.model,
        sess.branch,
        formatShortTime(sess.updated_at),
      ].filter(Boolean);

      return {
        id: `session-${sess.id}`,
        group: "sessions",
        title: sess.title || "未命名会话",
        subtitle: subtitleParts.join(" · "),
        badge: sess.is_super ? "Super" : sess.status === "running" ? "运行中" : undefined,
        keywords: [
          sess.title,
          sess.id,
          workerKey,
          workerLabel,
          sess.active_worker?.model,
          sess.summary,
          sess.branch,
        ]
          .filter(Boolean)
          .join(" "),
        icon: sess.is_super ? <Sparkles size={15} /> : <MessageSquare size={15} />,
        run: () => {
          onOpenSession(sess.id);
          setOpen(false);
        },
      };
    });
  }, [sessions, onOpenSession, setOpen]);

  const filteredActions = useMemo(
    () => quickActions.filter((item) => fuzzyMatch(`${item.title} ${item.subtitle ?? ""} ${item.keywords}`, query)),
    [quickActions, query]
  );

  const filteredSessions = useMemo(() => {
    const matched = sessionItems.filter((item) =>
      fuzzyMatch(`${item.title} ${item.subtitle ?? ""} ${item.keywords}`, query)
    );
    return query.trim() ? matched.slice(0, 20) : matched.slice(0, 8);
  }, [sessionItems, query]);

  const allItems = useMemo(
    () => [...filteredActions, ...filteredSessions],
    [filteredActions, filteredSessions]
  );

  // Reset search & focus on open
  useEffect(() => {
    if (!open) return;
    setQuery("");
    setSelectedIndex(0);
    const timer = window.setTimeout(() => inputRef.current?.focus(), 16);
    return () => window.clearTimeout(timer);
  }, [open]);

  // Clamp selected index when filter changes
  useEffect(() => {
    setSelectedIndex((prev) => {
      if (allItems.length === 0) return 0;
      return Math.min(prev, allItems.length - 1);
    });
  }, [allItems.length]);

  // Keyboard navigation when palette is open
  useEffect(() => {
    if (!open) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.isComposing) return;
      if (e.key === "Escape") {
        e.preventDefault();
        setOpen(false);
        return;
      }
      if (e.key === "ArrowDown") {
        e.preventDefault();
        setSelectedIndex((prev) =>
          allItems.length === 0 ? 0 : (prev + 1) % allItems.length
        );
        return;
      }
      if (e.key === "ArrowUp") {
        e.preventDefault();
        setSelectedIndex((prev) =>
          allItems.length === 0 ? 0 : (prev - 1 + allItems.length) % allItems.length
        );
        return;
      }
      if (e.key === "Enter") {
        const target = allItems[selectedIndex];
        if (target) {
          e.preventDefault();
          target.run();
        }
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, allItems, selectedIndex, setOpen]);

  // Keep selected item visible in scroll container
  useEffect(() => {
    if (!open || !listRef.current) return;
    const el = listRef.current.querySelector<HTMLElement>(
      `[data-cmdk-idx="${selectedIndex}"]`
    );
    el?.scrollIntoView({ block: "nearest" });
  }, [open, selectedIndex]);

  const handleSelectTimelineHit = useCallback(
    (hit: TimelineSearchHit) => {
      setTimelineOpen(false);
      onOpenSession(hit.session_id);
    },
    [onOpenSession]
  );

  return (
    <>
      {open && (
        <div
          className="ax-cmdk-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="命令面板"
          onMouseDown={(e) => {
            if (e.target === e.currentTarget) setOpen(false);
          }}
        >
          <div className="ax-cmdk-dialog">
            <div className="ax-cmdk-input-wrap">
              <Search size={16} style={{ color: "var(--muted)", flexShrink: 0 }} />
              <input
                ref={inputRef}
                type="text"
                className="ax-cmdk-input"
                value={query}
                onChange={(e) => {
                  setQuery(e.target.value);
                  setSelectedIndex(0);
                }}
                placeholder="跳转到页面、设置项或搜索最近会话（标题 / 引擎 / ID）…"
                autoComplete="off"
                spellCheck={false}
              />
              {query && (
                <button
                  type="button"
                  className="ax-icon-btn"
                  style={{ width: 26, height: 26 }}
                  onClick={() => {
                    setQuery("");
                    setSelectedIndex(0);
                    inputRef.current?.focus();
                  }}
                  title="清空"
                  aria-label="清空搜索"
                >
                  <X size={14} />
                </button>
              )}
              <kbd
                style={{
                  padding: "2px 6px",
                  borderRadius: 6,
                  border: "1px solid var(--border-strong)",
                  background: "var(--surface-elev)",
                  color: "var(--muted)",
                  fontSize: 11,
                  fontFamily: "var(--mono)",
                }}
              >
                Esc
              </kbd>
            </div>

            <div ref={listRef} className="ax-cmdk-list" role="listbox" aria-label="快捷命令与会话">
              {filteredActions.length > 0 && (
                <div>
                  <div
                    style={{
                      padding: "6px 12px 4px",
                      fontSize: 11,
                      fontWeight: 600,
                      color: "var(--muted)",
                    }}
                  >
                    快捷跳转与操作
                  </div>
                  {filteredActions.map((item, idx) => {
                    const isSelected = idx === selectedIndex;
                    return (
                      <button
                        key={item.id}
                        type="button"
                        role="option"
                        aria-selected={isSelected}
                        data-cmdk-idx={idx}
                        className={`ax-cmdk-item ${isSelected ? "is-selected" : ""}`}
                        onMouseEnter={() => setSelectedIndex(idx)}
                        onClick={item.run}
                      >
                        <span
                          style={{
                            display: "flex",
                            alignItems: "center",
                            gap: 10,
                            minWidth: 0,
                            flex: 1,
                          }}
                        >
                          <span
                            style={{
                              color: isSelected ? "var(--text-strong)" : "var(--text-secondary)",
                              display: "inline-flex",
                              flexShrink: 0,
                            }}
                          >
                            {item.icon}
                          </span>
                          <span style={{ minWidth: 0, display: "flex", flexDirection: "column", gap: 1 }}>
                            <span
                              style={{
                                fontWeight: 500,
                                overflow: "hidden",
                                textOverflow: "ellipsis",
                                whiteSpace: "nowrap",
                              }}
                            >
                              {item.title}
                            </span>
                            {item.subtitle && (
                              <span
                                style={{
                                  fontSize: 11.5,
                                  color: "var(--muted)",
                                  overflow: "hidden",
                                  textOverflow: "ellipsis",
                                  whiteSpace: "nowrap",
                                }}
                              >
                                {item.subtitle}
                              </span>
                            )}
                          </span>
                        </span>
                        <span style={{ display: "inline-flex", alignItems: "center", gap: 6, flexShrink: 0 }}>
                          {item.badge && (
                            <span className="ax-badge ax-badge-general">{item.badge}</span>
                          )}
                          {isSelected && (
                            <CornerDownLeft size={13} style={{ color: "var(--muted)" }} />
                          )}
                        </span>
                      </button>
                    );
                  })}
                </div>
              )}

              {(filteredSessions.length > 0 || sessionsQuery.isLoading) && (
                <div style={{ marginTop: filteredActions.length > 0 ? 6 : 0 }}>
                  <div
                    style={{
                      padding: "6px 12px 4px",
                      fontSize: 11,
                      fontWeight: 600,
                      color: "var(--muted)",
                      display: "flex",
                      alignItems: "center",
                      justifyContent: "space-between",
                    }}
                  >
                    <span>最近会话</span>
                    {sessionsQuery.isLoading && <Loader2 size={12} className="spin" />}
                  </div>
                  {filteredSessions.map((item, offset) => {
                    const globalIdx = filteredActions.length + offset;
                    const isSelected = globalIdx === selectedIndex;
                    return (
                      <button
                        key={item.id}
                        type="button"
                        role="option"
                        aria-selected={isSelected}
                        data-cmdk-idx={globalIdx}
                        className={`ax-cmdk-item ${isSelected ? "is-selected" : ""}`}
                        onMouseEnter={() => setSelectedIndex(globalIdx)}
                        onClick={item.run}
                      >
                        <span
                          style={{
                            display: "flex",
                            alignItems: "center",
                            gap: 10,
                            minWidth: 0,
                            flex: 1,
                          }}
                        >
                          <span
                            style={{
                              color: isSelected ? "var(--text-strong)" : "var(--text-secondary)",
                              display: "inline-flex",
                              flexShrink: 0,
                            }}
                          >
                            {item.icon}
                          </span>
                          <span style={{ minWidth: 0, display: "flex", flexDirection: "column", gap: 1 }}>
                            <span
                              style={{
                                fontWeight: 500,
                                overflow: "hidden",
                                textOverflow: "ellipsis",
                                whiteSpace: "nowrap",
                              }}
                            >
                              {item.title}
                            </span>
                            {item.subtitle && (
                              <span
                                style={{
                                  fontSize: 11.5,
                                  color: "var(--muted)",
                                  overflow: "hidden",
                                  textOverflow: "ellipsis",
                                  whiteSpace: "nowrap",
                                }}
                              >
                                {item.subtitle}
                              </span>
                            )}
                          </span>
                        </span>
                        <span style={{ display: "inline-flex", alignItems: "center", gap: 6, flexShrink: 0 }}>
                          {item.badge && (
                            <span className="ax-badge ax-badge-general">{item.badge}</span>
                          )}
                          {isSelected && (
                            <CornerDownLeft size={13} style={{ color: "var(--muted)" }} />
                          )}
                        </span>
                      </button>
                    );
                  })}
                </div>
              )}

              {allItems.length === 0 && !sessionsQuery.isLoading && (
                <div
                  style={{
                    padding: "28px 16px",
                    textAlign: "center",
                    fontSize: 13,
                    color: "var(--muted)",
                  }}
                >
                  未找到与「{query.trim()}」匹配的命令或会话
                </div>
              )}
            </div>

            <div
              style={{
                display: "flex",
                alignItems: "center",
                justifyContent: "space-between",
                gap: 12,
                padding: "8px 14px",
                borderTop: "1px solid var(--border)",
                background: "var(--rail-bg)",
                fontSize: 11.5,
                color: "var(--muted)",
              }}
            >
              <span>↑↓ 选择 · ↵ 执行 · Esc 关闭</span>
              <span>⌘K 随时呼出</span>
            </div>
          </div>
        </div>
      )}

      <TimelineSearchModal
        open={timelineOpen}
        currentSessionId={selectedSessionId}
        currentSessionTitle={currentSessionTitle}
        workerNames={WORKER_LABELS}
        onClose={() => setTimelineOpen(false)}
        onSelectHit={handleSelectTimelineHit}
      />
    </>
  );
}
