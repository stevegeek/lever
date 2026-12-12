package broker

import (
	"testing"
	"time"
)

func TestInitiateDecision(t *testing.T) {
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	ago := func(h ...float64) []time.Time {
		var out []time.Time
		for _, x := range h {
			out = append(out, now.Add(-time.Duration(x*float64(time.Hour))))
		}
		return out
	}
	for name, tc := range map[string]struct {
		maxOpen   int
		initiated []time.Time
		last      time.Time
		ok        bool
		next      time.Time
	}{
		// max_open 2, the default: one message, one reminder.
		"none":               {2, nil, time.Time{}, true, time.Time{}},
		"one fresh":          {2, ago(1), time.Time{}, false, now.Add(23 * time.Hour)},
		"one old = reminder": {2, ago(25), time.Time{}, true, time.Time{}},
		"two":                {2, ago(50, 25), time.Time{}, false, time.Time{}},
		"answered resets":    {2, ago(50, 25), now.Add(-time.Hour), true, time.Time{}},
		"answered then one":  {2, ago(50, 0.5), now.Add(-time.Hour), false, now.Add(-30*time.Minute + day)},
		"zero is one":        {0, ago(25), time.Time{}, false, time.Time{}},
		// max_open 1: no reminder.
		"1: none":            {1, nil, time.Time{}, true, time.Time{}},
		"1: one old":         {1, ago(100), time.Time{}, false, time.Time{}},
		"1: answered resets": {1, ago(100), now.Add(-time.Hour), true, time.Time{}},
		// max_open 4: each further message a follow_up_after after the last.
		"4: one fresh":          {4, ago(1), time.Time{}, false, now.Add(23 * time.Hour)},
		"4: two, last fresh":    {4, ago(30, 2), time.Time{}, false, now.Add(22 * time.Hour)},
		"4: three spaced":       {4, ago(75, 50, 25), time.Time{}, true, time.Time{}},
		"4: three, last fresh":  {4, ago(75, 50, 23), time.Time{}, false, now.Add(time.Hour)},
		"4: four":               {4, ago(100, 75, 50, 25), time.Time{}, false, time.Time{}},
		"4: answered after two": {4, ago(100, 75, 50, 25), now.Add(-60 * time.Hour), true, time.Time{}},
		"4: order-free":         {4, ago(2, 30), time.Time{}, false, now.Add(22 * time.Hour)},
	} {
		ok, next := initiateDecision(tc.initiated, tc.last, day, tc.maxOpen, now)
		if ok != tc.ok || !next.Equal(tc.next) {
			t.Errorf("%s: ok=%v next=%v, want %v %v", name, ok, next, tc.ok, tc.next)
		}
	}
}

func TestAgentMessagesMaxOpen(t *testing.T) {
	for name, tc := range map[string]struct {
		c     AgentMessagesConfig
		agent string
		want  int
	}{
		"default":          {AgentMessagesConfig{}, "scratch", 2},
		"instance":         {AgentMessagesConfig{MaxOpen: 4}, "scratch", 4},
		"override":         {AgentMessagesConfig{MaxOpen: 4, MaxOpenFor: map[string]int{"scratch": 1}}, "scratch", 1},
		"other agent":      {AgentMessagesConfig{MaxOpen: 4, MaxOpenFor: map[string]int{"scratch": 1}}, "assistant", 4},
		"default override": {AgentMessagesConfig{MaxOpenFor: map[string]int{"assistant": 6}}, "assistant", 6},
	} {
		if got := tc.c.withDefaults().maxOpen(tc.agent); got != tc.want {
			t.Errorf("%s: maxOpen = %d, want %d", name, got, tc.want)
		}
	}
}
