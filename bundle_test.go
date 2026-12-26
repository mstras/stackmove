package main

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func makeBundle(t *testing.T, password string, gz bool) string {
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "a"), bytes.Repeat([]byte("hello"), 700_000), 0o640)
	os.Link(filepath.Join(src, "a"), filepath.Join(src, "b"))
	os.Symlink("a", filepath.Join(src, "l"))
	name := filepath.Join(t.TempDir(), "x")
	f, _ := os.Create(name)
	w, err := newBundleWriter(context.Background(), f, password, gz, func(int64) {})
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{w.bytes("manifest.json", []byte(`{"version":1,"scan":{}}`)), w.tree(src, "data/0"), w.finish(), f.Close()} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return name
}

func readBundle(name, password string) error {
	b, err := openBundle(name, password)
	if err != nil {
		return err
	}
	defer b.Close()
	e := &engine{}
	e.s.Job = &Job{}
	return e.eachEntry(context.Background(), b, &jobCtl{e: e}, func(*tar.Header, io.Reader) error { return nil })
}

func TestBundle(t *testing.T) {
	for _, pw := range []string{"", "a good password"} {
		for _, gz := range []bool{false, true} {
			n := makeBundle(t, pw, gz)
			if err := readBundle(n, pw); err != nil {
				t.Fatalf("pw=%q gz=%v: %v", pw, gz, err)
			}
			p, _ := os.ReadFile(n)
			for what, bad := range map[string][]byte{"cut short": p[:len(p)*2/3], "changed": flip(p, len(p)/2), "missing its end": p[:max(0, len(p)-3000)]} {
				os.WriteFile(n+".bad", bad, 0o600)
				if err := readBundle(n+".bad", pw); err == nil {
					t.Errorf("pw=%q gz=%v: a file that was %s passed", pw, gz, what)
				}
			}
			if pw != "" {
				if err := readBundle(n, "wrong password"); !errors.Is(err, errPassword) {
					t.Errorf("wrong password: %v", err)
				}
			}
		}
	}
}

func flip(p []byte, i int) []byte { q := bytes.Clone(p); q[i] ^= 1; return q }

// A hostile file must not write outside its folder.
func TestUnpackStaysInside(t *testing.T) {
	outside := t.TempDir()
	u, err := openUnpack(filepath.Join(t.TempDir(), "in"), "data/0", false)
	if err != nil {
		t.Fatal(err)
	}
	put := func(h tar.Header, body string) error {
		h.Size, h.Uid, h.Gid, h.Mode = int64(len(body)), os.Getuid(), os.Getgid(), 0o600
		return u.entry(&h, bytes.NewReader([]byte(body)), make([]byte, 4096))
	}
	if err := put(tar.Header{Name: "data/0/out", Typeflag: tar.TypeSymlink, Linkname: outside}, ""); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"data/0/out/evil", "data/0/../evil", "data/0/../../evil"} {
		if put(tar.Header{Name: n, Typeflag: tar.TypeReg}, "x") == nil {
			t.Errorf("%s was written", n)
		}
	}
	if e, _ := os.ReadDir(outside); len(e) != 0 {
		t.Error("something was written outside")
	}
}

func TestRewriteRelative(t *testing.T) {
	in := "- ./data:/data\n- \"./data/sub:/x\"\n- ./database:/y\n# - ./data:/z\nsource: ./data\n"
	want := "- /big/d:/data\n- \"/big/d/sub:/x\"\n- ./database:/y\n# - ./data:/z\nsource: /big/d\n"
	if got := rewriteRelative(in, "/s/app", "/s/app/data", "/big/d"); got != want {
		t.Errorf("got %q", got)
	}
}

func TestPackGroups(t *testing.T) {
	g := packGroups([]Stack{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}}, []Place{{Stacks: []string{"c", "d"}}, {Stacks: []string{"b", "d"}}, {Stacks: []string{"a"}}})
	if len(g) != 2 || len(g[0]) != 1 || len(g[1]) != 3 {
		t.Errorf("got %v", g)
	}
}
