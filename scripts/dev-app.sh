#!/bin/bash
# Fast inner loop: rebuilds the Swift app (debug) into an existing
# build/Termvim.app (from scripts/build.sh) and re-signs it ad hoc.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
APP="$ROOT/build/Termvim.app"
[ -d "$APP" ] || { echo "run scripts/build.sh first" >&2; exit 1; }
cd "$ROOT/apps/macos"
swift build
rsync -a --delete "$ROOT/apps/web/dist/" "$APP/Contents/Resources/web/"
cp "$(swift build --show-bin-path)/Termvim" "$APP/Contents/MacOS/Termvim"
# go build will not overwrite a universal (lipo) binary from build.sh.
rm -f "$APP/Contents/MacOS/termvimd"
(cd "$ROOT/core" && go build -o "$APP/Contents/MacOS/termvimd" ./cmd/termvimd)
codesign --force -s - "$APP/Contents/MacOS/termvimd" 2>/dev/null
codesign --force -s - "$APP" 2>/dev/null
echo "updated $APP"
