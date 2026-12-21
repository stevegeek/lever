package msgstore

import (
	"os"
	"path/filepath"
	"testing"
)

// A deleted room is gone from HasRoom, Usage and a read; the other rooms
// stay; deleting it twice is fine; a later post makes it afresh.
func TestDeleteRoom(t *testing.T) {
	s := open(t)
	for _, r := range []string{roomA, roomB} {
		if _, err := addMsg(s, Message{Room: r, From: op, Text: "hi"}); err != nil {
			t.Fatal(err)
		}
	}
	n0, b0, err := s.Usage()
	if err != nil || n0 != 2 {
		t.Fatalf("usage %d %v", n0, err)
	}
	if err := s.DeleteRoom(roomA); err != nil {
		t.Fatal(err)
	}
	if has, _ := s.HasRoom(roomA); has {
		t.Fatal("the deleted room has a directory")
	}
	n1, b1, err := s.Usage()
	if err != nil || n1 != 1 || b1 >= b0 {
		t.Fatalf("usage after the delete: %d %d (was %d) %v", n1, b1, b0, err)
	}
	if msgs, _, err := s.Page(roomA, 0, 0, 0); err != nil || len(msgs) != 0 {
		t.Fatalf("the deleted room reads %d messages, %v", len(msgs), err)
	}
	if msgs, _, err := s.Page(roomB, 0, 0, 0); err != nil || len(msgs) != 1 {
		t.Fatalf("the other room: %d %v", len(msgs), err)
	}
	if err := s.DeleteRoom(roomA); err != nil {
		t.Fatalf("twice: %v", err)
	}
	if err := s.DeleteRoom(""); err == nil {
		t.Fatal("a malformed room id")
	}
	if _, err := addMsg(s, Message{Room: roomA, From: op, Text: "again"}); err != nil {
		t.Fatal(err)
	}
	if msgs, _, _ := s.Page(roomA, 0, 0, 0); len(msgs) != 1 || msgs[0].Seq != 1 {
		t.Fatalf("the room made again: %+v", msgs)
	}
}

// Prune keeps the rooms keep accepts and removes every other directory,
// one with no room file included; files beside them stay.
func TestPrune(t *testing.T) {
	s := open(t)
	for _, r := range []string{roomA, roomB} {
		if _, err := addMsg(s, Message{Room: r, From: op, Text: "hi"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(s.dir, "0123456789abcdef0123456789abcdef"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, "note"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	n, unread, err := s.Prune(func(r string) bool { return r == roomB })
	if err != nil || n != 2 || unread != 0 {
		t.Fatalf("pruned %d, unread %d, %v", n, unread, err)
	}
	if has, _ := s.HasRoom(roomA); has {
		t.Fatal("a room keep refused stays")
	}
	if msgs, _, err := s.Page(roomB, 0, 0, 0); err != nil || len(msgs) != 1 {
		t.Fatalf("the kept room: %d %v", len(msgs), err)
	}
	if rooms, _, _ := s.Usage(); rooms != 1 {
		t.Fatalf("rooms after the prune: %d", rooms)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "note")); err != nil {
		t.Fatal("a file beside the rooms was removed")
	}
}

// Prune never removes a room on a doubt: a room file the checks refuse (a
// mode others may write, a link) or one that names another directory's
// room keeps its directory, counted as unread.
func TestPruneKeepsUnreadRooms(t *testing.T) {
	s := open(t)
	for _, r := range []string{roomA, roomB} {
		if _, err := addMsg(s, Message{Room: r, From: op, Text: "hi"}); err != nil {
			t.Fatal(err)
		}
	}
	// roomA's room file is writable by others: unreadable.
	if err := os.Chmod(filepath.Join(s.roomDir(roomA), roomFile), 0o666); err != nil {
		t.Fatal(err)
	}
	// roomB's room file is a link.
	rb := filepath.Join(s.roomDir(roomB), roomFile)
	target := filepath.Join(t.TempDir(), "room")
	if err := os.Rename(rb, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, rb); err != nil {
		t.Fatal(err)
	}
	// A directory whose room file names another room.
	odd := filepath.Join(s.dir, "0123456789abcdef0123456789abcdef")
	if err := os.Mkdir(odd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(odd, roomFile), []byte(roomA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n, unread, err := s.Prune(func(string) bool { return false })
	if err != nil || n != 0 || unread != 3 {
		t.Fatalf("pruned %d, unread %d, %v", n, unread, err)
	}
	for _, d := range []string{s.roomDir(roomA), s.roomDir(roomB), odd} {
		if _, err := os.Stat(d); err != nil {
			t.Fatalf("%s was removed", d)
		}
	}
}
