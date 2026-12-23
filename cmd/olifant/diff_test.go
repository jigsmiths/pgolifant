package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jigsmiths/pgolifant/internal/db"
	"github.com/jigsmiths/pgolifant/internal/mask"
	"github.com/jigsmiths/pgolifant/internal/store"
)

const bitmapPlan = `Limit  (cost=201710.63..201710.88 rows=100 width=1887) (actual time=45.738..45.742 rows=12 loops=1)
  Buffers: shared hit=29295
  ->  Sort  (cost=201710.63..201717.75 rows=2849 width=1887) (actual time=45.736..45.738 rows=12 loops=1)
        Sort Key: id
        Sort Method: quicksort  Memory: 47kB
        Buffers: shared hit=29295
        ->  Bitmap Heap Scan on orders o  (cost=1404.25..201601.74 rows=2849 width=1887) (actual time=16.458..45.693 rows=12 loops=1)
              Recheck Cond: (org_id = ?::uuid)
              Filter: (state = ?::text)
              Rows Removed by Filter: 29505
              Heap Blocks: exact=28946
              Buffers: shared hit=29295
              ->  Bitmap Index Scan on ix_orders_org_id  (cost=0.00..1403.54 rows=57428 width=0) (actual time=7.835..7.835 rows=30051 loops=1)
                    Index Cond: (org_id = ?::uuid)
                    Buffers: shared hit=349
Planning Time: 0.329 ms
Execution Time: 45.790 ms`

const indexPlan = `Limit  (cost=0.56..24569.09 rows=100 width=1915) (actual time=1.611..28085.572 rows=12 loops=1)
  Buffers: shared hit=105123 read=84054 dirtied=82 written=2893
  I/O Timings: shared read=27589.003 write=113.886
  ->  Index Scan using ix_orders_org_id_id on orders o  (cost=0.56..713962.00 rows=2906 width=1915) (actual time=1.610..28085.564 rows=12 loops=1)
        Index Cond: (org_id = ?::uuid)
        Filter: (state = ?::text)
        Rows Removed by Filter: 188046
        Buffers: shared hit=105123 read=84054 dirtied=82 written=2893
        I/O Timings: shared read=27589.003 write=113.886
Planning:
  Buffers: shared hit=952
Planning Time: 0.421 ms
Execution Time: 28085.733 ms`

func TestPlanStats(t *testing.T) {
	for name, tt := range map[string]struct {
		plan string
		want planStats
	}{
		"warm":             {bitmapPlan, planStats{"29295 hit, 0 read", "-", "29505 rows"}},
		"cold":             {indexPlan, planStats{"105123 hit, 84054 read", "27.59 s", "188046 rows"}},
		"read only":        {"Seq Scan on t\n  Buffers: shared read=7", planStats{"0 hit, 7 read", "-", "-"}},
		"old I/O format":   {"Seq Scan on t\n  I/O Timings: read=12.7 write=1.0", planStats{"-", "13 ms", "-"}},
		"planning buffers": {"Seq Scan on t  (cost=0.00..1.00 rows=1 width=4)\nPlanning:\n  Buffers: shared hit=9", planStats{"-", "-", "-"}},
		"several filters": {"Nested Loop\n  Rows Removed by Join Filter: 4\n  ->  Seq Scan on a\n        Rows Removed by Filter: 10\n" +
			"  ->  Seq Scan on b\n        Rows Removed by Filter: 5", planStats{"-", "-", "15 rows"}},
		"no plan":       {"", planStats{"-", "-", "-"}},
		"several plans": {bitmapPlan + "\n\n" + indexPlan, planStats{"134418 hit, 84054 read", "27.59 s", "217551 rows"}},
	} {
		if got := statsOf(tt.plan); got != tt.want {
			t.Errorf("%s: got %+v, want %+v", name, got, tt.want)
		}
	}
}

func TestPlanShapeDropsTheNumbers(t *testing.T) {
	want := []string{
		"Limit",
		"  ->  Index Scan using ix_orders_org_id_id on orders o",
		"        Index Cond: (org_id = ?::uuid)",
		"        Filter: (state = ?::text)",
	}
	if got := planShape(indexPlan); !slices.Equal(got, want) {
		t.Errorf("got:\n%s", strings.Join(got, "\n"))
	}
}

func TestLinesToDiffKeepAJSONPlanAsItIs(t *testing.T) {
	const plan = "[\n  {\n    \"Execution Time\": 1.5\n  }\n]"
	if got := strings.Join(linesToDiff(plan), "\n"); got != plan {
		t.Errorf("got:\n%s", got)
	}
}

func TestDiffLines(t *testing.T) {
	for name, tt := range map[string]struct{ a, b, want []string }{
		"same":    {[]string{"a", "b"}, []string{"a", "b"}, []string{" a", " b"}},
		"changed": {[]string{"a", "b", "c"}, []string{"a", "x", "c"}, []string{" a", "-b", "+x", " c"}},
		"added":   {[]string{"a"}, []string{"a", "b"}, []string{" a", "+b"}},
		"removed": {[]string{"a", "b"}, []string{"b"}, []string{"-a", " b"}},
		"empty":   {nil, []string{"a"}, []string{"+a"}},
	} {
		if got := diffLines(tt.a, tt.b); !slices.Equal(got, tt.want) {
			t.Errorf("%s: got %q, want %q", name, got, tt.want)
		}
	}
}

func analyzed(ms float64, plan, note string) store.Run {
	return store.Run{
		Target: "prod", Database: "app", Source: "claude", Fingerprint: "f", Kind: mask.Analyze,
		SQL: "EXPLAIN (ANALYZE, BUFFERS) SELECT ?", DurationMS: ms + 180,
		ExecutionMS: sql.NullFloat64{Float64: ms, Valid: true}, Plan: plan, Note: note,
	}
}

func saveRuns(t *testing.T, runs ...store.Run) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "history.db")
	t.Setenv("OLIFANT_DB", path)
	conn, err := db.Connect(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	for _, r := range runs {
		if _, err := store.New(conn).Save(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
}

func diffOutput(t *testing.T, args ...string) string {
	t.Helper()
	var out strings.Builder
	if err := runDiff(context.Background(), args, &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestDiffOfTwoRuns(t *testing.T) {
	saveRuns(t, analyzed(45.79, bitmapPlan, "before the index"), analyzed(28085.733, indexPlan, "after the index"))
	got := diffOutput(t, "1", "2")
	for _, want := range []string{
		"run 1 ", "run 2",
		"46 ms ", "28.09 s  613x slower",
		"29295 hit, 0 read ", "105123 hit, 84054 read",
		"29505 rows ", "188046 rows",
		"\n Limit\n",
		"\n-  ->  Sort\n",
		"\n+  ->  Index Scan using ix_orders_org_id_id on orders o\n",
		"note 1: before the index\n", "note 2: after the index\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "different queries") || strings.Contains(got, "cost=") {
		t.Errorf("got:\n%s", got)
	}
	for line := range strings.SplitSeq(got, "\n") {
		if strings.HasSuffix(line, " ") {
			t.Errorf("line %q ends with a space", line)
		}
	}
}

func TestDiffOfOneRunUsesTheRunBeforeIt(t *testing.T) {
	other := analyzed(5, bitmapPlan, "")
	other.Fingerprint = "other"
	saveRuns(t, analyzed(200, bitmapPlan, ""), other, analyzed(100, indexPlan, ""))
	got := diffOutput(t, "3")
	if !strings.Contains(got, "run 1 ") || !strings.Contains(got, "2.0x faster") {
		t.Errorf("got:\n%s", got)
	}
}

func TestDiffOfOneRunNeedsAnEarlierRun(t *testing.T) {
	saveRuns(t, analyzed(200, bitmapPlan, ""))
	err := runDiff(context.Background(), []string{"1"}, &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "no earlier run") {
		t.Errorf("err = %v", err)
	}
}

func TestDiffWarnsAboutDifferentQueries(t *testing.T) {
	other := analyzed(5, bitmapPlan, "")
	other.Fingerprint = "other"
	saveRuns(t, analyzed(200, bitmapPlan, ""), other)
	if got := diffOutput(t, "1", "2"); !strings.Contains(got, "runs 1 and 2 are different queries") {
		t.Errorf("got:\n%s", got)
	}
}

func TestDiffWithoutAPlanSaysHowToGetOne(t *testing.T) {
	plain := store.Run{Target: "prod", Database: "app", Source: "user", Fingerprint: "f", Kind: mask.Query, SQL: "SELECT ?", DurationMS: 12}
	saveRuns(t, plain, analyzed(200, bitmapPlan, ""))
	got := diffOutput(t, "1", "2")
	if !strings.Contains(got, "run 1 has no plan") || strings.Contains(got, "Limit") {
		t.Errorf("got:\n%s", got)
	}
}

func TestDiffNeedsOneOrTwoIDs(t *testing.T) {
	saveRuns(t)
	for _, args := range [][]string{nil, {"1", "2", "3"}} {
		if err := runDiff(context.Background(), args, &strings.Builder{}); err == nil {
			t.Errorf("%q: no error", args)
		}
	}
}
