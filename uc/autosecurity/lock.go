package autosecurity

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// lockPoll is how often a waiting apply tries the lock again.
const lockPoll = 50 * time.Millisecond

// NewFileLock returns a lock on the file at path that waits at most bound and
// then gives ErrBusy. It is an exclusive flock. A flock belongs to one open of
// the file, so two holders in one process exclude each other as two processes
// do: the daemon handler, the start check and the local command all take it.
// The kernel releases the lock when its holder dies.
func NewFileLock(path string, bound time.Duration) func(context.Context) (func(), error) {
	return func(ctx context.Context) (func(), error) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			return nil, err
		}
		deadline := time.Now().Add(bound)
		for {
			err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
			if err == nil {
				return func() {
					_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
					f.Close()
				}, nil
			}
			if !errors.Is(err, unix.EWOULDBLOCK) {
				f.Close()
				return nil, err
			}
			if !time.Now().Before(deadline) {
				f.Close()
				return nil, ErrBusy
			}
			select {
			case <-ctx.Done():
				f.Close()
				return nil, ErrBusy
			case <-time.After(lockPoll):
			}
		}
	}
}
