package broker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/convbackup"
	"github.com/stevegeek/lever/v2/internal/proc"
)

const (
	oldSession = "-workspace/0f8e2c1a-3b4d-4e5f-8a9b-0c1d2e3f4a5b.jsonl"
	userMsg    = `{"type":"user","uuid":"u1","message":{"role":"user","content":"hi"}}` + "\n"
)

// continueRuntime reads the conversation a start is given, as podman's does.
type continueRuntime struct {
	*shapedRuntime
	got   map[string]string
	names []string
	err   error
}

func (c *continueRuntime) StartSpawnedShaped(ctx context.Context, o agentrt.StartOpts, sh SpawnShape) error {
	if sh.Conversation != nil {
		zr, err := gzip.NewReader(sh.Conversation)
		if err != nil {
			return err
		}
		tr := tar.NewReader(zr)
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			b, err := io.ReadAll(tr)
			if err != nil {
				return err
			}
			c.names = append(c.names, h.Name)
			c.got[h.Name] = string(b)
		}
	}
	if c.err != nil {
		return c.err
	}
	return c.shapedRuntime.StartSpawnedShaped(ctx, o, sh)
}

// archived is a broker holding the archive of s-oldold, of template, with
// conversation as its conversation (none: no file).
func archived(t *testing.T, template string, conversation ...tarEnt) (*spawnEnv, *continueRuntime) {
	t.Helper()
	e := newSpawnEnv(t, AgentsState{Agents: []AgentRecord{{Name: "s-oldold", Template: template, CreatedBy: "ssh:scheduler", State: AgentDestroyed, Dir: "sessions/s-oldold"}}})
	withConversations(t, e)
	cr := &continueRuntime{shapedRuntime: shape(e), got: map[string]string{}}
	e.b.runtime = cr
	dir := filepath.Join(e.archives, "s-oldold")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{archiveWorkspaceFile: makeTarGz(t, tarEnt{name: "bin/", typ: tar.TypeDir}, tarEnt{name: "bin/t", body: "t"}, sym("t", "bin/t"), sym("out", "/etc"))}
	if len(conversation) > 0 {
		files[archiveConversationFile] = makeTarGz(t, conversation...)
	}
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return e, cr
}

func TestRestoreContinuesTheConversation(t *testing.T) {
	e, cr := archived(t, "session",
		tarEnt{name: "-workspace/", typ: tar.TypeDir},
		tarEnt{name: "-workspace/11111111-3b4d-4e5f-8a9b-0c1d2e3f4a5b.jsonl", body: `{"type":"summary"}` + "\n"},
		tarEnt{name: oldSession, body: userMsg, mode: 0o4777},
		tarEnt{name: "-workspace/settings.json", body: `{"hooks":{}}`},
		tarEnt{name: "-workspace/.claude/settings.json", body: `{"hooks":{}}`},
		tarEnt{name: "-other/0f8e2c1a-3b4d-4e5f-8a9b-0c1d2e3f4a5c.jsonl", body: userMsg})
	res := e.restore(t, `{"archive":"s-oldold","continue":true,"task":"and the tests"}`)
	if res.Restored == nil || !res.Restored.Continued || res.Restored.Links != 1 || res.Restored.Skipped != 2 ||
		"-workspace/"+res.Restored.ContinuedID+".jsonl" != oldSession {
		t.Fatalf("%+v", res.Restored)
	}
	// The transcript alone, whatever else the archive holds.
	if !slices.Equal(cr.names, []string{"-workspace/", oldSession}) || cr.got[oldSession] != userMsg {
		t.Fatalf("installed %q", cr.got)
	}
	task := cr.started[0].Task
	if !strings.Contains(task, "continued from agent s-oldold") || strings.Contains(task, "new session") || !strings.Contains(task, "and the tests") {
		t.Fatalf("task %q", task)
	}
	if to, err := os.Readlink(filepath.Join(e.tree, "sessions", res.Name, "t")); err != nil || to != "bin/t" {
		t.Fatalf("t -> %q %v", to, err)
	}
	// Without it, a new conversation.
	e, cr = archived(t, "session", tarEnt{name: oldSession, body: userMsg})
	if res := e.restore(t, `{"archive":"s-oldold"}`); res.Restored.Continued || len(cr.names) != 0 || !strings.Contains(cr.started[0].Task, "new session") {
		t.Fatalf("%+v %q", res.Restored, cr.names)
	}
}

// Every refusal comes before a name is drawn or a file written.
func TestRestoreContinueRefusals(t *testing.T) {
	const c = `{"archive":"s-oldold","continue":true}`
	for name, tc := range map[string]struct {
		template, body string
		conversation   []tarEnt
		code           int
		reason         string
	}{
		"no conversation":  {"session", c, nil, http.StatusNotFound, ReasonNoArchive},
		"no message":       {"session", c, []tarEnt{{name: oldSession, body: `{"type":"summary"}`}}, http.StatusNotFound, ReasonNoArchive},
		"no session name":  {"session", c, []tarEnt{{name: "-workspace/abc.jsonl", body: userMsg}, {name: "-workspace/sub/" + filepath.Base(oldSession), body: userMsg}}, http.StatusNotFound, ReasonNoArchive},
		"another folder":   {"session", c, []tarEnt{{name: "-tmp/" + filepath.Base(oldSession), body: userMsg}}, http.StatusNotFound, ReasonNoArchive},
		"a link":           {"session", c, []tarEnt{sym(oldSession, "/etc/passwd")}, http.StatusNotFound, ReasonNoArchive},
		"climbs":           {"session", c, []tarEnt{{name: "-workspace/../" + oldSession, body: userMsg}}, http.StatusUnprocessableEntity, ReasonArchiveRefused},
		"another template": {"gone", `{"archive":"s-oldold","continue":true,"template":"session"}`, []tarEnt{{name: oldSession, body: userMsg}}, http.StatusBadRequest, ReasonBadRequest},
		"a remote caller":  {"session", `{"archive":"s-oldold","continue":true,"by":"ssh:scheduler"}`, []tarEnt{{name: oldSession, body: userMsg}}, http.StatusBadRequest, ReasonBadRequest},
	} {
		e, _ := archived(t, tc.template, tc.conversation...)
		rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentRestore, tc.body)
		if rec.Code != tc.code || rec.Header().Get(ReasonHeader) != tc.reason {
			t.Errorf("%s: %d %q %s", name, rec.Code, rec.Header().Get(ReasonHeader), rec.Body)
		}
		if st := e.state(); len(st.Agents) > 1 || len(e.rt.started) != 0 {
			t.Errorf("%s: a name was drawn: %+v", name, st)
		}
		if ents, _ := os.ReadDir(e.tree); len(ents) != 0 {
			t.Errorf("%s: the tree holds %v", name, ents)
		}
	}
}

func TestRestoreContinueRefusesALargeTranscript(t *testing.T) {
	e, _ := archived(t, "session", tarEnt{name: oldSession, body: userMsg + strings.Repeat(" ", continueMaxBytes)})
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentRestore, `{"archive":"s-oldold","continue":true}`)
	if rec.Code != http.StatusUnprocessableEntity || rec.Header().Get(ReasonHeader) != ReasonArchiveRefused || !strings.Contains(rec.Body.String(), "256 MiB") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(e.state().Agents) > 1 {
		t.Fatal("a name was drawn")
	}
}

// A start that fails undoes the spawn.
func TestRestoreContinueFailedStartIsUndone(t *testing.T) {
	e, cr := archived(t, "session", tarEnt{name: oldSession, body: userMsg})
	cr.err = errors.New("no")
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentRestore, `{"archive":"s-oldold","continue":true}`)
	if rec.Code == http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, a := range e.state().Agents {
		if a.State != AgentDestroyed {
			t.Errorf("%+v", a)
		}
	}
}

// The newest transcript claude can continue is the one taken.
func TestFindTranscriptTakesTheNewest(t *testing.T) {
	var raw bytes.Buffer
	zw := gzip.NewWriter(&raw)
	tw := tar.NewWriter(zw)
	names := []string{"0f8e2c1a-3b4d-4e5f-8a9b-0c1d2e3f4a51", "0f8e2c1a-3b4d-4e5f-8a9b-0c1d2e3f4a52", "0f8e2c1a-3b4d-4e5f-8a9b-0c1d2e3f4a53", "0f8e2c1a-3b4d-4e5f-8a9b-0c1d2e3f4a54"}
	for i, body := range []string{userMsg, userMsg, userMsg, "{}\n"} {
		h := &tar.Header{Name: "-workspace/" + names[i] + ".jsonl", Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(body)), ModTime: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, []int{1, 3, 2, 4}[i])}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), zw.Close()); err != nil {
		t.Fatal(err)
	}
	got, err := findTranscript(context.Background(), &raw)
	if err != nil || got.name != "-workspace/"+names[1]+".jsonl" {
		t.Fatalf("%+v %v", got, err)
	}
}

// The real guest script takes lever's tar into a home that holds nothing
// yet, and the transcript is all it holds then.
func TestTranscriptTarFillsAnEmptyHome(t *testing.T) {
	if out, err := exec.Command("tar", "--version").Output(); err != nil || !strings.Contains(string(out), "GNU tar") {
		t.Skip("needs GNU tar")
	}
	home := t.TempDir()
	raw := makeTarGz(t, tarEnt{name: "-workspace/settings.json", body: "{}"}, tarEnt{name: oldSession, body: userMsg})
	old, err := findTranscript(context.Background(), bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	rc := transcriptTar(context.Background(), io.NopCloser(bytes.NewReader(raw)), old)
	defer rc.Close()
	g := convbackup.Guest{R: proc.RealRunner{}, Agent: "s-aaaaaa", Home: home}
	if err := g.Replace(context.Background(), rc, strings.Repeat("a", 32)); err != nil {
		t.Fatal(err)
	}
	var files []string
	_ = filepath.WalkDir(home, func(p string, e os.DirEntry, _ error) error {
		if !e.IsDir() {
			files = append(files, strings.TrimPrefix(p, home+"/"))
		}
		return nil
	})
	if !slices.Equal(files, []string{".claude/projects/" + oldSession}) {
		t.Fatalf("the home holds %q", files)
	}
	private(t, filepath.Join(home, files[0]), 0o600)
	// One that is no longer there fails the install, and leaves the home as
	// it was.
	old.name = "-workspace/gone.jsonl"
	rc = transcriptTar(context.Background(), io.NopCloser(bytes.NewReader(raw)), old)
	defer rc.Close()
	if err := g.Replace(context.Background(), rc, strings.Repeat("b", 32)); !errors.Is(err, convbackup.ErrNotSwapped) {
		t.Fatalf("%v", err)
	}
}

// Links past the cap on names are skipped; the files are restored.
func TestSeedSkipsLinksPastTheNameCap(t *testing.T) {
	long := strings.Repeat("x", seedMaxTarget)
	ents := []tarEnt{{name: "a", body: "a"}}
	for i := range seedMaxNameBytes/seedMaxTarget + 1 {
		ents = append(ents, sym(fmt.Sprintf("l%d", i), long))
	}
	st, err := seedCheck(context.Background(), bytes.NewReader(makeTarGz(t, ents...)), seedOpts{Limits: defaultSeedLimits, Links: true})
	if err != nil || st.Files != 1 || st.Links == 0 || st.Skipped == 0 {
		t.Fatalf("%+v %v", st, err)
	}
}
