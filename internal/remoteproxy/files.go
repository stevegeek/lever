package remoteproxy

// Files of messages (remote.files): a login puts one aside for its next
// message in a room, and downloads or sees one of a message it may read.
//
// The broker decides every one of these by its rooms, checks each file
// against the message's signature, and says whether it may be shown at all
// (ChatFile.Preview). What is decided here is which login may use files, and
// how a browser is told to treat the bytes, which may come from a hostile
// agent of another instance:
//
//   - a download is always an attachment of no type;
//   - a picture or a text is shown with its exact type, as a document that
//     may load and run nothing;
//   - an HTML file is shown only inside a frame of this origin's own pages,
//     as a document with an origin of its own and no network.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatfiles"
)

// FilesConfig is remote.files as the proxy needs it.
type FilesConfig struct {
	MaxBytes   int64
	Extensions []string
	// NoUploads: no login puts a file in a message.
	NoUploads bool
	// NoScripts: the scripts of an HTML file do not run in its preview.
	NoScripts bool
	// Excluded logins (files: false) neither upload nor read a file.
	Excluded []string
}

// filesOnFor compares logins lowercased, like every lever login.
func (g *gate) filesOnFor(login string) bool {
	if g.files == nil {
		return false
	}
	for _, x := range g.files.cfg.Excluded {
		if sameLogin(x, login) {
			return false
		}
	}
	return true
}

const (
	DecisionFileUpload   Decision = "file-upload"
	DecisionFileDownload Decision = "file-download"
	DecisionFileView     Decision = "file-view"
	DecisionDenyFile     Decision = "deny-file"
)

const (
	// uploadsPerHour counts refused uploads too: each one reads a body.
	uploadsPerHour = 120
	uploadsAtOnce  = 2 // of one login
	// A conversation's pictures load at once, each its own request; more than
	// readsAtOnce wait for their turn.
	fileReadsPerMinute = 600
	fileReadsAtOnce    = 4 // of one login
	fileTurnWait       = 30 * time.Second
	// uploadHeader must be on every upload: a browser sends a custom header
	// across origins only after a CORS preflight, which the proxy never grants,
	// so a cross-site form or a 307/308 resend cannot carry it.
	uploadHeader = "X-Lever-Upload"
	// Upload and download bodies get fileBodyBase plus max_bytes at
	// fileBodyMinRate, at most fileBodyMax.
	fileBodyBase    = 10 * time.Minute
	fileBodyMinRate = 64 << 10
	fileBodyMax     = time.Hour
	formOverhead    = 64 << 10
)

// ChatFile is one file of a message as the page shows it. N is its number in
// the message, Kind one of chatfiles.Kind*, and Preview whether it may be
// shown in place.
type ChatFile struct {
	N       int    `json:"n"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Kind    string `json:"kind"`
	Preview bool   `json:"preview"`
}

// ChatUpload is a file put aside for its login's next message in a room.
type ChatUpload struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

type filesState struct {
	cfg             FilesConfig
	now             func() time.Time // tests
	uploads, reads  *loginRate
	uploading, busy turns
	turnWait        time.Duration // fileTurnWait; tests shrink it
}

func newFilesState(cfg FilesConfig) *filesState {
	return &filesState{cfg: cfg, now: time.Now, turnWait: fileTurnWait,
		uploads: newLoginRate(uploadsPerHour, time.Hour), reads: newLoginRate(fileReadsPerMinute, time.Minute),
		uploading: turns{max: uploadsAtOnce}, busy: turns{max: fileReadsAtOnce}}
}

func (s *filesState) bodyDeadline() time.Duration {
	return min(fileBodyBase+time.Duration(s.cfg.MaxBytes/fileBodyMinRate)*time.Second, fileBodyMax)
}

// turns lets max transfers of one login run at once; the others wait.
type turns struct {
	max int
	mu  sync.Mutex
	m   map[string]chan struct{} // by lowercase login: allowed_users bounds it
}

func (t *turns) begin(ctx context.Context, login string, wait time.Duration) (done func(), ok bool) {
	t.mu.Lock()
	if t.m == nil {
		t.m = map[string]chan struct{}{}
	}
	key := strings.ToLower(login)
	if t.m[key] == nil {
		t.m[key] = make(chan struct{}, t.max)
	}
	c := t.m[key]
	t.mu.Unlock()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case c <- struct{}{}:
		return func() { <-c }, true
	case <-timer.C:
	case <-ctx.Done():
	}
	return nil, false
}

type loginRate struct {
	limit  int
	window time.Duration
	mu     sync.Mutex
	hits   map[string][]time.Time
}

func newLoginRate(limit int, window time.Duration) *loginRate {
	return &loginRate{limit: limit, window: window, hits: map[string][]time.Time{}}
}

func (l *loginRate) take(login string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, ts := range l.hits {
		keep := ts[:0]
		for _, t := range ts {
			if now.Sub(t) < l.window {
				keep = append(keep, t)
			}
		}
		if len(keep) == 0 {
			delete(l.hits, k)
		} else {
			l.hits[k] = keep
		}
	}
	key := strings.ToLower(login)
	if len(l.hits[key]) >= l.limit {
		return false
	}
	l.hits[key] = append(l.hits[key], now)
	return true
}

// sameLogin compares lowercased, as lever does everywhere (config,
// hub emails, the broker).
func sameLogin(a, b string) bool { return strings.ToLower(a) == strings.ToLower(b) }

func tooLarge(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

// timedOut is a slow connection (408 "timeout"), not a malformed form.
func timedOut(err error) bool {
	return errors.Is(err, os.ErrDeadlineExceeded)
}

// fileWords are the refusals of files the page is told, with their status.
var fileWords = map[string]int{
	"off": http.StatusNotFound, "uploads-off": http.StatusForbidden, "origin": http.StatusForbidden,
	"not-allowed": http.StatusForbidden, "no-preview": http.StatusForbidden, "not-found": http.StatusNotFound,
	"gone": http.StatusGone, "no-file": http.StatusConflict, "extension": http.StatusUnsupportedMediaType,
	"too-large": http.StatusRequestEntityTooLarge, "bad-form": http.StatusBadRequest, "timeout": http.StatusRequestTimeout,
	"rate": http.StatusTooManyRequests, "quota": http.StatusTooManyRequests, "busy": http.StatusTooManyRequests,
	"waiting": http.StatusTooManyRequests,
	"full":    http.StatusInsufficientStorage, "unavailable": http.StatusServiceUnavailable,
}

func (g *gate) refuseFile(c *call, word string) {
	status := fileWords[word]
	if status == http.StatusTooManyRequests {
		c.w.Header().Set("Retry-After", "30")
	}
	c.line.Reason = word
	if !c.framed {
		g.answerFileJSON(c.w, c.r, c.line, DecisionDenyFile, status, map[string]any{"error": word})
		return
	}
	// A frame that shows nothing says nothing: this one line may be framed
	// as the file may.
	text := "This file cannot be shown (" + word + ")."
	if word == "gone" {
		text = "This file is gone: files are kept for 30 days."
	}
	g.answerChat(c.w, c.line, DecisionDenyFile, status, func() {
		c.w.Header().Set("Content-Security-Policy", frameCSP(false))
		c.w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	}, []byte(text+"\n"), c.r)
}

// refuseFileErr answers a backend error with its word, when it is one of
// fileWords.
func (g *gate) refuseFileErr(c *call, err error) {
	word := "unavailable"
	var ce *ChatError
	if errors.As(err, &ce) && fileWords[ce.Word] != 0 {
		word = ce.Word
	} else {
		c.line.Error = truncateAudit(err.Error())
	}
	g.refuseFile(c, word)
}

// answerFileJSON's answers are inert as a document and not stored.
func (g *gate) answerFileJSON(w http.ResponseWriter, r *http.Request, line *AuditLine, decision Decision, status int, body any) {
	b, _ := json.Marshal(body)
	g.answerChat(w, line, decision, status, func() {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Security-Policy", inertDocument)
	}, append(b, '\n'), r)
}

// inertDocument is the policy of an answer that, opened as a page, loads and
// runs nothing, and has an origin of its own.
const inertDocument = "sandbox; " + inertCSP

// filesCall checks what every file route needs: files on for the login, and
// a room.
func (g *gate) filesCall(c *call) (room string, ok bool) {
	if !g.filesOnFor(c.login) {
		g.refuseFile(c, "off")
		return "", false
	}
	return g.chatRoom(c)
}

// serveUpload puts the one file of a form aside. Everything the proxy can
// refuse is refused before the body is read; the body goes to the broker as
// it arrives.
func (g *gate) serveUpload(c *call) {
	room, ok := g.filesCall(c)
	if !ok {
		return
	}
	s, r := g.files, c.r
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	limit := s.cfg.MaxBytes + formOverhead
	switch {
	case s.cfg.NoUploads:
		g.refuseFile(c, "uploads-off")
		return
	case r.Header.Get(uploadHeader) != "1":
		g.refuseFile(c, "origin")
		return
	case err != nil || mt != "multipart/form-data" || params["boundary"] == "":
		g.refuseFile(c, "bad-form")
		return
	case r.ContentLength > limit:
		g.refuseFile(c, "too-large")
		return
	case !s.uploads.take(c.login, s.now()):
		g.refuseFile(c, "rate")
		return
	}
	done, ok := s.uploading.begin(r.Context(), c.login, s.turnWait)
	if !ok {
		g.refuseFile(c, "busy")
		return
	}
	defer done()
	// The server has no ReadTimeout: the body gets its own.
	_ = http.NewResponseController(c.w).SetReadDeadline(time.Now().Add(s.bodyDeadline()))
	mr := multipart.NewReader(http.MaxBytesReader(c.w, r.Body, limit), params["boundary"])
	refuse := func(err error) {
		switch {
		case tooLarge(err):
			g.refuseFile(c, "too-large")
		case timedOut(err):
			g.refuseFile(c, "timeout")
		default:
			g.refuseFile(c, "bad-form")
		}
	}
	part, err := mr.NextPart()
	if err != nil || part.FormName() != "file" || part.FileName() == "" {
		refuse(err)
		return
	}
	name := chatfiles.SanitizeName(part.FileName())
	if !chatfiles.ExtAllowed(name, s.cfg.Extensions) {
		g.refuseFile(c, "extension")
		return
	}
	body := &formFile{part: part, form: mr, closed: make(chan struct{})}
	up, err := g.cfg.Chat.Upload(r.Context(), c.login, room, name, body)
	select {
	case <-body.closed:
	default:
		// Refused early: the body may still be read, and must not be once
		// this returns. An end to its time ends the read.
		_ = http.NewResponseController(c.w).SetReadDeadline(time.Now())
		<-body.closed
	}
	switch {
	case body.err != nil: // the browser's fault, whatever the broker made of it
		refuse(body.err)
	case err != nil:
		g.refuseFileErr(c, err)
	default:
		g.answerFileJSON(c.w, r, c.line, DecisionFileUpload, http.StatusCreated, up)
	}
}

// formFile reads the one file of a form. It ends well only when the form
// ends with it, so that the broker keeps no file of a form that broke off or
// holds more.
type formFile struct {
	part io.Reader
	form *multipart.Reader
	err  error
	once sync.Once
	// closed is closed once nothing reads the form any more.
	closed chan struct{}
}

var errMoreThanOneFile = errors.New("the form holds more than one file")

func (f *formFile) Read(p []byte) (int, error) {
	n, err := f.part.Read(p)
	if err == io.EOF {
		if _, next := f.form.NextPart(); next == nil {
			err = errMoreThanOneFile
		} else {
			err = next
		}
	}
	if err != nil && err != io.EOF {
		f.err = err
	}
	return n, err
}

func (f *formFile) Close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

func (g *gate) serveUploadDrop(c *call) {
	room, ok := g.filesCall(c)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.r.Context(), chatBackendWait)
	defer cancel()
	if err := g.cfg.Chat.DropUpload(ctx, c.login, room, c.params["file"]); err != nil {
		g.refuseFileErr(c, err)
		return
	}
	g.answerChatJSON(c.w, c.r, c.line, DecisionAllow, http.StatusNoContent, nil)
}

// openFile is file {n} of message {message}, or an answered refusal. view
// asks for it only as it may be shown.
func (g *gate) openFile(c *call, view bool) (f ChatFile, data io.ReadCloser, done func(), ok bool) {
	room, ok := g.filesCall(c)
	if !ok {
		return
	}
	s := g.files
	if !s.reads.take(c.login, s.now()) {
		g.refuseFile(c, "rate")
		return f, nil, nil, false
	}
	end, ok := s.busy.begin(c.r.Context(), c.login, s.turnWait)
	if !ok {
		g.refuseFile(c, "busy")
		return f, nil, nil, false
	}
	n, _ := strconv.Atoi(c.params["n"])
	f, data, err := g.cfg.Chat.File(c.r.Context(), c.login, room, c.params["message"], n, view)
	if err != nil {
		end()
		g.refuseFileErr(c, err)
		return f, nil, nil, false
	}
	return f, data, func() { data.Close(); end() }, true
}

// sendFile writes the bytes of f after the headers its caller set.
func (g *gate) sendFile(c *call, decision Decision, f ChatFile, data io.Reader) {
	c.line.Decision, c.line.Status, c.line.MessageID = decision, http.StatusOK, truncateAudit(c.params["message"])
	g.audit(*c.line)
	c.w.Header().Set("Content-Length", strconv.FormatInt(f.Size, 10))
	_ = http.NewResponseController(c.w).SetWriteDeadline(time.Now().Add(g.files.bodyDeadline()))
	c.w.WriteHeader(http.StatusOK)
	if c.r.Method != http.MethodHead {
		_, _ = io.Copy(c.w, data)
	}
}

func (g *gate) serveDownload(c *call) {
	f, data, done, ok := g.openFile(c, false)
	if !ok {
		return
	}
	defer done()
	h := c.w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", contentDisposition(f.Name))
	h.Set("Content-Security-Policy", inertDocument)
	g.sendFile(c, DecisionFileDownload, f, data)
}

// viewType is the type a file is shown with outside a frame, or "".
func viewType(f ChatFile) string {
	switch f.Kind {
	case chatfiles.KindImage:
		return chatfiles.ImageTypes[chatfiles.Ext(f.Name)]
	case chatfiles.KindText, chatfiles.KindMarkdown, chatfiles.KindCSV:
		return "text/plain; charset=utf-8"
	}
	return ""
}

// serveView shows a picture or a text; an HTML file only as serveFrame does.
func (g *gate) serveView(c *call) {
	f, data, done, ok := g.openFile(c, true)
	if !ok {
		return
	}
	defer done()
	mt := viewType(f)
	if !f.Preview || mt == "" {
		g.refuseFile(c, "no-preview")
		return
	}
	h := c.w.Header()
	h.Set("Content-Type", mt)
	h.Set("Content-Disposition", "inline")
	h.Set("Content-Security-Policy", inertDocument)
	g.sendFile(c, DecisionFileView, f, data)
}

// frameCSP is the policy of an HTML file in its frame: a document with an
// origin of its own, that loads nothing but what it holds itself, sends no
// form, and is framed by lever's own pages only.
func frameCSP(scripts bool) string {
	sandbox, script := "sandbox", "script-src 'none'"
	if scripts {
		sandbox, script = "sandbox allow-scripts", "script-src 'unsafe-inline'"
	}
	return sandbox + "; default-src 'none'; " + script + "; style-src 'unsafe-inline'; img-src data:; font-src data:; media-src data:; " +
		"webrtc 'block'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'"
}

// serveFrame answers an HTML file as the document of an iframe of this
// origin's own page. Both headers are the browser's and no page can set
// them; a request without them is no such load, and gets no document.
func (g *gate) serveFrame(c *call) {
	one := func(name, want string) bool {
		v := c.r.Header.Values(name)
		return len(v) == 1 && strings.EqualFold(v[0], want)
	}
	if !one("Sec-Fetch-Site", "same-origin") || !one("Sec-Fetch-Dest", "iframe") {
		g.refuseFile(c, "not-allowed")
		return
	}
	c.framed = true
	f, data, done, ok := g.openFile(c, true)
	if !ok {
		return
	}
	defer done()
	if !f.Preview || f.Kind != chatfiles.KindPage {
		g.refuseFile(c, "no-preview")
		return
	}
	h := c.w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", frameCSP(!g.files.cfg.NoScripts))
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("X-DNS-Prefetch-Control", "off")
	g.sendFile(c, DecisionFileView, f, data)
}

// fileDocument is lever's page around one file, for a tab of its own.
const fileDocument = "chatui/file.html"

// fileScripts are the scripts that page loads.
var fileScripts = []string{"/lever/base.js", "/lever/chatcore.js", "/lever/file.js", "/lever/fileview.js"}

// serveFilePage answers the page of one file: the same document for every
// file, whose script reads the message as the chat page does.
func (g *gate) serveFilePage(c *call) {
	if !g.filesOnFor(c.login) || g.chat.filePage.body == nil {
		g.answerPlain(c.w, c.r, c.line, DecisionNotFound, http.StatusNotFound, "not found")
		return
	}
	c.w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
	prefix, _ := frontPrefix(c.r)
	frame := "'self'"
	if cspHost(g.cfg.ServeHost) {
		frame = g.cfg.ServeHost + prefix + fileFramePrefix
	}
	g.serveFile(c.w, c.r, c.line, g.chat.filePage,
		documentCSP(g.cfg.ServeHost, prefix, fileScripts, "'none'", false)+"; frame-src "+frame)
}

// Names are SanitizeName's ASCII, so the quoted filename needs no escape
// (anything else is sent as "file").
func contentDisposition(name string) string {
	if chatfiles.SanitizeName(name) != name {
		name = "file" // never a quote or a byte the header cannot carry
	}
	return `attachment; filename="` + name + `"; filename*=UTF-8''` + strings.ReplaceAll(url.PathEscape(name), "+", "%2B")
}
