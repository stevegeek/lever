package jail

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDeliverScriptLeavesCopyMode runs deliverScript against a real tmux
// whose pane somebody scrolled: the message still arrives as one bracketed
// paste, and Enter reaches the program. Every tmux call names a socket of
// the test's own, so it is safe where another tmux runs.
func TestDeliverScriptLeavesCopyMode(t *testing.T) {
	bin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("no tmux")
	}
	dir, err := os.MkdirTemp("", "ldm") // short: the socket path must fit in sun_path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock, out, ready := filepath.Join(dir, "s"), filepath.Join(dir, "out"), filepath.Join(dir, "ready")
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TERM=xterm-256color", "LANG=C"}
	tmux := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"-S", sock, "-f", "/dev/null"}, args...)...)
		cmd.Env = env
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v: %s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	tmux("new-session", "-d", "-s", "lever", "-n", "agent", "-x", "80", "-y", "10",
		fmt.Sprintf(`stty raw -echo; seq 100; printf '\033[?2004h'; : > %s; exec cat > %s`, ready, out))
	t.Cleanup(func() { _ = exec.Command(bin, "-S", sock, "kill-server").Run() })
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				b, _ := os.ReadFile(out)
				t.Fatalf("%s; the pane read %q", what, b)
			}
		}
	}
	waitFor("the pane never started", func() bool { _, err := os.Stat(ready); return err == nil })
	want := ""
	for i, keys := range []string{"emacs", "vi"} {
		tmux("set-option", "-g", "mode-keys", keys)
		tmux("copy-mode", "-e", "-t", "lever:agent") // as the wheel enters it
		tmux("send-keys", "-t", "lever:agent", "-X", "scroll-up")
		if got := tmux("display-message", "-p", "-t", "lever:agent", "#{pane_mode}"); got != "copy-mode" {
			t.Fatalf("the pane is in mode %q", got)
		}
		cmd := exec.Command("sh", "-c", `tmux() { "$TMUX_BIN" -S "$TMUX_SOCK" "$@"; }; `+deliverScript, deliverArg0, fmt.Sprintf("lever-msg-00112233aabbccdd-%d", i), "0")
		cmd.Env = append([]string{"TMUX_BIN=" + bin, "TMUX_SOCK=" + sock}, env...)
		cmd.Stdin = strings.NewReader("hello\n" + keys)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", keys, err, b)
		}
		want += "\x1b[200~hello\r" + keys + "\x1b[201~\r\r\r"
		waitFor(keys+": want "+fmt.Sprintf("%q", want), func() bool { b, _ := os.ReadFile(out); return string(b) == want })
	}
}
