#!/bin/bash
# Packages build/Termvim.app into a compressed, read-only disk image with an
# Applications shortcut, in a window laid out by dmg-layout.swift: a background
# that says to drag the app onto Applications, and the app's icon on the volume.
# Signs the image when CODESIGN_IDENTITY is set. When
# NOTARY_PROFILE names a stored notarytool profile (xcrun notarytool
# store-credentials), notarizes and staples both the app and the image.
#
#   scripts/build.sh --universal && scripts/package-dmg.sh
set -euo pipefail
cd "$(dirname "$0")/.."

APP=${APP:-build/Termvim.app}
[ -d "$APP" ] || { echo "$APP missing: run scripts/build.sh first" >&2; exit 1; }
VERSION=$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "$APP/Contents/Info.plist")
VOLNAME="Termvim $VERSION"
DMG=${DMG:-build/Termvim-$VERSION.dmg}

if [ -n "${NOTARY_PROFILE:-}" ]; then
  [ -n "${CODESIGN_IDENTITY:-}" ] || { echo "notarization needs a Developer ID signature (CODESIGN_IDENTITY)" >&2; exit 1; }
fi

WORK=$(mktemp -d /tmp/tvdmg-XXXX)
STAGE="$WORK/stage"
MNT="$WORK/mnt"
mkdir "$STAGE" "$MNT"
cleanup() {
  hdiutil detach -quiet -force "$MNT" 2>/dev/null || true
  rm -rf "$WORK"
}
trap cleanup EXIT

# Notarize and staple the app itself first, so a copy dragged out of the
# image opens offline too. Skipped when the app already carries a valid ticket.
if [ -n "${NOTARY_PROFILE:-}" ] && ! xcrun stapler validate -q "$APP" 2>/dev/null; then
  ditto -c -k --keepParent "$APP" "$WORK/Termvim.zip"
  xcrun notarytool submit "$WORK/Termvim.zip" --keychain-profile "$NOTARY_PROFILE" --wait
  rm "$WORK/Termvim.zip"
  xcrun stapler staple "$APP"
fi

ditto "$APP" "$STAGE/Termvim.app"
ln -s /Applications "$STAGE/ " # named " " so Finder shows no dark label: see dmg-layout.swift

# Window art at 1x and 2x in one TIFF, so it is sharp on Retina displays.
xcrun swiftc -O scripts/dmg-layout.swift -o "$WORK/dmg-layout"
mkdir "$STAGE/.background"
"$WORK/dmg-layout" background "$WORK/bg.png" 1
"$WORK/dmg-layout" background "$WORK/bg@2x.png" 2
tiffutil -cathidpicheck "$WORK/bg.png" "$WORK/bg@2x.png" -out "$STAGE/.background/background.tiff" 2>/dev/null
cp apps/macos/Resources/AppIcon.icns "$STAGE/.VolumeIcon.icns"

# Build a writable image, write the window layout on the mounted volume (the
# alias to the background needs the volume's own file IDs), then compress it.
hdiutil create -quiet -volname "$VOLNAME" -srcfolder "$STAGE" -fs HFS+ -format UDRW \
  -size "$(( $(du -sm "$STAGE" | cut -f1) + 32 ))m" "$WORK/rw.dmg"
hdiutil attach -quiet -nobrowse -noverify -noautoopen -mountpoint "$MNT" "$WORK/rw.dmg"
"$WORK/dmg-layout" dsstore "$MNT"
xattr -wx com.apple.FinderInfo 0000000000000000040000000000000000000000000000000000000000000000 "$MNT" # custom volume icon
rm -rf "$MNT/.fseventsd" "$MNT/.Trashes" "$MNT/.Spotlight-V100"
for attempt in 1 2 3 4 5; do
  hdiutil detach -quiet "$MNT" && break
  [ "$attempt" -lt 5 ] || { echo "cannot detach $MNT" >&2; exit 1; }
  sleep 1
done

hdiutil resize -quiet -sectors min "$WORK/rw.dmg"

rm -f "$DMG"
hdiutil convert -quiet "$WORK/rw.dmg" -format UDZO -imagekey zlib-level=9 -o "$DMG"

if [ -n "${CODESIGN_IDENTITY:-}" ]; then
  codesign --sign "$CODESIGN_IDENTITY" --timestamp "$DMG"
fi
if [ -n "${NOTARY_PROFILE:-}" ]; then
  xcrun notarytool submit "$DMG" --keychain-profile "$NOTARY_PROFILE" --wait
  xcrun stapler staple "$DMG"
fi

hdiutil verify -quiet "$DMG"
echo "$DMG ($(du -h "$DMG" | cut -f1))"
