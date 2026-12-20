package dbtracer

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/trace"
)

type traceCopyFromData struct {
	op          dbOperation
	span        trace.Span
	columnNames []string
	startTime   time.Time
	tableName   pgx.Identifier
}

var pgxOperationCopyFrom = PGXOperationTypeKey.String("copy_from")

func (dt *dbTracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	op := dbOperation{name: "COPY", collection: data.TableName.Sanitize()}
	if dt.mode != legacyDB {
		op.summary = "COPY " + op.collection
	}
	ctx, span := dt.startOperation(ctx, "postgresql.copy_from", op, pgxOperationCopyFrom)

	return context.WithValue(ctx, copyFromCtxKey{dt}, &traceCopyFromData{
		op:          op,
		span:        span,
		startTime:   time.Now(),
		tableName:   data.TableName,
		columnNames: data.ColumnNames,
	})
}

func (dt *dbTracer) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromEndData) {
	traceData, ok := ctx.Value(copyFromCtxKey{dt}).(*traceCopyFromData)
	if !ok || traceData == nil {
		return
	}

	interval := time.Since(traceData.startTime)
	dt.recordDBOperationHistogramMetric(ctx, "copy_from", traceData.op, interval, data.Err)
	dt.endSpan(traceData.span, data.Err)

	if !dt.shouldLog(data.Err) {
		return
	}

	var logAttrs []slog.Attr
	if data.Err == nil {
		logAttrs = append(logAttrs, slog.Int64("rowCount", data.CommandTag.RowsAffected()))
	}
	logAttrs = append(logAttrs,
		slog.Any("tableName", traceData.tableName),
		slog.Any("columnNames", traceData.columnNames),
		slog.Duration("duration", interval),
		slog.Uint64("pid", uint64(extractConnectionID(conn))),
	)

	dt.log(ctx, "copy_from", data.Err, logAttrs...)
}
