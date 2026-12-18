package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/provider/accountcontacts"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/contacts"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"golang.org/x/sys/unix"
)

const contactApplyUsage = "       jaws-core contacts apply --platform FILE|DIR --owner-binding FILE --reader-aws-profile NAME --writer-aws-profile NAME --plan FILE --approval FILE"

type contactWriterOpener func(context.Context, string, contacts.Binding) (func(context.Context, config.ContactFields) error, error)

func openContactWriter(ctx context.Context, profile string, b contacts.Binding) (func(context.Context, config.ContactFields) error, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithSharedConfigProfile(profile), awsconfig.WithRegion(b.Region))
	if err != nil {
		return nil, errors.New("load contact writer profile failed")
	}
	cfg.BaseEndpoint = nil
	cfg.ConfigSources = nil
	return accountcontacts.OpenWriter(ctx, cfg, b)
}

func privateContactFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, errors.New("expected a private regular contact file without links")
	}
	return os.ReadFile(path)
}

// Typed JSON decoding accepts case-insensitive aliases. The mutable inventory
// must never silently merge two ownership maps or two sets of instructions.
func decodeContactInventory(raw []byte, b *contacts.Binding) error {
	if err := record.Decode(raw, b); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	var operation map[string]json.RawMessage
	if data, ok := fields["contact_operation"]; ok {
		if err := json.Unmarshal(data, &operation); err != nil {
			return err
		}
	}
	for _, object := range []map[string]json.RawMessage{fields, operation} {
		for key := range object {
			if key != strings.ToLower(key) {
				return errors.New("ambiguous contact inventory key")
			}
		}
	}
	return nil
}

// Keep the directory lock across atomic replacements of the inventory inode.
// The pending digest must be durable before the first request can leave.
func saveContactBinding(dir *os.File, path string, b contacts.Binding) ([]byte, error) {
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return nil, err
	}
	raw = append(raw, '\n')
	f, err := os.CreateTemp(dir.Name(), ".contacts-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(raw)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return nil, err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return nil, err
	}
	return raw, dir.Sync()
}

func applyContact(ctx context.Context, args []string, out io.Writer, observe contactsObserver, open contactWriterOpener) error {
	f := flag.NewFlagSet("contacts apply", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	platform := f.String("platform", "", "")
	path := f.String("owner-binding", "", "")
	reader := f.String("reader-aws-profile", "", "")
	writer := f.String("writer-aws-profile", "", "")
	file := f.String("plan", "", "")
	approval := f.String("approval", "", "")
	if err := renamedFlag(args, map[string]string{"profile": "reader-aws-profile", "writer-profile": "writer-aws-profile"}); err != nil {
		return err
	}
	err := f.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(out, contactApplyUsage)
		return nil
	}
	if err != nil || f.NArg() != 0 || *platform == "" || *path == "" || *reader == "" || *writer == "" || *reader == *writer || *file == "" || *approval == "" {
		return errors.New(contactApplyUsage)
	}
	dir, err := os.Open(filepath.Dir(*path))
	if err != nil {
		return errors.New("open private contact inventory directory failed")
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 || unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return errors.New("require exclusive access to private contact inventory directory")
	}
	saved, err := privateContactFile(*path)
	var binding contacts.Binding
	if err != nil || decodeContactInventory(saved, &binding) != nil {
		return errors.New("invalid private contact inventory")
	}
	raw, err := privateContactFile(*file)
	var plan contacts.Plan
	if err != nil || record.Decode(raw, &plan) != nil {
		return errors.New("invalid private member contact plan")
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(raw))
	if err := plan.CheckInventory(binding, hash); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	// Recheck revocation, inventory and policy after potentially slow AWS reads.
	inputs := func() (*config.Platform, error) {
		approved, err := privateContactFile(*approval)
		if err != nil || strings.TrimSpace(string(approved)) != hash || !plan.Fresh(time.Now()) {
			return nil, errors.New("require fresh owner approval of the exact member contact plan")
		}
		review, err := privateContactFile(*file)
		if err != nil || !bytes.Equal(raw, review) {
			return nil, errors.New("private plan changed during apply")
		}
		current, err := privateContactFile(*path)
		if err != nil || !bytes.Equal(current, saved) {
			return nil, errors.New("contact inventory changed during apply")
		}
		policy, err := config.LoadPlatform(*platform)
		if err != nil || plan.Binding.ValidatePolicy(policy.WorkforcePolicy) != nil || policy.PolicyRevision != plan.Preview.PolicyRevision {
			return nil, errors.New("owner platform does not match reviewed policy")
		}
		return policy, ctx.Err()
	}
	policy, err := inputs()
	if err != nil {
		return err
	}
	put, err := open(ctx, *writer, plan.Binding)
	if err != nil {
		return err
	}
	check := func(attempted, requireResult bool) (config.ContactFields, error) {
		actual, live, err := observe(ctx, *reader, plan.Binding, policy.WorkforcePolicy)
		if err != nil {
			return nil, errors.New("independent owner observation failed")
		}
		latest, err := inputs()
		if err != nil {
			return nil, err
		}
		return plan.Recheck(raw, latest, actual, live, attempted, requireResult)
	}
	done := binding.LastApplied == hash
	desired, err := check(done || binding.Pending == hash, done)
	if err != nil || done {
		return err
	}
	if desired != nil {
		if binding.Pending == "" {
			binding.Pending = hash
			saved, err = saveContactBinding(dir, *path, binding)
			if err != nil {
				return errors.New("could not persist pending plan, no Put issued")
			}
		}
		if _, err := inputs(); err != nil {
			return err
		}
		writeErr := put(ctx, desired)
		// A lost response can still be a successful Put. Only the reader
		// decides whether to commit, and no error path initiates another Put.
		if _, err := check(true, true); err != nil {
			return errors.Join(errors.New("unverified result, retain pending plan for reconciliation"), writeErr, err)
		}
	}
	if _, err := saveContactBinding(dir, *path, plan.Completed(hash)); err != nil {
		return errors.New("could not confirm durable ownership, reconcile the same plan")
	}
	return nil
}
