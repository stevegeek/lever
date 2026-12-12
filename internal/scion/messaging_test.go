package scion

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/proc"
)

func msgArgv(t *testing.T, o agentrt.MsgOpts) []string {
	t.Helper()
	f := proc.NewFakeRunner()
	f.Script("scion message", proc.Result{})
	if err := New(f, Options{}).Message(context.Background(), o); err != nil {
		t.Fatalf("Message: %v", err)
	}
	if len(f.Calls) != 1 {
		t.Fatalf("want 1 call, got %d", len(f.Calls))
	}
	return append([]string{f.Calls[0].Name}, f.Calls[0].Args...)
}

// An unterminated body of exactly "-b" would bind to scion's broadcast flag
// and fan the message out past the broker's per-recipient deny.
func TestMessagePutsPositionalsBehindATerminator(t *testing.T) {
	for _, body := range []string{"-b", "--all", "-a", "--broadcast", "-i"} {
		got := msgArgv(t, agentrt.MsgOpts{To: "agent:manager", Body: body, Project: "/lever"})
		argv := strings.Join(got, " ")
		sep := -1
		for i, a := range got {
			if a == "--" {
				sep = i
				break
			}
		}
		if sep < 0 {
			t.Fatalf("body %q: no `--` terminator in argv: %s", body, argv)
		}
		if len(got) != sep+3 || got[sep+1] != "agent:manager" || got[sep+2] != body {
			t.Fatalf("body %q: recipient and body must be the only args after `--`, got: %s", body, argv)
		}
	}
}

// The ordinary flags must still be flags — they precede the terminator.
func TestMessageKeepsItsOwnFlagsBeforeTheTerminator(t *testing.T) {
	argv := strings.Join(msgArgv(t, agentrt.MsgOpts{To: "agent:w", Body: "hello", Interrupt: true, Project: "/lever"}), " ")
	if !strings.Contains(argv, "--interrupt") || !strings.Contains(argv, "-g /lever") {
		t.Fatalf("flags lost: %s", argv)
	}
	if strings.Index(argv, "--interrupt") > strings.Index(argv, " -- ") {
		t.Fatalf("--interrupt must precede the terminator: %s", argv)
	}
}

// scion must never wait on a prompt: the flag precedes the terminator, so it
// stays a flag.
func TestMessageAndInboxAreNonInteractive(t *testing.T) {
	got := msgArgv(t, agentrt.MsgOpts{To: "agent:w", Body: "hello", Project: "/lever"})
	want := "scion message -g /lever --non-interactive -- agent:w hello"
	if strings.Join(got, " ") != want {
		t.Fatalf("argv = %q, want %q", strings.Join(got, " "), want)
	}
	f := proc.NewFakeRunner()
	f.Script("scion notifications", proc.Result{Stdout: "[]"})
	if _, err := New(f, Options{}).Inbox(context.Background(), false, "/lever"); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(f.Calls[0].Args, " "), "notifications --json --non-interactive --all -g /lever"; got != want {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

// A send the hub holds for a suspended agent exits 0 with a fixed line
// (scion 6854056456): it is not delivered, so Message reports
// ErrMessageHeld. The line counts only at the start of a line.
func TestMessageHeldByTheHub(t *testing.T) {
	for name, tc := range map[string]struct {
		out, stderr string
		held        bool
	}{
		"held": {"Using hub: http://127.0.0.1:8080\nSending message to agent 'w'...\n" +
			"Message accepted; it is held and will be delivered when the agent is ready (conversation c1, message m1).\n", "", true},
		"held, no receipt": {"Message accepted; it is held and will be delivered when the agent is ready.\n", "", true},
		"accepted":         {"Sending message to agent 'w'...\nMessage accepted for agent 'w' (conversation c1, message m1).\n", "", false},
		"mid-line":         {"mention @x: Message accepted; it is held and will be delivered when the agent is ready\nMessage accepted for agent 'w'.\n", "", false},
		"silent":           {"", "", false},
		// stderr carries warnings lever does not write: the line there is no
		// answer.
		"on stderr": {"Message accepted for agent 'w' (conversation c1, message m1).\n",
			"Warning: x\nMessage accepted; it is held and will be delivered when the agent is ready.\n", false},
	} {
		f := proc.NewFakeRunner()
		f.Script("scion message", proc.Result{Stdout: tc.out, Stderr: tc.stderr})
		err := New(f, Options{}).Message(context.Background(), agentrt.MsgOpts{To: "agent:w", Body: "x"})
		if got := errors.Is(err, agentrt.ErrMessageHeld); got != tc.held || (!tc.held && err != nil) {
			t.Errorf("%s: err %v, want held=%v", name, err, tc.held)
		}
	}
}
