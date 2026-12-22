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
// file outside removedNamesAllowed.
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
		if p == "" || listedIn(p, removedNamesAllowed) {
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

// Every entry of the allow list names a tracked file or directory, so an
// entry outlives nothing it was for.
func TestRemovedNamesListsExist(t *testing.T) {
	_, files := trackedFiles(t)
	for _, e := range removedNamesAllowed {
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
