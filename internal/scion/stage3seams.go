package scion

// Stage 3 seams. The manager no longer starts through scion (stage 3), and
// lever ssh is gone (package 5). Package 4 rewrites internal/cli/host's
// attach, which still calls what is kept here, so the build holds until it
// drops them. The packages ship in one release; this file goes with package
// 4's merge.

// AttachArgv returns the in-jail argv to attach interactively. The caller
// execs it to hand over the TTY, bypassing env().
//
// It pins the endpoint with an env SCION_HUB_ENDPOINT= prefix, or scion would
// fall back to the endpoint persisted in the jail's project config, which can
// name another port (a link made against a throwaway hub). It must not embed the
// controller PAT: the argv lands on a host command line readable via ps. The
// caller stages the token in the guest instead (jail.StageHubToken).
func (c *Client) AttachArgv(worker, project string) []string {
	argv := append([]string{c.bin, "attach", worker}, projectFlag(project)...)
	if c.hubEndpoint != "" {
		argv = append([]string{"env", "SCION_HUB_ENDPOINT=" + c.hubEndpoint}, argv...)
	}
	return argv
}

// HubToken is the controller PAT this client authenticates with ("" when none
// is set), for the attach path, which cannot use env().
func (c *Client) HubToken() string { return c.currentHubToken() }
