#!/usr/bin/env bash
set -euo pipefail

VERSION="${1:-0.1.0}"
ARCH="${2:-$(uname -m)}"
if [[ "$ARCH" == "x86_64" ]]; then ARCH="amd64"; fi
if [[ "$ARCH" == "aarch64" ]]; then ARCH="arm64"; fi

VER_CLEAN="${VERSION#v}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
OUT_DIR="${OUT_DIR:-$PROJECT_ROOT/dist}"
mkdir -p "$OUT_DIR"
OUT_DIR="$(cd "$OUT_DIR" && pwd)"

COMMIT="$(git -C "$PROJECT_ROOT" rev-parse --short HEAD 2>/dev/null || echo dev)"
BUILD_DATE="$(date -u +%Y-%m-%d)"
LDFLAGS="-s -w -X starhelm/internal/buildinfo.Version=${VER_CLEAN} -X starhelm/internal/buildinfo.Commit=${COMMIT} -X starhelm/internal/buildinfo.BuildDate=${BUILD_DATE}"

APP_DIR="$OUT_DIR/StarHelm.app"
rm -rf "$APP_DIR"
mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources"

echo "Building StarHelm v${VER_CLEAN} (darwin/${ARCH}, commit ${COMMIT})..."
(
  cd "$PROJECT_ROOT"
  GOOS=darwin GOARCH="$ARCH" CGO_ENABLED=0 GOWORK=off \
    go build -buildvcs=false -ldflags "$LDFLAGS" -o "$APP_DIR/Contents/MacOS/StarHelm" .
)
chmod +x "$APP_DIR/Contents/MacOS/StarHelm"

# Build macOS .icns from build/StarHelm.png when running on macOS
PNG_SRC="$PROJECT_ROOT/build/StarHelm.png"
if [[ "$(uname -s)" == "Darwin" && -f "$PNG_SRC" ]] && command -v sips >/dev/null 2>&1 && command -v iconutil >/dev/null 2>&1; then
  ICONSET="$OUT_DIR/StarHelm.iconset"
  rm -rf "$ICONSET"
  mkdir -p "$ICONSET"
  for sz in 16 32 128 256 512; do
    sips -z "$sz" "$sz" "$PNG_SRC" --out "$ICONSET/icon_${sz}x${sz}.png" >/dev/null
    dbl=$((sz * 2))
    if [[ "$dbl" -le 1024 ]]; then
      sips -z "$dbl" "$dbl" "$PNG_SRC" --out "$ICONSET/icon_${sz}x${sz}@2x.png" >/dev/null
    fi
  done
  iconutil -c icns "$ICONSET" -o "$APP_DIR/Contents/Resources/StarHelm.icns"
  rm -rf "$ICONSET"
fi

cat > "$APP_DIR/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleDevelopmentRegion</key>
  <string>zh_CN</string>
  <key>CFBundleDisplayName</key>
  <string>星舵 StarHelm</string>
  <key>CFBundleExecutable</key>
  <string>StarHelm</string>
  <key>CFBundleIconFile</key>
  <string>StarHelm.icns</string>
  <key>CFBundleIdentifier</key>
  <string>io.starhelm.app</string>
  <key>CFBundleInfoDictionaryVersion</key>
  <string>6.0</string>
  <key>CFBundleName</key>
  <string>StarHelm</string>
  <key>CFBundlePackageType</key>
  <string>APPL</string>
  <key>CFBundleShortVersionString</key>
  <string>${VER_CLEAN}</string>
  <key>CFBundleVersion</key>
  <string>${VER_CLEAN}</string>
  <key>LSApplicationCategoryType</key>
  <string>public.app-category.developer-tools</string>
  <key>LSMinimumSystemVersion</key>
  <string>12.0</string>
  <key>NSHighResolutionCapable</key>
  <true/>
</dict>
</plist>
EOF

# Ad-hoc sign on macOS so local launch works cleanly
if [[ "$(uname -s)" == "Darwin" ]] && command -v codesign >/dev/null 2>&1; then
  codesign --force --deep --sign - "$APP_DIR" || true
fi

# 1. Portable ZIP (zero-install mode with StarHelm.portable marker alongside StarHelm.app)
PORTABLE_STAGE="$OUT_DIR/_portable_stage_darwin_${ARCH}"
rm -rf "$PORTABLE_STAGE"
mkdir -p "$PORTABLE_STAGE"
cp -R "$APP_DIR" "$PORTABLE_STAGE/StarHelm.app"
printf "portable=true\n" > "$PORTABLE_STAGE/StarHelm.portable"
cat > "$PORTABLE_STAGE/README_PORTABLE.txt" <<EOF
星舵 StarHelm v${VER_CLEAN} 免安装便携版 (macOS ${ARCH})
======================================================
1. 首次启动前请先在终端对解压目录执行以下命令解除隔离标记（避免 macOS Gatekeeper 拦截或触发 App Translocation 导致便携数据目录失效）：
   xattr -cr StarHelm.app
2. 解除隔离后双击 StarHelm.app 即可运行；同目录包含 StarHelm.portable 标记文件，数据将保存在同级 data/ 目录中。
3. 开源仓库：https://github.com/fengzhangxian/StarHelm
EOF

PORTABLE_ZIP="$OUT_DIR/StarHelm-v${VER_CLEAN}-darwin-${ARCH}-portable.zip"
rm -f "$PORTABLE_ZIP"
(cd "$PORTABLE_STAGE" && zip -qry "$PORTABLE_ZIP" .)
rm -rf "$PORTABLE_STAGE"
echo "Built portable ZIP: $PORTABLE_ZIP"

# 2. DMG Installer (macOS only via hdiutil)
if [[ "$(uname -s)" == "Darwin" ]] && command -v hdiutil >/dev/null 2>&1; then
  DMG_STAGE="$OUT_DIR/_dmg_stage_${ARCH}"
  rm -rf "$DMG_STAGE"
  mkdir -p "$DMG_STAGE"
  cp -R "$APP_DIR" "$DMG_STAGE/StarHelm.app"
  ln -s /Applications "$DMG_STAGE/Applications"
  cat > "$DMG_STAGE/首次打开说明.txt" <<EOF
星舵 StarHelm v${VER_CLEAN} (macOS ${ARCH}) 安装说明
==================================================
1. 请先将 StarHelm.app 拖入右侧 Applications（应用程序）文件夹，不要直接在 DMG 镜像内运行。
2. 如首次打开提示「已损坏」或「无法验证开发者」，请在终端执行一次：
   xattr -cr /Applications/StarHelm.app
EOF
  DMG_PATH="$OUT_DIR/StarHelm-v${VER_CLEAN}-darwin-${ARCH}.dmg"
  rm -f "$DMG_PATH"
  for attempt in 1 2 3; do
    if hdiutil create -volname "StarHelm ${VER_CLEAN}" -srcfolder "$DMG_STAGE" -ov -format UDZO "$DMG_PATH"; then
      break
    fi
    if [[ "$attempt" -eq 3 ]]; then
      echo "hdiutil create failed after 3 attempts" >&2
      exit 1
    fi
    echo "hdiutil create failed (attempt $attempt), retrying in 4s..." >&2
    rm -f "$DMG_PATH"
    sleep 4
  done
  rm -rf "$DMG_STAGE"
  echo "Built DMG installer: $DMG_PATH"
fi
