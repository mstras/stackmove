package main

import (
	"context"
	"fmt"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Files an app writes outside its folders and volumes exist only inside its
// container, and are lost when the container is replaced.

var scratch = []string{"/tmp", "/run", "/var/run", "/var/tmp", "/var/cache", "/var/log", "/var/lib/apt", "/var/lib/dpkg", "/var/lib/systemd", "/proc", "/sys", "/dev", "/usr", "/lib", "/bin", "/sbin", "/etc/ssl", "/etc/alternatives"}
var scratchPart = regexp.MustCompile(`(^|/)(__pycache__|node_modules|\.?cache|\.npm|\.config|\.local|\.next|logs?|te?mp|sessions?|\.X11-unix|child-roots|s6|nginx)(/|$)|\.(pyc|pid|log|lock|sock|swp)$|(^|/)\.[^/]*(history|rnd)$`)
var dataFile = regexp.MustCompile(`(?i)\.(db|sqlite3?|mdb|rdb|kdbx)$`)
var dataDir = regexp.MustCompile(`^/(data|config|storage|uploads|var/lib/(postgresql|mysql|mongodb|redis)|(app|opt/[^/]+|srv|home/[^/]+|root|usr/src/app)/(data|config|storage|uploads|db|database))(/|$)`)

// insideOf picks the changed files that look like someone's data.
func insideOf(diff string, mounts []string) []string {
	var out []string
	lines := strings.Split(diff, "\n")
	parent := map[string]bool{}
	for _, l := range lines {
		if len(l) > 2 {
			parent[path.Dir(l[2:])] = true
		}
	}
next:
	for _, l := range lines {
		if len(l) < 3 || l[0] == 'D' || parent[l[2:]] {
			continue
		}
		p := l[2:]
		for _, d := range append(mounts, scratch...) {
			if under(p, d) || under(d, p) {
				continue next
			}
		}
		if scratchPart.MatchString(p) || !dataFile.MatchString(p) && !(l[0] == 'A' && dataDir.MatchString(p)) {
			continue
		}
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool { return dataFile.MatchString(out[i]) && !dataFile.MatchString(out[j]) })
	return out
}

func (e *engine) lookInside(ctx context.Context, sc *Scan, j *jobCtl) error {
	type res struct {
		stack string
		iss   Issue
	}
	var list []res
	var mu sync.Mutex
	var wg sync.WaitGroup
	gate := make(chan struct{}, 3)
	total, done := 0, 0
	for _, s := range sc.Stacks {
		total += len(s.Containers)
	}
	for _, s := range sc.Stacks {
		for _, c := range s.Containers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				gate <- struct{}{}
				defer func() { <-gate }()
				if ctx.Err() != nil {
					return
				}
				cx, stop := context.WithTimeout(ctx, time.Minute)
				defer stop()
				out, err := local(cx, "docker", "diff", c.ID)
				var found []string
				if err == nil {
					found = realFiles(cx, c, insideOf(out, c.Targets))
				}
				mu.Lock()
				defer mu.Unlock()
				done++
				j.now("%s", c.Name)
				j.set(func(b *Job) { b.Pct = float64(done) * 100 / float64(max(total, 1)) })
				if len(found) > 0 {
					t := found[0]
					if n := len(found) - 1; n > 0 {
						t += fmt.Sprintf(" and %d more", n)
					}
					list = append(list, res{s.Name, Issue{Level: "warn", Stack: s.Name, Title: c.Name + " has files saved only inside the container: " + t,
						Fix: "These aren't copied, and updating the app deletes them too. If they matter, add a volume line for " + path.Dir(found[0]) + " to its compose file, and copy the files out first with docker cp."}})
				}
			}()
		}
	}
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	sort.Slice(list, func(i, j int) bool { return list[i].iss.Title < list[j].iss.Title })
	e.update(func(s *State) {
		var top, rest []Issue
		for _, i := range s.Scan.Issues {
			if i.Level == "note" {
				rest = append(rest, i)
			} else {
				top = append(top, i)
			}
		}
		for _, r := range list {
			top = append(top, r.iss)
		}
		s.Scan.Issues = append(top, rest...)
	})
	return nil
}

// realFiles drops empty files and folders. A running container's files can be
// seen through /proc; for a stopped one the list is used as it is.
func realFiles(ctx context.Context, c Container, l []string) []string {
	if len(l) == 0 || !c.Running {
		return l
	}
	out, err := local(ctx, "docker", "inspect", "-f", "{{.State.Pid}}", c.ID)
	pid := strings.TrimSpace(out)
	if err != nil || pid == "" || pid == "0" {
		return l
	}
	var keep []string
	for _, p := range l {
		fi, err := os.Lstat("/proc/" + pid + "/root" + p)
		if err != nil || fi.Mode().IsRegular() && fi.Size() > 0 {
			keep = append(keep, p)
		}
	}
	return keep
}
