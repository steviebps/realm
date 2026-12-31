---
name: add-storage-backend
description: Every place a new storage backend must be added in realm (beside file, boltdb, bigcache, gcs, s3, postgres, etcd) - the Storage interface, registration, the backend and contract test tables, and the options the server may log. Use when adding a backend to pkg/storage.
---

# Add a storage backend

`pkg/storage/CLAUDE.md` describes the package and how its backends' tests
run.

1. Implement `storage.Storage`.
2. Register it in `StorageOptions` (`pkg/storage/storage.go`), and in
   `SourcableStorageOptions` if it can be a cache source. List every option
   it reads in `optionNames` there: the server refuses any other.
3. Add it to `backends` in `pkg/storage/backends_test.go`.
4. A `Transactional` backend joins `transactionalBackends` in
   `pkg/storage/conformance_test.go`. One that several servers can share
   (`Transactional` and `Watchable`) joins `sharedBackends` there instead,
   so the shared contract tests hold it to what `Update` and the change
   feed need.
5. List its options that never hold a secret in `loggableOption`
   (`cmd/server.go`): the server's debug log masks every other option.
6. If its tests need a real server: a helper package beside
   `pkg/storage/pgtest` and `pkg/storage/etcdtest`, which skips a test when
   its environment variable is unset, and a job in
   `.github/workflows/ci.yml` that sets the variable, listed in `ci-ok`'s
   `needs`.
7. If several servers can share it: `sharedBackends` in
   `http/replicas_test.go` and `sharedOptions` in
   `webhooks/backends_test.go`.
8. The tables of backends in `docs/guide/server.md` ("Storage backends") and
   `docs/ARCHITECTURE.md`, and wherever else a search for an existing
   backend's name finds the backends listed.
