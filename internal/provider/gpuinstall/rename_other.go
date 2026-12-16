//go:build !darwin && !linux

package gpuinstall

import "errors"

func renameExclusive(parent int, from, to string) error {
	return errors.ErrUnsupported
}
