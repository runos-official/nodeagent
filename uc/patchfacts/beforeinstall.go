package patchfacts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// PathAutomaticUpdatesBeforeInstall is the state file that keeps the automatic
// update state of the node as `runos install` found it, before the install
// masked the units (finding 401). The folder survives a boot, unlike /run.
//
// `runos uninstall` keeps the file. After an uninstall the units stay masked,
// so a new reading would say masked and hide the first one. The field
// therefore means "before the first RunOS install on this operating system
// install"; a reinstall of the operating system removes the file.
//
// Limit (finding 426): a stock Ubuntu node has the automatic update units
// enabled, so the value on almost every new node is enabled_outside_runos. A
// consumer must not read that value as "a person set this node".
const PathAutomaticUpdatesBeforeInstall = "/var/lib/runos/automatic-updates-before-install.json"

// priorInstallPaths are files that a RunOS install creates in its first phase:
// the WireGuard public key, which the VPN install commands write and the VPN
// sync reads, and the kubelet configuration, which the Kubernetes join writes.
// Either one means an install already ran here, so the units may already be
// masked by RunOS, and a reading now would not be the state before the install.
var priorInstallPaths = []string{"/etc/wireguard/public_key", "/etc/kubernetes/kubelet.conf"}

// maxBeforeInstallFileSize is the largest state file the collector reads. The
// file RunOS writes is about a hundred bytes.
const maxBeforeInstallFileSize = 4 << 10

// BeforeInstallOutcome says what RecordAutomaticUpdatesBeforeInstall did.
type BeforeInstallOutcome int

const (
	// BeforeInstallRecorded: the state file was written.
	BeforeInstallRecorded BeforeInstallOutcome = iota + 1
	// BeforeInstallAlreadyRecorded: a state file exists and was left as it is.
	// The first reading wins, because a second install after a failed first
	// one finds the units already masked.
	BeforeInstallAlreadyRecorded
	// BeforeInstallSkippedPriorInstall: no state file exists, and the node
	// already carries a RunOS install, so nothing was written. No record is the
	// honest value on a node that an older agent installed.
	BeforeInstallSkippedPriorInstall
)

func (o BeforeInstallOutcome) String() string {
	switch o {
	case BeforeInstallRecorded:
		return "recorded"
	case BeforeInstallAlreadyRecorded:
		return "already recorded"
	case BeforeInstallSkippedPriorInstall:
		return "skipped, the node already carries a RunOS install"
	}
	return fmt.Sprintf("BeforeInstallOutcome(%d)", int(o))
}

// beforeInstallState is the content of the state file.
type beforeInstallState struct {
	State        string    `json:"state"`
	RecordedAt   time.Time `json:"recordedAt"`
	AgentVersion string    `json:"agentVersion"`
}

// RecordAutomaticUpdatesBeforeInstall records the automatic update state of
// this node before the install changes it. Each `runos install` entry point
// calls it before it fetches a command list. It reads the node with the same
// classifier as the patch facts record and runs only rows of the command
// table. The caller logs an error and goes on with the install. An error beside
// BeforeInstallRecorded means that a read failed and the record says unknown.
func RecordAutomaticUpdatesBeforeInstall(agentVersion string) (BeforeInstallOutcome, error) {
	return New().recordBeforeInstall(PathAutomaticUpdatesBeforeInstall, priorInstallPaths, agentVersion)
}

func (c *Collector) recordBeforeInstall(path string, prior []string, agentVersion string) (BeforeInstallOutcome, error) {
	dir := filepath.Dir(path)

	// The checks run before any write.
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&fs.ModeSymlink != 0 {
			return 0, fmt.Errorf("%s is a symbolic link; RunOS does not write through it", path)
		}
		return BeforeInstallAlreadyRecorded, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("cannot read %s: %w", path, err)
	}
	if info, err := os.Lstat(dir); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return 0, fmt.Errorf("the folder %s is a symbolic link; RunOS does not write through it", dir)
	}
	for _, p := range prior {
		_, err := c.stat(p)
		if err == nil {
			return BeforeInstallSkippedPriorInstall, nil
		}
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			// The first record stays for good, so a doubt writes none.
			return 0, fmt.Errorf("cannot tell whether an earlier RunOS install ran on this node, so nothing was recorded: %w", err)
		}
	}

	var scratch Record
	_, known := c.readUnitState(&scratch)
	body, err := json.Marshal(beforeInstallState{
		State:        scratch.AutomaticUpdateUnitState,
		RecordedAt:   c.now().UTC().Truncate(time.Second),
		AgentVersion: agentVersion,
	})
	if err != nil {
		return 0, err
	}
	body = append(body, '\n')

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, fmt.Errorf("cannot create %s: %w", dir, err)
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return 0, fmt.Errorf("%s is not a folder", dir)
	}
	outcome, err := writeNoReplace(path, body)
	if err == nil && !known {
		// The record says unknown, and the caller says why.
		err = fmt.Errorf("the state was recorded as %s: %s", UnitStateUnknown, scratch.FieldErrors["automaticUpdateUnitState"])
	}
	return outcome, err
}

// writeNoReplace writes body to path atomically and never replaces a file that
// is already there: it writes a temporary file in the same folder and links it
// to path. The link fails if anything, a symbolic link included, appeared at
// path in the meantime.
func writeNoReplace(path string, body []byte) (BeforeInstallOutcome, error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".automatic-updates-before-install-*")
	if err != nil {
		return 0, fmt.Errorf("cannot write in %s: %w", filepath.Dir(path), err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()
		return 0, fmt.Errorf("cannot write %s: %w", tmpName, err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return 0, fmt.Errorf("cannot set the mode of %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return 0, fmt.Errorf("cannot flush %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return 0, fmt.Errorf("cannot close %s: %w", tmpName, err)
	}
	if err := os.Link(tmpName, path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return BeforeInstallAlreadyRecorded, nil
		}
		return 0, fmt.Errorf("cannot create %s: %w", path, err)
	}
	return BeforeInstallRecorded, nil
}

// collectBeforeInstall fills automaticUpdatesBeforeInstall from the state file.
// No file gives null with no field error: no install recorded a state here.
func (c *Collector) collectBeforeInstall(rec *Record) {
	const field = "automaticUpdatesBeforeInstall"
	b, err := c.readFile(PathAutomaticUpdatesBeforeInstall)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			rec.noteFieldError(field, fmt.Sprintf("cannot read %s: %v", PathAutomaticUpdatesBeforeInstall, err))
		}
		return
	}
	if len(b) > maxBeforeInstallFileSize {
		rec.noteFieldError(field, fmt.Sprintf("%s holds %d bytes, above the %d byte limit", PathAutomaticUpdatesBeforeInstall, len(b), maxBeforeInstallFileSize))
		return
	}
	st, err := decodeBeforeInstallState(b)
	if err != nil {
		rec.noteFieldError(field, fmt.Sprintf("%s is not a state file: %v", PathAutomaticUpdatesBeforeInstall, err))
		return
	}
	switch st.State {
	case UnitStateMasked, UnitStateEnabledOutsideRunOS, UnitStateRunOSManaged, UnitStateUnknown:
		v := st.State
		rec.AutomaticUpdatesBeforeInstall = &v
	default:
		rec.noteFieldError(field, fmt.Sprintf("%s holds the state %q, which is not one of the four automatic update states", PathAutomaticUpdatesBeforeInstall, st.State))
	}
}

// decodeBeforeInstallState reads the state file as exactly one JSON document.
// White space may follow the document; any other content, a second JSON value
// included, makes the file damaged.
func decodeBeforeInstallState(b []byte) (beforeInstallState, error) {
	var st beforeInstallState
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&st); err != nil {
		return beforeInstallState{}, err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			err = errors.New("a second JSON value follows the document")
		}
		return beforeInstallState{}, fmt.Errorf("content follows the JSON document: %v", err)
	}
	return st, nil
}
