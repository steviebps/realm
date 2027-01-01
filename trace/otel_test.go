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
