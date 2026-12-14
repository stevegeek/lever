package remoteproxy

import (
	"context"
	"net/http"
)

// Spawner is the broker's start routes, over its operator socket: the
// template list (/operator/agent/list) and the spawn
// (/operator/agent/spawn), each with the login, which the broker checks.
type Spawner interface {
	Templates(ctx context.Context, login string) ([]TemplateInfo, error)
	Spawn(ctx context.Context, login string, req SpawnBody) (SpawnResult, error)
}

// TemplateInfo is one template an operator may start an agent from.
type TemplateInfo struct {
	Name          string           `json:"name"`
	MaxInstances  int              `json:"maxInstances"`
	Instances     int              `json:"instances"`
	MaxRunning    int              `json:"maxRunning"`
	Running       int              `json:"running"`
	MemorySizes   []TemplateMemory `json:"memorySizes,omitempty"`
	MemoryDefault string           `json:"memoryDefault,omitempty"`
}

// TemplateMemory is one memory size a start may choose.
type TemplateMemory struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

// spawnBodyLimit bounds POST /lever/api/agents: a task of
// agentrt.MaxTaskBytes (96 KiB) and the rest of the body, as JSON escapes
// them, fit; the broker checks the task's own cap.
const spawnBodyLimit = 128 << 10

// SpawnBody is the page's body of POST /lever/api/agents: everything the
// page may choose. Grants and the creator are not among them.
type SpawnBody struct {
	Template string `json:"template"`
	Task     string `json:"task,omitempty"`
	Label    string `json:"label,omitempty"`
	Memory   string `json:"memory,omitempty"`
}

// SpawnResult answers a start.
type SpawnResult struct {
	Name     string `json:"name"`
	Template string `json:"template"`
	Label    string `json:"label,omitempty"`
	Phase    string `json:"phase"`
	Memory   string `json:"memory,omitempty"`
}

func (g *gate) spawnCall(c *call) adminCall {
	return adminCall{g: g, c: c, allow: DecisionSpawn, deny: DecisionDenySpawn, words: spawnWords, backend: g.cfg.Spawner != nil}
}

func serveTemplates(g *gate, c *call) {
	a := g.spawnCall(c)
	if !a.ready() {
		return
	}
	list, err := g.cfg.Spawner.Templates(c.r.Context(), c.login)
	if list == nil {
		list = []TemplateInfo{}
	}
	a.answer(http.StatusOK, map[string][]TemplateInfo{"templates": list}, err)
}

func serveSpawn(g *gate, c *call) {
	a := g.spawnCall(c)
	if !a.ready() {
		return
	}
	var req SpawnBody
	if decodePage(c.r, &req, false) != nil || req.Template == "" {
		a.refuse(http.StatusBadRequest, "bad-request")
		return
	}
	res, err := g.cfg.Spawner.Spawn(c.r.Context(), c.login, req)
	if err == nil {
		c.line.Agent = res.Name
	}
	a.answer(http.StatusCreated, res, err)
}
