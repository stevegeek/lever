package podmanrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/backend/guest"
)

// ErrAgentRunning is a Reimage of an agent whose container runs: its image
// changes only while it is suspended or stopped.
var ErrAgentRunning = agentrt.ErrAgentRunning

// ErrImageNotLoaded is a Reimage onto an image the guest does not hold.
var ErrImageNotLoaded = agentrt.ErrImageNotLoaded

// ErrNotReimageable is a Reimage of a record that is not a worker's or a
// spawned agent's (the manager's shape follows the config: Reshape).
var ErrNotReimageable = errors.New("podmanrt: only a worker or a spawned agent can change image")

const imageInspectTimeout = 30 * time.Second

// imageIDRE is podman's image id: a sha256 hex digest, or its short form.
var imageIDRE = regexp.MustCompile(`^(sha256:)?[0-9a-f]{12,64}$`)

// Reimage puts agent's record on image: the next start runs it there, with
// the same name, home, workspace and conversation (NextStart is not
// touched). The agent must have no container that runs, and
// image must be loaded in the guest, so the start cannot fail for want of
// it. The record keeps podman's id of the image. It returns the image the
// record had.
func (r *Runtime) Reimage(ctx context.Context, agent, image string) (agentrt.ReimageResult, error) {
	var res agentrt.ReimageResult
	if !imageRE.MatchString(image) {
		return res, fmt.Errorf("podmanrt: reimage %q: invalid image %q", agent, image)
	}
	unlock, err := r.lockAgent(ctx, agent)
	if err != nil {
		return res, err
	}
	defer unlock()
	old, ok, err := r.c.Store.Get(agent)
	if err != nil {
		return res, err
	}
	if !ok {
		return res, fmt.Errorf("%w for agent %q", ErrNoRecord, agent)
	}
	if old.Kind != KindWorker && old.Kind != KindSpawned {
		return res, fmt.Errorf("%w (agent %q is a %s)", ErrNotReimageable, agent, old.Kind)
	}
	row, err := r.containerByName(ctx, agent)
	if err != nil {
		return res, err
	}
	// A container Lever did not make does not block here: the start refuses
	// it (ErrNameTaken). One it made that has ended is removed by the next
	// start (clearLeftover).
	if r.ours(row) && row.State != "exited" && row.State != "stopped" && row.State != "created" {
		return res, fmt.Errorf("%w (agent %q)", ErrAgentRunning, agent)
	}
	out, err := r.podman(ctx, imageInspectTimeout, agent, "image", "inspect", "--format", "{{.Id}}", image)
	if err != nil {
		var pe *PodmanError
		if errors.As(err, &pe) && pe.Code != 0 {
			return res, fmt.Errorf("%w: %s", ErrImageNotLoaded, image)
		}
		return res, err
	}
	id := strings.TrimSpace(out.Stdout)
	if !imageIDRE.MatchString(id) {
		return res, fmt.Errorf("podmanrt: reimage %q: podman gave no usable image id for %s", agent, image)
	}
	// What the record would hold must start: the same check a new record
	// passes, with the env of an agent of this image.
	next := old
	next.Image, next.ImageID = image, id
	skip := next.Env[agentrt.SkipPermissionsEnv]
	if skip != "0" && skip != "1" {
		skip = "0"
	}
	// The fixed keys are rewritten; any other a record holds is kept.
	next.Env = maps.Clone(old.Env)
	maps.Copy(next.Env, fixedEnv(skip))
	if err := r.checkStartable(next); err != nil {
		return res, err
	}
	if _, err := r.c.Store.Change(agent, func(rec *Record) error {
		if rec.ID != old.ID || rec.Kind != old.Kind {
			return fmt.Errorf("podmanrt: the record of %q changed during a reimage", agent)
		}
		rec.Image, rec.ImageID, rec.Env = next.Image, next.ImageID, next.Env
		return nil
	}); err != nil {
		return res, err
	}
	return agentrt.ReimageResult{Was: old.Image, WasID: old.ImageID, Now: image, NowID: id}, nil
}

// CheckJailRules is the check each start makes before it creates a container.
func (r *Runtime) CheckJailRules(ctx context.Context) error {
	return guest.CheckEgressStamp(ctx, r.c.Runner)
}

// ImageLabel is label of image in the guest's store, "" when the image has
// none. An image the guest does not hold is ErrImageNotLoaded.
func (r *Runtime) ImageLabel(ctx context.Context, image, label string) (string, error) {
	if !imageRE.MatchString(image) {
		return "", fmt.Errorf("podmanrt: invalid image %q", image)
	}
	out, err := r.podman(ctx, imageInspectTimeout, image, "image", "inspect", "--format", "{{json .Labels}}", image)
	if err != nil {
		var pe *PodmanError
		if errors.As(err, &pe) && pe.Code == 125 {
			return "", fmt.Errorf("%w: %s", ErrImageNotLoaded, image)
		}
		return "", err
	}
	var labels map[string]string
	if err := json.Unmarshal([]byte(out.Stdout), &labels); err != nil {
		return "", fmt.Errorf("podmanrt: podman gave no readable labels for %s", image)
	}
	return labels[label], nil
}
