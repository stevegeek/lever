package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/convbackup"
	"github.com/stevegeek/lever/v2/internal/hostledger"
	"github.com/stevegeek/lever/v2/internal/remoteproxy"
	"github.com/stevegeek/lever/v2/internal/state"
)

// conversationNewLog collects the output of the runs lever starts itself:
// the chat page's new conversation and manager buttons, and the daily
// reset. The name is the first of them; the errors that point at it say it
// holds them all.
const conversationNewLog = "conversation-new.log"

// remoteNewConversation backs the chat page's new conversation: `lever
// conversation new --by chat` as the host user, the proxy's own authority.
// It runs only for a login lever.yaml makes an operator, whatever the proxy
// decided. Nil when the state directory is inside the tree: lever keeps no
// backup there, and makes no reset without one.
func remoteNewConversation(app *config.App, st state.State, configPath string) func(ctx context.Context, login string, force bool) (string, error) {
	if brokerctl.StateInsideTree(app, st) {
		return nil
	}
	return func(ctx context.Context, login string, force bool) (string, error) {
		if remoteLoginTier(app, login) != config.TierOperator {
			return "", remoteproxy.ErrConversationNotAllowed
		}
		start := time.Now()
		code, err := startConversationNew(ctx, st, configPath, "chat", force)
		switch {
		case err != nil:
			return "", err
		case code == exitConversationBusy:
			return "", remoteproxy.ErrConversationBusy
		case code == exitConversationLocked:
			return "", remoteproxy.ErrConversationLocked
		case code == exitConfigChanged:
			return "", remoteproxy.ErrConfigChanged
		case code != 0:
			return "", fmt.Errorf("lever conversation new exited %d (see %s)", code, filepath.Join(st.BringupLogDir(), conversationNewLog))
		}
		return chatBackup(app, st, start, time.Now()), nil
	}
}

// chatBackup finds the backup a chat page run that ran from start to end
// saved, or "" when it saved none or lever cannot tell. The run is a
// separate process that tells its backup only on its output, which goes to
// the log. Other commands can back up inside the window while the run waits
// for the lock, but under another reason; the proxy starts no second chat
// run while one runs.
func chatBackup(app *config.App, st state.State, start, end time.Time) string {
	list, err := convbackup.Store{Dir: filepath.Join(st.Dir, convbackup.DirName)}.List()
	if err != nil {
		return ""
	}
	// Created is the run's clock in UTC, at a precision that may round.
	from, to := start.Add(-time.Second), end.Add(time.Second)
	for _, m := range list {
		if m.Agent == app.Name && m.Reason == newConvBy["chat"].Reason && !m.Created.Before(from) && !m.Created.After(to) && convbackup.ValidID(m.ID) {
			return m.ID
		}
	}
	return ""
}

// unattendedLockWait is how long a new conversation lever starts on its own
// waits for another change to the manager to finish, rather than exit 6: the
// chat page has already told its operator it is starting, and the daily
// reset would otherwise retry only ten minutes later.
var unattendedLockWait = map[string]time.Duration{
	"chat":  3 * time.Minute,
	"daily": 10 * time.Minute,
}

// startConversationNew is a seam: tests must not start a real `lever` process.
var startConversationNew = runConversationNew

// runConversationNew runs `lever conversation new` in its own session, so a
// proxy or broker restart mid-way does not kill it with the manager stopped.
// It returns the exit code, or ctx's error while the run goes on.
func runConversationNew(ctx context.Context, st state.State, configPath, by string, force bool) (int, error) {
	args := []string{"conversation", "new", "--by", by, "--progress", "plain", "--wait", unattendedLockWait[by].String()}
	if force {
		args = append(args, "--force")
	}
	return runDetached(ctx, st, configPath, args)
}

// runDetached runs `lever ARGS -- CONFIG` in its own session, its output in
// conversationNewLog. It returns the exit code, or ctx's error while the
// run goes on.
func runDetached(ctx context.Context, st state.State, configPath string, args []string) (int, error) {
	self, err := os.Executable()
	if err != nil {
		return 0, err
	}
	configPath, err = filepath.Abs(configPath)
	if err != nil {
		return 0, err
	}
	logDir := st.BringupLogDir()
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return 0, err
	}
	logf, err := os.OpenFile(filepath.Join(logDir, conversationNewLog), os.O_CREATE|os.O_WRONLY|os.O_APPEND|hostledger.ONoFollow, 0o600)
	if err != nil {
		return 0, err
	}
	defer logf.Close()
	c := exec.Command(self, append(args, "--", configPath)...)
	c.Dir = filepath.Dir(configPath)
	c.Stdin = nil
	c.Stdout, c.Stderr = logf, logf
	c.SysProcAttr = detachedAttr()
	if err := c.Start(); err != nil {
		return 0, err
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case err := <-done:
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), nil
		}
		return 0, err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// remoteLoginTier is login's tier from lever.yaml's remote.allowed_users, or
// "" for a login it does not list.
func remoteLoginTier(app *config.App, login string) string {
	if login == "" {
		return ""
	}
	for _, u := range app.Remote.AllowedUsers {
		if u.Login == login {
			return u.EffectiveTier()
		}
	}
	return ""
}
