package test

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// removedNames are the names of the room model, the admin surface, the
// commands and files, and the room ids and keys that one chat system
// replaced (design 7). None may appear in a tracked Go, shell or Markdown
// file outside removedNamesAllowed and removedNamesPending.
var removedNames = []*regexp.Regexp{
	// The room model.
	regexp.MustCompile(`rooms\.Table|rooms\.New\(|PageRoom|roombook|bookRoom|bookJoin|HubJoin|SharedID|SharedSource|sharedBook|SharedOperator|SharedMember|SharedRooms|NamedRoom|namedPrefix|RoomBookDir|roomKind|sharedQuotaFor|foreignSender|checkMessage|HubName`),
	// The admin surface.
	regexp.MustCompile(`admin_socket|AdminSocket|RoomsAdmin|adminWeb|AdminToken|NewLocal|AdminListen|lever-chat-admin`),
	// Commands and files. The page's storage keys (lever-chat-open and
	// the like) are not matched: the word must be followed by a slash or
	// by a character other than a hyphen.
	regexp.MustCompile(`lever chat (serve|admin|card)|chat-server\.yaml|ChatServerFile|/v1/shared|/v1/connect|lever-chat/|lever-chat\b[^-]`),
	// Old room ids and keys.
	regexp.MustCompile(`dmPrefix|agentPrefix|pagePrefix|rooms\.DM\(|rooms\.AgentRoom\(|ParseDM|rooms\[\]\.shared|shared\.operators|chat\.hub|ChatHub|hubBlockKeys|HubPrefix|HubWhy|hubWhy|hubSnapshot|hubDiff`),
	// Jail text.
	regexp.MustCompile(`kind \(dm|Kind is dm|agentRoomKind|dm or agent room`),
}

// removedNamesAllowed may name them for good: the upgrade text, the
// refusals of the removed config keys, and this test.
var removedNamesAllowed = []string{
	"CHANGELOG.md",
	"internal/config/removedkeys.go",
	"internal/config/removedkeys_test.go",
	"tools/test/removed_names_test.go",
}

// removedNamesPending are files whose deletions are still to come, each
// with its owner (W13 has emptied its own); the owner removes its entries
// as it lands, and the list ends empty. A directory ends in "/".
var removedNamesPending = []string{
	// W11b: the broker's and the rooms package's old room model.
	"internal/broker/",
	"internal/rooms/",
	// W11b: what only the old model's tests still call: chatserver's
	// Listen with its shared book, sharedQuotaFor and the /v1/shared route,
	// and chatclient's NewLocal, Directory and SharedRoom/SharedMember.
	"internal/chatserver/hubrooms_test.go",
	"internal/chatserver/keyed_test.go",
	"internal/chatserver/matrix_test.go",
	"internal/chatserver/proto.go",
	"internal/chatserver/quota.go",
	"internal/chatserver/rooms.go",
	"internal/chatserver/server.go",
	"internal/chatserver/shared_test.go",
	"internal/chatserver/sharedrooms.go",
	"internal/chatclient/client.go",
	"internal/chatclient/client_test.go",
	"internal/chatclient/directory_test.go",
	"internal/chatclient/records_test.go",
	// W11b: NewLocalKeyed takes a name without NewLocal once NewLocal is
	// gone (the broker calls it too).
	"internal/chatclient/child_test.go",
	"internal/chatclient/keyed_test.go",
	"internal/brokerctl/chatsupervise.go",
	"internal/brokerctl/chatchild_test.go",
	"internal/cli/host/chatchild_test.go",
	// W11b: tests that still build the rooms table or an old dm id.
	"internal/brokerctl/rooms_test.go",
	"internal/upgrade1x/upgrade1x_test.go",
}

// removedNamesExts are the kinds of file the test reads.
var removedNamesExts = []string{".go", ".sh", ".md"}

// trackedFiles lists the repository's tracked files, or skips the test
// outside a git checkout.
func trackedFiles(t *testing.T) (string, []string) {
	t.Helper()
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Skip("not a git checkout")
	}
	dir := strings.TrimSpace(string(root))
	out, err := exec.Command("git", "-C", dir, "ls-files", "-z").Output()
	if err != nil {
		t.Skipf("git ls-files: %v", err)
	}
	return dir, strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")
}

func listedIn(p string, list []string) bool {
	for _, e := range list {
		if p == e || strings.HasSuffix(e, "/") && strings.HasPrefix(p, e) {
			return true
		}
	}
	return false
}

func TestNoRemovedChatNames(t *testing.T) {
	dir, files := trackedFiles(t)
	for _, p := range files {
		if p == "" || listedIn(p, removedNamesAllowed) || listedIn(p, removedNamesPending) {
			continue
		}
		if !slices.Contains(removedNamesExts, filepath.Ext(p)) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, p))
		if err != nil {
			if os.IsNotExist(err) {
				continue // deleted in the work tree
			}
			t.Fatal(err)
		}
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for n := 1; sc.Scan(); n++ {
			line := sc.Text()
			for _, re := range removedNames {
				if m := re.FindString(line); m != "" {
					t.Errorf("%s:%d: %q: %s", p, n, m, strings.TrimSpace(line))
					break
				}
			}
		}
	}
}

// Every entry of both lists names a tracked file or directory, so an
// entry outlives nothing it was for.
func TestRemovedNamesListsExist(t *testing.T) {
	_, files := trackedFiles(t)
	for _, e := range append(append([]string{}, removedNamesAllowed...), removedNamesPending...) {
		found := false
		for _, p := range files {
			if listedIn(p, []string{e}) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s names no tracked file", e)
		}
	}
}
