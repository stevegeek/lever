package remoteproxy

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCleanActivity(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"plain", "a\nb", "a\nb"},
		{"csi", "\x1b[31mred\x1b[0m \x1b[2J\x1b[?1049h", "red"},
		{"osc bel", "x\x1b]0;title\x07y", "xy"},
		{"osc st", "x\x1b]8;;https://evil.test\x1b\\link\x1b]8;;\x1b\\y", "xlinky"},
		{"dcs", "x\x1bP1;2|data\x1b\\y", "xy"},
		{"c1 csi", "x\u009b31my", "xy"},
		{"c1 osc", "x\u009d0;t\u009cy", "xy"},
		{"two char", "x\x1b(By\x1b7z", "xyz"},
		{"controls", "a\x00b\x08c\rd\x7fe\u0085f", "abcdef"},
		{"bidi", "a\u202eb\u2066c\u200fd\u2028e\ufefff", "abcdef"},
		{"tab kept", "a\tb", "a\tb"},
		{"trailing blanks", "  \n\na  \t\nb \n \n\n", "a\nb"},
		{"markup is text", "<img src=x onerror=alert(1)>", "<img src=x onerror=alert(1)>"},
		{"unterminated osc ends with its line", "a\x1b]0;forever\nnext", "a\nnext"},
		{"8-bit osc cannot hide later lines", "line1\nosc:\u009d hidden?\ncsi:\u009b x\nTOOL CALL: rm -rf /\nlast\n", "line1\nosc:\ncsi:\nTOOL CALL: rm -rf /\nlast"},
		{"8-bit csi keeps the newlines", "a\u009b\n\n\n1234\nZZ\n", "a\n\n\n1234\nZZ"},
		{"dcs start alone", "a\u0090b\nc", "a\nc"},
		{"bare escape keeps its newline", "a\x1b\nb", "a\nb"},
		{"long sequence ends", "a\x1b]" + strings.Repeat("x", activityEscapeRunes-1) + "visible", "avisible"},
		{"other format characters", "a\u00adb\u200dc\U000e0041d\u180ee", "abcde"},
	} {
		got, trunc := cleanActivity(tc.in)
		if got != tc.want || trunc {
			t.Errorf("%s: %q (truncated %v), want %q", tc.name, got, trunc, tc.want)
		}
	}
	// Lines: the last activityMaxLines.
	var b strings.Builder
	for i := range activityMaxLines + 50 {
		b.WriteString("l")
		b.WriteString(strings.Repeat("x", i%7))
		b.WriteString("\n")
	}
	got, trunc := cleanActivity(b.String())
	// Older lines past the line cap go without the truncated mark.
	if n := strings.Count(got, "\n") + 1; n != activityMaxLines || trunc {
		t.Fatalf("%d lines truncated %v", n, trunc)
	}
	// One long line is cut by runes, never inside a character.
	got, trunc = cleanActivity(strings.Repeat("é", activityLineRunes+10))
	if utf8.RuneCountInString(got) != activityLineRunes+1 || !strings.HasSuffix(got, "…") || !trunc || !utf8.ValidString(got) {
		t.Fatalf("long line: %d runes truncated %v", utf8.RuneCountInString(got), trunc)
	}
	// Bytes: the tail that fits.
	line := strings.Repeat("y", 1000)
	got, trunc = cleanActivity(strings.Repeat(line+"\n", 200) + "last")
	if len(got) > activityMaxBytes || !strings.HasSuffix(got, "\nlast") || !trunc {
		t.Fatalf("bytes: %d truncated %v", len(got), trunc)
	}
	// Invalid UTF-8 never survives.
	if got, _ := cleanActivity("a\xffb"); !utf8.ValidString(got) {
		t.Fatalf("invalid utf-8: %q", got)
	}
}
