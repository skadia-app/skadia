# shellcheck shell=bash
#
# Further cases for the scan engine and the hooks that call it. Sourced by test.sh: uses its
# helpers, counters and temporary directory, and is not meant to run on its
# own. Strings that the kit's own rules look for are assembled at run time.

# ---------------------------------------------------------------------------
# Repository discovery: git variables in the environment
# ---------------------------------------------------------------------------
EC="$TMP/ec-discovery"
new_repo "$EC"
strict_setup "$EC"
new_repo "$TMP/ec-other"
printf 'about %s\n' "$PT_A" > "$TMP/ec-msg"
# an exported common directory that names the repository itself keeps the
# lists and strict mode in force
run_in "$EC" env GIT_COMMON_DIR="$EC/.git" "$KIT/guard-scan" --text-file "$TMP/ec-msg" --profile commit-message
expect_status 1 "discovery: exported GIT_COMMON_DIR of the repository itself, listed term"
expect_out "private term" "discovery: exported GIT_COMMON_DIR of the repository itself, finding"
# one that names another repository would apply that repository's lists
run_in "$EC" env GIT_COMMON_DIR="$TMP/ec-other/.git" "$KIT/guard-scan" --text-file "$TMP/ec-msg" --profile commit-message
expect_status 2 "discovery: exported GIT_COMMON_DIR of another repository"
expect_out "GIT_COMMON_DIR is set in the environment" "discovery: exported GIT_COMMON_DIR of another repository, message"
# git variables that point at no repository are an error, not "outside a
# repository"
run_in "$EC" env GIT_COMMON_DIR="$TMP/ec-none" "$KIT/guard-scan" --text-file "$TMP/ec-msg" --profile commit-message
expect_status 2 "discovery: exported GIT_COMMON_DIR naming no directory"
run_in "$EC" env GIT_DIR="$TMP/ec-none" "$KIT/guard-scan" --text-file "$TMP/ec-msg" --profile commit-message
expect_status 2 "discovery: exported GIT_DIR naming no repository"
expect_out "GIT_DIR is set in the environment" "discovery: exported GIT_DIR naming no repository, message"
run_in "$EC" env GIT_COMMON_DIR="$EC/.git" "$KIT/guard-scan" --check-env
expect_status 0 "discovery: exported GIT_COMMON_DIR of the repository itself, environment check"
# outside any repository a text is still scanned with the generic rules
mkdir -p "$TMP/ec-outside"
printf 'plain words\n' > "$TMP/ec-plain"
run_in "$TMP/ec-outside" "$KIT/guard-scan" --text-file "$TMP/ec-plain" --profile commit-message
expect_status 0 "discovery: outside a repository, plain text"

# ---------------------------------------------------------------------------
# Private lists: required set in strict mode, integrity of the compiled lists
# ---------------------------------------------------------------------------
EL="$TMP/ec-lists"
new_repo "$EL"
strict_setup "$EL"
ELP="$EL/.git/skadia-guard/private"
printf 'about %s\n' "$PT_A" > "$TMP/el-term"
printf 'about %s\n' "$PW_A" > "$TMP/el-word"
el_scan() { run_in "$EL" "$KIT/guard-scan" --text-file "$1" --profile commit-message; }
el_scan "$TMP/el-term"
expect_status 1 "lists: control, listed term"
# strict mode: a block list that disappears is an error, not a smaller set
mv "$ELP/terms.block.txt" "$TMP/el-terms.saved"
run_in "$EL" "$KIT/guard-scan" --check-env
expect_status 2 "lists: strict mode, term list missing, environment check"
expect_out "terms.block.txt is missing" "lists: strict mode, term list missing, message"
el_scan "$TMP/el-term"
expect_status 2 "lists: strict mode, term list missing, scan"
mv "$TMP/el-terms.saved" "$ELP/terms.block.txt"
mv "$ELP/words.block.txt" "$TMP/el-words.saved"
el_scan "$TMP/el-word"
expect_status 2 "lists: strict mode, word list missing, scan"
expect_out "words.block.txt is missing" "lists: strict mode, word list missing, message"
# a link whose target is gone is an error in every mode
ln -s "$TMP/el-gone" "$ELP/words.block.txt"
el_scan "$TMP/el-word"
expect_status 2 "lists: strict mode, word list a dangling link"
rm -f "$ELP/words.block.txt"
git -C "$EL" config --unset skadia.guard.strict
ln -s "$TMP/el-gone" "$ELP/words.block.txt"
el_scan "$TMP/el-word"
expect_status 2 "lists: word list a dangling link outside strict mode"
expect_out "words.block.txt is a link to a missing file" "lists: dangling link, message"
rm -f "$ELP/words.block.txt"
mv "$TMP/el-words.saved" "$ELP/words.block.txt"
git -C "$EL" config skadia.guard.strict true
# an empty word list next to a term list with entries is a valid set
: > "$TMP/el-words.empty"
cp -p "$ELP/words.block.txt" "$TMP/el-words.saved"
cp "$TMP/el-words.empty" "$ELP/words.block.txt"
seal_lists "$EL"
el_scan "$TMP/el-term"
expect_status 1 "lists: strict mode, empty word list, listed term"
cp -p "$TMP/el-words.saved" "$ELP/words.block.txt"
seal_lists "$EL"
el_scan "$TMP/el-word"
expect_status 1 "lists: control, listed word"
# a compiled list that lost its body is compiled again
el_scan "$TMP/el-term"
head -2 "$ELP/compiled/terms.txt" > "$TMP/el-cut"
cat "$TMP/el-cut" > "$ELP/compiled/terms.txt"
el_scan "$TMP/el-term"
expect_status 1 "lists: truncated compiled term list, listed term"
# a compiled list replaced by an empty one with its header
head -1 "$ELP/compiled/words.txt" > "$TMP/el-cut"
cat "$TMP/el-cut" > "$ELP/compiled/words.txt"
el_scan "$TMP/el-word"
expect_status 1 "lists: compiled word list without body, listed word"
# a source edited without a change of size or modification time
EL_NEW="$(printf 'Qorlak %s' Basin)"
printf 'about %s\n' "$EL_NEW" > "$TMP/el-new"
touch -r "$ELP/terms.block.txt" "$TMP/el-stamp"
sed "s/^$PT_A\$/$EL_NEW/" "$ELP/terms.block.txt" > "$TMP/el-edit"
cat "$TMP/el-edit" > "$ELP/terms.block.txt"
touch -r "$TMP/el-stamp" "$ELP/terms.block.txt"
# (an intended edit: sealed again, so the compile step is what decides)
seal_lists "$EL"
el_scan "$TMP/el-new"
expect_status 1 "lists: same-size source edit with the old time, new term"
el_scan "$TMP/el-term"
expect_status 0 "lists: same-size source edit with the old time, removed term"

# Change the source just after the checksum is computed, then put the
# sealed bytes back. Neither the current scan nor the cache may use the edit.
ESNAP="$TMP/ec-snapshot"
new_repo "$ESNAP"
strict_setup "$ESNAP"
ESRC="$ESNAP/.git/skadia-guard/private"
cp "$ESRC/terms.block.txt" "$TMP/es-saved"
printf 'notes on %s\n' "$PT_A" > "$TMP/es-text"
ES_OTHER="$(printf 'zadon%s' crest)"
printf '%s\n' "$ES_OTHER" > "$TMP/es-other"
mkdir "$TMP/es-switch"
cat > "$TMP/es-switch/cksum" <<'EOF'
#!/bin/sh
"$ES_CKSUM" "$@" || exit 3
case "$*" in
    *terms.block.txt*) cp "$ES_EDIT" "$ES_ORIGINAL" || exit 4 ;;
esac
EOF
chmod +x "$TMP/es-switch/cksum"
es_term() {
    run_in "$ESNAP" "$@" "$KIT/guard-scan" --text-file "$TMP/es-text" --profile commit-message --format tsv
    expect_status 1 "snapshot: sealed term ($es_stage)"
    expect_out "private-term${TAB}privacy${TAB}text${TAB}private term (\"$PT_A_LC\"): 1:notes on $PT_A" "snapshot: rule and text ($es_stage)"
}
es_stage=during
es_term env PATH="$TMP/es-switch:$PATH" ES_CKSUM="$(command -v cksum)" ES_EDIT="$TMP/es-other" ES_ORIGINAL="$ESRC/terms.block.txt"
if cmp -s "$TMP/es-other" "$ESRC/terms.block.txt"; then ok; else bad "snapshot: source edit did not run"; fi
run_in "$ESNAP" "$KIT/guard-scan" --check-env
expect_status 2 "snapshot: the changed source conflicts with the seal"
expect_out "private list terms.block.txt differs from the seal" "snapshot: changed source named"
cp "$TMP/es-saved" "$ESRC/terms.block.txt"
run_in "$ESNAP" "$KIT/guard-scan" --check-seal
expect_status 0 "snapshot: restored source matches seal"
run_in "$ESNAP" "$KIT/guard-scan" --check-env
expect_status 0 "snapshot: restored environment"
es_stage=restored
es_term
run_in "$ESNAP" "$KIT/guard-scan" --text-file "$TMP/es-other" --profile commit-message
expect_status 0 "snapshot: transient term never cached"

# Replacing the newly published file must not affect the scan or get
# that replacement's checksum recorded as the result of compilation.
mv "$ESRC/compiled" "$ESRC/first-cache"
mkdir "$TMP/es-publish"
cat > "$TMP/es-publish/mv" <<'EOF'
#!/bin/sh
"$ES_MV" "$@" || exit 3
for arg do
    if [ "$arg" = "$ES_PUBLIC" ]; then
        head -1 "$arg" > "$ES_MARK" && cp "$ES_MARK" "$arg" || exit 4
    fi
done
EOF
chmod +x "$TMP/es-publish/mv"
es_stage=publishing
es_term env PATH="$TMP/es-publish:$PATH" ES_MV="$(command -v mv)" ES_PUBLIC="$ESRC/compiled/terms.txt" \
    ES_MARK="$TMP/es-mark"
if cmp -s "$TMP/es-mark" "$ESRC/compiled/terms.txt"; then ok; else bad "snapshot: published file not replaced"; fi
es_stage=recovery
es_term
if cmp -s "$ESRC/first-cache/terms.txt" "$ESRC/compiled/terms.txt"; then ok; else bad "snapshot: accepted replacement"; fi

# A NUL must fail before sealing or compiling, including an allow entry.
for en_file in words.block.txt terms.block.txt terms.allow.txt paths.block.txt zones.tsv; do
    en_repo="$TMP/ec-nul-$en_file"
    new_repo "$en_repo"
    strict_setup "$en_repo"
    en_dir="$en_repo/.git/skadia-guard/private"
    cp "$en_dir/lists.seal" "$TMP/en-seal"
    cp "$en_dir/$en_file" "$TMP/en-good"
    printf 'firstword\n%s\0\n' "$PW_A" > "$en_dir/$en_file"
    for en_action in --seal-lists --check-seal --check-env; do
        run_in "$en_repo" "$KIT/guard-scan" "$en_action"
        expect_status 2 "source NUL: $en_action $en_file"
        expect_out "$en_file:2: NUL" "source NUL: filename and line ($en_action $en_file)"
        expect_no_out "$PW_A" "source NUL: no entry ($en_action $en_file)"
        if cmp -s "$TMP/en-seal" "$en_dir/lists.seal" && [ ! -e "$en_dir/compiled" ]; then
            ok
        else
            bad "source NUL: modified seal or cache ($en_action $en_file)"
        fi
    done
    cp "$TMP/en-good" "$en_dir/$en_file"
    run_in "$en_repo" "$KIT/guard-scan" --check-env
    expect_status 0 "source NUL: restored $en_file"
done
printf 'note %s\n' "$PW_A" > "$TMP/en-msg"
run_in "$en_repo" "$KIT/guard-scan" --format tsv --profile commit-message --text-file "$TMP/en-msg"
expect_status 1 "source NUL: intact word blocked"
expect_out "private-word${TAB}privacy${TAB}text${TAB}private word (\"$PW_A\"): 1:note $PW_A" "source NUL: intact word and line"
run_in "$en_repo" "$KIT/guard-scan" --profile commit-message --text-file "$en_repo/README.md"
expect_status 0 "source NUL: plain text"

# ---------------------------------------------------------------------------
# Staged scan: git diff must succeed (exit 0), exit 1 is not "differences"
# ---------------------------------------------------------------------------
ED="$TMP/ec-diffexit"
new_repo "$ED"
printf 'p %s\n' "$HOME_PATH" > "$ED/notes.txt"
git -C "$ED" add notes.txt
mkdir -p "$TMP/ec-gitwrap"
ED_GIT="$(command -v git)"
cat > "$TMP/ec-gitwrap/git" <<WRAP
#!/bin/sh
# the staged diff of the scan engine fails with exit 1 and no output
case " \$* " in
    *" diff --cached --raw "*) exit 1 ;;
esac
exec "$ED_GIT" "\$@"
WRAP
chmod +x "$TMP/ec-gitwrap/git"
run_in "$ED" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "staged scan: control, local path"
run_in "$ED" env PATH="$TMP/ec-gitwrap:$PATH" "$KIT/guard-scan" --staged --format tsv
expect_status 2 "staged scan: git diff exit 1 is an engine error"
expect_out "git diff --cached' failed" "staged scan: git diff exit 1, message"

# ---------------------------------------------------------------------------
# GIT_CONFIG in the environment must not hide the effective configuration
# ---------------------------------------------------------------------------
EG="$TMP/ec-gitconfig"
new_repo "$EG"
strict_setup "$EG"
: > "$TMP/ec-empty.cfg"
printf 'plain words\n' > "$TMP/eg-plain"
run_in "$EG" env GIT_CONFIG="$TMP/ec-empty.cfg" GIT_CONFIG_COUNT=1 \
    GIT_CONFIG_KEY_0=skadia.guard.allowedEmail GIT_CONFIG_VALUE_0=other@example.com \
    "$KIT/guard-scan" --text-file "$TMP/eg-plain" --profile commit-message
expect_status 2 "GIT_CONFIG: a guard key given in the environment is still refused"
expect_out "is set on the command line" "GIT_CONFIG: guard key override, message"
git -C "$EG" config skadia.guard.installRecord "test record"
run_in "$EG" env GIT_CONFIG="$TMP/ec-empty.cfg" GIT_CONFIG_COUNT=1 \
    GIT_CONFIG_KEY_0=core.hooksPath GIT_CONFIG_VALUE_0="$TMP/elsewhere" \
    "$KIT/guard-scan" --text-file "$TMP/eg-plain" --profile commit-message
expect_status 2 "GIT_CONFIG: a hooks path given in the environment is still refused"
expect_out "core.hooksPath is set" "GIT_CONFIG: hooks path override, message"
git -C "$EG" config --unset skadia.guard.installRecord
# a comment character set for the repository still applies to messages
git -C "$EG" config core.commentChar ';'
printf 'title\n; about %s\n' "$PT_A" > "$TMP/eg-msg"
run_in "$EG" env GIT_CONFIG="$TMP/ec-empty.cfg" "$KIT/guard-scan" --text-file "$TMP/eg-msg" --profile commit-message
expect_status 0 "GIT_CONFIG: comment lines by the repository's comment character are skipped"
git -C "$EG" config --unset core.commentChar

# ---------------------------------------------------------------------------
# Lookups of tracked configuration: a git failure is not "absent"
# ---------------------------------------------------------------------------
# A git stand-in that fails (exit 128, an error line) for calls whose
# arguments match the glob in EC_FAILON and runs git for every other call.
mkdir -p "$TMP/ec-failgit"
cat > "$TMP/ec-failgit/git" <<WRAP
#!/bin/sh
case " \$* " in
    \$EC_FAILON) echo "fatal: simulated failure" >&2; exit 128 ;;
esac
exec "$ED_GIT" "\$@"
WRAP
chmod +x "$TMP/ec-failgit/git"
cat > "$TMP/ec-failgit/git-err1" <<WRAP
#!/bin/sh
case " \$* " in
    \$EC_FAILON) echo "error: simulated failure" >&2; exit 1 ;;
esac
exec "$ED_GIT" "\$@"
WRAP
chmod +x "$TMP/ec-failgit/git-err1"
mkdir -p "$TMP/ec-failgit1"
cp "$TMP/ec-failgit/git-err1" "$TMP/ec-failgit1/git"
EK="$TMP/ec-lookup"
new_repo "$EK"
mkdir -p "$EK/.githooks"
printf 'docs/\n' > "$EK/.githooks/opaque-run-allowlist-paths.txt"
printf '# gitleaks configuration\n' > "$EK/.gitleaks.toml"
git -C "$EK" add .githooks .gitleaks.toml
git -C "$EK" commit -q --no-verify -m "data files"
printf 'plain\n' > "$EK/plain.txt"
git -C "$EK" add plain.txt
printf 'plain words\n' > "$TMP/ek-plain"
run_in "$EK" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "lookup: control, staged scan"
# the data file of the staged change cannot be looked up
run_in "$EK" env PATH="$TMP/ec-failgit:$PATH" EC_FAILON='*.githooks/*' "$KIT/guard-scan" --staged --format tsv
expect_status 2 "lookup: staged data file lookup fails"
expect_out "cannot look up .githooks/" "lookup: staged data file lookup fails, message"
run_in "$EK" "$KIT/guard-scan" --text-file "$TMP/ek-plain" --profile public-body
expect_status 0 "lookup: control, text with the committed secret-scan configuration"
# the committed secret-scan configuration cannot be looked up
run_in "$EK" env PATH="$TMP/ec-failgit:$PATH" EC_FAILON='*.gitleaks.toml*' \
    "$KIT/guard-scan" --text-file "$TMP/ek-plain" --profile public-body
expect_status 2 "lookup: secret-scan configuration lookup fails"
expect_out "cannot look up .gitleaks.toml" "lookup: secret-scan configuration lookup fails, message"
# HEAD cannot be resolved (an error, not an unborn branch)
run_in "$EK" env PATH="$TMP/ec-failgit1:$PATH" EC_FAILON='*HEAD^{commit}*' \
    "$KIT/guard-scan" --text-file "$TMP/ek-plain" --profile public-body
expect_status 2 "lookup: HEAD lookup fails"
expect_out "cannot resolve HEAD" "lookup: HEAD lookup fails, message"
# an unborn branch is no error
EU="$TMP/ec-unborn"
mkdir -p "$EU"
git -C "$EU" init -q
run_in "$EU" "$KIT/guard-scan" --text-file "$TMP/ek-plain" --profile public-body
expect_status 0 "lookup: unborn branch, text"

# A failed probe must not select the outside-repository text rules.
ec_fail_scan() {
    local repo="$1" match="$2" message="$3" label="$4"
    shift 4
    : > "$TMP/ec-unexpected"
    run_in "$repo" env PATH="$TMP/ec-failgit:$TMP/glstub:$PATH" EC_FAILON="$match" \
        GL_STUB_LOG="$TMP/ec-unexpected" "$KIT/guard-scan" "$@"
    expect_status 2 "$label"
    expect_out "$message" "$label, diagnostic"
    [ ! -s "$TMP/ec-unexpected" ] && ok || bad "$label: scanner was invoked"
}
run_in "$EC" "$KIT/guard-scan" --format tsv --profile public-body --text-file "$TMP/ec-msg"
expect_status 1 "discovery: listed term in a strict repository"
expect_out "private-term${TAB}privacy${TAB}text${TAB}private term (\"$PT_A_LC\")" "discovery: strict text rule"
for ec_probe in --is-inside-work-tree --git-dir; do
    ec_fail_scan "$EC" "*rev-parse $ec_probe *" "cannot determine the repository" \
        "discovery: $ec_probe fails on text" --profile public-body --text-file "$TMP/ec-msg"
    ec_fail_scan "$EC" "*rev-parse $ec_probe *" "cannot determine the repository" \
        "discovery: $ec_probe fails on environment check" --check-env
done
mkdir "$TMP/ec-recheck"
cat > "$TMP/ec-recheck/git" <<WRAP
#!/bin/sh
case " \$* " in
    *" rev-parse --git-common-dir "*) [ -n "\$GIT_DIR" ] || exit 128 ;;
esac
exec "$ED_GIT" "\$@"
WRAP
chmod +x "$TMP/ec-recheck/git"
run_in "$EC" env GIT_DIR=.git PATH="$TMP/ec-recheck:$PATH" "$KIT/guard-scan" --check-env
expect_status 2 "discovery: failed worktree ownership check"
expect_out "cannot check the repository of the work tree" "discovery: ownership check diagnostic"
run_in "$TMP/ec-outside" "$KIT/guard-scan" --format tsv --profile commit-message --text-file "$TMP/ec-msg"
expect_status 0 "discovery: outside a repository, no private list"
printf 'about %s\n' "$HOME_PATH" > "$TMP/ec-path"
run_in "$TMP/ec-outside" "$KIT/guard-scan" --format tsv --profile commit-message --text-file "$TMP/ec-path"
expect_status 1 "discovery: outside a repository, local path"
expect_out "local-path${TAB}privacy${TAB}text${TAB}local/private detail: 1:" "discovery: generic text rule"
run_in "$TMP/ec-outside" "$KIT/guard-scan" --check-env
expect_status 2 "discovery: environment check requires a repository"
expect_out "cannot determine the repository" "discovery: environment check diagnostic"
ec_fail_scan "$TMP/ec-outside" '*rev-parse *' "cannot determine the repository" \
    "discovery: both probes fail without an absence diagnostic" --profile public-body --text-file "$TMP/ec-plain"

# An unavailable comparison must not silently change which values count
# as already public. The absence of a remote branch is still legitimate.
ED_BASE="$TMP/ec-default"
new_repo "$ED_BASE"
priv_setup "$ED_BASE"
printf 'about %s\n' "$PT_A" > "$ED_BASE/notes"
git -C "$ED_BASE" add notes && git -C "$ED_BASE" commit -qm base
printf 'again %s\n' "$PT_A" >> "$ED_BASE/notes"
git -C "$ED_BASE" add notes
ed_index=$(git -C "$ED_BASE" ls-files --stage)
run_in "$ED_BASE" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "discovery: no default branch"
expect_out "private-term${TAB}privacy${TAB}staged${TAB}private term (\"$PT_A_LC\") in notes:2:" "discovery: no default, term location"
git -C "$ED_BASE" update-ref refs/remotes/origin/main HEAD
run_in "$ED_BASE" "$KIT/guard-scan" --format tsv --staged
expect_status 0 "discovery: known value on default branch"
expect_out "1 private match(es) suppressed" "discovery: suppression count"
run_in "$ED_BASE" env GIT_CONFIG_GLOBAL=/dev/null "$KIT/guard-scan" --format tsv --staged
expect_status 0 "discovery: unset optional user.email"
ed_unrelated=$(git -C "$ED_BASE" commit-tree -m independent 'HEAD^{tree}')
run_in "$ED_BASE" "$KIT/guard-scan" --format tsv --staged --default-tip "$ed_unrelated"
expect_status 1 "discovery: no common ancestor"
expect_out "private-term${TAB}privacy${TAB}staged${TAB}private term (\"$PT_A_LC\") in notes:2:" "discovery: unrelated history cannot suppress"
mkdir "$TMP/ec-notice"
cat > "$TMP/ec-notice/git" <<WRAP
#!/bin/sh
"$ED_GIT" "\$@" || exit \$?
case " \$* " in *" rev-parse -q --verify "*) echo "lookup warning" >&2 ;; esac
WRAP
chmod +x "$TMP/ec-notice/git"
run_in "$ED_BASE" env PATH="$TMP/ec-notice:$PATH" "$KIT/guard-scan" --format tsv --staged
expect_status 0 "discovery: diagnostic after a successful ref lookup"
expect_out "1 private match(es) suppressed" "discovery: ref lookup kept its object id"
for ed_probe in user.email refs/remotes/origin/HEAD refs/remotes/origin/main 'HEAD^{commit}' merge-base; do
    case "$ed_probe" in
        user.email) ed_error="cannot read user.email" ;;
        merge-base) ed_error="cannot determine the merge base" ;;
        *) ed_error="cannot resolve ${ed_probe%%^*}" ;;
    esac
    run_in "$ED_BASE" env PATH="$TMP/ec-failgit:$PATH" EC_FAILON="* $ed_probe*" "$KIT/guard-scan" --format tsv --staged
    expect_status 2 "discovery: $ed_probe failed"
    expect_out "$ed_error" "discovery: $ed_probe diagnostic"
    [ "$(git -C "$ED_BASE" ls-files --stage)" = "$ed_index" ] && ok || bad "discovery: $ed_probe changed the index"
done

# The main checkout alone holds this pattern. An incomplete listing or
# dangling copy must not silently turn the union into an empty set.
EW_MAIN="$TMP/ec-main tree"
EW_LINK="$TMP/ec-linked"
new_repo "$EW_MAIN"
git -C "$EW_MAIN" worktree add -q -b linked "$EW_LINK"
mkdir "$EW_MAIN/.githooks"
EW_PATTERNS="$EW_MAIN/.githooks/private-patterns.local.re"
printf 'zzsynthetic[0-9]+valley\n' > "$EW_PATTERNS"
printf 'about zzsynthetic42valley\n' > "$TMP/ew-msg"
run_in "$EW_LINK" "$KIT/guard-scan" --format tsv --profile public-body --text-file "$TMP/ew-msg"
expect_status 1 "discovery: pattern in main checkout"
expect_out "private-pattern${TAB}privacy${TAB}text${TAB}local private pattern: 1:" "discovery: pattern rule and line"
run_in "$EW_LINK" "$KIT/guard-scan" --profile public-body --text-file "$TMP/ec-plain"
expect_status 0 "discovery: clean text in linked worktree"
ec_fail_scan "$EW_LINK" '*worktree list --porcelain*' "cannot determine the main worktree" \
    "discovery: failed worktree list" --profile public-body --text-file "$TMP/ew-msg"
mkdir "$TMP/ew-cut"
cat > "$TMP/ew-cut/git" <<WRAP
#!/bin/sh
case " \$* " in
    *" worktree list "*) printf 'worktree %s\\000' "\$EW_MAIN"; exit "\$EW_RC" ;;
esac
exec "$ED_GIT" "\$@"
WRAP
chmod +x "$TMP/ew-cut/git"
for ew_rc in 0 128; do
    run_in "$EW_LINK" env PATH="$TMP/ew-cut:$PATH" EW_MAIN="$EW_MAIN" EW_RC="$ew_rc" "$KIT/guard-scan" --check-env
    expect_status 2 "discovery: incomplete worktree list, exit $ew_rc"
    expect_out "cannot determine the main worktree" "discovery: incomplete listing diagnostic"
done
mv "$EW_PATTERNS" "$TMP/ew-saved"
ln -s "$TMP/ew-missing" "$EW_PATTERNS"
run_in "$EW_LINK" "$KIT/guard-scan" --check-env
expect_status 2 "discovery: dangling legacy pattern link"
expect_out "legacy pattern file is a link to a missing file" "discovery: dangling link diagnostic"
[ -L "$EW_PATTERNS" ] && [ ! -e "$TMP/ew-missing" ] && ok || bad "discovery: dangling link was changed"
mv "$TMP/ew-saved" "$TMP/ew-missing"
run_in "$EW_LINK" "$KIT/guard-scan" --format tsv --profile public-body --text-file "$TMP/ew-msg"
expect_status 1 "discovery: restored legacy pattern link"
expect_out "private-pattern${TAB}privacy${TAB}text${TAB}" "discovery: restored pattern rule"

# Before the first commit, the scanner must receive the validated index
# policy, including the ignore file, even when called from a subdirectory.
priv_setup "$EU"
git -C "$EU" config skadia.guard.allowedEmail dev@example.com
git -C "$EU" config skadia.guard.strict true
seal_lists "$EU"
mkdir "$EU/sub"
printf '# indexed config\n' > "$EU/.gitleaks.toml"
printf '# indexed ignores\n' > "$EU/.gitleaksignore"
git -C "$EU" add .gitleaks.toml .gitleaksignore
printf '# worktree config\n' > "$EU/.gitleaks.toml"
printf '# worktree ignores\n' > "$EU/.gitleaksignore"
eu_scan() {
    : > "$TMP/eu-log"
    run_in "$1" env PATH="$TMP/glstub:$PATH" GL_STUB_CFG="$TMP/eu-log" \
        "$KIT/guard-scan" --profile public-body --text-file "$TMP/ek-plain"
}
for eu_dir in "$EU" "$EU/sub"; do
    eu_scan "$eu_dir"
    expect_status 0 "lookup: first commit, text from ${eu_dir##*/}"
    grep -Fxq '# indexed config' "$TMP/eu-log" && ok || bad "lookup: scanner needs the index configuration"
    grep -Fxq '# indexed ignores' "$TMP/eu-log" && ok || bad "lookup: scanner needs the index ignore file"
    if grep -Fq '# worktree' "$TMP/eu-log"; then bad "lookup: scanner got worktree policy"; else ok; fi
done
ec_fail_scan "$EU" '* show-ref *' "cannot resolve HEAD" "lookup: cannot confirm unborn branch" \
    --profile public-body --text-file "$TMP/ek-plain"
# A branch naming an unavailable commit is not unborn. Both lookups
# return 1 from rev-parse --quiet on the affected git versions.
eu_ref=$(git -C "$EU" symbolic-ref HEAD)
eu_missing=$(printf '%040d' 42)
printf '%s\n' "$eu_missing" > "$EU/.git/$eu_ref"
run_in "$EU" "$KIT/guard-scan" --check-env
expect_status 2 "lookup: missing commit, environment check"
expect_out "cannot resolve HEAD" "lookup: missing commit diagnostic"
eu_scan "$EU"
expect_status 2 "lookup: missing commit, public text"
expect_out "cannot resolve HEAD" "lookup: missing commit diagnostic on text"
[ ! -s "$TMP/eu-log" ] && ok || bad "lookup: missing commit reached the scanner"
[ "$(cat "$EU/.git/$eu_ref")" = "$eu_missing" ] && [ "$(git -C "$EU" show :.gitleaks.toml)" = "# indexed config" ] \
    && ok || bad "lookup: missing commit changed the branch or policy"

# The text scanner can use a policy from a different commit. Give each
# commit a unique rule and a different ignore file. The scanner reports
# the selected rule only when its input and ignore file agree.
EGP="$TMP/ec-policy"
new_repo "$EGP"
egp_empty=$(git -C "$EGP" rev-parse HEAD)
for egp_id in amber violet; do
    printf '[[rules]]\nid = "%s"\nregex = "zz%smarker"\n' "$egp_id" "$egp_id" > "$EGP/.gitleaks.toml"
    printf '1:%s:2\n' "$egp_id" > "$EGP/.gitleaksignore"
    git -C "$EGP" add .gitleaks.toml .gitleaksignore
    git -C "$EGP" commit -q -m "$egp_id"
done
egp_a=$(git -C "$EGP" rev-parse HEAD^)
egp_b=$(git -C "$EGP" rev-parse HEAD)
EGA="$TMP/ec-amber"
git -C "$EGP" worktree add -q --detach "$EGA" "$egp_a"
mkdir "$TMP/egp-bin"
cat > "$TMP/egp-bin/gitleaks" <<'EOF'
#!/bin/sh
set -eu
[ "$*" != "dir --ignore-gitleaks-allow --help" ] || exit 0
echo called >> "$EGP_LOG"
while [ "$#" -gt 1 ]; do
    case "$1" in
        --config) cfg=$2; shift ;;
        --gitleaks-ignore-path) ign=$2; shift ;;
        --report-path) rep=$2; shift ;;
    esac
    shift
done
id=$(sed -n 's/^id = "\(.*\)"$/\1/p' "$cfg")
[ -n "$id" ] && grep -Fxq "1:$id:2" "$ign/.gitleaksignore" || exit 3
grep -Fq "zz${id}marker" "$1/1" || exit 0
printf '%s\t"1"\t1\n' "$id" > "$rep"
exit 99
EOF
chmod +x "$TMP/egp-bin/gitleaks"
egp_scan() {
    local dir=$1
    shift
    : > "$TMP/egp-log"
    run_in "$dir" env PATH="$TMP/egp-bin:$PATH" EGP_LOG="$TMP/egp-log" \
        "$KIT/guard-scan" --format tsv --profile commit-message --gitleaks "$@"
}
for egp_dir in "$EGP" "$EGA"; do
    if [ "$egp_dir" = "$EGP" ]; then
        egp_tip=$egp_a; egp_rule=amber; egp_other=violet
    else
        egp_tip=$egp_b; egp_rule=violet; egp_other=amber
    fi
    printf 'zz%smarker\n' "$egp_rule" > "$TMP/egp-text"
    printf 'msg\0\0\0zz%smarker\n\0' "$egp_rule" > "$TMP/egp-rec"
    egp_scan "$egp_dir" --text-file "$TMP/egp-text"
    expect_status 0 "policy: $egp_rule absent at HEAD"
    egp_scan "$egp_dir" --gitleaks-policy "$egp_tip" --text-file "$TMP/egp-text"
    expect_status 1 "policy: $egp_rule from another commit"
    expect_out "gitleaks:$egp_rule${TAB}secret${TAB}text${TAB}" "policy: text rule from $egp_rule"
    egp_scan "$egp_dir" --records "$TMP/egp-rec" --gitleaks-policy "$egp_tip"
    expect_status 1 "policy: $egp_rule in records"
    expect_out "gitleaks:$egp_rule${TAB}secret${TAB}msg${TAB}" "policy: record rule from $egp_rule"
    printf 'zz%smarker\n' "$egp_other" > "$TMP/egp-text"
    egp_scan "$egp_dir" --text-file "$TMP/egp-text" --gitleaks-policy "$egp_tip"
    expect_status 0 "policy: $egp_other only at HEAD"
    egp_scan "$egp_dir" --text-file "$TMP/egp-text"
    expect_status 1 "policy: default configuration at HEAD"
    expect_out "gitleaks:$egp_other${TAB}secret${TAB}text${TAB}" "policy: rule at HEAD"
done
egp_refuse() {
    egp_scan "$EGP" --text-file "$TMP/egp-text" --gitleaks-policy "$1"
    expect_status 2 "policy: $2"
    expect_out "$2" "policy: error for $1"
    [ ! -s "$TMP/egp-log" ] && ok || bad "policy: $1 reached scanner"
}
git -C "$EGP" tag -a -m annotated annotated
for egp_bad in '' HEAD "${egp_a:0:12}" "$egp_a^" "$(git -C "$EGP" rev-parse HEAD:README.md)" \
    "$(git -C "$EGP" rev-parse annotated)" "$(printf '%040d' 17)"; do
    egp_refuse "$egp_bad" "--gitleaks-policy needs a full commit ID"
done
: > "$TMP/egp-none"
egp_scan "$EGP" --records "$TMP/egp-none" --gitleaks-policy "$(printf '%040d' 17)"
expect_status 2 "policy: missing commit with no records"
expect_out "--gitleaks-policy needs a full commit ID" "policy: validate before skipping empty input"
[ ! -s "$TMP/egp-log" ] && ok || bad "policy: empty input reached scanner"
run_in "$EGP" "$KIT/guard-scan" --profile public-body --text-file "$TMP/egp-text" --gitleaks-policy "$egp_b"
expect_status 2 "policy: explicit scanner flag required"
expect_out "--gitleaks-policy needs --gitleaks" "policy: missing flag"
run_in "$EGP" "$KIT/guard-scan" --staged --gitleaks --gitleaks-policy "$egp_a"
expect_status 2 "policy: staged scan refused"
expect_out "--gitleaks needs --text-file or --records" "policy: text modes only"
run_in "$EGP" env PATH="$TMP/glstub:$PATH" GL_STUB_CFG="$TMP/egp-default" "$KIT/guard-scan" \
    --profile public-body --text-file "$TMP/egp-text" --gitleaks --gitleaks-policy "$egp_empty"
expect_status 0 "policy: absent optional files"
run_in "$EGP" cat "$TMP/egp-default"
expect_out "useDefault = true" "policy: default rules"
expect_no_out ".gitleaksignore" "policy: no inherited ignores"
priv_setup "$EGP"
seal_lists "$EGP"
git -C "$EGP" config skadia.guard.allowedEmail dev@example.com
git -C "$EGP" config skadia.guard.strict true
egp_refuse "$egp_empty" "strict mode: .gitleaks.toml is missing in $egp_empty"
for egp_file in .gitleaks.toml .gitleaksignore; do
    egp_blob=$(git -C "$EGP" rev-parse "$egp_a:$egp_file")
    run_in "$EGP" env PATH="$TMP/ec-failgit:$TMP/egp-bin:$PATH" EC_FAILON="*cat-file blob $egp_blob *" \
        EGP_LOG="$TMP/egp-log" "$KIT/guard-scan" --gitleaks --profile commit-message --text-file "$TMP/egp-text" --gitleaks-policy "$egp_a"
    expect_status 2 "policy: $egp_file read fails"
    expect_out "cannot read $egp_file from $egp_a" "policy: failed blob"
    [ ! -s "$TMP/egp-log" ] && ok || bad "policy: failed read reached scanner"
done
egp_link=$(printf 'README.md' | git -C "$EGP" hash-object -w --stdin)
git -C "$EGP" update-index --cacheinfo "120000,$egp_link,.gitleaksignore"
git -C "$EGP" commit -q -m link
egp_bad=$(git -C "$EGP" rev-parse HEAD)
egp_refuse "$egp_bad" ".gitleaksignore in $egp_bad is not a regular file (mode 120000)"
git -C "$EGP" update-index --cacheinfo "160000,$egp_a,.gitleaks.toml"
git -C "$EGP" commit -q -m gitlink
egp_bad=$(git -C "$EGP" rev-parse HEAD)
egp_refuse "$egp_bad" ".gitleaks.toml in $egp_bad is not a regular file (mode 160000)"
egp_scan "$EGP" --text-file "$TMP/egp-text" --gitleaks-policy "$egp_a"
expect_status 1 "policy: strict mode ignores unusable HEAD and index files"
expect_out "gitleaks:amber${TAB}secret${TAB}text${TAB}" "policy: strict scan uses the named commit"

# ---------------------------------------------------------------------------
# Strict mode: the own address in file content comes from allowedEmail only
# ---------------------------------------------------------------------------
EM="$TMP/ec-ownmail"
new_repo "$EM"
strict_setup "$EM"
EM_ADDR="zq.walker@$(printf 'zz-invented-mail').$(printf 'o%s' rg)"
printf 'contact %s\n' "$EM_ADDR" > "$EM/contact.txt"
git -C "$EM" add contact.txt
run_in "$EM" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "own address: control, address in a file"
run_in "$EM" env GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=user.email GIT_CONFIG_VALUE_0="$EM_ADDR" \
    "$KIT/guard-scan" --staged --format tsv
expect_status 1 "own address: strict mode, user.email for one command does not exempt it"
printf 'contact dev@example.com\n' > "$EM/contact.txt"
git -C "$EM" add contact.txt
git -C "$EM" config skadia.guard.allowedEmail "dev@zz-allowed.invalid"
git -C "$EM" config --add skadia.guard.allowedEmail "$EM_ADDR"
printf 'contact %s\n' "$EM_ADDR" > "$EM/contact.txt"
git -C "$EM" add contact.txt
run_in "$EM" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "own address: strict mode, an allowedEmail entry is exempt"
git -C "$EM" config --replace-all skadia.guard.allowedEmail "not an address"
run_in "$EM" "$KIT/guard-scan" --staged --format tsv
expect_status 2 "own address: strict mode, a malformed allowedEmail entry"
printf 'plain words\n' > "$TMP/em-body"
git -C "$EM" config --unset-all skadia.guard.allowedEmail
for em_mode in missing malformed empty multiline; do
    em_reason="holds an entry that is not an e-mail address"
    case "$em_mode" in
        missing) em_reason="is not set" ;;
        malformed) git -C "$EM" config skadia.guard.allowedEmail "no address" ;;
        empty) git -C "$EM" config skadia.guard.allowedEmail "$EM_ADDR"
               git -C "$EM" config --add skadia.guard.allowedEmail "" ;;
        multiline) git -C "$EM" config --replace-all skadia.guard.allowedEmail "$EM_ADDR"$'\n'dev@example.com ;;
    esac
    run_in "$EM" "$KIT/guard-scan" --check-env
    expect_status 2 "strict address: $em_mode, environment check"
    expect_out "strict mode: skadia.guard.allowedEmail $em_reason" "strict address: $em_mode, diagnostic"
    run_in "$EM" "$KIT/guard-scan" --profile public-body --text-file "$TMP/em-body"
    expect_status 2 "strict address: $em_mode, plain body"
    expect_out "strict mode: skadia.guard.allowedEmail $em_reason" "strict address: $em_mode, body diagnostic"
    run_in "$EM" "$KIT/guard-scan" --profile public-body --text-file "$TMP/em-body" --report "$EM/.git/skadia-guard/$em_mode"
    expect_status 2 "strict address: $em_mode, report"
    if [ ! -e "$EM/.git/skadia-guard/$em_mode" ]; then ok; else bad "strict address: $em_mode wrote a report"; fi
done
git -C "$EM" config --replace-all skadia.guard.allowedEmail dev@example.com
git -C "$EM" config --add skadia.guard.allowedEmail "$EM_ADDR"
run_in "$EM" "$KIT/guard-scan" --check-env
expect_status 0 "strict address: valid identities"
run_in "$EM" "$KIT/guard-scan" --profile public-body --text-file "$TMP/em-body"
expect_status 0 "strict address: plain body"
printf 'contact %s\n' "$EM_ADDR" > "$TMP/em-body"
run_in "$EM" "$KIT/guard-scan" --profile public-body --text-file "$TMP/em-body"
expect_status 0 "strict address: second address allowed in text"
git -C "$EM" config --replace-all skadia.guard.allowedEmail dev@example.com
run_in "$EM" "$KIT/guard-scan" --profile public-body --text-file "$TMP/em-body" --format tsv
expect_status 1 "strict address: other address blocked"
expect_out "email${TAB}privacy${TAB}text${TAB}e-mail address: 1:contact $EM_ADDR" "strict address: blocked line"
mkdir "$TMP/em-fail"
cat > "$TMP/em-fail/git" <<'EOF'
#!/bin/sh
case "$*" in
    *"--get-all skadia.guard.allowedEmail") "$EM_GIT" "$@"; exit 3 ;;
esac
exec "$EM_GIT" "$@"
EOF
chmod +x "$TMP/em-fail/git"
run_in "$EM" env EM_GIT="$(command -v git)" PATH="$TMP/em-fail:$PATH" "$KIT/guard-scan" --check-env
expect_status 2 "strict address: failed read after a valid address"
expect_out "cannot read skadia.guard.allowedEmail (git config exit 3)" "strict address: read error"

# ---------------------------------------------------------------------------
# The override for new local-only paths names what it lets through
# ---------------------------------------------------------------------------
EP="$TMP/ec-privadd"
new_repo "$EP"
mkdir -p "$EP/$PRIV"
printf 'x\n' > "$EP/$PRIV/demo"
printf 'y\n' > "$EP/$PRIV/demo2"
git -C "$EP" add -f "$PRIV/demo" "$PRIV/demo2"
run_in "$EP" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "private path add: control"
run_in "$EP" env SKADIA_ALLOW_PRIVATE_PATH_ADDS=1 "$KIT/guard-scan" --staged --format tsv
expect_status 0 "private path add: override lets the paths through"
expect_out "SKADIA_ALLOW_PRIVATE_PATH_ADDS=1: 2 new local-only/private path(s) let through" "private path add: override notice with the count"
expect_out "    $PRIV/demo2" "private path add: override notice names the paths"

strict_setup "$EP"
tsv_in "$EP" "$KIT/guard-scan" --staged --redact --format tsv
expect_status 1 "private path add: redacted control"
expect_out "private-path-add${TAB}privacy${TAB}staged${TAB}" "private path add: control rule"
tsv_in "$EP" env SKADIA_ALLOW_PRIVATE_PATH_ADDS=1 "$KIT/guard-scan" --staged --redact --format tsv
expect_status 0 "private path add: redacted override"
if [ -z "$OUT" ]; then ok; else bad "private path add: unexpected redacted findings"; fi
OUT=$(cat "$TMP/stderr")
expect_out "SKADIA_ALLOW_PRIVATE_PATH_ADDS=1: 2 new local-only/private path(s) let through" "private path add: redacted count"
expect_no_out "$PRIV/" "private path add: redacted clean notice"
printf 'sample\n' > "$EP/$PRIV/$PW_A.txt"
git -C "$EP" add -f "$PRIV/$PW_A.txt"
tsv_in "$EP" env SKADIA_ALLOW_PRIVATE_PATH_ADDS=1 "$KIT/guard-scan" --staged --redact --format tsv
expect_status 1 "private path add: listed word still blocks"
expect_out "private-path${TAB}privacy${TAB}staged${TAB}private-path (privacy finding; details redacted)" "private path add: independent rule"
expect_no_out "$PW_A" "private path add: stdout hides the listed word"
OUT=$(cat "$TMP/stderr")
expect_out "SKADIA_ALLOW_PRIVATE_PATH_ADDS=1: 3 new local-only/private path(s) let through" "private path add: count with a listed word"
expect_no_out "$PRIV/" "private path add: stderr hides the path"
expect_no_out "$PW_A" "private path add: stderr hides the listed word"
run_in "$EP" env SKADIA_ALLOW_PRIVATE_PATH_ADDS=1 "$KIT/guard-scan" --staged --format tsv
expect_status 1 "private path add: local detail with independent block"
expect_out "private-path${TAB}privacy${TAB}staged${TAB}PRIVATE-PATH: $PRIV/$PW_A.txt" "private path add: blocked path"
expect_out "    $PRIV/$PW_A.txt" "private path add: local notice retains the path"

# ---------------------------------------------------------------------------
# Report files: unredacted only inside the guard's directory
# ---------------------------------------------------------------------------
ER="$TMP/ec-report"
new_repo "$ER"
printf 'p %s\n' "$HOME_PATH" > "$ER/notes.txt"
git -C "$ER" add notes.txt
run_in "$ER" "$KIT/guard-scan" --staged --report "$ER/report.txt"
expect_status 2 "report: unredacted report into the work tree is refused"
expect_out "must be redacted" "report: unredacted report into the work tree, message"
if [ ! -e "$ER/report.txt" ]; then ok; else bad "report: refused report was written"; fi
run_in "$ER" "$KIT/guard-scan" --staged --redact --report "$ER/report.txt"
expect_status 0 "report: redacted report into the work tree"
run_in "$ER" cat "$ER/report.txt"
expect_no_out "zzuser" "report: redacted report hides the local path"
mkdir -p "$ER/.git/skadia-guard/reports"
run_in "$ER" "$KIT/guard-scan" --staged --report "$ER/.git/skadia-guard/reports/r.txt"
expect_status 0 "report: unredacted report inside the guard directory"
# a link inside the guard directory that leads out of it does not count
mkdir -p "$TMP/ec-report-out"
ln -s "$TMP/ec-report-out" "$ER/.git/skadia-guard/out"
run_in "$ER" "$KIT/guard-scan" --staged --report "$ER/.git/skadia-guard/out/r.txt"
expect_status 2 "report: a link out of the guard directory is refused"

# Report destinations must not turn a file replacement into a move into
# a directory, or change permissions through a directory link.
ESAFE="$TMP/ec-storage"
new_repo "$ESAFE"
strict_setup "$ESAFE"
ESG="$ESAFE/.git/skadia-guard"
printf 'notes on %s\n' "$PT_A" > "$ESAFE/notes.txt"
git -C "$ESAFE" add notes.txt
mkdir "$ESAFE/destination"
chmod 755 "$ESAFE/destination"
ln -s "$ESAFE/destination" "$ESG/out"
mkdir "$ESG/dir"
for es_target in out dir; do
    run_in "$ESAFE" "$KIT/guard-scan" --staged --report "$ESG/$es_target"
    expect_status 2 "report: refuse final directory ($es_target)"
    expect_out "not a regular file: $ESG/$es_target" "report: name directory ($es_target)"
    expect_no_out "report written" "report: no success for directory ($es_target)"
    if [ -z "$(ls -A "$ESG/$es_target/")" ]; then ok; else bad "report: wrote into $es_target"; fi
done
mkdir "$ESAFE/shared"
chmod 755 "$ESAFE/shared"
ln -s "$ESAFE/shared" "$ESG/reports"
run_in "$ESAFE" "$KIT/guard-scan" --staged --report
expect_status 2 "report: linked default directory"
expect_out "guard directory: $ESG/reports" "report: name linked directory"
if [ "$(stat -c %a "$ESAFE/shared")" = 755 ] && [ -z "$(ls -A "$ESAFE/shared")" ]; then
    ok
else
    bad "report: changed the linked directory"
fi
rm "$ESG/reports"
run_in "$ESAFE" "$KIT/guard-scan" --staged --report
expect_status 0 "report: default private destination"
run_in "$ESAFE" cat "$ESG"/reports/report-*.txt
expect_status 0 "report: private file exists"
expect_out "private term (\"$PT_A_LC\") in notes.txt:1:" "report: detail stays in the private file"
run_in "$ESAFE" "$KIT/guard-scan" --staged --report "$ESAFE/public.txt"
expect_status 2 "report: ordinary unredacted export"
expect_out "must be redacted" "report: ordinary export diagnostic"
if [ ! -e "$ESAFE/public.txt" ]; then ok; else bad "report: wrote outside guard"; fi

# A redirected cache must be refused before any write or mode change.
for es_dir in compiled private skadia-guard tmp; do
    es_repo="$TMP/ec-dir-$es_dir"
    new_repo "$es_repo"
    strict_setup "$es_repo"
    es_guard="$es_repo/.git/skadia-guard"
    case "$es_dir" in
        compiled) es_path="$es_guard/private/compiled" ;;
        private) es_path="$es_guard/private" ;;
        skadia-guard) es_path="$es_guard" ;;
        tmp) es_path="$es_guard/tmp" ;;
    esac
    if [ -d "$es_path" ]; then mv "$es_path" "$es_repo/target"; else mkdir "$es_repo/target"; fi
    chmod 755 "$es_repo/target"
    ln -s "$es_repo/target" "$es_path"
    es_before=$(git -C "$es_repo" status --short -uall)
    run_in "$es_repo" "$KIT/guard-scan" --text-file "$ESAFE/notes.txt" --profile commit-message
    expect_status 2 "storage: linked $es_dir directory"
    expect_out "guard directory: $es_path" "storage: name linked $es_dir directory"
    if [ "$(stat -c %a "$es_repo/target")" = 755 ] && [ "$(git -C "$es_repo" status --short -uall)" = "$es_before" ] \
        && [ -L "$es_path" ]; then ok; else bad "storage: changed linked $es_dir directory"; fi
done

# Check every target before building any part of the cache.
for es_file in terms.txt words.txt paths.txt zones.tsv manifest; do
    es_repo="$TMP/ec-file-$es_file"
    new_repo "$es_repo"
    strict_setup "$es_repo"
    es_cache="$es_repo/.git/skadia-guard/private/compiled"
    mkdir -p "$es_cache/$es_file"
    run_in "$es_repo" "$KIT/guard-scan" --check-env
    expect_status 2 "cache: directory instead of $es_file"
    expect_out "not a regular file: $es_cache/$es_file" "cache: name invalid $es_file"
    run_in "$es_repo" "$KIT/guard-scan" --text-file "$ESAFE/notes.txt" --profile commit-message
    expect_status 2 "cache: refuse scan with directory at $es_file"
    expect_out "not a regular file: $es_cache/$es_file" "cache: scan names invalid $es_file"
    if [ "$(ls -A "$es_cache")" = "$es_file" ] && [ -z "$(ls -A "$es_cache/$es_file")" ]; then
        ok
    else
        bad "cache: wrote with directory at $es_file"
    fi
done
run_in "$ESAFE" "$KIT/guard-scan" --format tsv --text-file "$ESAFE/notes.txt" --profile commit-message
expect_status 1 "cache: listed term remains blocked"
expect_out "private-term${TAB}privacy${TAB}text${TAB}private term (\"$PT_A_LC\"): 1:notes on $PT_A" "cache: listed term and line"
run_in "$ESAFE" "$KIT/guard-scan" --text-file "$ESAFE/README.md" --profile commit-message
expect_status 0 "cache: clean text passes"

# A suppressed match still protects the wording on its line. Reports for
# export carry counts per rule and, for ranges only, per commit.
EXR="$TMP/ec-export"
new_repo "$EXR"
strict_setup "$EXR"
EXF="$EXR/export.txt"
EXD="$EXR/.git/skadia-guard/detail"
printf 'old %s\n' "$PT_A" > "$EXR/README.md"
git -C "$EXR" add README.md && git -C "$EXR" commit -q -m base
git -C "$EXR" update-ref refs/remotes/origin/main HEAD
printf 'new %s\n' "$PT_A" > "$EXR/README.md"
git -C "$EXR" add README.md
run_in "$EXR" "$KIT/guard-scan" --staged --redact --format tsv
expect_status 0 "export: reworded known term alone"
expect_out "1 private match(es) suppressed" "export: suppression count on clean text"
expect_no_out "$PT_A" "export: no term on clean text"
printf 'new %s %s\n' "$PT_A" "$WF_WORD" > "$EXR/README.md"
git -C "$EXR" add README.md
run_in "$EXR" "$KIT/guard-scan" --staged --redact --report "$EXF"
expect_status 0 "export: suppressed value on a wording line"
expect_out "1 private match(es) suppressed" "export: suppression count"
expect_out "1 finding(s); report written" "export: wording finding counted"
expect_no_out "$PT_A" "export: value hidden in diagnostics"
run_in "$EXR" cat "$EXF"
expect_status 0 "export: readable summary"
expect_no_out "$PT_A" "export: suppressed value absent from file"
expect_no_out "README.md" "export: path absent from file"
ex_summary() {
    if [ -f "$EXF" ] && [ "$(stat -c %a "$EXF")" = 600 ] && printf '%s\n' "$1" | cmp -s - "$EXF"; then
        ok
    else
        bad "export: unexpected report bytes or permissions ($2)"
    fi
}
ex_summary "workflow-wording${TAB}1" "staged"
run_in "$EXR" "$KIT/guard-scan" --staged --report "$EXD"
expect_status 0 "export: private report"
run_in "$EXR" cat "$EXD"
expect_status 0 "export: private report readable"
expect_out "README.md:1: new $PT_A $WF_WORD" "export: local detail retained"
tsv_in "$EXR" "$KIT/guard-scan" --staged --redact --format tsv
expect_status 1 "export: redacted wording still blocks"
expect_out "workflow-wording${TAB}wording${TAB}staged${TAB}workflow-wording (details redacted" "export: suppressed line hidden"
expect_no_out "$PT_A" "export: hidden on stdout"
OUT=$(cat "$TMP/stderr")
expect_out "1 private match(es) suppressed" "export: redacted stderr count"
expect_no_out "$PT_A" "export: hidden on stderr"
git -C "$EXR" commit -q -m wording
ex_first=$(git -C "$EXR" rev-parse HEAD)
printf '%s %s\n%s %s\nother %s\n' "$WF_WORD" "${PT_A% *}" "${PT_A#* }" "$WF_WORD" "$WF_WORD" > "$EXR/README.md"
git -C "$EXR" add README.md
run_in "$EXR" "$KIT/guard-scan" --staged --redact --format tsv
expect_status 1 "export: joined known term with wording"
expect_out "1 private match(es) suppressed" "export: joined suppression"
expect_count 2 "^workflow-wording${TAB}wording${TAB}staged${TAB}workflow-wording \(details redacted" "export: both halves hidden"
expect_no_out "${PT_A% *}" "export: first half"
expect_no_out "${PT_A#* }" "export: second half"
expect_no_out "README.md" "export: affected path"
expect_out "[path redacted: the file holds a privacy finding]:3: other $WF_WORD" "export: separate line retains text"
git -C "$EXR" commit -q -m joined
ex_last=$(git -C "$EXR" rev-parse HEAD)
run_in "$EXR" "$KIT/guard-scan" --format tsv --redact --report "$EXF" --range origin/main..HEAD
expect_status 0 "export: range summary"
expect_out "4 finding(s); report written" "export: total wording count"
ex_summary "workflow-wording${TAB}3${TAB}$ex_last"$'\n'"workflow-wording${TAB}1${TAB}$ex_first" "two commits"

# Neither arbitrary record names nor text from clean wording lines belong
# in an export. Even a record name shaped like a commit ID is user input.
printf '%s\0\0\0docs: %s\n\0%s\0\0\0other %s\n\0' "$PW_A" "$WF_WORD" "$ex_first" "$WF_WORD" > "$TMP/ex-records"
run_in "$EXR" "$KIT/guard-scan" --redact --format tsv --report "$EXF" --profile public-body --records "$TMP/ex-records"
expect_status 0 "export: warnings remain nonblocking"
expect_out "0 finding(s); report written" "export: warnings excluded from block count"
ex_summary "workflow-wording${TAB}2" "record warnings"
printf '%s\t"zz/1"\t1\n' "$PW_A" > "$TMP/ex-gl"
run_in "$EXR" env PATH="$TMP/glstub:$PATH" GL_STUB_TEXT_REPORT="$TMP/ex-gl" GL_STUB_TEXT_EXIT=99 \
    "$KIT/guard-scan" --profile public-body --text-file "$EXR/.gitleaks.toml" --redact --report "$EXF"
expect_status 0 "export: external rule summary"
expect_out "1 finding(s); report written" "export: external rule counted"
ex_summary "gitleaks${TAB}1" "local scanner rule name"
printf 'new %s\n' "$PW_A" > "$TMP/ex-body"
run_in "$EXR" "$KIT/guard-scan" --format tsv --profile commit-message --text-file "$TMP/ex-body" --redact
expect_status 1 "export: private text still blocks"
expect_out "private-word${TAB}privacy${TAB}text${TAB}" "export: private text rule"
run_in "$EXR" "$KIT/guard-scan" --profile commit-message --text-file "$TMP/ex-body" --report "$EXF" --redact
expect_status 0 "export: private text report"
ex_summary "private-word${TAB}1" "text"
# A failed report writer must leave the previous report intact and no
# partial export alongside it.
mkdir "$TMP/ex-fail"
cat > "$TMP/ex-fail/awk" <<'EOF'
#!/bin/sh
case "$*" in
    *"mode=text"*"commits.tsv "*"findings.sorted")
        printf 'partial\n'
        exit 3 ;;
esac
exec "$EX_AWK" "$@"
EOF
chmod +x "$TMP/ex-fail/awk"
run_in "$EXR" env EX_AWK="$(command -v awk)" PATH="$TMP/ex-fail:$PATH" \
    "$KIT/guard-scan" --profile commit-message --text-file "$TMP/ex-body" --report "$EXF" --redact
expect_status 2 "export: failed output"
expect_out "awk failed (exit 3)" "export: writer failure named"
expect_no_out "report written" "export: no false success"
ex_summary "private-word${TAB}1" "previous report"
if compgen -G "$EXR/.guard-report.*" >/dev/null; then bad "export: left partial output"; else ok; fi
run_in "$EXR" "$KIT/guard-scan" --staged --report "$EXF" --redact
expect_status 0 "export: clean report"
if [ -f "$EXF" ] && [ ! -s "$EXF" ]; then ok; else bad "export: clean report retained data"; fi

EXL="$TMP/ec-export-legacy"
new_repo "$EXL"
ex_pattern="$(printf 'zzlin%s' tor)"
printf '%s\n' "$ex_pattern" > "$TMP/ex-pattern"
printf 'old %s\n' "$ex_pattern" > "$EXL/README.md"
git -C "$EXL" add README.md && git -C "$EXL" commit -q -m base
printf '%s %s\n' "$WF_WORD" "$ex_pattern" > "$EXL/README.md"
git -C "$EXL" add README.md
run_in "$EXL" env SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS="$TMP/ex-pattern" \
    "$KIT/guard-scan" --default-tip HEAD --staged --redact --format tsv
expect_status 1 "export: suppressed pattern with wording"
expect_out "1 private match(es) suppressed" "export: pattern suppression"
expect_out "workflow-wording${TAB}wording${TAB}staged${TAB}workflow-wording (details redacted" "export: pattern line hidden"
expect_no_out "$ex_pattern" "export: suppressed pattern hidden"

# Invisible formatting inside a listed word or term must not hide it.
# Retain the word boundary reading too.
EFT="$TMP/ec-format"
new_repo "$EFT"
priv_setup "$EFT"
for ef_mark in $'\302\255' $'\342\200\213' $'\342\200\214' $'\342\200\215' $'\342\201\240' $'\357\273\277'; do
    printf 'word\0\0\0%s\0term\0\0\0%s\0edge\0\0\0%s\0' \
        "${PW_A:0:3}$ef_mark${PW_A:3}" "${PT_A:0:3}$ef_mark${PT_A:3}" "before$ef_mark$PW_A" > "$TMP/ef-rec"
    run_in "$EFT" "$KIT/guard-scan" --format tsv --profile public-body --records "$TMP/ef-rec"
    expect_status 1 "format: listed values"
    expect_out "private-word${TAB}privacy${TAB}word${TAB}" "format: inside a word"
    expect_out "private-term${TAB}privacy${TAB}term${TAB}" "format: inside a term"
    expect_out "private-word${TAB}privacy${TAB}edge${TAB}" "format: at a word boundary"
done
printf '%s\n' "${PW_A:0:3}$ef_mark${PW_A:3}" > "$TMP/ef-text"
run_in "$EFT" "$KIT/guard-scan" --text-file "$TMP/ef-text" --profile public-body --format tsv
expect_status 1 "format: a single joined word blocks"
expect_out "private-word${TAB}privacy${TAB}text${TAB}" "format: word rule"
ef_first=${PT_A% *}
printf '%s\n%s\n' "${ef_first:0:3}$ef_mark${ef_first:3}" "${PT_A#* }" > "$TMP/ef-text"
run_in "$EFT" "$KIT/guard-scan" --text-file "$TMP/ef-text" --profile public-body --format tsv
expect_status 1 "format: a split term alone blocks"
expect_out "private-term${TAB}privacy${TAB}text${TAB}" "format: joined term rule"
printf '%s\n' "before${PW_A:0:3}$ef_mark${PW_A:3}after" > "$TMP/ef-text"
run_in "$EFT" "$KIT/guard-scan" --text-file "$TMP/ef-text" --profile public-body
expect_status 0 "format: a longer word still passes"
printf '%s\n' "$PW_A" "$PT_A" > "$EFT/words.txt"
git -C "$EFT" add words.txt
git -C "$EFT" commit -q -m words
printf 'new %s\nnew %s\n' "${PW_A:0:3}$ef_mark${PW_A:3}" "${PT_A:0:3}$ef_mark${PT_A:3}" > "$EFT/words.txt"
git -C "$EFT" add words.txt
run_in "$EFT" "$KIT/guard-scan" --staged --default-tip HEAD --format tsv
expect_status 0 "format: known values reworded with invisible formatting"
expect_out "2 private match(es) suppressed" "format: both values counted"
git -C "$EFT" commit -q -m formatted
printf 'again %s\nagain %s\n%s\n' "$PW_A" "${PT_A% *}" "${PT_A#* }" > "$EFT/words.txt"
git -C "$EFT" add words.txt
run_in "$EFT" "$KIT/guard-scan" --staged --default-tip HEAD --format tsv
expect_status 0 "format: controls in the public image and a rewrapped term"
expect_out "2 private match(es) suppressed" "format: public variants recognized"
printf 'unrelated\n' > "$EFT/words.txt"
git -C "$EFT" add words.txt
run_in "$EFT" "$KIT/guard-scan" --staged --default-tip HEAD --format tsv
expect_status 1 "format: removing the formatted values"
expect_out "public-value-change${TAB}privacy${TAB}staged${TAB}PUBLIC-VALUE-CHANGE: words.txt" "format: removal rule"

# ---------------------------------------------------------------------------
# Zone numbers: comma as separator or decimal comma, exponent notation
# ---------------------------------------------------------------------------
# An invented zone in the open North Pacific with positive coordinates, so a
# comma can stand directly between two numbers.
EZ="$TMP/ec-zones"
new_repo "$EZ"
mkdir -p "$EZ/.git/skadia-guard/private" && chmod 700 "$EZ/.git/skadia-guard/private"
printf '%s\n' "$(printf '%s.0 %s.0 %s.0 %s.0' 33 34 165 166)" > "$EZ/.git/skadia-guard/private/zones.tsv"
ez_text() { # <description> <expected status> <text>
    printf '%s\n' "$3" > "$TMP/ez-text"
    run_in "$EZ" "$KIT/guard-scan" --text-file "$TMP/ez-text" --profile commit-message
    expect_status "$2" "zone numbers: $1"
    if [ "$2" = 1 ]; then expect_out "private zone" "zone numbers: $1, rule"; fi
}
EZ_LA="$(printf '%s.5001' 33)"
EZ_LO="$(printf '%s.5001' 165)"
ez_text "pair with a space after the comma" 1 "[$(printf '%s' 335000000), $(printf '%s' 1655000000)]"
ez_text "compact integer array" 1 "[$(printf '%s' 335000000),$(printf '%s' 1655000000)]"
ez_text "comma-separated row" 1 "2,$EZ_LA,$EZ_LO,3"
ez_text "decimal commas" 1 "${EZ_LA/./,};${EZ_LO/./,}"
ez_text "decimal commas in a comma-separated row" 1 "${EZ_LA/./,},${EZ_LO/./,}"
ez_text "exponent notation" 1 "[$(printf '%s' 3.35001e1),$(printf '%s' 1.655001E+2)]"
ez_text "exponent notation of degrees x 10^7" 1 "$(printf '%s' 3.35e8) $(printf '%s' 1.655e9)"
ez_text "exponent notation outside the zone" 0 "[$(printf '%s' 2.61876e1),$(printf '%s' 1.31876e1)]"
# The east designator can touch both numbers. Keep the exponent
# reading too, including scaled integers with extra decimal places.
ez_text "compact compass bearings" 1 "N${EZ_LA}E${EZ_LO}"
ez_text "compact compass with decimal commas" 1 "N${EZ_LA/./,}E${EZ_LO/./,}"
ez_text "compact compass outside" 0 "N${EZ_LA}E$(printf '%s.5001' 125)"
ez_text "scaled integers with trailing zeroes" 1 "$(printf '%s' 3.350000000e8) $(printf '%s' 1.6550000000e9)"
ez_text "scaled integers with many zeroes" 1 "$(printf '%s' 3350000000000e-4) $(printf '%s' 16550000000000E-4)"
ez_text "large negative exponent" 1 "$(printf '%s' 335000000000000e-13) $(printf '%s' 1655000000000000e-13)"
ez_text "large positive exponent" 1 "$(printf '%s' 0.000033500e13) $(printf '%s' 0.000165500e13)"
ez_text "nonintegral scaled numbers" 0 "$(printf '%s' 3.350000001e8) $(printf '%s' 1.6550000001e9)"
ez_text "unbounded exponents" 0 "$(printf '%s' 335e9999999999) $(printf '%s' 1655e-9999999999)"
ez_text "one comma decimal" 0 "$(printf '%s,%s' 33 1655000000)"
ez_text "short integer and a scaled number" 0 "$(printf '%s, %s' 33 1655000000)"
ez_text "separate partner after a comma decimal" 1 "$(printf '%s,%s %s' 33 1655000000 1655000000)"
ez_text "separate partner before a comma decimal" 1 "$(printf '%s %s,%s' 1655000000 33 1655000000)"
# the same in a staged file
printf 'id,lat,lon,n\n2,%s,%s,3\n' "$EZ_LA" "$EZ_LO" > "$EZ/points.csv"
git -C "$EZ" add points.csv
run_in "$EZ" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "zone numbers: comma-separated row in a staged file"
expect_out "private-zone" "zone numbers: comma-separated row in a staged file, rule"
ez_one=$(printf '%s,%s' 33 1655000000)
ez_two="$ez_one $(printf '%s' 1655000000)"
printf '%s\n' "$ez_one" > "$EZ/points.csv"
git -C "$EZ" add points.csv
git -C "$EZ" commit -q -m single
printf '%s\n' "$ez_two" > "$EZ/points.csv"
git -C "$EZ" add points.csv
run_in "$EZ" "$KIT/guard-scan" --staged --default-tip HEAD --format tsv
expect_status 1 "zone numbers: one token cannot suppress two"
expect_out "private-zone${TAB}privacy${TAB}staged${TAB}" "zone numbers: separate occurrence"
git -C "$EZ" commit -q -m pair
printf '%s\n' "$ez_one" > "$EZ/points.csv"
git -C "$EZ" add points.csv
run_in "$EZ" "$KIT/guard-scan" --staged --default-tip HEAD --format tsv
expect_status 1 "zone numbers: one token cannot restore two"
expect_out "public-value-change${TAB}privacy${TAB}staged${TAB}PUBLIC-VALUE-CHANGE: points.csv" "zone numbers: partner removed"

# ---------------------------------------------------------------------------
# Text profiles: a coordinate under a latitude or longitude key
# ---------------------------------------------------------------------------
ET="$TMP/ec-textkey"
new_repo "$ET"
et_text() { # <profile> <description> <expected status> <text>
    printf '%s\n' "$4" > "$TMP/et-text"
    run_in "$ET" "$KIT/guard-scan" --text-file "$TMP/et-text" --profile "$1"
    expect_status "$3" "$1: $2"
}
for prof in commit-message public-body; do
    et_text "$prof" "single latitude key" 1 "{\"latitude\": -$(printf '%s.12345' 47)}"
    et_text "$prof" "compact latitude and longitude keys" 1 "\"lat\":-$(printf '%s.12345' 47), \"lon\":-$(printf '%s.98765' 150)"
    et_text "$prof" "lng key with an equals sign" 1 "lng = -$(printf '%s.98765' 150)"
    et_text "$prof" "key words without a coordinate" 0 "the latitude field keeps 4 digits"
done

# JSON whitespace between the key, colon and number stays inside
# the same record, including blank lines.
et_num=$(printf '%s.5678' 22)
et_key=$(printf '"lati%s"' tude)
for prof in commit-message public-body; do
    et_text "$prof" "split latitude" 1 "$et_key:"$'\n'"  $et_num"
    expect_out "coordinate (key and number)" "$prof: split key rule"
    et_text "$prof" "blank lines after separator" 1 "$et_key"$'\n :\r\n\t\n '"$et_num"
    expect_out "coordinate (key and number)" "$prof: whitespace rule"
    et_text "$prof" "intervening value" 0 "$et_key:"$'\n null\n'"$et_num"
    et_text "$prof" "short fraction" 0 "$et_key:"$'\n'"${et_num%?}"
done
printf 'left\0\0\0%s:\0right\0\0\0%s\0' "$et_key" "$et_num" > "$TMP/et-keys"
run_in "$ET" "$KIT/guard-scan" --profile public-body --records "$TMP/et-keys" --format tsv
expect_status 0 "coordinate key: distinct records stay separate"
printf 'inside\0\0\0%s:\n%s\0' "$et_key" "$et_num" >> "$TMP/et-keys"
run_in "$ET" "$KIT/guard-scan" --profile public-body --records "$TMP/et-keys" --format tsv
expect_status 1 "coordinate key: one record with both halves"
expect_out "coordinate-key${TAB}privacy${TAB}inside${TAB}" "coordinate key: record ID"
expect_count 1 "^coordinate-key" "coordinate key: no cross-record match"
diff_for src/point.json "$et_key:" "$et_num" > "$TMP/et.diff"
run_in "$ET" "$KIT/guard-scan" --diff-file "$TMP/et.diff" --format tsv
expect_status 1 "coordinate key: two added lines"
expect_out "coordinate-key${TAB}privacy${TAB}diff${TAB}coordinate value in src/point.json:" "coordinate key: diff path"
mkdir "$ET/testdata"
printf '%s:\nnull\n' "$et_key" > "$ET/point.json"
git -C "$ET" add point.json
git -C "$ET" commit -q -m point
printf '%s:\n%s\n' "$et_key" "$et_num" > "$ET/testdata/sample.json"
printf '%s:\n' "$et_key" > "$ET/left"
printf '%s\n' "$et_num" > "$ET/right"
git -C "$ET" add testdata left right
run_in "$ET" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "coordinate key: fixtures and separate files"
cp "$ET/testdata/sample.json" "$ET/point.json"
git -C "$ET" add point.json
run_in "$ET" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "coordinate key: retained key, new number"
expect_out "coordinate-key${TAB}privacy${TAB}staged${TAB}coordinate value in point.json:2:" "coordinate key: changed line"
printf 'amount:\n%s\n' "$et_num" > "$ET/point.json"
git -C "$ET" add point.json
git -C "$ET" commit -q -m amount
cp "$ET/testdata/sample.json" "$ET/point.json"
git -C "$ET" add point.json
git -C "$ET" commit -q -m key
run_in "$ET" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_status 1 "coordinate key: retained number, new key"
expect_out "coordinate-key${TAB}privacy${TAB}$(git -C "$ET" rev-parse HEAD)${TAB}coordinate value in point.json:1:" "coordinate key: changed key line"
printf 'note\n' >> "$ET/point.json"
git -C "$ET" add point.json
run_in "$ET" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "coordinate key: both halves in unchanged context"
# ---------------------------------------------------------------------------
# Ref-name profile: e-mail addresses and coordinates
# ---------------------------------------------------------------------------
EN_MAIL="abcd@$(printf 'zz-notreal').$(printf 'in%s' fo)"
et_text ref-name "address in a branch name" 1 "refs/heads/$EN_MAIL"
expect_out "$EN_MAIL" "ref-name: address in a branch name, message"
et_text ref-name "coordinate pair with a comma" 1 "refs/heads/-$(printf '%s.4567' 47),-$(printf '%s.4584' 150)"
et_text ref-name "coordinate pair with an underscore" 1 "refs/heads/spot_-$(printf '%s.4567' 47)_-$(printf '%s.4584' 150)"
et_text ref-name "coordinate pair with a hyphen" 1 "feature/at-$(printf '%s.4567' 47)-$(printf '%s.4584' 150)"
expect_out "feature/at-$(printf '%s.4567' 47)-$(printf '%s.4584' 150)" "ref-name: coordinate pair with a hyphen, original name shown"
et_text ref-name "coordinate pair with a slash" 1 "spots/$(printf '%s.4567' 47)/$(printf '%s.4584' 150)"
et_text ref-name "version numbers" 0 "release/v2.10.3-rc.1_build-20261212"
et_text ref-name "example address" 0 "refs/heads/dev@example.com"

# ---------------------------------------------------------------------------
# Listed words next to Unicode punctuation, symbols and emoji
# ---------------------------------------------------------------------------
EW="$TMP/ec-wordsep"
new_repo "$EW"
priv_setup "$EW"
ew_text() { # <description> <expected status> <text>
    printf '%s\n' "$3" > "$TMP/ew-text"
    run_in "$EW" "$KIT/guard-scan" --text-file "$TMP/ew-text" --profile commit-message
    expect_status "$2" "word separators: $1"
}
ew_text "corner brackets" 1 "$(printf '\343\200\214')$PW_A$(printf '\343\200\215')"
ew_text "emoji on both sides" 1 "$(printf '\360\237\232\262')$PW_A$(printf '\360\237\232\262')"
ew_text "full-width parentheses" 1 "$(printf '\357\274\210')$PW_A$(printf '\357\274\211')"
ew_text "arrow and trade mark sign" 1 "$(printf '\342\206\222')$PW_A$(printf '\342\204\242')"
ew_text "multiplication sign" 1 "2$(printf '\303\227')$PW_A"
ew_text "ideographic comma" 1 "$PW_A$(printf '\343\200\201')x"
ew_text "emoji with a variation selector" 1 "$(printf '\342\235\244\357\270\217')$PW_A"
# letters of other scripts stay letters: no whole word
ew_text "Greek letter glued to the word" 0 "$(printf '\316\261')$PW_A"
ew_text "CJK ideograph glued to the word" 0 "$(printf '\346\274\242')$PW_A"
ew_text "iteration mark glued to the word" 0 "$PW_A$(printf '\343\200\205')"
# the same in a staged file
printf 'x %s%s%s\n' "$(printf '\343\200\214')" "$PW_A" "$(printf '\343\200\215')" > "$EW/notes.txt"
git -C "$EW" add notes.txt
run_in "$EW" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "word separators: corner brackets in a staged file"

# ---------------------------------------------------------------------------
# E-mail addresses in texts: complete candidates
# ---------------------------------------------------------------------------
EE_DOM="$(printf 'zz-notreal').$(printf 'in%s' fo)"
EE_AT="@"
for prof in commit-message public-body; do
    et_text "$prof" "address with an empty tag" 1 "write to user+@$EE_DOM"
    et_text "$prof" "address on a host with a digit in a label" 1 "write to zq${EE_AT}relay.mx1.$EE_DOM"
    expect_out "zq${EE_AT}relay.mx1.$EE_DOM" "$prof: address on a host with a digit in a label, whole address"
    et_text "$prof" "allowed address in brackets at the end of a sentence" 0 "By Guard Test <dev@example.com>."
done

# ---------------------------------------------------------------------------
# Commit message files: comment lines and the scissors block
# ---------------------------------------------------------------------------
ES="$TMP/ec-scissors"
new_repo "$ES"
priv_setup "$ES"
ES_CUT="------------------------ >8 ------------------------"
# a scissors line and a comment line written by hand, then text: git keeps
# that text unless it truncates at the scissors line, which it does only
# for the block of `git commit -v`
printf 'docs: add notes\n# %s\n# a comment\nabout %s\n' "$ES_CUT" "$PT_A" > "$TMP/es-msg1"
run_in "$ES" "$KIT/commit-msg" "$TMP/es-msg1"
expect_status 1 "scissors: hand-written block followed by text is scanned"
expect_out "about $PT_A" "scissors: hand-written block followed by text, the line is reported"
# the block git writes for `git commit -v` is still cut
printf 'docs: add notes\n# %s\n# a comment\ndiff --git a/x b/x\n+about %s\n' "$ES_CUT" "$PT_A" > "$TMP/es-msg2"
run_in "$ES" "$KIT/commit-msg" "$TMP/es-msg2"
expect_status 0 "scissors: block with the appended diff is cut"
# without an editor (GIT_EDITOR is ":" in the hook) git keeps comment lines
# and does not cut, so the whole message is scanned
run_in "$ES" env GIT_EDITOR=: "$KIT/commit-msg" "$TMP/es-msg2"
expect_status 1 "scissors: no editor, the whole message is scanned"
printf 'docs: add notes\n# about %s\n' "$PT_A" > "$TMP/es-msg3"
run_in "$ES" "$KIT/commit-msg" "$TMP/es-msg3"
expect_status 0 "comment line after an editor is dropped"
run_in "$ES" env GIT_EDITOR=: "$KIT/commit-msg" "$TMP/es-msg3"
expect_status 1 "comment line without an editor is scanned"
# through git: -m and -F keep comment lines
git -C "$ES" config core.hooksPath "$KIT"
printf 'x\n' > "$ES/f.txt"
git -C "$ES" add f.txt
run_in "$ES" git commit -q -F "$TMP/es-msg3"
expect_status 1 "git commit -F: a comment line is scanned"
printf 'y\n' > "$ES/g.txt"
git -C "$ES" add g.txt
run_in "$ES" git commit -q -F "$TMP/es-msg1"
expect_status 1 "git commit -F: text after a hand-written scissors block blocks"
git -C "$ES" config --unset core.hooksPath

# ---------------------------------------------------------------------------
# A home directory at the root of the tree counts as a local path
# ---------------------------------------------------------------------------
EH="$TMP/ec-homeroot"
new_repo "$EH"
EH_HOME="$(printf 'ho%s' me)"
EH_USERS="$(printf 'User%s' s)"
mkdir -p "$EH/$EH_HOME/zzinvented" "$EH/$EH_USERS/zzinvented" "$EH/web/$EH_HOME"
printf 'x\n' > "$EH/$EH_HOME/zzinvented/work.txt"
git -C "$EH" add "$EH_HOME/zzinvented/work.txt"
run_in "$EH" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "home at the root: home/<name>/ path"
expect_out "local home directory path in the file name" "home at the root: home/<name>/ path, rule"
git -C "$EH" rm -q --cached "$EH_HOME/zzinvented/work.txt"
printf 'x\n' > "$EH/$EH_USERS/zzinvented/work.txt"
git -C "$EH" add "$EH_USERS/zzinvented/work.txt"
run_in "$EH" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "home at the root: Users/<name>/ path"
git -C "$EH" rm -q --cached "$EH_USERS/zzinvented/work.txt"
# a directory named like it without a name below stays clean
printf 'x\n' > "$EH/web/$EH_HOME.txt"
git -C "$EH" add "web/$EH_HOME.txt"
run_in "$EH" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "home at the root: a file named like it"

# ---------------------------------------------------------------------------
# Text profiles: long opaque runs (the threshold of the change scan)
# ---------------------------------------------------------------------------
EO_RUN="$(awk 'BEGIN { a = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
    for (i = 0; i < 1200; i++) printf "%s", substr(a, (i * 7) % 64 + 1, 1) }')"
EO_WRAP="$(awk -v r="$EO_RUN" 'BEGIN { for (i = 1; i <= length(r); i += 76) print substr(r, i, 76) }')"
EO_IDS="$(printf 'commit %s\nsha256 %s\ntoken ab12cd34\n' \
    "$(printf '%040d' 0 | tr 0 a)" "$(printf '%064d' 0 | tr 0 f)")"
for prof in commit-message public-body; do
    et_text "$prof" "encoded run on one line" 1 "fix: add data

payload $EO_RUN"
    expect_out "opaque encoded run" "$prof: encoded run on one line, rule"
    expect_no_out "${EO_RUN:0:200}" "$prof: encoded run on one line, the run is not shown"
    et_text "$prof" "wrapped encoded run" 1 "fix: add data

$EO_WRAP"
    et_text "$prof" "commit ids, checksums and short tokens" 0 "fix: add data

$EO_IDS"
done

# ---------------------------------------------------------------------------
# Context of a change: merges, unchanged lines around added and removed
# lines, attributes, the legacy pattern list in the value rules
# ---------------------------------------------------------------------------
# cx_commit <repo> <message> <file> <content (printf %b)>: writes and commits.
cx_commit() {
    printf '%b' "$4" > "$1/$3"
    git -C "$1" add -- "$3"
    git -C "$1" commit -q --no-verify -m "$2"
}
# cx_range <repo> <base> [<tip>]: range scan of base..tip (default HEAD), with
# the base as the tip of the default branch.
cx_range() {
    run_in "$1" "$KIT/guard-scan" --format tsv --default-tip "$2" --range "${3:-HEAD}" --not "$2"
}

# A merge driver of the local configuration must not hide what a resolution
# adds.
CD="$TMP/cx-driver"
new_repo "$CD"
priv_setup "$CD"
cx_commit "$CD" base x "line\n"
CDB=$(git -C "$CD" rev-parse HEAD)
git -C "$CD" checkout -q -b side
cx_commit "$CD" side x "side line\n"
git -C "$CD" checkout -q main
cx_commit "$CD" main x "main line\n"
git -C "$CD" merge -q --no-edit side > /dev/null 2>&1
printf 'about %s\n' "$PT_A" > "$CD/x"
git -C "$CD" add x
git -C "$CD" commit -q --no-verify --no-edit
run_in "$CD" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$CDB"
expect_status 1 "merge driver: control, a resolution with a listed term"
cat > "$TMP/cx-driver.sh" <<DRV
#!/bin/sh
printf 'about %s\n' "$PT_A" > "\$1"
DRV
chmod +x "$TMP/cx-driver.sh"
printf 'x merge=zzcustom\n' > "$CD/.git/info/attributes"
git -C "$CD" config merge.zzcustom.driver "$TMP/cx-driver.sh %A"
run_in "$CD" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$CDB"
expect_status 1 "merge driver: a configured driver that reproduces the resolution"
expect_out "private-term" "merge driver: a configured driver, rule"
# the same driver named by merge.default for every path
: > "$CD/.git/info/attributes"
git -C "$CD" config merge.default zzcustom
run_in "$CD" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$CDB"
expect_status 1 "merge driver: a configured default driver that reproduces the resolution"
git -C "$CD" config --unset merge.default

CX_A1="${PT_A%% *}"
CX_A2="${PT_A#* }"
# Git settings must leave the patch, policy and link targets intact.
GI="$TMP/git-input"
new_repo "$GI"
priv_setup "$GI"
cx_commit "$GI" base notes "intro\n\n$CX_A1\n"
GI_BASE=$(git -C "$GI" rev-parse HEAD)
for gi_mode in plain blank context; do
    gi_env=()
    case "$gi_mode" in
        blank) git -C "$GI" config diff.suppressBlankEmpty true ;;
        context) git -C "$GI" config diff.suppressBlankEmpty false
                 gi_env=(GIT_DIFF_OPTS=-u0) ;;
    esac
    for gi_tail in plain "$CX_A2"; do
        printf 'intro\n\n%s\n%s\n' "$CX_A1" "$gi_tail" > "$GI/notes"
        git -C "$GI" add notes
        gi_oid=$(git -C "$GI" rev-parse :notes)
        run_in "$GI" env "${gi_env[@]}" "$KIT/guard-scan" --format tsv --staged
        if [ "$gi_tail" = plain ]; then
            expect_status 0 "git input: $gi_mode, clean edit"
        else
            expect_status 1 "git input: $gi_mode, joined term"
            expect_out "private-term${TAB}privacy${TAB}staged${TAB}private term (\"$PT_A_LC\" with the previous line) in notes:4:" "git input: $gi_mode, joined term location"
        fi
        [ "$(git -C "$GI" rev-parse :notes)" = "$gi_oid" ] && ok || bad "git input: $gi_mode changed the index"
    done
done
git -C "$GI" commit -qm joined
GI_TIP=$(git -C "$GI" rev-parse HEAD)
for gi_setting in 'GIT_DIFF_OPTS=--unified=0' "GIT_CONFIG_PARAMETERS='diff.suppressBlankEmpty'='true'"; do
    run_in "$GI" env "$gi_setting" "$KIT/guard-scan" --format tsv --range "$GI_BASE..$GI_TIP"
    expect_status 1 "git input: $gi_setting, range"
    expect_out "private-term${TAB}privacy${TAB}$GI_TIP${TAB}private term (\"$PT_A_LC\" with the previous line) in notes:4:" "git input: $gi_setting, range location"
done

# The scanner's child must see the same machine-readable output, even
# when the caller supplied command-scope settings of both kinds.
mkdir "$TMP/gi-child"
cat > "$TMP/gi-child/gitleaks" <<'CHILD'
#!/bin/sh
git -C "$GI_REPO" log -1 -p > "$GI_LOG"
CHILD
chmod +x "$TMP/gi-child/gitleaks"
git -C "$GI" log -1 -p > "$TMP/gi-expected"
printf 'plain text\n' > "$TMP/gi-message"
run_in "$GI" env PATH="$TMP/gi-child:$PATH" GI_REPO="$GI" GI_LOG="$TMP/gi-actual" \
    GIT_CONFIG_PARAMETERS="'diff.suppressBlankEmpty'='true' 'format.pretty'='oneline' 'color.ui'='always'" \
    GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=diff.orderFile GIT_CONFIG_VALUE_0="$TMP/absent-order" \
    GIT_DIFF_OPTS=-u0 "$KIT/guard-scan" --text-file "$TMP/gi-message" --profile public-body
expect_status 0 "git input: child log"
cmp -s "$TMP/gi-expected" "$TMP/gi-actual" && ok || bad "git input: changed child log"

# A graft can give the tip a parent with exactly the same tree.
cx_commit "$GI" clean notes "intro\n\n$CX_A1\n"
GI_CLEAN=$(git -C "$GI" rev-parse HEAD)
cx_commit "$GI" reintroduced notes "intro\n\n$CX_A1\n$CX_A2\n"
GI_NEW=$(git -C "$GI" rev-parse HEAD)
git -C "$GI" config advice.graftFileDeprecated false
printf '%s %s\n' "$GI_NEW" "$GI_TIP" > "$TMP/gi-graft"
for gi_mode in plain inherited local; do
    gi_env=()
    case "$gi_mode" in
        inherited) gi_env=(GIT_GRAFT_FILE="$TMP/gi-graft") ;;
        local) cp "$TMP/gi-graft" "$GI/.git/info/grafts" ;;
    esac
    run_in "$GI" env "${gi_env[@]}" "$KIT/guard-scan" --format tsv --no-default-tip --range "$GI_CLEAN..$GI_NEW"
    expect_status 1 "git input: $gi_mode ancestry"
    expect_out "private-term${TAB}privacy${TAB}$GI_NEW${TAB}private term (\"$PT_A_LC\" with the previous line) in notes:4:" "git input: $gi_mode ancestry location"
    run_in "$GI" env "${gi_env[@]}" "$KIT/guard-scan" --format tsv --range "$GI_BASE"
    expect_status 0 "git input: $gi_mode clean history"
done

# A diagnostic from a successful lookup is never a tracked entry.
mkdir "$TMP/gi-warning"
cat > "$TMP/gi-warning/git" <<WRAP
#!/bin/sh
case " \$* " in *" ls-tree "*|*" ls-files "*) echo "lookup warning" >&2 ;; esac
exec "$(command -v git)" "\$@"
WRAP
chmod +x "$TMP/gi-warning/git"
run_in "$GI" env PATH="$TMP/gi-warning:$PATH" "$KIT/guard-scan" --format tsv --range "$GI_BASE"
expect_status 0 "git input: tree lookup with a diagnostic"
run_in "$GI" env PATH="$TMP/gi-warning:$PATH" "$KIT/guard-scan" --format tsv --staged
expect_status 0 "git input: index lookup with a diagnostic"

# The temporary index belongs to the hook and can differ from the main index.
GP="$TMP/git-paths"
new_repo "$GP"
mkdir -p "$GP/.githooks" "$GP/sub"
cp "$GP/.git/index" "$TMP/gp-index"
printf '../invalid\n' > "$GP/.githooks/opaque-run-allowlist-paths.txt"
GIT_INDEX_FILE="$TMP/gp-index" git -C "$GP" add .githooks
for gi_literal in 0 1; do
    run_in "$GP" env GIT_LITERAL_PATHSPECS="$gi_literal" GIT_INDEX_FILE="$TMP/gp-index" "$KIT/guard-scan" --staged
    expect_status 2 "git input: literal=$gi_literal, invalid policy"
    expect_out "refusing entry '../invalid' in opaque-run allowlist" "git input: literal=$gi_literal, policy error"
done
cmp -s "$GP/.githooks/opaque-run-allowlist-paths.txt" <(GIT_INDEX_FILE="$TMP/gp-index" git -C "$GP" show :.githooks/opaque-run-allowlist-paths.txt) \
    && ok || bad "git input: invalid policy must stay in the temporary index"
run_in "$GP" env GIT_LITERAL_PATHSPECS=1 "$KIT/guard-scan" --staged
expect_status 0 "git input: clean main index"
ln -s .. "$GP/sub/up"
ln -s up/../out "$GP/sub/jump"
git -C "$GP" add sub
for gi_setting in GIT_LITERAL_PATHSPECS=1 GIT_GLOB_PATHSPECS=1 GIT_NOGLOB_PATHSPECS=1 GIT_ICASE_PATHSPECS=1; do
    run_in "$GP" env "$gi_setting" "$KIT/guard-scan" --format tsv --staged
    expect_status 1 "git input: $gi_setting, index link"
    expect_out "symlink${TAB}privacy${TAB}staged${TAB}SYMLINK: sub/jump → up/../out resolves outside" "git input: $gi_setting, index link location"
done
[ "$(git -C "$GP" show :sub/jump)" = up/../out ] && ok || bad "git input: link must remain staged"
ln -sfn up/README.md "$GP/sub/jump"
git -C "$GP" add sub
run_in "$GP" env GIT_LITERAL_PATHSPECS=1 "$KIT/guard-scan" --format tsv --staged
expect_status 0 "git input: literal path mode, index link stays inside"

# The intermediate links predate the range. Only the new jump is judged.
GI_COLON="$TMP/git-colon"
new_repo "$GI_COLON"
ln -s ../out "$GI_COLON/:away"
ln -s README.md "$GI_COLON/:home"
git -C "$GI_COLON" add -A && git -C "$GI_COLON" commit -qm targets
for gi_link in :home :away; do
    ln -sfn "$gi_link" "$GI_COLON/jump"
    git -C "$GI_COLON" add jump && git -C "$GI_COLON" commit -qm jump
    gi_tip=$(git -C "$GI_COLON" rev-parse HEAD)
    run_in "$GI_COLON" "$KIT/guard-scan" --format tsv --range "$gi_tip^!"
    if [ "$gi_link" = :home ]; then
        expect_status 0 "git input: colon link stays inside"
    else
        expect_status 1 "git input: colon link leaves the tree"
        expect_out "symlink${TAB}privacy${TAB}$gi_tip${TAB}SYMLINK: jump → :away resolves outside" "git input: colon link location"
    fi
done

# A term across one line end, only one half changed.
CX="$TMP/cx-terms"
new_repo "$CX"
priv_setup "$CX"
cx_commit "$CX" first notes.md "intro\nWe went to ${CX_A1}\n"
CXB=$(git -C "$CX" rev-parse HEAD)
cx_commit "$CX" second notes.md "intro\nWe went to ${CX_A1}\n${CX_A2} last week.\n"
cx_range "$CX" "$CXB"
expect_status 1 "context: second half of a term appended below the unchanged first half"
expect_out "private-term" "context: second half appended, rule"
cx_commit "$CX" third notes.md "${CX_A2} last week.\n"
CXB=$(git -C "$CX" rev-parse HEAD)
cx_commit "$CX" fourth notes.md "We went to ${CX_A1}\n${CX_A2} last week.\n"
cx_range "$CX" "$CXB"
expect_status 1 "context: first half of a term inserted above the unchanged second half"
cx_commit "$CX" fifth notes.md "We went to ${CX_A1}\n(a note)\n${CX_A2} last week.\n"
CXB=$(git -C "$CX" rev-parse HEAD)
git -C "$CX" update-ref refs/cx/sep HEAD
cx_commit "$CX" sixth notes.md "We went to ${CX_A1}\n${CX_A2} last week.\n"
run_in "$CX" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$CXB"
expect_status 1 "context: deleting the line between the halves of a term"
expect_out "private-term" "context: deleting the line between the halves, rule"
# staged: the same deletion
git -C "$CX" reset -q --soft refs/cx/sep
run_in "$CX" "$KIT/guard-scan" --format tsv --staged --no-default-tip
expect_status 1 "context: staged deletion of the line between the halves of a term"
git -C "$CX" commit -q --no-verify -m sixth
# the term is public now: removing only its second half is a visible change
CXB=$(git -C "$CX" rev-parse HEAD)
cx_commit "$CX" seventh notes.md "We went to ${CX_A1}\n"
cx_range "$CX" "$CXB"
expect_status 1 "context: removing the second half of a known term"
expect_out "public-value-change" "context: removing the second half of a known term, rule"
cx_commit "$CX" eighth notes.md "We went to ${CX_A1}\n${CX_A2} last week.\n"
CXB=$(git -C "$CX" rev-parse HEAD)
cx_commit "$CX" ninth notes.md "We went to ${CX_A1}\n(a note)\n${CX_A2} last week.\n"
cx_range "$CX" "$CXB"
expect_status 1 "context: a line inserted between the halves of a known term"
expect_out "public-value-change" "context: a line inserted between the halves of a known term, rule"
# a known term kept across the line end while one half's line changes
cx_commit "$CX" tenth notes.md "We went to ${CX_A1}\n${CX_A2} last week, then home.\n"
CXB2=$(git -C "$CX" rev-parse HEAD)
cx_commit "$CX" eleventh notes.md "We went to ${CX_A1}\n${CX_A2} last week.\n"
run_in "$CX" "$KIT/guard-scan" --format tsv --default-tip "$CXB2" --range HEAD --not "$CXB2"
expect_status 0 "context: the line of one half changes, the known term stays"

# A known coordinate pair on two lines: a note added to one of them.
CZ="$TMP/cx-zones"
new_repo "$CZ"
priv_setup "$CZ"
cx_commit "$CZ" first points.txt "start\nlat $ZLAT\nlon $ZLON\nend\n"
CZB=$(git -C "$CZ" rev-parse HEAD)
cx_commit "$CZ" second points.txt "start\nlat $ZLAT\nlon $ZLON (checked)\nend\n"
cx_range "$CZ" "$CZB"
expect_status 0 "context: a note on the second line of a known two-line pair"
cx_commit "$CZ" third points.txt "start\nlat $ZLAT\nend\n"
cz_tip=$(git -C "$CZ" rev-parse HEAD)
run_in "$CZ" "$KIT/guard-scan" --format tsv --default-tip "$CZB" --range "$cz_tip^!"
expect_status 1 "context: removing one line of a known two-line pair"
expect_out "public-value-change${TAB}privacy${TAB}$cz_tip${TAB}PUBLIC-VALUE-CHANGE: points.txt " \
    "context: removing one line of a known two-line pair, rule and commit"
# a pair brought together by deleting the lines between its numbers
cx_commit "$CZ" fourth points.txt "lat $ZLAT\na\nb\nc\nd\nlon $ZLON\n"
CZB=$(git -C "$CZ" rev-parse HEAD)
cx_commit "$CZ" fifth points.txt "lat $ZLAT\na\nlon $ZLON\n"
run_in "$CZ" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$CZB"
expect_status 1 "context: a pair brought within three lines by a deletion"
expect_out "private-zone" "context: a pair brought within three lines by a deletion, rule"

# Scan the changed commit alone. A previous edit must never satisfy
# the assertion about the current change.
cz_check() { # <status> <rule or -> <description> [unpublished]
    local tip policy=(--default-tip "$CZB")
    if [ "${4:-}" = unpublished ]; then policy=(--no-default-tip); fi
    tip=$(git -C "$CZ" rev-parse HEAD)
    run_in "$CZ" "$KIT/guard-scan" --format tsv "${policy[@]}" --range "$tip^!"
    expect_status "$1" "context: $3"
    if [ "$2" != - ]; then
        expect_out "$2${TAB}privacy${TAB}$tip${TAB}" "context: $3, rule and commit"
        expect_out "points.txt" "context: $3, path"
    fi
}
# The sign of a degree value includes its hemisphere.
cz_north="${ZLAT#-} N\n${ZLON#-} E\n"
cz_south="${ZLAT#-} S\n${ZLON#-} W\n"
cx_commit "$CZ" north points.txt "$cz_north"
CZB=$(git -C "$CZ" rev-parse HEAD)
cx_commit "$CZ" south points.txt "$cz_south"
cz_check 1 private-zone "a different hemisphere is a new pair"
run_in "$CZ" "$KIT/guard-scan" --format tsv --no-default-tip --range 'HEAD^!'
expect_status 1 "context: hemisphere without suppression"
expect_out "private-zone${TAB}privacy${TAB}$(git -C "$CZ" rev-parse HEAD)${TAB}" "context: hemisphere rule"
CZB=$(git -C "$CZ" rev-parse HEAD)
cx_commit "$CZ" note points.txt "first $cz_south"
cz_check 0 - "same hemisphere reworded"
expect_out "suppressed" "context: known hemisphere counted"
cx_commit "$CZ" north points.txt "$cz_north"
cz_check 1 public-value-change "the opposite hemisphere does not restore a pair"

# A three-decimal endpoint is part of the old pair when the other
# endpoint supplies the required precision. Either one can disappear.
for cz_order in short-first short-last; do
    cz_short="lat $ZLAT3\n"
    cz_long="lon $ZLON\n"
    if [ "$cz_order" = short-first ]; then
        cz_pair="$cz_short$cz_long"
    else
        cz_pair="$cz_long$cz_short"
    fi
    cx_commit "$CZ" pair points.txt "$cz_pair"
    CZB=$(git -C "$CZ" rev-parse HEAD)
    cx_commit "$CZ" note points.txt "${cz_pair/lat/checked lat}"
    cz_check 0 - "$cz_order, reword the short endpoint"
    cx_commit "$CZ" remove points.txt "$cz_long"
    cz_check 1 public-value-change "$cz_order, remove the short endpoint"
    cx_commit "$CZ" pair points.txt "$cz_pair"
    CZB=$(git -C "$CZ" rev-parse HEAD)
    cx_commit "$CZ" remove points.txt "$cz_short"
    cz_check 1 public-value-change "$cz_order, remove the long endpoint"
done
cx_commit "$CZ" short points.txt "lat $ZLAT3\nlon ${ZLON%?}\n"
CZB=$(git -C "$CZ" rev-parse HEAD)
cx_commit "$CZ" remove points.txt "lat $ZLAT3\n"
cz_check 0 - "two short endpoints do not make a split pair"

# Replacing the intervening lines can move unchanged endpoints
# across the three-line limit without a pure deletion or insertion.
cx_commit "$CZ" far points.txt "$ZLAT\na\nb\nc\n$ZLON\n"
CZB=$(git -C "$CZ" rev-parse HEAD)
cx_commit "$CZ" nearer points.txt "$ZLAT\nnew\n$ZLON\n"
cz_check 1 private-zone "replacement brings endpoints together" unpublished
cz_check 0 - "both numbers already public in the same path"
expect_out "suppressed" "context: newly adjacent public numbers counted"
CZB=$(git -C "$CZ" rev-parse HEAD)
cx_commit "$CZ" nearby points.txt "$ZLAT\nother\nline\n$ZLON\n"
cz_check 0 - "replacement keeps endpoints within three lines" unpublished
cx_commit "$CZ" apart points.txt "$ZLAT\nx\ny\nz\n$ZLON\n"
cz_check 1 public-value-change "replacement separates endpoints"
CZB=$(git -C "$CZ" rev-parse HEAD)
cx_commit "$CZ" stillfar points.txt "$ZLAT\none\ntwo\nthree\n$ZLON\n"
cz_check 0 - "replacement keeps endpoints outside three lines"
cx_commit "$CZ" limit points.txt "$ZLAT\nnext\nlast\n$ZLON\n"
cz_check 1 private-zone "replacement brings endpoints exactly three lines apart" unpublished

# An encoded block assembled across commits.
CO="$TMP/cx-opaque"
new_repo "$CO"
CO_LINE() { awk -v n="$1" 'BEGIN { a = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
    for (i = 0; i < 64; i++) printf "%s", substr(a, (i * 7 + n) % 64 + 1, 1); printf "\n" }'; }
co_lines() { local i; for i in $(seq "$1" "$2"); do CO_LINE "$i"; done; }
co_lines 1 1 > "$CO/blob.txt"
git -C "$CO" add blob.txt && git -C "$CO" commit -q --no-verify -m one
COB=$(git -C "$CO" rev-parse HEAD)
co_lines 1 16 > "$CO/blob.txt"
git -C "$CO" add blob.txt && git -C "$CO" commit -q --no-verify -m two
run_in "$CO" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$COB"
expect_status 1 "opaque: fifteen lines appended to one committed line"
expect_out "opaque-run" "opaque: fifteen lines appended, rule"
co_lines 1 10 > "$CO/blob.txt"
git -C "$CO" add blob.txt && git -C "$CO" commit -q --no-verify -m three
COB=$(git -C "$CO" rev-parse HEAD)
co_lines 1 20 > "$CO/blob.txt"
git -C "$CO" add blob.txt && git -C "$CO" commit -q --no-verify -m four
run_in "$CO" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$COB"
expect_status 1 "opaque: ten lines appended to ten committed lines"
{ co_lines 1 9; echo "# separator"; co_lines 10 18; } > "$CO/blob.txt"
git -C "$CO" add blob.txt && git -C "$CO" commit -q --no-verify -m five
COB=$(git -C "$CO" rev-parse HEAD)
co_lines 1 18 > "$CO/blob.txt"
git -C "$CO" add blob.txt && git -C "$CO" commit -q --no-verify -m six
run_in "$CO" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$COB"
expect_status 1 "opaque: deleting the line between two committed halves"
expect_out "opaque-run" "opaque: deleting the line between two halves, rule"
# a block of another width above the change does not hide it
{ awk 'BEGIN { for (i = 0; i < 76; i++) printf "Q"; printf "\n" }'; co_lines 1 1; } > "$CO/blob.txt"
git -C "$CO" add blob.txt && git -C "$CO" commit -q --no-verify -m seven
COB=$(git -C "$CO" rev-parse HEAD)
{ awk 'BEGIN { for (i = 0; i < 76; i++) printf "Q"; printf "\n" }'; co_lines 1 16; } > "$CO/blob.txt"
git -C "$CO" add blob.txt && git -C "$CO" commit -q --no-verify -m eight
run_in "$CO" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$COB"
expect_status 1 "opaque: a wider line above the assembled block"
# ordinary text next to a short encoded value stays clean
printf 'id: %s\nname: plain\n' "$(CO_LINE 3)" > "$CO/cfg.txt"
git -C "$CO" add cfg.txt && git -C "$CO" commit -q --no-verify -m nine
COB=$(git -C "$CO" rev-parse HEAD)
printf 'id: %s\nname: plain words\n' "$(CO_LINE 3)" > "$CO/cfg.txt"
git -C "$CO" add cfg.txt && git -C "$CO" commit -q --no-verify -m ten
run_in "$CO" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$COB"
expect_status 0 "opaque: an edit next to one encoded line passes"
# the same assembly in a staged change
co_lines 1 12 > "$CO/staged.txt"
git -C "$CO" add staged.txt && git -C "$CO" commit -q --no-verify -m eleven
co_lines 1 17 > "$CO/staged.txt"
git -C "$CO" add staged.txt
run_in "$CO" "$KIT/guard-scan" --format tsv --staged --no-default-tip
expect_status 1 "opaque: staged lines appended to a committed block"
git -C "$CO" commit -q --no-verify -m twelve
# a line of another width directly above a block within one change, and in
# a text
{ awk 'BEGIN { for (i = 0; i < 76; i++) printf "Q"; printf "\n" }'; co_lines 1 16; } > "$CO/new.txt"
git -C "$CO" add new.txt
run_in "$CO" "$KIT/guard-scan" --format tsv --staged --no-default-tip
expect_status 1 "opaque: a wider first line above an added block"
git -C "$CO" commit -q --no-verify -m thirteen
et_text commit-message "wrapped encoded run below a wider line" 1 "fix: add data

$(awk 'BEGIN { for (i = 0; i < 76; i++) printf "Q" }')
$(co_lines 1 16)"
# a clean merge that puts two blocks next to one line of the base
co_lines 1 1 > "$CO/m.txt"
git -C "$CO" add m.txt && git -C "$CO" commit -q --no-verify -m m-base
COB=$(git -C "$CO" rev-parse HEAD)
git -C "$CO" checkout -q -b op-a
{ co_lines 2 9; co_lines 1 1; } > "$CO/m.txt"
git -C "$CO" add m.txt && git -C "$CO" commit -q --no-verify -m op-a
git -C "$CO" checkout -q -b op-b "$COB"
{ co_lines 1 1; co_lines 10 17; } > "$CO/m.txt"
git -C "$CO" add m.txt && git -C "$CO" commit -q --no-verify -m op-b
git -C "$CO" merge -q --no-edit op-a > /dev/null
run_in "$CO" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$COB"
expect_status 1 "opaque: a clean merge assembles a block"
expect_out "opaque-run" "opaque: a clean merge assembles a block, rule"

# A clean merge that brings a coordinate pair together.
CM="$TMP/cx-merge"
new_repo "$CM"
priv_setup "$CM"
mkdir -p "$CM/fixtures"
cx_commit "$CM" base fixtures/p.txt "f1\nf2\nf3\nf4\nf5\nf6\n"
CMB=$(git -C "$CM" rev-parse HEAD)
git -C "$CM" checkout -q -b side-a
cx_commit "$CM" a fixtures/p.txt "f1\nlat $ZLAT\nf3\nf4\nf5\nf6\n"
git -C "$CM" checkout -q -b side-b "$CMB"
cx_commit "$CM" b fixtures/p.txt "f1\nf2\nf3\nlon $ZLON\nf5\nf6\n"
cm_a=$(git -C "$CM" rev-parse side-a)
cm_b=$(git -C "$CM" rev-parse side-b)
run_in "$CM" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$CMB"
expect_status 0 "merge: control, one component per branch"
git -C "$CM" merge -q --no-edit "$cm_a" > /dev/null
cm_tip=$(git -C "$CM" rev-parse HEAD)
[ "$(git -C "$CM" show -s --format=%P HEAD)" = "$cm_b $cm_a" ] && ok || bad "merge: expected parents B A"
run_in "$CM" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$CMB"
expect_status 1 "merge: a clean merge brings a coordinate pair together"
expect_out "private-zone${TAB}privacy${TAB}$cm_tip${TAB}" "merge: zone in B A"
expect_out "fixtures/p.txt" "merge: path in B A"
# the same with the parents in the other order
git -C "$CM" checkout -q side-a
git -C "$CM" merge -q --no-edit "$cm_b" > /dev/null
cm_tip=$(git -C "$CM" rev-parse HEAD)
[ "$(git -C "$CM" show -s --format=%P HEAD)" = "$cm_a $cm_b" ] && ok || bad "merge: expected parents A B"
run_in "$CM" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$CMB"
expect_status 1 "merge: a clean merge brings a coordinate pair together, other parent order"
expect_out "private-zone${TAB}privacy${TAB}$cm_tip${TAB}" "merge: zone in A B"
expect_out "fixtures/p.txt" "merge: path in A B"
# an ordinary clean merge of unrelated changes passes
git -C "$CM" checkout -q -b side-c "$CMB"
cx_commit "$CM" c fixtures/p.txt "f1\nf2 changed\nf3\nf4\nf5\nf6\n"
git -C "$CM" checkout -q -b side-d "$CMB"
cx_commit "$CM" d fixtures/p.txt "f1\nf2\nf3\nf4\nf5 changed\nf6\n"
git -C "$CM" merge -q --no-edit side-c > /dev/null
run_in "$CM" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$CMB"
expect_status 0 "merge: an ordinary clean merge passes"
# changes on neighbouring lines are a conflict; a resolution that keeps a
# line of each parent joins them where the conflict markers were
CT="$TMP/cx-merge-term"
new_repo "$CT"
priv_setup "$CT"
mkdir -p "$CT/fixtures"
cx_commit "$CT" base fixtures/t.txt "f1\nf2\nf3\nf4\n"
CTB=$(git -C "$CT" rev-parse HEAD)
git -C "$CT" checkout -q -b side-a
cx_commit "$CT" a fixtures/t.txt "f1\nwe went to $CX_A1\nf3\nf4\n"
git -C "$CT" checkout -q -b side-b "$CTB"
cx_commit "$CT" b fixtures/t.txt "f1\nf2\n$CX_A2 last week\nf4\n"
git -C "$CT" merge -q --no-edit side-a > /dev/null 2>&1
printf 'f1\nwe went to %s\n%s last week\nf4\n' "$CX_A1" "$CX_A2" > "$CT/fixtures/t.txt"
git -C "$CT" add fixtures/t.txt
git -C "$CT" commit -q --no-verify --no-edit
run_in "$CT" "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not "$CTB"
expect_status 1 "merge: a resolution keeps the two halves of a term"
expect_out "private-term" "merge: a resolution keeps the two halves of a term, rule"

# Store one-file trees without applying checkout filters. The two parents
# are siblings and the scan sees only the merge unless a range is given.
MS="$TMP/cx-stored"
new_repo "$MS"
priv_setup "$MS"
ms_file=sample_test.go
ms_tree() {
    local oid
    if [ "$1" = absent ]; then git -C "$MS" mktree < /dev/null; return; fi
    oid=$(printf '%b' "$1" | git -C "$MS" hash-object -w --stdin) || return 1
    printf '%s blob %s\t%s\n' "${3:-100644}" "$oid" "${2:-$ms_file}" | git -C "$MS" mktree
}
ms_parents() {
    ms_base=$(git -C "$MS" commit-tree "$(ms_tree "$1")" -m base) &&
    ms_a=$(git -C "$MS" commit-tree "$(ms_tree "$2" "${4:-$ms_file}")" -p "$ms_base" -m "${5:-left}") &&
    ms_b=$(git -C "$MS" commit-tree "$(ms_tree "$3")" -p "$ms_base" -m right) || exit 2
}
ms_merge() {
    local tree
    tree=$(ms_tree "$1" "${2:-$ms_file}" "${3:-100644}") || exit 2
    ms_tip=$(git -C "$MS" commit-tree "$tree" -p "$ms_a" -p "$ms_b" -m result) || exit 2
}
ms_auto() {
    ms_merge "$@"
    [ "$(git -C "$MS" merge-tree --write-tree "$ms_a" "$ms_b")" = "$(git -C "$MS" rev-parse "$ms_tip^{tree}")" ] \
        || { echo "unexpected automatic merge of $ms_a $ms_b" >&2; exit 2; }
}
ms_check() { # label, status, rule, path, optional range arguments
    local label="stored merge: $1" want="$2" rule="$3" path="$4" before
    shift 4
    if [ "$#" -eq 0 ]; then set -- --no-default-tip --range "$ms_tip^!"; fi
    before=$(git -C "$MS" rev-parse HEAD 'HEAD^{tree}' && git -C "$MS" write-tree) || exit 2
    run_in "$MS" "$KIT/guard-scan" --format tsv "$@"
    expect_status "$want" "$label"
    if [ "$want" -eq 1 ]; then
        expect_out "$rule${TAB}privacy${TAB}$ms_tip${TAB}" "$label rule and commit"
        if ! printf '%s\n' "$OUT" | grep -F "$rule${TAB}privacy${TAB}$ms_tip${TAB}" | grep -Fq -- "$path"; then
            bad "$label path $path"; show
        else ok; fi
    elif [ "$want" -eq 0 ]; then
        expect_no_out "${TAB}privacy${TAB}" "$label clean"
    fi
    [ "$before" = "$(git -C "$MS" rev-parse HEAD 'HEAD^{tree}' && git -C "$MS" write-tree)" ] \
        && ok || bad "$label changed the checkout or index"
}
printf '* merge=union\n' > "$MS/.git/info/attributes"
ms_parents "base\n" "$CX_A1\n" "$CX_A2\n"
ms_auto "$CX_A1\n$CX_A2\n"
ms_check "union joins a listed term" 1 private-term "$ms_file" --no-default-tip --range "$ms_tip" --not "$ms_base"
ms_check "union with published parents" 1 private-term "$ms_file"
ms_parents "base\n" "$CX_A1\n" "ordinary\n"
ms_auto "$CX_A1\nordinary\n"
ms_check "union of unrelated words" 0 - -
: > "$MS/.git/info/attributes"

ms_pad=$(printf 'unchanged line %s\n' {1..10})
for ms_end in "$ZLON" plain; do
    ms_parents "one\nmiddle\nthree\n$ms_pad\n" "$ZLAT\nmiddle\nthree\n$ms_pad\n" \
        "one\nmiddle\n$ms_end\n$ms_pad\n" renamed_test.go
    ms_auto "$ZLAT\nmiddle\n$ms_end\n$ms_pad\n" renamed_test.go
    if [ "$ms_end" = plain ]; then
        ms_check "rename and ordinary edit" 0 - -
    else
        ms_check "rename and edit" 1 private-zone renamed_test.go --no-default-tip --range "$ms_tip" --not "$ms_base"
        ms_check "renamed path with published parents" 1 private-zone renamed_test.go
    fi
done

ms_note="<!-- start\nend -->"
ms_root=$(printf '<%s/>' "$E_GPX")
for ms_end in "$ms_root" "<other/>"; do
    ms_parents "intro\n$ms_note\n<body/>\n" "$ms_note\n<body/>\n" "intro\n$ms_note\n$ms_end\n"
    ms_auto "$ms_note\n$ms_end\n"
    if [ "$ms_end" = "$ms_root" ]; then
        ms_check "automatic document root" 1 fitness-data "$ms_file" --no-default-tip --range "$ms_tip" --not "$ms_base"
        expect_count 1 '^fitness-data' "stored merge: one document check"
    else
        ms_check "ordinary document root" 0 - -
    fi
done

ms_parents "$ZLAT old\nmiddle\n$ZLON old\n" "$ZLAT left\nmiddle\n$ZLON old\n" "$ZLAT old\nmiddle\n$ZLON right\n"
ms_auto "$ZLAT left\nmiddle\n$ZLON right\n"
ms_check "reworded public pair" 0 - - --default-tip "$ms_base" --range "$ms_tip" --not "$ms_base"
expect_out 'private match(es) suppressed' "stored merge: known pair suppressed"
ms_check "pair without a public reference" 1 private-zone "$ms_file"
ms_clean=$(git -C "$MS" commit-tree "$(ms_tree 'clean\n')" -p "$ms_base" -m clean)
ms_check "pair no longer at default tip" 1 private-zone "$ms_file" --default-tip "$ms_clean" --range "$ms_tip^!"

ms_parents "a\nb\nc\n" "x\nb\nc\n" "a\nb\ny\n"
ms_auto "x\nb\ny\n"
ms_check "normal text" 0 - -
git -C "$MS" config core.bigFileThreshold 1
ms_check "text with a small local threshold" 0 - -
ms_parents "a\nb\nc\n" "$ZLAT\nb\nc\n" "a\nb\n$ZLON\n"
ms_auto "$ZLAT\nb\n$ZLON\n"
ms_check "small local threshold with published parents" 1 private-zone "$ms_file"
git -C "$MS" config --unset core.bigFileThreshold
ms_check "ordinary threshold with published parents" 1 private-zone "$ms_file"

ms_parents "one\nplaceholder\nthree\n" "two\nplaceholder\nthree\n" "one\nplaceholder\nfour\n"
printf '* filter=fold\n' > "$MS/.git/info/attributes"
git -C "$MS" config filter.fold.clean "sed 's/placeholder/$PT_A/g'"
git -C "$MS" config merge.renormalize true
ms_auto "two\n$PT_A\nfour\n"
ms_check "renormalized term" 1 private-term "$ms_file"
git -C "$MS" config merge.renormalize false
ms_check "same term without renormalization" 1 private-term "$ms_file"
ms_auto "two\nplaceholder\nfour\n"
git -C "$MS" config merge.renormalize true
ms_check "unchanged stored placeholder" 0 - -
: > "$MS/.git/info/attributes"
git -C "$MS" config --unset merge.renormalize

ms_parents "base\n" "left\n" "right\n" "$ms_file" "$PT_A"
ms_merge "ordinary\n"
ms_check "conflict label only" 0 - -
ms_merge "resolved $PT_A\n"
ms_check "term in the actual resolution" 1 private-term "$ms_file"
ms_parents "base\n" "left\n" "right\n"
ms_merge "ordinary\n"
ms_check "text resolution" 0 - -
printf '* -diff\n' > "$MS/.git/info/attributes"
ms_check "resolution under a binary attribute" 1 binary "$ms_file"
: > "$MS/.git/info/attributes"
ms_parents 'base\0data' 'left\0data' 'right\0data'
ms_merge 'new\0data'
ms_check "binary resolution" 1 binary "$ms_file"
ms_merge 'left\0data'
ms_check "inherited binary" 0 - -

ms_parents "$ZLAT\n$ZLON base\n" "$ZLAT\n$ZLON left\n" "$ZLAT\n$ZLON right\n"
ms_merge "$ZLAT\nordinary\n"
ms_check "resolved removal with unchanged partner" 1 public-value-change "$ms_file" --default-tip "$ms_base" --range "$ms_tip" --not "$ms_base"
expect_count 1 '^public-value-change' "stored merge: one report for the same removal"
ms_merge "$ZLAT\n$ZLON resolved\n"
ms_check "resolution keeps the public pair" 0 - - --default-tip "$ms_base" --range "$ms_tip^!"
ms_parents "base\n" "left\n" "$PT_A\n"
ms_merge "left\n"
ms_check "first tree drops second parent value" 1 public-value-change "$ms_file"
ms_merge "$PT_A\n"
ms_check "inherit the second tree" 0 - -
ms_merge absent
ms_check "delete a parent file" 1 public-value-change "$ms_file"
expect_out 'deleted file' "stored merge: report a full deletion"
ms_merge "relative" "$ms_file" 120000
ms_check "replace a parent file with a link" 1 public-value-change "$ms_file"

# A complete inherited match is not a new value, even when both branches
# edit the same file. A new match in that file must still be found.
ms_parents "a\nb\nc\n" "$CX_A1\n$CX_A2\nb\nc\n" "a\nb\n$HOME_PATH\n"
ms_auto "$CX_A1\n$CX_A2\nb\n$HOME_PATH\n"
ms_check "inherit both edits" 0 - -
ms_merge "$CX_A1\n$CX_A2\nb\n$HOME_PATH\n$PW_A\n"
ms_check "new word next to inherited matches" 1 private-word "$ms_file"
expect_count 1 "${TAB}privacy${TAB}" "stored merge: only the new word"
ms_parents "a\nb\nc\n" "$ZLAT\n$ZLON\nb\nc\n" "a\nb\nchanged\n"
ms_auto "$ZLAT\n$ZLON\nb\nchanged\n"
ms_check "inherited pair" 0 - -

ms_parents "base\n" "left\n" "right\n"
ms_merge "ordinary\n"
ms_check "available stored objects" 0 - -
for ms_object in "$ms_a" "$ms_b" "$ms_tip"; do
    ms_id=$(git -C "$MS" rev-parse "$ms_object:$ms_file") || exit 2
    ms_loose="$MS/.git/objects/${ms_id:0:2}/${ms_id:2}"
    mv "$ms_loose" "$TMP/ms-blob" || exit 2
    ms_check "missing stored blob" 2 - -
    expect_out "$ms_id" "stored merge: missing object ID"
    mv "$TMP/ms-blob" "$ms_loose" || exit 2
done

ms_head=$(co_lines 1 8)
ms_tail=$(co_lines 9 16)
ms_parents "first\nmiddle\nlast\n" "$ms_head\n$ms_tail\nmiddle\nlast\n" "first\nmiddle\nnew\n"
ms_auto "$ms_head\n$ms_tail\nmiddle\nnew\n"
ms_check "inherited encoded block" 0 - -
ms_parents "first\nlast\n" "$ms_head\nlast\n" "first\n$ms_tail\n"
ms_merge "$ms_head\n$ms_tail\n"
ms_check "joined encoded block" 1 opaque-run "$ms_file"

ms_file=reading.txt
ms_parents "base\n" "lat:\n" "$ZLAT\n"
ms_merge "lat:\n$ZLAT\n"
ms_check "joined coordinate key" 1 coordinate-key "$ms_file"
ms_merge "lat:\nnone\n"
ms_check "key without a number" 0 - -
ms_file=sample_test.go

ms_file=CHANGELOG.md
ms_parents "base\n" "left\n" "$PT_A\n"
ms_merge "$WF_WORD\n"
run_in "$MS" "$KIT/guard-scan" --format tsv --redact --no-default-tip --range "$ms_tip^!"
expect_status 1 "stored merge: redact a second-parent removal"
expect_out "public-value-change${TAB}privacy${TAB}$ms_tip${TAB}" "stored merge: redact removal at merge"
expect_out "workflow-wording${TAB}wording${TAB}$ms_tip${TAB}" "stored merge: wording beside removal"
expect_no_out "$ms_file" "stored merge: hide the path for both comparisons"
expect_no_out "$WF_WORD" "stored merge: hide wording for both comparisons"
ms_file=sample_test.go

ms_parents "base\n" "left\n" "right\n"
ms_merge "ordinary\n"
printf '* -diff\n' > "$MS/.git/info/attributes"
ms_id=$(git -C "$MS" rev-parse "$ms_b:$ms_file") || exit 2
ms_loose="$MS/.git/objects/${ms_id:0:2}/${ms_id:2}"
mv "$ms_loose" "$TMP/ms-blob" || exit 2
ms_check "missing second parent binary" 2 - -
expect_out "$ms_id" "stored merge: missing binary object ID"
mv "$TMP/ms-blob" "$ms_loose" || exit 2
: > "$MS/.git/info/attributes"

# Compare many paths with the same blobs. Count comparisons instead of
# relying on wall-clock timing.
ms_many() {
    local oid
    oid=$(printf '%b' "$1" | git -C "$MS" hash-object -w --stdin) || return 1
    awk -v id="$oid" 'BEGIN { for (i = 1; i <= 64; i++) print "100644 blob " id "\tfile" i }' | git -C "$MS" mktree
}
ms_base=$(git -C "$MS" commit-tree "$(ms_many 'one\ntwo\nthree\n')" -m base)
ms_a=$(git -C "$MS" commit-tree "$(ms_many 'a\ntwo\nthree\n')" -p "$ms_base" -m left)
ms_b=$(git -C "$MS" commit-tree "$(ms_many 'one\ntwo\nb\n')" -p "$ms_base" -m right)
ms_tip=$(git -C "$MS" commit-tree "$(ms_many 'a\ntwo\nb\n')" -p "$ms_a" -p "$ms_b" -m merge)
ms_trace="$TMP/merge-trace"
run_in "$MS" env GIT_TRACE="$ms_trace" "$KIT/guard-scan" --format tsv --no-default-tip --range "$ms_tip" --not "$ms_base"
expect_status 0 "stored merge: many shared files"
ms_calls=$(grep -Ec 'built-in: git (diff|diff-tree|log) ' "$ms_trace")
[ "$ms_calls" -gt 0 ] && [ "$ms_calls" -le 3 ] && ok || bad "stored merge: $ms_calls comparisons for 64 paths"

# Attributes that suppress the textual patch of a removal.
CA="$TMP/cx-attr"
new_repo "$CA"
priv_setup "$CA"
mkdir -p "$CA/fixtures"
cx_commit "$CA" first fixtures/notes.txt "about $PT_A\n"
CAB=$(git -C "$CA" rev-parse HEAD)
git -C "$CA" rm -q fixtures/notes.txt
run_in "$CA" "$KIT/guard-scan" --format tsv --staged --default-tip "$CAB"
expect_status 1 "attributes: control, deleting a file with a known value"
printf 'fixtures/* -diff\n' > "$CA/.git/info/attributes"
run_in "$CA" "$KIT/guard-scan" --format tsv --staged --default-tip "$CAB"
expect_status 1 "attributes: deleting a file with a known value under -diff"
expect_out "public-value-change" "attributes: deleting under -diff, rule"
git -C "$CA" commit -q --no-verify -m delete
run_in "$CA" "$KIT/guard-scan" --format tsv --default-tip "$CAB" --range HEAD --not "$CAB"
expect_status 1 "attributes: range, deleting a file with a known value under -diff"
# a large text file under -diff: the whole previous file is read
CA2="$TMP/cx-attr-large"
new_repo "$CA2"
priv_setup "$CA2"
mkdir -p "$CA2/fixtures"
{ awk 'BEGIN { for (i = 0; i < 3000; i++) printf "filler line %d of a long text file\n", i }'; printf 'about %s\n' "$PT_A"; } > "$CA2/fixtures/long.txt"
git -C "$CA2" add fixtures/long.txt && git -C "$CA2" commit -q --no-verify -m first
CA2B=$(git -C "$CA2" rev-parse HEAD)
printf 'fixtures/* -diff\n' > "$CA2/.git/info/attributes"
git -C "$CA2" rm -q fixtures/long.txt
run_in "$CA2" "$KIT/guard-scan" --format tsv --staged --default-tip "$CA2B"
expect_status 1 "attributes: deleting a large text file with a known value under -diff"
expect_out "public-value-change" "attributes: deleting a large text file under -diff, rule"
# a file with binary content is not read as text
mkdir -p "$CA2/assets"
{ printf 'about %s\n' "$PT_A"; printf 'x\000y\n'; } > "$CA2/assets/blob.bin"
git -C "$CA2" add assets/blob.bin && git -C "$CA2" commit -q --no-verify -m second
CA2C=$(git -C "$CA2" rev-parse HEAD)
git -C "$CA2" rm -q assets/blob.bin
run_in "$CA2" "$KIT/guard-scan" --format tsv --staged --default-tip "$CA2C"
expect_status 0 "attributes: deleting a file with binary content"
expect_no_out "public-value-change" "attributes: deleting a file with binary content"
# Even a NUL in the partial output cannot make a failed read conclusive.
mkdir "$TMP/cx-od"
printf '%s\n' '#!/bin/sh' 'printf " 00\n"' 'exit 1' > "$TMP/cx-od/od"
chmod +x "$TMP/cx-od/od"
run_in "$CA2" env PATH="$TMP/cx-od:$PATH" "$KIT/guard-scan" --staged --default-tip "$CA2C"
expect_status 2 "attributes: failed binary probe"
expect_out "cannot read blob $(git -C "$CA2" rev-parse HEAD:assets/blob.bin) (od 1," "attributes: failed probe names the blob"
[ "$(git -C "$CA2" diff --cached --name-status)" = "D${TAB}assets/blob.bin" ] && ok || bad "attributes: deletion must remain staged"
# a change under -diff that keeps the known value is no removal
mkdir -p "$CA2/notes"
printf 'about %s\nfirst\n' "$PT_A" > "$CA2/notes/keep.txt"
git -C "$CA2" add notes/keep.txt && git -C "$CA2" commit -q --no-verify -m third
CA2D=$(git -C "$CA2" rev-parse HEAD)
printf 'notes/* -diff\n' >> "$CA2/.git/info/attributes"
printf 'about %s\nsecond\n' "$PT_A" > "$CA2/notes/keep.txt"
git -C "$CA2" add notes/keep.txt
run_in "$CA2" "$KIT/guard-scan" --format tsv --staged --default-tip "$CA2D"
expect_no_out "public-value-change" "attributes: a change under -diff that keeps a known value"
printf 'about nothing\nsecond\n' > "$CA2/notes/keep.txt"
git -C "$CA2" add notes/keep.txt
run_in "$CA2" "$KIT/guard-scan" --format tsv --staged --default-tip "$CA2D"
expect_out "public-value-change" "attributes: a change under -diff that drops a known value"

# A replacement still needs its own sign-off when the old blob is binary.
CB="$TMP/cx-binary"
new_repo "$CB"
priv_setup "$CB"
mkdir -p "$CB/frontend/public" "$CB/.githooks"
CB_PATH="frontend/public/frame.$E_PNG"
cx_commit "$CB" original "$CB_PATH" "${B_PNG}old"
CB_BASE=$(git -C "$CB" rev-parse HEAD)
printf '%bnew' "$B_PNG" > "$CB/$CB_PATH"
git -C "$CB" add "$CB_PATH"
CB_OID=$(git -C "$CB" rev-parse ":$CB_PATH")
run_in "$CB" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "binary replacement: unsigned"
expect_out "media-signoff${TAB}privacy${TAB}staged${TAB}MEDIA-SIGNOFF: $CB_PATH" "binary replacement: unsigned finding"
[ "$(git -C "$CB" rev-parse ":$CB_PATH")" = "$CB_OID" ] && [ "$(git -C "$CB" rev-parse HEAD)" = "$CB_BASE" ] \
    && ok || bad "binary replacement: unsigned blob must stay staged"
printf '%s %s\n' "$CB_OID" "$CB_PATH" > "$CB/.githooks/media-signoff.txt"
git -C "$CB" add .githooks/media-signoff.txt
run_in "$CB" "$KIT/guard-scan" --format tsv --staged
expect_status 0 "binary replacement: signed off"
git -C "$CB" commit -qm replace
cx_range "$CB" "$CB_BASE"
expect_status 0 "binary replacement: signed off in range"
cx_commit "$CB" listed "$CB_PATH" "about $PT_A\n"
printf '%bother' "$B_PNG" > "$CB/$CB_PATH"
git -C "$CB" add "$CB_PATH"
printf '%s %s\n' "$(git -C "$CB" rev-parse ":$CB_PATH")" "$CB_PATH" >> "$CB/.githooks/media-signoff.txt"
git -C "$CB" add .githooks/media-signoff.txt
run_in "$CB" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "binary replacement: sign-off cannot authorize a removed text value"
expect_out "public-value-change${TAB}privacy${TAB}staged${TAB}PUBLIC-VALUE-CHANGE: $CB_PATH" "binary replacement: removed text value"
expect_count 1 '^[^[:space:]]+[[:space:]]+privacy' "binary replacement: only the removal blocks"

# The legacy pattern list in the value rules.
CL="$TMP/cx-legacy"
new_repo "$CL"
printf '%s\n' 'ZzLegacyTerm' > "$TMP/cx-legacy.re"
cx_commit "$CL" first notes.txt "a zzlegacyterm b\nother\n"
CLB=$(git -C "$CL" rev-parse HEAD)
cx_commit "$CL" second notes.txt "other\n"
run_in "$CL" env SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS="$TMP/cx-legacy.re" \
    "$KIT/guard-scan" --format tsv --default-tip "$CLB" --range HEAD --not "$CLB"
expect_status 1 "legacy list: removing a known match"
expect_out "public-value-change" "legacy list: removing a known match, rule"
cx_commit "$CL" third notes.txt "the zzlegacyterm b, reworded\nother\n"
run_in "$CL" env SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS="$TMP/cx-legacy.re" \
    "$KIT/guard-scan" --format tsv --default-tip "$CLB" --range HEAD --not HEAD~1
expect_status 0 "legacy list: rewording a line with a known match"
run_in "$CL" env SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS="$TMP/cx-legacy.re" \
    "$KIT/guard-scan" --format tsv --no-default-tip --range HEAD --not HEAD~1
expect_status 1 "legacy list: the same line without a known value blocks"
cx_commit "$CL" fourth other.txt "x zzlegacyterm\n"
run_in "$CL" env SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS="$TMP/cx-legacy.re" \
    "$KIT/guard-scan" --format tsv --default-tip "$CLB" --range HEAD --not HEAD~1
expect_status 1 "legacy list: a known match in another file blocks"
# staged: a known match on a reworded line passes, with the suppression note
printf 'one zzlegacyterm again\nother\n' > "$CL/notes.txt"
git -C "$CL" add notes.txt
run_in "$CL" env SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS="$TMP/cx-legacy.re" \
    "$KIT/guard-scan" --format tsv --staged --default-tip "$CLB"
expect_status 0 "legacy list: staged, a known match on a reworded line"
expect_out "suppressed" "legacy list: staged, the suppression is reported"

# Use the same regular expressions in the changed and reference
# images. A substring in ordinary text is not an anchored match.
cl_check() { # <status> <rule or -> <description>
    local tip
    tip=$(git -C "$CL" rev-parse HEAD)
    run_in "$CL" env SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS="$TMP/cx-legacy.re" \
        "$KIT/guard-scan" --format tsv --default-tip "$CLB" --range "$tip^!"
    expect_status "$1" "legacy: $3"
    if [ "$2" != - ]; then
        expect_out "$2${TAB}privacy${TAB}$tip${TAB}" "legacy: $3, rule and commit"
        expect_out "notes.txt" "legacy: $3, path"
    fi
}
cl_word=$(printf 'Zzmo%s' rall)
printf '^%s$\n' "$cl_word" > "$TMP/cx-legacy.re"
cx_commit "$CL" embedded notes.txt "a${cl_word}b\n"
CLB=$(git -C "$CL" rev-parse HEAD)
cx_commit "$CL" single notes.txt "$cl_word\n"
cl_check 1 private-pattern "a substring does not suppress a whole line"
CLB=$(git -C "$CL" rev-parse HEAD)
cx_commit "$CL" casing notes.txt "${cl_word,,}\n"
cl_check 0 - "same whole line with a different case"
expect_out "suppressed" "legacy: anchored match counted"
cx_commit "$CL" embedded notes.txt "a${cl_word}b\n"
cl_check 1 public-value-change "a substring does not restore a whole line"
printf '%s\n' "$PT_OV1" "$PT_OV2" > "$TMP/cx-legacy.re"
cx_commit "$CL" first notes.txt "$PT_OV1\n"
CLB=$(git -C "$CL" rev-parse HEAD)
cx_commit "$CL" overlap notes.txt "new $PT_OV1 ${PT_OV2#* }\n"
cl_check 1 private-pattern "a second pattern starts inside a known match"
CLB=$(git -C "$CL" rev-parse HEAD)
cx_commit "$CL" both notes.txt "both $PT_OV1 ${PT_OV2#* }\n"
cl_check 0 - "two known overlapping matches"
cx_commit "$CL" first notes.txt "only $PT_OV1\n"
cl_check 1 public-value-change "a second overlapping match disappeared"
printf '%s[[:space:]]%s\n' "${PT_OV1% *}" "${PT_OV1#* }" > "$TMP/cx-legacy.re"
cl_tab="${PT_OV1/ /$TAB}"
cx_commit "$CL" tab notes.txt "old $cl_tab\n"
CLB=$(git -C "$CL" rev-parse HEAD)
cx_commit "$CL" note notes.txt "new $cl_tab\n"
cl_check 0 - "unchanged tab in a match"
expect_out "suppressed" "legacy: tab-bearing match counted"
cx_commit "$CL" space notes.txt "new $PT_OV1\n"
cl_check 1 private-pattern "a space is a different value"
expect_out "public-value-change${TAB}privacy${TAB}$(git -C "$CL" rev-parse HEAD)${TAB}" "legacy: tab removed"

# ---------------------------------------------------------------------------
# E-mail addresses: a noreply or no-reply local part has no exception of its
# own; reserved names, the bare local host and the one legacy attribution
# trailer line pass.
# ---------------------------------------------------------------------------
EM="$TMP/em-noreply"
new_repo "$EM"
EM_DOM="zz-service.$(printf 'o%s' rg)"
EM_LEG="$(printf 'Co-authored-by: GPT-%s <noreply@open%s.com>' 5.5 ai)"
em_text() { # <description> <expected status> <text>
    printf 'fix: x\n\n%s\n' "$3" > "$TMP/em-msg"
    run_in "$EM" "$KIT/guard-scan" --text-file "$TMP/em-msg" --profile commit-message
    expect_status "$2" "e-mail: $1"
}
em_text "no-reply on an invented domain" 1 "See no-reply@$EM_DOM"
em_text "noreply on an invented domain" 1 "See noreply@$EM_DOM"
em_text "no-reply on reserved names and the bare local host" 0 "See noreply@sub.example.com, no-reply@zz.test and noreply@localhost"
em_text "the legacy attribution trailer" 0 "$EM_LEG"
em_text "the trailer address outside the trailer line" 1 "write to $(printf 'noreply@open%s.com' ai)"
em_text "the trailer with more text on its line" 1 "$EM_LEG and more"
run_in "$EM" "$KIT/guard-scan" --text-file "$TMP/em-msg" --profile public-body
expect_status 1 "e-mail: public-body, the trailer address with more text"
mkdir -p "$EM/src"
{ printf 'a noreply@%s\n' "$EM_DOM"; printf '%s\n' "$EM_LEG"; printf 'b noreply@zz.test\n'; } > "$EM/src/m.txt"
git -C "$EM" add -A
run_in "$EM" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "e-mail: file, noreply on an invented domain"
expect_out "PII_EMAIL: 1 personal email address(es) in diff (samples: noreply@$EM_DOM,)" "e-mail: file, only the invented domain counts"
printf 'x %s y\n' "$(printf 'noreply@open%s.com' ai)" > "$EM/src/m.txt"
git -C "$EM" add -A
run_in "$EM" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "e-mail: file, the trailer address outside the trailer line"

# The file e-mail check runs on real diffs. Add the entire kit in one
# staged change, then put the trailer address in ordinary prose.
EKIT="$TMP/em-kit"
new_repo "$EKIT"
mkdir "$EKIT/.githooks"
cp -p "$KIT"/* "$EKIT/.githooks/"
git -C "$EKIT" add .githooks
run_in "$EKIT" "$KIT/guard-scan" --format tsv --staged
expect_status 0 "e-mail: hook files added together"
expect_no_out "pii-email${TAB}" "e-mail: hook sources contain no address outside a trailer"
printf '# contact %s\n' "$(printf 'noreply@open%s.com' ai)" >> "$EKIT/.githooks/guard-scan"
git -C "$EKIT" add .githooks/guard-scan
run_in "$EKIT" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "e-mail: address in a hook comment"
expect_out "pii-email${TAB}privacy${TAB}staged${TAB}PII_EMAIL: 1 " "e-mail: hook comment counted"

# ---------------------------------------------------------------------------
# Repository discovery: the work tree git uses must not belong to another
# repository (its local configuration would apply).
# ---------------------------------------------------------------------------
EW="$TMP/ew-repo"
new_repo "$EW"
new_repo "$TMP/ew-other"
run_in "$TMP/ew-other" env GIT_DIR="$EW/.git" "$KIT/guard-scan" --check-env
expect_status 2 "work tree: GIT_DIR from the work tree of another repository"
expect_out "belongs to another repository" "work tree: GIT_DIR from another work tree, message"
run_in "$EW" env GIT_DIR="$EW/.git" GIT_WORK_TREE="$TMP/ew-other" "$KIT/guard-scan" --check-env
expect_status 2 "work tree: GIT_WORK_TREE of another repository"
git -C "$EW" config core.worktree "$TMP/ew-other"
run_in "$EW" env GIT_DIR="$EW/.git" "$KIT/guard-scan" --check-env
expect_status 2 "work tree: core.worktree naming another repository's work tree"
git -C "$EW" config --unset core.worktree
run_in "$EW" env GIT_DIR=.git "$KIT/guard-scan" --check-env
expect_status 0 "work tree: GIT_DIR of the repository itself"
git -C "$EW" worktree add -q -b ew-wt "$TMP/ew-wt" main
run_in "$TMP/ew-wt" "$KIT/guard-scan" --check-env
expect_status 0 "work tree: a linked worktree"
git init -q --bare "$TMP/ew-bare.git"
mkdir -p "$TMP/ew-files"
run_in "$TMP/ew-files" env GIT_DIR="$TMP/ew-bare.git" GIT_WORK_TREE="$TMP/ew-files" "$KIT/guard-scan" --check-env
expect_status 0 "work tree: a bare repository with a separate work tree"

# ---------------------------------------------------------------------------
# Content sniffing of every added or changed blob: binary content behind a
# diff driver of any name, document starts read from the resulting blob,
# structured formats whatever their name and layout.
# ---------------------------------------------------------------------------
SN_BIN='\000\001\002'
SN="$TMP/sn-attr"
new_repo "$SN"
SNB=$(git -C "$SN" rev-parse HEAD)
for _drv in unset unspecified set zz-text; do
    git -C "$SN" config "diff.$_drv.binary" false
    printf 'f-%s.txt diff=%s\n' "$_drv" "$_drv" >> "$SN/.git/info/attributes"
    printf 'plain %s\n%btail\n' "$_drv" "$SN_BIN" > "$SN/f-$_drv.txt"
    git -C "$SN" add "f-$_drv.txt"
    run_in "$SN" "$KIT/guard-scan" --format tsv --staged
    expect_status 1 "sniffing: diff driver named '$_drv'"
    expect_out "BINARY: f-$_drv.txt" "sniffing: diff driver named '$_drv', binary finding"
    git -C "$SN" commit -q --no-verify -m "add $_drv"
done
for _drv in unset unspecified set zz-text; do
    [ "$(git -C "$SN" check-attr diff -- "f-$_drv.txt")" = "f-$_drv.txt: diff: $_drv" ] \
        && ok || bad "sniffing: range lost the $_drv mapping"
done
[ "$(git -C "$SN" ls-tree HEAD | grep -F "${TAB}f-" | cut -f1 | sort -u | wc -l)" -eq 4 ] \
    && ok || bad "sniffing: expected four distinct driver blobs"
cx_range "$SN" "$SNB"
expect_status 1 "sniffing: range with drivers named like attribute states"
expect_count 4 'BINARY: f-' "sniffing: range, one binary finding per file"
for _drv in unset unspecified set zz-text; do
    sn_id=$(git -C "$SN" log -1 --format=%H -- "f-$_drv.txt")
    expect_out "binary${TAB}privacy${TAB}$sn_id${TAB}BINARY: f-$_drv.txt " "sniffing: range, $_drv"
done
printf 'plain\n' > "$SN/f-unset.txt"
git -C "$SN" add f-unset.txt
run_in "$SN" "$KIT/guard-scan" --format tsv --staged
expect_status 0 "sniffing: ordinary text under the same driver"
git -C "$SN" commit -qm text
cx_range "$SN" HEAD^
expect_status 0 "sniffing: range with ordinary text under the same driver"
rm -f "$SN/.git/info/attributes"

# Check a scan against the stored objects. A refusal must leave both the
# proposed tree and its parent intact.
signoff_scan() { # repository, label, expected status, scan arguments
    local repo="$1" label="$2" want="$3" before after
    shift 3
    before=$(git -C "$repo" rev-parse HEAD && git -C "$repo" write-tree) || exit 2
    tsv_in "$repo" "$KIT/guard-scan" --format tsv "$@"
    expect_status "$want" "$label"
    if [ "$want" = 0 ]; then expect_no_out "${TAB}privacy${TAB}" "$label clean"; fi
    after=$(git -C "$repo" rev-parse HEAD && git -C "$repo" write-tree) || exit 2
    [ "$after" = "$before" ] && ok || bad "$label changed HEAD or the index"
}

# The sign-off list belongs to the index or the range tip. A path can
# have several approved contents, including one restored by a later edit.
SO="$TMP/signoff"
SO_LIST=.githooks/media-signoff.txt
SO_PATH="frontend/public/small icon.$E_PNG"
new_repo "$SO"
SO_BASE=$(git -C "$SO" rev-parse HEAD) || exit 2
mkdir -p "$SO/frontend/public" "$SO/.githooks"
printf '%bfirst' "$B_PNG" > "$SO/$SO_PATH"
git -C "$SO" add -- "$SO_PATH"
SO_FIRST=$(git -C "$SO" rev-parse ":$SO_PATH") || exit 2
printf '%s %s\n' "$SO_FIRST" "$SO_PATH" > "$SO/$SO_LIST"
signoff_scan "$SO" "sign-off in the work tree only" 1 --staged
expect_out "media-signoff${TAB}privacy${TAB}staged${TAB}MEDIA-SIGNOFF: $SO_PATH " "missing index entry"
git -C "$SO" add "$SO_LIST"
signoff_scan "$SO" "image staged with its line" 0 --staged
# White space around a line and between its two parts does not matter;
# the object ID stays complete, lower case and uncommented.
so_line() { # label, expected status, printf format of the list
    # shellcheck disable=SC2059
    printf "$3" "$SO_FIRST" "$SO_PATH" > "$SO/$SO_LIST"
    git -C "$SO" add "$SO_LIST"
    signoff_scan "$SO" "sign-off line: $1" "$2" --staged
    if [ "$2" = 1 ]; then
        expect_out "media-signoff${TAB}privacy${TAB}staged${TAB}MEDIA-SIGNOFF: $SO_PATH " "sign-off line: $1 finding"
    fi
}
so_line "trailing blank" 0 '%s %s \n'
so_line "trailing tab" 0 '%s %s\t\n'
so_line "tab separator" 0 '%s\t%s\n'
so_line "two blanks" 0 '%s  %s\n'
so_line "indented" 0 '  %s %s\n'
so_line "carriage return" 0 '%s %s\r\n'
so_line "after a comment and an empty line" 0 '# approved\n\n%s %s\n'
so_line "commented out" 1 '# %s %s\n'
so_line "path cut short" 1 '%s %.8s\n'
printf '%s %s\n' "${SO_FIRST%?}" "$SO_PATH" > "$SO/$SO_LIST"
git -C "$SO" add "$SO_LIST"
signoff_scan "$SO" "sign-off line: short object ID" 1 --staged
printf '%s %s\n' "$(printf '%s' "$SO_FIRST" | tr 'a-f' 'A-F')x" "$SO_PATH" > "$SO/$SO_LIST"
git -C "$SO" add "$SO_LIST"
signoff_scan "$SO" "sign-off line: object ID with another character" 1 --staged
# A short read must not turn a longer path into an approval for this one.
mkdir "$TMP/short-list"
cat > "$TMP/short-list/git" <<'WRAP'
#!/bin/sh
if [ "$*" = "cat-file blob $LIST_OID" ]; then
    "$REAL_GIT" "$@" | head -c "$PREFIX_BYTES"
    exit $?
fi
exec "$REAL_GIT" "$@"
WRAP
chmod +x "$TMP/short-list/git"
printf '%s %s.more\n' "$SO_FIRST" "$SO_PATH" > "$SO/$SO_LIST"
git -C "$SO" add "$SO_LIST"
so_tree=$(git -C "$SO" write-tree) || exit 2
run_in "$SO" env REAL_GIT="$(command -v git)" PATH="$TMP/short-list:$PATH" \
    LIST_OID="$(git -C "$SO" rev-parse ":$SO_LIST")" PREFIX_BYTES="$((${#SO_FIRST} + 1 + ${#SO_PATH}))" \
    "$KIT/guard-scan" --staged
expect_status 2 "sign-off: incomplete read"
expect_out "incomplete $SO_LIST" "sign-off: incomplete read diagnostic"
[ "$(git -C "$SO" write-tree)" = "$so_tree" ] && [ "$(git -C "$SO" rev-parse HEAD)" = "$SO_BASE" ] \
    && ok || bad "sign-off: incomplete read changed HEAD or the index"
printf '%s %s\n' "$SO_FIRST" "$SO_PATH" > "$SO/$SO_LIST"
git -C "$SO" add "$SO_LIST"
git -C "$SO" commit -qm first || exit 2
SO_ID=$(git -C "$SO" rev-parse HEAD) || exit 2
printf '%bsecond' "$B_PNG" > "$SO/$SO_PATH"
git -C "$SO" add -- "$SO_PATH"
printf '%s %s\n' "$(git -C "$SO" rev-parse ":$SO_PATH")" "$SO_PATH" > "$SO/$SO_LIST"
git -C "$SO" add "$SO_LIST"
git -C "$SO" commit -qm second || exit 2
printf '%s %s\n' "$SO_FIRST" "$SO_PATH" >> "$SO/$SO_LIST"
git -C "$SO" add "$SO_LIST"
for so_order in --date-order --reverse; do
    signoff_scan "$SO" "earlier line replaced ($so_order)" 1 --range "$so_order" "$SO_BASE..HEAD"
    expect_out "media-signoff${TAB}privacy${TAB}$SO_ID${TAB}MEDIA-SIGNOFF: $SO_PATH " "earlier image at its commit"
    expect_count 1 '^media-signoff' "only the earlier image lacks a line"
    expect_out "Add lines, do not replace them" "how to keep earlier contents approved"
done
git -C "$SO" commit -qm "retain both lines" || exit 2
signoff_scan "$SO" "range adding only a line" 0 --range 'HEAD^!'
signoff_scan "$SO" "both versions listed at tip" 0 --range "$SO_BASE..HEAD"
git -C "$SO" show "$SO_ID:$SO_PATH" > "$SO/$SO_PATH" || exit 2
git -C "$SO" add -- "$SO_PATH"
: > "$SO/$SO_LIST"
signoff_scan "$SO" "restore with one existing index line" 0 --staged
git -C "$SO" commit -qm restore || exit 2
signoff_scan "$SO" "restore with one existing tip line" 0 --range 'HEAD^!'
[ "$(git -C "$SO" show "HEAD:$SO_LIST" | grep -Fxc "$SO_FIRST $SO_PATH")" = 1 ] \
    && ok || bad "restore must keep exactly one line for the first image"
SO_COPY="frontend/public/copy.$E_PNG"
cp "$SO/$SO_PATH" "$SO/$SO_COPY"
git -C "$SO" add -- "$SO_COPY"
signoff_scan "$SO" "same blob at another path" 1 --staged
expect_out "media-signoff${TAB}privacy${TAB}staged${TAB}MEDIA-SIGNOFF: $SO_COPY " "unsigned copy"

# Public geodata: the kit's own list releases one content at one path from
# the rules about places, and from nothing else.
GD="$TMP/geodata"
GD_KIT="$TMP/geodata-kit"
GD_LIST="$GD_KIT/public-geodata.txt"
GD_PATH=src/areas/outline.json
cp -Rp "$KIT" "$GD_KIT" || exit 2
new_repo "$GD"
priv_setup "$GD"
mkdir -p "$GD/src/areas" "$GD/.githooks"
GD_BASE=$(git -C "$GD" rev-parse HEAD) || exit 2
gd_file() { # path, lines
    local path="$1"
    shift
    printf '%s\n' "$@" > "$GD/$path"
    git -C "$GD" add -- "$path"
}
gd_list() { # paths whose staged content the kit lists
    local path
    printf '# reviewed\n\n' > "$GD_LIST"
    for path in "$@"; do
        printf '%s %s\n' "$(git -C "$GD" rev-parse ":$path")" "$path" >> "$GD_LIST"
    done
}
gd_scan() { # label, expected status, scan arguments
    local label="$1" want="$2"
    shift 2
    tsv_in "$GD" "$GD_KIT/guard-scan" --format tsv --default-tip "$GD_BASE" "$@"
    expect_status "$want" "public geodata: $label"
}
gd_all() { # label: every rule about places reports the outline
    local rule
    for rule in coordinate coordinate-key private-term private-word private-zone; do
        expect_out "$rule${TAB}privacy${TAB}" "public geodata: $1, $rule"
    done
}
GD_LINES=("[$COORD]" "lat: ${ZLAT#-}" "name: $PT_A" "$PW_A" "[$ZLAT, $ZLON]")
gd_file "$GD_PATH" "${GD_LINES[@]}"
gd_list
gd_scan "without a line" 1 --staged
gd_all "without a line"
gd_list "$GD_PATH"
gd_scan "listed content" 0 --staged
[ -z "$OUT" ] && ok || bad "public geodata: listed content still has findings"
gd_notice() { # label, number of files
    grep -q "findings about places released in $2 file(s)" "$TMP/stderr" && ok || bad "public geodata: notice, $1"
}
gd_notice "one file" 1
git -C "$GD" diff --cached --raw --no-abbrev -p > "$TMP/geodata.diff" || exit 2
tsv_in "$GD" "$GD_KIT/guard-scan" --format tsv --diff-file "$TMP/geodata.diff"
expect_status 1 "public geodata: a diff alone"
# Another file of the same change is checked in full.
gd_file src/areas/other.json "[$COORD]" "$PT_A"
gd_scan "unlisted file next to it" 1 --staged
expect_count 2 . "public geodata: only the unlisted file is reported"
expect_count 2 'src/areas/other\.json:' "public geodata: unlisted file"
gd_list "$GD_PATH" src/areas/other.json
gd_scan "two listed files" 0 --staged
gd_notice "two files" 2
gd_list "$GD_PATH"
git -C "$GD" rm -qf src/areas/other.json
# The same content under another path, with and without the listed file.
cp "$GD/$GD_PATH" "$GD/src/areas/copy.json"
git -C "$GD" add src/areas/copy.json
gd_scan "same content at another path" 1 --staged
gd_all "same content at another path"
expect_no_out "$GD_PATH:" "public geodata: the listed path stays released"
git -C "$GD" rm -qf src/areas/copy.json
# Another content under the listed path, down to a single byte.
gd_file "$GD_PATH" "${GD_LINES[@]}" ""
gd_scan "one more line end" 1 --staged
gd_all "one more line end"
gd_file "$GD_PATH" "$PW_A"
gd_scan "other content at the listed path" 1 --staged
expect_out "private-word${TAB}privacy${TAB}" "public geodata: other content, rule"
gd_file "$GD_PATH" "${GD_LINES[@]}"
git -C "$GD" update-index --chmod=+x "$GD_PATH"
gd_scan "executable file" 1 --staged
git -C "$GD" update-index --chmod=-x "$GD_PATH"
# The list of the change does not count, neither staged nor in a range.
cp "$GD_LIST" "$GD/.githooks/public-geodata.txt"
git -C "$GD" add .githooks/public-geodata.txt
gd_list
gd_scan "list in the change only" 1 --staged
gd_all "list in the change only"
git -C "$GD" commit -qm outline || exit 2
GD_ID=$(git -C "$GD" rev-parse HEAD) || exit 2
gd_scan "list in the range only" 1 --range "$GD_BASE..HEAD"
rm "$GD_LIST"
gd_scan "kit without a list" 1 --range "$GD_BASE..HEAD"
gd_list "$GD_PATH"
gd_scan "listed content in history" 0 --range "$GD_BASE..HEAD"
# Each commit counts on its own, also when the tip is the listed content.
gd_file "$GD_PATH" "${GD_LINES[@]}" "$PW_A $COORD"
git -C "$GD" commit -qm edit || exit 2
GD_EDIT=$(git -C "$GD" rev-parse HEAD) || exit 2
SKADIA_GUARD_ALLOW_PUBLIC_VALUE_CHANGE=1 gd_scan "edit of a listed file in history" 1 --range "$GD_BASE..HEAD"
expect_out "$TAB$GD_EDIT$TAB" "public geodata: the edit is reported"
expect_no_out "$TAB$GD_ID$TAB" "public geodata: the listed commit is not"
# Values that leave a listed file are a visible change like everywhere.
gd_file "$GD_PATH" plain
gd_scan "removed values" 1 --staged
expect_out "public-value-change${TAB}privacy${TAB}" "public geodata: removal rule"
# A merge that brings in the listed file, and one that edits it.
git -C "$GD" reset -q --hard "$GD_BASE"
git -C "$GD" commit -q --allow-empty -m side || exit 2
git -C "$GD" merge -q --no-ff -m merge "$GD_ID" || exit 2
gd_scan "merge with the listed file" 0 --range "$GD_BASE..HEAD"
gd_file "$GD_PATH" "${GD_LINES[@]}" "$COORD_KV"
git -C "$GD" commit -q --amend -m merge || exit 2
GD_MERGE=$(git -C "$GD" rev-parse HEAD) || exit 2
gd_scan "merge that edits the listed file" 1 --range "$GD_BASE..HEAD"
expect_out "$TAB$GD_MERGE$TAB" "public geodata: the edit in the merge is reported"
expect_no_out "$TAB$GD_ID$TAB" "public geodata: the merged commit is not"
# A junction that a removed line creates.
git -C "$GD" reset -q --hard "$GD_BASE"
mkdir -p "$GD/src/areas"
gd_file "$GD_PATH" "${PT_A%% *}" between "${PT_A#* }"
git -C "$GD" commit -qm apart || exit 2
gd_file "$GD_PATH" "${PT_A%% *}" "${PT_A#* }"
gd_list
gd_scan "term across a new junction" 1 --staged
expect_out "private-term${TAB}privacy${TAB}" "public geodata: junction rule"
gd_list "$GD_PATH"
gd_scan "listed content with the junction" 0 --staged
# Every other rule still reads a listed file.
git -C "$GD" reset -q --hard "$GD_BASE"
mkdir -p "$GD/src/areas"
GD_PRIV="${PP_A}outline.json"
mkdir -p "$GD/$PP_A"
GD_RUN=$(head -c 1500 /dev/zero | tr '\0' 'Q') || exit 2
GD_LEGACY="$(printf 'zzlegacy%s' outline)"
printf '%s\n' "$GD_LEGACY" > "$TMP/geodata.re"
gd_file "$GD_PATH" "$COORD" "$HOME_PATH" "$MAIL" "$AWS_KEY" "$GD_RUN" "$GD_LEGACY" "track-morning.$E_FIT"
gd_file "$GD_PRIV" "$COORD"
gd_list "$GD_PATH" "$GD_PRIV"
SKADIA_PUBLIC_CONTENT_PRIVATE_PATTERNS="$TMP/geodata.re" gd_scan "other rules" 1 --staged
expect_no_out "coordinate${TAB}" "public geodata: other rules, place released"
for gd_rule in local-path pii-email secret opaque-run private-pattern sensitive-filename private-path; do
    expect_out "$gd_rule${TAB}privacy${TAB}" "public geodata: other rules, $gd_rule"
done
git -C "$GD" rm -qf "$GD_PRIV"
# A link is no file with geodata, even if the list names its blob.
ln -s "$PW_A" "$GD/src/areas/link.json"
git -C "$GD" add src/areas/link.json
gd_list "$GD_PATH" src/areas/link.json
gd_scan "listed link" 1 --staged
expect_out "private-word${TAB}privacy${TAB}" "public geodata: listed link, rule"
git -C "$GD" rm -qf src/areas/link.json
# A line that is not "<blob id> <path>" stops the scan.
GD_OID=$(git -C "$GD" rev-parse ":$GD_PATH") || exit 2
for gd_line in "${GD_OID:0:12} $GD_PATH" "${GD_OID:0:39}F $GD_PATH" "$GD_OID $GD_PATH " "$GD_OID" "$GD_OID  $GD_PATH" "$GD_OID /$GD_PATH" "$GD_PATH"; do
    printf '%s\n' "$gd_line" > "$GD_LIST"
    gd_scan "malformed line '$gd_line'" 2 --staged
done
git -C "$GD" reset -q --hard "$GD_BASE"
gd_scan "malformed line, nothing to report" 2 --staged
rm "$GD_LIST"
ln -s missing "$GD_LIST"
gd_scan "list that is a dangling link" 2 --staged

# Exercise the seven stored synthetic fixtures with and without their list.
SF="$TMP/signed-fixtures"
new_repo "$SF"
mkdir -p "$SF/$SF_DIR" "$SF/.githooks"
for sf_name in type32_monitoring_b type32_monitoring_b_large type44_hrv_night type44_hrv_night_large \
    type49_sleep type58_spo2 type68_monitor_main; do
    sf_file="$SF_DIR/sample_$sf_name.$E_FIT"
    git -C "$REPO_ROOT" cat-file blob "HEAD:$sf_file" > "$SF/$sf_file" || exit 2
done
git -C "$SF" add "$SF_DIR"
signoff_scan "$SF" "fixtures without a tracked list" 1 --staged
expect_count 7 '^fitness-data' "the kit copy cannot approve any fixture"
expect_out "fitness-data${TAB}privacy${TAB}staged${TAB}FITNESS_DATA: $SF_PATH " "missing fixture list"
cp "$KIT/media-signoff.txt" "$SF/$SO_LIST"
git -C "$SF" add "$SO_LIST"
signoff_scan "$SF" "seven original fixtures with their lines" 0 --staged
git -C "$SF" commit -qm "add synthetic fixtures" || exit 2
signoff_scan "$SF" "original fixtures in history" 0 --range 'HEAD^!'

# A plain replacement of a binary file can have no text hunk at all.
for sf_kind in signature opaque utf16 plain; do
    case "$sf_kind" in
        signature) printf '%bchanged' "$B_FIT" ;;
        opaque) printf '\000\377\001\002' ;;
        utf16) printf '%b' "$B_UTF16" ;;
        plain) printf 'plain replacement\n' ;;
    esac > "$SF/$SF_PATH"
    git -C "$SF" add "$SF_PATH"
    signoff_scan "$SF" "changed fixture: $sf_kind" 1 --staged
    expect_out "fitness-data${TAB}privacy${TAB}staged${TAB}FITNESS_DATA: $SF_PATH " "unsigned fixture: $sf_kind"
    expect_out "$SO_LIST needs a line" "fixture guidance: $sf_kind"
    if [ "$sf_kind" = opaque ] || [ "$sf_kind" = utf16 ]; then
        expect_out "binary${TAB}privacy${TAB}staged${TAB}BINARY: $SF_PATH " "binary gate: $sf_kind fixture"
    fi
    sf_id=$(git -C "$SF" commit-tree "$(git -C "$SF" write-tree)" -p HEAD -m sample) || exit 2
    signoff_scan "$SF" "unsigned fixture in history: $sf_kind" 1 --range "$sf_id^!"
    expect_out "fitness-data${TAB}privacy${TAB}$sf_id${TAB}FITNESS_DATA: $SF_PATH " "fixture in history: $sf_kind"
    printf '%s %s\n' "$(git -C "$SF" rev-parse ":$SF_PATH")" "$SF_PATH" >> "$SF/$SO_LIST"
    git -C "$SF" add "$SO_LIST"
    signoff_scan "$SF" "changed fixture with matching line: $sf_kind" 0 --staged
    git -C "$SF" commit -qm "update synthetic fixture" || exit 2
done
signoff_scan "$SF" "all fixture versions listed" 0 --range HEAD
SF_OTHER="$SF_DIR/other.$E_FIT"
printf '%bchanged' "$B_FIT" > "$SF/$SF_OTHER"
git -C "$SF" add "$SF_OTHER"
printf '%s %s\n' "$(git -C "$SF" rev-parse ":$SF_OTHER")" "$SF_OTHER" >> "$SF/$SO_LIST"
git -C "$SF" add "$SO_LIST"
signoff_scan "$SF" "unlisted fitness path with a line" 1 --staged
expect_out "fitness-data${TAB}privacy${TAB}staged${TAB}FITNESS_DATA: $SF_OTHER " "only exact fixture paths qualify"

# Font approval applies even when no text hunk reaches the line rules.
FO="$TMP/font"
FO_PATH=frontend/public/type.otf
new_repo "$FO"
priv_setup "$FO"
mkdir -p "$FO/frontend/public" "$FO/.githooks"
printf 'OTTO\000\001about %s\n' "$PT_A" > "$FO/frontend/public/data.bin"
git -C "$FO" add frontend/public/data.bin
signoff_scan "$FO" "font bytes under another name" 1 --staged
expect_out "binary${TAB}privacy${TAB}staged${TAB}BINARY: frontend/public/data.bin " "opaque font bytes"
git -C "$FO" mv frontend/public/data.bin "$FO_PATH" || exit 2
for fo_kind in binary attribute text; do
    case "$fo_kind" in
        attribute) printf '*.otf -diff\n' > "$FO/.gitattributes"; git -C "$FO" add .gitattributes ;;
        text) printf 'OTTO\nabout %s\n' "$PT_A" > "$FO/$FO_PATH"; git -C "$FO" add "$FO_PATH" ;;
    esac
    signoff_scan "$FO" "unsigned font: $fo_kind" 1 --staged
    expect_out "media-signoff${TAB}privacy${TAB}staged${TAB}MEDIA-SIGNOFF: $FO_PATH " "font approval: $fo_kind"
    expect_no_out "BINARY: $FO_PATH" "font signature matched: $fo_kind"
done
git -C "$FO" rm -q --cached .gitattributes && rm "$FO/.gitattributes" || exit 2
printf 'plain text\n' > "$FO/$FO_PATH"
git -C "$FO" add "$FO_PATH"
printf '%s %s\n' "$(git -C "$FO" rev-parse ":$FO_PATH")" "$FO_PATH" > "$FO/$SO_LIST"
git -C "$FO" add "$SO_LIST"
signoff_scan "$FO" "approval cannot replace a font signature" 1 --staged
expect_out "binary${TAB}privacy${TAB}staged${TAB}BINARY: $FO_PATH — content does not start with a signature" "signed plain text"

# Two siblings, one with an approved binary font and the other with an
# unrelated edit. Only the merge introduces the text in the font.
printf 'OTTO\000\001plain font bytes\n' > "$FO/$FO_PATH"
git -C "$FO" add "$FO_PATH"
printf '%s %s\n' "$(git -C "$FO" rev-parse ":$FO_PATH")" "$FO_PATH" > "$FO/$SO_LIST"
git -C "$FO" add "$SO_LIST"
fo_side=$(git -C "$FO" commit-tree "$(git -C "$FO" write-tree)" -p HEAD -m font) || exit 2
signoff_scan "$FO" "signed font parent" 0 --range "$fo_side^!"
printf 'more\n' >> "$FO/README.md"
git -C "$FO" commit -qm notes -- README.md || exit 2
printf 'OTTO\nabout %s\n' "$PT_A" > "$FO/$FO_PATH"
git -C "$FO" add "$FO_PATH"
fo_merge=$(git -C "$FO" commit-tree "$(git -C "$FO" write-tree)" -p HEAD -p "$fo_side" -m merge) || exit 2
signoff_scan "$FO" "unsigned font in merge result" 1 --range "HEAD^..$fo_merge"
expect_out "media-signoff${TAB}privacy${TAB}$fo_merge${TAB}MEDIA-SIGNOFF: $FO_PATH " "font approval at merge"
expect_count 1 '^media-signoff' "only the merge needs a new line"

# A blob shared with ordinary text must retain the strongest metadata
# requirement of all its paths, even across different commits.
SM_PAD=$(printf '%400s' '')
SM_MARK=$(printf 'GPS%s' Latitude)
signed_media() { # label, expected status, asset name, bytes, optional copy
    local repo path="frontend/public/$3" tree base id
    repo=$(mktemp -d "$TMP/signed.XXXXXXXX") || exit 2
    new_repo "$repo"
    base=$(git -C "$repo" rev-parse HEAD)
    mkdir -p "$repo/frontend/public" "$repo/.githooks"
    printf '%b' "$4" > "$repo/$path"
    git -C "$repo" add -- "$path"
    printf '%s %s\n' "$(git -C "$repo" rev-parse ":$path")" "$path" > "$repo/.githooks/media-signoff.txt"
    git -C "$repo" add .githooks/media-signoff.txt
    if [ -n "${5:-}" ]; then
        cp "$repo/$path" "$repo/frontend/public/$5"
        git -C "$repo" add "frontend/public/$5"
    fi
    tree=$(git -C "$repo" write-tree)
    tsv_in "$repo" "$KIT/guard-scan" --format tsv --staged
    expect_status "$2" "signed media: $1"
    if [ "$2" = 1 ]; then
        expect_out "media-metadata${TAB}privacy${TAB}staged${TAB}MEDIA-METADATA: $path " "signed media: $1"
        expect_count 1 '^media-' "signed media: $1, metadata alone"
    fi
    [ "$(git -C "$repo" write-tree)" = "$tree" ] && ok || bad "signed media: $1 changed index"
    if [ -n "${5:-}" ]; then
        git -C "$repo" commit -qm asset -- .githooks/media-signoff.txt "$path"
        id=$(git -C "$repo" rev-parse HEAD)
        git -C "$repo" commit -qm copy
        cx_range "$repo" "$base"
        expect_status "$2" "signed media: $1, separate commits"
        [ "$2" = 0 ] || expect_out "media-metadata${TAB}privacy${TAB}$id${TAB}MEDIA-METADATA: $path " "signed media: $1, asset commit"
    fi
}
signed_media "text first" 1 music.mp3 "$SM_PAD\n$SM_MARK\n" a.txt
signed_media "asset first" 1 music.mp3 "$SM_PAD\n$SM_MARK\n" z.txt
signed_media "no metadata" 0 music.mp3 "$SM_PAD\nplain\n" a.txt
for sm_name in fig.txt fig.svg; do
    signed_media "short vector $sm_name" 1 "$sm_name" "<svg><metadata>$SM_MARK</metadata></svg>"
    signed_media "long vector $sm_name" 1 "$sm_name" "<svg><metadata>$SM_PAD$SM_MARK</metadata></svg>"
    signed_media "clean vector $sm_name" 0 "$sm_name" "<svg><metadata>${SM_PAD}plain</metadata></svg>"
done
signed_media "marker before vector root" 1 fig.txt "<!--$SM_PAD\n$SM_MARK-->\n<svg/>"
signed_media "ordinary XML with comment" 0 fig.txt "<!--$SM_PAD\n$SM_MARK-->\n<zz/>"
for sm_name in drawing.psd sample.db music.mp3; do
    signed_media "binary marker $sm_name" 1 "$sm_name" "8BPS\000$SM_PAD$SM_MARK"
    signed_media "clean binary $sm_name" 0 "$sm_name" "8BPS\000${SM_PAD}plain"
done
signed_media "vector design marker" 1 drawing.ai "vector\n$SM_MARK"
signed_media "clean vector design" 0 drawing.ai "vector\nplain"
signed_media "font metadata" 1 type.otf "OTTO\000$SM_PAD$SM_MARK"

# Document starts: fitness and SVG roots behind any prolog layout.
SD="$TMP/sn-doc"
new_repo "$SD"
mkdir -p "$SD/data"
SD_R="$(printf 'g%s' px)"
SD_T="$(printf 'TrainingCenter%s' Database)"
sd_case() { # <description> <expected status> <expected text or ""> <path> <content (printf %b)>
    printf '%b' "$5" > "$SD/$4"
    git -C "$SD" add -- "$4"
    run_in "$SD" "$KIT/guard-scan" --format tsv --staged
    expect_status "$2" "document start: $1"
    [ -z "$3" ] || expect_out "$3" "document start: $1, finding"
    git -C "$SD" commit -q --no-verify -m "$1"
}
sd_case "declaration over two lines" 1 "FITNESS_DATA: data/a.xml" data/a.xml \
    "<?xml version=\"1.0\"\n  encoding=\"UTF-8\"?>\n<$SD_R version=\"1.1\">\n</$SD_R>\n"
sd_case "processing instruction and comment over several lines" 1 "FITNESS_DATA: data/b" data/b \
    "\357\273\277<?xml version=\"1.0\"?>\n<?zz-pi a=\"1\"\n b=\"2\"?>\n<!-- one\n two -->\n<ns:$SD_T\n xmlns:ns=\"x\">\n</ns:$SD_T>\n"
sd_case "document type with an internal subset" 1 "FITNESS_DATA: data/c.txt" data/c.txt \
    "<!DOCTYPE $SD_R [\n  <!ENTITY zz \"a>b\">\n  <!ELEMENT $SD_R ANY>\n]>\n<$SD_R/>\n"
SD_RULE="fitness-data${TAB}privacy${TAB}staged${TAB}FITNESS_DATA: data"
sd_case "apostrophe in a subset comment" 1 "$SD_RULE/quote " data/quote \
    "<!DOCTYPE $SD_R [<!-- user's note -->]><$SD_R/>"
sd_case "bracket in a subset comment" 1 "$SD_RULE/bracket " data/bracket \
    "<!DOCTYPE $SD_R [<!-- [\n -->]><$SD_R/>"
sd_case "subset instruction and quoted delimiters" 1 "$SD_RULE/pi " data/pi \
    "<!DOCTYPE $SD_R [<?note [\n '?> <!ENTITY q \"<!-- [\">]><$SD_R/>"
sd_case "non-ASCII namespace prefix" 1 "$SD_RULE/local " data/local \
    "<ø:$SD_R xmlns:ø=\"urn:test\"/>"
sd_case "ordinary namespaced root after subset" 0 "" data/ordinary \
    "<!DOCTYPE ø:zz [<!-- user's [ --><?note ] ?>]><ø:zz xmlns:ø=\"urn:test\"><$SD_R/></ø:zz>"
sd_case "another root element" 0 "" data/d.xml "<?xml version=\"1.0\"?>\n<zzroot>\n<$SD_R/>\n</zzroot>\n"
sd_case "a root name later in a text" 0 "" data/e.txt "notes about <$SD_R> files\n"
# a document whose root arrives in a later commit than its declaration
printf '<?xml version="1.0"?>\n' > "$SD/data/split.xml"
git -C "$SD" add -A && git -C "$SD" commit -q --no-verify -m decl
SDB=$(git -C "$SD" rev-parse HEAD)
printf '<?xml version="1.0"?>\n<%s version="1.1">\n</%s>\n' "$SD_R" "$SD_R" > "$SD/data/split.xml"
git -C "$SD" add -A
run_in "$SD" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "document start: root added after the declaration, staged"
git -C "$SD" commit -q --no-verify -m root
cx_range "$SD" "$SDB"
expect_status 1 "document start: root added after the declaration, range"
expect_out "FITNESS_DATA: data/split.xml" "document start: root added after the declaration, finding"
# SVG by its root element
sd_case "standalone SVG under another name" 1 "MEDIA-SIGNOFF: data/fig.xml" data/fig.xml \
    "<?xml version=\"1.0\"?>\n<!-- drawing -->\n<svg xmlns=\"http://www.w3.org/2000/svg\"><rect width=\"1\" height=\"1\"/></svg>\n"
sd_case "inline SVG in a page" 0 "" data/page.html "<html><body><svg width=\"1\"></svg></body></html>\n"

# Notebooks, dumps and storage pointers by content.
SC="$TMP/sn-types"
new_repo "$SC"
mkdir -p "$SC/notes"
sc_case() { # <description> <expected status> <expected text or ""> <path> <content (printf %b)>
    printf '%b' "$5" > "$SC/$4"
    git -C "$SC" add -- "$4"
    run_in "$SC" "$KIT/guard-scan" --format tsv --staged
    expect_status "$2" "content type: $1"
    [ -z "$3" ] || expect_out "$3" "content type: $1, finding"
    git -C "$SC" commit -q --no-verify -m "$1"
}
sc_case "compact notebook without extension" 1 "NOTEBOOK: notes/analysis" notes/analysis \
    '{"cells":[],"metadata":{},"nbformat":4,"nbformat_minor":5}\n'
sc_case "notebook member with its colon on the next line" 1 "NOTEBOOK: notes/nb2.json" notes/nb2.json \
    '{"cells": [], "nbformat"\n\n   : 4}\n'
sc_case "JSON that only mentions the member name" 0 "" notes/plain.json '{"note": "the nbformat key"}\n'
sc_case "custom dump prefix without NUL" 1 "DATABASE: notes/backup" notes/backup 'PGDMP plain prefix\nmore\n'
sc_case "plain dump header" 1 "DATABASE: notes/dump.sql" notes/dump.sql \
    '--\n-- PostgreSQL database dump\n--\n\nSET x = 1;\n'
sc_case "migration with leading comments" 0 "" notes/0001_init.sql '-- create the table\n-- second line\nCREATE TABLE zz (id int);\n'
sc_case "text starting like short signatures" 0 "" notes/words.txt 'ORCHESTRA and BZh words\n'
sc_case "text with a box name at offset four" 0 "" notes/box.txt 'The ftyp box comes first\n'
SC_LFS="$(printf 'version https://git-%s.github.com/spec/v1' lfs)"
printf '%s\noid sha256:%s\n' "$SC_LFS" "$(printf '%064d' 0)" > "$SC/notes/ptr.bin"
git -C "$SC" add -A && git -C "$SC" commit -q --no-verify -m ptr
printf '%s\noid sha256:%s\nsize 12\n' "$SC_LFS" "$(printf '%064d' 0)" > "$SC/notes/ptr.bin"
git -C "$SC" add -A
run_in "$SC" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "content type: storage pointer changed below its first line"
expect_out "STORAGE-POINTER: notes/ptr.bin" "content type: storage pointer changed below its first line, finding"

# ---------------------------------------------------------------------------
# Binary gate under asset names: an allowed path and an asset extension do
# not verify binary content; it needs a known signature or a sign-off line
# for exactly that blob.
# ---------------------------------------------------------------------------
BA="$TMP/ba-asset"
new_repo "$BA"
mkdir -p "$BA/frontend/public"
BA_BIN='\000\001\002'
for _ext in db pt xlsx psd dmg onnx mbtiles; do
    printf "zz invented asset\n${BA_BIN}tail\n" > "$BA/frontend/public/case.$_ext"
    git -C "$BA" add "frontend/public/case.$_ext"
    run_in "$BA" "$KIT/guard-scan" --format tsv --staged
    expect_status 1 "asset gate: .$_ext with binary content of no known type"
    expect_out "BINARY: frontend/public/case.$_ext — binary content that matches no known file type" "asset gate: .$_ext, finding"
    git -C "$BA" rm -q --cached "frontend/public/case.$_ext"
done
# a sign-off line for exactly this blob lets it pass
git -C "$BA" add frontend/public/case.psd
BA_OID=$(git -C "$BA" rev-parse :frontend/public/case.psd)
mkdir -p "$BA/.githooks"
printf '%s frontend/public/case.psd\n' "$BA_OID" > "$BA/.githooks/media-signoff.txt"
git -C "$BA" add .githooks/media-signoff.txt
run_in "$BA" "$KIT/guard-scan" --format tsv --staged
expect_status 0 "asset gate: signed-off binary asset"
git -C "$BA" commit -q --no-verify -m "asset with sign-off"
# a changed blob needs its own line
printf "zz changed asset\n${BA_BIN}tail\n" > "$BA/frontend/public/case.psd"
git -C "$BA" add frontend/public/case.psd
run_in "$BA" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "asset gate: changed asset without a line for the new blob"
git -C "$BA" reset -q
# A font signature alone no longer suffices. Ordinary text in an asset
# remains subject to text rules only.
printf 'wOFF%s\n' "rest" > "$BA/frontend/public/font.woff"
printf 'plain text under an asset name\n' > "$BA/frontend/public/notes.db"
git -C "$BA" add frontend/public/font.woff frontend/public/notes.db
signoff_scan "$BA" "asset gate: font signature without a line" 1 --staged
expect_out "media-signoff${TAB}privacy${TAB}staged${TAB}MEDIA-SIGNOFF: frontend/public/font.woff " "asset gate: unsigned font"
expect_no_out "notes.db" "asset gate: text under an asset name"
printf '%s frontend/public/font.woff\n' "$(git -C "$BA" rev-parse :frontend/public/font.woff)" >> "$BA/$SO_LIST"
git -C "$BA" add "$SO_LIST"
signoff_scan "$BA" "asset gate: approved font and ordinary text" 0 --staged

# ---------------------------------------------------------------------------
# Symlinks are resolved in the scanned tree (index or commit), with the
# links of that tree, never with the checkout.
# ---------------------------------------------------------------------------
SL="$TMP/sl-tree"
new_repo "$SL"
SLB=$(git -C "$SL" rev-parse HEAD)
sl_branch() { # <branch>: a new branch from the base, checked out
    git -C "$SL" switch -q -c "$1" "$SLB"
}
sl_done() { # <message>: commit and back to main, so the checkout lacks the links
    git -C "$SL" add -A && git -C "$SL" commit -q --no-verify -m "$1"
    git -C "$SL" switch -q main
}
sl_branch sl-up
mkdir -p "$SL/sub"
ln -s .. "$SL/sub/up"
ln -s up/../escape "$SL/sub/out"
sl_done up
cx_range "$SL" "$SLB" sl-up
expect_status 1 "symlink: an intermediate link of another branch leaves the repository"
expect_out "SYMLINK: sub/out → up/../escape resolves outside the repository" "symlink: intermediate link, finding"
sl_branch sl-git
mkdir -p "$SL/sub"
ln -s .. "$SL/sub/up"
ln -s up/.git/hooks "$SL/sub/hk"
sl_done git
cx_range "$SL" "$SLB" sl-git
expect_status 1 "symlink: into .git through an intermediate link"
expect_out "SYMLINK: sub/hk → up/.git/hooks resolves into .git/" "symlink: into .git, finding"
sl_branch sl-cycle
ln -s cb "$SL/ca"
ln -s ca "$SL/cb"
ln -s ca/x "$SL/cc"
sl_done cycle
cx_range "$SL" "$SLB" sl-cycle
expect_status 1 "symlink: links that form a cycle"
expect_out "SYMLINK: cc → ca/x cannot be resolved: the links on its way form a cycle" "symlink: cycle, finding"
sl_branch sl-abs
ln -s /tmp "$SL/tmpdir"
ln -s tmpdir/zz "$SL/via"
sl_done abs
cx_range "$SL" "$SLB" sl-abs
expect_status 1 "symlink: through a link with an absolute target"
expect_out "SYMLINK: via → tmpdir/zz resolves outside the repository (through the link tmpdir)" "symlink: through an absolute link, finding"
sl_branch sl-in
mkdir -p "$SL/sub"
printf 'x\n' > "$SL/sub/f.txt"
ln -s sub "$SL/docs"
ln -s docs/../README.md "$SL/readme-link"
ln -s ../sub/f.txt "$SL/sub/self"
sl_done inside
cx_range "$SL" "$SLB" sl-in
expect_status 0 "symlink: a chain of links that stays inside"
# staged: the index decides, not the work tree
ln -s .. "$SL/up2"
mkdir -p "$SL/s2"
ln -s .. "$SL/s2/up"
git -C "$SL" add s2/up
rm -f "$SL/s2/up"
ln -s up/../escape "$SL/s2/out"
git -C "$SL" add s2/out
run_in "$SL" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "symlink: staged, a link that only the index holds"
expect_out "SYMLINK: s2/out → up/../escape resolves outside the repository" "symlink: staged, index link, finding"
git -C "$SL" reset -q
rm -f "$SL/s2/out"
# a link in the work tree only does not count
mkdir -p "$SL/s3"
ln -s ../up2/x "$SL/s3/l"
git -C "$SL" add s3/l
run_in "$SL" "$KIT/guard-scan" --format tsv --staged
expect_status 0 "symlink: staged, a link that only the work tree holds"
git -C "$SL" reset -q
# targets that cannot be resolved
SL_EMPTY=$(git -C "$SL" hash-object -w --stdin < /dev/null)
SL_NL=$(printf 'a\nb' | git -C "$SL" hash-object -w --stdin)
git -C "$SL" update-index --add --cacheinfo "120000,$SL_EMPTY,e-link"
run_in "$SL" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "symlink: an empty target"
expect_out "SYMLINK: e-link — the link target is empty" "symlink: an empty target, finding"
git -C "$SL" rm -q --cached e-link
git -C "$SL" update-index --add --cacheinfo "120000,$SL_NL,n-link"
run_in "$SL" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "symlink: a target with a line break"
git -C "$SL" rm -q --cached n-link

# ---------------------------------------------------------------------------
# Seal of the private lists: a source that differs from the seal, is missing
# although recorded or exists without being recorded stops every run.
# ---------------------------------------------------------------------------
SE="$TMP/se-seal"
new_repo "$SE"
priv_setup "$SE"
SEP="$SE/.git/skadia-guard/private"
printf 'about %s\n' "$PT_A" > "$TMP/se-term"
se_scan() { run_in "$SE" "$KIT/guard-scan" --text-file "$TMP/se-term" --profile commit-message; }
se_scan
expect_status 1 "seal: no seal outside strict mode, the lists apply"
run_in "$SE" "$KIT/guard-scan" --seal-lists
expect_status 0 "seal: --seal-lists"
expect_out "sealed terms.block.txt: " "seal: names the sealed file"
expect_no_out "$PT_A" "seal: no list content in the output"
if [ "$(stat -c '%a' "$SEP/lists.seal")" = 600 ]; then ok; else bad "seal: mode of the seal file"; fi
se_scan
expect_status 1 "seal: sealed lists apply"
cp -p "$SEP/terms.block.txt" "$TMP/se-terms.saved"
head -c 3 "$TMP/se-terms.saved" > "$SEP/terms.block.txt"
se_scan
expect_status 2 "seal: a list cut short"
expect_out "private list terms.block.txt differs from the seal" "seal: a list cut short, message"
expect_out ".githooks/guard-scan --seal-lists" "seal: the message names the command"
expect_no_out "$PT_A" "seal: no list content in the message"
run_in "$SE" "$KIT/guard-scan" --check-env
expect_status 2 "seal: --check-env reports a differing list"
# same size, other content
tr 'a-z' 'b-za' < "$TMP/se-terms.saved" > "$SEP/terms.block.txt"
se_scan
expect_status 2 "seal: same-size edit"
cp -p "$TMP/se-terms.saved" "$SEP/terms.block.txt"
se_scan
expect_status 1 "seal: restored list matches again"
mv "$SEP/paths.block.txt" "$TMP/se-paths.saved"
se_scan
expect_status 2 "seal: a recorded list missing"
expect_out "private list paths.block.txt is missing, but the seal records it" "seal: missing list, message"
mv "$TMP/se-paths.saved" "$SEP/paths.block.txt"
rm "$SEP/terms.allow.txt"
run_in "$SE" "$KIT/guard-scan" --seal-lists
printf 'zzallowed\n' > "$SEP/terms.allow.txt"
se_scan
expect_status 2 "seal: a list added without sealing again"
expect_out "private list terms.allow.txt exists but the seal does not record it" "seal: added list, message"
run_in "$SE" "$KIT/guard-scan" --seal-lists
se_scan
expect_status 1 "seal: sealed again, the scan runs"
# strict mode requires the seal
git -C "$SE" config skadia.guard.strict true
printf '# gitleaks configuration\n' > "$SE/.gitleaks.toml"
git -C "$SE" add .gitleaks.toml
git -C "$SE" commit -q --no-verify -m "gitleaks configuration"
git -C "$SE" config skadia.guard.allowedEmail dev@example.com
se_scan
expect_status 1 "seal: strict mode with the seal"
mv "$SEP/lists.seal" "$TMP/se-seal.saved"
se_scan
expect_status 2 "seal: strict mode without a seal"
expect_out "strict mode: the private lists in $SEP are not sealed" "seal: strict mode without a seal, message"
run_in "$SE" "$KIT/guard-scan" --check-env
expect_status 2 "seal: --check-env in strict mode without a seal"
# a seal that cannot be read or is malformed, in every mode
cp -p "$TMP/se-seal.saved" "$SEP/lists.seal"
git -C "$SE" config --unset skadia.guard.strict
chmod 000 "$SEP/lists.seal"
if [ -r "$SEP/lists.seal" ]; then ok; else
    se_scan
    expect_status 2 "seal: an unreadable seal"
fi
chmod 600 "$SEP/lists.seal"
for se_bad in "zz-other-format" "$(printf '\tskadia-guard-seal 1\nterms.block.txt\t12\t34:12\textra')" \
    "$(printf '\tskadia-guard-seal 1\nzz.txt\t1\t2:1')" "$(printf '\tskadia-guard-seal 1\nterms.block.txt\tx\t2:1')" \
    "$(printf '\tskadia-guard-seal 1\nterms.block.txt\t5\t2:1\nterms.block.txt\t5\t2:1')"; do
    printf '%s\n' "$se_bad" > "$SEP/lists.seal"
    se_scan
    expect_status 2 "seal: a malformed seal"
    expect_out "the seal of the private lists is malformed" "seal: a malformed seal, message"
done
rm -f "$SEP/lists.seal"
mkdir "$SEP/lists.seal"
se_scan
expect_status 2 "seal: a directory in place of the seal"
rmdir "$SEP/lists.seal"
# --seal-lists without a private directory
SN="$TMP/se-none"
new_repo "$SN"
run_in "$SN" "$KIT/guard-scan" --seal-lists
expect_status 2 "seal: no private directory to seal"
# --check-seal: the seal is required in every mode
run_in "$SE" "$KIT/guard-scan" --check-seal
expect_status 2 "check-seal: lists without a seal"
expect_out "the private lists in $SEP are not sealed" "check-seal: lists without a seal, message"
run_in "$SE" "$KIT/guard-scan" --seal-lists
run_in "$SE" "$KIT/guard-scan" --check-seal
expect_status 0 "check-seal: sealed lists"
printf 'zzother\n' >> "$SEP/terms.allow.txt"
run_in "$SE" "$KIT/guard-scan" --check-seal
expect_status 2 "check-seal: a list differs"
expect_out "private list terms.allow.txt differs from the seal" "check-seal: a list differs, message"
run_in "$SN" "$KIT/guard-scan" --check-seal
expect_status 2 "check-seal: no private directory"
# strict mode with a private directory but no list at all: the missing
# lists are reported, not the seal
SM="$TMP/se-empty"
new_repo "$SM"
mkdir -p "$SM/.git/skadia-guard/private" && chmod 700 "$SM/.git/skadia-guard/private"
printf '# gitleaks configuration\n' > "$SM/.gitleaks.toml"
git -C "$SM" add .gitleaks.toml
git -C "$SM" commit -q --no-verify -m "gitleaks configuration"
git -C "$SM" config skadia.guard.allowedEmail dev@example.com
git -C "$SM" config skadia.guard.strict true
run_in "$SM" "$KIT/guard-scan" --check-env
expect_status 2 "seal: strict mode without any list"
expect_out "terms.block.txt is missing" "seal: strict mode without any list, message"
expect_no_out "not sealed" "seal: strict mode without any list, no seal message"
run_in "$SM" "$KIT/guard-scan" --check-seal
expect_status 2 "check-seal: empty directory without a seal"
expect_out "the private lists in $SM/.git/skadia-guard/private are not sealed" "check-seal: empty directory diagnostic"
if [ ! -e "$SM/.git/skadia-guard/private/lists.seal" ]; then ok; else bad "check-seal: wrote missing seal"; fi

seal_lists "$SE"
cp "$SEP/lists.seal" "$TMP/se-good"
for se_damage in partial newline nul; do
    case "$se_damage" in
        partial) { cat "$TMP/se-good"; printf 'fragment'; } > "$SEP/lists.seal" ;;
        newline) head -c -1 "$TMP/se-good" > "$SEP/lists.seal" ;;
        nul) { cat "$TMP/se-good"; printf '\0'; } > "$SEP/lists.seal" ;;
    esac
    cp "$SEP/lists.seal" "$TMP/se-damaged"
    run_in "$SE" "$KIT/guard-scan" --check-seal
    expect_status 2 "check-seal: damaged final record ($se_damage)"
    expect_out "the seal of the private lists is malformed" "check-seal: final record diagnostic ($se_damage)"
    se_scan
    expect_status 2 "seal: damaged final record on scan ($se_damage)"
    expect_out "the seal of the private lists is malformed" "seal: final record diagnostic ($se_damage)"
    if cmp -s "$TMP/se-damaged" "$SEP/lists.seal"; then ok; else bad "seal: damaged record rewritten"; fi
done
mv "$SEP/lists.seal" "$TMP/se-last"
mkdir "$SEP/lists.seal"
run_in "$SE" "$KIT/guard-scan" --seal-lists
expect_status 2 "seal: refuse directory target"
expect_out "not a regular file: $SEP/lists.seal" "seal: name directory target"
expect_no_out "sealed " "seal: no success on failed replacement"
mv "$SEP/lists.seal" "$TMP/se-dir"
if [ -z "$(ls -A "$TMP/se-dir")" ]; then ok; else bad "seal: wrote inside target directory"; fi
ln -s "$TMP/se-good" "$SEP/lists.seal"
run_in "$SE" "$KIT/guard-scan" --seal-lists
expect_status 2 "seal: refuse link target"
expect_out "not a regular file: $SEP/lists.seal" "seal: name link target"
if [ -L "$SEP/lists.seal" ]; then ok; else bad "seal: replaced link"; fi
rm -f "$SEP/lists.seal"
seal_lists "$SE"
run_in "$SE" "$KIT/guard-scan" --check-seal
expect_status 0 "seal: valid replacement"
se_scan
expect_status 1 "seal: listed term remains blocked"
expect_out "private term (\"$PT_A_LC\")" "seal: listed term named"
printf 'plain words\n' > "$TMP/se-term"
se_scan
expect_status 0 "seal: clean text passes"

# A successful reader must account for the exact objects and bytes requested.
BR_BIN="$TMP/batch-bin"
mkdir "$BR_BIN"
cat > "$BR_BIN/git" <<'WRAP'
#!/bin/sh
case "$1 $2" in
    "cat-file --batch-check="*) stage=sizes ;;
    "cat-file --batch")
        if [ -e "$BR_DIR/sniff" ]; then stage=context; else stage=sniff; fi
        : > "$BR_DIR/sniff" ;;
    *) exec "$BR_GIT" "$@" ;;
esac
[ "$stage" = "$BR_STAGE" ] || exec "$BR_GIT" "$@"
cat > "$BR_DIR/request" || exit 1
"$BR_GIT" "$@" < "$BR_DIR/request" > "$BR_DIR/answer" || exit 1
id=$(head -n 1 "$BR_DIR/request")
case "$BR_FAULT" in
    omit) exit 0 ;;
    extra) cat "$BR_DIR/answer" "$BR_DIR/answer" ;;
    duplicate) sed "2s/.*/$id/" "$BR_DIR/request" | "$BR_GIT" "$@" ;;
    reverse) sed '1h;1d;2G' "$BR_DIR/request" | "$BR_GIT" "$@" ;;
    wrong) sed "1s/^[^ ]*/$BR_OTHER/" "$BR_DIR/answer" ;;
    type) sed '1s/ blob / tree /' "$BR_DIR/answer" ;;
    size) sed '1s/ [0-9]*$/ 1/' "$BR_DIR/answer" ;;
    short) head -c -1 "$BR_DIR/answer" ;;
    missing|ambiguous) printf '%s %s\n' "$id" "$BR_FAULT" ;;
    *) exit 1 ;;
esac
WRAP
chmod +x "$BR_BIN/git"
br_fault() { # repository, stage, fault, message, scan arguments
    local repo=$1 stage=$2 fault=$3 message=$4 tree dir
    shift 4
    tree=$(git -C "$repo" write-tree)
    dir=$(mktemp -d "$TMP/batch.XXXXXXXX") || exit 2
    tsv_in "$repo" env PATH="$BR_BIN:$PATH" BR_DIR="$dir" BR_GIT="$ED_GIT" \
        BR_STAGE="$stage" BR_FAULT="$fault" BR_OTHER="$(git -C "$repo" rev-parse HEAD:README.md)" \
        "$KIT/guard-scan" --format tsv "$@"
    expect_status 2 "batch $stage: $fault"
    if [ -s "$dir/request" ] && [ -z "$OUT" ] && grep -Fq "$message" "$TMP/stderr"; then
        ok
    else
        bad "batch $stage: $fault, expected refusal with $message"
        head -5 "$TMP/stderr" >&2
    fi
    [ "$(git -C "$repo" write-tree)" = "$tree" ] && ok || bad "batch $stage: $fault changed the index"
}
BR="$TMP/batch"
new_repo "$BR"
git -C "$BR" config diff.zz-text.binary false
printf 'f.txt diff=zz-text\n' > "$BR/.git/info/attributes"
printf 'one\n' > "$BR/a"
printf 'ordinary text\n' > "$BR/f.txt"
git -C "$BR" add a f.txt
tsv_in "$BR" "$KIT/guard-scan" --format tsv --staged
expect_status 0 "batch sniff: clean driver input"
printf 'hidden\000bytes\n' > "$BR/f.txt"
git -C "$BR" add f.txt
tsv_in "$BR" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "batch sniff: binary under text driver"
expect_out "binary${TAB}privacy${TAB}staged${TAB}BINARY: f.txt " "batch sniff: binary path"
for br_stage in sizes sniff; do
    for br_fault_name in omit extra wrong type duplicate reverse size short; do
        br_fault "$BR" "$br_stage" "$br_fault_name" "guard-scan: invalid $br_stage response" --staged
    done
done

# The unchanged first line supplies the rest of a wrapped run.
BC="$TMP/batch-context"
new_repo "$BC"
br_line=$(printf '%064d' 0)
cx_commit "$BC" start payload "$br_line\n"
for ((br_i=1; br_i<=14; br_i++)); do printf '%s\n' "$br_line"; done >> "$BC/payload"
git -C "$BC" add payload
tsv_in "$BC" "$KIT/guard-scan" --format tsv --staged
expect_status 0 "batch context: under threshold"
printf '%s\n' "$br_line" >> "$BC/payload"
git -C "$BC" add payload && git -C "$BC" commit -qm extend
br_tip=$(git -C "$BC" rev-parse HEAD)
br_oid=$(git -C "$BC" rev-parse HEAD:payload)
cx_range "$BC" HEAD^
expect_status 1 "batch context: wrapped run"
expect_out "opaque-run${TAB}privacy${TAB}$br_tip${TAB}opaque encoded run in payload:2:" "batch context: wrapped run path"
for br_fault_name in missing ambiguous type wrong size; do
    br_fault "$BC" context "$br_fault_name" "guard-scan: invalid context response for $br_oid" --range HEAD^!
done
for br_fault_name in omit extra short; do
    br_fault "$BC" context "$br_fault_name" "guard-scan: invalid context response" --range HEAD^!
done
priv_setup "$BC"
printf '%s\n' "$PT_A" > "$BC/new-file"
git -C "$BC" add new-file
tsv_in "$BC" "$KIT/guard-scan" --format tsv --default-tip "$br_tip" --staged
expect_status 1 "batch context: absent comparison path"
expect_out "private-term${TAB}privacy${TAB}staged${TAB}private term (\"$PT_A_LC\") in new-file:1:" "batch context: new path"

# An otherwise successful comparison can lose a complete hunk or commit.
DC="$TMP/diff-counts"
new_repo "$DC"
priv_setup "$DC"
cx_commit "$DC" old notes "first\nsecond\n"
printf 'first\n%s\n' "$PT_A" > "$DC/notes"
git -C "$DC" add notes
mkdir "$TMP/diff-reader"
cat > "$TMP/diff-reader/git" <<'WRAP'
#!/bin/sh
case "$1" in diff|diff-tree) ;; *) exec "$DC_GIT" "$@" ;; esac
"$DC_GIT" "$@" > "$DC_FILE" || exit 1
case "$DC_FAULT" in
    hunks) sed '/^@@ /,$d' "$DC_FILE" ;;
    additions) sed 's/^1\t1\t/0\t1\t/' "$DC_FILE" ;;
    removals) sed 's/^1\t1\t/1\t0\t/' "$DC_FILE" ;;
    path) sed 's/^1\t1\tnotes$/1\t1\tother/' "$DC_FILE" ;;
    mixed) sed 's/^1\t1\t/-\t1\t/' "$DC_FILE" ;;
    empty) exit 0 ;;
    parent) sed 's/^guard-commit \([^ ]*\) .*/guard-commit \1 \1/' "$DC_FILE" ;;
    duplicate) cat "$DC_FILE" "$DC_FILE" ;;
esac
WRAP
chmod +x "$TMP/diff-reader/git"
dc_scan() { # <scope> <commit> <arguments>
    local scope=$1 id=$2 tree fault why
    shift 2
    tree=$(git -C "$DC" write-tree)
    tsv_in "$DC" "$KIT/guard-scan" --format tsv "$@"
    expect_status 1 "comparison: $scope control"
    expect_out "private-term${TAB}privacy${TAB}$id${TAB}private term (\"$PT_A_LC\") in notes:2:" "comparison: $scope location"
    for fault in hunks additions removals path mixed empty parent duplicate; do
        case "$fault" in
            hunks|additions|removals) why="numstat line counts do not match patch for record 1" ;;
            path) why="numstat path does not match raw record 1" ;;
            mixed) why="inconsistent binary numstat record" ;;
            empty) [ "$scope" = range ] || continue; why="incomplete range comparison" ;;
            *) [ "$scope" = range ] || continue; why="unexpected commit or parent in range comparison" ;;
        esac
        tsv_in "$DC" env PATH="$TMP/diff-reader:$PATH" DC_GIT="$ED_GIT" DC_FILE="$TMP/real-diff" DC_FAULT="$fault" \
            "$KIT/guard-scan" --format tsv "$@"
        expect_status 2 "comparison: $scope $fault"
        if [ -z "$OUT" ] && grep -Fq "guard-scan.awk: $why" "$TMP/stderr"; then ok; else bad "comparison: $scope $fault diagnostic"; fi
        [ "$(git -C "$DC" write-tree)" = "$tree" ] && ok || bad "comparison: $scope $fault changed the index"
    done
}
dc_scan staged staged --staged
git -C "$DC" commit -qm change
dc_scan range "$(git -C "$DC" rev-parse HEAD)" --range HEAD^!
tsv_in "$DC" "$KIT/guard-scan" --format tsv --range HEAD..HEAD
expect_status 0 "comparison: empty revision walk"
printf 'different\nlines\n' > "$DC/README.md"
git -C "$DC" add README.md
tsv_in "$DC" "$KIT/guard-scan" --format tsv --staged
expect_status 0 "comparison: clean replacement"
git -C "$DC" commit -qm plain
tsv_in "$DC" "$KIT/guard-scan" --format tsv --range HEAD^!
expect_status 0 "comparison: clean range replacement"

# Repeated numbers on one axis must not trigger a scan of all the
# other numbers for each occurrence. Give slow machines ample headroom.
DZ="$TMP/dense-zone"
new_repo "$DZ"
priv_setup "$DZ"
mkdir "$DZ/fixtures"
dz_file=fixtures/row
dz_row() { awk -v n="$1" -v token="$2" 'BEGIN { for (i = 1; i <= n; i++) printf "%s,", token }'; }
dz_scan() {
    git -C "$DZ" add "$dz_file"
    tsv_in "$DZ" timeout 10 "$KIT/guard-scan" --format tsv --staged --no-default-tip
    expect_status "$1" "dense zone: $2"
    if [ "$1" = 1 ]; then
        expect_out "private-zone${TAB}privacy${TAB}staged${TAB}private zone (line 2 of zones.tsv: $ZLAT $ZLON)" "dense zone: $2 pair"
        expect_out "$dz_file:" "dense zone: $2 path"
    fi
}
dz_row 9600 "$ZLAT" > "$DZ/$dz_file"
dz_scan 0 "one axis"
printf '%s\n' "$ZLON" >> "$DZ/$dz_file"
dz_scan 1 "last partner"
{
    dz_row 1800 "$ZLAT"; printf '\ngap\ngap\ngap\n'
    dz_row 1800 "$ZLON"; printf '\n'
} > "$DZ/$dz_file"
git -C "$DZ" add "$dz_file" && git -C "$DZ" commit -qm separated
sed '2,4d' "$DZ/$dz_file" > "$TMP/nearby"
mv "$TMP/nearby" "$DZ/$dz_file"
dz_scan 1 "repeated endpoints at a deletion"
dz_row 1800 "$ZLAT" > "$DZ/$dz_file"
printf '\n' >> "$DZ/$dz_file"
dz_row 1800 "$ZLAT" >> "$DZ/$dz_file"
printf '\n' >> "$DZ/$dz_file"
dz_scan 0 "two rows on the same axis"

# A long row of short tokens stays ordinary text. A run can cross
# a chunk boundary near the end and must be measured in full.
LT="$TMP/long-tokens"
new_repo "$LT"
awk 'BEGIN { for (i = 1; i <= 393100; i++) printf "abc " }' > "$TMP/short-tokens"
for lt_n in 1023 1024; do
    { cat "$TMP/short-tokens"; printf '%0*d\n' "$lt_n" 0; } > "$TMP/tokens"
    tsv_in "$LT" timeout 10 "$KIT/guard-scan" --format tsv --profile public-body --text-file "$TMP/tokens"
    if [ "$lt_n" = 1023 ]; then
        expect_status 0 "long text: separated tokens"
    else
        expect_status 1 "long text: encoded suffix"
        expect_out "opaque-run${TAB}privacy${TAB}" "long text: suffix rule"
        expect_out "opaque encoded run: 1: 1024 consecutive base64 or hex characters" "long text: suffix length"
    fi
done
lt_root=$(printf 'g%s' px)
for lt_name in zz "$lt_root"; do
    printf '<!DOCTYPE %s [<!ENTITY zz "%*s">]><%s/>\n' "$lt_name" 450560 '' "$lt_name" > "$LT/document"
    git -C "$LT" add document
    tsv_in "$LT" timeout 10 "$KIT/guard-scan" --format tsv --staged
    if [ "$lt_name" = zz ]; then
        expect_status 0 "long declaration: plain root"
    else
        expect_status 1 "long declaration: fitness root"
        expect_out "fitness-data${TAB}privacy${TAB}staged${TAB}FITNESS_DATA: document " "long declaration: fitness path"
    fi
done

# Interrupt the engine itself after work directory creation. Use a copy
# with a silent lookup failure to exercise the parent shell independently
# of the diagnostics that git or the lookup normally prints.
EI="$TMP/interruption"
new_repo "$EI"
priv_setup "$EI"
mkdir "$TMP/ei-kit"
cp -p "$KIT/guard-scan.awk" "$KIT"/large-files-allowlist-* "$KIT/opaque-run-allowlist-paths.txt" "$KIT/filename-templates.allow" "$TMP/ei-kit/"
printf 'plain\n' > "$EI/notes"
git -C "$EI" add notes
tsv_in "$EI" "$KIT/guard-scan" --format tsv --staged
expect_status 0 "interruption: clean control"
printf '%s\n' "$PT_A" > "$EI/notes"
git -C "$EI" add notes
ei_index=$(git -C "$EI" write-tree)
tsv_in "$EI" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "interruption: listed control"
expect_out "private-term${TAB}privacy${TAB}staged${TAB}private term (\"$PT_A_LC\") in notes:1:" "interruption: listed path"
for ei_test in HUP INT TERM default_tip default_merge_base; do
    case "$ei_test" in
        HUP|INT|TERM)
            ei_edit='/^    readonly W$/a\    kill -s '"$ei_test"' "$$"'
            ei_why="interrupted by $ei_test" ;;
        default_tip)
            ei_edit='/^default_tip() {/a\    return 2'
            ei_why="cannot determine the default tip" ;;
        default_merge_base)
            ei_edit='/^default_merge_base() {/a\    return 2'
            ei_why="cannot determine the merge base" ;;
    esac
    sed "$ei_edit" "$KIT/guard-scan" > "$TMP/ei-kit/guard-scan" || exit 2
    chmod +x "$TMP/ei-kit/guard-scan"
    tsv_in "$EI" "$TMP/ei-kit/guard-scan" --format tsv --staged
    expect_status 2 "interruption: $ei_test"
    if [ -z "$OUT" ] && [ "$(wc -l < "$TMP/stderr")" -eq 1 ] && grep -Fq "guard-scan: $ei_why" "$TMP/stderr"; then
        ok
    else
        bad "interruption: $ei_test needs one reason on stderr"
        head -5 "$TMP/stderr" >&2
    fi
    if [ "$(git -C "$EI" write-tree)" = "$ei_index" ] && ! compgen -G "$EI/.git/skadia-guard/tmp/run.*" >/dev/null; then
        ok
    else
        bad "interruption: $ei_test changed the index or left a run directory"
    fi
done

# Credential addresses: only the password can mark a development value.
# Use sibling commits so every push is independent of the previous result.
pp_new ec-address
EDA="$TMP/ec-address"
eda_scheme="$(printf 'postgre%s' sql)://"
eda_host=db.zz-cloud.example
eda_pw='zzQv:7p9!k'
eda_base=$(git -C "$EDA" rev-parse HEAD) || exit 2
eda_case() {
    local name=$1 want=$2 address="$eda_scheme$3:$4@$5:5432/$6" tree tip ref received
    local rule='SECRET[POSTGRES_URI_WITH_CREDS]'
    printf 'connect with %s\n' "$address" > "$EDA/address.go"
    git -C "$EDA" add address.go || exit 2
    tree=$(git -C "$EDA" write-tree) || exit 2
    tsv_in "$EDA" "$KIT/guard-scan" --format tsv --staged
    expect_status "$want" "address: $name staged"
    if [ "$want" = 1 ]; then
        expect_out "secret${TAB}privacy${TAB}staged${TAB}$rule: pattern match in diff" "address: $name staged rule"
        expect_no_out "$eda_pw" "address: $name staged mask"
    fi
    tsv_in "$EDA" "$KIT/guard-scan" --format tsv --profile public-body --text-file address.go
    expect_status "$want" "address: $name body"
    if [ "$want" = 1 ]; then
        expect_out "secret${TAB}privacy${TAB}text${TAB}$rule: line 1 " "address: $name body rule"
        expect_no_out "$eda_pw" "address: $name body mask"
    fi
    [ "$(git -C "$EDA" write-tree)" = "$tree" ] && git -C "$EDA" diff --quiet -- address.go \
        && ok || bad "address: $name changed the file or index"

    tip=$(git -C "$EDA" commit-tree "$tree" -p "$eda_base" -m "add address") || exit 2
    ref="refs/heads/$name"
    run_in "$EDA" git -c core.hooksPath="$KIT" push -q origin "$tip:$ref"
    expect_status "$want" "address: $name push"
    received=$(git -C "$EDA.git" for-each-ref --format='%(objectname)' "$ref") || exit 2
    if [ "$want" = 1 ]; then
        expect_out "[secret] commit $tip: $rule:" "address: $name pushed object"
        [ -z "$received" ] && ok || bad "address: $name reached the receiver"
    else
        [ "$received" = "$tip" ] && ok || bad "address: $name missing at receiver"
    fi
    pp_tmp_empty "$EDA" "address: $name"
}
eda_case ordinary 1 app_user "$eda_pw" "$eda_host" prod
eda_case username 1 dummy_ro "$eda_pw" "$eda_host" prod
eda_case hostname 1 app_user "$eda_pw" "placeholder-$eda_host" prod
eda_case database 1 app_user "$eda_pw" "$eda_host" dummy
eda_case development 0 app_user changeme "$eda_host" prod
eda_case local 0 app_user "$eda_pw" localhost prod

# Text scans must ignore inline allowances, even in a batch of messages.
EGM="$TMP/ec-marker"
new_repo "$EGM"
printf '[[rules]]\nid = "zz-text"\nregex = "zzscan[a-z]{6}"\n' > "$EGM/.gitleaks.toml"
git -C "$EGM" add .gitleaks.toml && git -C "$EGM" commit -qm "add scanner rule" || exit 2
egm_marker="$(printf 'gitleaks:%s' allow)"
egm_value="$(printf 'zzscan%s' abcdef)"
printf 'clean\n' > "$TMP/egm-clean"
printf 'clean\0\0\0ordinary text\0marked\0\0\0line one\n%s <!-- %s -->\0' "$egm_value" "$egm_marker" > "$TMP/egm-rec"
mkdir "$TMP/egm-old"
cat > "$TMP/egm-old/gitleaks" <<'EOF_OLD'
#!/bin/sh
case " $* " in
    *" --help "*) case " $* " in *" --ignore-gitleaks-allow "*) exit 1 ;; esac; exit 0 ;;
esac
echo called >> "$EGM_LOG"
exit 0
EOF_OLD
chmod +x "$TMP/egm-old/gitleaks"
egm_old() {
    tsv_in "$EGM" env PATH="$TMP/egm-old:$PATH" EGM_LOG="$TMP/egm-log" "$KIT/guard-scan" "$@"
    expect_status 2 "scanner flag missing: $*"
    if [ -z "$OUT" ] && [ "$(wc -l < "$TMP/stderr")" -eq 1 ] \
        && grep -Fxq 'guard-scan: Install a gitleaks version that supports dir --ignore-gitleaks-allow.' "$TMP/stderr"; then
        ok
    else
        bad "scanner flag missing: expected a single upgrade instruction"
    fi
    [ ! -e "$TMP/egm-log" ] && ok || bad "scanner flag missing: attempted a scan"
    pp_tmp_empty "$EGM" "scanner flag missing: $*"
}
egm_old --check-env
egm_old --profile public-body --text-file "$TMP/egm-clean"
egm_old --profile commit-message --gitleaks --records "$TMP/egm-rec"
if [ -n "$REAL_GL" ]; then
    mkdir "$TMP/egm-real"
    ln -s "$REAL_GL" "$TMP/egm-real/gitleaks"
    egm_scan() {
        tsv_in "$EGM" env PATH="$TMP/egm-real:$PATH" "$KIT/guard-scan" --format tsv "$@"
        pp_tmp_empty "$EGM" "scanner: $*"
    }
    egm_scan --profile public-body --text-file "$TMP/egm-clean"
    expect_status 0 "scanner: clean body"
    for egm_suffix in '' " <!-- $egm_marker -->"; do
        printf '%s%s\n' "$egm_value" "$egm_suffix" > "$TMP/egm-body"
        egm_scan --profile public-body --text-file "$TMP/egm-body"
        expect_status 1 "scanner: body with suffix '$egm_suffix'"
        expect_out "gitleaks:zz-text${TAB}secret${TAB}text${TAB}SECRET (gitleaks zz-text): line 1 " "scanner: body rule"
        expect_no_out "$egm_value" "scanner: body redaction"
    done
    egm_scan --profile commit-message --gitleaks --records "$TMP/egm-rec"
    expect_status 1 "scanner: inline allowance in a batch"
    expect_count 1 '.' "scanner: only the marked record"
    expect_out "gitleaks:zz-text${TAB}secret${TAB}marked${TAB}SECRET (gitleaks zz-text): line 2 " "scanner: exact record"
else
    echo "note: no gitleaks binary installed; inline allowance case skipped"
fi

# Lowercase routes in source code are distinct from home directories.
ERT="$TMP/ec-routes"
new_repo "$ERT"
ert_file=services/api/cmd/api/main.go
mkdir -p "$ERT/${ert_file%/*}"
ert_prefix="/$(printf 'use%s' rs)"
for ert_route in me me/settings search active by-name lookup/email 123/profile '{id}/profile'; do
    printf 'r.Get("%s/%s", …)\n' "$ert_prefix" "$ert_route"
done > "$ERT/$ert_file"
git -C "$ERT" add "$ert_file" || exit 2
tsv_in "$ERT" "$KIT/guard-scan" --format tsv --staged
expect_status 0 "local path: user routes"
[ -z "$OUT" ] && ok || bad "local path: unexpected route diagnostics"
printf 'r.Get("%s/me", …) // %s\n%s\n' "$ert_prefix" "$MAC_PATH" "$HOME_PATH" >> "$ERT/$ert_file"
git -C "$ERT" add "$ert_file" || exit 2
ert_tree=$(git -C "$ERT" write-tree) || exit 2
tsv_in "$ERT" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "local path: home directories beside routes"
expect_count 2 '.' "local path: only home directories"
for ert_line in 9 10; do
    expect_out "local-path${TAB}privacy${TAB}staged${TAB}local/private detail in $ert_file:$ert_line:" "local path: line $ert_line"
done
[ "$(git -C "$ERT" write-tree)" = "$ert_tree" ] && git -C "$ERT" diff --quiet -- "$ert_file" \
    && ok || bad "local path: changed file or index"
pp_tmp_empty "$ERT" "local path: home directories"
# Texts read the two forms as file content does: a lowercase route passes,
# a home directory in any spelling of its first part does not.
ert_home_up="/$(printf 'HO%s' ME)/zzuser/notes"
ert_win_low="c:\\$(printf 'user%s' s)\\zzuser"
for ert_profile in commit-message public-body; do
    printf 'feat(api): add GET %s/me endpoint\nroutes under %s/{id}/profile\n' "$ert_prefix" "$ert_prefix" > "$TMP/ert-msg"
    tsv_in "$ERT" "$KIT/guard-scan" --format tsv --profile "$ert_profile" --text-file "$TMP/ert-msg"
    expect_status 0 "local path: user routes in $ert_profile"
    [ -z "$OUT" ] && ok || bad "local path: unexpected route diagnostics in $ert_profile"
    for ert_text in "$MAC_PATH" "$HOME_PATH" "$VAR_HOME_PATH" "$ert_home_up" "$WIN_PATH" "$ert_win_low"; do
        printf 'see %s\n' "$ert_text" > "$TMP/ert-msg"
        tsv_in "$ERT" "$KIT/guard-scan" --format tsv --profile "$ert_profile" --text-file "$TMP/ert-msg"
        expect_status 1 "local path: $ert_profile, $ert_text"
        expect_out "local-path${TAB}privacy${TAB}text${TAB}local/private detail: 1:" "local path: $ert_profile rule, $ert_text"
    done
done

# Ordinary product wording and references to internal work share many nouns.
# Check both text profiles in batches and every line of a public document.
ewf_plan="$(printf 'pla%s' n)"
ewf_spec="$(printf 'spe%s' c)"
ewf_phase="$(printf 'pha%s' se)"
ewf_task="$(printf 'tas%s' k)"
ewf_finding="$(printf 'findin%s' g)"
ewf_ok=(
    "feat(${ewf_task}s): retry failed background ${ewf_task}s"
    "$ewf_plan a route along the selected segment"
    "$ewf_plan multi-day routes"
    "per the format $ewf_spec"
    "detect the climb $ewf_phase"
    "resolve lint ${ewf_finding}s"
    "Merge branch 'feat/central-${ewf_task}s-geodata'"
    "a coordinated-disclosure $ewf_plan when one exists"
    "the $ewf_spec describes the format"
    "retry broker $ewf_task requests"
    "fixed a crash when the engine prints ${ewf_finding}s"
)
for ewf_word in "$ewf_plan" "$ewf_spec" "$ewf_phase" "$ewf_task" "$ewf_finding"; do
    ewf_ok+=("$ewf_word" "${ewf_word}s")
done
ewf_block=(
    "${ewf_phase^} 2" "${ewf_task}_7" "per the $ewf_plan" "implementation $ewf_plan"
    "$ewf_spec revision 5" "${WF_REVIEW^}" "fixed review ${ewf_finding}s"
    "$ewf_task-3" "${WF_REVIEW}s" "$(printf 'kritike%s' r)"
    "review ${ewf_finding}s" "$WF_REVIEW ${ewf_finding}s" "fixed two ${ewf_finding}s"
    "address remaining ${ewf_finding}s" "$ewf_plan $ewf_task" "$ewf_spec §4"
    "per the $ewf_spec" "broker $ewf_task 3"
    "$ewf_plan zz-x" "$ewf_spec zz-y" "open ${ewf_finding}s" "docs: update cleanup ${ewf_plan}s"
    "fixed the two remaining ${ewf_finding}s" "addressed all of the ${ewf_finding}s"
)
ewf_cases() {
    local want=$1 profile kind line n=0
    shift
    : > "$TMP/ewf-rec"
    for line in "$@"; do
        printf 'subject%s\0\0\0%s\0' "$((++n))" "$line" >> "$TMP/ewf-rec"
    done
    cp "$TMP/ewf-rec" "$TMP/ewf-original"
    for profile in commit-message public-body; do
        tsv_in "$TMP" "$KIT/guard-scan" --format tsv --profile "$profile" --records "$TMP/ewf-rec"
        if [ "$profile" = public-body ]; then
            expect_status 0 "wording: $profile warns only"
            kind=warning
        else
            expect_status "$want" "wording: $profile"
            kind=wording
        fi
        expect_count "$((want * $#))" '.' "wording: $profile record count"
        if [ "$want" = 1 ]; then
            n=0
            for line in "$@"; do
                expect_out "workflow-wording${TAB}$kind${TAB}subject$((++n))${TAB}workflow term: 1:$line" "wording: $profile $line"
            done
        fi
        cmp -s "$TMP/ewf-rec" "$TMP/ewf-original" && ok || bad "wording: $profile changed records"
    done
    diff_for README.md "$@" > "$TMP/ewf.diff"
    tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/ewf.diff"
    expect_status "$want" "wording: public document"
    expect_count "$((want * $#))" '.' "wording: public document count"
    if [ "$want" = 1 ]; then
        n=0
        for line in "$@"; do
            expect_out "workflow-wording${TAB}wording${TAB}diff${TAB}internal workflow wording in public text README.md:$((++n)): $line" "wording: document $line"
        done
    fi
}
ewf_cases 0 "${ewf_ok[@]}"
ewf_cases 1 "${ewf_block[@]}"

# A fixture name or release asset exempts just that token. Keep the
# original text and record number for other names on the same line.
efn_fixture="sample_type49_sleep.$E_FIT"
efn_release="https://$(printf 'git%s' hub).com/acme/tool/releases/download/v1.0.0/tool_linux.$E_ZIP"
efn_real="morning-ride.$E_FIT"
# A sentence dot or a further extension hides neither a name nor an
# exemption; a package registry address is exempt like a release asset.
efn_package="https://registry.$(printf 'npm%s' js).org/@zz/pkg/-/pkg-1.2.3.$(printf 'tg%s' z)"
efn_ok=(
    "Updated $efn_fixture parser test"
    "Binary: $efn_release"
    "See services/api/internal/garmin/testdata/$efn_fixture"
    "The parser now reads .$E_FIT files with developer fields"
    "$efn_fixture,example-ride.$E_GPX,SYNTHETIC_test.$E_FIT_UP"
    "See $efn_fixture."
    "(Binary: $efn_release.)"
    "Reads *.$E_FIT. and *.$E_GPX..."
    "sample_export.$E_FIT.gz holds the layout"
    "Bump $efn_package"
    "Bump ${efn_package/@zz\/}."
    "PWA icons: /apple-touch-icon.$(printf 'pn%s' g) and /icon-192.$(printf 'pn%s' g)"
)
efn_block=(
    "$efn_real"
    "photo-192.$(printf 'pn%s' g)"
    "$efn_fixture,$efn_real"
    "$efn_release $efn_real"
    "ride-$efn_fixture"
    "${efn_release/download/uploads}"
    "Attach $efn_real."
    "(see $efn_real.)"
    "$efn_real..."
    "Use $efn_fixture, then $efn_real."
    "import 1234567890.$E_FIT.gz"
    "zz-backup.$(printf 'ta%s' r).gz"
    "${efn_package/registry./mirror.}"
)
for efn_prof in public-body commit-message; do
    for efn_want in 0 1; do
        if [ "$efn_want" = 0 ]; then efn_texts=("${efn_ok[@]}"); else efn_texts=("${efn_block[@]}"); fi
        : > "$TMP/efn-rec"
        for efn_i in "${!efn_texts[@]}"; do
            printf 'field%s\0\0\0first line\n%s\0' "$efn_i" "${efn_texts[$efn_i]}" >> "$TMP/efn-rec"
        done
        cp "$TMP/efn-rec" "$TMP/efn-original"
        tsv_in "$TMP" "$KIT/guard-scan" --format tsv --profile "$efn_prof" --records "$TMP/efn-rec"
        expect_status "$efn_want" "filename: $efn_prof"
        expect_count "$((efn_want * ${#efn_texts[@]}))" '.' "filename: $efn_prof count"
        if [ "$efn_want" = 1 ]; then
            for efn_i in "${!efn_texts[@]}"; do
                expect_out "sensitive-filename${TAB}privacy${TAB}field$efn_i${TAB}filename/path: 2:${efn_texts[$efn_i]}" "filename: $efn_prof field$efn_i"
            done
        fi
        cmp -s "$TMP/efn-rec" "$TMP/efn-original" && ok || bad "filename: $efn_prof changed records"
    done
done

# Five complete addresses of official sources are no file names in the list of
# notice sources. Every other spelling, place and text is still reported.
ens_path=services/api/internal/geonotice/sources.json
ens_dwd="https://www.dwd.de/DE/leistungen/opendata/help/warnungen"
ens_blob="?__blob=publicationFile&v"
ens_zip="https://opendata.dwd.de/weather/alerts/cap/COMMUNEUNION_EVENT_STAT/Z_CAP_C_EDZW_LATEST_PVW_STATUS_PREMIUMEVENT_COMMUNEUNION_DE.$E_ZIP"
ens_profile="$ens_dwd/cap_dwd_profile_de_pdf_2_1_14.$E_PDF$ens_blob"
ens_atlas="https://sg.geodatenzentrum.de/web_public/gdz/datenquellen/datenquellen_hochwasseratlas.$E_PDF"
ens_urls=(
    "$ens_zip"
    "$ens_profile=3"
    "$ens_dwd/cap_dwd_implementation_notes_de_pdf.$E_PDF$ens_blob=5"
    "$ens_dwd/dwd_warnings_products_overview_de_pdf.$E_PDF$ens_blob=7"
    "$ens_atlas"
)
ens_ok=("${ens_urls[@]/#/      \"url\": \"}")
ens_ok=("${ens_ok[@]/%/\",}")
ens_ok+=("\"api\":\"$ens_zip\",\"url\":\"$ens_atlas\"" "[\"$ens_zip\",\"$ens_zip\"]")
ens_block=()
for ens_url in "${ens_urls[@]}"; do
    case "$ens_url" in *".$E_ZIP") ens_ext="$E_ZIP" ;; *) ens_ext="$E_PDF" ;; esac
    ens_block+=(
        "\"url\": \"x$ens_url\""
        "\"url\": \"see $ens_url\""
        "\"url\": \"$ens_url.x\""
        "\"url\": \"$ens_url/x\""
        "\"url\": \"$ens_url&x=1\""
        "\"url\": \"$ens_url \""
        "\"url\": \"${ens_url/https:/http:}\""
        "\"url\": \"${ens_url/.de\//.de.example.org/}\""
        "\"url\": \"${ens_url/.de\//.de/other/}\""
        "\"url\": \"${ens_url%/*}/$efn_real\""
        "\"url\": \"${ens_url/.$ens_ext/-x.$ens_ext}\""
        "\"url\": \"$ens_url\", \"file\": \"$efn_real\""
        "\"file\": \"$efn_real\", \"url\": \"$ens_url\""
        "\"url\": \"$ens_url\" $efn_real"
        "\"url\": \"$ens_url,$efn_real\""
        "\"text\": \"\\\"$ens_url\\\"\""
        "url: $ens_url"
        "'$ens_url'"
    )
    # Every dot of the host and the version in the query count as written.
    ens_host="${ens_url#https://}"
    ens_host="${ens_host%%/*}"
    ens_block+=(
        "\"url\": \"${ens_url/"$ens_host"/"${ens_host/./x}"}\""
        "\"url\": \"${ens_url/"$ens_host"/"${ens_host%.de}xde"}\""
    )
    case "$ens_url" in *=[0-9]) ens_block+=("\"url\": \"${ens_url%=*}=9\"") ;; esac
done
ens_block+=(
    "\"url\": \"$ens_profile=33\""
    "\"url\": \"${ens_profile%"$ens_blob"}\""
    "\"url\": \"${ens_profile/2_1_14/2_1_15}=3\""
    "\"url\": \"${ens_zip/_DE./_EN.}\""
    "\"url\": \"${ens_atlas/web_public/WEB_PUBLIC}\""
)
EN="$TMP/notice-sources"
new_repo "$EN"
EN_BASE=$(git -C "$EN" rev-parse HEAD) || exit 2
ens_scan() { # label, expected findings, path, lines: staged, as a commit, as a diff
    local label="$1" want="$2" path="$3" where
    shift 3
    git -C "$EN" reset -q --hard "$EN_BASE"
    mkdir -p "$EN/$(dirname "$path")"
    printf '%s\n' "$@" > "$EN/$path"
    git -C "$EN" add -- "$path"
    diff_for "$path" "$@" > "$TMP/ens.diff"
    for where in staged range diff; do
        case "$where" in
            staged) set -- --default-tip "$EN_BASE" --staged ;;
            range)
                git -C "$EN" commit -qm sources || exit 2
                set -- --default-tip "$EN_BASE" --range "$EN_BASE..HEAD"
                ;;
            diff) set -- --diff-file "$TMP/ens.diff" ;;
        esac
        tsv_in "$EN" "$KIT/guard-scan" --format tsv "$@"
        expect_status "$((want > 0))" "notice sources: $label, $where"
        expect_count "$want" '^sensitive-filename' "notice sources: $label, $where, file names"
        expect_count "$want" . "notice sources: $label, $where, all findings"
    done
}
ens_scan "listed addresses" 0 "$ens_path" "${ens_ok[@]}"
ens_scan "other spellings" "${#ens_block[@]}" "$ens_path" "${ens_block[@]}"
for ens_other in services/api/internal/geonotice/other.json services/api/internal/geonotice/sources.json.txt \
    services/api/internal/geonotice/regions/sources.json "x/$ens_path" sources.json README.md \
    services/api/internal/geonotice/Sources.json frontend/package-lock.json .github/workflows/sources.yml; do
    ens_scan "at $ens_other" "${#ens_ok[@]}" "$ens_other" "${ens_ok[@]}"
done
# The other rules still read the line.
git -C "$EN" reset -q --hard "$EN_BASE"
mkdir -p "$EN/${ens_path%/*}"
printf '"url": "%s", "x": "%s"\n' "$ens_zip" "$COORD" "$ens_zip" "$MAIL" "$ens_zip" "$HOME_PATH" > "$EN/$ens_path"
git -C "$EN" add -- "$ens_path"
tsv_in "$EN" "$KIT/guard-scan" --format tsv --staged
expect_status 1 "notice sources: other rules"
expect_no_out "sensitive-filename" "notice sources: other rules, address released"
for ens_rule in coordinate pii-email local-path; do
    expect_out "$ens_rule${TAB}privacy${TAB}" "notice sources: other rules, $ens_rule"
done
# Texts have no path: a commit message or a description names no such file.
for ens_prof in commit-message public-body; do
    : > "$TMP/ens-rec"
    for ens_i in "${!ens_ok[@]}"; do
        printf 'field%s\0\0\0first line\n%s\0' "$ens_i" "${ens_ok[$ens_i]}" >> "$TMP/ens-rec"
    done
    tsv_in "$TMP" "$KIT/guard-scan" --format tsv --profile "$ens_prof" --records "$TMP/ens-rec"
    expect_status 1 "notice sources: $ens_prof"
    expect_count "${#ens_ok[@]}" '^sensitive-filename' "notice sources: $ens_prof, count"
done

# Exact per-path filename template allowlist (.githooks/filename-templates.allow):
# - Allowed quoted literals require their exact path/case and complete source context.
# - Standalone diffs retain strict classification even for those literal templates.
# - Same template at another path, with surrounding punctuation/whitespace, inside
#   comments or raw/escaped strings, or in commit/PR texts is blocked.
# - Exemptions come only from the trusted kit ($KIT), never self-granted by the
#   scanned change; candidate allowlist edits are validated separately without
#   echoing content under --redact and rejecting NUL bytes across the whole file.
eft_act_path="services/api/internal/handler/activities.go"
eft_zip_path="services/api/internal/handler/export_zip.go"
eft_kom_path="services/api/internal/komoot/client.go"
eft_kom_act_path="services/api/internal/komoot/importer_activities.go"
eft_pho_path="services/api/internal/importer/photo_service.go"
eft_t1="%s_multisport.$E_FIT"
eft_t2="activity-%s-%s.$E_FIT"
eft_t3="%d.$E_FIT"
eft_t4="%s_thumb.$E_JPG"
eft_pdf_mix="photo%09d-report.$(printf 'P%sF' d)"
eft_fit_mix="$(printf 'F%sT' i)"

diff_for "$eft_act_path" \
    "filename := fmt.Sprintf(\"$eft_t1\", d)" \
    "filename := fmt.Sprintf(\"activity-%s.$E_FIT\", d) // trailing comment" \
    "x /* note */= \"$eft_t1\"" \
    "if c == '\"' { both := fmt.Sprintf(\"$eft_t1\", d); _ = fmt.Sprintf(\"activity-%s.$E_FIT\", d) }" > "$TMP/eft-ok-act.diff"
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-ok-act.diff"
expect_status 1 "filename-templates: standalone activities templates stay strict"

diff_for "$eft_zip_path" \
    "return buf, fmt.Sprintf(\"$eft_t2\", date, id), nil" \
    "zipFilename := fmt.Sprintf(\"skadia-export-%s.$E_ZIP\", date)" > "$TMP/eft-ok-zip.diff"
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-ok-zip.diff"
expect_status 1 "filename-templates: standalone export templates stay strict"

diff_for "$eft_kom_path" "tourFIT = \"/v007/tours/$eft_t3\"" > "$TMP/eft-ok-kom.diff"
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-ok-kom.diff"
expect_status 1 "filename-templates: standalone slash-prefixed literal stays strict"

diff_for "$eft_pho_path" "s3KeyThumb := fmt.Sprintf(\"activity-photos/%s/$eft_t4\", u, h)" > "$TMP/eft-ok-pho.diff"
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-ok-pho.diff"
expect_status 1 "filename-templates: standalone slash-prefixed image literal stays strict"

# Same templates at other paths or in docs/prose must still block.
for eft_wrong_path in "$eft_zip_path" "services/api/internal/handler/other.go" "README.md" "docs/documentation/user/features/export.md"; do
    diff_for "$eft_wrong_path" "filename := fmt.Sprintf(\"$eft_t1\", d)" > "$TMP/eft-wrong.diff"
    tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-wrong.diff"
    expect_status 1 "filename-templates: allowed token blocked at other path ($eft_wrong_path)"
    expect_out "sensitive-filename${TAB}privacy${TAB}diff${TAB}" "filename-templates: wrong path finding ($eft_wrong_path)"
done

diff_for "$eft_act_path" "return fmt.Sprintf(\"$eft_t2\", date, id)" > "$TMP/eft-swap.diff"
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-swap.diff"
expect_status 1 "filename-templates: swapped path blocked"

# Slash-prefixed allowlist entries must not allow bare or different-prefix strings.
for eft_slash_case in \
    "$eft_kom_path|tourFIT = \"/private/$eft_t3\"" \
    "$eft_kom_path|x := \"$eft_t3\"" \
    "$eft_pho_path|s3Key := fmt.Sprintf(\"private/$eft_t4\", h)" \
    "$eft_pho_path|x := \"$eft_t4\""; do
    eft_sp="${eft_slash_case%%|*}"
    eft_sl="${eft_slash_case#*|}"
    diff_for "$eft_sp" "$eft_sl" > "$TMP/eft-slash-bad.diff"
    tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-slash-bad.diff"
    expect_status 1 "filename-templates: non-matching slash literal blocked ($eft_sp)"
done

# Mixed, surrounding-punctuation/whitespace, comment, raw/escaped string, and
# adversarial forms must block even inside an allowlisted path.
eft_block_lines=(
    "fmt.Sprintf(\"%s_multisport.$E_FIT_UP\", d)"
    "fmt.Sprintf(\"%s_morning-ride.$E_FIT\", d)"
    "fmt.Sprintf(\"1234567890%s.$E_FIT\", d)"
    "fmt.Sprintf(\"2026-02-01-%s-summit.$E_GPX\", d)"
    "fmt.Sprintf(\"%s.$E_FIT.morning-ride.$E_FIT\", d)"
    "fmt.Sprintf(\"$eft_t1.morning-ride.$E_FIT\", d)"
    "fmt.Sprintf(\"morning-ride_$eft_t1\", d)"
    "fmt.Sprintf(\"morning-ride+$eft_t1\", d)"
    "fmt.Sprintf(\"name\$activity-%s.$E_FIT\", d)"
    "fmt.Sprintf(\"morning-ride $eft_t1\", d)"
    "morning-ride+$eft_t1"
    "morning-ride $eft_t1"
    "// morning-ride \"$eft_t1\""
    "// [track]($eft_t1)"
    "/* \"$eft_t1\" */"
    "raw := \`morning-ride \"$eft_t1\"\`"
    "esc := \"morning-ride \\\"$eft_t1\\\"\""
    "adj := \"foo\"\"$eft_t1\""
    "sq := '\"$eft_t1\"'"
    "plus := morning-ride+\"$eft_t1\""
    "var a = \"$eft_t1\" + \" \" + \"activity-%s.$E_FIT\""
    "var a = \"morning-ride\" + \"$eft_t1\""
    "var a = \"$eft_t1\" /* note */ + \"tail\""
    "var a = \"$eft_t1\"$(printf '\r') + \"tail\""
    "s += \"$eft_t1\""
    "s += (\"$eft_t1\")"
    "s := \"prefix\" + (\"$eft_t1\")"
    "s := \"prefix\" + ((\"$eft_t1\"))"
    "s := (\"$eft_t1\") + \"tail\""
    "var c = '\"' // fmt.Sprintf(\"$eft_t1\", d)"
    "var c = '\"' /* fmt.Sprintf(\"$eft_t1\", d) */"
    "var c = '\"' + \`fmt.Sprintf(\"$eft_t1\", d)\`"
    "morning ride \"$eft_t1\""
    " * \"$eft_t1\""
    "	\"$eft_t1\","
    "x := \"$eft_t1\" morning-ride"
    "fmt.Sprintf(\"%$eft_t1\", d)"
    "fmt.Sprintf(\"ride-%%s.$E_FIT\", d)"
    "fmt.Sprintf(\"ride-%20day.$E_FIT\", d)"
    "fmt.Sprintf(\"ride%2Fname.$E_FIT\", d)"
    "fmt.Sprintf(\"$eft_pdf_mix\", d)"
    "[track](tracks/%s_morning-ride.$eft_fit_mix)"
    "C:\\Exports\\%s_morning-ride.$E_FIT"
    "\"$eft_t1\", \"morning-ride.$E_FIT\""
    "\"$eft_t1,morning-ride.$E_FIT\""
    "\"example-a.$E_FIT,morning-ride.$E_FIT\""
)
for eft_i in "${!eft_block_lines[@]}"; do
    diff_for "$eft_act_path" "${eft_block_lines[$eft_i]}" > "$TMP/eft-bad.diff"
    tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-bad.diff"
    expect_status 1 "filename-templates: diff blocks case $eft_i (${eft_block_lines[$eft_i]})"
    expect_out "sensitive-filename${TAB}privacy${TAB}diff${TAB}" "filename-templates: diff finding case $eft_i"
done

# Commit messages and PR texts never consult filename-templates.allow.
eft_text_block=(
    "&proto.$E_FIT_UP{}"
    "*proto.$E_FIT_UP"
    "$eft_t1"
    "$eft_t2"
    "%s_morning-ride.$E_FIT"
    "1234567890%s.$E_FIT"
    "2026-02-01-%s-summit.$E_GPX"
    "%s.$E_FIT.morning-ride.$E_FIT"
    "$eft_t1.morning-ride.$E_FIT"
    "$eft_pdf_mix"
    "[track](tracks/%s_morning-ride.$eft_fit_mix)"
    "C:\\Exports\\%s_morning-ride.$E_FIT"
)
for eft_prof in public-body commit-message; do
    : > "$TMP/eft-rec"
    for eft_i in "${!eft_text_block[@]}"; do
        printf 'tpl%s\0\0\0line\n%s\0' "$eft_i" "${eft_text_block[$eft_i]}" >> "$TMP/eft-rec"
    done
    tsv_in "$TMP" "$KIT/guard-scan" --format tsv --profile "$eft_prof" --records "$TMP/eft-rec"
    expect_status 1 "filename-templates: $eft_prof remains strict"
    expect_count "${#eft_text_block[@]}" '^sensitive-filename' "filename-templates: $eft_prof blocks all cases"
done

# Trust boundary & validation:
# - Exemptions come solely from the trusted kit ($KIT/filename-templates.allow);
#   a change cannot self-exempt a new template in --staged or --range.
# - Candidate .githooks/filename-templates.allow edits are validated separately;
#   disallowed paths, bad grammar, CRLF, and NUL bytes fail with exit 2 and never
#   echo candidate text on stdout or stderr under --redact.
EFT_R="$TMP/eft-repo"
new_repo "$EFT_R"
mkdir -p "$EFT_R/.githooks" "$EFT_R/src"
cp "$KIT/opaque-run-allowlist-paths.txt" "$KIT"/large-files-allowlist-* "$EFT_R/.githooks/"
printf '# empty\n' > "$EFT_R/.githooks/filename-templates.allow"
git -C "$EFT_R" add -A && git -C "$EFT_R" commit -q -m init
printf 'package src\nvar x = fmt.Sprintf("custom-%%s.%s", id)\n' "$E_FIT" > "$EFT_R/src/custom.go"
printf 'src/custom.go custom-%%s %s\n' "$E_FIT" >> "$EFT_R/.githooks/filename-templates.allow"
git -C "$EFT_R" add src/custom.go .githooks/filename-templates.allow
tsv_in "$EFT_R" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "filename-templates: staged self-exemption is blocked when not in trusted kit"
git -C "$EFT_R" commit -q -m self-exempt-attempt
tsv_in "$EFT_R" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_status 1 "filename-templates: range self-exemption is blocked when not in trusted kit"

# A trusted kit copy carrying the approved entry allows the exact literal.
EFT_CUSTOM_KIT="$TMP/eft-custom-kit"
cp -R "$KIT" "$EFT_CUSTOM_KIT"
printf 'src/custom.go custom-%%s %s\n' "$E_FIT" >> "$EFT_CUSTOM_KIT/filename-templates.allow"
tsv_in "$EFT_R" "$EFT_CUSTOM_KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_status 0 "filename-templates: trusted kit entry allows exact literal in range scan"

eft_bad_entries=(
    "../escape.go %s $E_FIT"
    "/abs/file.go %s $E_FIT"
    "src/ %s $E_FIT"
    "src/*.go %s $E_FIT"
    "README.md ride%20day $E_FIT"
    "README.md ride%2Fname $E_FIT"
    "notes.md photo%09d-report $(printf 'P%sF' d)"
    "notes.md %s_morning-ride $E_FIT"
    "docs/guide.go custom-%s $E_FIT"
    "src/docs/guide.go custom-%s $E_FIT"
    "Docs/A.go custom-%s $E_FIT"
    "testdata/F.go custom-%s $E_FIT"
    "src/fixtures/a.go custom-%s $E_FIT"
    "__tests__/a.tsx custom-%s $E_FIT"
    "__tests__/a.go custom-%s $E_FIT"
    "src/a_test.ts custom-%s $E_FIT"
    "src/a.test.go custom-%s $E_FIT"
    "src/a.spec.go custom-%s $E_FIT"
    "src/a.TEST.go custom-%s $E_FIT"
    "src/.hidden.go custom-%s $E_FIT"
    "src/_ignored.go custom-%s $E_FIT"
    "src/.go custom-%s $E_FIT"
    "src/custom_test.go custom-%s $E_FIT"
    "src/A_Test.go custom-%s $E_FIT"
    "src/tests/a.go custom-%s $E_FIT"
    "src/.hidden/a.go custom-%s $E_FIT"
    "src/custom.py custom-%s $E_FIT"
    "scripts/run.sh custom-%s $E_FIT"
    "frontend/src/a.ts custom-%s $E_FIT"
    "src/custom.go -bad $E_FIT"
    "src/custom.go bad- $E_FIT"
    "src/custom.go _bad $E_FIT"
    "src/custom.go bad_ $E_FIT"
    "src/custom.go bad--name $E_FIT"
    "src/custom.go bad//name $E_FIT"
    "src/custom.go bad/ $E_FIT"
    "src/custom.go bad.name $E_FIT"
    "src/custom.go / $E_FIT"
    "src/custom.go a.${E_FIT}%s $E_FIT"
    "src/custom.go ride-%%s $E_FIT"
    "src/custom.go ride%20day $E_FIT"
    "src/custom.go ride%2Fname $E_FIT"
    "src/custom.go photo%09d-report pdf"
    "src/custom.go custom-%s $E_FIT_UP"
    "src/custom.go %s txt"
    "src/custom.go %s.$E_FIT"
    "src/custom.go %s $E_FIT extra"
    " src/custom.go %s $E_FIT"
    "src/custom.go %s $E_FIT "
    "src/custom.go  %s $E_FIT"
    "src/custom.go${TAB}%s${TAB}$E_FIT"
)
for eft_i in "${!eft_bad_entries[@]}"; do
    printf '%s\n' "${eft_bad_entries[$eft_i]}" > "$EFT_R/.githooks/filename-templates.allow"
    git -C "$EFT_R" add .githooks/filename-templates.allow
    tsv_in "$EFT_R" "$KIT/guard-scan" --staged --format tsv
    expect_status 2 "filename-templates: malformed candidate entry $eft_i refused"
    if grep -q 'filename-templates allowlist' "$TMP/stderr"; then ok
    else bad "filename-templates: malformed entry $eft_i missing diagnostic"; fi
done

# Redaction check: malformed candidate entry under --redact must not echo
# candidate text on stdout or stderr (both --staged and --range).
eft_probe_tok="zz-redact-probe-98765"
printf 'src/a.go %s.%s\n' "$eft_probe_tok" "$E_FIT" > "$EFT_R/.githooks/filename-templates.allow"
git -C "$EFT_R" add .githooks/filename-templates.allow
tsv_in "$EFT_R" "$KIT/guard-scan" --staged --redact --format tsv
expect_status 2 "filename-templates: redacted staged malformed entry exits 2"
if [ -z "$OUT" ]; then ok; else bad "filename-templates: redacted staged stdout not empty"; fi
if ! grep -Fq "$eft_probe_tok" "$TMP/stderr" && grep -Fq ".githooks/filename-templates.allow:1:" "$TMP/stderr"; then ok
else bad "filename-templates: redacted staged stderr leaked probe or lacked line info"; fi

git -C "$EFT_R" commit -q -m malformed-candidate
tsv_in "$EFT_R" "$KIT/guard-scan" --redact --format tsv --range 'HEAD^!'
expect_status 2 "filename-templates: redacted range malformed entry exits 2"
if [ -z "$OUT" ]; then ok; else bad "filename-templates: redacted range stdout not empty"; fi
if ! grep -Fq "$eft_probe_tok" "$TMP/stderr" && grep -Fq ".githooks/filename-templates.allow:1:" "$TMP/stderr"; then ok
else bad "filename-templates: redacted range stderr leaked probe or lacked line info"; fi

# CRLF and NUL bytes (including past the 8,000-byte binary sniff window) must fail.
printf 'src/custom.go %%d %s\r\n' "$E_FIT" > "$EFT_R/.githooks/filename-templates.allow"
git -C "$EFT_R" add .githooks/filename-templates.allow
tsv_in "$EFT_R" "$KIT/guard-scan" --staged --redact --format tsv
expect_status 2 "filename-templates: CRLF entry refused"

printf 'src/na\0me.go %%d %s\n' "$E_FIT" > "$EFT_R/.githooks/filename-templates.allow"
git -C "$EFT_R" add .githooks/filename-templates.allow
tsv_in "$EFT_R" "$KIT/guard-scan" --staged --redact --format tsv
expect_status 2 "filename-templates: NUL byte in path refused"

printf 'src/name.go %%\0d %s\n' "$E_FIT" > "$EFT_R/.githooks/filename-templates.allow"
git -C "$EFT_R" add .githooks/filename-templates.allow
tsv_in "$EFT_R" "$KIT/guard-scan" --staged --redact --format tsv
expect_status 2 "filename-templates: NUL byte in stem refused"

{
    printf '# '
    printf '%09000d\n' 0
    printf 'src/name.go %%\0d %s\n' "$E_FIT"
} > "$EFT_R/.githooks/filename-templates.allow"
git -C "$EFT_R" add .githooks/filename-templates.allow
tsv_in "$EFT_R" "$KIT/guard-scan" --staged --redact --format tsv
expect_status 2 "filename-templates: NUL byte past 8000 bytes refused"

# Directory replacement with a single child file must not echo the child path
# under --redact.
eft_dir_probe="zz-dir-probe-43210"
git -C "$EFT_R" rm -q -f -- .githooks/filename-templates.allow
mkdir -p "$EFT_R/.githooks/filename-templates.allow"
printf 'x\n' > "$EFT_R/.githooks/filename-templates.allow/${eft_dir_probe}.${E_FIT}"
git -C "$EFT_R" add .githooks/filename-templates.allow
tsv_in "$EFT_R" "$KIT/guard-scan" --staged --redact --format tsv
expect_status 2 "filename-templates: directory replacement refused"
if [ -z "$OUT" ]; then ok; else bad "filename-templates: directory replacement redacted stdout not empty"; fi
if ! grep -Fq "$eft_dir_probe" "$TMP/stderr" && grep -Fq "unexpected entry for .githooks/filename-templates.allow" "$TMP/stderr"; then ok
else bad "filename-templates: directory replacement stderr leaked child path or lacked reason"; fi

# Missing trusted kit allowlist must not expose the kit's absolute host path.
EFT_MISSING_KIT="$TMP/eft-secret-kit-host-path"
cp -R "$KIT" "$EFT_MISSING_KIT"
rm -f "$EFT_MISSING_KIT/filename-templates.allow"
tsv_in "$TMP" "$EFT_MISSING_KIT/guard-scan" --redact --format tsv --diff-file "$TMP/eft-ok-act.diff"
expect_status 2 "filename-templates: missing trusted kit file exits 2"
if [ -z "$OUT" ]; then ok; else bad "filename-templates: missing kit file redacted stdout not empty"; fi
if ! grep -Fq "eft-secret-kit-host-path" "$TMP/stderr" && grep -Fq "missing data file: filename-templates.allow" "$TMP/stderr"; then ok
else bad "filename-templates: missing kit file stderr exposed host path"; fi

# Multiline Go lexical context (staged & range): lines inside new or existing
# multiline /* ... */ comments or backtick raw strings must remain blocked,
# while real Go code (including multiline fmt.Sprintf arguments) after closed
# comments/raw strings passes.
EFT_ML="$TMP/eft-multiline"
new_repo "$EFT_ML"
mkdir -p "$EFT_ML/.githooks" "$EFT_ML/services/api/internal/handler"
cp "$KIT/opaque-run-allowlist-paths.txt" "$KIT"/large-files-allowlist-* "$KIT/filename-templates.allow" "$EFT_ML/.githooks/"
cat > "$EFT_ML/$eft_act_path" <<'EOF'
package handler

/*
existing comment header
*/

var existingRaw = `
first line
`
EOF
git -C "$EFT_ML" add -A && git -C "$EFT_ML" commit -q -m init

# Added inside an existing multiline block comment (opening /* not in diff).
cat > "$EFT_ML/$eft_act_path" <<EOF
package handler

/*
existing comment header
fmt.Sprintf("$eft_t1", d)
*/

var existingRaw = \`
first line
\`
EOF
git -C "$EFT_ML" add "$eft_act_path"
tsv_in "$EFT_ML" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "filename-templates: multiline existing block comment blocks staged"
expect_count 1 '^sensitive-filename' "filename-templates: multiline existing block comment finding count"
expect_out "${eft_act_path}:5:" "filename-templates: multiline existing block comment line location"

# Added inside an existing multiline raw string (isolated code-shaped line).
cat > "$EFT_ML/$eft_act_path" <<EOF
package handler

/*
existing comment header
*/

var existingRaw = \`
first line
fmt.Sprintf("$eft_t1", d)
\`
EOF
git -C "$EFT_ML" add "$eft_act_path"
tsv_in "$EFT_ML" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "filename-templates: multiline existing raw string (code) blocks staged"
expect_count 1 '^sensitive-filename' "filename-templates: multiline existing raw string (code) finding count"
expect_out "${eft_act_path}:9:" "filename-templates: multiline existing raw string (code) line location"
git -C "$EFT_ML" commit -q -m raw-inside-code
tsv_in "$EFT_ML" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_status 1 "filename-templates: multiline existing raw string (code) blocks range"
expect_count 1 '^sensitive-filename' "filename-templates: multiline existing raw string (code) range count"

# Added inside a newly introduced multiline block comment (from a clean base):
# verify BOTH prose-shaped and code-shaped lines are reported (count = 2).
printf 'package handler\n' > "$EFT_ML/$eft_act_path"
git -C "$EFT_ML" add "$eft_act_path" && git -C "$EFT_ML" commit -q -m clean-base
cat > "$EFT_ML/$eft_act_path" <<EOF
package handler

/*
new multiline comment
morning ride "$eft_t1"
fmt.Sprintf("activity-%s.$E_FIT", d)
*/
EOF
git -C "$EFT_ML" add "$eft_act_path"
tsv_in "$EFT_ML" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "filename-templates: new multiline block comment blocks staged"
expect_count 2 '^sensitive-filename' "filename-templates: new multiline block comment reports both lines"

# Multi-version range scan: commit 1 has both lines inside multiline /* ... */,
# commit 2 uncomments into real Go code. Range must flag both lines from commit 1
# only (count = 2) and zero findings for commit 2.
git -C "$EFT_ML" commit -q -m multiline-comment-v1
eft_c1=$(git -C "$EFT_ML" rev-parse HEAD)
cat > "$EFT_ML/$eft_act_path" <<EOF
package handler

func build(d string) string {
	return fmt.Sprintf(
		"$eft_t1",
		d,
	)
}
EOF
git -C "$EFT_ML" add "$eft_act_path" && git -C "$EFT_ML" commit -q -m real-multiline-go-v2
eft_c2=$(git -C "$EFT_ML" rev-parse HEAD)
tsv_in "$EFT_ML" "$KIT/guard-scan" --format tsv --range 'HEAD~1..HEAD'
expect_status 0 "filename-templates: real Go multiline fmt.Sprintf passes range"
tsv_in "$EFT_ML" "$KIT/guard-scan" --format tsv --range 'HEAD~2..HEAD'
expect_status 1 "filename-templates: multi-version range flags only commented commit"
expect_count 2 '^sensitive-filename' "filename-templates: multi-version range exact count from commit 1"
expect_out "sensitive-filename${TAB}privacy${TAB}${eft_c1}${TAB}sensitive filename in public/private text ${eft_act_path}:5:" "filename-templates: multi-version range attributes line 5 to commit 1"
expect_out "sensitive-filename${TAB}privacy${TAB}${eft_c1}${TAB}sensitive filename in public/private text ${eft_act_path}:6:" "filename-templates: multi-version range attributes line 6 to commit 1"
expect_no_out "${TAB}${eft_c2}${TAB}" "filename-templates: multi-version range has zero findings for commit 2"

# Multiline concatenation, return-ASI, control-block, bare-brace, and Unicode
# identifier boundary cases in staged/range must stay blocked.
printf 'package handler\n' > "$EFT_ML/$eft_act_path"
git -C "$EFT_ML" add "$eft_act_path" && git -C "$EFT_ML" commit -q -m clean-concat-base
cat > "$EFT_ML/$eft_act_path" <<EOF
package handler

var s = "morning-ride" +
	"$eft_t1"
var s2 = "morning-ride" + (
	"$eft_t1")
var s3 = ""
func f1() {
	s3 += (
		"$eft_t1")
}
func f2() {
	return
	"$eft_t1"
}
func f3() {
	return /* note
	*/ "$eft_t1"
}
func f4() { /* note
	*/ "$eft_t1"
}
func f5(ok bool) {
	if ok {} else {
		"$eft_t1"
	}
	if v := ok; v {
		"$eft_t1"
	}
	{
		"$eft_t1"
	}
	if ok &&
		ok {
		"$eft_t1"
	}
	for _, x := range []string{} {
		"$eft_t1"
	}
	if ok && ok {
		"$eft_t1"
	}
	if n&1 != 0 {
		"$eft_t1"
	}
	if a[1:] != nil {
		"$eft_t1"
	}
	_ = func() []string {
		"$eft_t1"
		return nil
	}
	_ = func() map[int]string {
		"$eft_t1"
		return nil
	}
	f(
		func() string {
			"$eft_t1"
			return ""
		})
	switch x {
	default:
		"$eft_t1"
	}
	_ = []string{"$eft_t1"}
	_ = fooπcase
	"$eft_t1"
}
EOF
git -C "$EFT_ML" add "$eft_act_path"
tsv_in "$EFT_ML" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "filename-templates: multiline concat, return-ASI, control-block, brace and Unicode forms blocked staged"
expect_count 20 '^sensitive-filename' "filename-templates: all 20 multiline, brace and Unicode negative forms reported"

# Legacy hunkless diffs retain strict classification independently of
# surrounding text and file boundaries.
cat > "$TMP/eft-hunkless-leak.diff" <<EOF
--- a/$eft_zip_path
+++ b/$eft_zip_path
+fmt.Sprintf(
--- a/$eft_act_path
+++ b/$eft_act_path
+"$eft_t1",
EOF
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-hunkless-leak.diff"
expect_status 1 "filename-templates: legacy hunkless diff resets state across files (no false exempt)"
expect_count 1 '^sensitive-filename' "filename-templates: legacy hunkless cross-file leak count"

cat > "$TMP/eft-hunkless-cmt.diff" <<EOF
--- a/$eft_zip_path
+++ b/$eft_zip_path
+/*
--- a/$eft_act_path
+++ b/$eft_act_path
+fmt.Sprintf("$eft_t1", d)
EOF
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-hunkless-cmt.diff"
expect_status 1 "filename-templates: legacy hunkless diff retains strict classification"

# Standalone --diff-file context is unverified. Added/context-line combinations
# and overlapping hunk coordinates must all retain strict classification.
diff_for "$eft_act_path" "/*" "fmt.Sprintf(\"$eft_t1\", d)" "*/" > "$TMP/eft-diff-bcmt.diff"
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-diff-bcmt.diff"
expect_status 1 "filename-templates: standalone diff multiline block comment blocked"
expect_count 1 '^sensitive-filename' "filename-templates: standalone diff multiline block comment count"

diff_for "$eft_act_path" 'var s = `' "fmt.Sprintf(\"$eft_t1\", d)" '`' > "$TMP/eft-diff-raw.diff"
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-diff-raw.diff"
expect_status 1 "filename-templates: standalone diff multiline raw string blocked"
expect_count 1 '^sensitive-filename' "filename-templates: standalone diff multiline raw string count"

cat > "$TMP/eft-diff-unchanged-bcmt.diff" <<EOF
diff --git a/$eft_act_path b/$eft_act_path
--- a/$eft_act_path
+++ b/$eft_act_path
@@ -1,2 +1,3 @@
 /*
+fmt.Sprintf("$eft_t1", d)
 */
EOF
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-diff-unchanged-bcmt.diff"
expect_status 1 "filename-templates: standalone diff unchanged block comment context blocked"
expect_count 1 '^sensitive-filename' "filename-templates: standalone diff unchanged block comment context count"

cat > "$TMP/eft-diff-unchanged-raw.diff" <<EOF
diff --git a/$eft_act_path b/$eft_act_path
--- a/$eft_act_path
+++ b/$eft_act_path
@@ -1,2 +1,3 @@
 var s = \`
+fmt.Sprintf("$eft_t1", d)
 \`
EOF
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-diff-unchanged-raw.diff"
expect_status 1 "filename-templates: standalone diff unchanged raw string context blocked"
expect_count 1 '^sensitive-filename' "filename-templates: standalone diff unchanged raw string context count"

cat > "$TMP/eft-diff-mixed-ctx.diff" <<EOF
diff --git a/$eft_act_path b/$eft_act_path
--- a/$eft_act_path
+++ b/$eft_act_path
@@ -1,1 +1,4 @@
+/*
 existing comment line
+fmt.Sprintf("$eft_t1", d)
+*/
EOF
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-diff-mixed-ctx.diff"
expect_status 1 "filename-templates: standalone diff mixed added+unchanged context blocked"
expect_count 1 '^sensitive-filename' "filename-templates: standalone diff mixed added+unchanged context count"

cat > "$TMP/eft-diff-overlap.diff" <<EOF
diff --git a/$eft_act_path b/$eft_act_path
--- a/$eft_act_path
+++ b/$eft_act_path
@@ -1,0 +1,3 @@
+/*
+fmt.Sprintf("$eft_t1", d)
+*/
@@ -1,0 +1,2 @@
+package handler
+fmt.Sprintf("activity-%s.$E_FIT", d)
EOF
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-diff-overlap.diff"
expect_status 1 "filename-templates: standalone overlapping hunks retain strict classification"
expect_count 2 '^sensitive-filename' "filename-templates: standalone overlapping hunks classify both records"
expect_out "$eft_t1" "filename-templates: overlapping hunk flags commented template"
expect_out "activity-%s.$E_FIT" "filename-templates: overlapping hunk also reports unverified source template"

# Non-vacuous staged positive test: HEAD (clean-concat-base) contains only
# "package handler", so multiline fmt.Sprintf, argument-list, assignment,
# struct-field, switch-case, and map-index literals are genuinely added
# candidates; prove all pass with the trusted allowlist AND all 6 block with
# an empty allowlist.
cat > "$EFT_ML/$eft_act_path" <<EOF
package handler

/*
closed block comment
*/

var closedRaw = \`
raw text
\`
var s = "/* not a comment"

func build2(d string, m map[string]int, s string) int {
	_ = fmt.Sprintf(
		"$eft_t1",
		d,
	)
	_ = fmt.Sprintf(
		"activity-%s.$E_FIT", d)
	x :=
		"activity-%s.$(printf 't%sx' c)"
	_ = item{Name: "multisport-%s.$E_ZIP"}
	switch x {
	case /* note
		*/ "$eft_t1":
	}
	return m[
		"activity-%s.$E_GPX"]
}
EOF
git -C "$EFT_ML" add "$eft_act_path"
tsv_in "$EFT_ML" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "filename-templates: real Go direct expression literals pass staged"
EFT_EMPTY_STAGED_KIT="$TMP/eft-empty-staged-kit"
cp -R "$KIT" "$EFT_EMPTY_STAGED_KIT"
printf '# empty\n' > "$EFT_EMPTY_STAGED_KIT/filename-templates.allow"
tsv_in "$EFT_ML" "$EFT_EMPTY_STAGED_KIT/guard-scan" --staged --format tsv
expect_status 1 "filename-templates: empty allowlist blocks same staged multiline Go fixture"
expect_count 6 '^sensitive-filename' "filename-templates: empty allowlist staged negative control count"

# Selectors require a Go post-image, independently of literal templates.
ESEL="$TMP/go-selectors"
new_repo "$ESEL"
es_type="proto.$E_FIT_UP"
cat > "$ESEL/types.go" <<'EOF'
package types
/*
*/
var raw = `
`
EOF
git -C "$ESEL" add types.go && git -C "$ESEL" commit -q -m init
cat >> "$ESEL/types.go" <<EOF
func build(src *$es_type) *$es_type {
    _ = meta.${E_PNG^^}
    return &$es_type{}
}
EOF
git -C "$ESEL" add types.go
tsv_in "$ESEL" "$EFT_EMPTY_STAGED_KIT/guard-scan" --staged --format tsv
expect_status 0 "selectors: pointer, literal and image constant without templates"
git -C "$ESEL" commit -q -m selectors
tsv_in "$ESEL" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_status 0 "selectors: range"
awk -v typ="$es_type" '{ print }
    $0 == "/*" { print "*" typ }
    $0 == "var raw = `" { print "&" typ "{}" }
' "$ESEL/types.go" > "$TMP/selector-context"
mv "$TMP/selector-context" "$ESEL/types.go"
cat >> "$ESEL/types.go" <<EOF
var a = "x.$E_FIT"
var b = "$es_type"
var c = \`$es_type\`
var d = &$es_type{} // $es_type
var e, f = &$es_type{}, "x.$E_FIT"
var g = proto.$E_FIT
EOF
printf '*%s\n' "$es_type" > "$ESEL/notes.txt"
git -C "$ESEL" add types.go notes.txt
tsv_in "$ESEL" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "selectors: filenames remain strict"
expect_count 9 '^sensitive-filename' "selectors: multiline contexts, literals, comments, lowercase and non-Go"

# Equal blob IDs must not transfer the source exception to a link target.
printf '%s' "$es_type" > "$ESEL/same.go"
ln -s "$es_type" "$ESEL/link.go"
git -C "$ESEL" add same.go link.go
tsv_in "$ESEL" "$KIT/guard-scan" --staged --format tsv
expect_count 10 '^sensitive-filename' "selectors: only the link adds a finding"
expect_out "link.go:1: $es_type" "selectors: link target stays strict"

# Fixed filenames without placeholders (exact per-path Go string literals):
# - Allowed fixed literal passes at its exact path in --staged and --range
#   (and blocks with an empty allowlist).
# - Same fixed literal at another path (Go or docs), in standalone --diff-file,
#   or in commit/PR texts is blocked.
# - Similar literals and adversarial contexts at the same path (extra chars,
#   prefix, uppercase ext, other ext, comment, concatenation, co-occurring
#   disallowed filename on the same line) are blocked.
# - Candidate self-exemption of a fixed filename is validated syntactically
#   (no exit 2) and still blocks code when absent from the trusted kit.
eft_sport_path="services/api/internal/garmin/parser_sport.go"
eft_sport_tok="sport.$E_FIT"
EFT_FIX="$TMP/eft-fixed"
new_repo "$EFT_FIX"
mkdir -p "$EFT_FIX/.githooks" "$EFT_FIX/services/api/internal/garmin" "$EFT_FIX/services/api/internal/handler" "$EFT_FIX/src"
cp "$KIT/opaque-run-allowlist-paths.txt" "$KIT"/large-files-allowlist-* "$KIT/filename-templates.allow" "$EFT_FIX/.githooks/"
printf 'package garmin\n' > "$EFT_FIX/$eft_sport_path"
printf 'package handler\n' > "$EFT_FIX/$eft_act_path"
printf '# notes\n' > "$EFT_FIX/README.md"
git -C "$EFT_FIX" add -A && git -C "$EFT_FIX" commit -q -m init

# Allowed fixed literal at exact path passes staged & range, blocks without allowlist.
cat > "$EFT_FIX/$eft_sport_path" <<EOF
package garmin

func store() error {
	_, err := storeHealthFIT(ctx, db, fs, data, userID, "sport", "$eft_sport_tok", now)
	return err
}
EOF
git -C "$EFT_FIX" add "$eft_sport_path"
tsv_in "$EFT_FIX" "$KIT/guard-scan" --staged --format tsv
expect_status 0 "filename-templates: fixed filename passes at exact allowed path (staged)"
tsv_in "$EFT_FIX" "$EFT_EMPTY_STAGED_KIT/guard-scan" --staged --format tsv
expect_status 1 "filename-templates: empty allowlist blocks fixed filename at allowed path (staged)"
expect_count 1 '^sensitive-filename' "filename-templates: empty allowlist fixed filename count"
git -C "$EFT_FIX" commit -q -m allow-sport-fixed
tsv_in "$EFT_FIX" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_status 0 "filename-templates: fixed filename passes at exact allowed path (range)"
tsv_in "$EFT_FIX" "$EFT_EMPTY_STAGED_KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_status 1 "filename-templates: empty allowlist blocks fixed filename at allowed path (range)"
expect_count 1 '^sensitive-filename' "filename-templates: empty allowlist fixed filename range count"

# Same fixed filename at another path (Go file or README) is blocked.
cat > "$EFT_FIX/$eft_act_path" <<EOF
package handler

func other() string {
	return "$eft_sport_tok"
}
EOF
git -C "$EFT_FIX" add "$eft_act_path"
tsv_in "$EFT_FIX" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "filename-templates: fixed filename blocked at another Go path"
expect_count 1 '^sensitive-filename' "filename-templates: fixed filename wrong Go path count"
printf 'package handler\n' > "$EFT_FIX/$eft_act_path"
git -C "$EFT_FIX" add "$eft_act_path"

printf '# notes\nUse "%s" here.\n' "$eft_sport_tok" > "$EFT_FIX/README.md"
git -C "$EFT_FIX" add README.md
tsv_in "$EFT_FIX" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "filename-templates: fixed filename blocked in README"
expect_count 1 '^sensitive-filename' "filename-templates: fixed filename README count"
printf '# notes\n' > "$EFT_FIX/README.md"
git -C "$EFT_FIX" add README.md

# Similar fixed names, case/ext variants, comment, concatenation and same-line
# co-occurrence at the SAME path must all stay blocked.
cat > "$EFT_FIX/$eft_sport_path" <<EOF
package garmin

func badVariants() {
	_ = "sport2.$E_FIT"
	_ = "my-sport.$E_FIT"
	_ = "sport.$E_FIT_UP"
	_ = "sport.$E_GPX"
	// "$eft_sport_tok"
	_ = "prefix" + "$eft_sport_tok"
	_ = "$eft_sport_tok" + "tail"
	_ = storePair("morning-ride.$E_FIT", "$eft_sport_tok")
	_ = storePair("$eft_sport_tok", "morning-ride.$E_FIT")
}
EOF
git -C "$EFT_FIX" add "$eft_sport_path"
tsv_in "$EFT_FIX" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "filename-templates: similar and adversarial fixed names blocked at same path"
expect_count 9 '^sensitive-filename' "filename-templates: all 9 fixed-name negative variants reported"

# Fixed filename remains strict in standalone --diff-file and commit/PR texts.
diff_for "$eft_sport_path" "_, err := storeHealthFIT(ctx, db, fs, data, userID, \"sport\", \"$eft_sport_tok\", now)" > "$TMP/eft-sport-standalone.diff"
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-sport-standalone.diff"
expect_status 1 "filename-templates: fixed filename stays strict in standalone diff"
for eft_prof in public-body commit-message; do
    printf 'fix0\0\0\0line\n%s\0' "$eft_sport_tok" > "$TMP/eft-fix-rec"
    tsv_in "$TMP" "$KIT/guard-scan" --format tsv --profile "$eft_prof" --records "$TMP/eft-fix-rec"
    expect_status 1 "filename-templates: fixed filename stays strict in $eft_prof"
    expect_count 1 '^sensitive-filename' "filename-templates: fixed filename count in $eft_prof"
done

# Candidate self-exemption of a fixed filename does not exit 2 (valid syntax)
# and still blocks code when absent from the trusted kit (staged and range).
EFT_FIX_SELF="$TMP/eft-fixed-self"
new_repo "$EFT_FIX_SELF"
mkdir -p "$EFT_FIX_SELF/.githooks" "$EFT_FIX_SELF/src"
cp "$KIT/opaque-run-allowlist-paths.txt" "$KIT"/large-files-allowlist-* "$KIT/filename-templates.allow" "$EFT_FIX_SELF/.githooks/"
git -C "$EFT_FIX_SELF" add -A && git -C "$EFT_FIX_SELF" commit -q -m init
printf 'package src\nvar f = "morning-ride.%s"\n' "$E_FIT" > "$EFT_FIX_SELF/src/custom.go"
printf 'src/custom.go morning-ride %s\n' "$E_FIT" >> "$EFT_FIX_SELF/.githooks/filename-templates.allow"
git -C "$EFT_FIX_SELF" add src/custom.go .githooks/filename-templates.allow
tsv_in "$EFT_FIX_SELF" "$KIT/guard-scan" --staged --format tsv
expect_status 1 "filename-templates: staged self-exemption of fixed filename is blocked when not in trusted kit"
expect_count 1 '^sensitive-filename' "filename-templates: staged fixed self-exemption finding count"
git -C "$EFT_FIX_SELF" commit -q -m self-exempt-fixed
tsv_in "$EFT_FIX_SELF" "$KIT/guard-scan" --format tsv --range 'HEAD^!'
expect_status 1 "filename-templates: range self-exemption of fixed filename is blocked when not in trusted kit"
expect_count 1 '^sensitive-filename' "filename-templates: range fixed self-exemption finding count"

# Whitespace-heavy performance probe (40,000 leading spaces before code).
eft_ws_line=$(LC_ALL=C awk -v t="$eft_t1" 'BEGIN { for (i = 0; i < 40000; i++) printf " "; printf "fmt.Sprintf(\"%s\", d)", t }')
diff_for "$eft_act_path" "$eft_ws_line" > "$TMP/eft-ws-perf.diff"
eft_t0=$SECONDS
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-ws-perf.diff"
eft_dt=$((SECONDS - eft_t0))
expect_status 1 "filename-templates: 40k leading spaces retain strict standalone classification"
if [ "$eft_dt" -le 5 ]; then ok
else bad "filename-templates: 40k leading spaces took ${eft_dt}s (expected <= 5s)"; fi

# Output write failure probe (/dev/full) sourcing actual constants & parser
# directly from guard-scan (no copied regex definitions).
if [ -w /dev/full ]; then
    eft_parser_defs=$(LC_ALL=C awk '
        /^(SENSITIVE_EXT_ALT|TEST_OR_FIXTURE_PATH_RE|GUARD_FIXTURE_PATH_RE)=/ { print }
        /^parse_filename_template_allowlist\(\)/,/^}/ { print }
    ' "$KIT/guard-scan")
    run_in "$TMP" bash -c '
        PROG=guard-scan
        die() { echo "$PROG: $*" >&2; exit 2; }
        '"$eft_parser_defs"'
        parse_filename_template_allowlist "$1" "filename-templates.allow" /dev/full
    ' _ "$KIT/filename-templates.allow"
    expect_status 2 "filename-templates: parser write failure to /dev/full exits 2"
    expect_out "cannot write parsed filename-templates allowlist" "filename-templates: parser /dev/full diagnostic"
fi

# Bounded linear-time performance probe on a pathological ~250 KB line.
eft_big_line=$(LC_ALL=C awk -v e="$E_FIT" 'BEGIN { s = "\"%d." e "\""; for (i = 1; i <= 25000; i++) printf "%s%s", (i > 1 ? "," : ""), s }')
diff_for "$eft_kom_act_path" "f($eft_big_line)" > "$TMP/eft-perf.diff"
eft_t0=$SECONDS
tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-perf.diff"
eft_dt=$((SECONDS - eft_t0))
expect_status 1 "filename-templates: 250 KB repeated template retains strict standalone classification"
if [ "$eft_dt" -le 10 ]; then ok
else bad "filename-templates: 250 KB pathological line took ${eft_dt}s (expected <= 10s)"; fi

# Deterministic negative control (permanent): a kit copy with an empty allowlist
# must still block the exact templates on main.
EFT_EMPTY_KIT="$TMP/eft-empty-kit"
cp -R "$KIT" "$EFT_EMPTY_KIT"
printf '# empty for negative control\n' > "$EFT_EMPTY_KIT/filename-templates.allow"
tsv_in "$TMP" "$EFT_EMPTY_KIT/guard-scan" --format tsv --diff-file "$TMP/eft-ok-act.diff"
expect_status 1 "negative control: empty allowlist blocks activities.go templates"
tsv_in "$TMP" "$EFT_EMPTY_KIT/guard-scan" --format tsv --diff-file "$TMP/eft-ok-zip.diff"
expect_status 1 "negative control: empty allowlist blocks export_zip.go templates"

# Historical negative control against the previous kit (when origin/main lacks
# the allowlist): old kit blocks existing templates and misses comma-adjacent names.
if git -C "$REPO_ROOT" rev-parse -q --verify "$OLD_REF^{commit}" >/dev/null \
    && git -C "$REPO_ROOT" cat-file -e "$OLD_REF:.githooks/guard-scan" 2>/dev/null \
    && ! git -C "$REPO_ROOT" cat-file -e "$OLD_REF:.githooks/filename-templates.allow" 2>/dev/null; then
    EFT_OLD="$TMP/eft-oldkit"
    mkdir -p "$EFT_OLD"
    git -C "$REPO_ROOT" archive "$OLD_REF" .githooks | tar -x -C "$EFT_OLD"
    tsv_in "$TMP" "$EFT_OLD/.githooks/guard-scan" --format tsv --diff-file "$TMP/eft-ok-act.diff"
    expect_status 1 "negative control: previous kit blocks allowed activities.go templates"
    tsv_in "$TMP" "$EFT_OLD/.githooks/guard-scan" --format tsv --diff-file "$TMP/eft-ok-zip.diff"
    expect_status 1 "negative control: previous kit blocks allowed export_zip.go templates"
    diff_for "$eft_act_path" "\"example-a.$E_FIT,morning-ride.$E_FIT\"" > "$TMP/eft-comma.diff"
    tsv_in "$TMP" "$EFT_OLD/.githooks/guard-scan" --format tsv --diff-file "$TMP/eft-comma.diff"
    expect_status 0 "negative control: previous kit misses comma-adjacent name in diff"
    tsv_in "$TMP" "$KIT/guard-scan" --format tsv --diff-file "$TMP/eft-comma.diff"
    expect_status 1 "new kit blocks comma-adjacent name in diff"
elif ! git -C "$REPO_ROOT" rev-parse -q --verify "$OLD_REF^{commit}" >/dev/null \
    || ! git -C "$REPO_ROOT" cat-file -e "$OLD_REF:.githooks/guard-scan" 2>/dev/null; then
    echo "SKIP: negative control of filename-templates ($OLD_REF unavailable or lacks .githooks/guard-scan)"
else
    echo "SKIP: negative control of filename-templates ($OLD_REF already carries .githooks/filename-templates.allow)"
fi

# Exercise the complete pull request body, including the trailer. The template
# itself raises no wording warning. Wording can warn, but a private value must
# stop delivery.
ept_body=$(git -C "$REPO_ROOT" show HEAD:.github/pull_request_template.md) || exit 2
ept_title="feat: add the view"
for ept_form in blank filled; do
    if [ "$ept_form" = filled ]; then
        case $ept_body in *"Assisted-by: <Tool> (<Model>)"*) ok ;; *) bad "template: trailer placeholder" ;; esac
        ept_body=${ept_body/"<Tool> (<Model>)"/"Zz Tool ($AGENT_B)"}
        ept_body="See $WF_WORD, written with $AGENT_B."$'\n\n'"$ept_body"
    fi
    gg "$GR" "$TMP/in.none" pr create -t "$ept_title" -b "$ept_body"
    passes "template: $ept_form"
    same_args "template: $ept_form" pr create -t "$ept_title" -b "$ept_body"
    if [ "$ept_form" = filled ]; then
        expect_out "[workflow-wording] argument 6: workflow term:" "template: workflow warning"
        expect_count 1 '\[agent-model\] argument 6: agent/model name:' "template: agent name warning, trailer exempt"
    else
        expect_no_out "[workflow-wording]" "template: no workflow warning when blank"
        expect_no_out "[agent-model]" "template: no agent name warning when blank"
    fi
    pp_tmp_empty "$GR" "template: $ept_form"
done
gg "$GR" "$TMP/in.none" pr create -t "$ept_title" -b "$ept_body"$'\n'"$PT_A"
blocks "template: private value" private-term "argument 6:"
pp_tmp_empty "$GR" "template: private value"

# BASH_VERSINFO is read-only. Substitute only its major version in a kit
# copy to exercise the boundary without requiring another interpreter.
EBV="$TMP/ec-version"
new_repo "$EBV"
mkdir "$TMP/ebv-kit"
cp -p "$KIT/guard-scan.awk" "$TMP/ebv-kit/" || exit 2
printf 'plain\n' > "$TMP/ebv-clean"
printf '%s\n' "$HOME_PATH" > "$TMP/ebv-local"
sed 's/BASH_VERSINFO\[0\]/ebv_major/g' "$KIT/guard-scan" > "$TMP/ebv-kit/guard-scan" || exit 2
for ebv_major in 3 4; do
    for ebv_kind in clean local; do
        tsv_in "$EBV" env ebv_major="$ebv_major" bash "$TMP/ebv-kit/guard-scan" --format tsv \
            --profile commit-message --text-file "$TMP/ebv-$ebv_kind"
        if [ "$ebv_major" = 3 ]; then
            expect_status 2 "shell version: old interpreter, $ebv_kind"
            if [ -z "$OUT" ] && [ "$(cat "$TMP/stderr")" = 'guard-scan: Run with Bash 4 or newer.' ] \
                && [ ! -e "$EBV/.git/skadia-guard" ]; then
                ok
            else
                bad "shell version: expected one instruction before any work"
            fi
        elif [ "$ebv_kind" = clean ]; then
            expect_status 0 "shell version: minimum, clean"
        else
            expect_status 1 "shell version: minimum, home directory"
            expect_out "local-path${TAB}privacy${TAB}text${TAB}local/private detail: 1:" "shell version: minimum rule"
            pp_tmp_empty "$EBV" "shell version: minimum"
        fi
    done
done
