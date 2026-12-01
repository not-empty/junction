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

	// Metrics are served on METRICS_ADDR, a private port apart from the API's.
	var metrics *observability.Metrics
	if cfg.MetricsAddr != "" {
		metrics = observability.New()
		metrics.RegisterDB("main", deps.DB)
	}

	app := httpserver.NewAPIServer(
		":"+cfg.Port,
		bootstrap.MountHTTP(deps, modules),
	)

	inFlightLimit := httpserver.InFlightLimit{MaxInFlight: cfg.MaxInFlight, Wait: cfg.InFlightWait}
	if metrics != nil {
		inFlightLimit.OnReject = metrics.CountRejected
	}
	if cfg.MaxInFlight > 0 {
		wait := cfg.InFlightWait
		if wait <= 0 {
			wait = httpserver.DefaultInFlightWait
		}
		slog.Info("in-flight limit", "max_in_flight", cfg.MaxInFlight, "wait", wait)
	}

	app.UseMiddleware(httpserver.RecoverMiddleware)
	app.UseMiddleware(httpserver.NewCorsMiddleware(cfg.CORSAllowedOrigins))
	// After CORS, so a refusal carries the CORS headers and the preflight never
	// takes a slot; before the body limit, so a refusal reads nothing.
	app.UseMiddleware(httpserver.NewInFlightLimitMiddleware(inFlightLimit))
	app.UseMiddleware(httpserver.NewBodyLimitMiddleware(cfg.MaxBodyBytes))

	if metrics != nil {
		// Innermost, so it sees the route pattern the mux matched.
		app.UseMiddleware(metrics.Middleware)

		go func() {
			err := metrics.Serve(ctx, cfg.MetricsAddr)
			if err != nil {
				slog.Error("metrics server stopped", "error", err)
			}
		}()
	}

	return app.Run(ctx)
}
