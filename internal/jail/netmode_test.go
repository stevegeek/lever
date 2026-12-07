package jail

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/proc"
)

func TestContainerNetworkMode(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("podman inspect --type container --format {{.HostConfig.NetworkMode}} lever--a", proc.Result{Stdout: "slirp4netns\n"})
	mode, err := ContainerNetworkMode(context.Background(), f, "lever--a")
	if err != nil || mode != "slirp4netns" {
		t.Fatalf("mode %q err %v; want slirp4netns", mode, err)
	}
	// A runner that answers anything: the refusal must come from the guard.
	anyRun := proc.NewFakeRunner()
	anyRun.Script("podman", proc.Result{Stdout: "pasta\n"})
	for _, ref := range []string{"-rm", "--format=x", " "} {
		if _, err := ContainerNetworkMode(context.Background(), anyRun, ref); err == nil {
			t.Fatalf("reference %q must be refused", ref)
		}
	}
	if len(anyRun.Calls) != 0 {
		t.Fatalf("a refused reference must not reach podman: %v", anyRun.Calls)
	}
}

func TestContainerNetworkModeNoContainer(t *testing.T) {
	// podman 4.9 and 5 word it differently, and in either case.
	for _, stderr := range []string{"Error: no such container lever--gone", "Error: No such object: lever--gone"} {
		if _, err := ContainerNetworkMode(context.Background(), failRunner{stderr}, "lever--gone"); !errors.Is(err, ErrNoContainer) {
			t.Fatalf("stderr %q: want ErrNoContainer, got %v", stderr, err)
		}
	}
	if _, err := ContainerNetworkMode(context.Background(), failRunner{"Error: cannot connect to podman"}, "lever--a"); err == nil || errors.Is(err, ErrNoContainer) {
		t.Fatalf("an inspect failure is not a missing container: %v", err)
	}
}

type failRunner struct{ stderr string }

func (f failRunner) Run(context.Context, map[string]string, string, ...string) (proc.Result, error) {
	return proc.Result{Code: 125, Stderr: f.stderr}, errors.New("exit status 125")
}

func (f failRunner) RunIn(ctx context.Context, _ string, env map[string]string, name string, args ...string) (proc.Result, error) {
	return f.Run(ctx, env, name, args...)
}

func (f failRunner) RunStdin(ctx context.Context, _ io.Reader, env map[string]string, name string, args ...string) (proc.Result, error) {
	return f.Run(ctx, env, name, args...)
}

func TestContainerRunning(t *testing.T) {
	for out, want := range map[string]bool{"false false\n": false, "true false\n": true, "true true\n": true, "false true\n": true} {
		f := proc.NewFakeRunner()
		f.Script("podman inspect --type container --format {{.State.Running}} {{.State.Paused}} lever--w", proc.Result{Stdout: out})
		got, err := ContainerRunning(context.Background(), f, "lever--w")
		if err != nil || got != want {
			t.Fatalf("%q: got %v err %v, want %v", out, got, err, want)
		}
	}
	f := proc.NewFakeRunner()
	f.Script("podman", proc.Result{Stdout: "maybe\n"})
	if _, err := ContainerRunning(context.Background(), f, "lever--w"); err == nil {
		t.Fatal("an unexpected answer must be an error")
	}
	if _, err := ContainerRunning(context.Background(), f, "-rm"); err == nil {
		t.Fatal("a flag-shaped reference must be refused")
	}
	if live, err := ContainerRunning(context.Background(), failRunner{"Error: no such container lever--gone"}, "lever--gone"); err != nil || live {
		t.Fatalf("no container: live %v err %v, want false, nil", live, err)
	}
	if _, err := ContainerRunning(context.Background(), failRunner{"Error: cannot connect to podman"}, "lever--w"); err == nil {
		t.Fatal("an inspect failure must be an error, never \"not running\"")
	}
}

func TestLiveContainers(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("podman ps -a --format {{.Names}}\t{{.State}}", proc.Result{Stdout: "lever--a\texited\nlever--m\trunning\nlever--p\tpaused\nlever--c\tcreated\nlever--s\tstopping\nlever--n\tsomething new\n"})
	got, err := LiveContainers(context.Background(), f)
	if err != nil || strings.Join(got, ",") != "lever--m,lever--p,lever--s,lever--n" {
		t.Fatalf("got %q, %v", got, err)
	}
	f = proc.NewFakeRunner()
	f.Script("podman", proc.Result{Stdout: ""})
	if got, err := LiveContainers(context.Background(), f); err != nil || len(got) != 0 {
		t.Fatalf("none: got %q, %v", got, err)
	}
	f = proc.NewFakeRunner()
	f.Script("podman", proc.Result{Stdout: "garbled\n"})
	if _, err := LiveContainers(context.Background(), f); err == nil {
		t.Fatal("an unreadable line must be an error")
	}
	if _, err := LiveContainers(context.Background(), failRunner{"Error: cannot connect to podman"}); err == nil {
		t.Fatal("a podman failure must be an error, never \"none live\"")
	}
}

func TestLiveContainerStarts(t *testing.T) {
	const format = "podman ps -a --format {{.Names}}\t{{.State}}\t{{.ID}}\t{{.StartedAt}}\t{{.Pid}}"
	f := proc.NewFakeRunner()
	f.Script(format, proc.Result{Stdout: "lever--a\texited\tid1\t100\t0\nlever--m\trunning\tid2\t200\t42\nlever--n\tsomething new\tid3\t300\t43\n"})
	got, err := LiveContainerStarts(context.Background(), f)
	if err != nil || len(got) != 2 || got["lever--m"] != "id2 200 42" || got["lever--n"] != "id3 300 43" {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, bad := range []string{"garbled\n", "lever--m\trunning\t\t200\t42\n", "lever--m\trunning\tid2\t200\n"} {
		f = proc.NewFakeRunner()
		f.Script("podman", proc.Result{Stdout: bad})
		if _, err := LiveContainerStarts(context.Background(), f); err == nil {
			t.Fatalf("%q must be an error", bad)
		}
	}
	if _, err := LiveContainerStarts(context.Background(), failRunner{"Error: cannot connect to podman"}); err == nil {
		t.Fatal("a podman failure must be an error, never \"none live\"")
	}
}
