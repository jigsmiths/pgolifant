package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jigsmiths/pgolifant/internal/mask"
)

type Run struct {
	ID           int64
	StartedAt    time.Time
	Target       string
	Database     string
	User         string
	Source       string
	Fingerprint  string
	Kind         mask.Kind
	SQL          string
	KeepsValues  bool
	ReadOnly     bool
	Catalog      bool
	DurationMS   float64
	ExecutionMS  sql.NullFloat64
	Rows         sql.NullInt64
	Plan         string
	ErrorCode    string
	ErrorMessage string
	Note         string
	// ValuesHash is null for runs saved before olifant hashed values.
	ValuesHash sql.NullString
}

func (r Run) Failed() bool { return r.ErrorCode != "" || r.ErrorMessage != "" }

func (r Run) TimeMS() float64 {
	if r.ExecutionMS.Valid {
		return r.ExecutionMS.Float64
	}
	return r.DurationMS
}

type Comparison struct {
	Count  int
	Last   Run
	BestMS float64
}

type Filter struct {
	Target         string
	Text           string
	IncludeCatalog bool
	Limit          int
}

var ErrNotFound = errors.New("no such run")

type Store struct{ db *sql.DB }

func New(db *sql.DB) *Store { return &Store{db: db} }

const columns = `id, started_at_ms, target, database_name, user_name, source, fingerprint, kind, sql_text,
	keeps_values, read_only, is_catalog, duration_ms, execution_ms, row_count, plan, error_code, error_message, note,
	values_hash`

func (s *Store) Save(ctx context.Context, r Run) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO queries (started_at_ms, target, database_name, user_name, source, fingerprint, kind, sql_text,
			keeps_values, read_only, is_catalog, duration_ms, execution_ms, row_count, plan, error_code, error_message, note,
			values_hash)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.StartedAt.UnixMilli(), r.Target, r.Database, r.User, r.Source, r.Fingerprint, string(r.Kind), r.SQL,
		r.KeepsValues, r.ReadOnly, r.Catalog, r.DurationMS, r.ExecutionMS, r.Rows, r.Plan, r.ErrorCode, r.ErrorMessage, r.Note,
		r.ValuesHash)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) Get(ctx context.Context, id int64) (Run, error) {
	runs, err := s.query(ctx, `WHERE id = ?`, id)
	if err != nil {
		return Run{}, err
	}
	if len(runs) == 0 {
		return Run{}, fmt.Errorf("%w: %d", ErrNotFound, id)
	}
	return runs[0], nil
}

func (s *Store) List(ctx context.Context, f Filter) ([]Run, error) {
	where := []string{"1 = 1"}
	var args []any
	if f.Target != "" {
		where = append(where, "target = ?")
		args = append(args, f.Target)
	}
	if !f.IncludeCatalog {
		where = append(where, "is_catalog = 0")
	}
	for _, word := range strings.Fields(f.Text) {
		where = append(where, `(sql_text LIKE ? ESCAPE '\' OR note LIKE ? ESCAPE '\')`)
		pattern := "%" + likeEscaper.Replace(word) + "%"
		args = append(args, pattern, pattern)
	}
	args = append(args, f.Limit)
	return s.query(ctx, "WHERE "+strings.Join(where, " AND ")+" ORDER BY id DESC LIMIT ?", args...)
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func (s *Store) Same(ctx context.Context, r Run, limit int) ([]Run, error) {
	return s.query(ctx, `WHERE fingerprint = ? AND target = ? AND database_name = ? ORDER BY id DESC LIMIT ?`,
		r.Fingerprint, r.Target, r.Database, limit)
}

func (s *Store) Compare(ctx context.Context, r Run) (Comparison, error) {
	const where = `WHERE fingerprint = ? AND target = ? AND database_name = ? AND kind = ? AND id < ?
		AND error_code = '' AND error_message = ''`
	args := []any{r.Fingerprint, r.Target, r.Database, string(r.Kind), r.ID}

	var c Comparison
	var best sql.NullFloat64
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*), MIN(COALESCE(execution_ms, duration_ms)) FROM queries `+where, args...).Scan(&c.Count, &best)
	if err != nil || c.Count == 0 {
		return Comparison{}, err
	}
	c.BestMS = best.Float64

	runs, err := s.query(ctx, where+` ORDER BY id DESC LIMIT 1`, args...)
	if err != nil {
		return Comparison{}, err
	}
	if len(runs) == 0 {
		return Comparison{}, nil
	}
	c.Last = runs[0]
	return c, nil
}

func (s *Store) query(ctx context.Context, clause string, args ...any) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM queries `+clause, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var runs []Run
	for rows.Next() {
		var r Run
		var started int64
		if err := rows.Scan(&r.ID, &started, &r.Target, &r.Database, &r.User, &r.Source, &r.Fingerprint, &r.Kind, &r.SQL,
			&r.KeepsValues, &r.ReadOnly, &r.Catalog, &r.DurationMS, &r.ExecutionMS, &r.Rows, &r.Plan,
			&r.ErrorCode, &r.ErrorMessage, &r.Note, &r.ValuesHash); err != nil {
			return nil, err
		}
		r.StartedAt = time.UnixMilli(started)
		runs = append(runs, r)
	}
	return runs, rows.Err()
}
