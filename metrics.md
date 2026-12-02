# Capacity and overload protection

Load test results for an API built on this architecture (same `platform/` layers, net/http, `database/sql`, MySQL), run on a very small container, and the improvements that came out of them. Each improvement is numbered so it can be picked on its own. Items 1 to 6 are in Junction; 7 to 10 are proposals.

## Recommended size

| Setting | Value |
|---|---|
| CPU | 0.2 vCPU |
| Memory | 0.2 GB (205 MB) |
| `HTTP_MAX_IN_FLIGHT` | **16**: at most 16 requests handled at once |
| `HTTP_IN_FLIGHT_WAIT` | 0.1: a request waits up to 100 ms for a free slot, then gets 503 |
| `GOMAXPROCS` | 1 |
| `GOMEMLIMIT` | 170MiB (about 85% of the memory limit) |
| DB pool (`MaxOpenConns`) | 25 (default), always above `HTTP_MAX_IN_FLIGHT` |
| Autoscaling target | 250–280 req/s per task |

On ECS this is an EC2 launch type size (`cpu: 205`, `memory: 205`). Fargate starts at 0.25 vCPU / 512 MB, which only adds headroom.

`GOMAXPROCS` and `GOMEMLIMIT` are not part of the build: the same image runs on any size, and both go in the task's environment (see item 6).

## How it was measured

- The API ran in a cgroup v2 scope with a hard CPU quota and memory cap, the same mechanism ECS uses: `systemd-run --user --scope -p CPUQuota=20% -p MemoryMax=205M env GOMAXPROCS=1 GOMEMLIMIT=170MiB ./api`.
- Load came from k6 with an arrival-rate executor: requests are sent at a fixed rate whatever the API answers, so a slow API shows up as latency and dropped iterations instead of a lower request rate.
- The mix was read-heavy with writes: lists, detail, search, counts, about 10% inserts and updates, with authenticated requests reusing 15-minute access tokens.
- "Breakpoint" ramps the rate linearly; the report splits the timeline into 15 s windows.
- SLO used to call a window healthy: p95 ≤ 300 ms and errors ≤ 1%. A 503 from the in-flight limit counts as an error.
- Server metrics came from Prometheus (item 5): request duration histogram, in-flight gauge, rejected counter, `database/sql` pool stats, Go runtime.

The numbers belong to that API and hardware. Junction's own routes are thinner, so treat them as an order of magnitude and measure your own service.

## Results

Three breakpoint runs with the same mix, CPU capped at 0.20 and memory at 205 MB. Server p95 by request rate sent:

| Sent (req/s) | No limit | `HTTP_MAX_IN_FLIGHT=32` | **`HTTP_MAX_IN_FLIGHT=16`** |
|---:|---|---|---|
| ~306 | 7 ms | 7 ms | 7 ms |
| ~333 | 136 ms | 85 ms | **12 ms** |
| ~349 | 136 ms | 133 ms | **15 ms** |
| ~364 | 192 ms | 141 ms | **89 ms** |
| ~380 | 476 ms, 81 dropped | 169 ms | **95 ms** |
| ~392 | **1,253 ms, collapse** | 181 ms, 383 answered | **100 ms, 384 answered** |
| ~450 | — | — | **117 ms, 370 answered, 82 refused/s** |
| ~514 | — | — | **106 ms, 361 answered, 153 refused/s** |

| | No limit | 32 | **16** |
|---|---:|---:|---:|
| Sustainable rate (last window inside the SLO) | 318 req/s | 332 req/s | **378 req/s** |
| Client max latency | 3,414 ms | 402 ms | **404 ms** (at 514 req/s) |
| Server p99 (whole run) | 704 ms | 174 ms | **142 ms** |
| Goroutines, peak | 495 | 195 | 222 |
| Requests in flight, peak | 235 | 32 | **16** |
| Waits for a DB connection | 99,000 | 64,000 | **0** |
| Memory RSS, peak under load | ~40 MB | ~45 MB | **46 MB** |
| Non-503 errors | — | 0 | **0** |

What the numbers say:

1. **CPU is the limit, not memory.** CPU sat at 0.20 cores from ~300 req/s on; memory never went past 46 MB under load. 205 MB is plenty for an API that does no heavy work per request.
2. **Without a limit, overload turns into a queue for everyone.** Above ~380 req/s every new request made the others wait: p95 over 1 s, goroutines growing without bound, iterations dropped. The process does not crash, but it stops being useful until load drops.
3. **With 16 slots the API holds its ceiling.** At 35% above capacity it kept answering 360–384 req/s with p95 around 100 ms and refused the excess with 503 in under 100 ms. Refusing costs some CPU: answered requests went down about 6% while refusals reached 153/s.
4. **Fewer slots made the healthy range larger.** With 32 slots p95 was already 85 ms at 333 req/s; with 16 it was 12 ms. Fewer requests sharing one fifth of a core finish sooner each.
5. **Slots must stay below the DB pool.** 32 slots against 25 connections produced 64,000 pool waits; 16 slots produced none.
6. **About 100 ms at the ceiling is the CPU quota, not the queue.** A 0.2 quota means 20 ms of running and 80 ms frozen in every 100 ms period. A request that lands in the frozen part waits, whatever the limit. A single GC pause of ~80 ms in the stats is the same effect. The only way under it is not to run at the ceiling, hence the autoscaling target.
7. **Client latency includes the slot wait.** The limit runs before the duration metric, so the server p95 (96 ms) does not count up to `HTTP_IN_FLIGHT_WAIT` spent waiting for a slot; the client p95 for answered requests was 168 ms.

## Improvements

Items 1 and 2 go together; the others stand alone.

### 1. `Unavailable` error kind with `Retry-After`

**Status: implemented.**

`apperror.Unavailable` mapped to 503 in `httpx.statusByKind`, plus a `RetryAfter time.Duration` field on `apperror.Error`. `httpx.ResponseError` sets `Retry-After` (seconds, rounded up) when it is above zero. Any module can then say "busy, try again" without inventing its own response. `Error.Temporary()` answers true for it, so the worker and the event consumer retry it instead of discarding it as they do with the other kinds.

- Files: `platform/apperror/apperror.go`, `platform/httpx/requesttools.go`, `platform/queue/omniq.go`, `platform/event/dispatcher.go`, with tests.
- Required by item 2.

### 2. In-flight limit middleware

**Status: implemented.**

`httpserver.NewInFlightLimitMiddleware(InFlightLimit{MaxInFlight, Wait, OnReject})`, a semaphore around the handler:

- A request takes a free slot at once, or waits up to `Wait` (default 100 ms) for one. If none frees up, it gets 503 with `Retry-After: 1` and is never queued further.
- It stops waiting as soon as the client cancels.
- The slot is released with `defer`, so a panic in the handler does not leak it.
- `GET /health` skips the limit, so the load balancer does not take a busy task for a dead one and restart it at the worst moment.
- `MaxInFlight` of 0 returns the handler unchanged: no limit and no cost.
- `OnReject` is a hook for counting refusals (item 5).

Configured by `HTTP_MAX_IN_FLIGHT` (unset means no limit, `0` or negative fails at start) and `HTTP_IN_FLIGHT_WAIT` (seconds, `0.1`, or a Go duration, `100ms`). Order in `cmd/api/main.go`: Recover, CORS, **InFlightLimit**, BodyLimit. After CORS, so the browser can read the 503; before reading the body, so a refused request costs as little as possible.

- Files: `platform/httpserver/in_flight_limit_middleware.go` and its test, `cmd/api/config.go`, `cmd/api/main.go`, `.env.example`, README configuration table.
- Size it with `MaxInFlight ≈ rate × latency` (Little's law) at the rate you want to keep fast, and below the DB pool. 16 fit 0.2 vCPU; scale it with CPU, not memory.

### 3. Optional number and duration helpers in `config`

**Status: implemented.**

`config.OptionalPositiveInt(name)` and `config.OptionalSeconds(name)`: unset or blank is 0, an invalid or non-positive value is a start-up error, and seconds accept `2`, `0.5` or `1500ms`. Items 2 and 4 use them; `MAX_BODY_BYTES` still parses its own value.

### 4. DB pool from the environment

**Status: implemented.**

`DB_MAX_OPEN_CONNS` and `DB_MAX_IDLE_CONNS`, passed from `config.Config` to `database.Config` in `bootstrap.openDatabase`; unset keeps 25 / 10. Read by every mode, since all of them open the pool. Needed to keep the pool above `HTTP_MAX_IN_FLIGHT` when either changes, and to fit the database's own connection limit when many tasks run.

### 5. Prometheus metrics on a separate port

**Status: implemented.**

Optional, enabled by `METRICS_ADDR` (e.g. `:9091`). Without it there is no metrics server and no metrics middleware. A separate port keeps `/metrics` off the public listener.

- `http_server_requests_total{method,route,status}`, labelled by the mux pattern (`r.Pattern`), never by raw path, to keep cardinality bounded.
- `http_server_request_duration_seconds{method,route}` histogram.
- `http_server_requests_in_flight` gauge.
- `http_server_requests_rejected_total{method}`, fed by the `OnReject` hook from item 2.
- The `method` label keeps only GET, HEAD, POST, PUT, PATCH, DELETE and OPTIONS; any other method (CONNECT, TRACE or an arbitrary token, which `net/http` accepts) is labelled `other`, so a client cannot create one series per method.
- A collector for `database/sql` `DB.Stats()`: in use, idle, wait count, wait duration. The pool waits in the results come from it.
- Go runtime and process collectors (goroutines, GC, RSS, CPU, open files).

Lives in `platform/observability`, wired in `cmd/api/main.go`; `database.DB.Stats()` feeds the pool collector. `/metrics` is served on a private port of its own (`METRICS_ADDR`). Adds `github.com/prometheus/client_golang`. Without it a service can still be tested from the client side, but the server half of the results above (in flight, pool waits, rejected) is not visible.

### 6. Go runtime settings for small containers

**Status: implemented.**

- `GOMEMLIMIT` at about 85% of the memory limit, so the GC works harder before the kernel kills the process. The runtime does not read the cgroup memory limit by itself.
- `GOMAXPROCS=1` below one vCPU. That is what the results were measured with; more threads than the quota only adds throttling. Since Go 1.25 the default follows the cgroup CPU quota, but it never goes below 2, so a 0.2 vCPU task still runs 2 threads without it. A limit set as CPU shares instead of a quota is not seen by the runtime at all.

#### Where to set them

Both are read by the Go runtime when the process starts, before `main` runs. The binary and the image stay the same for every task size; only the environment changes.

- **ECS task definition**: in the container's `environment`, not in `command`. The image is `scratch` with `ENTRYPOINT ["/api"]`: there is no shell and no `env` binary, so anything in `command` is passed to `/api` as arguments.

  ```json
  "environment": [
    { "name": "GOMAXPROCS", "value": "1" },
    { "name": "GOMEMLIMIT", "value": "170MiB" }
  ]
  ```

- **Docker**: `docker run -e GOMAXPROCS=1 -e GOMEMLIMIT=170MiB junction`, or the same lines in a file passed with `--env-file`.
- **Not in `.env` with `go run`**: the app loads `.env` with `godotenv` inside `main`, after the runtime has already read its settings, so the values land in the environment but change nothing. Export them in the shell instead: `GOMAXPROCS=1 GOMEMLIMIT=170MiB go run ./cmd/api`.

Change them together with the task size: `GOMEMLIMIT` at about 85% of the new memory, and `GOMAXPROCS` at the vCPU count rounded down, never below 1.

To check what the process is using, `METRICS_ADDR` exposes `go_sched_gomaxprocs_threads` and `go_gc_gomemlimit_bytes`.

No code change: the README configuration table and Capacity section, and commented lines in `.env.example`. The image does not set them, since the right values depend on the task size.

### 7. Generic limit for expensive operations

**Status: proposal.**

The same semaphore as item 2, applied to one CPU- or memory-heavy operation instead of the whole server (image resizing, PDF generation, password hashing in a service that has auth). With a 205 MB cap, a handful of concurrent operations that each take tens of MB can get the process killed; a small limit with a wait returns 503 instead. Only worth adding when a module needs it; there is no such module in Junction today.

### 8. Client retry guidance

**Status: proposal.**

README guidance for whoever consumes the API:

- Retry only safe requests (GET) on 503.
- Use `Retry-After` as the base delay, with exponential backoff and jitter: `min(retryAfter × 2^attempt + random(0–1 s), 4 s)`, at most 2 retries.
- Never retry writes automatically. Show a neutral message ("could not reach the service right now, try again later") instead of exposing that the system is overloaded.

Documentation only.

### 9. Load test kit

**Status: proposal.**

A `loadtest/` folder with a k6 script (warmup, arrival-rate breakpoint, Prometheus remote write) and a report script that finds the sustainable rate (last 15 s window inside the SLO before the first violation) and splits answered (2xx) from refused (503). This lets anyone reproduce the numbers above against their own modules. It is the biggest item and pulls in k6, Prometheus and Python as development tools.

### 10. Autoscaling guidance

**Status: proposal.**

README section: scale on requests per target (e.g. ALB `RequestCountPerTarget`) at 70–75% of the measured sustainable rate (250–280 req/s per 0.2 vCPU task here), not on CPU. With a hard quota CPU reads 100% long before latency moves and stays there through overload, so it says nothing about how far over the ceiling a task is. The in-flight limit (item 2) protects the task during the minutes a scale-out takes.
