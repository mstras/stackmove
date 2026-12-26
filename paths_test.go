package main

import (
	"reflect"
	"testing"
)

func TestRewrite(t *testing.T) {
	m := map[string]string{"/mnt/two": "/mnt/apps", "/mnt/two/Containers": "/srv/c", "/mnt/apps": "/mnt/two", "/media/me/Big SSD/docs": "/mnt/docs", "/data": "/srv/data"}
	for in, want := range map[string]string{
		"- /mnt/two/Containers/a:/data":        "- /srv/c/a:/data",
		"- /mnt/two/x:/mnt/two/x":              "- /mnt/apps/x:/mnt/two/x",
		"- /data/a:/config":                    "- /srv/data/a:/config",
		"- \"/media/me/Big SSD/docs/m:/m\"":    "- \"/mnt/docs/m:/m\"",
		"ROOT=/mnt/two":                        "ROOT=/mnt/apps",
		"- ${R:-/mnt/two}/x:/x":                "- ${R:-/mnt/apps}/x:/x",
		"- /mnt/two-old/x:/x":                  "- /mnt/two-old/x:/x",
		"- /backup/mnt/two:/x":                 "- /backup/mnt/two:/x",
		"    target: /data":                    "    target: /data",
		"    source: /data":                    "    source: /srv/data",
		"swap /mnt/apps/z":                     "swap /mnt/two/z",
		"- /mnt/two/Containers2:/x\nA=/data\n": "- /mnt/apps/Containers2:/x\nA=/srv/data\n",
	} {
		if got := rewrite(in, m); got != want {
			t.Errorf("rewrite(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMapPath(t *testing.T) {
	m := map[string]string{"/mnt/two": "/a", "/mnt/two/Containers": "/b"}
	for in, want := range map[string]string{"/mnt/two/Containers/x": "/b/x", "/mnt/two/y": "/a/y", "/mnt/twofold": "/mnt/twofold"} {
		if got := mapPath(in, m); got != want {
			t.Errorf("mapPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCollapse(t *testing.T) {
	got := collapse([]string{"/a/b/c", "/a/b", "/a/bc", "/a/b"})
	if want := []string{"/a/b", "/a/bc"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestGroupKeys(t *testing.T) {
	g := groupKeys([]string{"/mnt/two/C/a", "/mnt/two/C/b", "/mnt/x", "/mnt/y", "/path/to/data", "/home/me/a", "/home/me/b"})
	want := map[string]string{"/mnt/two/C/a": "/mnt/two/C", "/mnt/two/C/b": "/mnt/two/C", "/mnt/x": "/mnt/x", "/mnt/y": "/mnt/y", "/path/to/data": "/path/to/data", "/home/me/a": "/home/me/a", "/home/me/b": "/home/me/b"}
	if !reflect.DeepEqual(g, want) {
		t.Errorf("got %v", g)
	}
}

func TestStartOrder(t *testing.T) {
	var got []string
	for _, s := range startOrder([]Stack{{Name: "a", After: []string{"z"}}, {Name: "m", Last: true}, {Name: "z", After: []string{"a"}}, {Name: "b"}}) {
		got = append(got, s.Name)
	}
	if want := []string{"z", "a", "b", "m"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestQuote(t *testing.T) {
	if got := q("it's; rm -rf /"); got != `'it'\''s; rm -rf /'` {
		t.Errorf("got %s", got)
	}
}

func TestMentions(t *testing.T) {
	if !mentions("x=192.168.1.2:80", "192.168.1.2") || mentions("x=192.168.1.20", "192.168.1.2") {
		t.Error("address matching is wrong")
	}
}
