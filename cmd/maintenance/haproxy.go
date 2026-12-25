package maintenance

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/runos-official/nodeagent/commons"
	"github.com/runos-official/nodeagent/roslog"
	"github.com/spf13/cobra"
)

const (
	haproxyPackage  = "haproxy"
	haproxyAPIAddr  = "127.0.0.1:6446"
	clusterCAPath   = "/etc/kubernetes/pki/ca.crt"
	apiServerName   = "kubernetes"
	apiProbeTimeout = 5 * time.Second

	reasonUpToDate         = "up-to-date"
	reasonOtherReleaseLine = "other-release-line"
	reasonAPIPathDown      = "api-path-down-before"
	reasonNoWayBack        = "installed-version-not-available"
	reasonDownloadFailed   = "download-failed"
	reasonHoldUnreadable   = "hold-unreadable"
	reasonPathLost         = "api-path-lost"
	reasonRestartFailed    = "restart-failed"
	reasonNothingChanged   = "install-changed-nothing"
	reasonHoldFailed       = "hold-failed"
	reasonOldProgram       = "old-program-running"

	// haproxyLockBudget is how long the command may wait for the package lock
	// before haproxy changes, all waits together. The maintenance job has 30
	// minutes for all its package steps, so the command must not start late. The
	// way back and the hold after it wait up to commons.PackageLockCeiling.
	haproxyLockBudget = 5 * time.Minute
)

// How long the API path may stay away before the update and after a package
// change, and how often it is tried. Tests shorten them.
var (
	apiPathWaitBefore = 15 * time.Second
	apiPathWait       = 60 * time.Second
	apiPathPoll       = time.Second
	reloadWait        = 10 * time.Second
)

// procDir is where the kernel shows the running programs. Tests replace it.
var procDir = "/proc"

// packageCache is where apt-get keeps downloaded packages. Tests replace it.
var packageCache = "/var/cache/apt/archives"

// wayBackDir keeps the package from before the last update. "apt-get autoclean"
// removes it from the package cache when no source has it any more. Tests
// replace it.
var wayBackDir = commons.HAProxyWayBackDir

// haproxyRunner is what the haproxy update does on the node.
type haproxyRunner interface {
	packageRunner
	// download fetches name=version into the package cache and installs nothing.
	download(name, version string) error
	// saveWayBack fetches name=version and keeps its file for putBack.
	saveWayBack(name, version string) error
	// putBack installs the kept file of name=version, also when that is older.
	putBack(name, version string) error
	// restart starts the installed haproxy, and fails when it does not start.
	restart() error
	// runsInstalled answers nil when the running haproxy is the installed one, or
	// when none runs.
	runsInstalled() error
	// apiPath answers nil when a Kubernetes API server answers through haproxy.
	apiPath() error
}

type haproxyReport struct {
	Status           string `json:"status"`
	InstalledVersion string `json:"installedVersion,omitempty"`
	CandidateVersion string `json:"candidateVersion,omitempty"`
	Moved            bool   `json:"moved"`
	RolledBack       bool   `json:"rolledBack"`
	// APIPathUp is the last known state of the path. It is false when nobody
	// looked at it.
	APIPathUp  bool   `json:"apiPathUp"`
	Reason     string `json:"reason,omitempty"`
	diagnostic string
}

func (r systemPackageRunner) installKeepingConfig(args ...string) error {
	// The agent writes haproxy.cfg, so dpkg must keep that file and not ask.
	all := append([]string{"-o", fmt.Sprintf("DPkg::Lock::Timeout=%d", int(r.lockWait.Ceiling/time.Second)),
		"-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold",
		"install", "--yes", "--no-remove"}, args...)
	out, err := r.lockedCommand("apt-get", commons.AptGetArgs(all...)...)
	if err != nil {
		return fmt.Errorf("apt-get install %v: %w: %s", args, err, out)
	}
	return nil
}

// packageFile returns the file of name=version in dir. In a file name apt writes
// the ':' of an epoch as %3a.
func packageFile(dir, name, version string) (string, error) {
	pattern := filepath.Join(dir, name+"_"+strings.ReplaceAll(version, ":", "%3a")+"_*.deb")
	files, err := filepath.Glob(pattern)
	if err != nil {
		return "", err
	}
	if len(files) != 1 {
		return "", fmt.Errorf("%d files match %s, want 1", len(files), pattern)
	}
	return files[0], nil
}

// haproxySystemRunner installs with the configuration of the agent kept.
type haproxySystemRunner struct {
	systemPackageRunner
	stderr  io.Writer
	started time.Time
}

func newHAProxySystemRunner(stderr io.Writer) haproxySystemRunner {
	return haproxySystemRunner{newSystemPackageRunner(stderr), stderr, time.Now()}
}

// beforeChange returns the runner for the commands that come before the change.
// Each waits for the package lock only as long as haproxyLockBudget has left.
func (r haproxySystemRunner) beforeChange() systemPackageRunner {
	early := r.systemPackageRunner
	early.lockWait.Ceiling = max(0, haproxyLockBudget-time.Since(r.started))
	early.lockWait.Progress = packageLockProgress(r.stderr, early.lockWait.Ceiling)
	return early
}

func (r haproxySystemRunner) download(name, version string) error {
	if err := r.beforeChange().installKeepingConfig("--download-only", "--reinstall", "--allow-downgrades", "--allow-change-held-packages", name+"="+version); err != nil {
		return err
	}
	// For an installed version that no source has any more, apt-get reports
	// success and downloads nothing.
	_, err := packageFile(packageCache, name, version)
	return err
}

func (r haproxySystemRunner) saveWayBack(name, version string) error {
	if err := r.download(name, version); err != nil {
		// After a way back the only copy can be the one that it was installed from.
		if _, keptErr := packageFile(wayBackDir, name, version); keptErr == nil {
			return nil
		}
		return err
	}
	file, err := packageFile(packageCache, name, version)
	if err != nil {
		return err
	}
	content, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(wayBackDir, 0o755); err != nil {
		return err
	}
	kept := filepath.Join(wayBackDir, filepath.Base(file))
	if err := writeSynced(kept+".part", content); err != nil {
		return err
	}
	if err := os.Rename(kept+".part", kept); err != nil {
		return err
	}
	// Only now, so a run that stops earlier leaves the older way back.
	entries, err := os.ReadDir(wayBackDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() != filepath.Base(kept) {
			if err := os.RemoveAll(filepath.Join(wayBackDir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// writeSynced writes the file to the disk, so a power cut leaves no empty package.
func writeSynced(path string, content []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	return errors.Join(err, f.Sync(), f.Close())
}

// putBack installs from the file, because the sources can lose a version.
func (r haproxySystemRunner) putBack(name, version string) error {
	file, err := packageFile(wayBackDir, name, version)
	if err != nil {
		return err
	}
	// The package starts haproxy, and systemd refuses that after too many failed starts.
	r.resetFailed()
	return r.installKeepingConfig("--allow-downgrades", file)
}

func (r haproxySystemRunner) installVersion(name, version string) error {
	return r.beforeChange().installKeepingConfig("--only-upgrade", name+"="+version)
}

func (r haproxySystemRunner) setHold(name string, hold bool) error {
	if hold {
		return r.systemPackageRunner.setHold(name, true)
	}
	return r.beforeChange().setHold(name, false)
}

func (r haproxySystemRunner) resetFailed() {
	if _, err := r.command("systemctl", "reset-failed", haproxyPackage); err != nil {
		roslog.W("could not reset the failed starts of haproxy", err)
	}
}

func (r haproxySystemRunner) restart() error {
	r.resetFailed()
	if out, err := r.command("systemctl", "restart", haproxyPackage); err != nil {
		return fmt.Errorf("systemctl restart haproxy: %w: %s", err, out)
	}
	return nil
}

func (r haproxySystemRunner) runsInstalled() error {
	pid, err := r.command("systemctl", "show", "--property=MainPID", "--value", haproxyPackage)
	if err != nil {
		return fmt.Errorf("read the process of haproxy: %w: %s", err, pid)
	}
	if pid == "0" {
		return nil
	}
	program, err := os.Readlink(filepath.Join(procDir, pid, "exe"))
	if err != nil {
		return fmt.Errorf("read the program of haproxy: %w", err)
	}
	// The kernel adds this to a program whose file was replaced after its start.
	if strings.HasSuffix(program, " (deleted)") {
		return errors.New("the running haproxy is older than the installed one, so nobody knows whether the installed one starts: run \"systemctl restart haproxy\" and check it")
	}
	return nil
}

// apiPath makes a TLS connection to the API server through haproxy, and checks
// the certificate against the CA of the cluster. It sends no request.
func (r haproxySystemRunner) apiPath() error {
	ca, err := os.ReadFile(clusterCAPath)
	if err != nil {
		return fmt.Errorf("read the CA of the cluster: %w", err)
	}
	return probeAPIPath(haproxyAPIAddr, ca)
}

func probeAPIPath(addr string, ca []byte) error {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return errors.New("the CA file of the cluster holds no certificate")
	}
	ctx, cancel := context.WithTimeout(context.Background(), apiProbeTimeout)
	defer cancel()
	d := tls.Dialer{NetDialer: &net.Dialer{}, Config: &tls.Config{RootCAs: pool, ServerName: apiServerName, MinVersion: tls.VersionTLS12}}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("no Kubernetes API server answers through haproxy: %w", err)
	}
	return conn.Close()
}

func waitForAPIPath(runner haproxyRunner, atMost time.Duration) error {
	return tryUntil(runner.apiPath, atMost)
}

func tryUntil(check func() error, atMost time.Duration) error {
	deadline := time.Now().Add(atMost)
	for {
		err := check()
		if err == nil || !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(apiPathPoll)
	}
}

// runHAProxy moves haproxy to the candidate of the same release line. It restarts
// haproxy, so the path of this node to the Kubernetes API is away for a short
// time. Every check and both downloads come before that. When the new version
// does not start, or no API server answers through it, the version from before
// goes back.
//
// The restart is explicit, because the package can only reload haproxy and hide
// that this failed. The old program then runs on, and a check would test that one.
//
// The error is nil when haproxy did not have to move or moved and works.
func runHAProxy(runner haproxyRunner, dryRun bool) (report haproxyReport, runErr error) {
	report.Status = statusFailed
	stop := func(reason string, err error) (haproxyReport, error) {
		report.Reason, report.diagnostic = reason, err.Error()
		return report, err
	}
	done := func(reason string) (haproxyReport, error) {
		report.Status, report.Reason = statusCompleted, reason
		return report, nil
	}

	installed, present, err := runner.installedVersion(haproxyPackage)
	if err != nil {
		return stop(reasonUnreadableVersion, err)
	}
	if !present {
		return done(reasonNotInstalled)
	}
	report.InstalledVersion = installed
	candidate, available, err := runner.candidateVersion(haproxyPackage)
	if err != nil {
		return stop(reasonUnreadableVersion, err)
	}
	if !available {
		return done(reasonNoCandidate)
	}
	report.CandidateVersion = candidate
	if candidate == installed {
		// A run that was killed before its restart, or a package that hid a failed
		// reload, leaves the old program behind. A reload can still be on its way.
		if err := tryUntil(runner.runsInstalled, reloadWait); err != nil {
			return stop(reasonOldProgram, err)
		}
		return done(reasonUpToDate)
	}
	move, err := commons.IsNewerInSameReleaseLine(installed, candidate)
	if err != nil {
		return stop(reasonUnreadableVersion, err)
	}
	if !move {
		return done(reasonOtherReleaseLine)
	}
	held, err := runner.isHeld(haproxyPackage)
	if err != nil {
		return stop(reasonHoldUnreadable, err)
	}
	if err := waitForAPIPath(runner, apiPathWaitBefore); err != nil {
		return stop(reasonAPIPathDown, fmt.Errorf("haproxy was not changed: %w", err))
	}
	report.APIPathUp = true
	if dryRun {
		return done(reasonDryRun)
	}
	if err := runner.saveWayBack(haproxyPackage, installed); err != nil {
		return stop(reasonNoWayBack, fmt.Errorf("haproxy was not changed, because its version from before could not be put back: %w", err))
	}
	if err := runner.download(haproxyPackage, candidate); err != nil {
		return stop(reasonDownloadFailed, fmt.Errorf("haproxy was not changed: %w", err))
	}

	if held {
		// Before the unhold, because an unhold can fail after apt changed state.
		defer func() {
			if err := runner.setHold(haproxyPackage, true); err != nil {
				report.Status = statusFailed
				if report.Reason == "" {
					report.Reason = reasonHoldFailed
				}
				report.diagnostic = joinDiagnostic(report.diagnostic, err.Error())
				runErr = errors.Join(runErr, fmt.Errorf("hold haproxy again: %w", err))
			}
		}()
		if err := runner.setHold(haproxyPackage, false); err != nil {
			return stop(reasonUnholdFailed, err)
		}
	}
	installErr := runner.installVersion(haproxyPackage, candidate)
	actual, present, readErr := runner.installedVersion(haproxyPackage)
	unchanged := readErr == nil && present && actual == installed
	var restartErr error
	if installErr == nil && !unchanged {
		restartErr = runner.restart()
	}
	pathErr := restartErr
	if restartErr == nil {
		pathErr = waitForAPIPath(runner, apiPathWait)
	}
	report.APIPathUp = pathErr == nil
	if installErr == nil && pathErr == nil && readErr == nil && present && actual == candidate {
		report.Moved = true
		return done("")
	}
	if pathErr == nil && unchanged {
		// For example because the lock stayed held.
		return stop(reasonNothingChanged, errors.Join(errors.New("haproxy was not changed"), installErr))
	}

	reason := reasonInstallUnverified
	switch {
	case installErr != nil:
		reason = reasonInstallFailed
	case restartErr != nil:
		reason = reasonRestartFailed
	case pathErr != nil:
		reason = reasonPathLost
	}
	cause := errors.Join(installErr, pathErr, readErr)
	if cause == nil {
		cause = fmt.Errorf("haproxy is at %q after the update, want %q", actual, candidate)
	}
	backErr := runner.putBack(haproxyPackage, installed)
	if backErr == nil {
		backErr = runner.restart()
	}
	backPathErr := waitForAPIPath(runner, apiPathWait)
	report.APIPathUp = backPathErr == nil
	report.RolledBack = backErr == nil && backPathErr == nil
	if !report.RolledBack {
		return stop(reason, errors.Join(cause, fmt.Errorf("haproxy %s could not be put back", installed), backErr, backPathErr))
	}
	return stop(reason, errors.Join(cause, fmt.Errorf("haproxy %s is back and works", installed)))
}

func newHAProxyCmd(runner haproxyRunner) *cobra.Command {
	var dryRun, jsonOutput bool
	cmd := &cobra.Command{
		Use:   "haproxy",
		Short: "Update haproxy, the program that carries the path of this node to the Kubernetes API",
		Long: `Update haproxy to the newest version of the same release line, for example from
2.8.5 to 2.8.30.

The command restarts haproxy, so the path of this node to the Kubernetes API is
away for some seconds. Running pods go on. Update one node at a time.

When the new version does not start, or no Kubernetes API server answers through
it, the command puts the version from before back.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			report, runErr := runHAProxy(runner, dryRun)
			if jsonOutput {
				if err := json.NewEncoder(cmd.OutOrStdout()).Encode(report); err != nil {
					return err
				}
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "haproxy update: %s installed=%s candidate=%s moved=%t rolledBack=%t apiPathUp=%t reason=%s\n",
					report.Status, report.InstalledVersion, report.CandidateVersion, report.Moved, report.RolledBack, report.APIPathUp, report.Reason)
			}
			if runErr != nil {
				cmd.PrintErrln(report.diagnostic)
				return roslog.AlreadyReported(runErr)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Check and report, and change nothing")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Emit one JSON result object")
	return cmd
}
