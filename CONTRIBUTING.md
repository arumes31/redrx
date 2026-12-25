# Contributing to Redrx

Issues and pull requests are welcome. Please open an issue before you start a large change. Report security problems privately, as [SECURITY.md](SECURITY.md) describes, and follow the [Code of Conduct](CODE_OF_CONDUCT.md).

To run Redrx from source, see [Go without Docker](README.md#installation) in the README. The [reference guide](docs/reference.md) explains the architecture and every setting.

## Development workflow

1. Branch from `main`. A repository ruleset accepts changes to `main` only through a pull request whose **Security Analysis** checks passed, and blocks force pushes. `@arumes31` owns every path (`.github/CODEOWNERS`).
2. Make the change and add a test for any behaviour change. `internal/web/hardening_test.go` is a good model for a handler test, and `internal/web/handlers_security.go` for a handler that re-authenticates before a sensitive change.
3. When you add or change a setting, update `example.env` and [docs/reference.md](docs/reference.md). Update the README when the change is significant, and add user-visible changes to [CHANGELOG.md](CHANGELOG.md) under "Unreleased".
4. Run the checks under [Testing](#testing).
5. Open a pull request. **Security Analysis** (build, tests with the race detector, lint, gosec, govulncheck, dependency, licence, secret and image scans) must be green, and so must **CodeQL**. When only documentation changes, just the secret scan runs.
6. Merging to `main` runs **Security Analysis** again. When all of it passes, its last job scans the image for both architectures and pushes it to `ghcr.io/arumes31/redrx`. A merge that only changes documentation is skipped, unless the commit before it was never published.

Commit subjects follow [Conventional Commits](https://www.conventionalcommits.org/): `fix:`, `feat:`, `docs:`, `chore(deps):`.

## Coding standards

- `gofmt` formatting and the linters in [`.golangci.yml`](.golangci.yml) (`staticcheck`, `errcheck`, `revive`, `gocritic`, `errorlint`, `noctx`, `sqlclosecheck` and others) with no new findings.
- Standard library first: a dependency needs a reason a few lines of code cannot meet. JS, CSS and fonts are vendored under `internal/web/static`, never loaded from a CDN.
- SQL goes through `internal/store` with `?` placeholders; nothing user-supplied is concatenated into a query.
- Every state-changing route is registered through `s.limit(...)` so it gets rate limiting, the session and the CSRF check. Routes for signed-in users also go through `requireLogin`, and anything that touches a link checks ownership with `ownedLink`.
- Comments explain why, not what. A `#nosec` or `//nolint` needs its reason on the same line.
- Errors are logged server-side and never returned to the client verbatim.

## Testing

```bash
go test ./...              # full suite
go test -race ./...        # with the race detector, as CI runs it
go vet ./...               # static analysis
golangci-lint run ./...    # linters (CI uses v2.16.0)
```

Without a local Go toolchain, run the same checks in containers:

```bash
docker run --rm -v "$PWD:/src" -w /src golang:1.27.5 sh -c 'go vet ./... && go test -race ./...'
docker run --rm -v "$PWD:/src" -w /src golangci/golangci-lint:v2.16.0 golangci-lint run ./...
```

Tests are standard `testing` table and scenario tests next to the code they cover. The web tests drive the real handler stack through `httptest` against a copy of `internal/store/testdata/legacy_python.db`, a SQLite file written by the previous Python application, which proves that existing databases, password hashes and timestamp formats stay compatible. Tests in `internal/store/postgres_test.go` need a scratch PostgreSQL database in `REDRX_TEST_POSTGRES_URL` and are skipped without it; CI provides one. Security behaviour has its own files: `account_security_test.go`, `audit_fixes_test.go` and `hardening_test.go` in `internal/web`.

## README visuals

The banner and diagrams are hand-written SVG files. [.github/assets/README.md](.github/assets/README.md) explains how to edit them.
