package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// command starts children in their own session, so closing the terminal
// doesn't stop a move that is under way.
func command(ctx context.Context, name string, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, name, args...)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGTERM) }
	c.WaitDelay = 10 * time.Second
	c.Env = append(os.Environ(), "LC_ALL=C")
	return c
}

type runError struct {
	what   string
	stderr string
	code   int
}

func (e *runError) Error() string {
	t := strings.TrimSpace(e.stderr)
	if i := len(t) - 600; i > 0 {
		t = "…" + t[i:]
	}
	if t == "" {
		t = fmt.Sprintf("%s stopped with code %d", e.what, e.code)
	}
	return t
}

func wrap(ctx context.Context, what string, err error, stderr string) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	code := -1
	var x *exec.ExitError
	if errors.As(err, &x) {
		code = x.ExitCode()
	} else if stderr == "" {
		stderr = err.Error()
	}
	return &runError{what, stderr, code}
}

func local(ctx context.Context, name string, args ...string) (string, error) {
	out, _, err := localBoth(ctx, name, args...)
	return out, err
}

func localBoth(ctx context.Context, name string, args ...string) (string, string, error) {
	c := command(ctx, name, args...)
	var o, e bytes.Buffer
	c.Stdout, c.Stderr = &o, &e
	err := c.Run()
	return o.String(), e.String(), wrap(ctx, name, err, e.String())
}

// q quotes a word for a POSIX shell.
func q(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func qAll(a []string) string {
	out := make([]string, len(a))
	for i, s := range a {
		out[i] = q(s)
	}
	return strings.Join(out, " ")
}

// remote runs commands on the new server over SSH, or here when host is empty.
type remote struct {
	host string
	port int
	dir  string // holds the key and known hosts
}

func (r remote) here() bool { return r.host == "" }

func (r remote) opts() []string {
	return []string{
		"-i", filepath.Join(r.dir, "key"), "-p", strconv.Itoa(r.port),
		"-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes",
		"-o", "UserKnownHostsFile=" + filepath.Join(r.dir, "known_hosts"),
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "ConnectTimeout=8", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=4",
		"-o", "ControlMaster=auto", "-o", "ControlPersist=60",
		"-o", "ControlPath=" + filepath.Join(r.dir, "ssh-%C"),
	}
}

func (r remote) cmd(ctx context.Context, script string) *exec.Cmd {
	if r.here() {
		return command(ctx, "sh", "-c", script)
	}
	return command(ctx, "ssh", append(r.opts(), "root@"+r.host, "LC_ALL=C sh -c "+q(script))...)
}

func (r remote) run(ctx context.Context, script string) (string, error) {
	return r.send(ctx, script, nil)
}

func (r remote) send(ctx context.Context, script string, in io.Reader) (string, error) {
	c := r.cmd(ctx, script)
	var o, e bytes.Buffer
	c.Stdin, c.Stdout, c.Stderr = in, &o, &e
	err := c.Run()
	return o.String(), wrap(ctx, "The command", err, e.String())
}

func (r remote) close() {
	if r.here() {
		return
	}
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	command(ctx, "ssh", append(r.opts(), "-O", "exit", "root@"+r.host)...).Run()
}

// rsync copies src to the same kind of path on the new server.
func (r remote) rsync(ctx context.Context, src, dst string, extra []string, progress func(pct float64, rate string)) (string, error) {
	host := r.host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	args := []string{"-aHAX", "--numeric-ids", "-s", "-e", "ssh " + strings.Join(r.opts(), " ")}
	args = append(args, extra...)
	if progress != nil {
		args = append(args, "--info=progress2", "--no-inc-recursive")
	}
	if r.here() {
		args = append(args, "--", src, dst)
	} else {
		args = append(args, "--", src, "root@"+host+":"+dst)
	}
	c := command(ctx, "rsync", args...)
	var out, e bytes.Buffer
	c.Stderr = &e
	if progress != nil {
		c.Stdout = &progressWriter{f: progress}
	} else {
		c.Stdout = &out
	}
	err := c.Run()
	return out.String(), wrap(ctx, "rsync", err, e.String())
}

type progressWriter struct {
	f   func(float64, string)
	buf []byte
}

func (w *progressWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexAny(w.buf, "\r\n")
		if i < 0 {
			return len(p), nil
		}
		f := strings.Fields(string(w.buf[:i]))
		w.buf = w.buf[i+1:]
		if len(f) >= 3 && strings.HasSuffix(f[1], "%") {
			if n, err := strconv.ParseFloat(strings.TrimSuffix(f[1], "%"), 64); err == nil {
				w.f(n, f[2])
			}
		}
	}
}
