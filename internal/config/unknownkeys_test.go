package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A key that is not one a template or a worker has would be ignored, and a
// misspelt egress would leave its agents open: the load refuses it.
func TestUnknownAgentKeysAreRefused(t *testing.T) {
	worker := strings.Replace(templateBase, "dir: workers/scratch}", "dir: workers/scratch, KEY}", 1)
	for name, tc := range map[string]struct{ body, want string }{
		"template typo":      {templateBase + sessionTmpl + "    egres: closed\n", `templates[session] has unknown key "egres"`},
		"template case":      {templateBase + sessionTmpl + "    Egress: closed\n", `unknown key "Egress"`},
		"template nested":    {templateBase + sessionTmpl + "    on_destroy: {worspace: keep}\n", `templates[session].on_destroy has unknown key "worspace"`},
		"template in a list": {templateBase + sessionTmpl + "    obtain: [{tool: db, op: read, oops: 1}]\n", `templates[session].obtain[0] has unknown key "oops"`},
		"merged":             {"x-base: &b\n  egres: closed\n" + templateBase + strings.Replace(sessionTmpl, "    prefix: s\n", "    prefix: s\n    <<: *b\n", 1), `unknown key "egres"`},
		"an alias":           {"x-list: &l\n  - {name: session, egres: closed}\n" + templateBase + "templates: *l\n", `unknown key "egres"`},
		"worker typo":        {strings.Replace(worker, "KEY", "recycleable: true", 1), `workers[scratch] has unknown key "recycleable"`},
		"worker egress":      {strings.Replace(worker, "KEY", "egres: closed", 1), `unknown key "egres"`},
		"worker input_root":  {strings.Replace(worker, "KEY", "input_root: x", 1), `unknown key "input_root"`},
	} {
		t.Run(name, func(t *testing.T) { rejectNoHost(t, tc.body, tc.want) })
	}
	// A merged map whose keys are all known loads.
	loadTemplates(t, "x-base: &b\n  idle_suspend: 2h\n"+templateBase+strings.Replace(sessionTmpl, "    prefix: s\n", "    prefix: s\n    <<: *b\n", 1))
}

var yamlBlockRE = regexp.MustCompile("(?s)```ya?ml\n(.*?)```")

// Every configuration in the docs and the examples holds known keys only.
func TestDocumentedConfigsHaveKnownKeys(t *testing.T) {
	checked := 0
	for _, root := range []string{"../../docs-site", "../../examples", "../../README.md"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			var docs []string
			b, err := os.ReadFile(p)
			switch {
			case err != nil:
				return err
			case strings.HasSuffix(p, ".yaml"):
				docs = []string{string(b)}
			case strings.HasSuffix(p, ".md"):
				for _, m := range yamlBlockRE.FindAllStringSubmatch(string(b), -1) {
					docs = append(docs, m[1])
				}
			}
			for _, doc := range docs {
				if strings.Contains(doc, "workers:") || strings.Contains(doc, "templates:") {
					checked++
				}
				if err := refuseUnknownBlockKeys([]byte(doc)); err != nil && strings.Contains(err.Error(), "config:") {
					t.Errorf("%s: %v", p, err)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if checked < 5 {
		t.Fatalf("only %d configs found: the walk is broken", checked)
	}
}

// A key an instance's config does not have at the top level, or in a
// rooms[] entry, is refused.
func TestUnknownTopAndRoomKeysAreRefused(t *testing.T) {
	rooms := "rooms:\n  - {name: plans, members: [app, scratch], KEY}\n"
	for name, tc := range map[string]struct{ body, want string }{
		"top typo":    {templateBase + "romos: []\n", `unknown top-level key "romos"`},
		"top case":    {templateBase + "Name: x\n", `unknown top-level key "Name"`},
		"top merged":  {"x-top: &t\n  egres: closed\n" + templateBase + "<<: *t\n", `unknown top-level key "egres"`},
		"room typo":   {templateBase + strings.Replace(rooms, "KEY", "shard: true", 1), `rooms[plans] has unknown key "shard"`},
		"room shared": {templateBase + strings.Replace(rooms, "KEY", "shared: true", 1), `rooms[plans] has unknown key "shared"`},
		"top ssh":     {templateBase + "ssh: {}\n", `unknown top-level key "ssh"`},
		// A list brought in by a top-level merge key is checked too.
		"room merged list":     {"x-b: &b\n  rooms:\n    - {name: plans, members: [app, scratch], member: [app]}\n" + templateBase + "<<: *b\n", `rooms[plans] has unknown key "member"`},
		"template merged list": {"x-t: &t\n  templates:\n    - {name: session, prefix: s, dir_root: sessions, egres: closed}\n" + templateBase + "<<: *t\n", `templates[session] has unknown key "egres"`},
	} {
		t.Run(name, func(t *testing.T) { rejectNoHost(t, tc.body, tc.want) })
	}
	// Every key App has loads, and an x- key holds anchors.
	app := loadTemplates(t, "x-anchors: {a: 1}\n"+templateBase+"status_line: false\n"+strings.Replace(rooms, ", KEY", ", people: []", 1))
	if len(app.Rooms) != 1 {
		t.Fatalf("rooms = %+v", app.Rooms)
	}
	for _, k := range []string{"name", "chat", "rooms", "remote", "tree_backup", "status_line", "hub"} {
		if !slices.Contains(appTopKeys, k) {
			t.Errorf("appTopKeys lacks %q: %v", k, appTopKeys)
		}
	}
}

// A key broker:, manager: or chat: does not have fails the load, in every form
// of the document: ignored, one that says who pays for the model would let
// the instance start and pay another way.
func TestUnknownBlockKeysAreRefused(t *testing.T) {
	head := "name: x\nbackend: orbstack\ntree: ./tree\n" // 3 lines
	for name, tc := range map[string]struct{ body, want string }{
		"broker":          {"manager: {}\nbroker:\n  api_key_file: key\n  llm_auth: subscription\n", `broker has unknown key "llm_auth" (line 7)`},
		"manager":         {"manager:\n  credential_file: /tok\nbroker:\n  api_key_file: key\n", `manager has unknown key "credential_file" (line 5)`},
		"merged":          {"x-m: &m {llm_auth: subscription}\nmanager:\n  <<: *m\n", `manager has unknown key "llm_auth" (line 4)`},
		"merged at top":   {"x-m: &m\n  broker: {llm_auth: subscription}\nmanager: {}\n<<: *m\n", `broker has unknown key "llm_auth" (line 5)`},
		"an alias":        {"x-m: &m {llm_auth: subscription}\nmanager: *m\n", `manager has unknown key "llm_auth"`},
		"an alias as key": {"description: &model llm_auth\nmanager:\n  *model : subscription\n", `manager has unknown key "llm_auth" (line 6)`},
		"in a worker":     {"manager: {}\ndescription: &dir llm_auth\nworkers:\n  - {name: a, dir: a, *dir : subscription}\n", `workers[a] has unknown key "llm_auth"`},
		"in messaging":    {"manager: {}\ndescription: &queue worker_to_worker\nbroker:\n  messaging: {*queue : true}\n", `unknown key "worker_to_worker"`},
		"in remote":       {"manager: {}\ndescription: &port landing\nremote: {*port : chat}\n", `unknown key "landing"`},
		"a merge tag":     {"manager:\n  !!merge llm_auth: subscription\n", `manager has unknown key "llm_auth"`},
		"a merge tag top": {"manager: {}\n!!merge ssh: {enabled: true}\n", `unknown top-level key "ssh"`},
		"a tool":          {"manager: {}\nbroker:\n  tools: [{name: db, oops: 1}]\n", `broker.tools[0] has unknown key "oops"`},
		"chat":            {"manager: {}\nchat:\n  hub: {}\n", `"hub"`},
		"chat.server":     {"manager: {}\nchat:\n  server: {url: \"https://x\", sokcet: /x}\n", `"sokcet"`},
	} {
		if _, err := LoadNoHostChecks(writeConfig(t, head+tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want %q", name, err, tc.want)
		}
	}
}
