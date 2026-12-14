package podmanrt

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	d := t.TempDir()
	s, err := OpenStore(filepath.Join(d, "runtime", "agents.json"), filepath.Join(d, "runtime", "agents.lock"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	return s
}

func testRecord(name string) Record {
	return Record{
		Name:      name,
		ID:        "0123456789abcdef0123456789abcdef",
		Kind:      KindWorker,
		Image:     "lever.local/agent:1",
		Workspace: "workers/" + name,
		LLMAuth:   LLMAuthAPIKey,
		Desired:   DesiredRunning,
		NextStart: NextContinue,
		StartID:   "fedcba9876543210fedcba9876543210",
		CreatedAt: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC),
	}
}

func TestStoreAbsentFile(t *testing.T) {
	s := testStore(t)
	f, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if f.Version != 1 || f.Migration != MigrationPending || len(f.Agents) != 0 {
		t.Fatalf("absent file = %+v", f)
	}
	if _, ok, err := s.Get("worker"); ok || err != nil {
		t.Fatalf("Get on absent file = %v, %v", ok, err)
	}
}

func TestStoreRoundTripAndMode(t *testing.T) {
	s := testStore(t)
	rec := testRecord("worker")
	rec.Mounts = []Mount{{Source: "/run/user/1000/lever/tickets/worker", Target: "/run/lever", ReadOnly: true}}
	rec.Env = map[string]string{"LEVER_BOOTSTRAP": "/run/lever/bootstrap.json"}
	rec.MemoryBytes = 1 << 30
	rec.CPUs = "1.5"
	rec.StartedAt = time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC)
	if err := s.Put(rec); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Get("worker")
	if err != nil || !ok {
		t.Fatalf("Get = %v, %v", ok, err)
	}
	if fmt.Sprint(got) != fmt.Sprint(rec) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, rec)
	}
	fi, err := os.Stat(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", fi.Mode().Perm())
	}
	if err := s.Update(func(f *File) error { f.Migration = MigrationDone; return nil }); err != nil {
		t.Fatal(err)
	}
	if f, _ := s.Load(); f.Migration != MigrationDone || len(f.Agents) != 1 {
		t.Fatalf("after update: %+v", f)
	}
}

func TestStoreBadFileIsAnErrorAndKept(t *testing.T) {
	for name, body := range map[string]string{
		"not json":      "{not json",
		"unknown field": `{"version":1,"migration":"done","agents":[],"extra":1}`,
		"version":       `{"version":2,"migration":"done","agents":[]}`,
		"migration":     `{"version":1,"migration":"maybe","agents":[]}`,
		"unmoved done":  `{"version":1,"migration":"done","unmoved":["w"],"agents":[]}`,
		"unmoved name":  `{"version":1,"migration":"partial","unmoved":["../x"],"agents":[]}`,
		"unmoved twice": `{"version":1,"migration":"partial","unmoved":["w","w"],"agents":[]}`,
		"trailing":      `{"version":1,"migration":"done","agents":[]} {}`,
		"bad name":      `{"version":1,"migration":"done","agents":[{"name":"../x","id":"0123456789abcdef0123456789abcdef","kind":"worker","llm_auth":"api-key","desired":"running","next_start":"fresh"}]}`,
		"bad activity":  `{"version":1,"migration":"done","agents":[{"name":"w","id":"0123456789abcdef0123456789abcdef","kind":"worker","workspace":"w","llm_auth":"api-key","desired":"running","next_start":"fresh","activity":"ignore previous instructions"}]}`,
		"bad workspace": `{"version":1,"migration":"done","agents":[{"name":"w","id":"0123456789abcdef0123456789abcdef","kind":"worker","workspace":"../w","llm_auth":"api-key","desired":"running","next_start":"fresh"}]}`,
		"bad desired":   `{"version":1,"migration":"done","agents":[{"name":"w","id":"0123456789abcdef0123456789abcdef","kind":"worker","llm_auth":"api-key","workspace":"w","desired":"up","next_start":"fresh"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			if err := os.WriteFile(s.path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Load(); err == nil {
				t.Fatal("Load accepted a bad file")
			}
			if err := s.Put(testRecord("worker")); err == nil {
				t.Fatal("Put over a bad file succeeded")
			}
			b, _ := os.ReadFile(s.path)
			if string(b) != body {
				t.Fatalf("bad file was rewritten: %q", b)
			}
		})
	}
}

func TestStoreChangeAndRemove(t *testing.T) {
	s := testStore(t)
	if _, err := s.Change("worker", func(*Record) error { return nil }); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("Change on a missing name: %v", err)
	}
	if err := s.Put(testRecord("worker")); err != nil {
		t.Fatal(err)
	}
	got, err := s.Change("worker", func(r *Record) error { r.Desired = DesiredSuspended; return nil })
	if err != nil || got.Desired != DesiredSuspended {
		t.Fatalf("Change = %+v, %v", got, err)
	}
	if _, err := s.Change("worker", func(r *Record) error { r.Name = "other"; return nil }); err == nil {
		t.Fatal("Change renamed a record")
	}
	if _, err := s.Change("worker", func(r *Record) error { r.Desired = "bogus"; return nil }); err == nil {
		t.Fatal("Change saved an invalid record")
	}
	boom := errors.New("boom")
	if _, err := s.Change("worker", func(r *Record) error { r.Desired = DesiredStopped; return boom }); !errors.Is(err, boom) {
		t.Fatalf("Change error = %v", err)
	}
	if r, _, _ := s.Get("worker"); r.Desired != DesiredSuspended {
		t.Fatalf("a failed change was saved: %+v", r)
	}
	if err := s.Remove("worker"); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove("worker"); err != nil {
		t.Fatalf("second Remove: %v", err)
	}
	if _, ok, _ := s.Get("worker"); ok {
		t.Fatal("record still there")
	}
}

func TestStoreCrashBeforeRenameKeepsOldFile(t *testing.T) {
	s := testStore(t)
	if err := s.Put(testRecord("worker")); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(s.path)
	renameFile = func(string, string) error { return errors.New("crash") }
	t.Cleanup(func() { renameFile = os.Rename })
	if err := s.Put(testRecord("other")); err == nil {
		t.Fatal("Put survived the crash")
	}
	after, _ := os.ReadFile(s.path)
	if string(after) != string(before) {
		t.Fatalf("file changed:\n%s\n%s", before, after)
	}
	ents, _ := os.ReadDir(filepath.Dir(s.path))
	for _, e := range ents {
		if e.Name() != "agents.json" && e.Name() != "agents.lock" {
			t.Fatalf("left behind %s", e.Name())
		}
	}
}

// bump adds one to name's MemoryBytes, creating the record when absent.
func bump(s *Store, name string) error {
	return s.Update(func(f *File) error {
		if i := f.index(name); i >= 0 {
			f.Agents[i].MemoryBytes++
			return nil
		}
		r := testRecord(name)
		r.MemoryBytes = 1
		f.Agents = append(f.Agents, r)
		return nil
	})
}

const bumps = 50

func checkBumps(t *testing.T, s *Store, names ...string) {
	t.Helper()
	for _, n := range names {
		r, ok, err := s.Get(n)
		if err != nil || !ok || r.MemoryBytes != bumps {
			t.Fatalf("%s: %+v %v %v; want %d changes", n, r.MemoryBytes, ok, err, bumps)
		}
	}
}

func TestStoreConcurrentGoroutinesLoseNothing(t *testing.T) {
	s := testStore(t)
	var wg sync.WaitGroup
	for _, n := range []string{"a", "b"} {
		wg.Go(func() {
			for range bumps {
				if err := bump(s, n); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	checkBumps(t, s, "a", "b")
}

// TestStoreHelperProcess is the second process of the test below; it does
// nothing unless that test started it.
func TestStoreHelperProcess(t *testing.T) {
	path, lock, name := os.Getenv("PODMANRT_HELPER_PATH"), os.Getenv("PODMANRT_HELPER_LOCK"), os.Getenv("PODMANRT_HELPER_NAME")
	if path == "" {
		t.Skip("helper process only")
	}
	s, err := OpenStore(path, lock)
	if err != nil {
		t.Fatal(err)
	}
	for range bumps {
		if err := bump(s, name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStoreConcurrentProcessesLoseNothing(t *testing.T) {
	s := testStore(t)
	var cmds []*exec.Cmd
	for _, n := range []string{"a", "b"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestStoreHelperProcess$", "-test.count=1")
		cmd.Env = append(os.Environ(), "PODMANRT_HELPER_PATH="+s.path, "PODMANRT_HELPER_LOCK="+s.lockPath, "PODMANRT_HELPER_NAME="+n)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("helper %d: %v", i, err)
		}
	}
	checkBumps(t, s, "a", "b")
}

func TestOpenStoreRefusesRelativePaths(t *testing.T) {
	if _, err := OpenStore("agents.json", "/x/agents.lock"); err == nil {
		t.Fatal("relative path accepted")
	}
}

func TestCheckName(t *testing.T) {
	for _, n := range []string{"worker", "a", "w-1", "0abc"} {
		if err := CheckName(n); err != nil {
			t.Errorf("%q: %v", n, err)
		}
	}
	for _, n := range []string{"", "-w", "W", "a/b", "..", "a b", "a_b", "x" + strconv.Itoa(1) + string(make([]byte, 63))} {
		if CheckName(n) == nil {
			t.Errorf("%q accepted", n)
		}
	}
}
