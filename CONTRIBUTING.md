# Contributing to realm

Thanks for your interest in improving realm. This guide covers local setup, the
day-to-day workflow, and the conventions the codebase follows.

## Prerequisites

- **Go** 1.27.3+, the version `go.mod` requires (CI uses the same).
- **Node** and npm, for the web UI (`http/realm-ui`), the TypeScript SDK
  (`sdk/typescript`), the website (`site`), and `make e2e`: a current release of a line CI runs
  (each job's `node-version` in `.github/workflows/ci.yml`).
- Nothing to install for `make lint`: the first time, it builds the
  golangci-lint version in `.golangci-lint-version`, the one CI runs, into
  `.bin/` (about a minute).

## Getting started

```bash
git clone https://github.com/steviebps/realm
cd realm
make build          # backend binary (UI not embedded)
make run            # start the server in dev mode on :8080
```

`make run` uses `--dev` (in-memory bigcache storage, no config file). To run
against real storage, start with the development config, which stores
flags in `./.realm` and lets anyone who can reach the server change them:

```bash
./realm server --config ./configs/realm.dev.json
```

Then use the CLI client against it:

```bash
./realm client put   --address http://localhost:8080 <path>   # create an empty chamber at a path
./realm client get   --address http://localhost:8080 <path>
./realm client list  --address http://localhost:8080 <path>
```

Flag content (including targeting rules and rollouts) is set by writing a chamber body to the API or
via the web UI. For example, with the server running:

```bash
curl -X POST http://localhost:8080/v1/chambers/prod/checkout/ \
  -H 'Content-Type: application/json' \
  -d '{"rules":{"new-checkout":{"type":"boolean","value":false,
        "targeting":[{"value":true,"rollout":{"percentage":20}}]}}}'
```

To build with the web UI embedded (as releases do):

```bash
make build-ui       # builds http/realm-ui, then `go build -tags=ui`
```

## Development workflow

Common tasks are in the `Makefile` (`make help` lists them):

| Command | What it does |
|---|---|
| `make test` | `go test ./...` |
| `make test-race` | `go test -race -count=1 ./...` — **the CI gate** |
| `make stress PKG=./http RUN=TestName` | repeat one package's tests to find flakes |
| `make test-backends` | what CI's `postgres` and `etcd` jobs run, against a PostgreSQL and an etcd it starts (`scripts/backends.sh`) |
| `make lint` | `golangci-lint run` (config in `.golangci.yml`), then `scripts/sleepcheck` (no test sleeps on the real clock) |
| `make sdk-test` | lint, typecheck, test, and build the TypeScript SDK |
| `make ui-test` | lint and test the web UI |
| `make site-test` | lint, typecheck, build, and test the website |
| `make e2e` | build realm, then run `scripts/e2e.sh` against a real server |
| `make vuln` | `govulncheck ./...` |
| `make fmt` | `gofmt -w -s .` |
| `make vet` | `go vet ./...` |
| `make bench` | run benchmarks |
| `make tidy` | `go mod tidy` |

**Before opening a PR**, make sure these pass:

```bash
make fmt
make test-race
make lint
```

and whichever of `make sdk-test`, `make ui-test`, `make site-test`,
`make test-backends`, and `make e2e` the Verify step of "How a change is made" in `CLAUDE.md` names
for what the change touches.

## Code conventions

These mirror `CLAUDE.md` and the `CLAUDE.md` of each directory, which have
more detail. Recipes (adding an operator, a constraint keyword, a storage
backend, a route) are in `.claude/skills/`:

- **Context-first logging.** Use `logging.Ctx(ctx)` / `logger.InfoCtx(ctx)` —
  never the bare `log` package. Logs are trace-correlated.
- **Wrap meaningful work in an OpenTelemetry span** (`tracer.Start(ctx, "…")`).
- **SDK configuration uses functional options** (`WithX(...) RealmOption`).
- **Domain types validate in `UnmarshalJSON`.** Values that depend on the
  flag's type (like a targeting rule's `value`) are type-checked by the
  owning `Flag`; other types validate their own invariants. Give them json
  tags so they round-trip through the server.
- **Storage backends self-register** in `pkg/storage/storage.go`'s
  `StorageOptions`.
- **Keep exported godoc comments** — match the existing doc discipline.

## Testing conventions

- Standard-library `testing` only; **table-driven** tests with `t.Run` subtests.
- Run `-race` locally; it is what CI enforces.
- Add `RunParallel` benchmarks for hot evaluation paths (see
  `pkg/rule_test.go`, `pkg/targeting_test.go`).
- For changes to evaluation or the server, run `make e2e`, and try by hand
  what it does not cover (run the server, `POST` and `GET` a chamber,
  exercise the SDK).

## Pull requests

- Keep PRs focused, and fill in the PR template
  (`.github/pull_request_template.md`).
- Document the change in its guide (`docs/guide/`). The README is for someone
  new to realm, and stays within 250 lines.
- Ensure `make test-race` and `make lint` are green.
- CI (`.github/workflows/ci.yml`) must be green: the Go tests on three
  operating systems, the storage backends, lint, the TypeScript SDK, the UI,
  and an end-to-end run. Its `ci-ok` job passes only when every job in its
  `needs` list has. `codeql-analysis.yml` and `docker.yml` run beside it.
- Releases: see [docs/RELEASING.md](docs/RELEASING.md).

## Where to start

`docs/ARCHITECTURE.md` has a "Path to LaunchDarkly parity" table listing the
capabilities not built yet, such as recurring schedules. Those are good first
contributions, and the seams for several already exist. SDKs are added one
language at a time: [Goals](docs/GOALS.md#what-comes-first) says which is next.
