// Package skills holds the framework-authored SKILL.md files scaffolded into
// instance trees by `lever init`. The only templating is the
// {{LEVER_VERSION}} frontmatter stamp, {{VERIFIED_CHAT}} and the on/off
// blocks. The version is passed in: this package must not import
// internal/cli.
package skills

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"regexp"
	"strings"
)

//go:embed lever-operator/SKILL.md
var operatorSrc string

//go:embed lever-agent/SKILL.md
var agentSrc string

// Operator returns the rendered manager skill (lever-operator).
// verifiedChat fills {{VERIFIED_CHAT}}, so an agent image with no verify tool
// reads every user: message as data only where verified chat (and so a
// contact) can exist. agentMessages (remote.agent_messages) and files
// (remote.files) keep their "on" or "off" blocks; with all off the render
// carries no trace of those blocks, so no skill changes for an instance that
// does not use them.
func Operator(version string, verifiedChat, agentMessages, files bool) []byte {
	return OperatorWith(version, verifiedChat, agentMessages, Files{On: files}, false, false)
}

// Agent returns the rendered worker skill (lever-agent), with
// {{VERIFIED_CHAT}} and the blocks as in Operator.
func Agent(version string, verifiedChat, agentMessages, files bool) []byte {
	return AgentWith(version, verifiedChat, agentMessages, Files{On: files})
}

// Files is remote.files as the skills render it. NoUploads and NoShares
// keep the "uploads off" and "shares off" blocks inside the files block;
// with both false the render is exactly Operator's or Agent's with files.
type Files struct {
	On, NoUploads, NoShares bool
}

// OperatorWith is Operator with the file directions. recycle (some worker
// has workers[].recyclable) keeps the "recycle on" blocks, and serviceHosts
// (some tool runs on a service host) the "service-hosts on" blocks; off
// renders no trace of them.
func OperatorWith(version string, verifiedChat, agentMessages bool, f Files, recycle, serviceHosts bool) []byte {
	return OperatorFor(version, verifiedChat, agentMessages, f, recycle, serviceHosts, false)
}

// OperatorFor is OperatorWith that also keeps the "spawn on" block when
// spawn (some template lists the manager in spawners).
func OperatorFor(version string, verifiedChat, agentMessages bool, f Files, recycle, serviceHosts, spawn bool) []byte {
	src := pickBlocks(pickFiles(pick(operatorSrc, agentMessages), f), recycle, recycleOn, recycleOff)
	src = pickBlocks(src, serviceHosts, serviceHostsOn, serviceHostsOff)
	src = pickBlocks(src, spawn, spawnOn, spawnOff)
	return renderChat(src, version, verifiedChat)
}

// AgentWith is Agent with the file directions.
func AgentWith(version string, verifiedChat, agentMessages bool, f Files) []byte {
	return AgentFor(version, verifiedChat, agentMessages, f, false)
}

// AgentFor is AgentWith that keeps the "sealed on" block when sealed (the
// agent's template sets messaging: none); off renders no trace of it.
func AgentFor(version string, verifiedChat, agentMessages bool, f Files, sealed bool) []byte {
	src := pickBlocks(pickFiles(pick(agentSrc, agentMessages), f), sealed, sealedOn, sealedOff)
	return renderChat(src, version, verifiedChat)
}

// pickFiles keeps the files variant, then, inside it, the "uploads off"
// and "shares off" blocks only for a direction that is off.
func pickFiles(src string, f Files) string {
	src = pickBlocks(src, f.On, filesOn, filesOff)
	src = pickBlocks(src, !f.NoUploads, uploadsOn, uploadsOff)
	return pickBlocks(src, !f.NoShares, sharesOn, sharesOff)
}

var (
	amOn     = block("agent-messages", "on")
	amOff    = block("agent-messages", "off")
	filesOn  = block("files", "on")
	filesOff = block("files", "off")
	// One variant each: the "on" blocks do not exist, so on drops the "off"
	// ones and leaves the rest unchanged.
	uploadsOn  = block("uploads", "on")
	uploadsOff = block("uploads", "off")
	sharesOn   = block("shares", "on")
	sharesOff  = block("shares", "off")
	recycleOn  = block("recycle", "on")
	recycleOff = block("recycle", "off")
	// One variant: the "off" blocks do not exist.
	serviceHostsOn  = block("service-hosts", "on")
	serviceHostsOff = block("service-hosts", "off")
	// One variant: the "off" blocks do not exist.
	spawnOn  = block("spawn", "on")
	spawnOff = block("spawn", "off")
	// One variant: the "off" blocks do not exist.
	sealedOn  = block("sealed", "on")
	sealedOff = block("sealed", "off")
)

// block matches one marked block of a skill, markers included.
func block(name, state string) *regexp.Regexp {
	return regexp.MustCompile(`(?ms)^<!-- lever:` + name + ` ` + state + ` -->\n(.*?)^<!-- /lever:` + name + ` ` + state + ` -->\n`)
}

func pick(src string, on bool) string { return pickBlocks(src, on, amOn, amOff) }

// pickBlocks keeps one variant of each block pair and drops the other
// variant and every marker line.
func pickBlocks(src string, on bool, onRE, offRE *regexp.Regexp) string {
	keep, drop := onRE, offRE
	if !on {
		keep, drop = offRE, onRE
	}
	return keep.ReplaceAllString(drop.ReplaceAllString(src, ""), "$1")
}

func renderChat(src, version string, verifiedChat bool) []byte {
	state := "off"
	if verifiedChat {
		state = "on"
	}
	return []byte(strings.ReplaceAll(string(render(src, version)), "{{VERIFIED_CHAT}}", state))
}

func render(src, version string) []byte {
	return []byte(strings.ReplaceAll(src, "{{LEVER_VERSION}}", version))
}

// Hash is the digest used for scaffold hash-guarding (recorded in
// .lever-state/skills.json and compared by init/doctor).
func Hash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// stampLine is the exact form lever writes the release stamp in: column 0,
// one non-space value. ContentHash drops only that form, so an agent cannot
// hide other text on the dropped line.
var stampLine = regexp.MustCompile(`^lever-version: [^\s]+\n?$`)

// ContentHash is Hash of b without the `lever-version:` frontmatter line, so
// two releases that render the same skill text agree. Contact freshness
// compares it: a session that loaded a skill whose only change since is the
// release stamp has loaded the same instructions. Only the first stamp line
// inside the frontmatter is dropped, as LeverVersion reads it.
func ContentHash(b []byte) string {
	lines := strings.SplitAfter(string(b), "\n")
	inFrontmatter := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "---" {
			if inFrontmatter {
				break
			}
			inFrontmatter = true
			continue
		}
		if inFrontmatter && stampLine.MatchString(line) {
			return Hash([]byte(strings.Join(lines[:i], "") + strings.Join(lines[i+1:], "")))
		}
	}
	return Hash(b)
}

// LeverVersion extracts the `lever-version:` frontmatter stamp from a
// SKILL.md. Empty when absent (a hand-built file), which callers treat as a
// stale baseline. Only the frontmatter block is scanned, so body text
// mentioning the key cannot spoof it.
func LeverVersion(b []byte) string {
	inFrontmatter := false
	for _, line := range strings.Split(string(b), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "---" {
			if inFrontmatter {
				return "" // frontmatter closed without the stamp
			}
			inFrontmatter = true
			continue
		}
		if !inFrontmatter {
			continue
		}
		if v, ok := strings.CutPrefix(trimmed, "lever-version:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
