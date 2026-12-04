//go:build !darwin && !linux

package releasetooling

import "errors"

func renameExclusive(parent int, from, to string) error {
	return errors.ErrUnsupported
}
