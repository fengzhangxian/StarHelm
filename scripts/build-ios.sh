#!/usr/bin/env bash
set -euo pipefail

# Build StarHelm Mobile for iOS on macOS (Xcode + CocoaPods required).
# Usage:
#   bash scripts/build-ios.sh [version] [mode]
# Modes:
#   unsigned  (default) - Build Release arm64 .ipa without signing (for AltStore/Sideloadly/TrollStore)
#   simulator           - Build iOS Simulator .app for local testing in Xcode Simulator

VERSION="${1:-0.1.125}"
MODE="${2:-unsigned}"
ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
MOBILE_DIR="$ROOT_DIR/mobile"
OUT_DIR="$ROOT_DIR/dist"

BASE="${VERSION%%-*}"
IFS='.' read -r MAJ MIN PAT <<< "$BASE"
MAJ="${MAJ:-0}"; MIN="${MIN:-0}"; PAT="${PAT:-0}"
BUILD_NUM=$(( MAJ * 1000000 + MIN * 1000 + PAT ))
if (( BUILD_NUM < 1 )); then BUILD_NUM=1; fi

echo "==> Building StarHelm Mobile iOS v${VERSION} (build ${BUILD_NUM}, mode=${MODE})"
cd "$MOBILE_DIR"

npm ci
npm run typecheck
npm test

export EXPO_NO_TELEMETRY=1
export STARHELM_MOBILE_VERSION="$VERSION"
export STARHELM_IOS_BUILD_NUMBER="$BUILD_NUM"

npx expo prebuild --platform ios --no-install
test -f ios/StarHelm/mermaid.min.js

(cd ios && pod install)

mkdir -p "$OUT_DIR"

if [[ "$MODE" == "simulator" ]]; then
  xcodebuild \
    -workspace ios/StarHelm.xcworkspace \
    -scheme StarHelm \
    -configuration Release \
    -sdk iphonesimulator \
    -destination 'generic/platform=iOS Simulator' \
    -derivedDataPath ios/build-sim \
    build
  APP_PATH="ios/build-sim/Build/Products/Release-iphonesimulator/StarHelm.app"
  echo "==> Simulator app ready: $MOBILE_DIR/$APP_PATH"
  exit 0
fi

xcodebuild \
  -workspace ios/StarHelm.xcworkspace \
  -scheme StarHelm \
  -configuration Release \
  -sdk iphoneos \
  -destination 'generic/platform=iOS' \
  -derivedDataPath ios/build \
  CODE_SIGN_IDENTITY="" \
  CODE_SIGNING_REQUIRED=NO \
  CODE_SIGNING_ALLOWED=NO \
  build

APP_PATH="$MOBILE_DIR/ios/build/Build/Products/Release-iphoneos/StarHelm.app"
test -d "$APP_PATH"
test -f "$APP_PATH/main.jsbundle"
test -f "$APP_PATH/mermaid.min.js"

STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT
mkdir -p "$STAGE/Payload"
cp -R "$APP_PATH" "$STAGE/Payload/StarHelm.app"

IPA_OUT="$OUT_DIR/StarHelm-v${VERSION}-ios-unsigned.ipa"
(cd "$STAGE" && zip -qry "$IPA_OUT" Payload)
echo "==> iOS IPA ready: $IPA_OUT"
ls -lh "$IPA_OUT"
