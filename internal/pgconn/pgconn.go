package pgconn

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const defaultPort = "5432"

type Config struct {
	params  map[string]string
	home    string
	Service string
}

type Environment struct {
	Getenv func(string) string
	Home   string
	OSUser string
}

var envParams = map[string]string{
	"PGHOST": "host", "PGHOSTADDR": "hostaddr", "PGPORT": "port", "PGDATABASE": "dbname", "PGUSER": "user",
	"PGPASSWORD": "password", "PGPASSFILE": "passfile", "PGOPTIONS": "options", "PGSSLMODE": "sslmode",
	"PGSSLROOTCERT": "sslrootcert", "PGSSLCERT": "sslcert", "PGSSLKEY": "sslkey", "PGSSLCRL": "sslcrl",
	"PGSSLCRLDIR": "sslcrldir", "PGSSLSNI": "sslsni", "PGSSLMINPROTOCOLVERSION": "ssl_min_protocol_version",
	"PGSSLMAXPROTOCOLVERSION": "ssl_max_protocol_version", "PGCONNECT_TIMEOUT": "connect_timeout",
}

// Resolve applies libpq's order: connection string, options, service file, environment, defaults.
func Resolve(args Args, env Environment) (Config, error) {
	params := map[string]string{}
	fill := func(from map[string]string) {
		for k, v := range from {
			if _, exists := params[k]; !exists && v != "" {
				params[k] = v
			}
		}
	}

	options := map[string]string{"host": args.Host, "port": args.Port, "user": args.User}
	if isConnInfo(args.DB) {
		connInfo, err := parseConnInfo(args.DB)
		if err != nil {
			return Config{}, err
		}
		fill(connInfo)
	} else {
		options["dbname"] = args.DB
	}
	fill(options)

	service := params["service"]
	if service == "" {
		service = env.Getenv("PGSERVICE")
	}
	if service != "" {
		fromFile, err := readService(service, params["servicefile"], env)
		if err != nil {
			return Config{}, err
		}
		fill(fromFile)
	}

	fromEnv := map[string]string{}
	for name, param := range envParams {
		fromEnv[param] = env.Getenv(name)
	}
	fill(fromEnv)

	sslmode := "prefer"
	if params["sslrootcert"] == "system" {
		sslmode = "verify-full"
	}
	fill(map[string]string{"sslmode": sslmode, "user": env.OSUser})
	fill(map[string]string{"dbname": params["user"]})

	return Config{params: params, home: env.Home, Service: service}, nil
}

func (c Config) Target() string {
	if c.Service != "" {
		return c.Service
	}
	hosts, err := c.hosts()
	if err != nil {
		return c.params["host"]
	}
	return hosts[0].label() + ":" + hosts[0].port
}

// PsqlConnInfo sends psql to a proxy on 127.0.0.1. The real host name stays, so prompts still show it.
func (c Config) PsqlConnInfo(proxyPort int) string {
	params := map[string]string{}
	for k, v := range c.params {
		if !strings.HasPrefix(k, "ssl") {
			params[k] = v
		}
	}
	for _, k := range []string{
		"password", "passfile", "service", "servicefile", "channel_binding", "load_balance_hosts", "requiressl",
	} {
		delete(params, k)
	}
	if hosts, err := c.hosts(); err == nil && hosts[0].name != "" {
		params["host"] = hosts[0].name
	}
	params["hostaddr"] = "127.0.0.1"
	params["port"] = fmt.Sprint(proxyPort)
	params["sslmode"] = "disable"
	params["gssencmode"] = "disable"

	var parts []string
	for _, k := range slices.Sorted(maps.Keys(params)) {
		parts = append(parts, k+"="+quoteValue(params[k]))
	}
	return strings.Join(parts, " ")
}

// The extra server options also go in PGOPTIONS, which covers a \connect that leaves the proxy.
func (c Config) PsqlEnv(environ []string, options string) ([]string, error) {
	password, err := c.password()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "PGHOST", "PGHOSTADDR", "PGPORT", "PGUSER", "PGDATABASE", "PGPASSWORD", "PGSERVICE", "PGOPTIONS",
			"PGCHANNELBINDING", "PGGSSENCMODE", "PGREQUIRESSL", "PGLOADBALANCEHOSTS":
			continue
		}
		if !strings.HasPrefix(name, "PGSSL") {
			out = append(out, kv)
		}
	}
	if password != "" {
		out = append(out, "PGPASSWORD="+password)
	}
	if all := strings.TrimSpace(c.params["options"] + " " + options); all != "" {
		out = append(out, "PGOPTIONS="+all)
	}
	return out, nil
}

type host struct{ name, addr, port string }

func (h host) label() string {
	if h.name != "" {
		return h.name
	}
	if h.addr != "" {
		return h.addr
	}
	return "localhost"
}

func (c Config) hosts() ([]host, error) {
	names := strings.Split(c.params["host"], ",")
	addrs := strings.Split(c.params["hostaddr"], ",")
	ports := strings.Split(c.params["port"], ",")

	count := max(len(names), len(addrs))
	for _, list := range [][]string{names, addrs} {
		if len(list) != count && (len(list) != 1 || list[0] != "") {
			return nil, errors.New("host and hostaddr list different numbers of servers")
		}
	}
	if len(ports) != 1 && len(ports) != count {
		return nil, errors.New("port and host list different numbers of servers")
	}

	hosts := make([]host, count)
	for i := range hosts {
		hosts[i].port = ports[min(i, len(ports)-1)]
		if hosts[i].port == "" {
			hosts[i].port = defaultPort
		}
		if i < len(names) {
			hosts[i].name = names[i]
		}
		if i < len(addrs) {
			hosts[i].addr = addrs[i]
		}
	}
	return hosts, nil
}

func (c Config) password() (string, error) {
	if p := c.params["password"]; p != "" {
		return p, nil
	}
	path := c.params["passfile"]
	if path == "" {
		path = filepath.Join(c.home, ".pgpass")
	}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", nil // libpq ignores a password file that others can read
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}

	hosts, err := c.hosts()
	if err != nil {
		return "", err
	}
	for _, h := range hosts {
		name := h.label()
		if strings.HasPrefix(name, "/tmp") || name == "/var/run/postgresql" {
			name = "localhost"
		}
		want := []string{name, h.port, c.params["dbname"], c.params["user"]}
		for line := range strings.Lines(string(data)) {
			if password, ok := matchPassLine(strings.TrimRight(line, "\r\n"), want); ok {
				return password, nil
			}
		}
	}
	return "", nil
}

func matchPassLine(line string, want []string) (string, bool) {
	if strings.HasPrefix(line, "#") {
		return "", false
	}
	for _, w := range want {
		field, wildcard, rest, ok := passField(line)
		if !ok || !wildcard && field != w {
			return "", false
		}
		line = rest
	}
	password, _, _, _ := passField(line)
	return password, password != ""
}

func passField(s string) (field string, wildcard bool, rest string, more bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
		case s[i] == ':':
			return b.String(), s[:i] == "*", s[i+1:], true
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String(), false, "", false
}

func readService(name, path string, env Environment) (map[string]string, error) {
	var paths []string
	if path == "" {
		path = env.Getenv("PGSERVICEFILE")
	}
	if path != "" {
		paths = append(paths, path)
	} else {
		paths = append(paths, filepath.Join(env.Home, ".pg_service.conf"))
	}
	if dir := env.Getenv("PGSYSCONFDIR"); dir != "" {
		paths = append(paths, filepath.Join(dir, "pg_service.conf"))
	}

	for _, p := range paths {
		params, found, err := readServiceFile(p, name)
		if err != nil {
			return nil, err
		}
		if found {
			return params, nil
		}
	}
	return nil, fmt.Errorf("service %q is not in %s", name, strings.Join(paths, " or "))
}

func readServiceFile(path, name string) (params map[string]string, found bool, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()

	params = map[string]string{}
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		if line[0] == '[' {
			if found {
				break
			}
			found = line == "["+name+"]"
			continue
		}
		if !found {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, false, fmt.Errorf("%s: a line in service %q is not key=value", path, name)
		}
		params[key] = value
	}
	return params, found, lines.Err()
}
