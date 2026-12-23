import { useEffect, useRef, useState } from "react";
import {
  AlertCircle,
  Check,
  CheckCircle2,
  Code2,
  Download,
  FileArchive,
  GitBranch,
  Globe,
  Link2,
  Loader2,
  Package,
  Plug,
  Sparkles,
  Terminal,
  Upload,
  X,
} from "lucide-react";
import type { MCPOverview, MCPServerItem, SkillsOverview } from "../types";

const SKILL_TARGETS = [
  { key: "claude", label: "Claude" },
  { key: "codex", label: "Codex" },
  { key: "gemini", label: "Gemini" },
  { key: "agy", label: "Antigravity" },
  { key: "pi", label: "Pi" },
] as const;

const MCP_TARGETS = [
  { key: "claude", label: "Claude" },
  { key: "codex", label: "Codex" },
  { key: "gemini", label: "Gemini" },
  { key: "agy", label: "Antigravity" },
] as const;

interface DiscoveredExternalSkill {
  name: string;
  description: string;
  rel_path: string;
  file_count: number;
  exists: boolean;
}

interface SkillInspectResult {
  source_type: string;
  normalized: string;
  branch?: string;
  subpath?: string;
  skill_hint?: string;
  skills: DiscoveredExternalSkill[];
}

interface SkillInstallModalProps {
  onClose: () => void;
  onInstalled: (installed: string[], overview: SkillsOverview) => void;
}

export function SkillExternalInstallModal({ onClose, onInstalled }: SkillInstallModalProps) {
  const [mode, setMode] = useState<"git" | "url" | "upload">("git");
  const [source, setSource] = useState("");
  const [targets, setTargets] = useState<string[]>(["claude", "codex", "gemini", "agy", "pi"]);

  const [inspecting, setInspecting] = useState(false);
  const [installing, setInstalling] = useState(false);
  const [inspectResult, setInspectResult] = useState<SkillInspectResult | null>(null);
  const [selectedSkills, setSelectedSkills] = useState<string[]>([]);
  const [error, setError] = useState("");

  // Upload state
  const [uploadFile, setUploadFile] = useState<File | null>(null);
  const [dragOver, setDragOver] = useState(false);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  const toggleTarget = (key: string) => {
    setTargets((prev) => (prev.includes(key) ? prev.filter((k) => k !== key) : [...prev, key]));
  };

  const handleInspect = async () => {
    if (!source.trim()) {
      setError(mode === "url" ? "请先粘贴 SKILL.md 链接" : "请先输入 Git 仓库地址、owner/repo 或 npx skills add 命令");
      return;
    }
    setInspecting(true);
    setError("");
    setInspectResult(null);
    try {
      const res = await fetch("/api/v1/extensions/skills/inspect", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ source: source.trim() }),
      });
      const data = await res.json();
      if (!res.ok) {
        setError(data.error || `扫描失败（HTTP ${res.status}）`);
        return;
      }
      const parsed = data as SkillInspectResult;
      setInspectResult(parsed);
      const hint = (parsed.skill_hint || "").toLowerCase();
      if (hint) {
        const matched = parsed.skills.filter((s) => s.name.toLowerCase() === hint).map((s) => s.name);
        setSelectedSkills(matched.length > 0 ? matched : parsed.skills.map((s) => s.name));
      } else {
        setSelectedSkills(parsed.skills.map((s) => s.name));
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : "网络请求失败");
    } finally {
      setInspecting(false);
    }
  };

  const handleInstallSource = async () => {
    if (!source.trim()) {
      setError("请输入有效的技能来源");
      return;
    }
    if (inspectResult && selectedSkills.length === 0) {
      setError("请至少勾选 1 个要安装的技能");
      return;
    }
    setInstalling(true);
    setError("");
    try {
      const res = await fetch("/api/v1/extensions/skills/install", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          source: source.trim(),
          skills: inspectResult ? selectedSkills : [],
          targets,
        }),
      });
      const data = await res.json();
      if (!res.ok) {
        setError(data.error || `安装失败（HTTP ${res.status}）`);
        return;
      }
      onInstalled(data.installed ?? [], data.overview as SkillsOverview);
    } catch (e) {
      setError(e instanceof Error ? e.message : "安装请求失败");
    } finally {
      setInstalling(false);
    }
  };

  const handleUploadInstall = async () => {
    if (!uploadFile) {
      setError("请先选择一个 .zip 技能包或 SKILL.md 文件");
      return;
    }
    setInstalling(true);
    setError("");
    try {
      const fd = new FormData();
      fd.append("file", uploadFile);
      fd.append("targets", targets.join(","));
      const res = await fetch("/api/v1/extensions/skills/upload", {
        method: "POST",
        body: fd,
      });
      const data = await res.json();
      if (!res.ok) {
        setError(data.error || `上传安装失败（HTTP ${res.status}）`);
        return;
      }
      onInstalled(data.installed ?? [], data.overview as SkillsOverview);
    } catch (e) {
      setError(e instanceof Error ? e.message : "上传失败");
    } finally {
      setInstalling(false);
    }
  };

  const toggleSkillSelect = (name: string) => {
    setSelectedSkills((prev) =>
      prev.includes(name) ? prev.filter((n) => n !== name) : [...prev, name]
    );
  };

  return (
    <div className="modal-backdrop" onClick={() => !installing && !inspecting && onClose()}>
      <div className="modal-card ext-install-modal" onClick={(e) => e.stopPropagation()}>
        <div className="modal-header">
          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            <Download size={17} />
            <h3>外部安装 Skill</h3>
          </div>
          <button
            type="button"
            className="icon-btn"
            disabled={installing || inspecting}
            onClick={onClose}
          >
            <X size={16} />
          </button>
        </div>

        <div className="modal-form">
          <div className="usage-seg-group sm" style={{ width: "fit-content" }}>
            <button
              type="button"
              className={`usage-seg-btn ${mode === "git" ? "active" : ""}`}
              onClick={() => {
                setMode("git");
                setError("");
                setInspectResult(null);
              }}
            >
              <GitBranch size={12} />
              <span>Git 仓库 / 命令</span>
            </button>
            <button
              type="button"
              className={`usage-seg-btn ${mode === "url" ? "active" : ""}`}
              onClick={() => {
                setMode("url");
                setError("");
                setInspectResult(null);
              }}
            >
              <Link2 size={12} />
              <span>SKILL.md 链接</span>
            </button>
            <button
              type="button"
              className={`usage-seg-btn ${mode === "upload" ? "active" : ""}`}
              onClick={() => {
                setMode("upload");
                setError("");
                setInspectResult(null);
              }}
            >
              <Upload size={12} />
              <span>上传 .zip / .md</span>
            </button>
          </div>

          {mode !== "upload" ? (
            <>
              <div className="field">
                <span>
                  {mode === "git"
                    ? "GitHub / Git 仓库地址、owner/repo、npx skills add 命令或云端路径"
                    : "远程 SKILL.md 文件链接（支持 raw URL 或 GitHub blob 链接）"}
                </span>
                <div className="ext-install-input-row">
                  <input
                    className="input mono"
                    placeholder={
                      mode === "git"
                        ? "如：vercel-labs/agent-skills、git@github.com:org/skills.git 或 npx skills add ..."
                        : "https://raw.githubusercontent.com/.../SKILL.md"
                    }
                    value={source}
                    onChange={(e) => {
                      setSource(e.target.value);
                      setInspectResult(null);
                      setError("");
                    }}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") {
                        e.preventDefault();
                        void handleInspect();
                      }
                    }}
                  />
                  <button
                    type="button"
                    className="btn ghost sm"
                    disabled={inspecting || installing || !source.trim()}
                    onClick={() => void handleInspect()}
                  >
                    {inspecting ? <Loader2 size={13} className="spin" /> : <Sparkles size={13} />}
                    <span>{inspecting ? "扫描中..." : "扫描预览"}</span>
                  </button>
                </div>
                <span className="ext-install-tip">
                  {mode === "git"
                    ? "支持多 Skill 集合仓库与子目录 URL（/tree/branch/path），安装后会保留完整的 scripts/ 与 references/ 资源文件。"
                    : "自动解析 frontmatter 中的 name 与 description，并托管至 ~/.axon/skills。"}
                </span>
              </div>

              {inspectResult && (
                <div className="ext-preview-panel">
                  <div className="ext-preview-head">
                    <CheckCircle2 size={14} className="ext-preview-ok-icon" />
                    <strong>发现 {inspectResult.skills.length} 个可安装技能</strong>
                    <span className="ext-preview-src">{inspectResult.normalized}</span>
                    {inspectResult.skills.length > 1 && (
                      <button
                        type="button"
                        className="btn ghost xs"
                        style={{ marginLeft: "auto" }}
                        onClick={() =>
                          setSelectedSkills(
                            selectedSkills.length === inspectResult.skills.length
                              ? []
                              : inspectResult.skills.map((s) => s.name)
                          )
                        }
                      >
                        {selectedSkills.length === inspectResult.skills.length ? "取消全选" : "全选"}
                      </button>
                    )}
                  </div>
                  <div className="ext-preview-list">
                    {inspectResult.skills.map((sk) => {
                      const checked = selectedSkills.includes(sk.name);
                      return (
                        <label key={sk.name} className={`ext-preview-item ${checked ? "selected" : ""}`}>
                          <input
                            type="checkbox"
                            checked={checked}
                            onChange={() => toggleSkillSelect(sk.name)}
                          />
                          <div className="ext-preview-item-body">
                            <div className="ext-preview-item-top">
                              <strong>{sk.name}</strong>
                              <span className="ext-badge mono">{sk.rel_path}</span>
                              <span className="ext-badge muted">{sk.file_count} 文件</span>
                              {sk.exists && <span className="ext-badge warn">已存在 · 将覆盖</span>}
                            </div>
                            {sk.description && <p className="ext-preview-desc">{sk.description}</p>}
                          </div>
                        </label>
                      );
                    })}
                  </div>
                </div>
              )}
            </>
          ) : (
            <div className="field">
              <span>选择或拖拽本机技能文件（.zip 压缩包或单个 SKILL.md）</span>
              <div
                className={`ext-dropzone ${dragOver ? "drag-over" : ""}`}
                onClick={() => fileInputRef.current?.click()}
                onDragOver={(e) => {
                  e.preventDefault();
                  setDragOver(true);
                }}
                onDragLeave={() => setDragOver(false)}
                onDrop={(e) => {
                  e.preventDefault();
                  setDragOver(false);
                  const f = e.dataTransfer.files?.[0];
                  if (f) {
                    setUploadFile(f);
                    setError("");
                  }
                }}
              >
                <input
                  ref={fileInputRef}
                  type="file"
                  accept=".zip,.md,.markdown"
                  style={{ display: "none" }}
                  onChange={(e) => {
                    const f = e.target.files?.[0];
                    if (f) {
                      setUploadFile(f);
                      setError("");
                    }
                  }}
                />
                <FileArchive size={24} />
                {uploadFile ? (
                  <>
                    <strong>{uploadFile.name}</strong>
                    <span>{(uploadFile.size / 1024).toFixed(1)} KB · 点击重新选择</span>
                  </>
                ) : (
                  <>
                    <strong>点击选择文件，或拖拽 .zip / SKILL.md 到此处</strong>
                    <span>支持包含多个子技能目录的 ZIP 压缩包（上限 25MB）</span>
                  </>
                )}
              </div>
            </div>
          )}

          <div className="field">
            <span>安装后自动同步启用到以下引擎</span>
            <div className="ext-check-row">
              {SKILL_TARGETS.map((eng) => {
                const checked = targets.includes(eng.key);
                return (
                  <label key={eng.key} className={`ext-check-chip ${checked ? "active" : ""}`}>
                    <input
                      type="checkbox"
                      checked={checked}
                      onChange={() => toggleTarget(eng.key)}
                    />
                    <span>{eng.label}</span>
                  </label>
                );
              })}
            </div>
          </div>

          {error && (
            <div className="ext-banner err">
              <AlertCircle size={14} />
              <span>{error}</span>
            </div>
          )}

          <div className="modal-actions">
            <button
              type="button"
              className="btn ghost"
              disabled={installing || inspecting}
              onClick={onClose}
            >
              取消
            </button>
            {mode === "upload" ? (
              <button
                type="button"
                className="btn primary"
                disabled={installing || !uploadFile}
                onClick={() => void handleUploadInstall()}
              >
                {installing ? <Loader2 size={14} className="spin" /> : <Upload size={14} />}
                <span>{installing ? "安装中..." : "上传并安装"}</span>
              </button>
            ) : (
              <button
                type="button"
                className="btn primary"
                disabled={installing || inspecting || !source.trim()}
                onClick={() => void handleInstallSource()}
              >
                {installing ? <Loader2 size={14} className="spin" /> : <Download size={14} />}
                <span>
                  {installing
                    ? "拉取安装中..."
                    : inspectResult
                    ? `安装已选 (${selectedSkills.length})`
                    : "一键拉取并安装"}
                </span>
              </button>
            )}
          </div>
        </div>
      </div>
    </div>
  );
}

// ======================== External MCP Install Modal ========================

interface MCPPreset {
  id: string;
  name: string;
  label: string;
  desc: string;
  transport: "stdio" | "http";
  command?: string;
  args?: string[];
  url?: string;
  envHints?: string[];
}

const MCP_PRESETS: MCPPreset[] = [
  {
    id: "context7",
    name: "context7",
    label: "Context7 文档检索",
    desc: "实时拉取最新版开源库官方文档与代码示例，防止模型幻觉",
    transport: "stdio",
    command: "npx",
    args: ["-y", "@upstash/context7-mcp"],
  },
  {
    id: "playwright",
    name: "playwright",
    label: "Playwright 浏览器自动化",
    desc: "赋予 Agent 打开网页、截图、点击表单和端到端测试能力",
    transport: "stdio",
    command: "npx",
    args: ["-y", "@playwright/mcp@latest"],
  },
  {
    id: "sequential-thinking",
    name: "sequential-thinking",
    label: "Sequential Thinking 深度推理",
    desc: "官方结构化分步反思工具，适合复杂架构设计与根因排查",
    transport: "stdio",
    command: "npx",
    args: ["-y", "@modelcontextprotocol/server-sequential-thinking"],
  },
  {
    id: "filesystem",
    name: "filesystem",
    label: "Filesystem 目录访问",
    desc: "安全授权 Agent 读写指定目录（安装前请修改目标路径参数）",
    transport: "stdio",
    command: "npx",
    args: ["-y", "@modelcontextprotocol/server-filesystem", "/tmp"],
  },
  {
    id: "github",
    name: "github",
    label: "GitHub PR & Issue",
    desc: "检索代码、查看 PR Diff、操作 Issue（需 GITHUB_PERSONAL_ACCESS_TOKEN）",
    transport: "stdio",
    command: "npx",
    args: ["-y", "@modelcontextprotocol/server-github"],
    envHints: ["GITHUB_PERSONAL_ACCESS_TOKEN="],
  },
  {
    id: "fetch",
    name: "fetch",
    label: "Fetch 网页内容抓取",
    desc: "通过 uvx 轻量抓取外部网页并转为干净 Markdown",
    transport: "stdio",
    command: "uvx",
    args: ["mcp-server-fetch"],
  },
];

interface MCPInstallModalProps {
  onClose: () => void;
  onImported: (imported: string[], overview: MCPOverview) => void;
}

function parseEnvLines(text: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const idx = line.indexOf("=");
    if (idx <= 0) continue;
    const k = line.slice(0, idx).trim();
    const v = line.slice(idx + 1).trim();
    if (k && v) out[k] = v;
  }
  return out;
}

export function MCPExternalInstallModal({ onClose, onImported }: MCPInstallModalProps) {
  const [mode, setMode] = useState<"json" | "quick" | "presets">("json");
  const [jsonInput, setJsonInput] = useState("");
  const [quickInput, setQuickInput] = useState("");
  const [quickName, setQuickName] = useState("");
  const [quickEnvText, setQuickEnvText] = useState("");
  const [targets, setTargets] = useState<string[]>(["claude", "codex", "gemini", "agy"]);

  const [parsedServers, setParsedServers] = useState<MCPServerItem[]>([]);
  const [parseError, setParseError] = useState("");
  const [importing, setImporting] = useState(false);
  const [submitError, setSubmitError] = useState("");

  const activeInput = mode === "json" ? jsonInput : mode === "quick" ? quickInput : "";

  // Live debounced parse preview for JSON and Quick Command/Package/URL modes.
  useEffect(() => {
    if (mode === "presets") return;
    if (!activeInput.trim()) {
      setParsedServers([]);
      setParseError("");
      return;
    }
    const timer = window.setTimeout(() => {
      fetch("/api/v1/extensions/mcp/parse", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          input: activeInput,
          name: mode === "quick" ? quickName.trim() : "",
        }),
      })
        .then(async (r) => {
          const data = await r.json();
          if (!r.ok) {
            setParsedServers([]);
            setParseError(data.error || "无法解析输入内容");
            return;
          }
          setParsedServers((data.servers ?? []) as MCPServerItem[]);
          setParseError("");
        })
        .catch(() => {
          setParsedServers([]);
        });
    }, 200);
    return () => window.clearTimeout(timer);
  }, [mode, activeInput, quickName]);

  const toggleTarget = (key: string) => {
    setTargets((prev) => (prev.includes(key) ? prev.filter((k) => k !== key) : [...prev, key]));
  };

  const handleApplyPreset = (p: MCPPreset) => {
    const cmdLine =
      p.transport === "http"
        ? p.url || ""
        : [p.command, ...(p.args || [])].filter(Boolean).join(" ");
    setQuickName(p.name);
    setQuickInput(cmdLine);
    setQuickEnvText((p.envHints || []).join("\n"));
    setMode("quick");
    setSubmitError("");
  };

  const handleImport = async () => {
    if (parsedServers.length === 0) {
      setSubmitError(parseError || "请先粘贴有效的 MCP JSON、启动命令或包名");
      return;
    }
    setImporting(true);
    setSubmitError("");
    try {
      const extraEnv = mode === "quick" ? parseEnvLines(quickEnvText) : {};
      const payloadServers = parsedServers.map((s) => ({
        ...s,
        env: Object.keys(extraEnv).length > 0 ? { ...(s.env || {}), ...extraEnv } : s.env,
      }));
      const res = await fetch("/api/v1/extensions/mcp/import", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          servers: payloadServers,
          targets,
        }),
      });
      const data = await res.json();
      if (!res.ok) {
        setSubmitError(data.error || `导入失败（HTTP ${res.status}）`);
        return;
      }
      onImported(data.imported ?? [], data.overview as MCPOverview);
    } catch (e) {
      setSubmitError(e instanceof Error ? e.message : "导入失败");
    } finally {
      setImporting(false);
    }
  };

  return (
    <div className="modal-backdrop" onClick={() => !importing && onClose()}>
      <div className="modal-card ext-install-modal" onClick={(e) => e.stopPropagation()}>
        <div className="modal-header">
          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            <Plug size={17} />
            <h3>外部安装 MCP 服务</h3>
          </div>
          <button type="button" className="icon-btn" disabled={importing} onClick={onClose}>
            <X size={16} />
          </button>
        </div>

        <div className="modal-form">
          <div className="usage-seg-group sm" style={{ width: "fit-content" }}>
            <button
              type="button"
              className={`usage-seg-btn ${mode === "json" ? "active" : ""}`}
              onClick={() => {
                setMode("json");
                setSubmitError("");
              }}
            >
              <Code2 size={12} />
              <span>粘贴 JSON 导入</span>
            </button>
            <button
              type="button"
              className={`usage-seg-btn ${mode === "quick" ? "active" : ""}`}
              onClick={() => {
                setMode("quick");
                setSubmitError("");
              }}
            >
              <Package size={12} />
              <span>包名 / 命令 / URL</span>
            </button>
            <button
              type="button"
              className={`usage-seg-btn ${mode === "presets" ? "active" : ""}`}
              onClick={() => {
                setMode("presets");
                setSubmitError("");
              }}
            >
              <Sparkles size={12} />
              <span>常用精选</span>
            </button>
          </div>

          {mode === "json" && (
            <label className="field">
              <span>直接粘贴 Claude / Cursor / GitHub README 中的 MCP JSON（支持一次导入多个服务）</span>
              <textarea
                className="textarea ext-code-textarea"
                rows={7}
                placeholder={`{\n  "mcpServers": {\n    "context7": {\n      "command": "npx",\n      "args": ["-y", "@upstash/context7-mcp"]\n    }\n  }\n}`}
                value={jsonInput}
                onChange={(e) => {
                  setJsonInput(e.target.value);
                  setSubmitError("");
                }}
              />
            </label>
          )}

          {mode === "quick" && (
            <>
              <div className="sched-form-row two-col">
                <label className="field">
                  <span>包名、启动命令或远程 URL *</span>
                  <input
                    className="input mono"
                    placeholder="如：@upstash/context7-mcp / npx -y ... / uvx ... / https://.../sse"
                    value={quickInput}
                    onChange={(e) => {
                      setQuickInput(e.target.value);
                      setSubmitError("");
                    }}
                  />
                </label>
                <label className="field">
                  <span>服务名称（可选，默认自动推导）</span>
                  <input
                    className="input mono"
                    placeholder="留空则从包名自动提取"
                    value={quickName}
                    onChange={(e) => setQuickName(e.target.value)}
                  />
                </label>
              </div>
              <label className="field">
                <span>环境变量（可选，每行 KEY=VALUE）</span>
                <textarea
                  className="textarea ext-code-textarea"
                  rows={2}
                  placeholder="GITHUB_PERSONAL_ACCESS_TOKEN=ghp_xxx"
                  value={quickEnvText}
                  onChange={(e) => setQuickEnvText(e.target.value)}
                />
              </label>
            </>
          )}

          {mode === "presets" && (
            <div className="ext-preset-grid">
              {MCP_PRESETS.map((p) => (
                <div key={p.id} className="ext-preset-card">
                  <div className="ext-preset-top">
                    <strong>{p.label}</strong>
                    <span className="ext-badge mono">{p.transport.toUpperCase()}</span>
                  </div>
                  <p className="ext-preset-desc">{p.desc}</p>
                  <code className="ext-preset-cmd">
                    {[p.command, ...(p.args || [])].filter(Boolean).join(" ")}
                  </code>
                  <div style={{ display: "flex", justifyContent: "flex-end", marginTop: 4 }}>
                    <button
                      type="button"
                      className="btn primary xs"
                      onClick={() => handleApplyPreset(p)}
                    >
                      <Check size={12} />
                      <span>选用并配置</span>
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}

          {mode !== "presets" && parseError && activeInput.trim() && (
            <div className="sched-preview-box invalid">
              <div className="sched-preview-head">
                <AlertCircle size={13} />
                <span>{parseError}</span>
              </div>
            </div>
          )}

          {mode !== "presets" && parsedServers.length > 0 && (
            <div className="ext-preview-panel">
              <div className="ext-preview-head">
                <CheckCircle2 size={14} className="ext-preview-ok-icon" />
                <strong>已识别 {parsedServers.length} 个 MCP 服务，可直接导入</strong>
              </div>
              <div className="ext-preview-list">
                {parsedServers.map((srv) => {
                  const envCount = Object.keys(srv.env || {}).length;
                  const ep =
                    srv.transport === "http"
                      ? srv.url
                      : [srv.command, ...(srv.args || [])].filter(Boolean).join(" ");
                  return (
                    <div key={srv.name} className="ext-preview-item selected">
                      {srv.transport === "http" ? (
                        <Globe size={14} style={{ flexShrink: 0, marginTop: 2 }} />
                      ) : (
                        <Terminal size={14} style={{ flexShrink: 0, marginTop: 2 }} />
                      )}
                      <div className="ext-preview-item-body">
                        <div className="ext-preview-item-top">
                          <strong>{srv.name}</strong>
                          <span className="ext-badge mono">{srv.transport.toUpperCase()}</span>
                          {envCount > 0 && <span className="ext-badge muted">{envCount} 个环境变量</span>}
                        </div>
                        <code className="ext-preview-cmd">{ep}</code>
                      </div>
                    </div>
                  );
                })}
              </div>
            </div>
          )}

          {mode !== "presets" && (
            <div className="field">
              <span>同步写入以下引擎配置</span>
              <div className="ext-check-row">
                {MCP_TARGETS.map((eng) => {
                  const checked = targets.includes(eng.key);
                  return (
                    <label key={eng.key} className={`ext-check-chip ${checked ? "active" : ""}`}>
                      <input
                        type="checkbox"
                        checked={checked}
                        onChange={() => toggleTarget(eng.key)}
                      />
                      <span>{eng.label}</span>
                    </label>
                  );
                })}
              </div>
            </div>
          )}

          {submitError && (
            <div className="ext-banner err">
              <AlertCircle size={14} />
              <span>{submitError}</span>
            </div>
          )}

          <div className="modal-actions">
            <button type="button" className="btn ghost" disabled={importing} onClick={onClose}>
              取消
            </button>
            {mode !== "presets" && (
              <button
                type="button"
                className="btn primary"
                disabled={importing || parsedServers.length === 0}
                onClick={() => void handleImport()}
              >
                {importing ? <Loader2 size={14} className="spin" /> : <Download size={14} />}
                <span>
                  {importing
                    ? "导入同步中..."
                    : parsedServers.length > 1
                    ? `一键导入 ${parsedServers.length} 个服务`
                    : "导入并同步到引擎"}
                </span>
              </button>
            )}
          </div>
        </div>
      </div>
    </div>
  );
}
