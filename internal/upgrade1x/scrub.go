package upgrade1x

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/stevegeek/lever/internal/proc"
)

// A home scion made holds what tells the agent to run scion and sciontool,
// which a 2.0 agent does not have: sciontool hooks in ~/.claude/settings.json,
// scion's managed instruction blocks in ~/.claude/CLAUDE.md and scion's
// skills in ~/.claude/skills. scrubHome removes them once, after the home
// is moved (spike S4). lever-agent's own provisioning merges lever's state
// into what is left at the next start.
//
// The home was mounted at /home/scion for 1.x's agent user, scion; 2.0's
// agent user is lever, its home /home/lever. scrubHome rewrites the
// absolute /home/scion paths in the files Claude and lever read (homePathFiles
// and the session records); the transcripts are history and are left as
// they are.

// scionManagedBegin and scionManagedEnd are the markers scion's
// project_instructions strips (scion_harness.py at Lever 1.x's pin), in its
// order.
var (
	scionManagedBegin = []string{
		"<!-- BEGIN SCION MANAGED CODEX INSTRUCTIONS -->",
		"<!-- BEGIN SCION MANAGED HERMES INSTRUCTIONS -->",
		"<!-- SCION_MANAGED_BEGIN -->",
		"<!-- BEGIN SCION MANAGED -->",
	}
	scionManagedEnd = []string{
		"<!-- END SCION MANAGED CODEX INSTRUCTIONS -->",
		"<!-- END SCION MANAGED HERMES INSTRUCTIONS -->",
		"<!-- SCION_MANAGED_END -->",
		"<!-- END SCION MANAGED -->",
	}
)

// scionSkills are the skills scion's template put in a home it made. They
// are removed by name; no other skill is touched.
var scionSkills = []string{
	"git-operations", "scion-agent-manage", "scion-cli-operations", "scion-conversation",
	"scion-messaging", "scion-scheduler", "scion-web-serving", "team-creation",
}

// sciontoolHookPrefix starts every hook command scion wrote.
const sciontoolHookPrefix = "sciontool "

// The agent's home in its container, in 1.x and in 2.0.
const (
	oldContainerHome = "/home/scion"
	newContainerHome = "/home/lever"
)

// homePathFiles are the files, relative to the home, whose /home/scion
// paths are rewritten: Claude Code's user config, its settings and its
// plugin records. ~/.claude/sessions/*.json are rewritten too.
var homePathFiles = []string{
	".claude.json",
	".claude/settings.local.json",
	".claude/plugins/installed_plugins.json",
	".claude/plugins/known_marketplaces.json",
}

// sessionsRel is Claude Code's directory of session records in the home.
const sessionsRel = ".claude/sessions"

// maxSessionFiles bounds the session records rewritten in one home.
const maxSessionFiles = 256

// maxHomeFile bounds a home file the scrub reads: a larger one is left as
// it is.
const maxHomeFile = 8 << 20

const (
	opReadHomeFile  = "lever-upgrade-1x-read-home-file"
	opWriteHomeFile = "lever-upgrade-1x-write-home-file"
	opRemoveSkills  = "lever-upgrade-1x-remove-skills"
	opListSessions  = "lever-upgrade-1x-list-sessions"
	exitAbsent      = 10
	exitTooLarge    = 36
)

// enterClaudeShell enters home $1 and refuses a .claude that is a link or
// not a directory. Every script runs under podman unshare: a process that
// was root in the container may own files in the home.
const enterClaudeShell = `set -u
h=$1
cd -P -- "$h" || exit 1; [ "$(pwd -P)" = "$h" ] || exit 23
if [ -L .claude ] || { [ -e .claude ] && [ ! -d .claude ]; }; then exit 33; fi
[ -d .claude ] || exit 10
cd .claude || exit 1
`

// enterHomeFileShell enters home $1, then the directory of $2 (a path
// relative to the home, checked by homeRel), and sets $f to $2's last
// element. An absent directory exits exitAbsent; a link on the way, or a
// directory that is not one, exits exitNotPlainDir.
const enterHomeFileShell = `set -u
h=$1
cd -P -- "$h" || exit 1; [ "$(pwd -P)" = "$h" ] || exit 23
case $2 in
  */*) d=${2%/*}; f=${2##*/} ;;
  *) d=; f=$2 ;;
esac
if [ -n "$d" ]; then
  [ -e "$d" ] || [ -L "$d" ] || exit 10
  cd -P -- "$d" 2>/dev/null || exit 33
  [ "$(pwd -P)" = "$h/$d" ] || exit 33
fi
`

// readHomeFileScript prints $2 as base64, or exits exitAbsent or
// exitTooLarge; a link or a non-regular file is refused.
var readHomeFileScript = enterHomeFileShell + `[ -e "$f" ] || [ -L "$f" ] || exit 10
[ -f "$f" ] && [ ! -L "$f" ] || exit 33
s=$(stat -c %s -- "$f") || exit 1
[ "$s" -le ` + fmt.Sprint(maxHomeFile) + ` ] || exit 36
base64 < "$f" | tr -d '\n'
`

// writeHomeFileScript replaces $2 with stdin, by rename. $2 must be a
// regular file, not a link. The temp file is made by mktemp, exclusively
// and under an unpredictable name, in $2's directory (entered with no link
// on the way), so no name the agent planted there is opened or followed.
var writeHomeFileScript = enterHomeFileShell + `[ -e "$f" ] || [ -L "$f" ] || exit 10
[ -f "$f" ] && [ ! -L "$f" ] || exit 33
umask 077
t=$(mktemp -- "./.lever-1x.XXXXXXXX") || exit 1
[ -f "$t" ] && [ ! -L "$t" ] || exit 1
if cat > "$t" && [ -f "$f" ] && [ ! -L "$f" ] && mv -f -- "$t" "$f"; then exit 0; fi
rm -f -- "$t"
exit 1
`

// listSessionsScript prints the names of the regular *.json files in
// .claude/sessions, one per line, at most maxSessionFiles+1 of them (one
// past the bound tells the scrub there were more).
var listSessionsScript = enterHomeFileShell + `[ -e "$f" ] || [ -L "$f" ] || exit 10
[ -d "$f" ] && [ ! -L "$f" ] || exit 33
cd -- "$f" || exit 1
n=0
for s in *.json; do
  if [ -f "$s" ] && [ ! -L "$s" ]; then
    printf '%s\n' "$s"
    n=$((n+1)); [ "$n" -le ` + fmt.Sprint(maxSessionFiles) + ` ] || break
  fi
done
exit 0
`

// homeRel checks a path relative to the home: clean, relative, plain
// names only.
func homeRel(rel string) error {
	if rel == "" || path.IsAbs(rel) || path.Clean(rel) != rel || strings.HasPrefix(rel, "..") ||
		!homeRelRE.MatchString(rel) {
		return fmt.Errorf("%q is not a plain path in the home", rel)
	}
	return nil
}

var (
	homeRelRE     = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	sessionFileRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}\.json$`)
)

// removeSkillsScript removes .claude/skills/<name> for each name after $1,
// and prints the names it removed.
var removeSkillsScript = enterClaudeShell + `shift
[ -e skills ] || exit 0
[ -d skills ] && [ ! -L skills ] || exit 33
for n in "$@"; do
  if [ -e "skills/$n" ] || [ -L "skills/$n" ]; then rm -rf -- "skills/$n" || exit 1; printf '%s\n' "$n"; fi
done
`

// unshare runs script under podman unshare. Its output is bounded: by the
// limit ctx carries, else by guestOutputLimit.
func unshare(ctx context.Context, r proc.Runner, script, op string, args ...string) (proc.Result, error) {
	ctx, cancel := context.WithTimeout(boundOutput(ctx), guestTimeout)
	defer cancel()
	return r.Run(ctx, nil, "podman", append([]string{"unshare", "sh", "-c", script, op}, args...)...)
}

// scrubHome removes scion's hooks, instruction blocks and skills from the
// moved home, and rewrites its /home/scion paths. A file that is absent,
// too large or not what the scrub expects is left as it is. Each change is
// one a second run finds done.
func (e *Env) scrubHome(ctx context.Context, agent, home string) error {
	if err := checkGuestDir("home", home); err != nil {
		return err
	}
	type homeFile struct {
		rel   string
		scrub func([]byte) ([]byte, bool)
	}
	files := []homeFile{
		{".claude/settings.json", then(scrubSettings, rewriteHomePaths)},
		{".claude/CLAUDE.md", then(scrubInstructions, rewriteHomePaths)},
	}
	for _, rel := range homePathFiles {
		files = append(files, homeFile{rel, rewriteHomePaths})
	}
	sessions, err := e.sessionFiles(ctx, agent, home)
	if err != nil {
		return err
	}
	for _, rel := range sessions {
		files = append(files, homeFile{rel, rewriteHomePaths})
	}
	var did []string
	for _, f := range files {
		changed, err := e.scrubHomeFile(ctx, home, f.rel, f.scrub)
		if err != nil {
			return fmt.Errorf("%s: ~/%s: %w", agent, f.rel, err)
		}
		if changed {
			did = append(did, "~/"+f.rel)
		}
	}
	res, err := unshare(ctx, e.Jail, removeSkillsScript, opRemoveSkills, append([]string{home}, scionSkills...)...)
	switch {
	case res.Code == exitAbsent:
	case res.Code == exitNotPlainDir:
		e.logf("%s: warning: ~/.claude or ~/.claude/skills in its home is a symbolic link or not a directory; scion's skills were left there", agent)
	case err != nil:
		return fmt.Errorf("%s: removing scion's skills: %w", agent, exitError(res, err))
	default:
		if names := strings.Fields(res.Stdout); len(names) > 0 {
			did = append(did, "the skills "+strings.Join(names, ", "))
		}
	}
	if len(did) > 0 {
		e.logf("%s: removed scion's state from its home and rewrote its %s paths to %s (%s)", agent, oldContainerHome, newContainerHome, strings.Join(did, "; "))
	}
	return nil
}

// then runs a, then b on a's result.
func then(a, b func([]byte) ([]byte, bool)) func([]byte) ([]byte, bool) {
	return func(in []byte) ([]byte, bool) {
		out, ca := a(in)
		out, cb := b(out)
		return out, ca || cb
	}
}

// sessionFiles are the session records in the home, relative to it, at
// most maxSessionFiles; a name that is not a plain *.json is skipped.
func (e *Env) sessionFiles(ctx context.Context, agent, home string) ([]string, error) {
	res, err := unshare(ctx, e.Jail, listSessionsScript, opListSessions, home, sessionsRel)
	switch {
	case res.Code == exitAbsent:
		return nil, nil
	case res.Code == exitNotPlainDir:
		e.logf("%s: warning: ~/%s in its home is a symbolic link or not a directory; its records were left as they are", agent, sessionsRel)
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("%s: listing ~/%s: %w", agent, sessionsRel, exitError(res, err))
	}
	var out []string
	for _, n := range strings.Fields(res.Stdout) {
		if !sessionFileRE.MatchString(n) {
			continue
		}
		if len(out) == maxSessionFiles {
			e.logf("%s: warning: more than %d records in ~/%s; the rest were left as they are", agent, maxSessionFiles, sessionsRel)
			break
		}
		out = append(out, sessionsRel+"/"+n)
	}
	return out, nil
}

// homePathRE is /home/scion as a whole path element: at the end, or before
// a character that cannot continue a user name.
var homePathRE = regexp.MustCompile(regexp.QuoteMeta(oldContainerHome) + `($|[^A-Za-z0-9._-])`)

// rewriteHomePaths rewrites each /home/scion path element to /home/lever,
// byte for byte otherwise, so a file's format is kept. /home/scionx and
// the like are left.
func rewriteHomePaths(b []byte) ([]byte, bool) {
	if !bytes.Contains(b, []byte(oldContainerHome)) {
		return b, false
	}
	out := homePathRE.ReplaceAll(b, []byte(newContainerHome+"$1"))
	return out, !bytes.Equal(out, b)
}

func (e *Env) scrubHomeFile(ctx context.Context, home, rel string, scrub func([]byte) ([]byte, bool)) (bool, error) {
	if err := homeRel(rel); err != nil {
		return false, err
	}
	res, err := unshare(proc.WithOutputLimit(ctx, maxHomeFile/3*4+16), e.Jail, readHomeFileScript, opReadHomeFile, home, rel)
	switch {
	case res.Code == exitAbsent:
		return false, nil
	case res.Code == exitTooLarge || res.Code == exitNotPlainDir:
		e.logf("warning: ~/%s in %s is too large, a symbolic link or not a regular file; it was left as it is", rel, home)
		return false, nil
	case err != nil:
		return false, exitError(res, err)
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(res.Stdout))
	if err != nil {
		return false, fmt.Errorf("reading it: %w", err)
	}
	out, changed := scrub(b)
	if !changed {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, guestOutputLimit), guestTimeout)
	defer cancel()
	res, err = e.Jail.RunStdin(ctx, bytes.NewReader(out), nil, "podman", "unshare", "sh", "-c", writeHomeFileScript, opWriteHomeFile, home, rel)
	if err != nil {
		return false, exitError(res, err)
	}
	return true, nil
}

// scrubSettings removes every hook whose command starts with "sciontool ",
// and a group or an event left empty by that. JSON that is not one object,
// or a shape it does not expect, is left as it is.
func scrubSettings(b []byte) ([]byte, bool) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var m map[string]any
	if d.Decode(&m) != nil || m == nil {
		return b, false
	}
	if !scrubScionHooks(m) {
		return b, false
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return b, false
	}
	return append(out, '\n'), true
}

// scrubScionHooks removes scion's hooks from a settings object and reports
// whether it removed any.
func scrubScionHooks(m map[string]any) bool {
	hooks, ok := m["hooks"].(map[string]any)
	if !ok {
		return false
	}
	removedAny := false
	for event, v := range hooks {
		groups, ok := v.([]any)
		if !ok {
			continue
		}
		kept := groups[:0:0]
		removed := false
		for _, g := range groups {
			gm, ok := g.(map[string]any)
			if !ok {
				kept = append(kept, g)
				continue
			}
			hs, ok := gm["hooks"].([]any)
			if !ok {
				kept = append(kept, g)
				continue
			}
			keptHooks := hs[:0:0]
			for _, h := range hs {
				if hm, ok := h.(map[string]any); ok {
					if cmd, ok := hm["command"].(string); ok && strings.HasPrefix(strings.TrimSpace(cmd), sciontoolHookPrefix) {
						removed = true
						continue
					}
				}
				keptHooks = append(keptHooks, h)
			}
			if len(keptHooks) == len(hs) {
				kept = append(kept, g)
				continue
			}
			if len(keptHooks) > 0 {
				gm["hooks"] = keptHooks
				kept = append(kept, gm)
			}
		}
		if !removed {
			continue
		}
		removedAny = true
		if len(kept) == 0 {
			delete(hooks, event)
		} else {
			hooks[event] = kept
		}
	}
	if removedAny && len(hooks) == 0 {
		delete(m, "hooks")
	}
	return removedAny
}

// scrubInstructions strips scion's managed blocks. A begin marker with no
// end stops the strip and keeps the text, as scion did, so nothing the agent
// wrote is lost.
func scrubInstructions(b []byte) ([]byte, bool) {
	rest, changed := string(b), false
	for range 16 {
		next, ok := stripManagedBlock(rest, scionManagedBegin, scionManagedEnd)
		if !ok {
			break
		}
		rest, changed = next, true
	}
	if !changed {
		return b, false
	}
	if rest = strings.TrimSpace(rest); rest != "" {
		rest += "\n"
	}
	return []byte(rest), true
}

// stripManagedBlock removes the first block that opens with one of begins
// (tried in order, as scion does) and closes with one of ends. ok is false
// when there is no begin marker, or no end after it.
func stripManagedBlock(content string, begins, ends []string) (string, bool) {
	start, bm := -1, ""
	for _, m := range begins {
		if i := strings.Index(content, m); i >= 0 {
			start, bm = i, m
			break
		}
	}
	if start < 0 {
		return content, false
	}
	from := start + len(bm)
	for _, m := range ends {
		if i := strings.Index(content[from:], m); i >= 0 {
			return content[:start] + content[from+i+len(m):], true
		}
	}
	return content, false
}
