#!/usr/bin/env bash
# scripts/version_watch_internal/test.sh - offline tests for version_watch.py
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts/version_watch_internal -v
