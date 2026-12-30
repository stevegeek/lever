package chathook

import (
	"context"
	"maps"
	"sync"
	"time"
)

const (
	backoffMin = 5 * time.Second
	backoffMax = 5 * time.Minute
	// maxKept bounds the messages whose notes a Book keeps.
	maxKept = 4096
)

// Book asks one hook about messages it holds no notes for, and keeps the
// answers. One call at a time; after a failed one it waits before the next.
type Book struct {
	Client *Client
	Now    func() time.Time // tests; nil: time.Now
	// Report, when set, is told when calls start to fail, when they work
	// again (nil), and of an answer with notes that broke a rule.
	Report func(err error, dropped int)

	call chan struct{} // held during a call
	once sync.Once

	mu    sync.Mutex
	kept  map[bookKey]page
	fails int
	hold  time.Time
}

// bookKey: whether the room holds a contact is part of it, since a service
// may say less there.
type bookKey struct {
	room, msg string
	contacts  bool
}

type page struct {
	notes []Note
	until time.Time
}

func (b *Book) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// Notes is what the hook adds to each of msgs it answered for, and when to
// ask again: at the first answer to grow old, or after a failure. It waits
// for a call under way.
func (b *Book) Notes(ctx context.Context, room Room, msgs []Message) (notes map[string][]Note, again time.Duration) {
	b.once.Do(func() { b.call = make(chan struct{}, 1) })
	if len(b.missing(room, msgs)) > 0 {
		select {
		case b.call <- struct{}{}:
			b.fill(ctx, room, msgs)
			<-b.call
		case <-ctx.Done():
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	soonest := now.Add(MaxTTL)
	notes = map[string][]Note{}
	for _, m := range msgs {
		p, ok := b.kept[bookKey{room.ID, m.ID, room.Contacts}]
		if !ok || !p.until.After(now) {
			p.until = b.hold // when the next call may be made
		} else {
			notes[m.ID] = p.notes
		}
		if p.until.Before(soonest) {
			soonest = p.until
		}
	}
	return notes, max(soonest.Sub(now), backoffMin)
}

// missing is the messages with no fresh notes; none during a hold.
func (b *Book) missing(room Room, msgs []Message) []Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if now.Before(b.hold) {
		return nil
	}
	var out []Message
	for _, m := range msgs {
		if p, ok := b.kept[bookKey{room.ID, m.ID, room.Contacts}]; !ok || !p.until.After(now) {
			out = append(out, m)
		}
	}
	return out
}

// fill calls the hook for what is missing, newest last, in as many calls as
// it takes. b.call is held.
func (b *Book) fill(ctx context.Context, room Room, msgs []Message) {
	for part := range parts(b.missing(room, msgs)) {
		a, err := b.Client.Annotate(ctx, room, part)
		if err != nil && ctx.Err() != nil {
			return // the reader left: nothing is known of the service
		}
		if b.Report != nil && ((err != nil) != b.failing() || a.Dropped > 0) {
			b.Report(err, a.Dropped)
		}
		b.keep(room, part, a, err)
		if err != nil {
			return
		}
	}
}

func (b *Book) failing() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.fails > 0
}

func (b *Book) keep(room Room, part []Message, a Answer, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if err != nil {
		b.hold = now.Add(min(backoffMin<<min(b.fails, 10), backoffMax))
		b.fails++
		return
	}
	b.fails, b.hold = 0, time.Time{}
	if b.kept == nil {
		b.kept = map[bookKey]page{}
	}
	if len(b.kept)+len(part) > maxKept {
		maps.DeleteFunc(b.kept, func(_ bookKey, p page) bool { return !p.until.After(now) })
	}
	if len(b.kept)+len(part) > maxKept {
		clear(b.kept)
	}
	byID := map[string][]Note{}
	for _, n := range a.Notes {
		byID[n.ID] = append(byID[n.ID], n)
	}
	for _, m := range part {
		b.kept[bookKey{room.ID, m.ID, room.Contacts}] = page{byID[m.ID], now.Add(a.TTL)}
	}
}

// parts cuts msgs into calls within MaxMessages and MaxRequest. JSON may
// write a byte of text as six.
func parts(msgs []Message) func(yield func([]Message) bool) {
	return func(yield func([]Message) bool) {
		start, size := 0, 0
		for i, m := range msgs {
			n := 6*(len(m.Text)+len(m.From)+len(m.Instance)) + 256
			if i > start && (i-start == MaxMessages || size+n > MaxRequest-4096) {
				if !yield(msgs[start:i]) {
					return
				}
				start, size = i, 0
			}
			size += n
		}
		if start < len(msgs) {
			yield(msgs[start:])
		}
	}
}
