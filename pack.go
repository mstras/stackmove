package main

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

type PackOptions struct {
	Picked   map[string]bool
	Folder   string
	Password string
	Compress bool
	Images   bool
	Off      bool // leave the apps off afterwards
}

func (e *engine) filesDir() string { return filepath.Join(e.dir, "files") }

// running lists what is on right now, so exactly that can be started again.
func running(ctx context.Context, stacks []Stack) ([]Stopped, error) {
	var out []Stopped
	for _, s := range stacks {
		for _, c := range s.Containers {
			o, err := local(ctx, "docker", "inspect", "-f", "{{.State.Running}}", c.ID)
			if err != nil {
				return nil, fmt.Errorf("%s has changed since the scan. Go back and scan again. Nothing was stopped.", s.Name)
			}
			if strings.TrimSpace(o) == "true" {
				out = append(out, Stopped{c.ID, c.Name, s.Name, c.Restart})
			}
		}
	}
	return out, nil
}

// pause stops the given stacks and remembers them first, so that they come
// back even if stackmove itself is stopped.
func (e *engine) pause(ctx context.Context, stacks []Stack, off bool) error {
	l, err := running(ctx, stacks)
	if err != nil {
		return err
	}
	e.update(func(s *State) { s.Paused = append(s.Paused, l...) })
	if err := e.save(); err != nil {
		return fmt.Errorf("Can't save progress, so nothing was stopped: %w", err)
	}
	return stopAll(ctx, l, stacks, off)
}

// resume starts every paused app again. It ignores a pressed Stop button.
func (e *engine) resume() error {
	st := e.copyState()
	ctx := context.Background()
	var order []string
	ids := map[string][]string{}
	for _, c := range st.Paused {
		if ids[c.Stack] == nil {
			order = append(order, c.Stack)
		}
		ids[c.Stack] = append(ids[c.Stack], c.ID)
	}
	var bad []string
	for _, c := range st.Paused {
		if st.Pack != nil && st.Pack.Off {
			local(ctx, "docker", "update", "--restart="+c.Restart, c.ID)
		}
	}
	for _, s := range order {
		var err error
		for try := 0; try < 3; try++ {
			if _, err = local(ctx, "docker", append([]string{"start"}, ids[s]...)...); err == nil {
				break
			}
			time.Sleep(2 * time.Second)
		}
		if err != nil {
			bad = append(bad, s)
		}
	}
	var left []Stopped
	for _, c := range st.Paused {
		if has(bad, c.Stack) {
			left = append(left, c)
		}
	}
	e.update(func(s *State) {
		s.Paused = left
		if s.Pack != nil && len(left) == 0 {
			s.Pack.Off = false
		}
	})
	e.save()
	if len(bad) > 0 {
		return fmt.Errorf("These didn't start again: %s.", strings.Join(bad, ", "))
	}
	return nil
}

// Resume starts apps that a pack left off, or that were off when stackmove closed.
func (e *engine) Resume() error {
	st := e.copyState()
	if len(st.Paused) == 0 {
		return errors.New("Your apps are already on.")
	}
	if st.Shift != nil && st.Shift.Stage == "pointing" {
		return e.Unshift()
	}
	if st.Demo {
		e.update(func(s *State) { s.Paused, s.Pack.Off = nil, false })
		return nil
	}
	return e.start("resume", []string{"Start your apps"}, func(ctx context.Context, j *jobCtl) error {
		j.next()
		return e.resume()
	})
}

// fsType tells whether a folder can hold big files.
func fsType(p string) string {
	out, _ := local(context.Background(), "stat", "-f", "-c", "%T", p)
	return strings.TrimSpace(out)
}

func freeAt(p string) (int64, uint64) {
	for !exists(p) {
		p = path.Dir(p)
	}
	var f syscall.Statfs_t
	var s syscall.Stat_t
	syscall.Statfs(p, &f)
	syscall.Stat(p, &s)
	return int64(f.Bavail) * int64(f.Bsize), uint64(s.Dev)
}

// packGroups puts stacks that share data together, so each group is only off
// while its own data is packed.
func packGroups(stacks []Stack, units []Place) [][]Stack {
	id := map[string]int{}
	for i, s := range stacks {
		id[s.Name] = i
	}
	for changed := true; changed; {
		changed = false
		for _, u := range units {
			low := -1
			for _, s := range u.Stacks {
				if n, ok := id[s]; ok && (low < 0 || n < low) {
					low = n
				}
			}
			for _, s := range u.Stacks {
				if n, ok := id[s]; ok && n != low {
					id[s], changed = low, true
				}
			}
		}
	}
	by := map[int][]Stack{}
	var keys []int
	for _, s := range stacks {
		if by[id[s.Name]] == nil {
			keys = append(keys, id[s.Name])
		}
		by[id[s.Name]] = append(by[id[s.Name]], s)
	}
	sort.Ints(keys)
	var out [][]Stack
	for _, k := range keys {
		out = append(out, by[k])
	}
	return out
}

// Pack writes the chosen stacks and all of their data into one file.
func (e *engine) Pack(o PackOptions) error {
	st := e.copyState()
	if st.Task != "pack" || st.Scan == nil {
		return errors.New("Scan this server first.")
	}
	if len(st.Paused) > 0 {
		return errors.New("Some apps are off. Start them again first.")
	}
	pick := map[string]bool{}
	for _, s := range st.Scan.Stacks {
		if o.Picked[s.Name] && s.Movable {
			pick[s.Name] = true
		}
	}
	if len(pick) == 0 {
		return errors.New("Pick at least one stack to pack.")
	}
	if o.Password != "" && len(o.Password) < 8 {
		return errors.New("Use a password with at least 8 characters.")
	}
	dir := strings.TrimSpace(o.Folder)
	if dir == "" {
		dir = e.filesDir()
	}
	if !filepath.IsAbs(dir) {
		return errors.New("The folder has to start with /, such as /media/usb.")
	}
	dir = filepath.Clean(dir)
	e.update(func(s *State) { s.Picked, s.Pack = pick, nil })
	if st.Demo {
		return e.demoPack(dir, o)
	}
	if dir != e.filesDir() && !exists(dir) {
		return fmt.Errorf("%s doesn't exist. Is the drive plugged in and mounted?", dir)
	}
	return e.start("pack", []string{"Check there's room", "Back up your databases", "Pack your data", "Pack your apps", "Check the file"}, func(ctx context.Context, j *jobCtl) (err error) {
		st := e.copyState()
		j.next()
		units := places(st.Scan, pick)
		size := map[string]int64{}
		for _, p := range st.Scan.Places {
			size[p.Path] = p.Size
		}
		var total int64
		for i := range units {
			units[i].Size = size[units[i].Path]
			total += units[i].Size
			if units[i].Kind != "volume" && under(dir, units[i].Path) {
				return fmt.Errorf("%s is inside %s, which is being packed. Pick another folder.", dir, units[i].Path)
			}
		}
		stacks := st.picked()
		for _, s := range stacks {
			for _, c := range s.Containers {
				for _, a := range c.Anon {
					units = append(units, Place{Path: a.Name, Kind: "unnamed", Stacks: []string{s.Name}})
				}
			}
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		images, imgSize, err := e.packImages(ctx, stacks, o.Images)
		defer func() {
			for n := range images {
				if images[n].Tag != "" {
					local(context.Background(), "docker", "image", "rm", images[n].Tag)
				}
			}
		}()
		if err != nil {
			return err
		}
		total += imgSize
		free, _ := freeAt(dir)
		if t := fsType(dir); t == "msdos" && total > 4<<30 {
			return fmt.Errorf("%s can't hold a file over 4 GB. Reformat that drive as exFAT or ext4, or pick another one.", dir)
		}
		if !o.Compress && total > free || o.Compress && total/2 > free {
			return fmt.Errorf("There may not be enough space in %s: your data is %s and it has %s free. Pick a bigger drive, or fewer stacks.", dir, human(total), human(free))
		}

		j.next()
		e.dump(ctx, stacks, j)

		j.next()
		b := make([]byte, 8)
		rand.Read(b)
		man := &Manifest{Version: bundleVersion, ID: hex.EncodeToString(b), Made: time.Now(), Scan: st.Scan, Units: units, Images: images, Size: total}
		man.Scan.Stores, man.Scan.Disks = nil, nil
		for n := range pick {
			man.Picked = append(man.Picked, n)
		}
		sort.Strings(man.Picked)
		name := filepath.Join(dir, fmt.Sprintf("%s-%s.tar", cleanName(st.Scan.Host), time.Now().Format("2006-01-02-1504")))
		if o.Compress {
			name += ".gz"
		}
		if o.Password != "" {
			name += ".locked"
		}
		part := name + ".part"
		f, err := os.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer func() {
			f.Close()
			if err != nil {
				os.Remove(part)
			}
		}()
		// Whatever happens next, the apps come back on.
		defer func() {
			if o.Off && err == nil {
				return
			}
			if e2 := e.resume(); err == nil {
				err = e2
			}
		}()
		var done int64
		shown := time.Now()
		w, err := newBundleWriter(ctx, f, o.Password, o.Compress, func(n int64) {
			if done += n; time.Since(shown) > 200*time.Millisecond {
				shown = time.Now()
				j.set(func(b *Job) { b.Pct = min(99, float64(done)*100/float64(max(total, 1))) })
			}
		})
		if err != nil {
			return err
		}
		p, _ := json.Marshal(man)
		if err := w.bytes("manifest.json", p); err != nil {
			return err
		}
		packed := map[int]bool{}
		for _, g := range packGroups(stacks, units) {
			for _, s := range g {
				j.where(s.Name, "moving", "")
			}
			if err := e.pause(ctx, g, false); err != nil {
				return err
			}
			for i, u := range units {
				if packed[i] || !shares(u.Stacks, g) {
					continue
				}
				packed[i] = true
				j.detail("%d of %d", len(packed), len(units))
				j.now("%s", u.Path)
				src := u.Path
				if u.Kind == "volume" || u.Kind == "unnamed" {
					src = st.Scan.Volumes[u.Path].Source
				}
				if !exists(src) {
					return fmt.Errorf("%s is missing. Is its drive connected?", src)
				}
				if err := w.tree(src, fmt.Sprintf("data/%d", i)); err != nil {
					return err
				}
			}
			if !o.Off {
				if err := e.resume(); err != nil {
					return err
				}
			}
			for _, s := range g {
				j.where(s.Name, "copied", "")
			}
		}

		j.next()
		var tags []string
		for _, i := range images {
			if i.Tag != "" {
				tags = append(tags, i.Tag)
			}
		}
		if len(tags) > 0 {
			save := command(ctx, "docker", append([]string{"save"}, tags...)...)
			out, err := save.StdoutPipe()
			if err != nil {
				return err
			}
			var serr strings.Builder
			save.Stderr = &serr
			if err := save.Start(); err != nil {
				return err
			}
			werr := w.stream("images", out)
			if werr != nil {
				save.Cancel()
			}
			if err := save.Wait(); err != nil && werr == nil {
				return wrap(ctx, "docker save", err, serr.String())
			}
			if werr != nil {
				return werr
			}
		}
		if err := w.finish(); err != nil {
			return err
		}
		if err := f.Sync(); err != nil {
			return err
		}

		j.next()
		if err := e.verify(ctx, part, o.Password, j); err != nil {
			return fmt.Errorf("The finished file didn't pass its check: %w", err)
		}
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		if err := os.Rename(part, name); err != nil {
			return err
		}
		e.update(func(s *State) {
			s.Pack = &Pack{File: name, Size: fi.Size(), Locked: o.Password != ""}
			s.Phase = "done"
		})
		if o.Off {
			// They were stopped above; now also keep them off after a reboot.
			return e.leaveOff(ctx)
		}
		return nil
	})
}

func (e *engine) leaveOff(ctx context.Context) error {
	st := e.copyState()
	var ids []string
	for _, c := range st.Paused {
		ids = append(ids, c.ID)
	}
	if len(ids) > 0 {
		if _, err := local(ctx, "docker", append([]string{"update", "--restart=no"}, ids...)...); err != nil {
			return err
		}
	}
	e.update(func(s *State) { s.Pack.Off = true })
	return e.save()
}

func shares(names []string, g []Stack) bool {
	for _, s := range g {
		if has(names, s.Name) {
			return true
		}
	}
	return false
}

func cleanName(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 128 && pathChar(byte(r)) {
			return r
		}
		return '-'
	}, s)
}

// packImages gives every image the stacks run a temporary name, because one
// tag such as "latest" may have moved on since an app started.
func (e *engine) packImages(ctx context.Context, stacks []Stack, include bool) ([]Image, int64, error) {
	var out []Image
	var size int64
	seen := map[string]bool{}
	for _, s := range stacks {
		for _, c := range s.Containers {
			if k := c.Image + " " + c.ImageID; seen[k] {
				continue
			} else {
				seen[k] = true
			}
			i := Image{Name: c.Image, Digest: digestOf(ctx, c.Image, c.ImageID)}
			if !include && i.Digest != "" && !canDownload(ctx, i.Digest) {
				i.Digest = ""
			}
			if include || i.Digest == "" {
				i.Tag = fmt.Sprintf("stackmove-packed:%d", len(out))
				if _, err := local(ctx, "docker", "tag", c.ImageID, i.Tag); err != nil {
					return out, 0, fmt.Errorf("The app version %s is no longer on this server: %w", c.Image, err)
				}
				var n int64
				o, _ := local(ctx, "docker", "image", "inspect", "-f", "{{.Size}}", c.ImageID)
				fmt.Sscan(o, &n)
				size += n
			}
			out = append(out, i)
		}
	}
	return out, size, nil
}

// canDownload asks the registry. Docker also gives digests to images that were
// built here and never uploaded.
func canDownload(ctx context.Context, digest string) bool {
	ctx, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	_, err := local(ctx, "docker", "manifest", "inspect", digest)
	return err == nil
}

// verify reads the whole file back and checks it against its checksum.
func (e *engine) verify(ctx context.Context, name, password string, j *jobCtl) error {
	b, err := openBundle(name, password)
	if err != nil {
		return err
	}
	defer b.Close()
	return e.eachEntry(ctx, b, j, func(h *tar.Header, body io.Reader) error { return nil })
}

// eachEntry walks a bundle to its end and fails if anything is damaged or
// missing. Whatever f leaves unread is still checked.
func (e *engine) eachEntry(ctx context.Context, b *bundleReader, j *jobCtl, f func(*tar.Header, io.Reader) error) error {
	fi, err := b.f.Stat()
	if err != nil {
		return err
	}
	shown := time.Now()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		h, err := b.next()
		if err != nil {
			return errDamaged
		}
		if h.Name == "end.json" {
			var end struct{ Sha256 string }
			if json.NewDecoder(b.t).Decode(&end) != nil || end.Sha256 != hex.EncodeToString(b.sum.Sum(nil)) {
				return errDamaged
			}
			return nil
		}
		body := &ctxReader{ctx, b.body()}
		if err := f(h, body); err != nil {
			return err
		}
		if _, err := io.Copy(io.Discard, body); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errDamaged
		}
		if time.Since(shown) > 200*time.Millisecond {
			shown = time.Now()
			j.set(func(x *Job) { x.Pct = float64(b.read.n) * 100 / float64(max(fi.Size(), 1)) })
		}
	}
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// Open reads what is inside a packed file on this server.
func (e *engine) Open(file, password string) error {
	if e.task() != "unpack" || e.moved() {
		return errors.New("Go back to the first page and choose to unpack a file.")
	}
	file = strings.TrimSpace(file)
	if e.s.Demo {
		return e.demoOpen()
	}
	if !filepath.IsAbs(file) {
		return errors.New("Enter the whole path, such as /media/usb/server.tar.gz.")
	}
	return e.start("open", []string{"Open the file"}, func(ctx context.Context, j *jobCtl) error {
		j.next()
		b, err := openBundle(file, password)
		if err != nil {
			return err
		}
		defer b.Close()
		arch, err := local(ctx, "docker", "version", "--format", "{{.Server.Arch}}")
		if err != nil {
			return errors.New("Docker isn't running on this server. Install it with: curl -fsSL https://get.docker.com | sudo sh")
		}
		if _, err := local(ctx, "docker", "compose", "version"); err != nil {
			return errors.New("The Docker Compose plugin is missing here. Install it with: sudo apt install -y docker-compose-plugin")
		}
		if _, err := local(ctx, "rsync", "--version"); err != nil {
			return errors.New("rsync isn't installed here. Install it with: sudo apt install -y rsync")
		}
		sc := b.Man.Scan
		if a := strings.TrimSpace(arch); a != sc.Arch {
			return fmt.Errorf("This server has a different kind of processor (%s, not %s), so these apps can't run here.", a, sc.Arch)
		}
		var keep []Stack
		for _, s := range sc.Stacks {
			if has(b.Man.Picked, s.Name) {
				keep = append(keep, s)
			}
		}
		sc.Stacks, sc.Units, sc.Places, sc.Issues, sc.Loose = keep, b.Man.Units, nil, nil, nil
		for _, u := range sc.Units {
			if u.Kind != "unnamed" {
				sc.Places = append(sc.Places, u)
			}
		}
		sc.Units = sc.Places
		if sc.Units == nil {
			sc.Units = []Place{}
		}
		host, _ := os.Hostname()
		e.useScan(sc)
		e.update(func(s *State) {
			s.Opened = &Opened{File: file, ID: b.Man.ID, Made: b.Man.Made, Locked: b.Locked}
			s.Target = &Target{Name: host, Host: lanIP(), OS: osName(), Arch: sc.Arch, Ready: true}
			s.Skip = map[string]bool{}
			s.Phase = "choose"
		})
		e.mu.Lock()
		e.password = password // kept in memory only
		e.mu.Unlock()
		return nil
	})
}

// Unpack puts the data in place and starts the stacks on this server.
func (e *engine) Unpack() error {
	st := e.copyState()
	if st.Task != "unpack" || st.Opened == nil || st.Phase != "copy" || st.Record != nil {
		return errors.New("Open a file and check it fits first.")
	}
	if st.Demo {
		return e.demoUnpack()
	}
	return e.start("unpack", []string{"Check this server", "Unpack your data", "Update folder names", "Start your apps"}, func(ctx context.Context, j *jobCtl) error {
		st := e.copyState()
		r := e.remote(&st)
		stacks := st.picked()
		j.next()
		if err := e.recheck(ctx, &st); err != nil {
			return err
		}
		e.mu.Lock()
		pw := e.password
		e.mu.Unlock()
		b, err := openBundle(st.Opened.File, pw)
		if err != nil {
			return err
		}
		defer b.Close()
		if b.Man.ID != st.Opened.ID {
			return errors.New("The file has changed since you opened it. Go back and open it again.")
		}

		j.next()
		images := map[string]Image{}
		if err := e.unpackData(ctx, &st, r, b, j, images); err != nil {
			return err
		}
		for _, s := range stacks {
			for _, c := range s.Containers {
				i := images[c.Image]
				j.now("%s", c.Image)
				if i.Tag != "" {
					if n, pinned := splitImage(c.Image); !pinned {
						if _, err := local(ctx, "docker", "tag", i.Tag, n); err != nil {
							return err
						}
						continue
					}
				}
				if _, err := local(ctx, "docker", "image", "inspect", c.Image); err == nil && i.Digest == "" {
					continue
				}
				if _, err := r.run(ctx, pullExact(i.Digest, c.Image)); err != nil {
					return fmt.Errorf("Couldn't download %s. If it's private, sign in with docker login on this server, then try again. %w", c.Image, err)
				}
			}
		}
		for _, i := range images {
			if i.Tag != "" {
				local(ctx, "docker", "image", "rm", i.Tag)
			}
		}

		j.next()
		if err := e.rename(ctx, &st, r, stacks); err != nil {
			return err
		}
		j.next()
		if err := e.networks(ctx, &st, r, stacks); err != nil {
			return err
		}
		e.update(func(s *State) { s.Record, s.Phase = &Record{At: time.Now()}, "done" })
		return e.startEach(ctx, &st, r, stacks, j)
	})
}

func (e *engine) unpackData(ctx context.Context, st *State, r remote, b *bundleReader, j *jobCtl, images map[string]Image) error {
	want := map[string]bool{}
	for _, s := range st.picked() {
		want[s.Name] = true
		j.where(s.Name, "copying", "")
	}
	need := false
	for _, i := range b.Man.Images {
		images[i.Name] = i
		need = need || i.Tag != ""
	}
	if err := os.MkdirAll(remoteDir, 0o700); err != nil {
		return err
	}
	buf := make([]byte, 1<<20)
	cur, seen := -1, 0
	var u *unpackTo
	closeUnit := func() error {
		if u == nil {
			return nil
		}
		err := u.done()
		u = nil
		return err
	}
	var load *imageLoader
	err := e.eachEntry(ctx, b, j, func(h *tar.Header, body io.Reader) error {
		if strings.HasPrefix(h.Name, "images/") {
			if err := closeUnit(); err != nil {
				return err
			}
			if load == nil {
				j.now("your apps")
				var err error
				if load, err = newImageLoader(ctx); err != nil {
					return err
				}
			}
			_, err := io.CopyBuffer(load, body, buf)
			return err
		}
		n, ok := unitOf(h.Name)
		if !ok || n < 0 || n >= len(b.Man.Units) {
			return errDamaged
		}
		if n != cur {
			if err := closeUnit(); err != nil {
				return err
			}
			cur = n
			p := b.Man.Units[n]
			seen++
			j.detail("%d of %d", seen, len(b.Man.Units))
			j.now("%s", p.Path)
			wanted := p.Kind == "volume" || !skipped(p.Path, st.Skip)
			any := false
			for _, s := range p.Stacks {
				any = any || want[s]
			}
			if wanted && any {
				var err error
				if u, err = e.placeUnit(ctx, st, r, p, n); err != nil {
					return err
				}
			}
		}
		if u == nil {
			return nil
		}
		if err := u.entry(h, body, buf); err != nil {
			if errors.Is(err, syscall.ENOSPC) {
				return errors.New("The drive filled up. Free up space, then try again.")
			}
			return fmt.Errorf("Couldn't unpack %s: %w", b.Man.Units[cur].Path, err)
		}
		return nil
	})
	if e2 := closeUnit(); err == nil {
		err = e2
	}
	if load != nil {
		if e2 := load.Close(); err == nil && e2 != nil {
			err = fmt.Errorf("Couldn't load your apps: %w", e2)
		}
	}
	if err == nil && need && load == nil {
		err = errDamaged
	}
	return err
}

func (e *engine) placeUnit(ctx context.Context, st *State, r remote, p Place, n int) (*unpackTo, error) {
	base := fmt.Sprintf("data/%d", n)
	switch p.Kind {
	case "volume":
		if _, err := r.run(ctx, st.own("volume:"+p.Path)+"; "+createVolume(st.Scan.Volumes[p.Path])); err != nil {
			return nil, err
		}
		m, err := r.run(ctx, "docker volume inspect -f '{{.Mountpoint}}' "+q(p.Path))
		if err != nil {
			return nil, err
		}
		return openUnpack(strings.TrimSpace(m), base, false)
	case "unnamed":
		// Docker makes these when the app is created, so park the data until then.
		if !hex64.MatchString(p.Path) {
			return nil, errDamaged
		}
		d := filepath.Join(e.dir, "unnamed", p.Path)
		v := st.Scan.Volumes[p.Path]
		v.Source = d
		st.Scan.Volumes[p.Path] = v
		e.update(func(s *State) { s.Scan.Volumes[p.Path] = v })
		return openUnpack(d, base, false)
	}
	dst := mapPath(p.Path, st.Map)
	if !filepath.IsAbs(dst) || filepath.Clean(dst) != dst || isSystem(dst) || isBroad(dst) {
		return nil, errDamaged
	}
	if _, err := r.run(ctx, st.own(dst)); err != nil {
		return nil, err
	}
	return openUnpack(dst, base, p.Kind == "file")
}

type imageLoader struct {
	io.WriteCloser
	wait func() error
}

func newImageLoader(ctx context.Context) (*imageLoader, error) {
	c := command(ctx, "docker", "load", "-q")
	var serr strings.Builder
	c.Stderr = &serr
	w, err := c.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := c.Start(); err != nil {
		return nil, err
	}
	return &imageLoader{w, func() error { return wrap(ctx, "docker load", c.Wait(), serr.String()) }}, nil
}

func (l *imageLoader) Close() error {
	l.WriteCloser.Close()
	return l.wait()
}

// removeUnpacked removes the apps that were just unpacked. Their data stays.
func (e *engine) removeUnpacked() error {
	return e.start("rollback", []string{"Stop and remove the apps"}, func(ctx context.Context, j *jobCtl) error {
		st := e.copyState()
		j.next()
		if err := removeStacks(ctx, remote{}, st.Record.Started); err != nil {
			return err
		}
		for _, s := range st.picked() {
			j.where(s.Name, "old", "")
		}
		e.update(func(s *State) { s.Record, s.Phase = nil, "copy" })
		return nil
	})
}

// download sends the packed file to the browser.
func (e *engine) download(w http.ResponseWriter, r *http.Request) {
	st := e.copyState()
	if st.Pack == nil || st.Demo {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(filepath.Base(st.Pack.File)))
	http.ServeFile(w, r, st.Pack.File)
}

// upload stores a packed file sent from the browser on this server.
func (e *engine) upload(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, t string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]string{"error": t})
	}
	if e.task() != "unpack" || e.s.Demo {
		fail(400, "Uploads are only for unpacking a file.")
		return
	}
	dir := e.filesDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fail(500, err.Error())
		return
	}
	if free, _ := freeAt(dir); r.ContentLength > free {
		fail(400, fmt.Sprintf("The file is %s, but there's only %s free on this server's main drive. Copy it to a bigger drive and enter its path instead.", human(r.ContentLength), human(free)))
		return
	}
	name := cleanName(filepath.Base(r.URL.Query().Get("name")))
	if name == "" || strings.HasPrefix(name, ".") {
		name = "upload.tar"
	}
	dst := filepath.Join(dir, name)
	f, err := os.OpenFile(dst+".part", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		fail(500, err.Error())
		return
	}
	n, err := io.Copy(f, r.Body)
	if e2 := f.Close(); err == nil {
		err = e2
	}
	if err == nil && r.ContentLength > 0 && n != r.ContentLength {
		err = errors.New("the upload was cut short")
	}
	if err == nil {
		err = os.Rename(dst+".part", dst)
	}
	if err != nil {
		os.Remove(dst + ".part")
		fail(500, "The upload didn't finish. Try again.")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"file": dst})
}
