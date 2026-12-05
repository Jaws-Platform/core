package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/Jaws-Platform/core/internal/provider/local"
	"github.com/Jaws-Platform/core/internal/workload/site"
)

func checkManifestPaths(o options) error {
	trees := []string{o.artifact}
	if o.target != "" {
		trees = append(trees, o.target)
	}
	for _, path := range []string{o.previousManifest, o.writeManifest} {
		if path != "" {
			if err := local.CheckRecordLocation(path, "ownership manifest", trees...); err != nil {
				return err
			}
		}
	}
	if o.writeManifest == "" {
		return nil
	}
	output, err := os.Stat(o.writeManifest)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, input := range []string{o.previousManifest, o.plan} {
		if info, err := os.Stat(input); err == nil && os.SameFile(info, output) {
			return fmt.Errorf("write the next ownership manifest to a separate file")
		}
	}
	if !o.resume {
		return fmt.Errorf("next ownership manifest already exists; choose a new output path")
	}
	return nil
}

func writeOwnershipManifest(o options, req site.Request, target site.OwnershipTarget, result site.Publication) error {
	if err := site.WriteOwnershipManifest(o.writeManifest, req, target, result.Files); err != nil {
		return fmt.Errorf("published site verified but ownership manifest not saved: %w; retry the same plan with --resume", err)
	}
	return nil
}
