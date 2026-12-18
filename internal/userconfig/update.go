package userconfig

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
)

// Update changes settings of one profile in a single write, and leaves the rest
// of the file as it is. An empty value removes a setting. The folder, the file
// and the profile are created when they are missing.
func Update(path, profile string, changes map[string]string) error {
	if !ValidName(profile) {
		return fmt.Errorf("%q cannot be the name of a profile", profile)
	}
	for key, value := range changes {
		if key != BeaconURL && key != AWSProfile {
			return fmt.Errorf("unknown setting %q: use %s or %s", key, BeaconURL, AWSProfile)
		}
		if value == "" {
			continue
		}
		if err := check(key, value); err != nil {
			return fmt.Errorf("%s %w", key, err)
		}
	}
	target := path
	if _, err := os.Lstat(path); err == nil {
		if target, err = filepath.EvalSymlinks(path); err != nil {
			return err
		}
	}
	source, err := os.ReadFile(target)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	before, err := parse(path, source)
	if err != nil {
		return err
	}
	current, _ := before.Profile(profile)
	edited, err := edit(path, source, profile, current, changes)
	if err != nil {
		return err
	}
	if _, err := parse(path, edited); err != nil {
		return fmt.Errorf("the change would break the file: %w", err)
	}
	return replace(target, edited)
}

func edit(path string, source []byte, profile string, current Profile, changes map[string]string) ([]byte, error) {
	file, diags := hclwrite.ParseConfig(source, path, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, problem(path, diags)
	}
	written, err := locate(path, source, profile)
	if err != nil {
		return nil, err
	}
	block := file.Body().FirstMatchingBlock("profile", []string{profile})
	if block == nil {
		if len(source) > 0 {
			file.Body().AppendNewline()
		}
		block = file.Body().AppendNewBlock("profile", []string{profile})
	}
	// HCL allows one setting at most in a block on one line. Write it out again.
	if written != nil && written.OpenBraceRange.Start.Line == written.CloseBraceRange.Start.Line {
		values := map[string]string{BeaconURL: current.BeaconURL, AWSProfile: current.AWSProfile}
		maps.Copy(values, changes)
		changes = values
		for name := range block.Body().Attributes() {
			block.Body().RemoveAttribute(name) // Clear alone would still find it
		}
		block.Body().Clear()
		block.Body().AppendNewline()
	}
	for _, key := range []string{BeaconURL, AWSProfile} {
		if value, changed := changes[key]; changed && value == "" {
			block.Body().RemoveAttribute(key)
		} else if changed {
			block.Body().SetAttributeValue(key, cty.StringVal(value))
		}
	}
	// file.Bytes would format every profile.
	return formatProfile(path, file.BuildTokens(nil).Bytes(), profile)
}

// formatProfile aligns the changed profile only. The others are not ours to touch.
func formatProfile(path string, source []byte, profile string) ([]byte, error) {
	block, err := locate(path, source, profile)
	if err != nil || block == nil {
		return source, err
	}
	start, end := block.TypeRange.Start.Byte, block.CloseBraceRange.End.Byte
	formatted := hclwrite.Format(source[start:end])
	return append(append(append([]byte(nil), source[:start]...), formatted...), source[end:]...), nil
}

// locate finds where a profile is written, or returns nil.
func locate(path string, source []byte, profile string) (*hclsyntax.Block, error) {
	file, diags := hclsyntax.ParseConfig(source, path, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, problem(path, diags)
	}
	for _, block := range file.Body.(*hclsyntax.Body).Blocks {
		if len(block.Labels) == 1 && block.Labels[0] == profile {
			return block, nil
		}
	}
	return nil, nil
}

// replace writes beside the file and renames, so a reader never sees half of it.
func replace(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".config-*") // CreateTemp uses mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
