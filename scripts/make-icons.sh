#!/bin/bash
# Regenerates the app and web icons from apps/web/public/icon.svg.
# Outputs are committed, so normal builds do not need to run this.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SVG="$ROOT/apps/web/public/icon.svg"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# Rendered natively so the corners stay transparent (see render-icon.swift).
xcrun swiftc -O "$ROOT/scripts/render-icon.swift" -o "$TMP/render-icon"
RENDER="$TMP/render-icon"

# Web: apple-touch-icon. iOS rounds the corners itself and paints transparency
# black, so the square is filled with the icon's own dark colour.
"$RENDER" "$SVG" "$ROOT/apps/web/public/icon-180.png" 180 180 --fill 16171b

# macOS: the art occupies ~80% of the canvas, per Apple's icon grid, with a soft
# shadow. Each size is drawn from the vector, not scaled down from a large one.
SET="$TMP/AppIcon.iconset"
mkdir -p "$SET"
for s in 16 32 128 256 512; do
  for scale in 1 2; do
    px=$((s * scale))
    art=$((px * 824 / 1024))
    [ $(((px - art) % 2)) -eq 0 ] || art=$((art + 1)) # keep the art centred on whole pixels
    name="icon_${s}x${s}.png"
    [ "$scale" -eq 2 ] && name="icon_${s}x${s}@2x.png"
    "$RENDER" "$SVG" "$SET/$name" "$px" "$art" --shadow
  done
done
iconutil -c icns "$SET" -o "$ROOT/apps/macos/Resources/AppIcon.icns"
echo "icons written"
