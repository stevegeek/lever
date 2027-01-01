package broker

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/jailabi"
)

// A resume of an agent on an image built for another lever moves it to its
// template's image when that one fits, and is refused, changing nothing, when
// it does not.
func TestResumeWithAnotherJailABI(t *testing.T) {
	const old = "lever.local/old:1"
	want := strconv.Itoa(jailabi.JailABI)
	for _, c := range []struct {
		what   string
		image  string // the record's
		abi    map[string]string
		err    error
		moved  bool
		says   string // a refusal's text
		reason string // ReasonImageOutdated when unset
	}{
		{what: "the same ABI", image: old, abi: map[string]string{old: want}},
		{what: "no label", image: old},
		{what: "an unreadable label", image: old, abi: map[string]string{old: "none"}},
		{what: "another ABI, and the template's fits", image: old, abi: map[string]string{old: "7", fakeRecordImage: want}, moved: true},
		{what: "the template's is another ABI too", image: old, abi: map[string]string{old: "7", fakeRecordImage: "8"}, says: "so was the one config names now"},
		{what: "the template's has no label", image: old, abi: map[string]string{old: "7"}, says: "so was the one config names now"},
		{what: "the template's is not loaded", image: old, abi: map[string]string{old: "7", fakeRecordImage: "none"}, says: "is not loaded"},
		{what: "on the template's own old image", image: fakeRecordImage, abi: map[string]string{fakeRecordImage: "7"}, says: "rebuild it"},
		{what: "its container is still there", image: old, abi: map[string]string{old: "7", fakeRecordImage: want}, err: agentrt.ErrAgentRunning, says: "could not be moved", reason: ReasonRuntimeError},
		{what: "another verb holds it", image: old, abi: map[string]string{old: "7", fakeRecordImage: want}, err: agentrt.ErrAgentBusy, says: "shortly", reason: ReasonBusy},
	} {
		t.Run(c.what, func(t *testing.T) {
			e := newSpawnEnv(t, AgentsState{})
			name, _ := suspendedSpawn(t, e)
			e.rt.agents[testInstanceProject][0].Image = c.image
			e.rt.abi, e.rt.reimageErr = c.abi, c.err
			code, reason, body := resume(t, e, name)
			if resumed := passedChecks(e, name); resumed != (c.says == "") {
				t.Fatalf("resumed %v: %d %s %s", resumed, code, reason, body)
			}
			if got := slices.Equal(e.rt.reimaged, []string{name + " " + fakeRecordImage}); got != c.moved {
				t.Fatalf("reimaged %q", e.rt.reimaged)
			}
			if c.says != "" && (code == http.StatusOK || reason != cmp.Or(c.reason, ReasonImageOutdated) || !strings.Contains(body, c.says)) {
				t.Fatalf("%d %s %s", code, reason, body)
			}
		})
	}
}
