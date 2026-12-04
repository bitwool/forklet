#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/../.." && pwd)"
VERSION="${VERSION:-0.1.0}"
BUILD_TIME="${BUILD_TIME:-$(date '+%Y-%m-%d %H:%M %z')}"
MIHOMO_VERSION="v1.19.34"
MIHOMO_ASSET="mihomo-darwin-arm64-${MIHOMO_VERSION}.gz"
MIHOMO_URL="https://github.com/MetaCubeX/mihomo/releases/download/${MIHOMO_VERSION}/${MIHOMO_ASSET}"
EXPECTED_GZ_SHA256="${EXPECTED_GZ_SHA256:-1a7a20eca63fbbaec90137717465bfde488d0db2a3a79b8fadebf9b2545b6e4c}"
EXPECTED_MIHOMO_SHA256="${EXPECTED_MIHOMO_SHA256:-a55a9073f9b7b1fa596a82c034d2dae3407ec34732102b6e42c5513ce3033f34}"
MIHOMO_BIN="${MIHOMO_BIN:-}"
ALLOW_NO_CORE="${ALLOW_NO_CORE:-0}"
SIGN_IDENTITY="${APPLE_SIGN_IDENTITY:--}"
CACHE_DIR="${HOME}/Library/Caches/Forklet"
CACHED_MIHOMO="${CACHE_DIR}/mihomo-${MIHOMO_VERSION}-darwin-arm64"

DIST_DIR="$ROOT_DIR/dist"
STAGE_DIR="$(mktemp -d "${TMPDIR:-/tmp}/forklet-dmg.XXXXXX")"
trap 'rm -rf "$STAGE_DIR"' EXIT

APP_DIR="$STAGE_DIR/Forklet.app"
DMG_NAME="Forklet-${VERSION}-darwin-arm64.dmg"
DMG_PATH="$DIST_DIR/$DMG_NAME"

mkdir -p "$DIST_DIR" "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources/core"

echo "==> [1/5] Building Forklet ${VERSION} (${BUILD_TIME}) darwin/arm64 binary..."
(
  cd "$ROOT_DIR"
  CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 go build -buildvcs=false -trimpath \
    -ldflags="-s -w -X 'github.com/bitwool/forklet/internal/buildinfo.Version=${VERSION}' -X 'github.com/bitwool/forklet/internal/buildinfo.BuildTime=${BUILD_TIME}'" \
    -o "$APP_DIR/Contents/MacOS/Forklet" ./cmd/forklet
)

echo "==> [2/5] Bundling Mihomo ${MIHOMO_VERSION} core..."
if [[ -z "$MIHOMO_BIN" && "$ALLOW_NO_CORE" != "1" ]]; then
  mkdir -p "$CACHE_DIR"
  if [[ ! -f "$CACHED_MIHOMO" ]]; then
    echo "    Downloading official Mihomo ${MIHOMO_VERSION} to cache..."
    TMP_GZ="${STAGE_DIR}/${MIHOMO_ASSET}"
    curl -fsSL "$MIHOMO_URL" -o "$TMP_GZ"
    ACTUAL_GZ_SHA256="$(shasum -a 256 "$TMP_GZ" | awk '{print $1}')"
    if [[ -n "$EXPECTED_GZ_SHA256" && "$ACTUAL_GZ_SHA256" != "$EXPECTED_GZ_SHA256" ]]; then
      echo "ERROR: Mihomo archive SHA256 mismatch!" >&2
      echo "  got:  $ACTUAL_GZ_SHA256" >&2
      echo "  want: $EXPECTED_GZ_SHA256" >&2
      exit 1
    fi
    gunzip -c "$TMP_GZ" > "${CACHED_MIHOMO}.tmp"
    chmod +x "${CACHED_MIHOMO}.tmp"
    mv "${CACHED_MIHOMO}.tmp" "$CACHED_MIHOMO"
  else
    echo "    Using cached Mihomo binary: $CACHED_MIHOMO"
  fi
  MIHOMO_BIN="$CACHED_MIHOMO"
fi

if [[ -n "$MIHOMO_BIN" ]]; then
  if [[ ! -f "$MIHOMO_BIN" ]]; then
    echo "ERROR: MIHOMO_BIN not found: $MIHOMO_BIN" >&2
    exit 1
  fi
  ACTUAL_SHA256="$(shasum -a 256 "$MIHOMO_BIN" | awk '{print $1}')"
  if [[ -n "$EXPECTED_MIHOMO_SHA256" && "$ACTUAL_SHA256" != "$EXPECTED_MIHOMO_SHA256" ]]; then
    echo "ERROR: Mihomo SHA256 mismatch!" >&2
    echo "  got:  $ACTUAL_SHA256" >&2
    echo "  want: $EXPECTED_MIHOMO_SHA256" >&2
    exit 1
  fi
  cp "$MIHOMO_BIN" "$APP_DIR/Contents/Resources/core/mihomo"
  chmod +x "$APP_DIR/Contents/Resources/core/mihomo"
  printf "%s  mihomo\n" "$ACTUAL_SHA256" > "$APP_DIR/Contents/Resources/core/mihomo.sha256"
  echo "    Verified Mihomo SHA256: $ACTUAL_SHA256"
else
  echo "    WARN: ALLOW_NO_CORE=1 set; skipping embedded mihomo binary (smoke build only)."
fi

echo "==> [3/5] Writing Info.plist and AppIcon.icns..."
sed "s/__VERSION__/${VERSION}/g" "$ROOT_DIR/packaging/macos/Info.plist.tmpl" > "$APP_DIR/Contents/Info.plist"
if [[ ! -f "$ROOT_DIR/packaging/macos/AppIcon.icns" && -f "$ROOT_DIR/packaging/macos/AppIcon-1024.png" ]]; then
  ICONSET="${STAGE_DIR}/AppIcon.iconset"
  mkdir -p "$ICONSET"
  for sz in 16 32 128 256 512; do
    sips -s format png -z "$sz" "$sz" "$ROOT_DIR/packaging/macos/AppIcon-1024.png" --out "$ICONSET/icon_${sz}x${sz}.png" >/dev/null
    sz2=$((sz * 2))
    sips -s format png -z "$sz2" "$sz2" "$ROOT_DIR/packaging/macos/AppIcon-1024.png" --out "$ICONSET/icon_${sz}x${sz}@2x.png" >/dev/null
  done
  iconutil -c icns "$ICONSET" -o "$ROOT_DIR/packaging/macos/AppIcon.icns"
fi
if [[ -f "$ROOT_DIR/packaging/macos/AppIcon.icns" ]]; then
  cp "$ROOT_DIR/packaging/macos/AppIcon.icns" "$APP_DIR/Contents/Resources/AppIcon.icns"
fi

echo "==> [4/5] Codesigning Forklet.app (identity: ${SIGN_IDENTITY})..."
codesign --force --deep --sign "$SIGN_IDENTITY" "$APP_DIR"

echo "==> [5/5] Creating compressed DMG via hdiutil..."
ln -s /Applications "$STAGE_DIR/Applications"
rm -f "$DMG_PATH" "${DMG_PATH}.sha256"
hdiutil create \
  -volname "Forklet ${VERSION}" \
  -srcfolder "$STAGE_DIR" \
  -ov \
  -format UDZO \
  "$DMG_PATH" >/dev/null

(
  cd "$DIST_DIR"
  shasum -a 256 "$DMG_NAME" > "${DMG_NAME}.sha256"
)

echo "Done:"
echo "  DMG:    $DMG_PATH"
echo "  SHA256: $(cat "${DMG_PATH}.sha256")"
