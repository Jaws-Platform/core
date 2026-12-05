package local

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Jaws-Platform/core/internal/workload/site"
	"golang.org/x/sys/unix"
)

type ownershipStore struct{ path string }

// OpenOwnershipStore is used while the caller holds the corresponding target lock.
func OpenOwnershipStore(target site.Destination, artifact, plan string) (site.OwnershipStore, error) {
	parent := filepath.Dir(target.Location)
	name := fmt.Sprintf(".jaws-ownership-%x.json", sha256.Sum256([]byte(target.Location)))
	path := filepath.Join(parent, name)
	if err := CheckRecordLocation(path, "ownership record", target.Location, artifact); err != nil {
		return nil, err
	}
	planParent, err := realPath(filepath.Dir(plan))
	if err != nil {
		return nil, err
	}
	if filepath.Join(planParent, filepath.Base(plan)) == path {
		return nil, fmt.Errorf("choose a plan path separate from the ownership record")
	}
	return &ownershipStore{path: path}, nil
}

func (s *ownershipStore) Location() string { return s.path }

func (s *ownershipStore) Read(ctx context.Context) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	f, err := openAt(unix.AT_FDCWD, s.path, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	data, err := io.ReadAll(f)
	if err := errors.Join(err, f.Close()); err != nil {
		return nil, "", err
	}
	return data, fileRevision(data), nil
}

func (s *ownershipStore) Write(ctx context.Context, data []byte, previous string) (string, error) {
	_, revision, err := s.Read(ctx)
	if err != nil {
		return "", err
	}
	if revision != previous {
		return "", fmt.Errorf("ownership record changed")
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".jaws-ownership-stage-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return "", err
	}
	if err := os.Rename(f.Name(), s.path); err != nil {
		return "", err
	}
	return fileRevision(data), nil
}

func fileRevision(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
