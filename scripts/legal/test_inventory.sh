#!/usr/bin/env bash
# Exercise the real generator in an isolated tree, without network access.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
fixture="$(mktemp -d)"
trap 'rm -rf -- "$fixture"' EXIT
cd "$fixture"
mkdir -p scripts legal frontend services/{api,ml} copy bin
cp -R "$root/scripts/legal" scripts/
generator="$fixture/scripts/legal/generate-third-party-inventory.sh"
printf 'module\tversion\tdirectory\nexample.org/a\tv1.0.0\tcopy\n' > legal/copied-sources.tsv
echo MIT > copy/LICENSE
touch services/api/{go.mod,go.sum}
echo 'example==1' > services/ml/requirements.txt
echo 'FROM example' > frontend/Dockerfile
printf '#!/bin/sh\nexit 0\n' > bin/go
chmod +x bin/go
export PATH="$fixture/bin:$PATH"
export GITHUB_ACTIONS=true GITHUB_STEP_SUMMARY="$fixture/summary"

expect_failure() {
    local expected="$1"
    shift
    if "$generator" "$@" >log 2>&1 || ! grep -Fq "$expected" log; then
        cat log >&2
        echo "Expected failure containing $expected" >&2
        exit 1
    fi
}

expect_failure 'Usage:' --other
expect_failure 'Usage:' out --check
echo '{"packages":{"node_modules/rw":{"version":"0.1.4"}}}' > frontend/package-lock.json
"$generator"
(cd frontend && "$generator" --check out)
diff -r tmp/third-party-inventory frontend/out
touch frontend/out/keep
mkdir -p frontend/node_modules/rw
echo '{"license":"MIT"}' > frontend/node_modules/rw/package.json
echo '{"packages":{"node_modules/rw":{"version":"0.1.5"}}}' > frontend/package-lock.json
(cd frontend && expect_failure '::error::npm-frontend.tsv: unknown license for rw@0.1.5' --check out)
grep -Fq '| npm-frontend.tsv | 1 | 1 (unknown license) |' summary
test -f frontend/out/keep
grep -q UNKNOWN frontend/out/npm-frontend.tsv
echo '{"packages":{"node_modules/a":{"license":false},"node_modules/b":{"license":{}},"node_modules/c":{"licenses":["",""]},"node_modules/d":{"licenses":[{"type":"MIT"}]}}}' > frontend/package-lock.json
expect_failure 'unknown license for a@' --check
grep -Fq 'unknown license for b@' log
grep -Fq 'unknown license for c@' log
grep -Fq $'d\t\tMIT\tpackage-lock licenses' tmp/third-party-inventory/npm-frontend.tsv
grep -Fq '| python-ml-direct.tsv | 1 | 1 (no license metadata) |' summary
echo '{"packages":{}}' > frontend/package-lock.json
expect_failure 'npm-frontend.tsv: no data rows' --check
mv copy/LICENSE copy/NOTICE
expect_failure 'missing license file' --check
mv copy moved
expect_failure 'missing or linked directory' --check
test ! -f tmp/third-party-inventory/data-sources.tsv
ln -s moved copy
expect_failure 'missing or linked directory' --check
echo 'invalid' >> legal/copied-sources.tsv
expect_failure 'expected module, version and directory' --check
