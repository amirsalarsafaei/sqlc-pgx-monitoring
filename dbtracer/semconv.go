package dbtracer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.34.0"
	"go.opentelemetry.io/otel/trace"
)

type databaseMode uint8

const (
	legacyDB databaseMode = iota
	stableDB
	duplicateDB
)

func databaseModeFromEnv() databaseMode {
	mode := legacyDB
	for _, token := range strings.Split(os.Getenv("OTEL_SEMCONV_STABILITY_OPT_IN"), ",") {
		switch strings.TrimSpace(token) {
		case "database/dup":
			return duplicateDB
		case "database":
			mode = stableDB
		}
	}
	return mode
}

type dbOperation struct {
	query      *queryMetadata
	summary    string
	name       string
	collection string
}

func queryOperation(query *queryMetadata, sql string) dbOperation {
	if query != nil {
		return dbOperation{query: query, summary: query.name}
	}
	return dbOperation{summary: transactionCommand(sql)}
}

func (op dbOperation) appendAttributes(attrs []attribute.KeyValue, mode databaseMode, span bool) []attribute.KeyValue {
	if op.query != nil {
		attrs = append(attrs, SQLCQueryNameKey.String(op.query.name), SQLCQueryCommandKey.String(op.query.command))
	}
	if mode != legacyDB && op.summary != "" {
		attrs = append(attrs, semconv.DBQuerySummary(op.summary))
	}
	if op.collection != "" && (span || mode != legacyDB) {
		attrs = append(attrs, semconv.DBCollectionName(op.collection))
	}
	// Both schemas use the same key. Keep the old span value during dual emission.
	if span && mode != stableDB && op.query != nil {
		attrs = append(attrs, semconv.DBOperationName(op.query.name))
	} else if mode != legacyDB && op.name != "" {
		attrs = append(attrs, semconv.DBOperationName(op.name))
	}
	return attrs
}

func (dt *dbTracer) startOperation(ctx context.Context, base string, op dbOperation, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	name := base
	if dt.mode == stableDB {
		name = op.summary
		if name == "" {
			name = dt.namespace
			if op.name != "" {
				name = op.name + " " + name
			}
		}
	} else {
		var suffix string
		if op.query != nil {
			suffix = op.query.name
		} else if base == "postgresql.query" && op.summary != "" {
			suffix = op.summary
			attrs = append(attrs, semconv.DBOperationName(suffix))
		}
		if dt.includeSpanNameSuffix && suffix != "" {
			name += " " + suffix
		}
	}
	return dt.startSpan(ctx, name, op.appendAttributes(attrs, dt.mode, true)...)
}

func (dt *dbTracer) appendErrorAttributes(attrs []attribute.KeyValue, err error) []attribute.KeyValue {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code != "" {
		attrs = append(attrs, semconv.DBResponseStatusCode(pgErr.Code))
		if dt.mode != legacyDB {
			attrs = append(attrs, semconv.ErrorTypeKey.String(pgErr.Code))
		}
		return attrs
	}
	if dt.mode == legacyDB {
		return attrs
	}
	var typ string
	switch {
	case errors.Is(err, context.Canceled):
		typ = "context.Canceled"
	case errors.Is(err, context.DeadlineExceeded):
		typ = "context.DeadlineExceeded"
	default:
		for cause := errors.Unwrap(err); cause != nil; cause = errors.Unwrap(err) {
			err = cause
		}
		typ = fmt.Sprintf("%T", err)
	}
	return append(attrs, semconv.ErrorTypeKey.String(typ))
}
