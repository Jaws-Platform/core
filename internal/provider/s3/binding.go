// Package s3 implements scoped site operations for general-purpose S3 buckets.
package s3

import (
	"encoding/json"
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

type OperatorBinding struct {
	Destination Binding
	Ownership   *OwnershipBinding
}

type OwnershipBinding struct {
	Bucket, Key, Region, Owner string
}

var (
	accountID  = regexp.MustCompile(`^[0-9]{12}$`)
	bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	managedID  = regexp.MustCompile(`^[a-f0-9]{32}$`)
	regionName = regexp.MustCompile(`^[a-z]{2}(-[a-z0-9]+)+-[0-9]+$`)
)

// A URL identifies a logical site, not a bucket. The platform operator supplies
// the physical mapping from their trusted checkout separately from project HCL.
func ReadBinding(path string, logical config.SiteBinding) (OperatorBinding, error) {
	var raw map[string]json.RawMessage
	if err := record.Read(path, &raw); err != nil {
		return OperatorBinding{}, fmt.Errorf("read S3 binding: %w", err)
	}
	state, hasState := raw["ownership_state"]
	delete(raw, "ownership_state")
	fields := make(map[string]*string, len(raw))
	for key, value := range raw {
		var field *string
		if err := json.Unmarshal(value, &field); err != nil {
			return OperatorBinding{}, fmt.Errorf("expected string S3 binding field %q", key)
		}
		fields[key] = field
	}
	for _, key := range []string{"site", "url", "bucket", "prefix", "region", "expected_bucket_owner"} {
		if fields[key] == nil {
			return OperatorBinding{}, fmt.Errorf("S3 binding requires string field %q", key)
		}
	}
	distribution, hasDistribution := fields["distribution_id"]
	if hasDistribution && (distribution == nil || *distribution == "") {
		return OperatorBinding{}, fmt.Errorf("distribution_id must be a nonempty string")
	}
	etag, hasPrivateEdge := fields["private_edge_etag"]
	if hasPrivateEdge != logical.Private || (hasPrivateEdge && (etag == nil || strings.TrimSpace(*etag) == "" || !hasDistribution)) {
		return OperatorBinding{}, fmt.Errorf("private-site requires distribution_id and a private_edge_etag, reserved for a private-site binding")
	}
	expectedFields := 6
	if hasDistribution {
		expectedFields++
	}
	if hasPrivateEdge {
		expectedFields++
	}
	managed, hasManaged := fields["managed_hosting"]
	if hasManaged {
		expectedFields++
	}
	if hasManaged != (logical.ManagedAccount != "") ||
		hasManaged && (managed == nil || !managedID.MatchString(*managed) || !hasDistribution || !hasState || logical.Private ||
			*fields["expected_bucket_owner"] != logical.ManagedAccount) {
		return OperatorBinding{}, fmt.Errorf("managed hosting requires a verified publisher binding in the enrolled account")
	}
	if len(fields) != expectedFields {
		return OperatorBinding{}, fmt.Errorf("unexpected fields in S3 binding")
	}
	if *fields["site"] != logical.Site || *fields["url"] != logical.URL {
		return OperatorBinding{}, fmt.Errorf("S3 binding does not match the platform site %q at %s", logical.Site, logical.URL)
	}
	b := Binding{Bucket: *fields["bucket"], Prefix: *fields["prefix"], Owner: *fields["expected_bucket_owner"], Region: *fields["region"]}
	if hasDistribution {
		b.DistributionID = *distribution
	}
	if hasPrivateEdge {
		b.PrivateEdgeETag = *etag
	}
	if !generalPurposeBucket(b.Bucket) {
		return OperatorBinding{}, fmt.Errorf("S3 binding requires a general-purpose bucket name")
	}
	if !accountID.MatchString(b.Owner) || !regionName.MatchString(b.Region) {
		return OperatorBinding{}, fmt.Errorf("S3 binding requires a region and a 12-digit expected_bucket_owner")
	}
	if b.Prefix != "" {
		if !strings.HasSuffix(b.Prefix, "/") || artifact.ValidateKey(strings.TrimSuffix(b.Prefix, "/")) != nil {
			return OperatorBinding{}, fmt.Errorf("S3 prefix must be empty or a canonical directory ending in /")
		}
	}
	result := OperatorBinding{Destination: b}
	if hasState {
		var err error
		result.Ownership, err = readOwnershipBinding(state, b)
		if err != nil {
			return OperatorBinding{}, err
		}
	}
	if len(logical.Paths) > 0 && result.Ownership == nil {
		return OperatorBinding{}, fmt.Errorf("this site's publish scope requires ownership_state in the S3 binding")
	}
	return result, nil
}

func generalPurposeBucket(name string) bool {
	return bucketName.MatchString(name) && !strings.Contains(name, "..") && net.ParseIP(name) == nil &&
		!strings.HasSuffix(name, "--x-s3") && !strings.HasSuffix(name, "-s3alias") &&
		!strings.HasSuffix(name, "--ol-s3") && !strings.HasSuffix(name, ".mrap") && !strings.HasSuffix(name, "--table-s3")
}

func readOwnershipBinding(raw json.RawMessage, origin Binding) (*OwnershipBinding, error) {
	var fields map[string]*string
	if err := record.Decode(raw, &fields); err != nil {
		return nil, fmt.Errorf("read ownership_state: %w", err)
	}
	if fields["bucket"] == nil || fields["key"] == nil {
		return nil, fmt.Errorf("ownership_state requires a bucket and key")
	}
	b := &OwnershipBinding{Bucket: *fields["bucket"], Key: *fields["key"], Region: origin.Region, Owner: origin.Owner}
	for key, value := range fields {
		if value == nil {
			return nil, fmt.Errorf("ownership_state.%s must be a string", key)
		}
		switch key {
		case "bucket", "key":
		case "region":
			b.Region = *value
		case "expected_bucket_owner":
			b.Owner = *value
		default:
			return nil, fmt.Errorf("unknown ownership_state field %q", key)
		}
	}
	if !generalPurposeBucket(b.Bucket) || !accountID.MatchString(b.Owner) || !regionName.MatchString(b.Region) {
		return nil, fmt.Errorf("ownership_state requires a general-purpose bucket, region and 12-digit expected bucket owner")
	}
	if err := artifact.ValidateKey(b.Key); err != nil || strings.ContainsAny(b.Key, "*?") {
		return nil, fmt.Errorf("ownership_state.key must be a canonical literal object key")
	}
	if b.Bucket == origin.Bucket && (b.Owner != origin.Owner || b.Region != origin.Region || strings.HasPrefix(b.Key, origin.Prefix)) {
		return nil, fmt.Errorf("ownership_state must identify a key outside the publish prefix")
	}
	return b, nil
}

// ReadMirrorBinding maps the owner's logical destination to its physical bucket.
func ReadMirrorBinding(path, logical string) (Binding, error) {
	var b struct {
		Destination string `json:"destination"`
		Bucket      string `json:"bucket"`
		Region      string `json:"region"`
		Owner       string `json:"expected_bucket_owner"`
	}
	if err := record.Read(path, &b); err != nil {
		return Binding{}, fmt.Errorf("read mirror binding: %w", err)
	}
	if b.Destination != logical {
		return Binding{}, fmt.Errorf("mirror binding does not match the platform write destination %q", logical)
	}
	if !generalPurposeBucket(b.Bucket) || !accountID.MatchString(b.Owner) || !regionName.MatchString(b.Region) {
		return Binding{}, fmt.Errorf("mirror binding requires a general-purpose bucket, region and 12-digit expected_bucket_owner")
	}
	return Binding{Bucket: b.Bucket, Region: b.Region, Owner: b.Owner}, nil
}
