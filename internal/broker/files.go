package broker

// Files in chat messages (remote.files). A message signs each file's name,
// size and SHA-256; the bytes lie on the chat server. What an agent sends is
// read from its own workspace into a private copy first, so what is hashed,
// stored and signed cannot change under the broker. What an agent receives
// is fetched into a private copy, checked, and only then put in its
// workspace, by the rules of this instance (filerecv.go). A file's content
// is never logged.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/chatfiles"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/fsutil"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// FilesConfig is remote.files as the broker needs it.
type FilesConfig struct {
	Enabled bool
	// Workspaces maps each configured agent to its workspace below Tree; a
	// spawned agent's is in its record.
	Tree       string
	Workspaces map[string]string
	// Stage is the directory of the private copies files pass through (""
	// is the system's temporary one, which may be memory).
	Stage      string
	MaxBytes   int64
	Extensions []string
	// NoShares: this instance's agents send no files.
	NoShares bool
}

func (c FilesConfig) withDefaults() FilesConfig {
	c.MaxBytes = cmp.Or(c.MaxBytes, 25<<20)
	if len(c.Extensions) == 0 {
		c.Extensions = chatfiles.DefaultExtensions
	}
	return c
}

const (
	// What one sender's files may come to in a day: what an agent sends and
	// a login uploads, and what one agent here takes from one sender.
	fileSendBytesPerDay = 1 << 30
	fileRecvBytesPerDay = 512 << 20
	// What the chat server keeps of one sender's files, at most: a part of
	// its store for an instance's rooms (2 GiB), so that no agent and no
	// contact fills it for everyone. An operator has the day's limit only.
	fileKeptAgent   = 512 << 20
	fileKeptContact = 256 << 20
	// filePageScan is how much of an HTML file is read to tell its sender
	// what will not load.
	filePageScan = 4 << 20
	// filePutTime bounds storing the files of one message.
	filePutTime = 4 * time.Minute
	// fileBusyTries is how often a transfer the chat server has no room for
	// is tried, fileBusyWait apart.
	fileBusyTries = 5
)

// fileBusyWait is a variable for tests.
var fileBusyWait = 2 * time.Second

// The refusal words of files, beside those of the post path.
const (
	refuseSharesOff  = "shares-off"
	refuseTooMany    = "too-many-files"
	refuseBadPath    = "bad-path"
	refuseNotFound   = "not-found"
	refuseSymlink    = "symlink"
	refuseHardLink   = "hard-link"
	refuseNotFile    = "not-a-file"
	refuseEmptyFile  = "empty-file"
	refuseTooLarge   = "too-large"
	refuseExtension  = "extension"
	refuseFileQuota  = "quota"
	refuseFilesFull  = "full"
	refuseFilesBusy  = "busy"
	refuseFilesWait  = "waiting"
	refuseNoFile     = "no-file"
	refuseGone       = "gone"
	refuseNoPreview  = "no-preview"
	refuseBadForm    = "bad-form"
	fileNotesGeneral = "see the skill's rules for files"
)

// sendLeft says whether sender may send any more bytes of files: nothing is
// copied for one that may not.
func (b *Broker) sendLeft(sender rooms.Party) bool {
	return b.fileSends.fits(sender.String(), b.now(), 1, 0, fileSendBytesPerDay) && b.keepsFiles(sender, 1)
}

// keepLimit is how many bytes of sender's files the chat server keeps (0: no
// limit of the sender's own).
func (b *Broker) keepLimit(sender rooms.Party) int {
	switch {
	case sender.Kind == rooms.KindAgent:
		return fileKeptAgent
	case b.roomq().Tier(sender.Name) == rooms.TierContact:
		return fileKeptContact
	}
	return 0
}

// keepsFiles says whether n more bytes of sender's files may be kept; they
// count once their message is stored.
func (b *Broker) keepsFiles(sender rooms.Party, n int) bool {
	return b.fileKept.fits(sender.String(), b.now(), n, 0, b.keepLimit(sender))
}

// newBytes is the size of the files that are not on the chat server yet.
func newBytes(files []postFile) (n int) {
	for _, f := range files {
		if f.data != nil {
			n += int(f.Size)
		}
	}
	return n
}

const fileQuotaNote = "too many bytes of files: at most 1 GiB in a day, and in 30 days 512 MiB for an agent and 256 MiB for a contact"

// stageRoom reports whether the disk of the private copies has room for n
// more bytes.
func (b *Broker) stageRoom(n int64) error {
	free, err := freeBytes(cmp.Or(b.files.Stage, os.TempDir()))
	if err == nil && free < fileDiskFree+uint64(n) {
		err = errors.New("the disk is nearly full")
	}
	return err
}

// postFile is one file of a post under way: what is signed, and the private
// copy its bytes are read from (nil: a post of the same key stored it).
type postFile struct {
	msgstore.File
	data *os.File
}

func closeFiles(files []postFile) {
	for _, f := range files {
		if f.data != nil {
			f.data.Close()
		}
	}
}

// onePerFile is files with one entry for each content, and names that
// differ: a message lists no file and no name twice.
func onePerFile(files []postFile) []postFile {
	var out []postFile
	var names []string
	for _, f := range files {
		if slices.ContainsFunc(out, func(g postFile) bool { return g.SHA256 == f.SHA256 }) {
			continue
		}
		out, names = append(out, f), append(names, f.Name)
	}
	for i, n := range chatfiles.Unique(names) {
		out[i].Name = n
	}
	return out
}

func signedFiles(files []postFile) []msgstore.File {
	var out []msgstore.File
	for _, f := range files {
		out = append(out, f.File)
	}
	return out
}

// agentFiles reads the files the agent slug names in its workspace into
// private copies the caller closes, and says whether an HTML one needs
// something outside itself.
func (b *Broker) agentFiles(slug string, paths []string) (files []postFile, outside bool, r *refusal) {
	refuse := func(word, note string) ([]postFile, bool, *refusal) {
		closeFiles(files)
		return nil, false, refuseChat(http.StatusBadRequest, word, note)
	}
	switch {
	case !b.files.Enabled:
		return refuse(refuseOff, "files are off on this instance")
	case b.files.NoShares:
		return refuse(refuseSharesOff, "agents send no files on this instance: say it in the text instead")
	case len(paths) > msgstore.MaxFiles:
		return refuse(refuseTooMany, fmt.Sprintf("a message has at most %d files", msgstore.MaxFiles))
	}
	ws, err := b.agentWorkspace(slug)
	if err != nil {
		b.audit("files", slug, "error", "send: "+err.Error())
		return refuse(refuseUnavailable, "lever has no workspace for you")
	}
	if err := b.stageRoom(int64(len(paths)) * b.files.MaxBytes); err != nil {
		b.audit("files", slug, "error", "send: "+err.Error())
		return refuse(refuseUnavailable, "lever cannot copy your files now")
	}
	for _, p := range paths {
		data, name, sha, size, err := chatfiles.OpenOut(b.files.Stage, b.files.Tree, ws, p, b.files.MaxBytes)
		if err != nil {
			word := fileFault(err)
			return refuse(word, "a file is refused ("+word+"): "+fileNotesGeneral)
		}
		files = append(files, postFile{File: msgstore.File{Name: name, Size: size, SHA256: sha}, data: data})
		if !chatfiles.ExtAllowed(name, b.files.Extensions) {
			return refuse(refuseExtension, "this instance takes files of these types: "+strings.Join(b.files.Extensions, ", "))
		}
		if chatfiles.Kind(name) == chatfiles.KindPage {
			raw, err := io.ReadAll(io.NewSectionReader(data, 0, min(size, filePageScan)))
			outside = outside || err == nil && chatfiles.NeedsOutside(raw)
		}
	}
	return files, outside, nil
}

// outsideNote tells a sender why its page will look broken.
const outsideNote = "an HTML file you sent refers to other files or addresses: nothing outside the page loads, " +
	"so put its CSS, scripts and images inside it (images as data: URIs) and send it again"

// agentWorkspace is slug's workspace, tree-relative. A spawned agent's is
// checked to be the directory its spawn made.
func (b *Broker) agentWorkspace(slug string) (string, error) {
	if ws, ok := b.files.Workspaces[slug]; ok && b.files.Tree != "" {
		return ws, nil
	}
	rec, ok := b.workers.record(slug)
	if !ok || b.files.Tree == "" {
		return "", errors.New("no workspace for " + slug)
	}
	parent, dir, err := b.openAgentDir(rec)
	if err != nil {
		return "", err
	}
	dir.Close()
	parent.Close()
	return rec.Dir, nil
}

// fileFault is the refusal word of an error of chatfiles.OpenOut.
func fileFault(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return refuseNotFound
	case errors.Is(err, fsutil.ErrSymlink):
		return refuseSymlink
	case errors.Is(err, fsutil.ErrHardLink):
		return refuseHardLink
	case errors.Is(err, fsutil.ErrEscapesTree), errors.Is(err, chatfiles.ErrBadPath):
		return refuseBadPath
	case errors.Is(err, fsutil.ErrNotRegularFile):
		return refuseNotFile
	case errors.Is(err, chatfiles.ErrEmpty):
		return refuseEmptyFile
	case errors.Is(err, fsutil.ErrFileTooLarge), errors.Is(err, chatfiles.ErrTooLarge):
		return refuseTooLarge
	}
	return refuseUnavailable
}

// takesFile says why this instance does not take f, as a word and in words,
// or "": the extension and the size of the sender's instance's config do not
// count here.
func (b *Broker) takesFile(f msgstore.File) (word, why string) {
	switch {
	case !b.files.Enabled:
		return refuseOff, "files are off on this instance"
	case !chatfiles.ExtAllowed(f.Name, b.files.Extensions):
		return refuseExtension, "this instance does not take files of this type"
	case f.Size > b.files.MaxBytes:
		return refuseTooLarge, fmt.Sprintf("it is larger than the %d MiB this instance takes", b.files.MaxBytes>>20)
	}
	return "", ""
}

// putFiles stores the bytes of files on the chat server, for a message
// sender posts in room next. The room's record is on the server first.
func (b *Broker) putFiles(sender rooms.Party, room string, files []postFile) *refusal {
	if !slices.ContainsFunc(files, func(f postFile) bool { return f.data != nil }) {
		return nil
	}
	rl := b.lockFor("room\x00" + room)
	rl.Lock()
	r := b.ensureRoom(sender, room)
	rl.Unlock()
	if r != nil {
		return r
	}
	ctx, cancel := context.WithTimeout(b.background(), filePutTime)
	defer cancel()
	for _, f := range files {
		if f.data == nil {
			continue
		}
		err := b.whileBusy(ctx, func() error {
			return b.chat.PutFile(ctx, b.roomID(room), f.SHA256, f.Size, io.NewSectionReader(f.data, 0, f.Size))
		})
		if err == nil {
			continue
		}
		b.audit("chat", sender.String(), "error", "post in "+keyKind(room)+" room: storing a file: "+err.Error())
		var ce *chatclient.Error
		if errors.As(err, &ce) {
			switch ce.Word {
			case chatserver.WordFull:
				return refuseChat(http.StatusInsufficientStorage, refuseFilesFull, "the chat server has no room for the file")
			case chatserver.WordQuota:
				return refuseChat(http.StatusTooManyRequests, refuseFileQuota, "this instance's files on the chat server are at their limit for now")
			case chatserver.WordBusy:
				return refuseChat(http.StatusTooManyRequests, refuseFilesBusy, "too many files are under way; send again in a moment")
			}
		}
		return refuseChat(http.StatusServiceUnavailable, ReasonChatUnavailable, "the file cannot be stored now; send again")
	}
	return nil
}

// whileBusy runs a transfer again while the chat server says that too many
// are under way.
func (b *Broker) whileBusy(ctx context.Context, transfer func() error) error {
	for try := 1; ; try++ {
		err := transfer()
		var ce *chatclient.Error
		if err == nil || try == fileBusyTries || !errors.As(err, &ce) || ce.Word != chatserver.WordBusy {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(fileBusyWait):
		}
	}
}

// errNotTheFile: the chat server's bytes are not the signed file's.
var errNotTheFile = errors.New("the chat server's bytes are not the file the sender signed")

// fetchFile is the file f of the message msgID in the room id, as a private
// copy whose size and hash are the signed ones. The caller closes it.
func (b *Broker) fetchFile(ctx context.Context, roomID, msgID string, f msgstore.File) (*os.File, error) {
	var out *os.File
	err := b.whileBusy(ctx, func() error {
		r, size, err := b.chat.GetFile(ctx, roomID, f.SHA256, msgID)
		if err != nil {
			return err
		}
		defer r.Close()
		if size != f.Size {
			return errNotTheFile
		}
		data, sha, n, err := chatfiles.Stage(b.files.Stage, r, f.Size)
		if err != nil {
			if errors.Is(err, chatclient.ErrBreach) || errors.Is(err, chatfiles.ErrTooLarge) {
				return errNotTheFile
			}
			return err
		}
		if sha != f.SHA256 || n != f.Size {
			data.Close()
			return errNotTheFile
		}
		out = data
		return nil
	})
	return out, err
}

// fetchGone reports an error of fetchFile that says the file is no longer
// kept (410), and fetchMissing one that says it is not there (404).
func fetchGone(err error) bool    { return chatStatus(err) == http.StatusGone }
func fetchMissing(err error) bool { return chatStatus(err) == http.StatusNotFound }

func chatStatus(err error) int {
	var ce *chatclient.Error
	if errors.As(err, &ce) {
		return ce.Status
	}
	return 0
}
