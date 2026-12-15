package upgrade1x

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hubSchema is the part of the 1.x hub's database the earlier chats are
// read from, with the hub's column types.
const hubSchema = "CREATE TABLE messages (`id` uuid NOT NULL, `project_id` uuid NOT NULL, `sender` text NOT NULL, `sender_id` text NULL," +
	"`recipient` text NOT NULL, `recipient_id` text NULL, `msg` text NOT NULL, `type` text NOT NULL DEFAULT ('instruction')," +
	"`conversation_id` uuid NULL, `created` datetime NOT NULL, PRIMARY KEY (`id`));" +
	"CREATE TABLE conversations (`id` uuid NOT NULL, `kind` text NOT NULL, `surface` text NOT NULL, `external_ref` text NULL, `deleted_at` datetime NULL, PRIMARY KEY (`id`));" +
	"CREATE TABLE webchat_message_ext (message_id TEXT PRIMARY KEY, reply_to_id TEXT, edited_at TEXT, deleted_at TEXT);"

func hubDB(t *testing.T, p string) {
	t.Helper()
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(hubSchema)
	conv := func(id, agent, user string) {
		exec("INSERT INTO conversations VALUES (?, 'direct', 'native', ?, NULL)", id, "dm:agent:"+agent+":user:"+user)
	}
	conv("c-old", "id-w1-old", "u-op")
	conv("c-now", "id-w1", "u-op")
	conv("c-other", "id-w1-old", "u-other")
	conv("c-w2", "id-w2", "u-op")
	msg := func(id, project, from, fromID, to, toID, typ, conv, at string) {
		exec("INSERT INTO messages VALUES (?,?,?,?,?,?,?,?,?,?)", id, project, from, fromID, to, toID, "text "+id, typ, conv, at)
	}
	op, w1 := "user:op@example.com", "agent:w1"
	msg("o1", projectID, op, "u-op", w1, "id-w1-old", "instruction", "c-old", "2026-10-01 10:00:00.5 +0000 UTC")
	msg("o2", projectID, w1, "id-w1-old", op, "u-op", "instruction", "c-old", "2026-10-01 10:01:00 +0000 UTC")
	// In the hub's answer too (fakeHub): once only.
	msg("m1", projectID, op, "u-op", w1, "id-w1", "instruction", "c-now", "2026-10-06 10:00:00 +0000 UTC")
	// None of these is op's and w1's to see again.
	msg("x1", projectID, w1, "id-w1-old", op, "u-op", "state-change", "c-old", "2026-10-01 10:02:00 +0000 UTC")
	msg("x2", projectID, op, "u-op", w1, "id-w1-old", "instruction", "c-old", "2026-10-01 10:03:00 +0000 UTC")
	exec("INSERT INTO webchat_message_ext VALUES ('x2', NULL, NULL, '2026-10-01T11:00:00Z')")
	msg("x3", projectID, w1, "id-w1-old", "user:other@example.com", "u-other", "instruction", "c-other", "2026-10-01 10:04:00 +0000 UTC")
	msg("x4", "proj-2", op, "u-op", w1, "id-w1-old", "instruction", "c-old", "2026-10-01 10:05:00 +0000 UTC")
	msg("x5", projectID, "agent:w2", "id-w2", op, "u-op", "instruction", "c-w2", "2026-10-01 10:06:00 +0000 UTC")
	// Named w1, but in another agent's DM.
	msg("x6", projectID, w1, "id-w1-old", op, "u-op", "instruction", "c-w2", "2026-10-01 10:07:00 +0000 UTC")
}

// 1.x gives an agent a new hub id each time it is created again, and the
// hub's API serves the DM of the current id only: export adds the earlier
// ones from the hub database, and import writes them all into one room.
func TestExportReadsChatsOfEarlierHubIDs(t *testing.T) {
	f := newFixture(t)
	hubDB(t, filepath.Join(f.home, ".scion", "hub.db"))
	var out strings.Builder
	f.env.Out = &out
	f.export()
	var chat ChatData
	if err := readJSON(f.bundle(), chatFile, &chat); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range chat.Rooms {
		for _, m := range r.Rows {
			got = append(got, r.Login+" "+r.Agent+" "+m.Source+" "+m.From)
		}
	}
	want := []string{"op@example.com w1 o1 user", "op@example.com w1 o2 agent", "op@example.com w1 m1 user", "op@example.com w1 m2 agent"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Only the note that the hub's other agent ("ghost") has web chat that is not exported.
	if len(chat.Notes) != 1 || !strings.Contains(chat.Notes[0], "ghost") || !strings.Contains(out.String(), "2 more messages") {
		t.Fatalf("notes %q, output %s", chat.Notes, out.String())
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(f.bundle()), "hub-read-*")); len(left) != 0 {
		t.Fatalf("the scratch copy of the database is left: %v", left)
	}
	if err := Import(context.Background(), f.env, ImportOpts{}); err != nil {
		t.Fatalf("import: %v", err)
	}
	if n := len(f.chatRows(t)); n != 4 {
		t.Fatalf("%d rows imported, want 4", n)
	}
}

// A hub database that cannot be read loses no more than the earlier chats,
// and says so.
func TestExportWarnsWhenTheEarlierChatsCannotBeRead(t *testing.T) {
	f := newFixture(t) // its hub.db is no database
	var out strings.Builder
	f.env.Out = &out
	f.export()
	var chat ChatData
	if err := readJSON(f.bundle(), chatFile, &chat); err != nil {
		t.Fatal(err)
	}
	rows := 0
	for _, r := range chat.Rooms {
		rows += len(r.Rows)
	}
	if rows != 2 || len(chat.Notes) != 2 || !strings.Contains(out.String(), "warning: the chats from before") {
		t.Fatalf("%d rows, notes %q, output %s", rows, chat.Notes, out.String())
	}
}
