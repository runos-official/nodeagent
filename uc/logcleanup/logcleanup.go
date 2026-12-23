// Package logcleanup reduces the lines that earlier agent versions wrote to the
// agent log to the form that this version writes: names, codes and sizes.
//
// It runs once per node, in the background, after the start of the agent. A
// plain log file is changed in place and every line keeps its length, so the
// file keeps its inode and its mode, and a process that appends to it is not
// disturbed. A compressed file is written again beside the old one and renamed
// over it.
package logcleanup

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/runos-official/nodeagent/roslog"
)

const (
	// LogPath is the agent log. logrotate adds a suffix to the older files.
	LogPath = "/var/log/runos.log"
	// DonePath exists once the log files of this node were cleaned.
	DonePath = "/var/lib/runos/log-lines-cleaned"

	tempPrefix = ".runos-log-clean-"
	// maxLine bounds the memory of the read. A longer line is blanked whole.
	maxLine = 4 << 20
	// maxValue is the longest field value that stays.
	maxValue = 200
	// maxPasses bounds the repeats when logrotate runs at the same time.
	maxPasses = 3
)

// Run cleans logPath and its rotated files and then writes donePath. It does
// nothing when donePath exists. After an error the next agent start tries again.
func Run(logPath, donePath string) (done bool, err error) {
	if _, err := os.Lstat(donePath); err == nil {
		return false, nil
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(logPath), tempPrefix+"*"))
	for _, path := range leftovers {
		_ = os.Remove(path)
	}

	var cleaned []os.FileInfo
	for pass := 0; ; pass++ {
		var failed []error
		open := 0
		for _, path := range logFiles(logPath) {
			info, err := os.Lstat(path)
			if err != nil || sameAsAny(info, cleaned) {
				continue
			}
			open++
			after, err := cleanFile(path)
			if err != nil {
				failed = append(failed, fmt.Errorf("%s: %w", filepath.Base(path), err))
				continue
			}
			cleaned = append(cleaned, after)
		}
		if len(failed) > 0 {
			return false, errors.Join(failed...)
		}
		if open == 0 {
			break // every file that exists now is clean
		}
		if pass == maxPasses {
			return false, errors.New("the log files changed during the cleaning")
		}
	}

	if err := os.MkdirAll(filepath.Dir(donePath), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(donePath, nil, 0o600)
}

// logFiles lists the log and what logrotate made of it (".1", ".2.gz", and
// "-20300101" with its dateext option).
func logFiles(logPath string) []string {
	files := []string{logPath}
	for _, pattern := range []string{".[0-9]*", "-[0-9]*"} {
		rotated, _ := filepath.Glob(logPath + pattern)
		files = append(files, rotated...)
	}
	return files
}

func sameAsAny(info os.FileInfo, list []os.FileInfo) bool {
	for _, other := range list {
		if os.SameFile(info, other) {
			return true
		}
	}
	return false
}

// openOwn opens a log file for a change. Other accounts can write to the log
// folder of some distributions, so a link and a file of another owner are
// refused: the agent runs as root.
func openOwn(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil {
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.Mode().IsRegular() || uint64(st.Nlink) != 1 || int(st.Uid) != os.Geteuid() {
			err = errors.New("not a plain file of this account")
		}
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

func cleanFile(path string) (os.FileInfo, error) {
	f, info, err := openOwn(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if strings.HasSuffix(path, ".gz") {
		return cleanCompressed(path, f, info)
	}
	// Lines that come after this moment are from this version.
	err = cleanLines(io.NewSectionReader(f, 0, info.Size()), func(offset int64, line []byte, changed bool) error {
		if !changed {
			return nil
		}
		_, err := f.WriteAt(line, offset)
		return err
	})
	if err != nil {
		return nil, err
	}
	return info, f.Sync()
}

func cleanCompressed(path string, f *os.File, info os.FileInfo) (_ os.FileInfo, err error) {
	in, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), tempPrefix+"*")
	if err != nil {
		return nil, err
	}
	defer func() {
		temp.Close()
		if err != nil {
			os.Remove(temp.Name())
		}
	}()
	out := gzip.NewWriter(temp)
	if err := cleanLines(in, func(_ int64, line []byte, _ bool) error {
		_, err := out.Write(line)
		return err
	}); err != nil {
		return nil, err
	}
	if err := out.Close(); err != nil {
		return nil, err
	}
	if err := temp.Chmod(info.Mode().Perm()); err != nil {
		return nil, err
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if err := temp.Chown(int(st.Uid), int(st.Gid)); err != nil {
			return nil, err
		}
	}
	if err := temp.Sync(); err != nil {
		return nil, err
	}
	// logrotate deletes by age, so the file keeps its time.
	if err := os.Chtimes(temp.Name(), info.ModTime(), info.ModTime()); err != nil {
		return nil, err
	}
	after, err := temp.Stat()
	if err != nil {
		return nil, err
	}
	if now, err := os.Lstat(path); err != nil || !os.SameFile(now, info) {
		return nil, errors.New("the file was rotated during the cleaning")
	}
	return after, os.Rename(temp.Name(), path)
}

// cleanLines calls emit for each line, newline included. The line is valid only
// during the call.
func cleanLines(r io.Reader, emit func(offset int64, line []byte, changed bool) error) error {
	in := bufio.NewReaderSize(r, maxLine)
	var offset int64
	rest := false // this piece continues a line that is longer than maxLine
	for {
		piece, err := in.ReadSlice('\n')
		full := errors.Is(err, bufio.ErrBufferFull)
		if err != nil && !full && !errors.Is(err, io.EOF) {
			return err
		}
		if len(piece) > 0 {
			changed := false
			if full || rest {
				changed = blank(bytes.TrimRight(piece, "\n"))
			} else {
				changed = cleanLine(bytes.TrimRight(piece, "\n"))
			}
			if err := emit(offset, piece, changed); err != nil {
				return err
			}
			offset += int64(len(piece))
		}
		rest = full
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

// cleanLine changes line in place and keeps its length. A line that is not a
// record of the agent log is the output of a program, and nothing of it stays.
func cleanLine(line []byte) (changed bool) {
	before := bytes.Clone(line)
	if !cleanRecord(line) {
		blank(line)
	}
	return !bytes.Equal(before, line)
}

func blank(b []byte) (changed bool) {
	for i := range b {
		if b[i] != '*' {
			b[i], changed = '*', true
		}
	}
	return changed
}

// cleanRecord blanks the field values of a log record that this version would
// not write. It returns false when line is not a whole log record.
func cleanRecord(line []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(line))
	depth, atKey, key, keys := 0, false, "", 0
	for {
		start := int(dec.InputOffset())
		token, err := dec.Token()
		if err != nil {
			return false
		}
		switch v := token.(type) {
		case json.Delim:
			if keys == 0 && depth == 0 && v != '{' {
				return false
			}
			if v == '{' || v == '[' {
				depth++
			} else {
				depth--
			}
			if depth == 0 {
				return len(bytes.TrimSpace(line[dec.InputOffset():])) == 0
			}
			atKey = depth == 1
			continue
		case string:
			if atKey {
				key, atKey = v, false
				if keys++; keys == 1 && key != "time" {
					return false
				}
				continue
			}
			if !staysInLog(key, v) {
				start += bytes.IndexByte(line[start:], '"')
				blank(line[start+1 : int(dec.InputOffset())-1])
			}
		}
		if depth == 0 {
			return false
		}
		atKey = depth == 1
	}
}

// staysInLog keeps short plain values. Text that can repeat a request, a
// document or an address does not stay.
func staysInLog(key, value string) bool {
	switch key {
	case "command", "output", "args":
		return false
	case "stack":
		return true
	}
	return len(value) <= maxValue && !strings.ContainsAny(value, "\n{") && !strings.Contains(value, "://") &&
		roslog.MaskField(key, value) == value
}
