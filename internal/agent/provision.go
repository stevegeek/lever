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

// The baselines a fresh home gets. claude.json has no projects key
// (/workspace is written in at every start), and settings.json has no hooks
// and sets skipDangerousModePermissionPrompt, where Claude Code keeps the
// bypass-permissions acceptance: read from 2.1.322 (spike S4); 2.1.354's
// string table still holds the key, not yet tested in a running container.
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
)

// maxHomeFileBytes caps every read of a file in the agent-writable home. A
// file over it is set aside like one that does not parse.
const maxHomeFileBytes = 8 << 20

// Managed-block markers in ~/.claude/CLAUDE.md.
const (
	leverManagedBegin = "<!-- BEGIN LEVER MANAGED -->"
	leverManagedEnd   = "<!-- END LEVER MANAGED -->"
)

// ProvisionConfig drives ProvisionClaude.
type ProvisionConfig struct {
	Home, Workspace, Instructions, ClaudeVersion string
	// Log reports a file set aside. nil discards it.
	Log func(format string, args ...any)
}

// ProvisionClaude writes Claude Code's first-run state into the home, at
// every start. Everything is merged into what is there.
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
	return nil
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
// ("2.1.354 (Claude Code)"), or "" when it does not read as one.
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
// and skipDangerousModePermissionPrompt always true. JSON that is not one
// object is errNotObject.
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
	return encodeObject(m)
}

// mergeInstructions returns ~/.claude/CLAUDE.md: the instructions as
// "# Agent Instructions" in Lever's managed block, followed by what the
// agent wrote outside any managed block. Old Lever blocks are stripped
// first; a begin marker with no end aborts that strip and keeps the text, so
// nothing the agent wrote is lost. "" means the file should not exist.
func mergeInstructions(existing, instructions string) string {
	rest := existing
	for range 16 {
		next, ok := stripManagedBlock(rest, leverManagedBegin, leverManagedEnd)
		if !ok {
			break
		}
		rest = next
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

// stripManagedBlock removes the first block from begin to end. ok is false
// when there is no begin marker, or no end after it.
func stripManagedBlock(content, begin, end string) (string, bool) {
	start := strings.Index(content, begin)
	if start < 0 {
		return content, false
	}
	from := start + len(begin)
	i := strings.Index(content[from:], end)
	if i < 0 {
		return content, false
	}
	return content[:start] + content[from+i+len(end):], true
}
