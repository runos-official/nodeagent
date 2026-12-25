package patchfacts

// The onset of a pending reboot.
//
// The distribution's package hooks write the reboot-required flag again on each
// later package run that needs a reboot, so the modification time of the flag
// alone is the time of the LAST such run. The reboot has been pending since the
// FIRST one. The agent therefore keeps the earliest onset that it saw in the
// current boot in a state file under /run, which the boot clears, as it clears
// the flag.
//
// The file holds the kernel boot id beside the onset, so a node that keeps /run
// across a boot does not carry an onset into the next one. The agent never
// compares the onset with the boot time: a backdated flag or a stepped clock
// keeps its onset for as long as the boot id is the same.
//
// Two limits. An onset that a later package run replaced before the first read
// by an agent with this rule is lost. A flag that is removed and created again
// between two reads keeps the old onset.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/runos-official/nodeagent/roslog"
	"golang.org/x/sys/unix"
)

const (
	onsetSchema = 1
	onsetMode   = 0o644
	// onsetDirMode is the mode of the folder when the agent has to create it.
	onsetDirMode = 0o755
	// maxOnsetFileSize is the largest state file the agent reads. The file it
	// writes is about 120 bytes.
	maxOnsetFileSize = 4 << 10
)

// onsetMu covers the read of the flag, the decision and the write, so a pass
// that saw an earlier flag time is never overwritten by one that saw a later
// time. One agent process runs on a node: the daemon holds a lock.
var onsetMu sync.Mutex

// errDamagedOnset marks a state file that was read and holds no usable onset.
// The agent replaces such a file. It leaves a file that it could not read.
var errDamagedOnset = errors.New("the onset state file is damaged")

// onsetState is the content of the state file.
type onsetState struct {
	Schema int    `json:"schema"`
	Onset  string `json:"onset"`
	BootID string `json:"bootId"`
}

// onsetStore keeps the onset of a pending reboot. Its dependencies are
// replaceable values, as those of Collector are.
type onsetStore struct {
	// path is the state file.
	path string
	// bootIDPath is the file that holds the kernel boot id.
	bootIDPath string

	read       func(path string) ([]byte, error)
	createTemp func(dir, pattern string) (*os.File, error)
	rename     func(from, to string) error
	remove     func(path string) error
	warn       func(msg string, err error, args ...any)

	// leftover is true when an interval ended and its state file could not be
	// removed, so the stored onset belongs to no pending reboot. since is then
	// the onset of the interval after it. onsetMu guards both.
	leftover bool
	since    time.Time

	// lastWarning is the failure text of the last pass that failed, empty after
	// a pass with no failure. onsetMu guards it.
	lastWarning string
}

// newOnsetStore returns the store of the node the agent runs on.
func newOnsetStore() *onsetStore {
	return &onsetStore{
		path:       pathRebootOnsetState,
		bootIDPath: pathBootID,
		read:       readNoFollow,
		createTemp: os.CreateTemp,
		rename:     os.Rename,
		remove:     os.Remove,
		warn:       roslog.W,
	}
}

// pending returns the onset to report for a reboot-required flag with the
// modification time flagged, and keeps that onset. A failure of the stored
// state never fails the read of the flag: the answer is then flagged, and the
// agent logs a warning. The caller holds onsetMu.
func (s *onsetStore) pending(flagged time.Time) time.Time {
	onset, err := s.keep(flagged)
	s.note(err)
	return onset
}

// ended removes the stored onset, because no reboot is pending. The caller
// holds onsetMu.
func (s *onsetStore) ended() {
	err := s.clear()
	s.leftover, s.since = err != nil, time.Time{}
	s.note(err)
}

// keep applies the onset rule. The returned time is always usable, also with an
// error.
func (s *onsetStore) keep(flagged time.Time) (time.Time, error) {
	// With no boot id the agent cannot tell whether a stored onset is from this
	// boot. It leaves the file, so a later pass that reads the boot id again
	// can still use it.
	bootID, err := s.bootID()
	if err != nil {
		return flagged, err
	}

	if s.leftover {
		// The stored onset is from an interval that ended. Replace it, and
		// keep the onset in memory until the file takes it.
		if s.since.IsZero() || flagged.Before(s.since) {
			s.since = flagged
		}
		onset := s.since
		if err := s.save(onset, bootID); err != nil {
			return onset, err
		}
		s.leftover, s.since = false, time.Time{}
		return onset, nil
	}

	stored, storedBootID, err := s.load()
	var damaged error
	if errors.Is(err, errDamagedOnset) {
		damaged = err
	} else if err != nil {
		return flagged, err
	}
	if storedBootID == bootID && !stored.After(flagged) {
		return stored, nil
	}

	// No stored onset, one from another boot, a damaged file or an earlier flag
	// time: the flag time is the onset.
	err = s.save(flagged, bootID)
	switch {
	case damaged == nil:
		return flagged, err
	case err == nil:
		return flagged, damaged
	}
	return flagged, fmt.Errorf("%w; %w", damaged, err)
}

// note logs a failure once per distinct text. A pass with no failure clears the
// remembered text, so a failure that returns later is logged again.
func (s *onsetStore) note(err error) {
	if err == nil {
		s.lastWarning = ""
		return
	}
	if text := err.Error(); text != s.lastWarning {
		s.lastWarning = text
		s.warn("Could not keep the onset of the pending reboot", err)
	}
}

func (s *onsetStore) bootID() (string, error) {
	b, err := os.ReadFile(s.bootIDPath)
	if err != nil {
		return "", fmt.Errorf("cannot read the boot id %s: %w", s.bootIDPath, cause(err))
	}
	id := strings.TrimSpace(string(b))
	if id == "" {
		return "", fmt.Errorf("the boot id %s is empty", s.bootIDPath)
	}
	return id, nil
}

// load reads the stored onset and its boot id. The boot id is empty, with no
// error, when there is no state file.
func (s *onsetStore) load() (time.Time, string, error) {
	present, err := s.check()
	if err != nil || !present {
		return time.Time{}, "", err
	}
	b, err := s.read(s.path)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("cannot read %s: %w", s.path, cause(err))
	}
	onset, bootID, err := decodeOnsetState(b)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("%w: %s: %v", errDamagedOnset, s.path, err)
	}
	return onset, bootID, nil
}

// decodeOnsetState reads the state file as exactly one JSON document.
func decodeOnsetState(b []byte) (time.Time, string, error) {
	if len(b) > maxOnsetFileSize {
		return time.Time{}, "", fmt.Errorf("it is above the %d byte limit", maxOnsetFileSize)
	}
	var st onsetState
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&st); err != nil {
		return time.Time{}, "", err
	}
	if _, err := dec.Token(); err != io.EOF {
		return time.Time{}, "", errors.New("content follows the JSON document")
	}
	if st.Schema != onsetSchema {
		return time.Time{}, "", fmt.Errorf("it has the schema %d, not %d", st.Schema, onsetSchema)
	}
	if st.BootID == "" {
		return time.Time{}, "", errors.New("it holds no boot id")
	}
	onset, err := time.Parse(time.RFC3339Nano, st.Onset)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("its onset is not a time: %v", err)
	}
	if onset.IsZero() {
		return time.Time{}, "", errors.New("its onset is the zero time")
	}
	return onset.UTC(), st.BootID, nil
}

// check says whether the agent may use the state file, before it reads, writes
// or removes it. The folder, when it exists, must be a real folder that belongs
// to the agent and that no other user can write. The file, when it exists, must
// be a regular file. present is true when the file exists.
func (s *onsetStore) check() (present bool, err error) {
	dir := filepath.Dir(s.path)
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("cannot read the folder %s: %w", dir, cause(err))
	case info.Mode()&fs.ModeSymlink != 0:
		return false, fmt.Errorf("the folder %s is a symbolic link", dir)
	case !info.IsDir():
		return false, fmt.Errorf("%s is not a folder", dir)
	case info.Mode().Perm()&0o022 != 0:
		return false, fmt.Errorf("the folder %s is writable by other users (mode %04o)", dir, info.Mode().Perm())
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Geteuid() {
		return false, fmt.Errorf("the folder %s does not belong to the user of the agent", dir)
	}

	info, err = os.Lstat(s.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("cannot read %s: %w", s.path, cause(err))
	case info.Mode()&fs.ModeSymlink != 0:
		return false, fmt.Errorf("%s is a symbolic link", s.path)
	case !info.Mode().IsRegular():
		return false, fmt.Errorf("%s is not a regular file", s.path)
	}
	return true, nil
}

// save writes the state file through a temporary file in the same folder and
// one rename. It does not flush the file to a disk: the folder is on a memory
// file system, and a power loss is a boot, which ends the interval.
func (s *onsetStore) save(onset time.Time, bootID string) error {
	body, err := json.Marshal(onsetState{Schema: onsetSchema, Onset: onset.UTC().Format(time.RFC3339Nano), BootID: bootID})
	if err != nil {
		return fmt.Errorf("cannot encode the onset state: %w", err)
	}
	body = append(body, '\n')

	dir := filepath.Dir(s.path)
	if err := os.Mkdir(dir, onsetDirMode); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("cannot create the folder %s: %w", dir, cause(err))
	}
	// The checks run before the write, never after it.
	if _, err := s.check(); err != nil {
		return err
	}

	// The error texts name the state file and never the temporary file, whose
	// random name would make each failure a new text.
	failed := func(err error) error {
		return fmt.Errorf("cannot write %s: %w", s.path, cause(err))
	}
	tmp, err := s.createTemp(dir, ".reboot-required-onset-*.tmp")
	if err != nil {
		return failed(err)
	}
	name := tmp.Name()
	// After the rename there is nothing left under this name.
	defer func() { _ = os.Remove(name) }()

	_, err = tmp.Write(body)
	if err == nil {
		err = tmp.Chmod(onsetMode)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return failed(err)
	}
	if err := s.rename(name, s.path); err != nil {
		return failed(err)
	}
	return nil
}

// clear removes the state file. No file is not a failure.
func (s *onsetStore) clear() error {
	present, err := s.check()
	if err != nil || !present {
		return err
	}
	if err := s.remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cannot remove %s: %w", s.path, cause(err))
	}
	return nil
}

// readNoFollow reads at most one byte more than the size limit from a regular
// file, and never through a symbolic link. It does not wait on a pipe.
func readNoFollow(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("it is not a regular file")
	}
	return io.ReadAll(io.LimitReader(f, maxOnsetFileSize+1))
}

// cause drops the operation and the file names of a file system error. The
// message that wraps it names the file.
func cause(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		return linkErr.Err
	}
	return err
}
