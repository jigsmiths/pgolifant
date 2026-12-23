package pgconn

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func testEnv(t *testing.T, vars map[string]string) Environment {
	t.Helper()
	return Environment{Getenv: func(k string) string { return vars[k] }, Home: t.TempDir(), OSUser: "me"}
}

func writeFile(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
}

func mustResolve(t *testing.T, env Environment, args ...string) Config {
	t.Helper()
	a, err := ParseArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Resolve(a, env)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestParseArgs(t *testing.T) {
	tests := map[string]struct {
		in   []string
		want Args
	}{
		"options": {
			[]string{"-h", "db", "-p5433", "-U", "bob", "-d", "app", "-c", "select 1"},
			Args{Host: "db", Port: "5433", User: "bob", DB: "app", Rest: []string{"-c", "select 1"}},
		},
		"long options": {
			[]string{"--host=db", "--port", "5433", "--user", "bob", "--dbname=app", "--command", "select 1"},
			Args{Host: "db", Port: "5433", User: "bob", DB: "app", Rest: []string{"--command=select 1"}},
		},
		"group":                {[]string{"-XAtc", "-h", "app"}, Args{DB: "app", Rest: []string{"-X", "-A", "-t", "-c", "-h"}}},
		"positional":           {[]string{"app", "-X", "bob"}, Args{DB: "app", User: "bob", Rest: []string{"-X"}}},
		"positional after -d":  {[]string{"-d", "app", "bob"}, Args{DB: "app", User: "bob"}},
		"after double dash":    {[]string{"--", "-odd"}, Args{DB: "-odd"}},
		"list":                 {[]string{"-l"}, Args{DB: "postgres", Rest: []string{"-l"}, list: true}},
		"version":              {[]string{"--version"}, Args{InfoOnly: true, Rest: []string{"--version"}}},
		"variable with equals": {[]string{"-v", "host=x", "app"}, Args{DB: "app", Rest: []string{"-v", "host=x"}}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := ParseArgs(tt.in)
			if err != nil {
				t.Fatal(err)
			}
			if got.Host != tt.want.Host || got.Port != tt.want.Port || got.User != tt.want.User || got.DB != tt.want.DB ||
				got.InfoOnly != tt.want.InfoOnly || got.list != tt.want.list || !slices.Equal(got.Rest, tt.want.Rest) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
	for _, bad := range [][]string{{"-c"}, {"--command"}, {"a", "b", "c"}} {
		if _, err := ParseArgs(bad); err == nil {
			t.Errorf("ParseArgs(%q) succeeded", bad)
		}
	}
}

func TestParseConnInfo(t *testing.T) {
	tests := map[string]map[string]string{
		`host=db port = 5433 password='a \'b\' \\c' user=bob`: {
			"host": "db", "port": "5433", "password": `a 'b' \c`, "user": "bob"},
		`postgresql://bob:p%40ss@db:5433/app?sslmode=require&options=-c%20a%3Db`: {
			"user": "bob", "password": "p@ss", "host": "db", "port": "5433", "dbname": "app",
			"sslmode": "require", "options": "-c a=b"},
		`postgres://[::1]:5433/app`: {"host": "::1", "port": "5433", "dbname": "app"},
		`postgres://a:1,b:2/app`:    {"host": "a,b", "port": "1,2", "dbname": "app"},
		`postgres://%2Ftmp/app`:     {"host": "/tmp", "dbname": "app"},
		`postgres:///app`:           {"dbname": "app"},
		`postgres://?ssl=true`:      {"sslmode": "require"},
	}
	for in, want := range tests {
		got, err := parseConnInfo(in)
		if err != nil || !maps.Equal(got, want) {
			t.Errorf("parseConnInfo(%q) = %v, %v, want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{`password=secret oops`, `password='secret`, `postgres://u:secret@[::1/app`, `postgres://u:secret%zz@h/`} {
		_, err := parseConnInfo(bad)
		if err == nil {
			t.Errorf("parseConnInfo(%q) succeeded", bad)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("the error shows the password: %v", err)
		}
	}
}

func TestResolveOrder(t *testing.T) {
	env := testEnv(t, map[string]string{"PGHOST": "env-host", "PGPORT": "1", "PGUSER": "env-user", "PGOPTIONS": "-c x=1"})
	writeFile(t, filepath.Join(env.Home, ".pg_service.conf"),
		"# comment\n[other]\nhost=wrong\n[dev]\nhost=service-host\nport=2\n\n[last]\nhost=wrong\n", 0o600)

	c := mustResolve(t, env, "-h", "option-host", "-p", "3", "service=dev host=string-host")
	want := map[string]string{
		"host": "string-host", "port": "3", "user": "env-user", "dbname": "env-user", "options": "-c x=1",
		"service": "dev", "sslmode": "prefer",
	}
	if !maps.Equal(c.params, want) {
		t.Errorf("got %v, want %v", c.params, want)
	}
	if c.Target() != "dev" {
		t.Errorf("Target = %q", c.Target())
	}

	if c := mustResolve(t, env, "service=dev"); c.params["host"] != "service-host" || c.params["port"] != "2" {
		t.Errorf("the service file should beat the environment: %v", c.params)
	}
	if _, err := Resolve(Args{DB: "service=missing"}, env); err == nil {
		t.Error("a missing service was accepted")
	}
}

func TestTargetWithoutService(t *testing.T) {
	if got := mustResolve(t, testEnv(t, nil), "-h", "db", "app").Target(); got != "db:5432" {
		t.Errorf("Target = %q", got)
	}
}

func TestPassword(t *testing.T) {
	env := testEnv(t, nil)
	path := filepath.Join(env.Home, ".pgpass")
	writeFile(t, path, "#db:5432:app:me:no\nother:*:*:*:no\ndb:5432:*:me:to\\:ken\\\\x\ndb:*:*:*:late\n", 0o600)

	get := func(args ...string) string {
		t.Helper()
		p, err := mustResolve(t, env, args...).password()
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if got := get("-h", "db", "app"); got != `to:ken\x` {
		t.Errorf("password = %q", got)
	}
	if got := get("-h", "nowhere", "app"); got != "" {
		t.Errorf("password for an unknown host = %q", got)
	}
	if got := get("host=db password=direct"); got != "direct" {
		t.Errorf("password = %q", got)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := get("-h", "db", "app"); got != "" {
		t.Errorf("a password file that others can read was used: %q", got)
	}
}

func TestPsqlSettings(t *testing.T) {
	env := testEnv(t, map[string]string{"PGSSLMODE": "verify-full", "PGOPTIONS": "-c a=1"})
	c := mustResolve(t, env, `host=db password=secret user='o\'x y' sslrootcert=/ca channel_binding=require connect_timeout=5`)

	info := c.PsqlConnInfo(4000)
	if strings.Contains(info, "secret") {
		t.Errorf("the arguments hold the password: %s", info)
	}
	params, err := parseConnInfo(info)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"host": "db", "hostaddr": "127.0.0.1", "port": "4000", "user": "o'x y", "dbname": "o'x y", "options": "-c a=1",
		"sslmode": "disable", "gssencmode": "disable", "connect_timeout": "5",
	}
	if !maps.Equal(params, want) {
		t.Errorf("got %v, want %v", params, want)
	}

	got, err := c.PsqlEnv([]string{"HOME=/h", "PGHOST=x", "PGSSLMODE=verify-full", "PGSERVICE=s"}, "-c b=2")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"HOME=/h", "PGPASSWORD=secret", "PGOPTIONS=-c a=1 -c b=2"}; !slices.Equal(got, want) {
		t.Errorf("env = %q, want %q", got, want)
	}
}

func TestHosts(t *testing.T) {
	c := mustResolve(t, testEnv(t, nil), "host=a,b port=1,2")
	hosts, err := c.hosts()
	if err != nil || !slices.Equal(hosts, []host{{name: "a", port: "1"}, {name: "b", port: "2"}}) {
		t.Errorf("hosts = %v, %v", hosts, err)
	}
	if _, err := mustResolve(t, testEnv(t, nil), "host=a,b port=1,2,3").hosts(); err == nil {
		t.Error("a mismatched port list was accepted")
	}
}

func TestUnsafeTLSSettingsAreRejected(t *testing.T) {
	for _, connInfo := range []string{
		"host=db sslmode=verify-full",
		"host=db sslmode=verify-ca sslrootcert=/does/not/exist",
		"hostaddr=127.0.0.1 sslmode=verify-full sslrootcert=system",
		"host=db sslmode=require sslcrl=/some/file",
	} {
		c := mustResolve(t, testEnv(t, nil), connInfo)
		hosts, err := c.hosts()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.tlsConfig(c.params["sslmode"], hosts[0]); err == nil {
			t.Errorf("%q was accepted", connInfo)
		}
	}
}
