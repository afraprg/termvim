// Command termvimctl administers a running termvimd over its admin socket.
// It has the same privileges as the desktop app (same user, token file).
//
//	termvimctl [--data-dir DIR] status
//	termvimctl sessions
//	termvimctl new [--name N] [--group ID] [--cwd DIR] [--saved]
//	termvimctl remote enable [--port P] [--provider none|ngrok|cloudflare]
//	termvimctl remote disable
//	termvimctl pair [--approve read|interactive] [--ai none|view|prompt|approve] [--trusted] [--json]
//	termvimctl devices
//	termvimctl ai status|test PROVIDER|models PROVIDER   (never prints credentials)
//	termvimctl ai send SESSION TEXT   (runs a task, waits, prints the conversation)
//	termvimctl revoke DEVICE_ID
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"termvim/core/internal/ipcclient"
	"termvim/core/internal/protocol"
)

func main() {
	home, _ := os.UserHomeDir()
	dataDir := flag.String("data-dir", filepath.Join(home, "Library", "Application Support", "Termvim"), "core data directory")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: termvimctl [--data-dir DIR] status|sessions|new|send|remote|pair|devices|revoke ...")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	c, err := ipcclient.DialDataDir(*dataDir)
	if err != nil {
		fail(fmt.Errorf("connect: %w (is Termvim running?)", err))
	}
	defer c.Close()
	args := flag.Args()
	switch args[0] {
	case "status":
		var st protocol.RemoteStatus
		check(c.CallInto("remote.status", nil, &st))
		printJSON(st)
	case "sessions":
		var tree struct {
			Sessions []protocol.SessionInfo `json:"sessions"`
		}
		check(c.CallInto("tree.get", nil, &tree))
		for _, s := range tree.Sessions {
			name := s.Name
			if name == "" {
				name = s.Title
			}
			fmt.Printf("%s  %-8s  pid=%-6d clients=%d  %s\n", s.ID, s.Status, s.Pid, s.Clients, name)
		}
	case "new":
		fs := flag.NewFlagSet("new", flag.ExitOnError)
		name := fs.String("name", "", "session name")
		group := fs.String("group", "", "group id")
		saved := fs.Bool("saved", false, "persist the session definition")
		cwd := fs.String("cwd", "", "start directory")
		fs.Parse(args[1:])
		var s protocol.SessionInfo
		check(c.CallInto("session.create", map[string]any{"name": *name, "groupId": *group, "ephemeral": !*saved, "start": true, "cwd": *cwd}, &s))
		fmt.Println(s.ID)
	case "remote":
		if len(args) < 2 {
			fail(fmt.Errorf("remote enable|disable"))
		}
		switch args[1] {
		case "enable":
			fs := flag.NewFlagSet("enable", flag.ExitOnError)
			port := fs.Int("port", 0, "local port (default 7681)")
			provider := fs.String("provider", "none", "none|ngrok|cloudflare")
			fs.Parse(args[2:])
			cfg := map[string]any{"provider": *provider}
			// Credentials come from the environment so they never appear in argv.
			if v := os.Getenv("NGROK_AUTHTOKEN"); v != "" && *provider == "ngrok" {
				cfg["authtoken"] = v
			}
			var st protocol.RemoteStatus
			check(c.CallInto("remote.enable", map[string]any{"port": *port, "tunnel": cfg}, &st))
			printJSON(st)
		case "disable":
			check(c.CallInto("remote.disable", nil, nil))
		}
	case "pair":
		fs := flag.NewFlagSet("pair", flag.ExitOnError)
		approve := fs.String("approve", "", "auto-approve the next request with this mode (read|interactive)")
		trusted := fs.Bool("trusted", false, "mark the device trusted")
		create := fs.Bool("create", true, "allow the device to create sessions")
		ai := fs.String("ai", "none", "AI assistant access (none|view|prompt|approve)")
		asJSON := fs.Bool("json", false, "print URLs as JSON")
		ttl := fs.Int("ttl", 120, "token lifetime in seconds")
		fs.Parse(args[1:])
		var out struct {
			URL       string `json:"url"`
			LocalURL  string `json:"localUrl"`
			ExpiresAt int64  `json:"expiresAt"`
		}
		check(c.CallInto("pairing.create", map[string]any{"ttlSec": *ttl}, &out))
		if *asJSON {
			printJSON(out)
		} else {
			if out.URL != "" {
				fmt.Println("Public pairing link:", out.URL)
			}
			fmt.Println("Local pairing link: ", out.LocalURL)
			fmt.Println("Expires:", time.Unix(out.ExpiresAt, 0).Format(time.Kitchen))
		}
		if *approve == "" {
			return
		}
		ev, err := c.WaitEvent("pairing.request", time.Duration(*ttl)*time.Second)
		check(err)
		var req protocol.PairingRequest
		check(json.Unmarshal(ev.Data, &req))
		fmt.Fprintf(os.Stderr, "request from %q, code %s — approving as %s\n", req.DeviceName, req.Code, *approve)
		check(c.CallInto("pairing.approve", map[string]any{"id": req.ID,
			"grant": protocol.Grant{Mode: *approve, Trusted: *trusted, CanCreate: *create, AI: *ai}}, nil))
	case "send":
		// send SESSION TEXT: types TEXT into a session (by id or name), as the
		// desktop would. Useful for scripting and end-to-end tests.
		if len(args) < 3 {
			fail(fmt.Errorf("send SESSION TEXT"))
		}
		var tree struct {
			Sessions []protocol.SessionInfo `json:"sessions"`
		}
		check(c.CallInto("tree.get", nil, &tree))
		id := ""
		for _, s := range tree.Sessions {
			if s.ID == args[1] || s.Name == args[1] {
				id = s.ID
				break
			}
		}
		if id == "" {
			fail(fmt.Errorf("no session %q", args[1]))
		}
		var res struct {
			Ch uint32 `json:"ch"`
		}
		check(c.CallInto("attach", map[string]any{"session": id, "mode": "interactive"}, &res))
		check(c.Input(res.Ch, []byte(args[2])))
		check(c.CallInto("detach", map[string]any{"ch": res.Ch}, nil))
	case "ai":
		if len(args) < 2 {
			fail(fmt.Errorf("ai status|test PROVIDER|models PROVIDER"))
		}
		var out any
		switch args[1] {
		case "status":
			check(c.CallInto("ai.status", nil, &out))
		case "send":
			if len(args) < 4 {
				fail(fmt.Errorf("ai send SESSION TEXT"))
			}
			aiSend(c, args[2], strings.Join(args[3:], " "))
			return
		case "test", "models":
			if len(args) < 3 {
				fail(fmt.Errorf("ai %s PROVIDER", args[1]))
			}
			op := map[string]string{"test": "ai.provider.test", "models": "ai.models"}[args[1]]
			check(c.CallInto(op, map[string]any{"provider": args[2]}, &out))
		default:
			fail(fmt.Errorf("ai status|test PROVIDER|models PROVIDER"))
		}
		printJSON(out)
	case "devices":
		var ds []protocol.DeviceInfo
		check(c.CallInto("devices.list", nil, &ds))
		printJSON(ds)
	case "revoke":
		if len(args) < 2 {
			fail(fmt.Errorf("revoke DEVICE_ID"))
		}
		check(c.CallInto("device.revoke", map[string]any{"id": args[1]}, nil))
	default:
		flag.Usage()
		os.Exit(2)
	}
}

// aiSend runs one assistant task and prints the conversation when it ends.
// Approvals are not given here: approve or deny in the app.
func aiSend(c *ipcclient.Client, sessionID, text string) {
	check(c.CallInto("ai.send", map[string]any{"session": sessionID, "text": text}, nil))
	deadline := time.After(10 * time.Minute)
	for done := false; !done; {
		select {
		case ev := <-c.Events:
			var d struct {
				Session string `json:"session"`
			}
			if json.Unmarshal(ev.Data, &d) != nil || d.Session != sessionID {
				continue
			}
			switch ev.Name {
			case "agent.approval.requested":
				fmt.Fprintln(os.Stderr, "waiting for an approval in Termvim…")
			case "agent.question.requested":
				fmt.Fprintln(os.Stderr, "the assistant asked a question; answer it in Termvim…")
			case "agent.idle":
				done = true
			}
		case <-deadline:
			fail(fmt.Errorf("timed out"))
		case <-c.Done:
			fail(fmt.Errorf("connection closed"))
		}
	}
	var snap struct {
		State string `json:"state"`
		Model string `json:"model"`
		Usage any    `json:"usage"`
		Items []struct {
			Kind    string `json:"kind"`
			Text    string `json:"text"`
			Command *struct {
				Command    string `json:"command"`
				Status     string `json:"status"`
				ApprovedBy string `json:"approvedBy"`
				ExitCode   *int   `json:"exitCode"`
				Output     string `json:"output"`
			} `json:"command"`
			Result *struct {
				Outcome, Summary, Downgraded string
			} `json:"result"`
		} `json:"items"`
	}
	check(c.CallInto("ai.get", map[string]any{"session": sessionID}, &snap))
	for _, it := range snap.Items {
		switch {
		case it.Command != nil:
			code := "-"
			if it.Command.ExitCode != nil {
				code = fmt.Sprint(*it.Command.ExitCode)
			}
			fmt.Printf("[command] %s  (%s, exit %s, approved by %s)\n", it.Command.Command, it.Command.Status, code, it.Command.ApprovedBy)
			if out := it.Command.Output; out != "" {
				if len(out) > 600 {
					out = out[:600] + "…"
				}
				fmt.Println("  " + strings.ReplaceAll(out, "\n", "\n  "))
			}
		case it.Result != nil:
			fmt.Printf("[result] %s: %s %s\n", it.Result.Outcome, it.Result.Summary, it.Result.Downgraded)
		case it.Text != "":
			fmt.Printf("[%s] %s\n", it.Kind, it.Text)
		}
	}
	fmt.Printf("state %s · model %s · usage %v\n", snap.State, snap.Model, snap.Usage)
}

func printJSON(v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(b))
}

func check(err error) {
	if err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "termvimctl:", err)
	os.Exit(1)
}
