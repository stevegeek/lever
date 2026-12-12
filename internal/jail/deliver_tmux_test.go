//go:build integration

package jail

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDeliverScriptRealTmux runs deliverScript against a real tmux server,
// like scion's real-tmux test: 200 messages with an interrupt every tenth,
// then one 100 KiB message, into a pane whose program records every byte
// it receives. It checks the bytes exactly and that no buffer is left.
//
// The server is private: TMUX_TMPDIR is a fresh directory and TMUX is not
// in the environment, so no command reaches another tmux server (inside a
// Scion container the session "scion", window "agent" is the parent
// agent's own). Gated behind the integration tag and LEVER_DELIVER_REAL_TMUX=1;
// never run it inside an agent container:
//
//	LEVER_DELIVER_REAL_TMUX=1 go test -tags integration ./internal/jail/ -run TestDeliverScriptRealTmux -v
func TestDeliverScriptRealTmux(t *testing.T) {
	if os.Getenv("LEVER_DELIVER_REAL_TMUX") != "1" {
		t.Skip("set LEVER_DELIVER_REAL_TMUX=1 to run against a private real tmux server")
	}
	if os.Getenv("SCION_AGENT_NAME") != "" || os.Getenv("TMUX") != "" {
		t.Skip("inside an agent container or a tmux session: refused")
	}
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("no tmux")
	}
	// A short directory: the socket path must fit in sun_path.
	sock, err := os.MkdirTemp("", "ldt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sock) })
	out := filepath.Join(sock, "pane.bin")
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + sock, "TMUX_TMPDIR=" + sock, "TERM=xterm-256color", "LANG=C"}

	tmux := func(args ...string) (string, error) {
		cmd := exec.Command(tmuxBin, append([]string{"-f", "/dev/null"}, args...)...)
		cmd.Env = env
		b, err := cmd.CombinedOutput()
		return string(b), err
	}
	// Raw mode: no line discipline, so Escape, C-c and Enter arrive as the
	// bytes ESC, ETX and CR, and the pane program turns bracketed paste on.
	// The pane writes ready once raw mode is set; the test polls for it.
	ready := filepath.Join(sock, "ready")
	pane := fmt.Sprintf(`stty raw -echo; printf '\033[?2004h'; : > %s; exec cat > %s`, ready, out)
	if b, err := tmux("new-session", "-d", "-s", "scion", "-n", "agent", "-x", "200", "-y", "50", pane); err != nil {
		t.Fatalf("new-session: %v: %s", err, b)
	}
	t.Cleanup(func() { tmux("kill-server") })
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the pane program never set raw mode")
		}
	}

	var want bytes.Buffer
	send := func(i int, body string, intr bool) {
		t.Helper()
		flag := "0"
		if intr {
			flag = "1"
			want.WriteString("\x1b\x03")
		}
		// tmux pastes LF as CR unless -r.
		want.WriteString("\x1b[200~" + strings.ReplaceAll(body, "\n", "\r") + "\x1b[201~\r\r\r")
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sh", "-c", deliverScript, deliverArg0, fmt.Sprintf("lever-msg-00112233aabbccdd-%d", i), flag)
		cmd.Env = env
		cmd.Stdin = strings.NewReader(body)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("message %d: %v: %s", i, err, b)
		}
	}
	for i := 1; i <= 200; i++ {
		send(i, fmt.Sprintf("MSG-%d-END line one\nline two $(id) `x` !", i), i%10 == 0)
	}
	send(201, strings.Repeat("y", 100<<10)+"-LONG-END", false)

	// Wait for the pane program to stop growing its file.
	var got []byte
	for last, stable := -1, 0; stable < 4; {
		time.Sleep(250 * time.Millisecond)
		got, _ = os.ReadFile(out)
		if len(got) == last {
			stable++
		} else {
			last, stable = len(got), 0
		}
	}
	if !bytes.Equal(got, want.Bytes()) {
		i := 0
		for i < len(got) && i < want.Len() && got[i] == want.Bytes()[i] {
			i++
		}
		t.Fatalf("pane bytes differ at %d of %d (want %d)", i, len(got), want.Len())
	}
	if b, _ := tmux("list-buffers"); strings.Contains(b, "lever-msg-") {
		t.Fatalf("buffers left: %s", b)
	}
}
