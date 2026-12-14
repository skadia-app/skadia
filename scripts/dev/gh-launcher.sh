#!/bin/bash
# skadia-guard-gh-launcher v3
# Installed ahead of the real client by install-guard.sh --gh. The sole
# registration supplies the policy. Prefer the original kit for read
# classification if the registration is unusable.
fallback_slug='@SKADIA_GUARD_SLUG@'
registry='@SKADIA_GUARD_REGISTRY@'
fallback_resolver='@SKADIA_GUARD_RESOLVER@'

marker='# skadia-guard-gh-launcher'
empty_mark='# skadia-guard-registry: no repository registered'

case $registry in
  /*) ;;
  *)
    printf 'gh: this launcher was not installed by scripts/dev/install-guard.sh --gh; fix: run it there\n' >&2
    exit 1
    ;;
esac

# Nested invocations are checked too. Stop wrapper loops.
set -o pipefail
shopt -s lastpipe
depth=${SKADIA_GUARD_GH_DEPTH:-0}
case $depth in '' | *[!0-9]* | ?????*) depth=4 ;; esac
depth=$((depth + 1))
if [ "$depth" -gt 4 ]; then
  printf 'gh: refused: the launcher was started again from within gh or a wrapper named gh too often (nesting depth %s, a loop); fix: remove the other gh wrapper from PATH or call the real binary by its full path\n' "$depth" >&2
  exit 1
fi
SKADIA_GUARD_GH_DEPTH=$depth
export SKADIA_GUARD_GH_DEPTH

# Skip installed copies and links. Bound reads even for a binary client.
real=
IFS=: read -ra dirs <<<"$PATH"
for d in "${dirs[@]}"; do
  c=$d/gh
  [[ $d == /* && -f $c && -x $c ]] || continue
  { IFS= read -r -n 128 _ && IFS= read -r -n 128 l2; } <"$c" 2>/dev/null || l2=
  [[ $l2 == "$marker"* ]] && continue
  real=$c
  break
done

if [ -z "$real" ]; then
  printf 'gh: no gh binary found on PATH besides the launcher\n' >&2
  exit 127
fi

read_without_kit() {
  local group sub
  case "$#:$1" in
    1:--version | 1:version | 1:help) return 0 ;;
  esac
  # Only literal leading words. Leave aliases, options before the leaf
  # and method-dependent requests to the gate.
  while read -r group sub; do
    [[ -n $sub && $1 == "$group" && $2 == "$sub" ]] && return 0
  done <<'READS'
pr view
pr checks
pr list
pr diff
issue view
issue list
run view
run list
run watch
label list
release list
auth status
READS
  return 1
}

# Append a NUL only on success. A second delimiter, trailing data or
# missing newline invalidates the probe. lastpipe keeps read in this shell.
line() {
  local dest=$1 data extra
  shift
  { "$@" && printf '\0'; } | {
    IFS= read -r -d '' data && ! IFS= read -r -d '' extra && [[ -z $extra ]]
  } || return 1
  [[ $data == *$'\n' ]] || return 1
  data=${data%$'\n'}
  [[ -n $data && $data != *[[:cntrl:]]* && $data != *\\* ]] && printf -v "$dest" '%s' "$data"
}

# Run all policy probes in a subshell. Only the gate and client receive
# the caller's repository selectors.
clear_git() {
  unset GIT_DIR GIT_COMMON_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_CONFIG \
    GIT_CONFIG_PARAMETERS GIT_CONFIG_COUNT GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES \
    GIT_IMPLICIT_WORK_TREE GIT_GRAFT_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_PREFIX \
    GIT_SHALLOW_FILE GIT_NAMESPACE GIT_QUARANTINE_PATH GIT_CEILING_DIRECTORIES \
    "${!GIT_CONFIG_KEY_@}" "${!GIT_CONFIG_VALUE_@}"
}

url_slug() {
  local url=${1%/} slug
  url=${url%.git}
  [[ $url != *[%?#]* && $url != */../* && $url != */./* &&
     $url =~ (^|[/:])([A-Za-z0-9._-]+)/([A-Za-z0-9._-]+)$ ]] || return 1
  slug="${BASH_REMATCH[2]}/${BASH_REMATCH[3]}"
  [[ /$slug/ != */./* && /$slug/ != */../* ]] && printf '%s\n' "$slug"
}

# Verify the root and identity before running code from a checkout.
resolve() {
  local root=$1 slug=$2 expected=$3 top common url actual effective rewritten final guard resolver kit
  if [[ $root -ef ${original%/.git} ]]; then tried_original=1; fi
  reason="cannot verify checkout root of $slug"
  line top git -C "$root" rev-parse --show-toplevel &&
    [[ $top == "$root" && ! -L $top/.git && ( -d $top/.git || -f $top/.git ) ]] || return 1
  reason="cannot verify git directory of $root"
  line common git -C "$root" rev-parse --path-format=absolute --git-common-dir &&
    [[ $common == /* && -d $common && -x $common && ! -L $common &&
       ( -z $expected || $expected == "$common" ) &&
       ( -f $top/.git || $top/.git -ef $common ) ]] || return 1
  if [[ $common == "$original" ]]; then tried_original=1; fi
  if [[ -f $top/.git ]]; then
    local gitdir backlink
    line gitdir git -C "$root" rev-parse --absolute-git-dir &&
      [[ $gitdir == "$common"/worktrees/* && ! -L $gitdir ]] &&
      line backlink cat "$gitdir/gitdir" && [[ $backlink == "$top/.git" ]] || return 1
  fi
  reason="cannot verify origin of checkout $root"
  line url git -C "$root" config --local --includes --get-all remote.origin.url &&
    line actual git -C "$root" config --get-all remote.origin.url && [[ $actual == "$url" ]] &&
    actual="$(url_slug "$url")" && [[ -z $slug || ${slug,,} == "${actual,,}" ]] &&
    line effective git -C "$root" remote get-url --all origin || return 1
  # A single transport rewrite may change the address but not the project.
  if [[ $url != "$effective" ]]; then
    rewritten="$(url_slug "$effective")" && [[ ${rewritten,,} == "${actual,,}" ]] &&
      line final git -C "$root" ls-remote --get-url -- "$effective" &&
      [[ $final == "$effective" ]] || return 1
  fi
  guard=$common/skadia-guard
  resolver=$guard/bin/kit-resolve
  reason="cannot verify resolver for checkout $root"
  [[ ! -L $guard && ! -L $guard/bin && ! -L $guard/kit && ! -L $resolver && -f $resolver && -x $resolver ]] &&
    line kit "$resolver" gh </dev/null &&
    [[ ${kit%/*} == "$guard/kit" && ${kit##*/} =~ ^[0-9a-f]{40}([0-9a-f]{24})?$ && -d $kit && ! -L $kit ]] || return 1
  reason="the hook kit at $kit has no executable gh-guard"
  [[ -f $kit/gh-guard && -x $kit/gh-guard && ! -L $kit/gh-guard ]] || return 1
  selected="$common"$'\t'"$kit"
}

# A lost resolver does not erase a local record. Check search permissions
# before interpreting the absence of a component.
inactive() {
  local common=$1 dir record
  [[ -f $common/config && -r $common/config ]] || return 1
  for dir in "$common/skadia-guard" "$common/skadia-guard/bin"; do
    [[ ! -L $dir && ( ! -e $dir || ( -d $dir && -x $dir ) ) ]] || return 1
  done
  [[ ! -e $dir/kit-resolve && ! -L $dir/kit-resolve ]] || return 1
  record=$(git config --file "$common/config" --get-regexp '^skadia\.guard\.(installrecord|installedlauncher|launcherpath|launcherregistry)$' 2>&1)
  [[ $? == 1 && -z $record ]]
}

# Git can skip a broken .git and report a parent or no repository at
# all. Require physical discovery to account for the nearest metadata.
physical_view() {
  local dir top entry
  line dir pwd -P || return 1
  while [[ -n $dir ]]; do
    [[ -x $dir ]] || return 1
    if [[ -e $dir/.git || -L $dir/.git ]]; then
      if [[ -n $1 ]]; then
        [[ ! -L $dir/.git && ( -f $dir/.git || $dir/.git -ef $1 ) ]] &&
          line top git rev-parse --show-toplevel && [[ $top == "$dir" ]]
        return
      fi
      # An empty directory holds no repository metadata.
      [[ -d $dir/.git && -x $dir/.git && ! -L $dir/.git ]] &&
        entry=$(find "$dir/.git" -mindepth 1 -printf x -quit) && [[ -z $entry ]] || return 1
    fi
    dir=${dir%/*}
  done
  [[ -z $1 ]]
}

probe_view() {
  local common
  reason="cannot determine current repository"
  common=$(git rev-parse --path-format=absolute --git-common-dir 2>&1 | tr '\000' '\r'; status=$?; printf .; exit "$status")
  case "$?:$common" in
    "128:fatal: not a git repository (or any of the parent directories): .git"$'\n.' | \
    "128:fatal: not a git repository (or any parent up to mount point "*")"$'\n'"Stopping at filesystem boundary (GIT_DISCOVERY_ACROSS_FILESYSTEM not set)."$'\n.')
      [[ $1 == inherited ]] || physical_view ''
      return ;;
    0:/*$'\n.') common=${common%$'\n.'} ;;
    *) return 1 ;;
  esac
  [[ $common != *[[:cntrl:]]* && -d $common && -x $common && ! -L $common ]] || return 1
  [[ $1 == inherited ]] || physical_view "$common" || return 1
  reason="cannot determine resolver state in $common"
  if [[ ! -x $common/skadia-guard/bin/kit-resolve ]]; then
    inactive "$common"
    return
  fi
  reason="two protected checkouts or an ambiguous resolver"
  [[ $common == */.git && ( -z $protected || $protected == "$common" ) ]] || return 1
  protected=$common
}

select_policy() {
  local row slug root protected=''
  reason="registry $registry is missing, unreadable or malformed"
  [[ -f $registry && -r $registry && ! -L $registry ]] &&
    row=$(tr '\000' '\r' <"$registry" && printf .) &&
    [[ $row == *$'\n.' && $row != *$'\r'* ]] &&
    printf '%s' "${row%.}" | cmp -s -- - "$registry" || return 1
  row=${row%$'\n.'}
  if [[ $row == "$empty_mark" ]]; then
    probe_view inherited && clear_git && probe_view physical || return 1
    if [[ -z $protected ]]; then
      reason="uninstall marker conflicts with an active installation or inaccessible checkout"
      inactive "$original" || return 1
      selected=uninstalled
      return 0
    fi
    slug=''
    if [[ $protected == "$original" ]]; then slug=$fallback_slug; fi
    resolve "${protected%/.git}" "$slug" "$protected"
    return
  fi
  if [[ $row == *$'\n'* ]]; then
    if [[ $row == *$'\t/'*$'\n'*$'\t/'* ]]; then
      reason='more than one repository is registered. Only one guard policy is supported.'
    fi
    return 1
  fi
  slug=${row%%$'\t'*}
  root=${row#*$'\t'}
  [[ $slug =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ && $root == /* &&
     $root != *[[:cntrl:]]* && $root != *\\* ]] || return 1
  reason="no registered repository checkout exists at $root"
  [[ -d $root && -x $root ]] && clear_git && resolve "$root" "$slug" ''
}

# A non-regular registry forces the verified bootstrap gate to admit only
# its exact read-only forms, even if the registry changes during discovery.
discover() {
  export LC_ALL=C
  local selected reason tried_original=0 original=${fallback_resolver%/skadia-guard/bin/kit-resolve}
  if select_policy; then
    printf '%s' "$selected"
  else
    printf '%s\n' "$reason" && ((tried_original == 0)) &&
      [[ -d ${original%/.git} ]] && clear_git && resolve "${original%/.git}" "$fallback_slug" "$original" &&
      printf '%s' "$selected"
  fi
}

result=$(discover) || {
  # Dispatch after the table redirection has restored the caller's stdin.
  read_without_kit "$@" && exec "$real" "$@"
  printf 'gh: refused: %s. Nothing was sent. Run install-guard.sh --doctor. For a lost checkout use install-guard.sh --gh --adopt-launcher. The maintainer can call the real binary by its full path.\n' "${result%.}" >&2
  exit 1
}
[[ $result != uninstalled ]] || exec "$real" "$@"
reason=''
if [[ $result == *$'\n'* ]]; then
  reason=${result%%$'\n'*}
  result=${result#*$'\n'}
  registry=/dev/null
fi
kit_of=${result%%$'\t'*}
kit=${result#*$'\t'}
args=(--real-gh "$real" --registry "$registry" --kit-of "$kit_of" -- "$@")
[[ -n $reason ]] || exec "$kit/gh-guard" "${args[@]}"
"$kit/gh-guard" "${args[@]}" && exit 0
status=$?
printf 'gh: %s. Check the installation with install-guard.sh --doctor.\n' "${reason%.}" >&2
exit "$status"
