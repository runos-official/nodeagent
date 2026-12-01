package patchfacts

import (
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
	"time"
)

// The run result values of contract K1.
const (
	RunSucceeded = "succeeded"
	RunFailed    = "failed"
)

// The unattended-upgrades log, as unattended-upgrades 2.9.1 writes it. Ubuntu
// 24.04 ships 2.9.1+nmu4ubuntu1, whose program is byte-identical to Debian
// 12's 2.9.1+nmu3.
//
// The program logs through Python's logging module with the format
// "%(asctime)s %(levelname)s %(message)s": a LOCAL time with milliseconds after
// a comma, the level name, and the message. A message with a line break, such
// as a traceback, continues on lines that carry no time.
//
// The program logs NO end line for a run. The reader therefore decides a run
// from these messages, each copied from the program source:
//
//   - uuStart opens a run.
//   - uuSucceededMessages close a run that installed what it found, or found
//     nothing to install.
//   - A line of level ERROR or CRITICAL, or a conffile prompt warning, makes the
//     run failed. The program itself counts a conffile prompt as an
//     unsuccessful run, and logs it as a WARNING.
//   - uuShutdownLock is logged by a new invocation BEFORE any start line, when
//     another instance holds the shutdown lock. It closes the open run and is
//     a failed run of its own.
//   - uuDryRun marks a dry run, which also logs "All upgrades installed". A
//     dry run is not reported.
//
// The messages are translated with gettext. On a node whose system locale is
// not English, the reader finds no start line it knows and reports a field
// error instead of a result.
const (
	uuStart        = "Starting unattended upgrades script"
	uuDryRun       = "Option --dry-run given, *not* performing real actions"
	uuShutdownLock = "Lock file is already taken, exiting"
	uuConffileHead = "Package "
	uuConffileTail = " has conffile prompt and needs to be upgraded manually"

	// uuSkipDayHead starts the line of an invocation that stops because today
	// is not a patch day. The program does not translate it, so it proves an
	// English log as well as a start line does. It is not a run.
	uuSkipDayHead = "Skipping update check: today is "
)

var uuSucceededMessages = []string{
	"All upgrades installed",
	"No packages found that can be upgraded unattended and no pending auto-removals",
}

// uuLinePattern is the first line of one log entry.
var uuLinePattern = regexp.MustCompile(`^([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}),[0-9]{3} (DEBUG|INFO|WARNING|ERROR|CRITICAL) (.*)$`)

// unattendedRun is one finished run of the program.
type unattendedRun struct {
	at     time.Time // UTC, whole seconds
	result string    // RunSucceeded or RunFailed
}

// uuSegment is the part of the log from one start line to the next.
type uuSegment struct {
	dryRun     bool
	failed     bool
	hasOutcome bool
	outcomeAt  time.Time
}

// lastUnattendedRun returns the newest finished run in one log file. The times
// in the log are read in loc, the zone of the node.
//
// A run is finished when it holds an outcome line: a success message, an
// ERROR or CRITICAL line, or a conffile prompt. The time of the run is the time
// of its LAST outcome line, because the next invocation logs its first lines
// (for example the battery check) before its own start line. A run with no
// outcome line is still running, was cut, or was a download-only run; the
// reader skips it and reports the run before it.
//
// The second result is false when the file holds no finished run. The error is
// set when the file is not a log of this program in a form the reader knows.
func lastUnattendedRun(log string, loc *time.Location) (unattendedRun, bool, error) {
	var last unattendedRun
	var found, sawEntry, sawKnown bool
	var open *uuSegment

	closeSegment := func() {
		if open != nil && !open.dryRun && open.hasOutcome {
			last = unattendedRun{at: open.outcomeAt, result: RunSucceeded}
			if open.failed {
				last.result = RunFailed
			}
			found = true
		}
		open = nil
	}

	for n, line := range strings.Split(log, "\n") {
		m := uuLinePattern.FindStringSubmatch(line)
		if m == nil {
			// A continuation line of a message with a line break, or an empty
			// line at the end. It carries no time and no level.
			continue
		}
		sawEntry = true
		local, err := time.ParseInLocation("2006-01-02 15:04:05", m[1], loc)
		if err != nil {
			return unattendedRun{}, false, fmt.Errorf("line %d holds the time %q, which cannot be read: %v", n+1, m[1], err)
		}
		at := local.UTC()
		level, msg := m[2], m[3]

		switch {
		case msg == uuStart:
			sawKnown = true
			closeSegment()
			open = &uuSegment{}
			continue
		case msg == uuShutdownLock:
			sawKnown = true
			closeSegment()
			last, found = unattendedRun{at: at, result: RunFailed}, true
			continue
		}
		if strings.HasPrefix(msg, uuSkipDayHead) {
			sawKnown = true
		}
		if open == nil {
			// A line before the first start line, or of an invocation that
			// stopped before it started a run (for example a day that is not
			// a patch day). It is not a run.
			continue
		}
		switch {
		case msg == uuDryRun:
			open.dryRun = true
		case level == "ERROR" || level == "CRITICAL":
			open.failed, open.hasOutcome, open.outcomeAt = true, true, at
		case strings.HasPrefix(msg, uuConffileHead) && strings.HasSuffix(msg, uuConffileTail):
			open.failed, open.hasOutcome, open.outcomeAt = true, true, at
		case isSucceededMessage(msg):
			open.hasOutcome, open.outcomeAt = true, at
		}
	}
	closeSegment()

	if found {
		return last, true, nil
	}
	switch {
	case !sawEntry && strings.TrimSpace(log) != "":
		return unattendedRun{}, false, errors.New("the file holds no line in the form \"<date> <time>,<ms> <LEVEL> <message>\"")
	case sawEntry && !sawKnown:
		return unattendedRun{}, false, fmt.Errorf("the file holds no recognised start line %q; the program may log in a language other than English", uuStart)
	}
	return unattendedRun{}, false, nil
}

func isSucceededMessage(msg string) bool {
	for _, s := range uuSucceededMessages {
		if msg == s {
			return true
		}
	}
	return false
}

// collectLastUnattendedRun fills lastUnattendedRunAt and lastUnattendedRunResult
// from the unattended-upgrades log. It reads the rotated file only when the
// live file is missing or holds no finished run: logrotate rotates the log
// monthly and the program creates a new live file only on its next run.
//
// The two fields are always set together. A missing log, or a log with no
// finished run, gives null for both with no field error: the program has not
// finished a run on this node. A read or parse failure gives null for both and
// a field error on lastUnattendedRunAt. The apt history plays no part.
func (c *Collector) collectLastUnattendedRun(rec *Record) {
	set := func(run unattendedRun) {
		at, result := run.at, run.result
		rec.LastUnattendedRunAt = &at
		rec.LastUnattendedRunResult = &result
	}

	live, err := c.readFile(pathUnattendedLog)
	switch {
	case err == nil:
		run, ok, perr := lastUnattendedRun(string(live), time.Local)
		if perr != nil {
			rec.noteFieldError("lastUnattendedRunAt", fmt.Sprintf("cannot read %s: %v", pathUnattendedLog, perr))
			return
		}
		if ok {
			set(run)
			return
		}
	case !errors.Is(err, fs.ErrNotExist):
		rec.noteFieldError("lastUnattendedRunAt", fmt.Sprintf("cannot read %s: %v", pathUnattendedLog, err))
		return
	}

	rb, err := c.readFile(pathUnattendedLogRotated)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			rec.noteFieldError("lastUnattendedRunAt", fmt.Sprintf("%s holds no finished run and %s cannot be read: %v", pathUnattendedLog, pathUnattendedLogRotated, err))
		}
		return
	}
	plain, err := gunzip(rb)
	if err != nil {
		rec.noteFieldError("lastUnattendedRunAt", fmt.Sprintf("cannot read %s: %v", pathUnattendedLogRotated, err))
		return
	}
	run, ok, err := lastUnattendedRun(plain, time.Local)
	if err != nil {
		rec.noteFieldError("lastUnattendedRunAt", fmt.Sprintf("cannot read %s: %v", pathUnattendedLogRotated, err))
		return
	}
	if ok {
		set(run)
	}
}
