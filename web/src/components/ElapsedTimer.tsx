import { useEffect, useState } from "react";

export function formatElapsed(startedIso: string | undefined, nowMs: number): string {
  if (!startedIso) return "0s";
  const start = Date.parse(startedIso);
  if (Number.isNaN(start)) return "0s";
  const sec = Math.max(0, Math.floor((nowMs - start) / 1000));
  if (sec < 60) return `${sec}s`;
  if (sec < 3600) {
    const m = Math.floor(sec / 60);
    const s = sec % 60;
    return s === 0 ? `${m}min` : `${m}min ${s}s`;
  }
  const h = Math.floor(sec / 3600);
  const m = Math.floor((sec % 3600) / 60);
  return m === 0 ? `${h}hour` : `${h}hour ${m}min`;
}

export interface ElapsedTimerProps {
  startedAt?: string;
  prefix?: string;
  className?: string;
}

export function ElapsedTimer({ startedAt, prefix = "", className }: ElapsedTimerProps) {
  const [nowMs, setNowMs] = useState(() => Date.now());

  useEffect(() => {
    setNowMs(Date.now());
    const id = window.setInterval(() => {
      if (!document.hidden) {
        setNowMs(Date.now());
      }
    }, 1000);
    return () => window.clearInterval(id);
  }, [startedAt]);

  return (
    <span
      className={className}
      style={{
        whiteSpace: "nowrap",
        flexShrink: 0,
        fontVariantNumeric: "tabular-nums",
      }}
    >
      {prefix}
      {formatElapsed(startedAt, nowMs)}
    </span>
  );
}
