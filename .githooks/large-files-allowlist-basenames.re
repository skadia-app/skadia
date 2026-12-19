# Large-file size-gate basename regex (anchored).
#
# Source-of-truth shared by .githooks/pre-commit (Check 1) and
# .github/workflows/repo-hygiene.yml (size check of the "Lint and guards" job).
#
# Pure data file — NEVER executed as bash. The first non-empty, non-comment
# line is read as an extended regex anchored against the file's basename.
# All other lines are ignored.
#
# Trust-boundary note: the size check in CI loads this file from
# origin/main, not from the PR head, so a PR cannot widen the allowlist for
# the gate that protects main. The scan engine (.githooks/guard-scan, run by
# the hooks) reads the copy in the scanned change: the index for staged
# changes, the tip commit for a commit range; a change that edits this file
# is checked against its own version, and the size check in CI still
# applies the one on main.
^(package-lock\.json|pnpm-lock\.yaml|yarn\.lock|go\.sum|Cargo\.lock|poetry\.lock|Gemfile\.lock|composer\.lock|uv\.lock|bun\.lock|bun\.lockb|Pipfile\.lock|mix\.lock|flake\.lock|deno\.lock|pdm\.lock|Berksfile\.lock|Podfile\.lock|conan\.lock|CHANGELOG(\.md)?|HISTORY(\.md)?|AUTHORS|CONTRIBUTORS)$
