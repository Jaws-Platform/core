package releasetooling

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestPrepareBundle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "install")
	if err := Prepare(dir, map[string]string{"region": "us-west-2"}, []string{"example"}); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("bundle should be owner-only: %v, %v", info, err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name())
		info, err := f.Info()
		if err != nil || info.Mode() != 0600 {
			t.Fatalf("unexpected mode for %s: %v, %v", f.Name(), info, err)
		}
		data, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		switch f.Name() {
		case "enrollment-review.json":
			var review []string
			if json.Unmarshal(data, &review) != nil || !slices.Equal(review, []string{"example"}) {
				t.Fatalf("unexpected review: %s", data)
			}
		case "tooling.auto.tfvars.json":
			var variables map[string]string
			if json.Unmarshal(data, &variables) != nil || variables["region"] != "us-west-2" || len(variables) != 1 {
				t.Fatalf("unexpected variables: %s", data)
			}
		default:
			want, err := moduleFiles.ReadFile("module/" + f.Name())
			if err != nil || !bytes.Equal(data, want) {
				t.Fatalf("unexpected module file %s", f.Name())
			}
		}
	}
	if !slices.Equal(names, []string{".terraform.lock.hcl", "enrollment-review.json", "main.tf", "tooling.auto.tfvars.json", "variables.tf"}) {
		t.Fatalf("unexpected files: %v", names)
	}
}

type duringMarshal func() error

func (fn duringMarshal) MarshalJSON() ([]byte, error) { return []byte("{}"), fn() }

func TestPrepareKeepsExistingOutput(t *testing.T) {
	for _, kind := range []string{"directory", "file", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			parent := t.TempDir()
			dst := filepath.Join(parent, "bundle")
			// Create the competing destination after Prepare's initial existence check.
			compete := duringMarshal(func() error {
				switch kind {
				case "directory":
					return os.Mkdir(dst, 0700)
				case "symlink":
					return os.Symlink("absent", dst)
				default:
					return os.WriteFile(dst, []byte("previous"), 0600)
				}
			})
			if err := Prepare(dst, struct{}{}, compete); err == nil {
				t.Fatal("overwrote a competing destination")
			}
			list, err := os.ReadDir(parent)
			if err != nil || len(list) != 1 || list[0].Name() != "bundle" {
				t.Fatalf("unexpected outputs: %v, %v", list, err)
			}
			switch kind {
			case "directory":
				contents, err := os.ReadDir(dst)
				if err != nil || len(contents) != 0 {
					t.Fatalf("changed directory: %v, %v", contents, err)
				}
			case "symlink":
				to, err := os.Readlink(dst)
				if err != nil || to != "absent" {
					t.Fatalf("changed symlink: %q, %v", to, err)
				}
			default:
				got, err := os.ReadFile(dst)
				if err != nil || string(got) != "previous" {
					t.Fatalf("changed file: %q, %v", got, err)
				}
			}
			if err := Prepare(dst, nil, nil); !errors.Is(err, fs.ErrExist) {
				t.Fatalf("expected existing destination: %v", err)
			}
		})
	}
}

func TestPrepareFailedEncoding(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "bundle")
	if err := Prepare(dir, []string{"example"}, make(chan int)); err == nil {
		t.Fatal("accepted unencodable review")
	}
	contents, err := os.ReadDir(parent)
	if err != nil || len(contents) != 0 {
		t.Fatalf("partial output: %v, %v", contents, err)
	}
	if err := Prepare(dir, []string{"example"}, []string{"example"}); err != nil {
		t.Fatalf("could not retry: %v", err)
	}
}
