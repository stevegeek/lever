package broker

import (
	"cmp"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
)

// Update: put a suspended spawned agent on its template's current image,
// keeping its name, home, workspace and conversation. The image of a
// record is fixed when the agent is spawned and a resume runs it as it is,
// so after a template's image changes (a new release, a toolchain update)
// each long-lived agent is moved with this verb, as the manager is moved at
// its next start. It changes the record only; the agent runs on the new
// image at its next resume.

// PathOperatorAgentUpdate is `lever agent update` and remote-verb `update`
// on the operator socket.
const PathOperatorAgentUpdate = "/operator/agent/update"

// UpdateRequest is the body of PathOperatorAgentUpdate.
type UpdateRequest struct {
	Name string `json:"name"`
	// By is the remote caller that spawned the agent; empty is the operator.
	By string `json:"by,omitempty"`
}

// UpdateResponse answers an update.
type UpdateResponse struct {
	Name string `json:"name"`
	// Image is the template's image the record is on now, and ImageID its id
	// in the guest. Changed says whether the record was on another image.
	Image   string `json:"image"`
	ImageID string `json:"image_id"`
	Changed bool   `json:"changed"`
}

func (b *Broker) handleOperatorAgentUpdate(w http.ResponseWriter, r *http.Request) {
	var req UpdateRequest
	if err := decodeStrict(w, r, smallBodyLimit, &req); err != nil {
		b.audit("agent", operatorActor, "deny", "update: bad body")
		refuse(w, ReasonBadRequest, "bad request: "+firstLineOf(err.Error()), http.StatusBadRequest)
		return
	}
	if !b.checkBy(w, "update", req.By) {
		return
	}
	actor := cmp.Or(req.By, operatorActor)
	verb := "update " + boundedLogin(req.Name)
	if req.By != "" {
		if ok, _ := b.fetchCheckRate().take(actor, time.Now()); !ok {
			b.audit("agent", actor, "deny", verb+": rate limited")
			refuse(w, ReasonRateLimited, "rate limited: try again shortly", http.StatusTooManyRequests)
			return
		}
	}
	rec, ok := b.workers.record(req.Name)
	spec, isWorker := b.workerSpec(req.Name)
	if !ok || !isWorker || rec.State != AgentActive || rec.IsCommand() || (req.By != "" && rec.CreatedBy != req.By) {
		b.audit("agent", actor, "deny", verb+": not an active spawned agent of the caller's")
		refuse(w, ReasonNotSpawned, "no spawned agent "+boundedLogin(req.Name)+" of yours", http.StatusNotFound)
		return
	}
	if !b.runtimeReady(w) {
		return
	}
	re, can := b.runtime.(agentrt.Reimager)
	if !can {
		refuse(w, ReasonRuntimeUnavailable, "this runtime cannot change an agent's image", http.StatusBadGateway)
		return
	}
	if _, ok := b.workers.templateOfRecord(req.Name); !ok || spec.Image == "" {
		b.audit("agent", actor, "deny", verb+": its template is gone or names no image")
		refuse(w, ReasonNoTemplate, "the agent's template is no longer configured, or names no image", http.StatusConflict)
		return
	}
	unlock, ok := b.tryLockWorker(req.Name)
	if !ok {
		refuse(w, ReasonBusy, "another operation holds agent "+req.Name+"; try again shortly", http.StatusServiceUnavailable)
		return
	}
	defer unlock()
	// The checks above were made before the lock: a destroy and a spawn of
	// the same name may have come between. Made again, under it.
	rec2, ok := b.workers.record(req.Name)
	spec2, isWorker2 := b.workerSpec(req.Name)
	if !ok || !isWorker2 || rec2.State != AgentActive || rec2.IsCommand() || rec2.Template != rec.Template || rec2.CreatedBy != rec.CreatedBy || spec2.Image != spec.Image {
		b.audit("agent", actor, "deny", verb+": the agent changed while it was being updated")
		refuse(w, ReasonBusy, "the agent changed while it was being updated; try again", http.StatusConflict)
		return
	}
	res, err := re.Reimage(r.Context(), req.Name, spec.Image)
	switch {
	case errors.Is(err, agentrt.ErrAgentRunning):
		b.audit("agent", actor, "deny", verb+": running")
		refuse(w, ReasonNotSuspended, "the agent is running: suspend it first; its image changes at its next resume", http.StatusConflict)
		return
	case errors.Is(err, agentrt.ErrImageNotLoaded):
		b.audit("agent", actor, "deny", verb+": image not loaded")
		refuse(w, ReasonImageNotLoaded, "the template's image is not loaded in the guest: run `lever start` to load it, then try again", http.StatusConflict)
		return
	case err != nil:
		b.audit("agent", actor, "error", verb+": "+firstLineOf(err.Error()))
		refuse(w, ReasonRuntimeError, "runtime error: the agent was not changed", http.StatusBadGateway)
		return
	}
	b.audit("agent", actor, "allow", verb+": image "+shortImageID(res.NowID), "changed", imageChanged(res))
	writeJSON(w, UpdateResponse{Name: req.Name, Image: res.Now, ImageID: shortImageID(res.NowID), Changed: imageChanged(res)})
}

// shortImageID is an image id as podman prints it: twelve hex digits.
func shortImageID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		id = id[:12]
	}
	return id
}

// imageChanged says whether the record moved: to another image, or, when the
// record's earlier id differs; a record with no earlier id (one never
// updated) cannot tell, and counts as changed.
func imageChanged(r agentrt.ReimageResult) bool {
	return r.Was != r.Now || r.WasID == "" || r.WasID != r.NowID
}
