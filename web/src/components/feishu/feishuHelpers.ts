import type {
  FeishuAutoDispatchConfig,
  FeishuAutoDispatchStatus,
  FeishuStatusView,
  FeishuWorkspace,
} from "../../types";

export type FeishuTabId = "connection" | "workspace" | "watchlist";

export type SummaryTone = "ok" | "warn" | "neutral";

export interface FeishuSummaryMetric {
  id: string;
  tab: FeishuTabId;
  label: string;
  value: string;
  detail: string;
  tone: SummaryTone;
}

export const DEFAULT_AUTODISPATCH_CONFIG: FeishuAutoDispatchConfig = {
  self_command_enabled: true,
  self_command_reply_in_thread: false,
  auto_alert_enabled: false,
  auto_alert_min_level: "P0",
  auto_alert_target: "super",
  auto_alert_keywords: [],
  max_per_hour: 12,
  notify_feishu: true,
};

export const FEISHU_MENU_EVENT_KEYS: ReadonlyArray<{ key: string; label: string }> = [
  { key: "axon_workspace", label: "话题工作台" },
  { key: "axon_sessions", label: "我的会话" },
  { key: "axon_new", label: "新建会话" },
  { key: "axon_engine", label: "引擎/模型" },
  { key: "axon_cron", label: "定时任务" },
];

export const FEISHU_COMMAND_EXAMPLES: ReadonlyArray<{ cmd: string; desc: string }> = [
  { cmd: "/a 总结这个话题的关键结论", desc: "携带上下文回复" },
  { cmd: "/a @codex 排查这个报错", desc: "指定引擎/专家" },
  { cmd: "/a? 私密总结这个讨论", desc: "私密直达中枢主脑" },
  { cmd: "/super 跨群排查并派专家跟进", desc: "直达中枢主脑" },
];

export function parseKeywordsInput(raw: string): string[] {
  return raw
    .split(/[,，\n]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}

export function formatKeywordsInput(keywords?: string[]): string {
  return (keywords ?? []).join(", ");
}

export function getOpenConsoleBase(brand?: string): string {
  return brand === "lark" ? "https://open.larksuite.com" : "https://open.feishu.cn";
}

export function isWatchlistDirty(
  status: FeishuStatusView | null,
  selectedIDs: string[],
  ingestorEnabled: boolean,
  includeShortcuts: boolean
): boolean {
  if (!status) return false;
  if (Boolean(status.user_ingestor_enabled) !== ingestorEnabled) return true;
  if (Boolean(status.include_feed_shortcuts) !== includeShortcuts) return true;
  const saved = status.watchlist_chat_ids ?? [];
  if (saved.length !== selectedIDs.length) return true;
  const savedSet = new Set(saved);
  return selectedIDs.some((id) => !savedSet.has(id));
}

export function isAutoDispatchDirty(
  saved: FeishuAutoDispatchConfig | undefined,
  draft: FeishuAutoDispatchConfig,
  keywordsInput: string
): boolean {
  if (!saved) return false;
  if (Boolean(saved.self_command_enabled) !== Boolean(draft.self_command_enabled)) return true;
  if (Boolean(saved.auto_alert_enabled) !== Boolean(draft.auto_alert_enabled)) return true;
  if ((saved.auto_alert_min_level || "P0") !== (draft.auto_alert_min_level || "P0")) return true;
  if ((saved.auto_alert_target || "super") !== (draft.auto_alert_target || "super")) return true;
  if ((saved.max_per_hour || 12) !== (draft.max_per_hour || 12)) return true;
  if (Boolean(saved.notify_feishu) !== Boolean(draft.notify_feishu)) return true;
  const savedKw = saved.auto_alert_keywords ?? [];
  const draftKw = parseKeywordsInput(keywordsInput);
  if (savedKw.length !== draftKw.length) return true;
  return savedKw.some((item, idx) => item !== draftKw[idx]);
}

export function buildFeishuSummaryMetrics(
  status: FeishuStatusView | null,
  workspaces: FeishuWorkspace[],
  adStatus: FeishuAutoDispatchStatus | null,
  adConfig: FeishuAutoDispatchConfig
): FeishuSummaryMetric[] {
  const isConfigured = Boolean(status?.app_id);
  const maxChats = status?.max_total_chats || 20;
  const watchlistCount = status?.watchlist_chat_ids?.length ?? 0;
  const hasMainWs = workspaces.some((w) => !w.project_id);
  const projectWsCount = workspaces.filter((w) => Boolean(w.project_id)).length;
  const dispatchedThisHour = adStatus?.dispatched_this_hour ?? 0;
  const maxPerHour = adConfig.max_per_hour || 12;

  const botMetric: FeishuSummaryMetric = {
    id: "bot",
    tab: "connection",
    label: "Bot 长连接",
    value: status?.bot_ready
      ? status?.bot_running
        ? "运行中"
        : "已暂停"
      : isConfigured
      ? "待修复"
      : "待初始化",
    detail: status?.bot_ready
      ? status.bot_name || status.app_id
      : isConfigured
      ? "请检查凭据或开启机器人能力"
      : "点击右上角一键扫码创建",
    tone: status?.bot_ready && status?.bot_running ? "ok" : "warn",
  };

  const oauthMetric: FeishuSummaryMetric = {
    id: "oauth",
    tab: "connection",
    label: "个人 OAuth",
    value: status?.user_ready ? "已授权" : "未连接",
    detail: status?.user_ready
      ? `${status.user_name || status.user_open_id || "本人"} · 免拉群搜索`
      : "授权后可搜全量群并捕捉未拉群 /axon",
    tone: status?.user_ready ? "ok" : "neutral",
  };

  const workspaceMetric: FeishuSummaryMetric = {
    id: "workspace",
    tab: "workspace",
    label: "话题工作台",
    value: `${workspaces.length} 个群`,
    detail:
      workspaces.length === 0
        ? "尚未绑定，建议一键创建总工作台"
        : `${hasMainWs ? "含总工作台" : "未建总工作台"}${projectWsCount > 0 ? ` · ${projectWsCount} 个项目群` : ""}`,
    tone: workspaces.length > 0 ? "ok" : "neutral",
  };

  const pollerRunning = Boolean(status?.poller_running);
  const watchlistMetric: FeishuSummaryMetric = {
    id: "watchlist",
    tab: "watchlist",
    label: "旁听与派活",
    value: `${watchlistCount} / ${maxChats} 群`,
    detail: `${pollerRunning ? "旁听运行中" : status?.user_ingestor_enabled ? "已开启旁听" : "旁听未开启"} · 本小时 ${dispatchedThisHour}/${maxPerHour}`,
    tone: pollerRunning || adConfig.self_command_enabled ? "ok" : "neutral",
  };

  return [botMetric, oauthMetric, workspaceMetric, watchlistMetric];
}

export function needsConnectionAttention(
  status: FeishuStatusView | null,
  adStatus: FeishuAutoDispatchStatus | null
): boolean {
  if (!status?.app_id || !status.bot_ready) return true;
  if (adStatus?.global_search_status === "missing_scope") return true;
  return false;
}
