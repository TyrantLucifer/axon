import { useEffect, useMemo, useState } from "react";
import {
  Check,
  Cpu,
  Loader2,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
} from "lucide-react";
import { api, apiFetch } from "../../api/client";
import { BottomSheet } from "../../design/BottomSheet";
import { ComplianceBadge } from "../../design/ComplianceBadge";
import { ZoneGuardBanner } from "../../design/ZoneGuardBanner";
import { SelectMenu } from "../../components/SelectMenu";
import type {
  Project,
  RoutingEvalResult,
  RoutingPolicy,
  Session,
  WorkerInfo,
} from "../../types";

export const WORKER_DISPLAY_META: Record<string, { label: string; desc: string }> = {
  claude: { label: "Claude Code", desc: "Anthropic 官方命令行 Agent" },
  codex: { label: "Codex", desc: "OpenAI 官方命令行 Agent" },
  gemini: { label: "Gemini CLI", desc: "Google 官方命令行 Agent" },
  agy: { label: "Antigravity", desc: "Google Antigravity 命令行 Agent" },
  deepseek: { label: "DeepSeek Harness", desc: "dsh 无头会话引擎" },
  pi: { label: "Pi", desc: "轻量多模型编程引擎 · 稳定低成本" },
};

const THINKING_LABEL: Record<string, string> = {
  off: "关闭",
  none: "关闭",
  minimal: "极低",
  low: "低",
  medium: "中",
  high: "高",
  xhigh: "极高",
  max: "最强",
  ultra: "极限",
};

export function resolveEngineTrustTier(
  policy: RoutingPolicy | null | undefined,
  engineName?: string
): string {
  const want = (engineName || "").trim();
  if (!want || !policy) return "";
  if (policy.engines) {
    const direct = policy.engines[want];
    if (direct?.trust_tier) return direct.trust_tier;
    const lower = want.toLowerCase();
    for (const [k, v] of Object.entries(policy.engines)) {
      if (k.toLowerCase() === lower && v?.trust_tier) {
        return v.trust_tier;
      }
    }
  }
  if (
    policy.default_corp_engine &&
    policy.default_corp_engine.trim().toLowerCase() === want.toLowerCase()
  ) {
    return "corp";
  }
  if (
    policy.default_personal_engine &&
    policy.default_personal_engine.trim().toLowerCase() === want.toLowerCase()
  ) {
    return "personal";
  }
  return "";
}

export interface ComplianceEngineSheetProps {
  open: boolean;
  onClose: () => void;
  session: Session | null;
  project?: Project | null;
  workers: WorkerInfo[];
  initialPolicy?: RoutingPolicy | null;
  onPolicyLoaded?: (policy: RoutingPolicy) => void;
  onApplied: (updatedSession?: Session) => Promise<void> | void;
  onOpenRoutingSettings?: () => void;
}

export function ComplianceEngineSheet({
  open,
  onClose,
  session,
  project,
  workers,
  initialPolicy = null,
  onPolicyLoaded,
  onApplied,
  onOpenRoutingSettings,
}: ComplianceEngineSheetProps) {
  const [policy, setPolicy] = useState<RoutingPolicy | null>(initialPolicy);
  const [pickedEngine, setPickedEngine] = useState("");
  const [pickedModel, setPickedModel] = useState("");
  const [pickedThinking, setPickedThinking] = useState("");
  const [evalResult, setEvalResult] = useState<RoutingEvalResult | null>(null);
  const [evaluating, setEvaluating] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (initialPolicy) setPolicy(initialPolicy);
  }, [initialPolicy]);

  // Reset form selections & refresh routing policy each time the sheet opens.
  useEffect(() => {
    if (!open || !session) return;
    setPickedEngine(session.active_worker?.adapter_name || "pi");
    setPickedModel(session.active_worker?.model || "");
    setPickedThinking(session.active_worker?.thinking_level || "");
    setEvalResult(null);
    setError("");

    let cancelled = false;
    api
      .getRoutingPolicy()
      .then((res) => {
        if (cancelled) return;
        setPolicy(res);
        onPolicyLoaded?.(res);
      })
      .catch(() => {
        // Fallback silently to cached policy if endpoint unavailable
      });

    return () => {
      cancelled = true;
    };
  }, [open, session?.id]);

  // Evaluate routing guardrail whenever pickedEngine changes while sheet is open.
  useEffect(() => {
    if (!open || !session || !pickedEngine) return;
    let cancelled = false;
    setEvaluating(true);
    api
      .evaluateRouting({
        surface: "web",
        project_id: session.project_id || undefined,
        project_zone: project?.zone || undefined,
        current_zone: session.zone || undefined,
        explicit_engine: pickedEngine,
        available_engines: workers.map((w) => w.name),
      })
      .then((res) => {
        if (!cancelled) setEvalResult(res);
      })
      .catch(() => {
        if (!cancelled) setEvalResult(null);
      })
      .finally(() => {
        if (!cancelled) setEvaluating(false);
      });
    return () => {
      cancelled = true;
    };
  }, [open, session?.id, session?.project_id, session?.zone, project?.zone, pickedEngine, workers]);

  const activeWorkerInfo = useMemo(
    () => workers.find((w) => w.name === pickedEngine) || null,
    [workers, pickedEngine]
  );

  const availableModels = useMemo(
    () => activeWorkerInfo?.models ?? [],
    [activeWorkerInfo]
  );

  const activeModelOption = useMemo(() => {
    const id = pickedModel || activeWorkerInfo?.default_model || "";
    return availableModels.find((m) => m.id === id) || null;
  }, [availableModels, pickedModel, activeWorkerInfo]);

  const availableThinkingLevels = useMemo(() => {
    if (activeModelOption?.thinking_levels && activeModelOption.thinking_levels.length > 0) {
      return activeModelOption.thinking_levels;
    }
    return activeWorkerInfo?.thinking_levels ?? [];
  }, [activeModelOption, activeWorkerInfo]);

  const handleSelectEngine = (engineName: string) => {
    setPickedEngine(engineName);
    setError("");
    if (session && engineName === session.active_worker?.adapter_name) {
      setPickedModel(session.active_worker?.model || "");
      setPickedThinking(session.active_worker?.thinking_level || "");
    } else {
      const targetWorker = workers.find((w) => w.name === engineName);
      setPickedModel(targetWorker?.default_model || "");
      setPickedThinking(targetWorker?.default_thinking || "");
    }
  };

  if (!session) return null;

  const currentAdapter = session.active_worker?.adapter_name || "";
  const currentModel = session.active_worker?.model || "";
  const currentThinking = session.active_worker?.thinking_level || "";

  const adapterChanged = pickedEngine !== currentAdapter;
  const configChanged =
    pickedModel !== currentModel || pickedThinking !== currentThinking;
  const hasChanges = adapterChanged || configChanged;
  const isBlocked = evalResult?.guard_action === "block";
  const isWarn = evalResult?.guard_action === "warn";

  const handleConfirm = async () => {
    if (!session || !pickedEngine || isBlocked || saving) return;
    setSaving(true);
    setError("");
    try {
      let updated: Session | undefined;
      if (adapterChanged) {
        await apiFetch(`/api/v1/sessions/${encodeURIComponent(session.id)}/switch`, {
          method: "POST",
          body: JSON.stringify({ worker: pickedEngine }),
        });
      }
      if (configChanged || (adapterChanged && (pickedModel || pickedThinking))) {
        updated = await apiFetch<Session>(
          `/api/v1/sessions/${encodeURIComponent(session.id)}/config`,
          {
            method: "POST",
            body: JSON.stringify({
              model: pickedModel,
              thinking_level: pickedThinking,
            }),
          }
        );
      }
      await onApplied(updated);
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : "切换引擎或配置失败");
    } finally {
      setSaving(false);
    }
  };

  const guardrailLabel =
    policy?.guardrail_mode === "strict"
      ? "严格拦截模式"
      : policy?.guardrail_mode === "off"
      ? "合规护栏已关闭"
      : "温和提醒模式（可自主确认）";

  return (
    <BottomSheet
      open={open}
      onClose={onClose}
      title="切换引擎与推理档位"
      subtitle={`当前分区：${session.zone || "corp"} · ${guardrailLabel}`}
    >
      <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
        {/* Engine list */}
        <div>
          <div
            style={{
              display: "flex",
              alignItems: "center",
              justifyContent: "space-between",
              marginBottom: 8,
            }}
          >
            <span
              style={{
                fontSize: 12,
                fontWeight: 600,
                color: "var(--muted)",
                display: "inline-flex",
                alignItems: "center",
                gap: 5,
              }}
            >
              <Cpu size={13} />
              <span>选择执行引擎</span>
            </span>
            {onOpenRoutingSettings && (
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                style={{ padding: "3px 8px", fontSize: 11.5 }}
                onClick={() => {
                  onClose();
                  onOpenRoutingSettings();
                }}
              >
                <ShieldCheck size={12} />
                <span>合规策略</span>
              </button>
            )}
          </div>

          <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
            {workers.map((w) => {
              const selected = pickedEngine === w.name;
              const isCurrent = currentAdapter === w.name;
              const tier = resolveEngineTrustTier(policy, w.name);
              const meta = WORKER_DISPLAY_META[w.name];
              const specialty = policy?.engines?.[w.name]?.specialty;
              return (
                <button
                  key={w.name}
                  type="button"
                  onClick={() => handleSelectEngine(w.name)}
                  style={{
                    width: "100%",
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    gap: 10,
                    padding: "10px 12px",
                    borderRadius: 11,
                    border: selected
                      ? "1.5px solid var(--accent)"
                      : "1px solid var(--border)",
                    background: selected ? "var(--surface-elev)" : "var(--surface)",
                    color: "var(--text-strong)",
                    cursor: "pointer",
                    textAlign: "left",
                    transition: "border-color 0.14s ease, background 0.14s ease",
                  }}
                >
                  <div style={{ minWidth: 0, flex: 1 }}>
                    <div
                      style={{
                        display: "flex",
                        alignItems: "center",
                        gap: 6,
                        flexWrap: "wrap",
                      }}
                    >
                      <span style={{ fontSize: 13.5, fontWeight: 600 }}>
                        {meta?.label || w.name}
                      </span>
                      <ComplianceBadge tier={tier} compact />
                      {isCurrent && (
                        <span
                          style={{
                            fontSize: 10.5,
                            padding: "1px 6px",
                            borderRadius: 999,
                            background: "var(--surface-hover)",
                            color: "var(--text-secondary)",
                            border: "1px solid var(--border)",
                          }}
                        >
                          当前
                        </span>
                      )}
                    </div>
                    <div
                      style={{
                        fontSize: 11.5,
                        color: "var(--muted)",
                        marginTop: 2,
                        overflow: "hidden",
                        textOverflow: "ellipsis",
                        whiteSpace: "nowrap",
                      }}
                    >
                      {specialty || meta?.desc || w.name}
                      {w.installed_version ? ` · v${w.installed_version}` : ""}
                    </div>
                  </div>
                  <div
                    style={{
                      width: 20,
                      height: 20,
                      borderRadius: 999,
                      border: selected
                        ? "1px solid var(--accent)"
                        : "1px solid var(--border-strong)",
                      background: selected ? "var(--accent)" : "transparent",
                      color: selected ? "var(--accent-fg)" : "transparent",
                      display: "inline-flex",
                      alignItems: "center",
                      justifyContent: "center",
                      flexShrink: 0,
                    }}
                  >
                    {selected && <Check size={12} />}
                  </div>
                </button>
              );
            })}
          </div>
        </div>

        {/* Live Compliance Guardrail Evaluation */}
        {evalResult && evalResult.guard_action !== "allow" && (
          <div style={{ margin: "0 -16px" }}>
            <ZoneGuardBanner
              result={evalResult}
              onSwitchRecommended={(recommended) => handleSelectEngine(recommended)}
            />
          </div>
        )}

        {/* Model Selector */}
        {availableModels.length > 0 && (
          <div>
            <label
              style={{
                display: "flex",
                alignItems: "center",
                gap: 5,
                fontSize: 12,
                fontWeight: 600,
                color: "var(--muted)",
                marginBottom: 6,
              }}
            >
              <Sparkles size={13} />
              <span>模型选择</span>
            </label>
            <SelectMenu
              value={pickedModel}
              fullWidth
              ariaLabel="模型选择"
              menuTitle="选择执行模型"
              placeholder={
                activeWorkerInfo?.default_model
                  ? `引擎默认（${activeWorkerInfo.default_model}）`
                  : "引擎默认"
              }
              options={[
                {
                  value: "",
                  label: activeWorkerInfo?.default_model
                    ? `引擎默认（${activeWorkerInfo.default_model}）`
                    : "引擎默认",
                  desc: "跟随当前引擎默认模型配置",
                },
                ...availableModels.map((m) => ({
                  value: m.id,
                  label: m.label || m.id,
                  desc: m.provider || undefined,
                })),
              ]}
              onChange={(nextModel) => {
                setPickedModel(nextModel);
                const opt = availableModels.find((m) => m.id === nextModel);
                if (
                  opt?.thinking_levels &&
                  opt.thinking_levels.length > 0 &&
                  pickedThinking &&
                  !opt.thinking_levels.includes(pickedThinking)
                ) {
                  setPickedThinking("");
                }
              }}
            />
          </div>
        )}

        {/* Thinking Level Selector */}
        {availableThinkingLevels.length > 0 && (
          <div>
            <div
              style={{
                display: "flex",
                alignItems: "center",
                gap: 5,
                fontSize: 12,
                fontWeight: 600,
                color: "var(--muted)",
                marginBottom: 6,
              }}
            >
              <SlidersHorizontal size={13} />
              <span>思考强度（Thinking Level）</span>
            </div>
            <div
              style={{
                display: "flex",
                flexWrap: "wrap",
                gap: 6,
              }}
            >
              <button
                type="button"
                className={`ax-btn ax-btn-sm ${pickedThinking === "" ? "ax-btn-primary" : ""}`}
                onClick={() => setPickedThinking("")}
              >
                默认
              </button>
              {availableThinkingLevels.map((lvl) => (
                <button
                  key={lvl}
                  type="button"
                  className={`ax-btn ax-btn-sm ${
                    pickedThinking === lvl ? "ax-btn-primary" : ""
                  }`}
                  onClick={() => setPickedThinking(lvl)}
                >
                  {THINKING_LABEL[lvl] || lvl}
                </button>
              ))}
            </div>
          </div>
        )}

        {error && (
          <div
            style={{
              padding: "8px 10px",
              borderRadius: 9,
              background: "var(--red-soft)",
              color: "var(--red)",
              fontSize: 12.5,
            }}
          >
            {error}
          </div>
        )}

        {/* Footer Confirm Bar */}
        <div
          style={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            gap: 8,
            paddingTop: 10,
            borderTop: "1px solid var(--border)",
          }}
        >
          <span style={{ fontSize: 11.5, color: "var(--muted)" }}>
            {evaluating
              ? "正在评估合规路由..."
              : isBlocked
              ? "当前引擎受严格模式拦截，请切至推荐合规引擎"
              : adapterChanged
              ? "切换引擎将自动编译并交接上下文"
              : "调整模型与思考档位将在下轮对话生效"}
          </span>
          <div style={{ display: "flex", alignItems: "center", gap: 6, flexShrink: 0 }}>
            <button
              type="button"
              className="ax-btn ax-btn-sm"
              disabled={saving}
              onClick={onClose}
            >
              取消
            </button>
            <button
              type="button"
              className="ax-btn ax-btn-primary ax-btn-sm"
              disabled={saving || evaluating || isBlocked || !hasChanges}
              onClick={() => void handleConfirm()}
            >
              {saving && <Loader2 size={13} className="spin" />}
              <span>
                {isWarn && adapterChanged
                  ? "知晓并切换"
                  : adapterChanged
                  ? "确认切换引擎"
                  : "保存配置"}
              </span>
            </button>
          </div>
        </div>
      </div>
    </BottomSheet>
  );
}
