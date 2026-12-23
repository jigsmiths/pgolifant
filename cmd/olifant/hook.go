package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jigsmiths/pgolifant/internal/config"
	"github.com/jigsmiths/pgolifant/internal/pgconn"
)

type decision string

const (
	allow decision = ""
	ask   decision = "ask"
	deny  decision = "deny"
)

type verdict struct {
	decision decision
	reason   string
}

var (
	allowed    = verdict{}
	directPsql = verdict{deny, "Run `olifant psql` instead of `psql`. It takes the same arguments and records the " +
		"query, its plan and its timing. Run `olifant search WORDS` first to see what was already tried."}
	missingNote = verdict{deny, noteGuidance}
	writes      = verdict{ask, "This olifant command turns off read-only mode, so it can change data."}
)

const noteGuidance = "Add `--note \"...\"` before psql's own arguments. olifant masks the values in the SQL, so the " +
	"note is the only record of them. Put in it the org or tenant, any other value that changes the result, and " +
	"what you changed since the last attempt."

type hookInput struct {
	ToolName  string `json:"tool_name"`
	ToolInput struct {
		Command string `json:"command"`
	} `json:"tool_input"`
}

type hookOutput struct {
	Specific hookDecision `json:"hookSpecificOutput"`
}

type hookDecision struct {
	Event    string   `json:"hookEventName"`
	Decision decision `json:"permissionDecision"`
	Reason   string   `json:"permissionDecisionReason"`
}

// runHook prints nothing when Claude Code's normal permission rules should decide.
func runHook(in io.Reader, out io.Writer) error {
	var input hookInput
	if err := json.NewDecoder(in).Decode(&input); err != nil {
		return fmt.Errorf("read hook input: %w", err)
	}
	if input.ToolName != "Bash" {
		return nil
	}
	v := inspect(input.ToolInput.Command)
	if v == allowed {
		return nil
	}
	return json.NewEncoder(out).Encode(hookOutput{hookDecision{"PreToolUse", v.decision, v.reason}})
}

var (
	assignment = regexp.MustCompile(`^\w+\+?=`)
	runsString = regexp.MustCompile(`^-[a-z]*c$`)

	shellKeywords = []string{"if", "then", "elif", "else", "while", "until", "do", "!", "{", "time"}
	shells        = []string{"bash", "sh", "zsh", "dash", "fish"}
	psqlInfo      = []string{"--version", "--help", "-V", "-?"}
	wrappers      = []string{
		"caffeinate", "command", "env", "exec", "nice", "nohup", "stdbuf", "sudo", "timeout", "xargs",
	}
	commandLookup = []string{"-v", "-V"}
)

const wrapperWithDuration = "timeout"

func inspect(line string) verdict {
	result := allowed
	for _, words := range shellCommands(line) {
		switch v := inspectCommand(words); v.decision {
		case deny:
			return v
		case ask:
			result = v
		}
	}
	return result
}

func inspectCommand(words []string) verdict {
	for len(words) > 0 && (assignment.MatchString(words[0]) || slices.Contains(shellKeywords, words[0])) {
		words = words[1:]
	}
	if len(words) == 0 {
		return allowed
	}

	name, args := filepath.Base(words[0]), words[1:]
	switch {
	case name == "command" && len(args) > 0 && slices.Contains(commandLookup, args[0]):
		return allowed
	case slices.Contains(wrappers, name):
		return inspectWrapped(name, args)
	case slices.Contains(shells, name):
		i := slices.IndexFunc(args, runsString.MatchString)
		if i >= 0 && i+1 < len(args) {
			return inspect(args[i+1])
		}
	case name == "eval":
		return inspect(strings.Join(args, " "))
	case name == "psql":
		if len(args) != 1 || !slices.Contains(psqlInfo, args[0]) {
			return directPsql
		}
	case name == "olifant" && len(args) > 0 && args[0] == "psql":
		return inspectOlifantPsql(args[1:])
	}
	return allowed
}

func inspectOlifantPsql(args []string) verdict {
	options, reachesServer := parseOlifantPsql(args)
	switch {
	case !reachesServer:
		return allowed
	case !options.hasNote():
		return missingNote
	case options.write:
		return writes
	}
	return allowed
}

func parseOlifantPsql(args []string) (options olifantOptions, reachesServer bool) {
	var unused config.Config
	options, psqlArgs, err := splitOlifantOptions(args, &unused)
	if err != nil {
		return options, false
	}
	parsed, err := pgconn.ParseArgs(psqlArgs)
	return options, err == nil && !parsed.InfoOnly
}

// inspectWrapped does not know which of a wrapper's options take a value. A word after an option may be that
// value or the wrapped command, so it is inspected as both, which can deny a harmless command but never hides psql.
func inspectWrapped(wrapper string, args []string) verdict {
	mayBeOptionValue := false
	needsDuration := wrapper == wrapperWithDuration
	for i, arg := range args {
		switch {
		case arg == "--", assignment.MatchString(arg):
			mayBeOptionValue = false
		case strings.HasPrefix(arg, "-"):
			mayBeOptionValue = !strings.Contains(arg, "=")
		case mayBeOptionValue && !startsGuardedCommand(arg):
			mayBeOptionValue = false
			if v := inspect(arg); v != allowed {
				return v
			}
		case needsDuration && !startsGuardedCommand(arg):
			needsDuration = false
		default:
			return inspectCommand(args[i:])
		}
	}
	return allowed
}

func startsGuardedCommand(word string) bool {
	name := filepath.Base(word)
	return name == "psql" || name == "olifant" || name == "eval" ||
		slices.Contains(shells, name) || slices.Contains(wrappers, name)
}
