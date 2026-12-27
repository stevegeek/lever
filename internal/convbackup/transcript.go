package convbackup

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
)

// WorkspaceProject is the folder of .claude/projects where Claude Code keeps
// the transcripts of a session run in /workspace.
const WorkspaceProject = "-workspace"

// What `lever-agent harness` asks of a transcript before it runs claude
// --continue (internal/agent, in-jail code, which keeps the original; a test
// there compares the two). Without it the agent would start afresh.

var transcriptNameRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.jsonl$`)

// IsTranscriptName reports whether name is a session id and ".jsonl", as
// claude names a session's transcript.
func IsTranscriptName(name string) bool { return transcriptNameRE.MatchString(name) }

const (
	maxTranscriptScan = 4 << 20
	maxTranscriptLine = 1 << 20
)

// HasConversation reports whether the JSON lines in rd hold a message claude
// --continue can resume, within the first maxTranscriptScan bytes and in a
// line of at most maxTranscriptLine.
func HasConversation(rd io.Reader) bool {
	lr := &io.LimitedReader{R: rd, N: maxTranscriptScan}
	br := bufio.NewReaderSize(lr, 64<<10)
	var line []byte
	long := false
	for {
		chunk, err := br.ReadSlice('\n')
		if !long && len(line)+len(chunk) <= maxTranscriptLine {
			line = append(line, chunk...)
		} else {
			line, long = line[:0], true
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		// A last line the cap cut short does not count.
		cut := err != nil && lr.N == 0 && !bytes.HasSuffix(line, []byte("\n"))
		if !long && !cut && conversationLine(line) {
			return true
		}
		line, long = line[:0], false
		if err != nil {
			return false
		}
	}
}

// conversationLine reports whether line is a user or assistant message with
// a uuid, not a subagent's. Keys match in exact case.
func conversationLine(line []byte) bool {
	var m, msg map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimSpace(line), &m) != nil {
		return false
	}
	var typ, uuid string
	if json.Unmarshal(m["type"], &typ) != nil || (typ != "user" && typ != "assistant") ||
		json.Unmarshal(m["uuid"], &uuid) != nil || uuid == "" {
		return false
	}
	if sc, ok := m["isSidechain"]; ok {
		var side bool
		if json.Unmarshal(sc, &side) != nil || side {
			return false
		}
	}
	if json.Unmarshal(m["message"], &msg) != nil {
		return false
	}
	_, role := msg["role"]
	_, content := msg["content"]
	return role || content
}
