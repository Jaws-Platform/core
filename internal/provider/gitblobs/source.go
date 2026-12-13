// Package gitblobs reads the original tracked bytes at an exact Git commit.
package gitblobs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/Jaws-Platform/core/internal/artifact"
)

var objectID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

type Source struct {
	ctx     context.Context
	root    string
	objects map[string]string
}

func Open(ctx context.Context, root, commit string, paths []string) (*Source, error) {
	if !objectID.MatchString(commit) {
		return nil, fmt.Errorf("mirror source requires an exact, lowercase Git commit ID")
	}
	source := &Source{ctx: ctx, root: root, objects: map[string]string{}}
	verified, err := source.git("rev-parse", "--verify", commit+"^{commit}").Output()
	if err != nil || strings.TrimSpace(string(verified)) != commit {
		return nil, fmt.Errorf("reviewed source commit %s is unavailable", commit)
	}
	listing, err := source.git("ls-tree", "-rz", "--full-tree", commit).Output()
	if err != nil {
		return nil, fmt.Errorf("read source tree: %w", err)
	}
	for _, raw := range bytes.Split(bytes.TrimSuffix(listing, []byte{0}), []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		desc, entry, found := strings.Cut(string(raw), "\t")
		if !found {
			return nil, fmt.Errorf("unexpected Git source tree entry")
		}
		if slices.ContainsFunc(paths, func(p string) bool { return strings.HasPrefix(p, entry+"/") }) {
			return nil, fmt.Errorf("selected Git directory traverses non-directory %q", entry)
		}
		if !slices.ContainsFunc(paths, func(p string) bool { return strings.HasPrefix(entry, p) }) {
			continue
		}
		if err := artifact.CheckContentPath(entry); err != nil {
			return nil, err
		}
		if err := artifact.ValidateKey(entry); err != nil {
			return nil, err
		}
		fields := strings.Fields(desc)
		if len(fields) != 3 || fields[1] != "blob" ||
			(fields[0] != "100644" && fields[0] != "100755") || !objectID.MatchString(fields[2]) {
			return nil, fmt.Errorf("selected Git path %q must be a regular file inside a selected directory", entry)
		}
		source.objects[entry] = fields[2]
	}
	return source, nil
}

func (s *Source) git(args ...string) *exec.Cmd {
	return exec.CommandContext(s.ctx, "git", append([]string{"--no-replace-objects", "-C", s.root}, args...)...)
}

func (s *Source) Open(key string) (io.ReadCloser, error) {
	id, ok := s.objects[key]
	if !ok {
		return nil, fmt.Errorf("key %q is outside the committed mirror files", key)
	}
	reader, writer := io.Pipe()
	cmd := s.git("cat-file", "blob", id)
	cmd.Stdout = writer
	go func() { _ = writer.CloseWithError(cmd.Run()) }()
	return reader, nil
}

func (s *Source) Inventory() (artifact.Inventory, error) {
	files := make(artifact.Inventory, len(s.objects))
	for key := range s.objects {
		blob, err := s.Open(key)
		if err != nil {
			return nil, err
		}
		digest, err := artifact.Hash(blob)
		_ = blob.Close()
		if err != nil {
			return nil, fmt.Errorf("hash committed key %q: %w", key, err)
		}
		files[key] = digest
	}
	return files, nil
}
