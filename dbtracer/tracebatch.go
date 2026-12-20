package dbtracer

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.34.0"
	"go.opentelemetry.io/otel/trace"
)

type traceBatchData struct {
	span       trace.Span
	startTime  time.Time
	querySpans []trace.Span
	op         dbOperation
	queryIndex int
	ended      bool
}

var (
	pgxOperationBatch      = PGXOperationTypeKey.String("batch")
	pgxOperationBatchQuery = PGXOperationTypeKey.String("batch.query")
)

// sqlc repeats one statement with different arguments. A mixed pgx batch
// has no single query name for its parent span or duration metric.
func batchQueryMetadata(queued []*pgx.QueuedQuery) *queryMetadata {
	if len(queued) == 0 {
		return nil
	}
	sql := queued[0].SQL
	for _, q := range queued[1:] {
		if q.SQL != sql {
			return nil
		}
	}
	return queryMetadataFromSQL(sql)
}

func (dt *dbTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	var queued []*pgx.QueuedQuery
	if data.Batch != nil {
		queued = data.Batch.QueuedQueries
	}

	batchQMD := batchQueryMetadata(queued)

	op := dbOperation{query: batchQMD}
	attrs := []attribute.KeyValue{pgxOperationBatch}
	if dt.mode != legacyDB {
		if len(queued) == 1 {
			op = queryOperation(batchQMD, queued[0].SQL)
		} else {
			op.name, op.summary = "BATCH", "BATCH"
			if batchQMD != nil {
				op.summary += " " + batchQMD.name
			}
			attrs = append(attrs, semconv.DBOperationBatchSize(len(queued)))
		}
	}
	ctx, span := dt.startOperation(ctx, "postgresql.batch", op, attrs...)

	querySpans := make([]trace.Span, len(queued))
	for i, q := range queued {
		qMD := batchQMD
		if qMD == nil {
			qMD = queryMetadataFromSQL(q.SQL)
		}
		_, querySpans[i] = dt.startOperation(ctx, "postgresql.batch.query", queryOperation(qMD, q.SQL),
			dt.queryAttributes(q.SQL, pgxOperationBatchQuery)...)
	}

	return context.WithValue(ctx, batchCtxKey{dt}, &traceBatchData{
		span:       span,
		startTime:  time.Now(),
		querySpans: querySpans,
		op:         op,
	})
}

func (dt *dbTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	traceData, ok := ctx.Value(batchCtxKey{dt}).(*traceBatchData)
	if !ok || traceData == nil {
		return
	}

	if traceData.queryIndex >= len(traceData.querySpans) {
		return
	}

	dt.endSpan(traceData.querySpans[traceData.queryIndex], data.Err)
	traceData.queryIndex++

	if !dt.shouldLog(data.Err) {
		return
	}

	var logAttrs []slog.Attr
	if data.Err == nil {
		logAttrs = append(logAttrs, slog.String("commandTag", data.CommandTag.String()))
	}
	logAttrs = append(logAttrs,
		slog.String("sql", data.SQL),
		slog.Uint64("pid", uint64(extractConnectionID(conn))),
	)

	logAttrs = dt.appendQueryArgs(logAttrs, data.Args)
	dt.log(ctx, "batch query", data.Err, logAttrs...)
}

func (dt *dbTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	traceData, ok := ctx.Value(batchCtxKey{dt}).(*traceBatchData)
	// pgx calls TraceBatchEnd twice when SendBatch fails early.
	if !ok || traceData == nil || traceData.ended {
		return
	}
	traceData.ended = true

	interval := time.Since(traceData.startTime)
	dt.recordDBOperationHistogramMetric(ctx, "batch", traceData.op, interval, data.Err)

	// pgx can stop reporting results after a query or callback error. The
	// remaining statements may have executed, but their outcomes are unknown.
	for _, span := range traceData.querySpans[traceData.queryIndex:] {
		span.AddEvent("batch query result not reported")
		span.End()
	}
	traceData.queryIndex = len(traceData.querySpans)

	dt.endSpan(traceData.span, data.Err)

	if !dt.shouldLog(data.Err) {
		return
	}

	dt.log(ctx, "batch end", data.Err,
		slog.Duration("duration", interval),
		slog.Uint64("pid", uint64(extractConnectionID(conn))),
	)
}
