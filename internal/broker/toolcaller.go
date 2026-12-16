package broker

import (
	"net/http"
	"strings"
)

// The caller of a tool call, told to the tool (T2057). The broker sets these
// request headers itself, after it has stripped every inbound X-Lever-* one,
// so an agent cannot forge them; every tool behind the gateway gets them, a
// first-party tool, an external one and one on a service host alike:
//
//	X-Lever-Agent      the calling agent's name (its certificate CN)
//	X-Lever-Template   its template, when it was spawned from one
//	X-Lever-Workspace  the host path of its workspace
//
// A tool that serves several agents can then act for the one calling, for
// example pick that agent's own folder. They are facts about the caller, never
// a grant: the capability token still decides what the call may do.
const (
	headerAgent     = "X-Lever-Agent"
	headerTemplate  = "X-Lever-Template"
	headerWorkspace = "X-Lever-Workspace"
)

// setCallerHeaders sets the headers for caller, a certificate CN already
// authenticated. A value that is not plain text for a header is left out.
func (b *Broker) setCallerHeaders(h http.Header, caller string) {
	for _, name := range []string{headerAgent, headerTemplate, headerWorkspace} {
		h.Del(name)
	}
	setIfPlain(h, headerAgent, caller)
	if rec, ok := b.workers.record(caller); ok {
		setIfPlain(h, headerTemplate, rec.Template)
	}
	switch _, _, isManager, ok := b.identity(caller); {
	case ok && isManager:
		setIfPlain(h, headerWorkspace, b.tree)
	case ok:
		if spec, ok := b.workerSpec(caller); ok {
			setIfPlain(h, headerWorkspace, spec.HostWorkspace)
		}
	}
}

// setIfPlain sets name to v when v is not empty and holds no control byte
// (which a header cannot carry).
func setIfPlain(h http.Header, name, v string) {
	if v == "" || strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return
	}
	h.Set(name, v)
}
