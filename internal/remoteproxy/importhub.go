package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// History import. Chats from before lever kept its own message store live in
// the hub's DMs. At `remote serve` start the proxy copies each login's DM
// with each agent into the broker's store, once per room:
//
//   - only rooms the broker names in the login's summary, and only those it
//     has not marked imported, are read from the hub;
//   - the DM is read with the login's own hub session, GET only;
//   - a row becomes the person's or the agent's by the hub's sender and
//     sender id; every other row is dropped;
//   - the hub is read newest page first until importRows rows or
//     importBytes of text are read, and at most importBytes of the newest
//     are sent, within the broker's body limit; the broker keeps the
//     newest chatImportRows rows and the store the newest bytes;
//   - any hub fault imports nothing for that room and leaves no mark, so the
//     next start tries again.
//
// The broker checks the room, writes the rows once and marks them imported:
// they never verify, never count as unread and never push. A contact gets no
// import while agent messages are on (the caller leaves it out of Logins,
// and the broker refuses it too): its DM holds agent rows the old fence
// never showed it.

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

// ImportSource is the hub half of the import.
type ImportSource struct {
	// Logins are the logins to import for: operators, and contacts while
	// agent messages are off.
	Logins []string
	// Session is each login's own hub session.
	Session SessionSource
	// Agents maps agent names to hub agent ids.
	Agents func(ctx context.Context) (map[string]string, error)
	// WhoAmI is the hub user id of a session.
	WhoAmI func(ctx context.Context, cookie string) (string, error)
	// Get reads a hub path with a session: GET only, no redirect followed.
	Get func(ctx context.Context, cookie, path string) (int, []byte, error)
}

// ChatImporter is the broker half of the import.
type ChatImporter interface {
	// Imported lists the agents whose room with login is already imported.
	Imported(ctx context.Context, login string) ([]string, error)
	// Summary names the agents login has a room with.
	Summary(ctx context.Context, login string) (map[string]ChatAgentSummary, error)
	// Import writes msgs (Dir, Text and Time only) to login's room with
	// agent, once. A room already imported is a *ChatError with status 409.
	Import(ctx context.Context, login, agent string, msgs []ChatMessage) error
}

// HubImportSource builds the hub half from the proxy's own config: its route
// to the hub and the login driver. It has no source of hub agent ids: the
// broker no longer reads the hub, and after the move off scion no agent has
// a hub record, so Agents is nil and ImportHubChats imports nothing. The
// import stays for the one-time import at the upgrade apply (decision 7 of
// stage 3), which must supply the hub's agent ids itself, before the move
// deletes the hub records.
func HubImportSource(cfg Config, logins []string) ImportSource {
	return ImportSource{Logins: logins, Session: cfg.Session, WhoAmI: hubWhoAmI(cfg), Get: hubGetBody(cfg, importAnswerMax)}
}

// ImportHubChats imports every login's rooms, one after another, until done
// or ctx ends.
func ImportHubChats(ctx context.Context, src ImportSource, b ChatImporter, audit func(AuditLine)) {
	if b == nil || src.Session == nil || src.Agents == nil || src.WhoAmI == nil || src.Get == nil {
		return
	}
	if audit == nil {
		audit = func(AuditLine) {}
	}
	for _, login := range src.Logins {
		if ctx.Err() != nil {
			return
		}
		importLogin(ctx, src, b, audit, login)
	}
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

// brokerCall bounds one call to the broker.
func brokerCall[T any](ctx context.Context, f func(ctx context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, chatBackendWait)
	defer cancel()
	return f(ctx)
}

func importLogin(ctx context.Context, src ImportSource, b ChatImporter, audit func(AuditLine), login string) {
	done, err := brokerCall(ctx, func(ctx context.Context) ([]string, error) { return b.Imported(ctx, login) })
	if err != nil {
		importAudit(audit, login, "", DecisionImportError, 0, fmt.Errorf("imported: %w", err))
		return
	}
	sum, err := brokerCall(ctx, func(ctx context.Context) (map[string]ChatAgentSummary, error) { return b.Summary(ctx, login) })
	if err != nil {
		importAudit(audit, login, "", DecisionImportError, 0, fmt.Errorf("summary: %w", err))
		return
	}
	var todo []string
	for agent := range sum {
		if !slices.Contains(done, agent) && agentNameRE.MatchString(agent) {
			todo = append(todo, agent)
		}
	}
	if len(todo) == 0 {
		return
	}
	slices.Sort(todo)
	ids, err := src.Agents(ctx)
	if err != nil {
		importAudit(audit, login, "", DecisionImportError, 0, fmt.Errorf("agent records: %w", err))
		return
	}
	var s *importSession
	for _, agent := range todo {
		if ctx.Err() != nil {
			return
		}
		id := ids[agent]
		if !validHubID(id) {
			// No hub record now: nothing to read. A later start may find one.
			continue
		}
		if s == nil {
			if s, err = newImportSession(ctx, src, login); err != nil {
				importAudit(audit, login, "", DecisionImportError, 0, err)
				return
			}
		}
		msgs, err := s.readDM(ctx, id)
		if err != nil {
			importAudit(audit, login, agent, DecisionImportError, 0, err)
			continue
		}
		err = func() error {
			ctx, cancel := context.WithTimeout(ctx, chatBackendWait)
			defer cancel()
			return b.Import(ctx, login, agent, msgs)
		}()
		var ce *ChatError
		switch {
		case errors.As(err, &ce) && ce.Status == http.StatusConflict:
			// Imported meanwhile (another proxy during a restart).
		case err != nil:
			importAudit(audit, login, agent, DecisionImportError, 0, fmt.Errorf("import: %w", err))
		default:
			importAudit(audit, login, agent, DecisionImport, len(msgs), nil)
		}
	}
}

// importSession is one login's hub session and user id.
type importSession struct {
	src    ImportSource
	login  string
	cookie string
	uid    string
}

func newImportSession(ctx context.Context, src ImportSource, login string) (*importSession, error) {
	cookie, err := src.Session.Cookie(ctx, login)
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

// importRow maps a hub row to the person's ("in") or the agent's ("out")
// message, or false. A status line the hub writes for an agent (system or
// state-change) is neither.
func importRow(r hubRow, uid, agentID string) (ChatMessage, bool) {
	var dir string
	switch {
	case r.SenderID == uid && strings.HasPrefix(r.Sender, "user:"):
		dir = "in"
	case r.SenderID == agentID && strings.HasPrefix(r.Sender, "agent:") && r.Type != "system" && r.Type != "state-change":
		dir = "out"
	default:
		return ChatMessage{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, r.CreatedAt)
	if err != nil || strings.TrimSpace(r.Msg) == "" {
		return ChatMessage{}, false
	}
	return ChatMessage{Dir: dir, Text: r.Msg, Time: t.UTC()}, true
}

// readDM reads the DM of this session's user with the agent agentID, newest
// page first, and returns the newest rows it read, oldest first, within
// the body limit.
func (s *importSession) readDM(ctx context.Context, agentID string) ([]ChatMessage, error) {
	key := "dm:agent:" + agentID + ":user:" + s.uid
	base := "/api/v1/chat/conversations/" + url.PathEscape(key) + "/messages"
	var out []ChatMessage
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
			if m, ok := importRow(r, s.uid, agentID); ok {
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

// rowSize is a row's text as JSON carries it, so the import's body stays
// within the broker's limit whatever the text escapes to.
func rowSize(m ChatMessage) int {
	b, _ := json.Marshal(m.Text)
	return len(b)
}

// fitBody sorts rows oldest first and keeps the newest whose text, as JSON
// carries it, fits importBytes: the last page read can overshoot, and the
// broker refuses a body past its limit. The row cap is the broker's
// (chatImportRows), the byte cap of what is kept the store's.
func fitBody(rows []ChatMessage) []ChatMessage {
	slices.SortStableFunc(rows, func(a, b ChatMessage) int { return a.Time.Compare(b.Time) })
	first, size := len(rows), 0
	for first > 0 && size+rowSize(rows[first-1]) <= importBytes {
		first--
		size += rowSize(rows[first])
	}
	return rows[first:]
}

var errHubAnswerTooBig = errors.New("the hub's answer is too big")

// hubGetBody: GET only, no redirect followed, at most max bytes of a 200.
func hubGetBody(cfg Config, max int64) func(ctx context.Context, cookie, path string) (int, []byte, error) {
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: noRedirect}
	if cfg.DialContext != nil {
		client.Transport = jailTransport(cfg.DialContext)
	}
	return func(ctx context.Context, cookie, path string) (int, []byte, error) {
		ref, err := url.Parse(path)
		if err != nil {
			return 0, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.Target.ResolveReference(ref).String(), nil)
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
