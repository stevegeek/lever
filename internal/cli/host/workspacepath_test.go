package host

import (
	"context"
	"errors"
	"testing"
)

type fakeProjectConfig struct {
	vals    map[string]string
	getErr  error
	setErr  error
	sets    int
	lastDir string
}

func (f *fakeProjectConfig) ConfigGetProject(_ context.Context, dir, key string) (string, error) {
	f.lastDir = dir
	return f.vals[key], f.getErr
}

func (f *fakeProjectConfig) ConfigSetProject(_ context.Context, dir, key, value string) error {
	f.lastDir = dir
	if f.setErr != nil {
		return f.setErr
	}
	f.sets++
	f.vals[key] = value
	return nil
}

func TestEnsureWorkspacePath(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		cur      string
		wantSets int
	}{
		{"unset", "", 1},
		{"another path", "/home/scion/.scion/project-configs/lever__1", 1},
		{"already the tree", "/lever", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeProjectConfig{vals: map[string]string{"workspace_path": tc.cur}}
			if err := ensureWorkspacePath(ctx, f, "/lever"); err != nil {
				t.Fatal(err)
			}
			if f.sets != tc.wantSets || f.vals["workspace_path"] != "/lever" || f.lastDir != "/lever" {
				t.Fatalf("sets %d, value %q, dir %q", f.sets, f.vals["workspace_path"], f.lastDir)
			}
		})
	}
	boom := errors.New("boom")
	if err := ensureWorkspacePath(ctx, &fakeProjectConfig{vals: map[string]string{}, getErr: boom}, "/lever"); !errors.Is(err, boom) {
		t.Fatalf("read failure: %v", err)
	}
	if err := ensureWorkspacePath(ctx, &fakeProjectConfig{vals: map[string]string{}, setErr: boom}, "/lever"); !errors.Is(err, boom) {
		t.Fatalf("write failure: %v", err)
	}
}
