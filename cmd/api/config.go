package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/not-empty/junction/platform/config"
)

const (
	defaultPort         = "8080"
	defaultMaxBodyBytes = 1 << 20
)

type Config struct {
	Port               string
	CORSAllowedOrigins []string
	MaxBodyBytes       int64
	// Optional: 0 is no limit. Above it a request waits up to InFlightWait
	// for a slot, then gets 503 with Retry-After.
	MaxInFlight  int
	InFlightWait time.Duration
	// Optional: without it there is no metrics server nor metrics middleware.
	MetricsAddr string
}

func loadConfig() (Config, error) {
	_, err := config.Load()
	if err != nil {
		return Config{}, fmt.Errorf("invalid configuration: %w", err)
	}

	cfg := Config{
		Port:         defaultPort,
		MaxBodyBytes: defaultMaxBodyBytes,
	}

	if port := os.Getenv("PORT"); port != "" {
		_, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return Config{}, fmt.Errorf("PORT is invalid: %q", port)
		}

		cfg.Port = port
	}

	for _, origin := range strings.Split(os.Getenv("CORS_ALLOWED_ORIGINS"), ",") {
		origin = strings.TrimSpace(origin)

		if origin != "" {
			cfg.CORSAllowedOrigins = append(cfg.CORSAllowedOrigins, origin)
		}
	}

	if len(cfg.CORSAllowedOrigins) == 0 {
		return Config{}, errors.New("CORS_ALLOWED_ORIGINS is not configured")
	}

	if rawMaxBody := os.Getenv("MAX_BODY_BYTES"); rawMaxBody != "" {
		maxBody, err := strconv.ParseInt(rawMaxBody, 10, 64)
		if err != nil || maxBody <= 0 {
			return Config{}, fmt.Errorf("MAX_BODY_BYTES is invalid: %q", rawMaxBody)
		}

		cfg.MaxBodyBytes = maxBody
	}

	cfg.MaxInFlight, err = config.OptionalPositiveInt("HTTP_MAX_IN_FLIGHT")
	if err != nil {
		return Config{}, err
	}

	cfg.InFlightWait, err = config.OptionalSeconds("HTTP_IN_FLIGHT_WAIT")
	if err != nil {
		return Config{}, err
	}

	cfg.MetricsAddr = strings.TrimSpace(os.Getenv("METRICS_ADDR"))

	return cfg, nil
}
