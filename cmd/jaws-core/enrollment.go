package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"

	"github.com/Jaws-Platform/core/internal/config"
)

const enrollmentUsage = "usage: jaws-core enrollment --platform PATH --targets FILE"

// runEnrollment prints the configuration of Beacon and the Worker for each
// deployment in a private list of targets. It contacts nothing.
func runEnrollment(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("enrollment", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	platform := fs.String("platform", "", platformHelp)
	targets := fs.String("targets", "", "private JSON file with each stage's role, host, repository and documents")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || *platform == "" || *targets == "" {
		return errors.New(enrollmentUsage)
	}
	hub, err := config.LoadPlatform(*platform)
	if err != nil {
		return err
	}
	enrolled, err := hub.ReleaseEnrollments(*targets)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	return encoder.Encode(enrolled)
}
