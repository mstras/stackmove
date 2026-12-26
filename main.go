// stackmove moves Docker Compose stacks, with their data, to another server.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const usage = `stackmove moves your Docker Compose stacks and their data to a new server,
packs them into one file, moves their storage to another drive, and clears out
what you don't use.

  sudo stackmove              open the step-by-step page in a browser
  sudo stackmove scan         list what would move (add --json for everything)
  sudo stackmove rollback     after a move, start your apps on the old server again
  stackmove --demo            try the page with sample data; touches nothing
  stackmove version

Options:
`

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "stackmove: "+err.Error())
		os.Exit(1)
	}
}

func run() error {
	fl := flag.NewFlagSet("stackmove", flag.ExitOnError)
	listen := fl.String("listen", "", "address and port for the page (default: this server's private address, port 7766)")
	demo := fl.Bool("demo", false, "use sample data")
	dir := fl.String("data", remoteDir, "where stackmove keeps its key, progress and database backups")
	asJSON := fl.Bool("json", false, "with scan: print JSON")
	force := fl.Bool("skip-new-server", false, "with rollback: don't contact the new server. Make sure it's off first")
	fl.Usage = func() { fmt.Fprint(os.Stderr, usage); fl.PrintDefaults() }
	args := os.Args[1:]
	verb := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		verb, args = args[0], args[1:]
	}
	fl.Parse(args)
	if fl.NArg() > 0 {
		return fmt.Errorf("unknown option %q. Try stackmove --help", fl.Arg(0))
	}
	switch verb {
	case "version":
		fmt.Println("stackmove", version)
		return nil
	case "help":
		fl.Usage()
		return nil
	case "", "scan", "rollback":
	default:
		return fmt.Errorf("unknown command %q. Try stackmove --help", verb)
	}
	if !*demo && os.Geteuid() != 0 {
		return errors.New("needs root to read your apps' files. Run it again with sudo")
	}
	if verb == "scan" {
		return printScan(*asJSON)
	}
	if *demo {
		*dir = ""
	} else {
		if err := os.MkdirAll(*dir, 0o700); err != nil {
			return err
		}
		// Two copies running at once could fight over the same move.
		lock, err := os.OpenFile(*dir+"/lock", os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return err
		}
		defer lock.Close()
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			return errors.New("already running on this server. Use the link it printed, or stop it first")
		}
	}
	e, err := newEngine(*dir, *demo)
	if err != nil {
		return err
	}
	if verb == "rollback" {
		return rollbackCLI(e, *force)
	}
	return serve(e, *listen)
}

func serve(e *engine, listen string) error {
	ip, public := lanIP(), hasPublicIP()
	addr := listen
	if addr == "" {
		if addr = "0.0.0.0:7766"; public {
			addr = "127.0.0.1:7766"
		}
	}
	l, err := net.Listen("tcp4", addr)
	if err != nil {
		return fmt.Errorf("can't open %s: %w. Pick another with --listen", addr, err)
	}
	key := newKey()
	a := l.Addr().(*net.TCPAddr)
	host := a.IP.String()
	if a.IP.IsUnspecified() {
		if host = ip; host == "" {
			host = "localhost"
		}
	}
	fmt.Printf("\n  stackmove %s is ready. Open this on any device on your network:\n\n    http://%s:%d/?key=%s\n\n", version, host, a.Port, key)
	if a.IP.IsLoopback() && !e.s.Demo {
		fmt.Printf("  For safety, the page is only open to this server itself.\n  From your computer, run this first, then open the link:\n\n    ssh -L %d:localhost:%d <you>@<this server>\n\n", a.Port, a.Port)
	}
	fmt.Print("  You can close the browser at any time. Keep this running until the move is done.\n  Press Ctrl+C to quit.\n\n")
	sig := make(chan os.Signal, 4)
	// Closing the terminal must not stop a move that is under way.
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGPIPE)
	srv := newServer(e.handler(key))
	go srv.Serve(l)
	e.Recover()
	var asked time.Time
	for s := range sig {
		if s == syscall.SIGHUP || s == syscall.SIGPIPE {
			continue
		}
		e.mu.Lock()
		busy := e.s.Job != nil && e.s.Job.Running
		e.mu.Unlock()
		if busy && s == syscall.SIGINT && time.Since(asked) > 10*time.Second {
			asked = time.Now()
			fmt.Println("\n  Something is still running. Press Ctrl+C again to stop it.")
			continue
		}
		break
	}
	e.Cancel()
	for i := 0; i < 100; i++ {
		e.mu.Lock()
		busy := e.s.Job != nil && e.s.Job.Running
		e.mu.Unlock()
		if !busy {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	ctx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	srv.Shutdown(ctx)
	return nil
}

// hasPublicIP is true on a rented server, where the page must not be open to everyone.
func hasPublicIP() bool {
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := n.IP.To4()
		if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip[0] == 100 && ip[1]&0xc0 == 64 {
			continue
		}
		return true
	}
	return false
}

func printScan(asJSON bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT)
	defer stop()
	sc, err := doScan(ctx)
	if err != nil {
		return err
	}
	for i, p := range sc.Places {
		sc.Places[i].Size = measure(ctx, sourceOf(sc, p))
	}
	e := &engine{}
	e.s.Scan, e.s.Job = sc, &Job{}
	if err := e.lookInside(ctx, sc, &jobCtl{e: e}); err != nil {
		return err
	}
	if asJSON {
		for n, v := range sc.Volumes {
			v.Labels = nil
			sc.Volumes[n] = v
		}
		x := json.NewEncoder(os.Stdout)
		x.SetIndent("", "  ")
		return x.Encode(sc)
	}
	w := bufio.NewWriter(os.Stdout)
	defer w.Flush()
	n := 0
	for _, s := range sc.Stacks {
		n += len(s.Containers)
	}
	fmt.Fprintf(w, "%s: %d stacks, %d containers\n\nData to copy\n", sc.Host, len(sc.Stacks), n)
	var total int64
	for _, g := range groups(sc) {
		total += g.Size
		fmt.Fprintf(w, "  %9s  %s", human(g.Size), g.Path)
		if len(g.Places) > 1 {
			fmt.Fprintf(w, " (%d)", len(g.Places))
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "  %9s  in total\n\nStacks\n", human(total))
	for _, s := range startOrder(sc.Stacks) {
		mark := " "
		if !s.Movable {
			mark = "!"
		}
		fmt.Fprintf(w, "  %s %-24s %d container(s)  %s\n", mark, s.Name, len(s.Containers), s.Dir)
	}
	if len(sc.Issues) > 0 {
		fmt.Fprintln(w, "\nWorth knowing")
	}
	for _, i := range sc.Issues {
		t := i.Title
		if i.Stack != "" {
			t = i.Stack + ": " + t
		}
		fmt.Fprintf(w, "  - %s\n    %s\n", t, i.Fix)
	}
	return nil
}

func rollbackCLI(e *engine, force bool) error {
	if err := e.Rollback(force); err != nil {
		return err
	}
	last := ""
	for {
		s := e.copyState()
		for _, x := range s.Job.Steps {
			if x.State == "doing" {
				if l := x.Name + ": " + s.Job.Now; l != last && s.Job.Now != "" {
					fmt.Println(l)
					last = l
				}
			}
		}
		if !s.Job.Running {
			if s.Job.Error != "" {
				return errors.New(s.Job.Error)
			}
			fmt.Println("Your apps are running on this server again.")
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
}
