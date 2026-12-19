package dbtracer

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// BenchmarkTraceHooks measures start/end pairs without database, exporter or log I/O.
func BenchmarkTraceHooks(b *testing.B) {
	newTracer := func() Tracer {
		tracer, err := NewDBTracer(testDBName,
			WithTraceProvider(tracenoop.NewTracerProvider()),
			WithMeterProvider(metricnoop.NewMeterProvider()),
			WithShouldLog(errorsOnly),
		)
		if err != nil {
			b.Fatal(err)
		}
		return tracer
	}
	root := context.Background()
	tracer := newTracer()
	multi := multitracer.New(tracer, newTracer())
	query := pgx.TraceQueryStartData{SQL: getUserSQL}
	prepare := pgx.TracePrepareStartData{SQL: getUserSQL, Name: "get_user"}
	copyFrom := pgx.TraceCopyFromStartData{TableName: pgx.Identifier{"users"}}

	b.Run("Query", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			ctx := tracer.TraceQueryStart(root, nil, query)
			tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})
		}
	})
	b.Run("Prepare", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			ctx := tracer.TracePrepareStart(root, nil, prepare)
			tracer.TracePrepareEnd(ctx, nil, pgx.TracePrepareEndData{})
		}
	})
	b.Run("CopyFrom", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			ctx := tracer.TraceCopyFromStart(root, nil, copyFrom)
			tracer.TraceCopyFromEnd(ctx, nil, pgx.TraceCopyFromEndData{})
		}
	})
	b.Run("Connect", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			ctx := tracer.TraceConnectStart(root, pgx.TraceConnectStartData{})
			tracer.TraceConnectEnd(ctx, pgx.TraceConnectEndData{})
		}
	})
	b.Run("Acquire", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			ctx := tracer.TraceAcquireStart(root, nil, pgxpool.TraceAcquireStartData{})
			tracer.TraceAcquireEnd(ctx, nil, pgxpool.TraceAcquireEndData{})
		}
	})
	b.Run("QueryTwoTracers", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			ctx := multi.TraceQueryStart(root, nil, query)
			multi.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})
		}
	})
}
