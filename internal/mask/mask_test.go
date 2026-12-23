package mask

import (
	"strings"
	"testing"
)

func TestSQL(t *testing.T) {
	tests := map[string]struct{ in, want string }{
		"string":             {`select * from t where a = 'bob'`, `select * from t where a = ?`},
		"doubled quote":      {`select 'O''Brien', b`, `select ?, b`},
		"escape string":      {`select E'it\'s secret', b`, `select ?, b`},
		"plain backslash":    {`select 'a\', b`, `select ?, b`},
		"unicode string":     {`select U&'secret'`, `select ?`},
		"bit string":         {`select B'101', x'ff'`, `select ?, ?`},
		"dollar quotes":      {`select $$secret$$, $a$x $$ y$a$`, `select ?, ?`},
		"numbers":            {`select 1, 2.5, .5, 1e-3, 0xFF, 1_000`, `select ?, ?, ?, ?, ?, ?`},
		"digits in names":    {`select col1 from t2 where a$1 = $1`, `select col1 from t2 where a$1 = $1`},
		"quoted name":        {`select "it's 5" from t`, `select "it's 5" from t`},
		"line comment":       {"select a -- secret\nfrom t", "select a\nfrom t"},
		"block comment":      {`select a /* x /* nested */ secret */ from t`, `select a   from t`},
		"comment marker":     {`select '--x', b`, `select ?, b`},
		"unterminated":       {`select 'secret 5`, `select ?`},
		"unterminated block": {`select a /* secret`, `select a`},
		"unterminated tag":   {`select $x$ secret`, `select ?`},
		"cast":               {`select '2024-01-01'::date`, `select ?::date`},
		"non-ascii":          {`select naïve from été where x = 'é'`, `select naïve from été where x = ?`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := SQL(tt.in); got != tt.want {
				t.Errorf("SQL(%q)\n got %q\nwant %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestFingerprintIgnoresValuesAndLayout(t *testing.T) {
	want, _ := Fingerprint(`SELECT * FROM t WHERE id IN (1, 2) AND name = 'a'`)
	for _, same := range []string{
		"select *\n  from t where id in (3,4,5) and name='b';",
		`select * from t /* hi */ where id in ($1) and name = $2`,
		`EXPLAIN SELECT * FROM t WHERE id IN (1) AND name = 'a'`,
		`explain analyze verbose SELECT * FROM t WHERE id IN (1) AND name = 'a'`,
		`explain (analyze, buffers) SELECT * FROM t WHERE id IN (1) AND name = 'a'`,
	} {
		if got, _ := Fingerprint(same); got != want {
			t.Errorf("Fingerprint(%q) differs", same)
		}
	}
	for _, other := range []string{
		`select * from u where id in (1) and name = 'a'`,
		`select * from "T" where id in (1) and name = 'a'`,
	} {
		if got, _ := Fingerprint(other); got == want {
			t.Errorf("Fingerprint(%q) is the same", other)
		}
	}
}

func TestValuesHash(t *testing.T) {
	want := ValuesHash(`SELECT * FROM t WHERE name = 'a' LIMIT 100 OFFSET 0`)
	for _, same := range []string{
		"select *\n  from t where name='a' limit 100 offset 0;",
		`explain (analyze, buffers) SELECT * FROM t WHERE name = 'a' LIMIT 100 OFFSET 0 -- 5`,
	} {
		if got := ValuesHash(same); got != want {
			t.Errorf("ValuesHash(%q) differs", same)
		}
	}
	for _, other := range []string{
		`SELECT * FROM t WHERE name = 'a' LIMIT 100 OFFSET 1000`,
		`SELECT * FROM t WHERE name = 'b' LIMIT 100 OFFSET 0`,
		`SELECT * FROM t WHERE name = 'a1' LIMIT 00 OFFSET 0`,
	} {
		if got := ValuesHash(other); got == want {
			t.Errorf("ValuesHash(%q) is the same", other)
		}
	}
}

func TestFingerprintKeepsValueCountsOutsideInLists(t *testing.T) {
	for _, pair := range [][2]string{
		{`select 1`, `select 1, 2`},
		{`select f(1)`, `select f(1, 2)`},
		{`insert into t values (1)`, `insert into t values (1, 2)`},
		{`select * from t where a in (select 1)`, `select * from t where a in (select 1, 2)`},
	} {
		a, _ := Fingerprint(pair[0])
		b, _ := Fingerprint(pair[1])
		if a == b {
			t.Errorf("%q and %q have the same fingerprint", pair[0], pair[1])
		}
	}
}

func TestFingerprintKind(t *testing.T) {
	tests := map[string]Kind{
		`select 1`:                                   Query,
		`explain select 1`:                           Explain,
		`explain (costs off) select 1`:               Explain,
		`explain (analyze false) select 1`:           Explain,
		`explain (analyze 0, verbose) select 1`:      Explain,
		`explain (analyze) select 1`:                 Analyze,
		`explain (buffers, analyze on) select 1`:     Analyze,
		`EXPLAIN ANALYZE select 1`:                   Analyze,
		`-- why is this slow` + "\nexplain select 1": Explain,
		`explain`:          Explain,
		`explain (analyze`: Explain,
		``:                 Query,
	}
	for in, want := range tests {
		if _, got := Fingerprint(in); got != want {
			t.Errorf("Fingerprint(%q) kind = %s, want %s", in, got, want)
		}
	}
}

func TestTextPlan(t *testing.T) {
	in := strings.Join([]string{
		`Index Scan using t_pkey on t  (cost=0.29..8.31 rows=1 width=36) (actual time=0.01..0.02 rows=1 loops=1)`,
		`  Index Cond: (id = 42)`,
		`  Filter: (note = 'first`,
		`Buffers: secret`,
		`it''s over'::text)`,
		`  Rows Removed by Filter: 17`,
		`  Buffers: shared hit=3 read=5`,
		`  Worker 0:  actual time=0.5..0.6 rows=9 loops=1`,
		`Settings: work_mem = '64MB'`,
		`Planning Time: 0.1 ms`,
		`Execution Time: 12.5 ms`,
	}, "\n")
	want := strings.Join([]string{
		`Index Scan using t_pkey on t  (cost=0.29..8.31 rows=1 width=36) (actual time=0.01..0.02 rows=1 loops=1)`,
		`  Index Cond: (id = ?)`,
		`  Filter: (note = ?::text)`,
		`  Rows Removed by Filter: 17`,
		`  Buffers: shared hit=3 read=5`,
		`  Worker 0:  actual time=0.5..0.6 rows=9 loops=1`,
		`Settings: work_mem = '64MB'`,
		`Planning Time: 0.1 ms`,
		`Execution Time: 12.5 ms`,
	}, "\n")
	if got := Plan(in); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if ms, ok := ExecutionTime(in); !ok || ms != "12.5" {
		t.Errorf("ExecutionTime = %q, %v", ms, ok)
	}
}

func TestJSONPlan(t *testing.T) {
	in := `[{"Plan": {"Node Type": "Seq Scan", "Alias": "t1", "Plan Rows": 5,
  "Filter": "((email = 'bob\"@x'::text) AND (n > 5))",
  "Output": ["id", "'secret'::text"]},
  "Execution Time": 3.25}]`
	want := `[{"Plan": {"Node Type": "Seq Scan", "Alias": "t1", "Plan Rows": 5,
  "Filter": "((email = ?::text) AND (n > ?))",
  "Output": ["id", "?::text"]},
  "Execution Time": 3.25}]`
	if got := Plan(in); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if ms, ok := ExecutionTime(in); !ok || ms != "3.25" {
		t.Errorf("ExecutionTime = %q, %v", ms, ok)
	}
}

func TestPlanInOtherFormatsIsDropped(t *testing.T) {
	for _, in := range []string{"- Plan:\n    Filter: \"(a = 'secret')\"", "<explain><Filter>secret</Filter></explain>"} {
		if got := Plan(in); got != planNotSaved {
			t.Errorf("Plan(%q) = %q", in, got)
		}
	}
}

func FuzzSQL(f *testing.F) {
	f.Add(`select 'a', E'\'', $$x$$, 1e5 -- c`)
	f.Fuzz(func(t *testing.T, s string) {
		SQL(s)
		Plan(s)
		Fingerprint(s)
	})
}
