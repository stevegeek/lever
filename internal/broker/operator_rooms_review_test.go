package broker

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The confirm is bound to the change it showed: a first request with any
// token but the right one is asked; a token confirms only its own change;
// once the room moves on, the old token is asked again with a fresh one.
func TestRoomConfirmTokenBound(t *testing.T) {
	f := pageBroker(t)
	cr := f.create(t, opLogin, "plans", []string{"scratch"}, nil, false)
	add := func(person, agent, token string) *httptest.ResponseRecorder {
		return roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Person: person, Agent: agent, Token: token})
	}
	// A made-up token is a first request: asked, with a token.
	rec := add(contactLogin, "", "made-up")
	wantRefusal(t, "a made-up token", rec, http.StatusConflict, ReasonRoomConfirm)
	tok := confirmToken(rec)
	if at, mac, ok := strings.Cut(tok, "."); !ok || at == "" || len(mac) != 64 {
		t.Fatalf("token %q", tok)
	}
	// Another login cannot use it.
	wantRefusal(t, "another operator's resend", roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: op2Login, Room: cr.ID, Person: contactLogin, Token: tok}),
		http.StatusConflict, ReasonRoomConfirm)
	// The room moves on (worker joins): the old token no longer fits.
	if rec := add("", "worker", ""); rec.Code != http.StatusOK {
		t.Fatalf("add worker: %d %s", rec.Code, rec.Body)
	}
	rec = add(contactLogin, "", tok)
	wantRefusal(t, "a token for the room as it was", rec, http.StatusConflict, ReasonRoomConfirm)
	fresh := confirmToken(rec)
	if fresh == tok || fresh == "" {
		t.Fatalf("fresh token %q", fresh)
	}
	if rec := add(contactLogin, "", fresh); rec.Code != http.StatusOK {
		t.Fatalf("confirmed add: %d %s", rec.Code, rec.Body)
	}
	// A create's token names its room: another name is asked again.
	req := RoomCreateRequest{Login: opLogin, Name: "deals", Agents: []string{"scratch"}, People: []string{contactLogin}}
	rec = roomsPost(t, f.b, PathOperatorRoomsCreate, req)
	tok = confirmToken(rec)
	other := req
	other.Name, other.Token = "other", tok
	wantRefusal(t, "a token for another name", roomsPost(t, f.b, PathOperatorRoomsCreate, other), http.StatusConflict, ReasonRoomConfirm)
	req.Token = tok
	if rec := roomsPost(t, f.b, PathOperatorRoomsCreate, req); rec.Code != http.StatusCreated {
		t.Fatalf("confirmed create: %d %s", rec.Code, rec.Body)
	}
	// A token has a bounded life: past confirmLife the same change is asked
	// again with a fresh token, inside it the token confirms.
	req = RoomCreateRequest{Login: opLogin, Name: "later", Agents: []string{"scratch"}, People: []string{contactLogin}}
	t0 := time.Now()
	f.b.clock = func() time.Time { return t0 }
	req.Token = confirmToken(roomsPost(t, f.b, PathOperatorRoomsCreate, req))
	f.b.clock = func() time.Time { return t0.Add(confirmLife + time.Minute) }
	rec = roomsPost(t, f.b, PathOperatorRoomsCreate, req)
	wantRefusal(t, "an expired token", rec, http.StatusConflict, ReasonRoomConfirm)
	if again := confirmToken(rec); again == req.Token || again == "" {
		t.Fatalf("no fresh token after expiry: %q", again)
	}
	f.b.clock = func() time.Time { return t0.Add(confirmLife - time.Minute) }
	if rec := roomsPost(t, f.b, PathOperatorRoomsCreate, req); rec.Code != http.StatusCreated {
		t.Fatalf("a token inside its life: %d %s", rec.Code, rec.Body)
	}
	// A token with its time changed does not verify.
	req2 := RoomCreateRequest{Login: opLogin, Name: "forged", Agents: []string{"scratch"}, People: []string{contactLogin}}
	f.b.clock = func() time.Time { return t0 }
	tok = confirmToken(roomsPost(t, f.b, PathOperatorRoomsCreate, req2))
	_, mac, _ := strings.Cut(tok, ".")
	req2.Token = strconv.FormatInt(t0.Add(time.Minute).Unix(), 10) + "." + mac
	wantRefusal(t, "a token with a changed time", roomsPost(t, f.b, PathOperatorRoomsCreate, req2), http.StatusConflict, ReasonRoomConfirm)
	// A remove takes no token.
	wantRefusal(t, "a token on a remove", roomsPost(t, f.b, PathOperatorRoomsRemove, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "worker", Token: "x"}),
		http.StatusBadRequest, ReasonBadRequest)
}

// The rate holds under parallel changes: checked and counted under one
// lock, so 70 creates at once make exactly 60 rooms.
func TestRoomRateParallel(t *testing.T) {
	f := pageBroker(t)
	var wg sync.WaitGroup
	var made, limited atomic.Int32
	for i := range 70 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "p" + string(rune('a'+i/26)) + string(rune('a'+i%26))})
			switch {
			case rec.Code == http.StatusCreated:
				made.Add(1)
			case reasonOf(rec) == ReasonRoomRate:
				limited.Add(1)
			}
		}()
	}
	wg.Wait()
	// 64 page rooms is a cap too: the rate is reached first only if no
	// more than 60 were made.
	if made.Load() != roomChangesPerHour || limited.Load() != 70-roomChangesPerHour {
		t.Fatalf("made %d, rate-limited %d", made.Load(), limited.Load())
	}
}

// Every broker draws its confirm key: a zero key would let anyone make a
// token for a change no operator was shown.
func TestRoomConfirmKeyDrawn(t *testing.T) {
	a, b := pageBroker(t), pageBroker(t)
	if a.b.confirmKey == [32]byte{} || a.b.confirmKey == b.b.confirmKey {
		t.Fatal("the confirm key is not drawn at start")
	}
}
