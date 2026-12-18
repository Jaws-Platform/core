package main

import (
	"fmt"
	"strings"
)

// readerProfile is the rename shared by the commands that read as the owner's
// read-only role. A bare --profile is kept for a JAWS profile.
var readerProfile = map[string]string{"profile": "reader-aws-profile"}

// renamedFlag refuses an old flag and names the new one. names maps old to new,
// without dashes. The flag package cannot do this: its errors repeat the value.
func renamedFlag(args []string, names map[string]string) error {
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		for _, dashes := range []string{"--", "-"} {
			if old, ok := strings.CutPrefix(name, dashes); ok && names[old] != "" {
				return fmt.Errorf("--%s is now --%s", old, names[old])
			}
		}
	}
	return nil
}
