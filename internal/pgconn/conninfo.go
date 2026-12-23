package pgconn

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

func isConnInfo(s string) bool { return isURI(s) || strings.Contains(s, "=") }

func isURI(s string) bool {
	return strings.HasPrefix(s, "postgresql://") || strings.HasPrefix(s, "postgres://")
}

func parseConnInfo(s string) (map[string]string, error) {
	if isURI(s) {
		return parseURI(s)
	}
	return parseKeyValues(s)
}

var errConnInfo = errors.New("invalid connection string")

func parseKeyValues(s string) (map[string]string, error) {
	params := map[string]string{}
	s = strings.TrimSpace(s)
	for s != "" {
		key, rest, found := strings.Cut(s, "=")
		key = strings.TrimSpace(key)
		if !found || key == "" || strings.ContainsAny(key, " \t\r\n") {
			return nil, fmt.Errorf("%w: expected key=value", errConnInfo)
		}
		value, rest, err := readValue(strings.TrimLeft(rest, " \t\r\n"))
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", errConnInfo, key, err)
		}
		params[key] = value
		s = strings.TrimLeft(rest, " \t\r\n")
	}
	return params, nil
}

func readValue(s string) (value, rest string, err error) {
	quoted := strings.HasPrefix(s, "'")
	if quoted {
		s = s[1:]
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
		case quoted && c == '\'', !quoted && strings.IndexByte(" \t\r\n", c) >= 0:
			return b.String(), s[i+1:], nil
		default:
			b.WriteByte(c)
		}
	}
	if quoted {
		return "", "", errors.New("missing closing quote")
	}
	return b.String(), "", nil
}

// parseURI is written by hand because net/url rejects some of libpq's lists of hosts.
func parseURI(s string) (map[string]string, error) {
	params := map[string]string{}
	set := func(key, escaped string) error {
		if escaped == "" {
			return nil
		}
		value, err := url.PathUnescape(escaped)
		if err != nil {
			return fmt.Errorf("%w: bad %%-escape in %s", errConnInfo, key)
		}
		params[key] = value
		return nil
	}

	_, s, _ = strings.Cut(s, "://")
	s, query, _ := strings.Cut(s, "?")
	authority, dbname, _ := strings.Cut(s, "/")

	if i := strings.LastIndexByte(authority, '@'); i >= 0 {
		user, password, _ := strings.Cut(authority[:i], ":")
		if err := errors.Join(set("user", user), set("password", password)); err != nil {
			return nil, err
		}
		authority = authority[i+1:]
	}

	var hosts, ports []string
	for hostport := range strings.SplitSeq(authority, ",") {
		host, port, err := splitHostPort(hostport)
		if err != nil {
			return nil, err
		}
		hosts, ports = append(hosts, host), append(ports, port)
	}
	if err := errors.Join(
		set("host", trimEmptyList(hosts)), set("port", trimEmptyList(ports)), set("dbname", dbname),
	); err != nil {
		return nil, err
	}

	for pair := range strings.SplitSeq(query, "&") {
		if pair == "" {
			continue
		}
		key, value, found := strings.Cut(pair, "=")
		if !found {
			return nil, fmt.Errorf("%w: expected key=value after ?", errConnInfo)
		}
		if key == "ssl" && value == "true" {
			key, value = "sslmode", "require"
		}
		if err := set(key, value); err != nil {
			return nil, err
		}
	}
	return params, nil
}

func splitHostPort(s string) (host, port string, err error) {
	if strings.HasPrefix(s, "[") {
		end := strings.IndexByte(s, ']')
		if end < 0 {
			return "", "", fmt.Errorf("%w: missing ] after an IPv6 address", errConnInfo)
		}
		return s[1:end], strings.TrimPrefix(s[end+1:], ":"), nil
	}
	host, port, _ = strings.Cut(s, ":")
	return host, port, nil
}

func trimEmptyList(items []string) string {
	joined := strings.Join(items, ",")
	if strings.Trim(joined, ",") == "" {
		return ""
	}
	return joined
}

func quoteValue(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}
