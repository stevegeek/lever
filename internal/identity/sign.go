package identity

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// Each signed byte string starts with its own line, so a signature made for
// one use (a card, a message, an imported row) is never accepted for
// another, nor confused with TLS 1.3's own prefixed transcript.
const (
	msgDomain    = "lever-msg-v1\n" // a message without files
	filesDomain  = "lever-msg-v2\n" // a message with files
	importDomain = "lever-import-v1\n"
)

// signedTime is RFC 3339 with nine fraction digits, in UTC: a fixed width,
// so one instant has one spelling.
const signedTime = "2006-01-02T15:04:05.000000000Z07:00"

// MessageFields are what a message signature covers. Every id and party in
// it is in the full form of package ids.
type MessageFields struct {
	ID   string
	Room string
	From string
	To   []string
	Kind string
	Tier string
	Time time.Time
	Text string
	// Files are the files the message carries, in its order.
	Files []File
}

// File is one file of a message: a reference to bytes the chat server
// holds. A reader checks the bytes it fetches against Size and SHA256.
type File struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"` // 64 lower-case hex digits
	// NoPreview is the sending instance's word that the file is not to be
	// shown in place, only downloaded.
	NoPreview bool `json:"no_preview,omitempty"`
}

// ImportFields are what an imported row's signature covers.
type ImportFields struct {
	ID   string
	Room string
	From string
	Time time.Time
	Text string
}

// MessageBytes is the byte string a message signature covers:
//
//	lever-msg-v1\n<id>\n<room>\n<from>\n<to, comma-joined>\n<kind>\n<tier>\n<time>\n<hex sha256 of the text>
//
// With files the first line is lever-msg-v2 and one line follows,
//
//	\n<hex sha256 of FilesBytes>
//
// so files can be neither taken from a signed message nor added to one.
// It does not validate; VerifyMessage refuses fields that could make it
// ambiguous.
func MessageBytes(m MessageFields) []byte {
	domain, files := msgDomain, ""
	if len(m.Files) > 0 {
		domain, files = filesDomain, "\n"+textHash(string(FilesBytes(m.Files)))
	}
	return []byte(domain + m.ID + "\n" + m.Room + "\n" + m.From + "\n" + strings.Join(m.To, ",") + "\n" +
		m.Kind + "\n" + m.Tier + "\n" + m.Time.UTC().Format(signedTime) + "\n" + textHash(m.Text) + files)
}

// FilesBytes is the canonical encoding of a message's files that its
// signature covers: how many there are, then each one's fields in order,
//
//	<count>\n(<length of name>:<name>\n<size>\n<length of sha256>:<sha256>\n<no_preview: 0 or 1>\n)*
//
// Every text is preceded by its length in bytes, so no name, whatever it
// holds, makes one list read as another.
func FilesBytes(files []File) []byte {
	b := fmt.Appendf(nil, "%d\n", len(files))
	for _, f := range files {
		np := 0
		if f.NoPreview {
			np = 1
		}
		b = fmt.Appendf(b, "%d:%s\n%d\n%d:%s\n%d\n", len(f.Name), f.Name, f.Size, len(f.SHA256), f.SHA256, np)
	}
	return b
}

// ImportBytes is the byte string an imported row's signature covers:
//
//	lever-import-v1\n<id>\n<room>\n<from>\n<time>\n<hex sha256 of the text>
func ImportBytes(m ImportFields) []byte {
	return []byte(importDomain + m.ID + "\n" + m.Room + "\n" + m.From + "\n" +
		m.Time.UTC().Format(signedTime) + "\n" + textHash(m.Text))
}

func textHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// SignMessage signs m with the identity's key; the signature is standard
// base64.
func (i *Identity) SignMessage(m MessageFields) string { return i.sign(MessageBytes(m)) }

// SignImport signs an imported row with the identity's key.
func (i *Identity) SignImport(m ImportFields) string { return i.sign(ImportBytes(m)) }

func (i *Identity) sign(b []byte) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(i.priv, b))
}

// Verify reports whether sig (standard padded base64, 64 bytes) is key's
// signature over signed. A malformed key, a key of small order or a
// malformed signature is false.
func Verify(key ed25519.PublicKey, signed []byte, sig string) bool {
	if len(key) != ed25519.PublicKeySize || LowOrderKey(key) {
		return false
	}
	s, err := decodeB64(sig, ed25519.SignatureSize)
	if err != nil {
		return false
	}
	return ed25519.Verify(key, signed, s)
}

// VerifyMessage is Verify over MessageBytes(m), refusing first a field that
// holds a newline or a "to" entry that holds a comma (package ids refuses
// both in every id, so a well-formed message never has one).
func VerifyMessage(key ed25519.PublicKey, m MessageFields, sig string) bool {
	if hasNewline(m.ID, m.Room, m.From, m.Kind, m.Tier) {
		return false
	}
	for _, t := range m.To {
		if t == "" || strings.ContainsAny(t, ",\n") {
			return false
		}
	}
	return Verify(key, MessageBytes(m), sig)
}

// VerifyImport is Verify over ImportBytes(m), refusing first a field that
// holds a newline.
func VerifyImport(key ed25519.PublicKey, m ImportFields, sig string) bool {
	if hasNewline(m.ID, m.Room, m.From) {
		return false
	}
	return Verify(key, ImportBytes(m), sig)
}

func hasNewline(fields ...string) bool {
	for _, f := range fields {
		if strings.ContainsAny(f, "\n\r") {
			return true
		}
	}
	return false
}
