// Package imagecheck runs the check that a container image names in its label.
// Contract docs/image-check.md specifies the label, the limits and the result.
package imagecheck

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
)

// Label names the image label that holds the check command.
const Label = "io.github.jaws-platform.check.v1"

const (
	maxLabelBytes = 512
	maxArguments  = 16
)

// ParseLabel returns the exec-form command in a label value.
func ParseLabel(value string) ([]string, error) {
	if len(value) > maxLabelBytes {
		return nil, fmt.Errorf("the label is longer than %d bytes", maxLabelBytes)
	}
	var elements []*string // a null element would decode to an empty string
	if err := json.Unmarshal([]byte(value), &elements); err != nil {
		return nil, errors.New("the label is not a JSON array of strings")
	}
	if len(elements) == 0 || len(elements) > maxArguments {
		return nil, fmt.Errorf("the label must hold 1 to %d strings", maxArguments)
	}
	argv := make([]string, len(elements))
	for i, element := range elements {
		if element == nil || *element == "" {
			return nil, errors.New("the label holds an empty string")
		}
		for _, c := range *element {
			if c < ' ' || c > '~' {
				return nil, errors.New("the label holds a character that is not printable ASCII")
			}
		}
		argv[i] = *element
	}
	return argv, nil
}

func digest(data []byte) *string {
	sum := fmt.Sprintf("sha256:%x", sha256.Sum256(data))
	return &sum
}
