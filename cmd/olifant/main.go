package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/jigsmiths/pgolifant/internal/config"
	"github.com/jigsmiths/pgolifant/internal/db"
	"github.com/jigsmiths/pgolifant/internal/store"
)

var version = "dev"

const usage = `olifant runs psql and remembers every query, plan and timing.

Usage:
  olifant psql [olifant options] [psql options]   run psql through olifant
  olifant history [-n N] [--target T] [--all]     list the latest runs
  olifant history [-n N] ID                       list every run of the same query as run ID
  olifant search [-n N] [--target T] WORDS        find runs by their SQL or note
  olifant show ID                                 print a run's SQL and plan
  olifant diff ID [ID]                            compare two runs, or a run with the one before it
  olifant hook                                    Claude Code PreToolUse hook
  olifant version

Options for olifant psql, which go before psql's own:
  --write           allow writes; the default is read-only
  --timeout 10m     statement timeout; the default is 5m
  --no-timeout      no statement timeout
  --target NAME     name of the server in the history
  --note TEXT       save a note with each query, such as what you changed
  --keep-values     save literals and comments instead of masking them
  --no-summary      do not compare with earlier runs afterwards
`

type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func main() {
	err := run(context.Background(), os.Args[1:], os.Stdout)
	var exit exitError
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
	case errors.As(err, &exit):
		os.Exit(int(exit))
	default:
		fmt.Fprintln(os.Stderr, "olifant:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		_, err := fmt.Fprint(out, usage)
		return err
	}
	switch command, rest := args[0], args[1:]; command {
	case "psql":
		return runPsql(ctx, rest)
	case "history":
		return runHistory(ctx, rest, out)
	case "search":
		return runSearch(ctx, rest, out)
	case "show":
		return runShow(ctx, rest, out)
	case "diff":
		return runDiff(ctx, rest, out)
	case "hook":
		return runHook(os.Stdin, out)
	case "version", "--version":
		_, err := fmt.Fprintln(out, "olifant", version)
		return err
	case "help", "--help", "-h":
		_, err := fmt.Fprint(out, usage)
		return err
	default:
		return fmt.Errorf("unknown command %q; see olifant help", command)
	}
}

func withStore(cfg config.Config, use func(*store.Store) error) (err error) {
	conn, err := db.Connect(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open history: %w", err)
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	return use(store.New(conn))
}
