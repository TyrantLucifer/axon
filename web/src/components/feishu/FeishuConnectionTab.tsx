import { useState } from "react";
import {
  Check,
  Copy,
  ExternalLink,
  KeyRound,
  LogOut,
  QrCode,
  Search,
  Settings2,
  ShieldCheck,
  UserCheck,
} from "lucide-react";
import type { FeishuAutoDispatchStatus, FeishuStatusView } from "../../types";
import { copyText } from "../../utils/clipboard";

interface FeishuConnectionTabProps {
  status: FeishuStatusView | null;
  adStatus: FeishuAutoDispatchStatus | null;
  isConfigured: boolean;
  redirectURI: string;
  openConsoleBase: string;
  startingReg: boolean;
  oauthLoading: boolean;
  onOpenSetup: () => void;
  onStartQR: (existingAppID?: string) => void;
  onStartOAuth: () => void;
  onLogoutOAuth: () => void;
}

export function FeishuConnectionTab({
  status,
  adStatus,
  isConfigured,
  redirectURI,
  openConsoleBase,
  startingReg,
  oauthLoading,
  onOpenSetup,
  onStartQR,
  onStartOAuth,
  onLogoutOAuth,
}: FeishuConnectionTabProps) {
  const [copiedField, setCopiedField] = useState("");

  const handleCopy = (key: string, value: string) => {
    if (!value) return;
    void copyText(value);
    setCopiedField(key);
    window.setTimeout(() => setCopiedField((cur) => (cur === key ? "" : cur)), 1600);
  };

  const identityRows = [
    { key: "app_id", label: "App ID", value: status?.app_id || "" },
    { key: "bot_open_id", label: "Bot OpenID", value: status?.bot_open_id || "" },
    { key: "owner_open_id", label: "Owner OpenID", value: status?.owner_open_id || "" },
    {
      key: "brand",
      label: "开放平台环境",
      value: status?.brand === "lark" ? "Lark 国际版 (larksuite.com)" : "飞书中国版 (feishu.cn)",
      copyable: false,
    },
  ];

  return (
    <div className="feishu-tab-stack">
      {/* 1. Bot 应用凭据与连接详情 */}
      <section className="ax-card feishu-section-card">
        <div className="feishu-card-head">
          <div>
            <div className="feishu-card-title">
              <KeyRound size={15} />
              <span>应用凭据与长连接</span>
            </div>
            <p className="feishu-section-desc">
              纯 Go 原生 WebSocket 长连接直连飞书开放平台，无需公网 Webhook 入口。
            </p>
          </div>
          <div className="feishu-actions-bar">
            {status?.app_id && (
              <a
                className="btn ghost sm"
                href={`${openConsoleBase}/app/${status.app_id}`}
                target="_blank"
                rel="noreferrer"
              >
                <ExternalLink size={13} />
                <span>开放平台后台</span>
              </a>
            )}
            <button type="button" className="btn ghost sm" onClick={onOpenSetup}>
              <Settings2 size={13} />
              <span>{isConfigured ? "修改凭据 / 更换机器人" : "初始化机器人"}</span>
            </button>
          </div>
        </div>

        <div className="feishu-kv-grid">
          {identityRows.map((row) => (
            <div key={row.key} className="feishu-kv-item">
              <span className="feishu-kv-label">{row.label}</span>
              <div className="feishu-kv-value-row">
                <code className="feishu-kv-code">{row.value || "未配置"}</code>
                {row.copyable !== false && row.value && (
                  <button
                    type="button"
                    className="btn ghost xs feishu-copy-icon-btn"
                    onClick={() => handleCopy(row.key, row.value)}
                    title={`复制 ${row.label}`}
                  >
                    {copiedField === row.key ? <Check size={12} /> : <Copy size={12} />}
                  </button>
                )}
              </div>
            </div>
          ))}
        </div>

        <div className="feishu-inline-note">
          {status?.bot_ready ? (
            <span>
              在飞书私聊「<strong>{status.bot_name}</strong>」发送 <code>/ls</code>、<code>/new 标题</code> 或直接提问，消息会与本控制台实时双向同步。
            </span>
          ) : (
            <span>
              {status?.hint || "尚未完成机器人初始化，点击右上角「初始化机器人」即可手机扫码 30 秒创建。"}
            </span>
          )}
        </div>
      </section>

      {/* 2. 个人 OAuth 2.0 授权 */}
      <section className="ax-card feishu-section-card">
        <div className="feishu-card-head">
          <div>
            <div className="feishu-card-title">
              <UserCheck size={15} />
              <span>个人 OAuth 2.0 授权</span>
              <span className={`status-tag ${status?.user_ready ? "ok" : "warn"}`}>
                {status?.user_ready ? `已连接 · ${status.user_name || "本人"}` : "未授权（可选）"}
              </span>
            </div>
            <p className="feishu-section-desc">
              开启后可免拉 Bot 搜索个人全部可见群聊、启用低频定时旁听，并静默捕捉未拉群里的 <code>/a</code> 与 <code>/super</code> 指令。
            </p>
          </div>
          {isConfigured && (
            <div className="feishu-actions-bar">
              {status?.user_ready ? (
                <button type="button" className="btn ghost sm" onClick={onLogoutOAuth}>
                  <LogOut size={13} />
                  <span>断开个人授权</span>
                </button>
              ) : (
                <button
                  type="button"
                  className="btn primary sm"
                  disabled={oauthLoading}
                  onClick={onStartOAuth}
                >
                  <ExternalLink size={13} />
                  <span>{oauthLoading ? "跳转中..." : "发起 OAuth 授权"}</span>
                </button>
              )}
            </div>
          )}
        </div>

        {!isConfigured ? (
          <div className="feishu-inline-note">请先初始化并绑定飞书机器人，再按需开启个人 OAuth 授权。</div>
        ) : status?.user_ready ? (
          <div className="feishu-oauth-connected">
            <div className="feishu-oauth-meta">
              <ShieldCheck size={15} className="feishu-ok-icon" />
              <span>
                已授权账号：<strong>{status.user_name || "本人"}</strong>
                {status.user_open_id ? (
                  <>
                    {" · "}<code>{status.user_open_id}</code>
                  </>
                ) : null}
                {" · "}Token 独立保存在服务端并自动续期
              </span>
            </div>
            {status.app_id && (
              <button
                type="button"
                className="btn ghost xs"
                disabled={startingReg}
                onClick={() => onStartQR(status.app_id)}
              >
                <QrCode size={12} />
                <span>扫码补开权限</span>
              </button>
            )}
          </div>
        ) : (
          <div className="feishu-oauth-steps">
            <div className="feishu-step-row">
              <span className="feishu-step-num">1</span>
              <div className="feishu-step-body">
                <div className="feishu-step-title">
                  <span>在飞书应用「安全设置 → 重定向 URL」添加下方回调地址</span>
                  {status?.app_id && (
                    <a
                      href={`${openConsoleBase}/app/${status.app_id}/safe`}
                      target="_blank"
                      rel="noreferrer"
                      className="feishu-text-link"
                    >
                      <span>直达安全设置</span>
                      <ExternalLink size={11} />
                    </a>
                  )}
                </div>
                <div className="feishu-copy-field">
                  <code>{redirectURI}</code>
                  <button
                    type="button"
                    className="btn ghost xs"
                    onClick={() => handleCopy("redirect_uri", redirectURI)}
                  >
                    {copiedField === "redirect_uri" ? <Check size={12} /> : <Copy size={12} />}
                    <span>{copiedField === "redirect_uri" ? "已复制" : "复制"}</span>
                  </button>
                </div>
              </div>
            </div>

            <div className="feishu-step-row">
              <span className="feishu-step-num">2</span>
              <div className="feishu-step-body">
                <div className="feishu-step-title">
                  <span>确认已开通用户权限后点击「发起 OAuth 授权」</span>
                </div>
                <div className="feishu-inline-actions" style={{ marginTop: 6 }}>
                  {status?.app_id && (
                    <button
                      type="button"
                      className="btn ghost xs"
                      disabled={startingReg}
                      onClick={() => onStartQR(status.app_id)}
                    >
                      <QrCode size={12} />
                      <span>扫码一键补开用户权限</span>
                    </button>
                  )}
                </div>
              </div>
            </div>
          </div>
        )}

        {/* 全飞书消息搜索权限诊断（聚合在此处，避免分散排查） */}
        {adStatus?.global_search_status && adStatus.global_search_status !== "idle" && (
          <div
            className={`feishu-diag-bar ${
              adStatus.global_search_status === "ready" ? "is-ok" : "is-warn"
            }`}
          >
            <div className="feishu-diag-text">
              <Search size={14} />
              <span>
                <strong>未拉群 /a 全局搜索：</strong>
                {adStatus.global_search_hint}
              </span>
            </div>
            {adStatus.global_search_status === "missing_scope" && status?.app_id && (
              <button
                type="button"
                className="btn ghost xs"
                disabled={startingReg}
                onClick={() => onStartQR(status.app_id)}
              >
                <QrCode size={12} />
                <span>补开 search:message</span>
              </button>
            )}
          </div>
        )}
      </section>
    </div>
  );
}
