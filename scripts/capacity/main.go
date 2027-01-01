//go:build unix

// Command capacity measures how many watch streams one realm server holds,
// what each change costs to send to them, and what it costs when they all
// reconnect at once. It prints the tables of docs/capacity.md, which says
// what each run does and what the numbers mean:
//
//	go run ./scripts/capacity
//
// With any flag, it makes one run as the flags describe instead:
//
//	go run ./scripts/capacity -streams 5000 -flags 200 -kind chamber
//
// The server is a process of its own, which runs the realm CLI's server
// command on bigcache storage, so its memory and CPU time are measured apart
// from those of the streams' clients. Both run on this machine and share its
// CPUs, so run nothing else meanwhile. Each stream takes a file descriptor in
// each process, and a local port.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// run is one run of the load test: what it opens, and how often it writes.
type run struct {
	// streams is how many streams it opens.
	streams int
	// flags is how many flags each stream's chamber has.
	flags int
	// kind is what the streams are of: evalStreams or chamberStreams.
	kind string
	// proto is what the streams are opened over: http1, http2, or h2c.
	proto string
	// perConn is how many streams share each HTTP/2 connection. Over HTTP/1.1
	// each stream has its own.
	perConn int
	// writes is how many changes are made, one after another.
	writes int
	// settle is how long the server is left alone before its idle memory is
	// measured, and between writes.
	settle time.Duration
	// profiles, when not empty, is the directory the server's heap profile
	// (streams idle) and CPU profile (during the writes) are written to.
	profiles string
}

const (
	evalStreams    = "evaluation"
	chamberStreams = "chamber"

	// http1 is HTTP/1.1 without TLS, as behind a proxy that terminates it.
	http1 = "h1"
	// http2 is HTTP/2 over TLS, which realm terminates.
	http2 = "h2"
	// h2c is HTTP/2 without TLS, as behind a proxy that terminates it.
	h2c = "h2c"

	// maxPerConn is how many streams net/http's server lets a client open on
	// one HTTP/2 connection. Opening another waits for one to end.
	maxPerConn = 250
)

// typical is the run that the documented ones vary, and that the command
// line's flags change.
func typical() run {
	return run{streams: 10_000, flags: 20, kind: evalStreams, proto: http2, perConn: 100, writes: 5, settle: time.Second}
}

// documented are the runs docs/capacity.md reports.
func documented() []run {
	with := func(change func(*run)) run {
		r := typical()
		change(&r)
		return r
	}
	return []run{
		with(func(r *run) { r.streams = 1_000 }),
		with(func(r *run) { r.streams = 5_000 }),
		typical(),
		with(func(r *run) { r.kind = chamberStreams }),
		with(func(r *run) { r.flags = 200 }),
		with(func(r *run) { r.proto = h2c }),
		with(func(r *run) { r.proto, r.flags = h2c, 200 }),
		with(func(r *run) { r.proto, r.perConn = h2c, 1 }),
		with(func(r *run) { r.perConn = 1 }),
		with(func(r *run) { r.perConn, r.flags = 1, 200 }),
		with(func(r *run) { r.proto = http1 }),
		with(func(r *run) { r.proto, r.flags = http1, 200 }),
	}
}

func main() {
	if os.Getenv(serveEnv) != "" {
		serve()
		return
	}
	// an interrupted run must still return, as that is what stops its server
	// and removes its files
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := runAll(ctx, os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "capacity:", err)
		os.Exit(1)
	}
}

// runAll makes the runs the command line asks for, and prints their tables
// to out.
func runAll(ctx context.Context, out io.Writer) error {
	own := typical()
	flag.IntVar(&own.streams, "streams", own.streams, "how many streams to open")
	flag.IntVar(&own.flags, "flags", own.flags, "how many flags each stream's chamber has")
	flag.StringVar(&own.kind, "kind", own.kind, "what the streams are of: evaluation or chamber")
	flag.StringVar(&own.proto, "proto", own.proto, "what the streams are opened over: h1 (HTTP/1.1 without TLS), h2 (HTTP/2 over TLS), or h2c (HTTP/2 without TLS)")
	flag.IntVar(&own.perConn, "perconn", own.perConn, "how many streams share each HTTP/2 connection; over HTTP/1.1 each has its own")
	flag.IntVar(&own.writes, "writes", own.writes, "how many changes to make")
	flag.StringVar(&own.profiles, "profiles", "", "directory to write the server's heap.pprof and cpu.pprof to")
	flag.Parse()

	runs := documented()
	if flag.NFlag() > 0 {
		runs = []run{own}
	}
	results := make([]result, 0, len(runs))
	for _, r := range runs {
		if err := r.check(); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "running %s\n", r)
		res, err := r.measure(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", r, err)
		}
		results = append(results, res)
	}
	printTables(out, results)
	return nil
}

func (r run) check() error {
	switch {
	case r.streams < 1, r.flags < 1, r.writes < 1, r.perConn < 1:
		return errors.New("-streams, -flags, -writes, and -perconn must be at least 1")
	case r.perConn > maxPerConn:
		return fmt.Errorf("-perconn %d: the server lets at most %d streams share a connection", r.perConn, maxPerConn)
	case r.kind != evalStreams && r.kind != chamberStreams:
		return fmt.Errorf("-kind %q: want %s or %s", r.kind, evalStreams, chamberStreams)
	case r.proto != http1 && r.proto != http2 && r.proto != h2c:
		return fmt.Errorf("-proto %q: want %s, %s, or %s", r.proto, http1, http2, h2c)
	}
	return nil
}

// String describes the run as the tables' first columns do.
func (r run) String() string {
	return fmt.Sprintf("%s, %s, %d streams", r.chamber(), r.connections(), r.streams)
}

// chamber describes the chamber and the streams of it.
func (r run) chamber() string {
	s := fmt.Sprintf("%d flags", r.flags)
	if r.kind == chamberStreams {
		s += ", chamber streams"
	}
	return s
}

// connections describes the connections the streams are opened on.
func (r run) connections() string {
	switch r.proto {
	case http1:
		return "HTTP/1.1"
	case h2c:
		return fmt.Sprintf("HTTP/2 without TLS, %d each", r.perConn)
	default:
		return fmt.Sprintf("HTTP/2, %d each", r.perConn)
	}
}

// printTables prints the tables of docs/capacity.md.
func printTables(out io.Writer, results []result) {
	const kib, mib = 1 << 10, 1 << 20
	fmt.Fprint(out, "### Idle streams\n\n"+
		"| chamber | connections | streams | heap / stream | stacks / stream | RSS / stream | server RSS |\n|---|---|---:|---:|---:|---:|---:|\n")
	for _, r := range results {
		fmt.Fprintf(out, "| %s | %s | %d | %.1f KiB | %.1f KiB | %.1f KiB | %.0f MiB |\n",
			r.run.chamber(), r.run.connections(), r.run.streams, r.perStream(r.idle.Heap-r.empty.Heap)/kib, r.perStream(r.idle.Stacks-r.empty.Stacks)/kib,
			r.perStream(r.idle.RSS-r.empty.RSS)/kib, r.idle.RSS/mib)
	}
	fmt.Fprint(out, "\n### Fan-out of one write\n\n"+
		"| chamber | connections | streams | p50 | p99 | last stream | server CPU | CPU / stream | bytes / stream | RSS after the writes |\n|---|---|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, r := range results {
		cpu := medianOf(r.writes, func(w write) float64 { return w.cpu })
		fmt.Fprintf(out, "| %s | %s | %d | %s | %s | %s | %s | %.0f µs | %.0f | %.0f MiB |\n",
			r.run.chamber(), r.run.connections(), r.run.streams,
			millis(medianOf(r.writes, func(w write) float64 { return w.p50 })),
			millis(medianOf(r.writes, func(w write) float64 { return w.p99 })),
			millis(medianOf(r.writes, func(w write) float64 { return w.last })),
			millis(cpu), r.perStream(cpu)*1e6,
			r.perStream(medianOf(r.writes, func(w write) float64 { return w.bytes })), r.written.RSS/mib)
	}
	fmt.Fprint(out, "\n### Reconnect storm\n\n"+
		"| chamber | connections | streams | p50 opened | p99 opened | all opened | server CPU | CPU / stream | peak RSS | refused |\n|---|---|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, r := range results {
		cpu := r.opened.CPU - r.empty.CPU
		fmt.Fprintf(out, "| %s | %s | %d | %s | %s | %s | %s | %.0f µs | %.0f MiB | %d |\n",
			r.run.chamber(), r.run.connections(), r.run.streams, millis(r.storm.p50), millis(r.storm.p99), millis(r.storm.last),
			millis(cpu), r.perStream(cpu)*1e6, r.opened.PeakRSS/mib, r.refused)
	}
}

// millis prints seconds as milliseconds.
func millis(seconds float64) string {
	return fmt.Sprintf("%.0f ms", seconds*1e3)
}
