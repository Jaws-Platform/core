// Package local implements site artifact and destination operations on Unix filesystems.
package local

import (
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"github.com/Jaws-Platform/core/internal/artifact"
	"golang.org/x/sys/unix"
)

type Directory struct{ root *os.File }

func (d *Directory) Close() error { return d.root.Close() }
func (d *Directory) Open(key string) (io.ReadCloser, error) {
	parent, name, err := parentOf(d.root, key, false)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	return openAt(int(parent.Fd()), name, false)
}

// Traverse from open directory descriptors. A renamed entry or a symlink cannot
// redirect subsequent opens through an unchecked ancestor.
func openAt(parent int, name string, directory bool) (*os.File, error) {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	if directory {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Openat(parent, name, flags, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	f := os.NewFile(uintptr(fd), name)
	if !directory {
		info, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, err
		}
		if !info.Mode().IsRegular() {
			f.Close()
			return nil, fmt.Errorf("expected a regular file at %q", name)
		}
	}
	return f, nil
}

func openSubdir(root *os.File, dir string, create bool) (*os.File, error) {
	current, err := openAt(int(root.Fd()), ".", true)
	if err != nil {
		return nil, err
	}
	if dir == "." {
		return current, nil
	}
	if err := artifact.ValidateKey(dir); err != nil {
		current.Close()
		return nil, err
	}
	for _, part := range strings.Split(dir, "/") {
		fd := int(current.Fd())
		if create {
			if err := unix.Mkdirat(fd, part, 0777); err != nil && err != unix.EEXIST {
				current.Close()
				return nil, err
			}
		}
		next, err := openAt(fd, part, true)
		current.Close()
		if err != nil {
			return nil, err
		}
		current = next
	}
	return current, nil
}

func (d *Directory) Snapshot() (artifact.Inventory, error) {
	result := artifact.Inventory{}
	// An independent directory stream starts at offset zero on every scan.
	dir, err := openSubdir(d.root, ".", false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return result, walk(dir, "", result)
}

func walk(dir *os.File, prefix string, out artifact.Inventory) error {
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, item := range entries {
		key := prefix + item.Name()
		if err := artifact.ValidateKey(key); err != nil {
			return err
		}
		if !item.IsDir() && !item.Type().IsRegular() {
			return fmt.Errorf("symlink or special file at %q", key)
		}
		file, err := openAt(int(dir.Fd()), item.Name(), item.IsDir())
		if err != nil {
			return err
		}
		if item.IsDir() {
			err = walk(file, key+"/", out)
		} else {
			out[key], err = artifact.Hash(file)
		}
		file.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func OpenBuild(path, directory string) (*Directory, error) {
	if err := artifact.CheckContentPath(directory); err != nil {
		return nil, err
	}
	root, err := openAt(unix.AT_FDCWD, path, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir, err := openSubdir(root, directory, false)
	if err != nil {
		return nil, err
	}
	return &Directory{dir}, nil
}

func parentOf(root *os.File, key string, create bool) (*os.File, string, error) {
	if err := artifact.ValidateKey(key); err != nil {
		return nil, "", err
	}
	parent, err := openSubdir(root, path.Dir(key), create)
	return parent, path.Base(key), err
}
