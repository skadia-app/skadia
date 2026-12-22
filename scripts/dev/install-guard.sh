#!/usr/bin/env bash
# Anchors the repository's git hooks for every worktree.
#
# Instead of a `core.hooksPath` setting (git silently runs no hook when that
# path is missing), small stubs are written into the default hook directory
# of the common git directory, which all worktrees share and which moves with
# the repository. Each stub runs the hook of the same name from the hook kit:
# the content of `.githooks/` at a pinned ref (git config skadia.guard.kitRef,
# default refs/remotes/origin/main), extracted once per tree id into
# <git common dir>/skadia-guard/kit/<tree id>/ with its files write-protected.
# Before each use the resolver compares the extracted files with the blob ids
# of the tree and extracts again when they differ. If the kit cannot be
# found or repaired, pre-commit, commit-msg and pre-push stop the operation;
# post-checkout only prints a notice. No environment variable redirects the
# kit location.
#
# Usage:
#   scripts/dev/install-guard.sh [install options]
#   scripts/dev/install-guard.sh --doctor [--quick] [--offline] [--bin-dir DIR]
#   scripts/dev/install-guard.sh --uninstall [--bin-dir DIR]
#   scripts/dev/install-guard.sh --prune-kits
#
# Install options:
#   --email ADDRESS   allowed commit identity (repeatable; default: user.email)
#   --name NAME       allowed commit name (repeatable; default: user.name)
#   --kit-ref REF     ref whose .githooks is the hook kit
#   --gh              install the `gh` launcher and register the repository
#   --adopt-launcher  with --gh, take over after losing the registered checkout
#   --bin-dir DIR     launcher directory (default: ~/.local/bin)
#   --force           move a foreign hook file aside instead of refusing
# Common options:
#   --repo DIR        operate at checkout root DIR (default: .)
#
# Install exits non-zero when its closing health check fails. --uninstall
# restores what the first installation found: strict mode, kit ref, the
# local core.hooksPath and hook files moved aside by --force; it removes the
# allowed addresses and names the installer added.
#
# Outside contributors keep the documented `git config core.hooksPath
# .githooks` set-up; this script is for machines that hold private data.
set -euo pipefail

if [ -z "${BASH_VERSION:-}" ] || [ "${BASH_VERSINFO[0]}" -lt 4 ]; then
  echo "install-guard: Run with Bash 4 or newer." >&2
  exit 2
fi

readonly STUB_MARKER='# skadia-guard-stub'
readonly RESOLVER_MARKER='# skadia-guard-kit-resolver'
readonly LAUNCHER_MARKER='# skadia-guard-gh-launcher'
readonly HOOK_NAMES=(pre-commit commit-msg pre-push post-checkout)
readonly KIT_REQUIRED=(pre-commit commit-msg pre-push guard-scan)
readonly DEFAULT_KIT_REF='refs/remotes/origin/main'
readonly LIST_MAX_AGE_DAYS=30
readonly DOCTOR_LOCK_WAIT=10
readonly REMOTE_TIMEOUT_DEFAULT=120
# The line install-guard.sh --uninstall leaves in an emptied registry; the
# gate accepts a registry without entries only with it.
readonly REGISTRY_EMPTY_MARK="# skadia-guard-registry: no repository registered"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
readonly SCRIPT_DIR

# Repository discovery must follow the working directory, never inherited
# git environment variables. GIT_CONFIG makes every plain `git config`
# query read one file only, which would hide settings (core.hooksPath,
# user.email) that git itself still uses.
unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE GIT_OBJECT_DIRECTORY \
  GIT_ALTERNATE_OBJECT_DIRECTORIES \
  GIT_CONFIG GIT_NAMESPACE GIT_REPLACE_REF_BASE GIT_PREFIX

die() { printf 'install-guard: %s\n' "$*" >&2; exit 1; }
info() { printf 'install-guard: %s\n' "$*"; }

usage() { sed -n '2,/^set -euo/{/^set -euo/d;s/^# \{0,1\}//;p}' "${BASH_SOURCE[0]}"; }

action=install
quick=0
offline=0
force=0
want_gh=0
adopt=0
kit_ref=''
bin_dir=''
repo_dir=''
emails=()
names=()

while (($#)); do
  case $1 in
    --doctor) action=doctor ;;
    --uninstall) action=uninstall ;;
    --prune-kits) action=prune ;;
    --quick) quick=1 ;;
    --offline) offline=1 ;;
    --force) force=1 ;;
    --gh) want_gh=1 ;;
    --adopt-launcher) adopt=1 ;;
    --email) (($# >= 2)) || die "--email needs a value"; emails+=("$2"); shift ;;
    --name) (($# >= 2)) || die "--name needs a value"; names+=("$2"); shift ;;
    --kit-ref) (($# >= 2)) || die "--kit-ref needs a value"; kit_ref=$2; shift ;;
    --bin-dir) (($# >= 2)) || die "--bin-dir needs a value"; bin_dir=$2; shift ;;
    --repo) (($# >= 2)) || die "--repo needs a value"; repo_dir=$2; shift ;;
    -h | --help) usage; exit 0 ;;
    *) die "unknown argument: $1 (see --help)" ;;
  esac
  shift
done

if ((adopt)) && [[ $action != install || $want_gh != 1 ]]; then
  die "--adopt-launcher requires an installation with --gh"
fi

# A relative --bin-dir names a directory below the caller's directory.
if [[ -n $bin_dir && $bin_dir != /* ]]; then bin_dir="$PWD/$bin_dir"; fi
if [[ -n $repo_dir ]]; then
  cd -- "$repo_dir" 2>/dev/null || die "cannot enter $repo_dir"
fi
# Retain the caller's command settings only for checking the route.
caller_count=${GIT_CONFIG_COUNT:-0}
caller_parameters=${GIT_CONFIG_PARAMETERS:-}
unset GIT_CONFIG_PARAMETERS GIT_CONFIG_COUNT

git rev-parse --git-dir >/dev/null 2>&1 || die "not inside a git repository"
[[ $(git rev-parse --is-bare-repository) == false ]] ||
  die "refusing to run in a bare repository"

if [[ $action != prune ]]; then
  root="$(git rev-parse --show-toplevel)" && [[ . -ef $root ]] ||
    die "run from the checkout root or pass --repo with that directory"
fi
common_dir="$(git rev-parse --path-format=absolute --git-common-dir)"
common_dir="$(cd "$common_dir" && pwd -P)"
readonly common_dir
readonly hook_dir="$common_dir/hooks"
readonly guard_dir="$common_dir/skadia-guard"
readonly kit_cache="$guard_dir/kit"
readonly private_dir="$guard_dir/private"
readonly resolver="$guard_dir/bin/kit-resolve"
readonly repo_config="$common_dir/config"

# Repository-wide settings live in the common config file, which every
# worktree reads and which no environment variable can replace.
config_file=$repo_config
gcfg() { git config --file "$config_file" "$@"; }

# Only status 1 denotes an absent setting on a read.
optional_config() {
  gcfg "$@" || [[ $? == 1 ]]
}

read_values() { # array name, key
  optional_config -z --get-all "$2" >"$txn/values" ||
    die "cannot read $2 from $repo_config; check the configuration and retry"
  mapfile -d '' -t "$1" <"$txn/values" || die "cannot load $2; check $repo_config"
}

# Validate the complete NUL stream before using one path per line. A
# missing checkout cannot be certified, even if another checkout works.
checked_worktrees() {
  local field wt='' top common count=0 expected=1 entry
  shopt -s dotglob
  for entry in "$common_dir"/worktrees/*; do
    if [[ -d $entry ]]; then ((++expected)); fi
  done
  git worktree list --porcelain -z | {
    while IFS= read -r -d '' field; do
      if [[ -z $wt ]]; then
        [[ $field == 'worktree /'* ]] || return 1
        wt=${field#worktree }
        if has_line_break_or_tab "$wt" || [[ $wt == *\\* ]]; then
          die "checkout path contains a tab or a line break or a backslash: $(printf '%q' "$wt"); move the checkout to a simple path"
        fi
        if ((count == 0)) && [[ ! $wt/.git -ef $common_dir ]]; then
          die "separate git directory or missing main checkout: $wt; use a checkout with its own .git directory"
        fi
        top="$(git -C "$wt" rev-parse --show-toplevel)" && [[ $wt -ef $top ]] &&
          common="$(git -C "$wt" rev-parse --path-format=absolute --git-common-dir)" &&
          [[ $common -ef $common_dir ]] ||
          die "cannot verify checkout $wt; repair the worktree registration and retry"
      elif [[ -z $field ]]; then
        printf '%s\n' "$wt" || return 1
        ((++count))
        wt=''
      elif [[ $field == worktree\ * ]]; then
        return 1
      fi
    done
    [[ -z $field && -z $wt && $count == "$expected" ]]
  }
}

read_worktrees() {
  local paths
  paths="$(checked_worktrees)" && [[ -n $paths ]] ||
    die "cannot verify worktree list for $common_dir; check all worktree registrations and retry"
  mapfile -t worktrees <<<"$paths" || die "cannot load worktree paths; retry"
  MAIN_CHECKOUT=${worktrees[0]}
  if [[ -n $caller_parameters || $caller_count != 0 ]]; then
    check_command_settings
  fi
}

caller_git() {
  GIT_CONFIG_COUNT=$caller_count GIT_CONFIG_PARAMETERS=$caller_parameters git "$@"
}

# A command setting can redirect Git even though the persisted route is
# correct. Check both the keys and Git's independent directory lookup.
check_command_settings() {
  local keys scope key wt current persisted
  keys="$(caller_git config --includes --show-scope --name-only --list)" && [[ -n $keys ]] ||
    die "cannot check command settings; clear command configuration and retry"
  while IFS=$'\t' read -r scope key; do
    [[ $scope == command ]] || continue
    case ${key,,} in
      core.hookspath|core.worktree|core.bare|extensions.worktreeconfig|include.path|includeif.*|skadia.guard.*)
        die "command setting $key can override hook configuration; clear it and retry" ;;
    esac
  done <<<"$keys"
  for wt in "${worktrees[@]}"; do
    current="$(caller_git -C "$wt" rev-parse --path-format=absolute --git-path hooks)" &&
      persisted="$(git -C "$wt" rev-parse --path-format=absolute --git-path hooks)" &&
      [[ -n $current && $current == "$persisted" ]] ||
      die "cannot verify command hook directory in $wt; clear command configuration and retry"
  done
}

# A path that cannot be stored in the registry or in a single line.
has_line_break_or_tab() { [[ $1 == *[$'\t\n\r']* ]]; }

# Quotes a string for a POSIX shell.
sh_quote() {
  local s=${1//\'/\'\\\'\'}
  printf "'%s'" "$s"
}

has_marker() { # file marker
  # Process substitution keeps an early grep exit from tripping pipefail.
  [[ -f $1 ]] && grep -qF -- "$2" < <(head -n 5 -- "$1" 2>/dev/null)
}

# Keep the temporary file in the transaction until the rename succeeds.
write_registry() {
  local tmp
  tmp="$(mktemp "$registry.tmp.XXXXXX")"
  scratch+=("$tmp")
  printf '%s\n' "$1" >"$tmp"
  chmod 0644 "$tmp"
  mv -fT -- "$tmp" "$registry"
}

kit_ref_effective() {
  local ref
  ref="$(optional_config --get skadia.guard.kitRef)" || return 1
  printf '%s\n' "${ref:-$DEFAULT_KIT_REF}"
}

# --- generated files -------------------------------------------------------

resolver_content() {
  cat <<'EOF'
#!/bin/sh
# skadia-guard-kit-resolver v2
# Prints the directory of the hook kit of this repository: the content of
# .githooks at the ref in skadia.guard.kitRef (default
# refs/remotes/origin/main), extracted once per tree id into the cache next
# to this file, its files write-protected. Before the path is printed the
# files are compared with the blob ids of the tree (one ls-tree, one
# hash-object, one find); a cached copy that differs is replaced by a fresh
# extraction, and if that fails the hook stops. The repository is derived
# from this file's location only and git environment variables are
# cleared, so nothing redirects the kit.
# Usage: kit-resolve [label]   (the label prefixes error messages)
# Written by scripts/dev/install-guard.sh; changes are overwritten.
label=${1:-kit}
unset GIT_DIR GIT_COMMON_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY \
  GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG_PARAMETERS GIT_CONFIG_COUNT \
  GIT_NAMESPACE GIT_REPLACE_REF_BASE GIT_NO_REPLACE_OBJECTS \
  GIT_QUARANTINE_PATH GIT_SHALLOW_FILE GIT_GRAFT_FILE
fail() {
  printf 'skadia-guard: %s: %s\nskadia-guard: fix: %s\n' "$label" "$1" "$2" >&2
  exit 1
}
case $0 in */*) bin=${0%/*} ;; *) bin=. ;; esac
guard=$(CDPATH='' cd -P -- "$bin/.." 2>/dev/null && pwd -P) ||
  fail "cannot locate the guard directory" "re-run scripts/dev/install-guard.sh"
common=${guard%/*}
g() { git --no-replace-objects --git-dir="$common" "$@"; }
EOF
  # A temporary probe resolves the proposed ref before it is published.
  if (($#)); then
    printf 'ref=%s\n' "$(sh_quote "$1")"
  else
    cat <<'EOF'
ref=$(git config --file "$common/config" --get skadia.guard.kitRef 2>/dev/null) || ref=
EOF
  fi
  cat <<'EOF'
[ -n "$ref" ] || ref=refs/remotes/origin/main
case $ref in
  -*) fail "invalid kit ref '$ref'" "git config skadia.guard.kitRef <ref>" ;;
esac
tree=$(g rev-parse --verify --quiet "$ref^{commit}:.githooks" 2>/dev/null) || tree=
if [ -z "$tree" ]; then
  if g rev-parse --verify --quiet "$ref^{commit}" >/dev/null 2>&1; then
    fail "kit ref '$ref' has no .githooks directory" \
      "point skadia.guard.kitRef at a ref that contains the hook kit"
  fi
  fail "kit ref '$ref' does not resolve" \
    "git fetch origin, or point skadia.guard.kitRef at an existing ref"
fi
case $tree in
  *[!0-9a-f]*) fail "unexpected object id '$tree' for '$ref'" "re-run scripts/dev/install-guard.sh" ;;
esac
kits=$guard/kit
[ ! -L "$kits" ] || fail "symbolic link at $kits" \
  "replace it with a real directory, then re-run scripts/dev/install-guard.sh"
kit=$kits/$tree
nl='
'
# matches <dir>: 0 when the directory holds exactly the regular files of the
# tree, each with its blob id.
matches() {
  list=$(g ls-tree -r --format='%(objectmode) %(objectname) %(path)' "$tree" 2>/dev/null) || return 1
  [ -n "$list" ] || return 1
  oids=
  paths=
  want=
  while IFS=' ' read -r mode oid path; do
    case $mode in 100644 | 100755) ;; *) return 1 ;; esac
    oids=$oids$oid$nl
    paths=$paths$path$nl
    want=${want}f
  done <<LIST
$list
LIST
  got=$(cd "$1" 2>/dev/null && printf '%s' "$paths" | g hash-object --no-filters --stdin-paths 2>/dev/null) || return 1
  [ "$got$nl" = "$oids" ] || return 1
  # One letter per entry that is not a directory: f regular file, o other.
  have=$(find "$1" -mindepth 1 \( -type d -o -type f -printf f -o -printf o \) 2>/dev/null) || return 1
  [ "$have" = "$want" ]
}
if [ -d "$kit" ] && matches "$kit"; then
  # <tree id>.used records the last use for --prune-kits (a redirection
  # updates its modification time without starting a process).
  : 2>/dev/null >"$kit.used" || :
  printf '%s\n' "$kit"
  exit 0
fi
# Extract into a private temporary directory, write-protect the files, then
# rename it into place. A concurrent first run that wins the rename makes
# ours a no-op; a cached copy that differs from the tree is moved aside
# first.
if mkdir -p "$kits" 2>/dev/null && tmp=$(mktemp -d "$kits/.tmp.XXXXXX" 2>/dev/null); then
  if g archive --format=tar "$tree" >"$tmp/archive" 2>/dev/null &&
    mkdir "$tmp/kit" && tar -x -f "$tmp/archive" -C "$tmp/kit" 2>/dev/null &&
    find "$tmp/kit" -type f -exec chmod a-w {} + 2>/dev/null; then
    if [ -d "$kit" ] && ! matches "$kit"; then
      mv -T "$kit" "$tmp/old" 2>/dev/null || :
    fi
    mv -T "$tmp/kit" "$kit" 2>/dev/null || :
  fi
  chmod -R u+w "$tmp" 2>/dev/null
  rm -rf "$tmp"
fi
[ -d "$kit" ] || fail "cannot extract the hook kit of '$ref' into $kits" \
  "check permissions and free space of $kits"
matches "$kit" || fail "the extracted hook kit $kit differs from the tree of '$ref' and cannot be replaced" \
  "chmod -R u+w $kit && rm -rf $kit, then run the hook again"
: 2>/dev/null >"$kit.used" || :
printf '%s\n' "$kit"
EOF
}

stub_content() {
  cat <<'EOF'
#!/bin/sh
# skadia-guard-stub v1
# Runs the hook of the same name from the pinned hook kit. pre-commit,
# commit-msg and pre-push stop when the kit cannot be found; post-checkout
# prints a notice and continues.
# Written by scripts/dev/install-guard.sh; changes are overwritten.
name=${0##*/}
case $0 in */*) dir=${0%/*} ;; *) dir=. ;; esac
case $name in post-checkout) block=0 ;; *) block=1 ;; esac
stop() {
  if [ "$block" = 1 ]; then exit 1; fi
  printf 'skadia-guard: %s: continuing without the kit hook\n' "$name" >&2
  exit 0
}
common=$(CDPATH='' cd -P -- "$dir/.." 2>/dev/null && pwd -P) || {
  printf 'skadia-guard: %s: cannot locate the git directory\nskadia-guard: fix: re-run scripts/dev/install-guard.sh\n' "$name" >&2
  stop
}
resolver=$common/skadia-guard/bin/kit-resolve
if [ ! -x "$resolver" ]; then
  printf 'skadia-guard: %s: kit resolver missing at %s\nskadia-guard: fix: re-run scripts/dev/install-guard.sh\n' "$name" "$resolver" >&2
  stop
fi
kit=$("$resolver" "$name" </dev/null) || stop
hook=$kit/$name
if [ ! -f "$hook" ] || [ ! -x "$hook" ]; then
  printf 'skadia-guard: %s: the hook kit has no executable %s\nskadia-guard: fix: point skadia.guard.kitRef at a ref whose .githooks contains %s\n' "$name" "$name" "$name" >&2
  stop
fi
exec "$hook" "$@"
EOF
}

# --- PATH inspection --------------------------------------------------------

is_launcher() { has_marker "$1" "$LAUNCHER_MARKER"; }

# launcher_registry <file>: the canonical path of the registry a launcher
# reads (the value install-guard.sh wrote into it); fails when it holds no
# absolute one.
launcher_registry() {
  local v
  v="$(sed -n 's/^registry=//p' "$1" 2>/dev/null | head -n 1)"
  [[ ${#v} -ge 2 && $v == \'*\' ]] || return 1
  v=${v:1:${#v}-2}
  v=${v//"'\\''"/"'"}
  [[ $v == /* ]] || return 1
  readlink -m -- "$v"
}

# scan_path [DIR] reads PATH the way the shell searches it: split at every
# colon, an empty entry (also a leading or trailing one) meaning the current
# directory and a relative entry resolved against it. It sets
#   path_bin_pos     index of the first absolute entry that is DIR (-1: none)
#   path_first_gh    the gh the shell runs from the current directory, and
#   path_first_pos   its entry index (-1: none)
#   path_real_gh     the first gh in an absolute entry that is not a
#   path_real_pos    launcher: the binary the launcher runs (-1: none)
#   path_unsafe      the first empty or relative entry, whose meaning
#   path_unsafe_pos  changes with the current directory (-1: none)
scan_path() { # [DIR]
  local want='' i d c rest entries=()
  path_bin_pos=-1 path_first_gh='' path_first_pos=-1 path_real_gh='' path_real_pos=-1
  path_unsafe='' path_unsafe_pos=-1
  if [[ -n ${1:-} ]]; then want="$(readlink -f -- "$1" 2>/dev/null || printf '%s' "$1")"; fi
  rest=${PATH-}
  while [[ $rest == *:* ]]; do
    entries+=("${rest%%:*}")
    rest=${rest#*:}
  done
  entries+=("$rest")
  for i in "${!entries[@]}"; do
    d=${entries[$i]}
    if [[ $d != /* ]]; then
      if ((path_unsafe_pos < 0)); then path_unsafe=$d path_unsafe_pos=$i; fi
      d=${d:-.}
    elif [[ -n $want && $path_bin_pos -lt 0 ]] &&
      [[ "$(readlink -f -- "$d" 2>/dev/null)" == "$want" ]]; then
      path_bin_pos=$i
    fi
    c="$d/gh"
    [[ -f $c && -x $c ]] || continue
    if ((path_first_pos < 0)); then path_first_gh=$c path_first_pos=$i; fi
    # The launcher itself looks at absolute entries only.
    [[ ${entries[$i]} == /* ]] || continue
    if ((path_real_pos < 0)) && ! is_launcher "$c"; then
      path_real_gh=$c
      path_real_pos=$i
    fi
  done
}

# unsafe_entry_text: path_unsafe for a message.
unsafe_entry_text() {
  if [[ -z $path_unsafe ]]; then
    printf "'' (an empty entry: the current directory)"
  else
    printf "'%s' (a relative entry, resolved against the current directory)" "$path_unsafe"
  fi
}

# --- registry ---------------------------------------------------------------

# Preserve trailing line breaks and reject partial or multiple results.
single_line() {
  local value
  value="$("$@" | LC_ALL=C tr '\000' '\r' && printf .)" &&
    [[ $value == *$'\n.' ]] || return 1
  value=${value%$'\n.'}
  [[ -n $value && $value != *[[:cntrl:]]* && $value != *\\* ]] && printf '%s' "$value"
}

url_slug() {
  local url=${1%/} slug
  url=${url%.git}
  [[ $url != *[%?#]* && $url != */../* && $url != */./* &&
     $url =~ (^|[/:])([A-Za-z0-9._-]+)/([A-Za-z0-9._-]+)$ ]] || return 1
  slug="${BASH_REMATCH[2]}/${BASH_REMATCH[3]}"
  [[ /$slug/ != */./* && /$slug/ != */../* ]] && printf '%s\n' "$slug"
}

origin_slug() {
  local url effective wt slug actual final LC_ALL=C
  url="$(single_line git -C "$MAIN_CHECKOUT" config --local --includes --get-all remote.origin.url)" || return 1
  slug="$(url_slug "$url")" || return 1
  for wt in "${worktrees[@]}"; do
    effective="$(single_line git -C "$wt" config --get-all remote.origin.url)" &&
      [[ $url == "$effective" ]] || return 1
    # Removal verifies the literal registration and receipt, independent
    # of the transport that would be used now.
    if [[ $action == uninstall ]]; then continue; fi
    effective="$(single_line git -C "$wt" remote get-url --all origin)" || return 1
    if [[ $url != "$effective" ]]; then
      actual="$(url_slug "$effective")" && [[ ${actual,,} == "${slug,,}" ]] &&
        final="$(single_line git -C "$wt" ls-remote --get-url -- "$effective")" &&
        [[ $final == "$effective" ]] || return 1
    fi
  done
  printf '%s\n' "$slug"
}

# --- install ----------------------------------------------------------------

# Check settings from every checkout, including inactive branch conditions.
# Only the repository's own path can be retired by the installer.
inspect_settings() { # install | doctor
  local stage=$1 wt keys scope origin file value settings
  path_settings=()
  for wt in "${worktrees[@]}"; do
    keys="$(git -C "$wt" config --includes --name-only --list)" && [[ -n $keys ]] ||
      die "cannot read configuration for $wt; check included files and retry"
    if [[ $'\n'${keys,,} == *$'\nincludeif.onbranch:'* ]]; then
      die "includeIf.onbranch in $wt can change hook settings on another branch; remove branch-dependent includes and retry"
    fi
    if settings="$(git -C "$wt" config --includes --show-scope --show-origin --get-all core.hooksPath)"; then
      while IFS=$'\t' read -r scope origin value; do
        [[ -n $scope && $origin == file:* ]] ||
          die "cannot verify core.hooksPath origin in $wt; check configuration and retry"
        file=${origin#file:}
        [[ $file == /* ]] || file="$wt/$file"
        file="$(readlink -f -- "$file")" || die "cannot resolve config file $file; check $wt"
        if [[ $stage == install && $scope == local && $file == "$repo_config" ]]; then continue; fi
        path_settings+=("$value ($scope config $file, seen from $wt)")
      done <<<"$settings"
    elif [[ $? != 1 ]]; then
      die "cannot read core.hooksPath in $wt; check configuration and retry"
    fi
  done
}

# Query the actual directory independently, even if a config lookup
# reported no setting.
inspect_directories() {
  local wt d
  wrong_dirs=()
  for wt in "${worktrees[@]}"; do
    if d="$(git -C "$wt" rev-parse --path-format=absolute --git-path hooks)" && [[ -n $d ]]; then
      d="$(readlink -m -- "$d")" || die "cannot resolve hooks in $wt; check core.hooksPath"
    else
      d='(git did not say)'
    fi
    [[ $d == "$hook_dir" ]] ||
      [[ -d $d && -d $hook_dir && $d -ef $hook_dir && $d/.. -ef $common_dir ]] ||
      wrong_dirs+=("$d (seen from $wt)")
  done
}

# add_multi <key> <record key> <value...>: adds each value to the
# multi-valued key unless present and records the ones added.
add_multi() {
  local key=$1 rec=$2 v existing list=() found
  shift 2
  read_values list "$key"
  for v in "$@"; do
    found=0
    for existing in "${list[@]}"; do [[ $existing == "$v" ]] && found=1; done
    if ((found == 0)); then
      gcfg --add "$key" "$v"
      gcfg --add "$rec" "$v"
      list+=("$v")
    fi
  done
}

# --- configuration and file replacement -------------------------------------

# Keep Git's config lock through validation and rollback. Edit a private
# copy so a failed series of config writes never publishes a partial record.
txn=''
active=0
rb_paths=()
saved=()
scratch=()
launcher_dirs=()
new_registry_lock=''
begin_change() {
  trap finish_change EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
  txn="$(mktemp -d "$common_dir/.guard.XXXXXX")"
  : >"$txn/lock"
  ln -T -- "$txn/lock" "$repo_config.lock" 2>/dev/null ||
    die "cannot acquire $repo_config.lock; wait for other configuration writes and retry"
  # Compare the parsed snapshot as well as the bytes. A failed or partial
  # read must never look like an empty section.
  [[ -f $repo_config && ! -L $repo_config ]] &&
    gcfg -z --get-regexp . >"$txn/settings" &&
    cp -p -- "$repo_config" "$txn/config" &&
    cmp -s -- "$repo_config" "$txn/config" &&
    git config --file "$txn/config" -z --list >"$txn/copy" &&
    cmp -s -- "$txn/settings" "$txn/copy" ||
    die "cannot snapshot $repo_config; check the configuration and retry"
  config_file="$txn/config"
  active=1
}

# Link the original inode beside the destination before any rename or
# removal. Remember empty slots too. All replacements use new inodes.
save_path() {
  local f=$1 backup=''
  if [[ -e $f || -L $f ]]; then
    [[ -f $f || -L $f ]] || die "cannot replace $f; move it aside and retry"
    backup="$(mktemp -d "$f.save.XXXXXX")"
    scratch+=("$backup")
    ln -PT -- "$f" "$backup/original" || die "cannot save $f; check permissions and retry"
  fi
  saved+=("$backup")
  rb_paths+=("$f")
}

publish_config() {
  save_path "$repo_config"
  mv -fT -- "$config_file" "$repo_config"
  config_file=$repo_config
}

restore_path() {
  local f=$1 backup=$2 inode current
  # Exclusive creation can lose a race. Remove only our own new inode.
  if [[ $backup == new:* ]]; then
    [[ ! -L $f && $f -ef ${backup#new:} ]] || return 0
    backup=''
  fi
  if [[ -n $backup ]]; then
    inode="$(stat -c '%d:%i' -- "$backup/original")" || return 1
    current="$(stat -c '%d:%i' -- "$f" 2>/dev/null)" || current=''
    [[ $current != "$inode" ]] || return 0
    mv -fT -- "$backup/original" "$f" || return 1
    current="$(stat -c '%d:%i' -- "$f")" && [[ $current == "$inode" ]]
  else
    rm -f -- "$f" && [[ ! -e $f && ! -L $f ]]
  fi
}

finish_change() {
  local st=$? i f ok=1
  trap '' HUP INT TERM
  set +e
  if ((active)); then
    ((st != 0)) || st=1
    for ((i=${#rb_paths[@]}-1; i>=0; i--)); do
      f=${rb_paths[i]}
      if ! restore_path "$f" "${saved[i]}"; then
        ok=0
        # The replacement stubs are still needed if Git still points at them.
        if [[ $f == "$repo_config" && $action == install ]]; then break; fi
      fi
    done
    if ((ok)); then
      printf 'install-guard: the operation stopped; the previous hooks and settings are back in place\n' >&2
    else
      printf 'install-guard: restoration incomplete; check %s and saved files before retrying:\n' "$repo_config" >&2
      printf '  %s\n' "$txn" "${scratch[@]}" >&2
    fi
  fi
  if [[ -n $txn && $txn/lock -ef $repo_config.lock ]]; then
    rm -f -- "$repo_config.lock" || st=1
  fi
  if ((ok)); then
    if [[ -n $txn ]]; then rm -rf -- "$txn"; fi
    for f in "${scratch[@]}"; do rm -rf -- "$f"; done
    if ((active)) || [[ $action == uninstall ]]; then
      if [[ -n $new_registry_lock && $new_registry_lock -ef /dev/fd/9 && ! -L $new_registry_lock &&
            ! -e $registry && ! -L $registry ]]; then
        rm -- "$new_registry_lock" || st=1
      fi
      for ((i=${#launcher_dirs[@]}-1; i>=0; i--)); do
        rmdir -- "${launcher_dirs[i]}" || st=1
      done
    fi
  fi
  exit "$st"
}

# Both the selected tree and the extracted files must be executable.
# The local record lets doctor check a gate without inspecting the launcher.
required_executables() {
  local registered
  required=("${KIT_REQUIRED[@]}")
  registered="$(optional_config --get skadia.guard.installedLauncher)" ||
    die "cannot read the installation record; check $repo_config"
  if ((want_gh)) || [[ $registered == true ]]; then required+=(gh-guard); fi
}

refuse_link() {
  [[ ! -L $1 ]] || die "refusing symbolic link at $1; replace it with a real directory and retry"
}

do_install() {
  local name f prev e n probe ref kit record required=() paths=() strict
  [[ -z $kit_ref || $kit_ref != -* ]] || die "invalid kit ref: $kit_ref"

  # Refuse before changing anything.
  refuse_link "$guard_dir"
  refuse_link "$guard_dir/bin"
  refuse_link "$kit_cache"
  refuse_link "$private_dir"
  inspect_settings install
  ((${#path_settings[@]} == 0)) ||
    die "core.hooksPath is set outside the repository config: ${path_settings[*]}; review and remove the overrides at their source"
  for name in "${HOOK_NAMES[@]}"; do
    f="$hook_dir/$name"
    if [[ -e $f || -L $f ]] && ! has_marker "$f" "$STUB_MARKER"; then
      if ((force)); then
        [[ ! -e $f.pre-guard && ! -L $f.pre-guard ]] ||
          die "cannot save $f; preserve the existing $f.pre-guard and resolve the hook conflict before retrying"
        continue
      fi
      printf 'install-guard: %s exists and is not a guard stub:\n' "$f" >&2
      head -n 3 -- "$f" 2>/dev/null | sed 's/^/install-guard:   /' >&2 || true
      die "move it away or re-run with --force (it is then kept as $name.pre-guard)"
    fi
  done
  if ((${#emails[@]} == 0)); then
    e="$(git config --get user.email 2>/dev/null || true)"
    [[ -n $e ]] || die "no user.email configured; pass --email ADDRESS"
    emails=("$e")
  fi
  if ((${#names[@]} == 0)); then
    n="$(git config --get user.name 2>/dev/null || true)"
    [[ -n $n ]] || die "no user.name configured; pass --name NAME"
    names=("$n")
  fi
  # Validate the exact values that will be retired, under config.lock.
  # The uninstall record represents one nonempty, single-line path.
  begin_change
  check_published_remotes || die "$published_error"
  read_values paths core.hooksPath
  if ((${#paths[@]})); then
    ((${#paths[@]} == 1)) ||
      die "multiple core.hooksPath values in $repo_config; consolidate them before installing"
    [[ -n ${paths[0]} && ${paths[0]} != *[$'\r\n']* ]] ||
      die "core.hooksPath in $repo_config is empty or contains a line break; choose one single-line path"
    strict="$(optional_config --bool --get skadia.guard.strict)" ||
      die "cannot read skadia.guard.strict; check $repo_config"
    [[ $strict != true ]] ||
      die "strict mode with core.hooksPath in $repo_config; resolve the routing conflict before installing"
  fi
  if ((want_gh)); then prepare_launcher; fi

  mkdir -p -- "$guard_dir/bin" "$hook_dir" 2>/dev/null ||
    die "cannot create $guard_dir/bin and $hook_dir; the previous hooks stay active"
  [[ ! -d $resolver ]] || die "cannot replace $resolver; move the directory aside and retry"
  mkdir -p -- "$private_dir" 2>/dev/null || die "cannot create $private_dir; the previous hooks stay active"
  chmod 0700 "$private_dir"

  record="$(optional_config --get skadia.guard.installRecord)"
  if [[ -z $record ]]; then
    if prev="$(gcfg --get skadia.guard.strict)"; then
      gcfg skadia.guard.previousStrict "$prev"
    else
      [[ $? == 1 ]] || die "cannot read skadia.guard.strict; check $repo_config"
    fi
    if prev="$(gcfg --get skadia.guard.kitRef)"; then
      gcfg skadia.guard.previousKitRef "$prev"
    else
      [[ $? == 1 ]] || die "cannot read skadia.guard.kitRef; check $repo_config"
    fi
    gcfg skadia.guard.installRecord true
  fi
  # Allowed identities, the kit ref, then strict mode (which requires
  # skadia.guard.allowedEmail; set -e stops before strict mode when a write
  # fails).
  add_multi skadia.guard.allowedEmail skadia.guard.addedAllowedEmail "${emails[@]}"
  add_multi skadia.guard.allowedName skadia.guard.addedAllowedName "${names[@]}"
  if [[ -n $kit_ref ]]; then
    gcfg skadia.guard.kitRef "$kit_ref"
    gcfg skadia.guard.setKitRef "$kit_ref"
  fi
  ref="$(kit_ref_effective)"
  probe="$(mktemp "$resolver.tmp.XXXXXX")"
  scratch+=("$probe")
  resolver_content "$ref" >"$probe"
  chmod 0755 "$probe"
  kit="$("$probe" install </dev/null)" || die "cannot resolve kit ref '$ref'; check the ref and retry"
  required_executables
  for name in "${required[@]}"; do
    [[ -f $kit/$name && -x $kit/$name ]] ||
      die "FAIL  kit ref '$ref' lacks executable .githooks/$name; select a complete kit"
  done
  e="$(list_seal_state "$probe")" ||
    die "$e; strict mode was not switched on. $SEAL_FIX, then re-run install-guard.sh"
  gcfg skadia.guard.strict true
  if ((want_gh)); then
    gcfg skadia.guard.installedLauncher true
    gcfg skadia.guard.launcherRegistry "$registry"
    gcfg skadia.guard.launcherPath "$launcher_dest"
  fi

  # Prepare every executable before replacing any active route.
  resolver_content >"$probe"
  for name in "${HOOK_NAMES[@]}"; do
    stub_content >"$txn/$name"
    chmod 0755 "$txn/$name"
  done
  if ((stale_launcher)); then verify_owner; fi
  save_path "$resolver"
  mv -fT -- "$probe" "$resolver"
  for name in "${HOOK_NAMES[@]}"; do
    f="$hook_dir/$name"
    save_path "$f"
    if [[ -e $f || -L $f ]] && ! has_marker "$f" "$STUB_MARKER"; then
      ((force)) || die "another hook appeared at $f; check it and retry"
      [[ ! -e $f.pre-guard && ! -L $f.pre-guard ]] || die "cannot save $f; check $f.pre-guard first"
      save_path "$f.pre-guard"
      mv -T -- "$f" "$f.pre-guard"
      gcfg --add skadia.guard.movedHook "$name"
      info "moved foreign hook $f to $f.pre-guard; restored by --uninstall"
    fi
    mv -fT -- "$txn/$name" "$f"
  done
  if ((${#paths[@]})); then
    gcfg skadia.guard.previousHooksPath "${paths[0]}"
    gcfg --unset-all core.hooksPath
  fi
  publish_config
  inspect_directories
  ((${#wrong_dirs[@]} == 0)) ||
    die "git runs the hooks in ${wrong_dirs[*]}, not in $hook_dir; inspect hook settings with install-guard.sh --doctor"
  info "checking the replacement:"
  run_doctor 1 || die "health check failed; fix the FAIL lines and retry"
  if ((want_gh)); then install_launcher; fi
  active=0
  info "installed hook stubs in $hook_dir"
}

launcher_src="$SCRIPT_DIR/gh-launcher.sh"
launcher_dest=''
repo_slug=''
previous_lock=''
recheck_launcher=0
stale_launcher=0
hint_only=0

launcher_error() {
  if [[ $action == doctor ]]; then
    doc_bad "gh launcher: $*"
    exit 1
  fi
  die "$*"
}

# The configuration records both endpoints. Missing or partial records
# cannot authorize replacement, transfer or removal.
launcher_record() {
  local flag
  recorded=0
  if ! flag="$(single_line gcfg --get-all skadia.guard.installedLauncher)"; then
    if gcfg --get-regexp '^skadia\.guard\.(installedlauncher|launcherregistry|launcherpath)$' >/dev/null || [[ $? != 1 ]]; then
      launcher_error "incomplete launcher record; check $repo_config"
    fi
    return
  fi
  [[ $flag == true ]] &&
    saved_registry="$(single_line gcfg --get-all skadia.guard.launcherRegistry)" &&
    saved_launcher="$(single_line gcfg --get-all skadia.guard.launcherPath)" &&
    [[ $saved_launcher == /*/gh && $saved_registry == /* ]] ||
    launcher_error "incomplete launcher record; check $repo_config"
  recorded=1
}

launcher_paths() {
  local root="${XDG_CONFIG_HOME:-$HOME/.config}/skadia-guard" dest
  if [[ -z $bin_dir ]]; then
    bin_dir="$HOME/.local/bin"
    if ((recorded)); then
      bin_dir=${saved_launcher%/gh}
    # A replacement clone has no local path. Use the external hint only
    # for diagnosis or explicit recovery, then verify it under lock.
    elif [[ ! -L $root/repos.launcher && -f $root/repos.launcher ]] &&
      dest="$(single_line sed -n 2p "$root/repos.launcher")" && [[ $dest == /*/gh ]]; then
      bin_dir=${dest%/gh}
      if [[ $action == install && $adopt == 0 ]]; then hint_only=1; fi
    fi
  fi
  [[ $root == /* && $bin_dir == /* && $root$bin_dir != *\\* && $root$bin_dir != *[[:cntrl:]]* ]] &&
    root="$(single_line readlink -m -- "$root")" &&
    bin_dir="$(single_line readlink -m -- "$bin_dir")" ||
    launcher_error "use absolute launcher and registry paths without a backslash or control character"
  registry="$root/repos"
  proof="$registry.launcher"
  launcher_dest="$bin_dir/gh"
  if ((recorded)) && [[ $registry != "$saved_registry" || $launcher_dest != "$saved_launcher" ]]; then
    launcher_error "expected $saved_registry and $saved_launcher; select the original HOME, XDG_CONFIG_HOME and --bin-dir"
  fi
}

# Rollback tries rmdir only on directories we created. It can remove an
# empty directory even while another installer holds its lock, so both can fail.
make_launcher_dir() {
  local parent=${1%/*}
  if [[ -d $1 ]]; then return; fi
  if [[ -n $parent ]]; then make_launcher_dir "$parent"; fi
  if ! mkdir -- "$1" 2>/dev/null; then
    # Another installer may have created it since the first check.
    [[ -d $1 && ! -L $1 ]] || launcher_error "cannot create $1; check permissions and retry"
    return
  fi
  launcher_dirs+=("$1")
  if [[ $1 == "${registry%/*}" ]]; then created_root=1; fi
}

# Only diagnostics wait for a busy directory. A failed lock operation
# must remain distinct from a timeout.
lock_directory() { # path for diagnostics, flock arguments
  local path=$1
  shift
  if [[ $action != doctor ]]; then
    flock -n "$@"
  elif flock -w "$DOCTOR_LOCK_WAIT" -E 42 "$@"; then
    return 0
  elif [[ $? == 42 ]]; then
    launcher_error "$path, another installation in progress there; retry"
  else
    return 1
  fi
}

# One launcher per bin directory. Lock its canonical directory before the
# registry, even for different configuration roots. Keep both through rollback.
lock_launcher() {
  local create=0 created_root=0 root=${registry%/*} lock=$registry.lock
  local stale="stale launcher record for $launcher_dest: launcher and ownership record absent, registry absent or marked unregistered. Run install-guard.sh --gh in this checkout, or install-guard.sh --uninstall here and then reinstall the hooks"
  if ((!recorded && !adopt && !hint_only)) && [[ $action == install ]]; then
    create=1
  elif ((recorded && !adopt)) && [[ ! -d $bin_dir || ! -d $root ]] && launcher_removed; then
    [[ $action != doctor ]] || launcher_error "$stale"
    create=1
  fi
  if ((create)); then make_launcher_dir "$bin_dir"; fi
  exec {bin_lock}<"$bin_dir" && lock_directory "$launcher_dest" "$bin_lock" && [[ $bin_dir -ef /dev/fd/$bin_lock ]] ||
    launcher_error "cannot lock $launcher_dest; check the directory and retry after other installations finish"
  if ((create)); then make_launcher_dir "$root"; fi
  if ((created_root)); then
    # Publish a new lock only after acquiring it, so rollback can remove
    # our file even if locking fails or another installer gets there first.
    lock="$(mktemp "$registry.lock.XXXXXX")"
    scratch+=("$lock")
  fi
  [[ ! -L $lock && ( ! -e $lock || -f $lock ) ]] &&
    exec 9>>"$lock" && flock -w 30 9 ||
    launcher_error "cannot lock $registry; check permissions and retry"
  if ((created_root)); then
    new_registry_lock=$registry.lock
    ln -T -- "$lock" "$registry.lock" || launcher_error "cannot claim $registry.lock; retry"
  fi
  # A waiter must not proceed on a lock unlinked during rollback.
  [[ $registry.lock -ef /dev/fd/9 ]] || launcher_error "$registry.lock changed; retry"
  if ((recorded && !adopt)) && launcher_removed; then
    [[ $action != doctor ]] || launcher_error "$stale"
    stale_launcher=1
  fi
}

# Keep the digest with the registry so it survives loss of the checkout.
# Bind it to both canonical endpoints and the exact registration.
launcher_digest() {
  local sum
  sum="$(single_line sha256sum <"$1")" && [[ $sum =~ ^[0-9a-f]{64}'  -'$ ]] &&
    printf '%s\n' "${sum%% *}"
}

launcher_proof() {
  printf '%s\n' "$1" "$launcher_dest" "$registry" "${repo_slug,,}" "$2"
}

verify_launcher() {
  local digest actual finish
  if ((recorded)); then
    finish="then run install-guard.sh --gh in this checkout, or install-guard.sh --uninstall here and then reinstall the hooks"
  else
    printf -v finish 'then run install-guard.sh --gh --bin-dir %q in this checkout' "$bin_dir"
  fi
  [[ ! -L $launcher_dest && -f $launcher_dest && -x $launcher_dest ]] ||
    launcher_error "cannot verify $launcher_dest; restore the original executable launcher"
  if [[ ! -L $proof && ! -e $proof ]]; then
    if [[ $1 != "$MAIN_CHECKOUT" ]]; then
      checkout_missing "$1" || launcher_error "no digest for $launcher_dest; check the installation at $1"
      launcher_error "no digest for $launcher_dest; after checking all three paths, remove $launcher_dest, $registry and $proof by hand if present, $finish"
    fi
    launcher_error "no digest for $launcher_dest; after checking both files, remove $launcher_dest and $registry by hand, $finish"
  fi
  [[ ! -L $proof && -f $proof ]] && digest="$(single_line head -n 1 -- "$proof")" &&
    [[ $digest =~ ^[0-9a-f]{64}$ ]] &&
    launcher_proof "$digest" "$1" | cmp -s -- - "$proof" ||
    launcher_error "cannot verify $proof for $launcher_dest; restore the original ownership record"
  actual="$(launcher_digest "$launcher_dest")" || launcher_error "cannot read $launcher_dest; check permissions"
  if [[ $actual != "$digest" ]]; then
    if [[ $1 != "$MAIN_CHECKOUT" ]] && ! checkout_missing "$1"; then
      launcher_error "$launcher_dest changed after installation; check the installation at $1"
    fi
    launcher_error "$launcher_dest changed after installation; restore the installed file or, after checking all three files, remove $launcher_dest, $registry and $proof by hand, $finish"
  fi
}

# A failed lookup alone does not establish absence. Check the first
# missing component below a searchable, physical directory.
checkout_missing() {
  local path=$1 parent error
  while [[ -n $path && ! -L $path && ! -e $path ]]; do
    parent=${path%/*}
    parent=${parent:-/}
    if [[ -d $parent ]]; then
      [[ -x $parent && $(single_line readlink -e -- "$parent") == "$parent" ]] || return 1
      error="$(LC_ALL=C stat -- "$path" 2>&1)" && return 1
      [[ $? == 1 && $error == *': No such file or directory' ]]
      return
    fi
    path=$parent
  done
  return 1
}

launcher_removed() {
  checkout_missing "$launcher_dest" && checkout_missing "$proof" || return 1
  checkout_missing "$registry" || {
    [[ ! -L $registry && -f $registry ]] &&
      printf '%s\n' "$REGISTRY_EMPTY_MARK" | cmp -s -- - "$registry"
  }
}

# Evidence that prevents takeover can be partial. Require a matching
# installation before identifying the registered checkout to its peers.
active_registration() {
  local MAIN_CHECKOUT=$1 worktrees=("$1") config_file=$1/.git/config slug
  local dir=$1/.git/skadia-guard
  [[ ! -L $dir && ! -L $dir/bin && ! -L $dir/kit && ! -L $dir/bin/kit-resolve &&
     -f $dir/bin/kit-resolve && -x $dir/bin/kit-resolve ]] &&
    has_marker "$dir/bin/kit-resolve" "$RESOLVER_MARKER" &&
    slug="$(origin_slug)" && [[ ${slug,,} == "${repo_slug,,}" ]] &&
    [[ $(single_line gcfg --get-all skadia.guard.installRecord) == true &&
       $(single_line gcfg --get-all skadia.guard.installedLauncher) == true &&
       $(single_line gcfg --get-all skadia.guard.launcherRegistry) == "$registry" &&
       $(single_line gcfg --get-all skadia.guard.launcherPath) == "$launcher_dest" ]]
}

# Check another checkout under the same lock its installer uses. Never
# invoke its resolver or treat missing executables as proof of uninstall.
check_previous() {
  local path=$1 gd=$1/.git dir record name
  local where="registered checkout is elsewhere at $1"
  local unknown="$where. Cannot verify its installation; check access and Git metadata there"
  if checkout_missing "$path"; then
    previous="$where and is missing"
    return
  fi
  [[ ! -L $path && -d $path && -x $path && $(single_line readlink -e -- "$path") == "$path" &&
     ! -L $gd && -d $gd && -x $gd ]] ||
    launcher_error "$unknown"
  if [[ -z $previous_lock ]]; then
    exec {previous_lock}<"$gd" || launcher_error "$unknown"
    if [[ $action != doctor ]]; then
      flock -n "$previous_lock" || launcher_error "$where. Cannot lock $gd; retry after other hook changes finish"
    elif flock -s -n -E 42 "$previous_lock"; then
      :
    elif [[ $? == 42 ]]; then
      # The owner may need the launcher or registry. Drop both before
      # waiting, then inspect the registration again under all locks.
      exec 9>&- {bin_lock}<&-
      lock_directory "$path" -s "$previous_lock" || launcher_error "$unknown"
      recheck_launcher=1
      return
    else
      launcher_error "$unknown"
    fi
  fi
  [[ $gd -ef /dev/fd/$previous_lock && ! -L $gd/config && -f $gd/config && -r $gd/config &&
     $(single_line git -C "$path" rev-parse --show-toplevel) == "$path" &&
     $(single_line git -C "$path" rev-parse --path-format=absolute --git-common-dir) == "$gd" ]] ||
    launcher_error "$unknown"
  local active_owner="$where. Uninstall there first with install-guard.sh --uninstall"
  if [[ $action == doctor ]]; then active_owner="$unknown"; fi
  if record="$(git config --file "$gd/config" --get-regexp '^skadia\.guard\.(installrecord|installedlauncher|launcherpath|launcherregistry)$' 2>&1)"; then
    # A moved checkout can retain both paths after a replacement clone
    # adopts the launcher. Only a verified active owner supersedes them.
    if ((!recorded || !adopt)) && active_registration "$path"; then
      if [[ $action == doctor ]]; then
        peer_note="registered at $path, commands from this checkout go through that launcher. Running install-guard.sh --doctor in $path reports the state of its policy"
        if ((recorded)); then
          peer_note="this checkout's launcher record is stale. The launcher is $peer_note. To clear the record, run install-guard.sh --uninstall here, then reinstall the hooks"
        fi
        return
      elif [[ $action == uninstall ]]; then
        peer_note="the launcher is registered at $path and was left in place"
        return
      fi
      local serves="The launcher already serves this project from $path"
      if ((recorded)); then
        launcher_error "$serves. This checkout's launcher record is stale. To clear it, run install-guard.sh --uninstall here, then reinstall the hooks. To move the registration, run install-guard.sh --uninstall there, then install-guard.sh --gh here, then reinstall the hooks in $path with install-guard.sh (without --gh)."
      fi
      launcher_error "The launcher is registered at $path. Running install-guard.sh --doctor in this checkout checks this shell's route to the launcher. To move the registration, run install-guard.sh --uninstall there, then install-guard.sh --gh --bin-dir $(printf %q "$bin_dir") here, then reinstall the hooks in $path with install-guard.sh (without --gh)."
    fi
    launcher_error "$active_owner"
  elif [[ $? != 1 || -n $record ]]; then
    launcher_error "$unknown"
  fi
  for dir in "$gd/skadia-guard" "$gd/skadia-guard/bin" "$gd/hooks"; do
    [[ ! -L $dir && ( ! -e $dir || ( -d $dir && -x $dir ) ) ]] || launcher_error "$unknown"
  done
  dir="$gd/skadia-guard/bin/kit-resolve"
  [[ ! -L $dir && ! -e $dir ]] || launcher_error "$active_owner"
  for name in "${HOOK_NAMES[@]}"; do
    dir="$gd/hooks/$name"
    [[ ! -L $dir ]] || launcher_error "$unknown"
    [[ -e $dir ]] || continue
    [[ -f $dir && -r $dir ]] || launcher_error "$unknown"
    if grep -F -- "$STUB_MARKER" "$dir" >/dev/null; then
      launcher_error "$active_owner"
    elif [[ $? != 1 ]]; then
      launcher_error "$unknown"
    fi
  done
  previous="$where without an active installation"
}

parse_registration() {
  owner=${1%%$'\t'*}
  other=${1#*$'\t'}
  [[ $owner =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ && $other == /* &&
     $other != *[[:cntrl:]]* && $other != *\\* ]]
}

# Only an explicit takeover may replace an intact launcher without a
# matching local record. Recheck all evidence just before publication.
verify_owner() {
  local slug row owner other previous
  peer_note=''
  slug="$(origin_slug)" && [[ $slug == "$repo_slug" ]] ||
    launcher_error "cannot verify origin of $MAIN_CHECKOUT; check remote.origin.url"
  if ((stale_launcher)); then
    launcher_removed || launcher_error "cannot confirm removal of $launcher_dest, $registry and $proof; check all three and retry"
    return
  fi
  if [[ -L $registry || -e $registry ]]; then
    [[ ! -L $registry && -f $registry && -r $registry ]] &&
      row="$(LC_ALL=C tr '\000' '\r' <"$registry" && printf .)" &&
      [[ $row == *$'\n.' && $row != *$'\r'* ]] &&
      printf '%s' "${row%.}" | cmp -s -- - "$registry" ||
      launcher_error "cannot verify $registry; restore the original registry"
    row=${row%$'\n.'}
    if [[ $row != "$REGISTRY_EMPTY_MARK" ]]; then
      if [[ $row == *$'\n'* ]]; then
        local line count=0
        while IFS= read -r line; do
          if parse_registration "$line" && ((++count > 1)); then
            launcher_error "more than one repository is registered. Only one guard policy is supported. Check $registry."
          fi
        done <<<"$row"
        launcher_error "unexpected extra line in $registry; it must hold exactly the one line the installer wrote"
      fi
      parse_registration "$row" || launcher_error "cannot verify $registry; restore the original registry"
      [[ ${owner,,} == "${repo_slug,,}" ]] ||
        launcher_error "origin does not match $registry ($owner at $other). Only one guard policy is supported. Check the registered origin"
      verify_launcher "$other"
      if [[ $other != "$MAIN_CHECKOUT" ]]; then
        check_previous "$other"
        if [[ -n $peer_note ]] || ((recheck_launcher)); then return 0; fi
      elif ((!recorded)); then
        previous="registered checkout at $other has no local launcher record"
      else
        return 0
      fi
      ((adopt)) || launcher_error "$previous. To take over $launcher_dest, run install-guard.sh --gh --adopt-launcher --bin-dir $(printf %q "$bin_dir")"
      return 0
    elif ((recorded || adopt)); then
      launcher_error "missing registration in $registry; restore the original registry"
    fi
  elif ((recorded || adopt)); then
    launcher_error "missing registry $registry; restore the original registry"
  fi
  if [[ -L $launcher_dest || -e $launcher_dest ]]; then
    [[ ! -L $launcher_dest && -f $launcher_dest ]] && owner="$(launcher_registry "$launcher_dest")" || owner=unknown
    if [[ $owner == "$registry" && ! -L $proof && ! -e $proof ]] && is_launcher "$launcher_dest"; then
      verify_launcher "$MAIN_CHECKOUT"
    fi
    launcher_error "$launcher_dest already exists (registry $owner); check its installation or use another --bin-dir"
  elif [[ -L $proof || -e $proof ]]; then
    launcher_error "unexpected record $proof for $launcher_dest; check the previous installation"
  fi
}

prepare_launcher() {
  [[ -f $launcher_src ]] || die "launcher source missing: $launcher_src"
  launcher_record
  launcher_paths
  repo_slug="$(origin_slug)" || launcher_error "cannot verify origin; configure one literal remote.origin.url"
  # A first installation may not even have directories to lock. This
  # preflight can only refuse; takeover still needs all proofs under lock.
  if ((adopt)) && launcher_removed; then
    launcher_error "no repository is registered in $registry, nothing to take over; run install-guard.sh --gh without --adopt-launcher"
  fi
  lock_launcher
  verify_owner
  ((hint_only == 0)) || launcher_error "registration changed for $launcher_dest; check $registry and retry with --bin-dir $(printf %q "$bin_dir")"
  scan_path "$bin_dir"
  ((path_bin_pos >= 0)) || die "$bin_dir is not on PATH"
  if ((path_unsafe_pos >= 0 && path_unsafe_pos < path_bin_pos)); then
    die "the PATH entry $(unsafe_entry_text) comes before $bin_dir, so the shell may run another gh than the launcher; remove it or move it behind $bin_dir"
  fi
  ((path_real_pos >= 0)) || die "no gh binary found on PATH besides the launcher"
  ((path_bin_pos < path_real_pos)) ||
    die "$bin_dir must come before $(dirname "$path_real_gh") on PATH"
  if ((path_first_pos >= 0 && path_first_pos < path_bin_pos)); then
    die "another launcher $path_first_gh precedes $launcher_dest; check PATH"
  fi
}

# launcher_content <registry> <resolver>: the launcher with both absolute
# paths written into it.
launcher_content() {
  local content reg res
  content="$(cat -- "$launcher_src")" || return 1
  [[ $content == *"'@SKADIA_GUARD_REGISTRY@'"* && $content == *"'@SKADIA_GUARD_RESOLVER@'"* &&
     $content == *"'@SKADIA_GUARD_SLUG@'"* ]] ||
    die "launcher source $launcher_src lacks its registration placeholders"
  reg="$(sh_quote "$1")"
  res="$(sh_quote "$2")"
  content=${content//"'@SKADIA_GUARD_SLUG@'"/"'${repo_slug,,}'"}
  content=${content//"'@SKADIA_GUARD_REGISTRY@'"/"$reg"}
  content=${content//"'@SKADIA_GUARD_RESOLVER@'"/"$res"}
  printf '%s\n' "$content"
}

shell_notice() {
  info "PATH order does not check a running shell's cache. In each active shell run hash -r or start a fresh shell, then verify that command -v gh prints $1"
}

publish_launcher_file() {
  local tmp=$1 dest=$2
  if ((recorded && !stale_launcher || adopt)); then
    save_path "$dest"
    mv -fT -- "$tmp" "$dest"
  else
    saved+=("new:$tmp")
    rb_paths+=("$dest")
    ln -T -- "$tmp" "$dest" 2>/dev/null ||
      die "$dest appeared while installing; check it and retry"
  fi
}

install_launcher() {
  local tmp receipt digest
  tmp="$(mktemp "$launcher_dest.tmp.XXXXXX")"
  scratch+=("$tmp")
  launcher_content "$registry" "$resolver" >"$tmp"
  chmod 0755 "$tmp"
  receipt="$(mktemp "$proof.tmp.XXXXXX")"
  scratch+=("$receipt")
  digest="$(launcher_digest "$tmp")" || die "cannot compute digest for $launcher_dest"
  launcher_proof "$digest" "$MAIN_CHECKOUT" >"$receipt"
  verify_owner
  save_path "$registry"
  write_registry "$repo_slug"$'\t'"$MAIN_CHECKOUT"
  publish_launcher_file "$receipt" "$proof"
  publish_launcher_file "$tmp" "$launcher_dest"
  adopt=0
  stale_launcher=0
  launcher_record
  ((recorded)) || die "missing launcher record in $repo_config"
  launcher_paths
  verify_owner
  info "launcher installed as $launcher_dest; registered $repo_slug -> $MAIN_CHECKOUT"
  shell_notice "$launcher_dest"
}

# --- uninstall --------------------------------------------------------------

# restore_key <key> <record key> <value the installer set>: puts back the
# value the first installation found, or removes the key when there was none
# and it still holds what the installer set.
restore_key() {
  local key=$1 prev cur set=$3
  if prev="$(gcfg --get "$2")"; then
    gcfg "$key" "$prev"
    info "restored $key ($prev)"
    return
  else
    [[ $? == 1 ]] || die "cannot read $2; check $repo_config"
  fi
  cur="$(optional_config --get "$key")"
  [[ -n $cur ]] || return 0
  if [[ -n $set && $cur == "$set" ]]; then
    gcfg --unset-all "$key"
  else
    info "kept $key ($cur): set after the installation"
  fi
}

# A missing value is harmless only when it was already absent. Never
# interpret a failed write as an absent key.
remove_added() { # key record-key
  local v added=()
  read_values added "$2"
  for v in "${added[@]}"; do
    if gcfg --fixed-value --get-all "$1" "$v" >/dev/null; then
      gcfg --fixed-value --unset-all "$1" "$v"
    else
      [[ $? == 1 ]] || die "cannot read $1; check $repo_config"
    fi
  done
}

remains_after_removal() {
  local v a found added=() values=()
  read_values added "$2"
  read_values values "$1"
  for v in "${values[@]}"; do
    [[ -n $v ]] || continue
    found=0
    for a in "${added[@]}"; do [[ $a == "$v" ]] && found=1; done
    ((found == 1)) || return 0
  done
  return 1
}

do_uninstall() {
  local name f prev record k set_ref strict moved=()
  begin_change
  record="$(optional_config --get skadia.guard.installRecord)"
  if [[ -z $record ]]; then
    active=0
    info "no installation record; nothing to uninstall"
    return 0
  fi
  [[ $record == true ]] || die "unexpected installation record; check $repo_config before uninstalling"
  launcher_record
  if ((recorded)); then
    launcher_paths
    repo_slug="$(origin_slug)" || launcher_error "cannot verify origin; check remote.origin.url"
    lock_launcher
    verify_owner
  fi
  prev="$(optional_config --get skadia.guard.previousHooksPath)"
  if [[ -n $prev ]]; then
    gcfg core.hooksPath "$prev"
    gcfg --unset-all skadia.guard.previousHooksPath
  fi
  read_values moved skadia.guard.movedHook
  restore_key skadia.guard.strict skadia.guard.previousStrict true
  set_ref="$(optional_config --get skadia.guard.setKitRef)"
  restore_key skadia.guard.kitRef skadia.guard.previousKitRef "$set_ref"
  # Strict mode restored as on needs an allowed address.
  strict="$(optional_config --bool --get skadia.guard.strict)"
  if [[ $strict == true ]] &&
    ! remains_after_removal skadia.guard.allowedEmail skadia.guard.addedAllowedEmail; then
    info "kept skadia.guard.allowedEmail: strict mode stays on (its value from before the installation) and needs an allowed address"
  else
    remove_added skadia.guard.allowedEmail skadia.guard.addedAllowedEmail
  fi
  remove_added skadia.guard.allowedName skadia.guard.addedAllowedName
  for k in installRecord installedLauncher launcherRegistry launcherPath previousStrict previousKitRef setKitRef movedHook addedAllowedEmail addedAllowedName; do
    if gcfg --get-all "skadia.guard.$k" >/dev/null; then
      gcfg --unset-all "skadia.guard.$k"
    else
      [[ $? == 1 ]] || die "cannot read skadia.guard.$k; check $repo_config"
    fi
  done

  if ((recorded)); then verify_owner; fi
  # Commit the configuration before retiring any stub. Rollback restores
  # all removed files before switching the configuration back.
  publish_config
  for name in "${HOOK_NAMES[@]}"; do
    f="$hook_dir/$name"
    if [[ -e $f || -L $f ]] && ! has_marker "$f" "$STUB_MARKER"; then
      info "kept $f (not a guard stub)"
      continue
    fi
    save_path "$f"
    if [[ " ${moved[*]} " == *" $name "* ]]; then
      [[ -e $f.pre-guard || -L $f.pre-guard ]] || die "restore the missing $f.pre-guard before uninstalling"
      save_path "$f.pre-guard"
      mv -fT -- "$f.pre-guard" "$f"
    else
      rm -f -- "$f"
    fi
  done
  if has_marker "$resolver" "$RESOLVER_MARKER"; then
    save_path "$resolver"
    rm -f -- "$resolver"
  fi
  if ((recorded)); then
    verify_owner
  fi
  if ((recorded)) && [[ -n $peer_note ]]; then
    info "$peer_note"
  elif ((recorded && !stale_launcher)); then
    save_path "$registry"
    save_path "$launcher_dest"
    save_path "$proof"
    write_registry "$REGISTRY_EMPTY_MARK"
    printf '%s\n' "$REGISTRY_EMPTY_MARK" | cmp -s -- - "$registry" ||
      die "cannot verify removal from $registry; check permissions and retry"
    rm -- "$launcher_dest" "$proof"
    info "removed $launcher_dest and the registration in $registry"
  fi
  active=0
  info "uninstalled; $private_dir and the kit cache were left in place"
}

# --- prune ------------------------------------------------------------------

do_prune() {
  local current='' d kept=0 tmp_old ordered=() now t link
  refuse_link "$guard_dir"
  refuse_link "$kit_cache"
  [[ -d $kit_cache ]] || { info "no kit cache"; return 0; }
  # Check the whole cache before the resolver updates it or pruning starts.
  link="$(find "$kit_cache" -type l -print -quit)" ||
    die "cannot inspect $kit_cache; check permissions and retry"
  [[ -z $link ]] || die "refusing symbolic link at $link; move it out of the kit cache and retry"
  # Order by last use (<tree id>.used, else the directory itself) before
  # resolving, which itself counts as a use.
  mapfile -t ordered < <(
    for d in "$kit_cache"/*/; do
      d=${d%/}
      [[ -d $d ]] || continue
      if [[ -f $d.used ]]; then
        printf '%s %s\n' "$(stat -c %Y "$d.used")" "$d"
      else
        printf '%s %s\n' "$(stat -c %Y "$d")" "$d"
      fi
    done | sort -rn
  )
  if [[ -x $resolver ]]; then current="$("$resolver" prune </dev/null 2>/dev/null || true)"; fi
  now="$(date +%s)"
  # Kept: the current kit, the two most recently used, and every kit used
  # within the last day (a long hook run may still be reading it).
  for d in "${ordered[@]}"; do
    t=${d%% *}
    d=${d#* }
    if [[ $d == "$current" ]]; then continue; fi
    if ((kept < 2)); then
      kept=$((kept + 1))
      continue
    fi
    if ((now - t < 86400)); then
      kept=$((kept + 1))
      continue
    fi
    chmod -R u+w -- "$d" 2>/dev/null || true
    rm -rf -- "$d" "$d.used"
    info "removed $d"
  done
  # Temporary extraction directories older than an hour are leftovers.
  while IFS= read -r tmp_old; do
    chmod -R u+w -- "$tmp_old" 2>/dev/null || true
    rm -rf -- "$tmp_old"
    info "removed $tmp_old"
  done < <(find "$kit_cache" -mindepth 1 -maxdepth 1 -name '.tmp.*' -mmin +60)
  info "kept ${current:+current kit $current and }$kept recently used kit(s)"
}

# --- doctor -----------------------------------------------------------------

doc_fail=0
doc_ok() { printf 'ok    %s\n' "$*"; }
doc_note() { printf 'note  %s\n' "$*"; }
doc_warn() { printf 'WARN  %s\n' "$*"; }
doc_bad() { printf 'FAIL  %s\n' "$*"; doc_fail=1; }

# Activation requires all five sources, even if a kit accepts a subset.
readonly LIST_FILES=(terms.block.txt words.block.txt terms.allow.txt paths.block.txt zones.tsv)

# list_seal_state: the seal check of the kit's engine (guard-scan
# --check-seal) for the lists in the private directory. Report missing
# sources even when the engine can only say that the lists are unsealed.
readonly SEAL_FIX="Regenerate the lists, or after checking them run guard-scan --seal-lists (in the checkout: .githooks/guard-scan --seal-lists)"
list_seal_state() {
  local kit out f status=0 missing="" required=("${LIST_FILES[@]}")
  if ! kit="$("${1:-$resolver}" install </dev/null 2>&1)"; then
    printf 'cannot check the seal of the private lists: the kit cannot be resolved: %s\n' "${kit//$'\n'/ | }"
    return 1
  fi
  if [[ ! -x $kit/guard-scan ]]; then
    printf 'cannot check the seal of the private lists: the kit has no guard-scan\n'
    return 1
  fi
  if out="$(cd "$MAIN_CHECKOUT" && "$kit/guard-scan" --check-seal </dev/null 2>&1)"; then
    required+=(lists.seal)
  else
    status=1
  fi
  for f in "${required[@]}"; do
    if [[ ! -f $private_dir/$f || ! -r $private_dir/$f ]]; then
      missing+="$f missing in $private_dir or unreadable; "
    fi
  done
  if [[ -n $missing ]]; then
    if ((status == 0)); then out=""; fi
    out="${missing}restore the complete lists${out:+; $out}"
    status=1
  fi
  printf '%s\n' "${out//$'\n'/ | }"
  return "$status"
}

# kit_matches <tree> <dir>: the resolver's comparison of an extracted kit
# with the tree (every blob id, no other file).
kit_matches() {
  local tree=$1 dir=$2 mode oid path oids='' paths='' want='' got have
  while IFS=' ' read -r mode oid path; do
    case $mode in 100644 | 100755) ;; *) return 1 ;; esac
    oids+="$oid"$'\n'
    paths+="$path"$'\n'
    want+=f
  done < <(git ls-tree -r --format='%(objectmode) %(objectname) %(path)' "$tree" 2>/dev/null)
  [[ -n $want ]] || return 1
  got="$(cd "$dir" && printf '%s' "$paths" |
    git --git-dir="$common_dir" hash-object --no-filters --stdin-paths 2>/dev/null)" || return 1
  [[ "$got"$'\n' == "$oids" ]] || return 1
  have="$(find "$dir" -mindepth 1 \( -type d -o -type f -printf f -o -printf o \) 2>/dev/null)"
  [[ $have == "$want" ]]
}

run_doctor() { # quick
  local q=$1 name f missing=() differ=() ref commit h mode behind newest age
  local tree dir scope v kit out st wt n line required=() checkouts=() engine=''
  read_worktrees

  for f in "$guard_dir" "$guard_dir/bin" "$kit_cache" "$private_dir"; do
    [[ ! -L $f ]] ||
      doc_bad "managed directory: symbolic link at $f (fix: replace it with a real directory, then re-run install-guard.sh)"
  done
  for name in "${HOOK_NAMES[@]}"; do
    f="$hook_dir/$name"
    if [[ -x $f ]] && has_marker "$f" "$STUB_MARKER"; then
      cmp -s -- "$f" <(stub_content) || differ+=("$name")
    else
      missing+=("$name")
    fi
  done
  if [[ -x $resolver ]] && has_marker "$resolver" "$RESOLVER_MARKER"; then
    cmp -s -- "$resolver" <(resolver_content) || differ+=("skadia-guard/bin/kit-resolve")
  else
    missing+=("skadia-guard/bin/kit-resolve")
  fi
  if ((${#missing[@]})); then
    doc_bad "stubs: missing or not guard stubs: ${missing[*]} (fix: re-run install-guard.sh)"
  elif ((${#differ[@]})); then
    doc_bad "stubs: differ from what install-guard.sh writes: ${differ[*]} (fix: re-run install-guard.sh)"
  else
    doc_ok "stubs: present in $hook_dir, as install-guard.sh writes them"
  fi

  inspect_settings doctor
  if ((${#path_settings[@]})); then
    doc_bad "core.hooksPath is set, strict mode rejects it: ${path_settings[*]} (review the named settings and remove the override at its source)"
  else
    doc_ok "core.hooksPath: unset"
  fi
  inspect_directories
  if ((${#wrong_dirs[@]})); then
    doc_bad "hook directory: git runs the hooks in ${wrong_dirs[*]}, not the stubs in $hook_dir (review the hook settings above and remove the override at its source)"
  else
    doc_ok "hook directory: git runs the stubs in $hook_dir"
  fi

  required_executables
  ref="$(kit_ref_effective)" || die "cannot read the kit ref; check $repo_config"
  commit="$(git rev-parse --verify --quiet "$ref^{commit}" 2>/dev/null || true)"
  if [[ -z $commit ]]; then
    doc_bad "kit ref '$ref' does not resolve (fix: git fetch origin, or git config skadia.guard.kitRef <ref>)"
  else
    missing=()
    for h in "${required[@]}"; do
      mode="$(git ls-tree "$commit" -- ".githooks/$h" 2>/dev/null | cut -d' ' -f1)"
      [[ $mode == 100755 ]] || missing+=("$h")
    done
    if ((${#missing[@]})); then
      doc_bad "kit ref '$ref' lacks executable .githooks/${missing[*]}"
    else
      doc_ok "kit ref '$ref' -> ${commit:0:12} with ${required[*]}"
    fi
    tree="$(git rev-parse --verify --quiet "$commit:.githooks" 2>/dev/null || true)"
    if [[ -n $tree ]]; then
      dir="$kit_cache/$tree"
      if [[ ! -d $dir ]]; then
        doc_note "kit cache: $tree not extracted yet (the next hook start extracts it)"
      elif kit_matches "$tree" "$dir"; then
        doc_ok "kit cache: $dir matches the tree"
      else
        doc_bad "kit cache: $dir differs from the tree of '$ref' (the next hook start extracts it again; fix: chmod -R u+w $dir && rm -rf $dir)"
      fi
    fi
    if git rev-parse --verify --quiet "refs/remotes/origin/main^{commit}" >/dev/null; then
      behind="$(git rev-list --count "$commit..refs/remotes/origin/main" -- .githooks)"
      if ((behind > 0)); then
        doc_note "kit is behind origin/main by $behind commit(s) touching .githooks"
      else
        doc_ok "kit contains every .githooks change on origin/main"
      fi
    else
      doc_note "origin/main not found; cannot compare the kit"
    fi
  fi

  if [[ "$(gcfg --get skadia.guard.strict 2>/dev/null || true)" == true ]]; then
    doc_ok "strict mode: on"
  else
    doc_bad "strict mode: off (fix: re-run install-guard.sh)"
  fi
  for scope in global system; do
    if v="$(git config "--$scope" --get skadia.guard.strict 2>/dev/null)"; then
      doc_warn "skadia.guard.strict=$v is set in the $scope config, which the hooks ignore; they read it from $repo_config only"
    fi
  done
  if check_published_remotes; then
    doc_ok "published remotes (skadia.guard.publishedRemote): none"
  else
    doc_bad "$published_error"
  fi
  for scope in global system; do
    if v="$(git config "--$scope" --get-all skadia.guard.publishedRemote 2>/dev/null)"; then
      doc_warn "skadia.guard.publishedRemote is set in the $scope config, which the hooks ignore; they read it from $repo_config only"
    fi
  done

  if [[ -d $private_dir ]]; then
    if [[ -f $private_dir/zones.tsv ]]; then
      doc_ok "private directory: present with zones.tsv"
    else
      doc_bad "private directory: zones.tsv missing in $private_dir"
    fi
    f="$private_dir/review.public-overlap.txt"
    if [[ -s $f ]]; then
      n="$(wc -l <"$f")"
      doc_note "review list: ${n// /} line(s) in $f, not blocked until sorted"
    fi
  else
    doc_bad "private directory: missing ($private_dir; fix: re-run install-guard.sh)"
  fi

  # The seal of the lists, in every mode: strict mode needs it, and a list
  # that differs from it stops every hook.
  if [[ -d $private_dir ]]; then
    if [[ ! -x $resolver ]]; then
      doc_bad "private lists: the seal cannot be checked without the resolver (fix: re-run install-guard.sh)"
    elif out="$(list_seal_state)"; then
      doc_ok "private lists: sealed"
    else
      doc_bad "private lists: $out (fix: ${SEAL_FIX,}; strict mode needs the seal)"
    fi
  fi

  # The engine's own environment check, from the resolved kit.
  if [[ -x $resolver ]]; then
    if ! kit="$("$resolver" doctor </dev/null 2>&1)"; then
      doc_bad "engine environment check: the kit cannot be resolved: ${kit//$'\n'/ | }"
    else
      for h in "${required[@]}"; do
        if [[ ! -f $kit/$h || ! -x $kit/$h ]]; then
          doc_bad "engine environment check: the kit has no executable $h (fix: check the kit ref and file permissions)"
        fi
      done
      if [[ -f $kit/guard-scan && -x $kit/guard-scan ]]; then
        engine="$kit/guard-scan"
      fi
    fi
  fi

  # Installation validates the replacement in the main checkout. Both
  # doctor modes also diagnose local settings in every linked checkout.
  checkouts=("$MAIN_CHECKOUT")
  if [[ $action == doctor ]]; then checkouts=("${worktrees[@]}"); fi
  for wt in "${checkouts[@]}"; do
    if [[ -n $engine ]]; then
      out="$(cd "$wt" && "$engine" --check-env --verbose </dev/null 2>&1)" && st=0 || st=$?
      if ((st == 0)); then
        doc_ok "engine environment check (guard-scan --check-env): passed [$wt]"
        while IFS= read -r line; do
          [[ -z $line ]] || doc_note "$line [$wt]"
        done <<<"$out"
      else
        doc_bad "engine environment check (guard-scan --check-env) failed: ${out//$'\n'/ | } [$wt]"
      fi
    fi
    f="$wt/.githooks/private-patterns.local.re"
    if [[ -e $f ]]; then
      n="$(wc -l <"$f" 2>/dev/null || echo '?')"
      doc_note "legacy pattern file: $f exists (${n// /} line(s))"
    else
      doc_ok "legacy pattern file: none in $wt/.githooks"
    fi
  done

  if ((q == 0)); then
    if [[ -d $private_dir ]]; then
      mode="$(stat -c %a "$private_dir")"
      if [[ $mode == 700 ]]; then
        doc_ok "private directory: mode 0700"
      else
        doc_bad "private directory: mode $mode, expected 0700 (fix: chmod 700 $private_dir)"
      fi
      newest="$(find "$private_dir" -maxdepth 1 -type f -name '*.txt' -printf '%T@\n' | sort -rn | head -n 1)"
      if [[ -z $newest ]]; then
        doc_note "term lists: none in $private_dir yet"
      else
        age=$((($(date +%s) - ${newest%.*}) / 86400))
        if ((age > LIST_MAX_AGE_DAYS)); then
          doc_note "term lists: newest is $age days old (regenerate them)"
        else
          doc_ok "term lists: newest is $age days old"
        fi
      fi
    fi

    if command -v gitleaks >/dev/null 2>&1; then
      # The hooks and the engine pass this option to both subcommands.
      if ! gitleaks git --ignore-gitleaks-allow --help >/dev/null 2>&1; then
        doc_bad "gitleaks: present but without git --ignore-gitleaks-allow (install a version that has the option for git and dir)"
      elif ! gitleaks dir --ignore-gitleaks-allow --help >/dev/null 2>&1; then
        doc_bad "gitleaks: present but without dir --ignore-gitleaks-allow (install a version that has the option for git and dir)"
      else
        doc_ok "gitleaks: present with git and dir"
      fi
    else
      doc_bad "gitleaks: not found on PATH"
    fi
  fi
  if [[ $action == doctor ]]; then check_launcher; fi
  return "$doc_fail"
}

# Only an absent local key is safe, including when its value would be empty.
check_published_remotes() {
  if gcfg --get-all skadia.guard.publishedRemote >/dev/null; then
    published_error="skadia.guard.publishedRemote is set; pre-push refuses every push (fix: git config --unset-all skadia.guard.publishedRemote)"
  elif [[ $? == 1 ]]; then
    return 0
  else
    published_error="cannot read skadia.guard.publishedRemote; check $repo_config and retry"
  fi
  return 1
}

check_stale_refs() {
  local out line stale=() r limit
  if ((offline)); then
    doc_note "stale remote-tracking refs: skipped (--offline)"
    return
  fi
  if limit="$(gcfg --get skadia.guard.remoteTimeout)"; then
    if [[ ! $limit =~ ^[1-9][0-9]{0,4}$ ]]; then
      doc_bad "invalid skadia.guard.remoteTimeout (set whole seconds from 1 to 99999)"
      return
    fi
  elif [[ $? == 1 ]]; then
    limit=$REMOTE_TIMEOUT_DEFAULT
  else
    doc_bad "cannot read skadia.guard.remoteTimeout; check $repo_config"
    return
  fi
  # Detach from the terminal and bound the whole transport process group.
  out="$(GIT_TERMINAL_PROMPT=0 GIT_ASKPASS=/bin/false SSH_ASKPASS_REQUIRE=never \
    setsid -w timeout -k 10 "$limit" git ls-remote --heads origin </dev/null 2>/dev/null)" || {
    case $? in
      124|137) doc_note "stale remote-tracking refs: no answer from origin within $limit s (skadia.guard.remoteTimeout)" ;;
      *) doc_note "stale remote-tracking refs: could not query origin" ;;
    esac
    return
  }
  declare -A remote=()
  while IFS=$'\t' read -r _ r; do
    [[ -n $r ]] && remote[${r#refs/heads/}]=1
  done <<<"$out"
  while IFS= read -r line; do
    r=${line#refs/remotes/origin/}
    [[ $r == HEAD ]] && continue
    [[ -n ${remote[$r]:-} ]] || stale+=("origin/$r")
  done < <(git for-each-ref --format='%(refname)' refs/remotes/origin/)
  if ((${#stale[@]})); then
    doc_bad "stale remote-tracking refs: ${stale[*]} (fix: git fetch --prune origin)"
  else
    doc_ok "stale remote-tracking refs: none"
  fi
}

check_launcher() {
  launcher_record
  launcher_paths
  if ((!recorded)) && [[ ! -L $proof && ! -e $proof ]] && { [[ -L $launcher_dest ]] || ! is_launcher "$launcher_dest"; }; then
    doc_note "gh launcher: not installed (optional: install-guard.sh --gh)"
    return
  fi
  repo_slug="$(origin_slug)" || launcher_error "cannot verify origin; check remote.origin.url"
  lock_launcher
  verify_owner
  if ((recheck_launcher)); then
    recheck_launcher=0
    lock_launcher
    verify_owner
  fi
  scan_path "$bin_dir"
  if [[ -z $path_real_gh ]]; then
    doc_bad "gh launcher: no real gh binary on PATH"
  elif ((path_bin_pos < 0 || path_first_pos != path_bin_pos)); then
    doc_bad "gh launcher: not first on PATH (first gh: ${path_first_gh:-none}; fix: check PATH for $launcher_dest)"
  elif ((path_unsafe_pos >= 0 && path_unsafe_pos <= path_first_pos)); then
    doc_bad "gh launcher: the PATH entry $(unsafe_entry_text) comes before $path_first_gh; move it behind $bin_dir"
  else
    if [[ -n $peer_note ]]; then
      doc_note "gh launcher: $peer_note"
    else
      doc_ok "gh launcher: $path_first_gh ahead of $path_real_gh, repository registered"
    fi
    shell_notice "$path_first_gh"
  fi
}

# A slow remote must not prevent an installer from taking the lock.
if [[ $action == doctor && $quick == 0 ]]; then check_stale_refs; fi

# Setup needs Git to acquire config.lock for its own write. Coordinate
# before either operation reads routing state, through the EXIT trap.
if [[ $action != prune ]]; then
  # Doctors can inspect one another's Git directories concurrently.
  # Setup, installation and removal still require exclusive access.
  guard_mode=-x
  if [[ $action == doctor ]]; then guard_mode=-s; fi
  exec {guard_lock}<"$common_dir" && flock -n "$guard_mode" "$guard_lock" ||
    die "cannot lock $common_dir; check flock and retry after other hook changes finish"
  if [[ $action != doctor ]]; then read_worktrees; fi
fi

case $action in
  install) do_install ;;
  uninstall) do_uninstall ;;
  prune) do_prune ;;
  doctor) run_doctor "$quick" ;;
esac
