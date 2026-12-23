package main

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/jigsmiths/pgolifant/internal/mask"
	"github.com/jigsmiths/pgolifant/internal/pgwire"
	"github.com/jigsmiths/pgolifant/internal/store"
)

func TestListShowsEachNoteInFullOnce(t *testing.T) {
	long := "read-only EXPLAIN of the page query for org 1234, " + strings.Repeat("padding ", 12) + "offset 1000"
	var out strings.Builder
	err := printRuns(&out, []store.Run{
		{ID: 3, SQL: "select c", Note: "other"},
		{ID: 2, SQL: "select b", Note: long},
		{ID: 1, SQL: "select a", Note: long},
	})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("got:\n%s", out.String())
	}
	for i, wantEnd := range []string{"SQL       NOTE", "select c  other", "select b  " + long, `select a  "`} {
		if !strings.HasSuffix(lines[i], wantEnd) {
			t.Errorf("line %d = %q, want it to end with %q", i, lines[i], wantEnd)
		}
	}
}

func TestNotesLineUpAroundARunWithoutOne(t *testing.T) {
	var out strings.Builder
	err := printRuns(&out, []store.Run{
		{ID: 3, SQL: "select a_long_column_name", Note: "first"},
		{ID: 2, SQL: "select b"},
		{ID: 1, SQL: "select c", Note: "last"},
	})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(out.String(), "\n")
	want := strings.Index(lines[0], "NOTE")
	if first, last := strings.Index(lines[1], "first"), strings.Index(lines[3], "last"); first != want || last != want {
		t.Errorf("notes start at %d and %d, want %d:\n%s", first, last, want, out.String())
	}
}

func TestHistoryOfOneQueryMarksOtherValues(t *testing.T) {
	hash := func(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }
	run := store.Run{ID: 3, ValuesHash: hash("a")}
	var out strings.Builder
	err := printRuns(&out, []store.Run{run, {ID: 2, ValuesHash: hash("b")}, {ID: 1}}, valuesColumn(run))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("got:\n%s", out.String())
	}
	for i, want := range []string{"  VALUES  ", "  same  ", "  differ  ", "  -  "} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %d = %q, want %q in it", i, lines[i], want)
		}
	}
}

func TestSettingsOlifantManagesAreHidden(t *testing.T) {
	for sql, hidden := range map[string]bool{
		"SET statement_timeout = '20s';":           true,
		"set session statement_timeout to 0":       true,
		"SET default_transaction_read_only = on;":  true,
		"SET default_transaction_read_only = off;": false,
		"SET enable_seqscan = off":                 false,
		"set statement_timeout = 1; drop table t":  false,
		"select 1":                          false,
		"select * from pg_catalog.pg_class": true,
	} {
		if got := toRun(store.Run{}, pgwire.Batch{SQL: sql}).Catalog; got != hidden {
			t.Errorf("%q: hidden = %v, want %v", sql, got, hidden)
		}
	}
}

func TestRunKeepsAHashOfItsValues(t *testing.T) {
	const first = "select * from t limit 100 offset 0"
	a := toRun(store.Run{}, pgwire.Batch{SQL: first})
	b := toRun(store.Run{}, pgwire.Batch{SQL: "select * from t limit 100 offset 1000"})
	if !a.ValuesHash.Valid || a.ValuesHash == b.ValuesHash || a.ValuesHash.String != mask.ValuesHash(first) {
		t.Errorf("got %+v and %+v", a.ValuesHash, b.ValuesHash)
	}
}
