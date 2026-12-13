#!/bin/bash
# Measures the packaged app: launch to first terminal frame, and idle CPU and
# memory of the app and its core with one open terminal. Uses a throwaway
# data directory; stops only the app instances it starts.
#
#   scripts/build.sh && scripts/bench-app.sh [runs]
set -euo pipefail
cd "$(dirname "$0")/.."
APP=build/Termvim.app/Contents/MacOS/Termvim
RUNS=${1:-5}
[ -x "$APP" ] || { echo "build/Termvim.app missing: run scripts/build.sh" >&2; exit 1; }

DATA=$(mktemp -d /tmp/tvapp-XXXX)
LOG=$(mktemp /tmp/tvapp-log-XXXX)
PID=
cleanup() {
  [ -n "$PID" ] && kill "$PID" 2>/dev/null || true
  rm -rf "$DATA" "$LOG"
}
trap cleanup EXIT

# Starts the app in this shell (so $PID is kept) and sets $MS to the time
# from process start to the first terminal frame.
launch() {
  : >"$LOG"
  TERMVIM_DATA_DIR="$DATA" "$APP" 2>"$LOG" >/dev/null &
  PID=$!
  MS=
  for _ in $(seq 1 300); do
    MS=$(sed -n 's/.*first terminal frame \([0-9]*\) ms.*/\1/p' "$LOG" | head -1)
    [ -n "$MS" ] && return
    sleep 0.05
  done
  echo "timeout waiting for the first frame" >&2
  exit 1
}

stop() {
  local core
  core=$(pgrep -P "$PID" termvimd || true)
  kill "$PID" 2>/dev/null || true
  wait "$PID" 2>/dev/null || true
  PID=
  # The core exits when the app's pipe closes; wait so the next run starts cold.
  for _ in $(seq 1 100); do
    [ -z "$core" ] || ! kill -0 "$core" 2>/dev/null && return
    sleep 0.05
  done
  echo "core did not exit" >&2
  exit 1
}

cpu_seconds() { # ps "time" → seconds
  ps -o time= -p "$1" | awk -F: '{ s=0; for (i=1;i<=NF;i++) s=s*60+$i; print s }'
}

echo "Launch to first terminal frame (first run creates the data dir and its database):"
times=()
for i in $(seq 1 "$RUNS"); do
  launch
  times+=("$MS")
  echo "  run $i: ${MS} ms"
  stop
done
printf '%s\n' "${times[@]:1}" | sort -n | awk '{a[NR]=$1} END {print "  median of later runs: " a[int((NR+1)/2)] " ms"}'

echo "Idle with one terminal open (after 5 s settle, measured over 20 s):"
launch
sleep 5
CORE=$(pgrep -P "$PID" termvimd)
a0=$(cpu_seconds "$PID"); c0=$(cpu_seconds "$CORE")
sleep 20
a1=$(cpu_seconds "$PID"); c1=$(cpu_seconds "$CORE")
awk -v a="$a0" -v b="$a1" 'BEGIN { printf "  app CPU:  %.2f %%\n", (b-a)/20*100 }'
awk -v a="$c0" -v b="$c1" 'BEGIN { printf "  core CPU: %.2f %%\n", (b-a)/20*100 }'
echo "  app RSS:  $(( $(ps -o rss= -p "$PID") / 1024 )) MiB"
echo "  core RSS: $(( $(ps -o rss= -p "$CORE") / 1024 )) MiB"
# RSS counts shared framework pages; phys_footprint is what Activity Monitor shows.
echo "  app memory (footprint): $(footprint -p "$PID" 2>/dev/null | awk '/phys_footprint:/ {print $2, $3; exit}')"
stop
