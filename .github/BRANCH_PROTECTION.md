# Branch protection rules

GitHub branch-protection rules live in repo settings, not in code. This
document captures the recommended config so it can be re-applied if the
repo is recreated, forked into a new org, or the settings drift.

## `main` — recommended rules

Settings → Branches → Branch protection rule → Branch name pattern: `main`.

### Required status checks

Toggle "Require status checks to pass before merging". Add the checks below
**after the workflows have run at least once** so their names appear in the
search box:

- `pre-commit guard / guard`
- `pre-commit guard / gitleaks`
- `Repo Hygiene / Lint and guards`
- `Repo Hygiene / zizmor (GHA security audit)`
- `Tests / Go`
- `Tests / Frontend`
- `Tests / ML`
- `Tests / Migrations`
- `Tests / Sport taxonomy generator`
- `Images / api`
- `Images / ml`
- `CodeQL / Analyze (go)`
- `CodeQL / Analyze (javascript-typescript)`

`Repo Hygiene / Lint and guards` is one job that runs actionlint, hadolint,
shellcheck, the Compose image guard, the size limit for new files and the
test database guard one after the other. It fails if any of them fails; the
failed step names the check. In the branch protection API its context is the
job name alone, `Lint and guards`, bound to GitHub Actions as its source.

`CodeQL / Analyze (python)` runs as part of the matrix but is intentionally
**not** required: services/ml/ is small relative to the Go/TS surface and
Python CodeQL alerts on test fixtures (which deliberately exercise error
paths) would block PRs without security value. The job still appears in the
Security tab when it finds something — treat findings as informational.

`Images / frontend` is not required: the frontend image is not used by
`docker-compose.yml` (the api image serves the frontend build). `Images / ml`
is required, so a base image or dependency update that breaks the ML image
cannot be merged.

`Scorecard supply-chain audit / Scorecard analysis` is **not** a required
status check. The Scorecard workflow only triggers on `push`,
`branch_protection_rule`, and `schedule` — never on `pull_request`. Adding
it to the required list would mean every PR waits forever for a check that
never runs. Scorecard's value is the long-running supply-chain hygiene
score visible in the Security tab and on scorecard.dev; treat it as a
weekly health metric, not a per-PR gate.

Toggle "Require branches to be up to date before merging" — required so a
reviewer's approval doesn't certify code that was never co-evaluated with
the latest `main`.

### Required reviews

- "Require a pull request before merging" — on
- "Dismiss stale pull request approvals when new commits are pushed" — on
- "Require conversation resolution before merging" — on
- **Multi-maintainer target:** "Require approvals" — 1 minimum, "Require review
  from Code Owners" — on, "Require approval of the most recent reviewable push"
  — on, and "Do not allow bypassing the above settings" (`enforce_admins: true`).
- **Solo-maintainer active config (current):** Because GitHub disallows
  self-approval of own PRs, `required_approving_review_count` is set to `0`,
  `require_code_owner_reviews` to `false`, and `enforce_admins` to `false` until
  co-maintainers join. Force pushes and branch deletions remain blocked on
  `main`.

### Other

- "Require signed commits" — recommended once GPG/SSH-signing is set up
  for the project owner
- "Restrict who can push to matching branches" — limit to the repo owner;
  all other commits go through PR
- "Allow force pushes" — off
- "Allow deletions" — off

### Empirical-test verification before relying on the gates

Two of the required checks above need an empirical confirmation that they
actually fail when they should fail. Do this BEFORE adding them to the
required-checks list, otherwise a passing-by-default check blocks nothing.

1. **`pre-commit guard / gitleaks`** — runs the pinned, SHA-256-verified
   MIT-licensed `gitleaks` CLI directly with `.gitleaks.toml` and `--redact`
   over the PR commit range. Verify by opening a draft PR that adds a fake but
   well-shaped credential to a non-allowlisted file (e.g.
   `frontend/src/lib/test.ts` with a `sk-ant-api03-` + 60 random
   alphanumerics). Expected: workflow goes red without printing the raw token.
2. **`CodeQL / Analyze (go)`** (`build-mode: manual`) — verify after
   the first run that the manual Go build step indexed the Go module
   (`services/api`) rather than silently producing an empty database.
   Open `Security tab → Code scanning` and confirm Go files were scanned
   and findings appear as expected on the `security-and-quality` query
   suite.

After both verifications pass, add the checks to the required list.

## `Verified-Secret Sweep` — separate handling

The TruffleHog scheduled workflow does **not** run on PRs and therefore is
not added to required status checks. A red sweep is signalled via the
notification email GitHub sends to the repo owner when a scheduled
workflow fails — rotate the credential immediately, then track remediation
as a regular issue/PR.

## CodeQL setup

CodeQL needs `Settings → Code security → Code scanning` enabled. Default
on for public repositories since 2024; if disabled, enable and trigger
once manually via `Actions → CodeQL → Run workflow` so the analysis names
become available for the required-status-checks list above.
