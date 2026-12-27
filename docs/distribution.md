# Termvim — Distribution

## What ships

`Termvim.app` (108 MB universal; the DMG is 33 MB):

```
Termvim.app/Contents/
  MacOS/Termvim        Swift app (arm64 + x86_64, minimum macOS 14.0)
  MacOS/termvimd       Go core, static, no cgo (arm64 + x86_64, minimum macOS 13.0)
  Resources/web/       built web client, served by the core to paired browsers
  Resources/AppIcon.icns   drawn from apps/web/public/icon.svg by scripts/make-icons.sh
  Info.plist           dev.termvim.Termvim, LSMinimumSystemVersion 14.0
```

There are no other runtime dependencies. Shells are the user's own. The ngrok
client is compiled into `termvimd` (official Go SDK). `cloudflared` is **not**
bundled: Termvim looks for an existing install (`/opt/homebrew/bin`, `/usr/local/bin`,
`PATH`) and tells the user how to install it if missing.

## Building a release

```bash
scripts/build.sh --universal     # build/Termvim.app
scripts/package-dmg.sh           # build/Termvim-<version>.dmg (Applications shortcut, UDZO)
```

The DMG opens on an install window: a dark background with an arrow from the app to a
drop zone around the Applications shortcut, and the line "Drag Termvim to the
Applications folder". `scripts/dmg-layout.swift` draws the background (1x and 2x in one
TIFF) and writes the volume's `.DS_Store` itself, so packaging never scripts Finder or
needs the Automation permission. Finder draws icon labels dark on any picture background,
so the Applications shortcut is named with a single space (no label) and the art draws
"Applications" in white under it. With tabs set to "Always" in System Settings and
another Finder window open, Finder opens the volume as a tab at that window's size, so
the art is drawn on a larger canvas and a bigger window shows more background rather
than white. `APP=` and `DMG=` override the input app and
the output path, for a test build that must not replace a release.

The version comes from `TERMVIM_VERSION` (default `0.1.11`). `scripts/build.sh` writes it
to `CFBundleShortVersionString` and stamps it into `termvimd` (`-X main.version`).

## Signing and notarization

Without configuration, `build.sh` signs the app **ad hoc** and the DMG is unsigned. That
is enough to run on the build machine, but Gatekeeper blocks it elsewhere. For
distribution:

1. A **Developer ID Application** certificate in the login keychain.
2. Build with hardened runtime and a timestamp:
   ```bash
   CODESIGN_IDENTITY="Developer ID Application: Your Name (TEAMID)" scripts/build.sh --universal
   ```
   `build.sh` signs `termvimd` first, then the app, both with `--options runtime --timestamp`.
   No entitlements are needed: no JIT, no unsigned memory, no library validation exceptions.
3. Store notarization credentials once:
   ```bash
   xcrun notarytool store-credentials termvim-notary --apple-id you@example.com --team-id TEAMID
   ```
4. Package and notarize:
   ```bash
   CODESIGN_IDENTITY="Developer ID Application: …" NOTARY_PROFILE=termvim-notary scripts/package-dmg.sh
   ```
   This notarizes the app and staples its ticket, then builds the DMG from the stapled
   app, signs, notarizes and staples the DMG. Both carry a ticket, so a copy dragged
   out of the image opens offline too.

Releases from 0.1.2 on are signed with the Developer ID of team `X8GBN9P45D` and
notarized. Check a build with `spctl -a -vvv build/Termvim.app` and
`spctl -a -vvv -t install build/Termvim-<version>.dmg`: both should report
`source=Notarized Developer ID`.

## Permissions at runtime

Termvim requests nothing at launch. It asks for notification permission the first
time remote access is enabled (to announce pairing requests and tunnel drops). It
never requests Full Disk Access, Accessibility, Screen Recording or Automation.
Programs run inside Termvim may trigger macOS privacy prompts (for example when a
shell lists `~/Desktop`). macOS shows these for Termvim, because it is the responsible
process.

## Releases and update checks

Releases are published on GitHub (`afraprg/termvim`). To publish one:

```bash
export CODESIGN_IDENTITY="Developer ID Application: …" NOTARY_PROFILE=termvim-notary
TERMVIM_VERSION=0.2.0 scripts/build.sh --universal
scripts/package-dmg.sh                        # build/Termvim-0.2.0.dmg, notarized
cp build/Termvim-0.2.0.dmg build/Termvim.dmg  # stable name: README links to releases/latest/download/Termvim.dmg
git tag v0.2.0 && git push origin v0.2.0
gh release create v0.2.0 build/Termvim.dmg --title "Termvim 0.2.0" --notes-file NOTES.md
```

The tag must be `v` plus the version in the app (`CFBundleShortVersionString`). The
release notes become the text of the app's update dialog (Markdown marks and code
blocks are dropped, at most 600 characters), so put the short summary first.

**How the app checks** (`Updater.swift`, `TermvimKit/Updates.swift`):

- At most once a day, never on every launch: a minute after launch it checks only if 24
  hours have passed since the last check, then looks again hourly to see whether a check
  is due. A failed check counts too, so being offline never means a request every hour.
- One `GET https://api.github.com/repos/afraprg/termvim/releases/latest`, ephemeral
  session (no cookies or cache on disk), `User-Agent: Termvim/<version>`. Nothing about
  the user or the Mac is sent.
- Drafts and pre-releases are ignored. The release page link is only followed if it is
  `https://github.com/afraprg/termvim/releases/…`.
- A newer version shows a dialog with the notes: **Download** opens the release page in
  the browser, **Later**, or **Skip This Version** (not offered again automatically).
  The dialog waits until Termvim is the active app and no other dialog is open.
- **Termvim ▸ Check for Updates…** checks now and also says when there is nothing new.
  **Settings ▸ General ▸ Updates** turns the daily check off.
- Nothing is downloaded or installed by the app. A future auto-updater (e.g. Sparkle with
  EdDSA-signed appcasts) must update the app and `termvimd` together, since they share
  a protocol version.
- While the repository is private, GitHub answers 404 to the unauthenticated check,
  which the app treats as "no release".

## Uninstalling

Delete `Termvim.app`, then optionally:

```bash
rm -rf ~/Library/Application\ Support/Termvim          # sessions, devices, settings, logs
security delete-generic-password -s dev.termvim.credentials -a ngrok-authtoken
security delete-generic-password -s dev.termvim.credentials -a cloudflare-tunnel-token
```
