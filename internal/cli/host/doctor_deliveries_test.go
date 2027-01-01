package host

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/broker"
)

func TestCheckUnanswered(t *testing.T) {
	answer := func(resp broker.ChatDroppedResponse, err error) func(*broker.ChatDroppedResponse) error {
		return func(out *broker.ChatDroppedResponse) error { *out = resp; return err }
	}
	for name, get := range map[string]func(*broker.ChatDroppedResponse) error{
		"no broker": nil, "none": answer(broker.ChatDroppedResponse{On: true}, nil), "no answer": answer(broker.ChatDroppedResponse{}, errors.New("no")),
	} {
		if r := checkUnanswered(get); r.name != "" {
			t.Errorf("%s: %+v", name, r)
		}
	}
	r := checkUnanswered(answer(broker.ChatDroppedResponse{Unanswered: []broker.UnansweredDelivery{{Agent: "planner", Since: time.Now()}}}, nil))
	if r.fix == "" || !strings.Contains(r.detail, "planner (since ") {
		t.Fatalf("one: %+v", r)
	}
}
