package main

import (
	"bytes"
	"strings"
	"testing"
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
