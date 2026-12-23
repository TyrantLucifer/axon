import { useEffect, useMemo, useState } from "react";
import {
  Blocks,
  Check,
  Download,
  Edit3,
  FileCode2,
  FolderSync,
  Globe,
  Loader2,
  Plug,
  Plus,
  Power,
  RefreshCw,
  Search,
  Sparkles,
  Terminal,
  Trash2,
  X,
} from "lucide-react";
import type {
  MCPOverview,
  MCPServerItem,
  SkillDetail,
  SkillItem,
  SkillsOverview,
} from "../types";
import { SelectMenu } from "./SelectMenu";
import { MCPExternalInstallModal, SkillExternalInstallModal } from "./ExternalInstallModals";

type ExtTab = "skills" | "mcp";

const SKILL_ENGINE_TARGETS = [
  { key: "claude", label: "Claude" },
  { key: "codex", label: "Codex" },
  { key: "gemini", label: "Gemini" },
  { key: "agy", label: "Agy" },
  { key: "pi", label: "Pi" },
] as const;

const MCP_ENGINE_TARGETS = [
  { key: "claude", label: "Claude" },
  { key: "codex", label: "Codex" },
  { key: "gemini", label: "Gemini" },
  { key: "agy", label: "Agy" },
] as const;

const TARGET_LABEL: Record<string, string> = {
  axon: "Axon 统一库",
  agents: "Agents 共享",
  claude: "Claude",
  codex: "Codex",
  gemini: "Gemini",
  agy: "Antigravity",
  deepseek: "DeepSeek",
  dsh: "DeepSeek",
  pi: "Pi",
};

const TRANSPORT_OPTIONS = [
  { value: "stdio", label: "STDIO 本地命令", desc: "通过命令行子进程启动 MCP Server" },
  { value: "http", label: "HTTP / SSE 远程服务", desc: "连接远程或本机 HTTP MCP 端点" },
];

function formatEnvToText(env?: Record<string, string>): string {
  if (!env) return "";
  return Object.entries(env)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([k, v]) => `${k}=${v}`)
    .join("\n");
}

function parseEnvText(text: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const idx = line.indexOf("=");
    if (idx <= 0) continue;
    const k = line.slice(0, idx).trim();
    const v = line.slice(idx + 1).trim();
    if (k) out[k] = v;
  }
  return out;
}

function splitArgs(input: string): string[] {
  const out: string[] = [];
  let cur = "";
  let quote: "'" | '"' | null = null;
  for (let i = 0; i < input.length; i++) {
    const ch = input[i];
    if (quote) {
      if (ch === quote) {
        quote = null;
      } else {
        cur += ch;
      }
      continue;
    }
    if (ch === "'" || ch === '"') {
      quote = ch;
    } else if (/\s/.test(ch)) {
      if (cur) {
        out.push(cur);
        cur = "";
      }
    } else {
      cur += ch;
    }
  }
  if (cur) out.push(cur);
  return out;
}

function formatArgs(args?: string[]): string {
  if (!args || args.length === 0) return "";
  return args.map((a) => (/\s/.test(a) ? `"${a}"` : a)).join(" ");
}

export function ExtensionsPanel() {
  const [tab, setTab] = useState<ExtTab>("skills");
  const [loading, setLoading] = useState(true);
  const [skillsData, setSkillsData] = useState<SkillsOverview | null>(null);
  const [mcpData, setMcpData] = useState<MCPOverview | null>(null);

  const [skillFilter, setSkillFilter] = useState("all");
  const [skillQuery, setSkillQuery] = useState("");
  const [mcpQuery, setMcpQuery] = useState("");

  const [toast, setToast] = useState("");
  const [errorMsg, setErrorMsg] = useState("");
  const [busyKey, setBusyKey] = useState("");
  const [syncingAll, setSyncingAll] = useState(false);
  const [installingOneContext, setInstallingOneContext] = useState(false);
  const [confirmDeleteSkill, setConfirmDeleteSkill] = useState<string | null>(null);
  const [confirmDeleteMCP, setConfirmDeleteMCP] = useState<string | null>(null);

  // External Install Modals
  const [skillInstallOpen, setSkillInstallOpen] = useState(false);
  const [mcpInstallOpen, setMcpInstallOpen] = useState(false);

  // Skill Modal state
  const [skillModalOpen, setSkillModalOpen] = useState(false);
  const [skillEditing, setSkillEditing] = useState<SkillDetail | null>(null);
  const [skillName, setSkillName] = useState("");
  const [skillDesc, setSkillDesc] = useState("");
  const [skillContent, setSkillContent] = useState("");
  const [skillTargets, setSkillTargets] = useState<string[]>(["claude", "codex", "gemini", "agy", "pi"]);
  const [savingSkill, setSavingSkill] = useState(false);

  // MCP Modal state
  const [mcpModalOpen, setMcpModalOpen] = useState(false);
  const [mcpIsEdit, setMcpIsEdit] = useState(false);
  const [mcpName, setMcpName] = useState("");
  const [mcpTransport, setMcpTransport] = useState<"stdio" | "http">("stdio");
  const [mcpCommand, setMcpCommand] = useState("");
  const [mcpArgsText, setMcpArgsText] = useState("");
  const [mcpUrl, setMcpUrl] = useState("");
  const [mcpEnvText, setMcpEnvText] = useState("");
  const [mcpEnabled, setMcpEnabled] = useState(true);
  const [mcpTargets, setMcpTargets] = useState<Record<string, boolean>>({
    claude: true,
    codex: true,
    gemini: true,
    agy: true,
  });
  const [savingMCP, setSavingMCP] = useState(false);

  const showToast = (msg: string) => {
    setErrorMsg("");
    setToast(msg);
    window.setTimeout(() => setToast((cur) => (cur === msg ? "" : cur)), 3600);
  };

  const loadAll = async () => {
    setLoading(true);
    try {
      const [sRes, mRes] = await Promise.all([
        fetch("/api/v1/extensions/skills"),
        fetch("/api/v1/extensions/mcp"),
      ]);
      if (sRes.ok) {
        setSkillsData((await sRes.json()) as SkillsOverview);
      }
      if (mRes.ok) {
        setMcpData((await mRes.json()) as MCPOverview);
      }
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    void loadAll();
  }, []);

  const filteredSkills = useMemo(() => {
    const list = skillsData?.skills ?? [];
    const q = skillQuery.trim().toLowerCase();
    return list.filter((sk) => {
      if (skillFilter !== "all" && !sk.targets?.[skillFilter]) return false;
      if (!q) return true;
      return (
        sk.name.toLowerCase().includes(q) ||
        (sk.description || "").toLowerCase().includes(q) ||
        (sk.source_target || "").toLowerCase().includes(q)
      );
    });
  }, [skillsData, skillFilter, skillQuery]);

  const filteredMCP = useMemo(() => {
    const list = mcpData?.servers ?? [];
    const q = mcpQuery.trim().toLowerCase();
    if (!q) return list;
    return list.filter(
      (srv) =>
        srv.name.toLowerCase().includes(q) ||
        (srv.command || "").toLowerCase().includes(q) ||
        (srv.url || "").toLowerCase().includes(q) ||
        (srv.args || []).join(" ").toLowerCase().includes(q)
    );
  }, [mcpData, mcpQuery]);

  const oneContextServer = useMemo(
    () => (mcpData?.servers ?? []).find((s) => s.name === "axon-onecontext"),
    [mcpData]
  );

  const handleToggleSkillTarget = async (sk: SkillItem, target: string) => {
    const enabled = !Boolean(sk.targets?.[target]);
    const key = `skill:${sk.name}:${target}`;
    setBusyKey(key);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/extensions/skills/toggle", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ name: sk.name, target, enabled }),
      });
      const data = await res.json();
      if (!res.ok) {
        setErrorMsg(data.error || "切换技能目标失败");
        return;
      }
      setSkillsData(data as SkillsOverview);
      showToast(
        enabled
          ? `已将「${sk.name}」启用到 ${TARGET_LABEL[target] || target}`
          : `已从 ${TARGET_LABEL[target] || target} 停用「${sk.name}」`
      );
    } finally {
      setBusyKey("");
    }
  };

  const handleSyncAllSkills = async () => {
    setSyncingAll(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/extensions/skills/sync", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ targets: ["claude", "codex", "gemini", "agy", "pi"] }),
      });
      const data = await res.json();
      if (!res.ok) {
        setErrorMsg(data.error || "批量同步失败");
        return;
      }
      if (data.overview) {
        setSkillsData(data.overview as SkillsOverview);
      } else {
        await loadAll();
      }
      const counts = Object.entries((data.results || {}) as Record<string, number>)
        .map(([k, n]) => `${TARGET_LABEL[k] || k} +${n}`)
        .join(" · ");
      showToast(counts ? `全部技能已同步完成（${counts}）` : "全部技能已同步至所有引擎");
    } finally {
      setSyncingAll(false);
    }
  };

  const openNewSkillModal = () => {
    setSkillEditing(null);
    setSkillName("");
    setSkillDesc("");
    setSkillContent(`# 技能说明\n\n当用户需要执行特定任务时，按以下步骤处理：\n\n1. 先阅读相关上下文与文件。\n2. 给出清晰、可验证的执行结果。\n`);
    setSkillTargets(["claude", "codex", "gemini", "agy", "pi"]);
    setSkillModalOpen(true);
  };

  const openEditSkillModal = async (sk: SkillItem) => {
    setBusyKey(`open:${sk.name}`);
    setErrorMsg("");
    try {
      const res = await fetch(`/api/v1/extensions/skills/${encodeURIComponent(sk.name)}`);
      const data = await res.json();
      if (!res.ok) {
        setErrorMsg(data.error || "读取 Skill 详情失败");
        return;
      }
      const det = data as SkillDetail;
      setSkillEditing(det);
      setSkillName(det.name);
      setSkillDesc(det.description || "");
      setSkillContent(det.content || "");
      setSkillTargets(
        SKILL_ENGINE_TARGETS.filter((t) => Boolean(det.targets?.[t.key])).map((t) => t.key)
      );
      setSkillModalOpen(true);
    } finally {
      setBusyKey("");
    }
  };

  const handleSaveSkill = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!skillName.trim()) {
      setErrorMsg("请填写 Skill 标识（仅支持字母、数字、点、下划线、短横线）");
      return;
    }
    setSavingSkill(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/extensions/skills", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          name: skillName.trim(),
          description: skillDesc.trim(),
          content: skillContent,
          targets: skillTargets,
        }),
      });
      const data = await res.json();
      if (!res.ok) {
        setErrorMsg(data.error || "保存 Skill 失败");
        return;
      }
      setSkillModalOpen(false);
      await loadAll();
      showToast(`Skill「${skillName.trim()}」已保存并分发到所选引擎`);
    } finally {
      setSavingSkill(false);
    }
  };

  const handleDeleteSkill = async (name: string) => {
    setBusyKey(`del-skill:${name}`);
    setErrorMsg("");
    try {
      const res = await fetch(`/api/v1/extensions/skills/${encodeURIComponent(name)}`, {
        method: "DELETE",
      });
      const data = await res.json();
      if (!res.ok) {
        setErrorMsg(data.error || "删除 Skill 失败");
        return;
      }
      setSkillsData(data as SkillsOverview);
      setConfirmDeleteSkill(null);
      showToast(`已删除托管 Skill「${name}」`);
    } finally {
      setBusyKey("");
    }
  };

  const openNewMCPModal = () => {
    setMcpIsEdit(false);
    setMcpName("");
    setMcpTransport("stdio");
    setMcpCommand("npx");
    setMcpArgsText("");
    setMcpUrl("");
    setMcpEnvText("");
    setMcpEnabled(true);
    setMcpTargets({ claude: true, codex: true, gemini: true, agy: true });
    setMcpModalOpen(true);
  };

  const openEditMCPModal = (srv: MCPServerItem) => {
    setMcpIsEdit(true);
    setMcpName(srv.name);
    setMcpTransport(srv.transport === "http" ? "http" : "stdio");
    setMcpCommand(srv.command || "");
    setMcpArgsText(formatArgs(srv.args));
    setMcpUrl(srv.url || "");
    setMcpEnvText(formatEnvToText(srv.env));
    setMcpEnabled(srv.enabled);
    setMcpTargets({
      claude: Boolean(srv.targets?.claude),
      codex: Boolean(srv.targets?.codex),
      gemini: Boolean(srv.targets?.gemini),
      agy: Boolean(srv.targets?.agy),
    });
    setMcpModalOpen(true);
  };

  const handleSaveMCP = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!mcpName.trim()) {
      setErrorMsg("请填写 MCP 服务名称");
      return;
    }
    setSavingMCP(true);
    setErrorMsg("");
    try {
      const payload: MCPServerItem = {
        name: mcpName.trim(),
        transport: mcpTransport,
        command: mcpTransport === "stdio" ? mcpCommand.trim() : "",
        args: mcpTransport === "stdio" ? splitArgs(mcpArgsText) : [],
        url: mcpTransport === "http" ? mcpUrl.trim() : "",
        env: parseEnvText(mcpEnvText),
        enabled: mcpEnabled,
        managed: true,
        targets: mcpTargets,
      };
      const res = await fetch("/api/v1/extensions/mcp", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      const data = await res.json();
      if (!res.ok) {
        setErrorMsg(data.error || "保存 MCP 服务失败");
        return;
      }
      setMcpData(data as MCPOverview);
      setMcpModalOpen(false);
      showToast(`MCP 服务「${payload.name}」已保存并同步到目标引擎配置`);
    } finally {
      setSavingMCP(false);
    }
  };

  const handleQuickUpdateMCP = async (srv: MCPServerItem, patch: Partial<MCPServerItem>, msg: string) => {
    setBusyKey(`mcp:${srv.name}`);
    setErrorMsg("");
    try {
      const next: MCPServerItem = {
        ...srv,
        ...patch,
        targets: patch.targets ?? { ...(srv.targets || {}) },
      };
      const res = await fetch("/api/v1/extensions/mcp", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(next),
      });
      const data = await res.json();
      if (!res.ok) {
        setErrorMsg(data.error || "更新 MCP 状态失败");
        return;
      }
      setMcpData(data as MCPOverview);
      showToast(msg);
    } finally {
      setBusyKey("");
    }
  };

  const handleDeleteMCP = async (name: string) => {
    setBusyKey(`del-mcp:${name}`);
    setErrorMsg("");
    try {
      const res = await fetch(`/api/v1/extensions/mcp/${encodeURIComponent(name)}`, {
        method: "DELETE",
      });
      const data = await res.json();
      if (!res.ok) {
        setErrorMsg(data.error || "删除 MCP 服务失败");
        return;
      }
      setMcpData(data as MCPOverview);
      setConfirmDeleteMCP(null);
      showToast(`已移除 MCP 服务「${name}」`);
    } finally {
      setBusyKey("");
    }
  };

  const handleInstallOneContext = async () => {
    setInstallingOneContext(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/extensions/mcp/install-onecontext", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ targets: ["claude", "codex", "gemini", "agy"] }),
      });
      const data = await res.json();
      if (!res.ok) {
        setErrorMsg(data.error || "接入 OneContext MCP 失败");
        return;
      }
      setMcpData(data as MCPOverview);
      showToast("OneContext MCP 已自动写入 Claude / Codex / Gemini / Antigravity 配置");
    } finally {
      setInstallingOneContext(false);
    }
  };

  const skillCount = skillsData?.skills?.length ?? 0;
  const mcpCount = mcpData?.servers?.length ?? 0;

  return (
    <div className="page-scroll">
      <div className="page-container">
        <header className="feishu-header">
          <div>
            <h2>扩展管理 · Skills &amp; MCP</h2>
            <p>
              统一管理云端全部智能体（Claude / Codex / Gemini / Antigravity / Pi）的技能库与 MCP 工具服务，一处维护、跨引擎原子同步。
            </p>
          </div>
          <div className="ext-header-right">
            <div className="ext-seg" role="tablist" aria-label="扩展类型">
              <button
                type="button"
                role="tab"
                aria-selected={tab === "skills"}
                className={`ext-seg-btn ${tab === "skills" ? "active" : ""}`}
                onClick={() => setTab("skills")}
              >
                <Sparkles size={14} />
                <span>Skills 技能</span>
                <em className="ext-seg-count">{skillCount}</em>
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={tab === "mcp"}
                className={`ext-seg-btn ${tab === "mcp" ? "active" : ""}`}
                onClick={() => setTab("mcp")}
              >
                <Plug size={14} />
                <span>MCP 服务</span>
                <em className="ext-seg-count">{mcpCount}</em>
              </button>
            </div>
            <button
              type="button"
              className="btn ghost sm"
              disabled={loading}
              onClick={() => void loadAll()}
              title="重新扫描云端磁盘目录与配置文件"
            >
              <RefreshCw size={14} className={loading ? "spin" : ""} />
              <span>刷新</span>
            </button>
          </div>
        </header>

        {toast && (
          <div className="ext-banner ok">
            <Check size={14} />
            <span>{toast}</span>
          </div>
        )}
        {errorMsg && (
          <div className="ext-banner err">
            <span>{errorMsg}</span>
            <button type="button" className="icon-btn" onClick={() => setErrorMsg("")}>
              <X size={13} />
            </button>
          </div>
        )}

        {tab === "skills" ? (
          <div className="ext-section">
            {/* 目标目录概览与筛选 */}
            <div className="ext-target-strip">
              <button
                type="button"
                className={`ext-target-pill ${skillFilter === "all" ? "active" : ""}`}
                onClick={() => setSkillFilter("all")}
              >
                <span>全部技能</span>
                <span className="ext-pill-num">{skillCount}</span>
              </button>
              {(skillsData?.targets ?? []).map((t) => (
                <button
                  key={t.key}
                  type="button"
                  className={`ext-target-pill ${skillFilter === t.key ? "active" : ""}`}
                  onClick={() => setSkillFilter(t.key)}
                  title={`目录：${t.dir}`}
                >
                  <span className={`ext-dot t-${t.key}`} />
                  <span>{t.label}</span>
                  <span className="ext-pill-num">{t.count}</span>
                </button>
              ))}
            </div>

            {/* 工具条 */}
            <div className="ext-toolbar">
              <div className="search-input-wrap ext-search">
                <Search size={14} className="search-icon" />
                <input
                  className="input search-input sm"
                  placeholder="按技能名称、描述或来源目录搜索..."
                  value={skillQuery}
                  onChange={(e) => setSkillQuery(e.target.value)}
                />
              </div>
              <div className="ext-toolbar-actions">
                <button
                  type="button"
                  className="btn ghost sm"
                  disabled={syncingAll || skillCount === 0}
                  onClick={() => void handleSyncAllSkills()}
                  title="通过软链接将已发现的技能一键同步到 Claude / Codex / Gemini / Antigravity / Pi 目录（不覆盖已有文件）"
                >
                  {syncingAll ? <Loader2 size={14} className="spin" /> : <FolderSync size={14} />}
                  <span>同步到全部引擎</span>
                </button>
                <button
                  type="button"
                  className="btn primary sm"
                  onClick={() => setSkillInstallOpen(true)}
                  title="从 GitHub / Git 仓库、npx skills add、URL 或本地 ZIP 外部安装 Skill"
                >
                  <Download size={14} />
                  <span>外部安装 Skill</span>
                </button>
                <button type="button" className="btn ghost sm" onClick={openNewSkillModal}>
                  <Plus size={14} />
                  <span>新建 Skill</span>
                </button>
              </div>
            </div>

            {/* Skill 列表 */}
            {loading && !skillsData ? (
              <div className="empty-card">
                <Loader2 size={22} className="spin" />
                <p>正在扫描云端技能目录...</p>
              </div>
            ) : filteredSkills.length === 0 ? (
              <div className="empty-card">
                <Blocks size={26} />
                <h3>未找到匹配的 Skill</h3>
                <p>可切换顶部引擎筛选，或点击右上角「新建 Skill」创建跨引擎共享技能。</p>
              </div>
            ) : (
              <div className="ext-list">
                {filteredSkills.map((sk) => {
                  const confirming = confirmDeleteSkill === sk.name;
                  return (
                    <div key={sk.name} className="ext-row">
                      <div className="ext-row-main">
                        <div className="ext-row-head">
                          <FileCode2 size={14} className="ext-row-icon" />
                          <span className="ext-row-name" title={sk.source_path}>
                            {sk.name}
                          </span>
                          {sk.managed ? (
                            <span className="ext-badge managed">Axon 托管</span>
                          ) : (
                            <span className="ext-badge source" title={sk.source_path}>
                              来源：{TARGET_LABEL[sk.source_target] || sk.source_target}
                            </span>
                          )}
                        </div>
                        <div className="ext-row-desc" title={sk.description || sk.source_path}>
                          {sk.description || sk.source_path}
                        </div>
                      </div>

                      <div className="ext-row-right">
                        <div className="ext-engine-matrix" aria-label="引擎启用开关">
                          {SKILL_ENGINE_TARGETS.map((eng) => {
                            const active = Boolean(sk.targets?.[eng.key]);
                            const toggling = busyKey === `skill:${sk.name}:${eng.key}`;
                            return (
                              <button
                                key={eng.key}
                                type="button"
                                className={`ext-eng-toggle ${active ? "on" : "off"} t-${eng.key}`}
                                disabled={toggling}
                                title={
                                  active
                                    ? `已在 ${eng.label} 生效，点击停用（仅移除软链）`
                                    : `点击软链启用到 ${eng.label}`
                                }
                                onClick={() => void handleToggleSkillTarget(sk, eng.key)}
                              >
                                {toggling ? <Loader2 size={10} className="spin" /> : active ? <Check size={10} /> : null}
                                <span>{eng.label}</span>
                              </button>
                            );
                          })}
                        </div>

                        <div className="ext-row-ops">
                          <button
                            type="button"
                            className="btn ghost xs"
                            disabled={busyKey === `open:${sk.name}`}
                            onClick={() => void openEditSkillModal(sk)}
                          >
                            <Edit3 size={12} />
                            <span>{sk.managed ? "编辑" : "查看"}</span>
                          </button>
                          {sk.managed &&
                            (confirming ? (
                              <span className="ext-inline-confirm">
                                <button
                                  type="button"
                                  className="btn danger xs"
                                  disabled={busyKey === `del-skill:${sk.name}`}
                                  onClick={() => void handleDeleteSkill(sk.name)}
                                >
                                  确认
                                </button>
                                <button
                                  type="button"
                                  className="btn ghost xs"
                                  onClick={() => setConfirmDeleteSkill(null)}
                                >
                                  取消
                                </button>
                              </span>
                            ) : (
                              <button
                                type="button"
                                className="icon-btn"
                                title="删除此托管 Skill 及全部引擎软链"
                                onClick={() => setConfirmDeleteSkill(sk.name)}
                              >
                                <Trash2 size={13} />
                              </button>
                            ))}
                        </div>
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        ) : (
          <div className="ext-section">
            {/* OneContext MCP 推荐横幅 */}
            <section className="ext-highlight-card">
              <div className="ext-highlight-main">
                <div className="ext-highlight-title">
                  <Sparkles size={16} />
                  <span>OneContext 跨模型共享记忆 MCP（axon-onecontext）</span>
                  {oneContextServer && oneContextServer.enabled ? (
                    <span className="ext-badge ok">已接入</span>
                  ) : (
                    <span className="ext-badge muted">未接入</span>
                  )}
                </div>
                <p>
                  让 Claude / Codex / Gemini / Antigravity 直接读写 Axon 的共享记忆库与项目背景；命令：
                  <code>{mcpData?.onecontext_binary || "axon"} mcp-serve</code>
                </p>
              </div>
              <button
                type="button"
                className="btn primary sm"
                disabled={installingOneContext}
                onClick={() => void handleInstallOneContext()}
              >
                {installingOneContext ? <Loader2 size={14} className="spin" /> : <Plug size={14} />}
                <span>{oneContextServer ? "重新同步到全部引擎" : "一键接入全部引擎"}</span>
              </button>
            </section>

            {/* MCP 配置文件分布 */}
            <div className="ext-mcp-targets">
              {(mcpData?.targets ?? []).map((t) => (
                <div key={t.key} className="ext-mcp-target-card" title={t.config_path}>
                  <div className="ext-mcp-target-top">
                    <span className={`ext-dot t-${t.key}`} />
                    <strong>{t.label}</strong>
                    <span className="ext-pill-num">{t.count} 个服务</span>
                  </div>
                  <div className="ext-mcp-target-path">{t.config_path}</div>
                </div>
              ))}
            </div>

            {/* MCP 工具条 */}
            <div className="ext-toolbar">
              <div className="search-input-wrap ext-search">
                <Search size={14} className="search-icon" />
                <input
                  className="input search-input sm"
                  placeholder="搜索 MCP 服务名称、命令或远程地址..."
                  value={mcpQuery}
                  onChange={(e) => setMcpQuery(e.target.value)}
                />
              </div>
              <div className="ext-toolbar-actions">
                <button
                  type="button"
                  className="btn primary sm"
                  onClick={() => setMcpInstallOpen(true)}
                  title="通过粘贴 MCP JSON、npx/uvx 包名命令、远程 URL 或精选模板外部安装 MCP"
                >
                  <Download size={14} />
                  <span>外部安装 MCP</span>
                </button>
                <button type="button" className="btn ghost sm" onClick={openNewMCPModal}>
                  <Plus size={14} />
                  <span>手动新建</span>
                </button>
              </div>
            </div>

            {/* MCP 列表 */}
            {loading && !mcpData ? (
              <div className="empty-card">
                <Loader2 size={22} className="spin" />
                <p>正在读取云端 MCP 配置...</p>
              </div>
            ) : filteredMCP.length === 0 ? (
              <div className="empty-card">
                <Plug size={26} />
                <h3>暂无 MCP 服务</h3>
                <p>点击上方「一键接入全部引擎」启用 OneContext，或点击「新增 MCP 服务」添加自定义工具。</p>
              </div>
            ) : (
              <div className="ext-list">
                {filteredMCP.map((srv) => {
                  const envKeys = Object.keys(srv.env || {});
                  const confirming = confirmDeleteMCP === srv.name;
                  const busy = busyKey === `mcp:${srv.name}` || busyKey === `del-mcp:${srv.name}`;
                  const endpoint =
                    srv.transport === "http"
                      ? srv.url || "(未配置 URL)"
                      : [srv.command, ...(srv.args || [])].filter(Boolean).join(" ");
                  return (
                    <div key={srv.name} className={`ext-row ${srv.enabled ? "" : "is-disabled"}`}>
                      <div className="ext-row-main">
                        <div className="ext-row-head">
                          {srv.transport === "http" ? (
                            <Globe size={14} className="ext-row-icon" />
                          ) : (
                            <Terminal size={14} className="ext-row-icon" />
                          )}
                          <span className="ext-row-name">{srv.name}</span>
                          <span className="ext-badge mono">{srv.transport === "http" ? "HTTP" : "STDIO"}</span>
                          {!srv.enabled && <span className="ext-badge muted">已停用</span>}
                          {envKeys.length > 0 && (
                            <span className="ext-badge source" title={`环境变量：${envKeys.join(", ")}`}>
                              ENV ×{envKeys.length}
                            </span>
                          )}
                        </div>
                        <div className="ext-row-cmd" title={endpoint}>
                          {endpoint}
                        </div>
                      </div>

                      <div className="ext-row-right">
                        <div className="ext-engine-matrix" aria-label="同步引擎">
                          {MCP_ENGINE_TARGETS.map((eng) => {
                            const active = Boolean(srv.targets?.[eng.key]);
                            return (
                              <button
                                key={eng.key}
                                type="button"
                                className={`ext-eng-toggle ${active ? "on" : "off"} t-${eng.key}`}
                                disabled={busy}
                                title={
                                  active
                                    ? `已写入 ${eng.label} 配置，点击取消同步`
                                    : `点击同步写入 ${eng.label} 配置文件`
                                }
                                onClick={() => {
                                  const nextTargets = { ...(srv.targets || {}), [eng.key]: !active };
                                  void handleQuickUpdateMCP(
                                    srv,
                                    { targets: nextTargets },
                                    !active
                                      ? `已将 MCP「${srv.name}」写入 ${eng.label}`
                                      : `已从 ${eng.label} 移除 MCP「${srv.name}」`
                                  );
                                }}
                              >
                                {active ? <Check size={10} /> : null}
                                <span>{eng.label}</span>
                              </button>
                            );
                          })}
                        </div>

                        <div className="ext-row-ops">
                          <button
                            type="button"
                            className={`icon-btn ${srv.enabled ? "ext-power-on" : ""}`}
                            disabled={busy}
                            title={srv.enabled ? "停用该 MCP 服务（从各引擎配置移除但保留定义）" : "启用该 MCP 服务"}
                            onClick={() =>
                              void handleQuickUpdateMCP(
                                srv,
                                { enabled: !srv.enabled },
                                !srv.enabled ? `已启用 MCP「${srv.name}」` : `已停用 MCP「${srv.name}」`
                              )
                            }
                          >
                            <Power size={13} />
                          </button>
                          <button
                            type="button"
                            className="btn ghost xs"
                            disabled={busy}
                            onClick={() => openEditMCPModal(srv)}
                          >
                            <Edit3 size={12} />
                            <span>编辑</span>
                          </button>
                          {confirming ? (
                            <span className="ext-inline-confirm">
                              <button
                                type="button"
                                className="btn danger xs"
                                disabled={busy}
                                onClick={() => void handleDeleteMCP(srv.name)}
                              >
                                确认
                              </button>
                              <button
                                type="button"
                                className="btn ghost xs"
                                onClick={() => setConfirmDeleteMCP(null)}
                              >
                                取消
                              </button>
                            </span>
                          ) : (
                            <button
                              type="button"
                              className="icon-btn"
                              title="从 Axon 及所有引擎配置中删除此 MCP"
                              onClick={() => setConfirmDeleteMCP(srv.name)}
                            >
                              <Trash2 size={13} />
                            </button>
                          )}
                        </div>
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        )}
      </div>

      {/* Skill 新建 / 编辑弹窗 */}
      {skillModalOpen && (
        <div className="modal-backdrop" onClick={() => setSkillModalOpen(false)}>
          <div className="modal-card modal-wide" onClick={(e) => e.stopPropagation()}>
            <div className="modal-header">
              <div style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
                <FileCode2 size={17} style={{ color: "var(--accent)" }} />
                <h3>{skillEditing ? `Skill · ${skillEditing.name}` : "新建共享 Skill"}</h3>
              </div>
              <button type="button" className="icon-btn" onClick={() => setSkillModalOpen(false)}>
                <X size={16} />
              </button>
            </div>

            <form className="modal-form" onSubmit={(e) => void handleSaveSkill(e)}>
              {skillEditing && !skillEditing.managed && (
                <div className="ext-modal-note">
                  当前技能来自外部目录 <code>{skillEditing.source_path}</code>；点击保存后会复制到 Axon 统一库（
                  <code>~/.axon/skills/{skillEditing.name}</code>）并同步到下方勾选的引擎。
                </div>
              )}

              <div className="ext-form-grid">
                <label className="field">
                  <span>技能标识（目录名）</span>
                  <input
                    className="input"
                    placeholder="例如：go-code-review"
                    value={skillName}
                    disabled={Boolean(skillEditing)}
                    onChange={(e) => setSkillName(e.target.value)}
                  />
                </label>
                <label className="field">
                  <span>一句话简介（写入 frontmatter description）</span>
                  <input
                    className="input"
                    placeholder="简要说明何时触发该技能"
                    value={skillDesc}
                    onChange={(e) => setSkillDesc(e.target.value)}
                  />
                </label>
              </div>

              <div className="field">
                <span>自动分发到以下引擎（软链接至各自 skills 目录）</span>
                <div className="ext-check-row">
                  {SKILL_ENGINE_TARGETS.map((eng) => {
                    const checked = skillTargets.includes(eng.key);
                    return (
                      <label key={eng.key} className={`ext-check-chip ${checked ? "active" : ""}`}>
                        <input
                          type="checkbox"
                          checked={checked}
                          onChange={(e) => {
                            if (e.target.checked) {
                              setSkillTargets((prev) => Array.from(new Set([...prev, eng.key])));
                            } else {
                              setSkillTargets((prev) => prev.filter((k) => k !== eng.key));
                            }
                          }}
                        />
                        <span>{eng.label}</span>
                      </label>
                    );
                  })}
                </div>
              </div>

              <label className="field">
                <span>SKILL.md 正文内容</span>
                <textarea
                  className="textarea ext-code-textarea"
                  rows={12}
                  value={skillContent}
                  onChange={(e) => setSkillContent(e.target.value)}
                  placeholder="支持标准 SKILL.md（含 YAML frontmatter 或纯 Markdown 正文）..."
                />
              </label>

              <div className="modal-actions">
                <button type="button" className="btn ghost" onClick={() => setSkillModalOpen(false)}>
                  取消
                </button>
                <button type="submit" className="btn primary" disabled={savingSkill}>
                  {savingSkill ? "保存中..." : "保存并同步"}
                </button>
              </div>
            </form>
          </div>
        </div>
      )}

      {/* MCP 新建 / 编辑弹窗 */}
      {mcpModalOpen && (
        <div className="modal-backdrop" onClick={() => setMcpModalOpen(false)}>
          <div className="modal-card modal-wide" onClick={(e) => e.stopPropagation()}>
            <div className="modal-header">
              <div style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
                <Plug size={17} style={{ color: "var(--accent)" }} />
                <h3>{mcpIsEdit ? `编辑 MCP · ${mcpName}` : "新增 MCP 服务"}</h3>
              </div>
              <button type="button" className="icon-btn" onClick={() => setMcpModalOpen(false)}>
                <X size={16} />
              </button>
            </div>

            <form className="modal-form" onSubmit={(e) => void handleSaveMCP(e)}>
              <div className="ext-form-grid">
                <label className="field">
                  <span>服务名称（唯一标识）</span>
                  <input
                    className="input"
                    placeholder="例如：github、postgres、axon-onecontext"
                    value={mcpName}
                    disabled={mcpIsEdit}
                    onChange={(e) => setMcpName(e.target.value)}
                  />
                </label>

                <div className="field">
                  <span>传输协议</span>
                  <SelectMenu
                    value={mcpTransport}
                    options={TRANSPORT_OPTIONS}
                    menuTitle="选择 MCP 传输协议"
                    onChange={(v) => setMcpTransport(v === "http" ? "http" : "stdio")}
                  />
                </div>
              </div>

              {mcpTransport === "stdio" ? (
                <div className="ext-form-grid">
                  <label className="field">
                    <span>启动命令（Command）</span>
                    <input
                      className="input"
                      placeholder="例如：npx / uvx / /usr/local/bin/my-mcp"
                      value={mcpCommand}
                      onChange={(e) => setMcpCommand(e.target.value)}
                    />
                  </label>
                  <label className="field">
                    <span>命令参数（Args，空格分隔）</span>
                    <input
                      className="input"
                      placeholder="例如：-y @modelcontextprotocol/server-filesystem /path"
                      value={mcpArgsText}
                      onChange={(e) => setMcpArgsText(e.target.value)}
                    />
                  </label>
                </div>
              ) : (
                <label className="field">
                  <span>服务端点 URL</span>
                  <input
                    className="input"
                    placeholder="https://example.com/mcp"
                    value={mcpUrl}
                    onChange={(e) => setMcpUrl(e.target.value)}
                  />
                </label>
              )}

              <label className="field">
                <span>环境变量（可选，每行一个 KEY=VALUE）</span>
                <textarea
                  className="textarea ext-code-textarea"
                  rows={3}
                  value={mcpEnvText}
                  onChange={(e) => setMcpEnvText(e.target.value)}
                  placeholder={"GITHUB_TOKEN=ghp_xxx\nLOG_LEVEL=info"}
                />
              </label>

              <div className="ext-form-grid">
                <div className="field">
                  <span>同步写入以下引擎配置（保留原有其他配置段）</span>
                  <div className="ext-check-row">
                    {MCP_ENGINE_TARGETS.map((eng) => {
                      const checked = Boolean(mcpTargets[eng.key]);
                      return (
                        <label key={eng.key} className={`ext-check-chip ${checked ? "active" : ""}`}>
                          <input
                            type="checkbox"
                            checked={checked}
                            onChange={(e) =>
                              setMcpTargets((prev) => ({ ...prev, [eng.key]: e.target.checked }))
                            }
                          />
                          <span>{eng.label}</span>
                        </label>
                      );
                    })}
                  </div>
                </div>

                <div className="field">
                  <span>服务状态</span>
                  <label className={`ext-check-chip ${mcpEnabled ? "active" : ""}`} style={{ width: "fit-content" }}>
                    <input
                      type="checkbox"
                      checked={mcpEnabled}
                      onChange={(e) => setMcpEnabled(e.target.checked)}
                    />
                    <span>{mcpEnabled ? "已启用（生效中）" : "已停用（仅保留定义）"}</span>
                  </label>
                </div>
              </div>

              <div className="modal-actions">
                <button type="button" className="btn ghost" onClick={() => setMcpModalOpen(false)}>
                  取消
                </button>
                <button type="submit" className="btn primary" disabled={savingMCP}>
                  {savingMCP ? "同步中..." : "保存并同步"}
                </button>
              </div>
            </form>
          </div>
        </div>
      )}
      {skillInstallOpen && (
        <SkillExternalInstallModal
          onClose={() => setSkillInstallOpen(false)}
          onInstalled={(installed, overview) => {
            setSkillsData(overview);
            setSkillInstallOpen(false);
            showToast(`已成功安装 ${installed.length} 个 Skill（${installed.join("、")}）并同步到目标引擎`);
          }}
        />
      )}

      {mcpInstallOpen && (
        <MCPExternalInstallModal
          onClose={() => setMcpInstallOpen(false)}
          onImported={(imported, overview) => {
            setMcpData(overview);
            setMcpInstallOpen(false);
            showToast(`已成功导入 ${imported.length} 个 MCP 服务（${imported.join("、")}）并同步到目标引擎`);
          }}
        />
      )}
    </div>
  );
}
