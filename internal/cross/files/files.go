// Package files makes links for cross-seeding. It runs as root inside folders
// that torrent clients can change, so every path is opened one step at a time,
// below the storage root, and never through a symlink.
package files

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const (
	Hardlink = "hardlink"
	Reflink  = "reflink"

	maxFiles = 20000
	maxDepth = 16
)

// Root is one storage root. Everything is opened through it, so source and
// target share one mount, which hardlinks need.
type Root struct{ fd int }

func Open(dir string) (*Root, error) {
	fd, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	return &Root{fd}, nil
}

func (r *Root) Close() { unix.Close(r.fd) }

func openat(dir int, rel string, flags int) (int, error) {
	flags |= unix.O_CLOEXEC | unix.O_NOFOLLOW
	if flags&unix.O_PATH == 0 {
		flags |= unix.O_NONBLOCK // a planted pipe must not hang us
	}
	how := &unix.OpenHow{Flags: uint64(flags),
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_XDEV}
	for i := 0; ; i++ {
		fd, err := unix.Openat2(dir, rel, how)
		// Someone renamed a folder meanwhile: look again.
		if err == unix.EAGAIN && i < 10 || err == unix.EINTR {
			continue
		}
		return fd, err
	}
}

// CleanRel accepts a plain relative path.
func CleanRel(p string) bool {
	if p == "" || len(p) > 2048 || !utf8.ValidString(p) || path.Clean(p) != p || strings.HasPrefix(p, "/") {
		return false
	}
	for _, c := range strings.Split(p, "/") {
		if c == "." || c == ".." || len(c) > 255 {
			return false
		}
	}
	return !strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == 0x7f })
}

func stat(fd int) (st unix.Stat_t, err error) { return st, unix.Fstat(fd, &st) }

func isReg(st unix.Stat_t) bool { return st.Mode&unix.S_IFMT == unix.S_IFREG }
func isDir(st unix.Stat_t) bool { return st.Mode&unix.S_IFMT == unix.S_IFDIR }

// Exists reports whether rel is a plain file or folder.
func (r *Root) Exists(rel string) bool {
	if !CleanRel(rel) {
		return false
	}
	fd, err := openat(r.fd, rel, unix.O_PATH)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	st, err := stat(fd)
	return err == nil && (isReg(st) || isDir(st))
}

// IsDir reports whether rel is a real folder.
func (r *Root) IsDir(rel string) bool {
	if !CleanRel(rel) {
		return false
	}
	fd, err := openat(r.fd, rel, unix.O_PATH|unix.O_DIRECTORY)
	if err == nil {
		unix.Close(fd)
	}
	return err == nil
}

// File is a regular file in a source. Rel starts with the source's own name.
type File struct {
	Rel  string
	Size int64
}

var errEnough = errors.New("enough")

// List returns the regular files of a source, which may be a single file.
// Links and special files are left out.
func (r *Root) List(rel string, limit int) ([]File, error) {
	if !CleanRel(rel) {
		return nil, unix.EINVAL
	}
	if limit <= 0 || limit > maxFiles {
		limit = maxFiles
	}
	var out []File
	fd, err := openat(r.fd, rel, unix.O_RDONLY)
	if err != nil {
		return nil, err
	}
	err = list(fd, path.Base(rel), 0, limit, &out)
	if err == errEnough {
		err = nil
	}
	return out, err
}

func list(fd int, rel string, depth, limit int, out *[]File) error {
	f := os.NewFile(uintptr(fd), rel)
	defer f.Close()
	st, err := stat(fd)
	if err != nil {
		return err
	}
	if isReg(st) {
		*out = append(*out, File{rel, st.Size})
		if len(*out) >= limit {
			return errEnough
		}
		return nil
	}
	if !isDir(st) || depth >= maxDepth {
		return nil
	}
	es, err := f.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, e := range es {
		if !e.IsDir() && !e.Type().IsRegular() {
			continue
		}
		c, err := openat(fd, e.Name(), unix.O_RDONLY)
		if err != nil {
			continue
		}
		if err := list(c, rel+"/"+e.Name(), depth+1, limit, out); err != nil {
			return err
		}
	}
	return nil
}

// Dir opens a folder for making links in, creating what is missing. Folders
// from index own on belong to uid, the ones before stay the helper's.
func (r *Root) Dir(rel string, own, uid, gid int) (int, error) {
	if !CleanRel(rel) {
		return -1, unix.EINVAL
	}
	fd, err := unix.Dup(r.fd)
	if err != nil {
		return -1, err
	}
	for i, c := range strings.Split(rel, "/") {
		err := unix.Mkdirat(fd, c, 0o755)
		made := err == nil
		if err != nil && err != unix.EEXIST {
			unix.Close(fd)
			return -1, err
		}
		n, err := openat(fd, c, unix.O_RDONLY|unix.O_DIRECTORY)
		unix.Close(fd)
		if err != nil {
			return -1, err
		}
		fd = n
		if made && i >= own {
			if err := unix.Fchown(fd, uid, gid); err != nil {
				unix.Close(fd)
				return -1, err
			}
		}
	}
	return fd, nil
}

var (
	ErrCopied = errors.New("the link takes up its own space")
	errTaken  = errors.New("another file with this name is already there")
)

// link makes name in dir a link to src. It never overwrites and never copies.
// made is false if the link was already there.
func link(kind string, src, dir int, name string, uid, gid int, wait time.Duration) (made bool, err error) {
	s, err := stat(src)
	if err != nil {
		return false, err
	}
	if !isReg(s) {
		return false, errors.New("not a plain file")
	}
	var have unix.Stat_t
	if err := unix.Fstatat(dir, name, &have, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		// A clone cannot be told from another file of that size. The client
		// checks every byte anyway.
		if isReg(have) && have.Size == s.Size && (kind == Reflink || have.Ino == s.Ino && have.Dev == s.Dev) {
			return false, nil
		}
		return false, errTaken
	} else if err != unix.ENOENT {
		return false, err
	}
	if kind == Hardlink {
		// Linking the opened file, so it cannot be swapped in between.
		if err := unix.Linkat(unix.AT_FDCWD, fmt.Sprintf("/proc/self/fd/%d", src), dir, name, unix.AT_SYMLINK_FOLLOW); err != nil {
			return false, err
		}
		if err := unix.Fstatat(dir, name, &have, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return true, err
		}
		if have.Ino != s.Ino || have.Nlink < 2 {
			return true, ErrCopied
		}
		return true, nil
	}
	d, err := unix.Openat(dir, name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return false, err
	}
	defer unix.Close(d)
	for end := time.Now().Add(wait); ; time.Sleep(500 * time.Millisecond) {
		err = unix.IoctlFileClone(d, src)
		// ZFS refuses while the source is still being written out.
		if (err == unix.EAGAIN || err == unix.EBUSY || err == unix.EINTR) && time.Now().Before(end) {
			continue
		}
		break
	}
	if err == nil {
		err = unix.Fchown(d, uid, gid)
	}
	if err != nil {
		return true, err
	}
	if n, err := stat(d); err != nil || n.Size != s.Size {
		return true, errors.New("the source changed while it was linked")
	}
	if yes, ok := shared(d); ok && !yes {
		return true, ErrCopied
	}
	return true, nil
}

// Test really links src into the folder dir and removes the link again.
func (r *Root) Test(kind, src string, dir int, uid, gid int) error {
	fd, err := openat(r.fd, src, unix.O_RDONLY)
	if err != nil {
		return Why(err)
	}
	defer unix.Close(fd)
	const name = ".tim-link-test"
	unix.Unlinkat(dir, name, 0)
	_, err = link(kind, fd, dir, name, uid, gid, 20*time.Second)
	unix.Unlinkat(dir, name, 0)
	return Why(err)
}

// Pair is one link to make: From below the storage root, To below the folder.
type Pair struct{ From, To string }

// LinkAll makes every link or none: after a failure, what it made is removed.
func (r *Root) LinkAll(kind string, dir int, pairs []Pair, uid, gid int) error {
	type made struct {
		dir  int
		name string
	}
	var done []made
	fail := func(err error) error {
		for _, x := range done {
			unix.Unlinkat(x.dir, x.name, 0)
		}
		return err
	}
	base := &Root{dir}
	dirs := map[string]int{}
	defer func() {
		for _, d := range dirs {
			unix.Close(d)
		}
	}()
	for _, p := range pairs {
		if !CleanRel(p.From) || !CleanRel(p.To) {
			return fail(errors.New("a file name is not valid"))
		}
		parent := path.Dir(p.To)
		d, ok := dirs[parent]
		if !ok {
			var err error
			if parent == "." {
				d, err = unix.Dup(dir)
			} else {
				d, err = base.Dir(parent, 0, uid, gid)
			}
			if err != nil {
				return fail(Why(err))
			}
			dirs[parent] = d
		}
		src, err := openat(r.fd, p.From, unix.O_RDONLY)
		if err != nil {
			return fail(Why(err))
		}
		ok, err = link(kind, src, d, path.Base(p.To), uid, gid, 20*time.Second)
		unix.Close(src)
		if ok {
			done = append(done, made{d, path.Base(p.To)})
		}
		if err != nil {
			return fail(Why(err))
		}
	}
	return nil
}

// shared asks whether another file uses the same blocks. ok=false: the file
// system cannot say (ZFS), or not for a file this small.
func shared(fd int) (yes, ok bool) {
	const n = 64
	type extent struct {
		logical, physical, length, r1, r2 uint64
		flags, r3, r4, r5                 uint32
	}
	m := struct {
		start, length        uint64
		flags, mapped, count uint32
		reserved             uint32
		ext                  [n]extent
	}{length: ^uint64(0), flags: 1, count: n}
	if err := fiemap(fd, &m); err != nil || m.mapped == 0 {
		return false, false
	}
	const unknown, delayed, inline, isShared = 0x2, 0x4, 0x200, 0x2000
	for _, x := range m.ext[:m.mapped] {
		if x.flags&(unknown|delayed|inline) != 0 {
			return false, false
		}
		if x.flags&isShared == 0 {
			return false, true
		}
	}
	return true, true
}

// Shared is for tests.
func Shared(name string) (yes, ok bool) {
	f, err := os.Open(name)
	if err != nil {
		return false, false
	}
	defer f.Close()
	return shared(int(f.Fd()))
}

// Why turns an error into words, without any path.
func Why(err error) error {
	if err == nil {
		return nil
	}
	for _, c := range []struct {
		is   error
		text string
	}{
		{unix.EXDEV, "both places are not on the same file system or mount"},
		{unix.EOPNOTSUPP, "the file system does not support it, or it is switched off"},
		{unix.ENOTTY, "the file system does not support it"},
		{unix.EINVAL, "the file system refused it"},
		{unix.EPERM, "it is not permitted"},
		{unix.EACCES, "it is not permitted"},
		{unix.EMLINK, "the file already has too many links"},
		{unix.EAGAIN, "the file is still being written"},
		{unix.ENOSPC, "the disk is full"},
		{unix.ELOOP, "a symlink is in the way"},
		{unix.ENOENT, "the source is gone"},
		{unix.ENOTDIR, "something that is not a folder is in the way"},
		{unix.ENOSYS, "this kernel is too old"},
	} {
		if errors.Is(err, c.is) {
			return errors.New(c.text)
		}
	}
	return err
}

// Unsupported explains a failed test.
func Unsupported(kind, storage string, err error) error {
	if err == nil {
		return nil
	}
	other := "Choose hardlinks for this silo, or turn reflinks on"
	if kind == Hardlink {
		other = "Choose reflinks for this silo"
	}
	return fmt.Errorf("%ss do not work on storage %q: %v. %s. Nothing was searched, because no match could be added without a full copy", kind, storage, err, other)
}

// ReadAll reads a plain file below root, up to limit bytes.
func ReadAll(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > limit {
		return nil, errors.New("not a plain file, or too large")
	}
	return io.ReadAll(io.LimitReader(f, limit))
}
