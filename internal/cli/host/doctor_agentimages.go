package host

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/imageref"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/jailabi"
)

// imageLabelReader is podmanrt.Runtime.ImageLabel.
type imageLabelReader func(ctx context.Context, image, label string) (string, error)

// checkAgentImages names the workers and spawned agents whose record is on an
// image built for another lever (its jail ABI label), and the spawned agents
// on another image than their template names now. The manager has its own rows
// (agent lever version, manager image), and a template with image_build has one
// too, so its agents are named here for their ABI only. No row when there is
// no such agent record.
//
// An agent that runs on another ABI fails: it may not work. One that does not
// run moves by itself at its next start, unless the image config names is of
// another ABI too.
func checkAgentImages(ctx context.Context, project string, app *config.App, spawned broker.AgentsState, list agentLister, label imageLabelReader) checkResult {
	const check = "agent images"
	if list == nil || label == nil {
		return checkResult{}
	}
	agents, err := list(ctx, project)
	if err != nil {
		return checkResult{check, true, "not checked (could not list agents): " + firstLine(err.Error()), ""}
	}
	type source struct {
		image string // the image config names now
		drift bool   // name the agent when it is on another one
	}
	sources := map[string]source{}
	for _, w := range app.Workers {
		sources[w.Name] = source{image: app.WorkerAgentImage(w)}
	}
	for _, a := range spawned.Agents {
		if a.State == broker.AgentDestroyed || a.IsCommand() { // a command run starts once
			continue
		}
		s := source{}
		for _, t := range app.Templates {
			if t.Name == a.Template && t.Image != "" {
				s = source{imageref.Agent(t.Image), t.ImageBuild == nil}
			}
		}
		sources[a.Name] = s
	}
	want := strconv.Itoa(jailabi.JailABI)
	abis := map[string]string{}
	abiOf := func(image string) string {
		if image == "" {
			return ""
		}
		v, seen := abis[image]
		if !seen {
			v, _ = label(ctx, image, jailabi.Label) // unreadable: not judged
			abis[image] = v
		}
		return v
	}
	var running, stuck, gone, moves, drifted []string
	n := 0
	for _, a := range agents {
		s, ok := sources[a.Slug]
		if !ok || a.Image == "" {
			continue
		}
		n++
		abi := abiOf(a.Image)
		old := abi != "" && abi != want
		named := fmt.Sprintf("%s (%s, jail ABI %s)", a.Slug, a.Image, abi)
		switch {
		case old && s.image == "":
			gone = append(gone, named)
		case old && abiOf(s.image) != want:
			stuck = append(stuck, named)
		case old && agentrt.PhaseLabel(a.Phase) == agentrt.PhaseRunning:
			running = append(running, named)
		case old:
			moves = append(moves, named)
		case s.drift && !jail.SameImageRef(a.Image, s.image):
			drifted = append(drifted, fmt.Sprintf("%s (%s, now %s)", a.Slug, a.Image, s.image))
		}
	}
	if n == 0 {
		return checkResult{}
	}
	var detail, fix []string
	say := func(names []string, what, how string) {
		if len(names) == 0 {
			return
		}
		slices.Sort(names)
		detail = append(detail, what+": "+strings.Join(names, ", "))
		if how != "" {
			fix = append(fix, how)
		}
	}
	say(stuck, "on an image built for another lever, and so is the one config names, or it is not loaded", "rebuild the images config names for this lever and run `lever start`; then suspend and resume each agent")
	say(gone, "on an image built for another lever, and their template is no longer in config", "put the template back, or `lever agent destroy NAME`")
	say(running, "running on an image built for another lever (this one has jail ABI "+want+"), so they may not work", "`lever worker suspend NAME`, then `lever worker resume NAME`: it moves to the image config names now, on its conversation")
	say(moves, "not running, and moving to the image config names at their next start", "")
	say(drifted, "not on the image their template names now", "suspend each, then `lever agent update NAME` and resume it (see Moving a long-lived agent to a new image)")
	if len(detail) == 0 {
		return checkResult{check, true, fmt.Sprintf("%d agent(s) on images that fit this lever", n), ""}
	}
	return checkResult{check, len(stuck)+len(gone)+len(running) == 0, strings.Join(detail, "; "), strings.Join(fix, "; ")}
}
