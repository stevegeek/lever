package broker

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/sentledger"
)

// sentRecord opens the sent ledger on first use and again after a failure,
// so a directory fixed while the broker runs is picked up.
type sentRecord struct {
	dir string // "" = off: the state directory is inside the tree

	mu     sync.Mutex
	ledger *sentledger.Ledger
}

var errSentOff = errors.New("the sent ledger is off: the state directory is inside the tree")

func (s *sentRecord) get(now time.Time) (*sentledger.Ledger, error) {
	if s.dir == "" {
		return nil, errSentOff
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ledger == nil {
		l, err := sentledger.Open(s.dir, now)
		if err != nil {
			return nil, err
		}
		s.ledger = l
	}
	return s.ledger, nil
}

const sendTimeout = time.Minute

// heldNote is the answer's note for a send the hub held (agentrt.ErrMessageHeld):
// the recipient stopped running between the broker's phase read and the
// send. The hub's hold has its own rules, not the broker queue's: it expires
// after a day by default and tells a user sender nothing when it does, and
// the message may arrive before or after messages the broker queued.
const heldNote = "The recipient stopped running as the message went out, so the hub holds it and delivers it when the recipient next runs. " +
	"It is not in lever's queue (`msg list` does not show it); if the recipient does not run within about a day, the hub drops it without telling you."

// errNotRecorded: a send that cannot be recorded is not made, since it could
// never verify.
var errNotRecorded = errors.New("cannot record the message")

// refLine is the first line of every lever message: the marker (a hint, never
// evidence) and the ref message_verify looks it up by.
func refLine(marker, ref string) string {
	if ref == "" {
		return marker
	}
	return marker + " ref=" + ref
}

// sendRecorded records a send, then makes it; a send whose record cannot be
// written is not made. A scion error still leaves a verifiable record: the
// hub may have delivered the bytes. With the ledger off the send goes out
// unrecorded and every verify answers unavailable.
func (b *Broker) sendRecorded(ctx context.Context, recipientCN, slug, kind string, compose func(ref string) string, o agentrt.MsgOpts) (string, error) {
	return b.sendRecordedPost(ctx, recipientCN, slug, kind, nil, compose, o)
}

// sendRecordedPost is sendRecorded for a room post, whose record names it.
// A room post is never sent unrecorded: with the ledger off it fails closed
// (errNotRecorded).
//
// It first waits its turn at the agent's pane (paneLock: while a web
// terminal session holds the keyboard), before anything is recorded; when
// the wait is given up (errPaneWait) nothing was recorded or sent.
func (b *Broker) sendRecordedPost(ctx context.Context, recipientCN, slug, kind string, post *sentledger.Post, compose func(ref string) string, o agentrt.MsgOpts) (string, error) {
	release, err := b.paneLock(ctx, slug)
	if err != nil {
		return "", err
	}
	defer release()
	e, err := b.beginSend(recipientCN, slug, kind, post, compose)
	if errors.Is(err, errSentOff) && post != nil {
		return "", errNotRecorded
	}
	if errors.Is(err, errSentOff) {
		o.Body = compose("")
		return "", b.paste(ctx, slug, o)
	}
	if err != nil {
		return "", err
	}
	return e.ID, b.finishSendLocked(ctx, e, o)
}

// beginSend writes the record of a send before it is made: a fresh ref, the
// body compose builds around it, and the "send" line. It returns errSentOff
// when the ledger is off (the state directory is inside the tree), and
// errNotRecorded for any other failure, in which case nothing may be sent.
// post names the room post the send delivers (nil for none).
func (b *Broker) beginSend(recipientCN, slug, kind string, post *sentledger.Post, compose func(ref string) string) (sentledger.Sent, error) {
	led, err := b.sent.get(time.Now())
	if errors.Is(err, errSentOff) {
		b.audit("msg", recipientCN, "error", "send "+kind+" unrecorded: "+err.Error())
		return sentledger.Sent{}, errSentOff
	}
	if err != nil {
		b.audit("msg", recipientCN, "error", "send "+kind+": "+err.Error())
		return sentledger.Sent{}, errNotRecorded
	}
	id, err := sentledger.NewID()
	if err != nil {
		b.audit("msg", recipientCN, "error", "send "+kind+": "+err.Error())
		return sentledger.Sent{}, errNotRecorded
	}
	e := sentledger.Sent{ID: id, Recipient: recipientCN, Slug: slug, Kind: kind, Body: compose(id), Before: time.Now(), Post: post}
	if err := led.Begin(e); err != nil {
		b.audit("msg", recipientCN, "error", "send "+kind+": "+err.Error())
		return sentledger.Sent{}, errNotRecorded
	}
	return e, nil
}

// finishSend makes a send beginSend recorded, with the recorded body, under
// sendTimeout, and records its end. A failure to record the end is audited
// only: the record already lets the recipient verify the message.
//
// It waits its turn at the agent's pane first (paneLock), outside
// sendTimeout; a wait given up is errPaneWait, and nothing is sent.
func (b *Broker) finishSend(ctx context.Context, e sentledger.Sent, o agentrt.MsgOpts) error {
	release, err := b.paneLock(ctx, e.Slug)
	if err != nil {
		return err
	}
	defer release()
	return b.finishSendLocked(ctx, e, o)
}

// finishSendLocked is finishSend for a caller that holds the pane lock.
func (b *Broker) finishSendLocked(ctx context.Context, e sentledger.Sent, o agentrt.MsgOpts) error {
	o.Body = e.Body
	mctx, cancel := context.WithTimeout(ctx, sendTimeout)
	merr := b.paste(mctx, e.Slug, o)
	cancel()
	if e.ID == "" {
		return merr // an unrecorded send (no ledger)
	}
	led, err := b.sent.get(time.Now())
	if err == nil {
		err = led.Done(e, time.Now(), merr == nil || errors.Is(merr, agentrt.ErrMessageHeld))
	}
	if err != nil {
		b.audit("msg", e.Recipient, "error", "send "+e.Kind+" "+e.ID+": recording the end: "+err.Error())
	}
	return merr
}

// deliver makes one delivery through the runtime, in the pane lock: it
// waits while a web terminal session holds the agent's keyboard (plan 3.6),
// and no typed key lands inside its paste. Given up when ctx ends or the
// broker stops (errPaneWait): nothing is sent.
func (b *Broker) deliver(ctx context.Context, slug string, o agentrt.MsgOpts) error {
	release, err := b.paneLock(ctx, slug)
	if err != nil {
		return err
	}
	defer release()
	return b.paste(ctx, slug, o)
}

// paste is one delivery through the runtime; the caller holds the pane
// lock. A failed delivery to an agent on the event log is logged as
// DELIVERY_FAILED, with fixed text: the runtime's error is never an agent's
// to read. A message the hub holds is not a failure.
func (b *Broker) paste(ctx context.Context, slug string, o agentrt.MsgOpts) error {
	err := b.runtime.Message(ctx, o)
	if err == nil || errors.Is(err, agentrt.ErrMessageHeld) || !b.eventLogWired() {
		return err
	}
	if id, _, ok := b.activity.Record(slug); ok && id != "" {
		b.logAgentEvent(AgentEvent{AgentID: id, Agent: slug, Status: EventDeliveryFailed,
			Message: "a message to the agent could not be delivered", Source: EventSourceLever})
	}
	return err
}
