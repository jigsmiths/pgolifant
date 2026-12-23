package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"slices"
	"strings"
	"syscall"

	"github.com/jigsmiths/pgolifant/internal/config"
	"github.com/jigsmiths/pgolifant/internal/pgconn"
	"github.com/jigsmiths/pgolifant/internal/pgwire"
	"github.com/jigsmiths/pgolifant/internal/store"
)

type olifantOptions struct {
	write      bool
	noTimeout  bool
	keepValues bool
	noSummary  bool
	note       string
}

func splitOlifantOptions(args []string, cfg *config.Config) (olifantOptions, []string, error) {
	var o olifantOptions
	for len(args) > 0 {
		name, value, hasValue := strings.Cut(args[0], "=")
		switch name {
		case "--write", "--no-timeout", "--keep-values", "--no-summary":
			if hasValue {
				return o, nil, fmt.Errorf("%s takes no value", name)
			}
		case "--timeout", "--target", "--note":
			if !hasValue {
				if len(args) < 2 {
					return o, nil, fmt.Errorf("%s needs a value", name)
				}
				value, args = args[1], args[1:]
			}
		default:
			return o, args, nil
		}

		switch name {
		case "--write":
			o.write = true
		case "--no-timeout":
			o.noTimeout = true
		case "--keep-values":
			o.keepValues = true
		case "--no-summary":
			o.noSummary = true
		case "--target":
			cfg.Target = value
		case "--note":
			o.note = value
		case "--timeout":
			timeout, err := config.ParseTimeout(value)
			if err != nil {
				return o, nil, fmt.Errorf("--timeout: %w", err)
			}
			cfg.Timeout = timeout
		}
		args = args[1:]
	}
	return o, args, nil
}

func (o olifantOptions) hasNote() bool { return strings.TrimSpace(o.note) != "" }

func (o olifantOptions) serverOptions(cfg config.Config) string {
	var options []string
	if !o.write {
		options = append(options, "-c default_transaction_read_only=on")
	}
	if !o.noTimeout {
		options = append(options, fmt.Sprintf("-c statement_timeout=%d", cfg.Timeout.Milliseconds()))
	}
	return strings.Join(options, " ")
}

func runPsql(ctx context.Context, args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	options, args, err := splitOlifantOptions(args, &cfg)
	if err != nil {
		return err
	}
	psqlArgs, err := pgconn.ParseArgs(args)
	if err != nil {
		return err
	}
	if psqlArgs.InfoOnly {
		return execPsql(exec.Command(cfg.Psql, args...))
	}
	if source() == sourceClaude && !options.hasNote() {
		fmt.Fprintln(os.Stderr, noteGuidance)
		return errors.New("a note is required when Claude Code runs olifant")
	}

	env, err := environment()
	if err != nil {
		return err
	}
	conn, err := pgconn.Resolve(psqlArgs, env)
	if err != nil {
		return err
	}
	if cfg.Target == "" {
		cfg.Target = conn.Target()
	}
	return withStore(cfg, func(s *store.Store) error {
		rec := startRecorder(ctx, s, store.Run{
			Target: cfg.Target, Source: source(), ReadOnly: !options.write, KeepsValues: options.keepValues, Note: options.note,
		})
		psqlErr := proxyPsql(ctx, cfg, conn, psqlArgs, options.serverOptions(cfg), rec.record)
		if err := rec.stop(); err != nil {
			fmt.Fprintln(os.Stderr, "olifant: some queries were not saved:", err)
		}
		if !options.noSummary && !isInteractive(psqlArgs) {
			rec.summarize(ctx, os.Stderr)
		}
		return psqlErr
	})
}

func proxyPsql(ctx context.Context, cfg config.Config, conn pgconn.Config, args pgconn.Args, serverOptions string,
	record func(pgwire.Batch)) error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	proxy := pgwire.Proxy{Dial: conn.Dial, Options: serverOptions, Record: record}
	served := make(chan error, 1)
	go func() { served <- proxy.Serve(ctx, listener) }()

	port := listener.Addr().(*net.TCPAddr).Port
	cmd := exec.Command(cfg.Psql, append(slices.Clone(args.Rest), "-d", conn.PsqlConnInfo(port))...)
	psqlEnv, err := conn.PsqlEnv(os.Environ(), serverOptions)
	if err == nil {
		cmd.Env = psqlEnv
		err = execPsql(cmd)
	}
	proxyErr := errors.Join(listener.Close(), <-served)
	if err != nil && proxyErr != nil {
		fmt.Fprintln(os.Stderr, "olifant: proxy:", proxyErr)
	}
	return cmp.Or(err, proxyErr)
}

const signalExitBase = 128

func execPsql(cmd *exec.Cmd) error {
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr

	// The terminal sends Ctrl-C to psql as well, so olifant only has to survive it.
	// signal.Ignore would not do: psql would inherit it.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)

	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	go func() {
		for {
			select {
			case s := <-signals:
				if s == syscall.SIGTERM || s == syscall.SIGHUP {
					_ = cmd.Process.Signal(s)
				}
			case <-exited:
				return
			}
		}
	}()
	err := cmd.Wait()
	close(exited)

	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return err
	}
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return exitError(signalExitBase + int(status.Signal()))
	}
	return exitError(exit.ExitCode())
}

func environment() (pgconn.Environment, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return pgconn.Environment{}, err
	}
	u, err := user.Current()
	if err != nil {
		return pgconn.Environment{}, err
	}
	return pgconn.Environment{Getenv: os.Getenv, Home: home, OSUser: u.Username}, nil
}

func source() string {
	if os.Getenv("CLAUDECODE") != "" {
		return sourceClaude
	}
	return sourceUser
}

func isInteractive(args pgconn.Args) bool {
	for _, a := range args.Rest {
		if a == "-c" || a == "-f" || a == "-l" || a == "--list" ||
			strings.HasPrefix(a, "--command") || strings.HasPrefix(a, "--file") {
			return false
		}
	}
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
