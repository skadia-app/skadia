#!/usr/bin/env bash
# Tests for scripts/dev/install-guard.sh and scripts/dev/gh-launcher.sh.
#
# Self-contained: every repository is a throwaway clone of a local bare
# repository, HOME points at a temporary directory, and fake `gh` and
# `gitleaks` executables stand in for the real ones. No network access.
#
# Usage: bash scripts/guard_internal/setup_test.sh
# Set SETUP_TEST_TMP to choose the parent of the temporary directory.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"
INSTALL="$ROOT/scripts/dev/install-guard.sh"
LAUNCHER="$ROOT/scripts/dev/gh-launcher.sh"

parent="${SETUP_TEST_TMP:-${TMPDIR:-/tmp}}"
mkdir -p "$parent"
W="$(mktemp -d "$parent/guard-setup-test.XXXXXX")"
W="$(cd "$W" && pwd -P)"
trap 'rm -rf "$W"' EXIT
# The launcher looks at the repository of the current directory; the tests
# never run from inside the real one.
cd "$W"

# Simulate a caller-supplied global file without ever using the caller's.
printf '[core]\n\thooksPath = guard-hooks\n' >"$W/sentinel"
cp "$W/sentinel" "$W/inherited"
export GIT_CONFIG_GLOBAL="$W/inherited"

unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE GIT_CONFIG_PARAMETERS \
  GIT_CONFIG_COUNT XDG_CONFIG_HOME GIT_CONFIG GIT_CONFIG_SYSTEM GIT_TEMPLATE_DIR \
  GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
export HOME="$W/home"
export GIT_CONFIG_GLOBAL="$HOME/.gitconfig"
export GIT_CEILING_DIRECTORIES="$W"
export GIT_CONFIG_NOSYSTEM=1
export GUARD_TEST_LOG="$W/hook.log"
mkdir -p "$HOME"
BASE_PATH="/usr/local/bin:/usr/bin:/bin"
export PATH="$BASE_PATH"
git config --global user.name "Guard Test"
git config --global user.email "guard-test@example.invalid"
git config --global init.defaultBranch main
git config --global advice.detachedHead false

pass=0
fail=0
ok() { pass=$((pass + 1)); printf 'ok    %s\n' "$1"; }
bad() { fail=$((fail + 1)); printf 'FAIL  %s\n' "$1"; }
check() { # description command...
  local d=$1
  shift
  if "$@" >/dev/null 2>&1; then ok "$d"; else bad "$d"; fi
}
check_not() {
  local d=$1
  shift
  if "$@" >/dev/null 2>&1; then bad "$d"; else ok "$d"; fi
}
contains() { grep -qF -- "$2" <<<"$1"; }
log_has() { grep -qF -- "$1" "$GUARD_TEST_LOG" 2>/dev/null; }
reset_log() { : >"$GUARD_TEST_LOG"; }

# --- fake tools -------------------------------------------------------------

TOOLS="$W/tools"     # gitleaks with git and dir
REALBIN="$W/realbin" # stands in for the real gh
mkdir -p "$TOOLS" "$REALBIN" "$W/minimal"
cat >"$TOOLS/gitleaks" <<'EOF'
#!/bin/sh
case "$*" in
  'git --help' | 'dir --help') exit 0 ;;
  'git --ignore-gitleaks-allow --help' | 'dir --ignore-gitleaks-allow --help') exit 0 ;;
esac
exit 1
EOF
export GUARD_CLIENT_LOG="$W/client.log"
cat >"$REALBIN/gh" <<'EOF'
#!/bin/sh
printf '%s %s\n' "$#" "$*" >>"$GUARD_CLIENT_LOG"
if [ "$GUARD_RECORD_INPUT" = yes ]; then cat >"$GUARD_CLIENT_LOG.stdin"; fi
echo "REAL-GH $*"
EOF
chmod +x "$TOOLS/gitleaks" "$REALBIN/gh"
for t in readlink git sh; do ln -s "$(command -v "$t")" "$W/minimal/$t"; done

# --- origin with hook kits --------------------------------------------------

write_kit() { # dir version [omit...]
  local dir=$1 ver=$2 h
  shift 2
  mkdir -p "$dir"
  for h in pre-commit commit-msg pre-push post-checkout; do
    cat >"$dir/$h" <<EOF
#!/bin/sh
n=0
if [ "\${0##*/}" = pre-push ]; then n=\$(wc -l | tr -d ' '); fi
printf '%s %s stdin=%s args=%s\n' "$ver" "\${0##*/}" "\$n" "\$*" >>"\$GUARD_TEST_LOG"
EOF
  done
  cat >"$dir/gh-guard" <<EOF
#!/bin/sh
echo "GH-GUARD $ver \$*"
if [ "\$4" = /dev/null ]; then exec "$ROOT/.githooks/gh-guard" "\$@"; fi
EOF
  cat >"$dir/guard-scan" <<EOF
#!/bin/sh
case \$1 in
  --check-env)
    echo "check-env $ver" >&2; exit \${GUARD_TEST_CHECK_ENV:-0} ;;
  --check-seal) echo "check-seal $ver" >&2; exit \${GUARD_TEST_CHECK_SEAL:-0} ;;
esac
exit 2
EOF
  chmod +x "$dir"/*
  for h in "$@"; do rm -f "$dir/$h"; done
}

ORIGIN="$W/remote/acme/widget.git"
mkdir -p "$(dirname "$ORIGIN")"
git init -q --bare "$ORIGIN"
SEED="$W/seed"
git clone -q "$ORIGIN" "$SEED" 2>/dev/null
(
  cd "$SEED"
  echo "readme" >README
  git add README && git commit -q -m "initial"
  git branch old
  write_kit .githooks v1 && git add .githooks && git commit -q -m "kit v1"
  git branch kit-v1-old
  echo "data" >.githooks/extra.txt && git add .githooks && git commit -q -m "kit data"
  git checkout -q -b kit-v2
  write_kit .githooks v2 && git add .githooks && git commit -q -m "kit v2"
  git checkout -q -b kit-nopush main
  git rm -q .githooks/pre-push .githooks/gh-guard && git commit -q -m "kit without pre-push"
  git checkout -q -b kit-v3 main
  write_kit .githooks v3 && git add .githooks && git commit -q -m "kit v3"
  git checkout -q main
  git push -q origin main old kit-v1-old kit-v2 kit-nopush kit-v3 2>/dev/null
)

# The synthetic engine answers --check-seal. Real kits get real seals below.
doctor_lists() {
  local p="$1/.git/skadia-guard/private"
  mkdir -p "$p"
  printf '%s\n' "zqfixture" >"$p/terms.block.txt"
  : >"$p/words.block.txt"
  : >"$p/terms.allow.txt"
  : >"$p/paths.block.txt"
  : >"$p/zones.tsv"
  : >"$p/lists.seal"
}
clone() {
  git clone -q "$ORIGIN" "$W/$1" 2>/dev/null || return 1
  if [[ ${2:-} != without-lists ]]; then doctor_lists "$W/$1" || return 1; fi
  printf '%s\n' "$W/$1"
}
install_in() { (cd "$1" && shift && bash "$INSTALL" "$@"); }
commit_in() { git -C "$1" commit -q --allow-empty -m "${2:-change}"; }
cfg() { git -C "$1" config --file "$(git -C "$1" rev-parse --path-format=absolute --git-common-dir)/config" "${@:2}"; }

# --- links in managed directories -------------------------------------------

links="$(clone links)"
guard="$links/.git/skadia-guard"
target="$W/list-target"
mv "$guard/private" "$target"
chmod 755 "$target"
ln -s "$target" "$guard/private"
cp "$links/.git/config" "$W/links-config"
out="$(install_in "$links" 2>&1)" && rc=0 || rc=$?
check "private link: exits 1" test "$rc" -eq 1
check "private link: names the link" contains "$out" "refusing symbolic link at $guard/private"
check "private link: original mode" test "$(stat -c %a "$target")" = 755
check "private link: original data" grep -Fxq zqfixture "$target/terms.block.txt"
check "private link: still linked" test "$(readlink "$guard/private")" = "$target"
check "private link: untouched config" cmp "$links/.git/config" "$W/links-config"
check "private link: no resolver directory" test ! -e "$guard/bin"
check "private link: no hook" test ! -e "$links/.git/hooks/pre-commit"
unlink "$guard/private"
mv "$target" "$guard/private"
check "private directory: installation succeeds" install_in "$links"
check "private directory: mode set" test "$(stat -c %a "$guard/private")" = 700

# A link at the kit cache or at the resolver directory would move kit files
# out of the git directory: before the installation nothing is written,
# afterwards the health check and the next hook start name the link.
for entry in kit bin; do
  linked="$(clone "linked-$entry")"
  guard="$linked/.git/skadia-guard"
  target="$W/linked-$entry-target"
  mkdir "$target"
  ln -s "$target" "$guard/$entry"
  cp "$linked/.git/config" "$W/linked-config"
  out="$(install_in "$linked" 2>&1)" && rc=0 || rc=$?
  check "$entry link: exits 1" test "$rc" -eq 1
  check "$entry link: names the link" contains "$out" "refusing symbolic link at $guard/$entry"
  check "$entry link: nothing behind the link" test -z "$(ls -A "$target")"
  check "$entry link: still linked" test "$(readlink "$guard/$entry")" = "$target"
  check "$entry link: untouched config" cmp "$linked/.git/config" "$W/linked-config"
  check "$entry link: no hook" test ! -e "$linked/.git/hooks/pre-commit"
  unlink "$guard/$entry"
  check "$entry directory: installation succeeds" install_in "$linked"
  check "$entry directory: hook start extracts the kit" commit_in "$linked" "first"
  mv "$guard/$entry" "$target/moved"
  ln -s "$target/moved" "$guard/$entry"
  out="$(install_in "$linked" --doctor --offline 2>&1)" && rc=0 || rc=$?
  check "$entry link after installation: doctor exits 1" test "$rc" -eq 1
  check "$entry link after installation: doctor names the link" \
    contains "$out" "FAIL  managed directory: symbolic link at $guard/$entry"
  if [[ $entry == kit ]]; then
    before="$(git -C "$linked" rev-parse HEAD)"
    out="$(commit_in "$linked" "behind the link" 2>&1)" && rc=0 || rc=$?
    check "kit link after installation: hook start refused" test "$rc" -ne 0
    check "kit link after installation: hook names the link" contains "$out" "symbolic link at $guard/kit"
    check "kit link after installation: no commit" test "$(git -C "$linked" rev-parse HEAD)" = "$before"
  fi
  unlink "$guard/$entry"
  mv "$target/moved" "$guard/$entry"
  check "$entry directory restored: hook start succeeds" commit_in "$linked" "restored"
done
out="$(install_in "$links" --doctor --offline 2>&1)" || :
check_not "real directories: doctor names no link" contains "$out" "managed directory: symbolic link"

# The installer needs the same interpreter version as the engine.
# BASH_VERSINFO is read-only, so a copy reads the major version from the
# environment.
oldshell="$(clone old-shell)"
sed 's/BASH_VERSINFO\[0\]/guard_test_major/g' "$INSTALL" >"$W/install-old-shell.sh"
out="$(cd "$oldshell" && guard_test_major=3 bash "$W/install-old-shell.sh" 2>&1)" && rc=0 || rc=$?
check "old interpreter: exits 2" test "$rc" -eq 2
check "old interpreter: one instruction" test "$out" = "install-guard: Run with Bash 4 or newer."
check "old interpreter: no resolver directory" test ! -e "$oldshell/.git/skadia-guard/bin"
check "old interpreter: no hook" test ! -e "$oldshell/.git/hooks/pre-commit"

for entry in obsolete .tmp.expired old/nested; do
  prune_repo="$(clone "prune-${entry##*/}" without-lists)"
  cache="$prune_repo/.git/skadia-guard/kit"
  target="$prune_repo/readonly"
  mkdir -p "$target" "$cache"/{recent,second,old,older}
  printf 'kept\n' >"$target/file"
  chmod 444 "$target/file"
  chmod 555 "$target"
  touch -d '3 days ago' "$cache/old.used" "$cache/older.used"
  ln -s "$target" "$cache/$entry"
  touch -h -d '4 days ago' "$cache/$entry"
  out="$(install_in "$prune_repo" --prune-kits 2>&1)" && rc=0 || rc=$?
  check "cache $entry: exits 1" test "$rc" -eq 1
  check "cache $entry: names the link" contains "$out" "refusing symbolic link at $cache/$entry"
  check "cache $entry: target directory mode" test "$(stat -c %a "$target")" = 555
  check "cache $entry: target file mode" test "$(stat -c %a "$target/file")" = 444
  check "cache $entry: target content" grep -Fxq kept "$target/file"
  check "cache $entry: still linked" test "$(readlink "$cache/$entry")" = "$target"
  check "cache $entry: other old kit intact" test -d "$cache/older"
  check "cache $entry: use marker intact" test -f "$cache/older.used"
  chmod 755 "$target"
  if [[ -L $cache/$entry ]]; then unlink "$cache/$entry"; fi
  check "cache without $entry: prune succeeds" install_in "$prune_repo" --prune-kits
  check "cache without $entry: old kit removed" test ! -e "$cache/older"
done

# --- install is idempotent --------------------------------------------------

C1="$(clone c1)"
git -C "$C1" config core.hooksPath .githooks
snapshot() {
  local gd="$C1/.git"
  sha256sum "$gd/hooks/pre-commit" "$gd/hooks/commit-msg" "$gd/hooks/pre-push" \
    "$gd/hooks/post-checkout" "$gd/skadia-guard/bin/kit-resolve"
  git config --file "$gd/config" --list | sort
  stat -c '%a %n' "$gd/skadia-guard/private"
}
install_in "$C1" --email a@example.invalid >/dev/null
s1="$(snapshot)"
install_in "$C1" --email a@example.invalid >/dev/null
s2="$(snapshot)"
check "install: second run changes nothing" test "$s1" = "$s2"
check "install: core.hooksPath removed" test -z "$(git -C "$C1" config --get core.hooksPath || true)"
check "install: previous core.hooksPath remembered" test "$(cfg "$C1" --get skadia.guard.previousHooksPath)" = .githooks
check "install: strict mode set" test "$(cfg "$C1" --get skadia.guard.strict)" = true
check "install: allowed email recorded once" test "$(cfg "$C1" --get-all skadia.guard.allowedEmail)" = a@example.invalid
check "install: allowed name recorded once (default user.name)" test "$(cfg "$C1" --get-all skadia.guard.allowedName)" = "Guard Test"
check "install: private directory mode 0700" test "$(stat -c %a "$C1/.git/skadia-guard/private")" = 700
C1b="$(clone c1b)"
install_in "$C1b" --name "Other Name" --name "Guard Test" >/dev/null
check "install: default email is user.email" test "$(cfg "$C1b" --get-all skadia.guard.allowedEmail)" = guard-test@example.invalid
check "install: --name adds allowed names" \
  test "$(cfg "$C1b" --get-all skadia.guard.allowedName | tr '\n' '|')" = "Other Name|Guard Test|"
# Strict mode is switched on only after the allowed identities are written
# (strict mode has no user.email default): a failing identity write leaves
# strict mode off.
C1c="$(clone c1c)"
FAILGIT="$W/failgit"
mkdir -p "$FAILGIT"
cat >"$FAILGIT/git" <<EOF
#!/bin/sh
add=0
for a in "\$@"; do
  case \$a in --add) add=1 ;; skadia.guard.allowedEmail) [ \$add = 1 ] && exit 1 ;; esac
done
exec $(command -v git) "\$@"
EOF
chmod +x "$FAILGIT/git"
(export PATH="$FAILGIT:$PATH"; install_in "$C1c" --email a@example.invalid) >/dev/null 2>&1 && rc=0 || rc=$?
check "install: a failing identity write stops the installation" test "$rc" -ne 0
check "install: strict mode stays off when the identity write fails" \
  test -z "$(cfg "$C1c" --get skadia.guard.strict || true)"

# --- hooks run in the main checkout ----------------------------------------

reset_log
commit_in "$C1"
check "main checkout: pre-commit ran from the kit" log_has "v1 pre-commit"
check "main checkout: commit-msg ran from the kit" log_has "v1 commit-msg"
reset_log
git -C "$C1" push -q origin HEAD:refs/heads/topic 2>/dev/null
check "main checkout: pre-push ran and received stdin" log_has "v1 pre-push stdin=1 args=origin"
git -C "$C1" push -q origin --delete topic 2>/dev/null
git -C "$C1" fetch -q --prune origin
reset_log
git -C "$C1" checkout -q -b side
check "main checkout: post-checkout ran" log_has "v1 post-checkout"
git -C "$C1" checkout -q main

# --- linked worktrees --------------------------------------------------------

git -C "$C1" worktree add -q "$W/c1-wt" -b wt-branch 2>/dev/null
reset_log
commit_in "$W/c1-wt"
check "linked worktree: pre-commit ran from the kit" log_has "v1 pre-commit"
git -C "$C1" worktree add -q "$W/c1-old" -b old-branch origin/old 2>/dev/null
check "old-branch worktree has no .githooks" test ! -e "$W/c1-old/.githooks"
reset_log
commit_in "$W/c1-old"
check "worktree on a branch without .githooks: pre-commit ran" log_has "v1 pre-commit"

# --- two simultaneous first runs ---------------------------------------------

RES="$C1/.git/skadia-guard/bin/kit-resolve"
rm -rf "$C1/.git/skadia-guard/kit"
pids=()
for i in 1 2 3 4 5 6 7 8; do "$RES" race >"$W/race.$i" 2>&1 & pids+=($!); done
race_ok=1
for p in "${pids[@]}"; do wait "$p" || race_ok=0; done
check "concurrent first runs: all succeed" test "$race_ok" = 1
check "concurrent first runs: identical result" test "$(cat "$W"/race.* | sort -u | wc -l)" = 1
check "concurrent first runs: one kit directory, no leftovers" \
  test "$(find "$C1/.git/skadia-guard/kit" -mindepth 1 -maxdepth 1 ! -name '*.used' | wc -l)" = 1
rm -rf "$C1/.git/skadia-guard/kit"
reset_log
commit_in "$W/c1-wt" & p1=$!
commit_in "$W/c1-old" & p2=$!
race_ok=1
wait "$p1" || race_ok=0
wait "$p2" || race_ok=0
check "concurrent first commits in two worktrees succeed" test "$race_ok" = 1
check "concurrent first commits: both ran the hook" test "$(grep -c 'v1 pre-commit' "$GUARD_TEST_LOG")" = 2

# --- kit cache integrity -------------------------------------------------------

KIT1="$("$RES" t)"
check "kit cache: extracted files are write-protected" test ! -w "$KIT1/pre-commit"
check "kit cache: extracted kit keeps its executable bits" test -x "$KIT1/pre-commit"
chmod u+w "$KIT1/pre-commit"
printf '#!/bin/sh\nexit 0\n' >"$KIT1/pre-commit"
reset_log
commit_in "$C1"
check "kit cache: a changed hook file is replaced before the hook runs" log_has "v1 pre-commit"
check "kit cache: the replaced file is write-protected again" test ! -w "$KIT1/pre-commit"
printf 'GUARD_OFF=1\n' >"$KIT1/config.local.sh"
reset_log
commit_in "$C1"
check "kit cache: an added file is removed" test ! -e "$KIT1/config.local.sh"
check "kit cache: hook ran after removing the added file" log_has "v1 pre-commit"
rm -f "$KIT1/commit-msg"
reset_log
commit_in "$C1"
check "kit cache: a deleted hook file is restored" log_has "v1 commit-msg"
ln -sf "$KIT1/pre-push" "$W/kit-link-target"
rm -f "$KIT1/pre-commit"
ln -s "$W/kit-link-target" "$KIT1/pre-commit"
reset_log
commit_in "$C1"
check "kit cache: a hook file replaced by a symbolic link is restored" test ! -L "$KIT1/pre-commit"
check "kit cache: the restored hook ran" log_has "v1 pre-commit"
chmod u+w "$KIT1/pre-commit"
printf '#!/bin/sh\nexit 0\n' >"$KIT1/pre-commit"
chmod a-w "$C1/.git/skadia-guard/kit"
head_before="$(git -C "$C1" rev-parse HEAD)"
out="$(commit_in "$C1" 2>&1)" && rc=0 || rc=$?
chmod u+w "$C1/.git/skadia-guard/kit"
check "kit cache: a copy that cannot be replaced blocks the commit" test "$rc" -ne 0
check "kit cache: no commit created" test "$(git -C "$C1" rev-parse HEAD)" = "$head_before"
check "kit cache: reason printed" contains "$out" "differs from the tree"
reset_log
commit_in "$C1"
check "kit cache: repaired at the next start" log_has "v1 pre-commit"

# --- missing or incomplete kit ----------------------------------------------

head_before="$(git -C "$C1" rev-parse HEAD)"
git -C "$C1" config skadia.guard.kitRef refs/remotes/origin/missing
out="$(commit_in "$C1" 2>&1)" && rc=0 || rc=$?
check "missing kit ref: commit blocked" test "$rc" -ne 0
check "missing kit ref: no commit created" test "$(git -C "$C1" rev-parse HEAD)" = "$head_before"
check "missing kit ref: reason printed" contains "$out" "does not resolve"
check "missing kit ref: fix printed" contains "$out" "skadia-guard: fix:"
check_not "missing kit ref: push blocked" git -C "$C1" push -q origin HEAD:refs/heads/blocked
check "missing kit ref: nothing reached origin" test -z "$(git -C "$ORIGIN" for-each-ref refs/heads/blocked)"
out="$(git -C "$C1" checkout -b passes 2>&1)" && rc=0 || rc=$?
check "missing kit ref: checkout passes" test "$rc" -eq 0
check "missing kit ref: checkout prints a notice" contains "$out" "continuing without the kit hook"
git -C "$C1" checkout -q main 2>/dev/null
git -C "$C1" config skadia.guard.kitRef origin/old
out="$(commit_in "$C1" 2>&1)" && rc=0 || rc=$?
check "kit ref without .githooks: commit blocked" test "$rc" -ne 0
check "kit ref without .githooks: reason printed" contains "$out" "has no .githooks directory"
git -C "$C1" config skadia.guard.kitRef -bad
out="$(commit_in "$C1" 2>&1)" && rc=0 || rc=$?
check "invalid kit ref: commit blocked" test "$rc" -ne 0
check "invalid kit ref: reason printed" contains "$out" "invalid kit ref '-bad'"
git -C "$C1" config --unset skadia.guard.kitRef
out="$(install_in "$C1" --kit-ref -bad 2>&1)" && rc=0 || rc=$?
check "invalid kit ref: install refuses it" test "$rc" -ne 0
check "invalid kit ref: install names it" contains "$out" "invalid kit ref: -bad"
check "invalid kit ref: install left the kit ref alone" test -z "$(cfg "$C1" --get skadia.guard.kitRef || true)"
git -C "$C1" config skadia.guard.kitRef origin/kit-nopush
check "kit without pre-push: commit passes" commit_in "$C1"
out="$(git -C "$C1" push origin HEAD:refs/heads/blocked 2>&1)" && rc=0 || rc=$?
check "kit without pre-push: push blocked" test "$rc" -ne 0
check "kit without pre-push: reason printed" contains "$out" "has no executable pre-push"
git -C "$C1" config --unset skadia.guard.kitRef
rm -f "$RES"
out="$(commit_in "$C1" 2>&1)" && rc=0 || rc=$?
check "missing resolver: commit blocked" test "$rc" -ne 0
check "missing resolver: reason printed" contains "$out" "kit resolver missing"
install_in "$C1" --email a@example.invalid >/dev/null

# --- kit ref switch ----------------------------------------------------------

install_in "$C1" --email a@example.invalid --kit-ref origin/kit-v2 >/dev/null
reset_log
commit_in "$C1"
check "kit ref changed: the new kit runs" log_has "v2 pre-commit"
check_not "kit ref changed: the old kit does not run" grep -q "^v1 " "$GUARD_TEST_LOG"
git -C "$C1" config --unset skadia.guard.kitRef

# --- no environment redirect -------------------------------------------------

reset_log
GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=skadia.guard.kitRef GIT_CONFIG_VALUE_0=refs/remotes/origin/kit-v2 \
  commit_in "$C1"
git -C "$C1" -c skadia.guard.kitRef=refs/remotes/origin/kit-v2 commit -q --allow-empty -m change
check "environment config does not switch the kit" test "$(grep -c '^v1 pre-commit' "$GUARD_TEST_LOG")" = 2
check_not "environment config does not switch the kit (no v2)" grep -q "^v2 " "$GUARD_TEST_LOG"
OTHER="$(clone other)"
install_in "$OTHER" --kit-ref origin/kit-v2 >/dev/null
kit_self="$("$RES" t)"
kit_env="$(GIT_DIR="$OTHER/.git" GIT_COMMON_DIR="$OTHER/.git" GIT_OBJECT_DIRECTORY="$OTHER/.git/objects" "$RES" t)"
check "resolver ignores GIT_DIR and GIT_COMMON_DIR" test "$kit_self" = "$kit_env"
check "resolver output lies in its own git directory" contains "$kit_self" "$C1/.git/skadia-guard/kit/"

# --- moved repository --------------------------------------------------------

C2="$(clone c2)"
install_in "$C2" >/dev/null
mv "$C2" "$W/c2-moved"
reset_log
commit_in "$W/c2-moved"
check "moved repository: pre-commit still runs" log_has "v1 pre-commit"

# --- foreign hook file -------------------------------------------------------

C3="$(clone c3)"
printf '#!/bin/sh\necho foreign\n' >"$C3/.git/hooks/pre-commit"
chmod +x "$C3/.git/hooks/pre-commit"
# State before the installation, which --uninstall restores.
cfg "$C3" skadia.guard.strict false
cfg "$C3" skadia.guard.kitRef origin/kit-v2
cfg "$C3" --add skadia.guard.allowedEmail keep@example.invalid
cfg "$C3" --add skadia.guard.allowedName "Kept Name"
check_not "foreign hook: install refuses" install_in "$C3"
check "foreign hook: file unchanged" grep -q foreign "$C3/.git/hooks/pre-commit"
check "foreign hook: no stub written" test ! -e "$C3/.git/hooks/commit-msg"
check "foreign hook: --force installs" install_in "$C3" --force
check "foreign hook: --force keeps the old file aside" grep -q foreign "$C3/.git/hooks/pre-commit.pre-guard"

cfg "$C3" --add skadia.guard.publishedRemote upstream

# --- uninstall ---------------------------------------------------------------

install_in "$C1" --uninstall >/dev/null
check "uninstall: stubs removed" test ! -e "$C1/.git/hooks/pre-commit" -a ! -e "$C1/.git/hooks/post-checkout"
check "uninstall: resolver removed" test ! -e "$RES"
check "uninstall: core.hooksPath restored" test "$(git -C "$C1" config --get core.hooksPath)" = .githooks
check "uninstall: remembered value cleared" test -z "$(cfg "$C1" --get skadia.guard.previousHooksPath || true)"
check "uninstall: strict mode unset" test -z "$(cfg "$C1" --get skadia.guard.strict || true)"
check "uninstall: private directory kept" test -d "$C1/.git/skadia-guard/private"
check "uninstall: allowed address the installer added removed" test -z "$(cfg "$C1" --get-all skadia.guard.allowedEmail || true)"
check "uninstall: allowed name the installer added removed" test -z "$(cfg "$C1" --get-all skadia.guard.allowedName || true)"
check "install: strict before the installation recorded" test "$(cfg "$C3" --get skadia.guard.previousStrict)" = false
install_in "$C3" --uninstall >/dev/null
check "uninstall: hook moved aside by --force restored" grep -q foreign "$C3/.git/hooks/pre-commit"
check "uninstall: no .pre-guard file left" test ! -e "$C3/.git/hooks/pre-commit.pre-guard"
check "uninstall: strict value from before restored" test "$(cfg "$C3" --get skadia.guard.strict)" = false
check "uninstall: kit ref from before restored" test "$(cfg "$C3" --get skadia.guard.kitRef)" = origin/kit-v2
check "uninstall: allowed address from before kept, added one removed" \
  test "$(cfg "$C3" --get-all skadia.guard.allowedEmail)" = keep@example.invalid
check "uninstall: allowed name from before kept, added one removed" \
  test "$(cfg "$C3" --get-all skadia.guard.allowedName)" = "Kept Name"
check "uninstall: published remote left alone" \
  test "$(cfg "$C3" --get-all skadia.guard.publishedRemote)" = upstream
check "uninstall: no installation record left" \
  test -z "$(cfg "$C3" --get-regexp '^skadia\.guard\.(installrecord|previous|added|setkitref|movedhook)' || true)"
C7="$(clone c7)"
install_in "$C7" --kit-ref origin/kit-v2 >/dev/null
install_in "$C7" --uninstall >/dev/null
check "uninstall: kit ref set by the installer removed" test -z "$(cfg "$C7" --get skadia.guard.kitRef || true)"
check "uninstall: strict set by the installer removed" test -z "$(cfg "$C7" --get skadia.guard.strict || true)"
install_in "$C7" --kit-ref origin/kit-v2 >/dev/null
cfg "$C7" skadia.guard.kitRef origin/kit-v3
out="$(install_in "$C7" --uninstall)"
check "uninstall: kit ref changed after the installation kept" test "$(cfg "$C7" --get skadia.guard.kitRef)" = origin/kit-v3
check "uninstall: kept kit ref reported" contains "$out" "kept skadia.guard.kitRef"
# Strict mode on before the installation: uninstall restores it and keeps
# the added addresses when removing them would leave none.
C10="$(clone c10)"
cfg "$C10" skadia.guard.strict true
install_in "$C10" --email a@example.invalid >/dev/null
out="$(install_in "$C10" --uninstall)"
check "uninstall: strict mode from before restored as on" test "$(cfg "$C10" --get skadia.guard.strict)" = true
check "uninstall: strict mode on keeps the only allowed address" \
  test "$(cfg "$C10" --get-all skadia.guard.allowedEmail || true)" = a@example.invalid
check "uninstall: kept allowed address reported" contains "$out" "kept skadia.guard.allowedEmail"
C11="$(clone c11)"
cfg "$C11" skadia.guard.strict true
cfg "$C11" --add skadia.guard.allowedEmail keep@example.invalid
install_in "$C11" --email a@example.invalid >/dev/null
out="$(install_in "$C11" --uninstall)"
check "uninstall: strict mode on, an address from before remains: the added one is removed" \
  test "$(cfg "$C11" --get-all skadia.guard.allowedEmail)" = keep@example.invalid
check_not "uninstall: no kept-address notice when one remains" contains "$out" "kept skadia.guard.allowedEmail"

# --- refusals ----------------------------------------------------------------

git init -q --bare "$W/bare.git"
check_not "bare repository refused" install_in "$W/bare.git" --doctor
mkdir -p "$W/norepo"
check_not "outside a repository refused" install_in "$W/norepo" --doctor
C8="$(clone c8)"
printf '[core]\n\thooksPath = .githooks\n' >"$W/hooks-include.cfg"
git -C "$C8" config include.path "$W/hooks-include.cfg"
out="$(install_in "$C8" 2>&1)" && rc=0 || rc=$?
check "core.hooksPath from an included file: install refused" test "$rc" -ne 0
check "core.hooksPath from an included file: the file to edit is named" contains "$out" "$W/hooks-include.cfg"
check "core.hooksPath from an included file: no stub written" test ! -e "$C8/.git/hooks/pre-commit"
git -C "$C8" config --unset include.path
out="$(install_in "$C8" --kit-ref origin/kit-nopush 2>&1)" && rc=0 || rc=$?
check "install exits non-zero when its health check fails" test "$rc" -ne 0
check "install: the failing check is shown" contains "$out" "FAIL  kit ref 'origin/kit-nopush' lacks executable .githooks/pre-push"

# Missing sources are fatal even if a kit accepts their seal.
C9="$(clone c9)"
P9="$C9/.git/skadia-guard/private"
out="$(GUARD_TEST_CHECK_ENV=2 install_in "$C9" 2>&1)" && rc=0 || rc=$?
check "fresh install: unrelated environment failure exits 1" test "$rc" -eq 1
check "fresh install: unrelated error reported" contains "$out" "FAIL  engine environment check (guard-scan --check-env) failed: check-env v1"
check "fresh install: unrelated error leaves no stub" test ! -e "$C9/.git/hooks/pre-commit"
check "fresh install: unrelated error leaves no record" test -z "$(cfg "$C9" --get skadia.guard.installRecord || true)"
install_in "$C9" >/dev/null
mkdir "$W/moved-lists"
mv "$P9"/* "$W/moved-lists/"
out="$(install_in "$C9" 2>&1)" && rc=0 || rc=$?
check "lists: none present, install exits 1" test "$rc" -eq 1
check "lists: none present, names missing source" contains "$out" "terms.block.txt missing in $P9"
check_not "lists: none present, no success" contains "$out" "installed hook stubs"
out="$(GUARD_TEST_CHECK_ENV=2 install_in "$C9" --doctor 2>&1)" && rc=0 || rc=$?
check "lists: none yet, --doctor exits 1" test "$rc" -eq 1
check "lists: none yet, --doctor fails the zone file" contains "$out" "FAIL  private directory: zones.tsv missing in $P9"
check "lists: none yet, --doctor fails the environment check" \
  contains "$out" "FAIL  engine environment check (guard-scan --check-env) failed"
for lf in terms.block.txt words.block.txt terms.allow.txt paths.block.txt; do
  : >"$P9/$lf"
  GUARD_TEST_CHECK_ENV=2 install_in "$C9" >/dev/null 2>&1 && rc=0 || rc=$?
  check "lists: only $lf, install exits non-zero" test "$rc" -ne 0
  rm "$P9/$lf"
done
: >"$P9/words.block.txt"
out="$(GUARD_TEST_CHECK_ENV=2 install_in "$C9" 2>&1)" && rc=0 || rc=$?
check "lists: block list without zone file, install exits non-zero" test "$rc" -ne 0
check "lists: block list alone, install names the missing source" contains "$out" "terms.block.txt missing in $P9"
out="$(install_in "$C9" --doctor 2>&1)" && rc=0 || rc=$?
check "lists: block list without zone file, --doctor exits 1" test "$rc" -eq 1
check "lists: block list without zone file, --doctor fails the zone file" \
  contains "$out" "FAIL  private directory: zones.tsv missing in $P9"
doctor_lists "$C9"
out="$(install_in "$C9" 2>&1)" && rc=0 || rc=$?
check "lists: complete, install succeeds" test "$rc" -eq 0
[[ $rc -eq 0 ]] || printf '%s\n' "$out"
check "lists: complete, zone file ok" contains "$out" "ok    private directory: present with zones.tsv"
check "lists: complete, environment check ok" contains "$out" "ok    engine environment check (guard-scan --check-env): passed"
out="$(install_in "$C9" --doctor 2>&1)" && rc=0 || rc=$?
check "lists: complete, --doctor reports no private-list or environment failure" \
  test -z "$(grep -E '^FAIL  (private directory|engine environment)' <<<"$out" || true)"
# Lists whose seal the kit's engine rejects: the installation stops before
# strict mode and puts the previous hooks and settings back.
out="$(GUARD_TEST_CHECK_SEAL=2 install_in "$C9" --doctor 2>&1)" && rc=0 || rc=$?
check "seal check: doctor fails a rejected seal" contains "$out" "FAIL  private lists: check-seal v1"
C12="$(clone c12)"
P12="$C12/.git/skadia-guard/private"
mkdir -p "$P12" && chmod 700 "$P12"
: >"$P12/zones.tsv"
: >"$P12/terms.block.txt"
printf '#!/bin/sh\necho foreign\n' >"$C12/.git/hooks/pre-commit"
chmod +x "$C12/.git/hooks/pre-commit"
cfg "$C12" skadia.guard.strict false
out="$(GUARD_TEST_CHECK_SEAL=2 install_in "$C12" --force 2>&1)" && rc=0 || rc=$?
check "seal check: rejected seal, install exits non-zero" test "$rc" -ne 0
check "seal check: rejected seal, the engine's answer is shown" contains "$out" "check-seal v1"
check "seal check: rejected seal, the fix is named" contains "$out" "after checking them run guard-scan --seal-lists"
check "seal check: rejected seal, strict mode was not switched on" contains "$out" "strict mode was not switched on"
check "seal check: rejected seal, previous strict setting kept" test "$(cfg "$C12" --get skadia.guard.strict)" = false
check "seal check: rejected seal, the foreign hook stays" test "$(cat "$C12/.git/hooks/pre-commit")" = "$(printf '#!/bin/sh\necho foreign')"
check_not "seal check: rejected seal, no moved hook" test -e "$C12/.git/hooks/pre-commit.pre-guard"
check_not "seal check: rejected seal, no stub elsewhere" test -e "$C12/.git/hooks/pre-push"
out="$(install_in "$C12" --force 2>&1)" && rc=0 || rc=$?
check "seal check: accepted seal, install succeeds" test "$rc" -eq 0
[[ $rc -eq 0 ]] || printf '%s\n' "$out"
out="$(GUARD_TEST_CHECK_ENV=2 install_in "$C9" 2>&1)" && rc=0 || rc=$?
check "lists: complete, a failing environment check fails the install" test "$rc" -ne 0

# --- bounded remote check ---------------------------------------------------

remote_check="$(clone remote-check)"
probe="$W/remote-probe"
mkdir "$probe"
cfg "$remote_check" remote.origin.url ssh://host.invalid/acme/widget.git
install_in "$remote_check" >/dev/null
cat >"$probe/timeout" <<'EOF'
#!/bin/sh
printf '%s\n' "$*" >"$PROBE/limit"
exec /usr/bin/timeout "$@"
EOF
cat >"$probe/ssh" <<'EOF'
#!/bin/sh
printf '%s\n' "$GIT_TERMINAL_PROMPT $GIT_ASKPASS $SSH_ASKPASS_REQUIRE" >"$PROBE/prompt"
if [ "$PROBE_MODE" = install ]; then
  bash "$PROBE_INSTALL" --repo "$PROBE_ROOT" --kit-ref origin/kit-v2 >"$PROBE/output" 2>&1
  echo "$?" >"$PROBE/status"
else
  sleep 3
  touch "$PROBE/late"
fi
exit 1
EOF
chmod +x "$probe/timeout" "$probe/ssh"
remote_doctor() {
  PATH="$probe:$TOOLS:$BASE_PATH" PROBE="$probe" PROBE_ROOT="$remote_check" PROBE_INSTALL="$INSTALL" \
    GIT_SSH_VARIANT=simple GIT_SSH_COMMAND="$probe/ssh" GIT_TERMINAL_PROMPT=1 \
    GIT_ASKPASS=unused SSH_ASKPASS_REQUIRE=force install_in "$remote_check" --doctor "$@"
}
out="$(PROBE_MODE=install remote_doctor 2>&1)" && rc=0 || rc=$?
check "remote: unavailable remains a note" test "$rc" -eq 0
check "remote: query error names origin" contains "$out" "note  stale remote-tracking refs: could not query origin"
check "remote: no prompt" grep -Fxq '0 /bin/false never' "$probe/prompt"
check "remote: default time limit" grep -Fxq -- '-k 10 120 git ls-remote --heads origin' "$probe/limit"
check "remote: installer can take the lock" grep -Fxq 0 "$probe/status"
check "remote: installer changed the kit" test "$(cfg "$remote_check" skadia.guard.kitRef)" = origin/kit-v2
check "remote: doctor inspected replacement" contains "$out" "ok    kit ref 'origin/kit-v2'"
cfg "$remote_check" skadia.guard.remoteTimeout 1
cp "$remote_check/.git/config" "$probe/config"
out="$(remote_doctor 2>&1)" && rc=0 || rc=$?
check "remote: timeout remains a note" test "$rc" -eq 0
check "remote: names time limit" contains "$out" "note  stale remote-tracking refs: no answer from origin within 1 s"
check "remote: configured limit" grep -Fxq -- '-k 10 1 git ls-remote --heads origin' "$probe/limit"
check "remote: stopped slow transport" test ! -e "$probe/late"
check "remote: timeout keeps settings" cmp "$probe/config" "$remote_check/.git/config"
rm -f "$probe/prompt"
for mode in --offline --quick; do
  out="$(remote_doctor "$mode" 2>&1)" && rc=0 || rc=$?
  check "remote: $mode succeeds" test "$rc" -eq 0
  check "remote: $mode skips query" test ! -e "$probe/prompt"
done
cfg "$remote_check" skadia.guard.remoteTimeout 0
out="$(PROBE_MODE=install remote_doctor 2>&1)" && rc=0 || rc=$?
check "remote: invalid limit exits 1" test "$rc" -eq 1
check "remote: invalid limit diagnostic" contains "$out" "FAIL  invalid skadia.guard.remoteTimeout"
check "remote: invalid limit skips query" test ! -e "$probe/prompt"

# --- launcher and doctor -----------------------------------------------------

C4="$(clone c4)"
BIN="$W/bin"
mkdir -p "$BIN"
export PATH="$REALBIN:$BIN:$TOOLS:$BASE_PATH"
check_not "--gh refused when the bin directory comes after the real gh" \
  install_in "$C4" --gh --bin-dir "$BIN"
export PATH="$BIN:$REALBIN:$TOOLS:$BASE_PATH"
# The parent shell can still hold the real client's old command path.
gh --version >/dev/null
check "warm shell: the real path is cached" test "$(hash -t gh)" = "$REALBIN/gh"
install_in "$C4" --gh --bin-dir "$BIN" >"$W/installed" && rc=0 || rc=$?
check "--gh install" test "$rc" -eq 0
check "warm shell: installation names the caller check" grep -qF 'hash -r' "$W/installed"
check "warm shell: the parent cache remains" test "$(hash -t gh)" = "$REALBIN/gh"
hash -r
check "warm shell: cache reset selects launcher" test "$(command -v gh)" = "$BIN/gh"
REG="$HOME/.config/skadia-guard/repos"
check "registry line written" test "$(cat "$REG")" = "acme/widget	$C4"
install_in "$C4" --gh --bin-dir "$BIN" >/dev/null
check "registry line not duplicated" test "$(wc -l <"$REG")" = 1
PRIV="$C4/.git/skadia-guard/private"
: >"$PRIV/zones.tsv"
: >"$PRIV/terms.block.txt"

doctor() { (cd "$C4" && bash "$INSTALL" --doctor --bin-dir "$BIN" "$@"); }
out="$(doctor)" && rc=0 || rc=$?
check "doctor: healthy set-up exits 0" test "$rc" -eq 0
[[ $rc -eq 0 ]] || printf '%s\n' "$out"
check "doctor: clear cached command in each shell" contains "$out" "hash -r"
check "doctor: caller can verify resolution" contains "$out" "command -v gh"
check "doctor: reports the launcher" contains "$out" "ok    gh launcher"
out="$(doctor --quick)" && rc=0 || rc=$?
check "doctor --quick: healthy exits 0" test "$rc" -eq 0
check_not "doctor --quick: skips gitleaks" contains "$out" "gitleaks"

expect_doctor() { # description expected-line [doctor args]
  local d=$1 want=$2 o r
  shift 2
  o="$(doctor "$@")" && r=0 || r=$?
  if [[ $r -ne 0 ]] && grep -qF -- "$want" <<<"$o"; then ok "$d"; else bad "$d"; printf '%s\n' "$o"; fi
}
expect_note() {
  local d=$1 want=$2 o
  shift 2
  o="$(doctor "$@" || true)"
  if grep -qF -- "$want" <<<"$o"; then ok "$d"; else bad "$d"; printf '%s\n' "$o"; fi
}

rm "$C4/.git/hooks/pre-push"
expect_doctor "doctor: missing stub" "FAIL  stubs: missing or not guard stubs: pre-push"
install_in "$C4" >/dev/null
git -C "$C4" config core.hooksPath .githooks
expect_doctor "doctor: core.hooksPath set" "FAIL  core.hooksPath is set"
git -C "$C4" config --unset core.hooksPath
git -C "$C4" config skadia.guard.kitRef refs/remotes/origin/missing
expect_doctor "doctor: kit ref missing" "FAIL  kit ref 'refs/remotes/origin/missing' does not resolve"
git -C "$C4" config skadia.guard.kitRef origin/kit-nopush
expect_doctor "doctor: kit lacks pre-push" "lacks executable .githooks/pre-push"
git -C "$C4" config skadia.guard.kitRef origin/kit-v1-old
expect_note "doctor: kit behind origin/main" "note  kit is behind origin/main by 1 commit(s)"
git -C "$C4" config --unset skadia.guard.kitRef
git -C "$C4" config --unset skadia.guard.strict
expect_doctor "doctor: strict mode off" "FAIL  strict mode: off"
git -C "$C4" config skadia.guard.strict true
expect_note "doctor: no published remotes" "ok    published remotes (skadia.guard.publishedRemote): none"
git -C "$C4" config --add skadia.guard.publishedRemote origin
published_reason="skadia.guard.publishedRemote is set; pre-push refuses every push"
for value in zz-none up/x ''; do
  git -C "$C4" config --add skadia.guard.publishedRemote "$value"
  out="$(doctor --offline)" && rc=0 || rc=$?
  check "doctor: published remote '$value' exits 1" test "$rc" -eq 1
  check "doctor: published remote '$value' blocks every push" contains "$out" "FAIL  $published_reason"
  check "doctor: published remote '$value' removal" contains "$out" "git config --unset-all skadia.guard.publishedRemote"
  git -C "$C4" config --unset-all skadia.guard.publishedRemote
done
PATH="$BIN:$REALBIN:$BASE_PATH" expect_doctor "doctor: gitleaks missing" "FAIL  gitleaks: not found"
mkdir -p "$W/oldleaks"
# COMMANDS names the subcommands of this scanner, OPTION_FOR those that
# know the option the hooks and the engine pass.
cat >"$W/oldleaks/gitleaks" <<'EOF'
#!/bin/sh
cmd=$1
shift
case " $COMMANDS " in *" $cmd "*) ;; *) exit 1 ;; esac
case "$*" in
  --help) exit 0 ;;
  '--ignore-gitleaks-allow --help') case " $OPTION_FOR " in *" $cmd "*) exit 0 ;; esac ;;
esac
exit 1
EOF
chmod +x "$W/oldleaks/gitleaks"
cp "$C4/.git/config" "$W/scanner-config"
for scanner in 'git:git' 'git stdin:git stdin' 'dir:dir' 'git dir:' 'git dir:git' 'git dir:dir'; do
  commands=${scanner%%:*}
  option_for=${scanner#*:}
  missing=dir
  case " $option_for " in *' git '*) ;; *) missing=git ;; esac
  out="$(COMMANDS="$commands" OPTION_FOR="$option_for" PATH="$BIN:$REALBIN:$W/oldleaks:$BASE_PATH" doctor --offline 2>&1)" && rc=0 || rc=$?
  check "doctor scanner with $scanner: exits 1" test "$rc" -eq 1
  check "doctor scanner with $scanner: missing option" contains "$out" "FAIL  gitleaks: present but without $missing --ignore-gitleaks-allow"
  check_not "doctor scanner with $scanner: no contradicting line" contains "$out" "ok    gitleaks:"
  check "doctor scanner with $scanner: unchanged settings" cmp "$W/scanner-config" "$C4/.git/config"
done
out="$(COMMANDS='git dir' OPTION_FOR='git dir' PATH="$BIN:$REALBIN:$W/oldleaks:$BASE_PATH" doctor --offline 2>&1)" && rc=0 || rc=$?
check "doctor scanner with the option for both: reports both commands" contains "$out" "ok    gitleaks: present with git and dir"
out="$(doctor --offline 2>&1)" && rc=0 || rc=$?
check "doctor scanner: git and dir suffice" test "$rc" -eq 0
check "doctor scanner: reports both commands" contains "$out" "ok    gitleaks: present with git and dir"
chmod 755 "$PRIV"
expect_doctor "doctor: private directory mode" "FAIL  private directory: mode 755"
chmod 700 "$PRIV"
rm "$PRIV/zones.tsv"
expect_doctor "doctor: zones.tsv missing" "FAIL  private directory: zones.tsv missing"
: >"$PRIV/zones.tsv"
touch -d '40 days ago' "$PRIV"/*.txt
expect_note "doctor: old term lists" "note  term lists: newest is 40 days old"
touch "$PRIV/terms.block.txt"
git -C "$SEED" push -q origin main:refs/heads/gone 2>/dev/null
git -C "$C4" fetch -q origin
git -C "$SEED" push -q origin --delete gone 2>/dev/null
expect_doctor "doctor: stale remote-tracking ref" "FAIL  stale remote-tracking refs: origin/gone"
expect_note "doctor --offline skips the remote query" "skipped (--offline)" --offline
git -C "$C4" fetch -q --prune origin
PATH="$REALBIN:$BIN:$TOOLS:$BASE_PATH" expect_doctor "doctor: launcher behind the real gh" "FAIL  gh launcher: not first on PATH"
GUARD_TEST_CHECK_ENV=2 expect_doctor "doctor: runs the engine's environment check" \
  "FAIL  engine environment check (guard-scan --check-env) failed: check-env v1"
GUARD_TEST_CHECK_ENV=2 expect_doctor "doctor --quick: runs the engine's environment check" \
  "FAIL  engine environment check" --quick
printf 'zq-one\nzq-two\nzq-three\n' >"$PRIV/review.public-overlap.txt"
expect_note "doctor: counts the review list" \
  "note  review list: 3 line(s) in $PRIV/review.public-overlap.txt, not blocked until sorted"
out="$(doctor || true)"
check_not "doctor: does not print the review list" contains "$out" "zq-two"
rm "$PRIV/review.public-overlap.txt"
git config --global skadia.guard.strict false
expect_note "doctor: warns about strict mode in the global config" \
  "WARN  skadia.guard.strict=false is set in the global config, which the hooks ignore"
git config --global --unset skadia.guard.strict
printf 'zq-legacy-a\nzq-legacy-b\n' >"$C4/.githooks/private-patterns.local.re"
expect_note "doctor: reports the legacy pattern file with its line count" \
  "note  legacy pattern file: $C4/.githooks/private-patterns.local.re exists (2 line(s))"
out="$(doctor || true)"
check_not "doctor: does not print the legacy pattern file" contains "$out" "zq-legacy-a"
rm "$C4/.githooks/private-patterns.local.re"
K4="$(cd "$C4" && .git/skadia-guard/bin/kit-resolve t)"
chmod u+w "$K4/pre-push"
printf '#!/bin/sh\nexit 0\n' >"$K4/pre-push"
expect_doctor "doctor: extracted kit that differs from the tree" "FAIL  kit cache: $K4 differs from the tree"
(cd "$C4" && .git/skadia-guard/bin/kit-resolve t >/dev/null)
printf '# local change\n' >>"$C4/.git/hooks/pre-commit"
expect_doctor "doctor: stub that differs from what the installer writes" \
  "FAIL  stubs: differ from what install-guard.sh writes: pre-commit"
install_in "$C4" --gh --bin-dir "$BIN" >/dev/null
git -C "$C4" config include.path "$W/hooks-include.cfg"
expect_doctor "doctor: core.hooksPath from an included file names the file" "$W/hooks-include.cfg"
git -C "$C4" config --unset include.path
out="$(doctor)" && rc=0 || rc=$?
check "doctor: healthy again after repairs" test "$rc" -eq 0
[[ $rc -eq 0 ]] || printf '%s\n' "$out"

# Launcher behaviour.
G4="$C4/.git"
out="$(cd "$C4" && gh pr create --title "a b")"
check "launcher: registered repository goes to gh-guard" \
  test "$out" = "GH-GUARD v1 --real-gh $REALBIN/gh --registry $REG --kit-of $G4 -- pr create --title a b"
out="$(cd "$W" && gh pr create --title "a b")"
check "launcher: outside a checkout the first registered repository's kit runs" \
  test "$out" = "GH-GUARD v1 --real-gh $REALBIN/gh --registry $REG --kit-of $G4 -- pr create --title a b"
check "launcher: the installed copy holds the registry path" grep -qF "registry='$REG'" "$BIN/gh"
check "launcher: the installed copy holds a resolver path" grep -qF "fallback_resolver='$G4/skadia-guard/bin/kit-resolve'" "$BIN/gh"
out="$(cd "$C4" && HOME="$W/other-home" XDG_CONFIG_HOME="$W/other-config" gh pr create --title x)"
check "launcher: another HOME or XDG_CONFIG_HOME does not change the registry" contains "$out" "--registry $REG "
mkdir -p "$W/bin2" "$W/bin3"
ln -s "$BIN/gh" "$W/bin2/gh"
cp "$BIN/gh" "$W/bin3/gh"
out="$(PATH="$W/bin2:$BIN:$W/bin3:$REALBIN:$BASE_PATH" gh pr list)"
check "launcher: skips itself, symlinks and copies on PATH" contains "$out" "--real-gh $REALBIN/gh"
out="$(PATH="$BIN:$W/minimal" gh pr list 2>&1)" && rc=0 || rc=$?
check "launcher: no real gh exits 127" test "$rc" -eq 127
out="$(bash -c 'cd "$1" && sh "$2" pr list' _ "$C4" "$LAUNCHER" 2>&1)" && rc=0 || rc=$?
check "launcher: the uninstalled template refuses" test "$rc" -eq 1
check "launcher: the uninstalled template says why" contains "$out" "not installed by"

# A protected working directory cannot displace the sole registration.
C6="$(clone c6)"
install_in "$C6" --kit-ref origin/kit-v3 >/dev/null
out="$(cd "$C6" && gh pr create --title x)"
check "launcher: the registered kit also covers another protected checkout" \
  test "$out" = "GH-GUARD v1 --real-gh $REALBIN/gh --registry $REG --kit-of $G4 -- pr create --title x"

# Registry missing, unreadable or emptied: the kit still runs (and refuses
# all but read-only commands). Without a kit only literal forms pass.
cp "$REG" "$W/reg.saved"
rm "$REG"
for kind in missing empty; do
  if [[ $kind == empty ]]; then : >"$REG"; fi
  : >"$GUARD_CLIENT_LOG"
  out="$(cd "$W" && gh pr create --title x 2>&1)" && rc=0 || rc=$?
  check "launcher: $kind registry uses fallback for reads only" contains "$out" \
    "GH-GUARD v1 --real-gh $REALBIN/gh --registry /dev/null --kit-of $G4 -- pr create --title x"
  check "launcher: $kind registry refuses write" test "$rc" -eq 1
  check "launcher: $kind registry sends nothing" test ! -s "$GUARD_CLIENT_LOG"
done
printf '# skadia-guard-registry: no repository registered\n' >"$REG"
out="$(cd "$W" && gh issue list)"
check "launcher: marker while installed still allows reads" contains "$out" "REAL-GH issue list"
out="$(cd "$C6" && gh issue list)"
check "launcher: marker registry, protected checkout: its kit runs" contains "$out" "GH-GUARD v3"
rm "$REG"
mv "$G4/skadia-guard/bin/kit-resolve" "$W/resolver.saved"
out="$(cd "$W" && gh pr create --title x 2>&1)" && rc=0 || rc=$?
check "launcher: no registry and no resolver fails closed" test "$rc" -eq 1
check_not "launcher: no registry and no resolver does not reach the real gh" contains "$out" "REAL-GH"
out="$(cd "$W" && gh --version 2>/dev/null)" || true
check "launcher: no registry and no resolver still passes --version" test "$out" = "REAL-GH --version"
for word in help version --version; do
  : >"$GUARD_CLIENT_LOG"
  out="$(cd "$W" && gh "$word" 2>&1)" && rc=0 || rc=$?
  check "missing resolver: $word exits 0" test "$rc" -eq 0
  check "missing resolver: $word alone forwarded" test "$(cat "$GUARD_CLIENT_LOG")" = "1 $word"
  for arg in send ''; do
    : >"$GUARD_CLIENT_LOG"
    out="$(cd "$W" && gh "$word" "$arg" 2>&1)" && rc=0 || rc=$?
    check "missing resolver: mixed $word exits 1" test "$rc" -eq 1
    check "missing resolver: mixed $word names full path" contains "$out" "real binary by its full path"
    check "missing resolver: mixed $word sends nothing" test ! -s "$GUARD_CLIENT_LOG"
  done
done
mv "$W/resolver.saved" "$G4/skadia-guard/bin/kit-resolve"
cp "$W/reg.saved" "$REG"

# Missing kit with an otherwise valid registration.
mv "$G4/skadia-guard/bin/kit-resolve" "$W/resolver.saved"
for word in help version --version --help -h; do
  : >"$GUARD_CLIENT_LOG"
  out="$(cd "$W" && gh "$word" dispatch 2>&1)" && rc=0 || rc=$?
  check "registered without resolver: mixed $word refused" test "$rc" -eq 1
  check "registered without resolver: $word names resolver" contains "$out" "cannot verify resolver"
  check "registered without resolver: $word sends nothing" test ! -s "$GUARD_CLIENT_LOG"
done
mv "$W/resolver.saved" "$G4/skadia-guard/bin/kit-resolve"

# A wrapper named gh later on PATH that calls gh again.
mkdir -p "$W/wrap"
printf '#!/bin/sh\nexec gh "$@"\n' >"$W/wrap/gh"
chmod +x "$W/wrap/gh"
printf '# skadia-guard-registry: no repository registered\n' >"$REG"
out="$(cd "$W" && PATH="$BIN:$W/wrap:$REALBIN:$BASE_PATH" timeout 20 gh issue list 2>&1)" && rc=0 || rc=$?
check "launcher: a second wrapper does not loop" test "$rc" -eq 1
check "launcher: the loop is refused at nesting depth 5" contains "$out" "nesting depth 5"
cp "$W/reg.saved" "$REG"
git -C "$C4" config skadia.guard.kitRef refs/remotes/origin/missing
out="$(cd "$C4" && gh pr create 2>&1)" && rc=0 || rc=$?
check "launcher: missing kit fails closed" test "$rc" -eq 1
check "launcher: missing kit gives a reason" contains "$out" "does not resolve"
check_not "launcher: missing kit does not reach the real gh" contains "$out" "REAL-GH"
for v in --version version help; do
  out="$(cd "$C4" && gh "$v" 2>/dev/null)" || true
  check "launcher: 'gh $v' reaches the real gh without a kit" test "$out" = "REAL-GH $v"
done
git -C "$C4" config skadia.guard.kitRef origin/kit-nopush
out="$(cd "$C4" && gh pr create 2>&1)" && rc=0 || rc=$?
check "launcher: kit without gh-guard fails closed" test "$rc" -eq 1
check "launcher: kit without gh-guard gives a reason" contains "$out" "no executable gh-guard"
git -C "$C4" config --unset skadia.guard.kitRef
printf "acme/widget\t%s\n" "$W/does-not-exist" >"$REG"
out="$(cd "$W" && gh pr create 2>&1)" && rc=0 || rc=$?
check "launcher: no existing registered checkout fails closed" test "$rc" -eq 1
check "launcher: no existing registered checkout gives a reason" contains "$out" "no registered repository"
cp "$W/reg.saved" "$REG"

# A resolver that records its use exposes a wrong choice even if a later
# check would have stopped the client.
launch_refusal() { # label, reason, working directory, arguments
  local label=$1 reason=$2 dir=$3 out rc
  shift 3
  : >"$GUARD_CLIENT_LOG"
  : >"$W/resolved"
  out="$(cd "$dir" && gh "$@" 2>&1)" && rc=0 || rc=$?
  check "$label: exit 1" test "$rc" -eq 1
  check "$label: reason" contains "$out" "$reason"
  check "$label: manual alternative" contains "$out" "real binary by its full path"
  check "$label: no unrelated resolver" test ! -s "$W/resolved"
  check "$label: nothing sent" test ! -s "$GUARD_CLIENT_LOG"
}
cp "$REG" "$W/ordinary"
cp "$G4/skadia-guard/bin/kit-resolve" "$W/baked-resolver"
printf '#!/bin/sh\necho called >>"%s/resolved"\nexit 1\n' "$W" >"$G4/skadia-guard/bin/kit-resolve"
printf 'acme/other\t%s\n' "$C4" >"$REG"
launch_refusal "wrong slug at original path" "origin" "$W" pr ready 1
cp "$W/ordinary" "$REG"
printf '#!/bin/sh\necho "%s/.githooks"\n' "$C6" >"$G4/skadia-guard/bin/kit-resolve"
launch_refusal "unrelated resolver output" "resolver" "$W" pr ready 1
cp "$W/baked-resolver" "$G4/skadia-guard/bin/kit-resolve"
git -C "$C4" worktree add -q -b linked-client "$W/client-wt"
printf 'Acme/Widget\t%s\n' "$W/client-wt" >"$REG"
out="$(cd "$C6" && GIT_DIR="$C6/.git" GH_REPO=else/other gh pr ready 1)" && rc=0 || rc=$?
check "launcher: linked registration accepted" test "$rc" -eq 0
check "launcher: linked registration selects common directory" contains "$out" "--kit-of $G4 -- pr ready 1"
cp "$W/ordinary" "$REG"
cp "$C6/.git/skadia-guard/bin/kit-resolve" "$W/original-resolver"
printf '#!/bin/sh\necho called >>"%s/resolved"\nexit 1\n' "$W" >"$C6/.git/skadia-guard/bin/kit-resolve"
mkdir "$C6/lost"
printf 'acme/widget\t%s\n' "$C6/lost" >"$REG"
launch_refusal "lost nested checkout" "checkout root" "$W" pr ready 1
printf 'acme/widget\t%s\n' "$C6" >"$REG"
for origin in 'host:other/checkout.git' 'host:acme/%77idget' 'host:other/../acme/widget' $'host:acme/widget\n'; do
  cfg "$C6" remote.origin.url "$origin"
  GIT_DIR="$G4" launch_refusal "replaced checkout" "origin" "$W" pr ready 1
done
cfg "$C6" remote.origin.url "$ORIGIN"
cfg "$C6" --add remote.origin.url "$ORIGIN"
launch_refusal "two literal origins" "origin" "$W" pr ready 1
cfg "$C6" --unset-all remote.origin.url
cfg "$C6" remote.origin.url "$ORIGIN"
cp "$W/original-resolver" "$C6/.git/skadia-guard/bin/kit-resolve"
mark='# skadia-guard-registry: no repository registered'
for suffix in '' '\000\n' '\npartial' '\nmalformed\n'; do
  printf '%s%b' "$mark" "$suffix" >"$REG"
  launch_refusal "damaged marker" "malformed" "$W" pr ready 1
done
printf '%s\n' "$mark" >"$REG"
unprotected="$(clone unprotected)"
launch_refusal "marked active installation" "active installation" "$unprotected" pr ready 1
for dirs in "$C6 $unprotected" "$unprotected $C6"; do
  out="$(cd "${dirs% *}" && GIT_DIR="${dirs#* }/.git" gh pr ready 1)" && rc=0 || rc=$?
  check "marked registry: protected view reaches gate" test "$rc" -eq 0
  check "marked registry: protected view selects kit" contains "$out" "--kit-of $C6/.git -- pr ready 1"
done
GIT_DIR="$G4" launch_refusal "two protected views" "two protected" "$C6" pr ready 1
mv "$C6/.git/skadia-guard/bin/kit-resolve" "$W/absent"
launch_refusal "installed without resolver" "resolver" "$C6" pr ready 1
mv "$W/absent" "$C6/.git/skadia-guard/bin/kit-resolve"
chmod 600 "$C6/.git/skadia-guard/bin"
if [[ ! -x $C6/.git/skadia-guard/bin ]]; then
  launch_refusal "unsearchable directory" "resolver" "$C6" pr ready 1
fi
chmod 700 "$C6/.git/skadia-guard/bin"
mkdir "$W/probes"
cat >"$W/probes/git" <<'PROBE'
#!/bin/sh
case "$PROBE:$*" in
  fail:*--git-common-dir*) exit 128 ;;
  truncated:*--git-common-dir*) printf %s 'fatal: not a git repository (or any of the parent directories): .git' >&2; exit 128 ;;
  short:*--git-common-dir*) printf %s "$OTHER"; exit 0 ;;
  status:*--git-common-dir*) echo 'fatal: not a git repository (or any of the parent directories): .git' >&2; exit 1 ;;
  bad:*--git-common-dir*) echo "$OTHER"; exit 3 ;;
  nul:*--git-common-dir*) printf '%s\n\000' "$OTHER"; exit 0 ;;
  extra:*--git-common-dir*) printf '%s\n\n' "$OTHER"; exit 0 ;;
  top:*--show-toplevel*) exit 128 ;;
  origin:*remote.origin.url*) exit 128 ;;
esac
exec /usr/bin/git "$@"
PROBE
chmod +x "$W/probes/git"
for probe in fail short status bad truncated; do
  OTHER="$unprotected/.git" PROBE=$probe PATH="$W/probes:$PATH" launch_refusal "marked probe $probe" "cannot determine" "$C6" pr ready 1
done
cp "$W/ordinary" "$REG"
for probe in fail short bad nul extra top origin; do
  OTHER="$G4" PROBE=$probe PATH="$W/probes:$PATH" launch_refusal "registered probe $probe" "cannot verify" "$W" pr ready 1
done

# Registration: a checkout path with a tab is refused; concurrent installs
# cannot displace the existing registration.
TABDIR="$W/tab$(printf '\t')dir"
git clone -q "$ORIGIN" "$TABDIR" 2>/dev/null
out="$(install_in "$TABDIR" --gh --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
check "registry: a checkout path with a tab is refused" test "$rc" -ne 0
check "registry: the refusal names the reason" contains "$out" "tab or a line break"
check "registry: unchanged after the refusal" cmp -s "$W/reg.saved" "$REG"
for i in 1 2 3 4 5 6; do
  git clone -q --bare "$ORIGIN" "$W/remote/acme/p$i.git" 2>/dev/null
  git clone -q "$W/remote/acme/p$i.git" "$W/p$i" 2>/dev/null
  doctor_lists "$W/p$i"
done
pids=()
for i in 1 2 3 4 5 6; do
  install_in "$W/p$i" --gh --bin-dir "$BIN" >"$W/p$i.out" 2>&1 &
  pids+=($!)
done
for i in 1 2 3 4 5 6; do
  wait "${pids[i-1]}" && rc=0 || rc=$?
  check "registry: concurrent install $i refused" test "$rc" -eq 1
  check "registry: concurrent install $i names policy or lock" grep -Eq 'Only one guard policy is supported|cannot lock .*/gh' "$W/p$i.out"
  check "registry: concurrent install $i leaves no resolver" test ! -e "$W/p$i/.git/skadia-guard/bin/kit-resolve"
done
check "registry: the earlier line is kept alone" cmp "$W/reg.saved" "$REG"

# Uninstall with launcher.
install_in "$C4" --uninstall --bin-dir "$BIN" >/dev/null
check "uninstall: registry line removed" test -z "$(grep -v "^#" "$REG" || true)"
check "uninstall: emptied registry holds the marker" grep -qxF "# skadia-guard-registry: no repository registered" "$REG"
check "uninstall: launcher removed" test ! -e "$BIN/gh"
out="$(cd "$W" && "$W/bin3/gh" issue list)"
check "launcher: registry with only the uninstall marker passes through" test "$out" = "REAL-GH issue list"
for outside in "$W" "$unprotected" "$C4"; do
  : >"$GUARD_CLIENT_LOG"
  out="$(cd "$outside" && "$W/bin3/gh" pr ready 1)" && rc=0 || rc=$?
  check "completed uninstall: direct call exits 0" test "$rc" -eq 0
  check "completed uninstall: direct call received" test "$(cat "$GUARD_CLIENT_LOG")" = '3 pr ready 1'
done

# A broken checkout can produce the same diagnostic as a non-repository.
mkdir "$C6/subdir"
mv "$C6/.git/HEAD" "$W/head.saved"
PATH="$W/bin3:$PATH" launch_refusal "missing checkout metadata" "cannot determine" "$C6/subdir" pr ready 1
mv "$W/head.saved" "$C6/.git/HEAD"
chmod 600 "$C6/.git"
if [[ ! -x $C6/.git ]]; then
  PATH="$W/bin3:$PATH" launch_refusal "inaccessible checkout metadata" "cannot determine" "$C6/subdir" pr ready 1
fi
chmod 700 "$C6/.git"

# --- prune -------------------------------------------------------------------

C5="$(clone c5)"
install_in "$C5" >/dev/null
R5="$C5/.git/skadia-guard/bin/kit-resolve"
k_main="$("$R5" t)"
git -C "$C5" config skadia.guard.kitRef origin/kit-v1-old && k_old="$("$R5" t)"
git -C "$C5" config skadia.guard.kitRef origin/kit-v2 && k_v2="$("$R5" t)"
git -C "$C5" config skadia.guard.kitRef origin/kit-nopush && k_np="$("$R5" t)"
git -C "$C5" config skadia.guard.kitRef origin/kit-v3 && k_v3="$("$R5" t)"
touch -d '6 days ago' "$k_main.used"
touch -d '5 days ago' "$k_old.used"
touch -d '2 days ago' "$k_v2.used"
touch -d '4 days ago' "$k_v3.used"
touch -d '3 days ago' "$k_np.used"
mkdir "$C5/.git/skadia-guard/kit/.tmp.stale"
touch -d '2 hours ago' "$C5/.git/skadia-guard/kit/.tmp.stale"
git -C "$C5" config --unset skadia.guard.kitRef
install_in "$C5" --prune-kits >/dev/null
check "prune: current kit kept although its last use is the oldest" test -d "$k_main"
check "prune: the two most recently used kept (ordered by last use)" test -d "$k_v2" -a -d "$k_np"
check "prune: older kits removed" test ! -e "$k_old" -a ! -e "$k_old.used" -a ! -e "$k_v3"
check "prune: stale temporary directory removed" test ! -e "$C5/.git/skadia-guard/kit/.tmp.stale"
git -C "$C5" config skadia.guard.kitRef origin/kit-v1-old && k_old="$("$R5" t)"
git -C "$C5" config skadia.guard.kitRef origin/kit-v3 && k_v3="$("$R5" t)"
git -C "$C5" config --unset skadia.guard.kitRef
touch -d '1 hour ago' "$k_np.used"
touch -d '2 hours ago' "$k_v2.used"
touch -d '3 hours ago' "$k_v3.used"
touch -d '2 days ago' "$k_old.used"
install_in "$C5" --prune-kits >/dev/null
check "prune: a kit used within the last day is kept beyond the two most recent" test -d "$k_v3"
check "prune: a kit last used two days ago is removed" test ! -e "$k_old"

# --- generated scripts pass shellcheck ---------------------------------------

if command -v shellcheck >/dev/null 2>&1; then
  check "shellcheck: generated stub and resolver" \
    shellcheck -s sh "$C5/.git/hooks/pre-commit" "$R5"
  check "shellcheck: launcher" shellcheck -s bash "$LAUNCHER"
  check "shellcheck: installed launcher" shellcheck -s bash "$W/bin3/gh"
fi

# --- end to end: the real kit blocks a commit through the stub ----------------
# The kit's tracked files go onto a branch of a scratch clone; the private
# lists hold one invented term. The commit that adds it is stopped by the
# kit's pre-commit, run by the stub through the resolver.

E2E="$(clone e2e without-lists)"
git -C "$E2E" switch -q --orphan realkit
mkdir -p "$E2E/.githooks"
while IFS= read -r p; do cp -p "$ROOT/$p" "$E2E/.githooks/"; done < <(git -C "$ROOT" ls-files .githooks)
git -C "$E2E" add .githooks
git -C "$E2E" commit -q --no-verify -m "real kit"
git -C "$E2E" switch -q main
mkdir -p "$W/permissive"
cat >"$W/permissive/gitleaks" <<'EOF'
#!/bin/sh
if [ "$1 $2" = "git --staged" ]; then git diff --cached > /dev/null; fi
EOF
for t in shellcheck actionlint zizmor hadolint; do printf '#!/bin/sh\nexit 0\n' >"$W/permissive/$t"; done
chmod +x "$W/permissive"/*
E2E_TERM="$(printf 'zqvorlak %s' qelmorbasin)"
EP="$E2E/.git/skadia-guard/private"
mkdir -p "$EP" && chmod 700 "$EP"
printf '%s\n' "$E2E_TERM" >"$EP/terms.block.txt"
: >"$EP/words.block.txt"
: >"$EP/terms.allow.txt"
: >"$EP/paths.block.txt"
printf -- '-%s.0 -%s.0 -%s.0 -%s.0\n' 46 45 153 152 >"$EP/zones.tsv"
# the lists as intended: sealed, as strict mode requires
(cd "$E2E" && "$ROOT/.githooks/guard-scan" --seal-lists >/dev/null)
printf '# gitleaks configuration\n' >"$E2E/.gitleaks.toml"
git -C "$E2E" add .gitleaks.toml
git -C "$E2E" commit -q --no-verify -m "gitleaks configuration"
out="$(PATH="$W/permissive:$BASE_PATH" install_in "$E2E" --kit-ref refs/heads/realkit 2>&1)" && rc=0 || rc=$?
check "end to end: install with the real kit" test "$rc" -eq 0
[[ $rc -eq 0 ]] || printf '%s\n' "$out"
out="$(PATH="$W/permissive:$BASE_PATH" install_in "$E2E" --doctor 2>&1)" && rc=0 || rc=$?
check "end to end: doctor passes" test "$rc" -eq 0
check "end to end: doctor shows the engine's status line" \
  contains "$out" "note  guard-scan: legacy pattern list: 0 line(s) from 0 file(s)"
printf 'about %s\n' "$E2E_TERM" >"$E2E/notes.txt"
git -C "$E2E" add notes.txt
head_before="$(git -C "$E2E" rev-parse HEAD)"
out="$(PATH="$W/permissive:$BASE_PATH" git -C "$E2E" commit -q -m "docs: add notes" 2>&1)" && rc=0 || rc=$?
check "end to end: the real kit blocks the commit" test "$rc" -ne 0
check "end to end: no commit created" test "$(git -C "$E2E" rev-parse HEAD)" = "$head_before"
check "end to end: the kit names the rule" contains "$out" "private term"
printf 'plain words\n' >"$E2E/notes.txt"
git -C "$E2E" add notes.txt
out="$(PATH="$W/permissive:$BASE_PATH" git -C "$E2E" commit -q -m "docs: add notes" 2>&1)" && rc=0 || rc=$?
check "end to end: a clean commit passes" test "$rc" -eq 0
[[ $rc -eq 0 ]] || printf '%s\n' "$out"

# --- health checks in linked worktrees --------------------------------------

linked_env="$W/linked environment"
git -C "$E2E" worktree add -q -b linked-env "$linked_env"
mkdir -p "$linked_env/.githooks"
legacy="$linked_env/.githooks/private-patterns.local.re"
override="$linked_env/.githooks/config.local.sh"
printf 'zqlinkedterm\n# comment\n' >"$legacy"
printf '# local override\n' >"$override"
cp "$E2E/.git/config" "$W/env-config"
for location in main linked explicit; do
  case $location in
    main) args=("$E2E") ;;
    linked) args=("$linked_env" --quick) ;;
    explicit) args=("$W" --repo "$linked_env") ;;
  esac
  out="$(PATH="$W/permissive:$BASE_PATH" install_in "${args[@]}" --doctor --offline 2>&1)" && rc=0 || rc=$?
  check "doctor $location: exits 1" test "$rc" -eq 1
  check "doctor $location: names healthy main checkout" contains "$out" "ok    engine environment check (guard-scan --check-env): passed [$E2E]"
  check "doctor $location: names linked refusal" contains "$out" "FAIL  engine environment check (guard-scan --check-env) failed: guard-scan: strict mode: refusing to run while .githooks/config.local.sh exists. Remove it. [$linked_env]"
  check "doctor $location: linked file count even on failure" contains "$out" "note  legacy pattern file: $legacy exists (2 line(s))"
  check "doctor $location: main has no legacy file" contains "$out" "ok    legacy pattern file: none in $E2E/.githooks"
  check_not "doctor $location: no pattern text" contains "$out" zqlinkedterm
  check "doctor $location: unchanged config" cmp "$W/env-config" "$E2E/.git/config"
  check "doctor $location: override left in place" grep -Fxq '# local override' "$override"
done
rm "$override"
out="$(PATH="$W/permissive:$BASE_PATH" install_in "$E2E" --doctor --offline 2>&1)" && rc=0 || rc=$?
check "doctor linked: clean exit" test "$rc" -eq 0
check "doctor linked: repaired checkout passes" contains "$out" "ok    engine environment check (guard-scan --check-env): passed [$linked_env]"
check "doctor linked: verbose line identifies checkout" contains "$out" "note  guard-scan: legacy pattern list: 1 line(s) from 1 file(s) [$linked_env]"
check "doctor linked: main status distinct" contains "$out" "note  guard-scan: legacy pattern list: 0 line(s) from 0 file(s) [$E2E]"
rm "$legacy"
git -C "$E2E" worktree remove "$linked_env"

# --- the seal of existing private lists, with the real kit --------------------
# The installer never seals lists it finds: unsealed or differing lists stop
# the installation before strict mode is switched on, and the hooks and
# settings stay as they were.
SL_TERM="$(printf 'zqsiegel%s' tarnwort)"
seal_clone() { # name: a clone with the real kit on refs/heads/realkit and invented lists
  local c p
  c="$(clone "$1" without-lists)"
  git -C "$c" fetch -q "$E2E" realkit:realkit
  printf '# gitleaks configuration\n' >"$c/.gitleaks.toml"
  git -C "$c" add .gitleaks.toml
  git -C "$c" commit -q --no-verify -m "gitleaks configuration"
  p="$c/.git/skadia-guard/private"
  mkdir -p "$p" && chmod 700 "$p"
  printf '%s\n' "$SL_TERM" >"$p/terms.block.txt"
  : >"$p/words.block.txt"
  : >"$p/terms.allow.txt"
  : >"$p/paths.block.txt"
  printf -- '-%s.0 -%s.0 -%s.0 -%s.0\n' 46 45 153 152 >"$p/zones.tsv"
  printf '%s\n' "$c"
}
seal_install() { PATH="$W/permissive:$BASE_PATH" install_in "$1" --kit-ref refs/heads/realkit "${@:2}"; }
seal_kit() { (cd "$1" && "$ROOT/.githooks/guard-scan" "${@:2}"); }
SLU="$(seal_clone seal-unsealed)"
SLP="$SLU/.git/skadia-guard/private"
out="$(seal_install "$SLU" 2>&1)" && rc=0 || rc=$?
check "seal: unsealed lists, install exits non-zero" test "$rc" -ne 0
check "seal: unsealed lists, the message names the state" contains "$out" "the private lists in $SLP are not sealed"
check "seal: unsealed lists, the message gives the fix" contains "$out" "guard-scan --seal-lists"
check_not "seal: unsealed lists, no list content in the output" contains "$out" "$SL_TERM"
check_not "seal: unsealed lists, strict mode not switched on" test "$(cfg "$SLU" --get skadia.guard.strict || true)" = true
check_not "seal: unsealed lists, no stub placed" test -e "$SLU/.git/hooks/pre-commit"
check_not "seal: unsealed lists, the installer wrote no seal" test -e "$SLP/lists.seal"
seal_kit "$SLU" --seal-lists >/dev/null
out="$(seal_install "$SLU" 2>&1)" && rc=0 || rc=$?
check "seal: sealed lists, install succeeds" test "$rc" -eq 0
[[ $rc -eq 0 ]] || printf '%s\n' "$out"
check "seal: sealed lists, the closing check reports the seal" contains "$out" "ok    private lists: sealed"
out="$(PATH="$W/permissive:$BASE_PATH" install_in "$SLU" --doctor 2>&1)" && rc=0 || rc=$?
check "seal: sealed lists, doctor passes" test "$rc" -eq 0
# A busy configuration must not leave the repository without a hook.
locked="$(seal_clone locked)"
cfg "$locked" core.hooksPath .githooks
seal_kit "$locked" --seal-lists >/dev/null
seal_install "$locked" >/dev/null
head_before="$(git -C "$locked" rev-parse HEAD)"
cp "$locked/.git/config" "$W/locked-config"
for phase in before after; do
  if [[ $phase == after ]]; then
    echo busy >"$locked/.git/config.lock"
    out="$(install_in "$locked" --uninstall 2>&1)" && rc=0 || rc=$?
    check "busy uninstall: exits 1" test "$rc" -eq 1
    check "busy uninstall: names lock" contains "$out" "$locked/.git/config.lock"
    check "busy uninstall: lock untouched" test "$(cat "$locked/.git/config.lock")" = busy
    rm "$locked/.git/config.lock"
    check "busy uninstall: config unchanged" cmp "$W/locked-config" "$locked/.git/config"
    for h in pre-commit commit-msg pre-push post-checkout; do
      check "busy uninstall: $h remains" test -x "$locked/.git/hooks/$h"
    done
    check "busy uninstall: resolver remains" test -x "$locked/.git/skadia-guard/bin/kit-resolve"
  fi
  out="$(PATH="$W/permissive:$BASE_PATH" commit_in "$locked" "docs: $SL_TERM" 2>&1)" && rc=0 || rc=$?
  check "busy uninstall $phase: blocked" test "$rc" -eq 1
  check "busy uninstall $phase: private term" contains "$out" "private term"
  check "busy uninstall $phase: no commit" test "$(git -C "$locked" rev-parse HEAD)" = "$head_before"
done
check "busy uninstall: clean commit works" env PATH="$W/permissive:$BASE_PATH" git -C "$locked" commit -q --allow-empty -m "docs: update notes"
check "busy uninstall: retry succeeds" install_in "$locked" --uninstall
check "busy uninstall: retry restores path" test "$(cfg "$locked" core.hooksPath)" = .githooks
# a list cut short after the installation: doctor fails with the hint
printf 'zq\n' >"$SLP/terms.block.txt"
out="$(PATH="$W/permissive:$BASE_PATH" install_in "$SLU" --doctor 2>&1)" && rc=0 || rc=$?
check "seal: differing list, doctor exits 1" test "$rc" -eq 1
check "seal: differing list, doctor names it" contains "$out" "FAIL  private lists: guard-scan: private list terms.block.txt differs from the seal"
check "seal: differing list, doctor gives the fix" contains "$out" "after checking them run guard-scan --seal-lists"
# a re-installation over a differing list stops and keeps the hooks
stub_before="$(cat "$SLU/.git/hooks/pre-commit")"
out="$(seal_install "$SLU" 2>&1)" && rc=0 || rc=$?
check "seal: differing list, re-install exits non-zero" test "$rc" -ne 0
check "seal: differing list, re-install names the file" contains "$out" "terms.block.txt differs from the seal"
check "seal: differing list, the stubs stay" test "$(cat "$SLU/.git/hooks/pre-commit")" = "$stub_before"
check_not "seal: differing list, the installer did not seal again" \
  contains "$(seal_kit "$SLU" --check-seal 2>&1)" "match their seal"
# doctor without a seal outside strict mode still fails
rm "$SLP/lists.seal"
cfg "$SLU" skadia.guard.strict false
out="$(PATH="$W/permissive:$BASE_PATH" install_in "$SLU" --doctor 2>&1)" && rc=0 || rc=$?
check "seal: no seal, doctor exits 1" test "$rc" -eq 1
check "seal: no seal, doctor reports it" contains "$out" "FAIL  private lists: guard-scan: the private lists in $SLP are not sealed"
# uninstall leaves the seal alone
printf '%s\n' "$SL_TERM" >"$SLP/terms.block.txt"
seal_kit "$SLU" --seal-lists >/dev/null
seal_install "$SLU" >/dev/null 2>&1 || bad "seal: re-install after sealing"
install_in "$SLU" --uninstall >/dev/null
check "seal: uninstall keeps the seal" test -f "$SLP/lists.seal"
# mixed: some lists exist, the rest is missing; nothing is sealed for them
SLM="$(clone seal-mixed without-lists)"
git -C "$SLM" fetch -q "$E2E" realkit:realkit
mkdir -p "$SLM/.git/skadia-guard/private" && chmod 700 "$SLM/.git/skadia-guard/private"
printf '%s\n' "$SL_TERM" >"$SLM/.git/skadia-guard/private/terms.block.txt"
out="$(seal_install "$SLM" 2>&1)" && rc=0 || rc=$?
check "seal: some lists present, install exits non-zero" test "$rc" -ne 0
check "seal: some lists present, unsealed" contains "$out" "are not sealed"
check_not "seal: some lists present, the installer wrote no seal" test -e "$SLM/.git/skadia-guard/private/lists.seal"
# A full sealed set must still reach the committed configuration check.
SLN="$(clone seal-none without-lists)"
git -C "$SLN" fetch -q "$E2E" realkit:realkit
doctor_lists "$SLN"
rm "$SLN/.git/skadia-guard/private/lists.seal"
seal_kit "$SLN" --seal-lists >/dev/null
out="$(seal_install "$SLN" 2>&1)" && rc=0 || rc=$?
check "fresh install: missing committed configuration exits 1" test "$rc" -eq 1
check "fresh install: names missing configuration" contains "$out" "FAIL  engine environment check (guard-scan --check-env) failed: guard-scan: strict mode: .gitleaks.toml is missing in HEAD"
check "fresh install: missing configuration leaves no stub" test ! -e "$SLN/.git/hooks/pre-commit"
PN="$SLN/.git/skadia-guard/private"
mv "$PN" "$W/full-set"
cp "$E2E/.gitleaks.toml" "$SLN/"
git -C "$SLN" add .gitleaks.toml
git -C "$SLN" commit -q -m "gitleaks configuration"
out="$(seal_install "$SLN" 2>&1)" && rc=0 || rc=$?
check "seal: initial install without lists exits 1" test "$rc" -eq 1
check "seal: initial install names missing source" contains "$out" "terms.block.txt missing in $PN"
for lf in words.block.txt terms.allow.txt paths.block.txt zones.tsv; do
  check "seal: initial install also names $lf" contains "$out" "$lf missing in $PN"
done
check "seal: initial install keeps engine diagnostic" contains "$out" "guard-scan: the private lists in $PN are not sealed"
check_not "seal: no lists yet, no seal written" test -e "$PN/lists.seal"
check_not "seal: no stub on initial refusal" test -e "$SLN/.git/hooks/pre-commit"
check_not "seal: no initial record" cfg "$SLN" --get skadia.guard.installRecord
cp "$W/full-set/"{*.txt,zones.tsv,lists.seal} "$PN/"
seal_install "$SLN" >/dev/null
cp "$SLN/.git/config" "$W/sealed-config"
mv "$PN"/*.txt "$PN/zones.tsv" "$W/moved-lists/"
out="$(seal_install "$SLN" 2>&1)" && rc=0 || rc=$?
check "seal: all sources removed, reinstall exits 1" test "$rc" -eq 1
check "seal: all sources removed, identifies loss" contains "$out" "terms.block.txt is missing, but the seal records it"
check "seal: lost sources leave config unchanged" cmp "$W/sealed-config" "$SLN/.git/config"
check "seal: lost sources leave seal unchanged" cmp "$W/full-set/lists.seal" "$PN/lists.seal"
rm "$PN/lists.seal"
cp "$W/full-set/"{terms.block.txt,words.block.txt,zones.tsv} "$PN/"
out="$(seal_install "$SLN" --doctor --offline 2>&1)" && rc=0 || rc=$?
check "seal: unsealed subset, doctor exits 1" test "$rc" -eq 1
check "seal: unsealed subset, doctor keeps engine diagnostic" contains "$out" "guard-scan: the private lists in $PN are not sealed"
for lf in terms.allow.txt paths.block.txt; do
  check "seal: unsealed subset, doctor names $lf" contains "$out" "$lf missing in $PN"
done
check_not "seal: unsealed subset, doctor excludes present source" contains "$out" "terms.block.txt missing in $PN"
check_not "seal: unsealed subset, doctor writes no seal" test -e "$PN/lists.seal"
check "seal: unsealed subset, doctor keeps config" cmp "$W/sealed-config" "$SLN/.git/config"
for lf in terms.allow.txt paths.block.txt; do
  cp "$W/full-set/"{*.txt,zones.tsv,lists.seal} "$PN/"
  rm "$PN/$lf"
  seal_kit "$SLN" --seal-lists >/dev/null
  for mode in install doctor; do
    opts=()
    if [[ $mode == doctor ]]; then opts=(--doctor --offline); fi
    out="$(seal_install "$SLN" "${opts[@]}" 2>&1)" && rc=0 || rc=$?
    check "seal: $mode refuses sealed subset without $lf" test "$rc" -eq 1
    check "seal: $mode names $lf" contains "$out" "$lf missing in $PN"
    check "seal: $mode keeps config without $lf" cmp "$W/sealed-config" "$SLN/.git/config"
  done
done
cp "$W/full-set/"{*.txt,zones.tsv,lists.seal} "$PN/"
check "seal: restored set passes" seal_install "$SLN" --doctor --offline

# --- scripts/setup.sh keeps core.hooksPath unset for an installed guard ------
# The hook activation of setup.sh is a function; it runs here on scratch
# repositories with the output helpers replaced.
SETUP_FN="$W/activate_git_hooks.sh"
sed -n '/^activate_git_hooks() {$/,/^}$/p' "$ROOT/scripts/lib/setup/system.sh" >"$SETUP_FN"
check "setup.sh: the hook activation is a function" grep -q '^activate_git_hooks() {$' "$SETUP_FN"
setup_hooks() { # root
  (
    info() { printf 'info %s\n' "$*"; }
    ok() { printf 'ok %s\n' "$*"; }
    warn() { printf 'warn %s\n' "$*"; }
    skipped() { printf 'skipped %s\n' "$*"; }
    # shellcheck source=/dev/null
    source "$SETUP_FN"
    activate_git_hooks "$1"
  ) 2>&1
}
hooks_path_of() { git -C "$1" config --get core.hooksPath || true; }
SH="$W/setup-hooks"
git init -q "$SH"
mkdir -p "$SH/.githooks"
for h in pre-commit public-content-guard commit-msg; do
  printf '#!/bin/sh\nexit 0\n' >"$SH/.githooks/$h"
  chmod +x "$SH/.githooks/$h"
done
git -C "$SH" add .githooks
git -C "$SH" commit -q --no-verify -m hooks
out="$(setup_hooks "$SH")"
check "setup.sh: without the guard, core.hooksPath is set" test "$(hooks_path_of "$SH")" = .githooks
check "setup.sh: without the guard, says so" contains "$out" "git hooks activated"
git -C "$SH" config --unset core.hooksPath
cfg "$SH" skadia.guard.installRecord true
out="$(setup_hooks "$SH")"
check "setup.sh: installed guard, core.hooksPath stays unset" test -z "$(hooks_path_of "$SH")"
check "setup.sh: installed guard, says so" contains "$out" "installed by scripts/dev/install-guard.sh; core.hooksPath stays unset"
git -C "$SH" worktree add -q "$W/setup-hooks-wt" -b setup-wt
out="$(setup_hooks "$W/setup-hooks-wt")"
check "setup.sh: installed guard, from a linked worktree, core.hooksPath stays unset" test -z "$(hooks_path_of "$W/setup-hooks-wt")"
check "setup.sh: installed guard, from a linked worktree, says so" contains "$out" "core.hooksPath stays unset"
git -C "$SH" config core.hooksPath .githooks
out="$(setup_hooks "$SH")"
check "setup.sh: installed guard with core.hooksPath set: left as it is" test "$(hooks_path_of "$SH")" = .githooks
check "setup.sh: installed guard with core.hooksPath set: warns" contains "$out" "git ignores the hooks scripts/dev/install-guard.sh installed"
check "setup.sh: installed guard with core.hooksPath set: names the fix" contains "$out" "scripts/dev/install-guard.sh --doctor"
# The repository installed above with the real kit.
out="$(setup_hooks "$E2E")"
check "setup.sh: after install-guard.sh, core.hooksPath stays unset" test -z "$(hooks_path_of "$E2E")"
out="$(PATH="$W/permissive:$BASE_PATH" install_in "$E2E" --doctor 2>&1)" && rc=0 || rc=$?
check "setup.sh: after install-guard.sh, the doctor still passes" test "$rc" -eq 0

# The installed gate owns read classification even when policy is unavailable.
export PATH="$BIN:$REALBIN:$W/permissive:$BASE_PATH"
install_in "$E2E" --gh --bin-dir "$BIN" >/dev/null
cp "$REG" "$W/complete-reg"
for state in stale multiple missing; do
  reason="origin"
  case $state in
    stale) printf 'acme/stale\t%s\n' "$W/seed" >"$REG" ;;
    multiple)
      cat "$W/complete-reg" >>"$REG"
      reason="more than one repository is registered. Only one guard policy is supported." ;;
    missing) rm "$REG"; reason='is missing' ;;
  esac
  for read_call in 'pr view 1 -R acme/widget' 'api repos/acme/widget/issues -X GET'; do
    read -ra args <<<"$read_call"
    : >"$GUARD_CLIENT_LOG"
    out="$(gh "${args[@]}" 2>&1)" && rc=0 || rc=$?
    check "$state: read passes" test "$rc" -eq 0
    check "$state: read reaches client" test "$(cat "$GUARD_CLIENT_LOG")" = "${#args[@]} $read_call"
  done
  launch_refusal "$state: clean write" "$reason" "$W" pr ready 1
  launch_refusal "$state: GET with field" "$reason" "$W" api repos/acme/widget/issues -X GET -f body=ordinary
done
cp "$W/complete-reg" "$REG"
: >"$GUARD_CLIENT_LOG"
out="$(gh issue comment 1 -b "$E2E_TERM" 2>&1)" && rc=0 || rc=$?
check "launcher: blocked write exits 1" test "$rc" -eq 1
check "launcher: blocked write names rule" contains "$out" "[private-term] argument 5"
check "launcher: blocked write sends nothing" test ! -s "$GUARD_CLIENT_LOG"
check "launcher: clean write" gh issue comment 1 -b ordinary
check "launcher: clean write received" test "$(cat "$GUARD_CLIENT_LOG")" = '5 issue comment 1 -b ordinary'

# Transport rewrites must leave the registered project unchanged.
rewrite=url.host:acme/widget.git.insteadOf
cfg "$E2E" "$rewrite" "$ORIGIN"
check "rewrite: effective address" test "$(git -C "$E2E" remote get-url origin)" = host:acme/widget.git
: >"$GUARD_CLIENT_LOG"
check "rewrite: clean write" gh issue comment 1 -b ordinary
check "rewrite: delivered once" test "$(cat "$GUARD_CLIENT_LOG")" = '5 issue comment 1 -b ordinary'
: >"$GUARD_CLIENT_LOG"
out="$(gh issue comment 1 -b "$E2E_TERM" 2>&1)" && rc=0 || rc=$?
check "rewrite: private write exits 1" test "$rc" -eq 1
check "rewrite: private rule" contains "$out" "[private-term] argument 5"
check "rewrite: private write stays local" test ! -s "$GUARD_CLIENT_LOG"
out="$(install_in "$E2E" --doctor --offline 2>&1)" && rc=0 || rc=$?
check "rewrite: doctor passes" test "$rc" -eq 0
check "rewrite: doctor verifies registration" contains "$out" "ok    gh launcher: $BIN/gh ahead of $REALBIN/gh, repository registered"
cfg "$E2E" url.second:.insteadOf host:
launch_refusal "second rewrite" "cannot verify origin of checkout $E2E" "$W" pr ready 1
out="$(install_in "$E2E" --doctor --offline 2>&1)" && rc=0 || rc=$?
check "second rewrite: doctor exits 1" test "$rc" -eq 1
check "second rewrite: origin error" contains "$out" "FAIL  gh launcher: cannot verify origin"
cfg "$E2E" --unset url.second:.insteadOf
cfg "$E2E" --unset "$rewrite"
for project in other/widget acme/replaced; do
  key="url.host:$project.git.insteadOf"
  cfg "$E2E" "$key" "$ORIGIN"
  launch_refusal "rewrite to $project" "cannot verify origin of checkout $E2E" "$W" pr ready 1
  cp "$E2E/.git/config" "$W/rewrite-config"
  for mode in --doctor --gh; do
    out="$(install_in "$E2E" "$mode" --offline --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
    check "rewrite to $project: $mode exits 1" test "$rc" -eq 1
    check "rewrite to $project: $mode origin error" contains "$out" "cannot verify origin"
    check "rewrite to $project: $mode unchanged config" cmp "$E2E/.git/config" "$W/rewrite-config"
    check "rewrite to $project: $mode unchanged registry" cmp "$REG" "$W/complete-reg"
  done
  if [[ $project == acme/replaced ]]; then
    check "rewrite: removal independent of effective address" install_in "$E2E" --uninstall
    check "rewrite: launcher removed" test ! -e "$BIN/gh"
    check "rewrite: ownership record removed" test ! -e "$REG.launcher"
    check "rewrite: registration cleared" grep -Fxq "$mark" "$REG"
    check_not "rewrite: local record cleared" cfg "$E2E" --get skadia.guard.installRecord
  fi
  cfg "$E2E" --unset "$key"
done
cfg "$E2E" "$rewrite" "$ORIGIN"
check "rewrite: install launcher" install_in "$E2E" --gh --kit-ref refs/heads/realkit --bin-dir "$BIN"
check "rewrite: expected registration" cmp "$REG" "$W/complete-reg"
cfg "$E2E" --unset "$rewrite"
install_in "$E2E" --uninstall --bin-dir "$BIN" >/dev/null
export PATH="$BIN:$REALBIN:$TOOLS:$BASE_PATH"

# GIT_CONFIG redirects plain `git config` reads and writes; the activation
# still reads and writes the repository's own config and judges an
# installed guard by the hook directory git really uses.
SH2="$W/setup-hooks2"
git init -q "$SH2"
mkdir -p "$SH2/.githooks"
cp -p "$SH/.githooks"/* "$SH2/.githooks/"
: >"$W/setup-redirect.cfg"
out="$(GIT_CONFIG="$W/setup-redirect.cfg" setup_hooks "$SH2")"
check "setup.sh: with GIT_CONFIG set, core.hooksPath lands in the repository config" test "$(hooks_path_of "$SH2")" = .githooks
check "setup.sh: with GIT_CONFIG set, the redirected file stays untouched" test ! -s "$W/setup-redirect.cfg"
git -C "$SH2" config --unset core.hooksPath || true
cfg "$SH2" skadia.guard.installRecord true
: >"$W/setup-redirect2.cfg"
git config --global core.hooksPath "$W/global-hooks"
out="$(GIT_CONFIG="$W/setup-redirect2.cfg" setup_hooks "$SH2")"
git config --global --unset core.hooksPath
check "setup.sh: installed guard, global core.hooksPath hidden by GIT_CONFIG: warns" \
  contains "$out" "git ignores the hooks scripts/dev/install-guard.sh installed"
check_not "setup.sh: installed guard, global core.hooksPath hidden by GIT_CONFIG: not reported as unset" \
  contains "$out" "core.hooksPath stays unset"

# Repository discovery and routing must use the requested checkout.
cfg "$SH2" --unset skadia.guard.installRecord
cfg "$SH2" core.hooksPath .other
cp "$SH2/.git/config" "$W/foreign-config"
cp "$SH/.git/config" "$W/installed-config"
out="$(GIT_DIR="$SH2/.git" GIT_COMMON_DIR="$SH2/.git" GIT_WORK_TREE="$SH2" \
  GIT_CONFIG="$W/setup-redirect.cfg" setup_hooks "$SH")" && rc=0 || rc=$?
check "setup selectors: warns for the installed checkout" contains "$out" "git ignores the hooks"
check "setup selectors: warning returns normally" test "$rc" -eq 0
check "setup selectors: unrelated config intact" cmp "$W/foreign-config" "$SH2/.git/config"
check "setup selectors: requested config intact" cmp "$W/installed-config" "$SH/.git/config"
check "setup selectors: redirected config untouched" test ! -s "$W/setup-redirect.cfg"

cfg "$SH2" --unset core.hooksPath
cfg "$SH2" skadia.guard.installRecord ''
cp "$SH2/.git/config" "$W/empty-record"
out="$(setup_hooks "$SH2")" && rc=0 || rc=$?
check "setup empty record: preserves installed route" cmp "$W/empty-record" "$SH2/.git/config"
check "setup empty record: no activation" contains "$out" "core.hooksPath stays unset"
check "setup empty record: returns normally" test "$rc" -eq 0
cfg "$SH2" --unset-all core.hooksPath || [[ $? == 5 ]]
cfg "$SH2" skadia.guard.installRecord true
mkdir "$W/setup-errors"
cat >"$W/setup-errors/git" <<'GIT'
#!/bin/sh
case "$STOP_READ:$*" in
  common:*--git-common-dir*|record:*skadia.guard.installRecord*|path:*'--get core.hooksPath'*) exit 3 ;;
esac
exec /usr/bin/git "$@"
GIT
chmod +x "$W/setup-errors/git"
for read_at in common record path; do
  cp "$SH2/.git/config" "$W/config-before"
  out="$(STOP_READ="$read_at" PATH="$W/setup-errors:$PATH" setup_hooks "$SH2")" && rc=0 || rc=$?
  check "setup $read_at: read error exits 1" test "$rc" -eq 1
  check "setup $read_at: failed lookup named" contains "$out" "cannot read $read_at"
  check "setup $read_at: no write" cmp "$W/config-before" "$SH2/.git/config"
  cp "$W/config-before" "$SH2/.git/config"
done
git config --file "$W/setup-redirect.cfg" core.hooksPath testing-only
cfg "$SH2" core.hooksPath .other
out="$(GIT_CONFIG="$W/setup-redirect.cfg" setup_hooks "$SH2")" && rc=0 || rc=$?
check "setup advice: warning returns normally" test "$rc" -eq 0
check "setup advice: names real override" contains "$out" ".other"
check_not "setup advice: avoids redirected query" contains "$out" "git config --show-origin"
check_not "setup advice: avoids redirected edit" contains "$out" "git config --unset"
cfg "$SH2" core.hooksPath .git/hooks
cp "$SH2/.git/config" "$W/config-before"
out="$(GIT_CONFIG="$W/setup-redirect.cfg" setup_hooks "$SH2")" && rc=0 || rc=$?
check "setup explicit default path: warning returns normally" test "$rc" -eq 0
check "setup explicit default path: strict conflict" contains "$out" "strict mode rejects core.hooksPath"
check_not "setup explicit default path: no success" contains "$out" "stays unset"
check "setup explicit default path: no write" cmp "$W/config-before" "$SH2/.git/config"
check_not "setup advice: no unscoped edit" contains "$out" "git config --unset"
check "setup advice: redirected file intact" test "$(git config --file "$W/setup-redirect.cfg" core.hooksPath)" = testing-only
cfg "$SH2" --unset skadia.guard.installRecord
cfg "$SH2" --unset core.hooksPath
cfg "$SH2" extensions.worktreeConfig true
git -C "$SH2" config --worktree core.hooksPath .alternate
cp "$SH2/.git/config" "$W/config-before"
out="$(setup_hooks "$SH2")" && rc=0 || rc=$?
check "setup worktree override: warning returns normally" test "$rc" -eq 0
check "setup worktree override: warns" contains "$out" ".alternate"
check_not "setup worktree override: no success" contains "$out" "git hooks activated"
check "setup worktree override: no write" cmp "$W/config-before" "$SH2/.git/config"
git -C "$SH2" config --worktree --unset core.hooksPath
out="$(GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.hooksPath GIT_CONFIG_VALUE_0=.githooks setup_hooks "$SH2")" && rc=0 || rc=$?
check "setup transient path: warning returns normally" test "$rc" -eq 0
check "setup transient path: warns" contains "$out" "command"
check_not "setup transient path: no success" contains "$out" "skipped"
check "setup transient path: no write" cmp "$W/config-before" "$SH2/.git/config"
check "setup clean retry: succeeds" setup_hooks "$SH2"
check "setup clean retry: persisted" test "$(cfg "$SH2" core.hooksPath)" = .githooks

# --- an installation that stops keeps the previous hooks ----------------------

A1="$(clone a1)"
git -C "$A1" config core.hooksPath .githooks
mkdir -p "$A1/.git/skadia-guard"
: >"$A1/.git/skadia-guard/bin"
out="$(install_in "$A1" --email a@example.invalid 2>&1)" && rc=0 || rc=$?
check "stopped install (resolver directory blocked): exits non-zero" test "$rc" -ne 0
check "stopped install (resolver directory blocked): core.hooksPath still set" \
  test "$(git -C "$A1" config --get core.hooksPath || true)" = .githooks
check "stopped install (resolver directory blocked): no stub written" test ! -e "$A1/.git/hooks/pre-commit"
check "stopped install (resolver directory blocked): no guard setting written" \
  test -z "$(cfg "$A1" --get-regexp '^skadia\.guard\.' || true)"
rm -f "$A1/.git/skadia-guard/bin"
# The last step, removing core.hooksPath, fails: everything before it is
# undone, including a foreign hook moved aside by --force.
FAILUNSET="$W/failunset"
mkdir -p "$FAILUNSET"
cat >"$FAILUNSET/git" <<EOF
#!/bin/sh
u=0
for a in "\$@"; do
  case \$a in
    --unset-all) u=1 ;;
    core.hooksPath)
      if [ \$u = 1 ]; then
        cmp "$W/foreign" .git/hooks/pre-commit.pre-guard &&
          grep -q '^# skadia-guard-stub' .git/hooks/pre-commit &&
          test -x .git/hooks/pre-commit &&
          test -x .git/skadia-guard/bin/kit-resolve &&
          echo 'activation checkpoint' >&2
        exit 1
      fi ;;
  esac
done
exec $(command -v git) "\$@"
EOF
chmod +x "$FAILUNSET/git"
A2="$(clone a2)"
git -C "$A2" config core.hooksPath .githooks
cfg "$A2" skadia.guard.strict false
printf '#!/bin/sh\necho foreign\n' >"$A2/.git/hooks/pre-commit"
chmod +x "$A2/.git/hooks/pre-commit"
cp "$A2/.git/hooks/pre-commit" "$W/foreign"
out="$(PATH="$FAILUNSET:$PATH" install_in "$A2" --email a@example.invalid --force --kit-ref origin/kit-v2 2>&1)" && rc=0 || rc=$?
check "stopped install (activation fails): exits 1" test "$rc" -eq 1
check "stopped install (activation fails): backup, stub and resolver in place" contains "$out" "activation checkpoint"
check "stopped install (activation fails): core.hooksPath still set" \
  test "$(git -C "$A2" config --get core.hooksPath || true)" = .githooks
check "stopped install (activation fails): the foreign hook is back in place" cmp "$W/foreign" "$A2/.git/hooks/pre-commit"
check "stopped install (activation fails): no resolver left" test ! -e "$A2/.git/skadia-guard/bin/kit-resolve"
check "stopped install (activation fails): no .pre-guard file left" test ! -e "$A2/.git/hooks/pre-commit.pre-guard"
for h in commit-msg pre-push post-checkout; do
  check "stopped install (activation fails): no $h stub left" test ! -e "$A2/.git/hooks/$h"
done
check "stopped install (activation fails): guard settings as before" \
  test "$(cfg "$A2" --get-regexp '^skadia\.guard\.' || true)" = "skadia.guard.strict false"
check "stopped install (activation fails): reason printed" contains "$out" "the previous hooks and settings are back in place"
out="$(install_in "$A2" --email a@example.invalid --force 2>&1)" && rc=0 || rc=$?
check "stopped install: a later installation completes" test "$rc" -eq 0
reset_log
check "stopped install: retry hook exits 0" git -C "$A2" hook run pre-commit
check "stopped install: retry runs the default kit" log_has "v1 pre-commit"
check "stopped install: retry removes the old path" test -z "$(git -C "$A2" config --get core.hooksPath || true)"
check "stopped install: a later installation remembers the first core.hooksPath" \
  test "$(cfg "$A2" --get skadia.guard.previousHooksPath)" = .githooks

# --- uninstall ownership ------------------------------------------------------
U0="$(clone owner)"
cfg "$U0" skadia.guard.strict true
cfg "$U0" skadia.guard.allowedEmail keep@example.invalid
cp "$U0/.git/config" "$W/never-installed"
check "uninstall: never installed succeeds" install_in "$U0" --uninstall
check "uninstall: never installed leaves config unchanged" cmp "$W/never-installed" "$U0/.git/config"
cfg "$U0" skadia.guard.strict true
# Detect registry discovery even when the file contents would stay unchanged.
mkdir -p "$W/scope" "$W/scope-bin" "$W/scope-config/skadia-guard"
cat >"$W/scope/readlink" <<EOF_PATH
#!/bin/sh
for arg do
  case \$arg in */skadia-guard/repos) echo touched >>"$W/lookups" ;; esac
done
exec $(command -v readlink) "\$@"
EOF_PATH
chmod +x "$W/scope/readlink"
scope_run() {
  PATH="$W/scope:$PATH" XDG_CONFIG_HOME="$W/scope-config" install_in "$U0" --bin-dir "$W/scope-bin" "$@"
}
scope_reg="$W/scope-config/skadia-guard/repos"
printf 'acme/widget\t%s\n' "$U0" >"$scope_reg"
printf '#!/bin/sh\n# skadia-guard-gh-launcher\nregistry=\047%s\047\n' "$scope_reg" >"$W/scope-bin/gh"
cp "$W/scope-bin/gh" "$W/launcher-before"
cp "$scope_reg" "$W/registry-before"
check "hooks only: install succeeds" scope_run
check "hooks only: no registry lookup at install" test ! -e "$W/lookups"
check "hooks only: uninstall succeeds" scope_run --uninstall
check "hooks only: original strict mode restored" test "$(cfg "$U0" skadia.guard.strict)" = true
cp "$U0/.git/config" "$W/after-uninstall"
check "uninstall: retry succeeds" scope_run --uninstall
check "uninstall: retry preserves strict and identity" cmp "$W/after-uninstall" "$U0/.git/config"
check "hooks only: no registry lookup on uninstall" test ! -e "$W/lookups"
check "hooks only: registry unchanged" cmp "$W/registry-before" "$scope_reg"
check "hooks only: launcher unchanged" cmp "$W/launcher-before" "$W/scope-bin/gh"
check "hooks only: no registry lock" test ! -e "$scope_reg.lock"

# --- activation and rollback --------------------------------------------------
# Compare the complete configuration and every routing file, including mode.
routing_state() {
  local f
  for f in "$1/.git/config" "$1/.git/hooks/"{pre-commit,commit-msg,pre-push,post-checkout}{,.pre-guard} \
    "$1/.git/skadia-guard/bin/kit-resolve" "$BIN/gh" "$REG" "$REG.launcher"; do
    if [[ -f $f ]]; then
      stat -c '%a %n' "$f"
      sha256sum "$f"
    elif [[ -e $f || -L $f ]]; then
      printf 'other %s\n' "$f"
    fi
  done
}
same_route() {
  check "$1: previous routing intact" test "$(routing_state "$2")" = "$before"
  check "$1: no leftover config lock" test ! -e "$2/.git/config.lock"
}
# A second operation inside the setup write must not overtake setup.
race_root="$(clone lock-main)"
cp "$SH/.githooks/public-content-guard" "$race_root/.githooks/"
git -C "$race_root" worktree add -q "$W/lock-linked" -b lock-linked
mkdir "$W/interleave"
cat >"$W/interleave/git" <<'GIT'
#!/bin/sh
case "$*" in
  *' core.hooksPath .githooks')
    PATH=/usr/bin:/bin bash "$NESTED_INSTALL" --repo "$NESTED_ROOT" >"$NESTED_OUT" 2>&1
    echo "$?" >"$NESTED_OUT.status" ;;
esac
exec /usr/bin/git "$@"
GIT
chmod +x "$W/interleave/git"
out="$(NESTED_INSTALL="$INSTALL" NESTED_ROOT="$W/lock-linked" NESTED_OUT="$W/nested" \
  PATH="$W/interleave:$PATH" setup_hooks "$race_root")" && rc=0 || rc=$?
check "setup serialization: outer setup succeeds" test "$rc" -eq 0
check "setup serialization: nested install exits 1" test "$(cat "$W/nested.status")" = 1
check "setup serialization: nested install names lock" grep -qF "cannot lock $race_root/.git" "$W/nested"
check "setup serialization: checkout path persisted" test "$(cfg "$race_root" core.hooksPath)" = .githooks
check_not "setup serialization: no nested installation" cfg "$race_root" --get skadia.guard.installRecord
check_not "setup serialization: no nested stub" test -e "$race_root/.git/hooks/pre-commit"
check "setup serialization: retry installs" install_in "$race_root"
before="$(routing_state "$race_root")"
exec {held}<"$race_root/.git"
flock -n "$held"
for op in setup install uninstall doctor; do
  case $op in
    setup) out="$(setup_hooks "$race_root")" && rc=0 || rc=$? ;;
    install) out="$(install_in "$W/lock-linked" --kit-ref origin/kit-v2 2>&1)" && rc=0 || rc=$? ;;
    doctor) out="$(install_in "$W/lock-linked" --doctor --offline 2>&1)" && rc=0 || rc=$? ;;
    uninstall) out="$(install_in "$W/lock-linked" --uninstall 2>&1)" && rc=0 || rc=$? ;;
  esac
  check "busy $op: exits 1" test "$rc" -eq 1
  check "busy $op: names common directory" contains "$out" "cannot lock $race_root/.git"
  same_route "busy $op" "$race_root"
done
exec {held}<&-
check "setup serialization: retry uninstall" install_in "$W/lock-linked" --uninstall
check "setup serialization: checkout path restored" test "$(cfg "$race_root" core.hooksPath)" = .githooks

A3="$(clone a3)"
cfg "$A3" core.hooksPath .githooks
mkdir -p "$A3/.git/skadia-guard/bin/kit-resolve"
before="$(routing_state "$A3")"
out="$(install_in "$A3" 2>&1)" && rc=0 || rc=$?
check "resolver obstruction: exits 1" test "$rc" -eq 1
check "resolver obstruction: names destination" contains "$out" "$A3/.git/skadia-guard/bin/kit-resolve"
same_route "resolver obstruction" "$A3"
check "resolver obstruction: no nested executable" test -z "$(ls -A "$A3/.git/skadia-guard/bin/kit-resolve")"
rm -rf "$A3/.git/skadia-guard/bin/kit-resolve"
before="$(routing_state "$A3")"
out="$(install_in "$A3" --kit-ref nonexistent 2>&1)" && rc=0 || rc=$?
check "missing replacement: exits 1" test "$rc" -eq 1
check "missing replacement: names ref" contains "$out" "kit ref 'nonexistent' does not resolve"
same_route "missing replacement" "$A3"
reset_log
check "missing replacement: checkout hook works" git -C "$A3" hook run pre-commit
check "missing replacement: checkout hook ran" log_has "v1 pre-commit"
pin="$(git -C "$A3" rev-parse origin/kit-v2)"
check "immutable kit: installs" install_in "$A3" --kit-ref "$pin"
check "immutable kit: exact id retained" test "$(cfg "$A3" skadia.guard.kitRef)" = "$pin"
reset_log
check "immutable kit: hook works" git -C "$A3" hook run pre-commit
check "immutable kit: selected version ran" log_has "v2 pre-commit"
doctor_lists "$A3"
before="$(routing_state "$A3")"
out="$(GUARD_TEST_CHECK_ENV=2 install_in "$A3" --kit-ref main 2>&1)" && rc=0 || rc=$?
check "closing check: exits 1" test "$rc" -eq 1
check "closing check: names failing kit" contains "$out" "FAIL  engine environment check (guard-scan --check-env) failed: check-env v1"
same_route "closing check" "$A3"

foreign_checkout() {
  A4="$(clone "$1")"
  cfg "$A4" core.hooksPath .githooks
  cp "$W/foreign" "$A4/.git/hooks/pre-commit"
  chmod +x "$A4/.git/hooks/pre-commit"
  before="$(routing_state "$A4")"
}
foreign_checkout a4
out="$(PATH="$FAILUNSET:$PATH" install_in "$A4" --gh --bin-dir "$BIN" --force 2>&1)" && rc=0 || rc=$?
check "launcher activation: exits 1" test "$rc" -eq 1
check "launcher activation: reached unset" contains "$out" "activation checkpoint"
same_route "launcher activation" "$A4"

FAULT="$W/fault"
mkdir -p "$FAULT"
cat >"$FAULT/git" <<'GIT'
#!/bin/sh
case "$FAULT_AT:$*" in
  snapshot:*' -z --get-regexp '*) echo 'snapshot read failed' >&2; exit 3 ;;
  record:*' --unset-all skadia.guard.installRecord') echo 'record write failed' >&2; exit 1 ;;
  signal:*' --unset-all core.hooksPath')
    echo 'interrupting activation' >&2
    kill -"$SIGNAL" "$PPID"
    exit 0 ;;
esac
exec /usr/bin/git "$@"
GIT
cat >"$FAULT/mv" <<'MOVE'
#!/bin/sh
for last do :; done
case "$FAULT_AT:$last" in
  rollback:*/config)
    case "$*" in
      *config.save.*/original*)
        flock -n -E 42 .git true
        if [ "$?" = 42 ]; then echo 'rollback holds repository lock' >&2; fi
        echo 'restore failed' >&2
        exit 1 ;;
    esac ;;
  published:*/gh)
    /usr/bin/mv "$@" || exit 1
    echo 'interrupting launcher' >&2
    kill -TERM "$PPID"
    exit 0 ;;
  launcher:*/gh|remove:*/hooks/pre-commit)
    if [ ! -e "$FAULT_ONCE" ]; then
      : >"$FAULT_ONCE"
      echo "failed rename: $last" >&2
      exit 1
    fi ;;
  move:*/hooks/pre-commit.pre-guard)
    /usr/bin/mv "$@" || exit 1
    echo 'interrupting move' >&2
    kill -TERM "$PPID"
    exit 0 ;;
esac
exec /usr/bin/mv "$@"
MOVE
chmod +x "$FAULT/git" "$FAULT/mv"
fault_run() {
  local point=$1
  shift
  FAULT_AT="$point" FAULT_ONCE="$W/$point.once" PATH="$FAULT:$PATH" install_in "$@"
}
for sig in TERM HUP INT; do
  foreign_checkout "stop-$sig"
  case $sig in TERM) expected=143 ;; HUP) expected=129 ;; INT) expected=130 ;; esac
  out="$(SIGNAL="$sig" fault_run signal "$A4" --force 2>&1)" && rc=0 || rc=$?
  check "activation $sig: exit $expected" test "$rc" -eq "$expected"
  check "activation $sig: interruption reached" contains "$out" "interrupting activation"
  same_route "activation $sig" "$A4"
done
foreign_checkout stop-move
out="$(fault_run move "$A4" --force 2>&1)" && rc=0 || rc=$?
check "foreign hook interruption: exits 143" test "$rc" -eq 143
check "foreign hook interruption: move reached" contains "$out" "interrupting move"
same_route "foreign hook interruption" "$A4"
A4="$W/a4"
check "launcher activation: retry succeeds" install_in "$A4" --force --gh --bin-dir "$BIN"
doctor_lists "$A4"
before="$(routing_state "$A4")"
out="$(GUARD_TEST_CHECK_SEAL=2 fault_run snapshot "$A4" --kit-ref origin/kit-v2 2>&1)" && rc=0 || rc=$?
check "snapshot error: exits 1" test "$rc" -eq 1
check "snapshot error: diagnosed before seal" contains "$out" "cannot snapshot $A4/.git/config"
same_route "snapshot error" "$A4"
# Keep recognisably different previous files when replacement stops late.
launcher_inodes="$(stat -c %i "$BIN/gh" "$REG" "$REG.launcher")"
printf '# saved\n' >>"$A4/.git/skadia-guard/bin/kit-resolve"
printf '# saved\n' >>"$A4/.git/hooks/pre-push"
before="$(routing_state "$A4")"
out="$(fault_run launcher "$A4" --gh --bin-dir "$BIN" --kit-ref origin/kit-v2 2>&1)" && rc=0 || rc=$?
check "launcher rename: exits 1" test "$rc" -eq 1
check "launcher rename: destination reached" contains "$out" "failed rename: $BIN/gh"
same_route "launcher rename" "$A4"
check "launcher rename: original files restored" test "$(stat -c %i "$BIN/gh" "$REG" "$REG.launcher")" = "$launcher_inodes"
out="$(fault_run published "$A4" --gh --bin-dir "$BIN" --kit-ref origin/kit-v2 2>&1)" && rc=0 || rc=$?
check "launcher interrupted: exits 143" test "$rc" -eq 143
check "launcher interrupted: replacement reached" contains "$out" "interrupting launcher"
same_route "launcher interrupted" "$A4"
check "launcher interrupted: original files restored" test "$(stat -c %i "$BIN/gh" "$REG" "$REG.launcher")" = "$launcher_inodes"
check "launcher rename: retry succeeds" install_in "$A4" --gh --bin-dir "$BIN"
before="$(routing_state "$A4")"
for point in remove record; do
  out="$(fault_run "$point" "$A4" --uninstall --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
  check "uninstall $point: exits 1" test "$rc" -eq 1
  if [[ $point == record ]]; then
    check "uninstall record: write reached" contains "$out" "record write failed"
  else
    check "uninstall restore: rename reached" contains "$out" "failed rename: $A4/.git/hooks/pre-commit"
  fi
  same_route "uninstall $point" "$A4"
done
check "uninstall: retry succeeds after failure" install_in "$A4" --uninstall --bin-dir "$BIN"
check "uninstall: retry restores original hook" cmp "$W/foreign" "$A4/.git/hooks/pre-commit"
check "uninstall: retry restores path" test "$(cfg "$A4" core.hooksPath)" = .githooks

# Failure to put the config back must preserve the recovery copy.
A5="$(clone a5)"
cfg "$A5" core.hooksPath .githooks
cp "$A5/.git/config" "$W/original-config"
mkdir -p "$A5/.git/skadia-guard/private"
doctor_lists "$A5"
out="$(GUARD_TEST_CHECK_ENV=2 fault_run rollback "$A5" 2>&1)" && rc=0 || rc=$?
check "rollback error: exits 1" test "$rc" -eq 1
check "rollback error: serialized" contains "$out" "rollback holds repository lock"
check "rollback error: restore reached" contains "$out" "restore failed"
check "rollback error: recovery instructions" contains "$out" "restoration incomplete"
check_not "rollback error: no false success" contains "$out" "back in place"
check "rollback error: original retained" cmp "$W/original-config" "$A5"/.git/config.save.*/original
check "rollback error: replacement still covers the active path" test -x "$A5/.git/hooks/pre-commit"

# A refused preflight must not even refresh the cache or change directory modes.
preflight_state() {
  local gd=$1
  stat -c '%i %a %s %y %n' "$gd/config"
  sha256sum "$gd/config"
  find "$gd/hooks" "$gd/skadia-guard" -printf '%i %m %s %T@ %p\n' | sort
}
refuse_before_change() { # label, common directory, reason, command...
  local label=$1 gd=$2 reason=$3 out rc before
  shift 3
  before="$(preflight_state "$gd")"
  out="$("$@" 2>&1)" && rc=0 || rc=$?
  check "$label: exits 1" test "$rc" -eq 1
  check "$label: names conflict" contains "$out" "$reason"
  check "$label: untouched" test "$(preflight_state "$gd")" = "$before"
  check "$label: no config lock" test ! -e "$gd/config.lock"
  check_not "$label: no cache removal advice" contains "$out" "rm -rf"
  check_not "$label: no reseal advice" contains "$out" "--seal-lists"
}

pub="$(clone published)"
cfg "$pub" skadia.guard.publishedRemote origin
refuse_before_change "published remote" "$pub/.git" "$published_reason" install_in "$pub"
cfg "$pub" --unset-all skadia.guard.publishedRemote
check "published remote: activation after removal" install_in "$pub"

# Installation can only save a single, losslessly representable path.
conflict="$(seal_clone strict-path)"
cfg "$conflict" skadia.guard.allowedEmail guard-test@example.invalid
cfg "$conflict" skadia.guard.strict true
cfg "$conflict" core.hooksPath .githooks
seal_kit "$conflict" --seal-lists >/dev/null
check "strict path: seal valid" seal_kit "$conflict" --check-seal
refuse_before_change "strict path" "$conflict/.git" "strict mode with core.hooksPath" seal_install "$conflict"
cfg "$conflict" --unset core.hooksPath || [[ $? == 5 ]]
check "strict path: retry without redirect" seal_install "$conflict"
multi="$(clone multi)"
cfg "$multi" --add core.hooksPath .earlier
cfg "$multi" --add core.hooksPath .githooks
refuse_before_change "multiple paths" "$multi/.git" "multiple core.hooksPath" install_in "$multi"
multi="$(clone line-break)"
cfg "$multi" core.hooksPath $'.earlier\n'
refuse_before_change "path line break" "$multi/.git" "line break" install_in "$multi"
multi="$(clone empty-path)"
cfg "$multi" core.hooksPath ''
refuse_before_change "empty path" "$multi/.git" "empty or contains a line break" install_in "$multi"
multi="$(clone single-path)"
cfg "$multi" core.hooksPath .githooks
check "single path: installs" install_in "$multi"
check "single path: uninstalls" install_in "$multi" --uninstall
check "single path: round trip" test "$(cfg "$multi" core.hooksPath)" = .githooks
occupied="$(clone occupied)"
foreign="$occupied/.git/hooks/post-checkout"
cp "$W/foreign" "$foreign"
install_in "$occupied" --force >/dev/null
printf '#!/bin/sh\necho second\n' >"$foreign"
cp "$foreign" "$W/second"
refuse_before_change "occupied backup" "$occupied/.git" "$foreign.pre-guard" install_in "$occupied" --force --kit-ref origin/kit-v2
check "occupied backup: first file retained" cmp "$W/foreign" "$foreign.pre-guard"
check "occupied backup: second file retained" cmp "$W/second" "$foreign"
mv "$foreign" "$W/foreign-retired"
check "occupied backup: uninstall recovers original" install_in "$occupied" --uninstall
check "occupied backup: original restored" cmp "$W/foreign" "$foreign"

sub="$(clone subdir)"
mkdir "$sub/src"
refuse_before_change "subdirectory install" "$sub/.git" "run from the checkout root" install_in "$sub/src"
install_in "$sub" >/dev/null
refuse_before_change "subdirectory doctor" "$sub/.git" "run from the checkout root" install_in "$sub/src" --doctor --offline
check "root doctor: healthy" install_in "$sub" --doctor --offline
git clone -q --separate-git-dir="$W/metadata" "$ORIGIN" "$W/separate" 2>/dev/null
mkdir -p "$W/metadata/skadia-guard"
cp -R "$sub/.git/skadia-guard/private" "$W/metadata/skadia-guard/"
backslash="$(clone 'back\slash')"
linked="$(clone linked-path)"
install_in "$linked" >/dev/null
cfg "$linked" extensions.worktreeConfig true
odd="$W/"$'two\nlines'
git -C "$linked" worktree add -q "$odd" -b unusual
git -C "$odd" config --worktree core.hooksPath without-hooks
for mode in install doctor; do
  opts=()
  if [[ $mode == doctor ]]; then opts=(--doctor --offline); fi
  refuse_before_change "separate directory $mode" "$W/metadata" "separate git directory" install_in "$W/separate" "${opts[@]}"
  refuse_before_change "backslash $mode" "$backslash/.git" "backslash" install_in "$backslash" "${opts[@]}"
  refuse_before_change "linked newline $mode" "$linked/.git" "$(printf '%q' "$odd")" install_in "$linked" "${opts[@]}"
done
git -C "$linked" worktree remove "$odd"
git -C "$linked" worktree add -q "$W/ordinary path" -b ordinary
check "linked space: clean install" install_in "$W/ordinary path"
check "linked space: clean doctor" install_in "$linked" --doctor --offline
git -C "$W/ordinary path" config --worktree core.hooksPath without-hooks
refuse_before_change "linked config" "$linked/.git" "$W/ordinary path" install_in "$linked"
git -C "$W/ordinary path" config --worktree --unset core.hooksPath
mkdir "$W/enumeration"
cat >"$W/enumeration/git" <<'GIT'
#!/bin/sh
case "$*" in
  *'worktree list --porcelain'*)
    case $ENUM in
      error) /usr/bin/git "$@"; exit 3 ;;
      empty) exit 0 ;;
      short) printf 'worktree %s\0HEAD incomplete' "$PWD"; exit 0 ;;
    esac ;;
esac
exec /usr/bin/git "$@"
GIT
chmod +x "$W/enumeration/git"
for fault in error empty short; do
  for mode in install doctor; do
    opts=()
    if [[ $mode == doctor ]]; then opts=(--doctor --offline); fi
    ENUM="$fault" PATH="$W/enumeration:$PATH" refuse_before_change "worktree list $fault $mode" \
      "$linked/.git" "cannot verify worktree list" install_in "$linked" "${opts[@]}"
  done
done
check "enumeration recovers" install_in "$linked" --doctor --offline

# A different branch or command context must not hide an override.
ctx="$(clone context)"
install_in "$ctx" >/dev/null
check "context: clean doctor" install_in "$ctx" --doctor --offline
printf '[core]\n\thooksPath = unused\n' >"$W/on-feature"
printf '[includeIf "onbranch:feature/**"]\n\tpath = %s\n' "$W/on-feature" >"$W/branch-config"
cfg "$ctx" include.path "$W/branch-config"
for mode in install doctor; do
  opts=()
  if [[ $mode == doctor ]]; then opts=(--doctor --offline); fi
  refuse_before_change "inactive branch $mode" "$ctx/.git" "includeIf.onbranch" install_in "$ctx" "${opts[@]}"
done
cfg "$ctx" --unset include.path
for mode in install doctor; do
  opts=()
  if [[ $mode == doctor ]]; then opts=(--doctor --offline); fi
  GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.hooksPath GIT_CONFIG_VALUE_0=unused \
    refuse_before_change "count override $mode" "$ctx/.git" "command" install_in "$ctx" "${opts[@]}"
  GIT_CONFIG_PARAMETERS="'core.hooksPath'='unused'" \
    refuse_before_change "parameter override $mode" "$ctx/.git" "command" install_in "$ctx" "${opts[@]}"
  GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=color.ui GIT_CONFIG_VALUE_0=never \
    check "unrelated command setting $mode" install_in "$ctx" "${opts[@]}"
done
check "context: clean retry" install_in "$ctx" --doctor --offline
# An incomplete settings listing must not hide a different effective route.
mkdir "$W/short-scope"
cat >"$W/short-scope/git" <<'GIT'
#!/bin/sh
case "$*" in
  *--show-scope*--name-only*) unset GIT_CONFIG_COUNT ;;
esac
exec /usr/bin/git "$@"
GIT
chmod +x "$W/short-scope/git"
for mode in install doctor; do
  opts=()
  if [[ $mode == doctor ]]; then opts=(--doctor --offline); fi
  PATH="$W/short-scope:$PATH" GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.hooksPath GIT_CONFIG_VALUE_0=unused \
    refuse_before_change "short command lookup $mode" "$ctx/.git" "command hook directory" install_in "$ctx" "${opts[@]}"
done

mkdir "$W/config-errors"
cat >"$W/config-errors/git" <<'GIT'
#!/bin/sh
case "$*" in
  *'--show-origin --get-all core.hooksPath'*) exit 3 ;;
esac
exec /usr/bin/git "$@"
GIT
chmod +x "$W/config-errors/git"
for mode in install doctor; do
  opts=()
  if [[ $mode == doctor ]]; then opts=(--doctor --offline); fi
  PATH="$W/config-errors:$PATH" refuse_before_change "scope read error $mode" "$ctx/.git" \
    "cannot read core.hooksPath in $ctx" install_in "$ctx" "${opts[@]}"
done

# --- required kit executables -------------------------------------------------
for component in guard-scan gh-guard; do
  options=()
  if [[ $component == gh-guard ]]; then options=(--gh --bin-dir "$BIN"); fi
  K="$(clone "without-$component")"
  git -C "$K" rm -q ".githooks/$component"
  git -C "$K" commit -q -m "incomplete kit"
  if [[ $component == gh-guard ]]; then
    mkdir -p "$K/.git/skadia-guard/private"
    doctor_lists "$K"
    check "hooks only: gate optional" install_in "$K" --kit-ref main
    check "hooks only: doctor passes without gate" install_in "$K" --doctor --offline
  fi
  before="$(routing_state "$K")"
  out="$(install_in "$K" --kit-ref main "${options[@]}" 2>&1)" && rc=0 || rc=$?
  check "missing $component: install exits 1" test "$rc" -eq 1
  check "missing $component: install names executable" contains "$out" "kit ref 'main' lacks executable .githooks/$component"
  same_route "missing $component" "$K"
  check "complete kit: installs with $component" install_in "$K" --kit-ref origin/main "${options[@]}"
  doctor_lists "$K"
  check "complete kit: doctor healthy with $component" install_in "$K" --doctor --offline
  cfg "$K" skadia.guard.kitRef main
  out="$(install_in "$K" --doctor --offline 2>&1)" && rc=0 || rc=$?
  check "missing $component: doctor exits 1" test "$rc" -eq 1
  check "missing $component: doctor names executable" contains "$out" "FAIL  kit ref 'main' lacks executable .githooks/$component"
  if [[ $component == guard-scan ]]; then
    check "missing engine: doctor marks environment failure" contains "$out" "FAIL  engine environment check: the kit has no executable guard-scan"
  fi
  cfg "$K" skadia.guard.kitRef origin/main
  cached="$("$K/.git/skadia-guard/bin/kit-resolve" test)"
  chmod -x "$cached/$component"
  out="$(install_in "$K" --doctor --offline 2>&1)" && rc=0 || rc=$?
  check "cached $component: doctor exits 1" test "$rc" -eq 1
  check "cached $component: doctor names executable" contains "$out" "no executable $component"
  before="$(routing_state "$K")"
  out="$(install_in "$K" "${options[@]}" 2>&1)" && rc=0 || rc=$?
  check "cached $component: install exits 1" test "$rc" -eq 1
  check "cached $component: install names executable" contains "$out" "lacks executable .githooks/$component"
  same_route "cached $component" "$K"
  chmod +x "$cached/$component"
  check "complete kit: doctor recovers with $component" install_in "$K" --doctor --offline
  check "complete kit: uninstall with $component" install_in "$K" --uninstall --bin-dir "$BIN"
done

# --- GIT_CONFIG does not hide a hooks path git uses ---------------------------

B1="$(clone b1)"
B2="$(clone b2)"
install_in "$B2" --email a@example.invalid >/dev/null
doctor_lists "$B2"
: >"$W/empty.cfg"
out="$(GIT_CONFIG="$W/empty.cfg" install_in "$B2" --doctor --offline 2>&1)" && rc=0 || rc=$?
check "GIT_CONFIG: doctor healthy before override" test "$rc" -eq 0
git config --global core.hooksPath "$W/global-hooks"
out="$(GIT_CONFIG="$W/empty.cfg" install_in "$B1" --email a@example.invalid --name "Guard Test" 2>&1)" && rc=0 || rc=$?
check "GIT_CONFIG: install refuses a global core.hooksPath it hides" test "$rc" -ne 0
check "GIT_CONFIG: install names the global config file" contains "$out" "$HOME/.gitconfig"
check "GIT_CONFIG: no stub written" test ! -e "$B1/.git/hooks/pre-commit"
out="$(cd "$B2" && GIT_CONFIG="$W/empty.cfg" bash "$INSTALL" --doctor --offline 2>&1)" && rc=0 || rc=$?
check "GIT_CONFIG: doctor exits 1" test "$rc" -eq 1
check "GIT_CONFIG: doctor reports the global core.hooksPath" contains "$out" "FAIL  core.hooksPath is set"
check_not "doctor advice: avoids redirected query" contains "$out" "git config --show-origin"
check_not "doctor advice: no single unset" contains "$out" "--unset core.hooksPath"
# A configuration query that misses the setting: the hook directory git
# really uses still decides.
BLINDGIT="$W/blindgit"
mkdir -p "$BLINDGIT"
cat >"$BLINDGIT/git" <<EOF
#!/bin/sh
for a in "\$@"; do
  case \$a in --show-scope) exit 1 ;; esac
done
exec $(command -v git) "\$@"
EOF
chmod +x "$BLINDGIT/git"
out="$(PATH="$BLINDGIT:$PATH" install_in "$B1" --email a@example.invalid 2>&1)" && rc=0 || rc=$?
check "effective hook directory: install fails when git uses another one" test "$rc" -ne 0
check "effective hook directory: install names the directory git uses" contains "$out" "$W/global-hooks"
check "effective hook directory: core.hooksPath state unchanged, no stub left" test ! -e "$B1/.git/hooks/pre-commit"
out="$(cd "$B2" && PATH="$BLINDGIT:$PATH" bash "$INSTALL" --doctor --offline 2>&1)" && rc=0 || rc=$?
check "effective hook directory: doctor exits 1" test "$rc" -eq 1
check "effective hook directory: doctor names the directory git uses" contains "$out" "FAIL  hook directory: git runs the hooks in $W/global-hooks"
git config --global --unset core.hooksPath
out="$(cd "$B2" && PATH="$BLINDGIT:$PATH" bash "$INSTALL" --doctor --offline 2>&1)" && rc=0 || rc=$?
check "effective hook directory: doctor healthy again" test "$rc" -eq 0
check "effective hook directory: doctor reports the stubs in use" contains "$out" "ok    hook directory: git runs the stubs in $B2/.git/hooks"

# Exercise a real /home <-> /var/home bind alias without mounting anything.
# Set SETUP_TEST_TMP to a directory below either path to enable this case;
# a fixture under /tmp has no such alias and is explicitly skipped.
alias_hooks=''
case "$B2" in
  /home/*) alias_hooks="/var$B2/.git/hooks" ;;
  /var/home/*) alias_hooks="${B2#/var}/.git/hooks" ;;
esac
if [[ -n $alias_hooks && -d $alias_hooks && $alias_hooks -ef $B2/.git/hooks &&
      $alias_hooks/.. -ef $B2/.git &&
      $(readlink -m -- "$alias_hooks") != "$(readlink -m -- "$B2/.git/hooks")" ]]; then
  mkdir "$W/aliasgit"
  cat >"$W/aliasgit/git" <<EOF
#!/bin/sh
case "\$*" in
  *'rev-parse --path-format=absolute --git-path hooks')
    : >"\$GUARD_TEST_HOOK_ALIAS_SEEN"
    printf '%s\n' "\$GUARD_TEST_HOOK_ALIAS"; exit 0 ;;
esac
exec $(command -v git) "\$@"
EOF
  chmod +x "$W/aliasgit/git"
  out="$(GUARD_TEST_HOOK_ALIAS="$alias_hooks" GUARD_TEST_HOOK_ALIAS_SEEN="$W/aliasgit/served" \
    PATH="$W/aliasgit:$PATH" \
    install_in "$B2" --doctor --offline 2>&1)" && rc=0 || rc=$?
  check "effective hook directory: alias wrapper served the path" test -f "$W/aliasgit/served"
  check "effective hook directory: physical bind alias accepted" test "$rc" -eq 0
  check "effective hook directory: alias still uses checked stubs" contains "$out" \
    "ok    hook directory: git runs the stubs in $B2/.git/hooks"
else
  printf 'SKIP  effective hook directory bind alias: no distinct normalized /home and /var/home fixture; set SETUP_TEST_TMP below a bind alias\n'
fi

# A checkout update does not edit the installed file. Use the same installer
# with a private copy of its template so the checkout under test stays intact.
upgrade="$(clone upgrade)"
mkdir "$W/dev"
cp "$INSTALL" "$LAUNCHER" "$W/dev/"
upgrade_in() { INSTALL="$W/dev/install-guard.sh" install_in "$upgrade" --bin-dir "$BIN" "$@"; }
upgrade_in --gh >/dev/null
cp "$REG.launcher" "$W/proof"
printf '# newer template\n' >>"$W/dev/gh-launcher.sh"
check "template changed: doctor accepts original" upgrade_in --doctor --offline
check "template changed: reinstall" upgrade_in --gh
check "template changed: new bytes installed" grep -qxF '# newer template' "$BIN/gh"
check_not "template changed: digest renewed" cmp "$W/proof" "$REG.launcher"
check "template changed: doctor accepts replacement" upgrade_in --doctor --offline
check "older template: uninstall" install_in "$upgrade" --uninstall
check "older template: launcher removed" test ! -e "$BIN/gh"
check "older template: digest removed" test ! -e "$REG.launcher"

# A local record alone survives manual removal of all three external files.
for mode in --uninstall --gh; do
  stale="$(clone "stale-$mode")"
  install_in "$stale" --gh --bin-dir "$BIN" >/dev/null
  rm "$REG.launcher" "$BIN/gh" "$REG"
  before="$(routing_state "$stale")"
  out="$(install_in "$stale" --doctor --offline 2>&1)" && rc=0 || rc=$?
  check "stale: doctor fails" test "$rc" -eq 1
  check "stale: doctor names state" contains "$out" "stale launcher record for $BIN/gh"
  check "stale: doctor names removal" contains "$out" "install-guard.sh --uninstall here and then reinstall the hooks"
  check "stale: doctor names reinstall" contains "$out" "install-guard.sh --gh"
  same_route "stale doctor" "$stale"
  if [[ $mode == --gh ]]; then
    mkdir "$W/stat-error"
    cat >"$W/stat-error/stat" <<'STAT'
#!/bin/sh
if [ "$2" = "$MISSING_PATH" ]; then echo 'cannot stat: input error' >&2; exit 1; fi
exec /usr/bin/stat "$@"
STAT
    chmod +x "$W/stat-error/stat"
    for op in --gh --doctor --uninstall; do
      out="$(MISSING_PATH="$REG.launcher" PATH="$W/stat-error:$PATH" install_in "$stale" "$op" --offline 2>&1)" && rc=0 || rc=$?
      check "failed absence probe: $op refuses" test "$rc" -eq 1
      check "failed absence probe: $op identifies registry" contains "$out" "missing registry $REG"
      same_route "failed absence probe $op" "$stale"
    done
  fi
  check "stale: $mode finishes" install_in "$stale" "$mode"
  if [[ $mode == --gh ]]; then
    check "stale: launcher restored" test -x "$BIN/gh"
    check "stale: registered" test "$(cat "$REG")" = "acme/widget	$stale"
    check "stale: digest restored" test -s "$REG.launcher"
    check "stale: doctor succeeds" install_in "$stale" --doctor --offline
    check "stale: normal removal" install_in "$stale" --uninstall
  else
    check "stale: no registry written" test ! -e "$REG"
    for key in installedLauncher launcherRegistry launcherPath; do
      cfg "$stale" --get-all "skadia.guard.$key" >/dev/null && rc=0 || rc=$?
      check "stale: cleared $key" test "$rc" -eq 1
    done
  fi
done

# Exercise the installed chain even when neither checkout path supplies a kit.
export PATH="$BIN:$REALBIN:$W/permissive:$BASE_PATH"
# The registered checkout supplies the policy even inside a hooks-only clone.
check_peer_path() {
  local label=$1 current=$2 out rc before resolver="$owner/.git/skadia-guard/bin/kit-resolve"
  before="$(routing_state "$current")"
  out="$(PATH="$REALBIN:$PATH" install_in "$current" --doctor --offline 2>&1)" && rc=0 || rc=$?
  check "$label path: doctor fails" test "$rc" -eq 1
  check "$label path: first client" contains "$out" "FAIL  gh launcher: not first on PATH (first gh: $REALBIN/gh"
  check_not "$label path: no coverage note" contains "$out" "note  gh launcher: "
  same_route "$label path" "$current"

  cfg "$owner" skadia.guard.kitRef missing-kit
  out="$(install_in "$owner" --doctor --offline 2>&1)" && rc=0 || rc=$?
  check "$label kit: owner fails" test "$rc" -eq 1
  check "$label kit: owner names ref" contains "$out" "FAIL  kit ref 'missing-kit' does not resolve"
  : >"$GUARD_CLIENT_LOG"
  out="$(cd "$current" && "$BIN/gh" issue comment 1 -b ordinary 2>&1)" && rc=0 || rc=$?
  check "$label kit: write refused" test "$rc" -eq 1
  check "$label kit: names owner" contains "$out" "cannot verify resolver for checkout $owner"
  check "$label kit: nothing sent" test ! -s "$GUARD_CLIENT_LOG"
  cp -p "$resolver" "$W/original-resolver"
  sed -i '3i echo called >>"$GUARD_CLIENT_LOG"' "$resolver"
  out="$(install_in "$current" --doctor --offline 2>&1)" && rc=0 || rc=$?
  check "$label kit: local doctor succeeds" test "$rc" -eq 0
  check "$label kit: names policy check" contains "$out" "install-guard.sh --doctor in $owner reports the state of its policy"
  check_not "$label kit: no promise" contains "$out" "its policy applies"
  check "$label kit: owner resolver not invoked" test ! -s "$GUARD_CLIENT_LOG"
  same_route "$label kit" "$current"
  mv "$W/original-resolver" "$resolver"
  cfg "$owner" skadia.guard.kitRef realkit
}
owner="$(seal_clone policy-owner)"
peer="$(seal_clone policy-peer)"
printf '%s\n' ordinarypeer >"$peer/.git/skadia-guard/private/terms.block.txt"
seal_kit "$owner" --seal-lists >/dev/null
seal_kit "$peer" --seal-lists >/dev/null
install_in "$owner" --kit-ref realkit --gh --bin-dir "$BIN" >/dev/null
install_in "$peer" --kit-ref realkit >/dev/null
check_peer_path peer "$peer"
before="$(routing_state "$peer")"
owner_before="$(routing_state "$owner")"
# Shorten timeouts only in this copy. For early release, start the timer
# at the contested flock call so slow kit checks cannot mask a missed wait.
mkdir "$W/wait"
short_install="$W/wait/install-guard.sh"
sed 's/^readonly DOCTOR_LOCK_WAIT=10$/readonly DOCTOR_LOCK_WAIT=1/' "$INSTALL" >"$short_install"
check "doctor waits: suite timeout set" grep -qxF 'readonly DOCTOR_LOCK_WAIT=1' "$short_install"
cat >"$W/wait/flock" <<'WAIT'
#!/bin/bash
if [[ /dev/fd/${!#} -ef $WAIT_FOR && " $* " == *' -w 10 '* ]]; then
  if [[ $WAIT_FOR == */.git ]]; then
    /usr/bin/flock -n "$WAIT_BIN" true && /usr/bin/flock -n "$WAIT_REG.lock" true || exit 1
  fi
  (sleep 0.15; /usr/bin/flock -u "$HELD") | /usr/bin/flock "$@"
  exit $?
fi
exec /usr/bin/flock "$@"
WAIT
chmod +x "$W/wait/flock"
wait_for_doctor() {
  local label=$1 target=$2 expected=$3 line=$4 held out rc
  exec {held}<"$target"
  flock -n "$held"
  out="$(WAIT_FOR="$target" HELD="$held" WAIT_BIN="$BIN" WAIT_REG="$REG" PATH="$W/wait:$PATH" \
    install_in "$peer" --doctor --offline 2>&1)" && rc=0 || rc=$?
  exec {held}<&-
  check "$label released: doctor status" test "$rc" -eq "$expected"
  check "$label released: inspects installation" contains "$out" "$line"
  check_not "$label released: no retry" contains "$out" "installation in progress"
  same_route "$label released" "$peer"
}
wait_for_doctor owner "$owner/.git" 0 "note  gh launcher: registered at $owner"
wait_for_doctor launcher "$BIN" 0 "note  gh launcher: registered at $owner"
exec {held}<"$BIN"
flock -n "$held"
out="$(INSTALL="$short_install" install_in "$peer" --doctor --offline 2>&1)" && rc=0 || rc=$?
exec {held}<&-
check "launcher busy: doctor fails" test "$rc" -eq 1
check "launcher busy: retry" contains "$out" "FAIL  gh launcher: $BIN/gh, another installation in progress there; retry"
same_route "launcher busy" "$peer"
for state in active busy; do
  if [[ $state == busy ]]; then
    exec {held}<"$owner/.git"
    flock -n "$held"
  fi
  out="$(INSTALL="$short_install" install_in "$peer" --doctor --offline 2>&1)" && rc=0 || rc=$?
  check_not "peer $state: no removal advice" contains "$out" "--uninstall"
  if [[ $state == busy ]]; then
    check "peer busy: doctor fails" test "$rc" -eq 1
    check "peer busy: retry" contains "$out" "FAIL  gh launcher: $owner, another installation in progress there; retry"
    exec {held}<&-
  else
    check "peer active: doctor succeeds" test "$rc" -eq 0
    check "peer active: note names owner" contains "$out" "note  gh launcher: registered at $owner"
    check "peer active: shared policy" contains "$out" "commands from this checkout go through that launcher"
  fi
  same_route "peer $state" "$peer"
done
mv "$owner/.git/skadia-guard/bin/kit-resolve" "$W/owner-resolver"
out="$(install_in "$peer" --doctor --offline 2>&1)" && rc=0 || rc=$?
check "peer damaged: doctor fails" test "$rc" -eq 1
check "peer damaged: names owner" contains "$out" "$owner"
check_not "peer damaged: no removal advice" contains "$out" "--uninstall"
mv "$W/owner-resolver" "$owner/.git/skadia-guard/bin/kit-resolve"
out="$(install_in "$peer" --gh --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
check "peer install: refuses" test "$rc" -eq 1
check "peer install: registration" contains "$out" "The launcher is registered at $owner"
check_not "peer install: no policy promise" contains "$out" "policy applies"
check "peer install: route check" contains "$out" "install-guard.sh --doctor in this checkout checks this shell's route to the launcher"
check "peer install: moving requires uninstall" contains "$out" "move the registration"
check "peer install: names command" contains "$out" "install-guard.sh --uninstall"
same_route "peer install" "$peer"
check "peer install: owner untouched" test "$(routing_state "$owner")" = "$owner_before"
out="$(install_in "$owner" --doctor --offline 2>&1)" && rc=0 || rc=$?
check "owner: doctor succeeds" test "$rc" -eq 0
check "owner: launcher active" contains "$out" "ok    gh launcher: $BIN/gh ahead of $REALBIN/gh"
: >"$GUARD_CLIENT_LOG"
out="$(cd "$peer" && "$BIN/gh" issue comment 1 -b "$SL_TERM" 2>&1)" && rc=0 || rc=$?
check "peer: owner term blocked" test "$rc" -eq 1
check "peer: owner rule" contains "$out" "[private-term] argument 5"
check "peer: blocked write not sent" test ! -s "$GUARD_CLIENT_LOG"
out="$(cd "$peer" && "$BIN/gh" issue comment 1 -b ordinary 2>&1)" && rc=0 || rc=$?
check "peer: clean write" test "$rc" -eq 0
check "peer: clean write sent" test "$(cat "$GUARD_CLIENT_LOG")" = '5 issue comment 1 -b ordinary'
rm -rf "$owner"
for state in deleted inactive; do
  if [[ $state == inactive ]]; then
    clone policy-owner >/dev/null
    wait_for_doctor inactive "$owner/.git" 1 "without an active installation. To take over $BIN/gh, run install-guard.sh --gh --adopt-launcher"
  fi
  out="$(install_in "$peer" --doctor --offline 2>&1)" && rc=0 || rc=$?
  check "peer $state: doctor fails" test "$rc" -eq 1
  check "peer $state: names path" contains "$out" "$owner"
  check "peer $state: takeover" contains "$out" "install-guard.sh --gh --adopt-launcher --bin-dir $BIN"
  same_route "peer $state" "$peer"
done
check "peer: explicit recovery" install_in "$peer" --gh --adopt-launcher
check "peer: uninstall" install_in "$peer" --uninstall

# A replacement at the original path can adopt the launcher. The moved
# checkout still has its own hooks, lists and a matching pair of paths.
owner="$(seal_clone original)"
relocated="$W/previous checkout"
local_term="$(printf 'zqlocal%s' fixture)"
printf '%s\n' "$local_term" >"$owner/.git/skadia-guard/private/terms.block.txt"
seal_kit "$owner" --seal-lists >/dev/null
install_in "$owner" --kit-ref realkit --gh --bin-dir "$BIN" >/dev/null
mv "$owner" "$relocated"
for state in deleted active; do
  seal_clone original >/dev/null
  seal_kit "$owner" --seal-lists >/dev/null
  install_in "$owner" --kit-ref realkit --gh --adopt-launcher >/dev/null
  if [[ $state == deleted ]]; then
    rm -rf "$owner"
    before="$(routing_state "$relocated")"
    for mode in --doctor --uninstall --gh; do
      out="$(install_in "$relocated" "$mode" --offline 2>&1)" && rc=0 || rc=$?
      check "deleted adopter: $mode refuses" test "$rc" -eq 1
      check "deleted adopter: $mode names recovery" contains "$out" "$owner and is missing. To take over $BIN/gh, run install-guard.sh --gh --adopt-launcher"
      same_route "deleted adopter $mode" "$relocated"
    done
  fi
  for damage in no-proof changed; do
    if [[ $damage == no-proof ]]; then
      mv "$REG.launcher" "$W/held-proof"
      reason="no digest for $BIN/gh"
    else
      cp -p "$BIN/gh" "$W/intact-launcher"
      echo '# changed' >>"$BIN/gh"
      reason="$BIN/gh changed after installation"
    fi
    before="$(routing_state "$relocated")"
    for mode in --doctor --uninstall --gh '--gh --adopt-launcher'; do
      read -ra flags <<<"$mode"
      out="$(install_in "$relocated" "${flags[@]}" --offline 2>&1)" && rc=0 || rc=$?
      check "$state $damage: $mode refuses" test "$rc" -eq 1
      check "$state $damage: $mode cause" contains "$out" "$reason"
      if [[ $state == deleted ]]; then
        check "$state $damage: $mode manual cleanup" contains "$out" "remove $BIN/gh, $REG and $REG.launcher by hand"
        check "$state $damage: $mode local commands" contains "$out" "then run install-guard.sh --gh in this checkout, or install-guard.sh --uninstall here and then reinstall the hooks"
      else
        check "$state $damage: $mode owner" contains "$out" "check the installation at $owner"
        check_not "$state $damage: $mode no removal" contains "$out" "by hand"
      fi
      same_route "$state $damage $mode" "$relocated"
    done
    if [[ $damage == no-proof ]]; then
      mv "$W/held-proof" "$REG.launcher"
    else
      mv "$W/intact-launcher" "$BIN/gh"
    fi
  done
done
check_peer_path relocated "$relocated"
out="$(commit_in "$relocated" "$local_term" 2>&1)" && rc=0 || rc=$?
check "relocated: local hook blocks" test "$rc" -eq 1
check "relocated: local term" contains "$out" "private term (\"$local_term\")"
check "relocated: clean commit" commit_in "$relocated" ordinary
for target in "$REG.launcher" "$owner/.git/skadia-guard/bin/kit-resolve"; do
  mv "$target" "$W/held-file"
  before="$(routing_state "$relocated")"
  owner_before="$(routing_state "$owner")"
  for mode in --doctor --uninstall; do
    reason="no digest for $BIN/gh; check the installation at $owner"
    if [[ $target != "$REG.launcher" ]]; then
      reason="$owner. Cannot verify its installation"
      if [[ $mode == --uninstall ]]; then reason="$owner. Uninstall there first"; fi
    fi
    out="$(install_in "$relocated" "$mode" --offline 2>&1)" && rc=0 || rc=$?
    check "missing ${target##*/}: $mode refuses" test "$rc" -eq 1
    check "missing ${target##*/}: $mode names conflict" contains "$out" "$reason"
    same_route "missing ${target##*/} $mode" "$relocated"
    check "missing ${target##*/}: $mode owner intact" test "$(routing_state "$owner")" = "$owner_before"
  done
  mv "$W/held-file" "$target"
done
before="$(routing_state "$relocated")"
owner_before="$(routing_state "$owner")"
for state in busy active; do
  if [[ $state == busy ]]; then
    exec {held}<"$owner/.git"
    flock -n "$held"
  fi
  out="$(INSTALL="$short_install" install_in "$relocated" --doctor --offline 2>&1)" && rc=0 || rc=$?
  check_not "relocated $state: no removal elsewhere" contains "$out" "Uninstall there"
  if [[ $state == busy ]]; then
    check "relocated busy: doctor fails" test "$rc" -eq 1
    check "relocated busy: retry" contains "$out" "FAIL  gh launcher: $owner, another installation in progress there; retry"
    out="$(install_in "$relocated" --uninstall 2>&1)" && rc=0 || rc=$?
    check "relocated busy: uninstall refuses" test "$rc" -eq 1
    check "relocated busy: retry uninstall" contains "$out" "Cannot lock $owner/.git; retry"
    exec {held}<&-
  else
    check "relocated active: doctor succeeds" test "$rc" -eq 0
    check "relocated: stale record" contains "$out" "note  gh launcher: this checkout's launcher record is stale"
    check "relocated: shared policy" contains "$out" "registered at $owner, commands from this checkout go through that launcher"
    check "relocated: local recovery" contains "$out" "run install-guard.sh --uninstall here, then reinstall the hooks"
  fi
  same_route "relocated $state" "$relocated"
  check "relocated $state: owner intact" test "$(routing_state "$owner")" = "$owner_before"
done
for mode in plain adopt; do
  args=(--gh)
  reason="already serves this project from $owner. This checkout's launcher record is stale. To clear it, run install-guard.sh --uninstall here, then reinstall the hooks."
  if [[ $mode == adopt ]]; then
    args+=(--adopt-launcher)
    reason="registered checkout is elsewhere at $owner. Uninstall there first"
  fi
  out="$(install_in "$relocated" "${args[@]}" 2>&1)" && rc=0 || rc=$?
  check "relocated $mode: refuses" test "$rc" -eq 1
  check "relocated $mode: names active owner" contains "$out" "$reason"
  same_route "relocated $mode" "$relocated"
  check "relocated $mode: owner intact" test "$(routing_state "$owner")" = "$owner_before"
done
for state in before after; do
  if [[ $state == after ]]; then
    out="$(install_in "$relocated" --uninstall 2>&1)" && rc=0 || rc=$?
    check "relocated: uninstall succeeds" test "$rc" -eq 0
    check "relocated: uninstall names owner" contains "$out" "launcher is registered at $owner and was left in place"
    for key in installedLauncher launcherRegistry launcherPath installRecord; do
      cfg "$relocated" --get-all "skadia.guard.$key" >/dev/null && rc=0 || rc=$?
      check "relocated: cleared $key" test "$rc" -eq 1
    done
    for hook in pre-commit commit-msg pre-push post-checkout; do
      check "relocated: removed $hook" test ! -e "$relocated/.git/hooks/$hook"
    done
    check "relocated: removed resolver" test ! -e "$relocated/.git/skadia-guard/bin/kit-resolve"
    check "relocated: owner, launcher, registry and proof unchanged" test "$(routing_state "$owner")" = "$owner_before"
  fi
  check "relocated $state: owner healthy" install_in "$owner" --doctor --offline
  : >"$GUARD_CLIENT_LOG"
  out="$(cd "$relocated" && "$BIN/gh" issue comment 1 -b "$SL_TERM" 2>&1)" && rc=0 || rc=$?
  check "relocated $state: owner term blocked" test "$rc" -eq 1
  check "relocated $state: owner rule" contains "$out" "[private-term] argument 5"
  check "relocated $state: nothing sent" test ! -s "$GUARD_CLIENT_LOG"
  out="$(cd "$relocated" && "$BIN/gh" issue comment 1 -b ordinary 2>&1)" && rc=0 || rc=$?
  check "relocated $state: clean write" test "$rc" -eq 0
  check "relocated $state: sent once" test "$(cat "$GUARD_CLIENT_LOG")" = '5 issue comment 1 -b ordinary'
done
check "relocated: owner can uninstall" install_in "$owner" --uninstall

check_local_hooks() {
  local label=$1 repo=$2 hook out rc head
  for hook in pre-commit commit-msg pre-push post-checkout; do
    check "$label: $hook installed" test -x "$repo/.git/hooks/$hook"
  done
  check "$label: strict mode" test "$(cfg "$repo" --get skadia.guard.strict)" = true
  head="$(git -C "$repo" rev-parse HEAD)"
  out="$(commit_in "$repo" "$SL_TERM" 2>&1)" && rc=0 || rc=$?
  check "$label: listed commit blocked" test "$rc" -eq 1
  check "$label: commit rule" contains "$out" "private term (\"$SL_TERM\")"
  check "$label: head unchanged" test "$(git -C "$repo" rev-parse HEAD)" = "$head"
  check "$label: clean commit" commit_in "$repo" ordinary
}

# After manual cleanup no external file can supply the launcher directory.
check_manual_repair() {
  local damage=$1 BIN="$W/manual bin" owner peer reason before out rc
  local PATH="$BIN:$PATH"
  owner="$(seal_clone "lost-$damage")"
  peer="$(seal_clone "peer-$damage")"
  seal_kit "$owner" --seal-lists >/dev/null
  seal_kit "$peer" --seal-lists >/dev/null
  install_in "$owner" --kit-ref realkit --gh --bin-dir "$BIN" >/dev/null
  install_in "$peer" --kit-ref realkit >/dev/null
  rm -rf "$owner"
  if [[ $damage == no-proof ]]; then
    rm "$REG.launcher"
    reason="no digest for $BIN/gh"
  else
    echo '# changed' >>"$BIN/gh"
    reason="$BIN/gh changed after installation"
  fi
  before="$(routing_state "$peer")"
  out="$(install_in "$peer" --gh --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
  check "peer $damage: refuses" test "$rc" -eq 1
  check "peer $damage: cause" contains "$out" "$reason"
  check "peer $damage: cleanup" contains "$out" "remove $BIN/gh, $REG and $REG.launcher by hand"
  check_not "peer $damage: no uninstall" contains "$out" "--uninstall"
  check "peer $damage: local command" contains "$out" "then run install-guard.sh --gh --bin-dir $(printf %q "$BIN") in this checkout"
  same_route "peer $damage" "$peer"
  check_local_hooks "peer $damage before repair" "$peer"
  rm -f "$BIN/gh" "$REG" "$REG.launcher"
  check "peer $damage: install" install_in "$peer" --gh --bin-dir "$BIN"
  check "peer $damage: launcher" test -x "$BIN/gh"
  check "peer $damage: registration" test "$(cat "$REG")" = "acme/widget	$peer"
  check "peer $damage: doctor" install_in "$peer" --doctor --offline
  check_local_hooks "peer $damage after repair" "$peer"
  check "peer $damage: cleanup installation" install_in "$peer" --uninstall
}
check_manual_repair no-proof
check_manual_repair changed

# Follow the move with and without a local launcher record.
for state in peer relocated clear; do
  owner="$(seal_clone "start-$state")"
  seal_kit "$owner" --seal-lists >/dev/null
  install_in "$owner" --kit-ref realkit --gh --bin-dir "$BIN" >/dev/null
  args=(--gh)
  if [[ $state == peer ]]; then
    current="$(seal_clone destination)"
    seal_kit "$current" --seal-lists >/dev/null
    install_in "$current" --kit-ref realkit >/dev/null
    args+=(--bin-dir "$BIN")
  else
    current="$W/destination $state"
    mv "$owner" "$current"
    seal_clone "start-$state" >/dev/null
    seal_kit "$owner" --seal-lists >/dev/null
    install_in "$owner" --kit-ref realkit --gh --adopt-launcher >/dev/null
  fi
  before="$(routing_state "$current")"
  out="$(install_in "$current" --gh 2>&1)" && rc=0 || rc=$?
  check "$state plain: refuses" test "$rc" -eq 1
  reason="already serves this project from $owner"
  if [[ $state == peer ]]; then reason="The launcher is registered at $owner"; fi
  check "$state plain: names owner" contains "$out" "$reason"
  check "$state plain: both steps" contains "$out" "install-guard.sh --uninstall there, then install-guard.sh ${args[*]} here"
  check "$state plain: third step" contains "$out" "here, then reinstall the hooks in $owner with install-guard.sh (without --gh)."
  same_route "$state plain" "$current"
  cp "$BIN/gh" "$W/last-launcher"
  cp "$REG.launcher" "$W/last-proof"
  check "$state plain: owner uninstalls" install_in "$owner" --uninstall
  printf '%s\n' "$mark" >"$W/mark"
  check "$state plain: removal mark" cmp "$W/mark" "$REG"
  if [[ $state == clear ]]; then
    inode="$(stat -c %i "$REG")"
    check "marked removal: clears local installation" install_in "$current" --uninstall
    for key in installedLauncher launcherRegistry launcherPath installRecord; do
      cfg "$current" --get-all "skadia.guard.$key" >/dev/null && rc=0 || rc=$?
      check "marked removal: cleared $key" test "$rc" -eq 1
    done
    check "marked removal: same registry" test "$(stat -c %i "$REG")" = "$inode"
    check "marked removal: unchanged bytes" cmp "$W/mark" "$REG"
    continue
  fi
  if [[ $state == relocated ]]; then
    for damage in launcher proof linked extra truncated probe; do
      reason="missing registration in $REG"
      probe_path=$PATH
      case $damage in
        launcher) cp "$W/last-launcher" "$BIN/gh" ;;
        proof) cp "$W/last-proof" "$REG.launcher" ;;
        linked) ln -sf "$W/mark" "$REG"; reason="cannot verify $REG" ;;
        extra) echo >>"$REG"; reason="unexpected extra line in $REG" ;;
        truncated) truncate -s -1 "$REG"; reason="cannot verify $REG" ;;
        probe) probe_path="$W/stat-error:$PATH" ;;
      esac
      before="$(routing_state "$current")"
      for mode in --doctor --gh --uninstall '--gh --adopt-launcher'; do
        read -ra flags <<<"$mode"
        out="$(MISSING_PATH="$REG.launcher" PATH="$probe_path" install_in "$current" "${flags[@]}" --offline 2>&1)" && rc=0 || rc=$?
        check "marked $damage: $mode refuses" test "$rc" -eq 1
        check "marked $damage: $mode reason" contains "$out" "$reason"
        same_route "marked $damage $mode" "$current"
      done
      rm -f "$BIN/gh" "$REG.launcher"
      cp --remove-destination "$W/mark" "$REG"
    done
    before="$(routing_state "$current")"
    out="$(install_in "$current" --doctor --offline 2>&1)" && rc=0 || rc=$?
    check "marked: doctor fails" test "$rc" -eq 1
    check "marked: stale record" contains "$out" "stale launcher record for $BIN/gh"
    check "marked: both repairs" contains "$out" "install-guard.sh --gh in this checkout, or install-guard.sh --uninstall here and then reinstall the hooks"
    same_route "marked doctor" "$current"
  fi
  check "$state plain: destination installs" install_in "$current" "${args[@]}"
  check "$state plain: new registration" test "$(cat "$REG")" = "acme/widget	$current"
  check "$state plain: doctor succeeds" install_in "$current" --doctor --offline
  # The fixture normally has a logging stub at the default kit ref.
  git -C "$owner" update-ref refs/remotes/origin/main realkit
  check "$state plain: former owner reinstalls hooks" install_in "$owner"
  check_local_hooks "$state former owner" "$owner"
  out="$(install_in "$owner" --doctor --offline 2>&1)" && rc=0 || rc=$?
  check "$state plain: former owner healthy" test "$rc" -eq 0
  check "$state plain: former owner sees destination" contains "$out" "note  gh launcher: registered at $current, commands from this checkout go through that launcher"
  : >"$GUARD_CLIENT_LOG"
  out="$(cd "$current" && gh issue comment 1 -b "$SL_TERM" 2>&1)" && rc=0 || rc=$?
  check "$state plain: listed term blocked" test "$rc" -eq 1
  check "$state plain: term rule" contains "$out" "[private-term] argument 5"
  check "$state plain: nothing sent" test ! -s "$GUARD_CLIENT_LOG"
  out="$(cd "$current" && gh issue comment 1 -b ordinary 2>&1)" && rc=0 || rc=$?
  check "$state plain: clean write" test "$rc" -eq 0
  check "$state plain: sent once" test "$(cat "$GUARD_CLIENT_LOG")" = '5 issue comment 1 -b ordinary'
  check "$state plain: destination uninstalls" install_in "$current" --uninstall
done

for state in moved deleted fresh; do
  old="$(seal_clone "$state")"
  seal_kit "$old" --seal-lists >/dev/null
  install_in "$old" --kit-ref realkit --gh --bin-dir "$BIN" >/dev/null
  reason="no registered repository checkout exists at $old"
  if [[ $state == moved ]]; then
    current="$W/moved checkout"
    mv "$old" "$current"
    kit="$("$current/.git/skadia-guard/bin/kit-resolve" test)"
    pairs="$(sed -n "/^  done <<'READS'$/,/^READS$/ { /^  done /d; /^READS$/d; p; }" "$BIN/gh")"
    check "launcher: found fallback reads" test -n "$pairs"
    while read -r group sub; do
      out="$("$kit/gh-guard" --classify -- "$group" "$sub")" && rc=0 || rc=$?
      check "fallback: classify $group $sub" test "$rc" -eq 0
      check "fallback: $group $sub is read-only" test "$out" = "$group $sub"$'\tread-only'
      : >"$GUARD_CLIENT_LOG"
      check "fallback: $group $sub passes" "$BIN/gh" "$group" "$sub"
      check "fallback: $group $sub received" test "$(cat "$GUARD_CLIENT_LOG")" = "2 $group $sub"
    done <<<"$pairs"
  else
    rm -rf "$old"
    name=replacement
    if [[ $state == fresh ]]; then
      name=$state
      reason="cannot verify resolver for checkout $old"
    fi
    current="$(seal_clone "$name")"
    seal_kit "$current" --seal-lists >/dev/null
  fi
  : >"$GUARD_CLIENT_LOG"
  printf 'sample\000input\n' >"$W/input-$state"
  out="$(cd "$current" && GUARD_RECORD_INPUT=yes "$BIN/gh" pr view 1 -R acme/widget <"$W/input-$state" 2>&1)" && rc=0 || rc=$?
  check "$state: listed read passes" test "$rc" -eq 0
  check "$state: listed read forwarded unchanged" test "$(cat "$GUARD_CLIENT_LOG")" = '5 pr view 1 -R acme/widget'
  check "$state: listed read keeps stdin" cmp "$W/input-$state" "$GUARD_CLIENT_LOG.stdin"
  rm -f "$GUARD_CLIENT_LOG.stdin"
  for call in 'api repos/acme/widget/issues -X GET' 'issue comment 1 -b ordinary' 'pr -R acme/widget view 1'; do
    read -ra args <<<"$call"
    : >"$GUARD_CLIENT_LOG"
    out="$(cd "$current" && "$BIN/gh" "${args[@]}" 2>&1)" && rc=0 || rc=$?
    check "$state: $call refused" test "$rc" -eq 1
    check "$state: $call identifies state" contains "$out" "$reason"
    check "$state: $call names repair" contains "$out" "install-guard.sh --gh --adopt-launcher"
    check "$state: $call one line" test "$out" = "${out%%$'\n'*}"
    check "$state: $call nothing sent" test ! -s "$GUARD_CLIENT_LOG"
  done
  before="$(routing_state "$current")"
  for mode in --doctor --gh; do
    out="$(install_in "$current" "$mode" --offline --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
    check "$state: $mode refuses" test "$rc" -eq 1
    check "$state: $mode names old path" contains "$out" "$old"
    check "$state: $mode names repair" contains "$out" "install-guard.sh --gh --adopt-launcher"
    check_not "$state: $mode only one entry" contains "$out" "more than one repository"
    same_route "$state: $mode" "$current"
  done
  if [[ $state != moved ]]; then
    out="$(install_in "$current" --gh 2>&1)" && rc=0 || rc=$?
    check "$state: plain install refuses" test "$rc" -eq 1
    check "$state: plain install names launcher" contains "$out" "$BIN/gh"
    check "$state: plain install names repair" contains "$out" "install-guard.sh --gh --adopt-launcher --bin-dir $BIN"
    check "$state: no default directory" test ! -e "$HOME/.local"
    same_route "$state: plain install" "$current"
    out="$(install_in "$current" --gh --bin-dir "$W/alternate-$state/bin" 2>&1)" && rc=0 || rc=$?
    check "$state: second destination refused" test "$rc" -eq 1
    check "$state: second destination named" contains "$out" "$W/alternate-$state/bin/gh"
    check "$state: no second directory" test ! -e "$W/alternate-$state"
    same_route "$state: second destination" "$current"
  fi
  check "$state: explicit repair" install_in "$current" --gh --adopt-launcher --kit-ref realkit
  check "$state: registration updated" test "$(cat "$REG")" = "acme/widget	$current"
  check "$state: doctor" install_in "$current" --doctor --offline
  : >"$GUARD_CLIENT_LOG"
  out="$(cd "$current" && "$BIN/gh" issue comment 1 -b "$SL_TERM" 2>&1)" && rc=0 || rc=$?
  check "$state: blocked write exits 1" test "$rc" -eq 1
  check "$state: blocked write names rule" contains "$out" "[private-term] argument 5"
  check "$state: blocked write sends nothing" test ! -s "$GUARD_CLIENT_LOG"
  check "$state: clean write" "$BIN/gh" issue comment 1 -b ordinary
  check "$state: clean write sent" test "$(cat "$GUARD_CLIENT_LOG")" = '5 issue comment 1 -b ordinary'
  check "$state: uninstall" install_in "$current" --uninstall
  check "$state: registration removed" test "$(cat "$REG")" = "$mark"
  check "$state: launcher removed" test ! -e "$BIN/gh"
  check "$state: digest removed" test ! -e "$REG.launcher"
done
export PATH="$BIN:$REALBIN:$TOOLS:$BASE_PATH"

# --- two checkouts of one repository ------------------------------------------

D1="$(clone d1)"
D2="$(clone d2)"
adoption_refused() {
  local label=$1 reason=$2 before rc out
  shift 2
  before="$(routing_state "$D2")"
  out="$(install_in "$D2" --adopt-launcher --bin-dir "$BIN" "$@" 2>&1)" && rc=0 || rc=$?
  check "$label: takeover refused" test "$rc" -eq 1
  check "$label: reason" contains "$out" "$reason"
  same_route "$label" "$D2"
}
nothing="nothing to take over; run install-guard.sh --gh without --adopt-launcher"
adoption_refused "no registration" "no repository is registered in $REG, $nothing" --gh
before="$(routing_state "$D2")"
out="$(XDG_CONFIG_HOME="$W/unused" install_in "$D2" --gh --adopt-launcher 2>&1)" && rc=0 || rc=$?
check "no launcher: takeover refused" test "$rc" -eq 1
check "no launcher: plain install advised" contains "$out" "$nothing"
check "no launcher: no registry directory" test ! -e "$W/unused"
check "no launcher: no bin directory" test ! -e "$HOME/.local"
same_route "no launcher" "$D2"
for args in '' '--gh --doctor --offline' '--gh --uninstall' '--gh --prune-kits'; do
  read -ra flags <<<"$args"
  adoption_refused "invalid options $args" "requires an installation with --gh" "${flags[@]}"
done
# The directory inode is shared even if the configuration roots differ.
ln -s "$BIN" "$W/alias-bin"
exec {held}<"$BIN"
flock -n "$held"
refuse_before_change "shared launcher lock" "$D1/.git" "cannot lock $BIN/gh" \
  env XDG_CONFIG_HOME="$W/independent" bash "$INSTALL" --repo "$D1" --gh --bin-dir "$W/alias-bin"
check "shared launcher lock: no second registration" test ! -e "$W/independent/skadia-guard/repos"
check "shared launcher lock: no destination" test ! -e "$BIN/gh"
exec {held}<&-
check "shared launcher lock: no registry directory" test ! -e "$W/independent"
refuse_before_change "unused launcher path" "$D1/.git" "$W/unused-bin/sub is not on PATH" \
  env XDG_CONFIG_HOME="$W/unused-config" bash "$INSTALL" --repo "$D1" --gh --bin-dir "$W/unused-bin/sub"
check "unused launcher path: no bin directory" test ! -e "$W/unused-bin"
check "unused launcher path: no registry directory" test ! -e "$W/unused-config"
# Let another creator win between the directory check and mkdir.
mkdir "$W/dir-race"
cat >"$W/dir-race/mkdir" <<'MKDIR'
#!/bin/sh
if [ "$1" = -- ] && { [ "$2" = "$RACE_BIN" ] || [ "$2" = "$XDG_CONFIG_HOME" ]; }; then
  echo "$2" >>"$RACE_LOG"
  [ "$RACE_FAIL" != yes ] || exit 1
  /usr/bin/mkdir -- "$2" || exit 1
fi
exec /usr/bin/mkdir "$@"
MKDIR
chmod +x "$W/dir-race/mkdir"
race_repo="$(clone dir-race-install)"
before="$(routing_state "$race_repo")"
for state in denied rollback success; do
  race_bin="$W/raced-bin-$state"
  race_config="$W/raced-config-$state"
  denied=no engine=0
  if [[ $state == denied ]]; then denied=yes; fi
  if [[ $state == rollback ]]; then engine=2; fi
  out="$(RACE_BIN="$race_bin" RACE_FAIL="$denied" RACE_LOG="$W/dirs-$state" XDG_CONFIG_HOME="$race_config" \
    PATH="$W/dir-race:$race_bin:$PATH" GUARD_TEST_CHECK_ENV="$engine" \
    install_in "$race_repo" --gh --bin-dir "$race_bin" 2>&1)" && rc=0 || rc=$?
  check "mkdir $state: bin attempted" grep -qxF "$race_bin" "$W/dirs-$state"
  if [[ $state == denied ]]; then
    check "mkdir denied: refuses" test "$rc" -eq 1
    check "mkdir denied: names directory" contains "$out" "cannot create $race_bin; check permissions and retry"
    check "mkdir denied: no directory" test ! -e "$race_bin"
    same_route "mkdir denied" "$race_repo"
    continue
  fi
  check "mkdir $state: config attempted" grep -qxF "$race_config" "$W/dirs-$state"
  check_not "mkdir $state: no permissions advice" contains "$out" "check permissions and retry"
  if [[ $state == rollback ]]; then
    check "mkdir rollback: refuses" test "$rc" -eq 1
    check "mkdir rollback: reached closing check" contains "$out" "FAIL  engine environment check"
    check "mkdir rollback: bin retained" test -d "$race_bin"
    check "mkdir rollback: config retained" test -d "$race_config"
    check "mkdir rollback: own directory removed" test ! -e "$race_config/skadia-guard"
    check "mkdir rollback: nothing installed" test ! -e "$race_bin/gh"
    same_route "mkdir rollback" "$race_repo"
  else
    check "mkdir success: installed" test "$rc" -eq 0
    check "mkdir success: launcher" test -x "$race_bin/gh"
    check "mkdir success: registered" grep -qxF "acme/widget	$race_repo" "$race_config/skadia-guard/repos"
    check "mkdir success: uninstall" env XDG_CONFIG_HOME="$race_config" bash "$INSTALL" --repo "$race_repo" --uninstall
  fi
done
new_bin="$W/new/path/bin"
new_root="$W/new-config"
before="$(routing_state "$D1")"
out="$(XDG_CONFIG_HOME="$new_root" PATH="$new_bin:$PATH" GUARD_TEST_CHECK_ENV=2 install_in "$D1" --gh --bin-dir "$new_bin" 2>&1)" && rc=0 || rc=$?
check "new directories: closing check fails" test "$rc" -eq 1
check "new directories: reached closing check" contains "$out" "FAIL  engine environment check"
same_route "new directories" "$D1"
check "new directories: bin parents removed" test ! -e "$W/new"
check "new directories: registry parents removed" test ! -e "$new_root"
mkdir "$W/registry-failure"
cat >"$W/registry-failure/mv" <<'MOVE'
#!/bin/sh
for last do :; done
case $last in */skadia-guard/repos) echo "cannot publish $last" >&2; exit 1 ;; esac
exec /usr/bin/mv "$@"
MOVE
chmod +x "$W/registry-failure/mv"
out="$(XDG_CONFIG_HOME="$new_root" PATH="$W/registry-failure:$new_bin:$PATH" install_in "$D1" --gh --bin-dir "$new_bin" 2>&1)" && rc=0 || rc=$?
check "new registry: rename failed" test "$rc" -eq 1
check "new registry: reached publication" contains "$out" "cannot publish $new_root/skadia-guard/repos"
same_route "new registry" "$D1"
check "new registry: bin parents removed" test ! -e "$W/new"
check "new registry: registry parents removed" test ! -e "$new_root"
check "new directories: clean install" env XDG_CONFIG_HOME="$new_root" PATH="$new_bin:$PATH" \
  bash "$INSTALL" --repo "$D1" --gh --bin-dir "$new_bin"
check "new directories: launcher installed" test -x "$new_bin/gh"
check "new directories: registry created" grep -qxF "acme/widget	$D1" "$new_root/skadia-guard/repos"
for mode in --gh --uninstall; do
  rm -rf "$W/new" "$new_root"
  out="$(XDG_CONFIG_HOME="$new_root" install_in "$D1" --doctor --offline 2>&1)" && rc=0 || rc=$?
  check "missing directories: doctor fails" test "$rc" -eq 1
  check "missing directories: stale" contains "$out" "stale launcher record for $new_bin/gh"
  check "missing directories: $mode" env XDG_CONFIG_HOME="$new_root" PATH="$new_bin:$PATH" bash "$INSTALL" --repo "$D1" "$mode"
done
check "missing directories: bin still absent" test ! -e "$W/new"
check "missing directories: registry still absent" test ! -e "$new_root"
cfg "$D1" --add remote.origin.url "host:acme/backup.git"
refuse_before_change "two origins" "$D1/.git" "origin" install_in "$D1" --gh --bin-dir "$BIN"
cfg "$D1" --unset-all remote.origin.url
for origin in 'host:acme/wi%64get' 'host:other/../acme/widget' $'host:acme/widget\n'; do
  cfg "$D1" remote.origin.url "$origin"
  refuse_before_change "ambiguous origin" "$D1/.git" "origin" install_in "$D1" --gh --bin-dir "$BIN"
done
cfg "$D1" remote.origin.url "$ORIGIN"
refuse_before_change "escaped config path" "$D1/.git" "backslash" \
  env XDG_CONFIG_HOME="$W/cfg\142" bash "$INSTALL" --repo "$D1" --gh --bin-dir "$BIN"
check "escaped config path: no launcher" test ! -e "$BIN/gh"
check "two checkouts: first --gh install" install_in "$D1" --gh --bin-dir "$BIN"
multi_reason="more than one repository is registered. Only one guard policy is supported."
elsewhere="registered checkout is elsewhere at $D1"
refuse_before_change "second policy" "$D2/.git" "The launcher is registered at $D1" install_in "$D2" --gh --bin-dir "$BIN"
adoption_refused "live owner" "To move the registration, run install-guard.sh --uninstall there, then install-guard.sh --gh --bin-dir $BIN here, then reinstall the hooks in $D1 with install-guard.sh (without --gh)." --gh
mv "$D1/.git/skadia-guard/bin/kit-resolve" "$W/held-resolver"
adoption_refused "owner without resolver" "Uninstall there first" --gh
mv "$W/held-resolver" "$D1/.git/skadia-guard/bin/kit-resolve"
cfg "$D2" remote.origin.url "host:other/project.git"
adoption_refused "different project" "origin does not match $REG" --gh
cfg "$D2" remote.origin.url "$ORIGIN"
cp "$D1/.git/config" "$W/owner-config"
printf '[broken\n' >>"$D1/.git/config"
refuse_before_change "inaccessible owner" "$D2/.git" "$elsewhere" install_in "$D2" --gh --bin-dir "$BIN"
adoption_refused "broken owner" "Cannot verify its installation" --gh
cp "$W/owner-config" "$D1/.git/config"
check "inaccessible owner: registration stays" test "$(cat "$REG")" = "acme/widget	$D1"
OTHER_CFG="$W/other-config"
refuse_before_change "other config uninstall" "$D1/.git" "$REG" env XDG_CONFIG_HOME="$OTHER_CFG" bash "$INSTALL" --repo "$D1" --uninstall --bin-dir "$BIN"
refuse_before_change "other bin uninstall" "$D1/.git" "$BIN/gh" install_in "$D1" --uninstall --bin-dir "$W/elsewhere"
cp "$REG" "$W/owner-reg"
cp "$BIN/gh" "$W/owner-launcher"
for damage in absent empty partial wrong mixed nul blank comment; do
  case $damage in
    absent) rm "$REG" ;;
    empty) : >"$REG" ;;
    blank) echo >>"$REG" ;;
    comment) printf '# extra\t/path\n' >>"$REG" ;;
    partial) printf 'acme/widget\t%s' "$D1" >"$REG" ;;
    wrong) printf 'acme/other\t%s\n' "$D1" >"$REG" ;;
    mixed) printf 'acme/other\t%s\n' "$D2" >>"$REG" ;;
    nul) printf '\0\n' >>"$REG" ;;
  esac
  before="$(routing_state "$D1")"
  adoption_refused "registry $damage" "$REG" --gh
  for mode in --doctor --uninstall --gh; do
    out="$(install_in "$D1" "$mode" --offline --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
    check "registry $damage: $mode exits 1" test "$rc" -eq 1
    check "registry $damage: $mode names registry" contains "$out" "$REG"
    if [[ $damage == blank || $damage == comment ]]; then
      check "registry $damage: $mode names extra line" contains "$out" "unexpected extra line in $REG"
      check "registry $damage: $mode explains format" contains "$out" "exactly the one line the installer wrote"
      check_not "registry $damage: $mode only one registration" contains "$out" "$multi_reason"
    fi
    if [[ $damage == mixed ]]; then
      check "registry $damage: $mode names multiple registrations" contains "$out" "$multi_reason"
    fi
    same_route "registry $damage: $mode" "$D1"
  done
  cp "$W/owner-reg" "$REG"
done
cp "$REG.launcher" "$W/proof"
for damage in changed absent linked no-proof linked-proof partial-proof only-registry only-launcher only-proof; do
  case $damage in
    changed) printf '# changed\n' >>"$BIN/gh" ;;
    absent) rm "$BIN/gh" ;;
    linked) ln -sf "$W/owner-launcher" "$BIN/gh" ;;
    no-proof) rm "$REG.launcher" ;;
    only-registry) rm "$REG.launcher" "$BIN/gh" ;;
    only-launcher) rm "$REG.launcher" "$REG" ;;
    only-proof) rm "$BIN/gh" "$REG" ;;
    linked-proof) ln -sf "$W/proof" "$REG.launcher" ;;
    partial-proof) truncate -s -1 "$REG.launcher" ;;
  esac
  target="$BIN/gh"
  if [[ $damage == only-launcher || $damage == only-proof ]]; then target=$REG; fi
  adoption_refused "launcher $damage" "$target" --gh
  before="$(routing_state "$D1")"
  for mode in --doctor --uninstall --gh; do
    out="$(install_in "$D1" "$mode" --offline --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
    check "launcher $damage: $mode exits 1" test "$rc" -eq 1
    check "launcher $damage: $mode names destination" contains "$out" "$target"
    if [[ $damage == changed || $damage == no-proof ]]; then
      check "launcher $damage: $mode names removal" contains "$out" "install-guard.sh --uninstall"
      check "launcher $damage: $mode names reinstall" contains "$out" "install-guard.sh --gh"
    fi
    if [[ $damage == changed ]]; then
      check "launcher $damage: $mode all files" contains "$out" "remove $BIN/gh, $REG and $REG.launcher by hand"
      check "launcher $damage: $mode explains change" contains "$out" "changed after installation"
    elif [[ $damage == no-proof ]]; then
      check "launcher $damage: $mode manual removal" contains "$out" "remove $BIN/gh and $REG by hand"
    fi
    same_route "launcher $damage: $mode" "$D1"
  done
  cp "$W/owner-reg" "$REG"
  cp -p --remove-destination "$W/owner-launcher" "$BIN/gh"
  cp --remove-destination "$W/proof" "$REG.launcher"
done
for identity in extra rewritten renamed; do
  case $identity in
    extra) cfg "$D1" --add remote.origin.url "host:acme/backup.git" ;;
    rewritten) cfg "$D1" url.host:acme/replaced.insteadOf "$ORIGIN" ;;
    renamed) cfg "$D1" remote.origin.url "host:acme/backup.git" ;;
  esac
  before="$(routing_state "$D1")"
  for mode in --doctor --gh --uninstall; do
    # Removal with a rewritten address is covered by the real kit above.
    if [[ $identity == rewritten && $mode == --uninstall ]]; then continue; fi
    out="$(install_in "$D1" "$mode" --offline --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
    check "origin $identity: $mode exits 1" test "$rc" -eq 1
    check "origin $identity: $mode names origin" contains "$out" "origin"
    same_route "origin $identity: $mode" "$D1"
  done
  cp "$W/owner-config" "$D1/.git/config"
done
check "original owner: healthy after restoring files" install_in "$D1" --doctor --offline
out="$(install_in "$D2" --gh --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
check "two checkouts: a second live checkout of acme/widget is refused" test "$rc" -ne 0
check "two checkouts: the refusal names the registered checkout" contains "$out" "$D1"
check_not "two checkouts: only one registration" contains "$out" "$multi_reason"
check "two checkouts: the first registration stays" grep -qxF "acme/widget	$D1" "$REG"
check_not "two checkouts: the second is not registered" grep -qF "$D2" "$REG"
check "two checkouts: the refused installation changed nothing" test ! -e "$D2/.git/hooks/pre-commit"
check "two checkouts: the second installs without --gh" install_in "$D2" --bin-dir "$BIN"
install_in "$D2" --uninstall --bin-dir "$BIN" >/dev/null
check "two checkouts: uninstalling the unregistered one keeps the launcher" test -f "$BIN/gh"
check "two checkouts: uninstalling the unregistered one keeps the registration" grep -qxF "acme/widget	$D1" "$REG"
printf 'Acme/Widget\t%s\n' "$D1" >"$REG"
out="$(install_in "$D2" --gh --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
check "two checkouts: the name is compared without case" test "$rc" -ne 0
printf 'acme/widget\t%s\n' "$D1" >"$REG"
mv "$D1" "$W/d1-moved"
refuse_before_change "missing owner" "$D2/.git" "$elsewhere" install_in "$D2" --gh --bin-dir "$BIN"
check "two checkouts: missing owner retained" test "$(cat "$REG")" = "acme/widget	$D1"
ln -s "$W/absent" "$D1"
adoption_refused "dangling registered path" "Cannot verify its installation" --gh
unlink "$D1"
mv "$W/d1-moved" "$D1"

# --- the launcher belongs to its registry -------------------------------------

U1="$(clone u1)"
OTHER_CFG="$W/other-config"
# D1 installed the launcher before the checkout moved.
out="$(XDG_CONFIG_HOME="$OTHER_CFG" install_in "$D1" --uninstall --bin-dir "$BIN" 2>&1)" || true
check "launcher owner: uninstall under another registry keeps the launcher" test -f "$BIN/gh"
check "launcher owner: uninstall under another registry says why" contains "$out" "$REG"
out="$(XDG_CONFIG_HOME="$OTHER_CFG" install_in "$U1" --gh --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
check "launcher owner: install under another registry is refused" test "$rc" -ne 0
check "launcher owner: the refusal names the launcher's registry" contains "$out" "$REG"
check "launcher owner: the launcher still reads its registry" grep -qxF "registry='$REG'" "$BIN/gh"
check "launcher owner: refused install leaves no registry directory" test ! -e "$OTHER_CFG/skadia-guard"
check "launcher owner: nothing registered in the other registry" test ! -s "$OTHER_CFG/skadia-guard/repos"
check "launcher owner: original uninstall" install_in "$D1" --uninstall --bin-dir "$BIN"
cfg "$D2" remote.origin.url "host:Acme/Widget.git/"
check "launcher owner: new owner after uninstall" install_in "$D2" --gh --bin-dir "$BIN"
check "registration: retain origin spelling" test "$(cat "$REG")" = "Acme/Widget	$D2"
cfg "$D2" remote.origin.url "$ORIGIN"
check "registration: case-only change still matches" install_in "$D2" --doctor --offline
ln -s "$HOME/.config" "$W/config-link"
check "launcher owner: the same registry through a symbolic link is accepted" \
  env XDG_CONFIG_HOME="$W/config-link" bash -c 'cd "$1" && bash "$2" --gh --bin-dir "$3"' _ "$D2" "$INSTALL" "$BIN"
check "launcher owner: the launcher keeps the canonical registry path" grep -qxF "registry='$REG'" "$BIN/gh"
mkdir -p "$W/bin-foreign"
sed "s|^registry=.*|registry='$OTHER_CFG/skadia-guard/repos'|" "$BIN/gh" >"$W/bin-foreign/gh"
chmod +x "$W/bin-foreign/gh"
out="$(PATH="$W/bin-foreign:$BIN:$REALBIN:$TOOLS:$BASE_PATH" install_in "$D2" --gh --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
check "launcher owner: a launcher of another registry earlier on PATH is refused" test "$rc" -ne 0
check "launcher owner: that refusal names the earlier launcher" contains "$out" "$W/bin-foreign/gh"

check "launcher owner: unregister before next install" install_in "$D2" --uninstall --bin-dir "$BIN"

# A different, inactive checkout at the old location can be distinguished
# from an inaccessible parent, an invalid checkout or a failed Git probe.
mkdir "$W/parent"
old="$(clone parent/original)"
install_in "$old" --gh --bin-dir "$BIN" >/dev/null
mv "$old" "$W/relocated"
chmod 600 "$W/parent"
if [[ ! -x $W/parent ]]; then
  adoption_refused "unsearchable parent" "Cannot verify its installation" --gh
fi
chmod 700 "$W/parent"
mkdir "$old"
adoption_refused "empty directory" "Cannot verify its installation" --gh
rmdir "$old"
clone parent/original >/dev/null
printf '#!/bin/sh\nexit 0\n' >"$old/.git/hooks/pre-commit"
chmod +x "$old/.git/hooks/pre-commit"
exec {held}<"$old/.git"
flock -n "$held"
adoption_refused "busy old checkout" "Cannot lock $old/.git" --gh
exec {held}<&-
mkdir "$W/old-probe"
cat >"$W/old-probe/git" <<'PROBE'
#!/bin/sh
if [ "$2" = "$OLD_ROOT" ]; then
  /usr/bin/git "$@"
  exit 128
fi
exec /usr/bin/git "$@"
PROBE
chmod +x "$W/old-probe/git"
OLD_ROOT="$old" PATH="$W/old-probe:$PATH" adoption_refused "failed old probe" "Cannot verify its installation" --gh
before="$(routing_state "$D2")"
out="$(fault_run published "$D2" --gh --adopt-launcher --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
check "takeover interrupted: exits 143" test "$rc" -eq 143
check "takeover interrupted: reached publication" contains "$out" "interrupting launcher"
same_route "takeover interrupted" "$D2"
check "inactive checkout: explicit takeover" install_in "$D2" --gh --adopt-launcher --bin-dir "$BIN"
check "inactive checkout: unchanged" test ! -e "$old/.git/skadia-guard/bin/kit-resolve"
check "inactive checkout: unrelated hook kept" test -x "$old/.git/hooks/pre-commit"
check "inactive checkout: doctor" install_in "$D2" --doctor --offline
check "inactive checkout: removal" install_in "$D2" --uninstall

# --- the search path as the shell reads it ------------------------------------

git clone -q --bare "$ORIGIN" "$W/remote/acme/pathcheck.git" 2>/dev/null
git clone -q "$W/remote/acme/pathcheck.git" "$W/pathcheck" 2>/dev/null
S26="$W/pathcheck"
doctor_lists "$S26"
check "search path: --gh install with the launcher first" install_in "$S26" --gh --bin-dir "$BIN"

doctor_lists "$S26"
out="$(install_in "$S26" --doctor --offline --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
check "search path: doctor healthy before override" test "$rc" -eq 0
mkdir -p "$S26/localbin"
cp "$REALBIN/gh" "$S26/localbin/gh"
out="$(PATH="localbin:$BIN:$REALBIN:$TOOLS:$BASE_PATH" install_in "$S26" --gh --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
check "search path: a relative entry before the launcher is refused" test "$rc" -ne 0
check "search path: the refusal names the relative entry" contains "$out" "'localbin'"
out="$(PATH=":$BIN:$REALBIN:$TOOLS:$BASE_PATH" install_in "$S26" --gh --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
check "search path: an empty entry before the launcher is refused" test "$rc" -ne 0
check "search path: the refusal names the current directory" contains "$out" "current directory"
check "search path: a trailing empty entry after the launcher is accepted" \
  env PATH="$BIN:$REALBIN:$TOOLS:$BASE_PATH:" bash -c 'cd "$1" && bash "$2" --gh --bin-dir "$3"' _ "$S26" "$INSTALL" "$BIN"
out="$(cd "$S26" && PATH="localbin:$BIN:$REALBIN:$TOOLS:$BASE_PATH" bash "$INSTALL" --doctor --offline --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
check "search path: doctor exits 1 for a relative entry" test "$rc" -eq 1
check "search path: doctor fails a relative entry before the launcher" contains "$out" "FAIL  gh launcher: not first on PATH (first gh: localbin/gh"
out="$(cd "$S26" && PATH="$BIN:$REALBIN:$TOOLS:$BASE_PATH" bash "$INSTALL" --doctor --offline --bin-dir "$BIN" 2>&1)" && rc=0 || rc=$?
check "search path: doctor healthy again" test "$rc" -eq 0
check_not "search path: doctor without the relative entry has no launcher failure" contains "$out" "FAIL  gh launcher"
rm -rf "$S26/localbin"

check "isolation: inherited global config unchanged" cmp "$W/sentinel" "$W/inherited"
printf '\n%d passed, %d failed\n' "$pass" "$fail"
((fail == 0))
