package mask

import (
	"encoding/json"
	"regexp"
	"strings"
)

const planNotSaved = "(plan not saved: only the text and JSON formats can be masked)"

var (
	planKey       = regexp.MustCompile(`^\s*([A-Z][\w /-]*):(?:\s|$)`)
	executionTime = regexp.MustCompile(`(?m)^\s*"?Execution Time"?: ([0-9.]+)`)

	unmaskedTextKeys = set(
		"Async Capable", "Average Hits", "Batches", "Buckets", "Buffers", "Cache Mode", "Conflicting Tuples",
		"Disabled", "Disk Usage", "Emission", "Estimates", "Execution Time", "Full-sort Groups", "Functions",
		"Heap Blocks", "Heap Fetches", "Hits", "I/O Timings", "Index Searches", "Inner Unique", "JIT",
		"Memory", "Memory Usage", "Options", "Original Hash Batches", "Parallel Aware", "Planned Partitions",
		"Planning", "Planning Time", "Pre-sorted Groups", "Query Identifier", "Rows Removed by Conflict Filter",
		"Rows Removed by Filter", "Rows Removed by Index Recheck", "Rows Removed by Join Filter", "Serialization",
		"Settings", "Single Copy", "Sort Method", "Storage", "Subplans Removed", "Timing", "Triggers",
		"Tuples Inserted", "WAL", "Workers Launched", "Workers Planned",
	)
	unmaskedTextKeyPattern = regexp.MustCompile(`^(Worker \d+|Trigger .*)$`)

	unmaskedJSONKeys = set(
		"Alias", "CTE Name", "Cache Mode", "Command", "Constraint Name", "Function Name", "Index Name", "Join Type",
		"Node Type", "Operation", "Parent Relationship", "Partial Mode", "Relation", "Relation Name", "Scan Direction",
		"Schema", "Sort Method", "Sort Space Type", "Storage", "Strategy", "Subplan Name", "Trigger Name",
		"Tuplestore Name",
	)
)

func Plan(s string) string {
	switch trimmed := strings.TrimSpace(s); {
	case strings.HasPrefix(trimmed, "["), strings.HasPrefix(trimmed, "{"):
		return jsonPlan(s)
	case strings.HasPrefix(trimmed, "<"), strings.HasPrefix(trimmed, "- "):
		return planNotSaved
	}
	return textPlan(s)
}

func ExecutionTime(plan string) (ms string, found bool) {
	m := executionTime.FindStringSubmatch(plan)
	if m == nil {
		return "", false
	}
	return m[1], true
}

func textPlan(s string) string {
	var b strings.Builder
	for s != "" {
		line, _, _ := strings.Cut(s, "\n")
		m := planKey.FindStringSubmatch(line)
		isUnmasked := m != nil && (unmaskedTextKeys[m[1]] || unmaskedTextKeyPattern.MatchString(m[1]))
		if isUnmasked || m == nil && !strings.Contains(line, "'") {
			b.WriteString(line)
			s = s[len(line):]
		} else {
			key := ""
			if m != nil {
				key = line[:len(m[0])]
			}
			b.WriteString(key)
			s = maskToNewlineOutsideLiteral(&b, s[len(key):])
		}
		if s != "" {
			b.WriteByte('\n')
			s = s[1:]
		}
	}
	return b.String()
}

func maskToNewlineOutsideLiteral(b *strings.Builder, s string) string {
	for s != "" {
		t := next(s)
		if t.kind == space {
			if i := strings.IndexByte(t.text, '\n'); i >= 0 {
				b.WriteString(t.text[:i])
				return s[i:]
			}
		}
		b.WriteString(masked(t))
		s = s[len(t.text):]
	}
	return s
}

func jsonPlan(s string) string {
	var b strings.Builder
	key := ""
	for s != "" {
		i := strings.IndexByte(s, '"')
		if i < 0 {
			b.WriteString(s)
			break
		}
		b.WriteString(s[:i])
		s = s[i:]

		end := quoteEnd(s, 0, backslashEscapes)
		quoted := s[:end]
		s = s[end:]

		var value string
		if err := json.Unmarshal([]byte(quoted), &value); err != nil {
			return planNotSaved
		}
		switch {
		case strings.HasPrefix(strings.TrimLeft(s, " \t\r\n"), ":"):
			key = value
			b.WriteString(quoted)
		case unmaskedJSONKeys[key]:
			b.WriteString(quoted)
		default:
			b.WriteString(jsonString(SQL(value)))
		}
	}
	return b.String()
}

func jsonString(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}
