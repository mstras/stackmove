package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"syscall"
)

// Tools such as Portainer and Dockhand can keep a stack's settings to
// themselves. The running containers still have the values, so stackmove can
// work out what each variable was and save it in a file.

type rawConfig struct {
	Services map[string]struct {
		Image       string `json:"image"`
		Environment any    `json:"environment"`
		Volumes     []any  `json:"volumes"`
		Ports       []any  `json:"ports"`
	} `json:"services"`
}

var varRe = regexp.MustCompile(`\$\$|\$\{([A-Za-z_][A-Za-z0-9_]*)(:?[-?+][^{}]*)?\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// solve compares an expression such as "http://${HOST}:80" with the value an
// app is really using. It fills in the variable when only one is unknown.
func solve(expr, value string, known map[string]string) (string, string, bool) {
	name, pat, last, seen := "", "^", 0, 0
	for _, m := range varRe.FindAllStringSubmatchIndex(expr, -1) {
		pat += regexp.QuoteMeta(expr[last:m[0]])
		last = m[1]
		if expr[m[0]:m[1]] == "$$" {
			pat += `\$`
			continue
		}
		n := ""
		if m[2] >= 0 {
			n = expr[m[2]:m[3]]
		} else {
			n = expr[m[6]:m[7]]
		}
		if m[4] >= 0 && strings.Contains(expr[m[4]:m[5]][:min(2, m[5]-m[4])], "+") {
			return "", "", false // ${X:+y} doesn't show what X was
		}
		if v, ok := known[n]; ok {
			pat += regexp.QuoteMeta(v)
			continue
		}
		if name != "" && name != n {
			return "", "", false
		}
		if seen++; seen > 1 {
			return "", "", false
		}
		name = n
		pat += `([\s\S]*)`
	}
	if name == "" {
		return "", "", false
	}
	re, err := regexp.Compile(pat + regexp.QuoteMeta(expr[last:]) + "$")
	if err != nil {
		return "", "", false
	}
	g := re.FindStringSubmatch(value)
	if g == nil {
		return "", "", false
	}
	return name, g[1], true
}

type pair struct{ expr, value string }

func (r *rawConfig) pairs(cs []inspected) []pair {
	var out []pair
	add := func(e, v string) {
		if strings.Contains(e, "$") {
			out = append(out, pair{e, v})
		}
	}
	for _, c := range cs {
		s, ok := r.Services[c.Config.Labels[lbl+"service"]]
		if !ok {
			continue
		}
		env := map[string]string{}
		for _, kv := range c.Config.Env {
			k, v, _ := strings.Cut(kv, "=")
			env[k] = v
		}
		set := func(k, e string) {
			if v, ok := env[k]; ok {
				add(e, v)
			}
		}
		switch e := s.Environment.(type) {
		case map[string]any:
			for k, v := range e {
				if v == nil {
					set(k, "${"+k+"}")
				} else {
					set(k, fmt.Sprint(v))
				}
			}
		case []any:
			for _, x := range e {
				k, v, ok := strings.Cut(fmt.Sprint(x), "=")
				if !ok {
					v = "${" + k + "}"
				}
				set(k, v)
			}
		}
		add(s.Image, c.Config.Image)
		for _, x := range s.Volumes {
			src, dst := "", ""
			if m, ok := x.(map[string]any); ok {
				src, _ = m["source"].(string)
				dst, _ = m["target"].(string)
			}
			for _, m := range c.Mounts {
				if m.Type == "bind" && m.Destination == path.Clean(dst) {
					add(src, m.Source)
				}
			}
		}
		for _, x := range s.Ports {
			pub, dst := "", ""
			switch p := x.(type) {
			case string:
				if i := strings.LastIndex(p, ":"); i > 0 {
					pub, dst = p[:i], p[i+1:]
				}
			case map[string]any:
				pub, dst = fmt.Sprint(p["published"]), fmt.Sprint(p["target"])
			}
			if !strings.Contains(dst, "/") {
				dst += "/tcp"
			}
			if b := c.HostConfig.PortBindings[dst]; len(b) == 1 {
				v := b[0].HostPort
				if strings.Contains(pub, ":") && b[0].HostIp != "" {
					v = b[0].HostIp + ":" + v
				}
				add(pub, v)
			}
		}
	}
	return out
}

// recoverVars finds the variables that no file provides and what they were.
func (s *Stack) recoverVars(ctx context.Context, cs []inspected) (map[string]string, error) {
	out, serr, err := localBoth(ctx, "docker", append(s.composeArgs(nil), "--profile", "*", "config", "--no-interpolate", "--format", "json")...)
	if err != nil {
		return nil, errors.New(firstLine(serr))
	}
	var raw rawConfig
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, err
	}
	saved := s.savedVars()
	known := map[string]string{}
	for k, v := range saved {
		known[k] = v
	}
	found, clash := map[string]string{}, map[string]bool{}
	ps := raw.pairs(cs)
	sort.Slice(ps, func(i, j int) bool { return len(ps[i].expr) < len(ps[j].expr) })
	for again := true; again; {
		again = false
		for _, p := range ps {
			n, v, ok := solve(p.expr, p.value, known)
			if !ok {
				continue
			}
			if old, seen := found[n]; seen && old != v {
				clash[n] = true
			}
			if _, seen := found[n]; !seen {
				found[n], again = v, true
			}
			known[n] = v
		}
	}
	for n := range clash {
		delete(found, n)
	}
	return found, nil
}

// envFile is where Compose reads the stack's variables from.
func (s *Stack) envFile() string {
	if n := len(s.EnvFiles); n > 0 {
		return s.EnvFiles[n-1]
	}
	return path.Join(s.Dir, ".env")
}

var envLine = regexp.MustCompile(`(?m)^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_.]*)\s*[=:]\s*(.*?)\s*$`)

func (s *Stack) savedVars() map[string]string {
	out := map[string]string{}
	files := s.EnvFiles
	if len(files) == 0 {
		files = []string{s.envFile()}
	}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		for _, m := range envLine.FindAllStringSubmatch(string(b), -1) {
			v := m[2]
			if len(v) > 1 && (v[0] == '\'' || v[0] == '"') && v[len(v)-1] == v[0] {
				v = v[1 : len(v)-1]
			}
			out[m[1]] = v
		}
	}
	return out
}

// envQuote writes a value so that Compose reads back exactly the same text.
func envQuote(v string) string {
	if v != "" && strings.IndexFunc(v, func(r rune) bool { return r > 126 || !pathChar(byte(r)) && !strings.ContainsRune("/:@,+=%", r) }) < 0 {
		return v
	}
	if !strings.ContainsAny(v, "'\\") {
		return "'" + v + "'"
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "\n", `\n`, "\r", `\r`, "\t", `\t`).Replace(v) + `"`
}

// SaveSettings writes a stack's missing settings to its .env file.
func (e *engine) SaveSettings(name string) error {
	if e.moved() {
		return errors.New("A move is in progress. Finish it or go back first.")
	}
	st := e.copyState()
	if st.Scan == nil || st.Task == "unpack" {
		return errors.New("Scan this server first.")
	}
	var s *Stack
	for _, x := range st.Scan.Stacks {
		if x.Name == name && len(x.Missing) > 0 {
			s = &x
		}
	}
	if s == nil {
		return errors.New("That stack has no settings to save.")
	}
	if st.Demo {
		e.update(func(x *State) {
			for i := range x.Scan.Stacks {
				if x.Scan.Stacks[i].Name == name {
					x.Scan.Stacks[i].Missing, x.Scan.Stacks[i].Movable, x.Picked[name] = nil, true, true
				}
			}
			var keep []Issue
			for _, i := range x.Scan.Issues {
				if i.Stack != name || i.Action == "" {
					keep = append(keep, i)
				}
			}
			x.Scan.Issues, x.Saved = keep, &Saved{name, s.Dir + "/.env"}
		})
		return nil
	}
	return e.start("save", []string{"Save " + name + "'s settings", "Look at this server", "Measure your data", "Look inside your containers"}, func(ctx context.Context, j *jobCtl) error {
		j.next()
		if err := s.save(ctx); err != nil {
			return err
		}
		e.update(func(x *State) { x.Saved = &Saved{name, s.envFile()} })
		return e.look(ctx, j)
	})
}

func (s *Stack) save(ctx context.Context) error {
	var ids []string
	for _, c := range s.Containers {
		ids = append(ids, c.ID)
	}
	out, err := local(ctx, "docker", append([]string{"inspect", "--type", "container"}, ids...)...)
	if err != nil {
		return errors.New("The stack has changed since the scan. Scan again first.")
	}
	var cs []inspected
	if err := json.Unmarshal([]byte(out), &cs); err != nil {
		return err
	}
	vars, err := s.recoverVars(ctx, cs)
	if err != nil {
		return err
	}
	f := s.envFile()
	old, err := os.ReadFile(f)
	had := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	text := string(old)
	if had && text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	text += "\n# Saved by stackmove from the running app\n"
	n := 0
	for _, k := range s.Missing {
		if v, ok := vars[k]; ok {
			text += k + "=" + envQuote(v) + "\n"
			n++
		}
	}
	if n == 0 {
		return errors.New("The values couldn't be worked out this time. Scan again.")
	}
	if had {
		if _, err := local(ctx, "cp", "-p", "--", f, f+backupExt); err != nil {
			return err
		}
	}
	undo := func() {
		if had {
			os.WriteFile(f, old, 0o600)
		} else {
			os.Remove(f)
		}
	}
	if err := os.WriteFile(f, []byte(strings.TrimPrefix(text, "\n")), 0o600); err != nil {
		undo()
		return err
	}
	if !had { // belongs to whoever owns the compose file
		if fi, err := os.Stat(s.Files[0]); err == nil {
			st := fi.Sys().(*syscall.Stat_t)
			os.Chown(f, int(st.Uid), int(st.Gid))
		}
	}
	// Read it back through Compose, the only reader that matters.
	cfg, serr, err := s.config(ctx)
	if err != nil {
		undo()
		return fmt.Errorf("Compose couldn't read the settings back, so nothing was saved. %s", firstLine(serr))
	}
	raw, err := s.rawAfter(ctx, vars)
	if err != nil {
		undo()
		return err
	}
	for _, c := range cs {
		svc := c.Config.Labels[lbl+"service"]
		for _, kv := range c.Config.Env {
			k, was, _ := strings.Cut(kv, "=")
			now, ok := cfg.Services[svc].Environment[k]
			if ok && now != nil && *now != was && raw[svc+" "+k] {
				undo()
				return fmt.Errorf("%s would have come out differently, so nothing was saved. Add the settings to %s by hand.", k, f)
			}
		}
	}
	return nil
}

// rawAfter lists the settings that depend only on the variables being saved.
func (s *Stack) rawAfter(ctx context.Context, vars map[string]string) (map[string]bool, error) {
	out, err := local(ctx, "docker", append(s.composeArgs(nil), "--profile", "*", "config", "--no-interpolate", "--format", "json")...)
	if err != nil {
		return nil, err
	}
	var raw rawConfig
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, err
	}
	res := map[string]bool{}
	for n, svc := range raw.Services {
		note := func(k, e string) {
			ok := false
			for _, m := range varRe.FindAllStringSubmatch(e, -1) {
				v := m[1] + m[3]
				if v == "" {
					continue
				}
				if _, in := vars[v]; !in || !has(s.Missing, v) {
					return
				}
				ok = true
			}
			res[n+" "+k] = ok
		}
		switch e := svc.Environment.(type) {
		case map[string]any:
			for k, v := range e {
				note(k, fmt.Sprint(v))
			}
		case []any:
			for _, x := range e {
				if k, v, ok := strings.Cut(fmt.Sprint(x), "="); ok {
					note(k, v)
				}
			}
		}
	}
	return res, nil
}
