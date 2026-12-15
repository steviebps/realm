# Stream capacity

How many watch streams one realm server holds, what each change costs to
send to them, and what it costs when they all reconnect at once. The numbers
come from `scripts/streamload`, run on one laptop. Use them to size a server
and to choose what to build next, not as a benchmark.

## Summary

- **Memory.** An idle stream takes about **46 KiB** of the server's
  memory when its chamber has 20 flags, and about **70 KiB** with 200. With
  10,000 streams, the server uses 0.5 GiB (20 flags) or 0.7 GiB (200).
- **A change** costs **40 µs** of CPU per evaluation stream with 20 flags,
  and **260 µs** with 200. At 10,000 streams it reaches the last one in
  **0.1 s** (20 flags) or **0.5 s** (200).
- **A reconnect storm** costs **170 µs** of CPU per stream with 20 flags,
  and **435 µs** with 200. 10,000 streams reopened at once took 2 to 4.5
  seconds on this machine.
- **Every cost grows in a straight line** from 1,000 to 10,000 streams, so
  the figures above can be scaled to larger servers.
- **`maxStreams`:** keep the default of 10,000. Allow about 10,000 streams
  for each GiB of memory a server has (see [Sizing a server](#sizing-a-server)).
- **Next:** send only the flags that changed (delta events). The case for
  that, and for the alternatives, is in [What to build next](#what-to-build-next).

## Method

`scripts/streamload` starts a fresh realm server for each run. The server
uses bigcache storage, as `--dev` does, with authentication off. For each
number of streams, the harness:

1. **Storm:** opens every stream at once against that fresh server, as
   clients do when they reconnect after a deploy or a crash. A connection
   that fails is tried again the way realm's SDKs do it: after half a
   second to a second, doubling each time. The run waits until every
   stream has received its first event.
2. **Idle:** waits 5 seconds, then forces garbage collection and returns
   freed memory to the OS. It compares the server's memory with what the
   server held before the streams opened.
3. **Fan-out:** makes five writes. Each write changes one flag's default,
   so every stream's values change and every stream gets an event. The
   harness waits until every stream has received each write. The tables
   give the median of the five writes.

Evaluation streams (`POST /v1/evaluate/<path>?watch=true`) are what browsers
open, each stream for its own key. Chamber streams
(`GET /v1/chambers/<path>?watch=true`) are what server SDKs open. Each
stream has its own connection.

The chamber has 20 flags (one run uses 200). Its flags mix all three
types. A quarter of them have a targeting rule no context matches, and
another quarter have a 50% rollout by key.

The server is the harness program run a second time, as realm. It also
listens on a localhost-only port, where it reports its heap, goroutine
stacks, RSS, and CPU time (from `getrusage`) and serves `pprof`. The
harness reads everything on the client side from the wire: when each
stream received each event, and the bytes each connection read.

**Caveats.**

- **The machine:** an Apple M1 Pro with 10 cores and 16 GiB of memory,
  running macOS and Go 1.27.5. The server and the harness ran on it
  together, over loopback, and shared its CPUs. So every time in the
  tables is an upper bound.
- **Plain HTTP/1.1.** If realm terminates TLS itself, each connection
  needs more memory and each reconnect pays a handshake. A load balancer
  that terminates TLS changes neither.
- **RSS leaves out kernel socket buffers.**
- **The write call is costly on this machine.** On macOS loopback, the
  `write(2)` call costs about 30 µs and takes most of a change's CPU (see
  [Where the cost goes](#where-the-cost-goes)). Not measured on Linux.
- **The listen backlog is small.** macOS's backlog (`kern.ipc.somaxconn`)
  is 128. In a storm, macOS refused some connections, and their clients
  tried again a second later. That retry wait is most of each storm's
  wall time.

## Results

### Idle streams

| chamber | streams | heap / stream | stacks / stream | RSS / stream | server RSS |
|---|---:|---:|---:|---:|---:|
| 20 flags | 1,000 | 21.9 KiB | 18.4 KiB | 48.1 KiB | 91 MiB |
| 20 flags | 5,000 | 21.7 KiB | 18.1 KiB | 46.4 KiB | 270 MiB |
| 20 flags | 10,000 | 21.7 KiB | 18.3 KiB | 45.8 KiB | 491 MiB |
| 20 flags, chamber streams | 10,000 | 19.3 KiB | 18.2 KiB | 46.2 KiB | 495 MiB |
| 200 flags | 10,000 | 38.5 KiB | 19.7 KiB | 70.3 KiB | 730 MiB |

Each stream has two goroutines.

### Fan-out of one write

The latency columns run from the moment the write is sent until each
stream has received its event.

| chamber | streams | p50 | p99 | last stream | server CPU | CPU / stream | bytes | bytes / stream |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| 20 flags | 1,000 | 14 ms | 23 ms | 23 ms | 82 ms | 82 µs | 0.9 MiB | 896 |
| 20 flags | 5,000 | 39 ms | 51 ms | 51 ms | 263 ms | 53 µs | 4.3 MiB | 896 |
| 20 flags | 10,000 | 62 ms | 95 ms | 96 ms | 443 ms | 44 µs | 8.5 MiB | 896 |
| 20 flags, chamber streams | 10,000 | 58 ms | 90 ms | 90 ms | 350 ms | 35 µs | 15.8 MiB | 1,655 |
| 200 flags | 10,000 | 252 ms | 463 ms | 472 ms | 2.6 s | 259 µs | 84 MiB | 8,822 |

- **Marginal cost:** from 1,000 to 10,000 evaluation streams, each extra
  stream costs about 40 µs of CPU, on top of about 40 ms per write.
- **Noise:** CPU varied by about 30% from one write to the next.
- **Bytes** count what the connections carried, chunk framing included,
  plus the few heartbeats (9 bytes each) that fell inside a write's window.
- **An outlier:** the first write of the 200-flag run took 5.2 s to reach
  every stream. No other write came close.

### Reconnect storm

| chamber | streams | p50 opened | p99 opened | all opened | server CPU | CPU / stream | peak RSS |
|---|---:|---:|---:|---:|---:|---:|---:|
| 20 flags | 1,000 | 51 ms | 619 ms | 1.0 s | 173 ms | 173 µs | 91 MiB |
| 20 flags | 5,000 | 265 ms | 412 ms | 1.3 s | 850 ms | 170 µs | 270 MiB |
| 20 flags | 10,000 | 650 ms | 1.7 s | 2.0 s | 1.7 s | 175 µs | 491 MiB |
| 20 flags, chamber streams | 10,000 | 656 ms | 1.3 s | 1.7 s | 1.7 s | 167 µs | 495 MiB |
| 200 flags | 10,000 | 1.1 s | 3.4 s | 4.4 s | 4.4 s | 435 µs | 850 MiB |

Every stream opened. The tries that failed along the way were connections
refused by macOS's listen backlog: 17 to 2,000 per run.

## Where the cost goes

These figures come from heap and CPU profiles taken while 5,000 streams
were open (`-hold`, then `go tool pprof`). The CPU profiles covered 30
writes.

**Memory.** With 20 flags, a stream's 40 KiB of heap and stacks breaks
down as follows:

- **~18 KiB of goroutine stacks:** the stream's own goroutine, and the one
  net/http runs to notice when a client leaves.
- **~10 KiB of net/http's connection buffers:** 4 KiB to read, 4 KiB to
  write, and 2 KiB for chunking.
- **~3 KiB of request and response headers.**
- **About 1.5 KiB** for the map behind `realm.flag.evaluations`, which
  records the rule that served each flag.
- **The rest:** timers, contexts, and the logger.

With 200 flags, two of these grow with the chamber:

- **The last payload sent,** about 9 KB. The stream keeps it to compare
  with the next payload, so it can skip one that has not changed.
- **The map of rules,** to about 10 KiB.

**CPU of a change, 20 flags:**

- **61%:** `write(2)`, one call for each stream.
- **9%:** garbage collection.
- **About 9%:** waking every stream's goroutine (scheduler and locks).
- **4%:** JSON.
- **About 1%:** evaluation.

Chamber streams share one encoded payload for each change, and still cost
35 µs per stream. So with streams on separate connections, one write per
stream is the least a change can cost.

**CPU of a change, 200 flags:**

- **54%:** `write(2)`. An 8.8 KB event takes several calls to send,
  because net/http writes it through 2 KiB and 4 KiB buffers.
- **15%:** JSON.
- **10%:** garbage collection.
- **4%:** formatting the event.
- **3%:** evaluation.

## Sizing a server

A server needs memory for its base and for each stream:

- **Base:** about 50 MiB.
- **Each stream:** about 46 KiB with 20 flags, 70 KiB with 200.

To leave room for garbage collection, budget about 100 KiB per stream.
That comes to **about 10,000 streams per GiB of memory**. Set `maxStreams`
to match. Evaluation streams may take at most three quarters of it, so
browsers get 7,500 of the default 10,000.

The table below scales the measured figures in a straight line to larger
servers:

| streams | memory (20 flags / 200) | CPU per change (20 / 200) | CPU when all reconnect (20 / 200) |
|---:|---:|---:|---:|
| 10,000 | 0.5 / 0.7 GiB | 0.4 / 2.6 s | 1.7 / 4.4 s |
| 50,000 | 2.3 / 3.5 GiB | 2 / 13 s | 9 / 22 s |
| 100,000 | 4.5 / 7 GiB | 4 / 26 s | 18 / 44 s |

The server spreads that CPU over its cores. So on 8 cores, a change with
20 flags reaches 100,000 streams in about half a second.

Three settings help a server that holds many streams:

- **Set `GOMEMLIMIT`** a little below the container's memory limit. The
  garbage collector then works harder near the limit instead of letting
  the container be killed.
- **On Linux, keep `net.core.somaxconn`** (4096 by default) at least as
  high as the reconnects one server may take in a second.
- **Keep the shutdown drain** (see the README's "Run in production"). It
  spreads a deploy's reconnects over 15 seconds.

## `DefaultMaxStreams`

**Keep it at 10,000.**

- **Memory:** 10,000 streams are about 0.5 GiB with 20 flags, and 0.7 to
  0.85 GiB with 200, so they fit a 1 GiB container.
- **Time:** a change reaches them all in 0.1 to 0.5 s.
- **Storms:** all of them reconnecting at once costs 2 to 4.4
  CPU-seconds.

A higher default could get small installs killed for running out of
memory. Refusing streams with 503 fails better, because those clients poll
instead. Raising the cap is a sizing decision for each install, at about
10,000 streams per GiB.

## What to build next

The three candidates were resuming streams with `Last-Event-ID`, sending
only the flags that changed (delta events), and a relay mode that follows
an upstream realm. **The numbers point to delta events first.**

1. **Delta events.**
   - **What a change costs now:** every change sends every flag to every
     stream, so its cost grows with the chamber. At 20 flags that is
     44 µs and 896 bytes per stream; at 200 flags, 259 µs and 8.8 KB.
     That is six times the CPU and ten times the bytes, although a change
     usually touches one flag.
   - **What sending only the changed flags would save:** a change would
     cost about one small write per stream, the floor measured with
     chamber streams, however large the chamber. Its bytes would drop to
     about one flag's.
   - **Memory too:** a stream could keep its values, or a hash of them,
     instead of the last full payload.
   - **When:** it would pay off on every change at every install, and
     more as chambers grow.
2. **Resuming with `Last-Event-ID`.**
   - **What it would save:** a reconnect costs 170 to 435 µs. When nothing
     has changed, resuming saves the first event, which costs about what
     a change costs per stream. That is a quarter of a reconnect at 20
     flags and more than half at 200.
   - **How often that happens:** reconnects are rare in steady state.
     Each stream reconnects once every 20 to 25 minutes, so 10,000
     streams make about 7 reconnects a second, which is a few
     milliseconds of CPU each second. A deploy's drain spreads its
     reconnects over 15 seconds.
   - **When:** resuming pays off mostly after a crash, when every client
     reconnects within about a second. So it comes second.
3. **A relay mode** is not needed for capacity.
   - **Scaling:** a server's cost grows in a straight line with its
     streams. Each replica on Postgres or etcd reads a change once and
     sends it to its own streams, so adding replicas adds capacity.
   - **At a million browser streams:** 20 to 100 replicas, at 10,000 to
     50,000 streams each, each holding one connection to the change feed.
   - **What a relay would be for:** bringing evaluations closer to
     distant users, and keeping streams off the origin. These numbers
     measure neither.

## Reproduce

From the repository's root, one run at a time:

```bash
go run ./scripts/streamload -streams 1000,5000,10000
go run ./scripts/streamload -kind chamber -streams 10000
go run ./scripts/streamload -flags 200 -streams 10000
```

- **Memory:** at 10,000 streams, the server takes about 0.5 GiB and the
  harness 0.2 GiB.
- **Profiling:** `-hold` keeps a run's streams open until it is
  interrupted, and prints where to point `go tool pprof`.
- **All options:** `go run ./scripts/streamload -h`.
