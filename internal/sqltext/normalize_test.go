package sqltext

import (
	"testing"
	"unicode/utf8"
)

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"SELECT *\n  FROM  users WHERE id = 42":       "select * from users where id = ?",
		"select $1, $12":                              "select ?, ?",
		"select 'it''s', E'it\\'s', x'ff'":            "select ?, ?, ?",
		`select "Name" from "Users"`:                  `select "Name" from "Users"`,
		"select $$a 'b$$, $fn$ $$ $fn$":               "select ?, ?",
		"select 1.5e-3, .5, 0xFF, 1-2":                "select ?, ?, ?, ?-?",
		"a in (1, 2,3) and b in ($1,$2) and c in (1)": "a in (?) and b in (?) and c in (?)",
		"/* route:home */ select 1 -- trailing":       "select ?",
		"select /* a /* nested */ b */ 1":             "select ?",
		"select col1, t2.id from t2":                  "select col1, t2.id from t2",
		"select 'unterminated":                        "select ?",
		"select data ? 'key'":                         "select data ? ?",
		"":                                            "",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("%q\ngot  %q\nwant %q", in, got, want)
		}
	}
}

func FuzzNormalize(f *testing.F) {
	for _, s := range []string{"select 'a''b', $1 from t -- x", "e'\\'' $a$ b $a$ /* /* */ */ 1e-5", "in (1, 2)"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if !utf8.ValidString(s) {
			t.Skip()
		}
		once := Normalize(s)
		if !utf8.ValidString(once) {
			t.Errorf("%q became invalid text %q", s, once)
		}
		if len(once) > 2*len(s) {
			t.Errorf("%q grew to %q", s, once)
		}
	})
}
