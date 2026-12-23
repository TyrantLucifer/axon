import React from "react";
import { Building2, Lock, Sparkles } from "lucide-react";

interface ComplianceBadgeProps {
  tier?: string;
  compact?: boolean;
  title?: string;
}

export function ComplianceBadge({ tier, compact = false, title }: ComplianceBadgeProps) {
  const norm = (tier || "").toLowerCase().trim();
  if (norm === "corp") {
    return (
      <span
        className="ax-badge ax-badge-corp"
        title={title || "企业合规引擎（可处理公司内部数据与飞书上下文）"}
      >
        <Building2 size={11} />
        <span>{compact ? "合规" : "企业合规"}</span>
      </span>
    );
  }
  if (norm === "personal") {
    return (
      <span
        className="ax-badge ax-badge-personal"
        title={title || "个人订阅引擎（仅读取通用记忆，建议用于通用/个人任务）"}
      >
        <Lock size={11} />
        <span>{compact ? "个人" : "个人订阅"}</span>
      </span>
    );
  }
  return (
    <span
      className="ax-badge ax-badge-general"
      title={title || "通用分区"}
    >
      <Sparkles size={11} />
      <span>{compact ? "通用" : "通用"}</span>
    </span>
  );
}
