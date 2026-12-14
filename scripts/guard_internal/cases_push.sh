# shellcheck shell=bash
# shellcheck disable=SC2034  # OUT, ST and the case variables are read by test.sh's helpers
#
# Further cases for the push hook. Sourced by test.sh: uses its
# helpers, counters and temporary directory, and is not meant to run on its
# own. Strings that the kit's own rules look for are assembled at run time.

# ---------------------------------------------------------------------------
# Tool failures. Wrappers for git, awk, sort and grep in front of PATH let
# exactly one chosen call fail: pw_run <repo> <url> <input> <tool> <glob>
# <exit> [after] runs the hook like pp_run; a call of <tool> whose
# arguments match <glob> exits with <exit> (after running the real tool
# when "after" is given), every other call runs the real tool. A call that
# matched leaves $TMP/pw.hit, so a case shows that the failure took place.
# ---------------------------------------------------------------------------
PW_DIR="$TMP/pwrap"
mkdir -p "$PW_DIR"
for _t in git awk sort grep tr; do
    _real="$(type -P "$_t")"
    cat > "$PW_DIR/$_t" <<EOF
#!/bin/sh
if [ "\${PW_TOOL:-}" = "$_t" ]; then
    case "\$*" in
        \$PW_PAT)
            : > "\$PW_HIT"
            if [ "\${PW_MODE:-}" = after ]; then "$_real" "\$@"; fi
            exit "\$PW_EXIT" ;;
    esac
fi
exec "$_real" "\$@"
EOF
    chmod +x "$PW_DIR/$_t"
done
pw_run() {
    rm -f "$TMP/pw.hit"
    OUT="$(cd "$1" && printf '%s' "$3" | PW_TOOL="$4" PW_PAT="$5" PW_EXIT="$6" PW_MODE="${7:-}" \
        PW_HIT="$TMP/pw.hit" PATH="$PW_DIR:$PATH" "$KIT/pre-push" origin "$2" 2>&1)"
    ST=$?
}
pw_hit() { if [ -f "$TMP/pw.hit" ]; then ok; else bad "$1: the wrapped call did not take place"; fi; }

# Allocate a new source and receiver for each invocation. Fail setup even
# when an intermediate command in a shared helper fails.
push_fixture() {
    local root
    root=$(mktemp -d "$TMP/push.XXXXXXXX") || exit 2
    PU="$root/source"
    URL_U="$PU.git"
    (set -e
        [ ! -e "$PU" ] && [ ! -e "$URL_U" ] || exit 2
        pp_new "${PU#"$TMP/"}"
        priv_setup "$PU"
        [ "$(git -C "$PU" branch --show-current)" = main ]
        [ "$(git -C "$PU" remote)" = origin ]
        [ "$(git -C "$PU" rev-parse main)" = "$(git --git-dir="$URL_U" rev-parse main)" ]
    )
    [ "$?" = 0 ] || exit 2
}
# The receiver must have exactly the expected refs, including after a
# refusal. A successful push must deliver the requested object.
push_received() {
    local actual expected
    actual=$(git --git-dir="$URL_U" for-each-ref --format='%(objectname) %(refname)') || exit 2
    expected=$(printf '%s refs/heads/main\n' "$BASE_ID"; if [ "$#" -gt 0 ]; then printf '%s %s\n' "$1" "$2"; fi)
    if [ "$actual" = "$expected" ]; then ok; else bad "unexpected receiver state: $actual"; fi
}

# The two branches introduce the same image. One adds its line and
# removes the image again, keeping or dropping the line at its tip.
media_push() {
    local mode=$1 path="frontend/public/photo.$E_PNG" list=.githooks/media-signoff.txt a b
    push_fixture
    BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
    (
        set -e
        cd "$PU"
        git switch -qc photo-a
        mkdir -p frontend/public .githooks
        printf '%bphoto' "$B_PNG" > "$path"
        git add "$path"
        printf '%s %s\n' "$(git rev-parse ":$path")" "$path" > "$list"
        git add "$list"
        git commit -qm "add photo with its line"
        git rm -q "$path"
        if [ "$mode" = drop ]; then git rm -q "$list"; fi
        git commit -qm "remove photo"
        git switch -qc photo-b main
        mkdir -p frontend/public
        printf '%bphoto' "$B_PNG" > "$path"
        git add "$path"
        git commit -qm "add photo"
    )
    [ "$?" = 0 ] || exit 2
    a=$(git -C "$PU" rev-parse photo-a^) || exit 2
    b=$(git -C "$PU" rev-parse photo-b) || exit 2
    [ "$(git -C "$PU" rev-parse "$a:$path")" = "$(git -C "$PU" rev-parse "$b:$path")" ] || exit 2
    run_in "$PU" git -c core.hooksPath="$KIT" push origin photo-a photo-b
    expect_status 1 "media push: $mode the line"
    expect_out "[media-signoff] commit $b: MEDIA-SIGNOFF: $path " "media push: unsigned branch ($mode)"
    expect_out "refs/heads/photo-b -> refs/heads/photo-b: 1 new commit(s), 1 finding(s)" "media push: branch b ($mode)"
    if [ "$mode" = drop ]; then
        expect_out "[media-signoff] commit $a: MEDIA-SIGNOFF: $path " "media push: removed line"
        expect_out "refs/heads/photo-a -> refs/heads/photo-a: 2 new commit(s), 1 finding(s)" "media push: missing line at tip"
    else
        expect_out "refs/heads/photo-a -> refs/heads/photo-a: 2 new commit(s), 0 finding(s)" "media push: retained line"
    fi
    push_received
    if [ "$mode" = keep ]; then
        run_in "$PU" git -c core.hooksPath="$KIT" push origin photo-a
        expect_status 0 "media push: retained line covers the removed image"
        push_received "$(git -C "$PU" rev-parse photo-a)" refs/heads/photo-a
    fi
}
media_push drop
media_push keep

# Work directory checks must precede both chmod and stale directory cleanup.
for mode in real linked; do
    push_fixture
    BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
    pp_commit "$PU" sample.txt clean "feat: sample" || exit 2
    tip=$(git -C "$PU" rev-parse HEAD) || exit 2
    work="$PU/.git/skadia-guard/tmp"
    target="$work"
    if [ "$mode" = linked ]; then
        target="$PU.other"
        ln -s "$target" "$work" || exit 2
    fi
    mkdir -p "$target/push.old" && chmod 755 "$target" || exit 2
    printf 'keep\n' > "$target/push.old/file" && touch -d '3 days ago' "$target/push.old" || exit 2
    label="pre-push: $mode work directory"
    pp_run "$PU" "$URL_U" "$(pp_line "$PU" HEAD refs/heads/topic)"
    if [ "$mode" = linked ]; then
        expect_status 2 "$label"
        expect_out "unsafe guard directory: $work. Use a real, accessible directory here." "$label"
        run_in "$PU" git -c core.hooksPath="$KIT" push origin HEAD:refs/heads/topic
        expect_status 1 "$label push"
        expect_out "unsafe guard directory: $work." "$label push"
        [ "$(readlink "$work")" = "$target" ] || bad "$label: link changed"
        [ "$(stat -c %a "$target")" = 755 ] || bad "$label: target mode changed"
        printf 'keep\n' | cmp -s - "$target/push.old/file" || bad "$label: target contents changed"
        push_received
    else
        expect_status 0 "$label"
        expect_out "refs/heads/topic: 1 new commit(s), 0 finding(s)" "$label"
        [ "$(stat -c %a "$work")" = 700 ] && [ ! -e "$work/push.old" ] || bad "$label: protection or cleanup failed"
        run_in "$PU" git -c core.hooksPath="$KIT" push origin HEAD:refs/heads/topic
        expect_status 0 "$label push"
        push_received "$tip" refs/heads/topic
    fi
done

# A second rewrite would query a repository that already has the private
# commit. Each single-rule control starts without it.
rw_push() {
    local mode=$1 branch=$2 target url label tip
    push_fixture
    BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
    target=refs/heads/probe
    url="$URL_U"
    label="pre-push: $mode $branch"
    (set -e
        git -C "$PU" switch -q -c "$branch"
        if [ "$branch" = rwhot ]; then
            pp_commit "$PU" src/rw.txt "about $PT_A" "feat: rw hot"
        else
            pp_commit "$PU" src/rwc.txt "clean" "feat: rw clean"
        fi
        git -C "$PU" switch -q main
    )
    [ "$?" = 0 ] || exit 2
    tip=$(git -C "$PU" rev-parse "$branch") || exit 2
    case "$mode" in
        chain|insteadOf|named)
            url=zzsyn:dest
            git -C "$PU" config "url.$URL_U.insteadOf" "$url" || exit 2
            if [ "$mode" = chain ]; then
                git init -q --bare "$PU.other" || exit 2
                git -C "$PU" push -q "$PU.other" main "$branch:$target" || exit 2
                git -C "$PU" config "url.$PU.other.insteadOf" "$URL_U" || exit 2
            elif [ "$mode" = named ]; then
                git -C "$PU" remote add rwa "$url" || exit 2
                url=rwa
            fi ;;
        pushInsteadOf)
            git -C "$PU" config "url.${PU%/*}/.pushInsteadOf" zzpush: || exit 2
            url=zzpush:source.git ;;
    esac
    run_in "$PU" git -c core.hooksPath="$KIT" push "$url" "$branch:$target"
    if [ "$mode" = chain ]; then
        expect_status 1 "$label"
        expect_out "the destination cannot be checked" "$label"
        push_received
    elif [ "$branch" = rwhot ]; then
        expect_status 1 "$label"
        expect_out "nothing was pushed" "$label"
        expect_out "[private-term] commit $tip:" "$label"
        push_received
    else
        expect_status 0 "$label"
        expect_out "1 new commit(s), 0 finding(s)" "$label"
        push_received "$tip" "$target"
    fi
}
rw_push chain rwhot
for mode in insteadOf named pushInsteadOf plain; do
    rw_push "$mode" rwhot
    rw_push "$mode" rwclean
done

# ---------------------------------------------------------------------------
# A failed object-type query or tag sort must not end the tag inspection.
# ---------------------------------------------------------------------------
tag_fixture() {
    push_fixture
    (set -e
        pp_commit "$PU" src/t15.txt "clean" "feat: t15"
        git -C "$PU" tag -a -m "notes on $PT_A" t15a
    )
    [ "$?" = 0 ] || exit 2
    T15="$(git -C "$PU" rev-parse t15a)" || exit 2
    IN15="$(pp_line "$PU" refs/tags/t15a refs/tags/t15a)"
}
tag_fixture
pp_run "$PU" "$URL_U" "$IN15"
expect_status 1 "pre-push: tag with a private term (control)"
expect_out "[private-term] tag $T15 (message)" "pre-push: private tag message"
tag_fixture
pw_run "$PU" "$URL_U" "$IN15" git "cat-file -t $T15" 128
expect_status 2 "pre-push: failed type query of a tag object stops the push"
pw_hit "pre-push: failed type query of a tag object"
for when in before after; do
    tag_fixture
    pw_run "$PU" "$URL_U" "$IN15" sort "*tags.new" 2 "$when"
    expect_status 2 "pre-push: failed sort of the new tags ($when output)"
    pw_hit "pre-push: failed sort of the new tags"
done

# A failed count of the new commits must not switch the checks off.
branch_fixture() {
    push_fixture
    (set -e
        git -C "$PU" switch -q -c "$1"
        pp_commit "$PU" "src/$1.txt" "$2" "feat: $1"
    )
    [ "$?" = 0 ] || exit 2
    BRANCH_IN="$(pp_line "$PU" "refs/heads/$1" "refs/heads/$1")"
}
branch_fixture t16 "about $PT_A"
pw_run "$PU" "$URL_U" "$BRANCH_IN" awk "*NR*/new.all" 2
expect_status 2 "pre-push: failed count of the new commits stops the push"
pw_hit "pre-push: failed count of the new commits"

# An alternate spelling of the receiver URL must never let a stale
# tracking ref hide an unpublished commit.
for mode in clean blocked configured empty deletion error; do
    value="about $PT_A"
    if [ "$mode" = clean ]; then value=clean; fi
    branch_fixture topic "$value"
    BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
    tip=$(git -C "$PU" rev-parse topic) || exit 2
    git -C "$PU" update-ref refs/remotes/origin/stale "$tip" || exit 2
    case "$mode" in
        empty) git -C "$PU" config skadia.guard.publishedRemote "" || exit 2 ;;
        configured|deletion)
            git -C "$PU" config skadia.guard.publishedRemote origin || exit 2
            if [ "$mode" = deletion ]; then BRANCH_IN="(delete) $ZERO_ID refs/heads/main $BASE_ID"; fi ;;
    esac
    label="pre-push: published remote $mode"
    if [ "$mode" = error ]; then
        pw_run "$PU" "$URL_U" "$BRANCH_IN" git "config *--get-all skadia.guard.publishedRemote" 128
        pw_hit "$label"
        expect_status 2 "$label"
        expect_out "cannot read skadia.guard.publishedRemote" "$label"
    else
        pp_run "$PU" "file://$URL_U" "$BRANCH_IN" "file://$URL_U"
        case "$mode" in
            clean) expect_status 0 "$label"; expect_out "refs/heads/topic: 1 new commit(s), 0 finding(s)" "$label" ;;
            blocked) expect_status 1 "$label"; expect_out "[private-term] commit $tip:" "$label" ;;
            *)
                expect_status 2 "$label"
                expect_out "git config --unset-all skadia.guard.publishedRemote" "$label"
                expect_count 1 '^' "$label" ;;
        esac
    fi
    push_received
done

# Above the cap the same term in a file and its commit message produces
# only the message finding. The history at the limit is still allowed.
push_fixture
BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
mk_commits "$PU" topic 500 || exit 2
pp_run "$PU" "$URL_U" "$(pp_line "$PU" topic refs/heads/topic)"
expect_status 0 "pre-push: clean history at the cap"
expect_out "refs/heads/topic: 500 new commit(s), 0 finding(s)" "pre-push: count at cap"
printf 'about %s\n' "$PT_A" > "$PU/sample.txt" && git -C "$PU" add sample.txt || exit 2
tree=$(git -C "$PU" write-tree) || exit 2
tip=$(git -C "$PU" commit-tree "$tree" -p topic -m "feat: about $PT_A") || exit 2
run_in "$PU" git -c core.hooksPath="$KIT" push origin "$tip:refs/heads/topic"
expect_status 1 "pre-push: over the cap"
expect_out "[commit-cap] push: COMMIT-CAP: 501 new commits in one push (more than 500). Skipped file content checks and secret scans of patches. Commit and tag messages, identities and names were still checked." "pre-push: cap explains coverage"
expect_out "[private-term] commit $tip (message): private term" "pre-push: message checked above cap"
expect_no_out "[private-term] commit $tip: private term" "pre-push: file skipped above cap"
push_received

# The grouped gitleaks runs: an error status of the grouping is no empty
# result; a gitleaks file of a pushed tip that is no file is no missing file.
branch_fixture t49 clean
pp_run "$PU" "$URL_U" "$BRANCH_IN"
expect_status 0 "pre-push: clean branch for the gitleaks cases (control)"
branch_fixture t49 clean
pw_run "$PU" "$URL_U" "$BRANCH_IN" awk "*/gl.groups" 2 after
expect_status 2 "pre-push: gitleaks grouping with an error status stops the push"
pw_hit "pre-push: gitleaks grouping with an error status"
branch_fixture t49 clean
(set -e
    pp_commit "$PU" .gitleaks.toml/part x "chore: odd layout"
)
[ "$?" = 0 ] || exit 2
pp_run "$PU" "$URL_U" "$(pp_line "$PU" refs/heads/t49 refs/heads/t49)"
expect_status 2 "pre-push: .gitleaks.toml that is a directory stops the push"
expect_out ".gitleaks.toml" "pre-push: .gitleaks.toml that is a directory named"

# ---------------------------------------------------------------------------
# Engine results: exit 1 blocks whatever the output says; output that does
# not match the exit status is an engine error.
# ---------------------------------------------------------------------------
K48="$TMP/kit48"
mkdir -p "$K48"
cp -p "$KIT"/* "$K48/"
cat > "$K48/guard-scan" <<EOF
#!/bin/sh
if [ -n "\${ENG_PAT:-}" ]; then
    case "\$*" in
        \$ENG_PAT)
            case "\$ENG_MODE" in
                silent1) exit 1 ;;
                short1) printf 'zz-rule\tprivacy\n'; exit 1 ;;
                extra0) printf 'zz-rule\tprivacy\tzzid\tzz message\n'; exit 0 ;;
            esac ;;
    esac
fi
exec "$KIT/guard-scan" "\$@"
EOF
chmod +x "$K48/guard-scan"
# k48_run <glob> <mode>: the clean push of t49 with the
# wrapped engine.
k48_run() {
    branch_fixture t49 clean
    OUT="$(cd "$PU" && printf '%s' "$(pp_line "$PU" t49 refs/heads/t48)" \
        | ENG_PAT="$1" ENG_MODE="$2" "$K48/pre-push" origin "$URL_U" 2>&1)"
    ST=$?
}
k48_run "zz-none" none
expect_status 0 "pre-push: wrapped engine, clean push (control)"
k48_run "*--range*" silent1
expect_status 2 "pre-push: range scan exit 1 without findings is an engine error"
k48_run "*--profile commit-message*" silent1
expect_status 2 "pre-push: message scan exit 1 without findings is an engine error"
k48_run "*--profile ref-name*" silent1
expect_status 2 "pre-push: name scan exit 1 without findings is an engine error"
k48_run "*--profile ref-name*" short1
expect_status 2 "pre-push: malformed engine output is an engine error"
k48_run "*--range*" extra0
expect_status 2 "pre-push: findings with exit 0 are an engine error"

# ---------------------------------------------------------------------------
# Raw commit and tag objects: what git stores is what gets checked. A NUL
# byte, a header value of the wrong form, a continuation line where none
# belongs, signature data that is no signature and any tag header the hook
# does not know stop the push; free text in a signature's armor headers is
# scanned.
# ---------------------------------------------------------------------------
raw_fixture() {
    push_fixture
    RO_TREE="$(git -C "$PU" rev-parse 'main^{tree}')" || exit 2
    RO_MAIN="$(git -C "$PU" rev-parse main)" || exit 2
}
RO_ID="Guard Test <dev@example.com> 1700000000 +0000"
RO_B64="iHUEABYKAB0WIQzz0123456789abcdefABCDEF+/zz"
# ro_commit <header lines after committer, each ending in \n> <message>:
# a commit object written as given; prints its id.
ro_commit() {
    printf 'tree %s\nparent %s\nauthor %s\ncommitter %s\n%b\n%s' "$RO_TREE" "$RO_MAIN" "$RO_ID" "$RO_ID" "$1" "$2" \
        | git -C "$PU" hash-object --literally -t commit -w --stdin
}
# ro_tag <header lines after tagger, each ending in \n> <message>
ro_tag() {
    printf 'object %s\ntype commit\ntag zz-raw\ntagger %s\n%b\n%s' "$RO_MAIN" "$RO_ID" "$1" "$2" \
        | git -C "$PU" hash-object --literally -t tag -w --stdin
}
# ro_push <expected status> <description> <ref> <object>
ro_push() {
    pp_run "$PU" "$URL_U" "$3 $4 $3 $ZERO_ID
"
    expect_status "$1" "$2"
}
raw_fixture
RO="$(ro_commit '' 'feat: plain raw commit')"
ro_push 0 "pre-push: raw commit without extras (control)" refs/heads/ro0 "$RO"
raw_fixture
RO="$({ printf 'tree %s\nparent %s\nauthor %s\ncommitter %s\n\nfeat: nul\n' "$RO_TREE" "$RO_MAIN" "$RO_ID" "$RO_ID"
        printf '\0'; printf 'about %s\n' "$PT_A"; } | git -C "$PU" hash-object --literally -t commit -w --stdin)"
ro_push 1 "pre-push: NUL byte in a commit message" refs/heads/ro1 "$RO"
expect_out "[nul-byte] commit $RO" "pre-push: NUL byte named"
expect_out "[private-term] commit $RO (message)" "pre-push: text after the NUL byte is scanned"
raw_fixture
RO="$(ro_commit "encoding $PW_A\n" 'feat: odd encoding')"
ro_push 1 "pre-push: private word as the encoding header" refs/heads/ro2 "$RO"
expect_out "[commit-header] commit $RO" "pre-push: encoding header finding"
raw_fixture
RO="$(ro_commit 'encoding ISO-8859-1\n' 'feat: latin encoding')"
ro_push 1 "pre-push: a message in another encoding is refused" refs/heads/ro3 "$RO"
raw_fixture
RO="$(ro_commit 'encoding UTF-8\n' 'feat: utf encoding')"
ro_push 0 "pre-push: encoding UTF-8 passes" refs/heads/ro4 "$RO"
raw_fixture
RO="$(ro_commit " note $PT_A\n" 'feat: continuation')"
ro_push 1 "pre-push: continuation line after the committer" refs/heads/ro5 "$RO"
expect_out "[commit-header] commit $RO" "pre-push: continuation finding"
raw_fixture
RO="$(ro_commit "gpgsig -----BEGIN PGP SIGNATURE-----\n \n about $PT_A\n -----END PGP SIGNATURE-----\n" 'feat: fake signature')"
ro_push 1 "pre-push: text inside a signature header" refs/heads/ro6 "$RO"
expect_out "[commit-header] commit $RO" "pre-push: signature finding"
raw_fixture
RO="$(ro_commit "gpgsig -----BEGIN PGP SIGNATURE-----\n \n $RO_B64\n =zzAB\n -----END PGP SIGNATURE-----\n" 'feat: signed')"
ro_push 0 "pre-push: a well-formed signature passes" refs/heads/ro7 "$RO"
raw_fixture
RO="$(ro_commit "gpgsig -----BEGIN SSH SIGNATURE-----\n $RO_B64\n -----END SSH SIGNATURE-----\n" 'feat: ssh signed')"
ro_push 0 "pre-push: a well-formed SSH signature passes" refs/heads/ro8 "$RO"
raw_fixture
RO="$(ro_commit "gpgsig -----BEGIN PGP SIGNATURE-----\n Comment: $PW_A\n \n $RO_B64\n -----END PGP SIGNATURE-----\n" 'feat: commented')"
ro_push 1 "pre-push: armor header text of a signature is scanned" refs/heads/ro9 "$RO"
expect_out "[private-word] commit $RO (signature header)" "pre-push: armor header finding"
raw_fixture
RO="$(printf 'tree %s\nparent %s\nauthor %s\ncommitter %s\n\nfeat: bad author\n' "$RO_TREE" "$RO_MAIN" "Guard Test <dev@example.com> 1700000000 +0000 $PW_A" "$RO_ID" \
    | git -C "$PU" hash-object --literally -t commit -w --stdin)"
ro_push 1 "pre-push: text after the author time zone" refs/heads/ro10 "$RO"
expect_out "[commit-header] commit $RO" "pre-push: malformed author finding"
raw_fixture
RO="$(ro_tag "zzextra $PT_A\n" 'notes')"
ro_push 1 "pre-push: unknown header in an annotated tag" refs/tags/ro11 "$RO"
expect_out "[tag-header] tag $RO" "pre-push: tag header finding"
raw_fixture
RO="$(ro_tag " more $PT_A\n" 'notes')"
ro_push 1 "pre-push: continuation line in an annotated tag" refs/tags/ro12 "$RO"
expect_out "[tag-header] tag $RO" "pre-push: tag continuation finding"
raw_fixture
RO="$({ printf 'object %s\ntype commit\ntag zz-raw\ntagger %s\n\nnotes\n' "$RO_MAIN" "$RO_ID"; printf '\0'; printf '%s\n' "$PW_A"; } \
    | git -C "$PU" hash-object --literally -t tag -w --stdin)"
ro_push 1 "pre-push: NUL byte in a tag message" refs/tags/ro13 "$RO"
expect_out "[nul-byte] tag $RO" "pre-push: NUL byte in a tag named"
expect_out "[private-word] tag $RO (message)" "pre-push: tag text after the NUL byte is scanned"
raw_fixture
RO="$(ro_tag '' "$(printf 'notes\n-----BEGIN SSH SIGNATURE-----\n%s\n-----END SSH SIGNATURE-----' "$RO_B64")")"
ro_push 0 "pre-push: signed annotated tag passes" refs/tags/ro14 "$RO"
raw_fixture
RO="$(ro_tag '' "$(printf 'notes\n-----BEGIN SSH SIGNATURE-----\nabout %s\n-----END SSH SIGNATURE-----' "$PT_A")")"
ro_push 1 "pre-push: text inside the signature of a tag" refs/tags/ro15 "$RO"
expect_out "[tag-header] tag $RO" "pre-push: tag signature finding"

# ---------------------------------------------------------------------------
# pre-commit, checks outside the scan engine: a failed git query or a
# compiler run that fails without counted errors stops the commit and never
# lowers the error baseline.
# ---------------------------------------------------------------------------
pc_fixture() {
    PC=$(mktemp -d "$TMP/compiler.XXXXXXXX") || exit 2
    (set -e
        new_repo "$PC"
        mkdir -p "$PC/frontend/node_modules/.bin" "$PC/frontend/src"
        printf '%s\n' "${1:-5}" > "$PC/frontend/.tsc-baseline"
        printf 'frontend/node_modules/\n' > "$PC/.gitignore"
        git -C "$PC" add .gitignore frontend/.tsc-baseline
        git -C "$PC" commit -q -m "chore: baseline"
        # The compiler stand-in prints TSC_STUB_ERRORS error lines and exits with
        # TSC_STUB_EXIT.
        cat > "$PC/frontend/node_modules/.bin/tsc" <<'EOF'
#!/bin/sh
i=0
while [ "$i" -lt "${TSC_STUB_ERRORS:-0}" ]; do
    i=$((i + 1)); echo "src/a.ts($i,1): error TS2322: synthetic"
done
exit "${TSC_STUB_EXIT:-0}"
EOF
        chmod +x "$PC/frontend/node_modules/.bin/tsc"
        printf 'export const a = 1;\n' > "$PC/frontend/src/a.ts"
        git -C "$PC" add frontend/src/a.ts
    )
    [ "$?" = 0 ] || exit 2
}
pc_run() { # <tsc errors> <tsc exit> [PATH prefix]
    OUT="$(cd "$PC" && TSC_STUB_ERRORS="$1" TSC_STUB_EXIT="$2" PATH="${3:-}${3:+:}$PATH" "$KIT/pre-commit" 2>&1)"
    ST=$?
}
pc_baseline() { # <index> <work tree> <description>
    if git -C "$PC" show :frontend/.tsc-baseline | cmp -s - <(printf '%s\n' "$1"); then
        ok
    else bad "$3: unexpected staged baseline"; fi
    if printf '%s\n' "$2" | cmp -s - "$PC/frontend/.tsc-baseline"; then
        ok
    else bad "$3: unexpected worktree baseline"; fi
}
pc_case() {
    pc_fixture "${6:-5}"
    pc_run "$1" "$2"
    expect_status "$3" "pre-commit: $5"
    if [ -n "$4" ]; then expect_out "$4" "pre-commit: $5"; fi
    pc_baseline "${6:-5}" "${6:-5}" "$5"
}
pc_case 5 2 0 '' 'compiler errors at the baseline pass'
pc_case 6 2 1 'tsc errors 6 > baseline 5' 'compiler errors above the baseline block'
pc_case 0 2 2 'tsc failed (exit 2) without reporting errors' 'no counted errors'
pc_case 0 134 2 'tsc failed (exit 134)' 'compiler crash'
pc_case 3 0 2 'tsc reported 3 error(s) but exited 0' 'inconsistent compiler output'
pc_case 3 2 2 'frontend/.tsc-baseline holds no number' 'nonnumeric baseline' zz
pc_fixture
pc_run 1 2
expect_status 0 "pre-commit: lower error count passes"
expect_out 'tsc baseline lowered 5 -> 1' "pre-commit: lower error count"
pc_baseline 1 1 "lower error count"
pc_fixture
PW_TOOL=tr PW_PAT='-d \[\:space\:\]' PW_EXIT=1 PW_HIT="$PC/read-hit" pc_run 1 2 "$PW_DIR"
expect_status 2 "pre-commit: failed baseline read"
if [ -f "$PC/read-hit" ]; then ok; else bad "baseline read was not attempted"; fi
expect_out "cannot read $PC/frontend/.tsc-baseline" "pre-commit: failed baseline read"
pc_baseline 5 5 "failed baseline read"
pc_fixture
chmod 444 "$PC/frontend/.tsc-baseline" || exit 2
if [ ! -w "$PC/frontend/.tsc-baseline" ]; then
    pc_run 1 2
    expect_status 2 "pre-commit: failed baseline write"
    expect_out "cannot write $PC/frontend/.tsc-baseline" "pre-commit: failed baseline write"
    pc_baseline 5 5 "failed baseline write"
fi
pc_fixture
: > "$PC/.git/index.lock" || exit 2
pc_run 1 2
expect_status 2 "pre-commit: failed baseline staging"
expect_out "cannot stage $PC/frontend/.tsc-baseline" "pre-commit: failed baseline staging"
# Staging follows the write. Record the current split state independently.
pc_baseline 5 1 "failed baseline staging"
pc_fixture
# A link at either level must be refused before the compiler or baseline
# writes can touch a target outside the work tree.
for link in file dangling directory; do
    pc_fixture
    outside="$PC.outside"
    case "$link" in
        directory)
            mv "$PC/frontend" "$outside" || exit 2
            ln -s "$outside" "$PC/frontend" || exit 2
            target="$outside/.tsc-baseline" ;;
        file|dangling)
            target="$outside"
            if [ "$link" = file ]; then printf '8\n' > "$target" || exit 2; fi
            ln -sf "$target" "$PC/frontend/.tsc-baseline" || exit 2 ;;
    esac
    tree=$(git -C "$PC" write-tree) || exit 2
    pc_run 1 2
    label="pre-commit: $link baseline link"
    expect_status 2 "$label"
    expect_out "unsafe frontend/.tsc-baseline" "$label"
    if [ "$tree" = "$(git -C "$PC" write-tree)" ]; then ok; else bad "$label: index changed"; fi
    case "$link" in
        dangling) if [ ! -e "$target" ]; then ok; else bad "$label: created target"; fi ;;
        *)
            before=8
            if [ "$link" = directory ]; then before=5; fi
            if printf '%s\n' "$before" | cmp -s - "$target"; then ok; else bad "$label: target changed"; fi ;;
    esac
done

# a failed query of the staged names must not skip the compiler gate
rm -f "$TMP/pw.hit"
OUT="$(cd "$PC" && TSC_STUB_ERRORS=9 TSC_STUB_EXIT=2 PW_TOOL=git PW_PAT="diff --cached --name-only --diff-filter=ACMR" \
    PW_EXIT=128 PW_HIT="$TMP/pw.hit" PATH="$PW_DIR:$PATH" "$KIT/pre-commit" 2>&1)"
ST=$?
expect_status 2 "pre-commit: failed query of the staged names stops the commit"
pw_hit "pre-commit: failed query of the staged names"
# a failed query of the staged workflow files must not skip the linters
pc_workflow() {
    pc_fixture
    mkdir -p "$PC/.github/workflows" "$TMP/stubs-al55" || exit 2
    printf 'on: push\n' > "$PC/.github/workflows/ci.yml" || exit 2
    git -C "$PC" add .github/workflows/ci.yml || exit 2
}
pc_workflow
printf '#!/bin/sh\necho "%s:1:1: synthetic issue"\nexit 1\n' ".github/workflows/ci.yml" > "$TMP/stubs-al55/actionlint"
chmod +x "$TMP/stubs-al55/actionlint"
pc_run 5 2 "$TMP/stubs-al55"
expect_status 1 "pre-commit: workflow linter issue blocks (control)"
pc_workflow
rm -f "$TMP/pw.hit"
OUT="$(cd "$PC" && TSC_STUB_ERRORS=5 TSC_STUB_EXIT=2 PW_TOOL=git PW_PAT="diff --cached --name-only --diff-filter=AM" \
    PW_EXIT=128 PW_HIT="$TMP/pw.hit" PATH="$PW_DIR:$TMP/stubs-al55:$PATH" "$KIT/pre-commit" 2>&1)"
ST=$?
expect_status 2 "pre-commit: failed query of the staged workflow files stops the commit"
pw_hit "pre-commit: failed query of the staged workflow files"

# A staged submodule entry on its own is a staged change, also when the
# local diff settings hide submodules: the hook must reach the scan and
# refuse it. An ordinary file under the same path is the control.
for _setting in none all; do
    for _kind in file gitlink; do
        SM=$(mktemp -d "$TMP/module.XXXXXXXX") || exit 2
        new_repo "$SM" || exit 2
        SM_BASE=$(git -C "$SM" rev-parse HEAD) || exit 2
        if [ "$_kind" = gitlink ]; then
            git -C "$SM" update-index --add --cacheinfo "160000,$SM_BASE,vendor/sub" || exit 2
        else
            mkdir "$SM/vendor" && printf 'clean\n' > "$SM/vendor/sub" && git -C "$SM" add vendor/sub || exit 2
        fi
        SM_TREE=$(git -C "$SM" write-tree) || exit 2
        _label="pre-commit: lone $_kind with diff.ignoreSubmodules=$_setting"
        run_in "$SM" git -c core.hooksPath="$KIT" -c diff.ignoreSubmodules="$_setting" commit -qm "feat: add dependency"
        if [ "$_kind" = gitlink ]; then
            expect_status 1 "$_label"
            expect_out "SUBMODULE: vendor/sub " "$_label"
            if [ "$(git -C "$SM" rev-parse HEAD)" = "$SM_BASE" ]; then ok; else bad "$_label: HEAD changed"; fi
        else
            expect_status 0 "$_label"
            if [ "$(git -C "$SM" rev-parse 'HEAD^{tree}')" = "$SM_TREE" ]; then ok; else bad "$_label: wrong tree committed"; fi
        fi
        if [ "$(git -C "$SM" write-tree)" = "$SM_TREE" ]; then ok; else bad "$_label: staged tree changed"; fi
    done
done

# ---------------------------------------------------------------------------
# Repository discovery of the push hook: git variables in the environment
# must not make the hook (or the engine it calls) read the lists, settings
# or local configuration of another repository. pd holds a commit with a
# foreign e-mail address; pd-other has a local configuration that would let
# every address pass.
# ---------------------------------------------------------------------------
pd_fixture() {
    push_fixture
    PD="$PU"
    BASE_ID=$(git -C "$PD" rev-parse main) || exit 2
    PD_O="$PD.other"
    (set -e
        pp_commit "$PD" src/d.txt "write to $MAIL" "feat: d"
        new_repo "$PD_O"
        mkdir -p "$PD_O/.githooks"
        printf 'EMAIL_ALLOWLIST=.\n' > "$PD_O/.githooks/config.local.sh"
    )
    [ "$?" = 0 ] || exit 2
    PD_IN="$(pp_line "$PD" main refs/heads/main)"
}
pd_hook() { # <dir> <env assignments...>: the hook from <dir> with the input line
    local d="$1"
    shift
    OUT="$(cd "$d" && printf '%s' "$PD_IN" | env "$@" "$KIT/pre-push" origin "$URL_U" 2>&1)"
    ST=$?
}
pd_fixture
pp_run "$PD" "$URL_U" "$PD_IN"
expect_status 1 "pre-push discovery: control, foreign address blocks"
pd_fixture
pd_hook "$PD" GIT_COMMON_DIR="$PD_O/.git"
expect_status 2 "pre-push discovery: exported GIT_COMMON_DIR of another repository"
expect_out "does not name the common git directory of the repository being pushed" "pre-push discovery: exported GIT_COMMON_DIR, message"
pd_fixture
pd_hook "$PD" GIT_COMMON_DIR=.git
expect_status 1 "pre-push discovery: exported relative GIT_COMMON_DIR of the repository itself"
expect_out "PII_EMAIL" "pre-push discovery: relative GIT_COMMON_DIR, the rules still run"
pd_fixture
pd_hook "$PD" GIT_DIR="$PD/.git" GIT_WORK_TREE="$PD_O"
expect_status 2 "pre-push discovery: GIT_WORK_TREE of another repository"
expect_out "belongs to another repository" "pre-push discovery: GIT_WORK_TREE of another repository, message"
pd_fixture
pd_hook "$PD_O" GIT_DIR="$PD/.git"
expect_status 2 "pre-push discovery: GIT_DIR from the work tree of another repository"
# real pushes: git hands the variables to the hook
pd_fixture
run_in "$PD_O" env GIT_DIR="$PD/.git" git -c core.hooksPath="$KIT" push -q origin main
expect_status 1 "pre-push discovery: push with GIT_DIR from another repository's work tree"
expect_out "belongs to another repository" "pre-push discovery: push with GIT_DIR from another work tree, message"
push_received
# the ways git itself sets GIT_DIR keep working: -C, --git-dir from outside
# any repository, a linked worktree
pd_fixture
run_in "$TMP" git -C "$PD" -c core.hooksPath="$KIT" push -q origin main
expect_status 1 "pre-push discovery: push with -C runs the rules"
expect_out "PII_EMAIL" "pre-push discovery: push with -C, finding"
push_received
pd_fixture
mkdir -p "$TMP/pd-nowhere"
run_in "$TMP/pd-nowhere" git --git-dir="$PD/.git" -c core.hooksPath="$KIT" push -q origin main
expect_status 1 "pre-push discovery: push with --git-dir from outside a repository runs the rules"
expect_out "PII_EMAIL" "pre-push discovery: push with --git-dir, finding"
push_received
pd_fixture
git -C "$PD" worktree add -q -b pd-wt "$TMP/pd-wt" main || exit 2
run_in "$TMP/pd-wt" git -c core.hooksPath="$KIT" push -q origin pd-wt
expect_status 1 "pre-push discovery: push from a linked worktree runs the rules"
expect_out "PII_EMAIL" "pre-push discovery: linked worktree, finding"
push_received
pd_fixture
git -C "$PD" worktree add -q -b pd-wt "$PD.wt" "$BASE_ID" || exit 2
(set -e
    pp_commit "$PD.wt" src/clean.txt "clean" "feat: clean"
)
[ "$?" = 0 ] || exit 2
run_in "$PD.wt" git -c core.hooksPath="$KIT" push -q origin pd-wt
expect_status 0 "pre-push discovery: clean push from a linked worktree"
push_received "$(git -C "$PD.wt" rev-parse HEAD)" refs/heads/pd-wt

# Stored history must win over both the default and an exported graft file.
for graft in none local exported; do
    for kind in clean blocked; do
        push_fixture
        BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
        (set -e
            pp_commit "$PU" parent.txt "$kind" "feat: parent"
            pp_commit "$PU" child.txt clean "feat: child"
        )
        [ "$?" = 0 ] || exit 2
        parent=$(git -C "$PU" rev-parse HEAD^) || exit 2
        tip=$(git -C "$PU" rev-parse HEAD) || exit 2
        if [ "$kind" = blocked ]; then
            git -C "$PU" config skadia.guard.forbiddenCommit "$parent" || exit 2
        fi
        git -C "$PU" config advice.graftFileDeprecated false || exit 2
        graft_file="$PU/.git/info/grafts"
        if [ "$graft" = exported ]; then graft_file="$PU/alternate"; fi
        if [ "$graft" != none ]; then
            printf '%s %s\n' "$tip" "$BASE_ID" > "$graft_file" || exit 2
        fi
        input=$(pp_line "$PU" HEAD refs/heads/topic)
        if [ "$graft" = exported ]; then
            GIT_GRAFT_FILE="$graft_file" pp_run "$PU" "$URL_U" "$input"
        else
            pp_run "$PU" "$URL_U" "$input"
        fi
        label="pre-push: $graft graft, $kind parent"
        if [ "$kind" = blocked ]; then
            expect_status 1 "$label"
            expect_out "[forbidden-commit] commit $parent:" "$label"
        else
            expect_status 0 "$label"
        fi
        expect_out "HEAD -> refs/heads/topic: 2 new commit(s)" "$label"
        push_received
    done
done

# Real scanner controls. Only the custom rule can see the synthetic token.
GL_REAL=$(PATH="${PATH#"$TMP/stubs:"}" command -v gitleaks || :)
GL_TOKEN=$(printf 'ZqvSynthetic%s' Trigger)
gl_fixture() {
    push_fixture
    BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
    (set -e
        printf '%s\n' '[extend]' 'useDefault = true' '[[rules]]' 'id = "test-marker"' \
            'description = "synthetic marker"' 'regex = "ZqvSynthetic[T]rigger"' > "$PU/.gitleaks.toml"
        git -C "$PU" add .gitleaks.toml
        git -C "$PU" commit -qm policy
        git -C "$PU" config skadia.guard.allowedEmail dev@example.com
        git -C "$PU" config skadia.guard.strict true
        seal_lists "$PU"
        printf '%s\n' "$1" > "$PU/sample.txt"
        git -C "$PU" add sample.txt
        mkdir "$PU/tools"
        ln -s "$GL_REAL" "$PU/tools/gitleaks"
    )
    [ "$?" = 0 ] || exit 2
    GL_HEAD=$(git -C "$PU" rev-parse HEAD) || exit 2
    GL_TREE=$(git -C "$PU" write-tree) || exit 2
}
gl_staged() { # status, diagnostic, label, optional environment
    local expected=$1 message=$2 label=$3
    shift 3
    run_in "$PU" env PATH="$PU/tools:$PATH" "$@" "$KIT/pre-commit"
    expect_status "$expected" "$label"
    if [ -n "$message" ]; then expect_out "$message" "$label"; fi
    if [ "$(env "$@" git -C "$PU" write-tree)" = "$GL_TREE" ] && [ "$(git -C "$PU" rev-parse HEAD)" = "$GL_HEAD" ]; then
        ok
    else bad "$label: index or HEAD changed"; fi
}
if [ -n "$GL_REAL" ]; then
    for mode in default absolute relative alternate replace; do
        for value in clean "$GL_TOKEN"; do
            gl_fixture "$value"
            gl_env=()
            case "$mode" in
                absolute) gl_env=(GIT_COMMON_DIR="$PU/.git") ;;
                relative) gl_env=(GIT_COMMON_DIR=.git) ;;
                alternate)
                    cp "$PU/.git/index" "$PU/.git/alternate" || exit 2
                    git -C "$PU" read-tree HEAD || exit 2
                    gl_env=(GIT_COMMON_DIR=.git GIT_INDEX_FILE=.git/alternate) ;;
                replace)
                    other=$(printf '[extend]\nuseDefault = true\n' | git -C "$PU" hash-object -w --stdin) || exit 2
                    git -C "$PU" replace "$(git -C "$PU" rev-parse :.gitleaks.toml)" "$other" || exit 2 ;;
            esac
            if [ "$value" = clean ]; then
                gl_staged 0 '' "pre-commit: $mode clean" "${gl_env[@]}"
            else
                gl_staged 1 'GITLEAKS: 1 finding(s)' "pre-commit: $mode marker" "${gl_env[@]}"
            fi
        done
    done
fi

# A failed membership query and a missing object are different from an
# absent path. Keep the checkout policy readable even when the pushed
# policy, unchanged from a published parent, is unavailable locally.
if [ -n "$GL_REAL" ]; then
    for policy in .gitleaks.toml .gitleaksignore; do
        for mode in control error; do
            gl_fixture "$GL_TOKEN"
            if [ "$policy" = .gitleaksignore ]; then
                printf 'sample.txt:test-marker:1\n' > "$PU/$policy" || exit 2
                git -C "$PU" add "$policy" || exit 2
                GL_TREE=$(git -C "$PU" write-tree) || exit 2
            fi
            if [ "$mode" = error ]; then
                cat > "$PU/tools/git" <<'EOF_GIT'
#!/bin/sh
case "$*" in
    "cat-file -t :$POLICY"|"ls-files --stage -- $POLICY")
        : > "$HIT"
        exit 128 ;;
esac
exec "$REAL_GIT" "$@"
EOF_GIT
                chmod +x "$PU/tools/git" || exit 2
                gl_staged 2 "cannot inspect the staged $policy" "pre-commit: failed query for $policy" \
                    POLICY="$policy" HIT="$PU/hit" REAL_GIT="$(type -P git)"
                if [ -f "$PU/hit" ]; then ok; else bad "missing query for $policy"; fi
            elif [ "$policy" = .gitleaksignore ]; then
                gl_staged 0 '' 'pre-commit: staged ignore applies'
            else
                gl_staged 1 'GITLEAKS: 1 finding(s)' 'pre-commit: staged policy applies'
            fi
        done
        for mode in present missing clean; do
            gl_fixture clean
            if [ "$policy" = .gitleaksignore ]; then
                printf '# synthetic\n' > "$PU/$policy" || exit 2
            else
                printf '\n# updated\n' >> "$PU/$policy" || exit 2
            fi
            git -C "$PU" add "$policy" || exit 2
            git -C "$PU" commit -qm policy -- "$policy" || exit 2
            BASE_ID=$(git -C "$PU" rev-parse HEAD) || exit 2
            git -C "$PU" push -q origin main || exit 2
            if [ "$mode" != clean ]; then
                printf '%s\n' "$GL_TOKEN" > "$PU/sample.txt" || exit 2
                git -C "$PU" add sample.txt || exit 2
            fi
            tree=$(git -C "$PU" write-tree) || exit 2
            tip=$(git -C "$PU" commit-tree "$tree" -p "$BASE_ID" -m sample) || exit 2
            git -C "$PU" update-ref HEAD "$GL_HEAD" "$BASE_ID" || exit 2
            if [ "$mode" = missing ]; then
                blob=$(git -C "$PU" rev-parse "$tip:$policy") || exit 2
                mv "$PU/.git/objects/${blob:0:2}/${blob:2}" "$PU/missing" || exit 2
            fi
            PATH="$PU/tools:$PATH" pp_run "$PU" "$URL_U" "$(pp_line "$PU" "$tip" refs/heads/topic)"
            label="pre-push: $mode $policy blob"
            case "$mode" in
                clean) expect_status 0 "$label" ;;
                present)
                    expect_status 1 "$label"
                    expect_out "[gitleaks:test-marker] commit $tip: SECRET (gitleaks test-marker): \"sample.txt\":1" "$label" ;;
                missing)
                    expect_status 2 "$label"
                    expect_out "cannot read $policy of a pushed tip" "$label" ;;
            esac
            push_received
        done
    done
fi

# Interrupt only the second write. A process-wide file size limit can
# stop the environment check before the hook even reads the refs.
for mode in clean blocked limited dropped; do
    push_fixture
    BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
    long_ref="refs/heads/$(printf '%0195d/' 1 2)$(printf '%0107d' 3)"
    git check-ref-format "$long_ref" || exit 2
    short_ref="refs/heads/$PW_A"
    if [ "$mode" = clean ]; then short_ref=refs/heads/topic; fi
    input=$(pp_line "$PU" HEAD "$long_ref"; pp_line "$PU" HEAD "$short_ref")
    OUT=$(cd "$PU" || exit 2
        if [ "$mode" = limited ]; then
            printf() {
                if [ "$1" = '%s\0\0\0%s\0' ] && [ "${2:-}" = "$SECOND_REF" ]; then
                    builtin printf '%s\0' "$2" || return 1
                    : > "$HIT"
                    return 1
                fi
                builtin printf "$@"
            }
            export -f printf
            export HIT="$PU/hit" SECOND_REF="$short_ref"
        elif [ "$mode" = dropped ]; then
            printf() {
                if [ "$1" = '%s\t%s\t%s\t%s\n' ] && [ "${2:-}" = 2 ]; then
                    : > "$HIT"
                    return 0
                fi
                builtin printf "$@"
            }
            export -f printf
            export HIT="$PU/hit"
        fi
        builtin printf '%s\n' "$input" | "$KIT/pre-push" origin "$URL_U" 2>&1)
    ST=$?
    label="pre-push: $mode second ref"
    case "$mode" in
        clean) expect_status 0 "$label"; expect_out "HEAD -> $short_ref: 0 new commit(s), 0 finding(s)" "$label" ;;
        blocked) expect_status 1 "$label"; expect_out "[private-word] ref $short_ref:" "$label" ;;
        limited)
            expect_status 2 "$label"
            expect_out "cannot record ref name $short_ref" "$label"
            if [ -f "$PU/hit" ]; then ok; else bad "ref name was not partially written"; fi ;;
        dropped)
            expect_status 2 "$label"
            expect_out "incomplete ref list" "$label"
            if [ -f "$PU/hit" ]; then ok; else bad "ref write was not interrupted"; fi ;;
    esac
    push_received
done

# A clean exit without the expected producer is inconclusive. Require
# a fresh, complete record, including the final newline, for each run.
for mode in complete unused truncated extra unsupported; do
    branch_fixture topic clean
    BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
    GL_HEAD=$(git -C "$PU" rev-parse HEAD) || exit 2
    printf 'staged\n' >> "$PU/src/topic.txt" || exit 2
    git -C "$PU" add src/topic.txt || exit 2
    GL_TREE=$(git -C "$PU" write-tree) || exit 2
    mkdir "$PU/tools" || exit 2
    cat > "$PU/tools/gitleaks" <<'GIT'
#!/bin/sh
[ "$1" = git ] || exit 0
case "$2" in --staged) producer=diff ;; *) producer=log ;; esac
echo "$producer" >> "$HIT" || exit 2
if [ "$MODE" = unsupported ]; then
    case " $* " in
        *" --ignore-gitleaks-allow "*) echo "unknown flag: --ignore-gitleaks-allow" >&2; exit 1 ;;
    esac
fi
[ "$MODE" != unused ] || exit 0
git "$producer" > /dev/null || exit 2
case "$MODE" in
    truncated) printf 'complete' > "$GL_STATUS" ;;
    extra) printf 'extra\n' >> "$GL_STATUS" ;;
esac
GIT
    chmod +x "$PU/tools/gitleaks" || exit 2
    label="scanner completion: $mode"
    expected=2
    message="gitleaks git diff did not complete"
    if [ "$mode" = complete ]; then expected=0; message=''; fi
    if [ "$mode" = unsupported ]; then message='Install gitleaks with --ignore-gitleaks-allow support'; fi
    gl_staged "$expected" "$message" "$label staged" MODE="$mode" HIT="$PU/hit"
    MODE="$mode" HIT="$PU/hit" PATH="$PU/tools:$PATH" pp_run "$PU" "$URL_U" "$BRANCH_IN"
    expect_status "$expected" "$label push"
    if [ "$mode" = unsupported ]; then
        expect_out "$message" "$label push"
    elif [ "$expected" = 2 ]; then
        expect_out "gitleaks git log did not complete" "$label"
    else
        expect_out "refs/heads/topic: 1 new commit(s), 0 finding(s)" "$label"
    fi
    if [ "$(cat "$PU/hit")" = $'diff\nlog' ]; then ok; else bad "$label: scanner calls"; fi
    push_received
done

# Scanner patch sources. Verify the commit and the per-ref count, since
# presentation settings can separate a finding from its commit.
gl_patches() { # setting, content
    local mode=$1 value=$2 label="scanner: $1" tip expected message suffix=''
    local GIT_CONFIG_PARAMETERS
    if [ "$mode" = inline ]; then suffix=$(printf ' # gitleaks:%s' allow); fi
    gl_fixture "$value$suffix"
    tip=$(git -C "$PU" commit-tree "$GL_TREE" -p HEAD -m sample) || exit 2
    case "$mode" in
        threshold) git -C "$PU" config core.bigFileThreshold 1 || exit 2 ;;
        command) export GIT_CONFIG_PARAMETERS="'core.bigFileThreshold=1'" ;;
        color) git -C "$PU" config color.ui always || exit 2 ;;
        pretty) git -C "$PU" config format.pretty oneline || exit 2 ;;
        order)
            printf 'sample.txt\n' > "$PU/order" || exit 2
            git -C "$PU" config diff.orderFile order || exit 2 ;;
        convert)
            printf 'sample.txt diff=summary\n' > "$PU/.git/info/attributes" || exit 2
            git -C "$PU" config diff.summary.textconv 'echo summary' || exit 2 ;;
        failure|partial)
            cat > "$PU/tools/git" <<'GIT'
#!/bin/sh
case "$PWD" in
    */src|*/gl.src)
        case " $* " in
            *" diff "*|*" log "*)
                echo "$*" >> "$HIT"
                if [ "$FAULT" = partial ]; then "$REAL_GIT" "$@"; fi
                exit 128 ;;
        esac ;;
esac
exec "$REAL_GIT" "$@"
GIT
            chmod +x "$PU/tools/git" || exit 2 ;;
    esac
    expected=0
    message=''
    if [ "$mode" = failure ] || [ "$mode" = partial ]; then
        expected=2
        message='gitleaks git diff did not complete'
    elif [ "$value" = "$GL_TOKEN" ]; then
        expected=1
        message='GITLEAKS: 1 finding(s)'
    fi
    gl_staged "$expected" "$message" "$label staged" FAULT="$mode" HIT="$PU/hit" REAL_GIT="$(type -P git)"
    FAULT="$mode" HIT="$PU/hit" REAL_GIT="$(type -P git)" PATH="$PU/tools:$PATH" \
        pp_run "$PU" "$URL_U" "$(pp_line "$PU" "$tip" refs/heads/topic)"
    expect_status "$expected" "$label push"
    case "$expected" in
        0) expect_out "refs/heads/topic: 2 new commit(s), 0 finding(s)" "$label" ;;
        1)
            expect_out "[gitleaks:test-marker] commit $tip: SECRET (gitleaks test-marker): \"sample.txt\":1" "$label"
            expect_out "refs/heads/topic: 2 new commit(s), 1 finding(s)" "$label" ;;
        2)
            expect_out 'gitleaks git log did not complete' "$label"
            if grep -q ' diff ' "$PU/hit" && grep -q ' log ' "$PU/hit"; then ok; else bad "$label: missing child"; fi ;;
    esac
    push_received
}
if [ -n "$GL_REAL" ]; then
    for setting in default inline threshold command color pretty order convert failure partial; do
        gl_patches "$setting" "$GL_TOKEN"
        gl_patches "$setting" clean
    done
fi

# Exercise both hook entry points with the same staged tree.
if [ -n "$GL_REAL" ]; then
    for value in clean "$GL_TOKEN"; do
        gl_fixture "$value"
        run_in "$PU" env PATH="$PU/tools:$PATH" git -c core.hooksPath="$KIT" commit -qm sample
        if [ "$value" = clean ]; then
            expect_status 0 "scanner: clean commit"
            tip=$(git -C "$PU" rev-parse HEAD) || exit 2
            [ "$tip" != "$GL_HEAD" ] && [ "$(git -C "$PU" rev-parse 'HEAD^{tree}')" = "$GL_TREE" ] || exit 2
        else
            expect_status 1 "scanner: marker commit"
            expect_out "GITLEAKS: 1 finding(s)" "scanner: marker commit"
            [ "$(git -C "$PU" rev-parse HEAD)" = "$GL_HEAD" ] && [ "$(git -C "$PU" write-tree)" = "$GL_TREE" ] || exit 2
            tip=$(git -C "$PU" commit-tree "$GL_TREE" -p HEAD -m sample) || exit 2
        fi
        run_in "$PU" env PATH="$PU/tools:$PATH" git -c core.hooksPath="$KIT" push origin "$tip:refs/heads/topic"
        if [ "$value" = clean ]; then
            expect_status 0 "scanner: clean push"
            push_received "$tip" refs/heads/topic
        else
            expect_status 1 "scanner: marker push"
            expect_out "[gitleaks:test-marker] commit $tip: SECRET (gitleaks test-marker): \"sample.txt\":1" "scanner: marker push"
            push_received
        fi
    done
fi

# A scanner report must attribute every finding to a new commit.
for reported in empty published; do
    push_fixture
    (set -e
        pp_commit "$PU" sample.txt clean "feat: sample"
    )
    [ "$?" = 0 ] || exit 2
    BRANCH_IN=$(pp_line "$PU" HEAD refs/heads/topic)
    BASE_ID=$(git -C "$PU" rev-parse HEAD^) || exit 2
    mkdir "$PU/tools" || exit 2
    cat > "$PU/tools/gitleaks" <<'GIT'
#!/bin/sh
[ "$1" = git ] || exit 0
git log -1 HEAD > /dev/null || exit 2
while [ "$#" -gt 0 ]; do
    if [ "$1" = --report-path ]; then
        printf 'test-marker\t%s\t"sample.txt"\t1\n' "$REPORTED" > "$2"
        exit 99
    fi
    shift
done
exit 2
GIT
    chmod +x "$PU/tools/gitleaks" || exit 2
    report_id=""
    if [ "$reported" = published ]; then report_id="$BASE_ID"; fi
    REPORTED="$report_id" PATH="$PU/tools:$PATH" pp_run "$PU" "$URL_U" "$BRANCH_IN"
    expect_status 2 "pre-push: $reported scanner commit"
    expect_out "invalid gitleaks finding or commit outside the push" "pre-push: $reported scanner commit"
    push_received
done

# A truncated policy list must never turn a multi-policy push into a
# single-policy scan. Give both tips new history and different rules.
for mode in clean blocked truncated; do
    push_fixture
    BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
    pp_commit "$PU" .gitleaks.toml "# first" "chore: policy" || exit 2
    a=$(git -C "$PU" rev-parse HEAD) || exit 2
    value=clean
    if [ "$mode" = blocked ]; then value="$PT_A"; fi
    pp_commit "$PU" .gitleaks.toml "# second" "chore: $value" || exit 2
    b=$(git -C "$PU" rev-parse HEAD) || exit 2
    input=$(pp_line "$PU" "$a" refs/heads/a; pp_line "$PU" "$b" refs/heads/b)
    label="pre-push: $mode policy list"
    if [ "$mode" = truncated ]; then
        mkdir "$PU/tools" || exit 2
        cat > "$PU/tools/awk" <<'AWK'
#!/bin/sh
for last do :; done
case "$last" in
    */refs.ok)
        if [ -n "${GLREF:-}" ]; then
            "$REAL_AWK" "$@" > "$HIT" || exit 2
            exec head -n 1 "$HIT"
        fi ;;
esac
exec "$REAL_AWK" "$@"
AWK
        chmod +x "$PU/tools/awk" || exit 2
        REAL_AWK="$(type -P awk)" HIT="$PU/hit" PATH="$PU/tools:$PATH" pp_run "$PU" "$URL_U" "$input"
        if [ "$(wc -l < "$PU/hit")" -eq 2 ]; then ok; else bad "$label: expected two groups"; fi
        expect_status 2 "$label"
        expect_out "incomplete gitleaks groups" "$label"
    else
        PATH="$TMP/glstub:$PATH" GL_STUB_CFG="$PU/configs" pp_run "$PU" "$URL_U" "$input"
        if [ "$mode" = clean ]; then
            expect_status 0 "$label"
            expect_out "refs/heads/b: 2 new commit(s), 0 finding(s)" "$label"
        else
            expect_status 1 "$label"
            expect_count 1 "^  \[private-term\] commit $b \(message\):" "$label generic"
            expect_out "refs/heads/b: 2 new commit(s), 1 finding(s)" "$label"
        fi
        expect_out "refs/heads/a: 1 new commit(s), 0 finding(s)" "$label"
        OUT=$(cat "$PU/configs") || exit 2
        expect_count 2 '^== run dir ' "$label message groups"
        expect_count 2 '^# first$' "$label first policy for both scans"
        expect_count 2 '^# second$' "$label second policy for both scans"
    fi
    push_received
done

# A tag may be the only new object. Keep a different policy at HEAD
# and make sure the peeled commit supplies both policy files.
if [ -n "$GL_REAL" ]; then
    for mode in clean marker missing-config missing-ignore; do
        gl_fixture clean
        printf '# tag policy\n' > "$PU/.gitleaksignore" || exit 2
        git -C "$PU" add .gitleaksignore || exit 2
        git -C "$PU" commit -qm policy -- .gitleaksignore || exit 2
        BASE_ID=$(git -C "$PU" rev-parse HEAD) || exit 2
        git -C "$PU" push -q origin main || exit 2
        value=$GL_TOKEN
        if [ "$mode" = clean ]; then value=clean; fi
        git -C "$PU" tag -a -m "notes $value" trial || exit 2
        obj=$(git -C "$PU" rev-parse trial) || exit 2
        printf '[extend]\nuseDefault = true\n' > "$PU/.gitleaks.toml" || exit 2
        printf '# checkout\n' > "$PU/.gitleaksignore" || exit 2
        git -C "$PU" commit -qm other -- .gitleaks.toml .gitleaksignore || exit 2
        if [[ "$mode" = missing-* ]]; then
            policy=.gitleaks.toml
            if [ "$mode" = missing-ignore ]; then policy=.gitleaksignore; fi
            blob=$(git -C "$PU" rev-parse "$BASE_ID:$policy") || exit 2
            mv "$PU/.git/objects/${blob:0:2}/${blob:2}" "$PU/missing" || exit 2
        fi
        label="pre-push: published commit tag $mode"
        PATH="$PU/tools:$PATH" pp_run "$PU" "$URL_U" "$(pp_line "$PU" refs/tags/trial refs/tags/trial)"
        case "$mode" in
            clean) expect_status 0 "$label"; expect_out "refs/tags/trial: 0 new commit(s), 0 finding(s)" "$label" ;;
            marker)
                expect_status 1 "$label"
                expect_out "[gitleaks:test-marker] tag $obj (message):" "$label"
                expect_out "refs/tags/trial: 0 new commit(s), 1 finding(s)" "$label" ;;
            missing-*) expect_status 2 "$label"; expect_out "cannot read $policy" "$label" ;;
        esac
        push_received
    done

    # A shared commit contributes three separate kinds of text. One
    # tip also brings a private term and the other a marker of its own.
    for mode in distinct ignore; do
        gl_fixture "$GL_TOKEN"
        BASE_ID=$GL_HEAD
        git -C "$PU" push -q origin main || exit 2
        git -C "$PU" tag -a -m "notes $GL_TOKEN" trial || exit 2
        tag_id=$(git -C "$PU" rev-parse trial) || exit 2
        RO_MAIN=$GL_HEAD
        RO_TREE=$GL_TREE
        shared=$(ro_commit "mergetag object $RO_MAIN\n type commit\n tag trial\n tagger $RO_ID\n \n $GL_TOKEN\ngpgsig -----BEGIN PGP SIGNATURE-----\n Comment: $GL_TOKEN\n \n $RO_B64\n -----END PGP SIGNATURE-----\n" "feat: $GL_TOKEN") || exit 2
        a=$(git -C "$PU" commit-tree "$GL_TREE" -p "$shared" -m "feat: $PT_A") || exit 2
        if [ "$mode" = distinct ]; then
            printf '[extend]\nuseDefault = true\n' > "$PU/.gitleaks.toml" || exit 2
            git -C "$PU" add .gitleaks.toml || exit 2
        else
            printf '%s:sample.txt:test-marker:1\n' "$shared" > "$PU/.gitleaksignore" || exit 2
            git -C "$PU" add .gitleaksignore || exit 2
        fi
        other_tree=$(git -C "$PU" write-tree) || exit 2
        b=$(git -C "$PU" commit-tree "$other_tree" -p "$shared" -m "feat: $GL_TOKEN") || exit 2
        git -C "$PU" update-ref HEAD "$b" "$GL_HEAD" || exit 2
        # Observe the files supplied to the real scanner. Its directory
        # fingerprints contain the absolute temporary path.
        mkdir "$PU/observe" || exit 2
        cat > "$PU/observe/gitleaks" <<'GIT'
#!/bin/sh
if [ "$1" = dir ]; then
    prev=
    for arg in "$@"; do
        if [ "$prev" = --gitleaks-ignore-path ]; then
            if [ -f "$arg/.gitleaksignore" ]; then cat "$arg/.gitleaksignore"; else echo absent; fi
        fi
        prev=$arg
    done >> "$TRACE"
fi
exec "$SCANNER" "$@"
GIT
        chmod +x "$PU/observe/gitleaks" || exit 2
        input=$(pp_line "$PU" "$b" refs/heads/b; pp_line "$PU" "$a" refs/heads/a; pp_line "$PU" "$a" refs/heads/c
            pp_line "$PU" refs/tags/trial refs/tags/trial)
        label="pre-push: $mode policies"
        TRACE="$PU/trace" SCANNER="$GL_REAL" PATH="$PU/observe:$PATH" pp_run "$PU" "$URL_U" "$input"
        expect_status 1 "$label"
        for part in message mergetag "signature header"; do
            expect_count 1 "^  \[gitleaks:test-marker\] commit $shared \($part\):" "$label $part"
        done
        expect_count 1 "^  \[private-term\] commit $a \(message\):" "$label generic"
        expect_count 1 "^  \[gitleaks:test-marker\] commit $shared: .*sample.txt" "$label patch"
        expect_out "[gitleaks:test-marker] tag $tag_id (message):" "$label tag"
        expect_out "refs/tags/trial: 0 new commit(s), 1 finding(s)" "$label tag count"
        for ref in a c; do
            expect_out "refs/heads/$ref: 2 new commit(s), 5 finding(s)" "$label $ref"
        done
        if [ "$mode" = distinct ]; then
            expect_no_out "[gitleaks:test-marker] commit $b" "$label other tip"
            expect_out "refs/heads/b: 2 new commit(s), 0 finding(s)" "$label b"
        else
            expect_out "[gitleaks:test-marker] commit $b (message):" "$label other tip"
            expect_out "refs/heads/b: 2 new commit(s), 4 finding(s)" "$label b"
            OUT=$(cat "$PU/trace") || exit 2
            expect_count 2 '^absent$' "$label no ignore file"
            expect_count 2 "^$shared:sample.txt:test-marker:1$" "$label other ignore file"
        fi
        push_received
    done
fi

# A single word can look like encoded data. Tags, including those stored
# inside commits, must retain their entire message for inspection.
for kind in tag merged; do
    for value in "$RO_B64" "$PW_A"; do
        raw_fixture
        BASE_ID=$RO_MAIN
        if [ "$kind" = tag ]; then
            obj=$(ro_tag '' "$(printf 'notes\n-----BEGIN SSH SIGNATURE-----\n%s\n-----END SSH SIGNATURE-----' "$value")") || exit 2
            target=refs/tags/trial
            where="tag $obj (message)"
        else
            obj=$(ro_commit "mergetag object $RO_MAIN\n type commit\n tag trial\n tagger $RO_ID\n \n notes\n -----BEGIN SSH SIGNATURE-----\n $value\n -----END SSH SIGNATURE-----\n" 'feat: merge') || exit 2
            target=refs/heads/trial
            where="commit $obj (mergetag)"
        fi
        run_in "$PU" git -c core.hooksPath="$KIT" push origin "$obj:$target"
        if [ "$value" = "$PW_A" ]; then
            expect_status 1 "pre-push: $kind word between markers"
            expect_out "[private-word] $where:" "pre-push: $kind word attributed"
            push_received
        else
            expect_status 0 "pre-push: $kind clean armor"
            push_received "$obj" "$target"
        fi
    done
done

# Free-form armor comments need the message rules and the secret scan.
if [ -n "$GL_REAL" ]; then
    for kind in tag commit; do
        for value in clean "$GL_TOKEN" "$WF_WORD"; do
            gl_fixture clean
            RO_MAIN=$GL_HEAD
            RO_TREE=$GL_TREE
            if [ "$kind" = tag ]; then
                obj=$(ro_tag '' "$(printf 'notes\n-----BEGIN PGP SIGNATURE-----\nComment: %s\n\n%s\n-----END PGP SIGNATURE-----' "$value" "$RO_B64")") || exit 2
                target=refs/tags/trial
                where="tag $obj (message)"
            else
                obj=$(ro_commit "gpgsig -----BEGIN PGP SIGNATURE-----\n Comment: $value\n \n $RO_B64\n -----END PGP SIGNATURE-----\n" 'feat: signed') || exit 2
                target=refs/heads/trial
                where="commit $obj (signature header)"
            fi
            run_in "$PU" env PATH="$PU/tools:$PATH" git -c core.hooksPath="$KIT" push origin "$obj:$target"
            if [ "$value" = clean ]; then
                expect_status 0 "pre-push: clean $kind comment"
                push_received "$obj" "$target"
            else
                rule=workflow-wording
                if [ "$value" = "$GL_TOKEN" ]; then rule=gitleaks:test-marker; fi
                expect_status 1 "pre-push: $kind comment $rule"
                expect_out "[$rule] $where:" "pre-push: $kind comment attributed"
                push_received
            fi
        done
    done
fi
raw_fixture
BASE_ID=$RO_MAIN
RO=$(ro_tag '' "$(printf '%s\n-----BEGIN SSH SIGNATURE-----\n%s\n-----END SSH SIGNATURE-----\n%s' "${PT_A% *}" "$RO_B64" "${PT_A#* }")") || exit 2
ro_push 1 "pre-push: a private term split by armor stays blocked" refs/tags/trial "$RO"
expect_out "[private-term] tag $RO (message):" "pre-push: split term attributed"
push_received

# A comparison fetch must not move the expected value of a later lease,
# even if the destination path doubles as a configured remote name.
for mode in path named; do
    for value in clean "$PT_A"; do
        branch_fixture topic "$value"
        old=$(git -C "$PU" rev-parse main) || exit 2
        tip=$(git -C "$PU" rev-parse topic) || exit 2
        git clone -q "$URL_U" "$PU.peer" || exit 2
        (set -e
            pp_commit "$PU.peer" next.txt next "feat: next"
            git -C "$PU.peer" push -q origin main
            ln -s "$URL_U" "$PU/dest"
            git -C "$PU" config fetch.prune true
            git -C "$PU" config fetch.pruneTags true
            git -C "$PU" tag local-only "$old"
            git -C "$PU" update-ref refs/remotes/dest/main "$old"
            git -C "$PU" update-ref refs/remotes/dest/stale "$old"
            if [ "$mode" = named ]; then git -C "$PU" remote add dest dest; fi
            git -C "$PU" for-each-ref > "$PU/before"
        )
        [ "$?" = 0 ] || exit 2
        BASE_ID=$(git -C "$PU.peer" rev-parse main) || exit 2
        if git -C "$PU" cat-file -e "$BASE_ID^{commit}" 2>/dev/null; then exit 2; fi
        pp_run "$PU" dest "$BRANCH_IN" dest
        label="pre-push: $mode comparison fetch"
        if [ "$value" = clean ]; then
            expect_status 0 "$label clean"
            expect_out "refs/heads/topic -> refs/heads/topic: 1 new commit(s), 0 finding(s)" "$label clean"
        else
            expect_status 1 "$label blocked"
            expect_out "[private-term] commit $tip:" "$label blocked"
        fi
        git -C "$PU" for-each-ref > "$PU/after" || exit 2
        if cmp -s "$PU/before" "$PU/after"; then ok; else bad "$label changed refs"; fi
        if [ -e "$PU/.git/FETCH_HEAD" ]; then bad "$label wrote FETCH_HEAD"; else ok; fi
        if git -C "$PU" cat-file -e "$BASE_ID^{commit}"; then ok; else bad "$label missing tip"; fi
        push_received
    done
done

# A depth-one clone sees the advertised tip as a root, even when its
# actual parent is forbidden. Require full ancestry before walking it.
for depth in full shallow; do
    for history in clean forbidden; do
        push_fixture
        root=$(git -C "$PU" rev-parse main) || exit 2
        (set -e
            pp_commit "$PU" next.txt next "feat: next"
            git -C "$PU" push -q origin main
        )
        [ "$?" = 0 ] || exit 2
        BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
        if [ "$depth" = shallow ]; then
            PU="$PU.clone"
            git clone -q --depth=1 "file://$URL_U" "$PU" || exit 2
            [ "$(git -C "$PU" rev-parse --is-shallow-repository)" = true ] || exit 2
        fi
        if [ "$history" = forbidden ]; then
            git -C "$PU" config skadia.guard.forbiddenCommit "$root" || exit 2
        fi
        pp_commit "$PU" child.txt clean "feat: child" || exit 2
        tip=$(git -C "$PU" rev-parse HEAD) || exit 2
        run_in "$PU" git -c core.hooksPath="$KIT" push origin HEAD:refs/heads/topic
        label="pre-push: $depth history, $history parent"
        if [ "$depth" = shallow ]; then
            expect_status 1 "$label"
            expect_out "pre-push: shallow repository" "$label"
            expect_out "git fetch --unshallow" "$label"
            push_received
        elif [ "$history" = forbidden ]; then
            expect_status 1 "$label"
            expect_out "[forbidden-commit] commit $root:" "$label"
            push_received
        else
            expect_status 0 "$label"
            push_received "$tip" refs/heads/topic
        fi
    done
done
for when in before after; do
    branch_fixture topic clean
    BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
    pw_run "$PU" "$URL_U" "$BRANCH_IN" git "rev-parse --is-shallow-repository" 128 "$when"
    pw_hit "pre-push: shallow check $when output"
    expect_status 2 "pre-push: failed shallow check"
    expect_out "cannot determine whether the repository is shallow" "pre-push: failed shallow check"
    push_received
done

# Command substitution would trim both the output delimiter and the last
# byte of a destination ending in LF. Only the second receiver has topic.
for mode in direct clean collision lf tab; do
    value=$PT_A
    if [ "$mode" = clean ]; then value=clean; fi
    branch_fixture topic "$value"
    BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
    tip=$(git -C "$PU" rev-parse topic) || exit 2
    dest=dest
    case "$mode" in
        lf) dest+=$'\n' ;;
        tab) dest+=$'\t' ;;
        collision)
            git clone -q --bare "$PU" "$PU.other" || exit 2
            [ "$(git --git-dir="$PU.other" rev-parse topic)" = "$tip" ] || exit 2
            ln -s "$PU.other" "$PU/"$'dest\n' || exit 2
            git -C "$PU" config remote.dest.url $'dest\n' || exit 2 ;;
    esac
    ln -s "$URL_U" "$PU/$dest" || exit 2
    git -C "$PU" remote set-url origin "$dest" || exit 2
    run_in "$PU" git -c core.hooksPath="$KIT" push origin topic
    label="pre-push: destination $mode"
    case "$mode" in
        clean) expect_status 0 "$label"; push_received "$tip" refs/heads/topic ;;
        direct)
            expect_status 1 "$label"
            expect_out "[private-term] commit $tip:" "$label"
            push_received ;;
        collision)
            expect_status 1 "$label"
            expect_out "the destination cannot be checked" "$label"
            push_received ;;
        *)
            expect_status 1 "$label"
            expect_out "remote URL contains a control character" "$label"
            push_received ;;
    esac
done
branch_fixture topic clean
BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
pw_run "$PU" "$URL_U" "$BRANCH_IN" git "ls-remote --get-url -- $URL_U" 128 after
pw_hit "pre-push: failed URL resolution after output"
expect_status 2 "pre-push: failed URL resolution after output"
expect_out "cannot resolve the remote URL" "pre-push: failed URL resolution after output"
push_received

# A named receive service can send writes to a different repository
# even when the advertised URL is unchanged.
for mode in direct clean configured command hidden; do
    value=$PT_A
    if [ "$mode" = clean ]; then value=clean; fi
    branch_fixture topic "$value"
    BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
    tip=$(git -C "$PU" rev-parse topic) || exit 2
    route="$PU/route"
    printf '#!/bin/sh\nexec git-receive-pack "%s"\n' "$URL_U" > "$route" || exit 2
    chmod +x "$route" || exit 2
    opts=()
    case "$mode" in
        direct|clean) git -C "$PU" config remote.other.receivepack "$route" || exit 2 ;;
        *)
            git clone -q --bare "$PU" "$PU.read" || exit 2
            [ "$(git --git-dir="$PU.read" rev-parse topic)" = "$tip" ] || exit 2
            git -C "$PU" remote set-url origin "$PU.read" || exit 2
            if [ "$mode" = command ]; then
                opts=(-c "remote.origin.receivepack=$route")
            else
                git -C "$PU" config remote.origin.receivepack "$route" || exit 2
            fi ;;
    esac
    if [ "$mode" = hidden ]; then
        GIT_CONFIG=/dev/null run_in "$PU" git -c core.hooksPath="$KIT" push origin topic
    else
        run_in "$PU" git "${opts[@]}" -c core.hooksPath="$KIT" push origin topic
    fi
    label="pre-push: receive service $mode"
    case "$mode" in
        clean) expect_status 0 "$label"; push_received "$tip" refs/heads/topic ;;
        direct)
            expect_status 1 "$label"
            expect_out "[private-term] commit $tip:" "$label"
            push_received ;;
        *)
            expect_status 1 "$label"
            expect_out "remote.origin.receivepack is set" "$label"
            push_received ;;
    esac
done
branch_fixture topic clean
BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
git -C "$PU" config remote.origin.receivepack "" || exit 2
pp_run "$PU" "$URL_U" "$BRANCH_IN"
expect_status 2 "pre-push: empty receive service"
expect_out "remote.origin.receivepack is set" "pre-push: empty receive service"
push_received
pw_run "$PU" "$URL_U" "$BRANCH_IN" git "config --get-all remote.origin.receivepack" 128 after
pw_hit "pre-push: failed receive service query"
expect_status 2 "pre-push: failed receive service query"
expect_out "cannot read remote.origin.receivepack" "pre-push: failed receive service query"
push_received

# An editor can leave a comment that whitespace cleanup stores verbatim.
# Exercise the early hook and verify the actual object after each write.
for form in original rebased; do
    for value in clean "$PT_A"; do
        push_fixture
        BASE_ID=$(git -C "$PU" rev-parse main) || exit 2
        mkdir "$PU/hooks" || exit 2
        cat > "$PU/hooks/commit-msg" <<'HOOK' || exit 2
#!/bin/sh
cp "$1" hook-input || exit 2
exec "$MSG_HOOK" "$1"
HOOK
        chmod +x "$PU/hooks/commit-msg" || exit 2
        printf 'feat: notes\n\n# about %s\n' "$value" > "$PU/message" || exit 2
        printf 'notes\n' > "$PU/notes.txt" || exit 2
        git -C "$PU" add notes.txt || exit 2
        label="pre-push: $form stored comment"
        run_in "$PU" env MSG_HOOK="$KIT/commit-msg" GIT_EDITOR='cp message' \
            git -c core.hooksPath="$PU/hooks" -c commit.cleanup=whitespace commit -q
        expect_status 0 "$label accepted by commit-msg"
        cmp -s "$PU/message" "$PU/hook-input" || exit 2
        original=$(git -C "$PU" rev-parse HEAD) || exit 2
        if [ "$form" = rebased ]; then
            onto=$(git -C "$PU" commit-tree "$BASE_ID^{tree}" -p "$BASE_ID" -m 'feat: base') || exit 2
            git -C "$PU" rebase -q "$onto" || exit 2
            [ "$(git -C "$PU" rev-parse HEAD^)" = "$onto" ] || exit 2
            [ "$(git -C "$PU" rev-parse HEAD)" != "$original" ] || exit 2
        fi
        tip=$(git -C "$PU" rev-parse HEAD) || exit 2
        git -C "$PU" cat-file commit "$tip" | sed '1,/^$/d' > "$PU/stored" || exit 2
        cmp -s "$PU/message" "$PU/stored" || exit 2
        run_in "$PU" git -c core.hooksPath="$KIT" push origin HEAD:refs/heads/topic
        if [ "$value" = clean ]; then
            expect_status 0 "$label clean"
            push_received "$tip" refs/heads/topic
        else
            expect_status 1 "$label private"
            expect_out "[private-term] commit $tip (message): private term" "$label attributed"
            push_received
        fi
    done
done
