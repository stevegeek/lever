package upgrade1x

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// ConvertChat writes the chat history an import wrote (importChat) as
// ordinary messages of this instance, once, with lever stopped. It keeps a
// copy of each room it changes under <state>/upgrade. A run again finds
// nothing left to do.
func ConvertChat(e *Env) error {
	st := e.State
	has, err := exists(st.ChatStore())
	if err != nil {
		return err
	}
	if !has {
		e.logf("chat: no chat store in %s; nothing to convert", st.Dir)
		return nil
	}
	done, err := hostledger.TryLockFileAs(st.ConversationLock(), "lever-upgrade-1x convert-chat")
	if errors.Is(err, hostledger.ErrLocked) {
		return errors.New("another lever command is changing this instance; run convert-chat again once it has finished")
	}
	if err != nil {
		return err
	}
	defer done()
	if err := brokerctl.CheckChatState(e.App, st); err != nil {
		return err
	}
	unlock, err := hostledger.TryLockFile(chatServeLock(st))
	if errors.Is(err, hostledger.ErrLocked) {
		return errors.New("a chat server runs on this state directory; stop it (`lever stop`) and run convert-chat again")
	}
	if err != nil {
		return err
	}
	defer unlock()
	instanceID, err := st.ReadInstanceID()
	if err != nil {
		return err
	}
	// The broker holds this lock for as long as it runs.
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		return fmt.Errorf("the instance identity: %w (is lever stopped?)", err)
	}
	defer held.Unlock()
	id, err := identity.Load(identity.Dir(st.Dir), instanceID)
	if err != nil {
		return fmt.Errorf("the instance identity: %w", err)
	}
	retired, err := identity.ReadRetired(identity.Dir(st.Dir))
	if err != nil {
		return fmt.Errorf("the instance identity: %w", err)
	}
	set, err := broker.StandingRooms(id.ID(), brokerctl.RoomsConfig(e.App))
	if err != nil {
		return fmt.Errorf("the rooms of lever.yaml: %w", err)
	}
	store, err := msgstore.Open(st.ChatStore())
	if err != nil {
		return err
	}
	up := filepath.Join(st.Dir, "upgrade")
	if err := ensurePrivateDir(up); err != nil {
		return err
	}
	backup, err := os.MkdirTemp(up, "chat-before-convert-") // 0700
	if err != nil {
		return err
	}
	// Whoever is not an operator now is treated as a contact.
	contact := func(login string) bool { return set == nil || set.Tier(login) != rooms.TierOperator }
	report, err := broker.ConvertImportedRows(st.ChatRecords(), store, backup, id, retired, contact, e.now())
	total := 0
	for _, r := range report.Rooms {
		total += r.Rows
		if r.Rows > 0 {
			e.logf("chat: %s with %s: %d messages converted", safe(r.Login), safe(r.Agent), r.Rows)
		}
		if r.Left > 0 {
			e.logf("chat: room %s: %d imported messages left as they were: they do not verify (a key rotated with --forget, or a cleared history), so the chat page does not show them now either", r.ID, r.Left)
		}
	}
	for _, why := range report.Unreadable {
		e.logf("chat: a room was passed over, its record cannot be read: %s", safe(why))
	}
	if err == nil && len(report.Unreadable) > 0 {
		err = fmt.Errorf("%d rooms were passed over; `lever doctor` (chat rooms) says how to repair a record, then run convert-chat again", len(report.Unreadable))
	}
	// Remove takes only an empty directory: no room was copied.
	kept := os.Remove(backup) != nil
	if err != nil {
		if kept {
			return fmt.Errorf("%w (the rooms as they were are in %s; run convert-chat again to finish)", err, backup)
		}
		return err
	}
	if !kept {
		e.logf("chat: no imported message was converted")
		return nil
	}
	e.logf("chat: %d messages converted. The rooms as they were are in %s; delete that directory once the history looks right, since it holds chat text", total, backup)
	return nil
}
