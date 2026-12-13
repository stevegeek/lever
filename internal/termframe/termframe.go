// Package termframe is the web terminal's stream between the remote proxy
// and the broker, on the operator socket after the upgrade (plan 4.4): a run
// of frames, each one byte of type, three bytes of length (big-endian) and
// the payload.
//
// The proxy turns each WebSocket message into one frame: a binary message is
// Input, a text message is Control (the page's JSON, passed as it came; the
// broker reads it). The broker sends Output (the pane's bytes), Control (its
// own JSON) and, last, Close with the close reason as its payload.
package termframe

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// The frame types.
const (
	Input   byte = 'i' // proxy -> broker: keys (and xterm.js's own answers)
	Output  byte = 'o' // broker -> proxy: the pane's bytes
	Control byte = 'c' // either way: one JSON object keyed "type"
	Close   byte = 'x' // broker -> proxy: the session ended; the payload is the reason
)

// MaxPayload bounds a frame either side accepts: well above the 8 KiB a
// browser message may hold and the broker's output chunks.
const MaxPayload = 64 << 10

// ErrTooLong is a frame over the reader's limit, or one too long to write.
var ErrTooLong = errors.New("termframe: frame too long")

// Write writes one frame.
func Write(w io.Writer, typ byte, p []byte) error {
	if len(p) > MaxPayload {
		return ErrTooLong
	}
	buf := make([]byte, 4+len(p))
	binary.BigEndian.PutUint32(buf, uint32(len(p)))
	buf[0] = typ
	copy(buf[4:], p)
	_, err := w.Write(buf)
	return err
}

// Read reads one frame of at most limit bytes (MaxPayload when limit is 0 or
// larger). A longer frame is ErrTooLong, and its payload is not read.
func Read(r io.Reader, limit int) (byte, []byte, error) {
	if limit <= 0 || limit > MaxPayload {
		limit = MaxPayload
	}
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	typ := h[0]
	h[0] = 0
	n := int(binary.BigEndian.Uint32(h[:]))
	if n > limit {
		return typ, nil, fmt.Errorf("%w: %d bytes", ErrTooLong, n)
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return 0, nil, err
	}
	return typ, p, nil
}
