package tunnel

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"termvim/core/internal/protocol"
)

// Cloudflare runs the user-installed cloudflared binary against a dedicated
// loopback listener that serves only the remote web handler.
//
// Modes:
//   - quick: `cloudflared tunnel --url` (TryCloudflare). No account needed;
//     random *.trycloudflare.com hostname; intended for testing, no SLA.
//   - token: a remotely-managed named tunnel. The user creates it in the
//     Cloudflare dashboard, routes a public hostname to
//     http://127.0.0.1:<port>, and pastes the tunnel token.
type Cloudflare struct {
	box statusBox

	mu       sync.Mutex
	cmd      *exec.Cmd
	ln       net.Listener
	srv      *http.Server
	stopping bool
	cancel   context.CancelFunc
}

func NewCloudflare() *Cloudflare {
	c := &Cloudflare{}
	c.box.st = protocol.TunnelStatus{Provider: "cloudflare", State: StateStopped}
	return c
}

func (c *Cloudflare) Name() string { return "cloudflare" }

var cloudflaredPaths = []string{"/opt/homebrew/bin/cloudflared", "/usr/local/bin/cloudflared"}

// FindCloudflared locates the binary.
func FindCloudflared(override string) (string, error) {
	if override != "" {
		if st, err := os.Stat(override); err == nil && !st.IsDir() {
			return override, nil
		}
		return "", fmt.Errorf("cloudflared not found at %s", override)
	}
	if p, err := exec.LookPath("cloudflared"); err == nil {
		return p, nil
	}
	for _, p := range cloudflaredPaths {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", errors.New("cloudflared is not installed (brew install cloudflared)")
}

func (c *Cloudflare) Detect(ctx context.Context) Availability {
	a := Availability{Provider: "cloudflare"}
	bin, err := FindCloudflared("")
	if err != nil {
		a.Detail = err.Error()
		return a
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, bin, "--version").Output()
	if err != nil {
		a.Detail = "cloudflared found but did not run: " + err.Error()
		return a
	}
	a.Available = true
	a.Version = strings.TrimSpace(string(out))
	a.Detail = bin
	return a
}

func (c *Cloudflare) Validate(cfg Config) error {
	switch cfg.Mode {
	case "", "quick":
		return nil
	case "token":
		if strings.TrimSpace(cfg.Token) == "" {
			return protocol.Errf(protocol.CodeBadRequest, "a Cloudflare tunnel token is required")
		}
		if cfg.Hostname == "" || strings.ContainsAny(cfg.Hostname, "/ :") {
			return protocol.Errf(protocol.CodeBadRequest, "the public hostname routed to this tunnel is required")
		}
		if cfg.Port <= 0 || cfg.Port > 65535 {
			return protocol.Errf(protocol.CodeBadRequest, "origin port must be set (the port in the dashboard's service URL)")
		}
		return nil
	default:
		return protocol.Errf(protocol.CodeBadRequest, "unknown cloudflare mode %q", cfg.Mode)
	}
}

var quickURL = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com`)

func (c *Cloudflare) Start(ctx context.Context, cfg Config, h http.Handler, onStatus func(protocol.TunnelStatus)) error {
	if err := c.Validate(cfg); err != nil {
		return err
	}
	bin, err := FindCloudflared(cfg.Binary)
	if err != nil {
		return protocol.Errf(protocol.CodeUnavailable, "%v", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cmd != nil {
		return protocol.Errf(protocol.CodeConflict, "tunnel already running")
	}
	c.box.mu.Lock()
	c.box.onStatus = onStatus
	c.box.mu.Unlock()
	c.box.set(StateStarting, "", "")

	port := 0
	if cfg.Mode == "token" {
		port = cfg.Port
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		c.box.set(StateError, "", err.Error())
		return protocol.Errf(protocol.CodeUnavailable, "cannot listen on origin port: %v", err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 15 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	c.ln, c.srv, c.stopping = ln, srv, false
	rctx, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	origin := "http://" + ln.Addr().String()
	go c.supervise(rctx, bin, cfg, origin)
	return nil
}

// supervise runs cloudflared, restarting it with backoff if it exits
// unexpectedly.
func (c *Cloudflare) supervise(ctx context.Context, bin string, cfg Config, origin string) {
	backoff := time.Second
	for attempt := 0; ; attempt++ {
		started := time.Now()
		err := c.runOnce(ctx, bin, cfg, origin)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			attempt, backoff = 0, time.Second
		}
		if attempt >= 5 {
			c.box.set(StateError, "", "cloudflared keeps exiting: "+errMsg(err))
			return
		}
		c.box.set(StateReconnecting, "", "cloudflared exited: "+errMsg(err))
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func errMsg(err error) string {
	if err == nil {
		return "exited"
	}
	return err.Error()
}

func (c *Cloudflare) runOnce(ctx context.Context, bin string, cfg Config, origin string) error {
	var args []string
	env := os.Environ()
	if cfg.Mode == "token" {
		args = []string{"tunnel", "--no-autoupdate", "run"}
		env = append(env, "TUNNEL_TOKEN="+cfg.Token) // not visible in ps
	} else {
		args = []string{"tunnel", "--no-autoupdate", "--url", origin}
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		return err
	}
	c.mu.Lock()
	c.cmd = cmd
	c.mu.Unlock()
	sc := bufio.NewScanner(stderr)
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	var lastErr string
	for sc.Scan() {
		line := sc.Text()
		if cfg.Mode != "token" {
			if u := quickURL.FindString(line); u != "" {
				c.box.set(StateOnline, u, "")
			}
		} else if strings.Contains(line, "Registered tunnel connection") {
			c.box.set(StateOnline, "https://"+cfg.Hostname, "")
		}
		if strings.Contains(line, " ERR ") {
			lastErr = redactLine(line, cfg)
		}
	}
	err = cmd.Wait()
	if lastErr != "" {
		return errors.New(lastErr)
	}
	return err
}

func redactLine(line string, cfg Config) string {
	if cfg.Token != "" {
		line = strings.ReplaceAll(line, cfg.Token, "[redacted]")
	}
	return firstLine(line)
}

func (c *Cloudflare) Stop() error {
	c.mu.Lock()
	cancel, srv, ln := c.cancel, c.srv, c.ln
	c.cancel, c.srv, c.ln, c.cmd = nil, nil, nil, nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if srv != nil {
		ctx, cc := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(ctx)
		cc()
		_ = srv.Close()
	}
	if ln != nil {
		_ = ln.Close()
	}
	c.box.set(StateStopped, "", "")
	return nil
}

func (c *Cloudflare) Status() protocol.TunnelStatus { return c.box.get() }
