import test from 'node:test';
import assert from 'node:assert/strict';
import {
  FONT_PRESET_LIST,
  FONT_SCALE_LIST,
  isIconFontFamily,
  normalizeFontPreset,
  normalizeFontScale,
  resolveCssFontFamily,
  transformTextStyleForTypography,
} from '../src/typography.ts';
import {
  compareVersions,
  formatBytes,
  isUpdateAvailable,
  parseChecksumsTxt,
  selectAndroidApkAsset,
  selectIosIpaAsset,
  selectLatestReleaseForPlatform,
  selectReleaseAssetForPlatform,
  versionToAndroidCode,
} from '../src/utils/updater.ts';

test('typography presets & scale align with desktop and protect icon/code/nested text', () => {
  assert.equal(FONT_PRESET_LIST.length, 4);
  assert.deepEqual(
    FONT_SCALE_LIST.map(s => s.value),
    [92, 100, 108, 116],
  );
  assert.equal(normalizeFontPreset('yahei'), 'compact');
  assert.equal(normalizeFontPreset('pure_mono'), 'mono');
  assert.equal(normalizeFontPreset('serif'), 'serif');
  assert.equal(normalizeFontPreset('unknown'), 'modern');
  assert.equal(normalizeFontScale(108), 108);
  assert.equal(normalizeFontScale(150), 100);

  // Icon fonts MUST NEVER be modified or scaled
  assert.equal(isIconFontFamily('ionicons'), true);
  assert.equal(
    transformTextStyleForTypography(
      { fontFamily: 'ionicons', fontSize: 18 },
      { fontPreset: 'serif', fontScale: 116 },
      'android',
    ),
    null,
  );

  // Monospace code keeps monospace family while scaling fontSize & lineHeight
  const codePatch = transformTextStyleForTypography(
    { fontFamily: 'monospace', fontSize: 12, lineHeight: 18 },
    { fontPreset: 'serif', fontScale: 108 },
    'android',
  );
  assert.ok(codePatch);
  assert.equal(codePatch.fontFamily, undefined);
  assert.equal(codePatch.fontSize, 13);
  assert.equal(codePatch.lineHeight, 19.4);

  // Nested <Text style={{ fontWeight: '700' }}> without explicit fontSize does NOT get a bogus default fontSize
  const nestedPatch = transformTextStyleForTypography(
    {},
    { fontPreset: 'serif', fontScale: 116 },
    'android',
  );
  assert.ok(nestedPatch);
  assert.equal(nestedPatch.fontFamily, 'serif');
  assert.equal(nestedPatch.fontSize, undefined);

  // Normal text gets scaled fontSize + platform fontFamily
  const bodyPatch = transformTextStyleForTypography(
    { fontSize: 14, lineHeight: 20 },
    { fontPreset: 'compact', fontScale: 92 },
    'android',
  );
  assert.deepEqual(bodyPatch, {
    fontFamily: 'sans-serif-condensed',
    fontSize: 12.9,
    lineHeight: 18.4,
  });

  // iOS Chinese serif resolves to Songti SC, mono resolves to Menlo, and Menlo code keeps monospace
  const iosSerifPatch = transformTextStyleForTypography(
    { fontSize: 15, lineHeight: 22 },
    { fontPreset: 'serif', fontScale: 108 },
    'ios',
  );
  assert.deepEqual(iosSerifPatch, {
    fontFamily: 'Songti SC',
    fontSize: 16.2,
    lineHeight: 23.8,
  });
  const iosMenloPatch = transformTextStyleForTypography(
    { fontFamily: 'Menlo', fontSize: 12 },
    { fontPreset: 'serif', fontScale: 108 },
    'ios',
  );
  assert.deepEqual(iosMenloPatch, { fontSize: 13 });

  // WebView CSS font helper covers all presets
  assert.ok(resolveCssFontFamily('serif').includes('serif'));
  assert.ok(resolveCssFontFamily('mono').includes('monospace'));
});

test('mobile updater version comparison, legacy upgrade, APK selection & checksum parsing', () => {
  assert.equal(compareVersions('v0.1.116', '0.1.115'), 1);
  assert.equal(compareVersions('0.1.115', '0.1.115'), 0);
  assert.equal(compareVersions('0.1.114', '0.1.115'), -1);
  assert.equal(compareVersions('0.2.0', '0.2.0-rc1'), 1);
  assert.equal(compareVersions('0.2.0-rc2', '0.2.0-rc1'), 1);

  // Legacy local build 1.0.0 (versionCode 1) upgrades cleanly to v0.1.116+
  assert.equal(isUpdateAvailable('v0.1.116', '1.0.0', '1'), true);
  assert.equal(isUpdateAvailable('v0.1.116', '0.1.116', '1116'), false);
  assert.equal(isUpdateAvailable('v0.1.117', '0.1.116', '1116'), true);
  assert.equal(versionToAndroidCode('v0.1.116'), 1116);

  const sampleAssets = [
    { name: 'StarHelm-v0.1.124-windows-amd64-setup.exe', browser_download_url: 'https://example/win.exe', size: 100 },
    { name: 'StarHelm-v0.1.124-android.apk', browser_download_url: 'https://example/app.apk', size: 69900000 },
    { name: 'StarHelm-v0.1.124-ios-unsigned.ipa', browser_download_url: 'https://example/app-unsigned.ipa', size: 32500000 },
    { name: 'checksums.txt', browser_download_url: 'https://example/checksums.txt', size: 1024 },
  ];
  const picked = selectAndroidApkAsset(sampleAssets);
  assert.equal(picked.apk?.name, 'StarHelm-v0.1.124-android.apk');
  assert.equal(picked.checksumUrl, 'https://example/checksums.txt');

  const pickedIosUnsigned = selectIosIpaAsset(sampleAssets);
  assert.equal(pickedIosUnsigned.ipa?.name, 'StarHelm-v0.1.124-ios-unsigned.ipa');

  const pickedIosSigned = selectReleaseAssetForPlatform(
    [
      ...sampleAssets,
      { name: 'StarHelm-v0.1.124-ios.ipa', browser_download_url: 'https://example/app-signed.ipa', size: 33000000 },
    ],
    'ios',
  );
  assert.equal(pickedIosSigned.asset?.name, 'StarHelm-v0.1.124-ios.ipa');

  const pickedAndroidPlatform = selectReleaseAssetForPlatform(sampleAssets, 'android');
  assert.equal(pickedAndroidPlatform.asset?.name, 'StarHelm-v0.1.124-android.apk');

  const sampleChecksums = [
    'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa  StarHelm-v0.1.116-windows-amd64-setup.exe',
    'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb *StarHelm-v0.1.116-android.apk',
  ].join('\n');
  assert.equal(
    parseChecksumsTxt(sampleChecksums, 'StarHelm-v0.1.116-android.apk'),
    'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
  );
  assert.equal(formatBytes(69900000), '66.7 MB');

  // Desktop-only newer releases (without APK/IPA) must be skipped cleanly by mobile updater
  const pickedMobileRel = selectLatestReleaseForPlatform(
    [
      {
        tag_name: 'v0.1.155',
        assets: [
          { name: 'StarHelm-v0.1.155-windows-amd64-setup.exe', browser_download_url: 'https://example/win155.exe', size: 100 },
        ],
      },
      {
        tag_name: 'v0.1.154',
        assets: [
          { name: 'StarHelm-v0.1.154-windows-amd64-setup.exe', browser_download_url: 'https://example/win154.exe', size: 100 },
          { name: 'StarHelm-v0.1.154-android.apk', browser_download_url: 'https://example/app154.apk', size: 42000000 },
        ],
      },
    ],
    'android',
  );
  assert.equal(pickedMobileRel?.tag_name, 'v0.1.154');
});
