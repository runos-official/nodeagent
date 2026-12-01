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

// aptDump is the output of `apt-config dump`: one scalar per key, and one list
// per key whose items print as `Key:: "value";`. Keys match without regard
// to letter case, as apt matches them.
type aptDump struct {
	scalars map[string]string
	lists   map[string][]string
}

func parseAptDump(out string) aptDump {
	d := aptDump{scalars: map[string]string{}, lists: map[string][]string{}}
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
		if item, isList := strings.CutSuffix(key, "::"); isList {
			k := strings.ToLower(item)
			d.lists[k] = append(d.lists[k], value)
			continue
		}
		d.scalars[strings.ToLower(key)] = value
	}
	return d
}

func (d aptDump) scalar(key string) (string, bool) {
	v, ok := d.scalars[strings.ToLower(key)]
	return v, ok
}

func (d aptDump) list(key string) []string { return d.lists[strings.ToLower(key)] }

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
