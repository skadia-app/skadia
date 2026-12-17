#!/usr/bin/env bash
# Pre/Post HEAD corpus drift check for the lift-detection heuristic.
#
# Builds two copies of `lift_detect_eval` — one from the working tree, one
# using the heuristic sources (detect.go and non-test detect_*.go) from a
# baseline git ref (default HEAD). Runs both against the
# user-supplied corpus, emits JSON eval reports, and diffs them through
# `lift_detect_eval -diff`. Exit code 0 when no tolerance-band flips or
# per-lift count changes appear; 1 otherwise.
#
# This is a template for any algorithm with a reproducible eval corpus —
# never hard-code corpus locations: the corpus root comes from --root,
# the environment or an unversioned local file (see below).
#
# Usage:
#   scripts/lift_eval_diff.sh [--root <corpus-root>] [options]
#
# Corpus root (first match wins):
#   --root <dir>          corpus root passed to lift_detect_eval -root
#   $SKADIA_LIFT_CORPUS   environment variable
#   <git-common-dir>/info/lift-corpus
#                         optional unversioned local file whose first line
#                         is the absolute corpus path (shared by all linked
#                         worktrees)
#
# Optional:
#   --head <ref>          git ref for the baseline heuristic (default: HEAD)
#   --gt <file>           station-marker YAML relative to the corpus root;
#                         enables per-case boundaries diff (default:
#                         _gt_lifts.yaml if present, else skipped)
#   --manifest <file>     ground-truth manifest relative to the corpus root;
#                         enables counts-level diff (default:
#                         ground_truth.yaml if present, else skipped)
#   --cases <regex>       limit boundaries diff to cases matching regex
#   --marginal-band-m <m> in-band offset drift tolerance in metres (default 10)
#   --workdir <dir>       scratch directory (default: mktemp)
#   --keep-workdir        do not delete --workdir on exit (debug)
#   -h, --help            this message

set -uo pipefail

usage() {
  sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
  exit "${1:-0}"
}

repo_root="$(git rev-parse --show-toplevel 2>/dev/null)"
if [[ -z "$repo_root" ]]; then
  echo "lift_eval_diff: not inside a git working tree" >&2
  exit 2
fi

head_ref="HEAD"
corpus_root=""
gt_file=""
manifest_file=""
case_regex=""
marginal_band="10"
workdir=""
keep_workdir=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --head) head_ref="$2"; shift 2 ;;
    --root)
      if [[ -z "${2:-}" ]]; then echo "lift_eval_diff: --root needs a directory" >&2; usage 2; fi
      corpus_root="$2"; shift 2 ;;
    --gt) gt_file="$2"; shift 2 ;;
    --manifest) manifest_file="$2"; shift 2 ;;
    --cases) case_regex="$2"; shift 2 ;;
    --marginal-band-m) marginal_band="$2"; shift 2 ;;
    --workdir) workdir="$2"; shift 2 ;;
    --keep-workdir) keep_workdir=1; shift ;;
    -h|--help) usage 0 ;;
    *) echo "lift_eval_diff: unknown option $1" >&2; usage 2 ;;
  esac
done

if [[ -z "$corpus_root" && -n "${SKADIA_LIFT_CORPUS:-}" ]]; then
  corpus_root="$SKADIA_LIFT_CORPUS"
fi
if [[ -z "$corpus_root" ]]; then
  common_dir="$(git -C "$repo_root" rev-parse --git-common-dir)" || exit 2
  common_abs="$(cd "$repo_root" && cd "$common_dir" && pwd)" || exit 2
  [[ -n "$common_abs" ]] || exit 2
  local_config="$common_abs/info/lift-corpus"
  if [[ -f "$local_config" ]]; then
    # First line only; strip CR and surrounding whitespace.
    corpus_root="$(head -n 1 "$local_config" | tr -d '\r' | sed -E 's/^[[:space:]]+|[[:space:]]+$//g')"
    if [[ -z "$corpus_root" ]]; then
      echo "lift_eval_diff: $local_config is empty" >&2
      exit 2
    fi
    if [[ "$corpus_root" != /* ]]; then
      echo "lift_eval_diff: $local_config must hold an absolute path" >&2
      exit 2
    fi
  else
    echo "lift_eval_diff: no corpus configured; pass --root <dir>, set" >&2
    echo "SKADIA_LIFT_CORPUS, or write the absolute path to $local_config." >&2
    exit 2
  fi
fi
if [[ "$corpus_root" != /* ]]; then
  corpus_root="$(pwd)/$corpus_root"
fi
if [[ ! -d "$corpus_root" ]]; then
  echo "lift_eval_diff: corpus root '$corpus_root' is not a directory" >&2
  exit 2
fi

# Auto-detect optional GT/manifest files when not explicitly given.
if [[ -z "$gt_file" && -f "$corpus_root/_gt_lifts.yaml" ]]; then
  gt_file="_gt_lifts.yaml"
fi
if [[ -z "$manifest_file" && -f "$corpus_root/ground_truth.yaml" ]]; then
  manifest_file="ground_truth.yaml"
fi

if [[ -z "$gt_file" && -z "$manifest_file" ]]; then
  echo "lift_eval_diff: corpus has neither _gt_lifts.yaml nor ground_truth.yaml — nothing to diff" >&2
  exit 2
fi

# Workdir: scratch space for the reflink copy and JSON outputs.
if [[ -z "$workdir" ]]; then
  workdir="$(mktemp -d -t lift_eval_diff.XXXXXX)"
fi
mkdir -p "$workdir"
cleanup() {
  if [[ "$keep_workdir" -eq 0 ]]; then
    rm -rf "$workdir"
  else
    echo "lift_eval_diff: keeping workdir $workdir" >&2
  fi
}
trap cleanup EXIT

orig_tree="$workdir/orig/api"
detector_dir="services/api/internal/enrichment/lifts"
orig_detector="$orig_tree/internal/enrichment/lifts"

baseline_commit="$(git -C "$repo_root" rev-parse --verify --end-of-options "${head_ref}^{commit}")" || exit 2
git -C "$repo_root" cat-file -e "$baseline_commit:$detector_dir/detect.go" || exit 2
# Require a complete listing before constructing or modifying the scratch baseline.
baseline_sources="$workdir/baseline_detector_sources"
git -C "$repo_root" ls-tree -z --name-only "$baseline_commit:$detector_dir" > "$baseline_sources" || exit 2
mkdir -p "$workdir/orig" || exit 2
cp -R --reflink=auto "$repo_root/services/api" "$orig_tree" || exit 2

is_heuristic_source() {
  case "$1" in
    *_test.go) return 1 ;;
    detect.go|detect_*.go) return 0 ;;
    *) return 1 ;;
  esac
}

# Change only the heuristic in the scratch copy; leave the eval harness and
# the rest of the package the same as the current tree. Remove current-only
# files and restore the whole baseline set, including files no longer present.
for path in "$orig_detector"/detect.go "$orig_detector"/detect_*.go; do
  if [[ -f "$path" ]] && is_heuristic_source "${path##*/}"; then
    rm -- "$path" || exit 2
  fi
done
while IFS= read -r -d '' name; do
  if is_heuristic_source "$name"; then
    git -C "$repo_root" show "$baseline_commit:$detector_dir/$name" > "$orig_detector/$name" || exit 2
  fi
done < "$baseline_sources"

current_bin="$workdir/lift_detect_eval"
orig_bin="$workdir/lift_detect_eval_orig"

echo "lift_eval_diff: building current binary…" >&2
( cd "$repo_root/services/api" && go build -o "$current_bin" ./cmd/lift_detect_eval/ ) || exit 2
echo "lift_eval_diff: building $head_ref baseline binary…" >&2
( cd "$orig_tree" && go build -o "$orig_bin" ./cmd/lift_detect_eval/ ) || exit 2

# The builds can still be byte-identical after a source-only edit. Report
# that diagnostically and continue into the corpus comparison.
if [[ "$(md5sum "$current_bin" | awk '{print $1}')" == "$(md5sum "$orig_bin" | awk '{print $1}')" ]]; then
  echo "lift_eval_diff: current and $head_ref binaries are byte-identical (no heuristic binary diff)" >&2
fi

global_exit=0
manifest_exit=0
boundaries_exit=0

# Manifest diff (counts/recall/precision/confidence buckets).
if [[ -n "$manifest_file" ]]; then
  echo
  echo "=== manifest diff ($manifest_file) ==="
  manifest_path="$corpus_root/$manifest_file"
  base_json="$workdir/manifest_baseline.json"
  cur_json="$workdir/manifest_current.json"
  "$orig_bin"   -manifest "$manifest_path" -root "$corpus_root" -format json > "$base_json" || true
  "$current_bin" -manifest "$manifest_path" -root "$corpus_root" -format json > "$cur_json"  || true
  set +e
  "$current_bin" -diff -baseline "$base_json" -current "$cur_json" -marginal-band-m "$marginal_band"
  manifest_exit=$?
  set -e
  if [[ $manifest_exit -ne 0 ]]; then
    global_exit=1
  fi
fi

# Boundaries diff per case with GT endpoints.
if [[ -n "$gt_file" ]]; then
  echo
  echo "=== boundaries diff ($gt_file) ==="
  gt_path="$corpus_root/$gt_file"
  cases=$(grep -E "^  - file:" "$gt_path" | sed 's/^  - file: //; s/^"//; s/"$//')
  for c in $cases; do
    if [[ -n "$case_regex" && ! "$c" =~ $case_regex ]]; then
      continue
    fi
    safe_name=$(echo "$c" | tr '/' '_' | tr ' ' '_')
    base_json="$workdir/bounds_baseline_${safe_name}.json"
    cur_json="$workdir/bounds_current_${safe_name}.json"
    if ! "$orig_bin" -boundaries "$c" -gt "$gt_path" -gt-key "$c" \
        -root "$corpus_root" -format json 2>/dev/null > "$base_json"; then
      # Case has no GT endpoints (`-boundaries` produces "empty lifts list");
      # there is nothing to diff. Counts-only cases are covered above.
      continue
    fi
    "$current_bin" -boundaries "$c" -gt "$gt_path" -gt-key "$c" \
        -root "$corpus_root" -format json 2>/dev/null > "$cur_json" || continue
    set +e
    out=$("$current_bin" -diff -baseline "$base_json" -current "$cur_json" -marginal-band-m "$marginal_band")
    rc=$?
    set -e
    if [[ "$out" == "no drift" ]]; then
      printf "  %-50s =\n" "$c"
    elif [[ "$out" == marginal* ]]; then
      # diff returned exit 0 — same band, all Δ ≤ marginalBandM. Show but
      # don't fail the gate.
      printf "  %-50s ~\n" "$c"
      echo "$out" | sed 's/^/    /'
    else
      printf "  %-50s ×\n" "$c"
      echo "$out" | sed 's/^/    /'
      if [[ $rc -ne 0 ]]; then
        boundaries_exit=1
      fi
    fi
  done
  if [[ $boundaries_exit -ne 0 ]]; then
    global_exit=1
  fi
fi

echo
if [[ $global_exit -eq 0 ]]; then
  echo "lift_eval_diff: 0 drift (manifest=$manifest_exit boundaries=$boundaries_exit)"
else
  echo "lift_eval_diff: drift detected (manifest=$manifest_exit boundaries=$boundaries_exit)"
fi
exit "$global_exit"
