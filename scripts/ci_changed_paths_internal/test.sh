#!/usr/bin/env bash
# Tests for .github/actions/changed-paths/changed-paths.sh. Each test builds
# temporary Git repositories (a bare "origin" plus clones) and replaces gh
# with a stub that serves a canned run list, so no network is needed.
set -euo pipefail

# Git can export repository paths to child processes during a rebase.
# Fixture commands must always discover their own repository via git -C.
repo_vars="$(git rev-parse --local-env-vars)"
while IFS= read -r var; do
  unset "$var"
done <<< "$repo_vars"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
SCRIPT_UNDER_TEST="${SCRIPT_UNDER_TEST:-$SCRIPT_DIR/../../.github/actions/changed-paths/changed-paths.sh}"
TEST_ROOT="$(mktemp -d)"
trap 'rm -rf -- "$TEST_ROOT"' EXIT

# Isolate Git from the caller's configuration (hooks, signing, templates).
export GIT_CONFIG_NOSYSTEM=1
export GIT_CONFIG_GLOBAL="$TEST_ROOT/gitconfig"
git config --global user.email "test@example.invalid"
git config --global user.name "Test User"
git config --global init.defaultBranch main
git config --global protocol.file.allow always
git config --global advice.detachedHead false

# The race detector's path list; test_race_workflow_uses_the_list checks
# that go-race.yml passes the same list to the action.
RACE_PATHS='services/api/**
scripts/go-test-shard.sh
scripts/test_db.sh
scripts/test_db_internal/**
.github/workflows/go-race.yml
.github/actions/changed-paths/**
.github/actions/test-postgres/**'

# The image inputs per job of images.yml; test_images_workflow_uses_the_lists
# checks that each job passes its list to the action.
IMAGES_API_PATHS='frontend/**
LICENSE
scripts/legal/verify_web.py
scripts/check-licenses.py
.github/licenses/**
services/api/**
.dockerignore
config/brouter/**
docker-compose.yml
scripts/brouter_stack_internal/**
.github/workflows/images.yml
.github/actions/changed-paths/**'
IMAGES_FRONTEND_PATHS='frontend/**
LICENSE
scripts/legal/verify_web.py
scripts/check-licenses.py
.github/licenses/**
.github/workflows/images.yml
.github/actions/changed-paths/**'
IMAGES_ML_PATHS='services/ml/**
docker-compose.yml
.github/workflows/images.yml
.github/actions/changed-paths/**'

# gh stub: logs its arguments, fails on request, else prints the response.
FAKE_BIN="$TEST_ROOT/bin"
mkdir -p "$FAKE_BIN"
cat > "$FAKE_BIN/gh" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_GH_LOG"
if [[ "${FAKE_GH_FAIL:-0}" == 1 ]]; then
  echo "HTTP 502: Bad Gateway" >&2
  exit 1
fi
cat "$FAKE_GH_RESPONSE"
EOF
chmod +x "$FAKE_BIN/gh"
export FAKE_GH_LOG="$TEST_ROOT/gh.log"
export FAKE_GH_RESPONSE="$TEST_ROOT/runs.json"

run_test() {
  echo "=== $1 ==="
  "$1"
  echo "  PASS: $1"
}

fail() {
  echo "  FAIL: $*" >&2
  return 1
}

# new_origin creates a bare origin and a full working clone "src" of it.
# Prints the path of src; the origin is "$src.git".
new_origin() {
  local src
  src="$(mktemp -d "$TEST_ROOT/src.XXXXXXXX")"
  git init -q --bare "$src.git"
  git -C "$src.git" config uploadpack.allowAnySHA1InWant true
  git -C "$src.git" config uploadpack.allowFilter true
  git -C "$src" init -q
  git -C "$src" remote add origin "file://$src.git"
  write_file "$src" README.md "base"
  write_file "$src" services/api/main.go "package main"
  write_file "$src" docs/guide.md "guide"
  git -C "$src" add -A
  git -C "$src" commit -q -m base
  git -C "$src" push -q origin main
  printf '%s\n' "$src"
}

write_file() {
  mkdir -p "$(dirname "$1/$2")"
  printf '%s\n' "$3" > "$1/$2"
}

# commit_change writes a file in the repo, commits, prints the new SHA.
commit_change() {
  local repo="$1" path="$2" content="${3:-changed $(date +%s%N)}"
  write_file "$repo" "$path" "$content"
  git -C "$repo" add -A
  git -C "$repo" commit -q -m "change $path"
  git -C "$repo" rev-parse HEAD
}

# shallow_clone clones the tip of origin main with depth 1, as a CI
# checkout does. Prints its path.
shallow_clone() {
  local src="$1" dst
  dst="$(mktemp -d "$TEST_ROOT/clone.XXXXXXXX")"
  rmdir "$dst"
  git clone -q --depth=1 --no-tags "file://$src.git" "$dst"
  printf '%s\n' "$dst"
}

# runs_json writes the stub response. Arguments: id:sha:event:conclusion.
runs_json() {
  local entry id sha event conclusion items=()
  for entry in "$@"; do
    IFS=: read -r id sha event conclusion <<< "$entry"
    items+=("{\"id\":$id,\"head_sha\":\"$sha\",\"event\":\"$event\",\"conclusion\":\"$conclusion\"}")
  done
  local IFS=,
  printf '{"total_count":%d,"workflow_runs":[%s]}\n' "$#" "${items[*]}" > "$FAKE_GH_RESPONSE"
}

# run_cp runs the script in a repo. Further arguments are VAR=value
# assignments that override the defaults. Sets OUT_CHANGED, OUT_REASON and
# OUT_BASE from the written output.
run_cp() {
  local repo="$1"
  shift
  local out="$TEST_ROOT/output.$RANDOM"
  : > "$out"
  : > "$FAKE_GH_LOG"
  (
    cd "$repo"
    env -u GITHUB_STEP_SUMMARY \
      PATH="$FAKE_BIN:$PATH" \
      GITHUB_OUTPUT="$out" \
      GITHUB_REPOSITORY="example/repo" \
      GITHUB_REF_NAME="main" \
      GITHUB_RUN_ID="1000" \
      INPUT_PATHS="$RACE_PATHS" \
      INPUT_BASE="" \
      INPUT_LAST_SUCCESS_OF="" \
      INPUT_FORCED="false" \
      INPUT_REQUIRE_MERGE_HEAD="false" \
      INPUT_HEAD="HEAD" \
      "$@" \
      "$SCRIPT_UNDER_TEST"
  ) > "$TEST_ROOT/last.log" 2>&1 || fail "script exited non-zero: $(cat "$TEST_ROOT/last.log")"
  OUT_CHANGED="$(sed -n 's/^changed=//p' "$out")"
  OUT_REASON="$(sed -n 's/^reason=//p' "$out")"
  OUT_BASE="$(sed -n 's/^base=//p' "$out")"
  [[ "$(grep -c '^changed=' "$out")" == 1 ]] || fail "expected exactly one changed= line in: $(cat "$out")"
}

expect() {
  local want="$1" label="$2"
  if [[ "$OUT_CHANGED" != "$want" ]]; then
    fail "$label: changed=$OUT_CHANGED, want $want (reason: $OUT_REASON)"
  fi
}

expect_reason() {
  [[ "$OUT_REASON" == *"$1"* ]] || fail "reason '$OUT_REASON' does not contain '$1'"
}

test_every_listed_path_counts() {
  local src base sha path
  src="$(new_origin)"
  base="$(git -C "$src" rev-parse HEAD)"
  write_file "$src" scripts/go-test-shard.sh "shard"
  write_file "$src" scripts/test_db.sh "db"
  write_file "$src" scripts/test_db_internal/lib.sh "lib"
  write_file "$src" .github/workflows/go-race.yml "race"
  write_file "$src" .github/actions/changed-paths/changed-paths.sh "cp"
  write_file "$src" .github/actions/test-postgres/test-postgres.sh "db"
  git -C "$src" add -A
  git -C "$src" commit -q -m "add watched files"
  # Each commit changes exactly one file; compare it with its parent.
  for path in \
      services/api/main.go \
      services/api/internal/deep/nested/file_test.go \
      scripts/go-test-shard.sh \
      scripts/test_db.sh \
      scripts/test_db_internal/lib.sh \
      scripts/test_db_internal/new.sh \
      .github/workflows/go-race.yml \
      .github/actions/changed-paths/changed-paths.sh \
      .github/actions/changed-paths/action.yml \
      .github/actions/test-postgres/test-postgres.sh \
      .github/actions/test-postgres/action.yml; do
    sha="$(commit_change "$src" "$path")"
    run_cp "$src" INPUT_BASE="$sha^" INPUT_HEAD="$sha"
    expect true "$path"
  done
  # A deletion inside a watched directory counts too.
  git -C "$src" rm -q services/api/main.go
  git -C "$src" commit -q -m "delete"
  run_cp "$src" INPUT_BASE="HEAD^"
  expect true "deleted services/api/main.go"
  # Counter-checks: neighbours of every pattern do not match.
  for path in \
      services/apis/main.go \
      services/ml/app.py \
      services/api.md \
      frontend/src/app.ts \
      scripts/go-test-shard.sh.orig \
      scripts/test_db.shx \
      scripts/test_db_internal2/lib.sh \
      scripts/other.sh \
      .github/workflows/go-race.yml.bak \
      .github/workflows/tests.yml \
      .github/actions/changed-paths-extra/action.yml \
      .github/actions/report-scheduled-failure/action.yml \
      docs/guide.md; do
    sha="$(commit_change "$src" "$path")"
    run_cp "$src" INPUT_BASE="$sha^" INPUT_HEAD="$sha"
    expect false "$path"
  done
  # Several commits at once: the diff spans all of them.
  sha="$(commit_change "$src" docs/a.md)"
  commit_change "$src" services/api/x.go > /dev/null
  commit_change "$src" docs/b.md > /dev/null
  run_cp "$src" INPUT_BASE="$sha"
  expect true "backend change in the middle of a range"
  [[ "$OUT_BASE" == "$sha" ]] || fail "base output $OUT_BASE, want $sha"
  run_cp "$src" INPUT_BASE="$base" INPUT_PATHS="docs/**"
  expect true "custom pattern list"
}

test_renames_count_on_both_sides() {
  local src
  src="$(new_origin)"
  write_file "$src" services/api/moved.go "package moved // a file with enough content to be detected as a rename"
  write_file "$src" docs/incoming.go "package incoming // a file with enough content to be detected as a rename"
  write_file "$src" docs/plain.txt "a file outside every watched path, long enough for rename detection"
  git -C "$src" add -A
  git -C "$src" commit -q -m "add files"

  # Out of a watched directory: only the old path is watched.
  mkdir -p "$src/docs/out"
  git -C "$src" mv services/api/moved.go docs/out/moved.go
  git -C "$src" commit -q -m "move out"
  # The fixture really is a rename: with detection, only the new path shows.
  [[ "$(git -C "$src" diff --name-only -M HEAD^ HEAD)" == "docs/out/moved.go" ]] \
    || fail "fixture is not detected as a rename"
  run_cp "$src" INPUT_BASE="HEAD^"
  expect true "rename out of services/api"

  # Into a watched directory: only the new path is watched.
  git -C "$src" mv docs/incoming.go services/api/incoming.go
  git -C "$src" commit -q -m "move in"
  run_cp "$src" INPUT_BASE="HEAD^"
  expect true "rename into services/api"

  # Counter-check: a rename outside every watched path.
  git -C "$src" mv docs/plain.txt docs/renamed.txt
  git -C "$src" commit -q -m "rename outside"
  run_cp "$src" INPUT_BASE="HEAD^"
  expect false "rename outside the watched paths"
}

test_force_push_runs() {
  local src
  src="$(new_origin)"
  commit_change "$src" docs/guide.md > /dev/null
  run_cp "$src" INPUT_BASE="HEAD^" INPUT_FORCED="true"
  expect true "force push"
  expect_reason "force push"
  # Counter-check: the same diff without force push.
  run_cp "$src" INPUT_BASE="HEAD^" INPUT_FORCED="false"
  expect false "same diff, no force push"
}

test_missing_base_runs() {
  local src head base
  src="$(new_origin)"
  base="$(git -C "$src" rev-parse HEAD)"
  head="$(commit_change "$src" docs/guide.md)"
  git -C "$src" push -q origin main

  run_cp "$src"
  expect true "neither base nor last-success-of"
  expect_reason "no base"

  runs_json
  run_cp "$src" INPUT_LAST_SUCCESS_OF="go-race.yml"
  expect true "empty run list"
  expect_reason "no earlier successful push run"

  # The only successful run is the current one (a re-run of all jobs).
  runs_json "1000:$head:push:success"
  run_cp "$src" INPUT_LAST_SUCCESS_OF="go-race.yml"
  expect true "only the current run"

  # Counter-check: an earlier successful run provides the base.
  runs_json "1000:$head:push:success" "990:$base:push:success"
  run_cp "$src" INPUT_LAST_SUCCESS_OF="go-race.yml"
  expect false "earlier successful run"
  [[ "$OUT_BASE" == "$base" ]] || fail "base $OUT_BASE, want $base"

  # A malformed SHA from the API is not trusted.
  runs_json "990:HEAD:push:success"
  run_cp "$src" INPUT_LAST_SUCCESS_OF="go-race.yml"
  expect true "malformed head_sha"
}

test_failed_fetch_runs() {
  local src base clone stranger
  src="$(new_origin)"
  base="$(git -C "$src" rev-parse HEAD)"
  commit_change "$src" docs/guide.md > /dev/null
  git -C "$src" push -q origin main
  clone="$(shallow_clone "$src")"
  ! git -C "$clone" cat-file -e "$base^{commit}" 2>/dev/null \
    || fail "fixture: the shallow clone already has the base commit"

  # A commit the origin does not have.
  stranger="$(mktemp -d "$TEST_ROOT/stranger.XXXXXXXX")"
  git -C "$stranger" init -q
  git -C "$stranger" commit -q --allow-empty -m stranger
  run_cp "$clone" INPUT_BASE="$(git -C "$stranger" rev-parse HEAD)"
  expect true "base missing on origin"
  expect_reason "could not fetch"

  # Counter-check: a base the origin has is fetched and compared.
  run_cp "$clone" INPUT_BASE="$base"
  expect false "base fetched from origin"
  git -C "$clone" cat-file -e "$base^{commit}" || fail "base was not fetched"

  # An abbreviated SHA that is not present is not fetched.
  run_cp "$clone" INPUT_BASE="0123456"
  expect true "abbreviated unknown base"
}

test_api_failure_runs() {
  local src base
  src="$(new_origin)"
  base="$(git -C "$src" rev-parse HEAD)"
  commit_change "$src" docs/guide.md > /dev/null
  runs_json "990:$base:push:success"
  run_cp "$src" INPUT_LAST_SUCCESS_OF="go-race.yml" FAKE_GH_FAIL=1
  expect true "gh api fails"
  expect_reason "could not list the runs"
  # Counter-check: the same response without the failure.
  run_cp "$src" INPUT_LAST_SUCCESS_OF="go-race.yml"
  expect false "gh api succeeds"
  # Invalid JSON.
  echo "not json" > "$FAKE_GH_RESPONSE"
  run_cp "$src" INPUT_LAST_SUCCESS_OF="go-race.yml"
  expect true "invalid JSON"
}

# A newer push cancels a waiting run. The base must be the last successful
# run, not the parent of the push: push A changed the backend, its run was
# displaced, push B changes only docs.
test_displaced_run_uses_last_success() {
  local src s a b clone
  src="$(new_origin)"
  s="$(git -C "$src" rev-parse HEAD)"
  a="$(commit_change "$src" services/api/main.go)"
  b="$(commit_change "$src" docs/guide.md)"
  git -C "$src" push -q origin main
  clone="$(shallow_clone "$src")"
  [[ "$(git -C "$clone" rev-parse HEAD)" == "$b" ]] || fail "fixture: clone is not at B"

  # The run list is filtered on the server, but the script checks event and
  # conclusion again: A's cancelled run and a successful pull-request run
  # must not serve as base.
  runs_json "1000:$b:push:success" "995:$a:push:cancelled" "994:$a:pull_request:success" "980:$s:push:success"
  run_cp "$clone" INPUT_LAST_SUCCESS_OF="go-race.yml"
  expect true "displaced backend push"
  [[ "$OUT_BASE" == "$s" ]] || fail "base $OUT_BASE, want last successful run $s"
  grep -Fq "repos/example/repo/actions/workflows/go-race.yml/runs?branch=main&event=push&status=success&per_page=20" "$FAKE_GH_LOG" \
    || fail "unexpected API request: $(cat "$FAKE_GH_LOG")"

  # Counter-check: comparing with the push's parent would skip the run.
  run_cp "$clone" INPUT_BASE="$a"
  expect false "parent of the push as base"

  # Once a run at A succeeded, B alone changes nothing watched.
  runs_json "990:$a:push:success" "980:$s:push:success"
  run_cp "$clone" INPUT_LAST_SUCCESS_OF="go-race.yml"
  expect false "last successful run at A"
}

test_invalid_input_runs() {
  local src
  src="$(new_origin)"
  commit_change "$src" docs/guide.md > /dev/null
  local pattern
  for pattern in 'services/*/x' 'services/api/*' '/services/api/**' '**' 'docs/[ab].md'; do
    run_cp "$src" INPUT_BASE="HEAD^" INPUT_PATHS="$pattern"
    expect true "pattern $pattern"
    expect_reason "invalid path pattern"
  done
  run_cp "$src" INPUT_BASE="HEAD^" INPUT_PATHS="  "
  expect true "empty pattern list"
  runs_json
  run_cp "$src" INPUT_BASE="HEAD^" INPUT_LAST_SUCCESS_OF="go-race.yml"
  expect true "base and last-success-of together"
  expect_reason "mutually exclusive"
  run_cp "$src" INPUT_BASE="HEAD^" INPUT_HEAD="no-such-ref"
  expect true "unknown head"
  run_cp "$src" INPUT_LAST_SUCCESS_OF="../evil"
  expect true "invalid workflow name"
  # Counter-check: whitespace and blank lines around valid patterns.
  run_cp "$src" INPUT_BASE="HEAD^" INPUT_PATHS=$'\n  services/api/**  \n\n'
  expect false "valid patterns with whitespace"
}

# Pull-request checkouts are merge commits: HEAD^1 is the base branch.
test_require_merge_head() {
  local src
  src="$(new_origin)"
  git -C "$src" switch -q -c feature
  commit_change "$src" docs/guide.md > /dev/null
  git -C "$src" switch -q main
  commit_change "$src" services/api/main.go > /dev/null
  git -C "$src" merge -q --no-ff -m merge feature

  # Only the feature side (docs) differs from HEAD^1.
  run_cp "$src" INPUT_BASE="HEAD^1" INPUT_REQUIRE_MERGE_HEAD="true"
  expect false "merge commit, docs only"
  run_cp "$src" INPUT_BASE="HEAD^1" INPUT_REQUIRE_MERGE_HEAD="true" INPUT_PATHS="docs/**"
  expect true "merge commit, matching docs"

  # A single-parent head fails open.
  commit_change "$src" docs/other.md > /dev/null
  run_cp "$src" INPUT_BASE="HEAD^1" INPUT_REQUIRE_MERGE_HEAD="true"
  expect true "single-parent head"
  expect_reason "not a merge commit"
  # Counter-check: the same head without the requirement.
  run_cp "$src" INPUT_BASE="HEAD^1" INPUT_REQUIRE_MERGE_HEAD="false"
  expect false "single-parent head, no requirement"
}

# workflow_paths prints the block scalar after the changed-paths step's
# "paths: |" in a workflow, up to the first line that is not indented deeper
# than the key.
workflow_paths() {
  awk '
    /uses: \.\/\.github\/actions\/changed-paths$/ { in_step = 1 }
    in_step && /^ *paths: \|$/ { match($0, /^ */); key = RLENGTH; in_block = 1; next }
    in_block {
      match($0, /^ */)
      if ($0 !~ /^ *$/ && RLENGTH <= key) exit
      sub(/^ +/, ""); if ($0 != "") print
    }
  ' "$1"
}

# go-race.yml must pass exactly RACE_PATHS, so the cases above cover the
# list the workflow uses.
test_race_workflow_uses_the_list() {
  local workflow="$SCRIPT_DIR/../../.github/workflows/go-race.yml" list
  list="$(workflow_paths "$workflow")"
  [[ -n "$list" ]] || fail "no paths block found in $workflow"
  if [[ "$list" != "$RACE_PATHS" ]]; then
    fail "go-race.yml paths differ from RACE_PATHS: $list"
  fi
  # Counter-check: a changed entry in the workflow is noticed.
  local changed_workflow="$TEST_ROOT/go-race.yml"
  sed 's|^\( *\)scripts/test_db\.sh$|\1scripts/test_db2.sh|' "$workflow" > "$changed_workflow"
  if cmp -s "$workflow" "$changed_workflow"; then
    fail "counter-check: sed did not change the workflow"
  fi
  [[ "$(workflow_paths "$changed_workflow")" != "$RACE_PATHS" ]] \
    || fail "counter-check: the changed list still compares equal"
}

# job_section prints the lines of one job of a workflow, from "  <job>:" up
# to the next job.
job_section() {
  awk -v job="$2" '
    $0 == "  " job ":" { in_job = 1; print; next }
    in_job && /^  [^ #][^ ]*:$/ { exit }
    in_job { print }
  ' "$1"
}

# Each image job of images.yml must pass exactly its list, so the case
# below covers the lists the workflow uses.
test_images_workflow_uses_the_lists() {
  local workflow="$SCRIPT_DIR/../../.github/workflows/images.yml" job want list
  for job in api-image frontend-image ml-image; do
    case "$job" in
      api-image) want="$IMAGES_API_PATHS" ;;
      frontend-image) want="$IMAGES_FRONTEND_PATHS" ;;
      ml-image) want="$IMAGES_ML_PATHS" ;;
    esac
    list="$(workflow_paths <(job_section "$workflow" "$job"))"
    [[ -n "$list" ]] || fail "no paths block found for $job in $workflow"
    if [[ "$list" != "$want" ]]; then
      fail "images.yml $job paths differ from the test list: $list"
    fi
  done
  # Counter-check: a changed entry in one job is noticed in that job only.
  local changed_workflow="$TEST_ROOT/images.yml"
  sed 's|^\( *\)services/ml/\*\*$|\1services/mlx/**|' "$workflow" > "$changed_workflow"
  if cmp -s "$workflow" "$changed_workflow"; then
    fail "counter-check: sed did not change the workflow"
  fi
  [[ "$(workflow_paths <(job_section "$changed_workflow" ml-image))" != "$IMAGES_ML_PATHS" ]] \
    || fail "counter-check: the changed ml list still compares equal"
  [[ "$(workflow_paths <(job_section "$changed_workflow" api-image))" == "$IMAGES_API_PATHS" ]] \
    || fail "counter-check: the api list changed with the ml list"
}

# images_case merges a pull request that changes one file into main and
# checks the decision of each image job against HEAD^1, as on a pull
# request. Arguments: path, then the expected api, frontend and ml result.
images_case() {
  local src="$1" path="$2" want_api="$3" want_frontend="$4" want_ml="$5"
  git -C "$src" switch -q -c "pr-$RANDOM$RANDOM" main
  commit_change "$src" "$path" > /dev/null
  git -C "$src" switch -q main
  # Main moves on in the image inputs, which must not count for the PR.
  commit_change "$src" services/ml/main-side.py > /dev/null
  commit_change "$src" frontend/main-side.ts > /dev/null
  git -C "$src" merge -q --no-ff -m "merge $path" "@{-1}"
  run_cp "$src" INPUT_BASE="HEAD^1" INPUT_REQUIRE_MERGE_HEAD="true" INPUT_PATHS="$IMAGES_API_PATHS"
  expect "$want_api" "api image, $path"
  run_cp "$src" INPUT_BASE="HEAD^1" INPUT_REQUIRE_MERGE_HEAD="true" INPUT_PATHS="$IMAGES_FRONTEND_PATHS"
  expect "$want_frontend" "frontend image, $path"
  run_cp "$src" INPUT_BASE="HEAD^1" INPUT_REQUIRE_MERGE_HEAD="true" INPUT_PATHS="$IMAGES_ML_PATHS"
  expect "$want_ml" "ml image, $path"
}

test_images_build_only_on_their_inputs() {
  local src
  src="$(new_origin)"
  write_file "$src" .dockerignore "ignore"
  write_file "$src" frontend/src/app.ts "app"
  write_file "$src" services/ml/app.py "ml"
  write_file "$src" .github/workflows/images.yml "images"
  write_file "$src" .github/actions/changed-paths/action.yml "action"
  git -C "$src" add -A
  git -C "$src" commit -q -m "add image inputs"
  #           path                                        api   front ml
  images_case "$src" frontend/src/app.ts                  true  true  false
  images_case "$src" frontend/Dockerfile                  true  true  false
  images_case "$src" scripts/legal/verify_web.py        true  true  false
  images_case "$src" .github/licenses/allowed.txt        true  true  false
  images_case "$src" LICENSE                             true  true  false
  images_case "$src" frontend/.dockerignore               true  true  false
  images_case "$src" services/api/main.go                 true  false false
  images_case "$src" services/api/Dockerfile              true  false false
  images_case "$src" .dockerignore                        true  false false
  images_case "$src" docker-compose.yml                 true  false true
  images_case "$src" services/ml/app.py                   false false true
  images_case "$src" services/ml/requirements.txt         false false true
  images_case "$src" .github/workflows/images.yml         true  true  true
  images_case "$src" .github/actions/changed-paths/action.yml true true true
  # Counter-checks: neighbours of the inputs build nothing.
  images_case "$src" docs/guide.md                        false false false
  images_case "$src" frontend-old/app.ts                  false false false
  images_case "$src" services/mlx/app.py                  false false false
  images_case "$src" services/ml.md                       false false false
  images_case "$src" .dockerignore.bak                    false false false
  images_case "$src" .github/workflows/tests.yml          false false false
  images_case "$src" scripts/other.sh                     false false false
}

run_test test_race_workflow_uses_the_list
run_test test_every_listed_path_counts
run_test test_renames_count_on_both_sides
run_test test_force_push_runs
run_test test_missing_base_runs
run_test test_failed_fetch_runs
run_test test_api_failure_runs
run_test test_displaced_run_uses_last_success
run_test test_invalid_input_runs
run_test test_require_merge_head
run_test test_images_workflow_uses_the_lists
run_test test_images_build_only_on_their_inputs
echo "All changed-paths tests passed."
