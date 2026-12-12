package brokerctl

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeDeleter struct {
	calls []string
	err   error
}

func (d *fakeDeleter) Delete(_ context.Context, worker, project string) error {
	d.calls = append(d.calls, worker+"@"+project)
	return d.err
}

// PurgeWorker is one runtime delete, which takes the ticket directory with
// the record.
func TestPurgeWorkerDeletesTheRecord(t *testing.T) {
	rt := &fakeDeleter{}
	ticketErr, err := jailWorkerPurger{rt: rt, project: "/lever"}.PurgeWorker(context.Background(), "deal-1")
	if err != nil || ticketErr != nil {
		t.Fatalf("PurgeWorker = %v, %v", ticketErr, err)
	}
	if len(rt.calls) != 1 || rt.calls[0] != "deal-1@/lever" {
		t.Fatalf("deletes = %v", rt.calls)
	}
}

func TestPurgeWorkerReportsTheDeleteFailure(t *testing.T) {
	rt := &fakeDeleter{err: errors.New("podman down")}
	_, err := PurgeWorker(context.Background(), rt, "deal-1", "/lever")
	if err == nil || !strings.Contains(err.Error(), `deleting worker "deal-1"`) {
		t.Fatalf("err = %v", err)
	}
}
