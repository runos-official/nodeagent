package k8s

import "time"

// helmLockStale is how old an operation of a release may be before its lock is
// taken for a left one.
const helmLockStale = 10 * time.Minute

// Tests replace them.
var (
	helmSleep = time.Sleep
	helmNow   = time.Now
)
