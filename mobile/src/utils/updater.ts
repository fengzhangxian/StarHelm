import type { UpdateCheckResult, UpdateDownloadProgress } from '../types';

export const UPDATE_REPO = 'fengzhangxian/StarHelm';
export const RELEASES_API_URL = `https://api.github.com/repos/${UPDATE_REPO}/releases?per_page=15`;
export const RELEASES_PAGE_URL = `https://github.com/${UPDATE_REPO}/releases`;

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
  let version = '0.1.159';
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
    if ((!version || version === '0.1.159') && cfgVer) {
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
}

/**
 * Downloads the release APK into cacheDirectory with live progress, verifies file size,
 * converts to a FileProvider content:// URI, and launches the native Android Package Installer.
 */
export async function downloadAndInstallApk(
  info: UpdateCheckResult,
  onProgress: (p: UpdateDownloadProgress) => void,
  onHandle?: (handle: DownloadHandle) => void,
): Promise<void> {
  // eslint-disable-next-line @typescript-eslint/no-require-imports
  const { Linking, Platform } = require('react-native');

  if (Platform.OS !== 'android') {
    await Linking.openURL(info.releaseUrl || RELEASES_PAGE_URL);
    return;
  }
  if (!info.assetUrl) {
    throw new Error('当前发布版本未包含 Android 安装包，请稍后重试或前往发布页下载');
  }

  // eslint-disable-next-line @typescript-eslint/no-require-imports
  const FileSystem = require('expo-file-system');
  // eslint-disable-next-line @typescript-eslint/no-require-imports
  const IntentLauncher = require('expo-intent-launcher');

  const cacheDir: string = FileSystem.cacheDirectory || FileSystem.documentDirectory;
  if (!cacheDir) {
    throw new Error('无法访问应用缓存目录');
  }

  // Clean up older cached APKs so storage stays tidy
  try {
    const entries: string[] = await FileSystem.readDirectoryAsync(cacheDir);
    await Promise.all(
      entries
        .filter(name => /^starhelm-update-.*\.apk$/i.test(name))
        .map(name => FileSystem.deleteAsync(cacheDir + name, { idempotent: true })),
    );
  } catch {}

  const safeVer = normalizeVersion(info.latestVersion).replace(/[^0-9A-Za-z._-]/g, '_') || 'latest';
  const localUri = `${cacheDir}starhelm-update-${safeVer}.apk`;

  onProgress({
    stage: 'downloading',
    percent: 0,
    downloadedBytes: 0,
    totalBytes: info.assetSize || 0,
    message: '正在连接下载安装包…',
  });

  const resumable = FileSystem.createDownloadResumable(
    info.assetUrl,
    localUri,
    {},
    (ev: { totalBytesWritten: number; totalBytesExpectedToWrite: number }) => {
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

  onHandle?.({
    cancel: async () => {
      try {
        await resumable.cancelAsync();
      } catch {}
    },
  });

  const result = await resumable.downloadAsync();
  if (!result || !result.uri) {
    throw new Error('安装包下载已取消或未完成');
  }
  if (typeof result.status === 'number' && (result.status < 200 || result.status >= 300)) {
    throw new Error(`安装包下载失败（状态码 ${result.status}）`);
  }

  onProgress({
    stage: 'verifying',
    percent: 100,
    downloadedBytes: info.assetSize || 0,
    totalBytes: info.assetSize || 0,
    message: '正在校验安装包完整性…',
  });

  const fileInfo = await FileSystem.getInfoAsync(result.uri);
  if (!fileInfo.exists || !fileInfo.size || fileInfo.size < 1024 * 1024) {
    throw new Error('下载的安装包不完整，请重试或前往发布页下载');
  }
  if (info.assetSize && info.assetSize > 0 && Math.abs(fileInfo.size - info.assetSize) > 4096) {
    throw new Error(
      `安装包大小校验不匹配（预期 ${formatBytes(info.assetSize)}，实际 ${formatBytes(fileInfo.size)}）`,
    );
  }

  onProgress({
    stage: 'installing',
    percent: 100,
    downloadedBytes: fileInfo.size,
    totalBytes: fileInfo.size,
    message: '正在唤起系统安装程序…',
  });

  const contentUri: string = await FileSystem.getContentUriAsync(result.uri);
  // FLAG_GRANT_READ_URI_PERMISSION (1) | FLAG_ACTIVITY_NEW_TASK (0x10000000 = 268435456)
  await IntentLauncher.startActivityAsync('android.intent.action.VIEW', {
    data: contentUri,
    flags: 1 | 268435456,
    type: 'application/vnd.android.package-archive',
  });

  onProgress({
    stage: 'done',
    percent: 100,
    downloadedBytes: fileInfo.size,
    totalBytes: fileInfo.size,
    message: '已唤起系统安装器，请按提示确认完成覆盖更新',
  });
}
