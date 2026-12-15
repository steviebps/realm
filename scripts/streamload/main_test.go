package main

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	realm "github.com/steviebps/realm/pkg"
)

func TestReadEvents(t *testing.T) {
	long := strings.Repeat("x", 3000)
	tests := []struct {
		name   string
		stream string
		want   int
	}{
		{name: "heartbeats only", stream: ": ping\n\n: ping\n\n", want: 0},
		{name: "one event", stream: "event: flags\ndata: {}\n\n", want: 1},
		{name: "an id and several data lines", stream: "event: chamber\nid: 7\ndata: {\ndata: }\n\n: ping\n\nevent: chamber\ndata: {}\n\n", want: 2},
		{name: "carriage returns", stream: "event: flags\r\ndata: {}\r\n\r\n", want: 1},
		{name: "a line longer than the buffer", stream: "event: flags\ndata: " + long + "\n\n", want: 1},
		// the buffer fills just before the line's newline, which then reads
		// as a line of its own but does not end the event
		{name: "a newline after a full buffer", stream: "data: " + strings.Repeat("x", 1024-len("data: ")) + "\nid: 1\n\n", want: 1},
		{name: "an event the stream ends inside", stream: "event: flags\ndata: {}\n", want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []int
			err := readEvents(strings.NewReader(tt.stream), func(i int) { got = append(got, i) })
			if err != io.EOF {
				t.Fatalf("readEvents returned %v, want io.EOF", err)
			}
			if len(got) != tt.want {
				t.Fatalf("got %d events, want %d", len(got), tt.want)
			}
			for i, n := range got {
				if n != i {
					t.Fatalf("event %d was numbered %d", i, n)
				}
			}
		})
	}
}

func TestMaxStreamsFor(t *testing.T) {
	tests := []struct {
		kind string
		n    int
		want int
	}{
		{"chamber", 10000, 10000},
		{"eval", 1000, 1333},
		{"eval", 7500, 9999},
		{"eval", 10000, 13333},
	}
	for _, tt := range tests {
		got := maxStreamsFor(tt.kind, tt.n)
		if got != tt.want {
			t.Errorf("maxStreamsFor(%q, %d) = %d, want %d", tt.kind, tt.n, got, tt.want)
		}
		// the broker's public share of it (broker.publicMax)
		if public := got - got/4; tt.kind == "eval" && public < tt.n {
			t.Errorf("maxStreamsFor(%q, %d) = %d holds only %d evaluation streams", tt.kind, tt.n, got, public)
		}
	}
}

func TestChamber(t *testing.T) {
	c, err := realm.ParseChamber(chamber(20, 3))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Rules) != 20 {
		t.Fatalf("the chamber has %d flags, want 20", len(c.Rules))
	}
	if v := c.Rules["flag-00"].Value; v != float64(3) {
		t.Fatalf("flag-00 is %v, want the release, 3", v)
	}
}

func TestPercentile(t *testing.T) {
	ds := []time.Duration{5, 1, 4, 2, 3}
	tests := []struct {
		q    float64
		want time.Duration
	}{{0.5, 3}, {0.99, 5}, {1, 5}, {0, 1}}
	for _, tt := range tests {
		if got := percentile(ds, tt.q); got != tt.want {
			t.Errorf("percentile(%v) = %v, want %v", tt.q, got, tt.want)
		}
	}
	if got := percentile(nil, 0.5); got != 0 {
		t.Errorf("percentile of nothing = %v, want 0", got)
	}
	if got := median([]int64{4, 1, 3, 2}); got != 2 {
		t.Errorf("median = %d, want 2", got)
	}
}

// TestFleet opens streams against a server that refuses one of them once
// and another always, and sends the rest their first event, then one for a
// write.
func TestFleet(t *testing.T) {
	write := make(chan struct{})
	var mu sync.Mutex
	refused := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Key string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		refuse := req.Key == "never" || (req.Key == "once" && !refused[req.Key])
		refused[req.Key] = true
		mu.Unlock()
		if refuse {
			http.Error(w, "full", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(s string) {
			_, _ = io.WriteString(w, s)
			w.(http.Flusher).Flush()
		}
		send(": ping\n\nevent: flags\ndata: {}\n\n")
		select {
		case <-write:
			send("event: flags\ndata: {\"v\":1}\n\n")
		case <-r.Context().Done():
			return
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	f := newFleet(3, 1)
	f.attempts, f.backoff = 2, time.Millisecond
	defer f.close()
	host := strings.TrimPrefix(srv.URL, "http://")
	keys := []string{"visitor", "once", "never"}
	f.open(host, func(i int) []byte { return evaluateRequest(host, chamberPath, keys[i]) })
	if err := wait(t.Context(), f.settled, time.Minute); err != nil {
		t.Fatal(err)
	}
	if opened, failed := f.opened.Load(), f.failed.Load(); opened != 2 || failed != 1 {
		t.Fatalf("%d streams opened and %d failed, want 2 and 1", opened, failed)
	}
	f.mu.Lock()
	retries := maps.Clone(f.retries)
	f.mu.Unlock()
	if want := map[string]int{"503 Service Unavailable": 3}; !maps.Equal(retries, want) {
		t.Fatalf("tries that failed: %v, want %v", retries, want)
	}

	sent := time.Now()
	read := f.bytes()
	close(write)
	if err := wait(t.Context(), f.done[1], time.Minute); err != nil {
		t.Fatal(err)
	}
	if got := len(f.latencies(1, sent)); got != 2 {
		t.Fatalf("%d streams received the write, want 2", got)
	}
	if f.bytes() <= read {
		t.Fatal("the write's bytes were not counted")
	}
}
