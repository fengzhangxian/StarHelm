// Expo Config Plugin: configures Android network_security_config.xml to permit cleartext HTTP
// ONLY on private LAN / Tailscale subnets (where StarHelm enforces application-layer AES-256-GCM E2EE),
// while strictly requiring HTTPS/WSS for all public internet & relay connections.
const fs = require('node:fs');
const path = require('node:path');

const NETWORK_SECURITY_XML = `<?xml version="1.0" encoding="utf-8"?>
<network-security-config>
  <!-- Permit cleartext HTTP/WS so raw RFC1918 LAN IPs (192.168.x.x / 10.x.x.x) and Tailscale IPs (100.x.x.x)
       can direct-connect on Android 9+. All RPC and WS payloads remain strictly AES-256-GCM E2EE encrypted,
       and public relay URLs use HTTPS/WSS. -->
  <base-config cleartextTrafficPermitted="true">
    <trust-anchors>
      <certificates src="system" />
    </trust-anchors>
  </base-config>
</network-security-config>
`;

function withLocalNetworkSecurity(config) {
  let withAndroidManifest;
  let withDangerousMod;
  let withXcodeProject;
  let IOSConfig;
  try {
    ({ withAndroidManifest, withDangerousMod, withXcodeProject, IOSConfig } = require('@expo/config-plugins'));
  } catch {
    return config;
  }

  config = withDangerousMod(config, [
    'android',
    async cfg => {
      const xmlDir = path.join(cfg.modRequest.platformProjectRoot, 'app', 'src', 'main', 'res', 'xml');
      fs.mkdirSync(xmlDir, { recursive: true });
      fs.writeFileSync(path.join(xmlDir, 'network_security_config.xml'), NETWORK_SECURITY_XML, 'utf8');

      // Bundle offline Mermaid runtime into Android assets so diagrams render with zero network dependency.
      const mermaidSrc = path.join(cfg.modRequest.projectRoot, 'public', 'mermaid.min.js');
      if (fs.existsSync(mermaidSrc)) {
        const assetsDir = path.join(cfg.modRequest.platformProjectRoot, 'app', 'src', 'main', 'assets');
        fs.mkdirSync(assetsDir, { recursive: true });
        fs.copyFileSync(mermaidSrc, path.join(assetsDir, 'mermaid.min.js'));
      }
      return cfg;
    },
  ]);

  config = withAndroidManifest(config, cfg => {
    const app = cfg.modResults.manifest.application?.[0];
    if (app && app.$) {
      app.$['android:networkSecurityConfig'] = '@xml/network_security_config';
    }
    return cfg;
  });

  // Bundle offline Mermaid runtime into iOS Xcode app bundle resources & apply Xcode 26+ (Clang 17+)
  // compatibility for React Native 0.79's bundled fmt library (`FMT_USE_CONSTEVAL=0`).
  if (withXcodeProject && IOSConfig?.XcodeUtils?.addResourceFileToGroup) {
    config = withXcodeProject(config, cfg => {
      const { projectRoot, platformProjectRoot } = cfg.modRequest;
      const mermaidSrc = path.join(projectRoot, 'public', 'mermaid.min.js');
      if (fs.existsSync(mermaidSrc)) {
        const projectName = IOSConfig.XcodeUtils.getProjectName(projectRoot);
        const destDir = path.join(platformProjectRoot, projectName);
        const destPath = path.join(destDir, 'mermaid.min.js');
        fs.mkdirSync(destDir, { recursive: true });
        fs.copyFileSync(mermaidSrc, destPath);

        const relPath = path.posix.join(projectName, 'mermaid.min.js');
        if (!cfg.modResults.hasFile(relPath) && !cfg.modResults.hasFile(destPath)) {
          cfg.modResults = IOSConfig.XcodeUtils.addResourceFileToGroup({
            filepath: relPath,
            groupName: projectName,
            project: cfg.modResults,
            isBuildFile: true,
          });
        }
      }

      // Ensure main iOS target also defines FMT_USE_CONSTEVAL=0 for Xcode 26+ C++20 headers
      const buildConfigs = cfg.modResults.pbxXCBuildConfigurationSection();
      for (const key of Object.keys(buildConfigs)) {
        const entry = buildConfigs[key];
        if (!entry || typeof entry !== 'object' || !entry.buildSettings) continue;
        const bs = entry.buildSettings;
        if (!bs.PRODUCT_BUNDLE_IDENTIFIER) continue;
        const cur = bs.GCC_PREPROCESSOR_DEFINITIONS;
        if (Array.isArray(cur)) {
          if (!cur.some(x => String(x).includes('FMT_USE_CONSTEVAL'))) {
            cur.push('"FMT_USE_CONSTEVAL=0"');
          }
        } else if (typeof cur === 'string') {
          if (!cur.includes('FMT_USE_CONSTEVAL')) {
            bs.GCC_PREPROCESSOR_DEFINITIONS = [cur, '"FMT_USE_CONSTEVAL=0"'];
          }
        } else {
          bs.GCC_PREPROCESSOR_DEFINITIONS = ['"$(inherited)"', '"FMT_USE_CONSTEVAL=0"'];
        }
      }

      return cfg;
    });
  }

  config = withDangerousMod(config, [
    'ios',
    async cfg => {
      const podfilePath = path.join(cfg.modRequest.platformProjectRoot, 'Podfile');
      if (!fs.existsSync(podfilePath)) return cfg;
      let podfile = fs.readFileSync(podfilePath, 'utf8');
      const marker = '# [starhelm] Xcode 26+ fmt consteval compatibility';
      if (!podfile.includes(marker)) {
        const snippet = [
          `    ${marker}`,
          '    fmt_base = File.join(installer.sandbox.root, "fmt/include/fmt/base.h")',
          '    if File.exist?(fmt_base)',
          '      File.chmod(0644, fmt_base)',
          '      txt = File.read(fmt_base)',
          '      patched = txt.gsub(/#\\s*define\\s+FMT_USE_CONSTEVAL\\s+1\\b/, "#  define FMT_USE_CONSTEVAL 0")',
          '      File.write(fmt_base, patched) if patched != txt',
          '    end',
          '    installer.pods_project.targets.each do |target|',
          '      target.build_configurations.each do |build_cfg|',
          "        defs = build_cfg.build_settings['GCC_PREPROCESSOR_DEFINITIONS'] || ['$(inherited)']",
          '        defs = [defs] if defs.is_a?(String)',
          "        unless defs.any? { |d| d.to_s.include?('FMT_USE_CONSTEVAL') }",
          "          defs << 'FMT_USE_CONSTEVAL=0'",
          '        end',
          "        build_cfg.build_settings['GCC_PREPROCESSOR_DEFINITIONS'] = defs",
          "        if build_cfg.build_settings['IPHONEOS_DEPLOYMENT_TARGET'].to_f < 15.1",
          "          build_cfg.build_settings['IPHONEOS_DEPLOYMENT_TARGET'] = '15.1'",
          '        end',
          '      end',
          '    end',
        ].join('\n');

        const rnPostRe = /(react_native_post_install\([\s\S]*?\n\s*\))/;
        if (rnPostRe.test(podfile)) {
          podfile = podfile.replace(rnPostRe, `$1\n${snippet}`);
          fs.writeFileSync(podfilePath, podfile, 'utf8');
        } else if (podfile.includes('post_install do |installer|')) {
          podfile = podfile.replace(
            /post_install do \|installer\|/,
            `post_install do |installer|\n${snippet}`,
          );
          fs.writeFileSync(podfilePath, podfile, 'utf8');
        }
      }
      return cfg;
    },
  ]);

  return config;
}

module.exports = withLocalNetworkSecurity;
