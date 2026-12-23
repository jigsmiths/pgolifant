package main

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/jigsmiths/pgolifant/internal/config"
	"github.com/jigsmiths/pgolifant/internal/store"
)

func runSearch(ctx context.Context, args []string, out io.Writer) error {
	var filter store.Filter
	flags := listFlags("search", &filter)
	if err := flags.Parse(args); err != nil {
		return err
	}
	filter.Text = strings.Join(flags.Args(), " ")
	if strings.TrimSpace(filter.Text) == "" {
		return errors.New("give at least one word to search for")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	return withStore(cfg, func(s *store.Store) error {
		runs, err := s.List(ctx, filter)
		if err != nil {
			return err
		}
		return printRuns(out, runs)
	})
}
