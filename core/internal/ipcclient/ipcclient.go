// Package ipcclient is a Go client for the core's admin Unix socket, used by
// termvimctl, benchmarks and end-to-end test harnesses.
package ipcclient

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"termvim/core/internal/protocol"
)

// Event is an unsolicited server message.
type Event struct {
	Name string
	Data json.RawMessage
}

// Client is a connected, authenticated admin client.
type Client struct {
	nc      net.Conn
	wmu     sync.Mutex
	mu      sync.Mutex
	nextID  uint64
	waiters map[uint64]chan resp
	Events  chan Event
	Frames  chan protocol.Frame
	Done    chan struct{}
}

type resp struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data"`
	Error *protocol.Error `json:"error"`
}

// DialDataDir connects using the socket and token file in dataDir.
func DialDataDir(dataDir string) (*Client, error) {
	tok, err := os.ReadFile(filepath.Join(dataDir, "core.token"))
	if err != nil {
		return nil, err
	}
	return Dial(filepath.Join(dataDir, "core.sock"), strings.TrimSpace(string(tok)))
}

// Dial connects and sends hello.
func Dial(socket, token string) (*Client, error) {
	nc, err := net.Dial("unix", socket)
	if err != nil {
		return nil, err
	}
	c := &Client{nc: nc, waiters: map[uint64]chan resp{}, Events: make(chan Event, 1024),
		Frames: make(chan protocol.Frame, 1<<14), Done: make(chan struct{})}
	go c.readLoop()
	if _, err := c.Call("hello", map[string]any{"token": token, "client": "ctl"}); err != nil {
		nc.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) Close() error { return c.nc.Close() }

func (c *Client) write(kind byte, b []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	var hdr [5]byte
	binary.BigEndian.PutUint32(hdr[:4], uint32(len(b)+1))
	hdr[4] = kind
	if _, err := c.nc.Write(hdr[:]); err != nil {
		return err
	}
	_, err := c.nc.Write(b)
	return err
}

func (c *Client) readLoop() {
	defer close(c.Done)
	r := bufio.NewReaderSize(c.nc, 256<<10)
	var hdr [5]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return
		}
		p := make([]byte, binary.BigEndian.Uint32(hdr[:4])-1)
		if _, err := io.ReadFull(r, p); err != nil {
			return
		}
		if hdr[4] == 0x02 {
			if f, err := protocol.DecodeFrame(p); err == nil {
				c.Frames <- f
			}
			continue
		}
		var m struct {
			T  string `json:"t"`
			ID uint64 `json:"id"`
			Ev string `json:"ev"`
			resp
		}
		if json.Unmarshal(p, &m) != nil {
			continue
		}
		if m.T == "res" {
			c.mu.Lock()
			w := c.waiters[m.ID]
			delete(c.waiters, m.ID)
			c.mu.Unlock()
			if w != nil {
				w <- m.resp
			}
		} else {
			select {
			case c.Events <- Event{Name: m.Ev, Data: m.Data}:
			default:
			}
		}
	}
}

// Call sends a request and waits for its response.
func (c *Client) Call(t string, data any) (json.RawMessage, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan resp, 1)
	c.waiters[id] = ch
	c.mu.Unlock()
	b, _ := json.Marshal(protocol.Request{T: t, ID: id, Data: raw})
	if err := c.write(0x01, b); err != nil {
		return nil, err
	}
	select {
	case r := <-ch:
		if !r.OK {
			if r.Error != nil {
				return nil, r.Error
			}
			return nil, errors.New("request failed")
		}
		return r.Data, nil
	case <-c.Done:
		return nil, errors.New("connection closed")
	case <-time.After(60 * time.Second):
		return nil, errors.New("timeout")
	}
}

// CallInto calls and decodes the response into out.
func (c *Client) CallInto(t string, data, out any) error {
	raw, err := c.Call(t, data)
	if err != nil {
		return err
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// Input sends input bytes to an attached channel.
func (c *Client) Input(ch uint32, b []byte) error {
	return c.write(0x02, protocol.EncodeInput(ch, b))
}

// WaitEvent waits for a named event.
func (c *Client) WaitEvent(name string, timeout time.Duration) (Event, error) {
	deadline := time.After(timeout)
	for {
		select {
		case ev := <-c.Events:
			if ev.Name == name {
				return ev, nil
			}
		case <-deadline:
			return Event{}, errors.New("timeout waiting for " + name)
		case <-c.Done:
			return Event{}, errors.New("connection closed")
		}
	}
}
