package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/jigsmiths/pgolifant/internal/config"
	"github.com/jigsmiths/pgolifant/internal/store"
)

func runDiff(ctx context.Context, args []string, out io.Writer) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	return withStore(cfg, func(s *store.Store) error {
		before, after, err := runsToDiff(ctx, s, args)
		if err != nil {
			return err
		}
		return printDiff(out, before, after)
	})
}

func runsToDiff(ctx context.Context, s *store.Store, args []string) (before, after store.Run, err error) {
	switch len(args) {
	case 1:
		if after, err = getRun(ctx, s, args); err != nil {
			return before, after, err
		}
		c, err := s.Compare(ctx, after)
		if err != nil {
			return before, after, err
		}
		if c.Count == 0 {
			return before, after, fmt.Errorf("run %d has no earlier run of the same query; give two run IDs", after.ID)
		}
		return c.Last, after, nil
	case 2:
		if before, err = getRun(ctx, s, args[:1]); err != nil {
			return before, after, err
		}
		after, err = getRun(ctx, s, args[1:])
		return before, after, err
	}
	return before, after, errors.New("give one or two run IDs, as listed by olifant history")
}

func printDiff(out io.Writer, before, after store.Run) error {
	var b strings.Builder
	if before.Fingerprint != after.Fingerprint {
		fmt.Fprintf(&b, "olifant: runs %d and %d are different queries\n\n", before.ID, after.ID)
	}

	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	row := func(name string, cell func(store.Run) string) {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", name, cell(before), cell(after))
	}
	row("", func(r store.Run) string { return fmt.Sprintf("run %d", r.ID) })
	row("when", func(r store.Run) string { return formatTime(r.StartedAt) })
	row("target", func(r store.Run) string { return r.Target + "/" + r.Database })
	_, _ = fmt.Fprintf(w, "time\t%s\t%s\n", formatOutcome(before),
		strings.TrimSpace(formatOutcome(after)+"  "+speedChange(before, after)))
	if before.Plan != "" || after.Plan != "" {
		row("buffers", func(r store.Run) string { return statsOf(r.Plan).buffers })
		row("read I/O", func(r store.Run) string { return statsOf(r.Plan).readIO })
		row("filtered", func(r store.Run) string { return statsOf(r.Plan).filtered })
	}
	_, _ = fmt.Fprintf(w, "values\t%s\n", compareValues(before, after))
	if err := w.Flush(); err != nil {
		return err
	}

	b.WriteByte('\n')
	if missing := withoutPlan(before, after); len(missing) > 0 {
		for _, r := range missing {
			fmt.Fprintf(&b, "run %d has no plan; run it with EXPLAIN (ANALYZE, BUFFERS) to compare plans\n", r.ID)
		}
	} else {
		for _, line := range diffLines(linesToDiff(before.Plan), linesToDiff(after.Plan)) {
			b.WriteString(line + "\n")
		}
	}

	separator := "\n"
	for _, r := range []store.Run{before, after} {
		if note := strings.Join(strings.Fields(r.Note), " "); note != "" {
			fmt.Fprintf(&b, "%snote %d: %s\n", separator, r.ID, note)
			separator = ""
		}
	}
	_, err := io.WriteString(out, b.String())
	return err
}

func withoutPlan(runs ...store.Run) []store.Run {
	var missing []store.Run
	for _, r := range runs {
		if r.Plan == "" {
			missing = append(missing, r)
		}
	}
	return missing
}

func speedChange(before, after store.Run) string {
	a, b := before.TimeMS(), after.TimeMS()
	switch {
	case before.Failed() || after.Failed() || a <= 0 || b <= 0:
		return ""
	case b > a:
		return formatRatio(b/a) + " slower"
	}
	return formatRatio(a/b) + " faster"
}

func formatRatio(ratio float64) string {
	if ratio < 10 {
		return fmt.Sprintf("%.1fx", ratio)
	}
	return fmt.Sprintf("%.0fx", ratio)
}

const notInPlan = "-"

type planStats struct {
	buffers  string
	readIO   string
	filtered string
}

const betweenPlansOfOneRun = "\n\n"

var (
	sharedBuffers   = regexp.MustCompile(`(?m)^\s*Buffers: shared(?: hit=(\d+))?(?: read=(\d+))?`)
	ioReadTime      = regexp.MustCompile(`(?m)^\s*I/O Timings: (?:shared )?read=([0-9.]+)`)
	removedByFilter = regexp.MustCompile(`(?m)^\s*Rows Removed by Filter: (\d+)`)
)

// A plan's first Buffers and I/O Timings lines belong to its top node, so they are the totals for that plan.
func statsOf(plans string) planStats {
	stats := planStats{notInPlan, notInPlan, notInPlan}
	var hit, read, filtered int64
	var readMS float64
	for plan := range strings.SplitSeq(plans, betweenPlansOfOneRun) {
		nodes, _, _ := strings.Cut("\n"+plan, "\nPlanning")
		if m := sharedBuffers.FindStringSubmatch(nodes); m != nil {
			hit, read = hit+countOrZero(m[1]), read+countOrZero(m[2])
			stats.buffers = fmt.Sprintf("%d hit, %d read", hit, read)
		}
		if m := ioReadTime.FindStringSubmatch(nodes); m != nil {
			ms, _ := strconv.ParseFloat(m[1], 64)
			readMS += ms
			stats.readIO = formatMS(readMS)
		}
		for _, m := range removedByFilter.FindAllStringSubmatch(nodes, -1) {
			filtered += countOrZero(m[1])
			stats.filtered = fmt.Sprintf("%d rows", filtered)
		}
	}
	return stats
}

func countOrZero(digits string) int64 {
	n, _ := strconv.ParseInt(digits, 10, 64)
	return n
}

var (
	nodeNumbers = regexp.MustCompile(`\s+\((?:cost=|actual |never executed)[^)]*\)`)
	numbersLine = regexp.MustCompile(`^\s*(?:Buffers|I/O Timings|Rows Removed by [\w ]+|Heap Blocks|Heap Fetches|` +
		`Sort Method|Planning|Planning Time|Execution Time|Workers Launched|Buckets|Batches|Hits|Memory Usage|` +
		`Index Searches|WAL|Worker \d+|Full-sort Groups|Pre-sorted Groups):`)
)

func linesToDiff(plan string) []string {
	if isJSONPlan(plan) {
		return strings.Split(plan, "\n")
	}
	return planShape(plan)
}

func isJSONPlan(plan string) bool {
	trimmed := strings.TrimSpace(plan)
	return strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{")
}

func planShape(textPlan string) []string {
	var shape []string
	for line := range strings.SplitSeq(textPlan, "\n") {
		if !numbersLine.MatchString(line) {
			shape = append(shape, nodeNumbers.ReplaceAllString(line, ""))
		}
	}
	return shape
}

func diffLines(a, b []string) []string {
	common := make([][]int, len(a)+1)
	for i := range common {
		common[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}

	var lines []string
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			lines = append(lines, " "+a[i])
			i, j = i+1, j+1
		case j == len(b) || i < len(a) && common[i+1][j] >= common[i][j+1]:
			lines = append(lines, "-"+a[i])
			i++
		default:
			lines = append(lines, "+"+b[j])
			j++
		}
	}
	return lines
}
