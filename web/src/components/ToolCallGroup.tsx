import React, { useMemo, useState } from "react";
import { copyText } from "../utils/clipboard";
import {
  AlertCircle,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Copy,
  Cpu,
  FileEdit,
  FileText,
  Globe,
  HelpCircle,
  Loader2,
  Play,
  Search,
  Terminal,
  Wrench,
} from "lucide-react";

import type { FileRefTarget, SubagentRun } from "../types";
import {
  SUBAGENT_STATUS_LABELS,
  getEngineDisplayName,
  getSubagentDisplayTitle,
  isSubagentActive,
  mergeSubagentRunLists,
} from "../utils/subagent";

export interface ToolCallItem {
  seq: number;
  kind: "call" | "result";
  worker: string;
  call_id?: string;
  tool: string;
  category?: string;
  title?: string;
  summary?: string;
  command?: string;
  path?: string;
  args?: Record<string, unknown>;
  output?: string;
  status?: string;
  exit_code?: number;
  duration_ms?: number;
  is_partial?: boolean;
  raw?: string;
  subagents?: SubagentRun[];
}

interface MergedStep {
  key: string;
  seq: number;
  callID?: string;
  tool: string;
  category: string;
  title: string;
  summary: string;
  command?: string;
  path?: string;
  args?: Record<string, unknown>;
  output?: string;
  status: "running" | "success" | "error" | "done";
  exitCode?: number;
  durationMs?: number;
  isPartial?: boolean;
  raw?: string;
  subagents?: SubagentRun[];
}

function inferCategory(tool: string, explicit?: string): { category: string; title: string } {
  if (explicit) {
    const titles: Record<string, string> = {
      shell: "执行命令",
      read: "读取文件",
      edit: "编辑文件",
      search: "搜索代码",
      web: "联网检索",
      mcp: "调用 MCP",
      question: "向用户确认",
      other: "调用工具",
    };
    return { category: explicit, title: titles[explicit] || "调用工具" };
  }
  const lower = tool.toLowerCase();
  if (lower.includes("bash") || lower.includes("shell") || lower.includes("command") || lower === "terminal") {
    return { category: "shell", title: "执行命令" };
  }
  if (lower === "read" || lower.includes("read_file") || lower.includes("view_file")) {
    return { category: "read", title: "读取文件" };
  }
  if (lower === "edit" || lower.includes("write") || lower.includes("patch") || lower.includes("file_change")) {
    return { category: "edit", title: "编辑文件" };
  }
  if (lower === "grep" || lower === "find" || lower === "glob" || lower === "ls" || lower.includes("search")) {
    return { category: "search", title: "搜索代码" };
  }
  if (lower.includes("web") || lower.includes("fetch")) {
    return { category: "web", title: "联网检索" };
  }
  if (lower.includes("mcp") || lower.startsWith("memory_")) {
    return { category: "mcp", title: "调用 MCP" };
  }
  if (lower === "ask_question" || lower === "ask_user_question" || lower === "askuserquestion" || lower === "request_user_input") {
    return { category: "question", title: "向用户确认" };
  }
  return { category: "other", title: "调用工具" };
}

function friendlySuperCommandTitle(cmd?: string): string | undefined {
  if (!cmd) return undefined;
  const trimmed = cmd.trim();
  if (/\baxon\s+super\s+reply\b/.test(trimmed)) return "中枢主脑发出决策卡";
  if (/\baxon\s+super\s+spawn\b/.test(trimmed)) return "参谋派发后台专家";
  if (/\baxon\s+super\s+status\b/.test(trimmed)) return "参谋巡检舰队状态";
  if (/\baxon\s+super\s+send\b/.test(trimmed)) return "参谋追问后台专家";
  if (/\baxon\s+super\s+handover\b/.test(trimmed)) return "参谋执行上下文交接";
  return undefined;
}

function mergeSteps(items: ToolCallItem[], isLiveGroup: boolean): MergedStep[] {
  const steps: MergedStep[] = [];
  const byCallID = new Map<string, MergedStep>();

  for (const it of items) {
    const inferred = inferCategory(it.tool, it.category);
    const title = friendlySuperCommandTitle(it.command) || it.title || inferred.title;

    if (it.kind === "call") {
      const existing = it.call_id ? byCallID.get(it.call_id) : undefined;
      if (existing) {
        if (it.command) existing.command = it.command;
        if (it.path) existing.path = it.path;
        if (it.summary) existing.summary = it.summary;
        if (it.args) existing.args = it.args;
        if (it.subagents?.length) {
          existing.subagents = mergeSubagentRunLists(existing.subagents, it.subagents);
        }
        continue;
      }
      const step: MergedStep = {
        key: it.call_id || `seq-${it.seq}`,
        seq: it.seq,
        callID: it.call_id,
        tool: it.tool,
        category: inferred.category,
        title,
        summary: it.summary || it.command || it.path || it.tool,
        command: it.command,
        path: it.path,
        args: it.args,
        status: isLiveGroup ? "running" : "done",
        raw: it.raw,
        subagents: it.subagents ? [...it.subagents] : undefined,
      };
      steps.push(step);
      if (it.call_id) byCallID.set(it.call_id, step);
      continue;
    }

    // kind === "result": pair by call_id, or fallback to latest open step with same tool name
    let target = it.call_id ? byCallID.get(it.call_id) : undefined;
    if (!target) {
      for (let i = steps.length - 1; i >= 0; i--) {
        if (steps[i].tool === it.tool && (steps[i].status === "running" || steps[i].status === "done") && !steps[i].output) {
          target = steps[i];
          break;
        }
      }
    }

    const resolvedStatus: MergedStep["status"] = it.is_partial
      ? isLiveGroup
        ? "running"
        : "done"
      : it.status === "error" || (it.exit_code !== undefined && it.exit_code !== 0)
      ? "error"
      : "success";

    if (target) {
      if (it.command && !target.command) target.command = it.command;
      if (it.path && !target.path) target.path = it.path;
      if (it.summary && target.summary === target.tool) target.summary = it.summary;
      if (it.output !== undefined) target.output = it.output;
      if (it.exit_code !== undefined) target.exitCode = it.exit_code;
      if (it.duration_ms !== undefined && it.duration_ms > 0) target.durationMs = it.duration_ms;
      if (it.subagents?.length) {
        target.subagents = mergeSubagentRunLists(target.subagents, it.subagents);
      }
      target.isPartial = it.is_partial;
      target.status = resolvedStatus;
    } else {
      const step: MergedStep = {
        key: it.call_id || `seq-${it.seq}`,
        seq: it.seq,
        callID: it.call_id,
        tool: it.tool,
        category: inferred.category,
        title,
        summary: it.summary || it.command || it.path || it.tool,
        command: it.command,
        path: it.path,
        output: it.output,
        status: resolvedStatus,
        exitCode: it.exit_code,
        durationMs: it.duration_ms,
        isPartial: it.is_partial,
        raw: it.raw,
        subagents: it.subagents ? [...it.subagents] : undefined,
      };
      steps.push(step);
      if (it.call_id) byCallID.set(it.call_id, step);
    }
  }

  return steps;
}

function formatDuration(ms?: number): string {
  if (!ms || ms <= 0) return "";
  if (ms < 1000) return `${ms}ms`;
  if (ms < 59_950) return `${(ms / 1000).toFixed(1)}s`;
  const totalSec = Math.max(60, Math.round(ms / 1000));
  if (totalSec < 3600) {
    const m = Math.floor(totalSec / 60);
    const s = totalSec % 60;
    return s === 0 ? `${m}min` : `${m}min ${s}s`;
  }
  const h = Math.floor(totalSec / 3600);
  const m = Math.floor((totalSec % 3600) / 60);
  return m === 0 ? `${h}hour` : `${h}hour ${m}min`;
}

function CategoryIcon({ category, size = 13 }: { category: string; size?: number }) {
  switch (category) {
    case "shell":
      return <Terminal size={size} />;
    case "read":
      return <FileText size={size} />;
    case "edit":
      return <FileEdit size={size} />;
    case "search":
      return <Search size={size} />;
    case "web":
      return <Globe size={size} />;
    case "mcp":
      return <Cpu size={size} />;
    case "question":
      return <HelpCircle size={size} />;
    default:
      return <Wrench size={size} />;
  }
}

function buildBreakdown(steps: MergedStep[]): string {
  const counts: Record<string, number> = {};
  for (const s of steps) {
    counts[s.category] = (counts[s.category] || 0) + 1;
  }
  const labels: Array<[string, (n: number) => string]> = [
    ["shell", (n) => `执行 ${n} 条命令`],
    ["read", (n) => `读取 ${n} 个文件`],
    ["edit", (n) => `编辑 ${n} 个文件`],
    ["search", (n) => `搜索 ${n} 次`],
    ["web", (n) => `检索 ${n} 次`],
    ["mcp", (n) => `调用 MCP ${n} 次`],
    ["question", (n) => `确认问题 ${n} 次`],
    ["other", (n) => `其他 ${n} 次`],
  ];
  const parts: string[] = [];
  for (const [cat, fn] of labels) {
    if (counts[cat]) parts.push(fn(counts[cat]));
  }
  return parts.join(" · ");
}

function CopySnippetButton({ text, label = "复制" }: { text: string; label?: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <button
      type="button"
      className="tool-copy-btn"
      onClick={(e) => {
        e.stopPropagation();
        void copyText(text);
        setCopied(true);
        setTimeout(() => setCopied(false), 1400);
      }}
    >
      {copied ? <Check size={11} /> : <Copy size={11} />}
      <span>{copied ? "已复制" : label}</span>
    </button>
  );
}

function ToolStepCard({
  step,
  defaultOpen,
  onOpenFile,
  onRunCommand,
}: {
  step: MergedStep;
  defaultOpen: boolean;
  onOpenFile?: (ref: FileRefTarget) => void;
  onRunCommand?: (cmd: string) => void;
}) {
  const [open, setOpen] = useState(defaultOpen);
  const outputLines = step.output ? step.output.split("\n").length : 0;

  const extraArgs = useMemo(() => {
    if (!step.args) return "";
    const filtered: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(step.args)) {
      if (k === "command" && step.command) continue;
      if ((k === "path" || k === "file_path") && step.path && Object.keys(step.args).length === 1) continue;
      filtered[k] = v;
    }
    if (Object.keys(filtered).length === 0) return "";
    return JSON.stringify(filtered, null, 2);
  }, [step.args, step.command, step.path]);

  const hasDetail = Boolean(step.command || step.path || extraArgs || step.output || step.raw);

  return (
    <div className={`tool-step-card status-${step.status} ${open ? "open" : ""}`}>
      <button
        type="button"
        className="tool-step-trigger"
        onClick={() => hasDetail && setOpen((v) => !v)}
        disabled={!hasDetail}
      >
        <span className="tool-step-left">
          <span className={`tool-cat-icon cat-${step.category}`}>
            <CategoryIcon category={step.category} size={13} />
          </span>
          <span className="tool-step-verb">{step.title}</span>
          <span className="tool-step-target" title={step.command || step.path || step.summary}>
            {step.summary}
          </span>
        </span>

        <span className="tool-step-right">
          {step.subagents && step.subagents.length > 0 && (
            <span className="tool-subagent-count-pill">
              {step.subagents.length} 个子 Agent
            </span>
          )}
          {step.durationMs ? <span className="tool-dur">{formatDuration(step.durationMs)}</span> : null}
          {step.status === "running" && (
            <span className="tool-state-pill running">
              <Loader2 size={11} className="spin" />
              <span>执行中</span>
            </span>
          )}
          {step.status === "success" && (
            <span className="tool-state-pill ok">
              <CheckCircle2 size={11} />
              <span>{step.exitCode !== undefined ? `exit ${step.exitCode}` : "完成"}</span>
            </span>
          )}
          {step.status === "error" && (
            <span className="tool-state-pill err">
              <AlertCircle size={11} />
              <span>{step.exitCode !== undefined ? `exit ${step.exitCode}` : "失败"}</span>
            </span>
          )}
          {step.status === "done" && (
            <span className="tool-state-pill neutral">
              <span>已调用</span>
            </span>
          )}
          {hasDetail && (
            <span className="tool-step-chevron">
              {open ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
            </span>
          )}
        </span>
      </button>

      {open && hasDetail && (
        <div className="tool-step-detail">
          {step.command && (
            <div className="tool-pane">
              <div className="tool-pane-bar">
                <span>命令</span>
                <div style={{ display: "inline-flex", alignItems: "center", gap: 4 }}>
                  {onRunCommand && (
                    <button
                      type="button"
                      className="tool-copy-btn"
                      onClick={() => onRunCommand(step.command!)}
                      title="在系统终端中重新运行此命令"
                    >
                      <Play size={11} />
                      <span>终端运行</span>
                    </button>
                  )}
                  <CopySnippetButton text={step.command} />
                </div>
              </div>
              <pre className="tool-pre cmd">$ {step.command}</pre>
            </div>
          )}

          {!step.command && step.path && (
            <div className="tool-pane">
              <div className="tool-pane-bar">
                <span>路径</span>
                <div style={{ display: "inline-flex", alignItems: "center", gap: 4 }}>
                  {onOpenFile && (
                    <button
                      type="button"
                      className="tool-copy-btn"
                      onClick={() => onOpenFile({ path: step.path! })}
                    >
                      <FileText size={11} />
                      <span>预览文件</span>
                    </button>
                  )}
                  <CopySnippetButton text={step.path} />
                </div>
              </div>
              <pre className="tool-pre path">{step.path}</pre>
            </div>
          )}

          {extraArgs && (
            <div className="tool-pane">
              <div className="tool-pane-bar">
                <span>参数</span>
                <CopySnippetButton text={extraArgs} />
              </div>
              <pre className="tool-pre">{extraArgs}</pre>
            </div>
          )}

          {step.output ? (
            <div className={`tool-pane output ${step.status === "error" ? "is-err" : ""}`}>
              <div className="tool-pane-bar">
                <span>
                  {step.isPartial ? "实时输出" : "执行结果"} · {outputLines} 行
                </span>
                <CopySnippetButton text={step.output} />
              </div>
              <pre className="tool-pre output-pre">{step.output}</pre>
            </div>
          ) : step.status === "running" ? (
            <div className="tool-empty-note">
              <Loader2 size={12} className="spin" />
              <span>正在等待工具返回结果...</span>
            </div>
          ) : step.status === "success" ? (
            <div className="tool-empty-note">命令执行完成，无标准输出。</div>
          ) : !step.command && !step.path && step.raw ? (
            <div className="tool-pane">
              <div className="tool-pane-bar">
                <span>原始负载</span>
                <CopySnippetButton text={step.raw} />
              </div>
              <pre className="tool-pre">{step.raw}</pre>
            </div>
          ) : null}
        </div>
      )}
    </div>
  );
}

export const ToolCallGroup = React.memo(function ToolCallGroup({
  items,
  isLiveGroup = false,
  onOpenFile,
  onRunCommand,
  renderSubagent,
}: {
  items: ToolCallItem[];
  isLiveGroup?: boolean;
  onOpenFile?: (ref: FileRefTarget) => void;
  onRunCommand?: (cmd: string) => void;
  renderSubagent?: (run: SubagentRun) => React.ReactNode;
}) {
  // 默认严格收缩，避免工具调用刷屏；点击可随时展开看完整命令和输出
  const [expanded, setExpanded] = useState(false);

  const steps = useMemo(() => mergeSteps(items, isLiveGroup), [items, isLiveGroup]);
  const attachedSubagents = useMemo(() => {
    let acc: SubagentRun[] | undefined;
    for (const s of steps) {
      if (s.subagents?.length) {
        acc = mergeSubagentRunLists(acc, s.subagents);
      }
    }
    return acc ?? [];
  }, [steps]);
  const hasLiveSubagent = useMemo(
    () => attachedSubagents.some((r) => isSubagentActive(r.status)),
    [attachedSubagents]
  );
  const runningSteps = steps.filter((s) => s.status === "running");
  const errorCount = steps.filter((s) => s.status === "error").length;
  const activeStep = runningSteps[runningSteps.length - 1];
  const totalMs = steps.reduce((acc, s) => acc + (s.durationMs || 0), 0);
  const breakdown = useMemo(() => buildBreakdown(steps), [steps]);

  const singleStep = steps.length === 1 ? steps[0] : null;

  return (
    <div
      className={`tool-accordion ${expanded ? "open" : ""} ${
        activeStep || hasLiveSubagent ? "is-live" : ""
      } ${errorCount > 0 ? "has-err" : ""} ${
        attachedSubagents.length > 0 ? "has-subagents" : ""
      }`}
    >
      <button type="button" className="tool-accordion-trigger" onClick={() => setExpanded((v) => !v)}>
        <span className="tool-accordion-left">
          {activeStep ? (
            <Loader2 size={14} className="tool-icon-live spin" />
          ) : errorCount > 0 ? (
            <AlertCircle size={14} className="tool-icon-err" />
          ) : (
            <CheckCircle2 size={14} className="tool-icon-ok" />
          )}

          {activeStep ? (
            <span className="tool-live-headline">
              <span className="tool-verb-live">正在{activeStep.title}</span>
              <code className="tool-inline-target">{activeStep.summary}</code>
            </span>
          ) : singleStep ? (
            <span className="tool-live-headline">
              <span className="tool-label-strong">{singleStep.title}</span>
              <code className="tool-inline-target">{singleStep.summary}</code>
            </span>
          ) : (
            <span className="tool-live-headline">
              <span className="tool-label-strong">已执行 {steps.length} 个步骤</span>
              {breakdown && <span className="tool-breakdown">{breakdown}</span>}
            </span>
          )}
        </span>

        <span className="tool-accordion-right">
          {activeStep ? (
            <span className="tool-live-badge">
              第 {steps.length} 步 · 进行中
            </span>
          ) : (
            <>
              {errorCount > 0 && <span className="tool-err-count">{errorCount} 项异常</span>}
              {totalMs > 0 && <span className="tool-dur">{formatDuration(totalMs)}</span>}
            </>
          )}
          <span className="tool-toggle-hint">
            {expanded ? "收起" : attachedSubagents.length > 0 ? "原始输出" : "详情"}
          </span>
          {expanded ? <ChevronDown size={14} className="tool-chevron" /> : <ChevronRight size={14} className="tool-chevron" />}
        </span>
      </button>

      {attachedSubagents.length > 0 && (
        <div className="tool-attached-subagents">
          {attachedSubagents.map((run) =>
            renderSubagent ? (
              <React.Fragment key={run.run_id}>{renderSubagent(run)}</React.Fragment>
            ) : (
              <div key={run.run_id} className="tool-subagent-fallback">
                <span className="tool-subagent-fallback-engine">
                  {getEngineDisplayName(run.engine)}
                </span>
                <span className="tool-subagent-fallback-title">
                  {getSubagentDisplayTitle(run)}
                </span>
                <span className="tool-subagent-fallback-status">
                  {SUBAGENT_STATUS_LABELS[run.status] || run.status}
                </span>
              </div>
            )
          )}
        </div>
      )}

      {expanded && (
        <div className="tool-accordion-body">
          {steps.map((step) => (
            <ToolStepCard
              key={step.key}
              step={step}
              defaultOpen={steps.length <= 2 || step.status === "running" || step.status === "error"}
              onOpenFile={onOpenFile}
              onRunCommand={onRunCommand}
            />
          ))}
        </div>
      )}
    </div>
  );
});
