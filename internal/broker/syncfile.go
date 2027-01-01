package broker

import (
	"os"

	"github.com/stevegeek/lever/v2/internal/hostledger"
)

// The file helpers the operator record (sharedseen.go) writes with.

// cmpErr is a, or b when a is nil: the first error of several.
func cmpErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

// appendBookLine appends line to the file at path, which must exist, and
// syncs it.
func appendBookLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|hostledger.ONoFollow, 0)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(line); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// writeBookFile replaces path with data: a new 0600 file in dir, synced,
// then renamed over path, then dir synced.
func writeBookFile(dir, path string, data []byte) error {
	f, err := os.CreateTemp(dir, ".book-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
