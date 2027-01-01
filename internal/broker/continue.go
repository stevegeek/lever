package broker

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/convbackup"
)

// `lever agent restore --continue`: the new agent's claude goes on with the
// old conversation. The old agent wrote the transcript, so lever takes one
// regular file out of the conversation archive, by its exact name, and puts
// nothing else in the new home: no settings, no hooks, no other session.

// continueMaxBytes bounds the transcript a restore continues.
const continueMaxBytes = 256 << 20

// oldTranscript is the transcript to continue: its name in the archive.
type oldTranscript struct {
	name string
	size int64
	time time.Time
}

// openTar reads the gzip tar src within the conversation limits.
func openTar(ctx context.Context, src io.Reader) (*tar.Reader, error) {
	zr, err := gzip.NewReader(src)
	if err != nil {
		return nil, err
	}
	return tar.NewReader(&seedReader{ctx: ctx, r: zr, left: 2 * convbackup.DefaultLimits.MaxTotal}), nil
}

// findTranscript is the newest transcript of a /workspace session in src
// that claude can continue; an empty name: none.
func findTranscript(ctx context.Context, src io.Reader) (oldTranscript, error) {
	var out oldTranscript
	tr, err := openTar(ctx, src)
	if err != nil {
		return out, err
	}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		file, ok := strings.CutPrefix(h.Name, convbackup.WorkspaceProject+"/")
		if !ok || h.Typeflag != tar.TypeReg || !convbackup.IsTranscriptName(file) ||
			(out.name != "" && !h.ModTime.After(out.time)) || !convbackup.HasConversation(tr) {
			continue
		}
		out = oldTranscript{name: h.Name, size: h.Size, time: h.ModTime}
	}
}

// transcriptTar is a gzip tar of want alone, read from src as it is asked
// for. Closing it closes src.
func transcriptTar(ctx context.Context, src io.ReadCloser, want oldTranscript) io.ReadCloser {
	pr, pw := io.Pipe()
	go func() {
		defer src.Close()
		pw.CloseWithError(writeTranscriptTar(ctx, pw, src, want))
	}()
	return pr
}

func writeTranscriptTar(ctx context.Context, dst io.Writer, src io.Reader, want oldTranscript) error {
	tr, err := openTar(ctx, src)
	if err != nil {
		return err
	}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return errors.New("the transcript is no longer in the archive")
		}
		if err != nil {
			return err
		}
		if h.Name != want.name {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size != want.size {
			return errors.New("the transcript changed in the archive")
		}
		zw := gzip.NewWriter(dst)
		tw := tar.NewWriter(zw)
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: convbackup.WorkspaceProject + "/", Mode: 0o700, ModTime: h.ModTime}); err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: h.Name, Mode: 0o600, Size: h.Size, ModTime: h.ModTime}); err != nil {
			return err
		}
		if _, err := io.CopyN(tw, tr, h.Size); err != nil {
			return err
		}
		return errors.Join(tw.Close(), zw.Close())
	}
}
