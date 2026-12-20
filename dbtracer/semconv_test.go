package dbtracer

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.34.0"
)

func (s *DBTracerSuite) TestDatabaseConventions() {
	for _, tt := range []struct {
		name, env, span string
		legacy, stable  bool
	}{
		{"unrelated tokens", "http,databases", "postgresql.query", true, false},
		{"stable", "http, database", "GetUser", false, true},
		{"dual", "database/dup", "postgresql.query", true, true},
		{"dual first", "database/dup,database", "postgresql.query", true, true},
		{"dual last", "database,database/dup", "postgresql.query", true, true},
	} {
		s.Run(tt.name, func() {
			s.SetupTest()
			s.T().Setenv("OTEL_SEMCONV_STABILITY_OPT_IN", tt.env)
			tracer := s.newTracer()
			s.T().Setenv("OTEL_SEMCONV_STABILITY_OPT_IN", "")
			s.query(tracer, getUserSQL, errUniqueViolation)

			s.Require().Len(s.spans.Ended(), 1)
			span := s.requireSpan(tt.span)
			spanAttrs := attribute.NewSet(span.Attributes()...)
			point := s.requireHistogramPoint("db.client.operation.duration")
			s.Equal(uint64(1), point.Count)
			for _, attrs := range []attribute.Set{spanAttrs, point.Attributes} {
				s.Equal(tt.legacy, attrs.HasValue("db.system"))
				s.Equal(tt.stable, attrs.HasValue(semconv.DBSystemNameKey))
				s.Equal(tt.stable, attrs.HasValue(semconv.DBQuerySummaryKey))
				s.Equal(tt.stable, attrs.HasValue(semconv.ErrorTypeKey))
				s.False(attrs.HasValue(semconv.DBQueryTextKey))
				s.True(attrs.HasValue(SQLCQueryNameKey))
				if tt.stable {
					for _, want := range []attribute.KeyValue{
						semconv.DBSystemNamePostgreSQL, semconv.DBQuerySummary("GetUser"),
						semconv.ErrorTypeKey.String("23505"), semconv.DBResponseStatusCode("23505"),
					} {
						got, _ := attrs.Value(want.Key)
						s.Equal(want.Value, got, string(want.Key))
					}
				}
			}
			s.Equal(tt.legacy, spanAttrs.HasValue(semconv.DBOperationNameKey))
		})
	}
}

func (s *DBTracerSuite) TestStableQuerySummaries() {
	s.T().Setenv("OTEL_SEMCONV_STABILITY_OPT_IN", "database")
	tracer := s.newTracer()
	s.query(tracer, "COMMIT;", nil)
	s.query(tracer, "begin; SELECT 'private'", fmt.Errorf("driver: %w", context.DeadlineExceeded))

	commit := s.requireSpan("COMMIT")
	s.Equal(codes.Unset, commit.Status().Code)
	s.assertAttributes([]attribute.KeyValue{
		semconv.DBSystemNamePostgreSQL, semconv.DBNamespace(testDBName), pgxOperationQuery, semconv.DBQuerySummary("COMMIT"),
	}, attribute.NewSet(commit.Attributes()...))
	raw := s.requireSpan(testDBName)
	s.assertAttributes([]attribute.KeyValue{
		semconv.DBSystemNamePostgreSQL, semconv.DBNamespace(testDBName), pgxOperationQuery, semconv.ErrorTypeKey.String("context.DeadlineExceeded"),
	}, attribute.NewSet(raw.Attributes()...))
}

func (s *DBTracerSuite) TestStableBatchConventions() {
	for _, tt := range []struct {
		name, summary string
		sql           []string
	}{
		{"empty", "BATCH", nil},
		{"one", "InsertUser", []string{insertUserSQL}},
		{"repeated", "BATCH InsertUser", []string{insertUserSQL, insertUserSQL}},
		{"mixed", "BATCH", []string{insertUserSQL, getUserSQL}},
	} {
		s.Run(tt.name, func() {
			s.SetupTest()
			s.T().Setenv("OTEL_SEMCONV_STABILITY_OPT_IN", "database")
			tracer := s.newTracer()
			ctx := tracer.TraceBatchStart(s.ctx, nil, pgx.TraceBatchStartData{Batch: batchOf(tt.sql...)})
			for _, sql := range tt.sql {
				tracer.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{SQL: sql})
			}
			tracer.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})
			spans := s.spans.Ended()
			s.Require().Len(spans, len(tt.sql)+1)
			parent := spans[len(tt.sql)]
			s.Equal(tt.summary, parent.Name())
			attrs := attribute.NewSet(parent.Attributes()...)
			size, ok := attrs.Value(semconv.DBOperationBatchSizeKey)
			s.Equal(len(tt.sql) != 1, ok)
			if ok {
				s.Equal(int64(len(tt.sql)), size.AsInt64())
			}
			point := s.requireHistogramPoint("db.client.operation.duration")
			s.Equal(uint64(1), point.Count)
			summary, _ := point.Attributes.Value(semconv.DBQuerySummaryKey)
			s.Equal(tt.summary, summary.AsString())
			s.False(point.Attributes.HasValue(semconv.DBOperationBatchSizeKey))
		})
	}
}
