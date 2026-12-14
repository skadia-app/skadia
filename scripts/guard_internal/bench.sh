#!/usr/bin/env bash
#
# Benchmark for the hook kit scan engine (.githooks/guard-scan), the
# pre-push hook and the text gate in front of the hosting platform's client
# (.githooks/gh-guard).
#
# Builds a deterministic synthetic history (120 commits, about 65 000 added
# lines in total), a branch of 5 commits with 500 added lines, one staged
# change of 300 added lines and a local bare remote that holds only the
# first commit, then measures:
#   staged scan of the 300-line change      budget 0.6 s
#   range scan of the 120 commits           budget 6 s
#   one multi-line message                 budget 0.2 s
#   120 multi-line messages in record mode budget 0.5 s (no separate
#                                           figure exists; part of the
#                                           push-time budget)
#   pre-push of the 120 commits             budget 10 s
#   pre-push of the 5 commits               budget 2.5 s
#   text gate, read-only command            budget 30 ms added
#   text gate, comment with a 3 000-character body
#                                           budget 1 s added
#   installed pre-commit and commit-msg     budgets 0.6 s and 0.2 s
#   staged scan and installed pre-commit on five 12 447-line catalogs
#   with 60 values changed per catalog      reported only
#   commit through the installed hooks      budget 0.8 s (staged scan
#                                           and message together)
#   push of 1 commit, installed hook        budget 2.5 s
# The text gate runs the whole chain: the launcher (scripts/dev/
# gh-launcher.sh, installed as `gh` with install-guard.sh --gh under a
# redirected HOME), the registry, the kit resolver, gh-guard and a stand-in
# for the real client that exits at once; "added" is the chain minus the
# stand-in called directly with the same arguments.
# For each push the remote query (git ls-remote) is measured too. When
# gitleaks can be removed from PATH, the difference estimates its share. It
# runs from PATH with the .gitleaks.toml committed in the pushed tip when it
# is installed (once over the commits, once over the messages). The
# remote is a local bare repository: network and authentication time of a
# real remote are not part of the figures.
# Every step runs twice: without private lists, then with invented private
# lists of the intended sizes (86 000 words, 5 000 terms or
# GUARD_BENCH_TERMS, 120 zones) in the repository's own git directory; the
# compile step of those lists is timed on its own. A last case measures a
# repository whose default branch already holds listed values: 3 000 added
# lines repeat a listed term that is known there (suppression lookups and
# the search for overlapping terms), 200 zone
# pairs are known as well, 300 lines with a listed word move within their
# file (touch rule) and 500 numbers lie near a zone (zone rule b context);
# it is timed as a staged scan and as a range scan of the same commit
# against the staged-scan budget, and as a push of that commit to a remote
# whose default branch holds the base commit, with the time of each step
# (remote query, range scan, records, gitleaks) measured on its own.
# Every run must end with the exit status its case expects (0 throughout:
# the synthetic data holds no finding); the realistic case must also report
# suppressed matches. The script fails when a median exceeds three times
# its budget.
# It prints the measured times and the load average, since a loaded machine
# inflates the numbers.
#
# Usage: scripts/guard_internal/bench.sh
# Optional: GUARD_BENCH_KIT names another kit directory to measure (for
# example an older kit for a comparison); GUARD_BENCH_TERMS sets the number
# of invented terms in the private term list (default 5000).

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
ENGINE="$REPO_ROOT/.githooks/guard-scan"
[ -x "$ENGINE" ] || { echo "bench: engine not found: $ENGINE" >&2; exit 2; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

unset SKADIA_PUBLIC_CONTENT_GUARD SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS \
    SKADIA_COMMIT_MSG_PRIVATE_PATTERNS SKADIA_COMMIT_MSG_HOOK \
    SKADIA_GUARD_ALLOW_LARGE_PUSH GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
export GIT_CONFIG_NOSYSTEM=1
export GIT_CONFIG_GLOBAL="$TMP/gitconfig"
printf '[user]\n    name = Bench\n    email = bench@example.com\n[commit]\n    gpgsign = false\n[init]\n    defaultBranch = main\n' \
    > "$GIT_CONFIG_GLOBAL"
if git -C "$TMP" rev-parse --git-dir >/dev/null 2>&1; then
    echo "bench: the temporary directory lies inside a git repository; set TMPDIR elsewhere." >&2
    exit 2
fi
export GIT_CEILING_DIRECTORIES="$TMP"

# The kit runs from a copy without its ignored local files (local pattern
# list, local config), so they are not part of the measurement.
KIT="$TMP/kit"
mkdir -p "$KIT"
for f in "${GUARD_BENCH_KIT:-$REPO_ROOT/.githooks}"/*; do
    [ -f "$f" ] && [ ! -L "$f" ] || continue
    case "${f##*/}" in *.local.*) continue ;; esac
    cp -p "$f" "$KIT/"
done
ENGINE="$KIT/guard-scan"
HOOK="$KIT/pre-push"

COMMITS=120
FILES_PER_COMMIT=8
LINES_PER_FILE=68          # 120 * 8 * 68 = 65 280 added lines
STAGED_LINES=300
SMALL_COMMITS=5
SMALL_LINES=100            # 5 * 100 = 500 added lines
BENCH_TERMS="${GUARD_BENCH_TERMS:-5000}"
case "$BENCH_TERMS" in
    '' | *[!0-9]* | 0) echo "bench: GUARD_BENCH_TERMS must be a positive number" >&2; exit 2 ;;
esac

now_ms() {
    if [ -n "${EPOCHREALTIME:-}" ]; then
        local t="${EPOCHREALTIME/[.,]/}"
        echo $((10#$t / 1000))
    else
        echo $(($(date +%s%N) / 1000000))
    fi
}

# gen_lines <seed> <count>: deterministic code and prose lines that contain
# the substrings the candidate searches react to (dots, commas, '@', URLs,
# "lat", "docs/") without being findings.
gen_lines() {
    command awk -v seed="$1" -v n="$2" 'BEGIN {
        for (i = 1; i <= n; i++) {
            k = (seed * 131 + i * 17) % 7
            if (k == 0) printf "    value%d := compute(alpha, beta, %d) // ratio %d.%d, translated\n", i, seed, i, seed % 10
            else if (k == 1) printf "    url%d := \"https://example.org/api/v%d/items?page=%d\"\n", i, seed % 9, i
            else if (k == 2) printf "    // contact maintainers@example.org about relation %d and plateau %d\n", i, seed
            else if (k == 3) printf "    if err := store.Save(ctx, row%d); err != nil { return fmt.Errorf(\"save %d: %%w\", err) }\n", i, i
            else if (k == 4) printf "    total%d += float64(count%d) * 0.%d\n", i, i, (seed + i) % 97
            else if (k == 5) printf "    see docs/documentation/user/page%d.md for the %d-th option, long-form\n", i % 40, i
            else printf "    label%d = \"segment-%d-%d\"\n", i, seed, i
        }
    }'
}

R="$TMP/repo"
mkdir -p "$R"
git -C "$R" init -q
printf 'bench\n' > "$R/README.md"
# The repository's gitleaks configuration is committed, as in a real
# checkout; the hooks read it from the commits.
if [ -f "$REPO_ROOT/.gitleaks.toml" ]; then cp "$REPO_ROOT/.gitleaks.toml" "$R/.gitleaks.toml"; fi
git -C "$R" add -A
git -C "$R" commit -q -m init
BASE="$(git -C "$R" rev-parse HEAD)"

echo "bench: building $COMMITS commits ..."
for c in $(seq 1 "$COMMITS"); do
    for f in $(seq 1 "$FILES_PER_COMMIT"); do
        dir="$R/src/mod$((c % 15))"
        mkdir -p "$dir"
        gen_lines "$((c * 10 + f))" "$LINES_PER_FILE" >> "$dir/file$f.go"
    done
    git -C "$R" add -A
    git -C "$R" commit -q -m "change $c"
done
HEAD_ID="$(git -C "$R" rev-parse HEAD)"

# The 5-commit branch starts at the first commit.
git -C "$R" switch -q -c small "$BASE"
for c in $(seq 1 "$SMALL_COMMITS"); do
    mkdir -p "$R/src/small"
    gen_lines "$((9000 + c))" "$SMALL_LINES" > "$R/src/small/part$c.go"
    git -C "$R" add -A
    git -C "$R" commit -q -m "small change $c"
done
SMALL_ID="$(git -C "$R" rev-parse HEAD)"
git -C "$R" switch -q main

check_history() {
    local branch="$1" range="$BASE..$2" commits added
    commits="$(git -C "$R" rev-list --count "$range")"
    added="$(git -C "$R" log --numstat --format= "$range" |
        command awk '{ sum += $1; if ($1 == "-" || $2 != 0) bad = 1 }
                     END { print bad ? "unexpected changes" : sum+0 }')"
    if [ "$commits" != "$3" ] || [ "$added" != "$4" ]; then
        echo "bench: $branch expected $3 commits and $4 added lines, got $commits and $added" >&2
        exit 2
    fi
}
ADDED=$((COMMITS * FILES_PER_COMMIT * LINES_PER_FILE))
check_history main "$HEAD_ID" "$COMMITS" "$ADDED"
check_history small "$SMALL_ID" "$SMALL_COMMITS" "$((SMALL_COMMITS * SMALL_LINES))"

# The remote holds the first commit only.
REMOTE="$TMP/remote.git"
git init -q --bare "$REMOTE"
git -C "$R" push -q "$REMOTE" "$BASE:refs/heads/main" 2>/dev/null
ZERO_ID="$(printf '%040d' 0)"
printf 'refs/heads/main %s refs/heads/main %s\n' "$HEAD_ID" "$BASE" > "$TMP/push.big"
printf 'refs/heads/small %s refs/heads/small %s\n' "$SMALL_ID" "$ZERO_ID" > "$TMP/push.small"
NOGL_PATH="/usr/bin:/bin"
GITLEAKS_BIN="$(command -v gitleaks 2>/dev/null || true)"
GL_SKIP=
if [ -z "$GITLEAKS_BIN" ]; then
    GL_SKIP="not installed"
elif PATH="$NOGL_PATH" command -v gitleaks >/dev/null 2>&1; then
    GL_SKIP="also present in $NOGL_PATH"
fi

mkdir -p "$R/src/staged"
gen_lines 4242 "$STAGED_LINES" > "$R/src/staged/new.go"
git -C "$R" add -A

check_staged() {
    local stat
    stat="$(git -C "$1" diff --cached --numstat)"
    if [ "$stat" != "$STAGED_LINES"$'\t0\t'"$2" ]; then
        echo "bench: expected only $STAGED_LINES additions to $2, got: $stat" >&2
        exit 2
    fi
}
check_staged "$R" src/staged/new.go

# Separate multi-line workload. The history above has one-line subjects.
gen_message() {
    printf 'feat(segments): keep counters current for view %s\n\n' "$1"
    printf 'Counters of the segment view %s are recomputed when a recording\n' "$1"
    printf 'is added or removed, so the list stays in step with the map.\n'
    printf 'Totals use the stored distance of each recording.\n\n'
    printf 'Reported-by: Bench <bench@example.com>\n'
}
gen_message 1 > "$TMP/message.txt"
for i in $(seq 1 "$COMMITS"); do
    printf 'c%s\0bench@example.com\0bench@example.com\0' "$i"
    gen_message "$i"
    printf '\0'
done > "$TMP/records"

MEDIAN=0
MEASURE_AFTER=
measure() {
    # measure <label> <budget ms or -> <expected exit status> <command...>:
    # three runs in the repository ($MEASURE_DIR, default $R; standard input
    # from $MEASURE_STDIN, default /dev/null), median in MEDIAN; a budget of
    # - is reported without a check. Every run must end with the expected
    # status: a run that stops early with an error or with unexpected
    # findings would time something else.
    local label="$1" budget="$2" want="$3" t0 t1 status
    shift 3
    local times=()
    for _ in 1 2 3; do
        t0="$(now_ms)"
        status=0
        (cd "${MEASURE_DIR:-$R}" && "$@" < "${MEASURE_STDIN:-/dev/null}" > /dev/null 2>&1) || status=$?
        t1="$(now_ms)"
        if [ "$status" -ne "$want" ]; then
            echo "bench: exit $status in $label, expected $want" >&2
            exit 2
        fi
        times+=("$((t1 - t0))")
        if [ -n "$MEASURE_AFTER" ]; then "$MEASURE_AFTER"; fi
    done
    MEDIAN="$(printf '%s\n' "${times[@]}" | sort -n | sed -n 2p)"
    printf 'bench: %-34s runs %5s %5s %5s ms  median %5s ms  budget %5s ms\n' \
        "$label" "${times[0]}" "${times[1]}" "${times[2]}" "$MEDIAN" "$budget"
    if [ "$budget" != "-" ] && [ "$MEDIAN" -gt $((budget * 3)) ]; then
        echo "bench: FAIL $label exceeds three times its budget" >&2
        FAILED=1
    fi
}

# measure_push <label> <budget ms> <input file>: the hook, the hook without
# gitleaks and the remote query; prints the shares.
measure_push() {
    local label="$1" budget="$2" input="$3" full nogl query out
    # The synthetic push is clean; anything else would time a cut-short run.
    if ! out="$(cd "$R" && "$HOOK" origin "$REMOTE" < "$input" 2>&1)"; then
        printf '%s\n' "$out" | tail -20 >&2
        echo "bench: the pre-push hook did not pass the synthetic push ($label)" >&2
        exit 2
    fi
    MEASURE_STDIN="$input" measure "$label" "$budget" 0 "$HOOK" origin "$REMOTE"
    full="$MEDIAN"
    measure "  remote query (git ls-remote)" - 0 git ls-remote --symref -- "$REMOTE"
    query="$MEDIAN"
    if [ -n "$GL_SKIP" ]; then
        echo "bench:   gitleaks share not measured ($GL_SKIP)"
        return
    fi
    MEASURE_STDIN="$input" measure "  same without gitleaks" - 0 env PATH="$NOGL_PATH" "$HOOK" origin "$REMOTE"
    nogl="$MEDIAN"
    printf 'bench:   shares: remote query %s ms, gitleaks about %s ms, rest %s ms\n' \
        "$query" "$((full - nogl))" "$((nogl - query))"
}

# Text gate: a repository with the kit on its own branch, the launcher
# installed by install-guard.sh --gh, and a stand-in for the real client.
GB="$TMP/zz-bench/zz-gate"
GHOME="$TMP/ghome"

# Spread edits across large files so both sides of the diff are scanned.
CATALOG_DIR=frontend/src/i18n/locales
write_catalogs() {
    local lang
    for lang in de en es fr it; do
        command awk -v lang="$lang" -v edit="$1" 'BEGIN {
            print "{"
            for (i = 1; i <= 12445; i++) {
                label = edit && i <= 12000 && i % 200 == 0 ? "Updated" : "Current"
                printf "  \"item%d\": \"%s label for %s item %d\"%s\n", i, label, lang, i, (i == 12445 ? "" : ",")
            }
            print "}"
        }' > "$GB/$CATALOG_DIR/$lang.json"
    done
    git -C "$GB" add "$CATALOG_DIR"
}

measure_catalogs() {
    write_catalogs 1
    if ! git -C "$GB" diff --cached --numstat | command awk -v dir="$CATALOG_DIR/" '
        $1 != 60 || $2 != 60 || index($3, dir) != 1 { bad = 1 }
        END { exit (bad || NR != 5) }'; then
        echo "bench: expected five catalogs in $CATALOG_DIR with 60 additions and 60 deletions each" >&2
        exit 2
    fi
    MEASURE_DIR="$GB" measure "staged scan, 5 catalogs x 60 edits$1" - 0 "$ENGINE" --staged
    MEASURE_DIR="$GB" measure "pre-commit, 5 catalogs x 60 edits$1" - 0 git hook run pre-commit
    write_catalogs 0
    if ! git -C "$GB" diff --cached --quiet; then
        echo "bench: the catalogs were not reset after the measurement" >&2
        exit 2
    fi
}

mkdir -p "$GB" "$GHOME/bin" "$TMP/fakegh"
printf '#!/bin/sh\nexit 0\n' > "$TMP/fakegh/gh"
chmod +x "$TMP/fakegh/gh"
git init -q --bare "$TMP/zz-bench/zz-gate.git"
git -C "$GB" init -q
mkdir -p "$GB/$CATALOG_DIR"
write_catalogs 0
printf 'gate\n' > "$GB/README.md"
if [ -f "$REPO_ROOT/.gitleaks.toml" ]; then cp "$REPO_ROOT/.gitleaks.toml" "$GB/.gitleaks.toml"; fi
git -C "$GB" add -A
git -C "$GB" commit -q -m init
git -C "$GB" remote add origin "$TMP/zz-bench/zz-gate.git"
git -C "$GB" push -q origin main 2>/dev/null
git -C "$GB" switch -q --orphan kit
mkdir -p "$GB/.githooks"
cp -p "$KIT"/* "$GB/.githooks/"
git -C "$GB" add .githooks
git -C "$GB" commit -q --no-verify -m kit
git -C "$GB" switch -q main 2>/dev/null
# Installation requires a complete sealed set. Keep this small fixture
# outside both timed runs, which supply their own list state below.
gate_private="$GB/.git/skadia-guard/private"
(umask 077 && mkdir -p "$gate_private") || exit 2
printf 'zzbench%s\n' install > "$gate_private/terms.block.txt" || exit 2
for list in words.block.txt terms.allow.txt paths.block.txt zones.tsv; do
    : > "$gate_private/$list" || exit 2
done
(cd "$GB" && "$ENGINE" --seal-lists >/dev/null) || exit 2
GATE_PATH="$GHOME/bin:$TMP/fakegh:$PATH"
if ! HOME="$GHOME" XDG_CONFIG_HOME="$GHOME/.config" PATH="$GATE_PATH" bash "$REPO_ROOT/scripts/dev/install-guard.sh" \
    --repo "$GB" --kit-ref refs/heads/kit --email bench@example.com --gh --bin-dir "$GHOME/bin" \
    > "$TMP/gate-install.out" 2>&1; then
    tail -20 "$TMP/gate-install.out" >&2
    echo "bench: install-guard.sh --gh failed in the scratch repository" >&2
    exit 2
fi
# install-guard.sh turns strict mode on, which needs the private lists: off
# for the run without lists, on again (when gitleaks is installed) for the
# run with them.
git -C "$GB" config skadia.guard.strict false && mv "$gate_private" "$TMP/install-lists" || exit 2
BODY="$(command awk 'BEGIN { srand(5); s = ""
    while (length(s) < 3000) s = s sprintf("word%d ", int(rand() * 1000)) (rand() < 0.1 ? "\n" : "")
    printf "%s", substr(s, 1, 3000) }')"
gate() { HOME="$GHOME" XDG_CONFIG_HOME="$GHOME/.config" PATH="$GATE_PATH" gh "$@"; }
# measure_gate <label> <budget ms> <arguments...>: the chain and the stand-in
# alone; the difference is checked against the budget.
measure_gate() {
    local label="$1" budget="$2" direct chain added out
    shift 2
    if ! out="$(cd "$GB" && gate "$@" < /dev/null 2>&1)"; then
        printf '%s\n' "$out" | tail -20 >&2
        echo "bench: the text gate did not pass ($label)" >&2
        exit 2
    fi
    MEASURE_DIR="$GB" measure "  stand-in alone" - 0 "$TMP/fakegh/gh" "$@"
    direct="$MEDIAN"
    MEASURE_DIR="$GB" measure "$label (chain)" - 0 gate "$@"
    chain="$MEDIAN"
    added=$((chain - direct))
    printf 'bench: %-34s added %5s ms  budget %5s ms\n' "$label" "$added" "$budget"
    if [ "$added" -gt $((budget * 3)) ]; then
        echo "bench: FAIL $label exceeds three times its budget" >&2
        FAILED=1
    fi
}

# Both installed runs use the same change on the remote's initial commit.
# Undo each sample after the clock stops, leaving the index ready to repeat.
GB_BASE="$(git -C "$TMP/zz-bench/zz-gate.git" rev-parse refs/heads/main)"
E2E_REF=refs/heads/e2e-bench
rewind_commit() {
    git -C "$GB" update-ref HEAD "$GB_BASE"
}
drop_push() {
    git -C "$TMP/zz-bench/zz-gate.git" update-ref -d "$E2E_REF"
    git -C "$GB" update-ref -d refs/remotes/origin/e2e-bench
}

measure_installed() {
    local msg="feat(segments): add generated view module" count
    mkdir -p "$GB/src"
    gen_lines 5151 "$STAGED_LINES" > "$GB/src/e2e.go"
    git -C "$GB" add src/e2e.go
    check_staged "$GB" src/e2e.go
    MEASURE_DIR="$GB" measure "pre-commit, installed hook$1" 600 0 git hook run pre-commit
    MEASURE_DIR="$GB" measure "commit-msg, installed hook (multi-line)$1" 200 0 git hook run commit-msg -- "$TMP/message.txt"
    MEASURE_DIR="$GB" MEASURE_AFTER=rewind_commit measure "commit, installed hooks$1" 800 0 \
        git commit -q -m "$msg"
    git -C "$GB" commit -q -m "$msg"
    count="$(git -C "$GB" rev-list --count "$GB_BASE..HEAD")"
    if [ "$count" != 1 ] || [ "$(git -C "$GB" rev-parse HEAD^)" != "$GB_BASE" ]; then
        echo "bench: expected one new commit on $GB_BASE for $E2E_REF, got $count" >&2
        exit 2
    fi
    MEASURE_DIR="$GB" MEASURE_AFTER=drop_push measure "push of 1 commit, installed hook$1" 2500 0 \
        git push -q origin "HEAD:$E2E_REF"
    git -C "$GB" rm -q -- src/e2e.go
    rewind_commit
}

FAILED=0
echo "bench: history $COMMITS commits, $ADDED added lines; push of $SMALL_COMMITS commits with $((SMALL_COMMITS * SMALL_LINES)) lines; staged change $STAGED_LINES lines; $BENCH_TERMS private terms"
if [ -r /proc/loadavg ]; then
    echo "bench: load average before: $(cut -d' ' -f1-3 /proc/loadavg) ($(getconf _NPROCESSORS_ONLN 2>/dev/null || echo '?') CPUs)"
else
    echo "bench: load: $(uptime)"
fi
run_steps() {
    # run_steps <suffix>
    measure "staged scan (300 lines)$1" 600 0 "$ENGINE" --staged
    measure "range scan ($COMMITS commits)$1" 6000 0 "$ENGINE" --range "$BASE..main"
    measure "commit message (1 multi-line)$1" 200 0 "$ENGINE" --profile commit-message --text-file "$TMP/message.txt"
    measure "records ($COMMITS multi-line messages)$1" 500 0 "$ENGINE" --profile commit-message --records "$TMP/records"
    if [ -n "$GITLEAKS_BIN" ]; then
        measure "  multi-line records with gitleaks" - 0 "$ENGINE" --gitleaks --profile commit-message --records "$TMP/records"
    fi
    measure_push "pre-push ($COMMITS commits)$1" 10000 "$TMP/push.big"
    measure_push "pre-push ($SMALL_COMMITS commits)$1" 2500 "$TMP/push.small"
    measure_gate "text gate, read-only$1" 30 pr view 1
    measure_gate "text gate, comment 3000 chars$1" 1000 pr comment 1 --body "$BODY"
    measure_installed "$1"
    measure_catalogs "$1"
}
run_steps ""

# Invented private lists of the intended sizes.
P="$R/.git/skadia-guard/private"
mkdir -p "$P" && chmod 700 "$P"
command awk 'BEGIN { srand(7)
    for (i = 1; i <= 86000; i++) {
        w = ""; n = 6 + int(rand() * 8)
        for (j = 0; j < n; j++) w = w sprintf("%c", 97 + int(rand() * 26))
        print w i
    } }' > "$P/words.block.txt"
command awk -v n="$BENCH_TERMS" 'BEGIN { srand(11)
    for (i = 1; i <= n; i++) {
        a = ""; b = ""
        for (j = 0; j < 7; j++) a = a sprintf("%c", 97 + int(rand() * 26))
        for (j = 0; j < 6; j++) b = b sprintf("%c", 97 + int(rand() * 26))
        print toupper(substr(a, 1, 1)) substr(a, 2) " " b i
    } }' > "$P/terms.block.txt"
LC_ALL=C command awk 'BEGIN { srand(13)
    for (i = 1; i <= 120; i++) {
        la = -60 + rand() * 40; lo = -170 + rand() * 70
        printf "%.4f %.4f %.4f %.4f\n", la, la + 0.2, lo, lo + 0.3
    } }' > "$P/zones.tsv"
mkdir -p "$GB/.git/skadia-guard/private" && chmod 700 "$GB/.git/skadia-guard/private"
cp -p "$P"/*.txt "$P"/zones.tsv "$GB/.git/skadia-guard/private/"
if [ -n "$GITLEAKS_BIN" ] && [ -f "$GB/.gitleaks.toml" ]; then git -C "$GB" config skadia.guard.strict true; fi
# strict mode needs the lists sealed as intended
(cd "$GB" && "$ENGINE" --seal-lists >/dev/null) || { echo "bench: sealing the lists failed" >&2; exit 2; }
(cd "$GB" && "$ENGINE" --check-env) || { echo "bench: compile step failed (text gate repository)" >&2; exit 2; }
t0="$(now_ms)"
(cd "$R" && "$ENGINE" --check-env) || { echo "bench: compile step failed" >&2; exit 2; }
t1="$(now_ms)"
printf 'bench: %-34s %5s ms\n' "compile step (private lists)" "$((t1 - t0))"
run_steps " + private"

# Realistic case: the default branch holds listed values.
RH="$TMP/hits"
mkdir -p "$RH/data" "$RH/docs"
git -C "$RH" init -q
if [ -f "$REPO_ROOT/.gitleaks.toml" ]; then cp "$REPO_ROOT/.gitleaks.toml" "$RH/.gitleaks.toml"; fi
mkdir -p "$RH/.git/skadia-guard/private" && chmod 700 "$RH/.git/skadia-guard/private"
cp -p "$P"/*.txt "$P"/zones.tsv "$RH/.git/skadia-guard/private/"
H_TERM="$(sed -n 1p "$P/terms.block.txt")"
H_WORD="$(sed -n 1p "$P/words.block.txt")"
read -r H_LA0 _ H_LO0 _ < "$P/zones.tsv"
H_LA="$(LC_ALL=C command awk -v v="$H_LA0" 'BEGIN { printf "%.4f", v + 0.1 }')"
H_LO="$(LC_ALL=C command awk -v v="$H_LO0" 'BEGIN { printf "%.4f", v + 0.1 }')"
command awk -v t="$H_TERM" 'BEGIN { for (i = 1; i <= 50; i++) printf "item%d: %s\n", i, t }' > "$RH/data/fx.yaml"
command awk -v a="$H_LA" -v o="$H_LO" 'BEGIN { print "package geo"; for (i = 1; i <= 20; i++) printf "var p%d = []float64{%s,\n    %s}\n", i, a, o }' \
    > "$RH/data/geo_test.go"
# Keep the unchanged block longer so the diff moves the listed words.
command awk -v w="$H_WORD" 'BEGIN { for (i = 1; i <= 300; i++) printf "note %d about %s\n", i, w }' > "$TMP/notes"
command awk 'BEGIN { for (i = 1; i <= 600; i++) printf "section %d\n", i }' > "$TMP/sections"
cat "$TMP/notes" "$TMP/sections" > "$RH/docs/notes.md"
gen_lines 77 200 > "$RH/data/calc.go"
git -C "$RH" add -A && git -C "$RH" commit -q -m base
git -C "$RH" update-ref refs/remotes/origin/main HEAD
H_BASE="$(git -C "$RH" rev-parse HEAD)"
command awk -v t="$H_TERM" 'BEGIN { for (i = 51; i <= 3050; i++) printf "item%d: %s\n", i, t }' >> "$RH/data/fx.yaml"
command awk -v a="$H_LA" -v o="$H_LO" 'BEGIN { for (i = 21; i <= 220; i++) printf "var p%d = []float64{%s,\n    %s}\n", i, a, o }' \
    >> "$RH/data/geo_test.go"
cat "$TMP/sections" "$TMP/notes" > "$RH/docs/notes.md"
command awk -v a="$H_LA" 'BEGIN { for (i = 1; i <= 500; i++) printf "    ratio%d := %s // scale\n    step%d := %d.5\n", i, a, i, i }' \
    >> "$RH/data/calc.go"
git -C "$RH" add -A
if [ "$(git -C "$RH" diff --cached --numstat -- docs/notes.md)" != $'300\t300\tdocs/notes.md' ]; then
    echo "bench: expected 300 additions and 300 deletions in docs/notes.md" >&2
    exit 2
fi
H_ADDED="$(git -C "$RH" diff --cached --numstat | command awk '{ s += $1 } END { print s }')"
# Every listed value of the change is known on the default branch: the
# scan must pass and report suppressed matches, or the case times a
# different path.
H_ST=0
H_OUT="$(cd "$RH" && "$ENGINE" --staged --format tsv 2>&1)" || H_ST=$?
H_SUP="$(printf '%s\n' "$H_OUT" | sed -n 's/.* \([0-9][0-9]*\) private match(es) suppressed.*/\1/p' | head -n 1)"
if [ "$H_ST" -ne 0 ] || [ -z "$H_SUP" ] || [ "$H_SUP" -eq 0 ]; then
    printf '%s\n' "$H_OUT" | tail -20 >&2
    echo "bench: the realistic case did not pass with suppressed matches (exit $H_ST)" >&2
    exit 2
fi
echo "bench: realistic case: $H_ADDED added lines, scan exit $H_ST; $H_SUP private match(es) suppressed"
MEASURE_DIR="$RH" measure "staged scan, known values" 600 0 "$ENGINE" --staged
git -C "$RH" commit -q --no-verify -m change
MEASURE_DIR="$RH" measure "range scan, known values (1 commit)" 600 0 "$ENGINE" --range "$H_BASE..HEAD"

# The same commit pushed: the remote's default branch holds the base commit
# (so the listed values there are known), the commit goes to a new branch.
H_TIP="$(git -C "$RH" rev-parse HEAD)"
git init -q --bare "$TMP/hits.git"
git -C "$RH" push -q "$TMP/hits.git" "$H_BASE:refs/heads/main" 2>/dev/null
printf 'refs/heads/change %s refs/heads/change %s\n' "$H_TIP" "$ZERO_ID" > "$TMP/push.hits"
if ! out="$(cd "$RH" && "$HOOK" origin "$TMP/hits.git" < "$TMP/push.hits" 2>&1)"; then
    printf '%s\n' "$out" | tail -20 >&2
    echo "bench: the pre-push hook did not pass the push with known values" >&2
    exit 2
fi
MEASURE_DIR="$RH" MEASURE_STDIN="$TMP/push.hits" measure "pre-push, known values (1 commit)" 2500 0 "$HOOK" origin "$TMP/hits.git"
h_full="$MEDIAN"
# The steps on their own. The scanner call carries the hook's options but
# not its git wrapper with the pinned log settings.
MEASURE_DIR="$RH" measure "  remote query (git ls-remote)" - 0 git ls-remote --symref -- "$TMP/hits.git"
h_query="$MEDIAN"
MEASURE_DIR="$RH" measure "  range scan" - 0 "$ENGINE" --format tsv --default-tip "$H_BASE" --range "$H_TIP" --not "$H_BASE"
h_range="$MEDIAN"
printf '%s\n' "$H_TIP" > "$TMP/hits.new"
git -C "$RH" log -z --no-walk=unsorted --stdin --format='tformat:%H%x00%ae%x00%ce%x00%B' < "$TMP/hits.new" > "$TMP/hits.records"
MEASURE_DIR="$RH" measure "  records (messages)" - 0 "$ENGINE" --format tsv --identities --profile commit-message --records "$TMP/hits.records"
h_rec="$MEDIAN"
if [ -n "$GITLEAKS_BIN" ]; then
    MEASURE_DIR="$RH" measure "  records with gitleaks" - 0 "$ENGINE" --format tsv --identities --gitleaks --profile commit-message --records "$TMP/hits.records"
    h_recgl="$MEDIAN"
    mkdir -p "$TMP/glsrc" "$TMP/glign"
    MEASURE_DIR="$TMP/glsrc" measure "  gitleaks over the commit" - 0 env GIT_DIR="$RH/.git" gitleaks git --no-banner --no-color --redact \
        --ignore-gitleaks-allow --log-level error --exit-code 99 --config "$RH/.gitleaks.toml" --gitleaks-ignore-path "$TMP/glign" \
        --log-opts "$H_TIP --not $H_BASE" "$TMP/glsrc"
fi
if [ -n "$GL_SKIP" ]; then
    echo "bench:   gitleaks share not measured ($GL_SKIP)"
else
    h_gl=$((MEDIAN + h_recgl - h_rec))
    # The shares are medians of separate runs; their sum can exceed the
    # median of the whole hook.
    h_rest=$((h_full - h_query - h_range - h_rec - h_gl))
    if [ "$h_rest" -lt 0 ]; then h_rest="not measurable (the steps add up to more than the hook)"; else h_rest="$h_rest ms"; fi
    printf 'bench:   shares of %s ms: remote query %s ms, range scan %s ms, records %s ms, gitleaks (commits and messages) %s ms, rest %s\n' \
        "$h_full" "$h_query" "$h_range" "$h_rec" "$h_gl" "$h_rest"
fi
if [ -r /proc/loadavg ]; then
    echo "bench: load average after: $(cut -d' ' -f1-3 /proc/loadavg)"
fi
[ "$FAILED" -eq 0 ] || exit 1
echo "PASS: guard bench"
