package storage

import (
	"errors"
	"fmt"
	"testing"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestRecordError checks that a missing entry does not mark its span as
// failed, and that any other error does.
func TestRecordError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want codes.Code
	}{
		{"a missing entry", fmt.Errorf("get: %w", &NotFoundError{Key: "/a/"}), codes.Unset},
		{"any other error", errors.New("disk on fire"), codes.Error},
	} {
		t.Run(tt.name, func(t *testing.T) {
			spans := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
			_, span := tp.Tracer("").Start(t.Context(), "span")
			recordError(span, tt.err)
			span.End()

			got := spans.Ended()[0]
			if got.Status().Code != tt.want || len(got.Events()) != 1 {
				t.Errorf("status %v and %d events, want %v and the error's event", got.Status().Code, len(got.Events()), tt.want)
			}
		})
	}
}
