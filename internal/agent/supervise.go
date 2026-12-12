package agent

import (
	"context"
	"sync"
	"syscall"
	"time"
)

// sidecar is one long-running helper init keeps up beside Claude.
type sidecar struct {
	Name string
	Argv []string
}

// Restart backoff for a sidecar that exits, and the grace a sidecar gets on
// stop. Vars for tests.
var (
	sidecarBackoffMin = time.Second
	sidecarBackoffMax = 30 * time.Second
	sidecarStopGrace  = 5 * time.Second
)

// sidecarSteadyRun is how long a sidecar must run for its next restart to
// start from the shortest backoff again.
const sidecarSteadyRun = time.Minute

// initSidecars is the compiled-in list: the loopback gateway, then the
// renewal loop. Nothing in the home decides what runs here.
func initSidecars(self, idDir, brokerURL, llmAuth, settingsPath string) []sidecar {
	return []sidecar{
		{Name: "lever-gateway", Argv: []string{self, "gateway",
			"--id-dir", idDir, "--broker-url", brokerURL, "--listen", LocalGatewayAddr}},
		{Name: "lever-renew", Argv: []string{self, "renew", "--loop",
			"--id-dir", idDir, "--broker-url", brokerURL, "--llm-auth", llmAuth, "--settings", settingsPath}},
	}
}

// superviseSidecars starts each sidecar in its own process group through
// the reaper and restarts it whenever it exits, after 1, 2, 4 ... up to 30
// seconds, without limit; each restart is one log line. stop sends SIGTERM
// to every group, SIGKILL after the grace, and returns when all are gone.
func superviseSidecars(ctx context.Context, r *reaper, list []sidecar, env []string, log func(string, ...any)) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for _, sc := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			superviseOne(ctx, r, sc, env, log)
		}()
	}
	return func() {
		cancel()
		wg.Wait()
	}
}

func superviseOne(ctx context.Context, r *reaper, sc sidecar, env []string, log func(string, ...any)) {
	backoff := sidecarBackoffMin
	for {
		began := time.Now()
		pid, done, err := r.Start(sc.Argv, env, true)
		if err != nil {
			log("sidecar %s did not start: %v; again in %s", sc.Name, err, backoff)
		} else {
			select {
			case ws := <-done:
				if time.Since(began) >= sidecarSteadyRun {
					backoff = sidecarBackoffMin
				}
				log("sidecar %s exited (status %d); restarting in %s", sc.Name, statusCode(ws), backoff)
			case <-ctx.Done():
				stopGroup(pid, done)
				return
			}
		}
		t := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		backoff = min(backoff*2, sidecarBackoffMax)
	}
}

// stopGroup ends a sidecar's process group: SIGTERM, then SIGKILL after the
// grace.
func stopGroup(pid int, done <-chan syscall.WaitStatus) {
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	select {
	case <-done:
		return
	case <-time.After(sidecarStopGrace):
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	select {
	case <-done:
	case <-time.After(sidecarStopGrace):
	}
}
