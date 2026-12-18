#!/usr/bin/env bash
set -euo pipefail

# Local macOS Universal (.app + .dmg + .zip) build script with bundled mcore-plugin-mihomo.
# Usage:
#   ./scripts/build-macos.sh [version]
# Optional environment variables:
#   MIHOMO_BIN=/path/to/mihomo   Bundle a local mihomo core binary inside the plugin folder.
#   SIGN_ID="Developer ID ..."   Pass through to `mygo build -sign` (default: ad-hoc "-").

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
APP_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
cd "${APP_DIR}"

VER="${1:-}"
if [[ -z "${VER}" ]]; then
  VER="$(python3 -c 'import json; print(json.load(open("mygo.json"))["version"])')"
fi
VER="${VER#v}"

echo "==> Running mygo vet & unit tests..."
go tool mygo vet .
CGO_ENABLED=0 go test -count=1 ./...

PLUGIN_DIR="resources/darwin/plugins/mihomo"
EXT_RES_DIR="resources/darwin/extensions"
rm -rf "resources/darwin/plugins" "${EXT_RES_DIR}"
mkdir -p "${PLUGIN_DIR}"
trap 'rm -rf "resources/darwin/plugins" "${EXT_RES_DIR}"' EXIT
if [[ -d "extensions/mcore-memo-chrome" ]]; then
  mkdir -p "${EXT_RES_DIR}"
  cp -R "extensions/mcore-memo-chrome" "${EXT_RES_DIR}/"
fi

echo "==> Building universal mcore-plugin-mihomo (arm64 + amd64)..."
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -ldflags="-s -w" -o "${PLUGIN_DIR}/mcore-plugin-mihomo-arm64" ./cmd/mcore-plugin-mihomo
CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -ldflags="-s -w" -o "${PLUGIN_DIR}/mcore-plugin-mihomo-amd64" ./cmd/mcore-plugin-mihomo
lipo -create -output "${PLUGIN_DIR}/mcore-plugin-mihomo" \
  "${PLUGIN_DIR}/mcore-plugin-mihomo-arm64" \
  "${PLUGIN_DIR}/mcore-plugin-mihomo-amd64"
rm -f "${PLUGIN_DIR}/mcore-plugin-mihomo-arm64" "${PLUGIN_DIR}/mcore-plugin-mihomo-amd64"
chmod +x "${PLUGIN_DIR}/mcore-plugin-mihomo"

cat > "${PLUGIN_DIR}/plugin.json" <<'EOF'
{
  "id": "mihomo",
  "name": "Mihomo 通用内核",
  "version": "1.0.0",
  "description": "支持 VLESS-REALITY / XTLS-Vision / VMess / Trojan / Hysteria2 / TUIC / Clash JSON & YAML",
  "binary_windows": "mcore-plugin-mihomo.exe",
  "binary_darwin": "mcore-plugin-mihomo",
  "binary_linux": "mcore-plugin-mihomo",
  "extensions": [".json", ".yaml", ".yml", ".txt", ".uri", ".list", ".sub", ".conf"]
}
EOF

if [[ -n "${MIHOMO_BIN:-}" && -f "${MIHOMO_BIN}" ]]; then
  cp "${MIHOMO_BIN}" "${PLUGIN_DIR}/mihomo"
  chmod +x "${PLUGIN_DIR}/mihomo"
  echo "==> Bundled mihomo binary from ${MIHOMO_BIN}"
fi

BUILD_ARGS=(-platform darwin/universal -version "${VER}" -skip-notarize)
if [[ -n "${SIGN_ID:-}" ]]; then
  BUILD_ARGS+=(-sign "${SIGN_ID}")
fi

echo "==> Building MCore v${VER} (darwin/universal)..."
go tool mygo build "${BUILD_ARGS[@]}"

OUT_DMG="build/MCore-v${VER}-darwin-universal.dmg"
OUT_ZIP="build/MCore-v${VER}-darwin-universal.zip"
rm -f "${OUT_DMG}" "${OUT_ZIP}"

if ls build/darwin-universal/*.dmg >/dev/null 2>&1; then
  cp build/darwin-universal/*.dmg "${OUT_DMG}"
fi
if [[ -d build/darwin-universal/MCore.app ]]; then
  (cd build/darwin-universal && zip -qry "../MCore-v${VER}-darwin-universal.zip" MCore.app)
fi

shasum -a 256 "${OUT_DMG}" "${OUT_ZIP}" 2>/dev/null | tee build/SHA256SUMS-macos.txt || true
echo "✓ macOS universal build ready in build/"
