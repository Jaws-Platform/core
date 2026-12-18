package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/workload/workforce"
)

func TestRenamedProfileFlagsNameTheirReplacement(t *testing.T) {
	for _, tc := range []struct{ args, want string }{
		{"workforce preview --profile x", "--profile is now --reader-aws-profile"},
		{"contacts preview --profile=x", "--profile is now --reader-aws-profile"},
		{"contacts plan -profile x", "--profile is now --reader-aws-profile"},
		{"contacts apply --profile x", "--profile is now --reader-aws-profile"},
		{"contacts apply --writer-profile x", "--writer-profile is now --writer-aws-profile"},
		{"job preview --profile x", "--profile is now --compute-profile"},
		{"job plan --profile x", "--profile is now --compute-profile"},
	} {
		var out, stderr bytes.Buffer
		code := runJAWS(append([]string{"core"}, strings.Fields(tc.args)...), &out, &stderr)
		if code != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%s: exit %d, %s%s", tc.args, code, &out, &stderr)
		}
	}
}

func TestWorkforceReadsWithTheReaderProfile(t *testing.T) {
	root, _ := gpuFixture(t)
	binding := filepath.Join(t.TempDir(), "binding.json")
	must(t, os.WriteFile(binding, []byte(`{"organization_id": "o-1234567890", "management_account_id": "111111111111",
		"region": "us-east-1", "instance_arn": "arn:aws:sso:::instance/ssoins-1234567890abcdef", "identity_store_id": "d-1234567890",
		"reader_role_arn": "arn:aws:iam::111111111111:role/WorkforceReader"}`), 0600))
	var used string
	observed := errors.New("observed")
	observe := func(_ context.Context, profile string, _ workforce.Binding, _ config.WorkforcePolicy) (workforce.Snapshot, error) {
		used = profile
		return workforce.Snapshot{}, observed
	}
	args := []string{"preview", "--platform", filepath.Join(root, "platform.hcl"), "--owner-binding", binding, "--reader-aws-profile", "reader"}
	if err := runWorkforce(t.Context(), args, io.Discard, io.Discard, observe); !errors.Is(err, observed) || used != "reader" {
		t.Fatalf("read with %q: %v", used, err)
	}
}

// Without the flag, the error must not say only "profile", which is another flag.
func TestTrainingNamesTheMissingComputeProfile(t *testing.T) {
	_, base := gpuFixture(t)
	args := append(base, "--job", "train", "--config", "experiments/run-42.json", "--snapshot", "s42")
	if err := runJob(args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), `compute profile "" is not allowed`) {
		t.Fatal(err)
	}
}
