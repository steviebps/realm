//go:build unix

package main

import (
	"os"
	"strings"
	"testing"
)

// TestMain lets the test's own executable be the server of its runs, as the
// program's is.
func TestMain(m *testing.M) {
	if os.Getenv(serveEnv) != "" {
		serve()
		return
	}
	os.Exit(m.Run())
}

// TestMeasure checks that every kind of run still works against realm's
// server: each stream opens and receives each write.
func TestMeasure(t *testing.T) {
	small := run{streams: 4, flags: 5, kind: evalStreams, proto: http1, perConn: 1, writes: 2}
	for name, change := range map[string]func(*run){
		"evaluation":         func(*run) {},
		"chamber":            func(r *run) { r.kind = chamberStreams },
		"HTTP/2":             func(r *run) { r.proto = http2 },
		"shared HTTP/2":      func(r *run) { r.proto, r.perConn = http2, 3 },
		"HTTP/2 without TLS": func(r *run) { r.proto, r.perConn = h2c, 3 },
	} {
		t.Run(name, func(t *testing.T) {
			r := small
			change(&r)
			res, err := r.measure(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(res.writes) != r.writes {
				t.Errorf("measured %d writes, want %d", len(res.writes), r.writes)
			}
			for i, w := range res.writes {
				if w.bytes == 0 || w.last < w.p50 {
					t.Errorf("write %d measured %+v", i+1, w)
				}
			}
			if res.idle.RSS == 0 || res.opened.PeakRSS == 0 || res.idle.Heap == 0 {
				t.Errorf("the server reported %+v", res.idle)
			}
			var out strings.Builder
			printTables(&out, []result{res})
			if n := strings.Count(out.String(), "| "+r.chamber()+" |"); n != 3 {
				t.Errorf("the run has %d rows, want one in each of the three tables:\n%s", n, out.String())
			}
		})
	}
}
