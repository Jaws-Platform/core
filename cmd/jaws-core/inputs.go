package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"

	"github.com/Jaws-Platform/core/internal/config"
)

const inputsUsage = "usage: jaws-core inputs --project PATH --deployment NAME"

// runInputs prints a container deployment's build inputs as JSON for the
// release workflow. It needs no platform checkout.
func runInputs(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("inputs", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	project := fs.String("project", "", "project declaration or repository directory")
	deployment := fs.String("deployment", "", "deployment name")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || *project == "" || *deployment == "" {
		return errors.New(inputsUsage)
	}
	inputs, err := config.ReadContainerInputs(*project, *deployment)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(inputs)
}
