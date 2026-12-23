import { useCallback, useEffect, useMemo, useState } from "react";
import {
  Brain,
  CheckCircle2,
  Cpu,
  FileJson,
  GitBranch,
  Loader2,
  MessageSquarePlus,
  Pencil,
  Plus,
  RotateCcw,
  Save,
  Shield,
  Sparkles,
  Trash2,
  Users,
  X,
} from "lucide-react";
import { SelectMenu } from "./SelectMenu";
import type { AgentPreset, Project, SuperRoutingConfig, SuperRoutingRule, WorkerInfo } from "../types";

interface Props {
  workers: WorkerInfo[];
  projects: Project[];
  onLaunchPreset: (preset: AgentPreset, projectId?: string) => void;
  onPresetsChanged?: (presets: AgentPreset[]) => void;
}

const AVATAR_CHOICES = ["🔍", "🚨", "🏗️", "✍️", "⚡", "🛡️", "🧪", "📊", "🤖", "🧠"];

const PERM_LABEL: Record<string, { text: string; cls: string }> = {
  readonly: { text: "只读审查", cls: "readonly" },
  no_push: { text: "禁止 Push", cls: "nopush" },
  full: { text: "完整读写", cls: "full" },
};

const WORKER_LABELS: Record<string, string> = {
  claude: "Claude Code",
  codex: "Codex",
  gemini: "Gemini CLI",
  agy: "Antigravity",
  deepseek: "DeepSeek Harness",
  pi: "Pi",
};

interface DraftForm {
  id: string;
  name: string;
  aliasesText: string;
  avatar: string;
  description: string;
  worker: string;
  model: string;
  thinking_level: string;
  permission_mode: string;
  skillsText: string;
  default_project_id: string;
  default_repo_path: string;
  system_prompt: string;
  isNew: boolean;
}

export function AgentsPanel({ workers, projects, onLaunchPreset, onPresetsChanged }: Props) {
  const [presets, setPresets] = useState<AgentPreset[]>([]);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [resetting, setResetting] = useState(false);
  const [launchProjectId, setLaunchProjectId] = useState("");
  const [draft, setDraft] = useState<DraftForm | null>(null);
  const [routingCfg, setRoutingCfg] = useState<SuperRoutingConfig | null>(null);
  const [routingLoading, setRoutingLoading] = useState(true);
  const [routingSaving, setRoutingSaving] = useState(false);
  const [routingResetting, setRoutingResetting] = useState(false);
  const [routingDirty, setRoutingDirty] = useState(false);
  const [toast, setToast] = useState("");
  const [errorMsg, setErrorMsg] = useState("");

  const loadRoutingConfig = useCallback(async () => {
    setRoutingLoading(true);
    try {
      const res = await fetch("/api/v1/super/routing");
      if (!res.ok) return;
      const cfg = (await res.json()) as SuperRoutingConfig;
      setRoutingCfg(cfg);
      setRoutingDirty(false);
    } finally {
      setRoutingLoading(false);
    }
  }, []);

  const notify = (msg: string) => {
    setErrorMsg("");
    setToast(msg);
    window.setTimeout(() => setToast((cur) => (cur === msg ? "" : cur)), 4200);
  };

  const loadPresets = useCallback(async () => {
    setLoading(true);
    try {
      const res = await fetch("/api/v1/agents");
      if (!res.ok) return;
      const data = (await res.json()) as { agents?: AgentPreset[] };
      const list = data.agents ?? [];
      setPresets(list);
      onPresetsChanged?.(list);
    } finally {
      setLoading(false);
    }
  }, [onPresetsChanged]);

  useEffect(() => {
    void loadPresets();
    void loadRoutingConfig();
  }, [loadPresets, loadRoutingConfig]);

  const workerOptions = useMemo(() => {
    const seen = new Set<string>();
    const opts: { value: string; label: string; desc?: string }[] = [];
    for (const w of workers) {
      if (!w.name || seen.has(w.name)) continue;
      seen.add(w.name);
      opts.push({
        value: w.name,
        label: WORKER_LABELS[w.name] || w.name,
        desc: w.default_model ? `默认：${w.default_model}` : "已挂载",
      });
    }
    if (opts.length === 0) {
      opts.push({ value: "pi", label: "Pi" });
    }
    return opts;
  }, [workers]);

  const projectOptions = useMemo(
    () => [
      { value: "", label: "临时会话（不绑定项目）", desc: "直接开启干净会话" },
      ...projects.map((p) => ({
        value: p.id,
        label: p.name,
        desc: p.repo_path || "无代码目录",
      })),
    ],
    [projects]
  );

  const getModelOptionsForWorker = useCallback(
    (workerName: string) => {
      const w = workers.find((x) => x.name === workerName);
      return [
        {
          value: "",
          label: w?.default_model ? `跟随引擎默认 (${w.default_model})` : "跟随引擎默认模型",
          desc: "不指定时自动采用该引擎默认模型",
        },
        ...(w?.models ?? []).map((m) => ({
          value: m.id,
          label: m.label || m.id,
          desc: m.provider ? `${m.provider} · ${m.id}` : m.id,
        })),
      ];
    },
    [workers]
  );

  const thinkingOptions = useMemo(
    () => [
      { value: "off", label: "关闭 (off)", desc: "极速响应" },
      { value: "low", label: "轻量 (low)", desc: "低延迟日常整理" },
      { value: "medium", label: "均衡 (medium)", desc: "常规推理" },
      { value: "high", label: "深度 (high)", desc: "推荐：复杂编排与根因分析" },
      { value: "max", label: "极致 (max)", desc: "最高推理深度" },
    ],
    []
  );

  const presetBindingOptions = useMemo(
    () => [
      { value: "", label: "不绑定预设（自由路由）", desc: "直接使用目标引擎与模型" },
      ...presets.map((p) => ({
        value: p.id,
        label: `${p.avatar || "🤖"} ${p.name}`,
        desc: `@${p.id}`,
      })),
    ],
    [presets]
  );

  const updateRouting = (updater: (prev: SuperRoutingConfig) => SuperRoutingConfig) => {
    setRoutingCfg((prev) => (prev ? updater(prev) : prev));
    setRoutingDirty(true);
  };

  const updateRoutingRule = (idx: number, patch: Partial<SuperRoutingRule>) => {
    updateRouting((prev) => ({
      ...prev,
      rules: prev.rules.map((r, i) => (i === idx ? { ...r, ...patch } : r)),
    }));
  };

  const addRoutingRule = () => {
    updateRouting((prev) => ({
      ...prev,
      rules: [
        ...prev.rules,
        {
          id: `rule_${Date.now().toString(36)}`,
          name: "自定义场景",
          match: "描述匹配的任务关键词或场景类型",
          worker: "codex",
          model: "",
          thinking_level: "high",
          preset_id: "",
          enabled: true,
        },
      ],
    }));
  };

  const removeRoutingRule = (idx: number) => {
    updateRouting((prev) => ({
      ...prev,
      rules: prev.rules.filter((_, i) => i !== idx),
    }));
  };

  const handleSaveRouting = async () => {
    if (!routingCfg) return;
    setRoutingSaving(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/super/routing", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ ...routingCfg, apply_to_brain: true }),
      });
      if (!res.ok) {
        const txt = await res.text();
        setErrorMsg(`保存智能路由失败：${txt || res.status}`);
        return;
      }
      const saved = (await res.json()) as SuperRoutingConfig;
      setRoutingCfg(saved);
      setRoutingDirty(false);
      notify(
        `已保存并生效：中枢主脑已切换为 ${WORKER_LABELS[saved.brain_worker] || saved.brain_worker}${saved.brain_model ? ` · ${saved.brain_model}` : ""}`
      );
    } finally {
      setRoutingSaving(false);
    }
  };

  const handleResetRouting = async () => {
    setRoutingResetting(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/super/routing/reset", { method: "POST" });
      if (!res.ok) {
        setErrorMsg(`恢复默认路由失败 (HTTP ${res.status})`);
        return;
      }
      const saved = (await res.json()) as SuperRoutingConfig;
      setRoutingCfg(saved);
      setRoutingDirty(false);
      notify(
        `已恢复推荐 SOTA 主脑（${WORKER_LABELS[saved.brain_worker] || saved.brain_worker}${saved.brain_model ? ` · ${saved.brain_model}` : ""}）与分层路由策略`
      );
    } finally {
      setRoutingResetting(false);
    }
  };

  const draftModelOptions = useMemo(() => {
    if (!draft) return [];
    return getModelOptionsForWorker(draft.worker);
  }, [draft, getModelOptionsForWorker]);

  const openNewModal = () => {
    setDraft({
      id: "",
      name: "",
      aliasesText: "",
      avatar: "🤖",
      description: "",
      worker: workers[0]?.name || "pi",
      model: "",
      thinking_level: "medium",
      permission_mode: "full",
      skillsText: "",
      default_project_id: "",
      default_repo_path: "",
      system_prompt: "",
      isNew: true,
    });
  };

  const openEditModal = (p: AgentPreset) => {
    setDraft({
      id: p.id,
      name: p.name,
      aliasesText: (p.aliases ?? []).join(", "),
      avatar: p.avatar || "🤖",
      description: p.description || "",
      worker: p.worker || workers[0]?.name || "pi",
      model: p.model || "",
      thinking_level: p.thinking_level || "",
      permission_mode: p.permission_mode || "full",
      skillsText: (p.skills ?? []).join(", "),
      default_project_id: p.default_project_id || "",
      default_repo_path: p.default_repo_path || "",
      system_prompt: p.system_prompt || "",
      isNew: false,
    });
  };

  const handleSave = async () => {
    if (!draft) return;
    setSaving(true);
    setErrorMsg("");
    try {
      const payload: AgentPreset = {
        id: draft.id.trim(),
        name: draft.name.trim(),
        aliases: draft.aliasesText
          .split(/[,，\s]+/)
          .map((s) => s.trim())
          .filter(Boolean),
        avatar: draft.avatar || "🤖",
        description: draft.description.trim(),
        worker: draft.worker,
        model: draft.model.trim() || undefined,
        thinking_level: draft.thinking_level || undefined,
        permission_mode: draft.permission_mode || "full",
        skills: draft.skillsText
          .split(/[,，\s]+/)
          .map((s) => s.trim())
          .filter(Boolean),
        default_project_id: draft.default_project_id.trim() || undefined,
        default_repo_path: draft.default_repo_path.trim() || undefined,
        system_prompt: draft.system_prompt.trim(),
      };
      const url = draft.isNew
        ? "/api/v1/agents"
        : `/api/v1/agents/${encodeURIComponent(draft.id)}`;
      const res = await fetch(url, {
        method: draft.isNew ? "POST" : "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      const data = (await res.json().catch(() => ({}))) as AgentPreset & { error?: string };
      if (!res.ok) {
        setErrorMsg(data.error || `保存专家预设失败 (HTTP ${res.status})`);
        return;
      }
      setDraft(null);
      notify(`已保存专家预设「${data.name}」（~/.axon/agents/${data.id}.json）`);
      await loadPresets();
    } catch (err) {
      setErrorMsg(`保存异常：${String(err)}`);
    } finally {
      setSaving(false);
    }
  };

  const handleDelete = async (p: AgentPreset) => {
    if (!window.confirm(`确认删除专家预设「${p.name}」(${p.id}.json) 吗？`)) return;
    setErrorMsg("");
    const res = await fetch(`/api/v1/agents/${encodeURIComponent(p.id)}`, { method: "DELETE" });
    if (!res.ok) {
      setErrorMsg(`删除失败 (HTTP ${res.status})`);
      return;
    }
    notify(`已删除专家预设「${p.name}」`);
    await loadPresets();
  };

  const handleResetBuiltins = async () => {
    setResetting(true);
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/agents/reset-builtins", { method: "POST" });
      if (!res.ok) {
        setErrorMsg(`重置失败 (HTTP ${res.status})`);
        return;
      }
      notify("已恢复 4 个内置专家预设模板");
      await loadPresets();
    } finally {
      setResetting(false);
    }
  };

  return (
    <div className="page-scroll">
      <div className="page-container">
        <header className="feishu-header">
          <div>
            <h2>声明式专家角色（Agent Presets）</h2>
            <p>
              按岗位雇专家：每个角色以标准 JSON 存储在 <code>~/.axon/agents/*.json</code>，支持飞书首句{" "}
              <code>@review</code> / <code>@triage</code> 召唤，或在任意对话内 <code>/delegate @别名 子任务</code> 并发委派。
            </p>
          </div>
          <div className="agents-head-actions">
            <button
              type="button"
              className="btn ghost sm"
              disabled={resetting}
              onClick={() => void handleResetBuiltins()}
              title="恢复默认内置的 4 个专家角色模板"
            >
              {resetting ? <Loader2 size={13} className="spin" /> : <RotateCcw size={13} />}
              <span>恢复内置</span>
            </button>
            <button type="button" className="btn primary sm" onClick={openNewModal}>
              <Plus size={14} />
              <span>新建专家</span>
            </button>
          </div>
        </header>

        {(toast || errorMsg) && (
          <div className="engines-banners">
            {toast && (
              <div className="feishu-toast">
                <CheckCircle2 size={14} />
                <span>{toast}</span>
              </div>
            )}
            {errorMsg && <div className="engines-error">{errorMsg}</div>}
          </div>
        )}

        <section className="routing-policy-card">
          <div className="routing-policy-head">
            <div className="routing-policy-title-wrap">
              <div className="routing-policy-icon">
                <Brain size={16} />
              </div>
              <div>
                <h3>中枢主脑与智能路由策略（Axon Core）</h3>
                <p>
                  为主脑单独配置 SOTA 编排模型与分层路由规则；保存后立即热切主脑引擎，并同步编译进{" "}
                  <code>~/.axon/router/ROUTER.md</code> 实时指导派活。
                </p>
              </div>
            </div>
            <div className="routing-policy-actions">
              <button
                type="button"
                className="btn ghost sm"
                disabled={routingResetting || routingLoading}
                onClick={() => void handleResetRouting()}
                title="恢复推荐的 Gemini / Agy 主脑 + Codex / Claude 排障编码 + Pi / DeepSeek 轻量默认矩阵"
              >
                {routingResetting ? <Loader2 size={13} className="spin" /> : <RotateCcw size={13} />}
                <span>恢复推荐</span>
              </button>
              <button
                type="button"
                className="btn primary sm"
                disabled={routingSaving || routingLoading || !routingCfg}
                onClick={() => void handleSaveRouting()}
              >
                {routingSaving ? <Loader2 size={13} className="spin" /> : <Save size={13} />}
                <span>{routingDirty ? "保存并生效 *" : "保存并生效"}</span>
              </button>
            </div>
          </div>

          {routingLoading || !routingCfg ? (
            <div className="routing-policy-loading">
              <Loader2 size={15} className="spin" />
              <span>正在加载中枢主脑与路由策略...</span>
            </div>
          ) : (
            <>
              <div className="routing-brain-grid">
                <div className="routing-field">
                  <label>中枢主脑专属引擎</label>
                  <SelectMenu
                    value={routingCfg.brain_worker}
                    options={workerOptions}
                    menuTitle="选择中枢主脑引擎"
                    onChange={(v) =>
                      updateRouting((prev) => ({
                        ...prev,
                        brain_worker: v,
                        brain_model: "",
                      }))
                    }
                  />
                </div>
                <div className="routing-field">
                  <label>主脑指定模型</label>
                  <SelectMenu
                    value={routingCfg.brain_model || ""}
                    options={getModelOptionsForWorker(routingCfg.brain_worker)}
                    menuTitle="选择主脑模型"
                    onChange={(v) => updateRouting((prev) => ({ ...prev, brain_model: v }))}
                  />
                </div>
                <div className="routing-field">
                  <label>主脑思考强度</label>
                  <SelectMenu
                    value={routingCfg.brain_thinking || "high"}
                    options={thinkingOptions}
                    menuTitle="选择思考强度"
                    onChange={(v) => updateRouting((prev) => ({ ...prev, brain_thinking: v }))}
                  />
                </div>
              </div>

              <div className="routing-rules-section">
                <div className="routing-rules-head">
                  <span className="routing-rules-label">
                    <GitBranch size={13} />
                    <span>子任务动态路由规则矩阵（{routingCfg.rules.filter((r) => r.enabled).length}/{routingCfg.rules.length} 启用）</span>
                  </span>
                  <button type="button" className="btn ghost xs" onClick={addRoutingRule}>
                    <Plus size={12} />
                    <span>新增规则</span>
                  </button>
                </div>

                <div className="routing-rules-list">
                  {routingCfg.rules.map((rule, idx) => (
                    <div key={rule.id || idx} className={`routing-rule-row ${rule.enabled ? "" : "is-disabled"}`}>
                      <div className="routing-rule-top">
                        <label className="routing-rule-toggle" title={rule.enabled ? "已启用" : "已停用"}>
                          <input
                            type="checkbox"
                            checked={rule.enabled}
                            onChange={(e) => updateRoutingRule(idx, { enabled: e.target.checked })}
                          />
                        </label>
                        <input
                          className="input sm routing-rule-name"
                          value={rule.name}
                          placeholder="场景名称（如：线上排障与根因深挖）"
                          onChange={(e) => updateRoutingRule(idx, { name: e.target.value })}
                        />
                        <input
                          className="input sm routing-rule-match"
                          value={rule.match}
                          placeholder="适用任务特征与关键词"
                          onChange={(e) => updateRoutingRule(idx, { match: e.target.value })}
                        />
                        <button
                          type="button"
                          className="icon-btn xs danger"
                          title="删除该条路由规则"
                          onClick={() => removeRoutingRule(idx)}
                        >
                          <Trash2 size={13} />
                        </button>
                      </div>
                      <div className="routing-rule-targets">
                        <div className="routing-target-col">
                          <span>目标引擎</span>
                          <SelectMenu
                            value={rule.worker}
                            options={workerOptions}
                            menuTitle="选择目标引擎"
                            onChange={(v) => updateRoutingRule(idx, { worker: v, model: "" })}
                          />
                        </div>
                        <div className="routing-target-col">
                          <span>指定模型</span>
                          <SelectMenu
                            value={rule.model || ""}
                            options={getModelOptionsForWorker(rule.worker)}
                            menuTitle="选择目标模型"
                            onChange={(v) => updateRoutingRule(idx, { model: v })}
                          />
                        </div>
                        <div className="routing-target-col">
                          <span>思考强度</span>
                          <SelectMenu
                            value={rule.thinking_level || "high"}
                            options={thinkingOptions}
                            menuTitle="选择思考强度"
                            onChange={(v) => updateRoutingRule(idx, { thinking_level: v })}
                          />
                        </div>
                        <div className="routing-target-col">
                          <span>绑定专家预设</span>
                          <SelectMenu
                            value={rule.preset_id || ""}
                            options={presetBindingOptions}
                            menuTitle="选择绑定专家预设（可选）"
                            onChange={(v) => updateRoutingRule(idx, { preset_id: v })}
                          />
                        </div>
                      </div>
                    </div>
                  ))}
                </div>

                <div className="routing-custom-policy">
                  <label>补充自然语言路由偏好（可选）</label>
                  <textarea
                    className="textarea sm"
                    rows={2}
                    placeholder="例如：遇到 P0 生产故障或涉及资金/核心链路代码改动，一律优先走 codex/gpt-5.4、claude/claude-sonnet-4-5 或 agy；日常单次状态查询走 pi 或 deepseek 提速。"
                    value={routingCfg.custom_policy || ""}
                    onChange={(e) => updateRouting((prev) => ({ ...prev, custom_policy: e.target.value }))}
                  />
                </div>
              </div>
            </>
          )}
        </section>

        <section className="agents-launch-bar">
          <div className="agents-launch-hint">
            <Users size={15} />
            <span>点击任意专家卡片「直接开聊」，将以该专家的专属模型、权限红线与技能配置启动新会话：</span>
          </div>
          <div className="agents-launch-proj">
            <SelectMenu
              value={launchProjectId}
              options={projectOptions}
              menuTitle="选择新会话所属项目（可选）"
              onChange={setLaunchProjectId}
            />
          </div>
        </section>

        {loading && presets.length === 0 ? (
          <div className="empty-card">
            <Loader2 size={20} className="spin" />
            <p>正在读取 ~/.axon/agents/*.json ...</p>
          </div>
        ) : presets.length === 0 ? (
          <div className="empty-card">
            <Users size={24} />
            <p>暂无专家预设，点击右上角「新建专家」或「恢复内置」即可开始。</p>
          </div>
        ) : (
          <div className="agents-grid">
            {presets.map((p) => {
              const perm = PERM_LABEL[p.permission_mode || "full"] || PERM_LABEL.full;
              return (
                <article key={p.id} className="agent-preset-card">
                  <div className="agent-card-top">
                    <div className="agent-avatar-box">{p.avatar || "🤖"}</div>
                    <div className="agent-card-head-text">
                      <div className="agent-card-name-row">
                        <strong>{p.name}</strong>
                        <span className={`agent-perm-pill ${perm.cls}`}>
                          <Shield size={10} />
                          {perm.text}
                        </span>
                      </div>
                      <div className="agent-alias-row">
                        <code className="agent-alias-chip">@{p.id}</code>
                        {(p.aliases ?? []).map((a) => (
                          <code key={a} className="agent-alias-chip subtle">
                            @{a}
                          </code>
                        ))}
                      </div>
                    </div>
                  </div>

                  {p.description && <p className="agent-card-desc">{p.description}</p>}

                  <div className="agent-card-meta">
                    <span className="agent-meta-pill">
                      <Cpu size={11} />
                      {WORKER_LABELS[p.worker] || p.worker}
                      {p.model ? ` · ${p.model}` : ""}
                      {p.thinking_level ? ` · 思考:${p.thinking_level}` : ""}
                    </span>
                    {(() => {
                      const boundProj = p.default_project_id
                        ? projects.find((pr) => pr.id === p.default_project_id)
                        : undefined;
                      const repoLabel =
                        boundProj?.name ||
                        (p.default_repo_path
                          ? p.default_repo_path.replace(/\/+$/, "").split("/").pop() || p.default_repo_path
                          : p.id === "rsi"
                            ? "自动定位 Axon 仓库"
                            : "");
                      if (!repoLabel) return null;
                      return (
                        <span className="agent-meta-pill" title={p.default_repo_path || boundProj?.repo_path || "默认目标工作区"}>
                          <GitBranch size={10} />
                          {repoLabel}
                        </span>
                      );
                    })()}
                    {(p.skills ?? []).map((sk) => (
                      <span key={sk} className="agent-meta-pill skill">
                        <Sparkles size={10} />
                        {sk}
                      </span>
                    ))}
                  </div>

                  {p.system_prompt && (
                    <pre className="agent-prompt-preview">{p.system_prompt}</pre>
                  )}

                  <div className="agent-card-footer">
                    <span className="agent-file-hint" title={p.file_path || `~/.axon/agents/${p.id}.json`}>
                      <FileJson size={11} />
                      <span>{p.id}.json</span>
                    </span>
                    <div className="agent-card-actions">
                      <button
                        type="button"
                        className="btn ghost xs"
                        onClick={() => openEditModal(p)}
                        title="编辑专家配置"
                      >
                        <Pencil size={12} />
                        <span>编辑</span>
                      </button>
                      <button
                        type="button"
                        className="btn ghost xs"
                        onClick={() => void handleDelete(p)}
                        title="删除该专家预设"
                      >
                        <Trash2 size={12} />
                      </button>
                      <button
                        type="button"
                        className="btn primary xs"
                        onClick={() => onLaunchPreset(p, launchProjectId || undefined)}
                      >
                        <MessageSquarePlus size={12} />
                        <span>直接开聊</span>
                      </button>
                    </div>
                  </div>
                </article>
              );
            })}
          </div>
        )}
      </div>

      {/* Create / Edit Specialist Modal */}
      {draft && (
        <div className="modal-backdrop" onClick={() => !saving && setDraft(null)}>
          <div className="modal-card agent-modal" onClick={(e) => e.stopPropagation()}>
            <div className="modal-head">
              <h3>{draft.isNew ? "新建专家角色" : `编辑专家：${draft.name}`}</h3>
              <button
                type="button"
                className="icon-btn xs"
                onClick={() => !saving && setDraft(null)}
              >
                <X size={15} />
              </button>
            </div>

            <div className="agent-form">
              <div className="agent-avatar-picker">
                <span className="utility-field-label">角色图标</span>
                <div className="agent-avatar-row">
                  {AVATAR_CHOICES.map((em) => (
                    <button
                      key={em}
                      type="button"
                      className={`agent-avatar-opt ${draft.avatar === em ? "active" : ""}`}
                      onClick={() => setDraft({ ...draft, avatar: em })}
                    >
                      {em}
                    </button>
                  ))}
                </div>
              </div>

              <div className="sched-form-row two-col">
                <div className="utility-field">
                  <span className="utility-field-label">专家名称 *</span>
                  <input
                    className="input"
                    placeholder="例如：MR 严格审查官"
                    value={draft.name}
                    onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                  />
                </div>
                <div className="utility-field">
                  <span className="utility-field-label">唯一标识 ID（文件名）*</span>
                  <input
                    className="input mono"
                    placeholder="例如：mr-reviewer"
                    disabled={!draft.isNew}
                    value={draft.id}
                    onChange={(e) => setDraft({ ...draft, id: e.target.value })}
                  />
                </div>
              </div>

              <div className="sched-form-row two-col">
                <div className="utility-field">
                  <span className="utility-field-label">快捷别名（逗号分隔，用于 @别名 召唤）</span>
                  <input
                    className="input mono"
                    placeholder="例如：review, mr"
                    value={draft.aliasesText}
                    onChange={(e) => setDraft({ ...draft, aliasesText: e.target.value })}
                  />
                </div>
                <div className="utility-field">
                  <span className="utility-field-label">权限策略</span>
                  <SelectMenu
                    value={draft.permission_mode}
                    options={[
                      { value: "readonly", label: "只读审查 (readonly)", desc: "禁止改文件、禁止 commit/push" },
                      { value: "no_push", label: "禁止推送 (no_push)", desc: "允许本地修改跑测试，禁止 git push" },
                      { value: "full", label: "完整读写 (full)", desc: "常规完整开发权限" },
                    ]}
                    menuTitle="选择该专家的权限红线"
                    onChange={(v) => setDraft({ ...draft, permission_mode: v })}
                  />
                </div>
              </div>

              <div className="sched-form-row three-col">
                <div className="utility-field">
                  <span className="utility-field-label">绑定引擎</span>
                  <SelectMenu
                    value={draft.worker}
                    options={workerOptions}
                    menuTitle="选择专家默认引擎"
                    onChange={(v) => setDraft({ ...draft, worker: v, model: "" })}
                  />
                </div>
                <div className="utility-field">
                  <span className="utility-field-label">指定模型</span>
                  <SelectMenu
                    value={draft.model}
                    options={draftModelOptions}
                    menuTitle="选择专家绑定模型（留空跟随引擎默认）"
                    onChange={(v) => setDraft({ ...draft, model: v })}
                  />
                </div>
                <div className="utility-field">
                  <span className="utility-field-label">思考强度</span>
                  <SelectMenu
                    value={draft.thinking_level || ""}
                    options={[
                      { value: "", label: "跟随默认" },
                      { value: "off", label: "关闭 (off)" },
                      { value: "low", label: "低 (low)" },
                      { value: "medium", label: "中 (medium)" },
                      { value: "high", label: "高 (high)" },
                    ]}
                    menuTitle="选择思考强度"
                    onChange={(v) => setDraft({ ...draft, thinking_level: v })}
                  />
                </div>
              </div>

              <div className="sched-form-row two-col">
                <div className="utility-field">
                  <span className="utility-field-label">一句话定位</span>
                  <input
                    className="input"
                    placeholder="简述该专家的职责范围..."
                    value={draft.description}
                    onChange={(e) => setDraft({ ...draft, description: e.target.value })}
                  />
                </div>
                <div className="utility-field">
                  <span className="utility-field-label">优先加载 Skills（逗号分隔，可选）</span>
                  <input
                    className="input mono"
                    placeholder="例如：incident-triage, code-review"
                    value={draft.skillsText}
                    onChange={(e) => setDraft({ ...draft, skillsText: e.target.value })}
                  />
                </div>
              </div>

              <div className="sched-form-row two-col">
                <div className="utility-field">
                  <span className="utility-field-label">默认项目空间（留空则继承发起会话仓库）</span>
                  <SelectMenu
                    value={draft.default_project_id}
                    options={[
                      { value: "", label: "跟随发起会话（默认）", desc: "在哪个仓库喊它就落到哪个仓库" },
                      ...projects.map((pr) => ({
                        value: pr.id,
                        label: pr.name,
                        desc: pr.repo_path || undefined,
                      })),
                    ]}
                    menuTitle="选择该专家默认落盘的项目空间"
                    onChange={(v) => setDraft({ ...draft, default_project_id: v })}
                  />
                </div>
                <div className="utility-field">
                  <span className="utility-field-label">默认仓库路径（未选项目时生效）</span>
                  <input
                    className="input mono"
                    placeholder="例如：~/projects/axon（留空跟随会话）"
                    value={draft.default_repo_path}
                    onChange={(e) => setDraft({ ...draft, default_repo_path: e.target.value })}
                  />
                </div>
              </div>

              <div className="utility-field">
                <span className="utility-field-label">角色系统提示词（System Prompt）</span>
                <textarea
                  className="textarea"
                  rows={6}
                  placeholder="定义该专家的审查清单、排查顺序、输出格式或硬约束..."
                  value={draft.system_prompt}
                  onChange={(e) => setDraft({ ...draft, system_prompt: e.target.value })}
                />
              </div>
            </div>

            <div className="modal-foot">
              <button
                type="button"
                className="btn ghost"
                disabled={saving}
                onClick={() => setDraft(null)}
              >
                取消
              </button>
              <button
                type="button"
                className="btn primary"
                disabled={saving || !draft.name.trim() || (!draft.id.trim() && !draft.isNew)}
                onClick={() => void handleSave()}
              >
                {saving && <Loader2 size={13} className="spin" />}
                <span>保存写入 JSON</span>
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
