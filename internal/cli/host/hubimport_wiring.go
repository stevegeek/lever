package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/backend/registry"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/hubauth"
	"github.com/stevegeek/lever/internal/hubimport"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/state"
)

// The host side of the one-time hub chat import at the upgrade
// (internal/hubimport): the route into the jail where the hub listens, and
// the signer that turns an allowed login into its own hub session. The
// remote proxy uses none of it: it answers every request itself.

// remoteHubLogin is what the login driver needs to turn a verified login into
// a hub session. A zero value refuses every login.
type remoteHubLogin struct {
	sign      func(email string) (string, error)
	hubUserID func(email string) (string, bool)
}

// loadRemoteHubLogin reads the assertion key, the instance id and the
// recorded hub users once: apply restarts the proxy after changing any of
// them. clock is read for every sign-in, after the login passed the signer's
// allowlist: the proxy lives across VM suspends and clock steps, and one
// reading at start would leave every later sign-in failing until a restart.
// A failed read refuses the sign-in.
func loadRemoteHubLogin(app *config.App, st state.State, clock func() (hubauth.Clock, error)) (remoteHubLogin, error) {
	key, err := hubauth.LoadKey(st.HubAuthKey())
	if err != nil {
		return remoteHubLogin{}, fmt.Errorf("remote proxy: no usable hub assertion key (%v); run `lever apply`", err)
	}
	id, err := st.ReadInstanceID()
	if err != nil {
		return remoteHubLogin{}, fmt.Errorf("remote proxy: no instance id (%v); run `lever apply`", err)
	}
	rec, found, err := st.LoadHubIdentity()
	if err != nil {
		return remoteHubLogin{}, fmt.Errorf("remote proxy: %v; run `lever apply`", err)
	}
	if !found {
		return remoteHubLogin{}, fmt.Errorf("remote proxy: no hub identity record (%s); run `lever apply`", st.HubIdentityFile())
	}
	emails := hubimport.HubUserEmails(app.Remote.Logins())
	for i, e := range emails {
		emails[i] = strings.ToLower(e)
	}
	signer := hubauth.NewRemoteSigner(hubauth.NewSigner(key, id, hubauth.Clock{}), emails)
	users := make(map[string]string, len(rec.Users))
	for email, uid := range rec.Users {
		users[strings.ToLower(email)] = uid
	}
	return remoteHubLogin{
		sign: func(email string) (string, error) {
			if err := signer.Allowed(email); err != nil {
				return "", err
			}
			c, err := clock()
			if err != nil {
				return "", fmt.Errorf("remote proxy: %w; refusing the sign-in rather than sign on the host clock", err)
			}
			return signer.WithClock(c).Sign(email)
		},
		hubUserID: func(email string) (string, bool) {
			uid, ok := users[strings.ToLower(email)]
			return uid, ok && uid != ""
		},
	}, nil
}

// guestClockTimeout bounds one clock read, so a wedged jail delays a sign-in
// by at most this.
const guestClockTimeout = 15 * time.Second

// guestClock reads the guest's clock: the hub checks an assertion's iat and
// exp against its own clock, and the assertion lifetime is too short to
// absorb an unknown skew.
func guestClock(ctx context.Context, prefixFn func() []string, run proc.Runner, now func() time.Time) (hubauth.Clock, error) {
	prefix := prefixFn()
	if len(prefix) == 0 {
		return hubauth.Clock{}, errors.New("could not read the guest clock: the jail is not reachable")
	}
	ctx, cancel := context.WithTimeout(ctx, guestClockTimeout)
	defer cancel()
	ctx = proc.WithOutputLimit(ctx, 64)
	before := now()
	res, err := run.Run(ctx, nil, prefix[0], append(slices.Clone(prefix[1:]), "date", "-u", "+%s")...)
	after := now()
	if err != nil {
		return hubauth.Clock{}, fmt.Errorf("could not read the guest clock: %s", firstLine(err.Error()))
	}
	epoch, err := strconv.ParseInt(strings.TrimSpace(res.Stdout), 10, 64)
	if err != nil {
		return hubauth.Clock{}, errors.New("could not read the guest clock: unexpected `date` output")
	}
	return hubauth.ClockFromGuestEpoch(epoch, before.Add(after.Sub(before)/2)), nil
}

// jailResolveTimeout bounds one read of the jail's run user: a wedged machine
// must fail the dial rather than hold a request open.
const jailResolveTimeout = 15 * time.Second

// jailPrefixFn resolves the argv prefix into this instance's jail for
// remoteproxy.JailDial; on OrbStack it embeds the machine's run user.
//
// Resolution happens on the first dial, not at startup, so a stopped jail does
// not make a dead proxy. A failed resolve returns nil (JailDial renders an
// actionable error) and the next request retries.
//
// Success is cached: resolving costs three commands into the machine, and the
// run user cannot change under a running machine. A rebuilt jail with another
// run user needs `lever stop` + `lever up`: apply's reuse stamp
// (brokerctl.RemoteConfigHash) does not change on a jail rebuild.
//
// Concurrent dials share one attempt, so a wedged machine does not hold the
// Nth caller for N timeouts. warn gets resolve failures deduplicated: the
// proxy's stderr is remote.log.
func jailPrefixFn(bf BackendFactory, backendName, machine string, warn io.Writer) func() []string {
	var (
		mu       sync.Mutex
		cached   []string
		inflight chan struct{} // non-nil while one attempt is running
		lastWarn string
	)
	report := func(err error) { // call with mu held
		if warn == nil || err.Error() == lastWarn {
			return
		}
		lastWarn = err.Error()
		fmt.Fprintf(warn, "lever: remote proxy cannot reach jail %s: %v\n", machine, err)
	}
	resolve := func() ([]string, error) {
		b, err := bf(backendName, machine)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), jailResolveTimeout)
		defer cancel()
		if err := b.ResolveRunUser(ctx); err != nil {
			return nil, err
		}
		return registry.JailArgv(backendName, machine, b.RunUser())
	}
	return func() []string {
		mu.Lock()
		if cached != nil {
			defer mu.Unlock()
			return cached
		}
		if wait := inflight; wait != nil {
			// Another dial is already asking: take its answer, failure included.
			mu.Unlock()
			<-wait
			mu.Lock()
			defer mu.Unlock()
			return cached
		}
		done := make(chan struct{})
		inflight = done
		mu.Unlock()

		argv, err := resolve()

		mu.Lock()
		if err != nil {
			report(err)
		} else {
			cached = argv
		}
		inflight = nil
		close(done)
		out := cached
		mu.Unlock()
		return out
	}
}
