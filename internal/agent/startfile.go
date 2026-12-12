package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"
)

// DefaultStartPath is where the host stages start.json: its read-only start
// directory, mounted at /run/lever. LEVER_START names it in the container.
const DefaultStartPath = "/run/lever/start.json"

// Start modes. A fresh start runs Claude with no --continue; a continued one
// adds --continue when there is a transcript to continue.
const (
	StartFresh    = "fresh"
	StartContinue = "continue"
)

// Caps on start.json and what it carries. MaxTaskBytes is one argv element:
// Linux allows 128 KiB for one argument (MAX_ARG_STRLEN), and the task goes
// to claude as exactly that.
const (
	maxStartFileBytes   = 1 << 20
	MaxTaskBytes        = 96 * 1024
	maxInstructionBytes = 512 * 1024
)

// StartFile is start.json, written by the host before every start
// (internal/podmanrt keeps its own copy of the shape, since this package is
// in-jail code and podmanrt is host code).
type StartFile struct {
	V            int    `json:"v"`
	Mode         string `json:"mode"`
	Task         string `json:"task,omitempty"`
	Model        string `json:"model,omitempty"`
	Instructions string `json:"instructions,omitempty"`
}

// modelRE is a value for claude --model: a name or an id, never flag-shaped
// and with no space or control character.
var modelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@\[\]-]{0,127}$`)

// LoadStartFile reads start.json: through an os.Root two levels up (the
// start directory is a mount the agent cannot replace, but nothing here
// relies on it), refusing a link or a non-regular file, at most 1 MiB,
// strict JSON (no unknown field, no trailing data). Every value is checked:
// an invalid file is an error, and init never guesses a mode.
func LoadStartFile(path string) (StartFile, error) {
	root, rel := splitAbove(path, 2)
	r, err := os.OpenRoot(root)
	if err != nil {
		return StartFile{}, fmt.Errorf("start file: %w", err)
	}
	defer r.Close()
	b, err := readConfined(r, rel, maxStartFileBytes)
	if err != nil {
		return StartFile{}, fmt.Errorf("start file %s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var sf StartFile
	if err := dec.Decode(&sf); err != nil {
		return StartFile{}, fmt.Errorf("start file %s: %w", path, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return StartFile{}, fmt.Errorf("start file %s: trailing data after the object", path)
	}
	if err := sf.check(); err != nil {
		return StartFile{}, fmt.Errorf("start file %s: %w", path, err)
	}
	return sf, nil
}

func (sf StartFile) check() error {
	if sf.V != 1 {
		return fmt.Errorf("version %d, want 1", sf.V)
	}
	if sf.Mode != StartFresh && sf.Mode != StartContinue {
		return fmt.Errorf("mode %q is neither %q nor %q", sf.Mode, StartFresh, StartContinue)
	}
	if sf.Model != "" && !modelRE.MatchString(sf.Model) {
		return fmt.Errorf("invalid model %q", sf.Model)
	}
	if len(sf.Task) > MaxTaskBytes {
		return fmt.Errorf("task is %d bytes, over %d", len(sf.Task), MaxTaskBytes)
	}
	if strings.ContainsRune(sf.Task, 0) || !utf8.ValidString(sf.Task) {
		return errors.New("task holds a NUL or is not UTF-8")
	}
	if taskFlagShaped(sf.Task) {
		return errors.New("task is flag-shaped")
	}
	if len(sf.Instructions) > maxInstructionBytes {
		return fmt.Errorf("instructions are %d bytes, over %d", len(sf.Instructions), maxInstructionBytes)
	}
	if !utf8.ValidString(sf.Instructions) {
		return errors.New("instructions are not UTF-8")
	}
	return nil
}

// taskFlagShaped is agentrt's flagShaped rule, repeated here as the second
// layer (the host refuses such a task first): a first token of dashes and a
// letter, or a task of dashes alone, would bind as a claude flag.
func taskFlagShaped(task string) bool {
	tok, _, _ := strings.Cut(task, " ")
	if tok == "" || tok[0] != '-' {
		return false
	}
	rest := strings.TrimLeft(tok, "-")
	if rest == "" {
		return tok == task
	}
	c := rest[0]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// errTooLarge marks a file over its read cap.
var errTooLarge = errors.New("file is over its size cap")

// readConfined reads rel inside r: a link or a non-regular file at rel or at
// its directory is refused (checkedFile), the open does not follow a final
// link and does not block on a FIFO swapped in after the check, the opened
// file must be regular, and more than max bytes is errTooLarge. An absent
// file reports fs.ErrNotExist.
func readConfined(r *os.Root, rel string, max int64) ([]byte, error) {
	if err := checkedFile(r, rel); err != nil {
		return nil, err
	}
	f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", errRefusedPath, rel)
	}
	if fi.Size() > max {
		return nil, fmt.Errorf("%w: %s is %d bytes, over %d", errTooLarge, rel, fi.Size(), max)
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%w: %s is over %d bytes", errTooLarge, rel, max)
	}
	return b, nil
}

// writeConfined replaces rel inside r with b, mode perm: written to a
// sibling temporary file (any link or file there is removed first, and the
// create is exclusive and does not follow a link), then renamed over rel.
// rel itself must not be a link or a non-regular file.
func writeConfined(r *os.Root, rel string, b []byte, perm os.FileMode) error {
	if err := checkedFile(r, rel); err != nil {
		return err
	}
	tmp := rel + ".lever-tmp"
	if err := r.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		_ = r.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = r.Remove(tmp)
		return err
	}
	if err := r.Rename(tmp, rel); err != nil {
		_ = r.Remove(tmp)
		return err
	}
	return nil
}
