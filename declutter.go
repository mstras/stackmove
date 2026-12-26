package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// Junk is something no container uses. Kinds: image, cache, volume, folder.
// Images can be downloaded again; volumes and folders can't.
type Junk struct {
	ID   string   `json:"id"`
	Kind string   `json:"kind"`
	Name string   `json:"name"`
	Refs []string `json:"refs,omitempty"`
	Note string   `json:"note,omitempty"`
	Size int64    `json:"size"`
}

type Cleared struct {
	Count int      `json:"count"`
	Freed int64    `json:"freed"`
	Kept  []string `json:"kept,omitempty"`
}

func fromHuman(s string) int64 {
	s = strings.TrimSpace(s)
	i := strings.IndexFunc(s, func(r rune) bool { return (r < '0' || r > '9') && r != '.' })
	if i <= 0 {
		return 0
	}
	n, _ := strconv.ParseFloat(s[:i], 64)
	m := map[string]float64{"B": 1, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12}[strings.ToUpper(strings.TrimSpace(s[i:]))]
	return int64(n * m)
}

// findJunk only reads. It counts stopped containers as users too.
func (e *engine) findJunk(ctx context.Context) ([]Junk, error) {
	out, err := local(ctx, "docker", "ps", "-aq", "--no-trunc")
	if err != nil {
		return nil, err
	}
	var all []inspected
	if ids := strings.Fields(out); len(ids) > 0 {
		o, err := local(ctx, "docker", append([]string{"inspect", "--type", "container"}, ids...)...)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(o), &all); err != nil {
			return nil, err
		}
	}
	usedImg, usedVol := map[string]bool{}, map[string]bool{}
	var usedDirs []string
	for _, c := range all {
		usedImg[c.Image] = true
		for _, m := range c.Mounts {
			if m.Type == "volume" {
				usedVol[m.Name] = true
			} else if m.Type == "bind" {
				usedDirs = append(usedDirs, path.Clean(m.Source))
			}
		}
	}

	o, err := local(ctx, "docker", "system", "df", "-v", "--format", "{{json .}}")
	if err != nil {
		return nil, err
	}
	var df struct {
		Images     []struct{ ID, Repository, Tag, UniqueSize, CreatedSince string }
		Volumes    []struct{ Name, Size string }
		BuildCache []struct{ Size, InUse string }
	}
	if err := json.Unmarshal([]byte(o), &df); err != nil {
		return nil, err
	}
	var res []Junk
	img := map[string]*Junk{}
	var order []string
	for _, i := range df.Images {
		if usedImg[i.ID] {
			continue
		}
		x := img[i.ID]
		if x == nil {
			x = &Junk{ID: i.ID, Kind: "image", Size: fromHuman(i.UniqueSize), Note: "Made " + i.CreatedSince}
			img[i.ID] = x
			order = append(order, i.ID)
		}
		if i.Repository != "<none>" && i.Tag != "<none>" {
			x.Refs = append(x.Refs, i.Repository+":"+i.Tag)
			x.Name = x.Refs[0]
		} else if x.Name == "" && i.Repository != "<none>" {
			x.Name = i.Repository + ", an old version"
		}
	}
	// The list shows one name for each image, so ask for all of them.
	if len(order) > 0 {
		o, _ := local(ctx, "docker", append([]string{"image", "inspect", "-f", "{{.Id}} {{json .RepoTags}}"}, order...)...)
		for _, l := range strings.Split(o, "\n") {
			id, tags, ok := strings.Cut(l, " ")
			var t []string
			if ok && img[id] != nil && json.Unmarshal([]byte(tags), &t) == nil && len(t) > 0 {
				img[id].Refs = t
			}
		}
	}
	for _, id := range order {
		if img[id].Name == "" {
			img[id].Name = "An old version with no name"
		}
		res = append(res, *img[id])
	}
	var cache int64
	for _, b := range df.BuildCache {
		if b.InUse != "true" {
			cache += fromHuman(b.Size)
		}
	}
	if cache > 0 {
		res = append(res, Junk{ID: "cache", Kind: "cache", Name: "Build cache", Note: "Leftovers from building images here", Size: cache})
	}

	vs := &Scan{Volumes: map[string]Volume{}}
	if err := scanVolumes(ctx, vs); err != nil {
		return nil, err
	}
	for _, v := range vs.Volumes {
		if v.Source != "" { // a moved volume's folder belongs to it, used or not
			usedDirs = append(usedDirs, path.Clean(v.Source))
		}
	}
	size := map[string]string{}
	for _, v := range df.Volumes {
		size[v.Name] = v.Size
	}
	for _, v := range vs.Volumes {
		if usedVol[v.Name] || v.Special {
			continue
		}
		x := Junk{ID: v.Name, Kind: "volume", Name: v.Name, Size: fromHuman(size[v.Name])}
		if p := v.Labels[lbl+"project"]; p != "" {
			x.Note = "Made for the stack " + p
		}
		if hex64.MatchString(v.Name) {
			x.Name = "Unnamed volume " + v.Name[:12]
		}
		if v.Device != "" {
			x.Note, x.Size = "Deleting it leaves its files in "+v.Device, 0
		}
		res = append(res, x)
	}

	dirs, err := e.leftovers(ctx, all, usedDirs)
	if err != nil {
		return nil, err
	}
	return append(res, dirs...), nil
}

// leftovers finds folders that sit among your stacks' folders but that no
// container uses, and old copies that stackmove kept.
func (e *engine) leftovers(ctx context.Context, all []inspected, used []string) ([]Junk, error) {
	sc, err := doScan(ctx)
	if err != nil {
		return nil, err
	}
	n := map[string]int{}
	for _, s := range sc.Stacks {
		if s.Dir != "" {
			used = append(used, s.Dir)
			n[path.Dir(s.Dir)]++
		}
		used = append(used, s.Files...)
		used = append(used, s.EnvFiles...)
	}
	var out []Junk
	add := func(p, note string) {
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() || isBroad(p) || depth(p) < 2 || len(mountsUnder(p)) > 0 {
			return
		}
		for _, u := range used {
			if under(u, p) {
				return // something in it is in use
			}
		}
		out = append(out, Junk{ID: p, Kind: "folder", Name: p, Note: note, Size: measure(ctx, p)})
	}
	for parent, c := range n {
		if c < 2 || isBroad(parent) || depth(parent) < 2 {
			continue
		}
		ents, _ := os.ReadDir(parent)
		for _, d := range ents {
			if !d.IsDir() || strings.HasPrefix(d.Name(), ".") || d.Name() == "lost+found" {
				continue
			}
			p := path.Join(parent, d.Name())
			note := "No container uses it"
			for _, f := range []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"} {
				if exists(path.Join(p, f)) {
					note = "It has a compose file, for a stack that isn't set up now"
				}
			}
			add(p, note)
		}
	}
	for _, v := range sc.Volumes {
		if v.Device != "" {
			add(filepath.Join(dockerRoot(ctx), "stackmove-old", v.Name), "Old copy from when you moved the volume "+v.Name)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, ctx.Err()
}

func dockerRoot(ctx context.Context) string {
	o, _ := local(ctx, "docker", "info", "-f", "{{.DockerRootDir}}")
	if r := strings.TrimSpace(o); filepath.IsAbs(r) {
		return r
	}
	return "/var/lib/docker"
}

func mountsUnder(p string) []string {
	b, _ := os.ReadFile("/proc/self/mounts")
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 1 {
			if m := strings.NewReplacer(`\040`, " ", `\011`, "\t").Replace(f[1]); under(m, p) {
				out = append(out, m)
			}
		}
	}
	return out
}

func sortJunk(l []Junk) {
	order := map[string]int{"folder": 0, "volume": 1, "image": 2, "cache": 3}
	sort.SliceStable(l, func(i, j int) bool {
		if order[l[i].Kind] != order[l[j].Kind] {
			return order[l[i].Kind] < order[l[j].Kind]
		}
		return l[i].Size > l[j].Size
	})
}

// FindJunk lists what isn't used. It changes nothing.
func (e *engine) FindJunk() error {
	return e.start("junk", []string{"Look for things you don't use"}, func(ctx context.Context, j *jobCtl) error {
		j.next()
		l, err := e.findJunk(ctx)
		if err != nil {
			return err
		}
		sortJunk(l)
		e.update(func(s *State) { s.Junk, s.Looked = l, true })
		return nil
	})
}

// Clear deletes the chosen items. Everything is checked again first, so
// something that came into use since the list was made is kept.
func (e *engine) Clear(ids []string) error {
	st := e.copyState()
	if st.Task != "declutter" || !st.Looked {
		return errors.New("Look for unused things first.")
	}
	want := map[string]Junk{}
	for _, x := range st.Junk {
		if has(ids, x.ID) {
			want[x.ID] = x
		}
	}
	if len(want) == 0 {
		return errors.New("Pick something to delete first.")
	}
	if st.Demo {
		return e.demoClear(ids)
	}
	return e.start("clear", []string{"Check nothing started using them", "Delete them", "Look again"}, func(ctx context.Context, j *jobCtl) error {
		j.next()
		now, err := e.findJunk(ctx)
		if err != nil {
			return err
		}
		sortJunk(now)
		var todo []Junk
		still := map[string]bool{}
		for _, x := range now {
			if _, ok := want[x.ID]; ok {
				todo = append(todo, x)
				still[x.ID] = true
			}
		}
		done := &Cleared{}
		for id, x := range want {
			if !still[id] {
				done.Kept = append(done.Kept, x.Name+": it's in use now, or already gone")
			}
		}
		before := freeOnAll()
		j.next()
		for i, x := range todo {
			if ctx.Err() != nil {
				break
			}
			j.now("%s", x.Name)
			j.detail("%d of %d", i+1, len(todo))
			j.set(func(b *Job) { b.Pct = float64(i) * 100 / float64(len(todo)) })
			if err := e.clearOne(ctx, x); err != nil {
				done.Kept = append(done.Kept, x.Name+": "+err.Error())
				continue
			}
			done.Count++
		}
		done.Freed = max(0, freeOnAll()-before)
		e.update(func(s *State) { s.Cleared = done })
		if ctx.Err() != nil {
			return ctx.Err()
		}
		j.next()
		l, err := e.findJunk(ctx)
		if err != nil {
			return err
		}
		sortJunk(l)
		e.update(func(s *State) { s.Junk = l })
		return nil
	})
}

func (e *engine) clearOne(ctx context.Context, x Junk) error {
	switch x.Kind {
	case "image":
		// Never forced: Docker refuses if a container still needs it.
		refs := x.Refs
		if len(refs) == 0 {
			refs = []string{x.ID}
		}
		_, err := local(ctx, "docker", append([]string{"image", "rm"}, refs...)...)
		return err
	case "cache":
		_, err := local(ctx, "docker", "builder", "prune", "--all", "--force")
		return err
	case "volume":
		_, err := local(ctx, "docker", "volume", "rm", x.ID)
		return err
	case "folder":
		if !filepath.IsAbs(x.ID) || filepath.Clean(x.ID) != x.ID || isBroad(x.ID) || depth(x.ID) < 2 {
			return errors.New("stackmove won't delete this folder")
		}
		if m := mountsUnder(x.ID); len(m) > 0 {
			return fmt.Errorf("a drive is mounted at %s", m[0])
		}
		if err := os.RemoveAll(x.ID); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return errors.New("unknown kind")
}

func freeOnAll() int64 {
	syscall.Sync()
	var n int64
	seen := map[uint64]bool{}
	for _, d := range disks() {
		f, dev := freeAt(d.Mount)
		if !seen[dev] {
			seen[dev] = true
			n += f
		}
	}
	return n
}
