import { useEffect, useMemo, useRef, useState } from "react";
import { copyText } from "../utils/clipboard";
import {
  ArrowLeft,
  Check,
  Code2,
  Copy,
  Eye,
  FileCode2,
  FileText,
  Folder,
  Loader2,
  Maximize2,
  Minimize2,
  X,
} from "lucide-react";
import type { FilePreviewResponse, FileRefTarget } from "../types";
import { highlightLinesToHtml } from "../lib/highlight";
import { MarkdownBody } from "./MarkdownBody";
import { detectMediaKindFromPath, MediaBlock } from "./MediaBlock";

interface Props {
  sessionId: string;
  target: FileRefTarget;
  onNavigate: (next: FileRefTarget) => void;
  onClose: () => void;
}

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

function parentDirOf(relOrAbs: string): string | null {
  const clean = relOrAbs.replace(/\/+$/, "");
  const idx = clean.lastIndexOf("/");
  if (idx <= 0) return null;
  return clean.slice(0, idx);
}

export function FilePreviewDrawer({ sessionId, target, onNavigate, onClose }: Props) {
  const [data, setData] = useState<FilePreviewResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [wide, setWide] = useState(false);
  const [copiedPath, setCopiedPath] = useState(false);
  const [copiedCode, setCopiedCode] = useState(false);
  const [mdRendered, setMdRendered] = useState(false);
  const [selectedLine, setSelectedLine] = useState<number | null>(null);
  const lineRefs = useRef<Record<number, HTMLTableRowElement | null>>({});

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    setError("");
    setSelectedLine(target.line ?? null);
    lineRefs.current = {};

    const params = new URLSearchParams({ path: target.path });
    if (target.line && target.line > 0) params.set("line", String(target.line));
    if (target.endLine && target.endLine > 0) params.set("end_line", String(target.endLine));

    fetch(`/api/v1/sessions/${encodeURIComponent(sessionId)}/file?${params.toString()}`)
      .then(async (res) => {
        const body = await res.json().catch(() => ({}));
        if (!res.ok) {
          throw new Error(body.error || `读取文件失败 (HTTP ${res.status})`);
        }
        return body as FilePreviewResponse;
      })
      .then((res) => {
        if (cancelled) return;
        setData(res);
        setMdRendered(res.language === "markdown" && !(res.line && res.line > 0));
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        setData(null);
        setError(err instanceof Error ? err.message : "读取文件失败");
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });

    return () => {
      cancelled = true;
    };
  }, [sessionId, target.path, target.line, target.endLine]);

  const highlightStart = selectedLine ?? data?.line ?? target.line ?? 0;
  const highlightEnd =
    selectedLine !== null
      ? selectedLine
      : Math.max(highlightStart, data?.end_line ?? target.endLine ?? highlightStart);

  // Auto-scroll highlighted line into the middle of the preview pane.
  useEffect(() => {
    if (loading || !data || data.is_dir || data.is_binary || mdRendered) return;
    const focusLine = data.line || target.line || 0;
    if (focusLine <= 0) return;
    const timer = window.setTimeout(() => {
      const el = lineRefs.current[focusLine];
      if (el) {
        el.scrollIntoView({ behavior: "smooth", block: "center" });
      }
    }, 40);
    return () => window.clearTimeout(timer);
  }, [loading, data, target.line, mdRendered]);

  const highlightedLines = useMemo(() => {
    if (!data?.content) return [];
    return highlightLinesToHtml(data.content, data.language);
  }, [data?.content, data?.language]);

  const handleCopyPath = () => {
    const p = data?.relative_path || data?.path || target.path;
    const ref = highlightStart > 0 ? `${p}:${highlightStart}` : p;
    void copyText(ref);
    setCopiedPath(true);
    window.setTimeout(() => setCopiedPath(false), 1500);
  };

  const handleCopyCode = () => {
    if (!data?.content) return;
    void copyText(data.content);
    setCopiedCode(true);
    window.setTimeout(() => setCopiedCode(false), 1500);
  };

  const parentPath = data?.is_dir ? parentDirOf(data.relative_path) : null;

  return (
    <aside className={`file-drawer ${wide ? "is-wide" : ""}`} aria-label="文件预览">
      <div className="file-drawer-head">
        <div className="file-drawer-title-col">
          <div className="file-drawer-title-row">
            {data?.is_dir ? (
              <Folder size={15} className="file-drawer-icon dir" />
            ) : (
              <FileCode2 size={15} className="file-drawer-icon" />
            )}
            <strong className="file-drawer-name" title={data?.path || target.path}>
              {data?.name || target.path.split("/").pop() || target.path}
            </strong>
            {data?.language && !data.is_dir && (
              <span className="file-drawer-lang">{data.language}</span>
            )}
            {highlightStart > 0 && !data?.is_dir && (
              <span className="file-drawer-line-badge">
                {highlightEnd > highlightStart ? `L${highlightStart}-L${highlightEnd}` : `L${highlightStart}`}
              </span>
            )}
          </div>
          <div className="file-drawer-path" title={data?.path || target.path}>
            {data?.relative_path || target.path}
            {data && !data.is_dir && (
              <span className="file-drawer-meta-inline">
                {" "}· {data.total_lines} 行 · {formatBytes(data.size)}
              </span>
            )}
          </div>
        </div>

        <div className="file-drawer-actions">
          {data?.language === "markdown" && !data.is_dir && (
            <button
              type="button"
              className="btn ghost xs"
              onClick={() => setMdRendered((v) => !v)}
              title={mdRendered ? "切换为带行号源码视图" : "切换为 Markdown 渲染视图"}
            >
              {mdRendered ? <Code2 size={12} /> : <Eye size={12} />}
              <span>{mdRendered ? "源码" : "渲染"}</span>
            </button>
          )}
          <button
            type="button"
            className="icon-btn"
            onClick={handleCopyPath}
            title="复制文件路径"
          >
            {copiedPath ? <Check size={14} /> : <Copy size={14} />}
          </button>
          {data?.content && !data.is_dir && !data.is_binary && (
            <button
              type="button"
              className="btn ghost xs"
              onClick={handleCopyCode}
              title="复制全部内容"
            >
              {copiedCode ? <Check size={12} /> : <FileText size={12} />}
              <span>{copiedCode ? "已复制" : "复制"}</span>
            </button>
          )}
          <button
            type="button"
            className="icon-btn"
            onClick={() => setWide((v) => !v)}
            title={wide ? "还原预览宽度" : "加宽预览面板"}
          >
            {wide ? <Minimize2 size={14} /> : <Maximize2 size={14} />}
          </button>
          <button type="button" className="icon-btn" onClick={onClose} title="关闭文件预览 (Esc)">
            <X size={15} />
          </button>
        </div>
      </div>

      <div className="file-drawer-body">
        {loading ? (
          <div className="file-drawer-state">
            <Loader2 size={20} className="spin" />
            <span>正在加载文件预览...</span>
          </div>
        ) : error ? (
          <div className="file-drawer-state err">
            <FileCode2 size={22} />
            <strong>无法预览该文件</strong>
            <p>{error}</p>
            <code>{target.path}</code>
          </div>
        ) : data?.is_dir ? (
          <div className="file-dir-list">
            {parentPath && (
              <button
                type="button"
                className="file-dir-row"
                onClick={() => onNavigate({ path: parentPath })}
              >
                <ArrowLeft size={14} className="file-dir-icon" />
                <span className="file-dir-name">..（上级目录）</span>
              </button>
            )}
            {(data.entries ?? []).length === 0 ? (
              <div className="file-drawer-state">目录为空</div>
            ) : (
              (data.entries ?? []).map((entry) => (
                <button
                  key={entry.path}
                  type="button"
                  className="file-dir-row"
                  onClick={() => onNavigate({ path: entry.path })}
                >
                  {entry.is_dir ? (
                    <Folder size={14} className="file-dir-icon dir" />
                  ) : (
                    <FileCode2 size={14} className="file-dir-icon" />
                  )}
                  <span className="file-dir-name">{entry.name}</span>
                  {!entry.is_dir && (
                    <span className="file-dir-size">{formatBytes(entry.size)}</span>
                  )}
                </button>
              ))
            )}
          </div>
        ) : data?.is_binary ? (
          (() => {
            const mediaKind = detectMediaKindFromPath(data.path || target.path);
            if (mediaKind) {
              return (
                <div className="file-media-preview">
                  <MediaBlock
                    sessionId={sessionId}
                    kind={mediaKind}
                    path={data.path || target.path}
                    title={data.name}
                  />
                </div>
              );
            }
            return (
              <div className="file-drawer-state">
                <FileText size={22} />
                <strong>二进制文件，暂不支持文本预览</strong>
                <p>
                  {data.relative_path} · {formatBytes(data.size)}
                </p>
              </div>
            );
          })()
        ) : mdRendered && data?.content ? (
          <div className="file-md-preview">
            <MarkdownBody content={data.content} sessionId={sessionId} onOpenFile={onNavigate} />
          </div>
        ) : (
          <div className="file-code-scroll">
            {data?.truncated && (
              <div className="file-truncated-note">
                文件较大，当前仅预览前 512 KB 内容。
              </div>
            )}
            <table className="file-code-table">
              <tbody>
                {highlightedLines.map((lineHtml, idx) => {
                  const num = idx + 1;
                  const isHl = highlightStart > 0 && num >= highlightStart && num <= highlightEnd;
                  return (
                    <tr
                      key={num}
                      ref={(el) => {
                        lineRefs.current[num] = el;
                      }}
                      className={`file-code-line ${isHl ? "highlighted" : ""}`}
                    >
                      <td
                        className="file-line-num"
                        onClick={() => setSelectedLine(num)}
                        title={`定位到第 ${num} 行`}
                      >
                        {num}
                      </td>
                      <td
                        className="file-line-text hljs"
                        dangerouslySetInnerHTML={{ __html: lineHtml || " " }}
                      />
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </aside>
  );
}
