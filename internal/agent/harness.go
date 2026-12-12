package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/stevegeek/lever/internal/wire"
)

// claudePath is the claude the harness runs: wire.AgentClaudePath; tests
// point it at a stand-in.
var claudePath = wire.AgentClaudePath

// HarnessExitPath is where the harness leaves Claude's exit status for init.
const HarnessExitPath = "/tmp/lever-harness-exit"

// transcriptDirRel is where Claude Code keeps the transcripts of a session
// run in /workspace, relative to the home.
const transcriptDirRel = ".claude/projects/-workspace"

// maxTranscriptEntries bounds the directory scan for a transcript.
const maxTranscriptEntries = 100000

// HarnessArgv is the claude command for one start: Claude Code by its
// absolute path in the image (wire.AgentClaudePath), the fixed flags, --model
// when the start file names one, --continue only when the mode is continue
// and there is a transcript (claude --continue with nothing to continue
// exits at once), and the task as one argv element.
func HarnessArgv(sf StartFile, haveTranscript bool) []string {
	argv := []string{claudePath, "--no-chrome", "--dangerously-skip-permissions"}
	if sf.Model != "" {
		argv = append(argv, "--model", sf.Model)
	}
	if sf.Mode == StartContinue && haveTranscript {
		argv = append(argv, "--continue")
	}
	if sf.Task != "" {
		argv = append(argv, sf.Task)
	}
	return argv
}

// hasTranscript reports whether home holds a transcript of a /workspace
// session: a non-empty regular *.jsonl file in transcriptDirRel. The home is
// the agent's, so the walk is confined to it and a linked directory or file
// does not count. Any doubt reads as no transcript: the worst the agent can
// do is make its own session start fresh.
func hasTranscript(home string) bool {
	r, err := os.OpenRoot(home)
	if err != nil {
		return false
	}
	defer r.Close()
	for _, d := range []string{".claude", ".claude/projects", transcriptDirRel} {
		fi, err := r.Lstat(d)
		if err != nil || !fi.IsDir() {
			return false
		}
	}
	f, err := r.Open(transcriptDirRel)
	if err != nil {
		return false
	}
	defer f.Close()
	seen := 0
	for seen < maxTranscriptEntries {
		ents, err := f.ReadDir(256)
		for _, e := range ents {
			seen++
			if !strings.HasSuffix(e.Name(), ".jsonl") || !e.Type().IsRegular() {
				continue
			}
			fi, err := r.Lstat(transcriptDirRel + "/" + e.Name())
			if err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
				return true
			}
		}
		if err != nil {
			return false
		}
	}
	return false
}

// Harness is `lever-agent harness`, the tmux pane's process: it reads the
// start file again, runs claude as its child with SIGTERM, SIGINT and SIGHUP
// passed on, writes claude's exit status to exitPath and returns it. A
// claude killed by a signal reports 128 plus the signal. A bad start file
// returns ExitBadStart, also written to exitPath.
func Harness(ctx context.Context, startPath, home, exitPath string) int {
	code := runHarness(ctx, startPath, home, os.Stderr)
	if err := writeExitStatus(exitPath, code); err != nil {
		fmt.Fprintf(os.Stderr, "lever-agent harness: %v\n", err)
	}
	return code
}

func runHarness(ctx context.Context, startPath, home string, stderr io.Writer) int {
	sf, err := LoadStartFile(startPath)
	if err != nil {
		fmt.Fprintf(stderr, "lever-agent harness: %v\n", err)
		return ExitBadStart
	}
	argv := HarnessArgv(sf, hasTranscript(home))
	guardTestExec(argv[0])
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sigs)
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(stderr, "lever-agent harness: start claude: %v\n", err)
		return 127
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case s := <-sigs:
				_ = cmd.Process.Signal(s)
			case <-ctx.Done():
				_ = cmd.Process.Signal(syscall.SIGTERM)
				<-done
				return
			case <-done:
				return
			}
		}
	}()
	err = cmd.Wait()
	close(done)
	return exitCodeOf(cmd.ProcessState, err)
}

// exitCodeOf is a finished process's status as a shell reports it.
func exitCodeOf(ps *os.ProcessState, err error) int {
	if ps == nil {
		if err != nil {
			return 127
		}
		return 0
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ps.ExitCode()
}

// writeExitStatus writes code to path. A link or file already there is
// removed first and the create is exclusive, so a planted link cannot
// redirect the write.
func writeExitStatus(path string, code int) error {
	r, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("exit status: %w", err)
	}
	defer r.Close()
	name := filepath.Base(path)
	if err := r.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("exit status: %w", err)
	}
	f, err := r.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return fmt.Errorf("exit status: %w", err)
	}
	if _, err := f.WriteString(strconv.Itoa(code) + "\n"); err != nil {
		f.Close()
		return fmt.Errorf("exit status: %w", err)
	}
	return f.Close()
}

// readExitStatus reads the harness's exit status: a number from 0 to 255 in
// a small regular file. Anything else, or no file, is ExitNoStatus.
func readExitStatus(path string) int {
	r, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return ExitNoStatus
	}
	defer r.Close()
	b, err := readConfined(r, filepath.Base(path), 16)
	if err != nil {
		return ExitNoStatus
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n < 0 || n > 255 {
		return ExitNoStatus
	}
	return n
}

// removeExitStatus removes a stale exit-status file (or a link there).
func removeExitStatus(path string) error {
	r, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer r.Close()
	if err := r.Remove(filepath.Base(path)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
