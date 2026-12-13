package convbackup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/scion/layout"
	"github.com/stevegeek/lever/internal/scion/projectmarker"
	"github.com/stevegeek/lever/internal/termsafe"
)

// Guest reaches the manager's home in the jail. The home is scion's:
// <run user's home>/.scion/project-configs/<entry>/.scion/agents/<agent>/home
// (scion GetAgentHomePath), where <entry> is the one registration of
// Workspace: named <slug>__<short id> for the workspace's slug, or, made by
// an older scion, recording workspace_path Workspace. The container sees it
// as /home/scion, so the agent can write anything inside it but nothing
// above it.
//
// A podman agent's home is Lever's own and its path is known: Home set
// replaces the lookup, and Workspace is then not read.
type Guest struct {
	R         proc.Runner // the jail transport, as the run user
	Workspace string      // the tree's mount point in the jail (Backend.MountDest)
	Agent     string      // the agent's name; with no Home, its home at scion's path (the move off scion)
	// Home is the agent's home in the guest (podmanrt.Runtime.HomeDir),
	// computed by Lever from the name, never read from an agent. Set, the
	// scripts enter it directly; a Home that is a link or not a directory is
	// ErrNoHome.
	Home string
}

const (
	exitNoHome      = 10 // no agent home
	exitNoReg       = 16 // no scion registration claims the workspace
	exitNoProjects  = 11 // the home has no .claude/projects
	exitAmbiguous   = 12 // more than one registration claims the workspace
	exitNotPlainDir = 13 // .claude or .claude/projects is a link or not a directory
	exitTooLarge    = 14 // a file or the whole is past the limits
	exitNotSwapped  = 15 // a restore failed before the swap: projects is as it was
)

// maxCompressed bounds the compressed archive a capture may print; a command
// that prints more is killed.
const maxCompressed = 512 << 20

var (
	captureTimeout = 10 * time.Minute
	installTimeout = 10 * time.Minute
)

// ScionEntryShell defines lever_scion_entry WS, which sets $entry to the
// scion registration of the workspace WS under the run user's home and $n to
// the number of registrations that claim it (the caller refuses n > 1 and
// n = 0). It needs projectmarker.ProjectShell. WS is a lever constant passed
// as an argument, never spliced into the script. The entry is chosen by its
// name and settings, never by the tree's project-id, which the agent can
// rewrite; and the agent cannot reach anything above its home, so the path
// to it is not its to change. jail.AdoptScionHome finds scion's home the
// same way.
const ScionEntryShell = `lever_scion_entry() {
home=${HOME:-}
[ -n "$home" ] || { echo "HOME is not set in the jail" >&2; exit 2; }
slug=$(lever_project_slug "$1") || slug=
entry=; n=0
for s in "$home"/` + layout.ProjectConfigsRel + `/*/` + layout.SettingsRel + `; do
  [ -f "$s" ] || continue
  d=${s%/` + layout.SettingsRel + `}; d=${d##*/}
  mine=0
  if [ -n "$slug" ]; then case $d in "$slug"__*) mine=1 ;; esac; fi
  if [ "$mine" = 0 ]; then
    wp=$(grep -E '^` + layout.WorkspacePathKey + `:' "$s" 2>/dev/null | head -1 | sed 's/^` + layout.WorkspacePathKey + `:[[:space:]]*//')
    [ "$wp" = "$1" ] && mine=1
  fi
  if [ "$mine" = 1 ]; then entry=${s%/settings.yaml}; n=$((n+1)); fi
done
}
`

// homeScript resolves the agent home into $h and enters it, or exits with
// exitNoReg / exitNoHome / exitAmbiguous. $1 (workspace) and $2 (agent) are lever
// constants passed as arguments, never spliced into the script.
var homeScript = `set -u
` + projectmarker.ProjectShell + ScionEntryShell + `ws=$1; agent=$2
lever_scion_entry "$ws"
[ "$n" -le 1 ] || { echo "$n scion registrations claim $ws" >&2; exit 12; }
[ "$n" -eq 1 ] || exit 16
h=$entry/agents/$agent/home
[ -d "$h" ] && [ ! -L "$h" ] || exit 10
cd -P -- "$h" || exit 2
real=$(pwd -P)
`

// directHomeScript enters the home named by $1 into $h, or exits with
// exitNoHome when it is missing, not a directory or a link. $2 (the agent)
// is unused, kept so the later arguments keep their places.
const directHomeScript = `set -u
h=$1
[ -d "$h" ] && [ ! -L "$h" ] || exit 10
cd -P -- "$h" || exit 2
real=$(pwd -P)
`

// script returns the script for body with the home lookup Guest needs, and
// the first two arguments that lookup reads.
func (g Guest) script(body string) (script, first, second string, err error) {
	if g.Home == "" {
		return homeScript + body, g.Workspace, g.Agent, nil
	}
	if !path.IsAbs(g.Home) || path.Clean(g.Home) != g.Home || g.Home == "/" ||
		strings.ContainsFunc(g.Home, func(c rune) bool { return c < 0x20 || c == 0x7f }) {
		return "", "", "", fmt.Errorf("conversation: unusable agent home %q", g.Home)
	}
	return directHomeScript + body, g.Home, g.Agent, nil
}

// enterClaude enters the home's .claude and refuses (exitNotPlainDir) when it
// is not a plain directory: cd -P resolves a link, and pwd -P names the
// directory actually entered, whatever the agent swaps after. Every later
// path is relative to it.
const enterClaude = `cd -P -- .claude 2>/dev/null && [ "$(pwd -P)" = "$real/.claude" ] || { echo ".claude in the manager's home is not a plain directory" >&2; exit 13; }
`

// captureScript prints a gzip tar of .claude/projects. tar never follows a
// link inside it, and the precheck refuses a file past the limits before tar
// spends minutes on it. tar's status 1 (a file changed while read, the
// manager still running) still yields a whole archive, so it is success,
// reported on stderr.
var captureBody = `[ -e .claude ] || [ -L .claude ] || exit 11
` + enterClaude + `[ -e projects ] || [ -L projects ] || exit 11
[ -d projects ] && [ ! -L projects ] || { echo ".claude/projects in the manager's home is not a plain directory" >&2; exit 13; }
big=$(find projects -type f -size +` + fmt.Sprint(DefaultLimits.MaxFile/1024) + `k -print -quit 2>/dev/null)
[ -z "$big" ] || { echo "a file in .claude/projects is larger than the limit" >&2; exit 14; }
total=$(du -sk --apparent-size projects 2>/dev/null | cut -f1)
[ "${total:-0}" -le ` + fmt.Sprint(DefaultLimits.MaxTotal/1024) + ` ] || { echo ".claude/projects is larger than the limit" >&2; exit 14; }
tar -czf - projects
rc=$?
if [ "$rc" -eq 1 ]; then printf '\nLEVER-CHANGED\n' >&2; exit 0; fi
exit "$rc"
`

// installScript replaces .claude/projects with the archive on stdin. It runs
// only while the manager is suspended, unpacks into a fresh directory, and
// only then moves the current projects aside (renamed, never deleted: a
// rename moves a link, not its target) and the new one into place. A failed
// unpack leaves the current projects as they were. $3 is the stamp naming
// the directory moved aside.
const installBody = `stamp=$3
if [ ! -e .claude ] && [ ! -L .claude ]; then mkdir -m 700 .claude || exit 15; fi
` + enterClaude + `new=projects.lever-restoring-$stamp
old=projects.lever-replaced-$stamp
mkdir -m 700 -- "$new" || exit 15
if ! ( cd -- "$new" && [ "$(pwd -P)" = "$real/.claude/$new" ] && tar -xzf - --no-same-owner --no-same-permissions ); then
  rm -rf -- "$new"
  echo "unpacking the conversation failed" >&2
  exit 15
fi
if [ -e projects ] || [ -L projects ]; then
  mv -T -- projects "$old" || { rm -rf -- "$new"; exit 15; }
  echo "PARKED $old"
fi
if ! mv -T -- "$new" projects; then
  if [ -e "$old" ] || [ -L "$old" ]; then mv -T -- "$old" projects || exit 2; fi
  rm -rf -- "$new"
  exit 15
fi
`

// replaceScript makes .claude/projects hold the archive on stdin ($4
// "install") or nothing ($4 "empty"), and leaves no other conversation in
// the home: past the swap it deletes the projects it replaced, every other
// "projects*" entry, and the per-session state Claude keeps beside the
// transcripts (session records, todos, file history, session env, plans,
// tasks, the prompt history, the paste cache, shell snapshots, debug logs
// and telemetry). An entry the agent made unwritable is made writable
// first (never through a link: a link is removed, not followed). It runs
// only while the agent's claude is not running (suspended or stopped). A
// failure before the swap leaves projects as it was (exitNotSwapped); a
// leftover it could not delete is reported as LEVER-LEFTOVER.
const replaceBody = `stamp=$3; mode=$4
if [ ! -e .claude ] && [ ! -L .claude ]; then mkdir -m 700 .claude || exit 15; fi
` + enterClaude + `new=projects.lever-switching-$stamp
old=projects.lever-switched-$stamp
mkdir -m 700 -- "$new" || exit 15
if [ "$mode" = install ]; then
  if ! ( cd -- "$new" && [ "$(pwd -P)" = "$real/.claude/$new" ] && tar -xzf - --no-same-owner --no-same-permissions ); then
    rm -rf -- "$new"
    echo "unpacking the session failed" >&2
    exit 15
  fi
fi
if [ -e projects ] || [ -L projects ]; then
  mv -T -- projects "$old" || { rm -rf -- "$new"; exit 15; }
fi
if ! mv -T -- "$new" projects; then
  if [ -e "$old" ] || [ -L "$old" ]; then mv -T -- "$old" projects || exit 2; fi
  rm -rf -- "$new"
  exit 15
fi
left=0
for e in projects?* sessions todos file-history session-env plans tasks history.jsonl paste-cache shell-snapshots debug telemetry; do
  [ -e "$e" ] || [ -L "$e" ] || continue
  if [ ! -L "$e" ] && [ -d "$e" ]; then chmod -R u+rwX -- "$e" 2>/dev/null; fi
  rm -rf -- "$e" || left=1
done
[ "$left" -eq 0 ] || echo LEVER-LEFTOVER
exit 0
`

// transcriptsScript prints one marker line for .claude/projects: LEVER-NONE
// when there is no .claude, no projects, or no regular file with content and
// only directories and regular files; LEVER-SOME when a regular file has
// content; LEVER-OTHER for a link, a special file, or another "projects*"
// entry in .claude. It reads names and sizes only, follows no link, and
// fails on any find error (an unreadable directory may hide a transcript).
const transcriptsBody = `[ -e .claude ] || [ -L .claude ] || { echo LEVER-NONE; exit 0; }
` + enterClaude + `for e in projects?*; do
  [ -e "$e" ] || [ -L "$e" ] || continue
  echo LEVER-OTHER; exit 0
done
[ -e projects ] || [ -L projects ] || { echo LEVER-NONE; exit 0; }
[ -d projects ] && [ ! -L projects ] || { echo ".claude/projects in the manager's home is not a plain directory" >&2; exit 13; }
other=$(find projects ! -type d ! -type f -print -quit) || exit 2
[ -z "$other" ] || { echo LEVER-OTHER; exit 0; }
some=$(find projects -type f -size +0c -print -quit) || exit 2
[ -z "$some" ] || { echo LEVER-SOME; exit 0; }
echo LEVER-NONE
`

// Transcripts is what Guest.Transcripts found in the manager's home.
type Transcripts int

const (
	// TranscriptsNone: no .claude/projects, or one holding only directories
	// and empty regular files, and no other "projects*" entry in .claude.
	TranscriptsNone Transcripts = iota + 1
	// TranscriptsSome: .claude/projects holds a regular file with content.
	TranscriptsSome
	// TranscriptsOther: a link or a special file in .claude/projects, or
	// another "projects*" entry in .claude. Not proof either way.
	TranscriptsOther
)

var transcriptsTimeout = time.Minute

// Transcripts looks, from the guest, at what .claude/projects holds, reading
// names and sizes only. Only TranscriptsNone with a nil error proves the home
// holds no conversation.
func (g Guest) Transcripts(ctx context.Context) (Transcripts, error) {
	ctx, cancel := context.WithTimeout(ctx, transcriptsTimeout)
	defer cancel()
	ctx = proc.WithOutputLimit(ctx, 4<<10)
	script, a1, a2, err := g.script(transcriptsBody)
	if err != nil {
		return 0, err
	}
	res, err := g.R.Run(ctx, nil, "bash", "--noprofile", "--norc", "-c", script, "lever-conversation", a1, a2)
	if err == nil && res.Code != 0 {
		err = fmt.Errorf("exit status %d", res.Code)
	}
	if err != nil {
		switch res.Code {
		case exitNoHome, exitNoReg:
			return 0, noHome(res.Code)
		case exitNotPlainDir:
			return 0, ErrNotPlainDir
		}
		return 0, fmt.Errorf("reading the manager's transcripts in the jail: %v%s", err, stderrTail(res.Stderr))
	}
	switch strings.TrimSpace(res.Stdout) {
	case "LEVER-NONE":
		return TranscriptsNone, nil
	case "LEVER-SOME":
		return TranscriptsSome, nil
	case "LEVER-OTHER":
		return TranscriptsOther, nil
	}
	return 0, errors.New("reading the manager's transcripts in the jail: unexpected output")
}

// ErrNoHome means lever found no home for the manager in the jail: no
// registration claims the workspace, or the record has no home directory.
var ErrNoHome = errors.New("lever found no home for the manager in the jail")

// ErrNoRegistration is the ErrNoHome of a lookup that found no scion
// registration of the workspace at all: lever cannot tell whether scion
// still keeps a home of the agent somewhere it did not find. It Is
// ErrNoHome.
var ErrNoRegistration = fmt.Errorf("%w: no scion registration claims the workspace", ErrNoHome)

// noHome is the error of a home lookup's exit code (exitNoHome or
// exitNoReg).
func noHome(code int) error {
	if code == exitNoReg {
		return ErrNoRegistration
	}
	return ErrNoHome
}

// ErrNotSwapped wraps an Install error known to have left .claude/projects
// as it was. Any other Install error may have come after the swap.
var ErrNotSwapped = errors.New("the conversation in the manager's home was not changed")

var stampRE = regexp.MustCompile(`^[0-9A-Za-z-]{1,40}$`)

// ErrNotPlainDir means the agent replaced .claude or .claude/projects with a
// link or non-directory; lever does not follow it.
var ErrNotPlainDir = errors.New("the manager's .claude/projects is not a plain directory in its home; lever does not follow links the agent made")

// Capture reads .claude/projects from the guest as a gzip tar (names
// beginning "projects"), returned as a string to spare a copy of what can be
// hundreds of megabytes. found is false when there is no projects directory.
// changed reports that a file changed while it was read.
func (g Guest) Capture(ctx context.Context) (archive string, found, changed bool, err error) {
	return g.CaptureMax(ctx, maxCompressed)
}

// CaptureMax is Capture with a smaller bound on the compressed archive
// (at most maxCompressed): past it the command is killed and the error
// wraps ErrTooLarge, so lever never holds more than max of it.
func (g Guest) CaptureMax(ctx context.Context, max int64) (archive string, found, changed bool, err error) {
	if max <= 0 || max > maxCompressed {
		max = maxCompressed
	}
	ctx, cancel := context.WithTimeout(ctx, captureTimeout)
	defer cancel()
	ctx = proc.WithOutputLimit(ctx, int(max))
	script, a1, a2, err := g.script(captureBody)
	if err != nil {
		return "", false, false, err
	}
	res, err := g.R.Run(ctx, nil, "bash", "--noprofile", "--norc", "-c", script, "lever-conversation", a1, a2)
	if err == nil && res.Code != 0 {
		err = fmt.Errorf("exit status %d", res.Code)
	}
	switch {
	case err == nil:
		return res.Stdout, true, hasLine(res.Stderr, "LEVER-CHANGED"), nil
	case errors.Is(err, proc.ErrOutputLimit):
		return "", false, false, fmt.Errorf("%w: reading the conversation printed more than %d MiB (the compressed archive, or warnings); nothing was saved", ErrTooLarge, max>>20)
	}
	switch res.Code {
	case exitNoHome, exitNoReg:
		return "", false, false, noHome(res.Code)
	case exitNoProjects:
		return "", false, false, nil
	case exitNotPlainDir:
		return "", false, false, ErrNotPlainDir
	case exitTooLarge:
		return "", false, false, fmt.Errorf("%w (%d MiB a file, %d MiB in all)", ErrTooLarge, DefaultLimits.MaxFile>>20, DefaultLimits.MaxTotal>>20)
	}
	return "", false, false, fmt.Errorf("reading the manager's conversation in the jail: %v%s", err, stderrTail(res.Stderr))
}

func hasLine(s, line string) bool {
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) == line {
			return true
		}
	}
	return false
}

// Install puts archive (names relative to projects) into the manager's home
// as .claude/projects, moving the current one aside as
// .claude/projects.lever-replaced-<stamp>. The caller suspends the manager
// first. parked names what was moved aside ("" when nothing).
func (g Guest) Install(ctx context.Context, archive io.Reader, stamp string) (parked string, err error) {
	if !stampRE.MatchString(stamp) {
		return "", fmt.Errorf("conversation restore: bad stamp %q", stamp)
	}
	ctx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()
	ctx = proc.WithOutputLimit(ctx, 64<<10)
	script, a1, a2, err := g.script(installBody)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNotSwapped, err)
	}
	res, err := g.R.RunStdin(ctx, archive, nil, "bash", "--noprofile", "--norc", "-c", script, "lever-conversation", a1, a2, stamp)
	if err == nil && res.Code != 0 {
		err = fmt.Errorf("exit status %d", res.Code)
	}
	if err != nil {
		switch res.Code {
		case exitNoHome, exitNoReg:
			return "", fmt.Errorf("%w: %w (is its record there? `lever up` first)", ErrNotSwapped, noHome(res.Code))
		case exitNotPlainDir:
			return "", fmt.Errorf("%w: %w", ErrNotSwapped, ErrNotPlainDir)
		case exitNotSwapped:
			return "", fmt.Errorf("%w: writing the conversation into the jail failed%s", ErrNotSwapped, stderrTail(res.Stderr))
		}
		// Any other failure (a timeout, a lost transport): the guest may
		// have swapped the files anyway.
		return "", fmt.Errorf("writing the conversation into the jail: %v%s", err, stderrTail(res.Stderr))
	}
	for _, line := range strings.Split(res.Stdout, "\n") {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "PARKED "); ok {
			parked = ".claude/" + p
		}
	}
	return parked, nil
}

// ErrTooLarge means a capture found the conversation past lever's limits.
var ErrTooLarge = errors.New("the agent's conversation is past lever's limits")

// ErrLeftover means Replace swapped the transcripts in but could not delete
// all of what the home held before: the agent may still see another
// session's files.
var ErrLeftover = errors.New("the agent's home still holds files of the session it left")

// Replace makes the agent's .claude/projects hold archive (names relative to
// projects), or nothing when archive is nil, and deletes every other
// conversation from the home (see replaceScript). The caller suspends or
// stops the agent first and keeps its own copy of what was there: nothing
// is moved aside. An error wrapping ErrNotSwapped changed nothing.
func (g Guest) Replace(ctx context.Context, archive io.Reader, stamp string) error {
	if !stampRE.MatchString(stamp) {
		return fmt.Errorf("session switch: bad stamp %q", stamp)
	}
	mode, in := "install", archive
	if archive == nil {
		mode, in = "empty", strings.NewReader("")
	}
	ctx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()
	ctx = proc.WithOutputLimit(ctx, 64<<10)
	script, a1, a2, err := g.script(replaceBody)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotSwapped, err)
	}
	res, err := g.R.RunStdin(ctx, in, nil, "bash", "--noprofile", "--norc", "-c", script, "lever-session", a1, a2, stamp, mode)
	if err == nil && res.Code != 0 {
		err = fmt.Errorf("exit status %d", res.Code)
	}
	if err != nil {
		switch res.Code {
		case exitNoHome, exitNoReg:
			return fmt.Errorf("%w: %w", ErrNotSwapped, noHome(res.Code))
		case exitNotPlainDir:
			return fmt.Errorf("%w: %w", ErrNotSwapped, ErrNotPlainDir)
		case exitNotSwapped:
			return fmt.Errorf("%w: writing the session into the jail failed%s", ErrNotSwapped, stderrTail(res.Stderr))
		}
		return fmt.Errorf("writing the session into the jail: %v%s", err, stderrTail(res.Stderr))
	}
	if hasLine(res.Stdout, "LEVER-LEFTOVER") {
		return ErrLeftover
	}
	return nil
}

// stderrTail is the last line of stderr made safe to print, as ": <line>".
func stderrTail(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return ": " + termsafe.Sanitize(s)
}
