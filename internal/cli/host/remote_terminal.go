package host

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/remoteproxy"
	"github.com/stevegeek/lever/v2/internal/state"
)

// remoteTerminal reaches the broker's web terminal over the operator
// socket. Nil on a backend with no terminal (OrbStack: spike S2 has not
// been run there), and when the state directory is inside the tree.
func remoteTerminal(app *config.App, st state.State) remoteproxy.TerminalBackend {
	if app.Backend != config.BackendLima || brokerctl.StateInsideTree(app, st) {
		return nil
	}
	return operatorTerminal{sock: st.OperatorSock()}
}

// operatorTerminal is remoteproxy.TerminalBackend on the operator socket.
type operatorTerminal struct{ sock string }

func (o operatorTerminal) transport() *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", o.sock)
		},
		DisableKeepAlives: true,
	}
}

func (o operatorTerminal) request(ctx context.Context, path, login, agent string) (*http.Request, error) {
	body, err := json.Marshal(broker.TerminalRequest{Login: login, Agent: agent})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, udsURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return req, nil
}

// refusal is the broker's answer as a *remoteproxy.TerminalError.
func terminalRefused(resp *http.Response) error {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return &remoteproxy.TerminalError{Status: resp.StatusCode, Reason: resp.Header.Get(broker.ReasonHeader)}
}

func (o operatorTerminal) Ticket(ctx context.Context, login, agent string) (int, int, error) {
	req, err := o.request(ctx, broker.PathOperatorAgentsTerminal, login, agent)
	if err != nil {
		return 0, 0, err
	}
	tr := o.transport()
	defer tr.CloseIdleConnections()
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return 0, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return 0, 0, terminalRefused(resp)
	}
	defer resp.Body.Close()
	var size broker.TerminalSize
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&size); err != nil {
		return 0, 0, fmt.Errorf("terminal: the broker's answer: %w", err)
	}
	return size.Cols, size.Rows, nil
}

func (o operatorTerminal) History(ctx context.Context, login, agent string) ([]byte, error) {
	req, err := o.request(ctx, broker.PathOperatorAgentsHistory, login, agent)
	if err != nil {
		return nil, err
	}
	tr := o.transport()
	defer tr.CloseIdleConnections()
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, terminalRefused(resp)
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, jail.HistoryOutputLimit))
}

func (o operatorTerminal) Open(ctx context.Context, login, agent string) (io.ReadWriteCloser, error) {
	req, err := o.request(ctx, broker.PathOperatorAgentsTerminal, login, agent)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", broker.TermUpgrade)
	resp, err := o.transport().RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return nil, terminalRefused(resp)
	}
	rw, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("terminal: the broker's stream is not writable")
	}
	return rw, nil
}
