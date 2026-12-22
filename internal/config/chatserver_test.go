package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A chat-server.yaml, of the removed standalone server, is refused in one
// line that names the replacement, even one that would have loaded.
func TestLoadChatServerRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "chat-server.yaml")
	if err := os.WriteFile(p, []byte("listen: 127.0.0.1:7443\nstate: /var/lib/lever-chat\ninstances: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadChatServer(p)
	if err == nil || !strings.Contains(err.Error(), "chat-server.yaml was removed: run the chat server on a hub: hub: with chat.serve in its lever.yaml, started by lever hub serve") ||
		strings.Contains(err.Error(), "\n") {
		t.Fatalf("err %v", err)
	}
}
