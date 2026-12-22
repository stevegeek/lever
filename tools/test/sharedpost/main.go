// Command sharedpost is a TEST-ONLY tool for lever's shared rooms e2e: it
// plays one member instance of a central chat server over its own
// connection (its identity key). It stands in for a hostile or broken member,
// which the other instances' brokers must drop, and for a member instance with
// no jail at all (tools/test/hub-e2e.sh). Never part of a release
// (.goreleaser.yaml builds ./cmd/* only).
//
// Modes:
//
//	-connect  make the identity in -state if there is none, send its card to
//	          the server (a request its operator approves by fingerprint), and
//	          print "id <uuid>" and "fingerprint <fp>"
//	-read     print the room's messages, one JSON object a line: id, from, to,
//	          text, and with -verify-card whether the signature verifies
//	          against that card's key (for the card's instance's messages)
//	(default) post one message, as an agent chosen on the command line, signed
//	          with the instance's key or with a stranger's; with no -to-agent it
//	          is a whole-room post with no addressee
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/state"
)

type opts struct {
	stateDir, url, cardPath, room, from, toInst, toAgent, signer, text, verifyCard string
	connect, read                                                                  bool
}

func main() {
	var o opts
	flag.StringVar(&o.stateDir, "state", "", "the posting instance's state directory (its identity)")
	flag.StringVar(&o.url, "url", "", "the chat server, https://host:port")
	flag.StringVar(&o.cardPath, "server-card", "", "the server's card file")
	flag.StringVar(&o.room, "room", "", "the shared room's id")
	flag.StringVar(&o.from, "from-agent", "", "the agent the message is from (an agent of the posting instance)")
	flag.StringVar(&o.toInst, "to-instance", "", "the addressed instance's id")
	flag.StringVar(&o.toAgent, "to-agent", "", "the addressed agent; none is a whole-room post with no addressee")
	flag.StringVar(&o.signer, "signer", "own", "own: the instance's key; stranger: a key that is not its")
	flag.StringVar(&o.text, "text", "", "the text")
	flag.BoolVar(&o.connect, "connect", false, "make the identity if needed and ask the server to serve it")
	flag.BoolVar(&o.read, "read", false, "print the room's messages")
	flag.StringVar(&o.verifyCard, "verify-card", "", "with -read: a card whose instance's messages are checked against its key")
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
	if errors.Is(err, identity.ErrNone) && o.connect {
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
	case o.connect:
		ans, err := cl.Connect(ctx, own.Card(identity.KindInstance, "standin", "").Marshal())
		if err != nil {
			return err
		}
		fmt.Printf("id %s\nfingerprint %s\nstate %s\n", own.ID(), own.Fingerprint(), ans.State)
		return nil
	case o.read:
		return read(ctx, cl, o)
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
		if inst, ok := ids.MessageInstance(m.ID); ok && check != nil && inst == check.ID {
			line["verified"] = identity.VerifyMessage(check.PublicKey(), identity.MessageFields{
				ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text,
			}, m.Sig)
		}
		if err := enc.Encode(line); err != nil {
			return err
		}
	}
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
	m.Sig = sig.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
	seq, err := cl.Post(ctx, m)
	if err != nil {
		return err
	}
	fmt.Printf("posted %s seq %d\n", m.ID, seq)
	return nil
}
