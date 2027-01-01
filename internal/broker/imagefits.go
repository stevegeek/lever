package broker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/jailabi"
)

// An agent keeps its image for as long as it lives, and one whose in-jail
// code is of another jail ABI can start and then not work: its claude may
// find no sign-in. Such an agent is moved, at its next start, to the image its
// template (or its config) names now, as the manager is, with its
// conversation. When that one does not fit either, or is not loaded, it is not
// started. An image with no ABI label, or one that cannot be read, is not
// judged.

// ImageLabeler is a runtime that can read a label of an image the guest
// holds: "" when the image has no such label.
type ImageLabeler interface {
	ImageLabel(ctx context.Context, image, label string) (string, error)
}

// imageRefusal is a start refused for the agent's image.
type imageRefusal struct {
	why, reason string
	code        int
}

// imageMove is what image a start of spec's record on image needs: "" when it
// stays on its own, else the one to move to. A refusal says why it cannot
// start.
func (b *Broker) imageMove(ctx context.Context, spec WorkerSpec, image string) (to string, no *imageRefusal) {
	l, ok := b.runtime.(ImageLabeler)
	if !ok || image == "" {
		return "", nil
	}
	want := strconv.Itoa(jailabi.JailABI)
	abi, err := l.ImageLabel(ctx, image, jailabi.Label)
	if err != nil {
		b.audit("worker", "lever", "error", "the labels of "+spec.Name+"'s image: "+err.Error())
		return "", nil
	}
	if abi == "" || abi == want {
		return "", nil
	}
	outdated := func(why string) (string, *imageRefusal) {
		return "", &imageRefusal{why, ReasonImageOutdated, http.StatusConflict}
	}
	why := fmt.Sprintf("%s's image %s was built for another version of lever (jail ABI %s; this one has %s)", spec.Name, image, abi, want)
	const rebuild = "rebuild it for this lever, run `lever start` to load it, then resume the agent"
	if _, can := b.runtime.(agentrt.Reimager); !can || spec.Image == "" || spec.Image == image {
		return outdated(why + ": " + rebuild)
	}
	now, err := l.ImageLabel(ctx, spec.Image, jailabi.Label)
	switch {
	case errors.Is(err, agentrt.ErrImageNotLoaded):
		return outdated(why + ", and the one config names now, " + spec.Image + ", is not loaded: run `lever start`, then resume the agent")
	case err != nil:
		b.audit("worker", "lever", "error", "the labels of "+spec.Image+": "+err.Error())
		return "", &imageRefusal{why + ", and the one config names now, " + spec.Image + ", could not be read: try again shortly", ReasonRuntimeError, http.StatusBadGateway}
	case now != want:
		return outdated(why + ", and so was the one config names now, " + spec.Image + ": " + rebuild)
	}
	return spec.Image, nil
}

func (b *Broker) refuseImage(w http.ResponseWriter, spec WorkerSpec, actor, verb string, no *imageRefusal) {
	b.audit("worker", actor, "deny", verb+" "+spec.Name+": "+no.why)
	refuse(w, no.reason, no.why, no.code)
}

// reimage puts spec's record, on image from, on image to.
func (b *Broker) reimage(ctx context.Context, spec WorkerSpec, actor, from, to string) error {
	if _, err := b.runtime.(agentrt.Reimager).Reimage(ctx, spec.Name, to); err != nil {
		b.audit("worker", actor, "error", "resume "+spec.Name+": moving it to "+to+": "+err.Error())
		return err
	}
	b.audit("worker", actor, "allow", "resume "+spec.Name+": moved from "+from+", built for another lever, to "+to)
	return nil
}

// moveImage puts spec's record on the image it needs, before its start. An
// agent that runs stays as it is: the resume only proves its container closed
// (unsealedRunning).
func (b *Broker) moveImage(ctx context.Context, w http.ResponseWriter, spec WorkerSpec, actor string) bool {
	agents, err := b.runtime.List(ctx, b.instanceProject)
	a := agentrt.FindAgent(agents, spec.Name)
	if err != nil || a == nil || agentrt.PhaseLabel(a.Phase) == agentrt.PhaseRunning {
		return true
	}
	to, no := b.imageMove(ctx, spec, a.Image)
	if no == nil && to != "" {
		switch err := b.reimage(ctx, spec, actor, a.Image, to); {
		case errors.Is(err, agentrt.ErrAgentBusy):
			no = &imageRefusal{"another lifecycle operation holds " + spec.Name + "; resume it again shortly", ReasonBusy, http.StatusServiceUnavailable}
		case err != nil:
			no = &imageRefusal{spec.Name + "'s image " + a.Image + " was built for another version of lever, and it could not be moved to " + to + ": run `lever worker suspend " + spec.Name + "`, then resume it", ReasonRuntimeError, http.StatusBadGateway}
		}
	}
	if no != nil {
		b.refuseImage(w, spec, actor, "resume", no)
		return false
	}
	return true
}
