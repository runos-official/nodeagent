package autosecurity

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"github.com/runos-official/nodeagent/commons"
	"github.com/runos-official/nodeagent/uc/patchfacts"
)

// THE PATTERN FORM. unattended-upgrade matches each Package-Blacklist entry
// with Python re.match against the package name, which anchors at the start
// only. It also turns each entry into the apt pin "/^<entry>/". Read in
// /usr/bin/unattended-upgrade 2.9.1+nmu4ubuntu1 (is_pkgname_in_blacklist and
// pinning_from_regex_list). So:
//
//   - an entry carries NO leading "^": the pin adds one;
//   - an exact name ends with "$", or "runc" would also exclude "runcircos-gui";
//   - a prefix entry has no "$";
//   - an entry holds only [a-z0-9-] and a final "$", for which Python, POSIX
//     and Go regular expressions agree.

// extraPinnedPackages are the pinned packages outside the held table: the
// Kubernetes trio, which the table also holds, and the two packages that a
// Kubernetes upgrade or the etcd tooling depends on, which no permanent hold
// covers (contract K2).
var extraPinnedPackages = []string{"kubelet", "kubeadm", "kubectl", "runc", "etcd-client"}

// PinnedPackages are the packages that an automatic install never moves: every
// name of commons.HeldPackages, then each of extraPinnedPackages that the table
// does not already name. A new held row of commons.RunosPackages enters the
// policy with no edit here.
func PinnedPackages() []string {
	out := append([]string{}, commons.HeldPackages...)
	for _, n := range extraPinnedPackages {
		if !contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// KernelPatterns keep kernel packages out of automatic installs on a node that
// carries a GPU, or may carry one. A GPU driver module is built for one kernel,
// so a new kernel without its matching driver leaves the GPU unusable after the
// next reboot. linux-firmware is in the list because the NVIDIA GSP firmware
// ships in it. The meta packages (linux-generic, linux-virtual and the image
// and header metas) are named too, although the image prefix alone already
// stops them: unattended-upgrade refuses a change set that holds an excluded
// package.
var KernelPatterns = []string{
	"linux-image-",
	"linux-headers-",
	"linux-modules-",
	"linux-objects-",
	"linux-signatures-",
	"linux-firmware",
	"linux-generic",
	"linux-virtual",
	"linux-tools-",
	"linux-cloud-tools-",
}

// GPUDriverPatterns keep the GPU driver packages out of automatic installs on
// the same nodes. The kernel module packages of the NVIDIA driver also match
// KernelPatterns; they are named here so that this list alone covers the
// driver.
var GPUDriverPatterns = []string{
	"nvidia-",
	"libnvidia-",
	"linux-modules-nvidia-",
	"linux-objects-nvidia-",
	"linux-signatures-nvidia-",
	"xserver-xorg-video-nvidia-",
	"amdgpu-",
}

// securityOrigins are the only origins an automatic install takes: the Ubuntu
// security pocket and the two Ubuntu Pro (ESM) security pockets, in the form of
// the stock Ubuntu file. unattended-upgrade substitutes the variables.
var securityOrigins = []string{
	"${distro_id}:${distro_codename}-security",
	"${distro_id}ESMApps:${distro_codename}-apps-security",
	"${distro_id}ESM:${distro_codename}-infra-security",
}

// pinnedPatterns are the exact-name entries of PinnedPackages.
func pinnedPatterns() []string {
	var out []string
	for _, n := range PinnedPackages() {
		out = append(out, n+"$")
	}
	return out
}

// requiredPatterns are the entries the apt policy writes, and that the
// effective configuration must hold.
func requiredPatterns(excluded bool) []string {
	out := pinnedPatterns()
	if excluded {
		for _, p := range append(append([]string{}, KernelPatterns...), GPUDriverPatterns...) {
			if !contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}

// allPatterns is every entry the policy can write.
func allPatterns() []string { return requiredPatterns(true) }

// forcedDeclarationPrefix starts the third line of the apt policy file. The
// line keeps the last forceKernelExclusion value on the node, so the agent
// start check and the local command can keep it.
const forcedDeclarationPrefix = "// runos-policy kernel-exclusion-forced="

// forcedDeclaration is the third line of the apt policy file.
func forcedDeclaration(forced bool) string {
	return forcedDeclarationPrefix + strconv.FormatBool(forced)
}

// fileNote is the comment that every RunOS policy file carries after its
// declarations. apt reads "//" as a comment.
const fileNote = "// RunOS writes this file and removes it. Do not edit it: RunOS replaces it.\n"

// renderUnattendedBody is the apt policy file after its ownership line. The
// declaration and the exclusion list come from the same input, so the two
// cannot disagree.
func renderUnattendedBody(excluded, forced bool) string {
	var b strings.Builder
	b.WriteString(patchfacts.KernelExclusionDeclaration(excluded) + "\n")
	b.WriteString(forcedDeclaration(forced) + "\n")
	b.WriteString(fileNote)
	b.WriteString("// Automatic installs take security updates only, never reboot the node,\n")
	b.WriteString("// send no mail, and never move a package that RunOS pins.\n")
	// apt lists append. The Ubuntu file sets four origins first, so the list
	// is cleared before RunOS sets its own. The exclusion list is NOT cleared:
	// an exclusion of the node owner stays in force.
	b.WriteString("#clear Unattended-Upgrade::Allowed-Origins;\n")
	b.WriteString("#clear Unattended-Upgrade::Origins-Pattern;\n")
	b.WriteString("Unattended-Upgrade::Allowed-Origins {\n")
	for _, o := range securityOrigins {
		b.WriteString("\t\"" + o + "\";\n")
	}
	b.WriteString("};\n")
	b.WriteString("Unattended-Upgrade::Package-Blacklist {\n")
	for _, p := range requiredPatterns(excluded) {
		b.WriteString("\t\"" + p + "\";\n")
	}
	b.WriteString("};\n")
	b.WriteString("Unattended-Upgrade::Automatic-Reboot \"false\";\n")
	b.WriteString("Unattended-Upgrade::Mail \"\";\n")
	return b.String()
}

// periodicBody is the periodic file after its ownership line. The file sorts
// after the Ubuntu file 20auto-upgrades, so its values win over that file.
const periodicBody = fileNote +
	"APT::Periodic::Update-Package-Lists \"1\";\n" +
	"APT::Periodic::Unattended-Upgrade \"1\";\n"

// NeedrestartBody is the needrestart drop-in after its ownership line. It is
// the content that the measurement decided (docs/measurements/
// needrestart-unattended-upgrades.md, section 7.1), byte for byte; a test
// compares the two.
const NeedrestartBody = `# Managed by RunOS. Do not edit: RunOS rewrites this file.
# needrestart must not restart the services that RunOS runs on this node.
# A patched library reaches these services at the next node reboot or RunOS restart.
$nrconf{override_rc}{qr(^kubelet\.service$)} = 0;
$nrconf{override_rc}{qr(^containerd\.service$)} = 0;
$nrconf{override_rc}{qr(^haproxy\.service$)} = 0;
$nrconf{override_rc}{qr(^dnsmasq\.service$)} = 0;
$nrconf{override_rc}{qr(^wg-quick@.+\.service$)} = 0;
$nrconf{override_rc}{qr(^runos\.service$)} = 0;
`

// Render returns the three RunOS policy files, by path, each with its
// ownership line first. excluded keeps kernel and GPU driver packages out of
// automatic installs; forced is the forceKernelExclusion value that the file
// keeps.
func Render(excluded, forced bool) (map[string][]byte, error) {
	bodies := map[string]string{
		patchfacts.PathRunOSUnattendedUpgrades: renderUnattendedBody(excluded, forced),
		patchfacts.PathRunOSAutoUpgrades:       periodicBody,
		patchfacts.PathRunOSNeedrestart:        NeedrestartBody,
	}
	out := make(map[string][]byte, len(bodies))
	for path, body := range bodies {
		line, err := patchfacts.OwnershipLine(path, patchfacts.PolicyFormat, []byte(body))
		if err != nil {
			return nil, err
		}
		out[path] = append([]byte(line+"\n"), body...)
	}
	return out, nil
}

// storedForce reads the forced value from the third line of an apt policy
// file. Any other content reads false: a file RunOS did not write keeps no
// forced value.
func storedForce(file []byte) bool {
	lines := bytes.SplitN(file, []byte("\n"), 4)
	if len(lines) < 3 {
		return false
	}
	return string(lines[2]) == forcedDeclaration(true)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// describe joins a list for a reason sentence.
func describe(list []string) string {
	if len(list) == 0 {
		return "nothing"
	}
	return fmt.Sprintf("%q", list)
}
