import fs from 'node:fs';
import path from 'node:path';
import type { ExpoConfig, ConfigContext } from 'expo/config';

const googleServicesPath = path.resolve(__dirname, 'google-services.json');
const hasGoogleServices = fs.existsSync(googleServicesPath);

const mobileVersion = process.env.STARHELM_MOBILE_VERSION?.trim() || '0.1.161';
const androidVersionCode = (() => {
  const parsed = Number.parseInt(process.env.STARHELM_ANDROID_VERSION_CODE || '', 10);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : 1161;
})();
const iosBuildNumber =
  process.env.STARHELM_IOS_BUILD_NUMBER?.trim() || String(androidVersionCode);

export default ({ config }: ConfigContext): ExpoConfig => ({
  ...config,
  name: 'StarHelm',
  slug: 'starhelm-mobile',
  version: mobileVersion,
  orientation: 'portrait',
  scheme: 'starhelm',
  userInterfaceStyle: 'automatic',
  newArchEnabled: true,
  icon: './assets/icon.png',
  splash: {
    image: './assets/splash-icon.png',
    resizeMode: 'contain',
    backgroundColor: '#0A0E1A',
  },
  ios: {
    supportsTablet: true,
    bundleIdentifier: 'dev.starhelm.mobile',
    buildNumber: iosBuildNumber,
    icon: './assets/icon.png',
    infoPlist: {
      ITSAppUsesNonExemptEncryption: false,
      NSAppTransportSecurity: {
        NSAllowsLocalNetworking: true,
        // Needed for Tailscale CGNAT (100.64.0.0/10) direct HTTP/WS; all RPC payloads remain AES-256-GCM E2EE
        // and public relay endpoints strictly enforce HTTPS/WSS.
        NSAllowsArbitraryLoads: true,
      },
      NSLocalNetworkUsageDescription: '星舵需要访问本地局域网以低延迟直连你的电脑（全程端到端加密）。',
      NSCameraUsageDescription: '用于扫描星舵桌面端的一次性配对二维码。',
      NSPhotoLibraryUsageDescription: '用于在新建任务或追问 AI 时附带手机截图。',
      NSPhotoLibraryAddUsageDescription: '用于将预览中的图片保存到手机相册。',
    },
    privacyManifests: {
      NSPrivacyTracking: false,
      NSPrivacyCollectedDataTypes: [],
      NSPrivacyAccessedAPITypes: [
        {
          NSPrivacyAccessedAPIType: 'NSPrivacyAccessedAPICategoryUserDefaults',
          NSPrivacyAccessedAPITypeReasons: ['CA92.1'],
        },
        {
          NSPrivacyAccessedAPIType: 'NSPrivacyAccessedAPICategoryFileTimestamp',
          NSPrivacyAccessedAPITypeReasons: ['C617.1'],
        },
      ],
    },
  },
  android: {
    package: 'dev.starhelm.mobile',
    versionCode: androidVersionCode,
    ...(hasGoogleServices ? { googleServicesFile: './google-services.json' } : {}),
    edgeToEdgeEnabled: true,
    permissions: [
      'CAMERA',
      'INTERNET',
      'ACCESS_NETWORK_STATE',
      'POST_NOTIFICATIONS',
      'android.permission.REQUEST_INSTALL_PACKAGES',
    ],
    icon: './assets/icon.png',
    adaptiveIcon: {
      foregroundImage: './assets/adaptive-icon.png',
      backgroundColor: '#0D111C',
    },
  },
  plugins: [
    'expo-secure-store',
    'expo-notifications',
    './plugins/withLocalNetworkSecurity',
    './plugins/withStarHelmWidget',
  ],
});
