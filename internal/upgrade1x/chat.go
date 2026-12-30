package upgrade1x

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/state"
)

// The chat history: each login's DM with each agent, as export read it,
// written into the local chat store as imported rows. The chat server is
// not running (lever up refuses until import is done), so import holds the
// server's lock and writes the store itself, signing each row with the
// instance's identity in the import form, as the broker signs every row it
// posts. An imported row never verifies as a delivery, never reaches an
// agent and never counts as unread.

const (
	// chatImportRows is the most rows one room keeps, the newest.
	chatImportRows = 2000
	// chatImportSkew is how far past now a row's time may be.
	chatImportSkew = 5 * time.Minute
)

// importSourceRE is a row's id at the hub: the row's message id derives from
// it (ids.ImportedMessage), so a run again writes each row once.
var importSourceRE = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// chatServeLock is the lock the chat server holds while it serves its
// socket (chatserver.BindSocket).
func chatServeLock(st state.State) string { return st.ChatSock() + ".lock" }

// importChat is step 2.
func (e *Env) importChat(dir string, opts ImportOpts) error {
	if opts.SkipChat {
		e.logf("the chat history was not imported, as asked (--skip-chat); it stays in %s", filepath.Join(dir, chatFile))
		return nil
	}
	var chat ChatData
	if err := readJSON(dir, chatFile, &chat); err != nil {
		return err
	}
	if len(chat.Rooms) == 0 {
		e.logf("chat: no history to import")
		return nil
	}
	st := e.State
	if e.App.Chat.Central() {
		return errors.New("lever.yaml names a central chat server (chat.server); import writes the chat history into this instance's local store only. Remove chat.server for the upgrade and set it again after, or run import with --skip-chat")
	}
	if inside, err := brokerctl.StateInsideTreeErr(e.App, st); err != nil || inside {
		return errors.New("the state directory is inside the tree, where 2.0 keeps no chat; run import with --skip-chat")
	}
	// Chat state of an earlier 2.0 pre-release (an import made by an
	// earlier build included) is refused as lever up refuses it; the
	// format file goes before the store is made.
	if err := brokerctl.CheckChatState(e.App, st); err != nil {
		return err
	}
	if err := st.WriteChatFormat(); err != nil {
		return err
	}
	if err := ensurePrivateDir(st.ChatDir()); err != nil {
		return err
	}
	unlock, err := hostledger.TryLockFile(chatServeLock(st))
	if errors.Is(err, hostledger.ErrLocked) {
		return errors.New("a chat server runs on this state directory; stop it (`lever stop`) and run import again")
	}
	if err != nil {
		return err
	}
	defer unlock()
	instanceID, err := st.ReadInstanceID()
	if err != nil {
		return err
	}
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		return fmt.Errorf("the instance identity: %w", err)
	}
	defer held.Unlock()
	id, err := identity.LoadOrCreate(held, instanceID)
	if err != nil {
		return fmt.Errorf("the instance identity: %w", err)
	}
	retired, err := identity.ReadRetired(identity.Dir(st.Dir))
	if err != nil {
		return fmt.Errorf("the instance identity: %w", err)
	}
	store, err := msgstore.Open(st.ChatStore())
	if err != nil {
		return err
	}
	set, err := broker.StandingRooms(id.ID(), brokerctl.RoomsConfig(e.App))
	if err != nil {
		return fmt.Errorf("the rooms of lever.yaml: %w", err)
	}
	total := 0
	for _, r := range chat.Rooms {
		n, skipped, note, err := e.importRoom(store, set, id, retired, r)
		if err != nil {
			return fmt.Errorf("chat: %s with %s: %w", safe(r.Login), safe(r.Agent), err)
		}
		total += n
		switch {
		case note != "":
			e.logf("chat: %s with %s: skipped (%s)", safe(r.Login), safe(r.Agent), note)
		case skipped > 0:
			e.logf("chat: %s with %s: %d messages imported, %d skipped", safe(r.Login), safe(r.Agent), n, skipped)
		default:
			e.logf("chat: %s with %s: %d messages imported", safe(r.Login), safe(r.Agent), n)
		}
	}
	e.logf("chat: %d messages imported", total)
	return nil
}

// importRoom writes one DM into the direct room of the agent and the login
// (ids.DirectSlot) and its record (broker.ImportDirectRecord: cut and the
// spans at the oldest row kept), so each row verifies as an imported row
// of class past. The room must exist for the login under
// 2.0's config, and a contact's gets nothing while agent messages are on.
// A row that fails a check (another side, no usable id, an id given twice,
// no time or one past now and chatImportSkew, text the store refuses, a
// time before the cut of a record the room already had) is skipped, never
// the whole room. The newest chatImportRows rows are kept, in time order.
func (e *Env) importRoom(store *msgstore.Store, set *rooms.StandingSet, id *identity.Identity, retired identity.RetiredKeys, r ChatRoom) (imported, skipped int, note string, err error) {
	if r.Login == "" || !agentNameRE.MatchString(r.Agent) || set == nil || set.Tier(r.Login) == "" {
		return 0, 0, "the login or the agent is not in lever.yaml", nil
	}
	user := rooms.User(r.Login)
	inst := id.ID()
	up := ids.Party{Kind: ids.KindUser, Instance: inst, Name: user.Name}
	ap := ids.Party{Kind: ids.KindAgent, Instance: inst, Name: r.Agent}
	direct := ids.Room(inst, ids.DirectSlot(r.Agent, user.Name))
	if !set.May(up, rooms.Post, direct) || !set.May(ap, rooms.Post, direct) {
		return 0, 0, "the room does not exist for this login", nil
	}
	if e.App.AgentMessagesOn() && set.Tier(user.Name) == rooms.TierContact {
		return 0, 0, "a contact gets no import while agent messages are on", nil
	}
	party := map[string]string{"user": up.String(), "agent": ap.String()}
	type row struct {
		ChatRow
		from string
	}
	rows := make([]row, 0, len(r.Rows))
	seen := map[string]bool{}
	latest := e.now().Add(chatImportSkew)
	for _, m := range r.Rows {
		from, ok := party[m.From]
		if !ok || !importSourceRE.MatchString(m.Source) || seen[m.Source] || m.Time.IsZero() ||
			m.Time.UTC().Year() < 1 || m.Time.UTC().Year() > 9999 || m.Time.After(latest) || msgstore.CheckText(m.Text, msgstore.MaxText) != nil {
			continue
		}
		seen[m.Source] = true
		rows = append(rows, row{m, from})
	}
	slices.SortStableFunc(rows, func(x, y row) int { return x.Time.Compare(y.Time) })
	if len(rows) > chatImportRows {
		rows = rows[len(rows)-chatImportRows:]
	}
	if len(rows) == 0 {
		return 0, len(r.Rows), "", nil
	}
	room := ids.Room(inst, ids.DirectSlot(r.Agent, user.Name))
	if room == "" {
		return 0, 0, "no room id for this login and agent", nil
	}
	// The chat server's copy of a record (chatserver's records directory
	// in its store): one there with no local record is a restored state
	// directory, which lever identity records resolves, not import.
	_, serr := os.Lstat(filepath.Join(e.State.ChatStore(), "records", room+".json"))
	if serr != nil && !errors.Is(serr, fs.ErrNotExist) {
		return 0, 0, "", serr
	}
	imp, err := broker.ImportDirectRecord(e.State.ChatRecords(), id, retired, serr == nil, r.Agent, user.Name, rows[0].Time, e.now())
	if errors.Is(err, broker.ErrImportServerHolds) {
		return 0, 0, "the chat store holds a record of this room that the local records do not; nothing is imported into it", nil
	}
	if err != nil {
		return 0, 0, "", err
	}
	rows = slices.DeleteFunc(rows, func(m row) bool { return m.Time.Before(imp.Since) })
	skipped = len(r.Rows) - len(rows)
	for _, m := range rows {
		msg := msgstore.Message{ID: ids.ImportedMessage(inst, room, m.Source), Room: room, From: m.from, Text: m.Text,
			Time: m.Time.UTC(), Imported: true}
		if msg.ID == "" {
			return imported, skipped, "", errors.New("no message id for an imported row")
		}
		msg.Sig = id.SignImport(identity.ImportFields{ID: msg.ID, Room: msg.Room, From: msg.From, Time: msg.Time, Text: msg.Text})
		_, err := store.Post(msg)
		switch {
		case err == nil:
			imported++
		case errors.Is(err, msgstore.ErrConflict):
			// The id holds another row: skipped, as a bad row is.
			skipped++
		default:
			return imported, skipped, "", err
		}
	}
	return imported, skipped, "", nil
}
