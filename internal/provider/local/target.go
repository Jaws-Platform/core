package local

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/Jaws-Platform/core/internal/artifact"
	"github.com/Jaws-Platform/core/internal/workload/site"
	"golang.org/x/sys/unix"
)

func realPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

func within(file, dir string) bool {
	relative, err := filepath.Rel(dir, file)
	return err == nil && filepath.IsLocal(relative)
}

// CheckRecordLocation keeps a trusted operator record outside all content trees.
func CheckRecordLocation(path, label string, trees ...string) error {
	parent, err := realPath(filepath.Dir(path))
	if err != nil {
		return err
	}
	receipt := filepath.Join(parent, filepath.Base(path))
	if info, err := os.Lstat(receipt); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s must be a regular file", label)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, dir := range trees {
		resolved, err := realPath(dir)
		if err != nil {
			return err
		}
		if within(receipt, resolved) {
			return fmt.Errorf("keep the %s outside the target and artifact", label)
		}
	}
	return nil
}

func OpenTarget(targetPath, artifactPath, planPath string, publish bool) (site.Target, error) {
	target, err := realPath(targetPath)
	if err != nil {
		return nil, err
	}
	artifact, err := realPath(artifactPath)
	if err != nil {
		return nil, err
	}
	if target == filepath.Dir(target) || within(artifact, target) || within(target, artifact) {
		return nil, fmt.Errorf("choose separate artifact and local target directories")
	}
	if err := CheckRecordLocation(planPath, "plan", target, artifact); err != nil {
		return nil, err
	}
	f, err := openAt(unix.AT_FDCWD, target, true)
	if err != nil {
		return nil, err
	}
	lock := unix.LOCK_SH
	if publish {
		lock = unix.LOCK_EX
	}
	if err := unix.Flock(int(f.Fd()), lock); err != nil {
		f.Close()
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	identity := site.Destination{Location: target, ID: fmt.Sprintf("unix:%d:%d", uint64(stat.Dev), stat.Ino)}
	return &targetDirectory{Directory: &Directory{f}, identity: identity}, nil
}

func applyFile(target *os.File, key, previous, staged string) error {
	dir, name, err := parentOf(target, key, staged != "")
	if err != nil {
		return err
	}
	defer dir.Close()
	fd := int(dir.Fd())
	current, err := openAt(fd, name, false)
	var digest string
	if err == nil {
		defer current.Close()
		digest, err = artifact.Hash(current)
		if err != nil {
			return err
		}
		if staged != "" {
			info, err := current.Stat()
			if err != nil {
				return err
			}
			if err = os.Chmod(staged, info.Mode().Perm()); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if digest != previous {
		return fmt.Errorf("target changed at %q; create a fresh preview", key)
	}
	if staged == "" {
		return unix.Unlinkat(fd, name, 0)
	}
	return unix.Renameat(unix.AT_FDCWD, staged, fd, name)
}

type targetDirectory struct {
	*Directory
	identity site.Destination
}

func (t *targetDirectory) Identity() site.Destination { return t.identity }
func (t *targetDirectory) Remove(key, previous string) error {
	return applyFile(t.root, key, previous, "")
}

func (t *targetDirectory) Put(key, previous, digest string, source io.Reader) error {
	staging, err := os.MkdirTemp(filepath.Dir(t.identity.Location), ".jaws-publish-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	staged := filepath.Join(staging, "next")
	f, err := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0666)
	if err != nil {
		return err
	}
	sum, err := artifact.Hash(io.TeeReader(source, f))
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if sum != digest {
		return fmt.Errorf("artifact changed at %q; create a fresh preview", key)
	}
	return applyFile(t.root, key, previous, staged)
}
