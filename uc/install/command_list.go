package install

import (
	pb "github.com/runos-official/nodeagent/l2sec"
)

// runFetched fetches one install command list and runs it. beforeCommands runs
// after a successful fetch and before the first command. When it fails, no
// command runs, and the install is reported to Nodeward as over.
func runFetched(
	fetch func() (*pb.InstallCommandList, error),
	beforeCommands func() error,
	run func(*pb.InstallCommandList) error,
) error {
	res, err := fetch()
	if err != nil {
		return err
	}
	if err := beforeCommands(); err != nil {
		reportInstallError()
		return err
	}
	return run(res)
}
