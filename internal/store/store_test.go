package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jigsmiths/pgolifant/internal/db"
	"github.com/jigsmiths/pgolifant/internal/mask"
)

func open(t *testing.T, path string) *Store {
	t.Helper()
	conn, err := db.Connect(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return New(conn)
}

func save(t *testing.T, s *Store, r Run) Run {
	t.Helper()
	id, err := s.Save(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	r.ID = id
	return r
}

func TestSaveAndGet(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "new dir", "a?b#c.db"))
	want := save(t, s, Run{
		StartedAt: time.UnixMilli(1700000000123), Target: "dev", Database: "app", User: "bob", Source: "claude",
		Fingerprint: "f", Kind: mask.Analyze, SQL: "select ?", KeepsValues: true, ReadOnly: true, Catalog: true,
		DurationMS: 1.5, ExecutionMS: sql.NullFloat64{Float64: 1.25, Valid: true}, Rows: sql.NullInt64{Int64: 3, Valid: true},
		Plan: "Result", ErrorCode: "42P01", ErrorMessage: "no table", Note: "try",
		ValuesHash: sql.NullString{String: "v", Valid: true},
	})
	got, err := s.Get(context.Background(), want.ID)
	if err != nil || got != want {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}
	if _, err := s.Get(context.Background(), 99); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
}

func TestUnknownSourceAndKindAreRejected(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "h.db"))
	for _, r := range []Run{{Source: "robot", Kind: mask.Query}, {Source: "user", Kind: "guess"}} {
		if _, err := s.Save(context.Background(), r); err == nil {
			t.Errorf("%+v was saved", r)
		}
	}
}

func TestCompare(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "h.db"))
	base := Run{Target: "dev", Database: "app", Fingerprint: "f", Kind: mask.Query, Source: "user"}
	add := func(ms float64, change func(*Run)) Run {
		r := base
		r.DurationMS = ms
		if change != nil {
			change(&r)
		}
		return save(t, s, r)
	}
	add(30, nil)
	add(10, nil)
	last := add(20, nil)
	add(1, func(r *Run) { r.Target = "prod" })
	add(1, func(r *Run) { r.Database = "other" })
	add(1, func(r *Run) { r.Kind = mask.Explain })
	add(1, func(r *Run) { r.ErrorCode = "57014" })
	add(1, func(r *Run) { r.ErrorMessage = "interrupted" })
	add(1, func(r *Run) { r.Fingerprint = "g" })
	run := add(5, nil)

	c, err := s.Compare(context.Background(), run)
	if err != nil || c.Count != 3 || c.BestMS != 10 || c.Last.ID != last.ID {
		t.Errorf("got %+v, %v", c, err)
	}
}

func TestList(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "h.db"))
	run := Run{Source: "user", Kind: mask.Query}
	add := func(change func(*Run)) Run {
		r := run
		change(&r)
		return save(t, s, r)
	}
	a := add(func(r *Run) { r.Target, r.SQL = "dev", "select a_b from t" })
	b := add(func(r *Run) { r.Target, r.SQL, r.Note = "prod", "select axb from t", "new index" })
	c := add(func(r *Run) { r.Target, r.SQL, r.Catalog = "dev", "select x from pg_catalog.t", true })

	for name, tt := range map[string]struct {
		filter Filter
		want   []int64
	}{
		"newest first":       {Filter{Limit: 9}, []int64{b.ID, a.ID}},
		"limit":              {Filter{Limit: 1}, []int64{b.ID}},
		"catalog":            {Filter{Limit: 9, IncludeCatalog: true}, []int64{c.ID, b.ID, a.ID}},
		"target":             {Filter{Limit: 9, Target: "dev"}, []int64{a.ID}},
		"wildcard is a word": {Filter{Limit: 9, Text: "a_b"}, []int64{a.ID}},
		"sql and note":       {Filter{Limit: 9, Text: "INDEX select"}, []int64{b.ID}},
	} {
		t.Run(name, func(t *testing.T) {
			runs, err := s.List(context.Background(), tt.filter)
			if err != nil {
				t.Fatal(err)
			}
			var got []int64
			for _, r := range runs {
				got = append(got, r.ID)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("got %v, want %v", got, tt.want)
				}
			}
		})
	}
}

func TestSeveralProcessesCanOpenAndWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.db")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			conn, err := db.Connect(path)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = conn.Close() }()
			if _, err := New(conn).Save(context.Background(), Run{Source: "user", Kind: mask.Query}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()

	runs, err := open(t, path).List(context.Background(), Filter{Limit: 99})
	if err != nil || len(runs) != 8 {
		t.Errorf("got %d runs, %v", len(runs), err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v", info.Mode(), err)
	}
}
