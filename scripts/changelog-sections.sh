#!/usr/bin/env bash
# Fail when a version section of the changelog has no text. The release of v1.4.0
# and of its candidates prints the section v1.4.0 only, so the text of a section
# v1.4.0-rc.1 below it does not count for v1.4.0.
#
# Usage: scripts/changelog-sections.sh CHANGELOG.md
set -euo pipefail

awk '
  function close_section() {
    if (version == "") return
    if (lines) printf "OK: %s, %d lines\n", version, lines
    else { printf "FAIL: no text for %s\n", version; failed = 1 }
  }
  /^## / {
    close_section()
    version = ""; lines = 0
    if ($2 ~ /^v[0-9]+\.[0-9]+\.[0-9]+/) { version = $2; sections++ }
    next
  }
  NF { lines++ }
  END {
    close_section()
    if (!sections) { print "FAIL: no version section"; failed = 1 }
    exit failed
  }
' "$1"
