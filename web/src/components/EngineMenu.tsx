import { useEffect, useRef, useState } from "react";
import { Check, ChevronDown } from "lucide-react";
import type { WorkerInfo } from "../types";

interface Props {
  value: string;
  workers: WorkerInfo[];
  onChange: (workerName: string) => void;
}

const WORKER_META: Record<string, { label: string; desc: string }> = {
  claude: { label: "Claude Code", desc: "Anthropic 官方命令行 Agent" },
  codex: { label: "Codex", desc: "OpenAI 官方命令行 Agent" },
  gemini: { label: "Gemini CLI", desc: "Google 官方命令行 Agent" },
  agy: { label: "Antigravity", desc: "Google Antigravity 命令行 Agent" },
  deepseek: { label: "DeepSeek Harness", desc: "dsh 无头会话引擎" },
  pi: { label: "Pi", desc: "轻量多模型编程引擎 · 稳定低成本" },
};

export function EngineMenu({ value, workers, onChange }: Props) {
  const [open, setOpen] = useState(false);
  const wrapRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (!open) return;
    const onDocClick = (e: MouseEvent) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target as Node)) {
        setOpen(false);
      }
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", onDocClick);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDocClick);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  const currentLabel = WORKER_META[value]?.label || value;

  return (
    <div className="engine-menu" ref={wrapRef}>
      <button
        type="button"
        className={`btn ghost sm engine-trigger ${open ? "open" : ""}`}
        aria-haspopup="listbox"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
        title="切换当前会话引擎（自动携带上下文交接）"
      >
        <span className={`engine-dot w-${value}`} />
        <span>{currentLabel}</span>
        <ChevronDown size={13} className={`engine-caret ${open ? "open" : ""}`} />
      </button>

      {open && (
        <div className="engine-popover" role="listbox" aria-label="选择引擎">
          <div className="engine-popover-head">切换执行引擎（自动交接上下文）</div>
          {workers.map((w) => {
            const meta = WORKER_META[w.name] || { label: w.name, desc: "CLI Worker" };
            const active = w.name === value;
            return (
              <button
                key={w.name}
                type="button"
                role="option"
                aria-selected={active}
                className={`engine-option ${active ? "active" : ""}`}
                onClick={() => {
                  setOpen(false);
                  if (!active) onChange(w.name);
                }}
              >
                <span className={`engine-dot w-${w.name}`} />
                <span className="engine-option-text">
                  <span className="engine-option-label">
                    {meta.label}
                    {w.installed_version && (
                      <span className="engine-option-ver">v{w.installed_version}</span>
                    )}
                    {w.update_available && (
                      <span className="engine-option-upd" title={`可更新至 v${w.latest_version}`}>
                        可更新
                      </span>
                    )}
                  </span>
                  <span className="engine-option-desc">{meta.desc}</span>
                </span>
                {active && <Check size={14} className="engine-option-check" />}
              </button>
            );
          })}
        </div>
      )}
    </div>
  );
}
