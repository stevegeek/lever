package brokerctl

import (
	"time"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/podmanrt"
)

// podmanActivity is the broker's ActivitySink on the podman runtime: agents'
// reported status reaches their records.
type podmanActivity struct{ rt *podmanrt.Runtime }

var _ broker.ActivitySink = podmanActivity{}

func (a podmanActivity) ReportActivity(agent, activity string, at time.Time) error {
	return a.rt.ReportActivity(agent, activity, at)
}

func (a podmanActivity) Touch(agent string, at time.Time) { a.rt.Touch(agent, at) }

// Record is agent's record id and stored activity. A record that cannot be
// read counts as none: the status route then refuses the report.
func (a podmanActivity) Record(agent string) (string, string, bool) {
	rec, ok, err := a.rt.Record(agent)
	if err != nil || !ok {
		return "", "", false
	}
	return rec.ID, rec.Activity, true
}
