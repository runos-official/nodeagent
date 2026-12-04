package installstate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func testStore(t *testing.T) Store {
	t.Helper()
	dir := t.TempDir()
	return Store{
		LockPath:       filepath.Join(dir, "run", "node-install.lock"),
		IncompletePath: filepath.Join(dir, "lib", "node-install-incomplete.json"),
		LockBound:      200 * time.Millisecond,
	}
}

func noWait(context.Context) error { return nil }

func wantState(t *testing.T, s Store, want State) {
	t.Helper()
	got, err := s.Read()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got != want {
		t.Errorf("state = %+v, want %+v", got, want)
	}
}

func begin(t *testing.T, s Store) *Session {
	t.Helper()
	session, err := s.Begin(context.Background(), noWait)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(session.End)
	return session
}

// A node with neither file reads neither fact, and a read creates nothing.
func TestReadOfACleanNodeCreatesNothing(t *testing.T) {
	s := testStore(t)
	wantState(t, s, State{})
	for _, p := range []string{s.LockPath, s.IncompletePath, filepath.Dir(s.LockPath), filepath.Dir(s.IncompletePath)} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the read created %s (err %v)", p, err)
		}
	}
}

// The session holds the running fact until End. MarkChanging adds the
// incomplete fact, which stays after End until Complete removes it.
func TestSessionFacts(t *testing.T) {
	s := testStore(t)
	session := begin(t, s)
	wantState(t, s, State{Running: true})
	if err := session.MarkChanging("1.2.3", "runos install"); err != nil {
		t.Fatal(err)
	}
	wantState(t, s, State{Running: true, Incomplete: true})

	info, err := os.Lstat(s.IncompletePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(s.IncompletePath)
	if err != nil {
		t.Fatal(err)
	}
	var content struct{ StartedAt, AgentVersion, EntryPoint string }
	if err := json.Unmarshal(raw, &content); err != nil {
		t.Fatalf("content %q: %v", raw, err)
	}
	if content.AgentVersion != "1.2.3" || content.EntryPoint != "runos install" {
		t.Errorf("content = %+v", content)
	}
	if _, err := time.Parse(time.RFC3339, content.StartedAt); err != nil {
		t.Errorf("startedAt %q: %v", content.StartedAt, err)
	}

	// A second call in one session does nothing.
	if err := session.MarkChanging("9.9.9", "other"); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(s.IncompletePath); string(again) != string(raw) {
		t.Errorf("a second call rewrote the file: %q", again)
	}

	session.End()
	session.End() // a second End does nothing
	wantState(t, s, State{Incomplete: true})

	next := begin(t, s)
	if err := next.Complete(); err != nil {
		t.Fatal(err)
	}
	wantState(t, s, State{Running: true})
	if err := next.Complete(); err != nil {
		t.Errorf("Complete with no file: %v", err)
	}
	next.End()
	wantState(t, s, State{})

	entries, err := os.ReadDir(filepath.Dir(s.IncompletePath))
	if err != nil || len(entries) != 0 {
		t.Errorf("left-over files: %v %v", entries, err)
	}
}

// holderEnv makes the test binary act as an install process.
const holderEnv = "RUNOS_TEST_INSTALL_HOLDER"

// TestInstallHolderProcess is the child of TestKilledInstallProcess. It is not
// a test of its own.
func TestInstallHolderProcess(t *testing.T) {
	dir := os.Getenv(holderEnv)
	if dir == "" {
		t.Skip("runs only as a child process")
	}
	s := Store{LockPath: filepath.Join(dir, "node-install.lock"), IncompletePath: filepath.Join(dir, "node-install-incomplete.json")}
	session, err := s.Begin(context.Background(), noWait)
	if err != nil {
		os.Exit(3)
	}
	if err := session.MarkChanging("1.2.3", "runos install"); err != nil {
		os.Exit(4)
	}
	os.Stdout.WriteString("held\n")
	// The parent kills this process. The bound ends it if the parent dies.
	time.Sleep(30 * time.Second)
	os.Exit(5)
}

// A killed install process ends the running fact and keeps the incomplete
// fact. A reboot, which empties /run, keeps it too.
func TestKilledInstallProcess(t *testing.T) {
	dir := t.TempDir()
	s := Store{LockPath: filepath.Join(dir, "node-install.lock"), IncompletePath: filepath.Join(dir, "node-install-incomplete.json"), LockBound: 200 * time.Millisecond}

	child := exec.Command(os.Args[0], "-test.run=^TestInstallHolderProcess$")
	child.Env = append(os.Environ(), holderEnv+"="+dir)
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Process.Kill() }()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "held" {
		t.Fatalf("the child did not take the lock: %q %v", line, err)
	}
	wantState(t, s, State{Running: true, Incomplete: true})

	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	wantState(t, s, State{Incomplete: true})

	if err := os.Remove(s.LockPath); err != nil {
		t.Fatal(err)
	}
	wantState(t, s, State{Incomplete: true})
}

// A second install fails before it can change anything, and names why. The
// incomplete fact of an earlier install stays as it was.
func TestASecondInstallIsRefused(t *testing.T) {
	s := testStore(t)
	first := begin(t, s)
	waited := false
	started := time.Now()
	_, err := s.Begin(context.Background(), func(context.Context) error { waited = true; return nil })
	if !errors.Is(err, ErrAnotherInstall) {
		t.Fatalf("second begin = %v, want ErrAnotherInstall", err)
	}
	if waited {
		t.Error("the second install waited for the apply lock")
	}
	if d := time.Since(started); d < s.LockBound || d > 5*time.Second {
		t.Errorf("the refusal took %s with a bound of %s", d, s.LockBound)
	}
	if _, err := os.Lstat(s.IncompletePath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the second install left an incomplete fact: %v", err)
	}
	first.End()
	begin(t, s)
}

// A reader that holds its shared test lock for a moment does not fail Begin.
func TestAReaderDoesNotFailBegin(t *testing.T) {
	s := testStore(t)
	s.LockBound = 5 * time.Second
	begin(t, s).End() // creates the lock file
	reader, err := os.Open(s.LockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := unix.Flock(int(reader.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	// Another reader is not an install.
	wantState(t, s, State{})
	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(150 * time.Millisecond)
		_ = unix.Flock(int(reader.Fd()), unix.LOCK_UN)
	}()
	begin(t, s)
	<-released
}

// A failed wait for the apply lock releases the install lock and writes no
// incomplete fact.
func TestAFailedApplyWaitReleasesTheInstallLock(t *testing.T) {
	s := testStore(t)
	boom := errors.New("the apply still runs")
	_, err := s.Begin(context.Background(), func(context.Context) error {
		wantState(t, s, State{Running: true}) // the install lock comes first
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("begin = %v, want the wait error", err)
	}
	wantState(t, s, State{})
}

// A fact that cannot be read is an error, never "no install".
func TestAnUnreadableFactIsAnError(t *testing.T) {
	cases := map[string]func(t *testing.T, s Store){
		"a symbolic link at the incomplete file": func(t *testing.T, s Store) {
			mkdir(t, filepath.Dir(s.IncompletePath))
			if err := os.Symlink("/nonexistent", s.IncompletePath); err != nil {
				t.Fatal(err)
			}
		},
		"a folder at the incomplete file": func(t *testing.T, s Store) { mkdir(t, s.IncompletePath) },
		"a file in place of the incomplete folder": func(t *testing.T, s Store) {
			write(t, filepath.Dir(s.IncompletePath))
		},
		"a symbolic link at the lock file": func(t *testing.T, s Store) {
			mkdir(t, filepath.Dir(s.LockPath))
			if err := os.Symlink("/nonexistent", s.LockPath); err != nil {
				t.Fatal(err)
			}
		},
		"a file in place of the lock folder": func(t *testing.T, s Store) { write(t, filepath.Dir(s.LockPath)) },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			setup(t, s)
			if got, err := s.Read(); err == nil {
				t.Errorf("read = %+v, want an error", got)
			}
		})
	}
}

// MarkChanging does not write through a symbolic link.
func TestMarkChangingRefusesASymbolicLink(t *testing.T) {
	t.Run("at the file", func(t *testing.T) {
		s := testStore(t)
		target := filepath.Join(t.TempDir(), "target")
		write(t, target)
		mkdir(t, filepath.Dir(s.IncompletePath))
		if err := os.Symlink(target, s.IncompletePath); err != nil {
			t.Fatal(err)
		}
		if err := begin(t, s).MarkChanging("1", "x"); err == nil {
			t.Error("wrote through the link")
		}
		if info, err := os.Lstat(s.IncompletePath); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("the link was replaced: %v %v", info, err)
		}
	})
	t.Run("at the folder", func(t *testing.T) {
		s := testStore(t)
		target := t.TempDir()
		if err := os.Symlink(target, filepath.Dir(s.IncompletePath)); err != nil {
			t.Fatal(err)
		}
		if err := begin(t, s).MarkChanging("1", "x"); err == nil {
			t.Error("wrote through the folder link")
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Errorf("wrote into the link target: %v", entries)
		}
	})
}

// Clear removes the incomplete fact, and an absent file is a success.
func TestClear(t *testing.T) {
	s := testStore(t)
	if err := s.Clear(); err != nil {
		t.Fatalf("clear of a clean node: %v", err)
	}
	session := begin(t, s)
	if err := session.MarkChanging("1", "x"); err != nil {
		t.Fatal(err)
	}
	session.End()
	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	wantState(t, s, State{})
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path string) {
	t.Helper()
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}
