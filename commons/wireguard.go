package commons

import (
	"fmt"
	"net"
	"os/exec"
	"regexp"
	"strings"
	"sync"

	"github.com/runos-official/nodeagent/roslog"
)

// wgKeepalive is the persistent-keepalive interval (seconds) applied to every
// WireGuard peer, matching the previous inline value.
const wgKeepalive = "5"

// wgListenPort is the WireGuard UDP port every peer endpoint listens on.
const wgListenPort = "51820"

// wgPubKeyRe matches a canonical WireGuard public key: standard base64 of a
// 32-byte key, which is always 43 base64 chars followed by a single '=' pad
// (44 chars total).
var wgPubKeyRe = regexp.MustCompile(`^[A-Za-z0-9+/]{43}=$`)

// validateWgPubKey returns an error if pubKey is not a canonical 44-char
// WireGuard base64 public key.
func validateWgPubKey(pubKey string) error {
	if !wgPubKeyRe.MatchString(pubKey) {
		return fmt.Errorf("invalid WireGuard public key %q", pubKey)
	}
	return nil
}

// validateIP returns an error if ip does not parse as an IP address.
func validateIP(ip string) error {
	if net.ParseIP(ip) == nil {
		return fmt.Errorf("invalid IP address %q", ip)
	}
	return nil
}

// WgSetPeerArgs validates the untrusted peer fields and returns the argument
// vector for `wg set wg0 peer ...`. Each value becomes a SEPARATE exec argument
// (no shell, no string interpolation), so peer fields can never be interpreted
// as shell metacharacters. pubKey must be a canonical WireGuard base64 key and
// allowedIP must parse as an IP address; anything else is rejected with an error.
//
// THE ENDPOINT IS OPTIONAL (goal 27, vpn-peer-protocol). An empty endpointIP means
// "identity only": the peer's key and allowed IP are configured and no endpoint is
// set at all.
//
// That is the whole point rather than a leniency. A node behind NAT with no inbound
// path has no endpoint anyone can dial, and requiring one meant such a peer was
// omitted from the peer set ENTIRELY, key included. The receiving node then had
// never heard of it, so it rejected that node's opening packet instead of
// authenticating it. Distributing the key with no endpoint inverts it: the NAT'd
// node dials out, the far side recognises the key, and WireGuard itself learns the
// endpoint from the authenticated traffic. The keepalive below is what then holds
// the NAT mapping open.
//
// An empty endpoint is therefore NOT a validation hole: a non-empty one is still
// checked exactly as before, so nothing untrusted reaches the command line either way.
func WgSetPeerArgs(pubKey, allowedIP, endpointIP string, extraAllowedIPs []string) ([]string, error) {
	if err := validateWgPubKey(pubKey); err != nil {
		return nil, err
	}
	if err := validateIP(allowedIP); err != nil {
		return nil, fmt.Errorf("invalid allowed-ips: %w", err)
	}
	// The extras are the pool addresses of the VMs the peer hosts (goal 27,
	// vm-group-range-routing), each a /32 beside the node's own. Validated exactly like the
	// primary: every field of a peer is untrusted input to a root exec.
	allowed := allowedIP + "/32"
	for _, extra := range extraAllowedIPs {
		if err := validateIP(extra); err != nil {
			return nil, fmt.Errorf("invalid extra allowed-ip: %w", err)
		}
		allowed += "," + extra + "/32"
	}

	args := []string{
		"set", "wg0",
		"peer", pubKey,
		"allowed-ips", allowed,
	}

	if endpointIP != "" {
		if err := validateIP(endpointIP); err != nil {
			return nil, fmt.Errorf("invalid endpoint: %w", err)
		}
		args = append(args, "endpoint", endpointIP+":"+wgListenPort)
	}

	return append(args, "persistent-keepalive", wgKeepalive), nil
}

// loggedWgPeers maps a peer's public key to the arguments that SetWgPeer last
// applied. It decides the log level only; every pass still runs wg.
var loggedWgPeers sync.Map

// SetWgPeer validates the peer fields and configures the WireGuard peer by
// invoking `wg` directly (no shell), so untrusted peer fields cannot be used
// for command injection. It returns an error if validation or the command
// fails.
func SetWgPeer(pubKey, allowedIP, endpointIP string, extraAllowedIPs []string) error {
	args, err := WgSetPeerArgs(pubKey, allowedIP, endpointIP, extraAllowedIPs)
	if err != nil {
		roslog.E("Rejecting invalid WireGuard peer", err, "pubKey", pubKey, "allowedIp", allowedIP, "endpointIp", endpointIP)
		return err
	}

	// The resync sets every peer on each pass, so an unchanged peer is no event.
	setting := strings.Join(args, " ")
	log := roslog.I
	if last, known := loggedWgPeers.Load(pubKey); known && last == setting {
		log = roslog.D
	}
	log("Setting WireGuard peer", "pubKey", pubKey, "allowedIp", allowedIP, "endpointIp", endpointIP, "extraAllowedIps", len(extraAllowedIPs))
	cmd := exec.Command("wg", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		loggedWgPeers.Delete(pubKey)
		roslog.E("wg set failed", err, "output", roslog.Mask(string(out)))
		return fmt.Errorf("wg set failed: %w (%s)", err, string(out))
	}
	loggedWgPeers.Store(pubKey, setting)
	return nil
}
