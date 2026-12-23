# go-services

A Go library: an operation is declared once as a `Spec`, and adapters serve it over
`net/http`, Gin, MCP, ADK and AG-UI. The kernel is the module at the repository root. It
owns validation, permissions, transaction boundaries and error mapping, and imports no
transport, not even `net/http`: that is why `Result.Status` is a plain `int`.

## Commands

```
make check                               # the local gate; skips golangci-lint if not installed
cd aguix && go test -run TestName .      # one test; each module runs from its own directory
make release-test                        # after a change to scripts/release*.sh
uvx pre-commit run --all-files           # the hooks, which CI runs too
```

CI also runs each module at its own Go floor, `published/`, `aguistore` against Postgres and
MySQL, and the wire fixtures. To run the two databases locally, set `AGUISTORE_POSTGRES_DSN`
and `AGUISTORE_MYSQL_DSN`: without a DSN those tests skip, and each test drops and recreates
the tables.

## Modules

Each adapter is a module in its own directory, with its own tags, because Go has no optional
dependencies: someone who wants an HTTP route must not have to take ADK and its Go floor.

- **An adapter builds against the released kernel in its `go.mod`, not the one beside it.**
  To see a kernel edit in every adapter, make a workspace:
  `go work init . httpx ginx mcpx adkx aguix aguiadk aguistore conformance example`.
  `go.work` is ignored by git, so CI has none. `make verify-modules` turns it off and shows
  an adapter that uses something no kernel tag has yet.
- **Do not fix that failure with a `replace`.** Release the kernel first. Only `conformance/`
  and `example/` carry `replace`, and they are never tagged. `published/` is the opposite: it
  names released tags only and shows what a consumer gets.
- **Every adapter requires the newest kernel tag, whether or not it uses what is new.** Go
  builds with the highest version any module asks for, so an adapter left behind is tested
  against a kernel its users may not get. A kernel release therefore raises and re-tags every
  adapter, and the changelog says which ones changed nothing else.
- **A `go` directive can rise unnoticed**: `go get` and `go mod tidy` raise it when a
  dependency needs more. `make check-floors` holds the expected values; change one only
  together with its reason there.
- **A new module is listed by hand in six places**, and nothing fails when one is missing:
  `MODULES` in the `Makefile` and in `scripts/coverage.sh`, `EXPECTED` in
  `scripts/check-go-floors.sh`, the two matrices in `.github/workflows/tests.yml`,
  `.github/dependabot.yml`, and the README's module table.

## Decisions

- **Dependencies resolve inside the transaction** (`dispatch.go`). Resolving them first
  passes every test in which nothing fails, and writes outside the transaction on rollback.
- **`Dispatch` parses the payload twice**, once without a type to validate it and once into
  `In`. `jsonschema-go` refuses to validate a Go struct, so do not merge the two. The second
  parse can still fail after the first passed, for example on a `time.Time`.
- **The advertised schema is the enforced one.** `Spec.Schema` edits that single object. An
  adapter publishes `Entry.Input` and never reflects a schema of its own.
- **Errors have two audiences.** `ErrPermission`, `ErrNotFound` and `ErrConflict` reach the
  client word for word, so they have no `services:` prefix. An unexpected error reaches it
  only as a fixed sentence. A new sentinel has to pick a side.
- **What two adapters would both need belongs in the kernel**, HTTP status mapping included:
  a copy in each is a difference a client can see. `conformance/` drives one set of specs
  through `httpx`, `ginx`, `mcpx` and `adkx`, and fails when their answers differ.
- **Give `Dispatch` the client's own bytes.** A `map[string]any` decoded from JSON has already
  rounded integers above 2^53.
- **One file per concept** (`spec.go`, `registry.go`, `dispatch.go`), as Go does it, not one
  symbol per file as in the sibling Python repositories.

## Tests

- **Every error return gets a test.** Go measures statements and not branches, so 100% here
  proves less than it does with branch coverage.
- **An entry in `scripts/coverage-exclusions.txt` says a statement cannot be reached**, not that
  it is hard to test. It exempts the whole function, later gaps in it included.
- **Do not edit the files under `testdata/agui/` by hand.** `scripts/agui-wire/generate.mjs`
  writes every `inbound/` and `outbound/` from the real AG-UI client. The Go tests write the
  transcripts with `go test . -update`, and `scripts/agui-wire/verify-transcripts.mjs`
  checks those against the client. A test that uses another switch names it when it fails.

## Releases

**Merging can publish.** A pushed tag is permanent: the module proxy and sum.golang.org record
it. The `release` workflow tags the merge commit when a merge adds a `## [X.Y.Z]` heading to
`CHANGELOG.md` (the kernel) or a new `` `<dir>/vX.Y.Z` `` in its `## Adapters` section (a module).
Write either only in the pull request whose merge is the release; until then the entry stays
under `[Unreleased]`. From a laptop, `make release MODULE=<dir|kernel> VERSION=vX.Y.Z` runs the
same checks and tags locally, and `PUSH=1` pushes the tag. `make release-verify` exits 0 once the
proxy and sum.golang.org serve it.
