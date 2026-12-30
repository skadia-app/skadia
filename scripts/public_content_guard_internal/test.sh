#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
HOOK="${SKADIA_PUBLIC_CONTENT_GUARD:-$REPO_ROOT/.githooks/public-content-guard}"

# Hermetic run: the hook runs outside any repository without user or system
# git configuration, and a kit hook runs from a copy of its kit without the
# ignored local files. Local private lists and settings of the calling
# machine never take part, so the result is the same everywhere.
unset SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS SKADIA_COMMIT_MSG_PRIVATE_PATTERNS \
    SKADIA_HOOK_NO_LOCAL_CONFIG SKADIA_ALLOW_PRIVATE_PATH_ADDS \
    GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE GIT_OBJECT_DIRECTORY \
    GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG_PARAMETERS GIT_CONFIG_COUNT
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
HERMETIC_DIR="$(mktemp -d)"
trap 'rm -rf "$HERMETIC_DIR"' EXIT
export GIT_CEILING_DIRECTORIES="$HERMETIC_DIR"
HOOK_DIR="$(dirname "$HOOK")"
if [ -f "$HOOK_DIR/guard-scan" ]; then
    mkdir "$HERMETIC_DIR/kit"
    for f in "$HOOK_DIR"/*; do
        [ -f "$f" ] && [ ! -L "$f" ] || continue
        case "${f##*/}" in *.local.*) continue ;; esac
        cp -p "$f" "$HERMETIC_DIR/kit/"
    done
    HOOK="$HERMETIC_DIR/kit/${HOOK##*/}"
fi
mkdir "$HERMETIC_DIR/work"
cd "$HERMETIC_DIR/work"

LAST_STATUS=0
LAST_OUTPUT=""

fail() {
    echo "FAIL: $*" >&2
    exit 1
}

run_guard() {
    local diff_text="$1"
    local patterns_file="${2:-}"
    local diff_file
    diff_file="$(mktemp)"
    printf '%s\n' "$diff_text" > "$diff_file"
    set +e
    if [ -n "$patterns_file" ]; then
        LAST_OUTPUT="$(SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS="$patterns_file" "$HOOK" --diff-file "$diff_file" 2>&1)"
    else
        LAST_OUTPUT="$("$HOOK" --diff-file "$diff_file" 2>&1)"
    fi
    LAST_STATUS=$?
    set -e
    rm -f "$diff_file"
}

assert_passes() {
    local diff_text="$1"
    run_guard "$diff_text"
    if [ "$LAST_STATUS" -ne 0 ]; then
        fail "expected diff to pass:
$LAST_OUTPUT"
    fi
}

assert_blocks_with() {
    local diff_text="$1"
    local needle="$2"
    local patterns_file="${3:-}"
    run_guard "$diff_text" "$patterns_file"
    if [ "$LAST_STATUS" -ne 1 ]; then
        fail "expected exit 1 for '$needle', got $LAST_STATUS for: ${diff_text%%$'\n'*}
$LAST_OUTPUT"
    fi
    case "$LAST_OUTPUT" in
        *"$needle"*) ;;
        *)
            fail "expected output to contain '$needle':
$LAST_OUTPUT"
            ;;
    esac
}

assert_pattern_error() {
    local diff_text="$1" needle="$2" file="$3"
    run_guard "$diff_text" "$file"
    if [[ "$LAST_STATUS" != 2 || "$LAST_OUTPUT" != *"$needle$file"* ]]; then
        fail "expected exit 2 with '$needle$file', got $LAST_STATUS for: ${diff_text%%$'\n'*}
$LAST_OUTPUT"
    fi
}

public_changelog_diff='diff --git a/CHANGELOG.md b/CHANGELOG.md
--- a/CHANGELOG.md
+++ b/CHANGELOG.md
@@ -1,1 +1,2 @@
+- Fixed route around 48.0000, 11.0000.'

public_degree_coordinate_diff=$'diff --git a/CHANGELOG.md b/CHANGELOG.md\n--- a/CHANGELOG.md\n+++ b/CHANGELOG.md\n@@ -1,1 +1,2 @@\n+- Fixed route around 48.0000\302\260 N, 11.0000\302\260 E.'

public_latlon_coordinate_diff='diff --git a/CHANGELOG.md b/CHANGELOG.md
--- a/CHANGELOG.md
+++ b/CHANGELOG.md
@@ -1,1 +1,2 @@
+Fixed route around lat=48.0000 lon=11.0000.'

test_coordinate_diff='diff --git a/services/api/internal/routing/distance_test.go b/services/api/internal/routing/distance_test.go
--- a/services/api/internal/routing/distance_test.go
+++ b/services/api/internal/routing/distance_test.go
@@ -1,1 +1,2 @@
+const syntheticPoint = "48.0000, 11.0000"'

source_coordinate_diff='diff --git a/services/api/internal/routing/example.go b/services/api/internal/routing/example.go
--- a/services/api/internal/routing/example.go
+++ b/services/api/internal/routing/example.go
@@ -1,1 +1,2 @@
+const realPoint = "48.0000, 11.0000"'

host_path_diff='diff --git a/services/api/internal/example.go b/services/api/internal/example.go
--- a/services/api/internal/example.go
+++ b/services/api/internal/example.go
@@ -1,1 +1,2 @@
+const localPath = "/home/example-user/Skadia/private.fit"'

container_home_path_diff='diff --git a/docker-compose.yml b/docker-compose.yml
--- a/docker-compose.yml
+++ b/docker-compose.yml
@@ -1,1 +1,2 @@
+      - ${SKADIA_DATA_ROOT:-./data}/postgres:/home/postgres/pgdata${SKADIA_VOLUME_OPTS_RW_PRIVATE:-:Z}'

mixed_host_and_container_home_path_diff='diff --git a/docker-compose.yml b/docker-compose.yml
--- a/docker-compose.yml
+++ b/docker-compose.yml
@@ -1,1 +1,2 @@
+      - /var/home/example/Skadia/data/postgres:/home/postgres/pgdata'

public_filename_diff='diff --git a/docs/documentation/user/features/import.md b/docs/documentation/user/features/import.md
--- a/docs/documentation/user/features/import.md
+++ b/docs/documentation/user/features/import.md
@@ -1,1 +1,2 @@
+Do not mention morning-run.gpx in public examples.'

public_synthetic_filename_diff='diff --git a/docs/documentation/user/features/import.md b/docs/documentation/user/features/import.md
--- a/docs/documentation/user/features/import.md
+++ b/docs/documentation/user/features/import.md
@@ -1,1 +1,2 @@
+Use synthetic-activity.gpx in public examples.'

source_filename_diff='diff --git a/services/api/internal/imports/example.go b/services/api/internal/imports/example.go
--- a/services/api/internal/imports/example.go
+++ b/services/api/internal/imports/example.go
@@ -1,1 +1,2 @@
+const sample = "morning-run.gpx"'

wf_phase="$(printf 'pha%s' se)"
wf_review="$(printf 'criti%s' c)"
dir_plan="docs/$(printf 'pla%s' ns)"
agent_vendor="$(printf 'Open%s' AI)"
agent_name="$(printf 'Co%s' dex)"
model_name="$(printf 'GPT-%s' '5.5')"
legacy_path="${dir_plan}/example.md"

public_workflow_diff="diff --git a/CHANGELOG.md b/CHANGELOG.md
--- a/CHANGELOG.md
+++ b/CHANGELOG.md
@@ -1,1 +1,2 @@
+Fixed ${wf_phase} 1 task 2 from cleanup plan."

public_docs_workflow_diff="diff --git a/docs/00_OVERVIEW.md b/docs/00_OVERVIEW.md
--- a/docs/00_OVERVIEW.md
+++ b/docs/00_OVERVIEW.md
@@ -1,1 +1,2 @@
+Fixed ${wf_review} findings from ${wf_phase} 2."

public_internal_path_diff='diff --git a/CHANGELOG.md b/CHANGELOG.md
--- a/CHANGELOG.md
+++ b/CHANGELOG.md
@@ -1,1 +1,2 @@
+Moved cleanup notes under .private/.'

public_backtick_internal_path_diff="diff --git a/CHANGELOG.md b/CHANGELOG.md
--- a/CHANGELOG.md
+++ b/CHANGELOG.md
@@ -1,1 +1,2 @@
+Moved cleanup notes from \`${dir_plan}/import.md\`."

public_agent_diff="diff --git a/CHANGELOG.md b/CHANGELOG.md
--- a/CHANGELOG.md
+++ b/CHANGELOG.md
@@ -1,1 +1,2 @@
+Synced ${agent_vendor} ${agent_name} ${model_name} notes."

public_doc_provenance_metadata_diff='diff --git a/docs/documentation/user/how-to/example.md b/docs/documentation/user/how-to/example.md
--- a/docs/documentation/user/how-to/example.md
+++ b/docs/documentation/user/how-to/example.md
@@ -1,1 +1,2 @@
+*Last updated: 2026-05-14 (GPT-5.5)*'

public_doc_created_provenance_metadata_diff='diff --git a/docs/documentation/user/how-to/example.md b/docs/documentation/user/how-to/example.md
--- a/docs/documentation/user/how-to/example.md
+++ b/docs/documentation/user/how-to/example.md
@@ -1,1 +1,2 @@
+*Created: 2026-04-12 (Any Provider Model 123.4)*'

public_doc_wrong_metadata_agent_diff='diff --git a/docs/documentation/user/how-to/example.md b/docs/documentation/user/how-to/example.md
--- a/docs/documentation/user/how-to/example.md
+++ b/docs/documentation/user/how-to/example.md
@@ -1,1 +1,2 @@
+*Reviewed: 2026-05-14 (GPT-5.5)*'

public_doc_body_agent_diff='diff --git a/docs/documentation/user/how-to/example.md b/docs/documentation/user/how-to/example.md
--- a/docs/documentation/user/how-to/example.md
+++ b/docs/documentation/user/how-to/example.md
@@ -1,1 +1,2 @@
+This page was revised with GPT-5.5.'

public_tag_diff='diff --git a/docs/documentation/user/features/import.md b/docs/documentation/user/features/import.md
--- a/docs/documentation/user/features/import.md
+++ b/docs/documentation/user/features/import.md
@@ -1,1 +1,2 @@
+Do not expose #home in public examples.'

public_parenthesized_tag_diff='diff --git a/docs/documentation/user/features/import.md b/docs/documentation/user/features/import.md
--- a/docs/documentation/user/features/import.md
+++ b/docs/documentation/user/features/import.md
@@ -1,1 +1,2 @@
+Do not expose (#home) in public examples.'

public_backtick_tag_diff='diff --git a/docs/documentation/user/features/import.md b/docs/documentation/user/features/import.md
--- a/docs/documentation/user/features/import.md
+++ b/docs/documentation/user/features/import.md
@@ -1,1 +1,2 @@
+Do not expose `#home` in public examples.'

public_markdown_anchor_diff='diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -1,1 +1,2 @@
+[Features](#features) | [Quick Start](#quick-start)'

public_markdown_anchor_trailing_tag_diff='diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -1,1 +1,2 @@
+[Features](#features) and #home'

public_markdown_anchor_label_tag_diff='diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -1,1 +1,2 @@
+[#home](#features)'

public_third_party_inspired_diff='diff --git a/docs/documentation/dev/subsystems/routing.md b/docs/documentation/dev/subsystems/routing.md
--- a/docs/documentation/dev/subsystems/routing.md
+++ b/docs/documentation/dev/subsystems/routing.md
@@ -1,1 +1,2 @@
+This routing model is inspired by ExternalRouter.'

public_third_party_standard_diff='diff --git a/docs/documentation/dev/subsystems/pmc.md b/docs/documentation/dev/subsystems/pmc.md
--- a/docs/documentation/dev/subsystems/pmc.md
+++ b/docs/documentation/dev/subsystems/pmc.md
@@ -1,1 +1,2 @@
+Zeros are included per ExamplePlatform standard.'

public_protocol_compatible_diff='diff --git a/docs/documentation/user/how-to/storage.md b/docs/documentation/user/how-to/storage.md
--- a/docs/documentation/user/how-to/storage.md
+++ b/docs/documentation/user/how-to/storage.md
@@ -1,1 +1,2 @@
+Use an S3-compatible object store.'

npm_registry_lockfile_diff='diff --git a/frontend/package-lock.json b/frontend/package-lock.json
--- a/frontend/package-lock.json
+++ b/frontend/package-lock.json
@@ -1,1 +1,2 @@
+      "resolved": "https://registry.npmjs.org/vite/-/vite-7.3.8.tgz",'

npm_registry_inventory_diff=$'diff --git a/legal/dependency-inventory/npm-frontend.tsv b/legal/dependency-inventory/npm-frontend.tsv\n--- a/legal/dependency-inventory/npm-frontend.tsv\n+++ b/legal/dependency-inventory/npm-frontend.tsv\n@@ -1,1 +1,2 @@\n+@adobe/css-tools\t4.5.0\tMIT\tpackage-lock\tnode_modules/@adobe/css-tools\thttps://registry.npmjs.org/@adobe/css-tools/-/css-tools-4.5.0.tgz'

npm_registry_lockfile_trailing_sensitive_diff='diff --git a/frontend/package-lock.json b/frontend/package-lock.json
--- a/frontend/package-lock.json
+++ b/frontend/package-lock.json
@@ -1,1 +1,2 @@
+      "resolved": "https://registry.npmjs.org/a/-/a-1.0.0.tgz,real_ride.fit",'

npm_registry_readme_diff='diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -1,1 +1,2 @@
+See https://registry.npmjs.org/vite/-/vite-7.3.8.tgz for details.'

workflow_release_download_diff='diff --git a/.github/workflows/pre-commit-guard.yml b/.github/workflows/pre-commit-guard.yml
--- a/.github/workflows/pre-commit-guard.yml
+++ b/.github/workflows/pre-commit-guard.yml
@@ -1,1 +1,2 @@
+          curl -sSfL -o "$ARCHIVE" "https://github.com/gitleaks/gitleaks/releases/download/${GITLEAKS_VERSION}/gitleaks_${NUM}_linux_x64.tar.gz"'

workflow_release_trailing_sensitive_diff='diff --git a/.github/workflows/pre-commit-guard.yml b/.github/workflows/pre-commit-guard.yml
--- a/.github/workflows/pre-commit-guard.yml
+++ b/.github/workflows/pre-commit-guard.yml
@@ -1,1 +1,2 @@
+          curl -sSfL "https://github.com/gitleaks/gitleaks/releases/download/v8.30.1/gitleaks_8.30.1_linux_x64.tar.gz" # real_ride.fit'

readme_release_download_diff='diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -1,1 +1,2 @@
+Download https://github.com/gitleaks/gitleaks/releases/download/v8.30.1/gitleaks_8.30.1_linux_x64.tar.gz'

agents_coordinate_diff='diff --git a/AGENTS.md b/AGENTS.md
--- a/AGENTS.md
+++ b/AGENTS.md
@@ -1,1 +1,2 @@
+Keep this coordinate out: 48.0000, 11.0000.'

subtree_agents_tag_diff='diff --git a/services/api/AGENTS.md b/services/api/AGENTS.md
--- a/services/api/AGENTS.md
+++ b/services/api/AGENTS.md
@@ -1,1 +1,2 @@
+Keep #home out of agent guidance.'

legacy_private_coordinate_diff="diff --git a/${legacy_path} b/${legacy_path}
--- a/${legacy_path}
+++ b/${legacy_path}
@@ -1,1 +1,2 @@
+Private planning note near 48.0000, 11.0000."

legacy_private_filename_diff="diff --git a/${legacy_path} b/${legacy_path}
--- a/${legacy_path}
+++ b/${legacy_path}
@@ -1,1 +1,2 @@
+Private planning note mentioning morning-run.gpx."

legacy_private_synthetic_filename_diff="diff --git a/${legacy_path} b/${legacy_path}
--- a/${legacy_path}
+++ b/${legacy_path}
@@ -1,1 +1,2 @@
+Private planning note mentioning synthetic-run.gpx."

legacy_review_coordinate_diff='diff --git a/docs/reviews/example.md b/docs/reviews/example.md
--- a/docs/reviews/example.md
+++ b/docs/reviews/example.md
@@ -1,1 +1,2 @@
+Private review note near 48.0000, 11.0000.'

private_patterns="$(mktemp)"
printf '%s\n' 'PrivatePlaceForContentGuardTest' > "$private_patterns"
local_private_diff='diff --git a/services/api/internal/example.go b/services/api/internal/example.go
--- a/services/api/internal/example.go
+++ b/services/api/internal/example.go
@@ -1,1 +1,2 @@
+const label = "PrivatePlaceForContentGuardTest"'

local_only_script_comment_diff='diff --git a/scripts/example.sh b/scripts/example.sh
--- a/scripts/example.sh
+++ b/scripts/example.sh
@@ -1,1 +1,2 @@
+#   .private/example in the local checkout'

local_only_go_string_diff='diff --git a/services/api/internal/example/example.go b/services/api/internal/example/example.go
--- a/services/api/internal/example/example.go
+++ b/services/api/internal/example/example.go
@@ -1,1 +1,2 @@
+	root := filepath.Join(base, ".private", "example")'

local_only_test_file_diff='diff --git a/services/api/internal/example/example_test.go b/services/api/internal/example/example_test.go
--- a/services/api/internal/example/example_test.go
+++ b/services/api/internal/example/example_test.go
@@ -1,1 +1,2 @@
+	// corpus lives under .private/example'

local_only_variants_diff='diff --git a/scripts/example.sh b/scripts/example.sh
--- a/scripts/example.sh
+++ b/scripts/example.sh
@@ -1,1 +1,2 @@
+root=C:\\work\\.PRIVATE\\example'

local_only_bare_dir_diff='diff --git a/scripts/example.sh b/scripts/example.sh
--- a/scripts/example.sh
+++ b/scripts/example.sh
@@ -1,1 +1,2 @@
+cd "$repo/.private"'

local_only_prettierignore_diff='diff --git a/.prettierignore b/.prettierignore
--- a/.prettierignore
+++ b/.prettierignore
@@ -1,1 +1,2 @@
+.private'

local_only_nested_dir_diff='diff --git a/scripts/example.sh b/scripts/example.sh
--- a/scripts/example.sh
+++ b/scripts/example.sh
@@ -1,1 +1,2 @@
+mkdir -p "$base/sub/.private-notes"'

local_only_gitignore_diff='diff --git a/.gitignore b/.gitignore
--- a/.gitignore
+++ b/.gitignore
@@ -1,1 +1,2 @@
+.private/'

local_only_unrelated_word_diff='diff --git a/services/api/internal/example/example.go b/services/api/internal/example/example.go
--- a/services/api/internal/example/example.go
+++ b/services/api/internal/example/example.go
@@ -1,1 +1,2 @@
+	key := cfg.privateKey + cfg.private_salt + opts?.private + f().private'

assert_blocks_with "$public_changelog_diff" "coordinate in public/private text"
assert_blocks_with "$public_degree_coordinate_diff" "coordinate in public/private text"
assert_blocks_with "$public_latlon_coordinate_diff" "coordinate in public/private text"
assert_passes "$test_coordinate_diff"
assert_blocks_with "$source_coordinate_diff" "coordinate in public/private text"
assert_blocks_with "$host_path_diff" "local/private detail"
assert_passes "$container_home_path_diff"
assert_blocks_with "$mixed_host_and_container_home_path_diff" "local/private detail"
assert_blocks_with "$public_filename_diff" "sensitive filename in public/private text"
assert_passes "$public_synthetic_filename_diff"
assert_blocks_with "$source_filename_diff" "sensitive filename in public/private text"
assert_blocks_with "$public_workflow_diff" "internal workflow wording in public text"
assert_blocks_with "$public_docs_workflow_diff" "internal workflow wording in public text"
assert_blocks_with "$public_internal_path_diff" "internal path in public text"
assert_blocks_with "$local_only_script_comment_diff" "ignored local path in tracked file"
assert_blocks_with "$local_only_go_string_diff" "ignored local path in tracked file"
assert_blocks_with "$local_only_test_file_diff" "ignored local path in tracked file"
assert_blocks_with "$local_only_variants_diff" "ignored local path in tracked file"
assert_blocks_with "$local_only_bare_dir_diff" "ignored local path in tracked file"
assert_passes "$local_only_prettierignore_diff"
assert_passes "$local_only_gitignore_diff"
assert_passes "$local_only_nested_dir_diff"
assert_passes "$local_only_unrelated_word_diff"
assert_blocks_with "$public_backtick_internal_path_diff" "internal path in public text"
assert_blocks_with "$public_agent_diff" "agent/model name in public text"
assert_passes "$public_doc_provenance_metadata_diff"
assert_passes "$public_doc_created_provenance_metadata_diff"
assert_blocks_with "$public_doc_wrong_metadata_agent_diff" "agent/model name in public text"
assert_blocks_with "$public_doc_body_agent_diff" "agent/model name in public text"
assert_blocks_with "$public_tag_diff" "private tag marker in public text"
assert_blocks_with "$public_parenthesized_tag_diff" "private tag marker in public text"
assert_blocks_with "$public_backtick_tag_diff" "private tag marker in public text"
assert_passes "$public_markdown_anchor_diff"
assert_blocks_with "$public_markdown_anchor_trailing_tag_diff" "private tag marker in public text"
assert_blocks_with "$public_markdown_anchor_label_tag_diff" "private tag marker in public text"
assert_blocks_with "$public_third_party_inspired_diff" "third-party platform framing in public text"
assert_blocks_with "$public_third_party_standard_diff" "third-party platform framing in public text"
assert_passes "$public_protocol_compatible_diff"
assert_passes "$npm_registry_lockfile_diff"
assert_passes "$npm_registry_inventory_diff"
assert_blocks_with "$npm_registry_lockfile_trailing_sensitive_diff" "sensitive filename in public/private text"
assert_blocks_with "$npm_registry_readme_diff" "sensitive filename in public/private text"
assert_passes "$workflow_release_download_diff"
assert_blocks_with "$workflow_release_trailing_sensitive_diff" "sensitive filename in public/private text"
assert_blocks_with "$readme_release_download_diff" "sensitive filename in public/private text"

allowed_template_activities_diff='diff --git a/services/api/internal/handler/activities.go b/services/api/internal/handler/activities.go
--- a/services/api/internal/handler/activities.go
+++ b/services/api/internal/handler/activities.go
@@ -1,1 +1,2 @@
+	filename := fmt.Sprintf("%s_multisport.fit", parent.StartedAt.Format("2006-01-02"))'

allowed_template_export_zip_diff='diff --git a/services/api/internal/handler/export_zip.go b/services/api/internal/handler/export_zip.go
--- a/services/api/internal/handler/export_zip.go
+++ b/services/api/internal/handler/export_zip.go
@@ -1,1 +1,2 @@
+	return streamBuf.Bytes(), fmt.Sprintf("activity-%s-%s.fit", date, activity.ID[:8]), nil'

allowed_template_komoot_client_diff='diff --git a/services/api/internal/komoot/client.go b/services/api/internal/komoot/client.go
--- a/services/api/internal/komoot/client.go
+++ b/services/api/internal/komoot/client.go
@@ -1,1 +1,2 @@
+	tourFIT = "/v007/tours/%d.fit"'

allowed_template_photo_service_diff='diff --git a/services/api/internal/importer/photo_service.go b/services/api/internal/importer/photo_service.go
--- a/services/api/internal/importer/photo_service.go
+++ b/services/api/internal/importer/photo_service.go
@@ -1,1 +1,2 @@
+	s3KeyThumb := fmt.Sprintf("activity-photos/%s/%s_thumb.jpg", userID, fileHash)'

disallowed_template_wrong_path_diff='diff --git a/services/api/internal/handler/other.go b/services/api/internal/handler/other.go
--- a/services/api/internal/handler/other.go
+++ b/services/api/internal/handler/other.go
@@ -1,1 +1,2 @@
+	filename := fmt.Sprintf("%s_multisport.fit", d)'

disallowed_template_case_diff='diff --git a/services/api/internal/handler/activities.go b/services/api/internal/handler/activities.go
--- a/services/api/internal/handler/activities.go
+++ b/services/api/internal/handler/activities.go
@@ -1,1 +1,2 @@
+	filename := fmt.Sprintf("%s_multisport.FIT", d)'

disallowed_template_mixed_stem_diff='diff --git a/services/api/internal/handler/activities.go b/services/api/internal/handler/activities.go
--- a/services/api/internal/handler/activities.go
+++ b/services/api/internal/handler/activities.go
@@ -1,1 +1,2 @@
+	filename := fmt.Sprintf("%s_morning-ride.fit", d)'

disallowed_template_compound_ext_diff='diff --git a/services/api/internal/handler/activities.go b/services/api/internal/handler/activities.go
--- a/services/api/internal/handler/activities.go
+++ b/services/api/internal/handler/activities.go
@@ -1,1 +1,2 @@
+	filename := fmt.Sprintf("%s_multisport.fit.morning-ride.fit", d)'

disallowed_template_url_like_diff='diff --git a/services/api/internal/handler/activities.go b/services/api/internal/handler/activities.go
--- a/services/api/internal/handler/activities.go
+++ b/services/api/internal/handler/activities.go
@@ -1,1 +1,2 @@
+	filename := "photo%09d-report.PdF"'

disallowed_template_punct_prefix_diff='diff --git a/services/api/internal/handler/activities.go b/services/api/internal/handler/activities.go
--- a/services/api/internal/handler/activities.go
+++ b/services/api/internal/handler/activities.go
@@ -1,1 +1,2 @@
+	filename := "morning-ride+%s_multisport.fit"'

disallowed_template_space_prefix_diff='diff --git a/services/api/internal/handler/activities.go b/services/api/internal/handler/activities.go
--- a/services/api/internal/handler/activities.go
+++ b/services/api/internal/handler/activities.go
@@ -1,1 +1,2 @@
+	filename := "morning-ride %s_multisport.fit"'

disallowed_template_comment_diff='diff --git a/services/api/internal/handler/activities.go b/services/api/internal/handler/activities.go
--- a/services/api/internal/handler/activities.go
+++ b/services/api/internal/handler/activities.go
@@ -1,1 +1,2 @@
+	// [track](%s_multisport.fit)'

disallowed_template_raw_string_diff='diff --git a/services/api/internal/handler/activities.go b/services/api/internal/handler/activities.go
--- a/services/api/internal/handler/activities.go
+++ b/services/api/internal/handler/activities.go
@@ -1,1 +1,2 @@
+	raw := `morning-ride "%s_multisport.fit"`'

disallowed_template_prose_quote_diff='diff --git a/services/api/internal/handler/activities.go b/services/api/internal/handler/activities.go
--- a/services/api/internal/handler/activities.go
+++ b/services/api/internal/handler/activities.go
@@ -1,1 +1,2 @@
+	morning ride "%s_multisport.fit"'

disallowed_template_bare_indented_diff='diff --git a/services/api/internal/handler/activities.go b/services/api/internal/handler/activities.go
--- a/services/api/internal/handler/activities.go
+++ b/services/api/internal/handler/activities.go
@@ -1,1 +1,2 @@
+	"%s_multisport.fit",'

disallowed_template_wrong_prefix_diff='diff --git a/services/api/internal/komoot/client.go b/services/api/internal/komoot/client.go
--- a/services/api/internal/komoot/client.go
+++ b/services/api/internal/komoot/client.go
@@ -1,1 +1,2 @@
+	tourFIT = "/private/%d.fit"'

disallowed_template_markdown_diff='diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -1,1 +1,2 @@
+See [track](tracks/%s_multisport.fit).'

disallowed_comma_adjacent_diff='diff --git a/services/api/internal/handler/activities.go b/services/api/internal/handler/activities.go
--- a/services/api/internal/handler/activities.go
+++ b/services/api/internal/handler/activities.go
@@ -1,1 +1,2 @@
+	names := "example-a.fit,morning-ride.fit"'

assert_blocks_with "$allowed_template_activities_diff" "sensitive filename in public/private text"
assert_blocks_with "$allowed_template_export_zip_diff" "sensitive filename in public/private text"
assert_blocks_with "$allowed_template_komoot_client_diff" "sensitive filename in public/private text"
assert_blocks_with "$allowed_template_photo_service_diff" "sensitive filename in public/private text"
assert_blocks_with "$disallowed_template_wrong_path_diff" "sensitive filename in public/private text"
assert_blocks_with "$disallowed_template_case_diff" "sensitive filename in public/private text"
assert_blocks_with "$disallowed_template_mixed_stem_diff" "sensitive filename in public/private text"
assert_blocks_with "$disallowed_template_compound_ext_diff" "sensitive filename in public/private text"
assert_blocks_with "$disallowed_template_url_like_diff" "sensitive filename in public/private text"
assert_blocks_with "$disallowed_template_punct_prefix_diff" "sensitive filename in public/private text"
assert_blocks_with "$disallowed_template_space_prefix_diff" "sensitive filename in public/private text"
assert_blocks_with "$disallowed_template_comment_diff" "sensitive filename in public/private text"
assert_blocks_with "$disallowed_template_raw_string_diff" "sensitive filename in public/private text"
assert_blocks_with "$disallowed_template_prose_quote_diff" "sensitive filename in public/private text"
assert_blocks_with "$disallowed_template_bare_indented_diff" "sensitive filename in public/private text"
assert_blocks_with "$disallowed_template_wrong_prefix_diff" "sensitive filename in public/private text"
assert_blocks_with "$disallowed_template_markdown_diff" "sensitive filename in public/private text"
assert_blocks_with "$disallowed_comma_adjacent_diff" "sensitive filename in public/private text"
assert_blocks_with "$agents_coordinate_diff" "coordinate in public/private text"
assert_blocks_with "$subtree_agents_tag_diff" "private tag marker in public/private text"
assert_blocks_with "$legacy_private_coordinate_diff" "coordinate in public/private text"
assert_blocks_with "$legacy_private_filename_diff" "sensitive filename in public/private text"
assert_passes "$legacy_private_synthetic_filename_diff"
assert_blocks_with "$legacy_review_coordinate_diff" "coordinate in public/private text"
assert_blocks_with "$local_private_diff" "local private pattern" "$private_patterns"

rm -f "$private_patterns"

invalid_patterns="$(mktemp)"
printf '%s\n' '[' > "$invalid_patterns"
assert_pattern_error "$test_coordinate_diff" "invalid regex in " "$invalid_patterns"
rm -f "$invalid_patterns"

if [ "$(id -u)" != "0" ]; then
    unreadable_patterns="$(mktemp)"
    printf '%s\n' 'PrivatePlaceForContentGuardTest' > "$unreadable_patterns"
    chmod 000 "$unreadable_patterns"
    assert_pattern_error "$test_coordinate_diff" "not readable: " "$unreadable_patterns"
    chmod 600 "$unreadable_patterns"
    rm -f "$unreadable_patterns"
fi

# Local files stay out of the repository twice: .gitignore hides them, and the
# scan engine refuses them when they are added by force. Both are checked
# against the same lists, so that neither can lose an entry unnoticed. Covered
# are personal files, tool settings and generated configuration; caches and
# editor files are not. Spellings of one name are in different folders, for
# file systems that do not tell them apart.
refused_paths=(
    AGENTS.md AGENTS_MODELS.md CLAUDE.md CLAUDE.local.md GEMINI.md TASKS.md
    a/AGENTS.MD a/AGENTS_MODELS.MD a/CLAUDE.MD a/CLAUDE.local.MD a/GEMINI.MD a/TASKS.MD
    .private/x .agents/x .claire/x .claude/x .clone/x .codex .obsidian/x .opencode/x
    .playwright-mcp/x .superpowers/x .t3/x .worktrees/x
    a/.private/x a/.agents/x a/.claire/x a/.claude/x a/.clone/x a/.codex a/.obsidian/x
    a/.opencode/x a/.playwright-mcp/x a/.superpowers/x a/.t3/x a/.worktrees/x
    opencode.json opencode.jsonc a/opencode.json a/opencode.jsonc .opencode-copy-1.tmp t3.json
    .env.setup.Ab12/env .env.setup.Ab12/before .env.setup.Ab12/garage.toml .env.setup.Ab12/redirect.yml
    docker-compose.override.yml garage/garage.toml traefik/dynamic/redirect.yml
)
dotenv_paths=(.env .env.local .env.development.local .envrc a/.env a/.env.local)
denied_paths=(.githooks/config.local.sh .githooks/private-patterns.local.re)
public_paths=(
    README.md .env.example .envrc.example docs/agents-guide.md src/claude.go
    docker-compose.override.example.yml garage/garage.toml.template traefik/dynamic/.gitkeep
)
binary_paths=()
for d in "$REPO_ROOT"/services/api/cmd/*/; do
    d="${d%/}"
    binary_paths+=("services/api/${d##*/}")
done
[ "${#binary_paths[@]}" -gt 1 ] || fail "no Go commands found below services/api/cmd"

# No template and no user file, so that only the tracked ignore files count.
local_repo="$HERMETIC_DIR/local-files"
local_git() { git -c core.excludesFile=/dev/null -C "$local_repo" "$@"; }
git init -q --template= "$local_repo"
while IFS= read -r -d '' f; do
    mkdir -p "$local_repo/$(dirname "$f")"
    cp "$REPO_ROOT/$f" "$local_repo/$f"
done < <(git -C "$REPO_ROOT" ls-files -z -- .gitignore '*/.gitignore')
[ -f "$local_repo/.gitignore" ] || fail "the ignore files were not copied"
for p in "${refused_paths[@]}" "${dotenv_paths[@]}" "${denied_paths[@]}" "${binary_paths[@]}" "${public_paths[@]}"; do
    mkdir -p "$local_repo/$(dirname "$p")"
    printf '# sample\n' > "$local_repo/$p"
done
for p in "${refused_paths[@]}" "${dotenv_paths[@]}" "${denied_paths[@]}" "${binary_paths[@]}"; do
    local_git check-ignore -q -- "$p" || fail ".gitignore no longer covers the local path $p"
done
for p in "${public_paths[@]}"; do
    ! local_git check-ignore -q -- "$p" || fail ".gitignore hides the public path $p"
done
mkdir "$local_repo/links"
for p in .private node_modules; do
    ln -s missing "$local_repo/links/$p"
    local_git check-ignore -q -- "links/$p" || fail ".gitignore does not cover a symlink named $p"
done
rm -r "$local_repo/links"

# scan_local <expected status> <what> <paths...>: stages only these paths and
# scans them. Each group is scanned on its own, so that a finding of one rule
# cannot hide that another one is gone.
scan_local() {
    local want="$1" what="$2"
    shift 2
    local_git rm -r -q --cached --ignore-unmatch -- . > /dev/null
    local_git add -f -- "$@"
    LAST_STATUS=0
    LAST_OUTPUT="$(cd "$local_repo" && SKADIA_HOOK_NO_LOCAL_CONFIG=1 "$HERMETIC_DIR/kit/guard-scan" --staged --format tsv 2>&1)" \
        || LAST_STATUS=$?
    [ "$LAST_STATUS" = "$want" ] || fail "$what: expected exit $want, got $LAST_STATUS:
$LAST_OUTPUT"
}
if [ -f "$HERMETIC_DIR/kit/guard-scan" ]; then
    scan_local 0 "public paths" "${public_paths[@]}"
    scan_local 1 "local paths added by force" "${refused_paths[@]}"
    [[ "$LAST_OUTPUT" == *"private-path-add"* ]] || fail "local paths added by force: wrong rule:
$LAST_OUTPUT"
    # A finding names only five paths; the notice of the override names all.
    export SKADIA_ALLOW_PRIVATE_PATH_ADDS=1
    scan_local 0 "local paths with the override" "${refused_paths[@]}"
    unset SKADIA_ALLOW_PRIVATE_PATH_ADDS
    for p in "${refused_paths[@]}"; do
        grep -qxF -- "    $p" <<< "$LAST_OUTPUT" || fail "the scan engine does not refuse the local path $p"
    done
    scan_local 1 "environment files" "${dotenv_paths[@]}"
    for p in "${dotenv_paths[@]}"; do
        [[ "$LAST_OUTPUT" == *"DOTENV: $p "* ]] || fail "the scan engine does not refuse the environment file $p"
    done
    scan_local 1 "local kit files" "${denied_paths[@]}"
    for p in "${denied_paths[@]}"; do
        [[ "$LAST_OUTPUT" == *"DENIED-PATH: $p "* ]] || fail "the scan engine does not refuse the kit file $p"
    done
else
    echo "SKIP: no scan engine next to the tested hook, local paths checked against .gitignore only"
fi

echo "PASS: public content guard"
