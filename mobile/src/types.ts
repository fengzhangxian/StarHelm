export type RouteKind = 'lan' | 'tailscale' | 'relay';

export interface RouteCandidate {
  kind: RouteKind;
  baseUrl: string;
  priority?: number;
}

export interface QRPairingPayload {
  v: number;
  hostId: string;
  hostName: string;
  hostPubKey: string;
  pairX25519Pub: string;
  pairCode: string;
  relayUrl?: string;
  routes: RouteCandidate[];
  expiresAtMs: number;
  requireCode6?: boolean;
}

export interface PairedHostRecord {
  hostId: string;
  hostName: string;
  hostPubKey: string;
  deviceId: string;
  relayUrl: string;
  lastRoutes: RouteCandidate[];
  lastConnectedAt?: number;
}

export interface MobileStationSubAgent {
  id: string;
  name: string;
  driver?: string;
  default?: boolean;
  defaultModel?: string;
  availableModels?: string[];
}

export interface MobileStationOption {
  id: string;
  name: string;
  ready: boolean;
  defaultModel?: string;
  availableModels?: string[];
  subAgents?: MobileStationSubAgent[];
}

export interface RepoEntry {
  name: string;
  path: string;
  isGit?: boolean;
}

export interface CodeReviewStats {
  enabled: boolean;
  runningCount: number;
  queuedCount: number;
  pendingCount: number;
  maxConcurrency: number;
}

export interface MobileBootstrapData {
  hostId: string;
  hostName: string;
  codeReviewEnabled: boolean;
  codeReviewStats?: CodeReviewStats;
  defaultWorkspace?: string;
  repos: RepoEntry[];
  stations: MobileStationOption[];
  dingTalkWatchGroups?: string[];
  serverTimeMs: number;
}

export type TaskStatus =
  | 'inbox'
  | 'queued'
  | 'running'
  | 'needs_me'
  | 'review'
  | 'done'
  | 'failed'
  | 'cancelled'
  | 'shelved';

export interface MobileTaskSummary {
  id: string;
  title: string;
  status: TaskStatus;
  source: string;
  sourceLabel?: string;
  dueAt?: string;
  priority: number;
  pinned?: boolean;
  repoName?: string;
  repoPath?: string;
  stationId?: string;
  model?: string;
  latestSummary?: string;
  hasCheckpoint?: boolean;
  checkpointId?: string;
  checkpointTitle?: string;
  splitCount?: number;
  splitReviewed?: boolean;
  isSplitChild?: boolean;
  updatedAt: string;
  createdAt: string;
}

export interface TaskStep {
  id?: number;
  ts?: string;
  kind: string;
  title: string;
  diff?: string;
  raw?: string;
}

export interface TaskCheckpoint {
  id: string;
  taskId: string;
  kind: string;
  title: string;
  prompt: string;
  context?: string;
  command?: string;
  options?: string[];
  multiSelect?: boolean;
  highRisk?: boolean;
  resolvedAt?: string;
  resolution?: string;
}

export interface CheckpointAdvice {
  taskId: string;
  checkpointId: string;
  questionTitle?: string;
  questionPrompt?: string;
  summary: string;
  recommendedOption?: string;
  riskLevel: 'low' | 'medium' | 'high' | string;
  consequence: string;
  autoApproveSafe?: boolean;
  engine?: string;
  generatedAt?: string;
}

export interface SplitRoleAssignee {
  id: string;
  name: string;
}

export interface TaskMemberOption {
  id: string;
  name: string;
  role?: string;
}

export interface YunxiaoWorkitemTypeOption {
  id: string;
  name: string;
  category: string; // 'Task' | 'Req' | 'Bug'
}

export interface SplitRefFile {
  id?: string;
  name: string;
  storedPath: string;
  isImage?: boolean;
  source?: string;
  previewUrl?: string;
}

export interface SplitRevisionTurn {
  round: number;
  prompt?: string;
  rationale?: string;
  itemSummaries?: string[];
}

export interface SplitChildRecord {
  id: string;
  title: string;
  role: string;
  roleLabel?: string;
  serviceName?: string;
  description?: string;
  acceptance?: string;
  yunxiaoDescription?: string;
  rationale?: string;
  ownerScope: string; // 'self' | 'other'
  assigneeId?: string;
  assigneeName?: string;
  workitemCategory?: string; // 'Task' | 'Req' | 'Bug'
  workitemTypeId?: string;
  workitemTypeName?: string;
  yunxiaoOrgId?: string;
  yunxiaoProjectId?: string;
  yunxiaoId?: string;
  yunxiaoSerial?: string;
  yunxiaoUrl?: string;
  yunxiaoStatus?: string;
  relationType?: string; // 'PARENT_CHILD' | 'ASSOCIATED'
  localTaskId?: string;
  dependsOnChildIds?: string[];
  dependsOnLabels?: string[];
  syncError?: string;
  createdAt?: string;
  statusUpdatedAt?: string;
}

export interface SubtaskSplitItem {
  title: string;
  description: string;
  acceptance?: string;
  yunxiaoDescription?: string;
  dependsOnIndex: number;
  role?: string;
  roleLabel?: string;
  serviceName?: string;
  rationale?: string;
  warning?: string;
  locked?: boolean;
  ownerScope?: string; // 'self' | 'other'
  assigneeId?: string;
  assigneeName?: string;
  createYunxiao?: boolean;
  createLocalTask?: boolean;
  workitemCategory?: string; // 'Task' | 'Req' | 'Bug'
  workitemTypeId?: string;
  workitemTypeName?: string;
  yunxiaoProjectId?: string;
}

export interface YunxiaoProjectOption {
  id: string;
  name: string;
}

export interface SubtaskSplitProposal {
  taskId: string;
  mode?: 'requirement' | 'steps' | string;
  items: SubtaskSplitItem[];
  rationale?: string;
  warnings?: string[];
  engine?: string;
  station?: string;
  subAgent?: string;
  model?: string;
  effort?: string;
  repoPath?: string;
  codeInspected?: boolean;
  inspectedRepos?: string[];
  syncedCommentCount?: number;
  autoRefFiles?: SplitRefFile[];
  projectRuleKey?: string;
  projectSplitRules?: string;
  historyMatchCount?: number;
  canCreateYunxiao?: boolean;
  yunxiaoOrgId?: string;
  yunxiaoProjectId?: string;
  yunxiaoProjectName?: string;
  yunxiaoProjects?: YunxiaoProjectOption[];
  currentUserId?: string;
  currentUserName?: string;
  members?: TaskMemberOption[];
  workitemTypes?: YunxiaoWorkitemTypeOption[];
  defaultTaskTypeId?: string;
  defaultReqTypeId?: string;
  defaultBugTypeId?: string;
  savedRoleAssignees?: Record<string, SplitRoleAssignee>;
}

export type SplitJobStatus =
  | 'queued'
  | 'preparing'
  | 'analyzing'
  | 'ready'
  | 'applying'
  | 'done'
  | 'failed'
  | 'cancelled';

export interface SplitJobSummary {
  taskId: string;
  taskTitle: string;
  source?: string;
  sourceLabel?: string;
  sourceProject?: string;
  status: SplitJobStatus;
  stage?: string;
  round: number;
  mode?: string;
  itemCount: number;
  selfOnly?: boolean;
  engine?: string;
  error?: string;
  notice?: string;
  yunxiaoCreated?: number;
  yunxiaoFailed?: number;
  localCreated?: number;
  createdAt?: string;
  startedAt?: string;
  updatedAt?: string;
  finishedAt?: string;
}

export interface SplitJob {
  taskId: string;
  taskTitle: string;
  source?: string;
  sourceLabel?: string;
  sourceProject?: string;
  status: SplitJobStatus;
  stage?: string;
  round: number;
  mode?: string;
  options?: Record<string, unknown>;
  proposal?: SubtaskSplitProposal | null;
  draftItems?: SubtaskSplitItem[];
  history?: Array<{
    round: number;
    prompt?: string;
    proposal?: SubtaskSplitProposal | null;
    items?: SubtaskSplitItem[];
    createdAt?: string;
  }>;
  files?: SplitRefFile[];
  removedFilePaths?: string[];
  projectRuleKey?: string;
  projectRulesDraft?: string;
  applyResult?: ApplyTaskSplitResult | null;
  engine?: string;
  error?: string;
  notice?: string;
  createdAt?: string;
  startedAt?: string;
  updatedAt?: string;
  finishedAt?: string;
}

export interface BatchSplitStartResult {
  started?: SplitJobSummary[];
  skipped?: string[];
  errors?: Record<string, string>;
  jobs?: SplitJobSummary[];
}

export interface ApplyTaskSplitResult {
  created?: Array<{ id: string; title: string }>;
  splitChildren?: SplitChildRecord[];
  yunxiaoCreated?: number;
  yunxiaoFailed?: number;
  warnings?: string[];
}

export interface MobileTaskDetail {
  id: string;
  title: string;
  description?: string;
  st: TaskStatus;
  source?: string;
  srcLbl?: string;
  sourceUrl?: string;
  sourceProject?: string;
  due?: string;
  bay?: string;
  bayName?: string;
  model?: string;
  effort?: string;
  repo?: string;
  repoPath?: string;
  workspacePath?: string;
  summary?: string;
  verifyResult?: string;
  caveats?: string;
  latestProgress?: string;
  lastError?: string;
  steps?: TaskStep[];
  activeCheckpoint?: TaskCheckpoint | null;
  liveScreen?: string;
  queuedMessages?: Array<{ id: string; text: string; createdAt?: string }>;
  files?: Array<{ path: string; added?: number; deleted?: number }>;
  comments?: Array<{ id?: string; author?: string; content: string; createdAt?: string }>;
  splitChildren?: SplitChildRecord[];
  splitReviewed?: boolean;
  splitReviewNote?: string;
  attachments?: Array<{
    id?: string;
    name: string;
    storedPath?: string;
    path?: string;
    sizeBytes?: number;
    size?: number;
    mimeType?: string;
  }>;
  sourceMedia?: Array<{
    id: string;
    name?: string;
    kind?: string;
    mimeType?: string;
    sizeBytes?: number;
    localPath?: string;
    remoteUrl?: string;
    previewUrl?: string;
    inline?: boolean;
  }>;
}

export interface CodeReviewFinding {
  id: string;
  severity: 'blocker' | 'suggestion';
  filePath: string;
  line: number;
  title: string;
  detail: string;
  suggestion?: string;
  included: boolean;
  inlineValid?: boolean;
  published?: boolean;
  isDraft?: boolean;
}

export interface CodeReviewItem {
  id: string;
  repoName: string;
  localId: string;
  title: string;
  displayTitle: string;
  url?: string;
  authorName?: string;
  sourceBranch?: string;
  targetBranch?: string;
  status: string;
  verdict?: string;
  highRisk?: boolean;
  riskFlags?: string[];
  changedFiles?: number;
  addedLines?: number;
  deletedLines?: number;
  summary: string;
  writebackNote?: string;
  findings?: CodeReviewFinding[];
  diffPreview?: string;
  updatedAt?: string;
}

export type ThemeId =
  | 'obsidian'
  | 'midnight_emerald'
  | 'amber_noir'
  | 'tokyo_dusk'
  | 'graphite_mono'
  | 'frost_glass'
  | 'warm_paper'
  | 'sage_mist';

export type ThemePreference = 'system' | ThemeId | 'dark' | 'light';

export type FontPreset = 'modern' | 'compact' | 'serif' | 'mono';
export type FontScale = 92 | 100 | 108 | 116;

export interface TypographyPrefs {
  fontPreset: FontPreset;
  fontScale: FontScale;
}

export interface UpdatePrefs {
  autoCheck: boolean;
  ignoredVersion?: string;
}

export interface UpdateCheckResult {
  currentVersion: string;
  currentBuildCode?: string;
  latestVersion: string;
  hasUpdate: boolean;
  releaseName: string;
  releaseNotes: string;
  publishedAt: string;
  releaseUrl: string;
  assetName?: string;
  assetUrl?: string;
  assetSize?: number;
  checksumUrl?: string;
}

export interface UpdateDownloadProgress {
  stage: 'downloading' | 'verifying' | 'installing' | 'done';
  percent: number;
  downloadedBytes: number;
  totalBytes: number;
  message: string;
}

export interface NotificationPrefs {
  notifyCheckpoint: boolean;
  notifyDone: boolean;
  notifyCodeReview: boolean;
  soundEnabled?: boolean;
  vibrateEnabled?: boolean;
  dndStart: string;
  dndEnd: string;
}

export interface MobileFeaturePrefs {
  aiSplitEnabled: boolean;
  codeReviewEnabled: boolean;
}

export type AutomationTriggerKind = 'cron' | 'interval' | 'daily' | 'weekly' | 'manual' | 'event';

export interface AutomationTrigger {
  kind: AutomationTriggerKind;
  cronExpr?: string;
  intervalMinutes?: number;
  timeOfDay?: string; // HH:MM
  weekdays?: number[]; // 0=Sun..6=Sat
  eventKind?: 'task_completed' | 'task_failed' | string;
}

export type AutomationCallbackKind = 'webhook' | 'dingtalk' | 'notify' | 'create_task';

export interface AutomationCallback {
  id: string;
  kind: AutomationCallbackKind;
  enabled: boolean;
  onStatus?: 'all' | 'completed' | 'failed' | string;
  url?: string;
  headers?: Record<string, string>;
  secret?: string;
  dingTalkTarget?: string;
  dingTalkMode?: 'group' | 'dm' | string;
  followUpTitle?: string;
  followUpPrompt?: string;
}

export interface AutomationRule {
  id: string;
  name: string;
  description?: string;
  enabled: boolean;
  trigger: AutomationTrigger;
  prompt: string;
  stationId: string;
  subAgent?: string;
  model?: string;
  effort?: string;
  repoPath?: string;
  isCodeTask: boolean;
  permissionMode?: 'readonly' | 'editable' | 'autonomous_local' | string;
  sandbox?: string;
  autoAccept?: boolean;
  skipIfRunning?: boolean;
  callbacks?: AutomationCallback[];
  lastRunAt?: string | null;
  nextRunAt?: string | null;
  lastStatus?: 'running' | 'completed' | 'failed' | '' | string;
  runCount?: number;
  createdAt?: string;
  updatedAt?: string;
}

export interface AutomationCallbackResult {
  callbackId: string;
  kind: string;
  success: boolean;
  statusCode?: number;
  detail?: string;
  sentAt?: string;
}

export interface AutomationRun {
  id: string;
  automationId: string;
  automationName: string;
  triggerReason: string;
  taskId?: string;
  status: 'running' | 'completed' | 'failed' | string;
  startedAt: string;
  finishedAt?: string | null;
  durationSec?: number;
  summary?: string;
  error?: string;
  callbackResults?: AutomationCallbackResult[];
}

export interface AutomationTemplate {
  id: string;
  name: string;
  category: string;
  description: string;
  triggerType: string;
  cronExpr?: string;
  intervalMin?: number;
  prompt: string;
  callbackHint?: string;
  rule: AutomationRule;
}

export interface ConnectionSnapshot {
  state: 'disconnected' | 'connecting' | 'connected' | 'offline';
  routeKind?: RouteKind;
  baseUrl?: string;
  latencyMs?: number;
  lastSyncedAt?: number;
  error?: string;
}
