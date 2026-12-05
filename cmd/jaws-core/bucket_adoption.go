package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/Jaws-Platform/core/internal/provider/bucketengine"
)

// The inputs for this review belong to the platform operator. The receipt
// checks a local rehearsal and does not make the project a live bucket owner.
func reviewBucketAdoption(args []string, out, stderr io.Writer) error {
	f := flag.NewFlagSet("bucket review-adoption", flag.ContinueOnError)
	f.SetOutput(stderr)
	name := f.String("bucket", "", "physical bucket name from the verified source state")
	statePath := f.String("source-state", "", "exact source state file")
	stateSHA := f.String("source-state-sha256", "", "independently verified SHA-256 of the source state")
	adoptedPath := f.String("adopted-plan-json", "", "OpenTofu show -json output for the adopted resources")
	remainingPath := f.String("remaining-plan-json", "", "OpenTofu show -json output for the remaining resources")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || *name == "" || *statePath == "" || *stateSHA == "" || *adoptedPath == "" || *remainingPath == "" {
		return errors.New("supply --bucket, --source-state, --source-state-sha256, --adopted-plan-json and --remaining-plan-json")
	}
	state, err := os.ReadFile(*statePath)
	if err != nil {
		return fmt.Errorf("read reviewed source state: %w", err)
	}
	adopted, err := os.ReadFile(*adoptedPath)
	if err != nil {
		return fmt.Errorf("read adopted plan JSON: %w", err)
	}
	remaining, err := os.ReadFile(*remainingPath)
	if err != nil {
		return fmt.Errorf("read remaining plan JSON: %w", err)
	}
	review, err := bucketengine.ReviewAdoption(*name, *stateSHA, state, adopted, remaining)
	if err != nil {
		return err
	}
	return emitJSON(out, review)
}
