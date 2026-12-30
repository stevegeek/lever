package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/apply"
	"github.com/stevegeek/lever/internal/backend"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/cli"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/imageref"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/jailabi"
	"github.com/stevegeek/lever/internal/logging"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/remoteproxy"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/termsafe"
	"github.com/stevegeek/lever/internal/webpush"
)

// checkResult is one diagnostic outcome. detail is shown in both the pass and
// fail lines; fix is a remediation hint shown only on failure.
type checkResult struct {
	name   string
	ok     bool
	detail string
	fix    string
}

// dialFunc returns nil if something listens on addr.
type dialFunc func(addr string) error

func tcpDial(addr string) error {
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return err
	}
	return c.Close()
}

// doctorProbes is every host-side observation doctor makes that reaches
// outside the process. Checks take it as a value so tests never race on a
// package variable.
type doctorProbes struct {
	dial dialFunc
	// claudeVersion reads an image's baked Claude Code version label from the host
	// docker store; claudeVersionTar reads it from the image_tar archive, for a
	// host with no docker.
	claudeVersion    func(imageRef string) (string, error)
	claudeVersionTar func(tarPath, imageRef string) (string, error)
	leverVersion     func(imageRef string) (string, error)
	leverVersionTar  func(tarPath, imageRef string) (string, error)
	// jailABI and jailABITar read the lever_jail_abi label (internal/jailabi).
	jailABI       func(imageRef string) (string, error)
	jailABITar    func(tarPath, imageRef string) (string, error)
	remoteHealthz func(healthzProbe) (int, error)
	// portHolder names the process on a host loopback port ("pid 123, python3"),
	// or "" when it cannot tell.
	portHolder func(ctx context.Context, port int) string
}

func productionProbes(r proc.Runner) doctorProbes {
	return doctorProbes{
		dial:          tcpDial,
		claudeVersion: func(imageRef string) (string, error) { return imageLabelProbe(r, imageRef, claudeVersionLabel) },
		claudeVersionTar: func(tarPath, imageRef string) (string, error) {
			return jail.ImageTarLabel(tarPath, imageRef, claudeVersionLabel)
		},
		leverVersion: func(imageRef string) (string, error) { return imageLabelProbe(r, imageRef, leverVersionLabel) },
		leverVersionTar: func(tarPath, imageRef string) (string, error) {
			return jail.ImageTarLabel(tarPath, imageRef, leverVersionLabel)
		},
		jailABI: func(imageRef string) (string, error) { return imageLabelProbe(r, imageRef, jailabi.Label) },
		jailABITar: func(tarPath, imageRef string) (string, error) {
			return jail.ImageTarLabel(tarPath, imageRef, jailabi.Label)
		},
		remoteHealthz: remoteHealthzProbe,
		portHolder:    func(ctx context.Context, port int) string { return lsofHolder(ctx, r, port) },
	}
}

var doctorHTTPClient = &http.Client{Timeout: 3 * time.Second}

// stateRel renders a state-dir file relative to the instance root, as fix
// text names it.
func stateRel(st state.State, path string) string {
	if rel, err := filepath.Rel(st.Dir, path); err == nil && filepath.IsLocal(rel) {
		return filepath.Join(filepath.Base(st.Dir), rel)
	}
	return filepath.Join(filepath.Base(st.Dir), filepath.Base(path))
}

func stateDirName() string { return state.DirName }

// stateInTree is brokerctl.StateInsideTreeErr for the doctor rows: whether
// the state directory counts as inside the tree, what the row says about it,
// and the fix. An identity check that failed counts as inside, and the row
// names its error.
func stateInTree(app *config.App, st state.State) (inside bool, what, fix string) {
	inside, err := brokerctl.StateInsideTreeErr(app, st)
	if err != nil {
		return true, "lever " + err.Error() + ", so it counts as inside the tree",
			"make " + st.Dir + ", " + app.Tree + " and the directories above them searchable by you"
	}
	return inside, "the state directory " + st.Dir + " is inside the tree " + app.Tree,
		"point `tree:` at a subdirectory that does not contain " + stateDirName() + "/"
}

// checkListeningProcess is the pid-then-port ladder shared by the broker and
// remote-proxy checks. It tells apart never started, died (stale pid), and
// alive but not serving.
func checkListeningProcess(name, pidFile, what, logFile, startFix string, status func() (pid int, found, alive bool), addr string, dial dialFunc) checkResult {
	pid, found, alive := status()
	switch {
	case !found:
		return checkResult{name, false, fmt.Sprintf("no %s — %s was never started (or was cleanly stopped)", pidFile, what), startFix}
	case !alive:
		return checkResult{name, false, fmt.Sprintf("%s names pid %d, but that process is gone (stale pid file)", pidFile, pid), startFix}
	}
	if err := dial(addr); err != nil {
		return checkResult{name, false, fmt.Sprintf("pid %d is alive but nothing is listening on %s", pid, addr), "inspect " + logFile + ", then restart with `lever apply`"}
	}
	return checkResult{name, true, fmt.Sprintf("pid %d, serving on %s", pid, addr), ""}
}

func checkBrokerAlive(st state.State, jailPort int, p doctorProbes) checkResult {
	return checkListeningProcess("broker running", "broker.pid", "the broker", stateRel(st, st.Log()),
		"run `lever apply` or `lever up`", func() (int, bool, bool) { return state.PIDStatus(st.PID()) }, fmt.Sprintf("127.0.0.1:%d", jailPort), p.dial)
}

// remoteProbePath is the page doctor asks the proxy for; the proxy answers it
// itself.
const remoteProbePath = "/lever/chat"

type healthzProbe struct {
	// Addr is config.App.RemoteProbeAddr.
	Addr string
	// Port is the proxy's port. Host is always 127.0.0.1:<Port>, whatever Addr
	// is: the name the proxy's Host gate admits for host-side probes
	// (remoteproxy.hostAllowed).
	Port int
	// Login, when non-empty, is sent in Header.
	Header, Login string
}

// remoteHealthzProbe GETs the chat page from the local proxy. Doctor runs
// host-side, as trusted as the state it reads, so it sends the first allowed
// user in the identity header: the proxy refuses a request that names no
// allowed login.
func remoteHealthzProbe(p healthzProbe) (int, error) {
	req, err := http.NewRequest(http.MethodGet, "http://"+p.Addr+remoteProbePath, nil)
	if err != nil {
		return 0, err
	}
	req.Host = fmt.Sprintf("127.0.0.1:%d", p.Port)
	if p.Login != "" {
		req.Header.Set(p.Header, p.Login)
	}
	resp, err := doctorHTTPClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	return resp.StatusCode, nil
}

// checkRemote verifies the remote-access proxy when configured: the process is
// alive and listening on EffectiveRemotePort, and it serves its chat page to
// allowed_users[0]. The proxy answers it itself.
//
// Disabled is a pass: remote access is opt-in.
func checkRemote(ctx context.Context, app *config.App, st state.State, p doctorProbes, jr proc.Runner) checkResult {
	const name = "remote access"
	if !app.RemoteEnabled() {
		return checkResult{name, true, "disabled", ""}
	}
	const applyFix = "run `lever apply`"
	remoteLog := stateRel(st, st.RemoteLog())
	port := app.EffectiveRemotePort()
	addr := app.RemoteProbeAddr()
	alive := checkListeningProcess(name, "remote.pid", "the proxy", remoteLog, applyFix,
		func() (int, bool, bool) { return state.PIDStatus(st.RemotePID()) }, addr, p.dial)
	if !alive.ok {
		return alive
	}
	status, err := p.remoteHealthz(healthzProbe{Addr: addr, Port: port,
		Header: app.EffectiveRemoteIdentityHeader(), Login: firstOrEmpty(app.Remote.Logins())})
	if err != nil {
		return checkResult{name, false, fmt.Sprintf("GET %s from the proxy failed: %v", remoteProbePath, err), "inspect " + remoteLog + " — the proxy may be misconfigured"}
	}
	if status != http.StatusOK {
		return checkResult{name, false, fmt.Sprintf("GET %s from the proxy returned %d, want 200", remoteProbePath, status), "inspect " + remoteLog + " and " + stateRel(st, st.RemoteAudit())}
	}
	return checkResult{name, true, alive.detail + ", chat page OK", ""}
}

// checkRemoteExposure warns per remote setting that weakens a default
// protection (config.App.RemoteWarnings). lever cannot see the host firewall
// these rest on, so the row restates what the operator must keep true.
func checkRemoteExposure(app *config.App) checkResult {
	const name = "remote exposure"
	if !app.RemoteEnabled() {
		return checkResult{name, true, "remote access disabled", ""}
	}
	warnings := app.RemoteWarnings()
	if len(warnings) == 0 {
		return checkResult{name, true, fmt.Sprintf("loopback-only listener (%s), identity from %s", app.RemoteListenAddr(), app.EffectiveRemoteIdentityHeader()), ""}
	}
	return warnResult(name, strings.Join(warnings, "; "),
		"confirm only the authenticating front can reach "+app.RemoteListenAddr()+" and that it overwrites "+
			app.EffectiveRemoteIdentityHeader()+"; see the remote-access guide, non-Tailscale fronts")
}

// checkChatStore reports the local chat server's message store (package
// msgstore), where every room is kept: web chat and every message between
// agents (msg send). The server refuses a store another user could write,
// so chat is then off.
func checkChatStore(app *config.App, st state.State) checkResult {
	const name = "message store"
	if inside, what, fix := stateInTree(app, st); inside {
		return checkResult{name, false, "off: " + what + " (agents mount the tree), so there is no chat: no web chat, and `msg send` between agents is refused", fix}
	}
	p := st.ChatStore()
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return checkResult{name, true, "no message yet (" + stateRel(st, p) + "/)", ""}
	}
	if err != nil {
		return checkResult{name, false, "cannot read the message store: " + err.Error(), "check " + stateRel(st, p)}
	}
	switch {
	case !fi.IsDir():
		return checkResult{name, false, "the message store " + stateRel(st, p) + " is not a directory (a symlink?), so chat is unavailable (web chat and `msg send`)",
			"move " + p + " aside; the broker makes a new one (the chats in it are then not shown)"}
	case fi.Mode().Perm()&0o022 != 0:
		return checkResult{name, false, fmt.Sprintf("the message store %s is %v: another user can add a file, so chat is unavailable (web chat and `msg send`)", stateRel(st, p), fi.Mode().Perm()), "chmod 700 " + p}
	}
	if owner, ok := fileOwner(fi); ok && owner != os.Getuid() {
		return checkResult{name, false, fmt.Sprintf("the message store %s belongs to uid %d, not to you (uid %d)", stateRel(st, p), owner, os.Getuid()), "check " + p}
	}
	entries, _ := os.ReadDir(p)
	rooms := 0
	for _, e := range entries {
		if e.IsDir() {
			rooms++
		}
	}
	return checkResult{name, true, fmt.Sprintf("%s/ (%d rooms, 0700)", stateRel(st, p), rooms), ""}
}

// checkChatServer reports where the instance's chat is kept (plan 1.6,
// 5.3): the local server, or the central one pinned in lever.yaml, with what
// that server's operator can see and do; a pinned card that carries this
// instance's own UUID or key (the broker then refuses chat); and a server
// that is not the one last used.
func checkChatServer(app *config.App, st state.State) checkResult {
	const name = "chat server"
	change := brokerctl.ChatServerChange(app, st)
	if change == "" {
		change = brokerctl.ChatServerRecentChange(app, st, time.Now())
	}
	if app.ServesChat() {
		detail := fmt.Sprintf("central, run by this hub (chat.serve): it listens on %s for %d instance(s), "+
			"its key in %s/; the hub reads every room of its own and keeps every instance's messages in %s/",
			termsafe.Sanitize(app.Chat.Serve.Listen), len(app.Chat.Serve.Instances),
			stateRel(st, identity.ServerDir(identity.Dir(st.Dir))), stateRel(st, st.ChatStore()))
		if host, _, err := net.SplitHostPort(app.Chat.Serve.Listen); err == nil {
			if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
				// Agent containers on this host may reach a loopback
				// address.
				return warnResult(name, detail+": a loopback address, which agent containers on this host may reach",
					"listen on the address the served instances reach this hub by (a tailnet or LAN address)")
			}
		}
		return checkResult{name, true, detail, ""}
	}
	if !app.Chat.Central() {
		if change != "" {
			return warnResult(name, "local; "+change, "nothing to do if you meant to change it; the old history is not moved")
		}
		return checkResult{name, true, "local: kept on this host, in " + stateRel(st, st.ChatDir()) + "/", ""}
	}
	card, ok := app.ChatServerCard()
	if !ok {
		return checkResult{name, false, "central, but the pinned server card is not loaded", "check chat.server.card and chat.server.fingerprint in lever.yaml"}
	}
	if iid, err := st.ReadInstanceID(); err == nil {
		if id, err := identity.Load(identity.Dir(st.Dir), iid); err == nil {
			if err := id.CheckNotSelf(card.Pin()); err != nil {
				return checkResult{name, false, "the pinned chat server card carries this instance's own id or key, so the broker refuses chat",
					"pin the card of the central server itself (`lever identity show --server` on the hub that serves it), not this instance's"}
			}
		}
	}
	host := app.Chat.Server.URL
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = u.Host
	}
	detail := fmt.Sprintf("central: chat is kept on %s (fingerprint %s). Its operator can read every room and the logins of the people who post, read or are addressed, "+
		"can drop, delay or hide messages, and can stop all chat, agent messages included; it cannot forge a message or cause a delivery",
		termsafe.Sanitize(boundedField(host)), card.Fingerprint())
	if change != "" {
		return warnResult(name, detail+"; "+change, "nothing to do if you meant to change it; the old history is not moved")
	}
	return warnResult(name, detail, "")
}

// checkPeerAddresses lists the page address (url) of each pinned instance
// that has one, and the pins with none: the chat page links an agent of a
// pinned instance with a url to its chat and terminal there. A url is a key
// of the pin itself, so it never names an instance that is not pinned. No
// row when no pin has a url. Nothing is called.
func checkPeerAddresses(app *config.App) checkResult {
	const name = "peer addresses"
	var with, without, framed []string
	for _, p := range app.PinnedInstances() {
		label := p.Name
		if label == "" {
			label = p.Instance
		}
		if p.URL == "" {
			without = append(without, label)
			continue
		}
		with = append(with, label+" "+p.URL)
		if p.Frames {
			framed = append(framed, label)
		}
	}
	if len(with) == 0 {
		return checkResult{}
	}
	detail := "the chat page links agents of " + strings.Join(with, ", ")
	if len(without) > 0 {
		detail += "; no address for " + strings.Join(without, ", ") + " (its agents show no link)"
	}
	if len(framed) > 0 {
		detail += "; shows terminals in place of " + strings.Join(framed, ", ") + " (each must list this page in its remote.hub_origins)"
	}
	return checkResult{name, true, termsafe.Sanitize(detail), ""}
}

// checkHubOrigins lists the pages that may frame this instance's terminals
// and details (remote.hub_origins), and says whether they may type
// (remote.hub_typing). A page served under a path warns: a hub names
// an instance by its origin only, so its frames would ask for another path.
// No row when none is set.
func checkHubOrigins(app *config.App) checkResult {
	const name = "remote frames"
	if !app.Remote.Enabled || len(app.Remote.HubOrigins) == 0 {
		return checkResult{}
	}
	origins := termsafe.Sanitize(strings.Join(app.Remote.HubOrigins, ", "))
	detail := "the terminal, watch only, and the details may be shown on " + origins
	if app.Remote.HubTyping {
		detail = "the terminal, with typing (remote.hub_typing), and the details may be shown on " + origins + ": whoever controls such a page could trick a person into typing there"
	}
	if u, err := url.Parse(app.Remote.BaseURL); err == nil && strings.Trim(u.Path, "/") != "" {
		return warnResult(name, detail+"; but remote.base_url has a path, and a hub's frame asks for "+u.Scheme+"://"+u.Host+"/lever/embed/",
			"serve this instance at the root of a host name of its own, or remove remote.hub_origins")
	}
	return checkResult{name, true, detail, ""}
}

// checkChatOrigins lists the pages that may frame the chat
// (remote.chat_origins), and says whether a person may write there. No row
// when none is set.
func checkChatOrigins(app *config.App) checkResult {
	if !app.Remote.Enabled || len(app.Remote.ChatOrigins) == 0 {
		return checkResult{}
	}
	origins := termsafe.Sanitize(strings.Join(app.Remote.ChatOrigins, ", "))
	detail := "the chat, read only, may be shown on " + origins
	if app.Remote.ChatWriting {
		detail = "the chat, with writing (remote.chat_writing), may be shown on " + origins + ": whoever controls such a page could trick a person into writing there"
	}
	return checkResult{"chat frames", true, detail, ""}
}

// checkChatLive asks the running broker whether chat is on, and how many
// messages read from the chat server failed acceptMessage, for each room
// (plan 1.6). get reads broker.PathOperatorChatDropped; nil when no broker
// runs.
func checkChatLive(get func(out *broker.ChatDroppedResponse) error) checkResult {
	const name = "chat"
	if get == nil {
		return checkResult{name, true, "the broker is not running", ""}
	}
	var resp broker.ChatDroppedResponse
	if err := get(&resp); err != nil {
		return warnResult(name, "the broker did not answer: "+termsafe.Sanitize(err.Error()), "restart the broker (`lever apply`)")
	}
	if !resp.On {
		detail := "off: there is no web chat, and `msg send` between agents is refused (agent messages travel through chat)"
		if resp.Why != "" {
			detail += "; " + termsafe.Sanitize(resp.Why)
		}
		return checkResult{name, false, detail, "see the broker log for why (`no chat:` or the chat server restarting)"}
	}
	contact := ""
	if resp.LastContact != nil {
		contact = "; last answered " + resp.LastContact.Local().Format(time.RFC3339)
	}
	if resp.Breaches > 0 {
		contact += fmt.Sprintf("; %d answers broke the protocol", resp.Breaches)
	}
	contact += joinedDetail(resp)
	if o := resp.OperatorRecord; o != nil && (o.Full || o.Error != "") {
		why := fmt.Sprintf("is full at %d entries", o.Entries)
		if o.Error != "" {
			why = "cannot be used: " + termsafe.Sanitize(boundedField(o.Error))
		}
		return warnResult(name, "on, but no message of another instance counts as an operator's now: the operator record "+why+contact,
			"see the operator record row, and the broker log")
	}
	if len(resp.Rooms) == 0 {
		return checkResult{name, true, "on; no message read from the chat server failed its checks" + contact, ""}
	}
	var parts []string
	var total uint64
	for _, room := range slices.Sorted(maps.Keys(resp.Rooms)) {
		n := resp.Rooms[room]
		total += n
		if len(parts) < 10 {
			parts = append(parts, fmt.Sprintf("%s: %d", termsafe.Sanitize(boundedField(room)), n))
		}
	}
	if len(resp.Rooms) > len(parts) {
		parts = append(parts, fmt.Sprintf("and %d more rooms", len(resp.Rooms)-len(parts)))
	}
	return warnResult(name, fmt.Sprintf("on, but %d messages read from the chat server failed their checks and were dropped (%s)%s", total, strings.Join(parts, ", "), contact),
		"the chat server returned messages that do not verify: its store was changed by something other than lever; see the audit log")
}

// checkUnanswered warns of agents that wait at their prompt and showed no
// reaction to a delivered message. No row when there is none, or when no
// broker answers (the chat row says so).
func checkUnanswered(get func(out *broker.ChatDroppedResponse) error) checkResult {
	var resp broker.ChatDroppedResponse
	if get == nil || get(&resp) != nil || len(resp.Unanswered) == 0 {
		return checkResult{}
	}
	var who []string
	for _, u := range resp.Unanswered[:min(len(resp.Unanswered), 10)] {
		who = append(who, fmt.Sprintf("%s (since %s)", termsafe.Sanitize(boundedField(u.Agent)), u.Since.Local().Format(time.RFC3339)))
	}
	if n := len(resp.Unanswered) - len(who); n > 0 {
		who = append(who, fmt.Sprintf("and %d more", n))
	}
	return warnResult("deliveries", "messages were pasted into the terminal of an agent that has not reacted: "+strings.Join(who, ", "),
		"look at the agent (`lever attach <name>`): press Enter if the text is still in its input box")
}

// joinedDetail is the rooms of other owners the last join pass saw, per
// pinned owner, the feed's rows of other instances not delivered, by why
// (classes unverified and past are page-only), and the messages it never
// saw, by room.
func joinedDetail(resp broker.ChatDroppedResponse) string {
	var parts []string
	for _, o := range resp.Joined {
		s := fmt.Sprintf("instance %s: %d rooms listed, %d joined, %d shown", termsafe.Sanitize(boundedField(o.Instance)), o.Listed, o.Joined, o.Shown)
		if o.Error != "" {
			s += " (list: " + termsafe.Sanitize(boundedField(o.Error)) + ")"
		}
		if o.Unresolved {
			s += " (its key is not known yet: it is pinned by fingerprint only; give its pin a card:, or have that instance make a room with this one)"
		}
		if len(o.Refused) > 0 {
			var why []string
			for _, w := range slices.Sorted(maps.Keys(o.Refused)) {
				why = append(why, fmt.Sprintf("%s %d", termsafe.Sanitize(boundedField(w)), o.Refused[w]))
			}
			s += ", refused: " + strings.Join(why, ", ")
		}
		for _, p := range o.Patterns {
			s += "; " + patternDetail(p)
		}
		parts = append(parts, s)
	}
	byWhy := map[string]uint64{}
	missed := map[string]uint64{}
	for room, m := range resp.Feed {
		for w, n := range m {
			if w == broker.FeedMissed {
				missed[room] = n
				continue
			}
			byWhy[w] += n
		}
	}
	if len(byWhy) > 0 {
		var why []string
		for _, w := range slices.Sorted(maps.Keys(byWhy)) {
			why = append(why, fmt.Sprintf("%s %d", termsafe.Sanitize(boundedField(w)), byWhy[w]))
		}
		parts = append(parts, "rows of other instances not delivered: "+strings.Join(why, ", "))
	}
	if len(missed) > 0 {
		var by []string
		for _, room := range slices.Sorted(maps.Keys(missed)) {
			if len(by) == 10 {
				by = append(by, fmt.Sprintf("and %d more rooms", len(missed)-len(by)))
				break
			}
			by = append(by, fmt.Sprintf("%s: %d", termsafe.Sanitize(boundedField(room)), missed[room]))
		}
		parts = append(parts, "messages missed (gone from the chat server before this instance read them, or held back by it), by room: "+strings.Join(by, ", "))
	}
	if len(parts) == 0 {
		return ""
	}
	return "; " + strings.Join(parts, "; ")
}

// patternDetail is what one pattern of a join.agents matches now. One that
// matches nothing is information: its agents may be spawned later.
func patternDetail(p broker.JoinPatternMatch) string {
	s := fmt.Sprintf("join.agents %s matches %d agents now", termsafe.Sanitize(boundedField(p.Entry)), p.Count)
	var names []string
	for _, a := range p.Agents {
		names = append(names, termsafe.Sanitize(boundedField(a)))
	}
	if more := p.Count - len(names); more > 0 && len(names) > 0 {
		names = append(names, fmt.Sprintf("and %d more", more))
	}
	if len(names) > 0 {
		s += " (" + strings.Join(names, ", ") + ")"
	}
	if p.NoRoom > 0 {
		s += fmt.Sprintf(", %d with no room with that instance yet", p.NoRoom)
		for _, b := range slices.Sorted(maps.Keys(p.Bounds)) {
			s += fmt.Sprintf("; %d at the bound of %s", p.Bounds[b], termsafe.Sanitize(boundedField(b)))
		}
		if p.NextFree != "" {
			s += "; the next deleted room is freed after " + termsafe.Sanitize(boundedField(p.NextFree))
		}
	}
	return s
}

// boundedField cuts a broker-supplied name to 80 bytes for a doctor line.
func boundedField(s string) string {
	if len(s) > 80 {
		return s[:80] + "..."
	}
	return s
}

// agentMsgsLive is what the running broker and remote proxy were started with.
// brokerHash's ok is false when no broker answers.
type agentMsgsLive struct {
	brokerHash   func() (string, bool)
	proxyMatches func(hash string) (running, matches bool)
}

func liveAgentMessages(ctx context.Context, app *config.App, st state.State) agentMsgsLive {
	return agentMsgsLive{
		brokerHash: func() (string, bool) {
			ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			// A redirect is not the broker's answer: never followed.
			client := &http.Client{Timeout: 2 * time.Second,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			er, err := readBrokerIdentity(ctx, client, fmt.Sprintf("http://127.0.0.1:%d", app.EffectiveAdminPort()))
			if err != nil {
				return "", false
			}
			// Another instance's broker says nothing about this one's.
			if ours, err := st.ReadInstanceID(); err != nil || er.InstanceID != ours {
				return "", false
			}
			return er.ConfigHash, true
		},
		proxyMatches: func(hash string) (bool, bool) {
			_, found, alive := state.PIDStatus(st.RemotePID())
			if !found || !alive {
				return false, false
			}
			return true, st.RemoteStampMatches(cli.VersionString(), hash)
		},
	}
}

// checkAgentMessages reports remote.agent_messages. The broker and proxy read
// the config only at start, so while on, the row says when either runs with
// another config or version; while off, only when a process runs with this
// config plus agent messages on.
func checkAgentMessages(app *config.App, st state.State, live agentMsgsLive) checkResult {
	r := agentMessagesRow(app, st)
	if !r.ok {
		return r
	}
	on := app.AgentMessagesOn()
	onApp := *app
	onApp.Remote.AgentMessages.Enabled = true
	var stale []string
	// The broker probe (up to 2 s) runs only when the setting is or could be on.
	if live.brokerHash != nil && (on || onApp.AgentMessagesOn()) {
		if h, ok := live.brokerHash(); ok && (on && h != brokerctl.ConfigHash(app) || !on && onApp.AgentMessagesOn() && h == brokerctl.ConfigHash(&onApp)) {
			stale = append(stale, "broker")
		}
	}
	if live.proxyMatches != nil {
		if on {
			if running, ok := live.proxyMatches(brokerctl.RemoteConfigHash(app, st)); running && !ok {
				stale = append(stale, "remote proxy")
			}
		} else if onApp.AgentMessagesOn() {
			if running, ok := live.proxyMatches(brokerctl.RemoteConfigHash(&onApp, st)); running && ok {
				stale = append(stale, "remote proxy")
			}
		}
	}
	if len(stale) > 0 {
		return warnResult(r.name, r.detail+"; the running "+strings.Join(stale, " and ")+
			" started with another config; agent message settings take effect after `lever init` + `lever apply`",
			"run `lever init`, then `lever apply`")
	}
	return r
}

func agentMessagesRow(app *config.App, st state.State) checkResult {
	const name = "agent messages"
	if !app.AgentMessagesOn() {
		return checkResult{name, true, "off (an agent writes to a contact only after the contact posts)", ""}
	}
	if inside, what, fix := stateInTree(app, st); inside {
		return checkResult{name, false, "on, but " + what + ": there is no web chat", fix}
	}
	var who []string
	for _, u := range app.Remote.AllowedUsers {
		if u.EffectiveTier() == config.TierContact {
			who = append(who, u.Login+" ("+strings.Join(u.Agents, ", ")+")")
		}
	}
	return checkResult{name, true, fmt.Sprintf("on: follow_up_after %s, max_open %d, max_chars %d; contacts: %s; agents need an image with this release's lever-agent (chat_rooms, chat_send, chat_history)",
		shortDuration(app.EffectiveAgentFollowUpAfter()), app.EffectiveAgentMaxOpen(""), app.EffectiveAgentMaxChars(), strings.Join(who, "; ")), ""}
}

func shortDuration(d time.Duration) string {
	if d > 0 && d%time.Hour == 0 {
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return d.String()
}

// checkChatLabels reads remote.labels_file as the proxy does. A bad file only
// warns: it is agent-written and only costs the chat page its labels.
func checkChatLabels(app *config.App) checkResult {
	const name = "chat labels"
	rel := app.Remote.LabelsFile
	if !app.RemoteEnabled() || rel == "" {
		return checkResult{name, true, "not set (the chat page shows no labels)", ""}
	}
	labels, err := remoteproxy.ReadLabels(app.Tree, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return checkResult{name, true, rel + " absent (no labels)", ""}
	}
	if err != nil {
		return warnResult(name, "labels ignored: "+rel+" "+labelFault(err),
			"the manager writes "+rel+" as a JSON object {\"<agent>\": \"<label>\"}: a regular file of at most 16 KiB, reached through no symbolic link")
	}
	known := 0
	for n := range labels {
		if n == app.Name || slices.ContainsFunc(app.Workers, func(w config.Worker) bool { return w.Name == n }) {
			known++
		}
	}
	return checkResult{name, true, fmt.Sprintf("%d label(s) for known agents in %s (%d other name(s) ignored)", known, rel, len(labels)-known), ""}
}

// labelFault names a labels-file fault in fixed words.
func labelFault(err error) string {
	switch {
	case errors.Is(err, fsutil.ErrSymlink):
		return "is reached through a symbolic link"
	case errors.Is(err, fsutil.ErrFileTooLarge):
		return "is larger than 16 KiB"
	case errors.Is(err, fsutil.ErrNotRegularFile):
		return "is not a regular file"
	case errors.Is(err, fsutil.ErrEscapesTree):
		return "is not inside the tree"
	case errors.Is(err, remoteproxy.ErrLabelsShape):
		return "is not a JSON object of strings"
	}
	return "cannot be read: " + firstLine(err.Error())
}

// checkPush reports remote.push. The proxy, or the hub, writes push/status.json at start and
// after each send, so the row shows the last outcome.
func checkPush(app *config.App, st state.State) checkResult {
	const name = "push"
	// Who pushes, and what starts it again.
	proxy, stop, start := "proxy", "stop the proxy", "run `lever apply`"
	restart := start
	if app.IsHub() {
		proxy, stop, start = "hub", "stop the hub's service", "start it again"
		restart = hubRestartFix
	}
	if !app.PushOn() {
		return checkResult{name, true, "off (no service worker, no push routes)", ""}
	}
	if inside, what, fix := stateInTree(app, st); inside {
		return checkResult{name, false, "on, but " + what + ": push stays off (agents could read its key)", fix}
	}
	if th := app.Remote.Push.TestHosts; len(th) > 0 {
		return checkResult{name, false, "on, with remote.push.test_hosts set (" + strings.Join(th, ",") + "): TEST ONLY, the " + proxy + " may push over plain http to loopback",
			"remove remote.push.test_hosts, " + stop + ", unset " + webpush.TestHostsEnv + ", and " + start}
	}
	dir := st.PushDir()
	sum := remoteproxy.ReadPushSummary(dir)
	switch {
	case errors.Is(sum.KeyErr, fs.ErrNotExist):
		return warnResult(name, "on, but no key yet: the "+proxy+" creates "+stateRel(st, dir)+"/vapid.key when it starts", restart)
	case errors.Is(sum.KeyErr, webpush.ErrBadKey):
		return checkResult{name, false, "on, but " + sum.KeyErr.Error() + " (empty after a power loss?); push is off",
			stop + ", remove " + filepath.Join(dir, "vapid.key") + ", and " + start + ": the " + proxy + " creates a new key, and every device must turn notifications on again"}
	case sum.KeyErr != nil:
		return checkResult{name, false, "on, but the push key is unusable: " + sum.KeyErr.Error() + "; push is off", "chmod 600 " + filepath.Join(dir, "vapid.key") + " (or remove it: every device must then turn notifications on again)"}
	case errors.Is(sum.StoreErr, remoteproxy.ErrBadPushStore):
		return checkResult{name, false, "on, but " + sum.StoreErr.Error() + " (empty after a power loss?); push is off",
			stop + ", remove " + filepath.Join(dir, "subscriptions.json") + ", and " + start + ": a device that turned notifications on sends its subscription again when its page loads"}
	case sum.StoreErr != nil:
		return checkResult{name, false, "on, but the subscription store is unusable: " + sum.StoreErr.Error() + "; push is off", "chmod 600 " + filepath.Join(dir, "subscriptions.json") + " (or remove it)"}
	}
	total, per := 0, []string{}
	for _, l := range slices.Sorted(maps.Keys(sum.Subs)) {
		total += sum.Subs[l]
		per = append(per, fmt.Sprintf("%s %d", l, sum.Subs[l]))
	}
	last := "none yet"
	if sum.Last != nil && sum.Last.Result != "started" {
		last = fmt.Sprintf("%s %s (%s)", sum.Last.Result, sum.Last.Host, sum.Last.At.Local().Format("2006-01-02 15:04"))
	}
	detail := fmt.Sprintf("on (subject %s): key present (0600); %d subscription(s)%s; last send: %s; "+
		"the %s connects out to fcm.googleapis.com, *.push.apple.com, updates.push.services.mozilla.com and *.notify.windows.com on 443",
		app.Remote.Push.Subject, total, func() string {
			if len(per) == 0 {
				return ""
			}
			return " (" + strings.Join(per, ", ") + ")"
		}(), last, proxy)
	if sum.Last != nil && sum.Last.TestHosts {
		return checkResult{name, false, detail + "; the running " + proxy + " pushes to test hosts (TEST ONLY)",
			stop + ", unset " + webpush.TestHostsEnv + ", and " + start}
	}
	if sum.Last != nil && sum.Last.Result == "failed" {
		return warnResult(name, detail, "see "+stateRel(st, st.RemoteAudit())+" (decision push-failed)")
	}
	return checkResult{name, true, detail, ""}
}

// warnResult is a passing checkResult that carries a fix, which
// printDoctorReport renders with "!". Doctor's exit status ignores it.
func warnResult(name, detail, fix string) checkResult {
	return checkResult{name, true, detail, fix}
}

func firstOrEmpty(ss []string) string {
	if len(ss) == 0 {
		return ""
	}
	return ss[0]
}

// checkToolBackends verifies every broker tool up front: an external tool must
// listen on its loopback backend, and a supervised tool's command must resolve
// on the supervisor PATH (it would otherwise fail silently at spawn). dir is
// the instance dir, where the supervisor runs every tool, so a relative
// command resolves against it.
func checkToolBackends(tools []config.Tool, dir string, p doctorProbes) checkResult {
	const name = "tool backends"
	var down []string
	probed := 0
	for _, t := range tools {
		if t.Host != "" {
			continue // its service host's own row covers it
		}
		probed++
		if t.External {
			addr := backendHostPort(t.Backend)
			if err := p.dial(addr); err != nil {
				down = append(down, fmt.Sprintf("%s (external, %s)", t.Name, addr))
			}
			continue
		}
		if len(t.Command) > 0 {
			bin := t.Command[0]
			if p, err := config.ResolveToolCommand(bin, dir); err != nil {
				down = append(down, fmt.Sprintf("%s (supervised, %q not on PATH)", t.Name, bin))
			} else if !config.IsExecutableFile(p) {
				down = append(down, fmt.Sprintf("%s (supervised, %q is not an executable file)", t.Name, bin))
			}
		}
	}
	switch {
	case probed == 0:
		return checkResult{name, true, "no tools declared", ""}
	case len(down) > 0:
		return checkResult{name, false, "unreachable: " + strings.Join(down, ", "), "start external server(s) on their loopback backend; for supervised tools, use an absolute command or install it on " + config.ToolSupervisorPATH}
	default:
		return checkResult{name, true, fmt.Sprintf("%d ok", probed), ""}
	}
}

// agentLister reads the agent records: phase and container status.
type agentLister func(ctx context.Context, project string) ([]agentrt.Agent, error)

// exitReader reports the exit code of an agent's container when podman
// lists it exited (podmanrt.Runtime.LastExit).
type exitReader func(ctx context.Context, agent string) (code int, exited bool, err error)

// checkManagerLive reports whether the manager is actually up: a record, a
// running phase (the record and podman agree), and a harness still turning.
// It is the one row that says the agent works, not just the plumbing.
//
// Activity is the agent's own report (its hooks and report_status), with
// its age. Crashed and offline fail. Stalled passes: an idle manager reads
// the same way as a stuck one, so the row names both readings. A list error
// is "not checked", never a pass.
//
// A container that exited is named with its exit code and the fixed hint
// for it (apply.ExitHint); lastExit nil reads none. The code is the
// agent's to forge, so it only picks one of the fixed hints.
func checkManagerLive(ctx context.Context, project, name string, list agentLister, lastExit exitReader, now time.Time) checkResult {
	const check = "manager agent"
	if list == nil {
		return checkResult{check, true, "not checked", ""}
	}
	agents, err := list(ctx, project)
	if err != nil {
		return checkResult{check, true, "not checked (could not list agents): " + firstLine(err.Error()), ""}
	}
	a := agentrt.FindAgent(agents, name)
	if a == nil {
		return checkResult{check, false, fmt.Sprintf("no record for manager %q — nothing is running this instance", name),
			"run `lever up`"}
	}
	if a.Phase == agentrt.PhaseRunning {
		if a.Activity == agentrt.ActivityStalled {
			// An idle manager at its prompt reads stalled too, the normal state
			// of an instance nobody talked to, so it cannot fail the row. The
			// detail says how to tell a stuck turn apart.
			return checkResult{check, true,
				fmt.Sprintf("%q is running (container %s; %s) — idle at its prompt, or a turn that never finished: `lever attach` shows which (a stuck LLM call ends in `Request timed out`; then check the `guest DNS` and credential rows)",
					name, agentrt.ContainerLabel(a.ContainerStatus), activityAge(a, now)), ""}
		}
		if a.Activity == agentrt.ActivityQuotaExhausted {
			return checkResult{check, false,
				fmt.Sprintf("manager %q is running (container %s; %s), but its last turn ended on a rate-limit or quota error from the model provider", name, agentrt.ContainerLabel(a.ContainerStatus), activityAge(a, now)),
				"wait for the provider's limit to reset (`lever attach` shows the error and any retry time), then message the manager to retry; `lever usage` shows recent use"}
		}
		if agentrt.ActivityTurnFailed(a.Activity) {
			// The harness is alive at its prompt, but its last turn ended on a
			// model, API or auth error, and every turn fails the same way until
			// the cause is fixed.
			return checkResult{check, false,
				fmt.Sprintf("manager %q is running (container %s; %s), but its last turn ended on a model, API or auth error — it answers nothing until that is fixed", name, agentrt.ContainerLabel(a.ContainerStatus), activityAge(a, now)),
				"`lever attach` shows the error; check the credential row, and on lima the `guest DNS` row; the next message to the manager retries the turn"}
		}
		if agentrt.ActivityDead(a.Activity) {
			return checkResult{check, false,
				fmt.Sprintf("manager %q has a live container but its harness is %s — it is not completing turns", name, activityAge(a, now)),
				"`lever attach` shows the harness (a stuck LLM call ends in `Request timed out`); on lima check the `guest DNS` row (lever#34), then the credential row; `lever stop` and `lever up` restart the harness"}
		}
		return checkResult{check, true, fmt.Sprintf("%q is running (container %s; %s)", name, agentrt.ContainerLabel(a.ContainerStatus), activityAge(a, now)), ""}
	}
	detail := fmt.Sprintf("manager %q is not live: phase %s", name, agentrt.BoundedQuote(a.Phase))
	if a.ContainerStatus != "" {
		detail += ", container " + agentrt.BoundedQuote(a.ContainerStatus)
	}
	var fix string
	switch a.Phase {
	case agentrt.PhaseSuspended:
		fix = "run `lever up` to resume it on its conversation"
	case agentrt.PhaseStopped:
		fix = stoppedResumeFix
	case agentrt.PhaseError:
		fix = "run `lever up`: it resumes the manager on its conversation (`lever up --fresh` discards it, after a backup)"
		if lastExit != nil {
			if code, exited, err := lastExit(ctx, name); err == nil && exited {
				detail += fmt.Sprintf(" — its container exited with code %d", code)
				if hint := apply.ExitHint(code); hint != "" {
					detail += ": " + hint
				}
			}
		}
	default:
		fix = "run `lever doctor` again in a minute; if it stays so, `lever up`"
	}
	return checkResult{check, false, detail, fix}
}

// stoppedResumeFix: a stopped record's next start is a new claude session.
const stoppedResumeFix = "run `lever up` — a stopped manager starts in a new claude session; the old conversation stays in the agent home: `lever attach`, then `/resume`"

// guestDNSProbeName is a public name that always resolves.
const guestDNSProbeName = "api.anthropic.com"

// checkGuestDNS resolves a public name from inside the guest, through the
// agents' resolver path: a guest without DNS otherwise looks healthy and idle
// while everything an agent fetches itself times out (its model calls go to
// the broker by IP). Closed egress drops DNS by design, so the row
// is informational there. The probe is bounded because a dead resolver makes
// getent wait on systemd-resolved's retries.
func checkGuestDNS(ctx context.Context, closedEgress bool, jr proc.Runner) checkResult {
	const check = "guest DNS"
	if closedEgress {
		return checkResult{check, true, "not checked (closed egress drops DNS by design; agents dial the broker by IP)", ""}
	}
	res, err := jr.Run(ctx, nil, "timeout", "10", "getent", "ahosts", guestDNSProbeName)
	if err == nil && strings.TrimSpace(res.Stdout) != "" {
		return checkResult{check, true, guestDNSProbeName + " resolves in the guest", ""}
	}
	why := "no answer"
	if err != nil {
		why = firstLine(err.Error())
	}
	if res.Code == 124 {
		why = "lookup timed out after 10s"
	}
	return checkResult{check, false,
		fmt.Sprintf("the guest cannot resolve %s (%s) — an agent's model calls still work, through the broker, but whatever it fetches itself (git, packages, web pages) will time out", guestDNSProbeName, why),
		"in the guest, `sudo iptables -L LEVER_EGRESS -v -n` shows which DROP the lookups hit; on lima the resolver path is the LIMADNS DNAT to the host alias, which `lever apply` ACCEPTs in the open posture (lever#34) — re-run `lever apply`, then `lever up`"}
}

// legacyKVMDropInTest is true while a legacy podman drop-in that put /dev/kvm
// in every container is still in the guest.
const legacyKVMDropInTest = `test -e "$HOME/.config/containers/containers.conf.d/20-lever-kvm.conf"`

// checkNestedVirt reports whether nested_virt reached the jail and only the
// manager: on, /dev/kvm in the guest with mode 0666 and in the manager's
// container (only the exit code of `test -c` is read); on or off, no legacy
// drop-in giving every container the device. Off, a Lima manager created while
// it was on still holds the device. Not applicable off Lima.
func checkNestedVirt(ctx context.Context, on, lima bool, jr proc.Runner, managerRef string, probe func(context.Context, string, string) (bool, error)) checkResult {
	const check = "nested virt"
	if !on && !lima {
		return checkResult{check, true, "not applicable (nested_virt off)", ""}
	}
	if on {
		res, err := jr.Run(ctx, nil, "stat", "-c", "%F %a", "/dev/kvm")
		got := strings.TrimSpace(res.Stdout)
		if err != nil || got != "character special file 666" {
			if got == "" {
				got = "missing"
			}
			return checkResult{check, false, "guest /dev/kvm: " + got,
				"`lever apply` installs the rule; if /dev/kvm is missing the VM was created before nested_virt or the host nested module is off: `lever conversation backup`, `lever destroy`, `lever up`, `lever conversation restore`"}
		}
	}
	if res, err := jr.Run(ctx, nil, "sh", "-c", legacyKVMDropInTest); err == nil && res.Code == 0 {
		return checkResult{check, false, "the legacy podman drop-in that gives every container in the guest /dev/kvm (workers too) is present",
			"run `lever apply` (removes it); workers created while it was there keep /dev/kvm until they are recreated"}
	}
	if probe == nil || managerRef == "" {
		if !on {
			return checkResult{check, true, "nested_virt off; manager container not checked", ""}
		}
		return checkResult{check, true, "guest ready; manager container not checked", ""}
	}
	has, err := probe(ctx, managerRef, podmanrt.KVMDevice)
	if err != nil {
		if !on {
			return checkResult{check, true, "nested_virt off; manager container not checked: " + firstLine(err.Error()), ""}
		}
		return checkResult{check, true, "guest ready; manager container not checked: " + firstLine(err.Error()), ""}
	}
	switch {
	case !on && has:
		return checkResult{check, false, "nested_virt is off but the manager still has /dev/kvm (created while it was on)", apply.NestedVirtRecreateFix}
	case !on:
		return checkResult{check, true, "nested_virt off; the manager has no /dev/kvm", ""}
	case !has:
		return checkResult{check, false, "the manager container has no /dev/kvm (created before nested_virt)", apply.NestedVirtRecreateFix}
	}
	return checkResult{check, true, "guest /dev/kvm 0666, manager has /dev/kvm, no legacy drop-in", ""}
}

func activityAge(a *agentrt.Agent, now time.Time) string {
	if a.Activity == "" {
		return "no activity reported"
	}
	// The activity is the agent's own report: only a known label is shown.
	activity := agentrt.ActivityLabel(a.Activity)
	if a.LastActivityEvent.IsZero() {
		return "activity " + activity
	}
	return fmt.Sprintf("activity %s, %s ago", activity, now.Sub(a.LastActivityEvent).Truncate(time.Second))
}

// checkManagerImage compares the image in the manager's record against
// manager.image, under the name agents run it as (imageref.Agent). lever up
// and apply write the config into the record only at the next start, so
// after an edit the version row (which inspects the configured image) reads
// green while a running manager still runs the old one. Podman may qualify
// the ref (docker.io/, localhost/), so refs are compared normalised.
//
// A record on an unqualified name, or with no image, fails, for the manager
// and for a worker: Lever writes every record on the qualified name the
// image is loaded under (imageref.Agent), so such a record is not one Lever
// wrote, and podman could resolve its name against a registry instead of the
// loaded image.
func checkManagerImage(ctx context.Context, project, name, configured string, list agentLister) checkResult {
	const check = "manager image"
	if configured == "" {
		return checkResult{check, false, "manager.image is not set, so lever has no image to start an agent on; it refuses to start the manager or a fresh worker", "set manager.image in " + config.CanonicalName + " (e.g. " + imageref.Registry + "/lever-claude)"}
	}
	if list == nil {
		return checkResult{check, true, "not checked", ""}
	}
	want := imageref.Agent(configured)
	agents, err := list(ctx, project)
	if err != nil {
		return checkResult{check, true, "not checked (could not list agents): " + firstLine(err.Error()), ""}
	}
	var bare []string
	for _, ag := range agents {
		switch {
		case ag.Image == "":
			bare = append(bare, ag.Slug+" (no image)")
		case !imageref.Fixed(ag.Image):
			bare = append(bare, fmt.Sprintf("%s (%s)", ag.Slug, ag.Image))
		}
	}
	bareDetail := ""
	if len(bare) > 0 {
		bareDetail = fmt.Sprintf("%s recorded on an unqualified image name or none, which lever never writes: podman could resolve such a name against a registry instead of the image lever loaded", strings.Join(bare, ", "))
	}
	const bareFix = "recreate them on " + imageref.Registry + "/ names: the manager takes manager.image at its next start (`lever stop && lever up`), a worker with `lever worker recycle NAME` (or `lever worker purge NAME --force`, then `lever worker start NAME`)"
	a := agentrt.FindAgent(agents, name)
	switch {
	case a != nil && a.Image != "" && !jail.SameImageRef(a.Image, want) && !jail.SameImageRef(a.Image, configured):
		detail := fmt.Sprintf("manager %q's record runs %s but manager.image is now %s", name, a.Image, want)
		if bareDetail != "" {
			detail += "; " + bareDetail
		}
		return checkResult{check, false, detail,
			"run `lever stop && lever up`: the manager takes the configured image at its next start, on its conversation"}
	case bareDetail != "":
		return checkResult{check, false, bareDetail, bareFix}
	case a == nil:
		return checkResult{check, true, "not checked (no manager record)", ""}
	}
	return checkResult{check, true, fmt.Sprintf("%q runs %s, as configured", name, a.Image), ""}
}

// networkCheckedAgents is the manager (named after the instance)
// and each declared worker.
func networkCheckedAgents(manager string, workers []string) []string {
	return append([]string{manager}, workers...)
}

type netModeLister func(ctx context.Context, ref string) (string, error)

// checkAgentNetwork finds agent containers not in their own pasta netns
// with lever's drop-in. Only a bare "pasta" mode passes: the drop-in carries
// no loopback mapping, so a container whose mode carries its own options
// ("pasta:--map-host-loopback,..." from a Lever 1.x agent) or that runs
// slirp4netns (podman 4.9's default) can reach the guest's loopback. The mode
// is fixed at create; a stop and an up recreate every container and keep
// the conversations.
func checkAgentNetwork(ctx context.Context, project string, agents []string, list agentLister, modes netModeLister) checkResult {
	const check = "agent network"
	if list == nil || modes == nil {
		return checkResult{check, true, "not checked", ""}
	}
	records, err := list(ctx, project)
	if err != nil {
		return checkResult{check, true, "not checked (could not list agents): " + firstLine(err.Error()), ""}
	}
	var loopback, wrong, unchecked []string
	checked := 0
	for _, name := range agents {
		a := agentrt.FindAgent(records, name)
		if a == nil {
			continue
		}
		ref := a.ContainerID
		if ref == "" {
			ref = jail.ContainerName(projectKey(project), name)
		}
		mode, err := modes(ctx, ref)
		if errors.Is(err, jail.ErrNoContainer) {
			continue
		}
		if err != nil {
			unchecked = append(unchecked, name)
			continue
		}
		checked++
		switch {
		case mode == "pasta":
		case strings.HasPrefix(mode, "pasta:") || strings.HasPrefix(mode, "slirp4netns"):
			loopback = append(loopback, name+" ("+mode+")")
		default:
			wrong = append(wrong, name+" ("+mode+")")
		}
	}
	const fix = "run `lever stop`, then `lever up`: every container is recreated with lever's pasta drop-in, and the conversations are kept"
	switch {
	case len(loopback) > 0:
		return checkResult{check, false,
			fmt.Sprintf("agent %s not on lever's pasta setup: it can reach the guest's loopback", braceList(append(loopback, wrong...))), fix}
	case len(wrong) > 0:
		return checkResult{check, false, fmt.Sprintf("agent %s not in its own pasta netns", braceList(wrong)), fix}
	case len(unchecked) > 0:
		return checkResult{check, true, fmt.Sprintf("could not inspect %s", braceList(unchecked)), ""}
	case checked == 0:
		return checkResult{check, true, "no agent containers to check", ""}
	}
	return checkResult{check, true, fmt.Sprintf("%d agent container(s) run pasta", checked), ""}
}

type mountLister func(ctx context.Context, ref string) ([]string, error)

// workerTicketMount is the worker's read-only enrolment ticket directory (see
// broker.WorkerSpec.TicketDir).
const workerTicketMount = "/run/lever"

// checkWorkerTicketMounts finds worker containers without the /run/lever
// mount: Lever's runtime binds each worker's start directory there at every
// start, and the broker stages a worker's ticket nowhere else (never in the
// tree), so such a container's next enrolment cannot find one. The fix is a
// purge and a re-dispatch. The container is found by the id the runtime
// reports or else by its name. A listing or inspect failure is "not
// checked", never a pass.
func checkWorkerTicketMounts(ctx context.Context, project string, workers []string, list agentLister, mounts mountLister) checkResult {
	const check = "worker ticket mounts"
	if len(workers) == 0 {
		return checkResult{check, true, "no workers declared", ""}
	}
	if list == nil || mounts == nil {
		return checkResult{check, true, "not checked", ""}
	}
	agents, err := list(ctx, project)
	if err != nil {
		return checkResult{check, true, "not checked (could not list agents): " + firstLine(err.Error()), ""}
	}
	var stale, unchecked []string
	checked := 0
	for _, name := range workers {
		a := agentrt.FindAgent(agents, name)
		if a == nil {
			continue
		}
		ref := a.ContainerID
		if ref == "" {
			ref = jail.ContainerName(projectKey(project), name)
		}
		targets, err := mounts(ctx, ref)
		if errors.Is(err, jail.ErrNoContainer) {
			continue
		}
		if err != nil {
			unchecked = append(unchecked, name)
			continue
		}
		checked++
		if !slices.Contains(targets, workerTicketMount) {
			stale = append(stale, name)
		}
	}
	if len(stale) > 0 {
		return checkResult{check, false,
			fmt.Sprintf("worker %s runs in a container without the %s mount, which lever's runtime gives every worker it starts: its next enrolment cannot find a ticket",
				braceList(stale), workerTicketMount),
			fmt.Sprintf("run `lever worker purge %s --force`, then dispatch it again from the manager (its work product in the tree is kept)", braceList(stale))}
	}
	if len(unchecked) > 0 {
		return checkResult{check, true, fmt.Sprintf("not checked for worker %s (could not inspect its container)", braceList(unchecked)), ""}
	}
	if checked == 0 {
		return checkResult{check, true, "no worker container to inspect", ""}
	}
	return checkResult{check, true, fmt.Sprintf("%d worker container(s) mount %s", checked, workerTicketMount), ""}
}

type recordVolumeReader func(ctx context.Context, project, agent string) ([]jail.Mount, error)

type mountInspector func(ctx context.Context, ref string) ([]jail.Mount, error)

// checkManagerReadOnly verifies that the manager container holds every mount
// of its manager.read_only plan (apply.ManagerTreeMountGaps): each entry
// read-only in place; each pin (an entry's ancestors, every worker dir and its
// ancestors) a mount point, which cannot be renamed away; each from the same
// directory of the in-jail tree. The record takes the plan at each start, so
// a new entry is mounted from the manager's next start.
//
// The inspect is not enough: when the host replaces a protected directory
// after the create, podman still lists the read-only mount while container
// writes land in the new directory. So a running container's plan is also
// checked live from the guest side (apply.LiveTreeMountGaps: the kernel's
// mountinfo and each mount's device and inode, never a program inside the
// container, which the agent controls). A check that cannot run, or a stopped
// container, warns, never passes. A first process in a namespace made inside
// the container fails the row.
func checkManagerReadOnly(ctx context.Context, project, name string, want []config.TreeMount, list agentLister, inspect mountInspector, live liveMountChecker) checkResult {
	const check = "manager read-only paths"
	notChecked := func(detail string) checkResult {
		if len(want) == 0 {
			detail = "none configured"
		}
		return checkResult{check, true, detail, ""}
	}
	if list == nil || inspect == nil {
		return notChecked("not checked")
	}
	agents, err := list(ctx, project)
	if err != nil {
		return notChecked("not checked (could not list agents): " + firstLine(err.Error()))
	}
	a := agentrt.FindAgent(agents, name)
	if a == nil {
		return notChecked("not checked (no manager record)")
	}
	ref := a.ContainerID
	if ref == "" {
		ref = jail.ContainerName(projectKey(project), name)
	}
	if len(want) == 0 {
		return checkResult{check, true, "none configured", ""}
	}
	mounts, err := inspect(ctx, ref)
	if err != nil {
		if errors.Is(err, jail.ErrNoContainer) {
			return notChecked("not checked (no manager container)")
		}
		return notChecked("not checked (could not inspect the manager container): " + firstLine(err.Error()))
	}
	return managerReadOnlyGaps(ctx, check, project, name, ref, a.ContainerStatus, want, mounts, live)
}

// managerReadOnlyGaps is checkManagerReadOnly's half for the current plan.
func managerReadOnlyGaps(ctx context.Context, check, project, name, ref, containerStatus string, want []config.TreeMount, mounts []jail.Mount, live liveMountChecker) checkResult {
	gaps := apply.ManagerTreeMountGaps(project, want, mounts)
	if gaps.Empty() {
		if !agentrt.ContainerLive(containerStatus) {
			return warnResult(check, "the mounts are listed, but the live check did not run (the manager container is not running), so a protected directory replaced on the host would go unnoticed",
				"bring the manager up (`lever up`) and re-run doctor")
		}
		if live == nil {
			// A warning row needs a fix to print as "!", never as a pass.
			return warnResult(check, "the mounts are listed, but the live check is not wired, so a protected directory replaced on the host would go unnoticed",
				"this is a lever wiring gap; report it")
		}
		lg, err := apply.LiveTreeMountGaps(ctx, apply.LiveMountChecker(live), project, ref, want)
		switch {
		case errors.Is(err, jail.ErrForeignNamespace):
			return checkResult{check, false, fmt.Sprintf("manager %q: %v", name, err),
				"something in the container moved its first process there to show lever a staged view of its mounts: treat the manager as compromised; back up what you need, then recreate it (`lever up --fresh`)"}
		case err != nil:
			return warnResult(check, "the mounts are listed, but the live check could not run ("+firstLine(err.Error())+"), so protection is not confirmed",
				"re-run doctor once the manager container is up")
		}
		gaps = lg
	}
	if !gaps.Empty() {
		return checkResult{check, false, fmt.Sprintf("manager %q: %s", name, gaps), apply.ManagerTreeMountsFix(gaps)}
	}
	entries, pins := 0, 0
	for _, w := range want {
		if w.ReadOnly {
			entries++
		} else {
			pins++
		}
	}
	return checkResult{check, true, fmt.Sprintf("%d path(s) read-only in %q, %d pin(s) mounted (checked live from the guest: each a mount point over the host's directory)", entries, name, pins), ""}
}

// checkWorkerTreeBootstraps finds a bootstrap.json under a worker's own tree.
// lever stages a worker's ticket only in the guest runtime directory, mounted
// read-only at /run/lever in that worker alone; a copy in the tree was left
// behind or written by an agent, is readable by the manager, and can mislead a
// worker-side `lever-manager` that reads the wrong path. dirs maps a worker to
// its host directory.
func checkWorkerTreeBootstraps(tree string, dirs map[string]string) checkResult {
	const check = "worker tree bootstraps"
	if len(dirs) == 0 {
		return checkResult{check, true, "no workers declared", ""}
	}
	var found, paths, linked []string
	for name, dir := range dirs {
		p := filepath.Join(dir, ".lever", "bootstrap.json")
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		found = append(found, name)
		// The tree is agent-writable. A path through a symlink names a file elsewhere,
		// so no `rm` line is printed for it: pasting one could delete the link's
		// target, which can be the manager's own bootstrap.
		if real, err := filepath.EvalSymlinks(p); err != nil || real != underRealTree(tree, p) {
			linked = append(linked, name)
			continue
		}
		paths = append(paths, shellQuote(p))
	}
	if len(found) == 0 {
		return checkResult{check, true, "no bootstrap.json under a worker tree", ""}
	}
	slices.Sort(found)
	slices.Sort(paths)
	slices.Sort(linked)
	detail := fmt.Sprintf("worker %s has a bootstrap.json in its own tree: a worker's ticket belongs only in its read-only %s mount, never in the agent-writable tree",
		braceList(found), workerTicketMount)
	var fix []string
	if len(paths) > 0 {
		fix = append(fix, "look first (`ls -la` on its `.lever` directory: the tree is agent-writable and can change after this check), then delete it: rm -- "+strings.Join(paths, " "))
	}
	if len(linked) > 0 {
		detail += fmt.Sprintf("; for worker %s the path goes through a symbolic link, so it names a file outside that worker's tree", braceList(linked))
		fix = append(fix, fmt.Sprintf("for worker %s do NOT delete through the path: look at the `.lever` entry (and the worker directory) with `ls -la`, and remove the link itself", braceList(linked)))
	}
	return checkResult{check, false, detail, strings.Join(fix, "; ")}
}

// shellQuote quotes s for a POSIX shell: single quotes, with each single
// quote in s written as '\”. Nothing is expanded inside single quotes, so a
// pasted line cannot run a `$(…)` or a backtick that a path contains.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// underRealTree is where p would be if nothing below the tree were a symlink.
// The tree root is the mount point and not an agent's to replace; everything
// below it is agent-writable. A tree behind a host link (/tmp on macOS) does
// not count.
func underRealTree(tree, p string) string {
	real, err := filepath.EvalSymlinks(tree)
	if err != nil {
		return ""
	}
	rest, err := filepath.Rel(tree, p)
	if err != nil || strings.HasPrefix(rest, "..") {
		return ""
	}
	return filepath.Join(real, rest)
}

// checkRecyclableWorkers names the workers the manager may discard and start
// fresh (`lever-manager agent recycle`). Informational: it shows a power the
// config hands the manager.
func checkRecyclableWorkers(workers []config.Worker) checkResult {
	const check = "worker recycle"
	if len(workers) == 0 {
		return checkResult{check, true, "no workers declared", ""}
	}
	var names []string
	for _, w := range workers {
		if w.Recyclable {
			names = append(names, w.Name)
		}
	}
	if len(names) == 0 {
		return checkResult{check, true, "no worker is recyclable (only `lever worker purge` discards a worker record)", ""}
	}
	slices.Sort(names)
	return checkResult{check, true, fmt.Sprintf("worker %s recyclable: the manager may discard the record (its conversation, never its workspace) and start it fresh with `lever-manager agent recycle`", braceList(names)), ""}
}

func braceList(names []string) string {
	if len(names) == 1 {
		return names[0]
	}
	return "{" + strings.Join(names, ",") + "}"
}

// backendHostPort reduces "[scheme://]host:port[/path]" to host:port. A
// supervised tool's backend may carry a scheme.
func backendHostPort(backend string) string {
	if i := strings.Index(backend, "://"); i >= 0 {
		backend = backend[i+3:]
	}
	if i := strings.IndexByte(backend, '/'); i >= 0 {
		return backend[:i]
	}
	return backend
}

// checkModelCredential verifies the file the broker pays for every agent's
// model calls with. The detail reports size and mode only, never contents.
func checkModelCredential(apiKeyFile, oauthTokenFile string, oldToken func() ([]string, error)) checkResult {
	const name = "model credential"
	path, mint := apiKeyFile, "write the Console key into it, then chmod 600 it"
	read := func(p string) error { _, err := state.ReadRequiredSecret(p, "api_key_file"); return err }
	if oauthTokenFile != "" {
		path, mint = oauthTokenFile, "mint a token with `claude setup-token`, write it alone into the file, then chmod 600 it"
		read = func(p string) error { _, err := broker.ReadOAuthToken(p); return err }
	}
	fi, err := os.Stat(path)
	switch {
	case err != nil:
		return checkResult{name, false, path + " is missing", mint}
	case fi.Size() == 0:
		return checkResult{name, false, path + " is empty", mint}
	case fi.Mode().Perm() != 0o600:
		return checkResult{name, false, fmt.Sprintf("%s has mode %04o; the broker takes only 0600", path, fi.Mode().Perm()), "chmod 600 " + path}
	}
	if err := read(path); err != nil {
		return checkResult{name, false, err.Error(), mint}
	}
	detail := fmt.Sprintf("%s (%d bytes, mode %04o; only the broker reads it)", path, fi.Size(), fi.Mode().Perm())
	switch old, err := oldToken(); {
	case err != nil:
		detail += "; not checked for containers with an older lever's token: " + firstLine(err.Error())
	case len(old) > 0:
		return warnResult(name, detail+"; made by an older lever and still holding the subscription token: "+strings.Join(old, ", "),
			"start each one again (`lever stop && lever up` for the manager, `lever worker suspend NAME` then `resume` for another agent)")
	}
	return checkResult{name, true, detail, ""}
}

// checkMcpJsonInTree flags any .mcp.json under the host tree: Claude loads it
// as project scope in every jailed agent, where its endpoints collide with the
// brokered user-scope tools lever-agent registers. Unreadable directories are
// skipped.
func checkMcpJsonInTree(tree string) checkResult {
	const name = "no stray .mcp.json in tree"
	var found []string
	_ = filepath.WalkDir(tree, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.IsDir() && d.Name() == ".mcp.json" {
			found = append(found, path)
		}
		return nil
	})
	if len(found) > 0 {
		return checkResult{name, false, "found: " + strings.Join(found, ", "),
			"remove it — brokered MCP tools are registered at user scope by lever-agent; a .mcp.json in the tree re-adds ambient project-scope endpoints and conflicts"}
	}
	return checkResult{name, true, "none in tree", ""}
}

// checkOperatorSkills verifies the framework skills from `lever init` are
// present, current and unmodified (or adopted via `lever init --adopt`) and
// referenced from the tree-root CLAUDE.md, in read-only check mode. The
// scaffolds live in the agent-writable tree, so drift past an adopted baseline
// is the tamper signal and is called out separately.
func checkOperatorSkills(app *config.App, stateDir state.State) checkResult {
	const name = "operator skills"
	results, err := syncSkills(app, stateDir, false, true)
	if err != nil {
		return checkResult{name, false, "could not inspect skill scaffolds: " + err.Error(), "run `lever init`"}
	}
	blockAct, err := ensureClaudeMDBlock(app.Tree, stateDir, false, true)
	if err != nil {
		return checkResult{name, false, "could not inspect CLAUDE.md: " + err.Error(), "run `lever init`"}
	}
	if skillsUpToDate(results, blockAct) {
		// An adoption pins the file to the baseline it was adopted at, so an instance
		// could upgrade past a security-relevant skill change while doctor reports
		// healthy. Version drift on an adopted file therefore fails: visibility only,
		// never an auto-overwrite.
		var lagging []string
		for _, r := range results {
			if r.Action == skillAdopted && r.AdoptedVersion != cli.Version {
				v := r.AdoptedVersion
				if v == "" {
					v = "unknown"
				}
				lagging = append(lagging, fmt.Sprintf("%s (baseline %s)", r.RelPath, v))
			}
		}
		if len(lagging) > 0 {
			return checkResult{name, false,
				fmt.Sprintf("adopted skill baseline lags framework %s: %s — missing framework guidance added since adoption", cli.Version, strings.Join(lagging, "; ")),
				"review the drift vs the current scaffold, merge what you want to keep, set `lever-version: " + cli.Version + "` in the file's frontmatter (your attestation of the baseline reviewed against), then re-bless with `lever init --adopt` — or reclaim the framework version with `lever init --force`"}
		}
		nAdopted := 0
		for _, r := range results {
			if r.Action == skillAdopted {
				nAdopted++
			}
		}
		if nAdopted > 0 || blockAct == skillAdopted {
			blockDesc := "block present"
			if blockAct == skillAdopted {
				blockDesc = "adopted as custom"
			}
			return checkResult{name, true, fmt.Sprintf("%d scaffold(s) OK (%d adopted as custom), CLAUDE.md %s", len(results), nAdopted, blockDesc), ""}
		}
		return checkResult{name, true, fmt.Sprintf("%d scaffold(s) current (lever-operator + workers), CLAUDE.md block present", len(results)), ""}
	}
	adopted, err := loadAdoptedState(stateDir)
	if err != nil { // syncSkills already parsed it, so this is unreachable
		return checkResult{name, false, "could not inspect adopted baselines: " + err.Error(), "run `lever init --adopt`"}
	}
	var bad []string
	modified, adoptDrift := false, false
	for _, r := range results {
		if r.Action == skillUnchanged || r.Action == skillAdopted {
			continue
		}
		label := string(r.Action)
		if r.Action == skillSkipped {
			if _, ok := adopted[r.RelPath]; ok {
				label = "modified since adoption"
				adoptDrift = true
			} else {
				modified = true
			}
		}
		bad = append(bad, fmt.Sprintf("%s: %s", r.RelPath, label))
	}
	if blockAct != skillUnchanged && blockAct != skillAdopted {
		label := string(blockAct)
		if blockAct == skillSkipped { // only reachable via an adoption record
			label = "modified since adoption"
			adoptDrift = true
		}
		bad = append(bad, fmt.Sprintf("CLAUDE.md lever:skills block: %s", label))
	}
	fix := "run `lever init`"
	switch {
	case adoptDrift:
		fix = "changed since you adopted it — review the diff (an agent can edit files in the tree), then re-adopt with `lever init --adopt` or restore with `lever init --force`"
	case modified:
		fix = "locally-modified scaffold(s): if the edits are yours, accept them as your baseline with `lever init --adopt` (drift past it still fails this check); otherwise restore with `lever init --force`"
	}
	return checkResult{name, false, strings.Join(bad, "; "), fix}
}

// checkDirectives verifies the operator-directive channel when configured
// (operator.allowed_signers; unset passes). Three things break it without a
// config error: no usable allowed_signers key, ssh-keygen missing from PATH
// (opsig uses it), and, with the broker up, a missing directive socket.
func checkDirectives(app *config.App, st state.State) checkResult {
	const name = "operator directives"
	if !app.DirectivesEnabled() {
		return checkResult{name, true, "not configured (operator.allowed_signers unset)", ""}
	}
	path := app.OperatorAllowedSignersPath()
	genHint := fmt.Sprintf("generate a key with `ssh-keygen -t ed25519 -f <keyfile>`, then add a line `%s <type> <keydata>` (from <keyfile>.pub) to %s", app.OperatorPrincipal(), path)
	data, err := os.ReadFile(path)
	if err != nil {
		return checkResult{name, false, fmt.Sprintf("allowed_signers %s: %s", path, err), genHint}
	}
	n := countKeyLines(data)
	if n == 0 {
		return checkResult{name, false, fmt.Sprintf("allowed_signers %s has no key lines", path), genHint}
	}
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		return checkResult{name, false, "ssh-keygen not found on PATH (directive signing/verification shells out to it)",
			"install the OpenSSH client tools so `ssh-keygen` resolves on PATH"}
	}
	_, found, alive := state.PIDStatus(st.PID())
	if !found || !alive {
		return checkResult{name, true, fmt.Sprintf("allowed_signers: %d key(s); broker not running (socket check skipped)", n), ""}
	}
	if _, err := os.Stat(st.DirectiveSock()); err != nil {
		return checkResult{name, false, fmt.Sprintf("allowed_signers: %d key(s); broker is running but the directive socket %s is absent", n, st.DirectiveSock()),
			"restart the broker (`lever apply` or `lever up`) so it (re)creates the directive socket"}
	}
	return checkResult{name, true, fmt.Sprintf("allowed_signers: %d key(s); socket present", n), ""}
}

// countKeyLines counts "principal keytype keydata" lines, ignoring blanks and
// #-comments. It is only an "at least one key" signal; ssh-keygen is the source
// of truth when verifying.
func countKeyLines(data []byte) int {
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		n++
	}
	return n
}

// certRejectWindow is how recent a broker rejection of an expired leaf must be
// to count as active: wider than the agent's handshake-retry cadence, narrow
// enough that the row clears once a re-enrol heals the leaf.
const certRejectWindow = 15 * time.Minute

// brokerLogTailBytes caps how much of broker.out.log is read, from the end.
const brokerLogTailBytes = 64 << 10

// checkAgentCert reports whether the broker is currently rejecting an agent's
// mTLS leaf as expired. A leaf that lapsed while the instance was down shows
// only as a TLS handshake error in the broker's log (the CA stays valid), so
// this scans the log rather than any cert file.
func checkAgentCert(st state.State, now time.Time) checkResult {
	const name = "agent certificate"
	latest, found, err := scanBrokerLogCertExpiry(st.OutLog())
	switch {
	case err != nil:
		return checkResult{name, true, "no broker log to scan", ""}
	case !found:
		return checkResult{name, true, "no expired-leaf rejections in the broker log", ""}
	case now.Sub(latest) <= certRejectWindow:
		// A rejection logged before the current broker started describes the outage
		// the restart remedied.
		if start, ok := brokerStartTime(st.PID()); ok && latest.Before(start) {
			return checkResult{name, true,
				fmt.Sprintf("last expired-leaf rejection at %s predates the current broker (started %s) — healed by restart",
					latest.Format("2006-01-02 15:04:05"), start.Format("2006-01-02 15:04:05")), ""}
		}
		return checkResult{name, false,
			fmt.Sprintf("broker is rejecting an agent's mTLS leaf as expired (last at %s) — brokered tools are down", latest.Format("2006-01-02 15:04:05")),
			"run `lever up`: it stages a fresh enrolment ticket so the agent renews its expired leaf on boot (no teardown needed). If it persists, `lever destroy && lever up`"}
	default:
		return checkResult{name, true,
			fmt.Sprintf("last expired-leaf rejection at %s (stale, not currently failing)", latest.Format("2006-01-02 15:04:05")), ""}
	}
}

// brokerStartTime is the pid file's mtime (written once, after the listeners
// bind); ok=false without a pid file.
func brokerStartTime(pidPath string) (time.Time, bool) {
	fi, err := os.Stat(pidPath)
	if err != nil {
		return time.Time{}, false
	}
	return fi.ModTime(), true
}

// scanBrokerLogCertExpiry returns the time of the latest expired or bad
// certificate handshake error in the broker log's tail, from lever's daemon
// log lines ("time=<RFC3339, UTC> ...").
func scanBrokerLogCertExpiry(path string) (time.Time, bool, error) {
	data, err := readFileTail(path, brokerLogTailBytes)
	if err != nil {
		return time.Time{}, false, err
	}
	var latest time.Time
	found := false
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.Contains(line, "certificate has expired") && !strings.Contains(line, "tls: bad certificate") {
			continue
		}
		ts, ok := brokerLogLineTime(line)
		if !ok {
			continue
		}
		if !found || ts.After(latest) {
			latest, found = ts, true
		}
	}
	return latest, found, nil
}

func brokerLogLineTime(line string) (time.Time, bool) {
	if rest, ok := strings.CutPrefix(line, "time="); ok {
		if i := strings.IndexByte(rest, ' '); i > 0 {
			rest = rest[:i]
		}
		ts, err := time.Parse(logging.TimeFormat, rest)
		return ts, err == nil
	}
	return time.Time{}, false
}

// Labels image/lever-claude/Dockerfile bakes from build args: the pinned Claude
// Code version and the lever version the in-jail binaries were built from.
const (
	claudeVersionLabel = "claude_code_version"
	leverVersionLabel  = "lever_version"
)

// imageLabelProbe reads one label via `docker image inspect`; "" when absent.
func imageLabelProbe(r proc.Runner, imageRef, label string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := r.Run(ctx, nil, "docker", "image", "inspect",
		"--format", `{{index .Config.Labels "`+label+`"}}`, imageRef)
	if err != nil {
		if msg := strings.TrimSpace(res.Stderr + res.Stdout); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	v := strings.TrimSpace(res.Stdout)
	if v == "<no value>" { // label absent
		v = ""
	}
	return v, nil
}

// checkClaudeVersion reports the Claude Code version label of the manager
// image, from the image_tar archive or host docker. A missing label is
// informational; an inspect error (image not loaded, tar unreadable or
// mistagged) is a fault.
func checkClaudeVersion(imageRef, tarPath string, p doctorProbes) checkResult {
	const name = "agent claude version"
	source := imageRef
	var v string
	var err error
	if tarPath != "" {
		source = imageRef + " (from " + tarPath + ")"
		v, err = p.claudeVersionTar(tarPath, imageRef)
	} else {
		v, err = p.claudeVersion(imageRef)
	}
	if err != nil {
		return checkResult{name, false, "could not inspect image " + source + ": " + err.Error(),
			"build/load the agent image (`lever apply`) before this check can read its baked version"}
	}
	if v == "" {
		return checkResult{name, true, "no claude_code_version label on " + source + " (pre-label image; rebuild to record it)", ""}
	}
	return checkResult{name, true, "baked " + v + " in " + source + " (a running manager keeps its image until its next start: `lever stop && lever up`; the manager image row compares the two)", ""}
}

// checkLeverVersion compares the in-jail code baked into the manager image with
// this binary's; the image tag names only the arch.
//
// The lever_jail_abi label (internal/jailabi) decides when present: equal to
// hostABI passes (a release difference is shown, since a release that changed
// no in-jail code needs no rebuild); different fails. Without it the
// lever_version label is compared to host, the release; hostFull is what
// `lever version` prints. Releases are compared, not commits. A missing
// lever_version label or an unreadable image is informational: the
// claude-version row already fails on the latter.
func checkLeverVersion(imageRef, tarPath, host, hostFull string, hostABI int, p doctorProbes) checkResult {
	const name = "agent lever version"
	const rebuildFix = "rebuild the agent image from this lever's source (`make lever-image LEVER_IMAGE_FORCE=1`, then any instance image built FROM it), " +
		"then `lever apply`; a running manager keeps its image until its next start (`lever stop && lever up`)"
	source := imageRef
	var v, abi string
	var err error
	if tarPath != "" {
		source = imageRef + " (from " + tarPath + ")"
		v, err = p.leverVersionTar(tarPath, imageRef)
		if err == nil && p.jailABITar != nil {
			abi, err = p.jailABITar(tarPath, imageRef)
		}
	} else {
		v, err = p.leverVersion(imageRef)
		if err == nil && p.jailABI != nil {
			abi, err = p.jailABI(imageRef)
		}
	}
	if err != nil {
		return checkResult{name, true, "not checked (could not inspect image " + source + "): " + firstLine(err.Error()), ""}
	}
	v, abi = strings.TrimSpace(v), strings.TrimSpace(abi)
	if abi != "" {
		built := ""
		if v != "" {
			built = ", built from lever " + v
		}
		want := strconv.Itoa(hostABI)
		if abi != want {
			return checkResult{name, false,
				fmt.Sprintf("%s carries jail ABI %s%s but the host lever (%s) has jail ABI %s — its in-jail binaries (lever-agent, lever-manager) do not match this lever", source, abi, built, hostFull, want),
				rebuildFix}
		}
		release := ""
		switch {
		case v == hostFull:
			release = " (the same build as the host)"
		case v != "":
			release = "; host lever is " + hostFull + " (info: the in-jail code is the same, so no rebuild is needed)"
		}
		return checkResult{name, true, fmt.Sprintf("%s carries jail ABI %s%s, the same as the host lever%s", source, abi, built, release), ""}
	}
	if v == "" {
		return checkResult{name, true, "not checked: no " + leverVersionLabel + " label on " + source +
			" — the image predates the label (or was not built by `make lever-image`); rebuild it so this row can compare it with the host lever", ""}
	}
	if release := strings.Fields(v)[0]; release != host {
		return checkResult{name, false,
			fmt.Sprintf("%s carries lever %s but the host lever is %s — its in-jail binaries (lever-agent, lever-manager) were built from another release (the image has no %s label, so the release is compared)", source, v, hostFull, jailabi.Label),
			rebuildFix}
	}
	if v == hostFull {
		return checkResult{name, true, fmt.Sprintf("%s carries lever %s, the same as the host", source, v), ""}
	}
	return checkResult{name, true,
		fmt.Sprintf("%s carries lever %s, host lever is %s — same release %s (the release is compared, not the commit)", source, v, hostFull, host), ""}
}

// checkMemoryBudget reports the memory budget the broker admits running
// agents by. It never fails: the config check refuses an agent that could
// never fit.
func checkMemoryBudget(app *config.App, vm *backend.VMSize) checkResult {
	const name = "memory budget"
	var vmBytes int64
	if vm != nil {
		vmBytes = vm.MemoryBytes
	}
	n, ok := app.MemoryBudgetBytesFor(vmBytes)
	if !ok {
		return checkResult{name, true, "none (memory is unset): agents are not admitted by their memory limits", ""}
	}
	from := "broker.memory_budget"
	if app.Broker.MemoryBudget == "" {
		if vmBytes > 0 {
			from = "the VM's memory " + fmtBytes(vmBytes) + " less the manager's limit and 1GiB for the guest"
		} else {
			from = "memory " + app.Memory + " less the manager's limit and 1GiB for the guest"
		}
	}
	detail := fmt.Sprintf("%s for running agents (%s)", fmtBytes(n), from)
	// What every worker and every template's max_running at its largest
	// size would take: more than the budget is fine, the budget refuses
	// the start that does not fit.
	var all int64
	for _, g := range app.Workers {
		all += config.AgentMemoryBytes(g.Resources)
	}
	for _, t := range app.Templates {
		if sz := t.Sizes(); len(sz) > 0 {
			all += sz[len(sz)-1].Bytes * int64(t.MaxRunning)
		}
	}
	if all > n {
		detail += fmt.Sprintf("; all workers and template instances at their largest size would need %s, so some starts will be refused while others run", fmtBytes(all))
	}
	return checkResult{name, true, detail, ""}
}

// readVMSize is the size the backend holds for the machine: nil with no error
// where the backend has no create-time size (OrbStack).
func readVMSize(ctx context.Context, b backend.Backend) (*backend.VMSize, error) {
	s, ok := b.(backend.VMSizer)
	if !ok {
		return nil, nil
	}
	v, err := s.VMSize(ctx)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// checkVMSize shows the VM's real cpus and memory beside the config's. Lima
// applies them only when it creates the VM, so a changed value fails with the
// recreate sequence. A VM that cannot be read is not a failure of this row.
func checkVMSize(app *config.App, vm *backend.VMSize, vmErr error) checkResult {
	const name = "VM size"
	if vmErr != nil {
		return checkResult{name, true, "not checked: the VM's size could not be read (" + firstLine(vmErr.Error()) + ")", ""}
	}
	if vm == nil {
		return checkResult{name, true, "not applicable on this backend (the VM's size is set in its own settings)", ""}
	}
	var diffs []string
	if app.Memory != "" {
		if want, ok := config.SizeBytes(app.Memory); ok && want != vm.MemoryBytes {
			diffs = append(diffs, fmt.Sprintf("memory is %s in lever.yaml but the VM has %s", fmtBytes(want), fmtBytes(vm.MemoryBytes)))
		}
	}
	if app.CPUs != 0 && app.CPUs != vm.CPUs {
		diffs = append(diffs, fmt.Sprintf("cpus is %d in lever.yaml but the VM has %d", app.CPUs, vm.CPUs))
	}
	if len(diffs) > 0 {
		return checkResult{name, false,
			strings.Join(diffs, "; ") + ": Lima applies them only when it creates the VM",
			"recreate the VM: `lever conversation backup`, `lever destroy`, `lever up`, then `lever conversation restore`"}
	}
	cfg := "memory and cpus unset in lever.yaml"
	if app.Memory != "" || app.CPUs != 0 {
		cfg = "the same as lever.yaml"
	}
	return checkResult{name, true, fmt.Sprintf("VM has %s memory and %d cpus (%s)", fmtBytes(vm.MemoryBytes), vm.CPUs, cfg), ""}
}

// chatChildRuns reports an instance or hub that runs the chat server child:
// local chat, or a hub with chat.serve. An instance on another's central
// server runs none.
func chatChildRuns(app *config.App) bool { return app.ServesChat() || !app.Chat.Central() }

// checkChatSandbox reports what confines the chat server child on this
// host: Landlock (the store only) and its network
// rule, the seccomp filter, or nothing, and what the child does without
// them (mode). support is what this lever and kernel give; last is what the
// running child reported (brokerctl.ChatChildState.Sandbox), "" when none
// runs. The child requires its sandbox where support has one, and serves
// without it elsewhere, which this row warns of for as long as it lasts:
// mode follows support (brokerctl.ChatSandboxMode), so a missing sandbox
// never turns chat off.
func checkChatSandbox(app *config.App, support chatserver.SandboxStatus, mode chatserver.SandboxMode, last string) checkResult {
	const name = "chat sandbox"
	if !chatChildRuns(app) {
		return checkResult{}
	}
	detail := support.String() + " (mode " + string(mode) + ")"
	if last != "" {
		detail += "; the running child says: " + termsafe.Sanitize(last)
	}
	switch {
	case last != "" && last != support.String():
		return warnResult(name, detail+": the running chat server child does not have what this lever and kernel give: "+
			"the broker runs from another build of lever, or a sandbox layer failed in the child",
			"restart the broker with this lever (lever stop, then lever up; a hub: restart lever hub serve), then read chat/chat.log in the state directory")
	case !support.Enforced():
		fix := ""
		if runtime.GOOS == "linux" {
			fix = "run lever on a Linux kernel with Landlock (5.13 or later, enabled in the lsm= boot list), from a release build " +
				"or one built with CGO_ENABLED=0 (make install does), then restart the broker"
		}
		return warnResult(name, detail+": the chat server child runs WITHOUT its sandbox: nothing confines it, and a fault in it can reach "+
			"the instance key through the identity file or the broker, which run as the same user", fix)
	case !support.Sockets:
		return warnResult(name, detail+": without the seccomp filter the broker binds the chat listeners again at each restart", "")
	}
	return checkResult{name, true, detail, ""}
}

// checkChatChild reports the chat server child as its supervisor last
// wrote it (brokerctl.ReadChatChildState): up with its process, or why it
// is down. alive says whether a process id still runs. Up needs both the
// child and its supervisor alive: a child whose broker is gone, or a
// process id the system gave to another process after both ended, is not
// a running chat server.
func checkChatChild(app *config.App, st state.State, alive func(pid int) bool) checkResult {
	const name = "chat server child"
	if !chatChildRuns(app) {
		return checkResult{}
	}
	s, err := brokerctl.ReadChatChildState(st)
	logs := "read " + stateRel(st, st.ChatLog()) + " and " + stateRel(st, st.Log())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return checkResult{name, true, "not started yet (the broker starts it)", ""}
	case err != nil:
		return checkResult{name, false, "cannot read its status: " + termsafe.Sanitize(boundedField(err.Error())),
			"remove " + st.ChatChildStatus() + " and restart the broker (lever stop, then lever up; a hub: restart lever hub serve)"}
	case s.Up && (!alive(s.Parent) || !alive(s.PID)):
		return warnResult(name, fmt.Sprintf("last seen up as process %d under process %d, and one of them is gone: the broker stopped without a word", s.PID, s.Parent),
			"start the broker again (lever up, or the hub's service)")
	case s.Up:
		return checkResult{name, true, fmt.Sprintf("up: process %d, %d start(s), since %s", s.PID, s.Starts, s.At.Format("2006-01-02 15:04 UTC")), ""}
	case s.Why == "stopped with the broker":
		return checkResult{name, true, "stopped with the broker at " + s.At.Format("2006-01-02 15:04 UTC"), ""}
	}
	return checkResult{name, false, fmt.Sprintf("down after %d start(s): %s", s.Starts, termsafe.Sanitize(boundedField(s.Why))),
		logs + "; chat and agent messages are off until it is up"}
}

// processAlive reports a process that exists (signal 0).
func processAlive(pid int) bool {
	return pid > 0 && syscall.Kill(pid, 0) == nil
}

// checkChatKeys proves the chat key files by size and mode only: the
// identity key, retired.json, pins.json and, on a hub with
// chat.serve, the chat server key. Each is a regular file of this user's,
// not empty, 0600 or tighter (as the loader takes it), or absent; their
// directories are this user's and closed to others. It also warns when the
// current key is listed in retired.json: a rotation stopped midway.
func checkChatKeys(app *config.App, st state.State) checkResult {
	const name = "chat keys"
	if inside, _, _ := stateInTree(app, st); inside {
		return checkResult{}
	}
	dir := identity.Dir(st.Dir)
	dirs := []string{dir}
	files := []string{identity.Path(dir), filepath.Join(dir, identity.RetiredFile), filepath.Join(dir, identity.PinsFile)}
	if app.ServesChat() {
		dirs = append(dirs, identity.ServerDir(dir))
		files = append(files, identity.Path(identity.ServerDir(dir)))
	}
	for _, d := range dirs {
		fi, err := os.Lstat(d)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return checkResult{name, false, "cannot read " + stateRel(st, d) + ": " + termsafe.Sanitize(err.Error()), "check " + d}
		case !fi.IsDir():
			return checkResult{name, false, stateRel(st, d) + " is not a directory (a symlink?)", "check " + d}
		case fi.Mode().Perm()&0o077 != 0:
			return checkResult{name, false, fmt.Sprintf("%s/ is %v, open to other users", stateRel(st, d), fi.Mode().Perm()), "chmod 700 " + d}
		}
		if owner, ok := fileOwner(fi); ok && owner != os.Getuid() {
			return checkResult{name, false, fmt.Sprintf("%s/ belongs to uid %d, not to you", stateRel(st, d), owner), "check " + d}
		}
	}
	var parts []string
	for _, p := range files {
		fi, err := os.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			parts = append(parts, stateRel(st, p)+" absent")
			continue
		case err != nil:
			return checkResult{name, false, "cannot read " + stateRel(st, p) + ": " + termsafe.Sanitize(err.Error()), "check " + p}
		case !fi.Mode().IsRegular():
			return checkResult{name, false, stateRel(st, p) + " is not a regular file (a symlink?)", "check " + p}
		case fi.Mode().Perm()&^0o600 != 0:
			return checkResult{name, false, fmt.Sprintf("%s is %v, not 0600 or tighter", stateRel(st, p), fi.Mode().Perm()), "chmod 600 " + p}
		case fi.Size() == 0:
			return checkResult{name, false, stateRel(st, p) + " is empty", "check " + p + "; restore it from a backup of the state directory"}
		}
		if owner, ok := fileOwner(fi); ok && owner != os.Getuid() {
			return checkResult{name, false, fmt.Sprintf("%s belongs to uid %d, not to you", stateRel(st, p), owner), "check " + p}
		}
		parts = append(parts, fmt.Sprintf("%s %d bytes, %#o", stateRel(st, p), fi.Size(), fi.Mode().Perm()))
	}
	detail := strings.Join(parts, "; ")
	if iid, err := st.ReadInstanceID(); err == nil {
		if id, err := identity.Load(dir, iid); err == nil {
			if r, err := identity.ReadRetired(dir); err == nil {
				if _, listed := r.Lookup(id.PublicKey()); listed {
					return warnResult(name, detail+": the current key is listed in "+identity.RetiredFile+": a rotation did not finish",
						"run lever identity rotate again (lever stop first; a hub: stop lever hub serve)")
				}
			}
		}
	}
	return checkResult{name, true, detail, ""}
}

// lastChatSandbox is what the running child said of its sandbox, "" when
// none is known.
func lastChatSandbox(st state.State) string {
	if s, err := brokerctl.ReadChatChildState(st); err == nil && s.Up {
		return s.Sandbox
	}
	return ""
}

// checkChatState is the doctor row of the chat state format: chat state of an
// earlier 2.0 pre-release, or a format file of another format, which lever
// up refuses with the same line.
func checkChatState(app *config.App, st state.State) checkResult {
	const name = "chat state"
	if !app.IsHub() {
		if inside, _, _ := stateInTree(app, st); inside {
			return checkResult{}
		}
	}
	if err := brokerctl.CheckChatState(app, st); err != nil {
		fix := chatStateFix(st)
		if app.IsHub() {
			fix = strings.TrimSuffix(fix, "lever up") + "start the hub (lever hub serve)"
		}
		return checkResult{name, false, err.Error(), fix}
	}
	if st.ReadChatState(true).Kind == state.ChatStateCurrent {
		return checkResult{name, true, "format " + state.ChatFormatVersion + " (" + stateRel(st, st.ChatFormat()) + ")", ""}
	}
	return checkResult{name, true, "no chat state yet", ""}
}

// chatStateFix is the fix column of a refused chat state: what to move away
// is what the refusal found. Only rooms/ when the store is this version's
// (moving chat/ would move a current store aside), else each of chat/ and
// rooms/ that is there.
func chatStateFix(st state.State) string {
	cs := st.ReadChatState(true)
	if cs.Kind == state.ChatStateOther && cs.Err != nil {
		return "check " + filepath.Join(st.Dir, cs.Path) + ": a file or directory of yours, then lever up"
	}
	if st.ReadChatState(false).Kind == state.ChatStateCurrent {
		return "move " + st.RoomBook() + " away, then lever up"
	}
	var move []string
	for _, p := range []string{st.ChatDir(), st.RoomBook()} {
		if _, err := os.Lstat(p); err == nil {
			move = append(move, p)
		}
	}
	if len(move) == 0 {
		move = []string{st.ChatDir()}
	}
	return "move " + strings.Join(move, " and ") + " away, then lever up"
}

// chatRecordsReport is the chat state of an instance on its local chat
// server, as doctor reads it; nil when the instance keeps no room records
// (the state directory is in the tree, a central server, or no identity
// yet), with why.
func chatRecordsReport(app *config.App, st state.State) (*broker.ChatRecordsReport, string) {
	if inside, _, _ := stateInTree(app, st); inside {
		return nil, "the state directory is inside the tree"
	}
	if app.Chat.Central() {
		return nil, "a central chat server keeps this instance's rooms"
	}
	iid, err := st.ReadInstanceID()
	if err != nil {
		return nil, "no instance identity yet"
	}
	dir := identity.Dir(st.Dir)
	id, err := identity.Load(dir, iid)
	if err != nil {
		return nil, "the instance identity does not load: " + err.Error()
	}
	t := identity.Trust{Self: id.ID(), SelfKey: id.PublicKey()}
	if r, err := identity.ReadRetired(dir); err == nil {
		for _, k := range r.Keys {
			if !bytes.Equal(k.Key, t.SelfKey) {
				t.Retired.Keys = append(t.Retired.Keys, k)
			}
		}
	}
	if p, err := identity.ReadPins(dir); err == nil {
		t.PinHistory = p
	}
	rep, err := broker.CheckChatRecords(broker.ChatCheckInput{RecordsDir: st.ChatRecords(), StoreDir: st.ChatStore(),
		Trust: t, Now: time.Now(), Rows: doctorChatRows})
	if err != nil {
		return nil, "the room records cannot be listed: " + err.Error()
	}
	return &rep, ""
}

// cutField cuts a line of the chat state (a room id, with why) to 240
// bytes for a doctor row: a room id alone is about 70.
func cutField(s string) string {
	if len(s) > 240 {
		return s[:240] + "..."
	}
	return s
}

// doctorChatRows bounds the rows chat messages reads per room, the newest.
const doctorChatRows = 2000

// retiredWarn is when chat rooms warns of the retired rooms: 80 percent of
// the most retired rooms an owner keeps (256).
const retiredWarn = 256 * 8 / 10

// checkChatRooms is the doctor row of the own room records: live, retired, made on the page and deleted; an own record
// that does not read and a chat server ahead of the local file each fail.
// From the running broker (live, nil when none runs): a broker with no
// rooms fails, rooms whose records are failed now warn, and the record
// puts of the last hour are shown.
func checkChatRooms(st state.State, rep *broker.ChatRecordsReport, why string, live func(*broker.ChatDroppedResponse) error) checkResult {
	const name = "chat rooms"
	if rep == nil {
		if why == "the state directory is inside the tree" {
			return checkResult{}
		}
		return checkResult{name, true, "no room records here: " + termsafe.Sanitize(why), ""}
	}
	if n := len(rep.Unreadable); n > 0 {
		return checkResult{name, false, fmt.Sprintf("%d own room record(s) do not read, so those rooms refuse every post (%s)", n, termsafe.Sanitize(cutField(rep.Unreadable[0]))),
			"check the owner and mode (0600) of the files in " + filepath.Join(st.ChatRecords(), "own") + ", or restore them from a backup"}
	}
	if n := len(rep.ServerAhead); n > 0 {
		return checkResult{name, false, fmt.Sprintf("the chat server holds %d room record(s) newer than or other than this state directory's (%s): a state directory restored or copied apart from its chat store; those rooms refuse posts",
			n, termsafe.Sanitize(cutField(rep.ServerAhead[0]))),
			"restore " + stateRel(st, st.ChatRecords()) + "/ and " + stateRel(st, st.ChatDir()) + "/ from the same backup"}
	}
	var resp broker.ChatDroppedResponse
	running := live != nil && live(&resp) == nil
	if running && resp.RoomsOff != "" {
		return checkResult{name, false, "the broker has no rooms, so every message between agents is refused: " + termsafe.Sanitize(boundedField(resp.RoomsOff)),
			"fix what `lever apply` says of the rooms, then restart the broker"}
	}
	detail := fmt.Sprintf("%d live, %d retired, %d made on the page, %d deleted", rep.Live, rep.Retired, rep.Page, rep.Tombstones)
	if rep.NotOnServer > 0 {
		detail += fmt.Sprintf("; %d not on the chat server yet (the broker puts them)", rep.NotOnServer)
	}
	if running {
		detail += fmt.Sprintf("; %d record puts in the last hour, of the chat server's %d", resp.RecordPuts, chatserver.MaxRecordWrites)
		if n := len(resp.RecordFailures); n > 0 {
			f := resp.RecordFailures[0]
			room := f.Room
			if room == "" {
				room = f.ID
			}
			return warnResult(name, fmt.Sprintf("%s: %d room(s) whose records are not in line with the chat server: a post there tries to bring its room in line first, and can be refused if that fails (%s, %s: %s)", detail, n,
				termsafe.Sanitize(boundedField(room)), termsafe.Sanitize(f.Kind), termsafe.Sanitize(boundedField(f.Error))),
				"a room the chat server is ahead in or holds alone: `lever identity records`; the broker tries the others again")
		}
	}
	if rep.Retired >= retiredWarn {
		return warnResult(name, detail+fmt.Sprintf(": past %d retired rooms the one retired longest ago is deleted, with its history", 256),
			"delete the retired rooms you no longer need, or keep their agents in lever.yaml")
	}
	return checkResult{name, true, detail, ""}
}

// checkChatMessages is the doctor row of the rows of the rooms with a
// record: how many of the newest rows are current, past
// (imported among them), unverified or dropped; rows of a room with no
// record fail.
func checkChatMessages(st state.State, rep *broker.ChatRecordsReport) checkResult {
	const name = "chat messages"
	if rep == nil {
		return checkResult{}
	}
	if rep.StoreError != "" {
		return checkResult{name, false, "the chat store cannot be read: " + termsafe.Sanitize(boundedField(rep.StoreError)), "check " + st.ChatStore()}
	}
	r := rep.Rows
	detail := fmt.Sprintf("of the newest %d rows of each room: %d current, %d past (%d imported), %d unverified, %d dropped",
		doctorChatRows, r[identity.ClassCurrent], r[identity.ClassPast], rep.Imported, r[identity.ClassUnverified], r[identity.ClassDropped])
	if rep.Orphans > 0 {
		return checkResult{name, false, fmt.Sprintf("%d room(s) in the chat store have rows and no record here, so no one is shown them; %s", rep.Orphans, detail),
			"if " + stateRel(st, st.ChatStore()) + "/ is not this state directory's, move " + st.ChatDir() + " away"}
	}
	if r[identity.ClassDropped] > 0 {
		return warnResult(name, detail+": the dropped rows do not verify against their room's record and are not shown",
			"the chat store was changed by something other than lever; see the audit log")
	}
	return checkResult{name, true, detail, ""}
}

// checkQueuedMessages is the doctor row of the persisted message queue
// what waits, the room posts an earlier 2.0 pre-release
// queued (dropped at the next start), and posts for a room this instance
// does not have (dropped at delivery), which fail.
func checkQueuedMessages(app *config.App, st state.State, rep *broker.ChatRecordsReport) checkResult {
	const name = "message queue"
	if inside, _, _ := stateInTree(app, st); inside {
		return checkResult{}
	}
	q, err := broker.ReadQueue(st.MessageQueue())
	if err != nil {
		return checkResult{name, false, "the queue cannot be read: " + termsafe.Sanitize(err.Error()), "check " + st.MessageQueue()}
	}
	posts, unknown := 0, 0
	first := ""
	for _, e := range q.Entries {
		if e.Room == "" {
			continue
		}
		posts++
		if rep != nil && !e.Earlier && !rep.Known[e.Room] {
			unknown++
			if first == "" {
				first = fmt.Sprintf("to %s, queued %s", e.Agent, e.QueuedAt.UTC().Format(time.RFC3339))
			}
		}
	}
	detail := fmt.Sprintf("%d waiting (%d room posts, %d notes)", len(q.Entries), posts, len(q.Entries)-posts)
	switch {
	case unknown > 0:
		return checkResult{name, false, fmt.Sprintf("%s; %d for a room this instance does not have (%s): they are dropped at delivery", detail, unknown, termsafe.Sanitize(first)),
			"nothing to do: the broker drops them, with an audit line, when the agent next runs"}
	case q.Earlier() > 0:
		return warnResult(name, fmt.Sprintf("%s; %d queued by an earlier 2.0 pre-release for its rooms: the broker drops them at its next start, with an audit line each", detail, q.Earlier()), "")
	case q.Unreadable > 0:
		return warnResult(name, fmt.Sprintf("%s; %d file(s) could not be read", detail, q.Unreadable), "check "+st.MessageQueue())
	}
	return checkResult{name, true, detail, ""}
}
