package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const remoteDir = "/var/lib/stackmove"

func (s *State) picked() []Stack {
	var out []Stack
	for _, x := range s.Scan.Stacks {
		if s.Picked[x.Name] {
			out = append(out, x)
		}
	}
	return startOrder(out)
}

func (s *State) toCopy() []Place {
	var out []Place
	size := map[string]int64{}
	for _, p := range s.Scan.Places {
		size[p.Path] = p.Size
	}
	for _, p := range places(s.Scan, s.Picked) {
		if p.Kind != "volume" && skipped(p.Path, s.Skip) {
			continue
		}
		if n, ok := size[p.Path]; ok {
			p.Size = n
		}
		out = append(out, p)
	}
	return out
}

// preflight compares the plan with the new server. It only reads.
func (e *engine) preflight(ctx context.Context, st *State) ([]Issue, error) {
	r := e.remote(st)
	iss, err := e.checkRoom(ctx, st, r, st.toCopy())
	if err != nil {
		return nil, err
	}
	more, err := e.checkApps(ctx, st, r)
	return append(iss, more...), err
}

// ownList names the file on the new server that lists what stackmove put there.
func (s *State) ownList() string {
	if s.Opened != nil {
		return remoteDir + "/units-" + s.Opened.ID
	}
	return remoteDir + "/units"
}

func (e *engine) checkRoom(ctx context.Context, st *State, r remote, units []Place) ([]Issue, error) {
	iss := []Issue{}
	add := func(level, stack, title, fix string) {
		iss = append(iss, Issue{Level: level, Stack: stack, Title: title, Fix: fix})
	}
	// For each new folder: the disk it lands on, free space, and whether it already holds something.
	var sh strings.Builder
	sh.WriteString(`own=` + st.ownList() + `
probe() { p="$1"; while [ ! -e "$p" ]; do p=$(dirname "$p"); done
set -- "$1" "$(df -PB1 "$p" | awk 'NR==2{print $4}')" "$(stat -c %d "$p")" "$(stat -c %d /)"
s=empty; if [ -e "$1" ]; then if [ -d "$1" ]; then [ -n "$(ls -A "$1")" ] && s=full; else s=full; fi; fi
grep -qxF -- "$1" "$own" 2>/dev/null && s=ours; printf '%s|%s|%s|%s\n' "$2" "$3" "$4" "$s"; }
vol() { if m=$(docker volume inspect -f '{{.Mountpoint}}' "$1" 2>/dev/null); then s=empty; [ -n "$(ls -A "$m")" ] && s=full
grep -qxF -- "volume:$1" "$own" 2>/dev/null && s=ours; else m=$(docker info -f '{{.DockerRootDir}}')/volumes; s=new; fi
while [ ! -e "$m" ]; do m=$(dirname "$m"); done
printf '%s|%s|%s|%s\n' "$(df -PB1 "$m" | awk 'NR==2{print $4}')" "$(stat -c %d "$m")" "$(stat -c %d /)" "$s"; }
`)
	for _, u := range units {
		if u.Kind == "volume" {
			sh.WriteString("vol " + q(u.Path) + "\n")
		} else {
			sh.WriteString("probe " + q(mapPath(u.Path, st.Map)) + "\n")
		}
	}
	out, err := r.run(ctx, sh.String())
	if err != nil {
		return nil, connectError(st.Target.Host, err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(units) > 0 && len(lines) != len(units) {
		return nil, errors.New("The new server gave an answer stackmove didn't understand. Try again.")
	}
	need, free, on := map[string]int64{}, map[string]int64{}, map[string]string{}
	rootDev, _ := local(ctx, "stat", "-c", "%d", "/")
	for i, u := range units {
		f := strings.Split(lines[i], "|")
		if len(f) != 4 {
			return nil, errors.New("The new server gave an answer stackmove didn't understand. Try again.")
		}
		dst := mapPath(u.Path, st.Map)
		fr, _ := strconv.ParseInt(f[0], 10, 64)
		free[f[1]] = fr
		if f[3] != "ours" && u.Size > 0 {
			need[f[1]] += u.Size
		}
		on[f[1]] = path.Dir(dst)
		if u.Kind == "volume" {
			on[f[1]] = "Docker's folder"
		}
		if f[3] == "full" {
			what := dst
			if u.Kind == "volume" {
				what = "Docker volume " + u.Path
			}
			add("block", "", what+" already has files in it on the new server", "stackmove won't overwrite them. Empty it, or choose a different folder.")
		}
		if u.Kind != "volume" && f[1] == f[2] && !r.here() {
			if d, err := local(ctx, "stat", "-c", "%d", u.Path); err == nil && strings.TrimSpace(d) != strings.TrimSpace(rootDev) && u.Size > 1<<30 {
				add("warn", "", dst+" will be on the new server's main drive", "Here it's on a separate drive. If the new server has one for it, mount that drive before you copy.")
			}
		}
	}
	for dev, n := range need {
		if n > free[dev] {
			add("block", "", fmt.Sprintf("Not enough space for %s: it needs %s and has %s free", on[dev], human(n), human(free[dev])), "Free up space, or choose a folder on a bigger drive.")
		}
	}

	return iss, nil
}

func (e *engine) checkApps(ctx context.Context, st *State, r remote) ([]Issue, error) {
	iss := []Issue{}
	add := func(level, stack, title, fix string) {
		iss = append(iss, Issue{Level: level, Stack: stack, Title: title, Fix: fix})
	}
	// Ports, devices and container names.
	var ports, devs, names []string
	who := map[string]string{}
	gpu := ""
	for _, s := range st.picked() {
		for _, c := range s.Containers {
			names = append(names, c.Name)
			who["n"+c.Name] = s.Name
			if !c.Running {
				continue
			}
			for _, p := range c.Ports {
				ports = append(ports, p)
				who["p"+p] = s.Name
			}
			for _, d := range c.Devices {
				devs = append(devs, d)
				who["d"+d] = s.Name
			}
			if c.GPU {
				gpu = s.Name
			}
		}
	}
	out, err := r.run(ctx, `for d in `+qAll(devs)+`; do [ -e "$d" ] || echo "d$d"; done
docker ps -a --format 'n{{.Names}} {{.Label "com.docker.compose.project"}}'
if command -v ss >/dev/null; then ss -Hltn | awk '{n=split($4,a,":"); print "p" a[n] "/tcp"}'; ss -Hlun | awk '{n=split($4,a,":"); print "p" a[n] "/udp"}'; fi
docker info -f 'r{{json .Runtimes}}'`)
	if err != nil {
		return nil, connectError(st.Target.Host, err)
	}
	used := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		if l == "" {
			continue
		}
		k := strings.Fields(l)
		switch l[0] {
		case 'd':
			add("block", who[l], l[1:]+" doesn't exist on the new server", who[l]+" uses this device. Add the hardware, or leave this stack out and move it later.")
		case 'n':
			if s := who[k[0]]; s != "" && (len(k) < 2 || k[1] != s) {
				add("block", s, "The new server already has a container called "+k[0][1:], "Remove or rename it on the new server.")
			}
		case 'p':
			used[l[1:]] = true
		case 'r':
			if gpu != "" && !strings.Contains(l, "nvidia") {
				add("block", gpu, "The new server isn't set up to share its graphics card with Docker", "Install the NVIDIA Container Toolkit there, or leave this stack out and move it later.")
			}
		}
	}
	for _, p := range ports {
		if used[p] {
			used[p] = false
			add("block", who["p"+p], "Port "+strings.TrimSuffix(p, "/tcp")+" is already in use on the new server", who["p"+p]+" needs it. Stop whatever is using it there.")
		}
	}

	// Folders marked as already there must really be there.
	for _, s := range st.picked() {
		for _, b := range s.Binds {
			if skipped(b, st.Skip) && !isBroad(b) {
				d := mapPath(b, st.Map)
				if _, err := r.run(ctx, "[ -e "+q(d)+" ]"); err != nil {
					add("warn", s.Name, d+" isn't on the new server yet", "You marked it as already there. Connect or mount it before you switch over.")
				}
			}
		}
	}
	for _, s := range st.picked() {
		for _, n := range s.After {
			if !st.Picked[n] {
				add("note", s.Name, "It shares a network with "+n+", which stays behind", "They won't be able to reach each other after the move.")
			}
		}
	}
	return iss, nil
}

func human(n int64) string {
	f, u := float64(n), 0
	for f >= 1000 && u < 5 {
		f /= 1000
		u++
	}
	if u < 2 || f >= 100 {
		return fmt.Sprintf("%.0f %s", f, []string{"B", "KB", "MB", "GB", "TB", "PB"}[u])
	}
	return fmt.Sprintf("%.1f %s", f, []string{"B", "KB", "MB", "GB", "TB", "PB"}[u])
}

// Copy sends images and data while everything keeps running. Safe to repeat.
func (e *engine) Copy() error {
	if e.moved() {
		return errors.New("Your apps have already moved.")
	}
	if p := e.phase(); p != "copy" && p != "switch" {
		return errors.New("Finish the earlier steps first.")
	}
	if e.s.Demo {
		return e.demoCopy()
	}
	return e.start("copy", []string{"Check the new server", "Get your exact app versions", "Copy your data"}, func(ctx context.Context, j *jobCtl) error {
		st := e.copyState()
		r := e.remote(&st)
		j.next()
		if err := e.recheck(ctx, &st); err != nil {
			return err
		}
		j.next()
		if err := e.images(ctx, &st, r, j); err != nil {
			return err
		}
		j.next()
		if err := e.copyAll(ctx, &st, r, j, st.toCopy(), false); err != nil {
			return err
		}
		e.update(func(s *State) { s.Copied, s.Phase = time.Now(), "switch" })
		return nil
	})
}

func (e *engine) recheck(ctx context.Context, st *State) error {
	iss, err := e.preflight(ctx, st)
	if err != nil {
		return err
	}
	e.update(func(s *State) { s.Checks = iss })
	for _, i := range iss {
		if i.Level == "block" {
			return errors.New(i.Title + ". " + i.Fix)
		}
	}
	return nil
}

// images puts the exact image each container runs today on the new server
// under the same name, so nothing upgrades during the move.
func (e *engine) images(ctx context.Context, st *State, r remote, j *jobCtl) error {
	type img struct{ name, id string }
	var list []img
	seen := map[img]bool{}
	for _, s := range st.picked() {
		for _, c := range s.Containers {
			if i := (img{c.Image, c.ImageID}); !seen[i] {
				seen[i] = true
				list = append(list, i)
			}
		}
	}
	for n, i := range list {
		j.now("%s", i.name)
		j.detail("%d of %d", n+1, len(list))
		j.set(func(b *Job) { b.Pct = float64(n) * 100 / float64(len(list)) })
		name, pinned := splitImage(i.name)
		if d := digestOf(ctx, i.name, i.id); d != "" {
			if _, err := r.run(ctx, pullExact(d, i.name)); err == nil {
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		// Built here, private, or gone from the registry: send it directly.
		if out, err := r.run(ctx, "docker image inspect -f '{{.Id}}' "+q(i.name)); err == nil && strings.TrimSpace(out) == i.id {
			continue
		}
		j.now("%s, sent directly", i.name)
		if err := sendImage(ctx, r, i.name, i.id, name, pinned); err != nil {
			return fmt.Errorf("Couldn't send the app version %s: %w", i.name, err)
		}
	}
	return nil
}

func splitImage(ref string) (name string, pinned bool) {
	return strings.SplitN(ref, "@", 2)[0], strings.Contains(ref, "@")
}

// digestOf finds where exactly this image can be downloaded, if anywhere.
func digestOf(ctx context.Context, ref, id string) string {
	out, _ := local(ctx, "docker", "image", "inspect", id, "--format", "{{json .RepoDigests}}")
	var digests []string
	json.Unmarshal([]byte(out), &digests)
	repo, _ := splitImage(ref)
	if c := strings.LastIndex(repo, ":"); c > strings.LastIndex(repo, "/") {
		repo = repo[:c]
	}
	for _, d := range digests {
		if short(strings.SplitN(d, "@", 2)[0]) == short(repo) {
			return d
		}
	}
	return ""
}

func pullExact(digest, ref string) string {
	sh := "docker image inspect " + q(digest) + " >/dev/null 2>&1 || docker pull -q " + q(digest)
	if name, pinned := splitImage(ref); !pinned {
		sh = "{ " + sh + "; } && docker tag " + q(digest) + " " + q(name)
	}
	return sh
}

func short(repo string) string {
	return strings.TrimPrefix(strings.TrimPrefix(repo, "docker.io/"), "library/")
}

func sendImage(ctx context.Context, r remote, ref, id, name string, pinned bool) error {
	arg := id
	if out, err := local(ctx, "docker", "image", "inspect", "-f", "{{.Id}}", ref); err == nil && strings.TrimSpace(out) == id && !pinned {
		arg = ref
	}
	save := command(ctx, "docker", "save", arg)
	pr, pw := io.Pipe()
	var serr bytes.Buffer
	save.Stdout, save.Stderr = pw, &serr
	if err := save.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		err := save.Wait()
		pw.CloseWithError(err)
		done <- err
	}()
	out, err := r.send(ctx, "docker load", pr)
	pr.Close()
	if e := <-done; e != nil && serr.Len() > 0 {
		return wrap(ctx, "docker save", e, serr.String())
	}
	if err != nil {
		return err
	}
	if arg == id && !pinned {
		if _, x, ok := strings.Cut(out, "Loaded image ID: "); ok {
			id = strings.TrimSpace(strings.SplitN(x, "\n", 2)[0])
		}
		_, err = r.run(ctx, "docker tag "+q(id)+" "+q(name))
	}
	return err
}

func (s *State) own(line string) string {
	f := s.ownList()
	return "grep -qxF -- " + q(line) + " " + f + " 2>/dev/null || printf '%s\\n' " + q(line) + " >> " + f
}

func createVolume(v Volume) string {
	sh := "docker volume create"
	for k, x := range v.Labels {
		sh += " --label " + q(k+"="+x)
	}
	return sh + " " + q(v.Name) + " >/dev/null"
}

// copyAll copies each folder and volume. The final pass runs with the apps
// stopped, removes files that are gone here, and must finish without errors.
func (e *engine) copyAll(ctx context.Context, st *State, r remote, j *jobCtl, units []Place, final bool) error {
	left := map[string]int{}
	var total, done int64
	for _, u := range units {
		total += max(u.Size, 1<<20)
		for _, s := range u.Stacks {
			left[s]++
		}
	}
	for _, s := range st.picked() {
		state := "copying"
		if final {
			state = "moving"
		}
		if left[s.Name] > 0 {
			j.where(s.Name, state, "")
		} else if !final {
			j.where(s.Name, "copied", "")
		}
	}
	// Note what we own before writing, so a repeat knows these folders are ours.
	if _, err := r.run(ctx, "mkdir -p -m 700 "+remoteDir); err != nil {
		return err
	}
	for n, u := range units {
		src, dst := sourceOf(st.Scan, u), mapPath(u.Path, st.Map)
		label := u.Path
		if u.Kind == "volume" {
			if _, err := r.run(ctx, st.own("volume:"+u.Path)+"; "+createVolume(st.Scan.Volumes[u.Path])); err != nil {
				return err
			}
			m, err := r.run(ctx, "docker volume inspect -f '{{.Mountpoint}}' "+q(u.Path))
			if err != nil {
				return err
			}
			dst, label = strings.TrimSpace(m), "Docker volume "+u.Path
		} else if _, err := r.run(ctx, st.own(dst)+"; "+parents(src, dst)); err != nil {
			return err
		}
		if !exists(src) {
			if final || u.Kind != "volume" {
				return fmt.Errorf("%s is missing on this server. Is its drive connected?", src)
			}
		}
		if u.Kind != "file" {
			src, dst = src+"/", dst+"/"
		}
		j.detail("%d of %d", n+1, len(units))
		j.now("%s", label)
		tick := func(pct float64, rate string) {
			j.set(func(b *Job) {
				b.Pct = (float64(done) + float64(max(u.Size, 1<<20))*pct/100) * 100 / float64(total)
				b.Rate = rate
			})
		}
		var extra []string
		if final && u.Kind != "file" {
			extra = []string{"--delete"}
		}
		_, err := r.rsync(ctx, src, dst, extra, tick)
		var re *runError
		if errors.As(err, &re) && !final && (re.code == 24 || re.code == 23) {
			err = nil // files changed under us; the final pass picks them up
		}
		if err != nil {
			return fmt.Errorf("Copying %s stopped: %w", label, err)
		}
		done += max(u.Size, 1<<20)
		tick(0, "")
		for _, s := range u.Stacks {
			if left[s]--; left[s] == 0 && !final {
				j.where(s, "copied", "")
			}
		}
	}
	return nil
}

// parents creates missing parent folders with the same owner and mode as here.
func parents(src, dst string) string {
	var sh []string
	for d := path.Dir(dst); d != "/"; d = path.Dir(d) {
		mk := "[ -d " + q(d) + " ] || mkdir " + q(d)
		if s := path.Dir(src); path.Base(s) == path.Base(d) {
			mk = "[ -d " + q(d) + " ] || { mkdir " + q(d) + owner(s, d) + "; }"
		}
		src = path.Dir(src)
		sh = append([]string{mk}, sh...)
	}
	if len(sh) == 0 {
		return "true"
	}
	return strings.Join(sh, " && ")
}

func owner(s, d string) string {
	out, err := local(context.Background(), "stat", "-c", "%u:%g %a", s)
	f := strings.Fields(out)
	if err != nil || len(f) != 2 {
		return ""
	}
	return " && chown " + f[0] + " " + q(d) + " && chmod " + f[1] + " " + q(d)
}

// Switch is the only step that stops anything on the old server.
func (e *engine) Switch() error {
	st := e.copyState()
	if st.Phase != "switch" || st.Copied.IsZero() {
		return errors.New("Copy your data first.")
	}
	if st.Record != nil && len(st.Record.Started) > 0 {
		return errors.New("Your apps already started on the new server. Roll back before you try the whole switch again.")
	}
	if st.Demo {
		return e.demoSwitch()
	}
	return e.start("switch", []string{"Check both servers", "Back up your databases", "Stop your apps here", "Copy the last changes", "Compare both servers", "Update folder names", "Start your apps on the new server"}, func(ctx context.Context, j *jobCtl) error {
		st := e.copyState()
		r := e.remote(&st)
		stacks := st.picked()
		j.next()
		if err := e.recheck(ctx, &st); err != nil {
			return err
		}
		if err := e.images(ctx, &st, r, j); err != nil {
			return err
		}
		if err := e.skippedThere(ctx, &st, r); err != nil {
			return err
		}
		j.detail("")
		j.next()
		e.dump(ctx, stacks, j)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		j.next()
		if err := e.stopOld(ctx, &st, stacks, j); err != nil {
			return err
		}
		j.next()
		if err := e.copyAll(ctx, &st, r, j, st.toCopy(), true); err != nil {
			return err
		}
		j.next()
		if err := e.compare(ctx, &st, r, j, st.toCopy()); err != nil {
			return err
		}
		j.next()
		if err := e.rename(ctx, &st, r, stacks); err != nil {
			return err
		}
		j.next()
		if err := e.networks(ctx, &st, r, stacks); err != nil {
			return err
		}
		e.update(func(s *State) { s.Phase = "done" })
		return e.startEach(ctx, &st, r, stacks, j)
	})
}

// startEach starts stacks in order. One that fails doesn't hold up the rest.
func (e *engine) startEach(ctx context.Context, st *State, r remote, stacks []Stack, j *jobCtl) error {
	for i, s := range stacks {
		j.now("%s", s.Name)
		j.detail("%d of %d", i+1, len(stacks))
		j.set(func(b *Job) { b.Pct = float64(i) * 100 / float64(len(stacks)) })
		if err := e.startNew(ctx, st, r, s); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			j.where(s.Name, "failed", err.Error())
			j.note("%s didn't start", s.Name)
			continue
		}
		j.where(s.Name, "new", "")
	}
	return nil
}

func (e *engine) skippedThere(ctx context.Context, st *State, r remote) error {
	for _, s := range st.picked() {
		for _, b := range s.Binds {
			if d := mapPath(b, st.Map); skipped(b, st.Skip) && !isBroad(b) {
				if _, err := r.run(ctx, "[ -e "+q(d)+" ]"); err != nil {
					return fmt.Errorf("%s isn't on the new server. Connect or mount it there, then try again. Nothing was stopped.", d)
				}
			}
		}
	}
	return nil
}

var dumps = map[string]string{
	"postgres": `exec pg_dumpall -U "${POSTGRES_USER:-postgres}"`,
	"mysql": `MYSQL_PWD="${MARIADB_ROOT_PASSWORD:-$MYSQL_ROOT_PASSWORD}"; for f in "$MARIADB_ROOT_PASSWORD_FILE" "$MYSQL_ROOT_PASSWORD_FILE"; do [ -n "$f" ] && MYSQL_PWD=$(cat "$f"); done; export MYSQL_PWD
if command -v mariadb-dump >/dev/null; then exec mariadb-dump -uroot --all-databases --single-transaction; fi; exec mysqldump -uroot --all-databases --single-transaction`,
	"mongo": `if [ -n "$MONGO_INITDB_ROOT_USERNAME" ]; then exec mongodump --archive --username "$MONGO_INITDB_ROOT_USERNAME" --password "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin; fi; exec mongodump --archive`,
}

// dump saves a second copy of each database. The files themselves are also
// copied with the database stopped, so a failed dump is a note, not a stop.
func (e *engine) dump(ctx context.Context, stacks []Stack, j *jobCtl) {
	dir := filepath.Join(e.dir, "backups", time.Now().Format("2006-01-02-150405"))
	n := 0
	for _, s := range stacks {
		for _, c := range s.Containers {
			if c.DB == "" || ctx.Err() != nil {
				continue
			}
			if out, _ := local(ctx, "docker", "inspect", "-f", "{{.State.Running}}", c.ID); strings.TrimSpace(out) != "true" {
				continue
			}
			j.now("%s", c.Name)
			if err := dumpOne(ctx, c, dir); err != nil {
				j.note("Couldn't make an extra backup of %s. Its files are still copied. %s", c.Name, err)
				continue
			}
			n++
		}
	}
	if n > 0 {
		j.detail("%d saved in %s", n, dir)
		e.update(func(s *State) { s.Backups = dir })
	}
}

func dumpOne(ctx context.Context, c Container, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name := filepath.Join(dir, c.Name+"."+c.DB+".gz")
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	z := gzip.NewWriter(f)
	x := command(ctx, "docker", "exec", c.ID, "sh", "-c", dumps[c.DB])
	var serr bytes.Buffer
	x.Stdout, x.Stderr = z, &serr
	err = wrap(ctx, "The backup", x.Run(), serr.String())
	if e := z.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(name)
	}
	return err
}

func (e *engine) stopOld(ctx context.Context, st *State, stacks []Stack, j *jobCtl) error {
	rec := st.Record
	if rec == nil {
		rec = &Record{At: time.Now()}
		for _, s := range stacks {
			for _, c := range s.Containers {
				out, err := local(ctx, "docker", "inspect", "-f", "{{.State.Running}}", c.ID)
				if err != nil {
					return fmt.Errorf("%s has changed since the scan. Go back to the first page and scan again. Nothing was stopped.", s.Name)
				}
				if strings.TrimSpace(out) == "true" {
					rec.Stopped = append(rec.Stopped, Stopped{c.ID, c.Name, s.Name, c.Restart})
				}
			}
		}
		e.update(func(x *State) { x.Record = rec })
		if err := e.save(); err != nil {
			e.update(func(x *State) { x.Record = nil })
			return fmt.Errorf("Can't save what roll back would need, so nothing was stopped: %w", err)
		}
	}
	if err := stopAll(ctx, rec.Stopped, stacks, true); err != nil {
		return err
	}
	for _, s := range stacks {
		j.where(s.Name, "moving", "")
	}
	return nil
}

// stopAll stops apps together, then their databases, to keep the pause short.
// off also stops Docker from bringing them back after a reboot.
func stopAll(ctx context.Context, list []Stopped, stacks []Stack, off bool) error {
	db := map[string]bool{}
	for _, s := range stacks {
		for _, c := range s.Containers {
			db[c.ID] = c.DB != ""
		}
	}
	var apps, dbs []string
	for _, c := range list {
		if db[c.ID] {
			dbs = append(dbs, c.ID)
		} else {
			apps = append(apps, c.ID)
		}
	}
	for _, ids := range [][]string{apps, dbs} {
		if len(ids) == 0 {
			continue
		}
		if off {
			if _, err := local(ctx, "docker", append([]string{"update", "--restart=no"}, ids...)...); err != nil {
				return err
			}
		}
		if _, err := local(ctx, "docker", append([]string{"stop"}, ids...)...); err != nil {
			return err
		}
	}
	return nil
}

func (e *engine) compare(ctx context.Context, st *State, r remote, j *jobCtl, units []Place) error {
	for n, u := range units {
		j.now("%s", u.Path)
		j.set(func(b *Job) { b.Pct = float64(n) * 100 / float64(len(units)) })
		src, dst := sourceOf(st.Scan, u), mapPath(u.Path, st.Map)
		if u.Kind == "volume" {
			m, err := r.run(ctx, "docker volume inspect -f '{{.Mountpoint}}' "+q(u.Path))
			if err != nil {
				return err
			}
			dst = strings.TrimSpace(m)
		}
		extra := []string{"--dry-run", "--itemize-changes"}
		if u.Kind != "file" {
			src, dst = src+"/", dst+"/"
			extra = append(extra, "--delete")
		}
		out, err := r.rsync(ctx, src, dst, extra, nil)
		if err != nil {
			return err
		}
		if t := strings.TrimSpace(out); t != "" {
			return fmt.Errorf("%s doesn't match yet (%d differences, starting with %q). Something is still writing to it. Try again.", u.Path, strings.Count(t, "\n")+1, strings.SplitN(t, "\n", 2)[0])
		}
	}
	j.detail("Everything matches")
	return nil
}

// rename updates folder names inside compose and .env files on the new server.
func (e *engine) rename(ctx context.Context, st *State, r remote, stacks []Stack) error {
	if len(st.Map) == 0 {
		return nil
	}
	for _, s := range stacks {
		files := append(append([]string{}, s.Files...), s.EnvFiles...)
		here := func(p string) string { return p }
		if r.here() {
			here = func(p string) string { return mapPath(p, st.Map) }
		}
		ents, _ := os.ReadDir(here(s.Dir))
		for _, f := range ents {
			p := path.Join(s.Dir, f.Name())
			if f.Type().IsRegular() && !has(files, p) && (strings.HasSuffix(p, ".env") || strings.HasPrefix(f.Name(), ".env")) {
				files = append(files, p)
			}
		}
		for _, f := range files {
			b, err := os.ReadFile(here(f))
			if err != nil {
				return err
			}
			if t := rewrite(string(b), st.Map); t != string(b) && !skipped(f, st.Skip) {
				d := q(mapPath(f, st.Map))
				if _, err := r.send(ctx, "cp -p "+d+" "+d+".before-stackmove && cat > "+d, strings.NewReader(t)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// networks recreates shared networks that no moving stack makes for itself.
func (e *engine) networks(ctx context.Context, st *State, r remote, stacks []Stack) error {
	seen := map[string]bool{}
	for _, s := range stacks {
		for _, c := range s.Containers {
			for _, name := range c.Networks {
				n := st.Scan.Networks[name]
				if builtinNet(name) || seen[name] || (n.Owner != "" && st.Picked[n.Owner]) || strings.HasPrefix(name, "container:") {
					continue
				}
				seen[name] = true
				a := []string{"docker", "network", "create", "--driver", "bridge"}
				if n.Internal {
					a = append(a, "--internal")
				}
				if n.Static {
					for _, x := range n.Subnets {
						a = append(a, "--subnet", x)
					}
				}
				a = append(a, name)
				if _, err := r.run(ctx, "docker network inspect "+q(name)+" >/dev/null 2>&1 || "+qAll(a)); err != nil {
					return fmt.Errorf("Couldn't create the network %s: %w", name, err)
				}
			}
		}
	}
	return nil
}

func (e *engine) startNew(ctx context.Context, st *State, r remote, s Stack) error {
	dc := "docker " + qAll(s.composeArgs(st.Map)) + " "
	out, err := r.run(ctx, dc+"--profile '*' config --format json")
	if err != nil {
		return err
	}
	cfg, err := parseConfig(out)
	if err != nil {
		return err
	}
	// The files must lead to the copied data, or the app would start empty.
	got := map[string]string{}
	for _, m := range cfg.mounts() {
		got[m.Service+" "+m.Target] = m.Source
	}
	var check []string
	for _, m := range s.Config {
		want := m.Source
		if strings.HasPrefix(want, "/") {
			want = mapPath(want, st.Map)
			check = append(check, want)
		}
		if g := got[m.Service+" "+m.Target]; g != want {
			return fmt.Errorf("Its compose file on the new server says %q for %s, but the data is at %s. Correct that line in %s, then start it again.", g, m.Target, want, mapPath(s.Files[0], st.Map))
		}
	}
	if len(check) > 0 {
		out, err := r.run(ctx, "for p in "+qAll(check)+`; do [ -e "$p" ] || echo "$p"; done`)
		if err != nil {
			return err
		}
		if m := firstLine(out); m != "" {
			return fmt.Errorf("%s is missing on the new server, so the app would start empty. Add it, then start it again.", m)
		}
	}
	var all, run []string
	anon := false
	for _, c := range s.Containers {
		if !has(all, c.Service) {
			all = append(all, c.Service)
		}
		if c.Running && !has(run, c.Service) {
			run = append(run, c.Service)
		}
		anon = anon || len(c.Anon) > 0
	}
	e.update(func(x *State) {
		if x.Record != nil && !has(x.Record.Started, s.Name) {
			x.Record.Started = append(x.Record.Started, s.Name)
		}
	})
	if err := e.save(); err != nil {
		return err
	}
	if _, err := r.run(ctx, dc+"create --pull never --no-build "+qAll(all)); err != nil {
		return lastLine(err)
	}
	if anon {
		if err := e.unnamed(ctx, st, r, s); err != nil {
			return err
		}
	}
	if len(run) == 0 {
		return nil
	}
	if _, err := r.run(ctx, dc+"up -d --pull never --no-build "+qAll(run)); err != nil {
		return lastLine(err)
	}
	return e.settle(ctx, r, s)
}

// lastLine drops Compose's progress lines and keeps the reason.
func lastLine(err error) error {
	l := strings.Split(strings.TrimSpace(err.Error()), "\n")
	return errors.New(strings.TrimSpace(l[len(l)-1]))
}

// unnamed fills volumes that have no name, which Docker creates afresh for
// every new container.
func (e *engine) unnamed(ctx context.Context, st *State, r remote, s Stack) error {
	for _, c := range s.Containers {
		for _, a := range c.Anon {
			src := st.Scan.Volumes[a.Name].Source
			if src == "" || !exists(src) {
				continue
			}
			id, err := r.run(ctx, "docker ps -aq --filter "+q("label="+lbl+"project="+s.Name)+" --filter "+q("label="+lbl+"service="+c.Service)+" | head -n1")
			if err != nil {
				return err
			}
			if id = strings.TrimSpace(id); id == "" {
				continue
			}
			m, err := r.run(ctx, "docker inspect -f "+q(`{{range .Mounts}}{{if eq .Destination "`+a.Target+`"}}{{.Source}}{{end}}{{end}}`)+" "+q(id))
			if err != nil {
				return err
			}
			if m = strings.TrimSpace(m); m == "" {
				return fmt.Errorf("%s keeps data in an unnamed volume at %s, and the new server has no place for it.", c.Name, a.Target)
			}
			if r.here() && m == src {
				continue
			}
			if _, err := r.rsync(ctx, src+"/", m+"/", []string{"--delete"}, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// settle waits until every app that was running is running and healthy.
func (e *engine) settle(ctx context.Context, r remote, s Stack) error {
	want := map[string]bool{}
	for _, c := range s.Containers {
		if c.Running {
			want[c.Service] = true
		}
	}
	deadline := time.Now().Add(3 * time.Minute)
	steady := 0
	for {
		out, err := r.run(ctx, "docker ps -aq --filter "+q("label="+lbl+"project="+s.Name)+` | xargs -r docker inspect -f '{{index .Config.Labels "com.docker.compose.service"}}|{{.State.Status}}|{{if .State.Health}}{{.State.Health.Status}}{{end}}|{{.RestartCount}}|{{.Name}}'`)
		if err != nil {
			return err
		}
		up, bad := map[string]bool{}, ""
		for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
			f := strings.Split(l, "|")
			if len(f) != 5 || !want[f[0]] {
				continue
			}
			switch {
			case f[1] == "running" && (f[2] == "" || f[2] == "healthy") && f[3] == "0":
				up[f[0]] = true
			case f[2] == "starting":
				bad = f[4][1:] + " is still starting"
			case f[1] == "running" && f[3] == "0":
				bad = f[4][1:] + " reports a problem"
			default:
				bad = f[4][1:] + " keeps stopping"
			}
		}
		if len(up) == len(want) {
			if steady++; steady >= 3 {
				return nil
			}
		} else {
			steady = 0
		}
		if time.Now().After(deadline) {
			if bad == "" {
				bad = "Not every part of it started"
			}
			return errors.New(bad + ". Check its logs: sudo docker compose -p " + s.Name + " logs --tail 50")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

// Retry starts one stack again on the new server.
func (e *engine) Retry(name string) error {
	st := e.copyState()
	if st.Phase != "done" || st.Closed {
		return errors.New("Nothing to start again yet.")
	}
	var s *Stack
	for _, x := range st.picked() {
		if x.Name == name {
			s = &x
		}
	}
	if s == nil || st.Where[name].State == "new" {
		return errors.New("That stack doesn't need starting again.")
	}
	if st.Demo {
		return e.demoRetry(name)
	}
	return e.start("retry", []string{"Start " + name + " again"}, func(ctx context.Context, j *jobCtl) error {
		j.next()
		j.where(name, "moving", "")
		if err := e.startNew(ctx, &st, e.remote(&st), *s); err != nil {
			j.where(name, "failed", err.Error())
			return fmt.Errorf("%s didn't start. %w", name, err)
		}
		j.where(name, "new", "")
		return nil
	})
}

// Rollback stops the new apps and starts the old ones exactly as they were.
// force skips the new server when it can't be reached.
func (e *engine) Rollback(force bool) error {
	st := e.copyState()
	if st.Record == nil {
		return errors.New("There's nothing to roll back.")
	}
	if st.Demo {
		return e.demoRollback()
	}
	if st.Task == "unpack" {
		return e.removeUnpacked()
	}
	return e.start("rollback", []string{"Stop your apps on the new server", "Start your apps here"}, func(ctx context.Context, j *jobCtl) error {
		return e.rollback(ctx, j, force)
	})
}

func (e *engine) rollback(ctx context.Context, j *jobCtl, force bool) error {
	st := e.copyState()
	j.next()
	if force {
		j.detail("Skipped")
	} else {
		r := e.remote(&st)
		if err := removeStacks(ctx, r, st.Record.Started); err != nil {
			return fmt.Errorf("Couldn't stop your apps there: %w", connectError(st.Target.Host, err))
		}
	}
	j.next()
	var failed []string
	for _, s := range st.picked() {
		var ids []string
		for _, c := range st.Record.Stopped {
			if c.Stack == s.Name {
				ids = append(ids, c.ID)
				if _, err := local(ctx, "docker", "update", "--restart="+c.Restart, c.ID); err != nil {
					failed = append(failed, c.Name)
				}
			}
		}
		if len(ids) == 0 {
			j.where(s.Name, "old", "")
			continue
		}
		j.now("%s", s.Name)
		var err error
		for try := 0; try < 3; try++ {
			if _, err = local(ctx, "docker", append([]string{"start"}, ids...)...); err == nil || ctx.Err() != nil {
				break
			}
			time.Sleep(2 * time.Second)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			failed = append(failed, s.Name)
			j.where(s.Name, "failed", err.Error())
			continue
		}
		j.where(s.Name, "old", "")
	}
	if len(failed) > 0 {
		return fmt.Errorf("These didn't start here: %s. Try rolling back again.", strings.Join(failed, ", "))
	}
	e.update(func(s *State) { s.Record, s.Phase = nil, "switch" })
	return nil
}

func removeStacks(ctx context.Context, r remote, names []string) error {
	sh := "ids="
	for _, n := range names {
		sh += `"$ids "$(docker ps -aq --filter ` + q("label="+lbl+"project="+n) + `)`
	}
	_, err := r.run(ctx, sh+`; [ -z "$(echo $ids)" ] || { docker update --restart=no $ids && docker stop $ids && docker rm $ids; } >/dev/null`)
	return err
}
