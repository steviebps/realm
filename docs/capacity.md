# Stream capacity

How many watch streams one realm server holds, what each change costs to
send to them, and what it costs when they all reconnect at once. The numbers
come from a load test run on one machine. Use them to size a server
and to choose what to build next, not as a benchmark.

To measure your own machine, run `go run ./scripts/capacity`. It takes about
two minutes and prints the tables below.

## Summary

Most of what a stream costs depends on how its client reaches realm:

| clients reach realm | memory / stream | CPU / stream, per change | CPU / reconnect |
|---|---:|---:|---:|
| over HTTP/2, through a proxy that shares connections | 23 KiB | 32 to 61 µs | 130 to 170 µs |
| over HTTP/2, each on its own connection | 75 to 85 KiB | 36 to 78 µs | 600 to 650 µs |
| over HTTP/1.1, through a proxy that terminates TLS | 42 KiB | 22 to 40 µs | 125 to 155 µs |

Each range runs from a chamber of 20 flags to one of 200.

- **A change reaches 10,000 streams** in 0.1 s (20 flags) to 0.3 s (200).
- **Memory hardly depends on the chamber.** Streams share each flag's encoded
  value, and keep a hash of what they last sent in place of a copy.
- **Share HTTP/2 connections where you can.** A proxy that does takes a third
  of the memory of clients that connect directly, and a quarter of the CPU
  when they reconnect, whether or not it speaks TLS to realm. One that speaks
  HTTP/2 and does not share takes more memory than over HTTP/1.1 (see
  [Through real proxies](#through-real-proxies)).
- **Every cost grows in a straight line** from 1,000 to 10,000 streams, so
  the figures above can be scaled to larger servers.
- **`maxStreams`:** the default of 10,000 takes 0.4 to 1.1 GiB of memory,
  depending on how clients reach the server (see
  [Sizing a server](#sizing-a-server)).

## Method

Each run used a fresh realm server with bigcache storage, as `--dev` has,
and authentication off. For each number of streams, the load test:

1. **Storm:** opens every stream at once against that fresh server, as
   clients do when they reconnect after a deploy or a crash. A connection
   that fails is tried again the way realm's SDKs do it: after half a
   second to a second, doubling each time. The run waits until every
   stream has received its first event.
2. **Idle:** waits a second, then forces garbage collection and returns
   freed memory to the OS. It compares the server's memory with what the
   server held before the streams opened.
3. **Fan-out:** makes five writes. Each write changes one flag's default,
   so every stream's values change and every stream gets an event. The
   test waits until every stream has received each write. The tables
   give the median of the five writes, and the server's memory after them,
   garbage included.

Evaluation streams (`POST /v1/evaluate/<path>?watch=true`) are what browsers
open, each stream for its own key. Chamber streams
(`GET /v1/chambers/<path>?watch=true`) are what server SDKs open.

The streams were opened in these ways:

- **HTTP/2, 100 each:** realm terminates TLS, and 100 streams share each
  connection, as behind a proxy that speaks HTTP/2 to realm.
- **HTTP/2, 1 each:** realm terminates TLS, and each stream has its own
  connection, as browsers and SDKs that connect directly do. (A browser's
  tabs share one.)
- **HTTP/2 without TLS, 100 each or 1 each:** as behind a proxy that
  terminates TLS, and shares connections or does not.
- **HTTP/1.1:** without TLS, each stream on its own connection, as behind a
  proxy that terminates TLS and speaks HTTP/1.1 to realm.

The chamber has 20 flags (some runs use 200). Its flags mix all three
types. A quarter of them have a targeting rule no context matches, and
another quarter have a 50% rollout by key.

The server was realm's own, in a process of its own, plus a localhost-only
listener that reported its heap, goroutine stacks, and CPU time and served
`pprof`. The client measured the rest from the wire: when each stream
received each event, and the bytes it read.

**Caveats.**

- **The machine:** a cloud VM with 4 cores (Intel Xeon, 2.1 GHz) and 16 GiB
  of memory, running Linux and Go 1.27.5. The server and the load test ran
  on it together, over loopback, and shared its CPUs. So every time in the
  tables is an upper bound.
- **CPU varies** by up to a third from one run to the next on this machine.
  Memory varies by a few percent.
- **RSS leaves out kernel socket buffers,** which took about 4 KiB for each
  connection, and which a container's memory limit may count.
- **Each TLS connection paid a full handshake.** Browsers resume theirs when
  they can, which costs less.

## Results

### Idle streams

| chamber | connections | streams | heap / stream | stacks / stream | RSS / stream | server RSS |
|---|---|---:|---:|---:|---:|---:|
| 20 flags | HTTP/2, 100 each | 1,000 | 12.5 KiB | 8.4 KiB | 24.8 KiB | 69 MiB |
| 20 flags | HTTP/2, 100 each | 5,000 | 12.4 KiB | 8.3 KiB | 23.3 KiB | 159 MiB |
| 20 flags | HTTP/2, 100 each | 10,000 | 12.4 KiB | 8.3 KiB | 23.7 KiB | 277 MiB |
| 20 flags, chamber streams | HTTP/2, 100 each | 10,000 | 11.6 KiB | 8.3 KiB | 22.9 KiB | 269 MiB |
| 200 flags | HTTP/2, 100 each | 10,000 | 14.1 KiB | 8.3 KiB | 22.7 KiB | 266 MiB |
| 20 flags | HTTP/2 without TLS, 100 each | 10,000 | 12.4 KiB | 8.2 KiB | 23.2 KiB | 271 MiB |
| 200 flags | HTTP/2 without TLS, 100 each | 10,000 | 14.1 KiB | 8.2 KiB | 22.7 KiB | 266 MiB |
| 20 flags | HTTP/2 without TLS, 1 each | 10,000 | 31.5 KiB | 20.9 KiB | 56.9 KiB | 601 MiB |
| 20 flags | HTTP/2, 1 each | 10,000 | 30.3 KiB | 32.0 KiB | 73.5 KiB | 763 MiB |
| 200 flags | HTTP/2, 1 each | 10,000 | 40.2 KiB | 32.1 KiB | 83.9 KiB | 864 MiB |
| 20 flags | HTTP/1.1 | 10,000 | 19.4 KiB | 18.0 KiB | 40.9 KiB | 444 MiB |
| 200 flags | HTTP/1.1 | 10,000 | 21.0 KiB | 18.0 KiB | 42.5 KiB | 459 MiB |

### Fan-out of one write

The latency columns run from the moment the write is sent until each
stream has received its event.

| chamber | connections | streams | p50 | p99 | last stream | server CPU | CPU / stream | bytes / stream | RSS after the writes |
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|
| 20 flags | HTTP/2, 100 each | 1,000 | 10 ms | 14 ms | 15 ms | 35 ms | 35 µs | 913 | 78 MiB |
| 20 flags | HTTP/2, 100 each | 5,000 | 36 ms | 65 ms | 68 ms | 173 ms | 35 µs | 913 | 200 MiB |
| 20 flags | HTTP/2, 100 each | 10,000 | 66 ms | 118 ms | 120 ms | 325 ms | 32 µs | 913 | 356 MiB |
| 20 flags, chamber streams | HTTP/2, 100 each | 10,000 | 64 ms | 121 ms | 121 ms | 304 ms | 30 µs | 1,653 | 276 MiB |
| 200 flags | HTTP/2, 100 each | 10,000 | 106 ms | 208 ms | 216 ms | 557 ms | 56 µs | 8,847 | 384 MiB |
| 20 flags | HTTP/2 without TLS, 100 each | 10,000 | 69 ms | 127 ms | 128 ms | 349 ms | 35 µs | 913 | 348 MiB |
| 200 flags | HTTP/2 without TLS, 100 each | 10,000 | 106 ms | 210 ms | 216 ms | 608 ms | 61 µs | 8,847 | 399 MiB |
| 20 flags | HTTP/2 without TLS, 1 each | 10,000 | 70 ms | 137 ms | 138 ms | 359 ms | 36 µs | 913 | 699 MiB |
| 20 flags | HTTP/2, 1 each | 10,000 | 76 ms | 137 ms | 139 ms | 360 ms | 36 µs | 913 | 882 MiB |
| 200 flags | HTTP/2, 1 each | 10,000 | 141 ms | 264 ms | 272 ms | 779 ms | 78 µs | 8,847 | 1,044 MiB |
| 20 flags | HTTP/1.1 | 10,000 | 41 ms | 73 ms | 73 ms | 217 ms | 22 µs | 920 | 449 MiB |
| 200 flags | HTTP/1.1 | 10,000 | 77 ms | 131 ms | 132 ms | 400 ms | 40 µs | 8,855 | 504 MiB |

- **Bytes** leave out HTTP/2's framing and TLS, and include HTTP/1.1's chunk
  framing.
- **When nothing is shared:** with 1,000 streams, each on a chamber of its
  own, a change cost 104 µs per stream with 20 flags and 497 µs with 200.
  That includes reading and merging 1,000 chambers, where streams of one
  chamber share the work.
- **An outlier, not seen here:** in an earlier test on a laptop, one write
  took 5.2 s to reach every stream. Its cause is not known.

### Reconnect storm

| chamber | connections | streams | p50 opened | p99 opened | all opened | server CPU | CPU / stream | peak RSS |
|---|---|---:|---:|---:|---:|---:|---:|---:|
| 20 flags | HTTP/2, 100 each | 1,000 | 51 ms | 74 ms | 74 ms | 166 ms | 166 µs | 71 MiB |
| 20 flags | HTTP/2, 100 each | 5,000 | 197 ms | 308 ms | 308 ms | 738 ms | 148 µs | 165 MiB |
| 20 flags | HTTP/2, 100 each | 10,000 | 412 ms | 587 ms | 588 ms | 1.3 s | 134 µs | 294 MiB |
| 20 flags, chamber streams | HTTP/2, 100 each | 10,000 | 317 ms | 463 ms | 464 ms | 1.2 s | 117 µs | 294 MiB |
| 200 flags | HTTP/2, 100 each | 10,000 | 412 ms | 668 ms | 674 ms | 1.6 s | 161 µs | 291 MiB |
| 20 flags | HTTP/2 without TLS, 100 each | 10,000 | 330 ms | 499 ms | 500 ms | 1.3 s | 129 µs | 279 MiB |
| 200 flags | HTTP/2 without TLS, 100 each | 10,000 | 437 ms | 721 ms | 724 ms | 1.7 s | 169 µs | 279 MiB |
| 20 flags | HTTP/2 without TLS, 1 each | 10,000 | 935 ms | 1.1 s | 1.1 s | 2.4 s | 238 µs | 609 MiB |
| 20 flags | HTTP/2, 1 each | 10,000 | 3.1 s | 3.6 s | 3.6 s | 6.0 s | 598 µs | 817 MiB |
| 200 flags | HTTP/2, 1 each | 10,000 | 3.1 s | 3.8 s | 3.8 s | 6.5 s | 648 µs | 904 MiB |
| 20 flags | HTTP/1.1 | 10,000 | 290 ms | 1.3 s | 1.3 s | 1.3 s | 126 µs | 445 MiB |
| 200 flags | HTTP/1.1 | 10,000 | 378 ms | 1.3 s | 1.3 s | 1.5 s | 154 µs | 461 MiB |

Every stream opened at its first try.

### Through real proxies

The load test does not make this comparison. 500 clients, each on its own
connection to the proxy, held evaluation streams of 200 flags, and the proxy
spoke to realm without TLS:

| proxy | to realm | connections to realm | server RSS |
|---|---|---:|---:|
| Caddy | HTTP/1.1 | 529 | 63 MiB |
| Caddy | HTTP/2 | 3 | 58 MiB |
| HAProxy 2.8 | HTTP/1.1 | 501 | 63 MiB |
| HAProxy 2.8 | HTTP/2 | 501 | 80 MiB |
| HAProxy 2.8, `http-reuse always` | HTTP/2 | 9 | 57 MiB |

The guide says [how to set each proxy up](guide/production.md#behind-a-proxy).

Clients that stopped reading did not hold up the others that shared their
connections: 60 changes of 0.4 MB each reached 100 streams within 0.12 s, beside
20 clients that read nothing.

## Where the cost goes

These figures come from heap and CPU profiles taken while 5,000 streams
were open over HTTP/2, 100 to a connection. The CPU profiles covered 25
writes.

**Memory.** With 20 flags, a stream's 21 KiB of heap and stacks breaks
down as follows:

- **8 KiB of stack** for the stream's own goroutine.
- **4 KiB for net/http's write buffer,** which it keeps for as long as a
  response is open.
- **About 2 KiB of request and response headers.**
- **The rest:** the evaluation context, timers, and the logger.

With 200 flags a stream also keeps 1.6 KiB that says which rule served each
flag, for `realm.flag.evaluations`.

A connection of its own adds 50 to 60 KiB: two more goroutines, TLS's state
and buffers, and HTTP/2's header tables.

**CPU of a change:**

| | 20 flags | 200 flags |
|---|---:|---:|
| The connection's goroutine, which orders the streams' frames | 23% | 24% |
| Encrypting and sending the frames | 15% | 13% |
| Evaluating the flags and putting the event together | 14% | 28% |
| Garbage collection | under 1% | 1% |

Most of the rest is waking each stream's goroutine and passing its event to
the connection's.

## Sizing a server

Budget for a server while changes go out, not for an idle one. These figures
are for 200 flags, and include the server's base of about 50 MiB and the
kernel's socket buffers:

| clients reach realm | memory / stream | streams / GiB |
|---|---:|---:|
| over HTTP/2, through a proxy that shares connections | 40 KiB | 25,000 |
| over HTTP/1.1, through a proxy that terminates TLS | 55 KiB | 18,000 |
| over HTTP/2, each on its own connection | 110 KiB | 9,000 |

Add each evaluation stream's context: a few KiB for a handful of
attributes, and up to about 40 KiB for one of the 8 KiB allowed that holds
hundreds of tiny ones.

Set `maxStreams` to match. Evaluation streams may take at most three
quarters of it, so browsers get 7,500 of the default 10,000.

The table below scales the figures for 200 flags in a straight line to
larger servers, for streams that share HTTP/2 connections and for streams
that do not:

| streams | memory (shared / not) | CPU per change (shared / not) | CPU when all reconnect (shared / not) |
|---:|---:|---:|---:|
| 10,000 | 0.4 / 1.1 GiB | 0.6 / 0.8 s | 1.6 / 6.5 s |
| 50,000 | 1.9 / 5.3 GiB | 2.8 / 3.9 s | 8 / 32 s |
| 100,000 | 3.8 / 10.6 GiB | 5.6 / 7.8 s | 16 / 65 s |

The server spreads that CPU over its cores. So on 8 cores, a change
reaches 100,000 streams in about a second.

Four settings help a server that holds many streams:

- **Have your proxy speak HTTP/2 to realm,** and share the connections (see
  [Behind a proxy](guide/production.md#behind-a-proxy)). realm takes up to 250
  streams on one connection.
- **Set `GOMEMLIMIT`** a little below the container's memory limit, as a
  safety net. The garbage collector then works harder near the limit instead
  of letting the container be killed. It does not replace memory: with 10,000
  streams of 200 flags on connections of their own, a limit of 900 MiB kept
  the server under 1 GiB, and made a change cost four times the CPU.
- **On Linux, keep `net.core.somaxconn`** (4096 by default) at least as
  high as the connections one server may take in a second.
- **Keep the shutdown drain** (see [Run in production](guide/production.md)). It
  spreads a deploy's reconnects over 15 seconds.

## `DefaultMaxStreams`

**Keep it at 10,000.**

- **Memory:** 10,000 streams fit a 1 GiB container behind a proxy, and when
  each has its own connection and the chamber has 20 flags (898 MiB at most,
  held to that limit). With 200 flags and a connection each, they reach the
  limit: give the server 1.25 GiB, or lower `maxStreams`.
- **Time:** a change reaches them all in 0.1 to 0.3 s.
- **Storms:** all of them reconnecting at once costs 1.3 to 6.5
  CPU-seconds.

A higher default could get small installs killed for running out of
memory. Refusing streams with 503 fails better, because those clients poll
instead. Raising the cap is a sizing decision for each install.

## What to build next

1. **Sending only the flags that changed** (delta events).
   - **What it would save:** bytes, above all. Every change still sends every
     flag: 0.9 KB per stream at 20 flags and 8.8 KB at 200, although a change
     usually touches one flag. At 200 flags it would also save up to about
     half of a change's CPU, the difference from 20 flags. It would save no
     memory, as streams keep no payload.
   - **When:** for large chambers, or where bandwidth is what runs out.
2. **Resuming streams after a reconnect.** Subtree streams do, because each
   would otherwise send thousands of views again (see
   [Resuming a stream](design/subtree.md#resuming-a-stream)). The streams
   measured here hold one view each, and send it again.
   - **What it would save:** when nothing has changed, the first event, which
     costs about what a change costs per stream. That is a quarter to a third
     of a reconnect on a shared connection, and about a tenth on a connection
     of its own.
   - **How often that happens:** reconnects are rare in steady state.
     Each stream reconnects once every 20 to 25 minutes, so 10,000
     streams make about 7 reconnects a second, which is a few
     milliseconds of CPU each second. A deploy's drain spreads its
     reconnects over 15 seconds.
3. **A relay mode** is not needed for capacity.
   - **Scaling:** a server's cost grows in a straight line with its
     streams. Each replica on Postgres or etcd reads a change once and
     sends it to its own streams, so adding replicas adds capacity.
   - **At a million browser streams:** 20 to 100 replicas, at 10,000 to
     50,000 streams each, each holding one connection to the change feed.
   - **What a relay would be for:** bringing evaluations closer to
     distant users, and keeping streams off the origin. These numbers
     measure neither.
