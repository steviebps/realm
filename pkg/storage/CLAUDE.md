# pkg/storage

What a change in `pkg/storage/` needs beyond the root `CLAUDE.md` and
`pkg/CLAUDE.md`. Paths here are relative to `pkg/storage/` unless they start
at the repository's root. To add a backend, use the `add-storage-backend`
skill.

## What is here

- `Storage` interface + backends (`file`, `boltdb`, `bigcache`, `gcs`, `s3`,
  `postgres`, `etcd`; `gcs` and `s3` share the object layout in `bucket.go`)
  and the `cacheable` wrapper
- backends self-register in `StorageOptions`
- `chambers.go`: `Chambers`, the one place chambers are read (the backend as
  `Store`, for writes and metadata, and whether chambers inherit; `Stored`,
  `View`, `Lineage`, `Layer`, `LineageFrom`, `ViewFrom`, `ReadTree`), reusing
  unchanged chambers' parses and merged views via `chambers_cache.go`
- `open.go`: `Open`, which the server starts from (creates the backend,
  creates the root chamber, closing the backend if that fails, and returns its
  `Chambers`)
- optional `Transactional` / `Watchable` / `Resumable` (a `Watchable` that can
  also say what changed since a revision) / `Locker` capabilities and `Update`
  in `txn.go` (callers ask `CanScan`, `ChangeFeed`, `History`, `Health` rather
  than type-asserting), and `Scanner` (every entry below a prefix without listing
  each level: one range read on `postgres`, `etcd`, `boltdb`; one listing and
  `Get`s several at a time on `gcs` and `s3`, shared in `bucket.go`; one pass on
  `bigcache`; the source's `ScanKeys`, then each key from the cache or else
  the source, on `cacheable` over a `Scanner`) and `getInOrder` (the `Get`s,
  in key order) in `scan.go`
- `feed.go`: `changeFeed`, the change feed shared by `postgres` and `etcd`
  (running Watches, whole revisions or a change at a time, restart backoff,
  staleness, `Health`, the feed age metric, `Close`), each supplying one
  `feedSession` (LISTEN and catch-up; an etcd watch)
- `etcd_replay.go`: the replays of etcd's history that its `ChangedSince`
  calls share
- `file_{unix,windows,other}.go` hold the file backend's per-platform locking
- `subtree.go`: `ListTree` (the paths below a root, capped; one `ScanKeys` on
  a `Scanner`) and `ListStored` (also which of them hold a chamber), the tree
  walk behind `Chambers.ReadTree` (each view, reading
  each chamber once, with one `Scan` when it can), `ScanLayers`, `ReadLayers`
  (`ScanLayers` or a read each)

## Conventions

- **Storage backends self-register** in `pkg/storage/storage.go`'s
  `StorageOptions` map via a `StorageCreator` factory. `ValidatePath` rejects
  `..`.

## Testing

- The S3 integration test runs only when `REALM_S3_TEST_ENDPOINT` and
  `REALM_S3_TEST_BUCKET` are set (see `pkg/storage/s3_test.go`); the GCS one
  only when `REALM_GCS_TEST_BUCKET` is set (with `STORAGE_EMULATOR_HOST` for
  an emulator; see `pkg/storage/gcs_test.go`). CI's `s3` and `gcs` jobs set
  them. Those variables also add `s3`
  and `gcs` to `backends` (`pkg/storage/backends_test.go`), each test under a
  fresh key prefix that it clears afterwards; `testBucketStorage`
  (`pkg/storage/bucket_test.go`) adds what is particular to buckets.
- The Postgres tests that need a database (`pkg/storage/postgres*_test.go`)
  run only when `REALM_POSTGRES_TEST_URL` is set; each gets a throwaway schema
  from `pkg/storage/pgtest`. The etcd tests (`pkg/storage/etcd_test.go`) run
  only when `REALM_ETCD_TEST_ENDPOINTS` (comma-separated client URLs) is set;
  each gets a throwaway key prefix from `pkg/storage/etcdtest`. The shared
  contract tests (`pkg/storage/conformance_test.go`) and the replica tests
  (`http/replicas_test.go`) run against whichever of the two is set. The
  webhooks' tests (`webhooks/backends_test.go`) run on every backend the
  variables above name.
- `make test-backends` runs the Postgres and etcd tests against servers
  `scripts/backends.sh` starts. Nothing here starts an S3 or a GCS: their
  tests run only in CI.
