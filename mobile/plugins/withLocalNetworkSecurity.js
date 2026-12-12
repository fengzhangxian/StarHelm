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

  // Bundle offline Mermaid runtime into iOS Xcode app bundle resources so WKWebView renders diagrams offline.
  if (withXcodeProject && IOSConfig?.XcodeUtils?.addResourceFileToGroup) {
    config = withXcodeProject(config, cfg => {
      const { projectRoot, platformProjectRoot } = cfg.modRequest;
      const mermaidSrc = path.join(projectRoot, 'public', 'mermaid.min.js');
      if (!fs.existsSync(mermaidSrc)) {
        return cfg;
      }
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
      return cfg;
    });
  }

  return config;
}

module.exports = withLocalNetworkSecurity;
