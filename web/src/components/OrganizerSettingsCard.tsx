import { useCallback, useEffect, useMemo, useState } from "react";
import {
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  Code2,
  Loader2,
  RotateCcw,
  Save,
  Sliders,
  Sparkles,
  Tag,
} from "lucide-react";
import { api } from "../api/client";
import type {
  BatchSummarizeStatus,
  UtilityConfig,
  UtilityPromptsConfig,
  UtilityPromptsInfo,
  WorkerInfo,
} from "../types";
import { SelectMenu } from "./SelectMenu";

interface Props {
  workers: WorkerInfo[];
  onNotify: (msg: string) => void;
  onError: (msg: string) => void;
  onSessionsUpdated?: () => void;
}

const CONSUMER_SUBSCRIPTION_ENGINES = new Set(["codex", "gemini", "agy", "claude"]);

function parseCommaList(raw: string): string[] {
  return raw
    .split(/[,，、\n]/)
    .map((x) => x.trim())
    .filter(Boolean);
}

function formatCommaList(list?: string[]): string {
  return (list ?? []).join(", ");
}

export function OrganizerSettingsCard({
  workers,
  onNotify,
  onError,
  onSessionsUpdated,
}: Props) {
  const [utilCfg, setUtilCfg] = useState<UtilityConfig>({
    auto_summarize: true,
    engine: "pi",
    model: "",
    thinking: "off",
    auto_adopt_uploads: true,
    auto_adopt_cloud_local: true,
    auto_classify_adopted: true,
    auto_archive_noise: true,
    auto_consolidate_tags: true,
    tag_merge_threshold: 15,
    prompts: {},
  });
  const [promptsInfo, setPromptsInfo] = useState<UtilityPromptsInfo | null>(null);
  const [savingUtil, setSavingUtil] = useState(false);

  const [batchStatus, setBatchStatus] = useState<BatchSummarizeStatus | null>(null);
  const [startingBatch, setStartingBatch] = useState(false);

  const [showTierOverride, setShowTierOverride] = useState(false);
  const [showPromptsDrawer, setShowPromptsDrawer] = useState(false);
  const [activePromptKey, setActivePromptKey] = useState<string>("classify");
  const [editingRawOverride, setEditingRawOverride] = useState(false);

  // Local editable drafts for guidance / lists / raw prompt overrides
  const [guidanceDraft, setGuidanceDraft] = useState("");
  const [protectedTagsDraft, setProtectedTagsDraft] = useState("");
  const [lockedCatsDraft, setLockedCatsDraft] = useState("");
  const [rawOverrideDraft, setRawOverrideDraft] = useState("");

  const syncDraftsFromConfig = useCallback((cfg: UtilityConfig) => {
    const p = cfg.prompts ?? {};
    setGuidanceDraft(p.classify_guidance ?? "");
    setProtectedTagsDraft(formatCommaList(p.protected_tags));
    setLockedCatsDraft(formatCommaList(p.locked_categories));
    if (cfg.consolidate_model && (cfg.consolidate_model.engine || cfg.consolidate_model.model || cfg.consolidate_model.thinking)) {
      setShowTierOverride(true);
    }
  }, []);

  const loadAll = useCallback(async () => {
    try {
      const [info, bRes] = await Promise.all([
        api.getUtilityPrompts().catch(() => null),
        fetch("/api/v1/utility/summarize-batch").then((r) => (r.ok ? r.json() : null)).catch(() => null),
      ]);
      if (info) {
        setPromptsInfo(info);
        const cfg: UtilityConfig = {
          auto_summarize: Boolean(info.config.auto_summarize),
          engine: info.config.engine || "pi",
          model: info.config.model || "",
          thinking: info.config.thinking || "off",
          consolidate_model: info.config.consolidate_model ?? null,
          auto_adopt_uploads: info.config.auto_adopt_uploads ?? true,
          auto_adopt_cloud_local: info.config.auto_adopt_cloud_local ?? true,
          auto_classify_adopted: info.config.auto_classify_adopted ?? true,
          auto_archive_noise: info.config.auto_archive_noise ?? true,
          auto_consolidate_tags: info.config.auto_consolidate_tags ?? true,
          tag_merge_threshold: info.config.tag_merge_threshold || 15,
          prompts: info.config.prompts ?? {},
        };
        setUtilCfg(cfg);
        syncDraftsFromConfig(cfg);
      } else {
        const cfg = await api.getUtilityConfig().catch(() => null);
        if (cfg) {
          setUtilCfg({
            ...cfg,
            auto_adopt_uploads: cfg.auto_adopt_uploads ?? true,
            auto_adopt_cloud_local: cfg.auto_adopt_cloud_local ?? true,
            auto_classify_adopted: cfg.auto_classify_adopted ?? true,
            auto_archive_noise: cfg.auto_archive_noise ?? true,
            auto_consolidate_tags: cfg.auto_consolidate_tags ?? true,
            tag_merge_threshold: cfg.tag_merge_threshold || 15,
          });
          syncDraftsFromConfig(cfg);
        }
      }
      if (bRes) {
        setBatchStatus(bRes as BatchSummarizeStatus);
      }
    } catch {
      // ignore transient load error
    }
  }, [syncDraftsFromConfig]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  // Poll pipeline status gently while active
  useEffect(() => {
    const active = Boolean(promptsInfo?.pipeline?.running || (promptsInfo?.pipeline?.pending_count ?? 0) > 0 || promptsInfo?.pipeline?.cloud_scan_running);
    if (!active) return;
    const id = window.setInterval(() => {
      if (!document.hidden) {
        void api.getUtilityPrompts().then((info) => setPromptsInfo(info)).catch(() => {});
      }
    }, 3000);
    return () => window.clearInterval(id);
  }, [promptsInfo?.pipeline?.running, promptsInfo?.pipeline?.pending_count, promptsInfo?.pipeline?.cloud_scan_running]);

  useEffect(() => {
    if (!batchStatus?.running) return;
    let cancelled = false;
    let lastUpdated = batchStatus.updated;
    const poll = async () => {
      try {
        const res = await fetch("/api/v1/utility/summarize-batch");
        if (!res.ok || cancelled) return;
        const st = (await res.json()) as BatchSummarizeStatus;
        if (cancelled) return;
        setBatchStatus(st);
        if (st.updated !== lastUpdated) {
          lastUpdated = st.updated;
          onSessionsUpdated?.();
        }
        if (!st.running) {
          onSessionsUpdated?.();
          onNotify(`批量总结完成：已更新 ${st.updated} 条会话${st.failed > 0 ? `，失败 ${st.failed} 条` : ""}`);
        }
      } catch {
        // ignore transient poll errors
      }
    };
    const id = window.setInterval(() => void poll(), 1000);
    return () => {
      cancelled = true;
      window.clearInterval(id);
    };
  }, [batchStatus?.running, onNotify, onSessionsUpdated]);

  const utilEngineOptions = useMemo(() => {
    const labelMap: Record<string, string> = {
      claude: "Claude Code",
      codex: "Codex",
      gemini: "Gemini CLI",
      agy: "Antigravity",
      deepseek: "DeepSeek Harness",
      pi: "Pi",
    };
    const seen = new Set<string>();
    const opts: { value: string; label: string; desc?: string }[] = [];
    for (const w of workers) {
      if (!w.name || seen.has(w.name)) continue;
      seen.add(w.name);
      opts.push({
        value: w.name,
        label: labelMap[w.name] || w.name,
        desc: w.allow_background
          ? w.default_model
            ? `后台合规 · 默认 ${w.default_model}`
            : "后台合规引擎"
          : "消费级订阅（自动排除 corp 分区）",
      });
    }
    if (opts.length === 0) {
      opts.push({ value: "pi", label: "Pi", desc: "轻量快速默认推荐" });
    }
    return opts;
  }, [workers]);

  const buildModelOptions = useCallback(
    (engineName: string) => {
      const w = workers.find((x) => x.name === engineName);
      const defLabel = w?.default_model ? `跟随引擎默认 (${w.default_model})` : "跟随引擎默认模型";
      return [
        { value: "", label: defLabel, desc: "未指定时使用该引擎当前默认模型" },
        ...(w?.models ?? []).map((m) => ({
          value: m.id,
          label: m.label || m.id,
          desc: m.provider ? `${m.provider} · ${m.id}` : m.id,
        })),
      ];
    },
    [workers]
  );

  const primaryModelOptions = useMemo(
    () => buildModelOptions(utilCfg.engine),
    [buildModelOptions, utilCfg.engine]
  );

  const consolidateEngine = utilCfg.consolidate_model?.engine || utilCfg.engine;
  const consolidateModelOptions = useMemo(
    () => buildModelOptions(consolidateEngine),
    [buildModelOptions, consolidateEngine]
  );

  const saveConfig = async (next: UtilityConfig, toastMsg?: string) => {
    setUtilCfg(next);
    setSavingUtil(true);
    onError("");
    try {
      const saved = await api.saveUtilityConfig(next);
      setUtilCfg({
        ...saved,
        auto_adopt_uploads: saved.auto_adopt_uploads ?? true,
        auto_adopt_cloud_local: saved.auto_adopt_cloud_local ?? true,
        auto_classify_adopted: saved.auto_classify_adopted ?? true,
        auto_archive_noise: saved.auto_archive_noise ?? true,
        auto_consolidate_tags: saved.auto_consolidate_tags ?? true,
        tag_merge_threshold: saved.tag_merge_threshold || 15,
      });
      const refreshed = await api.getUtilityPrompts().catch(() => null);
      if (refreshed) setPromptsInfo(refreshed);
      onNotify(
        toastMsg ||
          `智能整理配置已保存（主模型：${saved.engine}${saved.model ? ` / ${saved.model}` : ""} · 思考 ${saved.thinking || "off"}）`
      );
    } catch (err) {
      onError(err instanceof Error ? err.message : `保存配置失败：${String(err)}`);
    } finally {
      setSavingUtil(false);
    }
  };

  const handleSaveGuidanceAndLists = async () => {
    const nextPrompts: UtilityPromptsConfig = {
      ...(utilCfg.prompts ?? {}),
      classify_guidance: guidanceDraft.trim(),
      protected_tags: parseCommaList(protectedTagsDraft),
      locked_categories: parseCommaList(lockedCatsDraft),
    };
    await saveConfig(
      { ...utilCfg, prompts: nextPrompts },
      "自定义打标规则、保护标签与固定分类已保存，将立即生效"
    );
  };

  const activePromptEntry = useMemo(() => {
    return (
      promptsInfo?.prompts?.find((p) => p.key === activePromptKey) ??
      promptsInfo?.prompts?.[0] ??
      null
    );
  }, [promptsInfo, activePromptKey]);

  const getOverrideFieldForKey = (key: string): keyof UtilityPromptsConfig | null => {
    switch (key) {
      case "classify":
        return "classify_override";
      case "summary":
        return "summary_override";
      case "tag_merge":
        return "tag_merge_override";
      case "category":
        return "category_override";
      default:
        return null;
    }
  };

  const openRawOverrideEditor = () => {
    if (!activePromptEntry) return;
    const field = getOverrideFieldForKey(activePromptEntry.key);
    const existing = field ? (utilCfg.prompts?.[field] as string | undefined) : "";
    setRawOverrideDraft(existing || activePromptEntry.builtin);
    setEditingRawOverride(true);
  };

  const handleSaveRawOverride = async () => {
    if (!activePromptEntry) return;
    const field = getOverrideFieldForKey(activePromptEntry.key);
    if (!field) return;
    const nextPrompts: UtilityPromptsConfig = {
      ...(utilCfg.prompts ?? {}),
      [field]: rawOverrideDraft.trim(),
    };
    await saveConfig(
      { ...utilCfg, prompts: nextPrompts },
      `已保存「${activePromptEntry.name}」的自定义 System Prompt`
    );
    setEditingRawOverride(false);
  };

  const handleResetRawOverride = async () => {
    if (!activePromptEntry) return;
    const field = getOverrideFieldForKey(activePromptEntry.key);
    if (!field) return;
    const nextPrompts: UtilityPromptsConfig = {
      ...(utilCfg.prompts ?? {}),
      [field]: "",
    };
    await saveConfig(
      { ...utilCfg, prompts: nextPrompts },
      `已将「${activePromptEntry.name}」恢复为内置默认 Prompt`
    );
    setEditingRawOverride(false);
  };

  const handleStartBatchSummarize = async (onlyWeak: boolean) => {
    setStartingBatch(true);
    onError("");
    try {
      const res = await fetch("/api/v1/utility/summarize-batch", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ only_weak: onlyWeak, limit: 80 }),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        onError(err.error || `触发批量总结失败 (HTTP ${res.status})`);
        return;
      }
      const st = (await res.json()) as BatchSummarizeStatus;
      setBatchStatus(st);
      if (st.total === 0) {
        onNotify("所有存量会话均已有清晰标题与摘要，无需重复总结");
      } else {
        onNotify(`已启动后台总结：共 ${st.total} 条存量会话排队处理中…`);
      }
    } catch (err) {
      onError(`批量总结异常：${String(err)}`);
    } finally {
      setStartingBatch(false);
    }
  };

  const isConsumerSelected =
    CONSUMER_SUBSCRIPTION_ENGINES.has(utilCfg.engine) ||
    CONSUMER_SUBSCRIPTION_ENGINES.has(utilCfg.consolidate_model?.engine || "");

  const pipeline = promptsInfo?.pipeline;

  return (
    <section className="utility-card" id="organizer-settings-card">
      <div className="utility-card-head">
        <div className="utility-card-title-wrap">
          <div className="utility-icon-box">
            <Sparkles size={16} />
          </div>
          <div>
            <h3>智能整理与后台模型中心（自动认领 · 打标 · 摘要 · 标签合并）</h3>
            <p>
              统一驱动客户端/云端历史自动认领后的批量打标、弱标题精炼、无效会话归档、相似标签合并、动态主题归纳与夜间 Dream 复盘。
            </p>
          </div>
        </div>
        <label className="utility-toggle">
          <input
            type="checkbox"
            checked={utilCfg.auto_summarize}
            disabled={savingUtil}
            onChange={(e) =>
              void saveConfig({ ...utilCfg, auto_summarize: e.target.checked })
            }
          />
          <span>对话完成后自动总结</span>
        </label>
      </div>

      {/* Live Auto-Ingest Pipeline Telemetry Strip */}
      {pipeline && (
        <div
          style={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            gap: 10,
            flexWrap: "wrap",
            padding: "8px 12px",
            borderRadius: 8,
            border: "1px solid var(--border)",
            background: "var(--bg-subtle, rgba(0,0,0,0.025))",
            fontSize: 12,
            marginBottom: 12,
          }}
        >
          <div style={{ display: "inline-flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
            {pipeline.running || pipeline.cloud_scan_running ? (
              <Loader2 size={13} className="spin" style={{ color: "var(--accent)" }} />
            ) : (
              <span
                style={{
                  width: 7,
                  height: 7,
                  borderRadius: 99,
                  background: "var(--emerald, #10b981)",
                  display: "inline-block",
                }}
              />
            )}
            <strong>
              {pipeline.running
                ? pipeline.current_batch || "后台自动打标运行中..."
                : pipeline.cloud_scan_running
                ? "正在扫描云端本机历史会话..."
                : "自动入库与整理流水线就绪"}
            </strong>
            <span style={{ color: "var(--muted)" }}>
              待打标 {pipeline.pending_count} · 自动认领 {pipeline.auto_adopted_total} · AI 打标{" "}
              {pipeline.ai_classified_total} · 自动归档无效 {pipeline.noise_archived_total} · 自动合并标签{" "}
              {pipeline.auto_tags_merged_total}
            </span>
          </div>
          {pipeline.last_error && (
            <span style={{ color: "var(--amber, #d97706)", fontSize: 11.5 }}>
              最近异常：{pipeline.last_error}
            </span>
          )}
        </div>
      )}

      {isConsumerSelected && (
        <div
          style={{
            display: "flex",
            alignItems: "center",
            gap: 8,
            padding: "7px 10px",
            borderRadius: 8,
            border: "1px solid rgba(217, 119, 6, 0.35)",
            background: "rgba(217, 119, 6, 0.08)",
            color: "var(--amber, #b45309)",
            fontSize: 12,
            marginBottom: 12,
          }}
        >
          <AlertTriangle size={14} style={{ flexShrink: 0 }} />
          <span>
            提示：当前后台模型包含消费级订阅引擎（claude/codex/gemini/agy）。系统已自动阻止将 <code>corp</code> 分区会话发往个人级引擎；为避免高频后台调用触发限流，推荐优先使用 <code>pi</code> / <code>deepseek</code> 等按量 API 引擎。
          </span>
        </div>
      )}

      {/* Tier 1: Primary Fast Utility Model */}
      <div className="utility-controls-grid">
        <div className="utility-field">
          <span className="utility-field-label">主辅助引擎（打标 / 摘要 / 飞书提炼）</span>
          <SelectMenu
            value={utilCfg.engine}
            options={utilEngineOptions}
            menuTitle="选择用于高频打标与摘要的快速引擎"
            onChange={(eng) =>
              void saveConfig({ ...utilCfg, engine: eng, model: "" })
            }
          />
        </div>

        <div className="utility-field">
          <span className="utility-field-label">指定模型</span>
          <SelectMenu
            value={utilCfg.model || ""}
            options={primaryModelOptions}
            menuTitle="选择轻量快速的模型（留空跟随引擎默认）"
            onChange={(model) => void saveConfig({ ...utilCfg, model })}
          />
        </div>

        <div className="utility-field">
          <span className="utility-field-label">思考强度</span>
          <SelectMenu
            value={utilCfg.thinking || "off"}
            options={[
              { value: "off", label: "关闭 (off)", desc: "推荐 · 约 1 秒完成，最省 Token" },
              { value: "minimal", label: "极低 (minimal)", desc: "轻量思考" },
              { value: "low", label: "低 (low)", desc: "Codex 等引擎最低推理档" },
              { value: "medium", label: "中 (medium)", desc: "更深入提炼" },
            ]}
            menuTitle="主辅助模型的思考强度"
            onChange={(thinking) => void saveConfig({ ...utilCfg, thinking })}
          />
        </div>
      </div>

      {/* Auto-Ingest & Organization Policy Switches */}
      <div
        style={{
          marginTop: 12,
          padding: "10px 12px",
          borderRadius: 8,
          border: "1px solid var(--border)",
          display: "grid",
          gridTemplateColumns: "repeat(auto-fit, minmax(230px, 1fr))",
          gap: "8px 16px",
          fontSize: 12.5,
        }}
      >
        <label className="switch-row">
          <input
            type="checkbox"
            checked={utilCfg.auto_adopt_uploads ?? true}
            disabled={savingUtil}
            onChange={(e) =>
              void saveConfig({ ...utilCfg, auto_adopt_uploads: e.target.checked })
            }
          />
          <span>客户端上传后自动认领进会话</span>
        </label>
        <label className="switch-row">
          <input
            type="checkbox"
            checked={utilCfg.auto_adopt_cloud_local ?? true}
            disabled={savingUtil}
            onChange={(e) =>
              void saveConfig({ ...utilCfg, auto_adopt_cloud_local: e.target.checked })
            }
          />
          <span>云端本机 CLI 历史自动发现与认领</span>
        </label>
        <label className="switch-row">
          <input
            type="checkbox"
            checked={utilCfg.auto_classify_adopted ?? true}
            disabled={savingUtil}
            onChange={(e) =>
              void saveConfig({ ...utilCfg, auto_classify_adopted: e.target.checked })
            }
          />
          <span>认领后全量自动 AI 打标与标题精炼</span>
        </label>
        <label className="switch-row">
          <input
            type="checkbox"
            checked={utilCfg.auto_archive_noise ?? true}
            disabled={savingUtil}
            onChange={(e) =>
              void saveConfig({ ...utilCfg, auto_archive_noise: e.target.checked })
            }
          />
          <span>自动识别并归档无效会话（noise）</span>
        </label>
        <label className="switch-row">
          <input
            type="checkbox"
            checked={utilCfg.auto_consolidate_tags ?? true}
            disabled={savingUtil}
            onChange={(e) =>
              void saveConfig({ ...utilCfg, auto_consolidate_tags: e.target.checked })
            }
          />
          <span>相似标签自动合并（每新增 {utilCfg.tag_merge_threshold || 15} 个标签触发）</span>
        </label>
      </div>

      {/* Expandable Section A: Optional Consolidation Tier Model Override */}
      <div style={{ marginTop: 10, display: "flex", gap: 8, flexWrap: "wrap" }}>
        <button
          type="button"
          className="btn ghost xs"
          onClick={() => setShowTierOverride((v) => !v)}
        >
          {showTierOverride ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
          <Sliders size={12} />
          <span>
            低频体系整理模型覆写（标签合并 / 分类归纳 / Dream）
            {utilCfg.consolidate_model?.engine || utilCfg.consolidate_model?.model
              ? ` · ${utilCfg.consolidate_model.engine || utilCfg.engine}${utilCfg.consolidate_model.model ? `/${utilCfg.consolidate_model.model}` : ""}`
              : " · 跟随主辅助模型"}
          </span>
        </button>

        <button
          type="button"
          className="btn ghost xs"
          onClick={() => setShowPromptsDrawer((v) => !v)}
        >
          {showPromptsDrawer ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
          <Code2 size={12} />
          <span>查看 / 定制打标与合并 Prompt</span>
        </button>
      </div>

      {showTierOverride && (
        <div
          style={{
            marginTop: 10,
            padding: 12,
            borderRadius: 8,
            border: "1px dashed var(--border-strong, var(--border))",
            background: "var(--bg-subtle, rgba(0,0,0,0.02))",
          }}
        >
          <div style={{ fontSize: 12, color: "var(--muted)", marginBottom: 8 }}>
            可选为低频重型整理任务（相似标签归并、动态主题归纳、夜间 Dream & OneMemory 语义整合）单独指定更强模型或思考档位；留空则沿用上方主辅助模型。
          </div>
          <div className="utility-controls-grid">
            <div className="utility-field">
              <span className="utility-field-label">整理档引擎</span>
              <SelectMenu
                value={utilCfg.consolidate_model?.engine || ""}
                options={[
                  { value: "", label: `跟随主辅助引擎 (${utilCfg.engine})`, desc: "默认共用" },
                  ...utilEngineOptions,
                ]}
                onChange={(eng) =>
                  void saveConfig({
                    ...utilCfg,
                    consolidate_model: {
                      ...(utilCfg.consolidate_model ?? {}),
                      engine: eng,
                      model: "",
                    },
                  })
                }
              />
            </div>

            <div className="utility-field">
              <span className="utility-field-label">整理档模型</span>
              <SelectMenu
                value={utilCfg.consolidate_model?.model || ""}
                options={consolidateModelOptions}
                onChange={(model) =>
                  void saveConfig({
                    ...utilCfg,
                    consolidate_model: {
                      ...(utilCfg.consolidate_model ?? {}),
                      model,
                    },
                  })
                }
              />
            </div>

            <div className="utility-field">
              <span className="utility-field-label">整理档思考强度</span>
              <SelectMenu
                value={utilCfg.consolidate_model?.thinking || ""}
                options={[
                  { value: "", label: `跟随主档 (${utilCfg.thinking || "off"})` },
                  { value: "off", label: "关闭 (off)" },
                  { value: "low", label: "低 (low)" },
                  { value: "medium", label: "中 (medium) · 推荐" },
                  { value: "high", label: "高 (high)" },
                ]}
                onChange={(thinking) =>
                  void saveConfig({
                    ...utilCfg,
                    consolidate_model: {
                      ...(utilCfg.consolidate_model ?? {}),
                      thinking,
                    },
                  })
                }
              />
            </div>
          </div>
        </div>
      )}

      {/* Expandable Section B: Prompt Transparency & Safe Rule Injection */}
      {showPromptsDrawer && (
        <div
          style={{
            marginTop: 10,
            padding: 12,
            borderRadius: 8,
            border: "1px solid var(--border)",
            background: "var(--bg-subtle, rgba(0,0,0,0.02))",
            display: "flex",
            flexDirection: "column",
            gap: 12,
          }}
        >
          {/* Safe Custom Guidance Layer */}
          <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
            <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
              <strong style={{ fontSize: 12.5 }}>安全自定义规则（自动注入 Prompt，不破坏 JSON 输出格式）</strong>
              <button
                type="button"
                className="btn primary xs"
                disabled={savingUtil}
                onClick={() => void handleSaveGuidanceAndLists()}
              >
                <Save size={12} />
                <span>保存规则</span>
              </button>
            </div>

            <label className="field" style={{ margin: 0 }}>
              <span style={{ fontSize: 11.5 }}>打标与分类自定义偏好（自然语言）</span>
              <textarea
                className="ax-textarea"
                rows={2}
                placeholder="例如：涉及线上告警/数据流水线任务统一打 OnCall 标签；保留 [P0]/[P1] 告警前缀；优先使用简洁中文标签"
                value={guidanceDraft}
                onChange={(e) => setGuidanceDraft(e.target.value)}
                style={{ fontSize: 12 }}
              />
            </label>

            <div className="field-grid-2">
              <label className="field" style={{ margin: 0 }}>
                <span style={{ fontSize: 11.5 }}>受保护实体标签（逗号分隔，自动叠加所有项目名）</span>
                <input
                  className="input sm"
                  placeholder="例如：OnCall, Axon, Spark, 飞书"
                  value={protectedTagsDraft}
                  onChange={(e) => setProtectedTagsDraft(e.target.value)}
                />
              </label>

              <label className="field" style={{ margin: 0 }}>
                <span style={{ fontSize: 11.5 }}>固定主题分类（可选，留空则由 AI 动态归纳 5~8 类）</span>
                <input
                  className="input sm"
                  placeholder="例如：研发开发, 故障排查, 数据工程, 架构调研, 运维工具"
                  value={lockedCatsDraft}
                  onChange={(e) => setLockedCatsDraft(e.target.value)}
                />
              </label>
            </div>

            {/* Live Taxonomy Preview */}
            {promptsInfo && (
              <div style={{ display: "flex", flexDirection: "column", gap: 4, fontSize: 11.5, color: "var(--muted)" }}>
                {promptsInfo.active_categories.length > 0 && (
                  <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                    <span>当前生效分类：</span>
                    {promptsInfo.active_categories.map((c) => (
                      <span key={c} className="agent-meta-pill">
                        {c}
                      </span>
                    ))}
                  </div>
                )}
                {promptsInfo.top_canonical_tags.length > 0 && (
                  <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                    <Tag size={11} />
                    <span>高频规范标签（前 15）：</span>
                    {promptsInfo.top_canonical_tags.slice(0, 15).map((t) => (
                      <span key={t} className="agent-meta-pill">
                        {t}
                      </span>
                    ))}
                  </div>
                )}
              </div>
            )}
          </div>

          {/* Read-only Inspection + Optional Raw Override of Built-in Prompts */}
          {promptsInfo && promptsInfo.prompts.length > 0 && (
            <div style={{ borderTop: "1px solid var(--border)", paddingTop: 10 }}>
              <div
                style={{
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "space-between",
                  gap: 8,
                  flexWrap: "wrap",
                  marginBottom: 8,
                }}
              >
                <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
                  {promptsInfo.prompts.map((p) => (
                    <button
                      key={p.key}
                      type="button"
                      className={`btn xs ${activePromptKey === p.key ? "primary" : "ghost"}`}
                      onClick={() => {
                        setActivePromptKey(p.key);
                        setEditingRawOverride(false);
                      }}
                    >
                      <span>{p.name}</span>
                      {p.overridden && <span style={{ opacity: 0.8 }}>*</span>}
                    </button>
                  ))}
                </div>

                {activePromptEntry && (
                  <div style={{ display: "flex", gap: 6 }}>
                    {activePromptEntry.overridden && (
                      <button
                        type="button"
                        className="btn ghost xs"
                        disabled={savingUtil}
                        onClick={() => void handleResetRawOverride()}
                      >
                        <RotateCcw size={11} />
                        <span>恢复默认</span>
                      </button>
                    )}
                    {!editingRawOverride ? (
                      <button
                        type="button"
                        className="btn ghost xs"
                        onClick={openRawOverrideEditor}
                      >
                        <span>高级覆写 Prompt</span>
                      </button>
                    ) : (
                      <>
                        <button
                          type="button"
                          className="btn ghost xs"
                          onClick={() => setEditingRawOverride(false)}
                        >
                          取消
                        </button>
                        <button
                          type="button"
                          className="btn primary xs"
                          disabled={savingUtil}
                          onClick={() => void handleSaveRawOverride()}
                        >
                          <Save size={11} />
                          <span>保存覆写</span>
                        </button>
                      </>
                    )}
                  </div>
                )}
              </div>

              {activePromptEntry && (
                <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                  <div style={{ fontSize: 11.5, color: "var(--muted)" }}>
                    {activePromptEntry.purpose} · 当前使用模型：
                    <code>
                      {activePromptEntry.engine}
                      {activePromptEntry.model ? ` / ${activePromptEntry.model}` : " (默认)"} · thinking=
                      {activePromptEntry.thinking || "off"}
                    </code>
                    {activePromptEntry.overridden ? " · 已启用自定义覆写" : " · 内置默认"}
                  </div>

                  {editingRawOverride ? (
                    <textarea
                      className="ax-textarea mono"
                      rows={10}
                      value={rawOverrideDraft}
                      onChange={(e) => setRawOverrideDraft(e.target.value)}
                      style={{ fontSize: 11.5, lineHeight: 1.5 }}
                    />
                  ) : (
                    <pre
                      className="engine-log-pre"
                      style={{
                        maxHeight: 240,
                        overflow: "auto",
                        whiteSpace: "pre-wrap",
                        fontSize: 11.5,
                        margin: 0,
                      }}
                    >
                      {activePromptEntry.effective}
                    </pre>
                  )}
                </div>
              )}
            </div>
          )}
        </div>
      )}

      <div className="utility-card-footer">
        <div className="utility-batch-info">
          {batchStatus?.running ? (
            <span className="utility-batch-live">
              <Loader2 size={13} className="spin" />
              <span>
                正在批量总结 {batchStatus.done} / {batchStatus.total}（已更新 {batchStatus.updated}）
                {batchStatus.current_title ? ` · ${batchStatus.current_title}` : ""}
              </span>
            </span>
          ) : batchStatus && batchStatus.total > 0 ? (
            <span className="utility-batch-done">
              上次批量处理：共 {batchStatus.total} 条，已更新 {batchStatus.updated} 条
              {batchStatus.skipped > 0 ? `，跳过 ${batchStatus.skipped} 条` : ""}
              {batchStatus.failed > 0 ? `，失败 ${batchStatus.failed} 条` : ""}
            </span>
          ) : (
            <span className="utility-batch-hint">
              提示：新同步的历史会话会自动批量打标与精炼弱标题；如需立即全量洗一遍存量标题可点右侧按钮。
            </span>
          )}
        </div>
        <div className="utility-batch-actions">
          <button
            type="button"
            className="btn primary sm"
            disabled={startingBatch || Boolean(batchStatus?.running)}
            onClick={() => void handleStartBatchSummarize(true)}
            title="仅总结尚未经过 AI 提炼或标题模糊（如告警通知/URL）的存量会话"
          >
            {startingBatch || batchStatus?.running ? (
              <Loader2 size={13} className="spin" />
            ) : (
              <Sparkles size={13} />
            )}
            <span>批量补齐存量标题与摘要</span>
          </button>
        </div>
      </div>
    </section>
  );
}
