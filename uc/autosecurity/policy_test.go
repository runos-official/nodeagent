package autosecurity

import (
	"bufio"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/runos-official/nodeagent/commons"
	"github.com/runos-official/nodeagent/uc/patchfacts"
)

// builtPinnedList is the list that criterion 2 names, built first: every name
// of the agent held-package table, plus the Kubernetes trio, runc and
// etcd-client.
func builtPinnedList() []string {
	out := slices.Clone(commons.HeldPackages)
	for _, n := range []string{"kubelet", "kubeadm", "kubectl", "runc", "etcd-client"} {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// blacklist reads the Package-Blacklist block of a rendered apt policy file.
func blacklist(t *testing.T, file []byte) []string {
	t.Helper()
	return block(t, file, "Unattended-Upgrade::Package-Blacklist {")
}

func block(t *testing.T, file []byte, opener string) []string {
	t.Helper()
	var out []string
	in := false
	sc := bufio.NewScanner(strings.NewReader(string(file)))
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == opener:
			in = true
		case in && line == "};":
			return out
		case in:
			v := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(line), `"`), `";`)
			out = append(out, v)
		}
	}
	t.Fatalf("the file has no block %q", opener)
	return nil
}

// T6. The policy text.
func TestPolicyText(t *testing.T) {
	cases := []struct {
		name     string
		excluded bool
		forced   bool
	}{
		{"GPU absent", false, false},
		{"GPU present or unknown", true, false},
		{"forced", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files, err := Render(tc.excluded, tc.forced)
			if err != nil {
				t.Fatal(err)
			}
			if len(files) != 3 {
				t.Fatalf("Render gave %d files, want 3", len(files))
			}
			apt := files[patchfacts.PathRunOSUnattendedUpgrades]
			text := string(apt)

			for _, line := range []string{
				"#clear Unattended-Upgrade::Allowed-Origins;",
				"#clear Unattended-Upgrade::Origins-Pattern;",
				`Unattended-Upgrade::Automatic-Reboot "false";`,
				`Unattended-Upgrade::Mail "";`,
			} {
				if !slices.Contains(strings.Split(text, "\n"), line) {
					t.Errorf("the apt policy has no line %q", line)
				}
			}
			clearAt := strings.Index(text, "#clear Unattended-Upgrade::Allowed-Origins;")
			setAt := strings.Index(text, "Unattended-Upgrade::Allowed-Origins {")
			if clearAt < 0 || setAt < clearAt {
				t.Error("the origin list is not cleared before it is set")
			}
			origins := block(t, apt, "Unattended-Upgrade::Allowed-Origins {")
			wantOrigins := []string{
				"${distro_id}:${distro_codename}-security",
				"${distro_id}ESMApps:${distro_codename}-apps-security",
				"${distro_id}ESM:${distro_codename}-infra-security",
			}
			if !slices.Equal(origins, wantOrigins) {
				t.Errorf("origins = %v, want exactly %v", origins, wantOrigins)
			}
			if strings.Contains(text, "Origins-Pattern {") {
				t.Error("the apt policy sets an origin pattern")
			}
			if strings.Contains(text, "Package-Blacklist;") {
				t.Error("the apt policy clears the package exclusion list of the node owner")
			}

			got := blacklist(t, apt)
			for _, name := range builtPinnedList() {
				if !slices.Contains(got, name+"$") {
					t.Errorf("the exclusion list has no pattern for the pinned package %s", name)
				}
			}
			for _, p := range append(slices.Clone(KernelPatterns), GPUDriverPatterns...) {
				if has := slices.Contains(got, p); has != tc.excluded {
					t.Errorf("pattern %q present = %t, want %t", p, has, tc.excluded)
				}
			}

			lines := strings.Split(text, "\n")
			if decl, err := patchfacts.ParseKernelExclusionDeclaration(lines[1]); err != nil || decl != tc.excluded {
				t.Errorf("line 2 = %q (%v), want the declaration %t", lines[1], err, tc.excluded)
			}
			if lines[2] != forcedDeclaration(tc.forced) {
				t.Errorf("line 3 = %q, want %q", lines[2], forcedDeclaration(tc.forced))
			}
			if storedForce(apt) != tc.forced {
				t.Errorf("storedForce = %t, want %t", storedForce(apt), tc.forced)
			}

			periodic := string(files[patchfacts.PathRunOSAutoUpgrades])
			for _, line := range []string{`APT::Periodic::Update-Package-Lists "1";`, `APT::Periodic::Unattended-Upgrade "1";`} {
				if !strings.Contains(periodic, line+"\n") {
					t.Errorf("the periodic file has no line %q", line)
				}
			}
		})
	}
}

// T6, the built list: the pinned list holds every held name plus the five
// named packages, and nothing else.
func TestPinnedPackagesAreTheBuiltList(t *testing.T) {
	if !slices.Equal(PinnedPackages(), builtPinnedList()) {
		t.Errorf("PinnedPackages = %v, want %v", PinnedPackages(), builtPinnedList())
	}
}

// T7. Each rendered file passes the classifier as valid, three rendered files
// with enabled units read runos_managed, and the declarations read back.
func TestRenderedFilesReadAsManaged(t *testing.T) {
	for _, excluded := range []bool{false, true} {
		f := newManagedNode(t, excluded, excluded)
		r := f.node().read()
		if r.State != patchfacts.UnitStateRunOSManaged {
			t.Fatalf("excluded=%t: state = %q (%s), want runos_managed", excluded, r.State, r.Reason)
		}
		for _, file := range r.Files {
			if file.Kind != patchfacts.PolicyFileValid {
				t.Errorf("%s reads %s, want valid", file.Path, file.Kind)
			}
		}
		if r.KernelPackagesExcluded == nil || *r.KernelPackagesExcluded != excluded {
			t.Errorf("excluded=%t: kernelPackagesExcluded = %v", excluded, r.KernelPackagesExcluded)
		}
		if r.PolicyVersion == nil || *r.PolicyVersion != patchfacts.PolicyFormat {
			t.Errorf("policy version = %v, want %d", r.PolicyVersion, patchfacts.PolicyFormat)
		}
	}
}

// T8. The needrestart body equals the fenced block of the measurement
// document, section 7.1.
func TestNeedrestartBodyEqualsMeasurement(t *testing.T) {
	doc, err := os.ReadFile("../../docs/measurements/needrestart-unattended-upgrades.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(doc)
	section := strings.Index(text, "### 7.1 Drop-in content")
	if section < 0 {
		t.Fatal("the measurement document has no section 7.1")
	}
	rest := text[section:]
	start := strings.Index(rest, "```perl\n")
	if start < 0 {
		t.Fatal("section 7.1 has no perl block")
	}
	rest = rest[start+len("```perl\n"):]
	end := strings.Index(rest, "```")
	want := rest[:end]
	if NeedrestartBody != want {
		t.Errorf("NeedrestartBody differs from the measured drop-in.\ngot:\n%s\nwant:\n%s", NeedrestartBody, want)
	}
	files, err := Render(false, false)
	if err != nil {
		t.Fatal(err)
	}
	nr := string(files[patchfacts.PathRunOSNeedrestart])
	first, body, _ := strings.Cut(nr, "\n")
	if !strings.HasPrefix(first, "# runos-managed automatic-security-updates format=1 sha256=") {
		t.Errorf("the needrestart file starts with %q, want the ownership line", first)
	}
	if body != want {
		t.Errorf("the needrestart file body is not the measured drop-in")
	}
	for _, forbidden := range []string{"$nrconf{restart}", "$nrconf{ui}", "$nrconf{override_rc} ="} {
		if strings.Contains(body, forbidden) {
			t.Errorf("the drop-in sets %s, which turns the Ubuntu mode off or drops the stock exclusions", forbidden)
		}
	}
}

// reMatch is the match rule of unattended-upgrade: Python re.match, anchored
// at the start only. The patterns hold only letters, digits, "-" and a final
// "$", for which Go and Python regular expressions agree.
func reMatch(pattern, name string) bool {
	return regexp.MustCompile("^(?:" + pattern + ")").MatchString(name)
}

// T9. The anchors under the match rule of the unattended-upgrade program, with
// package names from the Ubuntu 24.04 archive index of a lab node.
func TestPatternAnchors(t *testing.T) {
	safe := regexp.MustCompile(`^[a-z0-9][a-z0-9-]*\$?$`)
	for _, p := range allPatterns() {
		if !safe.MatchString(p) {
			t.Errorf("pattern %q holds a character outside [a-z0-9-] and a final $", p)
		}
		if strings.HasPrefix(p, "^") {
			t.Errorf("pattern %q starts with ^: unattended-upgrade adds its own", p)
		}
	}
	for _, name := range PinnedPackages() {
		p := name + "$"
		if !reMatch(p, name) {
			t.Errorf("%q does not match %s", p, name)
		}
		for _, longer := range []string{name + "-foo", name + "circos-gui", name + "-base"} {
			if reMatch(p, longer) {
				t.Errorf("%q matches the longer name %s", p, longer)
			}
		}
	}

	names, err := os.ReadFile("testdata/archive_package_names.txt")
	if err != nil {
		t.Fatal(err)
	}
	excludedByKernelOrGPU := func(name string) bool {
		for _, p := range append(slices.Clone(KernelPatterns), GPUDriverPatterns...) {
			if reMatch(p, name) {
				return true
			}
		}
		return false
	}
	want := map[string]bool{
		"nvidia-driver-510":                        true,
		"libnvidia-compute-460":                    true,
		"linux-modules-nvidia-550-generic":         true,
		"linux-objects-nvidia-550-6.11.0-1014-aws": true,
		"linux-signatures-nvidia-6.8.0-1005-oem":   true,
		"xserver-xorg-video-nvidia-510":            true,
		"linux-image-6.8.0-100-generic":            true,
		"linux-headers-generic":                    true,
		"linux-modules-extra-6.8.0-100-generic":    true,
		"linux-generic":                            true,
		"linux-generic-6.11":                       true,
		"linux-virtual":                            true,
		"linux-image-virtual":                      true,
		"linux-firmware":                           true,
		"linux-firmware-amd-graphics":              true,
		"linux-tools-6.11.0-1016-nvidia":           true,
		"linux-cloud-tools-6.11.0-17-generic":      true,
		"linux-libc-dev":                           false,
		"containerd":                               false,
		"runc":                                     false,
		"dnsmasq-base":                             false,
		"haproxy":                                  false,
	}
	seen := map[string]bool{}
	for _, name := range strings.Fields(string(names)) {
		seen[name] = true
		if w, ok := want[name]; ok && excludedByKernelOrGPU(name) != w {
			t.Errorf("%s excluded by the kernel and GPU patterns = %t, want %t", name, !w, w)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("the archive capture has no package %s", name)
		}
	}
}

// T10. The effective configuration check.
func TestCheckEffective(t *testing.T) {
	captured, err := os.ReadFile("testdata/apt_config_dump_two_patterns.txt")
	if err != nil {
		t.Fatal(err)
	}
	stock, err := os.ReadFile("testdata/apt_config_dump_stock.txt")
	if err != nil {
		t.Fatal(err)
	}
	// complete adds the rest of the required patterns to the captured dump,
	// in the dump form of apt-config.
	complete := func(dump string, excluded bool) string {
		var add []string
		for _, p := range requiredPatterns(excluded) {
			if p == "kubelet$" || p == "kubeadm$" {
				continue
			}
			add = append(add, `Unattended-Upgrade::Package-Blacklist:: "`+p+`";`)
		}
		anchor := `Unattended-Upgrade::Package-Blacklist:: "kubeadm$";`
		return strings.Replace(dump, anchor, anchor+"\n"+strings.Join(add, "\n"), 1)
	}
	good := complete(string(captured), true)
	if err := CheckEffective(good, true); err != nil {
		t.Fatalf("the captured dump of a correct node fails: %v", err)
	}
	if err := CheckEffective(complete(string(captured), false), false); err != nil {
		t.Fatalf("the captured dump with no kernel exclusion fails: %v", err)
	}

	bad := []struct {
		name    string
		dump    string
		exclude bool
		setting string
	}{
		{"the stock node", string(stock), false, "Unattended-Upgrade::Allowed-Origins"},
		{"one extra origin", strings.Replace(good, `Unattended-Upgrade::DevRelease`, `Unattended-Upgrade::Allowed-Origins:: "${distro_id}:${distro_codename}-updates";`+"\n"+`Unattended-Upgrade::DevRelease`, 1), true, "Unattended-Upgrade::Allowed-Origins"},
		{"an origin pattern", strings.Replace(good, `Unattended-Upgrade::DevRelease "auto";`, `Unattended-Upgrade::DevRelease "auto";`+"\n"+`Unattended-Upgrade::Origins-Pattern:: "origin=*";`, 1), true, "Unattended-Upgrade::Origins-Pattern"},
		{"the periodic install at 0", strings.Replace(good, `APT::Periodic::Unattended-Upgrade "1";`, `APT::Periodic::Unattended-Upgrade "0";`, 1), true, "APT::Periodic::Unattended-Upgrade"},
		{"the list refresh at 0", strings.Replace(good, `APT::Periodic::Update-Package-Lists "1";`, `APT::Periodic::Update-Package-Lists "0";`, 1), true, "APT::Periodic::Update-Package-Lists"},
		{"the periodic script off", good + `APT::Periodic::Enable "0";` + "\n", true, "APT::Periodic::Enable"},
		{"a missing exclusion", strings.Replace(good, `Unattended-Upgrade::Package-Blacklist:: "kubeadm$";`+"\n", "", 1), true, "Unattended-Upgrade::Package-Blacklist"},
		{"a missing kernel exclusion", complete(string(captured), false), true, "Unattended-Upgrade::Package-Blacklist"},
		{"an automatic reboot", strings.Replace(good, `Unattended-Upgrade::Automatic-Reboot "false";`, `Unattended-Upgrade::Automatic-Reboot "true";`, 1), true, "Unattended-Upgrade::Automatic-Reboot"},
		{"mail", strings.Replace(good, `Unattended-Upgrade::Mail "";`, `Unattended-Upgrade::Mail "root";`, 1), true, "Unattended-Upgrade::Mail"},
		{"an empty dump", "", true, "Unattended-Upgrade::Allowed-Origins"},
		// Findings 2169 and 2177: apt reads every direct child of a list key,
		// named or indexed, as a list item.
		{"a named origin child", good + `Unattended-Upgrade::Allowed-Origins::updates "${distro_id}:${distro_codename}-updates";` + "\n", true, "Unattended-Upgrade::Allowed-Origins"},
		{"an indexed origin pattern child", good + `Unattended-Upgrade::Origins-Pattern "";` + "\n" + `Unattended-Upgrade::Origins-Pattern::0 "origin=Ubuntu,archive=noble-updates";` + "\n", true, "Unattended-Upgrade::Origins-Pattern"},
		{"a named origin pattern child", good + `Unattended-Upgrade::Origins-Pattern::custom "origin=Ubuntu,archive=noble-updates";` + "\n", true, "Unattended-Upgrade::Origins-Pattern"},
		{"a child below a named origin child", good + `Unattended-Upgrade::Allowed-Origins::x "";` + "\n" + `Unattended-Upgrade::Allowed-Origins::x::y "deep";` + "\n", true, "Unattended-Upgrade::Allowed-Origins"},
		// A scalar on an origin key is not read by unattended-upgrade 2.9.1
		// (measured), and the check refuses it anyway: RunOS never writes one.
		{"a scalar origin", strings.Replace(good, `Unattended-Upgrade::Allowed-Origins "";`, `Unattended-Upgrade::Allowed-Origins "${distro_id}:${distro_codename}-updates";`, 1), true, "Unattended-Upgrade::Allowed-Origins"},
		{"a scalar origin pattern", good + `Unattended-Upgrade::Origins-Pattern "origin=Ubuntu,archive=noble-updates";` + "\n", true, "Unattended-Upgrade::Origins-Pattern"},
	}
	// Legitimate forms still pass: an extra exclusion of the node owner as a
	// named child, a required pattern that arrives as a named child, and a
	// scalar on the exclusion list, which apt's list reader ignores.
	for name, dump := range map[string]string{
		"an owner exclusion as a named child": good + `Unattended-Upgrade::Package-Blacklist::mine "mypackage$";` + "\n",
		"a required pattern as a named child": strings.Replace(good, `Unattended-Upgrade::Package-Blacklist:: "kubeadm$";`, `Unattended-Upgrade::Package-Blacklist::k "kubeadm$";`, 1),
		"a scalar on the exclusion list":      strings.Replace(good, `Unattended-Upgrade::Package-Blacklist "";`, `Unattended-Upgrade::Package-Blacklist "foo";`, 1),
		"the origin keys in another case":     strings.ReplaceAll(good, "Allowed-Origins", "allowed-origins"),
	} {
		if err := CheckEffective(dump, true); err != nil {
			t.Errorf("%s: the check refused a legitimate configuration: %v", name, err)
		}
	}

	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckEffective(tc.dump, tc.exclude)
			if err == nil {
				t.Fatal("the check passed")
			}
			if !strings.Contains(err.Error(), tc.setting) {
				t.Errorf("error %q does not name %s", err, tc.setting)
			}
		})
	}
}

// Findings 2169 and 2177: the list that the check reads equals the list that
// unattended-upgrade reads (python-apt apt_pkg.config.value_list), on real
// apt-config dumps of every list form, captured on a lab node with
// unattended-upgrades 2.9.1+nmu4ubuntu1 and python3-apt 2.7.7ubuntu5.3.
func TestListsMatchAptValueList(t *testing.T) {
	raw, err := os.ReadFile("testdata/apt_config_list_forms.txt")
	if err != nil {
		t.Fatal(err)
	}
	sections := strings.Split(string(raw), "===== ")[1:]
	if len(sections) < 7 {
		t.Fatalf("the capture has %d sections, want 7", len(sections))
	}
	for _, sec := range sections {
		name, body, _ := strings.Cut(sec, "\n")
		var dump []string
		want := map[string][]string{}
		for _, line := range strings.Split(body, "\n") {
			if rest, ok := strings.CutPrefix(line, "#value_list "); ok {
				key, list, _ := strings.Cut(rest, " ")
				var v []string
				if err := json.Unmarshal([]byte(list), &v); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				want[key] = v
				continue
			}
			dump = append(dump, line)
		}
		d := parseAptDump(strings.Join(dump, "\n"))
		for key, w := range want {
			got := d.list(key)
			if len(got) == 0 && len(w) == 0 {
				continue
			}
			if !slices.Equal(got, w) {
				t.Errorf("%s: list(%s) = %q, apt value_list = %q", name, key, got, w)
			}
		}
	}
}
