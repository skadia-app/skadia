#!/usr/bin/env bash
# scripts/ci_reuse_internal/test.sh - offline tests for the reuse check of
# .github/actions/ci-reuse (with a stand-in for gh, no network) and the
# structure test of the workflow files (jobs after reuse or scope need
# their own if).
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts/ci_reuse_internal -v
