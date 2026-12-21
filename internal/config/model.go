package config

// DefaultModel is the model an agent runs on when lever.yaml names none:
// the manager's when manager.model is unset, and so a worker's that sets no
// model of its own. Lever passes a model to every agent it creates, so that
// agent's model does not move when the baked Claude Code changes its own
// default.
const DefaultModel = "claude-opus-5-6"

// ManagerModel returns the manager's model, passed through verbatim: the
// value is Claude Code's own vocabulary (an alias or a model ID), and a lever
// mapping would go stale. Unset is DefaultModel.
func (a *App) ManagerModel() string {
	if a.Manager.Model != "" {
		return a.Manager.Model
	}
	return DefaultModel
}

// WorkerModel returns a worker's model, falling back to the manager's. It is
// resolved host-side from config, so the manager cannot pick a worker's model
// when it asks for one to be started.
func (a *App) WorkerModel(g Worker) string {
	if g.Model != "" {
		return g.Model
	}
	return a.ManagerModel()
}
