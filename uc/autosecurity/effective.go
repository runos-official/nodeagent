package autosecurity

import (
	"fmt"
	"sort"
	"strings"
)

// The settings the effective configuration check reads.
const (
	keyAllowedOrigins = "Unattended-Upgrade::Allowed-Origins"
	keyOriginsPattern = "Unattended-Upgrade::Origins-Pattern"
	keyBlacklist      = "Unattended-Upgrade::Package-Blacklist"
	keyReboot         = "Unattended-Upgrade::Automatic-Reboot"
	keyMail           = "Unattended-Upgrade::Mail"
	keyUpdateLists    = "APT::Periodic::Update-Package-Lists"
	keyUnattended     = "APT::Periodic::Unattended-Upgrade"
	keyEnable         = "APT::Periodic::Enable"
)

// aptFalse are the values that apt's FindB reads as false.
var aptFalse = map[string]bool{"false": true, "no": true, "off": true, "0": true, "without": true, "disable": true}

// aptDump is the output of `apt-config dump`: one line per configuration
// node, `Key "value";`, in tree order. Keys match without regard to letter
// case, as apt matches them.
type aptDump struct {
	keys   []string // lower-case keys, in dump order
	values []string
}

func parseAptDump(out string) aptDump {
	var d aptDump
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSuffix(strings.TrimSpace(raw), ";")
		key, value, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = value[1 : len(value)-1]
		}
		d.keys = append(d.keys, strings.ToLower(key))
		d.values = append(d.values, value)
	}
	return d
}

// scalar is the value of the node key itself.
func (d aptDump) scalar(key string) (string, bool) {
	k := strings.ToLower(key)
	for i, dk := range d.keys {
		if dk == k {
			return d.values[i], true
		}
	}
	return "", false
}

// list is what unattended-upgrade reads for a list key: python-apt
// apt_pkg.config.value_list, which returns the value of EVERY direct child
// of the key, anonymous (`Key:: "v"`), named (`Key::name "v"`) or indexed
// (`Key::0 "v"`), also the empty value of a child that has children of its
// own. It ignores a value on the key itself. Measured on a lab node with
// python3-apt 2.7.7ubuntu5.3; TestListsMatchAptValueList holds the captures
// (findings 2169 and 2177).
func (d aptDump) list(key string) []string {
	prefix := strings.ToLower(key) + "::"
	var out []string
	for i, dk := range d.keys {
		tag, ok := strings.CutPrefix(dk, prefix)
		if !ok || strings.Contains(tag, "::") {
			continue
		}
		out = append(out, d.values[i])
	}
	return out
}

// CheckEffective checks the merged apt configuration that apt-config prints
// against the RunOS policy. It returns an error that names the first setting
// that differs. A later apt file of the node owner can override a RunOS
// setting, and only the merged configuration shows that.
func CheckEffective(dump string, excluded bool) error {
	d := parseAptDump(dump)

	origins := d.list(keyAllowedOrigins)
	if !sameSet(origins, securityOrigins) {
		return fmt.Errorf("%s holds %s, want exactly the three security origins %s", keyAllowedOrigins, describe(origins), describe(securityOrigins))
	}
	if p := d.list(keyOriginsPattern); len(p) > 0 {
		return fmt.Errorf("%s holds %s, want it empty", keyOriginsPattern, describe(p))
	}
	// unattended-upgrade 2.9.1 ignores a value on the list key itself, and
	// RunOS never writes one. Another reader may not ignore it, so a
	// non-empty value on either origin key fails the check.
	for _, k := range []string{keyAllowedOrigins, keyOriginsPattern} {
		if v, _ := d.scalar(k); v != "" {
			return fmt.Errorf("%s carries the value %q on the key itself, want none", k, v)
		}
	}
	have := d.list(keyBlacklist)
	var missing []string
	for _, p := range requiredPatterns(excluded) {
		if !contains(have, p) {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s lacks %s", keyBlacklist, describe(missing))
	}
	if v, ok := d.scalar(keyReboot); !ok || !aptFalse[strings.ToLower(v)] {
		return fmt.Errorf("%s is %q, want \"false\"", keyReboot, v)
	}
	if v, ok := d.scalar(keyMail); ok && v != "" {
		return fmt.Errorf("%s is %q, want it empty", keyMail, v)
	}
	for _, k := range []string{keyUpdateLists, keyUnattended} {
		if v, _ := d.scalar(k); v != "1" {
			return fmt.Errorf("%s is %q, want \"1\"", k, v)
		}
	}
	if v, ok := d.scalar(keyEnable); ok && v != "1" {
		return fmt.Errorf("%s is %q, want it unset or \"1\"", keyEnable, v)
	}
	return nil
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := append([]string{}, a...), append([]string{}, b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}
