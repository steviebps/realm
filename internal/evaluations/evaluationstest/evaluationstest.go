// Package evaluationstest reads realm's counters in tests, above all
// realm.flag.evaluations, as an OpenTelemetry meter provider collects them.
package evaluationstest

import (
	"context"
	"maps"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// Series names one series of realm.flag.evaluations.
type Series struct{ Flag, Rule string }

// reader returns the reader of the global meter provider, which its first call
// installs.
var reader = sync.OnceValue(func() *sdkmetric.ManualReader {
	r := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(r)))
	return r
})

// Points returns the series of the counter named name, as a meter provider
// collects them. The first call installs that provider as the global one, which
// a process can do only once: tests that read another counter than Collect's
// read it here too. The counts are process-wide.
func Points(t testing.TB, name string) []metricdata.DataPoint[int64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader().Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	var points []metricdata.DataPoint[int64]
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok || !sum.IsMonotonic {
				t.Fatalf("%s is a %T, want a monotonic Sum[int64]", name, m.Data)
			}
			points = append(points, sum.DataPoints...)
		}
	}
	return points
}

// Collect returns the series of realm.flag.evaluations of the flags whose
// keys start with prefix, with their counts (see Points). Each test counts
// flags of its own, under a prefix no other test's flags start with; see
// Since.
func Collect(t testing.TB, prefix string) map[Series]int64 {
	t.Helper()
	got := map[Series]int64{}
	for _, dp := range Points(t, "realm.flag.evaluations") {
		var s Series
		for _, kv := range dp.Attributes.ToSlice() {
			switch kv.Key {
			case "flag":
				s.Flag = kv.Value.AsString()
			case "rule":
				s.Rule = kv.Value.AsString()
			default:
				t.Errorf("realm.flag.evaluations has an unexpected attribute %s", kv.Key)
			}
		}
		if strings.HasPrefix(s.Flag, prefix) {
			got[s] = dp.Value
		}
	}
	return got
}

// Counts holds the counts of realm.flag.evaluations of the flags whose keys
// start with a prefix, at the time Since took them.
type Counts struct {
	prefix string
	start  map[Series]int64
}

// Since takes the counts of the flags whose keys start with prefix, so that
// Expect checks only what a test counts after it, however often the test is
// repeated in one process.
func Since(t testing.TB, prefix string) *Counts {
	t.Helper()
	return &Counts{prefix: prefix, start: Collect(t, prefix)}
}

// Expect reports an error unless what has been counted since c was taken,
// for the flags whose keys start with its prefix, is exactly want.
func (c *Counts) Expect(t testing.TB, want map[Series]int64) {
	t.Helper()
	got := Collect(t, c.prefix)
	for s, n := range c.start {
		got[s] -= n
	}
	maps.DeleteFunc(got, func(_ Series, n int64) bool { return n == 0 })
	if !maps.Equal(got, want) {
		t.Errorf("realm.flag.evaluations of %s* = %v, want %v", c.prefix, got, want)
	}
}
