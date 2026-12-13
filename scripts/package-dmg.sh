#!/bin/bash
# Packages build/Termvim.app into a compressed, read-only disk image with an
# Applications shortcut. Signs the image when CODESIGN_IDENTITY is set, and
# notarizes it when NOTARY_PROFILE names a stored notarytool profile
# (xcrun notarytool store-credentials).
#
#   scripts/build.sh --universal && scripts/package-dmg.sh
set -euo pipefail
cd "$(dirname "$0")/.."

APP=build/Termvim.app
[ -d "$APP" ] || { echo "$APP missing: run scripts/build.sh first" >&2; exit 1; }
VERSION=$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "$APP/Contents/Info.plist")
DMG="build/Termvim-$VERSION.dmg"

STAGE=$(mktemp -d /tmp/tvdmg-XXXX)
trap 'rm -rf "$STAGE"' EXIT
ditto "$APP" "$STAGE/Termvim.app"
ln -s /Applications "$STAGE/Applications"

rm -f "$DMG"
hdiutil create -quiet -volname "Termvim $VERSION" -srcfolder "$STAGE" -fs HFS+ -format UDZO -imagekey zlib-level=9 "$DMG"

if [ -n "${CODESIGN_IDENTITY:-}" ]; then
  codesign --sign "$CODESIGN_IDENTITY" --timestamp "$DMG"
fi
if [ -n "${NOTARY_PROFILE:-}" ]; then
  [ -n "${CODESIGN_IDENTITY:-}" ] || { echo "notarization needs a Developer ID signature (CODESIGN_IDENTITY)" >&2; exit 1; }
  xcrun notarytool submit "$DMG" --keychain-profile "$NOTARY_PROFILE" --wait
  xcrun stapler staple "$DMG"
fi

hdiutil verify -quiet "$DMG"
echo "$DMG ($(du -h "$DMG" | cut -f1))"
