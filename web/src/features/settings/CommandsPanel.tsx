import { useCallback, useEffect, useMemo, useState } from "react";
import {
  AlertTriangle,
  BookOpen,
  CheckCircle2,
  Eye,
  FileText,
  Loader2,
  Pencil,
  Plus,
  RefreshCw,
  Search,
  Sparkles,
  Terminal,
  Trash2,
  X,
} from "lucide-react";
import { apiFetch } from "../../api/client";
import { SelectMenu } from "../../components/SelectMenu";
import type {
  AgentPreset,
  CustomCommandManifest,
  SkillsOverview,
  SlashCommandCatalogEntry,
  WorkerInfo,
} from "../../types";

interface CommandsPanelProps {
  workers: WorkerInfo[];
}

type DeliveryMode = "private" | "thread_confirm" | "thread_auto" | "bot_card";

interface CustomCommandDraft {
  isNew: boolean;
  name: string;
  aliasesText: string;
  summary: string;
  target: string;
  skill: string;
  needs_group_context: boolean;
  delivery: DeliveryMode;
  template: string;
}

const SLUG_RE = /^[a-z][a-z0-9_-]{0,31}$/;

const DELIVERY_OPTIONS: Array<{ value: DeliveryMode; label: string; desc: string }> = [
  {
    value: "private",
    label: "仅自己可见 (private)",
    desc: "默认最安全：结果仅发到你的私聊 / 工作台，绝不发进同事群",
  },
  {
    value: "thread_confirm",
    label: "私聊确认后回原话题 (thread_confirm)",
    desc: "生成回复后在私聊弹确认卡，点击同意后由 Bot 回复到原话题",
  },
  {
    value: "thread_auto",
    label: "直接回原话题 (thread_auto)",
    desc: "跳过确认卡，直接由 Bot 回复到触发指令对应的话题下",
  },
  {
    value: "bot_card",
    label: "Bot 隐私卡片回原话题 (bot_card)",
    desc: "在已拉机器人的群里以无按钮隐私流式卡片回复原话题",
  },
];

const DELIVERY_LABELS: Record<string, { label: string; cls: string }> = {
  private: { label: "仅私聊/工作台", cls: "is-private" },
  thread_confirm: { label: "确认后回话题", cls: "is-workspace" },
  thread_auto: { label: "直发回话题", cls: "is-inplace" },
  bot_card: { label: "Bot 隐私卡片", cls: "is-workspace" },
};

const SCENE_CHEAT_SHEET: Array<{
  scene: string;
  syntax: string;
  desc: string;
}> = [
  {
    scene: "同事群 · /a 快捷指令",
    syntax: "/a <内容>",
    desc: "带当前上下文交给 LLM（有 Bot 群 0.1s 弹无按钮隐私 Bot 卡片，无 Bot 群通过个人 OAuth 搜索捕捉并私密回执）",
  },
  {
    scene: "同事群（有 Bot）· 隐私卡片",
    syntax: "@Axon <内容>",
    desc: "0.1s 弹出无按钮隐私 Bot 流式卡片（自动隐藏控制按钮、Token 与工具细节）",
  },
  {
    scene: "任意群 · 私密主脑",
    syntax: "/super 或 /a? <内容>",
    desc: "携带群上下文私密交给中央主脑（Axon Core），结果强制仅发你私聊/工作台，绝不回群",
  },
  {
    scene: "私聊 / 工作台 · 总控卡",
    syntax: "/menu",
    desc: "常用：/super /new /fork /stop /engine /todo /memo /send；更多：/tasks /diff /cron /workspace /history /case",
  },
];

const QUICK_TEMPLATES: Array<{
  label: string;
  desc: string;
  draft: Omit<CustomCommandDraft, "isNew">;
}> = [
  {
    label: "群话题总结",
    desc: "读取当前群/话题上下文并输出结论与待办",
    draft: {
      name: "summary",
      aliasesText: "总结",
      summary: "总结当前话题要点与待办",
      target: "",
      skill: "",
      needs_group_context: true,
      delivery: "thread_auto",
      template:
        "请结合下方群聊上下文与补充要求，直接输出：1) 核心结论（2-3 条）；2) 行动项与负责人。\n\n补充要求：{{args}}",
    },
  },
  {
    label: "私密故障复盘",
    desc: "结合群上下文生成复盘草稿，仅发私聊",
    draft: {
      name: "postmortem",
      aliasesText: "复盘",
      summary: "生成故障复盘草稿（私密）",
      target: "super",
      skill: "",
      needs_group_context: true,
      delivery: "private",
      template:
        "请根据上下文梳理：时间线、根因定位、影响范围与防复发措施。\n\n补充信息：{{args}}",
    },
  },
];

function formatTargetLabel(target: string | undefined, presets: AgentPreset[]): string {
  const t = (target || "").trim();
  if (!t) return "当前话题会话";
  if (t === "super") return "中央主脑 (Super)";
  if (t.startsWith("preset:")) {
    const id = t.slice("preset:".length);
    const p = presets.find((item) => item.id === id);
    return p ? `专家 ${p.avatar || "🤖"} ${p.name}` : `专家 @${id}`;
  }
  if (t.startsWith("worker:")) {
    return `引擎 ${t.slice("worker:".length)}`;
  }
  return t;
}

function normalizeDelivery(v: string | undefined): DeliveryMode {
  switch ((v || "").trim().toLowerCase()) {
    case "thread_confirm":
      return "thread_confirm";
    case "thread_auto":
      return "thread_auto";
    case "bot_card":
      return "bot_card";
    default:
      return "private";
  }
}

function formatMarkdownPreview(draft: CustomCommandDraft): string {
  const lines: string[] = ["---"];
  lines.push(`name: ${draft.name.trim().toLowerCase() || "<name>"}`);
  const aliases = draft.aliasesText
    .split(/[,，]/)
    .map((s) => s.trim().replace(/^\/+/, ""))
    .filter(Boolean);
  if (aliases.length > 0) {
    lines.push(`aliases: [${aliases.join(", ")}]`);
  }
  lines.push(`summary: ${draft.summary.trim() || `自定义命令 /${draft.name.trim() || "name"}`}`);
  if (draft.target.trim()) lines.push(`target: ${draft.target.trim()}`);
  if (draft.skill.trim()) lines.push(`skill: ${draft.skill.trim()}`);
  if (draft.needs_group_context) lines.push("needs_group_context: true");
  lines.push(`delivery: ${draft.delivery || "private"}`);
  lines.push("---");
  if (draft.template.trim()) {
    lines.push(draft.template.trim());
  }
  return lines.join("\n");
}

export function CommandsPanel({ workers }: CommandsPanelProps) {
  const [loading, setLoading] = useState(true);
  const [catalog, setCatalog] = useState<SlashCommandCatalogEntry[]>([]);
  const [customCommands, setCustomCommands] = useState<CustomCommandManifest[]>([]);
  const [customWarnings, setCustomWarnings] = useState<string[]>([]);
  const [presets, setPresets] = useState<AgentPreset[]>([]);
  const [skillNames, setSkillNames] = useState<string[]>([]);

  const [toast, setToast] = useState("");
  const [errorMsg, setErrorMsg] = useState("");
  const [catalogQuery, setCatalogQuery] = useState("");
  const [catalogKind, setCatalogKind] = useState<"all" | "builtin" | "custom">("all");

  const [draft, setDraft] = useState<CustomCommandDraft | null>(null);
  const [saving, setSaving] = useState(false);
  const [showPreview, setShowPreview] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState<string | null>(null);
  const [deletingName, setDeletingName] = useState<string | null>(null);

  const notify = (msg: string) => {
    setErrorMsg("");
    setToast(msg);
    window.setTimeout(() => setToast((cur) => (cur === msg ? "" : cur)), 4200);
  };

  const loadAll = useCallback(async () => {
    setLoading(true);
    setErrorMsg("");
    try {
      const [catRes, customRes, presetsRes, skillsRes] = await Promise.all([
        apiFetch<{ commands?: SlashCommandCatalogEntry[] }>("/api/v1/commands"),
        apiFetch<{ commands?: CustomCommandManifest[]; warnings?: string[] }>(
          "/api/v1/commands/custom"
        ),
        apiFetch<{ presets?: AgentPreset[] }>("/api/v1/agent-presets").catch(() => ({
          presets: [],
        })),
        apiFetch<SkillsOverview>("/api/v1/skills").catch(() => ({
          skills: [],
          sources: [],
        })),
      ]);
      setCatalog(catRes.commands ?? []);
      setCustomCommands(customRes.commands ?? []);
      setCustomWarnings(customRes.warnings ?? []);
      setPresets(presetsRes.presets ?? []);
      const names = Array.from(
        new Set(
          (skillsRes.skills ?? [])
            .map((s) => s.name?.trim())
            .filter((s): s is string => Boolean(s))
        )
      ).sort();
      setSkillNames(names);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "加载命令列表失败");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const targetOptions = useMemo(() => {
    const opts: Array<{ value: string; label: string; desc?: string }> = [
      { value: "", label: "当前话题会话（默认）", desc: "群内触发时自动建/复用隔离话题会话" },
      { value: "super", label: "中央主脑 (super)", desc: "交给 Axon Core（强制仅私密可见）" },
    ];
    for (const p of presets) {
      opts.push({
        value: `preset:${p.id}`,
        label: `专家 · ${p.avatar || "🤖"} ${p.name}`,
        desc: p.description || p.id,
      });
    }
    for (const w of workers) {
      if (!w.name) continue;
      opts.push({
        value: `worker:${w.name}`,
        label: `引擎 · ${w.name}`,
      });
    }
    return opts;
  }, [presets, workers]);

  const skillOptions = useMemo(() => {
    const opts: Array<{ value: string; label: string; desc?: string }> = [
      { value: "", label: "不绑定 Skill（纯模板提示词）" },
    ];
    for (const name of skillNames) {
      opts.push({ value: name, label: name });
    }
    return opts;
  }, [skillNames]);

  const filteredCatalog = useMemo(() => {
    const q = catalogQuery.trim().toLowerCase();
    return catalog.filter((entry) => {
      if (catalogKind === "builtin" && entry.is_custom) return false;
      if (catalogKind === "custom" && !entry.is_custom) return false;
      if (!q) return true;
      const hay = [
        entry.name,
        entry.summary,
        entry.group,
        ...(entry.aliases ?? []),
        ...(entry.bare_aliases ?? []),
      ]
        .join(" ")
        .toLowerCase();
      return hay.includes(q);
    });
  }, [catalog, catalogKind, catalogQuery]);

  const openNewDraft = (preset?: Omit<CustomCommandDraft, "isNew">) => {
    setShowPreview(false);
    setDraft(
      preset
        ? { isNew: true, ...preset }
        : {
            isNew: true,
            name: "",
            aliasesText: "",
            summary: "",
            target: "",
            skill: "",
            needs_group_context: true,
            delivery: "private",
            template: "请结合上下文完成以下任务：\n\n{{args}}",
          }
    );
  };

  const openEditDraft = (mf: CustomCommandManifest) => {
    setShowPreview(false);
    setDraft({
      isNew: false,
      name: mf.name,
      aliasesText: (mf.aliases ?? []).join(", "),
      summary: mf.summary || "",
      target: mf.target || "",
      skill: mf.skill || "",
      needs_group_context: Boolean(mf.needs_group_context),
      delivery: normalizeDelivery(mf.delivery),
      template: mf.template || "",
    });
  };

  const saveDraft = async () => {
    if (!draft) return;
    const slug = draft.name.trim().toLowerCase();
    if (!SLUG_RE.test(slug)) {
      setErrorMsg("命令名须以小写字母开头，仅含 a-z、0-9、_、-，最长 32 字符");
      return;
    }
    if (!draft.template.trim() && !draft.skill.trim()) {
      setErrorMsg("请至少填写提示词模板或绑定一个 Skill");
      return;
    }
    const aliases = draft.aliasesText
      .split(/[,，]/)
      .map((s) => s.trim().replace(/^\/+/, ""))
      .filter(Boolean);

    setSaving(true);
    setErrorMsg("");
    try {
      const payload: CustomCommandManifest = {
        name: slug,
        aliases,
        summary: draft.summary.trim() || `自定义命令 /${slug}`,
        target: draft.target.trim(),
        skill: draft.skill.trim(),
        needs_group_context: draft.needs_group_context,
        delivery: draft.target.trim() === "super" ? "private" : draft.delivery,
        template: draft.template.trim(),
      };
      await apiFetch("/api/v1/commands/custom", {
        method: "POST",
        body: JSON.stringify(payload),
      });
      setDraft(null);
      await loadAll();
      notify(`✅ 自定义命令 /${slug} 已保存并热重载（群内可通过 /a ${slug} 触发）`);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "保存失败");
    } finally {
      setSaving(false);
    }
  };

  const handleDelete = async (name: string) => {
    setDeletingName(name);
    setErrorMsg("");
    try {
      await apiFetch(`/api/v1/commands/custom/${encodeURIComponent(name)}`, {
        method: "DELETE",
      });
      setConfirmDelete(null);
      await loadAll();
      notify(`已删除自定义命令 /${name}`);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "删除失败");
    } finally {
      setDeletingName(null);
    }
  };

  return (
    <div className="cmd-panel">
      {toast && (
        <div className="cmd-banner is-success">
          <CheckCircle2 size={14} />
          <span>{toast}</span>
        </div>
      )}
      {errorMsg && (
        <div className="cmd-banner is-error">
          <AlertTriangle size={14} />
          <span>{errorMsg}</span>
        </div>
      )}

      {/* 1. Header & Unified Scene Cheat Sheet */}
      <section className="ax-card">
        <div className="cmd-section-head">
          <div className="cmd-section-intro">
            <div className="ax-card-title">
              <Terminal size={16} />
              <span>命令与 /a 快捷规则</span>
            </div>
            <p className="ax-card-desc">
              同事群统一使用 <code>/a</code>、<code>@Axon</code>、<code>/super</code>；私聊与工作台保留完整控制命令，自定义命令存储在 <code>~/.axon/commands/*.md</code>。
            </p>
          </div>
          <div className="cmd-head-actions">
            <button
              type="button"
              className="ax-btn ax-btn-sm"
              onClick={() => void loadAll()}
              disabled={loading}
            >
              <RefreshCw size={13} className={loading ? "spin" : ""} />
              <span>刷新</span>
            </button>
            <button
              type="button"
              className="ax-btn ax-btn-sm ax-btn-primary"
              onClick={() => openNewDraft()}
            >
              <Plus size={14} />
              <span>新建自定义命令</span>
            </button>
          </div>
        </div>

        <div className="cmd-subsection-label">
          <BookOpen size={14} />
          <span>全场景使用速览</span>
        </div>
        <div className="cmd-scene-grid">
          {SCENE_CHEAT_SHEET.map((item) => (
            <div key={item.scene} className="cmd-scene-card">
              <div className="cmd-scene-head">
                <strong className="cmd-scene-title">{item.scene}</strong>
                <code className="cmd-name-code">{item.syntax}</code>
              </div>
              <p className="cmd-scene-desc">{item.desc}</p>
            </div>
          ))}
        </div>
      </section>

      {/* 2. Custom Commands Manager */}
      <section className="ax-card">
        <div className="cmd-section-head">
          <div>
            <div className="ax-card-title">
              <Sparkles size={16} />
              <span>自定义命令</span>
              <span className="cmd-count-pill">{customCommands.length}</span>
            </div>
            <p className="ax-card-desc">
              私聊 / Web 直接敲 <code>/命令名</code>，同事群敲 <code>/a 命令名</code>。
            </p>
          </div>
        </div>

        {customWarnings.length > 0 && (
          <div className="cmd-warning-box">
            <div className="cmd-warning-title">
              <AlertTriangle size={14} />
              <span>检测到命令加载或命名冲突告警（共 {customWarnings.length} 条）</span>
            </div>
            <ul className="cmd-warning-list">
              {customWarnings.map((w, idx) => (
                <li key={idx}>{w}</li>
              ))}
            </ul>
          </div>
        )}

        <div className="cmd-quick-templates">
          {QUICK_TEMPLATES.map((tpl) => (
            <button
              key={tpl.label}
              type="button"
              className="cmd-quick-tpl-btn"
              onClick={() => openNewDraft(tpl.draft)}
            >
              <span className="cmd-quick-tpl-title">
                <Plus size={13} />
                <span>{tpl.label}</span>
              </span>
              <span className="cmd-quick-tpl-desc">{tpl.desc}</span>
            </button>
          ))}
        </div>

        {loading ? (
          <div className="cmd-empty-box">
            <Loader2 size={16} className="spin" />
            <span>正在加载命令列表...</span>
          </div>
        ) : customCommands.length === 0 ? (
          <div className="cmd-empty-box is-column">
            <span>暂无自定义命令。点上方模板或「新建自定义命令」即可创建。</span>
          </div>
        ) : (
          <div className="agents-grid cmd-custom-grid">
            {customCommands.map((mf) => {
              const del = normalizeDelivery(mf.delivery);
              const delMeta = DELIVERY_LABELS[del] ?? { label: del, cls: "is-private" };
              return (
                <article key={mf.name} className="agent-preset-card">
                  <div className="cmd-card-head">
                    <div className="cmd-card-title-row">
                      <code className="cmd-name-code">/{mf.name}</code>
                      <span className={`cmd-vis-pill ${delMeta.cls}`}>
                        {delMeta.label}
                      </span>
                      {mf.needs_group_context && (
                        <span className="agent-meta-pill">含群上下文</span>
                      )}
                    </div>
                    <div className="cmd-card-actions">
                      <button
                        type="button"
                        className="icon-btn"
                        onClick={() => openEditDraft(mf)}
                        title="编辑"
                      >
                        <Pencil size={13} />
                      </button>
                      {confirmDelete === mf.name ? (
                        <button
                          type="button"
                          className="ax-btn ax-btn-sm ax-btn-danger"
                          disabled={deletingName === mf.name}
                          onClick={() => void handleDelete(mf.name)}
                        >
                          {deletingName === mf.name ? "删除中..." : "确认删除"}
                        </button>
                      ) : (
                        <button
                          type="button"
                          className="icon-btn"
                          onClick={() => setConfirmDelete(mf.name)}
                          title="删除"
                        >
                          <Trash2 size={13} />
                        </button>
                      )}
                    </div>
                  </div>
                  {mf.summary && <p className="agent-card-desc">{mf.summary}</p>}
                  <div className="agent-card-meta">
                    <span className="agent-meta-pill">
                      目标: {formatTargetLabel(mf.target, presets)}
                    </span>
                    {mf.skill && (
                      <span className="agent-meta-pill skill">Skill: {mf.skill}</span>
                    )}
                    {(mf.aliases ?? []).map((a) => (
                      <code key={a} className="agent-alias-chip subtle">
                        /{a}
                      </code>
                    ))}
                  </div>
                  {mf.conflict_warning && (
                    <div className="cmd-inline-warn">
                      <AlertTriangle size={12} />
                      <span>{mf.conflict_warning}</span>
                    </div>
                  )}
                </article>
              );
            })}
          </div>
        )}
      </section>

      {/* 3. Loaded Command Catalog */}
      <section className="ax-card">
        <div className="cmd-section-head">
          <div className="ax-card-title">
            <FileText size={16} />
            <span>已加载斜杠命令</span>
            <span className="cmd-count-pill">{filteredCatalog.length}</span>
          </div>
          <div className="cmd-filter-controls">
            <div className="cmd-search-wrap">
              <Search size={13} className="cmd-search-icon" />
              <input
                type="text"
                className="input sm cmd-search-input"
                placeholder="筛选命令..."
                value={catalogQuery}
                onChange={(e) => setCatalogQuery(e.target.value)}
              />
            </div>
            <div className="ax-segmented" role="tablist" aria-label="命令来源筛选">
              {(
                [
                  { id: "all", label: "全部" },
                  { id: "builtin", label: "内置" },
                  { id: "custom", label: "自定义" },
                ] as const
              ).map((k) => (
                <button
                  key={k.id}
                  type="button"
                  role="tab"
                  aria-selected={catalogKind === k.id}
                  className={`ax-segmented-btn ${catalogKind === k.id ? "is-active" : ""}`}
                  onClick={() => setCatalogKind(k.id)}
                >
                  {k.label}
                </button>
              ))}
            </div>
          </div>
        </div>

        {filteredCatalog.length === 0 ? (
          <div className="cmd-empty-box">
            <span>没有匹配的命令。</span>
          </div>
        ) : (
          <div className="cmd-catalog-list">
            {filteredCatalog.map((entry) => (
              <div key={entry.name} className="cmd-catalog-row">
                <div className="cmd-catalog-main">
                  <div className="cmd-catalog-title-row">
                    <code className="cmd-name-code">/{entry.name}</code>
                    <span className={`cmd-origin-tag ${entry.is_custom ? "is-custom" : ""}`}>
                      {entry.is_custom ? "自定义" : "内置"}
                    </span>
                    {(entry.aliases ?? []).map((a) => (
                      <code key={a} className="agent-alias-chip subtle">
                        /{a}
                      </code>
                    ))}
                  </div>
                  <div className="cmd-catalog-summary">{entry.summary}</div>
                  {entry.usage && (
                    <div className="cmd-catalog-meta-line">
                      <span className="cmd-meta-note">用法:</span>
                      <code className="cmd-usage-code">{entry.usage}</code>
                    </div>
                  )}
                </div>
              </div>
            ))}
          </div>
        )}
      </section>

      {/* Create / Edit Modal */}
      {draft && (
        <div className="modal-backdrop" onClick={() => !saving && setDraft(null)}>
          <div className="modal-card agent-modal" onClick={(e) => e.stopPropagation()}>
            <div className="modal-header">
              <h3>{draft.isNew ? "新建自定义命令" : `编辑自定义命令：/${draft.name}`}</h3>
              <button
                type="button"
                className="icon-btn"
                onClick={() => !saving && setDraft(null)}
              >
                <X size={15} />
              </button>
            </div>

            <div className="modal-form">
              <div className="sched-form-row two-col">
                <label className="utility-field">
                  <span className="utility-field-label">命令名 (slug) *</span>
                  <input
                    type="text"
                    className="input mono"
                    value={draft.name}
                    disabled={!draft.isNew}
                    placeholder="如 summary"
                    onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                  />
                </label>

                <label className="utility-field">
                  <span className="utility-field-label">别名（逗号分隔，可选）</span>
                  <input
                    type="text"
                    className="input mono"
                    value={draft.aliasesText}
                    placeholder="如 总结"
                    onChange={(e) => setDraft({ ...draft, aliasesText: e.target.value })}
                  />
                </label>
              </div>

              <label className="utility-field">
                <span className="utility-field-label">一句话说明</span>
                <input
                  type="text"
                  className="input"
                  value={draft.summary}
                  placeholder="总结当前话题要点与待办"
                  onChange={(e) => setDraft({ ...draft, summary: e.target.value })}
                />
              </label>

              <div className="sched-form-row two-col">
                <div className="utility-field">
                  <span className="utility-field-label">执行目标</span>
                  <SelectMenu
                    value={draft.target}
                    options={targetOptions}
                    onChange={(v) =>
                      setDraft({
                        ...draft,
                        target: v,
                        delivery: v === "super" ? "private" : draft.delivery,
                      })
                    }
                  />
                </div>

                <div className="utility-field">
                  <span className="utility-field-label">回复投递方式 (delivery)</span>
                  <SelectMenu
                    value={draft.target === "super" ? "private" : draft.delivery}
                    options={DELIVERY_OPTIONS}
                    onChange={(v) =>
                      setDraft({ ...draft, delivery: normalizeDelivery(v) })
                    }
                  />
                </div>
              </div>

              <div className="sched-form-row two-col">
                <div className="utility-field">
                  <span className="utility-field-label">绑定 Skill（可选）</span>
                  <SelectMenu
                    value={draft.skill}
                    options={skillOptions}
                    onChange={(v) => setDraft({ ...draft, skill: v })}
                  />
                </div>

                <label className="cmd-checkbox-label cmd-checkbox-align">
                  <input
                    type="checkbox"
                    checked={draft.needs_group_context}
                    onChange={(e) =>
                      setDraft({ ...draft, needs_group_context: e.target.checked })
                    }
                  />
                  <span>自动拉取群聊/话题上下文</span>
                </label>
              </div>

              <div className="utility-field">
                <div className="cmd-tpl-head">
                  <span className="utility-field-label">
                    提示词模板（支持 <code>{"{{args}}"}</code>、<code>{"{{quoted}}"}</code>、
                    <code>{"{{group_context}}"}</code>）
                  </span>
                  <button
                    type="button"
                    className="ax-btn ax-btn-sm"
                    onClick={() => setShowPreview((p) => !p)}
                  >
                    <Eye size={13} />
                    <span>{showPreview ? "返回编辑" : "预览 .md"}</span>
                  </button>
                </div>

                {showPreview ? (
                  <pre className="cmd-md-preview">{formatMarkdownPreview(draft)}</pre>
                ) : (
                  <textarea
                    className="textarea cmd-tpl-textarea"
                    rows={7}
                    value={draft.template}
                    placeholder="输入提示词模板..."
                    onChange={(e) => setDraft({ ...draft, template: e.target.value })}
                  />
                )}
              </div>

              <div className="modal-actions">
                <button
                  type="button"
                  className="ax-btn ax-btn-sm"
                  onClick={() => setDraft(null)}
                  disabled={saving}
                >
                  取消
                </button>
                <button
                  type="button"
                  className="ax-btn ax-btn-sm ax-btn-primary"
                  onClick={() => void saveDraft()}
                  disabled={saving}
                >
                  {saving ? "保存中..." : "保存并热重载"}
                </button>
              </div>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
