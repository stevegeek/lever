package remoteproxy

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/mention"
)

// The page finds mentions and code by the server's rules (plan 3.3), so
// what it draws as code is exactly what holds no mention, and its "send to
// the whole room?" names the token the server refused. chatcore.js's
// mentionNames must answer as mention.Names does, on the package's own
// cases and on random text built from the characters the rules turn on.
func TestPageMentionsMatchServer(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed; the page's mention rules not compared")
	}
	long := strings.Repeat("a", 63)
	texts := []string{
		"@alice hi", "hi @alice", "hi\n@alice", "(@alice)", "alice@example.com", "x_@a", "x.@a", "x-@a", "x/@a", "x@@a", "9@a",
		"\u00e9@a", "jos\u00e9@example.com hi", "\u0301@a", "\u0663@a", "\u2011@a", "\u203f@a", "x\u200d@a", "\u00bb@a", ",@a", "@", "@ alice",
		"@-a", "\uff20alice", "@ci-fixer, go", "@ci-fixer- go", "@ci-fixer--x", "@Alice", "@" + long, "@" + long + "a", "@" + long + "-",
		"@" + long + "-x", "@" + long[:62] + "-b", "@alice.", "@alice:", "@alice!", "@alice\n", "@alice_x", "@ci/cd is green",
		"see @types/node", "@a@b", "@a.b", "@a\u00e9", "@ci\u2011fixer restart", "@ci\u200dfixer restart", "@ci\u200cfixer restart",
		"@ci-fix\u0435r restart", "@bob\u200bby hi", "@bob\u0301 hi", "hi @ci\u2011fixer", "@bob\u00bb hi", "@bob\u2014 hi",
		"@ci-/cd x", "hi @ci-/cd", "@ci--_x", "@ci-@b", "@ci-. go", `\@alice`, `\\@alice`, `hi \@alice and @bob`,
		"`@alice`", "`@alice` @bob", "`` @bob", "`x` @bob `@c`", "``@alice``", "``a`@alice``", "`@alice", "it`s @bob",
		"`x\n@alice`", "``a` @b `c``", "\\`@a\\`", "```\n@alice\n```\n@bob", "```go\n@alice\n", "a ```@alice``` b",
		" ```\n@alice", "~~~\n@alice\n~~~\n@bob", "~~~~py\n@alice\n~~~\n@x\n~~~~~ \n@bob", "````\n```\n@alice\n````\n@bob",
		"```\n~~~\n@alice\n```\n@bob", "```\n@alice\n``` x\n@y\n```\t\n@bob", "~~\n@alice", "```x``` @bob", "```x`\n@bob",
		"~~~x`\n@alice\n~~~\n@bob", "```\n@alice\n``` `\n@x\n```\n@bob", "~~~\n@alice", "@x ```\n@alice\n```",
		"@Bob and @bob and @BOB", "@a @b @a", "  \n\t@ci-fixr restart the deploy", "please @ci-fixr restart", "@ci/cd @a",
		"`@a` @b", "\\@a @b", "", "@ci_fixer restart", "@ci-fixer/ restart", "\u200d@ci-fixr restart", "\u200c @ci-fixr restart",
		"\ufeff@ci-fixr restart", "\u200b\n@ci-fixr restart", "\u200d@bob hi @bob", "@\u00e9lan go", "@" + long + "a go",
		"@" + long + long, "@-x go", "@ go", "@_x go", "x @ci_fixer", "`@ci_fixer`", "\ufe0f@ci-fixr go", "\u034f@ci-fixr go",
		"\u3164@ci-fixr go", "\u200b@ci-fixr go", "\u00ad\u180e\U000E0020 @ci-fixr go", "@\u200dci-fixr go",
		"@\ufe0f\u034fci-fixr go", "@\u200d go", "\u3164@bob hi @bob", "@\u200dbob hi @bob", "\U0001F600@bob", "@bob\U0001F600", "@b\U0001D400",
		"\U0001D400@bob", "a\r\n@bob", "```\r\n@bob\r\n```\r\n@carl",
	}
	// Random text from the characters the rules turn on.
	parts := []string{"@", "@", "a", "B", "9", "-", "_", ".", "/", "\\", "`", "``", "```", "~~~", "\n", " ", "\t", "\u00e9", "\u0435",
		"\u2011", "\u200d", "\u0301", "\u3164", "\ufeff", "\U0001F600", "bob", "ci-fixer", "x"}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 3000 {
		var b strings.Builder
		for range 1 + rng.IntN(14) {
			b.WriteString(parts[rng.IntN(len(parts))])
		}
		texts = append(texts, b.String())
	}
	type answer struct {
		Names []string `json:"names"`
		First string   `json:"first"`
		// Drawn are the mentions segments draws, from the page only.
		Drawn []string `json:"drawn,omitempty"`
	}
	want := make([]answer, len(texts))
	for i, s := range texts {
		names, first := mention.Names(s)
		want[i] = answer{Names: names, First: first}
	}
	in, err := json.Marshal(texts)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "in.json"), in, 0o600); err != nil {
		t.Fatal(err)
	}
	core, err := filepath.Abs("chatui/chatcore.js")
	if err != nil {
		t.Fatal(err)
	}
	script := `import { readFileSync } from 'node:fs';
const { mentionNames, segments } = await import(process.argv[1]);
const texts = JSON.parse(readFileSync(process.argv[2], 'utf8'));
// segments draws the same candidates as mentions when every name is in to.
const all = { has: () => true };
const drawn = (s) => {
  const seen = new Set();
  const out = [];
  for (const p of segments(s, all)) {
    if (p.kind !== 'mention') continue;
    const n = p.text.slice(1);
    if (!seen.has(n.toLowerCase())) { seen.add(n.toLowerCase()); out.push(n); }
  }
  return out;
};
process.stdout.write(JSON.stringify(texts.map((s) => ({ ...mentionNames(s), drawn: drawn(s) }))));`
	cmd := exec.Command(node, "--input-type=module", "-e", script, "file://"+core, filepath.Join(dir, "in.json"))
	cmd.Env = append(os.Environ(), "NODE_NO_WARNINGS=1")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var got []answer
	if err := json.Unmarshal(out, &got); err != nil || len(got) != len(texts) {
		t.Fatalf("node answered %d of %d: %v", len(got), len(texts), err)
	}
	bad := 0
	for i := range texts {
		if !slices.Equal(got[i].Names, want[i].Names) || got[i].First != want[i].First || !slices.Equal(got[i].Drawn, want[i].Names) {
			if bad++; bad <= 20 {
				t.Errorf("%q: page %q, %q, drawn %q; server %q, %q", texts[i], got[i].Names, got[i].First, got[i].Drawn, want[i].Names, want[i].First)
			}
		}
	}
}
