# Contributing to suchi

Suchi is pre-1.0 software. Interfaces may change while the product is
still pre-1.0, so prefer clear designs over compatibility layers.

## Get started

The workspace uses Go 1.27.5 or newer and Bun 1.4.5.

```sh
git clone git@github.com:johnnybravo-xyz/suchi.git
cd suchi
make install-hooks
make check
```

Run `make run` to build and serve a development instance at
`http://127.0.0.1:8000`.

## Before opening an issue

- Search existing issues and reproduce the problem on current `main`.
- Include `suchi version`, reproduction steps, the expected result, and the
  actual error or relevant log lines.
- Describe the use case behind feature requests. This leaves room to find the
  smallest design that solves it.
- Report security issues privately as described in [SECURITY.md](SECURITY.md).

## Pull requests

Keep changes focused and consistent with the existing package boundaries.
Before requesting review:

- Run `make check`.
- Add focused tests for changed behavior.
- Run `make smoke` for runtime, configuration, or deployment changes.
- Update user documentation and `CHANGELOG.md` with user-visible changes.
- Run `make ui` after frontend changes; generated SPA assets remain ignored.

Do not mix unrelated refactors into a feature or fix. A new package should own
a distinct responsibility, not merely shorten another file.

## Code conventions

- Use `gofmt`; `make check` also runs tests, vet, Staticcheck, and UI checks.
- Prefer the standard library and existing project helpers. Explain any new
  dependency in the pull request.
- Routine dependency bumps stop at the previous stable release after a
  changelog review; existing newer pins are not downgraded, and security fixes
  and base-image patches take precedence.
- Return and wrap errors instead of panicking. Comments should explain
  invariants or non-obvious decisions.
- Use SQL bind parameters. New tables use `STRICT`, explicit constraints, and
  explicit foreign-key deletion behavior.
- Keep tests beside the code. Prefer deterministic tests, `t.TempDir()`, and
  named table-driven cases where they fit.
- Keep network calls outside database transactions and make durable job
  handlers idempotent.

The main ownership boundaries are:

- `core/`: application libraries and services
- `plugins/`: compile-linked reference plugins
- `plugin-api/`: public plugin interfaces
- `distro/cmd/suchi/`: binary assembly and CLI
- `ui/`: Svelte application embedded into the binary
- `hack/`: development and benchmark tools

## Useful checks

```sh
make ui           # generate the ignored frontend bundle and build manifest
make test         # verify the bundle, then test every Go module
make ui-check     # Svelte checks/tests/build plus manifest and tracking guards
make smoke        # build and probe a running server and its embedded SPA
make bench-check  # binary, startup, memory, and goroutine guardrails
make license-check  # every source file declares its licence
make security-check # Go, frontend and repository secret scans, also run in CI
```

`make test` reuses Go's cache for unchanged packages. To force a fresh run,
use `make test TEST_FLAGS='-count=1 -timeout 60s'` (also used by CI). For a
focused backend edit, start with `go test ./core/<package>`; use `-race` when
changing concurrency. The module checks include the standalone benchmark tools.

`make smoke` waits for a fresh server to become ready and removes its temporary
data on exit. Set `PORT` to use a different local port.

Production binaries are built with the `embedded_ui` tag. `make build`,
`make run`, and `make smoke` regenerate the bundle first. A direct untagged Go
build is development-only: server startup verifies `core/ui/spa/dist` against
the current frontend sources and panics with `make ui` guidance when it is
missing or stale.

Maintainers can run the complete GitHub-hosted validation from **Actions →
checks → Run workflow**. Enter an open pull-request number to check its exact
head revision, or leave the field blank to check the branch or tag selected in
the workflow form. Only the repository owner is authorized to execute this
manual workflow. From the command line, use:

```sh
gh workflow run checks.yml --ref main -f pr_number=123
```

Tests should cover the contract being changed: authorization and refusal cases
for handlers, validated input and output for pipeline steps, and live reload or
restart behavior for configuration changes.

## Translations

Add two files with the same language tag (for example `fr` or `pt-BR`):

- `ui/src/i18n/locales/<locale>.json` for the web app. Set `_meta.locale` to
  the tag and `_meta.direction` to `ltr` or `rtl`.
- `core/i18n/strings/<locale>.yaml` for sign-in, setup and shared pages. Set
  `meta.direction` to the same direction.

Use the English keys and preserve placeholders. Omit untranslated messages
rather than copying English; Suchi falls back to English for missing keys.
See [Localization](docs/spa-architecture.mdx#localization) for plural forms.

Run `make i18n-check` to validate both files without building the app.
`make i18n-report` also lists coverage, missing keys and English wording
changes in your working tree since `HEAD`. To review changes since a previous
translation, pass its commit or tag, e.g. `make i18n-report I18N_BASE=v0.8.0`.
Review the listed translations even if their keys haven't changed.

## Commits and documentation

Use a short [Conventional Commit](https://www.conventionalcommits.org/en/v1.0.0/)
subject, such as `fix(mail): reload account settings`. Add a brief body only
when the reason is not obvious. No contribution trailer is required.

Documentation ships with the behavior it describes:

- Read [Architecture](docs/architecture.mdx) and the guides it indexes before
  changing boundaries.
- Architecture changes update those guides and affected linked design guides
  in the same change: ownership, entry points, data flow, storage, trust/egress,
  and verification. If none changed, note that in the commit or PR. The local
  hook reminds on structural paths but cannot validate architectural meaning.
- CLI or config changes update `docs/cli.mdx` or `docs/config.mdx`.
- API changes update `docs/api.mdx`.
- Feature changes update the relevant guide.
- User-visible changes update `CHANGELOG.md`.

See [the release process](docs/release-process.mdx) for tagging and publishing.

## License

Suchi is dual-licensed: AGPL-3.0 for everyone, and a commercial license for
users who cannot accept its terms. So that your work can ship in both, sign
the [Contributor License Agreement](CLA.md#how-to-sign) before your first pull
request is merged. One signature covers Suchi and Suchi Companion, including
translations. You keep your copyright.

Identify third-party code or assets, disclose their license, and preserve their
upstream notices. Record anything newly bundled in [NOTICE](NOTICE).

Source files carry a single SPDX line and no copyright line:

```go
// SPDX-License-Identifier: AGPL-3.0-or-later
```

Use that on new files, `Apache-2.0` under `plugin-api/`. Do not add a copyright
line naming yourself, and do not edit or date-bump an existing header. Copyright
in your contribution is yours automatically; the CLA is what lets the project
license it, and authorship is recorded in `CONTRIBUTORS.md` and the git history
rather than in file headers.
