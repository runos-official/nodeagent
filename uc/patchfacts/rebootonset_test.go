package patchfacts

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// stateFile reads the onset state file of node.
func stateFile(t *testing.T, node *fakeNode) []byte {
	t.Helper()
	b, err := os.ReadFile(node.onsetPath())
	if err != nil {
		t.Fatalf("read the onset state file: %v", err)
	}
	return b
}

func putStateFile(t *testing.T, node *fakeNode, body string) {
	t.Helper()
	if err := os.WriteFile(node.onsetPath(), []byte(body), 0o644); err != nil {
		t.Fatalf("write the onset state file: %v", err)
	}
}

func stateBody(onset time.Time, bootID string) string {
	return fmt.Sprintf(`{"schema":1,"onset":%q,"bootId":%q}`+"\n", onset.Format(time.RFC3339Nano), bootID)
}

func wantStored(t *testing.T, node *fakeNode, onset time.Time, bootID string) {
	t.Helper()
	if got, want := string(stateFile(t, node)), stateBody(onset, bootID); got != want {
		t.Errorf("state file = %q, want %q", got, want)
	}
}

func wantNoFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat(%s) = %v, want not exist", path, err)
	}
}

func wantWarnings(t *testing.T, node *fakeNode, n int) {
	t.Helper()
	if len(node.warnings) != n {
		t.Errorf("warnings = %d %q, want %d", len(node.warnings), node.warnings, n)
	}
}

// folderNames lists the folder of the onset state file.
func folderNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestTheOnsetStateFile(t *testing.T) {
	node := pendingNode(t, onsetT1)
	collectWith(t, node.collector())

	wantStored(t, node, onsetT1, testBootID)
	info, err := os.Lstat(node.onsetPath())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode() != 0o644 {
		t.Errorf("mode = %v, want -rw-r--r--", info.Mode())
	}
	if got := folderNames(t, filepath.Dir(node.onsetPath())); len(got) != 1 {
		t.Errorf("folder holds %q, want the state file alone", got)
	}
	wantWarnings(t, node, 0)
}

// An unchanged answer writes nothing, so a node with a pending reboot does not
// get a new file on every pass.
func TestAnUnchangedOnsetIsNotWrittenAgain(t *testing.T) {
	node := pendingNode(t, onsetT1)
	c := node.collector()
	collectWith(t, c)
	before, err := os.Stat(node.onsetPath())
	if err != nil {
		t.Fatal(err)
	}

	node.modTimes[pathRebootRequired] = onsetT2
	collectWith(t, c)

	after, err := os.Stat(node.onsetPath())
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Error("the state file was replaced although the onset did not change")
	}
}

func TestAnAgentRestartKeepsTheOnset(t *testing.T) {
	node := pendingNode(t, onsetT1)
	collectWith(t, node.collector())

	node.modTimes[pathRebootRequired] = onsetT2
	wantOnset(t, collectWith(t, node.collector()), onsetT1)
}

// The reported onset is the earlier of the stored one and the flag time.
func TestAnEarlierFlagTimeMovesTheOnsetBack(t *testing.T) {
	node := pendingNode(t, onsetT2)
	c := node.collector()
	collectWith(t, c)

	node.modTimes[pathRebootRequired] = onsetT1
	wantOnset(t, collectWith(t, c), onsetT1)
	node.modTimes[pathRebootRequired] = onsetT3
	wantOnset(t, collectWith(t, c), onsetT1)
	wantStored(t, node, onsetT1, testBootID)
}

func TestABootStartsANewInterval(t *testing.T) {
	t.Run("the boot cleared the state", func(t *testing.T) {
		node := pendingNode(t, onsetT1)
		c := node.collector()
		collectWith(t, c)
		if err := os.Remove(node.onsetPath()); err != nil {
			t.Fatal(err)
		}
		node.setBootID(t, "boot-b")
		node.modTimes[pathRebootRequired] = onsetT3
		wantOnset(t, collectWith(t, c), onsetT3)
		wantStored(t, node, onsetT3, "boot-b")
		wantWarnings(t, node, 0)
	})

	t.Run("the state is from another boot", func(t *testing.T) {
		node := pendingNode(t, onsetT3)
		c := node.collector()
		putStateFile(t, node, stateBody(onsetT1, "another-boot"))
		wantOnset(t, collectWith(t, c), onsetT3)
		wantStored(t, node, onsetT3, testBootID)
		wantWarnings(t, node, 0)
	})

	for name, body := range map[string]string{
		"the stored boot id is empty":   stateBody(onsetT1, ""),
		"the stored boot id is missing": `{"schema":1,"onset":"2026-11-01T08:00:00Z"}`,
	} {
		t.Run(name, func(t *testing.T) {
			node := pendingNode(t, onsetT3)
			c := node.collector()
			putStateFile(t, node, body)
			wantOnset(t, collectWith(t, c), onsetT3)
			wantStored(t, node, onsetT3, testBootID)
			wantWarnings(t, node, 1)
		})
	}
}

// The agent never compares the onset with the boot time. A flag whose time is
// older than the boot, a backdated flag or a stepped clock, keeps its onset for
// as long as the boot id is the same.
func TestAnOnsetOlderThanTheBootIsKeptWithinTheBoot(t *testing.T) {
	node := pendingNode(t, onsetT1)
	now := node.now
	node.files[pathProcStat] = fmt.Sprintf("btime %d\n", now.Add(-time.Hour).Unix())
	backdated := now.Add(-31 * 24 * time.Hour)
	node.modTimes[pathRebootRequired] = backdated
	c := node.collector()

	first := collectWith(t, c)
	wantOnset(t, first, backdated)
	if first.BootTime == nil || !first.BootTime.After(backdated) {
		t.Fatalf("BootTime = %v, want a boot after the onset %v", first.BootTime, backdated)
	}

	node.modTimes[pathRebootRequired] = now
	wantOnset(t, collectWith(t, c), backdated)
}

func TestNoFlagEndsTheInterval(t *testing.T) {
	node := pendingNode(t, onsetT1)
	c := node.collector()
	collectWith(t, c)

	delete(node.modTimes, pathRebootRequired)
	rec := collectWith(t, c)
	if rec.RebootRequired || rec.RebootRequiredSince != nil {
		t.Errorf("RebootRequired = %v, since = %v; want false and nil", rec.RebootRequired, rec.RebootRequiredSince)
	}
	wantNoFile(t, node.onsetPath())

	// A second read with nothing to remove is not a failure.
	collectWith(t, c)
	wantWarnings(t, node, 0)

	node.modTimes[pathRebootRequired] = onsetT3
	wantOnset(t, collectWith(t, c), onsetT3)
}

func TestAFlagThatCannotBeReadLeavesTheStoredOnset(t *testing.T) {
	node := pendingNode(t, onsetT1)
	c := node.collector()
	collectWith(t, c)
	before := stateFile(t, node)

	node.statErrs = map[string]error{pathRebootRequired: &fs.PathError{Op: "stat", Path: pathRebootRequired, Err: syscall.EIO}}
	rec := collectWith(t, c)
	if rec.FieldErrors["rebootRequired"] == "" {
		t.Error("FieldErrors has no entry for rebootRequired")
	}
	if got := stateFile(t, node); !bytes.Equal(got, before) {
		t.Errorf("state file = %q, want it unchanged %q", got, before)
	}

	node.statErrs = nil
	node.modTimes[pathRebootRequired] = onsetT2
	wantOnset(t, collectWith(t, c), onsetT1)
}

func TestAFlagWithNoReadableTimeLeavesTheStoredOnset(t *testing.T) {
	node := pendingNode(t, onsetT1)
	c := node.collector()
	collectWith(t, c)
	before := stateFile(t, node)

	node.modTimes[pathRebootRequired] = time.Time{}
	rec := collectWith(t, c)
	if !rec.RebootRequired || rec.RebootRequiredSince != nil {
		t.Errorf("RebootRequired = %v, since = %v; want true and nil", rec.RebootRequired, rec.RebootRequiredSince)
	}
	if got := stateFile(t, node); !bytes.Equal(got, before) {
		t.Errorf("state file = %q, want it unchanged %q", got, before)
	}

	node.modTimes[pathRebootRequired] = onsetT2
	wantOnset(t, collectWith(t, c), onsetT1)
}

// wantFailedPass runs two passes over a node whose stored state cannot be used.
// Both passes keep the reboot fact with the flag time, add no field error, and
// together leave one warning.
func wantFailedPass(t *testing.T, node *fakeNode, c *Collector) {
	t.Helper()
	for pass := 1; pass <= 2; pass++ {
		rec := collectWith(t, c)
		wantOnset(t, rec, node.modTimes[pathRebootRequired])
		for _, field := range []string{"rebootRequired", "rebootRequiredSince"} {
			if reason, noted := rec.FieldErrors[field]; noted {
				t.Errorf("pass %d: FieldErrors[%s] = %q, want no entry", pass, field, reason)
			}
		}
	}
	wantWarnings(t, node, 1)
}

func TestADamagedStateFileIsReplaced(t *testing.T) {
	good := stateBody(onsetT1, testBootID)
	for name, body := range map[string]string{
		"empty":                "",
		"not JSON":             "onset",
		"cut off":              good[:20],
		"a second JSON value":  good + "{}",
		"an unknown schema":    strings.Replace(good, `"schema":1`, `"schema":2`, 1),
		"no schema":            strings.Replace(good, `"schema":1,`, "", 1),
		"an onset not a time":  `{"schema":1,"onset":"yesterday","bootId":"` + testBootID + `"}`,
		"a zero onset":         stateBody(time.Time{}, testBootID),
		"above the size limit": good + strings.Repeat(" ", maxOnsetFileSize),
	} {
		t.Run(name, func(t *testing.T) {
			node := pendingNode(t, onsetT3)
			c := node.collector()
			putStateFile(t, node, body)

			wantOnset(t, collectWith(t, c), onsetT3)
			wantStored(t, node, onsetT3, testBootID)
			wantWarnings(t, node, 1)
		})
	}
}

func TestAStateFileThatCannotBeReadIsLeft(t *testing.T) {
	node := pendingNode(t, onsetT2)
	c := node.collector()
	putStateFile(t, node, stateBody(onsetT1, testBootID))
	before := stateFile(t, node)
	c.onset.read = func(path string) ([]byte, error) {
		return nil, &fs.PathError{Op: "read", Path: path, Err: syscall.EIO}
	}

	wantFailedPass(t, node, c)
	if got := stateFile(t, node); !bytes.Equal(got, before) {
		t.Errorf("state file = %q, want it unchanged %q", got, before)
	}
}

// A write error names a temporary file with a random name. The warning must not
// carry that name, or every pass would be a new text and a new warning.
func TestAStateFileThatCannotBeWrittenWarnsOnce(t *testing.T) {
	var attempt int
	for name, breakWrite := range map[string]func(*onsetStore){
		"the temporary file cannot be created": func(s *onsetStore) {
			s.createTemp = func(dir, pattern string) (*os.File, error) {
				attempt++
				return nil, &fs.PathError{Op: "open", Path: fmt.Sprintf("%s/tmp-%d", dir, attempt), Err: syscall.ENOSPC}
			}
		},
		"the rename fails": func(s *onsetStore) {
			s.rename = func(from, to string) error {
				return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EROFS}
			}
		},
		"the temporary file cannot be written": func(s *onsetStore) {
			s.createTemp = func(dir, pattern string) (*os.File, error) {
				f, err := os.CreateTemp(dir, pattern)
				if err != nil {
					return nil, err
				}
				// A closed file refuses the write.
				return f, f.Close()
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			node := pendingNode(t, onsetT2)
			c := node.collector()
			breakWrite(c.onset)

			wantFailedPass(t, node, c)
			if got := folderNames(t, filepath.Dir(node.onsetPath())); len(got) != 0 {
				t.Errorf("folder holds %q, want nothing", got)
			}
		})
	}
}

// A failed write of a new, earlier onset leaves the earlier state file whole.
func TestAFailedWriteLeavesTheOldStateFile(t *testing.T) {
	node := pendingNode(t, onsetT1)
	c := node.collector()
	putStateFile(t, node, stateBody(onsetT2, testBootID))
	before := stateFile(t, node)
	c.onset.rename = func(from, to string) error {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EROFS}
	}

	wantFailedPass(t, node, c)
	if got := stateFile(t, node); !bytes.Equal(got, before) {
		t.Errorf("state file = %q, want it unchanged %q", got, before)
	}
}

// A damaged file whose replacement fails too leaves one warning that names both.
func TestADamagedStateFileThatCannotBeReplacedWarnsOnce(t *testing.T) {
	node := pendingNode(t, onsetT2)
	c := node.collector()
	putStateFile(t, node, "onset")
	c.onset.rename = func(from, to string) error {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EROFS}
	}

	wantFailedPass(t, node, c)
	if got := string(stateFile(t, node)); got != "onset" {
		t.Errorf("state file = %q, want it unchanged", got)
	}
	for _, part := range []string{"damaged", "cannot write", syscall.EROFS.Error()} {
		if !strings.Contains(strings.Join(node.warnings, " "), part) {
			t.Errorf("warnings = %q, want %q in them", node.warnings, part)
		}
	}
}

func TestAFolderThatCannotBeCreatedWarnsOnce(t *testing.T) {
	node := pendingNode(t, onsetT1)
	c := node.collector()
	c.onset.path = filepath.Join(node.runDir, "missing", "runos", "reboot-required-onset.json")

	wantFailedPass(t, node, c)
	wantNoFile(t, filepath.Join(node.runDir, "missing"))
}

func TestASymbolicLinkAtTheStateFileIsLeft(t *testing.T) {
	for name, content := range map[string]string{
		"to a state file": stateBody(onsetT1, testBootID),
		"to nothing":      "",
	} {
		t.Run(name, func(t *testing.T) {
			node := pendingNode(t, onsetT2)
			c := node.collector()
			target := filepath.Join(t.TempDir(), "target")
			if content != "" {
				if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(target, node.onsetPath()); err != nil {
				t.Fatal(err)
			}
			wantUntouched := func() {
				t.Helper()
				if got, err := os.Readlink(node.onsetPath()); err != nil || got != target {
					t.Errorf("Readlink = %q, %v; want the link to %s", got, err, target)
				}
				if content == "" {
					wantNoFile(t, target)
					return
				}
				if got, err := os.ReadFile(target); err != nil || string(got) != content {
					t.Errorf("target = %q, %v; want %q", got, err, content)
				}
			}

			wantFailedPass(t, node, c)
			wantUntouched()

			// With no flag the agent removes nothing through the link either,
			// and the same failure text is not logged twice.
			delete(node.modTimes, pathRebootRequired)
			rec := collectWith(t, c)
			if rec.RebootRequired || rec.RebootRequiredSince != nil {
				t.Errorf("RebootRequired = %v, since = %v; want false and nil", rec.RebootRequired, rec.RebootRequiredSince)
			}
			wantUntouched()
			wantWarnings(t, node, 1)
		})
	}
}

// unsafeFolders are the ways the folder of the state file can be one that the
// agent must not use. Each returns the folder whose content must not change.
func unsafeFolders() map[string]func(t *testing.T, dir string) string {
	chmod := func(mode fs.FileMode) func(*testing.T, string) string {
		return func(t *testing.T, dir string) string {
			if err := os.Chmod(dir, mode); err != nil {
				t.Fatal(err)
			}
			return dir
		}
	}
	return map[string]func(t *testing.T, dir string) string{
		"writable by every user":       chmod(0o777),
		"writable by the group":        chmod(0o775),
		"writable with the sticky bit": chmod(0o777 | fs.ModeSticky),
		"owned by another user": func(t *testing.T, dir string) string {
			if os.Geteuid() != 0 {
				t.Skip("only root can give a folder to another user")
			}
			if err := os.Chown(dir, 65534, 65534); err != nil {
				t.Fatal(err)
			}
			return dir
		},
		"a symbolic link": func(t *testing.T, dir string) string {
			target := filepath.Join(t.TempDir(), "elsewhere")
			if err := os.Rename(dir, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, dir); err != nil {
				t.Fatal(err)
			}
			return target
		},
	}
}

func TestAnUnsafeFolderIsNeitherReadNorChanged(t *testing.T) {
	for name, spoil := range unsafeFolders() {
		t.Run(name, func(t *testing.T) {
			node := pendingNode(t, onsetT2)
			c := node.collector()
			putStateFile(t, node, stateBody(onsetT1, testBootID))
			real := spoil(t, filepath.Dir(node.onsetPath()))
			wantUntouched := func() {
				t.Helper()
				if got := folderNames(t, real); len(got) != 1 {
					t.Errorf("folder holds %q, want the state file alone", got)
				}
				wantStored(t, node, onsetT1, testBootID)
			}

			wantFailedPass(t, node, c)
			wantUntouched()

			delete(node.modTimes, pathRebootRequired)
			collectWith(t, c)
			wantUntouched()
			wantWarnings(t, node, 1)
		})
	}
}

func TestAFolderAtTheStateFilePathIsLeft(t *testing.T) {
	node := pendingNode(t, onsetT2)
	c := node.collector()
	if err := os.Mkdir(node.onsetPath(), 0o755); err != nil {
		t.Fatal(err)
	}

	wantFailedPass(t, node, c)
	delete(node.modTimes, pathRebootRequired)
	collectWith(t, c)
	if info, err := os.Lstat(node.onsetPath()); err != nil || !info.IsDir() {
		t.Errorf("Lstat = %v, %v; want the folder", info, err)
	}
}

func TestAMissingFolderIsCreated(t *testing.T) {
	node := pendingNode(t, onsetT1)
	c := node.collector()
	dir := filepath.Dir(node.onsetPath())
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}

	wantOnset(t, collectWith(t, c), onsetT1)
	wantStored(t, node, onsetT1, testBootID)
	if info, err := os.Lstat(dir); err != nil || info.Mode().Perm()&0o022 != 0 {
		t.Errorf("folder = %v, %v; want a folder only its owner can write", info, err)
	}
	wantWarnings(t, node, 0)
}

func TestAStateFileThatCannotBeRemovedWarnsOnce(t *testing.T) {
	node := pendingNode(t, onsetT1)
	c := node.collector()
	collectWith(t, c)
	c.onset.remove = func(path string) error {
		return &fs.PathError{Op: "remove", Path: path, Err: syscall.EROFS}
	}

	delete(node.modTimes, pathRebootRequired)
	for pass := 1; pass <= 2; pass++ {
		rec := collectWith(t, c)
		if rec.RebootRequired || rec.RebootRequiredSince != nil {
			t.Errorf("pass %d: RebootRequired = %v, since = %v; want false and nil", pass, rec.RebootRequired, rec.RebootRequiredSince)
		}
		if reason, noted := rec.FieldErrors["rebootRequired"]; noted {
			t.Errorf("pass %d: FieldErrors[rebootRequired] = %q, want no entry", pass, reason)
		}
	}
	wantWarnings(t, node, 1)
}

// One failed read of the boot id must not lose the onset: the agent reports the
// flag time for that pass and leaves the file, so a later pass that reads the
// same boot id again reports the stored onset.
func TestAnUnreadableBootIDDiscardsTheOnsetForThatPassOnly(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, node *fakeNode){
		"no boot id file": func(t *testing.T, node *fakeNode) {
			if err := os.Remove(node.bootIDPath()); err != nil {
				t.Fatal(err)
			}
		},
		"an empty boot id": func(t *testing.T, node *fakeNode) { node.setBootID(t, "") },
	} {
		t.Run(name, func(t *testing.T) {
			node := pendingNode(t, onsetT1)
			c := node.collector()
			collectWith(t, c)
			before := stateFile(t, node)

			spoil(t, node)
			node.modTimes[pathRebootRequired] = onsetT2
			wantFailedPass(t, node, c)
			if got := stateFile(t, node); !bytes.Equal(got, before) {
				t.Errorf("state file = %q, want it unchanged %q", got, before)
			}

			node.setBootID(t, testBootID)
			wantOnset(t, collectWith(t, c), onsetT1)
		})
	}

	t.Run("and writes no state file", func(t *testing.T) {
		node := pendingNode(t, onsetT1)
		c := node.collector()
		node.setBootID(t, "")
		wantFailedPass(t, node, c)
		wantNoFile(t, node.onsetPath())
	})
}

func TestAFailureThatReturnsIsLoggedAgain(t *testing.T) {
	node := pendingNode(t, onsetT1)
	c := node.collector()
	node.setBootID(t, "")
	wantFailedPass(t, node, c)

	node.setBootID(t, testBootID)
	collectWith(t, c)
	wantWarnings(t, node, 1)

	node.setBootID(t, "")
	collectWith(t, c)
	wantWarnings(t, node, 2)
}

// The reporter can run two passes at once. A pass that read an earlier flag
// time must never be overwritten by a pass that read a later one.
func TestConcurrentPassesNeverMoveTheStoredOnsetForward(t *testing.T) {
	node := pendingNode(t, onsetT1)
	c := node.collector()
	var reads atomic.Int64
	c.stat = func(path string) (os.FileInfo, error) {
		n := reads.Add(1)
		return fakeFileInfo{name: filepath.Base(path), modTime: onsetT1.Add(time.Duration(n) * time.Second)}, nil
	}

	for round := 0; round < 100; round++ {
		reads.Store(0)
		if err := os.Remove(node.onsetPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var rec Record
				c.collectReboot(&rec)
			}()
		}
		wg.Wait()
		wantStored(t, node, onsetT1.Add(time.Second), testBootID)
		if t.Failed() {
			t.Fatalf("round %d", round)
		}
	}
}

func TestTheProductionCollectorKeepsTheOnsetUnderRun(t *testing.T) {
	s := New().onset
	if s.path != "/run/runos/reboot-required-onset.json" {
		t.Errorf("state path = %q", s.path)
	}
	if s.bootIDPath != "/proc/sys/kernel/random/boot_id" {
		t.Errorf("boot id path = %q", s.bootIDPath)
	}
	if s.warn == nil || s.read == nil || s.createTemp == nil || s.rename == nil || s.remove == nil {
		t.Errorf("a dependency of the production store is nil: %+v", s)
	}
}
