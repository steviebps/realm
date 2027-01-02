// Package trace sets up realm's OpenTelemetry: the global trace and metric
// providers, and where they export to.
package trace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/steviebps/realm/helper/logging"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
)

// SetupOtelInstrumentation installs global trace and metric providers that
// export over OTLP/HTTP, configured by the standard OTEL_* environment
// variables (OTEL_EXPORTER_OTLP_ENDPOINT, OTEL_SERVICE_NAME,
// OTEL_RESOURCE_ATTRIBUTES, OTEL_TRACES_SAMPLER, …). With withStdOut, it
// installs only a trace provider, which prints to stdout.
// OTEL_SDK_DISABLED=true turns telemetry off. Export errors are logged with
// the logger in ctx.
func SetupOtelInstrumentation(ctx context.Context, withStdOut bool, version string) (func(ctx context.Context) error, error) {
	var shutdownFuncs []func(context.Context) error
	var err error

	if strings.EqualFold(os.Getenv("OTEL_SDK_DISABLED"), "true") {
		return func(context.Context) error { return nil }, nil
	}
	logger := logging.Ctx(ctx)
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		logger.WarnCtx(ctx).Str("error", err.Error()).Msg("telemetry export failed")
	}))

	shutdown := func(ctx context.Context) error {
		var err error
		for _, fn := range shutdownFuncs {
			err = errors.Join(err, fn(ctx))
		}
		shutdownFuncs = nil
		return err
	}

	var exp trace.SpanExporter

	if withStdOut {
		exp, err = stdouttrace.New(stdouttrace.WithPrettyPrint())
	} else {
		exp, err = otlptracehttp.New(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("creating exporter: %w", err)
	}
	// Later detectors win, so OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES
	// override the defaults. The attributes are schemaless so they merge under
	// the SDK's schema URL; pairing them with semconv.SchemaURL would fail at
	// startup whenever the SDK and this semconv import disagree on versions.
	res, err := resource.New(ctx,
		resource.WithAttributes(semconv.ServiceName("realm"), semconv.ServiceVersion(version)),
		resource.WithHost(),
		resource.WithTelemetrySDK(),
		resource.WithFromEnv(),
	)
	if err != nil {
		return nil, fmt.Errorf("creating telemetry resource: %w", err)
	}

	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	tp := trace.NewTracerProvider(
		trace.WithBatcher(exp, func(o *trace.BatchSpanProcessorOptions) {
			if o.BatchTimeout <= 0 {
				// without a delay the SDK's exporter never rests:
				// https://github.com/open-telemetry/opentelemetry-go/pull/9875
				logger.WarnCtx(ctx).Msg("OTEL_BSP_SCHEDULE_DELAY is ignored: it must be a positive number of milliseconds")
				o.BatchTimeout = trace.DefaultScheduleDelay * time.Millisecond
			}
		}),
		trace.WithResource(res),
	)
	shutdownFuncs = append(shutdownFuncs, tp.Shutdown)
	otel.SetTracerProvider(tp)

	if withStdOut {
		// Only traces are printed: metrics have no OTLP collector to go to,
		// and each export of them would fail (and warn).
		return shutdown, nil
	}
	metricExp, err := otlpmetrichttp.New(ctx)
	if err != nil {
		return shutdown, fmt.Errorf("creating meter provider: %w", err)
	}
	mp := metric.NewMeterProvider(
		metric.WithReader(metric.NewPeriodicReader(metricExp)),
		metric.WithResource(res),
	)
	shutdownFuncs = append(shutdownFuncs, mp.Shutdown)
	otel.SetMeterProvider(mp)

	return shutdown, nil
}
