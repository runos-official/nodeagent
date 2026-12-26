#!/usr/bin/env bash
# Test for scripts/release.sh --check, including baseline mode (an empty version).
# No network, no GitHub. Every case runs the real script in a fresh clone of a
# local bare repository. go, gofmt and gh are stubs that log their arguments, so
# the test never runs a recursive "go test ./..." and never reaches GitHub.
#
# Usage: scripts/release-check-test.sh        (exit 0 = every case passed)
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT

PASS=0; FAIL=0
ok()  { PASS=$((PASS + 1)); printf 'ok   %s\n' "$1"; }
bad() { FAIL=$((FAIL + 1)); printf 'FAIL %s\n' "$1"; }
expect_eq() { if [ "$2" = "$3" ]; then ok "$1"; else bad "$1: want '$3', got '$2'"; fi; }
# has <name> <file> <text>: the file holds the literal text.
has()   { if grep -qF -- "$3" "$2"; then ok "$1"; else bad "$1: '$3' not found in: $(head -c 600 "$2")"; fi; }
lacks() { if grep -qF -- "$3" "$2"; then bad "$1: '$3' found in: $(head -c 600 "$2")"; else ok "$1"; fi; }

export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid
# No git setting of the caller reaches the fixtures: a git hook that starts this test sets GIT_DIR,
# and then every commit and push below would go to the repository of the caller.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_COMMON_DIR \
      GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CEILING_DIRECTORIES GIT_NAMESPACE
# No work of git in the background after a commit or a push: it would write into $T while this script removes it.
printf '[maintenance]\n\tauto = false\n[gc]\n\tauto = 0\n[receive]\n\tautogc = false\n' >"$T/gitconfig"
export GIT_CONFIG_GLOBAL="$T/gitconfig" GIT_CONFIG_NOSYSTEM=1

# Stubs first on PATH. Each one appends its arguments to $STUB_LOG.
STUBS="$T/stubs"
mkdir -p "$STUBS"
cat >"$STUBS/go" <<'EOF'
#!/usr/bin/env bash
echo "go $*" >>"$STUB_LOG"
if [ "${1:-}" = test ] && [ -e "$STUB_FAIL_GO_TEST" ]; then echo "stub: go test fails" >&2; exit 1; fi
exit 0
EOF
cat >"$STUBS/gofmt" <<'EOF'
#!/usr/bin/env bash
echo "gofmt $*" >>"$STUB_LOG"
exit 0
EOF
cat >"$STUBS/gh" <<'EOF'
#!/usr/bin/env bash
echo "gh $*" >>"$STUB_LOG"
[ -e "$STUB_GH_ALLOWED" ] || { echo "stub: gh is not available" >&2; exit 1; }
case "$1 $2" in
  "auth status") exit 0 ;;
  "repo view") echo "example/fixture"; exit 0 ;;
esac
exit 1
EOF
chmod +x "$STUBS/go" "$STUBS/gofmt" "$STUBS/gh"

# fixture <name>: a bare origin and a clone at $T/<name>/work.
# main at c1; dev at c3; deployed at c2 (so the payload is the c3 diff); tag v1.0.0 at c2.
# CHANGELOG carries "## v1.0.0" only. work has the local branches dev and deployed, and is on dev.
fixture() {
  local d="$T/$1"
  mkdir -p "$d"
  git init -q --bare -b main "$d/origin.git"
  git init -q -b main "$d/seed"
  ( cd "$d/seed" || exit 1
    git remote add origin "$d/origin.git"
    mkdir scripts
    for f in release.sh leakcheck.py leakcheck.config leakcheck.baseline unscannable_check.py; do
      cp "$HERE/$f" "scripts/$f"
    done
    chmod +x scripts/release.sh
    printf '# Changelog\n\n## v1.0.0\n\n- first\n' >CHANGELOG.md
    echo one >README.md
    git add -A && git commit -q -m c1
    git push -q origin main
    git checkout -q -b dev
    echo two >>README.md && git commit -q -am c2
    git push -q origin dev
    git push -q origin dev:refs/heads/deployed
    git tag v1.0.0 && git push -q origin v1.0.0
    echo three >>README.md && git commit -q -am c3
    git push -q origin dev )
  git clone -q "$d/origin.git" "$d/work"
  ( cd "$d/work" || exit 1
    git checkout -q -b dev origin/dev
    git branch -q deployed origin/deployed )
  : >"$d/stub.log"
}

# rel <name> [VAR=value ...] -- <release.sh args>
# Runs scripts/release.sh in the clone. stdout goes to $T/out, stderr to $T/err, and REL_EXIT holds the exit code.
# RUNOS_RELEASE_* start unset, so a case names the ones it wants.
# An empty array expands to nothing under "set -u" on every bash: Bash before 4.4 (macOS ships 3.2)
# rejects a plain "${extra[@]}", so the expansion is guarded.
rel() {
  local name="$1"; shift
  local extra=()
  while [ "$1" != "--" ]; do extra+=("$1"); shift; done
  shift
  ( cd "$T/$name/work" && env -u RUNOS_RELEASE_INTEGRATION_BRANCH -u RUNOS_RELEASE_RECORD_BRANCH \
      PATH="$STUBS:$PATH" STUB_LOG="$T/$name/stub.log" \
      STUB_FAIL_GO_TEST="$T/$name/fail-go-test" STUB_GH_ALLOWED="$T/$name/gh-allowed" \
      ${extra[@]+"${extra[@]}"} scripts/release.sh "$@" ) >"$T/out" 2>"$T/err"
  REL_EXIT=$?
}
both() { cat "$T/out" "$T/err" >"$T/both"; }
refs() { git -C "$1" for-each-ref --format='%(refname) %(objectname)'; }

USAGE='usage: scripts/release.sh vX.Y.Z [--check]'

# ---- T1, T2: baseline mode runs every code gate and prints each skipped check ----
fixture a
rel a -- "" --check; both
expect_eq "T1 baseline: an empty version with --check exits 0" "$REL_EXIT" 0
for g in "gofmt -l ." "go build ./..." "go vet ./..." "go test ./..."; do
  has "T1 baseline runs: $g" "$T/a/stub.log" "$g"
done
has "T1 baseline runs the sensitivity scan" "$T/both" "no secret-shaped content in release payload"
has "T1 baseline runs the leak gate" "$T/both" "leakcheck:"
has "T1 baseline runs the scannability gate" "$T/both" "unscannable: clean"
has "T1 baseline ends with its own message" "$T/both" "All code gates passed"
lacks "T1 baseline never calls gh" "$T/a/stub.log" "gh "
for s in "scoped release starts on the requested objective branch" \
         "local deployed branch in sync with origin" \
         "record branch rules (deployed or main, no candidate on main)" \
         "tag not taken locally" "tag not taken on origin" "CHANGELOG version section" \
         "objective branch and record pair rules" "integration branch in sync with origin" \
         "deployed record fast-forward ancestry" "prod (main) ancestry for a final" \
         "gh tool, login and repo name" "version format"; do
  has "T2 baseline prints: skipped: $s" "$T/out" "skipped: $s (no version: baseline code gates only)"
done

# ---- T3: the two environment values never block baseline mode ----
fixture b
rel b RUNOS_RELEASE_INTEGRATION_BRANCH= RUNOS_RELEASE_RECORD_BRANCH= -- "" --check
expect_eq "T3 baseline with both values empty exits 0" "$REL_EXIT" 0
rel b RUNOS_RELEASE_INTEGRATION_BRANCH=dev RUNOS_RELEASE_RECORD_BRANCH=deployed -- "" --check
expect_eq "T3 baseline with dev and deployed exits 0" "$REL_EXIT" 0
rel b RUNOS_RELEASE_INTEGRATION_BRANCH=fm/obj-9-x RUNOS_RELEASE_RECORD_BRANCH=deployed-rc/obj-9 -- "" --check
expect_eq "T3 baseline with an objective pair exits 0" "$REL_EXIT" 0

# ---- T4: --check with no version argument takes the same mode ----
rel b -- --check; both
expect_eq "T4 'release.sh --check' exits 0" "$REL_EXIT" 0
has "T4 'release.sh --check' runs baseline mode" "$T/both" "All code gates passed"

# ---- T5: baseline mode has no side effects ----
fixture c
before_work="$(refs "$T/c/work")"; before_origin="$(refs "$T/c/origin.git")"
before_head="$(git -C "$T/c/work" rev-parse HEAD)"; before_branch="$(git -C "$T/c/work" symbolic-ref --short HEAD)"
rel c -- "" --check
expect_eq "T5 the baseline run exits 0 first" "$REL_EXIT" 0
expect_eq "T5 refs of the clone are unchanged" "$(refs "$T/c/work")" "$before_work"
expect_eq "T5 refs of origin are unchanged" "$(refs "$T/c/origin.git")" "$before_origin"
expect_eq "T5 HEAD is unchanged" "$(git -C "$T/c/work" rev-parse HEAD)" "$before_head"
expect_eq "T5 the current branch is unchanged" "$(git -C "$T/c/work" symbolic-ref --short HEAD)" "$before_branch"
expect_eq "T5 the tree is still clean" "$(git -C "$T/c/work" status --porcelain)" ""

# ---- T6: the baseline code gates still bite ----
fixture d
echo dirty >>"$T/d/work/README.md"
rel d -- "" --check; both
if [ "$REL_EXIT" -ne 0 ]; then ok "T6 a dirty tree fails in baseline mode"; else bad "T6 a dirty tree: exit 0"; fi
has "T6 a dirty tree names the dirty tree" "$T/both" "working tree is dirty"

fixture e
: >"$T/e/fail-go-test"
rel e -- "" --check; both
if [ "$REL_EXIT" -ne 0 ]; then ok "T6 a failing go test fails in baseline mode"; else bad "T6 a failing go test: exit 0"; fi
has "T6 a failing go test names go test" "$T/both" "go test failed"

fixture f
( cd "$T/f/work" && printf 'k = "%s%s"\n' "ghp_" "$(printf 'a%.0s' $(seq 1 26))" >leak.txt && git add leak.txt && git commit -q -m cred )
rel f -- "" --check; both
if [ "$REL_EXIT" -ne 0 ]; then ok "T6 a credential in the payload fails in baseline mode"; else bad "T6 a credential: exit 0"; fi
has "T6 a credential names the sensitivity scan" "$T/both" "sensitivity scan failed"

fixture g
( cd "$T/g/work" && echo "name: zzfixturehost" >>scripts/leakcheck.config && echo "see zzfixturehost here" >notes.txt \
    && git add -A && git commit -q -m ident )
rel g -- "" --check; both
if [ "$REL_EXIT" -ne 0 ]; then ok "T6 a new internal identifier fails in baseline mode"; else bad "T6 an identifier: exit 0"; fi
has "T6 an identifier names the leak gate" "$T/both" "leak gate failed"

# ---- T7: the usage and the version format stay refused ----
rel b -- ""; both
if [ "$REL_EXIT" -ne 0 ]; then ok "T7 an empty version without --check fails"; else bad "T7 empty version: exit 0"; fi
has "T7 an empty version prints the usage" "$T/both" "$USAGE"
rel b --; both
if [ "$REL_EXIT" -ne 0 ]; then ok "T7 no argument at all fails"; else bad "T7 no argument: exit 0"; fi
has "T7 no argument prints the usage" "$T/both" "$USAGE"
rel b -- v1.2 --check; both
if [ "$REL_EXIT" -ne 0 ]; then ok "T7 a malformed version fails"; else bad "T7 malformed version: exit 0"; fi
has "T7 a malformed version prints the format message" "$T/both" "VERSION must look like v0.24.0"

# ---- T8: a real version is checked as before ----
fixture h
: >"$T/h/gh-allowed"
rel h -- v1.0.0 --check; both
if [ "$REL_EXIT" -ne 0 ]; then ok "T8 a taken local tag fails"; else bad "T8 taken tag: exit 0"; fi
has "T8 a taken local tag names the tag" "$T/both" "tag v1.0.0 already exists locally"

fixture i
: >"$T/i/gh-allowed"
( cd "$T/i/seed" && git tag v1.1.0 && git push -q origin v1.1.0 )
rel i -- v1.1.0 --check; both
if [ "$REL_EXIT" -ne 0 ]; then ok "T8 a tag taken only on origin fails"; else bad "T8 origin-only tag: exit 0"; fi
# The fetch of tags pulls the tag in, so the local check can name it first. Either message is a refusal of the tag.
if grep -qE "tag v1.1.0 already exists (locally|on origin)" "$T/both"; then ok "T8 a tag taken on origin names the tag"; else bad "T8 origin tag message: $(cat "$T/both")"; fi

fixture j
: >"$T/j/gh-allowed"
rel j -- v1.1.0 --check; both
if [ "$REL_EXIT" -ne 0 ]; then ok "T8 a missing CHANGELOG section fails"; else bad "T8 missing section: exit 0"; fi
has "T8 a missing CHANGELOG section names the section" "$T/both" "CHANGELOG.md has no '## v1.1.0' section"

fixture k
: >"$T/k/gh-allowed"
( cd "$T/k/seed" && printf '\n## v1.1.0\n\n- next\n' >>CHANGELOG.md && git commit -q -am notes && git push -q origin dev )
( cd "$T/k/work" && git pull -q --ff-only origin dev )
rel k -- v1.1.0-rc.1 --check; both
expect_eq "T8 a release candidate with its section passes" "$REL_EXIT" 0
lacks "T8 a real version prints no skipped line" "$T/both" "skipped:"
has "T8 a real version ends with the check-mode message" "$T/both" "--check mode: stopping before tag/push"
rel k -- v1.1.0 --check; both
expect_eq "T8 a final with its section passes" "$REL_EXIT" 0
lacks "T8 a final prints no skipped line" "$T/both" "skipped:"

# ---- T9: a detached HEAD and a repository with no record and no tag ----
fixture l
( cd "$T/l/work" && git checkout -q --detach HEAD && git branch -q -D dev deployed )
rel l -- "" --check; both
expect_eq "T9 a detached HEAD with no local branches exits 0" "$REL_EXIT" 0
has "T9 the output names the commit that was checked" "$T/both" "$(git -C "$T/l/work" rev-parse --short HEAD)"
expect_eq "T9 HEAD stays detached" "$(git -C "$T/l/work" symbolic-ref -q HEAD || echo detached)" detached

fixture m
( cd "$T/m/work" && git tag -d v1.0.0 >/dev/null && git branch -q -D deployed && git update-ref -d refs/remotes/origin/deployed )
rel m -- "" --check; both
expect_eq "T9 no record and no tag falls back to the root commit and exits 0" "$REL_EXIT" 0

printf '\n%d passed, %d failed\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
