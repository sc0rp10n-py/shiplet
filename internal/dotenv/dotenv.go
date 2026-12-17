// Package dotenv reads .env text.
package dotenv

import (
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// MaxValueBytes is the largest value Shiplet keeps.
const MaxValueBytes = 64 << 10

// Pair is one KEY=value line.
type Pair struct{ Key, Value string }

// Error is a line that could not be read.
type Error struct {
	Line int
	Msg  string // never contains any part of the input
}

// Parse reads .env text: comments, an optional "export " prefix,
// single and double quotes (escapes only in double quotes), multi-line quoted
// values, CRLF, "=" inside values, and "#" comments after whitespace in
// unquoted values. A key that appears twice keeps its last value. Errors name
// the line and never repeat what was written there.
func Parse(src string) ([]Pair, []Error) {
	src = strings.TrimPrefix(src, "\xef\xbb\xbf")
	var pairs []Pair
	var errs []Error
	index := map[string]int{}
	n := len(src)
	line := 1

	for i := 0; i < n; {
		eol := strings.IndexByte(src[i:], '\n')
		if eol < 0 {
			eol = n
		} else {
			eol += i
		}
		raw := strings.TrimSuffix(src[i:eol], "\r")
		next := min(eol+1, n)
		fail := func(msg string) {
			errs = append(errs, Error{Line: line, Msg: msg})
		}
		advance := func(to int) {
			line += strings.Count(src[i:to], "\n")
			i = to
		}

		text := strings.TrimLeft(raw, " \t")
		if text == "" || text[0] == '#' {
			advance(next)
			continue
		}
		if len(text) > 6 && strings.HasPrefix(text, "export") && (text[6] == ' ' || text[6] == '\t') {
			text = strings.TrimLeft(text[6:], " \t")
		}
		eq := strings.IndexByte(text, '=')
		if eq < 0 {
			fail("expected KEY=value")
			advance(next)
			continue
		}
		key := strings.TrimRight(text[:eq], " \t")
		valuePos := i + (len(raw) - len(text)) + eq + 1

		value, end, ok := readValue(src, valuePos, eol)
		switch {
		case !ok:
			fail("unterminated quote")
			i = n // nothing after an open quote can be trusted
			continue
		case end < 0:
			fail("unexpected text after the closing quote")
			advance(next)
			continue
		}
		next = min(end+1, n)

		switch {
		case core.ValidEnvKey(key) != nil:
			fail("invalid variable name")
		case len(value) > MaxValueBytes:
			fail("value is larger than 64 KB")
		case strings.ContainsRune(value, 0):
			fail("value contains a NUL byte")
		default:
			if at, dup := index[key]; dup {
				pairs[at].Value = value
			} else {
				index[key] = len(pairs)
				pairs = append(pairs, Pair{key, value})
			}
		}
		advance(next)
	}
	return pairs, errs
}

// readValue reads the value that starts at pos. eol is the end of that
// physical line. It returns the value and the index of the newline that ends
// the logical line (or len(src)). ok is false for an unterminated quote; end
// is -1 for text after a closing quote.
func readValue(src string, pos, eol int) (value string, end int, ok bool) {
	p := pos
	for p < len(src) && (src[p] == ' ' || src[p] == '\t') {
		p++
	}
	if p < eol && (src[p] == '"' || src[p] == '\'') {
		value, close, ok := readQuoted(src, p)
		if !ok {
			return "", 0, false
		}
		lineEnd := strings.IndexByte(src[close:], '\n')
		if lineEnd < 0 {
			lineEnd = len(src)
		} else {
			lineEnd += close
		}
		tail := strings.Trim(src[close:lineEnd], " \t\r")
		if tail != "" && tail[0] != '#' {
			return "", -1, true
		}
		return value, lineEnd, true
	}

	rest := strings.TrimSuffix(src[pos:eol], "\r")
	for j := 0; j < len(rest); j++ {
		if rest[j] == '#' && j > 0 && (rest[j-1] == ' ' || rest[j-1] == '\t') {
			rest = rest[:j]
			break
		}
	}
	return strings.TrimRight(strings.TrimLeft(rest, " \t"), " \t"), eol, true
}

// readQuoted reads a quoted value starting at the quote at src[start]. It
// returns the value and the index just after the closing quote.
func readQuoted(src string, start int) (value string, after int, ok bool) {
	q := src[start]
	var b strings.Builder
	for j := start + 1; j < len(src); j++ {
		c := src[j]
		switch {
		case c == q:
			return b.String(), j + 1, true
		case c == '\r' && j+1 < len(src) && src[j+1] == '\n':
			// CRLF inside a quoted value becomes a plain newline.
		case c == '\\' && q == '"' && j+1 < len(src):
			j++
			switch src[j] {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '\\', '"', '$':
				b.WriteByte(src[j])
			default:
				b.WriteByte('\\')
				b.WriteByte(src[j])
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", 0, false
}
