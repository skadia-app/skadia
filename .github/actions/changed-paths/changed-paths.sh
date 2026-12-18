#!/usr/bin/env bash
# Decides whether the diff between a base commit and a head commit touches
# any of the given path patterns. Inputs come from the environment (see
# action.yml); the result goes to $GITHUB_OUTPUT, or to stdout without it.
#
# The decision fails open: every error, a force push and a missing base
# yield changed=true. The script itself exits non-zero only when it cannot
# write its output; callers treat an empty output as changed as well.
set -uo pipefail

# Never fetch missing objects behind our back in a partial clone; a missing
# object is an error and therefore a "changed".
export GIT_NO_LAZY_FETCH=1

paths_input="${INPUT_PATHS:-}"
base_input="${INPUT_BASE:-}"
last_success_of="${INPUT_LAST_SUCCESS_OF:-}"
forced="${INPUT_FORCED:-false}"
require_merge_head="${INPUT_REQUIRE_MERGE_HEAD:-false}"
head_input="${INPUT_HEAD:-HEAD}"

changed=true
reason=""
base_sha=""
head_sha=""
patterns=()
changed_files=()
matched_files=()

work_dir="$(mktemp -d)" || exit 1
trap 'rm -rf -- "$work_dir"' EXIT

# parse_patterns fills patterns from the newline-separated input. A pattern
# is an exact path or "<dir>/**"; anything else is rejected.
parse_patterns() {
  local line stem
  while IFS= read -r line || [[ -n "$line" ]]; do
    # Trim surrounding whitespace; skip empty lines.
    line="${line#"${line%%[![:space:]]*}"}"
    line="${line%"${line##*[![:space:]]}"}"
    [[ -z "$line" ]] && continue
    stem="$line"
    if [[ "$stem" == */'**' ]]; then
      stem="${stem%'/**'}"
    fi
    if [[ -z "$stem" || "$stem" == /* || "$stem" == *[\*\?\[]* ]]; then
      reason="invalid path pattern: $line"
      return 1
    fi
    patterns+=("$line")
  done <<< "$paths_input"
  if [[ ${#patterns[@]} -eq 0 ]]; then
    reason="no path patterns given"
    return 1
  fi
}

matches() {
  local file="$1" pattern
  for pattern in "${patterns[@]}"; do
    if [[ "$pattern" == */'**' ]]; then
      [[ "$file" == "${pattern%'**'}"* ]] && return 0
    else
      [[ "$file" == "$pattern" ]] && return 0
    fi
  done
  return 1
}

# last_success_base sets found_base to the head SHA of the newest successful
# push run of the workflow on the current branch, other than the current run
# (empty if there is none). It runs in the current shell so that reason
# survives.
found_base=""
last_success_base() {
  local repo="${GITHUB_REPOSITORY:-}" branch="${GITHUB_REF_NAME:-}" run_id="${GITHUB_RUN_ID:-}"
  if [[ -z "$repo" || -z "$branch" || -z "$run_id" ]]; then
    reason="GITHUB_REPOSITORY, GITHUB_REF_NAME or GITHUB_RUN_ID is not set"
    return 1
  fi
  if [[ ! "$last_success_of" =~ ^[A-Za-z0-9._-]+\.ya?ml$ ]]; then
    reason="invalid workflow file name: $last_success_of"
    return 1
  fi
  if [[ ! "$branch" =~ ^[A-Za-z0-9._/-]+$ ]]; then
    reason="unsupported branch name: $branch"
    return 1
  fi
  local runs_json="$work_dir/runs.json"
  if ! gh api "repos/$repo/actions/workflows/$last_success_of/runs?branch=$branch&event=push&status=success&per_page=20" \
      > "$runs_json"; then
    reason="could not list the runs of $last_success_of"
    return 1
  fi
  if ! found_base="$(jq -r --arg id "$run_id" \
      '[.workflow_runs[] | select((.id | tostring) != $id and .event == "push" and .conclusion == "success")] | first | .head_sha // empty' \
      < "$runs_json")"; then
    reason="could not read the runs of $last_success_of"
    return 1
  fi
}

decide() {
  parse_patterns || return 1

  if [[ "$forced" == "true" ]]; then
    reason="force push"
    return 1
  fi

  if ! head_sha="$(git rev-parse --verify --quiet "${head_input}^{commit}")"; then
    reason="head $head_input does not resolve to a commit"
    return 1
  fi

  if [[ "$require_merge_head" == "true" ]]; then
    local parent_line
    local -a parent_list
    if ! parent_line="$(git rev-list --parents -n 1 "$head_sha")"; then
      reason="could not read the parents of the head commit"
      return 1
    fi
    # Output: the commit followed by its parents.
    read -r -a parent_list <<< "$parent_line"
    if [[ ${#parent_list[@]} -ne 3 ]]; then
      reason="head is not a merge commit with two parents"
      return 1
    fi
  fi

  local base="$base_input"
  if [[ -n "$last_success_of" ]]; then
    if [[ -n "$base_input" ]]; then
      reason="base and last-success-of are mutually exclusive"
      return 1
    fi
    last_success_base || return 1
    base="$found_base"
    if [[ -z "$base" ]]; then
      reason="no earlier successful push run of $last_success_of"
      return 1
    fi
    if [[ ! "$base" =~ ^[0-9a-f]{40}$ ]]; then
      reason="unexpected head SHA in the run list: $base"
      return 1
    fi
  fi
  if [[ -z "$base" ]]; then
    reason="no base commit"
    return 1
  fi

  if ! base_sha="$(git rev-parse --verify --quiet "${base}^{commit}")"; then
    if [[ ! "$base" =~ ^[0-9a-f]{40}$ ]]; then
      reason="base $base does not resolve to a commit"
      return 1
    fi
    # Fetch the base commit alone, without file contents: the name-only
    # diff reads trees only.
    if ! git fetch --no-tags --depth=1 --filter=blob:none origin "$base"; then
      reason="could not fetch the base commit $base"
      return 1
    fi
    if ! base_sha="$(git rev-parse --verify --quiet "${base}^{commit}")"; then
      reason="base commit $base is missing after the fetch"
      return 1
    fi
  fi

  # Renames count on both sides: a file moved out of a watched directory
  # changes that directory as well.
  local diff_out="$work_dir/diff"
  if ! git diff --name-only --no-renames -z "$base_sha" "$head_sha" > "$diff_out"; then
    reason="git diff failed"
    return 1
  fi
  local file
  while IFS= read -r -d '' file; do
    changed_files+=("$file")
    if matches "$file"; then
      matched_files+=("$file")
    fi
  done < "$diff_out"

  if [[ ${#matched_files[@]} -gt 0 ]]; then
    changed=true
    reason="${#matched_files[@]} of ${#changed_files[@]} changed files match"
  else
    changed=false
    reason="none of ${#changed_files[@]} changed files match"
  fi
  return 0
}

if ! decide; then
  changed=true
  reason="${reason:-unexpected error}"
  echo "::warning::changed-paths: treating as changed: ${reason//$'\n'/ }"
fi
reason="${reason//$'\n'/ }"

echo "changed=$changed ($reason)"
echo "base=${base_sha:-none} head=${head_sha:-none}"
if [[ ${#matched_files[@]} -gt 0 ]]; then
  printf '  %s\n' "${matched_files[@]}"
fi

if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
  {
    echo "### Changed paths"
    echo
    echo "- changed: \`$changed\`"
    echo "- reason: $reason"
    echo "- base: \`${base_sha:-none}\`"
    echo "- head: \`${head_sha:-none}\`"
    if [[ ${#matched_files[@]} -gt 0 ]]; then
      echo "- matching files (up to 20):"
      # shellcheck disable=SC2016 # literal backticks for Markdown
      printf '  - `%s`\n' "${matched_files[@]:0:20}"
    fi
  } >> "$GITHUB_STEP_SUMMARY" || true
fi

output="${GITHUB_OUTPUT:-/dev/stdout}"
{
  echo "changed=$changed"
  echo "reason=$reason"
  echo "base=$base_sha"
} >> "$output"
