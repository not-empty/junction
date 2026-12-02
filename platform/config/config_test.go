package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadDBPool(t *testing.T) {
	cases := []struct {
		name               string
		open, idle         string
		wantOpen, wantIdle int
		wantErr            string
	}{
		{name: "unset keeps the defaults", wantOpen: 0, wantIdle: 0},
		{name: "both set", open: "100", idle: " 50 ", wantOpen: 100, wantIdle: 50},
		{name: "zero is invalid", open: "0", wantErr: "DB_MAX_OPEN_CONNS is invalid"},
		{name: "negative is invalid", idle: "-1", wantErr: "DB_MAX_IDLE_CONNS is invalid"},
		{name: "text is invalid", open: "many", wantErr: "DB_MAX_OPEN_CONNS is invalid"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("DATABASE_DRIVER", "")
			t.Setenv("DATABASE_DSN", "user:pass@tcp(localhost:3306)/db")
			t.Setenv("DB_MAX_OPEN_CONNS", c.open)
			t.Setenv("DB_MAX_IDLE_CONNS", c.idle)

			cfg, err := Load()

			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.DBMaxOpenConns != c.wantOpen || cfg.DBMaxIdleConns != c.wantIdle {
				t.Errorf("pool = %d open / %d idle, want %d / %d", cfg.DBMaxOpenConns, cfg.DBMaxIdleConns, c.wantOpen, c.wantIdle)
			}
		})
	}
}

func TestOptionalPositiveInt(t *testing.T) {
	cases := []struct {
		raw     string
		want    int
		wantErr bool
	}{
		{raw: "", want: 0},
		{raw: "  ", want: 0},
		{raw: "16", want: 16},
		{raw: " 8 ", want: 8},
		{raw: "0", wantErr: true},
		{raw: "-1", wantErr: true},
		{raw: "1.5", wantErr: true},
		{raw: "many", wantErr: true},
	}

	for _, c := range cases {
		t.Setenv("TEST_COUNT", c.raw)

		got, err := OptionalPositiveInt("TEST_COUNT")

		if (err != nil) != c.wantErr || got != c.want {
			t.Errorf("%q = %d, %v; want %d, error %v", c.raw, got, err, c.want, c.wantErr)
		}
		if err != nil && !strings.Contains(err.Error(), "TEST_COUNT is invalid") {
			t.Errorf("%q: error %q does not name the variable", c.raw, err)
		}
	}
}

func TestOptionalSeconds(t *testing.T) {
	cases := []struct {
		raw     string
		want    time.Duration
		wantErr bool
	}{
		{raw: "", want: 0},
		{raw: "2", want: 2 * time.Second},
		{raw: "0.1", want: 100 * time.Millisecond},
		{raw: "1500ms", want: 1500 * time.Millisecond},
		{raw: "0", wantErr: true},
		{raw: "-1", wantErr: true},
		{raw: "0s", wantErr: true},
		{raw: "soon", wantErr: true},
	}

	for _, c := range cases {
		t.Setenv("TEST_WAIT", c.raw)

		got, err := OptionalSeconds("TEST_WAIT")

		if (err != nil) != c.wantErr || got != c.want {
			t.Errorf("%q = %v, %v; want %v, error %v", c.raw, got, err, c.want, c.wantErr)
		}
	}
}
