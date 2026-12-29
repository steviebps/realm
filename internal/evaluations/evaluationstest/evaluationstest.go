// Package evaluationstest reads realm.flag.evaluations in tests, as an
// OpenTelemetry meter provider collects it.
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

// Reader returns the reader of a meter provider, which its first call installs
// as the global one. The global provider can be set only once in a process, so
// tests that read other instruments beside Collect's read them from it too.
var Reader = sync.OnceValue(func() *sdkmetric.ManualReader {
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	return reader
})

// Collect returns the series of realm.flag.evaluations of the flags whose
// keys start with prefix, with their counts, as a meter provider collects
// them (see Reader). The counts are process-wide, so each test counts flags of
// its own, under a prefix no other test's flags start with; see Since.
func Collect(t testing.TB, prefix string) map[Series]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := Reader().Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	got := map[Series]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "realm.flag.evaluations" {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok || !sum.IsMonotonic {
				t.Fatalf("realm.flag.evaluations is a %T, want a monotonic Sum[int64]", m.Data)
			}
			for _, dp := range sum.DataPoints {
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
