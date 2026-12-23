package mask

import (
	"regexp"
	"strings"
)

type tokenKind int

const (
	space tokenKind = iota
	comment
	literal
	word
	quotedName
	parameter
	symbol
)

type token struct {
	kind tokenKind
	text string
}

var dollarTag = regexp.MustCompile(`^\$(?:[\pL_][\pL\pN_]*)?\$`)

func next(s string) token {
	c := s[0]
	switch {
	case isSpace(c):
		return take(s, space, span(s, isSpace))
	case strings.HasPrefix(s, "--"):
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			return take(s, comment, i)
		}
		return take(s, comment, len(s))
	case strings.HasPrefix(s, "/*"):
		return take(s, comment, blockCommentEnd(s))
	case c == '\'':
		return take(s, literal, quoteEnd(s, 0, noBackslash))
	case c == '"':
		return take(s, quotedName, quoteEnd(s, 0, noBackslash))
	case c == '$':
		return dollar(s)
	case isDigit(c), c == '.' && len(s) > 1 && isDigit(s[1]):
		return take(s, literal, numberEnd(s))
	case isWordStart(c):
		return wordOrPrefixedString(s)
	}
	return take(s, symbol, 1)
}

func take(s string, kind tokenKind, end int) token { return token{kind, s[:end]} }

func wordOrPrefixedString(s string) token {
	end := span(s, isWord)
	rest := s[end:]
	switch strings.ToLower(s[:end]) {
	case "e":
		if strings.HasPrefix(rest, "'") {
			return take(s, literal, quoteEnd(s, end, backslashEscapes))
		}
	case "b", "x", "n":
		if strings.HasPrefix(rest, "'") {
			return take(s, literal, quoteEnd(s, end, noBackslash))
		}
	case "u":
		if strings.HasPrefix(rest, "&'") {
			return take(s, literal, quoteEnd(s, end+1, noBackslash))
		}
	}
	return take(s, word, end)
}

func dollar(s string) token {
	if len(s) > 1 && isDigit(s[1]) {
		return take(s, parameter, 1+span(s[1:], isDigit))
	}
	tag := dollarTag.FindString(s)
	if tag == "" {
		return take(s, symbol, 1)
	}
	if i := strings.Index(s[len(tag):], tag); i >= 0 {
		return take(s, literal, i+2*len(tag))
	}
	return take(s, literal, len(s))
}

type escapeRule int

const (
	noBackslash escapeRule = iota
	backslashEscapes
)

func quoteEnd(s string, start int, rule escapeRule) int {
	quote := s[start]
	for i := start + 1; i < len(s); i++ {
		switch {
		case s[i] == '\\' && rule == backslashEscapes:
			i++
		case s[i] == quote && i+1 < len(s) && s[i+1] == quote:
			i++
		case s[i] == quote:
			return i + 1
		}
	}
	return len(s)
}

func blockCommentEnd(s string) int {
	depth := 0
	for i := 0; i+1 < len(s); i++ {
		switch s[i : i+2] {
		case "/*":
			depth++
			i++
		case "*/":
			depth--
			i++
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

func numberEnd(s string) int {
	hex := len(s) > 1 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X')
	i := 1
	for ; i < len(s); i++ {
		c := s[i]
		exponentSign := (c == '+' || c == '-') && !hex && (s[i-1] == 'e' || s[i-1] == 'E')
		if !isWord(c) && c != '.' && !exponentSign {
			break
		}
	}
	return i
}

func span(s string, match func(byte) bool) int {
	i := 0
	for i < len(s) && match(s[i]) {
		i++
	}
	return i
}

func isSpace(c byte) bool     { return strings.IndexByte(" \t\r\n\f\v", c) >= 0 }
func isDigit(c byte) bool     { return c >= '0' && c <= '9' }
func isWordStart(c byte) bool { return c == '_' || c|0x20 >= 'a' && c|0x20 <= 'z' || c >= 0x80 }
func isWord(c byte) bool      { return isWordStart(c) || isDigit(c) || c == '$' }
