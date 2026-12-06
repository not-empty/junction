package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/not-empty/junction/platform/bootstrap"
	"github.com/not-empty/junction/platform/httpserver"
	"github.com/not-empty/junction/platform/observability"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})))

	err := run()
	if err != nil {
		slog.Error("application stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	deps, closeDeps, err := bootstrap.MountDeps(ctx)
	if err != nil {
		return err
	}

	defer closeDeps()

	// Metrics on METRICS_ADDR, a private port apart from the API's; traces to
	// OTEL_EXPORTER_OTLP_ENDPOINT. Either, both or none.
	telemetry, err := observability.Setup(ctx, observability.Options{
		Service:     "junction-api",
		MetricsAddr: cfg.MetricsAddr,
		DB:          deps.DB,
	})
	if err != nil {
		return err
	}

	defer telemetry.Shutdown()

	app := httpserver.NewAPIServer(
		":"+cfg.Port,
		bootstrap.MountHTTP(deps, modules),
	)

	inFlightLimit := httpserver.InFlightLimit{
		MaxInFlight: cfg.MaxInFlight,
		Wait:        cfg.InFlightWait,
		OnReject:    telemetry.OnReject(),
		OnWait:      telemetry.OnWait(),
	}
	if cfg.MaxInFlight > 0 {
		wait := cfg.InFlightWait
		if wait <= 0 {
			wait = httpserver.DefaultInFlightWait
		}
		slog.Info("in-flight limit", "max_in_flight", cfg.MaxInFlight, "wait", wait)
	}

	// Outermost, so the request's span covers every other middleware.
	if outer := telemetry.OuterMiddleware(); outer != nil {
		app.UseMiddleware(outer)
	}

	app.UseMiddleware(httpserver.RecoverMiddleware)
	app.UseMiddleware(httpserver.NewCorsMiddleware(cfg.CORSAllowedOrigins))
	// After CORS, so a refusal carries the CORS headers and the preflight never
	// takes a slot; before the body limit, so a refusal reads nothing.
	app.UseMiddleware(httpserver.NewInFlightLimitMiddleware(inFlightLimit))
	app.UseMiddleware(httpserver.NewBodyLimitMiddleware(cfg.MaxBodyBytes))

	// Innermost, so it sees the route pattern the mux matched.
	if inner := telemetry.InnerMiddleware(); inner != nil {
		app.UseMiddleware(inner)
	}

	return app.Run(ctx)
}
