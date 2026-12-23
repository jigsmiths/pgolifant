package mask

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
)

const placeholder = "?"

type Kind string

const (
	Query   Kind = "query"
	Explain Kind = "explain"
	Analyze Kind = "analyze"
)

func SQL(s string) string {
	var b strings.Builder
	for s != "" {
		t := next(s)
		s = s[len(t.text):]
		b.WriteString(masked(t))
	}
	return dropBlankLines(b.String())
}

func masked(t token) string {
	switch t.kind {
	case literal:
		return placeholder
	case comment:
		return " "
	}
	return t.text
}

func dropBlankLines(s string) string {
	var kept []string
	for line := range strings.Lines(s) {
		if line = strings.TrimRight(line, " \t\r\n"); strings.TrimSpace(line) != "" {
			kept = append(kept, line)
		}
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

func Fingerprint(s string) (string, Kind) {
	kind, tokens := splitExplain(significant(s))
	for len(tokens) > 0 && tokens[len(tokens)-1].text == ";" {
		tokens = tokens[:len(tokens)-1]
	}
	sum := sha256.Sum256([]byte(strings.Join(collapseInLists(valuesAsPlaceholders(tokens)), " ")))
	return hex.EncodeToString(sum[:8]), kind
}

func ValuesHash(s string) string {
	_, tokens := splitExplain(significant(s))
	hash := sha256.New()
	for _, t := range tokens {
		if t.kind == literal {
			hash.Write([]byte(t.text))
			hash.Write([]byte{0})
		}
	}
	return hex.EncodeToString(hash.Sum(nil)[:valuesHashBytes])
}

const valuesHashBytes = 4

func significant(s string) []token {
	var out []token
	for s != "" {
		t := next(s)
		s = s[len(t.text):]
		switch t.kind {
		case space, comment:
			continue
		case word:
			t.text = strings.ToLower(t.text)
		}
		out = append(out, t)
	}
	return out
}

func (t token) isWord(words ...string) bool { return t.kind == word && slices.Contains(words, t.text) }

func (t token) isSymbol(s string) bool { return t.kind == symbol && t.text == s }

func splitExplain(tokens []token) (Kind, []token) {
	if len(tokens) == 0 || !tokens[0].isWord("explain") {
		return Query, tokens
	}
	kind := Explain
	rest := tokens[1:]
	if len(rest) > 0 && rest[0].isSymbol("(") {
		end := 1
		for end < len(rest) && !rest[end].isSymbol(")") {
			if isAnalyze(rest[end]) && end+1 < len(rest) && !isOff(rest[end+1]) {
				kind = Analyze
			}
			end++
		}
		return kind, rest[min(end+1, len(rest)):]
	}
	for len(rest) > 0 && (isAnalyze(rest[0]) || rest[0].isWord("verbose")) {
		if isAnalyze(rest[0]) {
			kind = Analyze
		}
		rest = rest[1:]
	}
	return kind, rest
}

func isAnalyze(t token) bool { return t.isWord("analyze", "analyse") }

func isOff(t token) bool {
	switch strings.ToLower(strings.Trim(t.text, `'"`)) {
	case "false", "off", "0":
		return true
	}
	return false
}

func valuesAsPlaceholders(tokens []token) []string {
	out := make([]string, len(tokens))
	for i, t := range tokens {
		out[i] = t.text
		if t.kind == literal || t.kind == parameter {
			out[i] = placeholder
		}
	}
	return out
}

func collapseInLists(words []string) []string {
	var out []string
	inList := false
	for i, w := range words {
		n := len(out)
		switch {
		case w == "(" && i > 0 && words[i-1] == "in":
			inList = true
		case w != placeholder && w != ",":
			inList = false
		case inList && w == placeholder && n >= 2 && out[n-1] == "," && out[n-2] == placeholder:
			out = out[:n-1]
			continue
		}
		out = append(out, w)
	}
	return out
}
