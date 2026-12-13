package config

import (
	"fmt"
	"slices"

	"gopkg.in/yaml.v3"
)

// Room is one `rooms:` entry: a configured room. Agents that share a room
// may message each other; nothing else adds a member. Members are the
// manager or config workers, by the names allowed_users[].agents accepts.
// Spawned agents join through their template's rooms. People are never
// members: a person's rooms come from allowed_users.
//
// Members is a list of strings so a remote member can later be a new
// spelling in it.
type Room struct {
	Name    string   `yaml:"name"`
	Members []string `yaml:"members"`
}

// ReservedRoomName is no room's name or id: the page's route
// /lever/api/rooms/candidates must never read as a room. Page rooms
// (stage 4 package 14) refuse it too.
const ReservedRoomName = "candidates"

// MaxRooms bounds rooms:, and MaxRoomMembers one room's members: every
// message check may walk them.
const (
	MaxRooms       = 64
	MaxRoomMembers = 64
)

// validateRooms checks rooms: and the templates' rooms against it. It runs
// after validateTemplates, so template names and max_instances are sound.
func (a *App) validateRooms() error {
	if len(a.Rooms) > MaxRooms {
		return fmt.Errorf("config: rooms lists %d rooms; at most %d", len(a.Rooms), MaxRooms)
	}
	declared := map[string]bool{}
	for _, r := range a.Rooms {
		if !nameRE.MatchString(r.Name) {
			return fmt.Errorf("config: rooms: name %q must match %s", r.Name, nameRE)
		}
		if r.Name == ReservedRoomName {
			return fmt.Errorf("config: rooms: name %q is reserved (the page's room candidates route); choose another", r.Name)
		}
		if declared[r.Name] {
			return fmt.Errorf("config: rooms: room %q is declared twice", r.Name)
		}
		declared[r.Name] = true
		if len(r.Members) > MaxRoomMembers {
			return fmt.Errorf("config: rooms: room %q lists %d members; at most %d", r.Name, len(r.Members), MaxRoomMembers)
		}
		for i, m := range r.Members {
			if !a.knownAgent(m) {
				return fmt.Errorf("config: rooms: room %q lists member %q, which is not a declared worker or the manager (%s)", r.Name, m, a.Name)
			}
			if slices.Contains(r.Members[:i], m) {
				return fmt.Errorf("config: rooms: room %q lists member %q twice", r.Name, m)
			}
		}
	}
	// parties counts who could be in each room: its listed members, and up
	// to max_instances agents of each template that names it.
	parties := map[string]int{}
	for _, r := range a.Rooms {
		parties[r.Name] = len(r.Members)
	}
	for _, t := range a.Templates {
		for i, name := range t.Rooms {
			if !declared[name] {
				return fmt.Errorf("config: template %q rooms names %q, which is not declared in rooms", t.Name, name)
			}
			if slices.Contains(t.Rooms[:i], name) {
				return fmt.Errorf("config: template %q rooms names %q twice", t.Name, name)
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
