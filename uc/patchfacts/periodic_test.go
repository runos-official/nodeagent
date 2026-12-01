package patchfacts

import (
	"strings"
	"testing"
)

// periodicCase is one case of testdata/apt_periodic_cases.txt: the apt drop-ins,
// the real `apt-config dump APT::Periodic` output for them, and what the lines
// of apt's own periodic script (apt.systemd.daily) did in dash, once with no
// upgrade stamp and once with an upgrade stamp 30 days old.
type periodicCase struct {
	name string
	dump string
	// installsNoStamp and installsWithStamp are true when the script reached
	// unattended-upgrade. A script that exited on Enable, skipped the install
	// or aborted in check_stamp did not.
	installsNoStamp   bool
	installsWithStamp bool
}

func periodicCases(t *testing.T) map[string]periodicCase {
	t.Helper()
	cases := map[string]periodicCase{}
	var cur *periodicCase
	section := ""
	flush := func() {
		if cur != nil {
			cases[cur.name] = *cur
		}
	}
	for _, line := range strings.Split(fixture(t, "apt_periodic_cases.txt"), "\n") {
		switch {
		case strings.HasPrefix(line, "=== case: "):
			flush()
			cur = &periodicCase{name: strings.TrimPrefix(line, "=== case: ")}
			section = ""
		case strings.HasPrefix(line, "--- "):
			section = strings.TrimPrefix(line, "--- ")
		case cur == nil:
		case section == "apt-config dump APT::Periodic":
			cur.dump += line + "\n"
		case section == "decision with no upgrade stamp" && line == "install=yes":
			cur.installsNoStamp = true
		case section == "decision with an upgrade stamp 30 days old" && line == "install=yes":
			cur.installsWithStamp = true
		}
	}
	flush()
	return cases
}

// periodicMustDecide are the measured cases that the classifier must decide,
// so that the allowlist does not refuse a legitimate setting: the stock
// settings, the usual ways to switch the script off, and the usual intervals.
var periodicMustDecide = []string{
	"stock", "enable_1", "enable_08", "enable_huge", "enable_lower_then_upper",
	"enable_0", "enable_00", "enable_plus0", "enable_minus0", "enable_lower_0", "enable_upper_0",
	"periodic_block_0", "periodic_lower_block",
	"uu_0", "uu_lower_0", "uu_absent",
	"uu_1d", "uu_7", "uu_12h", "uu_30m", "uu_3600s", "uu_0s", "uu_0d", "uu_always",
}

// periodicMustBeUnrecognized are the measured cases outside the allowlist that
// the classifier must not decide. Findings 2116 and 2118 named the first five.
var periodicMustBeUnrecognized = []string{
	"enable_cr0", "enable_ff0", "enable_vt0", "uu_no", "uu_08",
	"enable_0cr", "uu_1w", "uu_huge", "uu_big", "enable_0_1", "enable_1_or_0",
}

// Findings 2116 and 2118: the rule. The classifier decides "installs" or "off"
// only when apt's own script does the same thing with no upgrade stamp AND
// with an upgrade stamp, and it decides only for the allowlisted syntax. Every
// other value is apt_periodic_unrecognized.
func TestPeriodicDecisionAgreesWithAptInBothStampStates(t *testing.T) {
	cases := periodicCases(t)
	if len(cases) < 50 {
		t.Fatalf("the fixture holds %d cases, want 50 or more", len(cases))
	}
	for _, name := range append(append([]string{}, periodicMustDecide...), periodicMustBeUnrecognized...) {
		if _, ok := cases[name]; !ok {
			t.Fatalf("the fixture has no case %s", name)
		}
	}

	for name, c := range cases {
		outcome, why := decidePeriodic(parseAptConfig(c.dump))
		switch outcome {
		case periodicInstalls:
			if !c.installsNoStamp || !c.installsWithStamp {
				t.Errorf("%s: decided installs, but apt's script installed with no stamp=%v and with a stamp=%v",
					name, c.installsNoStamp, c.installsWithStamp)
			}
		case periodicOff:
			if c.installsNoStamp || c.installsWithStamp {
				t.Errorf("%s: decided off (%s), but apt's script installed with no stamp=%v and with a stamp=%v",
					name, why, c.installsNoStamp, c.installsWithStamp)
			}
		case periodicUndecidable:
			if !strings.Contains(why, "APT::Periodic::") {
				t.Errorf("%s: the reason %q names no setting", name, why)
			}
		}
	}
	for _, name := range periodicMustDecide {
		if outcome, why := decidePeriodic(parseAptConfig(cases[name].dump)); outcome == periodicUndecidable {
			t.Errorf("%s: a legitimate setting reads unrecognized: %s", name, why)
		}
	}
	for _, name := range periodicMustBeUnrecognized {
		if outcome, _ := decidePeriodic(parseAptConfig(cases[name].dump)); outcome != periodicUndecidable {
			t.Errorf("%s: decided %v, want unrecognized", name, outcome)
		}
	}
}

// Findings 2116 and 2118, both branches of the classifier, with real
// apt-config output.
func TestPeriodicOverridesInBothBranches(t *testing.T) {
	cases := periodicCases(t)

	for _, name := range []string{"enable_lower_0", "enable_plus0", "enable_upper_0", "periodic_lower_block"} {
		t.Run(name+": three valid files read periodic_off", func(t *testing.T) {
			node := managedNode(t)
			node.aptConfigOut = cases[name].dump
			wantUnknown(t, collect(t, node), "runos_policy_periodic_off", "APT::Periodic::Enable")
		})
		t.Run(name+": no RunOS file reads units_install_nothing", func(t *testing.T) {
			node := capturedNode(t)
			node.unitOut = enabledUnits()
			node.aptConfigOut = cases[name].dump
			wantUnknown(t, collect(t, node), "units_install_nothing", "")
		})
	}

	t.Run("an Unattended-Upgrade of 0 in lower case is off", func(t *testing.T) {
		node := managedNode(t)
		node.aptConfigOut = cases["uu_lower_0"].dump
		wantUnknown(t, collect(t, node), "runos_policy_periodic_off", "APT::Periodic::Unattended-Upgrade")
	})

	for _, name := range periodicMustBeUnrecognized {
		t.Run(name+": three valid files read unrecognized", func(t *testing.T) {
			node := managedNode(t)
			node.aptConfigOut = cases[name].dump
			wantUnknown(t, collect(t, node), "apt_periodic_unrecognized", "APT::Periodic::")
		})
		t.Run(name+": no RunOS file reads unrecognized", func(t *testing.T) {
			node := capturedNode(t)
			node.unitOut = enabledUnits()
			node.aptConfigOut = cases[name].dump
			wantUnknown(t, collect(t, node), "apt_periodic_unrecognized", "APT::Periodic::")
		})
	}

	// Positive controls: a node whose apt installs with and without a stamp
	// still reads managed, and outside RunOS without the files.
	for _, name := range []string{"stock", "enable_1", "enable_08", "enable_huge", "enable_lower_then_upper", "uu_1d", "uu_7", "uu_12h", "uu_always"} {
		t.Run(name+": a node whose apt installs reads runos_managed", func(t *testing.T) {
			node := managedNode(t)
			node.aptConfigOut = cases[name].dump
			wantState(t, collect(t, node), UnitStateRunOSManaged)
		})
		t.Run(name+": the same settings with no RunOS file read enabled_outside_runos", func(t *testing.T) {
			node := capturedNode(t)
			node.unitOut = enabledUnits()
			node.aptConfigOut = cases[name].dump
			wantState(t, collect(t, node), UnitStateEnabledOutsideRunOS)
		})
	}
}

// Glob characters are outside the allowlist in both keys.
func TestGlobPeriodicSettingReadsUnknown(t *testing.T) {
	dumps := map[string]string{
		"enable glob":  "APT::Periodic \"\";\nAPT::Periodic::Unattended-Upgrade \"1\";\nAPT::Periodic::Enable \"?\";\n",
		"upgrade glob": "APT::Periodic \"\";\nAPT::Periodic::Unattended-Upgrade \"*\";\n",
	}
	for name, dump := range dumps {
		t.Run(name+" with RunOS files", func(t *testing.T) {
			node := managedNode(t)
			node.aptConfigOut = dump
			wantUnknown(t, collect(t, node), "apt_periodic_unrecognized", "APT::Periodic::")
		})
		t.Run(name+" with no RunOS file", func(t *testing.T) {
			node := capturedNode(t)
			node.unitOut = enabledUnits()
			node.aptConfigOut = dump
			wantUnknown(t, collect(t, node), "apt_periodic_unrecognized", "APT::Periodic::")
		})
	}
}

// The allowlist at its edges, including the 31-day interval bound.
func TestPeriodicAllowlistEdges(t *testing.T) {
	enable := map[string]periodicOutcome{
		"0": periodicOff, "00": periodicOff, "+0": periodicOff, "-0": periodicOff,
		"1": periodicInstalls, "+1": periodicInstalls, "08": periodicInstalls, "99999999999999999999": periodicInstalls,
		"": periodicUndecidable, " 0": periodicUndecidable, "0 ": periodicUndecidable, "\r0": periodicUndecidable,
		"+-0": periodicUndecidable, "--0": periodicUndecidable, "+": periodicUndecidable, "0x0": periodicUndecidable,
		"no": periodicUndecidable, "０": periodicUndecidable,
	}
	for v, want := range enable {
		dump := "APT::Periodic::Unattended-Upgrade \"1\";\nAPT::Periodic::Enable \"" + v + "\";\n"
		if got, why := decidePeriodic(parseAptConfig(dump)); got != want {
			t.Errorf("Enable %q: %v (%s), want %v", v, got, why, want)
		}
	}

	interval := map[string]periodicOutcome{
		"0": periodicOff, "always": periodicInstalls,
		"1": periodicInstalls, "31": periodicInstalls, "31d": periodicInstalls, "744h": periodicInstalls,
		"44640m": periodicInstalls, "2678400s": periodicInstalls, "0s": periodicInstalls, "0d": periodicInstalls,
		"32": periodicUndecidable, "745h": periodicUndecidable, "44641m": periodicUndecidable, "2678401s": periodicUndecidable,
		"00": periodicUndecidable, "08": periodicUndecidable, "+1": periodicUndecidable, "-1": periodicUndecidable,
		"1w": periodicUndecidable, "1D": periodicUndecidable, "": periodicUndecidable, " 1": periodicUndecidable,
		"1 ": periodicUndecidable, "no": periodicUndecidable, "Always": periodicUndecidable, "99999999999999999999": periodicUndecidable,
	}
	for v, want := range interval {
		dump := "APT::Periodic::Unattended-Upgrade \"" + v + "\";\n"
		if got, why := decidePeriodic(parseAptConfig(dump)); got != want {
			t.Errorf("Unattended-Upgrade %q: %v (%s), want %v", v, got, why, want)
		}
	}
	if got, _ := decidePeriodic(parseAptConfig("APT::Periodic::Update-Package-Lists \"1\";\n")); got != periodicOff {
		t.Errorf("an absent Unattended-Upgrade: %v, want off", got)
	}
}
