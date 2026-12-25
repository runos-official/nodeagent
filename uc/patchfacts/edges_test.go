package patchfacts

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// FCR 3034: an outcome after a line that the reader does not recognise, which
// can be the translated start of another run, does not stand for the run before
// that line.
func TestAnOutcomeAfterAnUnknownStartIsNotReported(t *testing.T) {
	const (
		english = "2026-12-01 04:20:40,000 INFO Starting unattended upgrades script\n" +
			"2026-12-01 04:20:46,000 INFO All upgrades installed\n"
		failedRun = "2026-12-01 04:20:40,000 INFO Starting unattended upgrades script\n" +
			"2026-12-01 04:20:46,000 ERROR An error occurred\n"
		translated = "2026-12-01 05:00:00,000 INFO Skript fuer unbeaufsichtigte Aktualisierungen wird gestartet\n"
	)
	cases := []struct{ name, log string }{
		{"a translated package lock error", english + translated + "2026-12-01 05:00:01,000 ERROR Sperrung nicht moeglich (laeuft bereits ein anderer Paketmanager?)\n"},
		{"an untranslated fetch error", english + translated + "2026-12-01 05:00:01,000 ERROR An error occurred: fetch failed\n"},
		{"an untranslated conffile warning", english + translated + "2026-12-01 05:00:01,000 WARNING Package example has conffile prompt and needs to be upgraded manually\n"},
		{"an untranslated success", english + translated + "2026-12-01 05:00:01,000 INFO No packages found that can be upgraded unattended and no pending auto-removals\n"},
		{"an untranslated success after a failed run", failedRun + translated + "2026-12-01 05:00:01,000 INFO No packages found that can be upgraded unattended and no pending auto-removals\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := capturedNode(t)
			node.files[pathUnattendedLog] = tc.log
			rec := collect(t, node)
			wantRun(t, rec, nil, nil)
			if fe := rec.FieldErrors["lastUnattendedRunAt"]; !strings.Contains(fe, "line 3") {
				t.Errorf("field error = %q, want one that names line 3", fe)
			}
		})
	}
	t.Run("a later English run is reported", func(t *testing.T) {
		node := capturedNode(t)
		node.files[pathUnattendedLog] = english + translated + "2026-12-01 05:00:01,000 ERROR Fehler\n" +
			"2026-12-02 06:00:00,000 INFO Starting unattended upgrades script\n2026-12-02 06:00:09,000 INFO All upgrades installed\n"
		wantRun(t, collect(t, node), utc("2026-12-02T06:00:09Z"), succeeded)
	})
	t.Run("an error after the success of the same run", func(t *testing.T) {
		node := capturedNode(t)
		node.files[pathUnattendedLog] = english + "2026-12-01 04:20:50,000 ERROR A message from a newer version\n"
		wantRun(t, collect(t, node), utc("2026-12-01T04:20:50Z"), failed)
	})
	t.Run("a refused second run inside an open run", func(t *testing.T) {
		node := capturedNode(t)
		node.files[pathUnattendedLog] = english + "2026-12-02 06:00:00,000 INFO Starting unattended upgrades script\n" +
			"2026-12-02 06:00:05,000 ERROR Lock file is already taken, exiting\n"
		wantRun(t, collect(t, node), utc("2026-12-02T06:00:05Z"), failed)
	})
}

// FCR 3033: a failed read is in the error for the install log, and the record
// still says unknown.
func TestBeforeInstallNamesAFailedRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	node := stockNode(t)
	node.unitErr = errors.New("Failed to connect to bus")
	outcome, err := node.collector().recordBeforeInstall(path, nil, "v1.10.0")
	if outcome != BeforeInstallRecorded || err == nil || !strings.Contains(err.Error(), "Failed to connect to bus") {
		t.Fatalf("recordBeforeInstall = %v, %v; want recorded, and the read error", outcome, err)
	}
	if b, rerr := os.ReadFile(path); rerr != nil || !strings.Contains(string(b), `"state":"unknown"`) {
		t.Errorf("state file = %s, %v; want the state unknown", b, rerr)
	}
}

// FCR 3033: a marker of an earlier install that cannot be read is not an absent
// marker. The first record stays for good, so none is written.
func TestBeforeInstallWritesNothingWhenAMarkerCannotBeRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	c := stockNode(t).collector()
	c.stat = func(p string) (os.FileInfo, error) {
		return nil, &fs.PathError{Op: "stat", Path: p, Err: syscall.EIO}
	}
	if outcome, err := c.recordBeforeInstall(path, []string{"/etc/kubernetes/kubelet.conf"}, "v1.10.0"); err == nil {
		t.Fatalf("recordBeforeInstall = %v, nil; want an error", outcome)
	}
	wantNoFile(t, path)
}

// FCR 3233: an interval that ended ends also when its state file could not be
// removed. The next flag has its own time.
func TestAnEndedIntervalDoesNotReturnWhenItsFileStayed(t *testing.T) {
	node := pendingNode(t, onsetT1)
	c := node.collector()
	collectWith(t, c)
	remove := c.onset.remove
	c.onset.remove = func(path string) error {
		return &fs.PathError{Op: "remove", Path: path, Err: syscall.EROFS}
	}
	delete(node.modTimes, pathRebootRequired)
	collectWith(t, c)

	// The file cannot be written yet: the new time counts already.
	rename := c.onset.rename
	c.onset.rename = func(from, to string) error {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EROFS}
	}
	node.modTimes[pathRebootRequired] = onsetT2
	wantOnset(t, collectWith(t, c), onsetT2)
	node.modTimes[pathRebootRequired] = onsetT3
	wantOnset(t, collectWith(t, c), onsetT2)

	c.onset.remove, c.onset.rename = remove, rename
	wantOnset(t, collectWith(t, c), onsetT2)
	wantStored(t, node, onsetT2, testBootID)
	node.modTimes[pathRebootRequired] = onsetT3
	wantOnset(t, collectWith(t, c), onsetT2)
}
