// Package sqlscan turns SQL text into the tables, columns and keys that a
// statement reads and writes.
package sqlscan

import (
	"strconv"
	"strings"
)

// Template is a statement with its literals pulled out, so that statements that
// differ only in literals share one parse.
type Template struct {
	SQL      string   // literals replaced by $n, comments removed, spaces collapsed
	Literals []string // the literals, in placeholder order
	First    int      // number of the first placeholder that stands for a literal
	Comments []string // comment bodies, for sqlcommenter tags
}

func isIdentStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isIdent(c byte) bool { return isIdentStart(c) || isDigit(c) || c == '$' }

// MakeTemplate lifts literals and comments out of sql. It is a lexer, not a
// parser: when the result does not parse (INTERVAL '1 day' becomes INTERVAL $1),
// the caller falls back to parsing the original text.
func MakeTemplate(sql string) Template {
	t := Template{First: maxParam(sql) + 1}
	var b strings.Builder
	b.Grow(len(sql))
	space := false
	put := func(s string) {
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteString(s)
	}
	lit := func(v string) {
		put("$" + strconv.Itoa(t.First+len(t.Literals)))
		t.Literals = append(t.Literals, v)
	}
	for i := 0; i < len(sql); {
		c := sql[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			space = true
			i++
		case c == '-' && i+1 < len(sql) && sql[i+1] == '-':
			end := strings.IndexByte(sql[i:], '\n')
			if end < 0 {
				end = len(sql) - i
			}
			t.Comments = append(t.Comments, sql[i+2:i+end])
			i += end
			space = true
		case c == '/' && i+1 < len(sql) && sql[i+1] == '*':
			end := commentEnd(sql, i)
			body := strings.TrimSuffix(sql[i+2:end], "*/")
			t.Comments = append(t.Comments, body)
			i = end
			space = true
		case c == '\'':
			v, end := quoted(sql, i, false)
			lit(v)
			i = end
		case c == '"':
			end := i + 1
			for end < len(sql) {
				if sql[end] == '"' {
					if end+1 < len(sql) && sql[end+1] == '"' {
						end += 2
						continue
					}
					end++
					break
				}
				end++
			}
			put(sql[i:end])
			i = end
		case c == '$' && i+1 < len(sql) && isDigit(sql[i+1]):
			end := i + 1
			for end < len(sql) && isDigit(sql[end]) {
				end++
			}
			put(sql[i:end])
			i = end
		case c == '$':
			tagEnd := i + 1
			for tagEnd < len(sql) && isIdent(sql[tagEnd]) && sql[tagEnd] != '$' {
				tagEnd++
			}
			if tagEnd < len(sql) && sql[tagEnd] == '$' {
				tag := sql[i : tagEnd+1]
				if n := strings.Index(sql[tagEnd+1:], tag); n >= 0 {
					lit(sql[tagEnd+1 : tagEnd+1+n])
					i = tagEnd + 1 + n + len(tag)
					continue
				}
			}
			put("$")
			i++
		case (c == 'e' || c == 'E') && i+1 < len(sql) && sql[i+1] == '\'':
			v, end := quoted(sql, i+1, true)
			lit(v)
			i = end
		case isIdentStart(c):
			end := i + 1
			for end < len(sql) && isIdent(sql[end]) {
				end++
			}
			put(sql[i:end])
			i = end
		case isDigit(c) || c == '.' && i+1 < len(sql) && isDigit(sql[i+1]):
			end := i + 1
			for end < len(sql) && (isDigit(sql[end]) || sql[end] == '.' || isIdentStart(sql[end]) ||
				(sql[end] == '+' || sql[end] == '-') && (sql[end-1] == 'e' || sql[end-1] == 'E')) {
				end++
			}
			lit(sql[i:end])
			i = end
		default:
			put(sql[i : i+1])
			i++
		}
	}
	t.SQL = strings.TrimRight(b.String(), "; ")
	return t
}

func maxParam(sql string) int {
	m := 0
	for i := 0; i+1 < len(sql); i++ {
		if sql[i] == '$' && isDigit(sql[i+1]) {
			n := 0
			for i++; i < len(sql) && isDigit(sql[i]) && n < 100000; i++ {
				n = n*10 + int(sql[i]-'0')
			}
			m = max(m, n)
			i--
		}
	}
	return m
}

func commentEnd(sql string, i int) int {
	depth := 0
	for i < len(sql) {
		if strings.HasPrefix(sql[i:], "/*") {
			depth++
			i += 2
		} else if strings.HasPrefix(sql[i:], "*/") {
			depth--
			i += 2
			if depth == 0 {
				return i
			}
		} else {
			i++
		}
	}
	return len(sql)
}

func quoted(sql string, i int, escapes bool) (string, int) {
	var b strings.Builder
	for i++; i < len(sql); i++ {
		switch {
		case escapes && sql[i] == '\\' && i+1 < len(sql):
			b.WriteByte(sql[i])
			i++
			b.WriteByte(sql[i])
		case sql[i] == '\'':
			if i+1 < len(sql) && sql[i+1] == '\'' {
				b.WriteByte('\'')
				i++
				continue
			}
			return b.String(), i + 1
		default:
			b.WriteByte(sql[i])
		}
	}
	return b.String(), len(sql)
}
