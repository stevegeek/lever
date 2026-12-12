package broker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
)

// sharedTree is strictTree with one shared folder, tools/releases, that
// the worker mounts read-only (or read-write when writer), and a record
// reader answering vols (or err).
func sharedTree(t *testing.T, rt *fakeRuntime, buf *bytes.Buffer, writer bool, vols []agentrt.VolumeMount, readErr error) (string, *Broker) {
	t.Helper()
	tree := t.TempDir()
	for _, d := range []string{"tools/releases", "workers/worker", "other"} {
		if err := os.MkdirAll(filepath.Join(tree, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	spec := WorkerSpec{Name: "worker", WorkspaceSubdir: "workers/worker",
		HostWorkspace: filepath.Join(tree, "workers", "worker"),
		TicketDir:     "/run/user/501/lever/tickets/worker", Image: "img:1",
		Shared: []SharedMount{{Rel: "tools/releases", Volume: agentrt.VolumeMount{Source: "/lever/tools/releases", Target: "/shared/releases", ReadOnly: !writer}}}}
	b := New(testConfig(t, withAudit(buf), withManager("test-manager", ""), withRuntime(rt, spec), func(c *Config) {
		c.Dispatch.Tree = tree
		c.Dispatch.ReadOnlyDirs = []string{"tools/releases"}
		c.Dispatch.RecordVolumes = func(context.Context, string) ([]agentrt.VolumeMount, error) { return vols, readErr }
	}))
	return tree, b
}

func TestStaleShares(t *testing.T) {
	ro := agentrt.VolumeMount{Source: "/lever/tools/releases", Target: "/shared/releases", ReadOnly: true}
	rw := ro
	rw.ReadOnly = false
	ticket := agentrt.VolumeMount{Source: "/run/user/501/lever/tickets/worker", Target: "/run/lever", ReadOnly: true}
	reader := WorkerSpec{Name: "worker", Shared: []SharedMount{{Rel: "tools/releases", Volume: ro}}}
	writer := WorkerSpec{Name: "worker", Shared: []SharedMount{{Rel: "tools/releases", Volume: rw}}}
	none := WorkerSpec{Name: "worker"}
	for _, tc := range []struct {
		name  string
		spec  WorkerSpec
		vols  []agentrt.VolumeMount
		stale bool
	}{
		{"matches, reader", reader, []agentrt.VolumeMount{ticket, ro}, false},
		{"matches, writer", writer, []agentrt.VolumeMount{ticket, rw}, false},
		{"record lacks it (less access)", reader, []agentrt.VolumeMount{ticket}, false},
		{"writer demoted to reader", reader, []agentrt.VolumeMount{ticket, rw}, true},
		{"reader promoted to writer: read-only record is less access", writer, []agentrt.VolumeMount{ticket, ro}, false},
		{"access withdrawn", none, []agentrt.VolumeMount{ticket, ro}, true},
		{"other source", reader, []agentrt.VolumeMount{{Source: "/lever/other", Target: "/shared/releases", ReadOnly: true}}, true},
		{"unclean target", none, []agentrt.VolumeMount{{Source: "/lever/x", Target: "/shared/./x/", ReadOnly: true}}, true},
		{"the root itself", none, []agentrt.VolumeMount{{Source: "/lever", Target: "/shared", ReadOnly: true}}, true},
		{"unrelated mount", none, []agentrt.VolumeMount{ticket, {Source: "/x", Target: "/sharedx"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := staleShares(tc.spec, tc.vols)
			if got := errors.Is(err, ErrStaleSharedMount); got != tc.stale {
				t.Fatalf("staleShares = %v, want stale=%v", err, tc.stale)
			}
		})
	}
}

// A fresh start mounts the plan beside the ticket.
func TestWorkerStart_mountsSharedFolders(t *testing.T) {
	rt := &fakeRuntime{agents: map[string][]agentrt.Agent{}}
	var buf bytes.Buffer
	_, b := sharedTree(t, rt, &buf, false, nil, nil)
	rec := callWorker(t, b, "/worker/start", `{"worker":"worker","task":"t"}`, "test-manager")
	if rec.Code != http.StatusOK || len(rt.started) != 1 {
		t.Fatalf("status=%d started=%d (%s)", rec.Code, len(rt.started), rec.Body.String())
	}
	want := agentrt.VolumeMount{Source: "/lever/tools/releases", Target: "/shared/releases", ReadOnly: true}
	if !slices.Contains(rt.started[0].Volumes, want) {
		t.Fatalf("volumes = %+v, want %+v among them", rt.started[0].Volumes, want)
	}
}

// A shared folder missing on the host, or reached through a link, refuses
// the start and every resume, before a ticket is staged.
func TestWorkerStart_sharedFolderSourceChecked(t *testing.T) {
	for _, tc := range []struct {
		name   string
		phase  string
		break_ func(t *testing.T, tree string)
	}{
		{"start, missing", "", func(t *testing.T, tree string) {
			if err := os.RemoveAll(filepath.Join(tree, "tools", "releases")); err != nil {
				t.Fatal(err)
			}
		}},
		{"resume, link", "stopped", func(t *testing.T, tree string) {
			swapToLink(t, filepath.Join(tree, "tools"), "other")
		}},
		{"resume, folder is a link", "suspended", func(t *testing.T, tree string) {
			swapToLink(t, filepath.Join(tree, "tools", "releases"), "../other")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agents := map[string][]agentrt.Agent{}
			if tc.phase != "" {
				agents[testInstanceProject] = []agentrt.Agent{{Slug: "worker", Phase: tc.phase}}
			}
			rt := &fakeRuntime{agents: agents}
			var buf bytes.Buffer
			tree, b := sharedTree(t, rt, &buf, false, nil, nil)
			tc.break_(t, tree)
			body := `{"worker":"worker"}`
			if tc.phase == "" {
				body = `{"worker":"worker","task":"t"}`
			}
			rec := callWorker(t, b, "/worker/start", body, "test-manager")
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 (%s)", rec.Code, rec.Body.String())
			}
			if len(rt.started)+len(rt.resumed)+len(rt.resumeForced)+len(rt.staged) != 0 {
				t.Fatalf("nothing may be staged, started or resumed; started=%d resumed=%d staged=%d", len(rt.started), len(rt.resumed), len(rt.staged))
			}
			if !strings.Contains(buf.String(), "shared folder") {
				t.Fatalf("refusal must name the shared folder; log=%s", buf.String())
			}
		})
	}
}

// A resume of a worker whose record holds access the config withdrew is
// refused, and the record kept; a matching record resumes.
func TestWorkerResume_refusesStaleSharedMount(t *testing.T) {
	rw := []agentrt.VolumeMount{{Source: "/lever/tools/releases", Target: "/shared/releases"}}
	rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "stopped"}}}}
	var buf bytes.Buffer
	_, b := sharedTree(t, rt, &buf, false, rw, nil)
	rec := callWorker(t, b, "/worker/start", `{"worker":"worker"}`, "test-manager")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "lever worker purge worker") {
		t.Fatalf("status = %d, want 403 naming the purge (%s)", rec.Code, rec.Body.String())
	}
	if len(rt.resumed)+len(rt.resumeForced)+len(rt.staged)+len(rt.purged) != 0 {
		t.Fatalf("no ticket, resume or purge for a stale record")
	}
	// The healer's bounce refuses it too.
	if _, ok := b.bounceForReenrol(context.Background(), "worker", "worker"); ok {
		t.Fatal("the healer must not bounce a worker with a stale shared mount")
	}

	ro := []agentrt.VolumeMount{{Source: "/lever/tools/releases", Target: "/shared/releases", ReadOnly: true}}
	rt = &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "stopped"}}}}
	_, b = sharedTree(t, rt, &buf, false, ro, nil)
	if rec := callWorker(t, b, "/worker/start", `{"worker":"worker"}`, "test-manager"); rec.Code != http.StatusOK || len(rt.resumed) != 1 {
		t.Fatalf("a matching record must resume; status=%d resumed=%d (%s)", rec.Code, len(rt.resumed), rec.Body.String())
	}
}

// A record that cannot be read refuses the resume (fail closed): a record
// outlives the config that made it.
func TestWorkerResume_unreadableRecordRefusedWithShares(t *testing.T) {
	rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "suspended"}}}}
	var buf bytes.Buffer
	_, b := sharedTree(t, rt, &buf, false, nil, errors.New("hub down"))
	rec := callWorker(t, b, "/worker/start", `{"worker":"worker"}`, "test-manager")
	if rec.Code != http.StatusForbidden || len(rt.resumed) != 0 {
		t.Fatalf("status=%d resumed=%d, want 403 and no resume (%s)", rec.Code, len(rt.resumed), rec.Body.String())
	}
	// A failed read is not a stale record: no purge advice.
	if !strings.Contains(rec.Body.String(), "retry") || strings.Contains(rec.Body.String(), "purge") {
		t.Fatalf("answer must say retry, not purge: %s", rec.Body.String())
	}
}

// No worker that mounts a shared folder starts or resumes while the
// running manager lacks its pins; a worker with none is not held back.
func TestWorkerStart_sharedGuard(t *testing.T) {
	guardErr := errors.New("manager \"m\" does not hold that protection")
	for _, tc := range []struct {
		name   string
		phase  string
		shared bool
		guard  error
		code   int
	}{
		{"start refused", "", true, guardErr, http.StatusForbidden},
		{"resume refused", "stopped", true, guardErr, http.StatusForbidden},
		{"start allowed", "", true, nil, http.StatusOK},
		// Every worker waits while folders are configured: a worker dir the
		// manager could swap for a link to a folder would mount it.
		{"worker without a folder held too", "", false, guardErr, http.StatusForbidden},
		{"unreadable mounts", "", true, fmt.Errorf("cannot read: %w", ErrSharedCheckUnavailable), http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agents := map[string][]agentrt.Agent{}
			body := `{"worker":"worker","task":"t"}`
			if tc.phase != "" {
				agents[testInstanceProject] = []agentrt.Agent{{Slug: "worker", Phase: tc.phase}}
				body = `{"worker":"worker"}`
			}
			rt := &fakeRuntime{agents: agents}
			var buf bytes.Buffer
			tree := t.TempDir()
			for _, d := range []string{"tools/releases", "workers/worker"} {
				if err := os.MkdirAll(filepath.Join(tree, filepath.FromSlash(d)), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			spec := WorkerSpec{Name: "worker", WorkspaceSubdir: "workers/worker",
				HostWorkspace: filepath.Join(tree, "workers", "worker"),
				TicketDir:     "/run/user/501/lever/tickets/worker", Image: "img:1"}
			if tc.shared {
				spec.Shared = []SharedMount{{Rel: "tools/releases", Volume: agentrt.VolumeMount{Source: "/lever/tools/releases", Target: "/shared/releases", ReadOnly: true}}}
			}
			b := New(testConfig(t, withAudit(&buf), withManager("test-manager", ""), withRuntime(rt, spec), func(c *Config) {
				c.Dispatch.Tree = tree
				c.Dispatch.SharedGuard = func(context.Context) error { return tc.guard }
				c.Dispatch.RecordVolumes = func(context.Context, string) ([]agentrt.VolumeMount, error) { return nil, nil }
			}))
			rec := callWorker(t, b, "/worker/start", body, "test-manager")
			if rec.Code != tc.code {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.code, rec.Body.String())
			}
			if tc.code == http.StatusForbidden {
				if len(rt.started)+len(rt.resumed)+len(rt.staged) != 0 {
					t.Fatal("nothing may be staged, started or resumed")
				}
				want := "lever up --fresh"
				if errors.Is(tc.guard, ErrSharedCheckUnavailable) {
					want = "retry"
				}
				if !strings.Contains(rec.Body.String(), want) || (want == "retry" && strings.Contains(rec.Body.String(), "purge")) {
					t.Fatalf("answer must name the fix %q: %s", want, rec.Body.String())
				}
			}
		})
	}
}

// A recycle refused by the shared guard deletes nothing.
func TestWorkerRecycle_sharedGuardRefusesBeforePurge(t *testing.T) {
	b, rt, _, _ := recycleBroker(t, agentrt.PhaseSuspended, true)
	b.sharedGuard = func(context.Context) error { return errors.New("manager lacks pins") }
	rec := callWorker(t, b, "/worker/recycle", recycleBody, "test-manager")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Nothing was deleted") {
		t.Fatalf("status = %d, want 403 saying nothing was deleted (%s)", rec.Code, rec.Body.String())
	}
	if len(rt.purged)+len(rt.started) != 0 {
		t.Fatalf("purged=%v started=%d, want neither", rt.purged, len(rt.started))
	}
}

// With no folder configured the best-effort reader still refuses a record
// that holds a /shared mount (folders removed, old record kept), but a
// failed read lets the resume and the healer's bounce go on.
func TestWorkerResume_leftoverSharesWithoutFolders(t *testing.T) {
	leftover := []agentrt.VolumeMount{{Source: "/lever/tools/releases", Target: "/shared/releases", ReadOnly: true}}
	ticket := []agentrt.VolumeMount{{Source: "/run/user/501/lever/tickets/worker", Target: "/run/lever", ReadOnly: true}}
	for _, tc := range []struct {
		name    string
		vols    []agentrt.VolumeMount
		readErr error
		ok      bool
	}{
		{"leftover mount refused", leftover, nil, false},
		{"clean record resumes", ticket, nil, true},
		{"read failure ignored", nil, errors.New("hub down"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "stopped"}}}}
			var buf bytes.Buffer
			tree := t.TempDir()
			if err := os.MkdirAll(filepath.Join(tree, "workers", "worker"), 0o755); err != nil {
				t.Fatal(err)
			}
			spec := WorkerSpec{Name: "worker", WorkspaceSubdir: "workers/worker",
				HostWorkspace: filepath.Join(tree, "workers", "worker"),
				TicketDir:     "/run/user/501/lever/tickets/worker", Image: "img:1"}
			b := New(testConfig(t, withAudit(&buf), withManager("test-manager", ""), withRuntime(rt, spec), func(c *Config) {
				c.Dispatch.Tree = tree
				c.Dispatch.LeftoverShareVolumes = func(context.Context, string) ([]agentrt.VolumeMount, error) { return tc.vols, tc.readErr }
			}))
			rec := callWorker(t, b, "/worker/start", `{"worker":"worker"}`, "test-manager")
			if tc.ok {
				if rec.Code != http.StatusOK || len(rt.resumed) != 1 {
					t.Fatalf("status=%d resumed=%d, want a resume (%s)", rec.Code, len(rt.resumed), rec.Body.String())
				}
				return
			}
			if rec.Code != http.StatusForbidden || len(rt.resumed)+len(rt.staged) != 0 || !strings.Contains(rec.Body.String(), "lever worker purge worker") {
				t.Fatalf("status=%d resumed=%d, want 403 naming the purge (%s)", rec.Code, len(rt.resumed), rec.Body.String())
			}
			if _, ok := b.bounceForReenrol(context.Background(), "worker", "worker"); ok {
				t.Fatal("the healer must not bounce a worker with a leftover shared mount")
			}
		})
	}
}

// The best-effort reader's failed read does not stop the healer's bounce
// either.
func TestRefuseStaleShares_bestEffortIgnoresReadErrors(t *testing.T) {
	b := &Broker{leftoverShareVolumes: func(context.Context, string) ([]agentrt.VolumeMount, error) {
		return nil, errors.New("hub down")
	}}
	if err := b.refuseStaleShares(context.Background(), WorkerSpec{Name: "w"}); err != nil {
		t.Fatalf("best-effort read failure = %v, want nil", err)
	}
	b = &Broker{recordVolumes: func(context.Context, string) ([]agentrt.VolumeMount, error) {
		return nil, errors.New("hub down")
	}}
	if err := b.refuseStaleShares(context.Background(), WorkerSpec{Name: "w"}); !errors.Is(err, ErrSharedCheckUnavailable) {
		t.Fatalf("fail-closed read failure = %v, want ErrSharedCheckUnavailable", err)
	}
}
