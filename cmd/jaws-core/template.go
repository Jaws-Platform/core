package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	templates "github.com/Jaws-Platform/contract/pipeline"

	"github.com/Jaws-Platform/core/internal/config"
)

const templateUsage = "usage: jaws-core template --platform PATH --project NAME --deployment NAME"

// runTemplate prints the copy of a deployment's template that the project
// keeps as .jaws/pipeline.hcl.
func runTemplate(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("template", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	platform := fs.String("platform", "", platformHelp)
	project := fs.String("project", "", "enrolled project name")
	deployment := fs.String("deployment", "", "deployment name")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || *platform == "" || *project == "" || *deployment == "" {
		return errors.New(templateUsage)
	}
	hub, err := config.LoadPlatform(*platform)
	if err != nil {
		return err
	}
	raw, err := hub.TemplateFile(*project, *deployment)
	if err != nil {
		return err
	}
	_, err = out.Write(raw)
	return err
}

// printPipelines shows each service pipeline a project runs, step by step in
// the order they happen, with the limit beside a value that had a choice.
func printPipelines(out io.Writer, hub *config.Platform, p *config.Project) {
	for _, name := range slices.Sorted(maps.Keys(p.Deployment)) {
		written := p.Deployment[name].Written
		if written == nil {
			continue
		}
		fmt.Fprintf(out, "  %s runs %s:\n", name, written.Pipeline)
		template := hub.Pipelines[written.Pipeline].Template
		if written.Build != nil {
			fmt.Fprintf(out, "    build: dockerfile %q%s, check %s\n", written.Build.Dockerfile, limit(template.Build.Dockerfile), written.Build.Check)
		}
		for i, stage := range written.Stages {
			rules := template.Stages[i]
			var steps []string
			if stage.Approval != "" {
				steps = append(steps, "approval "+stage.Approval+limit(rules.Approval))
			}
			steps = append(steps, "deploy")
			if stage.Check != "" {
				steps = append(steps, "check "+stage.Check)
			}
			if stage.HealthyFor != "" {
				steps = append(steps, "healthy for "+stage.HealthyFor+limit(rules.HealthyFor))
			}
			fmt.Fprintf(out, "    %s: %s\n", stage.Name, strings.Join(steps, ", "))
		}
	}
}

func limit(rule *templates.Rule) string {
	switch {
	case rule.Any:
		return " (any path)"
	case rule.Min != rule.Max:
		return fmt.Sprintf(" (%s to %s)", rule.Min, rule.Max)
	case len(rule.OneOf) > 1:
		quoted := make([]string, len(rule.OneOf))
		for i, value := range rule.OneOf {
			quoted[i] = fmt.Sprintf("%q", value)
		}
		return " (one of " + strings.Join(quoted, ", ") + ")"
	}
	return ""
}
