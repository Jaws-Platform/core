// Package s3 observes general-purpose S3 buckets for read-only site previews.
package s3

import (
	"fmt"
	"net"
	"regexp"
	"strings"

	"github.com/Jaws-Platform/core/internal/artifact"
	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/record"
)

type binding struct{ bucket, prefix, owner, region string }

var (
	accountID  = regexp.MustCompile(`^[0-9]{12}$`)
	bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionName = regexp.MustCompile(`^[a-z]{2}(-[a-z0-9]+)+-[0-9]+$`)
)

// A URL identifies a logical site, not a bucket. The platform operator supplies
// the physical mapping from their trusted checkout separately from project HCL.
func readBinding(path string, logical config.SiteBinding) (binding, error) {
	var fields map[string]*string
	if err := record.Read(path, &fields); err != nil {
		return binding{}, fmt.Errorf("read S3 binding: %w", err)
	}
	for _, key := range []string{"site", "url", "bucket", "prefix", "region", "expected_bucket_owner"} {
		if fields[key] == nil {
			return binding{}, fmt.Errorf("S3 binding requires string field %q", key)
		}
	}
	if len(fields) != 6 {
		return binding{}, fmt.Errorf("unexpected fields in S3 binding")
	}
	if *fields["site"] != logical.Site || *fields["url"] != logical.URL {
		return binding{}, fmt.Errorf("S3 binding does not match the platform site %q at %s", logical.Site, logical.URL)
	}
	b := binding{bucket: *fields["bucket"], prefix: *fields["prefix"], owner: *fields["expected_bucket_owner"], region: *fields["region"]}
	if !bucketName.MatchString(b.bucket) || strings.Contains(b.bucket, "..") || net.ParseIP(b.bucket) != nil || strings.HasSuffix(b.bucket, "--x-s3") || strings.HasSuffix(b.bucket, "-s3alias") || strings.HasSuffix(b.bucket, "--ol-s3") || strings.HasSuffix(b.bucket, ".mrap") || strings.HasSuffix(b.bucket, "--table-s3") {
		return binding{}, fmt.Errorf("S3 binding requires a general-purpose bucket name")
	}
	if !accountID.MatchString(b.owner) || !regionName.MatchString(b.region) {
		return binding{}, fmt.Errorf("S3 binding requires a region and a 12-digit expected_bucket_owner")
	}
	if b.prefix != "" {
		if !strings.HasSuffix(b.prefix, "/") || artifact.ValidateKey(strings.TrimSuffix(b.prefix, "/")) != nil {
			return binding{}, fmt.Errorf("S3 prefix must be empty or a canonical directory ending in /")
		}
	}
	return b, nil
}
