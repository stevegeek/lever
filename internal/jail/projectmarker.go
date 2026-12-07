package jail

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/scion/layout"
	"github.com/stevegeek/lever/internal/scion/projectmarker"
)

// ProjectIDScript prints the local project ID the marker of the tree at $1
// names (projectmarker.ProjectShell), or fails.
var ProjectIDScript = projectmarker.ProjectShell + `lever_project_id "$1"`

// projectIDOutputLimit bounds the script's output: one ID and a newline.
const projectIDOutputLimit = 64 << 10

// ReadProjectMarkerID returns the local project ID scion init recorded in
// the marker of the tree mounted at jp in the guest. The tree is the
// manager's workspace, so the marker is read in the guest, as hostile input:
// a change made over the host's view is not promptly visible there, and a
// marker that is a link, not a directory, or holds anything but one valid
// ID is refused.
func ReadProjectMarkerID(ctx context.Context, r proc.Runner, jp string) (string, error) {
	marker := path.Join(jp, layout.ProjectMarker, projectmarker.ProjectIDFile)
	res, err := r.Run(proc.WithOutputLimit(ctx, projectIDOutputLimit), nil, "sh", "-c", ProjectIDScript, "_", jp)
	if err != nil {
		return "", fmt.Errorf("reading the project marker %s: it must be a regular file holding one project ID, in a directory that is not a link (%w)", marker, err)
	}
	id := strings.TrimSuffix(res.Stdout, "\n")
	if !projectmarker.ValidProjectID(id) {
		return "", fmt.Errorf("the project marker %s names no valid project id", marker)
	}
	return id, nil
}
