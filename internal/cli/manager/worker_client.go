package manager

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"github.com/stevegeek/lever/v2/internal/agent"
	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/httpjson"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// defaultBootstrapPath is the enrolment ticket's read-only mount in every
// agent's container, the manager's included (lever also sets
// $LEVER_BOOTSTRAP to it). Never a path in the tree, which agents can write.
const defaultBootstrapPath = "/run/lever/bootstrap.json"

func managerIDDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".lever-id")
}

// workerResult is one decode target for every worker endpoint: it embeds
// wire.WorkerResponse and wire.WorkerListResponse.
type workerResult struct {
	wire.WorkerResponse
	wire.WorkerListResponse[agentrt.Agent]
}

// brokerCaller POSTs body as JSON to one broker endpoint, or GETs it when
// body is nil, and decodes the reply into out.
type brokerCaller interface {
	Call(ctx context.Context, endpoint string, body, out any) error
}

type httpCaller struct {
	client  *http.Client
	baseURL string
}

func (c httpCaller) Call(ctx context.Context, endpoint string, body, out any) error {
	if body == nil {
		return httpjson.Get(ctx, c.client, c.baseURL+endpoint, out)
	}
	return httpjson.Post(ctx, c.client, c.baseURL+endpoint, body, out)
}

// bootstrapEnv names an agent's bootstrap.json: lever sets it to the ticket
// it mounts read-only at /run/lever.
const bootstrapEnv = "LEVER_BOOTSTRAP"

// bootstrapPath is $LEVER_BOOTSTRAP when set, else the ticket mount. No
// agent reads a ticket from the tree: a stale or forged copy can sit there.
func bootstrapPath() string {
	if p := os.Getenv(bootstrapEnv); p != "" {
		return p
	}
	return defaultBootstrapPath
}

// mtlsCaller builds the agent's mTLS client from its bootstrap and identity on
// every call; it serves both the manager and workers.
//
// gatewayURL, when set, is the agent's loopback gateway (`lever-agent
// gateway`), which forwards to the broker with the agent's own identity. It is
// the fallback only when the bootstrap cannot be read at all (a ticket owned
// by another user).
type mtlsCaller struct {
	bootstrapPath string
	idDir         string
	gatewayURL    string
}

func newMTLSCaller() mtlsCaller {
	return mtlsCaller{bootstrapPath: bootstrapPath(), idDir: managerIDDir(), gatewayURL: agent.LocalGatewayURL}
}

func (c mtlsCaller) Call(ctx context.Context, endpoint string, body, out any) error {
	bs, err := agent.LoadBootstrap(c.bootstrapPath)
	if err != nil {
		unreadable := errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission)
		if c.gatewayURL == "" || !unreadable {
			return fmt.Errorf("bootstrap %s: %w", c.bootstrapPath, err)
		}
		gerr := httpCaller{client: gatewayClient, baseURL: c.gatewayURL}.Call(ctx, endpoint, body, out)
		if gerr == nil {
			return nil
		}
		if httpjson.Status(gerr) != 0 {
			// A broker answer through the gateway stands, a refusal included. A bare 502
			// here means the gateway could not reach the broker.
			return fmt.Errorf("via the agent gateway: %w", gerr)
		}
		// Both wrapped: the gateway's transport error (*url.Error) is what
		// lever-manager watch reads as transient, and retries.
		return fmt.Errorf("bootstrap %s: %w; and the agent gateway at %s did not answer: %w", c.bootstrapPath, err, c.gatewayURL, gerr)
	}
	id, ok := agent.LoadIdentity(c.idDir)
	if !ok {
		return fmt.Errorf("agent identity not found in %s", c.idDir)
	}
	client, err := id.Client()
	if err != nil {
		return fmt.Errorf("agent mTLS client: %w", err)
	}
	return httpCaller{client: client, baseURL: bs.BrokerURL}.Call(ctx, endpoint, body, out)
}

// No timeout of its own: the caller's ctx bounds the call.
var gatewayClient = &http.Client{}

func brokerCall[T any](ctx context.Context, c brokerCaller, endpoint string, body any) (T, error) {
	var res T
	if err := c.Call(ctx, endpoint, body, &res); err != nil {
		var zero T
		return zero, err
	}
	return res, nil
}
