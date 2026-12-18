#!/usr/bin/env bash
#
# RunOS node agent release runbook: deterministic, fail-fast, automation-friendly.
#
# Usage:
#   scripts/release.sh v0.24.0          # full release
#   scripts/release.sh v0.24.0 --check  # run every gate, stop before tag/push (no side effects)
#   scripts/release.sh "" --check       # baseline: the code gates on HEAD, no version needed
#   make release RELEASE_VERSION=v0.24.0
#
# The node agent ships as RAW binaries via GitHub Releases (the on-node installer
# does `curl -o /usr/local/bin/runos <url>` directly). A release IS the deploy of
# the artifact; rolling the live fleet is gated downstream (foreman advertises
# NODE_AGENT_VERSION; conductor pins per cluster). This script publishes the
# artifact, it does NOT roll the fleet.
#
# What it does, in order (any failure aborts before the tag is created):
#   1. Preflight   - tools present, VERSION well-formed, tag not already taken,
#                    CHANGELOG has a matching section, dev clean & synced,
#                    deployed fast-forwardable, sensitivity scan (PUBLIC repo:
#                    fail closed on secret-shaped content in the deploy payload).
#   2. Code gates  - leak and scannability gates (PUBLIC repo), formatting,
#                    go build ./..., go vet ./..., go test ./...
#   3. Deploy      - tag the dev commit and push the tag + dev. The record
#                    branches are not touched until step 6.
#   4. CI watch    - wait for the Release workflow run for this tag to succeed.
#   5. Attest      - download a published binary and verify its build-provenance
#                    attestation is bound to release.yml @ refs/tags/<VERSION>.
#   6. Record      - only after a successful deploy, through
#                    scripts/record-release.sh: a candidate fast-forwards the
#                    `deployed` branch to the shipped commit. A FINAL
#                    fast-forwards `deployed` and then `main`, the prod record, to
#                    the commit its tag names. Fast-forward only: a diverged
#                    branch is refused and nothing is forced.
#
# Branch model: dev = local development; deployed = the last commit that was
# tagged, candidate or final (advanced by this script on success); main = the
# prod record, moved only by a final, to the final's commit. A final also needs
# main to be an ancestor of dev, which the preflight checks before any tag exists.
#
# A tag containing "-" (e.g. v0.24.0-rc.1) publishes a HIDDEN release candidate:
# a GitHub prerelease, pinnable by exact version, excluded from "Latest release".
# Advertising/pinning an RC is downstream (foreman advertise_version
# NODE_AGENT_VERSION; per-cluster pin via conductor), not this script.
#
set -euo pipefail

# ---- constants -------------------------------------------------------------
INTEGRATION_BRANCH="${RUNOS_RELEASE_INTEGRATION_BRANCH-dev}"
RECORD_REQUEST="${RUNOS_RELEASE_RECORD_BRANCH:-}"
DEPLOYED_BRANCH="deployed"   # fast-forwarded to the shipped commit after a successful deploy
PROD_BRANCH="main"           # the prod record: a final fast-forwards it, a candidate never does
RELEASE_WORKFLOW="release.yml"
ATTEST_ASSET="nodeagent-linux-amd64"  # representative raw binary for the attestation check
CI_POLL_SECONDS=10
CI_MAX_WAIT_SECONDS=900

# ---- output helpers --------------------------------------------------------
GREEN='\033[0;32m'; BLUE='\033[0;34m'; RED='\033[0;31m'; YELLOW='\033[0;33m'; GRAY='\033[0;90m'; NC='\033[0m'
step() { printf "${BLUE}==>${NC} %s\n" "$1"; }
ok()   { printf "${GREEN} ok${NC} %s\n" "$1"; }
warn() { printf "${YELLOW}  !${NC} %s\n" "$1"; }
die()  { printf "${RED}FAIL${NC} %s\n" "$1" >&2; exit 1; }

# ---- args ------------------------------------------------------------------
VERSION="${1:-}"
CHECK_ONLY="false"
[[ "${2:-}" == "--check" || "${1:-}" == "--check" ]] && CHECK_ONLY="true"
[[ "$VERSION" == "--check" ]] && VERSION=""

# Baseline mode: an empty version with --check. It runs the code gates on HEAD
# and skips every version-bound check, printing each one it skips. An empty
# version without --check is still a usage error, and a non-empty version is
# always checked in full.
BASELINE="false"
[[ -z "$VERSION" && "$CHECK_ONLY" == "true" ]] && BASELINE="true"
skip() { printf "${GRAY}  - skipped: %s (no version: baseline code gates only)${NC}\n" "$1"; }

[[ -n "$VERSION" || "$BASELINE" == "true" ]] || die "usage: scripts/release.sh vX.Y.Z [--check]"
if [[ "$BASELINE" != "true" ]]; then
  [[ "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || \
    die "VERSION must look like v0.24.0 or v0.24.0-rc.1 (got '$VERSION')"
fi

# An objective candidate uses a separate source and record. Only Foreman's
# check step may name that pair. Manual releases keep their dev defaults.
SCOPED_RC="false"
if [[ "$BASELINE" == "true" ]]; then
  :  # baseline mode: the branch pair is not used, the gates run on HEAD
elif [[ "$INTEGRATION_BRANCH" != dev || "$RECORD_REQUEST" == deployed-rc/* ]]; then
  [[ "$CHECK_ONLY" == "true" && "$VERSION" =~ -rc\.[0-9]+$ ]] || \
    die "an objective branch is only allowed for an RC in --check mode"
  [[ "$INTEGRATION_BRANCH" =~ ^fm/obj-([1-9][0-9]*)-[a-z0-9-]+$ ]] || \
    die "name a valid objective branch for the scoped release gate"
  [[ "$RECORD_REQUEST" == "deployed-rc/obj-${BASH_REMATCH[1]}" ]] || \
    die "an objective branch requires its matching record branch"
  DEPLOYED_BRANCH="$RECORD_REQUEST"
  SCOPED_RC="true"
elif [[ -n "$RECORD_REQUEST" && "$RECORD_REQUEST" != "$DEPLOYED_BRANCH" && "$RECORD_REQUEST" != "$PROD_BRANCH" ]]; then
  die "the release record must be deployed, main, or the matching objective record"
elif [[ "$RECORD_REQUEST" == "$PROD_BRANCH" && "$VERSION" == *-* ]]; then
  die "a release candidate cannot record on $PROD_BRANCH"
fi

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

# =============================================================================
# 1. Preflight
# =============================================================================
if [[ "$BASELINE" == "true" ]]; then
  # Baseline mode: no version, so no version-bound check. Only what the code
  # gates need: the tools, a git repository, and a clean tree that is exactly
  # the commit under test. The gates run on HEAD. Nothing is fetched and
  # nothing is checked out, so a baseline run cannot change a ref.
  step "Preflight (baseline: no version, code gates only)"
  for tool in git go python3; do
    command -v "$tool" >/dev/null 2>&1 || die "required tool not found: $tool"
  done
  git rev-parse --git-dir >/dev/null 2>&1 || die "not inside a git repository"
  [[ -z "$(git status --porcelain)" ]] || die "working tree is dirty; commit or stash first"
  GATE_REF="HEAD"
  ok "baseline: code gates run on $(git rev-parse HEAD)"
  skip "version format"
  skip "objective branch and record pair rules"
  skip "record branch rules (deployed or main, no candidate on main)"
  skip "scoped release starts on the requested objective branch"
  printf "${GRAY}    ignored: RUNOS_RELEASE_INTEGRATION_BRANCH='%s' RUNOS_RELEASE_RECORD_BRANCH='%s'${NC}\n" \
    "${RUNOS_RELEASE_INTEGRATION_BRANCH-}" "$RECORD_REQUEST"
  skip "gh tool, login and repo name"
  skip "tag not taken locally"
  skip "tag not taken on origin"
  skip "CHANGELOG version section"
  skip "integration branch in sync with origin"
  skip "local deployed branch in sync with origin"
  skip "deployed record fast-forward ancestry"
  skip "prod (main) ancestry for a final"
  # Base of the payload for the sensitivity scan, from local refs only.
  if git rev-parse -q --verify "refs/heads/$DEPLOYED_BRANCH" >/dev/null; then
    PAYLOAD_BASE="refs/heads/$DEPLOYED_BRANCH"
  elif git rev-parse -q --verify "refs/remotes/origin/$DEPLOYED_BRANCH" >/dev/null; then
    PAYLOAD_BASE="refs/remotes/origin/$DEPLOYED_BRANCH"
  elif PAYLOAD_BASE="$(git describe --tags --abbrev=0 HEAD 2>/dev/null)"; then
    :
  else
    PAYLOAD_BASE="$(git rev-list --max-parents=0 HEAD | tail -1)"
  fi
else
  step "Preflight ($VERSION)"
  for tool in git go gh; do
    command -v "$tool" >/dev/null 2>&1 || die "required tool not found: $tool"
  done
  if [[ "$SCOPED_RC" == "true" && "$(git symbolic-ref --quiet --short HEAD)" != "$INTEGRATION_BRANCH" ]]; then
    die "start the scoped release gate on the requested objective branch"
  fi
  gh auth status >/dev/null 2>&1 || die "gh is not authenticated (run: gh auth login)"

  git rev-parse --git-dir >/dev/null 2>&1 || die "not inside a git repository"
  NWO="$(gh repo view --json nameWithOwner -q .nameWithOwner)"
  ok "repo $NWO"

  # Tag must not already exist (locally or on the remote).
  git fetch --quiet --tags origin
  if git rev-parse -q --verify "refs/tags/$VERSION" >/dev/null; then
    die "tag $VERSION already exists locally"
  fi
  if git ls-remote --exit-code --tags origin "refs/tags/$VERSION" >/dev/null 2>&1; then
    die "tag $VERSION already exists on origin"
  fi

  # CHANGELOG must carry a section for this version. An -rc.N (or any
  # prerelease) tag maps to its BASE version's section: dev RCs and the final
  # prod release of the same vX.Y.Z share one set of notes, so we strip the
  # prerelease suffix before looking it up (v1.8.2-rc.3 -> v1.8.2).
  CHANGELOG_VERSION="${VERSION%%-*}"
  grep -qE "^## ${CHANGELOG_VERSION//./\\.}([[:space:]]|$)" CHANGELOG.md || \
    die "CHANGELOG.md has no '## $CHANGELOG_VERSION' section (add release notes first)"
  ok "CHANGELOG has a $CHANGELOG_VERSION section"

  # Working tree must be clean.
  [[ -z "$(git status --porcelain)" ]] || die "working tree is dirty; commit or stash first"

  # The gate source must exist and match origin. A candidate leaves main alone.
  git fetch --quiet origin "$INTEGRATION_BRANCH"
  git rev-parse -q --verify "refs/heads/$INTEGRATION_BRANCH" >/dev/null || die "missing local branch: $INTEGRATION_BRANCH"
  [[ "$(git rev-parse "$INTEGRATION_BRANCH")" == "$(git rev-parse "origin/$INTEGRATION_BRANCH")" ]] || \
    die "$INTEGRATION_BRANCH is not in sync with origin/$INTEGRATION_BRANCH (push or pull first)"

  # Check the same record that the release step advances. A scoped record can
  # exist on origin even when this pooled checkout has never fetched it.
  DEPLOYED_REF=""
  if [[ "$SCOPED_RC" == "true" ]]; then
    record_status=0
    git ls-remote --exit-code origin "refs/heads/$DEPLOYED_BRANCH" >/dev/null 2>&1 || record_status=$?
    case "$record_status" in
      0)
        DEPLOYED_REF="refs/remotes/origin/$DEPLOYED_BRANCH"
        git fetch --quiet origin "+refs/heads/$DEPLOYED_BRANCH:$DEPLOYED_REF" || \
          die "cannot fetch the objective release record from origin"
        ;;
      2) ;;
      *) die "cannot query origin for the objective release record" ;;
    esac
  elif git rev-parse -q --verify "refs/heads/$DEPLOYED_BRANCH" >/dev/null; then
    DEPLOYED_REF="refs/heads/$DEPLOYED_BRANCH"
    git fetch --quiet origin "$DEPLOYED_BRANCH" || true
    if git rev-parse -q --verify "origin/$DEPLOYED_BRANCH" >/dev/null; then
      [[ "$(git rev-parse "$DEPLOYED_BRANCH")" == "$(git rev-parse "origin/$DEPLOYED_BRANCH")" ]] || \
        die "$DEPLOYED_BRANCH is not in sync with origin/$DEPLOYED_BRANCH"
    fi
  fi
  if [[ -n "$DEPLOYED_REF" ]]; then
    git merge-base --is-ancestor "$DEPLOYED_REF" "$INTEGRATION_BRANCH" || \
      die "$DEPLOYED_BRANCH cannot fast-forward to $INTEGRATION_BRANCH (histories diverged); reconcile manually"
    ok "$INTEGRATION_BRANCH clean & synced; $DEPLOYED_BRANCH is fast-forwardable"
  else
    ok "$INTEGRATION_BRANCH clean & synced; $DEPLOYED_BRANCH will be created on first deploy"
  fi

  # A final fast-forwards main, so main must already be an ancestor of dev. Refusing
  # here, before the tag, leaves no tag and no release behind when main has diverged.
  if [[ "$VERSION" != *-* ]]; then
    git fetch --quiet origin "+refs/heads/$PROD_BRANCH:refs/remotes/origin/$PROD_BRANCH" || \
      die "cannot fetch $PROD_BRANCH from origin; a final fast-forwards it"
    git merge-base --is-ancestor "origin/$PROD_BRANCH" "$INTEGRATION_BRANCH" || \
      die "origin/$PROD_BRANCH is not an ancestor of $INTEGRATION_BRANCH, so $VERSION could not fast-forward it. Merge $PROD_BRANCH into $INTEGRATION_BRANCH first."
    ok "$PROD_BRANCH is an ancestor of $INTEGRATION_BRANCH: $VERSION can fast-forward it"
  fi

  # Base for the deploy payload = last shipped point: the `deployed` branch if it
  # exists, else the most recent tag, else dev's root. Used by the sensitivity scan.
  if [[ -n "$DEPLOYED_REF" ]]; then
    PAYLOAD_BASE="$DEPLOYED_REF"
  elif PAYLOAD_BASE="$(git describe --tags --abbrev=0 "$INTEGRATION_BRANCH" 2>/dev/null)"; then
    :
  else
    PAYLOAD_BASE="$(git rev-list --max-parents=0 "$INTEGRATION_BRANCH" | tail -1)"
  fi
  GATE_REF="$INTEGRATION_BRANCH"
fi

# ---- Sensitivity scan: this is a PUBLIC repo ------------------------------
# Deterministic, fail-closed floor over the exact payload being deployed (every
# added line since the last shipped point, PAYLOAD_BASE..dev). High-precision
# secret patterns only, so it does not false-positive on commit SHAs, pinned
# action SHAs, or the public OIDC identity URL. Internal identifiers (lab
# machine names, account ids, IP address literals) are covered by the leak gate
# in section 2, which reads the whole tree. Everything else that needs judgment
# (org and customer names, context-dependent leaks) is the skill's reasoning
# audit, NOT this gate.
step "Sensitivity scan (public repo, ${PAYLOAD_BASE}..${GATE_REF})"
ADDED_LINES="$(git diff "$PAYLOAD_BASE..$GATE_REF" -- . | grep '^+' | grep -v '^+++' || true)"
# The quoted-assignment branch below matches `key: "value"`. A value that is a
# bare SCREAMING_SNAKE identifier (an env var NAME) or a run of lowercase words
# joined by hyphens (a test placeholder) cannot be a credential, so it is
# filtered out here exactly as scripts/leakcheck.py 1.0.1 filters it. Without
# that filter this floor fires on leakcheck.py's OWN comment, which documents
# the two shapes as literal examples. The provider token prefixes, the cloud key
# id and the PEM header are NEVER filtered: the filter reads the
# quoted-assignment branch alone.
read -r -d '' PLACEHOLDER_FILTER <<'PYFILTER' || true
import re, sys

CREDENTIAL = re.compile(
    r"(gh[pousr]_[A-Za-z0-9]{20,})"
    r"|(github_pat_[A-Za-z0-9_]{20,})"
    r"|(runos_pat_[A-Za-z0-9]{6,}\.[A-Za-z0-9]{20,})"
    r"|(xox[baprs]-[A-Za-z0-9-]{10,})"
    r"|(AKIA[0-9A-Z]{16})"
    r"|(-----BEGIN [A-Z ]*PRIVATE KEY-----)"
    r"|((api[_-]?key|secret|password|passwd|token|bearer)[\"' ]*[:=][\"' ]*[\"'][A-Za-z0-9/+_.=-]{16,}[\"'])",
    re.IGNORECASE,
)
QUOTED_VALUE = re.compile(r"[\"']([A-Za-z0-9/+_.=-]{16,})[\"']\s*$")
NOT_A_SECRET_VALUE = re.compile(r"^(?:[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+|[a-z]+(?:-[a-z]+)+)$")

for number, line in enumerate(sys.stdin, 1):
    for match in CREDENTIAL.finditer(line):
        value = QUOTED_VALUE.search(match.group(0))
        if value and NOT_A_SECRET_VALUE.match(value.group(1)):
            continue
        sys.stdout.write("%d:%s" % (number, line if line.endswith("\n") else line + "\n"))
        break
PYFILTER
SECRET_HITS="$(printf '%s\n' "$ADDED_LINES" | python3 -c "$PLACEHOLDER_FILTER" || true)"
if [[ -n "$SECRET_HITS" ]]; then
  warn "secret-shaped content in the deploy payload ($PAYLOAD_BASE..$GATE_REF):"
  printf '%s\n' "$SECRET_HITS" | head -20 >&2
  die "sensitivity scan failed (public repo): remove the above before releasing (or, if a confirmed false positive, narrow it in scripts/release.sh)"
fi
ok "no secret-shaped content in release payload"

# =============================================================================
# 2. Code gates (run against the source tree that will be released)
# =============================================================================
if [[ "$BASELINE" != "true" ]]; then
  ORIGINAL_BRANCH="$(git rev-parse --abbrev-ref HEAD)"
  git checkout --quiet "$INTEGRATION_BRANCH"
fi

# ---- Leak gate: internal identifiers (PUBLIC repo) -------------------------
# The floor above covers CREDENTIAL shapes in the payload diff. This gate covers
# the other half of the rule, INTERNAL IDENTIFIERS (lab machine names, account
# ids, IP address literals), and it reads the WHOLE TRACKED TREE, not the diff,
# because a public repo publishes the tree and not just the newest commits.
#
# It is a ratchet, not a blanket ban: findings already recorded in
# scripts/leakcheck.baseline pass, anything NEW fails. That is deliberate. A
# blanket ban on a repo that already carries published violations would block
# every commit and get the gate switched off within a day.
#
# This gate CANNOT be skipped. The pre-commit hook in .githooks/ runs the same
# checker over the staged diff and CAN be skipped with --no-verify, which is why
# this one exists.
step "Leak gate (public repo, whole tree)"
command -v python3 >/dev/null 2>&1 || die "python3 is required for the leak gate"
if ! LEAK_OUTPUT="$(python3 "$REPO_ROOT/scripts/leakcheck.py" 2>&1)"; then
  printf '%s\n' "$LEAK_OUTPUT" >&2
  die "leak gate failed (public repo): remove the identifiers above before releasing. Do not hand-edit scripts/leakcheck.baseline."
fi
ok "$(printf '%s' "$LEAK_OUTPUT" | tail -1)"

# ---- Scannability gate: leakcheck must be able to READ every tracked file ---
# The gate above only fully reads UTF-8 text. Up to checker 1.1.0 it SKIPPED
# anything else in silence. From 1.2.0 it recovers printable runs from the raw
# bytes, which is best effort and not a scan: measured on 1.2.0, a token in a
# UTF-32 file and a token broken up by NUL bytes both passed it with exit 0.
#
# So a tracked file leakcheck cannot read is a hole in the gate above, and this
# turns it into a hard failure. A file that has to stay unreadable is declared
# in ALLOWED in scripts/unscannable_check.py, with a reason, by somebody who
# has read it. This gate CANNOT be skipped either.
step "Scannability gate (leakcheck must be able to read every tracked file)"
if ! SCAN_OUTPUT="$(python3 "$REPO_ROOT/scripts/unscannable_check.py" 2>&1)"; then
  printf '%s\n' "$SCAN_OUTPUT" >&2
  die "scannability gate failed (public repo): leakcheck cannot read the files above, so it did not really scan them."
fi
ok "$(printf '%s' "$SCAN_OUTPUT" | tail -1)"

step "Formatting"
gofmt_output="$(gofmt -l .)" && { [ -z "$gofmt_output" ] || { printf '%s\n' "$gofmt_output"; false; }; } || die "gofmt failed: fix the errors or files above"
ok "gofmt"

step "Build"
go build ./... || die "go build failed"
ok "go build"

step "Vet"
go vet ./... || die "go vet failed"
ok "go vet"

step "Test"
go test ./... || die "go test failed"
ok "go test"

if [[ "$BASELINE" == "true" ]]; then
  printf "${GREEN}All code gates passed${NC} on %s. Baseline mode: version-bound checks skipped, no tag and no push.\n" "$(git rev-parse HEAD)"
  exit 0
fi

if [[ "$CHECK_ONLY" == "true" ]]; then
  git checkout --quiet "$ORIGINAL_BRANCH"
  printf "${GREEN}All gates passed.${NC} --check mode: stopping before tag/push.\n"
  exit 0
fi

# =============================================================================
# 3. Deploy: tag the dev commit and push (the record moves in step 6)
# =============================================================================
step "Deploy: tag $VERSION on $INTEGRATION_BRANCH"
git checkout --quiet "$INTEGRATION_BRANCH"
RELEASE_SHA="$(git rev-parse --short HEAD)"
git tag "$VERSION"
git push --quiet origin "$INTEGRATION_BRANCH"
git push --quiet origin "$VERSION"
ok "tagged $VERSION at $RELEASE_SHA, pushed $INTEGRATION_BRANCH + tag (the record moves in step 6)"

# =============================================================================
# 4. Watch the Release workflow run for this tag
# =============================================================================
step "Waiting for Release workflow run for $VERSION"
RUN_ID=""
waited=0
while [[ -z "$RUN_ID" && $waited -lt 60 ]]; do
  RUN_ID="$(gh run list --workflow="$RELEASE_WORKFLOW" --limit 15 \
    --json databaseId,headBranch,event \
    -q "[.[] | select(.headBranch==\"$VERSION\" and .event==\"push\")][0].databaseId" 2>/dev/null || true)"
  [[ -n "$RUN_ID" ]] && break
  sleep "$CI_POLL_SECONDS"; waited=$((waited + CI_POLL_SECONDS))
done
[[ -n "$RUN_ID" ]] || die "could not find a Release run for $VERSION (check: gh run list --workflow=$RELEASE_WORKFLOW)"
ok "run $RUN_ID"

if ! gh run watch "$RUN_ID" --exit-status >/dev/null 2>&1; then
  die "Release workflow run $RUN_ID failed (inspect: gh run view $RUN_ID --log-failed)"
fi
ok "Release workflow succeeded"

# =============================================================================
# 5. Verify build-provenance attestation on a published binary
# =============================================================================
step "Verifying attestation on $ATTEST_ASSET"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
gh release download "$VERSION" --repo "$NWO" --pattern "$ATTEST_ASSET" --dir "$TMP" --clobber \
  || die "could not download $ATTEST_ASSET from release $VERSION"

EXPECTED_SAN="https://github.com/$NWO/.github/workflows/$RELEASE_WORKFLOW@refs/tags/$VERSION"
ACTUAL_SAN="$(gh attestation verify "$TMP/$ATTEST_ASSET" --repo "$NWO" --format json 2>/dev/null \
  | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d[0]["verificationResult"]["signature"]["certificate"].get("subjectAlternativeName",""))' 2>/dev/null || true)"

[[ -n "$ACTUAL_SAN" ]] || die "attestation verification returned no signer identity"
[[ "$ACTUAL_SAN" == "$EXPECTED_SAN" ]] || \
  die "attestation identity mismatch: expected '$EXPECTED_SAN', got '$ACTUAL_SAN'"
ok "attestation bound to $ACTUAL_SAN"

# =============================================================================
# 6. Record: fast-forward `deployed`, and for a final `main`, to the shipped commit
# =============================================================================
if [[ "$VERSION" == *-* ]]; then
  RELEASE_ENV="dev";  RECORD_BRANCH="$DEPLOYED_BRANCH"
else
  RELEASE_ENV="prod"; RECORD_BRANCH="$PROD_BRANCH"
fi
step "Recording the release ($RELEASE_ENV record: $RECORD_BRANCH)"
"$REPO_ROOT/scripts/record-release.sh" advance "$VERSION" "$RELEASE_ENV" "$INTEGRATION_BRANCH" "$RECORD_BRANCH" || \
  die "the release is published but the record did not move; fix the branch named above and run: scripts/record-release.sh advance $VERSION $RELEASE_ENV $INTEGRATION_BRANCH $RECORD_BRANCH"
ok "recorded $VERSION at $RELEASE_SHA"

# =============================================================================
# Done
# =============================================================================
printf "\n${GREEN}Released %s${NC} (tagged on %s at %s; recorded on %s)\n" \
  "$VERSION" "$INTEGRATION_BRANCH" "$RELEASE_SHA" "$RECORD_BRANCH"
printf "${GRAY}Release: $(gh release view "$VERSION" --repo "$NWO" --json url -q .url 2>/dev/null)${NC}\n"
if [[ "$VERSION" == *-* ]]; then
  printf "${GRAY}This is a HIDDEN RC (prerelease): pinnable by exact version, excluded from Latest. Advertise/pin downstream (foreman NODE_AGENT_VERSION; conductor per-cluster).${NC}\n"
fi
printf "${GRAY}Publishing does NOT roll the live fleet. Advertise NODE_AGENT_VERSION in foreman.${NC}\n"
