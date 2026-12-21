import { sha256 } from '@noble/hashes/sha2';
import { bytesToHex } from '@noble/hashes/utils';
import type { UpdateCheckResult, UpdateDownloadProgress } from '../types';

export const UPDATE_REPO = 'fengzhangxian/StarHelm';
export const RELEASES_API_URL = `https://api.github.com/repos/${UPDATE_REPO}/releases?per_page=15`;
export const RELEASES_PAGE_URL = `https://github.com/${UPDATE_REPO}/releases`;
export const UPDATE_HASH_CHUNK_BYTES = 512 * 1024;
const CHECKSUM_FETCH_TIMEOUT_MS = 14000;
const MAX_CHECKSUMS_TXT_BYTES = 512 * 1024;

export type FileChunkBase64Reader = (
  uri: string,
  position: number,
  length: number,
) => Promise<string>;

const B64_DECODE_TABLE = (() => {
  const table = new Int16Array(128).fill(-1);
  const std = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';
  for (let i = 0; i < std.length; i++) table[std.charCodeAt(i)] = i;
  return table;
})();

function decodeBase64Bytes(b64: string): Uint8Array {
  const clean = String(b64 || '')
    .replace(/[\r\n\s]+/g, '')
    .replace(/=+$/, '');
  if (!clean) return new Uint8Array(0);
  const outLen = Math.floor((clean.length * 3) / 4);
  const out = new Uint8Array(outLen);
  let p = 0;
  let buf = 0;
  let bits = 0;
  for (let i = 0; i < clean.length; i++) {
    const code = clean.charCodeAt(i);
    if (code >= 128 || B64_DECODE_TABLE[code] < 0) {
      throw new Error('校验安装包时 Base64 分片解码失败');
    }
    buf = (buf << 6) | B64_DECODE_TABLE[code];
    bits += 6;
    if (bits >= 8) {
      bits -= 8;
      out[p++] = (buf >>> bits) & 0xff;
    }
  }
  return out.subarray(0, p);
}

/**
 * Validates that an update download/checksum URL uses strict HTTPS and belongs to
 * the trusted GitHub release host allowlist (`github.com`, `*.github.com`,
 * `githubusercontent.com`, `*.githubusercontent.com`).
 */
export function validateUpdateDownloadUrl(raw?: string | null): string {
  const trimmed = String(raw ?? '').trim();
  if (!trimmed) {
    throw new Error('更新下载地址为空，已拒绝下载');
  }
  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    throw new Error('更新下载地址格式无效，已拒绝下载');
  }
  if (parsed.protocol !== 'https:') {
    throw new Error(`更新下载地址仅允许 HTTPS 协议（当前为 ${parsed.protocol}）`);
  }
  if (parsed.username || parsed.password) {
    throw new Error('更新下载地址不允许包含内嵌凭据');
  }
  const host = parsed.hostname.toLowerCase();
  const isValidHostFormat = !!host && !host.startsWith('.') && !host.endsWith('.') && !host.includes('..');
  const isAllowedHost =
    isValidHostFormat &&
    (host === 'github.com' ||
      host.endsWith('.github.com') ||
      host === 'githubusercontent.com' ||
      host.endsWith('.githubusercontent.com'));
  if (!isAllowedHost) {
    throw new Error(`更新下载地址域名不在信任白名单内：${host || 'unknown'}`);
  }
  return trimmed;
}

/**
 * Returns a safe http(s) release page URL for external browser navigation,
 * falling back to the official GitHub Releases page for invalid/unsafe schemes.
 */
export function resolveSafeUpdateReleaseUrl(raw?: string | null): string {
  const trimmed = String(raw ?? '').trim();
  if (!trimmed || !/^https?:\/\//i.test(trimmed)) {
    return RELEASES_PAGE_URL;
  }
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') {
      return RELEASES_PAGE_URL;
    }
    return trimmed;
  } catch {
    return RELEASES_PAGE_URL;
  }
}

/**
 * Computes lowercase 64-char SHA-256 hex incrementally in 512 KiB chunks without
 * loading the entire APK into memory.
 */
export async function computeFileSha256Hex(
  uri: string,
  fileSize: number,
  readChunk?: FileChunkBase64Reader,
): Promise<string> {
  if (!Number.isFinite(fileSize) || fileSize < 0) {
    throw new Error('安装包大小无效，无法计算 SHA-256');
  }
  const reader: FileChunkBase64Reader =
    readChunk ??
    (async (targetUri, position, length) => {
      // eslint-disable-next-line @typescript-eslint/no-require-imports
      const FileSystem = require('expo-file-system');
      return FileSystem.readAsStringAsync(targetUri, {
        encoding: FileSystem.EncodingType?.Base64 ?? 'base64',
        position,
        length,
      });
    });

  const hasher = sha256.create();
  let offset = 0;
  while (offset < fileSize) {
    const length = Math.min(UPDATE_HASH_CHUNK_BYTES, fileSize - offset);
    const b64 = await reader(uri, offset, length);
    const bytes = decodeBase64Bytes(b64);
    if (bytes.byteLength === 0) {
      throw new Error('读取安装包分片提前结束，文件可能不完整');
    }
    if (bytes.byteLength > fileSize - offset) {
      throw new Error('读取安装包分片大小异常，已中止校验');
    }
    hasher.update(bytes);
    offset += bytes.byteLength;
  }
  return bytesToHex(hasher.digest()).toLowerCase();
}

export interface GitHubReleaseAssetLike {
  name: string;
  browser_download_url: string;
  size: number;
}

export interface GitHubReleaseLike {
  tag_name?: string;
  name?: string;
  body?: string;
  html_url?: string;
  published_at?: string;
  draft?: boolean;
  prerelease?: boolean;
  assets?: GitHubReleaseAssetLike[];
}

export function normalizeVersion(raw: string | null | undefined): string {
  return String(raw || '')
    .trim()
    .replace(/^[vV]+/, '');
}

/**
 * Compares two semantic versions (e.g. "0.1.116" vs "0.1.115", or "0.2.0-rc1" vs "0.2.0").
 * Returns >0 if a > b, <0 if a < b, 0 if equal. Matches desktop Go `updater.CompareVersions`.
 */
export function compareVersions(a: string, b: string): number {
  const na = normalizeVersion(a);
  const nb = normalizeVersion(b);
  if (na === nb) return 0;

  const splitPre = (v: string): [string, string] => {
    const idx = v.indexOf('-');
    return idx >= 0 ? [v.slice(0, idx), v.slice(idx + 1)] : [v, ''];
  };

  const [coreA, preA] = splitPre(na);
  const [coreB, preB] = splitPre(nb);
  const segA = coreA.split('.').map(x => Number.parseInt(x, 10) || 0);
  const segB = coreB.split('.').map(x => Number.parseInt(x, 10) || 0);
  const len = Math.max(segA.length, segB.length);
  for (let i = 0; i < len; i++) {
    const da = segA[i] ?? 0;
    const db = segB[i] ?? 0;
    if (da !== db) return da > db ? 1 : -1;
  }
  if (preA === preB) return 0;
  if (!preA) return 1;
  if (!preB) return -1;
  return preA > preB ? 1 : -1;
}

export function versionToAndroidCode(ver: string): number {
  const clean = normalizeVersion(ver).split('-')[0] || '0.0.0';
  const [maj = 0, min = 0, pat = 0] = clean.split('.').map(x => Number.parseInt(x, 10) || 0);
  const code = maj * 1000000 + min * 1000 + pat;
  return code >= 1 ? code : 1;
}

export function selectAndroidApkAsset(assets: GitHubReleaseAssetLike[] = []): {
  apk: GitHubReleaseAssetLike | null;
  checksumUrl?: string;
} {
  let checksumUrl: string | undefined;
  const apks: GitHubReleaseAssetLike[] = [];
  for (const a of assets) {
    const low = (a.name || '').toLowerCase();
    if (low === 'checksums.txt') {
      checksumUrl = a.browser_download_url;
    } else if (low.endsWith('.apk')) {
      apks.push(a);
    }
  }
  const preferred =
    apks.find(a => /starhelm-v.*android\.apk$/i.test(a.name)) ||
    apks.find(a => /android\.apk$/i.test(a.name)) ||
    apks[0] ||
    null;
  return { apk: preferred, checksumUrl };
}

export function selectIosIpaAsset(assets: GitHubReleaseAssetLike[] = []): {
  ipa: GitHubReleaseAssetLike | null;
  checksumUrl?: string;
} {
  let checksumUrl: string | undefined;
  const ipas: GitHubReleaseAssetLike[] = [];
  for (const a of assets) {
    const low = (a.name || '').toLowerCase();
    if (low === 'checksums.txt') {
      checksumUrl = a.browser_download_url;
    } else if (low.endsWith('.ipa')) {
      ipas.push(a);
    }
  }
  // Prefer signed IPA when present, then unsigned sideload IPA
  const preferred =
    ipas.find(a => /starhelm-v.*-ios\.ipa$/i.test(a.name)) ||
    ipas.find(a => /starhelm-v.*-ios-unsigned\.ipa$/i.test(a.name)) ||
    ipas[0] ||
    null;
  return { ipa: preferred, checksumUrl };
}

export function selectReleaseAssetForPlatform(
  assets: GitHubReleaseAssetLike[] = [],
  platformOS: string = 'android',
): { asset: GitHubReleaseAssetLike | null; checksumUrl?: string } {
  if (platformOS === 'ios') {
    const { ipa, checksumUrl } = selectIosIpaAsset(assets);
    return { asset: ipa, checksumUrl };
  }
  const { apk, checksumUrl } = selectAndroidApkAsset(assets);
  return { asset: apk, checksumUrl };
}

export function parseChecksumsTxt(content: string, fileName: string): string | null {
  const target = fileName.trim().toLowerCase();
  for (const rawLine of String(content || '').split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line) continue;
    const m = line.match(/^([a-fA-F0-9]{64})\s+\*?(.+)$/);
    if (!m) continue;
    const fname = m[2].trim().replace(/^.*\//, '').toLowerCase();
    if (fname === target) {
      return m[1].toLowerCase();
    }
  }
  return null;
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

export function isUpdateAvailable(
  latestVersion: string,
  currentVersion: string,
  currentBuildCode?: string,
): boolean {
  const latest = normalizeVersion(latestVersion);
  const current = normalizeVersion(currentVersion);
  if (!latest) return false;
  // Legacy initial side-loaded build had versionName "1.0.0" + versionCode "1" before aligning with v0.1.x tags.
  if (current === '1.0.0' && String(currentBuildCode || '').trim() === '1' && latest.startsWith('0.')) {
    return true;
  }
  return compareVersions(latest, current) > 0;
}

export function getInstalledAppVersion(): { version: string; buildCode: string } {
  let version = '0.1.161';
  let buildCode = '1142';
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const Application = require('expo-application');
    if (Application?.nativeApplicationVersion) {
      version = normalizeVersion(Application.nativeApplicationVersion) || version;
    }
    if (Application?.nativeBuildVersion) {
      buildCode = String(Application.nativeBuildVersion);
    }
  } catch {}
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const Constants = require('expo-constants');
    const expoCfg = Constants?.default?.expoConfig || Constants?.expoConfig;
    const cfgVer = expoCfg?.version;
    if ((!version || version === '0.1.161') && cfgVer) {
      version = normalizeVersion(cfgVer) || version;
    }
    const cfgBuild = expoCfg?.ios?.buildNumber || expoCfg?.android?.versionCode;
    if ((!buildCode || buildCode === '1142') && cfgBuild) {
      buildCode = String(cfgBuild);
    }
  } catch {}
  return { version, buildCode };
}

function getRuntimePlatformOS(): string {
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const { Platform } = require('react-native');
    if (typeof Platform?.OS === 'string') return Platform.OS;
  } catch {}
  return 'android';
}

/**
 * Picks the latest non-draft, non-prerelease GitHub Release that actually ships a package
 * for the requested mobile platform (skipping desktop-only releases without an APK/IPA).
 */
export function selectLatestReleaseForPlatform(
  releases: GitHubReleaseLike[] | null | undefined,
  platformOS: string,
): GitHubReleaseLike | null {
  const list = Array.isArray(releases) ? releases : [];
  let fallback: GitHubReleaseLike | null = null;
  for (const r of list) {
    if (!r || r.draft || r.prerelease) continue;
    if (!fallback) fallback = r;
    const { asset } = selectReleaseAssetForPlatform(r.assets || [], platformOS);
    if (asset) return r;
  }
  return fallback;
}

export async function checkMobileUpdate(opts?: {
  currentVersion?: string;
  buildCode?: string;
  platformOS?: string;
  apiUrl?: string;
}): Promise<UpdateCheckResult> {
  const installed = getInstalledAppVersion();
  const currentVersion = normalizeVersion(opts?.currentVersion || installed.version);
  const buildCode = opts?.buildCode ?? installed.buildCode;
  const platformOS = opts?.platformOS || getRuntimePlatformOS();
  const endpoint = opts?.apiUrl || RELEASES_API_URL;

  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), 14000);
  try {
    const resp = await fetch(endpoint, {
      method: 'GET',
      headers: {
        Accept: 'application/vnd.github+json',
        'User-Agent': `StarHelm-Mobile/${currentVersion}`,
      },
      signal: ctrl.signal,
    });

    if (resp.status === 404) {
      return {
        currentVersion,
        currentBuildCode: buildCode,
        latestVersion: currentVersion,
        hasUpdate: false,
        releaseName: `v${currentVersion}`,
        releaseNotes: '',
        publishedAt: '',
        releaseUrl: RELEASES_PAGE_URL,
      };
    }
    if (resp.status === 403 || resp.status === 429) {
      throw new Error('GitHub 接口请求频率受限，请稍后再试或直接前往发布页查看');
    }
    if (!resp.ok) {
      throw new Error(`检查更新失败（状态码 ${resp.status}）`);
    }

    const rawJson = (await resp.json()) as GitHubReleaseLike | GitHubReleaseLike[];
    const rel = Array.isArray(rawJson)
      ? selectLatestReleaseForPlatform(rawJson, platformOS)
      : rawJson;
    if (!rel) {
      return {
        currentVersion,
        currentBuildCode: buildCode,
        latestVersion: currentVersion,
        hasUpdate: false,
        releaseName: `v${currentVersion}`,
        releaseNotes: '',
        publishedAt: '',
        releaseUrl: RELEASES_PAGE_URL,
      };
    }
    const latestVersion = normalizeVersion(rel.tag_name) || currentVersion;
    const { asset, checksumUrl } = selectReleaseAssetForPlatform(rel.assets || [], platformOS);

    return {
      currentVersion,
      currentBuildCode: buildCode,
      latestVersion,
      hasUpdate: isUpdateAvailable(latestVersion, currentVersion, buildCode),
      releaseName: (rel.name || rel.tag_name || `v${latestVersion}`).trim(),
      releaseNotes: (rel.body || '').trim(),
      publishedAt: (rel.published_at || '').trim(),
      releaseUrl: (rel.html_url || RELEASES_PAGE_URL).trim(),
      assetName: asset?.name,
      assetUrl: asset?.browser_download_url,
      assetSize: asset?.size,
      checksumUrl,
    };
  } catch (err) {
    if (err instanceof Error && err.name === 'AbortError') {
      throw new Error('连接 GitHub 检查更新超时，请检查网络或代理设置');
    }
    throw err;
  } finally {
    clearTimeout(timer);
  }
}

export interface DownloadHandle {
  cancel: () => Promise<void>;
  cancelAsync?: () => Promise<void>;
}

export interface UpdaterFileSystemLike {
  cacheDirectory?: string | null;
  documentDirectory?: string | null;
  EncodingType?: { Base64?: string };
  readDirectoryAsync: (uri: string) => Promise<string[]>;
  deleteAsync: (uri: string, opts?: { idempotent?: boolean }) => Promise<void>;
  createDownloadResumable: (
    uri: string,
    fileUri: string,
    options: Record<string, unknown>,
    callback?: (ev: { totalBytesWritten: number; totalBytesExpectedToWrite: number }) => void,
  ) => {
    downloadAsync: () => Promise<{ uri?: string; status?: number } | undefined>;
    cancelAsync: () => Promise<void>;
  };
  getInfoAsync: (uri: string) => Promise<{ exists: boolean; size?: number }>;
  readAsStringAsync: (
    uri: string,
    opts?: { encoding?: string; position?: number; length?: number },
  ) => Promise<string>;
  getContentUriAsync: (uri: string) => Promise<string>;
}

export interface DownloadAndInstallDeps {
  platformOS?: string;
  openURL?: (url: string) => Promise<unknown>;
  fileSystem?: UpdaterFileSystemLike;
  intentLauncher?: {
    startActivityAsync: (action: string, params: Record<string, unknown>) => Promise<unknown>;
  };
  fetchFn?: typeof fetch;
  readChunk?: FileChunkBase64Reader;
  minApkBytes?: number;
}

async function fetchChecksumsWithTimeout(
  checksumUrl: string,
  fetchFn: typeof fetch,
  signal?: AbortSignal,
  timeoutMs: number = CHECKSUM_FETCH_TIMEOUT_MS,
): Promise<string> {
  const ctrl = new AbortController();
  const onAbort = () => ctrl.abort();
  if (signal) {
    if (signal.aborted) {
      ctrl.abort();
    } else {
      signal.addEventListener('abort', onAbort, { once: true });
    }
  }
  const timer = setTimeout(() => ctrl.abort(), timeoutMs);
  try {
    const resp = await fetchFn(checksumUrl, {
      method: 'GET',
      headers: {
        Accept: 'text/plain, */*',
      },
      signal: ctrl.signal,
    });
    if (!resp.ok) {
      throw new Error(`下载校验文件失败（状态码 ${resp.status}）`);
    }
    const text = await resp.text();
    if (text.length > MAX_CHECKSUMS_TXT_BYTES) {
      throw new Error('校验文件体积异常，已拒绝解析');
    }
    return text;
  } catch (err) {
    if (err instanceof Error && err.name === 'AbortError') {
      if (signal?.aborted) {
        throw new Error('安装包下载已取消');
      }
      throw new Error('获取安装包校验文件超时，请检查网络或代理设置');
    }
    throw err;
  } finally {
    clearTimeout(timer);
    if (signal) {
      signal.removeEventListener('abort', onAbort);
    }
  }
}

/**
 * Downloads the release APK into cacheDirectory with live progress, enforces strict GitHub HTTPS
 * allowlist + mandatory chunked SHA-256 verification against checksums.txt, cleans up partial/invalid
 * files on any error, converts to a FileProvider content:// URI, and launches the Android Package Installer.
 */
export async function downloadAndInstallApk(
  info: UpdateCheckResult,
  onProgress: (p: UpdateDownloadProgress) => void,
  onHandle?: (handle: DownloadHandle) => void,
  deps?: DownloadAndInstallDeps,
): Promise<void> {
  const platformOS =
    deps?.platformOS ??
    (() => {
      // eslint-disable-next-line @typescript-eslint/no-require-imports
      const { Platform } = require('react-native');
      return String(Platform?.OS || 'android');
    })();

  if (platformOS !== 'android') {
    const safeUrl = resolveSafeUpdateReleaseUrl(info.releaseUrl);
    if (deps?.openURL) {
      await deps.openURL(safeUrl);
    } else {
      // eslint-disable-next-line @typescript-eslint/no-require-imports
      const { Linking } = require('react-native');
      await Linking.openURL(safeUrl);
    }
    return;
  }
  if (!info.assetUrl) {
    throw new Error('当前发布版本未包含 Android 安装包，请稍后重试或前往发布页下载');
  }
  const assetUrl = validateUpdateDownloadUrl(info.assetUrl);
  if (!info.checksumUrl) {
    throw new Error('当前发布版本缺少校验文件（checksums.txt），已拒绝安装，请前往发布页手动下载');
  }
  const checksumUrl = validateUpdateDownloadUrl(info.checksumUrl);
  const assetName = String(info.assetName || '').trim();
  if (!assetName) {
    throw new Error('缺少安装包文件名，无法执行 SHA-256 校验');
  }

  const FileSystem: UpdaterFileSystemLike =
    deps?.fileSystem ??
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    require('expo-file-system');
  const fetchFn = deps?.fetchFn ?? fetch;
  const minApkBytes = deps?.minApkBytes ?? 1024 * 1024;

  const cacheDir = FileSystem.cacheDirectory || FileSystem.documentDirectory;
  if (!cacheDir) {
    throw new Error('无法访问应用缓存目录');
  }
  const normCacheDir = cacheDir.endsWith('/') ? cacheDir : `${cacheDir}/`;

  // Clean up older cached APKs so storage stays tidy
  try {
    const entries: string[] = await FileSystem.readDirectoryAsync(normCacheDir);
    await Promise.all(
      entries
        .filter(name => /^starhelm-update-.*\.apk$/i.test(name))
        .map(name => FileSystem.deleteAsync(normCacheDir + name, { idempotent: true })),
    );
  } catch {}

  const safeVer = normalizeVersion(info.latestVersion).replace(/[^0-9A-Za-z._-]/g, '_') || 'latest';
  const localUri = `${normCacheDir}starhelm-update-${safeVer}.apk`;

  let cancelled = false;
  const cancelCtrl = new AbortController();
  let activeResumable: { cancelAsync: () => Promise<void> } | null = null;
  let downloadedUri: string | null = null;

  const cleanupLocalApk = async () => {
    await FileSystem.deleteAsync(localUri, { idempotent: true }).catch(() => {});
    if (downloadedUri && downloadedUri !== localUri) {
      await FileSystem.deleteAsync(downloadedUri, { idempotent: true }).catch(() => {});
    }
  };

  const cancelAll = async () => {
    cancelled = true;
    try {
      cancelCtrl.abort();
    } catch {}
    try {
      await activeResumable?.cancelAsync();
    } catch {}
    await cleanupLocalApk();
  };

  onHandle?.({
    cancel: cancelAll,
    cancelAsync: cancelAll,
  });

  let verifiedUri = localUri;
  let verifiedSize = 0;

  try {
    onProgress({
      stage: 'verifying',
      percent: 0,
      downloadedBytes: 0,
      totalBytes: info.assetSize || 0,
      message: '正在获取安装包 SHA-256 校验信息…',
    });

    const checksumsTxt = await fetchChecksumsWithTimeout(checksumUrl, fetchFn, cancelCtrl.signal);
    if (cancelled) {
      throw new Error('安装包下载已取消');
    }
    const expectedSha256 = parseChecksumsTxt(checksumsTxt, assetName);
    if (!expectedSha256 || !/^[a-f0-9]{64}$/.test(expectedSha256)) {
      throw new Error(`校验文件中缺少 ${assetName} 的有效 SHA-256 摘要，已拒绝下载`);
    }

    onProgress({
      stage: 'downloading',
      percent: 0,
      downloadedBytes: 0,
      totalBytes: info.assetSize || 0,
      message: '正在连接下载安装包…',
    });

    const resumable = FileSystem.createDownloadResumable(
      assetUrl,
      localUri,
      {},
      (ev: { totalBytesWritten: number; totalBytesExpectedToWrite: number }) => {
        if (cancelled) return;
        const total = ev.totalBytesExpectedToWrite > 0 ? ev.totalBytesExpectedToWrite : info.assetSize || 0;
        const pct = total > 0 ? Math.min(99, Math.max(0, Math.round((ev.totalBytesWritten / total) * 100))) : 0;
        onProgress({
          stage: 'downloading',
          percent: pct,
          downloadedBytes: ev.totalBytesWritten,
          totalBytes: total,
          message:
            total > 0
              ? `正在下载 ${formatBytes(ev.totalBytesWritten)} / ${formatBytes(total)}（${pct}%）`
              : `已下载 ${formatBytes(ev.totalBytesWritten)}…`,
        });
      },
    );
    activeResumable = resumable;

    const result = await resumable.downloadAsync();
    if (cancelled || !result || !result.uri) {
      throw new Error('安装包下载已取消或未完成');
    }
    downloadedUri = result.uri;
    if (typeof result.status === 'number' && (result.status < 200 || result.status >= 300)) {
      throw new Error(`安装包下载失败（状态码 ${result.status}）`);
    }

    onProgress({
      stage: 'verifying',
      percent: 100,
      downloadedBytes: info.assetSize || 0,
      totalBytes: info.assetSize || 0,
      message: '正在校验安装包 SHA-256 完整性…',
    });

    const fileInfo = await FileSystem.getInfoAsync(result.uri);
    if (!fileInfo.exists || !fileInfo.size || fileInfo.size < minApkBytes) {
      throw new Error('下载的安装包不完整，请重试或前往发布页下载');
    }
    if (info.assetSize && info.assetSize > 0 && Math.abs(fileInfo.size - info.assetSize) > 4096) {
      throw new Error(
        `安装包大小校验不匹配（预期 ${formatBytes(info.assetSize)}，实际 ${formatBytes(fileInfo.size)}）`,
      );
    }

    const readChunk: FileChunkBase64Reader =
      deps?.readChunk ??
      ((targetUri, position, length) =>
        FileSystem.readAsStringAsync(targetUri, {
          encoding: FileSystem.EncodingType?.Base64 ?? 'base64',
          position,
          length,
        }));
    const actualSha256 = await computeFileSha256Hex(result.uri, fileInfo.size, readChunk);
    if (cancelled) {
      throw new Error('安装包下载已取消');
    }
    if (actualSha256 !== expectedSha256) {
      throw new Error('安装包 SHA-256 校验失败，文件可能已损坏或被篡改，已自动清理');
    }

    verifiedUri = result.uri;
    verifiedSize = fileInfo.size;
  } catch (err) {
    await cleanupLocalApk();
    throw err;
  }

  onProgress({
    stage: 'installing',
    percent: 100,
    downloadedBytes: verifiedSize,
    totalBytes: verifiedSize,
    message: '正在唤起系统安装程序…',
  });

  const IntentLauncher =
    deps?.intentLauncher ??
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    require('expo-intent-launcher');
  if (cancelled) {
    await cleanupLocalApk();
    throw new Error('安装包下载已取消');
  }
  const contentUri: string = await FileSystem.getContentUriAsync(verifiedUri);
  if (cancelled) {
    await cleanupLocalApk();
    throw new Error('安装包下载已取消');
  }
  // FLAG_GRANT_READ_URI_PERMISSION (1) | FLAG_ACTIVITY_NEW_TASK (0x10000000 = 268435456)
  await IntentLauncher.startActivityAsync('android.intent.action.VIEW', {
    data: contentUri,
    flags: 1 | 268435456,
    type: 'application/vnd.android.package-archive',
  });

  if (cancelled) return;
  onProgress({
    stage: 'done',
    percent: 100,
    downloadedBytes: verifiedSize,
    totalBytes: verifiedSize,
    message: '已唤起系统安装器，请按提示确认完成覆盖更新',
  });
}
