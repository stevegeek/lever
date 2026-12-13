package host

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/stevegeek/lever/internal/backend/guest"
	"github.com/stevegeek/lever/internal/backend/types"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/scion/layout"
	"github.com/stevegeek/lever/internal/scion/projectmarker"
	"github.com/stevegeek/lever/internal/termsafe"
)

// The tree's project marker is <tree>/.scion, a directory scion init makes,
// holding project-id. The tree is the manager's workspace, so everything
// here reads and changes it as hostile input, and through the jail runner:
// a change made over the host's VirtioFS view is not promptly visible to the
// in-jail scion init that follows.

// projectIDScript prints the tree's local project ID (jail.ProjectIDScript).
var projectIDScript = jail.ProjectIDScript

// readProjectMarker returns the local project ID scion init recorded in the
// tree's marker, and the slug scion names the tree's project by. lever trees
// are never git repositories (config.checkNonGitTree), so the slug comes from
// the tree's path.
func readProjectMarker(ctx context.Context, jr proc.Runner, jp string) (id, slug string, err error) {
	if id, err = jail.ReadProjectMarkerID(ctx, jr, jp); err != nil {
		return "", "", err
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

// maxMarkerDirID bounds the read of the project-id lever wrote: an ID and a
// newline.
const maxMarkerDirID = 256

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
// The directory is made beside the file under a fresh name, since only a
// rename on the tree's own filesystem puts it in place at once, and the
// caller has seen no container running that could reach it there. It is
// entered with cd -P and checked before project-id is written in it, so
// nothing is written through a link swapped in for it; just before the
// rename it must still hold that one regular file with that line and nothing
// else, and the rename (mv -T) replaces at most an empty directory made in
// the moment the file was gone, and fails on a link or anything else. The
// result is checked the same way after the rename. Anything unexpected is
// left as it is for the operator: exit 5 before the rename, 6 after it.
var convertMarkerScript = `set -u
umask 022
cd -P -- "$1" || exit 2
b=$(pwd -P)
m=` + layout.ProjectMarker + `
f=` + projectmarker.ProjectIDFile + `
only() { cd -P -- "$1" && [ "$(pwd -P)" = "${b%/}/$1" ] && [ "$(ls -A)" = "$f" ] && [ -f "$f" ] && [ ! -L "$f" ] &&
	[ "$(timeout 10 dd if="$f" iflag=nofollow,nonblock bs=` + fmt.Sprint(maxMarkerDirID+1) + ` count=1 2>/dev/null)" = "$2" ]; }
[ -f "$m" ] && [ ! -L "$m" ] && [ "$(timeout 10 dd if="$m" iflag=nofollow,nonblock bs=` + fmt.Sprint(maxLegacyMarker+1) + ` count=1 2>/dev/null)" = "$3" ] || { echo "$1/$m changed while lever converted it" >&2; exit 3; }
t=$(mktemp -u "$m.lever-new.XXXXXXXX") && mkdir -m 755 -- "$t" || exit 2
if ! (cd -P -- "$t" && [ "$(pwd -P)" = "${b%/}/$t" ] && set -C && printf '%s\n' "$2" > "$f"); then rm -rf -- "$t"; exit 2; fi
(only "$t" "$2") || { echo "$1/$t, the directory lever made to replace $1/$m, holds something other than its $f: lever left it and $1/$m as they are" >&2; exit 5; }
rm -f -- "$m" || { rm -rf -- "$t"; exit 2; }
mv -T -- "$t" "$m" || { rm -rf -- "$t"; echo "$1/$m reappeared while lever converted it" >&2; exit 4; }
(only "$m" "$2") || { echo "$1/$m holds something other than the $f lever wrote, right after lever put it in place: lever left it as it is" >&2; exit 6; }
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
//
// It converts only while live, podman's own view of the jail, names no
// container, asked before the conversion and again after it: the manager
// writes the tree root, and one running across the conversion could plant
// files in, or hold open, the directory that becomes .scion: the manager's
// read-only bind of .scion (podmanrt) holds the directory it found at its
// start, not the one the conversion puts in place. Recreating the manager
// needs the hub and the lifecycle lock, which this pre-step does not have,
// so the operator stops the jail instead.
func migrateProjectMarker(ctx context.Context, jr proc.Runner, jp string, live func(context.Context) ([]string, error), log func(string, ...any)) error {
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
	running, err := live(ctx)
	if err != nil {
		return fmt.Errorf("the tree's project marker %s needs converting to a directory, and lever does that only while no container runs in the jail: %w", marker, err)
	}
	if len(running) > 0 {
		for i, n := range running {
			running[i] = termsafe.Sanitize(n)
		}
		return fmt.Errorf("the tree's project marker %s needs converting to scion's marker directory, and lever does that only while no container runs in the jail, since a running agent could reach into the new directory as it is made; still running: %s. "+
			"Run `lever stop`, then `lever up`: the conversion runs before anything starts", marker, strings.Join(running, ", "))
	}
	if res, err := jr.Run(proc.WithOutputLimit(ctx, smallGuestOutputLimit), nil, "sh", "-c", convertMarkerScript, "_", jp, id, content); err != nil {
		why := termsafe.Sanitize(strings.TrimSpace(res.Stderr))
		if res.Code == 5 || res.Code == 6 {
			return fmt.Errorf("converting the project marker %s to a directory: %s. Something other than lever wrote there while it converted the marker; check the tree, then make %s a directory holding only a file %s with the line %s, remove any %s.lever-new.* directory, and run again",
				marker, why, marker, projectmarker.ProjectIDFile, id, marker)
		}
		return fmt.Errorf("converting the project marker %s to a directory: %w: %s. If %s is gone, recreate it as a directory holding a file %s with the line %s, then run again",
			marker, err, why, marker, projectmarker.ProjectIDFile, id)
	}
	// A container that started during the conversion could have reached
	// into the new directory before a read-only bind covers it, and
	// the next apply finds a directory and converts nothing.
	again, err := live(ctx)
	if err == nil && len(again) > 0 {
		for i, n := range again {
			again[i] = termsafe.Sanitize(n)
		}
		err = fmt.Errorf("now running: %s", strings.Join(again, ", "))
	}
	if err != nil {
		return fmt.Errorf("lever converted the tree's project marker %s to a directory, but cannot confirm no container started in the jail while it did, and one could have reached into the new directory (%w). "+
			"Run `lever stop`, check on the host that %s holds only a file %s with the line %s, then run `lever up`",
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

// refuseReregister is apply.Deps.RefuseReregister. With a hub project
// recorded before this run, no registration of the tree is removed: a
// single one is kept unless the marker names it, and with several, one of
// which may be the manager's (its name follows the recorded project, or a
// local ID pinned to it), lever cannot tell which holds the manager's home.
// The marker that decides is in every agent's reach. A state it cannot read
// refuses too. Only with no prior record (a fresh bootstrap) or no
// registration does the re-registration go ahead.
func refuseReregister(ctx context.Context, prev string, prevErr error, jp string, read func(context.Context) (types.ScionProjectState, error)) error {
	if prevErr != nil {
		return fmt.Errorf("the tree's scion registration is not sound, and lever cannot read its hub identity record to tell whether re-registering would remove the manager's home: %w", prevErr)
	}
	if prev == "" {
		return nil
	}
	st, err := read(ctx)
	if err != nil {
		return fmt.Errorf("lever last registered hub project %s, and could not read the jail's scion registration of the tree to tell whether re-registering would remove the manager's home (%w); nothing was removed. Run again", prev, err)
	}
	reg := guest.ScionRegistrations(st, jp)
	if len(reg) == 0 {
		return nil
	}
	reset := "To register the tree as a new project instead, which deletes those records " +
		"(`lever conversation backup` first keeps the conversation), remove .lever-state/hub-identity.json and run `lever apply --reset-hub-identity`"
	named, _ := projectmarker.ProjectConfigsEntry(jp, prev)
	if len(reg) > 1 {
		names := make([]string, len(reg))
		ours := ""
		for i, e := range reg {
			names[i] = "~/.scion/project-configs/" + termsafe.Sanitize(e.Name)
			if named != "" && e.Name == named {
				ours = names[i]
			}
		}
		which := "none of them is named for hub project " + prev + " lever registered, so lever cannot tell which holds the manager's home"
		if ours != "" {
			which = ours + " is named for hub project " + prev + ", which lever registered, and holds the manager's home"
		}
		return fmt.Errorf("the jail holds %d scion registrations of the tree (%s); %s, its conversation and every suspended agent record. "+
			"Re-registering the tree would delete all of them, so lever refuses (lever last registered hub project %s). "+
			"In the jail, move aside every registration but the manager's, make %s hold a file %s naming that registration's project, then run again. %s",
			len(reg), strings.Join(names, ", "), which, prev, path.Join(jp, layout.ProjectMarker), projectmarker.ProjectIDFile, reset)
	}
	entry := termsafe.Sanitize(reg[0].Name)
	marker := path.Join(jp, layout.ProjectMarker, projectmarker.ProjectIDFile)
	what := "cannot be read (it must be a regular file holding one project ID, in a .scion directory that is not a link)"
	if st.MarkerPresent {
		what = "names project " + st.ProjectID
	}
	want := "the project ID whose first eight hex digits, dashes left out, are the ones after __ in that name"
	if named != "" && named == reg[0].Name {
		want = prev
	}
	return fmt.Errorf("the tree's project marker %s %s, but the jail's one scion registration of the tree is ~/.scion/project-configs/%s, which holds the manager's home, its conversation and every suspended agent record; "+
		"re-registering the tree would delete it, so lever refuses (an agent may have rewritten the marker; lever last registered hub project %s). "+
		"Restore %s as a directory holding a file %s with the line %s, then run again. %s",
		marker, what, entry, prev, path.Join(jp, layout.ProjectMarker), projectmarker.ProjectIDFile, want, reset)
}
