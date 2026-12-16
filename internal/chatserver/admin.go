package chatserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"time"

	"github.com/stevegeek/lever/internal/termsafe"
)

// The admin interface of a central server: a Unix socket in the server's
// state directory (0600 in a 0700 directory, the same peer-user check as the
// local transport), over which its operator lists the requests and the
// instances and approves, refuses, revokes or forgets one. Nothing on the
// network reaches it. `lever chat admin` is its client; a page for it comes
// on top of the same routes.

// adminInstance names the one caller the admin transport proves: the
// server's own user.
const adminInstance = "00000000-0000-4000-8000-000000000a01"

// adminDirName is the private directory (0700) of the admin socket in the
// state directory, which itself need only be one no one else can write.
const adminDirName = "admin"

// AdminSocket is where a central server with state directory stateDir serves
// its admin interface.
func AdminSocket(stateDir string) string { return filepath.Join(stateDir, adminDirName, "admin.sock") }

// Paths of the admin interface.
const (
	AdminPathState   = "/admin/v1/state"
	AdminPathApprove = "/admin/v1/approve"
	AdminPathRefuse  = "/admin/v1/refuse"
	AdminPathRevoke  = "/admin/v1/revoke"
	AdminPathForget  = "/admin/v1/forget"

	AdminPathRoomCreate = "/admin/v1/rooms/create"
	AdminPathRoomDelete = "/admin/v1/rooms/delete"
	AdminPathRoomMember = "/admin/v1/rooms/member"
	AdminPathRoomLeave  = "/admin/v1/rooms/leave"
)

// AdminState is the answer to AdminPathState.
type AdminState struct {
	Pending []AdminPending `json:"pending"`
	Members []AdminMember  `json:"members"`
	Rooms   []SharedRoom   `json:"rooms"`
	// Refused is the keys refused or revoked, which do not queue again
	// until forgotten.
	Refused  []AdminRefused  `json:"refused"`
	Activity []AdminActivity `json:"activity"`
}

// AdminRefused is one refused or revoked instance.
type AdminRefused struct {
	ID    string    `json:"id"`
	State string    `json:"state"`
	At    time.Time `json:"at"`
}

// AdminActivity is what one served instance used in the last hour (posts and
// bytes written) and the size of its store (rooms and bytes on disk).
type AdminActivity struct {
	Instance string `json:"instance"`
	Posts    int    `json:"posts"`
	Bytes    int64  `json:"bytes"`
	Rooms    int    `json:"rooms"`
	Store    int64  `json:"store"`
}

// AdminRoomAction is the body of the shared-room routes: Name (create), Room
// (all others), Instance and Agents (member, leave).
type AdminRoomAction struct {
	Name     string   `json:"name,omitempty"`
	Room     string   `json:"room,omitempty"`
	Instance string   `json:"instance,omitempty"`
	Agents   []string `json:"agents,omitempty"`
}

// AdminRoomCreated is the answer to creating a shared room.
type AdminRoomCreated struct {
	Room SharedRoom `json:"room"`
}

// AdminPending is one request, with the text the instance wrote about itself
// (shown as text, never trusted).
type AdminPending struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Fingerprint string    `json:"fingerprint"`
	First       time.Time `json:"first"`
	Last        time.Time `json:"last"`
	Addr        string    `json:"addr"`
}

// AdminMember is one instance served.
type AdminMember struct {
	ID          string    `json:"id"`
	Name        string    `json:"name,omitempty"`
	Description string    `json:"description,omitempty"`
	Fingerprint string    `json:"fingerprint"`
	Pinned      bool      `json:"pinned"`
	Since       time.Time `json:"since,omitzero"`
}

// AdminAction is the body of approve, refuse, revoke and forget.
type AdminAction struct {
	ID string `json:"id"`
	// Fingerprint is what the operator compared (approve only).
	Fingerprint string `json:"fingerprint,omitempty"`
}

// adminHandler is the admin routes. The socket's peer check is the
// authentication; every route takes strict JSON.
func (s *Server) adminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+AdminPathState, func(w http.ResponseWriter, r *http.Request) {
		if !noBody(w, r) {
			return
		}
		out := AdminState{Pending: []AdminPending{}, Members: []AdminMember{}, Rooms: s.SharedRooms()}
		if out.Rooms == nil {
			out.Rooms = []SharedRoom{}
		}
		out.Refused, out.Activity = s.refusedList(), s.activity()
		for _, p := range s.Pending() {
			out.Pending = append(out.Pending, AdminPending{ID: p.ID, Name: p.Name, Description: p.Description,
				Fingerprint: p.Fingerprint, First: p.First, Last: p.Last, Addr: p.Addr})
		}
		for _, m := range s.Members() {
			out.Members = append(out.Members, AdminMember{ID: m.ID, Name: m.Name, Description: m.Description,
				Fingerprint: m.Fingerprint, Pinned: m.Pinned, Since: m.At})
		}
		writeJSON(w, out)
	})
	act := func(path string, do func(AdminAction) error) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			var a AdminAction
			if !decode(w, r, &a) {
				return
			}
			err := do(a)
			switch {
			case err == nil:
				writeJSON(w, map[string]bool{"ok": true})
			case errors.Is(err, ErrNoRequest), errors.Is(err, ErrNoInstance):
				refuse(w, http.StatusNotFound, WordNotFound, err.Error())
			case errors.Is(err, ErrFingerprint), errors.Is(err, ErrPinned), errors.Is(err, ErrCardClaim):
				refuse(w, http.StatusConflict, WordConflict, err.Error())
			default:
				refuse(w, http.StatusInternalServerError, WordStore, "")
			}
		})
	}
	act(AdminPathApprove, func(a AdminAction) error { return s.Approve(a.ID, a.Fingerprint) })
	act(AdminPathRefuse, func(a AdminAction) error { return s.Refuse(a.ID) })
	act(AdminPathRevoke, func(a AdminAction) error { return s.Revoke(a.ID) })
	act(AdminPathForget, func(a AdminAction) error { return s.Forget(a.ID) })
	room := func(path string, do func(AdminRoomAction) (any, error)) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			var a AdminRoomAction
			if !decode(w, r, &a) {
				return
			}
			v, err := do(a)
			switch {
			case err == nil:
				writeJSON(w, v)
			case errors.Is(err, ErrNoRoom), errors.Is(err, ErrNoInstance):
				refuse(w, http.StatusNotFound, WordNotFound, err.Error())
			case errors.Is(err, ErrBadRoom), errors.Is(err, ErrNotServed), errors.Is(err, ErrRoomLimit), errors.Is(err, ErrMemberLimit):
				refuse(w, http.StatusConflict, WordConflict, err.Error())
			default:
				refuse(w, http.StatusInternalServerError, WordStore, "")
			}
		})
	}
	ok := func() (any, error) { return map[string]bool{"ok": true}, nil }
	room(AdminPathRoomCreate, func(a AdminRoomAction) (any, error) {
		r, err := s.CreateSharedRoom(a.Name)
		return AdminRoomCreated{Room: r}, err
	})
	room(AdminPathRoomDelete, func(a AdminRoomAction) (any, error) {
		if err := s.DeleteSharedRoom(a.Room); err != nil {
			return nil, err
		}
		return ok()
	})
	room(AdminPathRoomMember, func(a AdminRoomAction) (any, error) {
		if err := s.SetRoomMember(a.Room, a.Instance, a.Agents); err != nil {
			return nil, err
		}
		return ok()
	})
	room(AdminPathRoomLeave, func(a AdminRoomAction) (any, error) {
		if err := s.RemoveRoomMember(a.Room, a.Instance); err != nil {
			return nil, err
		}
		return ok()
	})
	mux.HandleFunc("GET /admin/v1/rooms/messages", s.adminMessages)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		refuse(w, http.StatusNotFound, WordNotFound, "")
	})
	return mux
}

// AdminClient calls a server's admin socket.
type AdminClient struct {
	hc *http.Client
}

// NewAdminClient is a client of the admin socket at socket.
func NewAdminClient(socket string) *AdminClient {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", socket)
		},
		DisableKeepAlives: true,
	}
	return &AdminClient{hc: &http.Client{Transport: tr, Timeout: 30 * time.Second}}
}

func (c *AdminClient) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://admin"+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("the chat server's admin socket does not answer (is `lever chat serve` running on this state directory?): %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var ea ErrorAnswer
		_ = json.Unmarshal(raw, &ea)
		return fmt.Errorf("%s: %s", termsafe.Sanitize(ea.Error), termsafe.Sanitize(ea.Detail))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// State lists the requests and the instances served.
func (c *AdminClient) State(ctx context.Context) (AdminState, error) {
	var out AdminState
	err := c.call(ctx, http.MethodGet, AdminPathState, nil, &out)
	return out, err
}

// Room runs one shared-room action (AdminPathRoom...).
func (c *AdminClient) Room(ctx context.Context, path string, a AdminRoomAction) (SharedRoom, error) {
	var out AdminRoomCreated
	err := c.call(ctx, http.MethodPost, path, a, &out)
	return out.Room, err
}

// Do runs one action (AdminPathApprove, AdminPathRefuse, AdminPathRevoke or
// AdminPathForget).
func (c *AdminClient) Do(ctx context.Context, path string, a AdminAction) error {
	return c.call(ctx, http.MethodPost, path, a, nil)
}
