package site

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"

	"github.com/Jaws-Platform/core/internal/artifact"
	jsonrecord "github.com/Jaws-Platform/core/internal/record"
)

type plan struct {
	Context planContext        `json:"context"`
	Before  artifact.Inventory `json:"before"`
	Build   artifact.Inventory `json:"build"`
}

type Publication struct {
	Changed int
	Files   artifact.Inventory
}

func writePlan(path string, p any) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	err = enc.Encode(p)
	return errors.Join(err, f.Close())
}

func verify(actual, expected, completed artifact.Inventory, label string) error {
	for _, key := range artifact.Keys(actual, expected) {
		if actual[key] != expected[key] && (completed == nil || actual[key] != completed[key]) {
			return fmt.Errorf("%s changed at %q; create a fresh preview", label, key)
		}
	}
	return nil
}

func Publish(req Request, build Build, target Target, planPath string, resume bool) (Publication, error) {
	var result Publication
	var record plan
	if err := jsonrecord.Read(planPath, &record); err != nil {
		return result, err
	}
	if !reflect.DeepEqual(record.Context, req.context(target)) {
		return result, fmt.Errorf("plan does not match this target, deployment, site binding or previous ownership")
	}
	if err := record.Before.Validate(); err != nil {
		return result, err
	}
	if err := record.Build.Validate(); err != nil {
		return result, err
	}
	hashes, scope, err := previewBuild(req, build)
	if err != nil {
		return result, err
	}
	if err := verify(hashes, record.Build, nil, "artifact"); err != nil {
		return result, err
	}
	desired := maps.Clone(record.Before)
	for _, key := range scope.keys {
		delete(desired, key)
	}
	for _, c := range compare(hashes, record.Before, scope) {
		if c.Action == "conflict" {
			return result, fmt.Errorf("publisher ownership conflict at %q", c.Key)
		}
	}
	maps.Copy(desired, hashes)
	actual, err := target.Snapshot()
	if err != nil {
		return result, err
	}
	var completed artifact.Inventory
	if resume {
		completed = desired
	}
	if err := verify(actual, record.Before, completed, "target"); err != nil {
		return result, err
	}
	for _, key := range scope.keys {
		if actual[key] == desired[key] {
			continue
		}
		if digest := hashes[key]; digest != "" {
			source, err := build.Open(key)
			if err != nil {
				return result, err
			}
			err = errors.Join(target.Put(key, actual[key], digest, source), source.Close())
			if err != nil {
				return result, err
			}
		} else if err := target.Remove(key, actual[key]); err != nil {
			return result, err
		}
		result.Changed++
	}
	final, err := target.Snapshot()
	if err != nil {
		return result, err
	}
	if err := verify(final, desired, nil, "published target"); err != nil {
		return result, err
	}
	result.Files = hashes
	return result, nil
}
