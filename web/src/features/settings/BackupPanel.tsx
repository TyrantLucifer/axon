import { useCallback, useEffect, useRef, useState, type FormEvent } from "react";
import {
  Check,
  CheckCircle2,
  Clock,
  Cloud,
  CloudUpload,
  Copy,
  Database,
  Download,
  Edit3,
  FolderArchive,
  HardDrive,
  History,
  KeyRound,
  Loader2,
  Lock,
  LockOpen,
  Play,
  Plus,
  RefreshCw,
  RotateCcw,
  ShieldAlert,
  ShieldCheck,
  Trash2,
  Upload,
  Wrench,
} from "lucide-react";
import {
  api,
  applyBackupImport,
  applyBackupSnapshotRestore,
  createBackupExport,
  deleteBackupTarget,
  getBackupOverview,
  getBackupRestoreStatus,
  listBackupSnapshots,
  previewBackupImport,
  previewBackupSnapshotRestore,
  pruneBackupTarget,
  pushBackupTarget,
  saveBackupSchedule,
  saveBackupTarget,
  testBackupDraftTarget,
  testBackupTarget,
  uploadBackupImportArchive,
  verifyBackupTarget,
} from "../../api/client";
import type {
  BackupOverviewResponse,
  BackupPathRemap,
  BackupPruneReport,
  BackupRestoreReport,
  BackupSchedulePolicy,
  BackupSnapshotSummary,
  BackupStagedExportInfo,
  BackupTargetConfig,
  BackupTargetSummary,
  BackupUploadedImportInfo,
  BackupVerifyReport,
} from "../../types";
import { withBasePath } from "../../utils/basePath";
import {
  BACKUP_DRIVER_TEMPLATES,
  buildDraftFromTemplate,
  buildImportMigrationCommand,
  buildSnapshotRestoreCommand,
  describeTargetLocation,
  formatBackupBytes,
  formatBackupDateTime,
} from "./backupHelpers";

const CADENCE_LABELS: Record<string, string> = {
  hourly: "每小时",
  every_6h: "每 6 小时",
  every_12h: "每 12 小时",
  daily: "每天",
  weekly: "每周",
};

const WEEKDAY_LABELS = ["周日", "周一", "周二", "周三", "周四", "周五", "周六"];

export function BackupPanel() {
  const [overview, setOverview] = useState<BackupOverviewResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [toast, setToast] = useState("");
  const [errorMsg, setErrorMsg] = useState("");
  const [copiedKey, setCopiedKey] = useState("");

  // Offline export state
  const [exportOpen, setExportOpen] = useState(false);
  const [exportEncrypt, setExportEncrypt] = useState(false);
  const [exportPassphrase, setExportPassphrase] = useState("");
  const [exportExcludeImported, setExportExcludeImported] = useState(false);
  const [exportExcludeSecrets, setExportExcludeSecrets] = useState(false);
  const [exporting, setExporting] = useState(false);
  const [stagedExport, setStagedExport] = useState<BackupStagedExportInfo | null>(null);
  const [remapOld, setRemapOld] = useState("/home/olduser");
  const [remapNew, setRemapNew] = useState("/home/newuser");

  // Offline archive import state
  const [importOpen, setImportOpen] = useState(false);
  const [importSourceMode, setImportSourceMode] = useState<"upload" | "server_path">("upload");
  const [uploadingArchive, setUploadingArchive] = useState(false);
  const [uploadedInfo, setUploadedInfo] = useState<BackupUploadedImportInfo | null>(null);
  const [serverArchivePath, setServerArchivePath] = useState("");
  const [importPassphrase, setImportPassphrase] = useState("");
  const [importRemaps, setImportRemaps] = useState<BackupPathRemap[]>([
    { old_prefix: "", new_prefix: "" },
  ]);
  const [importKeepNet, setImportKeepNet] = useState(true);
  const [importClearWT, setImportClearWT] = useState(true);
  const [previewingImport, setPreviewingImport] = useState(false);
  const [importPreview, setImportPreview] = useState<BackupRestoreReport | null>(null);
  const [confirmedImportReq, setConfirmedImportReq] = useState<{
    upload_id?: string;
    server_path?: string;
    passphrase?: string;
    path_remaps?: BackupPathRemap[];
    keep_local_network_config: boolean;
    clear_stale_worktrees: boolean;
  } | null>(null);
  const importPreviewSeqRef = useRef(0);
  const [applyingImport, setApplyingImport] = useState(false);

  // Cloud snapshot one-click restore state (isolated from offline import remaps)
  const [restoreSnapId, setRestoreSnapId] = useState("");
  const [snapRemaps, setSnapRemaps] = useState<BackupPathRemap[]>([
    { old_prefix: "", new_prefix: "" },
  ]);
  const [snapKeepNet, setSnapKeepNet] = useState(true);
  const [snapClearWT, setSnapClearWT] = useState(true);
  const [previewingSnapRestore, setPreviewingSnapRestore] = useState(false);
  const [snapRestorePreview, setSnapRestorePreview] = useState<BackupRestoreReport | null>(null);
  const [applyingSnapRestore, setApplyingSnapRestore] = useState(false);

  // Live daemon restart watcher after Web UI restore cutover (verifies durable restore_id terminal status)
  const [cutoverPhase, setCutoverPhase] = useState<"idle" | "restarting" | "succeeded" | "failed">("idle");
  const [cutoverRestoreId, setCutoverRestoreId] = useState("");
  const [cutoverMsg, setCutoverMsg] = useState("");

  // Target editor state
  const [editorOpen, setEditorOpen] = useState(false);
  const [editingExisting, setEditingExisting] = useState(false);
  const [selectedTplId, setSelectedTplId] = useState("qiniu");
  const [draft, setDraft] = useState<BackupTargetConfig>(() =>
    buildDraftFromTemplate(BACKUP_DRIVER_TEMPLATES[0])
  );
  const [savingTarget, setSavingTarget] = useState(false);
  const [testingDraft, setTestingDraft] = useState(false);
  const [draftTestResult, setDraftTestResult] = useState<{ ok: boolean; text: string } | null>(null);

  // Per-target transient actions
  const [testingName, setTestingName] = useState("");
  const [confirmDeleteName, setConfirmDeleteName] = useState("");
  const [pushPromptTarget, setPushPromptTarget] = useState("");
  const [pushPassphrase, setPushPassphrase] = useState("");
  const [pushingName, setPushingName] = useState("");

  // Snapshot / Verify / Prune inspector state
  const [inspectedTarget, setInspectedTarget] = useState<BackupTargetSummary | null>(null);
  const [inspectPassphrase, setInspectPassphrase] = useState("");
  const [snapshots, setSnapshots] = useState<BackupSnapshotSummary[]>([]);
  const [loadingSnapshots, setLoadingSnapshots] = useState(false);
  const [verifying, setVerifying] = useState(false);
  const [verifyReport, setVerifyReport] = useState<BackupVerifyReport | null>(null);
  const [pruning, setPruning] = useState(false);
  const [pruneReport, setPruneReport] = useState<BackupPruneReport | null>(null);
  const [pruneKeepLast, setPruneKeepLast] = useState(10);
  const [pruneKeepDaily, setPruneKeepDaily] = useState(7);
  const [pruneKeepWeekly, setPruneKeepWeekly] = useState(4);

  // Schedule editor state
  const [scheduleDraft, setScheduleDraft] = useState<BackupSchedulePolicy | null>(null);
  const [savingSchedule, setSavingSchedule] = useState(false);

  const notify = (msg: string) => {
    setErrorMsg("");
    setToast(msg);
    window.setTimeout(() => setToast((cur) => (cur === msg ? "" : cur)), 4500);
  };

  const copyText = async (key: string, text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedKey(key);
      window.setTimeout(() => setCopiedKey((cur) => (cur === key ? "" : cur)), 2000);
    } catch {
      notify("请手动选中复制命令");
    }
  };

  const loadOverview = useCallback(async (silent = false) => {
    if (!silent) setRefreshing(true);
    try {
      const ov = await getBackupOverview();
      setOverview(ov);
      setScheduleDraft((prev) => prev ?? ov.schedule);
    } catch (e) {
      if (!silent) {
        setErrorMsg(e instanceof Error ? e.message : "读取备份总览失败");
      }
    } finally {
      setLoading(false);
      if (!silent) setRefreshing(false);
    }
  }, []);

  useEffect(() => {
    void loadOverview(false);
  }, [loadOverview]);

  // Poll every 3s while a background push/export/prune job is active.
  useEffect(() => {
    if (!overview?.active_job) return;
    const timer = window.setInterval(() => {
      void loadOverview(true);
    }, 3000);
    return () => window.clearInterval(timer);
  }, [overview?.active_job, loadOverview]);

  const handleSelectTemplate = (tplId: string) => {
    const tpl = BACKUP_DRIVER_TEMPLATES.find((t) => t.id === tplId);
    if (!tpl) return;
    setSelectedTplId(tpl.id);
    setDraftTestResult(null);
    setDraft((prev) => {
      const fresh = buildDraftFromTemplate(tpl);
      if (editingExisting) {
        return { ...fresh, name: prev.name };
      }
      return fresh;
    });
  };

  const openCreateEditor = () => {
    setEditingExisting(false);
    setSelectedTplId("qiniu");
    setDraft(buildDraftFromTemplate(BACKUP_DRIVER_TEMPLATES[0]));
    setDraftTestResult(null);
    setEditorOpen(true);
  };

  const openEditEditor = (item: BackupTargetSummary) => {
    const cfg = item.config;
    setEditingExisting(true);
    const matchedTpl =
      BACKUP_DRIVER_TEMPLATES.find(
        (t) => t.type === cfg.type && (!t.preset || t.preset === cfg.preset)
      ) ?? BACKUP_DRIVER_TEMPLATES[0];
    setSelectedTplId(matchedTpl.id);
    setDraft({
      ...cfg,
      access_key: cfg.access_key ? "" : "",
      secret_key: "",
      password: "",
      service_account_json: "",
    });
    setDraftTestResult(null);
    setEditorOpen(true);
  };

  const handleTestDraft = async () => {
    setTestingDraft(true);
    setDraftTestResult(null);
    setErrorMsg("");
    try {
      const res = await testBackupDraftTarget(draft, editingExisting);
      setDraftTestResult({
        ok: res.ok,
        text: res.ok ? res.message || "连通性测试通过" : res.error || "连接失败",
      });
    } catch (e) {
      setDraftTestResult({
        ok: false,
        text: e instanceof Error ? e.message : "连通性测试异常",
      });
    } finally {
      setTestingDraft(false);
    }
  };

  const handleSaveTarget = async (e: FormEvent) => {
    e.preventDefault();
    setSavingTarget(true);
    setErrorMsg("");
    try {
      const res = await saveBackupTarget(draft, editingExisting);
      setOverview(res.overview);
      setEditorOpen(false);
      notify(`已保存存储目标「${res.target.name}」`);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "保存存储目标失败");
    } finally {
      setSavingTarget(false);
    }
  };

  const handleDeleteTarget = async (name: string) => {
    setErrorMsg("");
    try {
      const res = await deleteBackupTarget(name);
      setOverview(res.overview);
      setScheduleDraft(res.overview.schedule);
      setConfirmDeleteName("");
      if (inspectedTarget?.config.name === name) {
        setInspectedTarget(null);
        setSnapshots([]);
      }
      notify(`已删除存储目标「${name}」`);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "删除存储目标失败");
    }
  };

  const handleTestSavedTarget = async (name: string) => {
    setTestingName(name);
    setErrorMsg("");
    try {
      const res = await testBackupTarget(name);
      if (res.ok) {
        notify(`「${name}」${res.message || "连通性正常"}`);
      } else {
        setErrorMsg(`「${name}」连通性失败：${res.error || "未知错误"}`);
      }
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "连通性检测失败");
    } finally {
      setTestingName("");
    }
  };

  const handleTriggerPush = async (item: BackupTargetSummary, passOverride?: string) => {
    const name = item.config.name;
    if (item.config.encrypted && !item.passphrase_configured && !passOverride) {
      setPushPromptTarget(name);
      setPushPassphrase("");
      return;
    }
    setPushingName(name);
    setErrorMsg("");
    try {
      await pushBackupTarget(name, {
        passphrase: passOverride || undefined,
        async: true,
      });
      setPushPromptTarget("");
      setPushPassphrase("");
      notify(`已启动增量备份任务 → ${name}`);
      await loadOverview(true);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "触发增量备份失败");
    } finally {
      setPushingName("");
    }
  };

  const fetchSnapshots = async (item: BackupTargetSummary, passOverride?: string) => {
    const switchingTarget = inspectedTarget?.config.name !== item.config.name;
    let effectivePass = passOverride;
    if (switchingTarget) {
      setInspectPassphrase("");
      effectivePass = passOverride ?? "";
    } else if (effectivePass === undefined) {
      effectivePass = inspectPassphrase;
    }
    setInspectedTarget(item);
    setVerifyReport(null);
    setPruneReport(null);
    setSnapRestorePreview(null);
    setRestoreSnapId("");
    setLoadingSnapshots(true);
    setErrorMsg("");
    try {
      const res = await listBackupSnapshots(item.config.name, effectivePass);
      setSnapshots(res.snapshots ?? []);
    } catch (err) {
      setSnapshots([]);
      setErrorMsg(err instanceof Error ? err.message : "读取快照列表失败");
    } finally {
      setLoadingSnapshots(false);
    }
  };

  const handleVerify = async (readData: boolean) => {
    if (!inspectedTarget) return;
    setVerifying(true);
    setVerifyReport(null);
    setErrorMsg("");
    try {
      const res = await verifyBackupTarget(inspectedTarget.config.name, {
        passphrase: inspectPassphrase || undefined,
        read_data: readData,
      });
      setVerifyReport(res.report);
      if (res.report.ok) {
        notify(`仓库「${inspectedTarget.config.name}」校验通过`);
      } else {
        setErrorMsg("校验发现缺失或损坏数据块，请查看下方详情");
      }
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "完整性校验失败");
    } finally {
      setVerifying(false);
    }
  };

  const handlePrune = async (dryRun: boolean) => {
    if (!inspectedTarget) return;
    setPruning(true);
    setPruneReport(null);
    setErrorMsg("");
    try {
      const res = await pruneBackupTarget(inspectedTarget.config.name, {
        passphrase: inspectPassphrase || undefined,
        keep_last: pruneKeepLast,
        keep_daily: pruneKeepDaily,
        keep_weekly: pruneKeepWeekly,
        dry_run: dryRun,
      });
      setPruneReport(res.report);
      if (!dryRun) {
        notify(
          `清理完成：删除 ${res.report.deleted_snapshots?.length || 0} 个旧快照，回收 ${formatBackupBytes(res.report.reclaimed_bytes)}`
        );
        await fetchSnapshots(inspectedTarget, inspectPassphrase);
        await loadOverview(true);
      }
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "清理旧快照失败");
    } finally {
      setPruning(false);
    }
  };

  // Poll durable restore status + /healthz while axond performs atomic restore cutover and restarts.
  useEffect(() => {
    if (cutoverPhase !== "restarting" || !cutoverRestoreId) return;
    let cancelled = false;
    const deadline = Date.now() + 90_000;
    const poll = async () => {
      if (Date.now() > deadline) {
        if (!cancelled) {
          setCutoverPhase("failed");
          setCutoverMsg("等待服务恢复超时（90s），请检查主机 axond 运行状态与 .axon-restore-cutover.log。");
        }
        return;
      }
      try {
        const h = await api.healthz();
        if (cancelled || h?.status !== "ok") return;
        const stRes = await getBackupRestoreStatus();
        if (cancelled) return;
        const st = stRes?.status;
        if (!st || st.restore_id !== cutoverRestoreId) return;
        if (st.phase === "succeeded") {
          setCutoverPhase("succeeded");
          setCutoverMsg(
            st.previous_backup_dir
              ? `数据已恢复且服务重启就绪（原目录已安全保留至 ${st.previous_backup_dir}）！点击右侧刷新页面加载还原后的全部数据。`
              : "数据已恢复且服务重启就绪！点击右侧刷新页面加载还原后的全部数据。"
          );
          void loadOverview(true);
        } else if (st.phase === "rolled_back" || st.phase === "failed") {
          setCutoverPhase("failed");
          setCutoverMsg(`${st.message}${st.error ? `（详情：${st.error}）` : ""}`);
          void loadOverview(true);
        }
      } catch {
        // Expected transient disconnect while axond stops and restarts.
      }
    };
    const timer = window.setInterval(() => void poll(), 1500);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [cutoverPhase, cutoverRestoreId, loadOverview]);

  const beginCutoverWatcher = (restoreId: string, msg: string) => {
    setCutoverRestoreId(restoreId);
    setCutoverMsg(msg);
    setCutoverPhase("restarting");
  };

  const cleanRemaps = (list: BackupPathRemap[]): BackupPathRemap[] =>
    list.filter((r) => r.old_prefix.trim() && r.new_prefix.trim());

  const invalidateImportPreview = () => {
    importPreviewSeqRef.current++;
    setImportPreview(null);
    setConfirmedImportReq(null);
  };

  const handleUploadArchiveFile = async (file: File | null) => {
    if (!file) return;
    // Clear previous upload, preview, and passphrase immediately so failed uploads never reuse stale state.
    invalidateImportPreview();
    setUploadedInfo(null);
    setImportPassphrase("");
    setUploadingArchive(true);
    setErrorMsg("");
    try {
      const info = await uploadBackupImportArchive(file);
      setUploadedInfo(info);
      notify(`已上传迁移包「${info.filename}」(${formatBackupBytes(info.size)})，请点击校验并预览`);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "上传迁移包失败");
    } finally {
      setUploadingArchive(false);
    }
  };

  const handlePreviewImport = async () => {
    const reqSnapshot = {
      upload_id: importSourceMode === "upload" ? uploadedInfo?.id : undefined,
      server_path: importSourceMode === "server_path" ? serverArchivePath.trim() : undefined,
      passphrase: importPassphrase || undefined,
      path_remaps: cleanRemaps(importRemaps),
      keep_local_network_config: importKeepNet,
      clear_stale_worktrees: importClearWT,
    };
    const seq = ++importPreviewSeqRef.current;
    setPreviewingImport(true);
    setImportPreview(null);
    setConfirmedImportReq(null);
    setErrorMsg("");
    try {
      const res = await previewBackupImport(reqSnapshot);
      if (seq !== importPreviewSeqRef.current) return; // Discard stale response if user edited form mid-flight.
      setImportPreview(res.report);
      setConfirmedImportReq(reqSnapshot);
      notify(`校验通过：共 ${res.report.files_restored} 个文件，可安全导入`);
    } catch (err) {
      if (seq !== importPreviewSeqRef.current) return;
      setErrorMsg(err instanceof Error ? err.message : "校验迁移包失败");
    } finally {
      if (seq === importPreviewSeqRef.current) {
        setPreviewingImport(false);
      }
    }
  };

  const handleApplyImport = async () => {
    if (!confirmedImportReq) return;
    setApplyingImport(true);
    setErrorMsg("");
    try {
      const res = await applyBackupImport(confirmedImportReq);
      beginCutoverWatcher(res.restore_id, res.message);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "执行导入恢复失败");
    } finally {
      setApplyingImport(false);
    }
  };

  const handlePreviewSnapshotRestore = async (snapId: string) => {
    if (!inspectedTarget) return;
    setRestoreSnapId(snapId);
    setPreviewingSnapRestore(true);
    setSnapRestorePreview(null);
    setErrorMsg("");
    try {
      const res = await previewBackupSnapshotRestore(inspectedTarget.config.name, {
        snapshot_id: snapId,
        passphrase: inspectPassphrase || undefined,
        path_remaps: cleanRemaps(snapRemaps),
        keep_local_network_config: snapKeepNet,
        clear_stale_worktrees: snapClearWT,
      });
      setSnapRestorePreview(res.report);
      notify(`快照 ${snapId} 校验通过，共 ${res.report.files_restored} 个文件`);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "校验快照失败");
    } finally {
      setPreviewingSnapRestore(false);
    }
  };

  const handleApplySnapshotRestore = async () => {
    if (!inspectedTarget || !restoreSnapId) return;
    setApplyingSnapRestore(true);
    setErrorMsg("");
    try {
      const res = await applyBackupSnapshotRestore(inspectedTarget.config.name, {
        snapshot_id: restoreSnapId,
        passphrase: inspectPassphrase || undefined,
        path_remaps: cleanRemaps(snapRemaps),
        keep_local_network_config: snapKeepNet,
        clear_stale_worktrees: snapClearWT,
      });
      beginCutoverWatcher(res.restore_id, res.message);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "恢复云端快照失败");
    } finally {
      setApplyingSnapRestore(false);
    }
  };

  const handleCreateExport = async (e: FormEvent) => {
    e.preventDefault();
    if (exportEncrypt && !exportPassphrase.trim()) {
      setErrorMsg("开启客户端加密时请填写备份主密码");
      return;
    }
    setExporting(true);
    setStagedExport(null);
    setErrorMsg("");
    try {
      const info = await createBackupExport({
        encrypt: exportEncrypt,
        passphrase: exportEncrypt ? exportPassphrase : undefined,
        exclude_imported: exportExcludeImported,
        exclude_secrets: exportExcludeSecrets,
      });
      setStagedExport(info);
      notify(`离线全量迁移包已生成：${info.filename}`);
      await loadOverview(true);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "生成离线迁移包失败");
    } finally {
      setExporting(false);
    }
  };

  const handleSaveSchedule = async (e: FormEvent) => {
    e.preventDefault();
    if (!scheduleDraft) return;
    setSavingSchedule(true);
    setErrorMsg("");
    try {
      const res = await saveBackupSchedule(scheduleDraft);
      setScheduleDraft(res.schedule);
      setOverview(res.overview);
      notify(res.schedule.enabled ? "已开启并保存定时自动增量备份策略" : "已保存定时策略（当前未开启）");
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "保存定时策略失败");
    } finally {
      setSavingSchedule(false);
    }
  };

  if (loading && !overview) {
    return (
      <div className="empty-card">
        <Loader2 size={20} className="spin" />
        <p>正在盘点数据资产与备份目标...</p>
      </div>
    );
  }

  const b = overview?.breakdown;
  const targets = overview?.targets ?? [];
  const runs = overview?.recent_runs ?? [];
  const activeJob = overview?.active_job;
  const coreTotal = (b?.db_bytes || 0) + (b?.vault_bytes || 0) + (b?.other_core_bytes || 0);

  return (
    <div style={{ maxWidth: 980, display: "flex", flexDirection: "column", gap: 16 }}>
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
          <h2 className="ax-page-title">备份、整机搬迁与云端增量同步</h2>
          <p className="ax-page-subtitle">
            三层解耦存储架构：支持一键导出全量迁移包（含 NodeMesh 历史与凭证、零重传），也可挂载七牛云 / GCS / OSS / R2 / WebDAV / rclone 做客户端加密的 CAS 分块增量备份。
          </p>
        </div>
        <button
          type="button"
          className="ax-btn ax-btn-sm"
          disabled={refreshing}
          onClick={() => void loadOverview(false)}
        >
          <RefreshCw size={13} className={refreshing ? "spin" : ""} />
          <span>刷新状态</span>
        </button>
      </div>

      {toast && (
        <div className="feishu-toast" style={{ display: "flex", alignItems: "center", gap: 8 }}>
          <CheckCircle2 size={14} />
          <span>{toast}</span>
        </div>
      )}
      {errorMsg && (
        <div className="ax-guard-banner is-block" style={{ margin: 0 }} role="alert">
          <ShieldAlert size={16} />
          <div className="ax-guard-banner-body">
            <div className="ax-guard-banner-msg">{errorMsg}</div>
          </div>
        </div>
      )}
      {activeJob && (
        <div
          style={{
            padding: "10px 14px",
            borderRadius: 10,
            border: "1px solid var(--accent)",
            background: "var(--accent-soft)",
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            gap: 10,
            fontSize: 13,
          }}
        >
          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            <Loader2 size={15} className="spin" />
            <strong>{activeJob.message}</strong>
            <span style={{ color: "var(--text-secondary)", fontSize: 12 }}>
              ({activeJob.op} · {activeJob.trigger})
            </span>
          </div>
          <span className="ax-mono" style={{ fontSize: 11.5, color: "var(--muted)" }}>
            开始于 {formatBackupDateTime(activeJob.started_at)}
          </span>
        </div>
      )}

      {cutoverPhase !== "idle" && (
        <div
          style={{
            padding: "12px 14px",
            borderRadius: 10,
            border: `1px solid ${
              cutoverPhase === "succeeded"
                ? "var(--ax-corp-bd)"
                : cutoverPhase === "failed"
                ? "var(--red)"
                : "var(--accent)"
            }`,
            background:
              cutoverPhase === "succeeded"
                ? "var(--ax-corp-bg)"
                : cutoverPhase === "failed"
                ? "var(--red-soft)"
                : "var(--accent-soft)",
            color:
              cutoverPhase === "succeeded"
                ? "var(--ax-corp-fg)"
                : cutoverPhase === "failed"
                ? "var(--red)"
                : "var(--text-strong)",
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            gap: 12,
            flexWrap: "wrap",
            fontSize: 13,
          }}
        >
          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            {cutoverPhase === "restarting" ? (
              <Loader2 size={15} className="spin" />
            ) : cutoverPhase === "succeeded" ? (
              <CheckCircle2 size={15} />
            ) : (
              <ShieldAlert size={15} />
            )}
            <span>{cutoverMsg}</span>
          </div>
          {cutoverPhase === "succeeded" && (
            <button
              type="button"
              className="ax-btn ax-btn-primary ax-btn-sm"
              onClick={() => window.location.reload()}
            >
              <RefreshCw size={12} />
              <span>立即刷新页面</span>
            </button>
          )}
          {cutoverPhase === "failed" && (
            <button
              type="button"
              className="ax-btn ax-btn-sm"
              onClick={() => setCutoverPhase("idle")}
            >
              关闭提示
            </button>
          )}
        </div>
      )}

      {/* 1. Data Asset Overview & One-Click Offline Migration Export / Import */}
      <section className="ax-card">
        <div
          style={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            gap: 10,
            flexWrap: "wrap",
          }}
        >
          <div className="ax-card-title">
            <Database size={16} />
            <span>主端数据资产与离线整机搬迁</span>
          </div>
          <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
            <button
              type="button"
              className={`ax-btn ax-btn-sm ${importOpen ? "ax-btn-primary" : ""}`}
              onClick={() => {
                setImportOpen((v) => !v);
                setExportOpen(false);
              }}
            >
              <Upload size={13} />
              <span>{importOpen ? "收起导入面板" : "导入迁移包"}</span>
            </button>
            <button
              type="button"
              className="ax-btn ax-btn-primary ax-btn-sm"
              onClick={() => {
                setExportOpen((v) => !v);
                setImportOpen(false);
              }}
            >
              <FolderArchive size={13} />
              <span>{exportOpen ? "收起导出面板" : "一键导出全量迁移包"}</span>
            </button>
          </div>
        </div>

        <div
          style={{
            display: "grid",
            gridTemplateColumns: "repeat(auto-fit, minmax(190px, 1fr))",
            gap: 10,
            marginTop: 14,
          }}
        >
          <div style={metricTileStyle}>
            <div style={metricLabelStyle}>核心库与配置（热备）</div>
            <div className="ax-mono" style={metricValStyle}>
              {formatBackupBytes(coreTotal)}
            </div>
            <div style={metricSubStyle}>
              DB {formatBackupBytes(b?.db_bytes || 0)} · Vault {formatBackupBytes(b?.vault_bytes || 0)}
            </div>
          </div>
          <div style={metricTileStyle}>
            <div style={metricLabelStyle}>原生会话流 (sessions)</div>
            <div className="ax-mono" style={metricValStyle}>
              {formatBackupBytes(b?.sessions_bytes || 0)}
            </div>
            <div style={metricSubStyle}>追加日志，zstd 压缩率极高</div>
          </div>
          <div style={metricTileStyle}>
            <div style={metricLabelStyle}>Node 同步历史 (imported)</div>
            <div className="ax-mono" style={metricValStyle}>
              {formatBackupBytes(b?.imported_bytes || 0)}
            </div>
            <div style={metricSubStyle}>全量迁移含此项，Node 免重传</div>
          </div>
          <div style={metricTileStyle}>
            <div style={metricLabelStyle}>可迁移总计 / 自动排除</div>
            <div className="ax-mono" style={metricValStyle}>
              {formatBackupBytes(b?.total_migratable_bytes || 0)}
            </div>
            <div style={metricSubStyle}>
              自动跳过 worktrees / upgrades 等临时目录
            </div>
          </div>
        </div>

        {importOpen && (
          <div
            style={{
              marginTop: 14,
              padding: 14,
              borderRadius: 10,
              border: "1px solid var(--accent)",
              background: "var(--rail-bg)",
              display: "flex",
              flexDirection: "column",
              gap: 12,
            }}
          >
            <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", flexWrap: "wrap", gap: 8 }}>
              <div style={{ fontSize: 13, fontWeight: 600 }}>
                <Upload size={14} style={{ verticalAlign: -2, marginRight: 6 }} />
                导入离线迁移包（`.tar.zst` / `.tar.zst.enc`）
              </div>
              <div className="ax-segmented" role="tablist">
                <button
                  type="button"
                  className={`ax-segmented-btn ${importSourceMode === "upload" ? "is-active" : ""}`}
                  onClick={() => {
                    setImportSourceMode("upload");
                    invalidateImportPreview();
                  }}
                >
                  浏览器上传文件
                </button>
                <button
                  type="button"
                  className={`ax-segmented-btn ${importSourceMode === "server_path" ? "is-active" : ""}`}
                  onClick={() => {
                    setImportSourceMode("server_path");
                    invalidateImportPreview();
                  }}
                >
                  服务器本地路径（大包推荐）
                </button>
              </div>
            </div>

            {importSourceMode === "upload" ? (
              <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap" }}>
                <label className="ax-btn ax-btn-sm" style={{ cursor: "pointer" }}>
                  {uploadingArchive ? <Loader2 size={13} className="spin" /> : <Upload size={13} />}
                  <span>{uploadingArchive ? "正在流式上传..." : "选择迁移包文件"}</span>
                  <input
                    type="file"
                    accept=".zst,.enc,.tar"
                    style={{ display: "none" }}
                    disabled={uploadingArchive}
                    onChange={(e) => void handleUploadArchiveFile(e.target.files?.[0] ?? null)}
                  />
                </label>
                {uploadedInfo ? (
                  <span className="ax-badge" style={{ color: "var(--ax-corp-fg)", background: "var(--ax-corp-bg)", borderColor: "var(--ax-corp-bd)" }}>
                    <CheckCircle2 size={11} />
                    <span className="ax-mono">
                      {uploadedInfo.filename} ({formatBackupBytes(uploadedInfo.size)})
                    </span>
                  </span>
                ) : (
                  <span style={{ fontSize: 12, color: "var(--muted)" }}>
                    流式落盘不占内存；如文件超过数 GB，也可先 scp 到本机再切换到「服务器本地路径」。
                  </span>
                )}
              </div>
            ) : (
              <div>
                <label style={fieldLabelStyle}>服务器上的迁移包绝对路径 *</label>
                <input
                  className="ax-input ax-mono"
                  placeholder="/tmp/axon-backup-20270101.tar.zst"
                  value={serverArchivePath}
                  onChange={(e) => {
                    setServerArchivePath(e.target.value);
                    invalidateImportPreview();
                  }}
                />
              </div>
            )}

            <div style={{ maxWidth: 420 }}>
              <label style={fieldLabelStyle}>加密主密码（若迁移包未加密可留空）</label>
              <input
                type="password"
                className="ax-input ax-mono"
                placeholder="输入导出时设置的备份主密码"
                value={importPassphrase}
                onChange={(e) => {
                  setImportPassphrase(e.target.value);
                  invalidateImportPreview();
                }}
              />
            </div>

            {/* Path remaps */}
            <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
              <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between" }}>
                <label style={{ ...fieldLabelStyle, marginBottom: 0 }}>
                  跨机器路径重映射（可选，自动改写项目/会话的 repo_path）
                </label>
                <button
                  type="button"
                  className="ax-btn ax-btn-sm"
                  onClick={() => {
                    setImportRemaps((r) => [...r, { old_prefix: "", new_prefix: "" }]);
                    invalidateImportPreview();
                  }}
                >
                  <Plus size={11} />
                  <span>添加映射</span>
                </button>
              </div>
              {importRemaps.map((rm, idx) => (
                <div key={idx} style={{ display: "flex", gap: 8, alignItems: "center" }}>
                  <input
                    className="ax-input ax-mono"
                    style={{ flex: 1 }}
                    placeholder="旧机器前缀（例如 /home/olduser）"
                    value={rm.old_prefix}
                    onChange={(e) => {
                      setImportRemaps((prev) =>
                        prev.map((it, i) => (i === idx ? { ...it, old_prefix: e.target.value } : it))
                      );
                      invalidateImportPreview();
                    }}
                  />
                  <span style={{ color: "var(--muted)" }}>→</span>
                  <input
                    className="ax-input ax-mono"
                    style={{ flex: 1 }}
                    placeholder="新机器前缀（例如 /data00/newuser）"
                    value={rm.new_prefix}
                    onChange={(e) => {
                      setImportRemaps((prev) =>
                        prev.map((it, i) => (i === idx ? { ...it, new_prefix: e.target.value } : it))
                      );
                      invalidateImportPreview();
                    }}
                  />
                  {importRemaps.length > 1 && (
                    <button
                      type="button"
                      className="ax-btn ax-btn-sm"
                      onClick={() => {
                        setImportRemaps((prev) => prev.filter((_, i) => i !== idx));
                        invalidateImportPreview();
                      }}
                    >
                      <Trash2 size={11} />
                    </button>
                  )}
                </div>
              ))}
            </div>

            <div style={{ display: "flex", gap: 18, flexWrap: "wrap", fontSize: 13 }}>
              <label style={checkboxLabelStyle}>
                <input
                  type="checkbox"
                  checked={importKeepNet}
                  onChange={(e) => {
                    setImportKeepNet(e.target.checked);
                    invalidateImportPreview();
                  }}
                />
                <span>保留本机网络配置（推荐，重启后沿用当前网址访问）</span>
              </label>
              <label style={checkboxLabelStyle}>
                <input
                  type="checkbox"
                  checked={importClearWT}
                  onChange={(e) => {
                    setImportClearWT(e.target.checked);
                    invalidateImportPreview();
                  }}
                />
                <span>自动清理旧机器失效的 worktree 路径</span>
              </label>
            </div>

            <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                disabled={
                  previewingImport ||
                  uploadingArchive ||
                  (importSourceMode === "upload" ? !uploadedInfo : !serverArchivePath.trim())
                }
                onClick={() => void handlePreviewImport()}
              >
                {previewingImport ? <Loader2 size={13} className="spin" /> : <ShieldCheck size={13} />}
                <span>第 1 步：校验并预览</span>
              </button>
              {importPreview && (
                <button
                  type="button"
                  className="ax-btn ax-btn-danger ax-btn-sm"
                  disabled={applyingImport || Boolean(activeJob) || cutoverPhase === "restarting"}
                  onClick={() => void handleApplyImport()}
                >
                  {applyingImport ? <Loader2 size={13} className="spin" /> : <RotateCcw size={13} />}
                  <span>{applyingImport ? "正在解包并切换..." : "第 2 步：确认导入并自动重启恢复"}</span>
                </button>
              )}
            </div>

            {importPreview && (
              <div
                style={{
                  padding: 12,
                  borderRadius: 9,
                  border: "1px solid var(--ax-corp-bd)",
                  background: "var(--ax-corp-bg)",
                  color: "var(--ax-corp-fg)",
                  fontSize: 12.5,
                  display: "flex",
                  flexDirection: "column",
                  gap: 4,
                }}
              >
                <div>
                  <strong>✓ 迁移包校验通过（只读预览，尚未修改本机数据）</strong>
                </div>
                <div>
                  源主机：<code className="ax-mono">{importPreview.source_hostname || "未知"}</code> · 共{" "}
                  <strong>{importPreview.files_restored}</strong> 个文件（+{importPreview.symlinks_restored}{" "}
                  个符号链接），总计 <strong>{formatBackupBytes(importPreview.bytes_restored)}</strong>
                </div>
                <div style={{ opacity: 0.9 }}>
                  安全保障：确认导入后会先在隔离暂存区完成解包、校验与 SQLite 路径重映射，再优雅停止旧进程原子切换（原数据目录自动保留至 <code className="ax-mono">.pre-restore-*</code>，若重启探活失败自动回滚）。
                </div>
              </div>
            )}
          </div>
        )}

        {exportOpen && (
          <form
            onSubmit={(e) => void handleCreateExport(e)}
            style={{
              marginTop: 14,
              padding: 14,
              borderRadius: 10,
              border: "1px solid var(--border)",
              background: "var(--rail-bg)",
              display: "flex",
              flexDirection: "column",
              gap: 12,
            }}
          >
            <div style={{ fontSize: 12.5, color: "var(--text-secondary)" }}>
              默认打包完整主端状态（通过 SQLite <code className="ax-mono">VACUUM INTO</code> 在线一致性热备，不停机不影响当前会话）。导入新机器后 100% 还原为明文可用目录。
            </div>
            <div style={{ display: "flex", gap: 18, flexWrap: "wrap", fontSize: 13 }}>
              <label style={checkboxLabelStyle}>
                <input
                  type="checkbox"
                  checked={exportEncrypt}
                  onChange={(e) => setExportEncrypt(e.target.checked)}
                />
                <span>启用客户端 AES-256-GCM 加密（带密码压缩包）</span>
              </label>
              <label style={checkboxLabelStyle}>
                <input
                  type="checkbox"
                  checked={!exportExcludeImported}
                  onChange={(e) => setExportExcludeImported(!e.target.checked)}
                />
                <span>包含 imported/ 历史（Node 免重传）</span>
              </label>
              <label style={checkboxLabelStyle}>
                <input
                  type="checkbox"
                  checked={!exportExcludeSecrets}
                  onChange={(e) => setExportExcludeSecrets(!e.target.checked)}
                />
                <span>包含 API 密钥与飞书凭证</span>
              </label>
            </div>

            {exportEncrypt && (
              <div style={{ maxWidth: 420 }}>
                <label style={fieldLabelStyle}>备份主密码（导入新机器时需输入同一密码）*</label>
                <input
                  type="password"
                  className="ax-input ax-mono"
                  placeholder="请输入强密码（云端与本地均不保存此密码）"
                  value={exportPassphrase}
                  onChange={(e) => setExportPassphrase(e.target.value)}
                />
              </div>
            )}

            <div style={{ display: "flex", alignItems: "center", gap: 10 }}>
              <button
                type="submit"
                className="ax-btn ax-btn-primary ax-btn-sm"
                disabled={exporting || Boolean(activeJob)}
              >
                {exporting ? <Loader2 size={13} className="spin" /> : <Download size={13} />}
                <span>{exporting ? "正在打包压缩..." : "立即生成并下载迁移包"}</span>
              </button>
              <span style={{ fontSize: 11.5, color: "var(--muted)" }}>
                数据目录：<code className="ax-mono">{b?.data_dir}</code>
              </span>
            </div>

            {stagedExport && (
              <div
                style={{
                  padding: 12,
                  borderRadius: 9,
                  border: "1px solid var(--ax-corp-bd)",
                  background: "var(--surface)",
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
                    gap: 10,
                    flexWrap: "wrap",
                  }}
                >
                  <div>
                    <div style={{ fontSize: 13, fontWeight: 600 }}>
                      <CheckCircle2 size={14} style={{ verticalAlign: -2, marginRight: 5 }} />
                      已就绪：<code className="ax-mono">{stagedExport.filename}</code>
                    </div>
                    <div style={{ fontSize: 12, color: "var(--muted)", marginTop: 2 }}>
                      共 {stagedExport.report.file_count} 个文件 ·{" "}
                      {formatBackupBytes(stagedExport.report.uncompressed_bytes)} →{" "}
                      <strong>{formatBackupBytes(stagedExport.report.archive_bytes)}</strong> ·
                      链接有效期至 {formatBackupDateTime(stagedExport.expires_at)}
                    </div>
                  </div>
                  <a
                    className="ax-btn ax-btn-primary ax-btn-sm"
                    href={withBasePath(stagedExport.download_url)}
                    download={stagedExport.filename}
                  >
                    <Download size={13} />
                    <span>下载归档文件</span>
                  </a>
                </div>

                {/* New host migration helper command */}
                <div
                  style={{
                    paddingTop: 8,
                    borderTop: "1px solid var(--border)",
                    display: "flex",
                    flexDirection: "column",
                    gap: 6,
                  }}
                >
                  <div style={{ fontSize: 12, fontWeight: 600, color: "var(--text-secondary)" }}>
                    新机器导入命令（支持跨机器路径重映射，先 dry-run 预览再导入）：
                  </div>
                  <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
                    <input
                      className="ax-input ax-mono"
                      style={{ flex: 1, minWidth: 160 }}
                      placeholder="旧机器路径前缀（可选）"
                      value={remapOld}
                      onChange={(e) => setRemapOld(e.target.value)}
                    />
                    <span style={{ alignSelf: "center", color: "var(--muted)" }}>→</span>
                    <input
                      className="ax-input ax-mono"
                      style={{ flex: 1, minWidth: 160 }}
                      placeholder="新机器路径前缀（可选）"
                      value={remapNew}
                      onChange={(e) => setRemapNew(e.target.value)}
                    />
                  </div>
                  {(() => {
                    const cmd = buildImportMigrationCommand({
                      filename: stagedExport.filename,
                      encrypted: stagedExport.report.encrypted,
                      remapOld,
                      remapNew,
                      keepLocalNetwork: true,
                    });
                    return (
                      <div style={codeBoxStyle}>
                        <code className="ax-mono" style={{ fontSize: 12, wordBreak: "break-all" }}>
                          {cmd}
                        </code>
                        <button
                          type="button"
                          className="ax-btn ax-btn-sm"
                          onClick={() => void copyText("export-import-cmd", cmd)}
                        >
                          {copiedKey === "export-import-cmd" ? <Check size={12} /> : <Copy size={12} />}
                          <span>{copiedKey === "export-import-cmd" ? "已复制" : "复制"}</span>
                        </button>
                      </div>
                    );
                  })()}
                </div>
              </div>
            )}
          </form>
        )}
      </section>

      {/* 2. Pluggable Storage Targets */}
      <section className="ax-card">
        <div
          style={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            gap: 10,
            flexWrap: "wrap",
          }}
        >
          <div className="ax-card-title">
            <Cloud size={16} />
            <span>云存储与多后端备份目标（可插拔 BlobStore）</span>
          </div>
          <button
            type="button"
            className="ax-btn ax-btn-primary ax-btn-sm"
            onClick={() => (editorOpen ? setEditorOpen(false) : openCreateEditor())}
          >
            <Plus size={13} />
            <span>{editorOpen ? "关闭表单" : "添加存储目标"}</span>
          </button>
        </div>

        {/* Add/Edit Target Form */}
        {editorOpen && (
          <form
            onSubmit={(e) => void handleSaveTarget(e)}
            style={{
              marginTop: 14,
              padding: 14,
              borderRadius: 10,
              border: "1px solid var(--accent)",
              background: "var(--rail-bg)",
              display: "flex",
              flexDirection: "column",
              gap: 12,
            }}
          >
            <div style={{ fontSize: 13, fontWeight: 600 }}>
              {editingExisting ? `编辑存储目标「${draft.name}」` : "新增存储目标（选择存储后端模板）"}
            </div>

            {/* Provider quick-picker grid */}
            <div
              style={{
                display: "grid",
                gridTemplateColumns: "repeat(auto-fill, minmax(148px, 1fr))",
                gap: 8,
              }}
            >
              {BACKUP_DRIVER_TEMPLATES.map((tpl) => {
                const active = selectedTplId === tpl.id;
                return (
                  <button
                    key={tpl.id}
                    type="button"
                    onClick={() => handleSelectTemplate(tpl.id)}
                    style={{
                      textAlign: "left",
                      padding: "8px 10px",
                      borderRadius: 8,
                      border: `1px solid ${active ? "var(--accent)" : "var(--border)"}`,
                      background: active ? "var(--accent-soft)" : "var(--surface)",
                      cursor: "pointer",
                    }}
                  >
                    <div style={{ fontSize: 12.5, fontWeight: 600, color: "var(--text-strong)" }}>
                      {tpl.label}
                    </div>
                    <div style={{ fontSize: 11, color: "var(--muted)", marginTop: 2 }}>
                      {tpl.subtitle}
                    </div>
                  </button>
                );
              })}
            </div>

            {/* Common name & prefix */}
            <div className="ax-grid-3">
              <div>
                <label style={fieldLabelStyle}>目标名称 *</label>
                <input
                  className="ax-input ax-mono"
                  disabled={editingExisting}
                  required
                  placeholder="qiniu / gcs / nas"
                  value={draft.name}
                  onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                />
              </div>
              <div>
                <label style={fieldLabelStyle}>远端目录前缀 (prefix)</label>
                <input
                  className="ax-input ax-mono"
                  placeholder="primary"
                  value={draft.prefix || ""}
                  onChange={(e) => setDraft({ ...draft, prefix: e.target.value })}
                />
              </div>
              <div>
                <label style={fieldLabelStyle}>存储驱动类型</label>
                <input className="ax-input ax-mono" disabled value={`${draft.type}${draft.preset ? ` (${draft.preset})` : ""}`} />
              </div>
            </div>

            {/* Driver-specific fields */}
            {draft.type === "local" && (
              <div>
                <label style={fieldLabelStyle}>本地 / NAS 挂载目录路径 *</label>
                <input
                  className="ax-input ax-mono"
                  required
                  placeholder="/mnt/nas/axon-backups"
                  value={draft.path || ""}
                  onChange={(e) => setDraft({ ...draft, path: e.target.value })}
                />
              </div>
            )}

            {draft.type === "s3" && (
              <>
                <div className="ax-grid-3">
                  <div>
                    <label style={fieldLabelStyle}>Bucket 名称 *</label>
                    <input
                      className="ax-input ax-mono"
                      required
                      placeholder="my-axon-backup"
                      value={draft.bucket || ""}
                      onChange={(e) => setDraft({ ...draft, bucket: e.target.value })}
                    />
                  </div>
                  <div>
                    <label style={fieldLabelStyle}>Region</label>
                    <input
                      className="ax-input ax-mono"
                      placeholder="cn-east-1 / auto"
                      value={draft.region || ""}
                      onChange={(e) => setDraft({ ...draft, region: e.target.value })}
                    />
                  </div>
                  <div>
                    <label style={fieldLabelStyle}>Endpoint URL</label>
                    <input
                      className="ax-input ax-mono"
                      placeholder="https://s3.cn-east-1.qiniucs.com"
                      value={draft.endpoint || ""}
                      onChange={(e) => setDraft({ ...draft, endpoint: e.target.value })}
                    />
                  </div>
                </div>
                <div className="ax-grid-3">
                  <div>
                    <label style={fieldLabelStyle}>Access Key（或留空改用环境变量）</label>
                    <input
                      className="ax-input ax-mono"
                      placeholder={editingExisting ? "留空保持原密钥" : "AK..."}
                      value={draft.access_key || ""}
                      onChange={(e) => setDraft({ ...draft, access_key: e.target.value })}
                    />
                  </div>
                  <div>
                    <label style={fieldLabelStyle}>Secret Key</label>
                    <input
                      type="password"
                      className="ax-input ax-mono"
                      placeholder={editingExisting ? "留空保持原密钥" : "SK..."}
                      value={draft.secret_key || ""}
                      onChange={(e) => setDraft({ ...draft, secret_key: e.target.value })}
                    />
                  </div>
                  <div style={{ display: "flex", flexDirection: "column", justifyContent: "flex-end", paddingBottom: 6 }}>
                    <label style={checkboxLabelStyle}>
                      <input
                        type="checkbox"
                        checked={Boolean(draft.path_style)}
                        onChange={(e) => setDraft({ ...draft, path_style: e.target.checked })}
                      />
                      <span>使用 Path-Style（GCS / R2 / MinIO 勾选）</span>
                    </label>
                  </div>
                </div>
                <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 10 }}>
                  <div>
                    <label style={fieldLabelStyle}>Access Key 环境变量名（推荐）</label>
                    <input
                      className="ax-input ax-mono"
                      placeholder="例如 QINIU_AK / AWS_ACCESS_KEY_ID"
                      value={draft.access_key_env || ""}
                      onChange={(e) => setDraft({ ...draft, access_key_env: e.target.value })}
                    />
                  </div>
                  <div>
                    <label style={fieldLabelStyle}>Secret Key 环境变量名（推荐）</label>
                    <input
                      className="ax-input ax-mono"
                      placeholder="例如 QINIU_SK / AWS_SECRET_ACCESS_KEY"
                      value={draft.secret_key_env || ""}
                      onChange={(e) => setDraft({ ...draft, secret_key_env: e.target.value })}
                    />
                  </div>
                </div>
              </>
            )}

            {draft.type === "gcs" && (
              <>
                <div className="ax-grid-3">
                  <div>
                    <label style={fieldLabelStyle}>GCS Bucket 名称 *</label>
                    <input
                      className="ax-input ax-mono"
                      required
                      placeholder="my-axon-gcs-bucket"
                      value={draft.bucket || ""}
                      onChange={(e) => setDraft({ ...draft, bucket: e.target.value })}
                    />
                  </div>
                  <div>
                    <label style={fieldLabelStyle}>Service Account JSON 文件路径</label>
                    <input
                      className="ax-input ax-mono"
                      placeholder="~/.config/gcloud/sa-key.json"
                      value={draft.service_account_file || ""}
                      onChange={(e) => setDraft({ ...draft, service_account_file: e.target.value })}
                    />
                  </div>
                  <div>
                    <label style={fieldLabelStyle}>或 Token 环境变量</label>
                    <input
                      className="ax-input ax-mono"
                      placeholder="GCS_ACCESS_TOKEN（可选）"
                      value={draft.access_token_env || ""}
                      onChange={(e) => setDraft({ ...draft, access_token_env: e.target.value })}
                    />
                  </div>
                </div>
                <div>
                  <label style={fieldLabelStyle}>或直接粘贴 Service Account JSON（以 0600 权限本地保存）</label>
                  <textarea
                    className="ax-input ax-mono"
                    rows={3}
                    placeholder={editingExisting ? "留空保持已保存的 Service Account JSON" : '{"type":"service_account","client_email":"...","private_key":"-----BEGIN PRIVATE KEY-----..."}'}
                    value={draft.service_account_json || ""}
                    onChange={(e) => setDraft({ ...draft, service_account_json: e.target.value })}
                  />
                </div>
              </>
            )}

            {draft.type === "webdav" && (
              <div className="ax-grid-3">
                <div>
                  <label style={fieldLabelStyle}>WebDAV 地址 *</label>
                  <input
                    className="ax-input ax-mono"
                    required
                    placeholder="https://nas.example.com:5006/axon"
                    value={draft.endpoint || ""}
                    onChange={(e) => setDraft({ ...draft, endpoint: e.target.value })}
                  />
                </div>
                <div>
                  <label style={fieldLabelStyle}>用户名</label>
                  <input
                    className="ax-input ax-mono"
                    value={draft.username || ""}
                    onChange={(e) => setDraft({ ...draft, username: e.target.value })}
                  />
                </div>
                <div>
                  <label style={fieldLabelStyle}>密码（或留空用环境变量）</label>
                  <input
                    type="password"
                    className="ax-input ax-mono"
                    placeholder={editingExisting ? "留空保持原密码" : "WebDAV 密码"}
                    value={draft.password || ""}
                    onChange={(e) => setDraft({ ...draft, password: e.target.value })}
                  />
                </div>
              </div>
            )}

            {draft.type === "rclone" && (
              <div style={{ display: "grid", gridTemplateColumns: "2fr 1fr", gap: 10 }}>
                <div>
                  <label style={fieldLabelStyle}>rclone Remote 路径 *</label>
                  <input
                    className="ax-input ax-mono"
                    required
                    placeholder="gdrive:axon-backups 或 sftp-nas:/backups/axon"
                    value={draft.remote || ""}
                    onChange={(e) => setDraft({ ...draft, remote: e.target.value })}
                  />
                </div>
                <div>
                  <label style={fieldLabelStyle}>rclone 可执行路径（默认 rclone）</label>
                  <input
                    className="ax-input ax-mono"
                    placeholder="rclone"
                    value={draft.rclone_bin || ""}
                    onChange={(e) => setDraft({ ...draft, rclone_bin: e.target.value })}
                  />
                </div>
              </div>
            )}

            {draft.type === "exec" && (
              <div>
                <label style={fieldLabelStyle}>外部适配脚本路径（实现 put/get/stat/list/delete）*</label>
                <input
                  className="ax-input ax-mono"
                  required
                  placeholder="/usr/local/bin/my-storage-adapter.sh"
                  value={draft.command || ""}
                  onChange={(e) => setDraft({ ...draft, command: e.target.value })}
                />
              </div>
            )}

            {/* Encryption settings */}
            <div
              style={{
                paddingTop: 10,
                borderTop: "1px solid var(--border)",
                display: "flex",
                flexDirection: "column",
                gap: 8,
              }}
            >
              <label style={checkboxLabelStyle}>
                <input
                  type="checkbox"
                  checked={draft.encrypted}
                  onChange={(e) => setDraft({ ...draft, encrypted: e.target.checked })}
                />
                <span>
                  <Lock size={13} style={{ verticalAlign: -2, marginRight: 4 }} />
                  开启客户端端到端加密（AES-256-GCM，云端仅存密文块，恢复后 100% 还原明文）
                </span>
              </label>
              {draft.encrypted && (
                <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 10 }}>
                  <div>
                    <label style={fieldLabelStyle}>主密码环境变量名</label>
                    <input
                      className="ax-input ax-mono"
                      placeholder="AXON_BACKUP_PASSPHRASE"
                      value={draft.passphrase_env || ""}
                      onChange={(e) => setDraft({ ...draft, passphrase_env: e.target.value })}
                    />
                  </div>
                  <div>
                    <label style={fieldLabelStyle}>或本机密码文件路径（供定时自动备份免交互读取）</label>
                    <input
                      className="ax-input ax-mono"
                      placeholder="~/.axon/backup.pass (0600)"
                      value={draft.passphrase_file || ""}
                      onChange={(e) => setDraft({ ...draft, passphrase_file: e.target.value })}
                    />
                  </div>
                </div>
              )}
            </div>

            {draftTestResult && (
              <div
                style={{
                  padding: "8px 12px",
                  borderRadius: 8,
                  fontSize: 12.5,
                  border: `1px solid ${draftTestResult.ok ? "var(--ax-corp-bd)" : "var(--red)"}`,
                  background: draftTestResult.ok ? "var(--ax-corp-bg)" : "var(--red-soft)",
                  color: draftTestResult.ok ? "var(--ax-corp-fg)" : "var(--red)",
                }}
              >
                {draftTestResult.text}
              </div>
            )}

            <div style={{ display: "flex", gap: 8, justifyContent: "flex-end" }}>
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                disabled={testingDraft}
                onClick={() => void handleTestDraft()}
              >
                {testingDraft ? <Loader2 size={13} className="spin" /> : <ShieldCheck size={13} />}
                <span>测试连通性</span>
              </button>
              <button type="button" className="ax-btn ax-btn-sm" onClick={() => setEditorOpen(false)}>
                取消
              </button>
              <button type="submit" className="ax-btn ax-btn-primary ax-btn-sm" disabled={savingTarget}>
                {savingTarget ? <Loader2 size={13} className="spin" /> : <Check size={13} />}
                <span>{editingExisting ? "保存修改" : "保存目标"}</span>
              </button>
            </div>
          </form>
        )}

        {/* Configured targets list */}
        {targets.length === 0 ? (
          <div
            style={{
              marginTop: 14,
              padding: "20px 16px",
              borderRadius: 10,
              border: "1px dashed var(--border)",
              textAlign: "center",
              color: "var(--muted)",
              fontSize: 13,
            }}
          >
            尚未配置云端或本地增量备份目标。点击右上角「添加存储目标」接入七牛云、Google Cloud、NAS 或任意存储。
          </div>
        ) : (
          <div style={{ display: "flex", flexDirection: "column", gap: 10, marginTop: 14 }}>
            {targets.map((item) => {
              const cfg = item.config;
              const isInspected = inspectedTarget?.config.name === cfg.name;
              return (
                <div
                  key={cfg.name}
                  style={{
                    padding: "12px 14px",
                    borderRadius: 10,
                    border: `1px solid ${isInspected ? "var(--accent)" : "var(--border)"}`,
                    background: "var(--rail-bg)",
                    display: "flex",
                    flexDirection: "column",
                    gap: 8,
                  }}
                >
                  <div
                    style={{
                      display: "flex",
                      alignItems: "center",
                      justifyContent: "space-between",
                      gap: 10,
                      flexWrap: "wrap",
                    }}
                  >
                    <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                      {cfg.type === "local" ? <HardDrive size={15} /> : <Cloud size={15} />}
                      <strong className="ax-mono" style={{ fontSize: 14 }}>
                        {cfg.name}
                      </strong>
                      <span className="ax-badge">
                        {cfg.type}
                        {cfg.preset ? ` · ${cfg.preset}` : ""}
                      </span>
                      <span
                        className="ax-badge"
                        style={
                          cfg.encrypted
                            ? {
                                color: "var(--ax-corp-fg)",
                                background: "var(--ax-corp-bg)",
                                borderColor: "var(--ax-corp-bd)",
                              }
                            : undefined
                        }
                      >
                        {cfg.encrypted ? <Lock size={11} /> : <LockOpen size={11} />}
                        <span>{cfg.encrypted ? "端到端加密" : "明文"}</span>
                      </span>
                      {cfg.encrypted && !item.passphrase_configured && (
                        <span
                          className="ax-badge"
                          style={{
                            color: "var(--amber)",
                            background: "var(--amber-banner-bg)",
                            borderColor: "var(--amber-banner-border)",
                          }}
                          title="未在环境变量或密码文件中检测到主密码，手动推送时将弹窗提示输入，定时自动备份需配置 passphrase_env 或 passphrase_file"
                        >
                          <KeyRound size={11} />
                          <span>未绑定密码源</span>
                        </span>
                      )}
                    </div>

                    <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                      <button
                        type="button"
                        className="ax-btn ax-btn-primary ax-btn-sm"
                        disabled={Boolean(activeJob) || pushingName === cfg.name}
                        onClick={() => void handleTriggerPush(item)}
                      >
                        {pushingName === cfg.name ? (
                          <Loader2 size={12} className="spin" />
                        ) : (
                          <CloudUpload size={12} />
                        )}
                        <span>立即增量备份</span>
                      </button>
                      <button
                        type="button"
                        className="ax-btn ax-btn-sm"
                        disabled={testingName === cfg.name}
                        onClick={() => void handleTestSavedTarget(cfg.name)}
                      >
                        {testingName === cfg.name ? (
                          <Loader2 size={12} className="spin" />
                        ) : (
                          <ShieldCheck size={12} />
                        )}
                        <span>测连通</span>
                      </button>
                      <button
                        type="button"
                        className="ax-btn ax-btn-sm"
                        onClick={() => void fetchSnapshots(item)}
                      >
                        <History size={12} />
                        <span>快照与校验</span>
                      </button>
                      <button
                        type="button"
                        className="ax-btn ax-btn-sm"
                        onClick={() => openEditEditor(item)}
                        title="编辑目标"
                      >
                        <Edit3 size={12} />
                      </button>
                      {confirmDeleteName === cfg.name ? (
                        <button
                          type="button"
                          className="ax-btn ax-btn-danger ax-btn-sm"
                          onClick={() => void handleDeleteTarget(cfg.name)}
                        >
                          确认删除
                        </button>
                      ) : (
                        <button
                          type="button"
                          className="ax-btn ax-btn-sm"
                          onClick={() => setConfirmDeleteName(cfg.name)}
                          title="删除目标"
                        >
                          <Trash2 size={12} />
                        </button>
                      )}
                    </div>
                  </div>

                  <div
                    style={{
                      display: "flex",
                      justifyContent: "space-between",
                      gap: 10,
                      flexWrap: "wrap",
                      fontSize: 12,
                      color: "var(--muted)",
                    }}
                  >
                    <span className="ax-mono">{describeTargetLocation(cfg)}</span>
                    {item.last_run && (
                      <span>
                        最近：{item.last_run.status === "success" ? "✓ 成功" : "✕ 失败"} ·{" "}
                        {formatBackupDateTime(item.last_run.finished_at)}
                        {item.last_run.status === "success" && item.last_run.op === "push"
                          ? `（上传 ${formatBackupBytes(item.last_run.bytes_uploaded || 0)}，复用 ${item.last_run.chunks_reused || 0} 块）`
                          : ""}
                      </span>
                    )}
                  </div>

                  {/* Inline passphrase prompt when pushing encrypted target without configured passphrase source */}
                  {pushPromptTarget === cfg.name && (
                    <div
                      style={{
                        display: "flex",
                        gap: 8,
                        alignItems: "center",
                        paddingTop: 8,
                        borderTop: "1px solid var(--border)",
                      }}
                    >
                      <input
                        type="password"
                        className="ax-input ax-mono"
                        style={{ flex: 1 }}
                        placeholder="输入此目标的加密主密码以立即推送"
                        value={pushPassphrase}
                        onChange={(e) => setPushPassphrase(e.target.value)}
                      />
                      <button
                        type="button"
                        className="ax-btn ax-btn-primary ax-btn-sm"
                        disabled={!pushPassphrase}
                        onClick={() => void handleTriggerPush(item, pushPassphrase)}
                      >
                        <Play size={12} />
                        <span>开始推送</span>
                      </button>
                      <button
                        type="button"
                        className="ax-btn ax-btn-sm"
                        onClick={() => setPushPromptTarget("")}
                      >
                        取消
                      </button>
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        )}
      </section>

      {/* 3. Snapshot Browser, Verify & Prune Inspector */}
      {inspectedTarget && (
        <section className="ax-card">
          <div
            style={{
              display: "flex",
              alignItems: "center",
              justifyContent: "space-between",
              gap: 10,
              flexWrap: "wrap",
            }}
          >
            <div className="ax-card-title">
              <History size={16} />
              <span>
                快照管理与完整性校验 · <code className="ax-mono">{inspectedTarget.config.name}</code>
              </span>
            </div>
            <button
              type="button"
              className="ax-btn ax-btn-sm"
              onClick={() => setInspectedTarget(null)}
            >
              收起
            </button>
          </div>

          {/* Passphrase + action toolbar */}
          <div
            style={{
              display: "flex",
              gap: 8,
              alignItems: "center",
              flexWrap: "wrap",
              marginTop: 12,
            }}
          >
            {inspectedTarget.config.encrypted && !inspectedTarget.passphrase_configured && (
              <input
                type="password"
                className="ax-input ax-mono"
                style={{ maxWidth: 260 }}
                placeholder="输入主密码以解密快照列表"
                value={inspectPassphrase}
                onChange={(e) => setInspectPassphrase(e.target.value)}
              />
            )}
            <button
              type="button"
              className="ax-btn ax-btn-sm"
              disabled={loadingSnapshots}
              onClick={() => void fetchSnapshots(inspectedTarget, inspectPassphrase)}
            >
              <RefreshCw size={12} className={loadingSnapshots ? "spin" : ""} />
              <span>刷新快照</span>
            </button>
            <button
              type="button"
              className="ax-btn ax-btn-sm"
              disabled={verifying}
              onClick={() => void handleVerify(false)}
            >
              {verifying ? <Loader2 size={12} className="spin" /> : <ShieldCheck size={12} />}
              <span>快速索引校验</span>
            </button>
            <button
              type="button"
              className="ax-btn ax-btn-sm"
              disabled={verifying}
              onClick={() => void handleVerify(true)}
            >
              <span>全量读块校验</span>
            </button>
          </div>

          {verifyReport && (
            <div
              style={{
                marginTop: 10,
                padding: "9px 12px",
                borderRadius: 8,
                fontSize: 12.5,
                border: `1px solid ${verifyReport.ok ? "var(--ax-corp-bd)" : "var(--red)"}`,
                background: verifyReport.ok ? "var(--ax-corp-bg)" : "var(--red-soft)",
                color: verifyReport.ok ? "var(--ax-corp-fg)" : "var(--red)",
              }}
            >
              <strong>{verifyReport.ok ? "✓ 完整性校验通过" : "✕ 检测到异常数据块"}</strong> · 已检{" "}
              {verifyReport.snapshots_checked} 个快照，引用 {verifyReport.chunks_referenced} 块，存在{" "}
              {verifyReport.chunks_present} 块
              {verifyReport.chunks_verified > 0 ? `，哈希实测通过 ${verifyReport.chunks_verified} 块` : ""}
              {verifyReport.missing_chunks?.length ? `，缺失 ${verifyReport.missing_chunks.length} 块` : ""}
              {verifyReport.corrupt_chunks?.length ? `，损坏 ${verifyReport.corrupt_chunks.length} 块` : ""}
            </div>
          )}

          {/* Snapshot list */}
          {loadingSnapshots ? (
            <div style={{ padding: 18, color: "var(--muted)", fontSize: 13 }}>
              <Loader2 size={14} className="spin" style={{ verticalAlign: -2, marginRight: 6 }} />
              正在拉取快照清单...
            </div>
          ) : snapshots.length === 0 ? (
            <div style={{ padding: 16, color: "var(--muted)", fontSize: 13 }}>
              当前目标暂无快照记录，可点击上方「立即增量备份」创建首个快照。
            </div>
          ) : (
            <div style={{ overflowX: "auto", marginTop: 12 }}>
              <table style={{ width: "100%", borderCollapse: "collapse", fontSize: 12.5 }}>
                <thead>
                  <tr style={{ textAlign: "left", color: "var(--muted)", borderBottom: "1px solid var(--border)" }}>
                    <th style={thStyle}>快照 ID</th>
                    <th style={thStyle}>时间</th>
                    <th style={thStyle}>源主机</th>
                    <th style={thStyle}>文件数</th>
                    <th style={thStyle}>逻辑大小</th>
                    <th style={thStyle}>恢复命令</th>
                  </tr>
                </thead>
                <tbody>
                  {snapshots.map((s) => {
                    const cmd = buildSnapshotRestoreCommand({
                      targetName: inspectedTarget.config.name,
                      snapshotId: s.id,
                      encrypted: inspectedTarget.config.encrypted,
                      remapOld,
                      remapNew,
                      keepLocalNetwork: true,
                    });
                    return (
                      <tr key={s.id} style={{ borderBottom: "1px solid var(--border)" }}>
                        <td className="ax-mono" style={tdStyle}>
                          {s.id}
                        </td>
                        <td style={tdStyle}>{formatBackupDateTime(s.created_at)}</td>
                        <td className="ax-mono" style={tdStyle}>
                          {s.hostname || "—"}
                        </td>
                        <td style={tdStyle}>{s.file_count}</td>
                        <td className="ax-mono" style={tdStyle}>
                          {formatBackupBytes(s.total_bytes)}
                        </td>
                        <td style={tdStyle}>
                          <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
                            <button
                              type="button"
                              className="ax-btn ax-btn-primary ax-btn-sm"
                              disabled={previewingSnapRestore || cutoverPhase === "restarting"}
                              onClick={() => void handlePreviewSnapshotRestore(s.id)}
                            >
                              {previewingSnapRestore && restoreSnapId === s.id ? (
                                <Loader2 size={12} className="spin" />
                              ) : (
                                <RotateCcw size={12} />
                              )}
                              <span>一键恢复</span>
                            </button>
                            <button
                              type="button"
                              className="ax-btn ax-btn-sm"
                              onClick={() => void copyText(`snap-${s.id}`, cmd)}
                            >
                              {copiedKey === `snap-${s.id}` ? <Check size={12} /> : <Copy size={12} />}
                              <span>{copiedKey === `snap-${s.id}` ? "已复制" : "复制命令"}</span>
                            </button>
                          </div>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}

          {/* Inline Cloud Snapshot One-Click Restore confirmation card */}
          {snapRestorePreview && restoreSnapId && (
            <div
              style={{
                marginTop: 12,
                padding: 12,
                borderRadius: 9,
                border: "1px solid var(--accent)",
                background: "var(--rail-bg)",
                display: "flex",
                flexDirection: "column",
                gap: 8,
                fontSize: 12.5,
              }}
            >
              <div>
                <strong>
                  ✓ 快照 <code className="ax-mono">{restoreSnapId}</code> 校验通过
                </strong>
                ：源主机 <code className="ax-mono">{snapRestorePreview.source_hostname || "未知"}</code>，共{" "}
                <strong>{snapRestorePreview.files_restored}</strong> 个文件（
                {formatBackupBytes(snapRestorePreview.bytes_restored)}）
              </div>
              <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
                <span style={{ fontSize: 12, color: "var(--text-secondary)" }}>路径重映射（可选）：</span>
                <input
                  className="ax-input ax-mono"
                  style={{ flex: 1, minWidth: 140 }}
                  placeholder="旧前缀（如 /home/old）"
                  value={snapRemaps[0]?.old_prefix || ""}
                  onChange={(e) =>
                    setSnapRemaps((prev) => [
                      { old_prefix: e.target.value, new_prefix: prev[0]?.new_prefix || "" },
                      ...prev.slice(1),
                    ])
                  }
                />
                <span style={{ color: "var(--muted)" }}>→</span>
                <input
                  className="ax-input ax-mono"
                  style={{ flex: 1, minWidth: 140 }}
                  placeholder="新前缀（如 /home/new）"
                  value={snapRemaps[0]?.new_prefix || ""}
                  onChange={(e) =>
                    setSnapRemaps((prev) => [
                      { old_prefix: prev[0]?.old_prefix || "", new_prefix: e.target.value },
                      ...prev.slice(1),
                    ])
                  }
                />
              </div>
              <div style={{ display: "flex", gap: 14, flexWrap: "wrap" }}>
                <label style={checkboxLabelStyle}>
                  <input
                    type="checkbox"
                    checked={snapKeepNet}
                    onChange={(e) => setSnapKeepNet(e.target.checked)}
                  />
                  <span>保留本机网络配置</span>
                </label>
                <label style={checkboxLabelStyle}>
                  <input
                    type="checkbox"
                    checked={snapClearWT}
                    onChange={(e) => setSnapClearWT(e.target.checked)}
                  />
                  <span>清理失效 worktree 路径</span>
                </label>
              </div>
              <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
                <button
                  type="button"
                  className="ax-btn ax-btn-danger ax-btn-sm"
                  disabled={applyingSnapRestore || Boolean(activeJob) || cutoverPhase === "restarting"}
                  onClick={() => void handleApplySnapshotRestore()}
                >
                  {applyingSnapRestore ? <Loader2 size={12} className="spin" /> : <RotateCcw size={12} />}
                  <span>{applyingSnapRestore ? "正在下载并准备切换..." : "确认恢复此快照并自动重启"}</span>
                </button>
                <button
                  type="button"
                  className="ax-btn ax-btn-sm"
                  onClick={() => {
                    setSnapRestorePreview(null);
                    setRestoreSnapId("");
                  }}
                >
                  取消
                </button>
                <span style={{ fontSize: 11.5, color: "var(--muted)" }}>
                  原目录自动备份至 .pre-restore-*，重启探活失败自动回滚。
                </span>
              </div>
            </div>
          )}

          {/* Prune / GC bar */}
          <div
            style={{
              marginTop: 14,
              paddingTop: 12,
              borderTop: "1px solid var(--border)",
              display: "flex",
              alignItems: "center",
              justifyContent: "space-between",
              gap: 10,
              flexWrap: "wrap",
            }}
          >
            <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap", fontSize: 12.5 }}>
              <Wrench size={14} />
              <span>保留策略：最近</span>
              <input
                type="number"
                min={1}
                max={365}
                className="ax-input ax-mono"
                style={{ width: 62 }}
                value={pruneKeepLast}
                onChange={(e) => setPruneKeepLast(Math.max(1, Number(e.target.value) || 1))}
              />
              <span>次 · 每日</span>
              <input
                type="number"
                min={0}
                max={365}
                className="ax-input ax-mono"
                style={{ width: 62 }}
                value={pruneKeepDaily}
                onChange={(e) => setPruneKeepDaily(Math.max(0, Number(e.target.value) || 0))}
              />
              <span>天 · 每周</span>
              <input
                type="number"
                min={0}
                max={52}
                className="ax-input ax-mono"
                style={{ width: 62 }}
                value={pruneKeepWeekly}
                onChange={(e) => setPruneKeepWeekly(Math.max(0, Number(e.target.value) || 0))}
              />
              <span>周</span>
            </div>
            <div style={{ display: "flex", gap: 8 }}>
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                disabled={pruning}
                onClick={() => void handlePrune(true)}
              >
                预览清理 (Dry-Run)
              </button>
              <button
                type="button"
                className="ax-btn ax-btn-danger ax-btn-sm"
                disabled={pruning || Boolean(activeJob)}
                onClick={() => void handlePrune(false)}
              >
                {pruning ? <Loader2 size={12} className="spin" /> : <Trash2 size={12} />}
                <span>执行清理并回收孤立块</span>
              </button>
            </div>
          </div>

          {pruneReport && (
            <div
              style={{
                marginTop: 10,
                padding: "8px 12px",
                borderRadius: 8,
                border: "1px solid var(--border)",
                background: "var(--rail-bg)",
                fontSize: 12.5,
              }}
            >
              {pruneReport.dry_run ? "[预览] 将清理 " : "已清理 "}
              <strong>{pruneReport.deleted_snapshots?.length || 0}</strong> 个过期快照（保留{" "}
              {pruneReport.kept_snapshots?.length || 0} 个），回收{" "}
              <strong>{pruneReport.deleted_chunks}</strong> 个孤立数据块（
              <strong>{formatBackupBytes(pruneReport.reclaimed_bytes)}</strong>）。
            </div>
          )}
        </section>
      )}

      {/* 4. Scheduled Automatic Incremental Backup Policy */}
      {scheduleDraft && (
        <section className="ax-card">
          <div
            style={{
              display: "flex",
              alignItems: "center",
              justifyContent: "space-between",
              gap: 10,
              flexWrap: "wrap",
            }}
          >
            <div className="ax-card-title">
              <Clock size={16} />
              <span>定时自动增量备份策略</span>
            </div>
            {overview?.next_run_at && (
              <span className="ax-badge">
                下次执行：{formatBackupDateTime(overview.next_run_at)}
              </span>
            )}
          </div>

          <form
            onSubmit={(e) => void handleSaveSchedule(e)}
            style={{ marginTop: 14, display: "flex", flexDirection: "column", gap: 12 }}
          >
            <label style={checkboxLabelStyle}>
              <input
                type="checkbox"
                checked={scheduleDraft.enabled}
                onChange={(e) => setScheduleDraft({ ...scheduleDraft, enabled: e.target.checked })}
              />
              <span style={{ fontWeight: 600 }}>开启后台自动增量备份（由 axond 定时自动推送）</span>
            </label>

            <div className="ax-grid-3">
              <div>
                <label style={fieldLabelStyle}>备份频率</label>
                <select
                  className="ax-input"
                  value={scheduleDraft.cadence}
                  onChange={(e) => setScheduleDraft({ ...scheduleDraft, cadence: e.target.value })}
                >
                  {Object.entries(CADENCE_LABELS).map(([k, label]) => (
                    <option key={k} value={k}>
                      {label}
                    </option>
                  ))}
                </select>
              </div>
              <div>
                <label style={fieldLabelStyle}>触发时间（时 : 分）</label>
                <div style={{ display: "flex", gap: 6 }}>
                  <input
                    type="number"
                    min={0}
                    max={23}
                    className="ax-input ax-mono"
                    value={scheduleDraft.hour}
                    onChange={(e) =>
                      setScheduleDraft({ ...scheduleDraft, hour: Math.min(23, Math.max(0, Number(e.target.value) || 0)) })
                    }
                  />
                  <span style={{ alignSelf: "center" }}>:</span>
                  <input
                    type="number"
                    min={0}
                    max={59}
                    className="ax-input ax-mono"
                    value={scheduleDraft.minute}
                    onChange={(e) =>
                      setScheduleDraft({ ...scheduleDraft, minute: Math.min(59, Math.max(0, Number(e.target.value) || 0)) })
                    }
                  />
                </div>
              </div>
              {scheduleDraft.cadence === "weekly" ? (
                <div>
                  <label style={fieldLabelStyle}>星期</label>
                  <select
                    className="ax-input"
                    value={scheduleDraft.weekday}
                    onChange={(e) => setScheduleDraft({ ...scheduleDraft, weekday: Number(e.target.value) || 0 })}
                  >
                    {WEEKDAY_LABELS.map((label, idx) => (
                      <option key={label} value={idx}>
                        {label}
                      </option>
                    ))}
                  </select>
                </div>
              ) : (
                <div style={{ display: "flex", flexDirection: "column", justifyContent: "flex-end", paddingBottom: 6 }}>
                  <label style={checkboxLabelStyle}>
                    <input
                      type="checkbox"
                      checked={scheduleDraft.auto_prune}
                      onChange={(e) => setScheduleDraft({ ...scheduleDraft, auto_prune: e.target.checked })}
                    />
                    <span>推送后自动清理旧快照与孤立块</span>
                  </label>
                </div>
              )}
            </div>

            {targets.length > 0 && (
              <div>
                <label style={fieldLabelStyle}>自动推送目标（全部不勾选 = 推送所有已配置目标）</label>
                <div style={{ display: "flex", gap: 12, flexWrap: "wrap", marginTop: 4 }}>
                  {targets.map((t) => {
                    const name = t.config.name;
                    const checked = (scheduleDraft.targets ?? []).includes(name);
                    return (
                      <label key={name} style={checkboxLabelStyle}>
                        <input
                          type="checkbox"
                          checked={checked}
                          onChange={(e) => {
                            const cur = new Set(scheduleDraft.targets ?? []);
                            if (e.target.checked) cur.add(name);
                            else cur.delete(name);
                            setScheduleDraft({ ...scheduleDraft, targets: Array.from(cur) });
                          }}
                        />
                        <span className="ax-mono">{name}</span>
                      </label>
                    );
                  })}
                </div>
              </div>
            )}

            {scheduleDraft.auto_prune && (
              <div className="ax-grid-3">
                <div>
                  <label style={fieldLabelStyle}>保留最近 N 次</label>
                  <input
                    type="number"
                    min={1}
                    max={365}
                    className="ax-input ax-mono"
                    value={scheduleDraft.keep_last}
                    onChange={(e) => setScheduleDraft({ ...scheduleDraft, keep_last: Math.max(1, Number(e.target.value) || 1) })}
                  />
                </div>
                <div>
                  <label style={fieldLabelStyle}>保留每日快照天数</label>
                  <input
                    type="number"
                    min={0}
                    max={365}
                    className="ax-input ax-mono"
                    value={scheduleDraft.keep_daily}
                    onChange={(e) => setScheduleDraft({ ...scheduleDraft, keep_daily: Math.max(0, Number(e.target.value) || 0) })}
                  />
                </div>
                <div>
                  <label style={fieldLabelStyle}>保留每周快照周数</label>
                  <input
                    type="number"
                    min={0}
                    max={52}
                    className="ax-input ax-mono"
                    value={scheduleDraft.keep_weekly}
                    onChange={(e) => setScheduleDraft({ ...scheduleDraft, keep_weekly: Math.max(0, Number(e.target.value) || 0) })}
                  />
                </div>
              </div>
            )}

            <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", flexWrap: "wrap", gap: 8 }}>
              <span style={{ fontSize: 12, color: "var(--muted)" }}>
                提示：加密目标做无人值守定时备份时，请配置环境变量（<code className="ax-mono">passphrase_env</code>）或 <code className="ax-mono">0600</code> 密码文件（<code className="ax-mono">passphrase_file</code>）。
              </span>
              <button type="submit" className="ax-btn ax-btn-primary ax-btn-sm" disabled={savingSchedule}>
                {savingSchedule ? <Loader2 size={13} className="spin" /> : <Check size={13} />}
                <span>保存定时策略</span>
              </button>
            </div>
          </form>
        </section>
      )}

      {/* 5. Recent Run History */}
      <section className="ax-card">
        <div className="ax-card-title">
          <History size={16} />
          <span>近期备份与导出记录</span>
        </div>
        {runs.length === 0 ? (
          <div style={{ marginTop: 12, fontSize: 13, color: "var(--muted)" }}>暂无执行记录。</div>
        ) : (
          <div style={{ overflowX: "auto", marginTop: 12 }}>
            <table style={{ width: "100%", borderCollapse: "collapse", fontSize: 12.5 }}>
              <thead>
                <tr style={{ textAlign: "left", color: "var(--muted)", borderBottom: "1px solid var(--border)" }}>
                  <th style={thStyle}>时间</th>
                  <th style={thStyle}>目标</th>
                  <th style={thStyle}>操作</th>
                  <th style={thStyle}>状态</th>
                  <th style={thStyle}>增量 / 流量</th>
                  <th style={thStyle}>耗时</th>
                </tr>
              </thead>
              <tbody>
                {runs.slice(0, 15).map((r) => (
                  <tr key={r.id} style={{ borderBottom: "1px solid var(--border)" }}>
                    <td style={tdStyle}>{formatBackupDateTime(r.finished_at)}</td>
                    <td className="ax-mono" style={tdStyle}>
                      {r.target}
                    </td>
                    <td style={tdStyle}>
                      {r.op} ({r.trigger === "scheduled" ? "定时" : "手动"})
                    </td>
                    <td style={tdStyle}>
                      <span
                        className="ax-badge"
                        style={
                          r.status === "success"
                            ? { color: "var(--ax-corp-fg)", background: "var(--ax-corp-bg)", borderColor: "var(--ax-corp-bd)" }
                            : { color: "var(--red)", background: "var(--red-soft)" }
                        }
                      >
                        {r.status === "success" ? "成功" : "失败"}
                      </span>
                    </td>
                    <td style={tdStyle}>
                      {r.status === "failed" ? (
                        <span style={{ color: "var(--red)" }}>{r.error}</span>
                      ) : r.op === "prune" ? (
                        `回收 ${r.deleted_chunks || 0} 块 (${formatBackupBytes(r.reclaimed_bytes || 0)})`
                      ) : r.op === "export" ? (
                        `${r.file_count || 0} 文件 · ${formatBackupBytes(r.bytes_uploaded || 0)}`
                      ) : (
                        `上传 ${r.chunks_uploaded || 0} 块 / 复用 ${r.chunks_reused || 0} 块 (${formatBackupBytes(r.bytes_uploaded || 0)})`
                      )}
                    </td>
                    <td className="ax-mono" style={tdStyle}>
                      {r.duration_seconds.toFixed(1)}s
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </div>
  );
}

const metricTileStyle = {
  padding: "11px 13px",
  borderRadius: 10,
  border: "1px solid var(--border)",
  background: "var(--rail-bg)",
};

const metricLabelStyle = {
  fontSize: 11.5,
  color: "var(--muted)",
};

const metricValStyle = {
  fontSize: 16,
  fontWeight: 700,
  marginTop: 4,
  color: "var(--text-strong)",
};

const metricSubStyle = {
  fontSize: 11.5,
  color: "var(--muted)",
  marginTop: 2,
};

const fieldLabelStyle = {
  display: "block",
  fontSize: 12,
  fontWeight: 600,
  color: "var(--text-secondary)",
  marginBottom: 4,
};

const checkboxLabelStyle = {
  display: "inline-flex",
  alignItems: "center",
  gap: 6,
  cursor: "pointer",
  fontSize: 13,
};

const codeBoxStyle = {
  display: "flex",
  alignItems: "center",
  justifyContent: "space-between",
  gap: 10,
  padding: "8px 10px",
  borderRadius: 8,
  border: "1px solid var(--border)",
  background: "var(--rail-bg)",
};

const thStyle = { padding: "6px 8px", fontWeight: 600 };
const tdStyle = { padding: "8px 8px", verticalAlign: "middle" as const };
