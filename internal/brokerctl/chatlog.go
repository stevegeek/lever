package brokerctl

import (
	"os"
	"sync"
	"syscall"
)

// chatLogMax bounds the chat server child's log (state.ChatLog): at this
// size the file moves to <log>.1, replacing the one there, and a new one is
// started. At most twice this is kept.
const chatLogMax = 4 << 20

// boundedLog is the child's standard output and error. The child writes to
// a pipe; its supervisor copies that here, so the child holds no descriptor
// of a file it could truncate or fill. A write never fails: a log that
// cannot be written must not stop the child.
type boundedLog struct {
	mu   sync.Mutex
	path string
	max  int64
	f    *os.File
	size int64
}

func newBoundedLog(path string) *boundedLog { return &boundedLog{path: path, max: chatLogMax} }

func (l *boundedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil && l.size+int64(len(p)) > l.max {
		l.rotate()
	}
	if l.f == nil {
		l.open()
		if l.f == nil {
			return len(p), nil
		}
	}
	n, _ := l.f.Write(p)
	l.size += int64(n)
	return len(p), nil
}

// open opens the log for appending, moving it aside first when it is
// already at its limit.
func (l *boundedLog) open() {
	if fi, err := os.Lstat(l.path); err == nil && fi.Size() >= l.max {
		_ = os.Rename(l.path, l.path+".1")
	}
	// Never through a link: the log is a plain file of the state directory.
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return
	}
	l.f, l.size = f, fi.Size()
}

func (l *boundedLog) rotate() {
	_ = l.f.Close()
	l.f = nil
	_ = os.Rename(l.path, l.path+".1")
}

// Close closes the file; a later Write opens it again.
func (l *boundedLog) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
	}
}
