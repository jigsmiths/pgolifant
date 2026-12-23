package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/jigsmiths/pgolifant/internal/mask"
	"github.com/jigsmiths/pgolifant/internal/pgwire"
	"github.com/jigsmiths/pgolifant/internal/store"
)

const (
	sourceClaude = "claude"
	sourceUser   = "user"

	recordQueue   = 1024
	summaryLength = 5

	interrupted = "the connection closed before the query finished"
)

type recorder struct {
	store    *store.Store
	template store.Run
	queue    chan pgwire.Batch
	done     chan struct{}
	recent   []store.Run
	errs     []error
}

func startRecorder(ctx context.Context, s *store.Store, template store.Run) *recorder {
	r := &recorder{
		store: s, template: template,
		queue: make(chan pgwire.Batch, recordQueue), done: make(chan struct{}),
	}
	go func() {
		defer close(r.done)
		for batch := range r.queue {
			r.save(ctx, batch)
		}
	}()
	return r
}

func (r *recorder) record(s pgwire.Batch) { r.queue <- s }

func (r *recorder) stop() error {
	close(r.queue)
	<-r.done
	return errors.Join(r.errs...)
}

func (r *recorder) save(ctx context.Context, s pgwire.Batch) {
	run := toRun(r.template, s)
	id, err := r.store.Save(ctx, run)
	if err != nil {
		r.errs = append(r.errs, err)
		return
	}
	run.ID = id
	if run.Catalog {
		return
	}
	r.recent = append(r.recent, run)
	if len(r.recent) > summaryLength {
		r.recent = r.recent[1:]
	}
}

func toRun(template store.Run, s pgwire.Batch) store.Run {
	run := template
	run.StartedAt = s.StartedAt
	run.Database, run.User = s.Database, s.User
	run.DurationMS = float64(s.Duration.Microseconds()) / 1000
	run.Rows = sql.NullInt64{Int64: s.Rows, Valid: s.HasRows}
	run.Fingerprint, run.Kind = mask.Fingerprint(s.SQL)
	run.ValuesHash = sql.NullString{String: mask.ValuesHash(s.SQL), Valid: true}
	run.Catalog = strings.Contains(s.SQL, "pg_catalog.") || repeatsSessionOption.MatchString(s.SQL)
	run.ErrorCode, run.ErrorMessage = s.ErrorCode, s.ErrorMessage
	if s.Interrupted && s.ErrorCode == "" {
		run.ErrorMessage = interrupted
	}

	plan := strings.Join(s.Plans, "\n\n")
	if len(s.Plans) == 1 {
		if text, ok := mask.ExecutionTime(plan); ok {
			if ms, err := strconv.ParseFloat(text, 64); err == nil {
				run.Kind = mask.Analyze
				run.ExecutionMS = sql.NullFloat64{Float64: ms, Valid: true}
			}
		}
	}

	if run.KeepsValues {
		run.SQL, run.Plan = s.SQL, plan
		return run
	}
	run.SQL, run.Plan = mask.SQL(s.SQL), mask.Plan(plan)
	if quotesValues(run.ErrorCode) {
		run.ErrorMessage = ""
	}
	return run
}

var repeatsSessionOption = regexp.MustCompile(`(?i)^\s*set\s+(?:session\s+)?(?:` +
	`statement_timeout\s*(?:=|\s+to\s)[^;]*|` +
	`default_transaction_read_only\s*(?:=|\s+to\s)\s*'?(?:on|true|1)'?` +
	`)\s*;?\s*$`)

// quotesValues reports whether PostgreSQL puts values from the query or the data in this error's message.
func quotesValues(code string) bool {
	const syntaxError = "42601"
	return strings.HasPrefix(code, "22") || strings.HasPrefix(code, "P0") || code == syntaxError
}

func (r *recorder) summarize(ctx context.Context, out io.Writer) {
	for _, run := range r.recent {
		if run.Failed() || run.Kind == mask.Explain {
			continue
		}
		c, err := r.store.Compare(ctx, run)
		if err != nil {
			_, _ = fmt.Fprintln(out, "olifant: comparing with earlier runs:", err)
			return
		}
		if c.Count == 0 {
			continue
		}
		values := ""
		if compareValues(run, c.Last) == valuesDiffer {
			values = ", different values"
		}
		_, _ = fmt.Fprintf(out, "olifant: run %d took %s; last time %s (run %d, %s%s), best of %d earlier: %s\n",
			run.ID, formatMS(run.TimeMS()), formatMS(c.Last.TimeMS()), c.Last.ID, formatTime(c.Last.StartedAt), values,
			c.Count, formatMS(c.BestMS))
	}
}
