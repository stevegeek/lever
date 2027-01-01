package host

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/convbackup"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/workersession"
)

// Doctor names stored sessions that no declared worker and no agent record
// owns, and stays quiet about the ones that are owned.
func TestDoctorShowsLeftoverSessionStores(t *testing.T) {
	st := state.State{Dir: t.TempDir()}
	store := workersession.Store{Dir: st.WorkerSessions()}
	app := &config.App{Workers: []config.Worker{{Name: "regs"}}}
	save := func(w string) {
		if _, err := store.Save(w, workersession.DefaultSession, bytes.NewReader(sessionArchive()), convbackup.Meta{Created: time.Now()}); err != nil {
			t.Fatalf("%s: %v", w, err)
		}
	}
	save("regs")  // declared
	save("s-aaa") // a spawned agent's record exists
	save("gone")  // nobody's
	reg := `{"agents":[{"name":"s-aaa","state":"active"}]}`
	if err := os.WriteFile(st.Agents(), []byte(reg), 0o600); err != nil {
		t.Fatal(err)
	}
	r := checkWorkerSessions(app, st)
	if !r.ok || !strings.Contains(r.detail, "belongs to no worker or agent: gone") || strings.Contains(r.detail, "s-aaa (") {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.fix, "lever agent gc") {
		t.Fatalf("fix %q", r.fix)
	}
	// Nothing left over: no mention.
	if _, err := store.Remove("gone", false); err != nil {
		t.Fatal(err)
	}
	if r := checkWorkerSessions(app, st); strings.Contains(r.detail, "belongs to no") {
		t.Fatalf("%+v", r)
	}
}

// Doctor shows each worker's disk use, and warns near max_total.
func TestDoctorShowsSessionUse(t *testing.T) {
	st := state.State{Dir: t.TempDir()}
	store := workersession.Store{Dir: st.WorkerSessions()}
	if _, err := store.Save("regs", "a", bytes.NewReader(sessionArchive()), convbackup.Meta{Created: time.Now()}); err != nil {
		t.Fatal(err)
	}
	app := &config.App{Workers: []config.Worker{{Name: "regs"}}}
	if r := checkWorkerSessions(app, st); !r.ok || r.fix != "" || !strings.Contains(r.detail, "using 1KiB of 20480.0MiB") {
		t.Fatalf("%+v", r)
	}
	f, err := os.OpenFile(st.WorkerSessions()+"/regs/big", os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(19 << 30); err != nil { // sparse
		t.Fatal(err)
	}
	if r := checkWorkerSessions(app, st); !strings.Contains(r.detail, "nearly at max_total: regs") || !strings.Contains(r.fix, "max_total") {
		t.Fatalf("%+v", r)
	}
}

// sessionArchive is a minimal conversation archive of one transcript.
func sessionArchive() []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	mod := time.Now()
	tw.WriteHeader(&tar.Header{Name: "projects/", Typeflag: tar.TypeDir, Mode: 0o700, ModTime: mod})
	tw.WriteHeader(&tar.Header{Name: "projects/-workspace/", Typeflag: tar.TypeDir, Mode: 0o700, ModTime: mod})
	body := "{\"a\":1}\n"
	tw.WriteHeader(&tar.Header{Name: "projects/-workspace/a.jsonl", Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(body)), ModTime: mod})
	tw.Write([]byte(body))
	tw.Close()
	zw.Close()
	return buf.Bytes()
}
