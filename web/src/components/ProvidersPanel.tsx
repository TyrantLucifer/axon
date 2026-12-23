import { useCallback, useEffect, useMemo, useState } from "react";
import {
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Download,
  Eye,
  Globe,
  KeyRound,
  Layers,
  Loader2,
  Lock,
  Pencil,
  Plus,
  RefreshCw,
  RotateCcw,
  Shield,
  ShieldCheck,
  Trash2,
  Wifi,
  X,
} from "lucide-react";
import {
  applyProviderSync,
  deleteModelProvider,
  getProvidersOverview,
  importLocalProviders,
  previewProviderSync,
  restoreProviderTarget,
  saveModelProvider,
  testModelProvider,
  testUnsavedModelProvider,
  updateProviderTargetBinding,
} from "../api/client";
import type {
  ModelProvider,
  ProviderModelSpec,
  ProviderPresetTemplate,
  ProviderProbeResult,
  ProvidersOverview,
  ProviderSyncPlan,
  ProviderTargetStatus,
  TargetBinding,
} from "../types";
import { SelectMenu, type SelectOption } from "./SelectMenu";

interface Props {
  onChanged?: () => void;
}

const PROTOCOL_OPTIONS = [
  { value: "anthropic-messages", label: "Anthropic Messages", desc: "兼容 Pi / DSH / Claude Code" },
  { value: "openai-responses", label: "OpenAI Responses", desc: "兼容 Pi / DSH / Codex" },
  { value: "openai-completions", label: "OpenAI Chat Completions", desc: "通用 OpenAI 兼容接口" },
  { value: "google-generative-ai", label: "Google Gemini", desc: "Google Generative AI 接口" },
];

const PROTOCOL_SHORT: Record<string, string> = {
  "anthropic-messages": "Anthropic",
  "openai-responses": "OpenAI Responses",
  "openai-completions": "OpenAI Chat",
  "google-generative-ai": "Google Gemini",
};

const TRUST_TIER_OPTIONS = [
  { value: "general", label: "通用外部 (general)", desc: "公网商业 API 或个人接口" },
  { value: "corp", label: "企业内网 (corp)", desc: "公司合规内网模型网关" },
];

const AUTH_TYPE_OPTIONS = [
  { value: "bearer", label: "Bearer Token", desc: "Authorization: Bearer <key>" },
  { value: "x-api-key", label: "x-api-key", desc: "Anthropic 官方 Header 模式" },
  { value: "none", label: "无鉴权", desc: "本地或免密内网端点" },
];

function protocolLabel(proto: string): string {
  return PROTOCOL_SHORT[proto] || proto;
}

function formatHeadersText(headers?: Record<string, string>): string {
  if (!headers) return "";
  return Object.entries(headers)
    .map(([k, v]) => `${k}: ${v}`)
    .join("\n");
}

function parseHeadersText(raw: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const line of raw.split("\n")) {
    const trimmed = line.trim();
    if (!trimmed) continue;
    const sep = trimmed.includes(":") ? ":" : trimmed.includes("=") ? "=" : "";
    if (!sep) continue;
    const idx = trimmed.indexOf(sep);
    const k = trimmed.slice(0, idx).trim();
    const v = trimmed.slice(idx + 1).trim();
    if (k) out[k] = v;
  }
  return out;
}

const CONTEXT_PRESET_OPTIONS: SelectOption[] = [
  { value: "", label: "跟随默认 / 未设置", desc: "使用 Provider 默认值或引擎内置兜底" },
  { value: "128000", label: "128K", desc: "128,000 tokens" },
  { value: "200000", label: "200K", desc: "200,000 tokens" },
  { value: "256000", label: "256K", desc: "256,000 tokens" },
  { value: "500000", label: "500K", desc: "500,000 tokens" },
  { value: "1000000", label: "1M", desc: "1,000,000 tokens" },
];

const MAX_TOKENS_PRESET_OPTIONS: SelectOption[] = [
  { value: "", label: "跟随默认 / 未设置", desc: "不单独覆写最大输出" },
  { value: "8192", label: "8K", desc: "8,192 tokens" },
  { value: "16384", label: "16K", desc: "16,384 tokens" },
  { value: "32768", label: "32K", desc: "32,768 tokens" },
  { value: "65536", label: "64K", desc: "65,536 tokens" },
  { value: "131072", label: "128K", desc: "131,072 tokens" },
];

function formatTokenShort(n?: number): string {
  if (!n || n <= 0) return "";
  if (n === 1048576 || n === 1_000_000) return "1M";
  if (n === 2097152 || n === 2_000_000) return "2M";
  if (n >= 1_000_000) {
    const m = n / 1_000_000;
    return Number.isInteger(m) ? `${m}M` : `${m.toFixed(1)}M`;
  }
  if (n >= 1024 && n % 1024 === 0) {
    return `${n / 1024}K`;
  }
  if (n >= 1000) {
    return `${Math.round(n / 1000)}K`;
  }
  return String(n);
}

function parseTokenAmount(raw: string): number {
  const s = raw.trim().toLowerCase().replace(/,/g, "");
  if (!s) return 0;
  const m = /^(\d+(?:\.\d+)?)\s*([km])?$/.exec(s);
  if (!m) {
    const plain = Number.parseInt(s, 10);
    return Number.isFinite(plain) && plain > 0 ? plain : 0;
  }
  const num = Number.parseFloat(m[1]);
  if (!Number.isFinite(num) || num <= 0) return 0;
  if (m[2] === "m") return Math.round(num * 1_000_000);
  if (m[2] === "k") return Math.round(num * 1000);
  return Math.round(num);
}

function formatModelsText(models?: ProviderModelSpec[]): string {
  if (!models || models.length === 0) return "";
  return models
    .map((m) => {
      const parts = [m.id];
      const name = m.name && m.name !== m.id ? m.name : "";
      const ctx = m.context_window ? String(m.context_window) : "";
      const maxOut = m.max_tokens ? String(m.max_tokens) : "";
      if (maxOut) {
        parts.push(name, ctx, maxOut);
      } else if (ctx) {
        parts.push(name, ctx);
      } else if (name) {
        parts.push(name);
      }
      return parts.join(" | ");
    })
    .join("\n");
}

function parseModelsText(raw: string, existing?: ProviderModelSpec[]): ProviderModelSpec[] {
  const prevById = new Map<string, ProviderModelSpec>();
  for (const m of existing ?? []) {
    prevById.set(m.id, m);
  }
  const seen = new Set<string>();
  const out: ProviderModelSpec[] = [];
  for (const line of raw.split("\n")) {
    const trimmed = line.trim();
    if (!trimmed) continue;
    const parts = trimmed.split("|").map((s) => s.trim());
    const id = parts[0];
    if (!id || seen.has(id)) continue;
    seen.add(id);
    const prev = prevById.get(id);
    const prevCtx = prev?.context_window ?? 0;
    const prevMax = prev?.max_tokens ?? 0;
    const parsedCtx = parts[2] !== undefined ? parseTokenAmount(parts[2]) : prevCtx;
    const parsedMax = parts[3] !== undefined ? parseTokenAmount(parts[3]) : prevMax;
    const specChanged = parsedCtx !== prevCtx || parsedMax !== prevMax;
    out.push({
      ...(prev ?? {}),
      id,
      name: parts[1] !== undefined ? parts[1] : prev?.name || "",
      context_window: parsedCtx || undefined,
      max_tokens: parsedMax || undefined,
      meta_source: specChanged ? "manual" : prev?.meta_source,
    });
  }
  return out;
}

function mergeSpecFromAPI(
  existing: ProviderModelSpec,
  apiSpec: ProviderModelSpec
): { merged: ProviderModelSpec; changed: boolean } {
  const isAPIManaged = existing.meta_source === "api";
  const isManualLocked = existing.meta_source === "manual";
  const next: ProviderModelSpec = { ...existing };
  let changed = false;

  if (!next.name && apiSpec.name) {
    next.name = apiSpec.name;
    changed = true;
  }
  if (!isManualLocked) {
    // Only overwrite existing positive values when previously sourced from API;
    // preserve legacy/imported positive values and only backfill missing fields.
    if (
      apiSpec.context_window &&
      apiSpec.context_window > 0 &&
      ((!next.context_window || next.context_window <= 0) ||
        (isAPIManaged && next.context_window !== apiSpec.context_window))
    ) {
      next.context_window = apiSpec.context_window;
      if (!next.meta_source || isAPIManaged) {
        next.meta_source = "api";
      }
      changed = true;
    }
    if (
      apiSpec.max_tokens &&
      apiSpec.max_tokens > 0 &&
      ((!next.max_tokens || next.max_tokens <= 0) ||
        (isAPIManaged && next.max_tokens !== apiSpec.max_tokens))
    ) {
      next.max_tokens = apiSpec.max_tokens;
      if (!next.meta_source || isAPIManaged) {
        next.meta_source = "api";
      }
      changed = true;
    }
    if (apiSpec.api && !next.api) {
      next.api = apiSpec.api;
      changed = true;
    }
    if (apiSpec.reasoning && !next.reasoning) {
      next.reasoning = true;
      changed = true;
    }
    if (
      apiSpec.thinking_levels &&
      apiSpec.thinking_levels.length > 0 &&
      (!next.thinking_levels || next.thinking_levels.length === 0)
    ) {
      next.thinking_levels = [...apiSpec.thinking_levels];
      changed = true;
    }
  }
  return { merged: next, changed };
}

function normalizeProbeSpecs(res: ProviderProbeResult): ProviderModelSpec[] {
  if (res.discovered_specs && res.discovered_specs.length > 0) {
    return res.discovered_specs;
  }
  return (res.discovered_models ?? []).map((id) => ({ id, meta_source: "api" }));
}

function formatModelDesc(m: ProviderModelSpec, extraPrefix?: string, provider?: ModelProvider): string {
  const parts: string[] = [];
  if (extraPrefix) parts.push(extraPrefix);
  if (m.name && m.name !== m.id) parts.push(m.name);
  if (m.reasoning) parts.push("推理");
  const effCtx = m.context_window || provider?.default_context_window || 0;
  if (effCtx > 0) {
    parts.push(`${formatTokenShort(effCtx)} ctx`);
  }
  const effMax = m.max_tokens || provider?.default_max_tokens || 0;
  if (effMax > 0) {
    parts.push(`${formatTokenShort(effMax)} out`);
  }
  return parts.join(" · ");
}

function metaSourceLabel(m: ProviderModelSpec): { text: string; cls: string } {
  if (m.meta_source === "manual") return { text: "手动", cls: "manual" };
  if (m.meta_source === "api") return { text: "API", cls: "api" };
  if (m.meta_source === "imported") return { text: "导入", cls: "imported" };
  if (m.context_window && m.context_window > 0) return { text: "已配", cls: "imported" };
  return { text: "未设", cls: "unset" };
}

function buildProviderModelOptions(
  provider: ModelProvider | undefined,
  extraModelIDs: string[] = []
): SelectOption[] {
  const defaultHint = provider?.default_model || provider?.models?.[0]?.id || "";
  const opts: SelectOption[] = [
    {
      value: "",
      label: defaultHint ? `跟随供应商默认 (${defaultHint})` : "自动取首个模型",
      desc: provider ? `未单独覆写时使用 ${provider.name} 的默认模型` : "由选定供应商的默认模型决定",
      badge: "默认",
    },
  ];
  const seen = new Set<string>();
  for (const m of provider?.models ?? []) {
    const id = m.id?.trim();
    if (!id || seen.has(id)) continue;
    seen.add(id);
    opts.push({
      value: id,
      label: id,
      desc: formatModelDesc(m, undefined, provider),
      badge: id === provider?.default_model ? "推荐" : undefined,
    });
  }
  const defID = provider?.default_model?.trim();
  if (defID && !seen.has(defID)) {
    seen.add(defID);
    opts.push({
      value: defID,
      label: defID,
      desc: "供应商默认模型",
      badge: "推荐",
    });
  }
  for (const rawID of extraModelIDs) {
    const id = rawID?.trim();
    if (!id || seen.has(id)) continue;
    seen.add(id);
    opts.push({
      value: id,
      label: id,
      desc: "当前生效 / 已保存模型",
      badge: "当前",
    });
  }
  return opts;
}

function emptyDraft(): ModelProvider {
  return {
    id: "",
    name: "",
    preset: "custom",
    protocol: "anthropic-messages",
    base_url: "https://",
    auth: {
      type: "bearer",
      api_key_ref: "",
      api_key_env: "",
      api_key: "",
    },
    headers: {},
    trust_tier: "general",
    enabled: true,
    models: [],
    default_model: "",
    default_context_window: 0,
    default_max_tokens: 0,
    meter_mode: "direct",
  };
}

export function ProvidersPanel({ onChanged }: Props) {
  const [overview, setOverview] = useState<ProvidersOverview | null>(null);
  const [loading, setLoading] = useState(true);
  const [busyAction, setBusyAction] = useState("");
  const [toast, setToast] = useState("");
  const [errorMsg, setErrorMsg] = useState("");

  const [probingId, setProbingId] = useState("");
  const [probeResults, setProbeResults] = useState<Record<string, ProviderProbeResult>>({});
  const [expandedTarget, setExpandedTarget] = useState<string>("");
  const [manualOverrideTarget, setManualOverrideTarget] = useState<ProviderTargetStatus | null>(null);

  const [previewPlans, setPreviewPlans] = useState<ProviderSyncPlan[] | null>(null);
  const [previewTargets, setPreviewTargets] = useState<string[] | undefined>(undefined);
  const [previewOverride, setPreviewOverride] = useState(false);

  const [editorOpen, setEditorOpen] = useState(false);
  const [editingIsNew, setEditingIsNew] = useState(true);
  const [draft, setDraft] = useState<ModelProvider>(emptyDraft());
  const [headersText, setHeadersText] = useState("");
  const [draftModels, setDraftModels] = useState<ProviderModelSpec[]>([]);
  const [bulkTextMode, setBulkTextMode] = useState(false);
  const [modelsText, setModelsText] = useState("");
  const [managedModelFilter, setManagedModelFilter] = useState("");
  const [clearedModelsBackup, setClearedModelsBackup] = useState<ProviderModelSpec[] | null>(null);
  const [draftProbe, setDraftProbe] = useState<ProviderProbeResult | null>(null);
  const [probeEnrichedCount, setProbeEnrichedCount] = useState(0);
  const [discoveredFilter, setDiscoveredFilter] = useState("");
  const [applyingProbeId, setApplyingProbeId] = useState("");
  const [savingDraft, setSavingDraft] = useState(false);
  const [probingDraft, setProbingDraft] = useState(false);

  const notify = (msg: string) => {
    setErrorMsg("");
    setToast(msg);
    window.setTimeout(() => setToast((cur) => (cur === msg ? "" : cur)), 4800);
  };

  const loadOverview = useCallback(async () => {
    setLoading(true);
    try {
      const data = await getProvidersOverview();
      setOverview(data);
    } catch (err) {
      setErrorMsg(`加载模型供应商失败：${err instanceof Error ? err.message : String(err)}`);
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadOverview();
  }, [loadOverview]);

  const providers = overview?.providers ?? [];
  const targets = overview?.targets ?? [];
  const presets = overview?.presets ?? [];

  const stats = useMemo(() => {
    const enabledProviders = providers.filter((p) => p.enabled).length;
    const autoSyncTargets = targets.filter(
      (t) => !t.subscription_only && !t.default_skipped && !t.protected_by_subscription
    ).length;
    const protectedTargets = targets.filter((t) => t.protected_by_subscription || t.subscription_only).length;
    const unmanagedCount = targets.reduce((acc, t) => acc + (t.unmanaged_provider_ids?.length ?? 0), 0);
    return { enabledProviders, autoSyncTargets, protectedTargets, unmanagedCount };
  }, [providers, targets]);

  const activeDraftModels = useMemo(
    () => (bulkTextMode ? parseModelsText(modelsText, draftModels) : draftModels),
    [bulkTextMode, modelsText, draftModels]
  );

  const filteredManagedModels = useMemo(() => {
    const q = managedModelFilter.trim().toLowerCase();
    if (!q) return draftModels;
    return draftModels.filter(
      (m) =>
        m.id.toLowerCase().includes(q) ||
        (m.name ? m.name.toLowerCase().includes(q) : false)
    );
  }, [draftModels, managedModelFilter]);

  const draftDefaultModelOptions = useMemo<SelectOption[]>(() => {
    const firstID = activeDraftModels[0]?.id || "";
    const opts: SelectOption[] = [
      {
        value: "",
        label: firstID ? `自动取列表首项 (${firstID})` : "自动取列表第一项",
        desc: "不指定时默认使用托管模型列表中的第一条",
        badge: "自动",
      },
    ];
    for (const m of activeDraftModels) {
      if (!m.id.trim()) continue;
      opts.push({
        value: m.id,
        label: m.id,
        desc: formatModelDesc(m, undefined, draft),
      });
    }
    return opts;
  }, [activeDraftModels, draft]);

  const discoveredSpecs = useMemo(
    () => (draftProbe?.ok ? normalizeProbeSpecs(draftProbe) : []),
    [draftProbe]
  );

  const draftModelIdSet = useMemo(
    () => new Set(activeDraftModels.map((m) => m.id)),
    [activeDraftModels]
  );

  const filteredDiscoveredSpecs = useMemo(() => {
    const q = discoveredFilter.trim().toLowerCase();
    if (!q) return discoveredSpecs;
    return discoveredSpecs.filter(
      (sp) =>
        sp.id.toLowerCase().includes(q) ||
        (sp.name ? sp.name.toLowerCase().includes(q) : false)
    );
  }, [discoveredSpecs, discoveredFilter]);

  const syncModelsState = useCallback((next: ProviderModelSpec[]) => {
    setDraftModels(next);
    setModelsText(formatModelsText(next));
  }, []);

  const updateDraftModelAt = (idx: number, patch: Partial<ProviderModelSpec>) => {
    const next = draftModels.map((m, i) => (i === idx ? { ...m, ...patch } : m));
    syncModelsState(next);
  };

  const renameDraftModelAt = (idx: number, nextID: string) => {
    const next = draftModels.map((m, i) => (i === idx ? { ...m, id: nextID } : m));
    syncModelsState(next);
  };

  const removeDraftModel = (idx: number) => {
    const next = draftModels.filter((_, i) => i !== idx);
    syncModelsState(next);
  };

  const addBlankDraftModel = () => {
    const next = [...draftModels, { id: "", name: "", meta_source: "manual" as const }];
    syncModelsState(next);
  };

  const toggleDiscoveredSpec = (spec: ProviderModelSpec) => {
    const base = activeDraftModels;
    if (base.some((m) => m.id === spec.id)) {
      syncModelsState(base.filter((m) => m.id !== spec.id));
    } else {
      syncModelsState([...base, { ...spec }]);
    }
  };

  const addMissingDiscoveredSpecs = (specs: ProviderModelSpec[]) => {
    const base = activeDraftModels;
    const seen = new Set(base.map((m) => m.id));
    const additions = specs.filter((sp) => sp.id && !seen.has(sp.id));
    if (additions.length === 0) return;
    setClearedModelsBackup(null);
    syncModelsState([...base, ...additions.map((sp) => ({ ...sp }))]);
  };

  const removeDiscoveredSpecs = (specs: ProviderModelSpec[]) => {
    const removeSet = new Set(specs.map((sp) => sp.id));
    const base = activeDraftModels;
    const next = base.filter((m) => !removeSet.has(m.id));
    if (next.length === base.length) return;
    setClearedModelsBackup(base);
    syncModelsState(next);
  };

  const clearAllDraftModels = () => {
    const base = activeDraftModels;
    if (base.length === 0) return;
    setClearedModelsBackup(base);
    syncModelsState([]);
    setManagedModelFilter("");
  };

  const undoClearDraftModels = () => {
    if (!clearedModelsBackup) return;
    syncModelsState(clearedModelsBackup);
    setClearedModelsBackup(null);
  };

  const applyPresetToDraft = (preset: ProviderPresetTemplate) => {
    const base = emptyDraft();
    base.id = preset.id === "custom" ? "" : preset.id;
    base.name = preset.id === "custom" ? "" : preset.name;
    base.preset = preset.id;
    base.protocol = preset.protocol;
    base.base_url = preset.base_url;
    base.trust_tier = preset.trust_tier;
    base.auth = {
      type: preset.auth_type || "bearer",
      api_key_env: preset.default_env || "",
      api_key_ref: "",
      api_key: "",
    };
    base.headers = preset.default_headers ? { ...preset.default_headers } : {};
    base.models = preset.sample_models ? [...preset.sample_models] : [];
    base.default_model = base.models[0]?.id || "";
    setDraft(base);
    setHeadersText(formatHeadersText(base.headers));
    syncModelsState(base.models);
    setBulkTextMode(false);
    setManagedModelFilter("");
    setClearedModelsBackup(null);
    setDraftProbe(null);
    setProbeEnrichedCount(0);
    setDiscoveredFilter("");
  };

  const openNewProvider = (preset?: ProviderPresetTemplate) => {
    setEditingIsNew(true);
    if (preset) {
      applyPresetToDraft(preset);
    } else if (presets.length > 0) {
      applyPresetToDraft(presets[0]);
    } else {
      const base = emptyDraft();
      setDraft(base);
      setHeadersText("");
      syncModelsState([]);
      setBulkTextMode(false);
      setManagedModelFilter("");
      setDraftProbe(null);
      setProbeEnrichedCount(0);
      setDiscoveredFilter("");
    }
    setEditorOpen(true);
  };

  const openEditProvider = (p: ModelProvider) => {
    setEditingIsNew(false);
    const clonedModels = p.models ? p.models.map((m) => ({ ...m })) : [];
    setDraft({
      ...p,
      auth: {
        ...p.auth,
        api_key: "",
        clear_secret: false,
      },
      headers: p.headers ? { ...p.headers } : {},
      claude_model_map: p.claude_model_map ? { ...p.claude_model_map } : {},
      models: clonedModels,
    });
    setHeadersText(formatHeadersText(p.headers));
    syncModelsState(clonedModels);
    setBulkTextMode(false);
    setManagedModelFilter("");
    setClearedModelsBackup(null);
    setDraftProbe(null);
    setProbeEnrichedCount(0);
    setDiscoveredFilter("");
    setEditorOpen(true);
  };

  const buildDraftPayload = (): ModelProvider => {
    const parsedModels = (bulkTextMode ? parseModelsText(modelsText, draftModels) : draftModels)
      .map((m) => ({ ...m, id: m.id.trim(), name: m.name?.trim() || "" }))
      .filter((m) => m.id !== "");
    const parsedHeaders = parseHeadersText(headersText);
    return {
      ...draft,
      headers: parsedHeaders,
      models: parsedModels,
      default_model: draft.default_model?.trim() || parsedModels[0]?.id || "",
    };
  };

  const handleSaveDraft = async () => {
    setSavingDraft(true);
    setErrorMsg("");
    try {
      const res = await saveModelProvider(buildDraftPayload());
      setOverview(res.overview);
      setEditorOpen(false);
      notify(`已保存供应商「${res.provider.name}」，点击「一键安全同步」即可下发到托管 Agent`);
      onChanged?.();
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : String(err));
    } finally {
      setSavingDraft(false);
    }
  };

  // A-Plan discovery:
  // 1) Always auto-enrich already-managed models with API context_window/max_tokens/reasoning (respecting manual locks).
  // 2) For small gateways (<= 20 models) when managed list is empty, auto-populate all discovered specs.
  // 3) For large gateways (> 20 models, e.g. OpenRouter or enterprise relays), keep managed list clean and show searchable catalog below.
  const handleProbeDraft = async () => {
    setProbingDraft(true);
    setDraftProbe(null);
    setProbeEnrichedCount(0);
    try {
      const res = await testUnsavedModelProvider(buildDraftPayload());
      setDraftProbe(res);
      setDiscoveredFilter("");
      if (res.ok) {
        const specs = normalizeProbeSpecs(res);
        if (specs.length > 0) {
          const byId = new Map<string, ProviderModelSpec>();
          for (const sp of specs) byId.set(sp.id, sp);
          const current = activeDraftModels.filter((m) => m.id.trim() !== "");
          if (current.length === 0 && specs.length <= 20) {
            syncModelsState(specs.map((sp) => ({ ...sp })));
            setProbeEnrichedCount(specs.length);
          } else if (current.length > 0) {
            let enriched = 0;
            const next = current.map((m) => {
              const found = byId.get(m.id);
              if (!found) return m;
              const { merged, changed } = mergeSpecFromAPI(m, found);
              if (changed) enriched++;
              return merged;
            });
            if (enriched > 0) {
              syncModelsState(next);
            }
            setProbeEnrichedCount(enriched);
          }
        }
      }
    } catch (err) {
      setDraftProbe({
        provider_id: draft.id || "draft",
        ok: false,
        latency_ms: 0,
        error: err instanceof Error ? err.message : String(err),
        checked_at: new Date().toISOString(),
      });
    } finally {
      setProbingDraft(false);
    }
  };

  const handleApplyProbedModels = async (p: ModelProvider, probe: ProviderProbeResult, mode: "enrich" | "replace_all") => {
    const specs = normalizeProbeSpecs(probe);
    if (specs.length === 0) return;
    setApplyingProbeId(p.id);
    setErrorMsg("");
    try {
      const byId = new Map<string, ProviderModelSpec>();
      for (const sp of specs) byId.set(sp.id, sp);
      let nextModels: ProviderModelSpec[];
      if (mode === "enrich" && (p.models?.length ?? 0) > 0) {
        nextModels = (p.models ?? []).map((m) => {
          const found = byId.get(m.id);
          return found ? mergeSpecFromAPI(m, found).merged : m;
        });
      } else {
        const prevById = new Map<string, ProviderModelSpec>();
        for (const m of p.models ?? []) prevById.set(m.id, m);
        nextModels = specs.map((sp) => {
          const prev = prevById.get(sp.id);
          return prev ? mergeSpecFromAPI(prev, sp).merged : { ...sp };
        });
      }
      const nextDefault =
        p.default_model && nextModels.some((m) => m.id === p.default_model)
          ? p.default_model
          : nextModels[0]?.id || "";
      const res = await saveModelProvider({
        ...p,
        auth: {
          ...p.auth,
          api_key: "",
          clear_secret: false,
        },
        models: nextModels,
        default_model: nextDefault,
      });
      setOverview(res.overview);
      notify(
        mode === "enrich"
          ? `已用远端 API 元数据更新「${p.name}」的 ${nextModels.length} 个托管模型`
          : `已将「${p.name}」的模型列表同步为最新 ${nextModels.length} 个模型`
      );
      onChanged?.();
    } catch (err) {
      setErrorMsg(`刷新模型列表失败：${err instanceof Error ? err.message : String(err)}`);
    } finally {
      setApplyingProbeId("");
    }
  };

  const handleDeleteProvider = async (p: ModelProvider) => {
    if (!window.confirm(`确认删除托管供应商「${p.name}」(${p.id})？\n删除后重新同步即可从目标 Agent 移除该配置。`)) {
      return;
    }
    setBusyAction(`del:${p.id}`);
    setErrorMsg("");
    try {
      const ov = await deleteModelProvider(p.id);
      setOverview(ov);
      notify(`已删除供应商「${p.name}」`);
      onChanged?.();
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : String(err));
    } finally {
      setBusyAction("");
    }
  };

  const handleProbeSaved = async (p: ModelProvider) => {
    setProbingId(p.id);
    try {
      const res = await testModelProvider(p.id);
      setProbeResults((prev) => ({ ...prev, [p.id]: res }));
      if (res.ok) {
        notify(`${p.name}：${res.message || "连接正常"}`);
      } else {
        setErrorMsg(`${p.name} 探测失败：${res.error || "未知错误"}`);
      }
    } catch (err) {
      setErrorMsg(`${p.name} 探测异常：${err instanceof Error ? err.message : String(err)}`);
    } finally {
      setProbingId("");
    }
  };

  const handleImportLocal = async () => {
    setBusyAction("import");
    setErrorMsg("");
    try {
      const { result, overview: ov } = await importLocalProviders();
      setOverview(ov);
      const importedCount = result.imported?.length ?? 0;
      const updatedCount = result.updated?.length ?? 0;
      if (importedCount === 0 && updatedCount === 0) {
        notify("未在本机 Agent 配置中发现新的自定义 Provider");
      } else {
        notify(`已无损导入 ${importedCount} 个新 Provider、合并更新 ${updatedCount} 个既有 Provider`);
      }
      onChanged?.();
    } catch (err) {
      setErrorMsg(`导入失败：${err instanceof Error ? err.message : String(err)}`);
    } finally {
      setBusyAction("");
    }
  };

  const handlePreviewSync = async (targetList?: string[], allowOverride = false) => {
    setBusyAction(targetList ? `preview:${targetList.join(",")}` : "preview");
    setErrorMsg("");
    try {
      const { plans } = await previewProviderSync({
        targets: targetList,
        allow_subscription_override: allowOverride,
      });
      setPreviewPlans(plans);
      setPreviewTargets(targetList);
      setPreviewOverride(allowOverride);
    } catch (err) {
      setErrorMsg(`生成预览失败：${err instanceof Error ? err.message : String(err)}`);
    } finally {
      setBusyAction("");
    }
  };

  const handleApplySync = async (targetList?: string[], allowOverride = false) => {
    setBusyAction(targetList ? `sync:${targetList.join(",")}` : "sync");
    setErrorMsg("");
    try {
      const { results, overview: ov } = await applyProviderSync({
        targets: targetList,
        allow_subscription_override: allowOverride,
      });
      setOverview(ov);
      setPreviewPlans(null);
      setManualOverrideTarget(null);
      const synced = results.filter((r) => r.status === "synced");
      const skipped = results.filter((r) => r.status === "skipped");
      const blocked = results.filter((r) => r.status === "blocked");
      const failed = results.filter((r) => r.status === "failed");
      if (failed.length > 0) {
        setErrorMsg(`同步部分失败：${failed.map((f) => `${f.label}: ${f.message}`).join("；")}`);
      } else if (blocked.length > 0) {
        setErrorMsg(blocked.map((b) => `${b.label}: ${b.message}`).join("；"));
      } else {
        notify(
          `同步完成：已写入 ${synced.length} 个目标${skipped.length > 0 ? `，自动保护/跳过 ${skipped.length} 个` : ""}`
        );
      }
      onChanged?.();
    } catch (err) {
      setErrorMsg(`同步失败：${err instanceof Error ? err.message : String(err)}`);
    } finally {
      setBusyAction("");
    }
  };

  const handleRestoreTarget = async (target: ProviderTargetStatus) => {
    if (
      !window.confirm(
        `确认将 ${target.label} 恢复为官方订阅/默认模式？\n仅清理 Axon 写入的自定义 Provider 覆盖项，保留个人 OAuth 凭据与 hooks/plugins。`
      )
    ) {
      return;
    }
    setBusyAction(`restore:${target.name}`);
    setErrorMsg("");
    try {
      const { result, overview: ov } = await restoreProviderTarget(target.name);
      setOverview(ov);
      notify(`${target.label}：${result.message}`);
      onChanged?.();
    } catch (err) {
      setErrorMsg(`恢复失败：${err instanceof Error ? err.message : String(err)}`);
    } finally {
      setBusyAction("");
    }
  };

  const handleUpdateBinding = async (
    target: ProviderTargetStatus,
    nextBinding: TargetBinding,
    syncAfter = false
  ) => {
    setBusyAction(`bind:${target.name}`);
    setErrorMsg("");
    try {
      const ov = await updateProviderTargetBinding(target.name, nextBinding);
      setOverview(ov);
      if (!syncAfter) {
        notify(`已保存 ${target.label} 的同步绑定配置（点击「同步配置」写入磁盘）`);
        return;
      }
      if (target.protected_by_subscription) {
        const refreshedTarget = ov.targets.find((x) => x.name === target.name) ?? target;
        setManualOverrideTarget(refreshedTarget);
        notify(`已保存 ${target.label} 绑定，请确认手动同步`);
        return;
      }
      setBusyAction(`sync:${target.name}`);
      const { results, overview: syncedOv } = await applyProviderSync({
        targets: [target.name],
        allow_subscription_override: false,
      });
      setOverview(syncedOv);
      const failed = results.filter((r) => r.status === "failed");
      const blocked = results.filter((r) => r.status === "blocked");
      if (failed.length > 0) {
        setErrorMsg(`同步失败：${failed.map((f) => f.message).join("；")}`);
      } else if (blocked.length > 0) {
        setErrorMsg(blocked.map((b) => b.message).join("；"));
      } else {
        notify(`已保存并同步 ${target.label} 配置到本机`);
      }
      onChanged?.();
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : String(err));
    } finally {
      setBusyAction("");
    }
  };

  const triggerTargetSync = (t: ProviderTargetStatus) => {
    if (t.subscription_only) return;
    if (t.protected_by_subscription) {
      setManualOverrideTarget(t);
      return;
    }
    void handleApplySync([t.name], false);
  };

  const renderTargetPills = (t: ProviderTargetStatus) => {
    if (t.subscription_only) {
      return <span className="engine-pill muted">纯个人订阅 · 跳过</span>;
    }
    if (t.name === "codex") {
      return (
        <span className="engine-pill paused">
          {t.protected_by_subscription ? "个人订阅 · 手动操作" : "默认跳过 · 手动操作"}
        </span>
      );
    }
    if (t.protected_by_subscription) {
      return <span className="engine-pill paused">个人 OAuth 受保护 · 自动跳过</span>;
    }
    if (t.supports_multi_provider) {
      return <span className="engine-pill mounted">全托管 · 多 Provider 共存</span>;
    }
    return <span className="engine-pill mounted">未订阅 · 可直接绑定</span>;
  };

  return (
    <div className="page-scroll">
      <div className="page-container">
        <header className="feishu-header">
          <div>
            <h2>模型供应商</h2>
            <p>
              统一托管 API 供应商并一键安全同步至本地 Agent；自动跳过并保护已登录个人订阅的引擎。
            </p>
          </div>
          <div className="engines-head-actions" style={{ flexShrink: 0 }}>
            <button
              type="button"
              className="btn ghost sm"
              disabled={Boolean(busyAction)}
              onClick={() => void handleImportLocal()}
            >
              {busyAction === "import" ? <Loader2 size={13} className="spin" /> : <Download size={13} />}
              <span>从本地导入</span>
            </button>
            <button
              type="button"
              className="btn ghost sm"
              disabled={Boolean(busyAction) || providers.length === 0}
              onClick={() => void handlePreviewSync()}
            >
              {busyAction === "preview" ? <Loader2 size={13} className="spin" /> : <Eye size={13} />}
              <span>预览变更</span>
            </button>
            <button
              type="button"
              className="btn primary sm"
              disabled={Boolean(busyAction) || providers.length === 0}
              onClick={() => void handleApplySync()}
            >
              {busyAction === "sync" ? <Loader2 size={13} className="spin" /> : <RefreshCw size={13} />}
              <span>一键安全同步</span>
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

        <section className="engines-summary-grid">
          <div className="engines-stat-card">
            <span className="engines-stat-label">已托管供应商</span>
            <strong className="engines-stat-val">
              {stats.enabledProviders} / {providers.length}
            </strong>
            <span className="engines-stat-sub">直连原生配置 · 零代理层</span>
          </div>
          <div className="engines-stat-card">
            <span className="engines-stat-label">自动安全同步</span>
            <strong className="engines-stat-val">{stats.autoSyncTargets}</strong>
            <span className="engines-stat-sub">Pi / DSH / 未订阅 Agent</span>
          </div>
          <div className="engines-stat-card">
            <span className="engines-stat-label">个人订阅守卫</span>
            <strong className="engines-stat-val">{stats.protectedTargets}</strong>
            <span className="engines-stat-sub">OAuth 引擎自动跳过保护</span>
          </div>
          <div className="engines-stat-card">
            <span className="engines-stat-label">待导入本地项</span>
            <strong className={`engines-stat-val ${stats.unmanagedCount > 0 ? "accent" : ""}`}>
              {stats.unmanagedCount}
            </strong>
            <span className="engines-stat-sub">
              {stats.unmanagedCount > 0 ? "可一键无损纳管至 Axon" : "本地配置已全部纳管"}
            </span>
          </div>
        </section>

        {stats.unmanagedCount > 0 && (
          <div className="provider-import-banner">
            <div className="provider-import-banner-text">
              <AlertTriangle size={15} />
              <span>
                检测到本机 Agent 配置中存在 <strong>{stats.unmanagedCount}</strong> 个尚未纳管的 Provider，建议先一键无损导入，之后即可在 Axon 中集中托管覆盖。
              </span>
            </div>
            <button
              type="button"
              className="btn primary sm"
              disabled={Boolean(busyAction)}
              onClick={() => void handleImportLocal()}
            >
              <Download size={13} />
              <span>立即无损导入</span>
            </button>
          </div>
        )}

        {loading && !overview ? (
          <div className="empty-card">
            <Loader2 size={20} className="spin" />
            <p>正在检测本地 Agent 认证状态与供应商配置...</p>
          </div>
        ) : (
          <>
            {/* Section 1: Managed Model Providers */}
            <section className="engines-section">
              <div className="engines-section-head" style={{ justifyContent: "space-between" }}>
                <div style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
                  <h3>已托管供应商</h3>
                  <span className="engines-section-count">{providers.length}</span>
                </div>
                <button
                  type="button"
                  className="btn primary sm"
                  onClick={() => openNewProvider()}
                >
                  <Plus size={13} />
                  <span>新增供应商</span>
                </button>
              </div>

              {providers.length === 0 ? (
                <div className="empty-card">
                  <Layers size={22} />
                  <p>
                    尚未纳管任何模型供应商。你可以从本机现有配置一键无损导入，或新增 OpenAI / Anthropic / Gemini / DeepSeek / OpenRouter / 自定义兼容端点。
                  </p>
                  <div style={{ display: "flex", gap: 8, marginTop: 4 }}>
                    <button
                      type="button"
                      className="btn primary sm"
                      disabled={Boolean(busyAction)}
                      onClick={() => void handleImportLocal()}
                    >
                      <Download size={13} />
                      <span>从本地配置导入</span>
                    </button>
                    <button
                      type="button"
                      className="btn ghost sm"
                      onClick={() => openNewProvider()}
                    >
                      <Plus size={13} />
                      <span>新增供应商</span>
                    </button>
                  </div>
                </div>
              ) : (
                <div className="engines-list">
                  {providers.map((p) => {
                    const probe = probeResults[p.id];
                    return (
                      <article key={p.id} className={`engine-card ${!p.enabled ? "paused" : ""}`}>
                        <div className="engine-card-head">
                          <div className="engine-card-title-group">
                            <div className="engine-card-heading">
                              <div className="engine-card-name-row">
                                <strong>{p.name}</strong>
                                <code className="engine-card-key">{p.id}</code>
                                <span className="engine-pill">{protocolLabel(p.protocol)}</span>
                                <span className={`engine-pill ${p.trust_tier === "corp" ? "mounted" : "subtle"}`}>
                                  {p.trust_tier === "corp" ? "企业内网 (corp)" : "通用外部 (general)"}
                                </span>
                                {!p.enabled && <span className="engine-pill paused">已停用</span>}
                              </div>
                            </div>
                          </div>
                        </div>

                        <div className="engine-card-meta">
                          <div className="engine-meta-item">
                            <Globe size={12} />
                            <span className="engine-meta-mono">{p.base_url}</span>
                          </div>
                          <div className="engine-meta-item">
                            <KeyRound size={12} />
                            <span>
                              {p.auth.has_secret
                                ? p.auth.secret_source === "file"
                                  ? `凭据文件 · ${p.auth.api_key_ref}`
                                  : p.auth.secret_source === "env"
                                  ? `环境变量 · ${p.auth.api_key_env}`
                                  : `托管密钥 · ${p.auth.api_key_masked || "已配置"}`
                                : "未检测到可用密钥"}
                            </span>
                          </div>
                          {(p.models?.length ?? 0) > 0 && (
                            <div className="engine-meta-item">
                              <Layers size={12} />
                              <span>{p.models!.length} 个模型</span>
                            </div>
                          )}
                        </div>

                        {(p.models?.length ?? 0) > 0 && (
                          <div className="provider-chip-row">
                            {p.models!.slice(0, 8).map((m) => {
                              const effCtx = m.context_window || p.default_context_window || 0;
                              return (
                                <span key={m.id} className="provider-chip">
                                  <span>
                                    {m.id}
                                    {m.id === p.default_model ? " ★" : ""}
                                  </span>
                                  {effCtx > 0 && (
                                    <span className="provider-chip-ctx">{formatTokenShort(effCtx)}</span>
                                  )}
                                </span>
                              );
                            })}
                            {p.models!.length > 8 && (
                              <span className="provider-chip">+{p.models!.length - 8}</span>
                            )}
                          </div>
                        )}

                        {probe && (
                          <div className={`provider-probe-banner ${probe.ok ? "ok" : "err"}`}>
                            <div className="provider-probe-banner-main">
                              {probe.ok ? <CheckCircle2 size={13} /> : <AlertTriangle size={13} />}
                              <span>{probe.ok ? probe.message : probe.error}</span>
                            </div>
                            {probe.ok && normalizeProbeSpecs(probe).length > 0 && (
                              <div style={{ display: "inline-flex", gap: 6, flexWrap: "wrap" }}>
                                {(p.models?.length ?? 0) > 0 && (
                                  <button
                                    type="button"
                                    className="btn ghost xs"
                                    disabled={applyingProbeId === p.id}
                                    onClick={() => void handleApplyProbedModels(p, probe, "enrich")}
                                  >
                                    {applyingProbeId === p.id ? (
                                      <Loader2 size={11} className="spin" />
                                    ) : (
                                      <RefreshCw size={11} />
                                    )}
                                    <span>补齐已有模型上下文</span>
                                  </button>
                                )}
                                {normalizeProbeSpecs(probe).length <= 20 ? (
                                  <button
                                    type="button"
                                    className="btn ghost xs"
                                    disabled={applyingProbeId === p.id}
                                    onClick={() => void handleApplyProbedModels(p, probe, "replace_all")}
                                  >
                                    <span>同步全部 ({normalizeProbeSpecs(probe).length})</span>
                                  </button>
                                ) : (
                                  <button
                                    type="button"
                                    className="btn ghost xs"
                                    onClick={() => {
                                      openEditProvider(p);
                                      setDraftProbe(probe);
                                    }}
                                  >
                                    <span>筛选挑选模型</span>
                                  </button>
                                )}
                              </div>
                            )}
                          </div>
                        )}

                        <div className="engine-card-actions">
                          <div className="engine-actions-left">
                            <button
                              type="button"
                              className="btn ghost sm"
                              disabled={probingId === p.id}
                              onClick={() => void handleProbeSaved(p)}
                            >
                              {probingId === p.id ? <Loader2 size={13} className="spin" /> : <Wifi size={13} />}
                              <span>连通性测试</span>
                            </button>
                            <button
                              type="button"
                              className="btn ghost sm"
                              onClick={() => openEditProvider(p)}
                            >
                              <Pencil size={13} />
                              <span>编辑</span>
                            </button>
                          </div>
                          <div className="engine-actions-right">
                            <button
                              type="button"
                              className="btn ghost xs"
                              disabled={busyAction === `del:${p.id}`}
                              onClick={() => void handleDeleteProvider(p)}
                              style={{ color: "var(--red)" }}
                            >
                              <Trash2 size={12} />
                              <span>删除</span>
                            </button>
                          </div>
                        </div>
                      </article>
                    );
                  })}
                </div>
              )}
            </section>

            {/* Section 2: Local Agent Targets & Subscription Guards */}
            <section className="engines-section">
              <div className="engines-section-head" style={{ justifyContent: "space-between" }}>
                <div style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
                  <h3>本地 Agent 同步与订阅守卫</h3>
                  <span className="engines-section-count">{targets.length}</span>
                </div>
                <button
                  type="button"
                  className="btn ghost sm"
                  disabled={loading}
                  onClick={() => void loadOverview()}
                >
                  <RefreshCw size={13} className={loading ? "spin" : ""} />
                  <span>刷新状态</span>
                </button>
              </div>

              <div className="engines-list">
                {targets.map((t) => {
                  const expanded = expandedTarget === t.name;
                  const compatibleProviders = providers.filter(
                    (p) => p.enabled && (t.supported_protocols ?? []).includes(p.protocol)
                  );
                  const selectedSet = new Set(t.binding?.provider_ids ?? []);

                  return (
                    <article
                      key={t.name}
                      className={`engine-card ${t.subscription_only ? "paused" : ""}`}
                    >
                      <div className="engine-card-head">
                        <div className="engine-card-title-group">
                          <span className={`engine-dot w-${t.name}`} />
                          <div className="engine-card-heading">
                            <div className="engine-card-name-row">
                              <strong>{t.label}</strong>
                              <code className="engine-card-key">{t.name}</code>
                              {renderTargetPills(t)}
                              {!t.subscription_only &&
                                !t.protected_by_subscription &&
                                (t.binding?.provider_ids?.length ?? 0) > 0 &&
                                (t.synced_provider_ids?.length ?? 0) === 0 && (
                                  <span className="engine-pill paused">已绑定 · 待同步生效</span>
                                )}
                              {t.supported_protocols && t.supported_protocols.length > 0 && (
                                <span className="engine-pill subtle">
                                  {t.supported_protocols.map(protocolLabel).join(" / ")}
                                </span>
                              )}
                            </div>
                            <p className="engine-card-desc">{t.auth_detail || t.description}</p>
                          </div>
                        </div>
                      </div>

                      {(t.active_provider_id ||
                        t.active_model ||
                        (t.synced_provider_ids?.length ?? 0) > 0 ||
                        (t.unmanaged_provider_ids?.length ?? 0) > 0) && (
                        <div className="engine-card-meta">
                          {t.active_provider_id && (
                            <div className="engine-meta-item">
                              <ShieldCheck size={12} />
                              <span>当前默认：{t.active_provider_id}</span>
                            </div>
                          )}
                          {t.active_model && (
                            <div className="engine-meta-item">
                              <span className="engine-meta-mono">模型：{t.active_model}</span>
                            </div>
                          )}
                          {(t.synced_provider_ids?.length ?? 0) > 0 && (
                            <div className="engine-meta-item">
                              <span>已托管：{t.synced_provider_ids!.join(", ")}</span>
                            </div>
                          )}
                          {(t.unmanaged_provider_ids?.length ?? 0) > 0 && (
                            <span className="provider-chip warn">
                              未纳管：{t.unmanaged_provider_ids!.join(", ")}
                            </span>
                          )}
                        </div>
                      )}

                      {!t.subscription_only && (
                        <div className="engine-card-actions">
                          <div className="engine-actions-left">
                            <button
                              type="button"
                              className={t.protected_by_subscription || t.default_skipped ? "btn ghost sm" : "btn primary sm"}
                              disabled={Boolean(busyAction) || compatibleProviders.length === 0}
                              onClick={() => triggerTargetSync(t)}
                            >
                              {busyAction === `sync:${t.name}` ? (
                                <Loader2 size={13} className="spin" />
                              ) : t.protected_by_subscription ? (
                                <Lock size={13} />
                              ) : (
                                <RefreshCw size={13} />
                              )}
                              <span>
                                {t.name === "codex"
                                  ? "手动同步"
                                  : t.protected_by_subscription
                                  ? "手动接管"
                                  : "同步配置"}
                              </span>
                            </button>
                            <button
                              type="button"
                              className="btn ghost sm"
                              disabled={Boolean(busyAction)}
                              onClick={() => void handlePreviewSync([t.name], false)}
                            >
                              <Eye size={13} />
                              <span>预览变更</span>
                            </button>
                            {t.supports_restore && t.auth_state === "api_provider" && (
                              <button
                                type="button"
                                className="btn ghost sm"
                                disabled={Boolean(busyAction)}
                                onClick={() => void handleRestoreTarget(t)}
                                style={{ color: "var(--amber)" }}
                              >
                                <RotateCcw size={13} />
                                <span>恢复官方订阅</span>
                              </button>
                            )}
                          </div>
                          <div className="engine-actions-right">
                            <button
                              type="button"
                              className="btn ghost xs"
                              onClick={() => setExpandedTarget(expanded ? "" : t.name)}
                            >
                              {expanded ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
                              <span>配置绑定</span>
                            </button>
                          </div>
                        </div>
                      )}

                      {expanded && !t.subscription_only && (
                        <TargetBindingEditor
                          target={t}
                          compatibleProviders={compatibleProviders}
                          selectedSet={selectedSet}
                          saving={busyAction === `bind:${t.name}` || busyAction === `sync:${t.name}`}
                          onSave={(next, syncAfter) => void handleUpdateBinding(t, next, syncAfter)}
                        />
                      )}
                    </article>
                  );
                })}
              </div>
            </section>
          </>
        )}
      </div>

      {/* Modal 1: Create / Edit Model Provider */}
      {editorOpen && (
        <div className="modal-backdrop" role="dialog" aria-modal="true" aria-label="编辑模型供应商">
          <div className="modal-card provider-modal-card">
            <div className="modal-header">
              <h3>{editingIsNew ? "新增模型供应商" : `编辑供应商 · ${draft.id}`}</h3>
              <button
                type="button"
                className="icon-btn"
                onClick={() => setEditorOpen(false)}
                aria-label="关闭"
              >
                <X size={16} />
              </button>
            </div>

            <div className="provider-modal-body">
              {editingIsNew && presets.length > 0 && (
                <div className="field">
                  <span>选择标准协议 / 供应商模板</span>
                  <div className="provider-preset-grid">
                    {presets.map((pr) => (
                      <button
                        key={pr.id}
                        type="button"
                        className={`provider-preset-card ${draft.preset === pr.id ? "is-active" : ""}`}
                        onClick={() => applyPresetToDraft(pr)}
                      >
                        <strong>{pr.name}</strong>
                        <span>{protocolLabel(pr.protocol)}</span>
                      </button>
                    ))}
                  </div>
                </div>
              )}

              <div className="provider-field-row-2">
                <label className="field">
                  <span>Provider ID（唯一标识）</span>
                  <input
                    className="input sm"
                    value={draft.id}
                    disabled={!editingIsNew}
                    placeholder="如 openai / anthropic / deepseek / openrouter"
                    onChange={(e) => setDraft({ ...draft, id: e.target.value })}
                  />
                </label>
                <label className="field">
                  <span>显示名称</span>
                  <input
                    className="input sm"
                    value={draft.name}
                    placeholder="如 OpenAI / Anthropic / DeepSeek"
                    onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                  />
                </label>
              </div>

              <div className="provider-field-row-3">
                <div className="field">
                  <span>API 协议</span>
                  <SelectMenu
                    value={draft.protocol}
                    options={PROTOCOL_OPTIONS}
                    menuTitle="选择接口协议"
                    fullWidth
                    onChange={(protocol) => setDraft({ ...draft, protocol })}
                  />
                </div>
                <div className="field">
                  <span>合规分区</span>
                  <SelectMenu
                    value={draft.trust_tier}
                    options={TRUST_TIER_OPTIONS}
                    menuTitle="选择合规信任分区"
                    fullWidth
                    onChange={(trust_tier) => setDraft({ ...draft, trust_tier })}
                  />
                </div>
                <div className="field">
                  <span>鉴权方式</span>
                  <SelectMenu
                    value={draft.auth.type || "bearer"}
                    options={AUTH_TYPE_OPTIONS}
                    menuTitle="选择请求鉴权方式"
                    fullWidth
                    onChange={(type) =>
                      setDraft({ ...draft, auth: { ...draft.auth, type } })
                    }
                  />
                </div>
              </div>

              <label className="field">
                <span>Base URL</span>
                <input
                  className="input sm mono"
                  value={draft.base_url}
                  placeholder="https://api.openai.com/v1"
                  onChange={(e) => setDraft({ ...draft, base_url: e.target.value })}
                />
              </label>

              <div className="provider-field-row-2">
                <label className="field">
                  <span>
                    API Key{draft.auth.api_key_masked ? `（当前 ${draft.auth.api_key_masked}）` : ""}
                  </span>
                  <input
                    type="password"
                    className="input sm"
                    value={draft.auth.api_key || ""}
                    placeholder={draft.auth.has_secret ? "留空保持原密钥不变" : "sk-..."}
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        auth: { ...draft.auth, api_key: e.target.value },
                      })
                    }
                  />
                </label>
                <label className="field">
                  <span>凭据引用（可选，不重复拷贝密钥）</span>
                  <input
                    className="input sm mono"
                    value={draft.auth.api_key_ref || ""}
                    placeholder="file:~/.config/my-key 或 env:MY_KEY"
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        auth: { ...draft.auth, api_key_ref: e.target.value },
                      })
                    }
                  />
                </label>
              </div>

              <div className="provider-field-row-2">
                <label className="field">
                  <span>环境变量名（供 DSH / Codex / Pi / Claude 引用）</span>
                  <input
                    className="input sm mono"
                    value={draft.auth.api_key_env || ""}
                    placeholder="如 DEEPSEEK_API_KEY / OPENAI_API_KEY（留空自动生成）"
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        auth: { ...draft.auth, api_key_env: e.target.value },
                      })
                    }
                  />
                </label>
                <div className="field">
                  <span>默认模型 ID</span>
                  <SelectMenu
                    value={draft.default_model || ""}
                    options={draftDefaultModelOptions}
                    menuTitle={`从托管模型选择 (${activeDraftModels.length})`}
                    searchPlaceholder="筛选模型 ID，或直接输入自定义模型..."
                    allowCustom
                    customOptionLabel={(q) => `使用自定义模型：${q}`}
                    fullWidth
                    onChange={(default_model) => setDraft({ ...draft, default_model })}
                  />
                </div>
              </div>

              <div className="provider-field-row-2">
                <div className="field">
                  <span>Provider 默认上下文（单模型未设时继承）</span>
                  <SelectMenu
                    value={draft.default_context_window ? String(draft.default_context_window) : ""}
                    options={CONTEXT_PRESET_OPTIONS}
                    menuTitle="默认上下文窗口"
                    searchPlaceholder="选择或输入，如 200k / 1m / 131072..."
                    allowCustom
                    customOptionLabel={(q) => {
                      const n = parseTokenAmount(q);
                      return n > 0 ? `设为 ${formatTokenShort(n)} (${n.toLocaleString()})` : `自定义：${q}`;
                    }}
                    fullWidth
                    onChange={(v) =>
                      setDraft({ ...draft, default_context_window: parseTokenAmount(v) })
                    }
                  />
                </div>
                <div className="field">
                  <span>Provider 默认最大输出（maxTokens）</span>
                  <SelectMenu
                    value={draft.default_max_tokens ? String(draft.default_max_tokens) : ""}
                    options={MAX_TOKENS_PRESET_OPTIONS}
                    menuTitle="默认最大输出 Token"
                    searchPlaceholder="选择或输入，如 32k / 64k / 65536..."
                    allowCustom
                    customOptionLabel={(q) => {
                      const n = parseTokenAmount(q);
                      return n > 0 ? `设为 ${formatTokenShort(n)} (${n.toLocaleString()})` : `自定义：${q}`;
                    }}
                    fullWidth
                    onChange={(v) =>
                      setDraft({ ...draft, default_max_tokens: parseTokenAmount(v) })
                    }
                  />
                </div>
              </div>

              <div className="field">
                <div className="provider-field-head">
                  <span>已托管模型（共 {activeDraftModels.length} 个 · 同步至各 Agent 配置）</span>
                  <div style={{ display: "inline-flex", gap: 6, flexWrap: "wrap" }}>
                    {activeDraftModels.length > 0 && (
                      <button
                        type="button"
                        className="btn ghost xs"
                        style={{ color: "var(--red)" }}
                        onClick={clearAllDraftModels}
                      >
                        <Trash2 size={11} />
                        <span>全部取消</span>
                      </button>
                    )}
                    {clearedModelsBackup && (
                      <button
                        type="button"
                        className="btn ghost xs"
                        onClick={undoClearDraftModels}
                      >
                        <RotateCcw size={11} />
                        <span>撤销 ({clearedModelsBackup.length})</span>
                      </button>
                    )}
                    {!bulkTextMode && (
                      <button
                        type="button"
                        className="btn ghost xs"
                        onClick={addBlankDraftModel}
                      >
                        <Plus size={11} />
                        <span>手动加一条</span>
                      </button>
                    )}
                    <button
                      type="button"
                      className="btn ghost xs"
                      onClick={() => {
                        if (bulkTextMode) {
                          syncModelsState(parseModelsText(modelsText, draftModels));
                          setBulkTextMode(false);
                        } else {
                          setModelsText(formatModelsText(draftModels));
                          setBulkTextMode(true);
                        }
                      }}
                    >
                      <span>{bulkTextMode ? "切回表格编辑" : "批量文本"}</span>
                    </button>
                    <button
                      type="button"
                      className="btn primary xs"
                      disabled={probingDraft}
                      onClick={() => void handleProbeDraft()}
                    >
                      {probingDraft ? <Loader2 size={11} className="spin" /> : <RefreshCw size={11} />}
                      <span>测速并拉取远端模型</span>
                    </button>
                  </div>
                </div>

                {bulkTextMode ? (
                  <textarea
                    rows={5}
                    className="textarea"
                    style={{ fontFamily: "var(--mono)", fontSize: 12 }}
                    value={modelsText}
                    placeholder={"model_id | 显示名 | 上下文(如 1m / 200k) | 最大输出(如 64k)\nclaude-sonnet-4-5 | Claude Sonnet 4.5 | 200k | 64k\ndeepseek-reasoner | DeepSeek Reasoner | 128k | 64k"}
                    onChange={(e) => setModelsText(e.target.value)}
                  />
                ) : (
                  <div className="provider-model-table">
                    {draftModels.length > 6 && (
                      <input
                        className="input sm"
                        value={managedModelFilter}
                        placeholder={`筛选已托管模型（共 ${draftModels.length} 个）...`}
                        onChange={(e) => setManagedModelFilter(e.target.value)}
                      />
                    )}
                    {filteredManagedModels.length === 0 ? (
                      <div className="provider-model-empty">
                        {draftModels.length === 0
                          ? "当前未勾选任何托管模型。点击「测速并拉取远端模型」按需勾选，或点「手动加一条」添加。"
                          : "无匹配的已托管模型"}
                      </div>
                    ) : (
                      <div className="provider-model-rows">
                        {filteredManagedModels.slice(0, 60).map((m) => {
                          const realIdx = draftModels.indexOf(m);
                          const src = metaSourceLabel(m);
                          const ctxLabel = m.context_window
                            ? formatTokenShort(m.context_window)
                            : draft.default_context_window
                            ? `继承 ${formatTokenShort(draft.default_context_window)}`
                            : "未设 ctx";
                          const maxLabel = m.max_tokens
                            ? formatTokenShort(m.max_tokens)
                            : draft.default_max_tokens
                            ? `继承 ${formatTokenShort(draft.default_max_tokens)}`
                            : "未设 out";
                          return (
                            <div key={realIdx} className="provider-model-row">
                              <div className="provider-model-row-main">
                                <input
                                  className="input sm mono provider-model-id-input"
                                  value={m.id}
                                  placeholder="model-id"
                                  onChange={(e) => renameDraftModelAt(realIdx, e.target.value)}
                                />
                                <input
                                  className="input sm provider-model-name-input"
                                  value={m.name || ""}
                                  placeholder="显示名称（可选）"
                                  onChange={(e) =>
                                    updateDraftModelAt(realIdx, { name: e.target.value })
                                  }
                                />
                              </div>
                              <div className="provider-model-row-meta">
                                <SelectMenu
                                  variant="compact"
                                  value={m.context_window ? String(m.context_window) : ""}
                                  triggerLabel={ctxLabel}
                                  options={CONTEXT_PRESET_OPTIONS}
                                  menuTitle="上下文窗口 (contextWindow)"
                                  searchPlaceholder="选档位或输入，如 1m / 200k / 131072"
                                  allowCustom
                                  customOptionLabel={(q) => {
                                    const n = parseTokenAmount(q);
                                    return n > 0 ? `设为 ${formatTokenShort(n)} (${n.toLocaleString()})` : `自定义：${q}`;
                                  }}
                                  onChange={(v) =>
                                    updateDraftModelAt(realIdx, {
                                      context_window: parseTokenAmount(v) || undefined,
                                      meta_source: "manual",
                                    })
                                  }
                                />
                                <SelectMenu
                                  variant="compact"
                                  value={m.max_tokens ? String(m.max_tokens) : ""}
                                  triggerLabel={maxLabel}
                                  options={MAX_TOKENS_PRESET_OPTIONS}
                                  menuTitle="最大输出 (maxTokens)"
                                  searchPlaceholder="选档位或输入，如 32k / 64k"
                                  allowCustom
                                  customOptionLabel={(q) => {
                                    const n = parseTokenAmount(q);
                                    return n > 0 ? `设为 ${formatTokenShort(n)} (${n.toLocaleString()})` : `自定义：${q}`;
                                  }}
                                  onChange={(v) =>
                                    updateDraftModelAt(realIdx, {
                                      max_tokens: parseTokenAmount(v) || undefined,
                                      meta_source: "manual",
                                    })
                                  }
                                />
                                <button
                                  type="button"
                                  className={`provider-reasoning-toggle ${m.reasoning ? "is-on" : ""}`}
                                  title="是否支持推理 / 思考档位"
                                  onClick={() =>
                                    updateDraftModelAt(realIdx, {
                                      reasoning: !m.reasoning,
                                      meta_source: "manual",
                                    })
                                  }
                                >
                                  推理
                                </button>
                                <span className={`provider-meta-badge ${src.cls}`}>{src.text}</span>
                                <button
                                  type="button"
                                  className="icon-btn"
                                  style={{ width: 26, height: 26, color: "var(--muted)" }}
                                  aria-label={`移除 ${m.id}`}
                                  onClick={() => removeDraftModel(realIdx)}
                                >
                                  <Trash2 size={12} />
                                </button>
                              </div>
                            </div>
                          );
                        })}
                        {filteredManagedModels.length > 60 && (
                          <div className="provider-model-empty">
                            仅展开前 60 条（共 {filteredManagedModels.length} 条），可输入关键词筛选，或点上方「全部取消」清空后按需挑选。
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                )}

                {draftProbe && (
                  <div className={`provider-probe-banner ${draftProbe.ok ? "ok" : "err"}`}>
                    <div className="provider-probe-banner-main">
                      {draftProbe.ok ? <CheckCircle2 size={13} /> : <AlertTriangle size={13} />}
                      <span>
                        {draftProbe.ok
                          ? `${draftProbe.message}${probeEnrichedCount > 0 ? ` · 已自动补齐 ${probeEnrichedCount} 个模型元数据` : ""}`
                          : draftProbe.error}
                      </span>
                    </div>
                  </div>
                )}

                {discoveredSpecs.length > 0 && (
                  <div className="provider-discovered-box">
                    <div className="provider-field-head">
                      <span style={{ fontSize: 12, color: "var(--text-secondary)" }}>
                        远端发现目录（共 {discoveredSpecs.length} 个 · 按需点击加入上方托管列表）
                      </span>
                      <div style={{ display: "inline-flex", gap: 6, flexWrap: "wrap" }}>
                        {activeDraftModels.length > 0 && (
                          <button
                            type="button"
                            className="btn ghost xs"
                            style={{ color: "var(--red)" }}
                            onClick={clearAllDraftModels}
                          >
                            <Trash2 size={11} />
                            <span>全部取消</span>
                          </button>
                        )}
                        {discoveredSpecs.length <= 20 && (
                          <button
                            type="button"
                            className="btn ghost xs"
                            onClick={() => addMissingDiscoveredSpecs(discoveredSpecs)}
                          >
                            <Plus size={11} />
                            <span>全部加入</span>
                          </button>
                        )}
                        {discoveredFilter.trim() && filteredDiscoveredSpecs.length > 0 && (
                          <>
                            <button
                              type="button"
                              className="btn primary xs"
                              onClick={() => addMissingDiscoveredSpecs(filteredDiscoveredSpecs)}
                            >
                              <Plus size={11} />
                              <span>加入筛选 ({filteredDiscoveredSpecs.length})</span>
                            </button>
                            {filteredDiscoveredSpecs.some((sp) => draftModelIdSet.has(sp.id)) && (
                              <button
                                type="button"
                                className="btn ghost xs"
                                onClick={() => removeDiscoveredSpecs(filteredDiscoveredSpecs)}
                              >
                                <span>取消筛选</span>
                              </button>
                            )}
                          </>
                        )}
                      </div>
                    </div>
                    {discoveredSpecs.length > 8 && (
                      <input
                        className="input sm"
                        value={discoveredFilter}
                        placeholder="搜索远端模型（如 claude / gpt / gemini / deepseek / llama），按需勾选加入托管..."
                        onChange={(e) => setDiscoveredFilter(e.target.value)}
                      />
                    )}
                    <div className="provider-chip-row">
                      {filteredDiscoveredSpecs.slice(0, 30).map((sp) => {
                        const included = draftModelIdSet.has(sp.id);
                        return (
                          <button
                            key={sp.id}
                            type="button"
                            className={`provider-chip clickable ${included ? "is-included" : ""}`}
                            title={
                              [
                                sp.name && sp.name !== sp.id ? sp.name : "",
                                sp.context_window ? `上下文: ${sp.context_window.toLocaleString()}` : "网关未返回上下文",
                                sp.thinking_levels?.length ? `思考档位: ${sp.thinking_levels.join("/")}` : "",
                              ]
                                .filter(Boolean)
                                .join(" · ")
                            }
                            onClick={() => toggleDiscoveredSpec(sp)}
                          >
                            <span>{included ? "✓" : "+"}</span>
                            <span>{sp.id}</span>
                            {sp.context_window && sp.context_window > 0 && (
                              <span className="provider-chip-ctx">{formatTokenShort(sp.context_window)}</span>
                            )}
                          </button>
                        );
                      })}
                      {filteredDiscoveredSpecs.length > 30 && (
                        <span className="provider-chip">
                          +{filteredDiscoveredSpecs.length - 30}（输入关键词精确筛选）
                        </span>
                      )}
                      {filteredDiscoveredSpecs.length === 0 && (
                        <span style={{ fontSize: 12, color: "var(--muted)" }}>无匹配远端模型</span>
                      )}
                    </div>
                  </div>
                )}
              </div>

              <label className="field">
                <span>自定义请求头（可选，每行 Key: Value）</span>
                <textarea
                  rows={2}
                  className="textarea"
                  style={{ fontFamily: "var(--mono)", fontSize: 12 }}
                  value={headersText}
                  placeholder="X-Custom-Header: value"
                  onChange={(e) => setHeadersText(e.target.value)}
                />
              </label>

              <label className="utility-toggle" style={{ width: "fit-content" }}>
                <input
                  type="checkbox"
                  checked={draft.enabled}
                  onChange={(e) => setDraft({ ...draft, enabled: e.target.checked })}
                />
                <span>启用该供应商（参与同步）</span>
              </label>
            </div>

            <div className="modal-actions" style={{ marginTop: 14 }}>
              <button type="button" className="btn ghost sm" onClick={() => setEditorOpen(false)}>
                取消
              </button>
              <button
                type="button"
                className="btn primary sm"
                disabled={savingDraft}
                onClick={() => void handleSaveDraft()}
              >
                {savingDraft && <Loader2 size={13} className="spin" />}
                <span>保存供应商</span>
              </button>
            </div>
          </div>
        </div>
      )}

      {/* Modal 2: Dry-Run Sync Preview */}
      {previewPlans && (
        <div className="modal-backdrop" role="dialog" aria-modal="true" aria-label="同步变更预览">
          <div className="modal-card provider-modal-card">
            <div className="modal-header">
              <h3>同步变更预览（仅展示受管脱敏子集）</h3>
              <button
                type="button"
                className="icon-btn"
                onClick={() => setPreviewPlans(null)}
                aria-label="关闭"
              >
                <X size={16} />
              </button>
            </div>
            <div className="provider-modal-body">
              {previewPlans.map((pl) => (
                <div key={pl.target} className="provider-plan-item">
                  <div className="provider-plan-head">
                    <strong>{pl.label}</strong>
                    <span
                      className={`engine-pill ${
                        pl.action === "sync"
                          ? "mounted"
                          : pl.action === "blocked"
                          ? "paused"
                          : "muted"
                      }`}
                    >
                      {pl.action === "sync"
                        ? "将写入"
                        : pl.action === "skip"
                        ? "自动跳过"
                        : pl.action === "blocked"
                        ? "受订阅保护拦截"
                        : "无变更"}
                    </span>
                  </div>
                  <div style={{ fontSize: 12.5, color: "var(--text-secondary)" }}>{pl.reason}</div>
                  {pl.warnings?.map((w, i) => (
                    <div key={i} className="engine-inline-warn" style={{ margin: 0 }}>
                      {w}
                    </div>
                  ))}
                  {pl.files?.map((fc) => (
                    <div key={fc.path} style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                      <div style={{ fontSize: 12, color: "var(--text-strong)" }}>
                        <code className="engine-card-key">{fc.path}</code> · {fc.summary}
                      </div>
                      {fc.diff_preview && (
                        <pre className="provider-plan-pre">{fc.diff_preview}</pre>
                      )}
                    </div>
                  ))}
                </div>
              ))}
            </div>
            <div className="modal-actions" style={{ marginTop: 14 }}>
              <button type="button" className="btn ghost sm" onClick={() => setPreviewPlans(null)}>
                关闭
              </button>
              <button
                type="button"
                className="btn primary sm"
                disabled={Boolean(busyAction) || !previewPlans.some((p) => p.action === "sync")}
                onClick={() => void handleApplySync(previewTargets, previewOverride)}
              >
                {busyAction.startsWith("sync") && <Loader2 size={13} className="spin" />}
                <span>确认写入（自动备份原文件）</span>
              </button>
            </div>
          </div>
        </div>
      )}

      {/* Modal 3: Explicit Confirmation for OAuth-Protected Target */}
      {manualOverrideTarget && (
        <div className="modal-backdrop" role="dialog" aria-modal="true" aria-label="确认手动接管">
          <div className="modal-card modal-wide">
            <div className="modal-header">
              <h3 style={{ display: "inline-flex", alignItems: "center", gap: 7 }}>
                <Shield size={16} />
                <span>个人订阅保护确认 · {manualOverrideTarget.label}</span>
              </h3>
              <button
                type="button"
                className="icon-btn"
                onClick={() => setManualOverrideTarget(null)}
                aria-label="关闭"
              >
                <X size={16} />
              </button>
            </div>
            <div style={{ fontSize: 13, color: "var(--text-secondary)", lineHeight: 1.65 }}>
              <p style={{ marginTop: 0 }}>
                检测到 <strong>{manualOverrideTarget.label}</strong> 已登录个人 OAuth 订阅（{manualOverrideTarget.auth_detail}）。
              </p>
              <p style={{ marginBottom: 0 }}>
                手动同步仅更新其受管配置字段，<strong>绝不删除或覆写 auth.json / .credentials.json</strong>，写前自动备份，且随时可点击「恢复官方订阅」一键还原。
              </p>
            </div>
            <div className="modal-actions" style={{ marginTop: 16 }}>
              <button
                type="button"
                className="btn ghost sm"
                onClick={() => setManualOverrideTarget(null)}
              >
                取消
              </button>
              <button
                type="button"
                className="btn ghost sm"
                onClick={() => {
                  const tName = manualOverrideTarget.name;
                  setManualOverrideTarget(null);
                  void handlePreviewSync([tName], true);
                }}
              >
                先看变更预览
              </button>
              <button
                type="button"
                className="btn primary sm"
                onClick={() => void handleApplySync([manualOverrideTarget.name], true)}
              >
                确认手动同步
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}

function TargetBindingEditor({
  target,
  compatibleProviders,
  selectedSet,
  saving,
  onSave,
}: {
  target: ProviderTargetStatus;
  compatibleProviders: ModelProvider[];
  selectedSet: Set<string>;
  saving: boolean;
  onSave: (binding: TargetBinding, syncAfter: boolean) => void;
}) {
  const [ids, setIds] = useState<string[]>(() => Array.from(selectedSet));
  const [explicitSelection, setExplicitSelection] = useState(
    Boolean(target.binding?.explicit_selection)
  );
  const [defProvider, setDefProvider] = useState(
    target.binding?.default_provider_id ||
      (!target.supports_multi_provider ? target.binding?.provider_ids?.[0] || "" : "")
  );
  const [defModel, setDefModel] = useState(target.binding?.default_model || "");
  const [applyDefault, setApplyDefault] = useState(Boolean(target.binding?.apply_default));

  useEffect(() => {
    setIds(target.binding?.provider_ids ?? []);
    setExplicitSelection(Boolean(target.binding?.explicit_selection));
    setDefProvider(
      target.binding?.default_provider_id ||
        (!target.supports_multi_provider ? target.binding?.provider_ids?.[0] || "" : "")
    );
    setDefModel(target.binding?.default_model || "");
    setApplyDefault(Boolean(target.binding?.apply_default));
  }, [target]);

  const effectiveSelectedIDs = useMemo(() => {
    if (target.supports_multi_provider) {
      if (!explicitSelection && ids.length === 0) {
        return compatibleProviders.map((p) => p.id);
      }
      return ids;
    }
    const single = defProvider || ids[0] || "";
    return single ? [single] : [];
  }, [target.supports_multi_provider, explicitSelection, ids, defProvider, compatibleProviders]);

  const providerContainsModel = useCallback((provider: ModelProvider | undefined, modelID: string) => {
    if (!provider || !modelID) return false;
    if (provider.default_model === modelID) return true;
    return (provider.models ?? []).some((m) => m.id === modelID);
  }, []);

  const handleSelectDefaultProvider = (nextProviderID: string) => {
    setDefProvider(nextProviderID);
    if (!target.supports_multi_provider) {
      setIds(nextProviderID ? [nextProviderID] : []);
      setExplicitSelection(true);
    }
    if (defModel) {
      if (!nextProviderID) {
        setDefModel("");
      } else {
        const nextProvider = compatibleProviders.find((p) => p.id === nextProviderID);
        if (nextProvider && !providerContainsModel(nextProvider, defModel)) {
          setDefModel("");
        }
      }
    }
  };

  const toggleID = (id: string) => {
    if (!target.supports_multi_provider) {
      handleSelectDefaultProvider(id);
      return;
    }
    const base = effectiveSelectedIDs;
    const next = base.includes(id) ? base.filter((x) => x !== id) : [...base, id];
    setExplicitSelection(true);
    setIds(next);
    if (defProvider === id && !next.includes(id)) {
      setDefProvider("");
      setDefModel("");
    }
  };

  const activeProvider = useMemo(() => {
    const lookupID =
      defProvider ||
      (!target.supports_multi_provider ? effectiveSelectedIDs[0] : "") ||
      target.active_provider_id ||
      effectiveSelectedIDs[0];
    return compatibleProviders.find((p) => p.id === lookupID);
  }, [compatibleProviders, defProvider, effectiveSelectedIDs, target.active_provider_id, target.supports_multi_provider]);

  const defaultProviderOptions = useMemo<SelectOption[]>(() => {
    const selectedLookup = new Set(effectiveSelectedIDs);
    const opts: SelectOption[] = [
      { value: "", label: "不指定（保持现状）", desc: "同步时不修改默认 Provider 指向" },
    ];
    for (const p of compatibleProviders) {
      const isSelected = selectedLookup.has(p.id);
      if (target.supports_multi_provider && !isSelected && p.id !== defProvider) {
        continue;
      }
      opts.push({
        value: p.id,
        label: p.name,
        desc: p.base_url,
        badge: !isSelected ? "未勾选" : `${p.models?.length ?? 0} 模型`,
      });
    }
    return opts;
  }, [compatibleProviders, effectiveSelectedIDs, target.supports_multi_provider, defProvider]);

  const modelOptions = useMemo<SelectOption[]>(() => {
    const extra: string[] = [];
    if (defModel) extra.push(defModel);
    if (
      target.active_model &&
      (!target.active_provider_id || !activeProvider || target.active_provider_id === activeProvider.id)
    ) {
      extra.push(target.active_model);
    }
    return buildProviderModelOptions(activeProvider, extra);
  }, [activeProvider, defModel, target.active_model, target.active_provider_id]);

  const totalModelsCount = activeProvider?.models?.length ?? 0;

  return (
    <div className="provider-binding-drawer">
      <div className="field">
        <div className="provider-field-head">
          <span>
            {target.supports_multi_provider ? "选择要同步的兼容供应商" : "选择绑定的兼容供应商"}
          </span>
          {target.supports_multi_provider && compatibleProviders.length > 0 && (
            <div style={{ display: "inline-flex", gap: 6 }}>
              {compatibleProviders.length > 1 && (
                <button
                  type="button"
                  className="btn ghost xs"
                  onClick={() => {
                    setExplicitSelection(true);
                    setIds(compatibleProviders.map((p) => p.id));
                  }}
                >
                  全选
                </button>
              )}
              {effectiveSelectedIDs.length > 0 && (
                <button
                  type="button"
                  className="btn ghost xs"
                  onClick={() => {
                    setExplicitSelection(true);
                    setIds([]);
                    setDefProvider("");
                    setDefModel("");
                  }}
                >
                  全部取消
                </button>
              )}
            </div>
          )}
          {!target.supports_multi_provider && effectiveSelectedIDs.length > 0 && (
            <button
              type="button"
              className="btn ghost xs"
              onClick={() => {
                setExplicitSelection(true);
                setIds([]);
                setDefProvider("");
                setDefModel("");
              }}
            >
              取消绑定
            </button>
          )}
        </div>
        {compatibleProviders.length === 0 ? (
          <div style={{ fontSize: 12, color: "var(--muted)" }}>
            暂无与该 Agent 协议兼容的已启用供应商
          </div>
        ) : (
          <div className="provider-binding-list">
            {compatibleProviders.map((p) => {
              const checked = effectiveSelectedIDs.includes(p.id);
              const modelCount = p.models?.length ?? 0;
              return (
                <label
                  key={p.id}
                  className={`provider-binding-option ${checked ? "is-selected" : ""}`}
                >
                  <input
                    type={target.supports_multi_provider ? "checkbox" : "radio"}
                    name={`bind-${target.name}`}
                    checked={checked}
                    onChange={() => toggleID(p.id)}
                  />
                  <span>{p.name}</span>
                  {modelCount > 0 && (
                    <span className="provider-binding-count">{modelCount}</span>
                  )}
                </label>
              );
            })}
          </div>
        )}
      </div>

      {compatibleProviders.length > 0 && (
        <div
          className={
            target.supports_multi_provider
              ? "provider-binding-grid"
              : "provider-binding-grid single"
          }
        >
          {target.supports_multi_provider && (
            <div className="field">
              <span>默认 Provider</span>
              <SelectMenu
                value={defProvider}
                options={defaultProviderOptions}
                menuTitle="选择默认 Provider"
                searchPlaceholder={
                  defaultProviderOptions.length > 5 ? "搜索供应商名称或地址..." : undefined
                }
                fullWidth
                onChange={handleSelectDefaultProvider}
              />
            </div>
          )}
          <div className="field">
            <span>
              默认模型
              {activeProvider && totalModelsCount > 0
                ? `（${activeProvider.name} · ${totalModelsCount} 个可选）`
                : ""}
            </span>
            <SelectMenu
              value={defModel}
              options={modelOptions}
              menuTitle={
                activeProvider
                  ? `${activeProvider.name} 可用模型 (${totalModelsCount})`
                  : "选择默认模型"
              }
              searchPlaceholder="搜索模型 ID / 名称，或直接输入自定义模型..."
              allowCustom
              customOptionLabel={(q) => `使用自定义模型：${q}`}
              fullWidth
              disabled={!activeProvider}
              placeholder={activeProvider ? "选择或搜索默认模型..." : "请先选择供应商"}
              onChange={(v) => setDefModel(v)}
            />
          </div>
        </div>
      )}

      <div className="engine-card-actions" style={{ borderTop: "none", paddingTop: 0 }}>
        <div className="engine-actions-left">
          {target.supports_multi_provider && (
            <label className="utility-toggle">
              <input
                type="checkbox"
                checked={applyDefault}
                onChange={(e) => setApplyDefault(e.target.checked)}
              />
              <span>同步时同时更新默认模型指针</span>
            </label>
          )}
        </div>
        <div className="engine-actions-right" style={{ display: "inline-flex", gap: 8 }}>
          <button
            type="button"
            className="btn ghost sm"
            disabled={saving}
            onClick={() =>
              onSave(
                {
                  target: target.name,
                  enabled: !target.default_skipped,
                  provider_ids: effectiveSelectedIDs,
                  explicit_selection: true,
                  default_provider_id: target.supports_multi_provider
                    ? defProvider
                    : effectiveSelectedIDs[0] || "",
                  default_model: defModel,
                  apply_default: applyDefault,
                },
                false
              )
            }
          >
            <span>仅保存</span>
          </button>
          <button
            type="button"
            className="btn primary sm"
            disabled={saving}
            onClick={() =>
              onSave(
                {
                  target: target.name,
                  enabled: !target.default_skipped,
                  provider_ids: effectiveSelectedIDs,
                  explicit_selection: true,
                  default_provider_id: target.supports_multi_provider
                    ? defProvider
                    : effectiveSelectedIDs[0] || "",
                  default_model: defModel,
                  apply_default: applyDefault,
                },
                true
              )
            }
          >
            {saving && <Loader2 size={12} className="spin" />}
            <span>{target.protected_by_subscription ? "保存并手动同步" : "保存并立即同步"}</span>
          </button>
        </div>
      </div>
    </div>
  );
}
