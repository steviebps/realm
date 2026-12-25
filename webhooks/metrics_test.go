package webhooks

import (
	"context"
	"maps"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// metricReader reads what the global meter provider collects, which it sets:
// only the first one set receives what the package counts.
var metricReader = sync.OnceValue(func() *sdkmetric.ManualReader {
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	return reader
})

// TestMetrics checks the counts of calls by outcome, and the age of the
// oldest note, which only the sender reports.
func TestMetrics(t *testing.T) {
	reader := metricReader()
	// the calls by outcome, which count what other tests did too, and the
	// ages reported
	collect := func(t *testing.T) (made map[string]int64, ages []float64) {
		t.Helper()
		var rm metricdata.ResourceMetrics
		if err := reader.Collect(context.Background(), &rm); err != nil {
			t.Fatal(err)
		}
		made = map[string]int64{}
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				switch data := m.Data.(type) {
				case metricdata.Sum[int64]:
					if m.Name != "realm.webhook.calls" {
						continue
					}
					for _, dp := range data.DataPoints {
						name, _ := dp.Attributes.Value("webhook")
						outcome, _ := dp.Attributes.Value("outcome")
						if name.AsString() == "site" {
							made[outcome.AsString()] = dp.Value
						}
					}
				case metricdata.Gauge[float64]:
					if m.Name != "realm.webhook.pending.age" {
						continue
					}
					for _, dp := range data.DataPoints {
						ages = append(ages, dp.Value)
					}
				}
			}
		}
		return made, ages
	}
	synctest.Test(t, func(t *testing.T) {
		store, site := newMemory(), &website{}
		site.answer = func(n int, _ *http.Request) (*http.Response, error) {
			switch n {
			case 1:
				return nil, http.ErrHandlerTimeout
			case 2:
				return respond(500), nil
			}
			return respond(204), nil
		}
		before, _ := collect(t)
		sending, waiting := newServer(t, store, site.as("a"), "/prod/"), newServer(t, store, site.as("b"), "/prod/")
		sending.start()
		synctest.Wait()
		waiting.start()
		sending.change("/prod/a/")
		time.Sleep(3 * time.Second)
		if _, ages := collect(t); len(ages) != 1 || ages[0] != 3 {
			t.Errorf("ages %v while a note has waited 3 seconds, want one of 3", ages)
		}
		time.Sleep(time.Minute)
		made, ages := collect(t)
		if len(ages) != 1 || ages[0] != 0 {
			t.Errorf("ages %v once the call succeeded, want one of 0", ages)
		}
		for outcome := range made {
			made[outcome] -= before[outcome]
		}
		if want := map[string]int64{"unreachable": 1, "refused": 1, "ok": 1}; !maps.Equal(made, want) {
			t.Errorf("calls counted %v, want %v", made, want)
		}
		waiting.halt()
		sending.halt()
		if _, ages := collect(t); len(ages) != 0 {
			t.Errorf("ages %v are reported once no server is the sender", ages)
		}
	})
}
