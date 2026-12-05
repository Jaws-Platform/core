package site

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/Jaws-Platform/core/internal/artifact"
)

type ownership struct {
	keys []string
	// An owned path can replace or remove recorded bytes. An empty digest permits creation.
	pathBefore artifact.Inventory
}

func (r Request) ownership(build, previous artifact.Inventory) (ownership, error) {
	if r.Binding.Private {
		if build["index.html"] == "" {
			return ownership{}, fmt.Errorf("private-site artifact requires index.html")
		}
		for _, key := range append(artifact.Keys(build, previous), r.Binding.Owned...) {
			if key == "files" || strings.HasPrefix(key, "files/") {
				return ownership{}, fmt.Errorf("private-site publisher cannot own the reserved mirror path %q", key)
			}
		}
	}
	if len(r.Binding.Paths) == 0 {
		return ownership{keys: r.Binding.Owned}, nil
	}
	if len(build) == 0 {
		return ownership{}, fmt.Errorf("publishing with a site ownership record requires a nonempty artifact")
	}
	keys := make(map[string]bool, len(r.Binding.Owned))
	for _, key := range r.Binding.Owned {
		keys[key] = true
	}
	pathBefore := artifact.Inventory{}
	for _, key := range artifact.Keys(build, previous) {
		if keys[key] {
			continue
		}
		for _, pattern := range r.Binding.Paths {
			if matchGlob(pattern, key) {
				keys[key] = true
				pathBefore[key] = previous[key]
				break
			}
		}
	}
	return ownership{keys: slices.Sorted(maps.Keys(keys)), pathBefore: pathBefore}, nil
}

// Track which key prefixes match the pattern so far. A whole ** segment can
// consume zero or more key segments. Other segments use the Contract's single *.
func matchGlob(pattern, key string) bool {
	parts := strings.Split(key, "/")
	matches := make([]bool, len(parts)+1)
	matches[0] = true
	for _, segment := range strings.Split(pattern, "/") {
		if segment == "**" {
			for i := 1; i < len(matches); i++ {
				matches[i] = matches[i] || matches[i-1]
			}
			continue
		}
		for i := len(parts); i > 0; i-- {
			matched, _ := path.Match(segment, parts[i-1]) // The Contract validates the pattern.
			matches[i] = matches[i-1] && matched
		}
		matches[0] = false
	}
	return matches[len(parts)]
}
