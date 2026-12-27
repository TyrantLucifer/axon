import type { AskQuestionItem, ChatAttachment, DecisionCard, Session, SubagentRun } from "../types";
import type { ToolCallItem } from "../components/ToolCallGroup";
import {
  SUBAGENT_STATUS_LABELS,
  formatSubagentDuration,
  getSubagentDisplayTitle,
  mergeSubagentRunLists,
} from "./subagent";

export type TimelineBlock =
  | {
      key: string;
      kind: "user";
      surface: string;
      seq: number;
      text: string;
      attachments?: ChatAttachment[];
      timestamp?: string;
      edited?: boolean;
    }
  | {
      key: string;
      kind: "agent";
      worker: string;
      seq: number;
      seqs: number[];
      markdown: string;
      timestamp?: string;
      edited?: boolean;
    }
  | { key: string; kind: "tools"; items: ToolCallItem[] }
  | {
      key: string;
      kind: "media";
      worker: string;
      seq: number;
      mediaKind: "image" | "video" | "audio";
      path: string;
      title?: string;
      prompt?: string;
    }
  | { key: string; kind: "switch"; from: string; to: string; seq: number }
  | {
      key: string;
      kind: "notice";
      text: string;
      seq: number;
      childSessionId?: string;
      delegationId?: string;
      presetName?: string;
      presetAvatar?: string;
      delegationStatus?: string;
    }
  | { key: string; kind: "decision"; card: DecisionCard; seq: number }
  | {
      key: string;
      kind: "question";
      callId?: string;
      tool: string;
      worker: string;
      seq: number;
      questions: AskQuestionItem[];
      answered: boolean;
      answerText?: string;
    }
  | { key: string; kind: "subagent"; run: SubagentRun; seq: number };

export interface ExportSessionOptions {
  session: Session;
  projectName?: string;
  timeline: TimelineBlock[];
  includeTools: boolean;
  workerNames: Record<string, string>;
}

function pad2(n: number): string {
  return String(n).padStart(2, "0");
}

function formatDateTime(iso?: string): string {
  const d = iso ? new Date(iso) : new Date();
  if (Number.isNaN(d.getTime())) return iso || "";
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

function formatDateTag(d = new Date()): string {
  return `${d.getFullYear()}${pad2(d.getMonth() + 1)}${pad2(d.getDate())}`;
}

export function sanitizeExportFilename(title: string, fallbackId: string): string {
  const clean = (title || "")
    .trim()
    .replace(/[\\/:*?"<>|\r\n]+/g, "-")
    .replace(/\s+/g, " ")
    .replace(/^-+|-+$/g, "");
  const base = Array.from(clean || fallbackId || "axon-conversation").slice(0, 60).join("").trim();
  return `${base || "axon-conversation"}-${formatDateTag()}`;
}

function escapeHtml(raw: string): string {
  return raw
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;");
}

function summarizeToolItem(item: ToolCallItem): string {
  const title = item.title || item.tool || "工具调用";
  const detail = item.summary || item.command || item.path || "";
  const status =
    item.status === "error" || (typeof item.exit_code === "number" && item.exit_code !== 0)
      ? "失败"
      : item.kind === "result" || item.status === "completed"
      ? "完成"
      : "执行";
  return detail ? `- **[${status}]** ${title}：\`${detail.replace(/`/g, "'").slice(0, 160)}\`` : `- **[${status}]** ${title}`;
}

/**
 * Generates a clean, well-structured GFM Markdown document for the current conversation.
 */
export function buildSessionMarkdown(opts: ExportSessionOptions): string {
  const { session, projectName, timeline, includeTools, workerNames } = opts;
  const title = session.title?.trim() || session.id;
  const workerLabel = workerNames[session.active_worker.adapter_name] || session.active_worker.adapter_name || "Agent";
  const modelLabel = session.active_worker.model ? ` · ${session.active_worker.model}` : "";

  const lines: string[] = [];
  lines.push(`# ${title}`);
  lines.push("");
  lines.push(`> - **会话 ID**：\`${session.id}\``);
  if (projectName) {
    lines.push(`> - **所属项目**：${projectName}`);
  }
  lines.push(`> - **当前引擎**：${workerLabel}${modelLabel}`);
  lines.push(`> - **导出时间**：${formatDateTime()}`);
  lines.push("");
  lines.push("---");
  lines.push("");

  let turnIndex = 0;

  for (const block of timeline) {
    if (block.kind === "user") {
      turnIndex += 1;
      const ts = block.timestamp ? `  \`${formatDateTime(block.timestamp)}\`` : "";
      lines.push(`## ${turnIndex}. 用户（${block.surface}）${ts}`);
      lines.push("");
      if (block.attachments && block.attachments.length > 0) {
        lines.push("**附件：**");
        for (const att of block.attachments) {
          lines.push(`- ${att.name || att.path} (\`${att.path}\`)`);
        }
        lines.push("");
      }
      if (block.text.trim()) {
        lines.push(block.text.trim());
        lines.push("");
      }
      continue;
    }

    if (block.kind === "agent") {
      const wName = workerNames[block.worker] || block.worker || "Agent";
      lines.push(`### ${wName}`);
      lines.push("");
      lines.push(block.markdown.trim());
      lines.push("");
      continue;
    }

    if (block.kind === "tools" && includeTools && block.items.length > 0) {
      // Deduplicate by call_id preferring result rows so export stays concise.
      const seen = new Map<string, ToolCallItem>();
      const ordered: ToolCallItem[] = [];
      for (const it of block.items) {
        if (it.call_id) {
          const prev = seen.get(it.call_id);
          if (!prev) {
            seen.set(it.call_id, it);
            ordered.push(it);
          } else {
            const merged: ToolCallItem = {
              ...prev,
              ...it,
              title: prev.title || it.title,
              command: prev.command || it.command,
              path: prev.path || it.path,
              summary: prev.summary || it.summary,
              subagents: mergeSubagentRunLists(prev.subagents, it.subagents),
            };
            seen.set(it.call_id, merged);
            const idx = ordered.findIndex((x) => x.call_id === it.call_id);
            if (idx >= 0) ordered[idx] = merged;
          }
        } else {
          ordered.push(it);
        }
      }
      lines.push(`<details>`);
      lines.push(`<summary>🔧 工具执行记录（${ordered.length} 步）</summary>`);
      lines.push("");
      for (const item of ordered) {
        lines.push(summarizeToolItem(item));
        if (item.subagents && item.subagents.length > 0) {
          for (const sub of item.subagents) {
            const eng = workerNames[sub.engine] || sub.engine || "Agent";
            const st = SUBAGENT_STATUS_LABELS[sub.status] || sub.status;
            const dur = formatSubagentDuration(sub.duration_ms);
            lines.push(
              `  - 🤖 子 Agent（${eng}${sub.model ? ` · ${sub.model}` : ""}）**[${st}]**${dur ? ` · ${dur}` : ""}：${getSubagentDisplayTitle(sub)}`
            );
            if (sub.summary) {
              lines.push(`    - 结论：${sub.summary.replace(/\n+/g, " ").slice(0, 260)}`);
            } else if (sub.error) {
              lines.push(`    - 错误：${sub.error.replace(/\n+/g, " ").slice(0, 200)}`);
            }
          }
        }
      }
      lines.push("");
      lines.push(`</details>`);
      lines.push("");
      continue;
    }

    if (block.kind === "media") {
      const label = block.title || block.path;
      if (block.mediaKind === "image") {
        lines.push(`![${label}](${block.path})`);
      } else {
        lines.push(`> 📎 媒体文件（${block.mediaKind}）：\`${block.path}\``);
      }
      lines.push("");
      continue;
    }

    if (block.kind === "decision") {
      const c = block.card;
      lines.push(`> **${c.kind === "check" ? "☑️ 必确清单" : "⚡ 决策卡"}** ${c.title || ""}`);
      lines.push(`> ${c.summary.replace(/\n/g, "\n> ")}`);
      if (c.picked_option) {
        lines.push(`> 已选择：${c.picked_option}${c.picked_note ? `（${c.picked_note}）` : ""}`);
      } else if (c.picked_note) {
        lines.push(`> 补充回复：${c.picked_note}`);
      }
      lines.push("");
      continue;
    }

    if (block.kind === "question") {
      lines.push(`> **❓ 待确认问题**（共 ${block.questions.length} 题${block.answered ? " · 已作答" : ""}）`);
      for (let qi = 0; qi < block.questions.length; qi++) {
        const q = block.questions[qi];
        const prefix = block.questions.length > 1 ? `${qi + 1}. ` : "";
        const modeTag = q.multiSelect ? "（多选）" : "";
        lines.push(`> **${prefix}${q.question}**${modeTag}`);
        for (let oi = 0; oi < q.options.length; oi++) {
          const opt = q.options[oi];
          const rec = opt.recommended ? "（推荐）" : "";
          const desc = opt.description ? ` — ${opt.description}` : "";
          lines.push(`> - [${oi + 1}] ${opt.label}${rec}${desc}`);
        }
      }
      if (block.answered && block.answerText) {
        lines.push(`> 已回答：${block.answerText.replace(/\n/g, " / ")}`);
      }
      lines.push("");
      continue;
    }

    if (block.kind === "subagent") {
      const r = block.run;
      const engineLabel = workerNames[r.engine] || r.engine || "Agent";
      const statusLabel = SUBAGENT_STATUS_LABELS[r.status] || r.status;
      const dur = formatSubagentDuration(r.duration_ms);
      const heading = getSubagentDisplayTitle(r);
      const metaParts = [
        `${engineLabel}${r.model ? ` · ${r.model}` : ""}`,
        statusLabel,
        r.step_count ? `${r.step_count} 步` : "",
        dur,
      ].filter(Boolean);
      lines.push(`> 🤖 **子 Agent**（${metaParts.join(" · ")}）`);
      if (heading) {
        lines.push(`> **任务**：${heading}`);
      }
      if (r.summary) {
        lines.push(`> **结论**：${r.summary.replace(/\n/g, "\n> ")}`);
      } else if (r.error) {
        lines.push(`> **错误**：${r.error.replace(/\n/g, "\n> ")}`);
      } else if (r.latest_step) {
        lines.push(`> **最新进展**：${r.latest_step}`);
      }
      lines.push("");
      continue;
    }

    if (block.kind === "switch") {
      const fromName = workerNames[block.from] || block.from;
      const toName = workerNames[block.to] || block.to;
      lines.push(`> 🔀 切换引擎：${fromName} → ${toName}`);
      lines.push("");
    }
  }

  return lines.join("\n").replace(/\n{3,}/g, "\n\n").trim() + "\n";
}

export function downloadSessionMarkdown(opts: ExportSessionOptions): string {
  const md = buildSessionMarkdown(opts);
  const filename = `${sanitizeExportFilename(opts.session.title, opts.session.id)}.md`;
  const blob = new Blob([md], { type: "text/markdown;charset=utf-8" });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  window.setTimeout(() => URL.revokeObjectURL(url), 1500);
  return filename;
}

const PRINT_STYLES = `
  @page {
    size: A4;
    margin: 14mm 13mm;
  }
  *, *::before, *::after {
    box-sizing: border-box;
  }
  html, body {
    margin: 0 !important;
    padding: 0 !important;
    width: auto !important;
    height: auto !important;
    min-height: 0 !important;
    max-height: none !important;
    overflow: visible !important;
    position: static !important;
    display: block !important;
    background: #ffffff !important;
    color: #18181b !important;
    font-family: "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
    font-size: 13px;
    line-height: 1.66;
    -webkit-print-color-adjust: exact !important;
    print-color-adjust: exact !important;
  }
  .pdf-root {
    display: block !important;
    width: 100% !important;
    height: auto !important;
    overflow: visible !important;
    margin: 0 auto;
    color: #18181b;
  }
  .pdf-header {
    display: block !important;
    padding-bottom: 12px;
    margin-bottom: 16px;
    border-bottom: 1.5px solid #e4e4e7;
    break-after: avoid;
    page-break-after: avoid;
  }
  .pdf-title {
    margin: 0 0 8px 0;
    font-size: 20px;
    font-weight: 700;
    line-height: 1.32;
    color: #09090b;
  }
  .pdf-meta {
    display: flex;
    flex-wrap: wrap;
    gap: 6px 14px;
    font-size: 11.5px;
    color: #52525b;
  }
  .pdf-meta code {
    font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
    background: #f4f4f5;
    padding: 1px 5px;
    border-radius: 4px;
    color: #27272a;
    font-size: 11px;
  }
  /* Critical for Chromium multi-page pagination: block layout instead of flex-column! */
  .messages-inner {
    display: block !important;
    width: 100% !important;
    max-width: 100% !important;
    height: auto !important;
    max-height: none !important;
    overflow: visible !important;
    padding: 0 !important;
    margin: 0 !important;
  }
  .bubble-row {
    display: block !important;
    width: 100% !important;
    height: auto !important;
    overflow: visible !important;
    margin: 0 0 14px 0 !important;
  }
  .user-bubble {
    display: block !important;
    max-width: 100% !important;
    width: 100% !important;
    height: auto !important;
    overflow: visible !important;
    background: #f4f4f6 !important;
    border: 1px solid #e4e4e7 !important;
    border-radius: 10px !important;
    padding: 10px 14px !important;
    color: #18181b !important;
    box-shadow: none !important;
  }
  .bubble-meta {
    display: block !important;
    font-size: 11px !important;
    color: #71717a !important;
    margin-bottom: 4px !important;
    font-weight: 600 !important;
  }
  .user-text {
    white-space: pre-wrap;
    word-break: break-word;
    color: #18181b !important;
  }
  .agent-card {
    display: block !important;
    width: 100% !important;
    height: auto !important;
    overflow: visible !important;
    background: transparent !important;
    border: none !important;
    border-radius: 0 !important;
    box-shadow: none !important;
    padding: 2px 2px 12px 2px !important;
    border-bottom: 1px solid #ececef !important;
    color: #18181b !important;
  }
  .agent-header {
    display: block !important;
    margin-bottom: 8px !important;
    break-after: avoid;
    page-break-after: avoid;
  }
  .worker-chip {
    display: inline-block;
    font-size: 11px !important;
    font-weight: 600 !important;
    padding: 2px 8px !important;
    border-radius: 999px !important;
    background: #f4f4f5 !important;
    color: #3f3f46 !important;
    border: 1px solid #e4e4e7 !important;
  }
  .md-prose, .md-body {
    display: block !important;
    overflow: visible !important;
    color: #18181b !important;
    font-size: 13px !important;
    line-height: 1.66 !important;
  }
  .md-prose h1, .md-prose h2, .md-prose h3, .md-prose h4,
  .md-body h1, .md-body h2, .md-body h3, .md-body h4 {
    color: #09090b !important;
    break-after: avoid;
    page-break-after: avoid;
  }
  .md-prose p, .md-prose li, .md-body p, .md-body li {
    orphans: 3;
    widows: 3;
  }
  .md-prose a, .md-body a {
    color: #2563eb !important;
    text-decoration: underline;
  }
  .md-prose code, .md-body code, .md-inline-code {
    background: #f4f4f5 !important;
    color: #18181b !important;
    border: 1px solid #e4e4e7 !important;
  }
  .md-code-block {
    display: block !important;
    background: #f8f9fb !important;
    border: 1px solid #e4e4e7 !important;
    border-radius: 8px !important;
    color: #18181b !important;
    overflow: visible !important;
    max-height: none !important;
    break-inside: auto !important;
    page-break-inside: auto !important;
  }
  .md-code-header {
    display: flex !important;
    background: #f1f2f5 !important;
    border-bottom: 1px solid #e4e4e7 !important;
    color: #52525b !important;
    padding: 4px 10px !important;
    break-after: avoid;
    page-break-after: avoid;
  }
  .md-prose pre, .md-body pre, .md-code-block pre {
    display: block !important;
    background: #f8f9fb !important;
    color: #18181b !important;
    overflow: visible !important;
    max-height: none !important;
    white-space: pre-wrap !important;
    word-break: break-word !important;
    break-inside: auto !important;
    page-break-inside: auto !important;
  }
  .md-prose pre code, .md-body pre code {
    background: transparent !important;
    border: none !important;
    white-space: pre-wrap !important;
    word-break: break-word !important;
    font-size: 11.5px !important;
  }
  .md-table-wrap {
    display: block !important;
    overflow: visible !important;
    max-height: none !important;
    break-inside: auto !important;
    page-break-inside: auto !important;
  }
  .md-prose table, .md-body table {
    width: 100% !important;
    border-collapse: collapse !important;
    font-size: 12px !important;
    margin: 8px 0 !important;
    table-layout: auto !important;
  }
  .md-prose thead, .md-body thead {
    display: table-header-group;
  }
  .md-prose tr, .md-body tr {
    break-inside: avoid;
    page-break-inside: avoid;
  }
  .md-prose th, .md-prose td, .md-body th, .md-body td {
    border: 1px solid #d4d4d8 !important;
    padding: 5px 8px !important;
    color: #18181b !important;
    background: #ffffff !important;
    word-break: break-word !important;
  }
  .md-prose th, .md-body th {
    background: #f4f4f5 !important;
    font-weight: 600 !important;
  }
  .md-prose blockquote, .md-body blockquote {
    border-left: 3px solid #a1a1aa !important;
    background: #fafafa !important;
    color: #3f3f46 !important;
    margin: 8px 0 !important;
    padding: 6px 12px !important;
  }
  .mermaid-card, .media-card, figure {
    max-width: 100% !important;
    overflow: visible !important;
    break-inside: avoid;
    page-break-inside: avoid;
  }
  img, svg {
    max-width: 100% !important;
    height: auto !important;
  }
  .user-att-img {
    max-height: 220px !important;
    border-radius: 6px !important;
  }
  .switch-divider {
    text-align: center;
    font-size: 11.5px;
    color: #71717a;
    margin: 8px 0;
  }
  .tool-accordion, .tool-group, .subagent-card {
    display: block !important;
    border: 1px solid #e4e4e7 !important;
    background: #fafafa !important;
    border-radius: 8px !important;
    padding: 6px 10px !important;
    font-size: 12px !important;
    color: #3f3f46 !important;
    overflow: visible !important;
    max-height: none !important;
  }
  .subagent-card-actions {
    display: none !important;
  }
  .tool-pre, .tool-pre.output-pre {
    max-height: none !important;
    overflow: visible !important;
    white-space: pre-wrap !important;
    word-break: break-word !important;
  }
  .msg-action-bar,
  .msg-inline-editor,
  .md-code-actions,
  .md-copy-btn,
  .tool-copy-btn,
  .code-copy-btn,
  .code-run-btn,
  .mermaid-toolbar,
  .media-actions,
  .live-status-card,
  .chat-welcome,
  .notice-line,
  .history-load-banner {
    display: none !important;
  }
  .bubble-row {
    content-visibility: visible !important;
    contain-intrinsic-size: none !important;
  }
  @media print {
    html, body, .pdf-root, .messages-inner, .bubble-row, .agent-card, .user-bubble {
      height: auto !important;
      min-height: 0 !important;
      max-height: none !important;
      overflow: visible !important;
      display: block !important;
      position: static !important;
      content-visibility: visible !important;
      contain-intrinsic-size: none !important;
    }
  }
`;

export interface ExportPDFOptions {
  session: Session;
  projectName?: string;
  workerNames: Record<string, string>;
  sourceElement: HTMLElement | null;
  includeTools: boolean;
}

/**
 * Renders a crisp, light-mode editorial PDF via a dedicated hidden print iframe
 * preserving rendered KaTeX math, Mermaid SVGs, tables, syntax highlighting, and CJK fonts.
 */
export async function exportSessionPDF(opts: ExportPDFOptions): Promise<boolean> {
  const { session, projectName, workerNames, sourceElement, includeTools } = opts;
  if (!sourceElement) return false;

  const clone = sourceElement.cloneNode(true) as HTMLElement;

  // Strip interactive controls, live spinners, and optionally tool groups.
  const removeSelectors = [
    ".msg-action-bar",
    ".msg-inline-editor",
    ".md-code-actions",
    ".md-copy-btn",
    ".tool-copy-btn",
    ".mermaid-toolbar",
    ".media-actions",
    ".live-status-card",
    ".chat-welcome",
    ".notice-line",
    ".history-load-banner",
    ".subagent-card-actions",
    ".askq-footer",
    ".askq-other-row",
  ];
  if (!includeTools) {
    removeSelectors.push(".bubble-row.tools");
  }
  clone.querySelectorAll(removeSelectors.join(",")).forEach((el) => el.remove());

  // Make image URLs absolute so the print iframe resolves them cleanly.
  clone.querySelectorAll("img").forEach((img) => {
    const src = img.getAttribute("src");
    if (src && !src.startsWith("data:") && !src.startsWith("blob:") && !/^https?:\/\//i.test(src)) {
      try {
        img.setAttribute("src", new URL(src, window.location.origin).href);
      } catch {
        // keep original src
      }
    }
    img.removeAttribute("loading");
  });

  // Collect stylesheets (KaTeX, hljs, app CSS) from current document head.
  const headStyles: string[] = [];
  document.querySelectorAll('link[rel="stylesheet"], style').forEach((node) => {
    if (node.tagName === "LINK") {
      const href = (node as HTMLLinkElement).href;
      if (href) {
        headStyles.push(`<link rel="stylesheet" href="${escapeHtml(href)}" />`);
      }
    } else {
      headStyles.push(`<style>${node.textContent || ""}</style>`);
    }
  });

  const filename = sanitizeExportFilename(session.title, session.id);
  const title = session.title?.trim() || session.id;
  const workerLabel = workerNames[session.active_worker.adapter_name] || session.active_worker.adapter_name || "Agent";
  const modelLabel = session.active_worker.model ? ` · ${session.active_worker.model}` : "";

  const metaItems: string[] = [];
  if (projectName) metaItems.push(`<span>项目：<strong>${escapeHtml(projectName)}</strong></span>`);
  metaItems.push(`<span>引擎：<strong>${escapeHtml(workerLabel + modelLabel)}</strong></span>`);
  metaItems.push(`<span>导出时间：${escapeHtml(formatDateTime())}</span>`);
  metaItems.push(`<span>会话 ID：<code>${escapeHtml(session.id)}</code></span>`);

  const html = `<!doctype html>
<html lang="zh-CN" data-theme="agy-light">
<head>
  <meta charset="UTF-8" />
  <title>${escapeHtml(filename)}</title>
  ${headStyles.join("\n  ")}
  <style>${PRINT_STYLES}</style>
</head>
<body>
  <div class="pdf-root">
    <header class="pdf-header">
      <h1 class="pdf-title">${escapeHtml(title)}</h1>
      <div class="pdf-meta">${metaItems.join("")}</div>
    </header>
    ${clone.outerHTML}
  </div>
</body>
</html>`;

  const iframe = document.createElement("iframe");
  iframe.setAttribute("aria-hidden", "true");
  iframe.style.position = "fixed";
  iframe.style.left = "-9999px";
  iframe.style.top = "0";
  iframe.style.width = "794px";
  iframe.style.height = "1123px";
  iframe.style.border = "0";
  iframe.style.opacity = "0";
  iframe.style.pointerEvents = "none";
  document.body.appendChild(iframe);

  const iframeDoc = iframe.contentDocument || iframe.contentWindow?.document;
  if (!iframeDoc || !iframe.contentWindow) {
    document.body.removeChild(iframe);
    return false;
  }

  // Wait for stylesheets, fonts & images inside the print iframe (bounded to 2s).
  const loadedPromise = new Promise<void>((resolve) => {
    iframe.addEventListener("load", () => resolve(), { once: true });
    window.setTimeout(resolve, 1500);
  });

  iframeDoc.open();
  iframeDoc.write(html);
  iframeDoc.close();

  await loadedPromise;
  await new Promise<void>((resolve) => {
    let settled = false;
    const done = () => {
      if (settled) return;
      settled = true;
      resolve();
    };
    const timer = window.setTimeout(done, 1200);
    const imgs = Array.from(iframeDoc.images);
    if (imgs.length === 0) {
      window.setTimeout(() => {
        window.clearTimeout(timer);
        done();
      }, 120);
      return;
    }
    let remaining = imgs.length;
    const onImg = () => {
      remaining -= 1;
      if (remaining <= 0) {
        window.clearTimeout(timer);
        window.setTimeout(done, 80);
      }
    };
    for (const img of imgs) {
      if (img.complete) {
        onImg();
      } else {
        img.addEventListener("load", onImg, { once: true });
        img.addEventListener("error", onImg, { once: true });
      }
    }
  });

  const prevTitle = document.title;
  document.title = filename;

  const cleanup = () => {
    document.title = prevTitle;
    if (iframe.parentNode) {
      iframe.parentNode.removeChild(iframe);
    }
  };

  iframe.contentWindow.addEventListener("afterprint", cleanup, { once: true });
  iframe.contentWindow.focus();
  iframe.contentWindow.print();

  // Safety fallback cleanup in case afterprint does not fire in some browsers.
  window.setTimeout(cleanup, 60000);
  return true;
}
