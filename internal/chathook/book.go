package chathook

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	backoffMin = 5 * time.Second
	backoffMax = 5 * time.Minute
	// maxKept and maxKeptBytes bound what a Book keeps.
	maxKept      = 4096
	maxKeptBytes = 16 << 20
)

// Book asks one hook about messages it holds no notes for, and keeps the
// answers. One call at a time; after a failed one it waits before the next:
// for that room alone when the service gave no good answer, since a message
// in it may be why, and for every room when it cannot be reached.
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
	size  int             // of kept, in bytes
	holds map[string]hold // by room id; "" for every room
}

type hold struct {
	fails int
	until time.Time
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

func (k bookKey) size(p page) int {
	n := 256 + len(k.room) + len(k.msg)
	for _, x := range p.notes {
		n += 64 + len(x.ID) + len(x.Match) + len(x.Href) + len(x.Title)
	}
	return n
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
			p.until = b.heldUntil(room.ID) // when the next call may be made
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
	if now.Before(b.heldUntil(room.ID)) {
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
		if b.Report != nil && ((err != nil) != b.failing(room.ID) || a.Dropped > 0) {
			b.Report(err, a.Dropped)
		}
		b.keep(room, part, a, err)
		if err != nil {
			return
		}
	}
}

func (b *Book) failing(room string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.holds[""].fails+b.holds[room].fails > 0
}

// heldUntil is when room may be asked about again. b.mu is held.
func (b *Book) heldUntil(room string) time.Time {
	all, one := b.holds[""].until, b.holds[room].until
	if one.After(all) {
		return one
	}
	return all
}

func (b *Book) keep(room Room, part []Message, a Answer, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if err != nil {
		of := room.ID
		if errors.Is(err, ErrSocket) {
			of = ""
		}
		if b.holds == nil {
			b.holds = map[string]hold{}
		}
		h := b.holds[of]
		b.holds[of] = hold{h.fails + 1, now.Add(min(backoffMin<<min(h.fails, 10), backoffMax))}
		return
	}
	delete(b.holds, "")
	delete(b.holds, room.ID)
	if b.kept == nil {
		b.kept = map[bookKey]page{}
	}
	byID := map[string][]Note{}
	for _, n := range a.Notes {
		byID[n.ID] = append(byID[n.ID], n)
	}
	for _, m := range part {
		k, p := bookKey{room.ID, m.ID, room.Contacts}, page{byID[m.ID], now.Add(a.TTL)}
		b.drop(k)
		if n := k.size(p); len(b.kept) >= maxKept || b.size+n > maxKeptBytes {
			b.makeRoom(now)
		}
		b.kept[k] = p
		b.size += k.size(p)
	}
}

func (b *Book) drop(k bookKey) {
	if p, ok := b.kept[k]; ok {
		b.size -= k.size(p)
		delete(b.kept, k)
	}
}

// makeRoom drops what is old, and everything when that frees less than half.
func (b *Book) makeRoom(now time.Time) {
	for k, p := range b.kept {
		if !p.until.After(now) {
			b.drop(k)
		}
	}
	if len(b.kept) > maxKept/2 || b.size > maxKeptBytes/2 {
		clear(b.kept)
		b.size = 0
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
