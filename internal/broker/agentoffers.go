package broker

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/termsafe"
)

// Every offersEvery this broker tells each instance it pins, through the
// chat server, which of its agents that instance's rooms may have (its
// join.agents, and no other agent), and learns what each of them offers.
// What the others offered last is kept in a file, so a page can still list
// the agents of an instance that sleeps.
//
// An offer only helps an operator pick: a room made here names no agent its
// instance does not offer, and the other instance still decides by its own
// join which agents take part.

const (
	offersEvery = 15 * time.Second
	// offersFresh is how old an offer may be while its instance counts as
	// connected.
	offersFresh = time.Minute
	// offersJoinGrace is how long after an agent was put in a room it may
	// take no part before the page says so: its instance looks once in
	// joinEvery, and reports after that.
	offersJoinGrace = 3 * time.Minute
	// offersKeep is how old the times in the file may be.
	offersKeep = 5 * time.Minute
	// offersBody bounds the offers of one call; the rest of the body is
	// room for the ids and the empty offers of those that do not fit.
	offersBody    = chatserver.MaxBody * 3 / 4
	offersFile    = "offers.json"
	maxOffersFile = 8 << 20
)

// What NotJoined says of an agent of another instance in a room made here.
const (
	NotJoinedNoAgent = "no-agent"   // its instance offers no agent of the name
	NotJoinedYet     = "not-joined" // its instance offers it, and it takes no part
)

// offersClient is a chat client that carries offers (a test fake may not).
type offersClient interface {
	Offers(ctx context.Context, req chatserver.OffersRequest) (chatserver.OffersAnswer, error)
}

// keptOffer is the last offer of an instance, and when it was made.
type keptOffer struct {
	At    time.Time        `json:"at"`
	Offer chatserver.Offer `json:"offer"`
}

// agentOffers is what the other instances offered last.
type agentOffers struct {
	mu   sync.Mutex
	from map[string]keptOffer // nil until read from the file
	hold time.Time            // no call before this
	kept time.Time            // when the file was last written
}

func (b *Broker) offersPath() (dir, file string) {
	dir = filepath.Dir(b.recRooms.rs.records.own)
	return dir, filepath.Join(dir, offersFile)
}

// loadLocked reads the kept offers once. A file that does not read is
// started again: every connected instance offers anew.
func (o *agentOffers) loadLocked(b *Broker) {
	if o.from != nil {
		return
	}
	o.from = map[string]keptOffer{}
	_, p := b.offersPath()
	raw, err := readPrivateFile(p, maxOffersFile)
	if err == nil {
		err = json.Unmarshal(raw, &o.from)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		b.audit("rooms", "broker", "error", "agent offers: "+err.Error())
	}
	if o.from == nil {
		o.from = map[string]keptOffer{}
	}
	for inst, k := range o.from {
		if !k.Offer.Valid() {
			delete(o.from, inst)
		} else if now := b.now(); k.At.After(now) { // the clock went back since
			k.At = now.Add(-offersFresh - time.Second)
			o.from[inst] = k
		}
	}
}

// offerOf is the last offer of inst; ok false when it never made one.
func (b *Broker) offerOf(inst string) (keptOffer, bool) {
	o := &b.offers
	o.mu.Lock()
	defer o.mu.Unlock()
	o.loadLocked(b)
	k, ok := o.from[inst]
	return k, ok
}

func (b *Broker) offerFresh(k keptOffer) bool { return b.now().Sub(k.At) <= offersFresh }

// offersPass makes this instance's offers once and keeps those made to it.
func (b *Broker) offersPass(ctx context.Context) {
	oc, ok := b.chat.(offersClient)
	pins := b.recRooms.pinned()
	if !ok || !b.central {
		return
	}
	pins = pins[:min(len(pins), chatserver.MaxOffers)]
	o := &b.offers
	o.mu.Lock()
	held := b.now().Before(o.hold)
	o.mu.Unlock()
	if held {
		return
	}
	mine, ok := b.ownOffers(ctx, pins)
	if !ok {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, chatCallTimeout)
	defer cancel()
	ans, err := oc.Offers(cctx, chatserver.OffersRequest{Offers: mine, Ask: pins})
	o.mu.Lock()
	defer o.mu.Unlock()
	if err != nil {
		if ce := (*chatclient.Error)(nil); errors.As(err, &ce) && ce.Status == http.StatusNotFound {
			o.hold = b.now().Add(statesRetry) // a server from before this route
		}
		return
	}
	o.loadLocked(b)
	now, changed := b.now(), false
	for inst, m := range ans.Instances {
		if !slices.Contains(pins, inst) {
			continue // an instance this one does not pin says nothing here
		}
		for i := range m.Offer.Agents {
			m.Offer.Agents[i].Label = offerLabel(m.Offer.Agents[i].Label)
		}
		was, had := o.from[inst]
		k := keptOffer{At: now.Add(-time.Duration(m.Age) * time.Second).UTC(), Offer: m.Offer}
		if had && k.At.Before(was.At) && !was.At.After(now) {
			continue
		}
		changed = changed || !had || !sameOffer(was.Offer, k.Offer)
		o.from[inst] = k
	}
	for inst := range o.from {
		if !slices.Contains(pins, inst) {
			delete(o.from, inst)
			changed = true
		}
	}
	// The times alone are written less often: only a restart reads them.
	if changed || len(o.from) > 0 && now.Sub(o.kept) > offersKeep {
		o.kept = now
		dir, p := b.offersPath()
		raw, err := json.Marshal(o.from)
		if err == nil {
			err = writePrivateFile(dir, p, raw)
		}
		if err != nil {
			b.audit("rooms", "broker", "error", "agent offers: "+err.Error())
		}
	}
}

// sameOffer reports whether a and b offer the same agents, whatever these
// do now, in the same rooms.
func sameOffer(a, b chatserver.Offer) bool {
	return slices.EqualFunc(a.Agents, b.Agents, func(x, y chatserver.AgentOffer) bool { return x.Name == y.Name && x.Label == y.Label }) &&
		maps.EqualFunc(a.Joined, b.Joined, slices.Equal[[]string])
}

// offerLabel is another instance's label of an agent as a page may show it.
func offerLabel(s string) string {
	s = strings.TrimSpace(termsafe.Sanitize(s))
	if checkLabel(s) != nil {
		return ""
	}
	return s
}

// ownOffers is this instance's offer to each of pins; ok false while its
// agents cannot be read. An instance with no join gets an empty one.
func (b *Broker) ownOffers(ctx context.Context, pins []string) (map[string]chatserver.Offer, bool) {
	set := b.recRooms.set()
	if set == nil {
		return nil, false
	}
	states := map[string]string{}
	if b.runtime != nil {
		lctx, cancel := context.WithTimeout(ctx, msgPhaseTimeoutDefault)
		defer cancel()
		agents, err := b.runtime.List(lctx, b.instanceProject)
		if err != nil {
			return nil, false
		}
		for _, a := range agents {
			states[a.Slug] = stateWord(a)
		}
	}
	joined := b.recRooms.foreign.Load()
	out, size := map[string]chatserver.Offer{}, 0
	for _, to := range pins {
		o := chatserver.Offer{Agents: []chatserver.AgentOffer{}}
		offered := map[string]bool{}
		for _, a := range set.JoinAgents(to) {
			if offered[a] {
				continue
			}
			if len(o.Agents) == chatserver.MaxOfferAgents {
				o.Partial = true
				break
			}
			offered[a] = true
			ao := chatserver.AgentOffer{Name: a, State: cmp.Or(states[a], chatserver.AgentStopped)}
			if rec, ok := b.workers.record(a); ok {
				ao.Label = cmp.Or(rec.Label, rec.Template)
			}
			o.Agents = append(o.Agents, ao)
		}
		// Until a pass read the rooms of to, which of them its agents are in
		// is not known.
		if !joined.complete(to) {
			o.Partial = true
		}
		if joined != nil {
			for _, k := range joined.keys {
				jr := joined.rooms[k]
				if jr.owner != to {
					continue
				}
				if len(o.Joined) == chatserver.MaxOfferRooms {
					o.Partial = true
					break
				}
				in := slices.DeleteFunc(slices.Clone(jr.agents), func(a string) bool { return !offered[a] })
				if len(in) > 0 {
					if o.Joined == nil {
						o.Joined = map[string][]string{}
					}
					o.Joined[jr.id] = in
				}
			}
		}
		raw, err := json.Marshal(o)
		if err != nil || size+len(raw) > offersBody {
			// Said to be partial, so that it reads as no agent gone.
			o = chatserver.Offer{Agents: []chatserver.AgentOffer{}, Partial: true}
		} else {
			size += len(raw)
		}
		out[to] = o
	}
	return out, true
}

// complete reports whether the last pass read every room that owner lists
// this instance in.
func (s *joinedSnap) complete(owner string) bool {
	if s == nil {
		return false
	}
	o, ok := s.owners[owner]
	return ok && o.Error == "" && !o.Unresolved && o.Refused["fetch"] == 0 && o.Refused["fetch budget"] == 0
}

// notJoined is why agent of inst takes no part in the room of rec, which
// this instance owns, by the last offer of inst: NotJoinedNoAgent,
// NotJoinedYet, or "" when it does or nothing is known.
func (b *Broker) notJoined(rec *identity.Record, inst, agent string) string {
	if rec.Owner() != b.chatID.ID() {
		return ""
	}
	k, ok := b.offerOf(inst)
	if !ok {
		return ""
	}
	if k.Offer.Partial {
		return ""
	}
	if !slices.ContainsFunc(k.Offer.Agents, func(a chatserver.AgentOffer) bool { return a.Name == agent }) {
		return NotJoinedNoAgent
	}
	if slices.Contains(k.Offer.Joined[rec.ID], agent) {
		return ""
	}
	for _, sp := range rec.PartySpans(ids.Party{Kind: ids.KindAgent, Instance: inst, Name: agent}) {
		if sp.Open() && k.At.Sub(sp.Since) > offersJoinGrace {
			return NotJoinedYet
		}
	}
	return ""
}

// offeredOK refuses the agents of inst that it does not offer. With no
// offer of it, no name can be checked, and none is taken.
func (b *Broker) offeredOK(inst string, agents []string) *refusal {
	k, ok := b.offerOf(inst)
	if !ok {
		return roomRefusal(http.StatusConflict, ReasonRoomUnchecked, "that instance has not said which agents it offers: it must connect once, with a lever that does")
	}
	for _, a := range agents {
		if !slices.ContainsFunc(k.Offer.Agents, func(x chatserver.AgentOffer) bool { return x.Name == a }) {
			return roomRefusal(http.StatusConflict, ReasonRoomNotOffered, "that instance offers no agent "+boundedLogin(a))
		}
	}
	return nil
}
