package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Issue is something the person should know before moving.
// Level: "block" stops the move, "warn" needs a look, "note" is information.
type Issue struct {
	Level string `json:"level"`
	Stack string `json:"stack,omitempty"`
	Title string `json:"title"`
	Fix   string `json:"fix,omitempty"`
	// Action is something stackmove can do about it: "save" writes settings to a file.
	Action string `json:"action,omitempty"`
}

type Mount struct {
	Service string `json:"service,omitempty"`
	Source  string `json:"source"`
	Target  string `json:"target"`
}

type AnonVolume struct {
	Name   string `json:"name"`
	Target string `json:"target"`
}

type Container struct {
	ID       string       `json:"id"`
	Name     string       `json:"name"`
	Service  string       `json:"service"`
	Image    string       `json:"image"`
	ImageID  string       `json:"imageId"`
	Running  bool         `json:"running"`
	Restart  string       `json:"restart"`
	Ports    []string     `json:"ports,omitempty"` // "8080/tcp"
	Devices  []string     `json:"devices,omitempty"`
	GPU      bool         `json:"gpu,omitempty"`
	DB       string       `json:"db,omitempty"`
	Mounts   []string     `json:"mounts,omitempty"`  // folders and volume names
	Targets  []string     `json:"targets,omitempty"` // where they appear inside
	Anon     []AnonVolume `json:"anon,omitempty"`
	Networks []string     `json:"networks,omitempty"`
}

type Stack struct {
	Name       string      `json:"name"`
	Dir        string      `json:"dir"`
	Files      []string    `json:"files"`
	EnvFiles   []string    `json:"envFiles,omitempty"`
	Containers []Container `json:"containers"`
	Binds      []string    `json:"binds"`   // folders and files on this server
	Volumes    []string    `json:"volumes"` // Docker volume names
	Config     []Mount     `json:"config,omitempty"`
	Movable    bool        `json:"movable"`
	Suggested  bool        `json:"suggested"`
	Last       bool        `json:"last,omitempty"` // tunnels and proxies start last
	After      []string    `json:"after,omitempty"`
	Missing    []string    `json:"missing,omitempty"` // variables stackmove can save to a file
}

type Place struct {
	Path    string   `json:"path"` // folder, file, or volume name
	Kind    string   `json:"kind"` // folder, file, volume
	Stacks  []string `json:"stacks"`
	Size    int64    `json:"size"` // -1 while being measured
	Network bool     `json:"network,omitempty"`
}

type Volume struct {
	Name    string            `json:"name"`
	Source  string            `json:"source"`
	Labels  map[string]string `json:"labels,omitempty"`
	Device  string            `json:"device,omitempty"`  // the folder it was moved to, if any
	Special bool              `json:"special,omitempty"` // needs a driver or options we don't copy
}

type Network struct {
	Name     string   `json:"name"`
	Owner    string   `json:"owner,omitempty"`
	Driver   string   `json:"driver"`
	Internal bool     `json:"internal,omitempty"`
	Subnets  []string `json:"subnets,omitempty"`
	Static   bool     `json:"static,omitempty"`
}

type Scan struct {
	Host     string             `json:"host"`
	OS       string             `json:"os"`
	Arch     string             `json:"arch"`
	IP       string             `json:"ip"`
	Docker   string             `json:"docker"`
	Stacks   []Stack            `json:"stacks"`
	Loose    []string           `json:"loose,omitempty"`
	Places   []Place            `json:"places"`
	Volumes  map[string]Volume  `json:"volumes"`
	Networks map[string]Network `json:"networks"`
	Issues   []Issue            `json:"issues"`
	Units    []Place            `json:"units,omitempty"` // set when this came from a packed file
	Stores   []Store            `json:"stores,omitempty"`
	Disks    []Disk             `json:"disks,omitempty"`
	At       time.Time          `json:"at"`
}

// Store is one folder or volume the storage tool can move.
type Store struct {
	Path   string   `json:"path"`
	Kind   string   `json:"kind"`
	Stacks []string `json:"stacks,omitempty"`
	Size   int64    `json:"size"`
	Disk   string   `json:"disk"`
	Why    string   `json:"why,omitempty"` // why it can't move to another drive
}

type Disk struct {
	Mount string `json:"mount"`
	Free  int64  `json:"free"`
	Total int64  `json:"total"`
}

// Pack describes a file made on this server.
type Pack struct {
	File   string `json:"file"`
	Size   int64  `json:"size"`
	Locked bool   `json:"locked"`
	Off    bool   `json:"off"` // the apps were left off
}

// Opened describes a file being unpacked on this server.
type Opened struct {
	File   string    `json:"file"`
	ID     string    `json:"id"`
	Made   time.Time `json:"made"`
	Locked bool      `json:"locked"`
}

// Shift is a folder or volume that moved, or is moving, to another drive.
type Shift struct {
	Path   string   `json:"path"`
	Kind   string   `json:"kind"`
	Dest   string   `json:"dest"`
	Old    string   `json:"old"` // where the old copy is
	Size   int64    `json:"size"`
	Stage  string   `json:"stage"` // copying, pointing, done
	Stacks []string `json:"stacks"`
	Files  []string `json:"files,omitempty"` // compose files changed here
}

// Sent is a set of volumes or folders copied to another server.
type Sent struct {
	Items []string `json:"items"`
	Host  string   `json:"host"`
}

type Target struct {
	Host     string  `json:"host"`
	Port     int     `json:"port"`
	Name     string  `json:"name"`
	OS       string  `json:"os"`
	Arch     string  `json:"arch"`
	CPUs     int     `json:"cpus"`
	MemKB    int64   `json:"memKB"`
	Finger   string  `json:"finger"`
	Ready    bool    `json:"ready"`
	Problems []Issue `json:"problems"`
}

// Group is a parent folder shown as one row, with one new location.
type Group struct {
	Path    string   `json:"path"`
	Kind    string   `json:"kind"`
	Places  []string `json:"places"`
	Size    int64    `json:"size"`
	Network bool     `json:"network,omitempty"`
}

type Step struct {
	Name   string `json:"name"`
	State  string `json:"state"` // todo, doing, done, warn, fail
	Detail string `json:"detail,omitempty"`
}

type Job struct {
	Kind    string    `json:"kind"`
	Running bool      `json:"running"`
	Steps   []Step    `json:"steps"`
	Pct     float64   `json:"pct"`
	Rate    string    `json:"rate,omitempty"`
	Now     string    `json:"now,omitempty"`
	Error   string    `json:"error,omitempty"`
	Notes   []string  `json:"notes,omitempty"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended"`
}

type Where struct {
	State string `json:"state"` // old, copying, copied, moving, new, failed
	Note  string `json:"note,omitempty"`
}

type Stopped struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Stack   string `json:"stack"`
	Restart string `json:"restart"`
}

// Record is what roll back needs. It is saved before anything is stopped.
type Record struct {
	At      time.Time `json:"at"`
	Stopped []Stopped `json:"stopped"`
	Started []string  `json:"started"` // stacks created on the new server
}

type State struct {
	Version string            `json:"version"`
	Demo    bool              `json:"demo"`
	Task    string            `json:"task"`  // move, pack, unpack, storage, declutter; empty on the home page
	Phase   string            `json:"phase"` // look, connect, choose, copy, switch, done
	Scan    *Scan             `json:"scan"`
	Target  *Target           `json:"target"`
	Setup   string            `json:"setup"` // command to paste on the new server
	Picked  map[string]bool   `json:"picked"`
	Map     map[string]string `json:"map"`  // old folder -> new folder
	Skip    map[string]bool   `json:"skip"` // folders already on the new server
	Groups  []Group           `json:"groups"`
	Checks  []Issue           `json:"checks"`
	Where   map[string]Where  `json:"where"`
	Copied  time.Time         `json:"copied"`
	Record  *Record           `json:"record"`
	Backups string            `json:"backups,omitempty"`
	Job     *Job              `json:"job"`
	Closed  bool              `json:"closed"`
	Paused  []Stopped         `json:"paused,omitempty"` // apps stopped for a pack or a storage move
	Pack    *Pack             `json:"pack,omitempty"`
	Opened  *Opened           `json:"opened,omitempty"`
	Shift   *Shift            `json:"shift,omitempty"`
	Sent    *Sent             `json:"sent,omitempty"`
	Saved   *Saved            `json:"saved,omitempty"`
	Junk    []Junk            `json:"junk"`
	Looked  bool              `json:"looked,omitempty"`
	Cleared *Cleared          `json:"cleared,omitempty"`
}

// Saved says where a stack's settings were just written.
type Saved struct {
	Stack string `json:"stack"`
	File  string `json:"file"`
}

type store struct {
	mu  sync.Mutex
	dir string // empty in demo mode
	s   State
}

func (t *store) update(f func(*State)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f(&t.s)
}

func (t *store) view() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	b, _ := json.Marshal(t.s)
	return b
}

// copyState returns an independent copy for a job to read.
func (t *store) copyState() State {
	var s State
	json.Unmarshal(t.view(), &s)
	return s
}

func (t *store) save() error {
	if t.dir == "" {
		return nil
	}
	tmp := filepath.Join(t.dir, "state.json.tmp")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(t.view())
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(t.dir, "state.json"))
}

func (t *store) load() {
	b, err := os.ReadFile(filepath.Join(t.dir, "state.json"))
	if err == nil {
		json.Unmarshal(b, &t.s)
	}
	if j := t.s.Job; j != nil && j.Running {
		j.Running = false
		j.Error = "stackmove was closed while this was running. Nothing was deleted. You can start this step again."
		for i := range j.Steps {
			if j.Steps[i].State == "doing" {
				j.Steps[i].State = "fail"
			}
		}
	}
}
