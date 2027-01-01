package jail

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/proc"
)

const testBuiltRef = "lever.local/build-web:0123456789abcdef"

func buildRecipe(t *testing.T) string {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Containerfile"), []byte("ARG BASE\nFROM ${BASE}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestBuildImageRunsThePlainSteps(t *testing.T) {
	fr := proc.NewFakeRunner()
	fr.Script("guest --", proc.Result{})
	fr.Script("guest -- mktemp", proc.Result{Stdout: "/var/tmp/lever-build.AbCdEf12\n"})
	prefix := []string{"guest", "--"}
	out, err := BuildImage(context.Background(), fr, prefix, "1000", BuildSpec{
		Ref: testBuiltRef, Base: "lever.local/lever-claude:amd64", Dir: buildRecipe(t), Containerfile: "Containerfile",
		Args: map[string]string{"B": "x.y_z:1/2@3=4+5,6-7", "A": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = out
	var argvs []string
	for _, c := range fr.Calls {
		argvs = append(argvs, c.Argv())
	}
	want := []string{
		"guest -- mktemp -d /var/tmp/lever-build.XXXXXXXX",
		"guest -- tar -x -C /var/tmp/lever-build.AbCdEf12 -f -",
		"guest -- env XDG_RUNTIME_DIR=/run/user/1000 podman build --pull=never --build-arg BASE=lever.local/lever-claude:amd64 --build-arg A=1 --build-arg B=x.y_z:1/2@3=4+5,6-7 -t " + testBuiltRef + " -f /var/tmp/lever-build.AbCdEf12/Containerfile /var/tmp/lever-build.AbCdEf12",
		"guest -- rm -rf -- /var/tmp/lever-build.AbCdEf12",
	}
	if strings.Join(argvs, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(argvs, "\n"), strings.Join(want, "\n"))
	}
	// The second call carried the context as a tar.
	tr := tar.NewReader(bytes.NewReader([]byte(fr.Calls[1].Stdin)))
	h, err := tr.Next()
	if err != nil || h.Name != "Containerfile" {
		t.Fatalf("tar %v %v", h, err)
	}
	if b, _ := io.ReadAll(tr); !strings.Contains(string(b), "FROM ${BASE}") {
		t.Fatalf("%q", b)
	}
}

// A failed build still cleans up and returns what podman printed.
func TestBuildImageFailureCleansUp(t *testing.T) {
	fr := proc.NewFakeRunner()
	fr.Script("guest --", proc.Result{})
	fr.Script("guest -- mktemp", proc.Result{Stdout: "/var/tmp/lever-build.AbCdEf12\n"})
	fr.Script("guest -- env XDG_RUNTIME_DIR=/run/user/1000 podman build", proc.Result{Code: 1, Stdout: "STEP 1/2\n", Stderr: "Error: boom"})
	// FakeRunner reports a scripted non-zero result without an error unless
	// asked; the build step must treat the exit code as the failure.
	out, err := BuildImage(context.Background(), fr, []string{"guest", "--"}, "1000", BuildSpec{
		Ref: testBuiltRef, Base: "lever.local/lever-claude:amd64", Dir: buildRecipe(t), Containerfile: "Containerfile"})
	last := fr.Calls[len(fr.Calls)-1].Argv()
	if !strings.Contains(last, "rm -rf -- /var/tmp/lever-build.AbCdEf12") {
		t.Fatalf("no cleanup: %q", last)
	}
	if err == nil && !strings.Contains(out, "boom") {
		t.Fatalf("a failed build reported success: %q", out)
	}
}

func TestBuildImageRefusesWhatLeverDoesNotName(t *testing.T) {
	for name, spec := range map[string]BuildSpec{
		"a ref that is not a built image": {Ref: "docker.io/library/alpine:3", Base: "b:1", Dir: ".", Containerfile: "C"},
		"an option as the ref":            {Ref: "--rm", Base: "b:1", Dir: ".", Containerfile: "C"},
		"an option as the base":           {Ref: testBuiltRef, Base: "--privileged", Dir: ".", Containerfile: "C"},
		"a Containerfile that escapes":    {Ref: testBuiltRef, Base: "b:1", Dir: ".", Containerfile: "../../x"},
		"a bad argument":                  {Ref: testBuiltRef, Base: "b:1", Dir: ".", Containerfile: "C", Args: map[string]string{"x": "y"}},
		"an argument a shell would read":  {Ref: testBuiltRef, Base: "b:1", Dir: ".", Containerfile: "C", Args: map[string]string{"A": "x; id"}},
	} {
		fr := proc.NewFakeRunner()
		fr.Script("guest --", proc.Result{})
		if _, err := BuildImage(context.Background(), fr, []string{"guest", "--"}, "1000", spec); err == nil || len(fr.Calls) != 0 {
			t.Errorf("%s: err %v, calls %d", name, err, len(fr.Calls))
		}
	}
}

func TestListAndRemoveBuiltImages(t *testing.T) {
	fr := proc.NewFakeRunner()
	fr.Script("guest --", proc.Result{})
	fr.Script("guest -- env XDG_RUNTIME_DIR=/run/user/1000 podman images", proc.Result{Stdout: testBuiltRef + "\nlever.local/build-web:<none>\ndocker.io/library/x:1\n"})
	got, err := ListBuiltImages(context.Background(), fr, []string{"guest", "--"}, "1000", "lever.local/build-web")
	if err != nil || len(got) != 1 || got[0] != testBuiltRef {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := ListBuiltImages(context.Background(), fr, []string{"guest", "--"}, "1000", "--all"); err == nil {
		t.Fatal("a repository that is not a built one was listed")
	}
	if err := RemoveBuiltImage(context.Background(), fr, []string{"guest", "--"}, "1000", "alpine:3"); err == nil {
		t.Fatal("an image Lever did not build was removed")
	}
	if err := RemoveBuiltImage(context.Background(), fr, []string{"guest", "--"}, "1000", testBuiltRef); err != nil {
		t.Fatal(err)
	}
}
