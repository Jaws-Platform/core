package releasetooling

import "golang.org/x/sys/unix"

func renameExclusive(parent int, from, to string) error {
	return unix.RenameatxNp(parent, from, parent, to, unix.RENAME_EXCL)
}
