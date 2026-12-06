# Junction

**A Go backend starter where every path leads to the same business logic — and grows with you.**

Junction is the meeting point between whatever is calling you (a web app, a mobile app, a CLI, another service, a queue, an event stream) and the business rules you actually care about writing. You get a project off the ground in minutes as a plain HTTP API, and when traffic, scale, or architecture demands something different, you add a new way in — not a new version of your code.

---

## Why "Junction"

A junction is the point where several paths arrive at the same place. On a railway, it is also where a train switches lines without unloading its cargo, and where a branch line can split off and run on its own.

That is the whole idea of the project:

- **Many paths, one point.** HTTP, a queue and an event stream are different lines into the same domain. The domain doesn't know or care which one carried the request.
- **Switch lines, keep the cargo.** You ship an HTTP API because it's the fastest way to put something in front of a frontend. Six months later, the same operation needs to run off a queue, triggered by an event instead of a request. In most codebases that means a rewrite, because the business rules were written *inside* the HTTP handlers. Here the rules stay where they are; you add an entry.
- **Branch off when it grows.** Each domain is a self-contained folder that every entry reaches through the same `Module` function. When one domain outgrows the project, it moves into another Junction project and runs there as its own service — only its import paths change, since both share the same `platform/`.

```
                ┌──────────────────────────────┐
  Web    ──────▶│                              │
  Mobile ──────▶│   HTTP API        cmd/api    │──┐
  CLI    ──────▶│                              │  │
                └──────────────────────────────┘  │
                                                  │
                ┌──────────────────────────────┐  │
  Redis  ──────▶│   Queue worker    cmd/worker │──┼────▶   Your domain
                └──────────────────────────────┘  │      (business rules)
                                                  │
                ┌──────────────────────────────┐  │
  Kafka  ──────▶│   Event consumer  cmd/event  │──┘
                └──────────────────────────────┘
```

Same services. Same repositories. Same validation and error semantics. Different path in.

---

## Getting started

Requirements: Go 1.26.7+, Docker with Compose.

```
cp .env.example .env
docker compose up -d        # MySQL or Postgres, Redis and Kafka for local development
make migrate                # apply the schema in migrations/
go run ./cmd/api            # http://localhost:8080/health
```

`docker-compose.yml` only runs the infrastructure; the application runs on your machine with `go run`. Every port is bound to `127.0.0.1`, and the database and Redis load their tuned settings from `docker/`.

### Choosing the database

Junction runs on MySQL (the default) or Postgres, one per project. The choice is two lines of `.env`:

```
DATABASE_DRIVER=postgres
DATABASE_DSN=postgres://junction:junction@localhost:5432/junction?sslmode=disable
```

`.env.example` sets `COMPOSE_PROFILES=${DATABASE_DRIVER:-mysql}`, so `docker compose up` starts only that database. Run `docker compose down` before switching: the container of the previous one keeps running otherwise. `DATABASE_DRIVER` also picks the SQL dialect of the migrations the generator writes, so set it before the first `make api|worker|event|table`: the migrations in `migrations/` are written for one database and are not portable.

Repositories write their placeholders as `?` on both. On Postgres they become `$1, $2, ...` before the query is sent; a `?` inside a string literal, a quoted identifier or a comment is kept, and `??` writes a literal `?`, for the jsonb operators.

---

## Startup modes

Junction is built around the idea of **startup modes** — the way a process exposes its capabilities to the outside world.

| Mode | Entrypoint | What it does |
|------|-----------|--------------|
| **API** | `cmd/api` | Serves your domain over HTTP with routing, middleware, JSON validation, and graceful shutdown. |
| **Queue worker** | `cmd/worker` | Consumes an omniq queue on Redis. One process per queue, picked with `--queue`, with a per-job timeout and draining on shutdown. |
| **Event consumer** | `cmd/event` | Subscribes as a Kafka consumer group to every topic in the registry, with retries, backoff, and a `.dlq` topic for messages that exhaust them. |

All three are available, and all three run the same services and repositories:

```
go run ./cmd/api
go run ./cmd/worker --queue=product.create
go run ./cmd/event
```

The worker takes one queue per process, so scaling a hot queue means running more of that one. The event consumer handles every registered topic in a single process.

The path is deliberate:

1. **Start simple.** Spin up an HTTP API, expose your features, ship something real fast.
2. **Grow.** Add domains with `make api name=…`. The structure keeps them isolated and predictable as the project gets bigger.
3. **Scale sideways.** When an operation outgrows request/response, give that domain a second entry with `make worker name=…` or `make event name=…`. The business logic you already wrote comes along untouched — you write the entry point, not the feature again.

The point is that step 3 costs you very little, because step 1 never let HTTP leak into your domain in the first place.

### How each mode treats errors

Business errors are `apperror.Error` values, and every entry reads them the same way: the input was wrong, so trying again will not help. The one exception is `Unavailable` (the service is busy): `Temporary()` answers true and the worker and the event consumer treat it like any other error, so it is retried.

| Mode | `apperror.Error` | Any other error |
|------|------------------|-----------------|
| API | Mapped to its HTTP status, with `message` and `fields` | `500` with a generic body; the error is logged |
| Worker | Job discarded and logged | Job reported as failed to omniq, which applies the queue's retry policy |
| Event | Message discarded and offset committed | Retried 5 times with a linear 1s backoff, then written to `<topic>.dlq` |

| Kind | HTTP status |
|------|-------------|
| `BadRequest` | 400 |
| `Unauthorized` | 401 |
| `Forbidden` | 403 |
| `NotFound` | 404 |
| `Conflict` | 409 |
| `PayloadTooLarge` | 413 |
| `Validation` | 422 |
| `Unavailable` | 503, with `Retry-After` when `RetryAfter` is set |

---

## Scaffolding

A domain is a folder under `internal/modules/`, and each startup mode reaches it through its own thin layer. The generator creates that structure for you:

```
make api name=product        # HTTP entry,  mounts it in cmd/api/modules.go
make worker name=product     # queue entry, mounts it in cmd/worker/modules.go
make event name=product      # event entry, mounts it in cmd/event/modules.go
make status                  # domains and the entries each one has
```

Every command creates the shared core (`domain`, `repository`, `service`) when it is missing and reuses it when it is already there. There is no ordering and no prerequisite: a domain can start as a worker and gain HTTP later, or never have HTTP at all. Running the same command twice changes nothing.

The domain name accepts `product`, `order-item`, `order_item` or `OrderItem` — all four produce the same result. The table takes the domain name in snake_case, so `name=order-item` queries `order_item`. Pass `table=` when the table is named differently:

```
make api name=product table=tbl_products
```

### What gets generated

For `make api name=product`:

```
internal/modules/product/
├── domain/product.go                       entity and input structs, with validate tags
├── repository/product_repository.go        SQL with soft delete and cursor pagination
├── service/product_service.go              business rules, maps database errors to apperror
├── controller/product_controller.go        HTTP handlers   (api)
├── controller/product_routes.go            Module + routes (api)
├── consumer/product_consumer.go            job handlers    (worker)
├── consumer/product_queues.go              Module + queues (worker)
├── listener/product_listener.go            event handlers  (event)
└── listener/product_events.go              Module + topics (event)
migrations/<version>_create_product_table.{up,down}.sql
```

Each layer comes with its tests. The first command for a domain also writes its `create_<name>_table` migration; later commands find it and leave it alone.

The generated entries expose:

| Entry | Exposes |
|--------|-------|
| API | `POST /product/add`, `GET /product/list?cursor=`, `GET /product/{id}`, `PATCH /product/{id}`, `DELETE /product/{id}` |
| Worker | queue `product.create` |
| Event | topic `product.registered` |

The entity starts with a single `name` field: it is a starting point to be edited, not a schema to keep.

### Conventions in the generated code

- **IDs are ULIDs** stored as `CHAR(26)`. The database layer creates one when the input has no `id` and rejects an invalid one.
- **Deletes are soft**: they set `deleted_at`, and every read filters it out.
- **Lists use cursor pagination** over the ID, 25 per page. The response carries `page_cursor` while there is a next page.
- **HTTP responses** wrap the payload in `{"data": …}`; errors are `{"message": …, "fields": {…}}`, with `fields` holding the failed validation rule of each field.
- **Request bodies** reject unknown fields, more than one JSON object, and anything above `MAX_BODY_BYTES`.

---

## Migrations

The schema lives in `migrations/` as versioned `up`/`down` SQL pairs, applied with [golang-migrate](https://github.com/golang-migrate/migrate). The files are embedded into the `migrate` binary, so a deployed image carries its own schema.

```
make migrate                       # apply every pending migration
make migrate-down                  # roll back the last one
make migrate-status                # current version and dirty flag
make migration name=add_price      # empty pair for a change written by hand
make table name=product_tag        # create table pair, without a domain (e.g. a pivot table)
```

Migrations are append-only, and a failed one leaves the version marked dirty. `migrations/README.md` explains both, and how to recover on each database.

---

## Configuration

Every process reads its settings from environment variables. A `.env` file in the working directory is loaded when present, and variables already set in the environment win over it.

| Variable | Used by | Default | Description |
|----------|---------|---------|-------------|
| `DATABASE_DRIVER` | all | `mysql` | `mysql` or `postgres`. Also picks the dialect of generated migrations |
| `DATABASE_DSN` | all | required | MySQL DSN, e.g. `user:pass@tcp(host:3306)/db`, or Postgres URL, e.g. `postgres://user:pass@host:5432/db?sslmode=disable` |
| `MIGRATIONS_TABLE` | migrate | `schema_migrations` | Table that tracks the applied version. Give each service its own name to share one database |
| `PORT` | api | `8080` | HTTP port |
| `CORS_ALLOWED_ORIGINS` | api | required | `*`, or a comma-separated list. `https://*.example.com` matches any subdomain |
| `MAX_BODY_BYTES` | api | `1048576` | Largest accepted request body |
| `HTTP_MAX_IN_FLIGHT` | api | unset (no limit) | Requests answered at the same time. Above it a request waits for a slot, then gets `503` with `Retry-After: 1`. `GET /health` is never limited. See [Capacity](#capacity) |
| `HTTP_IN_FLIGHT_WAIT` | api | `0.1` | How long a request waits for a slot: seconds (`0.1`) or a Go duration (`100ms`) |
| `METRICS_ADDR` | all | unset (off) | Address of the Prometheus `/metrics` server, e.g. `127.0.0.1:9091`. Keep it private, and give each process on the same host its own port. See [Observability](#observability) |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | all | unset (off) | OTLP/HTTP collector for traces, e.g. `http://localhost:4318`. The other standard `OTEL_*` variables apply too |
| `OTEL_SERVICE_NAME` | all | `junction-api`, `junction-worker`, `junction-event` | Service name in the traces |
| `OTEL_TRACES_SAMPLER` | all | `parentbased_always_on` | Use `parentbased_traceidratio` with `OTEL_TRACES_SAMPLER_ARG=0.1` to keep 10% under load |
| `DB_MAX_OPEN_CONNS` | all | `25` | Connection pool size. Keep it above `HTTP_MAX_IN_FLIGHT` |
| `DB_MAX_IDLE_CONNS` | all | `10` | Idle connections kept in the pool |
| `GOMAXPROCS` | all | CPU count | Read by the Go runtime. Set `1` below one vCPU |
| `GOMEMLIMIT` | all | unset | Read by the Go runtime. About 85% of the container memory |
| `REDIS_HOST` | worker | required | omniq Redis host |
| `REDIS_PORT` | worker | required | omniq Redis port |
| `KAFKA_BROKERS` | event | required | Comma-separated broker list |
| `KAFKA_GROUP_ID` | event | `junction` | Consumer group |

Numeric settings fail at start when set to zero, a negative number or text; leave them unset for the default.

`COMPOSE_PROFILES`, `MYSQL_*`, `POSTGRES_*` and `KAFKA_PORT` in `.env.example` are only read by `docker-compose.yml`.

Every process connects to the database on start, since all entries share the same repositories. A new shared dependency is declared once, in `platform/bootstrap/deps.go`, and becomes available to every mode without touching `cmd/`.

---

## Capacity

Scale the in-flight limit with CPU, not memory, keep it below `DB_MAX_OPEN_CONNS`, and scale out on requests per task rather than on CPU: with a hard quota CPU reads 100% long before latency moves. Clients should retry only `GET` on `503`, honoring `Retry-After` with backoff and jitter.

Set `METRICS_ADDR` to measure your own service: `http_server_requests_rejected_total` counts refusals, `http_server_in_flight_wait_seconds` shows how long requests wait for a slot, and `go_sql_*` with `http_server_db_duration_seconds` show whether requests are waiting on the database.

---

## Observability

Two independent switches, both off by default and both on every process (api, worker, event):

- **Metrics**: `METRICS_ADDR` serves Prometheus `/metrics` on a private port, apart from the API.
- **Traces**: `OTEL_EXPORTER_OTLP_ENDPOINT` sends OpenTelemetry traces over OTLP/HTTP to any collector (OTel Collector, Jaeger, Tempo, a vendor). Everything else follows the standard `OTEL_*` variables.

### Traces

Every request, job and message is a span, and every database round trip is a child span of it:

```
GET /product/{id}            811µs   ← request, every middleware included
└── SELECT product           681µs   ← query, pool wait and row reading included
```

- HTTP spans continue the caller's `traceparent` and are named after the route pattern (`GET /product/{id}`), never the raw path.
- Database spans are named `<OPERATION> <table>` and carry the SQL with its placeholders. The values never reach the span.
- Event handlers continue the trace from the Kafka message's `traceparent` header. Queue jobs continue it from a `traceparent` field in the JSON payload, since omniq jobs have no headers.
- Log lines written with a context (`slog.InfoContext` and the like) carry `trace_id` and `span_id`.

Spans are exported in batches and never block a request. Under load, sample: `OTEL_TRACES_SAMPLER=parentbased_traceidratio` and `OTEL_TRACES_SAMPLER_ARG=0.1`.

### Metrics

| Metric | Labels | What it answers |
|--------|--------|-----------------|
| `http_server_request_duration_seconds` | method, route, code | How long the API takes to answer |
| `http_server_db_duration_seconds` | method, route, code | How much of that was spent waiting on the database |
| `http_server_db_queries_total` | method, route, code | Round trips per request (divide by `http_server_requests_total`) |
| `http_server_requests_total` | method, route, code | Throughput and errors |
| `http_server_requests_in_flight` | | Requests being answered now |
| `http_server_requests_rejected_total` | method | Requests refused with `503` by the in-flight limit |
| `http_server_in_flight_wait_seconds` | outcome | How long the requests that found every slot taken waited |
| `db_client_operation_duration_seconds` | operation, table | Time of each kind of query |
| `db_client_operation_errors_total` | operation, table | Failed queries (a missing row is not a failure) |
| `go_sql_*` | db_name | Connection pool: in use, idle, waits |
| `queue_jobs_total`, `queue_job_duration_seconds`, `queue_job_db_duration_seconds`, `queue_jobs_in_flight` | queue, outcome | The same for the worker. Outcome is `ok`, `discarded` or `failed` |
| `event_messages_total`, `event_message_duration_seconds`, `event_message_db_duration_seconds`, `event_messages_in_flight` | topic, outcome | The same for the event consumer |
| `go_*`, `process_*` | | Go runtime and process: goroutines, GC, memory, CPU |

The database's share of the work is one query away:

```promql
sum by (route) (rate(http_server_db_duration_seconds_sum[1m]))
  / sum by (route) (rate(http_server_request_duration_seconds_sum[1m]))
```

When traces are on, the histograms carry the trace ID of a sampled observation as an exemplar (OpenMetrics format), so a dashboard can open the trace behind a slow bucket.

---

## Docker

The `Dockerfile` builds a `scratch` image with the `api` and `migrate` binaries, statically compiled, running as an unprivileged user.

```
docker build -t junction .
docker run --rm --env-file .env -p 8080:8080 junction
docker run --rm --env-file .env --entrypoint /migrate junction up
```

`.env` is kept out of the image by `.dockerignore`, so configuration always comes from the environment. The build cross-compiles for the target platform instead of emulating it, so a multi-arch image builds at native speed:

```
docker buildx build --platform linux/amd64,linux/arm64 -t junction .
```

---

## Project structure

```
cmd/
├── api/            HTTP entrypoint; modules.go lists the mounted domains
├── worker/         omniq queue entrypoint
├── event/          Kafka entrypoint
└── migrate/        schema migrations
internal/
└── modules/        one folder per domain; health and product (generated, with every entry) ship as examples
migrations/         versioned SQL, embedded into cmd/migrate
platform/           shared building blocks, free of business rules
├── apperror/       error kinds every entry understands
├── bootstrap/      dependencies and module mounting for each mode
├── config/         .env and environment loading
├── database/       MySQL or Postgres pool, transactions, query helpers, ULIDs
├── event/          event registry, dispatcher and Kafka subscriber
├── httpserver/     server, graceful shutdown, recover, CORS, in-flight limit and body limit middleware
├── httpx/          JSON request decoding and responses
├── migration/      golang-migrate over the embedded files
├── observability/  Prometheus metrics (METRICS_ADDR) and OpenTelemetry traces (OTEL_*)
├── payload/        JSON decoding for queue and event payloads
├── queue/          queue registry and omniq adapter
└── validation/     struct validation into field errors
tools/junction/     the generator behind the make targets
docker/             MySQL, Postgres and Redis settings for docker compose
```

`database.DB.WithTx` runs a function inside a transaction carried by the context, so repositories called within it join the same transaction without changing their signatures.

---

## Testing

```
make test     # go test ./...
make cover    # total coverage
```

Generated domains include tests for the repository, service and entry layers. They run without a database: repositories are tested against `go-sqlmock` and the other layers against mocks.
