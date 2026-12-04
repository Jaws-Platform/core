package bucket

import (
	"strings"
	"testing"
)

func TestValidatePhysicalName(t *testing.T) {
	for _, valid := range []string{"daily.results", "results", "finance-results-333333333333", strings.Repeat("a", 63)} {
		if err := ValidateName(valid); err != nil {
			t.Errorf("valid name %q: %v", valid, err)
		}
	}
	for _, invalid := range []string{"r", strings.Repeat("a", 64), "Results", "daily_results", "a..b", "1.2.3.4", "bucket-", "bucket.", "-bucket", "xn--results", "sthree-results", "amzn-s3-demo-results", "results--ol-s3", "results-s3alias", "results--x-s3", "results.mrap", "results--table-s3", "results-an"} {
		if err := ValidateName(invalid); err == nil {
			t.Errorf("accepted invalid name %q", invalid)
		}
	}
}
