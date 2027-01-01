import type {
  AuthMeResponse,
  BackupActiveJob,
  BackupOverviewResponse,
  BackupPathRemap,
  BackupPruneReport,
  BackupRestoreCutoverResponse,
  BackupRestoreCutoverStatus,
  BackupRestoreReport,
  BackupSchedulePolicy,
  BackupSnapshotSummary,
  BackupStagedExportInfo,
  BackupTargetConfig,
  BackupUploadedImportInfo,
  BackupVerifyReport,
  BatchClassifyStatus,
  CloudSyncResult,
  ForkSessionRequest,
  HealthzInfo,
  IngestPipelineStatus,
  ModelProvider,
  ProviderImportResult,
  ProviderProbeResult,
  ProviderRestoreResult,
  ProvidersOverview,
  ProviderSyncPlan,
  ProviderSyncResult,
  RoutingEvalRequest,
  RoutingEvalResult,
  RoutingPolicy,
  Session,
  SessionPatch,
  SubagentEventsResponse,
  SubagentRun,
  TargetBinding,
  TodoItem,
  TodoListResponse,
  TodoPatch,
  TodoReminderConfig,
  UpgradeStatus,
  UtilityConfig,
  UtilityPromptsInfo,
  WorldCase,
  WorldCaseDetail,
  WorldCaseRelation,
  WorldOverview,
} from "../types";
import { withBasePath } from "../utils/basePath";

export class ApiError extends Error {
  status: number;
  body?: unknown;

  constructor(status: number, message: string, body?: unknown) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.body = body;
  }
}

type UnauthorizedListener = () => void;
const unauthorizedListeners = new Set<UnauthorizedListener>();

export function onUnauthorized(fn: UnauthorizedListener): () => void {
  unauthorizedListeners.add(fn);
  return () => {
    unauthorizedListeners.delete(fn);
  };
}

export async function apiFetch<T = unknown>(
  url: string,
  init: RequestInit = {}
): Promise<T> {
  const headers = new Headers(init.headers);
  if (init.body && !(init.body instanceof FormData) && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }

  const res = await fetch(withBasePath(url), {
    credentials: "same-origin",
    ...init,
    headers,
  });

  if (res.status === 401 && !url.startsWith("/api/v1/auth/")) {
    for (const fn of unauthorizedListeners) {
      try {
        fn();
      } catch {
        // ignore listener errors
      }
    }
  }

  const contentType = res.headers.get("content-type") || "";
  let parsed: unknown = null;
  if (contentType.includes("application/json")) {
    parsed = await res.json().catch(() => null);
  } else {
    const txt = await res.text().catch(() => "");
    parsed = txt;
  }

  if (!res.ok) {
    const msg =
      (parsed && typeof parsed === "object" && "error" in parsed && typeof (parsed as { error?: unknown }).error === "string"
        ? (parsed as { error: string }).error
        : typeof parsed === "string" && parsed.trim()
        ? parsed.trim()
        : `HTTP ${res.status}`);
    throw new ApiError(res.status, msg, parsed);
  }

  return parsed as T;
}

export const api = {
  healthz: () => apiFetch<HealthzInfo>("/healthz"),
  authMe: () => apiFetch<AuthMeResponse>("/api/v1/auth/me"),
  authLogin: (token: string, provider?: string) =>
    apiFetch<AuthMeResponse>("/api/v1/auth/login", {
      method: "POST",
      body: JSON.stringify({ token, provider }),
    }),
  authLogout: () =>
    apiFetch<{ status: string }>("/api/v1/auth/logout", {
      method: "POST",
    }),
  getRoutingPolicy: () => apiFetch<RoutingPolicy>("/api/v1/routing/policy"),
  saveRoutingPolicy: (policy: RoutingPolicy) =>
    apiFetch<RoutingPolicy>("/api/v1/routing/policy", {
      method: "PUT",
      body: JSON.stringify(policy),
    }),
  evaluateRouting: (req: RoutingEvalRequest) =>
    apiFetch<RoutingEvalResult>("/api/v1/routing/evaluate", {
      method: "POST",
      body: JSON.stringify(req),
    }),
  getUpgradeStatus: () => apiFetch<UpgradeStatus>("/api/v1/system/upgrade"),
  triggerUpgrade: (req: { target_binary: string; target_version?: string; drain_timeout_sec?: number }) =>
    apiFetch<UpgradeStatus>("/api/v1/system/upgrade", {
      method: "POST",
      body: JSON.stringify(req),
    }),
  patchSession: (sessionId: string, patch: SessionPatch) =>
    apiFetch<Session>(`/api/v1/sessions/${encodeURIComponent(sessionId)}`, {
      method: "PATCH",
      body: JSON.stringify(patch),
    }),
  forkSession: (sessionId: string, req?: ForkSessionRequest) =>
    apiFetch<Session>(`/api/v1/sessions/${encodeURIComponent(sessionId)}/fork`, {
      method: "POST",
      body: JSON.stringify(req ?? {}),
    }),
  batchManageSessions: (req: {
    action: "archive" | "unarchive" | "delete" | "set_category" | "set_project";
    session_ids: string[];
    category?: string;
    project_id?: string;
  }) =>
    apiFetch<{ action: string; affected: number }>("/api/v1/sessions/batch", {
      method: "POST",
      body: JSON.stringify(req),
    }),
  getBatchClassifyStatus: () =>
    apiFetch<BatchClassifyStatus>("/api/v1/sessions/classify-batch"),
  startBatchClassify: (req: {
    mode: "rules" | "ai" | "tags" | "categories";
    force?: boolean;
    limit?: number;
    auto_assign_project?: boolean;
    consolidate_tags?: boolean;
    reinduce_categories?: boolean;
  }) =>
    apiFetch<BatchClassifyStatus>("/api/v1/sessions/classify-batch", {
      method: "POST",
      body: JSON.stringify(req),
    }),
  getUtilityConfig: () => apiFetch<UtilityConfig>("/api/v1/utility/config"),
  saveUtilityConfig: (cfg: UtilityConfig) =>
    apiFetch<UtilityConfig>("/api/v1/utility/config", {
      method: "PUT",
      body: JSON.stringify(cfg),
    }),
  getUtilityPrompts: () => apiFetch<UtilityPromptsInfo>("/api/v1/utility/prompts"),
  getIngestPipelineStatus: () =>
    apiFetch<IngestPipelineStatus>("/api/v1/external-sessions/pipeline"),
  syncCloudExternalSessions: (force = false) =>
    apiFetch<CloudSyncResult>("/api/v1/external-sessions/sync-all", {
      method: "POST",
      body: JSON.stringify({ force }),
    }),
  triggerNodeSync: (nodeId: string, force = false) =>
    apiFetch<{ status: string; node_id: string; force: boolean }>(
      `/api/v1/nodes/${encodeURIComponent(nodeId)}/sync`,
      {
        method: "POST",
        body: JSON.stringify({ force }),
      }
    ),
  undoAutoProjectAssign: () =>
    apiFetch<{ reverted: number }>("/api/v1/sessions/classify-batch/undo-projects", {
      method: "POST",
    }),
  undoTagConsolidation: () =>
    apiFetch<{ reverted: number }>("/api/v1/sessions/classify-batch/undo-tags", {
      method: "POST",
    }),
  listTodos: (params?: { status?: string; project_id?: string }) => {
    const q = new URLSearchParams();
    if (params?.status) q.set("status", params.status);
    if (params?.project_id) q.set("project_id", params.project_id);
    const qs = q.toString();
    return apiFetch<TodoListResponse>(`/api/v1/todos${qs ? `?${qs}` : ""}`);
  },
  createTodo: (req: {
    title: string;
    notes?: string;
    status?: string;
    priority?: string;
    project_id?: string;
    due_at?: string;
    remind_at?: string;
    source_type?: string;
    source_ref?: string;
    source_label?: string;
    smart_parse?: boolean;
    context?: string;
  }) =>
    apiFetch<TodoItem | { item: TodoItem; items: TodoItem[] }>("/api/v1/todos", {
      method: "POST",
      body: JSON.stringify(req),
    }),
  updateTodo: (todoId: string, patch: TodoPatch) =>
    apiFetch<TodoItem>(`/api/v1/todos/${encodeURIComponent(todoId)}`, {
      method: "PATCH",
      body: JSON.stringify(patch),
    }),
  deleteTodo: (todoId: string) =>
    apiFetch<{ status: string; id: string }>(`/api/v1/todos/${encodeURIComponent(todoId)}`, {
      method: "DELETE",
    }),
  snoozeTodo: (todoId: string, req: { minutes?: number; preset?: string; remind_at?: string }) =>
    apiFetch<TodoItem>(`/api/v1/todos/${encodeURIComponent(todoId)}/snooze`, {
      method: "POST",
      body: JSON.stringify(req),
    }),
  startSessionFromTodo: (todoId: string, worker?: string) =>
    apiFetch<{ session: Session; todo: TodoItem }>(
      `/api/v1/todos/${encodeURIComponent(todoId)}/start-session`,
      {
        method: "POST",
        body: JSON.stringify(worker ? { worker } : {}),
      }
    ),
  getTodoConfig: () => apiFetch<TodoReminderConfig>("/api/v1/todos/config"),
  updateTodoConfig: (cfg: TodoReminderConfig) =>
    apiFetch<TodoReminderConfig>("/api/v1/todos/config", {
      method: "PUT",
      body: JSON.stringify(cfg),
    }),
  sendTodoDigestNow: () =>
    apiFetch<{ sent: boolean; count: number }>("/api/v1/todos/digest/send", {
      method: "POST",
    }),
  dismissInboxBatch: (req: { ids?: string[]; all?: boolean }) =>
    apiFetch<{ status: string; dismissed: number }>("/api/v1/inbox/dismiss-batch", {
      method: "POST",
      body: JSON.stringify(req),
    }),
  listSessionSubagents: (sessionId: string, signal?: AbortSignal) =>
    apiFetch<{ subagents: SubagentRun[] }>(
      `/api/v1/sessions/${encodeURIComponent(sessionId)}/subagents`,
      signal ? { signal } : undefined
    ),
  getSubagentEvents: (
    sessionId: string,
    runId: string,
    afterSeq = 0,
    limit = 100,
    signal?: AbortSignal
  ) => {
    const q = new URLSearchParams();
    q.set("after_seq", String(afterSeq));
    q.set("limit", String(limit));
    return apiFetch<SubagentEventsResponse>(
      `/api/v1/sessions/${encodeURIComponent(sessionId)}/subagents/${encodeURIComponent(runId)}/events?${q.toString()}`,
      signal ? { signal } : undefined
    );
  },
  getWorldOverview,
  listWorldCases,
  getWorldCaseDetail,
  resolveWorldCase,
  linkWorldCases,
};

export async function getWorldOverview(zone?: string): Promise<WorldOverview> {
  const qs = zone ? `?zone=${encodeURIComponent(zone)}` : "";
  return apiFetch<WorldOverview>(`/api/v1/world/overview${qs}`);
}

export async function listWorldCases(params?: {
  zone?: string;
  status?: string;
  kind?: string;
  q?: string;
  include_closed?: boolean;
  limit?: number;
}): Promise<WorldCase[]> {
  const q = new URLSearchParams();
  if (params?.zone) q.set("zone", params.zone);
  if (params?.status) q.set("status", params.status);
  if (params?.kind) q.set("kind", params.kind);
  if (params?.q) q.set("q", params.q);
  if (params?.include_closed) q.set("include_closed", "1");
  if (typeof params?.limit === "number" && params.limit > 0) {
    q.set("limit", String(params.limit));
  }
  const qs = q.toString();
  const res = await apiFetch<WorldCase[] | { cases?: WorldCase[] }>(
    `/api/v1/world/cases${qs ? `?${qs}` : ""}`
  );
  if (Array.isArray(res)) return res;
  return res?.cases ?? [];
}

export async function getWorldCaseDetail(caseId: string): Promise<WorldCaseDetail> {
  return apiFetch<WorldCaseDetail>(
    `/api/v1/world/cases/${encodeURIComponent(caseId)}`
  );
}

export async function resolveWorldCase(
  caseId: string,
  status = "resolved",
  note?: string
): Promise<WorldCase> {
  const body: { status: string; note?: string } = { status };
  if (note) body.note = note;
  const res = await apiFetch<WorldCase | { case?: WorldCase }>(
    `/api/v1/world/cases/${encodeURIComponent(caseId)}/resolve`,
    {
      method: "POST",
      body: JSON.stringify(body),
    }
  );
  if (res && typeof res === "object" && "case" in res && res.case && typeof res.case === "object") {
    return res.case;
  }
  return res as WorldCase;
}

export async function linkWorldCases(
  caseId: string,
  targetCaseId: string,
  relation: string,
  evidence?: string
): Promise<WorldCaseRelation> {
  const body: {
    case_id: string;
    target_case_id: string;
    relation: string;
    evidence?: string;
  } = {
    case_id: caseId,
    target_case_id: targetCaseId,
    relation,
  };
  if (evidence) body.evidence = evidence;
  const res = await apiFetch<WorldCaseRelation | { relation?: WorldCaseRelation }>(
    "/api/v1/world/cases/link",
    {
      method: "POST",
      body: JSON.stringify(body),
    }
  );
  if (
    res &&
    typeof res === "object" &&
    "relation" in res &&
    typeof res.relation === "object" &&
    res.relation !== null
  ) {
    return res.relation;
  }
  return res as WorldCaseRelation;
}

export async function getProvidersOverview(): Promise<ProvidersOverview> {
  return apiFetch<ProvidersOverview>("/api/v1/providers");
}

export async function saveModelProvider(
  provider: ModelProvider
): Promise<{ provider: ModelProvider; overview: ProvidersOverview }> {
  return apiFetch<{ provider: ModelProvider; overview: ProvidersOverview }>("/api/v1/providers", {
    method: "POST",
    body: JSON.stringify(provider),
  });
}

export async function deleteModelProvider(id: string): Promise<ProvidersOverview> {
  return apiFetch<ProvidersOverview>(`/api/v1/providers/${encodeURIComponent(id)}`, {
    method: "DELETE",
  });
}

export async function importLocalProviders(): Promise<{
  result: ProviderImportResult;
  overview: ProvidersOverview;
}> {
  return apiFetch<{ result: ProviderImportResult; overview: ProvidersOverview }>(
    "/api/v1/providers/import",
    { method: "POST", body: JSON.stringify({}) }
  );
}

export async function testModelProvider(id: string): Promise<ProviderProbeResult> {
  return apiFetch<ProviderProbeResult>(`/api/v1/providers/${encodeURIComponent(id)}/test`, {
    method: "POST",
  });
}

export async function testUnsavedModelProvider(
  draft: ModelProvider
): Promise<ProviderProbeResult> {
  return apiFetch<ProviderProbeResult>("/api/v1/providers/test", {
    method: "POST",
    body: JSON.stringify(draft),
  });
}

export async function previewProviderSync(req: {
  targets?: string[];
  allow_subscription_override?: boolean;
}): Promise<{ plans: ProviderSyncPlan[] }> {
  return apiFetch<{ plans: ProviderSyncPlan[] }>("/api/v1/providers/sync/preview", {
    method: "POST",
    body: JSON.stringify(req),
  });
}

export async function applyProviderSync(req: {
  targets?: string[];
  allow_subscription_override?: boolean;
}): Promise<{ results: ProviderSyncResult[]; overview: ProvidersOverview }> {
  return apiFetch<{ results: ProviderSyncResult[]; overview: ProvidersOverview }>(
    "/api/v1/providers/sync",
    {
      method: "POST",
      body: JSON.stringify(req),
    }
  );
}

export async function updateProviderTargetBinding(
  target: string,
  binding: TargetBinding
): Promise<ProvidersOverview> {
  return apiFetch<ProvidersOverview>(
    `/api/v1/providers/targets/${encodeURIComponent(target)}/binding`,
    {
      method: "PUT",
      body: JSON.stringify(binding),
    }
  );
}

export async function restoreProviderTarget(
  target: string
): Promise<{ result: ProviderRestoreResult; overview: ProvidersOverview }> {
  return apiFetch<{ result: ProviderRestoreResult; overview: ProvidersOverview }>(
    `/api/v1/providers/targets/${encodeURIComponent(target)}/restore`,
    { method: "POST" }
  );
}

// --- Backup & Host Migration API ---

export async function getBackupOverview(): Promise<BackupOverviewResponse> {
  return apiFetch<BackupOverviewResponse>("/api/v1/backup/overview");
}

export async function saveBackupTarget(
  target: BackupTargetConfig,
  overwrite: boolean
): Promise<{ target: BackupTargetConfig; overview: BackupOverviewResponse }> {
  return apiFetch<{ target: BackupTargetConfig; overview: BackupOverviewResponse }>(
    "/api/v1/backup/targets",
    {
      method: "POST",
      body: JSON.stringify({ target, overwrite }),
    }
  );
}

export async function deleteBackupTarget(
  name: string
): Promise<{ deleted: string; overview: BackupOverviewResponse }> {
  return apiFetch<{ deleted: string; overview: BackupOverviewResponse }>(
    `/api/v1/backup/targets/${encodeURIComponent(name)}`,
    { method: "DELETE" }
  );
}

export async function testBackupTarget(
  name: string
): Promise<{ ok: boolean; message?: string; error?: string }> {
  return apiFetch<{ ok: boolean; message?: string; error?: string }>(
    `/api/v1/backup/targets/${encodeURIComponent(name)}/test`,
    { method: "POST" }
  );
}

export async function testBackupDraftTarget(
  target: BackupTargetConfig,
  editingExisting = false
): Promise<{ ok: boolean; message?: string; error?: string }> {
  return apiFetch<{ ok: boolean; message?: string; error?: string }>(
    "/api/v1/backup/targets/test",
    {
      method: "POST",
      body: JSON.stringify({ target, editing_existing: editingExisting }),
    }
  );
}

export async function pushBackupTarget(
  name: string,
  opts: {
    passphrase?: string;
    async?: boolean;
    exclude_imported?: boolean;
    exclude_secrets?: boolean;
  } = {}
): Promise<{ job?: BackupActiveJob; report?: unknown }> {
  return apiFetch<{ job?: BackupActiveJob; report?: unknown }>(
    `/api/v1/backup/targets/${encodeURIComponent(name)}/push`,
    {
      method: "POST",
      body: JSON.stringify(opts),
    }
  );
}

export async function listBackupSnapshots(
  name: string,
  passphrase?: string
): Promise<{ snapshots: BackupSnapshotSummary[] }> {
  return apiFetch<{ snapshots: BackupSnapshotSummary[] }>(
    `/api/v1/backup/targets/${encodeURIComponent(name)}/snapshots`,
    {
      method: "POST",
      body: JSON.stringify({ passphrase: passphrase || "" }),
    }
  );
}

export async function verifyBackupTarget(
  name: string,
  opts: { passphrase?: string; read_data?: boolean } = {}
): Promise<{ report: BackupVerifyReport }> {
  return apiFetch<{ report: BackupVerifyReport }>(
    `/api/v1/backup/targets/${encodeURIComponent(name)}/verify`,
    {
      method: "POST",
      body: JSON.stringify(opts),
    }
  );
}

export async function pruneBackupTarget(
  name: string,
  opts: {
    passphrase?: string;
    keep_last: number;
    keep_daily: number;
    keep_weekly: number;
    dry_run?: boolean;
  }
): Promise<{ report: BackupPruneReport }> {
  return apiFetch<{ report: BackupPruneReport }>(
    `/api/v1/backup/targets/${encodeURIComponent(name)}/prune`,
    {
      method: "POST",
      body: JSON.stringify(opts),
    }
  );
}

export async function saveBackupSchedule(
  policy: BackupSchedulePolicy
): Promise<{ schedule: BackupSchedulePolicy; overview: BackupOverviewResponse }> {
  return apiFetch<{ schedule: BackupSchedulePolicy; overview: BackupOverviewResponse }>(
    "/api/v1/backup/schedule",
    {
      method: "PUT",
      body: JSON.stringify(policy),
    }
  );
}

export async function createBackupExport(opts: {
  encrypt: boolean;
  passphrase?: string;
  exclude_imported?: boolean;
  exclude_secrets?: boolean;
}): Promise<BackupStagedExportInfo> {
  return apiFetch<BackupStagedExportInfo>("/api/v1/backup/export", {
    method: "POST",
    body: JSON.stringify(opts),
  });
}

export async function uploadBackupImportArchive(
  file: File
): Promise<BackupUploadedImportInfo> {
  const form = new FormData();
  form.append("file", file, file.name);
  return apiFetch<BackupUploadedImportInfo>("/api/v1/backup/import/upload", {
    method: "POST",
    body: form,
  });
}

export async function previewBackupImport(req: {
  upload_id?: string;
  server_path?: string;
  passphrase?: string;
  path_remaps?: BackupPathRemap[];
  keep_local_network_config?: boolean;
  clear_stale_worktrees?: boolean;
}): Promise<{ report: BackupRestoreReport }> {
  return apiFetch<{ report: BackupRestoreReport }>("/api/v1/backup/import/preview", {
    method: "POST",
    body: JSON.stringify(req),
  });
}

export async function applyBackupImport(req: {
  upload_id?: string;
  server_path?: string;
  passphrase?: string;
  path_remaps?: BackupPathRemap[];
  keep_local_network_config?: boolean;
  clear_stale_worktrees?: boolean;
}): Promise<BackupRestoreCutoverResponse> {
  return apiFetch<BackupRestoreCutoverResponse>("/api/v1/backup/import/apply", {
    method: "POST",
    body: JSON.stringify(req),
  });
}

export async function previewBackupSnapshotRestore(
  targetName: string,
  req: {
    snapshot_id: string;
    passphrase?: string;
    path_remaps?: BackupPathRemap[];
    keep_local_network_config?: boolean;
    clear_stale_worktrees?: boolean;
  }
): Promise<{ report: BackupRestoreReport }> {
  return apiFetch<{ report: BackupRestoreReport }>(
    `/api/v1/backup/targets/${encodeURIComponent(targetName)}/restore/preview`,
    {
      method: "POST",
      body: JSON.stringify(req),
    }
  );
}

export async function applyBackupSnapshotRestore(
  targetName: string,
  req: {
    snapshot_id: string;
    passphrase?: string;
    path_remaps?: BackupPathRemap[];
    keep_local_network_config?: boolean;
    clear_stale_worktrees?: boolean;
  }
): Promise<BackupRestoreCutoverResponse> {
  return apiFetch<BackupRestoreCutoverResponse>(
    `/api/v1/backup/targets/${encodeURIComponent(targetName)}/restore/apply`,
    {
      method: "POST",
      body: JSON.stringify(req),
    }
  );
}

export async function getBackupRestoreStatus(): Promise<{
  status: BackupRestoreCutoverStatus | null;
}> {
  return apiFetch<{ status: BackupRestoreCutoverStatus | null }>("/api/v1/backup/restore/status");
}
