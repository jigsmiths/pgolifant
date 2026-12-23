package config

import (
	"path/filepath"
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, name := range []string{"XDG_DATA_HOME", "OLIFANT_DB", "OLIFANT_TARGET", "OLIFANT_PSQL", "OLIFANT_TIMEOUT"} {
		t.Setenv(name, "")
	}
	got, err := Load()
	want := Config{
		DBPath: filepath.Join(home, ".local", "share", "olifant", "history.db"), Psql: "psql", Timeout: 5 * time.Minute,
	}
	if err != nil || got != want {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}
}

func TestLoadFromEnvironment(t *testing.T) {
	t.Setenv("OLIFANT_DB", "/x/h.db")
	t.Setenv("OLIFANT_TARGET", "prod")
	t.Setenv("OLIFANT_PSQL", "/bin/psql")
	t.Setenv("OLIFANT_TIMEOUT", "90s")
	got, err := Load()
	want := Config{DBPath: "/x/h.db", Target: "prod", Psql: "/bin/psql", Timeout: 90 * time.Second}
	if err != nil || got != want {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}

	t.Setenv("OLIFANT_DB", "")
	t.Setenv("XDG_DATA_HOME", "/data")
	if got, err := Load(); err != nil || got.DBPath != "/data/olifant/history.db" {
		t.Errorf("got %+v, %v", got, err)
	}

	t.Setenv("OLIFANT_TIMEOUT", "soon")
	if _, err := Load(); err == nil {
		t.Error("a bad OLIFANT_TIMEOUT was accepted")
	}
}

func TestParseTimeout(t *testing.T) {
	if got, err := ParseTimeout("1m30s"); err != nil || got != 90*time.Second {
		t.Errorf("got %v, %v", got, err)
	}
	for _, bad := range []string{"0", "0s", "10us", "-1s", "5", ""} {
		if _, err := ParseTimeout(bad); err == nil {
			t.Errorf("ParseTimeout(%q) succeeded", bad)
		}
	}
}
