import {
  Check,
  ExternalLink,
  KeyRound,
  QrCode,
  Sparkles,
  Trash2,
  X,
} from "lucide-react";
import type { FeishuRegisterStateView, FeishuStatusView } from "../../types";
import { SelectMenu } from "../SelectMenu";

interface FeishuSetupPanelProps {
  status: FeishuStatusView | null;
  isConfigured: boolean;
  setupTab: "qr" | "manual";
  onChangeSetupTab: (tab: "qr" | "manual") => void;
  brand: string;
  onChangeBrand: (brand: string) => void;
  qrAppName: string;
  onChangeQrAppName: (value: string) => void;
  regState: FeishuRegisterStateView | null;
  qrDataUrl: string;
  startingReg: boolean;
  onStartQR: (existingAppID?: string) => void;
  onCancelQR: () => void;
  appIdInput: string;
  onChangeAppId: (value: string) => void;
  appSecretInput: string;
  onChangeAppSecret: (value: string) => void;
  ownerOpenIdInput: string;
  onChangeOwnerOpenId: (value: string) => void;
  savingConfig: boolean;
  onSaveManualConfig: () => void;
  onClearConfig: () => void;
  openConsoleBase: string;
  onClose?: () => void;
}

export function FeishuSetupPanel({
  status,
  isConfigured,
  setupTab,
  onChangeSetupTab,
  brand,
  onChangeBrand,
  qrAppName,
  onChangeQrAppName,
  regState,
  qrDataUrl,
  startingReg,
  onStartQR,
  onCancelQR,
  appIdInput,
  onChangeAppId,
  appSecretInput,
  onChangeAppSecret,
  ownerOpenIdInput,
  onChangeOwnerOpenId,
  savingConfig,
  onSaveManualConfig,
  onClearConfig,
  openConsoleBase,
  onClose,
}: FeishuSetupPanelProps) {
  const showStartButtons =
    !regState ||
    regState.status === "cancelled" ||
    regState.status === "expired" ||
    regState.status === "failed";

  return (
    <div className="feishu-setup-panel">
      <div className="feishu-setup-top">
        <div className="feishu-setup-tabs" role="tablist" aria-label="机器人配置方式">
          <button
            type="button"
            role="tab"
            aria-selected={setupTab === "qr"}
            className={`feishu-setup-tab ${setupTab === "qr" ? "active" : ""}`}
            onClick={() => onChangeSetupTab("qr")}
          >
            <QrCode size={14} />
            <span>扫码一键创建（推荐）</span>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={setupTab === "manual"}
            className={`feishu-setup-tab ${setupTab === "manual" ? "active" : ""}`}
            onClick={() => onChangeSetupTab("manual")}
          >
            <KeyRound size={14} />
            <span>手动填入 App ID / Secret</span>
          </button>
        </div>
        {isConfigured && onClose && (
          <button type="button" className="btn ghost xs" onClick={onClose} title="收起配置区">
            <X size={13} />
            <span>收起</span>
          </button>
        )}
      </div>

      {setupTab === "qr" ? (
        <div className="feishu-qr-flow">
          <p className="feishu-setup-desc">
            调用飞书官方一键应用注册协议：手机飞书扫码确认即可自动创建企业自建应用、开通收发消息与长连接事件权限并热启动。
          </p>

          <div className="field-grid-2">
            <div className="field">
              <span>飞书版本</span>
              <SelectMenu
                value={brand}
                options={[
                  { value: "feishu", label: "飞书中国版（feishu.cn）" },
                  { value: "lark", label: "Lark 国际版（larksuite.com）" },
                ]}
                onChange={onChangeBrand}
              />
            </div>
            <label className="field">
              <span>机器人默认名称（扫码页可再改）</span>
              <input
                className="input sm"
                value={qrAppName}
                onChange={(e) => onChangeQrAppName(e.target.value)}
                placeholder="{user}的 Axon 助手"
              />
            </label>
          </div>

          {showStartButtons ? (
            <div className="feishu-inline-actions">
              <button
                type="button"
                className="btn primary"
                disabled={startingReg}
                onClick={() => onStartQR()}
              >
                <Sparkles size={14} />
                <span>{startingReg ? "正在向飞书申请二维码..." : "生成扫码创建二维码"}</span>
              </button>
              {isConfigured && status?.app_id && (
                <button
                  type="button"
                  className="btn ghost"
                  disabled={startingReg}
                  onClick={() => onStartQR(status.app_id)}
                >
                  <QrCode size={14} />
                  <span>为当前应用扫码补开权限</span>
                </button>
              )}
              {regState?.error && (
                <span className="feishu-inline-warn">
                  上次状态（{regState.status}）：{regState.error}
                </span>
              )}
            </div>
          ) : (
            <div className="feishu-qr-box">
              <div className="feishu-qr-left">
                {qrDataUrl ? (
                  <img className="feishu-qr-img" src={qrDataUrl} alt="飞书扫码创建应用二维码" />
                ) : (
                  <div className="feishu-qr-placeholder">二维码生成中...</div>
                )}
              </div>
              <div className="feishu-qr-right">
                <div className="feishu-qr-title">
                  {regState?.status === "succeeded"
                    ? "创建成功，已自动绑定并热启动！"
                    : "请使用手机飞书扫描左侧二维码"}
                </div>
                <p className="feishu-qr-sub">
                  扫码后在飞书页面点击「确认创建」，系统会自动完成应用创建、权限开通与长连接绑定（有效期约{" "}
                  {Math.round((regState?.expire_in || 600) / 60)} 分钟）。
                </p>
                <div className="feishu-inline-actions">
                  {regState?.qr_url && (
                    <a
                      className="btn ghost sm"
                      href={regState.qr_url}
                      target="_blank"
                      rel="noreferrer"
                    >
                      <ExternalLink size={13} />
                      <span>直接打开授权链接</span>
                    </a>
                  )}
                  <button type="button" className="btn ghost sm" onClick={onCancelQR}>
                    <X size={13} />
                    <span>取消</span>
                  </button>
                </div>
              </div>
            </div>
          )}
        </div>
      ) : (
        <div className="feishu-manual-flow">
          <div className="field-grid-2">
            <div className="field">
              <span>飞书版本</span>
              <SelectMenu
                value={brand}
                options={[
                  { value: "feishu", label: "飞书中国版（feishu.cn）" },
                  { value: "lark", label: "Lark 国际版（larksuite.com）" },
                ]}
                onChange={onChangeBrand}
              />
            </div>
            <label className="field">
              <span>App ID</span>
              <input
                className="input sm"
                value={appIdInput}
                onChange={(e) => onChangeAppId(e.target.value)}
                placeholder="cli_a1b2c3d4e5f6..."
              />
            </label>
          </div>

          <div className="field-grid-2">
            <label className="field">
              <span>App Secret</span>
              <input
                className="input sm"
                type="password"
                value={appSecretInput}
                onChange={(e) => onChangeAppSecret(e.target.value)}
                placeholder={status?.has_app_secret ? "已安全保存（留空则保持不变）" : "填写应用 App Secret"}
              />
            </label>
            <label className="field">
              <span>Owner OpenID（可选，接收告警与测试消息）</span>
              <input
                className="input sm"
                value={ownerOpenIdInput}
                onChange={(e) => onChangeOwnerOpenId(e.target.value)}
                placeholder="ou_xxx（授权后自动填充）"
              />
            </label>
          </div>

          <div className="feishu-setup-footer">
            <a
              className="btn ghost sm"
              href={`${openConsoleBase}/app`}
              target="_blank"
              rel="noreferrer"
            >
              <ExternalLink size={13} />
              <span>打开飞书开放平台控制台</span>
            </a>
            <div className="feishu-inline-actions">
              {isConfigured && (
                <button
                  type="button"
                  className="btn ghost sm"
                  disabled={savingConfig}
                  onClick={onClearConfig}
                >
                  <Trash2 size={13} />
                  <span>解绑应用</span>
                </button>
              )}
              <button
                type="button"
                className="btn primary sm"
                disabled={savingConfig}
                onClick={onSaveManualConfig}
              >
                <Check size={13} />
                <span>{savingConfig ? "校验并保存中..." : "保存并热启动"}</span>
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
