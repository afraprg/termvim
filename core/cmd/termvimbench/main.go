// Command termvimbench measures the terminal core: cold start, PTY output
// throughput to an attached client, keystroke round trip, reattach latency
// and the idle cost of many sessions. It starts its own termvimd in a
// temporary directory and never touches the user's data.
//
//	go build -o build/termvimbench ./core/cmd/termvimbench
//	build/termvimbench --core build/termvimd [--json]
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"termvim/core/internal/ipcclient"
	"termvim/core/internal/protocol"
)

type result struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
	Note  string  `json:"note,omitempty"`
}

var results []result

func record(name string, v float64, unit, note string) {
	results = append(results, result{name, v, unit, note})
	fmt.Fprintf(os.Stderr, "%-44s %10.2f %-6s %s\n", name, v, unit, note)
}

func main() {
	corePath := flag.String("core", "build/termvimd", "termvimd binary")
	asJSON := flag.Bool("json", false, "print results as JSON on stdout")
	mb := flag.Int("mb", 256, "throughput payload in MiB")
	only := flag.String("only", "", "run one benchmark: cold|throughput|keystroke|reattach|idle")
	flag.Parse()
	run := func(name string) bool { return *only == "" || *only == name }

	fmt.Fprintf(os.Stderr, "termvimbench: %s/%s, %d CPUs, %s\n", runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), runtime.Version())

	if run("cold") {
		coldStart(*corePath)
	}
	b := start(*corePath)
	fmt.Fprintf(os.Stderr, "core pid %d\n", b.cmd.Process.Pid)
	if run("throughput") {
		throughput(b, *mb)
	}
	if run("keystroke") {
		keystroke(b)
	}
	if run("reattach") {
		reattach(b)
	}
	if run("idle") {
		idle(b, 10)
		idle(b, 50)
	}
	b.stop()

	if *asJSON {
		out, _ := json.MarshalIndent(map[string]any{
			"goos": runtime.GOOS, "goarch": runtime.GOARCH, "cpus": runtime.NumCPU(),
			"date": time.Now().UTC().Format(time.RFC3339), "results": results,
		}, "", "  ")
		fmt.Println(string(out))
	}
}

// ---- core lifecycle ----

type bench struct {
	dir string
	cmd *exec.Cmd
	in  io.WriteCloser
	c   *ipcclient.Client
	sh  string // profile: plain /bin/sh
	cat string // profile: raw-mode cat (echo every byte)
}

func shortTemp() string {
	d, err := os.MkdirTemp("/tmp", "tvb-") // Unix socket paths are limited to 104 bytes
	check(err)
	return d
}

func launch(core, dir string) (*exec.Cmd, io.WriteCloser, time.Duration) {
	cmd := exec.Command(core, "--data-dir", dir, "--watch-stdin")
	in, err := cmd.StdinPipe()
	check(err)
	out, err := cmd.StdoutPipe()
	check(err)
	t0 := time.Now()
	check(cmd.Start())
	if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
		check(fmt.Errorf("core did not report ready: %w", err))
	}
	return cmd, in, time.Since(t0)
}

func coldStart(core string) {
	var ds []float64
	for i := 0; i < 7; i++ {
		dir := shortTemp()
		cmd, in, d := launch(core, dir)
		// Ready means: database open, socket listening, token written.
		c, err := ipcclient.DialDataDir(dir)
		check(err)
		_, err = c.Call("tree.get", nil)
		check(err)
		ds = append(ds, ms(d))
		c.Close()
		in.Close()
		cmd.Wait()
		os.RemoveAll(dir)
	}
	record("core cold start to ready (median of 7)", median(ds), "ms", "fresh data dir: creates DB, socket, token")
}

func start(core string) *bench {
	b := &bench{dir: shortTemp()}
	b.cmd, b.in, _ = launch(core, b.dir)
	c, err := ipcclient.DialDataDir(b.dir)
	check(err)
	b.c = c
	b.sh = b.profile("bench sh", "/bin/sh")
	b.cat = b.profile("bench cat", "/bin/sh", "-c", "stty raw -echo; exec cat")
	return b
}

func (b *bench) stop() {
	b.c.Close()
	b.in.Close()
	b.cmd.Wait()
	os.RemoveAll(b.dir)
}

func (b *bench) profile(name, cmd string, args ...string) string {
	var p protocol.ProfileInfo
	check(b.c.CallInto("profile.put", map[string]any{"name": name, "command": cmd, "args": args}, &p))
	return p.ID
}

func (b *bench) create(profile string, start bool, extra map[string]any) string {
	req := map[string]any{"profileId": profile, "ephemeral": true, "start": start, "cols": 120, "rows": 40}
	for k, v := range extra {
		req[k] = v
	}
	var s protocol.SessionInfo
	check(b.c.CallInto("session.create", req, &s))
	return s.ID
}

func (b *bench) attach(id string, extra map[string]any) uint32 {
	req := map[string]any{"session": id, "mode": "interactive", "cols": 120, "rows": 40, "takeControl": true}
	for k, v := range extra {
		req[k] = v
	}
	var r struct {
		Ch uint32 `json:"ch"`
	}
	check(b.c.CallInto("attach", req, &r))
	return r.Ch
}

func (b *bench) drainFrames() {
	for {
		select {
		case <-b.c.Frames:
		case <-time.After(50 * time.Millisecond):
			return
		}
	}
}

func (b *bench) terminate(id string) {
	b.c.Call("session.terminate", map[string]any{"id": id})
}

// ---- benchmarks ----

// throughput: a program writes mb MiB of text lines; we time how long the
// attached client takes to receive all of it (PTY read, emulator update,
// framing, socket). The core also feeds every byte to its headless emulator.
func throughput(b *bench, mb int) {
	line := strings.Repeat("The quick brown fox jumps over the lazy dog 0123456789 ", 2) + "\n" // 111 bytes
	n := mb << 20
	script := fmt.Sprintf("yes '%s' | head -c %d", strings.TrimSuffix(line, "\n"), n)
	prof := b.profile("bench throughput", "/bin/sh", "-c", script)
	id := b.create(prof, false, nil)
	ch := b.attach(id, map[string]any{"start": true})
	var got, resyncs int
	t0 := time.Now()
	var last time.Time
	exited := false
	deadline := time.After(120 * time.Second)
	for {
		select {
		case f := <-b.c.Frames:
			if f.Ch != ch {
				continue
			}
			if f.Op == protocol.OpOutput {
				got += len(f.Data)
				last = time.Now()
			} else if f.Op == protocol.OpSnapshot {
				// The first frame is the attach snapshot; later ones mean the
				// client fell behind and was resynced. Count from its offset.
				if f.Offset > 0 {
					resyncs++
				}
				got = int(f.Offset)
			}
		case ev := <-b.c.Events:
			if ev.Name == "session.exited" {
				exited = true
			}
		case <-deadline:
			check(fmt.Errorf("throughput: timed out after %d bytes", got))
		}
		// onlcr turns each \n into \r\n, so a complete run delivers more than n bytes.
		if exited && got >= n {
			break
		}
	}
	d := last.Sub(t0).Seconds()
	record(fmt.Sprintf("output throughput (%d MiB of text lines)", mb), float64(got)/d/(1<<20), "MiB/s",
		fmt.Sprintf("%d bytes in %.2fs, PTY to attached client incl. core emulator, %d resyncs", got, d, resyncs))
	b.c.Call("session.delete", map[string]any{"id": id})
}

// keystroke: one byte in, the program echoes it, the frame comes back.
func keystroke(b *bench) {
	id := b.create(b.cat, true, nil)
	ch := b.attach(id, nil)
	b.drainFrames()
	time.Sleep(300 * time.Millisecond) // let stty run
	b.drainFrames()
	var ds []float64
	for i := 0; i < 500; i++ {
		c := byte('a' + i%26)
		t0 := time.Now()
		check(b.c.Input(ch, []byte{c}))
		for {
			f := <-b.c.Frames
			if f.Ch == ch && f.Op == protocol.OpOutput && bytes.IndexByte(f.Data, c) >= 0 {
				break
			}
		}
		ds = append(ds, us(time.Since(t0)))
		time.Sleep(2 * time.Millisecond)
	}
	sort.Float64s(ds)
	note := "input frame → PTY → program echo → output frame, over the local socket (n=500)"
	record("keystroke round trip p50", pct(ds, 50), "µs", note)
	record("keystroke round trip p99", pct(ds, 99), "µs", "")
	b.terminate(id)
}

// reattach: a client reconnects and resumes from its last offset, or gets a
// snapshot of a full screen.
func reattach(b *bench) {
	// Fill the screen and scrollback with something realistic.
	prof := b.profile("bench screen", "/bin/sh", "-c", "i=0; while [ $i -lt 400 ]; do printf '\\033[3%dmline %d\\033[0m %s\\n' $((i%8)) $i 'some text to fill the row'; i=$((i+1)); done; sleep 600")
	id := b.create(prof, true, nil)
	time.Sleep(500 * time.Millisecond)
	var snap, resume []float64
	for i := 0; i < 50; i++ {
		t0 := time.Now()
		ch := b.attach(id, map[string]any{"takeControl": false})
		var off uint64
		for {
			f := <-b.c.Frames
			if f.Ch == ch {
				off = f.Offset + uint64(len(f.Data))
				if f.Op == protocol.OpSnapshot {
					off = f.Offset
				}
				break
			}
		}
		snap = append(snap, us(time.Since(t0)))
		b.c.Call("detach", map[string]any{"ch": ch})

		t0 = time.Now()
		ch = b.attach(id, map[string]any{"takeControl": false, "resume": off})
		resume = append(resume, us(time.Since(t0)))
		b.c.Call("detach", map[string]any{"ch": ch})
		b.drainFrames()
	}
	record("attach with full-screen snapshot p50", median(snap), "µs", "120x40 screen + 400 lines scrollback, until first frame (n=50)")
	record("reattach with resume offset p50", median(resume), "µs", "nothing missed: attach reply only, no snapshot (n=50)")
	b.terminate(id)
}

// idle: n idle shells. Core RSS and CPU over 10 s; the shells themselves are
// the user's programs and are not counted.
func idle(b *bench, n int) {
	var ids []string
	for i := 0; i < n; i++ {
		id := b.create(b.sh, true, nil)
		b.attach(id, map[string]any{"takeControl": false})
		ids = append(ids, id)
	}
	time.Sleep(2 * time.Second)
	b.drainFrames()
	pid := b.cmd.Process.Pid
	cpu0 := cpuSeconds(pid)
	t0 := time.Now()
	time.Sleep(10 * time.Second)
	cpu := (cpuSeconds(pid) - cpu0) / time.Since(t0).Seconds() * 100
	rss := rssMiB(pid)
	record(fmt.Sprintf("core idle CPU, %d attached sessions", n), cpu, "%", "average over 10 s")
	record(fmt.Sprintf("core RSS, %d attached sessions", n), rss, "MiB", "")
	for _, id := range ids {
		b.terminate(id)
	}
	time.Sleep(500 * time.Millisecond)
	b.drainFrames()
}

// ---- helpers ----

func ps(pid int, field string) string {
	out, err := exec.Command("ps", "-o", field+"=", "-p", strconv.Itoa(pid)).Output()
	check(err)
	return strings.TrimSpace(string(out))
}

func rssMiB(pid int) float64 {
	kb, _ := strconv.ParseFloat(ps(pid, "rss"), 64)
	return kb / 1024
}

// cpuSeconds parses ps "time" ([[dd-]hh:]mm:ss.cc).
func cpuSeconds(pid int) float64 {
	s := ps(pid, "time")
	var total float64
	for _, part := range strings.Split(s, ":") {
		v, _ := strconv.ParseFloat(part, 64)
		total = total*60 + v
	}
	return total
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
func us(d time.Duration) float64 { return float64(d.Nanoseconds()) / 1000 }

func median(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return pct(s, 50)
}

func pct(sorted []float64, p int) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := (len(sorted) - 1) * p / 100
	return sorted[i]
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "termvimbench:", err)
		os.Exit(1)
	}
}
