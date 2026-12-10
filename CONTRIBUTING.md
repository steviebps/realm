# Contributing to realm

Thanks for your interest in improving realm. This guide covers local setup, the
day-to-day workflow, and the conventions the codebase follows.

## Prerequisites

- **Go** 1.27.3+, the version `go.mod` requires (CI uses the same).
- **Node** 22.18+ and npm — only needed to build the embedded web UI
  (`http/realm-ui`). Not required for backend-only work.
- **golangci-lint** v2.15+ (the version CI uses) — for `make lint`
  (https://golangci-lint.run/welcome/install/).

## Getting started

```bash
git clone https://github.com/steviebps/realm
cd realm
make build          # backend binary (UI not embedded)
make run            # start the server in dev mode on :8080
```

`make run` uses `--dev` (in-memory bigcache storage, no config file). To run
against real storage, write a config like `configs/realm.json` and start with:

```bash
./realm server --config ./configs/realm.json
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
| `make test-race` | `go test -race ./...` — **the CI gate** |
| `make lint` | `golangci-lint run` (config in `.golangci.yml`) |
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

## Code conventions

These mirror `CLAUDE.md`, which has more detail and recipes:

- **Context-first logging.** Use `logging.Ctx(ctx)` / `logger.InfoCtx(ctx)` —
  never the bare `log` package. Logs are trace-correlated.
- **Wrap meaningful work in an OpenTelemetry span** (`tracer.Start(ctx, "…")`).
- **SDK configuration uses functional options** (`WithX(...) RealmOption`).
- **Domain types validate in `UnmarshalJSON`.** New rule capabilities embed
  `*Rule` (like `Override`/`Rollout`), carry json tags so they round-trip
  through the server, and validate their invariants on unmarshal.
- **Storage backends self-register** in `pkg/storage/storage.go`'s
  `StorageOptions`.
- **Keep exported godoc comments** — match the existing doc discipline.

## Testing conventions

- Standard-library `testing` only; **table-driven** tests with `t.Run` subtests.
- Run `-race` locally; it is what CI enforces.
- Add `RunParallel` benchmarks for hot evaluation paths (see
  `pkg/rule_test.go`, `pkg/rollout_test.go`).
- For changes to evaluation or the server, verify end to end (run the server,
  `PUT`/`GET` a chamber, exercise the SDK), not just unit tests. See the
  verification guidance in `docs/ARCHITECTURE.md`.
- Code blocks in the docs must compile: `make test` runs `go vet` on every
  `go` block in the repository's markdown (`docs/snippets_test.go`), and
  `make sdk-test` typechecks every `ts`, `tsx`, `js`, and `jsx` block against
  the SDK's source (`sdk/typescript/test/snippets.test.ts`). A Go block
  without a package clause is checked as the body of a function. Names a
  block uses without defining them, such as `userId` or an earlier block's
  `realm`, are declared in the Go test's `prelude` and in
  `sdk/typescript/test/snippets/globals.d.ts`. Mark a block that isn't meant
  to compile, such as pseudo-code, with `nocheck` after its language
  (` ```ts nocheck `); show output in a `text` block.

## Pull requests

- Keep PRs focused; describe the change and how you verified it.
- Ensure `make test-race` and `make lint` are green.
- CI (`.github/workflows/ci.yml`) runs the Go tests with `-race` on Linux,
  macOS, and Windows; the Postgres tests; lint and a `go mod tidy` check; the
  TypeScript SDK on Node 22 and 24, plus a smoke test of its build on Node 18
  (the oldest it supports); the UI build with the embedded-UI Go
  build; and `scripts/e2e.sh` against a real server. `ci-ok` sums them up.
  CodeQL scans the Go and TypeScript code.
- Releases: see [docs/RELEASING.md](docs/RELEASING.md).

## Where to start

`docs/ARCHITECTURE.md` has a "Path to LaunchDarkly parity" table listing the
next capabilities (revisioned streams, more language SDKs). Those are good first contributions, and the seams for several
already exist.
