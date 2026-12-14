#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
HOOK="${SKADIA_COMMIT_MSG_HOOK:-$REPO_ROOT/.githooks/commit-msg}"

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

run_hook() {
    local msg="$1"
    local tmp
    tmp="$(mktemp)"
    printf '%s\n' "$msg" > "$tmp"
    set +e
    LAST_OUTPUT="$("$HOOK" "$tmp" 2>&1)"
    LAST_STATUS=$?
    set -e
    rm -f "$tmp"
}

assert_passes() {
    local msg="$1"
    run_hook "$msg"
    if [ "$LAST_STATUS" -ne 0 ]; then
        fail "expected message to pass: $msg
$LAST_OUTPUT"
    fi
}

assert_blocks_with() {
    local msg="$1"
    local needle="$2"
    run_hook "$msg"
    if [ "$LAST_STATUS" -ne 1 ]; then
        fail "expected exit 1 for '$needle', got $LAST_STATUS for: $msg
$LAST_OUTPUT"
    fi
    case "$LAST_OUTPUT" in
        *"$needle"*) ;;
        *)
            fail "expected output to contain '$needle' for: $msg
$LAST_OUTPUT"
            ;;
    esac
}

assert_pattern_error() {
    local msg="$1" needle="$2" file="$3"
    SKADIA_COMMIT_MSG_PRIVATE_PATTERNS="$file" run_hook "$msg"
    if [[ "$LAST_STATUS" != 2 || "$LAST_OUTPUT" != *"$needle$file"* ]]; then
        fail "expected exit 2 with '$needle$file', got $LAST_STATUS for: $msg
$LAST_OUTPUT"
    fi
}

assert_passes "feat(imports): improve review queue navigation"
assert_passes "fix(api): update services/api/internal/handler.go wiring"
assert_passes "fix(api): allow longer broker task requests"
assert_passes "test(routing): add synthetic coordinate fixtures"
assert_passes $'feat(imports): keep queue counters current\n\nCo-authored-by: GPT-5.5 <noreply@openai.com>'
# CI runs these tests against the hook from origin/main, so a pull request
# cannot loosen its own guard. The accepted-trailer cases therefore run only
# once the hook under test contains the attribution trailer rule.
if grep -q 'ATTRIBUTION_TRAILER_RE' "$HOOK"; then
    assert_passes $'feat(imports): keep queue counters current\n\nAssisted-by: Claude Code (Claude Opus 5.5)'
    assert_passes $'feat(imports): keep queue counters current\n\nAssisted-by: Antigravity (Gemini 4 Neon)'
    assert_passes $'feat(imports): keep queue counters current\n\nAssisted-by: Codex CLI (GPT-5.5)\nAssisted-by: Claude Code (Claude Sonnet 4.6)'
fi

wf_phase="$(printf 'pha%s' se)"
wf_review="$(printf 'criti%s' c)"
dir_plan="docs/$(printf 'pla%s' ns)"
dir_review="docs/$(printf 'revie%s' ws)"
dir_private=".$(printf 'priv%s' ate)"
agent_a="$(printf 'Co%s' dex)"
agent_b="$(printf 'Open%s' AI)"
model_a="$(printf 'GPT-%s' '5.5')"
local_path="/home/$(printf 'sas%s' cha)"

assert_blocks_with "fix(imports): apply ${wf_phase} 1 task 2 from cleanup plan" "workflow term"
assert_blocks_with "fix(imports): finish ${wf_phase}1 task2 cleanup" "workflow term"
assert_blocks_with "docs: update cleanup plans" "workflow term"
assert_blocks_with "fix: fixed ${wf_review} findings" "workflow term"
assert_blocks_with "docs: update ${dir_plan} import spec" "internal path"
assert_blocks_with "docs: update ${dir_review} import notes" "internal path"
assert_blocks_with "docs: move notes to \`${dir_private}/foo.md\`" "internal path"
assert_blocks_with "docs: add ${dir_private} cleanup note" "internal path"
assert_blocks_with "chore: sync ${agent_a} notes" "agent/model name"
assert_blocks_with "chore: sync ${model_a} notes" "agent/model name"
assert_blocks_with "chore: sync ${agent_b} notes" "agent/model name"
assert_blocks_with $'feat: update\n\nCo-authored-by: '"${agent_a}"$' <noreply@openai.com>' "agent/model name"
model_c="$(printf 'Clau%s' de)"
trailer="$(printf 'Assisted%s' '-by')"
assert_blocks_with $'feat: update\n\n'"${trailer}"$': '"${model_c}"$' Code' "agent/model name"
assert_blocks_with $'feat: update\n\n'"${trailer}"$': '"${model_c}"$' Code (Opus) extra' "agent/model name"
assert_blocks_with $'feat: update\n\nCo-authored-by: '"${model_c}"$' Opus 5.5 <noreply@anthropic.com>' "agent/model name"
assert_blocks_with $'feat: update\n\nCo-authored-by: '"${model_a}"$' <noreply@anthropic.com>' "agent/model name"
assert_blocks_with $'feat: tuned by '"${model_c}"$' Opus 5.5\n\n'"${trailer}"$': '"${model_c}"$' Code ('"${model_c}"$' Opus 5.5)' "agent/model name"
assert_blocks_with "docs: remove ${local_path} cleanup note" "local/private detail"
assert_blocks_with "fix: adjust route near 48.0000, 11.0000" "coordinate"
assert_blocks_with "fix: adjust route near lat=48.0000 lon=11.0000" "coordinate"
assert_blocks_with $'fix: adjust route near 48.0000\302\260 N, 11.0000\302\260 E' "coordinate"
assert_blocks_with 'test: add `morning-run.gpx` fixture' "filename/path"
assert_blocks_with "fix: clean #home tag" "private tag"

private_patterns="$(mktemp)"
printf '%s\n' 'PrivatePlaceForHookTest' > "$private_patterns"
SKADIA_COMMIT_MSG_PRIVATE_PATTERNS="$private_patterns" \
    assert_blocks_with "docs: mention PrivatePlaceForHookTest example" "local private pattern"
rm -f "$private_patterns"

invalid_patterns="$(mktemp)"
printf '%s\n' '[' > "$invalid_patterns"
assert_pattern_error "docs: harmless wording" "invalid regex in " "$invalid_patterns"
rm -f "$invalid_patterns"

if [ "$(id -u)" != "0" ]; then
    unreadable_patterns="$(mktemp)"
    printf '%s\n' 'PrivatePlaceForHookTest' > "$unreadable_patterns"
    chmod 000 "$unreadable_patterns"
    assert_pattern_error "docs: harmless wording" "not readable: " "$unreadable_patterns"
    chmod 600 "$unreadable_patterns"
    rm -f "$unreadable_patterns"
fi

echo "PASS: commit message guard"
