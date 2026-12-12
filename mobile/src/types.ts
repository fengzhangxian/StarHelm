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

export interface MobileTaskDetail {
  id: string;
  title: string;
  description?: string;
  st: TaskStatus;
  source?: string;
  srcLbl?: string;
  bay?: string;
  bayName?: string;
  model?: string;
  effort?: string;
  repo?: string;
  repoPath?: string;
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
  attachments?: Array<{ id?: string; name: string; path: string; size?: number; mimeType?: string }>;
  sourceMedia?: Array<{ id: string; name?: string; kind?: string; mimeType?: string; localPath?: string }>;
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

export type ThemePreference = 'system' | 'dark' | 'light';

export interface NotificationPrefs {
  notifyCheckpoint: boolean;
  notifyDone: boolean;
  notifyCodeReview: boolean;
  dndStart: string;
  dndEnd: string;
}

export interface ConnectionSnapshot {
  state: 'disconnected' | 'connecting' | 'connected' | 'offline';
  routeKind?: RouteKind;
  baseUrl?: string;
  latencyMs?: number;
  lastSyncedAt?: number;
  error?: string;
}
