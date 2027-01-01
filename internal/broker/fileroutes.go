package broker

// The file routes of the operator socket, for the chat page: put a file
// aside for a post, drop it again, and read a file of a message. The proxy
// passes the login it verified; the room is resolved among the rooms that
// login may read, a file put aside is good for that login and that room
// only, and a file is served only of a message the login's own history
// shows now.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatfiles"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// PathOperatorChatFiles is the file route of the operator socket:
//
//	POST   ?login&room&name          the body is the file: ChatUpload
//	DELETE ?login&room&id            drops an upload no post named
//	GET    ?login&room&message&n     the n-th file of a message; with view=1
//	                                 only as the page may show it
const PathOperatorChatFiles = "/operator/chat/files"

// ChatFileHeader carries, on a served file, its ChatFile as JSON.
const ChatFileHeader = "Lever-File"

// ChatUpload is a file put aside for a post of its login in its room.
type ChatUpload struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// ChatFile is one file of a message as the routes show it: N is its place in
// the message, Kind one of chatfiles.Kind*, and Preview whether the page may
// show it in place.
type ChatFile struct {
	N       int    `json:"n"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Kind    string `json:"kind"`
	Preview bool   `json:"preview"`
}

const (
	// uploadKeep is how long an upload waits for its post.
	uploadKeep = time.Hour
	// uploadsPerLogin bounds a login's uploads that wait, in number, and in
	// bytes as so many files of the largest size.
	uploadsPerLogin = 2 * msgstore.MaxFiles
	// ViewTextMax is the largest text file the page shows in place.
	ViewTextMax = 2 << 20
)

// upload is one file put aside. busy: a post is using it. key is the post
// that used it: the same post sent again names it again, and no other may.
type upload struct {
	login, room string
	file        postFile
	busy        bool
	key         string
}

type uploads struct {
	mu sync.Mutex
	m  map[string]*upload
}

// add puts f aside for uploadKeep, or says no when login holds too much.
func (u *uploads) add(login, room string, f postFile, max int64) (string, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	n, size := 1, f.Size
	for _, x := range u.m {
		if x.login == login && x.key == "" {
			n, size = n+1, size+x.file.Size
		}
	}
	if n > uploadsPerLogin || size > max*msgstore.MaxFiles {
		return "", false
	}
	var raw [16]byte
	_, _ = rand.Read(raw[:]) // never fails
	id := hex.EncodeToString(raw[:])
	if u.m == nil {
		u.m = map[string]*upload{}
	}
	u.m[id] = &upload{login: login, room: room, file: f}
	time.AfterFunc(uploadKeep, func() { u.expire(id) })
	return id, true
}

// expire drops an upload whose time is over, once no post uses it.
func (u *uploads) expire(id string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	x := u.m[id]
	if x == nil {
		return
	}
	if x.busy {
		time.AfterFunc(time.Minute, func() { u.expire(id) })
		return
	}
	u.dropLocked(id)
}

func (u *uploads) dropLocked(id string) {
	closeFiles([]postFile{u.m[id].file})
	delete(u.m, id)
}

// drop removes login's upload id of room. One that is not there, or not the
// login's, is no error: there is nothing left to drop.
func (u *uploads) drop(login, room, id string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if x := u.m[id]; x != nil && x.login == login && x.room == room && !x.busy && x.key == "" {
		u.dropLocked(id)
	}
}

// take lends the uploads ids to a post of login in room under key; done ends
// the loan, and uses them up when the message is stored. word refuses:
// refuseFilesBusy while another post of them is under way (the same one,
// whose answer was lost), else refuseNoFile.
func (u *uploads) take(login, room, key string, ids []string) (files []postFile, done func(stored bool), word string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for i, id := range ids {
		x := u.m[id]
		if x == nil || x.login != login || x.room != room || x.key != "" && x.key != key || slices.Contains(ids[:i], id) {
			return nil, nil, refuseNoFile
		}
		if x.busy {
			word = refuseFilesBusy
		}
	}
	if word != "" {
		return nil, nil, word
	}
	for _, id := range ids {
		u.m[id].busy = true
		files = append(files, u.m[id].file)
	}
	return files, func(stored bool) {
		u.mu.Lock()
		defer u.mu.Unlock()
		for _, id := range ids {
			x := u.m[id]
			x.busy = false
			if stored {
				closeFiles([]postFile{x.file})
				x.file.data, x.key = nil, key
			}
		}
	}, ""
}

// handleOperatorChatUpload puts a file aside for one post of the login in
// the room. The type and the size are this instance's rule; the proxy has
// checked the login's own switch.
func (b *Broker) handleOperatorChatUpload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	login, name := q.Get("login"), chatfiles.SanitizeName(q.Get("name"))
	actor := chatActor(login)
	deny := func(status int, word, note string) {
		b.audit("files", actor, "deny", "upload: "+word)
		refuse(w, word, note, status)
	}
	if b.chatOn() != nil {
		b.chatUnavailable(w, actor, "upload", errChatOff)
		return
	}
	if !b.files.Enabled {
		deny(http.StatusForbidden, refuseOff, "files are off")
		return
	}
	room, ok := b.chatRoomFor(login, q.Get("room"))
	if !ok || !b.roomq().May(rooms.User(login), rooms.Post, room) {
		b.chatRefuseRoom(w, actor, "upload")
		return
	}
	if !chatfiles.ExtAllowed(name, b.files.Extensions) {
		deny(http.StatusUnsupportedMediaType, refuseExtension, "this type of file is not taken")
		return
	}
	if !b.sendLeft(rooms.User(login)) {
		deny(http.StatusTooManyRequests, refuseFileQuota, "too many bytes of files")
		return
	}
	if err := b.stageRoom(b.files.MaxBytes); err != nil {
		b.chatUnavailable(w, actor, "upload", err)
		return
	}
	data, sha, size, err := chatfiles.Stage(b.files.Stage, r.Body, b.files.MaxBytes)
	switch {
	case errors.Is(err, chatfiles.ErrTooLarge):
		deny(http.StatusRequestEntityTooLarge, refuseTooLarge, "the file is too large")
		return
	case errors.Is(err, chatfiles.ErrStage):
		b.chatUnavailable(w, actor, "upload", err)
		return
	case err != nil:
		deny(http.StatusBadRequest, refuseBadForm, "the file did not arrive whole")
		return
	case size == 0:
		data.Close()
		deny(http.StatusBadRequest, refuseBadForm, "the file is empty")
		return
	}
	f := postFile{File: msgstore.File{Name: name, Size: size, SHA256: sha}, data: data}
	if !b.fileSends.take(rooms.User(login).String(), b.now(), int(size), 0, fileSendBytesPerDay) {
		data.Close()
		deny(http.StatusTooManyRequests, refuseFileQuota, "too many bytes of files")
		return
	}
	id, ok := b.uploads.add(strings.ToLower(login), b.roomID(room), f, b.files.MaxBytes)
	if !ok {
		data.Close()
		deny(http.StatusTooManyRequests, refuseFilesWait, "too many files wait for a message")
		return
	}
	b.audit("files", actor, "allow", "upload for "+keyKind(room)+" room", "size", size)
	writeJSONStatus(w, http.StatusCreated, ChatUpload{ID: id, Name: name, Size: size})
}

func (b *Broker) handleOperatorChatUploadDrop(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	b.uploads.drop(strings.ToLower(q.Get("login")), q.Get("room"), q.Get("id"))
	w.WriteHeader(http.StatusNoContent)
}

// handleOperatorChatFile serves one file of a message the login may read, as
// a private copy whose hash is the one the message signs.
func (b *Broker) handleOperatorChatFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	login, msgID := q.Get("login"), q.Get("message")
	actor := chatActor(login)
	deny := func(status int, word, note string) {
		b.audit("files", actor, "deny", "read a file: "+word)
		refuse(w, word, note, status)
	}
	if b.chatOn() != nil {
		b.chatUnavailable(w, actor, "file", errChatOff)
		return
	}
	room, ok := b.chatRoomFor(login, q.Get("room"))
	if !ok {
		b.chatRefuseRoom(w, actor, "file")
		return
	}
	m, ok, err := b.shownMessage(r.Context(), rooms.User(login), room, msgID)
	if errors.Is(err, errNotAllowed) {
		b.chatRefuseRoom(w, actor, "file")
		return
	}
	if err != nil {
		b.chatUnavailable(w, actor, "file", err)
		return
	}
	n, err := strconv.Atoi(q.Get("n"))
	if !ok || err != nil || n < 0 || n >= len(m.Files) {
		deny(http.StatusNotFound, refuseNotFound, "no such file")
		return
	}
	f := m.Files[n]
	if word, why := b.takesFile(f); word != "" {
		deny(http.StatusForbidden, word, why)
		return
	}
	shown, _ := b.viewFiles(m)
	if q.Get("view") == "1" {
		switch v := shown[n]; {
		case !v.Preview:
			deny(http.StatusForbidden, refuseNoPreview, "the file is not shown in place")
			return
		case f.Size > ViewTextMax && v.Kind != chatfiles.KindImage && v.Kind != chatfiles.KindPage:
			deny(http.StatusRequestEntityTooLarge, refuseTooLarge, "the text is too long to show")
			return
		}
	}
	data, err := b.fetchFile(r.Context(), b.roomID(room), m.ID, f)
	switch {
	case fetchGone(err):
		deny(http.StatusGone, refuseGone, "the file is no longer kept")
		return
	case fetchMissing(err):
		deny(http.StatusNotFound, refuseNotFound, "no such file")
		return
	case err != nil:
		b.chatUnavailable(w, actor, "file", err)
		return
	}
	defer data.Close()
	b.audit("files", actor, "allow", "read a file of "+m.ID, "size", f.Size)
	about, _ := json.Marshal(shown[n])
	w.Header().Set(ChatFileHeader, string(about))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(f.Size, 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, data)
}

// viewFiles is the files of m (local form) as the page shows them, and
// whether the sender's agent has closed egress: then none is shown in place.
// That is the sending instance's signed word, and for an agent here also
// what is true now. A row this instance does not vouch for, or of a retired
// key, has no preview either: its signature proves nothing of its files.
func (b *Broker) viewFiles(m msgstore.Message) (out []ChatFile, closed bool) {
	if len(m.Files) == 0 {
		return nil, false
	}
	closed = slices.ContainsFunc(m.Files, func(f msgstore.File) bool { return f.NoPreview })
	if p, ok := parseLocal(m.From); ok && p.Kind == rooms.KindAgent && !closed {
		closed = b.llmEgressClosed(b.senderCN(p))
	}
	doubt := m.Tier == tierUnverified || m.Tier == tierPast
	for i, f := range m.Files {
		v := ChatFile{N: i, Name: f.Name, Size: f.Size, Kind: chatfiles.Kind(f.Name)}
		word, _ := b.takesFile(f)
		// A PDF has no preview: a browser shows none in a sandbox.
		v.Preview = !closed && !doubt && word == "" && v.Kind != chatfiles.KindOther && v.Kind != chatfiles.KindPDF
		out = append(out, v)
	}
	return out, closed
}

// messagePlaces remembers the number of messages with files the page was
// shown, so that reading a file asks for one row and not for the room. It
// is a hint: the row is read and checked again.
type messagePlaces struct {
	mu sync.Mutex
	m  map[string]uint64 // room id NUL message id
}

const messagePlacesMax = 4096

func (p *messagePlaces) put(m msgstore.Message) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil || len(p.m) >= messagePlacesMax {
		p.m = map[string]uint64{}
	}
	p.m[m.Room+"\x00"+m.ID] = m.Seq
}

func (p *messagePlaces) get(roomID, msgID string) uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.m[roomID+"\x00"+msgID]
}

// shownMessage is the message msgID of room if reader's own history shows it
// now.
func (b *Broker) shownMessage(ctx context.Context, reader rooms.Party, room, msgID string) (msgstore.Message, bool, error) {
	find := func(pg roomPage) (msgstore.Message, bool) {
		i := slices.IndexFunc(pg.msgs, func(m msgstore.Message) bool { return m.ID == msgID })
		if i < 0 {
			return msgstore.Message{}, false
		}
		return pg.msgs[i], true
	}
	if seq := b.places.get(b.roomID(room), msgID); seq != 0 {
		pg, err := b.readRoomPageWith(ctx, reader, room, seq+1, 1, true)
		if err != nil {
			return msgstore.Message{}, false, err
		}
		if m, ok := find(pg); ok {
			return m, true, nil
		}
	}
	var before uint64
	for range sweepPages {
		pg, err := b.readRoomPageWith(ctx, reader, room, before, chatserver.MaxPage, true)
		if err != nil {
			return msgstore.Message{}, false, err
		}
		if m, ok := find(pg); ok {
			b.places.put(m)
			return m, true, nil
		}
		if !pg.more || pg.oldest == 0 || before != 0 && pg.oldest >= before {
			break
		}
		before = pg.oldest
	}
	return msgstore.Message{}, false, nil
}
