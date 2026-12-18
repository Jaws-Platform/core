package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/provider/accountcontacts"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/awsorganization"
	"github.com/Jaws-Platform/core/internal/workload/contacts"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
)

type contactsObserver func(context.Context, string, contacts.Binding, config.WorkforcePolicy) (awsorganization.Snapshot, contacts.Observed, error)

func runContacts(ctx context.Context, args []string, out, stderr io.Writer, observe contactsObserver) error {
	const usage = "usage: jaws-core contacts preview --platform FILE|DIR --owner-binding FILE --reader-aws-profile NAME --out FILE [--expect-observation SHA256]\n" +
		"       jaws-core contacts plan --platform FILE|DIR --owner-binding FILE --reader-aws-profile NAME --out FILE\n" + contactApplyUsage
	if len(args) > 0 && args[0] == "apply" {
		return applyContact(ctx, args[1:], out, observe, openContactWriter)
	}
	if len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(out, usage)
		return nil
	}
	if len(args) == 0 || (args[0] != "preview" && args[0] != "plan") {
		return errors.New(usage)
	}
	f := flag.NewFlagSet("contacts "+args[0], flag.ContinueOnError)
	f.SetOutput(stderr)
	f.Usage = func() { fmt.Fprintln(stderr, usage); f.PrintDefaults() }
	platform := f.String("platform", "", platformHelp)
	path := f.String("owner-binding", "", "private owner binding and ownership JSON (mode 0600)")
	reader := f.String("reader-aws-profile", "", "explicit AWS profile for the bound read-only owner role")
	output := f.String("out", "", "new private review file inside a private directory")
	var expected string
	if args[0] == "preview" {
		f.StringVar(&expected, "expect-observation", "", "require the same AWS observation as a previous preview")
	}
	if err := renamedFlag(args[1:], readerProfile); err != nil {
		return err
	}
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || *platform == "" || *path == "" || *reader == "" || *output == "" {
		return errors.New(usage)
	}
	info, err := os.Lstat(*path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("expected a private owner binding file with no group or other access")
	}
	dir, err := os.Stat(filepath.Dir(*output))
	if err != nil || !dir.IsDir() || dir.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("expected a private preview directory with no group or other access")
	}
	if _, err := os.Lstat(*output); !os.IsNotExist(err) {
		return fmt.Errorf("choose a new private preview file")
	}
	var binding contacts.Binding
	if args[0] == "plan" {
		data, err := privateContactFile(*path)
		if err != nil || decodeContactInventory(data, &binding) != nil {
			return errors.New("invalid private contact inventory")
		}
	} else if err := record.Read(*path, &binding); err != nil {
		return fmt.Errorf("read protected contacts binding: invalid record")
	}
	if err := binding.Validate(); err != nil {
		return err
	}
	if args[0] == "plan" {
		if err := binding.ValidateAuthority(); err != nil {
			return err
		}
		if binding.Pending != "" {
			return errors.New("resolve pending contact plan first")
		}
	}
	policy, err := config.LoadPlatform(*platform)
	if err != nil {
		return fmt.Errorf("invalid owner platform configuration for the pinned contract")
	}
	if err := binding.ValidatePolicy(policy.WorkforcePolicy); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	actual, current, err := observe(ctx, *reader, binding, policy.WorkforcePolicy)
	if err != nil {
		return err
	}
	if args[0] == "plan" {
		plan, err := contacts.Prepare(policy, binding, actual, current, time.Now())
		if err != nil {
			return err
		}
		raw, err := plan.Bytes()
		if err != nil {
			return err
		}
		return writeContactPreview(*output, raw)
	}
	report, err := contacts.Build(policy, binding, actual, current, expected)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	return writeContactPreview(*output, append(raw, '\n'))
}

func writeContactPreview(path string, raw []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".contact-preview-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(raw)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	// Link publishes the complete file without replacing an existing receipt.
	return os.Link(f.Name(), path)
}

func observeContacts(ctx context.Context, profile string, binding contacts.Binding, policy config.WorkforcePolicy) (awsorganization.Snapshot, contacts.Observed, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithSharedConfigProfile(profile), awsconfig.WithRegion(binding.Region))
	if err != nil {
		return awsorganization.Snapshot{}, nil, fmt.Errorf("load contacts preview AWS profile failed")
	}
	cfg.BaseEndpoint = nil
	cfg.ConfigSources = nil
	return accountcontacts.Observe(ctx, cfg, binding, policy)
}
