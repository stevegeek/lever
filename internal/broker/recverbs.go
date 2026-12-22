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
}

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
	// verify as this instance's own record, or its cut is before the local
	// file's. "" when it can.
	Refused string

	local       *identity.Record
	server      *identity.Record
	serverBytes []byte
	serverHash  string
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
// taking it would change.
func (d *RecordDiff) examine(t identity.Trust, now time.Time) {
	r, err := identity.ParseRecord(d.serverBytes)
	if err != nil {
		d.Refused = "it does not parse: " + err.Error()
		return
	}
	d.server, d.serverHash = r, r.DigestHex()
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
	if _, err := identity.VerifyRoom(d.serverBytes, t, identity.VerifyCheck{Now: now}); err != nil {
		d.Refused = "it does not verify as this instance's record: " + err.Error()
		return
	}
	switch {
	case r.ID != d.ID:
		d.Refused = "it is the record of another id"
	case d.local != nil && r.Cut.Before(d.local.Cut):
		d.Refused = "its cut is before the local record's"
	}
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
}

// errLocalChanged is a local file that changed between the diff and the
// choice.
var errLocalChanged = errors.New("chat records: the local record changed since the difference was read; run the verb again")

// AcceptServer takes the server's record as the local file for each room
// of diffs (as RecordsDiff gave them): only a record that verified as this
// instance's own, whose cut is not before the local file's.
func AcceptServer(in RecordsInput, diffs []RecordDiff) ([]RecordResult, error) {
	recs, err := openRoomRecords(in.RecordsDir)
	if err != nil {
		return nil, err
	}
	t := in.trust()
	out := make([]RecordResult, 0, len(diffs))
	for _, d := range diffs {
		res := RecordResult{ID: d.ID, Rev: d.Server}
		if d.Refused != "" || d.server == nil {
			res.Err = fmt.Errorf("chat records: %s: the server's record is refused: %s", d.ID, d.Refused)
		} else {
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

// KeepLocal signs the local content of each room of diffs at the server's
// rev plus one and writes it to the local file, for the broker's repair to
// put at its next start. When the server's record verified and its cut is
// later, the cut rises to it, so a reader whose floor is the server's
// record accepts the new one; spans that ended by then are dropped and the
// others start no earlier. An id with no local file is left as it is: there
// is no local content to keep (--accept-server takes the server's).
func KeepLocal(in RecordsInput, diffs []RecordDiff) ([]RecordResult, error) {
	recs, err := openRoomRecords(in.RecordsDir)
	if err != nil {
		return nil, err
	}
	t := in.trust()
	out := make([]RecordResult, 0, len(diffs))
	for _, d := range diffs {
		res := RecordResult{ID: d.ID}
		if d.local == nil {
			res.Err = fmt.Errorf("chat records: %s: no local record to keep; left as it is", d.ID)
			out = append(out, res)
			continue
		}
		var r identity.Record
		if d.local.Deleted {
			r = identity.NewTombstone(d.ID, 1, signedNow(in.Now), in.Identity.PublicKey())
		} else {
			r = cloneRecord(d.local)
			if d.server != nil && d.Refused == "" && d.server.Cut.After(r.Cut) {
				raiseCut(&r, d.server.Cut)
			}
		}
		w := ownWrite{
			Me: in.Identity, Trust: t, KeepLocal: true, Now: in.Now,
			Server: serverRec{Known: true, Rev: d.Server, Digest: d.serverHash},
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

// signOwnOver is signOwn when the local file is still prev.
func (s *roomRecords) signOwnOver(w ownWrite, r identity.Record, prev *identity.Record) (*identity.Record, []byte, error) {
	cur, err := s.ownRecord(w.Trust, r.ID)
	if err != nil {
		return nil, nil, err
	}
	if cur == nil || cur.DigestHex() != prev.DigestHex() {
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
