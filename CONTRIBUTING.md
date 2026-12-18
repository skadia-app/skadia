# Contributing to Skadia

Thanks for considering a contribution. This document covers the workflow,
local setup, and conventions specific to this project. It applies to people
and to AI coding agents working on their behalf.

## Reporting issues

- **Security vulnerabilities:** see [SECURITY.md](SECURITY.md). Do not file
  public issues for security reports.
- **Bugs:** use the bug-report issue template; include reproduction steps,
  expected vs. actual behaviour, your version (commit SHA or release date),
  and the runtime context (Docker or Podman, Linux, WSL2, Git Bash).
- **Feature requests:** use the feature-request template and link any
  relevant prior discussion.
- **Questions:** use GitHub Discussions so the issue tracker stays focused.

## Pull requests

1. Fork the repository and create a topic branch from `main`.
2. Activate the repository hooks before your first commit:
   ```bash
   git config core.hooksPath .githooks
   ```
   - `pre-commit` scans staged changes for personal data (activity and GPS
     files, email addresses), secrets and key files, `.env` files, large
     binaries, and new TypeScript errors beyond `frontend/.tsc-baseline`.
     Optional tools are used when installed: `gitleaks`, `actionlint`,
     `zizmor`, `hadolint`, `shellcheck`, and `gofmt` for staged Go files
     under `services/api/`.
   - `commit-msg` checks the commit message (see
     [Commit messages](#commit-messages)).
   - `pre-push` checks what a push would publish before anything is
     uploaded: every new commit with the same content checks, the commit
     and tag messages, branch and tag names, and the author and committer
     addresses (your `user.email`, unless `skadia.guard.allowedEmail` lists
     others). It asks the remote which commits it already has and blocks
     the push when that fails.
   - A finding belongs to its commit: `pre-push` and CI look at every
     commit on its own, so a later commit that removes the content does not
     clear it. Amend or rebase the commit that added it.
   - A new or changed image, font or PDF file needs a line in
     `.githooks/media-signoff.txt` once a person has looked at the file;
     the hook's message says which line.
   - The hooks need Bash 4 or newer and the GNU command line tools
     (`grep`, `awk`, `sed`, `stat`, `date`, `timeout` and others); a hook
     that misses one names it and stops. Linux and WSL2 have them. macOS
     ships an older Bash and no `timeout`: install a current Bash and the
     GNU core utilities first and put them ahead in `PATH`.
   - To block words of your own (names, places, tags), put one extended
     regular expression per line into `.githooks/private-patterns.local.re`.
     Git ignores the file, matching ignores case, and a line that starts
     with `#` is a comment. The hooks apply it on your machine; CI never
     sees it.
3. Keep commits focused: one logical change per commit, each one building
   and passing its tests.
4. Run the relevant checks locally (see [Tests](#tests)).
5. Push your branch and open a PR. Fill in every section of the PR template,
   including the AI tooling disclosure if any AI assistance was involved.
6. CI must be green before review. It checks every commit of the PR and
   its message with the hooks from `main`, not with those of the PR
   (reproduce a content finding with
   `.githooks/guard-scan --range <base>..HEAD`), and runs gitleaks, CodeQL,
   actionlint, zizmor, hadolint, shellcheck, a file-size gate, the Go,
   frontend, ML, migration, and generator tests, the frontend and ML
   linters, and container image builds.
7. Resolve every automated review comment before asking for human review.

### Branch protection and merging

`main` accepts changes only through pull requests with all required status
checks passing, the branch up to date with `main`, and all review
conversations resolved. See [`.github/BRANCH_PROTECTION.md`](.github/BRANCH_PROTECTION.md)
for the full configuration.

The maintainer chooses the merge method:

- **Squash:** the default for PRs that make one change and for any PR whose
  commits mean nothing individually.
- **Merge commit:** whenever two or more self-contained commits should be
  kept, from small PRs with a few independent steps to large features; the
  commits stay as they are and the merge commit groups them.

Rebase-merge is not used. For a merge commit every commit must build and pass
its tests on its own. Fold corrections into the commit they fix
(`git commit --fixup` and `git rebase -i --autosquash`) before asking for
review. State the method you intend in the PR description.

## Commit messages

Commit messages and PR titles are part of the public history.

- Use [Conventional Commits](https://www.conventionalcommits.org/):
  `type(scope): summary`, for example `fix(setup): keep existing server
  settings`. Common types: `feat`, `fix`, `docs`, `refactor`, `perf`, `test`,
  `build`, `ci`, `chore`, `style`.
- Describe the change and why it was needed, not how the work was organised.
  The `commit-msg` hook rejects:
  - internal project-management and review jargon,
  - AI tool or model names outside the `Assisted-by` trailer,
  - local paths, coordinates, hashtag-style tags, and file names of
    personal data (`.fit`, `.gpx`, images, documents, archives).
- Reference issues as `(#123)` or `Closes #123`.

### AI attribution

AI-assisted commits end with one trailer per tool that contributed, naming
the tool and the model that actually ran:

```text
Assisted-by: <Tool> (<Model>)
```

For example `Assisted-by: ExampleAgent CLI (Example Model 2.1)`: both the
tool and the model in parentheses are required.

Use this instead of `Co-authored-by` lines for AI tools; not every tool has
an address for them. End the PR description with the same lines.

## Local setup

Follow the Quick Start in [README.md](README.md#quick-start) for Linux,
Windows WSL2, or Git Bash:

```bash
./scripts/setup.sh          # interactive; re-run any time to change settings
./scripts/compose.sh up -d  # wrapper around docker/podman compose
```

For development (see [README.md](README.md#local-development)):

- **Versions:** Go as in `services/api/go.mod`, Node.js 26 as in
  `frontend/.nvmrc` (the same major as CI and the images; 22.12+ still
  works but can behave differently), Python 3.13 for the ML service.
- **Frontend dev server:** `cd frontend && npm ci && npm run dev`. Use
  `npm ci` for reproducible installs; `npm install` only when you intend to
  change `package-lock.json`.
- **Backend:** rebuild the API container with
  `./scripts/compose.sh up -d --build api`.
- **ML service:** copy `docker-compose.override.example.yml` to
  `docker-compose.override.yml` and opt in once with
  `SKADIA_ALLOW_COMPOSE_OVERRIDE=true ./scripts/setup.sh`.

## Tests

Run what your change touches; CI runs everything.

| Area | Command |
| --- | --- |
| Go API | `cd services/api && gofmt -l . && go vet ./... && go test ./...` (unit tests) or `./scripts/test_db.sh run -- sh -c 'cd services/api && go test -p 1 ./...'` (with PostgreSQL) |
| Frontend | `cd frontend && npm run lint && npm run format:check && npm test && npm run build` |
| ML service | `cd services/ml && ruff check . && ruff format --check . && pytest -q` (after installing `requirements.txt` and `requirements-dev.txt`) |
| Container images | `docker build -f services/api/Dockerfile .`, `docker build frontend`, `docker build services/ml` (Podman works the same way) |
| Setup and helper scripts | `scripts/setup_internal/test.sh`, `scripts/init_garage_internal/test.sh` |
| Hooks | `scripts/commit_msg_guard_internal/test.sh`, `scripts/public_content_guard_internal/test.sh`; after a change under `.githooks/` also `scripts/guard_internal/test.sh` and `scripts/guard_internal/setup_test.sh` (several minutes each) |
| Migrations | `./scripts/test_db.sh ensure` (needs PostgreSQL) |
| Generated files | `scripts/generate-sport-taxonomy.sh --check` and the other `scripts/generate-*.sh --check` |

Linting starts from a baseline. `frontend/biome.json` turns off the rules
the existing code does not satisfy yet; remove a rule from that list once
the code passes it. `services/ml/ruff.toml` selects the enabled rule groups,
and `ruff format` defines the Python formatting. The frontend formatting is
defined in `frontend/biome.json`; `npm run format` applies it. Generated
files under `frontend/src/lib/` are excluded from formatting.

The commits that reformatted the code in bulk are listed in
`.git-blame-ignore-revs`. GitHub's blame view skips them; for local
`git blame`, run `git config blame.ignoreRevsFile .git-blame-ignore-revs` once.

## Coding conventions

- **Comments in English.** Explain why a non-obvious choice was made, which
  constraint applies, or which bug a workaround covers; do not restate what
  the code does.
- **User interface text is translated.** The frontend ships `de`, `en`,
  `es`, `fr`, and `it` under `frontend/src/i18n/locales/`. Add every new
  string to all five locales and follow the glossaries in
  `frontend/src/i18n/glossary.*.md`.
- **No third-party product names** in code, UI text, or comments unless
  `THIRD_PARTY_NOTICES.md`, an upstream license, or package metadata already
  names the source.
- **Verify before claiming.** Check API names, struct fields, and config
  keys against the source, not against memory or generated docs.
- **Migrations are append-only.** Never edit a migration that is on `main`;
  add a new one. Branches may use provisional numbers;
  `scripts/finalize-migration.sh` renumbers them before merge and CI checks
  the numbering.
- **Configuration:** document new environment variables in `.env.example`.
- **Synthetic test data only:** use made-up names, coordinates, IDs, and
  file names in tests and fixtures.

### CHANGELOG

`CHANGELOG.md` uses dates instead of version numbers:

- New entries go at the top under a `## YYYY-MM-DD` heading; there is no
  `[Unreleased]` section.
- Sections: `### Added`, `### Changed`, `### Fixed`, `### Removed`,
  `### Deprecated`, `### Security`.
- One bullet per user-, administrator-, or API-visible change, written from
  the reader's perspective; name the visible behaviour first, implementation
  details after. Reference the PR or issue, for example `(#133)`.
- Internal refactors need no entry.

## AI assistance

AI-assisted contributions are welcome under three conditions:

1. **Disclose the tool and the model** in the PR template and with
   `Assisted-by` trailers (see [AI attribution](#ai-attribution)). We use it
   to read the diff, not to filter PRs.
2. **Address every automated review comment before requesting human
   review.**
3. **State what you verified yourself.** "Tests pass and I read the diff" is
   fine; "the agent said it works" is not. You remain accountable for the
   change.

## License

By contributing, you agree that your contributions are licensed under the
project's [GNU AGPL-3.0](LICENSE).
