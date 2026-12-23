package main

import "strings"

func shellCommands(line string) [][]string {
	p := shellParser{rest: line}
	p.parse()
	return p.commands
}

type shellParser struct {
	rest     string
	commands [][]string
	words    []string
	word     strings.Builder
	inWord   bool
	heredocs []string
}

func (p *shellParser) parse() {
	for p.rest != "" {
		c := p.rest[0]
		switch {
		case strings.HasPrefix(p.rest, "\\\n"):
			p.rest = p.rest[2:]
		case c == '\\' && len(p.rest) > 1:
			p.add(p.rest[1:2])
			p.rest = p.rest[2:]
		case c == '\'':
			text, after, _ := strings.Cut(p.rest[1:], "'")
			p.add(text)
			p.rest = after
		case c == '"':
			p.rest = p.rest[1:]
			p.doubleQuoted()
		case strings.HasPrefix(p.rest, "$("):
			p.substitution()
		case c == '`':
			p.backticks()
		case c == '#' && !p.inWord:
			p.rest = p.rest[strings.IndexByte(p.rest+"\n", '\n'):]
		case strings.HasPrefix(p.rest, "<<<"):
			p.endWord()
			p.rest = p.rest[3:]
		case strings.HasPrefix(p.rest, "<<"):
			p.startHeredoc()
		case c == '\n':
			p.endCommand()
			p.rest = p.rest[1:]
			p.skipHeredocs()
		case p.atRedirectionAmpersand():
			p.add("&")
			p.rest = p.rest[1:]
		case strings.IndexByte(";&|()", c) >= 0:
			p.endCommand()
			p.rest = p.rest[1:]
		case c == ' ' || c == '\t' || c == '\r':
			p.endWord()
			p.rest = p.rest[1:]
		default:
			p.add(p.rest[:1])
			p.rest = p.rest[1:]
		}
	}
	p.endCommand()
}

func (p *shellParser) atRedirectionAmpersand() bool {
	return p.rest[0] == '&' && (strings.HasSuffix(p.word.String(), ">") || strings.HasPrefix(p.rest, "&>"))
}

func (p *shellParser) add(s string) {
	p.word.WriteString(s)
	p.inWord = true
}

func (p *shellParser) endWord() {
	if p.inWord {
		p.words = append(p.words, p.word.String())
	}
	p.word.Reset()
	p.inWord = false
}

func (p *shellParser) endCommand() {
	p.endWord()
	if len(p.words) > 0 {
		p.commands = append(p.commands, p.words)
	}
	p.words = nil
}

func (p *shellParser) doubleQuoted() {
	p.add("")
	for p.rest != "" {
		c := p.rest[0]
		switch {
		case c == '"':
			p.rest = p.rest[1:]
			return
		case c == '\\' && len(p.rest) > 1:
			p.add(p.rest[1:2])
			p.rest = p.rest[2:]
		case strings.HasPrefix(p.rest, "$("):
			p.substitution()
		case c == '`':
			p.backticks()
		default:
			p.add(p.rest[:1])
			p.rest = p.rest[1:]
		}
	}
}

func (p *shellParser) substitution() {
	body := p.rest[2:]
	end := closingParen(body)
	p.commands = append(p.commands, shellCommands(body[:end])...)
	p.add("")
	p.rest = body[min(end+1, len(body)):]
}

func (p *shellParser) backticks() {
	body, after, _ := strings.Cut(p.rest[1:], "`")
	p.commands = append(p.commands, shellCommands(body)...)
	p.add("")
	p.rest = after
}

func closingParen(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '\'', '"':
			quote := s[i]
			for i++; i < len(s) && s[i] != quote; i++ {
				if s[i] == '\\' && quote == '"' {
					i++
				}
			}
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return len(s)
}

func (p *shellParser) startHeredoc() {
	p.endWord()
	p.rest = strings.TrimLeft(strings.TrimPrefix(p.rest[2:], "-"), " \t")
	end := strings.IndexAny(p.rest+"\n", " \t\n;&|<>()")
	p.heredocs = append(p.heredocs, strings.Trim(p.rest[:end], `'"\`))
	p.rest = p.rest[end:]
}

func (p *shellParser) skipHeredocs() {
	for _, delimiter := range p.heredocs {
		for p.rest != "" {
			line, after, _ := strings.Cut(p.rest, "\n")
			p.rest = after
			if strings.TrimLeft(line, "\t") == delimiter {
				break
			}
		}
	}
	p.heredocs = nil
}
