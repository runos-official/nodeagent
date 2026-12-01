package patchfacts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

// runosPaths are the three RunOS policy paths of contract K1, in the order the
// tests walk them.
var runosPaths = []string{PathRunOSUnattendedUpgrades, PathRunOSAutoUpgrades, PathRunOSNeedrestart}

// policyBody is a small body for each RunOS path. The content is not the policy
// of the apply story; the classifier proves the digest, not the content.
func policyBody(path string) string {
	switch path {
	case PathRunOSNeedrestart:
		return "$nrconf{restart} = 'l';\n"
	case PathRunOSAutoUpgrades:
		return "APT::Periodic::Update-Package-Lists \"1\";\nAPT::Periodic::Unattended-Upgrade \"1\";\n"
	default:
		// The second line of the file is the kernel exclusion declaration.
		return KernelExclusionDeclaration(true) + "\n" + "Unattended-Upgrade::Automatic-Reboot \"false\";\n"
	}
}

// runosFile builds a RunOS policy file with the exported line builder, so the
// tests read the same line that the apply story will write.
func runosFile(t *testing.T, path string, format int, body string) string {
	t.Helper()
	line, err := OwnershipLine(path, format, []byte(body))
	if err != nil {
		t.Fatalf("OwnershipLine(%s, %d): %v", path, format, err)
	}
	return line + "\n" + body
}

// enabledUnits is a node whose automatic units run: both timers enabled and
// active, and the three services static and inactive, as a stock Ubuntu node
// reads.
func enabledUnits() map[string]string {
	units := map[string]string{}
	for _, unit := range automaticUpdateUnits {
		if strings.HasSuffix(unit, ".timer") {
			units[unit] = fmt.Sprintf("Id=%s\nLoadState=loaded\nActiveState=active\nUnitFileState=enabled\n", unit)
			continue
		}
		units[unit] = fmt.Sprintf("Id=%s\nLoadState=loaded\nActiveState=inactive\nUnitFileState=static\n", unit)
	}
	return units
}

// managedNode is the captured node with its units enabled and three valid
// RunOS policy files: the node that rule 3 calls runos_managed.
func managedNode(t *testing.T) *fakeNode {
	t.Helper()
	node := capturedNode(t)
	node.unitOut = enabledUnits()
	for _, p := range runosPaths {
		node.files[p] = runosFile(t, p, PolicyFormat, policyBody(p))
	}
	return node
}

func collect(t *testing.T, node *fakeNode) Record {
	t.Helper()
	rec, err := node.collector().Collect(Options{})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return rec
}

// wantUnknown asserts the unknown state with a field error that starts with the
// reason code and names the path or the unit.
func wantUnknown(t *testing.T, rec Record, code, names string) {
	t.Helper()
	if rec.AutomaticUpdateUnitState != UnitStateUnknown {
		t.Errorf("state = %q, want %q", rec.AutomaticUpdateUnitState, UnitStateUnknown)
	}
	fe := rec.FieldErrors["automaticUpdateUnitState"]
	if !strings.HasPrefix(fe, code+": ") {
		t.Errorf("field error = %q, want the reason code %q first", fe, code)
	}
	if names != "" && !strings.Contains(fe, names) {
		t.Errorf("field error = %q, want it to name %s", fe, names)
	}
}

func wantState(t *testing.T, rec Record, want string) {
	t.Helper()
	if rec.AutomaticUpdateUnitState != want {
		t.Errorf("state = %q, want %q (field error %q)", rec.AutomaticUpdateUnitState, want, rec.FieldErrors["automaticUpdateUnitState"])
	}
	if fe, ok := rec.FieldErrors["automaticUpdateUnitState"]; ok {
		t.Errorf("state %q carries a field error %q", want, fe)
	}
}

// T1, acceptance criterion 1. One row per rule of the classifier table.
func TestOwnershipClassifier(t *testing.T) {
	t.Run("RunOS files and unmasked units read runos_managed", func(t *testing.T) {
		wantState(t, collect(t, managedNode(t)), UnitStateRunOSManaged)
	})

	t.Run("the same units with no RunOS file read enabled_outside_runos", func(t *testing.T) {
		node := capturedNode(t)
		node.unitOut = enabledUnits()
		wantState(t, collect(t, node), UnitStateEnabledOutsideRunOS)
	})

	t.Run("every unit masked reads masked with no RunOS file", func(t *testing.T) {
		wantState(t, collect(t, capturedNode(t)), UnitStateMasked)
	})

	t.Run("every unit masked reads masked with three valid RunOS files", func(t *testing.T) {
		node := managedNode(t)
		node.unitOut = maskedUnits(t)
		wantState(t, collect(t, node), UnitStateMasked)
	})

	t.Run("every unit masked reads masked with a changed RunOS file", func(t *testing.T) {
		node := managedNode(t)
		node.unitOut = maskedUnits(t)
		node.files[PathRunOSAutoUpgrades] = strings.Replace(node.files[PathRunOSAutoUpgrades], "\"1\";", "\"2\";", 1)
		wantState(t, collect(t, node), UnitStateMasked)
	})

	t.Run("a RunOS file with changed content reads unknown with a named error", func(t *testing.T) {
		node := managedNode(t)
		node.files[PathRunOSAutoUpgrades] = strings.Replace(node.files[PathRunOSAutoUpgrades], "\"1\";", "\"2\";", 1)
		wantUnknown(t, collect(t, node), "runos_policy_modified", PathRunOSAutoUpgrades)
	})

	t.Run("an unreadable RunOS path reads unknown", func(t *testing.T) {
		node := managedNode(t)
		node.fileErrs = map[string]error{PathRunOSNeedrestart: &fs.PathError{Op: "open", Path: PathRunOSNeedrestart, Err: fs.ErrPermission}}
		wantUnknown(t, collect(t, node), "runos_policy_unreadable", PathRunOSNeedrestart)
	})

	t.Run("a RunOS file above 64 KiB reads unknown as unreadable", func(t *testing.T) {
		node := managedNode(t)
		body := strings.Repeat("// padding\n", 7000)
		node.files[PathRunOSNeedrestart] = runosFile(t, PathRunOSNeedrestart, PolicyFormat, body)
		wantUnknown(t, collect(t, node), "runos_policy_unreadable", PathRunOSNeedrestart)
	})

	t.Run("a file with no ownership line at a RunOS path reads unknown", func(t *testing.T) {
		node := managedNode(t)
		node.files[PathRunOSUnattendedUpgrades] = "// written by hand\n" + policyBody(PathRunOSUnattendedUpgrades)
		wantUnknown(t, collect(t, node), "runos_policy_unmarked", PathRunOSUnattendedUpgrades)
	})

	t.Run("an unmarked file alone is not enabled_outside_runos", func(t *testing.T) {
		node := capturedNode(t)
		node.unitOut = enabledUnits()
		node.files[PathRunOSUnattendedUpgrades] = "// written by hand\n" + policyBody(PathRunOSUnattendedUpgrades)
		wantUnknown(t, collect(t, node), "runos_policy_unmarked", PathRunOSUnattendedUpgrades)
	})

	t.Run("two of the three RunOS files read unknown", func(t *testing.T) {
		node := managedNode(t)
		delete(node.files, PathRunOSNeedrestart)
		wantUnknown(t, collect(t, node), "runos_policy_incomplete", PathRunOSNeedrestart)
	})

	t.Run("a format this agent does not know reads unknown", func(t *testing.T) {
		node := managedNode(t)
		node.files[PathRunOSAutoUpgrades] = runosFile(t, PathRunOSAutoUpgrades, 2, policyBody(PathRunOSAutoUpgrades))
		wantUnknown(t, collect(t, node), "runos_policy_format_unsupported", PathRunOSAutoUpgrades)
	})

	t.Run("a masked unit beside valid files reads unknown", func(t *testing.T) {
		node := managedNode(t)
		node.unitOut["apt-daily.timer"] = "Id=apt-daily.timer\nLoadState=masked\nActiveState=inactive\nUnitFileState=masked\n"
		wantUnknown(t, collect(t, node), "runos_policy_units_not_enabled", "apt-daily.timer")
	})

	t.Run("a disabled upgrade timer beside valid files reads unknown", func(t *testing.T) {
		node := managedNode(t)
		node.unitOut["apt-daily-upgrade.timer"] = "Id=apt-daily-upgrade.timer\nLoadState=loaded\nActiveState=inactive\nUnitFileState=disabled\n"
		wantUnknown(t, collect(t, node), "runos_policy_units_not_enabled", "apt-daily-upgrade.timer")
	})

	t.Run("a unit reply with no Id line still counts as the unit asked about", func(t *testing.T) {
		node := managedNode(t)
		node.unitOut["apt-daily-upgrade.timer"] = "LoadState=loaded\nActiveState=active\nUnitFileState=enabled\n"
		wantState(t, collect(t, node), UnitStateRunOSManaged)
	})

	t.Run("valid files with the periodic install off read unknown", func(t *testing.T) {
		node := managedNode(t)
		node.aptConfigOut = "APT::Periodic \"\";\nAPT::Periodic::Update-Package-Lists \"1\";\nAPT::Periodic::Unattended-Upgrade \"0\";\n"
		wantUnknown(t, collect(t, node), "runos_policy_periodic_off", "APT::Periodic::Unattended-Upgrade")
	})

	t.Run("a unit read failure keeps its own reason", func(t *testing.T) {
		node := managedNode(t)
		node.unitErr = errors.New("Failed to connect to bus")
		rec := collect(t, node)
		if rec.AutomaticUpdateUnitState != UnitStateUnknown {
			t.Errorf("state = %q, want unknown", rec.AutomaticUpdateUnitState)
		}
		if fe := rec.FieldErrors["automaticUpdateUnitState"]; !strings.Contains(fe, "Failed to connect to bus") {
			t.Errorf("field error = %q, want the systemctl failure", fe)
		}
	})
}

// fileStateKinds are the file states of plan section 4.2, as the fake node
// presents each one.
var fileStateKinds = []string{"absent", "valid", "modified", "unsupported", "unmarked", "unreadable"}

func placeFile(t *testing.T, node *fakeNode, path, kind string) {
	t.Helper()
	body := policyBody(path)
	switch kind {
	case "absent":
		delete(node.files, path)
	case "valid":
		node.files[path] = runosFile(t, path, PolicyFormat, body)
	case "modified":
		node.files[path] = runosFile(t, path, PolicyFormat, body) + "# appended by hand\n"
	case "unsupported":
		node.files[path] = runosFile(t, path, 2, body)
	case "unmarked":
		node.files[path] = "# not a RunOS line\n" + body
	case "unreadable":
		if node.fileErrs == nil {
			node.fileErrs = map[string]error{}
		}
		node.fileErrs[path] = &fs.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
	default:
		t.Fatalf("unknown file state %q", kind)
	}
}

// expectedByRule is the rule table of plan section 4.3, written out a second
// time from the plan so the walk below checks the code against the plan and
// not against itself. It covers enabled units with installing periodic
// settings, where only the files decide.
func expectedByRule(kinds []string) (state, code string) {
	count := map[string]int{}
	for _, k := range kinds {
		count[k]++
	}
	existing := len(kinds) - count["absent"]
	switch {
	case count["unreadable"] > 0:
		return UnitStateUnknown, "runos_policy_unreadable"
	case count["unmarked"] > 0:
		return UnitStateUnknown, "runos_policy_unmarked"
	case existing > 0 && existing < len(kinds):
		return UnitStateUnknown, "runos_policy_incomplete"
	case count["modified"] > 0:
		return UnitStateUnknown, "runos_policy_modified"
	case count["unsupported"] > 0:
		return UnitStateUnknown, "runos_policy_format_unsupported"
	case count["valid"] == len(kinds):
		return UnitStateRunOSManaged, ""
	default:
		return UnitStateEnabledOutsideRunOS, ""
	}
}

// combinations walks every file state of the three paths: 216 rows.
func combinations() [][]string {
	var out [][]string
	for _, a := range fileStateKinds {
		for _, b := range fileStateKinds {
			for _, c := range fileStateKinds {
				out = append(out, []string{a, b, c})
			}
		}
	}
	return out
}

// T2, T4, T5 and T7. Every combination of file states, on enabled units and
// on masked units. Work item 3: no row but rule 3 reads runos_managed.
// Criterion 2: the policy is present exactly when a file with the marker
// exists. Criterion 4: every record passes the K1 type rules.
func TestEveryFileCombination(t *testing.T) {
	managedRows := 0
	for _, kinds := range combinations() {
		for _, unitsMasked := range []bool{false, true} {
			name := fmt.Sprintf("%s masked=%v", strings.Join(kinds, ","), unitsMasked)
			node := capturedNode(t)
			node.unitOut = enabledUnits()
			if unitsMasked {
				node.unitOut = maskedUnits(t)
			}
			for i, p := range runosPaths {
				placeFile(t, node, p, kinds[i])
			}
			rec := collect(t, node)

			wantStateValue, wantCode := expectedByRule(kinds)
			if unitsMasked {
				wantStateValue, wantCode = UnitStateMasked, ""
			}
			if rec.AutomaticUpdateUnitState != wantStateValue {
				t.Errorf("%s: state = %q, want %q", name, rec.AutomaticUpdateUnitState, wantStateValue)
			}
			if rec.AutomaticUpdateUnitState == UnitStateRunOSManaged {
				managedRows++
			}
			fe, hasErr := rec.FieldErrors["automaticUpdateUnitState"]
			switch {
			case wantCode == "" && hasErr:
				t.Errorf("%s: unexpected field error %q", name, fe)
			case wantCode != "" && !strings.HasPrefix(fe, wantCode+": "):
				t.Errorf("%s: field error = %q, want code %s", name, fe, wantCode)
			}

			// Criterion 2.
			marked, unreadable := false, false
			formats := map[int]bool{}
			for _, k := range kinds {
				switch k {
				case "valid", "modified":
					marked = true
					formats[1] = true
				case "unsupported":
					marked = true
					formats[2] = true
				case "unreadable":
					unreadable = true
				}
			}
			switch {
			case marked:
				if rec.AutoUpdatePolicyPresent == nil || !*rec.AutoUpdatePolicyPresent {
					t.Errorf("%s: autoUpdatePolicyPresent = %v, want true", name, rec.AutoUpdatePolicyPresent)
				}
			case unreadable:
				if rec.AutoUpdatePolicyPresent != nil {
					t.Errorf("%s: autoUpdatePolicyPresent = %v, want omitted", name, *rec.AutoUpdatePolicyPresent)
				}
				if rec.FieldErrors["autoUpdatePolicyPresent"] == "" {
					t.Errorf("%s: an omitted autoUpdatePolicyPresent has no field error", name)
				}
			default:
				if rec.AutoUpdatePolicyPresent == nil || *rec.AutoUpdatePolicyPresent {
					t.Errorf("%s: autoUpdatePolicyPresent = %v, want false", name, rec.AutoUpdatePolicyPresent)
				}
			}

			// T5.
			var wantVersion *int
			if len(formats) == 1 {
				for f := range formats {
					f := f
					wantVersion = &f
				}
			}
			if (wantVersion == nil) != (rec.AutoUpdatePolicyVersion == nil) ||
				(wantVersion != nil && *wantVersion != *rec.AutoUpdatePolicyVersion) {
				t.Errorf("%s: autoUpdatePolicyVersion = %v, want %v", name, deref(rec.AutoUpdatePolicyVersion), deref(wantVersion))
			}

			checkK1(t, name, rec)
		}
	}
	if managedRows != 1 {
		t.Errorf("%d rows read runos_managed, want exactly 1: three valid files on enabled units", managedRows)
	}
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// T5, by name.
func TestPolicyVersion(t *testing.T) {
	cases := []struct {
		name  string
		kinds []string
		want  any
	}{
		{"three valid files", []string{"valid", "valid", "valid"}, 1},
		{"no file", []string{"absent", "absent", "absent"}, nil},
		{"mixed formats", []string{"valid", "unsupported", "valid"}, nil},
		{"one unsupported format", []string{"unsupported", "unsupported", "unsupported"}, 2},
		{"a changed file keeps its format", []string{"valid", "modified", "valid"}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := capturedNode(t)
			for i, p := range runosPaths {
				placeFile(t, node, p, tc.kinds[i])
			}
			rec := collect(t, node)
			if got := deref(rec.AutoUpdatePolicyVersion); got != tc.want {
				t.Errorf("autoUpdatePolicyVersion = %v, want %v", got, tc.want)
			}
		})
	}
}

// T4 on the wire: an omitted autoUpdatePolicyPresent is absent from the JSON,
// never null.
func TestPolicyPresentIsOmittedNotNull(t *testing.T) {
	node := capturedNode(t)
	placeFile(t, node, PathRunOSNeedrestart, "unreadable")
	rec := collect(t, node)
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if v, ok := fields["autoUpdatePolicyPresent"]; ok {
		t.Errorf("autoUpdatePolicyPresent = %s, want the field omitted", v)
	}
	if !strings.Contains(rec.FieldErrors["autoUpdatePolicyPresent"], PathRunOSNeedrestart) {
		t.Errorf("field error = %q, want it to name %s", rec.FieldErrors["autoUpdatePolicyPresent"], PathRunOSNeedrestart)
	}
}

// T3. The ownership line round trip, and every shape the parser refuses.
func TestOwnershipLine(t *testing.T) {
	for _, p := range runosPaths {
		body := []byte(policyBody(p))
		line, err := OwnershipLine(p, PolicyFormat, body)
		if err != nil {
			t.Fatalf("OwnershipLine(%s): %v", p, err)
		}
		if strings.ContainsAny(line, "\r\n") {
			t.Errorf("%s: the line %q carries a line break", p, line)
		}
		wantPrefix := "// "
		if p == PathRunOSNeedrestart {
			wantPrefix = "# "
		}
		if !strings.HasPrefix(line, wantPrefix+"runos-managed automatic-security-updates format=1 sha256=") {
			t.Errorf("%s: line = %q", p, line)
		}
		mark, err := ParseOwnershipLine(p, line)
		if err != nil {
			t.Fatalf("ParseOwnershipLine(%s, %q): %v", p, line, err)
		}
		sum := sha256.Sum256(body)
		if mark.Format != PolicyFormat || mark.Digest != hex.EncodeToString(sum[:]) {
			t.Errorf("%s: mark = %+v, want format 1 and the body digest", p, mark)
		}
	}

	digest := strings.Repeat("ab", 32)
	apt := PathRunOSAutoUpgrades
	refused := map[string]string{
		"wrong prefix":       "# runos-managed automatic-security-updates format=1 sha256=" + digest,
		"no prefix":          "runos-managed automatic-security-updates format=1 sha256=" + digest,
		"missing part":       "// runos-managed format=1 sha256=" + digest,
		"missing digest":     "// runos-managed automatic-security-updates format=1",
		"uppercase digest":   "// runos-managed automatic-security-updates format=1 sha256=" + strings.ToUpper(digest),
		"short digest":       "// runos-managed automatic-security-updates format=1 sha256=" + digest[:63],
		"long digest":        "// runos-managed automatic-security-updates format=1 sha256=" + digest + "a",
		"format zero":        "// runos-managed automatic-security-updates format=0 sha256=" + digest,
		"negative format":    "// runos-managed automatic-security-updates format=-1 sha256=" + digest,
		"leading zero":       "// runos-managed automatic-security-updates format=01 sha256=" + digest,
		"plus sign":          "// runos-managed automatic-security-updates format=+1 sha256=" + digest,
		"no format digits":   "// runos-managed automatic-security-updates format= sha256=" + digest,
		"trailing text":      "// runos-managed automatic-security-updates format=1 sha256=" + digest + " extra",
		"trailing space":     "// runos-managed automatic-security-updates format=1 sha256=" + digest + " ",
		"trailing CR":        "// runos-managed automatic-security-updates format=1 sha256=" + digest + "\r",
		"double space":       "//  runos-managed automatic-security-updates format=1 sha256=" + digest,
		"tab":                "//\trunos-managed automatic-security-updates format=1 sha256=" + digest,
		"other marker":       "// runos-owned automatic-security-updates format=1 sha256=" + digest,
		"parts out of order": "// runos-managed automatic-security-updates sha256=" + digest + " format=1",
		"empty":              "",
	}
	for name, line := range refused {
		if mark, err := ParseOwnershipLine(apt, line); err == nil {
			t.Errorf("%s: ParseOwnershipLine(%q) = %+v, want a refusal", name, line, mark)
		}
	}
	if _, err := ParseOwnershipLine(PathRunOSNeedrestart, "// runos-managed automatic-security-updates format=1 sha256="+digest); err == nil {
		t.Error("the needrestart path accepted the apt comment prefix")
	}
	if _, err := ParseOwnershipLine("/etc/apt/apt.conf.d/50unattended-upgrades", "// runos-managed automatic-security-updates format=1 sha256="+digest); err == nil {
		t.Error("a path outside the three RunOS paths was accepted")
	}
	if _, err := OwnershipLine("/etc/apt/apt.conf.d/50unattended-upgrades", 1, nil); err == nil {
		t.Error("the builder accepted a path outside the three RunOS paths")
	}
	if _, err := OwnershipLine(apt, 0, nil); err == nil {
		t.Error("the builder accepted format 0")
	}
	if mark, err := ParseOwnershipLine(apt, "// runos-managed automatic-security-updates format=12 sha256="+digest); err != nil || mark.Format != 12 {
		t.Errorf("format 12: mark = %+v, err = %v, want format 12 accepted by the parser", mark, err)
	}
}

// A file with no line break is one ownership line and an empty body.
func TestOwnershipLineWithNoBody(t *testing.T) {
	node := managedNode(t)
	line, err := OwnershipLine(PathRunOSNeedrestart, PolicyFormat, nil)
	if err != nil {
		t.Fatalf("OwnershipLine: %v", err)
	}
	node.files[PathRunOSNeedrestart] = line
	wantState(t, collect(t, node), UnitStateRunOSManaged)
}

// k1Rule is one row of the K1 table of the objective plan header, copied here,
// with the null rule that the Nodeward validator applies.
type k1Rule struct {
	kind     string // "string", "integer" or "boolean"
	nullable bool
	values   []string
	always   bool // this agent sends the field on every record
}

// k1Table is a copy of contract K1 for the fields this agent sends. Since
// story 547 the agent sends every K1 field.
var k1Table = map[string]k1Rule{
	"automaticUpdateUnitState":      {kind: "string", values: []string{"masked", "enabled_outside_runos", "runos_managed", "unknown"}, always: true},
	"autoUpdateCapability":          {kind: "integer", always: true},
	"autoUpdatePolicyPresent":       {kind: "boolean"},
	"autoUpdatePolicyVersion":       {kind: "integer", nullable: true, always: true},
	"kernelPackagesExcluded":        {kind: "boolean", nullable: true, always: true},
	"gpuPresence":                   {kind: "string", values: []string{"present", "absent", "unknown"}, always: true},
	"lastUnattendedRunAt":           {kind: "time", nullable: true, always: true},
	"lastUnattendedRunResult":       {kind: "string", values: []string{"succeeded", "failed"}, nullable: true, always: true},
	"automaticUpdatesBeforeInstall": {kind: "string", values: []string{"masked", "enabled_outside_runos", "runos_managed", "unknown"}, nullable: true, always: true},
}

// k1Fields are the eight K1 fields, as the plan header lists them.
var k1Fields = []string{
	"autoUpdateCapability", "autoUpdatePolicyPresent", "autoUpdatePolicyVersion",
	"kernelPackagesExcluded", "gpuPresence", "lastUnattendedRunAt",
	"lastUnattendedRunResult", "automaticUpdatesBeforeInstall",
}

// checkK1 checks one record against the K1 type rules (criterion 4).
func checkK1(t *testing.T, name string, rec Record) {
	t.Helper()
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("%s: marshal: %v", name, err)
	}
	checkK1JSON(t, name, raw)
}

func checkK1JSON(t *testing.T, name string, raw []byte) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("%s: unmarshal: %v", name, err)
	}
	for field, rule := range k1Table {
		v, ok := fields[field]
		if !ok {
			if rule.always {
				t.Errorf("%s: K1 field %s is missing", name, field)
			}
			continue
		}
		if string(v) == "null" {
			if !rule.nullable {
				t.Errorf("%s: K1 field %s is null, and K1 refuses null there", name, field)
			}
			continue
		}
		switch rule.kind {
		case "string":
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				t.Errorf("%s: K1 field %s = %s, want a string", name, field, v)
				continue
			}
			found := false
			for _, allowed := range rule.values {
				found = found || s == allowed
			}
			if !found {
				t.Errorf("%s: K1 field %s = %q, not one of %v", name, field, s, rule.values)
			}
		case "integer":
			var n json.Number
			dec := json.NewDecoder(bytes.NewReader(v))
			dec.UseNumber()
			if err := dec.Decode(&n); err != nil {
				t.Errorf("%s: K1 field %s = %s, want an integer", name, field, v)
				continue
			}
			if _, err := n.Int64(); err != nil {
				t.Errorf("%s: K1 field %s = %s, want an integer", name, field, v)
			}
		case "boolean":
			if string(v) != "true" && string(v) != "false" {
				t.Errorf("%s: K1 field %s = %s, want a boolean", name, field, v)
			}
		case "time":
			// The record's times are UTC, RFC 3339, whole seconds.
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				t.Errorf("%s: K1 field %s = %s, want a time string", name, field, v)
				continue
			}
			if tm, err := time.Parse(time.RFC3339, s); err != nil || !strings.HasSuffix(s, "Z") || tm.Nanosecond() != 0 {
				t.Errorf("%s: K1 field %s = %q, want a UTC RFC 3339 time in whole seconds", name, field, s)
			}
		}
	}
	// The two run fields are set together.
	if (string(fields["lastUnattendedRunAt"]) == "null") != (string(fields["lastUnattendedRunResult"]) == "null") {
		t.Errorf("%s: lastUnattendedRunAt = %s and lastUnattendedRunResult = %s, want both null or both set", name, fields["lastUnattendedRunAt"], fields["lastUnattendedRunResult"])
	}
}

// The K1 table copy names exactly the eight K1 fields plus the unit state.
func TestK1TableCoversEveryK1Field(t *testing.T) {
	want := append([]string{"automaticUpdateUnitState"}, k1Fields...)
	sort.Strings(want)
	got := make([]string, 0, len(k1Table))
	for f := range k1Table {
		got = append(got, f)
	}
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("k1Table = %v, want %v", got, want)
	}
}

// T7 on the golden records and on the named classifier rows.
func TestGoldenRecordsPassK1(t *testing.T) {
	for _, golden := range []string{"degraded_node_record.json", "lock_held_slow_pass_record.json", "runos_managed_node_record.json"} {
		raw, err := os.ReadFile("testdata/" + golden)
		if err != nil {
			t.Fatalf("read %s: %v", golden, err)
		}
		checkK1JSON(t, golden, raw)
	}
}

// T8. The enum has exactly four members, spelled as K1 spells them.
func TestUnitStateEnumHasFourMembers(t *testing.T) {
	got := []string{UnitStateMasked, UnitStateEnabledOutsideRunOS, UnitStateRunOSManaged, UnitStateUnknown}
	sort.Strings(got)
	want := []string{"enabled_outside_runos", "masked", "runos_managed", "unknown"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("states = %v, want %v", got, want)
	}
}

// T10. The capability is 1, because this agent applies the policy of
// contract K2 (uc/autosecurity), and every record carries it, also on a node
// where every read fails.
func TestCapabilityIsOneAndAlwaysSent(t *testing.T) {
	if AutoUpdateCapability != 1 {
		t.Errorf("AutoUpdateCapability = %d, want 1: this agent applies the K2 policy", AutoUpdateCapability)
	}
	failing := &fakeNode{
		unameErr:       errors.New("no uname"),
		dpkgKernelsErr: errors.New("no dpkg"),
		showholdErr:    errors.New("no apt-mark"),
		simulateErr:    errors.New("no apt-get"),
		aptConfigErr:   errors.New("no apt-config"),
		unitErr:        errors.New("no systemctl"),
	}
	for name, node := range map[string]*fakeNode{"captured": capturedNode(t), "failing": failing} {
		raw, err := json.Marshal(collect(t, node))
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if string(fields["autoUpdateCapability"]) != "1" {
			t.Errorf("%s: autoUpdateCapability = %s, want 1", name, fields["autoUpdateCapability"])
		}
		if string(fields["autoUpdatePolicyPresent"]) != "false" {
			t.Errorf("%s: autoUpdatePolicyPresent = %s, want false", name, fields["autoUpdatePolicyPresent"])
		}
		if string(fields["autoUpdatePolicyVersion"]) != "null" {
			t.Errorf("%s: autoUpdatePolicyVersion = %s, want null", name, fields["autoUpdatePolicyVersion"])
		}
	}
}

// T6. The golden record of a managed node pins the JSON shape. Since story
// 547 the node also carries the captured unattended-upgrades log and a state
// file from its install, so the golden pins every K1 field with a value.
func TestRunOSManagedNodeFixture(t *testing.T) {
	node := managedNode(t)
	node.files[pathUnattendedLog] = fixture(t, "unattended_upgrades.log")
	node.files[PathAutomaticUpdatesBeforeInstall] = beforeInstallFile(UnitStateEnabledOutsideRunOS)
	rec := collect(t, node)
	got, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got = append(got, '\n')
	const golden = "testdata/runos_managed_node_record.json"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatalf("write golden: %v", err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden: %v\ngot:\n%s", err, got)
	}
	if !bytes.Equal(bytes.TrimSpace(got), bytes.TrimSpace(want)) {
		t.Errorf("the managed-node record changed.\ngot:\n%s\nwant:\n%s", got, want)
	}
}
