// Package s3 implements scoped site operations for general-purpose S3 buckets.
package s3

import (
	"fmt"
	"net"
	"regexp"
	"strings"

	"github.com/Jaws-Platform/core/internal/artifact"
	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/site"
)

type Binding = site.S3Destination

var (
	accountID  = regexp.MustCompile(`^[0-9]{12}$`)
	bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionName = regexp.MustCompile(`^[a-z]{2}(-[a-z0-9]+)+-[0-9]+$`)
)

// A URL identifies a logical site, not a bucket. The platform operator supplies
// the physical mapping from their trusted checkout separately from project HCL.
func ReadBinding(path string, logical config.SiteBinding) (Binding, error) {
	var fields map[string]*string
	if err := record.Read(path, &fields); err != nil {
		return Binding{}, fmt.Errorf("read S3 binding: %w", err)
	}
	for _, key := range []string{"site", "url", "bucket", "prefix", "region", "expected_bucket_owner"} {
		if fields[key] == nil {
			return Binding{}, fmt.Errorf("S3 binding requires string field %q", key)
		}
	}
	distribution, hasDistribution := fields["distribution_id"]
	if hasDistribution && (distribution == nil || *distribution == "") {
		return Binding{}, fmt.Errorf("distribution_id must be a nonempty string")
	}
	if len(fields) != 6 && !(hasDistribution && len(fields) == 7) {
		return Binding{}, fmt.Errorf("unexpected fields in S3 binding")
	}
	if *fields["site"] != logical.Site || *fields["url"] != logical.URL {
		return Binding{}, fmt.Errorf("S3 binding does not match the platform site %q at %s", logical.Site, logical.URL)
	}
	b := Binding{Bucket: *fields["bucket"], Prefix: *fields["prefix"], Owner: *fields["expected_bucket_owner"], Region: *fields["region"]}
	if hasDistribution {
		b.DistributionID = *distribution
	}
	if !bucketName.MatchString(b.Bucket) || strings.Contains(b.Bucket, "..") || net.ParseIP(b.Bucket) != nil || strings.HasSuffix(b.Bucket, "--x-s3") || strings.HasSuffix(b.Bucket, "-s3alias") || strings.HasSuffix(b.Bucket, "--ol-s3") || strings.HasSuffix(b.Bucket, ".mrap") || strings.HasSuffix(b.Bucket, "--table-s3") {
		return Binding{}, fmt.Errorf("S3 binding requires a general-purpose bucket name")
	}
	if !accountID.MatchString(b.Owner) || !regionName.MatchString(b.Region) {
		return Binding{}, fmt.Errorf("S3 binding requires a region and a 12-digit expected_bucket_owner")
	}
	if b.Prefix != "" {
		if !strings.HasSuffix(b.Prefix, "/") || artifact.ValidateKey(strings.TrimSuffix(b.Prefix, "/")) != nil {
			return Binding{}, fmt.Errorf("S3 prefix must be empty or a canonical directory ending in /")
		}
	}
	return b, nil
}
