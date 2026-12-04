package maintenance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/runos-official/nodeagent/agentstream"
	"github.com/runos-official/nodeagent/roslog"
	"github.com/runos-official/nodeagent/uc/autosecurity"
	"github.com/spf13/cobra"
)

// autoSecurityNode is what the command needs from uc/autosecurity. The
// instruction handler calls the same Apply.
type autoSecurityNode interface {
	Apply(ctx context.Context, req autosecurity.Request) autosecurity.Reply
	Status() autosecurity.Status
	StoredForce() bool
}

// autoSecurityDeps are the parts of the command that a test replaces.
type autoSecurityDeps struct {
	node       func() autoSecurityNode
	markReport func()
	isRoot     func() bool
}

var defaultAutoSecurityDeps = autoSecurityDeps{
	node:       func() autoSecurityNode { return autosecurity.SystemNode() },
	markReport: agentstream.MarkNodePatchFactsAfterInstall,
	isRoot:     func() bool { return os.Geteuid() == 0 },
}

// autoSecurityCommandBound bounds one on or off, as the instruction handler
// bounds the instruction.
const autoSecurityCommandBound = 60 * time.Second

func newAutoSecurityCmd(d autoSecurityDeps) *cobra.Command {
	root := &cobra.Command{
		Use:   "auto-security",
		Short: "Turn the RunOS automatic security updates on or off on this node, or show their state",
		Long: `Turn the RunOS automatic security updates on or off on this node, or show their state.

"on" writes the three RunOS policy files (security origins only, no reboot,
no mail, RunOS-pinned packages excluded), checks the merged apt configuration,
and then unmasks the automatic package units. "off" masks the units and then
removes the RunOS files. Neither changes a file that Ubuntu owns.

"on" is refused while a node install runs, after a node install that did not
complete, and on a node with no Kubernetes install yet. "off" is not.

The cluster setting in RunOS is the authority: RunOS sends its own value again
when this node differs from it.`,
	}

	var jsonOut bool
	var force bool
	on := &cobra.Command{
		Use:   "on",
		Short: "Apply the RunOS automatic security policy",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !d.isRoot() {
				return errNeedsRoot(cmd)
			}
			node := d.node()
			if !cmd.Flags().Changed("force-kernel-exclusion") {
				force = node.StoredForce()
			}
			return runAutoSecurityChange(cmd, d, node, autosecurity.Request{Enabled: true, ForceKernelExclusion: force}, jsonOut)
		},
	}
	on.Flags().BoolVar(&force, "force-kernel-exclusion", false, "Keep kernel and GPU driver packages out of automatic installs whatever the GPU probe says (default: the value the policy file keeps)")
	on.Flags().BoolVar(&jsonOut, "json", false, "Print the result as one JSON object")

	off := &cobra.Command{
		Use:   "off",
		Short: "Mask the automatic package units and remove the RunOS policy files",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !d.isRoot() {
				return errNeedsRoot(cmd)
			}
			return runAutoSecurityChange(cmd, d, d.node(), autosecurity.Request{Enabled: false}, jsonOut)
		},
	}
	off.Flags().BoolVar(&jsonOut, "json", false, "Print the result as one JSON object")

	status := &cobra.Command{
		Use:   "status",
		Short: "Show the automatic security update state of this node; changes nothing",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			s := d.node().Status()
			if jsonOut {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(s)
			}
			writeAutoSecurityStatus(cmd.OutOrStdout(), s)
			return nil
		},
	}
	status.Flags().BoolVar(&jsonOut, "json", false, "Print the state as one JSON object")

	root.AddCommand(on, off, status)
	return root
}

func errNeedsRoot(cmd *cobra.Command) error {
	err := errors.New("runos maintenance auto-security on and off need root: run them with sudo")
	cmd.PrintErrln(err)
	return roslog.AlreadyReported(err)
}

// runAutoSecurityChange applies one request, prints the K2 reply, and asks the
// running agent for a patch facts report. The marker is written after every
// on and off, also after a failure, because a failure part way can still have
// changed the node. The one exception is a node_install_incomplete refusal: it
// changed nothing, and the daemon reports when the install ends. The exit code
// is non-zero unless the result is applied.
func runAutoSecurityChange(cmd *cobra.Command, d autoSecurityDeps, node autoSecurityNode, req autosecurity.Request, jsonOut bool) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), autoSecurityCommandBound)
	defer cancel()
	reply := node.Apply(ctx, req)
	if !reply.NodeInstallIncomplete() {
		d.markReport()
	}

	if jsonOut {
		if err := json.NewEncoder(cmd.OutOrStdout()).Encode(reply); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(cmd.OutOrStdout(), "Result: %s\nState: %s\nKernel packages excluded: %s\n",
			reply.Result, reply.AutomaticUpdateUnitState, boolOrUnknown(reply.KernelPackagesExcluded))
		if reply.Reason != "" {
			fmt.Fprintf(cmd.OutOrStdout(), "Reason: %s\n", reply.Reason)
		}
	}
	if reply.Result != autosecurity.ResultApplied {
		err := fmt.Errorf("automatic security updates: %s", reply.Result)
		cmd.PrintErrln(err)
		return roslog.AlreadyReported(err)
	}
	return nil
}

func writeAutoSecurityStatus(w io.Writer, s autosecurity.Status) {
	fmt.Fprintf(w, "State: %s\n", s.AutomaticUpdateUnitState)
	if s.Reason != "" {
		fmt.Fprintf(w, "Reason: %s\n", s.Reason)
	}
	version := "none"
	if s.AutoUpdatePolicyVersion != nil {
		version = fmt.Sprint(*s.AutoUpdatePolicyVersion)
	}
	fmt.Fprintf(w, "Policy format: %s\n", version)
	fmt.Fprintf(w, "Kernel packages excluded: %s\n", boolOrUnknown(s.KernelPackagesExcluded))
	fmt.Fprintf(w, "Kernel exclusion forced: %s\n", boolOrUnknown(s.KernelExclusionForced))
	fmt.Fprintf(w, "GPU: %s\n", s.GPUPresence)
	fmt.Fprintf(w, "Capability: %d\n", s.AutoUpdateCapability)
}

func boolOrUnknown(b *bool) string {
	if b == nil {
		return "none"
	}
	return fmt.Sprint(*b)
}
