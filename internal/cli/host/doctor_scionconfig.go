package host

// checkScionConfig covers scion's in-tree project configuration directory,
// whose templates, harness-configs and settings scion's broker would read
// ahead of lever's own at an agent start. Its tier must be empty, since
// lever writes nothing there. latched (brokerctl.ScionConfigLatched) fails
// the row while the broker holds every worker start after one mounted the
// directory; nil skips it.
func checkScionConfig(latched func() error, tier func() (bool, error)) checkResult {
	const check = "scion project config"
	if latched != nil {
		if err := latched(); err != nil {
			return checkResult{check, false, firstLine(err.Error()), "check the tree's .scion for templates, harness-configs, settings or a project-id lever did not write, and the worker's directory; then run `lever apply`, which clears this once the tree checks out"}
		}
	}
	present, err := tier()
	if err != nil {
		return checkResult{check, false, firstLine(err.Error()), "move what it names out of the tree (lever writes no templates, harness-configs or settings there), then run `lever apply`"}
	}
	if !present {
		return checkResult{check, true, "no .scion in the tree yet (scion makes it at the first bring-up)", ""}
	}
	return checkResult{check, true, "project tier empty", ""}
}
