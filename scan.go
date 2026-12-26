package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const lbl = "com.docker.compose."

type inspected struct {
	ID    string `json:"Id"`
	Name  string
	Image string
	State struct {
		Running bool
	}
	Config struct {
		Image  string
		Env    []string
		Labels map[string]string
	}
	HostConfig struct {
		NetworkMode   string
		RestartPolicy struct {
			Name              string
			MaximumRetryCount int
		}
		PortBindings   map[string][]struct{ HostIp, HostPort string }
		Devices        []struct{ PathOnHost string }
		DeviceRequests []struct{ Driver string }
		Runtime        string
	}
	Mounts []struct {
		Type, Name, Source, Destination, Driver string
	}
	NetworkSettings struct {
		Networks map[string]struct {
			IPAMConfig *struct{ IPv4Address string }
		}
	}
}

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// tunnels carry public traffic, so they start after everything else is checked.
var tunnels = regexp.MustCompile(`(?i)(^|/)(newt|cloudflared|traefik|caddy|swag|nginx-proxy-manager|pangolin|gerbil|frpc|rathole|ngrok|zoraxy)(:|@|$|-)`)

func dbKind(image string) string {
	n := strings.ToLower(path.Base(strings.SplitN(image, "@", 2)[0]))
	switch {
	case strings.Contains(n, "exporter"), strings.Contains(n, "express"), strings.Contains(n, "admin"), strings.Contains(n, "backup"):
		return ""
	case strings.HasPrefix(n, "postgres"), strings.HasPrefix(n, "postgis"), strings.HasPrefix(n, "pgvector"), strings.HasPrefix(n, "timescaledb"):
		return "postgres"
	case strings.HasPrefix(n, "mariadb"), strings.HasPrefix(n, "mysql"):
		return "mysql"
	case strings.HasPrefix(n, "mongo"):
		return "mongo"
	}
	return ""
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func doScan(ctx context.Context) (*Scan, error) {
	sc := &Scan{At: time.Now(), Volumes: map[string]Volume{}, Networks: map[string]Network{}}
	sc.Host, _ = os.Hostname()
	sc.OS = osName()
	sc.IP = lanIP()
	ver, err := local(ctx, "docker", "version", "--format", "{{.Server.Version}} {{.Server.Arch}}")
	if err != nil {
		return nil, fmt.Errorf("can't reach Docker on this server: %w", err)
	}
	if f := strings.Fields(ver); len(f) == 2 {
		sc.Docker, sc.Arch = f[0], f[1]
	}
	if _, err := local(ctx, "docker", "compose", "version"); err != nil {
		return nil, fmt.Errorf("the Docker Compose plugin is missing on this server: install docker-compose-plugin and scan again")
	}
	ids, err := local(ctx, "docker", "ps", "-aq", "--no-trunc")
	if err != nil {
		return nil, err
	}
	var all []inspected
	if l := strings.Fields(ids); len(l) > 0 {
		out, err := local(ctx, "docker", append([]string{"inspect", "--type", "container"}, l...)...)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(out), &all); err != nil {
			return nil, err
		}
	}
	if err := scanVolumes(ctx, sc); err != nil {
		return nil, err
	}
	if err := scanNetworks(ctx, sc); err != nil {
		return nil, err
	}
	netfs := networkMounts()

	// Compose files deployed by Dockhand, Portainer and the like are recorded
	// as the path inside that container. Follow its mounts back to this server.
	hostPath := func(p string) string {
		if p == "" || exists(p) {
			return p
		}
		best, res := -1, ""
		for _, c := range all {
			for _, m := range c.Mounts {
				if m.Source != "" && under(p, m.Destination) && len(m.Destination) > best {
					if h := path.Join(m.Source, strings.TrimPrefix(p, strings.TrimSuffix(m.Destination, "/"))); exists(h) {
						best, res = len(m.Destination), h
					}
				}
			}
		}
		return res
	}

	stacks := map[string]*Stack{}
	raw := map[string][]inspected{}
	for _, c := range all {
		p := c.Config.Labels[lbl+"project"]
		name := strings.TrimPrefix(c.Name, "/")
		if p == "" || c.Config.Labels["com.docker.swarm.service.id"] != "" {
			sc.Loose = append(sc.Loose, name)
			continue
		}
		if c.Config.Labels[lbl+"oneoff"] == "True" {
			continue
		}
		s := stacks[p]
		if s == nil {
			s = &Stack{Name: p, Movable: true, Suggested: true}
			stacks[p] = s
		}
		raw[p] = append(raw[p], c)
		s.addContainer(c, name, sc)
	}
	sort.Strings(sc.Loose)
	if len(sc.Loose) > 0 {
		sc.Issues = append(sc.Issues, Issue{Level: "warn", Title: fmt.Sprintf("Not part of a Compose stack: %s", strings.Join(sc.Loose, ", ")), Fix: "stackmove only moves Compose stacks. These containers stay as they are on this server."})
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	gate := make(chan struct{}, 4)
	for _, s := range stacks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			gate <- struct{}{}
			defer func() { <-gate }()
			iss := s.findFiles(ctx, raw[s.Name], hostPath)
			mu.Lock()
			sc.Issues = append(sc.Issues, iss...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, s := range stacks {
		sc.Stacks = append(sc.Stacks, *s)
	}
	sort.Slice(sc.Stacks, func(i, j int) bool { return sc.Stacks[i].Name < sc.Stacks[j].Name })
	linkStacks(sc)
	sc.Issues = append(sc.Issues, dataIssues(sc, all)...)
	sc.Places = places(sc, nil)
	for i := range sc.Places {
		p := &sc.Places[i]
		p.Size = -1
		p.Network = p.Kind != "volume" && onNetwork(p.Path, netfs)
	}
	sc.Stores, sc.Disks = stores(sc, all)
	order := map[string]int{"block": 0, "warn": 1, "note": 2}
	sort.SliceStable(sc.Issues, func(i, j int) bool {
		a, b := sc.Issues[i], sc.Issues[j]
		if order[a.Level] != order[b.Level] {
			return order[a.Level] < order[b.Level]
		}
		return a.Stack < b.Stack
	})
	return sc, nil
}

func (s *Stack) addContainer(c inspected, name string, sc *Scan) {
	k := Container{ID: c.ID, Name: name, Service: c.Config.Labels[lbl+"service"], Image: c.Config.Image, ImageID: c.Image,
		Running: c.State.Running, Restart: c.HostConfig.RestartPolicy.Name, DB: dbKind(c.Config.Image)}
	if k.Restart == "" {
		k.Restart = "no"
	}
	if k.Restart == "on-failure" && c.HostConfig.RestartPolicy.MaximumRetryCount > 0 {
		k.Restart += ":" + strconv.Itoa(c.HostConfig.RestartPolicy.MaximumRetryCount)
	}
	for port, bs := range c.HostConfig.PortBindings {
		for _, b := range bs {
			if b.HostPort != "" && b.HostPort != "0" {
				k.Ports = append(k.Ports, b.HostPort+"/"+path.Base(port))
			}
		}
	}
	sort.Strings(k.Ports)
	for _, d := range c.HostConfig.Devices {
		k.Devices = append(k.Devices, d.PathOnHost)
	}
	k.GPU = len(c.HostConfig.DeviceRequests) > 0 || c.HostConfig.Runtime == "nvidia"
	for n, v := range c.NetworkSettings.Networks {
		k.Networks = append(k.Networks, n)
		if v.IPAMConfig != nil && v.IPAMConfig.IPv4Address != "" {
			x := sc.Networks[n]
			x.Static = true
			sc.Networks[n] = x
		}
	}
	for _, m := range c.Mounts {
		k.Targets = append(k.Targets, path.Clean(m.Destination))
		if m.Type == "volume" {
			k.Mounts = append(k.Mounts, m.Name)
		} else if m.Type == "bind" {
			k.Mounts = append(k.Mounts, m.Source)
		}
		switch m.Type {
		case "bind":
			if !isSystem(m.Source) && !has(s.Binds, m.Source) {
				s.Binds = append(s.Binds, m.Source)
			}
		case "volume":
			if hex64.MatchString(m.Name) {
				k.Anon = append(k.Anon, AnonVolume{m.Name, m.Destination})
			} else if !has(s.Volumes, m.Name) {
				s.Volumes = append(s.Volumes, m.Name)
			}
		}
	}
	if tunnels.MatchString(c.Config.Image) {
		s.Last = true
	}
	s.Containers = append(s.Containers, k)
	sort.Slice(s.Containers, func(i, j int) bool { return s.Containers[i].Name < s.Containers[j].Name })
	sort.Strings(s.Binds)
	sort.Strings(s.Volumes)
}

func has(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func (s *Stack) hold(title, fix string) Issue {
	s.Movable, s.Suggested = false, false
	return Issue{Level: "warn", Stack: s.Name, Title: title, Fix: fix}
}

// findFiles locates the compose files and checks that they describe what is
// really running.
func (s *Stack) findFiles(ctx context.Context, cs []inspected, hostPath func(string) string) []Issue {
	l := cs[0].Config.Labels
	s.Dir = hostPath(l[lbl+"project.working_dir"])
	for _, f := range strings.Split(l[lbl+"project.config_files"], ",") {
		if f = strings.TrimSpace(f); f == "" || f == "-" {
			continue
		}
		h := hostPath(f)
		if h == "" {
			return []Issue{s.hold("Its compose file is missing", "Docker says it is at "+f+". Put it back there, then scan again.")}
		}
		s.Files = append(s.Files, h)
	}
	for _, f := range strings.Split(l[lbl+"project.environment_file"], ",") {
		if h := hostPath(strings.TrimSpace(f)); h != "" {
			s.EnvFiles = append(s.EnvFiles, h)
		}
	}
	if s.Dir == "" && len(s.Files) > 0 {
		s.Dir = path.Dir(s.Files[0])
	}
	if s.Dir != "" && len(s.Files) == 0 {
		for _, n := range []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"} {
			if f := path.Join(s.Dir, n); exists(f) {
				s.Files = append(s.Files, f)
				b := strings.TrimSuffix(f, path.Ext(f)) + ".override"
				for _, e := range []string{".yaml", ".yml"} {
					if exists(b + e) {
						s.Files = append(s.Files, b+e)
						break
					}
				}
				break
			}
		}
	}
	if len(s.Files) == 0 {
		return []Issue{s.hold("Its compose file wasn't found", "Save the file as compose.yaml in the stack's folder, deploy it once from there, then scan again.")}
	}
	cfg, serr, err := s.config(ctx)
	vars, _ := s.recoverVars(ctx, cs)
	saved := s.savedVars()
	if err != nil {
		if need := requiredVars(serr); len(need) > 0 {
			return []Issue{s.lostSettings(need, vars)}
		}
		return []Issue{s.hold("Its compose file can't be read", firstLine(serr)+" If a tool such as Portainer or Dockhand holds its settings, add them to a .env file next to the compose file and scan again.")}
	}
	s.Config = cfg.mounts()
	var iss []Issue
	lost, changed := map[string]bool{}, map[string]bool{}
	for _, c := range cs {
		svc, ok := cfg.Services[c.Config.Labels[lbl+"service"]]
		if !ok {
			continue
		}
		run := map[string]string{}
		for _, kv := range c.Config.Env {
			k, v, _ := strings.Cut(kv, "=")
			run[k] = v
		}
		for k, v := range svc.Environment {
			now := ""
			if v != nil {
				now = *v
			}
			if was, ok := run[k]; ok && was != now {
				if now == "" {
					lost[k] = true
				} else {
					changed[k] = true
				}
			}
		}
		where := map[string]string{}
		for _, m := range c.Mounts {
			where[m.Destination] = m.Source
			if m.Type == "volume" {
				where[m.Destination] = m.Name
			}
		}
		for _, m := range s.Config {
			if m.Service == c.Config.Labels[lbl+"service"] {
				if src, ok := where[m.Target]; ok && src != m.Source && !sameFile(src, m.Source) {
					iss = append(iss, s.hold("Its compose file points to different data than the running app",
						fmt.Sprintf("The app uses %s, but the file says %s. Correct the file, redeploy, then scan again.", src, m.Source)))
				}
			}
		}
	}
	// Variables that were set when the app started, but that no file sets now.
	unset := map[string]bool{}
	for n, v := range vars {
		if _, ok := saved[n]; !ok && v != "" && !s.sameWithout(ctx, n, v) {
			unset[n] = true
		}
	}
	if len(lost) > 0 {
		for n := range unset {
			lost[n] = true
		}
		iss = append(iss, s.lostSettings(lost, vars))
	} else if len(unset) > 0 {
		iss = append(iss, s.lostSettings(unset, vars))
	}
	if len(unset) > 0 {
		changed = map[string]bool{}
	}
	if len(changed) > 0 {
		iss = append(iss, Issue{Level: "note", Stack: s.Name, Title: "Its files were edited after it last started: " + keys(changed), Fix: "The new server will use the values in the files."})
	}
	return iss
}

// lostSettings holds the stack back, and offers to save what could be recovered.
func (s *Stack) lostSettings(names map[string]bool, vars map[string]string) Issue {
	s.Missing = nil
	saved := s.savedVars()
	for n, v := range vars {
		if _, ok := saved[n]; !ok && v != "" {
			s.Missing = append(s.Missing, n)
		}
	}
	sort.Strings(s.Missing)
	for _, n := range s.Missing {
		names[n] = true
	}
	i := s.hold("Some of its settings aren't saved in a file: "+keys(names), "They were probably entered in Portainer, Dockhand or a terminal.")
	if len(s.Missing) > 0 {
		i.Action = "save"
		i.Fix += " stackmove can read them from the running app and save them in " + s.envFile() + "."
	} else {
		i.Fix += " Add them to the .env file next to its compose file, then scan again."
	}
	return i
}

var requiredRe = regexp.MustCompile(`required variable (\w+) is missing`)

func requiredVars(serr string) map[string]bool {
	out := map[string]bool{}
	for _, m := range requiredRe.FindAllStringSubmatch(serr, -1) {
		out[m[1]] = true
	}
	return out
}

// sameWithout reports whether the stack comes out the same with a variable
// left unset, for example because it equals the default in the file.
func (s *Stack) sameWithout(ctx context.Context, name, value string) bool {
	a, _, e1 := localBoth(ctx, "docker", append(s.composeArgs(nil), "--profile", "*", "config", "--format", "json")...)
	c := command(ctx, "docker", append(s.composeArgs(nil), "--profile", "*", "config", "--format", "json")...)
	c.Env = append(c.Env, name+"="+value)
	b, e2 := c.Output()
	return e1 == nil && e2 == nil && a == string(b)
}

func sameFile(a, b string) bool {
	x, e1 := os.Stat(a)
	y, e2 := os.Stat(b)
	return e1 == nil && e2 == nil && os.SameFile(x, y)
}

func keys(m map[string]bool) string {
	var k []string
	for n := range m {
		k = append(k, n)
	}
	sort.Strings(k)
	if len(k) > 4 {
		return strings.Join(k[:4], ", ") + fmt.Sprintf(" and %d more", len(k)-4)
	}
	return strings.Join(k, ", ")
}

func firstLine(s string) string {
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		if l != "" && !strings.Contains(l, "level=warning") {
			return strings.TrimSpace(l)
		}
	}
	return ""
}

type composeConfig struct {
	Services map[string]struct {
		Environment map[string]*string `json:"environment"`
		Volumes     []struct {
			Type, Source, Target string
		} `json:"volumes"`
	} `json:"services"`
	Volumes map[string]struct {
		Name string `json:"name"`
	} `json:"volumes"`
}

// parseConfig reads "docker compose config", which prints every $ as $$.
func parseConfig(out string) (*composeConfig, error) {
	var c composeConfig
	return &c, json.Unmarshal([]byte(strings.ReplaceAll(out, "$$", "$")), &c)
}

func (c *composeConfig) mounts() []Mount {
	var out []Mount
	for n, s := range c.Services {
		for _, v := range s.Volumes {
			src := v.Source
			if v.Type == "volume" {
				if src == "" {
					continue
				}
				src = c.Volumes[src].Name
			} else if v.Type != "bind" {
				continue
			}
			out = append(out, Mount{n, src, path.Clean(v.Target)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Service+out[i].Target < out[j].Service+out[j].Target })
	return out
}

// composeArgs builds the arguments that make Compose treat the files as the
// same project, wherever they are.
func (s *Stack) composeArgs(m map[string]string) []string {
	a := []string{"compose", "--project-name", s.Name, "--project-directory", mapPath(s.Dir, m)}
	for _, f := range s.Files {
		a = append(a, "--file", mapPath(f, m))
	}
	for _, f := range s.EnvFiles {
		a = append(a, "--env-file", mapPath(f, m))
	}
	return a
}

func (s *Stack) config(ctx context.Context) (*composeConfig, string, error) {
	out, serr, err := localBoth(ctx, "docker", append(s.composeArgs(nil), "--profile", "*", "config", "--format", "json")...)
	if err != nil {
		return nil, serr, err
	}
	c, err := parseConfig(out)
	if err != nil {
		return nil, err.Error(), err
	}
	return c, serr, nil
}

func scanVolumes(ctx context.Context, sc *Scan) error {
	out, err := local(ctx, "docker", "volume", "ls", "-q")
	if err != nil {
		return err
	}
	l := strings.Fields(out)
	if len(l) == 0 {
		return nil
	}
	out, err = local(ctx, "docker", append([]string{"volume", "inspect"}, l...)...)
	if err != nil {
		return err
	}
	var vs []struct {
		Name, Driver, Mountpoint string
		Labels, Options          map[string]string
	}
	if err := json.Unmarshal([]byte(out), &vs); err != nil {
		return err
	}
	for _, v := range vs {
		x := Volume{Name: v.Name, Source: v.Mountpoint, Labels: v.Labels, Special: v.Driver != "local" || len(v.Options) > 0}
		// A volume that stackmove put on another drive is a plain folder there.
		if o := v.Options; v.Driver == "local" && len(o) == 3 && o["type"] == "none" && o["o"] == "bind" && strings.HasPrefix(o["device"], "/") {
			x.Source, x.Device, x.Special = o["device"], o["device"], false
		}
		sc.Volumes[v.Name] = x
	}
	return nil
}

func scanNetworks(ctx context.Context, sc *Scan) error {
	out, err := local(ctx, "docker", "network", "ls", "-q")
	if err != nil {
		return err
	}
	out, err = local(ctx, "docker", append([]string{"network", "inspect"}, strings.Fields(out)...)...)
	if err != nil {
		return err
	}
	var ns []struct {
		Name, Driver string
		Internal     bool
		Labels       map[string]string
		IPAM         struct{ Config []struct{ Subnet string } }
	}
	if err := json.Unmarshal([]byte(out), &ns); err != nil {
		return err
	}
	for _, n := range ns {
		x := Network{Name: n.Name, Driver: n.Driver, Internal: n.Internal, Owner: n.Labels[lbl+"project"]}
		for _, c := range n.IPAM.Config {
			x.Subnets = append(x.Subnets, c.Subnet)
		}
		sc.Networks[n.Name] = x
	}
	return nil
}

func builtinNet(n string) bool { return n == "bridge" || n == "host" || n == "none" }

// linkStacks works out which stacks need another one to start first.
func linkStacks(sc *Scan) {
	for i := range sc.Stacks {
		s := &sc.Stacks[i]
		for _, c := range s.Containers {
			for _, n := range c.Networks {
				if o := sc.Networks[n].Owner; o != "" && o != s.Name && !has(s.After, o) {
					s.After = append(s.After, o)
				}
			}
		}
	}
}

func dataIssues(sc *Scan, all []inspected) []Issue {
	var out []Issue
	for i := range sc.Stacks {
		s := &sc.Stacks[i]
		for _, v := range s.Volumes {
			if sc.Volumes[v].Special {
				out = append(out, s.hold("Volume "+v+" uses network storage or a special driver", "stackmove can't recreate it safely, so move this stack by hand."))
			}
		}
		for _, b := range s.Binds {
			if isBroad(b) {
				out = append(out, Issue{Level: "warn", Stack: s.Name, Title: "It can see all of " + b, Fix: "That's too much to copy on its behalf. Only the folders your stacks use are copied."})
			}
			if under(b, "/path") {
				out = append(out, Issue{Level: "note", Stack: s.Name, Title: "Its data is in " + b, Fix: "That looks like a placeholder from a sample file. It still gets copied, and you can rename it on the way."})
			}
		}
		for _, c := range s.Containers {
			for _, n := range c.Networks {
				if d := sc.Networks[n].Driver; d == "macvlan" || d == "ipvlan" || d == "overlay" {
					out = append(out, s.hold("Network "+n+" is tied to this server's hardware", "Move this stack by hand, because its "+d+" network has to be set up for the new server."))
				}
			}
		}
	}
	if sc.IP != "" {
		var who []string
		for _, c := range all {
			for _, e := range c.Config.Env {
				if mentions(e, sc.IP) {
					if n := c.Config.Labels[lbl+"project"]; n != "" && !has(who, n) {
						who = append(who, n)
					}
				}
			}
		}
		sort.Strings(who)
		if len(who) > 0 {
			out = append(out, Issue{Level: "note", Title: "These have this server's address (" + sc.IP + ") in their settings: " + strings.Join(who, ", "), Fix: "Give the new server the same address after the move and they need no changes."})
		}
	}
	return out
}

func mentions(s, ip string) bool {
	for i := strings.Index(s, ip); i >= 0; {
		e := i + len(ip)
		if e == len(s) || s[e] < '0' || s[e] > '9' {
			return true
		}
		j := strings.Index(s[e:], ip)
		if j < 0 {
			return false
		}
		i = e + j
	}
	return false
}

// places lists everything that has to be copied for the chosen stacks.
// A nil pick means every stack.
func places(sc *Scan, pick map[string]bool) []Place {
	if sc.Units != nil {
		var out []Place
		for _, u := range sc.Units {
			for _, s := range u.Stacks {
				if pick == nil || pick[s] {
					out = append(out, u)
					break
				}
			}
		}
		return out
	}
	var paths []string
	vols := map[string][]string{}
	owners := map[string][]string{}
	add := func(p, s string) {
		// Portainer keeps compose files inside its own volume. They travel with it.
		for n, v := range sc.Volumes {
			if v.Source != "" && under(p, v.Source) {
				if !has(vols[n], s) {
					vols[n] = append(vols[n], s)
				}
				return
			}
		}
		paths = append(paths, p)
		if !has(owners[p], s) {
			owners[p] = append(owners[p], s)
		}
	}
	for _, s := range sc.Stacks {
		if pick != nil && !pick[s.Name] {
			continue
		}
		for _, b := range s.Binds {
			if !isBroad(b) {
				add(b, s.Name)
			}
		}
		if s.Dir != "" && !isBroad(s.Dir) && depth(s.Dir) > 1 {
			add(s.Dir, s.Name)
		} else if s.Dir != "" {
			if f := path.Join(s.Dir, ".env"); exists(f) {
				add(f, s.Name)
			}
		}
		for _, f := range append(append([]string{}, s.Files...), s.EnvFiles...) {
			if path.Dir(f) == s.Dir && !isBroad(s.Dir) && depth(s.Dir) > 1 {
				continue
			}
			add(f, s.Name)
		}
		for _, v := range s.Volumes {
			if !has(vols[v], s.Name) {
				vols[v] = append(vols[v], s.Name)
			}
		}
	}
	var out []Place
	for _, p := range collapse(paths) {
		pl := Place{Path: p, Kind: "folder"}
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			pl.Kind = "file"
		}
		for o, ss := range owners {
			if under(o, p) {
				for _, s := range ss {
					if !has(pl.Stacks, s) {
						pl.Stacks = append(pl.Stacks, s)
					}
				}
			}
		}
		sort.Strings(pl.Stacks)
		out = append(out, pl)
	}
	var vn []string
	for v := range vols {
		vn = append(vn, v)
	}
	sort.Strings(vn)
	for _, v := range vn {
		out = append(out, Place{Path: v, Kind: "volume", Stacks: vols[v]})
	}
	return out
}

func osName() string {
	b, _ := os.ReadFile("/etc/os-release")
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return "Linux"
}

func lanIP() string {
	c, err := net.Dial("udp4", "192.0.2.1:9") // picks a route, sends nothing
	if err != nil {
		return ""
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}

// networkMounts lists folders that live on another machine, such as a NAS.
func networkMounts() []string {
	b, _ := os.ReadFile("/proc/self/mounts")
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 3 {
			continue
		}
		t := f[2]
		if strings.HasPrefix(t, "nfs") || t == "cifs" || t == "smb3" || strings.HasPrefix(t, "fuse.") && t != "fuse.mergerfs" && t != "fuse.snapfuse" || t == "9p" {
			out = append(out, strings.NewReplacer(`\040`, " ", `\011`, "\t").Replace(f[1]))
		}
	}
	return out
}

func onNetwork(p string, nets []string) bool {
	for _, n := range nets {
		if n != "/" && under(p, n) {
			return true
		}
	}
	return false
}

func sourceOf(sc *Scan, p Place) string {
	if p.Kind == "volume" {
		return sc.Volumes[p.Path].Source
	}
	return p.Path
}

func measure(ctx context.Context, p string) int64 {
	out, _ := local(ctx, "du", "-s", "--block-size=1", "--", filepath.Clean(p))
	n, _ := strconv.ParseInt(strings.SplitN(strings.TrimSpace(out), "\t", 2)[0], 10, 64)
	return n
}
