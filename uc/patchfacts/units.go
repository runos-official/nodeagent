package patchfacts

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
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
// (decidePeriodic), for an allowlisted syntax only. A setting outside that
// syntax reads unknown, apt_periodic_unrecognized, in rules 3 and 4.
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
// THE RULE: the classifier decides "installs" or "off" only for a small
// allowlisted syntax, for which apt's script does the same thing with no
// upgrade stamp and with an upgrade stamp. Every other value is
// periodicUndecidable, and the state is then unknown. Copying dash value by
// value does not work: dash's `[ -eq ]` and arithmetic accept and refuse
// inputs in ways that differ between the first run and every later run (a
// value of "no" or "08" installs once, then aborts the script). Every rule
// below is a measured case of testdata/apt_periodic_cases.txt.
//
// Both keys match without regard to letter case, as apt-config does.
//
//   - Enable: absent means on. Otherwise it must be an optional sign and ASCII
//     digits, nothing else. All digits zero turns the script off.
//   - Unattended-Upgrade: absent, or "0", means the script installs nothing.
//     "always" installs. Otherwise it must be a decimal with no leading zero
//     and an optional s, m, h or d suffix (no suffix means days), of at most
//     maxPeriodicInterval. A longer interval installs too rarely to count.
func decidePeriodic(periodic map[string]string) (periodicOutcome, string) {
	if v, ok := lookupAptKey(periodic, aptKeyPeriodicEnable); ok {
		if !enableSyntax.MatchString(v) {
			return periodicUndecidable, fmt.Sprintf("%s is %q, which is not an optional sign and digits, so RunOS cannot tell what apt's periodic script does with it", aptKeyPeriodicEnable, v)
		}
		if strings.Trim(strings.TrimLeft(v, "+-"), "0") == "" {
			return periodicOff, fmt.Sprintf("%s is %q, which turns apt's periodic script off", aptKeyPeriodicEnable, v)
		}
	}

	v, ok := lookupAptKey(periodic, aptKeyPeriodicUnattendedUpgrade)
	switch {
	case !ok:
		return periodicOff, aptKeyPeriodicUnattendedUpgrade + " is not set, so apt's periodic script installs nothing"
	case v == "0":
		return periodicOff, fmt.Sprintf("%s is %q, so apt's periodic script installs nothing", aptKeyPeriodicUnattendedUpgrade, v)
	case v == "always":
		return periodicInstalls, ""
	}
	m := intervalSyntax.FindStringSubmatch(v)
	if m == nil {
		return periodicUndecidable, fmt.Sprintf("%s is %q, which is not \"0\", \"always\" or a whole number with an optional s, m, h or d, so RunOS cannot tell what apt's periodic script does with it", aptKeyPeriodicUnattendedUpgrade, v)
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	// Divide the bound, never multiply the value: nine digits of days
	// overflow a Duration.
	if err != nil || n > int64(maxPeriodicInterval/intervalUnit[m[2]]) {
		return periodicUndecidable, fmt.Sprintf("%s is %q, longer than %d days, so apt's periodic script installs too rarely to count", aptKeyPeriodicUnattendedUpgrade, v, int(maxPeriodicInterval/(24*time.Hour)))
	}
	return periodicInstalls, ""
}

// The allowlisted syntax of decidePeriodic.
var (
	enableSyntax   = regexp.MustCompile(`^[+-]?[0-9]+$`)
	intervalSyntax = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})([smhd]?)$`)
	intervalUnit   = map[string]time.Duration{"s": time.Second, "m": time.Minute, "h": time.Hour, "d": 24 * time.Hour, "": 24 * time.Hour}
)

// maxPeriodicInterval is the longest Unattended-Upgrade interval that counts as
// installing. A RunOS policy writes one day. A month is the longest gap after
// which a node still counts as receiving its security updates.
const maxPeriodicInterval = 31 * 24 * time.Hour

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
