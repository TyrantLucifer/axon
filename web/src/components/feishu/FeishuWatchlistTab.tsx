import { useState } from "react";
import {
  BellRing,
  Check,
  Copy,
  History,
  QrCode,
  Search,
  ShieldCheck,
  Users,
  Zap,
} from "lucide-react";
import type {
  AgentPreset,
  FeishuAutoDispatchConfig,
  FeishuAutoDispatchStatus,
  FeishuChatItem,
  FeishuStatusView,
  WorkerInfo,
} from "../../types";
import { copyText } from "../../utils/clipboard";
import { SelectMenu } from "../SelectMenu";
import { FEISHU_COMMAND_EXAMPLES } from "./feishuHelpers";

interface FeishuWatchlistTabProps {
  status: FeishuStatusView | null;
  isConfigured: boolean;
  query: string;
  onChangeQuery: (q: string) => void;
  chats: FeishuChatItem[];
  searchIdentity: string;
  searchHint: string;
  loadingChats: boolean;
  selectedIDs: string[];
  ingestorEnabled: boolean;
  onChangeIngestorEnabled: (v: boolean) => void;
  watchlistDirty: boolean;
  savingWatchlist: boolean;
  onSearchChats: (q: string) => Promise<void>;
  onToggleChat: (chatID: string) => void;
  onSaveWatchlist: () => Promise<void>;
  adStatus: FeishuAutoDispatchStatus | null;
  adConfig: FeishuAutoDispatchConfig;
  onChangeAdConfig: (updater: (prev: FeishuAutoDispatchConfig) => FeishuAutoDispatchConfig) => void;
  adKeywordsInput: string;
  onChangeAdKeywordsInput: (val: string) => void;
  autoDispatchDirty: boolean;
  savingAutoDispatch: boolean;
  onSaveAutoDispatch: () => Promise<void>;
  presets: AgentPreset[];
  workers: WorkerInfo[];
  startingReg: boolean;
  onStartQR: (existingAppID?: string) => void;
  onGoToConnection: () => void;
  onOpenSession?: (sessionID: string) => void;
}

export function FeishuWatchlistTab({
  status,
  isConfigured,
  query,
  onChangeQuery,
  chats,
  searchIdentity,
  searchHint,
  loadingChats,
  selectedIDs,
  ingestorEnabled,
  onChangeIngestorEnabled,
  watchlistDirty,
  savingWatchlist,
  onSearchChats,
  onToggleChat,
  onSaveWatchlist,
  adStatus,
  adConfig,
  onChangeAdConfig,
  adKeywordsInput,
  onChangeAdKeywordsInput,
  autoDispatchDirty,
  savingAutoDispatch,
  onSaveAutoDispatch,
  presets,
  workers,
  startingReg,
  onStartQR,
  onGoToConnection,
  onOpenSession,
}: FeishuWatchlistTabProps) {
  const [copiedCmd, setCopiedCmd] = useState("");
  const maxChats = status?.max_total_chats || 20;

  const handleCopyCmd = (cmd: string) => {
    void copyText(cmd);
    setCopiedCmd(cmd);
    window.setTimeout(() => setCopiedCmd((cur) => (cur === cmd ? "" : cur)), 1500);
  };

  return (
    <div className="feishu-tab-stack">
      {/* 1. 主动旁听白名单 */}
      <section className="ax-card feishu-section-card">
        <div className="feishu-card-head">
          <div>
            <div className="feishu-card-title">
              <Users size={15} />
              <span>主动旁听白名单</span>
              <span className="feishu-count-pill">
                {selectedIDs.length} / {maxChats}
              </span>
            </div>
            <p className="feishu-section-desc">
              白名单群用于后台低频轮询旁听与 P0/P1 分诊（防风控间隔 ≥ {status?.poll_interval_sec || 90}s
              {status?.poller_running ? " · Poller 运行中" : ""}）。
            </p>
          </div>
          <button
            type="button"
            className={`btn ${watchlistDirty ? "primary" : "ghost"} sm`}
            disabled={savingWatchlist || !isConfigured}
            onClick={() => void onSaveWatchlist()}
          >
            <Check size={13} />
            <span>
              {savingWatchlist
                ? "保存中..."
                : watchlistDirty
                ? "保存白名单 · 有修改"
                : "保存白名单"}
            </span>
          </button>
        </div>

        <div className="feishu-toggle-strip">
          <label className="switch-row">
            <input
              type="checkbox"
              checked={ingestorEnabled}
              onChange={(e) => onChangeIngestorEnabled(e.target.checked)}
            />
            <span>启用后台定时旁听与 P0/P1 分诊（保存后热启停）</span>
          </label>
          {!status?.user_ready && isConfigured && (
            <button
              type="button"
              className="feishu-text-link-btn"
              onClick={onGoToConnection}
            >
              未授权个人 OAuth（仅可见 Bot 所在群）→ 去授权
            </button>
          )}
        </div>

        {selectedIDs.length > 0 && (
          <div className="selected-chips">
            <span className="chips-label">已选白名单（{selectedIDs.length}）：</span>
            {selectedIDs.map((id) => {
              const matched = chats.find((c) => c.chat_id === id);
              return (
                <button
                  key={id}
                  type="button"
                  className="selected-chip"
                  onClick={() => onToggleChat(id)}
                  title="点击移除"
                >
                  <span>{matched?.name || id}</span>
                  <span className="chip-x">×</span>
                </button>
              );
            })}
          </div>
        )}

        <div className="search-bar-row">
          <div className="search-input-wrap">
            <Search size={15} className="search-icon" />
            <input
              className="input search-input"
              placeholder="输入群名称关键词搜索飞书群聊..."
              value={query}
              onChange={(e) => onChangeQuery(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") void onSearchChats(query);
              }}
            />
          </div>
          <button
            type="button"
            className="btn ghost sm"
            disabled={loadingChats || !isConfigured}
            onClick={() => void onSearchChats(query)}
          >
            {loadingChats ? "搜索中..." : "搜索群聊"}
          </button>
        </div>

        {searchHint && <div className="feishu-hint">{searchHint}</div>}

        <div className="chat-picker-list">
          {chats.length === 0 ? (
            <div className="chat-picker-empty">
              {!isConfigured
                ? "请先在顶部完成飞书机器人初始化。"
                : loadingChats
                ? "正在拉取飞书群聊列表..."
                : searchIdentity === "bot"
                ? "当前 Bot 尚未被拉入任何群聊；把机器人拉进群，或前往「机器人与授权」完成个人 OAuth 即可免拉群搜索全量群聊。"
                : "未找到匹配的群聊，换个关键词试试。"}
            </div>
          ) : (
            chats.map((c) => {
              const checked = selectedIDs.includes(c.chat_id);
              return (
                <label key={c.chat_id} className={`chat-picker-item ${checked ? "checked" : ""}`}>
                  <input
                    type="checkbox"
                    checked={checked}
                    onChange={() => onToggleChat(c.chat_id)}
                  />
                  <div className="chat-picker-main">
                    <div className="chat-picker-name">
                      <span>{c.name}</span>
                      <span className="chat-type-tag">{c.chat_type === "p2p" ? "私聊" : "群聊"}</span>
                    </div>
                    <div className="chat-picker-sub">
                      <code>{c.chat_id}</code>
                      {c.description ? ` · ${c.description}` : ""}
                    </div>
                  </div>
                </label>
              );
            })
          )}
        </div>
      </section>

      {/* 2. 群指令 /a 与白名单告警全自动派活（同一配置模型，统一保存） */}
      <section className="ax-card feishu-section-card">
        <div className="feishu-card-head">
          <div>
            <div className="feishu-card-title">
              <Zap size={15} />
              <span>任意群 /a 派活 &amp; 白名单告警值班</span>
            </div>
            <p className="feishu-section-desc">
              本小时已派活 <strong>{adStatus?.dispatched_this_hour ?? 0}</strong> / {adConfig.max_per_hour || 12} 次 · <code>/super</code> 与 <code>/a?</code> 永不回同事群。
            </p>
          </div>
          <button
            type="button"
            className={`btn ${autoDispatchDirty ? "primary" : "ghost"} sm`}
            disabled={savingAutoDispatch}
            onClick={() => void onSaveAutoDispatch()}
          >
            <Check size={13} />
            <span>
              {savingAutoDispatch
                ? "保存中..."
                : autoDispatchDirty
                ? "保存派活规则 · 有修改"
                : "保存派活规则"}
            </span>
          </button>
        </div>

        {/* 子块 A：任意群 /a 与 /super */}
        <div className="feishu-autodispatch-item">
          <label className="switch-row">
            <input
              type="checkbox"
              checked={adConfig.self_command_enabled}
              onChange={(e) =>
                onChangeAdConfig((prev) => ({ ...prev, self_command_enabled: e.target.checked }))
              }
            />
            <span>
              <strong>全飞书任意群 <code>/a</code> 话题助手 &amp; <code>/super</code> 中枢主脑</strong>（不限白名单）
            </span>
          </label>

          <div className="ax-grid-2">
            <div className="feishu-mini-guide">
              <strong>未拉机器人的群</strong>
              <span>发 <code>/a</code> 由官方个人 OAuth 全局搜索捕捉并交由中枢处理，结果安全回执至你的私聊/工作台。</span>
            </div>
            <div className="feishu-mini-guide">
              <strong>已拉机器人的群</strong>
              <span><code>@Axon</code> 与 <code>/a</code> 0.1s 触发无按钮隐私 Bot 卡片；<code>/super</code> 与 <code>/a?</code> 私密直达主脑。</span>
            </div>
          </div>

          <div className="feishu-autodispatch-chips">
            {FEISHU_COMMAND_EXAMPLES.map((ex) => (
              <button
                key={ex.cmd}
                type="button"
                className="autodispatch-cmd-chip feishu-cmd-copy-btn"
                onClick={() => handleCopyCmd(ex.cmd)}
                title={`点击复制：${ex.cmd}`}
              >
                <span>{ex.cmd}</span>
                <em className="feishu-cmd-tag">{ex.desc}</em>
                {copiedCmd === ex.cmd ? <Check size={11} /> : <Copy size={11} />}
              </button>
            ))}
          </div>

          {adStatus?.global_search_status && adStatus.global_search_status !== "idle" && (
            <div
              className={`feishu-diag-bar ${
                adStatus.global_search_status === "ready" ? "is-ok" : "is-warn"
              }`}
            >
              <div className="feishu-diag-text">
                <ShieldCheck size={14} />
                <span>{adStatus.global_search_hint}</span>
              </div>
              {adStatus.global_search_status === "missing_scope" && status?.app_id && (
                <button
                  type="button"
                  className="btn ghost xs"
                  disabled={startingReg}
                  onClick={() => onStartQR(status.app_id)}
                >
                  <QrCode size={12} />
                  <span>扫码补开 search:message</span>
                </button>
              )}
            </div>
          )}
        </div>

        {/* 子块 B：白名单群告警无人值守 */}
        <div className="feishu-autodispatch-item">
          <label className="switch-row">
            <input
              type="checkbox"
              checked={adConfig.auto_alert_enabled}
              onChange={(e) =>
                onChangeAdConfig((prev) => ({ ...prev, auto_alert_enabled: e.target.checked }))
              }
            />
            <BellRing size={14} />
            <span>
              <strong>白名单群无人值守告警自动值班</strong>（命中 P0/P1 自动派活排查）
            </span>
          </label>

          <div className="feishu-autodispatch-grid">
            <div className="field">
              <span>触发告警级别</span>
              <SelectMenu
                value={adConfig.auto_alert_min_level || "P0"}
                options={[
                  { value: "P0", label: "仅 P0 紧急告警（推荐）", desc: "报警、故障、阻塞、OOM 等高优信号" },
                  { value: "P1", label: "P0 + P1 重要消息", desc: "含 @我 与明确指派/报错请求" },
                ]}
                onChange={(v) =>
                  onChangeAdConfig((prev) => ({ ...prev, auto_alert_min_level: v }))
                }
              />
            </div>

            <div className="field">
              <span>自动派活执行目标</span>
              <SelectMenu
                value={adConfig.auto_alert_target || "super"}
                options={[
                  {
                    value: "super",
                    label: "✨ 中枢主脑 · Axon Core（推荐）",
                    desc: "自动拆解任务、调度专家编队并输出 3 行结论与决策卡",
                  },
                  ...presets.map((p) => ({
                    value: `preset:${p.id}`,
                    label: `${p.avatar || "🤖"} 专家 · ${p.name}`,
                    desc: p.description || `委托给 ${p.id} 后台执行并汇报中枢主脑`,
                  })),
                  ...workers.map((w) => ({
                    value: `worker:${w.name}`,
                    label: `引擎直连 · ${w.name}`,
                    desc: "新建独立会话直接排查",
                  })),
                ]}
                onChange={(v) =>
                  onChangeAdConfig((prev) => ({ ...prev, auto_alert_target: v }))
                }
              />
            </div>

            <div className="field">
              <span>防告警风暴限流（每小时上限）</span>
              <SelectMenu
                value={String(adConfig.max_per_hour || 12)}
                options={[
                  { value: "6", label: "6 次 / 小时（保守省 Token）" },
                  { value: "12", label: "12 次 / 小时（默认推荐）" },
                  { value: "24", label: "24 次 / 小时（值班高频）" },
                  { value: "50", label: "50 次 / 小时（宽松）" },
                ]}
                onChange={(v) =>
                  onChangeAdConfig((prev) => ({ ...prev, max_per_hour: Number(v) || 12 }))
                }
              />
            </div>

            <label className="field">
              <span>可选关键词白名单（逗号分隔，留空不限）</span>
              <input
                className="input sm"
                value={adKeywordsInput}
                onChange={(e) => onChangeAdKeywordsInput(e.target.value)}
                placeholder="如：OOM, 报警, 失败, P0"
              />
            </label>
          </div>

          <div className="feishu-autodispatch-meta">
            <label className="switch-row">
              <input
                type="checkbox"
                checked={adConfig.notify_feishu}
                onChange={(e) =>
                  onChangeAdConfig((prev) => ({ ...prev, notify_feishu: e.target.checked }))
                }
              />
              <span>自动派活时在我的私密飞书工作台/机器人私聊推送直达卡片</span>
            </label>
          </div>
        </div>
      </section>

      {/* 3. 最近自动派活记录 */}
      <section className="ax-card feishu-section-card">
        <div className="feishu-card-head">
          <div className="feishu-card-title">
            <History size={15} />
            <span>最近自动派活记录</span>
            {adStatus?.recent && adStatus.recent.length > 0 && (
              <span className="feishu-count-pill">{adStatus.recent.length} 条</span>
            )}
          </div>
          <span className="feishu-muted-hint">点击任意记录直达对应会话</span>
        </div>

        {adStatus?.recent && adStatus.recent.length > 0 ? (
          <div className="feishu-autodispatch-log-list">
            {adStatus.recent.slice(0, 8).map((rec) => (
              <button
                key={rec.id}
                type="button"
                className="feishu-autodispatch-log-row"
                onClick={() => {
                  if (rec.session_id && onOpenSession) onOpenSession(rec.session_id);
                }}
              >
                <span className={`autodispatch-kind-tag ${rec.kind === "auto_alert" ? "alert" : "cmd"}`}>
                  {rec.kind === "auto_alert" ? `🚨 ${rec.trigger}` : `⚡ ${rec.trigger}`}
                </span>
                <span className="autodispatch-log-main">
                  <strong>{rec.chat_name || rec.chat_id}</strong>
                  <span> → {rec.target}</span>
                  {rec.snippet && <em> · {rec.snippet}</em>}
                </span>
                <span className="autodispatch-log-time">
                  {new Date(rec.created_at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}
                </span>
              </button>
            ))}
          </div>
        ) : (
          <div className="feishu-empty-block">
            暂无自动派活记录。在飞书任意群发送 <code>/axon</code> 或触发白名单告警后，执行记录将在此实时展示。
          </div>
        )}
      </section>
    </div>
  );
}
