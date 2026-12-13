package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"os/signal"
	"regexp"
	"syscall"

	"github.com/Jaws-Platform/core/internal/imagecheck"
)

const checkUsage = "usage: jaws-core check --image IMAGE [--digest sha256:DIGEST --result FILE] [--summary FILE]"

var imageDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// runCheck runs the check that a loaded image names. It returns 1 when the
// check fails. --digest and --result go together because the record must name
// the image that will be published.
func runCheck(args []string, out io.Writer, docker imagecheck.Docker) (int, error) {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	image := fs.String("image", "", "image in the local Docker daemon")
	digest := fs.String("digest", "", "digest the image will be published under")
	result := fs.String("result", "", "new file for the check result")
	summary := fs.String("summary", "", "Markdown file to append a summary to")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || *image == "" || (*result == "") != (*digest == "") {
		return 0, errors.New(checkUsage)
	}
	if *digest != "" && !imageDigest.MatchString(*digest) {
		return 0, errors.New("--digest must be a SHA-256 digest")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	report, err := imagecheck.Run(ctx, docker, *image, *digest)
	if err != nil {
		return 0, err
	}
	if *result != "" {
		record, err := report.Encode()
		if err != nil {
			return 0, err
		}
		if err := writeFile(*result, record, os.O_CREATE|os.O_EXCL); err != nil {
			return 0, err
		}
	}
	if *summary != "" {
		if err := writeFile(*summary, []byte(report.Summary()), os.O_CREATE|os.O_APPEND); err != nil {
			return 0, err
		}
	}
	if _, err := io.WriteString(out, report.Log()); err != nil {
		return 0, err
	}
	if !report.Passed() {
		return 1, nil
	}
	return 0, nil
}

func writeFile(path string, data []byte, mode int) error {
	file, err := os.OpenFile(path, os.O_WRONLY|mode, 0o644)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}
