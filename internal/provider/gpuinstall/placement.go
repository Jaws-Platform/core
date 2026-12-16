package gpuinstall

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Jaws-Platform/contract/gpu"
)

// CompatiblePlacements checks both new and retained enrollments. A shared
// queue or numbered definition cannot describe two different configurations.
func CompatiblePlacements(policies []gpu.Policy) error {
	type definition struct {
		image, role, runtime        string
		gpus, cpu, memory, attempts int
	}
	type owner struct {
		project string
		test    bool
	}
	type capacity struct {
		market, instance, runtime string
		disk                      int
	}
	type destination struct{ bucket, prefix, project, purpose string }
	definitions := map[string]definition{}
	roles := map[string]owner{}
	queues := map[string]capacity{}
	repositories := map[string]string{}
	var storage []destination
	for _, p := range policies {
		b := p.Binding
		if prior, ok := repositories[b.Project]; ok && prior != b.Repository {
			return errors.New("conflicting GPU project repository")
		}
		repositories[b.Project] = b.Repository
		base := b.AccountID + "/" + b.Region + "/"
		profiles := []gpu.Profile{p.TestProfile}
		for _, a := range p.Profiles {
			profiles = append(profiles, a)
		}
		for i, a := range profiles {
			id := base + a.Definition
			d := definition{a.Image, a.Role, a.Runtime, a.GPUs, a.CPU, a.MemoryMiB, a.NativeAttempts}
			if prior, ok := definitions[id]; ok && prior != d {
				return fmt.Errorf("conflicting numbered GPU definition %s", id)
			}
			definitions[id] = d
			q := base + a.Queue
			c := capacity{a.Market, a.Instance, a.Runtime, a.DiskGiB}
			if prior, ok := queues[q]; ok && prior != c {
				return fmt.Errorf("conflicting GPU capacity %s", q)
			}
			queues[q] = c
			key := b.AccountID + "/" + strings.ToLower(a.Role)
			who := owner{b.Project, i == 0}
			if prior, ok := roles[key]; ok && prior != who {
				return fmt.Errorf("shared GPU task role %s", key)
			}
			roles[key] = who
		}
		// A retained checkpoint, result or fixture prefix must not become
		// another kind of storage on a later enrollment. Two read-only
		// consumers may share the same independently granted dataset.
		for _, next := range []destination{
			{b.Bucket, b.Output + "/", b.Project, "results"},
			{b.Bucket, b.Checkpoints + "/", b.Project, "checkpoints"},
			{b.Bucket, b.Scratch + "/", b.Project, "qualification"},
			{b.Bucket, p.Dataset.Dataset + "/", b.Project, "dataset"},
		} {
			for _, other := range storage {
				if next.bucket != other.bucket || next.purpose == other.purpose && (next.project == other.project || next.purpose == "dataset") {
					continue
				}
				if strings.HasPrefix(next.prefix, other.prefix) || strings.HasPrefix(other.prefix, next.prefix) {
					return errors.New("overlapping GPU storage grants")
				}
			}
			storage = append(storage, next)
		}
	}
	return nil
}
