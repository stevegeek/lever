package upgrade1x

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/upgrade1x/hubread"
)

// addEarlierChats adds to chat.json the DMs each agent had under its
// earlier hub ids (see hubread.ReadAllDMs), from the bundle's copy of the
// hub database. The hub's API does not serve them by name, so this runs
// after copyHubDB. A run again adds nothing twice.
//
// A database it cannot read does not fail the export, since 1.x is stopped
// by now and the copy stays in the bundle: the history read through the hub
// is kept, and the loss is a warning and a note in chat.json.
func (e *Env) addEarlierChats(ctx context.Context, part string, hub HubData) error {
	var chat ChatData
	if err := readJSON(part, chatFile, &chat); err != nil {
		return err
	}
	added, err := e.readEarlierChats(ctx, part, hub, &chat)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		note := "the chats from before an agent was last created again were not read: " + safe(err.Error())
		e.logf("warning: %s. They stay in the bundle's hub.db", note)
		if slices.Contains(chat.Notes, note) {
			return nil
		}
		chat.Notes = append(chat.Notes, note)
		return writeJSON(part, chatFile, chat)
	}
	if added == 0 {
		return nil
	}
	e.logf("chat: %d more messages from before an agent was last created again", added)
	return writeJSON(part, chatFile, chat)
}

// readEarlierChats changes chat only when every DM was read.
func (e *Env) readEarlierChats(ctx context.Context, part string, hub HubData, chat *ChatData) (added int, err error) {
	logins, agents := chatLogins(e.App), chatAgents(e.App, hub)
	if len(logins) == 0 {
		return 0, nil
	}
	// The manager and the config workers, with or without a hub record now.
	names := []string{e.App.Name}
	for _, w := range e.App.Workers {
		names = append(names, w.Name)
	}
	for n := range agents {
		names = append(names, n)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	ident, err := readHubIdentity(e.State)
	if err != nil {
		return 0, err
	}
	users := map[string]string{}
	for email, uid := range ident.Users {
		users[strings.ToLower(email)] = uid
	}
	// SQLite recovers the -wal file into the database it opens, and the
	// bundle's copy must keep its sha256: work on a scratch copy.
	tmp, err := os.MkdirTemp(filepath.Dir(part), "hub-read-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(tmp)
	for _, name := range hubDBFiles {
		b, err := fsutil.ReadRegularFile(filepath.Join(part, name), maxHubDB)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if err := writeFile(tmp, name, b); err != nil {
			return 0, err
		}
	}
	all := slices.Clone(chat.Rooms)
	for _, login := range logins {
		uid := users[strings.ToLower(hubread.HubEmailFor(login))]
		if uid == "" {
			continue // the hub holds no user, so no DM, of it
		}
		for _, agent := range names {
			rows, err := hubread.ReadAllDMs(ctx, filepath.Join(tmp, "hub.db"), ident.ProjectID, uid, agent)
			if err != nil {
				return 0, fmt.Errorf("%s with %s: %w", login, agent, err)
			}
			if len(rows) == 0 {
				continue
			}
			i := slices.IndexFunc(all, func(r ChatRoom) bool { return r.Login == login && r.Agent == agent })
			if i < 0 {
				all = append(all, ChatRoom{Login: login, Agent: agent})
				i = len(all) - 1
			}
			before := len(all[i].Rows)
			had := make([]hubread.Row, 0, before)
			for _, r := range all[i].Rows {
				had = append(had, hubread.Row(r))
			}
			merged := make([]ChatRow, 0, before+len(rows))
			for _, r := range hubread.MergeRows(had, rows) {
				merged = append(merged, ChatRow(r))
			}
			all[i].Rows = merged
			added += len(merged) - before
		}
	}
	chat.Rooms = all
	return added, nil
}
