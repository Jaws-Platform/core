package bucket

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// Validate the fully composed candidate in the S3 shared global namespace.
// https://docs.aws.amazon.com/AmazonS3/latest/userguide/bucketnamingrules.html
var physicalName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*[a-z0-9]$`)
var ipv4Shape = regexp.MustCompile(`^([0-9]{1,3}\.){3}[0-9]{1,3}$`)
var accountID = regexp.MustCompile(`^[0-9]{12}$`)

func ValidateName(name string) error {
	if len(name) < 3 || len(name) > 63 {
		return fmt.Errorf("S3 name %q must be 3 to 63 characters; select another permitted name", name)
	}
	if !physicalName.MatchString(name) {
		return fmt.Errorf("S3 name %q must use lowercase letters, digits and interior hyphens or periods", name)
	}
	if strings.Contains(name, "..") || ipv4Shape.MatchString(name) {
		return fmt.Errorf("S3 name %q contains adjacent periods or resembles an IP address", name)
	}
	for _, prefix := range []string{"xn--", "sthree-", "amzn-s3-demo-"} {
		if strings.HasPrefix(name, prefix) {
			return fmt.Errorf("S3 name %q starts with a reserved prefix; select another permitted name", name)
		}
	}
	for _, suffix := range []string{".mrap", "-s3alias", "--ol-s3", "--x-s3", "--table-s3", "-an"} {
		if strings.HasSuffix(name, suffix) {
			return fmt.Errorf("S3 name %q ends with a reserved suffix; select another permitted name", name)
		}
	}
	return nil
}

// Only preview chooses a candidate. Apply checks the exact name in the
// protected preview artifact against current policy and target availability.
// NameTaken verifies the target account before observing S3.
func SelectName(ctx context.Context, engine Engine, b Binding, base, reviewed string) (string, error) {
	if !accountID.MatchString(b.Account) {
		return "", fmt.Errorf("invalid target workload account %q", b.Account)
	}
	if err := ValidateName(base); err != nil {
		return "", err
	}
	fallback := base + "-" + b.Account
	if reviewed != "" {
		if reviewed != base && reviewed != fallback {
			return "", fmt.Errorf("reviewed S3 name is outside the current naming policy; preview again")
		}
		if err := ValidateName(reviewed); err != nil {
			return "", err
		}
		b.PhysicalName = reviewed
		taken, err := engine.NameTaken(ctx, b)
		if err != nil {
			return "", fmt.Errorf("availability of reviewed name %q is inconclusive: %w", reviewed, err)
		}
		if taken {
			return "", fmt.Errorf("reviewed S3 name %q is taken; preview again", reviewed)
		}
		return reviewed, nil
	}
	b.PhysicalName = base
	taken, err := engine.NameTaken(ctx, b)
	if err != nil {
		return "", fmt.Errorf("availability of %q is inconclusive: %w", base, err)
	}
	if !taken {
		return base, nil
	}
	if err := ValidateName(fallback); err != nil {
		return "", fmt.Errorf("S3 name %q is taken and its account fallback is invalid: %w", base, err)
	}
	b.PhysicalName = fallback
	taken, err = engine.NameTaken(ctx, b)
	if err != nil {
		return "", fmt.Errorf("availability of %q is inconclusive: %w", fallback, err)
	}
	if taken {
		return "", fmt.Errorf("S3 names %q and %q are taken; select another permitted name and preview again", base, fallback)
	}
	return fallback, nil
}
