package config

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const defaultTimeout = 5 * time.Minute

type Config struct {
	DBPath  string
	Target  string
	Psql    string
	Timeout time.Duration
}

func Load() (Config, error) {
	cfg := Config{
		DBPath:  os.Getenv("OLIFANT_DB"),
		Target:  os.Getenv("OLIFANT_TARGET"),
		Psql:    getEnv("OLIFANT_PSQL", "psql"),
		Timeout: defaultTimeout,
	}
	if cfg.DBPath == "" {
		path, err := defaultDBPath()
		if err != nil {
			return Config{}, err
		}
		cfg.DBPath = path
	}
	if v := os.Getenv("OLIFANT_TIMEOUT"); v != "" {
		timeout, err := ParseTimeout(v)
		if err != nil {
			return Config{}, fmt.Errorf("OLIFANT_TIMEOUT: %w", err)
		}
		cfg.Timeout = timeout
	}
	return cfg, nil
}

// ParseTimeout rejects values PostgreSQL would read as "no timeout".
func ParseTimeout(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("%q is not a duration such as 30s or 10m", s)
	}
	if d < time.Millisecond {
		return 0, fmt.Errorf("%q is too short; use --no-timeout to turn the limit off", s)
	}
	return d, nil
}

func defaultDBPath() (string, error) {
	dir := os.Getenv("XDG_DATA_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(dir, "olifant", "history.db"), nil
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
