package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// The storage tool moves one folder or volume to another drive, or copies
// some of them to another server.

func disks() []Disk {
	b, _ := os.ReadFile("/proc/self/mounts")
	var out []Disk
	seen := map[uint64]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 4 {
			continue
		}
		m := strings.NewReplacer(`\040`, " ", `\011`, "\t").Replace(f[1])
		real := strings.HasPrefix(f[0], "/dev/") || f[2] == "zfs" || strings.HasPrefix(f[2], "nfs") || f[2] == "cifs" || f[2] == "smb3" || f[2] == "fuse.mergerfs"
		if !real || has(strings.Split(f[3], ","), "ro") || f[2] == "squashfs" || strings.HasPrefix(f[0], "/dev/loop") || m != "/" && isSystem(m) || strings.HasPrefix(m, "/snap") || strings.HasPrefix(m, "/etc/") {
			continue
		}
		var st syscall.Stat_t
		var fs syscall.Statfs_t
		if syscall.Stat(m, &st) != nil || syscall.Statfs(m, &fs) != nil || !st2dir(st) || seen[uint64(st.Dev)] {
			continue
		}
		seen[uint64(st.Dev)] = true
		out = append(out, Disk{m, int64(fs.Bavail) * int64(fs.Bsize), int64(fs.Blocks) * int64(fs.Bsize)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Mount < out[j].Mount })
	return out
}

func st2dir(s syscall.Stat_t) bool { return s.Mode&syscall.S_IFMT == syscall.S_IFDIR }

func diskOf(p string, l []Disk) string {
	_, dev := freeAt(p)
	for _, d := range l {
		if _, x := freeAt(d.Mount); x == dev {
			return d.Mount
		}
	}
	return "/"
}

// stores lists every folder and volume that could move, and why some can't.
func stores(sc *Scan, all []inspected) ([]Store, []Disk) {
	ds := disks()
	by := map[string]*Store{}
	loose := map[string]string{}
	for _, c := range all {
		for _, m := range c.Mounts {
			k := m.Source
			if m.Type == "volume" {
				k = m.Name
			}
			if n := strings.TrimPrefix(c.Name, "/"); has(sc.Loose, n) {
				loose[k] = n
			}
		}
	}
	for n := range sc.Volumes {
		if !hex64.MatchString(n) {
			by[n] = &Store{Path: n, Kind: "volume"}
		}
	}
	for _, s := range sc.Stacks {
		for _, v := range s.Volumes {
			if x := by[v]; x != nil && !has(x.Stacks, s.Name) {
				x.Stacks = append(x.Stacks, s.Name)
			}
		}
		for _, b := range s.Binds {
			if fi, err := os.Stat(b); err != nil || !fi.IsDir() || isBroad(b) {
				continue
			}
			if by[b] == nil {
				by[b] = &Store{Path: b, Kind: "folder"}
			}
		}
	}
	for _, x := range by {
		src := sourceOf(sc, Place{Path: x.Path, Kind: x.Kind})
		x.Size, x.Disk = -1, diskOf(src, ds)
		v := sc.Volumes[x.Path]
		if x.Kind == "volume" && v.Special {
			x.Why = "It uses network storage or a special driver."
		}
		for _, s := range sc.Stacks {
			uses := has(x.Stacks, s.Name)
			for _, b := range s.Binds {
				if x.Kind == "folder" && under(b, x.Path) && !uses {
					x.Stacks, uses = append(x.Stacks, s.Name), true
				}
			}
			if x.Kind == "folder" && s.Dir != "" && under(s.Dir, x.Path) {
				x.Why = "It holds compose files, so it has to stay where your tools expect it. Move the data folders inside it instead."
			}
			if uses && !s.Movable && x.Why == "" {
				x.Why = s.Name + " has something to fix first. The scan for moving to a new server explains it."
			}
		}
		for k, n := range loose {
			if x.Kind == "volume" && k == x.Path || x.Kind == "folder" && strings.HasPrefix(k, "/") && under(k, x.Path) {
				x.Why = n + " uses it and isn't part of a Compose stack."
			}
		}
		sort.Strings(x.Stacks)
	}
	out := []Store{}
	for _, x := range by {
		out = append(out, *x)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, ds
}

func (e *engine) measureStores(ctx context.Context, sc *Scan, j *jobCtl) error {
	for i, x := range sc.Stores {
		j.now("%s", x.Path)
		n := measure(ctx, sourceOf(sc, Place{Path: x.Path, Kind: x.Kind}))
		if ctx.Err() != nil {
			return ctx.Err()
		}
		e.update(func(s *State) {
			s.Scan.Stores[i].Size = n
			s.Job.Pct = float64(i+1) * 100 / float64(len(sc.Stores))
		})
	}
	e.update(func(s *State) {
		sort.SliceStable(s.Scan.Stores, func(i, j int) bool { return s.Scan.Stores[i].Size > s.Scan.Stores[j].Size })
	})
	return nil
}

func (s *State) stacksNamed(names []string) []Stack {
	var out []Stack
	for _, x := range s.Scan.Stacks {
		if has(names, x.Name) {
			out = append(out, x)
		}
	}
	return startOrder(out)
}

// Shift moves one folder or volume to a new place on this server.
func (e *engine) Shift(name, dest string) error {
	st := e.copyState()
	if st.Task != "storage" || st.Scan == nil {
		return errors.New("Scan this server first.")
	}
	if err := st.unfinished(); err != nil {
		return err
	}
	if st.Shift != nil {
		return errors.New("Decide what to do with the old copy of " + st.Shift.Path + " first.")
	}
	var x *Store
	for _, s := range st.Scan.Stores {
		if s.Path == name {
			x = &s
		}
	}
	if x == nil {
		return errors.New("Pick a folder or volume from the list.")
	}
	if x.Why != "" {
		return errors.New(x.Why)
	}
	dest = strings.TrimSpace(dest)
	if !destRe.MatchString(dest) {
		return errors.New("Enter the new folder. Start with / and use letters, numbers, spaces, dots and dashes.")
	}
	dest = filepath.Clean(dest)
	if isSystem(dest) || isBroad(dest) {
		return fmt.Errorf("%s is a system folder. Pick a folder inside it instead.", dest)
	}
	src := sourceOf(st.Scan, Place{Path: x.Path, Kind: x.Kind})
	if under(dest, src) || under(src, dest) {
		return errors.New("The new folder can't be inside the old one, or the other way round.")
	}
	if st.Demo {
		return e.demoShift(*x, dest)
	}
	if ents, err := os.ReadDir(dest); err == nil && len(ents) > 0 && !e.tried(dest) {
		return fmt.Errorf("%s already has files in it. Pick an empty or new folder.", dest)
	} else if err != nil && exists(dest) {
		return fmt.Errorf("%s isn't a folder.", dest)
	}
	return e.start("shift", []string{"Check there's room", "Copy it while your apps run", "Pause the apps that use it", "Copy the last changes", "Point your apps to it", "Start your apps"}, func(ctx context.Context, j *jobCtl) error {
		return e.shift(ctx, j, *x, src, dest)
	})
}

func (e *engine) shift(ctx context.Context, j *jobCtl, x Store, src, dest string) (err error) {
	st := e.copyState()
	stacks := st.stacksNamed(x.Stacks)
	here := remote{}
	j.next()
	if !exists(src) {
		return fmt.Errorf("%s is missing. Is its drive connected?", src)
	}
	free, _ := freeAt(dest)
	if n := measure(ctx, src); n > free {
		return fmt.Errorf("Not enough space: it needs %s and %s has %s free.", human(n), dest, human(free))
	}
	if f := fsType(parentOf(dest)); f == "msdos" || f == "exfat" || f == "ntfs" || f == "fuseblk" {
		return fmt.Errorf("The drive at %s uses a Windows format (%s), which can't keep file owners. Your apps need a Linux format such as ext4.", dest, f)
	}
	sh := &Shift{Path: x.Path, Kind: x.Kind, Dest: dest, Old: src, Size: x.Size, Stage: "copying", Stacks: x.Stacks}
	e.update(func(s *State) { s.Shift = sh })
	if _, err := here.run(ctx, parents(src, dest)+" && mkdir -p "+q(dest)); err != nil {
		e.update(func(s *State) { s.Shift = nil })
		return err
	}
	if err := e.setTried(dest, true); err != nil {
		return err
	}
	tick := func(p float64, rate string) { j.set(func(b *Job) { b.Pct, b.Rate = p, rate }) }
	// Until the apps are pointed at the copy, giving up only means starting
	// them again where they were.
	defer func() {
		if err == nil {
			return
		}
		cur := e.copyState()
		var e2 error
		if cur.Shift != nil && cur.Shift.Stage == "pointing" {
			e2 = e.unshift(j)
		} else {
			e2 = e.resume()
			e.update(func(s *State) { s.Shift = nil })
			e.save()
		}
		if e2 != nil {
			err = fmt.Errorf("%w\nPutting it back also ran into a problem: %w", err, e2)
		} else if errors.Is(err, context.Canceled) {
			err = errors.New("Stopped. Your apps are running as before, from the old place.")
		} else {
			err = fmt.Errorf("%w\nYour apps are running as before, from the old place.", err)
		}
	}()

	j.next()
	j.now("%s", x.Path)
	_, err = here.rsync(ctx, src+"/", dest+"/", nil, tick)
	var re *runError
	if errors.As(err, &re) && (re.code == 23 || re.code == 24) {
		err = nil
	}
	if err != nil {
		return err
	}
	j.next()
	if err = e.pause(ctx, stacks, false); err != nil {
		return err
	}
	j.next()
	if _, err = here.rsync(ctx, src+"/", dest+"/", []string{"--delete"}, tick); err != nil {
		return err
	}
	out, err := here.rsync(ctx, src+"/", dest+"/", []string{"--dry-run", "--itemize-changes", "--delete"}, nil)
	if err != nil {
		return err
	}
	if t := strings.TrimSpace(out); t != "" {
		return fmt.Errorf("Something other than your Compose apps is writing to %s, so the copy doesn't match.", x.Path)
	}
	j.next()
	if err = e.point(ctx, &st, stacks, sh); err != nil {
		return err
	}
	j.next()
	if err = e.restart(ctx, &st, stacks, j); err != nil {
		return err
	}
	e.setTried(dest, false)
	e.update(func(s *State) { s.Shift.Stage, s.Paused = "done", nil })
	return e.save()
}

func parentOf(p string) string {
	for !exists(p) {
		p = path.Dir(p)
	}
	return p
}

// point changes where the apps look. The stage is saved first, so an
// interruption at any moment can be undone.
func (e *engine) point(ctx context.Context, st *State, stacks []Stack, sh *Shift) error {
	if sh.Kind == "folder" {
		type edit struct{ file, text string }
		var edits []edit
		for _, s := range stacks {
			for _, f := range stackFiles(s) {
				b, err := os.ReadFile(f)
				if err != nil {
					return err
				}
				t := rewrite(string(b), map[string]string{sh.Path: sh.Dest})
				if path.Ext(f) == ".yml" || path.Ext(f) == ".yaml" {
					t = rewriteRelative(t, s.Dir, sh.Path, sh.Dest)
				}
				if t != string(b) {
					edits = append(edits, edit{f, t})
				}
			}
		}
		if len(edits) == 0 {
			return errors.New("Couldn't find where the compose file names this folder.")
		}
		var files []string
		for _, x := range edits {
			files = append(files, x.file)
			if _, err := local(ctx, "cp", "-p", "--", x.file, x.file+backupExt); err != nil {
				return err
			}
		}
		e.update(func(s *State) { s.Shift.Stage, s.Shift.Files = "pointing", files })
		if err := e.save(); err != nil {
			return err
		}
		for _, x := range edits {
			f, err := os.OpenFile(x.file, os.O_WRONLY|os.O_TRUNC, 0)
			if err != nil {
				return err
			}
			_, err = f.WriteString(x.text)
			if e2 := f.Close(); err == nil {
				err = e2
			}
			if err != nil {
				return err
			}
		}
		st.Map = map[string]string{sh.Path: sh.Dest}
		return nil
	}

	// A volume keeps its name. Docker is told its files live in the new folder.
	v := st.Scan.Volumes[sh.Path]
	if v.Device == "" {
		sh.Old = asideFor(v.Source, v.Name)
	}
	e.update(func(s *State) { s.Shift.Stage, s.Shift.Old = "pointing", sh.Old })
	if err := e.save(); err != nil {
		return err
	}
	if err := dropContainers(ctx, stacks, v.Name); err != nil {
		return err
	}
	if v.Device == "" {
		if err := os.MkdirAll(path.Dir(sh.Old), 0o700); err != nil {
			return err
		}
		if err := os.Rename(v.Source, sh.Old); err != nil {
			return err
		}
	}
	return redefine(ctx, v, sh.Dest)
}

const backupExt = ".before-stackmove"

func asideFor(source, name string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(source))), "stackmove-old", name)
}

// redefine recreates a volume under the same name and labels. An empty device
// means Docker's own folder.
func redefine(ctx context.Context, v Volume, device string) error {
	if _, err := local(ctx, "docker", "volume", "rm", v.Name); err != nil {
		return err
	}
	a := []string{"volume", "create"}
	for k, x := range v.Labels {
		a = append(a, "--label", k+"="+x)
	}
	if device != "" {
		a = append(a, "--opt", "type=none", "--opt", "o=bind", "--opt", "device="+device)
	}
	_, err := local(ctx, "docker", append(a, v.Name)...)
	return err
}

// dropContainers removes the stopped containers that use a volume, because
// Docker won't change a volume while they exist. Compose makes them again.
func dropContainers(ctx context.Context, stacks []Stack, volume string) error {
	out, err := local(ctx, "docker", "ps", "-aq", "--no-trunc", "--filter", "volume="+volume)
	if err != nil {
		return err
	}
	for _, id := range strings.Fields(out) {
		if _, err := local(ctx, "docker", "rm", id); err != nil {
			return err
		}
	}
	return nil
}

func stackFiles(s Stack) []string {
	files := append(append([]string{}, s.Files...), s.EnvFiles...)
	if f := path.Join(s.Dir, ".env"); exists(f) && !has(files, f) {
		files = append(files, f)
	}
	return files
}

// rewriteRelative handles volume lines such as ./data:/app/data.
func rewriteRelative(text, dir, from, to string) string {
	rel, err := filepath.Rel(dir, from)
	if err != nil || strings.HasPrefix(rel, "..") || rel == "." {
		return text
	}
	old := "./" + rel
	lines := strings.SplitAfter(text, "\n")
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		for at := 0; ; {
			k := strings.Index(l[at:], old)
			if k < 0 {
				break
			}
			k += at
			end := k + len(old)
			okStart := k == 0 || strings.ContainsRune(" \t\"'=", rune(l[k-1]))
			okEnd := end == len(l) || strings.ContainsRune(":/\"' \t\r\n", rune(l[end]))
			if okStart && okEnd {
				l = l[:k] + to + l[end:]
				at = k + len(to)
			} else {
				at = end
			}
		}
		lines[i] = l
	}
	return strings.Join(lines, "")
}

// restart brings the stacks up again, on the versions they were running.
func (e *engine) restart(ctx context.Context, st *State, stacks []Stack, j *jobCtl) error {
	on := map[string]bool{}
	for _, c := range e.copyState().Paused {
		on[c.ID] = true
	}
	for _, s := range stacks {
		j.now("%s", s.Name)
		for i := range s.Containers {
			s.Containers[i].Running = on[s.Containers[i].ID]
		}
		undo, err := pinImages(ctx, s)
		if err != nil {
			return err
		}
		err = e.startNew(ctx, st, remote{}, s)
		undo()
		if err != nil {
			return fmt.Errorf("%s didn't start from the new place. %w", s.Name, err)
		}
	}
	return nil
}

// pinImages points each tag at the version that was running, in case a newer
// one was downloaded since, and returns a way to put the tags back.
func pinImages(ctx context.Context, s Stack) (func(), error) {
	var back [][2]string
	undo := func() {
		for _, b := range back {
			local(context.Background(), "docker", "tag", b[0], b[1])
		}
	}
	for _, c := range s.Containers {
		n, pinned := splitImage(c.Image)
		if pinned || strings.HasPrefix(c.Image, "sha256:") {
			continue
		}
		o, err := local(ctx, "docker", "image", "inspect", "-f", "{{.Id}}", n)
		if now := strings.TrimSpace(o); err != nil || now != c.ImageID {
			if _, err := local(ctx, "docker", "tag", c.ImageID, n); err != nil {
				return undo, err
			}
			if now != "" {
				back = append(back, [2]string{now, n})
			}
		}
	}
	return undo, nil
}

// Unshift puts everything back after an interruption.
func (e *engine) Unshift() error {
	st := e.copyState()
	if st.Shift == nil || st.Shift.Stage == "done" {
		return errors.New("There's nothing to put back.")
	}
	return e.start("unshift", []string{"Put it back"}, func(ctx context.Context, j *jobCtl) error {
		j.next()
		if st.Shift.Stage != "pointing" {
			if err := e.resume(); err != nil {
				return err
			}
			e.update(func(s *State) { s.Shift = nil })
		} else if err := e.unshift(j); err != nil {
			return err
		}
		return e.rescan(ctx, j)
	})
}

func (e *engine) rescan(ctx context.Context, j *jobCtl) error {
	sc, err := doScan(ctx)
	if err != nil {
		return err
	}
	e.useScan(sc)
	return e.measureStores(ctx, sc, j)
}

func (e *engine) unshift(j *jobCtl) error {
	ctx := context.Background()
	st := e.copyState()
	sh := st.Shift
	stacks := st.stacksNamed(sh.Stacks)
	st.Map = nil
	for _, s := range stacks {
		var ids []string
		out, err := local(ctx, "docker", "ps", "-q", "--filter", "label="+lbl+"project="+s.Name)
		if err != nil {
			return err
		}
		if ids = strings.Fields(out); len(ids) > 0 {
			if _, err := local(ctx, "docker", append([]string{"stop"}, ids...)...); err != nil {
				return err
			}
		}
	}
	if sh.Kind == "folder" {
		for _, f := range sh.Files {
			b, err := os.ReadFile(f + backupExt)
			if err != nil {
				return err
			}
			if err := os.WriteFile(f, b, 0o600); err != nil { // keeps owner and mode
				return err
			}
		}
	} else {
		v := st.Scan.Volumes[sh.Path]
		if err := dropContainers(ctx, stacks, v.Name); err != nil {
			return err
		}
		// If the original was never moved aside, the volume is still the original:
		// redefining it would delete the data.
		if v.Device != "" || exists(sh.Old) {
			if _, err := local(ctx, "docker", "volume", "inspect", v.Name); err != nil {
				if _, err := local(ctx, "docker", "volume", "create", v.Name); err != nil {
					return err
				}
			}
			if err := redefine(ctx, v, v.Device); err != nil {
				return err
			}
		}
		if v.Device == "" && exists(sh.Old) {
			// The new empty folder makes way for the original. Remove only
			// works on an empty one, so real data can't be lost here.
			if err := os.Remove(v.Source); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err := os.Rename(sh.Old, v.Source); err != nil {
				return err
			}
		}
	}
	if err := e.restart(ctx, &st, stacks, j); err != nil {
		return err
	}
	e.update(func(s *State) { s.Shift, s.Paused = nil, nil })
	return e.save()
}

// tried reports whether a folder holds a copy left by a move that didn't
// finish. Trying again brings that copy up to date.
func (e *engine) tried(dest string) bool {
	b, _ := os.ReadFile(filepath.Join(e.dir, "tried"))
	return has(strings.Split(string(b), "\n"), dest)
}

func (e *engine) setTried(dest string, on bool) error {
	f := filepath.Join(e.dir, "tried")
	b, _ := os.ReadFile(f)
	var keep []string
	for _, l := range strings.Split(string(b), "\n") {
		if l != "" && l != dest {
			keep = append(keep, l)
		}
	}
	if on {
		keep = append(keep, dest)
	}
	return os.WriteFile(f, []byte(strings.Join(keep, "\n")), 0o600)
}

// Tidy closes a finished storage move, deleting the old copy if asked.
func (e *engine) Tidy(del bool) error {
	st := e.copyState()
	if st.Shift == nil || st.Shift.Stage != "done" {
		return errors.New("There's no old copy to look after.")
	}
	sh := *st.Shift
	if st.Demo {
		return e.demoTidy()
	}
	return e.start("tidy", []string{"Tidy up"}, func(ctx context.Context, j *jobCtl) error {
		j.next()
		if del {
			if err := e.dropOld(ctx, &st, sh, j); err != nil {
				return err
			}
		}
		e.update(func(s *State) { s.Shift = nil })
		return e.rescan(ctx, j)
	})
}

// dropOld deletes the old copy, after making sure nothing still uses it.
func (e *engine) dropOld(ctx context.Context, st *State, sh Shift, j *jobCtl) error {
	j.now("Deleting %s", sh.Old)
	if !filepath.IsAbs(sh.Old) || filepath.Clean(sh.Old) != sh.Old || isBroad(sh.Old) || depth(sh.Old) < 2 || under(sh.Dest, sh.Old) {
		return fmt.Errorf("stackmove won't delete %s. Remove it by hand if you're sure.", sh.Old)
	}
	if sh.Kind == "volume" && st.Scan.Volumes[sh.Path].Device == "" && sh.Old != asideFor(st.Scan.Volumes[sh.Path].Source, sh.Path) {
		return fmt.Errorf("stackmove won't delete %s. Remove it by hand if you're sure.", sh.Old)
	}
	if ents, err := os.ReadDir(sh.Dest); err != nil || len(ents) == 0 && sh.Size > 1<<20 {
		return fmt.Errorf("The new copy at %s can't be read, so the old one was kept.", sh.Dest)
	}
	now, err := doScan(ctx)
	if err != nil {
		return err
	}
	for _, s := range now.Stacks {
		for _, b := range s.Binds {
			if !isBroad(b) && under(b, sh.Old) {
				return fmt.Errorf("%s still uses %s, so it was kept.", s.Name, sh.Old)
			}
		}
	}
	b, _ := os.ReadFile("/proc/self/mounts")
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 1 {
			if m := strings.ReplaceAll(f[1], `\040`, " "); under(m, sh.Old) {
				return fmt.Errorf("A drive is mounted at %s, so the old copy was kept. Remove it by hand if you're sure.", m)
			}
		}
	}
	return os.RemoveAll(sh.Old)
}

// Send copies folders and volumes to another server, without the apps.
func (e *engine) Send(items []string) error {
	st := e.copyState()
	if st.Task != "storage" || st.Target == nil || !st.Target.Ready {
		return errors.New("Connect to the other server first.")
	}
	var units []Place
	var names, paths []string
	for _, x := range st.Scan.Stores {
		if has(items, x.Path) {
			if x.Kind == "volume" && st.Scan.Volumes[x.Path].Special {
				return fmt.Errorf("%s uses network storage or a special driver, so it can't be sent.", x.Path)
			}
			units = append(units, Place{Path: x.Path, Kind: x.Kind, Size: x.Size})
			for _, s := range x.Stacks {
				if !has(names, s) {
					names = append(names, s)
				}
			}
			if x.Kind == "folder" {
				paths = append(paths, x.Path)
			}
		}
	}
	if len(units) == 0 {
		return errors.New("Pick at least one folder or volume to send.")
	}
	if len(collapse(paths)) != len(paths) {
		return errors.New("One of those folders is inside another. Pick only the outer one.")
	}
	if st.Demo {
		return e.demoSendStores(items)
	}
	return e.start("send", []string{"Check the other server", "Copy while your apps run", "Pause the apps that use it", "Copy the last changes", "Compare both servers", "Start your apps again"}, func(ctx context.Context, j *jobCtl) (err error) {
		st := e.copyState()
		st.Map, st.Picked = nil, nil
		r := remote{st.Target.Host, st.Target.Port, e.dir}
		stacks := st.stacksNamed(names)
		j.next()
		iss, err := e.checkRoom(ctx, &st, r, units)
		if err != nil {
			return err
		}
		for _, i := range iss {
			if i.Level == "block" {
				return errors.New(i.Title + ". " + i.Fix)
			}
		}
		j.next()
		if err := e.copyAll(ctx, &st, r, j, units, false); err != nil {
			return err
		}
		defer func() {
			if e2 := e.resume(); err == nil {
				err = e2
			}
		}()
		j.next()
		if err := e.pause(ctx, stacks, false); err != nil {
			return err
		}
		j.next()
		if err := e.copyAll(ctx, &st, r, j, units, true); err != nil {
			return err
		}
		j.next()
		if err := e.compare(ctx, &st, r, j, units); err != nil {
			return err
		}
		j.next()
		// These now belong to the other server, so a later send never overwrites them.
		for _, u := range units {
			l := u.Path
			if u.Kind == "volume" {
				l = "volume:" + l
			}
			if _, err := r.run(ctx, "f="+st.ownList()+"; { grep -vxF -- "+q(l)+" $f || true; } > $f.new && mv $f.new $f"); err != nil {
				return err
			}
		}
		e.update(func(s *State) { s.Sent = &Sent{Items: items, Host: st.Target.Name} })
		return nil
	})
}
