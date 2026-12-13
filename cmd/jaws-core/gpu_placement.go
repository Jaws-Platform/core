package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/Jaws-Platform/contract/gpu"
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
	return compatiblePlacements(policies)
}

func compatiblePlacements(policies []gpu.Policy) error {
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
	type destination struct{ bucket, prefix, project string }
	definitions := map[string]definition{}
	roles := map[string]owner{}
	queues := map[string]capacity{}
	var storage []destination
	for _, p := range policies {
		b := p.Binding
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
			key := b.AccountID + "/" + a.Role
			who := owner{b.Project, i == 0}
			if prior, ok := roles[key]; ok && prior != who {
				return fmt.Errorf("shared GPU task role %s", key)
			}
			roles[key] = who
		}
		for _, prefix := range []string{b.Output, b.Checkpoints, b.Scratch} {
			next := destination{b.Bucket, prefix + "/", b.Project}
			for _, other := range storage {
				if next.project != other.project && next.bucket == other.bucket && (strings.HasPrefix(next.prefix, other.prefix) || strings.HasPrefix(other.prefix, next.prefix)) {
					return errors.New("overlapping project GPU write prefixes")
				}
			}
			storage = append(storage, next)
		}
	}
	return nil
}
