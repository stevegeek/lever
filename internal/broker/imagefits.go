package broker

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/jailabi"
)

// An agent keeps its image for as long as it lives, and one whose in-jail
// code is of another jail ABI can start and then not work: its claude may
// find no sign-in. Such an agent is moved, at its next start, to the image its
// template (or its config) names now, as the manager is, with its
// conversation. When that one does not fit either, or is not loaded, it is not
// started. An image with no ABI label, or one that cannot be read, is not
// judged.

// imageMove is what image a start of spec's record on image needs: "" when it
// stays on its own, else the one to move to. why refuses the start.
func (b *Broker) imageMove(ctx context.Context, spec WorkerSpec, image string) (to, why string) {
	l, ok := b.runtime.(agentrt.ImageLabeler)
	if !ok || image == "" {
		return "", ""
	}
	want := strconv.Itoa(jailabi.JailABI)
	abi, err := l.ImageLabel(ctx, image, jailabi.Label)
	if err != nil {
		b.audit("worker", "lever", "error", "the labels of "+spec.Name+"'s image: "+err.Error())
		return "", ""
	}
	if abi == "" || abi == want {
		return "", ""
	}
	why = fmt.Sprintf("%s's image %s was built for another version of lever (jail ABI %s; this one has %s)", spec.Name, image, abi, want)
	const rebuild = "rebuild it for this lever, run `lever start` to load it, then resume the agent"
	if _, can := b.runtime.(agentrt.Reimager); !can || spec.Image == "" || spec.Image == image {
		return "", why + ": " + rebuild
	}
	now, err := l.ImageLabel(ctx, spec.Image, jailabi.Label)
	switch {
	case err != nil:
		return "", why + ", and the one config names now, " + spec.Image + ", is not loaded: run `lever start`, then resume the agent"
	case now != want:
		return "", why + ", and so was the one config names now, " + spec.Image + ": " + rebuild
	}
	return spec.Image, ""
}

// refuseImage answers a start refused for its image; why is imageMove's.
func (b *Broker) refuseImage(w http.ResponseWriter, spec WorkerSpec, actor, verb, why string) {
	b.audit("worker", actor, "deny", verb+" "+spec.Name+": "+why)
	refuse(w, ReasonImageOutdated, why, http.StatusConflict)
}

// moveImage puts spec's record on the image it needs, just before its start.
func (b *Broker) moveImage(ctx context.Context, w http.ResponseWriter, spec WorkerSpec, actor string) bool {
	agents, err := b.runtime.List(ctx, b.instanceProject)
	a := agentrt.FindAgent(agents, spec.Name)
	if err != nil || a == nil {
		return true // recordImageOK read it a moment ago; the start says more
	}
	to, why := b.imageMove(ctx, spec, a.Image)
	if why == "" && to == "" {
		return true
	}
	if why == "" {
		if _, err := b.runtime.(agentrt.Reimager).Reimage(ctx, spec.Name, to); err != nil {
			b.audit("worker", actor, "error", "resume "+spec.Name+": moving it to "+to+": "+err.Error())
			why = spec.Name + "'s image " + a.Image + " was built for another version of lever, and it could not be moved to " + to + ": run `lever worker suspend " + spec.Name + "`, then resume it"
		} else {
			b.audit("worker", actor, "allow", "resume "+spec.Name+": moved from "+a.Image+", built for another lever, to "+to)
			return true
		}
	}
	b.refuseImage(w, spec, actor, "resume", why)
	return false
}
