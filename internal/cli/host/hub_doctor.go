package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/termsafe"
)

// lever doctor on a hub (config hub:): no backend, jail, agent, image or VM
// row; the hub's own rows only (runHubDoctorChecks).

// hubRestartFix is a hub's fix for a part that is down.
const hubRestartFix = "restart the hub's service (for example systemctl restart lever-hub) and read its log"

// runHubDoctor is lever doctor for a hub at configPath.
func runHubDoctor(cmd *cobra.Command, configPath string) error {
	app, err := config.LoadHubAware(configPath)
	if err != nil {
		return err
	}
	cmd.Println("hub: no jail, manager or agents (lever hub serve)")
	checks := runHubDoctorChecks(cmd.Context(), app, configPath, stateFor(configPath),
		productionProbes(nil), os.Geteuid())
	if failed := printDoctorReport(cmd, checks); failed > 0 {
		return fmt.Errorf("doctor: %d check(s) failed", failed)
	}
	return nil
}

// runHubDoctorChecks are a hub's rows, in the order an operator reads: the
// files first, then the running process, the page, the chat server and the
// rooms. uid is the caller's effective uid, as hub serve reads its own.
func runHubDoctorChecks(ctx context.Context, app *config.App, configPath string, st state.State, probes doctorProbes, uid int) []checkResult {
	checks := []func() checkResult{
		func() checkResult { return checkHubConfig(configPath, uid) },
		func() checkResult { return checkHubState(app, st, uid) },
		func() checkResult { return checkChatState(app, st) },
		func() checkResult { return checkHubRunning(st) },
		func() checkResult { return checkHubRemote(ctx, app, st, probes) },
		func() checkResult { return checkHubExposure(app) },
		func() checkResult { return checkFiles(app, st) },
		func() checkResult { return checkPush(app, st) },
		func() checkResult { return checkChatHooks(ctx, app) },
		func() checkResult { return checkChatOrigins(app) },
		func() checkResult { return checkChatServer(app, st) },
		func() checkResult { return checkPeerAddresses(app) },
		func() checkResult {
			return checkChatSandbox(app, chatserver.SandboxSupport(), brokerctl.ChatSandboxMode(), lastChatSandbox(st))
		},
		func() checkResult { return checkChatChild(app, st, processAlive) },
		func() checkResult { return checkWakes(app, st, time.Now()) },
		func() checkResult { return checkChatKeys(app, st) },
		func() checkResult { return checkChatLive(chatLiveGetter(ctx, st)) },
	}
	out := make([]checkResult, 0, len(checks))
	for _, c := range checks {
		if r := c(); r.name != "" {
			out = append(out, r)
		}
	}
	return out
}

// checkHubConfig: lever.yaml names who acts as the hub's operators, so no
// other user may change or replace it (config.CheckHubConfigFile, as hub
// serve checks it): it and its directory are the caller's or root's (a
// config the hub's service user only reads), never writable by group or
// others.
func checkHubConfig(path string, uid int) checkResult {
	const name = "hub config"
	if err := config.CheckHubConfigFile(path, uid); err != nil {
		return checkResult{name, false, termsafe.Sanitize(err.Error()), "fix " + path + " and its directory"}
	}
	fi, err := os.Stat(path)
	if err != nil {
		return checkResult{name, false, "cannot read " + path + ": " + termsafe.Sanitize(err.Error()), "check " + path}
	}
	who := "yours"
	if owner, ok := fileOwner(fi); ok && owner == 0 && uid != 0 {
		who = "root's, read-only for the hub"
	}
	return checkResult{name, true, fmt.Sprintf("%s (%v, %s; its directory closed to other users)", path, fi.Mode().Perm(), who), ""}
}

// checkHubState: the state directory is the caller's and private, holds
// only what a hub writes (brokerctl.CheckHubState), and the identity key is
// 0600. A hub does not run as root (hub serve refuses it too).
func checkHubState(app *config.App, st state.State, uid int) checkResult {
	const name = "hub state"
	if uid == 0 {
		return checkResult{name, false, "running as root: the hub holds the page's listener and its key as root", "run the hub as its own user"}
	}
	if err := brokerctl.CheckHubState(st, app.ServesChat(), app.PushOn(), uid); err != nil {
		return checkResult{name, false, termsafe.Sanitize(err.Error()), "fix " + st.Dir}
	}
	_, err := os.Lstat(st.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return checkResult{name, false, st.Dir + " does not exist: the hub has never run here", "start the hub (lever hub serve)"}
	}
	if err != nil {
		return checkResult{name, false, "cannot read " + st.Dir + ": " + termsafe.Sanitize(err.Error()), "check " + st.Dir}
	}
	key := identity.Path(identity.Dir(st.Dir))
	kfi, err := os.Lstat(key)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return checkResult{name, false, "no identity key yet (" + stateRel(st, key) + ")", "start the hub (lever hub serve); it makes the key"}
	case err != nil:
		return checkResult{name, false, "cannot read the identity key: " + termsafe.Sanitize(err.Error()), "check " + key}
	case !kfi.Mode().IsRegular():
		return checkResult{name, false, stateRel(st, key) + " is not a regular file (a symlink?)", "check " + key}
	case kfi.Mode().Perm() != 0o600:
		return checkResult{name, false, fmt.Sprintf("the identity key %s is %v, not 0600", stateRel(st, key), kfi.Mode().Perm()), "chmod 600 " + key}
	}
	if owner, ok := fileOwner(kfi); ok && owner != uid {
		return checkResult{name, false, fmt.Sprintf("the identity key belongs to uid %d, not to you (uid %d)", owner, uid), "check " + key}
	}
	return checkResult{name, true, st.Dir + " (0700, yours), identity key 0600, no agent state", ""}
}

// checkHubRunning: the hub's pid is alive and its operator socket answers:
// a pid file and a socket file both outlive a killed hub, and the pid may
// be reused.
func checkHubRunning(st state.State) checkResult {
	const name = "hub"
	pid, found, alive := state.PIDStatus(st.PID())
	switch {
	case !found:
		return checkResult{name, false, "not running (no " + stateRel(st, st.PID()) + ")", "start the hub's service (lever hub serve)"}
	case !alive:
		return checkResult{name, false, fmt.Sprintf("not running (%s names pid %d, which is gone)", stateRel(st, st.PID()), pid), hubRestartFix}
	}
	if fi, err := os.Lstat(st.OperatorSock()); err != nil || fi.Mode()&fs.ModeSocket == 0 {
		return checkResult{name, false, fmt.Sprintf("pid %d runs, but %s is not a socket", pid, stateRel(st, st.OperatorSock())), hubRestartFix}
	} else if fi.Mode().Perm() != 0o600 {
		return checkResult{name, false, fmt.Sprintf("the operator socket is %v, not 0600", fi.Mode().Perm()), hubRestartFix}
	}
	c, err := net.DialTimeout("unix", st.OperatorSock(), time.Second)
	if err != nil {
		return checkResult{name, false, fmt.Sprintf("pid %d runs, but nothing answers on %s: %s", pid, stateRel(st, st.OperatorSock()),
			termsafe.Sanitize(err.Error())), hubRestartFix}
	}
	_ = c.Close()
	return checkResult{name, true, fmt.Sprintf("running, pid %d, operator socket 0600 and answering", pid), ""}
}

// checkHubRemote is checkRemote with a hub's fix.
func checkHubRemote(ctx context.Context, app *config.App, st state.State, p doctorProbes) checkResult {
	r := checkRemote(ctx, app, st, p, nil)
	if !r.ok && strings.Contains(r.fix, "lever apply") {
		r.fix = hubRestartFix
	}
	return r
}

// checkHubExposure fails a hub whose page listener is not loopback, or that
// weakens any other default (RemoteWarnings): whoever reaches the listener
// is any login, on every instance that pins this hub. A loopback port is
// reachable by every local user, so the row names the firewall rule too.
// It reads the config, not the live listener: hub serve binds what the
// config says, and refuses a bind that is not loopback in code.
func checkHubExposure(app *config.App) checkResult {
	const name = "remote exposure"
	bind := app.EffectiveRemoteBind()
	if ip := net.ParseIP(bind); ip == nil || !ip.IsLoopback() {
		return checkResult{name, false, fmt.Sprintf("the hub's page listens on %s, which is not loopback: whoever reaches it is any login", bind),
			"set remote.bind to a loopback address (or remove it) and put the authenticating front on this host"}
	}
	if w := app.RemoteWarnings(); len(w) > 0 {
		return checkResult{name, false, strings.Join(w, "; "), "remove those settings: a hub keeps every default"}
	}
	return checkResult{name, true, fmt.Sprintf("config: loopback-only listener (%s), identity from %s; every local user can reach a loopback port, "+
		"so allow only the front's user to it (the hub guide's firewall rule)", app.RemoteListenAddr(), app.EffectiveRemoteIdentityHeader()), ""}
}

// checkWakes says when each wake command last ran and how that ended. No
// row when chat.serve.instances sets none.
func checkWakes(app *config.App, st state.State, now time.Time) checkResult {
	const name = "wake commands"
	var with []config.ChatServeInstance
	if app.ServesChat() {
		for _, in := range app.Chat.Serve.Instances {
			if in.Wake != nil {
				with = append(with, in)
			}
		}
	}
	if len(with) == 0 {
		return checkResult{}
	}
	last, err := brokerctl.ReadWakes(st)
	if err != nil {
		return warnResult(name, "the last runs cannot be read: "+termsafe.Sanitize(boundedField(err.Error())), "remove "+st.ChatWakes()+": the hub writes it again")
	}
	var said []string
	failed := false
	for _, in := range with {
		who, l := cmp.Or(in.Name, in.Instance), last[in.Instance]
		result := l.Result
		switch {
		case l.At.IsZero():
			said = append(said, who+": not run yet")
			continue
		case result == brokerctl.WakeRunning && now.Sub(l.At) > 2*brokerctl.WakeTimeout:
			result = "the hub stopped before it ended"
		case result != brokerctl.WakeRunning && result != brokerctl.WakeStopped && !l.OK:
			failed = true
		}
		said = append(said, fmt.Sprintf("%s: last run %s, %s", who, l.At.Format("2006-01-02 15:04 UTC"), termsafe.Sanitize(boundedField(result))))
	}
	if detail := strings.Join(said, "; "); failed {
		return warnResult(name, detail, "run the command by hand as the hub's user (wake.command in lever.yaml): its output is not kept")
	} else {
		return checkResult{name, true, detail, ""}
	}
}
