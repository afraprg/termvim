// Package protocol defines the wire format shared by the desktop IPC transport
// and the browser WebSocket transport. See docs/protocol.md.
package protocol

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
)

// Version is the protocol version announced in the welcome message. Bump the
// major only for incompatible changes; additive fields keep the same version.
const Version = 1

// Binary frame opcodes.
const (
	OpOutput   byte = 0x01 // S→C: [op][u32 ch][u64 offset][bytes]
	OpInput    byte = 0x02 // C→S: [op][u32 ch][bytes]
	OpSnapshot byte = 0x03 // S→C: [op][u32 ch][u64 offset][u16 cols][u16 rows][ANSI bytes]
	OpResize   byte = 0x04 // S→C: [op][u32 ch][u16 cols][u16 rows]
)

// Size limits.
const (
	MaxControlMessage = 64 << 10 // JSON message
	MaxInputPayload   = 64 << 10 // one INPUT frame
	MaxIPCFrame       = 16 << 20 // one IPC frame (snapshots can be large)
	headerLen         = 5
)

// Error codes.
const (
	CodeBadRequest   = "bad_request"
	CodeUnauthorized = "unauthorized"
	CodeForbidden    = "forbidden"
	CodeNotFound     = "not_found"
	CodeConflict     = "conflict"
	CodeRateLimited  = "rate_limited"
	CodeTooLarge     = "too_large"
	CodeInternal     = "internal"
	CodeUnavailable  = "unavailable"
)

var ErrShortFrame = errors.New("protocol: short binary frame")

// Request is a JSON message sent by a client.
type Request struct {
	T    string          `json:"t"`
	ID   uint64          `json:"id,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

// Response answers a Request with the same ID.
type Response struct {
	T     string `json:"t"` // always "res"
	ID    uint64 `json:"id"`
	OK    bool   `json:"ok"`
	Data  any    `json:"data,omitempty"`
	Error *Error `json:"error,omitempty"`
}

// Event is an unsolicited server message.
type Event struct {
	T    string `json:"t"` // always "ev"
	Ev   string `json:"ev"`
	Data any    `json:"data,omitempty"`
}

// Error is a protocol-level error with a stable code.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Errf builds an *Error.
func Errf(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// AsError converts any error into a protocol error, hiding internal details.
func AsError(err error) *Error {
	var pe *Error
	if errors.As(err, &pe) {
		return pe
	}
	return &Error{Code: CodeInternal, Message: "internal error"}
}

func OK(id uint64, data any) Response { return Response{T: "res", ID: id, OK: true, Data: data} }

func Fail(id uint64, err error) Response {
	return Response{T: "res", ID: id, OK: false, Error: AsError(err)}
}

func NewEvent(name string, data any) Event { return Event{T: "ev", Ev: name, Data: data} }

// EncodeOutput builds an OUTPUT frame.
func EncodeOutput(ch uint32, offset uint64, data []byte) []byte {
	b := make([]byte, headerLen+8+len(data))
	b[0] = OpOutput
	binary.BigEndian.PutUint32(b[1:], ch)
	binary.BigEndian.PutUint64(b[5:], offset)
	copy(b[13:], data)
	return b
}

// EncodeSnapshot builds a SNAPSHOT frame.
func EncodeSnapshot(ch uint32, offset uint64, cols, rows uint16, data []byte) []byte {
	b := make([]byte, headerLen+12+len(data))
	b[0] = OpSnapshot
	binary.BigEndian.PutUint32(b[1:], ch)
	binary.BigEndian.PutUint64(b[5:], offset)
	binary.BigEndian.PutUint16(b[13:], cols)
	binary.BigEndian.PutUint16(b[15:], rows)
	copy(b[17:], data)
	return b
}

// EncodeResize builds a RESIZE frame.
func EncodeResize(ch uint32, cols, rows uint16) []byte {
	b := make([]byte, headerLen+4)
	b[0] = OpResize
	binary.BigEndian.PutUint32(b[1:], ch)
	binary.BigEndian.PutUint16(b[5:], cols)
	binary.BigEndian.PutUint16(b[7:], rows)
	return b
}

// EncodeInput builds an INPUT frame (used by tests and Go clients).
func EncodeInput(ch uint32, data []byte) []byte {
	b := make([]byte, headerLen+len(data))
	b[0] = OpInput
	binary.BigEndian.PutUint32(b[1:], ch)
	copy(b[5:], data)
	return b
}

// DecodeHeader splits a binary frame into opcode, channel and payload.
func DecodeHeader(b []byte) (op byte, ch uint32, payload []byte, err error) {
	if len(b) < headerLen {
		return 0, 0, nil, ErrShortFrame
	}
	return b[0], binary.BigEndian.Uint32(b[1:5]), b[5:], nil
}

// Frame is a decoded server→client binary frame (used by tests and Go clients).
type Frame struct {
	Op         byte
	Ch         uint32
	Offset     uint64
	Cols, Rows uint16
	Data       []byte
}

// DecodeFrame decodes any server→client frame.
func DecodeFrame(b []byte) (Frame, error) {
	op, ch, p, err := DecodeHeader(b)
	if err != nil {
		return Frame{}, err
	}
	f := Frame{Op: op, Ch: ch}
	switch op {
	case OpOutput:
		if len(p) < 8 {
			return f, ErrShortFrame
		}
		f.Offset = binary.BigEndian.Uint64(p)
		f.Data = p[8:]
	case OpSnapshot:
		if len(p) < 12 {
			return f, ErrShortFrame
		}
		f.Offset = binary.BigEndian.Uint64(p)
		f.Cols = binary.BigEndian.Uint16(p[8:])
		f.Rows = binary.BigEndian.Uint16(p[10:])
		f.Data = p[12:]
	case OpResize:
		if len(p) < 4 {
			return f, ErrShortFrame
		}
		f.Cols = binary.BigEndian.Uint16(p)
		f.Rows = binary.BigEndian.Uint16(p[2:])
	case OpInput:
		f.Data = p
	default:
		return f, fmt.Errorf("protocol: unknown opcode 0x%02x", op)
	}
	return f, nil
}
