//go:build integration

package jail

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/proc"
)

// TestDeliverPaneLive delivers 200 messages, an interrupt every tenth, and
// one 12,000-byte message into a running agent container through the jail
// runner, and counts each message's marker in the log of the agent's stub
// claude: every one must be there exactly once. It also checks that no
// lever-msg buffer is left.
//
// The container needs tmux session lever, window agent, running as the
// agent user, with a stub claude that appends each line it reads to the log.
// The stub's tty must be as claude's is, not canonical: -isig, so the C-c
// of an interrupt does not kill it, and -icanon, since a canonical tty
// keeps only the first 4095 bytes of a line and drops the rest of the
// 12,000-byte message (stty -icanon -isig -echo). Run it with:
//
//	LEVER_DELIVER_VM_PREFIX='limactl,shell,<vm>' \
//	LEVER_DELIVER_CONTAINER=<project>--<agent> \
//	LEVER_DELIVER_LOG=<path of the stub claude's input log in the container> \
//	  go test -tags integration ./internal/jail/ -run TestDeliverPaneLive -v
//
// Gated behind the integration tag and skipped without those variables.
func TestDeliverPaneLive(t *testing.T) {
	prefix, name, logPath := os.Getenv("LEVER_DELIVER_VM_PREFIX"), os.Getenv("LEVER_DELIVER_CONTAINER"), os.Getenv("LEVER_DELIVER_LOG")
	if prefix == "" || name == "" || logPath == "" {
		t.Skip("set LEVER_DELIVER_VM_PREFIX, LEVER_DELIVER_CONTAINER and LEVER_DELIVER_LOG")
	}
	if !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`).MatchString(name) || !regexp.MustCompile(`^/[A-Za-z0-9/._-]+$`).MatchString(logPath) {
		t.Fatal("LEVER_DELIVER_CONTAINER must be a container name, LEVER_DELIVER_LOG an absolute path of [A-Za-z0-9/._-]")
	}
	pre := strings.Split(prefix, ",")
	ctx := context.Background()
	host := proc.RealRunner{}
	uidRes, err := host.Run(ctx, nil, pre[0], append(pre[1:], "id", "-u")...)
	if err != nil {
		t.Fatalf("id -u: %v", err)
	}
	r := New(Config{Host: host, Prefix: pre, UID: strings.TrimSpace(uidRes.Stdout)})

	guest := func(args ...string) string {
		t.Helper()
		c, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, 8<<20), time.Minute)
		defer cancel()
		res, err := r.Run(c, nil, args[0], args[1:]...)
		if err != nil {
			t.Fatalf("%v: %v: %s", args, err, res.Stderr)
		}
		return res.Stdout
	}
	id := strings.TrimSpace(guest("podman", "inspect", "--format", "{{.Id}}", name))
	if !containerIDRE.MatchString(id) {
		t.Fatalf("container id %q", id)
	}

	p := AgentProbe{R: r}
	run := time.Now().UnixNano()
	marker := func(i int) string { return fmt.Sprintf("LIVE-%d-%d-END", run, i) }
	var slow time.Duration
	for i := 1; i <= 200; i++ {
		start := time.Now()
		got, err := p.DeliverPane(ctx, id, fmt.Sprintf("lever-msg-00112233aabbccdd-%d", i), strings.NewReader(marker(i)+" please answer ok"), i%10 == 0)
		if got != Delivered {
			t.Fatalf("message %d: %v, %v", i, got, err)
		}
		slow = max(slow, time.Since(start))
	}
	long := strings.Repeat("x", 12000) + marker(0)
	if got, err := p.DeliverPane(ctx, id, "lever-msg-00112233aabbccdd-999", strings.NewReader(long), false); got != Delivered {
		t.Fatalf("long message: %v, %v", got, err)
	}
	t.Logf("slowest delivery %s", slow)

	// Give the stub time to log the last turns.
	var log string
	for last, stable := -1, 0; stable < 3; {
		time.Sleep(time.Second)
		log = guest("podman", "exec", "--user", AgentUser, id, "cat", logPath)
		if len(log) == last {
			stable++
		} else {
			last, stable = len(log), 0
		}
	}
	for i := 0; i <= 200; i++ {
		if n := strings.Count(log, marker(i)); n != 1 {
			t.Errorf("marker %d seen %d times", i, n)
		}
	}
	if !strings.Contains(log, long) {
		t.Error("the 12,000-byte message did not arrive whole")
	}
	if b := guest("podman", "exec", "--user", AgentUser, id, "tmux", "list-buffers"); strings.Contains(b, "lever-msg-") {
		t.Errorf("buffers left: %d lines", strings.Count(b, "\n"))
	}
}
