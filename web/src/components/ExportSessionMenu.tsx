import { useEffect, useRef, useState } from "react";
import { Check, Copy, Download, FileDown, Printer } from "lucide-react";

export interface ExportSessionMenuProps {
  turnCount: number;
  disabled?: boolean;
  onExportMarkdown: (includeTools: boolean) => void;
  onExportPDF: (includeTools: boolean) => void;
  onCopyMarkdown: (includeTools: boolean) => Promise<boolean>;
}

export function ExportSessionMenu({
  turnCount,
  disabled,
  onExportMarkdown,
  onExportPDF,
  onCopyMarkdown,
}: ExportSessionMenuProps) {
  const [open, setOpen] = useState(false);
  const [includeTools, setIncludeTools] = useState(false);
  const [copiedAll, setCopiedAll] = useState(false);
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

  const handleCopyAll = async () => {
    const ok = await onCopyMarkdown(includeTools);
    if (ok) {
      setCopiedAll(true);
      window.setTimeout(() => {
        setCopiedAll(false);
        setOpen(false);
      }, 900);
    }
  };

  return (
    <div ref={wrapRef} className={`export-menu-wrap ${open ? "is-open" : ""}`}>
      <button
        type="button"
        className={`btn ghost sm ${open ? "active-toggle" : ""}`}
        disabled={disabled}
        onClick={() => setOpen((v) => !v)}
        aria-haspopup="menu"
        aria-expanded={open}
        title="导出当前对话为 Markdown 或 PDF"
      >
        <Download size={14} />
        <span className="stage-btn-label">导出</span>
      </button>

      {open && (
        <div className="export-popover" role="menu">
          <div className="export-popover-head">
            <span className="export-popover-title">导出当前对话</span>
            <span className="export-popover-badge">{turnCount} 轮</span>
          </div>

          <label className="export-option-toggle">
            <input
              type="checkbox"
              checked={includeTools}
              onChange={(e) => setIncludeTools(e.target.checked)}
            />
            <span>包含工具执行记录</span>
          </label>

          <div className="export-popover-divider" />

          <button
            type="button"
            className="export-menu-item"
            role="menuitem"
            onClick={() => {
              onExportMarkdown(includeTools);
              setOpen(false);
            }}
          >
            <span className="export-item-icon md">
              <FileDown size={15} />
            </span>
            <span className="export-item-body">
              <strong>导出 Markdown (.md)</strong>
              <small>标准 GFM 格式，适合归档与二次编辑</small>
            </span>
          </button>

          <button
            type="button"
            className="export-menu-item"
            role="menuitem"
            onClick={() => {
              setOpen(false);
              onExportPDF(includeTools);
            }}
          >
            <span className="export-item-icon pdf">
              <Printer size={15} />
            </span>
            <span className="export-item-body">
              <strong>导出 PDF (.pdf)</strong>
              <small>保留公式、图表、表格与代码高亮</small>
            </span>
          </button>

          <button
            type="button"
            className="export-menu-item"
            role="menuitem"
            onClick={() => void handleCopyAll()}
          >
            <span className="export-item-icon copy">
              {copiedAll ? <Check size={15} /> : <Copy size={15} />}
            </span>
            <span className="export-item-body">
              <strong>{copiedAll ? "已复制全文 Markdown" : "复制全文 Markdown"}</strong>
              <small>直接粘贴到飞书文档 / Notion</small>
            </span>
          </button>
        </div>
      )}
    </div>
  );
}
