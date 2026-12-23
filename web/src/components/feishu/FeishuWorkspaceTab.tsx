import { useState } from "react";
import {
  Check,
  ChevronDown,
  Copy,
  ExternalLink,
  EyeOff,
  FileText,
  Folder,
  Globe,
  MessageSquarePlus,
  QrCode,
  SlidersHorizontal,
  Trash2,
  Users,
} from "lucide-react";
import type { FeishuChatItem, FeishuStatusView, FeishuWorkspace, Project } from "../../types";
import { copyText } from "../../utils/clipboard";
import { SelectMenu } from "../SelectMenu";
import { FEISHU_MENU_EVENT_KEYS } from "./feishuHelpers";

interface FeishuWorkspaceTabProps {
  status: FeishuStatusView | null;
  isConfigured: boolean;
  workspaces: FeishuWorkspace[];
  projects: Project[];
  chats: FeishuChatItem[];
  creatingWorkspace: boolean;
  savingTraceMode: boolean;
  publicUrlInput: string;
  onChangePublicUrl: (value: string) => void;
  savingPublicUrl: boolean;
  startingReg: boolean;
  openConsoleBase: string;
  onCreateOrBindWorkspace: (projectID: string, existingChatID?: string) => Promise<void>;
  onDeleteWorkspace: (chatID: string) => Promise<void>;
  onSaveTraceMode: (mode: "conclusion_only" | "phase_only") => Promise<void>;
  onSavePublicUrl: (overrideUrl?: string) => Promise<void>;
  onStartQR: (existingAppID?: string) => void;
}

export function FeishuWorkspaceTab({
  status,
  isConfigured,
  workspaces,
  projects,
  chats,
  creatingWorkspace,
  savingTraceMode,
  publicUrlInput,
  onChangePublicUrl,
  savingPublicUrl,
  startingReg,
  openConsoleBase,
  onCreateOrBindWorkspace,
  onDeleteWorkspace,
  onSaveTraceMode,
  onSavePublicUrl,
  onStartQR,
}: FeishuWorkspaceTabProps) {
  const [newWsProjectID, setNewWsProjectID] = useState("");
  const [bindExistingChatID, setBindExistingChatID] = useState("");
  const [bindProjectID, setBindProjectID] = useState("");
  const [copiedMenuKey, setCopiedMenuKey] = useState("");

  const hasMainWorkspace = workspaces.some((w) => !w.project_id);
  const availableExistingChats = chats.filter(
    (c) => !workspaces.some((w) => w.chat_id === c.chat_id)
  );
  const currentTraceMode =
    status?.public_group_trace_mode === "phase_only" ? "phase_only" : "conclusion_only";
  const publicUrlDirty = publicUrlInput.trim() !== (status?.public_url || "").trim();

  const handleCopyMenuKey = (key: string) => {
    void copyText(key);
    setCopiedMenuKey(key);
    window.setTimeout(() => setCopiedMenuKey((cur) => (cur === key ? "" : cur)), 1500);
  };

  if (!isConfigured) {
    return (
      <section className="ax-card feishu-section-card">
        <div className="feishu-empty-block">
          请先在顶部完成飞书机器人初始化，随后即可在此管理并发话题工作台、同事群隐私与卡片外链域名。
        </div>
      </section>
    );
  }

  return (
    <div className="feishu-tab-stack">
      {/* 1. 并发话题工作台 */}
      <section className="ax-card feishu-section-card">
        <div className="feishu-card-head">
          <div>
            <div className="feishu-card-title">
              <MessageSquarePlus size={15} />
              <span>并发话题工作台</span>
              <span className="feishu-count-pill">{workspaces.length} 个已绑定</span>
            </div>
            <p className="feishu-section-desc">
              1 话题 = 1 独立并发会话：发新话题开新会话（首句支持 <code>@claude</code> / <code>@codex</code> / <code>@gemini</code> / <code>@agy</code> / <code>@deepseek</code> / <code>@pi</code>），话题内直接回复即续聊，定时任务与告警也会自动建独立话题。
            </p>
          </div>
          {!hasMainWorkspace && (
            <button
              type="button"
              className="btn primary sm"
              disabled={creatingWorkspace || !status?.bot_ready}
              onClick={() => void onCreateOrBindWorkspace("")}
            >
              <MessageSquarePlus size={13} />
              <span>{creatingWorkspace ? "创建中..." : "一键创建总工作台"}</span>
            </button>
          )}
        </div>

        {workspaces.length > 0 ? (
          <div className="feishu-ws-list">
            {workspaces.map((ws) => {
              const proj = ws.project_id
                ? projects.find((p) => p.id === ws.project_id)
                : undefined;
              return (
                <div key={ws.chat_id} className="feishu-ws-row">
                  <div className="feishu-ws-info">
                    <span className="feishu-ws-name">{ws.name}</span>
                    <span className={`feishu-ws-badge ${ws.project_id ? "project" : "main"}`}>
                      {ws.project_id ? `项目专属 · ${proj?.name || ws.project_id}` : "总工作台"}
                    </span>
                    <code className="feishu-ws-id">{ws.chat_id}</code>
                  </div>
                  <button
                    type="button"
                    className="btn ghost xs"
                    onClick={() => void onDeleteWorkspace(ws.chat_id)}
                    title="解除绑定（不会解散飞书原群）"
                  >
                    <Trash2 size={12} />
                    <span>解绑</span>
                  </button>
                </div>
              );
            })}
          </div>
        ) : (
          <div className="feishu-empty-block">
            尚未绑定话题工作台。点击右上角「一键创建总工作台」或从下方按项目/已有群创建。
          </div>
        )}

        {(projects.length > 0 || availableExistingChats.length > 0) && (
          <div className="feishu-ws-creators">
            {projects.length > 0 && (
              <div className="feishu-ws-creator-card">
                <div className="feishu-ws-creator-label">按项目新建专属话题群</div>
                <div className="feishu-ws-action-group">
                  <SelectMenu
                    value={newWsProjectID}
                    variant="compact"
                    placeholder="选择项目..."
                    leadingIcon={<Folder size={13} />}
                    options={projects.map((p) => ({
                      value: p.id,
                      label: p.name,
                      desc: p.repo_path || "自动继承项目目录与背景",
                    }))}
                    onChange={setNewWsProjectID}
                  />
                  <button
                    type="button"
                    className="btn ghost sm"
                    disabled={creatingWorkspace || !newWsProjectID || !status?.bot_ready}
                    onClick={async () => {
                      await onCreateOrBindWorkspace(newWsProjectID);
                      setNewWsProjectID("");
                    }}
                  >
                    <MessageSquarePlus size={13} />
                    <span>创建</span>
                  </button>
                </div>
              </div>
            )}

            {availableExistingChats.length > 0 && (
              <div className="feishu-ws-creator-card">
                <div className="feishu-ws-creator-label">将已有群聊绑定为工作台</div>
                <div className="feishu-ws-action-group">
                  <SelectMenu
                    value={bindExistingChatID}
                    variant="compact"
                    placeholder="选择已有群聊..."
                    leadingIcon={<Users size={13} />}
                    options={availableExistingChats.map((c) => ({
                      value: c.chat_id,
                      label: c.name,
                      desc: c.chat_mode === "topic" ? `话题群 · ${c.chat_id}` : c.chat_id,
                    }))}
                    onChange={setBindExistingChatID}
                  />
                  {projects.length > 0 && (
                    <SelectMenu
                      value={bindProjectID}
                      variant="compact"
                      placeholder="不限项目"
                      leadingIcon={<Folder size={13} />}
                      options={[
                        { value: "", label: "作为总工作台（不限项目）" },
                        ...projects.map((p) => ({
                          value: p.id,
                          label: p.name,
                        })),
                      ]}
                      onChange={setBindProjectID}
                    />
                  )}
                  <button
                    type="button"
                    className="btn ghost sm"
                    disabled={creatingWorkspace || !bindExistingChatID}
                    onClick={async () => {
                      await onCreateOrBindWorkspace(bindProjectID, bindExistingChatID);
                      setBindExistingChatID("");
                      setBindProjectID("");
                    }}
                  >
                    <Check size={13} />
                    <span>绑定</span>
                  </button>
                </div>
              </div>
            )}
          </div>
        )}

        <div className="feishu-inline-note feishu-note-row">
          <span>
            免 <code>@机器人</code> 接收话题群全部消息需开通应用权限 <code>im:message.group_msg</code>（未开通前需在话题里 <code>@机器人</code> 触发）。
          </span>
          {status?.app_id && (
            <span className="feishu-inline-actions">
              <button
                type="button"
                className="btn ghost xs"
                disabled={startingReg}
                onClick={() => onStartQR(status.app_id)}
              >
                <QrCode size={12} />
                <span>扫码补权限</span>
              </button>
              <a
                className="btn ghost xs"
                href={`${openConsoleBase}/app/${status.app_id}/auth?q=im:message.group_msg`}
                target="_blank"
                rel="noreferrer"
              >
                <ExternalLink size={12} />
                <span>权限后台</span>
              </a>
            </span>
          )}
        </div>
      </section>

      {/* 2. 同事群卡片隐私 & 外部访问域名 */}
      <section className="ax-card feishu-section-card">
        <div className="feishu-card-head">
          <div>
            <div className="feishu-card-title">
              <EyeOff size={15} />
              <span>群聊卡片隐私与外链域名</span>
            </div>
            <p className="feishu-section-desc">
              控制同事群/公开群中卡片的中间过程可见度，并统一配置卡片内在线文件预览与 Web 控制台跳转域名。
            </p>
          </div>
          <span className="ax-badge ax-badge-corp">
            <FileText size={11} />
            <span>file:// 自动重写为在线预览</span>
          </span>
        </div>

        <div className="feishu-subsection">
          <div className="feishu-subsection-head">
            <strong>同事群 / 公开群过程可见度</strong>
            <span className="feishu-muted-hint">点选后立即生效</span>
          </div>
          <div className="ax-grid-2">
            {(
              [
                {
                  value: "conclusion_only" as const,
                  title: "仅展示最终结论 · 推荐",
                  desc: "隐藏全部工具调用、本地路径与 SQL 细节，仅输出干净结论与脱敏卡片。",
                },
                {
                  value: "phase_only" as const,
                  title: "仅展示脱敏阶段",
                  desc: "展示「正在分析 / 检索中」等抽象执行阶段，依然隐藏原始参数与私人按钮。",
                },
              ] as const
            ).map((opt) => {
              const active = currentTraceMode === opt.value;
              return (
                <button
                  key={opt.value}
                  type="button"
                  disabled={savingTraceMode}
                  className={`feishu-choice-card ${active ? "is-active" : ""}`}
                  onClick={() => void onSaveTraceMode(opt.value)}
                >
                  <div className="feishu-choice-head">
                    <strong>{opt.title}</strong>
                    {active && <Check size={14} className="feishu-choice-check" />}
                  </div>
                  <span>{opt.desc}</span>
                </button>
              );
            })}
          </div>
        </div>

        <div className="feishu-subsection feishu-subsection-divider">
          <div className="feishu-subsection-head">
            <strong className="feishu-inline-title">
              <Globe size={13} />
              <span>卡片外部访问域名（<code>daemon.public_url</code>）</span>
            </strong>
            {status?.effective_public_url && (
              <span className="feishu-muted-hint">
                当前生效：<code>{status.effective_public_url}</code>
                {status.public_url ? "（自定义）" : "（自动推断）"}
              </span>
            )}
          </div>
          <div className="feishu-url-row">
            <input
              type="url"
              className="input sm feishu-url-input"
              placeholder={status?.effective_public_url || "https://axon.example.com:7788"}
              value={publicUrlInput}
              onChange={(e) => onChangePublicUrl(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  e.preventDefault();
                  void onSavePublicUrl();
                }
              }}
            />
            <button
              type="button"
              className={`btn ${publicUrlDirty ? "primary" : "ghost"} sm`}
              disabled={savingPublicUrl}
              onClick={() => void onSavePublicUrl()}
            >
              {savingPublicUrl ? "保存中..." : publicUrlDirty ? "保存域名 · 有修改" : "保存域名"}
            </button>
            {status?.public_url && (
              <button
                type="button"
                className="btn ghost sm"
                disabled={savingPublicUrl}
                onClick={() => void onSavePublicUrl("")}
              >
                恢复自动推断
              </button>
            )}
          </div>
          <p className="feishu-ws-tip" style={{ margin: 0 }}>
            卡片内的 <code>file://</code> 本地路径会拼接上述域名重写为 <code>/api/v1/files/view</code> 在线预览链接；任务回执中的「Web 控制台」跳转链接同样复用该域名。
          </p>
        </div>
      </section>

      {/* 3. 可折叠：飞书底部菜单与交互命令速查 */}
      <details className="ax-card feishu-collapsible">
        <summary className="feishu-collapsible-summary">
          <div className="feishu-card-title">
            <SlidersHorizontal size={15} />
            <span>机器人底部菜单事件 Key 与快捷命令</span>
            <span className="feishu-muted-hint">（可选配置）</span>
          </div>
          <ChevronDown size={15} className="feishu-collapsible-chevron" />
        </summary>
        <div className="feishu-collapsible-body">
          <p className="feishu-section-desc">
            已原生支持话题并发路由、私聊引用卡片精准续聊与卡片 2.0 实时思考流（发送 <code>/workspace</code> 建话题群或 <code>/menu</code> 唤出主控台）。如需在飞书底部栏添加一键菜单，点击复制对应事件 Key：
          </p>
          <div className="feishu-menu-keys-grid">
            {FEISHU_MENU_EVENT_KEYS.map((item) => (
              <button
                key={item.key}
                type="button"
                className="feishu-menu-key-chip"
                onClick={() => handleCopyMenuKey(item.key)}
                title="点击复制事件 Key"
              >
                <code>{item.key}</code>
                <span>{item.label}</span>
                {copiedMenuKey === item.key ? <Check size={12} /> : <Copy size={12} />}
              </button>
            ))}
          </div>
          {status?.app_id && (
            <div className="feishu-inline-actions">
              <a
                className="btn ghost sm"
                href={`${openConsoleBase}/app/${status.app_id}/bot`}
                target="_blank"
                rel="noreferrer"
              >
                <ExternalLink size={13} />
                <span>打开飞书底部菜单配置</span>
              </a>
              <button
                type="button"
                className="btn ghost sm"
                disabled={startingReg}
                onClick={() => onStartQR(status.app_id)}
              >
                <QrCode size={13} />
                <span>扫码补齐卡片/菜单回调</span>
              </button>
            </div>
          )}
        </div>
      </details>
    </div>
  );
}
