import React from "react";
import { Cloud, Laptop } from "lucide-react";

interface DeviceBadgeProps {
  nodeId?: string;
  label?: string;
  compact?: boolean;
}

export function DeviceBadge({ nodeId, label, compact = false }: DeviceBadgeProps) {
  const isLocal = !nodeId || nodeId === "local" || nodeId === "cloud";
  const text = label || (isLocal ? "云端" : nodeId);
  return (
    <span
      className={`ax-device-badge ${isLocal ? "is-cloud" : "is-node"}`}
      title={isLocal ? "运行在云端开发机主控" : `运行在远端节点：${text}`}
    >
      {isLocal ? <Cloud size={11} /> : <Laptop size={11} />}
      {!compact && <span className="ax-device-badge-text">{text}</span>}
    </span>
  );
}
