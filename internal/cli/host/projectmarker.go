package host

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/scion/layout"
	"github.com/stevegeek/lever/internal/scion/projectmarker"
)

// The tree's project marker is <tree>/.scion, a directory scion init makes,
// holding project-id. The tree is the manager's workspace, so everything
// here reads and changes it as hostile input, and through the jail runner:
// a change made over the host's VirtioFS view is not promptly visible to the
// in-jail scion init that follows.

// projectIDScript prints the tree's local project ID (projectmarker.ProjectShell).
var projectIDScript = projectmarker.ProjectShell + `lever_project_id "$1"`

// readProjectMarker returns the local project ID scion init recorded in the
// tree's marker, and the slug scion names the tree's project by. lever trees
// are never git repositories (config.checkNonGitTree), so the slug comes from
// the tree's path.
func readProjectMarker(ctx context.Context, jr proc.Runner, jp string) (id, slug string, err error) {
	marker := path.Join(jp, layout.ProjectMarker, projectmarker.ProjectIDFile)
	res, err := jr.Run(proc.WithOutputLimit(ctx, smallGuestOutputLimit), nil, "sh", "-c", projectIDScript, "_", jp)
	if err != nil {
		return "", "", fmt.Errorf("reading the project marker %s: it must be a regular file holding one project ID, in a directory that is not a link (%w)", marker, err)
	}
	id = strings.TrimSuffix(res.Stdout, "\n")
	if !projectmarker.ValidProjectID(id) {
		return "", "", fmt.Errorf("the project marker %s names no valid project id", marker)
	}
	if slug, err = projectmarker.ProjectSlug(jp); err != nil {
		return "", "", err
	}
	return id, slug, nil
}

// removeProjectMarkerScript removes the tree's marker before a `scion init`
// that must record a new project ID: the project-id in the marker directory,
// or whatever else is at .scion, a link or a one-file marker. scion init
// keeps the directory's agents/ and templates/.
//
// The directory is entered with cd -P and checked, and only names in it are
// removed, so a link swapped in for it is never followed. A link must go
// too, dangling or not: scion refuses a .scion link, and the runtime broker
// writes project-id with a plain open that follows one, so an agent's link
// would make the jail user write a file wherever it points. A project-id
// that is a directory is left for the operator rather than removed
// recursively.
const removeProjectMarkerScript = `cd -P -- "$1" || exit 2
b=$(pwd -P)
m=` + layout.ProjectMarker + `
f=` + projectmarker.ProjectIDFile + `
if [ -L "$m" ] || { [ -e "$m" ] && [ ! -d "$m" ]; }; then exec rm -f -- "$m"; fi
[ -d "$m" ] || exit 0
cd -P -- "$m" && [ "$(pwd -P)" = "${b%/}/$m" ] || { echo "$1/$m cannot be entered, or changed while lever removed its $f" >&2; exit 3; }
if [ -L "$f" ] || { [ -e "$f" ] && [ ! -d "$f" ]; }; then exec rm -f -- "$f"; fi
[ ! -d "$f" ] || { echo "$1/$m/$f is a directory; remove it" >&2; exit 4; }
`

func removeProjectMarker(ctx context.Context, jr proc.Runner, jp string) error {
	if _, err := jr.Run(ctx, nil, "sh", "-c", removeProjectMarkerScript, "_", jp); err != nil {
		return fmt.Errorf("removing the project marker %s: %w", path.Join(jp, layout.ProjectMarker), err)
	}
	return nil
}

// maxLegacyMarker bounds the one-file marker lever reads; scion's is about
// a hundred bytes.
const maxLegacyMarker = 4096

// legacyMarkerScript prints LEGACY and the content of a one-file marker at
// $1/.scion, and nothing for anything else there.
var legacyMarkerScript = `m=$1/` + layout.ProjectMarker + `
[ -f "$m" ] && [ ! -L "$m" ] || exit 0
echo LEGACY
timeout 10 dd if="$m" iflag=nofollow,nonblock bs=` + fmt.Sprint(maxLegacyMarker+1) + ` count=1 2>/dev/null
`

// convertMarkerScript replaces the one-file marker at $1/.scion, which must
// still hold $3, with a marker directory whose project-id is $2.
//
// The directory is made beside the file under a fresh name, entered with cd
// -P and checked before project-id is written in it, so nothing is written
// through a link an agent swapped in for it, and it is renamed into place
// with mv -T: a rename replaces at most an empty directory an agent made in
// the moment the file was gone, and fails on a link or anything else.
var convertMarkerScript = `set -u
umask 022
cd -P -- "$1" || exit 2
b=$(pwd -P)
m=` + layout.ProjectMarker + `
[ -f "$m" ] && [ ! -L "$m" ] && [ "$(timeout 10 dd if="$m" iflag=nofollow,nonblock bs=` + fmt.Sprint(maxLegacyMarker+1) + ` count=1 2>/dev/null)" = "$3" ] || { echo "$1/$m changed while lever converted it" >&2; exit 3; }
t=$(mktemp -u "$m.lever-new.XXXXXXXX") && mkdir -m 755 -- "$t" || exit 2
if ! (cd -P -- "$t" && [ "$(pwd -P)" = "${b%/}/$t" ] && set -C && printf '%s\n' "$2" > ` + projectmarker.ProjectIDFile + `); then rm -rf -- "$t"; exit 2; fi
rm -f -- "$m" || { rm -rf -- "$t"; exit 2; }
mv -T -- "$t" "$m" || { rm -rf -- "$t"; echo "$1/$m reappeared while lever converted it" >&2; exit 4; }
`

// migrateProjectMarker converts a one-file marker, which scion before the
// directory marker wrote and scion now refuses everywhere, into the marker
// directory, keeping the project ID. The ID names the project-configs entry
// holding the project's settings and agent homes, so keeping it keeps the
// manager's home, its conversation and every suspended agent record; scion
// init then finds the ID and only adds agents/ and templates/.
//
// The entry's name also takes the slug, which scion now derives from the
// tree's path: a marker recording another slug is refused, since converting
// it would leave those homes behind.
func migrateProjectMarker(ctx context.Context, jr proc.Runner, jp string, log func(string, ...any)) error {
	marker := path.Join(jp, layout.ProjectMarker)
	res, err := jr.Run(proc.WithOutputLimit(ctx, smallGuestOutputLimit), nil, "sh", "-c", legacyMarkerScript, "_", jp)
	if err != nil {
		return fmt.Errorf("reading the project marker %s: %w", marker, err)
	}
	content, legacy := strings.CutPrefix(res.Stdout, "LEGACY\n")
	if !legacy {
		return nil
	}
	fresh := fmt.Sprintf("To register the tree as a new project instead, which leaves the agents' homes and the manager's conversation behind "+
		"(`lever conversation backup` first keeps the conversation), remove %s and .lever-state/hub-identity.json and run `lever apply --reset-hub-identity`", marker)
	content = strings.TrimRight(content, "\n")
	if len(content) > maxLegacyMarker || strings.ContainsRune(content, 0) {
		return fmt.Errorf("the tree's one-file project marker %s is not one scion wrote. %s", marker, fresh)
	}
	id, slug, err := projectmarker.ParseLegacyMarker(content)
	if err != nil {
		return fmt.Errorf("the tree's one-file project marker %s cannot be converted: %v. %s", marker, err, fresh)
	}
	want, err := projectmarker.ProjectSlug(jp)
	if err != nil {
		return err
	}
	if slug != want {
		if !projectmarker.IsCanonicalSlug(slug) {
			return fmt.Errorf("the tree's one-file project marker %s records project slug %q, but scion now names the tree's project %q. %s", marker, slug, want, fresh)
		}
		short := projectmarker.ShortProjectID(id)
		return fmt.Errorf("the tree's one-file project marker %s records project slug %q, but scion now names the tree's project %q: converting it would leave the project's settings and agent homes in ~/.scion/project-configs/%s__%s behind. "+
			"To keep them, in the jail rename that directory to %s__%s and set project-slug: %s in %s, then run again. %s",
			marker, slug, want, slug, short, want, short, want, marker, fresh)
	}
	if _, err := jr.Run(ctx, nil, "sh", "-c", convertMarkerScript, "_", jp, id, content); err != nil {
		return fmt.Errorf("converting the project marker %s to a directory: %w. If %s is gone, recreate it as a directory holding a file %s with the line %s, then run again",
			marker, err, marker, projectmarker.ProjectIDFile, id)
	}
	got, _, err := readProjectMarker(ctx, jr, jp)
	if err != nil {
		return fmt.Errorf("after converting it: %w", err)
	}
	if got != id {
		return fmt.Errorf("the project marker %s names project %s right after lever converted it for project %s; an agent may have rewritten it", marker, got, id)
	}
	log("lever: converted the tree's project marker %s from scion's retired one-file form to a directory, keeping project %s", marker, id)
	return nil
}
