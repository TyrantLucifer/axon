import React, {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useLocation } from "wouter";
import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  BookMarked,
  Brain,
  Check,
  ChevronDown,
  Code2,
  Copy,
  Cpu,
  Download,
  FileCode2,
  FileText,
  Film,
  GitBranch,
  GitFork,
  Globe,
  ListPlus,
  ListTree,
  Loader2,
  Menu,
  MoreHorizontal,
  Music,
  PanelLeftClose,
  PanelLeftOpen,
  Paperclip,
  Pencil,
  Plus,
  Printer,
  RefreshCw,
  RotateCcw,
  Send,
  SlidersHorizontal,
  Sparkles,
  Square,
  TerminalSquare,
  Upload,
  X,
  Zap,
} from "lucide-react";
import { api, apiFetch } from "../../api/client";
import { AskQuestionCard } from "../../components/AskQuestionCard";
import { AxonLogo } from "../../components/AxonLogo";
import {
  ConversationTurnRail,
  MobileTurnCapsuleSheet,
  type TurnNavItem,
} from "../../components/ConversationTurnRail";
import { DecisionCardView } from "../../components/DecisionCardView";
import { ElapsedTimer } from "../../components/ElapsedTimer";
import { ExportSessionMenu } from "../../components/ExportSessionMenu";
import { FilePreviewDrawer } from "../../components/FilePreviewDrawer";
import { MarkdownBody } from "../../components/MarkdownBody";
import { MediaBlock, buildSessionMediaUrl } from "../../components/MediaBlock";
import { NotebookDrawer } from "../../components/NotebookDrawer";
import { ProjectDrawer } from "../../components/ProjectDrawer";
import { ProjectModal } from "../../components/ProjectModal";
import { SelectMenu } from "../../components/SelectMenu";
import { SessionUsagePill } from "../../components/SessionUsagePill";
import { SubagentInspectorDrawer } from "../../components/SubagentInspectorDrawer";
import { SubagentStepCard } from "../../components/SubagentStepCard";
import { SuperMissionBoard } from "../../components/SuperMissionBoard";
import { WorldBoard } from "../../components/WorldBoard";
import { TerminalPanel } from "../../components/TerminalPanel";
import { normalizeThemeId } from "../../components/ThemeMenu";
import { ToolCallGroup } from "../../components/ToolCallGroup";
import { BottomSheet } from "../../design/BottomSheet";
import { ComplianceBadge } from "../../design/ComplianceBadge";
import { DeviceBadge } from "../../design/DeviceBadge";
import { ZoneGuardBanner } from "../../design/ZoneGuardBanner";
import {
  useUIStore,
  type SettingsSection,
} from "../../stores/uiStore";
import type {
  AgentPreset,
  SlashCommandCatalogEntry,
  SlashCommandResult,
  CanonicalEvent,
  ChatAttachment,
  DecisionCard,
  DelegationTask,
  DeliverableItem,
  DiffSnapshot,
  FileRefTarget,
  ForkSessionRequest,
  InboxItem,
  NodeInfo,
  Project,
  RoutingEvalResult,
  RoutingPolicy,
  Session,
  SessionEventsResponse,
  SessionPatch,
  SessionRuntimeState,
  SubagentRun,
  SuperMission,
  SuperMissionTimeline,
  SuperOverview,
  TurnIndexItem,
  WorkerInfo,
  WorkspaceMount,
} from "../../types";
import { copyText } from "../../utils/clipboard";
import {
  buildSessionMarkdown,
  downloadSessionMarkdown,
  exportSessionPDF,
  type TimelineBlock,
} from "../../utils/exportSession";
import {
  appendTurnIndexFromEvents,
  buildTimeline,
  buildTimelineIncremental,
  type TimelineBuildState,
} from "../../utils/timeline";
import {
  ComplianceEngineSheet,
  WORKER_DISPLAY_META,
  resolveEngineTrustTier,
} from "./ComplianceEngineSheet";
import { SessionSidebar } from "./SessionSidebar";

const INITIAL_TAIL_EVENTS = 80;
const PAGE_SIZE_EVENTS = 100;
const INITIAL_SESSION_LIST_LIMIT = 250;
const LIVE_SESSION_REFRESH_THROTTLE_MS = 5000;

const WORKER_CN: Record<string, string> = {
  claude: "Claude Code",
  codex: "Codex",
  gemini: "Gemini CLI",
  agy: "Antigravity",
  deepseek: "DeepSeek Harness",
  pi: "Pi",
};

const EMPTY_RUNTIME: SessionRuntimeState = { running: false, queue: [] };

function isSameRuntime(
  prev: SessionRuntimeState,
  next: SessionRuntimeState
): boolean {
  if (
    prev.running !== next.running ||
    prev.phase !== next.phase ||
    prev.active_tool !== next.active_tool ||
    prev.started_at !== next.started_at ||
    prev.last_activity !== next.last_activity ||
    prev.stalled !== next.stalled ||
    prev.silent_sec !== next.silent_sec ||
    prev.stall_diagnosis !== next.stall_diagnosis ||
    prev.queue.length !== next.queue.length
  ) {
    return false;
  }
  for (let i = 0; i < prev.queue.length; i++) {
    if (prev.queue[i].id !== next.queue[i].id) return false;
  }
  return true;
}

const THINKING_META: Record<string, { label: string; desc: string }> = {
  off: { label: "关闭", desc: "不开启思考，响应最快" },
  none: { label: "关闭", desc: "不开启思考，响应最快" },
  minimal: { label: "极低", desc: "轻量思考 · 简单问答" },
  low: { label: "低", desc: "快速推理 · 常规任务" },
  medium: { label: "中", desc: "平衡速度与推理深度" },
  high: { label: "高", desc: "复杂编码与问题排查" },
  xhigh: { label: "极高", desc: "高难架构与深度分析" },
  max: { label: "最强", desc: "最大思考推理预算" },
  ultra: { label: "极限", desc: "最高强度深度推理" },
};

function shortModelLabel(id?: string): string {
  if (!id) return "";
  const parts = id.split("/");
  return parts[parts.length - 1] || id;
}

function formatAttachmentSize(bytes: number): string {
  if (!bytes || bytes <= 0) return "";
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) {
    return `${(bytes / 1024).toFixed(bytes < 10 * 1024 ? 1 : 0)} KB`;
  }
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

const AgentMessageRow = React.memo(function AgentMessageRow({
  block,
  sessionId,
  workerLabel,
  isCopied,
  isHighlighted,
  isStreamingLast,
  forkingSession,
  onRegisterRef,
  onCopy,
  onFork,
  onOpenFile,
  onRunCommand,
}: {
  block: Extract<TimelineBlock, { kind: "agent" }>;
  sessionId: string;
  workerLabel: string;
  isCopied: boolean;
  isHighlighted: boolean;
  isStreamingLast: boolean;
  forkingSession: boolean;
  onRegisterRef: (key: string, el: HTMLDivElement | null) => void;
  onCopy: (key: string, text: string) => void;
  onFork: (sessionId: string, upToSeq: number) => void;
  onOpenFile: (ref: FileRefTarget) => void;
  onRunCommand: (cmd: string) => void;
}) {
  const forkSeq = block.seqs[block.seqs.length - 1] ?? block.seq;
  return (
    <div
      ref={(el) => onRegisterRef(block.key, el)}
      className={`bubble-row agent ${isStreamingLast ? "is-streaming" : ""}`}
    >
      <div
        className={`agent-card ${isHighlighted ? "turn-jump-flash" : ""}`}
      >
        <div className="agent-header">
          <div className="agent-header-left">
            <span className={`worker-chip w-${block.worker}`}>
              {workerLabel}
            </span>
          </div>
          <div className="msg-action-bar">
            <button
              type="button"
              className={`msg-action-btn ${isCopied ? "is-copied" : ""}`}
              onClick={() => onCopy(block.key, block.markdown)}
              title="复制回复 Markdown"
            >
              {isCopied ? <Check size={12} /> : <Copy size={12} />}
              <span>{isCopied ? "已复制" : "复制"}</span>
            </button>
            {!isStreamingLast && (
              <button
                type="button"
                className="msg-action-btn"
                disabled={forkingSession}
                onClick={() => onFork(sessionId, forkSeq)}
                title="从这条回复处分叉出新对话"
              >
                <GitFork size={12} />
                <span>分叉</span>
              </button>
            )}
          </div>
        </div>

        <MarkdownBody
          content={block.markdown}
          sessionId={sessionId}
          onOpenFile={onOpenFile}
          onRunCommand={onRunCommand}
        />

        {!isStreamingLast && (
          <div className="msg-action-bar agent-footer-actions">
            <button
              type="button"
              className={`msg-action-btn ${isCopied ? "is-copied" : ""}`}
              onClick={() => onCopy(block.key, block.markdown)}
              title="复制回复 Markdown"
            >
              {isCopied ? <Check size={12} /> : <Copy size={12} />}
              <span>{isCopied ? "已复制" : "复制"}</span>
            </button>
            <button
              type="button"
              className="msg-action-btn"
              disabled={forkingSession}
              onClick={() => onFork(sessionId, forkSeq)}
              title="从这条回复处分叉出新对话"
            >
              <GitFork size={12} />
              <span>从此处分叉</span>
            </button>
          </div>
        )}
      </div>
    </div>
  );
});

export function WorkspaceView({
  onOpenSettings,
}: {
  onOpenSettings: (sec?: SettingsSection) => void;
}) {
  const [, setLocation] = useLocation();

  // Shared UI store
  const selectedSessionId = useUIStore((s) => s.selectedSessionId);
  const setSelectedSessionId = useUIStore((s) => s.setSelectedSessionId);
  const selectedProjectId = useUIStore((s) => s.selectedProjectId);
  const setSelectedProjectId = useUIStore((s) => s.setSelectedProjectId);
  const rightDrawer = useUIStore((s) => s.rightDrawer);
  const setRightDrawer = useUIStore((s) => s.setRightDrawer);
  const previewFilePath = useUIStore((s) => s.previewFilePath);
  const openFilePreview = useUIStore((s) => s.openFilePreview);
  const closeFilePreview = useUIStore((s) => s.closeFilePreview);
  const openSubagentDrawer = useUIStore((s) => s.openSubagentDrawer);
  const closeSubagentDrawer = useUIStore((s) => s.closeSubagentDrawer);
  const mobileSheet = useUIStore((s) => s.mobileSheet);
  const setMobileSheet = useUIStore((s) => s.setMobileSheet);
  const sidebarCollapsed = useUIStore((s) => s.sidebarCollapsed);
  const toggleSidebarCollapsed = useUIStore((s) => s.toggleSidebarCollapsed);
  const theme = useUIStore((s) => s.theme);
  const setMemoryTab = useUIStore((s) => s.setMemoryTab);
  const setCommandPaletteOpen = useUIStore((s) => s.setCommandPaletteOpen);

  // Core data state
  const [sessions, setSessions] = useState<Session[]>([]);
  const [totalSessionsCount, setTotalSessionsCount] = useState(0);
  const [hasMoreSessions, setHasMoreSessions] = useState(false);
  const [loadAllSessions, setLoadAllSessions] = useState(false);
  const [loadingAllSessions, setLoadingAllSessions] = useState(false);
  const loadAllSessionsRef = useRef(false);
  const lastLiveSessionRefreshRef = useRef(0);
  const [projects, setProjects] = useState<Project[]>([]);
  const [workers, setWorkers] = useState<WorkerInfo[]>([]);
  const [agentPresets, setAgentPresets] = useState<AgentPreset[]>([]);
  const [mentionIdx, setMentionIdx] = useState(0);
  const [mentionDismissed, setMentionDismissed] = useState(false);
  const [slashCommands, setSlashCommands] = useState<SlashCommandCatalogEntry[]>([]);
  const [slashIdx, setSlashIdx] = useState(0);
  const [slashDismissed, setSlashDismissed] = useState(false);
  const [commandNotice, setCommandNotice] = useState<{
    command?: string;
    text: string;
  } | null>(null);
  const [nodes, setNodes] = useState<NodeInfo[]>([]);
  const [routingPolicy, setRoutingPolicy] = useState<RoutingPolicy | null>(null);
  const [superOverview, setSuperOverview] = useState<SuperOverview | null>(null);
  const [superMissions, setSuperMissions] = useState<SuperMissionTimeline | null>(
    null
  );
  const [superMissionsLoading, setSuperMissionsLoading] = useState(false);
  const [superViewMode, setSuperViewMode] = useState<
    "missions" | "raw" | "world"
  >("missions");
  const [worldRefreshTick, setWorldRefreshTick] = useState(0);
  const [handingOver, setHandingOver] = useState(false);
  const [inspectedSubagent, setInspectedSubagent] = useState<SubagentRun | null>(
    null
  );

  // Active session timeline & runtime state
  const [events, setEvents] = useState<CanonicalEvent[]>([]);
  const [turnIndex, setTurnIndex] = useState<TurnIndexItem[]>([]);
  const [hasMoreBefore, setHasMoreBefore] = useState(false);
  const [hasMoreAfter, setHasMoreAfter] = useState(false);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const [jumpingHistory, setJumpingHistory] = useState(false);
  const [unseenLiveCount, setUnseenLiveCount] = useState(0);
  const [isNearBottom, setIsNearBottom] = useState(true);
  const [mobileTurnsOpen, setMobileTurnsOpen] = useState(false);
  const [runtime, setRuntime] = useState<SessionRuntimeState>(EMPTY_RUNTIME);
  const [usageRefreshTick, setUsageRefreshTick] = useState(0);
  const [pageVisible, setPageVisible] = useState(
    typeof document !== "undefined" ? !document.hidden : true
  );
  const lastSeqRef = useRef<Record<string, number>>({});
  const initialLoadedRef = useRef<Record<string, boolean>>({});
  const pendingInitialSnapRef = useRef<string>("");
  const initialSnappingUntilRef = useRef(0);
  const pendingJumpSeqRef = useRef<number | null>(null);
  const hasMoreBeforeRef = useRef(false);
  const hasMoreAfterRef = useRef(false);
  const oldestSeqRef = useRef(0);
  const loadingOlderRef = useRef(false);
  const isNearBottomRef = useRef(true);
  const scrollRestoreRef = useRef<{
    prevScrollHeight: number;
    prevScrollTop: number;
  } | null>(null);
  const timelineStateRef = useRef<TimelineBuildState | null>(null);
  const scrollSyncRafRef = useRef<number | null>(null);
  const sessionGenRef = useRef(0);
  const windowGenRef = useRef(0);
  const draftsBySessionRef = useRef<Record<string, string>>({});
  const prevSessionIdRef = useRef<string>(selectedSessionId);
  const refreshAbortRef = useRef<AbortController | null>(null);

  // Compliance guard banner state
  const [zoneGuardResult, setZoneGuardResult] =
    useState<RoutingEvalResult | null>(null);
  const [dismissedGuardKey, setDismissedGuardKey] = useState("");

  // Project modal / editing drawer state
  const [showProjectModal, setShowProjectModal] = useState(false);
  const [editingProjectId, setEditingProjectId] = useState<string>("");
  const [creatingSession, setCreatingSession] = useState(false);

  // Inline session rename & toast
  const [renamingTitle, setRenamingTitle] = useState(false);
  const [renameDraft, setRenameDraft] = useState("");
  const [savingRename, setSavingRename] = useState(false);
  const [summarizing, setSummarizing] = useState(false);
  const [forkingSession, setForkingSession] = useState(false);
  const [copiedSessionId, setCopiedSessionId] = useState(false);
  const copiedSessionIdTimerRef = useRef<number | null>(null);
  const [sheetIncludeTools, setSheetIncludeTools] = useState(false);
  const [toast, setToast] = useState("");
  const toastTimerRef = useRef<number | null>(null);

  // Timeline turn copy & user-only message editing
  const [copiedBlockKey, setCopiedBlockKey] = useState("");
  const copiedTimerRef = useRef<number | null>(null);
  const [editingBlockKey, setEditingBlockKey] = useState("");
  const [editingDraft, setEditingDraft] = useState("");
  const [editError, setEditError] = useState("");
  const [savingEdit, setSavingEdit] = useState(false);

  // File preview line target, Diff, Terminal state
  const [fileTargetExtra, setFileTargetExtra] = useState<FileRefTarget | null>(
    null
  );
  const [diff, setDiff] = useState<DiffSnapshot | null>(null);
  const [diffLoading, setDiffLoading] = useState(false);
  const [activeDiffRepoIdx, setActiveDiffRepoIdx] = useState(0);
  const [pendingTermCmd, setPendingTermCmd] = useState<{
    sessionId: string;
    command: string;
  } | null>(null);

  // Composer state
  const [sendMode, setSendMode] = useState<"enter" | "mod_enter">(() => {
    try {
      return localStorage.getItem("axon_send_mode") === "mod_enter"
        ? "mod_enter"
        : "enter";
    } catch {
      return "enter";
    }
  });
  const [prompt, setPrompt] = useState("");
  const promptRef = useRef(prompt);
  promptRef.current = prompt;
  const [pendingAttachments, setPendingAttachments] = useState<
    ChatAttachment[]
  >([]);
  const [uploadingAttachments, setUploadingAttachments] = useState(false);
  const [attachmentError, setAttachmentError] = useState("");
  const [composerDragOver, setComposerDragOver] = useState(false);
  const [sending, setSending] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [retryingStalled, setRetryingStalled] = useState(false);
  const [quotedDecision, setQuotedDecision] = useState<DecisionCard | null>(
    null
  );
  const [focusedMission, setFocusedMission] = useState<SuperMission | null>(
    null
  );

  // Turn navigation rail state
  const [activeTurnKey, setActiveTurnKey] = useState("");
  const [highlightedTurnKey, setHighlightedTurnKey] = useState("");
  const turnNodeRefs = useRef<Record<string, HTMLDivElement | null>>({});

  // DOM refs
  const attachInputRef = useRef<HTMLInputElement | null>(null);
  const composerRef = useRef<HTMLTextAreaElement | null>(null);
  const messagesScrollRef = useRef<HTMLDivElement | null>(null);
  const messagesInnerRef = useRef<HTMLDivElement | null>(null);
  const bottomRef = useRef<HTMLDivElement | null>(null);

  const flashToast = useCallback((msg: string) => {
    setToast(msg);
    if (toastTimerRef.current !== null) {
      window.clearTimeout(toastTimerRef.current);
    }
    toastTimerRef.current = window.setTimeout(() => {
      setToast("");
      toastTimerRef.current = null;
    }, 2600);
  }, []);

  // --- Data fetchers ---
  const refreshSessions = useCallback(async (opts?: { throwOnError?: boolean; loadAll?: boolean }) => {
    try {
      const fetchAll = Boolean(opts?.loadAll ?? loadAllSessionsRef.current);
      const current = useUIStore.getState().selectedSessionId;
      const params = new URLSearchParams({ compact: "1" });
      if (!fetchAll) {
        params.set("limit", String(INITIAL_SESSION_LIST_LIMIT));
        if (current) {
          params.set("include_id", current);
        }
      }
      const data = await apiFetch<{
        sessions?: Session[];
        total_count?: number;
        has_more?: boolean;
      }>(`/api/v1/sessions?${params.toString()}`);
      const list = data.sessions ?? [];
      React.startTransition(() => {
        setSessions(list);
        setTotalSessionsCount(typeof data.total_count === "number" ? data.total_count : list.length);
        setHasMoreSessions(Boolean(data.has_more));
      });
      if (list.length === 0) {
        if (current) setSelectedSessionId("");
      } else if (!current || !list.some((s) => s.id === current)) {
        const preferred =
          list.find((s) => !s.is_super && !s.parent_session_id && s.status !== "archived") ||
          list.find((s) => !s.is_super && s.status !== "archived") ||
          list.find((s) => !s.is_super) ||
          list[0];
        setSelectedSessionId(preferred.id);
      }
    } catch (err) {
      if (opts?.throwOnError) throw err;
      // ignore transient error
    }
  }, [setSelectedSessionId]);

  const handleLoadAllSessions = useCallback(async () => {
    if (loadAllSessionsRef.current || loadingAllSessions) return;
    loadAllSessionsRef.current = true;
    setLoadAllSessions(true);
    setLoadingAllSessions(true);
    try {
      await refreshSessions({ loadAll: true });
    } finally {
      setLoadingAllSessions(false);
    }
  }, [loadingAllSessions, refreshSessions]);

  const refreshProjects = useCallback(async () => {
    try {
      const data = await apiFetch<{ projects?: Project[] }>("/api/v1/projects");
      setProjects(data.projects ?? []);
    } catch {
      // ignore transient error
    }
  }, []);

  const refreshWorkers = useCallback(async () => {
    try {
      const data = await apiFetch<{ workers?: WorkerInfo[] }>("/api/v1/workers");
      setWorkers(data.workers ?? []);
    } catch {
      // ignore transient error
    }
  }, []);

  const refreshAgentPresets = useCallback(async () => {
    try {
      const data = await apiFetch<{ agents?: AgentPreset[] }>("/api/v1/agents");
      setAgentPresets(data.agents ?? []);
    } catch {
      // ignore transient error
    }
  }, []);

  const refreshSlashCommands = useCallback(async () => {
    try {
      const data = await apiFetch<{ commands?: SlashCommandCatalogEntry[] }>("/api/v1/commands");
      setSlashCommands(data.commands ?? []);
    } catch {
      // ignore transient error
    }
  }, []);

  const refreshNodes = useCallback(async () => {
    try {
      const data = await apiFetch<{ nodes?: NodeInfo[] }>("/api/v1/nodes");
      setNodes(data.nodes ?? []);
    } catch {
      // ignore transient error
    }
  }, []);

  const refreshRoutingPolicy = useCallback(async () => {
    try {
      const policy = await api.getRoutingPolicy();
      setRoutingPolicy(policy);
    } catch {
      // ignore transient error
    }
  }, []);

  const refreshSuperOverview = useCallback(async () => {
    try {
      const ov = await apiFetch<SuperOverview>("/api/v1/super/overview");
      setSuperOverview(ov);
    } catch {
      // ignore transient error
    }
  }, []);

  const refreshSuperMissions = useCallback(async (sid?: string) => {
    setSuperMissionsLoading(true);
    try {
      const qs = sid ? `?session_id=${encodeURIComponent(sid)}` : "";
      const tl = await apiFetch<SuperMissionTimeline>(
        `/api/v1/super/missions${qs}`
      );
      setSuperMissions(tl);
    } catch {
      // ignore transient error
    } finally {
      setSuperMissionsLoading(false);
    }
  }, []);

  const refreshDiff = useCallback(async (sid: string) => {
    if (!sid) return;
    setDiffLoading(true);
    try {
      const snap = await apiFetch<DiffSnapshot>(
        `/api/v1/sessions/${encodeURIComponent(sid)}/diff`
      );
      setDiff(snap);
    } catch {
      setDiff(null);
    } finally {
      setDiffLoading(false);
    }
  }, []);

  // Initial bootstrap + gentle background refresh
  useEffect(() => {
    void Promise.all([
      refreshSessions(),
      refreshProjects(),
      refreshWorkers(),
      refreshAgentPresets(),
      refreshSlashCommands(),
      refreshNodes(),
      refreshRoutingPolicy(),
      refreshSuperOverview(),
    ]);
  }, [
    refreshSessions,
    refreshProjects,
    refreshWorkers,
    refreshAgentPresets,
    refreshSlashCommands,
    refreshNodes,
    refreshRoutingPolicy,
    refreshSuperOverview,
  ]);

  useEffect(() => {
    try {
      localStorage.setItem("axon_send_mode", sendMode);
    } catch {
      // ignore storage errors
    }
  }, [sendMode]);

  useEffect(() => {
    const onVis = () => setPageVisible(!document.hidden);
    document.addEventListener("visibilitychange", onVis);
    return () => document.removeEventListener("visibilitychange", onVis);
  }, []);

  useEffect(() => {
    if (!pageVisible) return;
    const id = window.setInterval(() => {
      void refreshSessions();
      void refreshNodes();
    }, 30_000);
    return () => window.clearInterval(id);
  }, [pageVisible, refreshSessions, refreshNodes]);

  // Derived active session, project, node label, engine tier
  const activeSession = useMemo(() => {
    if (!selectedSessionId) return null;
    const found = sessions.find((s) => s.id === selectedSessionId);
    if (found) return found;
    if (superOverview?.session?.id === selectedSessionId) {
      return superOverview.session;
    }
    return null;
  }, [sessions, selectedSessionId, superOverview]);

  const activeProject = useMemo(() => {
    if (!activeSession?.project_id) return null;
    return projects.find((p) => p.id === activeSession.project_id) || null;
  }, [projects, activeSession?.project_id]);

  const drawerProject = useMemo(() => {
    const targetId = editingProjectId || activeSession?.project_id || "";
    if (!targetId) return null;
    return projects.find((p) => p.id === targetId) || null;
  }, [projects, editingProjectId, activeSession?.project_id]);

  const activeNodeLabel = useMemo(() => {
    const nid = activeSession?.node_id;
    if (!nid || nid === "local" || nid === "cloud") return undefined;
    const nd = nodes.find((n) => n.id === nid);
    return nd?.name || nd?.hostname || nid;
  }, [activeSession?.node_id, nodes]);

  const activeAdapter = activeSession?.active_worker?.adapter_name || "pi";
  const activeEngineTier = useMemo(
    () => resolveEngineTrustTier(routingPolicy, activeAdapter),
    [routingPolicy, activeAdapter]
  );

  const isSuperSession = Boolean(
    activeSession?.is_super ||
      (selectedSessionId && superOverview?.session?.id === selectedSessionId)
  );

  const turnRunning = runtime.running;

  // Reset per-session transient states cleanly when switching sessions
  useEffect(() => {
    const prevSid = prevSessionIdRef.current;
    if (prevSid && prevSid !== selectedSessionId) {
      draftsBySessionRef.current[prevSid] = promptRef.current;
    }
    prevSessionIdRef.current = selectedSessionId;
    sessionGenRef.current += 1;
    windowGenRef.current += 1;
    refreshAbortRef.current?.abort();
    refreshAbortRef.current = null;

    lastSeqRef.current = {};
    initialLoadedRef.current = {};
    pendingInitialSnapRef.current = selectedSessionId || "";
    initialSnappingUntilRef.current = 0;
    pendingJumpSeqRef.current = null;
    scrollRestoreRef.current = null;
    timelineStateRef.current = null;
    turnNodeRefs.current = {};
    hasMoreBeforeRef.current = false;
    hasMoreAfterRef.current = false;
    oldestSeqRef.current = 0;
    loadingOlderRef.current = false;
    isNearBottomRef.current = true;
    setEvents([]);
    setTurnIndex([]);
    setHasMoreBefore(false);
    setHasMoreAfter(false);
    setLoadingOlder(false);
    setJumpingHistory(false);
    setUnseenLiveCount(0);
    setIsNearBottom(true);
    setActiveTurnKey("");
    setHighlightedTurnKey("");
    setMobileTurnsOpen(false);
    setRuntime((prev) =>
      isSameRuntime(prev, EMPTY_RUNTIME) ? prev : EMPTY_RUNTIME
    );
    setPrompt(
      selectedSessionId ? draftsBySessionRef.current[selectedSessionId] ?? "" : ""
    );
    setPendingAttachments([]);
    setUploadingAttachments(false);
    setAttachmentError("");
    setComposerDragOver(false);
    setSending(false);
    setQuotedDecision(null);
    setFocusedMission(null);
    setEditingBlockKey("");
    setEditingDraft("");
    setEditError("");
    setSavingEdit(false);
    setRenamingTitle(false);
    setRenameDraft("");
    setDiff(null);
    setActiveDiffRepoIdx(0);
    setPendingTermCmd(null);
    setZoneGuardResult(null);
    setEditingProjectId("");
    setInspectedSubagent(null);
    closeSubagentDrawer();

    return () => {
      refreshAbortRef.current?.abort();
      refreshAbortRef.current = null;
    };
  }, [selectedSessionId, closeSubagentDrawer]);

  useEffect(() => {
    if (rightDrawer !== "terminal") {
      setPendingTermCmd(null);
    }
    if (rightDrawer !== "subagent") {
      setInspectedSubagent(null);
    }
  }, [rightDrawer]);

  // Refresh super missions when viewing a super session
  useEffect(() => {
    if (selectedSessionId && isSuperSession) {
      void refreshSuperMissions(selectedSessionId);
    }
  }, [selectedSessionId, isSuperSession, refreshSuperMissions]);

  // Refresh diff automatically when diff drawer opens or session changes while diff drawer is open
  useEffect(() => {
    if (rightDrawer === "diff" && selectedSessionId) {
      void refreshDiff(selectedSessionId);
    }
  }, [rightDrawer, selectedSessionId, refreshDiff]);

  // Evaluate ZoneGuardBanner for active session
  useEffect(() => {
    if (!activeSession) {
      setZoneGuardResult(null);
      return;
    }
    let cancelled = false;
    api
      .evaluateRouting({
        surface: "web",
        project_id: activeSession.project_id || undefined,
        project_zone: activeProject?.zone || undefined,
        current_zone: activeSession.zone || undefined,
        explicit_engine: activeSession.active_worker?.adapter_name,
        available_engines: workers.map((w) => w.name),
      })
      .then((res) => {
        if (!cancelled) setZoneGuardResult(res);
      })
      .catch(() => {
        if (!cancelled) setZoneGuardResult(null);
      });
    return () => {
      cancelled = true;
    };
  }, [
    activeSession?.id,
    activeSession?.project_id,
    activeSession?.zone,
    activeSession?.active_worker?.adapter_name,
    activeProject?.zone,
    routingPolicy,
    workers,
  ]);

  // Live incremental timeline streaming:
  // - Initial open fetches compacted tail window (?compact=1&tail=...&include_turn_index=1)
  //   so multi-MB sessions open instantaneously at the bottom while still populating the full turn index.
  // - Subsequent polls fetch only new delta events (?after_seq=...&compact=1).
  useEffect(() => {
    if (!selectedSessionId || !pageVisible) return;

    const sessionId = selectedSessionId;
    const gen = sessionGenRef.current;
    let cancelled = false;
    let lastSeq = lastSeqRef.current[sessionId] ?? 0;
    let timer: ReturnType<typeof setTimeout> | null = null;
    let followUpTimer: ReturnType<typeof setTimeout> | null = null;
    let prevRunning: boolean | null = null;
    let activeController: AbortController | null = null;
    let consecutiveFailures = 0;
    const BACKOFF_MS = [1400, 3000, 6000, 10000];

    const poll = async () => {
      if (cancelled) return;
      let runningNow = false;
      let succeeded = false;
      const controller = new AbortController();
      activeController = controller;
      const isInitial = !initialLoadedRef.current[sessionId];
      const pollWindowGen = windowGenRef.current;
      // Sync local cursor from the authoritative ref before starting the request.
      lastSeq = lastSeqRef.current[sessionId] ?? 0;

      try {
        const url = isInitial
          ? `/api/v1/sessions/${encodeURIComponent(
              sessionId
            )}/events?compact=1&tail=${INITIAL_TAIL_EVENTS}&include_turn_index=1`
          : `/api/v1/sessions/${encodeURIComponent(
              sessionId
            )}/events?after_seq=${lastSeq}&compact=1`;
        const res = await fetch(url, {
          credentials: "same-origin",
          signal: controller.signal,
        });
        if (res.ok && !cancelled && sessionGenRef.current === gen) {
          const data = (await res.json()) as SessionEventsResponse;
          if (cancelled || sessionGenRef.current !== gen) return;
          succeeded = true;
          consecutiveFailures = 0;
          const incoming = data.events ?? [];
          let needRefresh = false;

          if (data.runtime) {
            runningNow = Boolean(data.runtime.running);
            const nextRuntime: SessionRuntimeState = {
              running: runningNow,
              phase: data.runtime.phase,
              active_tool: data.runtime.active_tool,
              started_at: data.runtime.started_at,
              last_activity: data.runtime.last_activity,
              queue: data.runtime.queue ?? [],
              stalled: data.runtime.stalled,
              silent_sec: data.runtime.silent_sec,
              stall_diagnosis: data.runtime.stall_diagnosis,
            };
            setRuntime((prev) =>
              isSameRuntime(prev, nextRuntime) ? prev : nextRuntime
            );
            if (prevRunning !== null && prevRunning !== runningNow) {
              needRefresh = true;
              if (prevRunning && !runningNow) {
                if (followUpTimer) clearTimeout(followUpTimer);
                followUpTimer = setTimeout(() => {
                  if (!cancelled) void refreshSessions();
                }, 3800);
              }
            }
            prevRunning = runningNow;
          }

          // If a window-replacing operation (jump / refresh / full PDF load) completed
          // while this poll was in-flight, keep runtime updated but ignore stale events/cursor.
          if (windowGenRef.current !== pollWindowGen) {
            if (needRefresh) {
              void refreshSessions();
              setUsageRefreshTick((n) => n + 1);
            }
          } else if (isInitial) {
            initialLoadedRef.current[sessionId] = true;
            let nextLast = data.latest_seq ?? 0;
            for (const ev of incoming) {
              if (ev.seq > nextLast) nextLast = ev.seq;
            }
            lastSeq = Math.max(lastSeqRef.current[sessionId] ?? 0, nextLast);
            lastSeqRef.current[sessionId] = lastSeq;

            const moreBefore = Boolean(data.has_more_before);
            const moreAfter = Boolean(data.has_more_after);
            const nextOldest =
              data.oldest_seq ?? (incoming.length > 0 ? incoming[0].seq : 0);
            hasMoreBeforeRef.current = moreBefore;
            hasMoreAfterRef.current = moreAfter;
            oldestSeqRef.current = nextOldest;
            setHasMoreBefore(moreBefore);
            setHasMoreAfter(moreAfter);
            setUnseenLiveCount(0);
            if (Array.isArray(data.turn_index)) {
              setTurnIndex(data.turn_index);
            }
            if (incoming.length === 0) {
              pendingInitialSnapRef.current = "";
            }
            setEvents(incoming);
          } else {
            if (typeof data.latest_seq === "number" && data.latest_seq > lastSeq) {
              lastSeq = data.latest_seq;
            }
            if (incoming.length > 0) {
              let needSuperRefresh = false;
              let needWorldRefresh = false;
              for (const ev of incoming) {
                if (ev.seq > lastSeq) lastSeq = ev.seq;
                if (
                  ev.type === "system.notice" ||
                  ev.type === "worker.switched" ||
                  ev.type === "worker.usage" ||
                  (ev.type === "subagent.lifecycle" &&
                    ev.payload?.kind === "managed_session")
                ) {
                  needRefresh = true;
                }
                if (
                  ev.type === "decision.card" ||
                  ev.type === "decision.updated" ||
                  ev.source_surface === "delegation"
                ) {
                  needSuperRefresh = true;
                  needWorldRefresh = true;
                }
                if (ev.type === "world.updated") {
                  needWorldRefresh = true;
                }
              }
              lastSeq = Math.max(lastSeqRef.current[sessionId] ?? 0, lastSeq);
              lastSeqRef.current[sessionId] = lastSeq;
              if (needSuperRefresh) {
                void refreshSuperOverview();
                if (isSuperSession) {
                  void refreshSuperMissions(sessionId);
                }
              }
              if (needWorldRefresh) {
                setWorldRefreshTick((n) => n + 1);
              }
              setTurnIndex((prev) => appendTurnIndexFromEvents(prev, incoming));

              if (hasMoreAfterRef.current) {
                // User is browsing an older historical slice; do not splice live tail onto it.
                setUnseenLiveCount((c) => c + incoming.length);
              } else {
                setEvents((prev) => {
                  const seen = new Set(prev.map((x) => x.seq));
                  const merged = [...prev];
                  for (const ev of incoming) {
                    if (!seen.has(ev.seq)) {
                      merged.push(ev);
                      seen.add(ev.seq);
                    }
                  }
                  if (oldestSeqRef.current === 0 && merged.length > 0) {
                    oldestSeqRef.current = merged[0].seq;
                  }
                  return merged;
                });
              }
            } else {
              lastSeq = Math.max(lastSeqRef.current[sessionId] ?? 0, lastSeq);
              lastSeqRef.current[sessionId] = lastSeq;
            }
          }

          if (needRefresh) {
            const nowMs = Date.now();
            if (nowMs - lastLiveSessionRefreshRef.current >= LIVE_SESSION_REFRESH_THROTTLE_MS) {
              lastLiveSessionRefreshRef.current = nowMs;
              void refreshSessions();
            }
            setUsageRefreshTick((n) => n + 1);
          }
        } else if (!res.ok && !cancelled) {
          consecutiveFailures += 1;
        }
      } catch {
        if (!cancelled) {
          consecutiveFailures += 1;
        }
      } finally {
        if (activeController === controller) {
          activeController = null;
        }
      }

      if (!cancelled) {
        const nextDelay = succeeded
          ? runningNow
            ? 400
            : 1400
          : BACKOFF_MS[
              Math.min(Math.max(0, consecutiveFailures - 1), BACKOFF_MS.length - 1)
            ];
        timer = setTimeout(() => void poll(), nextDelay);
      }
    };

    void poll();
    return () => {
      cancelled = true;
      if (activeController) activeController.abort();
      if (timer) clearTimeout(timer);
      if (followUpTimer) clearTimeout(followUpTimer);
    };
  }, [
    selectedSessionId,
    pageVisible,
    isSuperSession,
    refreshSessions,
    refreshSuperOverview,
    refreshSuperMissions,
  ]);

  // Incrementally build grouped timeline (O(delta) on live tail appends)
  const timeline = useMemo(() => {
    const nextState = buildTimelineIncremental(timelineStateRef.current, events);
    timelineStateRef.current = nextState;
    return nextState.blocks;
  }, [events]);

  // Full-session turn index (powers both desktop TurnRail and mobile Time Capsule Sheet,
  // even when only a tail window of events is mounted in DOM).
  const turnNavItems: TurnNavItem[] = useMemo(() => {
    if (turnIndex.length > 0) {
      return turnIndex.map((item, idx) => ({
        key: `ev-${item.seq}`,
        seq: item.seq,
        index: item.index || idx + 1,
        text: item.preview,
        timestamp: item.timestamp,
      }));
    }
    const list: TurnNavItem[] = [];
    for (const block of timeline) {
      if (block.kind === "user") {
        list.push({
          key: block.key,
          seq: block.seq,
          index: list.length + 1,
          text: block.text,
          timestamp: block.timestamp,
        });
      }
    }
    return list;
  }, [turnIndex, timeline]);

  const activeTurnOrder = useMemo(() => {
    if (turnNavItems.length === 0) return 0;
    const idx = turnNavItems.findIndex((t) => t.key === activeTurnKey);
    return idx >= 0 ? idx + 1 : turnNavItems.length;
  }, [turnNavItems, activeTurnKey]);

  // Register turn/agent DOM refs cleanly for jump & scroll-sync
  const handleRegisterTurnNode = useCallback(
    (key: string, el: HTMLDivElement | null) => {
      if (el) {
        turnNodeRefs.current[key] = el;
      } else {
        delete turnNodeRefs.current[key];
      }
    },
    []
  );

  // Synchronously maintain scroll anchoring on:
  //   A) Prepending older history pages (keep viewport stationary)
  //   B) Landing on an unloaded turn fetched via around_seq
  //   C) Initial non-empty paint after switching sessions (snap straight to bottom!)
  useLayoutEffect(() => {
    const scroller = messagesScrollRef.current;
    if (!scroller) return;

    if (scrollRestoreRef.current) {
      const { prevScrollHeight, prevScrollTop } = scrollRestoreRef.current;
      scrollRestoreRef.current = null;
      const delta = scroller.scrollHeight - prevScrollHeight;
      if (delta > 0) {
        scroller.scrollTop = prevScrollTop + delta;
      }
      return;
    }

    if (pendingJumpSeqRef.current !== null) {
      const targetSeq = pendingJumpSeqRef.current;
      const targetKey = `ev-${targetSeq}`;
      const node = turnNodeRefs.current[targetKey];
      if (node) {
        pendingJumpSeqRef.current = null;
        setActiveTurnKey(targetKey);
        setHighlightedTurnKey(targetKey);
        node.scrollIntoView({ behavior: "auto", block: "center" });
        const dist =
          scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight;
        isNearBottomRef.current = dist < 140;
        setIsNearBottom(dist < 260);
        window.setTimeout(() => {
          setHighlightedTurnKey((cur) => (cur === targetKey ? "" : cur));
        }, 1500);
        return;
      }
    }

    if (
      selectedSessionId &&
      pendingInitialSnapRef.current === selectedSessionId &&
      timeline.length > 0
    ) {
      pendingInitialSnapRef.current = "";
      const snapGen = sessionGenRef.current;
      initialSnappingUntilRef.current = performance.now() + 260;
      const snapToBottomNow = () => {
        const el = messagesScrollRef.current;
        if (!el || sessionGenRef.current !== snapGen) return;
        el.scrollTop = el.scrollHeight;
        bottomRef.current?.scrollIntoView({ behavior: "auto", block: "end" });
        el.scrollTop = el.scrollHeight;
      };
      snapToBottomNow();
      isNearBottomRef.current = true;
      setIsNearBottom(true);
      const lastTurn = turnNavItems[turnNavItems.length - 1];
      if (lastTurn) {
        setActiveTurnKey(lastTurn.key);
      }
      // Two-frame settle guard so off-screen content-visibility & KaTeX heights converge to exact bottom
      requestAnimationFrame(() => {
        if (sessionGenRef.current !== snapGen || !isNearBottomRef.current) return;
        snapToBottomNow();
        requestAnimationFrame(() => {
          if (sessionGenRef.current !== snapGen || !isNearBottomRef.current) return;
          snapToBottomNow();
        });
      });
    }
  }, [selectedSessionId, activeSession?.id, timeline, turnNavItems]);

  const lastTimelineBlockTailLen = useMemo(() => {
    const last = timeline[timeline.length - 1];
    if (!last) return 0;
    if (last.kind === "agent") return last.markdown.length;
    if (last.kind === "tools") return last.items.length;
    if (last.kind === "subagent") return last.run.revision ?? 1;
    return 1;
  }, [timeline]);

  // Smooth-follow live streaming updates only when attached to live tail & user was near bottom
  useEffect(() => {
    const scroller = messagesScrollRef.current;
    if (!scroller) return;
    if (hasMoreAfterRef.current) return;
    if (pendingInitialSnapRef.current === selectedSessionId) return;
    if (pendingJumpSeqRef.current !== null) return;
    if (isNearBottomRef.current) {
      scroller.scrollTo({
        top: scroller.scrollHeight,
        behavior: turnRunning ? "auto" : "smooth",
      });
    }
  }, [selectedSessionId, timeline.length, lastTimelineBlockTailLen, turnRunning]);

  // Load older compacted events seamlessly when scrolling near top
  const handleLoadOlderEvents = useCallback(async () => {
    if (
      !selectedSessionId ||
      !hasMoreBeforeRef.current ||
      loadingOlderRef.current ||
      oldestSeqRef.current <= 1
    ) {
      return;
    }
    const sessionId = selectedSessionId;
    const gen = sessionGenRef.current;
    const wGen = windowGenRef.current;
    const cursorSeq = oldestSeqRef.current;
    loadingOlderRef.current = true;
    setLoadingOlder(true);
    try {
      const data = await apiFetch<SessionEventsResponse>(
        `/api/v1/sessions/${encodeURIComponent(
          sessionId
        )}/events?compact=1&before_seq=${cursorSeq}&limit=${PAGE_SIZE_EVENTS}`
      );
      if (sessionGenRef.current !== gen || windowGenRef.current !== wGen) return;
      const older = data.events ?? [];
      const moreBefore = Boolean(data.has_more_before);
      hasMoreBeforeRef.current = moreBefore;
      setHasMoreBefore(moreBefore);
      if (older.length > 0) {
        const nextOldest = data.oldest_seq ?? older[0].seq;
        oldestSeqRef.current = nextOldest;
        const scroller = messagesScrollRef.current;
        if (scroller) {
          scrollRestoreRef.current = {
            prevScrollHeight: scroller.scrollHeight,
            prevScrollTop: scroller.scrollTop,
          };
        }
        setEvents((prev) => {
          const seen = new Set(older.map((e) => e.seq));
          const tail = prev.filter((e) => !seen.has(e.seq));
          return [...older, ...tail];
        });
      }
    } catch {
      // Allow retry on next scroll or manual click
    } finally {
      if (sessionGenRef.current === gen && windowGenRef.current === wGen) {
        loadingOlderRef.current = false;
        setLoadingOlder(false);
      }
    }
  }, [selectedSessionId]);

  // Sync near-bottom flag, active reading turn, and infinite-scroll-up trigger
  const handleMessagesScroll = useCallback(() => {
    if (scrollSyncRafRef.current !== null) return;
    scrollSyncRafRef.current = requestAnimationFrame(() => {
      scrollSyncRafRef.current = null;
      const scroller = messagesScrollRef.current;
      if (!scroller) return;

      const distFromBottom =
        scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight;
      const inInitialSnap = performance.now() < initialSnappingUntilRef.current;
      if (!inInitialSnap) {
        isNearBottomRef.current = distFromBottom < 140;
        const nearForPill = distFromBottom < 260;
        setIsNearBottom((prev) => (prev === nearForPill ? prev : nearForPill));
      }

      if (
        !inInitialSnap &&
        scroller.scrollTop < 180 &&
        hasMoreBeforeRef.current &&
        !loadingOlderRef.current &&
        pendingInitialSnapRef.current !== selectedSessionId &&
        pendingJumpSeqRef.current === null
      ) {
        void handleLoadOlderEvents();
      }

      // Track active user turn closest to top reading edge
      const scrollerTop = scroller.getBoundingClientRect().top + 96;
      let bestKey = "";
      for (const item of turnNavItems) {
        const el = turnNodeRefs.current[item.key];
        if (!el) continue;
        const top = el.getBoundingClientRect().top;
        if (top <= scrollerTop) {
          bestKey = item.key;
        } else if (!bestKey) {
          bestKey = item.key;
          break;
        } else {
          break;
        }
      }
      if (bestKey) {
        setActiveTurnKey((prev) => (prev === bestKey ? prev : bestKey));
      }
    });
  }, [selectedSessionId, handleLoadOlderEvents, turnNavItems]);

  useEffect(() => {
    return () => {
      if (scrollSyncRafRef.current !== null) {
        cancelAnimationFrame(scrollSyncRafRef.current);
      }
    };
  }, []);

  // Keyboard shortcut: Cmd/Ctrl + \ toggles session sidebar (guarded for TerminalPanel SIGQUIT & AltGr)
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.altKey || e.shiftKey) return;
      if (!(e.metaKey || e.ctrlKey) || e.key !== "\\") return;
      const target = e.target as HTMLElement | null;
      if (e.ctrlKey && !e.metaKey && target?.closest?.(".xterm")) return;
      e.preventDefault();
      if (window.innerWidth <= 1024) {
        setMobileSheet(mobileSheet === "sessions" ? null : "sessions");
      } else {
        toggleSidebarCollapsed();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [toggleSidebarCollapsed, mobileSheet, setMobileSheet]);

  // Auto-resize composer textarea smoothly
  useEffect(() => {
    const ta = composerRef.current;
    if (!ta) return;
    ta.style.height = "auto";
    ta.style.height = `${Math.min(ta.scrollHeight, 180)}px`;
  }, [prompt]);

  const handleJumpToBottom = useCallback(async () => {
    if (!selectedSessionId) return;
    if (!hasMoreAfterRef.current) {
      const scroller = messagesScrollRef.current;
      if (scroller) {
        scroller.scrollTo({
          top: scroller.scrollHeight,
          behavior: "smooth",
        });
      }
      isNearBottomRef.current = true;
      setIsNearBottom(true);
      setUnseenLiveCount(0);
      const lastTurn = turnNavItems[turnNavItems.length - 1];
      if (lastTurn) setActiveTurnKey(lastTurn.key);
      return;
    }

    // Re-attach from detached historical window straight to live tail
    const sessionId = selectedSessionId;
    const gen = sessionGenRef.current;
    const wGen = ++windowGenRef.current;
    loadingOlderRef.current = false;
    setLoadingOlder(false);
    setJumpingHistory(true);
    try {
      const data = await apiFetch<SessionEventsResponse>(
        `/api/v1/sessions/${encodeURIComponent(
          sessionId
        )}/events?compact=1&tail=${INITIAL_TAIL_EVENTS}&include_turn_index=1`
      );
      if (sessionGenRef.current !== gen || windowGenRef.current !== wGen) return;
      const tailEvents = data.events ?? [];
      let snapshotLatest = data.latest_seq ?? 0;
      for (const ev of tailEvents) {
        if (ev.seq > snapshotLatest) snapshotLatest = ev.seq;
      }
      initialLoadedRef.current[sessionId] = true;
      lastSeqRef.current[sessionId] = snapshotLatest;
      hasMoreBeforeRef.current = Boolean(data.has_more_before);
      hasMoreAfterRef.current = false;
      oldestSeqRef.current =
        data.oldest_seq ?? (tailEvents.length > 0 ? tailEvents[0].seq : 0);
      setHasMoreBefore(Boolean(data.has_more_before));
      setHasMoreAfter(false);
      setUnseenLiveCount(0);
      if (Array.isArray(data.turn_index)) {
        setTurnIndex(data.turn_index);
      }
      pendingJumpSeqRef.current = null;
      pendingInitialSnapRef.current = sessionId;
      setEvents(tailEvents);
    } catch {
      if (sessionGenRef.current === gen && windowGenRef.current === wGen) {
        flashToast("加载最新消息失败，请稍后重试");
      }
    } finally {
      if (sessionGenRef.current === gen && windowGenRef.current === wGen) {
        setJumpingHistory(false);
      }
    }
  }, [selectedSessionId, turnNavItems, flashToast]);

  const handleJumpToTurn = useCallback(
    async (key: string, seq?: number) => {
      const node = turnNodeRefs.current[key];
      if (node) {
        setActiveTurnKey(key);
        setHighlightedTurnKey(key);
        node.scrollIntoView({ behavior: "smooth", block: "center" });
        window.setTimeout(() => {
          setHighlightedTurnKey((cur) => (cur === key ? "" : cur));
        }, 1500);
        return;
      }
      if (!selectedSessionId || !seq) return;

      // Target turn is outside the currently mounted window -> load focused slice via around_seq
      const sessionId = selectedSessionId;
      const gen = sessionGenRef.current;
      const wGen = ++windowGenRef.current;
      loadingOlderRef.current = false;
      setLoadingOlder(false);
      setJumpingHistory(true);
      try {
        const data = await apiFetch<SessionEventsResponse>(
          `/api/v1/sessions/${encodeURIComponent(
            sessionId
          )}/events?compact=1&around_seq=${seq}&limit=${PAGE_SIZE_EVENTS}`
        );
        if (sessionGenRef.current !== gen || windowGenRef.current !== wGen) return;
        const slice = data.events ?? [];
        const moreBefore = Boolean(data.has_more_before);
        const moreAfter = Boolean(data.has_more_after);
        hasMoreBeforeRef.current = moreBefore;
        hasMoreAfterRef.current = moreAfter;
        oldestSeqRef.current =
          data.oldest_seq ?? (slice.length > 0 ? slice[0].seq : 0);
        setHasMoreBefore(moreBefore);
        setHasMoreAfter(moreAfter);
        if (!moreAfter) {
          setUnseenLiveCount(0);
          let snapshotLatest = data.latest_seq ?? 0;
          for (const ev of slice) {
            if (ev.seq > snapshotLatest) snapshotLatest = ev.seq;
          }
          // Reset cursor to exact snapshot high-water mark so any events emitted
          // after this snapshot (even if previously seen while detached) are fetched cleanly.
          lastSeqRef.current[sessionId] = snapshotLatest;
        }
        pendingInitialSnapRef.current = "";
        pendingJumpSeqRef.current = seq;
        setEvents(slice);
      } catch {
        if (sessionGenRef.current === gen && windowGenRef.current === wGen) {
          flashToast("跳转到该轮次失败，请重试");
        }
      } finally {
        if (sessionGenRef.current === gen && windowGenRef.current === wGen) {
          setJumpingHistory(false);
        }
      }
    },
    [selectedSessionId, flashToast]
  );

  // --- Session & Project Actions ---
  const handleSelectSession = useCallback(
    (id: string) => {
      setSelectedSessionId(id);
      if (mobileSheet === "sessions") setMobileSheet(null);
    },
    [setSelectedSessionId, mobileSheet, setMobileSheet]
  );

  const handleOpenSuper = useCallback(async () => {
    let targetId =
      superOverview?.session?.id || sessions.find((s) => s.is_super)?.id;
    if (!targetId) {
      try {
        const ov = await apiFetch<SuperOverview>("/api/v1/super/overview");
        setSuperOverview(ov);
        targetId = ov.session?.id;
      } catch {
        // ignore
      }
    }
    if (!targetId) return;
    await refreshSessions();
    setSelectedSessionId(targetId);
    if (mobileSheet === "sessions") setMobileSheet(null);
  }, [
    superOverview,
    sessions,
    refreshSessions,
    setSelectedSessionId,
    mobileSheet,
    setMobileSheet,
  ]);

  const handleCopySessionId = useCallback(
    async (sessionId: string) => {
      const ok = await copyText(sessionId);
      if (!ok) {
        flashToast("复制会话 ID 失败");
        return;
      }
      setCopiedSessionId(true);
      if (copiedSessionIdTimerRef.current !== null) {
        window.clearTimeout(copiedSessionIdTimerRef.current);
      }
      copiedSessionIdTimerRef.current = window.setTimeout(() => {
        setCopiedSessionId(false);
        copiedSessionIdTimerRef.current = null;
      }, 1600);
      flashToast(`已复制会话 ID：${sessionId}`);
    },
    [flashToast]
  );

  const handleForkSession = useCallback(
    async (sourceId: string, opts?: ForkSessionRequest) => {
      if (!sourceId || forkingSession) return;
      setForkingSession(true);
      try {
        const forked = await api.forkSession(sourceId, opts);
        setSessions((prev) => [
          forked,
          ...prev.filter((item) => item.id !== forked.id),
        ]);
        setSelectedSessionId(forked.id);
        setMobileSheet(null);
        void Promise.all([refreshSessions(), refreshProjects()]);
        flashToast(
          opts?.up_to_seq
            ? `已从此处分叉出新对话：${forked.title || forked.id}`
            : `已分叉出新对话：${forked.title || forked.id}`
        );
        window.setTimeout(() => composerRef.current?.focus(), 60);
      } catch (err) {
        flashToast(err instanceof Error ? err.message : "分叉对话失败");
      } finally {
        setForkingSession(false);
      }
    },
    [
      forkingSession,
      setSelectedSessionId,
      setMobileSheet,
      refreshSessions,
      refreshProjects,
      flashToast,
    ]
  );

  // Clean up transient copy/toast timers on unmount
  useEffect(() => {
    return () => {
      if (copiedSessionIdTimerRef.current !== null) {
        window.clearTimeout(copiedSessionIdTimerRef.current);
      }
      if (copiedTimerRef.current !== null) {
        window.clearTimeout(copiedTimerRef.current);
      }
      if (toastTimerRef.current !== null) {
        window.clearTimeout(toastTimerRef.current);
      }
    };
  }, []);

  const handleNewSession = useCallback(
    async (projectId: string) => {
      if (creatingSession) return;
      setCreatingSession(true);
      try {
        const proj = projectId
          ? projects.find((p) => p.id === projectId)
          : undefined;
        const created = await apiFetch<Session>("/api/v1/sessions", {
          method: "POST",
          body: JSON.stringify({
            title: "",
            repo_path: proj?.repo_path || "",
            worker: proj?.default_worker || undefined,
            project_id: projectId,
          }),
        });
        await Promise.all([refreshSessions(), refreshProjects()]);
        setSelectedSessionId(created.id);
        setMobileSheet(null);
        window.setTimeout(() => composerRef.current?.focus(), 60);
      } catch (err) {
        flashToast(err instanceof Error ? err.message : "新建会话失败");
      } finally {
        setCreatingSession(false);
      }
    },
    [
      creatingSession,
      projects,
      refreshSessions,
      refreshProjects,
      setSelectedSessionId,
      setMobileSheet,
      flashToast,
    ]
  );

  const handleDeleteSession = useCallback(
    async (id: string) => {
      await apiFetch(`/api/v1/sessions/${encodeURIComponent(id)}`, {
        method: "DELETE",
      });
      delete draftsBySessionRef.current[id];
      setSessions((prev) => {
        const next = prev.filter((s) => s.id !== id);
        if (selectedSessionId === id) {
          const fallback = next.find((s) => !s.is_super) || next[0];
          setSelectedSessionId(fallback ? fallback.id : "");
        }
        return next;
      });
      await refreshProjects();
    },
    [selectedSessionId, setSelectedSessionId, refreshProjects]
  );

  const handleCreateProject = useCallback(
    async (payload: {
      name: string;
      description: string;
      repo_path: string;
      mounts: WorkspaceMount[];
      worktree_mode: string;
      default_worker: string;
      instructions: string;
    }): Promise<Project | null> => {
      try {
        const created = await apiFetch<Project>("/api/v1/projects", {
          method: "POST",
          body: JSON.stringify(payload),
        });
        await refreshProjects();
        setSelectedProjectId(created.id);
        setEditingProjectId(created.id);
        setRightDrawer("project");
        return created;
      } catch {
        return null;
      }
    },
    [refreshProjects, setSelectedProjectId, setRightDrawer]
  );

  const handleSwitchWorkerQuick = useCallback(
    async (targetEngine: string) => {
      if (!selectedSessionId || !targetEngine) return;
      try {
        await apiFetch(
          `/api/v1/sessions/${encodeURIComponent(selectedSessionId)}/switch`,
          {
            method: "POST",
            body: JSON.stringify({ worker: targetEngine }),
          }
        );
        await refreshSessions();
        flashToast(`已切换引擎至 ${WORKER_CN[targetEngine] || targetEngine}`);
      } catch (err) {
        flashToast(err instanceof Error ? err.message : "切换引擎失败");
      }
    },
    [selectedSessionId, refreshSessions, flashToast]
  );

  const handleSaveRename = useCallback(async () => {
    if (!selectedSessionId || savingRename) return;
    const next = renameDraft.trim();
    if (!next) {
      setRenamingTitle(false);
      return;
    }
    setSavingRename(true);
    try {
      const updated = await apiFetch<Session>(
        `/api/v1/sessions/${encodeURIComponent(selectedSessionId)}`,
        {
          method: "PATCH",
          body: JSON.stringify({ title: next }),
        }
      );
      setSessions((prev) =>
        prev.map((s) => (s.id === updated.id ? { ...s, ...updated } : s))
      );
      setRenamingTitle(false);
      flashToast("已保存会话标题");
    } catch (err) {
      flashToast(err instanceof Error ? err.message : "重命名失败");
    } finally {
      setSavingRename(false);
    }
  }, [selectedSessionId, savingRename, renameDraft, flashToast]);

  const handleSummarizeTitle = useCallback(async () => {
    if (!selectedSessionId || summarizing) return;
    setSummarizing(true);
    try {
      const updated = await apiFetch<Session>(
        `/api/v1/sessions/${encodeURIComponent(selectedSessionId)}/summarize`,
        { method: "POST" }
      );
      setSessions((prev) =>
        prev.map((s) => (s.id === updated.id ? { ...s, ...updated } : s))
      );
      flashToast(`已提炼标题：${updated.title}`);
    } catch (err) {
      flashToast(err instanceof Error ? err.message : "标题总结失败");
    } finally {
      setSummarizing(false);
    }
  }, [selectedSessionId, summarizing, flashToast]);

  const handleSuperHandover = useCallback(async () => {
    if (!selectedSessionId || handingOver) return;
    setHandingOver(true);
    try {
      await apiFetch("/api/v1/super/handover", {
        method: "POST",
        body: JSON.stringify({ session_id: selectedSessionId }),
      });
      await refreshSuperOverview();
      flashToast("上下文交接已完成");
    } catch (err) {
      flashToast(err instanceof Error ? err.message : "上下文交接失败");
    } finally {
      setHandingOver(false);
    }
  }, [selectedSessionId, handingOver, refreshSuperOverview, flashToast]);

  // --- Timeline Interactions (Copy, User-Only Edit, Decisions, Export) ---
  const handleCopyBlock = useCallback(async (key: string, text: string) => {
    const ok = await copyText(text);
    if (!ok) return;
    setCopiedBlockKey(key);
    if (copiedTimerRef.current !== null) {
      window.clearTimeout(copiedTimerRef.current);
    }
    copiedTimerRef.current = window.setTimeout(() => {
      setCopiedBlockKey("");
      copiedTimerRef.current = null;
    }, 1800);
  }, []);

  const handleSaveEditUserMessage = useCallback(
    async (block: Extract<TimelineBlock, { kind: "user" }>, resend = false) => {
      if (!selectedSessionId || savingEdit) return;
      const nextText = editingDraft;
      if (
        !nextText.trim() &&
        !(block.attachments && block.attachments.length > 0)
      ) {
        setEditError("内容不能为空");
        return;
      }
      const sessionId = selectedSessionId;
      const gen = sessionGenRef.current;
      setSavingEdit(true);
      setEditError("");
      try {
        if (resend && nextText.trim()) {
          let evalRes: RoutingEvalResult | null = null;
          try {
            evalRes = await api.evaluateRouting({
              surface: "web",
              project_id: activeSession?.project_id || undefined,
              project_zone: activeProject?.zone || undefined,
              current_zone: activeSession?.zone || undefined,
              explicit_engine: activeSession?.active_worker?.adapter_name,
              prompt_text: nextText.trim(),
              available_engines:
                workers.length > 0 ? workers.map((w) => w.name) : undefined,
            });
          } catch {
            // Allow resend if preflight evaluation fails transiently; backend still enforces.
          }
          if (sessionGenRef.current !== gen) return;
          if (evalRes) {
            setZoneGuardResult(evalRes);
            if (evalRes.guard_action === "block") {
              setEditError(
                evalRes.guard_message ||
                  "当前引擎已被合规护栏拦截，请先切换为合规引擎后再重发"
              );
              return;
            }
          }
        }

        const data = await apiFetch<{ event?: CanonicalEvent }>(
          `/api/v1/sessions/${encodeURIComponent(sessionId)}/events/${block.seq}`,
          {
            method: "PUT",
            body: JSON.stringify({ text: nextText }),
          }
        );
        if (sessionGenRef.current !== gen) return;
        setEvents((prev) =>
          prev.map((ev) => {
            if (ev.seq !== block.seq) return ev;
            if (data.event) return data.event;
            return {
              ...ev,
              payload: { ...(ev.payload ?? {}), edited: true, text: nextText },
            };
          })
        );
        setTurnIndex((prev) =>
          prev.map((item) => {
            if (item.seq !== block.seq) return item;
            const compact = nextText.replace(/\s+/g, " ").trim();
            return {
              ...item,
              preview:
                compact.length > 80 ? compact.slice(0, 80) + "…" : compact || "(空消息)",
            };
          })
        );
        setEditingBlockKey("");
        setEditingDraft("");

        if (resend && nextText.trim()) {
          const sendMode: "auto" | "queue" = turnRunning ? "queue" : "auto";
          if (!turnRunning) {
            setRuntime((prev) => ({
              ...prev,
              running: true,
              phase: "thinking",
              started_at: new Date().toISOString(),
            }));
          }
          await apiFetch(
            `/api/v1/sessions/${encodeURIComponent(sessionId)}/prompt`,
            {
              method: "POST",
              body: JSON.stringify({
                text: nextText.trim(),
                surface: "web",
                mode: sendMode,
                attachments:
                  block.attachments && block.attachments.length > 0
                    ? block.attachments
                    : undefined,
              }),
            }
          );
          if (sessionGenRef.current !== gen) return;
          flashToast(turnRunning ? "已保存并加入执行队列" : "已保存并重新发送");
        } else {
          flashToast("消息已更新");
        }
      } catch (err) {
        if (sessionGenRef.current === gen) {
          setEditError(err instanceof Error ? err.message : "保存失败");
        }
      } finally {
        if (sessionGenRef.current === gen) {
          setSavingEdit(false);
        }
      }
    },
    [
      selectedSessionId,
      savingEdit,
      editingDraft,
      turnRunning,
      flashToast,
      activeSession,
      activeProject?.zone,
      workers,
      handleJumpToBottom,
    ]
  );

  const handlePickDecision = useCallback(
    async (card: DecisionCard, optionLabel: string) => {
      await apiFetch(`/api/v1/decisions/${encodeURIComponent(card.id)}/pick`, {
        method: "POST",
        body: JSON.stringify({ option: optionLabel, surface: "web" }),
      });
      void refreshSuperOverview();
      if (isSuperSession && selectedSessionId) {
        void refreshSuperMissions(selectedSessionId);
      }
      setWorldRefreshTick((n) => n + 1);
    },
    [refreshSuperOverview, isSuperSession, selectedSessionId, refreshSuperMissions]
  );

  const handleDismissDecision = useCallback(
    async (card: DecisionCard) => {
      await apiFetch(
        `/api/v1/decisions/${encodeURIComponent(card.id)}/dismiss`,
        { method: "POST" }
      );
      void refreshSuperOverview();
      if (isSuperSession && selectedSessionId) {
        void refreshSuperMissions(selectedSessionId);
      }
      setWorldRefreshTick((n) => n + 1);
    },
    [refreshSuperOverview, isSuperSession, selectedSessionId, refreshSuperMissions]
  );

  const handleSubmitQuestionAnswer = useCallback(
    async (answerText: string) => {
      const text = answerText.trim();
      if (!selectedSessionId || !text) return;
      const sessionId = selectedSessionId;
      const gen = sessionGenRef.current;

      let evalRes: RoutingEvalResult | null = null;
      try {
        evalRes = await api.evaluateRouting({
          surface: "web",
          project_id: activeSession?.project_id || undefined,
          project_zone: activeProject?.zone || undefined,
          current_zone: activeSession?.zone || undefined,
          explicit_engine: activeSession?.active_worker?.adapter_name,
          prompt_text: text,
          available_engines:
            workers.length > 0 ? workers.map((w) => w.name) : undefined,
        });
      } catch {
        // Allow send if preflight transiently fails; backend still enforces compliance.
      }
      if (sessionGenRef.current !== gen) return;
      if (evalRes) {
        setZoneGuardResult(evalRes);
        if (evalRes.guard_action === "block") {
          throw new Error(
            evalRes.guard_message ||
              "当前引擎已被合规护栏拦截，请先切换为合规引擎后再提交"
          );
        }
      }

      const sendMode: "auto" | "queue" = turnRunning ? "queue" : "auto";
      const prevRuntimeSnapshot = runtime;
      const setOptimisticRunning = !turnRunning && !runtime.running;
      if (setOptimisticRunning) {
        setRuntime((prev) => ({
          ...prev,
          running: true,
          phase: "thinking",
          started_at: new Date().toISOString(),
        }));
      }

      try {
        await apiFetch(
          `/api/v1/sessions/${encodeURIComponent(sessionId)}/prompt`,
          {
            method: "POST",
            body: JSON.stringify({
              text,
              surface: "web",
              mode: sendMode,
            }),
          }
        );
        if (hasMoreAfterRef.current && sessionGenRef.current === gen) {
          void handleJumpToBottom();
        }
        if (sessionGenRef.current === gen) {
          flashToast(turnRunning ? "回答已加入执行队列" : "已提交回答");
        }
      } catch (err) {
        if (setOptimisticRunning && sessionGenRef.current === gen) {
          setRuntime(prevRuntimeSnapshot);
        }
        throw err;
      }
    },
    [
      selectedSessionId,
      activeSession,
      activeProject?.zone,
      workers,
      turnRunning,
      runtime,
      handleJumpToBottom,
      flashToast,
    ]
  );

  const handleDismissAllDecisions = useCallback(async () => {
    if (!selectedSessionId) return;
    await apiFetch(
      `/api/v1/sessions/${encodeURIComponent(selectedSessionId)}/decisions/dismiss-all`,
      { method: "POST" }
    );
    void refreshSuperOverview();
    if (isSuperSession) void refreshSuperMissions(selectedSessionId);
    setWorldRefreshTick((n) => n + 1);
  }, [selectedSessionId, refreshSuperOverview, isSuperSession, refreshSuperMissions]);

  const getFullTimelineForExport = useCallback(async (): Promise<TimelineBlock[]> => {
    if (!activeSession) return timeline;
    if (!hasMoreBeforeRef.current && !hasMoreAfterRef.current) {
      return timeline;
    }
    try {
      const data = await apiFetch<SessionEventsResponse>(
        `/api/v1/sessions/${encodeURIComponent(activeSession.id)}/events?compact=1`
      );
      return buildTimeline(data.events ?? []);
    } catch {
      return timeline;
    }
  }, [activeSession, timeline]);

  const handleExportMarkdown = useCallback(
    (includeTools: boolean) => {
      if (!activeSession) return;
      void (async () => {
        const fullTimeline = await getFullTimelineForExport();
        const filename = downloadSessionMarkdown({
          session: activeSession,
          projectName: activeProject?.name,
          timeline: fullTimeline,
          includeTools,
          workerNames: WORKER_CN,
        });
        flashToast(`已导出 ${filename}`);
      })();
    },
    [activeSession, activeProject?.name, getFullTimelineForExport, flashToast]
  );

  const handleExportPDF = useCallback(
    async (includeTools: boolean) => {
      if (!activeSession) return;
      const sessionId = activeSession.id;
      const gen = sessionGenRef.current;
      // Ensure full compacted history is mounted in DOM before cloning into the print iframe
      if (hasMoreBeforeRef.current || hasMoreAfterRef.current) {
        const wGen = ++windowGenRef.current;
        loadingOlderRef.current = false;
        setLoadingOlder(false);
        try {
          flashToast("正在加载完整历史用于 PDF 导出…");
          const data = await apiFetch<SessionEventsResponse>(
            `/api/v1/sessions/${encodeURIComponent(sessionId)}/events?compact=1&include_turn_index=1`
          );
          if (sessionGenRef.current !== gen || windowGenRef.current !== wGen) return;
          const allEvents = data.events ?? [];
          let snapshotLatest = data.latest_seq ?? 0;
          for (const ev of allEvents) {
            if (ev.seq > snapshotLatest) snapshotLatest = ev.seq;
          }
          initialLoadedRef.current[sessionId] = true;
          lastSeqRef.current[sessionId] = snapshotLatest;
          hasMoreBeforeRef.current = false;
          hasMoreAfterRef.current = false;
          oldestSeqRef.current =
            data.oldest_seq ?? (allEvents.length > 0 ? allEvents[0].seq : 0);
          setHasMoreBefore(false);
          setHasMoreAfter(false);
          setUnseenLiveCount(0);
          if (Array.isArray(data.turn_index)) {
            setTurnIndex(data.turn_index);
          }
          setEvents(allEvents);
          await new Promise<void>((resolve) =>
            requestAnimationFrame(() => requestAnimationFrame(() => resolve()))
          );
          if (sessionGenRef.current !== gen || windowGenRef.current !== wGen) return;
        } catch {
          // Fall back to exporting currently mounted content
        }
      }
      const ok = await exportSessionPDF({
        session: activeSession,
        projectName: activeProject?.name,
        workerNames: WORKER_CN,
        sourceElement: messagesInnerRef.current,
        includeTools,
      });
      if (!ok) {
        flashToast("当前对话暂无可导出的内容");
      }
    },
    [activeSession, activeProject?.name, flashToast]
  );

  const handleCopyAllMarkdown = useCallback(
    async (includeTools: boolean): Promise<boolean> => {
      if (!activeSession) return false;
      const fullTimeline = await getFullTimelineForExport();
      const md = buildSessionMarkdown({
        session: activeSession,
        projectName: activeProject?.name,
        timeline: fullTimeline,
        includeTools,
        workerNames: WORKER_CN,
      });
      const ok = await copyText(md);
      if (ok) flashToast("已复制全文 Markdown");
      return ok;
    },
    [activeSession, activeProject?.name, getFullTimelineForExport, flashToast]
  );

  const handleForkAtSeq = useCallback(
    (sessionId: string, upToSeq: number) => {
      void handleForkSession(sessionId, { up_to_seq: upToSeq });
    },
    [handleForkSession]
  );

  // --- Drawer Triggers (Single rightDrawer Mutual-Exclusion Union) ---
  const handleOpenFileRef = useCallback(
    (ref: FileRefTarget) => {
      setFileTargetExtra(ref);
      openFilePreview(ref.path);
    },
    [openFilePreview]
  );

  const handleRunCommandInTerminal = useCallback(
    (cmd: string) => {
      if (!selectedSessionId) return;
      setPendingTermCmd({ sessionId: selectedSessionId, command: cmd });
      if (rightDrawer !== "terminal") {
        setRightDrawer("terminal");
      }
    },
    [selectedSessionId, rightDrawer, setRightDrawer]
  );

  const handleOpenDeliverable = useCallback(
    (item: DeliverableItem) => {
      if (item.session_id && item.session_id !== selectedSessionId) {
        setSelectedSessionId(item.session_id);
      }
      if (item.path) {
        handleOpenFileRef({ path: item.path });
      }
    },
    [selectedSessionId, setSelectedSessionId, handleOpenFileRef]
  );

  const handleOpenInboxFromNotebook = useCallback(
    (item?: InboxItem) => {
      if (item?.linked_session_id) {
        setSelectedSessionId(item.linked_session_id);
        setRightDrawer(null);
      } else {
        setRightDrawer(null);
        setLocation("/inbox");
      }
    },
    [setSelectedSessionId, setRightDrawer, setLocation]
  );

  const handleOpenSchedulesFromNotebook = useCallback(() => {
    setRightDrawer(null);
    setMemoryTab("schedules");
    setLocation("/memory");
  }, [setRightDrawer, setMemoryTab, setLocation]);

  // --- Composer Actions (Attachments, Send, Stop, Queue Promote/Remove) ---
  const uploadAttachmentFiles = useCallback(
    async (fileList: FileList | File[]) => {
      if (!selectedSessionId || !fileList) return;
      const files = Array.from(fileList).filter((f) => f && f.size >= 0);
      if (files.length === 0) return;

      const sessionId = selectedSessionId;
      const gen = sessionGenRef.current;

      setUploadingAttachments(true);
      setAttachmentError("");
      const uploaded: ChatAttachment[] = [];
      const errors: string[] = [];

      try {
        for (const file of files) {
          if (sessionGenRef.current !== gen) break;
          if (file.size > 50 * 1024 * 1024) {
            errors.push(`${file.name || "文件"} 超过 50 MB 上限`);
            continue;
          }
          const fd = new FormData();
          fd.append("file", file, file.name || "attachment");
          try {
            const att = await apiFetch<ChatAttachment>(
              `/api/v1/sessions/${encodeURIComponent(sessionId)}/attachments`,
              { method: "POST", body: fd }
            );
            if (sessionGenRef.current !== gen) break;
            uploaded.push(att);
          } catch (err) {
            if (sessionGenRef.current !== gen) break;
            errors.push(
              `${file.name || "文件"}: ${err instanceof Error ? err.message : "上传失败"}`
            );
          }
        }
        if (sessionGenRef.current !== gen) return;
        if (uploaded.length > 0) {
          setPendingAttachments((prev) => [...prev, ...uploaded]);
        }
        if (errors.length > 0) {
          setAttachmentError(errors.join("；"));
        }
      } finally {
        if (sessionGenRef.current === gen) {
          setUploadingAttachments(false);
        }
        if (attachInputRef.current) attachInputRef.current.value = "";
      }
    },
    [selectedSessionId]
  );

  const handleComposerPaste = (
    e: React.ClipboardEvent<HTMLTextAreaElement>
  ) => {
    const dt = e.clipboardData;
    if (!dt) return;
    const pastedFiles: File[] = [];
    if (dt.items && dt.items.length > 0) {
      for (let i = 0; i < dt.items.length; i++) {
        const item = dt.items[i];
        if (item.kind === "file") {
          const f = item.getAsFile();
          if (f) pastedFiles.push(f);
        }
      }
    } else if (dt.files && dt.files.length > 0) {
      for (let i = 0; i < dt.files.length; i++) {
        pastedFiles.push(dt.files[i]);
      }
    }
    if (pastedFiles.length === 0) return;
    if (!dt.getData("text/plain")) {
      e.preventDefault();
    }
    void uploadAttachmentFiles(pastedFiles);
  };

  const handleSend = useCallback(
    async (mode: "auto" | "queue" | "interrupt" = "auto") => {
      const rawText = prompt.trim();
      const atts = [...pendingAttachments];
      const quoteRef = quotedDecision;
      const quoteId = quoteRef?.id || "";
      const missionRef = focusedMission;
      if (
        !selectedSessionId ||
        (!rawText && atts.length === 0) ||
        sending ||
        uploadingAttachments
      ) {
        return;
      }

      const sessionId = selectedSessionId;
      const gen = sessionGenRef.current;

      // Detect leading `@<preset>` inline delegation so preflight routing uses the preset's worker
      // and we avoid showing a stuck optimistic running state on the parent session.
      const matchedInlinePreset = (() => {
        const m = rawText.match(/^@([^\s,，:：/\\@]+)/);
        if (!m) return null;
        const needle = m[1].toLowerCase();
        return (
          agentPresets.find(
            (p) =>
              p.id.toLowerCase() === needle ||
              p.name.toLowerCase() === needle ||
              (p.aliases ?? []).some(
                (a) => a.replace(/^[@/]+/, "").toLowerCase() === needle
              )
          ) ?? null
        );
      })();
      const isInlineDelegateCmd =
        Boolean(matchedInlinePreset) || /^\/delegate\s+\S+/i.test(rawText);

      const text = missionRef
        ? isInlineDelegateCmd
          ? `${rawText}\n\n[关联事务: ${missionRef.id} · ${missionRef.title}]`
          : `[事务血缘: ${missionRef.id}]（续跟事务「${missionRef.title}」）\n${rawText}`
        : rawText;

      setSending(true);
      setAttachmentError("");

      try {
        let evalRes: RoutingEvalResult | null = null;
        try {
          evalRes = await api.evaluateRouting({
            surface: "web",
            project_id: activeSession?.project_id || undefined,
            project_zone: activeProject?.zone || undefined,
            current_zone: activeSession?.zone || undefined,
            explicit_engine:
              matchedInlinePreset?.worker ||
              activeSession?.active_worker?.adapter_name,
            prompt_text: text,
            available_engines:
              workers.length > 0 ? workers.map((w) => w.name) : undefined,
          });
        } catch {
          // Allow send to proceed if preflight evaluation fails transiently; backend still enforces.
        }
        if (sessionGenRef.current !== gen) return;
        if (evalRes) {
          setZoneGuardResult(evalRes);
          if (evalRes.guard_action === "block") {
            setAttachmentError(
              evalRes.guard_message ||
                "当前引擎已被合规护栏拦截，请先切换为合规引擎后再发送"
            );
            return;
          }
        }

        delete draftsBySessionRef.current[sessionId];
        setPrompt("");
        setMentionDismissed(false);
        setSlashDismissed(false);
        setCommandNotice(null);
        setPendingAttachments([]);
        setQuotedDecision(null);
        setFocusedMission(null);

        const isSlashKernelCmd =
          /^[\/／][a-zA-Z\u4e00-\u9fff]/.test(rawText) &&
          !rawText.startsWith("/switch ") &&
          !rawText.startsWith("/delegate ");
        const prevRuntimeSnapshot = runtime;
        const setOptimisticRunning =
          !isInlineDelegateCmd && !isSlashKernelCmd && mode !== "queue" && !runtime.running;
        if (setOptimisticRunning) {
          setRuntime((prev) => ({
            ...prev,
            running: true,
            phase: "thinking",
            started_at: new Date().toISOString(),
          }));
        }

        const sendRes = await apiFetch<{
          status?: string;
          queued?: boolean;
          delegation?: DelegationTask;
          command?: SlashCommandResult;
        }>(`/api/v1/sessions/${encodeURIComponent(sessionId)}/prompt`, {
          method: "POST",
          body: JSON.stringify({
            text,
            surface: "web",
            mode,
            quote_decision_id: quoteId || undefined,
            attachments: atts.length > 0 ? atts : undefined,
          }),
        });
        if (sendRes?.status === "command_executed" && sessionGenRef.current === gen) {
          if (setOptimisticRunning) {
            setRuntime(prevRuntimeSnapshot);
          }
          const cmd = sendRes.command;
          const noticeText = cmd?.text || cmd?.message || "命令已执行";
          setCommandNotice({ command: cmd?.command, text: noticeText });
          if (cmd?.view_kind === "session.forked" && cmd.receipt?.session_id) {
            void refreshSessions();
            setSelectedSessionId(cmd.receipt.session_id);
          }
          return;
        }
        if (hasMoreAfterRef.current && sessionGenRef.current === gen) {
          void handleJumpToBottom();
        }
        if (sendRes?.status === "delegated" && sessionGenRef.current === gen) {
          if (setOptimisticRunning) {
            setRuntime(prevRuntimeSnapshot);
          }
          void refreshSessions();
        }
        void refreshSuperOverview();
        if (isSuperSession && sessionGenRef.current === gen) {
          window.setTimeout(() => {
            if (sessionGenRef.current === gen) {
              void refreshSuperMissions(sessionId);
            }
          }, 400);
        }
      } catch (err) {
        draftsBySessionRef.current[sessionId] = rawText;
        if (sessionGenRef.current === gen) {
          setPrompt(rawText);
          setPendingAttachments(atts);
          setQuotedDecision(quoteRef);
          setFocusedMission(missionRef);
          setAttachmentError(err instanceof Error ? err.message : "发送失败");
        }
      } finally {
        if (sessionGenRef.current === gen) {
          setSending(false);
        }
      }
    },
    [
      prompt,
      pendingAttachments,
      quotedDecision,
      focusedMission,
      selectedSessionId,
      sending,
      uploadingAttachments,
      runtime,
      agentPresets,
      refreshSessions,
      refreshSuperOverview,
      isSuperSession,
      refreshSuperMissions,
      activeSession,
      activeProject?.zone,
      workers,
      handleJumpToBottom,
    ]
  );

  const handleCancelTurn = useCallback(async () => {
    if (!selectedSessionId || stopping) return;
    setStopping(true);
    try {
      await apiFetch(
        `/api/v1/sessions/${encodeURIComponent(selectedSessionId)}/cancel`,
        { method: "POST" }
      );
    } finally {
      setStopping(false);
    }
  }, [selectedSessionId, stopping]);

  const handleRetryStalled = useCallback(async () => {
    if (!selectedSessionId || retryingStalled) return;
    setRetryingStalled(true);
    try {
      await apiFetch(
        `/api/v1/sessions/${encodeURIComponent(selectedSessionId)}/retry-stalled`,
        { method: "POST" }
      );
    } finally {
      setRetryingStalled(false);
    }
  }, [selectedSessionId, retryingStalled]);

  const handlePromoteQueued = useCallback(
    async (queueId: string) => {
      if (!selectedSessionId) return;
      await apiFetch(
        `/api/v1/sessions/${encodeURIComponent(selectedSessionId)}/queue/${encodeURIComponent(queueId)}/promote`,
        { method: "POST" }
      );
    },
    [selectedSessionId]
  );

  const handleRemoveQueued = useCallback(
    async (queueId: string) => {
      if (!selectedSessionId) return;
      setRuntime((prev) => ({
        ...prev,
        queue: prev.queue.filter((q) => q.id !== queueId),
      }));
      await apiFetch(
        `/api/v1/sessions/${encodeURIComponent(selectedSessionId)}/queue/${encodeURIComponent(queueId)}`,
        { method: "DELETE" }
      );
    },
    [selectedSessionId]
  );

  const handleForceRefresh = useCallback(async () => {
    if (!selectedSessionId) {
      await refreshSessions();
      return;
    }
    const sessionId = selectedSessionId;
    const gen = sessionGenRef.current;
    const wGen = ++windowGenRef.current;
    loadingOlderRef.current = false;
    setLoadingOlder(false);

    refreshAbortRef.current?.abort();
    const controller = new AbortController();
    refreshAbortRef.current = controller;

    try {
      const data = await apiFetch<SessionEventsResponse>(
        `/api/v1/sessions/${encodeURIComponent(
          sessionId
        )}/events?compact=1&tail=${INITIAL_TAIL_EVENTS}&include_turn_index=1`,
        {
          signal: controller.signal,
        }
      );
      if (
        controller.signal.aborted ||
        sessionGenRef.current !== gen ||
        windowGenRef.current !== wGen
      ) {
        return;
      }

      const nextEvents = data.events ?? [];
      initialLoadedRef.current[sessionId] = true;
      let nextLast = data.latest_seq ?? 0;
      for (const ev of nextEvents) {
        if (ev.seq > nextLast) nextLast = ev.seq;
      }
      lastSeqRef.current[sessionId] = nextLast;
      hasMoreBeforeRef.current = Boolean(data.has_more_before);
      hasMoreAfterRef.current = Boolean(data.has_more_after);
      oldestSeqRef.current =
        data.oldest_seq ?? (nextEvents.length > 0 ? nextEvents[0].seq : 0);
      setHasMoreBefore(Boolean(data.has_more_before));
      setHasMoreAfter(Boolean(data.has_more_after));
      setUnseenLiveCount(0);
      if (Array.isArray(data.turn_index)) {
        setTurnIndex(data.turn_index);
      }
      pendingJumpSeqRef.current = null;
      pendingInitialSnapRef.current = sessionId;
      setEvents(nextEvents);
      if (data.runtime) setRuntime(data.runtime);

      await refreshSessions();
      if (controller.signal.aborted || sessionGenRef.current !== gen) return;

      setUsageRefreshTick((n) => n + 1);
      if (isSuperSession) void refreshSuperMissions(sessionId);
      if (rightDrawer === "diff") void refreshDiff(sessionId);
      flashToast("已刷新当前会话");
    } catch (err) {
      if (
        controller.signal.aborted ||
        sessionGenRef.current !== gen ||
        (err instanceof DOMException && err.name === "AbortError")
      ) {
        return;
      }
      flashToast("刷新失败，请稍后重试");
    } finally {
      if (refreshAbortRef.current === controller) {
        refreshAbortRef.current = null;
      }
    }
  }, [
    selectedSessionId,
    refreshSessions,
    isSuperSession,
    refreshSuperMissions,
    rightDrawer,
    refreshDiff,
    flashToast,
  ]);

  // Compute active FileRefTarget for FilePreviewDrawer
  const activeFileTarget: FileRefTarget = useMemo(() => {
    if (fileTargetExtra && fileTargetExtra.path === previewFilePath) {
      return fileTargetExtra;
    }
    return { path: previewFilePath || "." };
  }, [fileTargetExtra, previewFilePath]);

  const handleOpenSubagentInspector = useCallback(
    (run: SubagentRun) => {
      setInspectedSubagent(run);
      openSubagentDrawer();
    },
    [openSubagentDrawer]
  );

  const handleCloseSubagentInspector = useCallback(() => {
    setInspectedSubagent(null);
    closeSubagentDrawer();
  }, [closeSubagentDrawer]);

  const handleOpenChildSession = useCallback(
    (childSessionId: string) => {
      setInspectedSubagent(null);
      closeSubagentDrawer();
      setSelectedSessionId(childSessionId);
      void refreshSessions();
    },
    [closeSubagentDrawer, setSelectedSessionId, refreshSessions]
  );

  const renderAttachedSubagent = useCallback(
    (run: SubagentRun) => (
      <SubagentStepCard
        sessionId={selectedSessionId}
        run={run}
        compact
        onOpenInspector={handleOpenSubagentInspector}
        onOpenChildSession={handleOpenChildSession}
        onOpenFile={handleOpenFileRef}
        onRunCommand={handleRunCommandInTerminal}
      />
    ),
    [
      selectedSessionId,
      handleOpenSubagentInspector,
      handleOpenChildSession,
      handleOpenFileRef,
      handleRunCommandInTerminal,
    ]
  );

  const activeInspectedSubagent = useMemo(() => {
    if (!inspectedSubagent) return null;
    const targetId = inspectedSubagent.run_id;
    for (let i = timeline.length - 1; i >= 0; i--) {
      const b = timeline[i];
      if (b.kind === "subagent" && b.run.run_id === targetId) {
        return b.run;
      }
      if (b.kind === "tools") {
        for (const it of b.items) {
          if (it.subagents) {
            const found = it.subagents.find((r) => r.run_id === targetId);
            if (found) return found;
          }
        }
      }
    }
    return inspectedSubagent;
  }, [inspectedSubagent, timeline]);

  const guardKey = activeSession
    ? `${activeSession.id}:${activeAdapter}:${zoneGuardResult?.guard_action || ""}`
    : "";
  const showZoneGuard =
    Boolean(zoneGuardResult && zoneGuardResult.guard_action !== "allow") &&
    (zoneGuardResult?.guard_action === "block" || dismissedGuardKey !== guardKey);

  const pendingDecisionsInSession = useMemo(
    () =>
      timeline.filter(
        (b): b is Extract<TimelineBlock, { kind: "decision" }> =>
          b.kind === "decision" && b.card.state === "pending"
      ),
    [timeline]
  );

  const activeModelShort = shortModelLabel(activeSession?.active_worker?.model);
  const engineButtonLabel =
    WORKER_DISPLAY_META[activeAdapter]?.label || activeAdapter;

  const activeWorkerInfo = useMemo(
    () =>
      activeSession
        ? workers.find((w) => w.name === activeSession.active_worker.adapter_name) ?? null
        : null,
    [workers, activeSession]
  );

  const activeModelOptions = useMemo(() => {
    if (!activeWorkerInfo) return [];
    const defLabel = activeWorkerInfo.default_model
      ? `默认 (${shortModelLabel(activeWorkerInfo.default_model)})`
      : "引擎默认模型";
    return [
      {
        value: "",
        label: defLabel,
        desc: activeWorkerInfo.default_model || "跟随开发机默认配置",
      },
      ...(activeWorkerInfo.models ?? []).map((m) => ({
        value: m.id,
        label: m.label || shortModelLabel(m.id),
        desc: m.provider ? `${m.provider} · ${m.id}` : m.id,
      })),
    ];
  }, [activeWorkerInfo]);

  const activeThinkingLevels = useMemo(() => {
    if (!activeWorkerInfo || !activeSession) return [];
    const curModelID =
      activeSession.active_worker.model || activeWorkerInfo.default_model || "";
    const matchedModel = (activeWorkerInfo.models ?? []).find(
      (m) =>
        m.id === curModelID ||
        shortModelLabel(m.id) === shortModelLabel(curModelID)
    );
    if (
      matchedModel &&
      matchedModel.thinking_levels &&
      matchedModel.thinking_levels.length > 0
    ) {
      return matchedModel.thinking_levels;
    }
    return activeWorkerInfo.thinking_levels ?? [];
  }, [activeWorkerInfo, activeSession]);

  const activeThinkingOptions = useMemo(() => {
    if (activeThinkingLevels.length === 0) return [];
    const defLevel = activeWorkerInfo?.default_thinking;
    const defLabel = defLevel
      ? `默认 (${THINKING_META[defLevel]?.label || defLevel})`
      : "默认思考";
    return [
      {
        value: "",
        label: defLabel,
        desc: defLevel ? `跟随默认 (${defLevel})` : "跟随引擎默认配置",
      },
      ...activeThinkingLevels.map((lv) => ({
        value: lv,
        label: `${THINKING_META[lv]?.label || lv} (${lv})`,
        desc: THINKING_META[lv]?.desc || lv,
      })),
    ];
  }, [activeThinkingLevels, activeWorkerInfo]);

  const activeModelTriggerLabel = useMemo(() => {
    const cur = activeSession?.active_worker?.model || "";
    if (cur) {
      const matched = (activeWorkerInfo?.models ?? []).find((m) => m.id === cur);
      return matched?.label || shortModelLabel(cur);
    }
    return activeWorkerInfo?.default_model
      ? shortModelLabel(activeWorkerInfo.default_model)
      : "默认模型";
  }, [activeSession?.active_worker?.model, activeWorkerInfo]);

  const activeThinkingTriggerLabel = useMemo(() => {
    const cur = activeSession?.active_worker?.thinking_level || "";
    if (cur) {
      return THINKING_META[cur]?.label || cur;
    }
    const defLevel = activeWorkerInfo?.default_thinking;
    return defLevel ? THINKING_META[defLevel]?.label || defLevel : "默认";
  }, [activeSession?.active_worker?.thinking_level, activeWorkerInfo?.default_thinking]);

  const handleUpdateWorkerConfig = useCallback(
    async (model: string, thinkingLevel: string) => {
      if (!selectedSessionId) return;
      const targetSid = selectedSessionId;
      setSessions((prev) =>
        prev.map((s) =>
          s.id === targetSid
            ? {
                ...s,
                active_worker: {
                  ...s.active_worker,
                  model,
                  thinking_level: thinkingLevel,
                },
              }
            : s
        )
      );
      setSuperOverview((prev) =>
        prev?.session?.id === targetSid
          ? {
              ...prev,
              session: {
                ...prev.session,
                active_worker: {
                  ...prev.session.active_worker,
                  model,
                  thinking_level: thinkingLevel,
                },
              },
            }
          : prev
      );
      try {
        const updated = await apiFetch<Session>(
          `/api/v1/sessions/${encodeURIComponent(targetSid)}/config`,
          {
            method: "PATCH",
            body: JSON.stringify({ model, thinking_level: thinkingLevel }),
          }
        );
        setSessions((prev) =>
          prev.map((s) => (s.id === updated.id ? updated : s))
        );
        setSuperOverview((prev) =>
          prev?.session?.id === updated.id ? { ...prev, session: updated } : prev
        );
      } catch (err) {
        await refreshSessions();
        flashToast(
          err instanceof Error ? err.message : "更新模型或思考强度失败"
        );
      }
    },
    [selectedSessionId, refreshSessions, flashToast]
  );

  const handlePatchSession = useCallback(
    async (id: string, patch: SessionPatch) => {
      const updated = await api.patchSession(id, patch);
      // Only the list response includes inferred categories and tags.
      if (patch.pinned !== undefined) {
        setSessions((prev) =>
          prev.map((item) => item.id === id ? { ...item, pinned: updated.pinned } : item)
        );
        flashToast(updated.pinned ? "对话已置顶" : "已取消置顶");
        return;
      }
      setSessions((prev) =>
        prev.map((item) => (item.id === id ? updated : item))
      );
      if (patch.archived) {
        flashToast("会话已归档");
      } else if (patch.archived === false) {
        flashToast("会话已从归档恢复");
      } else if (patch.category) {
        flashToast("会话分类已更新");
      }
    },
    [flashToast]
  );

  const handleRefreshSidebarData = useCallback(
    async (opts?: { notify?: boolean }) => {
      try {
        await Promise.all([
          refreshSessions({ throwOnError: Boolean(opts?.notify) }),
          refreshProjects(),
          refreshSuperOverview(),
          refreshNodes(),
        ]);
        if (opts?.notify) {
          flashToast("已刷新会话列表");
        }
      } catch {
        if (opts?.notify) {
          flashToast("刷新会话列表失败，请稍后重试");
        }
      }
    },
    [refreshSessions, refreshProjects, refreshSuperOverview, refreshNodes, flashToast]
  );

  const sidebarCommonProps = {
    sessions,
    totalSessionsCount,
    hasMoreSessions: hasMoreSessions && !loadAllSessions,
    loadingAllSessions,
    onLoadAllSessions: () => void handleLoadAllSessions(),
    projects,
    nodes,
    superOverview,
    selectedSessionId,
    selectedProjectId,
    activeTurnRunning: turnRunning,
    creatingSession,
    onSelectSession: handleSelectSession,
    onSelectProject: setSelectedProjectId,
    onOpenSuper: () => void handleOpenSuper(),
    onNewSession: (pid: string) => void handleNewSession(pid),
    onNewProject: () => {
      setMobileSheet(null);
      setShowProjectModal(true);
    },
    onEditProject: (pid: string) => {
      setEditingProjectId(pid);
      setMobileSheet(null);
      if (rightDrawer !== "project") setRightDrawer("project");
    },
    onDeleteSession: handleDeleteSession,
    onForkSession: async (id: string) => {
      await handleForkSession(id);
    },
    onPatchSession: handlePatchSession,
    onRefreshSessions: handleRefreshSidebarData,
  };

  return (
    <div
      className={`ax-workspace ${sidebarCollapsed ? "is-sidebar-collapsed" : ""} ${
        rightDrawer && rightDrawer !== "terminal" ? "has-right-drawer" : ""
      }`}
    >
      {/* Desktop Collapsible Virtualized Sidebar */}
      <SessionSidebar {...sidebarCommonProps} />

      {/* Main Stage */}
      <section className="ax-stage" aria-label="对话工作台">
        {activeSession ? (
          <>
            {/* Zero-Collision Adaptive Stage Header */}
            <header className={`ax-stage-header${renamingTitle ? " is-renaming" : ""}`}>
              <div className="ax-stage-header-left">
                {/* Desktop Sidebar Collapse/Expand Toggle */}
                <button
                  type="button"
                  className="ax-icon-btn ax-sidebar-toggle-desktop"
                  onClick={toggleSidebarCollapsed}
                  aria-expanded={!sidebarCollapsed}
                  aria-label={sidebarCollapsed ? "展开会话侧栏" : "收起会话侧栏"}
                  title={sidebarCollapsed ? "展开会话侧栏 (⌘\\)" : "收起会话侧栏 (⌘\\)"}
                >
                  {sidebarCollapsed ? <PanelLeftOpen size={17} /> : <PanelLeftClose size={17} />}
                </button>

                {/* Tablet & Mobile Session Drawer Trigger */}
                <button
                  type="button"
                  className="ax-icon-btn ax-sidebar-toggle-drawer"
                  onClick={() => setMobileSheet("sessions")}
                  aria-label="打开会话列表"
                  title="会话与项目列表"
                >
                  <Menu size={18} />
                </button>

                {renamingTitle ? (
                  <div className="ax-stage-rename-row">
                    <input
                      type="text"
                      className="ax-input ax-stage-title-input"
                      value={renameDraft}
                      onChange={(e) => setRenameDraft(e.target.value)}
                      autoFocus
                      disabled={savingRename}
                      onKeyDown={(e) => {
                        if (e.key === "Enter") {
                          e.preventDefault();
                          void handleSaveRename();
                        } else if (e.key === "Escape") {
                          e.preventDefault();
                          setRenamingTitle(false);
                        }
                      }}
                    />
                    <button
                      type="button"
                      className="ax-btn ax-btn-primary ax-btn-sm"
                      disabled={savingRename || !renameDraft.trim()}
                      onClick={() => void handleSaveRename()}
                      aria-label="保存标题"
                    >
                      {savingRename ? (
                        <Loader2 size={12} className="spin" />
                      ) : (
                        <Check size={12} />
                      )}
                    </button>
                    <button
                      type="button"
                      className="ax-icon-btn"
                      style={{ width: 28, height: 28 }}
                      disabled={savingRename}
                      onClick={() => setRenamingTitle(false)}
                      aria-label="取消重命名"
                    >
                      <X size={13} />
                    </button>
                  </div>
                ) : (
                  <div className="ax-stage-identity">
                    <div className="ax-stage-title-stack">
                      <div className="ax-stage-title-row">
                        <button
                          type="button"
                          className="ax-stage-title"
                          title={`${activeSession.title || activeSession.id}（点击重命名）`}
                          onClick={() => {
                            setRenameDraft(activeSession.title || "");
                            setRenamingTitle(true);
                          }}
                        >
                          {activeSession.title || activeSession.id}
                        </button>

                        <span className="ax-stage-badges">
                          <span className="ax-hide-mobile">
                            <ComplianceBadge tier={activeEngineTier} compact />
                          </span>
                          {!isSuperSession && (
                            <span className="ax-hide-compact">
                              <DeviceBadge
                                nodeId={activeSession.node_id}
                                label={activeNodeLabel}
                              />
                            </span>
                          )}
                        </span>

                        {activeSession.parent_session_id && (
                          <button
                            type="button"
                            className="ax-btn ax-btn-sm ax-hide-mobile"
                            style={{ padding: "1px 7px", fontSize: 11, flexShrink: 0 }}
                            onClick={() =>
                              setSelectedSessionId(activeSession.parent_session_id!)
                            }
                            title="返回主会话"
                          >
                            ↩ 主会话
                          </button>
                        )}

                        {activeSession.forked_from_session_id && (
                          <button
                            type="button"
                            className="ax-btn ax-btn-sm ax-hide-mobile"
                            style={{ padding: "1px 7px", fontSize: 11, flexShrink: 0, gap: 4 }}
                            onClick={() =>
                              setSelectedSessionId(activeSession.forked_from_session_id!)
                            }
                            title={
                              activeSession.forked_at_seq
                                ? `分叉自会话 ${activeSession.forked_from_session_id} (#${activeSession.forked_at_seq}) · 点击返回原会话`
                                : `分叉自会话 ${activeSession.forked_from_session_id} · 点击返回原会话`
                            }
                          >
                            <GitFork size={11} />
                            <span>原会话</span>
                          </button>
                        )}

                      </div>

                      <div className="ax-stage-subrow">
                        <button
                          type="button"
                          className={`ax-stage-id-pill ${copiedSessionId ? "is-copied" : ""}`}
                          title={`点击复制会话 ID：${activeSession.id}`}
                          aria-label={`复制会话 ID ${activeSession.id}`}
                          onClick={() => void handleCopySessionId(activeSession.id)}
                        >
                          <span className="ax-stage-id-text ax-mono">
                            {activeSession.id}
                          </span>
                          {copiedSessionId ? (
                            <Check size={10} className="ax-stage-id-icon" />
                          ) : (
                            <Copy size={10} className="ax-stage-id-icon" />
                          )}
                        </button>

                        {activeSession.branch && (
                          <span
                            className="ax-stage-branch-pill ax-hide-mobile"
                            title={`Git 分支：${activeSession.branch}`}
                          >
                            <GitBranch size={10} />
                            <span className="ax-stage-branch-text">
                              {activeSession.branch}
                            </span>
                          </span>
                        )}
                      </div>
                    </div>
                  </div>
                )}
              </div>

              {/* Right Controls — Progressive Responsive Disclosure (Zero Overlap at Every Viewport) */}
              <div className="ax-stage-header-right">
                <button
                  type="button"
                  className="ax-btn ax-btn-sm ax-engine-trigger"
                  onClick={() => setMobileSheet("engine")}
                  title="切换引擎、模型与思考强度（含合规检查）"
                  aria-label="切换引擎"
                >
                  <span className={`worker-chip micro w-${activeAdapter}`}>
                    {activeAdapter}
                  </span>
                  <span className="ax-engine-trigger-label">
                    {activeModelShort
                      ? `${engineButtonLabel} · ${activeModelShort}`
                      : engineButtonLabel}
                  </span>
                  <ChevronDown size={13} className="ax-engine-trigger-caret" />
                </button>

                {/* Primary Workspace Drawers (Desktop >= 1180px; accessible in Overflow Sheet on smaller viewports) */}
                <div className="ax-drawer-tool-group" role="group" aria-label="工作区面板">
                  <button
                    type="button"
                    className={`ax-icon-btn ${
                      rightDrawer === "files" ? "is-active" : ""
                    }`}
                    onClick={() => {
                      if (rightDrawer === "files") {
                        closeFilePreview();
                      } else {
                        handleOpenFileRef({ path: previewFilePath || "." });
                      }
                    }}
                    title="文件浏览与代码预览"
                    aria-label="文件浏览"
                  >
                    <FileCode2 size={16} />
                  </button>

                  <button
                    type="button"
                    className={`ax-icon-btn ${
                      rightDrawer === "diff" ? "is-active" : ""
                    }`}
                    onClick={() => setRightDrawer("diff")}
                    title="查看工作区代码变更 (Diff)"
                    aria-label="代码变更"
                  >
                    <Code2 size={16} />
                  </button>

                  <button
                    type="button"
                    className={`ax-icon-btn ${
                      rightDrawer === "terminal" ? "is-active" : ""
                    }`}
                    onClick={() => setRightDrawer("terminal")}
                    title="内置系统终端"
                    aria-label="系统终端"
                  >
                    <TerminalSquare size={16} />
                  </button>

                  <button
                    type="button"
                    className={`ax-icon-btn ${
                      rightDrawer === "notebook" ? "is-active" : ""
                    }`}
                    onClick={() => setRightDrawer("notebook")}
                    title="态势板（活跃任务 / 产物 / 定时）"
                    aria-label="态势板"
                  >
                    <BookMarked size={16} />
                  </button>
                </div>

                {/* Quick Fork Session Button (Desktop; also available in More Actions Sheet on all viewports) */}
                <button
                  type="button"
                  className="ax-icon-btn ax-hide-mobile"
                  disabled={forkingSession}
                  onClick={() => void handleForkSession(activeSession.id)}
                  aria-label="分叉当前对话"
                  title="分叉当前对话 (Fork)，基于完整上下文创建独立分支会话"
                >
                  {forkingSession ? (
                    <Loader2 size={16} className="spin" />
                  ) : (
                    <GitFork size={16} />
                  )}
                </button>

                {/* Export Menu on Wide Desktop (>= 1380px) */}
                <div className="ax-hide-laptop">
                  <ExportSessionMenu
                    turnCount={turnNavItems.length}
                    disabled={timeline.length === 0}
                    onExportMarkdown={handleExportMarkdown}
                    onExportPDF={(includeTools) =>
                      void handleExportPDF(includeTools)
                    }
                    onCopyMarkdown={handleCopyAllMarkdown}
                  />
                </div>

                {/* Unified More Actions Button (All viewports: Export, Rename, AI Title, Project, Handover, Refresh, + Drawers on compact screens) */}
                <button
                  type="button"
                  className={`ax-icon-btn ${mobileSheet === "actions" ? "is-active" : ""}`}
                  onClick={() => setMobileSheet("actions")}
                  aria-label="更多操作"
                  title="更多会话操作与工具"
                >
                  <MoreHorizontal size={17} />
                </button>
              </div>
            </header>

            {/* Zone Compliance Guardrail Banner */}
            {showZoneGuard && (
              <ZoneGuardBanner
                result={zoneGuardResult}
                onSwitchRecommended={(eng) =>
                  void handleSwitchWorkerQuick(eng)
                }
                onDismiss={
                  zoneGuardResult?.guard_action !== "block"
                    ? () => setDismissedGuardKey(guardKey)
                    : undefined
                }
              />
            )}

            {/* Pending Decisions Quick Jump Bar */}
            {pendingDecisionsInSession.length > 0 && (
              <div className="pending-decisions-bar">
                <div className="pending-decisions-left">
                  <span className="pending-decisions-title">
                    <Zap size={12} />
                    待决事项 · {pendingDecisionsInSession.length} 项
                  </span>
                  {pendingDecisionsInSession.slice(0, 3).map((b) => (
                    <button
                      key={b.card.id}
                      type="button"
                      className="pending-jump-chip"
                      onClick={() =>
                        document
                          .getElementById(`decision-${b.card.id}`)
                          ?.scrollIntoView({
                            behavior: "smooth",
                            block: "center",
                          })
                      }
                    >
                      {b.card.title || b.card.summary}
                    </button>
                  ))}
                </div>
                <button
                  type="button"
                  className="btn ghost xs"
                  onClick={() => void handleDismissAllDecisions()}
                >
                  一键全清
                </button>
              </div>
            )}

            {/* Always-visible SuperBrain Mode Bar (Desktop + iPad + Mobile) */}
            {isSuperSession && (
              <div className="ax-super-subbar" role="tablist" aria-label="主脑视图">
                <div className="ax-super-subbar-tabs">
                  <button
                    type="button"
                    role="tab"
                    aria-selected={superViewMode === "world"}
                    className={`ax-super-tab ${
                      superViewMode === "world" ? "is-active" : ""
                    }`}
                    onClick={() => {
                      setSuperViewMode("world");
                      setWorldRefreshTick((n) => n + 1);
                    }}
                  >
                    <span>活态势板</span>
                  </button>
                  <button
                    type="button"
                    role="tab"
                    aria-selected={superViewMode === "missions"}
                    className={`ax-super-tab ${
                      superViewMode === "missions" ? "is-active" : ""
                    }`}
                    onClick={() => {
                      setSuperViewMode("missions");
                      void refreshSuperMissions(activeSession.id);
                    }}
                  >
                    <span>事务板</span>
                    {superMissions?.counts?.all ? (
                      <span className="ax-super-tab-count">
                        {superMissions.counts.all}
                      </span>
                    ) : null}
                  </button>
                  <button
                    type="button"
                    role="tab"
                    aria-selected={superViewMode === "raw"}
                    className={`ax-super-tab ${
                      superViewMode === "raw" ? "is-active" : ""
                    }`}
                    onClick={() => setSuperViewMode("raw")}
                  >
                    <span>对话流</span>
                  </button>
                </div>
                {superOverview && superOverview.context_percent > 0 && (
                  <div className="ax-super-subbar-meta">
                    <span className="ax-super-ctx-pill">
                      上下文 {Math.round(superOverview.context_percent)}%
                    </span>
                  </div>
                )}
              </div>
            )}

            {/* Stage Body + Single Mutual-Exclusion Right Drawer */}
            <div className="stage-body">
              {toast && (
                <div
                  className="stage-float-toast"
                  role="status"
                  aria-live="polite"
                >
                  <Check size={13} />
                  <span>{toast}</span>
                </div>
              )}
              {isSuperSession && superViewMode === "world" ? (
                <WorldBoard
                  zone={activeSession.zone}
                  refreshTick={worldRefreshTick}
                  onOpenSession={(sid) => setSelectedSessionId(sid)}
                />
              ) : isSuperSession && superViewMode === "missions" ? (
                <SuperMissionBoard
                  timeline={superMissions}
                  loading={superMissionsLoading}
                  sessionId={activeSession.id}
                  onRefresh={() => void refreshSuperMissions(activeSession.id)}
                  onOpenChildSession={(childId) =>
                    setSelectedSessionId(childId)
                  }
                  onFollowUpMission={(m) => {
                    setFocusedMission(m);
                    setQuotedDecision(null);
                    composerRef.current?.focus();
                  }}
                  onPickDecision={(card, opt) =>
                    void handlePickDecision(card, opt)
                  }
                  onDismissDecision={(card) =>
                    void handleDismissDecision(card)
                  }
                  onQuoteDecision={(card) => {
                    setQuotedDecision(card);
                    setFocusedMission(null);
                    composerRef.current?.focus();
                  }}
                  onOpenFile={handleOpenFileRef}
                  onRunCommand={handleRunCommandInTerminal}
                />
              ) : (
                <div className="messages-pane">
                  {turnNavItems.length >= 2 && (
                    <ConversationTurnRail
                      sessionTitle={activeSession.title || activeSession.id}
                      turns={turnNavItems}
                      activeTurnKey={activeTurnKey}
                      onJumpToTurn={(key, seq) => void handleJumpToTurn(key, seq)}
                      onJumpToLatest={() => void handleJumpToBottom()}
                    />
                  )}

                  <div
                    ref={messagesScrollRef}
                    onScroll={handleMessagesScroll}
                    onWheel={() => {
                      initialSnappingUntilRef.current = 0;
                    }}
                    onTouchStart={() => {
                      initialSnappingUntilRef.current = 0;
                    }}
                    className={`messages-scroll ${
                      turnNavItems.length >= 2 ? "has-turn-rail" : ""
                    }`}
                  >
                    <div ref={messagesInnerRef} className="messages-inner">
                      {hasMoreBefore && (
                        <div className="history-load-banner">
                          <button
                            type="button"
                            className="history-load-btn"
                            disabled={loadingOlder}
                            onClick={() => void handleLoadOlderEvents()}
                          >
                            {loadingOlder ? (
                              <>
                                <Loader2 size={13} className="spin" />
                                <span>正在加载更早历史…</span>
                              </>
                            ) : (
                              <span>↑ 加载更早的对话历史</span>
                            )}
                          </button>
                        </div>
                      )}

                      {timeline.length === 0 && (
                        <div className="chat-welcome">
                          <AxonLogo size={36} className="welcome-logo" />
                          {isSuperSession ? (
                            <>
                              <h3>⚡ 中枢主脑 · Axon Core 已就绪</h3>
                              <p>
                                直接下达复合目标：主脑会自动并行调度专家编队与跨机算力节点，并将结论收敛为结构化决策卡。
                              </p>
                            </>
                          ) : (
                            <>
                              <h3>
                                会话已就绪（{WORKER_CN[activeAdapter] || activeAdapter}）
                              </h3>
                              <p>
                                直接提问或派发编码任务；点击顶部引擎胶囊随时切换合规引擎或推理档位，上下文自动交接。
                              </p>
                            </>
                          )}
                        </div>
                      )}

                      {timeline.map((block, idx) => {
                        if (block.kind === "user") {
                          const isEditing = editingBlockKey === block.key;
                          const isCopied = copiedBlockKey === block.key;
                          return (
                            <div
                              key={block.key}
                              ref={(el) => handleRegisterTurnNode(block.key, el)}
                              className="bubble-row user"
                            >
                              <div
                                className={`user-bubble ${
                                  highlightedTurnKey === block.key
                                    ? "turn-jump-flash"
                                    : ""
                                } ${isEditing ? "is-editing" : ""}`}
                              >
                                <div className="bubble-meta">
                                  <span className="bubble-meta-label">
                                    你 · {block.surface}
                                    {block.timestamp && (
                                      <span className="bubble-meta-time">
                                        {" "}
                                        ·{" "}
                                        {new Date(
                                          block.timestamp
                                        ).toLocaleTimeString("zh-CN", {
                                          hour: "2-digit",
                                          minute: "2-digit",
                                          hour12: false,
                                        })}
                                      </span>
                                    )}
                                    {block.edited && (
                                      <span className="msg-edited-tag">
                                        已编辑
                                      </span>
                                    )}
                                  </span>
                                  {!isEditing && (
                                    <div className="msg-action-bar">
                                      <button
                                        type="button"
                                        className={`msg-action-btn ${
                                          isCopied ? "is-copied" : ""
                                        }`}
                                        onClick={() =>
                                          void handleCopyBlock(
                                            block.key,
                                            block.text
                                          )
                                        }
                                        title="复制消息内容"
                                      >
                                        {isCopied ? (
                                          <Check size={12} />
                                        ) : (
                                          <Copy size={12} />
                                        )}
                                        <span>
                                          {isCopied ? "已复制" : "复制"}
                                        </span>
                                      </button>
                                      {/* Edit button strictly on USER messages only */}
                                      <button
                                        type="button"
                                        className="msg-action-btn"
                                        onClick={() => {
                                          setEditingBlockKey(block.key);
                                          setEditingDraft(block.text);
                                          setEditError("");
                                        }}
                                        title="编辑消息内容（支持仅保存或重新发送）"
                                      >
                                        <Pencil size={12} />
                                        <span>编辑</span>
                                      </button>
                                      <button
                                        type="button"
                                        className="msg-action-btn"
                                        disabled={forkingSession}
                                        onClick={() =>
                                          void handleForkSession(
                                            activeSession.id,
                                            { up_to_seq: block.seq }
                                          )
                                        }
                                        title="从这条消息处分叉出新对话"
                                      >
                                        <GitFork size={12} />
                                        <span>分叉</span>
                                      </button>
                                    </div>
                                  )}
                                </div>

                                {block.attachments &&
                                  block.attachments.length > 0 && (
                                    <div className="user-attachments">
                                      {block.attachments.map((att) =>
                                        att.kind === "image" ? (
                                          <button
                                            key={att.id || att.path}
                                            type="button"
                                            className="user-att-img-btn"
                                            title={`${att.name} (${formatAttachmentSize(att.size)}) · 点击查看大图`}
                                            onClick={() =>
                                              handleOpenFileRef({
                                                path: att.path,
                                              })
                                            }
                                          >
                                            <img
                                              src={buildSessionMediaUrl(
                                                activeSession.id,
                                                att.path
                                              )}
                                              alt={att.name}
                                              className="user-att-img"
                                              loading="lazy"
                                            />
                                            <span className="user-att-img-name">
                                              {att.name}
                                            </span>
                                          </button>
                                        ) : (
                                          <button
                                            key={att.id || att.path}
                                            type="button"
                                            className="user-att-file"
                                            title={`${att.path} · 点击预览文件`}
                                            onClick={() =>
                                              handleOpenFileRef({
                                                path: att.path,
                                              })
                                            }
                                          >
                                            {att.kind === "video" ? (
                                              <Film size={13} />
                                            ) : att.kind === "audio" ? (
                                              <Music size={13} />
                                            ) : (
                                              <FileText size={13} />
                                            )}
                                            <span className="user-att-file-name">
                                              {att.name}
                                            </span>
                                            {att.size > 0 && (
                                              <span className="user-att-file-size">
                                                {formatAttachmentSize(att.size)}
                                              </span>
                                            )}
                                          </button>
                                        )
                                      )}
                                    </div>
                                  )}

                                {isEditing ? (
                                  <div className="msg-inline-editor">
                                    <textarea
                                      className="msg-edit-textarea"
                                      value={editingDraft}
                                      onChange={(e) =>
                                        setEditingDraft(e.target.value)
                                      }
                                      rows={Math.min(
                                        12,
                                        Math.max(
                                          3,
                                          editingDraft.split("\n").length + 1
                                        )
                                      )}
                                      autoFocus
                                      onKeyDown={(e) => {
                                        if (e.key === "Escape") {
                                          e.preventDefault();
                                          if (!savingEdit) {
                                            setEditingBlockKey("");
                                            setEditingDraft("");
                                            setEditError("");
                                          }
                                        } else if (
                                          e.key === "Enter" &&
                                          (e.metaKey || e.ctrlKey)
                                        ) {
                                          e.preventDefault();
                                          void handleSaveEditUserMessage(
                                            block,
                                            false
                                          );
                                        }
                                      }}
                                    />
                                    {editError && (
                                      <div className="msg-edit-error">
                                        {editError}
                                      </div>
                                    )}
                                    <div className="msg-edit-footer">
                                      <span className="msg-edit-hint">
                                        ⌘/Ctrl + Enter 保存 · Esc 取消
                                      </span>
                                      <div className="msg-edit-btns">
                                        <button
                                          type="button"
                                          className="btn ghost xs"
                                          disabled={savingEdit}
                                          onClick={() => {
                                            setEditingBlockKey("");
                                            setEditingDraft("");
                                            setEditError("");
                                          }}
                                        >
                                          取消
                                        </button>
                                        <button
                                          type="button"
                                          className="btn ghost xs"
                                          disabled={savingEdit}
                                          onClick={() =>
                                            void handleSaveEditUserMessage(
                                              block,
                                              false
                                            )
                                          }
                                        >
                                          {savingEdit ? (
                                            <Loader2
                                              size={12}
                                              className="spin"
                                            />
                                          ) : (
                                            <Check size={12} />
                                          )}
                                          仅保存
                                        </button>
                                        <button
                                          type="button"
                                          className="btn primary xs"
                                          disabled={
                                            savingEdit || !editingDraft.trim()
                                          }
                                          onClick={() =>
                                            void handleSaveEditUserMessage(
                                              block,
                                              true
                                            )
                                          }
                                        >
                                          <Send size={12} />
                                          保存并重发
                                        </button>
                                      </div>
                                    </div>
                                  </div>
                                ) : (
                                  block.text && (
                                    <div className="user-text">
                                      {block.text}
                                    </div>
                                  )
                                )}
                              </div>
                            </div>
                          );
                        }

                        if (block.kind === "agent") {
                          return (
                            <AgentMessageRow
                              key={block.key}
                              block={block}
                              sessionId={activeSession.id}
                              workerLabel={
                                WORKER_CN[block.worker] || block.worker
                              }
                              isCopied={copiedBlockKey === block.key}
                              isHighlighted={highlightedTurnKey === block.key}
                              isStreamingLast={
                                !hasMoreAfter &&
                                turnRunning &&
                                idx === timeline.length - 1
                              }
                              forkingSession={forkingSession}
                              onRegisterRef={handleRegisterTurnNode}
                              onCopy={(k, text) => void handleCopyBlock(k, text)}
                              onFork={handleForkAtSeq}
                              onOpenFile={handleOpenFileRef}
                              onRunCommand={handleRunCommandInTerminal}
                            />
                          );
                        }

                        if (block.kind === "tools") {
                          return (
                            <div key={block.key} className="bubble-row tools">
                              <ToolCallGroup
                                items={block.items}
                                isLiveGroup={
                                  turnRunning && idx === timeline.length - 1
                                }
                                onOpenFile={handleOpenFileRef}
                                onRunCommand={handleRunCommandInTerminal}
                                renderSubagent={renderAttachedSubagent}
                              />
                            </div>
                          );
                        }

                        if (block.kind === "subagent") {
                          return (
                            <div key={block.key} className="bubble-row subagent">
                              <SubagentStepCard
                                sessionId={activeSession.id}
                                run={block.run}
                                onOpenInspector={handleOpenSubagentInspector}
                                onOpenChildSession={handleOpenChildSession}
                                onOpenFile={handleOpenFileRef}
                                onRunCommand={handleRunCommandInTerminal}
                              />
                            </div>
                          );
                        }

                        if (block.kind === "media") {
                          return (
                            <div key={block.key} className="bubble-row media">
                              <MediaBlock
                                sessionId={activeSession.id}
                                kind={block.mediaKind}
                                path={block.path}
                                title={block.title}
                                prompt={block.prompt}
                                worker={block.worker}
                              />
                            </div>
                          );
                        }

                        if (block.kind === "decision") {
                          return (
                            <div
                              key={block.key}
                              className="bubble-row decision"
                            >
                              <DecisionCardView
                                card={block.card}
                                onPick={handlePickDecision}
                                onQuote={(c) => {
                                  setQuotedDecision(c);
                                  composerRef.current?.focus();
                                }}
                                onDismiss={handleDismissDecision}
                              />
                            </div>
                          );
                        }

                        if (block.kind === "question") {
                          return (
                            <div
                              key={block.key}
                              className="bubble-row question"
                            >
                              <AskQuestionCard
                                questions={block.questions}
                                answered={block.answered}
                                answerText={block.answerText}
                                turnRunning={turnRunning}
                                onSubmit={handleSubmitQuestionAnswer}
                              />
                            </div>
                          );
                        }

                        if (block.kind === "switch") {
                          return (
                            <div key={block.key} className="switch-divider">
                              <span>
                                已切换引擎：
                                {WORKER_CN[block.from] || block.from} →{" "}
                                {WORKER_CN[block.to] || block.to}
                                （已自动携带交接上下文）
                              </span>
                            </div>
                          );
                        }

                        if (block.childSessionId) {
                          const targetChildId = block.childSessionId;
                          return (
                            <div
                              key={block.key}
                              className="notice-line is-delegation"
                            >
                              <div className="notice-delegation-body">
                                {block.text}
                              </div>
                              <button
                                type="button"
                                className="notice-jump-btn"
                                onClick={() => setSelectedSessionId(targetChildId)}
                                title={`切换到子会话 ${targetChildId}`}
                              >
                                <span>查看子会话 →</span>
                              </button>
                            </div>
                          );
                        }

                        return (
                          <div key={block.key} className="notice-line">
                            {block.text}
                          </div>
                        );
                      })}

                      {hasMoreAfter && (
                        <div className="history-load-banner is-tail-banner">
                          <button
                            type="button"
                            className="history-load-btn is-primary"
                            disabled={jumpingHistory}
                            onClick={() => void handleJumpToBottom()}
                          >
                            {jumpingHistory ? (
                              <>
                                <Loader2 size={13} className="spin" />
                                <span>正在切回最新尾部…</span>
                              </>
                            ) : (
                              <>
                                <ArrowDown size={13} />
                                <span>
                                  正在查看历史片段 · 回到最新尾部
                                  {unseenLiveCount > 0
                                    ? ` (+${unseenLiveCount})`
                                    : ""}
                                </span>
                              </>
                            )}
                          </button>
                        </div>
                      )}

                      {!hasMoreAfter && turnRunning && (
                        <div
                          className={`live-status-card ${
                            runtime.stalled ? "is-stalled" : ""
                          }`}
                          role="status"
                          aria-live="polite"
                        >
                          <div className="live-status-left">
                            {runtime.stalled ? (
                              <AlertTriangle
                                size={15}
                                className="live-status-stall-icon"
                              />
                            ) : (
                              <Loader2
                                size={15}
                                className="live-status-spinner spin"
                              />
                            )}
                            <div className="live-status-text">
                              <div className="live-status-title">
                                <strong>
                                  {WORKER_CN[activeAdapter] || activeAdapter}
                                </strong>
                                <span>
                                  {runtime.stalled
                                    ? runtime.stall_diagnosis ||
                                      `静默已超 ${Math.max(1, Math.floor((runtime.silent_sec ?? 0) / 60))} 分钟，疑似卡住`
                                    : runtime.phase === "tool_running"
                                    ? "正在执行工具..."
                                    : runtime.phase === "responding"
                                    ? "正在输出最终回复..."
                                    : "正在深度思考与整理回复..."}
                                </span>
                              </div>
                              {runtime.active_tool && (
                                <code className="live-status-tool">
                                  {runtime.active_tool}
                                </code>
                              )}
                            </div>
                          </div>
                          <div className="live-status-right">
                            <ElapsedTimer
                              startedAt={runtime.started_at}
                              prefix="已运行 "
                              className="live-elapsed"
                            />
                            {runtime.stalled && (
                              <button
                                type="button"
                                className="btn primary xs"
                                disabled={retryingStalled || stopping}
                                onClick={() => void handleRetryStalled()}
                              >
                                {retryingStalled ? (
                                  <Loader2 size={11} className="spin" />
                                ) : (
                                  <RotateCcw size={11} />
                                )}
                                <span>
                                  {retryingStalled ? "续跑中" : "停止并续跑"}
                                </span>
                              </button>
                            )}
                            <button
                              type="button"
                              className="btn stop-btn xs"
                              disabled={stopping || retryingStalled}
                              onClick={() => void handleCancelTurn()}
                            >
                              <Square size={11} />
                              <span>{stopping ? "停止中" : "停止"}</span>
                            </button>
                          </div>
                        </div>
                      )}

                      <div ref={bottomRef} />
                    </div>
                  </div>

                  {/* Floating Navigation Dock: Mobile/Compact Time Capsule + Jump-to-Bottom Pill */}
                  {(turnNavItems.length >= 2 || !isNearBottom || hasMoreAfter) && (
                    <div className="messages-float-dock" role="group" aria-label="快捷定位">
                      {turnNavItems.length >= 2 && (
                        <button
                          type="button"
                          className="float-dock-pill mobile-capsule-trigger"
                          onClick={() => setMobileTurnsOpen(true)}
                          title={`打开时间胶囊（第 ${activeTurnOrder} / ${turnNavItems.length} 轮）`}
                          aria-label={`打开时间胶囊，当前第 ${activeTurnOrder} 轮，共 ${turnNavItems.length} 轮`}
                        >
                          <ListTree size={14} />
                          <span>
                            {activeTurnOrder}/{turnNavItems.length}
                          </span>
                        </button>
                      )}

                      {(!isNearBottom || hasMoreAfter) && (
                        <button
                          type="button"
                          className={`float-dock-pill jump-bottom-pill ${
                            hasMoreAfter || unseenLiveCount > 0 ? "is-accent" : ""
                          }`}
                          disabled={jumpingHistory}
                          onClick={() => void handleJumpToBottom()}
                          title={hasMoreAfter ? "回到最新消息尾部" : "回到底部"}
                          aria-label={hasMoreAfter ? "回到最新消息尾部" : "回到底部"}
                        >
                          {jumpingHistory ? (
                            <Loader2 size={14} className="spin" />
                          ) : (
                            <ArrowDown size={14} />
                          )}
                          <span>
                            {hasMoreAfter
                              ? unseenLiveCount > 0
                                ? `最新 +${unseenLiveCount}`
                                : "回到最新"
                              : turnRunning
                              ? "跟随输出"
                              : "回到底部"}
                          </span>
                          {turnRunning && <span className="jump-bottom-live-dot" />}
                        </button>
                      )}
                    </div>
                  )}
                </div>
              )}

              {/* Single Mutual-Exclusion Right Drawer Union */}
              {rightDrawer === "files" && (
                <FilePreviewDrawer
                  sessionId={activeSession.id}
                  target={activeFileTarget}
                  onNavigate={(next) => handleOpenFileRef(next)}
                  onClose={closeFilePreview}
                />
              )}

              {rightDrawer === "subagent" && activeInspectedSubagent && (
                <SubagentInspectorDrawer
                  sessionId={activeSession.id}
                  run={activeInspectedSubagent}
                  onClose={handleCloseSubagentInspector}
                  onSelectSubagent={handleOpenSubagentInspector}
                  onOpenChildSession={handleOpenChildSession}
                  onOpenFile={handleOpenFileRef}
                  onRunCommand={handleRunCommandInTerminal}
                />
              )}

              {rightDrawer === "diff" &&
                (() => {
                  const repos =
                    diff?.repos && diff.repos.length > 0 ? diff.repos : null;
                  const safeIdx = repos
                    ? Math.min(activeDiffRepoIdx, repos.length - 1)
                    : 0;
                  const activeRepo = repos ? repos[safeIdx] : null;
                  const viewBranch = activeRepo
                    ? activeRepo.branch
                    : diff?.branch;
                  const viewStatus = activeRepo
                    ? activeRepo.status
                    : diff?.status || "";
                  const viewDiff = activeRepo
                    ? activeRepo.diff
                    : diff?.diff || "";
                  const isClean = !viewStatus && !viewDiff;

                  return (
                    <aside className="ax-right-drawer" aria-label="代码变更">
                      <div className="diff-head">
                        <span>
                          工作区代码变更
                          {repos && repos.length > 1
                            ? ` · ${repos.length} 仓`
                            : viewBranch
                            ? ` (${viewBranch})`
                            : ""}
                        </span>
                        <div style={{ display: "flex", gap: 4 }}>
                          <button
                            type="button"
                            className="ax-icon-btn"
                            style={{ width: 28, height: 28 }}
                            disabled={diffLoading}
                            onClick={() => void refreshDiff(activeSession.id)}
                            title="刷新变更"
                            aria-label="刷新变更"
                          >
                            <RefreshCw
                              size={13}
                              className={diffLoading ? "spin" : undefined}
                            />
                          </button>
                          <button
                            type="button"
                            className="ax-icon-btn"
                            style={{ width: 28, height: 28 }}
                            onClick={() => setRightDrawer(null)}
                            title="关闭"
                            aria-label="关闭代码变更"
                          >
                            <X size={14} />
                          </button>
                        </div>
                      </div>

                      {repos && repos.length > 1 && (
                        <div className="diff-repo-tabs" role="tablist">
                          {repos.map((rp, idx) => {
                            const changedLines = rp.status
                              ? rp.status.split("\n").filter(Boolean).length
                              : 0;
                            return (
                              <button
                                key={rp.workdir || idx}
                                type="button"
                                role="tab"
                                aria-selected={idx === safeIdx}
                                className={`diff-repo-tab ${
                                  idx === safeIdx ? "active" : ""
                                }`}
                                onClick={() => setActiveDiffRepoIdx(idx)}
                              >
                                <span className="diff-repo-name">
                                  {rp.name || `仓库 ${idx + 1}`}
                                </span>
                                {changedLines > 0 && (
                                  <span className="diff-repo-count">
                                    {changedLines}
                                  </span>
                                )}
                              </button>
                            );
                          })}
                        </div>
                      )}

                      {diffLoading && !diff ? (
                        <div className="diff-empty">
                          <Loader2 size={15} className="spin" /> 正在加载变更...
                        </div>
                      ) : !diff || isClean ? (
                        <div className="diff-empty">
                          {activeRepo && !activeRepo.is_git
                            ? "该挂载目录不是 Git 仓库。"
                            : "当前工作区干净，暂无未提交代码变更。"}
                        </div>
                      ) : (
                        <div style={{ flex: 1, overflowY: "auto" }}>
                          {viewStatus && (
                            <pre className="diff-status">{viewStatus}</pre>
                          )}
                          {viewDiff && (
                            <div className="diff-lines">
                              {viewDiff.split("\n").map((line, i) => {
                                const cls =
                                  line.startsWith("+") &&
                                  !line.startsWith("+++")
                                    ? "add"
                                    : line.startsWith("-") &&
                                      !line.startsWith("---")
                                    ? "del"
                                    : line.startsWith("@@")
                                    ? "hunk"
                                    : "";
                                return (
                                  <div key={i} className={`diff-line ${cls}`}>
                                    {line || " "}
                                  </div>
                                );
                              })}
                            </div>
                          )}
                        </div>
                      )}
                    </aside>
                  );
                })()}

              {rightDrawer === "project" && drawerProject && (
                <ProjectDrawer
                  project={drawerProject}
                  workers={workers}
                  onClose={() => setRightDrawer(null)}
                  onSaved={(updated) => {
                    setProjects((prev) =>
                      prev.map((p) => (p.id === updated.id ? updated : p))
                    );
                  }}
                  onDeleted={(deletedId) => {
                    setProjects((prev) =>
                      prev.filter((p) => p.id !== deletedId)
                    );
                    setSessions((prev) =>
                      prev.map((s) =>
                        s.project_id === deletedId
                          ? { ...s, project_id: "" }
                          : s
                      )
                    );
                    if (selectedProjectId === deletedId) {
                      setSelectedProjectId("");
                    }
                    setRightDrawer(null);
                  }}
                />
              )}

              {rightDrawer === "notebook" && (
                <NotebookDrawer
                  open={true}
                  nowMs={Date.now()}
                  selectedSessionId={selectedSessionId}
                  workerNames={WORKER_CN}
                  onClose={() => setRightDrawer(null)}
                  onOpenSearch={() => setCommandPaletteOpen(true)}
                  onSelectSession={(sid) => {
                    setSelectedSessionId(sid);
                    setRightDrawer(null);
                  }}
                  onOpenDeliverable={handleOpenDeliverable}
                  onOpenInbox={handleOpenInboxFromNotebook}
                  onOpenSchedules={handleOpenSchedulesFromNotebook}
                />
              )}
            </div>

            {/* Integrated Terminal (mutually exclusive via rightDrawer === "terminal") */}
            {rightDrawer === "terminal" && (
              <TerminalPanel
                sessionId={activeSession.id}
                theme={normalizeThemeId(theme)}
                pendingCommand={
                  pendingTermCmd && pendingTermCmd.sessionId === activeSession.id
                    ? pendingTermCmd.command
                    : null
                }
                onCommandConsumed={() => setPendingTermCmd(null)}
                onClose={() => {
                  setPendingTermCmd(null);
                  setRightDrawer(null);
                }}
              />
            )}

            {/* Thumb-Zone Composer + BTW Queued Prompts Strip */}
            <footer className="composer-wrap">
              {/* BTW Queued Prompts */}
              {runtime.queue.length > 0 && (
                <div className="queue-tray">
                  <div className="queue-tray-head">
                    <span className="queue-tray-title">
                      <ListPlus size={13} />
                      <span>待执行队列 · {runtime.queue.length} 条</span>
                    </span>
                    <span className="queue-tray-hint">
                      当前完成后按序执行，也可随时插队
                    </span>
                  </div>
                  <div className="queue-tray-list">
                    {runtime.queue.map((q, i) => (
                      <div key={q.id} className="queue-item">
                        <span className="queue-idx">#{i + 1}</span>
                        <span className="queue-text" title={q.text}>
                          {q.text}
                        </span>
                        <div className="queue-item-actions">
                          <button
                            type="button"
                            className="btn ghost xs"
                            title="立即打断当前任务并执行此条指令"
                            onClick={() => void handlePromoteQueued(q.id)}
                          >
                            <Zap size={11} />
                            <span>⚡ 插队</span>
                          </button>
                          <button
                            type="button"
                            className="icon-btn queue-del-btn"
                            title="移出队列"
                            aria-label="移出队列"
                            onClick={() => void handleRemoveQueued(q.id)}
                          >
                            <X size={13} />
                          </button>
                        </div>
                      </div>
                    ))}
                  </div>
                </div>
              )}

              {focusedMission && (
                <div className="quote-decision-bar is-mission">
                  <span className="quote-decision-label">
                    📌 续跟事务：<strong>{focusedMission.title}</strong>
                  </span>
                  <button
                    type="button"
                    className="icon-btn xs"
                    onClick={() => setFocusedMission(null)}
                    aria-label="取消事务绑定"
                  >
                    <X size={13} />
                  </button>
                </div>
              )}

              {quotedDecision && (
                <div className="quote-decision-bar">
                  <span className="quote-decision-label">
                    ↩ 引用决策卡：
                    <strong>
                      {quotedDecision.title ||
                        quotedDecision.summary.slice(0, 36)}
                    </strong>
                  </span>
                  <button
                    type="button"
                    className="icon-btn xs"
                    onClick={() => setQuotedDecision(null)}
                    aria-label="取消引用"
                  >
                    <X size={13} />
                  </button>
                </div>
              )}

              <div
                className={`composer-box ${turnRunning ? "is-busy" : ""} ${
                  composerDragOver ? "drag-over" : ""
                }`}
                onDragOver={(e) => {
                  if (e.dataTransfer?.types?.includes("Files")) {
                    e.preventDefault();
                    e.dataTransfer.dropEffect = "copy";
                    if (!composerDragOver) setComposerDragOver(true);
                  }
                }}
                onDragLeave={(e) => {
                  if (!e.currentTarget.contains(e.relatedTarget as Node)) {
                    setComposerDragOver(false);
                  }
                }}
                onDrop={(e) => {
                  if (e.dataTransfer?.files && e.dataTransfer.files.length > 0) {
                    e.preventDefault();
                    setComposerDragOver(false);
                    void uploadAttachmentFiles(e.dataTransfer.files);
                  } else {
                    setComposerDragOver(false);
                  }
                }}
              >
                {composerDragOver && (
                  <div className="composer-drop-hint">
                    <Upload size={14} />
                    <span>松开以上传图片或文件附件</span>
                  </div>
                )}

                {/* Pending Attachments Strip */}
                {(pendingAttachments.length > 0 ||
                  uploadingAttachments ||
                  attachmentError) && (
                  <div className="composer-attachments">
                    {pendingAttachments.map((att) => (
                      <div
                        key={att.id}
                        className={`composer-att-chip ${
                          att.kind === "image" ? "is-image" : ""
                        }`}
                      >
                        {att.kind === "image" ? (
                          <button
                            type="button"
                            className="composer-att-thumb-btn"
                            title={`预览 ${att.name}`}
                            onClick={() =>
                              handleOpenFileRef({ path: att.path })
                            }
                          >
                            <img
                              src={buildSessionMediaUrl(
                                activeSession.id,
                                att.path
                              )}
                              alt={att.name}
                              className="composer-att-thumb"
                            />
                          </button>
                        ) : (
                          <span className="composer-att-icon">
                            {att.kind === "video" ? (
                              <Film size={13} />
                            ) : att.kind === "audio" ? (
                              <Music size={13} />
                            ) : (
                              <FileText size={13} />
                            )}
                          </span>
                        )}
                        <div className="composer-att-meta">
                          <span className="composer-att-name" title={att.name}>
                            {att.name}
                          </span>
                          {att.size > 0 && (
                            <span className="composer-att-size">
                              {formatAttachmentSize(att.size)}
                            </span>
                          )}
                        </div>
                        <button
                          type="button"
                          className="composer-att-remove"
                          title="移除附件"
                          aria-label={`移除附件 ${att.name}`}
                          onClick={() =>
                            setPendingAttachments((prev) =>
                              prev.filter((item) => item.id !== att.id)
                            )
                          }
                        >
                          <X size={12} />
                        </button>
                      </div>
                    ))}
                    {uploadingAttachments && (
                      <div className="composer-att-chip uploading">
                        <Loader2 size={13} className="spin" />
                        <span>上传中...</span>
                      </div>
                    )}
                    {attachmentError && (
                      <div className="composer-att-error">
                        <span>{attachmentError}</span>
                        <button
                          type="button"
                          className="composer-att-remove"
                          onClick={() => setAttachmentError("")}
                          aria-label="关闭错误提示"
                        >
                          <X size={12} />
                        </button>
                      </div>
                    )}
                  </div>
                )}

                {commandNotice && (
                  <div
                    className="ax-mention-menu"
                    style={{ padding: "10px 12px", maxHeight: "260px", overflowY: "auto" }}
                    role="status"
                  >
                    <div className="ax-mention-menu-head" style={{ marginBottom: 6 }}>
                      <span>
                        ⚡ 命令结果{commandNotice.command ? ` · /${commandNotice.command}` : ""}
                      </span>
                      <button
                        type="button"
                        className="msg-action-btn"
                        onClick={() => setCommandNotice(null)}
                      >
                        关闭
                      </button>
                    </div>
                    <MarkdownBody
                      content={commandNotice.text}
                      sessionId={selectedSessionId ?? undefined}
                    />
                  </div>
                )}

                {(() => {
                  if (slashDismissed || slashCommands.length === 0) return null;
                  const match = prompt.match(/^[\/／]([^\s]*)$/);
                  if (!match) return null;
                  const q = match[1].toLowerCase();
                  const filtered = slashCommands.filter((c) => {
                    if (!q) return true;
                    if (c.name.toLowerCase().includes(q)) return true;
                    if (c.summary.toLowerCase().includes(q)) return true;
                    if (c.group.toLowerCase().includes(q)) return true;
                    return (c.aliases ?? []).some((a) => a.toLowerCase().includes(q));
                  });
                  if (filtered.length === 0) return null;
                  const safeIdx = Math.min(slashIdx, filtered.length - 1);
                  const pickCmd = (c: SlashCommandCatalogEntry) => {
                    const next = `/${c.name} `;
                    setPrompt(next);
                    setSlashDismissed(false);
                    if (selectedSessionId) {
                      draftsBySessionRef.current[selectedSessionId] = next;
                    }
                    composerRef.current?.focus();
                  };
                  return (
                    <div
                      className="ax-mention-menu"
                      role="listbox"
                      aria-label="选择要执行的 Axon 命令"
                    >
                      <div className="ax-mention-menu-head">
                        <span>/命令 · Axon 控制面快捷指令（支持 /explain 零副作用诊断）</span>
                        <span>↑↓ 选择 · Tab/Enter 补全 · Esc 关闭</span>
                      </div>
                      {filtered.map((c, idx) => (
                        <button
                          key={c.name}
                          type="button"
                          role="option"
                          aria-selected={idx === safeIdx}
                          className={`ax-mention-item ${idx === safeIdx ? "is-active" : ""}`}
                          onMouseEnter={() => setSlashIdx(idx)}
                          onMouseDown={(e) => {
                            e.preventDefault();
                            pickCmd(c);
                          }}
                        >
                          <span className="ax-mention-avatar">/</span>
                          <div className="ax-mention-main">
                            <div className="ax-mention-title-row">
                              <code className="ax-mention-tag">/{c.name}</code>
                              <span className="ax-mention-repo">· {c.group}</span>
                              {c.usage && (
                                <span className="ax-mention-repo">{c.usage}</span>
                              )}
                            </div>
                            <div className="ax-mention-desc">{c.summary}</div>
                          </div>
                        </button>
                      ))}
                    </div>
                  );
                })()}

                {(() => {
                  if (mentionDismissed || agentPresets.length === 0) return null;
                  const match = prompt.match(/^@([^\s]*)$/);
                  if (!match) return null;
                  const q = match[1].toLowerCase();
                  const filtered = agentPresets.filter((p) => {
                    if (!q) return true;
                    if (p.id.toLowerCase().includes(q)) return true;
                    if (p.name.toLowerCase().includes(q)) return true;
                    return (p.aliases ?? []).some((a) =>
                      a.replace(/^[@/]+/, "").toLowerCase().includes(q)
                    );
                  });
                  if (filtered.length === 0) return null;
                  const safeIdx = Math.min(mentionIdx, filtered.length - 1);
                  const pickPreset = (p: AgentPreset) => {
                    const next = `@${p.id} `;
                    setPrompt(next);
                    setMentionDismissed(false);
                    if (selectedSessionId) {
                      draftsBySessionRef.current[selectedSessionId] = next;
                    }
                    composerRef.current?.focus();
                  };
                  return (
                    <div
                      className="ax-mention-menu"
                      role="listbox"
                      aria-label="选择要后台委派的专家预设"
                    >
                      <div className="ax-mention-menu-head">
                        <span>@专家 · 携带当前上下文后台委派（不打断当前会话）</span>
                        <span>↑↓ 选择 · Tab/Enter 补全 · Esc 关闭</span>
                      </div>
                      {filtered.map((p, idx) => {
                        const boundProj = p.default_project_id
                          ? projects.find((pr) => pr.id === p.default_project_id)
                          : undefined;
                        const repoHint =
                          boundProj?.name ||
                          (p.default_repo_path
                            ? p.default_repo_path.replace(/\/+$/, "").split("/").pop()
                            : p.id === "rsi"
                              ? "Axon 仓库"
                              : "当前工作区");
                        return (
                          <button
                            key={p.id}
                            type="button"
                            role="option"
                            aria-selected={idx === safeIdx}
                            className={`ax-mention-item ${idx === safeIdx ? "is-active" : ""}`}
                            onMouseEnter={() => setMentionIdx(idx)}
                            onMouseDown={(e) => {
                              e.preventDefault();
                              pickPreset(p);
                            }}
                          >
                            <span className="ax-mention-avatar">{p.avatar || "🤖"}</span>
                            <div className="ax-mention-main">
                              <div className="ax-mention-title-row">
                                <span className="ax-mention-name">{p.name}</span>
                                <code className="ax-mention-tag">@{p.id}</code>
                                <span className="ax-mention-repo">· {repoHint}</span>
                              </div>
                              {p.description && (
                                <div className="ax-mention-desc">{p.description}</div>
                              )}
                            </div>
                          </button>
                        );
                      })}
                    </div>
                  );
                })()}

                <textarea
                  ref={composerRef}
                  className="composer-input"
                  rows={1}
                  placeholder={
                    turnRunning
                      ? "Agent 运行中，输入补充指令自动入队，行首 @专家 委派或 /命令 执行..."
                      : "输入指令或问题，行首 / 唤起命令补全，@专家 后台委派..."
                  }
                  value={prompt}
                  onChange={(e) => {
                    const next = e.target.value;
                    setPrompt(next);
                    setMentionDismissed(false);
                    setMentionIdx(0);
                    setSlashDismissed(false);
                    setSlashIdx(0);
                    if (selectedSessionId) {
                      draftsBySessionRef.current[selectedSessionId] = next;
                    }
                  }}
                  onPaste={handleComposerPaste}
                  onKeyDown={(e) => {
                    if (e.nativeEvent.isComposing || e.keyCode === 229) return;
                    const slashMatch = !slashDismissed ? prompt.match(/^[\/／]([^\s]*)$/) : null;
                    if (slashMatch && slashCommands.length > 0) {
                      const q = slashMatch[1].toLowerCase();
                      const filtered = slashCommands.filter((c) => {
                        if (!q) return true;
                        if (c.name.toLowerCase().includes(q)) return true;
                        if (c.summary.toLowerCase().includes(q)) return true;
                        if (c.group.toLowerCase().includes(q)) return true;
                        return (c.aliases ?? []).some((a) => a.toLowerCase().includes(q));
                      });
                      if (filtered.length > 0) {
                        if (e.key === "ArrowDown") {
                          e.preventDefault();
                          setSlashIdx((i) => (i + 1) % filtered.length);
                          return;
                        }
                        if (e.key === "ArrowUp") {
                          e.preventDefault();
                          setSlashIdx((i) => (i - 1 + filtered.length) % filtered.length);
                          return;
                        }
                        if (e.key === "Escape") {
                          e.preventDefault();
                          setSlashDismissed(true);
                          return;
                        }
                        if (e.key === "Tab" || (e.key === "Enter" && !e.shiftKey)) {
                          const safeIdx = Math.min(slashIdx, filtered.length - 1);
                          const chosen = filtered[safeIdx];
                          if (chosen) {
                            const exactMatch =
                              e.key === "Enter" &&
                              (chosen.name.toLowerCase() === q ||
                                (chosen.aliases ?? []).some((a) => a.toLowerCase() === q));
                            if (!exactMatch) {
                              e.preventDefault();
                              const next = `/${chosen.name} `;
                              setPrompt(next);
                              if (selectedSessionId) {
                                draftsBySessionRef.current[selectedSessionId] = next;
                              }
                              return;
                            }
                          }
                        }
                      }
                    }
                    const mentionMatch = !mentionDismissed ? prompt.match(/^@([^\s]*)$/) : null;
                    if (mentionMatch && agentPresets.length > 0) {
                      const q = mentionMatch[1].toLowerCase();
                      const filtered = agentPresets.filter((p) => {
                        if (!q) return true;
                        if (p.id.toLowerCase().includes(q)) return true;
                        if (p.name.toLowerCase().includes(q)) return true;
                        return (p.aliases ?? []).some((a) =>
                          a.replace(/^[@/]+/, "").toLowerCase().includes(q)
                        );
                      });
                      if (filtered.length > 0) {
                        if (e.key === "ArrowDown") {
                          e.preventDefault();
                          setMentionIdx((i) => (i + 1) % filtered.length);
                          return;
                        }
                        if (e.key === "ArrowUp") {
                          e.preventDefault();
                          setMentionIdx((i) => (i - 1 + filtered.length) % filtered.length);
                          return;
                        }
                        if (e.key === "Escape") {
                          e.preventDefault();
                          setMentionDismissed(true);
                          return;
                        }
                        if (e.key === "Tab" || (e.key === "Enter" && !e.shiftKey)) {
                          const safeIdx = Math.min(mentionIdx, filtered.length - 1);
                          const chosen = filtered[safeIdx];
                          if (chosen) {
                            // If the user already typed the exact `@id` (or alias) and hits Enter,
                            // submit directly (`@rsi` + Enter works with zero extra keystrokes!);
                            // Tab or partial match completes `@id `.
                            const exactMatch =
                              e.key === "Enter" &&
                              (chosen.id.toLowerCase() === q ||
                                (chosen.aliases ?? []).some(
                                  (a) => a.replace(/^[@/]+/, "").toLowerCase() === q
                                ));
                            if (!exactMatch) {
                              e.preventDefault();
                              const next = `@${chosen.id} `;
                              setPrompt(next);
                              if (selectedSessionId) {
                                draftsBySessionRef.current[selectedSessionId] = next;
                              }
                              return;
                            }
                          }
                        }
                      }
                    }
                    if (e.key === "Enter") {
                      if (sendMode === "enter") {
                        if (!e.shiftKey && !e.metaKey && !e.ctrlKey && !e.altKey) {
                          e.preventDefault();
                          void handleSend("auto");
                        }
                      } else if (e.metaKey || e.ctrlKey) {
                        e.preventDefault();
                        void handleSend("auto");
                      }
                    }
                  }}
                />

                <input
                  ref={attachInputRef}
                  type="file"
                  multiple
                  style={{ display: "none" }}
                  onChange={(e) => {
                    if (e.target.files && e.target.files.length > 0) {
                      void uploadAttachmentFiles(e.target.files);
                    }
                  }}
                />

                <div className="ax-composer-footer">
                  <div className="ax-composer-footer-left">
                    <button
                      type="button"
                      className="ax-icon-btn"
                      style={{ width: 30, height: 30 }}
                      disabled={uploadingAttachments}
                      onClick={() => attachInputRef.current?.click()}
                      title="上传图片或文件附件"
                      aria-label="上传附件"
                    >
                      {uploadingAttachments ? (
                        <Loader2 size={15} className="spin" />
                      ) : (
                        <Paperclip size={15} />
                      )}
                    </button>

                    {activeModelOptions.length > 1 && (
                      <SelectMenu
                        value={activeSession.active_worker.model || ""}
                        triggerLabel={activeModelTriggerLabel}
                        variant="subtle"
                        direction="up"
                        align="left"
                        menuTitle="切换当前会话模型"
                        leadingIcon={<Cpu size={12} />}
                        title="切换模型（下一轮立即生效）"
                        ariaLabel="切换模型"
                        options={activeModelOptions}
                        onChange={(nextModel) => {
                          const mObj = (activeWorkerInfo?.models ?? []).find(
                            (x) => x.id === nextModel
                          );
                          let nextThinking =
                            activeSession.active_worker.thinking_level || "";
                          if (
                            nextThinking &&
                            mObj?.thinking_levels &&
                            mObj.thinking_levels.length > 0 &&
                            !mObj.thinking_levels.includes(nextThinking)
                          ) {
                            nextThinking = "";
                          }
                          void handleUpdateWorkerConfig(nextModel, nextThinking);
                        }}
                      />
                    )}

                    {activeThinkingOptions.length > 1 && (
                      <SelectMenu
                        value={activeSession.active_worker.thinking_level || ""}
                        triggerLabel={activeThinkingTriggerLabel}
                        variant="subtle"
                        direction="up"
                        align="left"
                        menuTitle="调节思考强度（Reasoning Effort）"
                        leadingIcon={<Brain size={12} />}
                        title="切换思考/推理强度（下一轮立即生效）"
                        ariaLabel="切换思考强度"
                        options={activeThinkingOptions}
                        onChange={(nextThinking) =>
                          void handleUpdateWorkerConfig(
                            activeSession.active_worker.model || "",
                            nextThinking
                          )
                        }
                      />
                    )}

                    <button
                      type="button"
                      className="send-mode-btn ax-composer-send-mode"
                      onClick={() =>
                        setSendMode((m) => (m === "enter" ? "mod_enter" : "enter"))
                      }
                      title={
                        sendMode === "enter"
                          ? "当前：Enter 直接发送，Shift+Enter 换行（点击切换为 ⌘/Ctrl+Enter 发送）"
                          : "当前：⌘/Ctrl+Enter 发送，Enter 换行（点击切换为 Enter 直接发送）"
                      }
                      aria-label="切换发送快捷键模式"
                    >
                      <kbd>{sendMode === "enter" ? "Enter" : "⌘+Enter"}</kbd>
                      <span>发送</span>
                    </button>

                    {turnRunning && (
                      <div className="ax-composer-live">
                        <span className="ax-pulse-dot" />
                        <ElapsedTimer
                          startedAt={runtime.started_at}
                          className="ax-mono"
                        />
                        <span className="ax-composer-live-label">
                          {runtime.phase === "tool_running"
                            ? "执行工具中"
                            : runtime.phase === "responding"
                            ? "生成回复中"
                            : "思考中"}
                        </span>
                      </div>
                    )}
                  </div>

                  <div className="ax-composer-footer-right">
                    <SessionUsagePill
                      sessionId={activeSession.id}
                      refreshTrigger={usageRefreshTick}
                      isRunning={turnRunning}
                      compact
                      direction="up"
                      align="right"
                      onOpenGlobalUsage={() => onOpenSettings("usage")}
                    />

                    {turnRunning && (
                      <button
                        type="button"
                        className="ax-btn ax-btn-danger ax-btn-sm"
                        disabled={stopping}
                        onClick={() => void handleCancelTurn()}
                        title="停止当前执行"
                      >
                        <Square size={12} />
                        <span>{stopping ? "停止中" : "停止"}</span>
                      </button>
                    )}

                    {turnRunning &&
                      (prompt.trim() || pendingAttachments.length > 0) && (
                        <button
                          type="button"
                          className="ax-btn ax-btn-sm ax-hide-mobile"
                          disabled={sending || uploadingAttachments}
                          onClick={() => void handleSend("interrupt")}
                          title="打断当前执行并立即发送"
                        >
                          <Zap size={12} />
                          <span>打断发送</span>
                        </button>
                      )}

                    <button
                      type="button"
                      className="ax-btn ax-btn-primary ax-btn-sm"
                      disabled={
                        sending ||
                        uploadingAttachments ||
                        (!prompt.trim() && pendingAttachments.length === 0)
                      }
                      onClick={() => void handleSend("auto")}
                      aria-label={turnRunning ? "加入队列" : "发送"}
                    >
                      {sending ? (
                        <Loader2 size={13} className="spin" />
                      ) : (
                        <ArrowUp size={14} />
                      )}
                      <span>{turnRunning ? "入队" : "发送"}</span>
                    </button>
                  </div>
                </div>
              </div>
            </footer>
          </>
        ) : (
          <div
            style={{
              flex: 1,
              display: "flex",
              flexDirection: "column",
              alignItems: "center",
              justifyContent: "center",
              gap: 14,
              padding: 24,
              textAlign: "center",
            }}
          >
            <AxonLogo size={44} />
            <div style={{ fontSize: 16, fontWeight: 600, color: "var(--text-strong)" }}>
              欢迎回到 Axon 工作台
            </div>
            <div style={{ fontSize: 13, color: "var(--muted)", maxWidth: 360 }}>
              从左侧选择一个历史会话，或新建对话 / 进入中枢主脑开始工作。
            </div>
            <div style={{ display: "flex", gap: 8, flexWrap: "wrap", justifyContent: "center" }}>
              {sidebarCollapsed && (
                <button
                  type="button"
                  className="ax-btn ax-btn-sm ax-sidebar-toggle-desktop"
                  onClick={toggleSidebarCollapsed}
                >
                  <PanelLeftOpen size={14} />
                  <span>展开会话侧栏</span>
                </button>
              )}
              <button
                type="button"
                className="ax-btn ax-btn-sm ax-sidebar-toggle-drawer"
                onClick={() => setMobileSheet("sessions")}
              >
                <Menu size={14} />
                <span>会话列表</span>
              </button>
              <button
                type="button"
                className="ax-btn ax-btn-primary ax-btn-sm"
                disabled={creatingSession}
                onClick={() => void handleNewSession("")}
              >
                <Plus size={14} />
                <span>新建对话</span>
              </button>
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                onClick={() => void handleOpenSuper()}
              >
                <Zap size={14} />
                <span>中枢主脑</span>
              </button>
            </div>
          </div>
        )}
      </section>

      {/* Mobile Session Drawer BottomSheet */}
      <BottomSheet
        open={mobileSheet === "sessions"}
        onClose={() => setMobileSheet(null)}
        title="会话与项目"
        subtitle={`共 ${sessions.filter((s) => !s.is_super).length} 个会话`}
      >
        <SessionSidebar {...sidebarCommonProps} inSheet={true} />
      </BottomSheet>

      {/* Compliance Engine + Model + Thinking Switcher BottomSheet (Mobile & Desktop) */}
      <ComplianceEngineSheet
        open={mobileSheet === "engine"}
        onClose={() => setMobileSheet(null)}
        session={activeSession}
        project={activeProject}
        workers={workers}
        initialPolicy={routingPolicy}
        onPolicyLoaded={setRoutingPolicy}
        onApplied={async (updated) => {
          if (updated) {
            setSessions((prev) =>
              prev.map((s) => (s.id === updated.id ? updated : s))
            );
          }
          await refreshSessions();
          flashToast("引擎与推理配置已更新");
        }}
        onOpenRoutingSettings={() => onOpenSettings("routing")}
      />

      {/* Mobile Overflow Actions BottomSheet */}
      <BottomSheet
        open={mobileSheet === "actions"}
        onClose={() => setMobileSheet(null)}
        title="会话操作"
        subtitle={activeSession?.title || activeSession?.id}
      >
        <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
          {activeSession && (
            <div className="ax-sheet-session-id">
              <span className="ax-sheet-session-id-label">会话 ID</span>
              <code className="ax-sheet-session-id-val ax-mono">
                {activeSession.id}
              </code>
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                style={{ padding: "3px 8px", fontSize: 11.5, flexShrink: 0 }}
                onClick={() => void handleCopySessionId(activeSession.id)}
              >
                {copiedSessionId ? <Check size={12} /> : <Copy size={12} />}
                <span>{copiedSessionId ? "已复制" : "复制"}</span>
              </button>
            </div>
          )}

          {activeSession && (
            <button
              type="button"
              className="ax-btn ax-btn-primary"
              style={{ justifyContent: "flex-start" }}
              disabled={forkingSession}
              onClick={() => void handleForkSession(activeSession.id)}
            >
              {forkingSession ? (
                <Loader2 size={15} className="spin" />
              ) : (
                <GitFork size={15} />
              )}
              <span>{forkingSession ? "正在分叉对话…" : "分叉当前对话 (Fork)"}</span>
            </button>
          )}

          {activeSession?.forked_from_session_id && (
            <button
              type="button"
              className="ax-btn"
              style={{ justifyContent: "flex-start" }}
              onClick={() => {
                setMobileSheet(null);
                setSelectedSessionId(activeSession.forked_from_session_id!);
              }}
            >
              <GitFork size={15} />
              <span>返回原会话（{activeSession.forked_from_session_id}）</span>
            </button>
          )}
          {isSuperSession && (
            <div style={{ display: "flex", gap: 8 }}>
              <button
                type="button"
                className={`ax-btn ax-btn-sm ${
                  superViewMode === "missions" ? "ax-btn-primary" : ""
                }`}
                style={{ flex: 1 }}
                onClick={() => {
                  setSuperViewMode("missions");
                  if (activeSession) void refreshSuperMissions(activeSession.id);
                  setMobileSheet(null);
                }}
              >
                <Zap size={14} />
                <span>事务板</span>
              </button>
              <button
                type="button"
                className={`ax-btn ax-btn-sm ${
                  superViewMode === "world" ? "ax-btn-primary" : ""
                }`}
                style={{ flex: 1 }}
                onClick={() => {
                  setSuperViewMode("world");
                  setWorldRefreshTick((n) => n + 1);
                  setMobileSheet(null);
                }}
              >
                <Globe size={14} />
                <span>活态势板</span>
              </button>
              <button
                type="button"
                className={`ax-btn ax-btn-sm ${
                  superViewMode === "raw" ? "ax-btn-primary" : ""
                }`}
                style={{ flex: 1 }}
                onClick={() => {
                  setSuperViewMode("raw");
                  setMobileSheet(null);
                }}
              >
                <FileText size={14} />
                <span>对话流</span>
              </button>
            </div>
          )}

          <div className="ax-grid-2">
            <button
              type="button"
              className={`ax-btn ${rightDrawer === "files" ? "ax-btn-primary" : ""}`}
              onClick={() => {
                setMobileSheet(null);
                handleOpenFileRef({ path: previewFilePath || "." });
              }}
            >
              <FileCode2 size={15} />
              <span>工作区文件</span>
            </button>
            <button
              type="button"
              className={`ax-btn ${rightDrawer === "diff" ? "ax-btn-primary" : ""}`}
              onClick={() => {
                setMobileSheet(null);
                setRightDrawer("diff");
              }}
            >
              <Code2 size={15} />
              <span>代码变更</span>
            </button>
            <button
              type="button"
              className={`ax-btn ${rightDrawer === "terminal" ? "ax-btn-primary" : ""}`}
              onClick={() => {
                setMobileSheet(null);
                setRightDrawer("terminal");
              }}
            >
              <TerminalSquare size={15} />
              <span>系统终端</span>
            </button>
            <button
              type="button"
              className={`ax-btn ${rightDrawer === "notebook" ? "ax-btn-primary" : ""}`}
              onClick={() => {
                setMobileSheet(null);
                setRightDrawer("notebook");
              }}
            >
              <BookMarked size={15} />
              <span>态势板</span>
            </button>
          </div>

          <div
            style={{
              height: 1,
              background: "var(--border)",
              margin: "4px 0",
            }}
          />

          <label
            style={{
              display: "flex",
              alignItems: "center",
              justifyContent: "space-between",
              gap: 8,
              fontSize: 12.5,
              color: "var(--text-secondary)",
              padding: "2px 4px",
              cursor: "pointer",
            }}
          >
            <span>导出时包含工具调用明细</span>
            <input
              type="checkbox"
              checked={sheetIncludeTools}
              onChange={(e) => setSheetIncludeTools(e.target.checked)}
              style={{ accentColor: "var(--accent)", margin: 0 }}
            />
          </label>

          <button
            type="button"
            className="ax-btn"
            style={{ justifyContent: "flex-start" }}
            disabled={timeline.length === 0}
            onClick={() => {
              setMobileSheet(null);
              handleExportMarkdown(sheetIncludeTools);
            }}
          >
            <Download size={15} />
            <span>导出 Markdown</span>
          </button>

          <button
            type="button"
            className="ax-btn"
            style={{ justifyContent: "flex-start" }}
            disabled={timeline.length === 0}
            onClick={() => {
              setMobileSheet(null);
              void handleExportPDF(sheetIncludeTools);
            }}
          >
            <Printer size={15} />
            <span>导出 PDF</span>
          </button>

          <button
            type="button"
            className="ax-btn"
            style={{ justifyContent: "flex-start" }}
            disabled={timeline.length === 0}
            onClick={() => {
              setMobileSheet(null);
              void handleCopyAllMarkdown(sheetIncludeTools);
            }}
          >
            <Copy size={15} />
            <span>复制全文 Markdown</span>
          </button>

          <div
            style={{
              height: 1,
              background: "var(--border)",
              margin: "4px 0",
            }}
          />

          <button
            type="button"
            className="ax-btn"
            style={{ justifyContent: "flex-start" }}
            onClick={() => {
              setMobileSheet(null);
              setRenameDraft(activeSession?.title || "");
              setRenamingTitle(true);
            }}
          >
            <Pencil size={15} />
            <span>重命名会话</span>
          </button>

          <button
            type="button"
            className="ax-btn"
            style={{ justifyContent: "flex-start" }}
            disabled={summarizing || timeline.length === 0}
            onClick={() => {
              setMobileSheet(null);
              void handleSummarizeTitle();
            }}
          >
            <Sparkles size={15} />
            <span>AI 提炼标题</span>
          </button>

          {activeProject && (
            <button
              type="button"
              className="ax-btn"
              style={{ justifyContent: "flex-start" }}
              onClick={() => {
                setMobileSheet(null);
                setEditingProjectId(activeProject.id);
                setRightDrawer("project");
              }}
            >
              <SlidersHorizontal size={15} />
              <span>项目配置：{activeProject.name}</span>
            </button>
          )}

          {isSuperSession && (
            <button
              type="button"
              className="ax-btn"
              style={{ justifyContent: "flex-start" }}
              disabled={handingOver}
              onClick={() => {
                setMobileSheet(null);
                void handleSuperHandover();
              }}
            >
              <RotateCcw size={15} />
              <span>上下文交接</span>
            </button>
          )}

          <button
            type="button"
            className="ax-btn"
            style={{ justifyContent: "flex-start" }}
            onClick={() => {
              setMobileSheet(null);
              void handleForceRefresh();
            }}
          >
            <RefreshCw size={15} />
            <span>刷新当前会话</span>
          </button>
        </div>
      </BottomSheet>

      {/* Mobile & Compact Time Capsule Sheet */}
      {activeSession && (
        <MobileTurnCapsuleSheet
          open={mobileTurnsOpen}
          onClose={() => setMobileTurnsOpen(false)}
          sessionTitle={activeSession.title || activeSession.id}
          turns={turnNavItems}
          activeTurnKey={activeTurnKey}
          hasMoreAfter={hasMoreAfter}
          onJumpToTurn={(key, seq) => void handleJumpToTurn(key, seq)}
          onJumpToLatest={() => void handleJumpToBottom()}
        />
      )}

      {/* New Project Modal */}
      {showProjectModal && (
        <ProjectModal
          workers={workers}
          onClose={() => setShowProjectModal(false)}
          onCreate={async (payload) => {
            const created = await handleCreateProject(payload);
            if (created) setShowProjectModal(false);
            return created;
          }}
        />
      )}
    </div>
  );
}
