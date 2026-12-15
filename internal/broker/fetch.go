package broker

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
	"syscall"
	"time"
)

// Fetch: a spawned agent's results, read by the host, so the caller (the
// operator, or an ssh key for the agents it spawned) needs no credential of
// the agent's and the agent pushes nothing. The results are the workspace's
// ResultsDir: of an active agent, read through the handle on the directory
// spawn created; of a destroyed one, from its workspace archive. Only
// directories and regular files are sent, never a link, and the whole is
// bounded, so an agent can make a fetch fail but never make it read
// anything outside its own results or run long.

// PathOperatorAgentFetch is `lever agent fetch` and remote-verb `fetch` on
// the operator socket. The answer is a tar stream (application/x-tar).
const PathOperatorAgentFetch = "/operator/agent/fetch"

// ResultsDir is where an agent leaves its results, workspace-relative, and
// ResultsReport the report in it that list --json looks for.
const (
	ResultsDir    = "results"
	ResultsReport = "results/report.json"
)

// Fetch limits (variables for tests).
var (
	fetchMaxBytes   int64 = 64 << 20
	fetchMaxEntries       = 10000
	fetchMaxDepth         = 16
	fetchTimeout          = 5 * time.Minute
)

// FetchRequest is the body of PathOperatorAgentFetch.
type FetchRequest struct {
	Name string `json:"name"`
	By   string `json:"by,omitempty"`
}

var errFetchLimits = errors.New("the results are past the fetch limits (64 MiB, 10,000 entries, 16 levels)")

// fetchEntry is one entry to send: rel is ResultsDir-relative-to-workspace.
type fetchEntry struct {
	rel  string
	dir  bool
	size int64
	mode fs.FileMode
	mod  time.Time
}

func (b *Broker) handleOperatorAgentFetch(w http.ResponseWriter, r *http.Request) {
	var req FetchRequest
	if err := decodeStrict(w, r, smallBodyLimit, &req); err != nil {
		b.audit("agent", operatorActor, "deny", "fetch: bad body")
		refuse(w, ReasonBadRequest, "bad request: "+firstLineOf(err.Error()), http.StatusBadRequest)
		return
	}
	if !b.checkBy(w, "fetch", req.By) {
		return
	}
	actor := cmp.Or(req.By, operatorActor)
	verb := "fetch " + boundedLogin(req.Name)
	if req.By != "" {
		// A fetch reads a workspace or decompresses an archive whole.
		if ok, wait := b.fetchCheckRate().take(actor, time.Now()); !ok {
			b.audit("agent", actor, "deny", verb+": rate limited")
			refuse(w, ReasonRateLimited, fmt.Sprintf("rate limited: try again in %ds", int(wait.Seconds())+1), http.StatusTooManyRequests)
			return
		}
	}
	rec, ok := b.workers.record(req.Name)
	if !ok || rec.State == AgentSpawning || (req.By != "" && rec.CreatedBy != req.By) {
		b.audit("agent", actor, "deny", verb+": not a spawned agent of the caller's")
		refuse(w, ReasonNotSpawned, "no spawned agent "+boundedLogin(req.Name)+" of yours", http.StatusNotFound)
		return
	}
	// A command run's output comes first, under RunOutputFile, and is sent
	// whatever its results/ holds.
	var run *runOutputPart
	if rec.IsCommand() {
		if rec.State == AgentDestroying {
			// Its output is moving from the guest to its archive.
			b.audit("agent", actor, "deny", verb+": being destroyed")
			refuse(w, ReasonBusy, "busy: "+rec.Name+" is being destroyed; fetch it once it is destroyed", http.StatusServiceUnavailable)
			return
		}
		var out []byte
		var err error
		if rec.State == AgentDestroyed {
			out, err = b.archivedRunOutput(rec)
		} else {
			// Settled first, so the output of a run that ended reads as
			// ended; one still unsettled reads as its output so far.
			_, _ = b.settleRun(r.Context(), rec.Name)
			out, err = b.runOutput(r.Context(), rec.Name)
		}
		if err != nil {
			b.audit("agent", actor, "error", verb+": output: "+err.Error())
			refuse(w, ReasonRuntimeError, "the run's output could not be read", http.StatusBadGateway)
			return
		}
		run = &runOutputPart{out: out, at: b.now()}
	}
	if rec.State == AgentDestroyed {
		b.fetchFromArchive(w, actor, verb, rec, run)
		return
	}
	b.fetchFromWorkspace(w, actor, verb, rec, run)
}

// runOutputPart is a command run's part of its fetch: its output (nil when
// none was kept), and why its results/ was not sent, when it was not. It is
// counted apart from the results' limits.
type runOutputPart struct {
	out           []byte
	resultsUnsent string
	at            time.Time
}

// Notes a command run's fetch adds under lever-run/ in place of what it
// could not send.
const (
	RunOutputNotKept     = "lever-run/output-not-kept"
	RunResultsNotSent    = "lever-run/results-not-sent"
	runOutputNotKeptText = "lever: no output of this run was found (it had not started yet, never started, or its output was not kept)\n"
)

// write puts the lever-run/ entries into tw.
func (p *runOutputPart) write(tw *tar.Writer) error {
	dir := path.Dir(RunOutputFile)
	if err := writeFetchEntry(tw, fetchEntry{rel: dir, dir: true, mode: 0o755, mod: p.at}, nil); err != nil {
		return err
	}
	file := func(rel string, b []byte) error {
		return writeFetchEntry(tw, fetchEntry{rel: rel, size: int64(len(b)), mode: 0o644, mod: p.at},
			func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil })
	}
	if p.out == nil {
		if err := file(RunOutputNotKept, []byte(runOutputNotKeptText)); err != nil {
			return err
		}
	} else if err := file(RunOutputFile, p.out); err != nil {
		return err
	}
	if p.resultsUnsent != "" {
		return file(RunResultsNotSent, []byte("lever: "+ResultsDir+"/ was not sent: "+p.resultsUnsent+"\n"))
	}
	return nil
}

// unsent records on a command run's part why its results are not sent, and
// reports whether it did; an agent's fetch is refused instead.
func (p *runOutputPart) unsent(err error) bool {
	if p == nil {
		return false
	}
	p.resultsUnsent = "they could not be read"
	if errors.Is(err, errFetchLimits) {
		p.resultsUnsent = "they are past the fetch limits (64 MiB, 10,000 entries, 16 levels)"
	}
	return true
}

// sendRunOnly sends a command run's part and no results.
func (b *Broker) sendRunOnly(w http.ResponseWriter, actor, verb string, run *runOutputPart) {
	w.Header().Set("Content-Type", "application/x-tar")
	tw := tar.NewWriter(w)
	if err := run.write(tw); err != nil {
		abortFetch(b, actor, verb, err)
	}
	if err := tw.Close(); err != nil {
		abortFetch(b, actor, verb, err)
	}
	line := verb + ": the run's output only"
	if run.resultsUnsent != "" {
		line += " (results: " + run.resultsUnsent + ")"
	}
	b.audit("agent", actor, "allow", line)
}

// fetchFromWorkspace sends an active agent's results, walked twice: once to
// check the limits before a byte is sent, once to send exactly the sizes
// the first walk saw.
func (b *Broker) fetchFromWorkspace(w http.ResponseWriter, actor, verb string, rec AgentRecord, run *runOutputPart) {
	parent, dir, err := b.openAgentDir(rec)
	if err != nil {
		b.audit("agent", actor, "error", verb+": workspace: "+err.Error())
		if run != nil {
			run.resultsUnsent = "the workspace could not be opened safely"
			b.sendRunOnly(w, actor, verb, run)
			return
		}
		refuse(w, ReasonWorkspaceUnsafe, "the agent's workspace could not be opened safely", http.StatusConflict)
		return
	}
	defer parent.Close()
	defer dir.Close()
	var entries []fetchEntry
	var total int64
	seen := 0 // every name read, sent or skipped, against fetchMaxEntries
	deadline := time.Now().Add(fetchTimeout)
	var walk func(rel string, depth int) error
	walk = func(rel string, depth int) error {
		if depth > fetchMaxDepth || time.Now().After(deadline) {
			return errFetchLimits
		}
		if seen++; seen > fetchMaxEntries {
			return errFetchLimits
		}
		fi, err := dir.Lstat(rel)
		if err != nil {
			return err
		}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0, !fi.IsDir() && !fi.Mode().IsRegular():
			return nil // a link or a device is not a result: skipped, but counted
		case fi.Mode().IsRegular():
			total += fi.Size()
			entries = append(entries, fetchEntry{rel: rel, size: fi.Size(), mode: fi.Mode().Perm(), mod: fi.ModTime()})
		default:
			entries = append(entries, fetchEntry{rel: rel, dir: true, mode: fi.Mode().Perm(), mod: fi.ModTime()})
			// Never through a link, never blocking, and the directory
			// Lstat saw: an agent swapping it meanwhile fails the fetch.
			f, err := dir.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
			if err != nil {
				return err
			}
			st, err := f.Stat()
			if err != nil || !st.IsDir() || !os.SameFile(st, fi) {
				f.Close()
				return fmt.Errorf("%s changed while it was read", rel)
			}
			// One more than may still fit, never 0 or less (which reads
			// every name).
			room := fetchMaxEntries - seen + 1
			if room < 1 {
				f.Close()
				return errFetchLimits
			}
			names, err := f.Readdirnames(room)
			f.Close()
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			if seen+len(names) > fetchMaxEntries {
				return errFetchLimits
			}
			for _, n := range names {
				if err := walk(path.Join(rel, n), depth+1); err != nil {
					return err
				}
			}
		}
		if total > fetchMaxBytes {
			return errFetchLimits
		}
		return nil
	}
	if fi, err := dir.Lstat(ResultsDir); err != nil || !fi.IsDir() {
		if run != nil {
			b.sendRunOnly(w, actor, verb, run)
			return
		}
		b.audit("agent", actor, "deny", verb+": no results directory")
		refuse(w, ReasonNoResults, rec.Name+" has no "+ResultsDir+"/ directory", http.StatusNotFound)
		return
	}
	if err := walk(ResultsDir, 0); err != nil {
		if run.unsent(err) {
			b.audit("agent", actor, "deny", verb+": results: "+err.Error())
			b.sendRunOnly(w, actor, verb, run)
			return
		}
		b.fetchRefusal(w, actor, verb, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-tar")
	tw := tar.NewWriter(w)
	if run != nil {
		if err := run.write(tw); err != nil {
			abortFetch(b, actor, verb, err)
		}
	}
	for _, e := range entries {
		if time.Now().After(deadline) {
			abortFetch(b, actor, verb, errors.New("past the fetch time limit"))
		}
		if err := writeFetchEntry(tw, e, func() (io.ReadCloser, error) { return openRegularIn(dir, e.rel) }); err != nil {
			abortFetch(b, actor, verb, fmt.Errorf("%s: %w", e.rel, err))
		}
	}
	if err := tw.Close(); err != nil {
		abortFetch(b, actor, verb, err)
	}
	b.audit("agent", actor, "allow", fmt.Sprintf("%s: %d entries, %d bytes", verb, len(entries), total))
}

// openRegularIn opens rel under dir as a regular file, never through a link
// at its leaf (os.Root keeps it inside dir).
func openRegularIn(dir *os.Root, rel string) (io.ReadCloser, error) {
	fi, err := dir.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is no longer a regular file", rel)
	}
	// Non-blocking, so a file swapped for a FIFO cannot hold the open.
	f, err := dir.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || !os.SameFile(st, fi) {
		f.Close()
		return nil, fmt.Errorf("%s changed while it was opened", rel)
	}
	return f, nil
}

// writeFetchEntry writes e, with exactly e.size bytes for a file: one that
// shrank fails the stream, one that grew is cut at the size checked.
func writeFetchEntry(tw *tar.Writer, e fetchEntry, open func() (io.ReadCloser, error)) error {
	// Whole seconds: sub-second times would cost every entry a PAX record
	// (remoteFetchMax counts headers at their plain size).
	h := &tar.Header{Name: e.rel, Mode: int64(e.mode), ModTime: e.mod.Truncate(time.Second)}
	if e.dir {
		h.Typeflag, h.Name = tar.TypeDir, e.rel+"/"
		return tw.WriteHeader(h)
	}
	h.Typeflag, h.Size = tar.TypeReg, e.size
	f, err := open()
	if err != nil {
		return err
	}
	defer f.Close()
	if err := tw.WriteHeader(h); err != nil {
		return err
	}
	_, err = io.CopyN(tw, f, e.size)
	return err
}

// fetchFromArchive sends a destroyed agent's results from its workspace
// archive: the entries under ResultsDir, directories and regular files
// only, within the same limits.
func (b *Broker) fetchFromArchive(w http.ResponseWriter, actor, verb string, rec AgentRecord, run *runOutputPart) {
	parts, err := b.partsOf(rec)
	if err != nil {
		b.audit("agent", actor, "error", verb+": archive: "+err.Error())
		if run != nil {
			run.resultsUnsent = "the workspace archive could not be read"
			b.sendRunOnly(w, actor, verb, run)
			return
		}
		refuse(w, ReasonArchiveRefused, "the archive of "+rec.Name+" could not be read", http.StatusConflict)
		return
	}
	if parts.workspace == nil {
		if run != nil {
			b.sendRunOnly(w, actor, verb, run)
			return
		}
		refuse(w, ReasonNoArchive, rec.Name+" left no workspace archive", http.StatusNotFound)
		return
	}
	// First pass: the limits, and whether there are any results at all.
	n, total, err := scanArchiveResults(parts.workspace, nil)
	if err != nil {
		if run.unsent(err) {
			b.audit("agent", actor, "deny", verb+": archived results: "+err.Error())
			b.sendRunOnly(w, actor, verb, run)
			return
		}
		b.fetchRefusal(w, actor, verb, err)
		return
	}
	if n == 0 {
		if run != nil {
			b.sendRunOnly(w, actor, verb, run)
			return
		}
		refuse(w, ReasonNoResults, rec.Name+"'s archive holds no "+ResultsDir+"/ directory", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/x-tar")
	tw := tar.NewWriter(w)
	if run != nil {
		if err := run.write(tw); err != nil {
			abortFetch(b, actor, verb, err)
		}
	}
	if _, _, err := scanArchiveResults(parts.workspace, tw); err != nil {
		abortFetch(b, actor, verb, err)
	}
	if err := tw.Close(); err != nil {
		abortFetch(b, actor, verb, err)
	}
	b.audit("agent", actor, "allow", fmt.Sprintf("%s (archive): %d entries, %d bytes", verb, n, total))
}

// scanArchiveResults reads src's tar.gz and counts the results entries,
// writing them to tw when it is not nil.
func scanArchiveResults(src *archiveSource, tw *tar.Writer) (n int, total int64, err error) {
	rc, err := src.open()
	if err != nil {
		return 0, 0, err
	}
	defer rc.Close()
	gz, err := gzip.NewReader(rc)
	if err != nil {
		return 0, 0, err
	}
	defer gz.Close()
	deadline := time.Now().Add(fetchTimeout)
	// The deadline holds inside tr.Next too, which reads through the
	// skipped entries' data.
	tr := tar.NewReader(deadlineReader{r: gz, deadline: deadline})
	for {
		if time.Now().After(deadline) {
			return n, total, errFetchLimits
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return n, total, nil
		}
		if err != nil {
			return n, total, err
		}
		name := strings.TrimPrefix(path.Clean(strings.TrimPrefix(h.Name, "./")), "./")
		if name != ResultsDir && !strings.HasPrefix(name, ResultsDir+"/") {
			continue
		}
		if strings.Count(name, "/") > fetchMaxDepth {
			return n, total, errFetchLimits
		}
		var e fetchEntry
		switch h.Typeflag {
		case tar.TypeDir:
			e = fetchEntry{rel: name, dir: true, mode: fs.FileMode(h.Mode).Perm(), mod: h.ModTime}
		case tar.TypeReg:
			e = fetchEntry{rel: name, size: h.Size, mode: fs.FileMode(h.Mode).Perm(), mod: h.ModTime}
			total += h.Size
		default:
			continue // links and the rest are not results
		}
		n++
		if total > fetchMaxBytes || n > fetchMaxEntries {
			return n, total, errFetchLimits
		}
		if tw != nil {
			if err := writeFetchEntry(tw, e, func() (io.ReadCloser, error) { return io.NopCloser(tr), nil }); err != nil {
				return n, total, err
			}
		}
	}
}

func (b *Broker) fetchRefusal(w http.ResponseWriter, actor, verb string, err error) {
	if errors.Is(err, errFetchLimits) {
		b.audit("agent", actor, "deny", verb+": "+err.Error())
		refuse(w, ReasonResultsTooLarge, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	b.audit("agent", actor, "error", verb+": "+err.Error())
	refuse(w, ReasonRuntimeError, "the results could not be read", http.StatusInternalServerError)
}

// hasReport reports whether rec's workspace holds ResultsReport as a regular
// file, read through the handle on the directory spawn created.
func (b *Broker) hasReport(rec AgentRecord) bool {
	parent, dir, err := b.openAgentDir(rec)
	if err != nil {
		return false
	}
	defer parent.Close()
	defer dir.Close()
	fi, err := dir.Lstat(ResultsReport)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	// The parent results/ must not be a link either.
	if d, err := dir.Lstat(ResultsDir); err != nil || !d.IsDir() {
		return false
	}
	return true
}

// abortFetch ends a fetch whose answer is under way: the connection is cut,
// so the reader sees a broken stream, never a tar that only looks complete.
func abortFetch(b *Broker, actor, verb string, err error) {
	b.audit("agent", actor, "error", verb+": the stream was cut: "+err.Error())
	panic(http.ErrAbortHandler)
}

// deadlineReader fails a read past deadline.
type deadlineReader struct {
	r        io.Reader
	deadline time.Time
}

func (d deadlineReader) Read(p []byte) (int, error) {
	if time.Now().After(d.deadline) {
		return 0, errFetchLimits
	}
	return d.r.Read(p)
}

// fetchCheckRate bounds a remote caller's fetches.
func (b *Broker) fetchCheckRate() *rateWindow {
	b.fetchRateOnce.Do(func() { b.fetchRate = newRateWindow(fetchRateLimit) })
	return b.fetchRate
}

// fetchRateLimit is a remote caller's fetches a minute.
const fetchRateLimit = 10
