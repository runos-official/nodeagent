package install

import (
	"github.com/spf13/cobra"
)

var wireguardCmd = &cobra.Command{
	Use:   "wireguard",
	Short: "Install WireGuard only (then sync VPN peers)",
	Long: `Install WireGuard on this node and sync its VPN peers from Nodeward.

Brings up the overlay interface and pulls the peer configuration so the node
can reach the cluster, without installing Kubernetes. Use this to re-run only
the networking phase before 'runos install k8s'. Requires root and a prior
successful 'runos register'.`,
	Example: `  # Install WireGuard and sync peers only:
  sudo runos install wireguard`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runEntryPoint(entryPoint{command: "runos install wireguard", run: runWireguardPhase})
	},
}

// runWireguardPhase runs the steps of "runos install wireguard".
func runWireguardPhase(beforeCommands func() error) error {
	// Install Wireguard
	banner("Installing WireGuard")
	if err := installVpn(beforeCommands); err != nil {
		return stepFailed("Install WireGuard", err,
			"check connectivity to Nodeward on TCP 9192 and run 'sudo runos preflight', then re-run")
	}

	// Sync peer so that we can join a cluster
	banner("Syncing VPN")
	if err := forceVpnSync(); err != nil {
		return stepFailed("Sync VPN peers", err,
			"verify WireGuard came up ('wg show') and Nodeward is reachable, then re-run")
	}
	return nil
}
