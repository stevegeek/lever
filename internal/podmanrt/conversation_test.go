package podmanrt

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// A conversation goes into the new home before anything of the agent's
// runs, and its first start continues it.
func TestStartContinuesAConversation(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.StartShaped(ctx, startOpts("s-aaaaaa"), KindSpawned, Shape{Conversation: strings.NewReader("transcript")}); err != nil {
		t.Fatal(err)
	}
	steps := g.steps()
	home, put, create := slices.Index(steps, "ensure-home"), slices.Index(steps, "conversation"), slices.Index(steps, "create")
	if home < 0 || put < home || create < put {
		t.Fatalf("steps %q", steps)
	}
	c := g.callsOf("conversation")[0]
	if c.stdin != "transcript" || !slices.Contains(c.argv, r.HomeDir("s-aaaaaa")) || c.argv[len(c.argv)-1] != "install" {
		t.Fatalf("%q %q", c.argv[5:], c.stdin)
	}
	if sf := lastStart(t, g); sf.Mode != ModeContinue || sf.Task != "do the thing" {
		t.Fatalf("%+v", sf)
	}
}

// A failure leaves no record and no home with the transcript in it.
func TestStartWithAConversationIsUndone(t *testing.T) {
	for _, step := range []string{"conversation", "create"} {
		r, g, _ := verbRuntime(t)
		g.fail[step] = 15
		if err := r.StartShaped(context.Background(), startOpts("s-aaaaaa"), KindSpawned, Shape{Conversation: strings.NewReader("x")}); err == nil {
			t.Fatalf("%s: started", step)
		}
		noRecord(t, r, "s-aaaaaa")
		if len(g.callsOf("remove-home")) != 1 {
			t.Errorf("%s: steps %q", step, g.steps())
		}
	}
	// One that already has a record keeps its home.
	r, g, _ := verbRuntime(t)
	if err := r.Start(context.Background(), startOpts("s-aaaaaa")); err != nil {
		t.Fatal(err)
	}
	if err := r.StartShaped(context.Background(), startOpts("s-aaaaaa"), KindSpawned, Shape{Conversation: strings.NewReader("x")}); err == nil || len(g.callsOf("remove-home"))+len(g.callsOf("conversation")) != 0 {
		t.Fatalf("%v: steps %q", err, g.steps())
	}
}
