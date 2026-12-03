// Package patchfacts collects the node patch facts record from the node it runs
// on: the running and installed kernels, whether a reboot is pending and which
// packages asked for it, how many security updates wait and which, how old the
// package metadata behind that count is, when the last package run succeeded,
// when the node booted, what state the automatic update units are in, which
// packages are held, whether the node carries a GPU, when the last automatic
// install ran and how it ended, and what the automatic update state was before
// the RunOS install.
//
// The package produces one record and returns it. It sends nothing and it
// schedules nothing: carriage and the slow-pass interval belong elsewhere.
//
// Every command the collector can run is a row of the table in commands.go, and
// the collector runs nothing that is not in that table. The automatic update
// state also rests on three RunOS policy files and their ownership line
// (policy.go); the collector only reads those files.
//
// A collection pass changes the node in two ways. Exactly one row of the table
// writes, the package metadata refresh, and that row runs only on a slow pass
// and only when no package manager lock is held. Every pass also keeps the
// state file of the onset of a pending reboot under /run/runos
// (rebootonset.go): it writes the file when the stored onset changes, creates
// the folder when it is missing, and removes the file when no reboot is
// pending. Every other row, and every other file access of a pass, leaves the
// node unchanged.
//
// The package writes one more file outside a collection pass: the state file of
// beforeinstall.go, which `runos install` writes once, before it changes the
// node. The collector only reads it.
package patchfacts
