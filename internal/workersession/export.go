package workersession

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// isTranscript reports whether a stored entry is a session transcript:
// <project>/<id>.jsonl. Subagent transcripts and other files below a
// session's own directory are not.
func isTranscript(h *tar.Header) bool {
	return h.Typeflag == tar.TypeReg && strings.Count(h.Name, "/") == 1 && strings.HasSuffix(h.Name, ".jsonl")
}

// walk calls each for every transcript in a stored archive.
func walk(open func() (io.ReadCloser, error), each func(h *tar.Header, r io.Reader) error) error {
	rc, err := open()
	if err != nil {
		return err
	}
	defer rc.Close()
	zr, err := gzip.NewReader(rc)
	if err != nil {
		return fmt.Errorf("worker sessions: export: %w", err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("worker sessions: export: %w", err)
		}
		if isTranscript(h) {
			if err := each(h, tr); err != nil {
				return err
			}
		}
	}
}

// MaxExportTranscripts bounds the transcripts Export writes: each is a pass
// over the archive, and a session has a handful.
const MaxExportTranscripts = 1000

// Export writes the session's transcripts from a stored archive (names
// relative to projects) one after the other, oldest first by their times.
// It stops when ctx ends (the reader went away), and refuses a session
// with more than MaxExportTranscripts transcripts.
// open is called once to order the files and once per file to copy it, so
// no transcript is held in memory (a session usually has one). It returns the files written.
func Export(ctx context.Context, w io.Writer, open func() (io.ReadCloser, error)) (int, error) {
	type file struct {
		name string
		mod  time.Time
	}
	var files []file
	if err := walk(open, func(h *tar.Header, _ io.Reader) error {
		if len(files) == MaxExportTranscripts {
			return fmt.Errorf("worker sessions: export: the session has more than %d transcripts", MaxExportTranscripts)
		}
		files = append(files, file{h.Name, h.ModTime})
		return nil
	}); err != nil {
		return 0, err
	}
	slices.SortStableFunc(files, func(a, b file) int {
		if c := a.mod.Compare(b.mod); c != 0 {
			return c
		}
		return strings.Compare(a.name, b.name)
	})
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		found := false
		err := walk(open, func(h *tar.Header, r io.Reader) error {
			if h.Name != f.name || found {
				return nil
			}
			found = true
			_, err := io.Copy(w, r)
			return err
		})
		if err != nil {
			return 0, err
		}
		if !found {
			return 0, fmt.Errorf("worker sessions: export: %s is gone from the save", f.name)
		}
	}
	return len(files), nil
}
