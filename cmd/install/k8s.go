package install

import (
	"github.com/spf13/cobra"
)

var k8sCmd = &cobra.Command{
	Use:   "k8s",
	Short: "Install Kubernetes only (assumes VPN is already up)",
	Long: `Install Kubernetes on this node, assuming the WireGuard VPN is already up.

Syncs VPN peers from Nodeward (to confirm cluster connectivity) and then
installs Kubernetes and joins the cluster. Use this to re-run only the
Kubernetes phase after 'runos install wireguard'. Requires root and a prior
successful 'runos register'.`,
	Example: `  # VPN already up; install Kubernetes only:
  sudo runos install k8s`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runEntryPoint(entryPoint{
			command:       "runos install k8s",
			completesNode: true,
			run:           runKubernetesPhase,
		})
	},
}

// runKubernetesPhase runs the steps of "runos install k8s".
func runKubernetesPhase(beforeCommands func() error) error {
	// Sync peer so that we can join a cluster
	banner("Syncing VPN")
	if err := forceVpnSync(); err != nil {
		return stepFailed("Sync VPN peers", err,
			"verify WireGuard came up ('wg show') and Nodeward is reachable, then re-run")
	}

	// Install K8s, assuming we now have vpn connectivity to the target peer node to join the cluster.
	banner("Installing Kubernetes")
	if err := installK8s(beforeCommands); err != nil {
		return stepFailed("Install Kubernetes", err,
			"see /var/log/runos.log and 'journalctl -u runos'; run 'sudo runos preflight' to diagnose, then re-run")
	}
	return nil
}
