package termframe

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	var b bytes.Buffer
	for _, f := range []struct {
		typ byte
		p   string
	}{{Input, "ls\r"}, {Control, `{"type":"take"}`}, {Output, ""}, {Close, "resized"}} {
		if err := Write(&b, f.typ, []byte(f.p)); err != nil {
			t.Fatal(err)
		}
	}
	if got := b.Bytes()[:4]; !bytes.Equal(got, []byte{'i', 0, 0, 3}) {
		t.Fatalf("header %v", got)
	}
	for _, want := range []string{"ls\r", `{"type":"take"}`, "", "resized"} {
		_, p, err := Read(&b, 0)
		if err != nil || string(p) != want {
			t.Fatalf("read %q %v, want %q", p, err, want)
		}
	}
	if _, _, err := Read(&b, 0); err != io.EOF {
		t.Fatalf("end: %v", err)
	}
}

func TestLimits(t *testing.T) {
	if err := Write(io.Discard, Output, make([]byte, MaxPayload+1)); !errors.Is(err, ErrTooLong) {
		t.Fatalf("write over the cap: %v", err)
	}
	var b bytes.Buffer
	_ = Write(&b, Input, make([]byte, 5000))
	if _, _, err := Read(&b, 4096); !errors.Is(err, ErrTooLong) {
		t.Fatalf("read over the limit: %v", err)
	}
	// A short payload is an error, never a short frame.
	if _, _, err := Read(bytes.NewReader([]byte{'o', 0, 0, 9, 'a'}), 0); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short: %v", err)
	}
}
