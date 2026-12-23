import React from "react";
import { AlertTriangle, ShieldAlert, ArrowRightLeft, X } from "lucide-react";
import type { RoutingEvalResult } from "../types";

interface ZoneGuardBannerProps {
  result: RoutingEvalResult | null;
  onSwitchRecommended?: (engine: string) => void;
  onDismiss?: () => void;
}

export function ZoneGuardBanner({
  result,
  onSwitchRecommended,
  onDismiss,
}: ZoneGuardBannerProps) {
  if (!result || result.guard_action === "allow" || !result.guard_message) {
    return null;
  }
  const isBlock = result.guard_action === "block";

  return (
    <div
      className={`ax-guard-banner ${isBlock ? "is-block" : "is-warn"}`}
      role="status"
    >
      <div className="ax-guard-banner-icon">
        {isBlock ? <ShieldAlert size={16} /> : <AlertTriangle size={16} />}
      </div>
      <div className="ax-guard-banner-body">
        <div className="ax-guard-banner-title">
          {isBlock ? "严格合规拦截" : "合规提醒（可继续使用）"}
        </div>
        <div className="ax-guard-banner-msg">{result.guard_message}</div>
      </div>
      <div className="ax-guard-banner-actions">
        {result.recommended_engine && onSwitchRecommended && (
          <button
            type="button"
            className="ax-btn ax-btn-sm ax-btn-primary"
            onClick={() => onSwitchRecommended(result.recommended_engine!)}
          >
            <ArrowRightLeft size={13} />
            <span>切至 {result.recommended_engine}</span>
          </button>
        )}
        {!isBlock && onDismiss && (
          <button
            type="button"
            className="ax-icon-btn"
            onClick={onDismiss}
            aria-label="关闭提醒"
          >
            <X size={14} />
          </button>
        )}
      </div>
    </div>
  );
}
