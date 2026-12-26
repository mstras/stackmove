package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A bundle is an ordinary tar file, optionally gzipped and locked:
//
//	manifest.json   what is inside
//	data/<n>/...    one folder, file or volume, numbered as in the manifest
//	images/<n>      "docker save" output, cut into pieces
//	end.json        a checksum of everything before it

const bundleVersion = 1

type Manifest struct {
	Version int       `json:"version"`
	ID      string    `json:"id"`
	Made    time.Time `json:"made"`
	Scan    *Scan     `json:"scan"`
	Picked  []string  `json:"picked"`
	Units   []Place   `json:"units"`  // data/<n>, in order
	Images  []Image   `json:"images"` // every app version the stacks run
	Size    int64     `json:"size"`
}

type Image struct {
	Name   string `json:"name"`
	Digest string `json:"digest,omitempty"` // where to download exactly this version
	Tag    string `json:"tag,omitempty"`    // its name inside the bundle, when included
}

// ---- lock: AES-256-GCM in 1 MB blocks, with the last block marked

var lockMagic = []byte("stackmove-locked-1\n")

const (
	lockBlock = 1 << 20
	lockIter  = 600_000
)

func lockCipher(password string, salt []byte) (cipher.AEAD, error) {
	k, err := pbkdf2.Key(sha256.New, password, salt, lockIter, 32)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func lockNonce(n uint64, last bool) []byte {
	b := make([]byte, 12)
	binary.BigEndian.PutUint64(b[3:], n)
	if last {
		b[11] = 1
	}
	return b
}

type lockWriter struct {
	w   io.Writer
	a   cipher.AEAD
	buf []byte
	n   uint64
}

func newLockWriter(w io.Writer, password string) (*lockWriter, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	a, err := lockCipher(password, salt)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(append(append([]byte{}, lockMagic...), salt...)); err != nil {
		return nil, err
	}
	return &lockWriter{w: w, a: a, buf: make([]byte, 0, lockBlock)}, nil
}

func (l *lockWriter) flush(last bool) error {
	_, err := l.w.Write(l.a.Seal(nil, lockNonce(l.n, last), l.buf, nil))
	l.n++
	l.buf = l.buf[:0]
	return err
}

func (l *lockWriter) Write(p []byte) (int, error) {
	t := len(p)
	for len(p) > 0 {
		if len(l.buf) == lockBlock {
			if err := l.flush(false); err != nil {
				return 0, err
			}
		}
		n := min(len(p), lockBlock-len(l.buf))
		l.buf = append(l.buf, p[:n]...)
		p = p[n:]
	}
	return t, nil
}

func (l *lockWriter) Close() error { return l.flush(true) }

var errPassword = errors.New("That password doesn't open this file.")
var errDamaged = errors.New("This file is damaged or incomplete. Copy it across again.")

type lockReader struct {
	r    *bufio.Reader
	a    cipher.AEAD
	buf  []byte
	n    uint64
	done bool
}

func newLockReader(r *bufio.Reader, password string) (*lockReader, error) {
	h := make([]byte, len(lockMagic)+16)
	if _, err := io.ReadFull(r, h); err != nil {
		return nil, errDamaged
	}
	a, err := lockCipher(password, h[len(lockMagic):])
	if err != nil {
		return nil, err
	}
	return &lockReader{r: r, a: a}, nil
}

func (l *lockReader) Read(p []byte) (int, error) {
	for len(l.buf) == 0 {
		if l.done {
			return 0, io.EOF
		}
		b := make([]byte, lockBlock+l.a.Overhead())
		n, err := io.ReadFull(l.r, b)
		if err != nil && err != io.ErrUnexpectedEOF {
			return 0, errDamaged
		}
		_, more := l.r.Peek(1)
		l.done = more != nil
		out, err := l.a.Open(nil, lockNonce(l.n, l.done), b[:n], nil)
		if err != nil {
			if l.n == 0 {
				return 0, errPassword
			}
			return 0, errDamaged
		}
		l.buf = out
		l.n++
	}
	n := copy(p, l.buf)
	l.buf = l.buf[n:]
	return n, nil
}

// ---- writing

type bundleWriter struct {
	t     *tar.Writer
	sum   hash.Hash
	close []func() error
	ctx   context.Context
	tick  func(int64)
	buf   []byte
}

func newBundleWriter(ctx context.Context, f io.Writer, password string, compress bool, tick func(int64)) (*bundleWriter, error) {
	b := &bundleWriter{sum: sha256.New(), ctx: ctx, tick: tick, buf: make([]byte, 1<<20)}
	bw := bufio.NewWriterSize(f, 1<<20)
	var w io.Writer = bw
	b.close = append(b.close, bw.Flush)
	if password != "" {
		l, err := newLockWriter(w, password)
		if err != nil {
			return nil, err
		}
		w = l
		b.close = append(b.close, l.Close)
	}
	if compress {
		z, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		w = z
		b.close = append(b.close, z.Close)
	}
	b.t = tar.NewWriter(w)
	b.close = append(b.close, b.t.Close)
	return b, nil
}

func (b *bundleWriter) header(h *tar.Header) error {
	h.Format = tar.FormatPAX
	sumHeader(b.sum, h)
	return b.t.WriteHeader(h)
}

func sumHeader(s hash.Hash, h *tar.Header) {
	fmt.Fprintf(s, "%q %d %q %d %d %d %o\n", h.Name, h.Typeflag, h.Linkname, h.Size, h.Uid, h.Gid, h.Mode)
	var k []string
	for n := range h.PAXRecords {
		if strings.HasPrefix(n, xattrPrefix) {
			k = append(k, n)
		}
	}
	sort.Strings(k)
	for _, n := range k {
		fmt.Fprintf(s, "%q=%q\n", n, h.PAXRecords[n])
	}
}

func (b *bundleWriter) bytes(name string, p []byte) error {
	if err := b.header(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(p)), Typeflag: tar.TypeReg, ModTime: time.Now()}); err != nil {
		return err
	}
	b.sum.Write(p)
	_, err := b.t.Write(p)
	return err
}

func (b *bundleWriter) finish() error {
	p, _ := json.Marshal(map[string]string{"sha256": hex.EncodeToString(b.sum.Sum(nil))})
	if err := b.bytes("end.json", p); err != nil {
		return err
	}
	for i := len(b.close) - 1; i >= 0; i-- {
		if err := b.close[i](); err != nil {
			return err
		}
	}
	return nil
}

const xattrPrefix = "SCHILY.xattr."

func readXattrs(p string) map[string]string {
	n, err := syscall.Listxattr(p, nil)
	if err != nil || n <= 0 {
		return nil
	}
	l := make([]byte, n)
	if n, err = syscall.Listxattr(p, l); err != nil {
		return nil
	}
	out := map[string]string{}
	for _, k := range strings.Split(strings.TrimRight(string(l[:n]), "\x00"), "\x00") {
		if k == "" || k == "security.selinux" {
			continue
		}
		if n, err := syscall.Getxattr(p, k, nil); err == nil && n >= 0 {
			v := make([]byte, n)
			if n, err = syscall.Getxattr(p, k, v[:]); err == nil {
				out[xattrPrefix+k] = string(v[:n])
			}
		}
	}
	return out
}

// tree adds a file or a whole folder, with owners, permissions, links and
// extended attributes.
func (b *bundleWriter) tree(root, name string) error {
	links := map[[2]uint64]string{}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if b.ctx.Err() != nil {
			return b.ctx.Err()
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if p == root { // the root itself may be a link to the real folder
			if fi, err = os.Stat(p); err != nil {
				return err
			}
		}
		rel, _ := filepath.Rel(root, p)
		link := ""
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		case fi.Mode()&(os.ModeSocket|os.ModeDevice) != 0:
			return nil // made afresh by the app that uses it
		}
		h, err := tar.FileInfoHeader(fi, link)
		if err != nil {
			return err
		}
		st := fi.Sys().(*syscall.Stat_t)
		h.Name, h.Uname, h.Gname = path.Join(name, rel), "", ""
		h.AccessTime, h.ChangeTime = time.Time{}, time.Time{}
		if fi.IsDir() {
			h.Name += "/"
		}
		if link == "" {
			h.PAXRecords = readXattrs(p)
		}
		if fi.Mode().IsRegular() && st.Nlink > 1 {
			k := [2]uint64{uint64(st.Dev), st.Ino}
			if first, ok := links[k]; ok {
				h.Typeflag, h.Linkname, h.Size, h.PAXRecords = tar.TypeLink, first, 0, nil
			} else {
				links[k] = h.Name
			}
		}
		if h.Typeflag != tar.TypeReg {
			return b.header(h)
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := b.header(h); err != nil {
			return err
		}
		return b.copy(io.LimitReader(f, h.Size), h.Size, p)
	})
}

func (b *bundleWriter) copy(r io.Reader, size int64, what string) error {
	var got int64
	for {
		if b.ctx.Err() != nil {
			return b.ctx.Err()
		}
		n, err := r.Read(b.buf)
		if n > 0 {
			b.sum.Write(b.buf[:n])
			if _, err := b.t.Write(b.buf[:n]); err != nil {
				return err
			}
			got += int64(n)
			b.tick(int64(n))
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if got != size {
		return fmt.Errorf("%s changed while it was being packed. Something is still writing to it. Try again.", what)
	}
	return nil
}

// stream stores data whose length isn't known yet, in pieces.
func (b *bundleWriter) stream(name string, r io.Reader) error {
	p := make([]byte, 16<<20)
	for i := 0; ; i++ {
		if b.ctx.Err() != nil {
			return b.ctx.Err()
		}
		n, err := io.ReadFull(r, p)
		if n > 0 {
			if e := b.bytes(fmt.Sprintf("%s/%06d", name, i), p[:n]); e != nil {
				return e
			}
			b.tick(int64(n))
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// ---- reading

type bundleReader struct {
	f      *os.File
	t      *tar.Reader
	sum    hash.Hash
	Man    *Manifest
	Locked bool
	read   *countReader
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

var errNeedPassword = errors.New("This file is locked. Enter its password.")

func openBundle(name, password string) (*bundleReader, error) {
	f, err := os.Open(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("There's no file at %s.", name)
		}
		return nil, err
	}
	b := &bundleReader{f: f, sum: sha256.New()}
	b.read = &countReader{r: f}
	ok := false
	defer func() {
		if !ok {
			f.Close()
		}
	}()
	r := bufio.NewReaderSize(b.read, 1<<20)
	if h, _ := r.Peek(len(lockMagic)); string(h) == string(lockMagic) {
		b.Locked = true
		if password == "" {
			return nil, errNeedPassword
		}
		l, err := newLockReader(r, password)
		if err != nil {
			return nil, err
		}
		r = bufio.NewReaderSize(l, 1<<20)
		if _, err := r.Peek(1); err != nil {
			return nil, err
		}
	}
	var in io.Reader = r
	if h, _ := r.Peek(2); len(h) == 2 && h[0] == 0x1f && h[1] == 0x8b {
		z, err := gzip.NewReader(r)
		if err != nil {
			return nil, errDamaged
		}
		in = z
	}
	b.t = tar.NewReader(in)
	h, err := b.next()
	if err != nil || h.Name != "manifest.json" || h.Size > 64<<20 {
		return nil, errors.New("This isn't a file made by stackmove.")
	}
	p, err := io.ReadAll(b.body())
	if err != nil {
		return nil, errDamaged
	}
	b.Man = &Manifest{}
	if err := json.Unmarshal(p, b.Man); err != nil || b.Man.Scan == nil {
		return nil, errDamaged
	}
	if b.Man.Version > bundleVersion {
		return nil, errors.New("This file was made by a newer stackmove. Download the latest version on this server.")
	}
	ok = true
	return b, nil
}

func (b *bundleReader) next() (*tar.Header, error) {
	h, err := b.t.Next()
	if err != nil {
		return nil, err
	}
	if h.Name != "end.json" {
		sumHeader(b.sum, h)
	}
	return h, nil
}

func (b *bundleReader) body() io.Reader { return io.TeeReader(b.t, b.sum) }

func (b *bundleReader) Close() { b.f.Close() }

// unpackTo writes entries below root. os.Root keeps a hostile file from
// writing anywhere else.
type unpackTo struct {
	root *os.Root
	dirs []*tar.Header
	base string // "data/3"
	file bool
	name string // for a single file: its name inside root
}

func openUnpack(dst, base string, file bool) (*unpackTo, error) {
	u := &unpackTo{base: base, file: file}
	dir := dst
	if file {
		dir, u.name = path.Split(dst)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(dir)
	u.root = r
	return u, err
}

func (u *unpackTo) rel(name string) (string, error) {
	r := strings.TrimPrefix(strings.TrimSuffix(name, "/"), u.base)
	r = strings.TrimPrefix(r, "/")
	if u.file {
		if r != "" {
			return "", errDamaged
		}
		return u.name, nil
	}
	if r == "" {
		return ".", nil
	}
	if !filepath.IsLocal(r) {
		return "", errDamaged
	}
	return r, nil
}

func (u *unpackTo) entry(h *tar.Header, body io.Reader, buf []byte) error {
	n, err := u.rel(h.Name)
	if err != nil {
		return err
	}
	if h.Typeflag != tar.TypeDir && n != "." {
		if err := u.root.Remove(n); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	switch h.Typeflag {
	case tar.TypeDir:
		if n != "." {
			if fi, err := u.root.Lstat(n); err == nil && !fi.IsDir() {
				if err := u.root.Remove(n); err != nil {
					return err
				}
			}
			if err := u.root.MkdirAll(n, 0o700); err != nil {
				return err
			}
		}
		u.dirs = append(u.dirs, h)
		return nil
	case tar.TypeSymlink:
		if err := u.root.Symlink(h.Linkname, n); err != nil {
			return err
		}
		return u.root.Lchown(n, h.Uid, h.Gid)
	case tar.TypeLink:
		o, err := u.rel(h.Linkname)
		if err != nil {
			return err
		}
		return u.root.Link(o, n)
	case tar.TypeFifo:
		d, err := u.root.Open(path.Dir(n))
		if err != nil {
			return err
		}
		defer d.Close()
		if err := syscall.Mkfifo(fmt.Sprintf("/proc/self/fd/%d/%s", d.Fd(), path.Base(n)), uint32(h.Mode)); err != nil {
			return err
		}
		return u.root.Lchown(n, h.Uid, h.Gid)
	case tar.TypeReg:
		f, err := u.root.OpenFile(n, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if err := copySparse(f, body, h.Size, buf); err != nil {
			f.Close()
			return err
		}
		if err := finishFile(f, h); err != nil {
			f.Close()
			return err
		}
		return f.Close()
	}
	return errDamaged
}

// copySparse leaves holes for long runs of zeros, as database and disk image
// files often have.
func copySparse(f *os.File, r io.Reader, size int64, buf []byte) error {
	var at int64
	for at < size {
		n, err := io.ReadFull(r, buf[:min(int64(len(buf)), size-at)])
		if err != nil {
			return errDamaged
		}
		if n < 4096 || !zeros(buf[:n]) {
			if _, err := f.WriteAt(buf[:n], at); err != nil {
				return err
			}
		}
		at += int64(n)
	}
	return f.Truncate(size)
}

func zeros(p []byte) bool {
	for _, c := range p {
		if c != 0 {
			return false
		}
	}
	return true
}

// finishFile sets owner first, because changing it clears other settings.
func finishFile(f *os.File, h *tar.Header) error {
	if err := f.Chown(h.Uid, h.Gid); err != nil {
		return err
	}
	if err := f.Chmod(h.FileInfo().Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky)); err != nil {
		return err
	}
	self := fmt.Sprintf("/proc/self/fd/%d", f.Fd())
	for k, v := range h.PAXRecords {
		if n, ok := strings.CutPrefix(k, xattrPrefix); ok {
			if err := syscall.Setxattr(self, n, []byte(v), 0); err != nil && !errors.Is(err, syscall.ENOTSUP) {
				return fmt.Errorf("%s: %w", n, err)
			}
		}
	}
	return os.Chtimes(self, h.ModTime, h.ModTime)
}

// done settles folders last, so writing into them doesn't change their dates.
func (u *unpackTo) done() error {
	defer u.root.Close()
	for i := len(u.dirs) - 1; i >= 0; i-- {
		n, err := u.rel(u.dirs[i].Name)
		if err != nil {
			return err
		}
		d, err := u.root.Open(n)
		if err != nil {
			return err
		}
		err = finishFile(d, u.dirs[i])
		d.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// unit reads the number from "data/3/x".
func unitOf(name string) (int, bool) {
	p := strings.SplitN(name, "/", 3)
	if len(p) < 2 || p[0] != "data" {
		return 0, false
	}
	n, err := strconv.Atoi(p[1])
	return n, err == nil
}
