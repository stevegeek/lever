package config

import (
	"strings"
	"testing"
)

func TestSessionsMaxTotal(t *testing.T) {
	for _, c := range []struct {
		size, total string
		want        int64
		bad         string
	}{
		{"", "", 20 << 30, ""},
		{"", "512MiB", 512 << 20, ""},
		{"", "511MiB", 0, "twice max_size"},
		{"", "2GiB", 2 << 30, ""},
		{"", "100MiB", 0, "twice max_size"},
		{"10MiB", "100MiB", 100 << 20, ""},
		{"", "lots", 0, "max_total"},
		{"", "0MiB", 0, "max_total"},
		{"", "999999999GiB", 0, "max_total"},
	} {
		l, err := Worker{Sessions: WorkerSessions{MaxSize: c.size, MaxTotal: c.total}}.SessionLimits()
		if c.bad == "" && (err != nil || l.MaxTotal != c.want) || c.bad != "" && (err == nil || !strings.Contains(err.Error(), c.bad)) {
			t.Errorf("max_size %q max_total %q: %d %v", c.size, c.total, l.MaxTotal, err)
		}
	}
}
