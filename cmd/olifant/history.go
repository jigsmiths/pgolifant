package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jigsmiths/pgolifant/internal/config"
	"github.com/jigsmiths/pgolifant/internal/store"
)

const defaultLimit = 20

func listFlags(name string, f *store.Filter) *flag.FlagSet {
	flags := flag.NewFlagSet("olifant "+name, flag.ContinueOnError)
	flags.IntVar(&f.Limit, "n", defaultLimit, "how many runs to list")
	flags.StringVar(&f.Target, "target", "", "only list runs on this target")
	flags.BoolVar(&f.IncludeCatalog, "all", false, "include psql's own pg_catalog queries and SETs of the timeout and read-only settings")
	return flags
}

func runHistory(ctx context.Context, args []string, out io.Writer) error {
	var filter store.Filter
	flags := listFlags("history", &filter)
	if err := flags.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	return withStore(cfg, func(s *store.Store) error {
		if flags.NArg() == 0 {
			runs, err := s.List(ctx, filter)
			if err != nil {
				return err
			}
			return printRuns(out, runs)
		}
		run, err := getRun(ctx, s, flags.Args())
		if err != nil {
			return err
		}
		runs, err := s.Same(ctx, run, filter.Limit)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(out, "%s\n\n", run.SQL); err != nil {
			return err
		}
		return printRuns(out, runs, valuesColumn(run))
	})
}

type column struct {
	header string
	cell   func(store.Run) string
}

const (
	valuesSame    = "same"
	valuesDiffer  = "differ"
	valuesUnknown = "-"
)

func compareValues(a, b store.Run) string {
	switch {
	case !a.ValuesHash.Valid || !b.ValuesHash.Valid:
		return valuesUnknown
	case a.ValuesHash == b.ValuesHash:
		return valuesSame
	}
	return valuesDiffer
}

func valuesColumn(run store.Run) column {
	return column{"VALUES", func(r store.Run) string { return compareValues(run, r) }}
}

func runShow(ctx context.Context, args []string, out io.Writer) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	return withStore(cfg, func(s *store.Store) error {
		run, err := getRun(ctx, s, args)
		if err != nil {
			return err
		}
		return printRun(out, run)
	})
}

func getRun(ctx context.Context, s *store.Store, args []string) (store.Run, error) {
	if len(args) != 1 {
		return store.Run{}, errors.New("give one run ID, as listed by olifant history")
	}
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		return store.Run{}, fmt.Errorf("%q is not a run ID", args[0])
	}
	return s.Get(ctx, id)
}

const sameNoteAsAbove = `"`

// The note goes last because tabwriter does not pad for text after a line's final tab.
func printRuns(out io.Writer, runs []store.Run, extra ...column) error {
	if len(runs) == 0 {
		_, err := fmt.Fprintln(out, "No runs found.")
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprint(w, "ID\tWHEN\tTARGET\tBY\tKIND\tTIME\tROWS\t")
	for _, c := range extra {
		_, _ = fmt.Fprint(w, c.header, "\t")
	}
	_, _ = fmt.Fprintln(w, "SQL\tNOTE")
	for i, r := range runs {
		rows := "-"
		if r.Rows.Valid {
			rows = strconv.FormatInt(r.Rows.Int64, 10)
		}
		_, _ = fmt.Fprintf(w, "%d\t%s\t%s/%s\t%s\t%s\t%s\t%s\t", r.ID, formatTime(r.StartedAt), r.Target, r.Database,
			r.Source, r.Kind, formatOutcome(r), rows)
		for _, c := range extra {
			_, _ = fmt.Fprint(w, c.cell(r), "\t")
		}
		note := strings.Join(strings.Fields(r.Note), " ")
		if i > 0 && note != "" && r.Note == runs[i-1].Note {
			note = sameNoteAsAbove
		}
		_, _ = fmt.Fprintln(w, strings.TrimRight(preview(r)+"\t"+note, "\t"))
	}
	return w.Flush()
}

func printRun(out io.Writer, r store.Run) error {
	var b strings.Builder
	field := func(name, value string) {
		if value != "" {
			fmt.Fprintf(&b, "%-10s%s\n", name, value)
		}
	}
	field("run", strconv.FormatInt(r.ID, 10))
	field("when", formatTime(r.StartedAt))
	field("target", r.Target+"/"+r.Database)
	field("by", r.Source+" as "+r.User)
	field("client", formatMS(r.DurationMS))
	if r.ExecutionMS.Valid {
		field("server", formatMS(r.ExecutionMS.Float64))
	}
	if r.Rows.Valid {
		field("rows", strconv.FormatInt(r.Rows.Int64, 10))
	}
	field("error", strings.TrimSpace(r.ErrorCode+" "+r.ErrorMessage))
	field("note", r.Note)
	fmt.Fprintf(&b, "\n%s\n", r.SQL)
	if r.Plan != "" {
		fmt.Fprintf(&b, "\n%s\n", r.Plan)
	}
	_, err := io.WriteString(out, b.String())
	return err
}

const previewLength = 80

func preview(r store.Run) string {
	text := strings.Join(strings.Fields(r.SQL), " ")
	if runes := []rune(text); len(runes) > previewLength {
		return string(runes[:previewLength-3]) + "..."
	}
	return text
}

func formatOutcome(r store.Run) string {
	if r.Failed() {
		return formatMS(r.TimeMS()) + " failed"
	}
	return formatMS(r.TimeMS())
}

func formatMS(ms float64) string {
	switch {
	case ms < 10:
		return fmt.Sprintf("%.2f ms", ms)
	case ms < 1000:
		return fmt.Sprintf("%.0f ms", ms)
	case ms < 60_000:
		return fmt.Sprintf("%.2f s", ms/1000)
	}
	return time.Duration(ms * float64(time.Millisecond)).Round(time.Second).String()
}

func formatTime(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }
