// Package projectmarker is lever's record of scion's project marker: the
// directory scion init makes in a project's workspace (<workspace>/.scion,
// layout.ProjectMarker; pkg/config/init.go initInRepoProject) holding
// ProjectIDFile, agents/ and templates/, and the project-configs entry the ID
// names. scion refuses a regular file at layout.ProjectMarker
// (pkg/config/paths.go RetiredMarkerError): older scions wrote the marker as
// one YAML file, which lever converts. Like layout, it is pure data and pure
// functions. It is kept out of layout, which the in-jail binaries import.
package projectmarker

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/stevegeek/lever/internal/scion/layout"
)

// ProjectIDFile is the file in the marker directory that names the project's local
// ID, one line ending in a newline (pkg/projectkeys/config.go ProjectIDFile,
// pkg/config/project_marker.go writeProjectIDInDir). scion trims the content
// and refuses an ID outside ValidProjectID. Settings and agent homes live in
// the project-configs entry ProjectConfigsEntry names from it.
const ProjectIDFile = "project-id"

// LegacyMarkerIDKey and LegacyMarkerSlugKey are the keys of the one-file
// marker older scions wrote at <workspace>/.scion (ddb48b02
// pkg/config/project_marker.go WriteProjectMarker, a YAML mapping).
const (
	LegacyMarkerIDKey   = "project-id"
	LegacyMarkerSlugKey = "project-slug"
)

// maxProjectIDLen is the longest ID ValidProjectID accepts.
const maxProjectIDLen = 128

// projectIDPattern is scion's ValidateProjectID (pkg/config/project_marker.go).
var projectIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidProjectID reports whether scion accepts id as a project ID. Every such
// ID is a single path element that is neither "." nor "..".
func ValidProjectID(id string) bool { return projectIDPattern.MatchString(id) }

// projectSlugPattern is the canonical slug grammar: what pkg/api/slug.go
// isAlreadySlug accepts, and what Slugify returns unchanged.
var projectSlugPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// IsCanonicalSlug reports whether s is a slug Slugify returns unchanged.
func IsCanonicalSlug(s string) bool {
	return len(s) <= maxSlugLen && projectSlugPattern.MatchString(s)
}

// maxSlugLen is pkg/api/slug.go MaxSlugLength.
const maxSlugLen = 63

// ProjectSlug returns the slug scion names a workspace's project by:
// Slugify of the workspace's base name (pkg/config/paths.go GetProjectName,
// pkg/config/project_marker.go GetGitProjectExternalConfigDir). Only a base
// name that is already a canonical slug is accepted, since Slugify returns
// it unchanged and lever does not reproduce Slugify's Unicode folding. A
// workspace that is the scion user's home is named "global" instead; lever's
// mount point never is.
func ProjectSlug(workspace string) (string, error) {
	base := path.Base(path.Clean(workspace))
	if !IsCanonicalSlug(base) {
		return "", fmt.Errorf("the workspace %s has a base name scion would rewrite into its project slug; lever needs a name of lowercase letters, digits and single inner dashes", workspace)
	}
	return base, nil
}

// ShortProjectID is pkg/config/project_marker.go ShortUUID for a valid ID:
// the ID without dashes, cut to eight characters.
func ShortProjectID(id string) string {
	s := strings.ReplaceAll(id, "-", "")
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// ProjectConfigsEntry returns the name of the ~/.scion/project-configs
// entry that holds the settings and agent homes of the project with local
// ID id in workspace: <slug>__<short id> (ProjectMarker.DirName).
func ProjectConfigsEntry(workspace, id string) (string, error) {
	slug, err := ProjectSlug(workspace)
	if err != nil {
		return "", err
	}
	if !ValidProjectID(id) {
		return "", fmt.Errorf("project ID %q is not one scion accepts", id)
	}
	return slug + "__" + ShortProjectID(id), nil
}

// ProjectEntryPrefix returns the name prefix every project-configs entry
// of workspace's project has, whatever its ID: "<slug>__".
func ProjectEntryPrefix(workspace string) (string, error) {
	slug, err := ProjectSlug(workspace)
	if err != nil {
		return "", err
	}
	return slug + "__", nil
}

const (
	shellIDChars   = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	shellSlugChars = "abcdefghijklmnopqrstuvwxyz0123456789"
)

// ProjectShell defines two POSIX shell functions for scripts that run in
// the jail. Character classes are spelled out, since a range such as [a-z]
// can match other letters in some locales.
//
// lever_project_id WS prints the ID WS/.scion/project-id holds, or fails. The
// tree is the manager's workspace, so an agent can put anything there: a
// .scion that is a link or not a directory, or a project-id that is a link
// or not a regular file, is no marker. .scion is entered with cd -P and the
// directory entered checked, so a swap after the test is not followed.
// project-id is opened with O_NOFOLLOW and O_NONBLOCK, so a link or a FIFO
// swapped in after the test is not read either. Only scion's own form is
// accepted, one valid ID with at most one newline after it: a NUL or CR is
// mapped to a refused character, since command substitution would drop or
// keep them where scion's whole-file read refuses the ID.
//
// lever_project_slug WS prints ProjectSlug(WS), or fails.
//
// Both need GNU coreutils (dd's iflag, timeout), as the jail has.
var ProjectShell = `lever_project_id() {
  _lp_id=$( (
    cd -P -- "$1" 2>/dev/null || exit 1
    _lp_b=$(pwd -P)
    [ -d ` + layout.ProjectMarker + ` ] && [ ! -L ` + layout.ProjectMarker + ` ] || exit 1
    cd -P -- ` + layout.ProjectMarker + ` 2>/dev/null && [ "$(pwd -P)" = "${_lp_b%/}/` + layout.ProjectMarker + `" ] || exit 1
    [ -f ` + ProjectIDFile + ` ] && [ ! -L ` + ProjectIDFile + ` ] || exit 1
    timeout 10 dd if=` + ProjectIDFile + ` iflag=nofollow,nonblock bs=` + strconv.Itoa(maxProjectIDLen+2) + ` count=1 2>/dev/null | tr '\000\r' '##' || exit 1
    echo x
  ) ) || return 1
  _lp_id=${_lp_id%x}
  _lp_id=${_lp_id%'
'}
  case $_lp_id in
    ''|[!` + shellIDChars + `]*|*[!` + shellIDChars + `._-]*) return 1 ;;
  esac
  [ "${#_lp_id}" -le ` + strconv.Itoa(maxProjectIDLen) + ` ] || return 1
  printf '%s\n' "$_lp_id"
}
lever_project_slug() {
  _lp_s=${1%/}
  _lp_s=${_lp_s##*/}
  case $_lp_s in
    ''|-*|*-|*--*|*[!` + shellSlugChars + `-]*) return 1 ;;
  esac
  [ "${#_lp_s}" -le ` + strconv.Itoa(maxSlugLen) + ` ] || return 1
  printf '%s\n' "$_lp_s"
}
`

// ParseLegacyMarker reads the project ID and slug from the content of a
// one-file marker. A value may be quoted, as a YAML encoder writes a string
// that would otherwise read as another type. The ID must be one scion
// accepts.
func ParseLegacyMarker(content string) (id, slug string, err error) {
	for _, line := range strings.Split(content, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = unquote(strings.TrimSpace(v))
		switch strings.TrimSpace(k) {
		case LegacyMarkerIDKey:
			id = v
		case LegacyMarkerSlugKey:
			slug = v
		}
	}
	if id == "" || slug == "" {
		return "", "", fmt.Errorf("it names no %s or %s", LegacyMarkerIDKey, LegacyMarkerSlugKey)
	}
	if !ValidProjectID(id) {
		return "", "", fmt.Errorf("its %s %q is not one scion accepts", LegacyMarkerIDKey, id)
	}
	return id, slug, nil
}

func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}
