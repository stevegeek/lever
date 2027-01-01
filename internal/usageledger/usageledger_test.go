package usageledger

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/hostledger"
)

func day(s string, h int) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t.Add(time.Duration(h) * time.Hour)
}

func TestAppendReadSummarize(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage")
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []Record{
		{At: day("2026-11-28", 23), Agent: "manager", Model: "opus", Status: 200, Complete: true, Input: 10, Output: 5, CacheRead: 100},
		{At: day("2026-11-29", 1), Agent: "manager", Model: "opus", Status: 200, Complete: true, Input: 1, Output: 2, CacheWrite: 30, CacheWrite1h: 20},
		{At: day("2026-11-29", 2), Agent: "alpha", Model: "sonnet", Status: 200, Input: 4},
		{At: day("2026-11-29", 3), Agent: "alpha", Status: 429},
		{At: day("2026-11-30", 1), Agent: "alpha", Model: "sonnet", Status: 200, Complete: true, Output: 7},
	} {
		if err := l.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"2026-11-28.jsonl", "2026-11-29.jsonl", "2026-11-30.jsonl"} {
		fi, err := os.Stat(filepath.Join(dir, n))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", n, fi, err)
		}
	}

	s, err := Summarize(dir, day("2026-11-29", 0), day("2026-11-30", 0), []string{ByAgent, ByModel})
	if err != nil {
		t.Fatal(err)
	}
	if s.Total.Calls != 3 || s.Total.ErrorCalls != 1 || s.Total.Incomplete != 1 || s.Total.Tokens() != 1+2+30+4 {
		t.Fatalf("total %+v", s.Total)
	}
	if len(s.Rows) != 3 || s.Rows[0].Agent != "manager" || s.Rows[0].Tokens() != 33 || s.Rows[0].CacheWrite1h != 20 {
		t.Fatalf("rows %+v", s.Rows)
	}
	for _, r := range s.Rows {
		if r.Agent == "alpha" && r.Model == "-" && (r.ErrorCalls != 1 || r.Calls != 1) {
			t.Fatalf("error row %+v", r)
		}
	}

	s, err = Summarize(dir, time.Time{}, time.Time{}, []string{ByDay})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Rows) != 3 || s.Rows[0].Day != "2026-11-28" || s.Rows[2].Day != "2026-11-30" || s.Total.Calls != 5 {
		t.Fatalf("by day %+v", s.Rows)
	}
}

func TestPrune(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage")
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"2026-01-01", "2026-06-01", "2026-11-29"} {
		if err := l.Append(Record{At: day(d, 1), Agent: "a", Status: 200}); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600)
	n, err := Prune(dir, day("2026-11-30", 0), 100*24*time.Hour)
	if err != nil || n != 2 {
		t.Fatalf("pruned %d, %v", n, err)
	}
	ents, _ := os.ReadDir(dir) // the kept day, notes.txt and the append lock
	if len(ents) != 3 {
		t.Fatalf("left %v", ents)
	}
}

func TestReadRefusesUnsafeDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	os.Chmod(dir, 0o777)
	err := Read(dir, time.Time{}, time.Time{}, func(Record) {})
	if !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("err %v", err)
	}
	if _, err := Open(dir); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("open %v", err)
	}
	if err := Read(filepath.Join(t.TempDir(), "absent"), time.Time{}, time.Time{}, func(Record) { t.Fatal("record") }); err != nil {
		t.Fatal(err)
	}
}

func TestParseBy(t *testing.T) {
	got, err := ParseBy(" agent,day,agent ")
	if err != nil || len(got) != 2 || got[0] != ByAgent || got[1] != ByDay {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := ParseBy("cost"); err == nil {
		t.Fatal("cost accepted")
	}
}

// A day whose only file is its .1 (a crash between rotate and append) is
// still read and pruned.
func TestOrphanRotatedDay(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage")
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(Record{At: day("2026-01-02", 1), Agent: "a", Status: 200, Input: 4}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "2026-01-02.jsonl")
	if err := os.Rename(p, p+".1"); err != nil {
		t.Fatal(err)
	}
	s, err := Summarize(dir, time.Time{}, time.Time{}, nil)
	if err != nil || s.Total.Input != 4 {
		t.Fatalf("%+v %v", s.Total, err)
	}
	if n, err := Prune(dir, day("2026-11-30", 0), 30*24*time.Hour); err != nil || n != 1 {
		t.Fatalf("pruned %d %v", n, err)
	}
	if _, err := os.Stat(p + ".1"); !os.IsNotExist(err) {
		t.Fatalf(".1 left: %v", err)
	}
}
