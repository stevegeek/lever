package upgrade1x

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/stevegeek/lever/internal/proc"
)

// A home scion made holds what tells the agent to run scion and sciontool,
// which a 2.0 agent does not have: sciontool hooks in ~/.claude/settings.json,
// scion's managed instruction blocks in ~/.claude/CLAUDE.md and scion's
// skills in ~/.claude/skills. scrubHome removes them once, after the home
// is moved, and touches nothing else (spike S4). lever-agent's own
// provisioning merges lever's state into what is left at the next start.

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

// maxHomeFile bounds a home file the scrub reads: a larger one is left as
// it is.
const maxHomeFile = 8 << 20

const (
	opReadHomeFile  = "lever-upgrade-1x-read-home-file"
	opWriteHomeFile = "lever-upgrade-1x-write-home-file"
	opRemoveSkills  = "lever-upgrade-1x-remove-skills"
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

// readHomeFileScript prints .claude/$2 as base64, or exits exitAbsent or
// exitTooLarge; a link or a non-regular file is refused.
var readHomeFileScript = enterClaudeShell + `f=$2
[ -e "$f" ] || [ -L "$f" ] || exit 10
[ -f "$f" ] && [ ! -L "$f" ] || exit 33
s=$(stat -c %s -- "$f") || exit 1
[ "$s" -le ` + fmt.Sprint(maxHomeFile) + ` ] || exit 36
base64 < "$f" | tr -d '\n'
`

// writeHomeFileScript replaces .claude/$2 with stdin, by rename.
var writeHomeFileScript = enterClaudeShell + `f=$2
[ ! -L "$f" ] || exit 33
umask 077
cat > "$f.lever-1x" && mv -f -- "$f.lever-1x" "$f"
`

// removeSkillsScript removes .claude/skills/<name> for each name after $1,
// and prints the names it removed.
var removeSkillsScript = enterClaudeShell + `shift
[ -e skills ] || exit 0
[ -d skills ] && [ ! -L skills ] || exit 33
for n in "$@"; do
  if [ -e "skills/$n" ] || [ -L "skills/$n" ]; then rm -rf -- "skills/$n" || exit 1; printf '%s\n' "$n"; fi
done
`

func unshare(ctx context.Context, r proc.Runner, script, op string, args ...string) (proc.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, guestTimeout)
	defer cancel()
	return r.Run(ctx, nil, "podman", append([]string{"unshare", "sh", "-c", script, op}, args...)...)
}

// scrubHome removes scion's hooks, instruction blocks and skills from the
// moved home. A file that is absent, too large or not what the scrub
// expects is left as it is.
func (e *Env) scrubHome(ctx context.Context, agent, home string) error {
	if err := checkGuestDir("home", home); err != nil {
		return err
	}
	var did []string
	for _, f := range []struct {
		name  string
		scrub func([]byte) ([]byte, bool)
	}{
		{"settings.json", scrubSettings},
		{"CLAUDE.md", scrubInstructions},
	} {
		changed, err := e.scrubHomeFile(ctx, home, f.name, f.scrub)
		if err != nil {
			return fmt.Errorf("%s: ~/.claude/%s: %w", agent, f.name, err)
		}
		if changed {
			did = append(did, "~/.claude/"+f.name)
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
		e.logf("%s: removed scion's state from its home (%s)", agent, strings.Join(did, "; "))
	}
	return nil
}

func (e *Env) scrubHomeFile(ctx context.Context, home, name string, scrub func([]byte) ([]byte, bool)) (bool, error) {
	res, err := unshare(ctx, e.Jail, readHomeFileScript, opReadHomeFile, home, name)
	switch {
	case res.Code == exitAbsent:
		return false, nil
	case res.Code == exitTooLarge || res.Code == exitNotPlainDir:
		e.logf("warning: ~/.claude/%s in %s is too large, a symbolic link or not a regular file; it was left as it is", name, home)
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
	ctx, cancel := context.WithTimeout(ctx, guestTimeout)
	defer cancel()
	res, err = e.Jail.RunStdin(ctx, bytes.NewReader(out), nil, "podman", "unshare", "sh", "-c", writeHomeFileScript, opWriteHomeFile, home, name)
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
