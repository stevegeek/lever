package broker

// The words, limits and member checks of the page's room routes
// (operator_rooms.go, pagerooms.go, roomspage.go).

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/termsafe"
)

const (
	// maxRoomsOnPage and maxPageMembers are 3.9's caps: 64 page rooms beside
	// the 64 configured ones, 64 members a room.
	maxRoomsOnPage = 64
	maxPageMembers = 64
	// maxSharedPageMembers and maxSharedPageAgents bound the shape of a
	// room made on the page with other instances, at the make and at every
	// member change: 8 instances (this one included) of 8 agents each, so
	// a whole-room post names at most 56 addressees, under
	// msgstore.MaxParties.
	maxSharedPageMembers = 8
	maxSharedPageAgents  = 8
	// maxInstanceName bounds an instance's name in the instances answer.
	maxInstanceName = 64
)

// reservedRoomNames is config.ReservedRoomNames: the page's routes
// /lever/api/rooms/candidates and /lever/api/rooms/instances must never
// read as a room.
var reservedRoomNames = []string{"candidates", "instances"}

// pageNameRE is config's room name rule (nameRE).
var pageNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// The refusals of the room routes, in ReasonHeader and the body's
// "reason". The page shows each as one word.
const (
	ReasonRoomNotAllowed     = "not-allowed"         // 403: the login is not an operator
	ReasonRoomNoRoom         = "no-room"             // 404: no such page room (a room of two answers the same)
	ReasonRoomConfig         = "config-room"         // 409: the room is set in lever.yaml
	ReasonRoomBadName        = "bad-name"            // 400: the name does not match the room name rule, or is reserved
	ReasonRoomNameTaken      = "name-taken"          // 409: a configured or page room has the name
	ReasonRoomNotOffered     = "not-offered"         // 409: the other instance offers no agent of that name
	ReasonRoomUnchecked      = "unchecked"           // 409: the other instance has not said which agents it offers
	ReasonRoomBadMember      = "bad-member"          // 400: no such agent or login, or one that may not be in a room
	ReasonRoomContactBarred  = "contact-not-allowed" // 403: a contact that remote.room_contacts does not list
	ReasonRoomAlreadyMember  = "already-member"      // 409
	ReasonRoomNotMember      = "not-member"          // 409
	ReasonRoomTooMany        = "too-many-rooms"      // 409: 64 page rooms
	ReasonRoomTooManyMembers = "too-many-members"    // 409: 64 members
	ReasonRoomRate           = "rate"                // 429: 60 changes an hour for the login
	ReasonRoomConfirm        = "confirm"             // 409: a contact gains reach; the note names who gains what
	ReasonRoomUnavailable    = "unavailable"         // 503: chat is off, or the write failed; nothing changed
)

func roomRefusal(status int, word, note string) *refusal {
	return &refusal{status: status, word: word, note: note}
}

var refusedNoRoomOnPage = roomRefusal(http.StatusNotFound, ReasonRoomNoRoom, "no such room")

func memberRefusal(p rooms.Party, word string) *refusal {
	if word == ReasonRoomContactBarred {
		return roomRefusal(http.StatusForbidden, word, "this contact is not on remote.room_contacts: the instance does not let it into rooms")
	}
	return roomRefusal(http.StatusBadRequest, ReasonRoomBadMember, "no such member, or it may not be in a room: "+boundedLogin(p.String()))
}

// checkInstanceAgents refuses an agent list a room made on the page may
// not hold for one other instance: more than maxSharedPageAgents, a name
// that is not an agent name, or one twice.
func checkInstanceAgents(agents []string) *refusal {
	if len(agents) > maxSharedPageAgents {
		return roomRefusal(http.StatusConflict, ReasonRoomTooManyMembers, fmt.Sprintf("a room with other instances names at most %d agents of one instance", maxSharedPageAgents))
	}
	seen := map[string]bool{}
	for _, a := range agents {
		if !ids.ValidSlug(a) || seen[a] {
			return roomRefusal(http.StatusBadRequest, ReasonRoomBadMember, "not an agent name, or one named twice: "+boundedLogin(a))
		}
		seen[a] = true
	}
	return nil
}

// safeInstanceName is an instance's own name as a page may show it: no
// control, format or invisible character, at most maxInstanceName runes.
func safeInstanceName(s string) string {
	s = strings.TrimSpace(termsafe.Sanitize(s))
	if r := []rune(s); len(r) > maxInstanceName {
		s = string(r[:maxInstanceName])
	}
	return s
}

// normFingerprint is a fingerprint as 32 lower-case hex digits, without
// the spaces identity.Fingerprint groups it by; "" for anything else.
func normFingerprint(s string) string {
	s = strings.ToLower(strings.ReplaceAll(s, " ", ""))
	if len(s) != 32 || strings.Trim(s, "0123456789abcdef") != "" {
		return ""
	}
	return s
}
