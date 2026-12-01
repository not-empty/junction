package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

const (
	defaultMigrationsTable = "schema_migrations"

	DriverMySQL    = "mysql"
	DriverPostgres = "postgres"
)

type Config struct {
	DatabaseDriver  string
	DatabaseDSN     string
	MigrationsTable string
	// Optional: 0 keeps the database package defaults (25 open, 10 idle).
	DBMaxOpenConns int
	DBMaxIdleConns int
}

func Load() (Config, error) {
	err := godotenv.Load()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Config{}, fmt.Errorf("loading .env: %w", err)
	}

	driver, err := Driver()
	if err != nil {
		return Config{}, err
	}

	cfg := Config{
		DatabaseDriver:  driver,
		DatabaseDSN:     os.Getenv("DATABASE_DSN"),
		MigrationsTable: os.Getenv("MIGRATIONS_TABLE"),
	}

	if cfg.MigrationsTable == "" {
		cfg.MigrationsTable = defaultMigrationsTable
	}

	if cfg.DatabaseDSN == "" {
		return Config{}, errors.New("DATABASE_DSN is not configured")
	}

	cfg.DBMaxOpenConns, err = OptionalPositiveInt("DB_MAX_OPEN_CONNS")
	if err != nil {
		return Config{}, err
	}

	cfg.DBMaxIdleConns, err = OptionalPositiveInt("DB_MAX_IDLE_CONNS")
	if err != nil {
		return Config{}, err
	}

	return cfg, nil
}

// Driver reads DATABASE_DRIVER from the environment, defaulting to MySQL. It
// does not load .env: the caller decides whether it is loaded.
func Driver() (string, error) {
	driver := os.Getenv("DATABASE_DRIVER")

	switch driver {
	case "":
		return DriverMySQL, nil
	case DriverMySQL, DriverPostgres:
		return driver, nil
	default:
		return "", fmt.Errorf("invalid DATABASE_DRIVER %q: must be %q or %q", driver, DriverMySQL, DriverPostgres)
	}
}

// OptionalPositiveInt reads an optional count. Unset or blank is 0, which the
// callers take as "use the default" or "no limit"; zero, negative or text is
// an error, so a typo never turns a limit off.
func OptionalPositiveInt(name string) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0, nil
	}

	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s is invalid: %q", name, raw)
	}

	return value, nil
}

// OptionalSeconds reads an optional wait: a number of seconds ("2", "0.5") or
// a Go duration ("1500ms"). Unset or blank is 0.
func OptionalSeconds(name string) (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0, nil
	}

	if seconds, err := strconv.ParseFloat(raw, 64); err == nil {
		if seconds <= 0 {
			return 0, fmt.Errorf("%s is invalid: %q", name, raw)
		}
		return time.Duration(seconds * float64(time.Second)), nil
	}

	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s is invalid: %q", name, raw)
	}

	return value, nil
}
