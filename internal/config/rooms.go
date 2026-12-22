package config

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Room is one `rooms:` entry: a configured room. Parties that share a room
// may message each other; nothing else adds a member. Members are the
// manager or config workers, by the names allowed_users[].agents accepts.
// Spawned agents join through their template's rooms. People are logins of
// remote.allowed_users: a person is in a configured room only if its people
// lists the login (being an operator puts nobody in one), and a contact
// only if remote.room_contacts also lists it.
//
// Members is a list of strings so a remote member can later be a new
// spelling in it.
type Room struct {
	Name    string   `yaml:"name"`
	Members []string `yaml:"members"`
	People  []string `yaml:"people"`
}

// PinFingerprint is fp as 32 lower-case hex digits, "" when it is not a
// fingerprint (eight groups of four, spaces and case free).
func PinFingerprint(fp string) string {
	var b strings.Builder
	for _, r := range fp {
		switch {
		case r == ' ':
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f':
			b.WriteRune(r)
		case r >= 'A' && r <= 'F':
			b.WriteRune(r + 'a' - 'A')
		default:
			return ""
		}
	}
	if b.Len() != 32 {
		return ""
	}
	return b.String()
}

// ReservedRoomNames are no room's name or id: the page's routes
// /lever/api/rooms/candidates and /lever/api/rooms/instances must never
// read as a room. Page rooms (stage 4 package 14) refuse them too.
var ReservedRoomNames = []string{"candidates", "instances"}

// IsReservedRoomName reports whether name is one of ReservedRoomNames.
func IsReservedRoomName(name string) bool { return slices.Contains(ReservedRoomNames, name) }

// MaxRooms bounds rooms:, and MaxRoomMembers one room's members and people
// together: every message check may walk them.
const (
	MaxRooms       = 64
	MaxRoomMembers = 64
)

// validateRooms checks rooms:, remote.room_contacts and the templates'
// rooms against them. It runs after
// validateTemplates, so template names and max_instances are sound. People
// and room contacts are checked whether or not remote access is on: they
// name logins of allowed_users either way.
func (a *App) validateRooms() error {
	if len(a.Rooms) > MaxRooms {
		return fmt.Errorf("config: rooms lists %d rooms; at most %d", len(a.Rooms), MaxRooms)
	}
	users := map[string]RemoteUser{} // lowercased login -> entry
	for _, u := range a.Remote.AllowedUsers {
		users[strings.ToLower(u.Login)] = u
	}
	roomContacts := map[string]bool{}
	for _, l := range a.Remote.RoomContacts {
		k := strings.ToLower(l)
		u, ok := users[k]
		switch {
		case !ok:
			return fmt.Errorf("config: remote: room_contacts lists %q, which is not in allowed_users", l)
		case u.EffectiveTier() != TierContact:
			return fmt.Errorf("config: remote: room_contacts lists %q, which is not a tier: contact login; operators need no allow list", l)
		case roomContacts[k]:
			return fmt.Errorf("config: remote: room_contacts lists %q twice (logins are compared without case)", l)
		}
		roomContacts[k] = true
	}
	holdsContact := map[string]bool{}
	declared := map[string]bool{}
	for _, r := range a.Rooms {
		if !nameRE.MatchString(r.Name) {
			return fmt.Errorf("config: rooms: name %q must match %s", r.Name, nameRE)
		}
		if IsReservedRoomName(r.Name) {
			return fmt.Errorf("config: rooms: name %q is reserved (a route of the page's rooms); choose another", r.Name)
		}
		if declared[r.Name] {
			return fmt.Errorf("config: rooms: room %q is declared twice", r.Name)
		}
		declared[r.Name] = true
		if n := len(r.Members) + len(r.People); n > MaxRoomMembers {
			return fmt.Errorf("config: rooms: room %q lists %d members and people; at most %d", r.Name, n, MaxRoomMembers)
		}
		for i, m := range r.Members {
			if !a.knownAgent(m) {
				return fmt.Errorf("config: rooms: room %q lists member %q, which is not a declared worker or the manager (%s)", r.Name, m, a.Name)
			}
			if slices.Contains(r.Members[:i], m) {
				return fmt.Errorf("config: rooms: room %q lists member %q twice", r.Name, m)
			}
		}
		seen := map[string]bool{}
		for _, p := range r.People {
			k := strings.ToLower(p)
			u, ok := users[k]
			switch {
			case !ok:
				return fmt.Errorf("config: rooms: room %q lists person %q, which is not in remote.allowed_users", r.Name, p)
			case seen[k]:
				return fmt.Errorf("config: rooms: room %q lists person %q twice (logins are compared without case)", r.Name, p)
			case u.EffectiveTier() == TierContact && !roomContacts[k]:
				return fmt.Errorf("config: rooms: room %q lists contact %q, which remote.room_contacts does not list; "+
					"add it there to let this contact into rooms (it will then reach every agent in the room)", r.Name, p)
			}
			seen[k] = true
			if u.EffectiveTier() == TierContact {
				holdsContact[r.Name] = true
			}
		}
	}
	// parties counts who could be in each room: its listed members, and up
	// to max_instances agents of each template that names it.
	parties := map[string]int{}
	for _, r := range a.Rooms {
		// People count only while remote access is on: with it off nobody
		// signs in, and the broker leaves them out of the room.
		parties[r.Name] = len(r.Members)
		if a.RemoteEnabled() {
			parties[r.Name] += len(r.People)
		}
	}
	for _, t := range a.Templates {
		for i, name := range t.Rooms {
			if !declared[name] {
				return fmt.Errorf("config: template %q rooms names %q, which is not declared in rooms", t.Name, name)
			}
			if slices.Contains(t.Rooms[:i], name) {
				return fmt.Errorf("config: template %q rooms names %q twice", t.Name, name)
			}
			// A contact's reach is always a list of agents somebody wrote
			// down; a spawned agent never widens it.
			if holdsContact[name] {
				return fmt.Errorf("config: template %q rooms names %q, which lists a contact; a template may not name a room with a contact in it", t.Name, name)
			}
			// validateTemplate refuses this first; repeated so this
			// function alone never lets a sealed template into a room.
			if t.Messaging == MessagingNone {
				return fmt.Errorf("config: template %q sets messaging: none and names room %q; a sealed agent is in no room", t.Name, name)
			}
			parties[name] += t.MaxInstances
		}
	}
	for _, r := range a.Rooms {
		if parties[r.Name] < 2 {
			return fmt.Errorf("config: rooms: room %q has fewer than two parties; list two members, or name it in a template's rooms (with another member, or max_instances of 2 or more)", r.Name)
		}
	}
	return nil
}

// UnmarshalYAML refuses any key but queue. broker.messaging.worker_to_worker
// was replaced by rooms, not mapped: a config that still sets it must fail
// the load, or it would load and quietly deny what it used to allow (or
// allow what an operator meant to deny).
func (m *Messaging) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("config: broker.messaging must be a map (line %d)", n.Line)
	}
	for i := 0; i < len(n.Content); i += 2 {
		switch k := n.Content[i].Value; k {
		case "queue":
		case "worker_to_worker":
			return fmt.Errorf("config: broker.messaging.worker_to_worker was removed (line %d); agents message each other only when they share a room: list them in rooms: (a spawned agent joins through its template's rooms:)", n.Content[i].Line)
		default:
			return fmt.Errorf("config: broker.messaging has unknown key %q (line %d); the only key is queue", k, n.Content[i].Line)
		}
	}
	type plain Messaging
	return n.Decode((*plain)(m))
}
