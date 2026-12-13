# Termvim — Performance

All numbers below were **measured** on one machine. They are not targets, and other
machines will differ. Raw results are in `docs/benchmarks/`.

- Machine: Apple M1 Pro (10 cores), 32 GB RAM, macOS 27.2.1.
- Builds: release (`scripts/build.sh --universal`), Go 1.27.5, Swift 6.4.2.
- Date: 2026-12-13.

## Results

| Measurement | Result | How |
|---|---|---|
| App launch → first terminal frame | **663 ms** median (runs 2–5); 1162 ms for the first launch of a freshly built binary | `scripts/bench-app.sh` |
| App idle CPU, one terminal open | 0.15 % | same, over 20 s |
| App memory, one terminal open | 77 MB footprint (130 MiB RSS incl. shared frameworks) | same |
| App CPU to draw 300 full-screen frames of coloured text at 60 fps (5 s), default window | **Metal 1.0–1.2 s**; CoreText 3.1 s | `scripts/bench-render.sh`, 2026-12-13 |
| Core cold start → ready | 10 ms (median of 7) | `termvimbench` |
| Core idle CPU, 10 and 50 attached idle shells | 0.00 % | `termvimbench`, over 10 s |
| Core RSS, one session (in the app) | 21 MiB | `scripts/bench-app.sh` |
| Core RSS, 10 / 50 idle sessions (fresh core) | 36 / 104 MiB | `termvimbench --only idle` |
| Core RSS, 10 / 50 sessions after a 256 MiB burst | 73 / 132 MiB | `termvimbench` (full run) |
| Output throughput, PTY → attached client | **38.5 MiB/s** | `termvimbench`: `yes … \| head -c 256M` |
| Raw macOS PTY throughput, same command, no Termvim | 78.8 MiB/s | Python `pty` reader, 64 KiB reads |
| Headless emulator alone, plain text / coloured text | 40.7 / 50.9 MB/s | `go test -bench . ./internal/vtstate` |
| Keystroke round trip, desktop IPC (input → echo frame) | p50 0.16 ms, p99 1.0 ms | `termvimbench`, n = 500 |
| Keystroke round trip, web path in the core (WebSocket, Go client) | p50 0.16 ms, p99 0.9 ms | `TestWebKeystrokeLatency` |
| Keystroke round trip in Chrome (`ws.send` → `message`) | p50 6.2 ms, p99 7.2 ms (headed); 14.5 ms (headless, software GL) | `TERMVIM_BENCH=1 npx playwright test e2e/bench.spec.ts` |
| Attach with a full-screen snapshot (120×40 + 400 lines) | p50 0.83 ms | `termvimbench` |
| Reattach with resume offset (nothing missed) | p50 0.13 ms | `termvimbench` |
| Keystroke round trip through a real ngrok tunnel (Chrome, `ws.send` → output frame) | p50 41 ms, p90 51 ms, p99 120 ms | n = 40, free ngrok account, browser and Mac on the same connection, 2026-12-13 |

Keystroke numbers exclude rendering (one display frame) and, for remote use, the
tunnel. Over a tunnel, the network round trip to the provider's edge dominates: the
ngrok measurement above is about 40 ms on top of the 0.16 ms the core adds.

## Findings and changes made

- **Output throughput** was 30.6 MiB/s with the PTY read and processing on one
  goroutine. Splitting them (reader → bounded queue → processor) raised it to
  37–38.5 MiB/s. The core is now bound by the headless emulator (≈ 40 MB/s on
  scrolling text: copying rows in `charm.land/cvt`), at about half of the raw PTY
  rate. Making the emulator lag behind the live stream would lift this ceiling (see
  `implementation-plan.md`); clients that cannot keep up are resynced by snapshot
  either way.
- **Scrollback memory.** The emulator stores ~115 bytes per cell, so a full 5000-line
  scrollback cost 63.8 MiB per session. Scrollback is now compacted to rendered text
  every 250 ms: **5.8 MiB** for the same content. Snapshots got faster too
  (3.5 ms → 0.83 ms), because history is pre-rendered.
- **Fixed per-session cost.** Each emulator allocates a 4 MiB parser buffer for
  long OSC/DCS payloads, inside `charm.land/cvt` with no option to shrink it. Most of
  it is never touched, so it is not resident: idle sessions cost ≈ 1.7 MiB RSS each.
- **After a burst** the Go runtime keeps freed heap for reuse and returns it to the OS
  gradually, which is why RSS after the throughput test is higher than on a fresh
  core.
- **Drawing.** With CoreText, a full-screen program redrawing at 60 fps kept the
  app's main thread busy (3.1 s of CPU for 5 s of frames in the default window; in a
  1920 × 1080 full-screen window, 6.9 s for about 7 s, i.e. saturated), so keys
  waited behind drawing. SwiftTerm's Metal renderer does the same in 1.0–1.2 s
  (0.4–2.0 s full screen) and is now the default. Idle CPU is the same with both
  (0.2–0.9 % in repeated 20 s runs: noise from the rest of the machine).
- **App launch** (`TERMVIM_TRACE_LAUNCH=1` prints milestones):
  - ~250 ms until `applicationDidFinishLaunching` (dyld, AppKit, SwiftUI);
  - core start and connect ≈ 35 ms;
  - the first SwiftUI window render ≈ 100 ms;
  - the first SwiftTerm layout and draw ≈ 100 ms.

## Reproducing

```bash
scripts/build.sh --universal
build/termvimbench --core build/termvimd --json > results.json   # core, ~1 min
scripts/bench-app.sh 5                                            # app, opens windows briefly
scripts/bench-render.sh 3                                         # app drawing, Metal vs CoreText
(cd core && go test -bench . ./internal/vtstate)                  # emulator alone
(cd apps/web && TERMVIM_BENCH=1 npx playwright test e2e/bench.spec.ts --headed)
```

`termvimbench` and `bench-app.sh` use temporary data directories and stop only the
processes they start.
