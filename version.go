// Package core exposes the release version embedded in JAWS Core builds.
package core

import (
	_ "embed"
	"strings"
)

//go:embed version.txt
var releaseVersion string

// Version returns the release number maintained by Release Please.
func Version() string {
	return strings.TrimSpace(releaseVersion)
}
