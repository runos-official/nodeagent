package installstate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// LockPath is the file whose exclusive flock says that an install
	// process runs. /run is empty after a reboot.
	LockPath = "/run/runos/node-install.lock"
	// IncompletePath is the file that says that the last install that changed
	// the node did not complete. /var/lib/runos survives a reboot.
	IncompletePath = "/var/lib/runos/node-install-incomplete.json"
	// LockBound is how long an install waits for the lock. It covers a reader
	// that holds its shared test lock for a moment.
	LockBound = 10 * time.Second
)

// lockPoll is how often Begin tries the install lock again.
const lockPoll = 50 * time.Millisecond

// ErrAnotherInstall: another install process holds the install lock.
var ErrAnotherInstall = errors.New("another node install runs on this node; wait for it to end")

// State is one read of the two install facts.
type State struct {
	// Running is true while an install process runs.
	Running bool
	// Incomplete is true when the last install that changed the node did not
	// complete.
	Incomplete bool
}

// Store is where the two facts live. A test uses a temporary folder.
type Store struct {
	LockPath       string
	IncompletePath string
	// LockBound bounds the wait of Begin; zero means the package default.
	LockBound time.Duration
}

// System is the Store of the node the agent runs on.
func System() Store {
	return Store{LockPath: LockPath, IncompletePath: IncompletePath}
}

// Read reads the two install facts of this node. It writes nothing.
func Read() (State, error) { return System().Read() }

// Read reads the two facts. It writes nothing.
func (s Store) Read() (State, error) {
	running, err := s.Running()
	if err != nil {
		return State{}, err
	}
	incomplete, err := s.incomplete()
	if err != nil {
		return State{}, err
	}
	return State{Running: running, Incomplete: incomplete}, nil
}

// Running reports whether an install process runs now. It tries a shared lock
// and releases it at once, so one reader never reads another reader as an
// install. It creates nothing: a missing lock file means that no install ran
// since the boot.
func (s Store) Running() (bool, error) {
	f, err := os.OpenFile(s.LockPath, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cannot open the install lock: %w", err)
	}
	// The close releases the shared lock.
	defer f.Close()
	if err := regular(f); err != nil {
		return false, err
	}
	err = unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB)
	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, unix.EWOULDBLOCK):
		return true, nil
	}
	return false, fmt.Errorf("cannot test the install lock %s: %w", s.LockPath, err)
}

// incomplete reports whether the incomplete file exists. Any regular file
// counts, whatever it holds.
func (s Store) incomplete() (bool, error) {
	info, err := os.Lstat(s.IncompletePath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("cannot read the incomplete install file: %w", err)
	case !info.Mode().IsRegular():
		return false, fmt.Errorf("%s is not a regular file", s.IncompletePath)
	}
	return true, nil
}

func regular(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("cannot read the type of %s: %w", f.Name(), err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", f.Name())
	}
	return nil
}

// Session is one install process. It holds the install lock from Begin to End.
type Session struct {
	store  Store
	lock   *os.File
	marked bool
}

// Begin starts an install session. It takes the install lock, so the running
// fact is true from here on. It then calls waitApply, which returns once no
// automatic security change runs on the node. Every "on" reads the running
// fact inside its apply lock, so no apply can change the node after Begin
// returns. A failed Begin holds nothing and writes no incomplete fact.
func (s Store) Begin(ctx context.Context, waitApply func(context.Context) error) (*Session, error) {
	lock, err := s.takeLock(ctx)
	if err != nil {
		return nil, err
	}
	session := &Session{store: s, lock: lock}
	if err := waitApply(ctx); err != nil {
		session.End()
		return nil, err
	}
	return session, nil
}

// takeLock takes the exclusive install lock, and waits at most the bound. The
// file is close-on-exec, so a command that outlives a killed install process
// does not hold the lock.
func (s Store) takeLock(ctx context.Context) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(s.LockPath), 0o755); err != nil {
		return nil, fmt.Errorf("cannot create the folder of the install lock: %w", err)
	}
	f, err := os.OpenFile(s.LockPath, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("cannot open the install lock: %w", err)
	}
	bound := s.LockBound
	if bound <= 0 {
		bound = LockBound
	}
	deadline := time.Now().Add(bound)
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		switch {
		case err == nil:
			return f, nil
		case !errors.Is(err, unix.EWOULDBLOCK):
			f.Close()
			return nil, fmt.Errorf("cannot take the install lock %s: %w", s.LockPath, err)
		case !time.Now().Before(deadline):
			f.Close()
			return nil, ErrAnotherInstall
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// record is the content of the incomplete file. It is for a person who reads
// the node: the agent tests only that the file exists.
type record struct {
	StartedAt    time.Time `json:"startedAt"`
	AgentVersion string    `json:"agentVersion"`
	EntryPoint   string    `json:"entryPoint"`
}

// MarkChanging records that the install is about to change the node. The
// caller runs it before the first install command. The record is on disk when
// it returns, so a reboot during the install keeps it. A second call in one
// session does nothing.
func (s *Session) MarkChanging(agentVersion, entryPoint string) error {
	if s.marked {
		return nil
	}
	body, err := json.Marshal(record{
		StartedAt:    time.Now().UTC().Truncate(time.Second),
		AgentVersion: agentVersion,
		EntryPoint:   entryPoint,
	})
	if err != nil {
		return err
	}
	if err := writeDurably(s.store.IncompletePath, append(body, '\n')); err != nil {
		return err
	}
	s.marked = true
	return nil
}

// writeDurably replaces path with body in one rename, mode 0600, and syncs the
// file and its folder. It writes through no symbolic link.
func writeDurably(path string, body []byte) error {
	dir := filepath.Dir(path)
	if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
		return fmt.Errorf("%s is not a folder, and RunOS writes through no link", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("cannot create %s: %w", dir, err)
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file, and RunOS writes through no link", path)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cannot read the type of %s: %w", path, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("cannot write in %s: %w", dir, err)
	}
	name := tmp.Name()
	defer os.Remove(name) // a no-op after the rename
	_, err = tmp.Write(body)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("cannot write %s: %w", name, err)
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("cannot open %s to sync it: %w", dir, err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("cannot sync %s: %w", dir, err)
	}
	return nil
}

// Complete records that the install succeeded: it removes the incomplete fact,
// also one that an earlier install left.
func (s *Session) Complete() error { return s.store.Clear() }

// End releases the install lock. A second call does nothing.
func (s *Session) End() {
	if s.lock == nil {
		return
	}
	_ = unix.Flock(int(s.lock.Fd()), unix.LOCK_UN)
	_ = s.lock.Close()
	s.lock = nil
}

// Clear removes the incomplete fact. An absent file is a success.
func (s Store) Clear() error {
	if err := os.Remove(s.IncompletePath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("cannot remove the incomplete install file: %w", err)
	}
	return syncDir(filepath.Dir(s.IncompletePath))
}
