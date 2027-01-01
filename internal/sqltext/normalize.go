// Package sqltext gives queries that differ only in their values the same text.
package sqltext

import (
	"regexp"
	"strings"
)

var inList = regexp.MustCompile(`\bin ?\(\?(?:, ?\?)+\)`)

// Normalize replaces literals and parameters with ?, collapses IN lists, and drops
// comments and extra space. It reads PostgreSQL syntax and accepts any input.
func Normalize(sql string) string {
	var out strings.Builder
	space := false
	emit := func(s string) {
		if space && out.Len() > 0 {
			out.WriteByte(' ')
		}
		space = false
		out.WriteString(s)
	}
	for len(sql) > 0 {
		n, text := next(sql)
		if text == "" {
			space = true
		} else {
			emit(text)
		}
		sql = sql[n:]
	}
	return inList.ReplaceAllString(out.String(), "in (?)")
}

// next returns the length of the first token and what to write for it. An empty text
// stands for space.
func next(s string) (int, string) {
	c := s[0]
	switch {
	case isSpace(c):
		return 1, ""
	case strings.HasPrefix(s, "--"):
		return until(s, "\n", 2), ""
	case strings.HasPrefix(s, "/*"):
		return comment(s), ""
	case c == '\'':
		return quoted(s, 0, '\'', false), "?"
	case c == '"':
		n := quoted(s, 0, '"', false)
		return n, s[:n]
	case c == '$':
		return dollar(s)
	case isDigit(c), c == '.' && len(s) > 1 && isDigit(s[1]):
		return number(s), "?"
	case isWord(c):
		n := 1
		for n < len(s) && (isWord(s[n]) || isDigit(s[n]) || s[n] == '$') {
			n++
		}
		if n < len(s) && s[n] == '\'' {
			switch strings.ToLower(s[:n]) {
			case "e":
				return quoted(s, n, '\'', true), "?"
			case "b", "x", "n":
				return quoted(s, n, '\'', false), "?"
			}
		}
		return n, lower(s[:n])
	}
	return 1, s[:1]
}

func quoted(s string, start int, quote byte, escapes bool) int {
	for i := start + 1; i < len(s); i++ {
		switch {
		case escapes && s[i] == '\\':
			i++
		case s[i] == quote:
			if i+1 < len(s) && s[i+1] == quote {
				i++
				continue
			}
			return i + 1
		}
	}
	return len(s)
}

// dollar reads a parameter such as $1 or a string such as $tag$text$tag$.
func dollar(s string) (int, string) {
	n := 1
	for n < len(s) && isDigit(s[n]) {
		n++
	}
	if n > 1 {
		return n, "?"
	}
	for n < len(s) && (isWord(s[n]) || isDigit(s[n])) {
		n++
	}
	if n < len(s) && s[n] == '$' {
		return until(s, s[:n+1], n+1), "?"
	}
	return 1, "$"
}

func number(s string) int {
	n := 1
	for n < len(s) {
		sign := (s[n] == '+' || s[n] == '-') && (s[n-1] == 'e' || s[n-1] == 'E') && !strings.HasPrefix(s, "0x") && !strings.HasPrefix(s, "0X")
		if !isDigit(s[n]) && !isWord(s[n]) && s[n] != '.' && !sign {
			break
		}
		n++
	}
	return n
}

func comment(s string) int {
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

func until(s, end string, from int) int {
	if i := strings.Index(s[from:], end); i >= 0 {
		return from + i + len(end)
	}
	return len(s)
}

func isSpace(c byte) bool { return strings.IndexByte(" \t\r\n\f\v", c) >= 0 }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isWord(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func lower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}
