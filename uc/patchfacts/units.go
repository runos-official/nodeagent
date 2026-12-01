package patchfacts

import (
	"fmt"
	"sort"
	"strings"
)

// unitState is one automatic package unit's state, as systemctl show reports
// it.
type unitState struct {
	id            string
	loadState     string
	unitFileState string
	activeState   string
}

// masked reports whether systemd will refuse to start this unit.
func (u unitState) masked() bool {
	return u.loadState == "masked" || u.unitFileState == "masked"
}

// couldRun reports whether this unit schedules work or is running now.
func (u unitState) couldRun() bool {
	if u.masked() {
		return false
	}
	switch u.unitFileState {
	case "enabled", "enabled-runtime":
		return true
	}
	return u.activeState == "active" || u.activeState == "activating"
}

// parseUnitState reads the key and value list of
// `systemctl show --property=Id,LoadState,UnitFileState,ActiveState <unit>`.
//
// The output is one Key=Value line per property, measured on two running Ubuntu
// 24.04 nodes. A masked unit reads LoadState=masked, UnitFileState=masked and
// ActiveState=inactive; a unit systemd acts on reads LoadState=loaded,
// UnitFileState=enabled and ActiveState=active.
func parseUnitState(out string) (unitState, error) {
	var st unitState
	var any bool
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		any = true
		switch key {
		case "Id":
			st.id = value
		case "LoadState":
			st.loadState = value
		case "UnitFileState":
			st.unitFileState = value
		case "ActiveState":
			st.activeState = value
		}
	}
	if !any || st.loadState == "" {
		return unitState{}, fmt.Errorf("the output carries no LoadState line")
	}
	return st, nil
}

// The reason codes of an unknown automatic update state. Each one starts the
// fieldErrors entry for automaticUpdateUnitState, followed by ": " and one
// sentence that names the path or the unit.
const (
	reasonPolicyUnreadable        = "runos_policy_unreadable"
	reasonPolicyUnmarked          = "runos_policy_unmarked"
	reasonPolicyIncomplete        = "runos_policy_incomplete"
	reasonPolicyModified          = "runos_policy_modified"
	reasonPolicyFormatUnsupported = "runos_policy_format_unsupported"
	reasonPolicyUnitsNotEnabled   = "runos_policy_units_not_enabled"
	reasonPolicyPeriodicOff       = "runos_policy_periodic_off"
	reasonUnitsInstallNothing     = "units_install_nothing"
	reasonPeriodicUnrecognized    = "apt_periodic_unrecognized"
)

// upgradeTimer is the unit that starts the automatic install. A RunOS managed
// node must have it enabled.
const upgradeTimer = "apt-daily-upgrade.timer"

// decideUnitState reduces the unit states, the apt periodic settings and the
// three RunOS policy files to one of the four states of contract K1. For an
// unknown result it also returns the reason: a reason code, ": ", and one
// sentence. A known result returns an empty reason.
//
// BOTH THE UNITS AND THE SETTINGS ARE NEEDED, and a measurement shows why. On
// both RunOS nodes read for objective 108, every automatic unit was masked
// while the apt periodic settings still carried Ubuntu's defaults,
// Update-Package-Lists "1" and Unattended-Upgrade "1". Reading only the
// settings would call such a node enabled outside RunOS, which is wrong:
// nothing runs. Reading only the units would call a node with an enabled timer
// and every periodic setting at zero enabled outside RunOS, which is also
// wrong: that node installs nothing.
//
// THE FILES DECIDE OWNERSHIP (header H2). Without them a node that RunOS
// enabled reads enabled outside RunOS, and RunOS then leaves it alone for good.
//
// The rules run in this order, and the first match wins:
//
//  1. Every unit masked: masked, whatever files exist.
//  2. A RunOS path that is unreadable, holds a file with no ownership line,
//     or is missing while another holds a file; a changed file; or a format
//     this agent does not know: unknown, with that reason.
//  3. Three valid files, no unit masked, the upgrade timer enabled, and
//     periodic settings that install: runos_managed. Three valid files and
//     any other unit or settings state: unknown, with that reason.
//  4. No file at any RunOS path, a unit that can run, and periodic settings
//     that install: enabled_outside_runos.
//  5. No file at any RunOS path, and rule 4 does not match: unknown.
//
// "Periodic settings that install" is what apt's own periodic script decides
// (decidePeriodic). A setting whose effect that script decides by shell
// parsing this package does not model reads unknown, apt_periodic_unrecognized,
// in rules 3 and 4.
//
// A file at a RunOS path with no ownership line is unknown and NEVER enabled
// outside RunOS, because that state locks RunOS out of the node.
// runos_managed comes from rule 3 alone.
func decideUnitState(states []unitState, periodic map[string]string, files []policyFile) (string, string) {
	if len(states) == 0 {
		return UnitStateUnknown, reasonUnitsInstallNothing + ": no automatic package unit was read"
	}

	allMasked := true
	anyCouldRun := false
	var maskedUnits []string
	timerEnabled := false
	for _, st := range states {
		if st.masked() {
			maskedUnits = append(maskedUnits, st.id)
		} else {
			allMasked = false
		}
		if st.couldRun() {
			anyCouldRun = true
		}
		if st.id == upgradeTimer && !st.masked() {
			switch st.unitFileState {
			case "enabled", "enabled-runtime":
				timerEnabled = true
			}
		}
	}
	if allMasked {
		return UnitStateMasked, ""
	}

	byKind := map[policyFileKind][]string{}
	for _, f := range files {
		byKind[f.kind] = append(byKind[f.kind], f.path)
	}
	existing := len(files) - len(byKind[policyAbsent])
	switch {
	case len(byKind[policyUnreadable]) > 0:
		var parts []string
		for _, f := range files {
			if f.kind == policyUnreadable {
				parts = append(parts, fmt.Sprintf("%s (%s)", f.path, f.detail))
			}
		}
		return UnitStateUnknown, reasonPolicyUnreadable + ": cannot read the RunOS policy file " + strings.Join(parts, "; ")
	case len(byKind[policyUnmarked]) > 0:
		return UnitStateUnknown, reasonPolicyUnmarked + ": a file at the RunOS policy path " + strings.Join(byKind[policyUnmarked], ", ") + " carries no RunOS ownership line"
	case existing > 0 && existing < len(files):
		return UnitStateUnknown, reasonPolicyIncomplete + ": the RunOS policy file " + strings.Join(byKind[policyAbsent], ", ") + " is missing while another RunOS policy file exists"
	case len(byKind[policyModified]) > 0:
		return UnitStateUnknown, reasonPolicyModified + ": the content of the RunOS policy file " + strings.Join(byKind[policyModified], ", ") + " does not match the digest in its ownership line"
	case len(byKind[policyUnsupported]) > 0:
		return UnitStateUnknown, reasonPolicyFormatUnsupported + fmt.Sprintf(": the RunOS policy file %s carries a format this agent does not know (it knows format %d)", strings.Join(byKind[policyUnsupported], ", "), PolicyFormat)
	case existing > 0:
		// Every RunOS policy file is valid.
		if len(maskedUnits) > 0 {
			return UnitStateUnknown, reasonPolicyUnitsNotEnabled + ": the RunOS policy files are in place, and the unit " + strings.Join(maskedUnits, ", ") + " is masked"
		}
		if !timerEnabled {
			return UnitStateUnknown, reasonPolicyUnitsNotEnabled + ": the RunOS policy files are in place, and the unit " + upgradeTimer + " is not enabled"
		}
		switch outcome, why := decidePeriodic(periodic); outcome {
		case periodicOff:
			return UnitStateUnknown, reasonPolicyPeriodicOff + ": the RunOS policy files are in place, and " + why
		case periodicUndecidable:
			return UnitStateUnknown, reasonPeriodicUnrecognized + ": " + why
		}
		return UnitStateRunOSManaged, ""
	}

	if anyCouldRun {
		switch outcome, why := decidePeriodic(periodic); outcome {
		case periodicInstalls:
			return UnitStateEnabledOutsideRunOS, ""
		case periodicUndecidable:
			return UnitStateUnknown, reasonPeriodicUnrecognized + ": " + why
		}
	}
	return UnitStateUnknown, reasonUnitsInstallNothing + ": no RunOS policy file exists, and no automatic package unit both runs and has periodic settings that install"
}

// periodicOutcome is what apt's periodic script does with the settings.
type periodicOutcome int

const (
	// periodicInstalls: the script runs unattended-upgrade.
	periodicInstalls periodicOutcome = iota
	// periodicOff: the script exits, or skips unattended-upgrade.
	periodicOff
	// periodicUndecidable: the outcome depends on shell parsing that this
	// package does not model. The state is then unknown, never a guess.
	periodicUndecidable
)

// decidePeriodic says what apt's periodic script, apt.systemd.daily, does with
// the settings of `apt-config dump APT::Periodic`. The second result names the
// setting and its value when the outcome is not periodicInstalls.
//
// The rules copy the script, not the apt documentation, and every rule is a
// measured case of testdata/apt_periodic_cases.txt. The script reads both values
// with `apt-config shell`, which finds a key without regard to letter case. It
// then expands each value UNQUOTED in dash, so the value is split into words:
//
//   - Enable: `[ $AutoAptEnable -eq 0 ]` exits the script. One word that is an
//     integer equal to zero (0, +0, -0, 00) turns it off. No word, or one word
//     that is not an integer, makes `[` fail, and the script goes on. Two or
//     more words make `[` parse an expression ("1 -o 0" turns it off), which
//     this package does not model: undecidable.
//   - Unattended-Upgrade: absent means the script's default, 0. Otherwise the
//     first word reaches check_stamp, which skips the install only for the
//     exact text "0". So "00", "+0", "0d" and an empty value install.
//
// A value with a glob character is undecidable, because the shell expands it
// against the script's working directory.
func decidePeriodic(periodic map[string]string) (periodicOutcome, string) {
	if v, ok := lookupAptKey(periodic, aptKeyPeriodicEnable); ok {
		words := shellWords(v)
		switch {
		case hasGlob(v):
			return periodicUndecidable, fmt.Sprintf("%s is %q, which the shell would expand as a file pattern", aptKeyPeriodicEnable, v)
		case len(words) > 1:
			return periodicUndecidable, fmt.Sprintf("%s is %q, and apt's periodic script would read several words as a test expression", aptKeyPeriodicEnable, v)
		case len(words) == 1 && isShellIntegerZero(words[0]):
			return periodicOff, fmt.Sprintf("%s is %q, which turns apt's periodic script off", aptKeyPeriodicEnable, v)
		}
	}

	v, ok := lookupAptKey(periodic, aptKeyPeriodicUnattendedUpgrade)
	if !ok {
		return periodicOff, aptKeyPeriodicUnattendedUpgrade + " is not set, so apt's periodic script installs nothing"
	}
	if hasGlob(v) {
		return periodicUndecidable, fmt.Sprintf("%s is %q, which the shell would expand as a file pattern", aptKeyPeriodicUnattendedUpgrade, v)
	}
	if words := shellWords(v); len(words) > 0 && words[0] == "0" {
		return periodicOff, fmt.Sprintf("%s is %q, so apt's periodic script installs nothing", aptKeyPeriodicUnattendedUpgrade, v)
	}
	return periodicInstalls, ""
}

// The two apt periodic keys that decide whether anything installs.
const (
	aptKeyPeriodicEnable            = "APT::Periodic::Enable"
	aptKeyPeriodicUnattendedUpgrade = "APT::Periodic::Unattended-Upgrade"
)

// lookupAptKey finds key the way apt does: without regard to letter case. apt
// merges two spellings of one key into one entry, and `apt-config dump` prints
// the spelling that came first, so at most one entry matches.
func lookupAptKey(values map[string]string, key string) (string, bool) {
	if v, ok := values[key]; ok {
		return v, true
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.EqualFold(k, key) {
			return values[k], true
		}
	}
	return "", false
}

// shellWords splits v the way dash splits an unquoted expansion with the
// default IFS: on spaces, tabs and newlines.
func shellWords(v string) []string {
	return strings.FieldsFunc(v, func(r rune) bool { return r == ' ' || r == '\t' || r == '\n' })
}

// hasGlob reports whether v holds a character that dash expands as a file
// pattern in an unquoted expansion.
func hasGlob(v string) bool {
	return strings.ContainsAny(v, "*?[")
}

// isShellIntegerZero reports whether dash's `[ w -eq 0 ]` is true: w is an
// optional sign and one or more digits, all of them zero.
func isShellIntegerZero(w string) bool {
	digits := strings.TrimLeft(w, "+-")
	if len(w)-len(digits) > 1 || digits == "" {
		return false
	}
	for _, r := range digits {
		if r != '0' {
			return false
		}
	}
	return true
}
