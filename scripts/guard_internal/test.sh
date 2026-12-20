#!/usr/bin/env bash
#
# Tests for the hook kit: scan engine (.githooks/guard-scan and its parser),
# the hooks that use it, the text gate in front of the hosting platform's
# client (.githooks/gh-guard), strict mode and kit location independence.
# Self-contained: throwaway repositories under a temporary directory, no
# network. Strings that the kit's own rules look for are assembled at run
# time, so this file passes the hooks without a path exemption.
#
# Usage: scripts/guard_internal/test.sh
# Optional: GUARD_TEST_OLD_REF (default origin/main) names the ref whose
# .githooks serves as the previous kit for the negative controls.

set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# GUARD_TEST_KIT names another kit directory to test (mutation runs).
SRC_KIT="${GUARD_TEST_KIT:-$REPO_ROOT/.githooks}"
OLD_REF="${GUARD_TEST_OLD_REF:-origin/main}"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# Hermetic environment: no caller overrides, no user or system git config.
unset SKADIA_PUBLIC_CONTENT_GUARD SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS \
    SKADIA_COMMIT_MSG_PRIVATE_PATTERNS SKADIA_COMMIT_MSG_HOOK \
    SKADIA_HOOK_NO_LOCAL_CONFIG SKADIA_ALLOW_PRIVATE_PATH_ADDS \
    SKADIA_GUARD_ALLOW_PUBLIC_VALUE_CHANGE SKADIA_GUARD_ALLOW_LARGE_PUSH \
    GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY \
    GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG_PARAMETERS GIT_CONFIG_COUNT \
    GIT_NO_REPLACE_OBJECTS GIT_CONFIG GIT_COMMON_DIR GIT_EDITOR
# A fixed locale; the coordinate cases also run under the C locale.
export LC_ALL=C.UTF-8
unset LANGUAGE
export GIT_CONFIG_NOSYSTEM=1
export GIT_CONFIG_GLOBAL="$TMP/gitconfig"
# Every repository of this test lives under $TMP with its own git directory,
# so the private lists the engine reads are the invented ones written here.
if git -C "$TMP" rev-parse --git-dir >/dev/null 2>&1; then
    echo "test.sh: the temporary directory lies inside a git repository; set TMPDIR elsewhere." >&2
    exit 2
fi
export GIT_CEILING_DIRECTORIES="$TMP"
# Every command runs from the temporary directory, so an engine or hook
# call without its own directory change finds no repository instead of the
# one this script lives in.
cd "$TMP" || exit 2
if git rev-parse --git-dir >/dev/null 2>&1; then
    echo "test.sh: git finds a repository in the temporary directory; refusing to run." >&2
    exit 2
fi
cat > "$GIT_CONFIG_GLOBAL" <<'EOF'
[user]
    name = Guard Test
    email = dev@example.com
[commit]
    gpgsign = false
[init]
    defaultBranch = main
[protocol "file"]
    allow = always
EOF

# Optional linters are replaced by no-op stubs so hook runs stay fast and
# deterministic.
mkdir -p "$TMP/stubs"
cat > "$TMP/stubs/gitleaks" <<'EOF'
#!/bin/sh
case "$1 $2" in
    "git --staged") git diff --cached > /dev/null ;;
    "git --no-banner") git log -p > /dev/null ;;
esac
EOF
chmod +x "$TMP/stubs/gitleaks"
for tool in shellcheck actionlint zizmor hadolint; do
    printf '#!/bin/sh\nexit 0\n' > "$TMP/stubs/$tool"
    chmod +x "$TMP/stubs/$tool"
done
# gofmt reads the staged file from standard input and finds nothing.
printf '#!/bin/sh\ncat > /dev/null\n' > "$TMP/stubs/gofmt"
chmod +x "$TMP/stubs/gofmt"
export PATH="$TMP/stubs:$PATH"

# The kit under test is a copy in another directory: ignored local files
# (private pattern list, local config) are not copied.
KIT="$TMP/kit"
mkdir -p "$KIT"
for f in "$SRC_KIT"/*; do
    [ -f "$f" ] && [ ! -L "$f" ] || continue
    case "${f##*/}" in *.local.*) continue ;; esac
    cp -p "$f" "$KIT/"
done

TAB=$'\t'
PASSES=0
FAILS=0
OUT=""
ST=0

ok() { PASSES=$((PASSES + 1)); }
bad() {
    echo "FAIL: $*" >&2
    FAILS=$((FAILS + 1))
}
show() { printf '%s\n' "$OUT" | head -25 | sed 's/^/    | /' >&2;
    [ -z "${SHOW_EXTRA:-}" ] || head -25 "$SHOW_EXTRA" | sed 's/^/    ! /' >&2
}

# run_in <dir> <command...>: stdout+stderr in OUT, status in ST.
run_in() {
    local dir="$1"
    shift
    OUT="$(cd "$dir" && "$@" 2>&1)"
    ST=$?
}
# tsv_in <dir> <command...>: stdout only in OUT.
tsv_in() {
    local dir="$1"
    shift
    OUT="$(cd "$dir" && "$@" 2>"$TMP/stderr")"
    ST=$?
}
expect_status() {
    if [ "$ST" -eq "$1" ]; then ok; else bad "$2: exit $ST, expected $1"; show; fi
}
expect_out() {
    case "$OUT" in
        *"$1"*) ok ;;
        *) bad "$2: output lacks '$1'"; show ;;
    esac
}
expect_no_out() {
    case "$OUT" in
        *"$1"*) bad "$2: output contains '$1'"; show ;;
        *) ok ;;
    esac
}
expect_count() {
    # expect_count <n> <grep -E pattern> <description>: lines of OUT
    local n
    n=$(printf '%s\n' "$OUT" | command grep -c -E -e "$2")
    if [ "$n" -eq "$1" ]; then ok; else bad "$3: $n matching lines, expected $1"; show; fi
}

new_repo() {
    local d="$1"
    mkdir -p "$d"
    git -C "$d" init -q
    printf 'base\n' > "$d/README.md"
    git -C "$d" add README.md
    git -C "$d" commit -q -m init
}

# ---------------------------------------------------------------------------
# Synthetic values, assembled at run time.
# ---------------------------------------------------------------------------
COORD="$(printf -- '-%s.1234, -%s.5678' 42 140)"                 # open South Pacific
COORD_DEG="$(printf -- '%s.1234\302\260 S, %s.5678\302\260 W' 43 141)"
COORD_KV="$(printf 'lat=-%s.1234 lon=-%s.5678' 44 142)"
COORD_KV_UP="$(printf 'LAT=-%s.1234 LON=-%s.5678' 45 143)"
HOME_PATH="/$(printf 'ho%s' me)/zzuser/notes"
VAR_HOME_PATH="/var/$(printf 'ho%s' me)/zzuser/x"
MAC_PATH="/$(printf 'User%s' s)/zzuser/x"
WIN_PATH="C:\\$(printf 'User%s' s)\\zzuser"
PRIV=".$(printf 'priv%s' ate)"
PRIV_UP="$(printf '%s' "$PRIV" | tr '[:lower:]' '[:upper:]')"
E_FIT="$(printf 'f%s' it)"
E_FIT_UP="$(printf '%s' "$E_FIT" | tr '[:lower:]' '[:upper:]')"
E_GPX="$(printf 'g%s' px)"
E_PNG="$(printf 'p%s' ng)"
E_PDF="$(printf 'p%s' df)"
E_ZIP="$(printf 'z%s' ip)"
E_JPG="$(printf 'j%s' pg)"
MAIL="person@$(printf 'zz-synthetic-mail').$(printf 'o%s' rg)"
AWS_KEY="AKIA$(printf 'Z%.0s' 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16)"
WF_WORD="$(printf 'pha%s' se) 3"
WF_REVIEW="$(printf 'criti%s' c)"
PLANS_DIR="docs/$(printf 'pla%s' ns)"
AGENT_A="$(printf 'Clau%s' de)"
AGENT_B="$(printf 'GPT-%s' 5)"

# Invented private lists. Each repository gets its own copy inside its own
# git directory.
PT_A="$(printf 'Vorlak %s' Basin)"            # term with a space
PT_A_LC="$(printf '%s' "$PT_A" | tr '[:upper:]' '[:lower:]')"
PT_B="$(printf 'trail/%s' zq-cairn)"          # term with a path separator
PT_OV1="$(printf 'qelmor %s' gate)"           # two overlapping terms
PT_OV2="$(printf 'gate %s' yard)"
PT_ALLOW="$(printf 'harmless %s' qwerty)"     # listed and allowed
PW_A="$(printf 'ztarn%s' fell)"
PW_UP="$(printf '\303\230VRE%s' ZUND)"        # non-ASCII letter, upper case
PW_LO="$(printf '\303\270vre%s' zund)"        # the same word in lower case
PW_UML="$(printf 'zqbr\303\274cken%s' zorn)"    # non-ASCII letter inside
PP_A="$(printf 'scratch-%s/' state)"          # path prefix
# Zones in the open South Pacific; the second line is the one the tests hit.
ZONE_FAR="$(printf -- '-%s.0 -%s.0 -%s.0 -%s.0' 31 30 171 170)"
ZONE_HIT="$(printf -- '-%s.0 -%s.0 -%s.0 -%s.0' 46 45 153 152)"
ZLAT="$(printf -- '-%s.5001' 45)"
ZLON="$(printf -- '-%s.5001' 152)"
ZLAT3="$(printf -- '-%s.500' 45)"
ZLAT_I7="$(printf -- '-%s' 455000000)"        # degrees x 10^7
ZLON_I7="$(printf -- '-%s' 1525000000)"
ZLAT_SC="$(awk 'BEGIN { printf "%d", -45.5 * 2147483648 / 180 }')"     # semicircles
ZLON_SC="$(awk 'BEGIN { printf "%d", -152.5 * 2147483648 / 180 }')"
BOT_NAME="$(printf 'dependa%s' 'bot[bot]')"
BOT_MAIL="support@$(printf 'git%s' hub).$(printf 'c%s' om)"

# priv_setup <repo>: writes the invented lists into the repository's private
# directory.
priv_setup() {
    local p="$1/.git/skadia-guard/private"
    mkdir -p "$p" && chmod 700 "$p"
    printf '%s\n' "$PT_A" "$PT_B" "$PT_OV1" "$PT_OV2" "$PT_ALLOW" > "$p/terms.block.txt"
    printf '%s\n' "$PW_A" "$PW_UP" "$PW_LO" "$PW_UML" > "$p/words.block.txt"
    printf '%s\n' "$PT_ALLOW" > "$p/terms.allow.txt"
    printf '%s\n' "$ZONE_FAR" "$ZONE_HIT" > "$p/zones.tsv"
    printf '%s\n' "$PP_A" > "$p/paths.block.txt"
}
# seal_lists <repo>: records the repository's private lists as intended
# (after a deliberate edit of a sealed list as well).
seal_lists() {
    (cd "$1" && "$KIT/guard-scan" --seal-lists > /dev/null) \
        || { echo "seal_lists: cannot seal the lists of '$1'" >&2; exit 2; }
}
# strict_setup <repo>: strict mode with every required piece present, as
# the installer leaves it: a committed gitleaks configuration (other staged
# changes stay staged), the allowed identity written before strict mode and
# sealed lists.
strict_setup() {
    [ -n "$1" ] && [ -d "$1/.git" ] || { echo "strict_setup: not a repository: '$1'" >&2; exit 2; }
    priv_setup "$1"
    printf '# gitleaks configuration\n' > "$1/.gitleaks.toml"
    git -C "$1" add .gitleaks.toml
    git -C "$1" commit -q --no-verify -m "chore: gitleaks configuration" -- .gitleaks.toml
    git -C "$1" config skadia.guard.allowedEmail dev@example.com
    git -C "$1" config skadia.guard.strict true
    seal_lists "$1"
}

# ===========================================================================
# 1. Diff reading
# ===========================================================================
R1="$TMP/r1"
new_repo "$R1"
mkdir -p "$R1/docs/documentation" "$R1/src" "$R1/assets" "$R1/img" "$R1/vendor"
printf 'mode-only %s\n' "$COORD" > "$R1/src/mode.txt"
git -C "$R1" add src/mode.txt
git -C "$R1" commit -q -m mode

# mode-only change: no added lines, nothing to report
chmod +x "$R1/src/mode.txt"
git -C "$R1" add src/mode.txt
tsv_in "$R1" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "mode-only change"
git -C "$R1" commit -q -m chmod

printf 'x %s\n' "$COORD" > "$R1/docs/documentation/t$(printf '\303\244')t.md"
printf 'p %s\n' "$HOME_PATH" > "$R1/src/sp ace.go"
printf 'tab\n' > "$R1/src/ta$(printf '\t')b.txt"
printf 'quote\n' > "$R1/src/q\"uote.txt"
printf '++ b/x_test.go\n%s\n--- a/x\n-- %s\n' "$COORD" "$HOME_PATH" > "$R1/src/pp.go"
: > "$R1/docs/documentation/empty.md"
printf 'bin\000\001\002data\n' > "$R1/assets/blob.bin"
printf 'bin\000\001\002data\n' > "$R1/img/pic.$E_PNG"
ln -s /tmp/zz-abs-target "$R1/src/abs-link"
ln -s ../README.md "$R1/src/rel-link"
git -C "$R1" add -A
git -C "$R1" update-index --add --cacheinfo "160000,$(git -C "$R1" rev-parse HEAD),vendor/sub"

tsv_in "$R1" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "diff reading: staged scan"
expect_out "coordinate in public/private text docs/documentation/t$(printf '\303\244')t.md:1:" "non-ASCII path"
expect_out "local/private detail in src/sp ace.go:1:" "path with a space"
expect_count 2 '^path-characters' "paths with a tab and a double quote"
expect_out "coordinate in public/private text src/pp.go:2:" "line after a ++ content line"
expect_out "local/private detail in src/pp.go:4:" "content line starting with --"
expect_out "MEDIA: img/pic.$E_PNG" "binary media file"
expect_out "SYMLINK: src/abs-link → /tmp/zz-abs-target (absolute target)" "symlink"
expect_out "BINARY: assets/blob.bin — git treats this file as binary" "binary file without a media type"
expect_out "BINARY: img/pic.$E_PNG — content does not match" "media name with other content"
expect_out "SUBMODULE: vendor/sub" "submodule entry"
expect_out "MEDIA-SIGNOFF: img/pic.$E_PNG" "media file without sign-off"
expect_count 12 '.' "diff reading: total findings"

# ===========================================================================
# 2. Ranges: root commit, merge resolution, attribution, add-then-delete,
#    parity with the staged scan
# ===========================================================================
R2="$TMP/r2"
mkdir -p "$R2/docs/documentation"
git -C "$R2" init -q
printf 'root %s\n' "$COORD" > "$R2/docs/documentation/root.md"
git -C "$R2" add -A
git -C "$R2" commit -q -m root
ROOT_SHA="$(git -C "$R2" rev-parse HEAD)"
tsv_in "$R2" "$KIT/guard-scan" --format tsv --range HEAD
expect_status 1 "root commit"
expect_out "coordinate${TAB}privacy${TAB}${ROOT_SHA}" "finding attributed to the root commit"

# merge whose conflict resolution adds content
R3="$TMP/r3"
new_repo "$R3"
mkdir -p "$R3/src"
printf '1\n2\n3\n' > "$R3/src/f.txt"
git -C "$R3" add -A && git -C "$R3" commit -q -m base
git -C "$R3" checkout -q -b side
printf '1\nside\n3\n' > "$R3/src/f.txt"
git -C "$R3" commit -q -a -m side
git -C "$R3" checkout -q main
printf '1\nmain\n3\n' > "$R3/src/f.txt"
git -C "$R3" commit -q -a -m main
git -C "$R3" merge -q side >/dev/null 2>&1
printf '1\nresolved\n3\n%s\n' "$HOME_PATH" > "$R3/src/f.txt"
git -C "$R3" add src/f.txt
git -C "$R3" commit -q -m merge
MERGE_SHA="$(git -C "$R3" rev-parse HEAD)"
tsv_in "$R3" "$KIT/guard-scan" --format tsv --range main
expect_status 1 "merge resolution"
expect_out "local-path${TAB}privacy${TAB}${MERGE_SHA}${TAB}local/private detail in src/f.txt:4:" "content added by a merge resolution"
expect_count 1 '.' "merge: only the resolution is reported"
# a clean merge adds nothing beyond the automatic merge
git -C "$R3" checkout -q -b side2 HEAD~1
printf 'other\n' > "$R3/src/g.txt"
git -C "$R3" add -A && git -C "$R3" commit -q -m side2
git -C "$R3" checkout -q main
git -C "$R3" merge -q --no-edit side2 >/dev/null 2>&1
tsv_in "$R3" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_status 0 "clean merge"
# a modify/delete conflict resolved by keeping the file: its remerge section
# holds only a notice and has no raw record; the next section still binds to
# its own file
git -C "$R3" checkout -q -b md-side
printf 'keep\n' > "$R3/src/md.txt"
printf 'k\n' > "$R3/src/md2.txt"
git -C "$R3" add -A && git -C "$R3" commit -q -m md-base
git -C "$R3" checkout -q -b md-other
printf 'keep\nmore\n' > "$R3/src/md.txt"
printf 'other\n' > "$R3/src/md2.txt"
git -C "$R3" commit -q -a -m md-other
git -C "$R3" checkout -q md-side
git -C "$R3" rm -q src/md.txt
printf 'side\n' > "$R3/src/md2.txt"
git -C "$R3" commit -q -a -m md-side
git -C "$R3" merge -q md-other >/dev/null 2>&1
git -C "$R3" add src/md.txt
printf 'resolved %s\n' "$HOME_PATH" > "$R3/src/md2.txt"
git -C "$R3" add src/md2.txt
git -C "$R3" commit -q -m md-merge
tsv_in "$R3" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_status 1 "merge with a resolved modify/delete conflict"
expect_out "local/private detail in src/md2.txt:1:" "remerge notice section: the next section binds to its file"
expect_count 1 '.' "remerge notice section: one finding"
git -C "$R3" checkout -q main

# type changes: one raw record, two patch sections (removal, then addition)
RTC="$TMP/rtc"
new_repo "$RTC"
mkdir -p "$RTC/src"
printf 'a\nb\n' > "$RTC/src/f.txt"
printf 'old\n' > "$RTC/src/g.txt"
: > "$RTC/src/e.txt"
git -C "$RTC" add -A && git -C "$RTC" commit -q -m files
rm "$RTC/src/f.txt" "$RTC/src/e.txt"
ln -s /tmp/zz-abs-target "$RTC/src/f.txt"
ln -s ../README.md "$RTC/src/e.txt"
printf 'after %s\n' "$HOME_PATH" > "$RTC/src/h.txt"
git -C "$RTC" add -A
tsv_in "$RTC" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "type change: file to symlink (staged)"
expect_out "SYMLINK: src/f.txt → /tmp/zz-abs-target" "type change: the symlink is checked"
expect_out "local/private detail in src/h.txt:1:" "type change: the following file keeps its own lines"
expect_count 2 '.' "type change: two findings"
git -C "$RTC" commit -q -m to-link
tsv_in "$RTC" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_out "SYMLINK: src/f.txt → /tmp/zz-abs-target" "type change: file to symlink (range)"
rm "$RTC/src/f.txt"
printf 'back %s\n' "$HOME_PATH" > "$RTC/src/f.txt"
git -C "$RTC" add -A
tsv_in "$RTC" "$KIT/guard-scan" --staged --format tsv
expect_out "local/private detail in src/f.txt:1:" "type change: symlink back to a file (staged)"
git -C "$RTC" commit -q -m to-file
tsv_in "$RTC" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_out "local/private detail in src/f.txt:1:" "type change: symlink back to a file (range)"
git -C "$RTC" rm -q --cached src/g.txt
git -C "$RTC" update-index --add --cacheinfo "160000,$(git -C "$RTC" rev-parse HEAD),src/g.txt"
tsv_in "$RTC" "$KIT/guard-scan" --staged --format tsv
expect_out "SUBMODULE: src/g.txt" "type change: file to submodule entry"

# a finding in the third of five commits; a file added and deleted later
R4="$TMP/r4"
new_repo "$R4"
BASE4="$(git -C "$R4" rev-parse HEAD)"
mkdir -p "$R4/docs/documentation"
for i in 1 2 3 4 5; do
    if [ "$i" -eq 3 ]; then
        printf 'third %s\n' "$COORD" > "$R4/docs/documentation/c$i.md"
    else
        printf 'clean %s\n' "$i" > "$R4/docs/documentation/c$i.md"
    fi
    git -C "$R4" add -A && git -C "$R4" commit -q -m "c$i"
done
THIRD_SHA="$(git -C "$R4" rev-parse HEAD~2)"
tsv_in "$R4" "$KIT/guard-scan" --format tsv --range "$BASE4..HEAD"
expect_status 1 "five commits"
expect_count 1 "${TAB}${THIRD_SHA}${TAB}" "finding attributed to the third commit"
expect_count 1 '.' "five commits: one finding"
git -C "$R4" rm -q docs/documentation/c3.md && git -C "$R4" commit -q -m drop
if [ -n "$(git -C "$R4" diff "$BASE4" HEAD -- docs/documentation/c3.md)" ]; then
    bad "add-then-delete: net diff unexpectedly shows the file"
else
    ok
fi
tsv_in "$R4" "$KIT/guard-scan" --format tsv --range "$BASE4..HEAD"
expect_status 1 "add-then-delete"
expect_out "${THIRD_SHA}${TAB}coordinate in public/private text docs/documentation/c3.md:1:" "file added and deleted later is found"

# staged and range scans report the same findings for the same change
R5="$TMP/r5"
new_repo "$R5"
mkdir -p "$R5/docs/documentation" "$R5/src" "$R5/data"
printf 'a %s\n' "$COORD" > "$R5/docs/documentation/a.md"
printf 'key = "%s"\nmail %s\n' "$AWS_KEY" "$MAIL" > "$R5/src/k.go"
printf 'p %s\n' "$HOME_PATH" > "$R5/src/p.go"
printf 'x\n' > "$R5/data/track.$E_FIT"
ln -s /tmp/zz-abs "$R5/src/l"
head -c 600000 /dev/zero | tr '\0' 'a' > "$R5/data/big.txt"
git -C "$R5" add -A
tsv_in "$R5" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "parity: staged"
STAGED_SET="$(printf '%s\n' "$OUT" | cut -f1,2,4 | sort)"
git -C "$R5" commit -q -m parity
tsv_in "$R5" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_status 1 "parity: range"
RANGE_SET="$(printf '%s\n' "$OUT" | cut -f1,2,4 | sort)"
if [ "$STAGED_SET" = "$RANGE_SET" ] && [ "$(printf '%s\n' "$STAGED_SET" | wc -l)" -eq 8 ]; then
    ok
else
    bad "staged and range findings differ"
    diff <(printf '%s\n' "$STAGED_SET") <(printf '%s\n' "$RANGE_SET") | head -20 >&2
fi

# a rename counts as an addition
git -C "$R5" mv data/big.txt data/moved.txt
tsv_in "$R5" "$KIT/guard-scan" --staged --format tsv
expect_out "LARGE_FILE: data/moved.txt" "renamed file is checked as added"
git -C "$R5" commit -q -m rename

# several secret kinds in one change are all reported, each once
R6="$TMP/r6"
new_repo "$R6"
mkdir -p "$R6/src"
GH_TOKEN="ghp_$(printf 'q%.0s' 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22 23 24 25 26 27 28 29 30 31 32 33 34 35 36)"
PG_URI="postgres""://zzuser:zzpass99""@""db.zz-synthetic.invalid/zz"
KEY_HEAD="-----BEGIN RSA PRIVATE ""KEY-----"
printf 'a %s\nb %s\nc %s\nd %s\ne %s\n' "$AWS_KEY" "$GH_TOKEN" "$PG_URI" "$KEY_HEAD" "$AWS_KEY" > "$R6/src/s.go"
git -C "$R6" add -A
tsv_in "$R6" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "several secrets: staged"
expect_out "SECRET[AWS_ACCESS_KEY]:" "several secrets: AWS key"
expect_out "SECRET[GITHUB_PAT_classic]:" "several secrets: token"
expect_out "SECRET[POSTGRES_URI_WITH_CREDS]:" "several secrets: database URI"
expect_out "SECRET[PRIVATE_KEY_BLOCK]:" "several secrets: private key block"
expect_count 4 "^secret${TAB}" "several secrets: one finding per kind"

# ===========================================================================
# 3. Negative controls against the previous kit
# ===========================================================================
OLD_KIT="$TMP/oldkit"
if git -C "$REPO_ROOT" rev-parse -q --verify "$OLD_REF^{commit}" >/dev/null \
    && ! git -C "$REPO_ROOT" cat-file -e "$OLD_REF:.githooks/guard-scan" 2>/dev/null; then
    mkdir -p "$OLD_KIT"
    git -C "$REPO_ROOT" archive "$OLD_REF" .githooks | tar -x -C "$OLD_KIT"
    OLD_HOOKS="$OLD_KIT/.githooks"

    # The previous pre-commit reads its allowlists from the repository.
    prepare_old_repo() {
        new_repo "$1"
        mkdir -p "$1/.githooks"
        cp "$OLD_HOOKS"/large-files-allowlist-* "$1/.githooks/"
        printf '.githooks/\n' >> "$1/.git/info/exclude"
    }
    run_old_pre_commit() {
        run_in "$1" env SKADIA_PUBLIC_CONTENT_GUARD="$OLD_HOOKS/public-content-guard" \
            SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS=/dev/null "$OLD_HOOKS/pre-commit"
    }
    run_new_pre_commit() {
        run_in "$1" "$KIT/pre-commit"
    }

    # rename of an opaque file to a fitness-track name
    N1="$TMP/neg-rename"
    prepare_old_repo "$N1"
    mkdir -p "$N1/data"
    head -c 4096 /dev/zero | tr '\0' 'z' > "$N1/data/blob.dat"
    git -C "$N1" add data/blob.dat && git -C "$N1" commit -q -m blob
    git -C "$N1" mv data/blob.dat "data/ride.$E_FIT"
    run_old_pre_commit "$N1"
    expect_status 0 "negative control: previous kit lets a rename through"
    run_new_pre_commit "$N1"
    expect_status 1 "rename blocked by the new kit"
    expect_out "FITNESS_DATA: data/ride.$E_FIT" "rename finding"

    # non-ASCII paths (git's default path quoting)
    N2="$TMP/neg-path"
    prepare_old_repo "$N2"
    git -C "$N2" config core.quotePath true
    mkdir -p "$N2/docs/documentation" "$N2/data"
    printf 'x %s\n' "$COORD" > "$N2/docs/documentation/t$(printf '\303\244')t.md"
    printf 'fitbytes\n' > "$N2/data/tr$(printf '\303\244').$E_FIT"
    git -C "$N2" add docs data
    run_old_pre_commit "$N2"
    expect_status 0 "negative control: previous kit lets non-ASCII paths through"
    run_new_pre_commit "$N2"
    expect_status 1 "non-ASCII paths blocked by the new kit"
    expect_out "coordinate in public/private text docs/documentation/t$(printf '\303\244')t.md:1:" "non-ASCII content finding"
    expect_out "FITNESS_DATA: data/tr$(printf '\303\244').$E_FIT" "non-ASCII file finding"

    # a value added in one commit and removed in the next: the old check of
    # the net difference sees nothing, the range scan checks every commit
    N5="$TMP/neg-net"
    prepare_old_repo "$N5"
    mkdir -p "$N5/docs/documentation"
    git -C "$N5" tag base
    printf 'x %s\n' "$COORD" > "$N5/docs/documentation/n.md"
    git -C "$N5" add docs && git -C "$N5" commit -q -m add
    printf 'x\n' > "$N5/docs/documentation/n.md"
    git -C "$N5" commit -q -am remove
    git -C "$N5" diff base HEAD -U0 --no-color > "$TMP/neg-net.diff"
    run_in "$N5" env SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS=/dev/null "$OLD_HOOKS/public-content-guard" --diff-file "$TMP/neg-net.diff"
    expect_status 0 "negative control: previous kit checks the net difference only"
    tsv_in "$N5" "$KIT/guard-scan" --format tsv --range base..HEAD
    expect_status 1 "every commit of a range is checked by the new kit"
    expect_out "coordinate in public/private text docs/documentation/n.md:1:" "net-difference finding"

    # fitness content under another extension
    N7="$TMP/neg-dat"
    prepare_old_repo "$N7"
    mkdir -p "$N7/data"
    printf '\016\020\000\000\000\000\000\000.%s\000\000\001\002\377\000' "$E_FIT_UP" > "$N7/data/activity.dat"
    git -C "$N7" add data
    run_old_pre_commit "$N7"
    expect_status 0 "negative control: previous kit lets fitness content as .dat through"
    run_new_pre_commit "$N7"
    expect_status 1 "fitness content as .dat blocked by the new kit"
    expect_out "FITNESS_DATA: data/activity.dat" "fitness content finding"

    # a zone pair in a test file; a private term in a file name
    N8="$TMP/neg-zone"
    prepare_old_repo "$N8"
    priv_setup "$N8"
    mkdir -p "$N8/src" "$N8/notes"
    printf 'p := []float64{%s, %s}\n' "$ZLAT" "$ZLON" > "$N8/src/x_test.go"
    printf 'x\n' > "$N8/notes/$PT_A.md"
    git -C "$N8" add src notes
    run_old_pre_commit "$N8"
    expect_status 0 "negative control: previous kit lets a zone in a test and a term in a file name through"
    run_new_pre_commit "$N8"
    expect_status 1 "zone in a test and term in a file name blocked by the new kit"
    expect_out "private zone (line 2 of zones.tsv: $ZLAT $ZLON) in src/x_test.go:1:" "zone in a test file"
    expect_out "PRIVATE-PATH: notes/$PT_A.md" "term in a file name"

    # latitude and longitude on separate lines
    N9="$TMP/neg-kv"
    prepare_old_repo "$N9"
    mkdir -p "$N9/web"
    printf '{\n  "latitude": -%s.1234,\n  "longitude": -%s.5678\n}\n' 44 142 > "$N9/web/point.json"
    git -C "$N9" add web
    run_old_pre_commit "$N9"
    expect_status 0 "negative control: previous kit lets separate key lines through"
    run_new_pre_commit "$N9"
    expect_status 1 "separate key lines blocked by the new kit"
    expect_out "web/point.json:2:" "key and number finding"
else
    echo "SKIP: negative controls ($OLD_REF missing or already carries the engine)"
fi

# ===========================================================================
# 4. Every content rule selects its own positive examples (candidate search
#    is a superset of the rule): each example must be reported.
# ===========================================================================
diff_for() {
    # diff_for <path> <line...> -> unified diff text on stdout
    local path="$1" n
    shift
    n=$#
    printf 'diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -0,0 +1,%s @@\n' "$path" "$path" "$path" "$path" "$n"
    printf '+%s\n' "$@"
}
check_rule() {
    # check_rule <label> <path> <line...>: every line yields one finding
    local label="$1" path="$2" n
    shift 2
    n=$#
    diff_for "$path" "$@" > "$TMP/rule.diff"
    tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/rule.diff"
    expect_count "$n" "${TAB}${label} ${path}:" "content rule '$label'"
}
check_rule "local/private detail in" src/x.go "$HOME_PATH" "$VAR_HOME_PATH" "$MAC_PATH" "$WIN_PATH"
printf '%s\n' 'ZzPrivateTerm' 'Qq[0-9]+Name' > "$TMP/private.re"
diff_for src/x.go "a ZzPrivateTerm b" "Qq42Name" > "$TMP/rule.diff"
OUT="$(cd "$TMP" && SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS="$TMP/private.re" "$KIT/guard-scan" --format tsv --diff-file "$TMP/rule.diff" 2>&1)"
expect_count 2 "${TAB}local private pattern in src/x.go:" "content rule 'local private pattern'"
check_rule "ignored local path in tracked file" scripts/x.sh "$PRIV/x" "cd \"\$r/$PRIV\"" "C:\\w\\${PRIV_UP}\\x"
check_rule "coordinate in public/private text" src/x.go "$COORD" "$COORD_DEG" "$COORD_KV" "$COORD_KV_UP" "p=($COORD)"
# every alternative of the coordinate rule, under the C locale and a UTF-8
# locale with the same result: separators comma, semicolon and space (WKT),
# unit signs as one byte, as a UTF-8 sequence and absent, key form
COORD_WKT="$(printf 'POINT(-%s.5678 -%s.1234)' 41 42)"
COORD_SEMI="$(printf -- '-%s.1234;-%s.5678' 42 140)"
COORD_L1DEG="$(printf -- '%s.1234\260 S, %s.5678\260 W' 43 141)"
COORD_PRIME="$(printf -- '%s.1234\342\200\262 S %s.5678\342\200\262 W' 43 141)"
for loc in C C.UTF-8; do
    diff_for src/x.go "$COORD" "$COORD_SEMI" "$COORD_WKT" "$COORD_DEG" "$COORD_L1DEG" "$COORD_PRIME" \
        "$COORD_KV" "$COORD_KV_UP" "x=$COORD_SEMI;" > "$TMP/rule.diff"
    OUT="$(cd "$TMP" && LC_ALL="$loc" "$KIT/guard-scan" --format tsv --diff-file "$TMP/rule.diff" 2>&1)"
    expect_count 9 "${TAB}coordinate in public/private text src/x.go:" "coordinate rule alternatives ($loc)"
    printf 'fix: keep %s\n\nat %s\nand %s\n' "$COORD_WKT" "$COORD_SEMI" "$COORD_L1DEG" > "$TMP/cmsg"
    OUT="$(cd "$TMP" && LC_ALL="$loc" "$KIT/guard-scan" --format tsv --profile commit-message --text-file "$TMP/cmsg" 2>&1)"
    expect_out "coordinate${TAB}privacy${TAB}text${TAB}coordinate: 1:" "coordinate in a message, space form ($loc)"
    printf 'fix: keep\n\nat %s\n' "$COORD_PRIME" > "$TMP/cmsg"
    OUT="$(cd "$TMP" && LC_ALL="$loc" "$KIT/guard-scan" --format tsv --profile public-body --text-file "$TMP/cmsg" 2>&1)"
    expect_out "coordinate${TAB}privacy${TAB}text${TAB}coordinate: 3:" "coordinate in a text, prime signs ($loc)"
done
# a no-break space (U+00A0) as separator, after the comma or alone
COORD_NBSP="$(printf -- '-%s.1234,\302\240-%s.5678' 42 140)"
COORD_NBSP_ONLY="$(printf -- '%s.1234\302\240%s.5678' 42 140)"
for loc in C C.UTF-8; do
    diff_for src/x.go "$COORD_NBSP" "$COORD_NBSP_ONLY" > "$TMP/rule.diff"
    OUT="$(cd "$TMP" && LC_ALL="$loc" "$KIT/guard-scan" --format tsv --diff-file "$TMP/rule.diff" 2>&1)"
    expect_count 2 "${TAB}coordinate in public/private text src/x.go:" "coordinate with a no-break space separator ($loc)"
    printf 'fix: keep\n\nat %s\n' "$COORD_NBSP" > "$TMP/cmsg"
    OUT="$(cd "$TMP" && LC_ALL="$loc" "$KIT/guard-scan" --format tsv --profile commit-message --text-file "$TMP/cmsg" 2>&1)"
    expect_out "coordinate${TAB}privacy${TAB}text${TAB}coordinate: 3:" "coordinate with a no-break space in a message ($loc)"
done
check_rule "sensitive filename in public/private text" src/x.go "morning.$E_GPX" "a/ride.${E_FIT_UP}" "scan.$E_PDF," "\"x-1.$E_PNG\""
check_rule "private tag marker in public/private text" AGENTS.md "see #zzhome" "Tags: zz" "(#zz)" "TAG: zz" \
    "see #$(printf '\303\274')ber"
check_rule "local/private detail in" src/y.go "C:\\$(printf 'user%s' s)\\zzuser" "/$(printf 'HO%s' ME)/zzuser" \
    "/$(printf 'ho%s' me)/$(printf '\303\274')ser"
check_rule "internal path in public text" CHANGELOG.md "see $PLANS_DIR/x.md" "moved to $PRIV/" "under .claude/x" \
    "in .superpowers/x" "see memory/x.md" "see ideas/x.md"
check_rule "internal workflow wording in public text" README.md "done in $WF_WORD" "fixed $WF_REVIEW notes" "open findings" \
    "$(printf 'tas%s' k) 4 done" "$(printf 'pla%s' n) zz-x" "$(printf 'spe%s' c) zz-y" "$(printf 'kritike%s' r) notes"
check_rule "third-party platform framing in public text" docs/documentation/a.md "inspired by Zz" "zeros per Zz Thing standard"
check_rule "agent/model name in public text" README.md "made with $AGENT_A" "ran $AGENT_B tests"
check_rule "private tag marker in public text" docs/documentation/a.md "see #zz" "tag: x" "[#zz](#anchor)"
# negative examples stay quiet
diff_for docs/documentation/a.md "[Intro](#intro)" "*Last updated: 2026-01-01 ($AGENT_B)*" "an S3-compatible store" \
    "[Gr$(printf '\303\274')n](#gr$(printf '\303\274')n)" > "$TMP/rule.diff"
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/rule.diff"
expect_status 0 "negative examples"

# legacy diff file with a quoted non-ASCII path
printf 'diff --git "a/docs/documentation/t\\303\\244t.md" "b/docs/documentation/t\\303\\244t.md"\n--- /dev/null\n+++ "b/docs/documentation/t\\303\\244t.md"\n@@ -0,0 +1 @@\n+x %s\n' "$COORD" > "$TMP/quoted.diff"
tsv_in "$TMP" "$KIT/public-content-guard" --diff-file "$TMP/quoted.diff"
OUT="$(cat "$TMP/stderr")"
expect_out "coordinate in public/private text docs/documentation/t$(printf '\303\244')t.md:1:" "legacy diff with a quoted path"

# ===========================================================================
# 5. Redaction and report mode
# ===========================================================================
RRD="$TMP/rrd"
new_repo "$RRD"
mkdir -p "$RRD/src" "$RRD/docs/documentation"
printf 'a %s\n' "$COORD" > "$RRD/src/zzprivacypath.go"
printf 'b %s\n' "$HOME_PATH" > "$RRD/src/zzprivacypath2.go"
printf 'done in %s\n' "$WF_WORD" > "$RRD/docs/documentation/zzwording.md"
git -C "$RRD" add -A
for fmt in human tsv hook; do
    run_in "$RRD" "$KIT/guard-scan" --staged --redact --format "$fmt"
    expect_status 1 "redacted scan ($fmt)"
    expect_no_out "${COORD%%,*}" "redacted $fmt output: coordinate"
    expect_no_out "zzuser" "redacted $fmt output: local path"
    expect_no_out "zzprivacypath" "redacted $fmt output: path of a privacy finding"
    expect_out "zzwording.md:1: done in $WF_WORD" "redacted $fmt output keeps wording findings"
done
git -C "$RRD" commit -q -m redact
run_in "$RRD" "$KIT/guard-scan" --redact --range 'HEAD^!'
expect_out "commit $(git -C "$RRD" rev-parse HEAD)" "redacted range output names the commit"
expect_no_out "zzprivacypath" "redacted range output"
RRD_REP="$RRD/.git/skadia-guard/reports"
mkdir -p "$RRD_REP"
run_in "$RRD" "$KIT/guard-scan" --report "$RRD_REP/r.txt" --range 'HEAD^!'
expect_status 0 "report mode does not block"
if [ -f "$RRD_REP/r.txt" ] && [ "$(stat -c %a "$RRD_REP/r.txt" 2>/dev/null || stat -f %Lp "$RRD_REP/r.txt")" = "600" ]; then
    ok
else
    bad "report file missing or not mode 0600"
fi
OUT="$(cat "$RRD_REP/r.txt" 2>/dev/null)"
expect_out "zzprivacypath.go:1:" "report holds the findings"
printf 'clean\n' > "$RRD/clean.txt"
git -C "$RRD" add clean.txt && git -C "$RRD" commit -q -m clean
run_in "$RRD" "$KIT/guard-scan" --redact --range 'HEAD~2..HEAD'
expect_out "finding(s) in 1 of 2 scanned commit(s)" "summary line counts the commits with findings and the scanned commits"
printf 'r1\000\000\000fix: at %s\000r2\000\000\000fix: clean\000r3\000\000\000fix: clean too\000' "$COORD" > "$TMP/sumrec"
run_in "$RRD" "$KIT/guard-scan" --profile commit-message --records "$TMP/sumrec"
expect_out "finding(s) in 1 of 3 record(s)" "summary line counts the records"
# wording and privacy content on the same line: the wording finding loses
# its line text and path too; a wording finding on a clean line of the same
# file keeps line and text but not the path; one in another file keeps all
R6R="$TMP/r6r"
new_repo "$R6R"
printf '%s tested at %s near %s\n%s plain\n' "$WF_WORD" "$COORD" "$HOME_PATH" "$WF_WORD" > "$R6R/CHANGELOG.md"
mkdir -p "$R6R/docs/documentation"
printf 'other %s\n' "$WF_WORD" > "$R6R/docs/documentation/zzother.md"
git -C "$R6R" add -A
for fmt in human tsv hook; do
    run_in "$R6R" "$KIT/guard-scan" --staged --redact --format "$fmt"
    expect_status 1 "same-line redaction ($fmt)"
    expect_no_out "${COORD%%,*}" "same-line redaction ($fmt): coordinate"
    expect_no_out "zzuser" "same-line redaction ($fmt): local path"
    expect_no_out "CHANGELOG.md" "same-line redaction ($fmt): no path of the file with privacy content"
    expect_out "[path redacted: the file holds a privacy finding]:2: $WF_WORD plain" "same-line redaction ($fmt): a clean line of that file keeps line and text"
    expect_out "zzother.md:1: other $WF_WORD" "same-line redaction ($fmt): another file keeps its path"
done
tsv_in "$R6R" "$KIT/guard-scan" --staged --redact --format tsv
expect_out "workflow-wording${TAB}wording${TAB}staged${TAB}workflow-wording (details redacted" "same-line redaction keeps the rule"
git -C "$R6R" commit -q --no-verify -m "docs: mixed"
tsv_in "$R6R" "$KIT/guard-scan" --redact --format tsv --range 'HEAD^!'
expect_no_out "CHANGELOG.md" "same-file redaction (range): no path of the file with privacy content"
expect_out "[path redacted: the file holds a privacy finding]:2: $WF_WORD plain" "same-file redaction (range): line and text kept"
expect_out "zzother.md:1: other $WF_WORD" "same-file redaction (range): another file keeps its path"
printf 'docs: %s at %s\n' "$WF_WORD" "$COORD" > "$TMP/mixmsg"
printf 'docs: %s alone\n' "$WF_WORD" > "$TMP/wfmsg"
for prof in commit-message public-body; do
    run_in "$R6R" "$KIT/guard-scan" --profile "$prof" --text-file "$TMP/mixmsg" --redact
    expect_status 1 "same-text redaction ($prof)"
    expect_no_out "${COORD%%,*}" "same-text redaction ($prof): coordinate"
    expect_no_out "$WF_WORD" "same-text redaction ($prof): wording line hidden"
    expect_out "workflow-wording (details redacted" "same-text redaction ($prof): rule kept"
    run_in "$R6R" "$KIT/guard-scan" --profile "$prof" --text-file "$TMP/wfmsg" --redact
    expect_out "1:docs: $WF_WORD alone" "same-text redaction ($prof): a clean text keeps its detail"
done
printf 'c1\000\000\000docs: %s at %s\000c2\000\000\000docs: %s alone\000' "$WF_WORD" "$COORD" "$WF_WORD" > "$TMP/mixrec"
tsv_in "$R6R" "$KIT/guard-scan" --format tsv --profile commit-message --records "$TMP/mixrec" --redact
expect_no_out "${COORD%%,*}" "same-record redaction: coordinate"
expect_out "workflow-wording${TAB}wording${TAB}c1${TAB}workflow-wording (details redacted" "same-record redaction: record with privacy content"
expect_out "workflow-wording${TAB}wording${TAB}c2${TAB}workflow term: 1:docs: $WF_WORD alone" "same-record redaction: other record keeps its detail"

# ===========================================================================
# 6. Strict mode
# ===========================================================================
R7="$TMP/r7"
new_repo "$R7"
mkdir -p "$R7/src"
printf 'clean\n' > "$R7/src/c.txt"
git -C "$R7" add -A
printf 'docs: add notes\n' > "$TMP/msg"
strict_setup "$R7"
run_in "$R7" "$KIT/guard-scan" --staged
expect_status 0 "strict mode, clean"
for var in SKADIA_PUBLIC_CONTENT_GUARD SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS \
    SKADIA_COMMIT_MSG_PRIVATE_PATTERNS SKADIA_COMMIT_MSG_HOOK; do
    run_in "$R7" env "$var=" "$KIT/guard-scan" --staged
    expect_status 2 "strict mode refuses $var (guard-scan)"
    expect_out "strict mode" "strict refusal message for $var"
    run_in "$R7" env "$var=/dev/null" "$KIT/pre-commit"
    expect_status 2 "strict mode refuses $var (pre-commit)"
    run_in "$R7" env "$var=/dev/null" "$KIT/commit-msg" "$TMP/msg"
    expect_status 2 "strict mode refuses $var (commit-msg)"
done
mkdir -p "$R7/.githooks"
printf 'SIZE_THRESHOLD_KB=999999\n' > "$R7/.githooks/config.local.sh"
run_in "$R7" "$KIT/guard-scan" --staged
expect_status 2 "strict mode refuses config.local.sh (guard-scan)"
run_in "$R7" "$KIT/pre-commit"
expect_status 2 "strict mode refuses config.local.sh (pre-commit)"
run_in "$R7" "$KIT/commit-msg" "$TMP/msg"
expect_status 2 "strict mode refuses config.local.sh (commit-msg)"
diff_for src/x.go "clean" > "$TMP/clean.diff"
run_in "$R7" "$KIT/public-content-guard" --diff-file "$TMP/clean.diff"
expect_status 2 "strict mode refuses config.local.sh (public-content-guard)"
# strict mode is read from the repository's own config file: overrides on
# the command line, in the environment or in a worktree config are refused
printf 'exit 0\n' > "$R7/.githooks/config.local.sh"
printf 'notes %s\n' "$HOME_PATH" > "$R7/CHANGELOG.md"
git -C "$R7" add CHANGELOG.md
run_in "$R7" env GIT_CONFIG_PARAMETERS="'skadia.guard.strict'='false'" "$KIT/guard-scan" --check-env
expect_status 2 "strict mode: command-line override is refused"
expect_out "read from" "strict mode: override message"
run_in "$R7" env GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=skadia.guard.strict GIT_CONFIG_VALUE_0=false "$KIT/guard-scan" --staged
expect_status 2 "strict mode: environment override is refused"
run_in "$R7" env GIT_CONFIG_PARAMETERS="'Skadia.Guard.Strict'='false'" "$KIT/guard-scan" --staged
expect_status 2 "strict mode: override in another case is refused"
git -C "$R7" config extensions.worktreeConfig true
git -C "$R7" config --worktree skadia.guard.strict false
run_in "$R7" "$KIT/guard-scan" --staged
expect_status 2 "strict mode: worktree config override is refused"
git -C "$R7" config --worktree --unset skadia.guard.strict
git -C "$R7" config --unset extensions.worktreeConfig
git -C "$R7" config core.hooksPath "$KIT"
run_in "$R7" git -c skadia.guard.strict=false commit -q -m "docs: add notes"
if [ "$ST" -ne 0 ] && [ -n "$(git -C "$R7" diff --cached --name-only)" ]; then ok; else bad "strict mode: commit with a -c override went through"; show; fi
git -C "$R7" config --unset core.hooksPath
git -C "$R7" rm -q --cached CHANGELOG.md && rm -f "$R7/CHANGELOG.md"
printf 'SIZE_THRESHOLD_KB=999999\n' > "$R7/.githooks/config.local.sh"
git -C "$R7" config skadia.guard.strict false
run_in "$R7" env SKADIA_COMMIT_MSG_PRIVATE_PATTERNS=/dev/null "$KIT/commit-msg" "$TMP/msg"
expect_status 0 "override variables work outside strict mode"
run_in "$R7" "$KIT/guard-scan" --staged
expect_status 0 "config.local.sh is used outside strict mode"
git -C "$R7" config skadia.guard.strict maybe
run_in "$R7" "$KIT/guard-scan" --staged
expect_status 2 "invalid strict value is an error"
git -C "$R7" config --unset skadia.guard.strict
rm -f "$R7/.githooks/config.local.sh"

# strict mode with an installed set-up (skadia.guard.installRecord): a
# core.hooksPath in any scope makes git skip the installed kit
R7U="$TMP/r7u"
new_repo "$R7U"
strict_setup "$R7U"
[ -n "$R7U" ] && [ -d "$R7U/.git" ] || { echo "test.sh: scratch repository missing: '$R7U'" >&2; exit 2; }
git -C "$R7U" config skadia.guard.installRecord true
run_in "$R7U" "$KIT/guard-scan" --check-env
expect_status 0 "installed set-up without core.hooksPath"
git -C "$R7U" config core.hooksPath "$KIT"
run_in "$R7U" "$KIT/guard-scan" --check-env
expect_status 2 "installed set-up: a local core.hooksPath is refused"
expect_out "core.hooksPath is set (local file:" "installed set-up: the message names scope and file"
expect_out "install-guard.sh --doctor" "installed set-up: the message names the fix"
run_in "$R7U" "$KIT/guard-scan" --staged
expect_status 2 "installed set-up: a local core.hooksPath stops a scan"
run_in "$R7U" "$KIT/pre-commit"
expect_status 2 "installed set-up: a local core.hooksPath stops pre-commit"
run_in "$R7U" "$KIT/commit-msg" "$TMP/msg"
expect_status 2 "installed set-up: a local core.hooksPath stops commit-msg"
git -C "$R7U" config --unset core.hooksPath
run_in "$R7U" env GIT_CONFIG_PARAMETERS="'core.hooksPath'='/dev/null'" "$KIT/guard-scan" --check-env
expect_status 2 "installed set-up: core.hooksPath on the command line is refused"
run_in "$R7U" env GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.hooksPath GIT_CONFIG_VALUE_0=/dev/null "$KIT/guard-scan" --check-env
expect_status 2 "installed set-up: core.hooksPath in the environment is refused"
printf '[core]\n    hooksPath = /dev/null\n' > "$TMP/gitconfig-hp"
cat "$GIT_CONFIG_GLOBAL" >> "$TMP/gitconfig-hp"
run_in "$R7U" env GIT_CONFIG_GLOBAL="$TMP/gitconfig-hp" "$KIT/guard-scan" --check-env
expect_status 2 "installed set-up: a global core.hooksPath is refused"
expect_out "core.hooksPath is set (global file:" "installed set-up: global scope named"
run_in "$R7U" "$KIT/guard-scan" --check-env
expect_status 0 "installed set-up: clean again after removing core.hooksPath"
git -C "$R7U" config skadia.guard.strict false
run_in "$R7U" env GIT_CONFIG_GLOBAL="$TMP/gitconfig-hp" "$KIT/guard-scan" --check-env
expect_status 0 "installed set-up outside strict mode: core.hooksPath is not checked"
git -C "$R7U" config skadia.guard.strict true
git -C "$R7U" config --unset skadia.guard.installRecord
run_in "$R7U" env GIT_CONFIG_GLOBAL="$TMP/gitconfig-hp" "$KIT/guard-scan" --check-env
expect_status 0 "strict mode without an install record: core.hooksPath is not checked"

# ===========================================================================
# 7. Missing engine, engine errors, kit location
# ===========================================================================
NOENG="$TMP/kit-noengine"
mkdir -p "$NOENG"
cp -p "$KIT"/* "$NOENG/"
rm -f "$NOENG/guard-scan"
run_in "$R7" "$NOENG/pre-commit"
expect_status 2 "missing engine: pre-commit"
run_in "$R7" "$NOENG/public-content-guard" --diff-file "$TMP/clean.diff"
expect_status 2 "missing engine: public-content-guard"

# pre-commit: git errors are hook errors, not a clean result
RPC="$TMP/rpc"
new_repo "$RPC"
printf 'clean\n' > "$RPC/c.txt"
git -C "$RPC" add c.txt
REAL_GIT="$(command -v git)"
mkdir -p "$TMP/git-nonames" "$TMP/git-notop"
printf '#!/bin/sh\n[ "$*" = "diff --cached --name-only --ignore-submodules=none" ] && exit 128\nexec "%s" "$@"\n' "$REAL_GIT" > "$TMP/git-nonames/git"
printf '#!/bin/sh\n[ "$*" = "rev-parse --show-toplevel" ] && exit 128\nexec "%s" "$@"\n' "$REAL_GIT" > "$TMP/git-notop/git"
chmod +x "$TMP/git-nonames/git" "$TMP/git-notop/git"
run_in "$RPC" env PATH="$TMP/git-nonames:$PATH" "$KIT/pre-commit"
expect_status 2 "pre-commit: a failing staged-names query is a hook error"
run_in "$RPC" env PATH="$TMP/git-notop:$PATH" "$KIT/pre-commit"
expect_status 2 "pre-commit: a failing work-tree query is a hook error"
run_in "$RPC" "$KIT/pre-commit"
expect_status 0 "pre-commit: control run passes"
# strict mode for gitleaks comes from the repository's config file only:
# the key in the global config does not switch it on
printf '[skadia "guard"]\n    strict = true\n' > "$TMP/gitconfig-strict"
cat "$GIT_CONFIG_GLOBAL" >> "$TMP/gitconfig-strict"
mkdir -p "$TMP/stubs-nogl6"
for tool in shellcheck actionlint zizmor hadolint; do cp -p "$TMP/stubs/$tool" "$TMP/stubs-nogl6/"; done
run_in "$RPC" env GIT_CONFIG_GLOBAL="$TMP/gitconfig-strict" PATH="$TMP/stubs-nogl6:/usr/bin:/bin" "$KIT/pre-commit"
expect_status 0 "pre-commit: strict mode in the global config is not read"
# the linter runs on every staged hook script, pre-push and gh-guard included
mkdir -p "$TMP/stubs-sclog" "$RPC/.githooks"
cp -p "$TMP/stubs"/* "$TMP/stubs-sclog/"
printf '#!/bin/sh\nprintf "%%s\\n" "$@" >> "%s"\nexit 0\n' "$TMP/sc.log" > "$TMP/stubs-sclog/shellcheck"
chmod +x "$TMP/stubs-sclog/shellcheck"
for h in pre-push gh-guard; do printf '#!/bin/sh\nexit 0\n' > "$RPC/.githooks/$h"; done
git -C "$RPC" add .githooks
: > "$TMP/sc.log"
run_in "$RPC" env PATH="$TMP/stubs-sclog:$PATH" "$KIT/pre-commit"
OUT="$(cat "$TMP/sc.log")"
expect_out ".githooks/pre-push" "pre-commit: shellcheck covers pre-push"
expect_out ".githooks/gh-guard" "pre-commit: shellcheck covers gh-guard"

# Check 15: gofmt on the staged version of added or changed Go files under
# services/api/. A stand-in reads the source from standard input and logs
# every call: "zzunformatted" marks unformatted source, "zzsyntax" a parse
# error.
mkdir -p "$TMP/gf-bin"
cat > "$TMP/gf-bin/gofmt" <<'EOF'
#!/bin/sh
[ "$#" -eq 1 ] && [ "$1" = -l ] || { echo "gofmt stand-in: unexpected arguments: $*" >&2; exit 9; }
src=$(cat; echo .) || exit 9
printf 'gofmt call\n%s\n' "${src%.}" >> "$GF_LOG"
case "$src" in
    *zzsyntax*) echo "<standard input>:2:1: expected declaration, found zzsyntax" >&2; exit 2 ;;
    *zzunformatted*) echo "<standard input>" ;;
esac
exit 0
EOF
chmod +x "$TMP/gf-bin/gofmt"
GF_N=0
# gf_repo: a new repository in GF with one committed formatted Go file.
gf_repo() {
    GF_N=$((GF_N + 1))
    GF="$TMP/gf$GF_N"
    new_repo "$GF"
    mkdir -p "$GF/services/api"
    printf 'package api\n' > "$GF/services/api/keep.go"
    git -C "$GF" add services/api/keep.go
    git -C "$GF" commit -q --no-verify -m keep
}
# gf_put <path> <content>: writes and stages a file in GF.
gf_put() {
    mkdir -p "$GF/$(dirname -- "$1")"
    printf '%s\n' "$2" > "$GF/$1"
    git -C "$GF" add -- "$1"
}
# gf_run: pre-commit in GF with the stand-in first.
gf_run() {
    : > "$TMP/gf.log"
    run_in "$GF" env GF_LOG="$TMP/gf.log" PATH="$TMP/gf-bin:$PATH" "$KIT/pre-commit"
}
gf_calls() { # gf_calls <n> <description>
    local n
    n=$(command grep -c '^gofmt call$' "$TMP/gf.log")
    if [ "$n" -eq "$1" ]; then ok; else bad "$2: $n gofmt calls, expected $1"; fi
}

gf_repo
gf_put services/api/internal/x/a.go 'package x // zzunformatted'
gf_run
expect_status 1 "gofmt: an unformatted file blocks the commit"
expect_out "not formatted: services/api/internal/x/a.go" "gofmt: the file is named"
expect_out "gofmt -w services/api/internal/x/a.go" "gofmt: the fix command is named"
expect_out "git add services/api/internal/x/a.go" "gofmt: the staging command is named"
expect_no_out "potentially sensitive" "gofmt: not reported as a privacy finding"
gf_calls 1 "gofmt: one call for one file"

gf_repo
gf_put services/api/b.go 'package api // formatted'
gf_put services/api/b_test.go 'package api // formatted test'
gf_run
expect_status 0 "gofmt: formatted files pass"
expect_no_out "gofmt" "gofmt: no message for formatted files"
gf_calls 2 "gofmt: each staged file is checked"

gf_repo
gf_put tools/c.go 'package tools // zzunformatted'
gf_put services/apiextra/c.go 'package apiextra // zzunformatted'
gf_put services/web/c.go 'package web // zzunformatted'
gf_put services/api/c.txt 'zzunformatted'
gf_put services/api/c.gotmpl 'zzunformatted'
gf_run
expect_status 0 "gofmt: files outside services/api/ and other suffixes pass"
gf_calls 0 "gofmt: files outside services/api/ are not checked"

gf_repo
gf_put services/api/d.go 'package api // zzunformatted'
git -C "$GF" commit -q --no-verify -m unformatted
git -C "$GF" rm -q services/api/d.go
gf_run
expect_status 0 "gofmt: a deleted file passes"
gf_calls 0 "gofmt: a deleted file is not checked"

gf_repo
git -C "$GF" mv services/api/keep.go services/api/moved.go
printf 'package api // zzunformatted\n' > "$GF/services/api/moved.go"
git -C "$GF" add services/api/moved.go
gf_run
expect_status 1 "gofmt: a renamed and changed file is checked"
expect_out "not formatted: services/api/moved.go" "gofmt: the new name is named"
expect_no_out "keep.go" "gofmt: the old name is not named"
gf_calls 1 "gofmt: only the new name is checked"

# A rename without a change counts as an added file.
gf_repo
gf_put services/api/old.go 'package api // zzunformatted'
git -C "$GF" commit -q --no-verify -m unformatted
git -C "$GF" mv services/api/old.go services/api/new.go
gf_run
expect_status 1 "gofmt: a renamed file is checked as added"
expect_out "not formatted: services/api/new.go" "gofmt: the renamed file is named"

# Partially staged: the staged version counts, not the work tree.
gf_repo
printf 'package api\n\n// staged\n' > "$GF/services/api/keep.go"
git -C "$GF" add services/api/keep.go
printf 'package api\n\n// staged\n// zzunformatted\n' > "$GF/services/api/keep.go"
gf_run
expect_status 0 "gofmt: an error only in the unstaged part passes"
gf_calls 1 "gofmt: the partially staged file is checked"
OUT="$(cat "$TMP/gf.log")"
expect_out "// staged" "gofmt: the stand-in got the staged version"
expect_no_out "zzunformatted" "gofmt: the stand-in did not get the work tree version"
printf 'package api\n\n// zzunformatted\n' > "$GF/services/api/keep.go"
git -C "$GF" add services/api/keep.go
printf 'package api\n\n// fixed in the work tree only\n' > "$GF/services/api/keep.go"
gf_run
expect_status 1 "gofmt: an error only in the staged part blocks"
expect_out "stage only the intended parts" "gofmt: hint for partially staged files"

gf_repo
gf_put services/api/h.go 'package api zzsyntax'
gf_run
expect_status 1 "gofmt: a parse error blocks the commit"
expect_out "gofmt reports an error in services/api/h.go:" "gofmt: the failing file is named"
expect_out "services/api/h.go:2:1: expected declaration" "gofmt: gofmt's message names the path"
expect_no_out "<standard input>" "gofmt: no placeholder name"
expect_no_out "gofmt -w" "gofmt: no format command for a parse error"

gf_repo
gf_put "services/api/sub dir/q.go" 'package sub // zzunformatted'
gf_run
expect_status 1 "gofmt: a path with a space"
expect_out 'gofmt -w services/api/sub\ dir/q.go' "gofmt: the fix command quotes the path"

# Only regular files: a link and a dot file are skipped, as by gofmt -l <dir>.
gf_repo
ln -s zzunformatted.txt "$GF/services/api/l.go"
git -C "$GF" add services/api/l.go
gf_put services/api/.hidden.go 'package api // zzunformatted'
gf_run
expect_status 0 "gofmt: a link and a dot file pass"
gf_calls 0 "gofmt: a link and a dot file are not checked"

# A file that becomes a regular file is checked.
gf_repo
ln -s keep.go "$GF/services/api/t.go"
git -C "$GF" add services/api/t.go
git -C "$GF" commit -q --no-verify -m link
rm "$GF/services/api/t.go"
gf_put services/api/t.go 'package api // zzunformatted'
gf_run
expect_status 1 "gofmt: a link replaced by a file is checked"
expect_out "not formatted: services/api/t.go" "gofmt: the type-changed file is named"

# Privacy and format findings are reported in their own blocks.
gf_repo
gf_put services/api/p.go "package api // zzunformatted $HOME_PATH"
gf_run
expect_status 1 "gofmt: privacy and format findings together"
expect_out "fails the gofmt check" "gofmt: own block beside a privacy finding"
expect_out "potentially sensitive" "gofmt: the privacy block stays"

# Without gofmt: a notice and the commit proceeds, in strict mode as well.
NOGF_PATH=""
NOGF_I=0
IFS=: read -r -a nogf_dirs <<< "$PATH"
for d in "${nogf_dirs[@]}"; do
    [ -n "$d" ] || continue
    if [ -e "$d/gofmt" ]; then
        NOGF_I=$((NOGF_I + 1))
        mkdir -p "$TMP/nogf/$NOGF_I"
        for f in "$d"/*; do
            [ "${f##*/}" = gofmt ] || ln -s "$f" "$TMP/nogf/$NOGF_I/"
        done
        d="$TMP/nogf/$NOGF_I"
    fi
    NOGF_PATH="${NOGF_PATH:+$NOGF_PATH:}$d"
done
if PATH="$NOGF_PATH" command -v gofmt >/dev/null 2>&1; then
    bad "gofmt: test set-up still finds gofmt"
fi
gf_repo
gf_put services/api/m.go 'package api // zzunformatted'
run_in "$GF" env PATH="$NOGF_PATH" "$KIT/pre-commit"
expect_status 0 "gofmt: missing gofmt lets the commit pass"
expect_out "gofmt not found in PATH" "gofmt: missing gofmt gives a notice"
gf_repo
strict_setup "$GF"
gf_put services/api/m.go 'package api // zzunformatted'
run_in "$GF" env PATH="$NOGF_PATH" "$KIT/pre-commit"
expect_status 0 "gofmt: missing gofmt in strict mode lets the commit pass"
expect_out "gofmt not found in PATH" "gofmt: missing gofmt in strict mode gives a notice"
gf_put services/api/m.go 'package api // still zzunformatted'
gf_run
expect_status 1 "gofmt: strict mode with gofmt still checks"

# git errors are hook errors.
mkdir -p "$TMP/git-gfraw" "$TMP/git-gfblob"
printf '#!/bin/sh\ncase "$*" in "diff --cached --raw -z"*) exit 128 ;; esac\nexec "%s" "$@"\n' "$REAL_GIT" > "$TMP/git-gfraw/git"
printf '#!/bin/sh\ncase "$*" in "cat-file blob "*) exit 128 ;; esac\nexec "%s" "$@"\n' "$REAL_GIT" > "$TMP/git-gfblob/git"
# A read that breaks off after part of the file: gofmt sees cut-off source.
mkdir -p "$TMP/git-gfcut"
printf '#!/bin/sh\ncase "$*" in "cat-file blob "*) echo "package api zzsyntax"; exit 128 ;; esac\nexec "%s" "$@"\n' "$REAL_GIT" > "$TMP/git-gfcut/git"
chmod +x "$TMP/git-gfraw/git" "$TMP/git-gfblob/git" "$TMP/git-gfcut/git"
gf_repo
gf_put services/api/g.go 'package api // formatted'
run_in "$GF" env GF_LOG="$TMP/gf.log" PATH="$TMP/git-gfraw:$TMP/gf-bin:$PATH" "$KIT/pre-commit"
expect_status 2 "gofmt: a failing staged-files query is a hook error"
run_in "$GF" env GF_LOG="$TMP/gf.log" PATH="$TMP/git-gfblob:$TMP/gf-bin:$PATH" "$KIT/pre-commit"
expect_status 2 "gofmt: an unreadable staged file is a hook error"
expect_out "cannot read the staged services/api/g.go" "gofmt: the unreadable file is named"
run_in "$GF" env GF_LOG="$TMP/gf.log" PATH="$TMP/git-gfcut:$TMP/gf-bin:$PATH" "$KIT/pre-commit"
expect_status 2 "gofmt: a read that breaks off is a hook error, not a syntax error"
expect_out "cannot read the staged services/api/g.go" "gofmt: the cut-off file is named"
gf_run
expect_status 0 "gofmt: control run passes"
# Checks 11-14 and the tsc gate select their files from one staged-files
# query: added, modified and type-changed regular files, rename detection
# off, so a file renamed and edited in one commit is linted under its new
# name. Stand-ins log "<tool>:<argument>" for every argument.
mkdir -p "$TMP/lr-bin"
for tool in actionlint zizmor hadolint shellcheck; do
    cat > "$TMP/lr-bin/$tool" <<'LREOF'
#!/bin/sh
for a in "$@"; do printf '%s:%s\n' "${0##*/}" "$a" >> "$LR_LOG"; done
exit 0
LREOF
    chmod +x "$TMP/lr-bin/$tool"
done
LR_N=0
# lr_repo: a new repository in LR with one committed workflow, Dockerfile,
# shell script and TypeScript file; the compiler stand-in logs "tsc".
lr_repo() {
    LR_N=$((LR_N + 1))
    LR="$TMP/lr$LR_N"
    new_repo "$LR"
    mkdir -p "$LR/.github/workflows" "$LR/docker" "$LR/scripts" "$LR/frontend/src" "$LR/frontend/node_modules/.bin"
    printf 'name: old\non: push\njobs: {}\n' > "$LR/.github/workflows/old.yml"
    printf 'FROM scratch\n' > "$LR/docker/Dockerfile.old"
    printf '#!/bin/sh\nexit 0\n' > "$LR/scripts/old.sh"
    printf 'export const a = 1;\n' > "$LR/frontend/src/old.ts"
    printf '#!/bin/sh\necho tsc >> "$LR_LOG"\nexit 0\n' > "$LR/frontend/node_modules/.bin/tsc"
    chmod +x "$LR/frontend/node_modules/.bin/tsc"
    printf 'node_modules/\n' >> "$LR/.git/info/exclude"
    git -C "$LR" add .github docker scripts frontend
    git -C "$LR" commit -q --no-verify -m linters
}
# lr_run [pre-commit path]: the hook in LR with the stand-ins first. OUT is
# the stand-ins' log; the hook's own output goes to $TMP/lr.hook and is
# shown with a failing case.
lr_run() {
    : > "$TMP/lr.log"
    run_in "$LR" env LR_LOG="$TMP/lr.log" PATH="$TMP/lr-bin:$PATH" "${1:-$KIT/pre-commit}"
    printf '%s\n' "$OUT" > "$TMP/lr.hook"
    SHOW_EXTRA="$TMP/lr.hook"
    local status="$ST"
    OUT="$(cat "$TMP/lr.log")"
    ST="$status"
}
# lr_rename_edit: the four files renamed and changed in the index.
lr_rename_edit() {
    git -C "$LR" mv .github/workflows/old.yml .github/workflows/new.yml
    git -C "$LR" mv docker/Dockerfile.old docker/Dockerfile.new
    git -C "$LR" mv scripts/old.sh scripts/new.sh
    git -C "$LR" mv frontend/src/old.ts frontend/src/new.ts
    printf 'name: new\non: push\njobs: {}\n' > "$LR/.github/workflows/new.yml"
    printf 'FROM scratch\nCMD ["true"]\n' > "$LR/docker/Dockerfile.new"
    printf '#!/bin/sh\nexit 1\n' > "$LR/scripts/new.sh"
    printf 'export const a = 2;\n' > "$LR/frontend/src/new.ts"
    git -C "$LR" add .github docker scripts frontend
}
lr_expect_new_linted() { # lr_expect_new_linted <description prefix>
    expect_status 0 "$1: the commit passes"
    expect_out "actionlint:.github/workflows/new.yml" "$1: the workflow goes to actionlint"
    expect_out "zizmor:.github/workflows/new.yml" "$1: the workflow goes to zizmor"
    expect_out "hadolint:docker/Dockerfile.new" "$1: the Dockerfile goes to hadolint"
    expect_out "shellcheck:scripts/new.sh" "$1: the shell script goes to shellcheck"
    expect_out "tsc" "$1: the TypeScript file runs the tsc gate"
    expect_no_out "old.yml" "$1: the old workflow name is not linted"
    expect_no_out "Dockerfile.old" "$1: the old Dockerfile name is not linted"
    expect_no_out "old.sh" "$1: the old script name is not linted"
}
# lr_pure_rename: the four files renamed without a change.
lr_pure_rename() {
    git -C "$LR" mv .github/workflows/old.yml .github/workflows/new.yml
    git -C "$LR" mv docker/Dockerfile.old docker/Dockerfile.new
    git -C "$LR" mv scripts/old.sh scripts/new.sh
    git -C "$LR" mv frontend/src/old.ts frontend/src/new.ts
}
# lr_links <name>: link entries (mode 120000) named <name>, staged.
lr_links() {
    ln -s old.yml "$LR/.github/workflows/$1.yml"
    ln -s Dockerfile.old "$LR/docker/Dockerfile.$1"
    ln -s old.sh "$LR/scripts/$1.sh"
    ln -s old.ts "$LR/frontend/src/$1.ts"
    git -C "$LR" add .github docker scripts frontend
}
# lr_unlink <name>: the link entries replaced by regular files, staged.
lr_unlink() {
    local f
    for f in ".github/workflows/$1.yml" "docker/Dockerfile.$1" "scripts/$1.sh" "frontend/src/$1.ts"; do
        rm -f -- "${LR:?}/$f"
        printf '%s\n' "# $f" > "$LR/$f"
    done
    git -C "$LR" add .github docker scripts frontend
}

lr_repo
lr_rename_edit
lr_run
lr_expect_new_linted "renamed and edited files"

# A rename without a change counts as an addition.
lr_repo
lr_pure_rename
lr_run
lr_expect_new_linted "renamed files"

# A copy: with diff.renames=copies git reports the new file as a copy of a
# changed file; it is linted under its name, and so is the changed original.
lr_repo
git -C "$LR" config diff.renames copies
cp "$LR/.github/workflows/old.yml" "$LR/.github/workflows/new.yml"
cp "$LR/docker/Dockerfile.old" "$LR/docker/Dockerfile.new"
cp "$LR/scripts/old.sh" "$LR/scripts/new.sh"
cp "$LR/frontend/src/old.ts" "$LR/frontend/src/new.ts"
printf '# edit\n' >> "$LR/.github/workflows/old.yml"
printf '# edit\n' >> "$LR/docker/Dockerfile.old"
printf '# edit\n' >> "$LR/scripts/old.sh"
printf '// edit\n' >> "$LR/frontend/src/old.ts"
git -C "$LR" add .github docker scripts frontend
if git -C "$LR" diff --cached --name-status | command grep -q '^C'; then ok; else bad "copies: the set-up shows no copy"; fi
lr_run
expect_status 0 "copies: the commit passes"
expect_out "actionlint:.github/workflows/new.yml" "copies: the copied workflow is linted"
expect_out "hadolint:docker/Dockerfile.new" "copies: the copied Dockerfile is linted"
expect_out "shellcheck:scripts/new.sh" "copies: the copied script is linted"
expect_out "shellcheck:scripts/old.sh" "copies: the changed original is linted"

# A file changed in place is linted as before.
lr_repo
printf 'name: old\non: push\njobs: {}\n# edit\n' > "$LR/.github/workflows/old.yml"
printf 'FROM scratch\n# edit\n' > "$LR/docker/Dockerfile.old"
printf '#!/bin/sh\n# edit\nexit 0\n' > "$LR/scripts/old.sh"
printf 'export const a = 3;\n' > "$LR/frontend/src/old.ts"
git -C "$LR" add .github docker scripts frontend
lr_run
expect_status 0 "linters: files changed in place pass"
expect_out "actionlint:.github/workflows/old.yml" "linters: a changed workflow is linted"
expect_out "hadolint:docker/Dockerfile.old" "linters: a changed Dockerfile is linted"
expect_out "shellcheck:scripts/old.sh" "linters: a changed script is linted"
expect_out "tsc" "linters: a changed TypeScript file runs the tsc gate"

# Deleted files are not linted.
lr_repo
git -C "$LR" rm -q .github/workflows/old.yml docker/Dockerfile.old scripts/old.sh frontend/src/old.ts
lr_run
expect_status 0 "linters: deleted files pass"
expect_count 0 "." "linters: nothing is linted for deleted files"

# Type change: a link replaced by a regular file is linted, for every kind.
lr_repo
lr_links lnk
git -C "$LR" commit -q --no-verify -m links
lr_unlink lnk
lr_run
expect_status 0 "type change: links replaced by files pass"
expect_out "actionlint:.github/workflows/lnk.yml" "type change: a workflow is linted"
expect_out "zizmor:.github/workflows/lnk.yml" "type change: a workflow goes to zizmor"
expect_out "hadolint:docker/Dockerfile.lnk" "type change: a Dockerfile is linted"
expect_out "shellcheck:scripts/lnk.sh" "type change: a script is linted"
expect_out "tsc" "type change: a TypeScript file runs the tsc gate"

# Links are not linted: new links, and files replaced by links.
lr_repo
lr_links new
rm -f -- "${LR:?}/.github/workflows/old.yml" "${LR:?}/scripts/old.sh"
ln -s ../../README.md "$LR/.github/workflows/old.yml"
ln -s ../README.md "$LR/scripts/old.sh"
git -C "$LR" add .github scripts
lr_run
expect_status 0 "links: link entries pass"
expect_count 0 "." "links: nothing is linted for link entries"

# Submodule entries are not linted either (the hook refuses them on its own).
lr_repo
LR_HEAD=$(git -C "$LR" rev-parse HEAD)
for f in .github/workflows/sub.yml docker/Dockerfile.sub scripts/sub.sh frontend/src/sub.ts; do
    git -C "$LR" update-index --add --cacheinfo "160000,$LR_HEAD,$f"
done
lr_run
expect_count 0 "." "submodules: nothing is linted for submodule entries"

# A failing staged-files query is a hook error, not a skipped check.
mkdir -p "$TMP/git-lrquery"
printf '#!/bin/sh\ncase "$*" in "diff --cached --raw -z"*) exit 128 ;; esac\nexec "%s" "$@"\n' "$REAL_GIT" > "$TMP/git-lrquery/git"
chmod +x "$TMP/git-lrquery/git"
lr_repo
lr_rename_edit
: > "$TMP/lr.log"
run_in "$LR" env LR_LOG="$TMP/lr.log" PATH="$TMP/git-lrquery:$TMP/lr-bin:$PATH" "$KIT/pre-commit"
expect_status 2 "linters: a failing staged-files query is a hook error"
expect_out "refusing to skip checks" "linters: the failing query is reported"
lr_run
expect_status 0 "linters: control run passes"

# Negative control: the previous hook (rename detection on, filters AM and
# ACMR) skips renamed and type-changed files. Only meaningful while the
# previous ref still carries that hook.
if git -C "$REPO_ROOT" show "$OLD_REF:.githooks/pre-commit" 2>/dev/null > "$TMP/lr-old-pre-commit" \
    && command grep -q 'staged_matching AM ' "$TMP/lr-old-pre-commit"; then
    LR_OLD="$TMP/lr-oldkit"
    mkdir -p "$LR_OLD"
    cp -p "$KIT"/* "$LR_OLD/"
    cp "$TMP/lr-old-pre-commit" "$LR_OLD/pre-commit"
    chmod +x "$LR_OLD/pre-commit"
    lr_repo
    lr_rename_edit
    lr_run "$LR_OLD/pre-commit"
    expect_no_out "actionlint:.github/workflows/new.yml" "negative control: a renamed and edited workflow is skipped"
    expect_no_out "zizmor:.github/workflows/new.yml" "negative control: a renamed and edited workflow skips zizmor"
    expect_no_out "hadolint:docker/Dockerfile.new" "negative control: a renamed and edited Dockerfile is skipped"
    expect_no_out "shellcheck:scripts/new.sh" "negative control: a renamed and edited script is skipped"
    lr_repo
    lr_pure_rename
    lr_run "$LR_OLD/pre-commit"
    expect_no_out "actionlint:.github/workflows/new.yml" "negative control: a renamed workflow is skipped"
    expect_no_out "shellcheck:scripts/new.sh" "negative control: a renamed script is skipped"
    lr_repo
    lr_links lnk
    git -C "$LR" commit -q --no-verify -m links
    lr_unlink lnk
    lr_run "$LR_OLD/pre-commit"
    expect_no_out "actionlint:.github/workflows/lnk.yml" "negative control: a type-changed workflow is skipped"
    expect_no_out "shellcheck:scripts/lnk.sh" "negative control: a type-changed script is skipped"
else
    echo "SKIP: negative control of the renamed-file linters (previous ref no longer carries the old hook)"
fi
SHOW_EXTRA=""
# Check 12 reads zizmor's exit status: 11-14 are findings, every other
# non-zero status is a failed scan. The stand-in prints a marker and exits
# with ZZ_EXIT.
mkdir -p "$TMP/zz-bin"
printf '#!/bin/sh\necho "zizmor stand-in output"\nexit "$ZZ_EXIT"\n' > "$TMP/zz-bin/zizmor"
chmod +x "$TMP/zz-bin/zizmor"
# zz_run <exit status> [pre-commit path]: the hook in a new repository with
# one changed workflow staged.
zz_run() {
    lr_repo
    printf 'name: old\non: push\njobs: {}\n# edit\n' > "$LR/.github/workflows/old.yml"
    git -C "$LR" add .github
    run_in "$LR" env ZZ_EXIT="$1" LR_LOG="$TMP/lr.log" PATH="$TMP/zz-bin:$TMP/lr-bin:$PATH" "${2:-$KIT/pre-commit}"
}
zz_run 0
expect_status 0 "zizmor: no findings pass"
expect_no_out "ZIZMOR" "zizmor: no findings, no message"
for zz_code in 11 12 13 14; do
    zz_run "$zz_code"
    expect_status 1 "zizmor: exit $zz_code blocks"
    expect_out "ZIZMOR: GHA security findings above" "zizmor: exit $zz_code is reported as findings"
    expect_out "zizmor stand-in output" "zizmor: exit $zz_code shows the tool output"
    expect_no_out "scan inconclusive" "zizmor: exit $zz_code is not a failed scan"
done
for zz_code in 1 2 3 10; do
    zz_run "$zz_code"
    expect_status 1 "zizmor: exit $zz_code blocks"
    expect_out "ZIZMOR: tool exited with status $zz_code — scan inconclusive" "zizmor: exit $zz_code is a failed scan"
    expect_no_out "GHA security findings" "zizmor: exit $zz_code is not reported as findings"
done
# Negative control: the previous hook passed the names through xargs, which
# turns exit 12 into 123, so findings were reported as a failed scan.
if git -C "$REPO_ROOT" show "$OLD_REF:.githooks/pre-commit" 2>/dev/null > "$TMP/zz-old-pre-commit" \
    && command grep -q 'xargs -r zizmor' "$TMP/zz-old-pre-commit"; then
    ZZ_OLD="$TMP/zz-oldkit"
    mkdir -p "$ZZ_OLD"
    cp -p "$KIT"/* "$ZZ_OLD/"
    cp "$TMP/zz-old-pre-commit" "$ZZ_OLD/pre-commit"
    chmod +x "$ZZ_OLD/pre-commit"
    zz_run 12 "$ZZ_OLD/pre-commit"
    expect_out "ZIZMOR: tool exited with status 123 — scan inconclusive" "negative control: the xargs path reports zizmor findings as exit 123"
    expect_no_out "GHA security findings" "negative control: the xargs path misses the findings message"
else
    echo "SKIP: negative control of the zizmor exit codes (previous ref no longer passes the names through xargs)"
fi
# Checks 11-14 lint the staged blobs in a temporary copy that mirrors the
# repository paths, not the work tree files. One stand-in for all four
# linters logs "<tool>:<name>" for every file argument it can read in its
# directory, logs the configuration files named in SL_CFG as
# "cfg:<name>:<content>", reports "<its directory>/<name>:1:1: BAD line" for
# a file that contains BAD and fails then (zizmor with 12). It records its
# directory in SL_PWD.
mkdir -p "$TMP/sl-bin"
cat > "$TMP/sl-bin/actionlint" <<'SLEOF'
#!/bin/sh
tool=${0##*/}
bad=0
printf '%s\n' "$PWD" > "$SL_PWD"
[ -d .git ] && printf 'marker:%s\n' "$tool" >> "$LR_LOG"
for c in $SL_CFG; do
    [ -f "$c" ] && printf 'cfg:%s:%s\n' "$c" "$(cat "$c")" >> "$LR_LOG"
done
for a in "$@"; do
    [ -f "$a" ] || continue
    printf '%s:%s\n' "$tool" "$a" >> "$LR_LOG"
    if grep -q BAD "./$a"; then
        printf '%s/%s:1:1: BAD line\n' "$PWD" "$a"
        bad=1
    fi
done
[ "$bad" = 0 ] && exit 0
[ "$tool" = zizmor ] && exit 12
exit 1
SLEOF
chmod +x "$TMP/sl-bin/actionlint"
for tool in zizmor hadolint shellcheck; do cp -p "$TMP/sl-bin/actionlint" "$TMP/sl-bin/$tool"; done
# sl_run [pre-commit path]: the hook in LR with the stand-ins; OUT holds the
# hook's output, then the stand-ins' log after a "--- log ---" line.
sl_run() {
    : > "$TMP/lr.log"
    : > "$TMP/sl.pwd"
    run_in "$LR" env LR_LOG="$TMP/lr.log" SL_PWD="$TMP/sl.pwd" SL_CFG="${SL_CFG:-}" \
        PATH="$TMP/sl-bin:$PATH" "${1:-$KIT/pre-commit}"
    OUT="$OUT"$'\n'"--- log ---"$'\n'"$(cat "$TMP/lr.log")"
}
# sl_write <content>: the committed workflow, Dockerfile and script with new
# content in the work tree.
sl_write() {
    printf 'name: old\non: push\njobs: {}\n# %s\n' "$1" > "$LR/.github/workflows/old.yml"
    printf 'FROM scratch\n# %s\n' "$1" > "$LR/docker/Dockerfile.old"
    printf '#!/bin/sh\n# %s\nexit 0\n' "$1" > "$LR/scripts/old.sh"
}
sl_expect_flagged() { # sl_expect_flagged <description prefix> <workflow> <Dockerfile> <script>
    expect_status 1 "$1: the commit is blocked"
    expect_out "$2:1:1: BAD line" "$1: actionlint and zizmor name the staged workflow"
    expect_out "$3:1:1: BAD line" "$1: hadolint names the staged Dockerfile"
    expect_out "$4:1:1: BAD line" "$1: shellcheck names the staged script"
    expect_out "ACTIONLINT: 1 issue(s)" "$1: actionlint reports"
    expect_out "ZIZMOR: GHA security findings" "$1: zizmor reports"
    expect_out "HADOLINT:" "$1: hadolint reports"
    expect_out "SHELLCHECK:" "$1: shellcheck reports"
}

# Partially staged: the staged version is bad, the work tree file clean.
lr_repo
sl_write BAD
git -C "$LR" add .github docker scripts
sl_write clean
sl_run
sl_expect_flagged "staged bad, work tree clean" .github/workflows/old.yml docker/Dockerfile.old scripts/old.sh
expect_out "marker:actionlint" "staged content: the copy carries the project marker"
# The output names the repository paths, never the copy, and the copy is gone.
SL_COPY=$(cat "$TMP/sl.pwd")
if [ -n "$SL_COPY" ]; then
    expect_no_out "$SL_COPY" "staged content: the output does not name the copy"
    if [ -e "$SL_COPY" ]; then bad "staged content: the copy $SL_COPY is left behind"; else ok; fi
else
    bad "staged content: the stand-ins did not run"
fi
# The reverse: the staged version is clean, the work tree file bad.
lr_repo
sl_write clean
git -C "$LR" add .github docker scripts
sl_write BAD
sl_run
expect_status 0 "staged clean, work tree bad: the commit passes"
expect_no_out "BAD line" "staged clean, work tree bad: nothing is reported"
expect_out "shellcheck:scripts/old.sh" "staged clean, work tree bad: the script is linted"

# Names with blanks, a quote and non-ASCII characters reach the linters
# unchanged, and the messages name them.
SL_WF=".github/workflows/my $(printf 'w\303\274rk')flow.yml"
SL_DF="docker/Dockerfile.$(printf '\303\251t\303\251') x"
SL_SH="scripts/it's $(printf 'scr\303\257pt').sh"
lr_repo
printf 'on: push\n# BAD\n' > "$LR/$SL_WF"
printf 'FROM scratch\n# BAD\n' > "$LR/$SL_DF"
printf '#!/bin/sh\n# BAD\n' > "$LR/$SL_SH"
git -C "$LR" add .github docker scripts
sl_run
sl_expect_flagged "special names" "$SL_WF" "$SL_DF" "$SL_SH"
expect_out "actionlint:$SL_WF" "special names: the workflow goes to actionlint"
expect_out "zizmor:$SL_WF" "special names: the workflow goes to zizmor"
expect_out "hadolint:$SL_DF" "special names: the Dockerfile goes to hadolint"
expect_out "shellcheck:$SL_SH" "special names: the script goes to shellcheck"

# Renamed, then edited in the work tree without staging: the staged
# (clean) version under the new name counts.
lr_repo
lr_pure_rename
sl_write_new() {
    printf 'name: new\non: push\njobs: {}\n# %s\n' "$1" > "$LR/.github/workflows/new.yml"
    printf 'FROM scratch\n# %s\n' "$1" > "$LR/docker/Dockerfile.new"
    printf '#!/bin/sh\n# %s\nexit 0\n' "$1" > "$LR/scripts/new.sh"
}
sl_write_new BAD
sl_run
expect_status 0 "renamed, edited unstaged: the commit passes"
expect_no_out "BAD line" "renamed, edited unstaged: nothing is reported"
expect_out "actionlint:.github/workflows/new.yml" "renamed, edited unstaged: the workflow is linted under its new name"
expect_out "shellcheck:scripts/new.sh" "renamed, edited unstaged: the script is linted under its new name"
# Renamed and edited in the index, then cleaned in the work tree.
lr_repo
lr_pure_rename
sl_write_new BAD
git -C "$LR" add .github docker scripts
sl_write_new clean
sl_run
sl_expect_flagged "renamed, bad staged, clean work tree" .github/workflows/new.yml docker/Dockerfile.new scripts/new.sh

# Linter configuration comes from the index: the staged version, not the
# work tree one; a configuration that is not staged is absent.
lr_repo
printf 'staged-config\n' > "$LR/.github/zizmor.yml"
printf 'staged-config\n' > "$LR/.hadolint.yaml"
mkdir -p "$LR/scripts/sub"
printf 'staged-config\n' > "$LR/scripts/sub/.shellcheckrc"
git -C "$LR" add .github/zizmor.yml .hadolint.yaml scripts/sub/.shellcheckrc
git -C "$LR" commit -q --no-verify -m config
printf 'worktree-config\n' > "$LR/.github/zizmor.yml"
printf 'worktree-config\n' > "$LR/.github/actionlint.yaml"
sl_write clean
git -C "$LR" add docker scripts .github/workflows
SL_CFG=".github/zizmor.yml .github/actionlint.yaml .hadolint.yaml scripts/sub/.shellcheckrc" sl_run
expect_status 0 "configuration: the commit passes"
expect_out "cfg:.github/zizmor.yml:staged-config" "configuration: zizmor.yml is the staged version"
expect_out "cfg:.hadolint.yaml:staged-config" "configuration: .hadolint.yaml is the staged version"
expect_out "cfg:scripts/sub/.shellcheckrc:staged-config" "configuration: a nested .shellcheckrc is the staged version"
expect_no_out "worktree-config" "configuration: no work tree version and no unstaged file"

# A failing query for the configuration is a hook error.
mkdir -p "$TMP/git-slquery"
printf '#!/bin/sh\ncase "$*" in "ls-files --stage -z"*) exit 128 ;; esac\nexec "%s" "$@"\n' "$REAL_GIT" > "$TMP/git-slquery/git"
chmod +x "$TMP/git-slquery/git"
lr_repo
sl_write clean
git -C "$LR" add .github docker scripts
: > "$TMP/lr.log"
run_in "$LR" env LR_LOG="$TMP/lr.log" SL_PWD="$TMP/sl.pwd" PATH="$TMP/git-slquery:$TMP/sl-bin:$PATH" "$KIT/pre-commit"
expect_status 2 "staged content: a failing configuration query is a hook error"
expect_out "refusing to skip checks" "staged content: the failing query is reported"

# Negative controls: the previous hook linted the work tree files and split
# names through xargs. Only meaningful while the previous ref still does.
if git -C "$REPO_ROOT" show "$OLD_REF:.githooks/pre-commit" 2>/dev/null > "$TMP/sl-old-pre-commit" \
    && command grep -q 'xargs -r actionlint' "$TMP/sl-old-pre-commit"; then
    SL_OLD="$TMP/sl-oldkit"
    mkdir -p "$SL_OLD"
    cp -p "$KIT"/* "$SL_OLD/"
    cp "$TMP/sl-old-pre-commit" "$SL_OLD/pre-commit"
    chmod +x "$SL_OLD/pre-commit"
    lr_repo
    sl_write BAD
    git -C "$LR" add .github docker scripts
    sl_write clean
    sl_run "$SL_OLD/pre-commit"
    expect_no_out "BAD line" "negative control: a bad staged version with a clean work tree passes"
    lr_repo
    sl_write clean
    git -C "$LR" add .github docker scripts
    sl_write BAD
    sl_run "$SL_OLD/pre-commit"
    expect_out "BAD line" "negative control: a bad work tree file is reported although the staged one is clean"
    lr_repo
    printf 'on: push\n' > "$LR/$SL_WF"
    printf '#!/bin/sh\n' > "$LR/$SL_SH"
    git -C "$LR" add .github scripts
    sl_run "$SL_OLD/pre-commit"
    expect_no_out "actionlint:$SL_WF" "negative control: a workflow name with a blank is split"
    expect_no_out "shellcheck:$SL_SH" "negative control: a script name with a blank and a quote is split"
else
    echo "SKIP: negative control of the staged-content linters (previous ref no longer lints the work tree)"
fi
# gitleaks in pre-commit: configuration and ignore file come from the index,
# never from the work tree or the current directory; without a staged
# configuration the default rules, without a staged ignore file none. A
# stand-in records its directory, GIT_DIR, the configuration and the ignore
# file it was given.
mkdir -p "$TMP/glpc"
cp -p "$TMP/stubs"/* "$TMP/glpc/"
cat > "$TMP/glpc/gitleaks" <<'EOF'
#!/bin/sh
[ "$*" != "dir --ignore-gitleaks-allow --help" ] || exit 0
if [ "$1" = git ]; then git diff --cached > /dev/null || exit 2; fi
cfg=""; ign=""; prev=""
for a in "$@"; do
    case "$prev" in --config) cfg="$a" ;; --gitleaks-ignore-path) ign="$a" ;; esac
    prev="$a"
done
{
    echo "== run $* pwd=$(pwd) GIT_DIR=${GIT_DIR:-}"
    if [ -n "$cfg" ]; then cat "$cfg"; else echo "(no --config)"; fi
    echo "== ignore"
    if [ -d "$ign" ]; then ls -A "$ign"; cat "$ign/.gitleaksignore" 2>/dev/null; elif [ -n "$ign" ]; then cat "$ign"; else echo "(no ignore path)"; fi
    if [ -f .gitleaksignore ]; then echo "== ignore of the current directory"; cat .gitleaksignore; fi
} >> "${GL_PC_LOG:-/dev/null}"
if [ -n "${GL_PC_SAY:-}" ]; then printf '%s\n' "$GL_PC_SAY"; fi
exit "${GL_PC_EXIT:-0}"
EOF
chmod +x "$TMP/glpc/gitleaks"
RGL="$TMP/rgl"
new_repo "$RGL"
printf 'clean\n' > "$RGL/c.txt"
git -C "$RGL" add c.txt
printf '# zz work tree configuration\n' > "$RGL/.gitleaks.toml"
printf 'zz-worktree-ignore\n' > "$RGL/.gitleaksignore"
rm -f "$TMP/glpc.log"
run_in "$RGL" env PATH="$TMP/glpc:$PATH" GL_PC_LOG="$TMP/glpc.log" "$KIT/pre-commit"
expect_status 0 "pre-commit gitleaks: clean run"
OUT="$(cat "$TMP/glpc.log")"
expect_out "useDefault = true" "pre-commit gitleaks: default rules when the index has no configuration"
expect_no_out "zz work tree configuration" "pre-commit gitleaks: work tree configuration not used"
expect_no_out "zz-worktree-ignore" "pre-commit gitleaks: work tree ignore file not read"
expect_no_out "pwd=$RGL GIT_DIR" "pre-commit gitleaks: does not run in the work tree"
expect_out "GIT_DIR=$RGL/.git" "pre-commit gitleaks: reads the repository through GIT_DIR"
expect_out "--staged" "pre-commit gitleaks: scans the staged change"
printf '# zz staged configuration\n' > "$RGL/.gitleaks.toml"
printf 'zz-staged-ignore\n' > "$RGL/.gitleaksignore"
git -C "$RGL" add .gitleaks.toml .gitleaksignore
printf '# zz work tree configuration\n' > "$RGL/.gitleaks.toml"
printf 'zz-worktree-ignore\n' > "$RGL/.gitleaksignore"
rm -f "$TMP/glpc.log"
run_in "$RGL" env PATH="$TMP/glpc:$PATH" GL_PC_LOG="$TMP/glpc.log" "$KIT/pre-commit"
expect_status 0 "pre-commit gitleaks: run with staged files"
OUT="$(cat "$TMP/glpc.log")"
expect_out "# zz staged configuration" "pre-commit gitleaks: staged configuration used"
expect_out "zz-staged-ignore" "pre-commit gitleaks: staged ignore file used"
expect_no_out "zz work tree configuration" "pre-commit gitleaks: changed work tree configuration not used"
expect_no_out "zz-worktree-ignore" "pre-commit gitleaks: changed work tree ignore file not read"
git -C "$RGL" rm -q -f --cached .gitleaks.toml .gitleaksignore
rm -f "$RGL/.gitleaks.toml" "$RGL/.gitleaksignore"
# the warning counts the findings from the summary line gitleaks prints
# without --verbose ("leaks found: N"); without that line it has no number
run_in "$RGL" env PATH="$TMP/glpc:$PATH" GL_PC_EXIT=1 GL_PC_SAY="$(printf '\033[33mWRN\033[0m \033[1mleaks found: 3\033[0m')" "$KIT/pre-commit"
expect_status 1 "pre-commit gitleaks: leaks block"
expect_out "GITLEAKS: 3 finding(s)" "pre-commit gitleaks: count from the summary line"
run_in "$RGL" env PATH="$TMP/glpc:$PATH" GL_PC_EXIT=1 GL_PC_SAY="something else" "$KIT/pre-commit"
expect_status 1 "pre-commit gitleaks: leaks without a summary line block"
expect_out "GITLEAKS: findings (gitleaks output above)" "pre-commit gitleaks: no number without a summary line"
expect_no_out "? finding(s)" "pre-commit gitleaks: no placeholder count"

# Closing help must only suggest overrides the engine accepts.
RH="$TMP/help"
new_repo "$RH"
strict_setup "$RH"
help_head=$(git -C "$RH" rev-parse HEAD) || exit 2
for strict in true false; do
    git -C "$RH" config skadia.guard.strict "$strict" || exit 2
    label="pre-commit help (strict=$strict)"
    printf '%s\n' "$PT_ALLOW" > "$RH/sample.txt"
    git -C "$RH" add sample.txt || exit 2
    run_in "$RH" "$KIT/pre-commit"
    expect_status 0 "$label: allowed term"
    printf '%s\n' "$PT_A" > "$RH/sample.txt"
    git -C "$RH" add sample.txt || exit 2
    help_tree=$(git -C "$RH" write-tree) || exit 2
    run_in "$RH" "$KIT/pre-commit"
    expect_status 1 "$label: blocked term"
    expect_out "private term (\"$PT_A_LC\") in sample.txt:1" "$label"
    expect_out "4. False positive:" "$label"
    OUT=${OUT##*4. False positive:}
    expect_out "terms.allow.txt" "$label"
    expect_out "guard-scan --seal-lists" "$label"
    expect_out ".gitleaks.toml" "$label"
    if [ "$strict" = true ]; then
        expect_no_out "config.local.sh" "$label"
    else
        expect_out ".githooks/config.local.sh" "$label"
    fi
    if [ "$(git -C "$RH" write-tree)" = "$help_tree" ] && [ "$(git -C "$RH" rev-parse HEAD)" = "$help_head" ]; then
        ok
    else bad "$label: index or HEAD changed"; fi
done

# the real binary, when it is installed: a configuration that allows
# everything, or an ignore entry, only in the work tree hides no staged
# token; a staged configuration change is honoured
REAL_GL_PC="$(PATH="${PATH#"$TMP/stubs:"}" command -v gitleaks 2>/dev/null || true)"
if [ -n "$REAL_GL_PC" ]; then
    mkdir -p "$TMP/realgl-pc"
    cp -p "$TMP/stubs"/* "$TMP/realgl-pc/"
    ln -sf "$REAL_GL_PC" "$TMP/realgl-pc/gitleaks"
    mkdir -p "$RGL/src"
    printf 'token = "%s"\n' "$(printf 'gh%s_' p)aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3zA5" > "$RGL/src/token.txt"
    git -C "$RGL" add src/token.txt
    printf '[allowlist]\npaths = [".*"]\n' > "$RGL/.gitleaks.toml"
    run_in "$RGL" env PATH="$TMP/realgl-pc:$PATH" "$KIT/pre-commit"
    expect_status 1 "pre-commit real gitleaks: token staged"
    expect_out "GITLEAKS:" "pre-commit real gitleaks: an allow-all configuration in the work tree hides no staged token"
    expect_out "GITLEAKS: 1 finding(s)" "pre-commit real gitleaks: the warning counts the finding"
    rm -f "$RGL/.gitleaks.toml"
    printf 'src/token.txt:github-pat:1\n' > "$RGL/.gitleaksignore"
    run_in "$RGL" env PATH="$TMP/realgl-pc:$PATH" "$KIT/pre-commit"
    expect_out "GITLEAKS:" "pre-commit real gitleaks: an ignore file in the work tree is not read"
    rm -f "$RGL/.gitleaksignore"
    printf '%s\n' '[extend]' 'useDefault = true' '[allowlist]' "paths = ['^src/token\\.txt\$']" > "$RGL/.gitleaks.toml"
    git -C "$RGL" add .gitleaks.toml
    printf '[extend]\nuseDefault = true\n' > "$RGL/.gitleaks.toml"
    run_in "$RGL" env PATH="$TMP/realgl-pc:$PATH" "$KIT/pre-commit"
    expect_no_out "GITLEAKS:" "pre-commit real gitleaks: a staged configuration change is honoured"
    git -C "$RGL" rm -q -f --cached .gitleaks.toml src/token.txt
    rm -rf "$RGL/.gitleaks.toml" "$RGL/src"
else
    echo "note: no gitleaks binary installed; real gitleaks pre-commit cases skipped"
fi
NOPARSER="$TMP/kit-noparser"
mkdir -p "$NOPARSER"
cp -p "$KIT"/* "$NOPARSER/"
rm -f "$NOPARSER/guard-scan.awk"
run_in "$R7" "$NOPARSER/guard-scan" --staged
expect_status 2 "missing parser"
run_in "$R7" "$KIT/guard-scan" --range zz-no-such-revision
expect_status 2 "git error in range mode"
run_in "$R7" "$KIT/guard-scan" --diff-file "$TMP/no-such-file"
expect_status 2 "unreadable diff file"

# parser: header counts that do not match the content are engine errors
ZERO_ID="$(printf '%040d' 0)"
OTHER_ID="$(printf '%040d' 0 | tr 0 a)"
printf ':000000 100644 %s %s A\tx.txt\n1\t0\tx.txt\n\ndiff --git a/x.txt b/x.txt\n@@ -0,0 +1,2 @@\n+one\n' \
    "$ZERO_ID" "$OTHER_ID" > "$TMP/bad1.diff"
printf ':000000 100644 %s %s A\tx.txt\n1\t0\tx.txt\n\ndiff --git a/x.txt b/x.txt\n@@ -0,0 +1 @@\n+one\ndiff --git a/y.txt b/y.txt\n' \
    "$ZERO_ID" "$OTHER_ID" > "$TMP/bad2.diff"
# a type change whose second section is missing; a section without content
printf ':100644 120000 %s %s T\tx.txt\n1\t1\tx.txt\n\ndiff --git a/x.txt b/x.txt\ndeleted file mode 100644\nindex 1111111..0000000\n--- a/x.txt\n+++ /dev/null\n@@ -1 +0,0 @@\n-one\n' \
    "$OTHER_ID" "$OTHER_ID" > "$TMP/bad3.diff"
printf ':000000 100644 %s %s A\tx.txt\n1\t0\tx.txt\n\ndiff --git a/x.txt b/x.txt\ndiff --git a/x.txt b/x.txt\nnew file mode 100644\n@@ -0,0 +1 @@\n+one\n' \
    "$ZERO_ID" "$OTHER_ID" > "$TMP/bad4.diff"
# Implementations are told apart by the resolved binary (nawk and awk are
# often alternatives that point to mawk or gawk).
AWKS=""
AWK_BINS=" "
for a in mawk gawk nawk original-awk busybox; do
    command -v "$a" >/dev/null 2>&1 || continue
    bin="$(readlink -f "$(command -v "$a")" 2>/dev/null || command -v "$a")"
    case "$AWK_BINS" in *" $bin "*) continue ;; esac
    AWK_BINS="$AWK_BINS$bin "
    AWKS="$AWKS $a"
done
for a in $AWKS; do
    awk_cmd=("$a")
    [ "$a" = busybox ] && awk_cmd=(busybox awk)
    for bad_input in bad1 bad2 bad3 bad4; do
        mkdir -p "$TMP/parse-$a-$bad_input"
        GUARD_OUT="$TMP/parse-$a-$bad_input" LC_ALL=C "${awk_cmd[@]}" -v mode=strict -v scope=staged \
            -f "$KIT/guard-scan.awk" "$TMP/$bad_input.diff" 2>/dev/null
        ST=$?
        expect_status 3 "parser ($a) rejects $bad_input"
    done
    # the same git output gives the same records under every awk
    mkdir -p "$TMP/parse-$a"
    (cd "$R1" && git -c core.quotePath=false diff HEAD --cached --raw --no-abbrev --numstat -p -U0 \
        --no-renames --no-color --no-ext-diff --no-textconv) > "$TMP/r1.diff"
    GUARD_OUT="$TMP/parse-$a" LC_ALL=C "${awk_cmd[@]}" -v mode=strict -v scope=staged \
        -f "$KIT/guard-scan.awk" "$TMP/r1.diff"
    ST=$?
    expect_status 0 "parser ($a) reads git output"
    if [ -n "${FIRST_AWK:-}" ]; then
        if cmp -s "$TMP/parse-$a/lines.txt" "$TMP/parse-$FIRST_AWK/lines.txt" \
            && cmp -s "$TMP/parse-$a/files.tsv" "$TMP/parse-$FIRST_AWK/files.tsv"; then
            ok
        else
            bad "parser output of $a differs from $FIRST_AWK"
        fi
    else
        FIRST_AWK="$a"
    fi
done
echo "awk implementations tested:${AWKS}"
if [ "$(printf '%s\n' $AWKS | grep -c .)" -lt 2 ]; then
    echo "NOTE: fewer than two awk implementations installed; the parser comparison above checked one. Install gawk or mawk to compare them."
fi

# kit used as hook directory from another location; also via a symlink
R8="$TMP/r8"
new_repo "$R8"
git -C "$R8" config core.hooksPath "$KIT"
mkdir -p "$R8/docs/documentation"
printf 'clean\n' > "$R8/docs/documentation/ok.md"
git -C "$R8" add -A
run_in "$R8" git commit -q -m "docs: add notes"
expect_status 0 "copied kit: clean commit"
printf 'x %s\n' "$COORD" > "$R8/docs/documentation/bad.md"
git -C "$R8" add -A
run_in "$R8" git commit -q -m "docs: add more notes"
if [ "$ST" -ne 0 ] && [ -n "$(git -C "$R8" diff --cached --name-only)" ]; then ok; else bad "copied kit: finding did not block the commit"; show; fi
expect_out "coordinate in public/private text docs/documentation/bad.md:1:" "copied kit: finding reported"
mkdir -p "$TMP/elsewhere"
ln -s "$KIT/pre-commit" "$TMP/elsewhere/pre-commit"
run_in "$R8" "$TMP/elsewhere/pre-commit"
expect_status 1 "symlinked hook finds its kit"
# replay operations skip the hook
touch "$R8/.git/MERGE_HEAD"
run_in "$R8" "$KIT/pre-commit"
expect_status 0 "pre-commit skips during a merge"
rm -f "$R8/.git/MERGE_HEAD"

# the legacy pattern list lives in the main checkout's .githooks/ (never
# tracked): it is read from a kit outside the checkout, from a linked
# worktree and from a copy of the kit in the git directory; a copy in the
# current worktree's .githooks/ adds to it; a file is read once
RL="$TMP/rl"
new_repo "$RL"
mkdir -p "$RL/.githooks"
printf '# legacy list\nzzlegacy[0-9]+word\n' > "$RL/.githooks/private-patterns.local.re"
git -C "$RL" worktree add -q "$TMP/rl-wt" -b rl-wt 2>/dev/null
mkdir -p "$RL/.git/skadia-guard/kit/zz" && cp -p "$KIT"/* "$RL/.git/skadia-guard/kit/zz/"
printf 'feat: note zzlegacy42word\n' > "$TMP/legacy.msg"
for where in "$RL:main checkout, kit outside" "$TMP/rl-wt:linked worktree"; do
    dir="${where%%:*}"; label="${where#*:}"
    run_in "$dir" "$KIT/guard-scan" --profile commit-message --text-file "$TMP/legacy.msg"
    expect_status 1 "legacy list ($label)"
    expect_out "local private pattern" "legacy list ($label): finding"
done
run_in "$TMP/rl-wt" "$RL/.git/skadia-guard/kit/zz/guard-scan" --profile commit-message --text-file "$TMP/legacy.msg"
expect_status 1 "legacy list (copy of the kit in the git directory)"
printf 'zzlegacy7word\n' > "$TMP/rl-wt/c.txt"
git -C "$TMP/rl-wt" add c.txt
run_in "$TMP/rl-wt" "$RL/.git/skadia-guard/kit/zz/guard-scan" --staged --format tsv
expect_out "local private pattern in c.txt:1:" "legacy list (copy of the kit, staged change)"
run_in "$TMP/rl-wt" "$KIT/guard-scan" --check-env --verbose
expect_status 0 "legacy list: --check-env --verbose"
expect_out "legacy pattern list: 1 line(s) from 1 file(s)" "legacy list: --check-env --verbose counts lines and files"
# the count is a status line on request only: plain --check-env (as the
# hooks and the client gate call it) stays silent about it
run_in "$TMP/rl-wt" "$KIT/guard-scan" --check-env
expect_status 0 "legacy list: plain --check-env"
expect_no_out "legacy pattern list" "legacy list: plain --check-env prints no status line"
run_in "$TMP/rl-wt" "$KIT/guard-scan" --verbose --check-env
expect_out "legacy pattern list: 1 line(s) from 1 file(s)" "legacy list: --verbose before --check-env"
tsv_in "$TMP/rl-wt" "$KIT/guard-scan" --verbose --staged
expect_status 2 "engine: --verbose needs --check-env"
mkdir -p "$TMP/rl-wt/.githooks"
printf 'zzworktree[0-9]+word\nzzother[0-9]+word\n' > "$TMP/rl-wt/.githooks/private-patterns.local.re"
run_in "$TMP/rl-wt" "$KIT/guard-scan" --check-env --verbose
expect_out "legacy pattern list: 3 line(s) from 2 file(s)" "legacy list: the worktree's copy adds to the main checkout's"
printf 'feat: note zzworktree5word\n' > "$TMP/legacy2.msg"
run_in "$TMP/rl-wt" "$KIT/guard-scan" --profile commit-message --text-file "$TMP/legacy2.msg"
expect_status 1 "legacy list: pattern of the worktree's copy"
cp -p "$KIT"/* "$RL/.githooks/"
run_in "$RL" "$RL/.githooks/guard-scan" --check-env --verbose
expect_out "legacy pattern list: 1 line(s) from 1 file(s)" "legacy list: kit in the main checkout reads the file once"
# a commit through the hooks prints no status line about the list
printf 'clean\n' > "$RL/clean.txt"
git -C "$RL" add clean.txt
git -C "$RL" config core.hooksPath "$KIT"
run_in "$RL" git commit -q -m "docs: add notes"
expect_status 0 "legacy list: commit through the hooks"
expect_no_out "legacy pattern list" "legacy list: a commit through the hooks prints no status line"
git -C "$RL" config --unset core.hooksPath

# ===========================================================================
# 8. File and text rules: binary gate, content types, media sign-off, paths,
#    coordinate keys, opaque runs, containers, secrets, text profiles
# ===========================================================================
# Byte patterns, written with printf escapes.
B_PNG='\211PNG\r\n\032\n\000\000\000\015IHDR\000\000\000\001'
B_JPG_EXIF='\377\330\377\341\000\030Exif\000\000MM\000*\000\000\000\010'
B_FIT='\016\020\000\000\000\000\000\000.'"$E_FIT_UP"'\000\000\001\002'
B_ZIP='PK\003\004\024\000\000\000\010\000\000\000'
B_SQLITE='SQLite format 3\000\020\000\001\001'
B_PARQUET='PAR1\000\001\002\003'
B_UTF16='\377\376h\000i\000\n\000'

# binary gate and content types (staged)
R9="$TMP/r9"
SF_DIR=services/api/internal/garmin/testdata
SF_PATH="$SF_DIR/sample_type49_sleep.$E_FIT"
new_repo "$R9"
mkdir -p "$R9/src" "$R9/docs" "$R9/data" "$R9/frontend/public/fonts" "$R9/$SF_DIR"
printf "$B_UTF16" > "$R9/src/u16.txt"
printf 'hidden.txt -diff\n' > "$R9/.gitattributes"
printf 'plain words\n' > "$R9/src/hidden.txt"
printf 'wOFF\000\001\000\000' > "$R9/frontend/public/fonts/f.woff"
printf "$B_ZIP" > "$R9/data/a.$E_ZIP"
git -C "$R9" add -A && git -C "$R9" commit -q -m setup
git -C "$R9" mv "data/a.$E_ZIP" docs/notes.txt
printf "$B_FIT" > "$R9/data/x.dat"
printf "$B_FIT" > "$R9/$SF_PATH"
printf "$B_SQLITE" > "$R9/data/cache.bin"
printf "$B_PARQUET" > "$R9/data/table.bin"
GPX_ROOT="<$(printf 'g%s' px) version=\"1.1\">"
printf '<?xml version="1.0"?>\n<!-- route -->\n%s\n</gpx>\n' "$GPX_ROOT" > "$R9/data/route.xml"
printf 'package x\n\nconst doc = `\n%s\n`\n' "$GPX_ROOT" > "$R9/src/embed.go"
git -C "$R9" add -A
tsv_in "$R9" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "content types: staged"
expect_out "ARCHIVE: docs/notes.txt" "renamed archive with a harmless extension"
expect_out "FITNESS_DATA: data/x.dat" "fitness file by its leading bytes"
expect_out "FITNESS_DATA: data/route.xml" "track by its root element"
expect_no_out "src/embed.go" "root element inside source text is not a document"
expect_out "fitness-data${TAB}privacy${TAB}staged${TAB}FITNESS_DATA: $SF_PATH " "fixture path alone grants no approval"
expect_out "DATABASE: data/cache.bin" "database file by its leading bytes"
expect_out "DATA_FILE: data/table.bin" "columnar data file by its leading bytes"
R9B="$TMP/r9b"
new_repo "$R9B"
mkdir -p "$R9B/src" "$R9B/frontend/public/fonts"
printf "$B_UTF16" > "$R9B/src/u16.txt"
printf 'hidden.txt -diff\n' > "$R9B/.gitattributes"
printf 'plain words\n' > "$R9B/src/hidden.txt"
printf 'wOFF\000\001\000\000' > "$R9B/frontend/public/fonts/f.woff"
git -C "$R9B" add -A
tsv_in "$R9B" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "binary gate: staged"
expect_out "BINARY: src/u16.txt" "UTF-16 text is opaque"
expect_out "BINARY: src/hidden.txt" "text hidden by a -diff attribute is opaque"
expect_out "media-signoff${TAB}privacy${TAB}staged${TAB}MEDIA-SIGNOFF: frontend/public/fonts/f.woff " "unsigned font in the asset path"
expect_count 2 '^binary' "binary gate: two findings"
# a key-file name on binary content is reported once, as a key file
printf 'k\000\001\002\003' > "$R9B/src/id.key"
git -C "$R9B" add src/id.key
tsv_in "$R9B" "$KIT/guard-scan" --staged --format tsv
expect_out "KEYFILE: src/id.key" "binary key file: key-file finding"
expect_no_out "BINARY: src/id.key" "binary key file: no second binary finding"

# a diff attribute (set, or naming a driver) makes git show binary content as
# text: the binary gate and the content types decide from the blob, whatever
# the source of the attribute
B_RAND='\001\377\000\203zz\000\021\376\000\200\033q\000'
RA="$TMP/ra"
new_repo "$RA"
mkdir -p "$RA/data"
printf "$B_FIT$B_RAND" > "$RA/data/activity.dat"
printf "$B_RAND$B_RAND" > "$RA/data/blob.dat"
printf '*.dat diff\n' > "$RA/.gitattributes"
git -C "$RA" add -A
tsv_in "$RA" "$KIT/guard-scan" --staged --format tsv
expect_out "FITNESS_DATA: data/activity.dat" "tracked diff attribute: fitness content found"
expect_out "BINARY: data/blob.dat" "tracked diff attribute: binary gate"
expect_out "ATTRIBUTES: .gitattributes:1 — a set diff attribute" "an added set diff attribute is refused"
git -C "$RA" rm -q --cached .gitattributes && rm -f "$RA/.gitattributes"
printf '*.dat diff\n' > "$RA/.git/info/attributes"
tsv_in "$RA" "$KIT/guard-scan" --staged --format tsv
expect_out "FITNESS_DATA: data/activity.dat" "untracked info/attributes: fitness content found"
expect_out "BINARY: data/blob.dat" "untracked info/attributes: binary gate"
git -C "$RA" commit -q -m data
tsv_in "$RA" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_out "FITNESS_DATA: data/activity.dat" "untracked info/attributes: range scan"
rm -f "$RA/.git/info/attributes"
printf '*.dat diff=zzdrv\n' > "$TMP/attrs-global"
tsv_in "$RA" env GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=core.attributesFile GIT_CONFIG_VALUE_0="$TMP/attrs-global" \
    GIT_CONFIG_KEY_1=diff.zzdrv.binary GIT_CONFIG_VALUE_1=false "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_out "FITNESS_DATA: data/activity.dat" "core.attributesFile with a text driver: fitness content found"
expect_out "BINARY: data/blob.dat" "core.attributesFile with a text driver: binary gate"
# a replacement ref does not change what the rules read
RRP="$TMP/rrp"
new_repo "$RRP"
printf "$B_FIT$B_RAND" > "$RRP/x.dat"
git -C "$RRP" add x.dat
REAL_ID="$(git -C "$RRP" rev-parse :x.dat)"
FAKE_ID="$(printf "$B_RAND" | git -C "$RRP" hash-object -w --stdin)"
git -C "$RRP" replace "$REAL_ID" "$FAKE_ID"
tsv_in "$RRP" "$KIT/guard-scan" --staged --format tsv
expect_out "FITNESS_DATA: x.dat" "replacement refs are ignored"
printf '# comment diff\n*.txt -diff\n*.md !diff\n' > "$RA/.gitattributes"
git -C "$RA" add .gitattributes
tsv_in "$RA" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "comments, unset and unspecified diff attributes pass"

# media sign-off
R10="$TMP/r10"
new_repo "$R10"
mkdir -p "$R10/frontend/public/img" "$R10/.githooks"
cp "$SRC_KIT/media-signoff.txt" "$R10/.githooks/media-signoff.txt"
git -C "$R10" add -A && git -C "$R10" commit -q -m setup
printf "$B_PNG" > "$R10/frontend/public/img/a.$E_PNG"
PNG_BLOB="$(git -C "$R10" hash-object "frontend/public/img/a.$E_PNG")"
git -C "$R10" add -A
tsv_in "$R10" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "media without sign-off"
expect_out "MEDIA-SIGNOFF: frontend/public/img/a.$E_PNG" "media without sign-off is reported"
expect_out "media-signoff.txt needs a line '<blob id> <path>'" "message names the file and the line format"
expect_no_out "$PNG_BLOB" "message does not print the finished line"
printf '%s %s\n' "$(printf '%040d' 7)" "frontend/public/img/a.$E_PNG" >> "$R10/.githooks/media-signoff.txt"
git -C "$R10" add -A
tsv_in "$R10" "$KIT/guard-scan" --staged --format tsv
expect_out "MEDIA-SIGNOFF: frontend/public/img/a.$E_PNG" "sign-off for a different blob does not count"
cp "$SRC_KIT/media-signoff.txt" "$R10/.githooks/media-signoff.txt"
printf '%s %s\n' "$PNG_BLOB" "frontend/public/img/a.$E_PNG" >> "$R10/.githooks/media-signoff.txt"
git -C "$R10" add -A
tsv_in "$R10" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "media with sign-off passes"
git -C "$R10" commit -q -m media
printf 'unrelated\n' > "$R10/notes.md"
git -C "$R10" add -A && git -C "$R10" commit -q -m notes
tsv_in "$R10" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_status 0 "tracked unchanged media is not affected"
# sign-off in an earlier commit of the same range
BASE10="$(git -C "$R10" rev-parse HEAD)"
printf "$B_PNG" > "$TMP/b.$E_PNG"
printf 'second\n' >> "$TMP/b.$E_PNG"
B_BLOB="$(git -C "$R10" hash-object "$TMP/b.$E_PNG")"
printf '%s %s\n' "$B_BLOB" "frontend/public/img/b.$E_PNG" >> "$R10/.githooks/media-signoff.txt"
git -C "$R10" add -A && git -C "$R10" commit -q -m signoff
cp "$TMP/b.$E_PNG" "$R10/frontend/public/img/b.$E_PNG"
git -C "$R10" add -A && git -C "$R10" commit -q -m image
tsv_in "$R10" "$KIT/guard-scan" --format tsv --range "$BASE10..HEAD"
expect_status 0 "sign-off in an earlier commit of the range counts"
tsv_in "$R10" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_status 0 "the tip keeps the line even when it predates the range"
# metadata blocks regardless of a sign-off
printf "$B_JPG_EXIF" > "$R10/frontend/public/img/c.$E_JPG"
J_BLOB="$(git -C "$R10" hash-object "frontend/public/img/c.$E_JPG")"
printf '%s %s\n' "$J_BLOB" "frontend/public/img/c.$E_JPG" >> "$R10/.githooks/media-signoff.txt"
git -C "$R10" add -A
tsv_in "$R10" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "media with metadata and sign-off"
expect_out "MEDIA-METADATA: frontend/public/img/c.$E_JPG" "embedded metadata blocks despite a sign-off"
expect_no_out "MEDIA-SIGNOFF" "valid sign-off is accepted"

# Audio files, SVG, vector tiles and fonts need a sign-off. Fonts also
# need the signature of their type.
RD11="$TMP/rd11"
new_repo "$RD11"
mkdir -p "$RD11/frontend/public/snd" "$RD11/frontend/public/tiles" "$RD11/frontend/src/assets" \
    "$RD11/frontend/public/fonts" "$RD11/src" "$RD11/.githooks"
cp "$SRC_KIT/media-signoff.txt" "$RD11/.githooks/media-signoff.txt"
git -C "$RD11" add -A && git -C "$RD11" commit -q -m setup
printf 'ID3\003\000\000\000\000\000\017zz\000\001' > "$RD11/frontend/public/snd/a.mp3"
printf 'OggS\000\002\000\000zz\000\001' > "$RD11/frontend/public/snd/b.ogg"
printf 'RIFF\044\000\000\000WAVEfmt \000\001' > "$RD11/frontend/public/snd/c.wav"
printf '<svg xmlns="http://www.w3.org/2000/svg"><rect width="1" height="1"/></svg>\n' > "$RD11/frontend/src/assets/icon.svg"
printf '\032\003\012\001zz\000\170\002' > "$RD11/frontend/public/tiles/0.pbf"
git -C "$RD11" add -A
tsv_in "$RD11" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "audio, SVG and vector tiles without sign-off"
for f in snd/a.mp3 snd/b.ogg snd/c.wav tiles/0.pbf; do
    expect_out "MEDIA-SIGNOFF: frontend/public/$f — new or changed image, PDF, video, audio file, SVG or vector tile." "sign-off needed: $f"
done
expect_out "MEDIA-SIGNOFF: frontend/src/assets/icon.svg" "sign-off needed: SVG"
expect_count 5 '^media-signoff' "five files without sign-off"
for f in frontend/public/snd/a.mp3 frontend/public/snd/b.ogg frontend/public/snd/c.wav \
    frontend/src/assets/icon.svg frontend/public/tiles/0.pbf; do
    printf '%s %s\n' "$(git -C "$RD11" rev-parse ":$f")" "$f" >> "$RD11/.githooks/media-signoff.txt"
done
git -C "$RD11" add -A
tsv_in "$RD11" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "audio, SVG and vector tiles with sign-off pass"
git -C "$RD11" commit -q -m media
printf '<svg xmlns="http://www.w3.org/2000/svg"><metadata><x:xmpmeta xmlns:x="adobe:ns:meta/"/></metadata></svg>\n' \
    > "$RD11/frontend/src/assets/meta.svg"
printf '<svg xmlns="http://www.w3.org/2000/svg"/>\n' > "$RD11/src/icon.svg"
printf '%s %s\n' "$(git -C "$RD11" hash-object frontend/src/assets/meta.svg)" frontend/src/assets/meta.svg \
    >> "$RD11/.githooks/media-signoff.txt"
printf '%s %s\n' "$(git -C "$RD11" hash-object src/icon.svg)" src/icon.svg >> "$RD11/.githooks/media-signoff.txt"
git -C "$RD11" add -A
tsv_in "$RD11" "$KIT/guard-scan" --staged --format tsv
expect_out "MEDIA-METADATA: frontend/src/assets/meta.svg" "SVG with embedded metadata blocks despite a sign-off"
expect_out "MEDIA: src/icon.svg — media asset outside ALLOWED_BINARY_PATHS" "SVG outside the asset paths"
git -C "$RD11" rm -q --cached frontend/src/assets/meta.svg src/icon.svg
rm -f "$RD11/frontend/src/assets/meta.svg" "$RD11/src/icon.svg"
git -C "$RD11" show HEAD:.githooks/media-signoff.txt > "$RD11/.githooks/media-signoff.txt"
git -C "$RD11" add -A
# Each font needs both a signature and its own line.
FD="$RD11/frontend/public/fonts"
printf '\000\001\000\000\000\012\000\200zz' > "$FD/a.ttf"
printf 'true\000\012\000\200zz' > "$FD/b.ttf"
printf 'OTTO\000\012\000\200zz' > "$FD/c.otf"
printf '\000\001\000\000\000\013\000\200zz' > "$FD/d.otf"
printf 'wOFF\000\001\000\000zz' > "$FD/e.woff"
printf 'wOF2\000\001\000\000zz' > "$FD/f.woff2"
printf 'ttcf\000\001\000\000zz' > "$FD/g.ttc"
{ head -c 34 /dev/zero; printf 'LP\000\001zz'; } > "$FD/h.eot"
git -C "$RD11" add -A
fd_tree=$(git -C "$RD11" write-tree) || exit 2
tsv_in "$RD11" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "unsigned fonts with matching signatures"
expect_count 8 '^media-signoff' "all eight fonts need a line"
[ "$(git -C "$RD11" write-tree)" = "$fd_tree" ] && ok || bad "unsigned font scan changed the index"
for f in a.ttf b.ttf c.otf d.otf e.woff f.woff2 g.ttc h.eot; do
    font_path="frontend/public/fonts/$f"
    expect_out "media-signoff${TAB}privacy${TAB}staged${TAB}MEDIA-SIGNOFF: $font_path " "unsigned font: $f"
    printf '%s %s\n' "$(git -C "$RD11" rev-parse ":$font_path")" "$font_path" >> "$RD11/.githooks/media-signoff.txt"
done
git -C "$RD11" add .githooks/media-signoff.txt
tsv_in "$RD11" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "signed fonts with matching signatures pass"
git -C "$RD11" commit -q -m fonts
printf 'wOFF\000\001\000\000zz' > "$FD/x.ttf"
printf '\001\377\000\203zz\000\021' > "$FD/y.woff2"
printf 'plain text in a font file\n' > "$FD/z.otf"
printf 'OTTO\000\001\000\000zz' > "$FD/w.ttc"
printf 'OTTO\000\001\000\000zz' > "$FD/v.woff"
printf "$B_PNG" > "$FD/t.ttf"
{ head -c 34 /dev/zero; printf 'XY\000\001zz'; } > "$FD/u.eot"
printf 'wOFF\000\001\000\000zz' > "$RD11/src/blob.bin"
printf 'true\000\012\000\200zz' > "$RD11/src/blob.dat"
git -C "$RD11" add -A
tsv_in "$RD11" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "fonts without the signature of their type"
for f in x.ttf y.woff2 z.otf w.ttc v.woff u.eot t.ttf; do
    expect_out "BINARY: frontend/public/fonts/$f — content does not start with a signature of the font type" "font signature refused: $f"
done
expect_out "BINARY: src/blob.bin — git treats this file as binary" "a font signature under another name is opaque"
expect_out "BINARY: src/blob.dat — git treats this file as binary" "a font signature under a data name is opaque"
expect_out "MEDIA-SIGNOFF: frontend/public/fonts/t.ttf" "image content under a font name needs a sign-off as well"
expect_count 7 '^media-signoff' "all unsigned fonts need lines even with invalid signatures"

# paths: local path in a file name, denied kit files
R11="$TMP/r11"
new_repo "$R11"
LP_DIR="x/$(printf 'ho%s' me)/zzuser"
mkdir -p "$R11/$LP_DIR" "$R11/.githooks"
printf 'n\n' > "$R11/$LP_DIR/n.txt"
printf 'Zz\n' > "$R11/.githooks/private-patterns.local.re"
printf '# local\n' > "$R11/.githooks/config.local.sh"
git -C "$R11" add -f -A
tsv_in "$R11" env SKADIA_ALLOW_PRIVATE_PATH_ADDS=1 SKADIA_HOOK_NO_LOCAL_CONFIG=1 "$KIT/guard-scan" --staged --format tsv
expect_status 1 "paths: staged"
expect_out "PATH: $LP_DIR/n.txt — local home directory path" "local path in a file name"
expect_out "DENIED-PATH: .githooks/private-patterns.local.re" "legacy pattern list is denied"
expect_out "DENIED-PATH: .githooks/config.local.sh" "local config is denied"

# coordinate key and single number; opaque runs
R12="$TMP/r12"
new_repo "$R12"
mkdir -p "$R12/src"
KEY_LAT="$(printf 'la%s' t)"
printf '%s: -%s.12345,\n' "$KEY_LAT" 42 > "$R12/src/geo.go"
printf '%s: -%s.12345,\n' "$KEY_LAT" 42 > "$R12/src/geo_test.go"
printf '%s = -%s.123\n' "$KEY_LAT" 42 > "$R12/src/short.go"
printf 'Longitude = "-%s.5678"\n' 140 > "$R12/src/up.py"
RUN_1024="$(head -c 1024 /dev/zero | tr '\0' 'Q')"
RUN_1023="$(head -c 1023 /dev/zero | tr '\0' 'Q')"
printf 'blob = "%s"\n' "$RUN_1024" > "$R12/src/run.go"
printf 'blob = "%s"\n' "$RUN_1023" > "$R12/src/run_short.go"
printf '"integrity": "%s"\n' "$RUN_1024" > "$R12/package-lock.json"
printf 'x = "%s"\n' "$RUN_1024" > "$R12/src/allowed.txt"
git -C "$R12" add -A
tsv_in "$R12" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "coordinate keys and runs: staged"
expect_out "coordinate value in src/geo.go:1:" "key and single number"
expect_out "coordinate value in src/up.py:1:" "key in another case"
expect_no_out "geo_test.go" "tests are exempt from coordinate keys"
expect_no_out "short.go" "three decimals are not a coordinate value"
expect_out "opaque encoded run in src/run.go:1: 1024 consecutive" "1024-character run"
expect_no_out "$RUN_1024" "run content is not printed"
expect_no_out "run_short.go" "1023-character run passes"
expect_no_out "package-lock.json" "lock files are exempt from runs"
KIT_OA="$TMP/kit-oa"
cp -Rp "$KIT" "$KIT_OA"
printf 'src/allowed.txt\n' >> "$KIT_OA/opaque-run-allowlist-paths.txt"
tsv_in "$R12" "$KIT_OA/guard-scan" --staged --format tsv
expect_no_out "src/allowed.txt" "allowlisted path is exempt from runs"
printf '../x\n' >> "$KIT_OA/opaque-run-allowlist-paths.txt"
run_in "$R12" "$KIT_OA/guard-scan" --staged --format tsv
expect_status 2 "dangerous allowlist entry is refused"

# wrapped output: runs on consecutive lines of one file add up
R12W="$TMP/r12w"
new_repo "$R12W"
mkdir -p "$R12W/src"
W64="$(head -c 64 /dev/zero | tr '\0' 'Q')"
W31="$(head -c 31 /dev/zero | tr '\0' 'Q')"
H60="$(head -c 60 /dev/zero | tr '\0' 'a')"
awk -v w="$W64" 'BEGIN { for (i = 0; i < 20; i++) print w; print "QQ==" }' > "$R12W/src/wrapped.txt"
awk -v w="$H60" 'BEGIN { print "data = `"; for (i = 0; i < 20; i++) print "    " w; print "`" }' > "$R12W/src/hexdump.go"
awk -v w="$W31" 'BEGIN { for (i = 0; i < 40; i++) print w }' > "$R12W/src/short.txt"
awk 'BEGIN { for (i = 0; i < 200; i++) printf "word%d\n", i }' > "$R12W/src/words.txt"
awk 'BEGIN { for (i = 0; i < 60; i++) { s = "test_zz_case_number_" i "_checks_"; for (j = 0; j < i % 7; j++) s = s "more_"; print s "result" } }' > "$R12W/src/names.sh"
git -C "$R12W" add -A
tsv_in "$R12W" "$KIT/guard-scan" --staged --format tsv
expect_out "opaque encoded run in src/wrapped.txt:1: 1282 base64 or hex characters on 21 consecutive lines" "wrapped base64 run"
expect_out "opaque encoded run in src/hexdump.go:2: 1200 base64 or hex characters on 20 consecutive lines" "indented hex dump run"
expect_no_out "short.txt" "lines below the wrap length do not add up"
expect_no_out "words.txt" "a word list does not add up"
expect_no_out "names.sh" "a list of long names with varying width does not add up"
git -C "$R12W" commit -q -m wrapped
# wrapped string literals: one pair of quotes per line, an operator before
# or a separator after it; 14 lines of 76 characters add up to 1064
W76="$(head -c 76 /dev/zero | tr '\0' 'Q')"
lit_lines() {
    # lit_lines <prefix> <suffix> <width text>: 14 lines, then a short one
    local i
    for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14; do printf '    %s%s%s\n' "$1" "$3" "$2"; done
    printf '    %sQQ==%s\n' "$1" "$2"
}
{ printf 'const blob =\n'; lit_lines '"' '" +' "$W76"; } > "$R12W/src/lit_plus.js"
{ printf 'blob = (\n'; lit_lines "'" "'" "$W76"; printf ')\n'; } > "$R12W/src/lit_implicit.py"
{ printf 'blobs = [\n'; lit_lines "'" "'," "$W76"; printf ']\n'; } > "$R12W/src/lit_list.py"
{ printf '$blob = ""\n'; lit_lines '. "' '"' "$W76"; printf ';\n'; } > "$R12W/src/lit_dot.php"
{ printf '#define BLOB \\\n'; lit_lines '"' '" \' "$W76"; } > "$R12W/src/lit_cont.h"
{ printf 'const b = [\n'; lit_lines '`' '` ;' "$W76"; } > "$R12W/src/lit_tick.ts"
{ printf 'const c =\n'; lit_lines '"' '" + "' "$W76"; } > "$R12W/src/lit_open.js"
awk -v w="$W76" 'BEGIN { for (i = 0; i < 14; i++) printf "    \"%s%s\" +\n", w, substr("QQQQQQQ", 1, i % 3) }' > "$R12W/src/lit_varied.js"
awk -v w="$W31" 'BEGIN { for (i = 0; i < 40; i++) printf "    \"%s\" +\n", w }' > "$R12W/src/lit_short.js"
git -C "$R12W" add -A
tsv_in "$R12W" "$KIT/guard-scan" --staged --format tsv
expect_out "opaque encoded run in src/lit_plus.js:2: 1066 base64 or hex characters on 15 consecutive lines" "wrapped literals joined with +"
expect_out "opaque encoded run in src/lit_implicit.py:2: 1066" "wrapped literals without an operator"
expect_out "opaque encoded run in src/lit_list.py:2: 1066" "wrapped literals in a list"
expect_out "opaque encoded run in src/lit_dot.php:2: 1066" "wrapped literals after a leading operator"
expect_out "opaque encoded run in src/lit_cont.h:2: 1066" "wrapped literals with a line continuation"
expect_out "opaque encoded run in src/lit_tick.ts:2: 1066" "wrapped backtick literals"
expect_no_out "lit_open.js" "a line with two literals is not one literal"
expect_no_out "lit_varied.js" "literals of varying width do not add up"
expect_no_out "lit_short.js" "literals below the wrap length do not add up"
git -C "$R12W" commit -q -m literals
awk -v w="$W64" 'BEGIN { for (i = 0; i < 12; i++) { print w; print "  }," } }' > "$R12W/src/split.txt"
git -C "$R12W" add -A
tsv_in "$R12W" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "lines separated by other lines do not add up"

# data files of the kit come from the scanned change: the index for staged
# changes, the tip commit for a range; entries are validated
RD="$TMP/rd"
new_repo "$RD"
mkdir -p "$RD/.githooks" "$RD/src" "$RD/big"
cp "$SRC_KIT/opaque-run-allowlist-paths.txt" "$SRC_KIT/filename-templates.allow" "$SRC_KIT"/large-files-allowlist-* "$RD/.githooks/"
git -C "$RD" add -A && git -C "$RD" commit -q -m kit-data
printf 'x = "%s"\n' "$RUN_1024" > "$RD/src/blob.txt"
yes 'plain words' | head -c 600000 > "$RD/big/data.txt"
git -C "$RD" add src big
tsv_in "$RD" "$KIT/guard-scan" --staged --format tsv
expect_out "opaque encoded run in src/blob.txt:1:" "data files: run without an allowlist entry"
expect_out "LARGE_FILE: big/data.txt" "data files: large file without an allowlist entry"
printf 'src/blob.txt\n' >> "$RD/.githooks/opaque-run-allowlist-paths.txt"
printf 'big/\n' >> "$RD/.githooks/large-files-allowlist-paths.txt"
tsv_in "$RD" "$KIT/guard-scan" --staged --format tsv
expect_out "opaque encoded run in src/blob.txt:1:" "data files: an entry only in the work tree does not count"
git -C "$RD" add .githooks
tsv_in "$RD" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "data files: entries staged with the change count"
git -C "$RD" commit -q -m allowed
tsv_in "$RD" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_status 0 "data files: entries in the tip commit count"
printf '/abs/\n' >> "$RD/.githooks/large-files-allowlist-paths.txt"
git -C "$RD" add .githooks
run_in "$RD" "$KIT/guard-scan" --staged --format tsv
expect_status 2 "data files: a dangerous entry in the change is refused"
git -C "$RD" show HEAD:.githooks/large-files-allowlist-paths.txt > "$RD/.githooks/large-files-allowlist-paths.txt"
git -C "$RD" add .githooks
printf '.*\n' > "$RD/.githooks/large-files-allowlist-basenames.re"
git -C "$RD" add .githooks
run_in "$RD" "$KIT/guard-scan" --staged --format tsv
expect_status 2 "data files: a basename regex that matches any name is refused"
expect_out "matches an arbitrary file name" "data files: basename regex message"
git -C "$RD" show HEAD:.githooks/large-files-allowlist-basenames.re > "$RD/.githooks/large-files-allowlist-basenames.re"
git -C "$RD" add .githooks

# a symlink into a sibling directory whose name starts with the repository's
RSL="$TMP/rsl"
new_repo "$RSL"
mkdir -p "$TMP/rsl-data"
ln -s ../rsl-data/tracks "$RSL/link1"
ln -s ./README.md "$RSL/link2"
git -C "$RSL" add -A
tsv_in "$RSL" "$KIT/guard-scan" --staged --format tsv
expect_out "SYMLINK: link1 → ../rsl-data/tracks resolves outside the repository" "symlink into a sibling directory with the repository's name as prefix"
expect_no_out "link2" "symlink inside the repository passes"

# containers
R13="$TMP/r13"
new_repo "$R13"
mkdir -p "$R13/nb" "$R13/data"
printf '{}\n' > "$R13/nb/a.ipynb"
printf '{\n "cells": [],\n "nbformat": 4\n}\n' > "$R13/data/doc.json"
printf 'version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize 12\n' "$(printf '%064d' 1)" > "$R13/data/big.bin"
printf '*.dat filter=store\n' > "$R13/.gitattributes"
printf '[submodule "x"]\n\tpath = x\n' > "$R13/.gitmodules"
git -C "$R13" add -A
tsv_in "$R13" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "containers: staged"
expect_out "NOTEBOOK: nb/a.ipynb" "notebook by name"
expect_out "NOTEBOOK: data/doc.json" "notebook by content"
expect_out "STORAGE-POINTER: data/big.bin" "storage pointer file"
expect_out "ATTRIBUTES: .gitattributes:1" "filter attribute"
expect_out "SUBMODULE: .gitmodules" "submodule configuration"

# secrets: local hosts are dropped before the cap of three
R14="$TMP/r14"
new_repo "$R14"
mkdir -p "$R14/src"
SCHEME="$(printf 'postgre%s' s)://"
{
    printf 'a %szz:zzpass11''@''localhost/db\n' "$SCHEME"
    printf 'b %szz:zzpass12''@''db/db\n' "$SCHEME"
    printf 'c %szz:zzpass13''@''postgres:5432/db\n' "$SCHEME"
    printf 'd %szz:zzpass14''@''db.zz-synthetic.invalid/db\n' "$SCHEME"
} > "$R14/src/dsn.go"
git -C "$R14" add -A
tsv_in "$R14" "$KIT/guard-scan" --staged --format tsv
expect_out "SECRET[POSTGRES_URI_WITH_CREDS]:" "credential after three local hosts is reported"

# redaction of the new file rules
tsv_in "$R13" "$KIT/guard-scan" --staged --format tsv --redact
expect_status 1 "redacted containers"
expect_no_out "nb/a.ipynb" "redaction hides paths of file findings"
expect_out "container${TAB}privacy${TAB}staged${TAB}container (privacy finding; details redacted)" "redacted line keeps the rule"

# text profiles and record mode
R15="$TMP/r15"
new_repo "$R15"
OWN_MAIL="zz-author@$(printf 'zz-synthetic-mail').$(printf 'o%s' rg)"
FOREIGN_MAIL="zz-other@$(printf 'zz-synthetic-mail').$(printf 'o%s' rg)"
printf 'fix: keep counters\n\nReported-by: Zz <%s>\n' "$OWN_MAIL" > "$TMP/msg-own.txt"
printf 'fix: keep counters\n\nReported-by: Zz <%s>\n' "$FOREIGN_MAIL" > "$TMP/msg-foreign.txt"
printf 'fix: keep counters\n\nSee zz@example.com and no-reply@zz.test\n' > "$TMP/msg-allowed.txt"
printf 'fix: keep counters\n\nSee no-reply@zz-service.%s\n' "$(printf 'o%s' rg)" > "$TMP/msg-noreply.txt"
run_in "$R15" env GIT_AUTHOR_EMAIL="$OWN_MAIL" "$KIT/commit-msg" "$TMP/msg-own.txt"
expect_status 0 "commit-msg: own author address passes"
run_in "$R15" env GIT_AUTHOR_EMAIL="$OWN_MAIL" "$KIT/commit-msg" "$TMP/msg-foreign.txt"
expect_status 1 "commit-msg: foreign address blocks"
expect_out "  e-mail address: 3:Reported-by: Zz <$FOREIGN_MAIL>" "commit-msg: e-mail line reported"
run_in "$R15" "$KIT/commit-msg" "$TMP/msg-allowed.txt"
expect_status 0 "commit-msg: reserved example domains pass"
run_in "$R15" "$KIT/commit-msg" "$TMP/msg-noreply.txt"
expect_status 1 "commit-msg: a no-reply address on another domain blocks"
git -C "$R15" config skadia.guard.allowedEmail "$FOREIGN_MAIL"
run_in "$R15" "$KIT/commit-msg" "$TMP/msg-foreign.txt"
expect_status 0 "commit-msg: configured allowed address passes"
git -C "$R15" config --unset skadia.guard.allowedEmail
tsv_in "$R15" "$KIT/guard-scan" --format tsv --profile commit-message --text-file "$TMP/msg-foreign.txt" --redact
expect_status 1 "text mode: redacted"
expect_no_out "$FOREIGN_MAIL" "text mode: redaction hides the address"
expect_out "email${TAB}privacy${TAB}text${TAB}email (privacy finding; details redacted)" "text mode: redacted rule"
mkdir -p "$R15/.git/skadia-guard/reports"
run_in "$R15" "$KIT/guard-scan" --profile commit-message --text-file "$TMP/msg-foreign.txt" --report "$R15/.git/skadia-guard/reports/text-report.txt"
expect_status 0 "text mode: report does not block"
if [ "$(stat -c %a "$R15/.git/skadia-guard/reports/text-report.txt" 2>/dev/null)" = "600" ]; then ok; else bad "text mode: report mode is not 0600"; fi

REC="$TMP/records"
{
    printf 'c1\000%s\000%s\000fix: one\n\nBy %s\n\000' "$OWN_MAIL" "$OWN_MAIL" "$OWN_MAIL"
    printf 'c2\000%s\000%s\000fix: two\n\nBy %s\n\000' "$OWN_MAIL" "$OWN_MAIL" "$FOREIGN_MAIL"
    printf 'c3\000\000\000docs: %s notes\000' "$WF_REVIEW"
} > "$REC"
tsv_in "$R15" "$KIT/guard-scan" --format tsv --profile commit-message --records "$REC"
expect_status 1 "records: findings"
expect_count 2 '.' "records: two findings"
expect_out "email${TAB}privacy${TAB}c2${TAB}e-mail address: 3:By $FOREIGN_MAIL" "records: foreign address in record c2"
expect_out "workflow-wording${TAB}wording${TAB}c3${TAB}workflow term: 1:docs:" "records: workflow term in record c3"
printf 'c1\000a\000b\000text' > "$TMP/rec-open"
run_in "$R15" "$KIT/guard-scan" --profile commit-message --records "$TMP/rec-open"
expect_status 2 "records: missing final NUL"
printf 'c1\000a\000b\000text\000c2\000' > "$TMP/rec-short"
run_in "$R15" "$KIT/guard-scan" --profile commit-message --records "$TMP/rec-short"
expect_status 2 "records: incomplete record"
printf 'c 1\000a\000b\000text\000' > "$TMP/rec-id"
run_in "$R15" "$KIT/guard-scan" --profile commit-message --records "$TMP/rec-id"
expect_status 2 "records: invalid id"
printf '' > "$TMP/rec-empty"
run_in "$R15" "$KIT/guard-scan" --profile commit-message --records "$TMP/rec-empty"
expect_status 0 "records: empty input"
run_in "$R15" "$KIT/guard-scan" --profile nosuch --records "$TMP/rec-empty"
expect_status 2 "records: unknown profile"

# secret patterns in every text profile; allowlisted values and local DSN
# hosts pass
{
    printf 'fix: keep counters\n\nkey %s\ntoken %s\n%s\n' "$AWS_KEY" "$GH_TOKEN" "$KEY_HEAD"
} > "$TMP/secmsg"
for prof in commit-message public-body ref-name; do
    tsv_in "$R15" "$KIT/guard-scan" --format tsv --profile "$prof" --text-file "$TMP/secmsg"
    expect_status 1 "secret patterns ($prof)"
    expect_out "secret${TAB}privacy${TAB}text${TAB}SECRET[AWS_ACCESS_KEY]: line 3" "secret patterns ($prof): key"
    expect_out "SECRET[GITHUB_PAT_classic]: line 4" "secret patterns ($prof): token"
    expect_out "SECRET[PRIVATE_KEY_BLOCK]: line 5" "secret patterns ($prof): private key block"
    expect_no_out "${GH_TOKEN:12:20}" "secret patterns ($prof): value masked"
done
# public-body: the home directory of the hosting platform's CI runner is no
# local path there; other home directories and the other profiles still are
RUNNER_PATH="/$(printf 'ho%s' me)/$(printf 'runne%s' r)/work/zz/zz/main.go:12"
RUNNER_ADMIN="/$(printf 'ho%s' me)/$(printf 'runne%s' radmin)/x"
printf 'Error at %s\n' "$RUNNER_PATH" > "$TMP/runner.txt"
tsv_in "$R15" "$KIT/guard-scan" --format tsv --profile public-body --text-file "$TMP/runner.txt"
expect_no_out "local-path" "public-body: the CI runner's home directory is no local path"
printf 'Error at %s\nand %s\n' "$RUNNER_PATH" "$RUNNER_ADMIN" > "$TMP/runner2.txt"
tsv_in "$R15" "$KIT/guard-scan" --format tsv --profile public-body --text-file "$TMP/runner2.txt"
expect_out "local-path${TAB}privacy${TAB}text${TAB}local/private detail: 2:" "public-body: another home directory still is"
tsv_in "$R15" "$KIT/guard-scan" --format tsv --profile commit-message --text-file "$TMP/runner.txt"
expect_out "local-path${TAB}privacy" "commit-message: the CI runner's home directory is a local path"
printf 'c1\000\000\000fix: one\n\n%s\000c2\000\000\000fix: two\000' "$AWS_KEY" > "$TMP/secrec"
tsv_in "$R15" "$KIT/guard-scan" --format tsv --profile commit-message --records "$TMP/secrec"
expect_out "secret${TAB}privacy${TAB}c1${TAB}SECRET[AWS_ACCESS_KEY]: line 3" "secret patterns in a record"
expect_count 1 '.' "secret patterns: only the record with the key"
printf 'fix: x\n\n%szz:changeme''@''db.example.com/x\n%szz:zzpass11''@''localhost/x\n' "$SCHEME" "$SCHEME" > "$TMP/secok"
tsv_in "$R15" "$KIT/guard-scan" --format tsv --profile commit-message --text-file "$TMP/secok"
expect_status 0 "secret patterns: allowlisted value and local DSN host pass"

# message files after an editor: only lines that start with the comment
# character in the first column are dropped, and everything from the
# scissors line on when comment lines and then nothing or the appended diff
# follow it (the block `git commit -v` writes)
printf 'docs: add notes\n\n  #trip to %s\n' "$HOME_PATH" > "$TMP/cmsg1"
run_in "$R15" "$KIT/commit-msg" "$TMP/cmsg1"
expect_status 1 "an indented comment character is scanned"
expect_out "local/private detail: 3:  #trip" "indented comment line: finding"
printf 'docs: add notes\n# %s in a comment\n' "$HOME_PATH" > "$TMP/cmsg2"
run_in "$R15" "$KIT/commit-msg" "$TMP/cmsg2"
expect_status 0 "a comment line in the first column is dropped"
SCISSORS="------------------------ >8 ------------------------"
printf 'docs: add notes\n# %s\n# Keep the line above.\n# Below it is ignored.\ndiff --git a/x b/x\n+%s 3 of the %s uses %s\n' \
    "$SCISSORS" "$(printf 'tas%s' k)" "$(printf 'pla%s' n)" "$AGENT_A" > "$TMP/cmsg3"
run_in "$R15" "$KIT/commit-msg" "$TMP/cmsg3"
expect_status 0 "text below the scissors block is not scanned"
# a message given with -F or -m keeps the text after a lone scissors line
printf 'docs: add notes\n\n# %s\nsee %s\n' "$SCISSORS" "$HOME_PATH" > "$TMP/cmsg3b"
run_in "$R15" "$KIT/commit-msg" "$TMP/cmsg3b"
expect_status 1 "a scissors line without a comment line after it does not cut"
expect_out "3:see $HOME_PATH" "text after a lone scissors line: finding"
printf 'docs: add notes\n# %s\n\n# x\nsee %s\n' "$SCISSORS" "$HOME_PATH" > "$TMP/cmsg3c"
run_in "$R15" "$KIT/commit-msg" "$TMP/cmsg3c"
expect_status 1 "a scissors line followed by an empty line does not cut"
printf 'docs: add notes\n; %s in a comment\n#%s here\n' "$HOME_PATH" "$HOME_PATH" > "$TMP/cmsg4"
git -C "$R15" config core.commentChar ';'
run_in "$R15" "$KIT/commit-msg" "$TMP/cmsg4"
expect_status 1 "another comment character: lines starting with # are scanned"
expect_out "2:#$HOME_PATH here" "another comment character: the # line is reported"
printf 'docs: add notes\n; %s\n; Keep the line above.\ndiff --git a/x b/x\nsee %s\n' "$SCISSORS" "$HOME_PATH" > "$TMP/cmsg5"
run_in "$R15" "$KIT/commit-msg" "$TMP/cmsg5"
expect_status 0 "another comment character: the scissors block cuts"
printf 'docs: add notes\n; %s\n# not a comment here\nsee %s\n' "$SCISSORS" "$HOME_PATH" > "$TMP/cmsg6"
run_in "$R15" "$KIT/commit-msg" "$TMP/cmsg6"
expect_status 1 "another comment character: a # line after the scissors line does not cut"
# the same through git itself: `commit -v` appends the diff below the
# scissors block, `commit -F` keeps a lone scissors line and what follows
R15S="$TMP/r15s"
new_repo "$R15S"
git -C "$R15S" config core.hooksPath "$KIT"
mkdir -p "$R15S/src"
printf 'see %s of the %s\n' "$WF_WORD" "$WF_REVIEW" > "$R15S/src/notes.txt"
git -C "$R15S" add src/notes.txt
run_in "$R15S" env GIT_EDITOR="sh -c 'printf \"docs: add notes\\n\" > \"\$0.n\" && cat \"\$0\" >> \"\$0.n\" && mv \"\$0.n\" \"\$0\"'" \
    git commit -q -v
expect_status 0 "git commit -v: the appended diff is not scanned"
for cc in ';' '#'; do
    git -C "$R15S" config core.commentChar "$cc"
    printf 'see %s of the %s again\n' "$WF_WORD" "$WF_REVIEW" >> "$R15S/src/notes.txt"
    git -C "$R15S" add src/notes.txt
    run_in "$R15S" env GIT_EDITOR="sh -c 'printf \"docs: add more notes\\n\" > \"\$0.n\" && cat \"\$0\" >> \"\$0.n\" && mv \"\$0.n\" \"\$0\"'" \
        git commit -q -v
    expect_status 0 "git commit -v with comment character $cc: the appended diff is not scanned"
done
git -C "$R15S" config --unset core.commentChar
printf 'x\n' >> "$R15S/src/notes.txt"
git -C "$R15S" add src/notes.txt
printf 'docs: add notes\n\n# %s\nsee %s\n' "$SCISSORS" "$HOME_PATH" > "$TMP/cmsg7"
run_in "$R15S" git commit -q -F "$TMP/cmsg7"
expect_status 1 "git commit -F: text after a lone scissors line blocks"
expect_out "see $HOME_PATH" "git commit -F: the line after the scissors line is reported"
git -C "$R15" config --unset core.commentChar

# a failing read of the allowed identities is an engine error
REAL_GIT="$(command -v git)"
mkdir -p "$TMP/gitfail"
printf '#!/bin/sh\ncase "$*" in *"--get-all skadia.guard.allowedEmail"*) exit 3 ;; esac\nexec "%s" "$@"\n' "$REAL_GIT" > "$TMP/gitfail/git"
chmod +x "$TMP/gitfail/git"
run_in "$R15" env PATH="$TMP/gitfail:$PATH" "$KIT/guard-scan" --profile commit-message --text-file "$TMP/msg-foreign.txt"
expect_status 2 "e-mail rule: a failing git config is an engine error"
printf 'c1\000a@zz.invalid\000a@zz.invalid\000fix: one\000' > "$TMP/idrec"
run_in "$R15" env PATH="$TMP/gitfail:$PATH" "$KIT/guard-scan" --profile commit-message --identities --records "$TMP/idrec"
expect_status 2 "identity rule: a failing git config is an engine error"
# strict mode: no fallback to user.email when skadia.guard.allowedEmail is
# unset in the repository's own config; outside strict mode the fallback
# stays
R15S="$TMP/r15s"
new_repo "$R15S"
strict_setup "$R15S"
printf 'c1\000dev@example.com\000dev@example.com\000fix: one\000' > "$TMP/idrec-own"
run_in "$R15S" "$KIT/guard-scan" --profile commit-message --identities --records "$TMP/idrec-own"
expect_status 0 "identity rule, strict mode: the allowed identity passes"
git -C "$R15S" config --unset-all skadia.guard.allowedEmail
run_in "$R15S" "$KIT/guard-scan" --profile commit-message --identities --records "$TMP/idrec-own"
expect_status 2 "identity rule, strict mode: unset allowedEmail is an engine error"
expect_out "strict mode: skadia.guard.allowedEmail is not set" "identity rule, strict mode: unset key named"
expect_out "re-run scripts/dev/install-guard.sh" "identity rule, strict mode: the fix names the setup script"
expect_count 1 "allowedEmail is not set" "identity rule, strict mode: one-line fix"
git -C "$R15S" config skadia.guard.strict false
run_in "$R15S" "$KIT/guard-scan" --profile commit-message --identities --records "$TMP/idrec-own"
expect_status 0 "identity rule outside strict mode: user.email is the default"
git -C "$R15S" config --unset skadia.guard.strict

# e-mail addresses in changes: the reserved domains exactly, in any case
R15E="$TMP/r15e"
AT='@'
new_repo "$R15E"
mkdir -p "$R15E/src"
{
    printf 'a zz%stest.de\n' "$AT"
    printf 'b zz%susers.noreply.github.com.zzevil.de\n' "$AT"
    printf 'c zz%sexample.de\n' "$AT"
    printf 'd zz%ssub.example.com\n' "$AT"
    printf 'e ZZ%sEXAMPLE.ORG\n' "$AT"
    printf 'f zz%shost.zz.invalid\n' "$AT"
    printf 'g 123+zz%susers.noreply.github.com\n' "$AT"
} > "$R15E/src/mails.txt"
git -C "$R15E" add -A
tsv_in "$R15E" "$KIT/guard-scan" --staged --format tsv
expect_out "PII_EMAIL: 3 personal email address(es)" "e-mail allowlist: lookalike domains are reported"
expect_out "zz${AT}test.de" "e-mail allowlist: a real domain under a reserved name"
expect_out "zz${AT}users.noreply.github.com.zzevil.de" "e-mail allowlist: service domain as a prefix"
# a no-reply local part on another domain is an address like any other
git -C "$R15E" commit -q --no-verify -m mails
printf 'h noreply%szz-service.de\n' "$AT" > "$R15E/src/noreply.txt"
git -C "$R15E" add -A
tsv_in "$R15E" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "e-mail allowlist: a no-reply address on another domain"
expect_out "PII_EMAIL: 1 personal email address(es) in diff (samples: noreply${AT}zz-service.de,)" "e-mail allowlist: a no-reply address on another domain, sample"

# ===========================================================================
# 9. Private lists: words, terms, zones, paths, texts, compile step,
#    suppression, touch rule, strict mode, redaction, work directory
# ===========================================================================
# p_diff <repo> <path> <line...>: diff-file scan inside <repo>, tsv in OUT.
p_diff() {
    local r="$1" path="$2"
    shift 2
    diff_for "$path" "$@" > "$TMP/p.diff"
    tsv_in "$r" "$KIT/guard-scan" --format tsv --diff-file "$TMP/p.diff"
}
RP="$TMP/rp"
new_repo "$RP"
priv_setup "$RP"
PWD_UPPER="$(printf '%s' "$PW_A" | tr '[:lower:]' '[:upper:]')"

# words
p_diff "$RP" src/a.txt "see ($PW_A), now"
expect_status 1 "word next to punctuation"
expect_out "private-word${TAB}privacy${TAB}diff${TAB}private word (\"$PW_A\") in src/a.txt:1: see ($PW_A), now" "word finding names word and line"
p_diff "$RP" src/a.txt "x $PWD_UPPER y"
expect_out "private word (\"$PW_A\") in src/a.txt:1:" "word in another ASCII case"
p_diff "$RP" src/a.txt "$PW_UP" "$PW_LO"
expect_count 2 "^private-word${TAB}" "non-ASCII letter in both cases (two list entries)"
p_diff "$RP" src/a.txt "${PW_A}ish and pre${PW_A}"
expect_status 0 "a word inside a longer word passes"
# non-ASCII spaces and punctuation separate words: typographic quotes of
# both kinds, guillemets, no-break space, en and em dash, ellipsis
PW_CAP="$(printf '%s' "${PW_A:0:1}" | tr '[:lower:]' '[:upper:]')${PW_A:1}"
p_diff "$RP" src/a.txt \
    "Ausflug nach $(printf '\342\200\236')${PW_CAP}$(printf '\342\200\234')" \
    "see $(printf '\342\200\234')${PW_A}$(printf '\342\200\235') here" \
    "Ziel: $(printf '\302\253')${PW_A}$(printf '\302\273')" \
    "${PW_CAP}$(printf '\302\240')H$(printf '\303\274')tte" \
    "${PW_CAP}$(printf '\342\200\223')Weg" \
    "x$(printf '\342\200\224')${PW_A}" \
    "${PW_A}$(printf '\342\200\246')"
expect_count 7 "^private-word${TAB}" "words next to non-ASCII punctuation and spaces"
# glued forms: digits attached, camelCase parts
p_diff "$RP" src/a.txt "${PW_CAP}2024.md notes" "${PW_A}Strasse" "see pre${PW_CAP}" "x 2024${PW_A}"
expect_count 4 "^private-word${TAB}" "words glued to digits or in camelCase"
# an upper-case run (an acronym) directly before a capitalised word
p_diff "$RP" src/a.txt "parseGPX${PW_CAP}" "HTTP${PW_CAP}Client" "XY${PW_CAP}"
expect_count 3 "^private-word${TAB}" "words after an upper-case run"
p_diff "$RP" src/a.txt "HTTP${PWD_UPPER}" "${PWD_UPPER}S"
expect_status 0 "a word inside an upper-case run passes"
# a word with a non-ASCII letter inside stays one word
p_diff "$RP" src/a.txt "the $PW_UML here"
expect_out "private word (\"$PW_UML\")" "word with an umlaut matches as one word"
p_diff "$RP" src/a.txt "the ${PW_UML%%$(printf '\303\274')*} ${PW_UML#*$(printf '\303\274')} here"
expect_status 0 "parts of a word with an umlaut do not match"
p_diff "$RP" src/a.txt "plain text"
expect_status 0 "clean line passes"

# terms
p_diff "$RP" src/a.txt "see x/$PT_B/map"
expect_out "private term (\"$PT_B\") in src/a.txt:1:" "term across a path separator"
p_diff "$RP" src/a.txt "$(printf '%s' "$PT_A" | tr '[:lower:]' '[:upper:]') here"
expect_out "private term (\"$PT_A_LC\")" "term in another ASCII case"
p_diff "$RP" src/a.txt "only $PT_ALLOW here"
expect_status 0 "an allow entry removes a term"
p_diff "$RP" .githooks/commit-msg "x $PT_A"
expect_out "private term (\"$PT_A_LC\") in .githooks/commit-msg:1:" "no path exemption for guard fixtures"
# separators: every run of whitespace, no-break and other Unicode spaces,
# hyphens, dashes and underscores counts as one space
PT_A1="${PT_A%% *}"
PT_A2="${PT_A#* }"
p_diff "$RP" src/a.txt \
    "a ${PT_A1}$(printf '\302\240')${PT_A2} b" \
    "a ${PT_A1}  ${PT_A2} b" \
    "a ${PT_A1}-${PT_A2} b" \
    "a ${PT_A1}_${PT_A2} b" \
    "a ${PT_A1}$(printf '\342\200\223')${PT_A2} b" \
    "a ${PT_A1}$(printf '\342\200\257')${PT_A2} b" \
    "a ${PT_A1}$(printf '\343\200\200')${PT_A2} b" \
    "a ${PT_A1}${TAB}- ${PT_A2} b" \
    "a ${PT_A1}$(printf '\342\200\212\342\200\220')${PT_A2} b"
expect_count 9 "^private-term${TAB}privacy${TAB}diff${TAB}private term \(\"$PT_A_LC\"\)" "term with other separators"
p_diff "$RP" src/a.txt "see ${PT_B%-*} ${PT_B#*-}" "see ${PT_B%-*}_${PT_B#*-}"
expect_count 2 "private term \(\"$PT_B\"\)" "a listed hyphen matches other separators; the entry is shown as listed"
p_diff "$RP" src/a.txt "a ${PT_A1}${PT_A2} b" "a ${PT_A1}.${PT_A2} b" "a ${PT_A1}/${PT_A2} b"
expect_status 0 "no separator or another punctuation mark is no match"
p_diff "$RP" src/a.txt "only ${PT_ALLOW% *}-${PT_ALLOW#* } here"
expect_status 0 "an allow entry also removes other spellings"
# a term broken across two consecutive added lines is reported at the first
p_diff "$RP" src/a.md "We went to ${PT_A1}" "${PT_A2} last week." "and back"
expect_status 1 "term across a line break"
expect_out "private term (\"$PT_A_LC\" with the next line) in src/a.md:1: We went to ${PT_A1}" "term across a line break: first line"
expect_count 1 "^private-term" "term across a line break: one finding"
p_diff "$RP" src/a.md "  * see ${PT_A1}-" "    ${PT_A2}-trail"
expect_out "private term (\"$PT_A_LC\" with the next line) in src/a.md:1:" "term across a line break with indentation and a hyphen"
p_diff "$RP" src/a.md "We went to ${PT_A1}" "" "${PT_A2} last week."
expect_status 0 "an empty line between the parts is no match"

# legacy pattern list: one case-insensitive search, no path exemption
printf '%s\n' 'ZzLegacyTerm' > "$TMP/legacy.re"
diff_for .githooks/commit-msg "a zzlegacyterm b" > "$TMP/p.diff"
OUT="$(cd "$RP" && SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS="$TMP/legacy.re" "$KIT/guard-scan" --format tsv --diff-file "$TMP/p.diff" 2>&1)"
expect_out "local private pattern in .githooks/commit-msg:1:" "legacy list: case-insensitive, guard fixtures included"

# zones
p_diff "$RP" src/z.txt "p $ZLAT, $ZLON"
expect_out "private-zone${TAB}privacy${TAB}diff${TAB}private zone (line 2 of zones.tsv: $ZLAT $ZLON) in src/z.txt:1:" "zone: decimals with a point on one line"
expect_no_out "46.0" "zone finding names the zone by its line only"
p_diff "$RP" src/z.txt "p ${ZLAT/./,}; ${ZLON/./,}"
expect_out "private zone (line 2 of zones.tsv:" "zone: decimals with a comma"
p_diff "$RP" src/z.txt "p $ZLAT_I7 $ZLON_I7"
expect_out "private zone (line 2 of zones.tsv: $ZLAT_I7 $ZLON_I7)" "zone: degrees x 10^7"
p_diff "$RP" src/z.txt "p $ZLAT_SC $ZLON_SC"
expect_out "private zone (line 2 of zones.tsv: $ZLAT_SC $ZLON_SC)" "zone: semicircles"
p_diff "$RP" src/z.txt "p ${ZLAT#-} S ${ZLON#-} W"
expect_out "private zone (line 2 of zones.tsv:" "zone: hemisphere letters"
p_diff "$RP" src/z_test.go "p -40.5001 $ZLON"
expect_status 0 "zone: a pair with the latitude outside every zone passes"
p_diff "$RP" src/z_test.go "q $ZLAT -140.5001"
expect_status 0 "zone: a pair with the longitude outside every zone passes"
# rule b with unchanged context
RZ="$TMP/rz"
new_repo "$RZ"
priv_setup "$RZ"
printf 'lon %s\nf2\nf3\nf4\nf5\nf6\nf7\nf8\n' "$ZLON" > "$RZ/z.txt"
git -C "$RZ" add z.txt && git -C "$RZ" commit -q -m z
printf 'lon %s\nf2\nf3\nlat %s\nf5\nf6\nf7\nf8\n' "$ZLON" "$ZLAT" > "$RZ/z.txt"
git -C "$RZ" add z.txt
tsv_in "$RZ" "$KIT/guard-scan" --staged --format tsv
expect_out "private zone (line 2 of zones.tsv: $ZLAT $ZLON) in z.txt:4:" "zone rule b: partner three lines away in unchanged context"
printf 'lon %s\nf2\nf3\nf4\nlat %s\nf6\nf7\nf8\n' "$ZLON" "$ZLAT" > "$RZ/z.txt"
git -C "$RZ" add z.txt
tsv_in "$RZ" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "zone rule b: partner four lines away passes"
printf 'lon %s\nlat %s\nf3\nf4\nf5\nf6\nf7\nf8\n' "$ZLON" "$ZLAT3" > "$RZ/z.txt"
git -C "$RZ" add z.txt
tsv_in "$RZ" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "zone rule b: a three-decimal number passes"

# paths (added paths only)
RPA="$TMP/rpa"
new_repo "$RPA"
priv_setup "$RPA"
printf 'x\n' > "$RPA/old-$PW_A.txt"
git -C "$RPA" add -A && git -C "$RPA" commit -q -m old
mkdir -p "$RPA/notes" "$RPA/${PP_A%/}" "$RPA/n"
printf 'x\n' > "$RPA/notes/$PT_A.md"
printf 'x\n' > "$RPA/n/$PW_A-list.txt"
printf 'x\n' > "$RPA/${PP_A}a.txt"
printf 'x\n' > "$RPA/n/zzlegacyterm.txt"
printf 'y\n' >> "$RPA/old-$PW_A.txt"
git -C "$RPA" add -A
OUT="$(cd "$RPA" && SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS="$TMP/legacy.re" "$KIT/guard-scan" --staged --format tsv 2>&1)"
expect_out "PRIVATE-PATH: notes/$PT_A.md — the path matches a local private list (term \"$PT_A_LC\")" "term in a file name"
expect_out "PRIVATE-PATH: n/$PW_A-list.txt — the path matches a local private list (word \"$PW_A\")" "word in a file name"
expect_out "PRIVATE-PATH: ${PP_A}a.txt — the path matches a local private list (prefix \"$PP_A\")" "path prefix list"
expect_out "PRIVATE-PATH: n/zzlegacyterm.txt" "legacy pattern in a file name"
expect_no_out "PRIVATE-PATH: old-" "a modified path is not checked again"

# texts: commit message, record, ref name
printf 'fix: notes on %s\n' "$PT_A" > "$TMP/pmsg"
run_in "$RP" "$KIT/commit-msg" "$TMP/pmsg"
expect_status 1 "term in a commit message"
expect_out "private term (\"$PT_A_LC\"): 1:fix: notes on $PT_A" "commit message finding"
printf 'fix: notes\n\nThe walk to %s\n%s took an hour.\n' "${PT_A1}" "${PT_A2}" > "$TMP/pmsgw"
run_in "$RP" "$KIT/commit-msg" "$TMP/pmsgw"
expect_status 1 "term across a line break in a commit message"
expect_out "private term (\"$PT_A_LC\" with the next line): 3:The walk to ${PT_A1}" "commit message: reported at the first line"
printf 'c1\000\000\000docs: x\n%s\n%s y\000c2\000\000\000docs: %s\000c3\000\000\000%s y\000' \
    "${PT_A1}" "${PT_A2}" "${PT_A1}" "${PT_A2}" > "$TMP/precw"
tsv_in "$RP" "$KIT/guard-scan" --format tsv --profile commit-message --records "$TMP/precw"
expect_out "private-term${TAB}privacy${TAB}c1${TAB}private term (\"$PT_A_LC\" with the next line): 2:" "term across a line break in a record"
expect_count 1 '.' "records: the parts of a term in two records do not join"
printf 'c1\000\000\000docs: %s\000c2\000\000\000docs: clean\000' "$PW_A" > "$TMP/prec"
tsv_in "$RP" "$KIT/guard-scan" --format tsv --profile commit-message --records "$TMP/prec"
expect_out "private-word${TAB}privacy${TAB}c1${TAB}private word (\"$PW_A\"): 1:docs: $PW_A" "word in a record"
expect_count 1 '.' "only the record with the word"
printf 'b1\000\000\000feature/%s\000b2\000\000\000feature/clean\000b3\000\000\000x%s\000' "$PT_B" "$HOME_PATH" > "$TMP/prefs"
tsv_in "$RP" "$KIT/guard-scan" --format tsv --profile ref-name --records "$TMP/prefs"
expect_out "private-term${TAB}privacy${TAB}b1${TAB}private term (\"$PT_B\")" "term in a ref name"
expect_out "local-path${TAB}privacy${TAB}b3" "local path in a ref name"
expect_no_out "${TAB}b2${TAB}" "clean ref name passes"
printf 'm1\000\000\000lat %s\nlon %s\000' "$ZLAT" "$ZLON" > "$TMP/pzrec"
tsv_in "$RP" "$KIT/guard-scan" --format tsv --profile commit-message --records "$TMP/pzrec"
expect_out "private-zone${TAB}privacy${TAB}m1${TAB}private zone (line 2 of zones.tsv: $ZLAT $ZLON): 1:" "zone across two lines of a text"

# compile step
RC="$TMP/rc"
new_repo "$RC"
PC="$RC/.git/skadia-guard/private"
mkdir -p "$PC" && chmod 700 "$PC"
printf '%s\n' "$PW_A" "two words" "" "abc" "zzab$(printf '\302\240')cdef" > "$PC/words.block.txt"
printf '%s\n' "$PT_A" "z--q" "zq  qz" > "$PC/terms.block.txt"
p_diff "$RC" src/a.txt "clean"
OUT="$(cat "$TMP/stderr")"
expect_out "words.block.txt:2: not a single word (rejected; line skipped)" "rejected multi-word entry, file and line"
expect_out "words.block.txt:3: empty line (rejected; line skipped)" "rejected empty line"
expect_out "words.block.txt:4: entry shorter than four bytes (rejected; line skipped)" "rejected short entry"
expect_out "words.block.txt:5: not a single word (rejected; line skipped)" "rejected entry with a no-break space"
expect_no_out "two words" "rejection message without the content"
expect_out "terms.block.txt:2: entry shorter than four bytes (rejected; line skipped)" "a term shorter than four bytes after joining its separators"
expect_no_out "terms.block.txt:3:" "a term of four bytes after joining its separators is kept"
p_diff "$RC" src/a.txt "$PW_A"
expect_status 1 "valid entries of a list with rejected lines still apply"
OUT="$(cat "$TMP/stderr")"
expect_no_out "rejected" "no repeated warning while the source is unchanged"
perms="$(stat -c '%a' "$PC/compiled" "$PC/compiled/words.txt" | tr '\n' ' ')"
if [ "$perms" = "700 600 " ]; then ok; else bad "compiled directory and files: modes $perms"; fi
strict_setup "$RC"
printf '%s\n' "$PW_A" "two words" > "$PC/words.block.txt"
seal_lists "$RC"
run_in "$RC" "$KIT/guard-scan" --diff-file "$TMP/p.diff"
expect_status 2 "strict mode: a rejected line is an engine error"
expect_out "words.block.txt:2" "strict rejection names file and line"
expect_no_out "two words" "strict rejection without the content"
git -C "$RC" config skadia.guard.strict false
printf '%s\n' "$PW_A" > "$PC/words.block.txt"
printf '%s\n' "$PT_A" "$PT_B" > "$PC/terms.block.txt"
seal_lists "$RC"
diff_for src/a.txt "x $PT_B" > "$TMP/p2.diff"
( cd "$RC" && "$KIT/guard-scan" --format tsv --diff-file "$TMP/p2.diff" > "$TMP/cc1" 2>&1; echo "$?" >> "$TMP/cc1" ) &
( cd "$RC" && "$KIT/guard-scan" --format tsv --diff-file "$TMP/p2.diff" > "$TMP/cc2" 2>&1; echo "$?" >> "$TMP/cc2" ) &
wait
OUT="$(cat "$TMP/cc1" "$TMP/cc2")"
expect_count 2 "private term \\(\"$PT_B\"\\)" "two compiles at once: both runs see the changed list"
expect_count 2 '^1$' "two compiles at once: both exit 1"
leftover=0
for f in "$PC/compiled"/.[!.]*; do [ -e "$f" ] && leftover=$((leftover + 1)); done
if [ "$leftover" -eq 0 ]; then ok; else bad "two compiles at once: $leftover temporary files left"; fi
if [ "$(head -n 1 "$PC/compiled/terms.txt" | cut -c1)" = "$TAB" ] \
    && tail -n +2 "$PC/compiled/terms.txt" | LC_ALL=C sort -c 2>/dev/null; then ok; else bad "two compiles at once: compiled list damaged"; fi
# a compiled list of an older format is compiled again, even when the
# signature of its source has not changed
RCF="$TMP/rcf"
new_repo "$RCF"
priv_setup "$RCF"
p_diff "$RCF" src/a.txt "clean"
CT="$RCF/.git/skadia-guard/private/compiled/terms.txt"
{ head -n 1 "$CT" | sed 's/skadia-guard-compiled [0-9][0-9]*/skadia-guard-compiled 1/'; tail -n +2 "$CT" | cut -f2; } > "$CT.old"
mv "$CT.old" "$CT"
p_diff "$RCF" src/a.txt "x ${PT_A1}_${PT_A2} y"
expect_out "private term (\"$PT_A_LC\")" "an older compiled format is rebuilt"
if [ "$(head -n 1 "$CT" | cut -f2)" != "skadia-guard-compiled 1" ]; then ok; else bad "older compiled format: header not rewritten"; fi

# suppression: the same value in the same path at the merge base
RS="$TMP/rs"
new_repo "$RS"
priv_setup "$RS"
printf 'one %s\n%s\n' "$PT_A" "$PT_OV1" > "$RS/a.txt"
mkdir -p "$RS/testdata"
printf 'p %s %s\n' "$ZLAT" "$ZLON" > "$RS/testdata/z.txt"
git -C "$RS" add -A && git -C "$RS" commit -q -m base
git -C "$RS" update-ref refs/remotes/origin/main HEAD
printf 'two %s\n' "$PT_A" >> "$RS/a.txt"
printf 'again %s %s\n' "$ZLAT" "$ZLON" >> "$RS/testdata/z.txt"
git -C "$RS" add -A
run_in "$RS" "$KIT/guard-scan" --staged
expect_status 0 "suppression: same value in the same path"
expect_out "2 private match(es) suppressed" "suppression is counted"
expect_no_out "$PT_A" "suppression output names no value"
printf '%s\n' "$PT_A" > "$RS/b.txt"
git -C "$RS" add b.txt
tsv_in "$RS" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "suppression: another path blocks"
expect_out "private term (\"$PT_A_LC\") in b.txt:1:" "suppression: finding in the other path"
git -C "$RS" rm -q --cached b.txt && rm -f "$RS/b.txt"
printf 'x %s yard\n' "$PT_OV1" >> "$RS/a.txt"
git -C "$RS" add a.txt
tsv_in "$RS" "$KIT/guard-scan" --staged --format tsv
expect_out "private term (\"$PT_OV2\") in a.txt:4:" "suppression: an overlapping term not at the merge base blocks"
git -C "$RS" commit -q -m two
tsv_in "$RS" "$KIT/guard-scan" --format tsv --range origin/main..HEAD
expect_out "private term (\"$PT_OV2\")" "suppression in range mode: new value blocks"
expect_no_out "private term (\"$PT_A_LC\")" "suppression in range mode: known value passes"
git -C "$RS" branch -q dev HEAD
git -C "$RS" update-ref refs/remotes/origin/dev dev
git -C "$RS" symbolic-ref refs/remotes/origin/HEAD refs/remotes/origin/dev
printf 'three %s yard\n' "$PT_OV1" >> "$RS/a.txt"
git -C "$RS" add a.txt
run_in "$RS" "$KIT/guard-scan" --staged
expect_status 0 "suppression uses refs/remotes/origin/HEAD first"
RSN="$TMP/rsn"
new_repo "$RSN"
priv_setup "$RSN"
printf 'one %s\n' "$PT_A" > "$RSN/a.txt"
git -C "$RSN" add -A && git -C "$RSN" commit -q -m base
printf 'two %s\n' "$PT_A" >> "$RSN/a.txt"
git -C "$RSN" add a.txt
tsv_in "$RSN" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "no default branch: nothing is suppressed"

# suppression compares the normalised forms: another spelling or a line
# break of a known term passes; a term hidden behind a known one across a
# line break blocks
RSW="$TMP/rsw"
new_repo "$RSW"
priv_setup "$RSW"
printf 'trip to %s\n%s and back\n' "${PT_A1}" "${PT_A2}" > "$RSW/wrapped.md"
printf 'see %s-%s\n' "${PT_A1}" "${PT_A2}" > "$RSW/hyphen.md"
printf 'one %s\n' "$PT_A" > "$RSW/plain.md"
printf 'a %s\n' "$PT_OV1" > "$RSW/ov.md"
git -C "$RSW" add -A && git -C "$RSW" commit -q -m base
git -C "$RSW" update-ref refs/remotes/origin/main HEAD
printf 'again %s\n' "$PT_A" >> "$RSW/wrapped.md"
printf 'again %s\n' "$PT_A" >> "$RSW/hyphen.md"
printf 'again %s\n%s here\n' "${PT_A1}" "${PT_A2}" >> "$RSW/plain.md"
git -C "$RSW" add -A
tsv_in "$RSW" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "suppression: a known term in another spelling or broken across lines passes"
printf 'b %s\n%s c\n' "$PT_OV1" "${PT_OV2#* }" >> "$RSW/ov.md"
git -C "$RSW" add -A
tsv_in "$RSW" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "a term across a line break behind a known term blocks"
expect_out "private term (\"$PT_OV2\" with the next line) in ov.md:2:" "the hidden term across the line break is located"
expect_count 1 '.' "the hidden term across the line break is the one finding"
git -C "$RSW" commit -q -m more
git -C "$RSW" update-ref refs/remotes/origin/main HEAD
# removed lines: a term broken across removed lines that does not come back
# is a visible change; re-wrapping the paragraph is not
printf 'trip to %s %s and back\nagain %s\n' "${PT_A1}" "${PT_A2}" "$PT_A" > "$RSW/wrapped.md"
git -C "$RSW" add -A
tsv_in "$RSW" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "a re-wrapped term passes"
printf 'trip and back\nagain\n' > "$RSW/wrapped.md"
git -C "$RSW" add -A
tsv_in "$RSW" "$KIT/guard-scan" --staged --format tsv
expect_out "PUBLIC-VALUE-CHANGE: wrapped.md — 2 removed line(s) hold a private value that does not come back in this file (first at old line 1: \"$PT_A_LC\" with the next line)" "a removed term across a line break is a visible change"

# zone rule b: suppression needs both numbers of the pair in the path at
# the merge base, not one of them (the partner has three decimals, so only
# the latitude is a candidate)
ZLON3="$(printf -- '-%s.500' 152)"
RSZ="$TMP/rsz"
new_repo "$RSZ"
priv_setup "$RSZ"
mkdir -p "$RSZ/testdata"
printf 'calib = %s\nf2\nf3\nf4\nf5\n' "$ZLAT" > "$RSZ/testdata/z.txt"
git -C "$RSZ" add -A && git -C "$RSZ" commit -q -m base
git -C "$RSZ" update-ref refs/remotes/origin/main HEAD
printf 'calib = %s\nf2\nlat := %s\nlon := %s\nf5\n' "$ZLAT" "$ZLAT" "$ZLON3" > "$RSZ/testdata/z.txt"
git -C "$RSZ" add -A
tsv_in "$RSZ" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "zone rule b: one number of the pair at the merge base does not suppress"
expect_out "private zone (line 2 of zones.tsv: $ZLAT $ZLON3) in testdata/z.txt:3:" "zone rule b: the pair is reported"
git -C "$RSZ" commit -q -m pair
git -C "$RSZ" update-ref refs/remotes/origin/main HEAD
printf 'calib = %s\nf2\nlat := %s\nlon := %s\nf5\nlat2 := %s\nlon2 := %s\n' "$ZLAT" "$ZLAT" "$ZLON3" "$ZLAT" "$ZLON3" > "$RSZ/testdata/z.txt"
git -C "$RSZ" add -A
run_in "$RSZ" "$KIT/guard-scan" --staged
expect_status 0 "zone rule b: both numbers at the merge base suppress"

# every number inside a zone range is a value of its own: a known pair at
# the start of a line does not hide a new pair after it
ZLAT_N="$(printf -- '-%s.6002' 45)"
ZLON_N="$(printf -- '-%s.6002' 152)"
ZLAT_N7="$(printf -- '-%s' 456000000)"
ZLON_N7="$(printf -- '-%s' 1526000000)"
RSC="$TMP/rsc"
new_repo "$RSC"
priv_setup "$RSC"
mkdir -p "$RSC/testdata" "$RSC/src"
printf '{"pts":[[%s,%s]]}\n' "$ZLAT" "$ZLON" > "$RSC/testdata/track.json"
printf 'pos = %s, %s\n' "$ZLAT_I7" "$ZLON_I7" > "$RSC/src/conv.go"
printf 'lon = %s\nlat = %s\nf3\n' "$ZLON" "$ZLAT" > "$RSC/testdata/near.txt"
git -C "$RSC" add -A && git -C "$RSC" commit -q -m base
git -C "$RSC" update-ref refs/remotes/origin/main HEAD
printf '{"pts":[[%s,%s],[%s,%s]]}\n' "$ZLAT" "$ZLON" "$ZLAT_N" "$ZLON_N" >> "$RSC/testdata/track.json"
git -C "$RSC" add -A
tsv_in "$RSC" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "zone rule a: a new pair after a known pair on one line blocks"
expect_out "private-zone${TAB}privacy${TAB}staged${TAB}private zone (line 2 of zones.tsv: $ZLAT_N" "zone rule a: the new pair is reported"
expect_out "in testdata/track.json:2:" "zone rule a: the line with the new pair"
printf '{"pts":[[%s,%s]]}\n' "$ZLAT" "$ZLON" > "$RSC/testdata/track.json"
printf 'new = %s, %s, %s, %s\n' "$ZLAT_I7" "$ZLON_I7" "$ZLAT_N7" "$ZLON_N7" >> "$RSC/src/conv.go"
git -C "$RSC" add -A
tsv_in "$RSC" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "zone rule a, integer form: a new pair after a known pair blocks"
expect_out "private zone (line 2 of zones.tsv: $ZLAT_N7" "zone rule a, integer form: the new pair is reported"
printf 'pos = %s, %s\n' "$ZLAT_I7" "$ZLON_I7" > "$RSC/src/conv.go"
printf '{"pts":[[%s,%s],[%s,%s]]}\n' "$ZLAT" "$ZLON" "$ZLON" "$ZLAT" >> "$RSC/testdata/track.json"
printf 'again = %s, %s, %s, %s\n' "$ZLAT_I7" "$ZLON_I7" "$ZLAT_I7" "$ZLON_I7" >> "$RSC/src/conv.go"
git -C "$RSC" add -A
run_in "$RSC" "$KIT/guard-scan" --staged
expect_status 0 "zone rule a: a line of known numbers only passes"
expect_out "private match(es) suppressed" "zone rule a: known pairs are counted"
printf '{"pts":[[%s,%s]]}\n' "$ZLAT" "$ZLON" > "$RSC/testdata/track.json"
printf 'pos = %s, %s\n' "$ZLAT_I7" "$ZLON_I7" > "$RSC/src/conv.go"
# rule b: two numbers on one line without a partner there, the first one
# known; the second one blocks
printf 'lon = %s\nlat = %s\nboth = %s %s\n' "$ZLON" "$ZLAT" "$ZLAT" "$ZLAT_N" > "$RSC/testdata/near.txt"
git -C "$RSC" add -A
tsv_in "$RSC" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "zone rule b: a new number after a known one on the line blocks"
expect_out "private zone (line 2 of zones.tsv: $ZLAT_N $ZLON) in testdata/near.txt:3:" "zone rule b: the new number is reported"
# rule b in another zone still applies on a line with a known pair
ZFAR_LAT="$(printf -- '-%s.5001' 30)"
ZFAR_LON="$(printf -- '-%s.5001' 170)"
printf 'lon = %s\nlat = %s\nf3\n' "$ZLON" "$ZLAT" > "$RSC/testdata/near.txt"
printf 'pair %s %s far %s\nfar lon %s\n' "$ZLAT" "$ZLON" "$ZFAR_LAT" "$ZFAR_LON" >> "$RSC/testdata/near.txt"
git -C "$RSC" add -A
tsv_in "$RSC" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "zone rule b in another zone on a line with a known pair blocks"
expect_out "private zone (line 1 of zones.tsv: $ZFAR_LAT $ZFAR_LON) in testdata/near.txt:4:" "zone rule b in another zone: reported"

# a value removed from the default branch is no longer suppressed on a
# branch that forked before
RSM="$TMP/rsm"
new_repo "$RSM"
priv_setup "$RSM"
printf 'one %s\nkeep\n' "$PT_A" > "$RSM/n.md"
git -C "$RSM" add -A && git -C "$RSM" commit -q -m base
git -C "$RSM" branch -q old
printf 'keep\n' > "$RSM/n.md"
SKADIA_GUARD_ALLOW_PUBLIC_VALUE_CHANGE=1 git -C "$RSM" -c core.hooksPath=/dev/null commit -q -am removed
git -C "$RSM" update-ref refs/remotes/origin/main HEAD
git -C "$RSM" checkout -q old
printf 'two %s\n' "$PT_A" >> "$RSM/n.md"
git -C "$RSM" add n.md
tsv_in "$RSM" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "a value removed from the default tip is not suppressed"
expect_out "private term (\"$PT_A_LC\") in n.md:3:" "removed value: finding on the old branch"
git -C "$RSM" commit -q -m readd
tsv_in "$RSM" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_status 1 "a value removed from the default tip is not suppressed (range)"
run_in "$RSM" "$KIT/guard-scan" --format tsv --default-tip old --range 'HEAD^!'
expect_status 0 "a value at the merge base and the default tip is suppressed"

# every term in a chain of overlapping terms is located (the cost of this
# path is measured in bench.sh)
RSO="$TMP/rso"
new_repo "$RSO"
priv_setup "$RSO"
PT_OV3="$(printf 'yard %s' zqfen)"
PT_SHORT="$(printf 'qelm%s' or)"
{ printf '%s\n' "$PT_OV3" "$PT_SHORT"; awk 'BEGIN { for (i = 0; i < 3000; i++) printf "zqfill%05d term\n", i }'; } \
    >> "$RSO/.git/skadia-guard/private/terms.block.txt"
printf 'a %s\nz %s\n' "$PT_OV1" "$PT_OV3" > "$RSO/a.txt"
git -C "$RSO" add -A && git -C "$RSO" commit -q -m base
git -C "$RSO" update-ref refs/remotes/origin/main HEAD
printf 'b %s yard zqfen\n' "$PT_OV1" >> "$RSO/a.txt"
git -C "$RSO" add a.txt
tsv_in "$RSO" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "overlapping terms: a hidden term between two known ones blocks"
expect_out "private term (\"$PT_OV2\") in a.txt:3:" "overlapping terms: the hidden term is located"
expect_count 1 '.' "overlapping terms: one finding"
awk -v t="$PT_OV1" 'BEGIN { for (i = 0; i < 3000; i++) printf "row %d %s\n", i, t }' >> "$RSO/a.txt"
git -C "$RSO" add a.txt
tsv_in "$RSO" "$KIT/guard-scan" --staged --format tsv
# a listed term that is the start of a known longer one ($PT_SHORT) changes
# no decision: the 3 000 known rows pass, the hidden new term still blocks
expect_status 1 "overlapping terms with 3 000 known rows: the hidden term blocks"
expect_out "private term (\"$PT_OV2\") in a.txt:3:" "overlapping terms with 3 000 known rows: the hidden term is located"
expect_count 1 '.' "overlapping terms with 3 000 known rows: one finding"
printf 'a %s\nz %s\n' "$PT_OV1" "$PT_OV3" > "$RSO/a.txt"
awk -v t="$PT_OV1" 'BEGIN { for (i = 0; i < 3000; i++) printf "row %d %s\n", i, t }' >> "$RSO/a.txt"
printf 'c %s\nd %s\n' "$PT_SHORT" "$(printf '%s' "$PT_SHORT" | tr '[:lower:]' '[:upper:]')" >> "$RSO/a.txt"
git -C "$RSO" add a.txt
run_in "$RSO" "$KIT/guard-scan" --staged
expect_status 0 "overlapping terms: known rows and a shorter term known inside a longer one pass"
printf 'e %s here\n' "$PT_OV2" >> "$RSO/a.txt"
git -C "$RSO" add a.txt
tsv_in "$RSO" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "overlapping terms: a new term among known rows blocks"
expect_count 1 '.' "overlapping terms: a new term among known rows is the one finding"

# touch rule
RT="$TMP/rt"
new_repo "$RT"
priv_setup "$RT"
printf 'keep\none %s\nend\n' "$PW_A" > "$RT/a.txt"
printf 'x %s\n' "$PT_A" > "$RT/b.txt"
git -C "$RT" add -A && git -C "$RT" commit -q -m base
git -C "$RT" update-ref refs/remotes/origin/main HEAD
printf 'keep\nchanged\nend\n' > "$RT/a.txt"
git -C "$RT" add a.txt
tsv_in "$RT" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "touch rule: changed line"
expect_out "public-value-change${TAB}privacy${TAB}staged${TAB}PUBLIC-VALUE-CHANGE: a.txt — 1 removed line(s) hold a private value that does not come back in this file (first at old line 2: \"$PW_A\")" "touch rule message"
expect_out "the maintainer decides" "touch rule names the decision"
run_in "$RT" env SKADIA_GUARD_ALLOW_PUBLIC_VALUE_CHANGE=1 "$KIT/guard-scan" --staged
expect_status 0 "touch rule: override variable"
expect_out "SKADIA_GUARD_ALLOW_PUBLIC_VALUE_CHANGE=1: 1 removed line(s) with a private value let through." "touch rule: override notice"
printf 'keep\nend\none %s\n' "$PW_A" > "$RT/a.txt"
git -C "$RT" add a.txt
tsv_in "$RT" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "touch rule: a value that moves within the file passes"
printf 'keep\none %s\nend\n' "$PW_A" > "$RT/a.txt"
git -C "$RT" add a.txt
git -C "$RT" rm -q b.txt
tsv_in "$RT" "$KIT/guard-scan" --staged --format tsv
expect_out "PUBLIC-VALUE-CHANGE: b.txt — deleted file; 1 removed line(s)" "touch rule: deleted file"
git -C "$RT" commit -q -m del
tsv_in "$RT" "$KIT/guard-scan" --format tsv --range origin/main..HEAD
expect_out "PUBLIC-VALUE-CHANGE: b.txt — deleted file;" "touch rule in range mode"

# strict mode: each missing piece blocks with a one-line fix
RX="$TMP/rx"
new_repo "$RX"
printf 'clean\n' > "$RX/c.txt"
git -C "$RX" add c.txt
strict_setup "$RX"
run_in "$RX" "$KIT/guard-scan" --staged
expect_status 0 "strict mode: every piece present"
mkdir -p "$TMP/stubs-nogl"
for tool in shellcheck actionlint zizmor hadolint; do cp -p "$TMP/stubs/$tool" "$TMP/stubs-nogl/"; done
run_in "$RX" env PATH="$TMP/stubs-nogl:/usr/bin:/bin" "$KIT/guard-scan" --staged
expect_status 2 "strict mode: gitleaks missing"
expect_out "strict mode: gitleaks not found in PATH. Install gitleaks." "strict mode: gitleaks fix"
run_in "$RX" env PATH="$TMP/stubs-nogl:/usr/bin:/bin" "$KIT/pre-commit"
expect_status 2 "strict mode: pre-commit without gitleaks"
ZF="$RX/.git/skadia-guard/private/zones.tsv"
mv "$ZF" "$ZF.off"
seal_lists "$RX"
run_in "$RX" "$KIT/guard-scan" --staged
expect_status 2 "strict mode: zone file missing"
expect_out "strict mode: zones.tsv is missing." "strict mode: zone file fix"
: > "$ZF"
seal_lists "$RX"
run_in "$RX" "$KIT/guard-scan" --staged
expect_status 0 "strict mode: an empty zone file is accepted"
printf '%s\n' "$ZONE_HIT" "1 2 3" > "$ZF"
seal_lists "$RX"
run_in "$RX" "$KIT/guard-scan" --staged
expect_status 2 "strict mode: a broken zone file is an engine error"
expect_out "zones.tsv:2" "strict mode: broken zone line named by its number"
mv "$ZF.off" "$ZF"
seal_lists "$RX"
# the gitleaks configuration counts as committed (HEAD; the index before
# the first commit), never as a copy in the work tree
mv "$RX/.gitleaks.toml" "$RX/gl.off"
run_in "$RX" "$KIT/guard-scan" --staged
expect_status 0 "strict mode: committed gitleaks configuration missing only in the work tree"
mv "$RX/gl.off" "$RX/.gitleaks.toml"
RXN="$TMP/rx-nocfg"
new_repo "$RXN"
priv_setup "$RXN"
seal_lists "$RXN"
git -C "$RXN" config skadia.guard.allowedEmail dev@example.com
git -C "$RXN" config skadia.guard.strict true
printf '# gitleaks configuration\n' > "$RXN/.gitleaks.toml"
run_in "$RXN" "$KIT/guard-scan" --check-env
expect_status 2 "strict mode: gitleaks configuration only in the work tree"
expect_out ".gitleaks.toml is missing in HEAD" "strict mode: configuration fix"
git -C "$RXN" add .gitleaks.toml
run_in "$RXN" "$KIT/guard-scan" --check-env
expect_status 2 "strict mode: a staged gitleaks configuration does not replace the committed one"
RXE="$TMP/rx-empty"
mkdir -p "$RXE"
git -C "$RXE" init -q
priv_setup "$RXE"
seal_lists "$RXE"
git -C "$RXE" config skadia.guard.allowedEmail dev@example.com
git -C "$RXE" config skadia.guard.strict true
printf '# gitleaks configuration\n' > "$RXE/.gitleaks.toml"
run_in "$RXE" "$KIT/guard-scan" --check-env
expect_status 2 "strict mode: before the first commit, a configuration only in the work tree"
git -C "$RXE" add .gitleaks.toml
run_in "$RXE" "$KIT/guard-scan" --check-env
expect_status 0 "strict mode: before the first commit, the staged configuration"
mv "$RX/.git/skadia-guard/private" "$RX/.git/skadia-guard/private.off"
run_in "$RX" "$KIT/guard-scan" --staged
expect_status 2 "strict mode: private directory missing"
expect_out "strict mode: private directory missing." "strict mode: private directory fix"
run_in "$RX" "$KIT/commit-msg" "$TMP/msg"
expect_status 2 "strict mode: commit-msg without private directory"
mv "$RX/.git/skadia-guard/private.off" "$RX/.git/skadia-guard/private"
: > "$RX/.git/skadia-guard/private/terms.block.txt"
: > "$RX/.git/skadia-guard/private/words.block.txt"
seal_lists "$RX"
run_in "$RX" "$KIT/guard-scan" --staged
expect_status 2 "strict mode: empty term and word lists"
expect_out "hold no entries" "strict mode: empty list fix"
run_in "$RX" "$KIT/guard-scan" --check-env
expect_status 2 "strict mode: --check-env reports missing lists"
priv_setup "$RX"
seal_lists "$RX"
run_in "$RX" "$KIT/guard-scan" --staged
expect_status 0 "strict mode: lists restored"
chmod 000 "$RX/.git/skadia-guard/private/compiled/words.txt"
run_in "$RX" "$KIT/guard-scan" --staged
expect_status 0 "an unreadable compiled list is rebuilt"
mv "$RX/.git/skadia-guard/private/compiled" "$RX/.git/skadia-guard/private/compiled.off"
printf 'x\n' > "$RX/.git/skadia-guard/private/compiled"
run_in "$RX" "$KIT/guard-scan" --staged
expect_status 2 "compiled lists that cannot be written: engine error"
rm -f "$RX/.git/skadia-guard/private/compiled"
mv "$RX/.git/skadia-guard/private/compiled.off" "$RX/.git/skadia-guard/private/compiled"
git -C "$RX" config skadia.guard.strict false
RQ="$TMP/rq"
new_repo "$RQ"
printf 'clean\n' > "$RQ/c.txt"
git -C "$RQ" add c.txt
run_in "$RQ" "$KIT/guard-scan" --staged
expect_status 0 "without strict mode missing lists are skipped"
if [ -z "$OUT" ]; then ok; else bad "missing lists skipped silently: unexpected output"; show; fi
mkdir -p "$RQ/.git/skadia-guard/private"
run_in "$RQ" "$KIT/guard-scan" --staged
expect_status 0 "an empty private directory is skipped"
if [ -z "$OUT" ]; then ok; else bad "empty private directory skipped silently: unexpected output"; show; fi

# redaction: no list entry and no path of a private finding in the output
RR="$TMP/rr"
new_repo "$RR"
priv_setup "$RR"
printf 'x %s\n' "$PT_A" > "$RR/gone.txt"
git -C "$RR" add -A && git -C "$RR" commit -q -m base
git -C "$RR" rm -q gone.txt
mkdir -p "$RR/zzsecretdir"
printf 'a %s\nb %s\nc %s %s\nd %s\n' "$PW_A" "$PT_B" "$ZLAT" "$ZLON" "$PW_LO" > "$RR/zzsecretdir/f.txt"
printf 'x\n' > "$RR/zzsecretdir/$PW_A.txt"
git -C "$RR" add -A
for fmt in human tsv hook; do
    run_in "$RR" "$KIT/guard-scan" --staged --redact --format "$fmt"
    expect_status 1 "redaction ($fmt): findings"
    for needle in "$PT_A" "$PT_A_LC" "$PT_B" "$PW_A" "$PW_LO" "${PW_LO#??}" "$ZLAT" "zzsecretdir" "gone.txt"; do
        expect_no_out "$needle" "redaction ($fmt) hides a list entry or path"
    done
done
run_in "$RR" "$KIT/guard-scan" --staged --redact --format tsv
expect_out "private-term${TAB}privacy${TAB}staged${TAB}private-term (privacy finding; details redacted)" "redaction keeps rule, class and commit"
expect_out "public-value-change${TAB}privacy" "redaction: touch rule"
expect_out "private-path${TAB}privacy" "redaction: path rule"
# a term across a line break: a wording finding on its second line loses
# its text as well
RRW="$TMP/rrw"
new_repo "$RRW"
priv_setup "$RRW"
printf 'notes on %s\n%s %s\nlast line %s\n' "${PT_A1}" "${PT_A2}" "$WF_WORD" "$WF_WORD" > "$RRW/CHANGELOG.md"
git -C "$RRW" add -A
tsv_in "$RRW" "$KIT/guard-scan" --staged --redact --format tsv
expect_status 1 "redaction of a term across a line break"
expect_no_out "${PT_A2}" "redaction: the second part of the term is not shown"
expect_count 1 "workflow-wording \(details redacted: the same line or file holds a privacy finding\)" "redaction: wording finding on the second line"
expect_out "[path redacted: the file holds a privacy finding]:3: last line $WF_WORD" "redaction: a clean line of the file keeps its text"

# report without a file: inside the git directory, mode 0600
run_in "$RR" "$KIT/guard-scan" --staged --report
expect_status 0 "report without a file"
rep=""
for f in "$RR/.git/skadia-guard/reports/"report-*.txt; do [ -f "$f" ] && rep="$f"; done
if [ -n "$rep" ] && [ "$(stat -c '%a' "$rep")" = 600 ] \
    && [ "$(stat -c '%a' "$RR/.git/skadia-guard/reports")" = 700 ]; then ok; else bad "default report file or directory mode"; fi

# work directory
WB="$RR/.git/skadia-guard/tmp"
mkdir -p "$WB/run.old" "$WB/run.fresh"
touch -d '2 days ago' "$WB/run.old"
run_in "$RR" "$KIT/guard-scan" --staged
if [ ! -e "$WB/run.old" ] && [ -d "$WB/run.fresh" ]; then ok; else bad "work directory: leftovers older than a day are removed, fresh ones kept"; fi
rmdir "$WB/run.fresh"
if [ "$(stat -c '%a' "$WB")" = 700 ] && [ -z "$(ls -A "$WB")" ]; then ok; else bad "work directory: mode 0700 and removed after the run"; fi
mkdir -p "$TMP/tdir-ro"
chmod 500 "$TMP/tdir-ro"
run_in "$RR" env TMPDIR="$TMP/tdir-ro" "$KIT/guard-scan" --staged
expect_status 1 "inside a repository the work directory does not use TMPDIR"
chmod 700 "$TMP/tdir-ro"
rmdir "$WB" && printf 'x\n' > "$WB"
run_in "$RR" "$KIT/guard-scan" --staged
expect_status 2 "work directory cannot be created: engine error"
rm -f "$WB"
mkdir -p "$TMP/tdir"
printf 'docs: clean\n' > "$TMP/tmsg"
run_in "$TMP" env TMPDIR="$TMP/tdir" "$KIT/guard-scan" --text-file "$TMP/tmsg" --profile commit-message
expect_status 0 "outside a repository: work directory under TMPDIR"
if [ -z "$(ls -A "$TMP/tdir")" ]; then ok; else bad "outside a repository: work directory removed"; fi
chmod 500 "$TMP/tdir"
if [ ! -w "$TMP/tdir" ]; then
    run_in "$TMP" env TMPDIR="$TMP/tdir" "$KIT/guard-scan" --text-file "$TMP/tmsg" --profile commit-message
    expect_status 2 "outside a repository: unwritable TMPDIR is an engine error"
fi
chmod 700 "$TMP/tdir"

# sign-off trailer of the dependency-update bot
printf 'chore(deps): bump x\n\nSigned-off-by: %s <%s>\n' "$BOT_NAME" "$BOT_MAIL" > "$TMP/bmsg"
tsv_in "$RQ" "$KIT/guard-scan" --format tsv --profile commit-message --text-file "$TMP/bmsg"
expect_status 0 "bot sign-off trailer passes"
printf 'chore(deps): bump x\n\nSigned-off-by: Some One <%s>\n' "$BOT_MAIL" > "$TMP/bmsg"
tsv_in "$RQ" "$KIT/guard-scan" --format tsv --profile commit-message --text-file "$TMP/bmsg"
expect_out "email${TAB}privacy${TAB}text${TAB}e-mail address: 3:" "the bot address under another name blocks"
printf 'chore(deps): bump x\n\nwrite to %s\n' "$BOT_MAIL" > "$TMP/bmsg"
tsv_in "$RQ" "$KIT/guard-scan" --format tsv --profile commit-message --text-file "$TMP/bmsg"
expect_status 1 "the bot address outside a trailer blocks"
printf 'chore(deps): bump x\n\nSigned-off-by: %s <%s>\n' "$BOT_NAME" "$MAIL" > "$TMP/bmsg"
tsv_in "$RQ" "$KIT/guard-scan" --format tsv --profile commit-message --text-file "$TMP/bmsg"
expect_status 1 "the bot name with an address on another domain blocks"

# ===========================================================================
# 10. pre-push gate. Every remote is a local bare repository; the scratch
#     repositories have no hooks of their own, so plain `git push` there
#     prepares remote state without the gate.
# ===========================================================================
SVC_USER="1234+zz@$(printf 'users.noreply.git%s' hub).$(printf 'c%s' om)"
SVC_WEB="noreply@$(printf 'git%s' hub).$(printf 'c%s' om)"
OTHER_MAIL="writer@$(printf 'zz-other-mail').$(printf 'o%s' rg)"

# A gitleaks stand-in that records its arguments (GL_STUB_LOG) and, per run,
# its directory, GIT_DIR, the configuration and the ignore file it was given
# (GL_STUB_CFG). It copies GL_STUB_REPORT into the report file and exits
# with GL_STUB_EXIT; for the text scan (subcommand dir) GL_STUB_TEXT_REPORT
# and GL_STUB_TEXT_EXIT take their place when they are set.
mkdir -p "$TMP/glstub"
cat > "$TMP/glstub/gitleaks" <<'EOF'
#!/bin/sh
[ "$*" != "dir --ignore-gitleaks-allow --help" ] || exit 0
printf '%s\n' "$*" >> "${GL_STUB_LOG:-/dev/null}"
sub="$1"
rep=""; cfg=""; ign=""
while [ $# -gt 0 ]; do
    case "$1" in
        --report-path) rep="$2"; shift ;;
        --config) cfg="$2"; shift ;;
        --gitleaks-ignore-path) ign="$2"; shift ;;
    esac
    shift
done
if [ -n "${GL_STUB_CFG:-}" ]; then
    {
        echo "== run $sub pwd=$(pwd) GIT_DIR=${GIT_DIR:-}"
        if [ -n "$cfg" ]; then cat "$cfg"; else echo "(no --config)"; fi
        echo "== ignore"
        if [ -d "$ign" ]; then ls -A "$ign"; cat "$ign/.gitleaksignore" 2>/dev/null; elif [ -n "$ign" ]; then cat "$ign"; else echo "(no ignore path)"; fi
    } >> "$GL_STUB_CFG"
fi
if [ "$sub" = git ]; then
    git log -p > /dev/null || exit 2
    if [ -n "$rep" ] && [ -n "${GL_STUB_REPORT:-}" ]; then cat "$GL_STUB_REPORT" > "$rep"; fi
    exit "${GL_STUB_EXIT:-0}"
fi
trep="${GL_STUB_TEXT_REPORT-${GL_STUB_REPORT:-}}"
if [ -n "$rep" ] && [ -n "$trep" ]; then cat "$trep" > "$rep"; fi
exit "${GL_STUB_TEXT_EXIT-${GL_STUB_EXIT:-0}}"
EOF
chmod +x "$TMP/glstub/gitleaks"

# pp_new <name>: bare remote $TMP/<name>.git whose main holds one commit, and
# the repository $TMP/<name> it came from (remote "origin").
pp_new() {
    git init -q --bare "$TMP/$1.git"
    new_repo "$TMP/$1"
    git -C "$TMP/$1" remote add origin "$TMP/$1.git"
    git -C "$TMP/$1" push -q origin main 2>/dev/null
}
# pp_commit <repo> <path> <content> <message> [git commit options...]
pp_commit() {
    local d="$1" p="$2" c="$3" m="$4"
    shift 4
    mkdir -p "$(dirname "$d/$p")"
    printf '%s\n' "$c" > "$d/$p"
    git -C "$d" add -- "$p"
    git -C "$d" commit -q --no-verify -m "$m" "$@"
}
# pp_line <repo> <local ref or revision> <remote ref>: one input line.
pp_line() {
    printf '%s %s %s %s\n' "$2" "$(git -C "$1" rev-parse "$2")" "$3" "$ZERO_ID"
}
# pp_run <repo> <url> <input> [remote name]: runs the hook as git does: at
# the top level, remote name and URL as arguments, ref lines on stdin.
pp_run() {
    OUT="$(cd "$1" && printf '%s' "$3" | "$KIT/pre-push" "${4:-origin}" "$2" 2>&1)"
    ST=$?
}
pp_tmp_empty() {
    local e
    for e in "$1/.git/skadia-guard/tmp/"* "$1/.git/skadia-guard/tmp/".[!.]*; do
        if [ -e "$e" ]; then bad "$2: left behind ${e##*/}"; return; fi
    done
    ok
}

PA="$TMP/pa"
pp_new pa
priv_setup "$PA"
URL_A="$TMP/pa.git"

# new branch, clean
git -C "$PA" switch -q -c feat
pp_commit "$PA" src/a.txt "clean one" "feat: add a"
pp_commit "$PA" src/b.txt "clean two" "feat: add b"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/feat refs/heads/feat)"
expect_status 0 "pre-push: clean new branch"
expect_out "pre-push: refs/heads/feat -> refs/heads/feat: 2 new commit(s), 0 finding(s)" "pre-push: summary line"

# a finding in the third of five commits; several refs in one push
git -C "$PA" switch -q -c five main
for k in 1 2 3 4 5; do
    content="line $k"
    [ "$k" = 3 ] && content="near $PT_A"
    pp_commit "$PA" "src/f$k.txt" "$content" "feat: step $k"
done
THIRD="$(git -C "$PA" rev-parse five~2)"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/five refs/heads/five)"
expect_status 1 "pre-push: finding in the third of five commits blocks"
expect_out "[private-term] commit $THIRD: private term" "pre-push: finding names rule and commit"
expect_out "src/f3.txt:1:" "pre-push: finding names path and line"
expect_out "nothing was pushed" "pre-push: block message"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/feat refs/heads/feat; pp_line "$PA" refs/heads/five refs/heads/five)"
expect_status 1 "pre-push: several refs, one with a finding"
expect_out "refs/heads/feat -> refs/heads/feat: 2 new commit(s), 0 finding(s)" "pre-push: clean ref summary in a multi-ref push"
expect_out "refs/heads/five -> refs/heads/five: 5 new commit(s), 1 finding(s)" "pre-push: finding attributed to its ref"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/five refs/heads/renamed-five)"
expect_out "refs/heads/five -> refs/heads/renamed-five: 5 new commit(s), 1 finding(s)" "pre-push: local and remote ref names"

# push by URL; the remote already has part of the commits (one of them with
# a private term, published before): only the new commits are scanned
git -C "$PA" push -q origin feat five 2>/dev/null
git -C "$PA" switch -q -c on-five five
pp_commit "$PA" src/g.txt "clean three" "feat: add g"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/on-five refs/heads/on-five)" "$URL_A"
expect_status 0 "pre-push: push by URL, commits already on the remote are not rescanned"
expect_out "on-five: 1 new commit(s), 0 finding(s)" "pre-push: only the new commit counts"

# a branch deleted on the remote, its remote-tracking ref left behind, pushed
# again under a new name; a remote-tracking ref that names an unpushed commit
git -C "$PA" switch -q -c gone main
pp_commit "$PA" src/h.txt "about $PW_A" "feat: add h"
git -C "$PA" push -q origin gone 2>/dev/null
git -C "$PA" fetch -q origin
git -C "$TMP/pa.git" update-ref -d refs/heads/gone
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/gone refs/heads/again)"
expect_status 1 "pre-push: stale remote-tracking ref does not hide commits"
expect_out "[private-word] commit $(git -C "$PA" rev-parse gone)" "pre-push: commit behind a stale ref is scanned"
git -C "$PA" switch -q -c fake main
pp_commit "$PA" src/i.txt "about $PW_A" "feat: add i"
git -C "$PA" update-ref refs/remotes/origin/fake fake
git -C "$PA" update-ref refs/remotes/origin/HEAD fake
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/fake refs/heads/fake)"
expect_status 1 "pre-push: misleading remote-tracking ref does not hide commits"
git -C "$PA" update-ref -d refs/remotes/origin/HEAD
git -C "$PA" update-ref -d refs/remotes/origin/fake

# the suppression base is the remote's default branch, not origin/main: a
# value published on another branch is not "already on the default branch"
git -C "$PA" switch -q -c side main
pp_commit "$PA" docs/s.md "first $PT_B" "docs: add s"
git -C "$PA" push -q origin side 2>/dev/null
git -C "$PA" switch -q -c on-side side
printf 'first %s\nsecond %s\n' "$PT_B" "$PT_B" > "$PA/docs/s.md"
git -C "$PA" commit -q --no-verify -am "docs: extend s"
git -C "$PA" update-ref refs/remotes/origin/main side
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/on-side refs/heads/on-side)"
expect_status 1 "pre-push: misleading origin/main does not suppress a private value"
git -C "$PA" update-ref refs/remotes/origin/main main
# engine level: --default-tip and --no-default-tip decide the suppression base
git -C "$PA" update-ref refs/remotes/origin/main side
tsv_in "$PA" "$KIT/guard-scan" --format tsv --range side..on-side
expect_status 0 "engine: origin/main is the suppression base by default"
tsv_in "$PA" "$KIT/guard-scan" --format tsv --default-tip main --range side..on-side
expect_status 1 "engine: --default-tip replaces origin/main"
tsv_in "$PA" "$KIT/guard-scan" --format tsv --no-default-tip --range side..on-side
expect_status 1 "engine: --no-default-tip suppresses nothing"
tsv_in "$PA" "$KIT/guard-scan" --format tsv --default-tip zz-no-such --range side..on-side
expect_status 2 "engine: --default-tip that is no commit"
git -C "$PA" update-ref refs/remotes/origin/main main

# forced update: only the rewritten commit is new
git -C "$PA" switch -q feat
printf 'rewritten %s\n' "$PT_A" > "$PA/src/b.txt"
git -C "$PA" commit -q --no-verify --amend -am "feat: add b"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/feat refs/heads/feat)"
expect_status 1 "pre-push: forced update with a finding"
expect_out "feat -> refs/heads/feat: 1 new commit(s), 1 finding(s)" "pre-push: forced update counts the rewritten commit"
printf 'rewritten\n' > "$PA/src/b.txt"
git -C "$PA" commit -q --no-verify --amend -am "feat: add b"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/feat refs/heads/feat)"
expect_status 0 "pre-push: clean forced update"

# deletion: nothing to check, not even the remote
pp_run "$PA" "$TMP/no-such-remote.git" "(delete) $ZERO_ID refs/heads/feat $(git -C "$PA" rev-parse feat)
"
expect_status 0 "pre-push: deletion passes without a remote query"
pp_run "$PA" "$URL_A" "(delete) $ZERO_ID refs/heads/gone $(git -C "$PA" rev-parse gone)
$(pp_line "$PA" refs/heads/feat refs/heads/feat)"
expect_status 0 "pre-push: deletion next to a clean ref"
expect_count 1 "^pre-push: .* new commit" "pre-push: no summary line for a deletion"
pp_run "$PA" "$URL_A" "refs/heads/feat zz refs/heads/feat $ZERO_ID
"
expect_status 2 "pre-push: malformed input line"

# tags: lightweight; annotated with tagger identity and message
git -C "$PA" switch -q -c tagged main
pp_commit "$PA" src/t.txt "tagged content" "feat: add t"
git -C "$PA" tag lt1 tagged
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/tags/lt1 refs/tags/lt1)"
expect_status 0 "pre-push: lightweight tag"
expect_out "refs/tags/lt1 -> refs/tags/lt1: 1 new commit(s), 0 finding(s)" "pre-push: lightweight tag counts its commit"
GIT_COMMITTER_EMAIL="$OTHER_MAIL" git -C "$PA" tag -a at1 -m "release notes about $PW_A" tagged
AT1="$(git -C "$PA" rev-parse at1)"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/tags/at1 refs/tags/at1)"
expect_status 1 "pre-push: annotated tag with a foreign tagger and a private word"
expect_out "[identity] tag $AT1: IDENTITY: tagger e-mail $OTHER_MAIL" "pre-push: tagger identity"
expect_out "[private-word] tag $AT1 (message): private word" "pre-push: tag message"
expect_out "refs/tags/at1 -> refs/tags/at1: 1 new commit(s), 2 finding(s)" "pre-push: tag findings counted for the tag ref"
git -C "$PA" tag -a at2 -m "release notes" tagged
git -C "$PA" push -q origin at2 2>/dev/null
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/tags/at2 refs/tags/at2-copy)"
expect_status 0 "pre-push: annotated tag the remote already has"
git -C "$PA" tag -a "tn-$PW_A" -m "release notes" tagged
git -C "$PA" tag -a at3 -m "inner notes about $PW_A" tagged
pp_run "$PA" "$URL_A" "$(pp_line "$PA" "refs/tags/tn-$PW_A" refs/tags/neutral)"
expect_status 1 "pre-push: the name inside an annotated tag is scanned"
expect_out "(name): private word" "pre-push: tag name finding"
# a tag of a tag: both tag objects are new and scanned
git -C "$PA" -c advice.nestedTag=false tag -a at4 -m "outer notes" at3
AT3="$(git -C "$PA" rev-parse at3)"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/tags/at4 refs/tags/at4)"
expect_status 1 "pre-push: nested tag"
expect_out "[private-word] tag $AT3 (message): private word" "pre-push: the inner tag object of a nested tag is scanned"
expect_out "refs/tags/at4 -> refs/tags/at4: 0 new commit(s), 1 finding(s)" "pre-push: nested tag finding counted for its ref"
# the tagger's name
GIT_COMMITTER_NAME="Zz $PW_A" git -C "$PA" tag -a at5 -m "release notes" tagged
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/tags/at5 refs/tags/at5)"
expect_status 1 "pre-push: tagger name with a private word"
expect_out "[private-word] tag $(git -C "$PA" rev-parse at5) (name): private word" "pre-push: tagger name finding"
BLOB="$(printf 'loose\n' | git -C "$PA" hash-object -w --stdin)"
pp_run "$PA" "$URL_A" "refs/tags/blob $BLOB refs/tags/blob $ZERO_ID
"
expect_status 1 "pre-push: a ref to a blob is refused"
expect_out "[non-commit]" "pre-push: non-commit finding"

# forbidden commits
git -C "$PA" config --add skadia.guard.forbiddenCommit "$(git -C "$PA" rev-parse five~4)"
git -C "$PA" config --add skadia.guard.forbiddenCommit "$(git -C "$PA" rev-parse gone | tr 'a-f' 'A-F')"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/feat refs/heads/feat)"
expect_status 0 "pre-push: forbidden commits outside the ancestry"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/on-five refs/heads/x1; pp_line "$PA" refs/heads/gone refs/heads/x2)"
expect_status 1 "pre-push: forbidden commit in the ancestry"
expect_count 2 "^  \[forbidden-commit\]" "pre-push: both forbidden commits found (one in published history)"
git -C "$PA" config --add skadia.guard.forbiddenCommit abc123
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/feat refs/heads/feat)"
expect_status 2 "pre-push: invalid forbiddenCommit value"
git -C "$PA" config --unset-all skadia.guard.forbiddenCommit

# foreign root commit; empty remote; unreachable remote
git -C "$PA" switch -q --orphan foreign
pp_commit "$PA" src/o.txt "other history" "feat: other"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/foreign refs/heads/foreign)"
expect_status 1 "pre-push: foreign root commit"
expect_out "[history-root] commit $(git -C "$PA" rev-parse foreign): HISTORY: root commit" "pre-push: root finding"
expect_out "foreign -> refs/heads/foreign: 1 new commit(s), 1 finding(s)" "pre-push: history finding counted for its ref"
git init -q --bare "$TMP/empty.git"
pp_run "$PA" "$TMP/empty.git" "$(pp_line "$PA" refs/heads/feat refs/heads/main)"
expect_status 1 "pre-push: empty remote"
expect_out "no default branch" "pre-push: empty remote message"
pp_run "$PA" "$TMP/no-such-remote.git" "$(pp_line "$PA" refs/heads/feat refs/heads/feat)"
expect_status 2 "pre-push: unreachable remote"
expect_out "cannot query the remote" "pre-push: unreachable remote message"
# a commit whose tree is missing: the scan engine fails, the push is blocked
BROKEN="$(printf 'tree %s\nparent %s\nauthor Guard Test <dev@example.com> 1700000000 +0000\ncommitter Guard Test <dev@example.com> 1700000000 +0000\n\nfeat: broken\n' \
    "$(printf '%040d' 0 | tr 0 e)" "$(git -C "$PA" rev-parse main)" | git -C "$PA" hash-object --literally -t commit -w --stdin)"
pp_run "$PA" "$URL_A" "refs/heads/broken $BROKEN refs/heads/broken $ZERO_ID
"
expect_status 2 "pre-push: scan engine error blocks"
git -C "$PA" switch -q main

# identities
git -C "$PA" switch -q -c ids main
GIT_AUTHOR_EMAIL="$OTHER_MAIL" pp_commit "$PA" src/u1.txt "one" "feat: u1"
GIT_COMMITTER_EMAIL="$OTHER_MAIL" pp_commit "$PA" src/u2.txt "two" "feat: u2"
GIT_AUTHOR_EMAIL="$SVC_USER" GIT_COMMITTER_EMAIL="$SVC_WEB" pp_commit "$PA" src/u3.txt "three" "feat: u3"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/ids refs/heads/ids)"
expect_status 1 "pre-push: foreign author and committer"
expect_out "[identity] commit $(git -C "$PA" rev-parse ids~2): IDENTITY: author e-mail $OTHER_MAIL" "pre-push: wrong author"
expect_out "[identity] commit $(git -C "$PA" rev-parse ids~1): IDENTITY: committer e-mail $OTHER_MAIL" "pre-push: wrong committer"
expect_count 2 "^  \[identity\]" "pre-push: service addresses pass"
git -C "$PA" config --add skadia.guard.allowedEmail "$OTHER_MAIL"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/ids refs/heads/ids)"
expect_status 1 "pre-push: allowedEmail replaces user.email"
expect_out "[identity] commit $(git -C "$PA" rev-parse ids~2): IDENTITY: committer e-mail dev@example.com" "pre-push: user.email is no longer allowed once allowedEmail is set"
expect_count 2 "^  \[identity\]" "pre-push: the listed identity passes"
git -C "$PA" config --add skadia.guard.allowedEmail dev@example.com
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/ids refs/heads/ids)"
expect_status 0 "pre-push: several allowed identities"
git -C "$PA" config --unset-all skadia.guard.allowedEmail
# author and committer names: private lists and local paths; names listed
# in skadia.guard.allowedName pass
git -C "$PA" switch -q -c names main
GIT_AUTHOR_NAME="$PT_A Person" pp_commit "$PA" src/nm1.txt "one" "feat: nm1"
GIT_COMMITTER_NAME="Zz $HOME_PATH" pp_commit "$PA" src/nm2.txt "two" "feat: nm2"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/names refs/heads/names)"
expect_status 1 "pre-push: private values in author and committer names"
expect_out "[private-term] commit $(git -C "$PA" rev-parse names~1) (name): private term" "pre-push: author name finding"
expect_out "[local-path] commit $(git -C "$PA" rev-parse names) (name): local/private detail" "pre-push: committer name finding"
expect_out "names -> refs/heads/names: 2 new commit(s), 2 finding(s)" "pre-push: name findings counted for the ref"
git -C "$PA" config --add skadia.guard.allowedName "$PT_A Person"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/names refs/heads/names)"
expect_status 1 "pre-push: allowedName"
expect_no_out "[private-term]" "pre-push: a listed name passes"
expect_count 1 "^  \[local-path\]" "pre-push: an unlisted name still blocks"
git -C "$PA" config --unset-all skadia.guard.allowedName
# raw headers: a tag object merged into a commit (mergetag) is scanned like
# a tag (message, tagger identity and name; the signature block is not
# text); any other unknown header is a finding
git -C "$PA" switch -q -c mtag main
pp_commit "$PA" src/mt.txt "side" "feat: mt side"
MT_SIDE="$(git -C "$PA" rev-parse mtag)"
MT_TREE="$(git -C "$PA" rev-parse 'mtag^{tree}')"
MT_MAIN="$(git -C "$PA" rev-parse main)"
MT_OBJ="$(printf 'tree %s\nparent %s\nparent %s\nauthor Guard Test <dev@example.com> 1700000000 +0000\ncommitter Guard Test <dev@example.com> 1700000000 +0000\nmergetag object %s\n type commit\n tag zz-signed\n tagger Zz %s <%s> 1700000000 +0000\n \n notes on %s\n -----BEGIN SSH SIGNATURE-----\n U1NIU0lHzzsig\n -----END SSH SIGNATURE-----\n\nMerge tag zz-signed\n' \
    "$MT_TREE" "$MT_MAIN" "$MT_SIDE" "$MT_SIDE" "$PW_A" "$OTHER_MAIL" "$PT_B" | git -C "$PA" hash-object --literally -t commit -w --stdin)"
pp_run "$PA" "$URL_A" "refs/heads/mtag $MT_OBJ refs/heads/mtag $ZERO_ID
"
expect_status 1 "pre-push: merged tag object"
expect_out "[identity] commit $MT_OBJ (mergetag): IDENTITY: tagger e-mail $OTHER_MAIL" "pre-push: tagger identity of a merged tag"
expect_out "[private-term] commit $MT_OBJ (mergetag): private term" "pre-push: message of a merged tag"
expect_out "[private-word] commit $MT_OBJ (mergetag) (name): private word" "pre-push: tagger name of a merged tag"
expect_out "mtag -> refs/heads/mtag: 2 new commit(s), 3 finding(s)" "pre-push: merged tag findings counted for the ref"
UH_OBJ="$(printf 'tree %s\nparent %s\nauthor Guard Test <dev@example.com> 1700000000 +0000\ncommitter Guard Test <dev@example.com> 1700000000 +0000\nzzextra hidden value\n\nfeat: extra header\n' \
    "$MT_TREE" "$MT_MAIN" | git -C "$PA" hash-object --literally -t commit -w --stdin)"
pp_run "$PA" "$URL_A" "refs/heads/uh $UH_OBJ refs/heads/uh $ZERO_ID
"
expect_status 1 "pre-push: unknown commit header"
expect_out "[commit-header] commit $UH_OBJ: COMMIT-HEADER: the commit carries a header \"zzextra\"" "pre-push: unknown header finding"
expect_count 1 "^  \[" "pre-push: only the unknown header is reported"
git -C "$PA" switch -q main
printf 'x\0a b@example.com\0dev@example.com\0text\0' > "$TMP/rec-bad"
tsv_in "$PA" "$KIT/guard-scan" --format tsv --identities --profile ref-name --records "$TMP/rec-bad"
expect_status 2 "engine: identity field with a blank is an engine error"
tsv_in "$PA" "$KIT/guard-scan" --format tsv --identities --profile ref-name --text-file "$TMP/rec-bad"
expect_status 2 "engine: --identities needs --records"

# messages: made with --no-verify, by a rebase, and a merge resolution
git -C "$PA" switch -q -c msgs main
pp_commit "$PA" src/m1.txt "one" "fix: ${WF_REVIEW} findings"
pp_commit "$PA" src/m2.txt "two" "docs: note on $PT_A"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/msgs refs/heads/msgs)"
expect_status 1 "pre-push: messages made with --no-verify"
expect_out "[workflow-wording] commit $(git -C "$PA" rev-parse msgs~1) (message): workflow term: 1:" "pre-push: workflow term in a message"
expect_out "[private-term] commit $(git -C "$PA" rev-parse msgs) (message): private term" "pre-push: private term in a message"
git -C "$PA" switch -q -c rb main
pp_commit "$PA" src/r1.txt "one" "feat: r1 near $PW_A"
git -C "$PA" switch -q -c base2 main
pp_commit "$PA" src/r0.txt "zero" "feat: r0"
git -C "$PA" rebase -q base2 rb 2>/dev/null
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/rb refs/heads/rb)"
expect_status 1 "pre-push: message of a rebased commit"
expect_out "[private-word] commit $(git -C "$PA" rev-parse rb) (message)" "pre-push: rebased commit found"
expect_out "rb -> refs/heads/rb: 2 new commit(s), 1 finding(s)" "pre-push: rebase counts both commits"
git -C "$PA" switch -q -c m1 main
pp_commit "$PA" src/mf.txt "alpha" "feat: alpha"
git -C "$PA" switch -q -c m2 main
pp_commit "$PA" src/mf.txt "beta" "feat: beta"
git -C "$PA" merge -q --no-edit m1 >/dev/null 2>&1
printf 'alpha beta %s\n' "$PT_B" > "$PA/src/mf.txt"
git -C "$PA" add src/mf.txt
git -C "$PA" commit -q --no-verify --no-edit
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/m2 refs/heads/m2)"
expect_status 1 "pre-push: private term added by a conflict resolution"
expect_out "[private-term] commit $(git -C "$PA" rev-parse m2): private term" "pre-push: finding on the merge commit"
# a token added only by a conflict resolution: gitleaks reads no merge
# patches, the engine's own secret rules report it (gitleaks is the no-op
# stand-in here)
git -C "$PA" switch -q -c ms1 main
pp_commit "$PA" src/ms.txt "alpha" "feat: ms alpha"
git -C "$PA" switch -q -c ms2 main
pp_commit "$PA" src/ms.txt "beta" "feat: ms beta"
git -C "$PA" merge -q --no-edit ms1 >/dev/null 2>&1
printf 'alpha beta key %s\n' "$AWS_KEY" > "$PA/src/ms.txt"
git -C "$PA" add src/ms.txt
git -C "$PA" commit -q --no-verify --no-edit
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/ms2 refs/heads/ms2)"
expect_status 1 "pre-push: token added by a conflict resolution"
expect_out "[secret] commit $(git -C "$PA" rev-parse ms2): SECRET[AWS_ACCESS_KEY]" "pre-push: the engine reports the token on the merge commit"
# a merge with three parents: what it adds itself cannot be checked, so it
# is refused with its reason (here it adds a private term)
for b in oc1 oc2 oc3; do
    git -C "$PA" switch -q -c "$b" main
    pp_commit "$PA" "src/$b.txt" "$b" "feat: $b"
done
git -C "$PA" switch -q oc1
git -C "$PA" merge -q --no-commit oc2 oc3 >/dev/null 2>&1
printf 'merged %s\n' "$PT_A" > "$PA/src/oc-merge.txt"
git -C "$PA" add src/oc-merge.txt
git -C "$PA" commit -q --no-verify -m "Merge oc2 and oc3"
OCT="$(git -C "$PA" rev-parse oc1)"
if [ "$(git -C "$PA" rev-list --parents -n 1 "$OCT" | wc -w)" -eq 4 ]; then ok; else bad "test set-up: no three-parent merge"; fi
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/oc1 refs/heads/oc1)"
expect_status 1 "pre-push: merge with three parents is refused"
expect_out "[octopus-merge] commit $OCT: OCTOPUS-MERGE: merge commit with 3 parents" "pre-push: three-parent merge reason"
expect_no_out "cannot parse" "pre-push: three-parent merge is no parser error"
tsv_in "$PA" "$KIT/guard-scan" --format tsv --range main..oc1
expect_status 1 "engine: range with a three-parent merge"
expect_out "octopus-merge${TAB}privacy${TAB}$OCT${TAB}" "engine: three-parent merge finding"
git -C "$PA" switch -q main
# ref name with a private word
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/feat "refs/heads/topic-$PW_A")"
expect_status 1 "pre-push: private word in the remote ref name"
expect_out "[private-word] ref refs/heads/topic-$PW_A: private word" "pre-push: ref name finding"

# replacement objects do not change what is scanned
git -C "$PA" switch -q -c repl main
pp_commit "$PA" src/rp.txt "hidden $PT_A" "feat: rp"
REPL_ORIG="$(git -C "$PA" rev-parse repl)"
REPL_TREE="$(git -C "$PA" rev-parse 'main^{tree}')"
REPL_NEW="$(git -C "$PA" commit-tree -p main -m "feat: rp" "$REPL_TREE")"
git -C "$PA" replace "$REPL_ORIG" "$REPL_NEW"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/repl refs/heads/repl)"
expect_status 1 "pre-push: replacement object does not hide content"
git -C "$PA" replace -d "$REPL_ORIG" >/dev/null
git -C "$PA" switch -q main

# commit cap
mk_commits() {
    # mk_commits <repo> <branch> <count>: empty commits on top of main
    git -C "$1" rev-parse main | awk -v b="$2" -v n="$3" '{ base = $1 }
        END { for (i = 1; i <= n; i++) {
                printf "commit refs/heads/%s\ncommitter Guard Test <dev@example.com> %d +0000\ndata <<EOM\nchore: step %d\nEOM\n", b, 1700000000 + i, i
                if (i == 1) printf "from %s\n", base
                printf "\n" } }' | git -C "$1" fast-import --quiet
}
mk_commits "$PA" big 501
mk_commits "$PA" cap 500
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/cap refs/heads/cap)"
expect_status 0 "pre-push: 500 new commits pass"
expect_no_out "legacy pattern list" "pre-push: no status line about the legacy pattern list"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/big refs/heads/big)"
expect_status 1 "pre-push: 501 new commits are refused"
expect_out "[commit-cap] push: COMMIT-CAP: 501 new commits" "pre-push: commit cap message"
OUT="$(cd "$PA" && pp_line "$PA" refs/heads/big refs/heads/big | SKADIA_GUARD_ALLOW_LARGE_PUSH=1 "$KIT/pre-push" origin "$URL_A" 2>&1)"
ST=$?
expect_status 0 "pre-push: 501 new commits with the override"
expect_out "SKADIA_GUARD_ALLOW_LARGE_PUSH=1: 501 new commits" "pre-push: override notice"

# gitleaks: finding, tool error, inconsistent results, arguments
git -C "$PA" switch -q feat
printf 'generic-api-key\t%s\t"src/b.txt"\t1\n' "$(git -C "$PA" rev-parse feat)" > "$TMP/gl.rep"
printf '# gitleaks configuration\n' > "$PA/.gitleaks.toml"
gl_run() {
    OUT="$(cd "$PA" && pp_line "$PA" refs/heads/feat refs/heads/feat \
        | env PATH="$TMP/glstub:$PATH" GL_STUB_LOG="$TMP/gl.args" GL_STUB_TEXT_REPORT= GL_STUB_TEXT_EXIT=0 \
            "$@" "$KIT/pre-push" origin "$URL_A" 2>&1)"
    ST=$?
}
rm -f "$TMP/gl.args" "$TMP/gl.cfg"
printf 'zz-worktree-ignore\n' > "$PA/.gitleaksignore"
gl_run GL_STUB_EXIT=99 GL_STUB_REPORT="$TMP/gl.rep" GL_STUB_CFG="$TMP/gl.cfg"
expect_status 1 "pre-push: gitleaks finding blocks"
expect_out "[gitleaks:generic-api-key] commit $(git -C "$PA" rev-parse feat): SECRET (gitleaks generic-api-key): \"src/b.txt\":1" "pre-push: gitleaks finding names rule, commit, path, line"
OUT="$(cat "$TMP/gl.args")"
expect_out "--redact" "gitleaks runs redacted"
expect_out "--log-opts $(git -C "$PA" rev-parse feat) --not " "gitleaks scans the pushed tip"
expect_out "--not $(git -C "$PA" rev-parse feat~1) " "gitleaks excludes the parent of the new commit that the remote has"
expect_count 1 "^git " "gitleaks runs once"
expect_count 1 "^dir " "gitleaks runs once over the messages"
# configuration and ignore file: never the work tree's; a tip without its
# own configuration gets the default rules and an empty ignore file
OUT="$(cat "$TMP/gl.cfg")"
expect_no_out "# gitleaks configuration" "gitleaks ignores the work tree configuration"
expect_no_out "zz-worktree-ignore" "gitleaks ignores the work tree ignore file"
expect_out "useDefault = true" "gitleaks gets the default rules when the tip has no configuration"
expect_no_out "pwd=$PA GIT_DIR=" "gitleaks does not run in the work tree"
expect_out "GIT_DIR=$PA/.git" "gitleaks reads the repository through GIT_DIR"
# messages go through gitleaks as texts
printf 'generic-api-key\t"%s"\t1\n' "/zz/text/1" > "$TMP/gl.text.rep"
gl_run GL_STUB_TEXT_EXIT=99 GL_STUB_TEXT_REPORT="$TMP/gl.text.rep"
expect_status 1 "pre-push: gitleaks finding in a commit message blocks"
expect_out "[gitleaks:generic-api-key] commit $(git -C "$PA" rev-parse feat) (message): SECRET (gitleaks generic-api-key): line 1" "pre-push: gitleaks finding in a message names the commit"
# a pushed tip with its own configuration and ignore file: those are used,
# not the changed copies in the work tree; two tips with different files
# get two runs; the push changes the files, which gets a notice
git -C "$PA" switch -q -c glcfg feat
rm -f "$PA/.gitleaksignore"
pp_commit "$PA" .gitleaks.toml "# zz committed configuration" "chore: gitleaks configuration"
pp_commit "$PA" .gitleaksignore "zz-committed-ignore" "chore: gitleaks ignore file"
printf '# zz changed in the work tree\n' > "$PA/.gitleaks.toml"
printf 'zz-worktree-ignore\n' > "$PA/.gitleaksignore"
rm -f "$TMP/gl.args" "$TMP/gl.cfg"
OUT="$(cd "$PA" && { pp_line "$PA" refs/heads/glcfg refs/heads/glcfg; pp_line "$PA" refs/heads/feat refs/heads/feat; } \
    | env PATH="$TMP/glstub:$PATH" GL_STUB_LOG="$TMP/gl.args" GL_STUB_CFG="$TMP/gl.cfg" "$KIT/pre-push" origin "$URL_A" 2>&1)"
ST=$?
expect_status 0 "pre-push: tips with their own gitleaks files"
expect_out "this push changes .gitleaks.toml or .gitleaksignore" "pre-push: notice for a changed gitleaks configuration"
OUT="$(cat "$TMP/gl.cfg")"
expect_out "# zz committed configuration" "gitleaks uses the configuration of the pushed tip"
expect_out "zz-committed-ignore" "gitleaks uses the ignore file of the pushed tip"
expect_no_out "zz changed in the work tree" "gitleaks ignores the changed work tree configuration"
expect_no_out "zz-worktree-ignore" "gitleaks ignores the changed work tree ignore file"
expect_count 2 "^== run git " "gitleaks runs once per configuration"
OUT="$(cat "$TMP/gl.args")"
expect_out "--log-opts $(git -C "$PA" rev-parse glcfg) --not " "the run with the tip's configuration scans that tip"
printf '# zz committed configuration\n' > "$PA/.gitleaks.toml"
printf 'zz-committed-ignore\n' > "$PA/.gitleaksignore"
git -C "$PA" switch -q feat
# text scans take the files from HEAD, not from the work tree or the
# current directory
git -C "$PA" switch -q glcfg
printf '# zz changed in the work tree\n' > "$PA/.gitleaks.toml"
printf 'zz-worktree-ignore\n' > "$PA/.gitleaksignore"
printf 'plain text\n' > "$TMP/gl.text"
rm -f "$TMP/gl.cfg"
OUT="$(cd "$PA" && env PATH="$TMP/glstub:$PATH" GL_STUB_CFG="$TMP/gl.cfg" "$KIT/guard-scan" --profile public-body --text-file "$TMP/gl.text" 2>&1)"
ST=$?
expect_status 0 "engine: text scan with gitleaks"
OUT="$(cat "$TMP/gl.cfg")"
expect_out "# zz committed configuration" "engine: gitleaks takes the configuration from HEAD"
expect_out "zz-committed-ignore" "engine: gitleaks takes the ignore file from HEAD"
expect_no_out "zz changed in the work tree" "engine: gitleaks ignores the work tree configuration"
expect_no_out "zz-worktree-ignore" "engine: gitleaks ignores the ignore file of the current directory"
printf '# zz committed configuration\n' > "$PA/.gitleaks.toml"
printf 'zz-committed-ignore\n' > "$PA/.gitleaksignore"
git -C "$PA" switch -q feat
printf '# zz untracked\n' > "$PA/.gitleaks.toml"
rm -f "$TMP/gl.cfg"
OUT="$(cd "$PA" && env PATH="$TMP/glstub:$PATH" GL_STUB_CFG="$TMP/gl.cfg" "$KIT/guard-scan" --profile commit-message --gitleaks --text-file "$TMP/gl.text" 2>&1)"
ST=$?
expect_status 0 "engine: --gitleaks adds gitleaks to a text profile"
OUT="$(cat "$TMP/gl.cfg")"
expect_out "useDefault = true" "engine: default rules when HEAD has no configuration"
expect_no_out "# zz untracked" "engine: an untracked configuration is not used"
tsv_in "$PA" "$KIT/guard-scan" --gitleaks --staged
expect_status 2 "engine: --gitleaks needs a text mode"
rm -f "$PA/.gitleaks.toml"
printf '# gitleaks configuration\n' > "$PA/.gitleaks.toml"
gl_run GL_STUB_EXIT=1
expect_status 2 "pre-push: gitleaks tool error"
gl_run GL_STUB_EXIT=0 GL_STUB_REPORT="$TMP/gl.rep"
expect_status 2 "pre-push: gitleaks clean exit with findings"
gl_run GL_STUB_EXIT=99
expect_status 2 "pre-push: gitleaks leak exit without findings"
rm -f "$PA/.gitleaks.toml"
NOGL_PATH="$TMP/nogl:/usr/bin:/bin"
mkdir -p "$TMP/nogl"
if PATH="$NOGL_PATH" command -v gitleaks >/dev/null 2>&1; then
    echo "note: gitleaks is installed in /usr/bin or /bin; missing-gitleaks cases skipped"
else
    OUT="$(cd "$PA" && pp_line "$PA" refs/heads/feat refs/heads/feat | PATH="$NOGL_PATH" "$KIT/pre-push" origin "$URL_A" 2>&1)"
    ST=$?
    expect_status 0 "pre-push: gitleaks missing outside strict mode"
    expect_out "gitleaks not found in PATH; secret scan skipped" "pre-push: missing gitleaks notice"
fi
# the real binary, when it is installed: a synthetic token is found
REAL_GL="$(PATH="${PATH#"$TMP/stubs:"}" command -v gitleaks 2>/dev/null || true)"
if [ -n "$REAL_GL" ]; then
    mkdir -p "$TMP/realgl"
    ln -sf "$REAL_GL" "$TMP/realgl/gitleaks"
    git -C "$PA" switch -q -c secret main
    pp_commit "$PA" src/token.txt "token = \"$(printf 'gh%s_' p)aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3zA5\"" "feat: token"
    OUT="$(cd "$PA" && pp_line "$PA" refs/heads/secret refs/heads/secret | PATH="$TMP/realgl:$PATH" "$KIT/pre-push" origin "$URL_A" 2>&1)"
    ST=$?
    expect_status 1 "pre-push: real gitleaks finds a synthetic token"
    expect_out "] commit $(git -C "$PA" rev-parse secret): SECRET (gitleaks " "pre-push: real gitleaks finding"
    expect_out "\"src/token.txt\":1" "pre-push: real gitleaks path and line"
    git -C "$PA" switch -q main
else
    echo "note: no gitleaks binary installed; real gitleaks case skipped"
fi
pp_tmp_empty "$PA" "pre-push: no leftover work files"

# the default-branch tip is fetched when missing locally: no ref changes, no
# FETCH_HEAD; a failed fetch blocks
PB="$TMP/pb"
pp_new pb
git clone -q "$TMP/pb.git" "$TMP/pb-other" 2>/dev/null
pp_commit "$TMP/pb-other" src/n0.txt "new one" "feat: new main one"
pp_commit "$TMP/pb-other" src/n1.txt "new two" "feat: new main two"
pp_commit "$TMP/pb-other" src/n.txt "newer" "feat: newer main"
git -C "$TMP/pb-other" push -q origin main 2>/dev/null
NEWER="$(git -C "$TMP/pb-other" rev-parse main)"
git -C "$PB" switch -q -c feat
pp_commit "$PB" src/a.txt "clean" "feat: add a"
git -C "$PB" for-each-ref > "$TMP/pb.refs.before"
pp_run "$PB" "$TMP/pb.git" "$(pp_line "$PB" refs/heads/feat refs/heads/feat)"
expect_status 0 "pre-push: missing default-branch tip is fetched"
expect_out "pre-push: refs/heads/feat -> refs/heads/feat: 1 new commit(s), 0 finding(s)" "pre-push: commits of the moved default branch are not new"
git -C "$PB" for-each-ref > "$TMP/pb.refs.after"
if cmp -s "$TMP/pb.refs.before" "$TMP/pb.refs.after"; then ok; else bad "pre-push: the fetch changed refs"; fi
if [ -e "$PB/.git/FETCH_HEAD" ]; then bad "pre-push: the fetch wrote FETCH_HEAD"; else ok; fi
if git -C "$PB" cat-file -e "$NEWER^{commit}" 2>/dev/null; then ok; else bad "pre-push: default-branch tip not fetched"; fi
pp_tmp_empty "$PB" "pre-push: no leftover work files after a fetch"
PB2="$TMP/pb2"
git clone -q "$TMP/pb.git" "$PB2" 2>/dev/null
pp_commit "$TMP/pb-other" src/n2.txt "newest" "feat: newest main"
git -C "$TMP/pb-other" push -q origin main 2>/dev/null
NEWEST="$(git -C "$TMP/pb-other" rev-parse main)"
rm -f "$TMP/pb.git/objects/${NEWEST:0:2}/${NEWEST:2}"
git -C "$PB2" switch -q -c feat
pp_commit "$PB2" src/a.txt "clean" "feat: add a"
pp_run "$PB2" "$TMP/pb.git" "$(pp_line "$PB2" refs/heads/feat refs/heads/feat)"
expect_status 2 "pre-push: failed fetch of the default branch blocks"
expect_out "cannot fetch the remote's default branch" "pre-push: failed fetch message"

# every pushed tip is checked with the kit's data files of its own tree and
# with its own merge base with the default branch: a ref pushed together
# with a newer ref that relaxes a data file or forked later is not checked
# with that ref's rules. Engine calls are counted through a kit copy whose
# engine is a wrapper.
PG="$TMP/pg"
pp_new pg
priv_setup "$PG"
URL_G="$TMP/pg.git"
KIT_CNT="$TMP/kit-cnt"
mkdir -p "$KIT_CNT"
cp -p "$KIT/pre-push" "$KIT_CNT/"
cat > "$KIT_CNT/guard-scan" <<EOF
#!/bin/sh
case " \$* " in *" --range "*) echo range >> "$TMP/pg.calls" ;; esac
exec "$KIT/guard-scan" "\$@"
EOF
chmod +x "$KIT_CNT/guard-scan"
# pg_commit <seconds> <message>: commits what is staged at a fixed date
pg_commit() {
    GIT_AUTHOR_DATE="$1 +0000" GIT_COMMITTER_DATE="$1 +0000" git -C "$PG" commit -q --no-verify -m "$2"
}
# pg_run <input>: the hook of the counting kit; PG_CALLS gets the number of
# range scans
pg_run() {
    rm -f "$TMP/pg.calls"
    OUT="$(cd "$PG" && printf '%s' "$1" | "$KIT_CNT/pre-push" origin "$URL_G" 2>&1)"
    ST=$?
    PG_CALLS=0
    [ ! -f "$TMP/pg.calls" ] || PG_CALLS="$(wc -l < "$TMP/pg.calls")"
}
expect_calls() {
    if [ "$PG_CALLS" -eq "$1" ]; then ok; else bad "$2: $PG_CALLS range scan(s), expected $1"; show; fi
}
git -C "$PG" switch -q -c ga main
mkdir -p "$PG/bulk"
yes 'plain words' | head -c 756000 > "$PG/bulk/big.txt"
git -C "$PG" add bulk
pg_commit 1700000100 "feat: add bulk data"
git -C "$PG" switch -q -c gb main
mkdir -p "$PG/.githooks"
printf 'bulk/\n' > "$PG/.githooks/large-files-allowlist-paths.txt"
git -C "$PG" add .githooks
pg_commit 1700000200 "chore: allow bulk files"
git -C "$PG" switch -q -c gc main
mkdir -p "$PG/src"
printf 'clean\n' > "$PG/src/c.txt"
git -C "$PG" add src/c.txt
pg_commit 1700000300 "feat: add c"
pg_run "$(pp_line "$PG" refs/heads/ga refs/heads/ga)"
expect_status 1 "pre-push groups: large file on its own branch"
expect_out "[large-file] commit $(git -C "$PG" rev-parse ga): LARGE_FILE: bulk/big.txt" "pre-push groups: large-file finding"
pg_run "$(pp_line "$PG" refs/heads/ga refs/heads/ga; pp_line "$PG" refs/heads/gb refs/heads/gb)"
expect_status 1 "pre-push groups: a newer ref's large-file allowlist does not cover another ref"
expect_count 1 "^  \[large-file\] commit $(git -C "$PG" rev-parse ga): LARGE_FILE: bulk/big.txt" "pre-push groups: large file found next to the allowlist branch"
expect_out "refs/heads/ga -> refs/heads/ga: 1 new commit(s), 1 finding(s)" "pre-push groups: large file counted for its ref"
expect_out "refs/heads/gb -> refs/heads/gb: 1 new commit(s), 0 finding(s)" "pre-push groups: allowlist branch has no finding"
expect_calls 2 "pre-push groups: two data-file trees, two range scans"
pg_run "$(pp_line "$PG" refs/heads/ga refs/heads/ga; pp_line "$PG" refs/heads/gc refs/heads/gc)"
expect_status 1 "pre-push groups: same data files and merge base"
expect_calls 1 "pre-push groups: refs with the same data files and merge base share one range scan"
expect_out "refs/heads/gc -> refs/heads/gc: 1 new commit(s), 0 finding(s)" "pre-push groups: shared scan keeps per-ref counts"
# a delete next to the two branches
pg_run "(delete) $ZERO_ID refs/heads/zz-old $(git -C "$PG" rev-parse main)
$(pp_line "$PG" refs/heads/ga refs/heads/ga)
$(pp_line "$PG" refs/heads/gb refs/heads/gb)"
expect_status 1 "pre-push groups: delete and two branches"
expect_count 1 "^  \[large-file\]" "pre-push groups: delete and two branches, one finding"
expect_count 2 "^pre-push: .* new commit" "pre-push groups: no summary line for the delete"
# a commit reachable from tips of two groups: scanned with each tip's data
# files, listed once, counted for the ref whose own files report it
git -C "$PG" switch -q -c gd ga
mkdir -p "$PG/.githooks"
printf 'bulk/\n' > "$PG/.githooks/large-files-allowlist-paths.txt"
git -C "$PG" add .githooks
pg_commit 1700000400 "chore: allow bulk files on top"
git -C "$PG" switch -q -c ge ga
mkdir -p "$PG/.githooks"
printf 'zz-none/\n' > "$PG/.githooks/opaque-run-allowlist-paths.txt"
git -C "$PG" add .githooks
pg_commit 1700000500 "chore: list an opaque path"
pg_run "$(pp_line "$PG" refs/heads/gd refs/heads/gd)"
expect_status 0 "pre-push groups: a branch whose own allowlist covers its large file"
pg_run "$(pp_line "$PG" refs/heads/ga refs/heads/ga; pp_line "$PG" refs/heads/gd refs/heads/gd)"
expect_status 1 "pre-push groups: shared commit, one group allows it"
expect_count 1 "^  \[large-file\]" "pre-push groups: shared commit finding listed once"
expect_out "refs/heads/ga -> refs/heads/ga: 1 new commit(s), 1 finding(s)" "pre-push groups: shared commit finding counted for the ref whose files report it"
expect_out "refs/heads/gd -> refs/heads/gd: 2 new commit(s), 0 finding(s)" "pre-push groups: not counted for the ref whose files allow it"
pg_run "$(pp_line "$PG" refs/heads/ga refs/heads/ga; pp_line "$PG" refs/heads/ge refs/heads/ge)"
expect_status 1 "pre-push groups: shared commit, both groups report it"
expect_calls 2 "pre-push groups: two data-file trees on one line of history"
expect_count 1 "^  \[large-file\]" "pre-push groups: finding of both groups listed once"
expect_out "pre-push: 1 finding(s); nothing was pushed." "pre-push groups: total counts the finding once"
expect_out "refs/heads/ge -> refs/heads/ge: 2 new commit(s), 1 finding(s)" "pre-push groups: finding of both groups counted for each ref"
# the same for the opaque-run allowlist
git -C "$PG" switch -q -c oa main
mkdir -p "$PG/src"
printf 'x = "%s"\n' "$RUN_1024" > "$PG/src/run.txt"
git -C "$PG" add src/run.txt
pg_commit 1700000600 "feat: add run"
git -C "$PG" switch -q -c ob main
mkdir -p "$PG/.githooks"
printf 'src/run.txt\n' > "$PG/.githooks/opaque-run-allowlist-paths.txt"
git -C "$PG" add .githooks
pg_commit 1700000700 "chore: allow the run"
pg_run "$(pp_line "$PG" refs/heads/oa refs/heads/oa)"
expect_status 1 "pre-push groups: opaque run on its own branch"
pg_run "$(pp_line "$PG" refs/heads/oa refs/heads/oa; pp_line "$PG" refs/heads/ob refs/heads/ob)"
expect_status 1 "pre-push groups: a newer ref's opaque-run allowlist does not cover another ref"
expect_out "opaque encoded run in src/run.txt:1:" "pre-push groups: opaque run found next to the allowlist branch"
expect_out "refs/heads/oa -> refs/heads/oa: 1 new commit(s), 1 finding(s)" "pre-push groups: opaque run counted for its ref"
# merge base: a value known on the default branch at one ref's merge base
# is not known for a ref that forked before it was added
git -C "$PG" switch -q -c ma main
mkdir -p "$PG/docs"
printf 'about %s\n' "$PT_B" > "$PG/docs/k.md"
git -C "$PG" add docs
pg_commit 1700000800 "docs: add k"
git -C "$PG" switch -q main
mkdir -p "$PG/docs"
printf 'about %s\n' "$PT_B" > "$PG/docs/k.md"
git -C "$PG" add docs
pg_commit 1700000900 "docs: add k on main"
git -C "$PG" push -q origin main 2>/dev/null
git -C "$PG" switch -q -c mb main
printf 'about %s\nmore about %s\n' "$PT_B" "$PT_B" > "$PG/docs/k.md"
git -C "$PG" add docs
pg_commit 1700001000 "docs: extend k"
pg_run "$(pp_line "$PG" refs/heads/mb refs/heads/mb)"
expect_status 0 "pre-push groups: value known at the merge base is suppressed"
pg_run "$(pp_line "$PG" refs/heads/ma refs/heads/ma)"
expect_status 1 "pre-push groups: value unknown at the older merge base"
pg_run "$(pp_line "$PG" refs/heads/ma refs/heads/ma; pp_line "$PG" refs/heads/mb refs/heads/mb)"
expect_status 1 "pre-push groups: the merge base of another ref does not suppress a value"
expect_out "[private-term] commit $(git -C "$PG" rev-parse ma): private term" "pre-push groups: value found next to the later fork"
expect_out "refs/heads/ma -> refs/heads/ma: 1 new commit(s), 1 finding(s)" "pre-push groups: value counted for its ref"
expect_out "refs/heads/mb -> refs/heads/mb: 1 new commit(s), 0 finding(s)" "pre-push groups: later fork keeps its suppression"
expect_calls 2 "pre-push groups: two merge bases, two range scans"
git -C "$PG" switch -q main
pp_tmp_empty "$PG" "pre-push groups: no leftover work files"

# gitleaks gets the pushed tips and, after --not, only the parents of new
# commits that the remote has: a remote that advertises thousands of
# commits (branches and pull request heads) does not keep it from starting.
# Tips that do not fit into one argument are spread over several runs.
PH="$TMP/ph"
pp_new ph
URL_H="$TMP/ph.git"
# ph_chain <repo> <ref prefix> <count> <first date> [side]: a line of empty
# commits on top of main, each with its own ref <prefix><n>; with "side"
# every commit sits directly on main
ph_chain() {
    git -C "$1" rev-parse main | awk -v p="$2" -v n="$3" -v d="$4" -v side="${5:-}" '{ base = $1 }
        END { for (i = 1; i <= n; i++) {
                printf "commit %s%d\nmark :%d\ncommitter Guard Test <dev@example.com> %d +0000\ndata <<EOM\nchore: step %d\nEOM\n", p, i, i, d + i, i
                if (i == 1 || side != "") printf "from %s\n", base; else printf "from :%d\n", i - 1
                printf "\n" } }' | git -C "$1" fast-import --quiet
}
ph_chain "$PH" refs/zz/c 3600 1700000000
git -C "$PH" push -q origin refs/zz/c3600:refs/heads/zz-last 2>/dev/null
git -C "$PH" for-each-ref --format='%(objectname) %(refname)' refs/zz/ \
    | awk '{ n = substr($2, 10); if (n % 2) print "create refs/heads/zz/c" n " " $1; else print "create refs/pull/" n "/head " $1 }' \
    | git -C "$TMP/ph.git" update-ref --stdin
PH_ADV="$(git -C "$TMP/ph.git" for-each-ref | wc -l)"
if [ "$PH_ADV" -gt 3500 ]; then ok; else bad "test set-up: only $PH_ADV refs on the remote"; fi
PH_MAIN="$(git -C "$PH" rev-parse main)"
git -C "$PH" switch -q -c hs main
pp_commit "$PH" src/h.txt "clean" "feat: add h"
PH_HS="$(git -C "$PH" rev-parse hs)"
rm -f "$TMP/gl.args"
OUT="$(cd "$PH" && pp_line "$PH" refs/heads/hs refs/heads/hs \
    | env PATH="$TMP/glstub:$PATH" GL_STUB_LOG="$TMP/gl.args" "$KIT/pre-push" origin "$URL_H" 2>&1)"
ST=$?
expect_status 0 "pre-push: gitleaks starts next to a remote with 3 600 advertised commits"
expect_out "refs/heads/hs -> refs/heads/hs: 1 new commit(s), 0 finding(s)" "pre-push: many advertised commits, one new commit"
OUT="$(cat "$TMP/gl.args" 2>/dev/null)"
expect_out "--log-opts $PH_HS --not $PH_MAIN $TMP/" "pre-push: gitleaks excludes only the parent the remote has"
expect_count 1 "^git " "pre-push: many advertised commits, one gitleaks run"
if [ -n "$REAL_GL" ]; then
    git -C "$PH" switch -q -c hsec main
    pp_commit "$PH" src/token.txt "token = \"$(printf 'gh%s_' p)aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3zA5\"" "feat: token"
    OUT="$(cd "$PH" && pp_line "$PH" refs/heads/hsec refs/heads/hsec | PATH="$TMP/realgl:$PATH" "$KIT/pre-push" origin "$URL_H" 2>&1)"
    ST=$?
    expect_status 1 "pre-push: real gitleaks next to a remote with 3 600 advertised commits"
    expect_out "] commit $(git -C "$PH" rev-parse hsec): SECRET (gitleaks " "pre-push: real gitleaks finds the token next to many advertised commits"
    git -C "$PH" switch -q main
else
    echo "note: no gitleaks binary installed; real gitleaks case with many advertised commits skipped"
fi
pp_tmp_empty "$PH" "pre-push: no leftover work files after a push next to many advertised commits"
# 1 700 new refs, each with one new commit on main: their ids do not fit
# into one argument; every tip is scanned, each run with the parent the
# remote has
PJ="$TMP/pj"
pp_new pj
PJ_MAIN="$(git -C "$PJ" rev-parse main)"
ph_chain "$PJ" refs/heads/zt/t 1700 1710000000 side
git -C "$PJ" for-each-ref --format="%(refname) %(objectname) %(refname) $ZERO_ID" refs/heads/zt/ > "$TMP/pj.in"
rm -f "$TMP/gl.args"
OUT="$(cd "$PJ" && env PATH="$TMP/glstub:$PATH" GL_STUB_LOG="$TMP/gl.args" SKADIA_GUARD_ALLOW_LARGE_PUSH=1 \
    "$KIT/pre-push" origin "$TMP/pj.git" < "$TMP/pj.in" 2>&1)"
ST=$?
expect_status 0 "pre-push: 1 700 new refs"
OUT="$(cat "$TMP/gl.args" 2>/dev/null)"
expect_count 2 "^git " "pre-push: tips over the argument limit take two gitleaks runs"
expect_count 2 " --not $PJ_MAIN $TMP/" "pre-push: each gitleaks run excludes the parent the remote has"
git -C "$PJ" for-each-ref --format='%(objectname)' refs/heads/zt/ > "$TMP/ph.tips"
PH_MISSING="$(awk 'FILENAME == ARGV[1] { want[$1] = 1; next } /^git / { for (f = 1; f <= NF; f++) seen[$f] = 1 }
    END { for (w in want) if (!(w in seen)) m++; print m + 0 }' "$TMP/ph.tips" "$TMP/gl.args")"
if [ "$PH_MISSING" -eq 0 ]; then ok; else bad "pre-push: $PH_MISSING tip(s) not given to gitleaks"; fi
PH_LONGEST="$(awk '/^git / { if (length($0) > m) m = length($0) } END { print m + 0 }' "$TMP/gl.args")"
if [ "$PH_LONGEST" -lt 70000 ]; then ok; else bad "pre-push: a gitleaks call of $PH_LONGEST bytes"; fi
pp_tmp_empty "$PJ" "pre-push: no leftover work files after a push with many refs"

# root commits: those of every branch on the remote count as known, so a
# branch with its own history that the remote already has can be updated;
# a root that the remote holds only under a pull request ref does not count
PK="$TMP/pk"
pp_new pk
git -C "$PK" switch -q --orphan pages
pp_commit "$PK" site/index.txt "first page" "docs: first page"
git -C "$PK" push -q origin pages 2>/dev/null
pp_commit "$PK" site/next.txt "next page" "docs: next page"
pp_run "$PK" "$TMP/pk.git" "$(pp_line "$PK" refs/heads/pages refs/heads/pages)"
expect_status 0 "pre-push: update of a branch with its own root that the remote has"
expect_out "refs/heads/pages -> refs/heads/pages: 1 new commit(s), 0 finding(s)" "pre-push: own-root branch update counts its new commit"
git -C "$PK" switch -q -c pages-copy pages
pp_commit "$PK" site/copy.txt "copy" "docs: copy"
pp_run "$PK" "$TMP/pk.git" "$(pp_line "$PK" refs/heads/pages-copy refs/heads/pages-copy)"
expect_status 0 "pre-push: new branch on top of a root another remote branch has"
git -C "$PK" switch -q --orphan unknown
pp_commit "$PK" src/u.txt "unknown history" "feat: unknown"
pp_run "$PK" "$TMP/pk.git" "$(pp_line "$PK" refs/heads/unknown refs/heads/unknown)"
expect_status 1 "pre-push: a root no branch of the remote has is still refused"
expect_out "[history-root] commit $(git -C "$PK" rev-parse unknown): HISTORY: root commit" "pre-push: unknown root finding"
git -C "$PK" switch -q --orphan pr-only
pp_commit "$PK" src/p.txt "proposed history" "feat: proposed"
git -C "$PK" push -q origin pr-only:refs/pull/7/head 2>/dev/null
pp_run "$PK" "$TMP/pk.git" "$(pp_line "$PK" refs/heads/pr-only refs/heads/pr-only)"
expect_status 1 "pre-push: a root reachable only from a pull request ref is refused"
expect_out "[history-root] commit $(git -C "$PK" rev-parse pr-only): HISTORY: root commit" "pre-push: pull request root finding"
expect_out "refs/heads/pr-only -> refs/heads/pr-only: 0 new commit(s), 1 finding(s)" "pre-push: pull request root counted for its ref"
pp_commit "$PK" src/p2.txt "more" "feat: more on top"
pp_run "$PK" "$TMP/pk.git" "$(pp_line "$PK" refs/heads/pr-only refs/heads/pr-only)"
expect_status 1 "pre-push: new commits on a root reachable only from a pull request ref are refused"
git -C "$PK" switch -q main
pp_tmp_empty "$PK" "pre-push: no leftover work files after the root cases"

# published remotes (skadia.guard.publishedRemote): a contributor pushes to
# a fork that lags behind the main repository. Only the fork's advertised
# history counts. Refuse any configured exemption before scanning.
pu_refused() {
    expect_status 2 "published remote: $1"
    expect_out "git config --unset-all skadia.guard.publishedRemote" "published remote: $1 remedy"
    expect_count 1 '^' "published remote: $1 single diagnostic"
}
git init -q --bare "$TMP/pu-up.git"
new_repo "$TMP/pu-m"
git -C "$TMP/pu-m" push -q "$TMP/pu-up.git" main 2>/dev/null
git clone -q --bare "$TMP/pu-up.git" "$TMP/pu-fork.git" 2>/dev/null
pu_other() { # pu_other <path> <content> <message>: a commit by another identity
    GIT_AUTHOR_EMAIL="$OTHER_MAIL" GIT_COMMITTER_EMAIL="$OTHER_MAIL" pp_commit "$TMP/pu-m" "$@"
}
pu_other src/up1.txt "upstream one" "feat: upstream one"
pu_other src/up2.txt "upstream mentions $PT_A" "feat: upstream two"
pu_other src/up3.txt "upstream three" "feat: upstream three"
git -C "$TMP/pu-m" push -q "$TMP/pu-up.git" main 2>/dev/null
PU_UP2="$(git -C "$TMP/pu-m" rev-parse main~1)"
# an orphan branch and an orphan commit behind a tag on the main repository
git -C "$TMP/pu-m" switch -q --orphan pages
pu_other site/p.txt "page" "docs: page"
git -C "$TMP/pu-m" push -q "$TMP/pu-up.git" pages 2>/dev/null
git -C "$TMP/pu-m" switch -q --orphan tagged-root
pu_other site/t.txt "tagged" "docs: tagged root"
git -C "$TMP/pu-m" tag zz-root tagged-root
git -C "$TMP/pu-m" push -q "$TMP/pu-up.git" refs/tags/zz-root 2>/dev/null
git -C "$TMP/pu-m" switch -q main
PU="$TMP/pu"
git clone -q -o fork "$TMP/pu-fork.git" "$PU" 2>/dev/null
git -C "$PU" remote add upstream "$TMP/pu-up.git"
git -C "$PU" fetch -q upstream 2>/dev/null
priv_setup "$PU"
git -C "$PU" switch -q -c work upstream/main
pp_commit "$PU" src/mine.txt "my change" "feat: my change"
PU_URL="$TMP/pu-fork.git"
pu_run() { # pu_run <local ref> [remote ref]: push to the fork by name
    pp_run "$PU" "$PU_URL" "$(pp_line "$PU" "$1" "${2:-$1}")" fork
}
[ -n "$PU" ] && [ -d "$PU/.git" ] || { echo "test set-up: no contributor clone" >&2; exit 2; }
# 1. without the key: the main repository's commits are new for the fork
pu_run refs/heads/work
expect_status 1 "published remote: without the key the fork push is refused"
expect_out "[identity] commit $(git -C "$PU" rev-parse upstream/main)" "published remote: without the key the identity rule refuses foreign commits"
expect_out "refs/heads/work -> refs/heads/work: 4 new commit(s)" "published remote: without the key every main-repository commit is new"
expect_no_out "hint:" "published remote: no suggestion to exclude upstream"
expect_out "[private-term] commit $PU_UP2" "published remote: upstream term checked"
# 2. even a fetched remote cannot exempt upstream commits
git -C "$PU" config --add skadia.guard.publishedRemote upstream
pu_run refs/heads/work
pu_refused "fetched upstream"
git -C "$PU" config --unset-all skadia.guard.publishedRemote
# 3. the contributor's own commits are still checked
git -C "$PU" switch -q -c bad-path work
pp_commit "$PU" src/p.txt "see $HOME_PATH" "feat: path"
pu_run refs/heads/bad-path
expect_status 1 "published remote: own commit with a local path is refused"
expect_out "[local-path] commit $(git -C "$PU" rev-parse bad-path)" "published remote: own content finding"
expect_out "refs/heads/bad-path -> refs/heads/bad-path: 5 new commit(s)" "published remote: own and upstream commits counted"
expect_no_out "hint:" "published remote: no hint for own commits"
git -C "$PU" switch -q -c bad-id work
GIT_AUTHOR_EMAIL="$OTHER_MAIL" pp_commit "$PU" src/i.txt "other author" "feat: other author"
pu_run refs/heads/bad-id
expect_status 1 "published remote: own commit with a foreign author is refused"
expect_out "[identity] commit $(git -C "$PU" rev-parse bad-id): IDENTITY: author e-mail $OTHER_MAIL" "published remote: own identity finding"
# 4. both the contributor's and upstream's terms block
git -C "$PU" switch -q -c bad-term work
pp_commit "$PU" src/t.txt "about $PT_A" "feat: term"
pu_run refs/heads/bad-term
expect_status 1 "published remote: private term in an own commit is refused"
expect_out "[private-term] commit $(git -C "$PU" rev-parse bad-term)" "published remote: own private term found"
expect_out "[private-term] commit $PU_UP2" "published remote: upstream term still reported"
expect_count 2 "^  \[private-term\]" "published remote: both private terms"
# 5. other tracking refs, including nested ones, exclude nothing
git init -q --bare "$TMP/pu-side.git"
git -C "$PU" push -q "$TMP/pu-side.git" bad-term:refs/heads/x 2>/dev/null
git -C "$PU" remote add side "$TMP/pu-side.git"
git -C "$PU" fetch -q side 2>/dev/null
# git refuses a remote named below an existing one, so the nested tracking
# ref comes from a fetch by path.
git -C "$PU" fetch -q "$TMP/pu-side.git" '+refs/heads/*:refs/remotes/upstream/nest/*' 2>/dev/null
if [ "$(git -C "$PU" rev-parse refs/remotes/upstream/nest/x)" = "$(git -C "$PU" rev-parse bad-term)" ]; then ok; else bad "test set-up: nested tracking ref not fetched"; fi
pu_run refs/heads/bad-term
expect_status 1 "published remote: tracking refs of unlisted remotes exclude nothing"
expect_out "[private-term] commit $(git -C "$PU" rev-parse bad-term)" "published remote: commit on an unlisted remote still scanned"
expect_no_out "hint:" "published remote: no suggestion to exclude other remotes"
# Stale tracking refs for the target cannot be trusted either.
git -C "$PU" update-ref refs/remotes/fork/zz-stale bad-term
git -C "$PU" config --add skadia.guard.publishedRemote fork
pu_run refs/heads/bad-term
pu_refused "listed push target"
pp_run "$PU" "$PU_URL" "$(pp_line "$PU" refs/heads/bad-term refs/heads/bad-term)" "$PU_URL"
pu_refused "listed push target by URL"
git -C "$PU" update-ref -d refs/remotes/fork/zz-stale
git -C "$PU" config --unset-all skadia.guard.publishedRemote
# 6. a listed name that is no remote, and a remote never fetched
git -C "$PU" config --add skadia.guard.publishedRemote zz-none
pu_run refs/heads/work
pu_refused "unknown remote"
git -C "$PU" config --unset-all skadia.guard.publishedRemote
git -C "$PU" remote add later "$TMP/pu-up.git"
git -C "$PU" config --add skadia.guard.publishedRemote later
pu_run refs/heads/work
pu_refused "unfetched remote"
git -C "$PU" config --unset-all skadia.guard.publishedRemote
git -C "$PU" remote remove later
# 7. invalid values block
for v in "up/stream" "up stream" "-upstream" "" "up*" "a..b"; do
    git -C "$PU" config --add skadia.guard.publishedRemote upstream
    git -C "$PU" config --add skadia.guard.publishedRemote "$v"
    pu_run refs/heads/work
    pu_refused "multiple entries including '$v'"
    git -C "$PU" config --unset-all skadia.guard.publishedRemote
done
# 8. neither upstream branches nor tags establish known roots on the fork
git -C "$PU" config --add skadia.guard.publishedRemote upstream
git -C "$PU" fetch -q upstream 'refs/tags/*:refs/tags/*' 2>/dev/null
git -C "$PU" switch -q -c on-pages upstream/pages
pp_commit "$PU" site/mine.txt "my page" "docs: my page"
pu_run refs/heads/on-pages
pu_refused "upstream branch root"
git -C "$PU" config --unset-all skadia.guard.publishedRemote
pu_run refs/heads/on-pages
expect_status 1 "published remote: upstream branch root is unknown on fork"
expect_out "[history-root] commit $(git -C "$PU" rev-parse upstream/pages): HISTORY: root commit" "published remote: branch root finding"
git -C "$PU" switch -q -c on-tag zz-root
pp_commit "$PU" site/mine2.txt "my other page" "docs: my other page"
pu_run refs/heads/on-tag
expect_status 1 "published remote: root known only through a tag is refused"
expect_out "[history-root] commit $(git -C "$PU" rev-parse zz-root): HISTORY: root commit" "published remote: tag root finding"
git -C "$PU" switch -q work
# 10. tracking refs cannot exempt a long history from the cap
git -C "$PU" rev-parse upstream/main | awk '{ base = $1 }
    END { for (i = 1; i <= 3100; i++) {
            printf "commit refs/remotes/upstream/zz/r%d\nmark :%d\ncommitter Guard Test <dev@example.com> %d +0000\ndata <<EOM\nchore: published %d\nEOM\n", i, i, 1720000000 + i, i
            if (i == 1) printf "from %s\n", base; else printf "from :%d\n", i - 1
            printf "\n" } }' | git -C "$PU" fast-import --quiet
git -C "$PU" switch -q -c on-many refs/remotes/upstream/zz/r3100
pp_commit "$PU" src/many.txt "on top" "feat: on top of many"
git -C "$PU" config --add skadia.guard.publishedRemote upstream
pu_run refs/heads/on-many
pu_refused "3 100 tracking refs"
git -C "$PU" config --unset-all skadia.guard.publishedRemote
pu_run refs/heads/on-many
expect_status 1 "published remote: many tracking refs cannot bypass the cap"
expect_out "[commit-cap] push: COMMIT-CAP: 3104 new commits" "published remote: full history counted"
pp_tmp_empty "$PU" "published remote: no leftover work files"
# 9. strict mode: the key works the same
PUS="$TMP/pus"
git clone -q -o fork "$TMP/pu-fork.git" "$PUS" 2>/dev/null
git -C "$PUS" remote add upstream "$TMP/pu-up.git"
git -C "$PUS" fetch -q upstream 2>/dev/null
git -C "$PUS" switch -q -c work upstream/main
strict_setup "$PUS"
git -C "$PUS" config --add skadia.guard.publishedRemote upstream
pp_commit "$PUS" src/mine.txt "my change" "feat: my change"
pp_run "$PUS" "$PU_URL" "$(pp_line "$PUS" refs/heads/work refs/heads/work)" fork
pu_refused "strict mode with upstream"
git -C "$PUS" config --unset-all skadia.guard.publishedRemote
pp_run "$PUS" "$PU_URL" "$(pp_line "$PUS" refs/heads/work refs/heads/work)" fork
expect_status 1 "published remote, strict mode: upstream blocks"
expect_out "refs/heads/work -> refs/heads/work: 5 new commit(s)" "published remote, strict mode: all commits are new"
expect_out "[private-term] commit $PU_UP2" "published remote, strict mode: upstream term"
pp_commit "$PUS" src/t.txt "about $PT_A" "feat: term"
GIT_AUTHOR_EMAIL="$OTHER_MAIL" pp_commit "$PUS" src/i.txt "other author" "feat: other author"
pp_run "$PUS" "$PU_URL" "$(pp_line "$PUS" refs/heads/work refs/heads/work)" fork
expect_status 1 "published remote, strict mode: own findings still block"
expect_out "[private-term] commit $(git -C "$PUS" rev-parse work~1)" "published remote, strict mode: own private term"
expect_out "[identity] commit $(git -C "$PUS" rev-parse work): IDENTITY: author e-mail $OTHER_MAIL" "published remote, strict mode: own foreign author"
expect_out "[private-term] commit $PU_UP2" "published remote, strict mode: upstream term still reported"

# remote queries run under skadia.guard.remoteTimeout; a remote that does
# not answer blocks the push
printf '#!/bin/sh\nsleep 6\n' > "$TMP/hang-ssh"
chmod +x "$TMP/hang-ssh"
git -C "$PA" config skadia.guard.remoteTimeout 1
T0="$(date +%s)"
OUT="$(cd "$PA" && pp_line "$PA" refs/heads/feat refs/heads/feat \
    | env GIT_SSH_COMMAND="$TMP/hang-ssh" GIT_SSH_VARIANT=simple "$KIT/pre-push" origin "ssh://zz-host.invalid/zz.git" 2>&1)"
ST=$?
T1="$(date +%s)"
expect_status 2 "pre-push: remote without an answer"
expect_out "no answer from ssh://zz-host.invalid/zz.git within 1 seconds" "pre-push: time limit message"
if [ $((T1 - T0)) -lt 6 ]; then ok; else bad "pre-push: the time limit did not stop the remote query ($((T1 - T0)) s)"; fi
git -C "$PA" config skadia.guard.remoteTimeout zz
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/feat refs/heads/feat)"
expect_status 2 "pre-push: invalid remoteTimeout"
expect_out "invalid skadia.guard.remoteTimeout" "pre-push: invalid remoteTimeout message"
git -C "$PA" config --unset skadia.guard.remoteTimeout

# every skadia.guard.* setting comes from the repository's own config file:
# on the command line, in the environment or in a worktree config it is
# refused; in the global config it is ignored
for kv in "skadia.guard.allowedEmail=$OTHER_MAIL" "skadia.guard.allowedName=Zz Name" \
    "skadia.guard.forbiddenCommit=$(git -C "$PA" rev-parse main)" "skadia.guard.strict=false" \
    "skadia.guard.remoteTimeout=5"; do
    key="${kv%%=*}"; val="${kv#*=}"
    OUT="$(cd "$PA" && pp_line "$PA" refs/heads/feat refs/heads/feat \
        | env GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="$key" GIT_CONFIG_VALUE_0="$val" "$KIT/pre-push" origin "$URL_A" 2>&1)"
    ST=$?
    expect_status 2 "pre-push: $key in the environment is refused"
    expect_out "is set on the command line, in the environment or in a worktree config" "pre-push: $key override message"
    OUT="$(cd "$PA" && pp_line "$PA" refs/heads/feat refs/heads/feat \
        | env GIT_CONFIG_PARAMETERS="'$key'='$val'" "$KIT/pre-push" origin "$URL_A" 2>&1)"
    ST=$?
    expect_status 2 "pre-push: $key on the command line is refused"
    run_in "$PA" env GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="$key" GIT_CONFIG_VALUE_0="$val" \
        "$KIT/guard-scan" --profile commit-message --text-file "$TMP/gl.text"
    expect_status 2 "engine: $key in the environment is refused"
done
git -C "$PA" config extensions.worktreeConfig true
git -C "$PA" config --worktree skadia.guard.allowedName "Zz Name"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/feat refs/heads/feat)"
expect_status 2 "pre-push: allowedName in a worktree config is refused"
git -C "$PA" config --worktree --unset skadia.guard.allowedName
git -C "$PA" config --unset extensions.worktreeConfig
cp "$GIT_CONFIG_GLOBAL" "$TMP/gitconfig-forbidden"
printf '[skadia "guard"]\n    forbiddenCommit = %s\n' "$(git -C "$PA" rev-parse main)" >> "$TMP/gitconfig-forbidden"
OUT="$(cd "$PA" && pp_line "$PA" refs/heads/feat refs/heads/feat \
    | env GIT_CONFIG_GLOBAL="$TMP/gitconfig-forbidden" "$KIT/pre-push" origin "$URL_A" 2>&1)"
ST=$?
expect_status 0 "pre-push: a setting in the global config is ignored"
pp_run "$PA" "$URL_A" "$(pp_line "$PA" refs/heads/feat refs/heads/feat)"
expect_status 0 "pre-push: control run after the override cases"

# strict mode: a missing piece blocks; override honoured; missing engine
PS="$TMP/ps"
pp_new ps
strict_setup "$PS"
git -C "$PS" switch -q -c feat
pp_commit "$PS" src/a.txt "clean" "feat: add a"
pp_run "$PS" "$TMP/ps.git" "$(pp_line "$PS" refs/heads/feat refs/heads/feat)"
expect_status 0 "pre-push: strict mode with every piece"
mv "$PS/.git/skadia-guard/private/zones.tsv" "$TMP/ps-zones"
seal_lists "$PS"
pp_run "$PS" "$TMP/ps.git" "$(pp_line "$PS" refs/heads/feat refs/heads/feat)"
expect_status 2 "pre-push: strict mode with a missing zone file"
pp_run "$PS" "$TMP/no-such-remote.git" "$(pp_line "$PS" refs/heads/feat refs/heads/feat)"
expect_out "strict mode: zones.tsv is missing" "pre-push: strict pieces are checked before the remote query"
mv "$TMP/ps-zones" "$PS/.git/skadia-guard/private/zones.tsv"
seal_lists "$PS"
if ! PATH="$NOGL_PATH" command -v gitleaks >/dev/null 2>&1; then
    OUT="$(cd "$PS" && pp_line "$PS" refs/heads/feat refs/heads/feat | PATH="$NOGL_PATH" "$KIT/pre-push" origin "$TMP/ps.git" 2>&1)"
    ST=$?
    expect_status 2 "pre-push: strict mode without gitleaks"
fi
mk_commits "$PS" big 501
OUT="$(cd "$PS" && pp_line "$PS" refs/heads/big refs/heads/big | SKADIA_GUARD_ALLOW_LARGE_PUSH=1 "$KIT/pre-push" origin "$TMP/ps.git" 2>&1)"
ST=$?
expect_status 0 "pre-push: strict mode honours the large-push override"
OUT="$(cd "$PS" && pp_line "$PS" refs/heads/feat refs/heads/feat | "$NOENG/pre-push" origin "$TMP/ps.git" 2>&1)"
ST=$?
expect_status 2 "missing engine: pre-push"
expect_out "scan engine not found" "missing engine: pre-push message"

# the hook as the installed stub runs it: a real `git push` through the stubs
# of scripts/dev/install-guard.sh with the kit at a pinned ref
PI="$TMP/pi"
pp_new pi
git -C "$PI" switch -q --orphan kit
mkdir -p "$PI/.githooks"
cp -p "$KIT"/* "$PI/.githooks/"
git -C "$PI" add .githooks
git -C "$PI" commit -q --no-verify -m kit
git -C "$PI" switch -q main 2>/dev/null
strict_setup "$PI"
# the remote holds the committed configuration, as in a real clone
git -C "$PI" push -q origin main 2>/dev/null
mkdir -p "$TMP/hh"
if HOME="$TMP/hh" XDG_CONFIG_HOME="$TMP/hh/.config" bash "$REPO_ROOT/scripts/dev/install-guard.sh" \
    --repo "$PI" --kit-ref refs/heads/kit --email dev@example.com > "$TMP/install.out" 2>&1; then
    ok
else
    bad "install-guard.sh in a scratch repository"; OUT="$(cat "$TMP/install.out")"; show
fi
git -C "$PI" switch -q -c feat 2>/dev/null
pp_commit "$PI" src/a.txt "clean" "feat: add a"
run_in "$PI" git push -q origin feat
expect_status 0 "installed stub: clean push"
if [ "$(git -C "$TMP/pi.git" rev-parse -q --verify refs/heads/feat)" = "$(git -C "$PI" rev-parse feat)" ]; then
    ok
else
    bad "installed stub: clean push did not arrive"
fi
expect_out "pre-push: refs/heads/feat -> refs/heads/feat: 1 new commit(s), 0 finding(s)" "installed stub: kit pre-push ran"
pp_commit "$PI" src/b.txt "about $PT_A" "feat: add b"
run_in "$PI" git push -q origin feat
if [ "$ST" -ne 0 ]; then ok; else bad "installed stub: push with a finding was not stopped"; fi
expect_out "[private-term] commit $(git -C "$PI" rev-parse feat)" "installed stub: finding shown"
if [ "$(git -C "$TMP/pi.git" rev-parse refs/heads/feat)" = "$(git -C "$PI" rev-parse feat~1)" ]; then
    ok
else
    bad "installed stub: blocked push reached the remote"
fi
run_in "$PI" git push -q "$TMP/pi.git" feat:refs/heads/by-url
if [ "$ST" -ne 0 ]; then ok; else bad "installed stub: push by URL with a finding was not stopped"; fi
pp_tmp_empty "$PI" "installed stub: no leftover work files"

# ===========================================================================
# 11. Text gate in front of the hosting platform's client (gh-guard) and the
#     public-body profile of the engine
# ===========================================================================
unset GH_REPO GH_HOST
GL_SAFE_PATH="$PATH"

# --- engine: public-body profile -------------------------------------------
PBD="$TMP/pbody"
new_repo "$PBD"
priv_setup "$PBD"
{
    printf 'b1\000\000\000Text about the next %s with %s\n\000' "$WF_WORD" "$AGENT_A"
    printf 'b2\000\000\000clean\nsee %s and %s\n\000' "$HOME_PATH" "$MAIL"
    printf 'b3\000\000\000near %s\n\000' "$COORD"
    printf 'b4\000\000\000look in %s/notes\n\000' "$PRIV"
    printf 'b5\000\000\000about %s\n\000' "$PT_A"
    printf 'b6\000\000\000the %s.%s file\n\000' "track" "$E_GPX"
} > "$TMP/pb.rec"
tsv_in "$PBD" "$KIT/guard-scan" --format tsv --profile public-body --records "$TMP/pb.rec"
expect_status 1 "public-body: privacy rules block"
expect_out "workflow-wording${TAB}warning${TAB}b1${TAB}" "public-body: workflow term is a warning"
expect_out "agent-model${TAB}warning${TAB}b1${TAB}" "public-body: agent name is a warning"
expect_out "local-path${TAB}privacy${TAB}b2${TAB}local/private detail: 2:" "public-body: local path"
expect_out "email${TAB}privacy${TAB}b2${TAB}e-mail address: 2:" "public-body: foreign e-mail"
expect_out "coordinate${TAB}privacy${TAB}b3${TAB}" "public-body: coordinate"
expect_out "local-only-path${TAB}privacy${TAB}b4${TAB}" "public-body: private directory"
expect_out "private-term${TAB}privacy${TAB}b5${TAB}" "public-body: private term"
expect_out "sensitive-filename${TAB}privacy${TAB}b6${TAB}" "public-body: sensitive file name"
printf 'w1\000\000\000Text about the next %s and %s %s\n\000' "$WF_WORD" "#zzlabel" "$AGENT_B" > "$TMP/pb-warn.rec"
run_in "$PBD" "$KIT/guard-scan" --profile public-body --records "$TMP/pb-warn.rec"
expect_status 0 "public-body: wording alone does not block"
expect_out "warning(s), not blocking" "public-body: warnings are printed"
tsv_in "$PBD" "$KIT/guard-scan" --format tsv --profile public-body --records "$TMP/pb-warn.rec"
expect_status 0 "public-body tsv: wording alone does not block"
expect_out "tag${TAB}warning${TAB}w1${TAB}" "public-body: tag is a warning"
tsv_in "$PBD" "$KIT/guard-scan" --format tsv --profile commit-message --records "$TMP/pb-warn.rec"
expect_status 1 "commit-message: the same wording blocks"
# gitleaks over the texts: one file per record, report mapped back
printf 'generic-api-key\t"%s/2"\t3\n' "zz/dir" > "$TMP/gl-text.report"
printf 'g1\000\000\000clean\n\000g2\000\000\000a\nb\nzz-token-line\n\000' > "$TMP/gl.rec"
OUT="$(cd "$PBD" && PATH="$TMP/glstub:$GL_SAFE_PATH" GL_STUB_REPORT="$TMP/gl-text.report" GL_STUB_EXIT=99 \
    GL_STUB_LOG="$TMP/gl-text.log" "$KIT/guard-scan" --format tsv --profile public-body --records "$TMP/gl.rec" 2>&1)"
ST=$?
expect_status 1 "public-body: gitleaks finding blocks"
expect_out "gitleaks:generic-api-key${TAB}secret${TAB}g2${TAB}SECRET (gitleaks generic-api-key): line 3" "public-body: gitleaks finding mapped to its record"
if command grep -q -- "dir --no-banner" "$TMP/gl-text.log"; then ok; else bad "public-body: gitleaks dir mode not used"; fi
if command grep -Eq '^dir .* --ignore-gitleaks-allow ' "$TMP/gl-text.log"; then ok; else bad "public-body: inline allowances enabled"; fi
OUT="$(cd "$PBD" && PATH="$TMP/glstub:$GL_SAFE_PATH" GL_STUB_EXIT=5 "$KIT/guard-scan" --format tsv --profile public-body --records "$TMP/gl.rec" 2>&1)"
ST=$?
expect_status 2 "public-body: gitleaks error is an engine error"
OUT="$(cd "$PBD" && PATH="$TMP/glstub:$GL_SAFE_PATH" GL_STUB_EXIT=99 "$KIT/guard-scan" --format tsv --profile public-body --records "$TMP/gl.rec" 2>&1)"
ST=$?
expect_status 2 "public-body: gitleaks leak without report is an engine error"

# --- gate set-up ------------------------------------------------------------
# A stand-in for the real client: records its arguments (NUL-separated),
# standard input byte for byte, and the path and content of every file in
# the gate's work directory that an argument names.
mkdir -p "$TMP/fakegh"
cat > "$TMP/fakegh/gh" <<'EOF'
#!/bin/sh
: > "$FAKE_GH_LOG.args"
: > "$FAKE_GH_LOG.files"
for a in "$@"; do
    printf '%s\000' "$a" >> "$FAKE_GH_LOG.args"
    case $a in
        */skadia-guard/tmp/gh.*) p="/${a#*/}"; { printf '%s\n' "$p"; cat "$p"; } >> "$FAKE_GH_LOG.files" 2>&1 ;;
    esac
done
if [ -t 0 ]; then printf 'TTY' > "$FAKE_GH_LOG.stdin"; else cat > "$FAKE_GH_LOG.stdin"; fi
printf '%s' "${GH_PROMPT_DISABLED-unset}" > "$FAKE_GH_LOG.prompt"
echo "fake client output"
exit "${FAKE_GH_EXIT:-0}"
EOF
chmod +x "$TMP/fakegh/gh"
FAKE_GH="$TMP/fakegh/gh"
export FAKE_GH_LOG="$TMP/fakegh.log"
GH_SLUG="zz-owner/zz-gated"
GR="$TMP/gr"
new_repo "$GR"
git -C "$GR" remote add origin "git@example.invalid:$GH_SLUG.git"
priv_setup "$GR"
# gh_resolver <repo> [kit]: the resolver names the kit under test.
gh_resolver() {
    mkdir -p "$1/.git/skadia-guard/bin"
    printf '#!/bin/sh\necho %s\n' "${2:-$KIT}" > "$1/.git/skadia-guard/bin/kit-resolve"
    chmod +x "$1/.git/skadia-guard/bin/kit-resolve"
}
gh_resolver "$GR"
REG="$TMP/gh-registry"
printf '# registered repositories\n\n%s\t%s\n' "$GH_SLUG" "$GR" > "$REG"
GU="$TMP/gu"
new_repo "$GU"
printf 'clean text\n' > "$TMP/in.empty"
: > "$TMP/in.none"

# gg <dir> <stdin file> <arguments...>: the gate as the launcher runs it.
gg() {
    local dir="$1" in="$2"
    shift 2
    rm -f "$FAKE_GH_LOG.args" "$FAKE_GH_LOG.stdin"
    OUT="$(cd "$dir" && timeout 60 "$KIT/gh-guard" --real-gh "$FAKE_GH" --registry "$REG" -- "$@" < "$in" 2>&1)"
    ST=$?
}
called() { if [ -f "$FAKE_GH_LOG.args" ]; then ok; else bad "$1: the real binary was not started"; show; fi; }
not_called() { if [ -f "$FAKE_GH_LOG.args" ]; then bad "$1: the real binary was started"; show; else ok; fi; }
same_args() { # <description> <arguments...>
    local d="$1"
    shift
    printf '%s\000' "$@" > "$TMP/fakegh.want"
    if cmp -s "$TMP/fakegh.want" "$FAKE_GH_LOG.args"; then ok; else bad "$d: arguments changed on the way"; fi
}
same_stdin() { # <description> <file>
    if cmp -s "$2" "$FAKE_GH_LOG.stdin"; then ok; else bad "$1: standard input changed on the way"; fi
}
passes() { expect_status 0 "$1"; called "$1"; }
blocks() {
    expect_status 1 "$1"
    not_called "$1"
    expect_out "finding(s) in the text for" "$1: scanner"
    expect_out "nothing was sent" "$1: message"
    expect_out "[${2:-private-term}] ${3-}" "$1: rule and source"
}
refuses() {
    expect_status 1 "$1"
    not_called "$1"
    expect_out "nothing was sent" "$1: refusal"
    expect_out "real binary by its full path" "$1: message"
}

# --- pass-through -----------------------------------------------------------
gg "$GR" "$TMP/in.none" pr list --search "$PT_A"
passes "gate: read-only command passes untouched"
same_args "gate: read-only, arguments" pr list --search "$PT_A"
gg "$GR" "$TMP/in.none" pr -R "$GH_SLUG" view 3 --comments
passes "gate: read-only command after --repo"
gg "$GR" "$TMP/in.none" issue view 3 --web
passes "gate: read-only view with --web"
gg "$GR" "$TMP/in.none" search issues "$PT_A"
passes "gate: search passes"
gg "$GR" "$TMP/in.none" auth status
passes "gate: auth passes"
gg "$GR" "$TMP/in.none" --version
passes "gate: version"
gg "$GR" "$TMP/in.none" pr create --help
passes "gate: help of a text command"
gg "$GR" "$TMP/in.none" pr create --help=false -t "x" -b "$PT_A"
blocks "gate: --help=false is no help call"
gg "$GR" "$TMP/in.none" pr create -t x -b "$PT_A" --help
expect_status 1 "gate: --help after options is not taken for a help call"
gg "$GR" "$TMP/in.none" pr comment 1 --body "plain words"
passes "gate: clean comment passes"
same_args "gate: clean comment, arguments" pr comment 1 --body "plain words"
expect_out "fake client output" "gate: output of the real binary passes"
FAKE_GH_EXIT=7 gg "$GR" "$TMP/in.none" pr comment 1 --body "plain words"
expect_status 7 "gate: exit status of the real binary passes"
pp_tmp_empty "$GR" "gate: no leftover work files after a pass"

# --- repositories that are not registered -----------------------------------
gg "$GU" "$TMP/in.none" pr comment 1 --body "about $PT_A at $HOME_PATH"
blocks "gate: another repository, listed term blocked"
expect_out "in the text for $GH_SLUG;" "gate: the policy is named with the findings"
gg "$GU" "$TMP/in.none" issue comment 1 -R zz-other/zz-repo --body "see $COORD"
blocks "gate: another repository named by --repo, coordinate blocked" coordinate
gg "$GU" "$TMP/in.none" label create "$PT_A"
refuses "gate: label creation outside a registered repository"
gg "$GU" "$TMP/in.none" pr comment 1 --body "plain words"
passes "gate: another repository, clean text"
same_args "gate: another repository, arguments" pr comment 1 --body "plain words"
if [ "$(cat "$FAKE_GH_LOG.prompt")" = 1 ]; then ok; else bad "gate: another repository, prompts switched off"; fi
pp_tmp_empty "$GR" "gate: another repository, no leftover work files"
gg "$GU" "$TMP/in.none" pr list --search "$PT_A"
passes "gate: another repository, read-only command untouched"
if [ "$(cat "$FAKE_GH_LOG.prompt")" = unset ]; then ok; else bad "gate: another repository, read-only command runs as typed"; fi
gg "$GU" "$TMP/in.none" repo edit zz-other/zz-repo --visibility public
refuses "gate: visibility change outside a registered repository"
gg "$GU" "$TMP/in.none" repo create zz-new --public
refuses "gate: repo create outside a registered repository"
gg "$GU" "$TMP/in.none" project edit 1 --owner zz-other --visibility PUBLIC
refuses "gate: project visibility outside a registered repository"
gg "$GU" "$TMP/in.none" codespace ports visibility 80:public -c zz-space
refuses "gate: port visibility outside a registered repository"
gg "$GU" "$TMP/in.none" repo create "zz-$PT_A" --public
refuses "gate: repo create with private text"
gg "$GU" "$TMP/in.none" pr create -t "only a title"
refuses "gate: another repository, prompt for the text refused"
expect_out "refused for $GH_SLUG" "gate: the policy is named in the refusal"
gg "$GU" "$TMP/in.none" issue comment 1 --editor
refuses "gate: another repository, editor refused"
gg "$GU" "$TMP/in.none" pr comment 1 --body-file ../zz-no-such-file.md
refuses "gate: another repository, missing body file refused"
gg "$GU" "$TMP/in.none" pr zz-unknown 1
refuses "gate: another repository, unknown subcommand refused"
gg "$GU" "$TMP/in.none" extension exec zz-extension
refuses "gate: another repository, extension exec refused"
gg "$GU" "$TMP/in.none" api -X PATCH repos/zz-other/zz-repo -f visibility=public
refuses "gate: api visibility change refused anywhere (it can address a repository by id)"

# --- ways a repository is named ---------------------------------------------
gg "$GR" "$TMP/in.none" pr comment 1 --body "about $PT_A"
blocks "gate: current directory is the registered checkout"
git -C "$GR" worktree add -q "$TMP/gr-wt" -b wt 2>/dev/null
gg "$TMP/gr-wt" "$TMP/in.none" pr comment 1 --body "about $PT_A"
blocks "gate: current directory is a worktree of it"
mkdir -p "$GR/sub/dir"
gg "$GR/sub/dir" "$TMP/in.none" pr comment 1 --body "about $PT_A"
blocks "gate: current directory is below the checkout"
GC="$TMP/gclone"
new_repo "$GC"
git -C "$GC" remote add upstream "git@example.invalid:$GH_SLUG.git"
gg "$GC" "$TMP/in.none" pr comment 1 --body "about $PT_A"
blocks "gate: another clone whose remote names it"
OUT="$(cd "$GU" && rm -f "$FAKE_GH_LOG.args" && GH_REPO="$GH_SLUG" "$KIT/gh-guard" --real-gh "$FAKE_GH" --registry "$REG" -- pr comment 1 --body "about $PT_A" < /dev/null 2>&1)"
ST=$?
blocks "gate: GH_REPO names it"
OUT="$(cd "$GU" && rm -f "$FAKE_GH_LOG.args" && GH_REPO="example.invalid/${GH_SLUG^^}" "$KIT/gh-guard" --real-gh "$FAKE_GH" --registry "$REG" -- pr comment 1 --body "about $PT_A" < /dev/null 2>&1)"
ST=$?
blocks "gate: GH_REPO with host and other case"
for form in "-R|$GH_SLUG" "--repo|$GH_SLUG" "--repo=$GH_SLUG|" "-R$GH_SLUG|"; do
    f1="${form%%|*}"; f2="${form#*|}"
    if [ -n "$f2" ]; then
        gg "$GU" "$TMP/in.none" pr comment 1 "$f1" "$f2" --body "about $PT_A"
    else
        gg "$GU" "$TMP/in.none" pr comment 1 "$f1" --body "about $PT_A"
    fi
    blocks "gate: named by $f1"
done
gg "$GU" "$TMP/in.none" pr comment "https://example.invalid/$GH_SLUG/pull/4" --body "about $PT_A"
blocks "gate: named by a URL argument"
gg "$GU" "$TMP/in.none" pr comment 1 --body "about $PT_A" "git@example.invalid:$GH_SLUG.git"
blocks "gate: named by an SSH URL argument"
# No repository can change visibility through the gate.
gg "$GU" "$TMP/in.none" repo edit "${GH_SLUG}2" --visibility public
refuses "gate: visibility of a longer name"
gg "$GU" "$TMP/in.none" repo edit "zz-other/zz-gated" --visibility public
refuses "gate: visibility for another owner"
gg "$GU" "$TMP/in.none" repo edit "$GH_SLUG" --visibility public
refuses "gate: visibility of a registered name"
for cmd in api release gist; do
    case "$cmd" in
        api) gg "$GU" "$TMP/in.none" api -X POST repos/zz-x/zz-y/issues -f "body=about $PT_A" ;;
        release) gg "$GU" "$TMP/in.none" release edit v1 --notes "about $PT_A" ;;
        gist) gg "$GU" "$TMP/in.none" gist rename zzid a.txt "about $PT_A" ;;
    esac
    refuses "gate: $cmd outside the supported commands and routes"
done
printf '%s\t%s\n' "zz-owner/zz-gone" "$TMP/no-such-checkout" > "$TMP/gh-registry-stale"
OUT="$(cd "$GU" && rm -f "$FAKE_GH_LOG.args" && "$KIT/gh-guard" --real-gh "$FAKE_GH" --registry "$TMP/gh-registry-stale" -- api -X POST repos/a/b -f x=y < /dev/null 2>&1)"
ST=$?
expect_status 2 "gate: only stale registry entries: fails closed"
not_called "gate: stale registry"
# gr <registry> <dir> <arguments...>: the gate with another registry.
gr() {
    local reg="$1" dir="$2"
    shift 2
    rm -f "$FAKE_GH_LOG.args"
    OUT="$(cd "$dir" && "$KIT/gh-guard" --real-gh "$FAKE_GH" --registry "$reg" -- "$@" < /dev/null 2>&1)"
    ST=$?
}
gr "$TMP/gh-registry-stale" "$GU" pr comment 1 --body "plain words"
expect_status 2 "gate: another repository, only stale registry entries: fails closed"
not_called "gate: another repository, stale registry"
REG_MARK_LINE="# skadia-guard-registry: no repository registered"
: > "$TMP/gh-registry-empty"
gr "$TMP/gh-registry-empty" "$GU" pr comment 1 --body "plain words"
refuses "gate: empty registry without the uninstall marker refuses writes"
expect_out "registry $TMP/gh-registry-empty is empty" "gate: empty registry named"
gr "$TMP/gh-registry-empty" "$GU" pr view 1
passes "gate: empty registry without the marker passes read-only commands"
gr "$TMP/no-such-registry" "$GU" issue comment 1 --body "plain words"
refuses "gate: missing registry refuses writes"
expect_out "is missing" "gate: missing registry named"
gr "$TMP/no-such-registry" "$GU" issue list
passes "gate: missing registry passes read-only commands"
gr "$TMP/no-such-registry" "$GU" --version
passes "gate: missing registry passes version"
mkdir -p "$TMP/gh-registry-dir"
gr "$TMP/gh-registry-dir" "$GU" pr comment 1 --body "plain words"
refuses "gate: unreadable registry refuses writes"
printf '%s\n' "$REG_MARK_LINE" > "$TMP/gh-registry-marked"
# The uninstall removes the kit resolver too.
mv "$GR/.git/skadia-guard/bin/kit-resolve" "$GR/.git/skadia-guard/bin/kit-resolve.off"
gr "$TMP/gh-registry-marked" "$GR" pr comment 1 --body "about $PT_A"
passes "gate: registry emptied by an uninstall passes everything"
mv "$GR/.git/skadia-guard/bin/kit-resolve.off" "$GR/.git/skadia-guard/bin/kit-resolve"
gr "$TMP/gh-registry-marked" "$GU" api -X POST repos/zz-x/zz-y/issues -f "body=about $PT_A"
passes "gate: registry emptied by an uninstall passes api"
# A repository whose git directory holds the kit resolver is protected even
# when no registry lists it.
GSP="$TMP/gsp"
new_repo "$GSP"
priv_setup "$GSP"
mkdir -p "$GSP/.git/skadia-guard/bin"
printf '#!/bin/sh\necho %s\n' "$KIT" > "$GSP/.git/skadia-guard/bin/kit-resolve"
chmod +x "$GSP/.git/skadia-guard/bin/kit-resolve"
git -C "$GSP" remote add origin "git@example.invalid:zz-owner/zz-self.git"
gr "$TMP/gh-registry-marked" "$GSP" pr comment 1 --body "about $PT_A"
blocks "gate: protected repository missing from an emptied registry"
expect_out "zz-owner/zz-self" "gate: protected repository named by its origin"
gg "$GSP" "$TMP/in.none" pr comment 1 --body "about $PT_A"
blocks "gate: protected repository missing from a registry with entries"
gg "$GSP" "$TMP/in.none" pr comment 1 --body "plain words"
passes "gate: protected repository, clean text"
# A second registration stops all checked calls before either resolver runs.
two_policies() {
    refuses "$1"
    expect_out "more than one repository is registered" "$1"
}
GY="$TMP/gy"
new_repo "$GY"
priv_setup "$GY"
git -C "$GY" remote add origin "git@example.invalid:zz-owner/zz-y.git"
mkdir -p "$GY/.git/skadia-guard/bin"
printf '#!/bin/sh\ntouch "$FAKE_GH_LOG.resolve"\nexit 1\n' > "$GY/.git/skadia-guard/bin/kit-resolve"
chmod +x "$GY/.git/skadia-guard/bin/kit-resolve"
printf '%s\t%s\n%s\t%s\n' "$GH_SLUG" "$GR" "zz-owner/zz-y" "$GY" > "$TMP/gh-registry-two"
for body in "about $PT_A" "plain words"; do
    gr "$TMP/gh-registry-two" "$GR" pr comment 1 -R zz-owner/zz-y --body "$body"
    two_policies "gate: two registrations, named repository"
done
gr "$TMP/gh-registry-two" "$GR" pr comment 1 --body "plain words"
two_policies "gate: two registrations, unnamed repository"
gr "$TMP/gh-registry-two" "$GY" pr view 1
passes "gate: two registrations, read-only"
same_args "gate: two registrations, read-only" pr view 1
if [ ! -e "$FAKE_GH_LOG.resolve" ]; then ok; else bad "gate: invoked the second resolver"; fi
printf '%s\t%s\n' "zz-owner/zz-y" "$GY" > "$TMP/gh-registry-y"
gr "$TMP/gh-registry-y" "$GR" pr comment 1 --body "plain words"
expect_status 2 "gate: sole repository's kit cannot be resolved"
not_called "gate: sole repository's kit cannot be resolved"
expect_out "zz-owner/zz-y" "gate: failed resolver's repository"
if [ -e "$FAKE_GH_LOG.resolve" ]; then ok; else bad "gate: did not invoke the sole resolver"; fi

# --- refused forms ------------------------------------------------------------
gg "$GR" "$TMP/in.none" pr create -t x -b y --web
refuses "gate: --web"
gg "$GR" "$TMP/in.none" pr create -t x -b y -w
refuses "gate: -w"
gg "$GR" "$TMP/in.none" pr create -t x -dw
refuses "gate: -w in a group of switches"
gg "$GR" "$TMP/in.none" issue comment 1 --editor
refuses "gate: --editor"
gg "$GR" "$TMP/in.none" issue comment 1 -e -b x
refuses "gate: -e"
gg "$GR" "$TMP/in.none" codespace create --web
refuses "gate: --web on a command without an option table"
gg "$GR" "$TMP/in.none" label edit zz-label --editor
refuses "gate: --editor on a command without an option table"
gg "$GR" "$TMP/in.none" label create zz-label --recover=zz.json
refuses "gate: --recover on a command without an option table"
gg "$GR" "$TMP/in.none" issue create --recover zz.json
refuses "gate: --recover"
gg "$GR" "$TMP/in.none" pr comment 1 --body "plain words" --attach zz-attachment
refuses "gate: --attach"
expect_out "--attach uploads" "gate: --attach named"
gg "$GR" "$TMP/in.none" issue create -t x -b y --attach=zz-attachment
refuses "gate: --attach= form"
expect_out "--attach uploads" "gate: --attach= form named"
gg "$GR" "$TMP/in.none" label create zz-label --attach zz-attachment
refuses "gate: --attach on a command without an option table"
expect_out "'label create' is not supported" "gate: --attach on a command without an option table named"
gg "$GR" "$TMP/in.none" issue artifact create 1 zz-attachment
refuses "gate: command of a group"
expect_out "'issue artifact create' is not supported" "gate: command of a group named"
for c in "pr comment" "issue comment"; do
    read -ra w <<< "$c"
    gg "$GR" "$TMP/in.none" "${w[@]}" 1 --delete-last --yes
    refuses "gate: $c --delete-last"
    expect_out "--delete-last deletes a comment" "gate: $c --delete-last named"
done
gg "$GR" "$TMP/in.none" issue artifact zz-unknown
refuses "gate: unknown command of a group"
expect_out "'issue artifact zz-unknown' is not a subcommand" "gate: unknown command of a group named"
gg "$GR" "$TMP/in.none" pr create -t "only a title"
refuses "gate: pr create without body"
gg "$GR" "$TMP/in.none" pr create --fill -t x -b y
refuses "gate: pr create --fill"
gg "$GR" "$TMP/in.none" issue create -b "only a body"
refuses "gate: issue create without title"
gg "$GR" "$TMP/in.none" pr comment 1
refuses "gate: comment without body"
gg "$GR" "$TMP/in.none" pr review 1
refuses "gate: review without action"
gg "$GR" "$TMP/in.none" pr review 1 -c
refuses "gate: review comment without body"
gg "$GR" "$TMP/in.none" pr review 1 -a
refuses "gate: approval without body"
gg "$GR" "$TMP/in.none" pr merge 1
refuses "gate: merge without method"
gg "$GR" "$TMP/in.none" pr edit 1 -R "$GH_SLUG"
refuses "gate: edit without option"
gg "$GR" "$TMP/in.none" issue edit 1 --help=false
refuses "gate: edit with only --help=false"
gg "$GR" "$TMP/in.none" repo edit
refuses "gate: repo edit without option"
gg "$GR" "$TMP/in.none" repo edit "$GH_SLUG"
refuses "gate: repo edit with only the repository"
gg "$GR" "$TMP/in.none" repo edit -d "plain words"
refuses "gate: repo edit with a description"
gg "$GR" "$TMP/in.none" repo edit -d "about $PT_A"
refuses "gate: repo edit with private text"
gg "$GR" "$TMP/in.none" repo rename
refuses "gate: repo rename without the new name"
gg "$GR" "$TMP/in.none" repo rename -R "$GH_SLUG" --yes
refuses "gate: repo rename with options but without the new name"
gg "$GR" "$TMP/in.none" repo rename zz-renamed --yes
refuses "gate: repo rename with the new name"
gg "$GR" "$TMP/in.none" repo rename "zz-$PT_A"
refuses "gate: repo rename with private text"
gg "$GR" "$TMP/in.none" release create v1 --notes x zz-asset.bin
refuses "gate: release asset upload on create"
expect_out "release assets" "gate: release asset upload named"
gg "$GR" "$TMP/in.none" release create v1
refuses "gate: release without notes"
gg "$GR" "$TMP/in.none" release create --notes x
refuses "gate: release without tag"
gg "$GR" "$TMP/in.none" release upload v1 zz-asset.bin
refuses "gate: release upload"
gg "$GR" "$TMP/in.none" gist create zz.txt
refuses "gate: gist create"
gg "$GR" "$TMP/in.none" gist edit zzid
refuses "gate: gist edit"
gg "$GR" "$TMP/in.none" repo create zz-new --private
refuses "gate: repo create"
gg "$GR" "$TMP/in.none" repo edit --visibility public
refuses "gate: repo visibility"
gg "$GR" "$TMP/in.none" project edit 1 --visibility=PUBLIC
refuses "gate: project visibility"
gg "$GR" "$TMP/in.none" codespace ports visibility 80:public
refuses "gate: codespace port visibility"
gg "$GR" "$TMP/in.none" co 5
refuses "gate: alias"
gg "$GU" "$TMP/in.none" co 5
refuses "gate: alias outside a registered repository"
gg "$GR" "$TMP/in.none" zz-extension run
refuses "gate: extension"
gg "$GR" "$TMP/in.none" co --help
refuses "gate: alias with a trailing --help is no help call"
gg "$GU" "$TMP/in.none" zz-extension run --help
refuses "gate: extension with a trailing --help is no help call"
gg "$GR" "$TMP/in.none" extension exec zz-extension
refuses "gate: extension exec"
gg "$GR" "$TMP/in.none" pr create -t x -b y --zz-unknown
refuses "gate: unknown option"
# Aliases of the client count as the commands they stand for.
gg "$GR" "$TMP/in.none" pr new -t "only a title"
refuses "gate: alias pr new without body"
gg "$GR" "$TMP/in.none" pr -R "$GH_SLUG" new --fill -t x -b y
refuses "gate: alias pr new with --fill after --repo"
gg "$GR" "$TMP/in.none" issue new -b "only a body"
refuses "gate: alias issue new without title"
gg "$GR" "$TMP/in.none" repo new zz-new --private
refuses "gate: alias repo new"
gg "$GU" "$TMP/in.none" gist new zz.txt
refuses "gate: alias gist new"
gg "$GR" "$TMP/in.none" release new v1 --notes x zz-asset.bin
refuses "gate: alias release new with an asset"
gg "$GR" "$TMP/in.none" ext exec zz-extension
refuses "gate: alias of a top-level command"
gg "$GR" "$TMP/in.none" pr ls --search "$PT_A"
passes "gate: alias of a read-only command passes untouched"
same_args "gate: alias of a read-only command, arguments" pr ls --search "$PT_A"
gg "$GR" "$TMP/in.none" secret remove ZZ_TOKEN
refuses "gate: alias secret remove"
gg "$GR" "$TMP/in.none" variable remove "ZZ_$PT_A"
refuses "gate: alias variable remove"
gg "$GR" "$TMP/in.none" cs create -R "$GH_SLUG" --display-name "$PT_A"
refuses "gate: top-level alias cs create"
# Subcommands the tables do not list are refused.
gg "$GR" "$TMP/in.none" pr zz-unknown 1 --body "plain words"
refuses "gate: unknown subcommand"
expect_out "'pr zz-unknown' is not a subcommand the gate knows" "gate: unknown subcommand named"
gg "$GR" "$TMP/in.none" repo zz-hidden
refuses "gate: unknown subcommand without arguments"
gg "$GR" "$TMP/in.none" issue -R "$GH_SLUG"
refuses "gate: command without its subcommand"
gg "$GR" "$TMP/in.none" issue
passes "gate: command alone prints its help"
# Every command of the installed client is classified, and every alias its
# help names stands for that command. Help output only, no network. The
# table describes one client version, so only that version is compared.
gh_class() { # <words...>: the gate's "<command><TAB><class>"
    "$KIT/gh-guard" --classify -- "$@" 2>&1
}
GH_TABLE_VERSION="$(sed -n 's/^GH_TABLE_VERSION="\([0-9.]*\)"$/\1/p' "$KIT/gh-guard")"
if [ -n "$GH_TABLE_VERSION" ]; then ok; else bad "gate table: the client version of the table is not named"; fi
GH_INSTALLED=""
gh_ver=""
IFS=: read -ra gh_dirs <<< "$GL_SAFE_PATH"
for d in "${gh_dirs[@]}"; do
    case "$d" in /*) ;; *) continue ;; esac
    [ -f "$d/gh" ] && [ -x "$d/gh" ] || continue
    case "$(sed -n 2p "$d/gh" 2>/dev/null | tr -d '\000')" in "# skadia-guard-gh-launcher"*) continue ;; esac
    GH_INSTALLED="$d/gh"
    break
done
[ -z "$GH_INSTALLED" ] || gh_ver="$("$GH_INSTALLED" --version 2>/dev/null | head -n 1)"
if [ -z "$GH_INSTALLED" ]; then
    echo "NOTE: no client installed; the check of the gate's command table against its help was skipped."
elif [ "$(printf '%s\n' "$gh_ver" | awk '{print $3}')" != "$GH_TABLE_VERSION" ]; then
    echo "NOTE: the gate's command table describes gh $GH_TABLE_VERSION and the installed client is ${gh_ver:-of an unknown version}; the check of the table against its help was skipped."
else
    mkdir -p "$TMP/ghcfg"
    # "help <words>" prints what "<words> --help" prints, also for commands
    # whose --help needs a login.
    gh_help() { # <command words...>
        GH_CONFIG_DIR="$TMP/ghcfg" GH_NO_UPDATE_NOTIFIER=1 GH_PROMPT_DISABLED=1 NO_COLOR=1 \
            "$GH_INSTALLED" help "$@" < /dev/null 2>&1
    }
    # gh_subs [ALIAS|EXTENSION]: the commands of a help text, without the
    # user-defined aliases and extensions, or only those.
    gh_subs() {
        awk -v want="${1:-}" '/^[A-Z][A-Z ]*COMMANDS$/ {
                s = (want == "") ? ($0 != "ALIAS COMMANDS" && $0 != "EXTENSION COMMANDS") : ($0 == want " COMMANDS"); next }
            /^[A-Z]/ {s = 0}
            s && /^  [a-z0-9-]+:/ {sub(/^  /, ""); sub(/:.*/, ""); print}'
    }
    # An alias entry is a bare word, the alias of the last command word, or
    # the whole command line ("gh cs ls"), printed without "gh" and with
    # its words joined by "+".
    gh_aliases() {
        awk '/^ALIASES$/ {s = 1; next} /^[A-Z]/ {s = 0}
            s && NF {n = split($0, e, /,/); for (i = 1; i <= n; i++) {k = split(e[i], w, / +/); f = ""; m = 0
                for (j = 1; j <= k; j++) if (w[j] != "") {m++; if (!(m == 1 && w[j] == "gh")) f = f (f == "" ? "" : "+") w[j]}
                if (f != "") print f}}'
    }
    : > "$TMP/gh-walk"
    gh_walk() { # <command words...>: "<words>|<aliases>" for it and below
        local h s
        if ! h="$(gh_help "$@")" || [[ $h != *$'\nUSAGE\n'* ]]; then
            bad "gate table: no help for '$*' of the installed client ($gh_ver)"
            return
        fi
        printf '%s|%s\n' "$*" "$(printf '%s\n' "$h" | gh_aliases | tr '\n' ' ')" >> "$TMP/gh-walk"
        for s in $(printf '%s\n' "$h" | gh_subs); do gh_walk "$@" "$s"; done
    }
    for t in $(gh_help | gh_subs); do gh_walk "$t"; done
    n_walk=0
    while IFS='|' read -r words als; do
        read -ra w <<< "$words"
        want="$words"
        case "${#w[@]}" in
            1) okc="help read-only refused options none" ;;
            2) okc="read-only refused options" ;;
            *) okc="refused" ;;
        esac
        for form in "$words" $als; do
            case "$form" in
                "$words") set -- "${w[@]}" ;;
                "${words// /+}") continue ;;
                *+*) IFS=+ read -ra f <<< "$form"; set -- "${f[@]}" ;;
                *) set -- "${w[@]:0:${#w[@]}-1}" "$form" ;;
            esac
            got="$(gh_class "$@")"
            case " $okc " in
                *" ${got#*"$TAB"} "*) [ "${got%%"$TAB"*}" = "$want" ] || got="" ;;
                *) got="" ;;
            esac
            if [ -n "$got" ]; then
                n_walk=$((n_walk + 1))
            else
                bad "gate table: '$*' of the installed client ($gh_ver) is not classified as $want ($(gh_class "$@"))"
            fi
        done
    done < "$TMP/gh-walk"
    if [ "$n_walk" -gt 150 ]; then ok; else bad "gate table: only $n_walk commands of the installed client checked"; fi
    # Compare both option spellings and which flags consume a value.
    # Descriptions in the help start after two or more spaces.
    while IFS='|' read -r words spec; do
        read -ra w <<< "$words"
        cmd_help="$(gh_help "${w[@]}")"
        if [[ $cmd_help != *"gh $words"* ]]; then bad "gate table: no help for '$words' of the installed client ($gh_ver)"; continue; fi
        listed="$(printf '%s\n' "$cmd_help" | awk '
            /^(INHERITED )?FLAGS$/ { flags=1; next }
            /^$/ { flags=0 }
            flags && /^ +-/ {
                sub(/^ +/, "")
                # A switch may be written --name[=true|false].
                gsub(/\[=true[|]false\]/, "")
                sub(/  .*/, "")
                short="-"
                if (/^-[a-zA-Z], /) { short=substr($0,2,1); sub(/^-.?, /,"") }
                if ($1 != "--help" && $1 != "--input") print short ":" substr($1,3) (NF > 1 ? "=v" : "")
            }' | sort)"
        actual="$(printf '%s\n' "$spec" | tr ' ' '\n' | sed 's/=f$/=v/' | sort)"
        if [ "$listed" = "$actual" ]; then ok; else bad "gate table: option mismatch for $words ($gh_ver)"; fi
    done < <(sed -n 's/^    \[\([^]]*\)\]="\([^"]*\)"$/\1|\2/p' "$KIT/gh-guard")
    # User-defined aliases (the client's configuration ships some) are
    # top-level commands the gate does not know, so it refuses them.
    for t in $(gh_help | gh_subs ALIAS) $(gh_help | gh_subs EXTENSION); do
        case "$(gh_class "$t" 1)" in *"${TAB}unknown") ok ;; *) bad "gate table: alias or extension '$t' is not refused" ;; esac
    done
fi
# These hold for every client version.
case "$(gh_class zz-not-a-command)" in *"${TAB}unknown") ok ;; *) bad "gate table: an unknown command is unknown" ;; esac
GH_GROUPS="$(sed -n 's/^GH_GROUPS="\(.*\)"$/\1/p' "$KIT/gh-guard")"
if [ -n "$GH_GROUPS" ]; then ok; else bad "gate table: the groups are not named"; fi
IFS='|' read -ra gh_groups <<< "$GH_GROUPS"
for words in "${gh_groups[@]}"; do
    read -ra w <<< "$words"
    if [ "$(gh_class "${w[@]}" nonexistent)" = "$words nonexistent${TAB}unknown" ]; then
        ok
    else
        bad "gate table: unknown leaf of $words"
    fi
done
gg "$GR" "$TMP/in.none" pr --zz-flag comment 1 --body x
refuses "gate: option before the subcommand"
if command -v script >/dev/null 2>&1; then
    rm -f "$FAKE_GH_LOG.args"
    OUT="$(cd "$GR" && script -qec "'$KIT/gh-guard' --real-gh '$FAKE_GH' --registry '$REG' -- pr comment 1 --body-file -" /dev/null 2>&1)"
    case "$OUT" in *"from the terminal"*) ok ;; *) bad "gate: body from the terminal is refused"; show ;; esac
    not_called "gate: body from the terminal"
fi
mkfifo "$TMP/zz-fifo"
gg "$GR" "$TMP/in.none" pr comment 1 --body-file "$TMP/zz-fifo"
refuses "gate: named pipe as body file"
rm -f "$TMP/zz-fifo"

# The client does not prompt: every command the gate checked runs with
# prompts switched off. Read-only commands run as typed.
gg "$GR" "$TMP/in.none" pr comment 1 --body "plain words"
if [ "$(cat "$FAKE_GH_LOG.prompt")" = 1 ]; then ok; else bad "gate: a checked command runs without prompts"; fi
printf 'plain words\n' > "$TMP/zz-prompt-body.md"
gg "$GR" "$TMP/in.none" pr comment 1 --body-file ../zz-prompt-body.md
if [ "$(cat "$FAKE_GH_LOG.prompt")" = 1 ]; then ok; else bad "gate: a command reading a copy runs without prompts"; fi
gg "$GR" "$TMP/in.none" pr view 1
if [ "$(cat "$FAKE_GH_LOG.prompt")" = unset ]; then ok; else bad "gate: a read-only command runs as typed"; fi

# --- api ----------------------------------------------------------------------
gg "$GR" "$TMP/in.none" api "repos/$GH_SLUG/issues?q=$PT_A"
passes "gate: api read passes untouched"
gg "$GR" "$TMP/in.none" api -X GET --paginate "repos/$GH_SLUG/pulls" --jq ".[] | .title"
passes "gate: api explicit GET"
gg "$GR" "$TMP/in.none" api --method=get "repos/$GH_SLUG/pulls"
passes "gate: api --method=get"
gg "$GR" "$TMP/in.none" api "repos/$GH_SLUG/issues/1/comments" -f "body=about $PT_A"
refuses "gate: issue comments by API"
gg "$GR" "$TMP/in.none" api -X GET "repos/$GH_SLUG/issues" -f "q=$PT_A"
refuses "gate: api GET with a field"
gg "$GR" "$TMP/in.none" api -H "X-HTTP-Method-Override: POST" "repos/$GH_SLUG/issues?x=$PT_A"
refuses "gate: api header naming a method"
gg "$GR" "$TMP/in.none" api -X DELETE "repos/$GH_SLUG/issues/zz-$PT_A"
refuses "gate: issue deletion by API"
gg "$GR" "$TMP/in.none" api --zz-unknown "repos/$GH_SLUG/issues?x=$PT_A"
refuses "gate: api with an unknown option"
gg "$GR" "$TMP/in.none" api -X PATCH "repos/$GH_SLUG" -F private=false
refuses "gate: api sets the private field"
gg "$GR" "$TMP/in.none" api -X PATCH "repos/$GH_SLUG" -f "visibility=public"
refuses "gate: api sets the visibility field"
gg "$GR" "$TMP/in.none" api --method=PATCH "repos/$GH_SLUG" --raw-field=Visibility=public
refuses "gate: api visibility field in another spelling"
gg "$GR" "$TMP/in.none" api -XPATCH "repos/$GH_SLUG" -F "settings[private]=false"
refuses "gate: api nested private field"

# Tag messages and generated notes can change after the check.
git -C "$GR" tag -a zz-notes-term -m "about $PT_A"
git -C "$GR" tag -a zz-notes-clean -m "plain words"
git -C "$GR" tag zz-notes-light
for tag in zz-notes-term zz-notes-clean zz-notes-light zz-notes-missing; do
    gg "$GR" "$TMP/in.none" release create "$tag" --notes-from-tag
    refuses "gate: release notes from $tag"
    expect_out "generated release notes" "gate: tag notes refused before lookup"
done
for option in --notes-from-tag --generate-notes --notes-start-tag=zz-notes-clean; do
    gg "$GR" "$TMP/in.none" release create v1 "$option"
    refuses "gate: generated release notes ($option)"
    expect_out "generated release notes" "gate: reason for refusing $option"
    gg "$GR" "$TMP/in.none" release create v1 --notes plain "$option"
    refuses "gate: mixed explicit and generated release notes ($option)"
    expect_out "generated release notes" "gate: mixed notes refused"
done
gg "$GR" "$TMP/in.none" release create v1 -n "about $PT_A"
blocks "gate: explicit release notes" private-term "argument 5"
gg "$GR" "$TMP/in.none" release create v1 --notes "plain words"
passes "gate: clean explicit release notes"
same_args "gate: release notes unchanged" release create v1 --notes "plain words"
printf 'about %s\n' "$PT_A" > "$TMP/release-term"
printf 'plain words\nsecond line' > "$TMP/release-clean"
gg "$GR" "$TMP/in.none" release create v1 -F ../release-term
blocks "gate: release notes file" private-term "file named by argument 5"
gg "$GR" "$TMP/in.none" release create v1 --notes-file=../release-clean
passes "gate: clean release notes file"
if cmp -s <(tail -n +2 "$FAKE_GH_LOG.files") "$TMP/release-clean"; then ok; else bad "gate: copied release notes differ"; fi
gg "$GR" "$TMP/release-term" release create v1 -F-
blocks "gate: release notes from stdin" private-term "standard input"
gg "$GR" "$TMP/release-clean" release create v1 -F-
passes "gate: clean release notes from stdin"
same_stdin "gate: buffered release notes unchanged" "$TMP/release-clean"
pp_tmp_empty "$GR" "gate: no leftover release notes"

# Standard input that never ends does not hold up a command that does not
# read it.
mkfifo "$TMP/zz-open-fifo"
exec 7<> "$TMP/zz-open-fifo"
gg "$GR" "$TMP/zz-open-fifo" pr comment 1 --body "plain words"
passes "gate: open standard input is not read when not needed"
exec 7>&-
rm -f "$TMP/zz-open-fifo"

# --- texts --------------------------------------------------------------------
# File arguments are relative to the repository: the scratch directory may
# itself lie below a home directory, which the local-path rule reports.
printf 'line one\nabout %s\n' "$PT_A" > "$TMP/body-term.md"
printf 'line one\nplain words\n' > "$TMP/body-clean.md"
gg "$GR" "$TMP/in.none" pr comment 1 --body-file ../body-term.md
blocks "gate: comment body from a file"
expect_out "file named by argument 5" "gate: file finding names its argument"
gg "$GR" "$TMP/in.none" pr comment 1 --body-file=../body-term.md
blocks "gate: --body-file=file"
gg "$GR" "$TMP/in.none" pr comment 1 "-F../body-term.md"
blocks "gate: -Ffile"
gg "$GR" "$TMP/in.none" pr comment 1 --body-file ../body-clean.md
passes "gate: clean body file"
gg "$GR" "$TMP/body-term.md" pr comment 1 --body-file -
blocks "gate: comment body from standard input"
expect_out "standard input" "gate: standard input finding"
gg "$GR" "$TMP/body-term.md" pr comment 1 --body "plain words"
passes "gate: standard input is not read when the command line does not ask for it"
if [ -f "$FAKE_GH_LOG.stdin" ] && [ ! -s "$FAKE_GH_LOG.stdin" ]; then ok; else bad "gate: the client gets an empty standard input instead"; fi
gg "$GR" "$TMP/in.none" pr comment 1 --body "about $PT_A"
blocks "gate: comment body from a flag"
gg "$GR" "$TMP/in.none" pr comment 1 --body "plain" --body "about $PT_A"
blocks "gate: repeated flag"
gg "$GR" "$TMP/in.none" pr comment 1 --body "plain words" --body-file ../zz-no-such-file.md
refuses "gate: a body file that does not exist is refused"
expect_out "does not exist" "gate: missing body file named"
printf 'plain words\n' > "$TMP/body-unreadable.md"
chmod 000 "$TMP/body-unreadable.md"
if [ -r "$TMP/body-unreadable.md" ]; then
    ok   # running as a user who reads every file: nothing to test
else
    gg "$GR" "$TMP/in.none" pr comment 1 --body-file ../body-unreadable.md
    refuses "gate: an unreadable body file is refused"
fi
chmod 600 "$TMP/body-unreadable.md"
gg "$GR" "$TMP/in.none" pr comment 1 --body-file /dev/null
passes "gate: /dev/null as body file"
# Spellings of a file option: the value is checked as a file whatever form
# carries it, the content is scanned and the client reads the gate's copy.
for form in "-F|../body-term.md" "-F../body-term.md|" "-F=../body-term.md|" "--body-file=../body-term.md|"; do
    f1="${form%%|*}"; f2="${form#*|}"
    if [ -n "$f2" ]; then
        gg "$GR" "$TMP/in.none" pr comment 1 "$f1" "$f2"
    else
        gg "$GR" "$TMP/in.none" pr comment 1 "$f1"
    fi
    blocks "gate: file option spelled $f1"
done
gg "$GR" "$TMP/in.none" pr create -t "feat: x" -dF../body-term.md
blocks "gate: file option at the end of a group of switches"
gg "$GR" "$TMP/in.none" pr create -t "feat: x" -dF=../body-term.md
blocks "gate: file option with = at the end of a group"
gg "$GR" "$TMP/in.none" pr review 5 -cF../body-term.md
refuses "gate: review comment with a grouped file option"
gg "$GR" "$TMP/in.none" pr create -t "feat: x" -dF ../body-term.md
blocks "gate: grouped file option with its value in the next argument"
gg "$GR" "$TMP/body-term.md" pr review 5 -cF-
refuses "gate: review with grouped stdin option"
gg "$GR" "$TMP/in.none" issue close 1 -cF../body-term.md
passes "gate: issue close with attached text is literal text"
gg "$GR" "$TMP/in.none" issue close 1 -qXF../body-term.md
refuses "gate: issue close with unknown switch"
if command -v script >/dev/null 2>&1; then
    rm -f "$FAKE_GH_LOG.args"
    OUT="$(cd "$GR" && script -qec "'$KIT/gh-guard' --real-gh '$FAKE_GH' --registry '$REG' -- pr create -t plain -dF-" /dev/null 2>&1)"
    ST=$?
    refuses "gate: grouped -F- from the terminal"
    expect_out "from the terminal" "gate: grouped -F- from the terminal is refused"
fi
gg "$GR" "$TMP/in.none" pr create -t "feat: x" -dF../body-clean.md
passes "gate: clean grouped file option"
a5="$(tr '\0' '\n' < "$FAKE_GH_LOG.args" | sed -n 5p)"
case "$a5" in
    -dF"$GR"/.git/skadia-guard/tmp/gh.*) ok ;;
    *) bad "gate: the client gets the gate's copy in the same spelling (got: $a5)" ;;
esac
if cmp -s <(tail -n +2 "$FAKE_GH_LOG.files") "$TMP/body-clean.md"; then ok; else bad "gate: the copy holds the scanned content"; fi
copy="$(head -n 1 "$FAKE_GH_LOG.files")"
if [ -n "$copy" ] && [ ! -e "$copy" ]; then ok; else bad "gate: the copy is removed when the client ends"; fi
pp_tmp_empty "$GR" "gate: no work files after a copy"
gg "$GR" "$TMP/in.none" pr comment 1 --body-file=../body-clean.md
passes "gate: clean --body-file= option"
case "$(tr '\0' '\n' < "$FAKE_GH_LOG.args" | sed -n 4p)" in
    --body-file="$GR"/.git/skadia-guard/tmp/gh.*) ok ;;
    *) bad "gate: --body-file= gets the copy" ;;
esac
FAKE_GH_EXIT=5 gg "$GR" "$TMP/in.none" pr comment 1 --body-file ../body-clean.md
expect_status 5 "gate: exit status of the client passes when it reads a copy"
# The path of a file option is not sent, so it is not scanned.
mkdir -p "$TMP/$(printf 'ho%s' me)/zzuser"
cp "$TMP/body-clean.md" "$TMP/$(printf 'ho%s' me)/zzuser/body.md"
gg "$GR" "$TMP/in.none" pr comment 1 --body-file "$TMP/$(printf 'ho%s' me)/zzuser/body.md"
passes "gate: the path of a body file is not scanned"
gg "$GR" "$TMP/in.none" pr comment 1 --body "see $TMP/$(printf 'ho%s' me)/zzuser/body.md"
blocks "gate: the same path in the body is scanned" local-path
gg "$GR" "$TMP/in.none" pr create -t "about $PT_A" -b "plain words"
blocks "gate: listed term only in a title"
gg "$GR" "$TMP/in.none" pr create -t "next $WF_WORD" -b "plain words"
blocks "gate: workflow word in a title (commit-message profile)" workflow-wording
expect_out "commit message text" "gate: title checked as commit message"
gg "$GR" "$TMP/in.none" pr edit 1 --title "next $WF_WORD"
blocks "gate: workflow word in an edited title" workflow-wording
gg "$GR" "$TMP/in.none" issue create -t "next $WF_WORD" -b "plain words"
blocks "gate: workflow word in an issue title" workflow-wording "commit message text (argument):"
gg "$GR" "$TMP/in.none" pr merge 1 --squash --subject "fix: next $WF_WORD"
blocks "gate: merge subject (commit-message profile)" workflow-wording
printf 'fix: x\n\nnext %s\n' "$WF_WORD" > "$TMP/merge-body.txt"
gg "$GR" "$TMP/merge-body.txt" pr merge 1 --squash -F -
blocks "gate: merge body from standard input (commit-message profile)" workflow-wording
gg "$GR" "$TMP/in.none" pr merge 1 --squash --subject "fix: keep counters" --body "$(printf 'Body.\n\nAssisted-by: Zz Tool (Zz Model)')"
passes "gate: clean merge message"
gg "$GR" "$TMP/in.none" pr comment 1 --body "the next $WF_WORD by $AGENT_A"
passes "gate: wording in a body is a warning"
expect_out "warning(s), not blocking" "gate: warning shown"
for v in "$HOME_PATH" "$COORD" "$MAIL" "$PRIV/notes"; do
    case "$v" in
        "$HOME_PATH") rule=local-path ;;
        "$COORD") rule=coordinate ;;
        "$MAIL") rule=email ;;
        *) rule=local-only-path ;;
    esac
    gg "$GR" "$TMP/in.none" pr comment 1 --body "see $v here"
    blocks "gate: privacy rule in a body ($v)" "$rule" "argument 5"
done
gg "$GR" "$TMP/in.none" issue close 1 --comment "about $PT_A"
blocks "gate: issue close with private comment" private-term "argument 5"
gg "$GR" "$TMP/in.none" label create "$PT_A"
refuses "gate: unlisted write command"
gg "$GR" "$TMP/in.none" pr merge 1 --squash -A "$MAIL"
blocks "gate: foreign author address" email
# a description in the shape of a pull request template: headings, HTML
# comments, check boxes, code spans, a placeholder trailer and an example
# tool name
cat > "$TMP/pr-template.md" <<'EOF_TEMPLATE'
## Summary

<!-- 1-3 bullet points: what changed and why. -->

## Verification

- [ ] Tests pass locally
- [ ] Migration dry-run (if SQL) — `EXPLAIN` output attached or noted as N/A
- [ ] No new secrets / large binaries / personal data introduced

## AI tooling disclosure

<!-- Name the tool AND the model that ran, e.g. "ExampleAgent CLI
(Example Model 2.1)". End this description and each AI-assisted commit
with one `Assisted-by: <Tool> (<Model>)` line per tool. -->

- [ ] No AI assistance used
- [ ] AI assistance used — tool and model: __________

## Reviewer checklist

- [ ] All bot-review comments resolved before requesting human review
- [ ] Docs updated for changed setup steps or settings (README, `.env.example`)
- [ ] Intended merge method stated (squash, merge commit, or rebase)
EOF_TEMPLATE
gg "$GR" "$TMP/in.none" pr create -t "feat: add the view" -b "$(cat "$TMP/pr-template.md")"
passes "gate: pull request template text passes"

# --- robustness -----------------------------------------------------------------
odd1="$(printf 'two words "quoted" \x27single\x27\nsecond line')"
gg "$GR" "$TMP/in.none" pr comment 1 --body "$odd1" -- "--leading-dash"
passes "gate: spaces, quotes, newlines, -- and leading dashes"
same_args "gate: odd arguments unchanged" pr comment 1 --body "$odd1" -- "--leading-dash"
gg "$GR" "$TMP/in.none" pr comment 1 --body "plain" -- "about $PT_A"
blocks "gate: argument after -- is scanned"
gg "$GR" "$TMP/in.none" pr comment 1 --body "-$PT_A"
blocks "gate: value with a leading dash"
printf 'clean\000bytes\nno final newline' > "$TMP/stdin-nul"
gg "$GR" "$TMP/stdin-nul" pr comment 1 --body-file -
passes "gate: standard input with a NUL byte"
same_stdin "gate: NUL byte and missing final newline" "$TMP/stdin-nul"
printf 'a\377\376b\nsee %s\n' "$HOME_PATH" > "$TMP/stdin-bin"
gg "$GR" "$TMP/stdin-bin" pr comment 1 --body-file -
blocks "gate: non-UTF-8 input is scanned as bytes" local-path
printf 'a\377\376b\000\nplain\n' > "$TMP/stdin-bin2"
gg "$GR" "$TMP/stdin-bin2" api "repos/$GH_SLUG/issues" --input -
refuses "gate: binary input to api"
gg "$GR" "$TMP/stdin-bin2" issue comment 1 -F -
passes "gate: binary input to a comment"
same_stdin "gate: binary input unchanged" "$TMP/stdin-bin2"
awk 'BEGIN { for (i = 0; i < 4000; i++) printf "plain words in a long body line %d\n", i }' > "$TMP/long.md"
gg "$GR" "$TMP/in.none" pr comment 1 --body-file ../long.md
passes "gate: very long body file"
long_arg="$(head -n 1800 "$TMP/long.md")"     # below the system limit for one argument
gg "$GR" "$TMP/in.none" pr comment 1 --body "$long_arg"
passes "gate: very long body argument"
same_args "gate: very long argument unchanged" pr comment 1 --body "$long_arg"
printf 'about %s\n' "$PT_A" >> "$TMP/long.md"
gg "$GR" "$TMP/long.md" pr comment 1 --body-file -
blocks "gate: term at the end of a long body"
head -c 17000000 /dev/zero > "$TMP/stdin-huge"
gg "$GR" "$TMP/stdin-huge" pr comment 1 --body-file -
refuses "gate: standard input above the size limit"
rm -f "$TMP/stdin-huge"
pp_tmp_empty "$GR" "gate: no leftover work files"

# --- strict mode, missing engine --------------------------------------------------
GS="$TMP/gs"
new_repo "$GS"
git -C "$GS" remote add origin "git@example.invalid:$GH_SLUG.git"
strict_setup "$GS"
gh_resolver "$GS"
printf '%s\t%s\n' "$GH_SLUG" "$GS" > "$TMP/gh-registry-strict"
OUT="$(cd "$GS" && rm -f "$FAKE_GH_LOG.args" && "$KIT/gh-guard" --real-gh "$FAKE_GH" --registry "$TMP/gh-registry-strict" -- pr comment 1 --body "plain" < /dev/null 2>&1)"
ST=$?
passes "gate: strict mode, complete"
expect_no_out "legacy pattern list" "gate: no status line about the legacy pattern list"
rm -f "$GS/.git/skadia-guard/private/zones.tsv"
OUT="$(cd "$GS" && rm -f "$FAKE_GH_LOG.args" && "$KIT/gh-guard" --real-gh "$FAKE_GH" --registry "$TMP/gh-registry-strict" -- pr comment 1 --body "plain" < /dev/null 2>&1)"
ST=$?
expect_status 2 "gate: strict mode, missing piece"
not_called "gate: strict mode, missing piece"
expect_out "zones.tsv" "gate: strict mode names the missing piece"
expect_out "set-up of $GH_SLUG" "gate: environment checked before the scan"
OUT="$(cd "$GS" && rm -f "$FAKE_GH_LOG.args" && "$KIT/gh-guard" --real-gh "$FAKE_GH" --registry "$TMP/gh-registry-strict" -- pr view 1 < /dev/null 2>&1)"
ST=$?
passes "gate: strict mode, missing piece, read-only still passes"
GNOENG="$TMP/kit-gh-noengine"
mkdir -p "$GNOENG"
cp -p "$KIT"/* "$GNOENG/"
rm -f "$GNOENG/guard-scan"
gh_resolver "$GR" "$GNOENG"
OUT="$(cd "$GR" && rm -f "$FAKE_GH_LOG.args" && "$GNOENG/gh-guard" --real-gh "$FAKE_GH" --registry "$REG" --kit-of "$GR/.git" -- pr comment 1 --body "plain" < /dev/null 2>&1)"
ST=$?
expect_status 2 "gate: missing engine"
not_called "gate: missing engine"
expect_out "scan engine not found" "gate: missing engine named"
gh_resolver "$GR"
OUT="$(cd "$GR" && rm -f "$FAKE_GH_LOG.args" && PATH="$TMP/glstub:$GL_SAFE_PATH" GL_STUB_EXIT=5 "$KIT/gh-guard" --real-gh "$FAKE_GH" --registry "$REG" -- pr comment 1 --body "plain" < /dev/null 2>&1)"
ST=$?
expect_status 2 "gate: engine error"
not_called "gate: engine error"
OUT="$(cd "$GR" && rm -f "$FAKE_GH_LOG.args" && "$KIT/gh-guard" --real-gh "$TMP/no-such-gh" --registry "$REG" -- pr view 1 < /dev/null 2>&1)"
ST=$?
expect_status 2 "gate: missing real binary"
OUT="$(cd "$GR" && "$KIT/gh-guard" --registry "$REG" pr view 1 < /dev/null 2>&1)"
ST=$?
expect_status 2 "gate: malformed launcher call"

# --- the whole chain: launcher, registry, kit, gate, stand-in ----------------------
# install-guard.sh --gh writes the launcher with the registry and resolver
# paths baked in; nothing at run time comes from HOME or XDG_CONFIG_HOME.
HB="$TMP/hb"
mkdir -p "$HB/bin" "$HB/.config"
if HOME="$HB" XDG_CONFIG_HOME="$HB/.config" PATH="$HB/bin:$TMP/fakegh:$PATH" bash "$REPO_ROOT/scripts/dev/install-guard.sh" \
    --repo "$PI" --gh --bin-dir "$HB/bin" --kit-ref refs/heads/kit --email dev@example.com > "$TMP/install-gh.out" 2>&1; then
    ok
else
    bad "chain: install-guard.sh --gh in a scratch repository"; OUT="$(cat "$TMP/install-gh.out")"; show
fi
CHAIN_REG="$HB/.config/skadia-guard/repos"
CHAIN_SLUG="${TMP##*/}/pi"
chain() { # <dir> <stdin file> <arguments...>
    local dir="$1" in="$2"
    shift 2
    rm -f "$FAKE_GH_LOG.args" "$FAKE_GH_LOG.stdin"
    OUT="$(cd "$dir" && HOME="${CHAIN_HOME:-$HB}" XDG_CONFIG_HOME="${CHAIN_HOME:-$HB}/.config" PATH="$HB/bin:${CHAIN_EXTRA_PATH:-}$TMP/fakegh:$PATH" timeout 60 gh "$@" < "$in" 2>&1)"
    ST=$?
}
# The launcher and direct entry must make the same decision with a kit.
for entry in gg chain; do
    "$entry" "$PI" "$TMP/in.none"
    passes "$entry: no arguments"
    for first in help version --version --help -h; do
        "$entry" "$PI" "$TMP/in.none" "$first"
        passes "$entry: standalone $first"
        same_args "$entry: standalone $first unchanged" "$first"
        "$entry" "$PI" "$TMP/in.none" "$first" zz-extension send "$PT_A"
        refuses "$entry: $first before an extension"
        expect_out "must stand alone" "$entry: $first before an extension"
        "$entry" "$PI" "$TMP/in.none" "$first" zz-alias "$PT_A" --help
        refuses "$entry: $first before an alias with trailing help"
        expect_out "must stand alone" "$entry: $first before an alias"
    done
    "$entry" "$PI" "$TMP/in.none" --help api -XPATCH "repos/$GH_SLUG/pulls/3" -f "body=$PT_A" --help=false
    refuses "$entry: disabled leading help before API write"
    expect_out "must stand alone" "$entry: leading help cannot be disabled"
    "$entry" "$PI" "$TMP/in.none" -h https://example.invalid repo edit --visibility public
    refuses "$entry: leading short option before repository edit"
    expect_out "must stand alone" "$entry: ambiguous short option"
    "$entry" "$PI" "$TMP/in.none" --help repo edit --visibility public --help=false
    refuses "$entry: disabled help before a visibility change"
    expect_out "must stand alone" "$entry: mixed help before repository edit"
    "$entry" "$PI" "$TMP/in.none" pr --help
    passes "$entry: top-level help"
    "$entry" "$PI" "$TMP/in.none" pr create --help
    passes "$entry: built-in help"
    "$entry" "$PI" "$TMP/in.none" repo deploy-key ls --help
    passes "$entry: nested built-in help"
    "$entry" "$PI" "$TMP/in.none" repo deploy-key --help
    passes "$entry: group help"
    "$entry" "$PI" "$TMP/in.none" cs ports --help
    passes "$entry: group help through aliases"
    "$entry" "$PI" "$TMP/in.none" repo deploy-key --repo=zz-owner/zz-repo --help
    refuses "$entry: group help after an option"
    "$entry" "$PI" "$TMP/in.none" repo deploy-key ls zz-extra --help
    refuses "$entry: nested help after an argument"
    "$entry" "$PI" "$TMP/in.none" pr zz-unknown --help
    refuses "$entry: trailing help after unknown subcommand"
    expect_out "'pr zz-unknown' is not a subcommand" "$entry: unknown subcommand named"
    "$entry" "$PI" "$TMP/in.none" repo deploy-key zz-unknown --help
    refuses "$entry: trailing help after unknown leaf"
    expect_out "'repo deploy-key zz-unknown' is not a subcommand" "$entry: unknown leaf named"
    "$entry" "$PI" "$TMP/in.none" pr comment 1 --body "$PT_A" --help
    blocks "$entry: trailing help with options does not skip inspection" private-term "argument 5"
done

chain "$PI" "$TMP/in.none" pr comment 1 --body "about $PT_A"
blocks "chain: listed term blocked"
expect_out "$CHAIN_SLUG" "chain: gate of the registered repository"
chain "$PI" "$TMP/in.none" pr comment 1 --body "plain words"
passes "chain: clean comment"
same_args "chain: arguments unchanged" pr comment 1 --body "plain words"
chain "$PI" "$TMP/in.none" pr view 1
passes "chain: read-only command"
chain "$GU" "$TMP/in.none" pr comment 1 --body "about $PT_A"
blocks "chain: outside the registered repository"
expect_out "in the text for $CHAIN_SLUG;" "chain: outside, the policy is named"
chain "$GU" "$TMP/in.none" pr comment 1 --body "plain words"
passes "chain: outside the registered repository, clean text"
chain "$GU" "$TMP/in.none" pr comment 1 -R "$CHAIN_SLUG" --body "about $PT_A"
blocks "chain: elsewhere, a call about the registered repository"
printf 'stdin\000chain' > "$TMP/chain-in"
chain "$PI" "$TMP/chain-in" issue comment 1 -F -
passes "chain: standard input"
same_stdin "chain: standard input unchanged" "$TMP/chain-in"
pp_tmp_empty "$PI" "chain: no leftover work files"
mkdir -p "$TMP/hb-other/.config/skadia-guard"
printf '%s\n' "$REG_MARK_LINE" > "$TMP/hb-other/.config/skadia-guard/repos"
CHAIN_HOME="$TMP/hb-other" chain "$PI" "$TMP/in.none" pr comment 1 --body "about $PT_A"
blocks "chain: another HOME does not replace the registry"
mv "$CHAIN_REG" "$CHAIN_REG.saved"
chain "$GU" "$TMP/in.none" pr comment 1 --body "plain words"
refuses "chain: registry deleted, writes refused"
expect_out "is missing" "chain: registry deleted, reason given"
chain "$GU" "$TMP/in.none" pr view 1
passes "chain: registry deleted, read-only command passes"
chain "$PI" "$TMP/in.none" pr comment 1 --body "plain words"
refuses "chain: registry deleted, protected checkout refused too"
mv "$CHAIN_REG.saved" "$CHAIN_REG"
# nested starts (gh starting git, which starts gh again as a credential
# helper; a script wrapper) are gated like the first one; only a depth
# above 4 is refused as a loop
nested() { # <depth before the start> <arguments...>
    local d="$1"
    shift
    rm -f "$FAKE_GH_LOG.args" "$FAKE_GH_LOG.stdin"
    OUT="$(cd "$PI" && HOME="$HB" PATH="$HB/bin:$TMP/fakegh:$PATH" SKADIA_GUARD_GH_DEPTH="$d" timeout 60 gh "$@" < /dev/null 2>&1)"
    ST=$?
}
nested 1 pr view 1
passes "chain: nested start (depth 2), read-only command"
nested 1 pr comment 1 --body "about $PT_A"
blocks "chain: nested start (depth 2), listed term still blocked"
nested 3 pr comment 1 --body "about $PT_A"
blocks "chain: nested start (depth 4), listed term still blocked"
nested 3 pr view 1
passes "chain: nested start (depth 4), read-only command"
nested 4 pr view 1
expect_status 1 "chain: nesting depth 5 is refused"
expect_out "nesting depth 5" "chain: nesting depth 5 named"
not_called "chain: nesting depth 5"
nested zz pr view 1
expect_status 1 "chain: a malformed nesting depth is refused"
not_called "chain: a malformed nesting depth"

# Further cases, one file per area. They share the helpers, counters and the
# temporary directory of this script.
for _area in engine push gate; do
    # shellcheck source=/dev/null
    . "$REPO_ROOT/scripts/guard_internal/cases_$_area.sh"
done

echo "guard tests: $PASSES passed, $FAILS failed"
[ "$FAILS" -eq 0 ] || exit 1
echo "PASS: guard kit"
