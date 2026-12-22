package broker

// lever identity records (design 4.1, 5.2, threat 8): the own rooms whose
// record on the chat server is ahead of the local file (a restored or
// rolled-back state directory), and the operator's choice between them.
// The verb runs with the broker stopped, under the identity lock. It never
// writes to the server: --keep-local signs the local content above the
// server's rev into the local file, and the broker's repair puts it at its
// next start.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
)

// ServerTriple is what the chat server lists for one own id: the rev and
// the digest (identity.Record.DigestHex) of the record it holds.
type ServerTriple struct {
	Rev    uint64
	Digest string
}

// RecordSource is where the chat server's records of this instance come
// from. Every answer is untrusted.
type RecordSource interface {
	// List is the server's triples of self's rooms, by id.
	List(ctx context.Context, self string) (map[string]ServerTriple, error)
	// Get is the server's record of id; nil, nil when it holds none.
	Get(ctx context.Context, id string) ([]byte, error)
}

// StoreRecordSource reads a chat server's records from its store on disk
// (<store>/records/<id>.json), read only: the local server of an instance,
// or a hub's with chat.serve, while it is stopped.
type StoreRecordSource struct {
	Dir string // the store (state.ChatStore)
}

// List implements RecordSource. A missing store or records directory is
// an empty list; a file that does not read or parse is left out, as doctor
// does (compareServer).
func (s StoreRecordSource) List(_ context.Context, self string) (map[string]ServerTriple, error) {
	dir := filepath.Join(s.Dir, serverRecordsDir)
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]ServerTriple{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("chat records: the chat server's records: %w", err)
	}
	out := map[string]ServerTriple{}
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if owner, valid := ids.RoomOwner(id); !ok || !valid || owner != self || !e.Type().IsRegular() {
			continue
		}
		b, err := s.Get(context.Background(), id)
		if err != nil || b == nil {
			continue
		}
		if r, err := identity.ParseRecord(b); err == nil && r.ID == id {
			out[id] = ServerTriple{Rev: r.Rev, Digest: r.DigestHex()}
		}
	}
	return out, nil
}

// Get implements RecordSource.
func (s StoreRecordSource) Get(_ context.Context, id string) ([]byte, error) {
	if !ids.ValidRoom(id) {
		return nil, fmt.Errorf("chat records: %q is not a room id", id)
	}
	b, err := fsutil.ReadRegularFile(filepath.Join(s.Dir, serverRecordsDir, id+".json"), identity.MaxRecordBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("chat records: the chat server's record of %s: %w", id, err)
	}
	return b, nil
}

// RecordReader is the record routes a ClientRecordSource reads
// (chatclient.Client).
type RecordReader interface {
	Rooms(ctx context.Context, owner, after string) ([]chatclient.RoomTriple, bool, error)
	Record(ctx context.Context, id string) ([]byte, error)
}

// ClientRecordSource reads a central chat server's records through a chat
// client made with the instance key.
type ClientRecordSource struct {
	Server RecordReader
}

// List implements RecordSource: every page of Rooms(owner=self).
func (c ClientRecordSource) List(ctx context.Context, self string) (map[string]ServerTriple, error) {
	out := map[string]ServerTriple{}
	after := ""
	for range maxRoomListPages {
		page, more, err := c.Server.Rooms(ctx, self, after)
		if err != nil {
			return nil, fmt.Errorf("chat records: the chat server's list: %w", err)
		}
		for _, t := range page {
			out[t.ID] = ServerTriple{Rev: t.Rev, Digest: t.Hash}
		}
		if !more || len(page) == 0 {
			return out, nil
		}
		after = page[len(page)-1].ID
	}
	return nil, fmt.Errorf("chat records: the chat server's list is over %d pages", maxRoomListPages)
}

// Get implements RecordSource.
func (c ClientRecordSource) Get(ctx context.Context, id string) ([]byte, error) {
	b, err := c.Server.Record(ctx, id)
	var ce *chatclient.Error
	switch {
	case errors.As(err, &ce) && ce.Status == http.StatusNotFound:
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("chat records: the chat server's record of %s: %w", id, err)
	}
	return b, nil
}

// RecordsInput is what the records verbs read and write.
type RecordsInput struct {
	// RecordsDir is the broker's records directory (state.ChatRecords).
	RecordsDir string
	// Identity is this instance's, loaded under the identity lock.
	Identity *identity.Identity
	// Retired is retired.json. An entry equal to the current key (a
	// rotation that stopped half way) is left out.
	Retired identity.RetiredKeys
	// Source is the chat server's records.
	Source RecordSource
	Now    time.Time
	// Force lets AcceptServer take, and KeepLocal delete, a live room the
	// server holds with no local file (errServerOnlyLive,
	// errServerOnlyDelete).
	Force bool
}

// The tombstones KeepLocal signs: at most keepLocalDeletesPerRun in one
// run, and none once keepLocalDeletesPerDay own tombstones were signed in
// the last 24 hours. A tombstone deletes the room's rows on the server.
const (
	keepLocalDeletesPerRun = 16
	keepLocalDeletesPerDay = 64
)

func (in RecordsInput) trust() identity.Trust {
	t := identity.Trust{Self: in.Identity.ID(), SelfKey: in.Identity.PublicKey()}
	for _, k := range in.Retired.Keys {
		if !bytes.Equal(k.Key, t.SelfKey) {
			t.Retired.Keys = append(t.Retired.Keys, k)
		}
	}
	return t
}

// Why a record differs.
const (
	DiffServerAhead = "the server's rev is higher"
	DiffSameRev     = "same rev, other content"
	DiffServerOnly  = "on the server with no local record"
)

// RecordDiff is one own room whose server record differs from the local
// file in a way the broker's repair does not settle.
type RecordDiff struct {
	ID  string
	Why string // DiffServerAhead, DiffSameRev or DiffServerOnly
	// Local and Server are the revs; HasLocal is false for DiffServerOnly.
	Local, Server uint64
	HasLocal      bool
	// LocalDeleted and ServerDeleted say a side is a tombstone; the names
	// are the rooms' names (a room made on the page), "" for a standing
	// room. The server's are known only when its record parsed.
	LocalDeleted, ServerDeleted bool
	LocalName, ServerName       string
	// Adds and Removes are the members with an open span (instances,
	// agents, logins) that taking the server's record adds to, or removes
	// from, the local file; keeping the local file does the reverse.
	Adds, Removes []string
	// Refused is why the server's record cannot be taken: it does not
	// verify as this instance's own record (rules 1 to 8, the local file as
	// the floor: a rev below it, or the same rev with other content, is
	// refused), or its cut is before the local file's. "" when it can.
	Refused string

	local       *identity.Record
	server      *identity.Record // set only when Refused is ""
	serverBytes []byte
	serverHash  string
}

// signedRev is the server's rev that --keep-local may sign above: only the
// rev of a record that verified as this instance's own. A record that does
// not verify carries a number this instance never signed: a hostile server
// could serve one at the rev bound and close the id for good (B1), so it
// counts as nothing.
func (d *RecordDiff) signedRev() (uint64, string) {
	if d.Refused != "" || d.server == nil {
		return 0, ""
	}
	return d.server.Rev, d.serverHash
}

// RecordsDiff lists the own rooms whose server record is ahead of the
// local file (a higher rev, or the same rev with other content), and the
// ids the server holds with no local file, sorted by id. A local record
// the server lacks or holds lower is not listed: the repair puts it.
func RecordsDiff(ctx context.Context, in RecordsInput) ([]RecordDiff, error) {
	if in.Identity == nil || in.Source == nil {
		return nil, errors.New("chat records: no identity or no server")
	}
	t := in.trust()
	recs := &roomRecords{own: filepath.Join(in.RecordsDir, roomRecordsOwn)}
	local := map[string]*identity.Record{}
	all, err := recs.ownIDs(t.Self)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, id := range all {
		r, err := recs.ownRecord(t, id)
		if err != nil {
			return nil, err
		}
		if r != nil {
			local[id] = r
		}
	}
	list, err := in.Source.List(ctx, t.Self)
	if err != nil {
		return nil, err
	}
	var out []RecordDiff
	for _, id := range slices.Sorted(maps.Keys(list)) {
		if owner, ok := ids.RoomOwner(id); !ok || owner != t.Self {
			continue
		}
		s, l := list[id], local[id]
		d := RecordDiff{ID: id, Server: s.Rev, local: l}
		switch {
		case l == nil:
			d.Why = DiffServerOnly
		case s.Rev > l.Rev:
			d.Why = DiffServerAhead
		case s.Rev == l.Rev && s.Digest != "" && s.Digest != l.DigestHex():
			d.Why = DiffSameRev
		default:
			continue
		}
		if l != nil {
			d.HasLocal, d.Local, d.LocalDeleted, d.LocalName = true, l.Rev, l.Deleted, l.Name
		}
		b, err := in.Source.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if b == nil {
			continue // gone since the list
		}
		d.serverBytes = b
		d.examine(t, in.Now)
		out = append(out, d)
	}
	return out, nil
}

// examine parses and verifies the server's record of d and fills in what
// taking it would change. d.Server becomes the rev the record itself
// claims (the list's number is only a hint); nothing of it is used unless
// it verifies with the local file as its floor.
func (d *RecordDiff) examine(t identity.Trust, now time.Time) {
	r, err := identity.ParseRecord(d.serverBytes)
	if err != nil {
		d.Refused = "it does not parse: " + err.Error()
		return
	}
	d.Server, d.ServerDeleted, d.ServerName = r.Rev, r.Deleted, r.Name
	var lm map[string]bool
	if d.local != nil {
		lm = openMembers(d.local)
	}
	sm := openMembers(r)
	for _, k := range slices.Sorted(maps.Keys(sm)) {
		if !lm[k] {
			d.Adds = append(d.Adds, k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(lm)) {
		if !sm[k] {
			d.Removes = append(d.Removes, k)
		}
	}
	if r.ID != d.ID {
		d.Refused = "it is the record of another id"
		return
	}
	if _, err := identity.VerifyRoom(d.serverBytes, t, identity.VerifyCheck{Now: now, Floor: d.local}); err != nil {
		d.Refused = "it does not verify as this instance's record over the local one: " + err.Error()
		return
	}
	d.server, d.serverHash = r, r.DigestHex()
}

// openMembers is the members of r with an open span, in words: "instance
// <id>", "agent <instance>/<name>", "login <instance>/<login>".
func openMembers(r *identity.Record) map[string]bool {
	out := map[string]bool{}
	for _, m := range r.Members {
		if !m.Open() {
			continue
		}
		out["instance "+m.Instance] = true
		for _, a := range m.Agents {
			if a.Open() {
				out["agent "+m.Instance+"/"+a.Name] = true
			}
		}
		for _, p := range m.People {
			if p.Open() {
				out["login "+m.Instance+"/"+p.Name] = true
			}
		}
	}
	return out
}

// RecordResult is what a choice did for one room: the rev of the local
// file it wrote, or why it wrote nothing.
type RecordResult struct {
	ID  string
	Rev uint64
	Err error
	// Note is a warning to print with a result that is not an error.
	Note string
}

// errLocalChanged is a local file that changed between the diff and the
// choice.
var errLocalChanged = errors.New("chat records: the local record changed since the difference was read; run the verb again")

// errServerOnlyLive is --accept-server of a live room the server holds
// with no local file, without --force.
var errServerOnlyLive = errors.New("the server holds this live room and no local record exists: it may be a room deleted here more than 30 days ago (its local tombstone is gone), and taking it brings the room and its old messages back; --force takes it")

// errServerOnlyDelete is --keep-local of a live room the server holds with
// no local file, without --force: keeping "no record" deletes the room.
var errServerOnlyDelete = errors.New("the server holds this live room and no local record exists: keep-local deletes this room and its messages on the server; --force deletes it")

// errServerOnlyUnsigned is --keep-local of an id the server lists with a
// record that does not verify as this instance's own: nothing is written.
// A first record of the id sets its cut to now whatever the server holds,
// so a tombstone protects nothing, and each one fills own/.
var errServerOnlyUnsigned = errors.New("the server's record of this id does not verify as this instance's own: nothing is written (a room made here later with this id starts its history at that time)")

// Plan says what the choice (keep: --keep-local, else --accept-server)
// does for d, in words, before anything is written.
func (d *RecordDiff) Plan(keep, force bool) string {
	liveServerOnly := d.local == nil && d.server != nil && !d.server.Deleted
	if !keep {
		switch {
		case d.server == nil:
			return "nothing: the server's record is refused"
		case liveServerOnly && !force:
			return "nothing without --force: taking it brings the room and its messages back"
		case liveServerOnly:
			return "takes the server's record: the room and its messages since its cut come back"
		}
		return fmt.Sprintf("takes the server's record (rev %d) as the local record", d.server.Rev)
	}
	serverLive := d.server != nil && !d.server.Deleted
	switch {
	case d.local == nil && d.server == nil:
		return "nothing: the server's record does not verify as this instance's"
	case liveServerOnly && !force:
		return "nothing without --force: keep-local deletes this room and its messages on the server"
	case liveServerOnly:
		return "deletes this room and its messages on the server (a tombstone)"
	case d.local == nil || d.local.Deleted && !serverLive:
		return "signs a tombstone above the server's record: the room stays deleted"
	case d.local.Deleted:
		return "signs the local tombstone above the server's record: deletes this room and its messages on the server"
	case d.server == nil:
		return "signs the local record above the local rev (the server's record does not verify, its rev is not used)"
	}
	return "signs the local record above the server's rev"
}

// AcceptServer takes the server's record as the local file for each room
// of diffs (as RecordsDiff gave them): only a record that verified as this
// instance's own over the local file. A live room with no local file is
// taken only with in.Force (design 4.1: a forgotten tombstone must not
// bring rows back by itself).
func AcceptServer(in RecordsInput, diffs []RecordDiff) ([]RecordResult, error) {
	recs, err := openRoomRecords(in.RecordsDir)
	if err != nil {
		return nil, err
	}
	t := in.trust()
	out := make([]RecordResult, 0, len(diffs))
	for _, d := range diffs {
		res := RecordResult{ID: d.ID, Rev: d.Server}
		switch {
		case d.Refused != "" || d.server == nil:
			res.Err = fmt.Errorf("chat records: %s: the server's record is refused: %s", d.ID, d.Refused)
		case d.local == nil && !d.server.Deleted && !in.Force:
			res.Err = fmt.Errorf("chat records: %s: %w", d.ID, errServerOnlyLive)
		default:
			if d.local == nil && !d.server.Deleted {
				res.Note = "a room the server held with no local record is back, with every message since its cut"
			}
			res.Err = recs.replaceOwn(t, d)
		}
		out = append(out, res)
	}
	return out, nil
}

// replaceOwn writes the server's record of d as the local file, when the
// local file is still the one d was read against.
func (s *roomRecords) replaceOwn(t identity.Trust, d RecordDiff) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.read(t, d.ID)
	if err != nil {
		return err
	}
	if (cur == nil) != (d.local == nil) || cur != nil && cur.DigestHex() != d.local.DigestHex() {
		return errLocalChanged
	}
	if cur == nil {
		if n, err := s.countFiles(); err != nil {
			return err
		} else if n >= maxOwnRecords {
			return fmt.Errorf("chat records: %d local records; at most %d", n, maxOwnRecords)
		}
	}
	return writePrivateFile(s.own, s.path(d.ID), d.serverBytes)
}

// KeepLocal signs the local content of each room of diffs above the
// server's rev and writes it to the local file, for the broker's repair to
// put at its next start. The server's rev counts only when its record
// verified as this instance's own (signedRev); otherwise the record is
// signed at the local rev plus one and the result says the server holds a
// record this instance did not sign. When the server's record verified and
// its cut is later, the cut rises to it, so a reader whose floor is the
// server's record accepts the new one; spans that ended by then are
// dropped and the others start no earlier. An id with no local file has no
// local content: when the server's record verified it is deleted (a
// tombstone, cut now, only with in.Force for a live room), so the server's
// old rows never come back; when it did not, nothing is written
// (errServerOnlyUnsigned). Tombstones are bounded per run and per day.
func KeepLocal(in RecordsInput, diffs []RecordDiff) ([]RecordResult, error) {
	recs, err := openRoomRecords(in.RecordsDir)
	if err != nil {
		return nil, err
	}
	t := in.trust()
	recent, err := recs.recentTombstones(t, in.Now)
	if err != nil {
		return nil, err
	}
	deletes := 0
	out := make([]RecordResult, 0, len(diffs))
	for _, d := range diffs {
		res := RecordResult{ID: d.ID}
		rev, digest := d.signedRev()
		if d.local == nil && d.server == nil {
			res.Err = fmt.Errorf("chat records: %s: %w", d.ID, errServerOnlyUnsigned)
			out = append(out, res)
			continue
		}
		if d.local == nil && !d.server.Deleted && !in.Force {
			res.Err = fmt.Errorf("chat records: %s: %w", d.ID, errServerOnlyDelete)
			out = append(out, res)
			continue
		}
		if d.server == nil {
			res.Note = "the server's rev is not used, its record is refused (" + d.Refused + "); the rev rises from the local record's"
		}
		var r identity.Record
		switch {
		case d.local == nil || d.local.Deleted:
			if deletes >= keepLocalDeletesPerRun || recent+deletes >= keepLocalDeletesPerDay {
				res.Err = fmt.Errorf("chat records: %s: not deleted: at most %d tombstones in one run and %d in 24 hours (%d signed in the last 24 hours); run it again later",
					d.ID, keepLocalDeletesPerRun, keepLocalDeletesPerDay, recent)
				out = append(out, res)
				continue
			}
			deletes++
			r = identity.NewTombstone(d.ID, 1, signedNow(in.Now), in.Identity.PublicKey())
			if d.local == nil && res.Note == "" {
				res.Note = "no local record: the room and its messages on the server are deleted"
			}
		default:
			r = cloneRecord(d.local)
			if d.server != nil && d.server.Cut.After(r.Cut) {
				raiseCut(&r, d.server.Cut)
			}
		}
		w := ownWrite{
			Me: in.Identity, Trust: t, KeepLocal: true, Now: in.Now,
			Server: serverRec{Known: true, Rev: rev, Digest: digest, Signed: rev > 0},
			Page:   r.Name != "",
		}
		rec, _, err := recs.signOwnOver(w, r, d.local)
		if err == nil {
			res.Rev = rec.Rev
		}
		res.Err = err
		out = append(out, res)
	}
	return out, nil
}

// recentTombstones counts the own tombstones signed in the 24 hours
// before now.
func (s *roomRecords) recentTombstones(t identity.Trust, now time.Time) (int, error) {
	all, err := s.ownIDs(t.Self)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range all {
		r, err := s.ownRecord(t, id)
		if err != nil {
			return 0, err
		}
		if r != nil && r.Deleted && now.Sub(r.Time) < 24*time.Hour {
			n++
		}
	}
	return n, nil
}

// signOwnOver is signOwn when the local file is still prev (nil: still
// none).
func (s *roomRecords) signOwnOver(w ownWrite, r identity.Record, prev *identity.Record) (*identity.Record, []byte, error) {
	cur, err := s.ownRecord(w.Trust, r.ID)
	if err != nil {
		return nil, nil, err
	}
	if (cur == nil) != (prev == nil) || cur != nil && cur.DigestHex() != prev.DigestHex() {
		return nil, nil, errLocalChanged
	}
	return s.signOwn(w, r)
}

// raiseCut moves r's cut up to cut: every span that ended at or before it
// is dropped (an entry too), and every other span starts no earlier.
func raiseCut(r *identity.Record, cut time.Time) {
	r.Cut = cut
	ended := func(s identity.Span) bool { return !s.Open() && !s.Until.After(cut) }
	clamp := func(s *identity.Span) {
		if s.Since.Before(cut) {
			s.Since = cut
		}
	}
	var members []identity.Member
	for _, m := range r.Members {
		if ended(m.Span) {
			continue
		}
		clamp(&m.Span)
		var keys []identity.KeySpan
		for _, k := range m.Keys {
			if !ended(k.Span) {
				clamp(&k.Span)
				keys = append(keys, k)
			}
		}
		m.Keys = keys
		parties := func(l []identity.PartySpan) []identity.PartySpan {
			var out []identity.PartySpan
			for _, p := range l {
				if !ended(p.Span) {
					clamp(&p.Span)
					out = append(out, p)
				}
			}
			return out
		}
		m.Agents, m.People = parties(m.Agents), parties(m.People)
		members = append(members, m)
	}
	r.Members = members
}
