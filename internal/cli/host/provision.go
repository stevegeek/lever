package host

import (
	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/backend"
	"github.com/stevegeek/lever/v2/internal/backend/registry"
)

func newProvisionCmd(factory BackendFactory) *cobra.Command {
	var machine, tree, backendName string
	var allow []int
	cmd := &cobra.Command{
		Use:   "provision",
		Short: "Provision the jail only (low-level; idempotent)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			// It reads no lever.yaml, but a hub's host holds no jail.
			if err := refuseHubDir(); err != nil {
				return err
			}
			b, err := factory(backendName, machine)
			if err != nil {
				return err
			}
			// No lever.yaml here, so nested_virt is unknown: leave the
			// guest's /dev/kvm setup alone rather than turn it off.
			if err := b.EnsureUp(cmd.Context(), backend.Config{MachineName: machine, ProjectTree: tree, AllowedPorts: allow, NestedVirtUnknown: true}); err != nil {
				return err
			}
			cmd.Printf("jail %q up; alias=%s\n", machine, b.HostToolAlias())
			return nil
		},
	}
	cmd.Flags().StringVar(&machine, "machine", "lever-jail", "jail machine name")
	cmd.Flags().StringVar(&tree, "tree", "", "host project tree to mount (required)")
	cmd.Flags().StringVar(&backendName, "backend", registry.Default, "containment backend")
	cmd.Flags().IntSliceVar(&allow, "allow-port", nil, "host tool port to allowlist (repeatable)")
	_ = cmd.MarkFlagRequired("tree")
	return cmd
}
