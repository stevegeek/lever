package hubread

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"time"

	_ "modernc.org/sqlite" // the hub database's driver
)

// 1.x gave an agent a new hub id each time it was created again (`lever up
// --fresh`, a purge), and the hub keeps a DM per id. The hub's API lists
// only the agents that exist now, so ImportHubChats reads only the DM of
// the current id. The DMs of the earlier ids are read here, from a copy of
// the hub's database, by the agent's name.

// earlierQuery is the newest rows of every DM of user ?1 with an agent
// named ?3, whatever its id, in hub project ?2. Each row must be in the DM
// of its own sender's or recipient's id. A message its author deleted on
// the hub's page is left out, as the hub leaves it out.
const earlierQuery = `
SELECT m.id, m.sender, m.sender_id, m.type, m.msg, CAST(m.created AS TEXT),
       CASE WHEN m.sender_id = ?1 THEN m.recipient_id ELSE m.sender_id END
FROM messages m
JOIN conversations c ON c.id = m.conversation_id
LEFT JOIN webchat_message_ext x ON x.message_id = m.id
WHERE c.kind = 'direct' AND c.surface = 'native' AND c.deleted_at IS NULL AND x.deleted_at IS NULL
  AND m.project_id = ?2 AND m.type NOT IN ('system', 'state-change')
  AND ((m.sender_id = ?1 AND m.recipient = 'agent:' || ?3
        AND c.external_ref = 'dm:agent:' || m.recipient_id || ':user:' || ?1)
    OR (m.sender = 'agent:' || ?3
        AND c.external_ref = 'dm:agent:' || m.sender_id || ':user:' || ?1))
ORDER BY m.created DESC LIMIT ?4`

// hubTimeLayouts are the forms of a time in the hub's database: Go's
// time.String, as the hub's SQLite driver writes it, and RFC 3339.
var hubTimeLayouts = []string{"2006-01-02 15:04:05.999999999 -0700 MST", time.RFC3339Nano}

// ReadAllDMs reads user uid's DMs with the agent named agent, under every
// id it had, from the hub database at dbPath: the newest rows, oldest
// first, within the caps of ImportHubChats. SQLite can write beside dbPath,
// so it must be a scratch copy.
func ReadAllDMs(ctx context.Context, dbPath, projectID, uid, agent string) ([]Row, error) {
	if !validHubID(uid) || !agentNameRE.MatchString(agent) {
		return nil, fmt.Errorf("hub database: an unusable user id or agent name")
	}
	dsn := (&url.URL{Scheme: "file", Path: dbPath, RawQuery: "mode=rw"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("hub database: %w", err)
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, earlierQuery, uid, projectID, agent, importRows)
	if err != nil {
		return nil, fmt.Errorf("hub database: %w", err)
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		var r hubRow
		var senderID, agentID sql.NullString
		var created string
		if err := rows.Scan(&r.ID, &r.Sender, &senderID, &r.Type, &r.Msg, &created, &agentID); err != nil {
			return nil, fmt.Errorf("hub database: %w", err)
		}
		r.SenderID = senderID.String
		for _, l := range hubTimeLayouts {
			if t, err := time.Parse(l, created); err == nil {
				r.CreatedAt = t.UTC().Format(time.RFC3339Nano)
				break
			}
		}
		if m, ok := importRow(r, uid, agentID.String); ok {
			out = append(out, m)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("hub database: %w", err)
	}
	return fitBody(out), nil
}

// MergeRows is a and b as one DM: a row in both once, oldest first, within
// the caps of ImportHubChats.
func MergeRows(a, b []Row) []Row {
	seen := map[string]bool{}
	var out []Row
	for _, l := range [][]Row{a, b} {
		for _, r := range l {
			if !seen[r.Source] {
				seen[r.Source] = true
				out = append(out, r)
			}
		}
	}
	return fitBody(out)
}
