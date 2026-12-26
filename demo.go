package main

import (
	"context"
	"errors"
	"path"
	"strings"
	"time"
)

// Demo mode shows the whole flow with invented servers. It runs no commands.

var demoStacks = []struct {
	name, images, bind, vol string
	last                    bool
}{
	{"actual", "actualbudget/actual-server:latest", "", "", false},
	{"adguard", "adguard/adguardhome:latest", "", "", false},
	{"audiobookshelf", "advplyr/audiobookshelf:latest", "/mnt/media/audiobooks", "", false},
	{"bookstack", "linuxserver/bookstack:latest mariadb:11", "", "", false},
	{"homeassistant", "homeassistant/home-assistant:stable", "", "", false},
	{"homepage", "gethomepage/homepage:latest", "", "", false},
	{"immich", "immich-app/immich-server:release immich-app/immich-machine-learning:release postgres:16 redis:7", "/mnt/photos/library", "immich_model-cache", false},
	{"jellyfin", "jellyfin/jellyfin:latest", "/mnt/media/movies", "", false},
	{"mealie", "mealie-recipes/mealie:latest postgres:17", "", "", false},
	{"n8n", "n8nio/n8n:latest postgres:16", "", "n8n_data", false},
	{"paperless", "paperless-ngx/paperless-ngx:latest postgres:17 redis:7", "", "paperless_redis", false},
	{"tunnel", "cloudflare/cloudflared:latest", "", "", true},
	{"uptime-kuma", "louislam/uptime-kuma:2", "/path/to/data", "", false},
	{"vaultwarden", "vaultwarden/server:latest", "", "", false},
}

var demoSizes = map[string]int64{"immich": 9e9, "paperless": 4.2e9, "bookstack": 640e6, "jellyfin": 2.1e9, "homeassistant": 890e6, "mealie": 310e6, "/mnt/photos/library": 184e9, "/mnt/media/movies": 1.9e12, "/mnt/media/audiobooks": 41e9, "/path/to/data": 88e6, "immich_model-cache": 1.3e9, "n8n_data": 24e6, "paperless_redis": 1e6}

func demoServer() *Scan {
	sc := &Scan{Host: "homelab", OS: "Ubuntu 22.04.5 LTS", Arch: "amd64", IP: "192.168.1.20", Docker: "29.1", At: time.Now(), Volumes: map[string]Volume{}, Networks: map[string]Network{}}
	for _, d := range demoStacks {
		s := Stack{Name: d.name, Dir: "/srv/docker/" + d.name, Movable: true, Suggested: true, Last: d.last, Binds: []string{}, Volumes: []string{}}
		s.Files = []string{s.Dir + "/compose.yaml"}
		for _, i := range strings.Fields(d.images) {
			n := strings.SplitN(path.Base(i), ":", 2)[0]
			s.Containers = append(s.Containers, Container{Name: d.name + "-" + n, Service: n, Image: i, Running: true, Restart: "unless-stopped", DB: dbKind(i)})
		}
		if d.bind != "" {
			s.Binds = append(s.Binds, d.bind)
		}
		if d.vol != "" {
			s.Volumes = append(s.Volumes, d.vol)
			sc.Volumes[d.vol] = Volume{Name: d.vol}
		}
		sc.Stacks = append(sc.Stacks, s)
	}
	h := &sc.Stacks[5]
	h.Movable, h.Suggested, h.Missing = false, false, []string{"HOMEPAGE_VAR_KEY"}
	sc.Issues = []Issue{
		{Level: "warn", Stack: "homepage", Title: "Some of its settings aren't saved in a file: HOMEPAGE_VAR_KEY", Fix: "They were probably entered in Portainer, Dockhand or a terminal. stackmove can read them from the running app and save them in /srv/docker/homepage/.env.", Action: "save"},
		{Level: "warn", Stack: "actual", Title: "actual-server has files saved only inside the container: /data/account.sqlite", Fix: "These aren't copied, and updating the app deletes them too. If they matter, add a volume line for /data to its compose file, and copy the files out first with docker cp."},
		{Level: "note", Stack: "uptime-kuma", Title: "Its data is in /path/to/data", Fix: "That looks like a placeholder from a sample file. It still gets copied, and you can rename it on the way."},
		{Level: "note", Title: "These have this server's address (192.168.1.20) in their settings: homepage, paperless", Fix: "Give the new server the same address after the move and they need no changes."},
	}
	sc.Places = places(sc, nil)
	demoStores(sc)
	for i, p := range sc.Places {
		if n, ok := demoSizes[p.Path]; ok {
			sc.Places[i].Size = n
		} else if n, ok := demoSizes[path.Base(p.Path)]; ok {
			sc.Places[i].Size = n
		} else {
			sc.Places[i].Size = 46e6
		}
	}
	return sc
}

func nap(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

var demoJunk = []Junk{
	{ID: "/srv/docker/wiki-old", Kind: "folder", Name: "/srv/docker/wiki-old", Note: "It has a compose file, for a stack that isn't set up now", Size: 2.3e9},
	{ID: "old_wiki", Kind: "volume", Name: "old_wiki", Note: "Made for the stack wiki", Size: 12e6},
	{ID: "a", Kind: "image", Name: "immich-app/immich-machine-learning, an old version", Note: "Made 5 weeks ago", Size: 6.1e9},
	{ID: "b", Kind: "image", Name: "ollama/ollama:0.12.3", Note: "Made 3 months ago", Size: 3.4e9},
	{ID: "c", Kind: "image", Name: "jellyfin/jellyfin:10.10.6", Note: "Made 8 months ago", Size: 1.2e9},
	{ID: "d", Kind: "image", Name: "requarks/wiki:2", Note: "Made 11 months ago", Size: 640e6},
	{ID: "cache", Kind: "cache", Name: "Build cache", Note: "Leftovers from building images here", Size: 890e6},
}

func (e *engine) demoClear(ids []string) error {
	return e.demoSteps("clear", []string{"Check nothing started using them", "Delete them", "Look again"}, func(s *State) {
		c := &Cleared{}
		var keep []Junk
		for _, x := range s.Junk {
			if has(ids, x.ID) {
				c.Count++
				c.Freed += x.Size
			} else {
				keep = append(keep, x)
			}
		}
		s.Junk, s.Cleared = keep, c
	})
}

func (e *engine) demoScan() error {
	if e.task() == "declutter" {
		return e.demoSteps("junk", []string{"Look for things you don't use"}, func(s *State) {
			s.Junk, s.Looked = append([]Junk{}, demoJunk...), true
		})
	}
	return e.start("scan", []string{"Look at this server", "Measure your data"}, func(ctx context.Context, j *jobCtl) error {
		j.next()
		if err := nap(ctx, 700*time.Millisecond); err != nil {
			return err
		}
		e.useScan(demoServer())
		j.next()
		return nap(ctx, 700*time.Millisecond)
	})
}

func (e *engine) demoConnect(host string, port int) error {
	return e.start("connect", []string{"Connect to the new server"}, func(ctx context.Context, j *jobCtl) error {
		j.next()
		if err := nap(ctx, 900*time.Millisecond); err != nil {
			return err
		}
		e.update(func(s *State) {
			s.Target = &Target{Host: host, Port: port, Name: "newbox", OS: "Ubuntu 24.04.3 LTS", Arch: "amd64", CPUs: 8, MemKB: 65 << 20, Finger: "SHA256:demo", Ready: true}
			s.Phase = "choose"
			if s.Task == "storage" {
				s.Phase = "send"
			}
		})
		return nil
	})
}

func (e *engine) demoPlan() error {
	return e.start("check", []string{"Check the new server has room"}, func(ctx context.Context, j *jobCtl) error {
		j.next()
		if err := nap(ctx, 700*time.Millisecond); err != nil {
			return err
		}
		e.update(func(s *State) { s.Checks, s.Phase = []Issue{}, "copy" })
		return nil
	})
}

func (e *engine) demoSend(ctx context.Context, j *jobCtl, final bool, pace time.Duration) error {
	st := e.copyState()
	var total, done float64
	units := st.toCopy()
	for _, u := range units {
		total += float64(max(u.Size, 1<<30))
	}
	for _, s := range st.picked() {
		if final {
			j.where(s.Name, "moving", "")
		} else {
			j.where(s.Name, "copying", "")
		}
	}
	left := map[string]int{}
	for _, u := range units {
		for _, s := range u.Stacks {
			left[s]++
		}
	}
	for n, u := range units {
		j.detail("%d of %d", n+1, len(units))
		j.now("%s", u.Path)
		for i := 0; i < 5; i++ {
			j.set(func(b *Job) {
				b.Pct = (done + float64(max(u.Size, 1<<30))*float64(i)/5) * 100 / total
				b.Rate = "112.4MB/s"
			})
			if err := nap(ctx, pace); err != nil {
				return err
			}
		}
		done += float64(max(u.Size, 1<<30))
		for _, s := range u.Stacks {
			if left[s]--; left[s] == 0 && !final {
				j.where(s, "copied", "")
			}
		}
	}
	return nil
}

func (e *engine) demoCopy() error {
	return e.start("copy", []string{"Check the new server", "Get your exact app versions", "Copy your data"}, func(ctx context.Context, j *jobCtl) error {
		j.next()
		if err := nap(ctx, 500*time.Millisecond); err != nil {
			return err
		}
		j.next()
		for i := 0; i < 8; i++ {
			j.detail("%d of 24", (i+1)*3)
			j.set(func(b *Job) { b.Pct = float64(i) * 100 / 8 })
			if err := nap(ctx, 150*time.Millisecond); err != nil {
				return err
			}
		}
		j.next()
		if err := e.demoSend(ctx, j, false, 130*time.Millisecond); err != nil {
			return err
		}
		e.update(func(s *State) { s.Copied, s.Phase = time.Now(), "switch" })
		return nil
	})
}

func (e *engine) demoSwitch() error {
	return e.start("switch", []string{"Check both servers", "Back up your databases", "Stop your apps here", "Copy the last changes", "Compare both servers", "Update folder names", "Start your apps on the new server"}, func(ctx context.Context, j *jobCtl) error {
		st := e.copyState()
		for i := 0; i < 3; i++ {
			j.next()
			if i == 1 {
				j.detail("5 saved in /var/lib/stackmove/backups")
			}
			if i == 2 {
				e.update(func(s *State) { s.Record = &Record{At: time.Now()} })
			}
			if err := nap(ctx, 600*time.Millisecond); err != nil {
				return err
			}
		}
		j.next()
		if err := e.demoSend(ctx, j, true, 15*time.Millisecond); err != nil {
			return err
		}
		j.next()
		j.detail("Everything matches")
		if err := nap(ctx, 600*time.Millisecond); err != nil {
			return err
		}
		j.next()
		if err := nap(ctx, 400*time.Millisecond); err != nil {
			return err
		}
		j.next()
		e.update(func(s *State) { s.Phase = "done" })
		p := st.picked()
		for i, s := range p {
			j.now("%s", s.Name)
			j.detail("%d of %d", i+1, len(p))
			j.set(func(b *Job) { b.Pct = float64(i) * 100 / float64(len(p)) })
			if err := nap(ctx, 350*time.Millisecond); err != nil {
				return err
			}
			e.update(func(x *State) { x.Record.Started = append(x.Record.Started, s.Name) })
			j.where(s.Name, "new", "")
		}
		return nil
	})
}

func (e *engine) demoRetry(name string) error {
	e.update(func(s *State) { s.Where[name] = Where{State: "new"} })
	return nil
}

func (e *engine) demoRollback() error {
	return e.start("rollback", []string{"Stop your apps on the new server", "Start your apps here"}, func(ctx context.Context, j *jobCtl) error {
		st := e.copyState()
		if st.Record == nil {
			return errors.New("There's nothing to roll back.")
		}
		j.next()
		if err := nap(ctx, 800*time.Millisecond); err != nil {
			return err
		}
		j.next()
		for _, s := range st.picked() {
			j.where(s.Name, "old", "")
			if err := nap(ctx, 150*time.Millisecond); err != nil {
				return err
			}
		}
		e.update(func(s *State) {
			s.Record, s.Phase = nil, "switch"
			if s.Task == "unpack" {
				s.Phase = "copy"
			}
		})
		return nil
	})
}

func (e *engine) demoSteps(kind string, steps []string, end func(*State)) error {
	return e.start(kind, steps, func(ctx context.Context, j *jobCtl) error {
		for range steps {
			j.next()
			for i := 0; i < 10; i++ {
				j.set(func(b *Job) { b.Pct = float64(i) * 10 })
				if err := nap(ctx, 90*time.Millisecond); err != nil {
					return err
				}
			}
		}
		e.update(end)
		return nil
	})
}

func (e *engine) demoPack(dir string, o PackOptions) error {
	return e.start("pack", []string{"Check there's room", "Back up your databases", "Pack your data", "Pack your apps", "Check the file"}, func(ctx context.Context, j *jobCtl) error {
		st := e.copyState()
		units := places(st.Scan, st.Picked)
		for n := 0; n < 5; n++ {
			j.next()
			if n != 2 {
				if err := nap(ctx, 600*time.Millisecond); err != nil {
					return err
				}
				continue
			}
			for i, s := range st.picked() {
				j.where(s.Name, "moving", "")
				j.now("%s", s.Dir)
				j.detail("%d of %d", min(len(units), (i+1)*len(units)/len(st.picked())), len(units))
				j.set(func(b *Job) { b.Pct = float64(i) * 100 / float64(len(st.picked())) })
				if err := nap(ctx, 400*time.Millisecond); err != nil {
					return err
				}
				j.where(s.Name, "copied", "")
			}
		}
		name := dir + "/homelab-2026-12-26-1610.tar"
		if o.Compress {
			name += ".gz"
		}
		if o.Password != "" {
			name += ".locked"
		}
		e.update(func(s *State) {
			s.Pack, s.Phase = &Pack{File: name, Size: 61e9, Locked: o.Password != "", Off: o.Off}, "done"
			if o.Off {
				s.Paused = []Stopped{{Name: "demo"}}
			}
		})
		return nil
	})
}

func (e *engine) demoOpen() error {
	return e.start("open", []string{"Open the file"}, func(ctx context.Context, j *jobCtl) error {
		j.next()
		if err := nap(ctx, 700*time.Millisecond); err != nil {
			return err
		}
		sc := demoServer()
		sc.Units, sc.Issues, sc.Stacks[5].Movable, sc.Stacks[5].Suggested = sc.Places, nil, true, true
		e.useScan(sc)
		e.update(func(s *State) {
			s.Opened = &Opened{File: "/media/usb/homelab-2026-12-26-1610.tar.gz", ID: "demo", Made: time.Now()}
			s.Target = &Target{Name: "newbox", Host: "192.168.1.50", Arch: "amd64", Ready: true}
			s.Phase = "choose"
		})
		return nil
	})
}

func (e *engine) demoUnpack() error {
	return e.start("unpack", []string{"Check this server", "Unpack your data", "Update folder names", "Start your apps"}, func(ctx context.Context, j *jobCtl) error {
		st := e.copyState()
		j.next()
		if err := nap(ctx, 500*time.Millisecond); err != nil {
			return err
		}
		j.next()
		if err := e.demoSend(ctx, j, false, 30*time.Millisecond); err != nil {
			return err
		}
		j.next()
		if err := nap(ctx, 400*time.Millisecond); err != nil {
			return err
		}
		j.next()
		e.update(func(s *State) { s.Record, s.Phase = &Record{At: time.Now()}, "done" })
		for i, s := range st.picked() {
			j.now("%s", s.Name)
			j.set(func(b *Job) { b.Pct = float64(i) * 100 / float64(len(st.picked())) })
			if err := nap(ctx, 250*time.Millisecond); err != nil {
				return err
			}
			j.where(s.Name, "new", "")
		}
		return nil
	})
}

func demoStores(sc *Scan) {
	sc.Disks = []Disk{{"/", 38e9, 250e9}, {"/mnt/media", 1.4e12, 4e12}, {"/mnt/photos", 21e9, 250e9}}
	sc.Stores = []Store{
		{Path: "/mnt/photos/library", Kind: "folder", Stacks: []string{"immich"}, Size: 184e9, Disk: "/mnt/photos"},
		{Path: "/mnt/media/audiobooks", Kind: "folder", Stacks: []string{"audiobookshelf"}, Size: 41e9, Disk: "/mnt/media"},
		{Path: "/srv/docker/immich/postgres", Kind: "folder", Stacks: []string{"immich"}, Size: 7.9e9, Disk: "/"},
		{Path: "immich_model-cache", Kind: "volume", Stacks: []string{"immich"}, Size: 1.3e9, Disk: "/"},
		{Path: "/path/to/data", Kind: "folder", Stacks: []string{"uptime-kuma"}, Size: 88e6, Disk: "/"},
		{Path: "n8n_data", Kind: "volume", Stacks: []string{"n8n"}, Size: 24e6, Disk: "/"},
		{Path: "old_wiki", Kind: "volume", Size: 12e6, Disk: "/"},
	}
}

func (e *engine) demoShift(x Store, dest string) error {
	return e.demoSteps("shift", []string{"Check there's room", "Copy it while your apps run", "Pause the apps that use it", "Copy the last changes", "Point your apps to it", "Start your apps"}, func(s *State) {
		s.Shift = &Shift{Path: x.Path, Kind: x.Kind, Dest: dest, Old: x.Path, Size: x.Size, Stage: "done", Stacks: x.Stacks}
	})
}

func (e *engine) demoTidy() error {
	return e.demoSteps("tidy", []string{"Tidy up"}, func(s *State) {
		for i, x := range s.Scan.Stores {
			if x.Path == s.Shift.Path {
				s.Scan.Stores[i].Disk = "/mnt/media"
			}
		}
		s.Shift = nil
	})
}

func (e *engine) demoSendStores(items []string) error {
	return e.demoSteps("send", []string{"Check the other server", "Copy while your apps run", "Pause the apps that use it", "Copy the last changes", "Compare both servers", "Start your apps again"}, func(s *State) {
		s.Sent = &Sent{Items: items, Host: "newbox"}
	})
}
