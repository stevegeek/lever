package brokerctl

import (
	"context"
	"reflect"
	"testing"

	"github.com/stevegeek/lever/v2/internal/chatclient"
)

// The broker looks for some calls of its chat client by a type assertion,
// so one that swapClient lacks is silently never made.
func TestSwapClientHasEveryCall(t *testing.T) {
	ctx := reflect.TypeFor[context.Context]()
	full, swap := reflect.TypeFor[*chatclient.Client](), reflect.TypeFor[*swapClient]()
	n := 0
	for i := range full.NumMethod() {
		m := full.Method(i)
		if m.Type.NumIn() < 2 || m.Type.In(1) != ctx {
			continue
		}
		if m.Name == "Hello" || m.Name == "Status" {
			continue // the supervisor's and doctor's, on a client of their own
		}
		n++
		if _, ok := swap.MethodByName(m.Name); !ok {
			t.Errorf("swapClient has no %s", m.Name)
		}
	}
	if n < 8 {
		t.Fatalf("only %d calls found", n)
	}
}
