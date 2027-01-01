package guest

import (
	"context"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/proc"
)

func TestEnsureNestedVirtOn(t *testing.T) {
	for _, shape := range prefixShapes("lever-x") {
		t.Run(shape.name, func(t *testing.T) {
			f := proc.NewFakeRunner()
			f.Script(strings.Join(shape.rootPrefix, " "), proc.Result{})
			f.Script(strings.Join(shape.userPrefix, " "), proc.Result{})
			g := Guest{Host: f, UserPrefix: shape.userPrefix, RootPrefix: shape.rootPrefix, Machine: "lever-x"}
			if err := g.EnsureNestedVirt(context.Background(), true); err != nil {
				t.Fatal(err)
			}
			if len(f.Calls) != 1 {
				t.Fatalf("want 1 call (root), got %d: %+v", len(f.Calls), f.Calls)
			}
			root := f.Calls[0].Args[len(f.Calls[0].Args)-1]
			for _, want := range []string{"test -c /dev/kvm", KVMUdevRulePath, `KERNEL=="kvm", MODE="0666"`, "chmod 0666 /dev/kvm"} {
				if !strings.Contains(root, want) {
					t.Errorf("root script missing %q:\n%s", want, root)
				}
			}
			if !equalPrefix(f.Calls[0].Args, shape.rootPrefix[1:]) {
				t.Errorf("call 0 must use the root prefix %v, got %v", shape.rootPrefix, f.Calls[0].Args)
			}
		})
	}
}

func TestEnsureNestedVirtOffRemoves(t *testing.T) {
	for _, shape := range prefixShapes("lever-x") {
		t.Run(shape.name, func(t *testing.T) {
			f := proc.NewFakeRunner()
			f.Script(strings.Join(shape.rootPrefix, " "), proc.Result{})
			f.Script(strings.Join(shape.userPrefix, " "), proc.Result{})
			g := Guest{Host: f, UserPrefix: shape.userPrefix, RootPrefix: shape.rootPrefix, Machine: "lever-x"}
			if err := g.EnsureNestedVirt(context.Background(), false); err != nil {
				t.Fatal(err)
			}
			if len(f.Calls) != 1 {
				t.Fatalf("want 1 call, got %d", len(f.Calls))
			}
			root := f.Calls[0].Args[len(f.Calls[0].Args)-1]
			for _, want := range []string{"rm -f " + KVMUdevRulePath, "chmod 0660 /dev/kvm", "exit 0"} {
				if !strings.Contains(root, want) {
					t.Errorf("off root script missing %q:\n%s", want, root)
				}
			}
			if strings.Contains(root, "0666") || strings.Contains(root, "exit 4") {
				t.Errorf("off root script must not grant or require /dev/kvm:\n%s", root)
			}
		})
	}
}

func TestEnsureNestedVirtNoKVMError(t *testing.T) {
	shape := prefixShapes("lever-x")[1]
	f := proc.NewFakeRunner()
	// FakeRunner returns a nil error for a non-zero Code (proc/runner.go:246),
	// so EnsureNestedVirt must check res.Code itself. Only the root prefix is
	// scripted: the lima-shaped root key extends the user key, and FakeRunner
	// matches keys in random map order, so scripting both is ambiguous. An
	// unscripted user call would error, so a nil result cannot hide a skip.
	f.Script(strings.Join(shape.rootPrefix, " "), proc.Result{Code: 4, Stderr: "no /dev/kvm"})
	g := Guest{Host: f, UserPrefix: shape.userPrefix, RootPrefix: shape.rootPrefix, Machine: "lever-x"}
	err := g.EnsureNestedVirt(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "lever destroy") {
		t.Fatalf("want the recreate instruction, got %v", err)
	}
}
