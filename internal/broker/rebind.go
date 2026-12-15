package broker

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strconv"
	"time"

	"github.com/stevegeek/lever/internal/fsutil"
)

// PathOperatorAgentRebind is `lever agent rebind`'s route on the operator
// socket.
const PathOperatorAgentRebind = "/operator/agent/rebind"

// RebindRequest is the body of PathOperatorAgentRebind.
type RebindRequest struct {
	Name string `json:"name"`
}

// RebindResponse answers PathOperatorAgentRebind.
type RebindResponse struct {
	Name string `json:"name"`
	// Dir is the tree-relative workspace, CreatedAt the agent's spawn time:
	// what the operator compares the directory's birth time with.
	Dir       string    `json:"dir"`
	CreatedAt time.Time `json:"created_at"`
	Old       string    `json:"old_id"`
	New       string    `json:"new_id"`
	// Unchanged: the record already named the directory as it is now.
	Unchanged bool `json:"unchanged,omitempty"`
}

// handleOperatorAgentRebind records a spawned agent's workspace identity
// again, for a record whose device number no longer matches (T2033). Only
// the operator may: it is the one check that tells the directory spawn made
// from one the manager put in its place. It still refuses anything but a
// real directory, reached with no link, that has the inode spawn recorded.
func (b *Broker) handleOperatorAgentRebind(w http.ResponseWriter, r *http.Request) {
	var req RebindRequest
	if err := decodeStrict(w, r, smallBodyLimit, &req); err != nil || req.Name == "" {
		b.audit("agent", operatorActor, "deny", "rebind: bad body")
		refuse(w, ReasonBadRequest, "bad request", http.StatusBadRequest)
		return
	}
	rec, ok := b.workers.record(req.Name)
	if !ok || rec.State != AgentActive {
		refuse(w, ReasonNotSpawned, "no live spawned agent is named "+boundedLogin(req.Name), http.StatusNotFound)
		return
	}
	unlock, ok := b.tryLockWorker(rec.Name)
	if !ok {
		refuse(w, ReasonBusy, "busy: another verb on "+rec.Name+" is under way; try again shortly", http.StatusServiceUnavailable)
		return
	}
	defer unlock()
	if rec, ok = b.workers.record(rec.Name); !ok || rec.State != AgentActive {
		refuse(w, ReasonNotSpawned, "no live spawned agent is named "+req.Name, http.StatusNotFound)
		return
	}
	newID, err := b.rebindIdentity(rec)
	if err != nil {
		b.audit("agent", operatorActor, "deny", "rebind "+rec.Name+": "+err.Error())
		status := http.StatusConflict
		if errors.Is(err, fs.ErrNotExist) {
			status = http.StatusNotFound
		}
		refuse(w, ReasonWorkspaceUnsafe, "not rebound: "+err.Error(), status)
		return
	}
	out := RebindResponse{Name: rec.Name, Dir: rec.Dir, CreatedAt: rec.CreatedAt, Old: rec.DirID, New: newID}
	if newID == rec.DirID {
		out.Unchanged = true
		writeJSON(w, out)
		return
	}
	if _, err := b.workers.update(rec.Name, func(r *AgentRecord) { r.DirID = newID }); err != nil {
		b.audit("agent", operatorActor, "error", "rebind "+rec.Name+": "+err.Error())
		refuse(w, ReasonRuntimeError, "registry error: "+firstLineOf(err.Error()), http.StatusInternalServerError)
		return
	}
	b.audit("agent", operatorActor, "allow", fmt.Sprintf("rebind %s: workspace %s identity %s -> %s", rec.Name, rec.Dir, rec.DirID, newID))
	writeJSON(w, out)
}

// rebindIdentity is the identity rec's workspace has now, when it is a real
// directory reached with no link that has the inode rec recorded.
func (b *Broker) rebindIdentity(rec AgentRecord) (string, error) {
	if b.tree == "" {
		return "", errors.New("no instance tree is wired")
	}
	want, ok := dirIDInode(rec.DirID)
	if !ok {
		return "", errors.New("the record holds no workspace identity")
	}
	root, name := splitAgentDir(rec.Dir)
	if name == "" {
		return "", errors.New("the record holds no workspace")
	}
	parent, err := fsutil.OpenDirInTreeNoLinks(b.tree, root)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	fi, err := parent.Lstat(name)
	if err != nil {
		return "", err
	}
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
		return "", fmt.Errorf("%s: %w", rec.Dir, errDirSwapped)
	}
	id, err := dirIdentity(parent, name, fi)
	if err != nil {
		return "", err
	}
	if got, _ := dirIDInode(id); got != want {
		return "", fmt.Errorf("%s has inode %d, but spawn created inode %s: it is another directory", rec.Dir, got, strconv.FormatUint(want, 10))
	}
	return id, nil
}
