// Package otelsetup configures logging, and OTLP export when
// OTEL_EXPORTER_OTLP_ENDPOINT is set.
package otelsetup

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Start installs the process logger: text to w, extra handlers, and OTLP when
// configured. metrics registers the host instruments with the exporter.
func Start(ctx context.Context, w io.Writer, level, hostID, version string, metrics func(metric.Meter) error, extra ...slog.Handler) (stop func(context.Context) error, err error) {
	var l slog.Level
	if err := l.UnmarshalText([]byte(level)); err != nil {
		return nil, err
	}
	handlers := append([]slog.Handler{slog.NewTextHandler(w, &slog.HandlerOptions{Level: l})}, extra...)
	stop = func(context.Context) error { return nil }
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" {
		res, _ := resource.New(ctx, resource.WithHost(), resource.WithFromEnv(), resource.WithAttributes(
			attribute.String("service.name", "nixmox"), attribute.String("service.version", version), attribute.String("host.id", hostID)))
		te, terr := otlptracehttp.New(ctx)
		me, merr := otlpmetrichttp.New(ctx)
		le, lerr := otlploghttp.New(ctx)
		if err := errors.Join(terr, merr, lerr); err != nil {
			return nil, err
		}
		tp := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithBatcher(te))
		mp := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(sdkmetric.NewPeriodicReader(me)))
		lp := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(sdklog.NewBatchProcessor(le)))
		if err := metrics(mp.Meter("nixmox.host")); err != nil {
			return nil, err
		}
		otel.SetTracerProvider(tp)
		otel.SetMeterProvider(mp)
		otel.SetTextMapPropagator(propagation.TraceContext{})
		handlers = append(handlers, otelslog.NewHandler("nixmox", otelslog.WithLoggerProvider(lp)))
		stop = func(ctx context.Context) error {
			return errors.Join(tp.Shutdown(ctx), mp.Shutdown(ctx), lp.Shutdown(ctx))
		}
	}
	slog.SetDefault(slog.New(slog.NewMultiHandler(handlers...)))
	return stop, nil
}
