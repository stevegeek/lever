package remoteproxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/stevegeek/lever/v2/internal/webpush"
)

// The push store: subscriptions per login and, per (login, agent), the
// newest message a push decision covered. A 0600 file only the proxy writes:
// a subscription can put a notification on a device, and an endpoint belongs
// to one login only.

const (
	pushKeyFile     = "vapid.key"
	pushStoreFile   = "subscriptions.json"
	pushStatusFile  = "status.json"
	maxSubsPerLogin = 5
	maxPushStore    = 1 << 20
)

type PushSub struct {
	webpush.Subscription
	Created time.Time `json:"created"`
}

// PushMark is the newest row a (login, agent) decision covered.
type PushMark struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

type pushLogin struct {
	Subs []PushSub           `json:"subs"`
	Seen map[string]PushMark `json:"seen,omitempty"`
	// Opened is the rooms of another owner the login opened on this page
	// (its read route succeeded there), oldest first: no push for such a
	// room before but one (Knocked). Kept here, not taken from the chat
	// server's read mark, which that server or the room's owner could set.
	Opened []string `json:"opened,omitempty"`
	// Knocked is the rooms of another owner that pushed once and are not
	// opened yet, oldest first: silent until the login opens them.
	Knocked []string `json:"knocked,omitempty"`
	// Knocks is when each owner instance spent its knocks, in Unix seconds.
	// It outlives the rooms, so deleting a room and making it again gives
	// no new knock.
	Knocks map[string][]int64 `json:"knocks,omitempty"`
}

const (
	// maxOpened bounds a login's opened and knocked rooms together; the
	// oldest knocked room goes first, then the oldest opened one.
	maxOpened = 512
	// maxKnocks is how many unopened rooms of one owner may push to a login
	// in knockWindow.
	maxKnocks   = 10
	knockWindow = 24 * time.Hour
	// maxKnockOwners bounds the owners counted for a login (config pins at
	// most 64 instances): one more gets no knock, as dropping another's
	// count would give that one its knocks back.
	maxKnockOwners = 64
)

// maxSeen bounds a login's push marks, one for each room; the one of the
// oldest message goes first. A room with no mark is read again, and never
// pushes on a catch-up.
const maxSeen = 512

type pushFile struct {
	V      int                   `json:"v"`
	Logins map[string]*pushLogin `json:"logins"`
}

type PushStore struct {
	path string
	now  func() time.Time
	mu   sync.Mutex
	f    pushFile
}

var (
	// ErrBadPushStore reports a store file that is not one (truncated or edited).
	ErrBadPushStore      = errors.New("the push store is not a lever push store")
	errPushEndpointTaken = errors.New("another login holds this endpoint with other keys")
	errPushStoreFull     = fmt.Errorf("the push store would be larger than %d bytes", maxPushStore)
)

// checkPrivateDir: dir must be this user's, private, and not a link.
func checkPrivateDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 || ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s: not a private directory of this user (want 0700)", dir)
	}
	return nil
}

// OpenPushStore opens (creating dir 0700) the store and forgets every
// login not in logins: a login removed from allowed_users gets no push.
func OpenPushStore(dir string, logins []string) (*PushStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := checkPrivateDir(dir); err != nil {
		return nil, err
	}
	s := &PushStore{path: filepath.Join(dir, pushStoreFile), now: time.Now, f: pushFile{V: 1, Logins: map[string]*pushLogin{}}}
	b, err := webpush.ReadPrivateFile(s.path, maxPushStore)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if json.Unmarshal(b, &s.f) != nil || s.f.V != 1 || s.f.Logins == nil {
			return nil, fmt.Errorf("%s: %w", s.path, ErrBadPushStore)
		}
	}
	gone := false
	for l := range s.f.Logins {
		if !slices.Contains(logins, l) || s.f.Logins[l] == nil {
			delete(s.f.Logins, l)
			gone = true
		}
	}
	if gone {
		if err := s.save(s.f); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *PushStore) save(f pushFile) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	// OpenPushStore refuses a larger file, and with it every subscription.
	if len(b) > maxPushStore {
		return errPushStoreFull
	}
	return webpush.WritePrivateFile(s.path, b)
}

// update writes a changed copy first: a failed write leaves memory matching
// the file.
func (s *PushStore) update(change func(f *pushFile) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := json.Marshal(s.f)
	if err != nil {
		return err
	}
	var next pushFile
	if err := json.Unmarshal(b, &next); err != nil {
		return err
	}
	if next.Logins == nil {
		next.Logins = map[string]*pushLogin{}
	}
	if err := change(&next); err != nil {
		return err
	}
	if err := s.save(next); err != nil {
		return err
	}
	s.f = next
	return nil
}

func entry(f *pushFile, login string) *pushLogin {
	e := f.Logins[login]
	if e == nil {
		e = &pushLogin{}
		f.Logins[login] = e
	}
	return e
}

// Add stores sub for login, replacing the same endpoint and keeping the
// newest maxSubsPerLogin. Another login's endpoint moves only with the same
// keys (the same browser subscription); otherwise errPushEndpointTaken, so
// knowing an endpoint cannot take another login's notifications.
func (s *PushStore) Add(login string, sub webpush.Subscription) error {
	now := s.now().UTC()
	return s.update(func(f *pushFile) error {
		for l, e := range f.Logins {
			for _, x := range e.Subs {
				if l != login && x.Endpoint == sub.Endpoint && (x.P256DH != sub.P256DH || x.Auth != sub.Auth) {
					return errPushEndpointTaken
				}
			}
		}
		for _, e := range f.Logins {
			e.Subs = slices.DeleteFunc(e.Subs, func(x PushSub) bool { return x.Endpoint == sub.Endpoint })
		}
		e := entry(f, login)
		e.Subs = append(e.Subs, PushSub{Subscription: sub, Created: now})
		slices.SortStableFunc(e.Subs, func(a, b PushSub) int { return a.Created.Compare(b.Created) })
		if n := len(e.Subs); n > maxSubsPerLogin {
			e.Subs = e.Subs[n-maxSubsPerLogin:]
		}
		return nil
	})
}

// Remove drops login's subscription with endpoint; another login's stays.
func (s *PushStore) Remove(login, endpoint string) (bool, error) {
	found := false
	err := s.update(func(f *pushFile) error {
		if e := f.Logins[login]; e != nil {
			n := len(e.Subs)
			e.Subs = slices.DeleteFunc(e.Subs, func(x PushSub) bool { return x.Endpoint == endpoint })
			found = len(e.Subs) != n
		}
		return nil
	})
	return found, err
}

func (s *PushStore) Subs(login string) []PushSub {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.f.Logins[login]; e != nil {
		return slices.Clone(e.Subs)
	}
	return nil
}

// Logins are the logins with at least one subscription, sorted.
func (s *PushStore) Logins() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for l, e := range s.f.Logins {
		if len(e.Subs) > 0 {
			out = append(out, l)
		}
	}
	slices.Sort(out)
	return out
}

func (s *PushStore) Counts() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int{}
	for l, e := range s.f.Logins {
		if len(e.Subs) > 0 {
			out[l] = len(e.Subs)
		}
	}
	return out
}

func (s *PushStore) Mark(login, agent string) (PushMark, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.f.Logins[login]; e != nil {
		m, ok := e.Seen[agent]
		return m, ok
	}
	return PushMark{}, false
}

// Opened reports whether login opened room (SetOpened).
func (s *PushStore) Opened(login, room string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.f.Logins[login]
	return e != nil && slices.Contains(e.Opened, room)
}

// SetOpened records that login opened room; nothing is written when it is
// already recorded.
func (s *PushStore) SetOpened(login, room string) error {
	if s.Opened(login, room) {
		return nil
	}
	return s.update(func(f *pushFile) error {
		e := entry(f, login)
		e.Knocked = slices.DeleteFunc(e.Knocked, func(r string) bool { return r == room })
		e.Opened = append(e.Opened, room)
		e.trimOpened()
		return nil
	})
}

func (e *pushLogin) trimOpened() {
	if n := len(e.Opened) + len(e.Knocked) - maxOpened; n > 0 {
		k := min(n, len(e.Knocked))
		e.Knocked, e.Opened = e.Knocked[k:], e.Opened[n-k:]
	}
}

// mayKnock reports whether room, which the login has not opened, may push:
// it has not knocked, and owner has a knock left.
func (e *pushLogin) mayKnock(owner, room string, now time.Time) bool {
	if owner == "" || slices.Contains(e.Knocked, room) {
		return false
	}
	owners, spent := 0, 0
	for o, ts := range e.Knocks {
		n := 0
		for _, t := range ts {
			if knockCounts(t, now) {
				n++
			}
		}
		if o == owner {
			spent = n
		} else if n > 0 {
			owners++
		}
	}
	return spent < maxKnocks && owners < maxKnockOwners
}

func knockCounts(t int64, now time.Time) bool { return now.Sub(time.Unix(t, 0)) < knockWindow }

// MayKnock is what Knock would answer, with nothing written.
func (s *PushStore) MayKnock(login, owner, room string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.f.Logins[login]
	if e == nil {
		e = &pushLogin{}
	}
	return e.mayKnock(owner, room, now)
}

// Knock spends one of owner's knocks on login for room and sets the room's
// mark, in one write. False: no knock was left, and only the mark is set.
func (s *PushStore) Knock(login, owner, room string, m PushMark, now time.Time) (ok bool, err error) {
	err = s.update(func(f *pushFile) error {
		e := entry(f, login)
		e.setMark(room, m)
		if ok = e.mayKnock(owner, room, now); !ok {
			return nil
		}
		if e.Knocks == nil {
			e.Knocks = map[string][]int64{}
		}
		for o, ts := range e.Knocks {
			if ts = slices.DeleteFunc(ts, func(t int64) bool { return !knockCounts(t, now) }); len(ts) == 0 {
				delete(e.Knocks, o)
			} else {
				e.Knocks[o] = ts
			}
		}
		e.Knocks[owner] = append(e.Knocks[owner], now.Unix())
		e.Knocked = append(e.Knocked, room)
		e.trimOpened()
		return nil
	})
	return ok && err == nil, err
}

// KeepOpened forgets each opened or knocked room of login that keep does
// not hold (a room of another owner no longer listed); nothing is written
// when none goes. The owners' knock counts stay.
func (s *PushStore) KeepOpened(login string, keep map[string]bool) error {
	unlisted := func(r string) bool { return !keep[r] }
	s.mu.Lock()
	e := s.f.Logins[login]
	gone := e != nil && (slices.ContainsFunc(e.Opened, unlisted) || slices.ContainsFunc(e.Knocked, unlisted))
	s.mu.Unlock()
	if !gone {
		return nil
	}
	return s.update(func(f *pushFile) error {
		e := entry(f, login)
		e.Opened = slices.DeleteFunc(e.Opened, unlisted)
		e.Knocked = slices.DeleteFunc(e.Knocked, unlisted)
		return nil
	})
}

func (s *PushStore) SetMark(login, agent string, m PushMark) error {
	return s.update(func(f *pushFile) error {
		entry(f, login).setMark(agent, m)
		return nil
	})
}

func (e *pushLogin) setMark(agent string, m PushMark) {
	if e.Seen == nil {
		e.Seen = map[string]PushMark{}
	}
	if _, had := e.Seen[agent]; !had {
		for len(e.Seen) >= maxSeen {
			oldest := ""
			for k, s := range e.Seen {
				if o := e.Seen[oldest]; oldest == "" || s.At.Before(o.At) || s.At.Equal(o.At) && k < oldest {
					oldest = k
				}
			}
			delete(e.Seen, oldest)
		}
	}
	e.Seen[agent] = PushMark{ID: m.ID, At: m.At.UTC()}
}

// PushStatus is the proxy's last push outcome, for `lever doctor` (another
// process). Host is the endpoint's host only.
type PushStatus struct {
	At        time.Time `json:"at"`
	Result    string    `json:"result"` // started | sent | gone | failed
	Status    int       `json:"status,omitempty"`
	Host      string    `json:"host,omitempty"`
	TestHosts bool      `json:"test_hosts,omitempty"`
}

func WritePushStatus(dir string, st PushStatus) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return webpush.WritePrivateFile(filepath.Join(dir, pushStatusFile), b)
}

// PushSummary is what doctor shows. KeyErr is fs.ErrNotExist (wrapped) while
// no proxy has created the key yet.
type PushSummary struct {
	KeyErr   error
	Subs     map[string]int
	StoreErr error
	Last     *PushStatus
}

// ReadPushSummary reads the push directory the way the proxy does.
func ReadPushSummary(dir string) PushSummary {
	var sum PushSummary
	if err := checkPrivateDir(dir); err != nil {
		sum.KeyErr, sum.StoreErr = err, err
		return sum
	}
	keyPath := filepath.Join(dir, pushKeyFile)
	if b, err := webpush.ReadPrivateFile(keyPath, 128); err != nil {
		sum.KeyErr = err
	} else if _, err := webpush.ParseKey(b); err != nil {
		sum.KeyErr = fmt.Errorf("%s: %w", keyPath, err)
	}
	storePath := filepath.Join(dir, pushStoreFile)
	b, err := webpush.ReadPrivateFile(storePath, maxPushStore)
	switch {
	case errors.Is(err, os.ErrNotExist):
		sum.Subs = map[string]int{}
	case err != nil:
		sum.StoreErr = err
	default:
		var f pushFile
		if json.Unmarshal(b, &f) != nil || f.V != 1 {
			sum.StoreErr = fmt.Errorf("%s: %w", storePath, ErrBadPushStore)
			break
		}
		sum.Subs = map[string]int{}
		for l, e := range f.Logins {
			if e != nil && len(e.Subs) > 0 {
				sum.Subs[l] = len(e.Subs)
			}
		}
	}
	if b, err := webpush.ReadPrivateFile(filepath.Join(dir, pushStatusFile), 4096); err == nil {
		var st PushStatus
		if json.Unmarshal(b, &st) == nil {
			sum.Last = &st
		}
	}
	return sum
}
