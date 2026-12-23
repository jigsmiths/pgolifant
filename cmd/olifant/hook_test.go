package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestInspect(t *testing.T) {
	tests := map[string]verdict{
		`psql -c "select 1"`:                           directPsql,
		`/opt/homebrew/bin/psql service=dev`:           directPsql,
		`PGHOST=x psql`:                                directPsql,
		`cd /tmp && psql -l`:                           directPsql,
		`echo "select 1" | psql`:                       directPsql,
		`echo $(psql -c "select 1")`:                   directPsql,
		"echo \"`psql -l`\"":                           directPsql,
		`sudo -u postgres psql`:                        directPsql,
		`env -u PGHOST psql`:                           directPsql,
		`env PGHOST=x psql`:                            directPsql,
		`timeout -s KILL 5 psql -l`:                    directPsql,
		`nice -n 5 nohup psql -l`:                      directPsql,
		`sudo --user=postgres -- psql`:                 directPsql,
		`xargs -I{} psql -c {}`:                        directPsql,
		`sudo --user postgres psql`:                    directPsql,
		`sudo -nu postgres psql`:                       directPsql,
		`timeout --signal KILL 5 psql -l`:              directPsql,
		`timeout -v 5 psql -l`:                         directPsql,
		`env --unset PGHOST psql`:                      directPsql,
		`xargs -J % psql -c %`:                         directPsql,
		`xargs -a f psql`:                              directPsql,
		`env -S 'psql -l'`:                             directPsql,
		`sudo -n nohup psql`:                           directPsql,
		`command -v psql`:                              allowed,
		`sudo grep psql f`:                             allowed,
		`xargs grep -l psql`:                           allowed,
		`exec which psql`:                              allowed,
		`timeout 5 echo psql`:                          allowed,
		`bash -lc 'psql -l'`:                           directPsql,
		`if psql -l; then echo ok; fi`:                 directPsql,
		"psql <<'EOF'\nselect 'it''s';\nEOF":           directPsql,
		"cat <<EOF\nit's\nEOF\npsql -l":                directPsql,
		`eval "psql -l"`:                               directPsql,
		`olifant psql --note a --write; psql`:          directPsql,
		`olifant psql -c "select 1"`:                   missingNote,
		`olifant psql --note "" -c "select 1"`:         missingNote,
		`olifant psql --note= -c "select 1"`:           missingNote,
		`olifant psql --note " " service=x`:            missingNote,
		`olifant psql --write -c "delete"`:             missingNote,
		`olifant psql -c "x" --note "late"`:            missingNote,
		`db dev assets; olifant psql`:                  missingNote,
		`sudo olifant psql service=x`:                  missingNote,
		`olifant psql --note "org 1" --write`:          writes,
		`cd x && olifant psql --write --note=a`:        writes,
		`bash -c "olifant psql --note a --write"`:      writes,
		`olifant psql --note "org 1, baseline" -c "x"`: allowed,
		`olifant psql --timeout 1m --note=a service=x`: allowed,
		`olifant psql --version`:                       allowed,
		`olifant psql --help`:                          allowed,
		`olifant psql --note`:                          allowed,
		`olifant psql --timeout soon`:                  allowed,
		`olifant search --write`:                       allowed,
		`olifant history 12`:                           allowed,
		`psql --version`:                               allowed,
		`which psql`:                                   allowed,
		`grep -r psql .`:                               allowed,
		`echo "run psql"`:                              allowed,
		`git commit -m 'use psql; psql is good'`:       allowed,
		"cat <<'EOF' > notes\npsql -l\nEOF":            allowed,
		`ls # psql`:                                    allowed,
		`brew install psql`:                            allowed,
		``:                                             allowed,
		`echo 'unfinished`:                             allowed,
	}
	for line, want := range tests {
		if got := inspect(line); got != want {
			t.Errorf("inspect(%q) = %q, want %q", line, got.decision, want.decision)
		}
	}
}

func TestHookOutput(t *testing.T) {
	run := func(command string) string {
		t.Helper()
		in, err := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]string{"command": command}})
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		if err := runHook(strings.NewReader(string(in)), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	for command, want := range map[string]verdict{
		`psql`:                          directPsql,
		`olifant psql -c "select 1"`:    missingNote,
		`olifant psql --note a --write`: writes,
	} {
		var got map[string]map[string]string
		if err := json.Unmarshal([]byte(run(command)), &got); err != nil {
			t.Fatal(err)
		}
		h := got["hookSpecificOutput"]
		if h["hookEventName"] != "PreToolUse" || h["permissionDecision"] != string(want.decision) ||
			h["permissionDecisionReason"] != want.reason {
			t.Errorf("%s: got %v", command, got)
		}
	}
	if out := run(`olifant psql --note a -c "select 1"`); out != "" {
		t.Errorf("an allowed command printed %q", out)
	}

	var out strings.Builder
	if err := runHook(strings.NewReader(`{"tool_name":"Read","tool_input":{"file_path":"psql"}}`), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "" {
		t.Errorf("another tool printed %q", out.String())
	}
}

func FuzzShellCommands(f *testing.F) {
	f.Add("a \"$(b 'c')\" `d` <<E\nx\nE\n")
	f.Fuzz(func(_ *testing.T, s string) { inspect(s) })
}
