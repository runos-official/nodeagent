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

// The unattended-upgrades log, as the unattended-upgrade program writes it in
// the versions of the supported Ubuntu releases: 2.8ubuntu1 (22.04),
// 2.9.1+nmu4ubuntu1 (24.04, byte-identical to Debian 12's 2.9.1+nmu3) and
// 2.12ubuntu9 (26.04). The messages below are the same in all three.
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
//   - uuShutdownLock comes from an invocation that found the program's lock
//     taken. The program takes that lock in main(), BEFORE run() logs the start
//     line, and holds it for the whole run. So the refusal of a second
//     invocation can sit inside the lines of the run that holds the lock. The
//     refusal is a failed run of its own, and it does NOT end the open run.
//   - uuDryRun marks a dry run, which also logs "All upgrades installed". A
//     dry run is not reported.
//
// The messages are translated with gettext. The reader recognises the English
// messages only (uuKnownMessages). A line that it does not recognise after the
// run it would report means that the latest invocation cannot be classified,
// so it reports no run and a field error instead.
const (
	uuStart        = "Starting unattended upgrades script"
	uuDryRun       = "Option --dry-run given, *not* performing real actions"
	uuShutdownLock = "Lock file is already taken, exiting"
	uuConffileHead = "Package "
	uuConffileTail = " has conffile prompt and needs to be upgraded manually"
)

var uuSucceededMessages = []string{
	"All upgrades installed",
	"No packages found that can be upgraded unattended and no pending auto-removals",
}

// uuLinePattern is the first line of one log entry.
var uuLinePattern = regexp.MustCompile(`^([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}),[0-9]{3} (DEBUG|INFO|WARNING|ERROR|CRITICAL) (.*)$`)

// uuPlaceholder is a printf placeholder in a message of the program.
var uuPlaceholder = regexp.MustCompile(`%[sdir]`)

// uuMessageMatcher recognises one message of uuKnownMessages.
type uuMessageMatcher struct {
	whole  *regexp.Regexp // the first line of the message, a placeholder as any text
	prefix string         // the literal text before the first placeholder
}

// uuMatchers are uuKnownMessages, compiled once.
var uuMatchers = func() []uuMessageMatcher {
	out := make([]uuMessageMatcher, 0, len(uuKnownMessages))
	for _, msg := range uuKnownMessages {
		first, _, _ := strings.Cut(msg, "\n")
		parts := uuPlaceholder.Split(first, -1)
		for i, p := range parts {
			parts[i] = regexp.QuoteMeta(p)
		}
		prefix := first
		if loc := uuPlaceholder.FindStringIndex(first); loc != nil {
			prefix = first[:loc[0]]
		}
		out = append(out, uuMessageMatcher{
			whole:  regexp.MustCompile("^" + strings.Join(parts, ".*") + "$"),
			prefix: prefix,
		})
	}
	return out
}()

// uuKnownMessage reports whether msg, the first line of one log entry, is an
// English message of the program. A message that continues on further lines
// (multiLine) is also recognised by the text before its first placeholder,
// because an argument such as an error text can carry the line break.
func uuKnownMessage(msg string, multiLine bool) bool {
	if msg == "" {
		return false
	}
	for _, m := range uuMatchers {
		if m.whole.MatchString(msg) {
			return true
		}
		if multiLine && m.prefix != "" && strings.HasPrefix(msg, m.prefix) {
			return true
		}
	}
	return false
}

// unattendedRun is one finished run of the program.
type unattendedRun struct {
	at     time.Time // UTC, whole seconds
	result string    // RunSucceeded or RunFailed
}

// uuEntry is one log entry: its first line, and whether lines without a time
// continue it.
type uuEntry struct {
	line      int // 1-based line number of the first line
	at        time.Time
	level     string
	msg       string
	multiLine bool
}

// uuSegment is the part of the log from one start line to the next.
type uuSegment struct {
	dryRun     bool
	failed     bool
	hasOutcome bool
	outcomeAt  time.Time
	outcomePos int // index of the last outcome entry
	// unclear: after an outcome came a line that the reader does not
	// recognise. It can be the translated start of another run, so what
	// follows is not known to belong to this one.
	unclear bool
}

// parseUnattendedLog splits a log into entries. It returns no entry when the
// file holds no line in the entry form.
func parseUnattendedLog(log string, loc *time.Location) ([]uuEntry, error) {
	var entries []uuEntry
	for n, line := range strings.Split(log, "\n") {
		m := uuLinePattern.FindStringSubmatch(line)
		if m == nil {
			// A continuation line of a message with a line break, or an empty
			// line at the end. It carries no time and no level.
			if line != "" && len(entries) > 0 {
				entries[len(entries)-1].multiLine = true
			}
			continue
		}
		local, err := time.ParseInLocation("2006-01-02 15:04:05", m[1], loc)
		if err != nil {
			return nil, fmt.Errorf("line %d holds the time %q, which cannot be read: %v", n+1, m[1], err)
		}
		entries = append(entries, uuEntry{line: n + 1, at: local.UTC(), level: m[2], msg: m[3]})
	}
	return entries, nil
}

// lastUnattendedRun returns the newest finished run in one log file. The times
// in the log are read in loc, the zone of the node.
//
// A run is finished when it holds an outcome line: a success message, an
// ERROR or CRITICAL line, or a conffile prompt. A lock refusal is a finished,
// failed run of its own. Of all finished runs, the one whose (last) outcome
// line comes LAST in the file is reported, with the time of that line. A run
// with no outcome line is still running, was cut, or was a download-only run;
// it is not reported.
//
// The second result is false when the file holds no finished run. The error is
// set when the file is not a log of this program in a form the reader knows,
// or when a line after the reported run (or, with no run, any line) is not a
// message the reader recognises: then the latest invocation cannot be
// classified, and an older run must not stand in for it.
func lastUnattendedRun(log string, loc *time.Location) (unattendedRun, bool, error) {
	entries, err := parseUnattendedLog(log, loc)
	if err != nil {
		return unattendedRun{}, false, err
	}
	if len(entries) == 0 {
		if strings.TrimSpace(log) != "" {
			return unattendedRun{}, false, errors.New("the file holds no line in the form \"<date> <time>,<ms> <LEVEL> <message>\"")
		}
		return unattendedRun{}, false, nil
	}

	var best unattendedRun
	bestPos, found := -1, false
	consider := func(run unattendedRun, pos int) {
		if pos > bestPos {
			best, bestPos, found = run, pos, true
		}
	}
	var open *uuSegment
	closeSegment := func() {
		if open != nil && !open.dryRun && open.hasOutcome {
			result := RunSucceeded
			if open.failed {
				result = RunFailed
			}
			consider(unattendedRun{at: open.outcomeAt, result: result}, open.outcomePos)
		}
		open = nil
	}

	for i, e := range entries {
		switch {
		case e.msg == uuStart:
			closeSegment()
			open = &uuSegment{}
			continue
		case e.msg == uuShutdownLock:
			// Another invocation. The open run, if any, holds the lock and
			// goes on, so it stays open.
			consider(unattendedRun{at: e.at, result: RunFailed}, i)
			continue
		}
		if open != nil && open.unclear {
			// No outcome counts any more, so the check below finds the line
			// that the reader does not recognise and reports no run.
			continue
		}
		if open == nil {
			// A line before the first start line, or of an invocation that
			// stopped before it started a run (for example a day that is not
			// a patch day). It is not a run.
			continue
		}
		switch {
		case e.msg == uuDryRun:
			open.dryRun = true
		case e.level == "ERROR" || e.level == "CRITICAL":
			open.failed, open.hasOutcome, open.outcomeAt, open.outcomePos = true, true, e.at, i
		case strings.HasPrefix(e.msg, uuConffileHead) && strings.HasSuffix(e.msg, uuConffileTail):
			open.failed, open.hasOutcome, open.outcomeAt, open.outcomePos = true, true, e.at, i
		case isSucceededMessage(e.msg):
			open.hasOutcome, open.outcomeAt, open.outcomePos = true, e.at, i
		case open.hasOutcome && e.level != "DEBUG" && !uuKnownMessage(e.msg, e.multiLine):
			open.unclear = true
		}
	}
	closeSegment()

	for i, e := range entries {
		if i <= bestPos || e.level == "DEBUG" || uuKnownMessage(e.msg, e.multiLine) {
			continue
		}
		msg := e.msg
		if len(msg) > 80 {
			msg = msg[:80] + "..."
		}
		return unattendedRun{}, false, fmt.Errorf("line %d holds a message that the reader does not recognise (%q), after the last run it can classify; the program may log in a language other than English, or be a version the reader does not know", e.line, msg)
	}
	if found {
		return best, true, nil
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
