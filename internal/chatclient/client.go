// Package chatclient is the broker's client of the chat server (package
// chatserver): one Client, with a method for each route of the protocol.
//
// The client trusts nothing in an answer but its shape. It caps every
// answer: a body over chatserver.MaxResponse bytes, a page of more than
// chatserver.MaxPage messages (or more than were asked for), a summary of a
// room nobody asked for, or a body that does not decode strictly is a
// breach. On a breach it drops its idle connections, backs off (1 s,
// doubling to 30 s, while every call fails at once with ErrBackoff), and
// counts it for doctor (Stats). What a message says is checked by the broker
// (acceptMessage), never here.
//
// A local client (NewUnix) reaches the server over TLS 1.3 on its Unix
// socket, pinned to the key the supervisor handed its child. A central
// client (NewCentral) reaches it over TLS 1.3 too, presenting the
// instance's own certificate and accepting only the server key pinned in
// lever.yaml. The methods are the same.
package chatclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
)

var (
	// ErrBreach is an answer that broke the protocol's limits or shape.
	ErrBreach = errors.New("chatclient: the chat server's answer broke the protocol")
	// ErrBackoff is a call refused while the client backs off after a
	// breach.
	ErrBackoff = errors.New("chatclient: backing off after a bad answer from the chat server")
	// ErrVersion is a server that speaks another protocol version.
	ErrVersion = errors.New("chatclient: the chat server speaks another protocol version")
)

// Error is the server's refusal of a call: its HTTP status and the word of
// its answer (chatserver.Word*).
type Error struct {
	Status int
	Word   string
	Detail string
	// Message is the message that holds the key, on a key-reused refusal
	// of a post.
	Message *msgstore.Message
}

func (e *Error) Error() string {
	s := fmt.Sprintf("chatclient: the chat server refused: %d %s", e.Status, e.Word)
	if e.Detail != "" {
		s += ": " + e.Detail
	}
	return s
}

// Hello is what the server says about itself and about the caller.
type Hello struct {
	Protocol int
	// Caller is the instance the server authenticated this client as.
	Caller string
	// Card is the server's card, verified as a card (self-signed); nil when
	// the server sent none. Whether it is the pinned one is the caller's
	// check.
	Card *identity.Card
	// State is "approved" from a central server, which serves this
	// client's key; "" from a local server.
	State string
}

// Mark is a read mark or a delivery state (chatserver.Mark).
type Mark = chatserver.Mark

// Summary is one reader's view of one room (chatserver.Summary).
type Summary = chatserver.Summary

// Stats is what doctor shows of the client.
type Stats struct {
	// Breaches counts answers that broke the protocol.
	Breaches uint64
	// LastContact is the end of the last call the server answered well.
	LastContact time.Time
}

const (
	backoffFirst   = time.Second
	backoffMax     = 30 * time.Second
	dialTimeout    = 5 * time.Second
	callTimeout    = 60 * time.Second
	maxHeaderBytes = 16 << 10
	maxConns       = 8
	// localDials is half the handshakes a local server keeps for its
	// supervisor (chatserver's maxPerPeer, 4): the server counts a
	// handshake a moment past its end on the client's side.
	localDials = 2
)

// Client calls one chat server. Safe for concurrent use.
type Client struct {
	base string
	tr   *http.Transport
	hc   *http.Client
	now  func() time.Time
	// files calls the file routes: over tr like hc, with a time that goes by
	// the file's size (file.go). slots bounds them.
	files *http.Client
	slots chan struct{}

	mu       sync.Mutex
	breaches uint64
	backoff  time.Duration
	until    time.Time
	lastOK   time.Time
}

// NewUnix is a client of the local chat server (chatserver.New) on its
// Unix socket: mutual TLS 1.3 over the socket, presenting self's
// certificate (the supervising instance's key) and accepting only the
// server key pinned in server, which the supervisor made or read and handed
// the child itself. A process that holds the socket without that key
// cannot complete a handshake. A supervisor makes a new client for each
// child start, pinned to that start's key, and closes the old one.
func NewUnix(socket string, server identity.Pin, self *identity.Identity) (*Client, error) {
	if socket == "" {
		return nil, errors.New("chatclient: a local client needs the socket")
	}
	if self == nil {
		return nil, errors.New("chatclient: a local client needs the instance's identity")
	}
	if err := identity.CheckPins([]identity.Pin{server}); err != nil {
		return nil, fmt.Errorf("chatclient: %w", err)
	}
	if err := self.CheckNotSelf(server); err != nil {
		return nil, fmt.Errorf("chatclient: %w", err)
	}
	conf, err := chatserver.ClientTLSConfig(self, server)
	if err != nil {
		return nil, err
	}
	d := &net.Dialer{Timeout: dialTimeout}
	td := &tls.Dialer{NetDialer: d, Config: conf}
	// The server takes a few unproved handshakes of its supervisor at once
	// and closes the rest: a burst of calls on new connections waits here
	// instead (localDials).
	dials := make(chan struct{}, localDials)
	return newClient("https://chat", &http.Transport{
		DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			ctx, cancel := context.WithTimeout(ctx, dialTimeout+tlsHandshakeTimeout)
			defer cancel()
			select {
			case dials <- struct{}{}:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			defer func() { <-dials }()
			return td.DialContext(ctx, "unix", socket)
		},
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("chatclient: the server is reached over TLS only")
		},
	}), nil
}

// NewCentral is a client of the central chat server at url (https, a host
// and a port, no path), which must present the key of server, the card
// pinned in lever.yaml. The client presents self's certificate; the server
// knows the instance by it. Host names and certificate authorities play no
// part, and no proxy is used.
func NewCentral(rawURL string, server identity.Pin, self *identity.Identity) (*Client, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, fmt.Errorf("chatclient: %q is not https://<host>[:<port>]", rawURL)
	}
	if self == nil {
		return nil, errors.New("chatclient: a central client needs the instance's identity")
	}
	if err := identity.CheckPins([]identity.Pin{server}); err != nil {
		return nil, fmt.Errorf("chatclient: %w", err)
	}
	if err := self.CheckNotSelf(server); err != nil {
		return nil, fmt.Errorf("chatclient: %w", err)
	}
	conf, err := chatserver.ClientTLSConfig(self, server)
	if err != nil {
		return nil, err
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "443")
	}
	d := &net.Dialer{Timeout: dialTimeout}
	td := &tls.Dialer{NetDialer: d, Config: conf}
	c := newClient("https://"+host, &http.Transport{
		// The transport's own TLS (TLSClientConfig) would add HTTP/2 and
		// name checks; this dialler does the handshake with the pinned
		// config only, bounded like any dial.
		DialTLSContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			ctx, cancel := context.WithTimeout(ctx, dialTimeout+tlsHandshakeTimeout)
			defer cancel()
			return td.DialContext(ctx, network, host)
		},
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("chatclient: a central server is reached over TLS only")
		},
	})
	// A central server holds at most 4 connections for an instance
	// (chatserver.DefaultQuota.Conns): more would be closed at once.
	c.tr.MaxConnsPerHost = centralConns
	c.slots = make(chan struct{}, centralConns/2)
	c.tr.MaxIdleConns, c.tr.MaxIdleConnsPerHost = centralConns, centralConns
	return c, nil
}

const (
	tlsHandshakeTimeout = 10 * time.Second
	centralConns        = 4
)

// newClient is a client of the server at base over tr, whose dialler the
// caller set (a Unix socket, or the pinned TLS dialler). It sets every
// other limit of tr itself.
func newClient(base string, tr *http.Transport) *Client {
	tr.DisableCompression = true
	tr.MaxIdleConns = 4
	tr.MaxIdleConnsPerHost = 4
	// Under the local server's limit (16), so extra calls wait for a
	// connection instead of being closed by the server.
	tr.MaxConnsPerHost = maxConns
	tr.IdleConnTimeout = time.Minute
	tr.ResponseHeaderTimeout = 30 * time.Second
	tr.MaxResponseHeaderBytes = maxHeaderBytes
	tr.ForceAttemptHTTP2 = false
	// How long PutFile waits for the server to ask for the bytes.
	tr.ExpectContinueTimeout = 10 * time.Second
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{
		base:  base,
		tr:    tr,
		hc:    &http.Client{Transport: tr, Timeout: callTimeout, CheckRedirect: noRedirect},
		files: &http.Client{Transport: tr, CheckRedirect: noRedirect},
		slots: make(chan struct{}, maxConns/2),
		now:   time.Now,
	}
}

// Stats is the client's breach count and last good contact.
func (c *Client) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Stats{Breaches: c.breaches, LastContact: c.lastOK}
}

// Close drops the client's idle connections.
func (c *Client) Close() { c.tr.CloseIdleConnections() }

// Hello asks the server who it is and who it thinks the client is. A
// server of another protocol version is ErrVersion, naming the side to
// upgrade.
func (c *Client) Hello(ctx context.Context) (Hello, error) {
	var ans chatserver.Hello
	if err := c.call(ctx, http.MethodGet, "/v1/hello", nil, &ans, nil); err != nil {
		// A server of protocol 2 or later refuses a caller of another
		// version with 426 and says so in the shared words.
		var e *Error
		if errors.As(err, &e) && e.Status == http.StatusUpgradeRequired {
			return Hello{}, fmt.Errorf("%w: %s", ErrVersion, e.Detail)
		}
		return Hello{}, err
	}
	if ans.Protocol != chatserver.Protocol {
		return Hello{}, fmt.Errorf("%w: %s", ErrVersion, chatserver.VersionText(ans.Protocol, chatserver.Protocol))
	}
	h := Hello{Protocol: ans.Protocol, Caller: ans.Caller, State: ans.State}
	if len(ans.Card) != 0 {
		card, err := identity.ParseCard(ans.Card)
		if err != nil {
			return Hello{}, c.breach(fmt.Errorf("%w: the server's card: %v", ErrBreach, err))
		}
		h.Card = &card
	}
	return h, nil
}

// Post stores one signed message, with its recipients' first delivery
// states in m.States, and answers its sequence number. A replay of a
// stored post answers its first number. A key the room holds on another
// message is an *Error whose Message is that message.
func (c *Client) Post(ctx context.Context, m msgstore.Message) (uint64, error) {
	var ans chatserver.PostAnswer
	check := func() error {
		if ans.Seq == 0 {
			return fmt.Errorf("%w: a post answered with no sequence number", ErrBreach)
		}
		return nil
	}
	err := c.call(ctx, http.MethodPost, "/v1/rooms/"+url.PathEscape(m.Room)+"/messages", m, &ans, check)
	// The message a key-reused refusal carries must be of the room posted
	// to. (That it is the sender's own, and verifies, is the broker's check:
	// acceptMessage.)
	var e *Error
	if errors.As(err, &e) && e.Message != nil && e.Message.Room != m.Room {
		return 0, c.breach(fmt.Errorf("%w: a refusal carries a message of another room", ErrBreach))
	}
	if err != nil {
		return 0, err
	}
	return ans.Seq, nil
}

// History is a page of room by sequence number (see msgstore.Page for
// before and after), oldest first, and whether more lie beyond it. limit 0
// means the server's most.
func (c *Client) History(ctx context.Context, room string, before, after uint64, limit int) ([]msgstore.Message, bool, error) {
	p, err := c.HistoryPage(ctx, room, before, after, limit)
	if err != nil {
		return nil, false, err
	}
	return p.Messages, p.More, nil
}

// HistoryPage is History with the page's epoch: the numbering its numbers
// are in (chatserver.RoomTriple.Epoch). A reader that keeps a number of
// the room starts again from 0 when the epoch changes.
func (c *Client) HistoryPage(ctx context.Context, room string, before, after uint64, limit int) (chatserver.Page, error) {
	if limit < 0 || limit > chatserver.MaxPage {
		return chatserver.Page{}, fmt.Errorf("chatclient: a page holds 1 to %d messages", chatserver.MaxPage)
	}
	q := url.Values{}
	if before != 0 {
		q.Set("before", strconv.FormatUint(before, 10))
	}
	if after != 0 {
		q.Set("after", strconv.FormatUint(after, 10))
	}
	if limit != 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/v1/rooms/" + url.PathEscape(room) + "/messages"
	if len(q) != 0 {
		path += "?" + q.Encode()
	}
	var ans chatserver.Page
	check := func() error {
		want := limit
		if want == 0 {
			want = chatserver.MaxPage
		}
		if ans.Messages == nil || len(ans.Messages) > want {
			return fmt.Errorf("%w: a page of %d messages, asked for at most %d", ErrBreach, len(ans.Messages), want)
		}
		// More with nothing in the page would have a reader page in place.
		if ans.More && len(ans.Messages) == 0 {
			return fmt.Errorf("%w: an empty page that says more lie beyond it", ErrBreach)
		}
		// Numbered, rising, and inside the range asked for, so a server
		// cannot make a reader page in a loop.
		var prev uint64
		for _, m := range ans.Messages {
			if m.Seq <= prev || m.Seq <= after || before != 0 && m.Seq >= before {
				return fmt.Errorf("%w: a page out of order or out of the range asked for", ErrBreach)
			}
			prev = m.Seq
		}
		return nil
	}
	if err := c.call(ctx, http.MethodGet, path, nil, &ans, check); err != nil {
		return chatserver.Page{}, err
	}
	return ans, nil
}

// Mark moves a read mark or a delivery state in room.
func (c *Client) Mark(ctx context.Context, room string, mark Mark) error {
	var ans struct{}
	return c.call(ctx, http.MethodPost, "/v1/rooms/"+url.PathEscape(room)+"/marks", mark, &ans, nil)
}

// Summary is reader's view of each of rooms: the unread count and the ids
// of the last messages.
func (c *Client) Summary(ctx context.Context, reader string, rooms []string) (map[string]Summary, error) {
	if len(rooms) > chatserver.MaxSummaryRooms {
		return nil, fmt.Errorf("chatclient: at most %d rooms in one summary", chatserver.MaxSummaryRooms)
	}
	var ans chatserver.SummaryAnswer
	check := func() error {
		asked := make(map[string]bool, len(rooms))
		for _, r := range rooms {
			asked[r] = true
		}
		if ans.Rooms == nil {
			return fmt.Errorf("%w: a summary with no rooms", ErrBreach)
		}
		for r, s := range ans.Rooms {
			if !asked[r] {
				return fmt.Errorf("%w: a summary of a room not asked for", ErrBreach)
			}
			if s.Unread < 0 || s.Unread > msgstore.MaxUnread || len(s.OtherSinceOwn) > chatserver.MaxSinceOwn {
				return fmt.Errorf("%w: a summary out of bounds", ErrBreach)
			}
		}
		return nil
	}
	if err := c.call(ctx, http.MethodPost, "/v1/summary", chatserver.SummaryRequest{Reader: reader, Rooms: rooms}, &ans, check); err != nil {
		return nil, err
	}
	return ans.Rooms, nil
}

// States reports the states of this instance's agents and reads those of
// the other member instances of the rooms asked about.
func (c *Client) States(ctx context.Context, req chatserver.StatesRequest) (chatserver.StatesAnswer, error) {
	var ans chatserver.StatesAnswer
	check := func() error {
		if ans.Up < 0 || ans.Instances == nil {
			return fmt.Errorf("%w: a states answer out of bounds", ErrBreach)
		}
		for _, in := range ans.Instances {
			if in.Age < -1 {
				return fmt.Errorf("%w: a states answer out of bounds", ErrBreach)
			}
		}
		return nil
	}
	err := c.call(ctx, http.MethodPost, "/v1/states", req, &ans, check)
	return ans, err
}

// Offers makes this instance's offers, which replace the ones before, and
// reads those made to it (chatserver.OffersRequest).
func (c *Client) Offers(ctx context.Context, req chatserver.OffersRequest) (chatserver.OffersAnswer, error) {
	var ans chatserver.OffersAnswer
	check := func() error {
		for inst, o := range ans.Instances {
			if !ids.ValidInstance(inst) || o.Age < 0 || !o.Offer.Valid() {
				return fmt.Errorf("%w: an offer out of bounds", ErrBreach)
			}
		}
		return nil
	}
	err := c.call(ctx, http.MethodPost, "/v1/offers", req, &ans, check)
	return ans, err
}

// RoomTriple is one room of the list (chatserver.RoomTriple).
type RoomTriple = chatserver.RoomTriple

// Rooms is one page of owner's rooms above after ("" for the first page),
// as the server shows them to this instance: the id, rev and digest of the
// record it would serve, never the record. more says the next page starts
// after the last id. Each triple is checked for shape and order only;
// what a record says is checked when it is fetched (Record, then
// identity.VerifyRoom).
func (c *Client) Rooms(ctx context.Context, owner, after string) ([]RoomTriple, bool, error) {
	if !ids.ValidInstance(owner) {
		return nil, false, fmt.Errorf("chatclient: %q is not an instance id", owner)
	}
	q := url.Values{"owner": {owner}}
	if after != "" {
		if o, ok := ids.RoomOwner(after); !ok || o != owner {
			return nil, false, fmt.Errorf("chatclient: %q is not a room of %s", after, owner)
		}
		q.Set("after", after)
	}
	var ans chatserver.RoomList
	check := func() error {
		if ans.Rooms == nil || len(ans.Rooms) > chatserver.MaxRoomList || ans.More && len(ans.Rooms) == 0 {
			return fmt.Errorf("%w: a room list out of bounds", ErrBreach)
		}
		prev := after
		for _, t := range ans.Rooms {
			o, ok := ids.RoomOwner(t.ID)
			if !ok || o != owner || t.ID <= prev || t.Rev == 0 || t.Rev > identity.MaxRev || !validHash(t.Hash) {
				return fmt.Errorf("%w: a room list entry that is not one, or out of order", ErrBreach)
			}
			prev = t.ID
		}
		return nil
	}
	if err := c.call(ctx, http.MethodGet, "/v1/rooms?"+q.Encode(), nil, &ans, check); err != nil {
		return nil, false, err
	}
	return ans.Rooms, ans.More, nil
}

// validHash reports whether h is a lower-case hex SHA-256.
func validHash(h string) bool {
	if len(h) != 64 {
		return false
	}
	for _, c := range h {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Record is the record of room id the server serves this instance, byte
// for byte as its owner signed it. It is checked for shape (rules 1 to 3,
// identity.ParseRecord) and id only: the caller verifies it with its own
// trust (identity.VerifyRoom) before any use.
func (c *Client) Record(ctx context.Context, id string) ([]byte, error) {
	if !ids.ValidRoom(id) {
		return nil, fmt.Errorf("chatclient: %q is not a room id", id)
	}
	raw, err := c.roundTrip(ctx, http.MethodGet, "/v1/rooms/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	if len(raw) > identity.MaxRecordBytes {
		return nil, c.breach(fmt.Errorf("%w: a record over %d bytes", ErrBreach, identity.MaxRecordBytes))
	}
	rec, err := identity.ParseRecord(raw)
	if err != nil {
		return nil, c.breach(fmt.Errorf("%w: the record: %v", ErrBreach, err))
	}
	if rec.ID != id {
		return nil, c.breach(fmt.Errorf("%w: the record of another room", ErrBreach))
	}
	c.ok()
	return raw, nil
}

// PutRecord writes a record this instance signed (identity.SignRoom) and
// answers the rev the server holds. A record the server holds at a later
// rev, or at this rev with other content, is an *Error with status 409.
func (c *Client) PutRecord(ctx context.Context, rec []byte) (uint64, error) {
	r, err := identity.ParseRecord(rec)
	if err != nil {
		return 0, fmt.Errorf("chatclient: %w", err)
	}
	raw, err := c.roundTrip(ctx, http.MethodPut, "/v1/rooms/"+url.PathEscape(r.ID), rec)
	if err != nil {
		return 0, err
	}
	var ans chatserver.PutAnswer
	if err := decodeStrict(raw, &ans); err != nil {
		return 0, c.breach(fmt.Errorf("%w: %v", ErrBreach, err))
	}
	if ans.Rev != r.Rev {
		return 0, c.breach(fmt.Errorf("%w: a write answered with another rev", ErrBreach))
	}
	c.ok()
	return ans.Rev, nil
}

// Status is what the server shows its supervising instance: the keys its
// handshakes refused and the records refused for an equal rev.
func (c *Client) Status(ctx context.Context) (chatserver.Status, error) {
	var ans chatserver.Status
	check := func() error {
		if ans.Refused == nil || len(ans.Refused) > chatserver.MaxRefusedKeys {
			return fmt.Errorf("%w: a status out of bounds", ErrBreach)
		}
		for _, k := range ans.Refused {
			if !validHash(k.Key) || k.Count == 0 {
				return fmt.Errorf("%w: a refused key that is not one", ErrBreach)
			}
		}
		return nil
	}
	err := c.call(ctx, http.MethodGet, "/v1/status", nil, &ans, check)
	return ans, err
}

// call makes one request and decodes a 200 answer strictly into out, then
// runs check on it. A refusal is an *Error. An answer over the cap, one
// that does not decode, or one check refuses is a breach.
func (c *Client) call(ctx context.Context, method, path string, in, out any, check func() error) error {
	var body []byte
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("chatclient: %w", err)
		}
		body = b
	}
	raw, err := c.roundTrip(ctx, method, path, body)
	if err != nil {
		return err
	}
	if err := decodeStrict(raw, out); err != nil {
		return c.breach(fmt.Errorf("%w: %v", ErrBreach, err))
	}
	if check != nil {
		if err := check(); err != nil {
			return c.breach(err)
		}
	}
	c.ok()
	return nil
}

// roundTrip sends one request, with the protocol header and body (JSON,
// nil for none), and answers the body of a 200 JSON answer. A refusal is an
// *Error; an answer over the cap or not JSON is a breach. The caller checks
// the body and then calls ok.
func (c *Client) roundTrip(ctx context.Context, method, path string, in []byte) ([]byte, error) {
	if err := c.waiting(); err != nil {
		return nil, err
	}
	var body io.Reader
	if in != nil {
		if len(in) > chatserver.MaxBody {
			return nil, fmt.Errorf("chatclient: a request of %d bytes is over %d", len(in), chatserver.MaxBody)
		}
		body = bytes.NewReader(in)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, fmt.Errorf("chatclient: %w", err)
	}
	req.Header.Set(chatserver.ProtocolHeader, strconv.Itoa(chatserver.Protocol))
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("chatclient: %w", err)
	}
	defer resp.Body.Close()
	return c.answer(resp)
}

// waiting is ErrBackoff while the client backs off.
func (c *Client) waiting() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.now().Before(c.until) {
		return fmt.Errorf("%w until %s", ErrBackoff, c.until.Format(time.RFC3339))
	}
	return nil
}

// answer is the body of a 200 JSON answer, or the refusal or the breach.
func (c *Client) answer(resp *http.Response) ([]byte, error) {
	if resp.ContentLength > chatserver.MaxResponse {
		return nil, c.breach(fmt.Errorf("%w: an answer of %d bytes", ErrBreach, resp.ContentLength))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, chatserver.MaxResponse+1))
	if err != nil {
		return nil, fmt.Errorf("chatclient: %w", err)
	}
	if len(raw) > chatserver.MaxResponse {
		return nil, c.breach(fmt.Errorf("%w: an answer over %d bytes", ErrBreach, chatserver.MaxResponse))
	}
	if resp.StatusCode != http.StatusOK {
		e := &Error{Status: resp.StatusCode, Word: "http-" + strconv.Itoa(resp.StatusCode)}
		var ea chatserver.ErrorAnswer
		if isJSON(resp) && decodeStrict(raw, &ea) == nil && ea.Error != "" {
			e.Word, e.Detail, e.Message = ea.Error, capDetail(ea.Detail), ea.Message
		}
		return nil, e
	}
	if !isJSON(resp) {
		return nil, c.breach(fmt.Errorf("%w: an answer that is not JSON", ErrBreach))
	}
	return raw, nil
}

// ok ends a call the server answered well: the back-off resets.
func (c *Client) ok() {
	c.mu.Lock()
	c.backoff, c.lastOK = 0, c.now()
	c.mu.Unlock()
}

// maxDetail bounds the server's detail an Error keeps, so a server cannot
// fill a log with it.
const maxDetail = 1 << 10

// capDetail is d cut to maxDetail bytes, on a rune boundary.
func capDetail(d string) string {
	if len(d) <= maxDetail {
		return d
	}
	cut := maxDetail
	for cut > 0 && !utf8.RuneStart(d[cut]) {
		cut--
	}
	return d[:cut] + "..."
}

// breach drops the idle connections, starts or doubles the back-off, counts the
// breach and returns err.
func (c *Client) breach(err error) error {
	c.tr.CloseIdleConnections()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.breaches++
	c.backoff = min(max(c.backoff*2, backoffFirst), backoffMax)
	c.until = c.now().Add(c.backoff)
	return err
}

func isJSON(resp *http.Response) bool {
	mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return err == nil && mt == "application/json"
}

// decodeStrict decodes exactly one JSON value with no unknown field, no
// repeated key and no key that differs from its field's name
// (chatserver.CheckKeys).
func decodeStrict(raw []byte, v any) error {
	if err := chatserver.CheckKeys(raw, v); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("data after the answer")
	}
	return nil
}
