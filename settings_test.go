package main

import (
	"reflect"
	"testing"
)

func TestSolve(t *testing.T) {
	for _, c := range []struct {
		expr, value, name, want string
		known                   map[string]string
		ok                      bool
	}{
		{"${A}", "x", "A", "x", nil, true},
		{"${A:-d}", "x$y", "A", "x$y", nil, true},
		{"${A:?need it}", "x\ny", "A", "x\ny", nil, true},
		{"$A", "x", "A", "x", nil, true},
		{"http://${H}:80/p", "http://h.b:80/p", "H", "h.b", nil, true},
		{"a$$b${C}", "a$bz", "C", "z", nil, true},
		{"${U}:${P}@db", "me:pw@db", "P", "pw", map[string]string{"U": "me"}, true},
		{"${U}:${P}@db", "me:pw@db", "", "", nil, false},
		{"${A:+on}", "on", "", "", nil, false},
		{"${A}.x", "nope", "", "", nil, false},
		{"plain", "plain", "", "", nil, false},
	} {
		n, v, ok := solve(c.expr, c.value, c.known)
		if ok != c.ok || n != c.name || v != c.want {
			t.Errorf("solve(%q, %q) = %q, %q, %v", c.expr, c.value, n, v, ok)
		}
	}
}

func TestEnvQuote(t *testing.T) {
	for in, want := range map[string]string{
		"abc/1:2@x": "abc/1:2@x", "": "''", "a b": "'a b'", "a$b": "'a$b'", "it's $5": `"it's \$5"`, `a\b`: `"a\\b"`, "a#b": "'a#b'",
	} {
		if got := envQuote(in); got != want {
			t.Errorf("envQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestInsideOf(t *testing.T) {
	diff := "C /app\nA /app/data\nA /app/data/x.json\nA /app/my.db\nA /tmp/y.db\nA /vol/z.db\nC /etc\nA /etc/foo.conf\nA /app/__pycache__/a.pyc\nA /root/.cache/q.sqlite\nD /app/data/gone.db\n"
	if got, want := insideOf(diff, []string{"/vol"}), []string{"/app/my.db", "/app/data/x.json"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestFromHuman(t *testing.T) {
	for in, want := range map[string]int64{"1.5GB": 15e8, "12kB": 12e3, "0B": 0, "N/A": 0, "": 0} {
		if got := fromHuman(in); got != want {
			t.Errorf("fromHuman(%q) = %d", in, got)
		}
	}
}
