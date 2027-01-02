package trace

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel"
)

// TestSetupOtelInstrumentation checks where each mode sends a span and a
// metric, and the version they come from, by the time its shutdown returns.
func TestSetupOtelInstrumentation(t *testing.T) {
	tests := []struct {
		name       string
		disabled   string
		withStdOut bool
		want       []string
	}{
		{name: "exports traces and metrics", want: []string{"/v1/metrics", "/v1/traces"}},
		{name: "stdout exports nothing", withStdOut: true},
		{name: "disabled exports nothing", disabled: "TRUE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			got := map[string]string{} // what each path received
			collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body) // a body cut short fails the check of what it holds
				mu.Lock()
				defer mu.Unlock()
				got[r.URL.Path] += string(body)
			}))
			defer collector.Close()
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.URL)
			t.Setenv("OTEL_SDK_DISABLED", tt.disabled)

			before := otel.GetTracerProvider()
			shutdown, err := SetupOtelInstrumentation(t.Context(), tt.withStdOut, "v1.2.3")
			if err != nil {
				t.Fatal(err)
			}
			if installed := otel.GetTracerProvider() != before; installed != (tt.disabled == "") {
				t.Errorf("installed a trace provider: %v", installed)
			}
			if !tt.withStdOut { // it would print the span among the tests' output
				_, span := otel.Tracer("test").Start(t.Context(), "probe")
				span.End()
			}
			counter, err := otel.Meter("test").Int64Counter("probe")
			if err != nil {
				t.Fatal(err)
			}
			counter.Add(t.Context(), 1)

			for range 2 { // a second shutdown has nothing left to do
				if err := shutdown(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if paths := slices.Sorted(maps.Keys(got)); !slices.Equal(paths, tt.want) {
				t.Errorf("the collector was sent %q, want %q", paths, tt.want)
			}
			for path, body := range got {
				if !strings.Contains(body, "probe") || !strings.Contains(body, "v1.2.3") {
					t.Errorf("%s was sent %q, want the probe of v1.2.3", path, body)
				}
			}
		})
	}

	if got := otel.GetTextMapPropagator().Fields(); !slices.Contains(got, "traceparent") || !slices.Contains(got, "baggage") {
		t.Errorf("propagates %q, want traceparent and baggage", got)
	}
}

// TestExportIntervals checks that the environment sets how often spans and
// metrics are exported.
func TestExportIntervals(t *testing.T) {
	var sent sync.Map // the paths the collector was sent
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		sent.Store(r.URL.Path, true)
	}))
	defer collector.Close()
	// a connection left open would hold the bubble's clock still
	collector.Config.SetKeepAlivesEnabled(false)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.URL)
	t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "1000")
	t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "1000")

	synctest.Test(t, func(t *testing.T) {
		shutdown, err := SetupOtelInstrumentation(t.Context(), false, "v1.2.3")
		if err != nil {
			t.Fatal(err)
		}
		_, span := otel.Tracer("test").Start(t.Context(), "probe")
		span.End()
		counter, err := otel.Meter("test").Int64Counter("probe")
		if err != nil {
			t.Fatal(err)
		}
		counter.Add(t.Context(), 1)

		time.Sleep(time.Second)
		synctest.Wait()
		for _, path := range []string{"/v1/traces", "/v1/metrics"} {
			if _, ok := sent.Load(path); !ok {
				t.Errorf("nothing was sent to %s after a second", path)
			}
		}
		if err := shutdown(t.Context()); err != nil {
			t.Error(err)
		}
	})
}

// TestScheduleDelayNotPositive checks that the exporter of spans rests
// between exports whatever the environment sets.
func TestScheduleDelayNotPositive(t *testing.T) {
	for _, delay := range []string{"0", "-1"} {
		t.Run(delay, func(t *testing.T) {
			t.Setenv("OTEL_BSP_SCHEDULE_DELAY", delay)
			synctest.Test(t, func(t *testing.T) {
				shutdown, err := SetupOtelInstrumentation(t.Context(), true, "test")
				if err != nil {
					t.Fatalf("set-up: %v", err)
				}
				synctest.Wait() // never returns when the exporter does not rest
				if err := shutdown(t.Context()); err != nil {
					t.Errorf("shutdown: %v", err)
				}
			})
		})
	}
}
