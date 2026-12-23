import { useCallback, useEffect, useMemo, useState } from "react";
import {
  Brain,
  Building2,
  CheckCircle2,
  FlaskConical,
  GitBranch,
  Loader2,
  Lock,
  Plus,
  RotateCcw,
  Save,
  Shield,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Trash2,
} from "lucide-react";
import { api, apiFetch } from "../../api/client";
import { SelectMenu } from "../../components/SelectMenu";
import { ComplianceBadge } from "../../design/ComplianceBadge";
import { ZoneGuardBanner } from "../../design/ZoneGuardBanner";
import type {
  RoutingEngineProfile,
  RoutingEvalResult,
  RoutingPolicy,
  RoutingQuickRule,
  SuperRoutingConfig,
  WorkerInfo,
} from "../../types";

interface Props {
  workers?: WorkerInfo[];
}

const KNOWN_ENGINES = ["pi", "deepseek", "claude", "codex", "gemini", "agy"] as const;

const ENGINE_LABELS: Record<string, string> = {
  claude: "Claude Code",
  codex: "Codex",
  gemini: "Gemini CLI",
  agy: "Antigravity",
  deepseek: "DeepSeek Harness",
  pi: "Pi",
};

const DEFAULT_ENGINE_TIERS: Record<string, { tier: "corp" | "personal"; specialty: string }> = {
  pi: { tier: "corp", specialty: "企业内网排障、飞书文档、业务告警与日常高速响应" },
  deepseek: { tier: "corp", specialty: "企业合规代码分析、长文本与深度推理" },
  codex: { tier: "personal", specialty: "深度编码、架构设计与大型重构" },
  gemini: { tier: "personal", specialty: "多模态推理、长上下文分析与综合编排" },
  agy: { tier: "personal", specialty: "Antigravity 终端编排、复杂规划与多步任务" },
  claude: { tier: "personal", specialty: "复杂调试、代码审查与文档写作" },
};

const GUARDRAIL_OPTIONS: Array<{
  value: "off" | "warn" | "strict";
  label: string;
  desc: string;
}> = [
  {
    value: "off",
    label: "自由模式 (off)",
    desc: "不拦截，仅将策略作为自动推荐参考",
  },
  {
    value: "warn",
    label: "提醒模式 · 推荐 (warn)",
    desc: "企业上下文选个人引擎时友好提醒并保留自主权",
  },
  {
    value: "strict",
    label: "严格模式 (strict)",
    desc: "企业上下文强拦截个人订阅引擎，严防内网数据外流",
  },
];

const NATURAL_RULE_TEMPLATES: Array<{ label: string; text: string }> = [
  {
    label: "企业/个人分流模板",
    text: "涉及飞书群聊、公司内网、工单排障或内部业务数据时，一律优先走企业合规引擎（pi / deepseek）；通用编程、开源项目、个人学习与算法探索优先走个人订阅引擎（claude / codex / gemini / agy）。",
  },
  {
    label: "极速分流模板",
    text: "日常问答、群消息总结、轻量检索优先派给 pi / deepseek 提速降本；深度架构设计、多文件重构和疑难 Bug 排查派给 claude、codex、gemini 或 agy；涉及企业数据统一经合规引擎处理。",
  },
  {
    label: "企业严格隔离",
    text: "凡涉及飞书会话、公司代码库、数据库 Schema、监控日志与内网接口的任务，严格锁定企业合规引擎；禁止将任何公司内部上下文发送至个人订阅引擎。",
  },
];

const SOURCE_OPTIONS = [
  { value: "", label: "不限来源", desc: "匹配所有入口" },
  { value: "feishu_group", label: "飞书群聊 (feishu_group)", desc: "同事群 / 讨论群" },
  { value: "feishu_alert", label: "飞书告警 (feishu_alert)", desc: "白名单值班告警" },
  { value: "feishu_dm", label: "飞书私聊 (feishu_dm)", desc: "机器人私聊 / 话题工作台" },
  { value: "web", label: "Web 控制台 (web)", desc: "桌面与移动端 Web" },
];

const SIM_SURFACE_OPTIONS = [
  { value: "feishu_group", label: "飞书群聊 (feishu_group)", desc: "默认命中企业上下文" },
  { value: "feishu_alert", label: "飞书告警 (feishu_alert)", desc: "默认命中企业上下文" },
  { value: "feishu_dm", label: "飞书私聊 (feishu_dm)", desc: "默认命中企业上下文" },
  { value: "web", label: "Web 控制台 (web)", desc: "默认通用分区" },
];

const ZONE_OPTIONS = [
  { value: "corp", label: "企业合规 (corp)", desc: "触发企业合规路由与护栏" },
  { value: "personal", label: "个人订阅 (personal)", desc: "路由至个人订阅引擎" },
];

const THINKING_OPTIONS = [
  { value: "off", label: "关闭 (off)", desc: "极速响应" },
  { value: "low", label: "轻量 (low)", desc: "低延迟日常整理" },
  { value: "medium", label: "均衡 (medium)", desc: "常规推理" },
  { value: "high", label: "深度 (high)", desc: "推荐：复杂编排与根因分析" },
  { value: "max", label: "极致 (max)", desc: "最高推理深度" },
];

function buildEngineMap(
  policyEngines: Record<string, RoutingEngineProfile> | undefined,
  discoveredWorkers: WorkerInfo[]
): Record<string, RoutingEngineProfile> {
  const names = new Set<string>(KNOWN_ENGINES);
  for (const w of discoveredWorkers) {
    if (w.name) names.add(w.name);
  }
  if (policyEngines) {
    for (const k of Object.keys(policyEngines)) {
      if (k) names.add(k);
    }
  }
  const out: Record<string, RoutingEngineProfile> = {};
  for (const name of names) {
    const existing = policyEngines?.[name];
    const fallback = DEFAULT_ENGINE_TIERS[name] ?? { tier: "corp" as const, specialty: "" };
    out[name] = {
      name,
      trust_tier: existing?.trust_tier === "personal" ? "personal" : existing?.trust_tier === "corp" ? "corp" : fallback.tier,
      specialty: existing?.specialty ?? fallback.specialty,
      enabled: existing ? Boolean(existing.enabled) : true,
    };
  }
  return out;
}

export function ComplianceRoutingPanel({ workers: propWorkers }: Props) {
  const [workers, setWorkers] = useState<WorkerInfo[]>(propWorkers ?? []);
  const [policy, setPolicy] = useState<RoutingPolicy | null>(null);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [dirty, setDirty] = useState(false);
  const [toast, setToast] = useState("");
  const [errorMsg, setErrorMsg] = useState("");

  // Inline add quick rule form state
  const [addingRule, setAddingRule] = useState(false);
  const [ruleName, setRuleName] = useState("");
  const [ruleSource, setRuleSource] = useState("feishu_group");
  const [ruleKeywords, setRuleKeywords] = useState("");
  const [ruleZone, setRuleZone] = useState<"corp" | "personal">("corp");
  const [ruleEngine, setRuleEngine] = useState("");
  const [ruleStrictLock, setRuleStrictLock] = useState(false);
  const [ruleError, setRuleError] = useState("");

  // Live Simulator state
  const [simSurface, setSimSurface] = useState("feishu_group");
  const [simExplicitEngine, setSimExplicitEngine] = useState("");
  const [simPrompt, setSimPrompt] = useState("请帮我排查飞书值班群里刚刚报的超时告警");
  const [simRunning, setSimRunning] = useState(false);
  const [simResult, setSimResult] = useState<RoutingEvalResult | null>(null);

  // Super Core Brain config (/api/v1/super/routing)
  const [superCfg, setSuperCfg] = useState<SuperRoutingConfig | null>(null);
  const [superDirty, setSuperDirty] = useState(false);
  const [savingSuper, setSavingSuper] = useState(false);
  const [resettingSuper, setResettingSuper] = useState(false);

  const notify = (msg: string) => {
    setErrorMsg("");
    setToast(msg);
    window.setTimeout(() => setToast((cur) => (cur === msg ? "" : cur)), 4000);
  };

  useEffect(() => {
    if (propWorkers && propWorkers.length > 0) {
      setWorkers(propWorkers);
    }
  }, [propWorkers]);

  const loadAll = useCallback(async () => {
    setLoading(true);
    setErrorMsg("");
    try {
      const [pol, superData, workersData] = await Promise.all([
        api.getRoutingPolicy(),
        apiFetch<SuperRoutingConfig>("/api/v1/super/routing").catch(() => null),
        propWorkers && propWorkers.length > 0
          ? Promise.resolve({ workers: propWorkers })
          : apiFetch<{ workers?: WorkerInfo[] }>("/api/v1/workers").catch(() => ({ workers: [] })),
      ]);
      const wList = workersData?.workers ?? [];
      if (!propWorkers || propWorkers.length === 0) {
        setWorkers(wList);
      }
      setPolicy({
        guardrail_mode: pol.guardrail_mode || "warn",
        default_corp_engine: pol.default_corp_engine || "pi",
        default_personal_engine: pol.default_personal_engine || "codex",
        natural_rules: pol.natural_rules || "",
        engines: buildEngineMap(pol.engines, wList),
        quick_rules: pol.quick_rules ?? [],
      });
      setDirty(false);
      if (superData) {
        setSuperCfg(superData);
        setSuperDirty(false);
      }
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "加载路由策略失败");
    } finally {
      setLoading(false);
    }
  }, [propWorkers]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const engineList = useMemo(() => {
    if (!policy?.engines) return [];
    const order = new Map<string, number>(KNOWN_ENGINES.map((n, i) => [n, i]));
    return Object.values(policy.engines).sort((a, b) => {
      const ia = order.get(a.name) ?? 99;
      const ib = order.get(b.name) ?? 99;
      if (ia !== ib) return ia - ib;
      return a.name.localeCompare(b.name);
    });
  }, [policy?.engines]);

  const allEngineOptions = useMemo(
    () =>
      engineList.map((e) => ({
        value: e.name,
        label: ENGINE_LABELS[e.name] || e.name,
        desc: e.trust_tier === "corp" ? "🏢 企业合规" : "🔒 个人订阅",
      })),
    [engineList]
  );

  const corpEngineOptions = useMemo(() => {
    const corps = engineList.filter((e) => e.trust_tier === "corp");
    const source = corps.length > 0 ? corps : engineList;
    return source.map((e) => ({
      value: e.name,
      label: ENGINE_LABELS[e.name] || e.name,
      desc: e.specialty || (e.trust_tier === "corp" ? "企业合规引擎" : "个人引擎"),
    }));
  }, [engineList]);

  const personalEngineOptions = useMemo(() => {
    const personals = engineList.filter((e) => e.trust_tier === "personal");
    const source = personals.length > 0 ? personals : engineList;
    return source.map((e) => ({
      value: e.name,
      label: ENGINE_LABELS[e.name] || e.name,
      desc: e.specialty || (e.trust_tier === "personal" ? "个人订阅引擎" : "企业引擎"),
    }));
  }, [engineList]);

  const updatePolicy = (updater: (prev: RoutingPolicy) => RoutingPolicy) => {
    setPolicy((prev) => (prev ? updater(prev) : prev));
    setDirty(true);
  };

  const updateEngineProfile = (name: string, patch: Partial<RoutingEngineProfile>) => {
    updatePolicy((prev) => {
      const cur = prev.engines?.[name] ?? {
        name,
        trust_tier: "corp",
        specialty: "",
        enabled: true,
      };
      return {
        ...prev,
        engines: {
          ...(prev.engines ?? {}),
          [name]: { ...cur, ...patch },
        },
      };
    });
  };

  const handleAddQuickRule = () => {
    const trimmedName = ruleName.trim();
    if (!trimmedName) {
      setRuleError("请填写快捷规则名称");
      return;
    }
    const keywords = ruleKeywords
      .split(/[,，\n]+/)
      .map((s) => s.trim())
      .filter(Boolean);
    const trimmedSource = ruleSource.trim();
    if (!trimmedSource && keywords.length === 0) {
      setRuleError("请至少选择触发来源或填写至少一个关键词，否则该规则不会命中");
      return;
    }
    const nextRule: RoutingQuickRule = {
      id: `rule_${Date.now().toString(36)}`,
      name: trimmedName,
      match_source: trimmedSource || undefined,
      match_keywords: keywords.length > 0 ? keywords : undefined,
      target_zone: ruleZone,
      preferred_engine: ruleEngine || undefined,
      strict_lock: ruleStrictLock,
    };
    updatePolicy((prev) => ({
      ...prev,
      quick_rules: [...(prev.quick_rules ?? []), nextRule],
    }));
    setRuleName("");
    setRuleKeywords("");
    setRuleEngine("");
    setRuleStrictLock(false);
    setRuleError("");
    setAddingRule(false);
    setErrorMsg("");
  };

  const handleDeleteQuickRule = (id: string) => {
    updatePolicy((prev) => ({
      ...prev,
      quick_rules: (prev.quick_rules ?? []).filter((r) => r.id !== id),
    }));
  };

  const handleSavePolicy = async () => {
    if (!policy) return;
    setSaving(true);
    setErrorMsg("");
    try {
      const saved = await api.saveRoutingPolicy(policy);
      setPolicy({
        guardrail_mode: saved.guardrail_mode || "warn",
        default_corp_engine: saved.default_corp_engine || "pi",
        default_personal_engine: saved.default_personal_engine || "codex",
        natural_rules: saved.natural_rules || "",
        engines: buildEngineMap(saved.engines, workers),
        quick_rules: saved.quick_rules ?? [],
      });
      setDirty(false);
      notify("合规路由策略已保存并同步至 Axon Core ROUTER.md");
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "保存合规路由策略失败");
    } finally {
      setSaving(false);
    }
  };

  const handleSimulate = async (overrideExplicit?: string) => {
    setSimRunning(true);
    setErrorMsg("");
    try {
      const explicit = overrideExplicit !== undefined ? overrideExplicit : simExplicitEngine;
      if (overrideExplicit !== undefined) {
        setSimExplicitEngine(overrideExplicit);
      }
      const available = engineList.filter((e) => e.enabled).map((e) => e.name);
      const res = await api.evaluateRouting({
        surface: simSurface,
        explicit_engine: explicit || undefined,
        prompt_text: simPrompt.trim() || undefined,
        available_engines: available.length > 0 ? available : undefined,
      });
      setSimResult(res);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "路由模拟评估失败");
    } finally {
      setSimRunning(false);
    }
  };

  const brainModelOptions = useMemo(() => {
    if (!superCfg) return [];
    const w = workers.find((x) => x.name === superCfg.brain_worker);
    return [
      {
        value: "",
        label: w?.default_model ? `跟随引擎默认 (${w.default_model})` : "跟随引擎默认模型",
        desc: "未指定时使用该引擎当前默认模型",
      },
      ...(w?.models ?? []).map((m) => ({
        value: m.id,
        label: m.label || m.id,
        desc: m.provider ? `${m.provider} · ${m.id}` : m.id,
      })),
    ];
  }, [superCfg, workers]);

  const handleSaveSuperBrain = async () => {
    if (!superCfg) return;
    setSavingSuper(true);
    setErrorMsg("");
    try {
      const saved = await apiFetch<SuperRoutingConfig>("/api/v1/super/routing", {
        method: "PUT",
        body: JSON.stringify({ ...superCfg, apply_to_brain: true }),
      });
      setSuperCfg(saved);
      setSuperDirty(false);
      notify(
        `中枢主脑已热切换为 ${ENGINE_LABELS[saved.brain_worker] || saved.brain_worker}${
          saved.brain_model ? ` · ${saved.brain_model}` : ""
        }`
      );
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "保存中枢主脑配置失败");
    } finally {
      setSavingSuper(false);
    }
  };

  const handleResetSuperBrain = async () => {
    setResettingSuper(true);
    setErrorMsg("");
    try {
      const saved = await apiFetch<SuperRoutingConfig>("/api/v1/super/routing/reset", {
        method: "POST",
      });
      setSuperCfg(saved);
      setSuperDirty(false);
      notify("已恢复推荐中枢主脑配置");
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "恢复默认主脑失败");
    } finally {
      setResettingSuper(false);
    }
  };

  if (loading && !policy) {
    return (
      <div className="empty-card">
        <Loader2 size={20} className="spin" />
        <p>正在加载合规路由与护栏策略...</p>
      </div>
    );
  }

  return (
    <div style={{ maxWidth: 960, display: "flex", flexDirection: "column", gap: 16 }}>
      {/* Header */}
      <div
        style={{
          display: "flex",
          alignItems: "flex-start",
          justifyContent: "space-between",
          gap: 12,
          flexWrap: "wrap",
        }}
      >
        <div>
          <h2 className="ax-page-title">合规感知智能路由与护栏</h2>
          <p className="ax-page-subtitle">
            统一管控企业合规引擎与个人订阅引擎的信任分层、护栏拦截模式、自然语言路由准则（同步至{" "}
            <code className="ax-mono">ROUTER.md</code>）及确定性分流规则。
          </p>
        </div>
        <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
          <button
            type="button"
            className="ax-btn ax-btn-primary"
            disabled={saving || !policy}
            onClick={() => void handleSavePolicy()}
          >
            {saving ? <Loader2 size={14} className="spin" /> : <Save size={14} />}
            <span>{dirty ? "保存策略 *" : "保存策略"}</span>
          </button>
        </div>
      </div>

      {toast && (
        <div className="feishu-toast" style={{ display: "flex", alignItems: "center", gap: 8 }}>
          <CheckCircle2 size={14} />
          <span>{toast}</span>
        </div>
      )}
      {errorMsg && (
        <div
          className="ax-guard-banner is-block"
          style={{ margin: 0 }}
          role="alert"
        >
          <ShieldAlert size={16} />
          <div className="ax-guard-banner-body">
            <div className="ax-guard-banner-msg">{errorMsg}</div>
          </div>
        </div>
      )}

      {policy && (
        <>
          {/* 1. Guardrail Mode */}
          <section className="ax-card">
            <div className="ax-card-title">
              <ShieldCheck size={16} />
              <span>护栏模式 (Guardrail Mode)</span>
            </div>
            <p className="ax-card-desc">
              控制当飞书/企业项目上下文命中个人订阅引擎时的行为策略。保存后实时生效于 Web 控制台、飞书机器人与中枢主脑派活。
            </p>

            <div className="ax-grid-3" style={{ marginTop: 14 }}>
              {GUARDRAIL_OPTIONS.map((opt) => {
                const active = policy.guardrail_mode === opt.value;
                return (
                  <button
                    key={opt.value}
                    type="button"
                    onClick={() =>
                      updatePolicy((prev) => ({ ...prev, guardrail_mode: opt.value }))
                    }
                    style={{
                      textAlign: "left",
                      padding: "12px 14px",
                      borderRadius: 10,
                      border: `1px solid ${active ? "var(--accent)" : "var(--border)"}`,
                      background: active ? "var(--surface-elev)" : "var(--surface)",
                      boxShadow: active ? "var(--shadow-sm)" : "none",
                      cursor: "pointer",
                      display: "flex",
                      flexDirection: "column",
                      gap: 5,
                      transition: "border-color 0.14s ease, background 0.14s ease",
                    }}
                  >
                    <div
                      style={{
                        display: "flex",
                        alignItems: "center",
                        justifyContent: "space-between",
                        gap: 6,
                      }}
                    >
                      <strong style={{ fontSize: 13, color: "var(--text-strong)" }}>
                        {opt.label}
                      </strong>
                      {active && (
                        <CheckCircle2 size={14} style={{ color: "var(--accent)", flexShrink: 0 }} />
                      )}
                    </div>
                    <span style={{ fontSize: 12, color: "var(--muted)", lineHeight: 1.45 }}>
                      {opt.desc}
                    </span>
                  </button>
                );
              })}
            </div>
          </section>

          {/* 2. Default Engines & Trust Tiers */}
          <section className="ax-card">
            <div className="ax-card-title">
              <Shield size={16} />
              <span>默认合规引擎与引擎信任分层</span>
            </div>
            <p className="ax-card-desc">
              标记每个引擎的信任边界（<strong style={{ color: "var(--ax-corp-fg)" }}>企业合规 corp</strong> vs{" "}
              <strong style={{ color: "var(--ax-personal-fg)" }}>个人订阅 personal</strong>），并指定两个分区的默认首选引擎。
            </p>

            <div className="ax-grid-2" style={{ marginTop: 14 }}>
              <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                <label style={{ fontSize: 12, fontWeight: 600, color: "var(--text-secondary)" }}>
                  默认企业合规引擎 (default_corp_engine)
                </label>
                <SelectMenu
                  value={policy.default_corp_engine || "pi"}
                  options={corpEngineOptions}
                  menuTitle="选择默认企业合规引擎"
                  onChange={(v) =>
                    updatePolicy((prev) => ({ ...prev, default_corp_engine: v }))
                  }
                />
              </div>
              <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                <label style={{ fontSize: 12, fontWeight: 600, color: "var(--text-secondary)" }}>
                  默认个人订阅引擎 (default_personal_engine)
                </label>
                <SelectMenu
                  value={policy.default_personal_engine || "codex"}
                  options={personalEngineOptions}
                  menuTitle="选择默认个人订阅引擎"
                  onChange={(v) =>
                    updatePolicy((prev) => ({ ...prev, default_personal_engine: v }))
                  }
                />
              </div>
            </div>

            <div className="ax-grid-2" style={{ marginTop: 14 }}>
              {engineList.map((eng) => {
                const isCorp = eng.trust_tier === "corp";
                return (
                  <div
                    key={eng.name}
                    style={{
                      padding: "12px 14px",
                      borderRadius: 10,
                      border: "1px solid var(--border)",
                      background: eng.enabled ? "var(--surface)" : "var(--rail-bg)",
                      opacity: eng.enabled ? 1 : 0.68,
                      display: "flex",
                      flexDirection: "column",
                      gap: 10,
                    }}
                  >
                    <div
                      style={{
                        display: "flex",
                        alignItems: "center",
                        justifyContent: "space-between",
                        gap: 8,
                      }}
                    >
                      <div style={{ display: "flex", alignItems: "center", gap: 8, minWidth: 0 }}>
                        <span className={`engine-dot w-${eng.name}`} />
                        <strong style={{ fontSize: 13, color: "var(--text-strong)" }}>
                          {ENGINE_LABELS[eng.name] || eng.name}
                        </strong>
                        <code className="ax-mono" style={{ fontSize: 11, color: "var(--muted)" }}>
                          {eng.name}
                        </code>
                      </div>
                      <label
                        style={{
                          display: "inline-flex",
                          alignItems: "center",
                          gap: 5,
                          fontSize: 12,
                          color: "var(--text-secondary)",
                          cursor: "pointer",
                        }}
                      >
                        <input
                          type="checkbox"
                          checked={eng.enabled}
                          onChange={(e) =>
                            updateEngineProfile(eng.name, { enabled: e.target.checked })
                          }
                        />
                        <span>启用</span>
                      </label>
                    </div>

                    <div
                      className="ax-segmented"
                      style={{
                        width: "100%",
                        display: "grid",
                        gridTemplateColumns: "repeat(2, minmax(0, 1fr))",
                      }}
                    >
                      <button
                        type="button"
                        className={`ax-segmented-btn ${isCorp ? "is-active" : ""}`}
                        onClick={() => updateEngineProfile(eng.name, { trust_tier: "corp" })}
                        style={{
                          display: "inline-flex",
                          alignItems: "center",
                          justifyContent: "center",
                          gap: 5,
                          minWidth: 0,
                        }}
                      >
                        <Building2 size={12} style={{ flexShrink: 0 }} />
                        <span>企业合规</span>
                      </button>
                      <button
                        type="button"
                        className={`ax-segmented-btn ${!isCorp ? "is-active" : ""}`}
                        onClick={() => updateEngineProfile(eng.name, { trust_tier: "personal" })}
                        style={{
                          display: "inline-flex",
                          alignItems: "center",
                          justifyContent: "center",
                          gap: 5,
                          minWidth: 0,
                        }}
                      >
                        <Lock size={12} style={{ flexShrink: 0 }} />
                        <span>个人订阅</span>
                      </button>
                    </div>

                    <input
                      className="ax-input"
                      value={eng.specialty || ""}
                      placeholder="擅长领域说明（写入 ROUTER.md 供主脑派活参考）"
                      onChange={(e) =>
                        updateEngineProfile(eng.name, { specialty: e.target.value })
                      }
                    />
                  </div>
                );
              })}
            </div>
          </section>

          {/* 3. Natural Language Rules */}
          <section className="ax-card">
            <div
              style={{
                display: "flex",
                alignItems: "center",
                justifyContent: "space-between",
                gap: 8,
                flexWrap: "wrap",
              }}
            >
              <div className="ax-card-title">
                <Sparkles size={16} />
                <span>自然语言路由准则 (ROUTER.md)</span>
              </div>
              <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                {NATURAL_RULE_TEMPLATES.map((tpl) => (
                  <button
                    key={tpl.label}
                    type="button"
                    className="ax-btn ax-btn-sm"
                    onClick={() =>
                      updatePolicy((prev) => ({ ...prev, natural_rules: tpl.text }))
                    }
                  >
                    {tpl.label}
                  </button>
                ))}
              </div>
            </div>
            <p className="ax-card-desc">
              用自然语言描述你的派活偏好与合规底线，保存后自动编译同步进 Axon Core 的{" "}
              <code className="ax-mono">~/.axon/router/ROUTER.md</code>。
            </p>
            <textarea
              className="ax-textarea"
              rows={4}
              style={{ marginTop: 10 }}
              value={policy.natural_rules || ""}
              placeholder="例如：涉及飞书/公司内网/业务告警一律走企业合规引擎（Pi/DeepSeek），通用编程/个人学习优先走个人订阅 Claude/Codex/Gemini/Agy。"
              onChange={(e) =>
                updatePolicy((prev) => ({ ...prev, natural_rules: e.target.value }))
              }
            />
          </section>

          {/* 4. Quick Deterministic Rules */}
          <section className="ax-card">
            <div
              style={{
                display: "flex",
                alignItems: "center",
                justifyContent: "space-between",
                gap: 8,
                flexWrap: "wrap",
              }}
            >
              <div>
                <div className="ax-card-title">
                  <GitBranch size={16} />
                  <span>快捷确定性规则 ({(policy.quick_rules ?? []).length})</span>
                </div>
                <p className="ax-card-desc">
                  按入口来源或关键词精确命中，优先级高于默认分区策略，支持开启单条规则严格锁定。
                </p>
              </div>
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                onClick={() => {
                  setRuleError("");
                  setAddingRule((v) => !v);
                }}
              >
                <Plus size={13} />
                <span>{addingRule ? "收起表单" : "添加快捷规则"}</span>
              </button>
            </div>

            {addingRule && (
              <div
                style={{
                  marginTop: 12,
                  padding: 14,
                  borderRadius: 10,
                  border: "1px solid var(--border-strong)",
                  background: "var(--rail-bg)",
                  display: "flex",
                  flexDirection: "column",
                  gap: 10,
                }}
              >
                <div className="ax-grid-2">
                  <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
                    <label style={{ fontSize: 12, color: "var(--text-secondary)" }}>规则名称 *</label>
                    <input
                      className="ax-input"
                      placeholder="例如：内部告警强合规"
                      value={ruleName}
                      onChange={(e) => {
                        setRuleName(e.target.value);
                        if (ruleError) setRuleError("");
                      }}
                    />
                  </div>
                  <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
                    <label style={{ fontSize: 12, color: "var(--text-secondary)" }}>匹配入口来源</label>
                    <SelectMenu
                      value={ruleSource}
                      options={SOURCE_OPTIONS}
                      onChange={(v) => {
                        setRuleSource(v);
                        if (ruleError) setRuleError("");
                      }}
                    />
                  </div>
                </div>

                <div className="ax-grid-3">
                  <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
                    <label style={{ fontSize: 12, color: "var(--text-secondary)" }}>
                      关键词（逗号分隔，可选）
                    </label>
                    <input
                      className="ax-input"
                      placeholder="如：OOM, 告警, panic"
                      value={ruleKeywords}
                      onChange={(e) => {
                        setRuleKeywords(e.target.value);
                        if (ruleError) setRuleError("");
                      }}
                    />
                  </div>
                  <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
                    <label style={{ fontSize: 12, color: "var(--text-secondary)" }}>目标分区</label>
                    <SelectMenu
                      value={ruleZone}
                      options={ZONE_OPTIONS}
                      onChange={(v) => setRuleZone(v === "personal" ? "personal" : "corp")}
                    />
                  </div>
                  <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
                    <label style={{ fontSize: 12, color: "var(--text-secondary)" }}>首选引擎（可选）</label>
                    <SelectMenu
                      value={ruleEngine}
                      options={[
                        { value: "", label: "跟随分区默认引擎" },
                        ...allEngineOptions,
                      ]}
                      onChange={setRuleEngine}
                    />
                  </div>
                </div>

                {ruleError && (
                  <div
                    role="alert"
                    style={{
                      display: "flex",
                      alignItems: "center",
                      gap: 6,
                      padding: "8px 10px",
                      borderRadius: 8,
                      border: "1px solid rgba(220, 38, 38, 0.35)",
                      background: "var(--red-soft)",
                      color: "var(--red)",
                      fontSize: 12.5,
                    }}
                  >
                    <ShieldAlert size={14} style={{ flexShrink: 0 }} />
                    <span>{ruleError}</span>
                  </div>
                )}

                <div
                  style={{
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    gap: 10,
                    flexWrap: "wrap",
                  }}
                >
                  <label
                    style={{
                      display: "inline-flex",
                      alignItems: "center",
                      gap: 6,
                      fontSize: 12.5,
                      color: "var(--text)",
                      cursor: "pointer",
                    }}
                  >
                    <input
                      type="checkbox"
                      checked={ruleStrictLock}
                      onChange={(e) => setRuleStrictLock(e.target.checked)}
                    />
                    <span>开启严格锁定 (strict_lock)：命中该规则时强制拦截个人订阅引擎</span>
                  </label>

                  <div style={{ display: "flex", gap: 8 }}>
                    <button
                      type="button"
                      className="ax-btn ax-btn-sm"
                      onClick={() => {
                        setRuleError("");
                        setAddingRule(false);
                      }}
                    >
                      取消
                    </button>
                    <button
                      type="button"
                      className="ax-btn ax-btn-sm ax-btn-primary"
                      onClick={handleAddQuickRule}
                    >
                      <Plus size={13} />
                      <span>确认添加</span>
                    </button>
                  </div>
                </div>
              </div>
            )}

            {(policy.quick_rules ?? []).length === 0 ? (
              <div
                style={{
                  marginTop: 12,
                  padding: "16px 14px",
                  borderRadius: 10,
                  border: "1px dashed var(--border)",
                  fontSize: 12.5,
                  color: "var(--muted)",
                  textAlign: "center",
                }}
              >
                暂无快捷确定性规则。点击右上角「添加快捷规则」可按飞书群聊/告警/关键词定制分流。
              </div>
            ) : (
              <div style={{ marginTop: 12, display: "flex", flexDirection: "column", gap: 8 }}>
                {(policy.quick_rules ?? []).map((r) => (
                  <div
                    key={r.id}
                    style={{
                      display: "flex",
                      alignItems: "center",
                      justifyContent: "space-between",
                      gap: 12,
                      padding: "10px 12px",
                      borderRadius: 10,
                      border: "1px solid var(--border)",
                      background: "var(--surface)",
                      flexWrap: "wrap",
                    }}
                  >
                    <div style={{ display: "flex", flexDirection: "column", gap: 4, minWidth: 0, flex: 1 }}>
                      <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                        <strong style={{ fontSize: 13, color: "var(--text-strong)" }}>{r.name}</strong>
                        <ComplianceBadge tier={r.target_zone || "corp"} compact />
                        {r.preferred_engine && (
                          <span className="ax-badge ax-badge-general">
                            首选: {ENGINE_LABELS[r.preferred_engine] || r.preferred_engine}
                          </span>
                        )}
                        {r.strict_lock && (
                          <span
                            className="ax-badge"
                            style={{
                              color: "var(--red)",
                              background: "var(--red-soft)",
                              borderColor: "rgba(220,38,38,0.3)",
                            }}
                          >
                            严格锁定
                          </span>
                        )}
                      </div>
                      <div style={{ fontSize: 12, color: "var(--muted)", display: "flex", gap: 10, flexWrap: "wrap" }}>
                        <span>来源: {r.match_source || "任意"}</span>
                        {r.match_keywords && r.match_keywords.length > 0 && (
                          <span>关键词: {r.match_keywords.join(" / ")}</span>
                        )}
                      </div>
                    </div>
                    <button
                      type="button"
                      className="ax-icon-btn"
                      title="删除该规则"
                      onClick={() => handleDeleteQuickRule(r.id)}
                    >
                      <Trash2 size={14} />
                    </button>
                  </div>
                ))}
              </div>
            )}
          </section>

          {/* 5. Live Routing Simulator */}
          <section className="ax-card">
            <div className="ax-card-title">
              <FlaskConical size={16} />
              <span>实时路由模拟器 (Live Simulator)</span>
            </div>
            <p className="ax-card-desc">
              模拟线上请求验证当前已保存的策略（先点击右上角「保存策略」以测试最新改动）。
            </p>

            <div className="ax-grid-2" style={{ marginTop: 12 }}>
              <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
                <label style={{ fontSize: 12, color: "var(--text-secondary)" }}>请求入口 (surface)</label>
                <SelectMenu
                  value={simSurface}
                  options={SIM_SURFACE_OPTIONS}
                  onChange={setSimSurface}
                />
              </div>
              <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
                <label style={{ fontSize: 12, color: "var(--text-secondary)" }}>
                  用户显式指定引擎（可选）
                </label>
                <SelectMenu
                  value={simExplicitEngine}
                  options={[
                    { value: "", label: "自动路由（不显式指定）", desc: "由合规路由自动决策" },
                    ...allEngineOptions,
                  ]}
                  onChange={setSimExplicitEngine}
                />
              </div>
            </div>

            <div style={{ display: "flex", gap: 8, marginTop: 10, flexWrap: "wrap" }}>
              <input
                className="ax-input"
                style={{ flex: 1, minWidth: 220 }}
                value={simPrompt}
                placeholder="输入示例提示词测试关键词匹配与合规护栏..."
                onChange={(e) => setSimPrompt(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") {
                    e.preventDefault();
                    void handleSimulate();
                  }
                }}
              />
              <button
                type="button"
                className="ax-btn ax-btn-primary"
                disabled={simRunning}
                onClick={() => void handleSimulate()}
              >
                {simRunning ? <Loader2 size={14} className="spin" /> : <FlaskConical size={14} />}
                <span>模拟路由</span>
              </button>
            </div>

            {simResult && (
              <div
                style={{
                  marginTop: 12,
                  padding: "12px 14px",
                  borderRadius: 10,
                  border: "1px solid var(--border)",
                  background: "var(--rail-bg)",
                  display: "flex",
                  flexDirection: "column",
                  gap: 8,
                }}
              >
                <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap", fontSize: 13 }}>
                  <span style={{ color: "var(--muted)" }}>生效分区:</span>
                  <ComplianceBadge tier={simResult.effective_zone} />
                  <span style={{ color: "var(--muted)", marginLeft: 4 }}>推荐引擎:</span>
                  <strong className="ax-mono" style={{ color: "var(--text-strong)" }}>
                    {simResult.recommended_engine
                      ? `${ENGINE_LABELS[simResult.recommended_engine] || simResult.recommended_engine} (${simResult.recommended_engine})`
                      : "未指定"}
                  </strong>
                  <span style={{ color: "var(--muted)", marginLeft: 4 }}>护栏判定:</span>
                  <code className="ax-mono" style={{ fontSize: 12 }}>
                    {simResult.guard_action}
                  </code>
                </div>
                <div style={{ fontSize: 12.5, color: "var(--text-secondary)" }}>
                  判定依据：{simResult.reason}
                  {simResult.matched_rule_name ? ` · 命中规则「${simResult.matched_rule_name}」` : ""}
                </div>
                <div style={{ margin: "0 -16px" }}>
                  <ZoneGuardBanner
                    result={simResult}
                    onSwitchRecommended={(eng) => void handleSimulate(eng)}
                  />
                </div>
              </div>
            )}
          </section>

          {/* 6. Super Core Brain Config (/api/v1/super/routing) */}
          {superCfg && (
            <section className="ax-card">
              <div
                style={{
                  display: "flex",
                  alignItems: "flex-start",
                  justifyContent: "space-between",
                  gap: 10,
                  flexWrap: "wrap",
                }}
              >
                <div>
                  <div className="ax-card-title">
                    <Brain size={16} />
                    <span>中枢主脑模型配置 (Axon Core)</span>
                  </div>
                  <p className="ax-card-desc">
                    配置 Axon Core 中枢主脑使用的引擎、模型与思考深度，保存后热切生效。
                  </p>
                </div>
                <div style={{ display: "flex", gap: 8 }}>
                  <button
                    type="button"
                    className="ax-btn ax-btn-sm"
                    disabled={resettingSuper}
                    onClick={() => void handleResetSuperBrain()}
                  >
                    {resettingSuper ? <Loader2 size={13} className="spin" /> : <RotateCcw size={13} />}
                    <span>恢复推荐</span>
                  </button>
                  <button
                    type="button"
                    className="ax-btn ax-btn-sm ax-btn-primary"
                    disabled={savingSuper}
                    onClick={() => void handleSaveSuperBrain()}
                  >
                    {savingSuper ? <Loader2 size={13} className="spin" /> : <Save size={13} />}
                    <span>{superDirty ? "保存主脑 *" : "保存主脑"}</span>
                  </button>
                </div>
              </div>

              <div className="ax-grid-3" style={{ marginTop: 12 }}>
                <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
                  <label style={{ fontSize: 12, color: "var(--text-secondary)" }}>中枢主脑引擎</label>
                  <SelectMenu
                    value={superCfg.brain_worker}
                    options={allEngineOptions}
                    onChange={(v) => {
                      setSuperCfg((prev) =>
                        prev ? { ...prev, brain_worker: v, brain_model: "" } : prev
                      );
                      setSuperDirty(true);
                    }}
                  />
                </div>
                <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
                  <label style={{ fontSize: 12, color: "var(--text-secondary)" }}>指定模型</label>
                  <SelectMenu
                    value={superCfg.brain_model || ""}
                    options={brainModelOptions}
                    onChange={(v) => {
                      setSuperCfg((prev) => (prev ? { ...prev, brain_model: v } : prev));
                      setSuperDirty(true);
                    }}
                  />
                </div>
                <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
                  <label style={{ fontSize: 12, color: "var(--text-secondary)" }}>思考强度</label>
                  <SelectMenu
                    value={superCfg.brain_thinking || "high"}
                    options={THINKING_OPTIONS}
                    onChange={(v) => {
                      setSuperCfg((prev) => (prev ? { ...prev, brain_thinking: v } : prev));
                      setSuperDirty(true);
                    }}
                  />
                </div>
              </div>
            </section>
          )}
        </>
      )}
    </div>
  );
}
