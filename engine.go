package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type engine struct {
	store
	cancel   context.CancelFunc
	password string // for the opened file; never saved
}

var version = "dev"

func newEngine(dir string, demo bool) (*engine, error) {
	e := &engine{}
	e.dir = dir
	if dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		e.load()
		if err := e.ensureKey(); err != nil {
			return nil, err
		}
	}
	e.s.Version, e.s.Demo = version, demo
	if e.s.Phase == "" {
		e.reset()
	}
	if e.s.Task == "" && e.s.Scan != nil { // saved by 0.1.0
		e.s.Task = "move"
	}
	if demo {
		e.s.Setup = "sudo sh -c 'mkdir -p -m 700 /root/.ssh; echo \"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDemoKeyDemoKeyDemoKeyDemoKeyDemoKeyDemoKeyD stackmove-demo\" >> /root/.ssh/authorized_keys; chmod 600 /root/.ssh/authorized_keys'"
	} else {
		k, err := os.ReadFile(filepath.Join(dir, "key.pub"))
		if err != nil {
			return nil, err
		}
		e.s.Setup = "sudo sh -c 'mkdir -p -m 700 /root/.ssh; echo \"" + strings.TrimSpace(string(k)) + "\" >> /root/.ssh/authorized_keys; chmod 600 /root/.ssh/authorized_keys'"
	}
	return e, nil
}

func (e *engine) reset() {
	e.s.Phase = "look"
	e.s.Picked, e.s.Map, e.s.Skip, e.s.Where = map[string]bool{}, map[string]string{}, map[string]bool{}, map[string]Where{}
}

// ensureKey makes a key used only for this move, and an id that lets us notice
// when "the new server" is this same machine.
func (e *engine) ensureKey() error {
	key := filepath.Join(e.dir, "key")
	if exists(key) {
		return nil
	}
	b := make([]byte, 8)
	rand.Read(b)
	id := hex.EncodeToString(b)
	if err := os.WriteFile(filepath.Join(e.dir, "id"), []byte(id), 0o600); err != nil {
		return err
	}
	_, err := local(context.Background(), "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "stackmove-"+id, "-f", key)
	if err != nil {
		return fmt.Errorf("can't create an SSH key (is openssh-client installed?): %w", err)
	}
	return nil
}

func (e *engine) remote(s *State) remote {
	if s.Task == "unpack" {
		return remote{}
	}
	return remote{s.Target.Host, s.Target.Port, e.dir}
}

var errBusy = errors.New("Something is already running. Wait for it to finish, or stop it first.")

// start runs a job in the background. Only one runs at a time.
func (e *engine) start(kind string, steps []string, f func(ctx context.Context, j *jobCtl) error) error {
	e.mu.Lock()
	if e.s.Job != nil && e.s.Job.Running {
		e.mu.Unlock()
		return errBusy
	}
	if e.s.Closed {
		e.mu.Unlock()
		return errors.New("This is finished. Start again from the first page.")
	}
	ctx, cancel := context.WithCancel(context.Background())
	job := &Job{Kind: kind, Running: true, Started: time.Now()}
	for _, n := range steps {
		job.Steps = append(job.Steps, Step{Name: n, State: "todo"})
	}
	e.s.Job, e.cancel = job, cancel
	e.mu.Unlock()
	if err := e.save(); err != nil {
		cancel()
		e.update(func(s *State) { s.Job.Running = false })
		return fmt.Errorf("can't save progress: %w", err)
	}
	go func() {
		defer cancel()
		j := &jobCtl{e: e, cur: -1}
		err := f(ctx, j)
		e.update(func(s *State) {
			job.Running, job.Ended, job.Now, job.Rate = false, time.Now(), "", ""
			if err != nil {
				job.Error = err.Error()
				if errors.Is(err, context.Canceled) {
					job.Error = "Stopped. You can start this step again."
				}
				if j.cur >= 0 {
					job.Steps[j.cur].State = "fail"
				}
			} else {
				job.Pct = 100
				if j.cur >= 0 && job.Steps[j.cur].State == "doing" {
					job.Steps[j.cur].State = "done"
				}
			}
		})
		e.save()
	}()
	return nil
}

type jobCtl struct {
	e   *engine
	cur int
}

func (j *jobCtl) set(f func(*Job)) { j.e.update(func(s *State) { f(s.Job) }) }

func (j *jobCtl) next() {
	j.set(func(b *Job) {
		if j.cur >= 0 && b.Steps[j.cur].State == "doing" {
			b.Steps[j.cur].State = "done"
		}
		j.cur++
		b.Steps[j.cur].State = "doing"
		b.Now, b.Rate, b.Pct = "", "", 0
	})
}

func (j *jobCtl) now(f string, a ...any) { j.set(func(b *Job) { b.Now = fmt.Sprintf(f, a...) }) }
func (j *jobCtl) detail(f string, a ...any) {
	j.set(func(b *Job) { b.Steps[j.cur].Detail = fmt.Sprintf(f, a...) })
}
func (j *jobCtl) note(f string, a ...any) {
	j.set(func(b *Job) { b.Notes = append(b.Notes, fmt.Sprintf(f, a...)); b.Steps[j.cur].State = "warn" })
}
func (j *jobCtl) where(st, state, note string) {
	j.e.update(func(s *State) { s.Where[st] = Where{state, note} })
}

func (e *engine) task() string { e.mu.Lock(); defer e.mu.Unlock(); return e.s.Task }

func (e *engine) phase() string { e.mu.Lock(); defer e.mu.Unlock(); return e.s.Phase }

func (e *engine) moved() bool { e.mu.Lock(); defer e.mu.Unlock(); return e.s.Record != nil }

// Scan looks at this server. It changes nothing.
func (e *engine) Scan() error {
	if e.moved() {
		return errors.New("A move is in progress, so the old server can't be scanned again.")
	}
	if e.s.Demo {
		return e.demoScan()
	}
	if e.task() == "declutter" {
		return e.FindJunk()
	}
	steps := []string{"Look at this server", "Measure your data", "Look inside your containers"}
	if e.task() == "storage" {
		steps = steps[:2]
	}
	return e.start("scan", steps, func(ctx context.Context, j *jobCtl) error {
		return e.look(ctx, j)
	})
}

func (e *engine) look(ctx context.Context, j *jobCtl) error {
	j.next()
	sc, err := doScan(ctx)
	if err != nil {
		return err
	}
	e.useScan(sc)
	j.next()
	if e.task() == "storage" {
		return e.measureStores(ctx, sc, j)
	}
	for i, p := range sc.Places {
		j.now("%s", p.Path)
		n := measure(ctx, sourceOf(sc, p))
		if ctx.Err() != nil {
			return ctx.Err()
		}
		e.update(func(s *State) {
			s.Scan.Places[i].Size = n
			s.Groups = groups(s.Scan)
			s.Job.Pct = float64(i+1) * 100 / float64(len(sc.Places))
		})
	}
	j.next()
	return e.lookInside(ctx, sc, j)
}

func (e *engine) useScan(sc *Scan) {
	e.update(func(s *State) {
		first := s.Scan == nil
		old := s.Picked
		held := map[string]bool{}
		if !first {
			for _, x := range s.Scan.Stacks {
				held[x.Name] = !x.Movable
			}
		}
		s.Scan, s.Picked, s.Where, s.Checks = sc, map[string]bool{}, map[string]Where{}, nil
		s.Copied = time.Time{}
		for _, x := range sc.Stacks {
			was, known := old[x.Name]
			s.Picked[x.Name] = x.Movable && (first && x.Suggested || !first && (!known || was || held[x.Name]))
			s.Where[x.Name] = Where{State: "old"}
		}
		s.Groups = groups(sc)
		for _, g := range s.Groups {
			if g.Network {
				s.Skip[g.Path] = true
			}
		}
		if s.Phase != "look" {
			s.Phase = "look"
		}
	})
}

func groups(sc *Scan) []Group {
	var paths []string
	for _, p := range sc.Places {
		if p.Kind != "volume" {
			paths = append(paths, p.Path)
		}
	}
	key := groupKeys(paths)
	by := map[string]*Group{}
	var out []*Group
	for _, p := range sc.Places {
		k, kind := key[p.Path], p.Kind
		if p.Kind == "volume" {
			k = "Docker volumes"
		} else if k != p.Path {
			kind = "folder"
		}
		g := by[k]
		if g == nil {
			g = &Group{Path: k, Kind: kind}
			by[k] = g
			out = append(out, g)
		}
		g.Places = append(g.Places, p.Path)
		g.Network = g.Network || p.Network
		if p.Size < 0 || g.Size < 0 {
			g.Size = -1
		} else {
			g.Size += p.Size
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].Places) > len(out[j].Places) && out[i].Kind != "volume" })
	r := make([]Group, len(out))
	for i, g := range out {
		r[i] = *g
	}
	return r
}

var hostRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.:_-]*$`)

// Connect checks that the new server is reachable and has what it needs.
func (e *engine) Connect(host string, port int) error {
	host = strings.TrimPrefix(strings.TrimSpace(host), "root@")
	if !hostRe.MatchString(host) {
		return errors.New("Enter the new server's address, such as 192.168.1.50.")
	}
	if port == 0 {
		port = 22
	}
	if port < 1 || port > 65535 {
		return errors.New("The SSH port must be between 1 and 65535.")
	}
	if e.moved() {
		return errors.New("Your apps have already moved, so the new server can't be changed now.")
	}
	if t := e.task(); t != "move" && t != "storage" {
		return errors.New("That isn't needed here.")
	}
	if e.phase() == "look" && !e.hasScan() {
		return errors.New("Scan this server first.")
	}
	if e.s.Demo {
		return e.demoConnect(host, port)
	}
	return e.start("connect", []string{"Connect to the new server"}, func(ctx context.Context, j *jobCtl) error {
		j.next()
		r := remote{host, port, e.dir}
		r.close()
		t := &Target{Host: host, Port: port}
		out, err := r.run(ctx, `. /etc/os-release 2>/dev/null; echo "name=$(hostname)"; echo "os=$PRETTY_NAME"; echo "cpus=$(nproc)"
awk '/MemTotal/{print "mem="$2}' /proc/meminfo; echo "uid=$(id -u)"; echo "id=$(cat /var/lib/stackmove/id 2>/dev/null)"
command -v rsync >/dev/null && echo rsync=1; command -v docker >/dev/null && echo cli=1
echo "docker=$(docker version --format '{{.Server.Arch}}' 2>/dev/null)"; docker compose version >/dev/null 2>&1 && echo compose=1; true`)
		if err != nil {
			return connectError(host, err)
		}
		v := map[string]string{}
		for _, l := range strings.Split(out, "\n") {
			if k, x, ok := strings.Cut(l, "="); ok {
				v[k] = strings.TrimSpace(x)
			}
		}
		t.Name, t.OS, t.Arch = v["name"], v["os"], v["docker"]
		t.CPUs, _ = strconv.Atoi(v["cpus"])
		t.MemKB, _ = strconv.ParseInt(v["mem"], 10, 64)
		if f, err := local(ctx, "ssh-keygen", "-lf", filepath.Join(e.dir, "known_hosts"), "-F", knownName(host, port)); err == nil {
			for _, w := range strings.Fields(f) {
				if strings.HasPrefix(w, "SHA256:") {
					t.Finger = w
				}
			}
		}
		add := func(title, fix string) {
			t.Problems = append(t.Problems, Issue{Level: "block", Title: title, Fix: fix})
		}
		me, _ := os.ReadFile(filepath.Join(e.dir, "id"))
		if v["id"] != "" && v["id"] == string(me) {
			return errors.New("That address is this same server. Enter the new server's address.")
		}
		if v["cli"] == "" {
			add("Docker isn't installed", "curl -fsSL https://get.docker.com | sudo sh")
		} else if v["docker"] == "" {
			add("Docker is installed but not running", "sudo systemctl enable --now docker")
		} else if v["compose"] == "" {
			add("The Docker Compose plugin is missing", "sudo apt install -y docker-compose-plugin")
		}
		if v["rsync"] == "" {
			add("rsync isn't installed", "sudo apt install -y rsync")
		}
		t.Ready = len(t.Problems) == 0
		e.update(func(s *State) {
			if t.Ready && s.Task != "storage" && s.Scan.Arch != t.Arch {
				t.Ready = false
				t.Problems = append(t.Problems, Issue{Level: "block", Title: fmt.Sprintf("The new server has a different kind of processor (%s, not %s)", t.Arch, s.Scan.Arch), Fix: "stackmove copies your exact app versions, so both servers need the same kind."})
			}
			s.Target, s.Checks = t, nil
			s.Copied = time.Time{}
			if t.Ready && s.Task == "storage" {
				s.Phase = "send"
			} else if t.Ready {
				s.Phase = "choose"
			} else {
				s.Phase = "connect"
			}
		})
		return nil
	})
}

func (e *engine) hasScan() bool { e.mu.Lock(); defer e.mu.Unlock(); return e.s.Scan != nil }

func knownName(host string, port int) string {
	if port == 22 {
		return host
	}
	return fmt.Sprintf("[%s]:%d", host, port)
}

func connectError(host string, err error) error {
	t := err.Error()
	switch {
	case strings.Contains(t, "Permission denied"):
		return errors.New("The new server didn't accept the key. Run the command above on the new server, then connect again.")
	case strings.Contains(t, "timed out"), strings.Contains(t, "No route"), strings.Contains(t, "unreachable"):
		return fmt.Errorf("Nothing answered at %s. Check the address, and that the new server is on.", host)
	case strings.Contains(t, "refused"):
		return errors.New("The new server refused the connection. Install its SSH server with: sudo apt install -y openssh-server")
	case strings.Contains(t, "resolve"):
		return fmt.Errorf("Can't find a server called %s. Try its IP address.", host)
	case strings.Contains(t, "IDENTIFICATION HAS CHANGED"):
		return fmt.Errorf("The server at %s isn't the one you connected to before. If you reinstalled it, run this here and try again: sudo ssh-keygen -f /var/lib/stackmove/known_hosts -R %s", host, host)
	}
	return err
}

var destRe = regexp.MustCompile(`^/[A-Za-z0-9._ /@+-]+$`)

// Plan saves what to move and where, then checks the new server can take it.
func (e *engine) Plan(picked map[string]bool, m map[string]string, skip map[string]bool) error {
	if e.moved() {
		return errors.New("Your apps have already moved, so the plan can't be changed.")
	}
	st := e.copyState()
	if st.Scan == nil || st.Target == nil || !st.Target.Ready {
		return errors.New("Connect to the new server first.")
	}
	if st.Task != "move" && st.Task != "unpack" {
		return errors.New("That isn't needed here.")
	}
	clean := map[string]string{}
	for _, g := range st.Groups {
		d := strings.TrimSpace(m[g.Path])
		if d == "" || g.Kind == "volume" {
			continue
		}
		d = strings.TrimRight(filepath.Clean(d), "/")
		if !destRe.MatchString(d) || strings.HasPrefix(d, "//") {
			return fmt.Errorf("%q isn't a folder name stackmove can use. Start with / and use letters, numbers, spaces, dots and dashes.", m[g.Path])
		}
		if d != g.Path {
			if isSystem(d) || isBroad(d) {
				return fmt.Errorf("%s is a system folder. Pick a folder inside it instead.", d)
			}
			clean[g.Path] = d
		}
	}
	pick := map[string]bool{}
	n := 0
	for _, x := range st.Scan.Stacks {
		if picked[x.Name] {
			if !x.Movable {
				return fmt.Errorf("%s can't be moved yet. See what it needs on the first page.", x.Name)
			}
			pick[x.Name] = true
			n++
		}
	}
	if n == 0 {
		return errors.New("Pick at least one stack to move.")
	}
	sk := map[string]bool{}
	for _, g := range st.Groups {
		if skip[g.Path] && g.Kind != "volume" {
			sk[g.Path] = true
		}
	}
	// New places must not sit inside each other, or one copy would clean up the other.
	var dst []string
	src := map[string]string{}
	for _, p := range places(st.Scan, pick) {
		if p.Kind == "volume" {
			continue
		}
		d := mapPath(p.Path, clean)
		for _, o := range dst {
			if under(d, o) || under(o, d) {
				return fmt.Errorf("%s and %s would overlap on the new server. Give them separate folders.", src[o], p.Path)
			}
		}
		dst = append(dst, d)
		src[d] = p.Path
	}
	e.update(func(s *State) {
		s.Picked, s.Map, s.Skip, s.Checks = pick, clean, sk, nil
		s.Copied = time.Time{}
		s.Phase = "choose"
		for n := range s.Where {
			s.Where[n] = Where{State: "old"}
		}
	})
	if e.s.Demo {
		return e.demoPlan()
	}
	return e.start("check", []string{"Check the new server has room"}, func(ctx context.Context, j *jobCtl) error {
		j.next()
		st := e.copyState()
		iss, err := e.preflight(ctx, &st)
		if err != nil {
			return err
		}
		e.update(func(s *State) {
			s.Checks = iss
			if !blocked(iss) {
				s.Phase = "copy"
			}
		})
		return nil
	})
}

func blocked(l []Issue) bool {
	for _, i := range l {
		if i.Level == "block" {
			return true
		}
	}
	return false
}

// Goto lets the person step back and change an answer.
func (e *engine) Goto(p string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.s.Job != nil && e.s.Job.Running {
		return errBusy
	}
	if e.s.Record != nil {
		return errors.New("Your apps have already moved. Roll back first if you want to change the plan.")
	}
	ok := map[string]bool{"look": true, "connect": e.s.Scan != nil, "send": e.s.Task == "storage" && e.s.Target != nil && e.s.Target.Ready, "choose": e.s.Target != nil && e.s.Target.Ready,
		"copy": e.s.Checks != nil && !blocked(e.s.Checks), "switch": !e.s.Copied.IsZero()}
	if !ok[p] {
		return errors.New("Finish the earlier steps first.")
	}
	e.s.Phase = p
	if p == "send" {
		e.s.Sent = nil
	}
	if j := e.s.Job; j != nil && j.Error != "" {
		e.s.Job = nil
	}
	return nil
}

func (e *engine) Cancel() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel != nil {
		e.cancel()
	}
}

// Finish removes the move's key from the new server and closes the move.
func (e *engine) Finish() error {
	st := e.copyState()
	if st.Phase != "done" {
		return errors.New("This isn't finished yet.")
	}
	if st.Job != nil && st.Job.Running {
		return errBusy
	}
	if !st.Demo && st.Task != "unpack" {
		id, _ := os.ReadFile(filepath.Join(e.dir, "id"))
		ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		r := e.remote(&st)
		if _, err := r.run(ctx, "sed -i '/ stackmove-"+string(id)+"$/d' /root/.ssh/authorized_keys"); err != nil {
			return connectError(st.Target.Host, err)
		}
		r.close()
	}
	if st.Task == "unpack" && !st.Demo {
		os.RemoveAll(filepath.Join(e.dir, "unnamed")) // already in place in the apps
	}
	e.update(func(s *State) { s.Closed = true })
	return e.save()
}

// Home goes back to the first page, keeping database backups.
func (e *engine) Home() error {
	e.mu.Lock()
	if e.s.Job != nil && e.s.Job.Running {
		e.mu.Unlock()
		return errBusy
	}
	if err := e.s.unfinished(); err != nil {
		e.mu.Unlock()
		return err
	}
	e.s = State{Version: e.s.Version, Demo: e.s.Demo, Setup: e.s.Setup}
	e.reset()
	e.mu.Unlock()
	return e.save()
}

// unfinished says why the current task can't be dropped yet.
func (s *State) unfinished() error {
	switch {
	case s.Record != nil && !s.Closed && s.Task == "unpack":
		return errors.New("Finish unpacking first, or remove the apps again.")
	case s.Record != nil && !s.Closed:
		return errors.New("Finish this move or roll it back first.")
	case len(s.Paused) > 0:
		return errors.New("Some apps are off. Start them again first.")
	case s.Shift != nil && s.Shift.Stage != "done":
		return errors.New("Finish moving " + s.Shift.Path + " first.")
	}
	return nil
}

// Recover puts apps back on if stackmove was closed while they were paused.
func (e *engine) Recover() {
	st := e.copyState()
	if st.Shift != nil && st.Shift.Stage != "done" {
		e.Unshift()
	} else if len(st.Paused) > 0 && (st.Pack == nil || !st.Pack.Off) {
		e.Resume()
	}
}

// Begin picks a task on the first page.
func (e *engine) Begin(task string) error {
	if task != "move" && task != "pack" && task != "unpack" && task != "storage" && task != "declutter" {
		return errors.New("Pick something to do first.")
	}
	if err := e.Home(); err != nil {
		return err
	}
	e.update(func(s *State) { s.Task = task })
	if task == "unpack" {
		return e.save()
	}
	return e.Scan()
}
