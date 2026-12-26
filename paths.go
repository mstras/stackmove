package main

import (
	"path"
	"sort"
	"strings"
)

// under reports whether p is dir or inside it.
func under(p, dir string) bool {
	return p == dir || dir == "/" || strings.HasPrefix(p, dir+"/")
}

func depth(p string) int { return strings.Count(strings.Trim(p, "/"), "/") + 1 }

var systemDirs = []string{"/proc", "/sys", "/dev", "/run", "/var/run", "/lib", "/lib64", "/usr", "/bin", "/sbin", "/boot", "/tmp", "/var/lib/docker", "/var/log"}
var systemFiles = map[string]bool{"/etc/localtime": true, "/etc/timezone": true, "/etc/passwd": true, "/etc/group": true, "/etc/shadow": true, "/etc/hosts": true, "/etc/hostname": true, "/etc/resolv.conf": true, "/etc/machine-id": true, "/etc/os-release": true, "/etc/docker": true, "/etc/ssl/certs": true}
var broadDirs = map[string]bool{"/": true, "/mnt": true, "/media": true, "/home": true, "/opt": true, "/srv": true, "/var": true, "/root": true, "/etc": true, "/var/lib": true}

func isSystem(p string) bool {
	if systemFiles[p] {
		return true
	}
	for _, d := range systemDirs {
		if under(p, d) {
			return true
		}
	}
	return false
}

// isBroad is true for folders that hold far more than one app's data.
func isBroad(p string) bool {
	return broadDirs[p] || (strings.HasPrefix(p, "/home/") && depth(p) == 2)
}

// collapse drops every path that is inside another one.
func collapse(in []string) []string {
	s := append([]string(nil), in...)
	sort.Strings(s)
	var out []string
next:
	for _, p := range s {
		for _, o := range out {
			if under(p, o) {
				continue next
			}
		}
		out = append(out, p)
	}
	return out
}

// groupKey picks the row a folder is shown under: its parent when that parent
// holds at least two of the folders and isn't a system-wide folder.
func groupKeys(paths []string) map[string]string {
	n := map[string]int{}
	for _, p := range paths {
		n[path.Dir(p)]++
	}
	set := map[string]bool{}
	for _, p := range paths {
		set[p] = true
	}
	out := map[string]string{}
	for _, p := range paths {
		d := path.Dir(p)
		if n[d] >= 2 && depth(d) >= 2 && !isBroad(d) {
			out[p] = d
		} else {
			out[p] = p
		}
	}
	return out
}

// mapPath applies the longest matching rename.
func mapPath(p string, m map[string]string) string {
	best := ""
	for from := range m {
		if under(p, from) && len(from) > len(best) {
			best = from
		}
	}
	if best == "" || m[best] == "" {
		return p
	}
	return path.Clean(m[best] + strings.TrimPrefix(p, best))
}

func skipped(p string, skip map[string]bool) bool {
	for d, on := range skip {
		if on && under(p, d) {
			return true
		}
	}
	return false
}

func pathChar(c byte) bool {
	return c == '_' || c == '-' || c == '.' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// pathStarts reports whether a host path can begin at i. A path after ":" is
// the container side of a volume, except in a ${VAR:-/default}.
func pathStarts(line string, i int) bool {
	if i == 0 || strings.HasSuffix(line[:i], ":-") {
		return true
	}
	c := line[i-1]
	return !pathChar(c) && c != '/' && c != ':' && c != '}'
}

// rewrite changes old folders to new ones in a compose or .env file. It works in
// one pass, so a new name is never renamed again, and leaves the container side
// of a volume line alone.
func rewrite(text string, m map[string]string) string {
	var from []string
	for k, v := range m {
		if v != "" && v != k {
			from = append(from, k)
		}
	}
	if len(from) == 0 {
		return text
	}
	sort.Slice(from, func(i, j int) bool { return len(from[i]) > len(from[j]) })
	lines := strings.SplitAfter(text, "\n")
	for li, line := range lines {
		t := strings.TrimLeft(line, " \t-")
		if strings.HasPrefix(t, "target:") || strings.HasPrefix(t, "#") {
			continue
		}
		var b strings.Builder
		for i := 0; i < len(line); {
			hit := false
			if line[i] == '/' && pathStarts(line, i) {
				for _, f := range from {
					if strings.HasPrefix(line[i:], f) && (i+len(f) == len(line) || !pathChar(line[i+len(f)])) {
						b.WriteString(m[f])
						i += len(f)
						hit = true
						break
					}
				}
			}
			if !hit {
				b.WriteByte(line[i])
				i++
			}
		}
		lines[li] = b.String()
	}
	return strings.Join(lines, "")
}

// startOrder sorts stacks so that anything another stack needs comes first and
// tunnels come last.
func startOrder(stacks []Stack) []Stack {
	by := map[string]Stack{}
	var names []string
	for _, s := range stacks {
		by[s.Name] = s
		names = append(names, s.Name)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := by[names[i]], by[names[j]]
		if a.Last != b.Last {
			return !a.Last
		}
		return a.Name < b.Name
	})
	var out []Stack
	seen := map[string]bool{}
	var add func(string)
	add = func(n string) {
		s, ok := by[n]
		if !ok || seen[n] {
			return
		}
		seen[n] = true
		for _, d := range s.After {
			add(d)
		}
		out = append(out, s)
	}
	for _, n := range names {
		add(n)
	}
	return out
}
