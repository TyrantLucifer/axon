import { useState } from "react";
import {
  CheckCircle2,
  CheckSquare,
  Loader2,
  MessageSquareQuote,
  X,
  Zap,
} from "lucide-react";
import { MarkdownBody } from "./MarkdownBody";
import type { DecisionCard } from "../types";

interface Props {
  card: DecisionCard;
  onPick: (card: DecisionCard, optionLabel: string) => Promise<void>;
  onQuote: (card: DecisionCard) => void;
  onDismiss: (card: DecisionCard) => Promise<void>;
}

export function DecisionCardView({ card, onPick, onQuote, onDismiss }: Props) {
  const [busyKey, setBusyKey] = useState("");

  const isPending = card.state === "pending";
  const isReceded = card.state === "receded";
  const isPicked = card.state === "picked";
  const isCustom = card.state === "custom";
  const isDismissed = card.state === "dismissed";
  const isClickable = isPending || isReceded;
  const isCheck = card.kind === "check";

  const options = card.options && card.options.length > 0
    ? card.options
    : isCheck
    ? [
        { key: "confirm", label: "确认继续", style: "primary" },
        { key: "hold", label: "暂缓", style: "default" },
      ]
    : [];

  const handleClickOption = async (key: string, label: string) => {
    if (!isClickable || busyKey) return;
    setBusyKey(key);
    try {
      await onPick(card, label);
    } finally {
      setBusyKey("");
    }
  };

  const handleDismiss = async () => {
    if (!isClickable || busyKey) return;
    setBusyKey("__dismiss__");
    try {
      await onDismiss(card);
    } finally {
      setBusyKey("");
    }
  };

  return (
    <div
      id={`decision-${card.id}`}
      className={`decision-card is-${card.state} ${isCheck ? "is-check" : "is-opt"}`}
    >
      <div className="decision-card-head">
        <div className="decision-head-left">
          <span className={`decision-kind-pill ${isCheck ? "check" : "opt"}`}>
            {isCheck ? <CheckSquare size={11} /> : <Zap size={11} />}
            <span>{isCheck ? "必确清单" : "待决事项"}</span>
          </span>
          {card.title && <strong className="decision-title">{card.title}</strong>}
        </div>
        <div className="decision-head-right">
          {isReceded && (
            <span
              className="decision-state-pill receded"
              title="你刚在 5 分钟内直接发送了新指令，此决策卡已自动收敛出待决提醒，但选项仍可随时点击"
            >
              已自动收敛 · 仍可点击
            </span>
          )}
          {isPicked && (
            <span className="decision-state-pill picked">
              <CheckCircle2 size={11} />
              已确认
            </span>
          )}
          {isCustom && (
            <span className="decision-state-pill picked">
              <CheckCircle2 size={11} />
              已引用回复
            </span>
          )}
          {isDismissed && <span className="decision-state-pill dismissed">已忽略</span>}
        </div>
      </div>

      <div className="decision-summary">
        <MarkdownBody content={card.summary} />
      </div>

      {/* Row 1: Primary --opt / --check capsule buttons (clickable in BOTH pending & receded states!) */}
      {isClickable && options.length > 0 && (
        <div className="decision-opts-row">
          {options.map((opt) => (
            <button
              key={opt.key || opt.label}
              type="button"
              className={`decision-opt-pill ${opt.style === "primary" ? "primary" : opt.style === "danger" ? "danger" : ""}`}
              disabled={Boolean(busyKey)}
              onClick={() => void handleClickOption(opt.key || opt.label, opt.label)}
              title={opt.description || `确认选择：${opt.label}`}
            >
              {busyKey === (opt.key || opt.label) && <Loader2 size={11} className="spin" />}
              <span>{opt.label}</span>
            </button>
          ))}
        </div>
      )}

      {/* Row 2: Auxiliary actions (Quote Reply + Dismiss) — strictly separated from Row 1 */}
      {isClickable && (
        <div className="decision-aux-row">
          <button
            type="button"
            className="decision-aux-btn"
            onClick={() => onQuote(card)}
            title="引用此卡片并在输入框补充自定义指令（发送后精确关闭此卡）"
          >
            <MessageSquareQuote size={12} />
            <span>引用补充回复</span>
          </button>
          <button
            type="button"
            className="decision-aux-btn muted"
            disabled={Boolean(busyKey)}
            onClick={() => void handleDismiss()}
            title="忽略此待决决策卡"
          >
            <X size={12} />
            <span>忽略</span>
          </button>
        </div>
      )}

      {/* Resolved footer */}
      {(isPicked || isCustom) && (
        <div className="decision-resolved-foot">
          <CheckCircle2 size={13} />
          <span>
            {card.picked_option ? `已选择「${card.picked_option}」` : "已自定义回复"}
            {card.picked_note ? ` · ${card.picked_note}` : ""}
          </span>
        </div>
      )}
    </div>
  );
}
