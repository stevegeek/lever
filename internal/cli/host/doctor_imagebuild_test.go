package host

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/apply"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/state"
)

func TestCheckTemplateImages(t *testing.T) {
	const ref = "lever.local/build-web:0123456789abcdef"
	app := &config.App{Templates: []config.Template{
		{Name: "web", ImageBuild: &config.ImageBuild{Context: "img", Ref: ref, Base: "lever.local/lever-claude:amd64"}},
		{Name: "plain"},
	}}
	st := state.State{Dir: t.TempDir()}
	spawned := broker.AgentsState{}
	held := func(held bool) func(context.Context, string) bool {
		return func(_ context.Context, r string) bool { return held && r == ref }
	}
	row := func(rows []checkResult) checkResult {
		t.Helper()
		if len(rows) != 1 {
			t.Fatalf("rows %+v", rows)
		}
		return rows[0]
	}
	// Not built, no log: missing.
	if r := row(checkTemplateImages(context.Background(), app, st, spawned, held(false))); r.ok || !strings.Contains(r.detail, "not built yet") || !strings.Contains(r.fix, "lever start") {
		t.Fatalf("%+v", r)
	}
	// A failed build leaves a log that says so.
	if err := os.MkdirAll(st.ImageBuildLogs(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(apply.BuildLogPath(st.ImageBuildLogs(), "web"), []byte("STEP 1\n== build failed: "+ref+": exit 1 ==\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := row(checkTemplateImages(context.Background(), app, st, spawned, held(false))); r.ok || !strings.Contains(r.detail, "failed") || !strings.Contains(r.detail, filepath.Base(st.ImageBuildLogs())) {
		t.Fatalf("%+v", r)
	}
	// Built: ok, on the base.
	if r := row(checkTemplateImages(context.Background(), app, st, spawned, held(true))); !r.ok || r.fix != "" || !strings.Contains(r.detail, "built: "+ref) || !strings.Contains(r.detail, "lever-claude:amd64") {
		t.Fatalf("%+v", r)
	}
	// A backend that cannot say adds no row.
	if rows := checkTemplateImages(context.Background(), app, st, spawned, nil); len(rows) != 0 {
		t.Fatalf("%+v", rows)
	}
}
