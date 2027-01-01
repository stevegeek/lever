package host

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/remoteproxy"
	"github.com/stevegeek/lever/v2/internal/state"
)

// liveIdle ends a broker live stream that sent nothing, not even its ping
// (every 20 s), for this long.
const liveIdle = time.Minute

// maxLiveLine bounds one ndjson line: a capture of broker.LiveCaptureLimit
// bytes (the most the broker sends), JSON-escaped (up to six bytes a byte),
// and its fields. A longer line ends the stream.
const maxLiveLine = 6*broker.LiveCaptureLimit + 4096

// remoteLive is the proxy's live output backend: the broker's live stream on
// its operator socket. Nil when the state directory is inside the tree.
func remoteLive(app *config.App, st state.State) func(context.Context, string, string) (<-chan remoteproxy.LiveFrame, error) {
	if brokerctl.StateInsideTree(app, st) {
		return nil
	}
	return liveClient(udsClient(st.OperatorSock()), udsURL, liveIdle)
}

// liveClient opens the broker's live stream for login on agent, and hands
// its frames on until the stream ends, ctx ends, or the stream is silent for
// idle. A refusal is a *remoteproxy.LiveError with the broker's status and
// reason.
func liveClient(client *http.Client, base string, idle time.Duration) func(context.Context, string, string) (<-chan remoteproxy.LiveFrame, error) {
	return func(ctx context.Context, login, agent string) (<-chan remoteproxy.LiveFrame, error) {
		ctx, cancel := context.WithCancel(ctx)
		q := url.Values{"login": {login}, "agent": {agent}}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+broker.PathOperatorAgentsLive+"?"+q.Encode(), nil)
		if err != nil {
			cancel()
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			return nil, &remoteproxy.LiveError{Status: http.StatusServiceUnavailable, Err: fmt.Errorf("broker live stream: %w", err)}
		}
		if resp.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			cancel()
			return nil, &remoteproxy.LiveError{Status: resp.StatusCode, Reason: resp.Header.Get(broker.ReasonHeader),
				Err: fmt.Errorf("broker live stream: %s", resp.Status)}
		}
		out := make(chan remoteproxy.LiveFrame, 1)
		go func() {
			defer close(out)
			defer cancel()
			defer resp.Body.Close()
			timer := time.AfterFunc(idle, cancel)
			defer timer.Stop()
			sc := bufio.NewScanner(resp.Body)
			sc.Buffer(make([]byte, 0, 64<<10), maxLiveLine)
			for sc.Scan() {
				timer.Reset(idle)
				var f broker.PaneFrame
				if json.Unmarshal(sc.Bytes(), &f) != nil {
					continue
				}
				var lf remoteproxy.LiveFrame
				switch f.Kind {
				case broker.PaneKindPane:
					lf = remoteproxy.LiveFrame{Text: f.Text, TooLarge: f.TooLarge, Stale: f.Stale, At: f.At}
				case broker.PaneKindGone:
					lf = remoteproxy.LiveFrame{Gone: true, At: f.At}
				default:
					continue // a ping, or a kind this proxy does not know
				}
				select {
				case out <- lf:
				case <-ctx.Done():
					return
				}
				if lf.Gone {
					return
				}
			}
		}()
		return out, nil
	}
}
