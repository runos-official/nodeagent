package patchfacts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
)

// AutoUpdateCapability is the automatic update capability this agent reports
// in every record (contract K1, header H4). Conductor sends the automatic
// security update instruction only to a node that reports 1 or higher.
//
// It is 1 because this agent applies and removes the RunOS policy of contract
// K2 (uc/autosecurity, instruction SET_AUTOMATIC_SECURITY_UPDATES).
const AutoUpdateCapability = 1

// PolicyFormat is the ownership line format this agent reads and writes. A
// file that carries another format reads as unsupported.
const PolicyFormat = 1

// maxPolicyFileSize is the largest RunOS policy file the collector reads. The
// files RunOS writes are a few hundred bytes. A larger file is not one RunOS
// wrote, and the collector reports it as unreadable instead of holding it.
const maxPolicyFileSize = 64 << 10

// commentPrefix is the comment marker of the file format at one RunOS path.
// apt reads "#" as the start of a directive, so the apt files use "//".
// needrestart reads its drop-in as Perl, so the needrestart file uses "#".
func commentPrefix(path string) (string, bool) {
	switch path {
	case PathRunOSUnattendedUpgrades, PathRunOSAutoUpgrades:
		return "//", true
	case PathRunOSNeedrestart:
		return "#", true
	}
	return "", false
}

// ownershipLinePattern is the whole ownership line after its comment prefix.
// The format is a positive integer with no leading zero and at most nine
// digits, and the digest is 64 lowercase hex digits. Nothing may follow it.
var ownershipLinePattern = regexp.MustCompile(`^ runos-managed automatic-security-updates format=([1-9][0-9]{0,8}) sha256=([0-9a-f]{64})$`)

// OwnershipMark is what one ownership line says.
type OwnershipMark struct {
	// Format is the policy format number of the file.
	Format int
	// Digest is the SHA-256 of every byte after the first newline of the
	// file, as 64 lowercase hex digits.
	Digest string
}

// OwnershipLine builds the first line of a RunOS policy file at path, for a
// file of this format whose body (every byte after the first newline) is body.
// The result carries no line break. The writer puts it first, then one "\n",
// then the body.
//
// The digest detects a hand edit and a partial write. It is not a security
// control: whoever can edit the file can also write a new digest.
func OwnershipLine(path string, format int, body []byte) (string, error) {
	prefix, ok := commentPrefix(path)
	if !ok {
		return "", fmt.Errorf("patchfacts: %s is not a RunOS policy path", path)
	}
	if format < 1 || format > 999999999 {
		return "", fmt.Errorf("patchfacts: policy format %d is not a positive integer of at most nine digits", format)
	}
	sum := sha256.Sum256(body)
	return fmt.Sprintf("%s runos-managed automatic-security-updates format=%d sha256=%s", prefix, format, hex.EncodeToString(sum[:])), nil
}

// ParseOwnershipLine reads the first line of the file at path, without its
// line break. It refuses every line that OwnershipLine cannot produce for that
// path.
func ParseOwnershipLine(path, line string) (OwnershipMark, error) {
	prefix, ok := commentPrefix(path)
	if !ok {
		return OwnershipMark{}, fmt.Errorf("%s is not a RunOS policy path", path)
	}
	rest, ok := strings.CutPrefix(line, prefix)
	if !ok {
		return OwnershipMark{}, fmt.Errorf("the first line does not start with %q", prefix)
	}
	m := ownershipLinePattern.FindStringSubmatch(rest)
	if m == nil {
		return OwnershipMark{}, errors.New("the first line is not a RunOS ownership line")
	}
	format, err := strconv.Atoi(m[1])
	if err != nil {
		return OwnershipMark{}, fmt.Errorf("the format %q is not a number", m[1])
	}
	return OwnershipMark{Format: format, Digest: m[2]}, nil
}

// policyFileKind is the state of one RunOS policy path.
type policyFileKind int

const (
	// policyAbsent: no file at the path.
	policyAbsent policyFileKind = iota
	// policyValid: the ownership line parses, the format is PolicyFormat, and
	// the digest matches the body.
	policyValid
	// policyModified: the ownership line parses with format PolicyFormat, and
	// the digest does not match the body.
	policyModified
	// policyUnsupported: the ownership line parses, and the format is not
	// PolicyFormat. The digest is not judged, because another format may
	// define its body differently.
	policyUnsupported
	// policyUnmarked: a file exists at the path, and its first line is not an
	// ownership line.
	policyUnmarked
	// policyUnreadable: the read failed with an error other than "does not
	// exist", or the file is larger than maxPolicyFileSize.
	policyUnreadable
)

// policyFile is what the collector read at one RunOS policy path.
type policyFile struct {
	path   string
	kind   policyFileKind
	format int    // set when the ownership line parsed
	detail string // why the file is unreadable or unmarked
	body   []byte // every byte after the first newline, set when the file is valid
}

// marked reports whether the file carries a parsed ownership line.
func (f policyFile) marked() bool {
	return f.kind == policyValid || f.kind == policyModified || f.kind == policyUnsupported
}

// readPolicyFile reads and classifies one RunOS policy path. It reads the file
// and changes nothing.
func (c *Collector) readPolicyFile(path string) policyFile {
	b, err := c.readFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return policyFile{path: path, kind: policyAbsent}
		}
		return policyFile{path: path, kind: policyUnreadable, detail: err.Error()}
	}
	return classifyPolicyFile(path, b)
}

// classifyPolicyFile gives the state of the file content b at path.
func classifyPolicyFile(path string, b []byte) policyFile {
	if len(b) > maxPolicyFileSize {
		return policyFile{path: path, kind: policyUnreadable, detail: fmt.Sprintf("the file holds %d bytes, above the %d byte limit of a RunOS policy file", len(b), maxPolicyFileSize)}
	}
	line, body := b, []byte{}
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		line, body = b[:i], b[i+1:]
	}
	mark, err := ParseOwnershipLine(path, string(line))
	if err != nil {
		return policyFile{path: path, kind: policyUnmarked, detail: err.Error()}
	}
	if mark.Format != PolicyFormat {
		return policyFile{path: path, kind: policyUnsupported, format: mark.Format}
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != mark.Digest {
		return policyFile{path: path, kind: policyModified, format: mark.Format}
	}
	return policyFile{path: path, kind: policyValid, format: mark.Format, body: body}
}

// policyFields fills autoUpdatePolicyPresent and autoUpdatePolicyVersion from
// the three file reads. Neither field depends on the unit state: a masked node
// with a leftover RunOS file reports the policy as present, so Conductor can
// send "off" to remove it.
func policyFields(rec *Record, files []policyFile) {
	present := false
	var unreadable []string
	formats := map[int]bool{}
	for _, f := range files {
		if f.marked() {
			present = true
			formats[f.format] = true
		}
		if f.kind == policyUnreadable {
			unreadable = append(unreadable, fmt.Sprintf("%s (%s)", f.path, f.detail))
		}
	}

	switch {
	case present:
		rec.AutoUpdatePolicyPresent = boolPtr(true)
	case len(unreadable) > 0:
		// No marked file was found, and a path could not be read, so RunOS does
		// not know. The field is omitted, never sent as null or false.
		rec.noteFieldError("autoUpdatePolicyPresent", "cannot read "+strings.Join(unreadable, "; "))
	default:
		rec.AutoUpdatePolicyPresent = boolPtr(false)
	}

	if len(formats) == 1 {
		for f := range formats {
			v := f
			rec.AutoUpdatePolicyVersion = &v
		}
	}
}

func boolPtr(b bool) *bool { return &b }

// kernelDeclarationPrefix starts the declaration line of the apt policy file.
const kernelDeclarationPrefix = "// runos-policy kernel-packages-excluded="

// KernelExclusionDeclaration builds the declaration line that says whether the
// RunOS apt policy file keeps kernel and GPU driver packages out of automatic
// installs. The writer puts it as the SECOND line of
// PathRunOSUnattendedUpgrades, directly after the ownership line, so the digest
// of the ownership line covers it. The result carries no line break.
//
// The collector reports this declaration and does not parse the package
// exclusion list itself. The writer must render the declaration and the list
// from one input, and must test that the two agree.
func KernelExclusionDeclaration(excluded bool) string {
	return kernelDeclarationPrefix + strconv.FormatBool(excluded)
}

// ParseKernelExclusionDeclaration reads a declaration line without its line
// break. It accepts only a line that KernelExclusionDeclaration can produce.
func ParseKernelExclusionDeclaration(line string) (bool, error) {
	switch line {
	case KernelExclusionDeclaration(true):
		return true, nil
	case KernelExclusionDeclaration(false):
		return false, nil
	}
	return false, fmt.Errorf("the line %q is not a kernel exclusion declaration", line)
}

// kernelPackagesExcluded fills kernelPackagesExcluded from the apt policy file.
// The value is reported only from a valid file. No file gives null with no
// field error: RunOS has not written a policy. Any other state gives null and a
// field error, because RunOS cannot trust the declaration of a file it cannot
// verify.
func kernelPackagesExcluded(rec *Record, files []policyFile) {
	const field = "kernelPackagesExcluded"
	for _, f := range files {
		if f.path != PathRunOSUnattendedUpgrades {
			continue
		}
		switch f.kind {
		case policyAbsent:
			return
		case policyValid:
			line := f.body
			if i := bytes.IndexByte(line, '\n'); i >= 0 {
				line = line[:i]
			}
			v, err := ParseKernelExclusionDeclaration(string(line))
			if err != nil {
				rec.noteFieldError(field, fmt.Sprintf("%s: the second line is not the kernel exclusion declaration: %v", f.path, err))
				return
			}
			rec.KernelPackagesExcluded = boolPtr(v)
		case policyModified:
			rec.noteFieldError(field, fmt.Sprintf("%s: the content does not match the digest of its ownership line", f.path))
		case policyUnsupported:
			rec.noteFieldError(field, fmt.Sprintf("%s: the policy format %d is not format %d", f.path, f.format, PolicyFormat))
		case policyUnmarked:
			rec.noteFieldError(field, fmt.Sprintf("%s: %s", f.path, f.detail))
		case policyUnreadable:
			rec.noteFieldError(field, fmt.Sprintf("cannot read %s: %s", f.path, f.detail))
		}
		return
	}
}
