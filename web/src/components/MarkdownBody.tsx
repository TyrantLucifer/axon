import React, { useMemo, useState } from "react";
import { copyText } from "../utils/clipboard";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import remarkMath from "remark-math";
import rehypeKatex from "rehype-katex";
import "katex/dist/katex.min.css";
import {
  AlertTriangle,
  Check,
  Copy,
  FileCode2,
  Flame,
  Info,
  Lightbulb,
  Play,
  ShieldAlert,
} from "lucide-react";
import type { FileRefTarget } from "../types";
import { highlightToHtml } from "../lib/highlight";
import {
  normalizeMarkdownContent,
  remarkGfmSafeAutolinks,
  remarkSafeHtml,
} from "../utils/markdown";
import { MermaidBlock } from "./MermaidBlock";
import { buildSessionMediaUrl, detectMediaKindFromPath, MediaBlock } from "./MediaBlock";

const KNOWN_FILE_EXTS = new Set([
  "py",
  "pyi",
  "go",
  "ts",
  "tsx",
  "js",
  "jsx",
  "mjs",
  "cjs",
  "rs",
  "java",
  "kt",
  "c",
  "h",
  "cc",
  "cpp",
  "hpp",
  "json",
  "jsonl",
  "yaml",
  "yml",
  "toml",
  "md",
  "mdx",
  "sh",
  "bash",
  "zsh",
  "sql",
  "css",
  "scss",
  "html",
  "htm",
  "xml",
  "svg",
  "proto",
  "txt",
  "cfg",
  "ini",
  "conf",
  "env",
  "lock",
  "png",
  "jpg",
  "jpeg",
  "webp",
  "gif",
  "avif",
  "bmp",
  "mp4",
  "webm",
  "mov",
  "m4v",
  "mp3",
  "wav",
  "ogg",
  "m4a",
]);

const KNOWN_BARE_FILES = new Set(["Makefile", "Dockerfile", "Jenkinsfile", "Procfile", "go.mod", "go.sum"]);
const RUNNABLE_LANGS = new Set(["bash", "sh", "zsh", "shell", "console"]);

function safeUrlTransform(url: string): string {
  const trimmed = url.trim();
  const lower = trimmed.toLowerCase();
  if (lower.startsWith("javascript:") || lower.startsWith("vbscript:") || lower.startsWith("data:")) {
    return "";
  }
  return trimmed;
}

function splitPathAndLine(raw: string): FileRefTarget {
  let s = raw.trim();
  if (s.startsWith("file://")) {
    try {
      const u = new URL(s);
      s = decodeURIComponent(u.pathname) + (u.hash || "");
    } catch {
      s = s.slice("file://".length);
    }
  }

  let line: number | undefined;
  let endLine: number | undefined;

  const hashMatch = /#L(\d+)(?:-L?(\d+))?$/.exec(s);
  if (hashMatch) {
    line = Number.parseInt(hashMatch[1], 10);
    endLine = hashMatch[2] ? Number.parseInt(hashMatch[2], 10) : line;
    s = s.slice(0, hashMatch.index);
  } else {
    const colonMatch = /:(\d+)(?:(?::\d+)?|-(\d+))$/.exec(s);
    if (colonMatch) {
      line = Number.parseInt(colonMatch[1], 10);
      endLine = colonMatch[2] ? Number.parseInt(colonMatch[2], 10) : line;
      s = s.slice(0, colonMatch.index);
    }
  }

  if (line && endLine && endLine < line) {
    endLine = line;
  }
  return { path: s.trim(), line, endLine };
}

function isWebHref(href: string): boolean {
  const lower = href.trim().toLowerCase();
  return (
    lower.startsWith("http://") ||
    lower.startsWith("https://") ||
    lower.startsWith("mailto:") ||
    lower.startsWith("tel:") ||
    lower.startsWith("//") ||
    lower.startsWith("#")
  );
}

function parseFileHref(href?: string): FileRefTarget | null {
  if (!href) return null;
  const trimmed = href.trim();
  if (!trimmed || isWebHref(trimmed)) return null;
  const parsed = splitPathAndLine(trimmed);
  if (!parsed.path || /\s/.test(parsed.path)) return null;
  return parsed;
}

function parseInlineFileCode(raw: string): FileRefTarget | null {
  const s = raw.trim();
  if (s.length < 3 || s.length > 180) return null;
  if (/[\s"'`()[\]{}<>|*?;$!\\]/.test(s)) return null;
  if (s.startsWith("-") || s.startsWith("http://") || s.startsWith("https://")) return null;

  const parsed = splitPathAndLine(s);
  const p = parsed.path;
  if (!p) return null;

  const base = p.split("/").pop() || p;
  if (KNOWN_BARE_FILES.has(base)) {
    return parsed;
  }

  const dotIdx = base.lastIndexOf(".");
  if (dotIdx > 0 && dotIdx < base.length - 1) {
    const ext = base.slice(dotIdx + 1).toLowerCase();
    if (KNOWN_FILE_EXTS.has(ext)) {
      return parsed;
    }
  }

  if (p.includes("/") && !p.startsWith("@")) {
    const segs = p.replace(/^(\.\/|~\/|\/)/, "").split("/").filter(Boolean);
    if (segs.length >= 2) {
      const validSegs = segs.every((seg) => /^[a-zA-Z0-9._-]+$/.test(seg));
      const looksLikeRatioOrProto = /^(HTTP|HTTPS|TCP|UDP|UTF|P0|P1|P2|I|O|Q|A|GET|POST|PUT|DELETE)$/i.test(segs[0]);
      const hasLower = /[a-z]/.test(p);
      if (validSegs && !looksLikeRatioOrProto && hasLower && segs.every((seg) => seg.length >= 2)) {
        return parsed;
      }
    }
  }

  return null;
}

function CodeBlock({
  className,
  children,
  onRunCommand,
}: {
  className?: string;
  children?: React.ReactNode;
  onRunCommand?: (cmd: string) => void;
}) {
  const [copied, setCopied] = useState(false);
  const match = /language-([\w-]+)/.exec(className || "");
  const lang = match ? match[1] : "";
  const codeText = String(children ?? "").replace(/\n$/, "");

  const lowerLang = lang.toLowerCase();
  const canRun = Boolean(onRunCommand && RUNNABLE_LANGS.has(lowerLang) && codeText.trim());
  const highlightedHtml = useMemo(
    () => (lowerLang === "mermaid" ? "" : highlightToHtml(codeText, lowerLang)),
    [codeText, lowerLang]
  );

  if (lowerLang === "mermaid") {
    return <MermaidBlock code={codeText} />;
  }

  const handleCopy = () => {
    void copyText(codeText);
    setCopied(true);
    setTimeout(() => setCopied(false), 1600);
  };

  return (
    <div className="md-code-block">
      <div className="md-code-header">
        <span>{lang || "代码"}</span>
        <div className="md-code-actions">
          {canRun && onRunCommand && (
            <button
              type="button"
              className="md-copy-btn md-run-btn"
              title="在会话系统终端中执行此命令"
              onClick={() => onRunCommand(codeText)}
            >
              <Play size={12} />
              <span>终端运行</span>
            </button>
          )}
          <button type="button" className="md-copy-btn" onClick={handleCopy}>
            {copied ? <Check size={13} /> : <Copy size={13} />}
            <span>{copied ? "已复制" : "复制"}</span>
          </button>
        </div>
      </div>
      <pre>
        <code className="hljs" dangerouslySetInnerHTML={{ __html: highlightedHtml }} />
      </pre>
    </div>
  );
}

const ALERT_META: Record<string, { kind: string; label: string; icon: React.ReactNode }> = {
  NOTE: { kind: "note", label: "说明", icon: <Info size={14} /> },
  TIP: { kind: "tip", label: "建议", icon: <Lightbulb size={14} /> },
  IMPORTANT: { kind: "important", label: "重要", icon: <Flame size={14} /> },
  WARNING: { kind: "warning", label: "注意", icon: <AlertTriangle size={14} /> },
  CAUTION: { kind: "caution", label: "警告", icon: <ShieldAlert size={14} /> },
};

function AlertBlockquote({ children }: { children?: React.ReactNode }) {
  const arr = React.Children.toArray(children).filter(
    (c) => !(typeof c === "string" && c.trim() === "")
  );
  if (arr.length > 0 && React.isValidElement<{ children?: React.ReactNode }>(arr[0])) {
    const firstKids = React.Children.toArray(arr[0].props.children);
    if (firstKids.length > 0 && typeof firstKids[0] === "string") {
      const m = /^\s*\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*\n?/.exec(firstKids[0]);
      if (m) {
        const meta = ALERT_META[m[1]];
        const restFirstText = firstKids[0].slice(m[0].length);
        const rebuiltFirstKids = [
          ...(restFirstText ? [restFirstText] : []),
          ...firstKids.slice(1),
        ];
        const rebuiltFirstEl =
          rebuiltFirstKids.length > 0
            ? React.cloneElement(arr[0], {}, ...rebuiltFirstKids)
            : null;
        return (
          <div className={`md-alert md-alert-${meta.kind}`}>
            <div className="md-alert-title">
              {meta.icon}
              <span>{meta.label}</span>
            </div>
            <div className="md-alert-body">
              {rebuiltFirstEl}
              {arr.slice(1)}
            </div>
          </div>
        );
      }
    }
  }
  return <blockquote>{children}</blockquote>;
}

const REMARK_PLUGINS = [remarkGfm, remarkGfmSafeAutolinks, remarkMath, remarkSafeHtml];
const REHYPE_PLUGINS = [rehypeKatex];

export const MarkdownBody = React.memo(function MarkdownBody({
  content,
  sessionId,
  onOpenFile,
  onRunCommand,
}: {
  content: string;
  sessionId?: string;
  onOpenFile?: (ref: FileRefTarget) => void;
  onRunCommand?: (cmd: string) => void;
}) {
  const normalized = useMemo(() => normalizeMarkdownContent(content), [content]);

  const components = useMemo(
    () => ({
      pre({ children }: { children?: React.ReactNode }) {
        return <>{children}</>;
      },
      img({ src, alt }: { src?: string; alt?: string }) {
        const rawSrc = (src || "").trim();
        if (!rawSrc) return null;
        const kind = detectMediaKindFromPath(rawSrc) || "image";
        if (sessionId) {
          return <MediaBlock sessionId={sessionId} kind={kind} path={rawSrc} title={alt || undefined} />;
        }
        return <img src={rawSrc} alt={alt || ""} className="media-img" loading="lazy" />;
      },
      table({ children }: { children?: React.ReactNode }) {
        return (
          <div className="md-table-wrap">
            <table>{children}</table>
          </div>
        );
      },
      blockquote({ children }: { children?: React.ReactNode }) {
        return <AlertBlockquote>{children}</AlertBlockquote>;
      },
      code({ className, children, ...rest }: { className?: string; children?: React.ReactNode }) {
        const text = String(children ?? "");
        const isBlock = Boolean(className) || text.includes("\n");
        if (!isBlock) {
          const fileRef = onOpenFile ? parseInlineFileCode(text) : null;
          if (fileRef && onOpenFile) {
            return (
              <button
                type="button"
                className="md-file-code"
                title={`点击预览文件：${fileRef.path}${fileRef.line ? ` (第 ${fileRef.line} 行)` : ""}`}
                onClick={() => onOpenFile(fileRef)}
              >
                <FileCode2 size={11} className="md-file-icon" />
                <span>{text}</span>
              </button>
            );
          }
          return (
            <code className="md-inline-code" {...rest}>
              {children}
            </code>
          );
        }
        return <CodeBlock className={className} onRunCommand={onRunCommand}>{children}</CodeBlock>;
      },
      a({ href, children }: { href?: string; children?: React.ReactNode }) {
        const rawHref = (href || "").trim();
        const mediaKind = rawHref ? detectMediaKindFromPath(rawHref) : null;
        if (sessionId && (mediaKind === "video" || mediaKind === "audio")) {
          const label = typeof children === "string" ? children : undefined;
          return <MediaBlock sessionId={sessionId} kind={mediaKind} path={rawHref} title={label} />;
        }
        const fileRef = onOpenFile ? parseFileHref(href) : null;
        if (fileRef && onOpenFile) {
          const labelText = typeof children === "string" ? children : "";
          const showLineBadge =
            Boolean(fileRef.line) &&
            (!labelText || (!labelText.includes(`:${fileRef.line}`) && !labelText.includes(`#L${fileRef.line}`)));
          return (
            <button
              type="button"
              className="md-file-link"
              title={`点击预览：${fileRef.path}${fileRef.line ? `:${fileRef.line}` : ""}`}
              onClick={() => onOpenFile(fileRef)}
            >
              <FileCode2 size={12} className="md-file-icon" />
              <span>{children}</span>
              {showLineBadge && (
                <span className="md-file-line">
                  :{fileRef.line}
                  {fileRef.endLine && fileRef.endLine > (fileRef.line || 0) ? `-${fileRef.endLine}` : ""}
                </span>
              )}
            </button>
          );
        }
        if (sessionId && mediaKind === "image") {
          const resolvedHref = buildSessionMediaUrl(sessionId, rawHref, false);
          return (
            <a href={resolvedHref} target="_blank" rel="noreferrer">
              {children}
            </a>
          );
        }
        return (
          <a href={href} target="_blank" rel="noreferrer">
            {children}
          </a>
        );
      },
    }),
    [sessionId, onOpenFile, onRunCommand]
  );

  return (
    <div className="md-prose">
      <ReactMarkdown
        remarkPlugins={REMARK_PLUGINS}
        rehypePlugins={REHYPE_PLUGINS}
        urlTransform={safeUrlTransform}
        components={components}
      >
        {normalized}
      </ReactMarkdown>
    </div>
  );
});
