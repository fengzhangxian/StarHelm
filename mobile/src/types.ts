export type RouteKind = 'lan' | 'tailscale' | 'relay';

export interface RouteCandidate {
  kind: RouteKind;
  baseUrl: string;
  priority?: number;
}

export type RouteCandidateInput = RouteCandidate | string;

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
  spaceId?: string;
  role?: string;
  activeRuns?: number;
  online?: boolean;
  connectEnabled?: boolean;
  mobileConnectEnabled?: boolean;
}

export interface MobilePeerStationInfo {
  id: string;
  name: string;
  ready?: boolean;
  defaultModel?: string;
  subAgents?: string[];
}

export interface MobilePeerRepoEntry {
  canonicalId: string;
  name: string;
}

export interface MobileSpacePeer {
  hostId: string;
  hostName: string;
  customName?: string;
  role?: string;
  hostPubKey: string;
  online: boolean;
  connectEnabled?: boolean;
  mobileConnectEnabled?: boolean;
  activeRuns: number;
  maxConcurrency?: number;
  readyStations?: MobilePeerStationInfo[];
  repoEntries?: MobilePeerRepoEntry[];
  mappedRepos?: string[];
  routes: RouteCandidateInput[];
  lastHeartbeat?: string;
}

export interface MobileSpaceMember {
  hostId: string;
  hostName: string;
  customName?: string;
  role?: string;
  online?: boolean;
  joinedAt?: string;
}

export type SyncPeerProfile = MobileSpacePeer;
export type SyncSpaceMemberInfo = MobileSpacePeer;

export interface MobileHandoffTaskResult {
  ok: boolean;
  taskId: string;
  worktreePath?: string;
  handoffContext?: string;
  ownerHostId?: string;
  ownerHostName?: string;
}

export type SyncExecMode = 'auto' | 'ordered' | 'round_robin' | 'random' | 'least_busy';

export interface MobileSyncSpaceInfo {
  spaceId: string;
  groupEpoch: number;
  mailboxKind: string;
  relayUrl?: string;
  peers: MobileSpacePeer[];
  members?: MobileSpaceMember[];
  memberAliases?: Record<string, string>;
  preferredExecHostId?: string;
  preferredExecHostOnline?: boolean;
  execMode?: SyncExecMode | string;
  execHostOrder?: string[];
  activeExecHostId?: string;
}

export interface PendingOutboxItem {
  id: string;
  clientRequestId: string;
  action: string;
  payload: Record<string, unknown>;
  syncKey?: string;
  spaceId?: string;
  createdAt: number;
}

export interface OfflineMailboxConfig {
  enabled: boolean;
  spaceId: string;
  epoch: number;
  mailboxKind: 'relay' | 'webdav' | string;
  baseUrl: string;
  epochKeyB64: string;
  mobileDeviceId: string;
  webdavUsername?: string;
  webdavPassword?: string;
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
  description?: string;
  excludeFromSplit?: boolean;
}

export interface CodeReviewStats {
  enabled: boolean;
  runningCount: number;
  queuedCount: number;
  pendingCount: number;
  maxConcurrency: number;
}

export interface SplitRoleConfig {
  id: string;
  label: string;
  ownerScope: 'self' | 'other' | string;
  tone?: string;
}

export interface SplitMemberProfile {
  id: string;
  name: string;
  roles?: string[];
  responsibility: string;
}

export type SplitAmbiguityPolicy = 'draft_with_warning' | 'clarify_first';

export interface SplitClarificationItem {
  id: string;
  severity: 'blocking' | 'advisory' | string;
  question: string;
  impact?: string;
  defaultAssumption?: string;
  suggestedOwner?: string;
  evidence?: string;
  confidence?: 'high' | 'medium' | 'low' | string;
  resolved?: boolean;
  ignored?: boolean;
  answer?: string;
  syncedTo?: string[];
}

export interface SplitClarificationDismissed {
  id?: string;
  question: string;
  reason?: string;
}

export interface SplitClarificationReport {
  clarity?: 'clear' | 'minor_gaps' | 'needs_clarification' | string;
  summary?: string;
  policyApplied?: string;
  draftHeld?: boolean;
  reviewRound?: number;
  items?: SplitClarificationItem[];
  dismissedItems?: SplitClarificationDismissed[];
  lastSyncedAt?: string;
  lastSyncedTo?: string[] | string;
}

export interface MobileBootstrapData {
  hostId: string;
  hostName: string;
  codeReviewEnabled: boolean;
  codeReviewStats?: CodeReviewStats;
  defaultWorkspace?: string;
  repos: RepoEntry[];
  stations: MobileStationOption[];
  splitRoles?: SplitRoleConfig[];
  splitMemberProfiles?: SplitMemberProfile[];
  splitMaxConcurrency?: number;
  splitAmbiguityPolicy?: SplitAmbiguityPolicy;
  dingTalkWatchGroups?: string[];
  yunxiaoUserId?: string;
  yunxiaoUserName?: string;
  dwsReady?: boolean;
  dwsReason?: string;
  syncSpace?: MobileSyncSpaceInfo;
  memberAliases?: Record<string, string>;
  calendarHolidays?: Record<string, 'off' | 'work'>;
  serverTimeMs: number;
}

export type TaskStatus =
  | 'inbox'
  | 'queued'
  | 'running'
  | 'needs_me'
  | 'paused'
  | 'review'
  | 'done'
  | 'failed'
  | 'cancelled'
  | 'shelved'
  | 'archived';

export interface MobileWidgetAttachment {
  id: string;
  name: string;
  kind: 'image' | 'file' | string;
  mimeType?: string;
  target?: string;
  previewUrl?: string;
  sizeBytes?: number;
}

export interface MobileTaskSummary {
  id: string;
  title: string;
  description?: string;
  attachments?: MobileWidgetAttachment[];
  status: TaskStatus;
  source: string;
  sourceLabel?: string;
  sourceStatus?: string;
  sourceAssignee?: string;
  tags?: string[];
  startAt?: string;
  dueAt?: string;
  priority: number;
  pinned?: boolean;
  starred?: boolean;
  linkedCount?: number;
  pendingLinkedCount?: number;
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
  releaseStage?: string;
  releaseDeployMode?: string;
  waitingGateStepId?: string;
  waitingGateTitle?: string;
  syncKey?: string;
  ownerHostId?: string;
  ownerHostName?: string;
  targetHostId?: string;
  handedOffTo?: string;
  handedOffAt?: string;
  parentBatchId?: string;
  scheduledDispatchAt?: string;
  screenBlobSha256?: string;
  stepsBlobSha256?: string;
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
  username?: string;
  role?: string;
}

export interface TaskStatusOption {
  id: string;
  name: string;
  category?: string;
  final?: boolean;
}

export interface TaskCommentItem {
  id?: string;
  author?: string;
  authorId?: string;
  content: string;
  createdAt?: string;
  createdAtMs?: number;
  source?: string;
  isMine?: boolean;
  replyToId?: string;
  replyToAuthor?: string;
  edited?: boolean;
}

export interface TaskRemoteMeta {
  taskId: string;
  source: string;
  description?: string;
  comments?: TaskCommentItem[];
  sourceMedia?: MobileTaskDetail['sourceMedia'];
  statuses?: TaskStatusOption[];
  members?: TaskMemberOption[];
  currentStatus?: string;
  currentStatusId?: string;
  currentAssignee?: string;
  supportsAssignee?: boolean;
  supportsStatus?: boolean;
  supportsStartDue?: boolean;
  supportsTags?: boolean;
  supportsProgress?: boolean;
  supportsPriority?: boolean;
  notice?: string;
}

export interface TaskEditPatch {
  title?: string;
  description?: string;
  extraNotes?: string;
  startAt?: string;
  due?: string;
  priority?: number;
  tags?: string[];
  assignee?: string;
  assigneeId?: string;
  reclaimToSelf?: boolean;
  statusId?: string;
  statusName?: string;
  progress?: number;
  hasProgress?: boolean;
}

export interface DingTalkMention {
  openDingTalkId: string;
  name: string;
}

export interface DingTalkGroupOption {
  id: string;
  name: string;
  memberCount?: number;
  lastMsgAt?: string;
}

export interface DingTalkPersonOption {
  openDingTalkId: string;
  name: string;
  nick?: string;
  displayName?: string;
  role?: string;
  groupName?: string;
}

export interface DingTalkTargetSuggestion {
  mode: 'group' | 'dm' | string;
  id?: string;
  name: string;
  reason?: string;
}

export interface DingTalkReplyContext {
  taskId: string;
  sourceMode: 'group' | 'dm' | 'none' | string;
  targetMode: 'group' | 'dm' | string;
  targetName?: string;
  targetId?: string;
  targetReason?: string;
  canQuote?: boolean;
  refConvId?: string;
  refMsgId?: string;
  refSenderId?: string;
  refSenderName?: string;
  refText?: string;
  defaultMention?: DingTalkMention | null;
  defaultMentions?: DingTalkMention[];
  groupMembers?: DingTalkPersonOption[];
  suggestedTargets?: DingTalkTargetSuggestion[];
  suggestedDraft?: string;
  draftSource?: 'reply_block' | 'latest_turn' | 'summary' | string;
  draftSourceNote?: string;
  draftRevision?: string;
  latestAgentText?: string;
  suggestAutoPolish?: boolean;
}

export interface DingTalkDirectory {
  groups: DingTalkGroupOption[];
  people: DingTalkPersonOption[];
}

export interface DingTalkVoiceProfile {
  ready: boolean;
  learning?: boolean;
  summary?: string;
  styleGuide?: string;
  traits?: string[];
  frequentPhrases?: string[];
  avoidPatterns?: string[];
  representativeExamples?: string[];
  sampleCount: number;
  learnedSampleCount: number;
  engine?: string;
  updatedAt?: string;
  lastCollectAt?: string;
  lastError?: string;
}

export interface PolishReplyRequest {
  taskId: string;
  draft: string;
  style: string;
  customPrompt?: string;
  target?: string;
  engine?: string;
}

export interface PolishReplyResult {
  reply: string;
  engine?: string;
  styleLabel?: string;
  fallback?: boolean;
  errorDetail?: string;
}

export interface DingTalkReplyAttachment {
  name: string;
  path?: string;
  mimeType?: string;
  sizeBytes?: number;
  isImage?: boolean;
  dataBase64?: string;
}

export interface DingTalkReplyRequest {
  taskId: string;
  targetMode: 'group' | 'dm';
  target: string;
  targetId?: string;
  content: string;
  attachments?: DingTalkReplyAttachment[];
  aiTag?: boolean;
  quote?: boolean;
  refMsgId?: string;
  refConvId?: string;
  refSenderId?: string;
  mentions?: DingTalkMention[];
  atAll?: boolean;
}

export interface DingTalkReplyResult {
  sent: boolean;
  method?: string;
  target?: string;
  message?: string;
  sentAttachments?: number;
  attachmentErrors?: string[];
  clipboardText?: string;
  raw?: string;
}

export interface YunxiaoWorkitemTypeOption {
  id: string;
  name: string;
  category: string; // 'Task' | 'Req' | 'Bug'
  subCompatible?: boolean;
  systemDefault?: boolean;
}

export interface YunxiaoSprintOption {
  id: string;
  name: string;
  status?: string; // 'DOING' | 'TODO' | 'ARCHIVED'
  startDate?: string;
  endDate?: string;
}

export interface YunxiaoVersionOption {
  id: string;
  name: string;
  status?: string;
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
  assigneeReason?: string; // local-only reference, never written to Yunxiao
  workitemCategory?: string; // 'Task' | 'Req' | 'Bug'
  workitemTypeId?: string;
  workitemTypeName?: string;
  sprintId?: string;
  sprintName?: string;
  versionIds?: string[];
  participantIds?: string[];
  trackerIds?: string[];
  verifierId?: string;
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
  attachments?: SplitRefFile[];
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
  assigneeReason?: string; // local-only reference, never written to Yunxiao
  createYunxiao?: boolean;
  createLocalTask?: boolean;
  workitemCategory?: string; // 'Task' | 'Req' | 'Bug'
  workitemTypeId?: string;
  workitemTypeName?: string;
  sprintId?: string;
  sprintName?: string;
  versionIds?: string[];
  participantIds?: string[];
  trackerIds?: string[];
  verifierId?: string;
  yunxiaoProjectId?: string;
  attachments?: SplitRefFile[];
}

export interface YunxiaoProjectOption {
  id: string;
  name: string;
}

export interface SplitMergedTaskSummary {
  id: string;
  title: string;
  source?: string;
  sourceLabel?: string;
  sourceProject?: string;
}

export interface SplitRelatedTaskHint {
  taskId: string;
  serial?: string;
  title: string;
  relation: 'parent' | 'child' | 'sibling' | string;
  splitChildrenCount?: number;
  splitJobStatus?: string;
  splitReviewed?: boolean;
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
  sprints?: YunxiaoSprintOption[];
  defaultSprintId?: string;
  versions?: YunxiaoVersionOption[];
  splitRoles?: SplitRoleConfig[];
  mergedTasks?: SplitMergedTaskSummary[];
  relatedSplitTasks?: SplitRelatedTaskHint[];
  splitMemberProfiles?: SplitMemberProfile[];
  savedRoleAssignees?: Record<string, SplitRoleAssignee>;
  clarification?: SplitClarificationReport | null;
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
  clarificationCount?: number;
  blockingClarificationCount?: number;
  draftHeld?: boolean;
  selfOnly?: boolean;
  engine?: string;
  ownerHostId?: string;
  error?: string;
  notice?: string;
  yunxiaoCreated?: number;
  yunxiaoFailed?: number;
  localCreated?: number;
  mergedTasks?: SplitMergedTaskSummary[];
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
  mergedTasks?: SplitMergedTaskSummary[];
  applyResult?: ApplyTaskSplitResult | null;
  engine?: string;
  ownerHostId?: string;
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

export interface LinkedContextItem {
  id: string;
  kind: 'dingtalk' | 'yunxiao' | string;
  state: 'confirmed' | 'suggested' | 'dismissed' | string;
  matchType?: string;
  confidence?: number;
  reason?: string;
  title?: string;
  summary?: string;
  detail?: string;
  author?: string;
  channel?: string;
  sourceRef?: string;
  externalId?: string;
  remoteUrl?: string;
  remoteStatus?: string;
  cid?: string;
  msgId?: string;
  commentCount?: number;
  lastCommentId?: string;
  media?: Array<{
    id: string;
    name: string;
    kind: string;
    localPath?: string;
    remoteUrl?: string;
    previewUrl?: string;
  }>;
  occurredAt?: string;
  linkedAt?: string;
  updatedAt?: string;
  fedToAgentAt?: string;
}

export interface MobileTaskDetail {
  id: string;
  title: string;
  syncKey?: string;
  ownerHostId?: string;
  ownerHostName?: string;
  targetHostId?: string;
  scheduledDispatchAt?: string;
  screenBlobSha256?: string;
  stepsBlobSha256?: string;
  description?: string;
  extraNotes?: string;
  st: TaskStatus;
  source?: string;
  externalId?: string;
  srcLbl?: string;
  sourceUrl?: string;
  sourceProject?: string;
  sourceProjectId?: string;
  sourceOrgId?: string;
  sourceStatus?: string;
  sourceStatusId?: string;
  sourceRequester?: string;
  sourceChannel?: string;
  sourceAssignee?: string;
  sourceAssigneeId?: string;
  sourceCreatedAt?: string;
  sourceCategory?: string;
  dingTalkAnchor?: string;
  dingTalkConvType?: string;
  dingTalkSenderId?: string;
  priority?: number;
  startAt?: string;
  due?: string;
  tags?: string[];
  progress?: number;
  pinned?: boolean;
  starred?: boolean;
  linkedContexts?: LinkedContextItem[];
  handedOffTo?: string;
  handedOffToId?: string;
  fields?: Array<{ k: string; v: string }>;
  wb?: string;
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
  files?: Array<{ name?: string; path?: string; add?: string; del?: string; added?: number; deleted?: number }>;
  comments?: TaskCommentItem[];
  splitChildren?: SplitChildRecord[];
  splitReviewed?: boolean;
  splitReviewNote?: string;
  isSplitChild?: boolean;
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
    remoteId?: string;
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

export interface CodeReviewFileStat {
  path: string;
  oldPath?: string;
  newFile?: boolean;
  deleted?: boolean;
  renamed?: boolean;
  added?: number;
  deletedLines?: number;
}

export interface CodeReviewHistoryRound {
  round: number;
  commitSha?: string;
  verdict?: string;
  summary?: string;
  changeBrief?: string;
  submittedAs?: string;
  reviewedAt?: string;
  findings?: CodeReviewFinding[];
}

export interface CodeReviewItem {
  id: string;
  repoName: string;
  repoPath?: string;
  localId: string;
  title: string;
  displayTitle: string;
  description?: string;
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
  linkedTaskId?: string;
  linkedWorkitemSerial?: string;
  linkedWorkitemTitle?: string;
  linkedWorkitemUrl?: string;
  linkedWorkitemSummary?: string;
  changeBrief?: string;
  summary: string;
  writebackNote?: string;
  errorMsg?: string;
  stage?: string;
  progressText?: string;
  completedBatches?: number;
  totalBatches?: number;
  startedAt?: string;
  engine?: string;
  reviewerHostId?: string;
  durationMs?: number;
  lastReviewedAt?: string;
  findings?: CodeReviewFinding[];
  files?: CodeReviewFileStat[];
  history?: CodeReviewHistoryRound[];
  diffPreview?: string;
  updatedAt?: string;
}

export type ThemeId =
  | 'obsidian'
  | 'midnight_emerald'
  | 'amber_noir'
  | 'tokyo_dusk'
  | 'graphite_mono'
  | 'morandi_mist'
  | 'cedar_ash'
  | 'warm_taupe'
  | 'smoky_lavender'
  | 'ink_pewter'
  | 'clay_umber'
  | 'olive_slate'
  | 'deep_fjord'
  | 'frost_glass'
  | 'warm_paper'
  | 'sage_mist'
  | 'oat_linen'
  | 'mist_celadon'
  | 'cloud_slate'
  | 'ash_rose'
  | 'stone_alabaster'
  | 'wisteria_fog'
  | 'reed_sage'
  | 'parchment_clay';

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
  syncKey?: string;
  runOnHostId?: string;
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
  repoCanonicalId?: string;
  isCodeTask: boolean;
  permissionMode?: 'readonly' | 'editable' | 'autonomous_local' | string;
  sandbox?: string;
  autoAccept?: boolean;
  skipIfRunning?: boolean;
  maxRetainRuns?: number;
  maxRetainDays?: number;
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
  hostId?: string;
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

export interface AutomationDraftRequest {
  description: string;
  currentDraft?: AutomationRule | null;
  history?: string[];
  preferredEngine?: string;
  requestId?: string;
}

export interface AutomationDraftResult {
  rule: AutomationRule;
  summary: string;
  engine: string;
  fallback?: boolean;
  errorDetail?: string;
  nextRunHint?: string;
}

export interface ChatReference {
  kind: 'task' | 'codereview' | string;
  id: string;
  label: string;
  sub?: string;
}

export interface ChatAttachment {
  id: string;
  name: string;
  mimeType?: string;
  path?: string;
  size?: number;
  isImage?: boolean;
}

export interface ChatMessage {
  id: string;
  sessionId: string;
  role: 'user' | 'assistant' | string;
  content: string;
  attachments?: ChatAttachment[];
  refs?: ChatReference[];
  engine?: string;
  durationMs?: number;
  stopped?: boolean;
  error?: string;
  createdAt: string;
}

export interface ChatQueuedMessage {
  id: string;
  content: string;
  attachments?: ChatAttachment[];
  refs?: ChatReference[];
  createdAt: string;
}

export interface ChatSession {
  id: string;
  title: string;
  pinned?: boolean;
  stationId?: string;
  subAgent?: string;
  model?: string;
  effort?: string;
  repoPath?: string;
  includeWorkspaceCtx: boolean;
  lastPreview?: string;
  messageCount?: number;
  running?: boolean;
  remoteRunning?: boolean;
  activeHostId?: string;
  queuedMessages?: ChatQueuedMessage[];
  createdAt: string;
  updatedAt: string;
}

export interface ChatSessionDetail {
  session: ChatSession;
  messages: ChatMessage[];
  running?: boolean;
  remoteRunning?: boolean;
  activeHostId?: string;
  streamingText?: string;
  streamingEngine?: string;
}

export interface ConnectionSnapshot {
  state: 'disconnected' | 'connecting' | 'connected' | 'offline';
  routeKind?: RouteKind;
  baseUrl?: string;
  latencyMs?: number;
  lastSyncedAt?: number;
  error?: string;
}
