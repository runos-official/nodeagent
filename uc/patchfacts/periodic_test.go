package patchfacts

import (
	"strings"
	"testing"
)

// periodicCase is one case of testdata/apt_periodic_cases.txt: the apt drop-ins,
// the real `apt-config dump APT::Periodic` output for them, and the decision
// that the lines of apt's own periodic script (apt.systemd.daily) took in dash.
type periodicCase struct {
	name     string
	dump     string
	enableOn bool
	installs bool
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
		case section == "apt.systemd.daily decision":
			switch line {
			case "enable=on":
				cur.enableOn = true
			case "install=yes":
				cur.installs = true
			}
		}
	}
	flush()
	return cases
}

// Finding 2116. For every measured case, the collector's reading of the apt
// periodic settings matches what apt's own periodic script did with the same
// configuration: the Enable key in any letter case, Enable compared as a
// number, and Unattended-Upgrade compared the way the script compares it.
func TestPeriodicWouldInstallMatchesAptsOwnScript(t *testing.T) {
	cases := periodicCases(t)
	if len(cases) < 34 {
		t.Fatalf("the fixture holds %d cases, want 34 or more", len(cases))
	}
	for _, name := range []string{"enable_lower_0", "enable_plus0", "uu_00", "uu_empty", "stock"} {
		if _, ok := cases[name]; !ok {
			t.Fatalf("the fixture has no case %s", name)
		}
	}
	// An Enable value of several words makes apt's script parse a test
	// expression. Those cases are undecidable on purpose: the state is then
	// unknown, so a wrong guess cannot read as managed or as set outside RunOS.
	wantUndecidable := map[string]bool{"enable_0_1": true, "enable_1_or_0": true}
	for name, c := range cases {
		outcome, why := decidePeriodic(parseAptConfig(c.dump))
		if outcome == periodicUndecidable {
			if !wantUndecidable[name] {
				t.Errorf("%s: undecidable (%s), but apt's script decided enable on=%v install=%v", name, why, c.enableOn, c.installs)
			}
			continue
		}
		if wantUndecidable[name] {
			t.Errorf("%s: decided %v, want undecidable", name, outcome)
		}
		want := c.enableOn && c.installs
		if got := outcome == periodicInstalls; got != want {
			t.Errorf("%s: installs = %v (%s), but apt's script decided enable on=%v install=%v",
				name, got, why, c.enableOn, c.installs)
		}
	}
}

// A value the package cannot decide reads unknown with its own reason, in both
// branches, and never runos_managed or enabled_outside_runos.
func TestUndecidablePeriodicSettingReadsUnknown(t *testing.T) {
	cases := periodicCases(t)
	dumps := map[string]string{
		"enable_1_or_0": cases["enable_1_or_0"].dump,
		"enable_0_1":    cases["enable_0_1"].dump,
		"enable glob":   "APT::Periodic \"\";\nAPT::Periodic::Unattended-Upgrade \"1\";\nAPT::Periodic::Enable \"?\";\n",
		"upgrade glob":  "APT::Periodic \"\";\nAPT::Periodic::Unattended-Upgrade \"*\";\n",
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

// The sign rule: dash takes one sign, never two.
func TestShellIntegerZero(t *testing.T) {
	for w, want := range map[string]bool{
		"0": true, "00": true, "+0": true, "-0": true, "000": true,
		"": false, "+": false, "-": false, "+-0": false, "--0": false, "1": false, "01": false, "0x0": false, "0d": false,
	} {
		if got := isShellIntegerZero(w); got != want {
			t.Errorf("isShellIntegerZero(%q) = %v, want %v", w, got, want)
		}
	}
}

// Finding 2116, both branches of the classifier, with real apt-config output.
func TestPeriodicOverridesInBothBranches(t *testing.T) {
	cases := periodicCases(t)

	for _, name := range []string{"enable_lower_0", "enable_plus0", "enable_upper_0", "periodic_lower_block"} {
		t.Run(name+": three valid files do not read runos_managed", func(t *testing.T) {
			node := managedNode(t)
			node.aptConfigOut = cases[name].dump
			wantUnknown(t, collect(t, node), "runos_policy_periodic_off", "APT::Periodic::Enable")
		})
		t.Run(name+": no RunOS file does not read enabled_outside_runos", func(t *testing.T) {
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

	// A legitimate node still passes: the stock settings, and values that
	// apt's script treats as installing although they look like a zero.
	for _, name := range []string{"stock", "enable_1", "enable_empty", "uu_00", "uu_always", "enable_lower_then_upper"} {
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
