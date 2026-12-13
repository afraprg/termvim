package server

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"termvim/core/internal/protocol"
)

// IPC framing: [u32 BE length][u8 kind][payload], length = 1 + len(payload).
const (
	ipcKindJSON   byte = 0x01
	ipcKindBinary byte = 0x02
)

type ipcTransport struct {
	c  net.Conn
	mu sync.Mutex
	w  *bufio.Writer
}

func (t *ipcTransport) write(ctx context.Context, kind byte, b []byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if dl, ok := ctx.Deadline(); ok {
		_ = t.c.SetWriteDeadline(dl)
	}
	var hdr [5]byte
	binary.BigEndian.PutUint32(hdr[:4], uint32(len(b)+1))
	hdr[4] = kind
	if _, err := t.w.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := t.w.Write(b); err != nil {
		return err
	}
	return t.w.Flush()
}

func (t *ipcTransport) WriteText(ctx context.Context, b []byte) error {
	return t.write(ctx, ipcKindJSON, b)
}
func (t *ipcTransport) WriteBinary(ctx context.Context, b []byte) error {
	return t.write(ctx, ipcKindBinary, b)
}
func (t *ipcTransport) Close(string) { _ = t.c.Close() }

// peerUID returns the uid of the process on the other end of a Unix socket.
func peerUID(c net.Conn) (int, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return -1, errors.New("not a unix socket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return -1, err
	}
	var cred *unix.Xucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return -1, err
	}
	if cerr != nil {
		return -1, cerr
	}
	return int(cred.Uid), nil
}

// ServeIPC accepts desktop connections on the admin Unix socket.
func (s *Server) ServeIPC(ln net.Listener) error {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go s.handleIPC(c)
	}
}

func (s *Server) handleIPC(nc net.Conn) {
	if uid, err := peerUID(nc); err != nil || uid != os.Getuid() {
		s.log.Warn("ipc: rejected peer", "uid", uid)
		nc.Close()
		return
	}
	tr := &ipcTransport{c: nc, w: bufio.NewWriterSize(nc, 64<<10)}
	c := newConn(s, tr, true, "ipc", nil)
	s.addConn(c)
	go c.writeLoop()
	// The first message must be a valid hello within 5 seconds.
	helloTimer := time.AfterFunc(5*time.Second, func() {
		c.mu.Lock()
		ok := c.hello
		c.mu.Unlock()
		if !ok {
			c.close("hello timeout")
		}
	})
	defer helloTimer.Stop()
	r := bufio.NewReaderSize(nc, 64<<10)
	var hdr [5]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			c.close("ipc closed")
			return
		}
		n := binary.BigEndian.Uint32(hdr[:4])
		if n < 1 || n > protocol.MaxIPCFrame {
			c.close("bad frame")
			return
		}
		payload := make([]byte, n-1)
		if _, err := io.ReadFull(r, payload); err != nil {
			c.close("ipc closed")
			return
		}
		switch hdr[4] {
		case ipcKindJSON:
			c.handleText(payload)
		case ipcKindBinary:
			c.handleBinary(payload)
		default:
			c.close("bad frame kind")
			return
		}
	}
}
