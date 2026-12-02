package autosecurity

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/uc/installstate"
)

// stockAptConf is the apt configuration that a stock Ubuntu 24.04 node carries
// before RunOS writes anything: the Ubuntu unattended-upgrades file and the
// periodic file, as read on a lab node (docs/measurements, section 4.1).
var stockAptConf = map[string]string{
	"/etc/apt/apt.conf.d/10periodic": `APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Download-Upgradeable-Packages "0";
APT::Periodic::AutocleanInterval "0";
`,
	"/etc/apt/apt.conf.d/20auto-upgrades": `APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "1";
`,
	"/etc/apt/apt.conf.d/50unattended-upgrades": `Unattended-Upgrade::Allowed-Origins {
	"${distro_id}:${distro_codename}";
	"${distro_id}:${distro_codename}-security";
	"${distro_id}ESMApps:${distro_codename}-apps-security";
	"${distro_id}ESM:${distro_codename}-infra-security";
};
Unattended-Upgrade::DevRelease "auto";
`,
}

// fakeUnit is one systemd unit of the fake node.
type fakeUnit struct {
	load, file, active string
	// preset is the unit file state that unmask returns to.
	preset string
	// runtimeMask stays in place when systemctl unmask removes a persistent mask.
	runtimeMask bool
}

// fakeNode is a node made of files, units and a command log. The apt
// configuration that apt-config prints is built from the files under
// /etc/apt/apt.conf.d in sorted order, so a RunOS file, a removed RunOS file
// and a later file of the node owner all change what apt-config reports.
type fakeNode struct {
	t        *testing.T
	files    map[string][]byte
	symlinks map[string]bool
	units    map[string]*fakeUnit
	gpu      string
	noUU     bool
	busy     bool
	// fail makes every run whose argv starts with the key fail.
	fail map[string]error
	// failWrite and failRemove make a write or remove of the path fail.
	failWrite  map[string]error
	failRemove map[string]error
	lstatErr   map[string]error
	// unitStateAfterEnable overrides the unit file state that enable sets.
	unitStateAfterEnable string
	// install and installErr are what the read of the node install facts
	// answers.
	install    installstate.State
	installErr error
	// onLock runs when the apply lock is taken.
	onLock func()
	// after runs a hook after the command whose recorded call text is the
	// key, to model a unit that starts on its own.
	after map[string]func()
	// calls is every change and every command, in order.
	calls []string
}

// newMaskedNode is a RunOS node as node install leaves it: the stock Ubuntu
// files, the kubelet kubeconfig of the join, and the five units masked.
func newMaskedNode(t *testing.T) *fakeNode {
	f := &fakeNode{t: t, files: map[string][]byte{}, symlinks: map[string]bool{}, gpu: "absent", fail: map[string]error{}, failWrite: map[string]error{}, failRemove: map[string]error{}}
	for p, c := range stockAptConf {
		f.files[p] = []byte(c)
	}
	f.files[kubeletKubeconfig] = []byte("apiVersion: v1\n")
	f.units = map[string]*fakeUnit{
		"apt-daily.timer":             {preset: "enabled"},
		"apt-daily.service":           {preset: "static"},
		"apt-daily-upgrade.timer":     {preset: "enabled"},
		"apt-daily-upgrade.service":   {preset: "static"},
		"unattended-upgrades.service": {preset: "enabled"},
	}
	for _, u := range f.units {
		u.load, u.file, u.active = "masked", "masked", "inactive"
	}
	return f
}

// newHandSetNode is a stock node whose units somebody enabled by hand.
func newHandSetNode(t *testing.T) *fakeNode {
	f := newMaskedNode(t)
	for _, u := range f.units {
		u.load, u.file = "loaded", u.preset
	}
	f.units["apt-daily.timer"].active = "active"
	f.units["apt-daily-upgrade.timer"].active = "active"
	return f
}

// newManagedNode is a node on which RunOS applied the policy.
func newManagedNode(t *testing.T, excluded, forced bool) *fakeNode {
	f := newMaskedNode(t)
	files, err := Render(excluded, forced)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	for p, b := range files {
		f.files[p] = b
	}
	for _, u := range f.units {
		u.load, u.file = "loaded", u.preset
	}
	f.units["apt-daily.timer"].active = "active"
	f.units["apt-daily-upgrade.timer"].active = "active"
	return f
}

func (f *fakeNode) node() *Node {
	return &Node{
		Run:      f.run,
		ReadFile: f.readFile,
		ReadDir: func(string) ([]os.DirEntry, error) {
			return nil, errors.New("the fake node has no directory listing")
		},
		Lstat:     f.lstat,
		WriteFile: f.writeFile,
		Remove:    f.remove,
		MkdirAll:  func(string) error { return nil },
		LookPath: func(file string) (string, error) {
			if f.noUU {
				return "", errors.New("not found")
			}
			return "/usr/bin/" + file, nil
		},
		ProbeGPU: func() string { return f.gpu },
		Lock: func(context.Context) (func(), error) {
			if f.busy {
				return nil, ErrBusy
			}
			f.calls = append(f.calls, "lock")
			if f.onLock != nil {
				f.onLock()
			}
			return func() { f.calls = append(f.calls, "unlock") }, nil
		},
		InstallState:   func() (installstate.State, error) { return f.install, f.installErr },
		CommandTimeout: time.Second,
	}
}

func (f *fakeNode) readFile(path string) ([]byte, error) {
	b, ok := f.files[path]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return append([]byte(nil), b...), nil
}

type fakeInfo struct {
	name string
	link bool
}

func (i fakeInfo) Name() string { return i.name }
func (i fakeInfo) Size() int64  { return 0 }
func (i fakeInfo) Mode() fs.FileMode {
	if i.link {
		return fs.ModeSymlink | 0o777
	}
	return 0o644
}
func (i fakeInfo) ModTime() time.Time { return time.Time{} }
func (i fakeInfo) IsDir() bool        { return false }
func (i fakeInfo) Sys() any           { return nil }

func (f *fakeNode) lstat(path string) (fs.FileInfo, error) {
	if err := f.lstatErr[path]; err != nil {
		return nil, err
	}
	if f.symlinks[path] {
		return fakeInfo{name: path, link: true}, nil
	}
	if _, ok := f.files[path]; ok {
		return fakeInfo{name: path}, nil
	}
	return nil, fs.ErrNotExist
}

func (f *fakeNode) writeFile(path string, data []byte) error {
	if err := f.failWrite[path]; err != nil {
		return err
	}
	f.calls = append(f.calls, "write "+path)
	f.files[path] = append([]byte(nil), data...)
	return nil
}

func (f *fakeNode) remove(path string) error {
	if err := f.failRemove[path]; err != nil {
		return err
	}
	f.calls = append(f.calls, "remove "+path)
	if _, ok := f.files[path]; !ok {
		return fs.ErrNotExist
	}
	delete(f.files, path)
	return nil
}

func (f *fakeNode) run(ctx context.Context, name string, args ...string) (string, error) {
	argv := strings.Join(append([]string{name}, args...), " ")
	isShow := name == "systemctl" && len(args) > 0 && args[0] == "show"
	if !isShow {
		f.calls = append(f.calls, "run "+argv)
	}
	// A real command started on an ended context fails at once.
	if err := ctx.Err(); err != nil {
		return "", err
	}
	for prefix, err := range f.fail {
		if strings.HasPrefix(argv, prefix) {
			return "simulated failure", err
		}
	}
	if hook := f.after["run "+argv]; hook != nil {
		defer hook()
	}
	switch {
	case isShow:
		// systemctl show prints one block per unit, separated by a blank line.
		var blocks []string
		for _, unit := range args[1:] {
			if strings.HasPrefix(unit, "--") {
				continue
			}
			u, ok := f.units[unit]
			if !ok {
				return "", fmt.Errorf("no unit %s", unit)
			}
			blocks = append(blocks, fmt.Sprintf("Id=%s\nLoadState=%s\nUnitFileState=%s\nActiveState=%s\n", unit, u.load, u.file, u.active))
		}
		return strings.Join(blocks, "\n"), nil
	case argv == "apt-config dump APT::Periodic":
		return f.aptDump("APT::Periodic"), nil
	case argv == "apt-config dump Unattended-Upgrade APT::Periodic":
		return f.aptDump("Unattended-Upgrade", "APT::Periodic"), nil
	case name == "systemctl" && args[0] == "stop":
		for _, unit := range args[1:] {
			f.unit(unit).active = "inactive"
		}
	case name == "systemctl" && args[0] == "start":
		for _, unit := range args[1:] {
			u := f.unit(unit)
			if u.load == "masked" {
				return "Unit is masked.", errors.New("exit status 1")
			}
			u.active = "active"
		}
	case name == "systemctl" && args[0] == "mask":
		for _, unit := range args[1:] {
			u := f.unit(unit)
			u.load, u.file = "masked", "masked"
		}
	case name == "systemctl" && args[0] == "unmask":
		for _, unit := range args[1:] {
			u := f.unit(unit)
			if u.runtimeMask {
				u.load, u.file = "masked", "masked-runtime"
			} else {
				u.load, u.file = "loaded", u.preset
			}
		}
	case name == "systemctl" && args[0] == "enable" && args[1] == "--now":
		for _, unit := range args[2:] {
			u := f.unit(unit)
			if u.load == "masked" {
				return "Unit is masked.", errors.New("exit status 1")
			}
			u.file = "enabled"
			if f.unitStateAfterEnable != "" {
				u.file = f.unitStateAfterEnable
			}
			u.active = "active"
		}
	default:
		f.t.Errorf("the fake node does not know the command %q", argv)
		return "", errors.New("unknown command")
	}
	return "", nil
}

func (f *fakeNode) unit(name string) *fakeUnit {
	u, ok := f.units[name]
	if !ok {
		f.t.Fatalf("the fake node has no unit %s", name)
	}
	return u
}

// aptDump prints the merged apt configuration of the files under
// /etc/apt/apt.conf.d in the form of apt-config dump, for the named trees.
func (f *fakeNode) aptDump(trees ...string) string {
	var paths []string
	for p := range f.files {
		if strings.HasPrefix(p, "/etc/apt/apt.conf.d/") {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	var order []string
	scalars := map[string]string{}
	lists := map[string][]string{}
	seen := map[string]bool{}
	note := func(k string) {
		if !seen[k] {
			seen[k] = true
			order = append(order, k)
		}
	}
	for _, p := range paths {
		block := ""
		for _, raw := range strings.Split(string(f.files[p]), "\n") {
			line := strings.TrimSpace(raw)
			switch {
			case line == "" || strings.HasPrefix(line, "//"):
			case strings.HasPrefix(line, "#clear "):
				k := strings.TrimSuffix(strings.TrimPrefix(line, "#clear "), ";")
				delete(lists, k)
				delete(scalars, k)
			case strings.HasSuffix(line, "{"):
				block = strings.TrimSpace(strings.TrimSuffix(line, "{"))
				note(block)
				if _, ok := lists[block]; !ok {
					lists[block] = []string{}
				}
			case line == "};":
				block = ""
			case block != "":
				lists[block] = append(lists[block], strings.Trim(strings.TrimSuffix(line, ";"), `"`))
			default:
				k, v, _ := strings.Cut(strings.TrimSuffix(line, ";"), " ")
				note(k)
				scalars[k] = strings.Trim(v, `"`)
			}
		}
	}
	var out []string
	for _, tree := range trees {
		out = append(out, tree+` "";`)
		for _, k := range order {
			if !strings.HasPrefix(k, tree+"::") {
				continue
			}
			if l, ok := lists[k]; ok {
				out = append(out, k+` "";`)
				for _, v := range l {
					out = append(out, fmt.Sprintf("%s:: %q;", k, v))
				}
				continue
			}
			if v, ok := scalars[k]; ok {
				out = append(out, fmt.Sprintf("%s %q;", k, v))
			}
		}
	}
	return strings.Join(out, "\n") + "\n"
}

// unitsMasked reports whether all five units are masked.
func (f *fakeNode) unitsMasked() bool {
	for _, u := range f.units {
		if u.load != "masked" {
			return false
		}
	}
	return true
}

// changes are the calls that change the node: writes, removes and every
// systemctl command but show.
func (f *fakeNode) changes() []string {
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "write ") || strings.HasPrefix(c, "remove ") || strings.HasPrefix(c, "run systemctl ") {
			out = append(out, c)
		}
	}
	return out
}

// index returns the position of the first call with this prefix, or -1.
func (f *fakeNode) index(prefix string) int {
	for i, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}
