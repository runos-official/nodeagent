package patchfacts

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pciDevice is one device of a fake /sys/bus/pci/devices tree.
type pciDevice struct {
	addr      string
	class     string // the content of the class file; "" means no such file
	vendor    string // the content of the vendor file; "" means no such file
	classErr  error
	vendorErr error
}

// withPCI puts a fake PCI device tree on the node.
func withPCI(node *fakeNode, devices ...pciDevice) *fakeNode {
	if node.dirs == nil {
		node.dirs = map[string][]fakeDirEntry{}
	}
	if node.files == nil {
		node.files = map[string]string{}
	}
	if node.fileErrs == nil {
		node.fileErrs = map[string]error{}
	}
	entries := []fakeDirEntry{}
	for _, d := range devices {
		// The sysfs entries are symbolic links to the device folders, so the
		// probe must not filter on IsDir.
		entries = append(entries, fakeDirEntry{name: d.addr})
		base := pathPCIDevices + "/" + d.addr
		if d.class != "" {
			node.files[base+"/class"] = d.class
		}
		if d.classErr != nil {
			node.fileErrs[base+"/class"] = d.classErr
		}
		if d.vendor != "" {
			node.files[base+"/vendor"] = d.vendor
		}
		if d.vendorErr != nil {
			node.fileErrs[base+"/vendor"] = d.vendorErr
		}
	}
	node.dirs[pathPCIDevices] = entries
	return node
}

// The devices below carry the class and vendor values that the PCI ID list
// names for each part. The host bridge and the network device are on every
// node and are neither display nor accelerator.
var (
	hostBridge  = pciDevice{addr: "0000:00:00.0", class: "0x060000\n", vendor: "0x8086\n"}
	netDevice   = pciDevice{addr: "0000:00:03.0", class: "0x020000\n", vendor: "0x1af4\n"}
	nvidiaVGA   = pciDevice{addr: "0000:01:00.0", class: "0x030000\n", vendor: "0x10de\n"}
	nvidia3D    = pciDevice{addr: "0000:02:00.0", class: "0x030200\n", vendor: "0x10de\n"}
	accelerator = pciDevice{addr: "0000:03:00.0", class: "0x120000\n", vendor: "0x1da3\n"}
	aspeedBMC   = pciDevice{addr: "0000:04:00.0", class: "0x030000\n", vendor: "0x1a03\n"}
	matroxBMC   = pciDevice{addr: "0000:05:00.0", class: "0x030000\n", vendor: "0x102b\n"}
	qemuStdVGA  = pciDevice{addr: "0000:00:02.0", class: "0x030000\n", vendor: "0x1234\n"}
	virtioGPU   = pciDevice{addr: "0000:00:04.0", class: "0x038000\n", vendor: "0x1af4\n"}
	intelIGPU   = pciDevice{addr: "0000:00:02.1", class: "0x030000\n", vendor: "0x8086\n"}
	unknownVGA  = pciDevice{addr: "0000:06:00.0", class: "0x030000\n", vendor: "0x1d17\n"}
	msAccel     = pciDevice{addr: "0000:07:00.0", class: "0x120000\n", vendor: "0x1414\n"}
)

// T1, criterion 1. The GPU probe over a fake device tree.
func TestGPUPresenceOverAFakeDeviceTree(t *testing.T) {
	denied := &fs.PathError{Op: "open", Path: "class", Err: fs.ErrPermission}
	cases := []struct {
		name    string
		devices []pciDevice
		noTree  bool
		want    string
		errHint string // a part of the field error, for unknown
	}{
		{name: "an NVIDIA display device", devices: []pciDevice{hostBridge, nvidiaVGA}, want: GPUPresent},
		{name: "an NVIDIA 3D controller", devices: []pciDevice{hostBridge, nvidia3D}, want: GPUPresent},
		{name: "a processing accelerator", devices: []pciDevice{hostBridge, accelerator}, want: GPUPresent},
		{name: "an accelerator of a listed vendor still counts", devices: []pciDevice{msAccel}, want: GPUPresent},
		{name: "a display device of a vendor outside the list", devices: []pciDevice{unknownVGA}, want: GPUPresent},
		{name: "integrated graphics fail closed", devices: []pciDevice{intelIGPU}, want: GPUPresent},
		{name: "a listed adapter and an NVIDIA device", devices: []pciDevice{aspeedBMC, nvidiaVGA}, want: GPUPresent},
		{name: "no display or accelerator device", devices: []pciDevice{hostBridge, netDevice}, want: GPUAbsent},
		{name: "an empty tree", devices: nil, want: GPUAbsent},
		{name: "only an ASPEED BMC adapter", devices: []pciDevice{hostBridge, aspeedBMC}, want: GPUAbsent},
		{name: "only a Matrox BMC adapter", devices: []pciDevice{matroxBMC, netDevice}, want: GPUAbsent},
		{name: "the QEMU standard VGA", devices: []pciDevice{qemuStdVGA}, want: GPUAbsent},
		{name: "a virtio GPU", devices: []pciDevice{virtioGPU}, want: GPUAbsent},
		{name: "a missing device folder", noTree: true, want: GPUUnknown, errHint: pathPCIDevices},
		{name: "an unreadable class file", devices: []pciDevice{hostBridge, {addr: "0000:08:00.0", classErr: denied, vendor: "0x10de\n"}}, want: GPUUnknown, errHint: "0000:08:00.0/class"},
		{name: "a class file that is not a number", devices: []pciDevice{{addr: "0000:08:00.0", class: "display\n", vendor: "0x10de\n"}}, want: GPUUnknown, errHint: "0000:08:00.0/class"},
		{name: "a missing class file", devices: []pciDevice{{addr: "0000:08:00.0", vendor: "0x10de\n"}}, want: GPUUnknown, errHint: "0000:08:00.0/class"},
		{name: "an unreadable vendor file of a display device", devices: []pciDevice{{addr: "0000:08:00.0", class: "0x030000\n", vendorErr: denied}}, want: GPUUnknown, errHint: "0000:08:00.0/vendor"},
		{name: "a vendor file that is not a number", devices: []pciDevice{{addr: "0000:08:00.0", class: "0x030000\n", vendor: "aspeed\n"}}, want: GPUUnknown, errHint: "0000:08:00.0/vendor"},
		{name: "an unreadable vendor file of a network device does not matter", devices: []pciDevice{{addr: "0000:08:00.0", class: "0x020000\n", vendorErr: denied}}, want: GPUAbsent},
		{name: "an unreadable class file wins over a GPU", devices: []pciDevice{nvidiaVGA, {addr: "0000:08:00.0", classErr: denied}}, want: GPUUnknown, errHint: "0000:08:00.0/class"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := capturedNode(t)
			if tc.noTree {
				delete(node.dirs, pathPCIDevices)
			} else {
				withPCI(node, tc.devices...)
			}
			rec := collect(t, node)
			if rec.GPUPresence != tc.want {
				t.Fatalf("gpuPresence = %q, want %q (field error %q)", rec.GPUPresence, tc.want, rec.FieldErrors["gpuPresence"])
			}
			fe, hasErr := rec.FieldErrors["gpuPresence"]
			if tc.want == GPUUnknown {
				if !hasErr || !strings.Contains(fe, tc.errHint) {
					t.Errorf("field error = %q, want one that names %s", fe, tc.errHint)
				}
			} else if hasErr {
				t.Errorf("field error = %q, want none for %s", fe, tc.want)
			}
		})
	}
}

// The probe is a file read. It runs no command.
func TestGPUProbeRunsNoCommand(t *testing.T) {
	node := withPCI(capturedNode(t), nvidiaVGA)
	before := len(node.calls)
	var rec Record
	node.collector().collectGPUPresence(&rec)
	if len(node.calls) != before {
		t.Errorf("the GPU probe ran %v", node.calls[before:])
	}
}

// uuLog returns the captured unattended-upgrades log, cut after line n.
func uuLog(t *testing.T, n int) string {
	t.Helper()
	lines := strings.SplitAfter(fixture(t, "unattended_upgrades.log"), "\n")
	if n > len(lines) {
		t.Fatalf("the fixture has %d lines, not %d", len(lines), n)
	}
	return strings.Join(lines[:n], "")
}

// uuLines returns lines from..to (1-based, inclusive) of the captured log.
func uuLines(t *testing.T, from, to int) string {
	t.Helper()
	lines := strings.SplitAfter(fixture(t, "unattended_upgrades.log"), "\n")
	return strings.Join(lines[from-1:to], "")
}

func gzipText(t *testing.T, s string) string {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if _, err := zw.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func utc(s string) *time.Time {
	tm, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return &tm
}

func wantRun(t *testing.T, rec Record, at *time.Time, result *string) {
	t.Helper()
	switch {
	case at == nil && rec.LastUnattendedRunAt != nil:
		t.Errorf("lastUnattendedRunAt = %v, want null", rec.LastUnattendedRunAt)
	case at != nil && (rec.LastUnattendedRunAt == nil || !rec.LastUnattendedRunAt.Equal(*at)):
		t.Errorf("lastUnattendedRunAt = %v, want %v", rec.LastUnattendedRunAt, at)
	}
	switch {
	case result == nil && rec.LastUnattendedRunResult != nil:
		t.Errorf("lastUnattendedRunResult = %q, want null", *rec.LastUnattendedRunResult)
	case result != nil && (rec.LastUnattendedRunResult == nil || *rec.LastUnattendedRunResult != *result):
		t.Errorf("lastUnattendedRunResult = %v, want %q", deref(rec.LastUnattendedRunResult), *result)
	}
	if rec.LastUnattendedRunResult != nil && rec.LastUnattendedRunAt != nil && rec.LastUnattendedRunAt.Location() != time.UTC {
		t.Errorf("lastUnattendedRunAt is in %v, want UTC", rec.LastUnattendedRunAt.Location())
	}
}

func strPtr(s string) *string { return &s }

var (
	succeeded = strPtr(RunSucceeded)
	failed    = strPtr(RunFailed)
)

// T2, criterion 2. The captured log holds, in order: a dry run (lines 1-11), a
// run refused by a held package lock (12-15), a run whose dpkg step failed
// (16-55), an invocation refused by the shutdown lock (56), a download-only run
// (57-62), a run that installed 29 packages (63-71), and two runs that found
// nothing to install (72-78, 79-85). Each cut ends at a run boundary.
func TestLastUnattendedRunFromTheCapturedLog(t *testing.T) {
	cases := []struct {
		name   string
		lines  int
		at     *time.Time
		result *string
	}{
		{name: "a dry run only is not reported", lines: 11},
		{name: "a run refused by the package lock", lines: 15, at: utc("2026-12-01T04:18:58Z"), result: failed},
		{name: "a run whose dpkg step failed", lines: 55, at: utc("2026-12-01T04:19:48Z"), result: failed},
		{name: "an invocation refused by the shutdown lock", lines: 56, at: utc("2026-12-01T04:19:51Z"), result: failed},
		{name: "a download-only run is skipped", lines: 62, at: utc("2026-12-01T04:19:51Z"), result: failed},
		{name: "a run that installed packages", lines: 71, at: utc("2026-12-01T04:20:24Z"), result: succeeded},
		{name: "a run with nothing to install", lines: 78, at: utc("2026-12-01T04:20:25Z"), result: succeeded},
		{name: "the whole log", lines: 85, at: utc("2026-12-01T04:20:46Z"), result: succeeded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := capturedNode(t)
			node.files[pathUnattendedLog] = uuLog(t, tc.lines)
			rec := collect(t, node)
			wantRun(t, rec, tc.at, tc.result)
			if fe, ok := rec.FieldErrors["lastUnattendedRunAt"]; ok {
				t.Errorf("field error = %q, want none", fe)
			}
		})
	}
}

// The log times are local times. The reader converts them from the zone of the
// node to UTC.
func TestLastUnattendedRunConvertsLocalTimeToUTC(t *testing.T) {
	zone := time.FixedZone("node", 2*3600)
	run, ok, err := lastUnattendedRun(uuLog(t, 71), zone)
	if err != nil || !ok {
		t.Fatalf("lastUnattendedRun: ok %v, err %v", ok, err)
	}
	if want := utc("2026-12-01T02:20:24Z"); !run.at.Equal(*want) || run.at.Location() != time.UTC {
		t.Errorf("at = %v, want %v in UTC", run.at, want)
	}
}

// T2, the edges of the log reader.
func TestLastUnattendedRunEdges(t *testing.T) {
	denied := &fs.PathError{Op: "open", Path: pathUnattendedLog, Err: fs.ErrPermission}
	cases := []struct {
		name    string
		live    *string
		liveErr error
		rotated *string
		rotErr  error
		at      *time.Time
		result  *string
		errHint string
	}{
		{name: "no log file"},
		{name: "an empty log file", live: strPtr("")},
		{name: "a live file with no finished run and no rotated file", live: strPtr(uuLines(t, 57, 62))},
		{name: "a live file with no finished run reads the rotated file", live: strPtr(uuLines(t, 57, 62)), rotated: strPtr(gzipText(t, uuLog(t, 56))), at: utc("2026-12-01T04:19:51Z"), result: failed},
		{name: "no live file after a rotation reads the rotated file", rotated: strPtr(gzipText(t, uuLog(t, 78))), at: utc("2026-12-01T04:20:25Z"), result: succeeded},
		{name: "the live file wins over the rotated file", live: strPtr(uuLines(t, 72, 78)), rotated: strPtr(gzipText(t, uuLog(t, 56))), at: utc("2026-12-01T04:20:25Z"), result: succeeded},
		{name: "neither file holds a finished run", live: strPtr(uuLines(t, 57, 62)), rotated: strPtr(gzipText(t, uuLog(t, 11)))},
		{name: "an unreadable live file", liveErr: denied, errHint: pathUnattendedLog},
		{name: "an unreadable rotated file", live: strPtr(uuLines(t, 57, 62)), rotErr: denied, errHint: pathUnattendedLogRotated},
		{name: "a rotated file that is not gzip", live: strPtr(uuLines(t, 57, 62)), rotated: strPtr("not gzip"), errHint: pathUnattendedLogRotated},
		{name: "a log in no known form", live: strPtr("this is not a log line\nnor is this\n"), errHint: "no line in the form"},
		{
			// The program translates its messages. A node whose locale is not
			// English logs no start line that the reader knows, and the reader
			// must not guess a result. The fixture is a real run with
			// LANGUAGE=de that found nothing to install.
			name:    "a log in another language",
			live:    strPtr(fixture(t, "unattended_upgrades_de.log")),
			errHint: "does not recognise",
		},
		{
			// Finding 2122. A real English run that found nothing, then a real
			// run with LANGUAGE=de, cut from one captured log. The German run is
			// the latest invocation and the reader cannot classify it, so it
			// must not report the older English run as the last one.
			name:    "an English run followed by a translated run",
			live:    strPtr(fixture(t, "unattended_upgrades_en_then_de.log")),
			errHint: "line 8",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := capturedNode(t)
			if node.fileErrs == nil {
				node.fileErrs = map[string]error{}
			}
			if tc.live != nil {
				node.files[pathUnattendedLog] = *tc.live
			}
			if tc.liveErr != nil {
				node.fileErrs[pathUnattendedLog] = tc.liveErr
			}
			if tc.rotated != nil {
				node.files[pathUnattendedLogRotated] = *tc.rotated
			}
			if tc.rotErr != nil {
				node.fileErrs[pathUnattendedLogRotated] = tc.rotErr
			}
			rec := collect(t, node)
			wantRun(t, rec, tc.at, tc.result)
			fe, hasErr := rec.FieldErrors["lastUnattendedRunAt"]
			if tc.errHint == "" && hasErr {
				t.Errorf("field error = %q, want none", fe)
			}
			if tc.errHint != "" && !strings.Contains(fe, tc.errHint) {
				t.Errorf("field error = %q, want one that names %q", fe, tc.errHint)
			}
		})
	}
}

// Lines that the captured log does not hold but the program source can write.
// Each message text is copied from /usr/bin/unattended-upgrade 2.9.1; the log
// around it is built for this test.
func TestLastUnattendedRunSourceOnlyCases(t *testing.T) {
	const start = "2026-12-01 06:00:00,100 INFO Starting unattended upgrades script\n"
	cases := []struct {
		name   string
		log    string
		at     *time.Time
		result *string
	}{
		{
			name: "a conffile prompt makes the run unsuccessful",
			log: start +
				"2026-12-01 06:00:05,000 WARNING Package tzdata has conffile prompt and needs to be upgraded manually\n" +
				"2026-12-01 06:00:09,000 INFO All upgrades installed\n",
			at: utc("2026-12-01T06:00:09Z"), result: failed,
		},
		{
			name: "an exception with a traceback on continuation lines",
			log: start +
				"2026-12-01 06:00:07,000 ERROR An error occurred: boom\n" +
				"Traceback (most recent call last):\n" +
				"  File \"/usr/bin/unattended-upgrade\", line 1993, in main\n" +
				"RuntimeError: boom\n",
			at: utc("2026-12-01T06:00:07Z"), result: failed,
		},
		{
			name: "a warning that the program does not count as a failure",
			log: start +
				"2026-12-01 06:00:01,000 WARNING Unclean dpkg state detected, trying to correct\n" +
				"2026-12-01 06:00:02,000 WARNING dpkg --configure -a output:\n" +
				"Setting up tzdata ...\n" +
				"2026-12-01 06:00:09,000 INFO No packages found that can be upgraded unattended and no pending auto-removals\n",
			at: utc("2026-12-01T06:00:09Z"), result: succeeded,
		},
		{
			name: "a run cut before any outcome reports the run before it",
			log: start +
				"2026-12-01 06:00:09,000 INFO All upgrades installed\n" +
				"2026-12-02 06:00:00,100 INFO Starting unattended upgrades script\n" +
				"2026-12-02 06:00:02,000 INFO Packages that will be upgraded: tzdata\n",
			at: utc("2026-12-01T06:00:09Z"), result: succeeded,
		},
		{
			name: "the next invocation's first lines do not move the time of a run",
			log: start +
				"2026-12-01 06:00:09,000 INFO All upgrades installed\n" +
				"2026-12-02 06:00:00,000 INFO Checking if system is running on battery is skipped. Please install powermgmt-base package to check power status and skip installing updates when the system is running on battery.\n",
			at: utc("2026-12-01T06:00:09Z"), result: succeeded,
		},
		{
			name: "a dry run after a real run is skipped",
			log: start +
				"2026-12-01 06:00:09,000 INFO All upgrades installed\n" +
				"2026-12-02 06:00:00,100 INFO Starting unattended upgrades script\n" +
				"2026-12-02 06:00:01,000 INFO Option --dry-run given, *not* performing real actions\n" +
				"2026-12-02 06:00:05,000 INFO All upgrades installed\n",
			at: utc("2026-12-01T06:00:09Z"), result: succeeded,
		},
		{
			name: "a last line with no line break",
			log:  start + "2026-12-01 06:00:09,000 INFO All upgrades installed",
			at:   utc("2026-12-01T06:00:09Z"), result: succeeded,
		},
		{
			name: "lines before the first start line are not a run",
			log: "2026-12-01 05:00:00,000 INFO Skipping update check: today is 2,Tue,Tuesday but patch days are 6\n" +
				"2026-12-01 05:00:01,000 WARNING Could not figure out development release: no data\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := capturedNode(t)
			node.files[pathUnattendedLog] = tc.log
			rec := collect(t, node)
			wantRun(t, rec, tc.at, tc.result)
			if fe, ok := rec.FieldErrors["lastUnattendedRunAt"]; ok {
				t.Errorf("field error = %q, want none", fe)
			}
		})
	}
}

// Findings 2120 and 2122. The program takes its shutdown lock in main(),
// before run() logs the start line, and holds it for the whole run. A second
// invocation that finds the lock taken logs its refusal INSIDE the lines of the
// run that holds the lock. The refusal is a failed candidate of its own; it
// does not end the running run, whose later outcome then wins.
//
// The fixture is a real capture: run A installed one package behind a 12
// second DPkg::Pre-Invoke sleep, and a second invocation started during it.
func TestLastUnattendedRunWithAnOverlappingInvocation(t *testing.T) {
	node := capturedNode(t)
	node.files[pathUnattendedLog] = fixture(t, "unattended_upgrades_overlap.log")
	rec := collect(t, node)
	wantRun(t, rec, utc("2026-12-01T04:39:14Z"), succeeded)
	if fe, ok := rec.FieldErrors["lastUnattendedRunAt"]; ok {
		t.Errorf("field error = %q, want none", fe)
	}
}

// The orderings of a lock refusal and the run that holds the lock. Each
// message is copied from the program source; the lines are built for the test.
func TestLastUnattendedRunLockRefusalOrderings(t *testing.T) {
	const (
		start   = "2026-12-01 06:00:00,000 INFO Starting unattended upgrades script\n"
		lock    = "2026-12-01 06:00:05,000 ERROR Lock file is already taken, exiting\n"
		success = "2026-12-01 06:03:00,000 INFO All upgrades installed\n"
		failure = "2026-12-01 06:03:00,000 ERROR Installing the upgrades failed!\n"
		early   = "2026-12-01 06:00:02,000 ERROR GetArchives() failed: no space\n"
	)
	cases := []struct {
		name   string
		log    string
		at     *time.Time
		result *string
	}{
		{name: "a refusal during a run that then succeeds", log: start + lock + success, at: utc("2026-12-01T06:03:00Z"), result: succeeded},
		{name: "a refusal during a run that then fails", log: start + lock + failure, at: utc("2026-12-01T06:03:00Z"), result: failed},
		{name: "a refusal during a run that failed early and went on", log: start + early + lock + success, at: utc("2026-12-01T06:03:00Z"), result: failed},
		{name: "a refusal after a finished run", log: start + "2026-12-01 06:00:03,000 INFO All upgrades installed\n" + lock, at: utc("2026-12-01T06:00:05Z"), result: failed},
		{name: "a refusal during a run that is still going", log: start + lock + "2026-12-01 06:00:06,000 INFO Packages that will be upgraded: tzdata\n", at: utc("2026-12-01T06:00:05Z"), result: failed},
		{name: "a refusal during a dry run that then succeeds", log: start + "2026-12-01 06:00:01,000 INFO Option --dry-run given, *not* performing real actions\n" + lock + success, at: utc("2026-12-01T06:00:05Z"), result: failed},
		{name: "a refusal with no run in the file", log: lock, at: utc("2026-12-01T06:00:05Z"), result: failed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := capturedNode(t)
			node.files[pathUnattendedLog] = tc.log
			rec := collect(t, node)
			wantRun(t, rec, tc.at, tc.result)
			if fe, ok := rec.FieldErrors["lastUnattendedRunAt"]; ok {
				t.Errorf("field error = %q, want none", fe)
			}
		})
	}
}

// Finding 2122. A line that the reader does not recognise AFTER the reported
// run means the latest invocation cannot be classified, so both fields are
// null with a field error. An unrecognised line BEFORE the reported run does
// not matter, because a later run is classified.
func TestLastUnattendedRunUnclassifiedLaterLines(t *testing.T) {
	en := fixture(t, "unattended_upgrades_en_then_de.log")
	enLines := strings.SplitAfter(en, "\n")
	englishRun := strings.Join(enLines[:7], "")
	germanRun := strings.Join(enLines[7:], "")
	laterEnglish := "2026-12-02 06:00:00,000 INFO Starting unattended upgrades script\n" +
		"2026-12-02 06:00:09,000 INFO No packages found that can be upgraded unattended and no pending auto-removals\n"
	cases := []struct {
		name    string
		log     string
		at      *time.Time
		result  *string
		errHint string
	}{
		{name: "a translated run before a later English run", log: englishRun + germanRun + laterEnglish, at: utc("2026-12-02T06:00:09Z"), result: succeeded},
		{name: "a translated run after the English run", log: englishRun + germanRun, errHint: "line 8"},
		{name: "an unknown English line after the run", log: englishRun + "2026-12-01 05:00:00,000 WARNING A message from a newer version\n", errHint: "A message from a newer version"},
		{name: "an unknown line inside the reported run, before its outcome", log: "2026-12-01 06:00:00,000 INFO Starting unattended upgrades script\n2026-12-01 06:00:01,000 INFO A message from a newer version\n2026-12-01 06:00:09,000 INFO All upgrades installed\n", at: utc("2026-12-01T06:00:09Z"), result: succeeded},
		{name: "a DEBUG line after the run is ignored", log: englishRun + "2026-12-01 05:00:00,000 DEBUG InstCount=0 DelCount=0 BrokenCount=0\n", at: utc("2026-12-01T04:20:46Z"), result: succeeded},
		{name: "a translated download-only run after the English run", log: englishRun + strings.Join(enLines[7:13], ""), errHint: "line 8"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := capturedNode(t)
			node.files[pathUnattendedLog] = tc.log
			rec := collect(t, node)
			wantRun(t, rec, tc.at, tc.result)
			fe, hasErr := rec.FieldErrors["lastUnattendedRunAt"]
			if tc.errHint == "" && hasErr {
				t.Errorf("field error = %q, want none", fe)
			}
			if tc.errHint != "" && !strings.Contains(fe, tc.errHint) {
				t.Errorf("field error = %q, want one that names %q", fe, tc.errHint)
			}
		})
	}
}

// The known-message rule must not refuse a legitimate English log: every
// INFO-or-higher line of the captured English logs is recognised, and so is
// every line of the source-only cases.
func TestEveryCapturedEnglishLineIsRecognised(t *testing.T) {
	for _, name := range []string{"unattended_upgrades.log", "unattended_upgrades_overlap.log"} {
		lines := strings.Split(fixture(t, name), "\n")
		for i, line := range lines {
			m := uuLinePattern.FindStringSubmatch(line)
			if m == nil || m[2] == "DEBUG" {
				continue
			}
			multi := i+1 < len(lines) && lines[i+1] != "" && !uuLinePattern.MatchString(lines[i+1])
			if !uuKnownMessage(m[3], multi) {
				t.Errorf("%s line %d is not recognised: %q", name, i+1, m[3])
			}
		}
	}
	for _, msg := range []string{
		"Package tzdata has conffile prompt and needs to be upgraded manually",
		"Unclean dpkg state detected, trying to correct",
		"Skipping update check: today is 2,Tue,Tuesday but patch days are 6",
		"Package zlib1g is kept back because a related package is kept back or due to local apt_preferences(5).",
		"Found /var/run/reboot-required, rebooting",
		"Found /var/run/reboot-required, but not rebooting because root is logged in.",
		"Enabled logging to syslog via daemon facility ",
	} {
		if !uuKnownMessage(msg, false) {
			t.Errorf("not recognised: %q", msg)
		}
	}
	// A multi-line message is matched on the text before its first
	// placeholder, because an argument can carry the line break.
	if !uuKnownMessage("error message: E:Sub-process /usr/bin/dpkg returned an error code (1)", true) {
		t.Error("a multi-line error message is not recognised")
	}
	if !uuKnownMessage("dpkg --configure -a output:", true) {
		t.Error("the dpkg output head is not recognised")
	}
	for _, msg := range []string{
		"Skript für automatische Systemaktualisierung wird gestartet",
		"All upgrades installed, or not",
		"",
	} {
		if uuKnownMessage(msg, false) {
			t.Errorf("recognised, but must not be: %q", msg)
		}
	}
}

// The two run fields are always set together, and the apt history plays no part.
func TestLastUnattendedRunIgnoresTheAptHistory(t *testing.T) {
	node := capturedNode(t)
	rec := collect(t, node)
	if rec.LastPackageRunAt == nil {
		t.Fatal("the captured node has an apt history run; the test needs one")
	}
	wantRun(t, rec, nil, nil)
}

// T3. kernelPackagesExcluded from the declaration line of the apt policy file.
func TestKernelPackagesExcluded(t *testing.T) {
	declTrue := KernelExclusionDeclaration(true)
	declFalse := KernelExclusionDeclaration(false)
	body := "Unattended-Upgrade::Automatic-Reboot \"false\";\n"
	denied := &fs.PathError{Op: "open", Path: PathRunOSUnattendedUpgrades, Err: fs.ErrPermission}
	cases := []struct {
		name    string
		content *string
		readErr error
		want    *bool
		wantErr bool
	}{
		{name: "absent"},
		{name: "valid, declares true", content: strPtr(runosFile(t, PathRunOSUnattendedUpgrades, PolicyFormat, declTrue+"\n"+body)), want: boolPtr(true)},
		{name: "valid, declares false", content: strPtr(runosFile(t, PathRunOSUnattendedUpgrades, PolicyFormat, declFalse+"\n"+body)), want: boolPtr(false)},
		{name: "valid, no declaration line", content: strPtr(runosFile(t, PathRunOSUnattendedUpgrades, PolicyFormat, body)), wantErr: true},
		{name: "valid, a damaged declaration line", content: strPtr(runosFile(t, PathRunOSUnattendedUpgrades, PolicyFormat, "// runos-policy kernel-packages-excluded=yes\n"+body)), wantErr: true},
		{name: "modified", content: strPtr(runosFile(t, PathRunOSUnattendedUpgrades, PolicyFormat, declTrue+"\n"+body) + "// a hand edit\n"), wantErr: true},
		{name: "unsupported format", content: strPtr(runosFile(t, PathRunOSUnattendedUpgrades, PolicyFormat+1, declTrue+"\n"+body)), wantErr: true},
		{name: "unmarked", content: strPtr(declTrue + "\n" + body), wantErr: true},
		{name: "unreadable", readErr: denied, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := managedNode(t)
			delete(node.files, PathRunOSUnattendedUpgrades)
			if tc.content != nil {
				node.files[PathRunOSUnattendedUpgrades] = *tc.content
			}
			if tc.readErr != nil {
				node.fileErrs = map[string]error{PathRunOSUnattendedUpgrades: tc.readErr}
			}
			rec := collect(t, node)
			switch {
			case tc.want == nil && rec.KernelPackagesExcluded != nil:
				t.Errorf("kernelPackagesExcluded = %v, want null", *rec.KernelPackagesExcluded)
			case tc.want != nil && (rec.KernelPackagesExcluded == nil || *rec.KernelPackagesExcluded != *tc.want):
				t.Errorf("kernelPackagesExcluded = %v, want %v", deref(rec.KernelPackagesExcluded), *tc.want)
			}
			fe, hasErr := rec.FieldErrors["kernelPackagesExcluded"]
			if hasErr != tc.wantErr {
				t.Errorf("field error = %q (present %v), want present %v", fe, hasErr, tc.wantErr)
			}
			if hasErr && !strings.Contains(fe, PathRunOSUnattendedUpgrades) {
				t.Errorf("field error = %q, want it to name %s", fe, PathRunOSUnattendedUpgrades)
			}
		})
	}
}

// T3. The builder and the reader agree, and the reader refuses every line the
// builder cannot produce.
func TestKernelExclusionDeclarationRoundTrip(t *testing.T) {
	for _, v := range []bool{true, false} {
		got, err := ParseKernelExclusionDeclaration(KernelExclusionDeclaration(v))
		if err != nil || got != v {
			t.Errorf("round trip of %v = %v, %v", v, got, err)
		}
	}
	if KernelExclusionDeclaration(true) != "// runos-policy kernel-packages-excluded=true" {
		t.Errorf("the declaration line is %q", KernelExclusionDeclaration(true))
	}
	for _, line := range []string{
		"",
		"// runos-policy kernel-packages-excluded=TRUE",
		"// runos-policy kernel-packages-excluded=1",
		"// runos-policy kernel-packages-excluded=true ",
		" // runos-policy kernel-packages-excluded=true",
		"# runos-policy kernel-packages-excluded=true",
		"//runos-policy kernel-packages-excluded=true",
		"// runos-policy kernel-packages-excluded=true\r",
	} {
		if _, err := ParseKernelExclusionDeclaration(line); err == nil {
			t.Errorf("the reader accepted %q", line)
		}
	}
}

// beforeInstallFile is the content of a state file.
func beforeInstallFile(state string) string {
	return `{"state":"` + state + `","recordedAt":"2026-11-30T10:00:00Z","agentVersion":"v1.10.0"}` + "\n"
}

// T6. The collector reads the state file.
func TestAutomaticUpdatesBeforeInstallRead(t *testing.T) {
	denied := &fs.PathError{Op: "open", Path: PathAutomaticUpdatesBeforeInstall, Err: fs.ErrPermission}
	cases := []struct {
		name    string
		content *string
		readErr error
		want    *string
		wantErr bool
	}{
		{name: "absent"},
		{name: "masked", content: strPtr(beforeInstallFile("masked")), want: strPtr("masked")},
		{name: "enabled outside RunOS", content: strPtr(beforeInstallFile("enabled_outside_runos")), want: strPtr("enabled_outside_runos")},
		{name: "runos managed", content: strPtr(beforeInstallFile("runos_managed")), want: strPtr("runos_managed")},
		{name: "unknown", content: strPtr(beforeInstallFile("unknown")), want: strPtr("unknown")},
		{name: "another value", content: strPtr(beforeInstallFile("enabled")), wantErr: true},
		{name: "no state", content: strPtr(`{"recordedAt":"2026-11-30T10:00:00Z"}`), wantErr: true},
		{name: "not JSON", content: strPtr("masked\n"), wantErr: true},
		{name: "a damaged file", content: strPtr(`{"state":"mask`), wantErr: true},
		// Finding 2124: the whole file must be one JSON document.
		{name: "trailing text after the document", content: strPtr(`{"state":"masked"}corrupt`), wantErr: true},
		{name: "trailing text on the next line", content: strPtr(beforeInstallFile("masked") + "corrupt\n"), wantErr: true},
		{name: "a second JSON value", content: strPtr(beforeInstallFile("masked") + beforeInstallFile("enabled_outside_runos")), wantErr: true},
		{name: "a second JSON value of another kind", content: strPtr(beforeInstallFile("masked") + "[]"), wantErr: true},
		// A legitimate file still reads: white space after the document is
		// allowed, also with no final newline.
		{name: "trailing white space", content: strPtr(beforeInstallFile("masked") + "\n \t\r\n"), want: strPtr("masked")},
		{name: "no final newline", content: strPtr(`{"state":"masked","recordedAt":"2026-11-30T10:00:00Z","agentVersion":"v1.10.0"}`), want: strPtr("masked")},
		{name: "unreadable", readErr: denied, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := capturedNode(t)
			if tc.content != nil {
				node.files[PathAutomaticUpdatesBeforeInstall] = *tc.content
			}
			if tc.readErr != nil {
				node.fileErrs = map[string]error{PathAutomaticUpdatesBeforeInstall: tc.readErr}
			}
			rec := collect(t, node)
			switch {
			case tc.want == nil && rec.AutomaticUpdatesBeforeInstall != nil:
				t.Errorf("automaticUpdatesBeforeInstall = %q, want null", *rec.AutomaticUpdatesBeforeInstall)
			case tc.want != nil && (rec.AutomaticUpdatesBeforeInstall == nil || *rec.AutomaticUpdatesBeforeInstall != *tc.want):
				t.Errorf("automaticUpdatesBeforeInstall = %v, want %q", deref(rec.AutomaticUpdatesBeforeInstall), *tc.want)
			}
			fe, hasErr := rec.FieldErrors["automaticUpdatesBeforeInstall"]
			if hasErr != tc.wantErr {
				t.Errorf("field error = %q (present %v), want present %v", fe, hasErr, tc.wantErr)
			}
		})
	}
}

// stockNode is a node before the RunOS install: the units enabled, the stock
// apt periodic settings, and no RunOS file.
func stockNode(t *testing.T) *fakeNode {
	t.Helper()
	node := capturedNode(t)
	node.unitOut = enabledUnits()
	return node
}

// T4, criterion 3. The state before the install survives the masking.
func TestAutomaticUpdatesBeforeInstallSurvivesTheMask(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runos", "automatic-updates-before-install.json")
	node := stockNode(t)

	outcome, err := node.collector().recordBeforeInstall(path, nil, "v1.10.0")
	if err != nil || outcome != BeforeInstallRecorded {
		t.Fatalf("recordBeforeInstall = %v, %v, want recorded", outcome, err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the state file: %v", err)
	}
	var st struct {
		State        string `json:"state"`
		RecordedAt   string `json:"recordedAt"`
		AgentVersion string `json:"agentVersion"`
	}
	if err := json.Unmarshal(written, &st); err != nil {
		t.Fatalf("the state file is not JSON: %v\n%s", err, written)
	}
	if st.State != UnitStateEnabledOutsideRunOS || st.AgentVersion != "v1.10.0" || st.RecordedAt != "2026-11-08T18:52:28Z" {
		t.Errorf("state file = %+v", st)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Errorf("file mode = %v, want 0644", info.Mode().Perm())
	}
	dinfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if dinfo.Mode().Perm() != 0o755 {
		t.Errorf("folder mode = %v, want 0755", dinfo.Mode().Perm())
	}

	// The install masks the units. The collector then reads masked now and
	// the stock state before the install.
	node.unitOut = maskedUnits(t)
	node.files[PathAutomaticUpdatesBeforeInstall] = string(written)
	rec := collect(t, node)
	if rec.AutomaticUpdateUnitState != UnitStateMasked {
		t.Errorf("automaticUpdateUnitState = %q, want masked", rec.AutomaticUpdateUnitState)
	}
	if got := deref(rec.AutomaticUpdatesBeforeInstall); got != UnitStateEnabledOutsideRunOS {
		t.Errorf("automaticUpdatesBeforeInstall = %v, want %s", got, UnitStateEnabledOutsideRunOS)
	}

	// A second install keeps the first reading.
	outcome, err = node.collector().recordBeforeInstall(path, nil, "v1.11.0")
	if err != nil || outcome != BeforeInstallAlreadyRecorded {
		t.Fatalf("second recordBeforeInstall = %v, %v, want already recorded", outcome, err)
	}
	again, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(again, written) {
		t.Errorf("the second install changed the state file:\n%s\nwant:\n%s", again, written)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Errorf("the folder holds %d entries, want only the state file", len(entries))
	}
}

// T5. A node that an older agent already installed records nothing.
func TestBeforeInstallSkipsANodeThatAlreadyCarriesAnInstall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	node := capturedNode(t)
	node.modTimes["/etc/wireguard/public_key"] = node.now
	outcome, err := node.collector().recordBeforeInstall(path, []string{"/etc/kubernetes/kubelet.conf", "/etc/wireguard/public_key"}, "v1.10.0")
	if err != nil || outcome != BeforeInstallSkippedPriorInstall {
		t.Fatalf("recordBeforeInstall = %v, %v, want skipped", outcome, err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the state file exists after a skip: %v", err)
	}
	if len(node.calls) != 0 {
		t.Errorf("a skip ran %v; it must not read the units", node.calls)
	}
}

// The prior install paths are the files that the first install phase creates.
func TestBeforeInstallPriorInstallPaths(t *testing.T) {
	want := []string{"/etc/wireguard/public_key", "/etc/kubernetes/kubelet.conf"}
	if strings.Join(priorInstallPaths, ",") != strings.Join(want, ",") {
		t.Errorf("priorInstallPaths = %v, want %v", priorInstallPaths, want)
	}
}

// T5. A symbolic link at the path is refused and left alone.
func TestBeforeInstallRefusesASymbolicLink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere")
	if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	_, err := stockNode(t).collector().recordBeforeInstall(path, nil, "v1.10.0")
	if err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("err = %v, want a refusal that names the symbolic link", err)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Errorf("the link target changed to %q", b)
	}

	// A symbolic link in place of the folder is refused too.
	linkedDir := filepath.Join(dir, "linked")
	if err := os.Symlink(t.TempDir(), linkedDir); err != nil {
		t.Fatal(err)
	}
	_, err = stockNode(t).collector().recordBeforeInstall(filepath.Join(linkedDir, "state.json"), nil, "v1.10.0")
	if err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("err = %v, want a refusal of the linked folder", err)
	}
}

// T5. A write failure returns an error and leaves no file behind.
func TestBeforeInstallWriteFailureReturnsAnError(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-folder")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	outcome, err := stockNode(t).collector().recordBeforeInstall(filepath.Join(blocker, "state.json"), nil, "v1.10.0")
	if err == nil {
		t.Fatalf("recordBeforeInstall = %v, nil, want an error", outcome)
	}
}

// T8. With every read failing, the record still marshals, the GPU field is
// unknown and the four nullable fields are null.
func TestK1FieldsWhenEveryReadFails(t *testing.T) {
	boom := errors.New("read failed")
	node := &fakeNode{
		unameErr:       boom,
		dpkgKernelsErr: boom,
		showholdErr:    boom,
		simulateErr:    boom,
		aptConfigErr:   boom,
		unitErr:        boom,
		fileErrs: map[string]error{
			pathUnattendedLog:                 boom,
			pathUnattendedLogRotated:          boom,
			PathAutomaticUpdatesBeforeInstall: boom,
			PathRunOSUnattendedUpgrades:       boom,
			PathRunOSAutoUpgrades:             boom,
			PathRunOSNeedrestart:              boom,
		},
	}
	rec := collect(t, node)
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["gpuPresence"]) != `"unknown"` {
		t.Errorf("gpuPresence = %s, want \"unknown\"", fields["gpuPresence"])
	}
	for _, f := range []string{"kernelPackagesExcluded", "lastUnattendedRunAt", "lastUnattendedRunResult", "automaticUpdatesBeforeInstall"} {
		if v, ok := fields[f]; !ok || string(v) != "null" {
			t.Errorf("%s = %s (present %v), want null", f, v, ok)
		}
	}
	for _, f := range []string{"gpuPresence", "lastUnattendedRunAt", "automaticUpdatesBeforeInstall"} {
		if _, ok := rec.FieldErrors[f]; !ok {
			t.Errorf("no field error for %s", f)
		}
	}
	checkK1(t, "every read failing", rec)
}
