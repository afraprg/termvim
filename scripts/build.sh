#!/bin/bash
# Builds the web client, the Go core and the macOS app, and assembles
# build/Termvim.app.
#
#   scripts/build.sh                 debug-friendly release build for this Mac's architecture
#   scripts/build.sh --universal     Apple Silicon + Intel (lipo)
#   scripts/build.sh --skip-web      reuse apps/web/dist
#
# Signing: set CODESIGN_IDENTITY="Developer ID Application: …" to sign with
# the hardened runtime (required for notarization). Otherwise the bundle is
# ad-hoc signed, which runs on this Mac only.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
OUT="${TERMVIM_BUILD_DIR:-$ROOT/build}"  # TERMVIM_BUILD_DIR: build elsewhere
APP="$OUT/Termvim.app"
VERSION="${TERMVIM_VERSION:-0.1.11}"
UNIVERSAL=0
SKIP_WEB=0
for a in "$@"; do
  case "$a" in
    --universal) UNIVERSAL=1 ;;
    --skip-web) SKIP_WEB=1 ;;
    *) echo "unknown option $a" >&2; exit 2 ;;
  esac
done

step() { printf '\n==> %s\n' "$*"; }
mkdir -p "$OUT"

if [ "$SKIP_WEB" = 0 ]; then
  step "Web client"
  (cd "$ROOT/apps/web" && { [ -d node_modules ] || npm ci; } && npm run build)
fi
[ -f "$ROOT/apps/web/dist/index.html" ] || { echo "apps/web/dist missing; run without --skip-web" >&2; exit 1; }

step "Terminal core (Go)"
LDFLAGS="-s -w -X main.version=$VERSION"
build_go() { # arch output
  (cd "$ROOT/core" && CGO_ENABLED=0 GOOS=darwin GOARCH="$1" go build -trimpath -ldflags "$LDFLAGS" -o "$2" ./cmd/termvimd)
}
if [ "$UNIVERSAL" = 1 ]; then
  build_go arm64 "$OUT/termvimd-arm64"
  build_go amd64 "$OUT/termvimd-amd64"
  lipo -create -output "$OUT/termvimd" "$OUT/termvimd-arm64" "$OUT/termvimd-amd64"
  rm "$OUT/termvimd-arm64" "$OUT/termvimd-amd64"
else
  build_go "$(go env GOARCH)" "$OUT/termvimd"
fi
(cd "$ROOT/core" && go build -trimpath -ldflags "$LDFLAGS" -o "$OUT/termvimctl" ./cmd/termvimctl)

step "macOS app (Swift)"
cd "$ROOT/apps/macos"
if [ "$UNIVERSAL" = 1 ]; then
  swift build -c release --arch arm64 --arch x86_64
  BIN="$(swift build -c release --arch arm64 --arch x86_64 --show-bin-path)/Termvim"
else
  swift build -c release
  BIN="$(swift build -c release --show-bin-path)/Termvim"
fi

step "Assembling $APP"
rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
cp "$BIN" "$APP/Contents/MacOS/Termvim"
cp "$OUT/termvimd" "$APP/Contents/MacOS/termvimd"
cp -R "$ROOT/apps/web/dist" "$APP/Contents/Resources/web"
cp "$ROOT/apps/macos/Resources/AppIcon.icns" "$APP/Contents/Resources/AppIcon.icns"
cat > "$APP/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key><string>Termvim</string>
  <key>CFBundleDisplayName</key><string>Termvim</string>
  <key>CFBundleIdentifier</key><string>dev.termvim.Termvim</string>
  <key>CFBundleExecutable</key><string>Termvim</string>
  <key>CFBundleIconFile</key><string>AppIcon</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>$VERSION</string>
  <key>CFBundleVersion</key><string>$VERSION</string>
  <key>LSMinimumSystemVersion</key><string>14.0</string>
  <key>LSApplicationCategoryType</key><string>public.app-category.developer-tools</string>
  <key>NSHighResolutionCapable</key><true/>
  <key>NSSupportsAutomaticTermination</key><false/>
  <key>NSSupportsSuddenTermination</key><false/>
</dict>
</plist>
PLIST

step "Signing"
if [ -n "${CODESIGN_IDENTITY:-}" ]; then
  codesign --force --options runtime --timestamp -s "$CODESIGN_IDENTITY" "$APP/Contents/MacOS/termvimd"
  codesign --force --options runtime --timestamp -s "$CODESIGN_IDENTITY" "$APP"
else
  codesign --force -s - "$APP/Contents/MacOS/termvimd"
  codesign --force -s - "$APP"
fi
codesign --verify --strict "$APP"

du -sh "$APP" | awk '{print "app size: " $1}'
lipo -archs "$APP/Contents/MacOS/Termvim" | awk '{print "Termvim archs: " $0}'
lipo -archs "$APP/Contents/MacOS/termvimd" | awk '{print "termvimd archs: " $0}'
echo "built $APP"
