package hubapi

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const limitsBody = `{"items":[
  {"id":"l-1","name":"max_projects_per_user","resourceType":"project","unit":"count","description":"x","defaultValue":0,"system":true},
  {"id":"l-2","name":"max_agents_per_broker","resourceType":"agent","unit":"count","description":"Maximum concurrently live agents per runtime broker","defaultValue":12,"system":true}],"totalCount":2}`

// The old seed is raised with the row's own name, type, unit and
// description; the hub's answer must show the new value.
func TestRaiseLimitDefaultRaisesTheOldSeed(t *testing.T) {
	f := &fakeDoer{replies: map[string]reply{
		"GET /api/v1/admin/limits":     {status: 200, body: limitsBody},
		"PUT /api/v1/admin/limits/l-2": {status: 200, body: `{"id":"l-2","name":"max_agents_per_broker","defaultValue":100}`},
	}}
	got, err := (&Client{T: f}).RaiseLimitDefault(context.Background(), MaxAgentsPerBrokerLimit, 12, 100)
	if err != nil || got != 100 {
		t.Fatalf("%d %v", got, err)
	}
	body := f.bodies["PUT /api/v1/admin/limits/l-2"]
	for _, want := range []string{`"name":"max_agents_per_broker"`, `"resourceType":"agent"`, `"unit":"count"`, `"defaultValue":100`, `"description":"Maximum concurrently`} {
		if !strings.Contains(body, want) {
			t.Fatalf("PUT body %s lacks %s", body, want)
		}
	}
}

// Any other value (unlimited, the new default, an admin's choice) is left
// alone and reported.
func TestRaiseLimitDefaultLeavesOtherValues(t *testing.T) {
	for _, v := range []string{"0", "100", "40"} {
		f := &fakeDoer{replies: map[string]reply{"GET /api/v1/admin/limits": {status: 200, body: strings.Replace(limitsBody, `"defaultValue":12`, `"defaultValue":`+v, 1)}}}
		got, err := (&Client{T: f}).RaiseLimitDefault(context.Background(), MaxAgentsPerBrokerLimit, 12, 100)
		if err != nil || len(f.calls) != 1 {
			t.Fatalf("%s: %d %v calls %v", v, got, err, f.calls)
		}
	}
}

func TestRaiseLimitDefaultErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		get, put reply
		is       error
	}{
		"no route":        {get: reply{status: 404, body: "404 page not found"}, is: ErrNoLimits},
		"refused":         {get: reply{status: 403, body: `{}`}},
		"no items":        {get: reply{status: 200, body: `{}`}},
		"no such limit":   {get: reply{status: 200, body: `{"items":[]}`}},
		"no value":        {get: reply{status: 200, body: `{"items":[{"id":"l-2","name":"max_agents_per_broker"}]}`}},
		"listed twice":    {get: reply{status: 200, body: `{"items":[{"id":"a","name":"max_agents_per_broker","defaultValue":12},{"id":"b","name":"max_agents_per_broker","defaultValue":12}]}`}},
		"put refused":     {get: reply{status: 200, body: limitsBody}, put: reply{status: 403, body: `{}`}},
		"put not applied": {get: reply{status: 200, body: limitsBody}, put: reply{status: 200, body: `{"defaultValue":12}`}},
	} {
		f := &fakeDoer{replies: map[string]reply{"GET /api/v1/admin/limits": tc.get, "PUT /api/v1/admin/limits/l-2": tc.put}}
		_, err := (&Client{T: f}).RaiseLimitDefault(context.Background(), MaxAgentsPerBrokerLimit, 12, 100)
		if err == nil || (tc.is != nil && !errors.Is(err, tc.is)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
