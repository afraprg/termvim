// Command termvimd is the Termvim terminal core: the single owner of PTY
// sessions, launched and supervised by Termvim.app.
//
// On startup it prints one JSON line to stdout:
//
//	{"ready":true,"socket":"/path/core.sock","tokenFile":"/path/core.token","pid":123,"version":"…"}
//
// and exits when stdin is closed (the app quit) or on SIGTERM/SIGINT.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"termvim/core/internal/agent"
	"termvim/core/internal/agent/llm"
	"termvim/core/internal/protocol"
	"termvim/core/internal/ptyproc"
	"termvim/core/internal/server"
	"termvim/core/internal/session"
	"termvim/core/internal/shellint"
	"termvim/core/internal/store"
)

var version = "0.1.10-dev"

func main() {
	home, _ := os.UserHomeDir()
	dataDir := flag.String("data-dir", filepath.Join(home, "Library", "Application Support", "Termvim"), "data directory")
	webRoot := flag.String("web-root", "", "directory containing the built web app")
	socket := flag.String("socket", "", "admin socket path (default: <data-dir>/core.sock)")
	logLevel := flag.String("log-level", "info", "debug|info|warn|error")
	watchStdin := flag.Bool("watch-stdin", true, "exit when stdin closes")
	showVersion := flag.Bool("version", false, "print version")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	if err := run(*dataDir, *webRoot, *socket, *logLevel, *watchStdin); err != nil {
		fmt.Fprintln(os.Stderr, "termvimd:", err)
		os.Exit(1)
	}
}

func run(dataDir, webRoot, socket, logLevel string, watchStdin bool) error {
	if os.Geteuid() == 0 {
		return fmt.Errorf("refusing to run as root")
	}
	var lvl slog.Level
	_ = lvl.UnmarshalText([]byte(logLevel))
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dataDir, 0o700)

	// Single instance per data directory.
	lock, err := os.OpenFile(filepath.Join(dataDir, "core.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("another termvimd is running for %s", dataDir)
	}
	defer lock.Close()

	st, err := store.Open(filepath.Join(dataDir, "termvim.db"))
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()
	if err := st.Seed(detectShells()); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	// Remote access starts disabled, and temporary device access does not
	// outlive the core process that granted it.
	if err := st.DeleteAuthSessionsExceptTrusted(); err != nil {
		return fmt.Errorf("expire temporary devices: %w", err)
	}
	_ = st.PurgeExpired(time.Now().Unix())

	cfg := session.DefaultConfig(version)
	// Shell integration (OSC 133 marks) lets the AI assistant see where each
	// command starts and ends. The scripts are rewritten on every start.
	siDir := filepath.Join(dataDir, "shell-integration")
	if err := shellint.Install(siDir); err != nil {
		log.Warn("shell integration unavailable", "err", err)
	} else {
		cfg.ShellIntegrationDir = siDir
	}
	sm, err := session.NewManager(cfg, st, log)
	if err != nil {
		return err
	}

	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return err
	}
	token := hex.EncodeToString(tokenBytes)
	tokenFile := filepath.Join(dataDir, "core.token")
	if err := writePrivate(tokenFile, token); err != nil {
		return err
	}
	defer os.Remove(tokenFile)

	if socket == "" {
		socket = filepath.Join(dataDir, "core.sock")
		if len(socket) > 100 { // sun_path limit is 104 bytes on macOS
			dir := filepath.Join(os.TempDir(), fmt.Sprintf("termvim-%d", os.Getuid()))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
			socket = filepath.Join(dir, "core.sock")
		}
	}
	_ = os.Remove(socket)
	oldMask := syscall.Umask(0o077)
	ln, err := net.Listen("unix", socket)
	syscall.Umask(oldMask)
	if err != nil {
		return fmt.Errorf("listen %s: %w", socket, err)
	}
	_ = os.Chmod(socket, 0o600)
	defer os.Remove(socket)

	if webRoot != "" {
		if _, err := os.Stat(filepath.Join(webRoot, "index.html")); err != nil {
			log.Warn("web root has no index.html; remote web UI unavailable", "webRoot", webRoot)
		}
	}
	srv := server.New(server.Options{Version: version, Log: log, Store: st, Sessions: sm, WebRoot: webRoot, IPCToken: token})
	setupAI(srv, st, log)
	go func() {
		if err := srv.ServeIPC(ln); err != nil {
			log.Error("ipc server stopped", "err", err)
		}
	}()

	ready, _ := json.Marshal(map[string]any{
		"ready": true, "socket": socket, "tokenFile": tokenFile, "pid": os.Getpid(),
		"version": version, "protocol": protocol.Version,
	})
	fmt.Println(string(ready))
	log.Info("termvimd ready", "pid", os.Getpid(), "version", version)

	stop := make(chan string, 2)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE)
	go func() { s := <-sigs; stop <- s.String() }()
	if watchStdin {
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			stop <- "stdin closed"
		}()
	}
	reason := <-stop
	log.Info("shutting down", "reason", reason)
	ln.Close()
	srv.Shutdown()
	done := make(chan struct{})
	go func() { sm.Shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		log.Warn("sessions did not exit in time")
	}
	return nil
}

// setupAI enables ChatGPT sign-in (with this host's persisted, non-identifying
// id), the scripted mock provider for automated tests, and retention purges.
// API keys and ChatGPT tokens arrive from the app over IPC, in memory only.
func setupAI(srv *server.Server, st *store.Store, log *slog.Logger) {
	a := srv.Agent()
	var hostID string
	_ = st.Setting("ai.chatgpt.hostId", &hostID)
	ca := a.EnableChatGPT(agent.ChatGPTConfig{AppName: "Termvim"}, hostID)
	if ca.HostID() != hostID {
		b, _ := json.Marshal(ca.HostID())
		_ = st.PutSetting("ai.chatgpt.hostId", b)
	}
	if path := os.Getenv("TERMVIM_AI_MOCK_SCRIPT"); path != "" {
		m, err := llm.LoadMock(path)
		if err != nil {
			log.Error("mock AI script unreadable", "err", err)
		} else {
			a.SetProvider("mock", m)
			log.Warn("AI mock provider enabled (TERMVIM_AI_MOCK_SCRIPT); for tests only")
		}
	}
	go func() {
		for {
			a.Purge()
			time.Sleep(6 * time.Hour)
		}
	}()
}

func writePrivate(path, content string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// detectShells builds default profiles for installed shells.
func detectShells() []protocol.ProfileInfo {
	def := ptyproc.DefaultShell()
	out := []protocol.ProfileInfo{{ID: "default", Name: "Default (" + filepath.Base(def) + ")", Command: def, Login: true}}
	seen := map[string]bool{def: true}
	for _, c := range []struct{ name, path string }{
		{"zsh", "/bin/zsh"}, {"bash", "/bin/bash"},
		{"fish", "/opt/homebrew/bin/fish"}, {"fish", "/usr/local/bin/fish"},
	} {
		if seen[c.path] {
			continue
		}
		if _, err := os.Stat(c.path); err == nil {
			seen[c.path] = true
			out = append(out, protocol.ProfileInfo{ID: strings.ToLower(c.name), Name: c.name, Command: c.path, Login: true})
		}
	}
	return out
}
