// Package autosecurity applies and removes the RunOS automatic security policy
// on the node it runs on (contract K2). The node agent is the only writer of
// the three RunOS policy files; the patch facts classifier (uc/patchfacts)
// reads them.
//
// "On" stops the two timers and masks the five automatic package units, writes
// the three files, proves the merged apt configuration with apt-config, and
// then unmasks the units and enables the timers. "Off" masks the units first
// and then removes the files that carry a RunOS ownership line. Neither
// direction changes a file that Ubuntu owns, stops a running install, or
// touches a node whose automatic updates somebody enabled outside RunOS.
//
// "On" is also refused while the node install is not complete (uc/installstate,
// and a node with no Kubernetes install). "Off" is not.
//
// The instruction handler, the local command `runos maintenance
// auto-security`, the agent start check and `runos uninstall` all call this
// package and share one file lock.
package autosecurity
