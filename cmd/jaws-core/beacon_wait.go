package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// releasePoll is the time between two looks at a release. releasePatience is how
// long Beacon may give no answer, which covers a restart. Tests shorten both.
var releasePoll, releasePatience = 15 * time.Second, 10 * time.Minute

// errReleaseNotCompleted ends a command with status 1 and no message: what the
// release says about itself is already printed.
var errReleaseNotCompleted = errors.New("the release did not complete")

// waitForRelease looks at a release until it ends, needs a person or the time
// is up. Only a release that went wrong is a failure. One that waits for an
// approval has done what it could, and one that still runs is not known to
// have failed.
func waitForRelease(beacon beaconClient, project, id string, limit time.Duration, summary string, out io.Writer) error {
	path := "/v1/projects/" + project + "/operations/" + id
	end := time.Now().Add(limit)
	last, refusals, answered := "", 0, time.Now()
	var r *beaconRelease
	for {
		got, err := readRelease(beacon, path, project, id)
		if err != nil {
			var refusal *beaconRefusal
			if errors.As(err, &refusal) && refusal.status < http.StatusInternalServerError {
				refusals++
			}
			if refusals == 3 || errors.Is(err, errNoRelease) {
				return err
			}
			if silent := time.Since(answered); silent >= releasePatience {
				return errors.Join(fmt.Errorf("no answer about the release for %s: %w", silent.Round(time.Second), err), lastKnown(summary, r))
			}
		} else {
			r, refusals, answered = got, 0, time.Now()
			if now := r.Stage + ": " + r.Step; r.Status == "running" && now != last {
				fmt.Fprintln(out, now)
				last = now
			}
			if r.Status != "running" {
				break
			}
		}
		if time.Now().Add(releasePoll).After(end) {
			break
		}
		time.Sleep(releasePoll)
	}
	if r == nil {
		return errors.New("Beacon gave no answer about the release")
	}
	fmt.Fprintln(out)
	if err := r.write(out); err != nil {
		return err
	}
	if r.Status == "running" {
		fmt.Fprintf(out, "\nStill running after %s. Follow it with jaws beacon status.\n", limit)
	}
	if summary != "" {
		if err := appendFile(summary, r.markdown()); err != nil {
			return err
		}
	}
	switch r.Status {
	case "completed", "waiting", "running":
		return nil
	}
	return errReleaseNotCompleted
}

// lastKnown leaves what was known of a release on the job's page.
func lastKnown(summary string, r *beaconRelease) error {
	if summary == "" || r == nil {
		return nil
	}
	return appendFile(summary, r.markdown()+"\n**Beacon stopped answering.** This is what was known last. The release goes on without this job.\n")
}

func appendFile(path, text string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = file.WriteString(text)
	return errors.Join(err, file.Close())
}

// markdown is the same table for a job summary.
func (r *beaconRelease) markdown() string {
	var out strings.Builder
	fmt.Fprintf(&out, "### Release of %s: %s\n\n| Stage | State | Steps |\n| --- | --- | --- |\n", r.Project, r.Status)
	for i, stage := range r.Stages {
		steps := strings.NewReplacer("[", "**", "]", "**").Replace(strings.Join(r.steps(i), ", "))
		fmt.Fprintf(&out, "| %s | %s | %s |\n", stage.Name, r.state(i), steps)
	}
	if words := r.explain(); words != "" {
		fmt.Fprintf(&out, "\n%s\n", words)
	}
	fmt.Fprintf(&out, "\nImage `%s`, release `%s`.\n", r.Digest, r.OperationID)
	return out.String()
}
