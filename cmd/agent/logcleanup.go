package agent

import (
	"context"
	"fmt"
	"time"

	"github.com/runos-official/nodeagent/roslog"
	"github.com/runos-official/nodeagent/uc/logcleanup"
)

// logCleanupDelay is longer than the time in which an update that does not
// prove itself puts the earlier version back. The cleaning runs once, so it
// must not run before this version stays.
const logCleanupDelay = 15 * time.Minute

// startLogCleanup cleans the older log lines in the background, after
// logCleanupDelay. Nothing in it can stop or delay the agent. The returned
// channel closes at its end.
func startLogCleanup(ctx context.Context, wait func(context.Context, time.Duration) bool, run func(logPath, donePath string) (bool, error)) <-chan struct{} {
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		defer func() {
			if r := recover(); r != nil {
				roslog.E("The cleaning of the older log lines ended early", fmt.Errorf("panic: %v", r))
			}
		}()
		if !wait(ctx, logCleanupDelay) {
			return
		}
		done, err := run(logcleanup.LogPath, logcleanup.DonePath)
		if err != nil {
			roslog.W("Could not clean all older log lines; the next agent start tries again", err)
		} else if done {
			roslog.I("Cleaned the older log lines")
		}
	}()
	return ended
}
