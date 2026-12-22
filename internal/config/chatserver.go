package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/identity"
	"gopkg.in/yaml.v3"
)

// ChatServerFile is a central chat server's config, chat-server.yaml (plan
// 1.2, 2.4). The server is started by its operator with
// `lever chat serve --config chat-server.yaml`; lever apply never manages
// it. Each instance it serves is pinned as an instance pins its server: a
// card file and the fingerprint its operator sent by another channel.
//
//	listen: 0.0.0.0:7443
//	state: /var/lib/lever-chat
//	name: relay
//	description: ""
//	instances:
//	  - card: home-lab.card.json
//	    fingerprint: "3f2a 91c0 77de 0b14 5a6e c2d1 08f3 e4b9"
//	    quota: {posts: 2000, bytes_mib: 16, rooms: 256, store_mib: 256}
//	shared: {store_mib: 1024}
type ChatServerFile struct {
	// Listen is the TCP address, host:port.
	Listen string
	// State is the server's state directory (absolute): its identity, its
	// lock and each instance's store.
	State string
	// Name and Description are the text of the server's card.
	Name, Description string
	// Instances are the pinned instance cards, verified, with their quotas.
	Instances []ChatServerInstance
	// Requests: an unknown instance may connect and ask to be served.
	Requests bool
	// AdminListen is the loopback ip:port of the admin web page; "" is off.
	AdminListen string
	// SharedStoreMiB is the size of the shared rooms' store in MiB; 0 is
	// the server's default.
	SharedStoreMiB int
}

// ChatServerInstance is one pinned instance and its quota. A quota field
// left out of the file is 0 here: the caller fills the default.
type ChatServerInstance struct {
	Card  identity.Card
	Quota ChatServerQuota
}

// ChatServerQuota is an instance's quota as chat-server.yaml sets it; 0 is
// "the default". The connections of an instance are not set here: the
// client opens up to 4 and the server allows 4 (plan 1.6).
type ChatServerQuota struct {
	Posts    int `yaml:"posts"`
	BytesMiB int `yaml:"bytes_mib"`
	Rooms    int `yaml:"rooms"`
	StoreMiB int `yaml:"store_mib"`
}

type chatServerYAML struct {
	Listen      string               `yaml:"listen"`
	State       string               `yaml:"state"`
	Name        string               `yaml:"name"`
	Description string               `yaml:"description"`
	Instances   []chatServerInstYAML `yaml:"instances"`
	// Requests lets an instance the server does not know connect and send a
	// connection request, which waits for the operator to approve it.
	Requests bool `yaml:"requests"`
	// AdminListen is a loopback ip:port for the admin web page; off when empty.
	AdminListen string `yaml:"admin_listen"`
	// Shared is the shared rooms' store.
	Shared *chatServerSharedYAML `yaml:"shared"`
}

type chatServerSharedYAML struct {
	StoreMiB int `yaml:"store_mib"`
}

type chatServerInstYAML struct {
	Card        string           `yaml:"card"`
	Fingerprint string           `yaml:"fingerprint"`
	Quota       *ChatServerQuota `yaml:"quota"`
}

// chatServerFileRemoved makes LoadChatServer refuse every file; the code
// below the refusal is deleted with the standalone server.
const chatServerFileRemoved = true

// maxChatServerFile bounds chat-server.yaml, and maxChatInstances the
// instances it pins.
const (
	maxChatServerFile = 1 << 20
	maxChatInstances  = 64
	maxQuotaValue     = 1 << 20
)

// LoadChatServer reads chat-server.yaml strictly: an unknown or repeated
// key, a missing field or a bad value fails the load. Card paths are
// relative to the file's directory; each card is read without following a
// final symbolic link, must verify as an instance card, and must match its
// fingerprint. Two cards with one UUID or one key fail the load.
//
// A chat-server.yaml is refused: the standalone server was removed.
func LoadChatServer(path string) (*ChatServerFile, error) {
	if chatServerFileRemoved {
		return nil, fmt.Errorf("config: %s: chat-server.yaml was removed: run the chat server on a hub: hub: with chat.serve in its lever.yaml, started by lever hub serve", path)
	}
	b, err := readSmallFile(path, maxChatServerFile)
	if err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	var y chatServerYAML
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&y); err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("config: %s: one YAML document only", path)
	}
	out := &ChatServerFile{Listen: y.Listen, State: y.State, Name: y.Name, Description: y.Description, Requests: y.Requests, AdminListen: y.AdminListen}
	if host, port, err := net.SplitHostPort(y.Listen); err != nil || port == "" {
		return nil, fmt.Errorf("config: %s: listen %q must be host:port", path, y.Listen)
	} else if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return nil, fmt.Errorf("config: %s: listen %q has no valid port", path, y.Listen)
	} else if host != "" && net.ParseIP(host) == nil {
		return nil, fmt.Errorf("config: %s: listen %q must name an IP address, not a host name", path, y.Listen)
	}
	if y.AdminListen != "" {
		host, port, err := net.SplitHostPort(y.AdminListen)
		ip := net.ParseIP(host)
		if n, perr := strconv.Atoi(port); err != nil || perr != nil || n < 1 || n > 65535 || ip == nil || !ip.IsLoopback() {
			return nil, fmt.Errorf("config: %s: admin_listen %q must be a loopback ip and port (127.0.0.1:7444 or [::1]:7444): the page has no TLS; reach it through an SSH tunnel", path, y.AdminListen)
		}
		if y.AdminListen == y.Listen {
			return nil, fmt.Errorf("config: %s: admin_listen must differ from listen", path)
		}
	}
	if y.Shared != nil {
		if y.Shared.StoreMiB < 1 || y.Shared.StoreMiB > maxQuotaValue {
			return nil, fmt.Errorf("config: %s: shared.store_mib must be 1 to %d", path, maxQuotaValue)
		}
		out.SharedStoreMiB = y.Shared.StoreMiB
	}
	if y.State == "" || !filepath.IsAbs(y.State) || filepath.Clean(y.State) != y.State {
		return nil, fmt.Errorf("config: %s: state must be a clean absolute path", path)
	}
	if err := identity.CheckText("name", y.Name, identity.MaxName); err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	if err := identity.CheckText("description", y.Description, identity.MaxDescription); err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	if len(y.Instances) == 0 && !y.Requests {
		return nil, fmt.Errorf("config: %s: instances must pin at least one instance card, or set requests: true", path)
	}
	if len(y.Instances) > maxChatInstances {
		return nil, fmt.Errorf("config: %s: at most %d instances", path, maxChatInstances)
	}
	base := filepath.Dir(path)
	pins := make([]identity.Pin, 0, len(y.Instances))
	for i, in := range y.Instances {
		what := fmt.Sprintf("config: %s: instances[%d]", path, i)
		if in.Card == "" || in.Fingerprint == "" {
			return nil, fmt.Errorf("%s needs card and fingerprint", what)
		}
		if !fingerprintRE.MatchString(in.Fingerprint) {
			return nil, fmt.Errorf("%s: the fingerprint must be eight groups of four lower-case hex digits separated by single spaces", what)
		}
		p := in.Card
		if !filepath.IsAbs(p) {
			p = filepath.Join(base, p)
		}
		raw, err := readCardFile(p)
		if err != nil {
			return nil, fmt.Errorf("%s: card %q: %w", what, in.Card, err)
		}
		c, err := identity.ParseCard(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: card %q: %w", what, in.Card, err)
		}
		if c.Kind != identity.KindInstance {
			return nil, fmt.Errorf("%s: card %q is a card of kind %q, not of an instance", what, in.Card, c.Kind)
		}
		if c.Fingerprint() != in.Fingerprint {
			return nil, fmt.Errorf("%s: card %q does not match its fingerprint; get the instance's fingerprint from its operator by another channel", what, in.Card)
		}
		var q ChatServerQuota
		if in.Quota != nil {
			q = *in.Quota
			for _, v := range []int{q.Posts, q.BytesMiB, q.Rooms, q.StoreMiB} {
				if v < 0 || v > maxQuotaValue {
					return nil, fmt.Errorf("%s: a quota is at most %d (0 or left out: the default)", what, maxQuotaValue)
				}
			}
		}
		pins = append(pins, c.Pin())
		out.Instances = append(out.Instances, ChatServerInstance{Card: c, Quota: q})
	}
	if err := identity.CheckPins(pins); err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	return out, nil
}

// readSmallFile reads a regular file of at most max bytes that is no
// symbolic link and that neither its group nor others may write: the file
// names who may reach the server. O_NONBLOCK: a FIFO does not hang the
// open; the regular-file check then refuses it.
func readSmallFile(p string, max int64) ([]byte, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|hostledger.ONoFollow|syscall.O_NONBLOCK, 0)
	if err != nil {
		if fi, lerr := os.Lstat(p); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("is a symbolic link; name the file itself")
		}
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("is not a regular file")
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("is writable by its group or others (mode %04o); chmod go-w it", fi.Mode().Perm())
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("is over %d bytes", max)
	}
	return b, nil
}
