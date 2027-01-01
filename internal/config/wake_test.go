package config

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/identity"
)

// wake on a served instance: a program by its absolute path, with a bounded
// interval, and no other key.
func TestServeWake(t *testing.T) {
	load := func(wake string) (*App, error) {
		p, _ := serveHub(t, func(c identity.Card) string {
			b := serveBlock("100.64.0.5:7443")(c)
			at := strings.Index(b, "- {") + len("- {")
			return b[:at] + "wake: " + wake + ", " + b[at:]
		}, hubRemote)
		return LoadHubAware(p)
	}
	app, err := load(`{command: [/usr/local/bin/wake, lab]}`)
	if err != nil {
		t.Fatal(err)
	}
	if w := app.Chat.Serve.Instances[0].Wake; w == nil || fmt.Sprint(w.Command) != "[/usr/local/bin/wake lab]" || w.EffectiveMinInterval() != 5*time.Minute {
		t.Fatalf("%+v", w)
	}
	if app, err = load(`{command: [/bin/wake], min_interval: 90s}`); err != nil || app.Chat.Serve.Instances[0].Wake.EffectiveMinInterval() != 90*time.Second {
		t.Fatalf("%v", err)
	}
	for wake, want := range map[string]string{
		`{}`:                          "wake.command is a list",
		`{command: []}`:               "wake.command is a list",
		`{command: [wake]}`:           "absolute path",
		`{command: [/bin/w, "a\nb"]}`: "entry 2 must be",
		`{command: [/bin/w, "` + strings.Repeat("a", 1025) + `"]}`: "entry 2 must be",
		`{command: [/bin/w], min_interval: 59s}`:                   "wake.min_interval must be",
		`{command: [/bin/w], min_interval: 25h}`:                   "wake.min_interval must be",
		`{command: [/bin/w], min_interval: -5m}`:                   "wake.min_interval must be",
		`{command: [/bin/w], shell: true}`:                         `unknown key "shell"`,
	} {
		if _, err := load(wake); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.60s: %v (want %q)", wake, err, want)
		}
	}
}
