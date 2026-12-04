package patchfacts

import (
	"os"
)

// Sources are the node reads of a Collector that another package can replace.
// A nil field keeps the default read of the node. The apply code of
// uc/autosecurity builds its classifier read from the same fake node as its
// writes, so its tests prove the write and the read-back together.
type Sources struct {
	// Run runs one program with its arguments and returns its combined output.
	Run func(name string, args ...string) (string, error)
	// ReadFile reads one file.
	ReadFile func(path string) ([]byte, error)
	// ReadDir lists one directory.
	ReadDir func(path string) ([]os.DirEntry, error)
}

// NewFrom returns a Collector that reads through s.
func NewFrom(s Sources) *Collector {
	c := New()
	if s.Run != nil {
		c.run = s.Run
	}
	if s.ReadFile != nil {
		c.readFile = s.ReadFile
	}
	if s.ReadDir != nil {
		c.readDir = s.ReadDir
	}
	return c
}

// The states of one RunOS policy path, as AutomaticUpdates reports them.
const (
	PolicyFileAbsent      = "absent"
	PolicyFileValid       = "valid"
	PolicyFileModified    = "modified"
	PolicyFileUnsupported = "unsupported"
	PolicyFileUnmarked    = "unmarked"
	PolicyFileUnreadable  = "unreadable"
)

// PolicyFileStatus is the state of one RunOS policy path.
type PolicyFileStatus struct {
	// Path is one of RunOSPolicyPaths.
	Path string
	// Kind is one of the PolicyFile constants.
	Kind string
	// Detail says why the file is unmarked or unreadable.
	Detail string
	// Body is every byte after the first line, set when Kind is
	// PolicyFileValid.
	Body []byte
}

// Marked reports whether the file carries a parsed ownership line.
func (s PolicyFileStatus) Marked() bool {
	switch s.Kind {
	case PolicyFileValid, PolicyFileModified, PolicyFileUnsupported:
		return true
	}
	return false
}

// AutomaticUpdates is the automatic update part of one record, with the detail
// that the apply code needs before it changes anything.
type AutomaticUpdates struct {
	// State is one of the four unit states of contract K1.
	State string
	// Reason is the fieldErrors entry of automaticUpdateUnitState. It is empty
	// for a known state.
	Reason string
	// UnitsRead is false when a unit read or the apt periodic read failed. The
	// state is then unknown because RunOS could not read the node, not because
	// the node matches no rule.
	UnitsRead bool
	// Files are the three RunOS policy paths, in the order of
	// RunOSPolicyPaths.
	Files []PolicyFileStatus
	// PolicyVersion is autoUpdatePolicyVersion of the record.
	PolicyVersion *int
	// KernelPackagesExcluded is kernelPackagesExcluded of the record.
	KernelPackagesExcluded *bool
}

// ReadAutomaticUpdates reads the automatic update state of the node with the
// same rules as Collect. It runs only rows of the command table and changes
// nothing.
func (c *Collector) ReadAutomaticUpdates() AutomaticUpdates {
	var rec Record
	files, unitsRead := c.readUnitState(&rec)
	out := AutomaticUpdates{
		State:                  rec.AutomaticUpdateUnitState,
		Reason:                 rec.FieldErrors["automaticUpdateUnitState"],
		UnitsRead:              unitsRead,
		PolicyVersion:          rec.AutoUpdatePolicyVersion,
		KernelPackagesExcluded: rec.KernelPackagesExcluded,
	}
	for _, f := range files {
		out.Files = append(out.Files, PolicyFileStatus{Path: f.path, Kind: f.kind.String(), Detail: f.detail, Body: f.body})
	}
	return out
}

// ProbeGPU runs the PCI probe of the record and returns GPUPresent,
// GPUAbsent or GPUUnknown, and the reason for an unknown result.
func (c *Collector) ProbeGPU() (string, string) {
	return c.probeGPU()
}

// String names the kind with its PolicyFile constant.
func (k policyFileKind) String() string {
	switch k {
	case policyAbsent:
		return PolicyFileAbsent
	case policyValid:
		return PolicyFileValid
	case policyModified:
		return PolicyFileModified
	case policyUnsupported:
		return PolicyFileUnsupported
	case policyUnmarked:
		return PolicyFileUnmarked
	}
	return PolicyFileUnreadable
}
