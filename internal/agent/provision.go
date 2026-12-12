package agent

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The baselines a fresh home gets, from scion's claude harness at Lever's pin
// (harnesses/claude/home/), so a diff against scion's is one command. The
// differences: claude.json has no projects key (scion's names a scion path;
// /workspace is written instead), and settings.json has no hooks and gains
// skipDangerousModePermissionPrompt, where Claude Code 2.1.322 keeps the
// bypass-permissions acceptance (spike S4).
var (
	//go:embed claudehome/claude.json
	baselineClaudeJSON []byte
	//go:embed claudehome/settings.json
	baselineSettingsJSON []byte
)

// Files ProvisionClaude reads and writes, relative to the home.
const (
	claudeJSONRel     = ".claude.json"
	claudeDirRel      = ".claude"
	claudeSettingsRel = ".claude/settings.json"
	claudeMDRel       = ".claude/CLAUDE.md"
	claudeSkillsRel   = ".claude/skills"
)

// maxHomeFileBytes caps every read of a file in the agent-writable home. A
// file over it is set aside like one that does not parse.
const maxHomeFileBytes = 8 << 20

// Managed-block markers in ~/.claude/CLAUDE.md.
const (
	leverManagedBegin = "<!-- BEGIN LEVER MANAGED -->"
	leverManagedEnd   = "<!-- END LEVER MANAGED -->"
)

// scionManagedBegin and scionManagedEnd are the markers scion's
// project_instructions strips (scion_harness.py at the pin), in its order.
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
// tell the agent to run scion and sciontool, which a podman agent does not
// have. They are removed by name, and no other skill is touched (spike S4).
var scionSkills = []string{
	"git-operations", "scion-agent-manage", "scion-cli-operations", "scion-conversation",
	"scion-messaging", "scion-scheduler", "scion-web-serving", "team-creation",
}

// sciontoolHookPrefix starts every hook command scion wrote.
const sciontoolHookPrefix = "sciontool "

// ProvisionConfig drives ProvisionClaude.
type ProvisionConfig struct {
	Home, Workspace, Instructions, ClaudeVersion string
	// Log reports a file set aside or scion state removed. nil discards it.
	Log func(format string, args ...any)
}

// ProvisionClaude writes Claude Code's first-run state into the home, at
// every start: the part of scion's provision.py Lever needs. Everything is
// merged into what is there.
//
// The home is the agent's: all work goes through an os.Root anchored at it,
// a link or a non-regular file at any path used is refused, and every read
// is capped. A JSON file that does not parse or is over the cap is renamed
// aside and replaced.
func ProvisionClaude(c ProvisionConfig) error {
	logf := c.Log
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if c.Workspace == "" {
		return errors.New("provision: no workspace")
	}
	r, err := os.OpenRoot(c.Home)
	if err != nil {
		return fmt.Errorf("provision: %w", err)
	}
	defer r.Close()
	if err := refuseLink(r, claudeDirRel, true); err != nil {
		return err
	}
	if err := r.MkdirAll(claudeDirRel, 0o700); err != nil {
		return fmt.Errorf("provision: %w", err)
	}

	err = mergeJSONFile(r, claudeJSONRel, logf, func(b []byte) ([]byte, error) {
		return mergeClaudeJSON(b, c.Workspace, c.ClaudeVersion)
	})
	if err != nil {
		return err
	}
	if err := mergeJSONFile(r, claudeSettingsRel, logf, mergeUserSettings); err != nil {
		return err
	}

	md, err := readConfined(r, claudeMDRel, maxHomeFileBytes)
	switch {
	case errors.Is(err, os.ErrNotExist):
		md = nil
	case errors.Is(err, errTooLarge):
		if err := setAside(r, claudeMDRel, logf, err); err != nil {
			return err
		}
		md = nil
	case err != nil:
		return fmt.Errorf("provision: %w", err)
	}
	if out := mergeInstructions(string(md), c.Instructions); out == "" {
		if err := r.Remove(claudeMDRel); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("provision: %w", err)
		}
	} else if err := writeConfined(r, claudeMDRel, []byte(out), 0o600); err != nil {
		return fmt.Errorf("provision: %w", err)
	}

	return removeScionSkills(r, logf)
}

// mergeJSONFile reads rel, merges it with merge (nil for an absent file),
// and writes the result. A file that does not parse or is over the cap is
// set aside and merged as absent.
func mergeJSONFile(r *os.Root, rel string, logf func(string, ...any), merge func([]byte) ([]byte, error)) error {
	b, err := readConfined(r, rel, maxHomeFileBytes)
	switch {
	case errors.Is(err, os.ErrNotExist):
		b = nil
	case errors.Is(err, errTooLarge):
		if err := setAside(r, rel, logf, err); err != nil {
			return err
		}
		b = nil
	case err != nil:
		return fmt.Errorf("provision: %w", err)
	}
	out, err := merge(b)
	if errors.Is(err, errNotObject) {
		if err := setAside(r, rel, logf, err); err != nil {
			return err
		}
		out, err = merge(nil)
	}
	if err != nil {
		return fmt.Errorf("provision %s: %w", rel, err)
	}
	if err := writeConfined(r, rel, out, 0o600); err != nil {
		return fmt.Errorf("provision: %w", err)
	}
	return nil
}

// setAside renames a file Lever cannot use to <name>.lever-bad-<unix ns>, so
// the agent's data is kept but no longer read.
func setAside(r *os.Root, rel string, logf func(string, ...any), why error) error {
	aside := rel + ".lever-bad-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := r.Rename(rel, aside); err != nil {
		return fmt.Errorf("provision: set aside %s: %w", rel, err)
	}
	logf("~/%s set aside as ~/%s and replaced: %v", rel, aside, why)
	return nil
}

// errNotObject marks JSON that does not parse as one object.
var errNotObject = errors.New("not a JSON object")

func decodeObject(b []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%w: %v", errNotObject, err)
	}
	if m == nil {
		return nil, errNotObject
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing data", errNotObject)
	}
	return m, nil
}

func encodeObject(m map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// defaultProjectEntry is provision.py's project entry for a workspace Claude
// has not seen.
func defaultProjectEntry() map[string]any {
	return map[string]any{
		"allowedTools":                            []any{},
		"mcpContextUris":                          []any{},
		"mcpServers":                              map[string]any{},
		"enabledMcpjsonServers":                   []any{},
		"disabledMcpjsonServers":                  []any{},
		"hasTrustDialogAccepted":                  true,
		"projectOnboardingSeenCount":              json.Number("1"),
		"hasClaudeMdExternalIncludesApproved":     false,
		"hasClaudeMdExternalIncludesWarningShown": false,
		"exampleFiles":                            []any{},
	}
}

// claudeVersionRE is the version claude --version prints first.
var claudeVersionRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([.+-][0-9A-Za-z.+-]{0,32})?$`)

// ParseClaudeVersion returns the version from claude --version's output
// ("2.1.322 (Claude Code)"), or "" when it does not read as one.
func ParseClaudeVersion(out string) string {
	f := strings.Fields(out)
	if len(f) == 0 || !claudeVersionRE.MatchString(f[0]) {
		return ""
	}
	return f[0]
}

// mergeClaudeJSON returns ~/.claude.json with Lever's first-run state:
// the baseline when existing is nil; then always the onboarding and bypass
// acceptance, the workspace's project entry merged (its keys kept, trust
// accepted), and the version keys when version is set. The top-level
// mcpServers (where boot's `claude mcp add --scope user` writes) and every
// other key are kept. customApiKeyResponses is never written. JSON that is
// not one object is errNotObject.
func mergeClaudeJSON(existing []byte, workspace, version string) ([]byte, error) {
	src := existing
	if src == nil {
		src = baselineClaudeJSON
	}
	m, err := decodeObject(src)
	if err != nil {
		return nil, err
	}
	m["hasCompletedOnboarding"] = true
	m["bypassPermissionsModeAccepted"] = true
	projects, _ := m["projects"].(map[string]any)
	if projects == nil {
		projects = map[string]any{}
	}
	entry, _ := projects[workspace].(map[string]any)
	if entry == nil {
		entry = defaultProjectEntry()
	}
	entry["hasTrustDialogAccepted"] = true
	if n, ok := entry["projectOnboardingSeenCount"].(json.Number); !ok || !numberAtLeastOne(n) {
		entry["projectOnboardingSeenCount"] = json.Number("1")
	}
	projects[workspace] = entry
	m["projects"] = projects
	if version != "" {
		m["lastOnboardingVersion"] = version
		m["lastReleaseNotesSeen"] = version
	}
	return encodeObject(m)
}

func numberAtLeastOne(n json.Number) bool {
	f, err := n.Float64()
	return err == nil && f >= 1
}

// mergeUserSettings returns ~/.claude/settings.json: the baseline when
// existing is nil, else existing with every top-level baseline key it lacks
// filled in (so boot's env block and the agent's own choices are kept);
// skipDangerousModePermissionPrompt always true; and every hook whose
// command starts with "sciontool " removed, with a group or an event left
// empty by that. JSON that is not one object is errNotObject.
func mergeUserSettings(existing []byte) ([]byte, error) {
	base, err := decodeObject(baselineSettingsJSON)
	if err != nil {
		return nil, err
	}
	m := base
	if existing != nil {
		if m, err = decodeObject(existing); err != nil {
			return nil, err
		}
		for k, v := range base {
			if _, ok := m[k]; !ok {
				m[k] = v
			}
		}
	}
	m["skipDangerousModePermissionPrompt"] = true
	scrubScionHooks(m)
	return encodeObject(m)
}

// scrubScionHooks removes scion's hooks from a settings object. A shape it
// does not expect is left as it is.
func scrubScionHooks(m map[string]any) {
	hooks, ok := m["hooks"].(map[string]any)
	if !ok {
		return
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
}

// mergeInstructions returns ~/.claude/CLAUDE.md: the instructions as
// "# Agent Instructions" in Lever's managed block, followed by what the
// agent wrote outside any managed block. Old Lever and scion blocks are
// stripped first; a begin marker with no end aborts that strip and keeps
// the text, as scion did, so nothing the agent wrote is lost. "" means the
// file should not exist.
func mergeInstructions(existing, instructions string) string {
	rest := existing
	for _, fam := range [][2][]string{
		{{leverManagedBegin}, {leverManagedEnd}},
		{scionManagedBegin, scionManagedEnd},
	} {
		for range 16 {
			next, ok := stripManagedBlock(rest, fam[0], fam[1])
			if !ok {
				break
			}
			rest = next
		}
	}
	rest = strings.TrimSpace(rest)
	instr := strings.TrimSpace(instructions)
	var out strings.Builder
	if instr != "" {
		out.WriteString(leverManagedBegin + "\n\n# Agent Instructions\n\n" + instr + "\n\n" + leverManagedEnd + "\n")
	}
	if rest != "" {
		if out.Len() > 0 {
			out.WriteString("\n")
		}
		out.WriteString(rest + "\n")
	}
	return out.String()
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

// removeScionSkills removes scion's skills from ~/.claude/skills, by name.
func removeScionSkills(r *os.Root, logf func(string, ...any)) error {
	if err := refuseLink(r, claudeSkillsRel, true); err != nil {
		return err
	}
	var removed []string
	for _, name := range scionSkills {
		rel := claudeSkillsRel + "/" + name
		if _, err := r.Lstat(rel); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return fmt.Errorf("provision: %w", err)
		}
		if err := r.RemoveAll(rel); err != nil {
			return fmt.Errorf("provision: remove scion skill %s: %w", name, err)
		}
		removed = append(removed, name)
	}
	if len(removed) > 0 {
		logf("removed scion's skills from ~/%s: %s", claudeSkillsRel, strings.Join(removed, ", "))
	}
	return nil
}
