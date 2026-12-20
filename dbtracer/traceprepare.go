package dbtracer

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/trace"
)

type tracePrepareData struct {
	span          trace.Span
	startTime     time.Time
	op            dbOperation
	sql           string
	statementName string
}

var pgxOperationPrepare = PGXOperationTypeKey.String("prepare")

func (dt *dbTracer) TracePrepareStart(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TracePrepareStartData,
) context.Context {
	op := dbOperation{query: queryMetadataFromSQL(data.SQL), name: "PREPARE"}
	if dt.mode != legacyDB && op.query != nil {
		op.summary = "PREPARE " + op.query.name
	}
	ctx, span := dt.startOperation(ctx, "postgresql.prepare", op,
		dt.queryAttributes(data.SQL, pgxOperationPrepare, PGXPrepareStmtNameKey.String(data.Name))...)

	return context.WithValue(ctx, prepareCtxKey{dt}, &tracePrepareData{
		span:          span,
		startTime:     time.Now(),
		statementName: data.Name,
		sql:           data.SQL,
		op:            op,
	})
}

func (dt *dbTracer) TracePrepareEnd(
	ctx context.Context,
	conn *pgx.Conn,
	data pgx.TracePrepareEndData,
) {
	traceData, ok := ctx.Value(prepareCtxKey{dt}).(*tracePrepareData)
	if !ok || traceData == nil {
		return
	}

	interval := time.Since(traceData.startTime)
	dt.recordDBOperationHistogramMetric(ctx, "prepare", traceData.op, interval, data.Err)
	dt.endSpan(traceData.span, data.Err)

	if !dt.shouldLog(data.Err) {
		return
	}

	var logAttrs []slog.Attr
	if data.Err == nil {
		logAttrs = append(logAttrs, slog.Bool("alreadyPrepared", data.AlreadyPrepared))
	}
	logAttrs = append(logAttrs,
		slog.String("statement_name", traceData.statementName),
		slog.String("sql", traceData.sql),
		slog.Duration("duration", interval),
		slog.Uint64("pid", uint64(extractConnectionID(conn))),
	)

	dt.log(ctx, "prepare", data.Err, logAttrs...)
}
