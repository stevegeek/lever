package config

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Remote user tiers: what a web chat post from the login counts as (the
// broker records the tier with the post), and which hub role and proxy fence
// apply.
const (
	// TierOperator is the operator's own login: every agent, the full
	// lever-remote web role, and verified chat that is operator steering.
	TierOperator = "operator"
	// TierContact is an external contact: chat only (no terminal, no
	// start/stop), only with the agents it lists, and verified chat that is
	// the contact's answer for the task, never operator steering.
	TierContact = "contact"
)

// RemoteUser is one allowed_users entry: a plain login (tier operator) or a
// map naming the tier and, for a contact, the agents it may reach.
type RemoteUser struct {
	Login string `yaml:"login"`
	// Tier is TierOperator or TierContact; "" means TierOperator.
	Tier string `yaml:"tier"`
	// Agents is required for a contact and refused for an operator: a
	// contact's reach is always explicit, so a new worker never widens it by
	// accident.
	Agents []string `yaml:"agents"`
	// See is the agents a contact may see on the chat page (name, label,
	// state) but not message: no history, no input, no id. Contact only;
	// disjoint from Agents.
	See []string `yaml:"see"`
	// Handle is how the person is named in rooms and mentioned. Optional:
	// without it the handle is derived from the login (Handles).
	Handle string `yaml:"handle"`
	// Files and Voice false turn that feature off for this login.
	Files *bool `yaml:"files"`
	Voice *bool `yaml:"voice"`
}

// FilesAllowed is Files with nil read as true.
func (u RemoteUser) FilesAllowed() bool { return u.Files == nil || *u.Files }

// VoiceAllowed is Voice with nil read as true.
func (u RemoteUser) VoiceAllowed() bool { return u.Voice == nil || *u.Voice }

// UnmarshalYAML refuses unknown keys in the map form.
func (u *RemoteUser) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		return n.Decode(&u.Login)
	}
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("config: remote: allowed_users entries are a login or a {login, tier, handle, agents, see, files, voice} map (line %d)", n.Line)
	}
	for i := 0; i < len(n.Content); i += 2 {
		if k := n.Content[i].Value; !slices.Contains([]string{"login", "tier", "handle", "agents", "see", "files", "voice"}, k) {
			return fmt.Errorf("config: remote: allowed_users entry has unknown key %q (line %d); keys are login, tier, handle, agents, see, files, voice", k, n.Content[i].Line)
		}
	}
	type plain RemoteUser
	return n.Decode((*plain)(u))
}

// remoteKeys is every key of the remote block, from Remote's yaml tags.
var remoteKeys = func() []string {
	t := reflect.TypeFor[Remote]()
	out := make([]string, 0, t.NumField())
	for i := range t.NumField() {
		if k, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ","); k != "" && k != "-" {
			out = append(out, k)
		}
	}
	return out
}()

// UnmarshalYAML refuses any key Remote does not have. remote.landing was
// removed, not mapped: the chat page is always on, so a config that still
// sets it must fail the load rather than quietly mean something else.
func (r *Remote) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("config: remote must be a map (line %d)", n.Line)
	}
	for i := 0; i < len(n.Content); i += 2 {
		switch k := n.Content[i].Value; {
		case k == "landing":
			return fmt.Errorf("config: remote.landing was removed (line %d); the chat page is always on: delete the key", n.Content[i].Line)
		case !slices.Contains(remoteKeys, k):
			return fmt.Errorf("config: remote has unknown key %q (line %d); keys are %s", k, n.Content[i].Line, strings.Join(remoteKeys, ", "))
		}
	}
	type plain Remote
	return n.Decode((*plain)(r))
}

// EffectiveTier is Tier with "" read as TierOperator.
func (u RemoteUser) EffectiveTier() string {
	if u.Tier == "" {
		return TierOperator
	}
	return u.Tier
}

// Logins is every allowed login, in config order.
func (r Remote) Logins() []string {
	out := make([]string, len(r.AllowedUsers))
	for i, u := range r.AllowedUsers {
		out[i] = u.Login
	}
	return out
}

// LoginsWithTier is the allowed logins of one tier, in config order.
func (r Remote) LoginsWithTier(tier string) []string {
	var out []string
	for _, u := range r.AllowedUsers {
		if u.EffectiveTier() == tier {
			out = append(out, u.Login)
		}
	}
	return out
}

// ScionDevUserID is scion's fixed ID for its dev-auth user (scion
// pkg/hub/devauth.go). On a hub that once ran with dev auth it owns the
// project and every agent, so it stays lever's controller; any agent can
// rename it through scion's workstation identity route, so no remote login may
// ever resolve to it.
const ScionDevUserID = "be67fbc9-c869-5d43-b15d-c28ca3e8d355"

// HubEmailFor is the hub user email a remote sign-in as login becomes; it
// must agree with remoteproxy's identityFor.
func HubEmailFor(login string) string {
	switch {
	case login == "":
		return remoteUnnamedOperatorKey
	case strings.Contains(login, "@"):
		return login
	}
	return login + "@" + remoteIDEmailDomain
}

// HubUserEmails is the set of hub user emails the proxy's sign-ins can
// create.
func (r Remote) HubUserEmails() []string {
	if len(r.AllowedUsers) == 0 {
		return []string{HubEmailFor("")}
	}
	out := make([]string, 0, len(r.AllowedUsers))
	for _, u := range r.AllowedUsers {
		out = append(out, HubEmailFor(u.Login))
	}
	return out
}

// validateHandles refuses an explicit handle that is malformed, an agent's
// name, another person's handle, or the handle another login (one with no
// handle:) would derive, or a reserved handle (reservedHandles). Only an
// explicit handle fails the load: a derived one that collides or is
// reserved is dropped with a warning (Handles), so an upgrade never fails
// on a derived handle.
func (a *App) validateHandles() error {
	derivedFrom := map[string]string{} // derived handle -> the first login
	for _, u := range a.Remote.AllowedUsers {
		if h := derivedHandle(u.Login); u.Handle == "" && h != "" && derivedFrom[h] == "" {
			derivedFrom[h] = u.Login
		}
	}
	owner := map[string]string{}
	for _, u := range a.Remote.AllowedUsers {
		h := u.Handle
		switch {
		case h == "":
			continue
		case !nameRE.MatchString(h):
			return fmt.Errorf("config: remote: allowed_users %q has handle %q, which must match %s", u.Login, h, nameRE)
		case a.knownAgent(h):
			return fmt.Errorf("config: remote: allowed_users %q has handle %q, which is an agent's name", u.Login, h)
		case reservedHandles[h]:
			return fmt.Errorf("config: remote: allowed_users %q has handle %q, which is reserved (the handles you, operator, contact and lever are); choose another", u.Login, h)
		case owner[h] != "":
			return fmt.Errorf("config: remote: allowed_users %q and %q both have handle %q", owner[h], u.Login, h)
		case derivedFrom[h] != "":
			return fmt.Errorf("config: remote: allowed_users %q has handle %q, which is the handle derived from %q; "+
				"choose another, or give %q a handle: of its own", u.Login, h, derivedFrom[h], derivedFrom[h])
		}
		owner[h] = u.Login
	}
	return nil
}

// HandleWarnings are Handles' warnings while remote access is on: one
// sentence for each person whose derived handle was dropped.
func (a *App) HandleWarnings() []string {
	if !a.RemoteEnabled() {
		return nil
	}
	_, w := a.Handles()
	return w
}

// Handles is each person's handle, by login as allowed_users writes it,
// and one warning for each derived handle that was dropped. A person's
// handle is its handle:, or else the part of the login before "@" (all of
// it with no "@"), lower case, if that matches the name rule, is not
// reserved, and equals no agent's name, no handle: and no other person's
// derived handle. A person
// with no handle cannot be mentioned. It assumes a validated config.
func (a *App) Handles() (handles map[string]string, warnings []string) {
	handles = map[string]string{}
	explicit := map[string]bool{}
	for _, u := range a.Remote.AllowedUsers {
		if u.Handle != "" {
			handles[u.Login] = u.Handle
			explicit[u.Handle] = true
		}
	}
	derived := map[string][]string{} // handle -> logins, in config order
	var order []string
	for _, u := range a.Remote.AllowedUsers {
		if u.Handle != "" {
			continue
		}
		local := derivedHandle(u.Login)
		if local == "" {
			continue
		}
		if derived[local] == nil {
			order = append(order, local)
		}
		derived[local] = append(derived[local], u.Login)
	}
	for _, h := range order {
		logins := derived[h]
		var why string
		switch {
		case a.knownAgent(h):
			why = "an agent's name"
		case reservedHandles[h]:
			why = "reserved"
		case explicit[h]: // validateHandles refuses this; kept so no handle is given twice
			why = "another person's handle"
		case len(logins) > 1:
			why = "also derived from " + strings.Join(logins, ", ")
		default:
			handles[logins[0]] = h
			continue
		}
		for _, l := range logins {
			warnings = append(warnings, fmt.Sprintf("remote: allowed_users %q gets no handle: %q is %s; set handle: to let rooms mention this person", l, h, why))
		}
	}
	return handles, warnings
}

// reservedHandles are words the page and the system lines use for someone
// other than a person: "you" (the reader), "operator" and "contact" (a
// person without a handle is named by its tier), and "lever" (a system
// line). A person with one of them as a handle would read as that.
var reservedHandles = map[string]bool{"you": true, "operator": true, "contact": true, "lever": true}

// derivedHandle is the handle a login derives: the part before "@" (all of
// it with no "@"), lower case, if it matches the name rule; "" otherwise.
func derivedHandle(login string) string {
	local, _, _ := strings.Cut(strings.ToLower(login), "@")
	if !nameRE.MatchString(local) {
		return ""
	}
	return local
}
