package hubimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/msgstore"
)

// History import (plan 5.2). Chats from a 1.x install live in the hub's
// DMs. The upgrade apply copies each login's DM with each agent onto the
// chat server once, before the move off scion deletes the hub's agent
// records:
//
//   - the agents are the hub's own records, name to hub id, fetched by the
//     caller with the controller token;
//   - the DM is read with the login's own hub session, GET only;
//   - a row becomes the person's or the agent's by the hub's sender and
//     sender id; every other row is dropped, as is one the broker would
//     skip (its checks are applied here first, so junk rows cannot crowd
//     real history out of the caps);
//   - the hub is read newest page first until importRows rows or
//     importBytes of text are read, and the newest importRows rows within
//     importBytes are handed on;
//   - the broker checks the room, skips a bad row, signs each kept row in
//     the import form and posts it marked imported. A row's message id is
//     derived from its hub id, so a run that stopped half way is run again
//     without a second copy.
//
// A hub fault or a broker failure ends the import with an error: the step
// fails, and apply moves no agent. So does a room whose rows the broker
// skipped every one of. A room the broker refuses, an agent with
// no usable hub id and a login with no recorded hub user are skipped, each
// with a note. A contact gets no import while agent messages are on (the
// caller leaves it out of Logins, and the broker refuses it too): its DM
// holds agent rows the old fence never showed it.

const (
	importRows  = 2000
	importBytes = 4 << 20
	// importPage is the hub's largest history page; importPages bounds the
	// reads of one DM when many rows are dropped.
	importPage  = 200
	importPages = 50
	// importAnswerMax bounds one hub page: 200 rows of 16,000 characters.
	importAnswerMax = 32 << 20
	importCursorMax = 512
)

// Import audit decisions.
const (
	DecisionImport      Decision = "import"
	DecisionImportError Decision = "import-error"
)

// Row is one row of a DM: its id at the hub, which side wrote it ("user"
// or "agent"), its text and its time.
type Row struct {
	Source string
	From   string
	Text   string
	Time   time.Time
}

// ImportSource is the hub half of the import.
type ImportSource struct {
	// Logins are the logins to import for: operators, and contacts while
	// agent messages are off.
	Logins []string
	// Agents maps agent names to hub agent ids, read from the hub's records.
	Agents map[string]string
	// Session is each login's own hub session.
	Session SessionSource
	// WhoAmI is the hub user id of a session.
	WhoAmI func(ctx context.Context, cookie string) (string, error)
	// Get reads a hub path with a session: GET only, no redirect followed.
	Get func(ctx context.Context, cookie, path string) (int, []byte, error)
}

// Importer is the broker half of the import.
type Importer interface {
	// Import posts rows to login's room with agent: imported is the rows
	// stored (or stored by an earlier run), skipped the rows it refused. A
	// room it does not import at all is a *Refused.
	Import(ctx context.Context, login, agent string, rows []Row) (imported, skipped int, err error)
}

// Refused is the broker's answer for a room it does not import: no such
// room for the login, or a contact's while agent messages are on.
type Refused struct{ Reason string }

func (r *Refused) Error() string { return "the room is not imported: " + r.Reason }

// RoomResult is what the import did with one room: the rows read from the
// hub of the room's two parties, imported and skipped, or why the room (or
// the login, with Agent "") was skipped.
type RoomResult struct {
	Login, Agent string
	Read         int
	Imported     int
	Skipped      int
	// Note is why the room was skipped; "" for a room imported.
	Note string
}

// HubImportSource builds the hub half from the route to the hub, the
// login driver, the logins and the hub's agent ids.
func HubImportSource(hub Hub, session SessionSource, logins []string, agents map[string]string) ImportSource {
	return ImportSource{Logins: logins, Agents: agents, Session: session, WhoAmI: hubWhoAmI(hub), Get: hubGetBody(hub, importAnswerMax)}
}

// ImportHubChats imports every login's rooms, one after another. It returns
// what it did with each room, and the first error that stopped it.
func ImportHubChats(ctx context.Context, src ImportSource, b Importer, audit func(AuditLine)) ([]RoomResult, error) {
	if b == nil || src.Session == nil || src.WhoAmI == nil || src.Get == nil {
		return nil, errors.New("hub import: not wired")
	}
	if audit == nil {
		audit = func(AuditLine) {}
	}
	var agents []string
	for name := range src.Agents {
		agents = append(agents, name)
	}
	slices.Sort(agents)
	var out []RoomResult
	for _, login := range src.Logins {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		res, err := importLogin(ctx, src, b, audit, login, agents)
		out = append(out, res...)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func importAudit(audit func(AuditLine), login, agent string, d Decision, count int, err error) {
	line := AuditLine{Time: time.Now().UTC(), TSLogin: truncateAudit(login), Method: http.MethodGet, Path: "import",
		Decision: d, Agent: truncateAudit(agent)}
	if d == DecisionImport {
		line.Count = &count
	}
	if err != nil {
		line.Error = truncateAudit(err.Error())
	}
	audit(line)
}

// errNoHubUser: the login has no hub user recorded, so the hub holds no
// DM of it.
var errNoHubUser = errors.New("no hub user is recorded for the login")

func importLogin(ctx context.Context, src ImportSource, b Importer, audit func(AuditLine), login string, agents []string) ([]RoomResult, error) {
	var out []RoomResult
	var s *importSession
	for _, agent := range agents {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		id := src.Agents[agent]
		if !agentNameRE.MatchString(agent) || !validHubID(id) {
			out = append(out, RoomResult{Login: login, Agent: agent, Note: "the hub's record has no usable name or id"})
			continue
		}
		if s == nil {
			var err error
			s, err = newImportSession(ctx, src, login)
			if errors.Is(err, errNoHubUser) {
				return append(out, RoomResult{Login: login, Note: "no hub user is recorded for this login, so the hub holds no chat of it"}), nil
			}
			if err != nil {
				importAudit(audit, login, "", DecisionImportError, 0, err)
				return out, fmt.Errorf("%s: %w", login, err)
			}
		}
		rows, err := s.readDM(ctx, id)
		if err != nil {
			importAudit(audit, login, agent, DecisionImportError, 0, err)
			return out, fmt.Errorf("%s with %s: %w", login, agent, err)
		}
		res := RoomResult{Login: login, Agent: agent, Read: len(rows)}
		ictx, cancel := context.WithTimeout(ctx, importBrokerWait)
		res.Imported, res.Skipped, err = b.Import(ictx, login, agent, rows)
		cancel()
		var rf *Refused
		if err == nil && res.Read > 0 && res.Imported == 0 {
			err = fmt.Errorf("the broker skipped all %d rows read from the hub", res.Read)
		}
		switch {
		case errors.As(err, &rf):
			res.Imported, res.Skipped, res.Note = 0, 0, rf.Reason
		case err != nil:
			importAudit(audit, login, agent, DecisionImportError, 0, fmt.Errorf("import: %w", err))
			return out, fmt.Errorf("%s with %s: %w", login, agent, err)
		default:
			importAudit(audit, login, agent, DecisionImport, res.Imported, nil)
		}
		out = append(out, res)
	}
	return out, nil
}

// importBrokerWait bounds one room's import by the broker: up to 2,000
// posts to the chat server.
const importBrokerWait = 5 * time.Minute

// importSession is one login's hub session and user id.
type importSession struct {
	src    ImportSource
	login  string
	cookie string
	uid    string
}

func newImportSession(ctx context.Context, src ImportSource, login string) (*importSession, error) {
	cookie, err := src.Session.Cookie(ctx, login)
	if errors.Is(err, errNoRecordedUser) {
		return nil, errNoHubUser
	}
	if err != nil {
		return nil, errors.New("no hub session for the login")
	}
	uid, err := src.WhoAmI(ctx, cookie)
	if err != nil {
		return nil, fmt.Errorf("hub user: %w", err)
	}
	if !validHubID(uid) {
		return nil, errors.New("hub user: an unusable id")
	}
	return &importSession{src: src, login: login, cookie: cookie, uid: uid}, nil
}

// get reads path, replacing once a session the hub does not know (401, or
// any 3xx, never followed).
func (s *importSession) get(ctx context.Context, path string) ([]byte, error) {
	status, body, err := s.src.Get(ctx, s.cookie, path)
	if err == nil && (status == http.StatusUnauthorized || status >= 300 && status < 400) {
		s.src.Session.Invalidate(s.login, s.cookie)
		if s.cookie, err = s.src.Session.Cookie(ctx, s.login); err != nil {
			return nil, errors.New("no hub session for the login")
		}
		status, body, err = s.src.Get(ctx, s.cookie, path)
	}
	if err != nil {
		// A transport error's cause only: not the URL.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("hub history: %w", err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("hub history: HTTP %d", status)
	}
	return body, nil
}

// hubRow is one hub message, the fields the import reads.
type hubRow struct {
	ID        string `json:"id"`
	Sender    string `json:"sender"`
	SenderID  string `json:"senderId"`
	Type      string `json:"type"`
	Msg       string `json:"msg"`
	CreatedAt string `json:"createdAt"`
}

// importSourceRE is a row's id at the hub as the broker takes it
// (broker.importSourceRE).
var importSourceRE = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// importSkew is how far past now a row's time may be: the broker skips a
// row later than that.
const importSkew = 5 * time.Minute

// importNow is the clock importRow checks a row's time against.
var importNow = time.Now

// importRow maps a hub row to the person's ("user") or the agent's
// ("agent") row, or false. A status line the hub writes for an agent
// (system or state-change) is neither, and neither is a row the broker
// would skip: an unusable id, a time out of range or in the future, or
// text the store refuses.
func importRow(r hubRow, uid, agentID string) (Row, bool) {
	var from string
	switch {
	case r.SenderID == uid && strings.HasPrefix(r.Sender, "user:"):
		from = "user"
	case r.SenderID == agentID && strings.HasPrefix(r.Sender, "agent:") && r.Type != "system" && r.Type != "state-change":
		from = "agent"
	default:
		return Row{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, r.CreatedAt)
	if err != nil || !importSourceRE.MatchString(r.ID) || msgstore.CheckText(r.Msg, msgstore.MaxText) != nil {
		return Row{}, false
	}
	t = t.UTC()
	if t.Year() < 1 || t.Year() > 9999 || t.After(importNow().Add(importSkew)) {
		return Row{}, false
	}
	return Row{Source: r.ID, From: from, Text: r.Msg, Time: t}, true
}

// readDM reads the DM of this session's user with the agent agentID, newest
// page first, and returns the newest rows it read, oldest first, within
// the row and byte caps.
func (s *importSession) readDM(ctx context.Context, agentID string) ([]Row, error) {
	key := "dm:agent:" + agentID + ":user:" + s.uid
	base := "/api/v1/chat/conversations/" + url.PathEscape(key) + "/messages"
	var out []Row
	seen := map[string]bool{}
	size, cursor := 0, ""
	for range importPages {
		q := url.Values{"limit": {fmt.Sprint(importPage)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		body, err := s.get(ctx, base+"?"+q.Encode())
		if err != nil {
			return nil, err
		}
		var doc struct {
			Messages   []json.RawMessage `json:"messages"`
			NextCursor string            `json:"nextCursor"`
		}
		if json.Unmarshal(body, &doc) != nil {
			return nil, errors.New("hub history: an unreadable answer")
		}
		for _, raw := range doc.Messages {
			var r hubRow
			if json.Unmarshal(raw, &r) != nil {
				continue
			}
			if m, ok := importRow(r, s.uid, agentID); ok && !seen[m.Source] {
				seen[m.Source] = true
				out = append(out, m)
				size += rowSize(m)
			}
		}
		cursor = doc.NextCursor
		if cursor == "" || len(out) >= importRows || size >= importBytes {
			break
		}
		if len(cursor) > importCursorMax || strings.ContainsFunc(cursor, func(r rune) bool { return r < 0x21 || r > 0x7e }) {
			return nil, errors.New("hub history: an unusable cursor")
		}
	}
	return fitBody(out), nil
}

// rowSize is a row's text as JSON carries it, and its hub id, so the
// import's body stays within the broker's limit whatever the text escapes
// to.
func rowSize(m Row) int {
	b, _ := json.Marshal(m.Text)
	return len(b) + len(m.Source)
}

// fitBody sorts rows oldest first and keeps the newest importRows whose
// size (rowSize) fits importBytes: the last page read can
// overshoot, and the broker refuses a body past its limit.
func fitBody(rows []Row) []Row {
	slices.SortStableFunc(rows, func(a, b Row) int { return a.Time.Compare(b.Time) })
	first, size := len(rows), 0
	for first > 0 && len(rows)-first < importRows && size+rowSize(rows[first-1]) <= importBytes {
		first--
		size += rowSize(rows[first])
	}
	return rows[first:]
}

var errHubAnswerTooBig = errors.New("the hub's answer is too big")

// hubGetBody: GET only, no redirect followed, at most max bytes of a 200.
func hubGetBody(hub Hub, max int64) func(ctx context.Context, cookie, path string) (int, []byte, error) {
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: noRedirect}
	if hub.DialContext != nil {
		client.Transport = jailTransport(hub.DialContext)
	}
	return func(ctx context.Context, cookie, path string) (int, []byte, error) {
		ref, err := url.Parse(path)
		if err != nil {
			return 0, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, hub.Target.ResolveReference(ref).String(), nil)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Cookie", sessionCookieName+"="+cookie)
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return resp.StatusCode, nil, nil
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
		if err == nil && int64(len(b)) > max {
			err = errHubAnswerTooBig
		}
		return resp.StatusCode, b, err
	}
}
