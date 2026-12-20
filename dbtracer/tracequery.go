package dbtracer

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/trace"
)

type traceQueryData struct {
	span      trace.Span
	args      []any
	sql       string
	op        dbOperation
	startTime time.Time
}

var pgxOperationQuery = PGXOperationTypeKey.String("query")

func transactionCommand(sql string) string {
	sql = strings.TrimSpace(sql)
	if stmt, ok := strings.CutSuffix(sql, ";"); ok {
		sql = strings.TrimSpace(stmt)
	}
	for _, command := range [...]string{"BEGIN", "COMMIT", "ROLLBACK"} {
		if strings.EqualFold(sql, command) {
			return command
		}
	}
	return ""
}

func (dt *dbTracer) TraceQueryStart(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TraceQueryStartData,
) context.Context {
	op := queryOperation(queryMetadataFromSQL(data.SQL), data.SQL)
	ctx, span := dt.startOperation(ctx, "postgresql.query", op, dt.queryAttributes(data.SQL, pgxOperationQuery)...)

	traceData := &traceQueryData{
		span:      span,
		startTime: time.Now(),
		sql:       data.SQL,
		op:        op,
	}
	if dt.logArgs {
		traceData.args = data.Args
	}
	return context.WithValue(ctx, queryCtxKey{dt}, traceData)
}

func (dt *dbTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	traceData, ok := ctx.Value(queryCtxKey{dt}).(*traceQueryData)
	if !ok || traceData == nil {
		return
	}

	interval := time.Since(traceData.startTime)
	dt.recordDBOperationHistogramMetric(ctx, "query", traceData.op, interval, data.Err)
	dt.endSpan(traceData.span, data.Err)

	if !dt.shouldLog(data.Err) {
		return
	}

	var logAttrs []slog.Attr
	if data.Err == nil {
		logAttrs = append(logAttrs, slog.String("commandTag", data.CommandTag.String()))
	}
	if traceData.op.query != nil {
		logAttrs = append(logAttrs,
			slog.String("query_name", traceData.op.query.name),
			slog.String("query_command", traceData.op.query.command),
		)
	}
	logAttrs = append(logAttrs,
		slog.String("sql", traceData.sql),
		slog.Duration("duration", interval),
		slog.Uint64("pid", uint64(extractConnectionID(conn))),
	)

	logAttrs = dt.appendQueryArgs(logAttrs, traceData.args)
	dt.log(ctx, "query", data.Err, logAttrs...)
}
