package broker

// The files an agent of this instance receives. Each file of a message is
// fetched before the message is delivered, away from every queue: a message
// whose files are on their way holds up no other, so one sent after it may
// arrive first. A file that is refused or cannot be fetched never stops the
// message: the delivered text says which file and why.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatfiles"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/sentledger"
)

const (
	// fileFetchTime bounds the files of one message, the wait for a turn
	// included: past it the message goes without the rest.
	fileFetchTime = 5 * time.Minute
	// fileFetches is how many messages' files are fetched at once. A client
	// of a central server moves two files at a time: the other is left to
	// this instance's posts and its page.
	fileFetches = 1
	// fileDiskFree is the disk space received files leave.
	fileDiskFree = 2 << 30
	// fileSweepEvery is how often old received files are looked for.
	fileSweepEvery = 6 * time.Hour
)

// fileTurns is whose turn it is to fetch: fileFetches in all, one a sender.
type fileTurns struct {
	mu   sync.Mutex
	all  chan struct{}
	from map[string]chan struct{}
}

// take waits for sender's turn, or false when ctx ends first.
func (t *fileTurns) take(ctx context.Context, sender string) (release func(), ok bool) {
	t.mu.Lock()
	if t.all == nil {
		t.all, t.from = make(chan struct{}, fileFetches), map[string]chan struct{}{}
	}
	if len(t.from) > 1024 {
		// Bounded: a sender whose turn is under way may get a second one.
		t.from = map[string]chan struct{}{}
	}
	own := t.from[sender]
	if own == nil {
		own = make(chan struct{}, 1)
		t.from[sender] = own
	}
	all := t.all
	t.mu.Unlock()
	select {
	case own <- struct{}{}:
	case <-ctx.Done():
		return nil, false
	}
	select {
	case all <- struct{}{}:
	case <-ctx.Done():
		<-own
		return nil, false
	}
	return func() { <-all; <-own }, true
}

// receiveFiles puts the files of a message in slug's workspace, as far as
// this instance takes them, and says of each where it lies or why it is not
// there. sender is who the day's bytes count for: a party of this instance,
// or another instance as a whole.
func (b *Broker) receiveFiles(ctx context.Context, slug, sender, roomID, msgID string, files []msgstore.File) []sentledger.PostFile {
	ctx, cancel := context.WithTimeout(ctx, fileFetchTime)
	defer cancel()
	names := make([]string, len(files))
	out := make([]sentledger.PostFile, len(files))
	for i, f := range files {
		names[i] = f.Name
		out[i] = sentledger.PostFile{Name: f.Name, Size: f.Size, SHA256: f.SHA256}
	}
	names = chatfiles.Unique(names)
	var release func()
	for i, f := range files {
		_, why := b.takesFile(f)
		if why == "" && release == nil {
			var ok bool
			if release, ok = b.fileTurns.take(ctx, sender); !ok {
				why = "it could not be fetched in time"
			} else {
				defer release()
			}
		}
		if why == "" {
			out[i].Path, why = b.receiveFile(ctx, slug, sender, roomID, msgID, names[i], f)
		}
		out[i].Why = why
	}
	return out
}

// fileSender is who the files of a message from the local party string or
// remote kind from count for: another instance is one sender, whoever of it
// wrote the message.
func fileSender(from string) string {
	if inst, _, ok := sentledger.ParseRemoteKind(from); ok {
		return sentledger.KindRemotePrefix + inst
	}
	if inst, _, _, ok := sentledger.ParseRemotePersonKind(from); ok {
		return sentledger.KindRemotePrefix + inst
	}
	return from
}

// receiveFile is one file of receiveFiles: its path in the agent's
// container, or why there is none.
func (b *Broker) receiveFile(ctx context.Context, slug, sender, roomID, msgID, name string, f msgstore.File) (path, why string) {
	fail := func(why string, err error) (string, string) {
		if err != nil {
			b.audit("files", slug, "error", "receive a file of "+msgID+": "+err.Error())
		}
		return "", why
	}
	ws, err := b.agentWorkspace(slug)
	if err != nil {
		return fail("lever has no workspace for you", err)
	}
	if free, err := freeBytes(b.files.Tree); err != nil || free < fileDiskFree+uint64(f.Size) {
		return fail("the disk is nearly full", err)
	}
	if !b.fileRecv.take(slug+"\x00"+sender, b.now(), int(f.Size), 0, fileRecvBytesPerDay) {
		return fail("this sender's files for you are at their limit for today", nil)
	}
	data, err := b.fetchFile(ctx, roomID, msgID, f)
	switch {
	case errors.Is(err, errNotTheFile):
		return fail("what the chat server sent is not the file the sender signed", err)
	case fetchGone(err):
		return fail("the chat server no longer keeps it", err)
	case fetchMissing(err):
		return fail("the chat server does not have it", err)
	case err != nil:
		return fail("it could not be fetched", err)
	}
	defer data.Close()
	rel, err := chatfiles.Store(b.files.Tree, chatfiles.InDir(ws, msgID), name, data, f.SHA256, f.Size)
	if err != nil {
		return fail("it could not be put in your workspace", err)
	}
	b.audit("files", slug, "allow", "received a file of "+msgID, "size", f.Size)
	return chatfiles.ContainerPath(ws, rel), ""
}

// The lines lever writes for the files of a delivered message, before the
// sender's text; webText drops them from a web post's verified text. Names
// are chatfiles.SanitizeName's, so nothing in them can close a line or a
// quote, and the text itself cannot hold such a line (neutraliseMarkers).
const (
	fileLinePrefix   = "[lever: file "
	noTextLinePrefix = "[lever: the message has no text"
)

func fileLines(files []sentledger.PostFile, text string) string {
	if len(files) == 0 {
		return ""
	}
	var s strings.Builder
	for i, f := range files {
		fmt.Fprintf(&s, "%s%d of %d, %q (%d bytes)", fileLinePrefix, i+1, len(files), f.Name, f.Size)
		if f.Path != "" {
			fmt.Fprintf(&s, ": %s]\n", f.Path)
		} else {
			fmt.Fprintf(&s, " was not received: %s]\n", f.Why)
		}
	}
	if text == "" {
		s.WriteString(noTextLinePrefix + ", only files]\n")
	}
	return s.String()
}

// fileWait is the files of one message on their way to one agent. ready and
// files are guarded by the lock of the queue that holds it.
type fileWait struct {
	ready bool
	files []sentledger.PostFile
}

// queuedFiles is the files of messages in the disk queue whose agent runs,
// by queue id.
type queuedFiles struct {
	mu    sync.Mutex
	waits map[string]*fileWait
}

// queuedFilesReady answers m's files once they are here. The first call for a message
// starts fetching them, and has the queue delivered again when that ended.
func (b *Broker) queuedFilesReady(m queuedMsg) ([]sentledger.PostFile, bool) {
	if m.Room == nil || len(m.Room.Files) == 0 {
		return nil, true
	}
	q := &b.queuedFiles
	q.mu.Lock()
	defer q.mu.Unlock()
	if w := q.waits[m.ID]; w != nil {
		return w.files, w.ready
	}
	if q.waits == nil {
		q.waits = map[string]*fileWait{}
	}
	w := &fileWait{}
	q.waits[m.ID] = w
	b.queueJobs.Add(1)
	go func() {
		defer b.queueJobs.Done()
		files := b.receiveFiles(b.background(), m.Slug, fileSender(m.Room.From), m.Room.Room, m.Room.MsgID, m.Room.Files)
		q.mu.Lock()
		w.files, w.ready = files, true
		q.mu.Unlock()
		ctx, cancel := context.WithTimeout(b.background(), queueWakeTimeout)
		defer cancel()
		b.deliverWhenFree(ctx, m.Slug, true)
	}()
	return nil, false
}

// forget drops what queuedFilesReady keeps of a message that left the queue.
func (q *queuedFiles) forget(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.waits, id)
}

// runFileSweep removes received files older than chatfiles.Keep from every
// agent's workspace, now and every fileSweepEvery.
func (b *Broker) runFileSweep() {
	defer b.recJob.Done()
	t := time.NewTicker(fileSweepEvery)
	defer t.Stop()
	for {
		b.sweepFiles()
		select {
		case <-b.recStop:
			return
		case <-b.background().Done():
			return
		case <-t.C:
		}
	}
}

func (b *Broker) sweepFiles() {
	var slugs []string
	for slug := range b.files.Workspaces {
		slugs = append(slugs, slug)
	}
	for _, rec := range b.workers.recordList() {
		if rec.State == AgentActive {
			slugs = append(slugs, rec.Name)
		}
	}
	for _, slug := range slugs {
		ws, err := b.agentWorkspace(slug)
		n := 0
		if err == nil {
			n, err = chatfiles.Sweep(b.files.Tree, ws, b.now().Add(-chatfiles.Keep))
		}
		if err != nil {
			b.audit("files", slug, "error", "removing old received files: "+err.Error())
		} else if n > 0 {
			b.audit("files", slug, "allow", "removed the received files of old messages", "messages", n)
		}
	}
}
