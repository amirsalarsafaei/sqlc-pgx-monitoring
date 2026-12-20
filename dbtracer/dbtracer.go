package dbtracer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	legacy "go.opentelemetry.io/otel/semconv/v1.26.0"
	semconv "go.opentelemetry.io/otel/semconv/v1.34.0"
	"go.opentelemetry.io/otel/trace"
)

var ErrDatabaseNameEmpty = errors.New("database name is empty")

type Tracer interface {
	pgx.BatchTracer
	pgx.ConnectTracer
	pgx.CopyFromTracer
	pgx.QueryTracer
	pgx.PrepareTracer
	pgxpool.AcquireTracer
	pgxpool.ReleaseTracer
}

var _ Tracer = (*dbTracer)(nil)

type dbTracer struct {
	logger          *slog.Logger
	shouldLog       ShouldLog
	logArgs         bool
	logArgsLenLimit int

	dbOperationsHist metric.Float64Histogram

	acquireConnectionHist metric.Float64Histogram
	connAcquireCounter    metric.Int64Counter
	connReleaseCounter    metric.Int64Counter

	mode      databaseMode
	namespace string
	infoAttrs []attribute.KeyValue

	traceProvider         trace.TracerProvider
	traceLibraryName      string
	includeQueryText      bool
	includeSpanNameSuffix bool
}

func NewDBTracer(
	databaseName string,
	opts ...Option,
) (Tracer, error) {
	if databaseName == "" {
		return nil, ErrDatabaseNameEmpty
	}

	optCtx := optionCtx{
		name: "github.com/amirsalarsafaei/sqlc-pgx-monitoring",
		shouldLog: func(_ error) bool {
			return true
		},
		meterProvider:   otel.GetMeterProvider(),
		traceProvider:   otel.GetTracerProvider(),
		logArgsLenLimit: defaultLogArgsLenLimit,
		latencyHistogramConfig: latencyHistogramConfig{
			description:      legacy.DBClientOperationDurationDescription,
			unit:             legacy.DBClientOperationDurationUnit,
			name:             legacy.DBClientOperationDurationName,
			bucketBoundaries: defaultBucketBoundaries,
		},
		logger: slog.Default(),
	}
	for _, opt := range opts {
		opt(&optCtx)
	}

	meter := optCtx.meterProvider.Meter(optCtx.name)
	histogram, err := meter.Float64Histogram(
		optCtx.latencyHistogramConfig.name,
		metric.WithDescription(optCtx.latencyHistogramConfig.description),
		metric.WithUnit(optCtx.latencyHistogramConfig.unit),
		metric.WithExplicitBucketBoundaries(optCtx.latencyHistogramConfig.bucketBoundaries...),
	)
	if err != nil {
		return nil, fmt.Errorf("initializing histogram meter: %w", err)
	}

	connAcquireHist, err := meter.Float64Histogram(
		"pgx.pool.trace.acquire.duration",
		metric.WithDescription("time taken to acquire a connection from the pool"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(defaultBucketBoundaries...),
	)
	if err != nil {
		return nil, fmt.Errorf("initializing trace connection acquire meter: %w", err)
	}

	connAcquireMeter, err := meter.Int64Counter(
		"pgx.pool.trace.acquire.count",
		metric.WithDescription("counter for acquiring connections from the pool"),
		metric.WithUnit("{connection}"),
	)
	if err != nil {
		return nil, fmt.Errorf("initializing trace connection acquire meter: %w", err)
	}

	connReleaseMeter, err := meter.Int64Counter(
		"pgx.pool.trace.release.count",
		metric.WithDescription("counter for releasing connections back to the pool"),
		metric.WithUnit("{connection}"),
	)
	if err != nil {
		return nil, fmt.Errorf("initializing trace connection release meter: %w", err)
	}

	mode := databaseModeFromEnv()
	infoAttrs := []attribute.KeyValue{semconv.DBNamespace(databaseName)}
	if mode != stableDB {
		infoAttrs = append(infoAttrs, legacy.DBSystemPostgreSQL)
	}
	if mode != legacyDB {
		infoAttrs = append(infoAttrs, semconv.DBSystemNamePostgreSQL)
	}

	return &dbTracer{
		logger:                optCtx.logger,
		shouldLog:             optCtx.shouldLog,
		logArgs:               optCtx.logArgs,
		logArgsLenLimit:       optCtx.logArgsLenLimit,
		dbOperationsHist:      histogram,
		traceProvider:         optCtx.traceProvider,
		traceLibraryName:      optCtx.name,
		includeQueryText:      optCtx.includeSQLText,
		includeSpanNameSuffix: optCtx.includeSpanNameSuffix,
		mode:                  mode,
		namespace:             databaseName,
		infoAttrs:             infoAttrs,
		acquireConnectionHist: connAcquireHist,
		connAcquireCounter:    connAcquireMeter,
		connReleaseCounter:    connReleaseMeter,
	}, nil
}

// pgx multitracer passes the final context to every end hook. The key type
// identifies the operation and the pointer identifies the tracer that started it.
type (
	queryCtxKey    struct{ tracer *dbTracer }
	batchCtxKey    struct{ tracer *dbTracer }
	copyFromCtxKey struct{ tracer *dbTracer }
	connectCtxKey  struct{ tracer *dbTracer }
	prepareCtxKey  struct{ tracer *dbTracer }
	acquireCtxKey  struct{ tracer *dbTracer }
)

func (dt *dbTracer) startSpan(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return dt.getTracer().Start(ctx, name,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(dt.infoAttrs...),
		trace.WithAttributes(attrs...),
	)
}

func (dt *dbTracer) queryAttributes(sql string, attrs ...attribute.KeyValue) []attribute.KeyValue {
	if dt.includeQueryText {
		attrs = append(attrs, semconv.DBQueryText(sql))
	}

	return attrs
}

func (dt *dbTracer) endSpan(span trace.Span, err error) {
	defer span.End()

	if err == nil {
		if dt.mode != stableDB {
			span.SetStatus(codes.Ok, "")
		}
		return
	}

	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())

	span.SetAttributes(dt.appendErrorAttributes(nil, err)...)
}

func (dt *dbTracer) recordDBOperationHistogramMetric(ctx context.Context,
	pgxOperation string, op dbOperation, duration time.Duration, err error) {
	attrs := []attribute.KeyValue{
		PGXStatusKey.String(pgxMetricStatus(err)),
		PGXOperationTypeKey.String(pgxOperation),
	}

	attrs = op.appendAttributes(attrs, dt.mode, false)
	if dt.mode != legacyDB && err != nil {
		attrs = dt.appendErrorAttributes(attrs, err)
	}

	dt.dbOperationsHist.Record(ctx, duration.Seconds(),
		metric.WithAttributes(dt.infoAttrs...),
		metric.WithAttributes(attrs...))
}

func pgxMetricStatus(err error) string {
	if err == nil {
		return "OK"
	}

	if errors.Is(err, context.Canceled) {
		return "CANCELED"
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return "DEADLINE_EXCEEDED"
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Severity
	}

	return "UNKNOWN_ERROR"
}

func (dt *dbTracer) getTracer() trace.Tracer {
	return dt.traceProvider.Tracer(dt.traceLibraryName)
}

func extractConnectionID(conn *pgx.Conn) uint32 {
	if conn == nil {
		return 0
	}

	pgConn := conn.PgConn()
	if pgConn == nil {
		return 0
	}

	return pgConn.PID()
}
