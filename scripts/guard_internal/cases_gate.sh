# shellcheck shell=bash disable=SC2034
#
# Further cases for the text gate in front of the hosting platform's client.
# Sourced by test.sh: uses its helpers, counters and temporary directory,
# and is not meant to run on its own. Strings that the kit's own rules look
# for are assembled at run time. OUT and ST are read by the helpers of
# test.sh, and some values only by later sections, hence SC2034 is off.

# --- supported reads keep their arguments and standard input -------------------
gate_read() {
    gg "$GR" "$TMP/in.empty" "$@"
    passes "read: $*"
    same_args "read: $*" "$@"
    same_stdin "read: $*" "$TMP/in.empty"
    if [ "$(cat "$FAKE_GH_LOG.prompt")" = unset ]; then ok; else bad "read: $* was checked as a write"; fi
}
gate_read pr view 1
gate_read pr checks 1
gate_read issue view 1
gate_read issue list
gate_read pr list
gate_read run view 1
gate_read run list
gate_read label list
gate_read pr diff 1
gate_read release list
gate_read auth status
gate_read run watch 1
for path in "" /actions/jobs/1 /actions/runs/1 /branches/main/protection /rulesets /commits/main/check-runs /issues /contents; do
    gate_read api "repos/$GH_SLUG$path"
done
gate_read api --method GET -H 'Accept: application/json' "repos/{owner}/{repo}/issues?state=open" --paginate --jq '.[].number'
gate_read api -X GET --method=get "repos/$GH_SLUG/issues"
gate_read api -XGET "repos/$GH_SLUG/actions/runs/1/jobs"
gate_read api "repos/$GH_SLUG/contents/src/zz.txt"

# --- forms refused before even the environment check ---------------------------
# Use a kit with a recording engine. An unrelated scan failure must never
# satisfy a refusal assertion.
DENY_KIT="$TMP/deny-kit"
mkdir "$DENY_KIT"
cp -p "$KIT/gh-guard" "$DENY_KIT/"
printf '%s\n' '#!/bin/sh' 'touch "$FAKE_GH_LOG.engine"' 'exit 2' > "$DENY_KIT/guard-scan"
chmod +x "$DENY_KIT/guard-scan"
DENY_REPO="$TMP/deny-repo"
new_repo "$DENY_REPO"
git -C "$DENY_REPO" remote add origin "git@example.invalid:$GH_SLUG.git"
gh_resolver "$DENY_REPO" "$DENY_KIT"
printf '%s\t%s\n' "$GH_SLUG" "$DENY_REPO" > "$TMP/deny-registry"
gate_deny() { # <reason> <command...>
    local reason="$1" desc
    shift
    desc="refuse: $1 $2 ($reason)"
    rm -f "$FAKE_GH_LOG.args" "$FAKE_GH_LOG.engine"
    OUT="$(cd "$DENY_REPO" && timeout 15 "$DENY_KIT/gh-guard" --real-gh "$FAKE_GH" --registry "$TMP/deny-registry" \
        --kit-of "$DENY_REPO/.git" -- "$@" < "$DENY_INPUT" 2>&1)"
    ST=$?
    refuses "$desc"
    expect_out "$reason" "$desc"
    if [ ! -e "$FAKE_GH_LOG.engine" ]; then ok; else bad "$desc reached the engine"; fi
    pp_tmp_empty "$DENY_REPO" "$desc"
}
DENY_INPUT="$TMP/in.none"
printf '%s\n' 'PART=ztarn' 'FULL=$'"{PART}fell" 'OTHER="ztarn\fell"' > "$TMP/gate-vars"
printf '%s=plain\n' "$PW_A" > "$TMP/gate-secrets"
for kind in secret variable; do
    case "$kind" in secret) DENY_INPUT="$TMP/gate-secrets" ;; variable) DENY_INPUT="$TMP/gate-vars" ;; esac
    gate_deny "'$kind set' is not supported" "$kind" set -f "$DENY_INPUT"
    gate_deny "'$kind set' is not supported" "$kind" set --env-file=-
    gate_deny "'$kind set' is not supported" "$kind" set ZZ_NAME
    gate_deny "'$kind set' is not supported" "$kind" set "$PW_A" --body plain
    gate_deny "'$kind set' is not supported" "$kind" set ZZ_NAME -b"$PT_A"
done
DENY_INPUT="$TMP/in.none"
gate_deny "'gist create' is not supported" gist create --public zz.txt
gate_deny "'repo edit' is not supported" repo edit --visibility public
gate_deny "'repo create' is not supported" repo create zz --public
GH_REPO=zz-other/demo gate_deny "'repo edit' is not supported" repo edit --visibility public
GH_REPO=zz-other/demo gate_deny "'repo edit' is not supported" repo edit -d "$PT_A"
GH_REPO=zz-other/demo gate_deny "'repo create' is not supported" repo create zz-new --public --source=. --push
gate_deny "option -q of 'issue close'" issue close 1 -qXF../body-term.md
gate_deny "'pr review' is not supported" pr review 1 -a
gate_deny "workflow inputs are not supported" workflow run zz.yml -f zz=plain
gate_deny "workflow inputs are not supported" workflow run zz.yml -F zz=plain
gate_deny "workflow inputs are not supported" workflow run zz.yml --raw-field=zz=plain
gate_deny "workflow inputs are not supported" workflow run zz.yml --field=zz=plain
gate_deny "workflow inputs are not supported" workflow run zz.yml -rmain -fzz=plain
gate_deny "workflow inputs are not supported" workflow run zz.yml -Fzz=plain
gate_deny "workflow inputs are not supported" workflow run zz.yml --json=false
gate_deny "without exactly one workflow" workflow run
gate_deny "without exactly one workflow" workflow run -r main
gate_deny "without exactly one workflow" workflow run zz.yml zz-other.yml
gate_deny "by its file name or ID" workflow run "Zz Checks"
gate_deny "by its file name or ID" workflow run ../zz.yml
gate_deny "by its file name or ID" workflow run 012
gate_deny "--ref takes a branch or tag name" workflow run zz.yml --ref "zz..topic"
gate_deny "--ref takes a branch or tag name" workflow run zz.yml -r=-zz
gate_deny "option --zz of 'workflow run'" workflow run zz.yml --zz
gate_deny "literal repository" workflow run zz.yml -R "zz-owner/%7Az-gated"
gate_deny "'workflow enable' is not supported" workflow enable zz.yml
gate_deny "'workflow disable' is not supported" workflow disable zz.yml
gate_deny "'extension exec' is not supported" extension exec zz-test
gate_deny "'alias set' is not supported" alias set zz 'issue create'
gate_deny "'label create' is not supported" label create zz-label -d"$PW_A"
gate_deny "'project item-create' is not supported" project item-create 1 --owner zz-owner --title x --body="$PW_A"
gate_deny "--reason takes only" issue close 1 --reason "$PW_A"
gate_deny "--reason takes only" issue close 1 -r wontfix -c plain
gate_deny "--reason takes only" issue close 1 -r completed --reason=
gate_deny "--duplicate-of takes" issue close 1 --duplicate-of "$PT_A"
gate_deny "--duplicate-of takes" issue close 1 --duplicate-of=0
gate_deny "--duplicate-of takes" issue close 1 --duplicate-of "https://example.invalid/zz-owner/zz-repo/pull/3"
gate_deny "--duplicate-of takes" issue close 1 --duplicate-of "https://example.invalid/zz-owner/../issues/3"
for url in "http://example.invalid/$GH_SLUG/issues/3" "https://example.invalid./$GH_SLUG/issues/3" \
    "https://example.invalid/.../zz-gated/issues/3" "https://example.invalid/zz-owner/./issues/3" \
    "https://example.invalid/zz-owner/.../issues/3" "https://example.invalid/$GH_SLUG/issues/3/"; do
    gate_deny "--duplicate-of takes" issue close 1 --duplicate-of="$url"
done
gate_deny "--web hands" issue close 1 --web -c plain
gate_deny "--editor writes" issue reopen 1 --editor
gate_deny "option --title of 'issue reopen'" issue reopen 1 --title plain
gate_deny "without an option to change" issue edit 1 2 -R "$GH_SLUG"
gate_deny "--editor writes" issue edit 1 --editor
gate_deny "--web hands" issue edit 1 --web
gate_deny "--attach uploads" issue edit 1 -t plain --attach zz-attachment
gate_deny "literal repository" issue edit "https://example.invalid/$GH_SLUG/issues/3" -R "$GH_SLUG" -t plain
gate_deny "literal repository" issue close "https://example.invalid/zz-owner/%7Az-gated/issues/3"
gate_deny "'issue delete' is not supported" issue delete 1 --yes
gate_deny "'event listen' is not supported" event listen
gate_deny "'event subscription create' is not supported" event subscription create --resource "https://example.invalid/$GH_SLUG/pull/3"
gate_deny "'issue transfer' is not supported" issue transfer 1 zz-owner/zz-other
printf 'plain words\n' > "$TMP/gate-key"
printf 'about %s\n' "$PT_A" > "$TMP/gate-key-term"
for key in gpg-key ssh-key; do
    gate_deny "'$key add' is not supported" "$key" add ../gate-key
    DENY_INPUT="$TMP/gate-key-term" gate_deny "'$key add' is not supported" "$key" add
    DENY_INPUT="$TMP/gate-key-term" gate_deny "'$key add' is not supported" "$key" add -
done
gate_deny "'repo deploy-key add' is not supported" repo deploy-key add ../gate-key --title plain
gate_deny "'repo deploy-key add' is not supported" repo deploy-key add ../gate-key --title "$PT_A"
gate_deny "'repo deploy-key add' is not supported" repo deploy-key add ../gate-key-term
gate_deny "'codespace cp' is not supported" codespace cp -c zz ../gate-key remote:
gate_deny "'codespace cp' is not supported" codespace cp -c zz ../gate-key ../gate-key-term remote:
gate_deny "'codespace cp' is not supported" codespace cp -c zz remote:zz.txt ../zz.txt

# --- request bodies and query documents have no accepted spelling -------------
pull="repos/$GH_SLUG/pulls/3"
labels="repos/$GH_SLUG/issues/3/labels"
stacks="repos/$GH_SLUG/stacks"
heads="repos/$GH_SLUG/git/refs/heads"
DENY_INPUT="$TMP/gate-input"
printf '{"body":"about %s"}' "$PT_A" > "$DENY_INPUT"
printf '{"body":"%s\\u0020%s"}' "${PT_A% *}" "${PT_A#* }" > "$TMP/gate-escaped"
gate_deny "option --input" api -XPATCH "$pull" --input ../gate-escaped
gate_deny "option --input" api -X PATCH "$pull" --input ../gate-input
gate_deny "option --input" api -X PATCH "$pull" --input=-
gate_deny "option --input" api -X GET "$pull" --input -
gate_deny "workflow inputs are not supported" workflow run zz.yml --json
printf '{"\\u006catitude":%s}' "$ZLAT" > "$DENY_INPUT"
gate_deny "option --input" api -X PATCH "$pull" --input -
printf '{"body":"bad\tcontrol\0"}' > "$DENY_INPUT"
gate_deny "option --input" api -X PATCH "$pull" --input -
printf '{"body":"%s\\r\\n%s"}' "${PT_A% *}" "${PT_A#* }" > "$DENY_INPUT"
gate_deny "option --input" api -X PATCH "$pull" --input -
printf '{"title":"%s\\u0020","body":"\\u0020%s"}' "${PT_A% *}" "${PT_A#* }" > "$DENY_INPUT"
gate_deny "option --input" api -X PATCH "$pull" --input -
printf '[guide](guide.md)\n' > "$DENY_INPUT"
gate_deny "option --input" api markdown/raw -H 'Content-Type: text/plain' --input -
printf '{"body":"%064000d"}' 0 | sed 's/0/\\u0061 /g' > "$DENY_INPUT"
gate_deny "option --input" api -X PATCH "$pull" --input -
DENY_INPUT="$TMP/in.none"
gate_deny "GraphQL" api graphql
gate_deny "GraphQL" api /graphql -X GET
gate_deny "GraphQL" api graphql -f 'query=query { viewer { login } }'
gate_deny "GraphQL" api graphql -f 'query=mutation($id:ID!,$public:Boolean!){updateProjectV2(input:{projectId:$id,public:$public}){clientMutationId}}' -f id=ZZ1 -F public=true
gate_deny "GraphQL" api graphql -f 'query=mutation($i:CreateIssueInput!){createIssue(input:$i){clientMutationId}}' -f 'i[repositoryId]=R_ZZ' -f "i[title]=$PT_A"
gate_deny "GraphQL" api graphql -F 'query=@-'
gate_deny "option --input" api graphql --input -
gate_deny "route or method" api gists -F public=true -f 'files[f.md][content]=plain'

# --- exact method, route and field combinations -------------------------------
# A write may name one literal repository. Values elsewhere are still text.
for name in 'repos/{owner}/zz-gated' 'repos/zz-owner/{repo}' 'repos/zz-owner/%7Az-gated'; do
    gate_deny "route or method" api -XPATCH "$name/pulls/3" -f "body=$PT_A"
done
for name in 'zz-owner/%7Az-gated' 'https://example.invalid/zz-owner/%7Az-gated' '{owner}/zz-gated' 'zz-owner/{repo}' 'zz-owner/..'; do
    gate_deny "literal repository" issue comment 1 --repo="$name" -b "$PT_A"
    gate_deny "literal repository" pr -R "$name" ready 1
    gate_deny "literal repository" pr create -dR"$name" -t x -b plain
    GH_REPO="$name" gate_deny "literal repository" issue comment 1 -b plain
done
gate_deny "literal repository" issue comment 'https://example.invalid/zz-owner/%7Az-gated/issues/3' -b plain
gate_deny "literal repository" pr edit 'https://example.invalid/{owner}/zz-gated/pull/3' -t plain
gate_deny "literal repository" pr close 'https://example.invalid/zz-owner/zz-gated/pull/3' -R zz-x/zz-y
gate_deny "literal repository" issue -R "$GH_SLUG" comment 1 --repo=zz-x/zz-y -b plain
gate_deny "literal repository" issue comment 1 -R zz-x/zz-y --repo= -b plain
GH_REPO='zz-owner/%7Az-gated' gate_deny "literal repository" pr comment 1 --repo= -b plain

gate_deny "route or method" api "$pull" -f body=plain
gate_deny "route or method" api -XPOST "repos/$GH_SLUG/issues" -f body=plain
gate_deny "route or method" api -XPUT "$pull" -f title=plain
gate_deny "route or method" api -XPATCH "repos/{owner}/{repo}/pulls/3" -f title=plain
gate_deny "route or method" api -XPATCH "repos/:owner/:repo/pulls/3" -f title=plain
gate_deny "route or method" api -XPATCH "repos/../zz/pulls/3" -f title=plain
gate_deny "route or method" api -XPATCH "$pull?query=1" -f title=plain
gate_deny "route or method" api -XPATCH "repos/$GH_SLUG/pulls/3x" -f title=plain
gate_deny "route or method" api -XPATCH "$pull/merge" -f title=plain
gate_deny "one endpoint" api -XPATCH "$pull" "$pull" -f title=plain
gate_deny "one method" api -XGET -XPATCH "$pull" -f title=plain
gate_deny "method override" api -H 'X-HTTP-Method-Override: POST' "$pull"
gate_deny "method override" api -H 'X-Method-Override: DELETE' -XPATCH "$pull" -f title=plain
gate_deny "GET with fields" api -XGET orgs/zz-owner/repos -f visibility=private
gate_deny "GET with fields" api --method=get "$labels" -F 'labels[]=true'
for name in 'private[' 'visibility[' 'private' visibility public 'x[private]' 'title[' 'body[]' 'title]' 'body[x]' ' body' 'body ' 'Body' '' 'sha' 'commit_message'; do
    gate_deny "field name" api --method=PATCH "$pull" -f "$name=plain"
    gate_deny "field name" api -XPATCH "$pull" -F "$name=false"
done
gate_deny "field name" api -XPATCH "$pull" -f "base title=plain"
gate_deny "field name" api -XPATCH "$pull" -f body
gate_deny "field name" api -XPUT "$pull/merge" -f body=plain
gate_deny "field name" api -XPUT "$pull/update-branch" -f sha=abc
gate_deny "field name" api -XPOST "$labels" -f labels=plain
gate_deny "field name" api -XDELETE "$heads/zz" -f body=plain
async="$pull/merge-async"
merge_sha=$(printf 'abcd1234%.0s' {1..5})
merge_args=(-f "sha=$merge_sha" -f merge_method=merge)
gate_read api "$async/00000000-0000-0000-0000-000000000001"
gate_deny "route or method" api "$async" "${merge_args[@]}"
gate_deny "route or method" api -XPOST "$async" "${merge_args[@]}"
for path in "$async/1" "$async?x=1" "repos/$GH_SLUG/pulls/0/merge-async" "repos/$GH_SLUG/pulls/01/merge-async"; do
    gate_deny "route or method" api -XPUT "$path" "${merge_args[@]}"
done
gate_deny "one method" api -XPUT -XPUT "$async" "${merge_args[@]}"
gate_deny "unsupported async merge option" api -XPUT "$async" "${merge_args[@]}" -H 'Accept: application/json'
gate_deny "unsupported async merge option" api -XPUT "$async" "${merge_args[@]}" --hostname example.invalid
gate_deny "option --input" api -XPUT "$async" --input -
for field in bypass_rules=true merge_action=merge_queue commit_title=x commit_message=x 'sha[]=x'; do
    gate_deny "field name" api -XPUT "$async" "${merge_args[@]}" -f "$field"
done
gate_deny "requires both" api -XPUT "$async"
gate_deny "requires both" api -XPUT "$async" -f "sha=$merge_sha"
gate_deny "requires both" api -XPUT "$async" -f merge_method=merge
gate_deny "raw fields" api -XPUT "$async" -F "sha=$merge_sha" -f merge_method=merge
gate_deny "raw fields" api -XPUT "$async" -f "sha=$merge_sha" -F merge_method=merge
gate_deny "duplicate" api -XPUT "$async" "${merge_args[@]}" --raw-field="sha=$merge_sha"
gate_deny "duplicate" api -XPUT "$async" "${merge_args[@]}" -f merge_method=rebase
for value in '' HEAD "${merge_sha:1}" "${merge_sha}0" "z${merge_sha:1}" '@-'; do
    gate_deny "head SHA" api -XPUT "$async" -f "sha=$value" -f merge_method=merge
done
for value in '' MERGE auto 'merge=squash'; do
    gate_deny "merge method" api -XPUT "$async" -f "sha=$merge_sha" -f "merge_method=$value"
done
stack_pair=(-F 'pull_requests[]=101' -F 'pull_requests[]=102')
gate_deny "route or method" api "$stacks" "${stack_pair[@]}"
gate_deny "route or method" api -XPATCH "$stacks" "${stack_pair[@]}"
gate_deny "route or method" api -XPOST "$stacks/1" "${stack_pair[@]}"
gate_deny "route or method" api -XPOST "$stacks?x=1" "${stack_pair[@]}"
gate_deny "field name" api -XPOST "$labels" "${stack_pair[@]}"
gate_deny "at least two" api -XPOST "$stacks"
gate_deny "at least two" api -XPOST "$stacks" -F 'pull_requests[]=101'
gate_deny "duplicate pull request" api -XPOST "$stacks" "${stack_pair[@]}" -F 'pull_requests[]=101'
gate_deny "unsupported stack option" api -XPOST "$stacks" "${stack_pair[@]}" -H 'Accept: application/json'
gate_deny "unsupported stack option" api -XPOST "$stacks" "${stack_pair[@]}" --hostname example.invalid
gate_deny "option --input" api -XPOST "$stacks" "${stack_pair[@]}" --input -
gate_deny "typed positive integers" api -XPOST "$stacks" "${stack_pair[@]}" -f 'pull_requests[]=103'
for name in 'pull_requests' 'pull_requests[0]' 'labels[]' 'title'; do
    gate_deny "field name" api -XPOST "$stacks" "${stack_pair[@]}" -F "$name=103"
done
for value in 0 -3 003 +3 3.0 3e1 true false null '' '@-' '@../gate-key' '3=4' 9223372036854775808; do
    gate_deny "typed positive integers" api -XPOST "$stacks" "${stack_pair[@]}" --field="pull_requests[]=$value"
done
# Appending to an existing stack shares the typed field checks, with one entry
# sufficient. It never inherits a repository from an unregistered checkout.
stack_add="$stacks/1/add"
gate_read api "$stack_add"
gate_deny "route or method" api "$stack_add" "${stack_pair[@]}"
for method in PATCH PUT DELETE OPTIONS; do
    gate_deny "route or method" api -X"$method" "$stack_add" "${stack_pair[@]}"
done
gate_deny "one method" api -XPOST -XPOST "$stack_add" "${stack_pair[@]}"
for id in 0 01 -1 1.0 9223372036854775808; do
    gate_deny "route or method" api -XPOST "$stacks/$id/add" "${stack_pair[@]}"
done
for path in "$stack_add/" "$stack_add?x=1" "$stacks/1/remove"; do
    gate_deny "route or method" api -XPOST "$path" "${stack_pair[@]}"
done
for repo in zz-other/zz-gated zz-owner/zz-other; do
    gate_deny "registered repository" api -XPOST "repos/$repo/stacks/1/add" "${stack_pair[@]}"
done
GH_HOST=example.invalid gate_deny "unsupported stack host" api -XPOST "$stack_add" "${stack_pair[@]}"
gate_deny "at least one" api -XPOST "$stack_add"
gate_deny "duplicate pull request" api -XPOST "$stack_add" "${stack_pair[@]}" -F 'pull_requests[]=101'
gate_deny "unsupported stack option" api -XPOST "$stack_add" "${stack_pair[@]}" -H 'Accept: application/json'
gate_deny "unsupported stack option" api -XPOST "$stack_add" "${stack_pair[@]}" --hostname example.invalid
gate_deny "unsupported stack option" api -XPOST "$stack_add" "${stack_pair[@]}" --jq '.id'
gate_deny "option --input" api -XPOST "$stack_add" --input -
gate_deny "typed positive integers" api -XPOST "$stack_add" -f 'pull_requests[]=103'
for name in 'pull_requests' 'pull_requests[0]' 'labels[]' 'title'; do
    gate_deny "field name" api -XPOST "$stack_add" -F "$name=103"
done
for value in 0 -3 003 +3 3.0 3e1 true false null '' '@-' '@../gate-key' '3=4' 9223372036854775808; do
    gate_deny "typed positive integers" api -XPOST "$stack_add" --field="pull_requests[]=$value"
done
gr "$TMP/gh-registry-marked" "$GSP" api -XPOST 'repos/zz-owner/zz-self/stacks/1/add' -F 'pull_requests[]=101'
refuses "stack addition: an origin without registration is not enough"
expect_out "registered repository" "stack addition: no origin fallback"
for branch in '' '{branch}' ':branch' 'feature/../zz' 'feature//zz' 'feature/zz/' 'feature%2Fzz' 'feature?x' 'feature#x'; do
    gate_deny "route or method" api -XDELETE "$heads/$branch"
done
for value in 00 00123 -01 -0 +1 1.0 1e2 True null '' '@-' '@../gate-key' '{branch}' ':repo' '{owner}' plain; do
    gate_deny "canonical" api -XPATCH "$pull" --field="body=$value"
done
gate_number="$(printf '81%s' 73625501)"
printf '%s\n' "$gate_number" >> "$GR/.git/skadia-guard/private/words.block.txt"
gate_deny "canonical" api -XPATCH "$pull" -F "body=00$gate_number"
gg "$GR" "$TMP/in.none" api -XPATCH "$pull" -F "body=$gate_number"
blocks "api: listed canonical integer" private-word "argument 5"
for value in false true 0 -12 123; do
    gg "$GR" "$TMP/in.none" api -XPATCH "$pull" -F "body=$value"
    passes "api: canonical typed value $value"
    same_args "api: typed value unchanged" api -XPATCH "$pull" -F "body=$value"
done
gate_write() {
    gg "$GR" "$TMP/in.none" "$@"
    passes "write: $*"
    same_args "write: $*" "$@"
    if [ "$(cat "$FAKE_GH_LOG.prompt")" = 1 ]; then ok; else bad "write: $* was not checked"; fi
}
gate_write api -XPUT "$pull/merge" -f merge_method=squash -f sha=abc -f commit_title=plain -f commit_message=clean
gate_write api -XPUT "$pull/update-branch" -f expected_head_sha=abc
gate_write api --method=PATCH "$pull" -f base=main -f "title=${PT_A% *}" --raw-field="body=${PT_A#* }"
gate_write api -X POST "$labels" -f 'labels[]=one' -f 'labels[]=two'
gate_write api "$labels" -f 'labels[]=one'
gate_write api --method PUT "$async" "${merge_args[@]}"
gate_write api -XPUT "$async" --raw-field=merge_method=rebase -f "sha=$merge_sha"
gate_write api --method=PUT "$async" --raw-field="sha=${merge_sha^^}" -f merge_method=squash
printf '%s\n' "$merge_sha" >> "$GR/.git/skadia-guard/private/words.block.txt"
gg "$GR" "$TMP/in.none" api -XPUT "$async" "${merge_args[@]}"
blocks "api: listed async merge head" private-word "argument 5"
gate_write api --method POST "$stacks" "${stack_pair[@]}"
gate_write api -XPOST "$stacks" --field='pull_requests[]=103' "${stack_pair[@]}"
gg "$GR" "$TMP/in.none" api -XPOST "$stacks" -F 'pull_requests[]=101' -F "pull_requests[]=$gate_number"
blocks "api: second pull request in a stack" private-word "argument 7"
# Record the host seen by the client, not only the parser's decision.
stack_original_client=$FAKE_GH
export STACK_ORIGINAL_CLIENT=$FAKE_GH
FAKE_GH="$TMP/stack-host-client"
cat > "$FAKE_GH" <<'EOF'
#!/bin/sh
printf '%s' "${GH_HOST-unset}" > "$FAKE_GH_LOG.host"
exec "$STACK_ORIGINAL_CLIENT" "$@"
EOF
chmod +x "$FAKE_GH"
stack_client_host() {
    if [ "$(cat "$FAKE_GH_LOG.host")" = "$1" ]; then ok; else bad "stack client host: expected $1"; fi
}
unset GH_HOST
gate_write api -XPOST "$stack_add" -F 'pull_requests[]=101'
stack_client_host github.com
gate_write api --method POST "$stack_add" --field='pull_requests[]=103' "${stack_pair[@]}"
stack_client_host github.com
GH_HOST=github.com gate_write api -XPOST "$stack_add" -F 'pull_requests[]=101'
stack_client_host github.com
gate_write api -XPOST "$stacks" "${stack_pair[@]}"
stack_client_host unset
GH_HOST=example.invalid gate_write api -XPOST "$stacks" "${stack_pair[@]}"
stack_client_host example.invalid
gate_read api "$stack_add"
stack_client_host unset
GH_HOST=example.invalid gate_read api "$stack_add"
stack_client_host example.invalid
stack_min=1 GH_HOST=example.invalid gate_write pr comment 1 --body plain
stack_client_host example.invalid
FAKE_GH=$stack_original_client
unset STACK_ORIGINAL_CLIENT
gg "$GR" "$TMP/in.none" api -XPOST "$stack_add" -F 'pull_requests[]=101' -F "pull_requests[]=$gate_number"
blocks "api: second pull request appended to a stack" private-word "argument 7"
gate_write api -XDELETE "$heads/zz/topic"
gate_write api -XDELETE "$heads/topic/graphql"
gate_write api -XPATCH "$pull" -f 'body=@../gate-key-term'
gate_write api -XPATCH "$pull" -f 'body={branch}'
gate_write api -XPATCH "$pull" -f 'body=ztarn\u0066ell'
gate_write api -XPATCH "$pull" -f 'body=Permutation is public: see docs'
gate_write api -XPATCH "$pull" -f 'title=Mutation testing' -f 'body=Docs are public: yes'
gg "$GR" "$TMP/in.none" api -XPATCH "$pull" -f "body=$PW_A"
blocks "api: literal word" private-word "argument 5"
gg "$GR" "$TMP/in.none" api -XPATCH "$pull" -f "title=$PT_A"
blocks "api: literal term" private-term "argument 5"
gg "$GR" "$TMP/in.none" api -XPOST "$labels" -f 'labels[]=plain' -f "labels[]=$PW_A"
blocks "api: second label" private-word "argument 7"
gg "$GR" "$TMP/in.none" api -XDELETE "$heads/topic/$PW_A"
blocks "api: branch name" private-word "argument 3"
gg "$GR" "$TMP/in.none" api -XDELETE "$heads/$PW_A/graphql"
blocks "api: branch ending in graphql" private-word "argument 3"
for key in commit_title commit_message; do
    gg "$GR" "$TMP/in.none" api -XPUT "$pull/merge" -f "$key=next $WF_WORD"
    blocks "api: merge $key" workflow-wording "commit message text (argument)"
done
GH_REPO="$GH_SLUG" gate_write issue comment 1 -R "" -b plain
gate_write pr -R "$GH_SLUG" ready 1
gate_write pr create -dR"$GH_SLUG" -t x -b plain
gate_write pr comment "https://example.invalid/$GH_SLUG/pull/3" -b 'zz-owner/%7Az-gated and {owner}/zz-gated'
gate_write issue comment 1 --repo="https://example.invalid/$GH_SLUG" -b plain
gate_read pr -R 'zz-owner/%7Az-gated' view 1

gate_write pr ready 1
# Only the stand-in exercises this form. Older clients such as 2.45.0 lack the command.
gate_write pr update-branch 1 -R "$GH_SLUG"
gate_write run rerun 1 --failed
gate_write pr close 1 -dcplain
gg "$GR" "$TMP/in.none" pr close 1 -dc"$PW_A"
blocks "gate: grouped comment value" private-word "argument 4"
gg "$GR" "$TMP/in.none" pr close 1 -qXF../body-term.md
refuses "gate: unknown switch before a file-like tail"
expect_out "option -q of 'pr close'" "gate: the first unknown switch is named"
gg "$GR" "$TMP/body-term.md" pr create -t "feat: x" -dF-
blocks "gate: grouped file option reading standard input" private-term "standard input"
gg "$GR" "$TMP/in.none" pr close 1 -cF../body-term.md
passes "gate: attached closing comment is literal text"

# --- issue close, reopen and edit ---------------------------------------------
gate_write issue close 1 -c plain
gate_write issue close 1 --reason "not planned" --comment "plain words"
gate_write issue close 1 -r duplicate --duplicate-of 4
gate_write issue close "https://example.invalid/$GH_SLUG/issues/3" --duplicate-of "https://example.invalid/$GH_SLUG/issues/4"
gate_write issue reopen 1
gate_write issue reopen 1 --comment plain
gate_write issue edit 1 2 --add-label bug --remove-label zz-old --add-assignee @me
gate_write issue edit 1 -t "Improve search results" -b plain --milestone zz-v1
gate_write issue edit 1 --remove-milestone --type Bug --parent 4
gg "$GR" "$TMP/in.none" issue close 1 -c"$PW_A"
blocks "gate: private closing comment" private-word "argument 4"
gg "$GR" "$TMP/in.none" issue reopen 1 --comment="$PW_A"
blocks "gate: private reopening comment" private-word "argument 4"
gg "$GR" "$TMP/in.none" issue edit 1 --body "about $PT_A"
blocks "gate: private body of an edited issue" private-term "argument 5"
gg "$GR" "$TMP/in.none" issue edit 1 2 --add-label "$PW_A"
blocks "gate: private label of edited issues" private-word "argument 6"
gg "$GR" "$TMP/in.none" issue edit 1 -F ../gate-key-term
blocks "gate: private body file of an edited issue" private-term "file named by argument 5"
pp_tmp_empty "$GR" "gate: private body file of an edited issue"
gg "$GR" "$TMP/gate-key-term" issue edit 1 -F -
blocks "gate: private body of an edited issue on standard input" private-term "standard input"
# Every value option of issue edit is scanned, whatever it names.
for o in milestone add-assignee remove-assignee add-label remove-label add-project remove-project \
    type parent add-sub-issue remove-sub-issue add-blocked-by remove-blocked-by add-blocking remove-blocking; do
    gg "$GR" "$TMP/in.none" issue edit 1 --"$o" "$PW_A"
    blocks "gate: private value of issue edit --$o" private-word "argument 5"
done
gg "$GR" "$TMP/in.none" issue close 1 --duplicate-of "https://example.invalid/zz-owner/$PW_A/issues/3"
blocks "gate: private repository in a duplicate URL" private-word "argument 5"

# --- workflow run without inputs ---------------------------------------------
gate_write workflow run zz-ci.yml
gate_write workflow run zz-ci.yaml --ref main
gate_write workflow run 12345 -R "$GH_SLUG" -r zz/topic
gg "$GR" "$TMP/in.none" workflow run zz-ci.yml --ref "$PW_A"
blocks "gate: private ref of a workflow run" private-word "argument 5"
GH_REPO="$GH_SLUG" gg "$GR" "$TMP/in.none" pr comment 1 -R "" -b "$PT_A"
blocks "gate: empty selector cannot admit a listed term"
GH_REPO="$GH_SLUG" gg "$GR" "$TMP/in.none" pr comment 1 --repo= -b "$PT_A"
blocks "gate: empty long selector cannot admit a listed term"

# --- Titles and release tags -------------------------------------------------
# The final argument is a literal title, prefixed with its key for API writes.
gate_titles() {
    local prefix="$1" title
    shift
    for title in "$(printf 'Pha%s 2' se)" "$(printf 'fixed rev%s find%s' iew ings)"; do
        gg "$GR" "$TMP/in.none" "$@" "$prefix$title"
        blocks "$*: $title" workflow-wording "commit message text (argument): workflow term: 1:$title"
        pp_tmp_empty "$GR" "$*: $title"
    done
    gg "$GR" "$TMP/in.none" "$@" "$prefix$PT_A"
    blocks "$*: private title" private-term "argument $(($# + 1)):"
    pp_tmp_empty "$GR" "$*: private title"
    gate_write "$@" "${prefix}Improve search results"
}
gate_titles '' pr create --body plain --title
gate_titles '' pr edit 1 --title
gate_titles '' issue create --body plain --title
gate_titles '' issue edit 1 --title
gate_titles '' release create v1 --notes plain --title
gate_titles 'title=' api -XPATCH "$pull" -f

gate_write api -XPATCH "$pull" -f title=Routine -f "body=$WF_WORD"
expect_out "[workflow-wording] argument 7:" "api: wording in a body only warns"

# Only the tag is a ref. Keep the public text checks on it as well.
release_coord="v1_${COORD/, /_}"
gg "$GR" "$TMP/in.none" release create "$release_coord" --notes plain
blocks "release: coordinate in tag" coordinate "argument 3: coordinate: 1:$release_coord"
pp_tmp_empty "$GR" "release: coordinate in tag"
gg "$GR" "$TMP/in.none" release create --notes plain "$release_coord"
blocks "release: tag after notes" coordinate "argument 5: coordinate: 1:$release_coord"
pp_tmp_empty "$GR" "release: tag after notes"
gg "$GR" "$TMP/in.none" release create "track.$E_GPX" --notes plain
blocks "release: sensitive file name in tag" sensitive-filename "argument 3: filename/path: 1:track.$E_GPX"
pp_tmp_empty "$GR" "release: sensitive file name in tag"
gate_write release create v1.2.3 --notes plain
gate_write release create --notes "$release_coord" v1.2.3

# --- independent checkouts with different lists ------------------------------
XA_SLUG="zz-owner/zz-alpha"
XB_SLUG="zz-owner/zz-beta"
XA_TERM="$(printf 'Qarvel %s' Fenmoor)"
XB_TERM="$(printf 'Ostrim %s' Kelder)"
XA_WORD="$(printf 'zqhal%s' brand)"
XB_WORD="$(printf 'zqmor%s' tanne)"

# xg_lists <repo> <term> <words...>: invented lists of one repository.
xg_lists() {
    local p="$1/.git/skadia-guard/private" t="$2"
    shift 2
    mkdir -p "$p" && chmod 700 "$p"
    printf '%s\n' "$t" > "$p/terms.block.txt"
    printf '%s\n' "$@" > "$p/words.block.txt"
    : > "$p/terms.allow.txt"
    printf '%s\n' "$ZONE_FAR" > "$p/zones.tsv"
    printf '%s\n' "$PP_A" > "$p/paths.block.txt"
}
# xg_resolver <repo> <kit>: a kit resolver that names the kit.
xg_resolver() {
    mkdir -p "$1/.git/skadia-guard/bin"
    printf '#!/bin/sh\necho %s\n' "$2" > "$1/.git/skadia-guard/bin/kit-resolve"
    chmod +x "$1/.git/skadia-guard/bin/kit-resolve"
}
XA="$TMP/xg-alpha"
XB="$TMP/xg-beta"
new_repo "$XA"
new_repo "$XB"
xg_lists "$XA" "$XA_TERM" "$XA_WORD"
xg_lists "$XB" "$XB_TERM" "$XB_WORD"
xg_resolver "$XA" "$KIT"
xg_resolver "$XB" "$KIT"
git -C "$XA" remote add origin "git@example.invalid:$XA_SLUG.git"
git -C "$XB" remote add origin "git@example.invalid:$XB_SLUG.git"
XREG="$TMP/xg-registry"
printf '%s\t%s\n' "$XA_SLUG" "$XA" > "$XREG"
XB_REG="$TMP/xg-beta-registry"
printf '%s\t%s\n' "$XB_SLUG" "$XB" > "$XB_REG"
XG_ENV=()
# xg <dir> <stdin file> <arguments...>: the first policy unless XREG is overridden.
# XG_ENV holds extra environment assignments.
xg() {
    local dir="$1" in="$2"
    shift 2
    rm -f "$FAKE_GH_LOG.args" "$FAKE_GH_LOG.stdin" "$FAKE_GH_LOG.files"
    OUT="$(cd "$dir" && env ${XG_ENV[@]+"${XG_ENV[@]}"} timeout 60 "$KIT/gh-guard" --real-gh "$FAKE_GH" --registry "$XREG" -- "$@" < "$in" 2>&1)"
    ST=$?
}
# Each policy applies on its own, wherever the call starts.
xg "$XA" "$TMP/in.none" pr comment 1 --body "about $XA_TERM"
blocks "xgate: first repository, its own term"
XREG="$XB_REG" xg "$XB" "$TMP/in.none" pr comment 1 --body "about $XB_TERM"
blocks "xgate: second repository, its own term"
XREG="$XB_REG" xg "$XB" "$TMP/in.none" pr comment 1 --body "about $XA_TERM"
passes "xgate: second repository, the term of the first is not listed there"

# --- git environment of the caller ---------------------------------------------
# Repository-local git variables must not move the gate to another
# repository's configuration and lists.
for var in GIT_DIR GIT_COMMON_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_CONFIG; do
    case "$var" in
        GIT_DIR|GIT_COMMON_DIR) val="$XB/.git" ;;
        GIT_WORK_TREE) val="$XB" ;;
        GIT_INDEX_FILE) val="$XB/.git/index" ;;
        GIT_CONFIG) val="$XB/.git/config" ;;
    esac
    XG_ENV=("$var=$val")
    xg "$XB" "$TMP/in.none" issue create --repo "$XA_SLUG" --title Routine --body "about $XA_TERM"
    blocks "xgate: $var of another repository, named repository keeps its lists"
    xg "$XB" "$TMP/in.none" issue create --repo "$XA_SLUG" --title Routine --body "plain words"
    passes "xgate: $var of another repository, clean text"
done
# The client can work in a different repository from the registered one.
XG_ENV=("GIT_DIR=$XA/.git")
xg "$GU" "$TMP/in.none" pr comment 1 --body "about $XA_TERM"
blocks "xgate: GIT_DIR names the repository the client sees"
XG_ENV=("GIT_DIR=$XB/.git")
XREG="$XB_REG" xg "$XA" "$TMP/in.none" pr comment 1 --body "about $XB_TERM"
blocks "xgate: GIT_DIR inside another checkout, the repository the client sees"
xg "$XA" "$TMP/in.none" pr comment 1 --body "about $XA_TERM"
blocks "xgate: GIT_DIR inside another checkout, the directory's repository"
XG_ENV=()

# Empty selectors fall back to the default without switching lists.
XG_ENV=("GH_REPO=$XA_SLUG")
for opt in -R --repo; do
    xg "$XB" "$TMP/in.none" issue comment 1 "$opt" "" -b "$XA_TERM"
    blocks "xgate: empty $opt in another checkout" private-term "argument 7"
done
xg "$XB" "$TMP/in.none" issue comment 1 --repo= -b "$XA_TERM"
blocks "xgate: empty long selector in another checkout" private-term "argument 6"
xg "$XB" "$TMP/in.none" issue comment 1 --repo= -b plain
passes "xgate: empty selector with clean text"
XG_ENV=()

# --- the destination repository ------------------------------------------------
xg "$XB" "$TMP/in.none" api -XPATCH "repos/$XA_SLUG/pulls/3" -f "body=about $XA_TERM"
blocks "xgate: API endpoint names another registered repository"
XG_ENV=("GH_REPO=$XB_SLUG")
xg "$GU" "$TMP/in.none" issue comment 1 -R "$XA_SLUG" --body "about $XA_TERM"
blocks "xgate: --repo wins over GH_REPO"
xg "$GU" "$TMP/in.none" issue comment 1 -R "$XA_SLUG" --body "about $XB_TERM"
passes "xgate: the environment does not add a second list to an explicit target"
xg "$GU" "$TMP/in.none" repo edit --visibility public
refuses "xgate: a repository command without --repo is refused despite GH_REPO"
XG_ENV=()
xg "$XB" "$TMP/in.none" pr create -dR"$XA_SLUG" -t "feat: x" -b "about $XA_TERM"
blocks "xgate: --repo inside a group of short options"
# Changing a target, working directory or incidental reference cannot
# displace the one policy. Neither the second checkout nor its kit decides.
for body in "about $XA_TERM" "$XB_SLUG $XA_TERM"; do
    xg "$XB" "$TMP/in.none" issue comment 1 -R zz-other/demo -b "$body"
    blocks "xgate: incidental reference in a comment" private-term "argument 7"
    expect_out "in the text for $XA_SLUG;" "xgate: policy named for an external target"
done
xg "$XB" "$TMP/in.none" issue comment 1 -R zz-other/demo -b "$XB_SLUG plain"
passes "xgate: incidental reference in a clean comment"
XG_ENV=("GH_REPO=$XB_SLUG")
xg "$XB" "$TMP/in.none" issue comment 1 -b "$XA_TERM"
blocks "xgate: unrelated default repository" private-term "argument 5"
xg "$XB" "$TMP/in.none" issue comment 1 -b "plain"
passes "xgate: unrelated default repository, clean text"
XG_ENV=()
for order in "$XA_SLUG $XB_SLUG" "$XB_SLUG $XA_SLUG"; do
    read -r first last <<< "$order"
    printf '%s\t%s\n%s\t%s\n' "$XA_SLUG" "$XA" "$XB_SLUG" "$XB" > "$TMP/xg-two"
    for term in "$XA_TERM" "$XB_TERM"; do
        XREG="$TMP/xg-two" xg "$GU" "$TMP/in.none" issue comment 1 -R "$first" -R "$last" --body "about $term"
        two_policies "xgate: two registrations, both named ($order)"
    done
done
mkdir "$TMP/xg-no-engine"
cp -p "$KIT/gh-guard" "$TMP/xg-no-engine/"
xg_resolver "$XB" "$TMP/xg-no-engine"
XREG="$TMP/xg-two" xg "$XB" "$TMP/in.none" api -XPATCH "repos/$XA_SLUG/pulls/3" -f body=ordinary
two_policies "xgate: a second kit without a scanner"
xg "$XB" "$TMP/in.none" api -XPATCH "repos/$XA_SLUG/pulls/3" -f body=ordinary
passes "xgate: unregistered kit does not replace the scanner"
xg_resolver "$XB" "$KIT"
xg "$XB" "$TMP/in.none" pr -R "$XA_SLUG" comment 1 --body "about $XA_TERM"
blocks "xgate: --repo before the subcommand"
XREG="$XB_REG" xg "$GU" "$TMP/in.none" issue comment "https://example.invalid/$XB_SLUG/issues/3" --body "about $XB_TERM"
blocks "xgate: repository named by a URL argument"
xg "$XA" "$TMP/in.none" issue transfer 1 "$XB_SLUG"
refuses "xgate: transfer to another registered repository, clean"
xg "$XA" "$TMP/in.none" repo edit "$XB_SLUG" --visibility public
refuses "xgate: visibility of a registered repository named as an argument"

# --- a registered repository without its kit resolver -------------------------
XN="$TMP/xg-noresolver"
new_repo "$XN"
xg_lists "$XN" "$XB_TERM" "$XB_WORD"
git -C "$XN" remote add origin "git@example.invalid:zz-owner/zz-nores.git"
printf '%s\t%s\n' "zz-owner/zz-nores" "$XN" > "$TMP/xg-registry-nores"
rm -f "$FAKE_GH_LOG.args"
OUT="$(cd "$XA" && "$KIT/gh-guard" --real-gh "$FAKE_GH" --registry "$TMP/xg-registry-nores" -- pr comment 1 -R zz-owner/zz-nores --body "plain words" < /dev/null 2>&1)"
ST=$?
expect_status 2 "xgate: target repository without a kit resolver"
not_called "xgate: target repository without a kit resolver"
expect_out "zz-owner/zz-nores" "xgate: the repository without a resolver is named"
printf '#!/bin/sh\necho %s\n' "$TMP/no-such-kit" > "$TMP/xg-bad-resolve"
mkdir -p "$XN/.git/skadia-guard/bin"
cp "$TMP/xg-bad-resolve" "$XN/.git/skadia-guard/bin/kit-resolve"
chmod +x "$XN/.git/skadia-guard/bin/kit-resolve"
rm -f "$FAKE_GH_LOG.args"
OUT="$(cd "$XA" && "$KIT/gh-guard" --real-gh "$FAKE_GH" --registry "$TMP/xg-registry-nores" -- pr comment 1 -R zz-owner/zz-nores --body "plain words" < /dev/null 2>&1)"
ST=$?
expect_status 2 "xgate: target repository whose resolver names no kit"
not_called "xgate: target repository whose resolver names no kit"

# A registration must identify its own checkout before any resolver runs.
policy_error() {
    expect_status 2 "$1"
    expect_out "$2" "$1"
    expect_out "nothing was sent" "$1"
    not_called "$1"
}
XLOST="$XA/nested"
new_repo "$XLOST"
git -C "$XLOST" remote add origin "https://example.invalid/$XB_SLUG.git/"
xg_lists "$XLOST" "$XB_TERM" "$XB_WORD"
xg_resolver "$XLOST" "$KIT"
XLOST_REG="$TMP/xg-nested"
printf '%s\t%s\n' "$XB_SLUG" "$XLOST" > "$XLOST_REG"
gr "$XLOST_REG" "$GU" issue comment 1 -b "$XB_TERM"
blocks "xgate: nested checkout" private-term "argument 5"
gr "$XLOST_REG" "$GU" issue comment 1 -b ordinary
passes "xgate: nested checkout, clean text"
mv "$XLOST" "$TMP/moved"
mkdir "$XLOST"
gr "$XLOST_REG" "$GU" issue comment 1 -b "$XB_TERM"
policy_error "xgate: missing nested checkout cannot borrow parent" "checkout root"
gr "$XLOST_REG" "$GU" pr view 1
passes "xgate: lost checkout, read-only"
git -C "$XA" worktree add -q -b xlinked "$TMP/xg-linked"
printf '%s\t%s\n' "$XA_SLUG" "$TMP/xg-linked" > "$TMP/xg-linked-reg"
gr "$TMP/xg-linked-reg" "$GU" issue comment 1 -b "$XA_TERM"
blocks "xgate: linked checkout" private-term "argument 5"
gr "$TMP/xg-linked-reg" "$GU" issue comment 1 -b ordinary
passes "xgate: linked checkout, clean text"

# A valid replacement checkout can have a working resolver of its own.
new_repo "$XLOST"
xg_lists "$XLOST" "$XA_TERM" "$XA_WORD"
xg_resolver "$XLOST" "$KIT"
printf '#!/bin/sh\ntouch "$FAKE_GH_LOG.reused"\necho %s\n' "$KIT" > "$XLOST/.git/skadia-guard/bin/kit-resolve"
for origin in "git@example.invalid:$XA_SLUG.git" 'https://example.invalid/zz-owner/%7Az-beta' \
        "https://example.invalid/other/../$XB_SLUG" "https://example.invalid/$XB_SLUG"$'\n'; do
    git -C "$XLOST" config remote.origin.url "$origin"
    GIT_DIR="$XB/.git" gr "$XLOST_REG" "$GU" issue comment 1 -b "$XB_TERM"
    policy_error "xgate: redirected or ambiguous origin" "origin of $XB_SLUG"
done
git -C "$XLOST" config remote.origin.url "git@example.invalid:$XA_SLUG.git"
git -C "$XLOST" config --add remote.origin.url "git@example.invalid:$XB_SLUG.git"
gr "$XLOST_REG" "$GU" pr ready 1
policy_error "xgate: multiple origin values" "origin of $XB_SLUG"
git -C "$XLOST" config --unset-all remote.origin.url
gr "$XLOST_REG" "$GU" pr ready 1
policy_error "xgate: missing origin" "origin of $XB_SLUG"
git config --file "$TMP/xg-global" remote.origin.url "git@example.invalid:$XB_SLUG.git"
GIT_CONFIG_GLOBAL="$TMP/xg-global" gr "$XLOST_REG" "$GU" pr ready 1
policy_error "xgate: global origin cannot replace missing local identity" "origin of $XB_SLUG"
if [ ! -e "$FAKE_GH_LOG.reused" ]; then ok; else bad "xgate: trusted replacement resolver"; fi
git -C "$XLOST" config remote.origin.url "git@example.invalid:${XB_SLUG^^}.git"
gr "$XLOST_REG" "$GU" pr ready 1
passes "xgate: literal origin with different case"
if [ -e "$FAKE_GH_LOG.reused" ]; then ok; else bad "xgate: replacement resolver control"; fi

# A stale policy cannot be replaced by the caller's working checkout.
for reg in "$TMP/xg-registry-nores" "$TMP/gh-registry-stale"; do
    gr "$reg" "$XA" pr view 1 -R "$XA_SLUG"
    passes "xgate: stale registration, read-only"
    same_args "xgate: stale registration, read-only" pr view 1 -R "$XA_SLUG"
    gr "$reg" "$XA" pr comment 1 -b ordinary
    policy_error "xgate: stale registration, write" "install-guard.sh"
done
printf '%s\t%s\n%s\t%s\n' "$XA_SLUG" "$XA" "$XA_SLUG" "$XA" > "$TMP/xg-duplicate"
gr "$TMP/xg-duplicate" "$GU" pr ready 1
two_policies "xgate: duplicate registrations"
printf '%s\t%s\n%s\t%s\n' zz-other/stale "$XN" "$XA_SLUG" "$XA" > "$TMP/xg-stale-first"
gr "$TMP/xg-stale-first" "$GU" pr view 1
passes "xgate: stale first registration, read-only"
gr "$TMP/xg-stale-first" "$GU" pr ready 1
two_policies "xgate: stale first registration, write"
for line in "$REG_MARK_LINE" "$REG_MARK_LINE"$'\ninvalid\n' "$XA_SLUG"$'\t'"$XA" "$REG_MARK_LINE"$'\n'"$XA_SLUG"$'\t'"$XA"$'\n'; do
    printf '%s' "$line" > "$TMP/xg-incomplete"
    gr "$TMP/xg-incomplete" "$GU" pr ready 1
    refuses "xgate: incomplete or conflicting registry"
    expect_out "malformed" "xgate: invalid registry named"
done
printf '%s\000\n' "$REG_MARK_LINE" > "$TMP/xg-incomplete"
gr "$TMP/xg-incomplete" "$GU" pr ready 1
refuses "xgate: NUL in uninstall marker"
expect_out "malformed" "xgate: NUL in registry"

# A marker can release an unprotected checkout only after both probes.
XMARK="$TMP/gh-registry-marked"
GIT_DIR="$GU/.git" gr "$XMARK" "$XA" issue comment 1 -b "$XA_TERM"
blocks "xgate: marker and redirected client" private-term "argument 5"
GIT_DIR="$XA/.git" gr "$XMARK" "$GU" issue comment 1 -b "$XA_TERM"
blocks "xgate: marker and redirected protected checkout" private-term "argument 5"
GIT_DIR="$GU/.git" gr "$XMARK" "$XA" issue comment 1 -b ordinary
passes "xgate: marker and redirected client, clean text"
gr "$XMARK" "$TMP" issue comment 1 -b ordinary
passes "xgate: confirmed outside a repository after uninstall"
GIT_DIR="$TMP/no-such-directory" gr "$XMARK" "$GU" issue comment 1 -b ordinary
policy_error "xgate: marker and failed client probe" "cannot determine"
chmod 600 "$XA/.git/skadia-guard/bin"
if [ ! -x "$XA/.git/skadia-guard/bin" ]; then
    gr "$XMARK" "$XA" issue comment 1 -b "$XA_TERM"
    policy_error "xgate: inaccessible resolver directory" "cannot determine"
fi
chmod 700 "$XA/.git/skadia-guard/bin"
mkdir "$TMP/xg-probes"
export XG_GIT
XG_GIT=$(command -v git)
cat > "$TMP/xg-probes/git" <<'SH'
#!/bin/sh
case "$XG_FAIL:$*" in
    partial:*--git-common-dir*) printf '%s' "$XG_OTHER"; exit 0 ;;
    status:*--git-common-dir*) echo 'fatal: not a git repository (or any of the parent directories): .git' >&2; exit 1 ;;
    common:*--git-common-dir*|top:*--show-toplevel*|vars:*--local-env-vars*|origin:*remote.origin.url*)
        echo "failed $XG_FAIL probe" >&2
        exit 128 ;;
esac
exec "$XG_GIT" "$@"
SH
chmod +x "$TMP/xg-probes/git"
for probe in common top vars origin; do
    XG_FAIL="$probe" PATH="$TMP/xg-probes:$PATH" gr "$XREG" "$GU" pr comment 1 -b ordinary
    policy_error "xgate: registered $probe probe failed" "failed $probe probe"
done
XG_FAIL=common PATH="$TMP/xg-probes:$PATH" gr "$XMARK" "$XA" issue comment 1 -b "$XA_TERM"
policy_error "xgate: marker and failed physical probe" "cannot determine"
for probe in partial status; do
    XG_FAIL="$probe" XG_OTHER="$GU/.git" PATH="$TMP/xg-probes:$PATH" gr "$XMARK" "$XA" issue comment 1 -b "$XA_TERM"
    policy_error "xgate: incomplete probe or wrong status ($probe)" "cannot determine"
done
XG_FAIL=common PATH="$TMP/xg-probes:$PATH" gr "$XMARK" "$XA" pr view 1
passes "xgate: failure does not affect a read"

# The launcher argument cannot vouch for a missing or different kit.
xg_resolver "$XA" "$TMP/xg-no-engine"
rm -f "$FAKE_GH_LOG.args"
OUT="$(cd "$GU" && "$KIT/gh-guard" --real-gh "$FAKE_GH" --registry "$XREG" --kit-of "$XA/.git" -- pr ready 1 < /dev/null 2>&1)"
ST=$?
policy_error "xgate: stale launcher kit" "does not match"
xg_resolver "$XA" "$KIT"

# --- standard input only in the form each option reads it ----------------------
printf 'about %s\n' "$XA_TERM" > "$XA/@-"
printf 'plain words\n' > "$TMP/xg-clean-in"
xg "$XA" "$TMP/xg-clean-in" pr comment 1 -F @-
blocks "xgate: a body file named @- is a file"
printf 'plain words\n' > "$XA/@-"
printf 'about %s\n' "$XA_TERM" > "$TMP/xg-term-in"
xg "$XA" "$TMP/xg-term-in" pr comment 1 -F @-
passes "xgate: a clean body file named @-"
if cmp -s <(tail -n +2 "$FAKE_GH_LOG.files") "$XA/@-"; then ok; else bad "xgate: the client reads the copy of the file named @-"; fi
if [ ! -s "$FAKE_GH_LOG.stdin" ]; then ok; else bad "xgate: standard input is not handed on for a file named @-"; fi
rm -f "$XA/@-"

# --- grouped closing comment -------------------------------------------------
xg "$XA" "$TMP/in.none" pr close 1 -dc"$XA_WORD"
blocks "xgate: comment attached to -c in a group" private-word "argument 4"

# A failed file read or size query cannot become a successful scan just
# because it produced plausible output. Limit faults to the gate's copies.
mkdir "$TMP/xg-read"
for tool in stat tr awk cat; do
    cat > "$TMP/xg-read/$tool" <<'SH'
#!/bin/sh
tool=${0##*/}
case "$XG_READ:$tool:$*" in
    shortfile:cat:*xg-term-in)
        touch "$FAKE_GH_LOG.fault"
        exit 0 ;;
    size:stat:*/gh.*/stdin)
        touch "$FAKE_GH_LOG.fault"
        "$XG_STAT" "$@"
        exit 2 ;;
    copy:tr:*|short:tr:*)
        case "$(readlink /proc/self/fd/0)" in
            */gh.*/file.*|*/gh.*/stdin)
                touch "$FAKE_GH_LOG.fault"
                if [ "$XG_READ" = short ]; then exit 0; fi
                printf 'partial'
                exit 2 ;;
        esac ;;
    render:awk:*'function where('*)
        touch "$FAKE_GH_LOG.fault"
        exit 0 ;;
esac
case "$tool" in
    cat) exec "$XG_CAT" "$@" ;;
    stat) exec "$XG_STAT" "$@" ;;
    tr) exec "$XG_TR" "$@" ;;
    awk) exec "$XG_AWK" "$@" ;;
esac
SH
    chmod +x "$TMP/xg-read/$tool"
done
export XG_STAT XG_TR XG_AWK XG_CAT
XG_CAT=$(command -v cat)
XG_STAT=$(command -v stat)
XG_TR=$(command -v tr)
XG_AWK=$(command -v awk)
for source in - ../xg-term-in; do
    rm -f "$FAKE_GH_LOG.fault"
    XG_READ=copy PATH="$TMP/xg-read:$PATH" xg "$XA" "$TMP/xg-term-in" issue comment 1 -F "$source"
    policy_error "xgate: failed read of $source" "cannot read"
    if [ -f "$FAKE_GH_LOG.fault" ]; then ok; else bad "xgate: did not fail the copy read"; fi
    pp_tmp_empty "$XA" "xgate: failed read of $source"
    rm -f "$FAKE_GH_LOG.fault"
    XG_READ=short PATH="$TMP/xg-read:$PATH" xg "$XA" "$TMP/xg-term-in" issue comment 1 -F "$source"
    policy_error "xgate: truncated copy of $source" "incomplete record"
    if [ -f "$FAKE_GH_LOG.fault" ]; then ok; else bad "xgate: did not truncate the copy"; fi
    xg "$XA" "$TMP/xg-term-in" issue comment 1 -F "$source"
    if [ "$source" = - ]; then
        blocks "xgate: listed term on stdin" private-term "standard input"
    else
        blocks "xgate: listed term in copy" private-term "file named by argument 5"
    fi
done
rm -f "$FAKE_GH_LOG.fault"
XG_READ=shortfile PATH="$TMP/xg-read:$PATH" xg "$XA" "$TMP/in.none" issue comment 1 -F ../xg-term-in
policy_error "xgate: truncated file copy" "incomplete copy"
if [ -f "$FAKE_GH_LOG.fault" ]; then ok; else bad "xgate: did not truncate the source file read"; fi
rm -f "$FAKE_GH_LOG.fault"
XG_READ=size PATH="$TMP/xg-read:$PATH" xg "$XA" "$TMP/xg-clean-in" issue comment 1 -F -
policy_error "xgate: failed size query printed a number" "cannot measure standard input"
if [ -f "$FAKE_GH_LOG.fault" ]; then ok; else bad "xgate: did not fail the size query"; fi
xg "$XA" "$TMP/xg-clean-in" issue comment 1 -F -
passes "xgate: successful size query"
same_stdin "xgate: successful size query" "$TMP/xg-clean-in"
xg "$XA" "$TMP/in.none" issue comment 1 -F ../xg-clean-in
passes "xgate: clean file read"

# --- engine status and findings must agree -------------------------------------------
XK="$TMP/xg-kit-engine"
mkdir -p "$XK"
cp -p "$KIT"/* "$XK/"
mv "$XK/guard-scan" "$XK/guard-scan.real"
cat > "$XK/guard-scan" <<'EOF'
#!/bin/sh
# Passes --check-env through; a record scan answers as XG_ENGINE says.
for a in "$@"; do
    if [ "$a" = "--records" ]; then
        case "$XG_ENGINE" in
            full|truncated|warning)
                case "$*" in
                    *public-body*)
                        printf 'zz-rule\twarning\targ:1\tzz\tnote'
                        if [ "$XG_ENGINE" != truncated ]; then printf '\n'; fi
                        exit 0 ;;
                    *)
                        if [ "$XG_ENGINE" = warning ]; then exit 0; fi
                        printf 'zz-block\tprivacy\tcm-arg\tzz finding\n'
                        exit 1 ;;
                esac ;;
            first)
                case "$*" in
                    *public-body*) printf 'zz-block\tprivacy\targ:1\tzz finding\n'; exit 1 ;;
                    *) exit 0 ;;
                esac ;;
            cmwarn)
                case "$*" in
                    *public-body*) exit 0 ;;
                    *) printf 'zz-rule\twarning\tcm-arg\tzz note\n'; exit 0 ;;
                esac ;;
            shortblock) printf 'zz-rule\tprivacy\targ:1\tpartial'; exit 1 ;;
            blank) printf '\n'; exit 0 ;;
            emptymsg) printf 'zz-rule\twarning\targ:1\t\n'; exit 0 ;;
            badid) printf 'zz-rule\twarning\targ:999\tzz note\n'; exit 0 ;;
            badclass) printf 'zz-rule\tunknown\targ:1\tzz finding\n'; exit 1 ;;
            nul) printf 'zz-rule\twarning\targ:1\tzz\000note\n'; exit 0 ;;
            silent1) exit 1 ;;
            warn1) printf 'zz-rule\twarning\targ:1\tzz note\n'; exit 1 ;;
            junk1) printf 'garbage\n'; exit 1 ;;
            find0) printf 'zz-rule\tprivacy\targ:1\tzz finding\n'; exit 0 ;;
        esac
    fi
done
exec "${0%/*}/guard-scan.real" "$@"
EOF
chmod +x "$XK/guard-scan"
xg_resolver "$XA" "$XK"
for mode in silent1 warn1 junk1 find0; do
    rm -f "$FAKE_GH_LOG.args"
    OUT="$(cd "$XA" && XG_ENGINE="$mode" "$XK/gh-guard" --real-gh "$FAKE_GH" --registry "$XREG" --kit-of "$XA/.git" -- pr comment 1 --body "plain words" < /dev/null 2>&1)"
    ST=$?
    expect_status 2 "xgate: engine answer $mode is an engine error"
    not_called "xgate: engine answer $mode"
done

engine_reply() {
    rm -f "$FAKE_GH_LOG.args" "$FAKE_GH_LOG.fault"
    OUT="$(cd "$XA" && XG_ENGINE="$1" "$XK/gh-guard" --real-gh "$FAKE_GH" --registry "$XREG" --kit-of "$XA/.git" -- pr edit 1 -t plain < /dev/null 2>&1)"
    ST=$?
}
for mode in truncated shortblock blank emptymsg badid badclass nul cmwarn; do
    engine_reply "$mode"
    policy_error "xgate: invalid engine record $mode" "invalid guard-scan output"
    pp_tmp_empty "$XA" "xgate: invalid engine record $mode"
done
engine_reply full
blocks "xgate: warning then blocking profile" zz-block "commit message text (argument)"
expect_out "[zz-rule] argument 1" "xgate: complete warning"
engine_reply first
blocks "xgate: first profile blocks" zz-block "argument 1"
engine_reply warning
passes "xgate: warning alone"
expect_out "[zz-rule] argument 1" "xgate: complete warning with a tab in its text"
XG_READ=render PATH="$TMP/xg-read:$PATH" engine_reply first
policy_error "xgate: lost rendering cannot release a block" "guard-scan output"
if [ -f "$FAKE_GH_LOG.fault" ]; then ok; else bad "xgate: render fault was not reached"; fi

# The gate needs the same interpreter version as the engine. BASH_VERSINFO
# is read-only, so a copy reads the major version from the environment.
mkdir "$TMP/gbv-kit"
sed 's/BASH_VERSINFO\[0\]/gbv_major/g' "$KIT/gh-guard" > "$TMP/gbv-kit/gh-guard" || exit 2
for gbv_args in "pr view 1" "pr comment 1 --body plain"; do
    rm -f "$FAKE_GH_LOG.args"
    # shellcheck disable=SC2086
    OUT="$(cd "$GR" && gbv_major=3 bash "$TMP/gbv-kit/gh-guard" --real-gh "$FAKE_GH" --registry "$REG" -- $gbv_args < /dev/null 2>&1)"
    ST=$?
    expect_status 2 "gate shell version: old interpreter, $gbv_args"
    not_called "gate shell version: old interpreter, $gbv_args"
    if [ "$OUT" = 'gh-guard: Run with Bash 4 or newer.' ]; then ok; else bad "gate shell version: expected one instruction, $gbv_args"; show; fi
done
