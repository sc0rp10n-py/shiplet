package api

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func TestDotenv(t *testing.T) {
	type kv = dotenvPair
	cases := []struct {
		name string
		in   string
		want []kv
		errs []string // "line:message"
	}{
		{"empty", "", nil, nil},
		{"comments and blanks", "# one\n\n   # two\n\t\nA=1", []kv{{"A", "1"}}, nil},
		{"export", "export A=1\nexport   B=2\nexportC=3", []kv{{"A", "1"}, {"B", "2"}, {"exportC", "3"}}, nil},
		{"equals in value", "URL=postgres://u:p@h/db?a=b&c=d==", []kv{{"URL", "postgres://u:p@h/db?a=b&c=d=="}}, nil},
		{"spaces around", "  A = 1  \nB=\t2\t", []kv{{"A", "1"}, {"B", "2"}}, nil},
		{"empty values", "A=\nB=\"\"\nC=''\nD=   ", []kv{{"A", ""}, {"B", ""}, {"C", ""}, {"D", ""}}, nil},
		{"inline comment after space", "A=1 # note\nB=2\t#note\nC=3#not a comment\nD=#start", []kv{{"A", "1"}, {"B", "2"}, {"C", "3#not a comment"}, {"D", "#start"}}, nil},
		{"comment only after equals", "A= # nothing", []kv{{"A", ""}}, nil},
		{"double quotes", `A="a b"` + "\n" + `B="x # y"` + "\n" + `C="q" # c`, []kv{{"A", "a b"}, {"B", "x # y"}, {"C", "q"}}, nil},
		{"escapes", `A="l1\nl2\ttab \"q\" back\\slash \$ \x"`, []kv{{"A", "l1\nl2\ttab \"q\" back\\slash $ \\x"}}, nil},
		{"single quotes literal", `A='no \n escape $X "dq"'`, []kv{{"A", `no \n escape $X "dq"`}}, nil},
		{"multi line", "KEY=\"-----BEGIN-----\nline2\n-----END-----\"\nNEXT=1", []kv{{"KEY", "-----BEGIN-----\nline2\n-----END-----"}, {"NEXT", "1"}}, nil},
		{"multi line single", "K='a\nb'\nZ=1", []kv{{"K", "a\nb"}, {"Z", "1"}}, nil},
		{"crlf", "A=1\r\nB=\"x\r\ny\"\r\n# c\r\nC=3\r\n", []kv{{"A", "1"}, {"B", "x\ny"}, {"C", "3"}}, nil},
		{"duplicates last wins", "A=1\nB=2\nA=3", []kv{{"A", "3"}, {"B", "2"}}, nil},
		{"bom", "\xef\xbb\xbfA=1", []kv{{"A", "1"}}, nil},
		{"no trailing newline", "A=1\nB=2", []kv{{"A", "1"}, {"B", "2"}}, nil},
		{"unicode", "A=héllo wörld ✓", []kv{{"A", "héllo wörld ✓"}}, nil},
		{"missing equals", "A=1\nJUSTAKEY\nB=2", []kv{{"A", "1"}, {"B", "2"}}, []string{"2:expected KEY=value"}},
		{"bad name", "1A=x\nA B=x\n=x\nOK=1", []kv{{"OK", "1"}}, []string{"1:invalid variable name", "2:invalid variable name", "3:invalid variable name"}},
		{"unterminated", "A=1\nB=\"never closed\nC=3", []kv{{"A", "1"}}, []string{"2:unterminated quote"}},
		{"text after quote", "A=\"x\" y\nB=2", []kv{{"B", "2"}}, []string{"1:unexpected text after the closing quote"}},
		{"error line numbers after multi line", "A=\"1\n2\n3\"\nBAD\n", []kv{{"A", "1\n2\n3"}}, []string{"4:expected KEY=value"}},
		{"nul", "A=a\x00b", nil, []string{"1:value contains a NUL byte"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, errs := parseDotenv(c.in)
			if !reflect.DeepEqual(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
				t.Errorf("pairs\n got %q\nwant %q", got, c.want)
			}
			var gotErrs []string
			for _, e := range errs {
				gotErrs = append(gotErrs, fmt.Sprintf("%d:%s", e.Line, e.Msg))
			}
			if !reflect.DeepEqual(gotErrs, c.errs) && !(len(gotErrs) == 0 && len(c.errs) == 0) {
				t.Errorf("errors\n got %q\nwant %q", gotErrs, c.errs)
			}
		})
	}
}

func TestDotenvLimits(t *testing.T) {
	big := strings.Repeat("v", maxValueBytes+1)
	_, errs := parseDotenv("A=" + big + "\nB=ok")
	if len(errs) != 1 || errs[0].Line != 1 || strings.Contains(errs[0].Msg, "vvv") {
		t.Fatalf("%+v", errs)
	}
	pairs, errs := parseDotenv("A=" + big[:maxValueBytes])
	if len(errs) != 0 || len(pairs) != 1 {
		t.Fatalf("exactly 64 KB is fine: %+v", errs)
	}
}

// Errors must never repeat what the user wrote.
func TestDotenvErrorsDoNotEchoInput(t *testing.T) {
	secret := "hunter2-SECRET"
	for _, in := range []string{secret, "A=\"" + secret, "A=\"x\" " + secret, secret + " B=1", "1" + secret + "=x", "A=" + secret + "\x00"} {
		_, errs := parseDotenv(in)
		if len(errs) == 0 {
			t.Errorf("%q: expected an error", in)
		}
		for _, e := range errs {
			if strings.Contains(e.Msg, secret) || strings.Contains(e.Msg, "hunter") {
				t.Errorf("%q: error echoes input: %s", in, e.Msg)
			}
		}
	}
}

func FuzzDotenv(f *testing.F) {
	for _, s := range []string{"A=1", "export A='x'\nB=\"y\\n\"", "A=\"multi\nline\"", "#c\n\n", "A=1 # c", "\xef\xbb\xbfA=1", "A=\"x\" y", "=", "A", "A=\"", "A='"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		pairs, errs := parseDotenv(in)
		lines := strings.Count(in, "\n") + 1
		seen := map[string]bool{}
		for _, p := range pairs {
			if core.ValidEnvKey(p.Key) != nil || len(p.Value) > maxValueBytes || strings.ContainsRune(p.Value, 0) || seen[p.Key] {
				t.Fatalf("bad pair %q", p)
			}
			seen[p.Key] = true
		}
		last := 0
		for _, e := range errs {
			if e.Line < 1 || e.Line > lines || e.Line < last {
				t.Fatalf("error line %d of %d (after %d)", e.Line, lines, last)
			}
			last = e.Line
			switch e.Msg {
			case "expected KEY=value", "invalid variable name", "unterminated quote", "unexpected text after the closing quote",
				"value is larger than 64 KB", "value contains a NUL byte":
			default:
				t.Fatalf("unexpected message %q", e.Msg)
			}
		}
	})
}

// Whatever value is quoted properly must come back unchanged.
func FuzzDotenvRoundTrip(f *testing.F) {
	for _, s := range []string{"plain", "with \"quotes\"", "multi\nline", "back\\slash", "tab\t", "cr\r\nlf", "# not a comment", "é✓", "trailing "} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, value string) {
		if strings.ContainsRune(value, 0) || !utf8.ValidString(value) || len(value) > 1000 {
			t.Skip()
		}
		esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`).Replace(value)
		for _, in := range []string{`K="` + esc + `"`, "export K = \"" + esc + "\" # c\r\n"} {
			pairs, errs := parseDotenv(in)
			if len(errs) != 0 || len(pairs) != 1 || pairs[0].Value != value {
				t.Fatalf("value %q written as %q parsed to %q (errors %v)", value, in, pairs, errs)
			}
		}
		// Single quotes keep everything literal, unless the value has a quote
		// (or a CR, which a CRLF line ending would make ambiguous).
		if !strings.ContainsAny(value, "'\r") {
			pairs, errs := parseDotenv("K='" + value + "'")
			if len(errs) != 0 || len(pairs) != 1 || pairs[0].Value != value {
				t.Fatalf("single quoted %q parsed to %q (%v)", value, pairs, errs)
			}
		}
	})
}
