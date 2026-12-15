// Command streamload measures how many server-sent event streams one realm
// server holds, and what a change costs to fan out to them. For each number
// of streams it starts a fresh realm server (bigcache, as --dev has) and:
//
//  1. opens every stream at once, as clients reconnect after a deploy, and
//     waits until each has received its first event (the reconnect storm);
//  2. leaves them idle for -settle, then measures the server's memory
//     against what it held before they opened (idle streams);
//  3. makes -writes writes, each changing what every stream is sent, and
//     measures each until every stream has received it (fan-out).
//
// Run it from the repository's root, one run at a time:
//
//	go run ./scripts/streamload -streams 1000,5000,10000
//	go run ./scripts/streamload -kind chamber -streams 10000
//
// Evaluation streams (-kind eval, as browsers open) are
// POST /v1/evaluate/<path>?watch=true, each for a key of its own; chamber
// streams (-kind chamber, as server SDKs open) are
// GET /v1/chambers/<path>?watch=true. Each stream has a connection of its
// own: on macOS, raise nothing for 10,000 of them, but expect the reconnect
// storm to wait on the listen backlog (kern.ipc.somaxconn, 128).
//
// The server is this program run again as realm, with a listener on
// localhost that reports its memory and CPU time (GET /stats) and serves Go's
// profiles, so that, with -hold keeping a run's streams open,
//
//	go tool pprof http://127.0.0.1:<port>/debug/pprof/heap
//
// shows what they hold. The server and this program share the machine's
// CPUs, so the times measured are upper bounds. docs/capacity.md has the
// method and the numbers.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"time"
)

// chamberPath is the chamber the streams watch.
const chamberPath = "/streamload/"

// options are what a run measures.
type options struct {
	kind    string
	flags   int
	writes  int
	settle  time.Duration
	timeout time.Duration
	hold    bool
}

func main() {
	if addr := os.Getenv(statsEnv); addr != "" {
		serve(addr)
		return
	}
	var opts options
	flag.StringVar(&opts.kind, "kind", "eval", "the streams to open: eval (evaluation streams, as browsers open) or chamber (chamber streams, as server SDKs open)")
	sizes := flag.String("streams", "1000,5000,10000", "the numbers of streams to measure, comma-separated, each against a fresh server")
	flag.IntVar(&opts.flags, "flags", 20, "the flags of the chamber the streams watch")
	flag.IntVar(&opts.writes, "writes", 5, "the writes fanned out to the streams")
	flag.DurationVar(&opts.settle, "settle", 5*time.Second, "how long the streams are idle before the server's memory is measured")
	flag.DurationVar(&opts.timeout, "timeout", 3*time.Minute, "how long to wait for every stream to open, or to receive a write")
	flag.BoolVar(&opts.hold, "hold", false, "keep each run's streams open until interrupted, to profile the server")
	flag.Parse()
	if opts.kind != "eval" && opts.kind != "chamber" {
		fatal(fmt.Errorf("-kind %q: want eval or chamber", opts.kind))
	}
	if opts.flags < 1 || opts.writes < 1 {
		fatal(errors.New("-flags and -writes must be at least 1"))
	}
	var ns []int
	for s := range strings.SplitSeq(*sizes, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || n < 1 {
			fatal(fmt.Errorf("-streams: %q is not a number of streams", s))
		}
		ns = append(ns, n)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var results []result
	for _, n := range ns {
		if ctx.Err() != nil {
			// interrupted (as -hold ends): report what was measured
			break
		}
		res, err := measure(ctx, opts, n)
		if err != nil {
			fatal(fmt.Errorf("%d streams: %w", n, err))
		}
		results = append(results, res)
	}
	report(os.Stdout, opts, results)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "streamload:", err)
	os.Exit(1)
}

// result is what one run measured.
type result struct {
	streams    int
	maxStreams int
	// failed counts the streams that never received their first event;
	// retries the tries that failed, by why.
	failed  int64
	retries map[string]int
	// opened is how long after the storm began each stream received its
	// first event; stormCPU the server's CPU time until the last did.
	opened   []time.Duration
	stormCPU time.Duration
	// base is the server before the streams opened, idle once they had been
	// idle for options.settle, both with garbage collected; harness is this
	// program then.
	base, idle, harness stats
	writes              []write
}

// write is what one write cost to fan out.
type write struct {
	// received is how long after the write was sent each stream received it.
	received []time.Duration
	cpu      time.Duration
	// bytes counts what the streams read, events and their framing.
	bytes int64
}

// measure opens n streams against a fresh server and measures them.
func measure(ctx context.Context, opts options, n int) (res result, err error) {
	res = result{streams: n, maxStreams: maxStreamsFor(opts.kind, n)}
	progress("%d %s streams: starting a server (maxStreams %d)", n, opts.kind, res.maxStreams)
	srv, err := startServer(ctx, res.maxStreams)
	if err != nil {
		return res, err
	}
	f := newFleet(n, opts.writes)
	defer func() {
		// the server closes the connections first (see server.stop)
		srv.stop()
		f.close()
	}()
	if err := srv.put(ctx, chamberPath, chamber(opts.flags, 0)); err != nil {
		return res, err
	}
	if res.base, err = srv.stats(ctx, true); err != nil {
		return res, err
	}

	request := func(int) []byte { return chamberRequest(srv.addr, chamberPath) }
	if opts.kind == "eval" {
		request = func(i int) []byte { return evaluateRequest(srv.addr, chamberPath, "visitor-"+strconv.Itoa(i)) }
	}
	progress("opening %d streams at once", n)
	start := time.Now()
	f.open(srv.addr, request)
	if err := wait(ctx, f.settled, opts.timeout); err != nil {
		return res, fmt.Errorf("%d of %d streams opened: %w", f.opened.Load(), n, err)
	}
	after, err := srv.stats(ctx, false)
	if err != nil {
		return res, err
	}
	res.opened, res.stormCPU = f.latencies(0, start), after.CPU-res.base.CPU
	f.mu.Lock()
	res.retries = maps.Clone(f.retries)
	f.mu.Unlock()
	res.failed = f.failed.Load()
	progress("%d opened, the last after %s; %d failed; tries that failed: %s", len(res.opened), percentile(res.opened, 1).Round(time.Millisecond), res.failed, failures(res.retries))
	if len(res.opened) == 0 {
		return res, errors.New("no stream opened")
	}

	progress("idle for %s", opts.settle)
	if err := sleep(ctx, opts.settle); err != nil {
		return res, err
	}
	if res.idle, err = srv.stats(ctx, true); err != nil {
		return res, err
	}
	if res.harness, err = readStats(true); err != nil {
		return res, err
	}
	progress("server RSS %s, this program's %s", mib(res.idle.RSS), mib(res.harness.RSS))

	for k := 1; k <= opts.writes; k++ {
		before, err := srv.stats(ctx, false)
		if err != nil {
			return res, err
		}
		read := f.bytes()
		sent := time.Now()
		if err := srv.put(ctx, chamberPath, chamber(opts.flags, k)); err != nil {
			return res, err
		}
		if err := wait(ctx, f.done[k], opts.timeout); err != nil {
			return res, fmt.Errorf("write %d reached %d of %d streams: %w", k, f.got[k].Load(), len(res.opened), err)
		}
		// let the garbage the write made be collected before measuring
		if err := sleep(ctx, 250*time.Millisecond); err != nil {
			return res, err
		}
		after, err := srv.stats(ctx, false)
		if err != nil {
			return res, err
		}
		w := write{received: f.latencies(k, sent), cpu: after.CPU - before.CPU, bytes: f.bytes() - read}
		res.writes = append(res.writes, w)
		progress("write %d: every stream within %s, server CPU %s, %s read", k, percentile(w.received, 1).Round(time.Millisecond), w.cpu.Round(time.Millisecond), mib(uint64(w.bytes)))
	}

	if opts.hold {
		progress("holding %d streams of the server at %s; profile it with: go tool pprof http://%s/debug/pprof/heap (interrupt to end)", n, srv.addr, srv.statsAddr)
		<-ctx.Done()
	}
	return res, nil
}

// maxStreamsFor returns the maxStreams a server needs to hold n streams of
// kind: evaluation streams may take only three quarters of it (see
// broker.publicMax in http/broker.go).
func maxStreamsFor(kind string, n int) int {
	if kind != "eval" {
		return n
	}
	m := n
	for m-m/4 < n {
		m++
	}
	return m
}

// chamber returns the chamber the streams watch: flags flags of each type,
// some with a targeting rule that no context matches or a rollout to half
// of the keys. The first flag's value is release, so that each write
// changes what every stream is sent.
func chamber(flags, release int) []byte {
	rules := make(map[string]any, flags)
	for i := range flags {
		var f map[string]any
		var alt any
		switch i % 3 {
		case 0:
			f, alt = map[string]any{"type": "number", "value": i}, i+1
		case 1:
			f, alt = map[string]any{"type": "boolean", "value": false}, true
		case 2:
			f, alt = map[string]any{"type": "string", "value": "variant-a"}, "variant-b"
		}
		if i == 0 {
			f["value"] = release
		}
		switch i % 4 {
		case 1:
			// no context has a tier
			f["targeting"] = []any{map[string]any{"clauses": []any{map[string]any{"attribute": "tier", "op": "in", "values": []string{"gold"}}}, "value": alt}}
		case 2:
			f["targeting"] = []any{map[string]any{"rollout": map[string]any{"percentage": 50}, "value": alt}}
		}
		rules[fmt.Sprintf("flag-%02d", i)] = f
	}
	b, err := json.Marshal(map[string]any{"rules": rules})
	if err != nil {
		panic(err)
	}
	return b
}

// wait waits until c closes, for at most timeout.
func wait(ctx context.Context, c <-chan struct{}, timeout time.Duration) error {
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-c:
		return nil
	case <-t.C:
		return fmt.Errorf("timed out after %s", timeout)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// sleep waits for d, or until ctx is done.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func progress(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "%s "+format+"\n", append([]any{time.Now().Format("15:04:05")}, args...)...)
}

// report writes the results as markdown tables.
func report(w io.Writer, opts options, results []result) {
	fmt.Fprintf(w, "%s streams of a chamber of %d flags, bigcache storage; fan-out is the median of %d writes.\n\n", opts.kind, opts.flags, opts.writes)

	fmt.Fprintln(w, "Idle streams (after garbage collection):")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "| streams | heap / stream | stacks / stream | goroutines / stream | RSS / stream | server RSS | harness RSS |")
	fmt.Fprintln(w, "|---:|---:|---:|---:|---:|---:|---:|")
	for _, r := range results {
		n := float64(len(r.opened))
		fmt.Fprintf(w, "| %d | %s | %s | %.1f | %s | %s | %s |\n", len(r.opened),
			kib(perStream(r.idle.HeapAlloc, r.base.HeapAlloc, n)),
			kib(perStream(r.idle.StackInuse, r.base.StackInuse, n)),
			float64(r.idle.Goroutines-r.base.Goroutines)/n,
			kib(perStream(r.idle.RSS, r.base.RSS, n)),
			mib(r.idle.RSS), mib(r.harness.RSS))
	}

	fmt.Fprintln(w)
	fmt.Fprintln(w, "Reconnect storm (every stream opened at once against a fresh server):")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "| streams | maxStreams | p50 opened | p99 opened | all opened | server CPU | CPU / stream | peak RSS | failed | tries that failed |")
	fmt.Fprintln(w, "|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|")
	for _, r := range results {
		fmt.Fprintf(w, "| %d | %d | %s | %s | %s | %s | %s | %s | %d | %s |\n", r.streams, r.maxStreams,
			ms(percentile(r.opened, 0.5)), ms(percentile(r.opened, 0.99)), ms(percentile(r.opened, 1)),
			ms(r.stormCPU), us(r.stormCPU/time.Duration(len(r.opened))),
			mib(r.idle.MaxRSS), r.failed, failures(r.retries))
	}

	fmt.Fprintln(w)
	fmt.Fprintln(w, "Fan-out of one write (from sending it until each stream received it):")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "| streams | p50 | p99 | last stream | server CPU | CPU / stream | bytes | bytes / stream |")
	fmt.Fprintln(w, "|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, r := range results {
		var p50, p99, last, cpu []time.Duration
		var bytes []int64
		for _, wr := range r.writes {
			p50 = append(p50, percentile(wr.received, 0.5))
			p99 = append(p99, percentile(wr.received, 0.99))
			last = append(last, percentile(wr.received, 1))
			cpu = append(cpu, wr.cpu)
			bytes = append(bytes, wr.bytes)
		}
		n := len(r.opened)
		fmt.Fprintf(w, "| %d | %s | %s | %s | %s | %s | %s | %d |\n", n,
			ms(median(p50)), ms(median(p99)), ms(median(last)),
			ms(median(cpu)), us(median(cpu)/time.Duration(n)),
			mib(uint64(median(bytes))), median(bytes)/int64(n))
	}
}

// perStream returns the growth from base to v shared over n streams.
func perStream(v, base uint64, n float64) float64 {
	return (float64(v) - float64(base)) / n
}

// percentile returns the q quantile of ds (nearest rank); 0 when ds is empty.
func percentile(ds []time.Duration, q float64) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Sorted(slices.Values(ds))
	i := int(math.Ceil(q*float64(len(s)))) - 1
	return s[max(i, 0)]
}

// median returns the median of vs (the lower of the middle two).
func median[T int64 | time.Duration](vs []T) T {
	if len(vs) == 0 {
		return 0
	}
	s := slices.Sorted(slices.Values(vs))
	return s[(len(s)-1)/2]
}

// failures lists the counts of m, by why.
func failures(m map[string]int) string {
	if len(m) == 0 {
		return "none"
	}
	var parts []string
	for _, why := range slices.Sorted(maps.Keys(m)) {
		parts = append(parts, fmt.Sprintf("%d (%s)", m[why], why))
	}
	return strings.Join(parts, ", ")
}

func kib(b float64) string { return fmt.Sprintf("%.1f KiB", b/1024) }
func mib(b uint64) string  { return fmt.Sprintf("%.1f MiB", float64(b)/(1<<20)) }

func ms(d time.Duration) string { return fmt.Sprintf("%.1f ms", float64(d)/float64(time.Millisecond)) }
func us(d time.Duration) string { return fmt.Sprintf("%.0f µs", float64(d)/float64(time.Microsecond)) }
