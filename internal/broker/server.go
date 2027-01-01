package broker

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/stevegeek/lever/v2/internal/cap/ca"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// JailHandler builds the handler for the jail (mTLS) listener, with one gated
// proxy per registered tool under /mcp/<name>/. Tools must be registered
// before it is called.
//
// Every route has a body deadline; the JSON control routes also run under an
// http.TimeoutHandler (503 on overrun).
//
// /llm, /mcp/<tool>/ and /worker/* carry ONLY the body deadline: a
// TimeoutHandler buffers the whole response and has no Flusher, so it would
// stall a stream and cut a long tool call or dispatch. A per-write deadline
// would cut a quiet, long-lived MCP event stream. Their handlers are
// unbounded; the agent-side client and runtime calls carry their own
// timeouts, and a client that goes away cancels the request context.
// jailHandshakeTimeout bounds a jail connection's TLS handshake (net/http
// uses ReadHeaderTimeout for it here). It must stay well below ca.LapseGrace.
const jailHandshakeTimeout = 10 * time.Second

// jailServer is the mTLS server for the jail listener. No
// ReadTimeout/WriteTimeout: /llm streams; deadlines are per route.
// ConnContext and LapseGate go with tlsCfg: a lapsed leaf completes the
// handshake (which proves its key) and is reported and refused there.
func (b *Broker) jailServer(tlsCfg *tls.Config, onLapse ca.LapseFunc) *http.Server {
	return &http.Server{
		// The cutoff gate also runs first, so a superseded leaf that has
		// expired too never asks the healer to bounce the name's new agent.
		Handler: b.supersededGate(ca.LapseGate(b.JailHandler(), onLapse, b.log)), TLSConfig: tlsCfg,
		ConnContext:       ca.ConnContext,
		ReadHeaderTimeout: jailHandshakeTimeout, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 16,
	}
}

func (b *Broker) JailHandler() http.Handler {
	mux := http.NewServeMux()
	control := func(h http.HandlerFunc) http.Handler { return b.bounded(h, b.timeouts.Control) }
	worker := func(h http.HandlerFunc) http.Handler { return withBodyDeadline(b.timeouts.Body, h) }
	// A wrong method 405s at the mux, before any handler runs.
	mux.Handle("POST "+wire.PathWorkerStart, worker(b.handleWorkerStart))
	mux.Handle("POST "+wire.PathWorkerStop, worker(b.handleWorkerStop))
	mux.Handle("POST "+wire.PathWorkerSuspend, worker(b.handleWorkerSuspend))
	mux.Handle("POST "+wire.PathWorkerResume, worker(b.handleWorkerResume))
	mux.Handle("POST "+wire.PathWorkerRecycle, worker(b.handleWorkerRecycle))
	mux.Handle("POST "+wire.PathWorkerList, control(b.handleWorkerList))
	mux.Handle("POST "+wire.PathAgentSpawn, worker(b.handleAgentSpawn))
	mux.Handle("POST "+wire.PathAgentDestroy, worker(b.handleAgentDestroy))
	mux.Handle("POST "+wire.PathAgentList, control(b.handleAgentList))
	mux.Handle("POST "+wire.PathMsgSend, control(b.handleMsgSend))
	mux.Handle("POST "+wire.PathMsgList, control(b.handleMsgList))
	mux.Handle("POST "+wire.PathMsgRecipients, control(b.handleMsgRecipients))
	mux.Handle("POST "+wire.PathDirectiveConsume, control(b.handleDirectiveConsume))
	mux.Handle("POST "+wire.PathDirectiveCheck, control(b.handleDirectiveCheck))
	mux.Handle("POST "+wire.PathDirectivePreview, control(b.handleDirectivePreview))
	mux.Handle("POST "+wire.PathMessageVerify, control(b.handleMessageVerify))
	mux.Handle("POST "+wire.PathChatRooms, control(b.handleChatRooms))
	// A message may carry files, which are stored before it.
	mux.Handle("POST "+wire.PathChatSend, b.bounded(http.HandlerFunc(b.handleChatSend), b.timeouts.Control+2*filePutTime))
	mux.Handle("POST "+wire.PathChatHistory, control(b.handleChatHistory))
	mux.Handle("POST "+wire.PathEnrol, control(b.handleEnrol))
	mux.Handle("POST "+wire.PathRenew, control(b.handleRenew))
	mux.Handle("POST "+wire.PathRequest, control(b.handleRequest))
	mux.Handle("GET "+wire.PathTools, control(b.handleTools))
	mux.Handle("GET "+wire.PathVersion, control(b.handleVersion))
	mux.Handle("POST "+wire.PathAgentStatus, control(b.handleAgentStatus))

	for _, name := range b.reg.Names() {
		if name == ReservedLLMTool {
			continue // served by /llm, not an /mcp/<name>/ tool route
		}
		handler, err := b.gatewayHandler(name)
		if err != nil {
			b.audit("gateway", "", "error", err.Error())
			continue
		}
		mux.Handle("/mcp/"+name+"/", withBodyDeadline(b.timeouts.Body, handler))
	}
	if b.apiKey != nil || b.oauthFile != "" {
		mux.Handle("/llm/", http.StripPrefix("/llm", withBodyDeadline(b.timeouts.Body, b.llmProxyHandler())))
	}
	return b.supersededGate(mux)
}

// bounded is for control routes only, never a streaming one (JailHandler).
// The body deadline is set on the OUTER writer: TimeoutHandler's writer has
// no connection to set it on.
func (b *Broker) bounded(h http.Handler, d time.Duration) http.Handler {
	return withBodyDeadline(b.timeouts.Body, http.TimeoutHandler(h, d, "request timed out"))
}

// withBodyDeadline bounds the request-body read: net/http clears the
// post-header deadline when the server has no ReadTimeout, and re-arms its own
// deadlines between requests. A writer with no connection is left alone.
func withBodyDeadline(d time.Duration, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(d))
		h.ServeHTTP(w, r)
	})
}

// EpochAnswer is the body of GET /epoch. InstanceID is read only host-side,
// so it lives here rather than in package wire, the in-jail ABI.
type EpochAnswer struct {
	wire.EpochResponse
	InstanceID string `json:"instance_id,omitempty"`
}

func (b *Broker) handleEpoch(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, EpochAnswer{
		EpochResponse: wire.EpochResponse{Epoch: b.MinEpoch(), Version: b.version, ConfigHash: b.configHash},
		InstanceID:    b.epochInstanceID,
	})
}

// AdminHandler builds the handler for the loopback admin listener: no
// agent-facing routes. Nothing an agent can reach mints an enrolment ticket.
func (b *Broker) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+wire.PathRegister, b.handleRegister)
	mux.HandleFunc("GET "+wire.PathEpoch, b.handleEpoch)
	mux.HandleFunc("POST "+wire.PathBumpEpoch, b.handleBumpEpoch)
	mux.HandleFunc("POST "+wire.PathRevoke, b.handleRevoke)
	mux.HandleFunc("POST "+wire.PathBootstrap, b.handleBootstrap)
	mux.HandleFunc("POST "+wire.PathWorkerTicket, b.handleWorkerTicket)
	return mux
}

// OperatorHandler serves the 0600 operator UNIX socket. These routes are not
// on the admin TCP listener on purpose: that is unauthenticated loopback,
// reachable by any local process and the hub's network namespace, which could
// then pass text off as the operator's, wake workers, or bind ledger records.
// The socket's file permissions are the gate.
func (b *Broker) OperatorHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+wire.PathOperatorNote, b.handleOperatorNote)
	mux.HandleFunc("GET "+PathOperatorMsgQueue, b.handleOperatorMsgQueue)
	mux.HandleFunc("POST "+PathOperatorWorkerResume, b.handleOperatorWorkerResume)
	mux.HandleFunc("GET "+PathOperatorWorkerList, b.handleOperatorWorkerList)
	mux.HandleFunc("POST "+PathOperatorWorkerStart, b.pageOr(PageStart, b.handleOperatorWorkerStart))
	mux.HandleFunc("POST "+PathOperatorWorkerRecycle, b.handleOperatorWorkerRecycle)
	mux.HandleFunc("POST "+PathOperatorWorkerSuspend, b.pageOr(PageSuspend, b.handleOperatorWorkerSuspend))
	mux.HandleFunc("POST "+PathOperatorWorkerStop, b.pageOr(PageStop, b.handleOperatorWorkerStop))
	mux.HandleFunc("POST "+PathOperatorWorkerNewSession, b.handleOperatorWorkerNewSession)
	mux.HandleFunc("POST "+PathOperatorWorkerSessionSwitch, b.pageOr(PageNewConversation, b.handleOperatorWorkerSessionSwitch))
	mux.HandleFunc("POST "+PathOperatorWorkerSessionDelete, b.handleOperatorWorkerSessionDelete)
	mux.HandleFunc("POST "+PathOperatorWorkerSessionList, b.handleOperatorWorkerSessionList)
	mux.HandleFunc("POST "+PathOperatorWorkerSessionExport, b.handleOperatorWorkerSessionExport)
	mux.HandleFunc("POST "+PathOperatorWorkerPurge, b.handleOperatorWorkerPurge)
	mux.HandleFunc("POST "+PathOperatorAgentSpawn, b.handleOperatorAgentSpawn)
	mux.HandleFunc("POST "+PathOperatorAgentDestroy, b.handleOperatorAgentDestroy)
	mux.HandleFunc("GET "+PathOperatorAgentList, b.handleOperatorAgentList)
	mux.HandleFunc("POST "+PathOperatorAgentGC, b.handleOperatorAgentGC)
	mux.HandleFunc("POST "+PathOperatorAgentRebind, b.handleOperatorAgentRebind)
	mux.HandleFunc("GET "+PathOperatorAgentArchives, b.handleOperatorAgentArchives)
	mux.HandleFunc("POST "+PathOperatorAgentRestore, b.handleOperatorAgentRestore)
	mux.HandleFunc("POST "+PathOperatorAgentArchiveDelete, b.handleOperatorAgentArchiveDelete)
	mux.HandleFunc("POST "+PathOperatorAgentFetch, b.handleOperatorAgentFetch)
	mux.HandleFunc("POST "+PathOperatorAgentTail, b.handleOperatorAgentTail)
	mux.HandleFunc("GET "+PathOperatorHealth, b.handleOperatorHealth)
	mux.HandleFunc("POST "+PathOperatorAgentAttach, b.handleOperatorAgentAttach)
	mux.HandleFunc("POST "+PathOperatorAgentUpdate, b.handleOperatorAgentUpdate)
	mux.HandleFunc("POST "+PathOperatorAgentSuspend, b.handleOperatorAgentSuspend)
	mux.HandleFunc("POST "+PathOperatorAgentResume, b.handleOperatorAgentResume)
	mux.HandleFunc("POST "+PathOperatorWorkerEvents, b.handleOperatorWorkerEvents)
	// The remote proxy's agent states (operator_agents.go) and live output
	// (panewatch.go).
	mux.HandleFunc("GET "+PathOperatorAgentsState, b.handleOperatorAgentsState)
	mux.HandleFunc("GET "+PathOperatorAgentsLive, b.handleOperatorLive)
	// Web chat (chatroutes.go): the proxy passes the login it verified, and
	// the broker's rooms decide each request.
	mux.HandleFunc("GET "+PathOperatorChatRooms, b.handleOperatorChatRooms)
	mux.HandleFunc("POST "+PathOperatorChatSend, b.handleOperatorChatSend)
	mux.HandleFunc("GET "+PathOperatorChatHistory, b.handleOperatorChatHistory)
	mux.HandleFunc("POST "+PathOperatorChatRead, b.handleOperatorChatRead)
	mux.HandleFunc("GET "+PathOperatorChatEvents, b.handleOperatorChatEvents)
	mux.HandleFunc("GET "+PathOperatorChatDropped, b.handleOperatorChatDropped)
	mux.HandleFunc("POST "+PathOperatorChatFiles, b.handleOperatorChatUpload)
	mux.HandleFunc("DELETE "+PathOperatorChatFiles, b.handleOperatorChatUploadDrop)
	mux.HandleFunc("GET "+PathOperatorChatFiles, b.handleOperatorChatFile)
	// The web terminal (terminal.go): the ticket step, and the session upgraded.
	mux.HandleFunc("POST "+PathOperatorAgentsTerminal, b.handleOperatorAgentsTerminal)
	mux.HandleFunc("POST "+PathOperatorAgentsHistory, b.handleOperatorAgentsHistory)
	// The page's restart and info modal (operator_lifecycle.go,
	// operator_info.go); the page's other lifecycle verbs come on the worker
	// routes above, with the login (pageOr).
	mux.HandleFunc("POST "+PathOperatorWorkerRestart, b.pageOr(PageRestart, b.handleOperatorWorkerRestart))
	mux.HandleFunc("GET "+PathOperatorAgentsInfo, b.handleOperatorAgentsInfo)
	mux.HandleFunc("POST "+PathOperatorManagerLine, b.handleOperatorManagerLine)
	// Page rooms (operator_rooms.go): operators only, checked here again.
	mux.HandleFunc("POST "+PathOperatorRoomsCreate, b.handleOperatorRoomsCreate)
	mux.HandleFunc("POST "+PathOperatorRoomsAdd, b.handleOperatorRoomsAdd)
	mux.HandleFunc("POST "+PathOperatorRoomsRemove, b.handleOperatorRoomsRemove)
	mux.HandleFunc("POST "+PathOperatorRoomsDelete, b.handleOperatorRoomsDelete)
	mux.HandleFunc("POST "+PathOperatorRoomsRename, b.handleOperatorRoomsRename)
	mux.HandleFunc("POST "+PathOperatorRoomsClear, b.handleOperatorRoomsClear)
	mux.HandleFunc("GET "+PathOperatorRoomsCands, b.handleOperatorRoomsCandidates)
	mux.HandleFunc("GET "+PathOperatorRoomsInstances, b.handleOperatorRoomsInstances)
	return mux
}

// ServeListeners runs the broker on pre-bound listeners until ctx is
// cancelled. jailLn is mTLS with a self-rotating serving cert; adminLn must
// be loopback. directiveLn and operatorLn are nil or MUST be
// *net.UnixListener (fail closed otherwise): their routes are gated by the
// socket's 0600 permissions, not network origin.
func (b *Broker) ServeListeners(ctx context.Context, jailLn, adminLn, directiveLn, operatorLn net.Listener, certSrc *ca.ServerCertSource) error {
	// The unauthenticated admin routes must never be reachable from a
	// routable interface: enforce it here, not in every caller.
	closeAll := func() {
		for _, ln := range []net.Listener{jailLn, adminLn, directiveLn, operatorLn} {
			if ln != nil {
				_ = ln.Close()
			}
		}
	}
	// A broker with no manager is a hub's: it serves only ServeHub.
	if b.managerSlug == "" || b.isHub() {
		closeAll()
		return errors.New("broker: a broker with no manager (a hub) has no jail or admin listener; run it with ServeHub")
	}
	if ta, ok := adminLn.Addr().(*net.TCPAddr); !ok || !ta.IP.IsLoopback() {
		closeAll()
		return fmt.Errorf("broker: admin listener must be loopback, got %s", adminLn.Addr())
	}
	for what, ln := range map[string]net.Listener{"directive": directiveLn, "operator": operatorLn} {
		if ln == nil {
			continue
		}
		if _, ok := ln.(*net.UnixListener); !ok {
			closeAll()
			return fmt.Errorf("broker: %s listener must be a unix socket, got %T", what, ln)
		}
	}
	// One server failing stops them all: cancel runs the shutdown below.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	onLapse := b.lapseFunc()
	tlsCfg := b.ca.ServerTLSConfigSource(certSrc, onLapse)
	if onLapse != nil {
		go b.runHealer(ctx)
	}
	if b.hostWatchEnabled() {
		go b.runHostWatch(ctx)
	}
	if b.agentLoopEnabled() {
		go b.runAgentLoop(ctx)
	}
	b.bgMu.Lock()
	b.bgCtx = ctx
	b.bgMu.Unlock()
	b.Start()
	if b.queueLoopEnabled() {
		go b.runQueueLoop(ctx)
		go b.findQuestions(ctx)
	}
	jailSrv := b.jailServer(tlsCfg, onLapse)
	adminSrv := &http.Server{
		Handler:           b.AdminHandler(),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 16,
	}
	var directiveSrv, operatorSrv *http.Server
	numServers := 2
	errc := make(chan error, 4)
	go func() { errc <- jailSrv.ServeTLS(jailLn, "", "") }()
	go func() { errc <- adminSrv.Serve(adminLn) }()
	if directiveLn != nil {
		directiveSrv = &http.Server{
			Handler:           b.DirectiveAdminHandler(),
			ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 16,
		}
		numServers++
		go func() { errc <- directiveSrv.Serve(directiveLn) }()
	}
	if operatorLn != nil {
		operatorSrv = &http.Server{
			Handler:           b.OperatorHandler(),
			ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 16,
		}
		numServers++
		go func() { errc <- operatorSrv.Serve(operatorLn) }()
	}
	shutDone := make(chan struct{})
	go func() {
		defer close(shutDone)
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = jailSrv.Shutdown(shutCtx)
		_ = adminSrv.Shutdown(shutCtx)
		if directiveSrv != nil {
			_ = directiveSrv.Shutdown(shutCtx)
		}
		if operatorSrv != nil {
			_ = operatorSrv.Shutdown(shutCtx)
		}
		// Shutdown leaves hijacked connections open: the terminal's
		// sessions are ended here.
		b.closeTerminals(5 * time.Second)
	}()
	// Wait for every server: returning while one still serves would let the
	// caller remove the pid file under a live listener.
	var first error
	for i := 0; i < numServers; i++ {
		if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) && first == nil {
			first = err
			cancel()
		}
	}
	// The terminal's sessions are ended before the broker returns: its
	// caller exits next, which would leave their clients in the guest.
	cancel()
	<-shutDone
	return first
}
