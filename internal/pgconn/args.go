package pgconn

import (
	"fmt"
	"slices"
	"strings"
)

type Args struct {
	Host, Port, User, DB string
	Rest                 []string
	InfoOnly             bool
	list                 bool
}

const (
	shortWithValue = "cdfFhLopPRTUv"
	shortInfo      = "V?"
)

var (
	longWithValue = []string{
		"command", "dbname", "field-separator", "file", "host", "log-file", "output", "port", "pset",
		"record-separator", "set", "table-attr", "username", "variable",
	}
	longWithoutValue = []string{
		"csv", "echo-all", "echo-errors", "echo-hidden", "echo-queries", "expanded", "field-separator-zero", "help",
		"html", "list", "no-align", "no-password", "no-psqlrc", "no-readline", "password", "quiet",
		"record-separator-zero", "single-line", "single-step", "single-transaction", "tuples-only", "version",
	}
)

func ParseArgs(args []string) (Args, error) {
	var a Args
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			positional = append(positional, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(arg, "--"):
			name, value, hasValue := strings.Cut(arg[2:], "=")
			name = expandLong(name)
			if slices.Contains(longWithValue, name) && !hasValue {
				if i++; i == len(args) {
					return Args{}, fmt.Errorf("psql option --%s needs a value", name)
				}
				value = args[i]
				arg += "=" + value
			}
			a.long(name, value, arg)
		case len(arg) > 1 && arg[0] == '-':
			used, err := a.short(arg[1:], args[i+1:])
			if err != nil {
				return Args{}, err
			}
			i += used
		default:
			positional = append(positional, arg)
		}
	}

	if len(positional) > 0 && a.DB == "" {
		a.DB, positional = positional[0], positional[1:]
	}
	if len(positional) > 0 && a.User == "" {
		a.User, positional = positional[0], positional[1:]
	}
	if len(positional) > 0 {
		return Args{}, fmt.Errorf("unexpected psql argument %q", positional[0])
	}
	if a.list && a.DB == "" {
		a.DB = "postgres" // psql's own default for --list
	}
	return a, nil
}

func (a *Args) long(name, value, original string) {
	switch name {
	case "host":
		a.Host = value
		return
	case "port":
		a.Port = value
		return
	case "username":
		a.User = value
		return
	case "dbname":
		a.DB = value
		return
	case "help", "version":
		a.InfoOnly = true
	case "list":
		a.list = true
	}
	a.Rest = append(a.Rest, original)
}

func (a *Args) short(group string, following []string) (int, error) {
	for i := range len(group) {
		c := group[i]
		if strings.IndexByte(shortWithValue, c) < 0 {
			if strings.IndexByte(shortInfo, c) >= 0 {
				a.InfoOnly = true
			}
			if c == 'l' {
				a.list = true
			}
			a.Rest = append(a.Rest, "-"+string(c))
			continue
		}
		value, used := group[i+1:], 0
		if value == "" {
			if len(following) == 0 {
				return 0, fmt.Errorf("psql option -%c needs a value", c)
			}
			value, used = following[0], 1
		}
		switch c {
		case 'h':
			a.Host = value
		case 'p':
			a.Port = value
		case 'U':
			a.User = value
		case 'd':
			a.DB = value
		default:
			a.Rest = append(a.Rest, "-"+string(c), value)
		}
		return used, nil
	}
	return 0, nil
}

// expandLong completes an unambiguous abbreviation, which getopt_long accepts.
func expandLong(name string) string {
	var matches []string
	for _, known := range slices.Concat(longWithValue, longWithoutValue) {
		if known == name {
			return name
		}
		if strings.HasPrefix(known, name) {
			matches = append(matches, known)
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	return name
}
