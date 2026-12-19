// Command sharedpost is a TEST-ONLY tool for lever's shared rooms e2e: it
// posts one message into a shared room on a central chat server over an
// instance's own connection (its identity key), as an agent chosen on the
// command line and signed with the instance's key or with a stranger's. It
// stands in for a hostile or broken member, which the other instances' brokers
// must drop. Never part of a release (.goreleaser.yaml builds ./cmd/* only).
package main

import (
	"context"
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

func main() {
	stateDir := flag.String("state", "", "the posting instance's state directory (its identity)")
	url := flag.String("url", "", "the chat server, https://host:port")
	cardPath := flag.String("server-card", "", "the server's card file")
	room := flag.String("room", "", "the shared room's id")
	from := flag.String("from-agent", "", "the agent the message is from (an agent of the posting instance)")
	toInst := flag.String("to-instance", "", "the addressed instance's id")
	toAgent := flag.String("to-agent", "", "the addressed agent")
	signer := flag.String("signer", "own", "own: the instance's key; stranger: a key that is not its")
	text := flag.String("text", "", "the text")
	flag.Parse()
	if *stateDir == "" {
		fmt.Fprintln(os.Stderr, "sharedpost: -state is required")
		os.Exit(2)
	}
	if err := run(*stateDir, *url, *cardPath, *room, *from, *toInst, *toAgent, *signer, *text); err != nil {
		fmt.Fprintln(os.Stderr, "sharedpost:", err)
		os.Exit(1)
	}
}

func run(stateDir, url, cardPath, room, from, toInst, toAgent, signer, text string) error {
	inst, err := state.State{Dir: stateDir}.EnsureInstanceID()
	if err != nil {
		return err
	}
	own, err := identity.Load(identity.Dir(stateDir), inst)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(cardPath)
	if err != nil {
		return err
	}
	card, err := identity.ParseCard(raw)
	if err != nil {
		return err
	}
	cl, err := chatclient.NewCentral(url, card.Pin(), own)
	if err != nil {
		return err
	}
	defer cl.Close()
	sig := own
	if signer == "stranger" {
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
	to := "agent:" + ids.Agent(toInst, toAgent)
	m := msgstore.Message{ID: id, Room: room, From: "agent:" + ids.Agent(own.ID(), from), Kind: msgstore.KindMsg,
		To: []string{to}, Text: text, Time: time.Now().UTC(), States: map[string]string{to: msgstore.StatePending}}
	m.Sig = sig.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	seq, err := cl.Post(ctx, m)
	if err != nil {
		return err
	}
	fmt.Printf("posted %s seq %d\n", m.ID, seq)
	return nil
}
