package wait

import "time"

// The budgets, one per kind of wait. Each errs long: running one out is a
// loud failure the operator must act on, while a condition that holds early
// costs nothing. A test shortens a copy, never these.
var (
	// ManagerRunning: a started or resumed record, until the runtime reads it
	// running over a live container. ManagerSettle is how long it must then
	// stay so when no harness signal decides sooner.
	ManagerRunning = Attempts("the manager to run", 15, time.Second)
	ManagerSettle  = 10 * time.Second
)
