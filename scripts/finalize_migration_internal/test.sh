#!/usr/bin/env bash
# Smoke tests for scripts/finalize-migration.sh. Each test creates a temporary
# Git repository so branch/base diff behavior is exercised with real git state.
set -euo pipefail

# Git can export repository paths to child processes during a rebase.
# Fixture commands must always discover their own repository via git -C.
repo_vars="$(git rev-parse --local-env-vars)"
while IFS= read -r var; do
  unset "$var"
done <<< "$repo_vars"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
SCRIPT_UNDER_TEST="${SCRIPT_UNDER_TEST:-$SCRIPT_DIR/../finalize-migration.sh}"
TEST_ROOT="$(mktemp -d)"
trap 'rm -rf -- "$TEST_ROOT"' EXIT

run_test() {
  echo "=== $1 ==="
  "$1"
  echo "  PASS: $1"
}

fail() {
  echo "  FAIL: $*" >&2
  return 1
}

assert_file() {
  [[ -f "$1" ]] || fail "missing file: $1"
}

assert_no_file() {
  [[ ! -e "$1" ]] || fail "unexpected file remains: $1"
}

assert_contains() {
  local file="$1"
  local needle="$2"
  grep -Fq "$needle" "$file" || fail "$file does not contain $needle"
}

new_repo() {
  local repo
  repo="$(mktemp -d "$TEST_ROOT/repo.XXXXXXXX")"
  git -C "$repo" init -q -b main
  git -C "$repo" config user.email "test@example.invalid"
  git -C "$repo" config user.name "Test User"
  mkdir -p "$repo/services/api/internal/migrate/migrations"
  add_migration "$repo" "000360" "base"
  if [[ $# -eq 2 ]]; then
    add_migration "$repo" "$1" "$2"
  fi
  git -C "$repo" add .
  git -C "$repo" commit -q -m "base migrations"
  git -C "$repo" switch -q -c feature
  printf '%s\n' "$repo"
}

add_migration() {
  local repo="$1"
  local num="$2"
  local topic="$3"
  local dir="$repo/services/api/internal/migrate/migrations"
  printf -- '-- up %s_%s\n' "$num" "$topic" > "$dir/${num}_${topic}.up.sql"
  printf -- '-- down %s_%s\n' "$num" "$topic" > "$dir/${num}_${topic}.down.sql"
}

add_migration_test() {
  local repo="$1"
  local num="$2"
  local topic="$3"
  local dir="$repo/services/api/internal/migrate/migrations"
  printf 'package migrations_test\n\nconst migrationRef = "%s_%s"\n' "$num" "$topic" \
    > "$dir/migration_${num}_${topic}_test.go"
}

finalize() {
  local repo="$1"
  shift
  REPO_ROOT="$repo" BASE_REF=main "$SCRIPT_UNDER_TEST" "$@"
}

test_check_fails_for_unfinalized_branch_migration() {
  local repo out code
  repo="$(new_repo)"
  add_migration "$repo" "900001" "alpha"
  git -C "$repo" add .
  git -C "$repo" commit -q -m "add provisional migration"

  set +e
  out="$(finalize "$repo" --check 2>&1)"
  code=$?
  set -e

  [[ "$code" -ne 0 ]] || fail "--check succeeded despite unfinalized migration"
  [[ "$out" == *"finalization required"* ]] || fail "missing finalization-required message: $out"
}

test_check_fails_for_uncommitted_branch_migration() {
  local repo out code
  repo="$(new_repo)"
  add_migration "$repo" "900001" "alpha"

  set +e
  out="$(finalize "$repo" --check 2>&1)"
  code=$?
  set -e

  [[ "$code" -ne 0 ]] || fail "--check succeeded despite uncommitted provisional migration"
  [[ "$out" == *"finalization required"* ]] || fail "missing finalization-required message: $out"
  [[ "$out" == *"900001_alpha -> 000361_alpha"* ]] || fail "missing uncommitted migration plan: $out"
}

test_finalize_uncommitted_branch_migration_and_references() {
  local repo dir
  repo="$(new_repo)"
  dir="$repo/services/api/internal/migrate/migrations"
  add_migration "$repo" "900001" "alpha"
  add_migration_test "$repo" "900001" "alpha"
  printf '900001_alpha\n' > "$repo/notes.md"

  finalize "$repo" >/dev/null

  assert_file "$dir/000361_alpha.up.sql"
  assert_file "$dir/000361_alpha.down.sql"
  assert_file "$dir/migration_000361_alpha_test.go"
  assert_no_file "$dir/900001_alpha.up.sql"
  assert_no_file "$dir/migration_900001_alpha_test.go"
  assert_contains "$repo/notes.md" "000361_alpha"
}

test_finalize_patches_staged_branch_references() {
  local repo dir
  repo="$(new_repo)"
  dir="$repo/services/api/internal/migrate/migrations"
  add_migration "$repo" "900001" "alpha"
  printf '900001_alpha\n' > "$repo/notes.md"
  git -C "$repo" add "$repo/notes.md"

  finalize "$repo" >/dev/null

  assert_file "$dir/000361_alpha.up.sql"
  assert_no_file "$dir/900001_alpha.up.sql"
  assert_contains "$repo/notes.md" "000361_alpha"
}

test_finalize_concrete_branch_numbers_and_references() {
  local repo dir
  repo="$(new_repo)"
  dir="$repo/services/api/internal/migrate/migrations"
  add_migration "$repo" "900001" "alpha"
  add_migration "$repo" "900002" "beta"
  add_migration_test "$repo" "900001" "alpha"
  printf '900001_alpha\n900002_beta\n' > "$repo/notes.md"
  git -C "$repo" add .
  git -C "$repo" commit -q -m "add provisional migrations"

  finalize "$repo" >/dev/null

  assert_file "$dir/000361_alpha.up.sql"
  assert_file "$dir/000361_alpha.down.sql"
  assert_file "$dir/000362_beta.up.sql"
  assert_file "$dir/000362_beta.down.sql"
  assert_file "$dir/migration_000361_alpha_test.go"
  assert_no_file "$dir/900001_alpha.up.sql"
  assert_no_file "$dir/migration_900001_alpha_test.go"
  assert_contains "$repo/notes.md" "000361_alpha"
  assert_contains "$repo/notes.md" "000362_beta"
  assert_contains "$dir/migration_000361_alpha_test.go" "000361_alpha"
}

test_refinalizes_colliding_branch_number_after_base_advances() {
  local repo dir
  repo="$(new_repo)"
  dir="$repo/services/api/internal/migrate/migrations"
  add_migration "$repo" "000361" "alpha"
  git -C "$repo" add .
  git -C "$repo" commit -q -m "add finalized migration"
  git -C "$repo" switch -q main
  add_migration "$repo" "000361" "other"
  git -C "$repo" add .
  git -C "$repo" commit -q -m "advance base"
  git -C "$repo" switch -q feature

  finalize "$repo" >/dev/null

  assert_file "$dir/000362_alpha.up.sql"
  assert_file "$dir/000362_alpha.down.sql"
  assert_no_file "$dir/000361_alpha.up.sql"
}

test_check_rejects_renamed_base_migration() {
  local repo out code
  repo="$(new_repo)"
  git -C "$repo" mv services/api/internal/migrate/migrations/000360_base.up.sql \
    services/api/internal/migrate/migrations/000361_alpha.up.sql
  git -C "$repo" mv services/api/internal/migrate/migrations/000360_base.down.sql \
    services/api/internal/migrate/migrations/000361_alpha.down.sql

  set +e
  out="$(finalize "$repo" --check 2>&1)"
  code=$?
  set -e

  [[ "$code" -ne 0 ]] || fail "--check accepted renamed base migrations"
  [[ "$out" == *"existing migration SQL changed in branch"* ]] || fail "missing base-rename error: $out"
}

test_descriptive_rename_requires_an_unchanged_pair() {
  local repo dir old new out
  repo="$(new_repo 000265 fix_e0e0e0e0_ccr)"
  dir="$repo/services/api/internal/migrate/migrations"
  old="$dir/000265_fix_e0e0e0e0_ccr"
  new="$dir/000265_correct_ccr_dive_subtype"
  git -C "$repo" mv "$old.up.sql" "$new.up.sql"
  if out="$(finalize "$repo" --check 2>&1)"; then
    fail "accepted an incomplete rename"
  fi
  [[ "$out" == *"existing migration SQL changed"* ]] || fail "missing incomplete rename error: $out"
  git -C "$repo" mv "$old.down.sql" "$new.down.sql"
  finalize "$repo" --check >/dev/null
  printf '\n' >> "$new.down.sql"
  git -C "$repo" add "$new.down.sql"
  git -C "$repo" show "main:services/api/internal/migrate/migrations/000265_fix_e0e0e0e0_ccr.down.sql" > "$new.down.sql"
  if out="$(finalize "$repo" --check 2>&1)"; then
    fail "accepted a staged SQL edit hidden by the worktree"
  fi
  [[ "$out" == *"existing migration SQL changed"* ]] || fail "missing staged edit error: $out"
  git -C "$repo" commit -q -m "change the staged SQL"
  git -C "$repo" add "$new.down.sql"
  if out="$(finalize "$repo" --check 2>&1)"; then
    fail "accepted a committed SQL edit hidden by the index"
  fi
  [[ "$out" == *"existing migration SQL changed"* ]] || fail "missing committed edit error: $out"
  git -C "$repo" commit -q -m "describe the dive subtype correction"
  finalize "$repo" --check >/dev/null

  REPO_ROOT="$repo" BASE_REF="$(git -C "$repo" rev-parse main)" "$SCRIPT_UNDER_TEST" --check >/dev/null
  printf '\n' >> "$new.down.sql"
  if out="$(finalize "$repo" --check 2>&1)"; then
    fail "accepted a SQL edit during a rename"
  fi
  [[ "$out" == *"existing migration SQL changed"* ]] || fail "missing SQL change error: $out"
  if out="$(REPO_ROOT="$repo" BASE_REF=HEAD "$SCRIPT_UNDER_TEST" --check 2>&1)"; then
    fail "accepted an edit after the renamed pair reached the base"
  fi
  [[ "$out" == *"existing migration SQL changed"* ]] || fail "missing base edit error: $out"
}

test_rejects_other_same_number_renames() {
  local repo dir suffix out
  repo="$(new_repo 000265 fix_e0e0e0e0_ccr)"
  dir="$repo/services/api/internal/migrate/migrations"
  for suffix in up down; do
    git -C "$repo" mv "$dir/000265_fix_e0e0e0e0_ccr.$suffix.sql" "$dir/000265_other.$suffix.sql"
  done
  if out="$(finalize "$repo" --check 2>&1)"; then
    fail "accepted an unrelated rename with unchanged SQL"
  fi
  [[ "$out" == *"existing migration SQL changed"* ]] || fail "missing unrelated rename error: $out"
}

test_rejects_work_labels_before_numbering() {
  local repo topic out number=361
  local topics=(phase6c_surfaces stream_phase4b taxonomy_plan_t rules_wave4_schema
                data_SPRINT_3 sprint3_updates import_task12 task_2a_backfill)
  repo="$(new_repo)"
  for topic in "${topics[@]}"; do
    add_migration "$repo" "$(printf '%06d' "$number")" "$topic"
    ((number += 1))
  done
  if out="$(finalize "$repo" --check 2>&1)"; then
    fail "accepted work labels on finalized migrations"
  fi
  for topic in "${topics[@]}"; do
    [[ "$out" == *"_$topic (use a description"* ]] || fail "missing diagnostic for $topic: $out"
  done

  repo="$(new_repo)"
  add_migration "$repo" "900001" "rules_wave4_schema"
  if out="$(finalize "$repo" 2>&1)"; then
    fail "renumbered a migration with a work label"
  fi
  [[ "$out" == *"work label in migration name"* ]] || fail "missing label error: $out"
  assert_file "$repo/services/api/internal/migrate/migrations/900001_rules_wave4_schema.up.sql"
}

test_rejects_malformed_sql_names() {
  local repo out name
  repo="$(new_repo)"
  add_migration "$repo" "000361" "phase6c_add-tags"
  add_migration "$repo" "000362" "_phase6c_labels"
  if out="$(finalize "$repo" --check 2>&1)"; then
    fail "ignored malformed migration names"
  fi
  for name in 000361_phase6c_add-tags 000362__phase6c_labels; do
    [[ "$out" == *"invalid migration filename: $name.up.sql"* ]] || fail "missing up error for $name: $out"
    [[ "$out" == *"invalid migration filename: $name.down.sql"* ]] || fail "missing down error for $name: $out"
  done
}

test_accepts_domain_terms_in_migration_names() {
  local repo
  repo="$(new_repo)"
  add_migration "$repo" "000361" "osm_passes_and_job_phase"
  add_migration "$repo" "000362" "reset_stage2_module_flags"
  add_migration "$repo" "000363" "task_schedules"
  add_migration "$repo" "000364" "training_plan_targets"
  add_migration "$repo" "000365" "sprint_5s_power"
  add_migration "$repo" "000366" "sprint_30s_best_efforts"
  finalize "$repo" --check >/dev/null
}

test_same_number_without_order_prefix_fails() {
  local repo out code
  repo="$(new_repo)"
  add_migration "$repo" "900001" "alpha"
  add_migration "$repo" "900001" "beta"
  git -C "$repo" add .
  git -C "$repo" commit -q -m "add ambiguous provisional migrations"

  set +e
  out="$(finalize "$repo" 2>&1)"
  code=$?
  set -e

  [[ "$code" -ne 0 ]] || fail "ambiguous same-number migrations were accepted"
  [[ "$out" == *"same provisional number"* ]] || fail "missing duplicate-number error: $out"
}

test_same_number_with_order_prefix_fails() {
  local repo out code
  repo="$(new_repo)"
  add_migration "$repo" "900001" "02_beta"
  add_migration "$repo" "900001" "01_alpha"
  git -C "$repo" add .
  git -C "$repo" commit -q -m "add ordered provisional migrations"

  set +e
  out="$(finalize "$repo" 2>&1)"
  code=$?
  set -e

  [[ "$code" -ne 0 ]] || fail "same-number ordered migrations were accepted"
  [[ "$out" == *"same provisional number"* ]] || fail "missing duplicate-number error: $out"
}

test_rejects_provisional_base_migration_number() {
  local repo out code
  repo="$(mktemp -d "$TEST_ROOT/repo.XXXXXXXX")"
  git -C "$repo" init -q -b main
  git -C "$repo" config user.email "test@example.invalid"
  git -C "$repo" config user.name "Test User"
  mkdir -p "$repo/services/api/internal/migrate/migrations"
  add_migration "$repo" "900001" "provisional_base"
  git -C "$repo" add .
  git -C "$repo" commit -q -m "base with accidental provisional migration"
  git -C "$repo" switch -q -c feature
  add_migration "$repo" "900002" "alpha"
  git -C "$repo" add .
  git -C "$repo" commit -q -m "add branch migration"

  set +e
  out="$(finalize "$repo" 2>&1)"
  code=$?
  set -e

  [[ "$code" -ne 0 ]] || fail "provisional base migration number was accepted"
  [[ "$out" == *"contains provisional migration number"* ]] || fail "missing provisional-base error: $out"
}

test_placeholder_000999_still_finalizes() {
  local repo dir
  repo="$(new_repo)"
  dir="$repo/services/api/internal/migrate/migrations"
  add_migration "$repo" "000999" "alpha"
  git -C "$repo" add .
  git -C "$repo" commit -q -m "add legacy placeholder migration"

  finalize "$repo" >/dev/null

  assert_file "$dir/000361_alpha.up.sql"
  assert_no_file "$dir/000999_alpha.up.sql"
}

test_check_passes_after_finalize_commit() {
  local repo
  repo="$(new_repo)"
  add_migration "$repo" "900001" "alpha"
  git -C "$repo" add .
  git -C "$repo" commit -q -m "add provisional migration"

  finalize "$repo" >/dev/null
  git -C "$repo" add .
  git -C "$repo" commit -q -m "finalize migration"
  finalize "$repo" --check >/dev/null
}

run_test test_check_fails_for_unfinalized_branch_migration
run_test test_check_fails_for_uncommitted_branch_migration
run_test test_finalize_uncommitted_branch_migration_and_references
run_test test_finalize_patches_staged_branch_references
run_test test_finalize_concrete_branch_numbers_and_references
run_test test_refinalizes_colliding_branch_number_after_base_advances
run_test test_check_rejects_renamed_base_migration
run_test test_descriptive_rename_requires_an_unchanged_pair
run_test test_rejects_other_same_number_renames
run_test test_rejects_work_labels_before_numbering
run_test test_rejects_malformed_sql_names
run_test test_accepts_domain_terms_in_migration_names
run_test test_same_number_without_order_prefix_fails
run_test test_same_number_with_order_prefix_fails
run_test test_rejects_provisional_base_migration_number
run_test test_placeholder_000999_still_finalizes
run_test test_check_passes_after_finalize_commit

echo
echo "=== all finalize-migration tests passed ==="
