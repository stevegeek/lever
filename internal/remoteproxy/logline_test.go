package remoteproxy

import (
	"bytes"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/logging"
)

var logLineRE = regexp.MustCompile(`^time=\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z level=WARN msg=.* component=remote-proxy( |$)`)

// captureLog installs the remote-proxy logger as `lever remote serve` does.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	prev, w, flags := slog.Default(), log.Writer(), log.Flags()
	t.Cleanup(func() {
		slog.SetDefault(prev)
		// Restoring slog's default alone leaves the log package writing to
		// the replaced handler.
		log.SetOutput(w)
		log.SetFlags(flags)
	})
	var b bytes.Buffer
	slog.SetDefault(logging.New(&b, "remote-proxy"))
	return &b
}

func TestAuditWriteFailureIsAWarnLine(t *testing.T) {
	buf := captureLog(t)
	write, closer, err := OpenAudit(filepath.Join(t.TempDir(), "remote-audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	_ = closer.Close()
	write(AuditLine{})
	line := strings.TrimSpace(buf.String())
	if !logLineRE.MatchString(line) || !strings.Contains(line, `msg="remote audit line not written"`) || !strings.Contains(line, os.ErrClosed.Error()) {
		t.Fatalf("line: %q", line)
	}
}
