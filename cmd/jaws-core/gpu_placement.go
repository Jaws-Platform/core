package main

import (
	"errors"
	"os"

	"github.com/Jaws-Platform/contract/gpu"
	"github.com/Jaws-Platform/core/internal/provider/gpuinstall"
)

// Check the whole supplied installation inventory, including retained
// revisions. Physical names are scoped by account and region. IAM roles
// are account-wide. Two market profiles may share an identical definition.
func checkPlacements(candidate gpu.Policy, path string) error {
	var installed []gpu.Enrollment
	if path != "" {
		root, err := os.ReadFile(os.Getenv("JAWS_GPU_ROOT"))
		if err != nil {
			return errors.New("missing protected GPU trust root")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err = gpu.Decode(data, &installed); err != nil {
			return err
		}
		for _, existing := range installed {
			if err = existing.Verify(root); err != nil {
				return err
			}
		}
	}
	policies := []gpu.Policy{candidate}
	for _, e := range installed {
		policies = append(policies, e.Policy)
	}
	return gpuinstall.CompatiblePlacements(policies)
}
