// Command sharedpost is a TEST-ONLY tool for lever's chat e2e: it plays one
// member instance of a hub's chat server (chat.serve) over its own keyed
// connection (its identity key, pinned in the hub's chat.serve.instances).
// It stands in for a member instance with no jail at all
// (tools/test/hub-e2e.sh) and for a hostile or broken member, whose posts
// and records the server or the other instances' brokers must refuse
// (tools/test/lima-shared-e2e.sh). Never part of a release
// (.goreleaser.yaml builds ./cmd/* only).
//
// Modes:
//
//	-init     make the identity in -state if there is none, print "id <uuid>"
//	          and "fingerprint <fp>", and with -card-out write its card there
//	          (the card the hub's chat.serve.instances entry names)
//	-read     print the room's messages, one JSON object a line: id, from, to,
//	          text, and with -verify-card whether the signature verifies
//	          against that card's key (for the card's instance's messages);
//	          with files, each one's name, size, sha256 and no_preview
//	-get-file print the file number -file-no of the message with this id in
//	          -room, checked against its signed size and hash
//	-record   print the record of -room the server serves this instance
//	-rooms    print the rooms of -owner the server shows this instance, one
//	          "<id> <rev> <hash>" a line
//	-put-room sign and write a record of a room this instance owns: a new
//	          room (no -room) with -agents of its own and the other instance
//	          of -with-card, listing -with-people and -with-agents of it; with
//	          -room, the server's record of that room signed again at -rev
//	          (0: the server's rev plus one) with -name as its name; with
//	          -delete, a tombstone above the server's rev. -with-key-card
//	          lists the other instance under that card's key instead of its
//	          own. Prints "put <id> rev <n>"
//	(default) post one message, as an agent chosen on the command line, signed
//	          with the instance's key or with a stranger's; with no -to-agent it
//	          is a whole-room post with no addressee; with -files, it carries
//	          these local files, and with -no-preview says not to show them
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/state"
)

type opts struct {
	stateDir, url, cardPath, room, from, toInst, toAgent, toUser, states, offer, signer, text, verifyCard string
	cardOut, owner, name, agents, withCard, withKeyCard, withPeople, withAgents                           string
	files, getFile                                                                                        string
	fileNo                                                                                                int
	rev                                                                                                   uint64
	initID, read, record, rooms, putRoom, del, noPreview                                                  bool
}

func main() {
	var o opts
	flag.StringVar(&o.stateDir, "state", "", "the member instance's state directory (its identity)")
	flag.StringVar(&o.url, "url", "", "the chat server, https://host:port")
	flag.StringVar(&o.cardPath, "server-card", "", "the server's card file (lever identity card --server on the hub)")
	flag.StringVar(&o.room, "room", "", "the room's id")
	flag.StringVar(&o.from, "from-agent", "", "the agent the message is from (an agent of the posting instance)")
	flag.StringVar(&o.toInst, "to-instance", "", "the addressed instance's id")
	flag.StringVar(&o.toAgent, "to-agent", "", "the addressed agent; none is a whole-room post with no addressee")
	flag.StringVar(&o.toUser, "to-user", "", "the addressed person of -to-instance, by login, instead of an agent")
	flag.StringVar(&o.states, "states", "", "report agent=state,... for this instance and print what the server says of -room")
	flag.StringVar(&o.offer, "offer", "", "offer agent=state,... to -to-instance, as taking part in -room when it is given, and print the offers made to this instance")
	flag.StringVar(&o.signer, "signer", "own", "own: the instance's key; stranger: a key that is not its")
	flag.StringVar(&o.text, "text", "", "the text")
	flag.StringVar(&o.files, "files", "", "local files to send with the post, comma separated")
	flag.BoolVar(&o.noPreview, "no-preview", false, "with -files: sign that they are not to be shown in place")
	flag.StringVar(&o.getFile, "get-file", "", "print a file of the message with this id in -room")
	flag.IntVar(&o.fileNo, "file-no", 0, "with -get-file: which file, from 0")
	flag.BoolVar(&o.initID, "init", false, "make the identity if needed and print its id and fingerprint")
	flag.StringVar(&o.cardOut, "card-out", "", "with -init: write the instance's card to this file")
	flag.BoolVar(&o.read, "read", false, "print the room's messages")
	flag.StringVar(&o.verifyCard, "verify-card", "", "with -read: a card whose instance's messages are checked against its key")
	flag.BoolVar(&o.record, "record", false, "print the record of -room")
	flag.BoolVar(&o.rooms, "rooms", false, "print the rooms of -owner")
	flag.StringVar(&o.owner, "owner", "", "with -rooms: the owner instance")
	flag.BoolVar(&o.putRoom, "put-room", false, "sign and write a record of a room this instance owns")
	flag.StringVar(&o.name, "name", "", "with -put-room: the room's name")
	flag.StringVar(&o.agents, "agents", "", "with -put-room: this instance's agents in a new room, comma separated")
	flag.StringVar(&o.withCard, "with-card", "", "with -put-room: the card of the other member instance of a new room")
	flag.StringVar(&o.withKeyCard, "with-key-card", "", "with -put-room: list the other instance under this card's key")
	flag.StringVar(&o.withPeople, "with-people", "", "with -put-room: the other instance's logins, comma separated")
	flag.StringVar(&o.withAgents, "with-agents", "", "with -put-room: the other instance's agents, comma separated")
	flag.Uint64Var(&o.rev, "rev", 0, "with -put-room -room: the rev to sign at (0: the server's plus one)")
	flag.BoolVar(&o.del, "delete", false, "with -put-room -room: write a tombstone")
	flag.Parse()
	if o.stateDir == "" {
		fmt.Fprintln(os.Stderr, "sharedpost: -state is required")
		os.Exit(2)
	}
	if err := run(o); err != nil {
		fmt.Fprintln(os.Stderr, "sharedpost:", err)
		os.Exit(1)
	}
}

func run(o opts) error {
	inst, err := state.State{Dir: o.stateDir}.EnsureInstanceID()
	if err != nil {
		return err
	}
	own, err := identity.Load(identity.Dir(o.stateDir), inst)
	if errors.Is(err, identity.ErrNone) && o.initID {
		held, lerr := identity.Lock(identity.Dir(o.stateDir))
		if lerr != nil {
			return lerr
		}
		own, err = identity.Create(held, inst)
		held.Unlock()
	}
	if err != nil {
		return err
	}
	if o.initID {
		if o.cardOut != "" {
			if err := os.WriteFile(o.cardOut, own.Card(identity.KindInstance, "standin", "").Marshal(), 0o644); err != nil {
				return err
			}
		}
		fmt.Printf("id %s\nfingerprint %s\n", own.ID(), own.Fingerprint())
		return nil
	}
	card, err := readCard(o.cardPath)
	if err != nil {
		return err
	}
	cl, err := chatclient.NewCentral(o.url, card.Pin(), own)
	if err != nil {
		return err
	}
	defer cl.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	switch {
	case o.states != "":
		return states(ctx, cl, o)
	case o.offer != "":
		return offer(ctx, cl, o)
	case o.read:
		return read(ctx, cl, o)
	case o.getFile != "":
		return getFile(ctx, cl, o)
	case o.record:
		raw, err := cl.Record(ctx, o.room)
		if err != nil {
			return err
		}
		fmt.Println(string(raw))
		return nil
	case o.rooms:
		ts, _, err := cl.Rooms(ctx, o.owner, "")
		if err != nil {
			return err
		}
		for _, t := range ts {
			fmt.Printf("%s %d %s\n", t.ID, t.Rev, t.Hash)
		}
		return nil
	case o.putRoom:
		return putRoom(ctx, cl, own, o)
	}
	return post(ctx, cl, own, o)
}

func readCard(path string) (identity.Card, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return identity.Card{}, err
	}
	return identity.ParseCard(raw)
}

// states reports the agents' states of o.states and prints the answer.
func states(ctx context.Context, cl *chatclient.Client, o opts) error {
	req := chatserver.StatesRequest{Agents: map[string]string{}, Rooms: []string{o.room}}
	for _, kv := range strings.Split(o.states, ",") {
		a, st, _ := strings.Cut(kv, "=")
		req.Agents[a] = st
	}
	ans, err := cl.States(ctx, req)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(ans)
}

// offer offers the agents of o.offer to o.toInst and prints the answer.
func offer(ctx context.Context, cl *chatclient.Client, o opts) error {
	mine := chatserver.Offer{Agents: []chatserver.AgentOffer{}}
	var names []string
	for _, kv := range strings.Split(o.offer, ",") {
		a, st, _ := strings.Cut(kv, "=")
		mine.Agents = append(mine.Agents, chatserver.AgentOffer{Name: a, State: st})
		names = append(names, a)
	}
	if o.room != "" {
		mine.Joined = map[string][]string{o.room: names}
	}
	ans, err := cl.Offers(ctx, chatserver.OffersRequest{Offers: map[string]chatserver.Offer{o.toInst: mine}})
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(ans)
}

func read(ctx context.Context, cl *chatclient.Client, o opts) error {
	var check *identity.Card
	if o.verifyCard != "" {
		c, err := readCard(o.verifyCard)
		if err != nil {
			return err
		}
		check = &c
	}
	ms, _, err := cl.History(ctx, o.room, 0, 0, 0)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	for _, m := range ms {
		line := map[string]any{"id": m.ID, "from": m.From, "to": m.To, "text": m.Text}
		if len(m.Files) > 0 {
			line["files"] = m.Files
		}
		if inst, ok := ids.MessageInstance(m.ID); ok && check != nil && inst == check.ID {
			line["verified"] = identity.VerifyMessage(check.PublicKey(), identity.MessageFields{
				ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text, Files: m.Files,
			}, m.Sig)
		}
		if err := enc.Encode(line); err != nil {
			return err
		}
	}
	return nil
}

// getFile prints one file of a message. The reader ends with an error when
// the bytes do not have the signed hash.
func getFile(ctx context.Context, cl *chatclient.Client, o opts) error {
	ms, _, err := cl.History(ctx, o.room, 0, 0, 0)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(ms, func(m msgstore.Message) bool { return m.ID == o.getFile })
	if i < 0 || o.fileNo < 0 || o.fileNo >= len(ms[i].Files) {
		return errors.New("no such file")
	}
	f := ms[i].Files[o.fileNo]
	body, size, err := cl.GetFile(ctx, o.room, f.SHA256, o.getFile)
	if err != nil {
		return err
	}
	defer body.Close()
	if size != f.Size {
		return fmt.Errorf("the server says %d bytes, the message %d", size, f.Size)
	}
	_, err = io.Copy(os.Stdout, body)
	return err
}

// now is the current time in the signed form's precision.
func now() time.Time {
	t, _ := identity.ParseSignedTime(identity.FormatSignedTime(time.Now()))
	return t
}

// names splits a comma-separated list, sorted, with no empty name.
func names(s string) []string {
	var out []string
	for _, n := range strings.Split(s, ",") {
		if n = strings.TrimSpace(n); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

func parties(list []string, at time.Time) []identity.PartySpan {
	var out []identity.PartySpan
	for _, n := range list {
		out = append(out, identity.PartySpan{Name: n, Span: identity.Span{Since: at}})
	}
	return out
}

// putRoom signs and writes a record of a room this instance owns.
func putRoom(ctx context.Context, cl *chatclient.Client, own *identity.Identity, o opts) error {
	at := now()
	var rec identity.Record
	switch {
	case o.room != "":
		raw, err := cl.Record(ctx, o.room)
		if err != nil {
			return err
		}
		cur, err := identity.ParseRecord(raw)
		if err != nil {
			return err
		}
		rev := o.rev
		if rev == 0 {
			rev = cur.Rev + 1
		}
		if o.del {
			rec = identity.NewTombstone(cur.ID, rev, at, own.PublicKey())
			break
		}
		rec = *cur
		rec.Rev, rec.Time, rec.Name, rec.Sig = rev, at, o.name, nil
	default:
		var buf [16]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return err
		}
		rec = identity.Record{ID: ids.Room(own.ID(), ids.PageSlot(hex.EncodeToString(buf[:]))), Rev: 1, Time: at, Cut: at, Name: o.name}
		rec.Members = append(rec.Members, identity.Member{Instance: own.ID(), Span: identity.Span{Since: at},
			Keys:   []identity.KeySpan{{Key: own.PublicKey(), Span: identity.Span{Since: at}}},
			Agents: parties(names(o.agents), at)})
		if o.withCard != "" {
			other, err := readCard(o.withCard)
			if err != nil {
				return err
			}
			key := other.PublicKey()
			if o.withKeyCard != "" {
				kc, err := readCard(o.withKeyCard)
				if err != nil {
					return err
				}
				key = kc.PublicKey()
			}
			rec.Members = append(rec.Members, identity.Member{Instance: other.ID, Span: identity.Span{Since: at},
				Keys:   []identity.KeySpan{{Key: ed25519.PublicKey(key), Span: identity.Span{Since: at}}},
				Agents: parties(names(o.withAgents), at), People: parties(names(o.withPeople), at)})
		}
		slices.SortFunc(rec.Members, func(a, b identity.Member) int { return strings.Compare(a.Instance, b.Instance) })
	}
	b, err := own.SignRoom(rec)
	if err != nil {
		return err
	}
	rev, err := cl.PutRecord(ctx, b)
	if err != nil {
		return err
	}
	fmt.Printf("put %s rev %d\n", rec.ID, rev)
	return nil
}

func post(ctx context.Context, cl *chatclient.Client, own *identity.Identity, o opts) error {
	sig := own
	if o.signer == "stranger" {
		dir, err := os.MkdirTemp("", "sharedpost-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		si, err := state.State{Dir: dir}.EnsureInstanceID()
		if err != nil {
			return err
		}
		held, err := identity.Lock(identity.Dir(dir))
		if err != nil {
			return err
		}
		defer held.Unlock()
		if sig, err = identity.Create(held, si); err != nil {
			return err
		}
	}
	id, _ := ids.NewMessage(own.ID())
	m := msgstore.Message{ID: id, Room: o.room, From: "agent:" + ids.Agent(own.ID(), o.from), Kind: msgstore.KindMsg,
		Text: o.text, Time: time.Now().UTC()}
	if o.toAgent != "" {
		to := "agent:" + ids.Agent(o.toInst, o.toAgent)
		m.To, m.States = []string{to}, map[string]string{to: msgstore.StatePending}
	}
	if o.toUser != "" {
		m.To = []string{"user:" + ids.Person(o.toInst, o.toUser)} // a person has no delivery state
	}
	for _, p := range names(o.files) {
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		f := msgstore.File{Name: filepath.Base(p), Size: int64(len(raw)), SHA256: hex.EncodeToString(sum[:]), NoPreview: o.noPreview}
		if err := cl.PutFile(ctx, o.room, f.SHA256, f.Size, bytes.NewReader(raw)); err != nil {
			return err
		}
		m.Files = append(m.Files, f)
	}
	m.Sig = sig.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text, Files: m.Files})
	seq, err := cl.Post(ctx, m)
	if err != nil {
		return err
	}
	fmt.Printf("posted %s seq %d\n", m.ID, seq)
	return nil
}
