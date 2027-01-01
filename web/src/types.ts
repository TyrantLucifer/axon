export interface ModelOption {
  id: string;
  label: string;
  provider?: string;
  thinking_levels?: string[];
}

export interface WorkerInfo {
  name: string;
  supports_acp: boolean;
  supports_resume: boolean;
  supports_native_handoff: boolean;
  allow_background: boolean;
  installed_version?: string;
  latest_version?: string;
  update_available?: boolean;
  is_default?: boolean;
  default_model?: string;
  default_thinking?: string;
  models?: ModelOption[];
  thinking_levels?: string[];
}

export interface EngineInfo {
  name: string;
  label: string;
  description: string;
  binary: string;
  installed: boolean;
  managed: boolean;
  mounted: boolean;
  is_default: boolean;
  allow_background: boolean;
  configured: boolean;
  binary_path?: string;
  real_path?: string;
  install_source: string;
  package_name?: string;
  installed_version?: string;
  latest_version?: string;
  update_available: boolean;
  can_check_remote: boolean;
  can_upgrade: boolean;
  can_install: boolean;
  upgrade_command?: string;
  running_sessions: number;
  upgrading: boolean;
  model_count: number;
  check_error?: string;
  last_checked_at?: string;
  last_upgrade_at?: string;
  last_upgrade_status?: string;
  last_upgrade_log?: string;
  previous_version?: string;
}

export interface EnginesOverview {
  engines: EngineInfo[];
  registry?: string;
  npm_path?: string;
  default_engine?: string;
  installed_count: number;
  mounted_count: number;
  updates_available: number;
  scanning: boolean;
  last_scanned_at?: string;
}

export interface EngineUpgradeResult {
  engine: string;
  action: string;
  status: string;
  previous_version?: string;
  current_version?: string;
  command: string;
  output?: string;
  error?: string;
  duration_ms: number;
}

export interface WorkspaceMount {
  name?: string;
  role?: string;
  path: string;
  worktree_path?: string;
  branch?: string;
  primary?: boolean;
}

export interface Project {
  id: string;
  name: string;
  description?: string;
  node_id?: string;
  repo_path?: string;
  mounts?: WorkspaceMount[];
  worktree_mode?: string;
  default_worker?: string;
  instructions?: string;
  zone: string;
  session_count: number;
  created_at: string;
  updated_at: string;
}

export interface ProjectContextDraft {
  content: string;
  sources: string[];
}

export interface ChatAttachment {
  id: string;
  name: string;
  path: string;
  kind: "image" | "video" | "audio" | "file" | string;
  mime_type?: string;
  size: number;
}

export type SessionCategory =
  | "coding"
  | "debug"
  | "research"
  | "ops"
  | "delegation"
  | "noise"
  | ""
  | (string & {});

export interface SessionPatch {
  title?: string;
  category?: string;
  tags?: string[];
  project_id?: string;
  pinned?: boolean;
  archived?: boolean;
}

export interface ForkSessionRequest {
  up_to_seq?: number;
  title?: string;
  worker?: string;
  model?: string;
  thinking_level?: string;
}

export interface BatchClassifyStatus {
  running: boolean;
  mode?: "rules" | "ai" | "tags" | "categories" | string;
  auto_assign_project?: boolean;
  consolidate_tags?: boolean;
  total: number;
  done: number;
  rule_classified: number;
  ai_classified: number;
  noise_detected: number;
  project_assigned?: number;
  tags_merged?: number;
  tag_sessions_updated?: number;
  unique_tags_before?: number;
  unique_tags_after?: number;
  categories_consolidated?: number;
  category_sessions_updated?: number;
  active_categories?: string[];
  can_undo_project_assign?: boolean;
  can_undo_tag_consolidation?: boolean;
  skipped: number;
  failed: number;
  current_batch?: string;
  last_error?: string;
  started_at?: string;
  finished_at?: string;
}

export interface Session {
  id: string;
  project_id?: string;
  project_locked?: boolean;
  node_id?: string;
  origin_host?: string;
  agent_preset_id?: string;
  parent_session_id?: string;
  forked_from_session_id?: string;
  forked_at_seq?: number;
  is_super?: boolean;
  title: string;
  title_locked?: boolean;
  summary?: string;
  summary_turn_count?: number;
  category?: SessionCategory;
  tags?: string[];
  pinned?: boolean;
  category_locked?: boolean;
  message_count?: number;
  status: string;
  zone: string;
  repo_path?: string;
  worktree_path?: string;
  branch?: string;
  mounts?: WorkspaceMount[];
  active_worker: {
    adapter_name: string;
    model?: string;
    thinking_level?: string;
    native_session_id?: string;
  };
  created_at: string;
  updated_at: string;
}

export interface CanonicalEvent {
  seq: number;
  session_id: string;
  type:
    | "user.message"
    | "worker.delta"
    | "worker.tool_call"
    | "worker.tool_result"
    | "worker.media"
    | "worker.usage"
    | "approval.requested"
    | "approval.resolved"
    | "worker.switched"
    | "git.diff_snapshot"
    | "system.notice"
    | "decision.card"
    | "decision.updated"
    | "world.updated"
    | "subagent.lifecycle"
    | "subagent.event";
  source_surface?: string;
  worker?: string;
  timestamp: string;
  payload?: Record<string, unknown>;
}

export interface TurnIndexItem {
  seq: number;
  index: number;
  preview: string;
  timestamp: string;
}

export interface AskQuestionOption {
  label: string;
  rawLabel: string;
  description?: string;
  recommended?: boolean;
}

export interface AskQuestionItem {
  question: string;
  header?: string;
  options: AskQuestionOption[];
  multiSelect: boolean;
}

export interface AskQuestionSelection {
  selectedIndices: number[];
  useOther: boolean;
  otherText: string;
}

export interface SessionEventsResponse {
  events?: CanonicalEvent[];
  runtime?: SessionRuntimeState;
  latest_seq?: number;
  oldest_seq?: number;
  has_more_before?: boolean;
  has_more_after?: boolean;
  total_events?: number;
  compacted_events?: number;
  turn_index?: TurnIndexItem[];
}

export interface RepoDiff {
  name?: string;
  role?: string;
  path?: string;
  workdir: string;
  branch?: string;
  status: string;
  stat: string;
  diff: string;
  truncated?: boolean;
  primary?: boolean;
  is_git: boolean;
}

export interface DiffSnapshot {
  workdir: string;
  branch?: string;
  status: string;
  stat: string;
  diff: string;
  truncated?: boolean;
  repos?: RepoDiff[];
}

export interface InboxItem {
  id: string;
  signal_id: string;
  zone: string;
  level: "P0" | "P1" | "P2" | "ignore";
  title: string;
  summary: string;
  raw_content?: string;
  ai_summarized?: boolean;
  suggested_actions?: string[];
  linked_session_id?: string;
  created_at: string;
}

export interface ExternalSession {
  adapter_name: string;
  external_id: string;
  title: string;
  summary?: string;
  workdir?: string;
  project_hint?: string;
  matched_project_id?: string;
  matched_project_name?: string;
  source_host?: string;
  source_label?: string;
  source_node_id?: string;
  already_adopted?: boolean;
  source_path: string;
  updated_at: string;
}

export interface ExternalSessionSource {
  host: string;
  label: string;
  node_id?: string;
  is_local?: boolean;
  count: number;
}

export interface MemoryNote {
  topic: string;
  content: string;
  body?: string;
  scope?: "corp" | "general" | string;
  kind?: string;
  pinned?: boolean;
  expires_at?: string;
  source_session?: string;
  status?: "active" | "archived" | string;
  archived_at?: string;
  archive_reason?: string;
  superseded_by?: string;
  supersedes?: string[];
  updated_at: string;
}

export interface MemoryStats {
  active_semantic_count: number;
  system_count: number;
  archived_count: number;
  index_bytes: number;
  index_budget_bytes: number;
  index_entry_count: number;
  last_dream_at?: string;
  last_consolidated_at?: string;
}

export interface MemoryActionRecord {
  op: string;
  topic: string;
  source_topics?: string[];
  scope?: string;
  kind?: string;
  reason?: string;
}

export interface MemoryConsolidationResult {
  run_id: string;
  trigger: string;
  dry_run?: boolean;
  status: string;
  scanned_count: number;
  created_count: number;
  merged_count: number;
  archived_count: number;
  dropped_count: number;
  summary?: string;
  actions?: MemoryActionRecord[];
  error?: string;
  duration_ms: number;
  started_at: string;
  finished_at?: string;
}

export interface FeishuStatusView {
  app_id: string;
  has_app_secret?: boolean;
  brand?: string;
  bot_name: string;
  bot_avatar: string;
  bot_open_id: string;
  owner_open_id?: string;
  bot_ready: boolean;
  bot_enabled: boolean;
  bot_running?: boolean;
  user_ready: boolean;
  user_name: string;
  user_open_id: string;
  user_ingestor_enabled: boolean;
  poller_running?: boolean;
  include_feed_shortcuts: boolean;
  watchlist_chat_ids: string[];
  max_total_chats: number;
  poll_interval_sec: number;
  public_group_trace_mode?: "conclusion_only" | "phase_only" | string;
  public_url?: string;
  effective_public_url?: string;
  hint?: string;
}

export interface FeishuRegisterStateView {
  id: string;
  status: "starting" | "waiting_scan" | "succeeded" | "failed" | "expired" | "cancelled" | "";
  brand: string;
  qr_url?: string;
  expire_in?: number;
  app_id?: string;
  owner_open_id?: string;
  error?: string;
  started_at?: string;
  updated_at?: string;
}

export interface FeishuChatItem {
  chat_id: string;
  name: string;
  chat_type: string;
  chat_mode?: string;
  description?: string;
  avatar?: string;
  watched: boolean;
}

export interface FeishuWorkspace {
  chat_id: string;
  name: string;
  project_id?: string;
  chat_mode: string;
  owner_open_id?: string;
  created_at: string;
}

export interface FeishuChatSearchResult {
  identity: string;
  chats: FeishuChatItem[];
  hint?: string;
}

export interface HealthResponse {
  status: string;
  version: string;
  zone: string;
  data_dir?: string;
  hostname?: string;
  ssh_host?: string;
  public_url?: string;
  started_at: string;
}

export interface QueuedPrompt {
  id: string;
  text: string;
  surface: string;
  created_at: string;
}

export interface SessionRuntimeState {
  running: boolean;
  phase?: "thinking" | "tool_running" | "responding" | string;
  active_tool?: string;
  started_at?: string;
  last_activity?: string;
  queue: QueuedPrompt[];
  stalled?: boolean;
  silent_sec?: number;
  stall_diagnosis?: string;
}

export interface SkillTargetInfo {
  key: string;
  label: string;
  dir: string;
  count: number;
}

export interface SkillItem {
  name: string;
  description: string;
  source_target: string;
  source_path: string;
  managed: boolean;
  targets: Record<string, boolean>;
}

export interface SkillDetail extends SkillItem {
  content: string;
}

export interface SkillsOverview {
  targets: SkillTargetInfo[];
  skills: SkillItem[];
}

export interface MCPTargetInfo {
  key: string;
  label: string;
  config_path: string;
  count: number;
}

export interface MCPServerItem {
  name: string;
  transport: "stdio" | "http" | string;
  command?: string;
  args?: string[];
  url?: string;
  env?: Record<string, string>;
  enabled: boolean;
  managed: boolean;
  targets: Record<string, boolean>;
}

export interface MCPOverview {
  targets: MCPTargetInfo[];
  servers: MCPServerItem[];
  onecontext_binary: string;
}

export interface FileRefTarget {
  path: string;
  line?: number;
  endLine?: number;
}

export interface FileDirEntry {
  name: string;
  path: string;
  is_dir: boolean;
  size: number;
}

export interface FilePreviewResponse {
  path: string;
  relative_path: string;
  name: string;
  root?: string;
  language: string;
  size: number;
  total_lines: number;
  truncated?: boolean;
  is_binary?: boolean;
  is_dir?: boolean;
  content?: string;
  entries?: FileDirEntry[];
  line?: number;
  end_line?: number;
}

export interface TokenUsageTotals {
  uncached_input: number;
  cache_read: number;
  cache_write: number;
  output: number;
  reasoning?: number;
  total_tokens: number;
  context_tokens?: number;
  context_window?: number;
  cost_usd: number;
}

export interface UsageAdapterBreakdown {
  adapter: string;
  total_tokens: number;
  uncached_input: number;
  cache_read: number;
  cache_write: number;
  output_tokens: number;
  cost_usd: number;
  cache_hit_rate: number;
  sessions: number;
  turns: number;
}

export interface UsageModelBreakdown {
  model: string;
  adapter: string;
  total_tokens: number;
  cost_usd: number;
  cache_hit_rate: number;
  turns: number;
}

export interface UsageProjectBreakdown {
  project_id: string;
  project_name: string;
  total_tokens: number;
  cost_usd: number;
  sessions: number;
  turns: number;
}

export interface UsageDailyPoint {
  date: string;
  total_tokens: number;
  input_tokens: number;
  cache_read: number;
  output_tokens: number;
  cost_usd: number;
  turns: number;
}

export interface UsageTopSession {
  key: string;
  session_id?: string;
  external_key?: string;
  title: string;
  adapter: string;
  model?: string;
  project_name?: string;
  total_tokens: number;
  cost_usd: number;
  cache_hit_rate: number;
  context_tokens?: number;
  context_window?: number;
  turns: number;
  last_at: string;
  adopted: boolean;
}

export interface UsageGlobalOverview {
  range: string;
  scope: string;
  summary: {
    total_tokens: number;
    uncached_input: number;
    cache_read: number;
    cache_write: number;
    output_tokens: number;
    reasoning_tokens: number;
    cost_usd: number;
    cache_hit_rate: number;
    session_count: number;
    turn_count: number;
    external_sessions: number;
    axon_sessions: number;
  };
  daily: UsageDailyPoint[];
  by_adapter: UsageAdapterBreakdown[];
  by_model: UsageModelBreakdown[];
  by_project: UsageProjectBreakdown[];
  by_tier?: UsageBucket[];
  speed_leaderboard?: EngineSpeedStat[];
  top_sessions: UsageTopSession[];
  scanning: boolean;
  scanned_files: number;
  last_scanned_at?: string;
}

export interface QuotaWindow {
  id: string;
  group?: string;
  label: string;
  window?: string;
  window_mins?: number;
  used_percent: number;
  remaining_percent: number;
  resets_at?: string;
  description?: string;
}

export interface QuotaCredits {
  has_credits: boolean;
  unlimited?: boolean;
  balance?: string;
}

export interface SubscriptionQuotaSnapshot {
  adapter: string;
  label?: string;
  available: boolean;
  protocol?: string;
  plan_type?: string;
  auth_mode?: string;
  usage_allowed?: boolean;
  windows?: QuotaWindow[];
  credits?: QuotaCredits;
  reset_credits?: number;
  fetched_at: string;
  source?: string;
  error?: string;
  note?: string;
}

export interface SubscriptionQuotaOverview {
  items: SubscriptionQuotaSnapshot[];
  fetched_at: string;
  cached: boolean;
}

export interface CompactionInfo {
  count: number;
  last_at?: string;
  tokens_before?: number;
  tokens_after?: number;
}

export interface SessionUsageView {
  session_id: string;
  adapter: string;
  model?: string;
  context_tokens: number;
  context_window: number;
  context_percent: number;
  total: TokenUsageTotals;
  cache_hit_rate: number;
  turns: number;
  avg_tps?: number;
  avg_ttft_ms?: number;
  last_tps?: number;
  last_ttft_ms?: number;
  compaction?: CompactionInfo;
  by_adapter?: UsageAdapterBreakdown[];
}

export type ScheduleKind = "cron" | "once";
export type ScheduleNotifyMode = "always" | "on_error" | "none";
export type ScheduleRunStatus = "running" | "succeeded" | "failed" | "skipped";

export interface ScheduledTask {
  id: string;
  name: string;
  prompt: string;
  project_id?: string;
  project_name?: string;
  worker: string;
  model?: string;
  thinking?: string;
  kind: ScheduleKind;
  cron_expr: string;
  run_at?: string;
  timezone: string;
  enabled: boolean;
  skip_if_running: boolean;
  timeout_sec: number;
  notify_mode: ScheduleNotifyMode;
  notify_chat_id?: string;
  notify_target?: string;
  schedule_desc?: string;
  next_run_at?: string;
  last_run_at?: string;
  last_status?: ScheduleRunStatus;
  last_session_id?: string;
  last_error?: string;
  run_count: number;
  running?: boolean;
  created_at: string;
  updated_at: string;
}

export interface ScheduledTaskRun {
  id: string;
  task_id: string;
  task_name?: string;
  trigger: string;
  status: ScheduleRunStatus;
  session_id?: string;
  worker?: string;
  summary?: string;
  error?: string;
  duration_ms: number;
  started_at: string;
  finished_at?: string;
}

export interface ScheduleOverview {
  total_count: number;
  enabled_count: number;
  running_count: number;
  today_runs: number;
  today_errors: number;
  timezone: string;
  tasks: ScheduledTask[];
  recent_runs?: ScheduledTaskRun[];
}

export interface SchedulePreview {
  valid: boolean;
  description?: string;
  timezone: string;
  next_runs?: string[];
  error?: string;
}

export interface TimelineSearchHit {
  kind: "message" | "session";
  session_id: string;
  session_title: string;
  project_id?: string;
  project_name?: string;
  seq?: number;
  role?: "user" | "assistant" | string;
  worker?: string;
  surface?: string;
  snippet: string;
  created_at: string;
}

export interface TimelineSearchResult {
  query: string;
  scope: "all" | "mine" | "sessions" | string;
  hits: TimelineSearchHit[];
  offset: number;
  limit: number;
  has_more: boolean;
}

export interface DeliverableItem {
  id: string;
  kind: "image" | "video" | "audio" | "file" | string;
  title: string;
  path: string;
  session_id: string;
  session_title: string;
  project_name?: string;
  worker?: string;
  created_at: string;
}

export interface NotebookActiveSession {
  session_id: string;
  title: string;
  project_id?: string;
  project_name?: string;
  worker: string;
  model?: string;
  status: string;
  phase?: string;
  active_tool?: string;
  started_at?: string;
  queue_count?: number;
  updated_at: string;
}

export interface NotebookScheduleItem {
  id: string;
  name: string;
  worker: string;
  schedule_desc: string;
  next_run_at?: string;
  last_status?: string;
}

export type TodoStatus = "todo" | "doing" | "done";
export type TodoPriority = "normal" | "high";

export interface TodoItem {
  id: string;
  title: string;
  notes?: string;
  status: TodoStatus;
  priority: TodoPriority;
  project_id?: string;
  project_name?: string;
  due_at?: string;
  remind_at?: string;
  reminded_at?: string;
  source_type?: string;
  source_ref?: string;
  source_label?: string;
  linked_session_id?: string;
  created_at: string;
  updated_at: string;
  completed_at?: string;
}

export interface TodoReminderConfig {
  enabled?: boolean;
  digest_times?: string[];
  workdays_only?: boolean;
  timezone?: string;
  quiet_start?: string;
  quiet_end?: string;
}

export interface TodoListResponse {
  items: TodoItem[];
  config: TodoReminderConfig;
}

export interface TodoPatch {
  title?: string;
  notes?: string;
  status?: TodoStatus;
  priority?: TodoPriority;
  project_id?: string;
  due_at?: string;
  clear_due_at?: boolean;
  remind_at?: string;
  clear_remind_at?: boolean;
  linked_session_id?: string;
}

export interface NotebookSnapshot {
  generated_at: string;
  active_sessions: NotebookActiveSession[];
  recent_sessions: NotebookActiveSession[];
  pending_alerts: InboxItem[];
  recent_deliverables: DeliverableItem[];
  upcoming_schedules: NotebookScheduleItem[];
  stalled_alerts?: StalledSessionAlert[];
  pending_decisions?: DecisionCard[];
  active_delegations?: DelegationTask[];
  pending_todos?: TodoItem[];
}

export interface DecisionOption {
  key: string;
  label: string;
  description?: string;
  style?: "primary" | "default" | "danger" | string;
  effect?: "ack" | "execute";
}

export interface DecisionCard {
  id: string;
  session_id: string;
  case_id?: string;
  event_seq?: number;
  kind: "opt" | "check" | string;
  title?: string;
  summary: string;
  options?: DecisionOption[];
  state: "pending" | "picked" | "custom" | "receded" | "dismissed" | string;
  picked_option?: string;
  picked_note?: string;
  topic?: string;
  source_worker?: string;
  created_at: string;
  resolved_at?: string;
}

export interface SuperHandoverRecord {
  id: string;
  session_id: string;
  trigger: "auto" | "manual" | string;
  context_percent: number;
  summary: string;
  saved_memory_topic?: string;
  created_at: string;
}

export interface SuperOverview {
  session: Session;
  pending_decisions: DecisionCard[];
  active_delegations: DelegationTask[];
  recent_handovers?: SuperHandoverRecord[];
  context_percent: number;
  handover_threshold_pct: number;
}

export interface AgentPreset {
  id: string;
  name: string;
  aliases?: string[];
  avatar?: string;
  description?: string;
  worker: string;
  model?: string;
  thinking_level?: string;
  permission_mode?: "full" | "readonly" | "no_push" | string;
  skills?: string[];
  system_prompt?: string;
  default_project_id?: string;
  default_repo_path?: string;
  built_in?: boolean;
  file_path?: string;
  updated_at?: string;
}

export interface DelegationTask {
  id: string;
  batch_id?: string;
  parent_session_id: string;
  child_session_id: string;
  preset_id?: string;
  preset_name: string;
  preset_avatar?: string;
  worker: string;
  model?: string;
  routing_reason?: string;
  task: string;
  status: "running" | "completed" | "failed" | "cancelled" | string;
  result_summary?: string;
  error?: string;
  created_at: string;
  completed_at?: string;
}

export interface SuperRoutingRule {
  id: string;
  name: string;
  match: string;
  worker: string;
  model?: string;
  thinking_level?: string;
  preset_id?: string;
  enabled: boolean;
}

export interface SuperRoutingConfig {
  brain_worker: string;
  brain_model?: string;
  brain_thinking?: string;
  rules: SuperRoutingRule[];
  custom_policy?: string;
}

export interface SuperMissionStep {
  time: string;
  kind: "trigger" | "dispatch" | "expert_done" | "fanin" | "conclusion" | "decision" | "followup" | string;
  label: string;
  detail?: string;
  status?: string;
  ref_id?: string;
}

export interface SuperMissionDelegation {
  id: string;
  batch_id?: string;
  child_session_id: string;
  preset_id?: string;
  preset_name: string;
  preset_avatar?: string;
  worker: string;
  model?: string;
  routing_reason?: string;
  task: string;
  status: "running" | "completed" | "failed" | "cancelled" | string;
  conclusion?: string;
  error?: string;
  created_at: string;
  completed_at?: string;
  duration_sec?: number;
}

export interface SuperMission {
  id: string;
  title: string;
  status: "running" | "pending_decision" | "resolved" | "completed" | "failed" | string;
  source: string;
  source_label: string;
  trigger_text: string;
  trigger_seq?: number;
  started_at: string;
  updated_at: string;
  duration_sec?: number;
  conclusion?: string;
  follow_up_count?: number;
  delegations: SuperMissionDelegation[];
  decisions: DecisionCard[];
  steps: SuperMissionStep[];
}

export interface SuperMissionCounts {
  all: number;
  running: number;
  pending_decision: number;
  resolved: number;
}

export interface SuperMissionTimeline {
  session_id: string;
  missions: SuperMission[];
  counts: SuperMissionCounts;
}

export interface NodeSyncStatus {
  phase: "scanning" | "uploading" | "idle" | "error" | string;
  source_host?: string;
  scanned: number;
  total_delta: number;
  uploaded: number;
  indexed: number;
  adopted: number;
  unchanged: number;
  failed: number;
  current_batch: number;
  total_batches: number;
  current_adapter?: string;
  by_adapter?: Record<string, number>;
  message?: string;
  last_error?: string;
  updated_at: string;
}

export interface NodeInfo {
  id: string;
  name: string;
  hostname?: string;
  os?: string;
  arch?: string;
  home_dir?: string;
  default_workdir?: string;
  status: "online" | "offline" | string;
  is_local?: boolean;
  workers?: string[];
  tags?: string[];
  remote_addr?: string;
  latency_ms?: number;
  connected_at?: string;
  last_seen_at: string;
  sync_status?: NodeSyncStatus;
}

export interface NodeToken {
  id: string;
  name: string;
  token: string;
  created_at: string;
  last_used_at?: string;
}

export interface DreamConfig {
  enabled: boolean;
  hour: number;
  minute: number;
  lookback_hours: number;
  notify_feishu: boolean;
  consolidate_every_days?: number;
  auto_consolidate_threshold?: number;
}

export interface WatchdogConfig {
  enabled: boolean;
  stall_minutes: number;
  notify_feishu: boolean;
}

export interface DreamRun {
  id: string;
  trigger: "nightly" | "manual" | string;
  mode?: "dream" | "consolidate" | string;
  status: "running" | "completed" | "skipped" | "failed" | string;
  lookback_hours: number;
  sessions_reviewed: number;
  memories_written: number;
  memories_merged?: number;
  memories_archived?: number;
  memories_dropped?: number;
  proposals_created: number;
  summary?: string;
  highlights?: string[];
  error?: string;
  duration_ms: number;
  started_at: string;
  finished_at?: string;
}

export interface SkillProposal {
  id: string;
  dream_run_id?: string;
  skill_name: string;
  action: "create" | "update" | string;
  title: string;
  rationale: string;
  description: string;
  content: string;
  evidence_sessions?: string[];
  status: "pending" | "accepted" | "dismissed" | string;
  created_at: string;
  resolved_at?: string;
}

export interface DreamOverview {
  config: DreamConfig;
  running: boolean;
  proposals: SkillProposal[];
  runs: DreamRun[];
}

export interface StalledSessionAlert {
  session_id: string;
  session_title: string;
  worker: string;
  phase?: string;
  active_tool?: string;
  silent_sec: number;
  alert_count: number;
  diagnosis: string;
  detected_at: string;
}

export interface UtilityModelOverride {
  engine?: string;
  model?: string;
  thinking?: string;
}

export interface UtilityPromptsConfig {
  classify_guidance?: string;
  protected_tags?: string[];
  locked_categories?: string[];
  summary_override?: string;
  classify_override?: string;
  tag_merge_override?: string;
  category_override?: string;
}

export interface UtilityConfig {
  auto_summarize: boolean;
  engine: string;
  model?: string;
  thinking?: string;
  consolidate_model?: UtilityModelOverride | null;
  auto_adopt_uploads?: boolean;
  auto_adopt_cloud_local?: boolean;
  auto_classify_adopted?: boolean;
  auto_archive_noise?: boolean;
  auto_consolidate_tags?: boolean;
  tag_merge_threshold?: number;
  prompts?: UtilityPromptsConfig;
}

export interface UtilityPromptEntry {
  key: "classify" | "summary" | "tag_merge" | "category" | string;
  name: string;
  purpose: string;
  tier: "realtime" | "consolidate" | string;
  engine: string;
  model?: string;
  thinking?: string;
  builtin: string;
  effective: string;
  overridden?: boolean;
}

export interface IngestPipelineStatus {
  running: boolean;
  pending_count: number;
  current_batch?: string;
  cloud_scan_running?: boolean;
  auto_adopted_total: number;
  rule_classified_total: number;
  ai_classified_total: number;
  titles_polished_total: number;
  projects_assigned_total: number;
  noise_archived_total: number;
  auto_tags_merged_total: number;
  new_tags_since_merge: number;
  last_cloud_scan_at?: string;
  last_enrich_at?: string;
  last_auto_tag_merge_at?: string;
  last_error?: string;
}

export interface UtilityPromptsInfo {
  config: UtilityConfig;
  prompts: UtilityPromptEntry[];
  active_categories: string[];
  top_canonical_tags: string[];
  protected_entities: string[];
  pipeline: IngestPipelineStatus;
}

export interface CloudSyncResult {
  scanned: number;
  adopted: number;
  updated: number;
  skipped: number;
  enqueued_ai: number;
  failed: number;
}

export interface BatchSummarizeStatus {
  running: boolean;
  total: number;
  done: number;
  updated: number;
  skipped: number;
  failed: number;
  current_title?: string;
  last_error?: string;
  started_at?: string;
  finished_at?: string;
}

export interface FeishuAutoDispatchConfig {
  self_command_enabled: boolean;
  self_command_reply_in_thread?: boolean;
  auto_alert_enabled: boolean;
  auto_alert_min_level: "P0" | "P1" | string;
  auto_alert_target: string;
  auto_alert_keywords?: string[];
  max_per_hour: number;
  notify_feishu: boolean;
}

export interface AutoDispatchRecord {
  id: string;
  kind: "self_command" | "auto_alert" | string;
  chat_id: string;
  chat_name: string;
  message_id: string;
  trigger: string;
  target: string;
  session_id: string;
  snippet: string;
  created_at: string;
}

export interface FeishuAutoDispatchStatus {
  config: FeishuAutoDispatchConfig;
  dispatched_this_hour: number;
  owner_open_id?: string;
  owner_name?: string;
  poller_running: boolean;
  global_search_status?: "ready" | "missing_scope" | "user_not_ready" | "idle" | string;
  global_search_hint?: string;
  recent: AutoDispatchRecord[];
}

export interface EngineSpeedStat {
  adapter: string;
  model: string;
  trust_tier: string;
  turn_count: number;
  avg_tps: number;
  p50_ttft_ms: number;
  p95_ttft_ms: number;
  avg_duration_ms: number;
  total_output_tokens: number;
}

export interface UsageBucket {
  key: string;
  label?: string;
  total_tokens: number;
  uncached_input: number;
  cache_read: number;
  cache_write: number;
  output_tokens: number;
  cost_usd: number;
  cache_hit_rate: number;
  sessions: number;
  turns: number;
}

export interface AuthPrincipal {
  subject: string;
  display_name: string;
  avatar_url?: string;
  provider: string;
  roles?: string[];
}

export interface AuthProviderInfo {
  name: string;
  mode: string;
  label: string;
  interactive: boolean;
  login_url?: string;
}

export interface AuthMeResponse {
  authenticated: boolean;
  auth_mode: "none" | "token" | "feishu_sso" | "multi" | string;
  principal?: AuthPrincipal | null;
  providers: AuthProviderInfo[];
}

export interface RoutingEngineProfile {
  name: string;
  trust_tier: "corp" | "personal" | string;
  specialty?: string;
  enabled: boolean;
}

export interface RoutingQuickRule {
  id: string;
  name: string;
  match_source?: string;
  match_project_id?: string;
  match_keywords?: string[];
  target_zone?: "corp" | "personal" | "general" | string;
  preferred_engine?: string;
  strict_lock?: boolean;
}

export interface RoutingPolicy {
  guardrail_mode: "off" | "warn" | "strict" | string;
  default_corp_engine?: string;
  default_personal_engine?: string;
  natural_rules?: string;
  engines?: Record<string, RoutingEngineProfile>;
  quick_rules?: RoutingQuickRule[];
}

export interface RoutingEvalRequest {
  surface?: string;
  project_id?: string;
  project_zone?: string;
  project_strict_lock?: boolean;
  explicit_engine?: string;
  current_zone?: string;
  prompt_text?: string;
  available_engines?: string[];
}

export interface RoutingEvalResult {
  effective_zone: "corp" | "personal" | "general" | string;
  recommended_engine?: string;
  reason: string;
  matched_rule_id?: string;
  matched_rule_name?: string;
  guard_action: "allow" | "warn" | "block" | string;
  guard_message?: string;
}

export interface UpgradeStatus {
  phase: "idle" | "draining" | "swapping" | "verifying" | "rolled_back" | "completed" | string;
  target_version?: string;
  target_binary?: string;
  running_sessions: number;
  message?: string;
  started_at?: string;
  updated_at?: string;
}

export interface HealthzInfo {
  status: string;
  version: string;
  zone: string;
  data_dir?: string;
  hostname?: string;
  ssh_host?: string;
  public_url?: string;
  base_path?: string;
  started_at?: string;
  running_sessions?: number;
  draining?: boolean;
}

// ==================== Canonical World Model (SuperAgent v2) ====================

export type CaseKind =
  | "incident"
  | "coding"
  | "rsi"
  | "group_topic"
  | "research"
  | "general";

export type CaseStatus =
  | "open"
  | "investigating"
  | "waiting_user"
  | "resolved"
  | "archived";

export type CaseRelationType =
  | "same_incident"
  | "same_root_cause"
  | "risk_cluster"
  | "follow_up_of"
  | "blocks"
  | "related";

export interface WorldCase {
  id: string;
  zone: string;
  kind: CaseKind;
  status: CaseStatus;
  priority: string;
  title: string;
  summary: string;
  next_action?: string;
  fingerprint?: string;
  entities?: string[];
  primary_session_id?: string;
  source_surface?: string;
  source_chat_id?: string;
  audience: string;
  version: number;
  created_at: string;
  updated_at: string;
  last_event_at: string;
  resolved_at?: string;
}

export interface WorldCaseEvent {
  id: string;
  case_id: string;
  session_id?: string;
  event_seq?: number;
  dedupe_key?: string;
  source?: string;
  kind: string;
  fact: string;
  occurred_at: string;
}

export interface WorldCaseRelation {
  id: string;
  case_id: string;
  target_case_id: string;
  relation: CaseRelationType;
  confidence: number;
  evidence?: string;
  confirmed: boolean;
  created_at: string;
}

export interface WorldCaseDetail {
  case: WorldCase;
  events: WorldCaseEvent[];
  relations: WorldCaseRelation[];
}

export interface WorldCounts {
  active: number;
  waiting_user: number;
  investigating: number;
  open: number;
  resolved_24h: number;
  relations: number;
}

export interface SuperRolloverSnapshot {
  id: string;
  session_id: string;
  zone: string;
  generation: number;
  trigger: string;
  context_percent: number;
  prev_native_session_id?: string;
  active_case_ids?: string[];
  world_snapshot: string;
  dialogue_horizon?: string;
  status: string;
  created_at: string;
}

export interface WorldOverview {
  zone: string;
  counts: WorldCounts;
  cases: WorldCase[];
  relations: WorldCaseRelation[];
  pending_decisions: DecisionCard[];
  recent_rollovers?: SuperRolloverSnapshot[];
  generated_at: string;
}

// ==================== Subagent Observability & Orchestration ====================

export type SubagentStatus =
  | "starting"
  | "running"
  | "deferred"
  | "retry_wait"
  | "requires_action"
  | "completed"
  | "failed"
  | "cancelled"
  | "unknown";

export interface SubagentRun {
  run_id: string;
  parent_session_id: string;
  parent_run_id?: string;
  parent_call_id?: string;
  kind: "managed_session" | "native";
  engine: string;
  native_id?: string;
  child_session_id?: string;
  delegation_id?: string;
  revision: number;
  model?: string;
  title?: string;
  task?: string;
  status: SubagentStatus;
  latest_step?: string;
  step_count?: number;
  detail_seq?: number;
  truncated?: boolean;
  duration_ms?: number;
  summary?: string;
  error?: string;
  depth?: number;
  read_only?: boolean;
  observed_at?: string;
}

export interface SubagentEventsResponse {
  events: CanonicalEvent[];
  next_after_seq: number;
  latest_seq: number;
  has_more: boolean;
  truncated: boolean;
}

export type ProviderProtocol =
  | "anthropic-messages"
  | "openai-responses"
  | "openai-completions"
  | "google-generative-ai";

export interface ProviderAuthConfig {
  type?: "bearer" | "x-api-key" | "none" | string;
  auth_header?: boolean;
  api_key_ref?: string;
  api_key_env?: string;
  api_key?: string;
  api_key_masked?: string;
  has_secret?: boolean;
  secret_source?: "inline" | "file" | "env" | "none" | string;
  clear_secret?: boolean;
}

export interface ProviderModelSpec {
  id: string;
  name?: string;
  api?: string;
  context_window?: number;
  max_tokens?: number;
  reasoning?: boolean;
  thinking_levels?: string[];
  thinking_level_map?: Record<string, unknown>;
  compat?: Record<string, unknown>;
  meta_source?: "manual" | "api" | "imported" | string;
}

export interface ModelProvider {
  id: string;
  name: string;
  preset?: string;
  protocol: ProviderProtocol | string;
  base_url: string;
  auth: ProviderAuthConfig;
  headers?: Record<string, string>;
  trust_tier: "corp" | "general" | string;
  enabled: boolean;
  models?: ProviderModelSpec[];
  default_model?: string;
  default_context_window?: number;
  default_max_tokens?: number;
  claude_model_map?: Record<string, string>;
  meter_mode?: "direct" | "transparent_proxy" | string;
  notes?: string;
  source?: string;
  created_at?: string;
  updated_at?: string;
}

export interface TargetBinding {
  target: string;
  enabled: boolean;
  provider_ids?: string[];
  explicit_selection?: boolean;
  default_provider_id?: string;
  default_model?: string;
  default_thinking?: string;
  apply_default?: boolean;
  updated_at?: string;
}

export interface ProviderTargetStatus {
  name: string;
  label: string;
  description: string;
  config_paths: string[];
  supported_protocols?: string[];
  strategy: "managed_replace" | "single_slot" | "manual_only" | "subscription_only" | string;
  supports_multi_provider: boolean;
  supports_restore: boolean;
  default_skipped: boolean;
  subscription_only: boolean;
  installed: boolean;
  auth_state: "personal_oauth" | "api_provider" | "unconfigured" | "subscription_only" | string;
  auth_detail?: string;
  protected_by_subscription: boolean;
  synced_provider_ids?: string[];
  local_provider_ids?: string[];
  unmanaged_provider_ids?: string[];
  active_provider_id?: string;
  active_model?: string;
  has_backup: boolean;
  last_synced_at?: string;
  binding: TargetBinding;
}

export interface ProviderFileChange {
  path: string;
  action: "create" | "update" | "unchanged" | string;
  summary: string;
  diff_preview?: string;
}

export interface ProviderSyncPlan {
  target: string;
  label: string;
  action: "sync" | "skip" | "blocked" | "noop" | string;
  reason?: string;
  protected_by_subscription: boolean;
  auth_state?: string;
  warnings?: string[];
  files?: ProviderFileChange[];
  providers_to_write?: string[];
  default_provider_id?: string;
  default_model?: string;
}

export interface ProviderSyncResult {
  target: string;
  label: string;
  status: "synced" | "skipped" | "blocked" | "failed" | string;
  message: string;
  protected_by_subscription: boolean;
  backup_path?: string;
  files_written?: string[];
  warnings?: string[];
  written_providers?: string[];
  synced_at?: string;
}

export interface ProviderRestoreResult {
  target: string;
  label: string;
  status: "restored" | "noop" | "unsupported" | "failed" | string;
  message: string;
  backup_path?: string;
  files?: string[];
  restored_at?: string;
}

export interface ProviderImportResult {
  imported?: ModelProvider[];
  updated?: string[];
  skipped?: string[];
  sources?: string[];
  warnings?: string[];
}

export interface ProviderProbeResult {
  provider_id: string;
  ok: boolean;
  status_code?: number;
  latency_ms: number;
  endpoint?: string;
  message?: string;
  error?: string;
  discovered_models?: string[];
  discovered_specs?: ProviderModelSpec[];
  checked_at: string;
}

export interface ProviderPresetTemplate {
  id: string;
  name: string;
  description: string;
  protocol: string;
  base_url: string;
  trust_tier: string;
  auth_type: string;
  default_env?: string;
  default_headers?: Record<string, string>;
  sample_models?: ProviderModelSpec[];
}

export interface ProvidersOverview {
  providers: ModelProvider[];
  targets: ProviderTargetStatus[];
  presets: ProviderPresetTemplate[];
  updated_at?: string;
}

export interface SlashCommandFlagSpec {
  name: string;
  short?: string;
  type: "bool" | "string";
  enum?: string[];
  required?: boolean;
  description?: string;
}

export interface SlashCommandCatalogEntry {
  name: string;
  aliases?: string[];
  bare_aliases?: string[];
  subcommands?: string[];
  group: string;
  summary: string;
  usage?: string;
  examples?: string[];
  auth: string;
  visibility: string;
  allow_in_axon_prefix?: boolean;
  needs_group_context?: boolean;
  flags?: SlashCommandFlagSpec[];
  allowed_origins?: string[];
  is_custom?: boolean;
}

export interface CustomCommandManifest {
  name: string;
  aliases?: string[];
  summary: string;
  target?: string;
  skill?: string;
  needs_group_context?: boolean;
  delivery?: "private" | "thread_confirm" | "thread_auto" | "bot_card" | string;
  template: string;
  file_path?: string;
  updated_at?: string;
  top_level_active?: boolean;
  conflict_warning?: string;
}

export interface CommandExplanation {
  input: string;
  status: "matched" | "denied" | "invalid" | "no_match" | string;
  command?: string;
  via_axon_prefix?: boolean;
  origin?: string;
  verified_owner: boolean;
  action?: string;
  execution_mode?: string;
  output_audience?: string;
  needs_group_context?: boolean;
  runtime_checks?: string[];
  error_code?: string;
  message?: string;
  summary?: string;
}

export interface CommandExplainResponse {
  explanation: CommandExplanation;
  text: string;
}

export interface SlashCommandResult {
  status: number | string;
  command?: string;
  text?: string;
  view_kind?: string;
  message?: string;
  error_code?: string;
  receipt?: {
    request_id?: string;
    status?: string;
    session_id?: string;
    approval_id?: string;
    message_id?: string;
  };
}

export interface BackupTargetConfig {
  name: string;
  type: "local" | "s3" | "gcs" | "webdav" | "rclone" | "exec" | string;
  preset?: string;
  prefix?: string;
  path?: string;
  endpoint?: string;
  region?: string;
  bucket?: string;
  path_style?: boolean;
  access_key?: string;
  access_key_env?: string;
  secret_key?: string;
  secret_key_env?: string;
  service_account_file?: string;
  service_account_json?: string;
  service_account_json_env?: string;
  access_token_env?: string;
  username?: string;
  password?: string;
  password_env?: string;
  remote?: string;
  rclone_bin?: string;
  command?: string;
  args?: string[];
  encrypted: boolean;
  passphrase_env?: string;
  passphrase_file?: string;
  created_at?: string;
  updated_at?: string;
}

export interface BackupRunRecord {
  id: string;
  target: string;
  op: "push" | "prune" | "export" | string;
  trigger: "manual" | "scheduled" | string;
  status: "success" | "failed" | string;
  snapshot_id?: string;
  file_count?: number;
  chunks_uploaded?: number;
  chunks_reused?: number;
  bytes_uploaded?: number;
  total_bytes?: number;
  deleted_chunks?: number;
  reclaimed_bytes?: number;
  duration_seconds: number;
  error?: string;
  started_at: string;
  finished_at: string;
}

export interface BackupTargetSummary {
  config: BackupTargetConfig;
  has_access_key: boolean;
  has_secret_key: boolean;
  has_password: boolean;
  has_service_account_json: boolean;
  passphrase_configured: boolean;
  last_run?: BackupRunRecord;
}

export interface BackupDataDirBreakdown {
  data_dir: string;
  hostname: string;
  db_bytes: number;
  vault_bytes: number;
  sessions_bytes: number;
  imported_bytes: number;
  other_core_bytes: number;
  total_migratable_bytes: number;
  excluded_bytes: number;
  computed_at: string;
}

export interface BackupSchedulePolicy {
  enabled: boolean;
  cadence: "hourly" | "every_6h" | "every_12h" | "daily" | "weekly" | string;
  hour: number;
  minute: number;
  weekday: number;
  targets?: string[];
  auto_prune: boolean;
  keep_last: number;
  keep_daily: number;
  keep_weekly: number;
  exclude_imported?: boolean;
  exclude_secrets?: boolean;
  last_run_at?: string;
}

export interface BackupActiveJob {
  id: string;
  op: string;
  target?: string;
  trigger: string;
  message: string;
  started_at: string;
}

export interface BackupS3PresetInfo {
  name: string;
  description: string;
  default_region: string;
  default_endpoint: string;
  path_style: boolean;
}

export interface BackupOverviewResponse {
  breakdown: BackupDataDirBreakdown;
  targets: BackupTargetSummary[];
  schedule: BackupSchedulePolicy;
  next_run_at?: string;
  active_job?: BackupActiveJob;
  recent_runs: BackupRunRecord[];
  registered_drivers: string[];
  s3_presets: BackupS3PresetInfo[];
}

export interface BackupSnapshotSummary {
  id: string;
  parent_id?: string;
  created_at: string;
  hostname: string;
  axon_version: string;
  file_count: number;
  symlink_count: number;
  total_bytes: number;
}

export interface BackupVerifyReport {
  snapshots_checked: number;
  chunks_referenced: number;
  chunks_present: number;
  chunks_verified: number;
  missing_chunks?: string[];
  corrupt_chunks?: string[];
  ok: boolean;
}

export interface BackupPruneReport {
  kept_snapshots?: string[];
  deleted_snapshots?: string[];
  deleted_chunks: number;
  reclaimed_bytes: number;
  dry_run: boolean;
}

export interface BackupExportReport {
  output_path: string;
  encrypted: boolean;
  file_count: number;
  symlink_count: number;
  uncompressed_bytes: number;
  archive_bytes: number;
  excluded_count: number;
  sqlite_schema_version: number;
}

export interface BackupStagedExportInfo {
  id: string;
  filename: string;
  download_url: string;
  expires_at: string;
  report: BackupExportReport;
}

export interface BackupUploadedImportInfo {
  id: string;
  filename: string;
  size: number;
  expires_at: string;
}

export interface BackupPathRemap {
  old_prefix: string;
  new_prefix: string;
}

export interface BackupRestoreReport {
  target_data_dir: string;
  previous_backup_dir?: string;
  source_hostname?: string;
  files_restored: number;
  symlinks_restored: number;
  bytes_restored: number;
  remapped_db_rows?: number;
  cleared_worktrees?: number;
  reset_running_sessions?: number;
  preserved_local_targets?: boolean;
  dry_run: boolean;
  warnings?: string[];
}

export interface BackupRestoreCutoverResponse {
  restore_id: string;
  status: string;
  message: string;
  report: BackupRestoreReport;
}

export interface BackupRestoreCutoverStatus {
  restore_id: string;
  phase: "restarting" | "succeeded" | "rolled_back" | "failed" | string;
  message: string;
  previous_backup_dir?: string;
  error?: string;
  updated_at: string;
}
