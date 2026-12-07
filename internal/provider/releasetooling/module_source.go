package releasetooling

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
)

const maxModuleBytes = 16 << 20

// ModuleDigest hashes a candidate source tree with the same sorted file
// digest format as the private-bucket release qualification.
func ModuleDigest(dir string) (string, error) {
	return walkModule(dir, func(string, []byte) error { return nil })
}

func snapshotModule(source ModuleSource, bundle *os.Root) error {
	if len(source.Digest) != 64 {
		return errors.New("a reviewed module SHA-256 is required")
	}
	digest, err := walkModule(source.Directory, func(name string, data []byte) error {
		target := path.Join("module", name)
		if err := bundle.MkdirAll(path.Dir(target), 0700); err != nil {
			return err
		}
		return bundle.WriteFile(target, data, 0600)
	})
	if err != nil {
		return err
	}
	if digest != source.Digest {
		return errors.New("module snapshot differs from the reviewed SHA-256")
	}
	return nil
}

func walkModule(dir string, visit func(string, []byte) error) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	var files []string
	fileSystem := root.FS()
	err = fs.WalkDir(fileSystem, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch path.Base(name) {
		case ".git", ".terraform":
			if entry.IsDir() {
				return fs.SkipDir
			}
			return fmt.Errorf("unexpected module metadata %q", name)
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() || strings.ContainsAny(name, "\r\n") ||
			strings.Contains(path.Base(name), ".tfstate") || strings.HasSuffix(name, ".tfplan") {
			return fmt.Errorf("invalid module file %q", name)
		}
		files = append(files, name)
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(files) == 0 {
		return "", errors.New("module source has no files")
	}
	sort.Strings(files)
	total := 0
	tree := sha256.New()
	for _, name := range files {
		file, err := root.Open(name)
		if err != nil {
			return "", err
		}
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			file.Close()
			return "", fmt.Errorf("cannot read regular module file %q", name)
		}
		if info.Size() > int64(maxModuleBytes-total) {
			file.Close()
			return "", errors.New("module source exceeds size limit")
		}
		var body bytes.Buffer
		_, err = io.Copy(&body, io.LimitReader(file, int64(maxModuleBytes-total)+1))
		if err := errors.Join(err, file.Close()); err != nil {
			return "", err
		}
		total += body.Len()
		if total > maxModuleBytes {
			return "", errors.New("module source exceeds size limit")
		}
		sum := sha256.Sum256(body.Bytes())
		fmt.Fprintf(tree, "%x  %s\n", sum, name)
		if err := visit(name, body.Bytes()); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%x", tree.Sum(nil)), nil
}
