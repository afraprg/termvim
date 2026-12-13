#!/bin/bash
# Measures the app's CPU cost of drawing a busy full-screen program: 300 frames
# of coloured text at ~60 fps (like htop or a TUI redrawing), with the Metal
# renderer and with CoreText (TERMVIM_METAL=0). Uses throwaway data
# directories; stops only the app instances it starts.
#
#   scripts/build.sh && scripts/bench-render.sh [runs]
set -euo pipefail
cd "$(dirname "$0")/.."
APP=${TERMVIM_BENCH_APP:-build/Termvim.app/Contents/MacOS/Termvim}
CTL=build/termvimctl
RUNS=${1:-3}
FRAMES=300
[ -x "$APP" ] && [ -x "$CTL" ] || { echo "build/Termvim.app or build/termvimctl missing: run scripts/build.sh" >&2; exit 1; }

WORK=$(mktemp -d /tmp/tvrender-XXXX)
PID=
cleanup() {
  [ -n "$PID" ] && kill "$PID" 2>/dev/null || true
  rm -rf "$WORK"
}
trap cleanup EXIT

cat >"$WORK/frames.py" <<'EOF'
import os, sys, time
cols, rows = os.get_terminal_size()
for f in range(int(sys.argv[1])):
    buf = ["\x1b[H"]
    for r in range(rows - 1):
        buf.append("".join(f"\x1b[3{(c + r + f) % 7 + 1}m{chr(97 + (c * 7 + f) % 26)}" for c in range(cols)) + "\x1b[0m\r\n")
    sys.stdout.write("".join(buf)); sys.stdout.flush()
    time.sleep(1 / 60)
open(sys.argv[2], "w").write("done")
EOF

cpu_seconds() { # ps "time" → seconds
  ps -o time= -p "$1" | awk -F: '{ s=0; for (i=1;i<=NF;i++) s=s*60+$i; print s }'
}

run() { # $1 = TERMVIM_METAL value; prints the app's CPU seconds
  local data="$WORK/data-$RANDOM" marker="$WORK/marker" sid a b
  mkdir "$data"
  rm -f "$marker"
  TERMVIM_METAL=$1 TERMVIM_DATA_DIR="$data" "$APP" >/dev/null 2>&1 &
  PID=$!
  for _ in $(seq 1 100); do
    sid=$("$CTL" --data-dir "$data" sessions 2>/dev/null | awk '{print $1}' | head -1)
    [ -n "$sid" ] && break
    sleep 0.1
  done
  sleep 2
  "$CTL" --data-dir "$data" send "$sid" "clear; python3 $WORK/frames.py $FRAMES $marker"$'\r' >/dev/null
  sleep 0.5
  a=$(cpu_seconds "$PID")
  while [ ! -f "$marker" ]; do sleep 0.1; done
  sleep 0.5
  b=$(cpu_seconds "$PID")
  kill "$PID"; wait "$PID" 2>/dev/null || true; PID=
  awk -v a="$a" -v b="$b" 'BEGIN { printf "%.2f", b - a }'
}

echo "App CPU seconds for $FRAMES full-screen frames (window at its default size):"
for i in $(seq 1 "$RUNS"); do
  echo "  run $i: Metal $(run 1) s, CoreText $(run 0) s"
done
