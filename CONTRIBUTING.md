# Contributing to Skadia

Thanks for considering a contribution. These rules apply to people and to AI
coding agents working on their behalf.

## Reporting issues

- **Security vulnerabilities:** never in a public issue, see
  [SECURITY.md](SECURITY.md).
- **Bugs and feature requests:** use the issue templates.
- **Questions:** use GitHub Discussions.

## Pull requests

1. Fork the repository and create a branch from `main`.
2. Activate the [repository hooks](#repository-hooks) before your first
   commit: `git config core.hooksPath .githooks`
3. Make one logical change per commit. Each commit must build and pass its
   tests. Fold corrections into the commit they fix (`git commit --fixup` and
   `git rebase -i --autosquash`).
4. Run the [tests](#tests) for what you changed.
5. Push your branch and open a PR. Fill in the template and delete the
   sections and lines that do not apply.
6. Before asking for human review, CI must be green and every automated
   review comment resolved.

The maintainer chooses the merge method: squash for a single change, a merge
commit when several self-contained commits should be kept. The rules for
`main` are in [`.github/BRANCH_PROTECTION.md`](.github/BRANCH_PROTECTION.md).

### Repository hooks

The hooks look for personal data, secrets, large files and unsuitable commit
messages before anything is published. CI repeats these checks for every
commit, with the hooks from `main`.

- Amend or rebase the commit that contains the finding. Removing the content
  in a later commit is not enough.
- To reproduce a finding from CI, run
  `.githooks/guard-scan --range <base>..HEAD`.
- Optional: to also block names or places from your own life, list them in
  `.githooks/private-patterns.local.re`, one regular expression per line. The
  file stays on your machine.
- The hooks need Bash 4 or newer and the GNU command line tools. On macOS,
  install both and put them first in `PATH`.

## Names and texts

Names of files, branches and tests, comments, commit messages and PRs are
public. Keep them neutral and factual: say what something does, not how the
work was organised.

- Good: `fix/route-gap-after-removed-waypoint`
- Not: `fix/agent-round-2`, `final-cleanup-v3`

Leave out local paths, coordinates, hashtags and the names of recordings,
images, documents or archives, such as `.fit`, `.gpx`, `.png` or `.pdf` files.
The hooks reject them.

Commit messages and PR titles follow
[Conventional Commits](https://www.conventionalcommits.org/), for example
`fix(setup): keep existing server settings`. Describe the change and why it
was needed, and reference issues as `(#123)` or `Closes #123`.

## AI assistance

AI-assisted contributions are welcome. You are responsible for what you
submit: read it, understand it and be ready to answer questions about it.

- **Name every AI tool and agent involved, with its model.** Add one line per
  tool at the end of each commit message and of the PR description, instead
  of `Co-authored-by`. An agent that opens the PR lists itself too:

  ```text
  Assisted-by: ExampleAgent CLI (Example Model 2.1)
  ```

  This helps reviewers; using AI is no reason to reject a PR. Name AI tools
  only in these lines, not in titles or the rest of a commit message.
- **Say what was really tried out.** State it under *Testing* in the PR, or
  that nothing was tried out. "The agent said it works" is not enough.

## Local setup

Install Skadia as described in the [Quick Start](README.md#quick-start). The
commands for development are under
[Local Development](README.md#local-development).

- **Versions:** Go as in `services/api/go.mod`, Node.js as in
  `frontend/.nvmrc`, Python 3.13 for the ML service.
- **Frontend:** install with `npm ci`. Use `npm install` only to change
  `package-lock.json`.

## Tests

Run what your change touches; CI runs everything.

| Area | Command |
| --- | --- |
| Go API, unit tests | `cd services/api && gofmt -l . && go vet ./... && go test ./...` |
| Go API with PostgreSQL | `./scripts/test_db.sh run -- sh -c 'cd services/api && go test -p 1 ./...'` |
| Migrations | `./scripts/test_db.sh ensure` (needs PostgreSQL) |
| Frontend | `cd frontend && npm run lint && npm run format:check && npm test && npm run build` |
| ML service | `cd services/ml && ruff check . && ruff format --check . && pytest -q` (after installing `requirements.txt` and `requirements-dev.txt`) |
| Container images | `docker build -f services/api/Dockerfile .`, `docker build frontend`, `docker build services/ml` (or with Podman) |
| Setup scripts | `scripts/setup_internal/test.sh`, `scripts/init_garage_internal/test.sh` |
| Hooks | `scripts/commit_msg_guard_internal/test.sh`, `scripts/public_content_guard_internal/test.sh`, `scripts/guard_internal/test.sh`, `scripts/guard_internal/setup_test.sh` (the last two take several minutes) |
| Generated files | `scripts/generate-sport-taxonomy.sh --check` and the other `scripts/generate-*.sh` with `--check` |

`npm run format` and `ruff format` apply the formatting. For local
`git blame`, skip the bulk formatting commits with
`git config blame.ignoreRevsFile .git-blame-ignore-revs`.

## Coding conventions

- **Comments** are in English and explain why, not what.
- **User interface text** goes into all five locales under
  `frontend/src/i18n/locales/` and follows the glossaries in
  `frontend/src/i18n/glossary.*.md`.
- **Names of other products and companies** are fine where Skadia works with
  them: imports, connections, devices and file formats. Do not describe
  features by comparing them with other products. License and attribution
  notices stay as they are.
- **Migrations** on `main` are never edited; add a new one. Before the merge,
  fetch the current `main` and run
  `BASE_REF=<remote>/main scripts/finalize-migration.sh` to assign the final
  number. CI checks it.
- **New environment variables** are documented in `.env.example`.
- **Test data** is invented: names, coordinates, IDs and file names.

### Changelog

Add one bullet to `CHANGELOG.md` for every change that users, administrators
or API clients notice. Internal refactoring needs no entry.

- New entries go under `## Unreleased` at the top, in one of the sections
  `Added`, `Changed`, `Fixed`, `Removed`, `Deprecated` or `Security`.
- Start with the visible behaviour and reference the PR or issue, for example
  `(#133)`.

## License

By contributing, you confirm that you have the right to submit your
contribution, and you agree that it is licensed under the project's
[GNU AGPL-3.0](LICENSE).
