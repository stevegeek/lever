package upgrade1x

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/convbackup"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/remoteproxy"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/upgrade1x/hubauth"
	"github.com/stevegeek/lever/internal/upgrade1x/hubread"
)

// Export reads the running 1.x instance into the bundle and stops it. Its
// steps, each skipped once done:
//
//  1. read the hub: the agent records of lever's hub project (by the id
//     1.x recorded, never through the tree), and each login's DMs with the
//     manager and the config workers, read with the login's own hub
//     session (hub.json, chat.json);
//  2. stop the 1.x instance with `lever stop --keep-vm`: the agents are
//     suspended and the hub and the host daemons stopped, and the VM stays
//     up for what follows;
//  3. save each agent's conversation from its home at scion's path
//     (conv-NAME.tgz), copy the hub database, checked against its sha256
//     in the VM (hub.db, and its -wal and -shm when present), and copy the
//     1.x hub files of the state directory (state.NAME), for a rollback;
//  4. add to chat.json the DMs each agent had under its earlier hub ids,
//     read from the copy of the hub database;
//  5. write the manifest and rename the bundle into place.
func Export(ctx context.Context, e *Env) error {
	if err := e.check(true); err != nil {
		return err
	}
	st := e.State
	dir := BundleDir(st)
	if ok, err := exists(dir); err != nil {
		return err
	} else if ok {
		if done, _ := marked(dir, markImported); done {
			return fmt.Errorf("this instance was upgraded already (the bundle in %s is marked imported); there is nothing to export", dir)
		}
		e.logf("the export is done already (%s); install Lever 2.0, then run `lever-upgrade-1x import`", dir)
		return nil
	}
	if gate, err := recordsGate(st); err != nil {
		return err
	} else if gate == podmanrt.MigrationDone {
		return fmt.Errorf("this state directory holds Lever 2.x agent records (%s): it is not a 1.x install; there is nothing to export", st.RuntimeAgents())
	} else if gate == podmanrt.MigrationPartial {
		return errors.New("the upgrade's import has started here; run `lever-upgrade-1x import`")
	}
	if err := checkLever1x(st); err != nil {
		return err
	}
	if inside, err := brokerctl.StateInsideTreeErr(e.App, st); err != nil || inside {
		return errors.New("the state directory is inside the tree, where agents could read the bundle; keep lever.yaml outside the tree")
	}
	instanceID, err := st.ReadInstanceID()
	if err != nil {
		return fmt.Errorf("reading the instance id: %w", err)
	}
	part := partialDir(st)
	if err := ensurePrivateDir(part); err != nil {
		return err
	}
	var hub HubData
	if ok, err := exists(filepath.Join(part, hubFile)); err != nil {
		return err
	} else if ok {
		if err := readJSON(part, hubFile, &hub); err != nil {
			return err
		}
		e.logf("the hub was read already")
	} else {
		if hub, err = e.readHub(ctx, part, instanceID); err != nil {
			return fmt.Errorf("reading the 1.x hub: %w. Is Lever 1.x up? Nothing was changed; run export again", err)
		}
	}
	if done, err := marked(part, markStopped); err != nil {
		return err
	} else if !done {
		e.logf("stopping the 1.x instance (`lever stop --keep-vm`)")
		if err := e.StopLever1x(ctx); err != nil {
			return fmt.Errorf("stopping the 1.x instance: %w. Run export again", err)
		}
		if err := mark(part, markStopped); err != nil {
			return err
		}
	}
	for _, name := range savedAgents(e.App, hub) {
		if err := e.saveConversation(ctx, part, name); err != nil {
			return fmt.Errorf("saving the conversation of %s: %w. Run export again", name, err)
		}
	}
	if err := e.copyHubDB(ctx, part); err != nil {
		return fmt.Errorf("%w. Run export again", err)
	}
	if err := e.addEarlierChats(ctx, part, hub); err != nil {
		return fmt.Errorf("reading the earlier chats: %w. Run export again", err)
	}
	if err := copyStateFiles(st, part); err != nil {
		return err
	}
	if err := writeManifest(part, instanceID, e.now()); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(part, markStopped)); err != nil {
		return err
	}
	if err := os.Rename(part, dir); err != nil {
		return err
	}
	e.logf("exported to %s. The 1.x instance is stopped (its VM still runs). Install Lever 2.0, then run `lever-upgrade-1x import`", dir)
	return nil
}

// readHub reads the agent records and the DMs, and writes chat.json, then
// hub.json: hub.json's presence means the read is done.
func (e *Env) readHub(ctx context.Context, part, instanceID string) (HubData, error) {
	st := e.State
	ident, err := readHubIdentity(st)
	if err != nil {
		return HubData{}, err
	}
	token, err := readControllerPAT(st)
	if err != nil {
		return HubData{}, err
	}
	recs, err := hubread.ListAgents(ctx, e.Hub, token, ident.ProjectID)
	if err != nil {
		return HubData{}, err
	}
	hub := HubData{ProjectID: ident.ProjectID, Manager: e.App.Name, Agents: []HubAgent{}}
	seen := map[string]bool{}
	for _, r := range recs {
		if !agentNameRE.MatchString(r.Slug) {
			e.logf("warning: the hub holds a record whose name is not an agent name; it is left alone")
			continue
		}
		if seen[r.Slug] {
			return HubData{}, fmt.Errorf("the hub holds two agent records named %s", r.Slug)
		}
		seen[r.Slug] = true
		hub.Agents = append(hub.Agents, HubAgent{Name: r.Slug, ID: r.ID, Phase: r.Phase})
	}
	slices.SortFunc(hub.Agents, func(a, b HubAgent) int { return strings.Compare(a.Name, b.Name) })
	chat, err := e.readChats(ctx, ident, instanceID, hub)
	if err != nil {
		return HubData{}, err
	}
	if err := writeJSON(part, chatFile, chat); err != nil {
		return HubData{}, err
	}
	if err := writeJSON(part, hubFile, hub); err != nil {
		return HubData{}, err
	}
	rows := 0
	for _, r := range chat.Rooms {
		rows += len(r.Rows)
	}
	e.logf("read the hub: %d agent records, %d chat rooms (%d messages)", len(hub.Agents), len(chat.Rooms), rows)
	for _, n := range chat.Notes {
		e.logf("chat: %s", n)
	}
	return hub, nil
}

// savedAgents are the agents whose conversations export saves: every hub
// record, and the manager and the config workers even without one, since
// ~/.scion goes with every home in it.
func savedAgents(app *config.App, hub HubData) []string {
	out := []string{app.Name}
	for _, w := range app.Workers {
		out = append(out, w.Name)
	}
	for _, a := range hub.Agents {
		out = append(out, a.Name)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// copyStateFiles copies the 1.x hub files of the state directory into the
// bundle (state.NAME): import removes them, and a rollback needs them with
// the hub database.
func copyStateFiles(st state.State, part string) error {
	for _, name := range hubStateFiles {
		b, err := fsutil.ReadRegularFile(filepath.Join(st.Dir, name), 1<<20)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("copying %s into the bundle: %w", name, err)
		}
		if err := writeFile(part, stateCopy(name), b); err != nil {
			return err
		}
	}
	return nil
}

// chatLogins are the logins whose DMs are read: operators, and contacts
// while agent messages are off (a contact's DM holds agent rows the old
// fence never showed it).
func chatLogins(app *config.App) []string {
	var out []string
	for _, u := range app.Remote.AllowedUsers {
		if u.EffectiveTier() == config.TierOperator || !app.AgentMessagesOn() {
			out = append(out, u.Login)
		}
	}
	return out
}

// chatAgents are the agents whose DMs are read: the manager and the config
// workers the hub holds a record of, name to hub id.
func chatAgents(app *config.App, hub HubData) map[string]string {
	want := map[string]bool{app.Name: true}
	for _, w := range app.Workers {
		want[w.Name] = true
	}
	out := map[string]string{}
	for _, a := range hub.Agents {
		if want[a.Name] {
			out[a.Name] = a.ID
		}
	}
	return out
}

// leftOutChatsNote says which agents of the hub have web chat that export does
// not read: only the manager's and the config workers' DMs are exported, so a
// spawned agent's stays in the hub database the bundle keeps. "" when none.
func leftOutChatsNote(hub HubData, read map[string]string) string {
	var names []string
	for _, a := range hub.Agents {
		if _, ok := read[a.Name]; ok {
			continue
		}
		n := safe(a.Name)
		if r := []rune(n); len(r) > 64 {
			n = string(r[:64]) + "..."
		}
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return ""
	}
	slices.Sort(names)
	shown := names
	if len(shown) > 5 {
		shown = shown[:5]
	}
	more := ""
	if len(names) > len(shown) {
		more = fmt.Sprintf(" and %d more", len(names)-len(shown))
	}
	return fmt.Sprintf("web chat with %d other agent(s) of the hub (%s%s) is not exported: only the manager's and the workers' is, so theirs stays only in the hub database the bundle keeps (hub.db)",
		len(names), strings.Join(shown, ", "), more)
}

// readChats reads each login's DM with each chat agent, with the login's
// own hub session.
func (e *Env) readChats(ctx context.Context, ident hubIdentity, instanceID string, hub HubData) (ChatData, error) {
	out := ChatData{Rooms: []ChatRoom{}}
	logins, agents := chatLogins(e.App), chatAgents(e.App, hub)
	if n := leftOutChatsNote(hub, agents); n != "" {
		out.Notes = append(out.Notes, n)
	}
	if len(logins) == 0 || len(agents) == 0 {
		out.Notes = append(out.Notes, "no login or no agent to read the chat history of")
		return out, nil
	}
	key, err := hubauth.LoadKey(filepath.Join(e.State.Dir, hubAuthKey))
	if err != nil {
		return out, fmt.Errorf("the hub assertion key: %w", err)
	}
	emails := make([]string, 0, len(logins))
	for _, u := range e.App.Remote.AllowedUsers {
		emails = append(emails, strings.ToLower(hubread.HubEmailFor(u.Login)))
	}
	signer := hubauth.NewRemoteSigner(hubauth.NewSigner(key, instanceID, hubauth.Clock{}), emails)
	users := map[string]string{}
	for email, uid := range ident.Users {
		users[strings.ToLower(email)] = uid
	}
	audit, closer, err := remoteproxy.OpenAudit(e.State.RemoteAudit())
	if err != nil {
		return out, err
	}
	defer closer.Close()
	driver := hubread.NewLoginDriver(hubread.LoginConfig{
		Hub: e.Hub.Target, DialContext: e.Hub.DialContext, Audit: audit,
		Sign: func(email string) (string, error) {
			if err := signer.Allowed(email); err != nil {
				return "", err
			}
			c, err := e.GuestClock(ctx)
			if err != nil {
				return "", err
			}
			return signer.WithClock(c).Sign(email)
		},
		HubUserID: func(email string) (string, bool) {
			uid, ok := users[strings.ToLower(email)]
			return uid, ok && uid != ""
		},
	})
	col := &chatCollector{}
	res, err := hubread.ImportHubChats(ctx, hubread.HubImportSource(e.Hub, driver, logins, agents), col, audit)
	if err != nil {
		return out, err
	}
	out.Rooms = col.rooms
	for _, r := range res {
		switch {
		case r.Note != "" && r.Agent == "":
			out.Notes = append(out.Notes, fmt.Sprintf("%s: not read (%s)", safe(r.Login), safe(r.Note)))
		case r.Note != "":
			out.Notes = append(out.Notes, fmt.Sprintf("%s with %s: not read (%s)", safe(r.Login), safe(r.Agent), safe(r.Note)))
		}
	}
	return out, nil
}

// chatCollector keeps the rows the hub read hands it, for chat.json.
type chatCollector struct{ rooms []ChatRoom }

func (c *chatCollector) Import(_ context.Context, login, agent string, rows []hubread.Row) (int, int, error) {
	room := ChatRoom{Login: login, Agent: agent, Rows: make([]ChatRow, 0, len(rows))}
	for _, r := range rows {
		room.Rows = append(room.Rows, ChatRow{Source: r.Source, From: r.From, Text: r.Text, Time: r.Time})
	}
	c.rooms = append(c.rooms, room)
	return len(rows), 0, nil
}

// saveConversation saves agent's conversation from its home at scion's
// path into the bundle, once. No home, or no conversation in it, is
// nothing to save; no registration of the tree at all is an error, since
// the tool cannot tell whether scion keeps the home elsewhere.
func (e *Env) saveConversation(ctx context.Context, part, agent string) error {
	name := convFile(agent)
	if ok, err := exists(filepath.Join(part, name)); err != nil || ok {
		return err
	}
	home, err := findScionHome(ctx, e.Jail, e.JailMount, agent)
	if errors.Is(err, errNoHome) {
		e.logf("%s: scion keeps no home of it; no conversation to save", agent)
		return nil
	}
	if err != nil {
		return err
	}
	raw, found, _, err := convbackup.Guest{R: e.Jail, Agent: agent, Home: home}.Capture(ctx)
	if errors.Is(err, convbackup.ErrNoHome) || (err == nil && !found) {
		e.logf("%s: no conversation to save", agent)
		return nil
	}
	if err != nil {
		return err
	}
	if err := writeFile(part, name, []byte(raw)); err != nil {
		return err
	}
	e.logf("%s: saved its conversation", agent)
	return nil
}

// copyHubDB copies each hub database file into the bundle, and checks the
// copy against the file's sha256 in the VM. A file already copied with
// that sha256 is kept.
func (e *Env) copyHubDB(ctx context.Context, part string) error {
	sums, err := hubDBHashes(ctx, e.Jail)
	if err != nil {
		return err
	}
	if _, ok := sums["hub.db"]; !ok {
		return errors.New("there is no hub database in the VM (~/.scion/hub.db)")
	}
	for _, name := range hubDBFiles {
		want, ok := sums[name]
		if !ok {
			if err := removeIfPresent(filepath.Join(part, name)); err != nil {
				return err
			}
			continue
		}
		if got, err := sha256File(filepath.Join(part, name)); err == nil && got == want {
			continue
		}
		b, err := readHubDBFile(ctx, e.Jail, name)
		if err != nil {
			return err
		}
		h := sha256.Sum256(b)
		if hex.EncodeToString(h[:]) != want {
			return fmt.Errorf("the copy of %s does not match its sha256 in the VM", name)
		}
		if err := writeFile(part, name, b); err != nil {
			return err
		}
	}
	e.logf("copied the hub database (%d files)", len(sums))
	return nil
}
