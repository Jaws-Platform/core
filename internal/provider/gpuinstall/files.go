package gpuinstall

import (
	"crypto/rand"
	"errors"
	"io"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func private(info os.FileInfo) bool {
	if info == nil || info.Mode().Perm()&0077 != 0 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid() && (info.IsDir() || st.Nlink == 1)
}

func read(dir *os.File, name string, max int64) ([]byte, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, os.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, invalid
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !private(info) || info.Size() < 1 || info.Size() > max {
		return nil, invalid
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, invalid
	}
	return data, nil
}

// ReadRoot accepts a public verification key. It must not be writable by
// other users, redirect to another file, block on a pipe or grow unbounded.
func ReadRoot(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, invalid
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Size() != 32 {
		return nil, invalid
	}
	raw, err := io.ReadAll(io.LimitReader(f, 33))
	if err != nil || len(raw) != 32 {
		return nil, invalid
	}
	return raw, nil
}

func privateDir(path string) (*os.File, error) {
	d, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, invalid
	}
	info, err := d.Stat()
	if err != nil || !info.IsDir() || !private(info) {
		d.Close()
		return nil, invalid
	}
	return d, nil
}

// Creation, cleanup and rename must all use the directory we checked, even
// if an ancestor is moved during publication. Never follow a replacement.
func publish(parent *os.File, dest string, files map[string][]byte) error {
	p := int(parent.Fd())
	tmp := ".gpu-install-" + rand.Text()
	if err := unix.Mkdirat(p, tmp, 0700); err != nil {
		return invalid
	}
	fd, err := unix.Openat(p, tmp, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		_ = unix.Unlinkat(p, tmp, unix.AT_REMOVEDIR)
		return invalid
	}
	defer unix.Close(fd)
	published := false
	defer func() {
		if !published {
			for name := range files {
				_ = unix.Unlinkat(fd, name, 0)
			}
			_ = unix.Unlinkat(p, tmp, unix.AT_REMOVEDIR)
		}
	}()
	for name, data := range files {
		mode := uint32(0400)
		if name == "checker" {
			mode = 0500
		}
		n, err := unix.Openat(fd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, mode)
		if err != nil {
			return invalid
		}
		f := os.NewFile(uintptr(n), name)
		_, err = f.Write(data)
		if errors.Join(err, f.Chmod(os.FileMode(mode)), f.Sync(), f.Close()) != nil {
			return invalid
		}
	}
	if err = unix.Fsync(fd); err != nil {
		return invalid
	}
	if err = renameExclusive(p, tmp, dest); err != nil {
		return err
	}
	published = true
	if err = unix.Fsync(p); err != nil {
		return errors.New("directory visible but durability unconfirmed")
	}
	return nil
}
