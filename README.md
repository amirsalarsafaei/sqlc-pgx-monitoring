# sqlc-pgx-monitoring

[![MIT license](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Latest Release](https://img.shields.io/github/v/release/amirsalarsafaei/sqlc-pgx-monitoring)](https://github.com/amirsalarsafaei/sqlc-pgx-monitoring/releases/latest)
[![codecov](https://codecov.io/github/amirsalarsafaei/sqlc-pgx-monitoring/graph/badge.svg?token=NT5PXGLJMS)](https://codecov.io/github/amirsalarsafaei/sqlc-pgx-monitoring)

Find out whether a slow request spent its time running SQL or waiting for a PostgreSQL connection. Add OpenTelemetry metrics and spans and structured `slog` logs to pgx v5 without changing your queries or generated sqlc code.

- **Find slow queries.** Break down latency by sqlc query name and distinguish cancellations and deadlines from database errors.
- **Spot pool contention.** Compare query latency with connection-acquire latency, and check how many connections are in use and how often acquires have to wait.
- **Inspect failures.** Follow spans for queries, batches and their individual statements, prepares, `COPY FROM`, connects, and pool acquires. Inspect SQL and errors in structured logs.

## Quick start

```sh
go get github.com/amirsalarsafaei/sqlc-pgx-monitoring@latest
```

Attach `dbtracer` before opening the pool. Optionally register `poolstatus` afterward to collect `pgxpool.Stat()` metrics.

```go
import (
    "context"

    "github.com/amirsalarsafaei/sqlc-pgx-monitoring/dbtracer"
    "github.com/amirsalarsafaei/sqlc-pgx-monitoring/poolstatus"
    "github.com/jackc/pgx/v5/pgxpool"
)

func openPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
    cfg, err := pgxpool.ParseConfig(dsn)
    if err != nil {
        return nil, err
    }
    tracer, err := dbtracer.NewDBTracer(cfg.ConnConfig.Database, dbtracer.WithLogArgs(false))
    if err != nil {
        return nil, err
    }
    cfg.ConnConfig.Tracer = tracer

    pool, err := pgxpool.NewWithConfig(ctx, cfg)
    if err != nil {
        return nil, err
    }
    if err := poolstatus.Register(pool); err != nil {
        pool.Close()
        return nil, err
    }
    return pool, nil
}
```

For a single `pgx.Conn`, set `connConfig.Tracer = tracer` before calling `pgx.ConnectConfig`. Plain pgx works too; sqlc labels are added when the SQL starts with a sqlc name annotation such as `-- name: GetUser :one`.

The library uses your global OpenTelemetry providers by default. Configure providers and exporters to collect metrics and spans, or use the setup in [examples/main.go](examples/main.go). Metrics and logs do not depend on whether spans are recorded.

## Configuration

Pass these options to `dbtracer.NewDBTracer`:

| Option | What it controls |
| --- | --- |
| `WithLogger(logger)` | Structured logger; defaults to `slog.Default()`. |
| `WithShouldLog(fn)` | Filters log records by outcome; all are eligible by default. Pass `func(err error) bool { return err != nil }` to log only failures. |
| `WithLogArgs(true)` | Includes bound arguments in query and batch-query logs. Off by default. |
| `WithLogArgsLenLimit(limit)` | Limits logged string and byte-slice arguments (64 bytes by default). Does not enable argument logging or redact values. |
| `WithMeterProvider(mp)`, `WithTraceProvider(tp)` | Override the global OpenTelemetry providers. |
| `WithIncludeSQLText(true)` | Adds `db.query.text` to query, prepare, and batch-query spans. Off by default; does not control logs. |
| `WithIncludeSpanNameSuffix(true)` | Appends the sqlc name or standalone transaction command to legacy span names, e.g. `postgresql.query GetUser` or `postgresql.query BEGIN`. Off by default. |
| `WithLatencyHistogramConfig(name, unit, description, buckets...)` | Customizes the operation histogram. Nonempty bucket lists replace the defaults. Observations are recorded in seconds, so use `"s"` and bucket boundaries in seconds. |

**Log privacy:** The quick start explicitly disables argument logging because earlier releases enabled it by default. Leaving bound arguments off is not redaction. Logs still include SQL text and error messages, which may contain sensitive data. Keep sensitive values out of SQL literals and review what your log handler exports before enabling argument logging.

**Log fields:** `duration` is elapsed time (formerly `time`, or `interval` on batch completion). In `slog` JSON output, `time` is the log timestamp.

`poolstatus.Register` also accepts `poolstatus.WithMeterProvider(mp)` and `poolstatus.WithAttributes(attrs...)` to override the meter provider and label pool metrics.

### Database conventions in v1.8.0

**Six-month migration window:** We will maintain legacy and dual (`database/dup`) emission for six calendar months starting on the v1.8.0 release date. The first v1.x minor release after that window will emit only stable database conventions, with no opt-in required. The Go module path will stay the same. Update trace filters and metric selectors before upgrading. Versions already in use will not switch modes automatically.

`dbtracer.NewDBTracer` reads `OTEL_SEMCONV_STABILITY_OPT_IN` once at construction. Following the [OpenTelemetry migration guide](https://opentelemetry.io/docs/specs/semconv/non-normative/db-migration/), existing installations keep their span names and metric labels by default.

| Setting | Example query span | Behavior |
| --- | --- | --- |
| Unset | `postgresql.query` | Keeps `db.system` and the existing `db.operation.name` values. Standalone `BEGIN`, `COMMIT`, and `ROLLBACK` are identifiable by `db.operation.name` even with suffixes off. |
| `database/dup` | `postgresql.query` | Keeps legacy span names and adds stable attributes alongside existing ones. Where the same span key has two meanings, the legacy value wins. Each operation still records one duration sample. |
| `database` | `GetUser` | Uses `db.system.name` instead of `db.system` and names query spans from `db.query.summary`, not the suffix option. A raw query without a summary falls back to the configured database name. |

To migrate, start with `database/dup`, update filters to use `db.system.name`, `pgx.operation.type`, and `db.query.summary`, then switch to `database`. In a comma-separated list, `database/dup` takes precedence. The `sqlc.*` and `pgx.*` attributes remain available in all modes.

In [stable PostgreSQL mode](https://opentelemetry.io/docs/specs/semconv/database/postgresql/), sqlc names and standalone transaction commands are summaries, not guesses at `db.operation.name` from SQL text. Example spans include `GetUser`, `PREPARE GetUser`, `BATCH InsertUser`, and `COMMIT`. Successful spans use the default `Unset` status. Failures include `error.type` (SQLSTATE when available). SQL text on spans and arguments in logs remain opt-in. `poolstatus` metrics are unchanged.

## Metrics to start with

| Question | OpenTelemetry metric |
| --- | --- |
| Which database operations are slow or failing? | `db.client.operation.duration` for queries, prepares, batches, `COPY FROM`, and connects. Filter by `pgx.operation.type`, `pgx.status`, or `sqlc.query.name` and `sqlc.query.command` when available. |
| How long does an acquire take? | `pgx.pool.trace.acquire.duration` records one sample per pool acquire, including failures. The tracer also counts acquire and release hooks with `pgx.pool.trace.acquire.count` and `pgx.pool.trace.release.count`. |
| Is the pool near capacity? | `db.client.connections.usage` (used/idle) and `db.client.connection.max`. The `db.client.connections.pending_requests` gauge currently reports connections under construction, not queued callers. |
| How often do acquires wait or get canceled? | `pgx.pool.acquires`, `pgx.pool.waited_for_acquires`, and `pgx.pool.canceled_acquires`. |
| Is the pool churning connections? | `pgx.pool.connections.created` and `pgx.pool.connections.destroyed` (with destruction reason). |

`pgx.pool.acquire.duration` and `pgx.pool.acquire.wait.duration` are cumulative totals. Use the tracer histogram for tail latency. For example, p99 acquire latency in Prometheus:

```promql
histogram_quantile(0.99, sum by (le) (rate(pgx_pool_trace_acquire_duration_seconds_bucket[5m])))
```

See the [OpenTelemetry database semantic conventions](https://opentelemetry.io/docs/specs/semconv/database/) for standard metric and span names.

## Run the example

With Docker running, execute `make verify` from the repository root. It starts PostgreSQL, a [Grafana LGTM stack](https://github.com/grafana/docker-otel-lgtm), and a [sqlc workload](examples) that produces normal traffic, failed queries and batches, pool pressure, canceled acquires, and a failed connection.

Open [the Grafana dashboard](http://localhost:3000/d/sqlc-pgx-monitoring) to compare query latency with acquire latency and follow Loki logs to Tempo traces. If a default port is in use, set `GRAFANA_PORT`, `OTLP_GRPC_PORT`, or `OTLP_HTTP_PORT` before starting the stack.

- `make verify-down` stops and removes the stack.
- `make test-integration` runs the scenarios against a throwaway PostgreSQL instance with in-memory telemetry exporters. It also requires Docker.

Screenshots: [trace view](docs/tracing-1.png), [span details](docs/tracing-2.png), [metrics](docs/monitoring.png).

[MIT License](LICENSE) · [Contributing](CONTRIBUTING.md)
