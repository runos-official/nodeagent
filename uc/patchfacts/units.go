package patchfacts

import (
	"fmt"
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
		if !periodicWouldInstall(periodic) {
			return UnitStateUnknown, reasonPolicyPeriodicOff + ": the RunOS policy files are in place, and the effective APT::Periodic::Enable or APT::Periodic::Unattended-Upgrade setting installs nothing"
		}
		return UnitStateRunOSManaged, ""
	}

	if anyCouldRun && periodicWouldInstall(periodic) {
		return UnitStateEnabledOutsideRunOS, ""
	}
	return UnitStateUnknown, reasonUnitsInstallNothing + ": no RunOS policy file exists, and no automatic package unit both runs and has periodic settings that install"
}

// periodicWouldInstall reports whether the apt periodic settings would make the
// automatic units install a package.
//
// APT::Periodic::Enable is absent by default and absent means enabled, so only
// an explicit zero turns the whole mechanism off. APT::Periodic::Unattended-
// Upgrade is the setting that decides whether anything is installed, and it is
// zero or absent on a node that only refreshes its package lists.
func periodicWouldInstall(periodic map[string]string) bool {
	if v, ok := periodic["APT::Periodic::Enable"]; ok && isZeroSetting(v) {
		return false
	}
	v, ok := periodic["APT::Periodic::Unattended-Upgrade"]
	return ok && !isZeroSetting(v)
}

// isZeroSetting reports whether an apt periodic value turns its setting off.
// apt reads these as integers, where zero and an empty value mean off.
func isZeroSetting(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return true
	}
	for _, r := range v {
		if r != '0' {
			return false
		}
	}
	return true
}
